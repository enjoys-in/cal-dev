package realtime

// Integration test: contact and address book writes reach open streams as JMAP StateChange
// for ContactCard and AddressBook, through the migration 016 NOTIFY triggers. Needs a
// disposable PostgreSQL server:
//
//	CALDEV_TEST_DATABASE_URL=postgres://postgres@localhost:55432/postgres?sslmode=disable \
//	    go test ./internal/realtime -run Contacts -v

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/enjoys-in/cal-dev/internal/availability"
	"github.com/enjoys-in/cal-dev/internal/config"
	airsenddrv "github.com/enjoys-in/cal-dev/internal/driver/airsend"
	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/enjoys-in/cal-dev/internal/store"
)

// newRealtimeTestStore creates (and drops at the end) a database with every migration applied
// and returns it with its DSN (a copy of the store package's newSyncTestStore).
func newRealtimeTestStore(t *testing.T) (*store.Store, string) {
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
	dbName := fmt.Sprintf("caldev_realtime_%d", time.Now().UnixNano())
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
	s, err := store.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.SetDirectory(airsenddrv.NewDirectory(s.DB()))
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
	dsn := *u
	dsn.Path = "/" + dbName
	return s, dsn.String()
}

// nextState waits for the next "state" frame and returns its changed types for the account.
func nextState(t *testing.T, sub *Subscriber, account string) map[string]string {
	t.Helper()
	select {
	case m := <-sub.C:
		if m.Event != "state" {
			t.Fatalf("got %q frame, want state", m.Event)
		}
		var p struct {
			Type    string                       `json:"@type"`
			Changed map[string]map[string]string `json:"changed"`
		}
		if err := json.Unmarshal(m.Data, &p); err != nil || p.Type != "StateChange" {
			t.Fatalf("bad frame %s: %v", m.Data, err)
		}
		return p.Changed[account]
	case <-time.After(5 * time.Second):
		t.Fatal("no state frame")
	}
	return nil
}

func TestContactsStateChange(t *testing.T) {
	s, dsn := newRealtimeTestStore(t)
	const uid = 71
	account := "71:71"
	if _, err := s.DB().Exec(`INSERT INTO mail_accounts (id, email, name, status) VALUES (71, 'rt@contacts.test', 'RT', 'ACTIVE')`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hub := NewHub(s, availability.NewService(s, false))
	hub.Start(ctx, dsn)
	sub, unsubscribe, err := hub.Subscribe(ctx, &models.User{ID: uid, Email: "rt@contacts.test"})
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()

	// The first frame of a stream carries every type.
	snap := hub.Snapshot(ctx, sub)
	var first struct {
		Changed map[string]map[string]string `json:"changed"`
	}
	_ = json.Unmarshal(snap[0].Data, &first)
	for _, typ := range []string{"CalendarEvent", "Calendar", "ContactCard", "AddressBook"} {
		if _, ok := first.Changed[account][typ]; !ok {
			t.Errorf("snapshot lacks %s: %s", typ, snap[0].Data)
		}
	}
	time.Sleep(300 * time.Millisecond) // let LISTEN settle

	// A new address book: AddressBook state.
	book, err := s.EnsureDefaultAddressBook(ctx, uid, uid)
	if err != nil {
		t.Fatal(err)
	}
	got := nextState(t, sub, account)
	bookState, _ := s.GetJMAPState(ctx, uid, uid, "AddressBook")
	if got["AddressBook"] != bookState || got["CalendarEvent"] != "" || len(got) != 1 {
		t.Fatalf("address book frame = %v, want AddressBook %s only", got, bookState)
	}

	// A contact write: ContactCard state.
	c := &models.Contact{TenantID: uid, UserID: uid, AddressBookID: book.ID, UID: "rt-1", ResourceName: "rt-1", FullName: "RT",
		RawVCard: "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:rt-1\r\nFN:RT\r\nEND:VCARD\r\n"}
	if _, err := s.PutContact(ctx, c); err != nil {
		t.Fatal(err)
	}
	got = nextState(t, sub, account)
	cardState, _ := s.GetJMAPState(ctx, uid, uid, "ContactCard")
	if got["ContactCard"] != cardState || cardState == "0" || len(got) != 1 {
		t.Fatalf("contact frame = %v, want ContactCard %s only", got, cardState)
	}
}
