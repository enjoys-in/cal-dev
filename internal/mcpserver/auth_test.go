package mcpserver

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/enjoys-in/cal-dev/internal/auth"
	"github.com/enjoys-in/cal-dev/internal/config"
	"github.com/golang-jwt/jwt/v5"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
)

const (
	testLoginSecret = "login-secret-0123456789abcdef"
	testIssuer      = "https://api.airsend.in"
	testResource    = "https://cal.example/mcp"
)

func testVerifierConfig(check KeyChecker) VerifierConfig {
	return VerifierConfig{
		Auth:           auth.NewService(nil, &config.AuthConfig{JWTSecret: testLoginSecret, JWTIssuer: "ENJOYS", RequireExp: true}),
		AccessTokenKey: AccessTokenKey(testLoginSecret),
		Issuers:        []string{testIssuer},
		Resource:       testResource,
		Scope:          "calendar",
		CheckKey:       check,
		resolveUser: func(_ context.Context, c *auth.Claims) (*auth.ResolvedAuth, error) {
			if c.Email == "gone@airsend.in" {
				return nil, auth.ErrAccountInactive
			}
			return &auth.ResolvedAuth{UserID: 7, TenantID: 7, Email: strings.ToLower(c.Email)}, nil
		},
	}
}

// accessToken signs like airsend-api; key is AccessTokenKey(testLoginSecret) unless a test
// passes another.
func accessToken(t *testing.T, mutate func(jwt.MapClaims), key []byte) string {
	t.Helper()
	claims := jwt.MapClaims{
		"iss": testIssuer, "aud": testResource, "sub": "7", "email": "me@airsend.in",
		"scope": "calendar", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
	}
	if mutate != nil {
		mutate(claims)
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	tok.Header["typ"] = "at+jwt"
	s, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func verify(cfg VerifierConfig, token string) (*mcpauth.TokenInfo, error) {
	return Verifier(cfg)(context.Background(), token, httptest.NewRequest("POST", "/mcp", nil))
}

func TestVerifierAcceptsMCPAccessToken(t *testing.T) {
	info, err := verify(testVerifierConfig(nil), accessToken(t, nil, AccessTokenKey(testLoginSecret)))
	if err != nil {
		t.Fatal(err)
	}
	id := info.Extra[identityKey].(Identity)
	if id.UserID != 7 || id.Email != "me@airsend.in" || info.Expiration.IsZero() {
		t.Fatalf("info = %+v", info)
	}
}

func TestVerifierRejectsBadAccessTokens(t *testing.T) {
	cases := map[string]string{
		"raw login secret": accessToken(t, nil, []byte(testLoginSecret)),
		"other audience":   accessToken(t, func(c jwt.MapClaims) { c["aud"] = "https://tasks.example/mcp" }, AccessTokenKey(testLoginSecret)),
		"other issuer":     accessToken(t, func(c jwt.MapClaims) { c["iss"] = "https://evil.example" }, AccessTokenKey(testLoginSecret)),
		"no scope":         accessToken(t, func(c jwt.MapClaims) { c["scope"] = "tasks" }, AccessTokenKey(testLoginSecret)),
		"expired":          accessToken(t, func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Hour).Unix() }, AccessTokenKey(testLoginSecret)),
		"no exp":           accessToken(t, func(c jwt.MapClaims) { delete(c, "exp") }, AccessTokenKey(testLoginSecret)),
		"inactive":         accessToken(t, func(c jwt.MapClaims) { c["email"] = "gone@airsend.in" }, AccessTokenKey(testLoginSecret)),
	}
	for name, tok := range cases {
		if _, err := verify(testVerifierConfig(nil), tok); !errors.Is(err, mcpauth.ErrInvalidToken) {
			t.Errorf("%s: err = %v, want ErrInvalidToken", name, err)
		}
	}
	cfg := testVerifierConfig(nil)
	cfg.AccessTokenKey = nil
	if _, err := verify(cfg, accessToken(t, nil, AccessTokenKey(testLoginSecret))); !errors.Is(err, mcpauth.ErrInvalidToken) {
		t.Errorf("without a key: err = %v", err)
	}
}

func TestVerifierAPIKeyIsCheckedAndCached(t *testing.T) {
	var calls atomic.Int32
	check := func(_ context.Context, key string) (KeyInfo, error) {
		calls.Add(1)
		switch key {
		case "as_mcp_good":
			return KeyInfo{Active: true, Email: "me@airsend.in", Scope: "calendar"}, nil
		case "as_mcp_tasks":
			return KeyInfo{Active: true, Email: "me@airsend.in", Scope: "tasks"}, nil
		case "as_mcp_down":
			return KeyInfo{}, errors.New("connection refused")
		}
		return KeyInfo{}, nil
	}
	v := Verifier(testVerifierConfig(check))
	r := httptest.NewRequest("POST", "/mcp", nil)
	for i := 0; i < 3; i++ {
		info, err := v(context.Background(), "as_mcp_good", r)
		if err != nil || info.Extra[identityKey].(Identity).Email != "me@airsend.in" {
			t.Fatalf("good key: %v %+v", err, info)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("airsend-api asked %d times, want 1 (cached)", calls.Load())
	}
	for _, key := range []string{"as_mcp_unknown", "as_mcp_tasks"} {
		if _, err := v(context.Background(), key, r); !errors.Is(err, mcpauth.ErrInvalidToken) {
			t.Errorf("%s: err = %v, want ErrInvalidToken", key, err)
		}
	}
	// airsend-api unreachable: not a 401 (the client must not drop a good key)
	if _, err := v(context.Background(), "as_mcp_down", r); err == nil || errors.Is(err, mcpauth.ErrInvalidToken) {
		t.Errorf("down: err = %v, want a non-401 error", err)
	}
	if _, err := verify(testVerifierConfig(nil), "as_mcp_good"); !errors.Is(err, mcpauth.ErrInvalidToken) {
		t.Errorf("keys disabled: err = %v", err)
	}
}

func TestVerifierStillAcceptsAirsendLoginJWT(t *testing.T) {
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"iss": "ENJOYS", "email": "me@airsend.in", "exp": time.Now().Add(time.Hour).Unix(),
	})
	s, _ := tok.SignedString([]byte(testLoginSecret))
	if _, err := verify(testVerifierConfig(nil), s); err != nil {
		t.Fatal(err)
	}
	// An MCP access token must never pass as a login token, and vice versa.
	login := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"iss": "ENJOYS", "email": "me@airsend.in", "exp": time.Now().Add(time.Hour).Unix()})
	login.Header["typ"] = "at+jwt"
	forged, _ := login.SignedString([]byte(testLoginSecret))
	if _, err := verify(testVerifierConfig(nil), forged); !errors.Is(err, mcpauth.ErrInvalidToken) {
		t.Errorf("login-signed at+jwt: err = %v", err)
	}
}

func TestAccessTokenKeyLabel(t *testing.T) {
	if string(AccessTokenKey(testLoginSecret)) != string(AccessTokenKeyWithLabel(testLoginSecret, DefaultAccessTokenKeyLabel)) {
		t.Fatal("AccessTokenKey must use the default label")
	}
	if AccessTokenKeyWithLabel(testLoginSecret, "") != nil || AccessTokenKeyWithLabel("", "x") != nil {
		t.Fatal("an empty secret or label gives no key")
	}
	cfg := testVerifierConfig(nil)
	cfg.AccessTokenKey = AccessTokenKeyWithLabel(testLoginSecret, "acme:mcp:v1")
	if _, err := verify(cfg, accessToken(t, nil, AccessTokenKeyWithLabel(testLoginSecret, "acme:mcp:v1"))); err != nil {
		t.Fatalf("custom label: %v", err)
	}
	if _, err := verify(cfg, accessToken(t, nil, AccessTokenKey(testLoginSecret))); !errors.Is(err, mcpauth.ErrInvalidToken) {
		t.Fatalf("token signed under the default label must fail with a custom one: err = %v", err)
	}
}

func TestVerifierNoKeyCache(t *testing.T) {
	active := true
	var calls int
	check := func(context.Context, string) (KeyInfo, error) {
		calls++
		return KeyInfo{Active: active, Email: "me@airsend.in", Scope: "calendar"}, nil
	}
	cfg := testVerifierConfig(check)
	cfg.NoKeyCache = true
	v := Verifier(cfg)
	r := httptest.NewRequest("POST", "/mcp", nil)
	if _, err := v(context.Background(), "as_mcp_good", r); err != nil {
		t.Fatal(err)
	}
	active = false // revoked in the database
	if _, err := v(context.Background(), "as_mcp_good", r); !errors.Is(err, mcpauth.ErrInvalidToken) {
		t.Fatalf("revoked key must fail at once: %v", err)
	}
	if calls != 2 {
		t.Fatalf("checked %d times, want 2 (no cache)", calls)
	}
}

func TestAccessTokenKeyRotation(t *testing.T) {
	const previous = "previous-login-secret-0123456789abcdef"
	cfg := testVerifierConfig(nil)
	cfg.PreviousAccessTokenKeys = [][]byte{nil, AccessTokenKey(previous)}
	for name, key := range map[string][]byte{"primary": AccessTokenKey(testLoginSecret), "previous": AccessTokenKey(previous)} {
		if _, err := verify(cfg, accessToken(t, nil, key)); err != nil {
			t.Fatalf("%s-derived access token rejected: %v", name, err)
		}
	}
	for name, tok := range map[string]string{
		"unknown secret":      accessToken(t, nil, AccessTokenKey("unknown-login-secret-0123456789abcdef")),
		"raw previous secret": accessToken(t, nil, []byte(previous)),
		"expired, previous":   accessToken(t, func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Hour).Unix() }, AccessTokenKey(previous)),
		"other aud, previous": accessToken(t, func(c jwt.MapClaims) { c["aud"] = "https://tasks.example/mcp" }, AccessTokenKey(previous)),
	} {
		if _, err := verify(cfg, tok); !errors.Is(err, mcpauth.ErrInvalidToken) {
			t.Errorf("%s: want ErrInvalidToken, got %v", name, err)
		}
	}
	if _, err := verify(testVerifierConfig(nil), accessToken(t, nil, AccessTokenKey(previous))); err == nil {
		t.Fatal("previous-derived token accepted without PreviousAccessTokenKeys")
	}
}
