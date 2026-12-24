package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
	"testing"

	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/enjoys-in/cal-dev/internal/vcard"
)

func TestContactsStore(t *testing.T) {
	s := newSyncTestStore(t)
	ctx := context.Background()
	mustExec(t, s.db, `INSERT INTO mail_accounts (id, email, name, status) VALUES (51, 'ann@contacts.test', 'Ann', 'ACTIVE'), (52, 'bob@contacts.test', 'Bob', 'ACTIVE')`)

	def, err := s.EnsureDefaultAddressBook(ctx, 51, 51)
	if err != nil || def == nil || def.Name != DefaultAddressBookName || !def.IsDefault || def.SyncToken == "" {
		t.Fatalf("default book: %+v %v", def, err)
	}
	if again, _ := s.EnsureDefaultAddressBook(ctx, 51, 51); again.ID != def.ID {
		t.Fatal("EnsureDefaultAddressBook must not create a second book")
	}
	state0, _ := s.GetJMAPState(ctx, 51, 51, "AddressBook")
	if state0 == "0" {
		t.Fatal("creating a book bumps the AddressBook state")
	}
	contactState0, _ := s.GetJMAPState(ctx, 51, 51, "ContactCard")

	put := func(book, res, uid, name string, emails ...string) *models.Contact {
		t.Helper()
		c := &models.Contact{TenantID: 51, UserID: 51, AddressBookID: book, UID: uid, ResourceName: res, FullName: name,
			Emails: emails, RawVCard: "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + uid + "\r\nFN:" + name + "\r\nEND:VCARD\r\n"}
		if _, err := s.PutContact(ctx, c); err != nil {
			t.Fatalf("put %s: %v", res, err)
		}
		return c
	}
	jane := put(def.ID, "jane", "uid-jane", "Jane Doe", "jane@example.com")
	if jane.ETag == "" || !strings.HasPrefix(jane.ETag, `"`) || jane.ID == "" {
		t.Fatalf("put: %+v", jane)
	}
	tokAfterJane := mustBook(t, s, def.ID).SyncToken
	if tokAfterJane == def.SyncToken {
		t.Fatal("a contact write renews the sync token")
	}
	jane2 := put(def.ID, "jane", "uid-jane", "Jane Q. Doe", "jane@example.com", "jq@home.test")
	if jane2.ID != jane.ID || jane2.ETag == jane.ETag {
		t.Fatalf("replace keeps the id and changes the etag: %+v", jane2)
	}
	if _, err := s.PutContact(ctx, &models.Contact{TenantID: 51, UserID: 51, AddressBookID: def.ID, UID: "uid-jane",
		ResourceName: "other", RawVCard: "x"}); !errors.Is(err, ErrContactUIDExists) {
		t.Fatalf("duplicate UID: %v", err)
	}
	bob := put(def.ID, "bob", "uid-bob", "Bob Smith", "bob@corp.test")

	if c, _ := s.GetContact(ctx, 51, def.ID, "jane"); c == nil || c.FullName != "Jane Q. Doe" || len(c.Emails) != 2 {
		t.Fatalf("get: %+v", c)
	}
	if c, _ := s.GetContactByUID(ctx, 51, def.ID, "uid-bob"); c == nil || c.ID != bob.ID {
		t.Fatal("by uid")
	}
	if c, _ := s.GetContactByID(ctx, 52, bob.ID); c != nil {
		t.Fatal("another tenant must not see the contact")
	}
	if list, _ := s.GetContactsByIDs(ctx, 51, []string{bob.ID, "bad", jane.ID}); len(list) != 2 {
		t.Fatalf("by ids: %d", len(list))
	}
	if list, _ := s.ListContacts(ctx, 51, def.ID); len(list) != 2 || list[0].FullName != "Bob Smith" {
		t.Fatalf("list: %+v", list)
	}

	for q, want := range map[ContactQuery]int{
		{TenantID: 51, UserID: 51, Text: "doe"}:                 1,
		{TenantID: 51, UserID: 51, Text: "HOME.TEST"}:           1,
		{TenantID: 51, UserID: 51, Email: "BOB@corp.test"}:      1,
		{TenantID: 51, UserID: 51, Text: "%"}:                   0,
		{TenantID: 51, UserID: 51}:                              2,
		{TenantID: 52, UserID: 52}:                              0,
		{TenantID: 51, UserID: 51, AddressBookID: "not-a-uuid"}: 0,
	} {
		if _, total, err := s.QueryContacts(ctx, q); err != nil || total != want {
			t.Errorf("query %+v: %d %v, want %d", q, total, err, want)
		}
	}

	// CardDAV sync: from the creation token everything; from the latest nothing; unknown → ErrNoRows
	chs, err := s.GetContactSyncChanges(ctx, 51, def.ID, def.SyncToken)
	if err != nil || len(chs) != 3 {
		t.Fatalf("sync from start: %d %v", len(chs), err)
	}
	latest := mustBook(t, s, def.ID).SyncToken
	if chs, err := s.GetContactSyncChanges(ctx, 51, def.ID, latest); err != nil || len(chs) != 0 {
		t.Fatalf("sync from latest: %d %v", len(chs), err)
	}
	if _, err := s.GetContactSyncChanges(ctx, 51, def.ID, "http://cal.example.com/sync/bogus"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown token: %v", err)
	}

	// JMAP changes: jane created+modified → created; then moved, bob deleted
	ch, err := s.GetContactChangesSince(ctx, 51, contactState0, 0)
	if err != nil || len(ch.Created) != 2 || len(ch.Updated) != 0 || len(ch.Destroyed) != 0 {
		t.Fatalf("changes since start: %+v %v", ch, err)
	}
	mid := ch.NewState
	work := &models.AddressBook{TenantID: 51, UserID: 51, Name: "Work"}
	if err := s.CreateAddressBook(ctx, work); err != nil {
		t.Fatal(err)
	}
	if err := s.MoveContact(ctx, 51, jane.ID, work.ID); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.DeleteContact(ctx, 51, def.ID, "bob"); !ok {
		t.Fatal("delete")
	}
	ch, _ = s.GetContactChangesSince(ctx, 51, mid, 0)
	sort.Strings(ch.Destroyed)
	if len(ch.Created) != 0 || len(ch.Updated) != 1 || ch.Updated[0] != jane.ID || len(ch.Destroyed) != 1 || ch.Destroyed[0] != bob.ID {
		t.Fatalf("changes after move+delete: %+v", ch)
	}
	if st, _ := s.GetJMAPState(ctx, 51, 51, "ContactCard"); st != ch.NewState {
		t.Fatalf("state %s != newState %s", st, ch.NewState)
	}
	if page, _ := s.GetContactChangesSince(ctx, 51, contactState0, 2); !page.HasMore || page.NewState == ch.NewState {
		t.Fatalf("maxChanges: %+v", page)
	}
	if _, err := s.GetContactChangesSince(ctx, 51, "abc", 0); err == nil {
		t.Fatal("bad state")
	}

	// update + default flag, delete book cascades
	work.IsDefault, work.Name = true, "Work stuff"
	if err := s.UpdateAddressBook(ctx, work); err != nil {
		t.Fatal(err)
	}
	if books, _ := s.GetAddressBooksByUser(ctx, 51, 51); len(books) != 2 || books[0].ID != work.ID || books[1].IsDefault {
		t.Fatalf("default moved: %+v", books)
	}
	beforeDelete, _ := s.GetContactState(ctx, 51)
	workToken := mustBook(t, s, work.ID).SyncToken
	if ok, _ := s.DeleteAddressBook(ctx, 51, work.ID); !ok {
		t.Fatal("delete book")
	}
	if c, _ := s.GetContactByID(ctx, 51, jane.ID); c != nil {
		t.Fatal("deleting a book deletes its contacts")
	}
	// ...and JMAP clients still learn that its contacts are gone.
	ch, err = s.GetContactChangesSince(ctx, 51, beforeDelete, 0)
	if err != nil || len(ch.Destroyed) != 1 || ch.Destroyed[0] != jane.ID || ch.NewState == beforeDelete {
		t.Fatalf("changes after deleting the book: %+v %v", ch, err)
	}
	if _, err := s.GetContactSyncChanges(ctx, 51, work.ID, workToken); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("sync of a deleted book: %v", err)
	}
	if _, err := s.GetContactSyncChanges(ctx, 51, work.ID, ""); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("initial sync of a deleted book: %v", err)
	}
}

func mustBook(t *testing.T, s *Store, id string) *models.AddressBook {
	t.Helper()
	b, err := s.GetAddressBook(context.Background(), 51, id)
	if err != nil || b == nil {
		t.Fatalf("book %s: %v", id, err)
	}
	return b
}

func TestStarterContact(t *testing.T) {
	s := newSyncTestStore(t)
	ctx := context.Background()
	mustExec(t, s.db, `INSERT INTO mail_accounts (id, email, name, status) VALUES (61, 'cy@contacts.test', 'Cy', 'ACTIVE'), (62, 'di@contacts.test', 'Di', 'ACTIVE')`)
	s.SetStarterContact(vcard.Starter{Name: "Mulayam Singh", Email: "mullayam06@outlook.com", Organization: "Enjoys", URL: "https://enjoys.in",
		Phone: "+91 93063 73743", Title: "Software Engineer", Note: "enjoys.in"})

	book, err := s.EnsureDefaultAddressBook(ctx, 61, 61)
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.ListContacts(ctx, 61, book.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("contacts in a new default book: %d %v", len(list), err)
	}
	c := list[0]
	if c.FullName != "Mulayam Singh" || c.Organization != "Enjoys" || len(c.Emails) != 1 || c.Emails[0] != "mullayam06@outlook.com" ||
		c.ResourceName != c.ID || c.UID != "urn:uuid:"+c.ID || !strings.Contains(c.RawVCard, "URL:https://enjoys.in") ||
		len(c.Phones) != 1 || c.Phones[0] != "+91 93063 73743" || !strings.Contains(c.RawVCard, "TITLE:Software Engineer") || !strings.Contains(c.RawVCard, "NOTE:enjoys.in") {
		t.Fatalf("starter = %+v\n%s", c, c.RawVCard)
	}
	// The returned book carries the tokens renewed by the contact's change-log row.
	if cur := mustBookOf(t, s, 61, book.ID); cur.SyncToken != book.SyncToken || cur.CTag != book.CTag {
		t.Fatalf("book tokens out of date: %+v vs %+v", book, cur)
	}
	if chs, err := s.GetContactSyncChanges(ctx, 61, book.ID, ""); err != nil || len(chs) != 1 {
		t.Fatalf("initial sync: %d %v", len(chs), err)
	}

	// Only new default books get it: once deleted it stays deleted, and other books start empty.
	if ok, _ := s.DeleteContactByID(ctx, 61, c.ID); !ok {
		t.Fatal("delete starter")
	}
	if again, _ := s.EnsureDefaultAddressBook(ctx, 61, 61); again.ID != book.ID {
		t.Fatal("second default book")
	}
	if list, _ := s.ListContacts(ctx, 61, book.ID); len(list) != 0 {
		t.Fatalf("starter came back: %d", len(list))
	}
	other := &models.AddressBook{TenantID: 61, UserID: 61, Name: "Work"}
	if err := s.CreateAddressBook(ctx, other); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.ListContacts(ctx, 61, other.ID); len(list) != 0 {
		t.Fatalf("a non-default book got the starter: %d", len(list))
	}

	// Turned off: no contact.
	s.SetStarterContact(vcard.Starter{})
	book2, _ := s.EnsureDefaultAddressBook(ctx, 62, 62)
	if list, _ := s.ListContacts(ctx, 62, book2.ID); len(list) != 0 {
		t.Fatalf("starter added while off: %d", len(list))
	}
}

func mustBookOf(t *testing.T, s *Store, tenant int, id string) *models.AddressBook {
	t.Helper()
	b, err := s.GetAddressBook(context.Background(), tenant, id)
	if err != nil || b == nil {
		t.Fatalf("book %s: %v", id, err)
	}
	return b
}
