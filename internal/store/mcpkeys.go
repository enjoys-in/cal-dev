package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/google/uuid"
)

const mcpKeyColumns = `id, user_id, label, key_prefix, created_at, expires_at, last_used_at, revoked_at`

func scanMCPKey(row interface{ Scan(...any) error }) (*models.MCPKey, error) {
	k := &models.MCPKey{}
	if err := row.Scan(&k.ID, &k.UserID, &k.Label, &k.KeyPrefix, &k.CreatedAt, &k.ExpiresAt, &k.LastUsedAt, &k.RevokedAt); err != nil {
		return nil, err
	}
	return k, nil
}

// CreateMCPKey creates a key for userID, starting with prefix (mcpserver.APIKeyPrefix), and returns
// the key itself, which is not stored and can't be shown again. expiresAt nil means it never expires.
func (s *Store) CreateMCPKey(ctx context.Context, userID int, prefix, label string, expiresAt *time.Time) (string, *models.MCPKey, error) {
	if userID <= 0 {
		return "", nil, errors.New("no user")
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, err
	}
	key := prefix + base64.RawURLEncoding.EncodeToString(raw)
	k, err := scanMCPKey(s.db.QueryRowContext(ctx,
		`INSERT INTO mcp_keys (user_id, label, key_prefix, key_hash, expires_at)
		 VALUES ($1, $2, $3, $4, $5) RETURNING `+mcpKeyColumns,
		userID, strings.TrimSpace(label), key[:len(prefix)+6], HashAPIKey(key), expiresAt))
	if err != nil {
		return "", nil, err
	}
	return key, k, nil
}

// ListMCPKeys returns the user's keys, newest first, revoked ones included.
func (s *Store) ListMCPKeys(ctx context.Context, userID int) ([]*models.MCPKey, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+mcpKeyColumns+` FROM mcp_keys WHERE user_id = $1 ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*models.MCPKey
	for rows.Next() {
		k, err := scanMCPKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// RevokeMCPKey revokes one of the user's keys. false when the user has no such active key.
func (s *Store) RevokeMCPKey(ctx context.Context, userID int, id string) (bool, error) {
	if _, err := uuid.Parse(id); err != nil {
		return false, nil
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE mcp_keys SET revoked_at = NOW() WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL`, id, userID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// LookupMCPKey returns the active (not revoked, not expired) key matching the given key text and
// its owner's email, or nil. It records the use at most once a minute.
func (s *Store) LookupMCPKey(ctx context.Context, key string) (*models.MCPKey, string, error) {
	if key == "" {
		return nil, "", nil
	}
	var email string
	k := &models.MCPKey{}
	err := s.db.QueryRowContext(ctx,
		`SELECT k.id, k.user_id, k.label, k.key_prefix, k.created_at, k.expires_at, k.last_used_at, k.revoked_at, m.email
		 FROM mcp_keys k JOIN mail_accounts m ON m.id = k.user_id
		 WHERE k.key_hash = $1 AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > NOW())`,
		HashAPIKey(key)).Scan(&k.ID, &k.UserID, &k.Label, &k.KeyPrefix, &k.CreatedAt, &k.ExpiresAt, &k.LastUsedAt, &k.RevokedAt, &email)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if k.LastUsedAt == nil || time.Since(*k.LastUsedAt) > time.Minute {
		_, _ = s.db.ExecContext(ctx, `UPDATE mcp_keys SET last_used_at = NOW() WHERE id = $1`, k.ID)
	}
	return k, email, nil
}
