package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Tables of CalDev's own OAuth server (standalone, migration 015). Codes, client secrets and
// refresh tokens are passed in already hashed (HashAPIKey).

// CreateOAuthClient stores a registered client. secretHash is "" for a public client.
func (s *Store) CreateOAuthClient(ctx context.Context, c *models.OAuthClient, secretHash string) error {
	var secret any
	if secretHash != "" {
		secret = secretHash
	}
	return s.db.QueryRowContext(ctx, `
		INSERT INTO oauth_clients (client_id, client_secret_hash, client_name, redirect_uris, auth_method)
		VALUES ($1, $2, $3, $4, $5) RETURNING created_at`,
		c.ClientID, secret, c.ClientName, pq.Array(c.RedirectURIs), c.AuthMethod).Scan(&c.CreatedAt)
}

// GetOAuthClient returns the client and its secret hash ("" for a public client); nil when unknown.
func (s *Store) GetOAuthClient(ctx context.Context, clientID string) (*models.OAuthClient, string, error) {
	var c models.OAuthClient
	var secret sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT client_id, COALESCE(client_secret_hash, ''), client_name, redirect_uris, auth_method, created_at, last_used_at
		FROM oauth_clients WHERE client_id = $1`, clientID).
		Scan(&c.ClientID, &secret, &c.ClientName, pq.Array(&c.RedirectURIs), &c.AuthMethod, &c.CreatedAt, &c.LastUsedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	return &c, secret.String, err
}

// CreateOAuthCode stores an authorization code. FamilyID is set when empty.
func (s *Store) CreateOAuthCode(ctx context.Context, codeHash string, c *models.OAuthCode) error {
	if c.FamilyID == "" {
		c.FamilyID = uuid.NewString()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO oauth_codes (code_hash, client_id, user_id, redirect_uri, code_challenge, scope, resource, family_id, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		codeHash, c.ClientID, c.UserID, c.RedirectURI, c.CodeChallenge, c.Scope, c.Resource, c.FamilyID, c.ExpiresAt)
	return err
}

// ConsumeOAuthCode marks a code used and returns it. A code that was already used comes back
// with reused = true (its family should then be revoked); an unknown or expired one is nil.
func (s *Store) ConsumeOAuthCode(ctx context.Context, codeHash string) (code *models.OAuthCode, reused bool, err error) {
	var c models.OAuthCode
	err = s.db.QueryRowContext(ctx, `
		UPDATE oauth_codes SET used_at = NOW()
		WHERE code_hash = $1 AND used_at IS NULL AND expires_at > NOW()
		RETURNING client_id, user_id, redirect_uri, code_challenge, scope, resource, family_id, expires_at`, codeHash).
		Scan(&c.ClientID, &c.UserID, &c.RedirectURI, &c.CodeChallenge, &c.Scope, &c.Resource, &c.FamilyID, &c.ExpiresAt)
	if err == nil {
		return &c, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT client_id, family_id FROM oauth_codes WHERE code_hash = $1 AND used_at IS NOT NULL`, codeHash).
		Scan(&c.ClientID, &c.FamilyID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &c, true, nil
}

// CreateOAuthRefreshToken stores a refresh token and notes the client as used.
func (s *Store) CreateOAuthRefreshToken(ctx context.Context, tokenHash string, t *models.OAuthRefreshToken) error {
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO oauth_refresh_tokens (token_hash, family_id, client_id, user_id, scope, resource, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		tokenHash, t.FamilyID, t.ClientID, t.UserID, t.Scope, t.Resource, t.ExpiresAt); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE oauth_clients SET last_used_at = NOW() WHERE client_id = $1`, t.ClientID)
	return err
}

// UseOAuthRefreshToken marks a live refresh token of clientID used (it is being replaced) and returns it.
// A token that was already used comes back with reused = true (its family should then be
// revoked); an unknown, expired or revoked one is nil.
func (s *Store) UseOAuthRefreshToken(ctx context.Context, tokenHash, clientID string) (tok *models.OAuthRefreshToken, reused bool, err error) {
	var t models.OAuthRefreshToken
	err = s.db.QueryRowContext(ctx, `
		UPDATE oauth_refresh_tokens SET used_at = NOW()
		WHERE token_hash = $1 AND client_id = $2 AND used_at IS NULL AND revoked_at IS NULL AND expires_at > NOW()
		RETURNING family_id, client_id, user_id, scope, resource, expires_at`, tokenHash, clientID).
		Scan(&t.FamilyID, &t.ClientID, &t.UserID, &t.Scope, &t.Resource, &t.ExpiresAt)
	if err == nil {
		return &t, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}
	err = s.db.QueryRowContext(ctx, `
		SELECT family_id, client_id FROM oauth_refresh_tokens
		WHERE token_hash = $1 AND client_id = $2 AND used_at IS NOT NULL AND revoked_at IS NULL`, tokenHash, clientID).Scan(&t.FamilyID, &t.ClientID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &t, true, nil
}

// RevokeOAuthFamily revokes every refresh token of one sign-in.
func (s *Store) RevokeOAuthFamily(ctx context.Context, familyID string) error {
	if _, err := uuid.Parse(familyID); err != nil {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE oauth_refresh_tokens SET revoked_at = NOW() WHERE family_id = $1 AND revoked_at IS NULL`, familyID)
	return err
}

// RevokeOAuthRefreshToken revokes the family of a refresh token issued to clientID (RFC 7009).
// Unknown tokens and other clients' tokens are ignored.
func (s *Store) RevokeOAuthRefreshToken(ctx context.Context, tokenHash, clientID string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE oauth_refresh_tokens SET revoked_at = NOW()
		WHERE revoked_at IS NULL AND family_id = (
			SELECT family_id FROM oauth_refresh_tokens WHERE token_hash = $1 AND client_id = $2)`, tokenHash, clientID)
	return err
}

// ListOAuthApps lists the apps a user has allowed that still hold a live refresh token.
func (s *Store) ListOAuthApps(ctx context.Context, userID int) ([]models.OAuthApp, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT c.client_id, c.client_name, MIN(t.created_at), MAX(t.created_at)
		FROM oauth_refresh_tokens t JOIN oauth_clients c ON c.client_id = t.client_id
		WHERE t.user_id = $1 AND t.revoked_at IS NULL AND t.used_at IS NULL AND t.expires_at > NOW()
		GROUP BY c.client_id, c.client_name
		ORDER BY MAX(t.created_at) DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []models.OAuthApp{}
	for rows.Next() {
		var a models.OAuthApp
		var last time.Time
		if err := rows.Scan(&a.ClientID, &a.ClientName, &a.ConnectedAt, &last); err != nil {
			return nil, err
		}
		a.LastUsedAt = &last
		out = append(out, a)
	}
	return out, rows.Err()
}

// RevokeOAuthApp disconnects an app from a user: every refresh token of theirs for it is
// revoked. False when there was nothing to revoke.
func (s *Store) RevokeOAuthApp(ctx context.Context, userID int, clientID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE oauth_refresh_tokens SET revoked_at = NOW()
		WHERE user_id = $1 AND client_id = $2 AND revoked_at IS NULL AND expires_at > NOW()`, userID, clientID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// PurgeOAuth deletes expired codes and refresh tokens, revoked tokens, and clients unused for
// 90 days that hold no live token. Used (replaced) tokens stay until they expire, so a replayed
// old token is still recognised and its family revoked.
func (s *Store) PurgeOAuth(ctx context.Context) (int64, error) {
	var total int64
	for _, q := range []string{
		`DELETE FROM oauth_codes WHERE expires_at < NOW() - INTERVAL '1 day'`,
		`DELETE FROM oauth_refresh_tokens WHERE expires_at < NOW() OR revoked_at < NOW() - INTERVAL '1 day'`,
		`DELETE FROM oauth_clients c WHERE COALESCE(c.last_used_at, c.created_at) < NOW() - INTERVAL '90 days'
		   AND NOT EXISTS (SELECT 1 FROM oauth_refresh_tokens t WHERE t.client_id = c.client_id AND t.revoked_at IS NULL)`,
	} {
		res, err := s.db.ExecContext(ctx, q)
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
	}
	return total, nil
}
