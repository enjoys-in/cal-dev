package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"

	"github.com/enjoys-in/cal-dev/internal/auth"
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

// Verifier checks an Airsend JWT (issued by airsend-api, signed with the shared AUTH_JWT_SECRET)
// exactly as the JMAP API does: valid signature, issuer and expiry, and an active CalDev account
// for its email.
func Verifier(svc *auth.Service) mcpauth.TokenVerifier {
	return func(ctx context.Context, token string, r *http.Request) (*mcpauth.TokenInfo, error) {
		claims, err := svc.ValidateToken(token)
		if err != nil {
			log.Printf("mcp: 401 ip=%s stage=validate cause=%v", r.RemoteAddr, err)
			return nil, fmt.Errorf("%w: invalid or expired token", mcpauth.ErrInvalidToken)
		}
		resolved, err := svc.ResolveUserFromToken(ctx, claims)
		if errors.Is(err, auth.ErrUserNotFound) || errors.Is(err, auth.ErrAccountInactive) {
			log.Printf("mcp: 401 ip=%s stage=resolve email=%q cause=%v", r.RemoteAddr, claims.Email, err)
			return nil, fmt.Errorf("%w: no active calendar account for this token", mcpauth.ErrInvalidToken)
		}
		if err != nil {
			log.Printf("mcp: account lookup for %q failed: %v", claims.Email, err)
			return nil, errors.New("account lookup failed, retry later")
		}

		info := &mcpauth.TokenInfo{
			UserID: strconv.Itoa(resolved.UserID),
			Extra: map[string]any{identityKey: Identity{
				UserID:   resolved.UserID,
				TenantID: resolved.TenantID,
				Email:    resolved.Email,
			}},
		}
		if claims.ExpiresAt != nil {
			info.Expiration = claims.ExpiresAt.Time
		}
		return info, nil
	}
}

// identityFrom returns the caller of a tool request, set by Verifier.
func identityFrom(req *mcp.CallToolRequest) (Identity, bool) {
	if req == nil || req.Extra == nil || req.Extra.TokenInfo == nil {
		return Identity{}, false
	}
	id, ok := req.Extra.TokenInfo.Extra[identityKey].(Identity)
	return id, ok && id.UserID != 0
}
