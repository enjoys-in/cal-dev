package oauthserver

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"log"
	"net/url"
	"strconv"
	"strings"

	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/gofiber/fiber/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// clientError is a failed client authentication (RFC 6749 §5.2 invalid_client).
type clientError struct{ basic bool }

// authenticateClient finds the calling client: HTTP Basic (client_secret_basic), or client_id
// with client_secret (client_secret_post) or without (public client) in the form.
func (s *Server) authenticateClient(c *fiber.Ctx) (*models.OAuthClient, *clientError) {
	id, secret, basic := "", "", false
	if h := c.Get("Authorization"); len(h) > 6 && strings.EqualFold(h[:6], "basic ") {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(h[6:]))
		user, pass, ok := strings.Cut(string(raw), ":")
		if err != nil || !ok {
			return nil, &clientError{basic: true}
		}
		// RFC 6749 §2.3.1: both are form-urlencoded before Basic encoding
		if id, err = url.QueryUnescape(user); err != nil {
			return nil, &clientError{basic: true}
		}
		if secret, err = url.QueryUnescape(pass); err != nil {
			return nil, &clientError{basic: true}
		}
		basic = true
		if f := c.FormValue("client_id"); f != "" && f != id {
			return nil, &clientError{basic: true}
		}
	} else {
		id, secret = c.FormValue("client_id"), c.FormValue("client_secret")
	}
	if id == "" {
		return nil, &clientError{basic: basic}
	}
	client, secretHash, err := s.store.GetOAuthClient(c.UserContext(), id)
	if err != nil || client == nil {
		if err != nil {
			log.Printf("oauth: client %s: %v", id, err)
		}
		return nil, &clientError{basic: basic}
	}
	if secretHash != "" {
		if secret == "" || subtle.ConstantTimeCompare([]byte(hashToken(secret)), []byte(secretHash)) != 1 {
			return nil, &clientError{basic: basic}
		}
	}
	return client, nil
}

func invalidClient(c *fiber.Ctx, e *clientError) error {
	if e.basic {
		c.Set("WWW-Authenticate", `Basic realm="oauth"`)
	}
	return oauthError(c, 401, "invalid_client", "client authentication failed")
}

// token: POST /oauth/token.
func (s *Server) token(c *fiber.Ctx) error {
	c.Set("Cache-Control", "no-store")
	c.Set("Pragma", "no-cache")
	client, ce := s.authenticateClient(c)
	if ce != nil {
		return invalidClient(c, ce)
	}
	if r := strings.TrimRight(c.FormValue("resource"), "/"); r != "" && r != s.cfg.Resource {
		return oauthError(c, 400, "invalid_target", "resource must be "+s.cfg.Resource)
	}
	switch c.FormValue("grant_type") {
	case "authorization_code":
		return s.exchangeCode(c, client)
	case "refresh_token":
		return s.refresh(c, client)
	case "":
		return oauthError(c, 400, "invalid_request", "grant_type is missing")
	default:
		return oauthError(c, 400, "unsupported_grant_type", "grant_type must be authorization_code or refresh_token")
	}
}

func (s *Server) exchangeCode(c *fiber.Ctx, client *models.OAuthClient) error {
	ctx := c.UserContext()
	code := c.FormValue("code")
	if code == "" {
		return oauthError(c, 400, "invalid_request", "code is missing")
	}
	rec, reused, err := s.store.ConsumeOAuthCode(ctx, hashToken(code))
	if err != nil {
		log.Printf("oauth: consume code: %v", err)
		return oauthError(c, 500, "server_error", "please try again")
	}
	if rec == nil {
		return oauthError(c, 400, "invalid_grant", "the code is invalid or expired")
	}
	if reused {
		// RFC 6749 §4.1.2: a code used twice revokes what it was exchanged for
		if err := s.store.RevokeOAuthFamily(ctx, rec.FamilyID); err != nil {
			log.Printf("oauth: revoke family after code reuse: %v", err)
		}
		log.Printf("oauth: code reused by client %s: its tokens are revoked", rec.ClientID)
		return oauthError(c, 400, "invalid_grant", "the code was already used")
	}
	if rec.ClientID != client.ClientID {
		return oauthError(c, 400, "invalid_grant", "the code was issued to another client")
	}
	if r := c.FormValue("redirect_uri"); r != "" && r != rec.RedirectURI {
		return oauthError(c, 400, "invalid_grant", "redirect_uri does not match the authorization request")
	}
	if !pkceMatches(c.FormValue("code_verifier"), rec.CodeChallenge) {
		return oauthError(c, 400, "invalid_grant", "code_verifier does not match the code_challenge")
	}
	return s.issue(c, client, rec.UserID, rec.Scope, rec.FamilyID)
}

func (s *Server) refresh(c *fiber.Ctx, client *models.OAuthClient) error {
	ctx := c.UserContext()
	rt := c.FormValue("refresh_token")
	if rt == "" {
		return oauthError(c, 400, "invalid_request", "refresh_token is missing")
	}
	tok, reused, err := s.store.UseOAuthRefreshToken(ctx, hashToken(rt), client.ClientID)
	if err != nil {
		log.Printf("oauth: use refresh token: %v", err)
		return oauthError(c, 500, "server_error", "please try again")
	}
	if tok == nil {
		return oauthError(c, 400, "invalid_grant", "the refresh token is invalid, expired or revoked")
	}
	if reused {
		// a replaced token came back: someone else may hold this sign-in, so end it
		if err := s.store.RevokeOAuthFamily(ctx, tok.FamilyID); err != nil {
			log.Printf("oauth: revoke family after refresh reuse: %v", err)
		}
		log.Printf("oauth: replaced refresh token reused for client %s: sign-in revoked", client.ClientID)
		return oauthError(c, 400, "invalid_grant", "the refresh token was already used; sign in again")
	}
	return s.issue(c, client, tok.UserID, tok.Scope, tok.FamilyID)
}

// issue answers with a new access token and refresh token for an active account.
func (s *Server) issue(c *fiber.Ctx, client *models.OAuthClient, userID int, scope, family string) error {
	ctx := c.UserContext()
	user, err := s.store.GetUserByID(ctx, userID)
	if err != nil {
		log.Printf("oauth: user %d: %v", userID, err)
		return oauthError(c, 500, "server_error", "please try again")
	}
	if user == nil || !strings.EqualFold(user.Status, "ACTIVE") {
		if err := s.store.RevokeOAuthFamily(ctx, family); err != nil {
			log.Printf("oauth: revoke family of inactive user %d: %v", userID, err)
		}
		return oauthError(c, 400, "invalid_grant", "the account is not active")
	}

	now := s.now()
	access, err := s.accessToken(user, client.ClientID, scope)
	if err != nil {
		log.Printf("oauth: sign access token: %v", err)
		return oauthError(c, 500, "server_error", "please try again")
	}
	refresh := randomToken(32)
	if err := s.store.CreateOAuthRefreshToken(ctx, hashToken(refresh), &models.OAuthRefreshToken{
		FamilyID: family, ClientID: client.ClientID, UserID: user.ID, Scope: scope,
		Resource: s.cfg.Resource, ExpiresAt: now.Add(s.cfg.RefreshTTL),
	}); err != nil {
		log.Printf("oauth: store refresh token: %v", err)
		return oauthError(c, 500, "server_error", "please try again")
	}
	return c.JSON(fiber.Map{
		"access_token":  access,
		"token_type":    "Bearer",
		"expires_in":    int(s.cfg.AccessTTL.Seconds()),
		"refresh_token": refresh,
		"scope":         scope,
	})
}

// accessToken signs the JWT /mcp accepts (RFC 9068 profile).
func (s *Server) accessToken(user *models.User, clientID, scope string) (string, error) {
	now := s.now()
	t := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"iss":       s.cfg.Issuer,
		"sub":       strconv.Itoa(user.ID),
		"aud":       s.cfg.Resource,
		"exp":       now.Add(s.cfg.AccessTTL).Unix(),
		"iat":       now.Unix(),
		"jti":       uuid.NewString(),
		"client_id": clientID,
		"scope":     scope,
		"email":     user.Email,
	})
	t.Header["typ"] = "at+jwt"
	return t.SignedString(s.cfg.Key)
}

// pkceMatches checks an S256 code_verifier (RFC 7636 §4.1, §4.6).
func pkceMatches(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	for _, r := range verifier {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune("-._~", r)) {
			return false
		}
	}
	sum := sha256.Sum256([]byte(verifier))
	return subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(challenge)) == 1
}

// revoke: POST /oauth/revoke (RFC 7009). Revoking a refresh token ends its whole sign-in.
// Access tokens cannot be revoked (they expire within the hour); the answer is 200 either way.
func (s *Server) revoke(c *fiber.Ctx) error {
	client, ce := s.authenticateClient(c)
	if ce != nil {
		return invalidClient(c, ce)
	}
	if t := c.FormValue("token"); t != "" {
		if err := s.store.RevokeOAuthRefreshToken(c.UserContext(), hashToken(t), client.ClientID); err != nil {
			log.Printf("oauth: revoke: %v", err)
			return oauthError(c, 503, "temporarily_unavailable", "please try again")
		}
	}
	c.Set("Cache-Control", "no-store")
	return c.SendStatus(200)
}
