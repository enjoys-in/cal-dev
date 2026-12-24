package store

// Integration tests for CalDev-issued MCP keys (migration 014) and standalone mode ignoring
// Airsend's tables. Need a disposable PostgreSQL server (see synctoken_integration_test.go):
//
//	CALDEV_TEST_DATABASE_URL=postgres://postgres:pw@localhost:55432/postgres?sslmode=disable \
//	    go test ./internal/store -run 'TestMCPKeys|TestStandalone' -v

import (
	"context"
	"strings"
	"testing"
	"time"

	airsenddrv "github.com/enjoys-in/cal-dev/internal/driver/airsend"
)

func TestMCPKeys(t *testing.T) {
	s := newSyncTestStore(t)
	ctx := context.Background()
	alice, err := s.EnsureUserByEmail(ctx, "alice@acme.test", "Alice")
	if err != nil || alice == nil {
		t.Fatalf("alice: %v %v", alice, err)
	}
	bob, err := s.EnsureUserByEmail(ctx, "bob@acme.test", "Bob")
	if err != nil || bob == nil {
		t.Fatalf("bob: %v %v", bob, err)
	}

	key, k, err := s.CreateMCPKey(ctx, alice.ID, "as_mcp_", " Laptop ", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key, "as_mcp_") || len(key) < 40 || k.Label != "Laptop" || k.KeyPrefix != key[:13] || k.ExpiresAt != nil {
		t.Fatalf("key %q, row %+v", key, k)
	}

	got, email, err := s.LookupMCPKey(ctx, key)
	if err != nil || got == nil || got.ID != k.ID || email != "alice@acme.test" {
		t.Fatalf("lookup: %+v %q %v", got, email, err)
	}
	if got, _, _ := s.LookupMCPKey(ctx, key+"x"); got != nil {
		t.Fatal("a different key must not match")
	}
	list, _ := s.ListMCPKeys(ctx, alice.ID)
	if len(list) != 1 || list[0].LastUsedAt == nil {
		t.Fatalf("list after use: %+v", list)
	}

	// Only the owner can revoke; a revoked key stops matching.
	if ok, err := s.RevokeMCPKey(ctx, bob.ID, k.ID); err != nil || ok {
		t.Fatalf("bob revoking alice's key: ok=%v err=%v", ok, err)
	}
	if ok, err := s.RevokeMCPKey(ctx, alice.ID, "not-a-uuid"); err != nil || ok {
		t.Fatalf("bad id: ok=%v err=%v", ok, err)
	}
	if ok, err := s.RevokeMCPKey(ctx, alice.ID, k.ID); err != nil || !ok {
		t.Fatalf("revoke: ok=%v err=%v", ok, err)
	}
	if ok, _ := s.RevokeMCPKey(ctx, alice.ID, k.ID); ok {
		t.Fatal("revoking twice must report no row")
	}
	if got, _, _ := s.LookupMCPKey(ctx, key); got != nil {
		t.Fatal("a revoked key must not match")
	}

	// An expired key does not match; one that expires later does.
	past, future := time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
	oldKey, _, _ := s.CreateMCPKey(ctx, alice.ID, "as_mcp_", "old", &past)
	if got, _, _ := s.LookupMCPKey(ctx, oldKey); got != nil {
		t.Fatal("an expired key must not match")
	}
	newKey, _, _ := s.CreateMCPKey(ctx, alice.ID, "as_mcp_", "new", &future)
	if got, _, _ := s.LookupMCPKey(ctx, newKey); got == nil || got.ExpiresAt == nil {
		t.Fatal("a key that expires later must match")
	}
	if list, _ := s.ListMCPKeys(ctx, alice.ID); len(list) != 3 {
		t.Fatalf("alice has %d keys, want 3", len(list))
	}
	if list, _ := s.ListMCPKeys(ctx, bob.ID); len(list) != 0 {
		t.Fatalf("bob has %d keys, want 0", len(list))
	}
}

func TestStandaloneIgnoresAirsendTables(t *testing.T) {
	s := newSyncTestStore(t)
	ctx := context.Background()
	for _, q := range []string{
		`CREATE TABLE public.mail_accounts (id SERIAL PRIMARY KEY, name varchar, tenant_name varchar NOT NULL DEFAULT '',
		   email varchar UNIQUE NOT NULL, status varchar NOT NULL DEFAULT 'ACTIVE', type varchar NOT NULL DEFAULT 'USER')`,
		`CREATE TABLE public.account_settings (email_id varchar UNIQUE, calender_config jsonb)`,
		`INSERT INTO public.mail_accounts (id, name, email) VALUES (5, 'Mbox', 'mbox@acme.test'), (6, 'Off', 'off@acme.test')`,
		`INSERT INTO public.account_settings VALUES ('mbox@acme.test', '{"enable_calender": true}'), ('off@acme.test', '{"enable_calender": false}')`,
	} {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	// Standalone (no directory): the mailbox is not taken from Airsend's table ...
	s.SetDirectory(nil)
	if u, err := s.GetUserByEmail(ctx, "mbox@acme.test"); err != nil || u != nil {
		t.Fatalf("standalone GetUserByEmail: %+v %v", u, err)
	}
	// ... onboarding makes it a CalDev account of its own, and a mailbox with the calendar off is
	// no obstacle.
	u, err := s.EnsureUserByEmail(ctx, "off@acme.test", "Off")
	if err != nil || u == nil || u.ID == 6 {
		t.Fatalf("standalone onboarding: %+v %v", u, err)
	}
	if origin, _ := s.GetAccountOrigin(ctx, u.ID); origin != "external" {
		t.Fatalf("origin = %q, want external", origin)
	}
	if ok, _, err := s.InternalAccountAllowed(ctx, 6); err != nil || !ok {
		t.Fatalf("standalone InternalAccountAllowed: %v %v", ok, err)
	}

	// Airsend driver (the default): the same mailbox is copied in with its own id.
	s.SetDirectory(airsenddrv.NewDirectory(s.db))
	u, err = s.GetUserByEmail(ctx, "mbox@acme.test")
	if err != nil || u == nil || u.ID != 5 {
		t.Fatalf("airsend GetUserByEmail: %+v %v", u, err)
	}
}
