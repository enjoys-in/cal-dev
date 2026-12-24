package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"

	"github.com/enjoys-in/cal-dev/internal/driver/standalone"
)

// fakeMCPKeys is an in-memory mcpKeyStore.
type fakeMCPKeys struct {
	rows []*models.MCPKey
	keys map[string]*models.MCPKey // key text → row
}

func (f *fakeMCPKeys) CreateMCPKey(_ context.Context, userID int, prefix, label string, exp *time.Time) (string, *models.MCPKey, error) {
	key := prefix + uuid.New().String()
	k := &models.MCPKey{ID: uuid.New().String(), UserID: userID, Label: label, KeyPrefix: key[:len(prefix)+6], CreatedAt: time.Now(), ExpiresAt: exp}
	f.rows = append(f.rows, k)
	if f.keys == nil {
		f.keys = map[string]*models.MCPKey{}
	}
	f.keys[key] = k
	return key, k, nil
}

func (f *fakeMCPKeys) ListMCPKeys(_ context.Context, userID int) ([]*models.MCPKey, error) {
	var out []*models.MCPKey
	for _, k := range f.rows {
		if k.UserID == userID {
			out = append(out, k)
		}
	}
	return out, nil
}

func (f *fakeMCPKeys) RevokeMCPKey(_ context.Context, userID int, id string) (bool, error) {
	for _, k := range f.rows {
		if k.UserID == userID && k.ID == id && k.RevokedAt == nil {
			now := time.Now()
			k.RevokedAt = &now
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeMCPKeys) LookupMCPKey(_ context.Context, key string) (*models.MCPKey, string, error) {
	k := f.keys[key]
	if k == nil || k.RevokedAt != nil || (k.ExpiresAt != nil && !k.ExpiresAt.After(time.Now())) {
		return nil, "", nil
	}
	return k, "user@example.com", nil
}

func mcpKeyApp(db mcpKeyStore, userID int) *fiber.App {
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		c.Locals("user_id", userID)
		return c.Next()
	})
	registerMCPKeyRoutes(app.Group("/api/mcp-keys"), db)
	return app
}

func mcpCall(t *testing.T, app *fiber.App, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return resp.StatusCode, out
}

func TestMCPKeyRoutes(t *testing.T) {
	db := &fakeMCPKeys{}
	app := mcpKeyApp(db, 7)

	code, out := mcpCall(t, app, "POST", "/api/mcp-keys/", `{"label":"Claude Code","expires_in_days":30}`)
	res, _ := out["result"].(map[string]any)
	key, _ := res["key"].(string)
	if code != 201 || !strings.HasPrefix(key, "as_mcp_") {
		t.Fatalf("create: %d %v", code, out)
	}
	row, _ := res["mcp_key"].(map[string]any)
	if row["label"] != "Claude Code" || row["expires_at"] == nil {
		t.Fatalf("created row: %v", row)
	}

	code, out = mcpCall(t, app, "GET", "/api/mcp-keys/", "")
	list, _ := out["result"].(map[string]any)["mcp_keys"].([]any)
	if code != 200 || len(list) != 1 || strings.Contains(toJSON(list), key) {
		t.Fatalf("list must show the key once, without its text: %d %v", code, out)
	}

	// Defaults, bad input and the limit.
	if code, out = mcpCall(t, app, "POST", "/api/mcp-keys/", ""); code != 201 {
		t.Fatalf("create without a body: %d %v", code, out)
	}
	for _, body := range []string{`{"expires_in_days":-1}`, `{"expires_in_days":4000}`, `{"label":"` + strings.Repeat("x", 256) + `"}`, `{`} {
		if code, _ := mcpCall(t, app, "POST", "/api/mcp-keys/", body); code != 400 {
			t.Errorf("%s: %d, want 400", body, code)
		}
	}
	for i := len(db.rows); i < maxOwnMCPKeys; i++ {
		_, _, _ = db.CreateMCPKey(context.Background(), 7, "as_mcp_", "x", nil)
	}
	if code, _ := mcpCall(t, app, "POST", "/api/mcp-keys/", `{}`); code != 409 {
		t.Fatalf("over the limit: %d, want 409", code)
	}

	// Revoke: another user gets 404; the owner revokes once.
	id, _ := row["id"].(string)
	if code, _ := mcpCall(t, mcpKeyApp(db, 8), "DELETE", "/api/mcp-keys/"+id, ""); code != 404 {
		t.Fatalf("other user revoking: %d, want 404", code)
	}
	if code, _ := mcpCall(t, app, "DELETE", "/api/mcp-keys/"+id, ""); code != 200 {
		t.Fatalf("revoke: %d", code)
	}
	if code, _ := mcpCall(t, app, "DELETE", "/api/mcp-keys/"+id, ""); code != 404 {
		t.Fatalf("revoke twice: %d, want 404", code)
	}

	if code, _ := mcpCall(t, mcpKeyApp(db, 0), "GET", "/api/mcp-keys/", ""); code != 401 {
		t.Fatalf("no user: %d, want 401", code)
	}
}

func TestStandaloneCheckKey(t *testing.T) {
	db := &fakeMCPKeys{}
	exp := time.Now().Add(time.Hour)
	key, _, _ := db.CreateMCPKey(context.Background(), 7, "as_mcp_", "x", &exp)
	check := standalone.CheckKey(db)

	info, err := check(context.Background(), key)
	if err != nil || !info.Active || info.Email != "user@example.com" || info.Scope != "calendar" || !info.Exp.Equal(exp) {
		t.Fatalf("good key: %+v %v", info, err)
	}
	if info, err := check(context.Background(), "as_mcp_unknown"); err != nil || info.Active {
		t.Fatalf("unknown key: %+v %v", info, err)
	}
}

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
