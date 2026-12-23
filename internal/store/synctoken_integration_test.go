package store

// Integration test for sync tokens: new calendars use the public URL prefix, tokens issued with
// the old placeholder prefix stay valid, and the change-log trigger keeps each calendar's prefix.
// Needs a disposable PostgreSQL server:
//
//	CALDEV_TEST_DATABASE_URL=postgres://postgres:pw@localhost:55432/postgres?sslmode=disable \
//	    go test ./internal/store -run TestSyncTokenPrefixes -v
//
// It creates (and drops) its own database and applies every migration, as a new server does.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/enjoys-in/cal-dev/internal/config"
	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/google/uuid"
)

func TestSyncTokenPrefixes(t *testing.T) {
	raw := os.Getenv("CALDEV_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("CALDEV_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := sql.Open("postgres", raw)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	dbName := fmt.Sprintf("caldev_sync_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE DATABASE " + dbName); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec("DROP DATABASE IF EXISTS " + dbName + " WITH (FORCE)")

	port, _ := strconv.Atoi(u.Port())
	pass, _ := u.User.Password()
	cfg := &config.DatabaseConfig{
		Host: u.Hostname(), Port: port, User: u.User.Username(), Password: pass, DBName: dbName,
		SSLMode: "disable", Schema: "caldev", MaxOpenConns: 4, MaxIdleConns: 2,
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.PrepareSchema(cfg.SchemaName()); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join("..", "..", "migrations", "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no migrations found: %v", err)
	}
	sort.Strings(files)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.RunMigration(string(b)); err != nil {
			t.Fatalf("migration %s: %v", filepath.Base(f), err)
		}
	}

	const tenant = 7
	newCal := func(token string) *models.Calendar {
		c := &models.Calendar{
			ID: uuid.New().String(), TenantID: tenant, UserID: tenant, Name: "Cal", Color: "#0078D4",
			Timezone: "UTC", CTag: "c", SyncToken: token, IsVisible: true,
			SupportedComponents: []string{"VEVENT"}, MaxResourceSize: 1 << 20, Properties: []byte("{}"),
		}
		if err := s.CreateCalendar(ctx, c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	addEvent := func(calID, uid string) {
		mustExec(t, s.db, `INSERT INTO events (tenant_id, user_id, calendar_id, uid, summary, dtstart, etag, raw_ics)
			VALUES (7, 7, '`+calID+`', '`+uid+`', 'Standup', now(), 'e-`+uid+`', 'BEGIN:VCALENDAR')`)
	}

	const publicPrefix = "https://cal.example.org/sync/"
	legacy := newCal(models.LegacySyncTokenPrefix + uuid.New().String()) // created before the fix
	current := newCal(models.NewSyncToken("https://cal.example.org"))

	for _, c := range []*models.Calendar{legacy, current} {
		// the initial token (nothing logged yet) is accepted
		if ch, err := s.GetSyncChanges(ctx, tenant, c.ID, c.SyncToken); err != nil || len(ch) != 0 {
			t.Fatalf("initial token %q: changes=%d err=%v", c.SyncToken, len(ch), err)
		}
		// the trigger keeps the calendar's prefix on every change
		wantPrefix := c.SyncToken[:strings.LastIndex(c.SyncToken, "/")+1]
		var toks []string
		for i := 1; i <= 2; i++ {
			addEvent(c.ID, fmt.Sprintf("ev-%d-%s", i, c.ID))
			tok, err := s.GetCalendarSyncToken(ctx, tenant, c.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(tok, wantPrefix) || tok == c.SyncToken {
				t.Fatalf("token after change %d = %q, want a new token with prefix %q", i, tok, wantPrefix)
			}
			toks = append(toks, tok)
		}
		// a token issued by the change log stays valid after a later change and returns it
		if ch, err := s.GetSyncChanges(ctx, tenant, c.ID, toks[0]); err != nil || len(ch) != 1 {
			t.Fatalf("earlier token %q after a change: changes=%d err=%v", toks[0], len(ch), err)
		}
		// and the current token is accepted with nothing after it
		if ch, err := s.GetSyncChanges(ctx, tenant, c.ID, toks[1]); err != nil || len(ch) != 0 {
			t.Fatalf("current token %q: changes=%d err=%v", toks[1], len(ch), err)
		}
	}
	if !strings.HasPrefix(current.SyncToken, publicPrefix) {
		t.Fatalf("new calendar token = %q, want prefix %q", current.SyncToken, publicPrefix)
	}

	// a token the calendar never issued is still refused (either prefix)
	for _, bogus := range []string{models.LegacySyncTokenPrefix + "nope", publicPrefix + "nope"} {
		if _, err := s.GetSyncChanges(ctx, tenant, current.ID, bogus); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("unknown token %q: want sql.ErrNoRows, got %v", bogus, err)
		}
	}

	// a calendar without a token falls back to the placeholder prefix, as before
	empty := newCal("")
	addEvent(empty.ID, "ev-empty")
	if tok, _ := s.GetCalendarSyncToken(ctx, tenant, empty.ID); !strings.HasPrefix(tok, models.LegacySyncTokenPrefix) {
		t.Fatalf("token of a calendar created without one = %q, want prefix %q", tok, models.LegacySyncTokenPrefix)
	}
}
