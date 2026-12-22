package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/enjoys-in/cal-dev/internal/auth"
	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/enjoys-in/cal-dev/internal/store"
	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
)

// fakeAppPasswords is an in-memory appPasswordStore.
type fakeAppPasswords struct {
	rows []*models.AppPassword
}

func (f *fakeAppPasswords) GetAppPasswordsByUser(_ context.Context, userID int) ([]*models.AppPassword, error) {
	var out []*models.AppPassword
	for _, ap := range f.rows {
		if ap.UserID == userID {
			out = append(out, ap)
		}
	}
	return out, nil
}

func (f *fakeAppPasswords) CreateAppPasswordFromInput(_ context.Context, in *store.AppPasswordInput) error {
	in.ID = uuid.New().String()
	in.CreatedAt = time.Now()
	f.rows = append(f.rows, &models.AppPassword{ID: in.ID, UserID: in.UserID, Label: in.Label,
		PasswordHash: in.PasswordHash, Scopes: []string{"caldav", "jmap"}, CreatedAt: in.CreatedAt})
	return nil
}

func (f *fakeAppPasswords) UpdateAppPasswordForUser(_ context.Context, userID int, id string, label, hash *string) (*models.AppPassword, error) {
	for _, ap := range f.rows {
		if ap.UserID == userID && ap.ID == id {
			if label != nil {
				ap.Label = *label
			}
			if hash != nil {
				ap.PasswordHash = *hash
				ap.LastUsedAt = nil
			}
			return ap, nil
		}
	}
	return nil, nil
}

func (f *fakeAppPasswords) DeleteAppPasswordForUser(_ context.Context, userID int, id string) (bool, error) {
	for i, ap := range f.rows {
		if ap.UserID == userID && ap.ID == id {
			f.rows = append(f.rows[:i], f.rows[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeAppPasswords) find(id string) *models.AppPassword {
	for _, ap := range f.rows {
		if ap.ID == id {
			return ap
		}
	}
	return nil
}

// fakeLogins records which app passwords had their cached logins dropped.
type fakeLogins struct{ forgotten []string }

func (f *fakeLogins) ForgetAppPassword(id string) { f.forgotten = append(f.forgotten, id) }

func appPasswordApp(db appPasswordStore, logins appPasswordLogins, userID int) *fiber.App {
	app := fiber.New()
	group := app.Group("/api/app-passwords", func(c *fiber.Ctx) error {
		c.Locals("user_id", userID)
		return c.Next()
	})
	registerAppPasswordRoutes(group, db, logins)
	return app
}

type apiReply struct {
	status int
	result json.RawMessage
	msg    string
}

func call(t *testing.T, app *fiber.App, method, path, body string) apiReply {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := app.Test(req, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	reply := apiReply{status: resp.StatusCode}
	if len(raw) > 0 {
		var env struct {
			Result  json.RawMessage `json:"result"`
			Message string          `json:"message"`
		}
		_ = json.Unmarshal(raw, &env)
		reply.result, reply.msg = env.Result, env.Message
	}
	return reply
}

func decodeView(t *testing.T, raw json.RawMessage) appPasswordView {
	t.Helper()
	var v appPasswordView
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("bad result %s: %v", raw, err)
	}
	return v
}

var generatedShape = regexp.MustCompile(`^[a-z]{4}-[a-z]{4}-[a-z]{4}-[a-z]{4}$`)

func TestCreateGeneratesAndShowsPasswordOnce(t *testing.T) {
	db, logins := &fakeAppPasswords{}, &fakeLogins{}
	app := appPasswordApp(db, logins, 7)

	r := call(t, app, "POST", "/api/app-passwords/", `{"label":"  MacBook  "}`)
	if r.status != http.StatusCreated {
		t.Fatalf("create: status %d", r.status)
	}
	v := decodeView(t, r.result)
	if !generatedShape.MatchString(v.Password) {
		t.Fatalf("generated password %q has the wrong shape", v.Password)
	}
	if v.Label != "MacBook" {
		t.Fatalf("label not trimmed: %q", v.Label)
	}
	if !auth.CheckPassword(v.Password, db.find(v.ID).PasswordHash) {
		t.Fatal("stored hash does not match the returned password")
	}

	r = call(t, app, "GET", "/api/app-passwords/", "")
	if r.status != http.StatusOK {
		t.Fatalf("list: status %d", r.status)
	}
	if strings.Contains(string(r.result), "password") {
		t.Fatalf("list must not expose passwords or hashes: %s", r.result)
	}
	var list []appPasswordView
	_ = json.Unmarshal(r.result, &list)
	if len(list) != 1 || list[0].ID != v.ID {
		t.Fatalf("list: %s", r.result)
	}
}

func TestCreateWithChosenPassword(t *testing.T) {
	db := &fakeAppPasswords{}
	app := appPasswordApp(db, &fakeLogins{}, 7)

	r := call(t, app, "POST", "/api/app-passwords/", `{"label":"Phone","password":"short"}`)
	if r.status != http.StatusBadRequest {
		t.Fatalf("a too-short password must be refused, got %d", r.status)
	}
	r = call(t, app, "POST", "/api/app-passwords/", `{"password":"long-enough-1"}`)
	if r.status != http.StatusCreated {
		t.Fatalf("create: status %d", r.status)
	}
	v := decodeView(t, r.result)
	if v.Password != "" {
		t.Fatal("a chosen password must not be echoed back")
	}
	if v.Label != appPasswordDefaultLabel {
		t.Fatalf("empty label must get the default, got %q", v.Label)
	}
	if !auth.CheckPassword("long-enough-1", db.find(v.ID).PasswordHash) {
		t.Fatal("chosen password not stored")
	}
}

func TestUpdateLabelAndPassword(t *testing.T) {
	db, logins := &fakeAppPasswords{}, &fakeLogins{}
	app := appPasswordApp(db, logins, 7)
	v := decodeView(t, call(t, app, "POST", "/api/app-passwords/", `{"label":"Laptop"}`).result)
	path := "/api/app-passwords/" + v.ID
	used := time.Now()
	db.find(v.ID).LastUsedAt = &used

	// Renaming keeps the password and does not sign anything out.
	r := call(t, app, "PATCH", path, `{"label":"Work laptop"}`)
	if r.status != http.StatusOK || decodeView(t, r.result).Label != "Work laptop" {
		t.Fatalf("rename: %d %s", r.status, r.result)
	}
	if !auth.CheckPassword(v.Password, db.find(v.ID).PasswordHash) || len(logins.forgotten) != 0 {
		t.Fatal("a rename must not change the password or end logins")
	}

	// A chosen new password replaces the old one and ends its logins.
	r = call(t, app, "PATCH", path, `{"password":"brand-new-secret"}`)
	if r.status != http.StatusOK {
		t.Fatalf("set password: %d %s", r.status, r.msg)
	}
	if decodeView(t, r.result).Password != "" {
		t.Fatal("a chosen password must not be echoed back")
	}
	ap := db.find(v.ID)
	if !auth.CheckPassword("brand-new-secret", ap.PasswordHash) || auth.CheckPassword(v.Password, ap.PasswordHash) {
		t.Fatal("password not replaced")
	}
	if ap.LastUsedAt != nil {
		t.Fatal("a new password must clear last_used_at")
	}
	if len(logins.forgotten) != 1 || logins.forgotten[0] != v.ID {
		t.Fatalf("changing the password must end cached logins: %v", logins.forgotten)
	}

	// generate: true sets a new random password and returns it once.
	r = call(t, app, "PATCH", path, `{"generate":true}`)
	nv := decodeView(t, r.result)
	if r.status != http.StatusOK || !generatedShape.MatchString(nv.Password) {
		t.Fatalf("generate: %d %s", r.status, r.result)
	}
	if !auth.CheckPassword(nv.Password, db.find(v.ID).PasswordHash) {
		t.Fatal("generated password not stored")
	}
}

func TestUpdateRejectsBadRequests(t *testing.T) {
	db := &fakeAppPasswords{}
	app := appPasswordApp(db, &fakeLogins{}, 7)
	v := decodeView(t, call(t, app, "POST", "/api/app-passwords/", `{}`).result)
	path := "/api/app-passwords/" + v.ID

	for _, body := range []string{
		`{}`,
		`{"label":"   "}`,
		`{"password":""}`,
		`{"password":"short"}`,
		`{"password":"long-enough-1","generate":true}`,
		`{"label":"` + strings.Repeat("x", appPasswordLabelMax+1) + `"}`,
	} {
		if r := call(t, app, "PATCH", path, body); r.status != http.StatusBadRequest {
			t.Errorf("PATCH %s: want 400, got %d", body, r.status)
		}
	}
}

func TestRevoke(t *testing.T) {
	db, logins := &fakeAppPasswords{}, &fakeLogins{}
	app := appPasswordApp(db, logins, 7)
	v := decodeView(t, call(t, app, "POST", "/api/app-passwords/", `{}`).result)

	if r := call(t, app, "DELETE", "/api/app-passwords/"+v.ID, ""); r.status != http.StatusNoContent {
		t.Fatalf("revoke: status %d", r.status)
	}
	if db.find(v.ID) != nil {
		t.Fatal("revoked password still stored")
	}
	if len(logins.forgotten) != 1 || logins.forgotten[0] != v.ID {
		t.Fatalf("revoking must end cached logins at once: %v", logins.forgotten)
	}
	if r := call(t, app, "DELETE", "/api/app-passwords/"+v.ID, ""); r.status != http.StatusNotFound {
		t.Fatalf("revoking twice: want 404, got %d", r.status)
	}
	if r := call(t, app, "DELETE", "/api/app-passwords/not-a-uuid", ""); r.status != http.StatusNotFound {
		t.Fatalf("malformed id: want 404, got %d", r.status)
	}
}

func TestOtherUsersPasswordsAreInvisible(t *testing.T) {
	db, logins := &fakeAppPasswords{}, &fakeLogins{}
	owner := appPasswordApp(db, logins, 7)
	other := appPasswordApp(db, logins, 8)
	v := decodeView(t, call(t, owner, "POST", "/api/app-passwords/", `{"label":"Mine"}`).result)
	path := "/api/app-passwords/" + v.ID

	if r := call(t, other, "GET", "/api/app-passwords/", ""); string(r.result) != "[]" {
		t.Fatalf("another user must see an empty list, got %s", r.result)
	}
	if r := call(t, other, "PATCH", path, `{"label":"Stolen"}`); r.status != http.StatusNotFound {
		t.Fatalf("another user's rename: want 404, got %d", r.status)
	}
	if r := call(t, other, "PATCH", path, `{"generate":true}`); r.status != http.StatusNotFound {
		t.Fatalf("another user's password change: want 404, got %d", r.status)
	}
	if r := call(t, other, "DELETE", path, ""); r.status != http.StatusNotFound {
		t.Fatalf("another user's revoke: want 404, got %d", r.status)
	}
	if db.find(v.ID) == nil || db.find(v.ID).Label != "Mine" || len(logins.forgotten) != 0 {
		t.Fatal("another user changed the owner's app password")
	}
}

func TestAppPasswordsNeedAUser(t *testing.T) {
	app := appPasswordApp(&fakeAppPasswords{}, &fakeLogins{}, 0)
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/app-passwords/", ""},
		{"POST", "/api/app-passwords/", `{}`},
		{"PATCH", "/api/app-passwords/" + uuid.New().String(), `{"label":"x"}`},
		{"DELETE", "/api/app-passwords/" + uuid.New().String(), ""},
	} {
		if r := call(t, app, c.method, c.path, c.body); r.status != http.StatusUnauthorized {
			t.Errorf("%s %s without a user: want 401, got %d", c.method, c.path, r.status)
		}
	}
}
