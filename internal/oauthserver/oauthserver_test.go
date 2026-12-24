package oauthserver

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/enjoys-in/cal-dev/internal/auth"
	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/gofiber/fiber/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// ----- fakes -------------------------------------------------------------------------------

type fakeStore struct {
	mu      sync.Mutex
	clients map[string]*models.OAuthClient
	secrets map[string]string
	codes   map[string]*codeRow
	tokens  map[string]*tokenRow
	users   map[int]*models.User
}

type codeRow struct {
	models.OAuthCode
	used bool
}

type tokenRow struct {
	models.OAuthRefreshToken
	used, revoked bool
}

func newFakeStore() *fakeStore {
	return &fakeStore{clients: map[string]*models.OAuthClient{}, secrets: map[string]string{},
		codes: map[string]*codeRow{}, tokens: map[string]*tokenRow{},
		users: map[int]*models.User{7: {ID: 7, Email: "ann@example.com", Status: "ACTIVE"}}}
}

func (f *fakeStore) CreateOAuthClient(_ context.Context, c *models.OAuthClient, secretHash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c.CreatedAt = time.Now()
	cp := *c
	f.clients[c.ClientID], f.secrets[c.ClientID] = &cp, secretHash
	return nil
}

func (f *fakeStore) GetOAuthClient(_ context.Context, id string) (*models.OAuthClient, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.clients[id]; c != nil {
		cp := *c
		return &cp, f.secrets[id], nil
	}
	return nil, "", nil
}

func (f *fakeStore) CreateOAuthCode(_ context.Context, h string, c *models.OAuthCode) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c.FamilyID == "" {
		c.FamilyID = uuid.NewString()
	}
	f.codes[h] = &codeRow{OAuthCode: *c}
	return nil
}

func (f *fakeStore) ConsumeOAuthCode(_ context.Context, h string) (*models.OAuthCode, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.codes[h]
	switch {
	case r == nil:
		return nil, false, nil
	case r.used:
		cp := r.OAuthCode
		return &cp, true, nil
	case time.Now().After(r.ExpiresAt):
		return nil, false, nil
	}
	r.used = true
	cp := r.OAuthCode
	return &cp, false, nil
}

func (f *fakeStore) CreateOAuthRefreshToken(_ context.Context, h string, t *models.OAuthRefreshToken) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tokens[h] = &tokenRow{OAuthRefreshToken: *t}
	return nil
}

func (f *fakeStore) UseOAuthRefreshToken(_ context.Context, h, clientID string) (*models.OAuthRefreshToken, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.tokens[h]
	if r == nil || r.ClientID != clientID || r.revoked || time.Now().After(r.ExpiresAt) {
		return nil, false, nil
	}
	cp := r.OAuthRefreshToken
	if r.used {
		return &cp, true, nil
	}
	r.used = true
	return &cp, false, nil
}

func (f *fakeStore) RevokeOAuthFamily(_ context.Context, family string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.tokens {
		if r.FamilyID == family {
			r.revoked = true
		}
	}
	return nil
}

func (f *fakeStore) RevokeOAuthRefreshToken(ctx context.Context, h, clientID string) error {
	f.mu.Lock()
	r := f.tokens[h]
	f.mu.Unlock()
	if r != nil && r.ClientID == clientID {
		return f.RevokeOAuthFamily(ctx, r.FamilyID)
	}
	return nil
}

func (f *fakeStore) GetUserByID(_ context.Context, id int) (*models.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u := f.users[id]; u != nil {
		cp := *u
		return &cp, nil
	}
	return nil, nil
}

type fakeAuth struct{ fails int }

func (a *fakeAuth) AuthenticateBasic(_ context.Context, email, password string) (int, int, error) {
	if a.fails >= 3 {
		return 0, 0, &auth.TooManyAttemptsError{RetryAfter: 10 * time.Minute}
	}
	if email == "ann@example.com" && password == "app-pass" {
		return 7, 7, nil
	}
	a.fails++
	return 0, 0, errors.New("auth: invalid credentials")
}

// ----- helpers -----------------------------------------------------------------------------

const (
	issuer   = "https://cal.example.org"
	resource = "https://cal.example.org/mcp"
)

var key = []byte("0123456789abcdef0123456789abcdef")

func newTestServer(t *testing.T) (*fiber.App, *fakeStore, *fakeAuth) {
	t.Helper()
	st, au := newFakeStore(), &fakeAuth{}
	app := fiber.New()
	New(Config{Issuer: issuer + "/", Resource: resource, Key: key, Product: "Test Calendar", PoweredBy: "Enjoys", BrandURL: "https://brand.example", RegistrationsPerHour: 100}, st, au).Routes(app)
	return app, st, au
}

type resp struct {
	status int
	header http.Header
	body   string
	json   map[string]any
}

func do(t *testing.T, app *fiber.App, method, path string, form url.Values, hdr ...string) resp {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := app.Test(req, -1)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	r := resp{status: res.StatusCode, header: res.Header, body: string(b)}
	_ = json.Unmarshal(b, &r.json)
	return r
}

func register(t *testing.T, app *fiber.App, body string) resp {
	t.Helper()
	req := httptest.NewRequest("POST", RegisterPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res, err := app.Test(req, -1)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	r := resp{status: res.StatusCode, header: res.Header, body: string(b)}
	_ = json.Unmarshal(b, &r.json)
	return r
}

func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

const verifier = "a-verifier-that-is-long-enough-to-satisfy-rfc7636-0123456789"

func authParams(clientID, redirect string) url.Values {
	return url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirect}, "state": {"xyz"},
		"code_challenge": {challenge(verifier)}, "code_challenge_method": {"S256"}, "resource": {resource},
		"scope": {"calendar offline_access"},
	}
}

// allow signs in and allows; it returns the code from the redirect.
func allow(t *testing.T, app *fiber.App, clientID, redirect string) string {
	t.Helper()
	form := authParams(clientID, redirect)
	form.Set("email", "ann@example.com")
	form.Set("password", "app-pass")
	form.Set("action", "allow")
	r := do(t, app, "POST", AuthorizePath, form)
	if r.status != 303 {
		t.Fatalf("allow: %d %s", r.status, r.body)
	}
	loc, _ := url.Parse(r.header.Get("Location"))
	q := loc.Query()
	if q.Get("state") != "xyz" || q.Get("iss") != issuer || q.Get("code") == "" {
		t.Fatalf("allow redirect: %s", loc)
	}
	return q.Get("code")
}

// ----- tests -------------------------------------------------------------------------------

func TestMetadata(t *testing.T) {
	app, _, _ := newTestServer(t)
	r := do(t, app, "GET", MetadataPath, nil)
	if r.status != 200 || r.json["issuer"] != issuer || r.json["token_endpoint"] != issuer+TokenPath ||
		r.json["registration_endpoint"] != issuer+RegisterPath || r.json["authorization_response_iss_parameter_supported"] != true {
		t.Fatalf("metadata: %d %v", r.status, r.json)
	}
	if m := r.json["code_challenge_methods_supported"].([]any); len(m) != 1 || m[0] != "S256" {
		t.Fatalf("pkce methods: %v", m)
	}
}

func TestRegister(t *testing.T) {
	app, st, _ := newTestServer(t)

	r := register(t, app, `{"client_name":"Claude","redirect_uris":["https://claude.ai/api/mcp/auth_callback"],"token_endpoint_auth_method":"none"}`)
	if r.status != 201 || r.json["client_id"] == "" || r.json["client_secret"] != nil || r.json["token_endpoint_auth_method"] != "none" {
		t.Fatalf("public client: %d %v", r.status, r.json)
	}
	r = register(t, app, `{"client_name":"Tool","redirect_uris":["http://127.0.0.1:33418/cb","cursor://anysphere.cursor-mcp/oauth/callback"]}`)
	secret, _ := r.json["client_secret"].(string)
	if r.status != 201 || secret == "" || r.json["token_endpoint_auth_method"] != "client_secret_basic" {
		t.Fatalf("confidential client: %d %v", r.status, r.json)
	}
	if st.secrets[r.json["client_id"].(string)] != hashToken(secret) {
		t.Fatal("only the secret's hash is stored")
	}

	for _, bad := range []string{
		`{"redirect_uris":[]}`,
		`{"redirect_uris":["http://evil.example/cb"]}`,
		`{"redirect_uris":["javascript:alert(1)"]}`,
		`{"redirect_uris":["https://x.example/cb#frag"]}`,
		`{"redirect_uris":["/relative"]}`,
	} {
		if r := register(t, app, bad); r.status != 400 || r.json["error"] != "invalid_redirect_uri" {
			t.Fatalf("%s: %d %v", bad, r.status, r.json)
		}
	}
	if r := register(t, app, `{"redirect_uris":["https://x.example/cb"],"grant_types":["client_credentials"]}`); r.status != 400 {
		t.Fatalf("client_credentials must be refused: %d", r.status)
	}
	if r := register(t, app, `not json`); r.status != 400 || r.json["error"] != "invalid_client_metadata" {
		t.Fatalf("bad json: %d %v", r.status, r.json)
	}
}

func TestAuthorizePage(t *testing.T) {
	app, _, _ := newTestServer(t)
	id := register(t, app, `{"client_name":"<b>Evil</b>","redirect_uris":["https://app.example/cb"],"token_endpoint_auth_method":"none"}`).json["client_id"].(string)

	r := do(t, app, "GET", AuthorizePath+"?"+authParams(id, "https://app.example/cb").Encode(), nil)
	if r.status != 200 || !strings.Contains(r.body, "&lt;b&gt;Evil&lt;/b&gt;") || strings.Contains(r.body, "<b>Evil") ||
		!strings.Contains(r.body, "go back to app.example") || !strings.Contains(r.body, `<a href="https://brand.example">Test Calendar</a> · Powered by Enjoys`) ||
		!strings.Contains(r.body, `name="code_challenge"`) {
		t.Fatalf("page: %d\n%s", r.status, r.body)
	}
	if csp := r.header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") || strings.Contains(csp, "form-action") {
		t.Fatalf("csp: %s", csp)
	}

	// Untrusted client or redirect: an error page, never a redirect.
	if r := do(t, app, "GET", AuthorizePath+"?"+authParams("nope", "https://app.example/cb").Encode(), nil); r.status != 400 || r.header.Get("Location") != "" {
		t.Fatalf("unknown client: %d", r.status)
	}
	if r := do(t, app, "GET", AuthorizePath+"?"+authParams(id, "https://evil.example/cb").Encode(), nil); r.status != 400 || r.header.Get("Location") != "" {
		t.Fatalf("unregistered redirect: %d", r.status)
	}
	// Trusted redirect, bad request: back to the app with an error.
	p := authParams(id, "https://app.example/cb")
	p.Del("code_challenge")
	r = do(t, app, "GET", AuthorizePath+"?"+p.Encode(), nil)
	if loc := r.header.Get("Location"); r.status != 303 || !strings.Contains(loc, "error=invalid_request") || !strings.Contains(loc, "state=xyz") {
		t.Fatalf("no pkce: %d %s", r.status, loc)
	}
	p = authParams(id, "https://app.example/cb")
	p.Set("resource", "https://other.example/mcp")
	if loc := do(t, app, "GET", AuthorizePath+"?"+p.Encode(), nil).header.Get("Location"); !strings.Contains(loc, "error=invalid_target") {
		t.Fatalf("wrong resource: %s", loc)
	}
}

func TestAuthorizeSubmit(t *testing.T) {
	app, _, au := newTestServer(t)
	id := register(t, app, `{"client_name":"App","redirect_uris":["http://127.0.0.1:4000/cb"],"token_endpoint_auth_method":"none"}`).json["client_id"].(string)

	// loopback redirect on another port is the same app (RFC 8252 §7.3)
	redirect := "http://127.0.0.1:51234/cb"
	form := authParams(id, redirect)
	form.Set("action", "deny")
	r := do(t, app, "POST", AuthorizePath, form)
	if loc := r.header.Get("Location"); r.status != 303 || !strings.HasPrefix(loc, redirect+"?") || !strings.Contains(loc, "error=access_denied") {
		t.Fatalf("deny: %d %s", r.status, loc)
	}

	form = authParams(id, redirect)
	form.Set("action", "allow")
	form.Set("email", "ann@example.com")
	form.Set("password", "wrong")
	if r := do(t, app, "POST", AuthorizePath, form); r.status != 401 || !strings.Contains(r.body, "Wrong email or app password") || !strings.Contains(r.body, `value="ann@example.com"`) {
		t.Fatalf("wrong password: %d", r.status)
	}
	if code := allow(t, app, id, redirect); code == "" {
		t.Fatal("no code")
	}
	au.fails = 3
	if r := do(t, app, "POST", AuthorizePath, form); r.status != 429 || r.header.Get("Retry-After") == "" {
		t.Fatalf("lockout: %d", r.status)
	}
}

func TestTokenFlow(t *testing.T) {
	app, st, _ := newTestServer(t)
	redirect := "https://app.example/cb"
	id := register(t, app, `{"client_name":"App","redirect_uris":["https://app.example/cb"],"token_endpoint_auth_method":"none"}`).json["client_id"].(string)
	code := allow(t, app, id, redirect)

	exchange := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {id},
		"redirect_uri": {redirect}, "code_verifier": {verifier + "x"}}
	if r := do(t, app, "POST", TokenPath, exchange); r.status != 400 || r.json["error"] != "invalid_grant" {
		t.Fatalf("wrong verifier: %d %v", r.status, r.json)
	}
	// the failed attempt used the code up: a new one is needed
	code = allow(t, app, id, redirect)
	exchange.Set("code", code)
	exchange.Set("code_verifier", verifier)
	r := do(t, app, "POST", TokenPath, exchange)
	if r.status != 200 || r.json["token_type"] != "Bearer" || r.json["expires_in"] != float64(3600) || r.json["scope"] != "calendar" ||
		r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("exchange: %d %v", r.status, r.json)
	}
	access, refresh := r.json["access_token"].(string), r.json["refresh_token"].(string)

	tok, err := jwt.Parse(access, func(*jwt.Token) (any, error) { return key, nil },
		jwt.WithAudience(resource), jwt.WithIssuer(issuer), jwt.WithValidMethods([]string{"HS256"}))
	if err != nil {
		t.Fatal(err)
	}
	claims := tok.Claims.(jwt.MapClaims)
	if tok.Header["typ"] != "at+jwt" || claims["email"] != "ann@example.com" || claims["sub"] != "7" || claims["client_id"] != id {
		t.Fatalf("access token: %v %v", tok.Header, claims)
	}

	// Code reuse: refused, and the tokens it gave are revoked.
	if r := do(t, app, "POST", TokenPath, exchange); r.status != 400 || r.json["error"] != "invalid_grant" {
		t.Fatalf("code reuse: %d %v", r.status, r.json)
	}
	ref := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {id}}
	if r := do(t, app, "POST", TokenPath, ref); r.status != 400 {
		t.Fatalf("refresh after code reuse must fail: %d %v", r.status, r.json)
	}

	// A fresh sign-in: refresh rotates; replaying the old refresh token ends the sign-in.
	exchange.Set("code", allow(t, app, id, redirect))
	r = do(t, app, "POST", TokenPath, exchange)
	refresh = r.json["refresh_token"].(string)
	ref.Set("refresh_token", refresh)
	r = do(t, app, "POST", TokenPath, ref)
	if r.status != 200 || r.json["refresh_token"] == refresh {
		t.Fatalf("refresh: %d %v", r.status, r.json)
	}
	newRefresh := r.json["refresh_token"].(string)
	if r := do(t, app, "POST", TokenPath, ref); r.status != 400 || !strings.Contains(r.json["error_description"].(string), "already used") {
		t.Fatalf("replayed refresh: %d %v", r.status, r.json)
	}
	ref.Set("refresh_token", newRefresh)
	if r := do(t, app, "POST", TokenPath, ref); r.status != 400 {
		t.Fatalf("the newer token must be revoked too: %d", r.status)
	}

	// Another client cannot use the token; an inactive account cannot refresh.
	other := register(t, app, `{"redirect_uris":["https://other.example/cb"],"token_endpoint_auth_method":"none"}`).json["client_id"].(string)
	exchange.Set("code", allow(t, app, id, redirect))
	refresh = do(t, app, "POST", TokenPath, exchange).json["refresh_token"].(string)
	if r := do(t, app, "POST", TokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {other}}); r.status != 400 {
		t.Fatalf("other client: %d", r.status)
	}
	st.users[7].Status = "SUSPENDED"
	if r := do(t, app, "POST", TokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {id}}); r.status != 400 || r.json["error_description"] != "the account is not active" {
		t.Fatalf("inactive account: %d %v", r.status, r.json)
	}
}

func TestConfidentialClientAndRevoke(t *testing.T) {
	app, _, _ := newTestServer(t)
	redirect := "https://app.example/cb"
	reg := register(t, app, `{"redirect_uris":["https://app.example/cb"],"token_endpoint_auth_method":"client_secret_basic"}`).json
	id, secret := reg["client_id"].(string), reg["client_secret"].(string)
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(id)+":"+url.QueryEscape(secret)))
	wrong := "Basic " + base64.StdEncoding.EncodeToString([]byte(id+":nope"))

	exchange := url.Values{"grant_type": {"authorization_code"}, "code": {allow(t, app, id, redirect)}, "code_verifier": {verifier}}
	if r := do(t, app, "POST", TokenPath, exchange, "Authorization", wrong); r.status != 401 || r.json["error"] != "invalid_client" || r.header.Get("WWW-Authenticate") == "" {
		t.Fatalf("wrong secret: %d %v", r.status, r.json)
	}
	exchange.Set("client_id", id) // no secret at all
	if r := do(t, app, "POST", TokenPath, exchange); r.status != 401 {
		t.Fatalf("missing secret: %d", r.status)
	}
	exchange.Del("client_id")
	r := do(t, app, "POST", TokenPath, exchange, "Authorization", basic)
	if r.status != 200 {
		t.Fatalf("basic: %d %v", r.status, r.json)
	}
	refresh := r.json["refresh_token"].(string)

	if r := do(t, app, "POST", RevokePath, url.Values{"token": {refresh}}, "Authorization", basic); r.status != 200 {
		t.Fatalf("revoke: %d", r.status)
	}
	if r := do(t, app, "POST", TokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}}, "Authorization", basic); r.status != 400 {
		t.Fatalf("revoked token must fail: %d", r.status)
	}
	if r := do(t, app, "POST", TokenPath, url.Values{"grant_type": {"password"}}, "Authorization", basic); r.json["error"] != "unsupported_grant_type" {
		t.Fatalf("password grant: %v", r.json)
	}
}

func TestPKCE(t *testing.T) {
	if !pkceMatches(verifier, challenge(verifier)) {
		t.Fatal("good verifier")
	}
	if pkceMatches("short", challenge("short")) {
		t.Fatal("a verifier under 43 characters must fail")
	}
	bad := strings.Repeat("a", 42) + "!"
	if pkceMatches(bad, challenge(bad)) {
		t.Fatal("characters outside the unreserved set must fail")
	}
}

func TestRegistrationLimit(t *testing.T) {
	st := newFakeStore()
	app := fiber.New()
	New(Config{Issuer: issuer, Resource: resource, Key: key, RegistrationsPerHour: 2}, st, &fakeAuth{}).Routes(app)
	for i, want := range []int{201, 400, 429} { // refused registrations count too
		body := `{"redirect_uris":["https://x.example/cb"]}`
		if i == 1 {
			body = `{"redirect_uris":["http://x.example/cb"]}`
		}
		if r := register(t, app, body); r.status != want {
			t.Fatalf("registration %d: %d, want %d", i+1, r.status, want)
		}
	}
	l := &ipLimiter{max: 1, window: time.Hour, hits: map[string][]time.Time{}}
	now := time.Now()
	if !l.allow("a", now) || l.allow("a", now) || !l.allow("b", now) || !l.allow("a", now.Add(61*time.Minute)) {
		t.Fatal("limiter")
	}
}
