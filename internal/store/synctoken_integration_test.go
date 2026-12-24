package store

// Integration test for sync tokens: new calendars use the public URL prefix, tokens issued with
// the old placeholder prefix stay valid, the change-log trigger keeps each calendar's prefix, and
// a calendar's creation token stays valid after changes. Needs a disposable PostgreSQL server:
//
//	CALDEV_TEST_DATABASE_URL=postgres://postgres:pw@localhost:55432/postgres?sslmode=disable \
//	    go test ./internal/store -run 'TestSyncTokenPrefixes|TestCreationSyncTokenStaysValid' -v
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

	airsenddrv "github.com/enjoys-in/cal-dev/internal/driver/airsend"
)

// newSyncTestStore creates (and drops at the end) a database with every migration applied, as a
// new server does.
func newSyncTestStore(t *testing.T) *Store {
	t.Helper()
	raw := os.Getenv("CALDEV_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("CALDEV_TEST_DATABASE_URL not set")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := sql.Open("postgres", raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	dbName := fmt.Sprintf("caldev_sync_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE DATABASE " + dbName); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Exec("DROP DATABASE IF EXISTS " + dbName + " WITH (FORCE)") })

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
	t.Cleanup(func() { s.Close() })
	s.SetDirectory(airsenddrv.NewDirectory(s.db)) // the default mode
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

	return s
}

// newSyncTestCalendar creates a calendar of tenant 7 with the given sync token.
func newSyncTestCalendar(t *testing.T, s *Store, token string) *models.Calendar {
	t.Helper()
	c := &models.Calendar{
		ID: uuid.New().String(), TenantID: 7, UserID: 7, Name: "Cal", Color: "#0078D4",
		Timezone: "UTC", CTag: "c", SyncToken: token, IsVisible: true,
		SupportedComponents: []string{"VEVENT"}, MaxResourceSize: 1 << 20, Properties: []byte("{}"),
	}
	if err := s.CreateCalendar(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	return c
}

// addSyncTestEvent inserts an event, which logs a change and gives the calendar a new token.
func addSyncTestEvent(t *testing.T, s *Store, calID, uid string) {
	t.Helper()
	mustExec(t, s.db, `INSERT INTO events (tenant_id, user_id, calendar_id, uid, summary, dtstart, etag, raw_ics)
		VALUES (7, 7, '`+calID+`', '`+uid+`', 'Standup', now(), 'e-`+uid+`', 'BEGIN:VCALENDAR')`)
}

func TestSyncTokenPrefixes(t *testing.T) {
	s := newSyncTestStore(t)
	ctx := context.Background()
	const tenant = 7
	newCal := func(token string) *models.Calendar { return newSyncTestCalendar(t, s, token) }
	addEvent := func(calID, uid string) { addSyncTestEvent(t, s, calID, uid) }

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

// TestCreationSyncTokenStaysValid: a token taken before any change was logged (the calendar's
// creation token) still works after changes, as "from the beginning".
func TestCreationSyncTokenStaysValid(t *testing.T) {
	s := newSyncTestStore(t)
	ctx := context.Background()
	const tenant = 7

	c := newSyncTestCalendar(t, s, models.NewSyncToken("https://cal.example.org"))
	creation := c.SyncToken
	addSyncTestEvent(t, s, c.ID, "ev-1")
	addSyncTestEvent(t, s, c.ID, "ev-2")
	ch, err := s.GetSyncChanges(ctx, tenant, c.ID, creation)
	if err != nil || len(ch) != 2 {
		t.Fatalf("creation token after 2 changes: changes=%d err=%v, want 2", len(ch), err)
	}
	if ch[0].EventUID != "ev-1" || ch[1].EventUID != "ev-2" {
		t.Fatalf("changes = %s, %s; want ev-1, ev-2 in order", ch[0].EventUID, ch[1].EventUID)
	}
	// it is this calendar's token only
	other := newSyncTestCalendar(t, s, models.NewSyncToken("https://cal.example.org"))
	if _, err := s.GetSyncChanges(ctx, tenant, other.ID, creation); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("another calendar's creation token: want sql.ErrNoRows, got %v", err)
	}

	// migration 012 on calendars made before it: one without logged changes keeps its current
	// (= creation) token valid; one with changes has no creation token to keep.
	fresh := newSyncTestCalendar(t, s, models.LegacySyncTokenPrefix+uuid.New().String())
	used := newSyncTestCalendar(t, s, models.LegacySyncTokenPrefix+uuid.New().String())
	addSyncTestEvent(t, s, used.ID, "ev-used")
	mustExec(t, s.db, `UPDATE calendars SET initial_sync_token = '' WHERE id IN ('`+fresh.ID+`', '`+used.ID+`')`)
	b, err := os.ReadFile(filepath.Join("..", "..", "migrations", "012_initial_sync_token.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RunMigration(string(b)); err != nil {
		t.Fatalf("migration 012 again: %v", err)
	}
	var freshInit, usedInit string
	s.db.QueryRow(`SELECT initial_sync_token FROM calendars WHERE id = $1`, fresh.ID).Scan(&freshInit)
	s.db.QueryRow(`SELECT initial_sync_token FROM calendars WHERE id = $1`, used.ID).Scan(&usedInit)
	if freshInit != fresh.SyncToken || usedInit != "" {
		t.Fatalf("backfill: fresh=%q (want %q), used=%q (want empty)", freshInit, fresh.SyncToken, usedInit)
	}
	addSyncTestEvent(t, s, fresh.ID, "ev-fresh")
	if ch, err := s.GetSyncChanges(ctx, tenant, fresh.ID, fresh.SyncToken); err != nil || len(ch) != 1 {
		t.Fatalf("backfilled creation token after a change: changes=%d err=%v, want 1", len(ch), err)
	}
}
