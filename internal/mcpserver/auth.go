package mcpserver

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/enjoys-in/cal-dev/internal/auth"
	"github.com/enjoys-in/cal-dev/internal/driver"
	"github.com/golang-jwt/jwt/v5"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Identity is the CalDev account a tool call runs as, resolved from the request's bearer token.
type Identity struct {
	UserID   int
	TenantID int
	Email    string
}

// identityKey holds the Identity in TokenInfo.Extra.
const identityKey = "caldev.identity"

// APIKeyPrefix starts every personal MCP API key: issued by Airsend (checked with it) or, in
// standalone mode, by CalDev (POST /api/mcp-keys, checked in CalDev's database).
const APIKeyPrefix = "as_mcp_"

// KeyInfo is the answer about an MCP API key (from the driver: airsend-api, CalDev's own table, ...).
type KeyInfo = driver.KeyInfo

// KeyChecker asks the driver about an MCP API key. An error means it could not be asked
// (the request then fails with 500, not 401, so clients do not drop a valid key).
type KeyChecker func(ctx context.Context, key string) (KeyInfo, error)

// VerifierConfig says which bearer credentials /mcp accepts. Every kind ends in the same
// check: an active CalDev account for the credential's email.
type VerifierConfig struct {
	Auth *auth.Service

	// OAuth access tokens issued by airsend-api to MCP clients (Claude, ChatGPT, ...): HS256 JWTs
	// with header typ "at+jwt", signed with AccessTokenKey (see the function of that name). iss
	// must be one of Issuers (MCP_AUTHORIZATION_SERVERS), aud must be Resource (this endpoint's
	// URL) and scope must contain Scope. A nil key refuses access tokens.
	AccessTokenKey []byte
	// PreviousAccessTokenKeys are derived the same way from each AUTH_JWT_SECRET_PREVIOUS entry
	// (rotation): tokens signed with them still verify. New tokens use AccessTokenKey only.
	PreviousAccessTokenKeys [][]byte
	Issuers                 []string
	Resource                string
	Scope                   string

	// CheckKey verifies personal API keys (as_mcp_...); nil refuses them.
	CheckKey KeyChecker
	// NoKeyCache asks CheckKey on every request instead of caching its answers (keys checked in
	// CalDev's own database: a revoked key stops at once).
	NoKeyCache bool

	// resolveUser replaces Auth.ResolveUserFromToken in tests.
	resolveUser func(context.Context, *auth.Claims) (*auth.ResolvedAuth, error)
}

// DefaultAccessTokenKeyLabel must match ACCESS_TOKEN_KEY_LABEL in airsend-api (src/modules/mcp);
// MCP_ACCESS_TOKEN_KEY_LABEL changes it.
const DefaultAccessTokenKeyLabel = "airsend:mcp:access-token:v1"

// AccessTokenKey derives the key MCP access tokens are signed with from the JWT secret every
// Airsend service shares (AUTH_JWT_SECRET here, JWT_SECRET_TOKEN in airsend-api):
// HMAC-SHA256(secret, label). Nothing new to configure, yet it is not the login secret itself,
// so an access token given to an AI client never verifies as an Airsend login. nil for an empty
// secret.
func AccessTokenKey(sharedSecret string) []byte {
	return AccessTokenKeyWithLabel(sharedSecret, DefaultAccessTokenKeyLabel)
}

// AccessTokenKeyWithLabel is AccessTokenKey with another label (MCP_ACCESS_TOKEN_KEY_LABEL). nil
// when the secret or the label is empty.
func AccessTokenKeyWithLabel(sharedSecret, label string) []byte {
	if sharedSecret == "" || label == "" {
		return nil
	}
	mac := hmac.New(sha256.New, []byte(sharedSecret))
	mac.Write([]byte(label))
	return mac.Sum(nil)
}

// Verifier accepts, as Authorization: Bearer <credential>:
//   - an MCP OAuth access token from airsend-api (see VerifierConfig);
//   - a personal MCP API key (as_mcp_...), checked with airsend-api and cached briefly;
//   - an Airsend login JWT, checked exactly like the JMAP API (direct use, development).
func Verifier(cfg VerifierConfig) mcpauth.TokenVerifier {
	keys := &keyCache{check: cfg.CheckKey, noCache: cfg.NoKeyCache, entries: map[[32]byte]keyEntry{}}
	return func(ctx context.Context, token string, r *http.Request) (*mcpauth.TokenInfo, error) {
		var (
			email string
			exp   time.Time
			kind  string
		)
		switch {
		case strings.HasPrefix(token, APIKeyPrefix):
			kind = "api_key"
			info, err := keys.lookup(ctx, token)
			if err != nil {
				log.Printf("mcp: API key check failed: %v", err)
				return nil, errors.New("could not check the API key, retry later")
			}
			if !info.Active || (cfg.Scope != "" && info.Scope != cfg.Scope) {
				return nil, reject(r, kind, "", "inactive key", "invalid, revoked or expired API key")
			}
			email, exp = info.Email, info.Exp

		case isAccessToken(token):
			kind = "oauth"
			claims, err := cfg.parseAccessToken(token)
			if err != nil {
				return nil, reject(r, kind, "", err.Error(), "invalid or expired access token")
			}
			email = claims.email
			exp = claims.exp

		default:
			kind = "airsend_jwt"
			claims, err := cfg.Auth.ValidateToken(token)
			if err != nil {
				return nil, reject(r, kind, "", err.Error(), "invalid or expired token")
			}
			if claims.ExpiresAt != nil {
				exp = claims.ExpiresAt.Time
			}
			// As in the JMAP API: by email, or by user id for tokens without one.
			return cfg.resolve(ctx, r, kind, claims, exp)
		}
		return cfg.resolve(ctx, r, kind, &auth.Claims{Email: email}, exp)
	}
}

// resolve maps the credential's claims to an active CalDev account.
func (cfg VerifierConfig) resolve(ctx context.Context, r *http.Request, kind string, claims *auth.Claims, exp time.Time) (*mcpauth.TokenInfo, error) {
	resolveUser := cfg.resolveUser
	if resolveUser == nil {
		resolveUser = cfg.Auth.ResolveUserFromToken
	}
	resolved, err := resolveUser(ctx, claims)
	if errors.Is(err, auth.ErrUserNotFound) || errors.Is(err, auth.ErrAccountInactive) {
		return nil, reject(r, kind, claims.Email, err.Error(), "no active calendar account for this credential")
	}
	if err != nil {
		log.Printf("mcp: account lookup for %q failed: %v", claims.Email, err)
		return nil, errors.New("account lookup failed, retry later")
	}
	return &mcpauth.TokenInfo{
		UserID:     strconv.Itoa(resolved.UserID),
		Expiration: exp,
		Extra: map[string]any{identityKey: Identity{
			UserID:   resolved.UserID,
			TenantID: resolved.TenantID,
			Email:    resolved.Email,
		}},
	}, nil
}

// reject logs why a credential was refused and returns the 401 error the client sees.
func reject(r *http.Request, kind, email, cause, public string) error {
	log.Printf("mcp: 401 ip=%s kind=%s email=%q cause=%s", r.RemoteAddr, kind, email, cause)
	return fmt.Errorf("%w: %s", mcpauth.ErrInvalidToken, public)
}

// isAccessToken reports whether token is a JWT whose header says it is an OAuth access token
// (typ at+jwt, RFC 9068). Airsend login JWTs carry typ JWT.
func isAccessToken(token string) bool {
	t, _, err := jwt.NewParser().ParseUnverified(token, jwt.MapClaims{})
	if err != nil {
		return false
	}
	typ, _ := t.Header["typ"].(string)
	return strings.EqualFold(typ, "at+jwt")
}

type accessClaims struct {
	email string
	exp   time.Time
}

// parseAccessToken verifies an MCP OAuth access token.
func (cfg VerifierConfig) parseAccessToken(token string) (accessClaims, error) {
	if len(cfg.AccessTokenKey) == 0 {
		return accessClaims{}, errors.New("no access-token key (AUTH_JWT_SECRET is empty)")
	}
	mc := jwt.MapClaims{}
	keys := jwt.VerificationKeySet{Keys: []jwt.VerificationKey{cfg.AccessTokenKey}}
	for _, k := range cfg.PreviousAccessTokenKeys {
		if len(k) > 0 {
			keys.Keys = append(keys.Keys, k)
		}
	}
	_, err := jwt.ParseWithClaims(token, mc, func(*jwt.Token) (any, error) { return keys, nil },
		jwt.WithValidMethods([]string{"HS256"}),
		jwt.WithAudience(cfg.Resource),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(30*time.Second),
	)
	if err != nil {
		return accessClaims{}, err
	}
	iss, _ := mc.GetIssuer()
	if !slices.Contains(cfg.Issuers, strings.TrimRight(iss, "/")) {
		return accessClaims{}, fmt.Errorf("issuer %q is not an MCP_AUTHORIZATION_SERVERS entry", iss)
	}
	scope, _ := mc["scope"].(string)
	if cfg.Scope != "" && !slices.Contains(strings.Fields(scope), cfg.Scope) {
		return accessClaims{}, fmt.Errorf("scope %q lacks %q", scope, cfg.Scope)
	}
	email, _ := mc["email"].(string)
	if !strings.Contains(email, "@") {
		return accessClaims{}, errors.New("no email claim")
	}
	exp, _ := mc.GetExpirationTime()
	return accessClaims{email: email, exp: exp.Time}, nil
}

// keyCache remembers airsend-api's answers about API keys briefly, so a busy client does not
// cost a call per request. A revoked key keeps working at most keyCacheTTL.
type keyCache struct {
	check   KeyChecker
	noCache bool
	mu      sync.Mutex
	entries map[[32]byte]keyEntry // sha256(key) → answer
}

type keyEntry struct {
	info    KeyInfo
	expires time.Time
}

const (
	keyCacheTTL      = 60 * time.Second
	keyCacheNegative = 15 * time.Second
	keyCacheMax      = 10000
)

func (c *keyCache) lookup(ctx context.Context, key string) (KeyInfo, error) {
	if c.check == nil {
		return KeyInfo{}, nil // API keys not enabled: inactive
	}
	h := sha256.Sum256([]byte(key))
	now := time.Now()
	c.mu.Lock()
	if e, ok := c.entries[h]; ok && !c.noCache && now.Before(e.expires) {
		c.mu.Unlock()
		return e.info, nil
	}
	c.mu.Unlock()

	info, err := c.check(ctx, key)
	if err != nil {
		return KeyInfo{}, err
	}
	if info.Active && !info.Exp.IsZero() && !now.Before(info.Exp) {
		info.Active = false
	}
	if c.noCache {
		return info, nil
	}
	ttl := keyCacheNegative
	if info.Active {
		ttl = keyCacheTTL
	}
	c.mu.Lock()
	if len(c.entries) >= keyCacheMax {
		c.entries = make(map[[32]byte]keyEntry)
	}
	c.entries[h] = keyEntry{info: info, expires: now.Add(ttl)}
	c.mu.Unlock()
	return info, nil
}

// identityFrom returns the caller of a tool request, set by Verifier.
func identityFrom(req *mcp.CallToolRequest) (Identity, bool) {
	if req == nil || req.Extra == nil || req.Extra.TokenInfo == nil {
		return Identity{}, false
	}
	id, ok := req.Extra.TokenInfo.Extra[identityKey].(Identity)
	return id, ok && id.UserID != 0
}
