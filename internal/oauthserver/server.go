// Package oauthserver is CalDev's own OAuth 2.1 authorization server for MCP clients, used when
// CalDev has no host system to sign users in (CALDEV_MODE=standalone):
//
//	GET  /.well-known/oauth-authorization-server   metadata (RFC 8414)
//	POST /oauth/register                           dynamic client registration (RFC 7591)
//	GET  /oauth/authorize                          sign-in and consent page
//	POST /oauth/authorize                          email + app password, then Allow or Cancel
//	POST /oauth/token                              authorization_code (PKCE S256) and refresh_token
//	POST /oauth/revoke                             refresh token revocation (RFC 7009)
//
// There is no browser session: every authorization asks for the email and an app password, which
// are checked like CalDAV sign-ins (with the same lockout). Access tokens are the JWTs /mcp already
// accepts (typ at+jwt, HS256 with the access-token key, iss = CALDEV_PUBLIC_URL, aud = the MCP
// URL, 1 hour). Refresh tokens are opaque, stored hashed and replaced on every use; presenting a
// replaced one revokes the whole sign-in.
package oauthserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/gofiber/fiber/v2"
)

// Paths served by the authorization server.
const (
	MetadataPath  = "/.well-known/oauth-authorization-server"
	RegisterPath  = "/oauth/register"
	AuthorizePath = "/oauth/authorize"
	TokenPath     = "/oauth/token"
	RevokePath    = "/oauth/revoke"
)

// Store is the database part of the server (internal/store).
type Store interface {
	CreateOAuthClient(ctx context.Context, c *models.OAuthClient, secretHash string) error
	GetOAuthClient(ctx context.Context, clientID string) (*models.OAuthClient, string, error)
	CreateOAuthCode(ctx context.Context, codeHash string, c *models.OAuthCode) error
	ConsumeOAuthCode(ctx context.Context, codeHash string) (*models.OAuthCode, bool, error)
	CreateOAuthRefreshToken(ctx context.Context, tokenHash string, t *models.OAuthRefreshToken) error
	UseOAuthRefreshToken(ctx context.Context, tokenHash, clientID string) (*models.OAuthRefreshToken, bool, error)
	RevokeOAuthFamily(ctx context.Context, familyID string) error
	RevokeOAuthRefreshToken(ctx context.Context, tokenHash, clientID string) error
	GetUserByID(ctx context.Context, id int) (*models.User, error)
}

// Authenticator checks an email + app password (auth.Service.AuthenticateBasic).
type Authenticator interface {
	AuthenticateBasic(ctx context.Context, email, password string) (int, int, error)
}

// Config of the server.
type Config struct {
	Issuer    string // CALDEV_PUBLIC_URL, no trailing slash
	Resource  string // the MCP endpoint URL, the only audience
	Scope     string // granted scope, "calendar"
	Key       []byte // access-token signing key (mcpserver.AccessTokenKeyWithLabel)
	Product   string // shown on the consent page, e.g. "Airsend Calendar"
	PoweredBy string // "Powered by <value>" under the page (BRAND_POWERED_BY), empty: left out
	BrandURL  string // the product name links here (BRAND_URL), empty: no link

	AccessTTL  time.Duration // default 1 hour
	RefreshTTL time.Duration // default 30 days, renewed on every refresh
	CodeTTL    time.Duration // default 5 minutes

	// RegistrationsPerHour limits client registrations per IP address (default 20).
	RegistrationsPerHour int
}

// Server is the authorization server.
type Server struct {
	cfg   Config
	store Store
	auth  Authenticator
	now   func() time.Time
	reg   *ipLimiter
}

// New returns a server.
func New(cfg Config, store Store, auth Authenticator) *Server {
	cfg.Issuer = strings.TrimRight(cfg.Issuer, "/")
	if cfg.Scope == "" {
		cfg.Scope = "calendar"
	}
	if cfg.AccessTTL <= 0 {
		cfg.AccessTTL = time.Hour
	}
	if cfg.RefreshTTL <= 0 {
		cfg.RefreshTTL = 30 * 24 * time.Hour
	}
	if cfg.CodeTTL <= 0 {
		cfg.CodeTTL = 5 * time.Minute
	}
	if cfg.RegistrationsPerHour <= 0 {
		cfg.RegistrationsPerHour = 20
	}
	if cfg.Product == "" {
		cfg.Product = "Calendar"
	}
	return &Server{cfg: cfg, store: store, auth: auth, now: time.Now,
		reg: &ipLimiter{max: cfg.RegistrationsPerHour, window: time.Hour, hits: map[string][]time.Time{}}}
}

// Routes registers the endpoints on app.
func (s *Server) Routes(app fiber.Router) {
	app.Get(MetadataPath, s.metadata)
	app.Post(RegisterPath, s.register)
	app.Get(AuthorizePath, s.authorizePage)
	app.Post(AuthorizePath, s.authorizeSubmit)
	app.Post(TokenPath, s.token)
	app.Post(RevokePath, s.revoke)
}

// Metadata is the RFC 8414 document.
func (s *Server) Metadata() fiber.Map {
	authMethods := []string{"none", "client_secret_post", "client_secret_basic"}
	return fiber.Map{
		"issuer":                                         s.cfg.Issuer,
		"authorization_endpoint":                         s.cfg.Issuer + AuthorizePath,
		"token_endpoint":                                 s.cfg.Issuer + TokenPath,
		"registration_endpoint":                          s.cfg.Issuer + RegisterPath,
		"revocation_endpoint":                            s.cfg.Issuer + RevokePath,
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          authMethods,
		"revocation_endpoint_auth_methods_supported":     authMethods,
		"scopes_supported":                               []string{s.cfg.Scope},
		"authorization_response_iss_parameter_supported": true,
	}
}

func (s *Server) metadata(c *fiber.Ctx) error {
	c.Set("Cache-Control", "public, max-age=3600")
	return c.JSON(s.Metadata())
}

// oauthError answers with an RFC 6749 §5.2 error.
func oauthError(c *fiber.Ctx, status int, code, description string) error {
	c.Set("Cache-Control", "no-store")
	return c.Status(status).JSON(fiber.Map{"error": code, "error_description": description})
}

// randomToken returns n random bytes, base64url without padding.
func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("oauthserver: no randomness: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// hashToken is the stored form of codes, secrets and refresh tokens: hex SHA-256 (the same as
// store.HashAPIKey).
func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

// withQuery adds params to a redirect URI, keeping its own query.
func withQuery(raw string, params map[string]string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	for k, v := range params {
		if v != "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// ipLimiter allows max events per window per IP address.
type ipLimiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string][]time.Time
}

func (l *ipLimiter) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-l.window)
	if len(l.hits) > 10000 { // forget idle addresses
		for k, v := range l.hits {
			if len(v) == 0 || v[len(v)-1].Before(cutoff) {
				delete(l.hits, k)
			}
		}
	}
	kept := l.hits[ip][:0]
	for _, t := range l.hits[ip] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.max {
		l.hits[ip] = kept
		return false
	}
	l.hits[ip] = append(kept, now)
	return true
}
