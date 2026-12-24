package main

import (
	"context"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/enjoys-in/cal-dev/internal/mcpserver"
	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/enjoys-in/cal-dev/internal/response"
	"github.com/gofiber/fiber/v2"
)

// Personal MCP API keys issued by CalDev: /api/mcp-keys (JWT), only in standalone mode
// (CALDEV_MODE=standalone; in airsend mode Airsend issues the keys and the routes do not exist).
// A signed-in user creates a key for an MCP client (Claude Code, Cursor, scripts), which sends it
// as Authorization: Bearer as_mcp_... on /mcp. The key is shown once; only its SHA-256 is stored.

const (
	maxOwnMCPKeys     = 20  // active keys one user may hold
	mcpKeyLabelMax    = 255 // mcp_keys.label is VARCHAR(255)
	mcpKeyMaxDays     = 3650
	mcpKeyDefaultName = "MCP key"
)

// mcpKeyStore is the part of the store these handlers use.
type mcpKeyStore interface {
	CreateMCPKey(ctx context.Context, userID int, prefix, label string, expiresAt *time.Time) (string, *models.MCPKey, error)
	ListMCPKeys(ctx context.Context, userID int) ([]*models.MCPKey, error)
	RevokeMCPKey(ctx context.Context, userID int, id string) (bool, error)
	LookupMCPKey(ctx context.Context, key string) (*models.MCPKey, string, error)
}

func registerMCPKeyRoutes(group fiber.Router, db mcpKeyStore) {
	group.Get("/", listMCPKeysHandler(db))
	group.Post("/", createMCPKeyHandler(db))
	group.Delete("/:id", revokeMCPKeyHandler(db))
}

// localMCPKeyChecker checks as_mcp_ keys against CalDev's database (standalone mode).
func localMCPKeyChecker(db mcpKeyStore) mcpserver.KeyChecker {
	return func(ctx context.Context, key string) (mcpserver.KeyInfo, error) {
		k, email, err := db.LookupMCPKey(ctx, key)
		if err != nil || k == nil {
			return mcpserver.KeyInfo{}, err // nil, nil: unknown, revoked or expired → inactive
		}
		info := mcpserver.KeyInfo{Active: true, Email: email, Scope: "calendar"}
		if k.ExpiresAt != nil {
			info.Exp = *k.ExpiresAt
		}
		return info, nil
	}
}

func mcpKeyUser(c *fiber.Ctx) int {
	userID, _ := c.Locals("user_id").(int)
	return userID
}

// listMCPKeysHandler: GET /api/mcp-keys/ — the user's keys, newest first (the key text is never
// listed, only its first characters).
func listMCPKeysHandler(db mcpKeyStore) fiber.Handler {
	return func(c *fiber.Ctx) error {
		userID := mcpKeyUser(c)
		if userID == 0 {
			return response.Error(c, 401, "unauthorized")
		}
		keys, err := db.ListMCPKeys(c.UserContext(), userID)
		if err != nil {
			log.Printf("mcp-keys: list for %d: %v", userID, err)
			return response.Error(c, 500, "list failed")
		}
		if keys == nil {
			keys = []*models.MCPKey{}
		}
		return response.Success(c, "MCP keys", fiber.Map{"mcp_keys": keys})
	}
}

// createMCPKeyHandler: POST /api/mcp-keys/ {label, expires_in_days?} → 201 {key, mcp_key}. The key
// is in this response only. Without expires_in_days the key never expires.
func createMCPKeyHandler(db mcpKeyStore) fiber.Handler {
	return func(c *fiber.Ctx) error {
		userID := mcpKeyUser(c)
		if userID == 0 {
			return response.Error(c, 401, "unauthorized")
		}
		var req struct {
			Label         string `json:"label"`
			ExpiresInDays int    `json:"expires_in_days"`
		}
		if len(c.Body()) > 0 {
			if err := c.BodyParser(&req); err != nil {
				return response.Error(c, 400, "invalid request")
			}
		}
		label := strings.TrimSpace(req.Label)
		if label == "" {
			label = mcpKeyDefaultName
		}
		if utf8.RuneCountInString(label) > mcpKeyLabelMax {
			return response.Error(c, 400, "label is too long")
		}
		if req.ExpiresInDays < 0 || req.ExpiresInDays > mcpKeyMaxDays {
			return response.Error(c, 400, "expires_in_days must be between 1 and 3650 (omit it for no expiry)")
		}
		var expires *time.Time
		if req.ExpiresInDays > 0 {
			t := time.Now().Add(time.Duration(req.ExpiresInDays) * 24 * time.Hour)
			expires = &t
		}

		keys, err := db.ListMCPKeys(c.UserContext(), userID)
		if err != nil {
			log.Printf("mcp-keys: list for %d: %v", userID, err)
			return response.Error(c, 500, "create failed")
		}
		active := 0
		for _, k := range keys {
			if k.RevokedAt == nil && (k.ExpiresAt == nil || k.ExpiresAt.After(time.Now())) {
				active++
			}
		}
		if active >= maxOwnMCPKeys {
			return response.Error(c, 409, "too many active MCP keys: revoke one first")
		}

		key, k, err := db.CreateMCPKey(c.UserContext(), userID, mcpserver.APIKeyPrefix, label, expires)
		if err != nil {
			log.Printf("mcp-keys: create for %d: %v", userID, err)
			return response.Error(c, 500, "create failed")
		}
		return response.Created(c, "MCP key created: copy it now, it is not shown again", fiber.Map{"key": key, "mcp_key": k})
	}
}

// revokeMCPKeyHandler: DELETE /api/mcp-keys/:id — 404 for a key that is not the user's or is
// already revoked.
func revokeMCPKeyHandler(db mcpKeyStore) fiber.Handler {
	return func(c *fiber.Ctx) error {
		userID := mcpKeyUser(c)
		if userID == 0 {
			return response.Error(c, 401, "unauthorized")
		}
		ok, err := db.RevokeMCPKey(c.UserContext(), userID, c.Params("id"))
		if err != nil {
			log.Printf("mcp-keys: revoke for %d: %v", userID, err)
			return response.Error(c, 500, "revoke failed")
		}
		if !ok {
			return response.Error(c, 404, "MCP key not found")
		}
		return response.Success(c, "MCP key revoked", nil)
	}
}
