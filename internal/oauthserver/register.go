package oauthserver

import (
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/gofiber/fiber/v2"
)

const (
	maxRedirectURIs   = 10
	maxRedirectURILen = 2000
	maxClientNameLen  = 200
)

type registration struct {
	RedirectURIs            []string `json:"redirect_uris"`
	ClientName              string   `json:"client_name"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	Scope                   string   `json:"scope"`
}

// register: POST /oauth/register (RFC 7591). Open to anyone, limited per IP address. A client
// gets a secret unless it registers as public (token_endpoint_auth_method "none").
func (s *Server) register(c *fiber.Ctx) error {
	if !s.reg.allow(strings.Clone(c.IP()), s.now()) {
		c.Set("Retry-After", "3600")
		return oauthError(c, 429, "slow_down", "too many client registrations from this address; try again later")
	}
	var req registration
	if err := json.Unmarshal(c.Body(), &req); err != nil {
		return oauthError(c, 400, "invalid_client_metadata", "the body must be a JSON object")
	}

	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > maxRedirectURIs {
		return oauthError(c, 400, "invalid_redirect_uri", "give 1 to 10 redirect_uris")
	}
	for _, u := range req.RedirectURIs {
		if err := checkRedirectURI(u); err != nil {
			return oauthError(c, 400, "invalid_redirect_uri", err.Error())
		}
	}

	method := req.TokenEndpointAuthMethod
	if method == "" {
		method = "client_secret_basic" // RFC 7591 §2 default
	}
	switch method {
	case "none", "client_secret_post", "client_secret_basic":
	default:
		return oauthError(c, 400, "invalid_client_metadata", "token_endpoint_auth_method must be none, client_secret_post or client_secret_basic")
	}

	grants := req.GrantTypes
	if len(grants) == 0 {
		grants = []string{"authorization_code", "refresh_token"}
	}
	for _, g := range grants {
		if g != "authorization_code" && g != "refresh_token" {
			return oauthError(c, 400, "invalid_client_metadata", "grant_types may only be authorization_code and refresh_token")
		}
	}
	if !slices.Contains(grants, "authorization_code") {
		return oauthError(c, 400, "invalid_client_metadata", "grant_types must include authorization_code")
	}
	for _, r := range req.ResponseTypes {
		if r != "code" {
			return oauthError(c, 400, "invalid_client_metadata", "response_types may only be code")
		}
	}

	client := &models.OAuthClient{
		ClientID:     randomToken(24),
		ClientName:   cleanName(req.ClientName),
		RedirectURIs: req.RedirectURIs,
		AuthMethod:   method,
	}
	secret, secretHash := "", ""
	if method != "none" {
		secret = randomToken(32)
		secretHash = hashToken(secret)
	}
	if err := s.store.CreateOAuthClient(c.UserContext(), client, secretHash); err != nil {
		log.Printf("oauth: register client: %v", err)
		return oauthError(c, 500, "server_error", "could not register the client")
	}
	log.Printf("oauth: registered client %s (%q, %s)", client.ClientID, client.ClientName, method)

	out := fiber.Map{
		"client_id":                  client.ClientID,
		"client_id_issued_at":        client.CreatedAt.Unix(),
		"client_name":                client.ClientName,
		"redirect_uris":              client.RedirectURIs,
		"grant_types":                grants,
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": method,
		"scope":                      s.cfg.Scope,
	}
	if secret != "" {
		out["client_secret"] = secret
		out["client_secret_expires_at"] = 0
	}
	c.Set("Cache-Control", "no-store")
	return c.Status(201).JSON(out)
}

// checkRedirectURI accepts https URLs, http on the loopback address (native apps, RFC 8252 §7.3)
// and private-use schemes such as cursor:// (RFC 8252 §7.1). No fragments.
func checkRedirectURI(raw string) error {
	if len(raw) > maxRedirectURILen {
		return errors.New("redirect_uri is too long")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return errors.New("redirect_uri must be an absolute URI: " + raw)
	}
	if strings.Contains(raw, "#") {
		return errors.New("redirect_uri must not have a fragment: " + raw)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		if u.Host == "" {
			return errors.New("redirect_uri has no host: " + raw)
		}
	case "http":
		if !isLoopback(u.Hostname()) {
			return errors.New("http redirect_uris are only allowed on localhost, 127.0.0.1 or [::1]: " + raw)
		}
	case "javascript", "data", "file", "vbscript", "about", "blob", "ftp", "ws", "wss":
		return errors.New("redirect_uri scheme is not allowed: " + raw)
	}
	return nil
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// matchRedirectURI returns the registered URI that given matches: exactly, or for an http
// loopback URI on any port (RFC 8252 §7.3).
func matchRedirectURI(registered []string, given string) (string, bool) {
	for _, r := range registered {
		if r == given {
			return given, true
		}
	}
	g, err := url.Parse(given)
	if err != nil || g.Scheme != "http" || !isLoopback(g.Hostname()) {
		return "", false
	}
	for _, r := range registered {
		ru, err := url.Parse(r)
		if err == nil && ru.Scheme == "http" && ru.Hostname() == g.Hostname() &&
			ru.Path == g.Path && ru.RawQuery == g.RawQuery {
			return given, true
		}
	}
	return "", false
}

// cleanName keeps a client name printable and short; it is only ever shown, escaped.
func cleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(name))
	if r := []rune(name); len(r) > maxClientNameLen {
		name = string(r[:maxClientNameLen])
	}
	return name
}
