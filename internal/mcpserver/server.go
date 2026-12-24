// Package mcpserver serves the calendar over the Model Context Protocol (streamable HTTP, MCP
// spec 2025-06-18 and later) so AI clients can read and manage a user's calendar and contacts.
//
// CalDev is an OAuth 2.1 protected resource here, never an authorization server: every request
// carries an Airsend JWT issued by airsend-api (Authorization: Bearer <jwt>), verified like the
// JMAP API's. A request without a valid token gets 401 with a WWW-Authenticate header pointing
// at the protected-resource metadata (RFC 9728), which names the authorization servers from
// MCP_AUTHORIZATION_SERVERS.
//
// Tools run through the JMAP methods (jmap.Handler.Invoke), so locking, invitations,
// cancellations and reminders behave exactly as in the app. Add a tool with addTool; see
// calendar.go.
package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

const (
	// Path is where the MCP endpoint is mounted.
	Path = "/mcp"
	// MetadataPath is the protected-resource metadata for Path (RFC 9728 §3.1: the well-known
	// prefix goes before the resource's path).
	MetadataPath = "/.well-known/oauth-protected-resource" + Path

	// maxBodyBytes bounds one MCP request body.
	maxBodyBytes = 1 << 20
)

// JMAP runs one JMAP method for an account; *jmap.Handler implements it.
type JMAP interface {
	Invoke(ctx context.Context, tenantID, userID int, email, method string, args any) (json.RawMessage, error)
}

// Options configures Handler.
type Options struct {
	// PublicURL is CalDev's public base URL (CALDEV_PUBLIC_URL), e.g. https://calender.airsend.in.
	PublicURL string
	// Verify checks the bearer token and resolves the account (see Verifier).
	Verify mcpauth.TokenVerifier
	// JMAP runs the tools' calendar operations.
	JMAP JMAP
	// Version is reported to clients as the server version (version.Version).
	Version string
	// Brand names the server for clients (BRAND_*).
	Brand Brand
}

// Brand is the product shown to MCP clients (config.BrandConfig).
type Brand struct {
	Name      string // "Airsend": server "Airsend Calendar" (airsend-calendar); empty = Airsend
	PoweredBy string // "Enjoys": "Powered by Enjoys" in the description; empty = none
	URL       string // website; empty = none
}

func (b Brand) name() string {
	if n := strings.TrimSpace(b.Name); n != "" {
		return n
	}
	return "Airsend"
}

// Title is the server title: "<Name> Calendar".
func (b Brand) Title() string { return b.name() + " Calendar" }

// slug is Title as an implementation name: lower case, words joined by "-".
func (b Brand) slug() string {
	parts := strings.FieldsFunc(strings.ToLower(b.Title()), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
	return strings.Join(parts, "-")
}

// Description is "<Title>: read and manage your calendar and contacts. Powered by <PoweredBy>".
func (b Brand) Description() string {
	d := b.Title() + ": read and manage your calendar and contacts."
	if p := strings.TrimSpace(b.PoweredBy); p != "" {
		d += " Powered by " + p
	}
	return d
}

// instructions is sent to clients at initialization; models read it before the tool list.
const instructions = `%s for the signed-in account.
Times are RFC 3339 (2026-12-20T09:00:00+05:30). In create_event and update_event a time without
an offset (2026-12-20T09:00:00) is read in the event's time_zone, an IANA name such as
Asia/Kolkata. Call get_current_user for the account's own email. Find event ids with list_events
before calling get_event, update_event or delete_event. Creating, changing or deleting an event
that has attendees emails them an invitation, update or cancellation: confirm with the user first.
Find people's email addresses with search_contacts; find contact ids there before calling
get_contact, update_contact or delete_contact.`

// NewServer returns the MCP server with every CalDev tool registered.
func NewServer(j JMAP, version string, brand Brand) *mcp.Server {
	if version == "" {
		version = "1.0.0"
	}
	s := mcp.NewServer(&mcp.Implementation{
		Name:        brand.slug(),
		Title:       brand.Title(),
		Description: brand.Description(),
		WebsiteURL:  strings.TrimSpace(brand.URL),
		Version:     version,
	}, &mcp.ServerOptions{Instructions: fmt.Sprintf(instructions, brand.Title())})
	registerCalendarTools(s, j)
	registerContactTools(s, j)
	return s
}

// Handler returns the MCP endpoint: bearer authentication, then a stateless streamable HTTP
// transport answering with application/json (no server-held sessions, so any instance can
// serve any request, and nothing streams through the Fiber adaptor).
func Handler(opts Options) http.Handler {
	server := NewServer(opts.JMAP, opts.Version, opts.Brand)
	transport := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		// CalDev runs behind a reverse proxy that connects over loopback with the public Host
		// header; the SDK's DNS-rebinding guard would refuse all of that traffic. Every request is
		// bearer-authenticated anyway.
		DisableLocalhostProtection: true,
	})
	authed := mcpauth.RequireBearerToken(opts.Verify, &mcpauth.RequireBearerTokenOptions{
		ResourceMetadataURL: opts.PublicURL + MetadataPath,
		// ValidateToken already applies AUTH_REQUIRE_EXP; an Expiration, when present, is still
		// enforced by the middleware.
		AllowMissingExpiration: true,
	})(transport)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		authed.ServeHTTP(w, r)
	})
}

// ResourceMetadata is the protected-resource metadata (RFC 9728) served at MetadataPath.
func ResourceMetadata(publicURL string, authorizationServers []string, brand Brand) *oauthex.ProtectedResourceMetadata {
	return &oauthex.ProtectedResourceMetadata{
		Resource:               publicURL + Path,
		AuthorizationServers:   authorizationServers,
		BearerMethodsSupported: []string{"header"},
		ResourceName:           brand.Title(),
	}
}
