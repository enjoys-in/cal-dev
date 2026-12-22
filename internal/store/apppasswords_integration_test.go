package store

// Integration test for app password storage (list, create, update, revoke).
// Runs only with a disposable PostgreSQL server:
//
//	CALDEV_TEST_DATABASE_URL=postgres://postgres:pw@localhost:55432/postgres?sslmode=disable \
//	    go test ./internal/store -run TestAppPasswordStore -v
//
// It creates (and drops) its own database and applies every migration, as a new server does.

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/enjoys-in/cal-dev/internal/config"
)

func TestAppPasswordStore(t *testing.T) {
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
	dbName := fmt.Sprintf("caldev_ap_%d", time.Now().UnixNano())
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

	// create fills in the ID and creation time
	ap := &AppPasswordInput{UserID: 7, Label: "Laptop", PasswordHash: "hash-1"}
	if err := s.CreateAppPasswordFromInput(ctx, ap); err != nil {
		t.Fatal(err)
	}
	if ap.ID == "" || ap.CreatedAt.IsZero() {
		t.Fatalf("create did not fill in ID/CreatedAt: %+v", ap)
	}
	other := &AppPasswordInput{UserID: 8, Label: "Theirs", PasswordHash: "hash-x"}
	if err := s.CreateAppPasswordFromInput(ctx, other); err != nil {
		t.Fatal(err)
	}
	if list, err := s.GetAppPasswordsByUser(ctx, 7); err != nil || len(list) != 1 || list[0].ID != ap.ID {
		t.Fatalf("list: %v %v", list, err)
	}

	// rename keeps the hash and last_used_at
	if err := s.TouchAppPassword(ctx, ap.ID); err != nil {
		t.Fatal(err)
	}
	label := "Work laptop"
	got, err := s.UpdateAppPasswordForUser(ctx, 7, ap.ID, &label, nil)
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	if got == nil || got.Label != label || got.PasswordHash != "hash-1" || got.LastUsedAt == nil {
		t.Fatalf("rename changed the wrong things: %+v", got)
	}

	// a new hash replaces the old one and clears last_used_at; the label stays
	hash := "hash-2"
	got, err = s.UpdateAppPasswordForUser(ctx, 7, ap.ID, nil, &hash)
	if err != nil {
		t.Fatalf("change password: %v", err)
	}
	if got == nil || got.PasswordHash != hash || got.LastUsedAt != nil || got.Label != label {
		t.Fatalf("password change: %+v", got)
	}

	// another user can neither change nor revoke it
	if got, err := s.UpdateAppPasswordForUser(ctx, 8, ap.ID, &label, nil); err != nil || got != nil {
		t.Fatalf("another user's update must find nothing: %+v %v", got, err)
	}
	if found, err := s.DeleteAppPasswordForUser(ctx, 8, ap.ID); err != nil || found {
		t.Fatalf("another user's revoke must find nothing: %v %v", found, err)
	}

	// revoke reports whether it found the password
	if found, err := s.DeleteAppPasswordForUser(ctx, 7, ap.ID); err != nil || !found {
		t.Fatalf("revoke: %v %v", found, err)
	}
	if found, err := s.DeleteAppPasswordForUser(ctx, 7, ap.ID); err != nil || found {
		t.Fatalf("revoking twice must find nothing: %v %v", found, err)
	}
	if list, _ := s.GetAppPasswordsByUser(ctx, 8); len(list) != 1 {
		t.Fatal("revoking one user's password touched another's")
	}
}
