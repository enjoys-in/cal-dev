package oauthserver

import (
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/url"
	"strings"

	"github.com/enjoys-in/cal-dev/internal/auth"
	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/gofiber/fiber/v2"
)

// authRequest is a checked authorization request.
type authRequest struct {
	client      *models.OAuthClient
	RedirectURI string
	State       string
	Challenge   string
	Resource    string
}

// requestError is a problem with an authorization request. With redirect set it goes back to the
// client (error, error_description, state, iss); without, the client or its redirect URI cannot
// be trusted and the user sees an error page instead.
type requestError struct {
	redirect    bool
	code        string
	description string
}

func (e *requestError) Error() string { return e.code + ": " + e.description }

// parseAuthRequest checks the parameters of GET and POST /oauth/authorize.
func (s *Server) parseAuthRequest(c *fiber.Ctx, get func(string) string) (*authRequest, *requestError) {
	clientID := get("client_id")
	if clientID == "" {
		return nil, &requestError{code: "invalid_request", description: "client_id is missing"}
	}
	client, _, err := s.store.GetOAuthClient(c.UserContext(), clientID)
	if err != nil {
		log.Printf("oauth: authorize: client %s: %v", clientID, err)
		return nil, &requestError{code: "server_error", description: "please try again"}
	}
	if client == nil {
		return nil, &requestError{code: "invalid_client", description: "this app is not registered here; remove it and connect again"}
	}
	redirect := get("redirect_uri")
	if redirect == "" {
		if len(client.RedirectURIs) != 1 {
			return nil, &requestError{code: "invalid_request", description: "redirect_uri is missing"}
		}
		redirect = client.RedirectURIs[0]
	} else if r, ok := matchRedirectURI(client.RedirectURIs, redirect); ok {
		redirect = r
	} else {
		return nil, &requestError{code: "invalid_request", description: "redirect_uri is not one the app registered"}
	}

	req := &authRequest{client: client, RedirectURI: redirect, State: get("state")}
	// From here on errors go back to the app.
	if get("response_type") != "code" {
		return req, &requestError{redirect: true, code: "unsupported_response_type", description: "response_type must be code"}
	}
	req.Challenge = get("code_challenge")
	if req.Challenge == "" || get("code_challenge_method") != "S256" {
		return req, &requestError{redirect: true, code: "invalid_request", description: "PKCE is required: code_challenge with code_challenge_method S256"}
	}
	if len(req.Challenge) < 43 || len(req.Challenge) > 128 {
		return req, &requestError{redirect: true, code: "invalid_request", description: "code_challenge must be 43 to 128 characters"}
	}
	req.Resource = s.cfg.Resource
	if r := strings.TrimRight(get("resource"), "/"); r != "" && r != s.cfg.Resource {
		return req, &requestError{redirect: true, code: "invalid_target", description: "resource must be " + s.cfg.Resource}
	}
	// The scope granted is always the calendar; other requested scopes are left out (RFC 6749
	// §3.3), and the token response says what was granted.
	return req, nil
}

// fail answers a bad request: back to the app when it can be trusted, else an error page.
func (s *Server) fail(c *fiber.Ctx, req *authRequest, e *requestError) error {
	if e.redirect && req != nil {
		return c.Redirect(withQuery(req.RedirectURI, map[string]string{
			"error": e.code, "error_description": e.description, "state": req.State, "iss": s.cfg.Issuer,
		}), fiber.StatusSeeOther)
	}
	status := 400
	if e.code == "server_error" {
		status = 500
	}
	return s.render(c, status, pageData{Product: s.cfg.Product, Fatal: e.description})
}

// authorizePage: GET /oauth/authorize — the sign-in and consent form.
func (s *Server) authorizePage(c *fiber.Ctx) error {
	// copies: Fiber's values point into a buffer that is reused after the handler
	req, e := s.parseAuthRequest(c, func(k string) string { return strings.Clone(c.Query(k)) })
	if e != nil {
		return s.fail(c, req, e)
	}
	return s.render(c, 200, s.pageFor(req, "", ""))
}

// authorizeSubmit: POST /oauth/authorize — Cancel, or email + app password and Allow.
func (s *Server) authorizeSubmit(c *fiber.Ctx) error {
	req, e := s.parseAuthRequest(c, func(k string) string { return strings.Clone(c.FormValue(k)) })
	if e != nil {
		return s.fail(c, req, e)
	}
	if c.FormValue("action") != "allow" {
		return s.fail(c, req, &requestError{redirect: true, code: "access_denied", description: "the user did not allow access"})
	}

	// copies: the auth lockout keeps the email after the handler returns
	email := strings.Clone(strings.TrimSpace(c.FormValue("email")))
	password := strings.Clone(c.FormValue("password"))
	if email == "" || password == "" {
		return s.render(c, 400, s.pageFor(req, email, "Enter your email and an app password."))
	}
	userID, _, err := s.auth.AuthenticateBasic(c.UserContext(), email, password)
	if err != nil {
		var many *auth.TooManyAttemptsError
		switch {
		case errors.As(err, &many):
			mins := int(many.RetryAfter.Minutes()) + 1
			c.Set("Retry-After", fmt.Sprint(int(many.RetryAfter.Seconds())+1))
			return s.render(c, 429, s.pageFor(req, email, fmt.Sprintf("Too many failed sign-ins. Try again in %d minutes.", mins)))
		case errors.Is(err, auth.ErrAccountInactive):
			return s.render(c, 403, s.pageFor(req, email, "This account cannot use the calendar."))
		default:
			return s.render(c, 401, s.pageFor(req, email, "Wrong email or app password."))
		}
	}

	code := randomToken(32)
	rec := &models.OAuthCode{
		ClientID:      req.client.ClientID,
		UserID:        userID,
		RedirectURI:   req.RedirectURI,
		CodeChallenge: req.Challenge,
		Scope:         s.cfg.Scope,
		Resource:      req.Resource,
		ExpiresAt:     s.now().Add(s.cfg.CodeTTL),
	}
	if err := s.store.CreateOAuthCode(c.UserContext(), hashToken(code), rec); err != nil {
		log.Printf("oauth: store code for user %d: %v", userID, err)
		return s.render(c, 500, s.pageFor(req, email, "Something went wrong. Please try again."))
	}
	log.Printf("oauth: user %d allowed client %s", userID, req.client.ClientID)
	return c.Redirect(withQuery(req.RedirectURI, map[string]string{
		"code": code, "state": req.State, "iss": s.cfg.Issuer,
	}), fiber.StatusSeeOther)
}

// ----- page --------------------------------------------------------------------------------

type pageData struct {
	Product     string
	PoweredBy   string
	BrandURL    string
	Fatal       string // an error page instead of the form
	ClientName  string
	Destination string
	Error       string
	Email       string
	Hidden      map[string]string
	Action      string
}

func (s *Server) pageFor(req *authRequest, email, msg string) pageData {
	name := req.client.ClientName
	if name == "" {
		name = "An app"
	}
	return pageData{
		Product:     s.cfg.Product,
		ClientName:  name,
		Destination: destination(req.RedirectURI),
		Error:       msg,
		Email:       email,
		Action:      AuthorizePath,
		Hidden: map[string]string{
			"client_id":             req.client.ClientID,
			"redirect_uri":          req.RedirectURI,
			"state":                 req.State,
			"response_type":         "code",
			"code_challenge":        req.Challenge,
			"code_challenge_method": "S256",
			"resource":              req.Resource,
		},
	}
}

// destination says where the user is sent after answering: the app's name is chosen by whoever
// registered it, so the page shows this too.
func destination(redirect string) string {
	u, err := url.Parse(redirect)
	if err != nil {
		return redirect
	}
	switch {
	case u.Scheme == "https":
		return u.Host
	case u.Scheme == "http":
		return "an app on this computer (" + u.Host + ")"
	default:
		return "the app that handles " + u.Scheme + ": links"
	}
}

func (s *Server) render(c *fiber.Ctx, status int, d pageData) error {
	d.Product, d.PoweredBy, d.BrandURL = s.cfg.Product, s.cfg.PoweredBy, s.cfg.BrandURL
	// Inline CSS only; no form-action, because the answer redirects to the app.
	c.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
	c.Set("Cache-Control", "no-store")
	c.Set("Referrer-Policy", "no-referrer")
	c.Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	if err := pageTemplate.Execute(&b, d); err != nil {
		return err
	}
	return c.Status(status).SendString(b.String())
}

var pageTemplate = template.Must(template.New("authorize").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{if .Fatal}}Cannot connect{{else}}Allow {{.ClientName}}{{end}} · {{.Product}}</title>
<style>
body{font-family:system-ui,-apple-system,"Segoe UI",sans-serif;background:#f6f7f9;color:#1f2328;margin:0;display:flex;min-height:100vh;align-items:center;justify-content:center}
main{background:#fff;border:1px solid #d8dee4;border-radius:12px;padding:28px;max-width:400px;width:calc(100% - 32px);box-sizing:border-box}
h1{font-size:20px;margin:0 0 12px}
p{line-height:1.45;margin:0 0 14px}
.muted{color:#59636e;font-size:14px}
.footer{color:#59636e;font-size:12px;text-align:center;margin:20px 0 0}
.footer a{color:inherit}
label{display:block;font-size:14px;font-weight:600;margin:12px 0 4px}
input[type=email],input[type=password]{width:100%;box-sizing:border-box;padding:9px 10px;border:1px solid #d1d9e0;border-radius:6px;font-size:15px}
.error{background:#ffebe9;border:1px solid #ffcecb;color:#82071e;border-radius:6px;padding:8px 10px;font-size:14px}
.buttons{display:flex;flex-direction:row-reverse;gap:10px;margin-top:20px}
button{flex:1;padding:10px;border-radius:6px;font-size:15px;cursor:pointer;border:1px solid #d1d9e0;background:#f6f8fa}
button.allow{background:#1f6feb;border-color:#1f6feb;color:#fff;font-weight:600}
</style>
</head>
<body>
<main>
{{if .Fatal}}
<h1>Cannot connect this app</h1>
<p class="error">{{.Fatal}}</p>
{{else}}
<h1>Allow {{.ClientName}}?</h1>
<p><strong>{{.ClientName}}</strong> wants to read and change your {{.Product}} calendars and events, and send invitations for you.</p>
<p class="muted">After you answer you go back to {{.Destination}}.</p>
{{if .Error}}<p class="error" role="alert">{{.Error}}</p>{{end}}
<form method="post" action="{{.Action}}">
{{range $k, $v := .Hidden}}<input type="hidden" name="{{$k}}" value="{{$v}}">
{{end}}<label for="email">Email</label>
<input id="email" name="email" type="email" autocomplete="username" value="{{.Email}}" required{{if not .Email}} autofocus{{end}}>
<label for="password">App password</label>
<input id="password" name="password" type="password" autocomplete="current-password" required{{if .Email}} autofocus{{end}}>
<p class="muted">Use an app password (Settings, App passwords), the same kind calendar apps use.</p>
<!-- Allow comes first so Enter allows; row-reverse shows it on the right. -->
<div class="buttons">
<button type="submit" name="action" value="allow" class="allow">Allow</button>
<button type="submit" name="action" value="deny" formnovalidate>Cancel</button>
</div>
</form>
{{end}}
<p class="footer">{{if .BrandURL}}<a href="{{.BrandURL}}">{{.Product}}</a>{{else}}{{.Product}}{{end}}{{if .PoweredBy}} · Powered by {{.PoweredBy}}{{end}}</p>
</main>
</body>
</html>`))
