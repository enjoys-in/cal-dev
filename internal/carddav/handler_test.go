package carddav_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/enjoys-in/cal-dev/internal/caldav"
	"github.com/enjoys-in/cal-dev/internal/carddav"
	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/enjoys-in/cal-dev/internal/store"
	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
)

// ----- in-memory store ----------------------------------------------------------------------

// fakeStore keeps address books and contacts in memory and logs every contact write like the
// database triggers do: each change gets a new sync token, which becomes the book's.
type fakeStore struct {
	mu       sync.Mutex
	books    map[string]*models.AddressBook
	contacts map[string]map[string]*models.Contact // book id -> resource name -> contact
	changes  []*models.ContactChange
	seq      int
}

func newFakeStore() *fakeStore {
	return &fakeStore{books: map[string]*models.AddressBook{}, contacts: map[string]map[string]*models.Contact{}}
}

func (f *fakeStore) token() string {
	f.seq++
	return fmt.Sprintf("http://cal.example.com/sync/%d", f.seq)
}

func (f *fakeStore) logChange(b *models.AddressBook, c *models.Contact, typ string) {
	tok := f.token()
	f.changes = append(f.changes, &models.ContactChange{ID: int64(len(f.changes) + 1), AddressBookID: b.ID,
		ContactID: c.ID, ContactUID: c.UID, ResourceName: c.ResourceName, ChangeType: typ, SyncToken: tok})
	b.SyncToken = tok
	b.CTag = fmt.Sprintf("ctag-%d", f.seq)
}

func cloneBook(b *models.AddressBook) *models.AddressBook { c := *b; return &c }
func cloneContact(c *models.Contact) *models.Contact      { d := *c; return &d }

func (f *fakeStore) CreateAddressBook(_ context.Context, b *models.AddressBook) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b.ID == "" {
		b.ID = uuid.NewString()
	}
	b.SyncToken = f.token()
	b.InitialSyncToken = b.SyncToken
	b.CTag = fmt.Sprintf("ctag-%d", f.seq)
	f.books[b.ID] = cloneBook(b)
	f.contacts[b.ID] = map[string]*models.Contact{}
	return nil
}

func (f *fakeStore) GetAddressBook(_ context.Context, tenantID int, id string) (*models.AddressBook, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b := f.books[id]; b != nil && b.TenantID == tenantID {
		return cloneBook(b), nil
	}
	return nil, nil
}

func (f *fakeStore) GetAddressBooksByUser(_ context.Context, tenantID, userID int) ([]*models.AddressBook, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []*models.AddressBook{}
	for _, b := range f.books {
		if b.TenantID == tenantID && b.UserID == userID {
			out = append(out, cloneBook(b))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IsDefault && !out[j].IsDefault || out[i].ID < out[j].ID })
	return out, nil
}

func (f *fakeStore) EnsureDefaultAddressBook(ctx context.Context, tenantID, userID int) (*models.AddressBook, error) {
	books, _ := f.GetAddressBooksByUser(ctx, tenantID, userID)
	if len(books) > 0 {
		return books[0], nil
	}
	b := &models.AddressBook{TenantID: tenantID, UserID: userID, Name: store.DefaultAddressBookName, IsDefault: true}
	return b, f.CreateAddressBook(ctx, b)
}

func (f *fakeStore) UpdateAddressBook(_ context.Context, b *models.AddressBook) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur := f.books[b.ID]
	if cur == nil {
		return sql.ErrNoRows
	}
	cur.Name, cur.Description, cur.SortOrder, cur.IsDefault = b.Name, b.Description, b.SortOrder, b.IsDefault
	return nil
}

func (f *fakeStore) DeleteAddressBook(_ context.Context, tenantID int, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b := f.books[id]; b == nil || b.TenantID != tenantID {
		return false, nil
	}
	delete(f.books, id)
	delete(f.contacts, id)
	return true, nil
}

func (f *fakeStore) PutContact(_ context.Context, c *models.Contact) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.books[c.AddressBookID]
	if b == nil {
		return false, sql.ErrNoRows
	}
	for name, other := range f.contacts[b.ID] {
		if other.UID == c.UID && name != c.ResourceName {
			return false, store.ErrContactUIDExists
		}
	}
	sum := sha256.Sum256([]byte(c.RawVCard))
	c.ETag = `"` + hex.EncodeToString(sum[:16]) + `"`
	c.SizeBytes = len(c.RawVCard)
	c.UpdatedAt = time.Now()
	existing := f.contacts[b.ID][c.ResourceName]
	if existing != nil {
		c.ID = existing.ID
	} else if c.ID == "" {
		c.ID = uuid.NewString()
	}
	f.contacts[b.ID][c.ResourceName] = cloneContact(c)
	if existing != nil {
		f.logChange(b, c, "modified")
		return false, nil
	}
	f.logChange(b, c, "created")
	return true, nil
}

func (f *fakeStore) GetContact(_ context.Context, tenantID int, bookID, name string) (*models.Contact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.contacts[bookID][name]; c != nil && c.TenantID == tenantID {
		return cloneContact(c), nil
	}
	return nil, nil
}

func (f *fakeStore) GetContactByUID(_ context.Context, tenantID int, bookID, uid string) (*models.Contact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.contacts[bookID] {
		if c.UID == uid && c.TenantID == tenantID {
			return cloneContact(c), nil
		}
	}
	return nil, nil
}

func (f *fakeStore) ListContacts(_ context.Context, tenantID int, bookID string) ([]*models.Contact, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []*models.Contact{}
	for _, c := range f.contacts[bookID] {
		if c.TenantID == tenantID {
			out = append(out, cloneContact(c))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ResourceName < out[j].ResourceName })
	return out, nil
}

func (f *fakeStore) DeleteContact(_ context.Context, tenantID int, bookID, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.contacts[bookID][name]
	if c == nil || c.TenantID != tenantID {
		return false, nil
	}
	delete(f.contacts[bookID], name)
	f.logChange(f.books[bookID], c, "deleted")
	return true, nil
}

func (f *fakeStore) GetContactSyncChanges(_ context.Context, tenantID int, bookID, token string) ([]*models.ContactChange, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.books[bookID]
	if b == nil || b.TenantID != tenantID {
		return nil, sql.ErrNoRows
	}
	since := -1
	if token == "" || token == b.InitialSyncToken {
		since = 0
	}
	for _, ch := range f.changes {
		if ch.AddressBookID == bookID && ch.SyncToken == token {
			since = int(ch.ID)
		}
	}
	if since < 0 && token == b.SyncToken {
		since = 0
	}
	if since < 0 {
		return nil, sql.ErrNoRows
	}
	out := []*models.ContactChange{}
	for _, ch := range f.changes {
		if ch.AddressBookID == bookID && int(ch.ID) > since {
			out = append(out, ch)
		}
	}
	return out, nil
}

// ----- test server --------------------------------------------------------------------------

// env is one test's server: the CardDAV handler on a store, signed in as its own user (so tests
// sharing the PostgreSQL database do not see each other's address books).
type env struct {
	app   *fiber.App
	store carddav.Store
	user  int    // tenant_id == user_id
	home  string // /dav/{user}/{user}/addressbooks/
}

var nextUser atomic.Int64

// eachStore runs a test on the in-memory store and, when CALDEV_TEST_DATABASE_URL is set, on
// PostgreSQL with every migration applied (see TestMain).
func eachStore(t *testing.T, run func(t *testing.T, e env)) {
	t.Run("memory", func(t *testing.T) { run(t, newEnv(newFakeStore())) })
	if pgStore != nil {
		t.Run("postgres", func(t *testing.T) { run(t, newEnv(pgStore)) })
	}
}

// newEnv mounts the CardDAV handler (and CalDAV's principal and OPTIONS) the way cmd/server does,
// with a stand-in for the DAV authentication middleware that signs in a fresh user.
func newEnv(s carddav.Store) env {
	user := int(1000 + nextUser.Add(1))
	h := carddav.NewHandler(s)
	cal := caldav.NewHandler(nil, nil)
	app := fiber.New(fiber.Config{RequestMethods: append(fiber.DefaultMethods, "PROPFIND", "PROPPATCH", "REPORT", "MKCOL")})
	app.All("/.well-known/carddav", h.WellKnown)
	dav := app.Group("/dav", func(c *fiber.Ctx) error {
		c.Locals("tenant_id", user)
		c.Locals("user_id", user)
		c.Locals("email", fmt.Sprintf("u%d@example.com", user))
		return c.Next()
	})
	dav.Options("/*", cal.Options)
	dav.Add("PROPFIND", "/:tenant/:user/", cal.Propfind)
	dav.All("/:tenant/:user/addressbooks", h.Handle)
	dav.All("/:tenant/:user/addressbooks/", h.Handle)
	dav.All("/:tenant/:user/addressbooks/:book", h.Handle)
	dav.All("/:tenant/:user/addressbooks/:book/", h.Handle)
	dav.All("/:tenant/:user/addressbooks/:book/:card", h.Handle)
	return env{app: app, store: s, user: user, home: fmt.Sprintf("/dav/%d/%d/addressbooks/", user, user)}
}

type result struct {
	status int
	header http.Header
	body   string
}

func do(t *testing.T, app *fiber.App, method, path, body string, headers ...string) result {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := app.Test(req, -1)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	b, _ := io.ReadAll(resp.Body)
	return result{resp.StatusCode, resp.Header, string(b)}
}

func mustContain(t *testing.T, what, body string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("%s: missing %q in\n%s", what, w, body)
		}
	}
}

func card(uid, fn, email string) string {
	return "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + uid + "\r\nFN:" + fn + "\r\nEMAIL:" + email + "\r\nEND:VCARD\r\n"
}

// defaultBook makes the home create the default address book and returns its path.
func defaultBook(t *testing.T, e env) string {
	t.Helper()
	app, home := e.app, e.home
	r := do(t, app, "PROPFIND", home, "", "Depth", "1")
	if r.status != 207 {
		t.Fatalf("home PROPFIND = %d %s", r.status, r.body)
	}
	m := regexp.MustCompile(`<D:href>(` + regexp.QuoteMeta(home) + `[0-9a-f-]{36}/)</D:href>`).FindStringSubmatch(r.body)
	if m == nil {
		t.Fatalf("no address book in home listing:\n%s", r.body)
	}
	return m[1]
}

func put(t *testing.T, app *fiber.App, path, body string, headers ...string) result {
	t.Helper()
	return do(t, app, "PUT", path, body, append([]string{"Content-Type", "text/vcard; charset=utf-8"}, headers...)...)
}

// ----- tests --------------------------------------------------------------------------------

const propfindBook = `<?xml version="1.0"?>
<D:propfind xmlns:D="DAV:" xmlns:CR="urn:ietf:params:xml:ns:carddav" xmlns:CS="http://calendarserver.org/ns/">
 <D:prop><D:resourcetype/><D:displayname/><CR:addressbook-description/><CS:getctag/><D:sync-token/>
  <CR:supported-address-data/><CR:max-resource-size/><D:current-user-privilege-set/><D:supported-report-set/>
  <D:getetag/></D:prop>
</D:propfind>`

func TestPropfindHomeAndBook(t *testing.T) { eachStore(t, testPropfindHomeAndBook) }

func testPropfindHomeAndBook(t *testing.T, e env) {
	app, home := e.app, e.home
	book := defaultBook(t, e)

	r := do(t, app, "PROPFIND", book, propfindBook, "Depth", "0")
	if r.status != 207 {
		t.Fatalf("book PROPFIND = %d %s", r.status, r.body)
	}
	mustContain(t, "book props", r.body,
		`xmlns:CR="urn:ietf:params:xml:ns:carddav"`,
		`<D:resourcetype><D:collection/><CR:addressbook/></D:resourcetype>`,
		`<D:displayname>Contacts</D:displayname>`,
		`<CR:addressbook-description></CR:addressbook-description>`,
		`<CS:getctag>`, `<D:sync-token>http://cal.example.com/sync/`,
		`<CR:address-data-type content-type="text/vcard" version="3.0"/>`,
		`<CR:address-data-type content-type="text/vcard" version="4.0"/>`,
		`<CR:max-resource-size>1048576</CR:max-resource-size>`,
		`<D:privilege><D:write-content/></D:privilege>`,
		`<CR:addressbook-query/>`, `<CR:addressbook-multiget/>`, `<D:sync-collection/>`,
		`<getetag xmlns="DAV:"/>`, `404 Not Found`) // getetag is not a collection property

	// Depth 1 lists the contacts.
	if r := put(t, app, book+"alice.vcf", card("u-alice", "Alice", "alice@example.com")); r.status != 201 {
		t.Fatalf("PUT = %d %s", r.status, r.body)
	}
	r = do(t, app, "PROPFIND", book, `<D:propfind xmlns:D="DAV:"><D:prop><D:getetag/><D:getcontenttype/></D:prop></D:propfind>`, "Depth", "1")
	mustContain(t, "book depth 1", r.body, `<D:href>`+book+`alice.vcf</D:href>`, `<D:getcontenttype>text/vcard; charset=utf-8</D:getcontenttype>`, `<D:getetag>&quot;`)

	// The contact itself.
	r = do(t, app, "PROPFIND", book+"alice.vcf", `<D:propfind xmlns:D="DAV:" xmlns:CR="urn:ietf:params:xml:ns:carddav"><D:prop><D:getetag/><CR:address-data/></D:prop></D:propfind>`, "Depth", "0")
	mustContain(t, "contact PROPFIND", r.body, `UID:u-alice`, `<D:getetag>&quot;`)

	// The home itself is a plain collection.
	r = do(t, app, "PROPFIND", home, `<D:propfind xmlns:D="DAV:"><D:prop><D:resourcetype/></D:prop></D:propfind>`, "Depth", "0")
	mustContain(t, "home depth 0", r.body, `<D:href>`+home+`</D:href>`, `<D:resourcetype><D:collection/></D:resourcetype>`)
	if strings.Contains(r.body, "addressbook/") {
		t.Errorf("depth 0 must not list books:\n%s", r.body)
	}

	// A book that does not exist.
	if r := do(t, app, "PROPFIND", home+uuid.NewString()+"/", "", "Depth", "0"); r.status != 404 {
		t.Errorf("unknown book PROPFIND = %d", r.status)
	}
}

func TestPutGetDeleteAndPreconditions(t *testing.T) { eachStore(t, testPutGetDeleteAndPreconditions) }

func testPutGetDeleteAndPreconditions(t *testing.T, e env) {
	app, home := e.app, e.home
	book := defaultBook(t, e)
	path := book + "bob%40x.vcf"

	r := put(t, app, path, card("u-bob", "Bob", "bob@example.com"))
	if r.status != 201 || r.header.Get("ETag") == "" {
		t.Fatalf("create = %d etag %q %s", r.status, r.header.Get("ETag"), r.body)
	}
	etag := r.header.Get("ETag")

	// GET returns the stored bytes and the same ETag.
	g := do(t, app, "GET", path, "")
	if g.status != 200 || g.body != card("u-bob", "Bob", "bob@example.com") || g.header.Get("ETag") != etag ||
		!strings.HasPrefix(g.header.Get("Content-Type"), "text/vcard") {
		t.Fatalf("GET = %d %q etag %q ct %q", g.status, g.body, g.header.Get("ETag"), g.header.Get("Content-Type"))
	}
	if h := do(t, app, "HEAD", path, ""); h.status != 200 || h.header.Get("ETag") != etag {
		t.Errorf("HEAD = %d etag %q", h.status, h.header.Get("ETag"))
	}

	// If-None-Match: * on an existing resource fails.
	if r := put(t, app, path, card("u-bob", "Bob 2", "bob@example.com"), "If-None-Match", "*"); r.status != 412 {
		t.Errorf("If-None-Match * on existing = %d", r.status)
	}
	// If-Match with a stale ETag fails.
	if r := put(t, app, path, card("u-bob", "Bob 2", "bob@example.com"), "If-Match", `"stale"`); r.status != 412 {
		t.Errorf("If-Match mismatch = %d", r.status)
	}
	// If-Match on a resource that does not exist fails.
	if r := put(t, app, book+"nobody.vcf", card("u-nobody", "N", "n@example.com"), "If-Match", etag); r.status != 412 {
		t.Errorf("If-Match on missing = %d", r.status)
	}
	// Replace with the right ETag: 204 and a new ETag.
	r = put(t, app, path, card("u-bob", "Bob 2", "bob@example.com"), "If-Match", etag)
	if r.status != 204 || r.header.Get("ETag") == "" || r.header.Get("ETag") == etag {
		t.Fatalf("replace = %d etag %q", r.status, r.header.Get("ETag"))
	}
	newETag := r.header.Get("ETag")

	// Invalid vCards: CARDDAV:valid-address-data.
	for name, body := range map[string]string{
		"garbage":    "hello",
		"no uid":     "BEGIN:VCARD\r\nVERSION:4.0\r\nFN:X\r\nEND:VCARD\r\n",
		"version 2":  "BEGIN:VCARD\r\nVERSION:2.1\r\nUID:x\r\nFN:X\r\nEND:VCARD\r\n",
		"two cards":  card("a", "A", "a@x") + card("b", "B", "b@x"),
		"empty body": "",
	} {
		r := put(t, app, book+"bad.vcf", body)
		if r.status != 403 || !strings.Contains(r.body, "<CR:valid-address-data/>") {
			t.Errorf("%s: PUT = %d %s", name, r.status, r.body)
		}
	}
	// Too large: CARDDAV:max-resource-size.
	big := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:big\r\nFN:Big\r\nNOTE:" + strings.Repeat("x", 1<<20) + "\r\nEND:VCARD\r\n"
	if r := put(t, app, book+"big.vcf", big); r.status != 403 || !strings.Contains(r.body, "<CR:max-resource-size/>") {
		t.Errorf("big PUT = %d %s", r.status, r.body)
	}
	// Wrong media type.
	if r := do(t, app, "PUT", book+"x.vcf", card("x", "X", "x@x"), "Content-Type", "text/calendar"); r.status != 415 {
		t.Errorf("text/calendar PUT = %d", r.status)
	}
	// UID already used by another resource: CARDDAV:no-uid-conflict naming it.
	r = put(t, app, book+"other.vcf", card("u-bob", "Other", "o@example.com"))
	if r.status != 409 || !strings.Contains(r.body, "<CR:no-uid-conflict><D:href>"+book+"bob@x.vcf</D:href></CR:no-uid-conflict>") {
		t.Errorf("UID conflict = %d %s", r.status, r.body)
	}
	// PUT into an address book that does not exist.
	if r := put(t, app, home+uuid.NewString()+"/x.vcf", card("x", "X", "x@x")); r.status != 409 {
		t.Errorf("PUT into missing book = %d", r.status)
	}

	// DELETE: If-Match is checked, then the contact is gone.
	if r := do(t, app, "DELETE", path, "", "If-Match", etag); r.status != 412 {
		t.Errorf("DELETE stale If-Match = %d", r.status)
	}
	if r := do(t, app, "DELETE", path, "", "If-Match", newETag); r.status != 204 {
		t.Errorf("DELETE = %d", r.status)
	}
	if r := do(t, app, "GET", path, ""); r.status != 404 {
		t.Errorf("GET after DELETE = %d", r.status)
	}
	if r := do(t, app, "DELETE", path, ""); r.status != 404 {
		t.Errorf("second DELETE = %d", r.status)
	}
}

func TestMultigetAndQuery(t *testing.T) { eachStore(t, testMultigetAndQuery) }

func testMultigetAndQuery(t *testing.T, e env) {
	app, home := e.app, e.home
	book := defaultBook(t, e)
	put(t, app, book+"a.vcf", card("ua", "Alice Smith", "alice@example.com"))
	put(t, app, book+"b.vcf", card("ub", "Bob Jones", "bob@corp.test"))
	put(t, app, book+"c.vcf", "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:uc\r\nFN:Carol\r\nN:;Carol;;;\r\nTEL;TYPE=CELL:+1 555 0100\r\nNICKNAME:Caz\r\nORG:Acme\r\nEND:VCARD\r\n")

	r := do(t, app, "REPORT", book, `<?xml version="1.0"?>
<CR:addressbook-multiget xmlns:D="DAV:" xmlns:CR="urn:ietf:params:xml:ns:carddav">
 <D:prop><D:getetag/><CR:address-data/></D:prop>
 <D:href>`+book+`a.vcf</D:href><D:href>`+book+`missing.vcf</D:href><D:href>`+home+uuid.NewString()+`/a.vcf</D:href>
</CR:addressbook-multiget>`, "Depth", "1")
	if r.status != 207 {
		t.Fatalf("multiget = %d %s", r.status, r.body)
	}
	mustContain(t, "multiget", r.body, "UID:ua", `<D:getetag>&quot;`, `<D:href>`+book+`missing.vcf</D:href><D:status>HTTP/1.1 404 Not Found</D:status>`)
	if strings.Count(r.body, "404 Not Found") != 2 {
		t.Errorf("multiget: want 2 not-found hrefs:\n%s", r.body)
	}

	query := func(filter string) string {
		return `<?xml version="1.0"?><CR:addressbook-query xmlns:D="DAV:" xmlns:CR="urn:ietf:params:xml:ns:carddav">
<D:prop><D:getetag/></D:prop>` + filter + `</CR:addressbook-query>`
	}
	hrefs := func(body string) []string {
		var out []string
		for _, m := range regexp.MustCompile(`<D:href>[^<]*/([a-z]+)\.vcf</D:href>`).FindAllStringSubmatch(body, -1) {
			out = append(out, m[1])
		}
		sort.Strings(out)
		return out
	}
	cases := []struct {
		name, filter string
		want         string
	}{
		{"no filter", ``, "a b c"},
		{"email contains", `<CR:filter><CR:prop-filter name="EMAIL"><CR:text-match collation="i;unicode-casemap" match-type="contains">EXAMPLE</CR:text-match></CR:prop-filter></CR:filter>`, "a"},
		{"email equals", `<CR:filter><CR:prop-filter name="EMAIL"><CR:text-match match-type="equals">bob@corp.test</CR:text-match></CR:prop-filter></CR:filter>`, "b"},
		{"fn starts-with", `<CR:filter><CR:prop-filter name="FN"><CR:text-match match-type="starts-with">ali</CR:text-match></CR:prop-filter></CR:filter>`, "a"},
		{"fn ends-with", `<CR:filter><CR:prop-filter name="FN"><CR:text-match match-type="ends-with">jones</CR:text-match></CR:prop-filter></CR:filter>`, "b"},
		{"tel", `<CR:filter><CR:prop-filter name="TEL"><CR:text-match>555</CR:text-match></CR:prop-filter></CR:filter>`, "c"},
		{"nickname", `<CR:filter><CR:prop-filter name="NICKNAME"><CR:text-match>caz</CR:text-match></CR:prop-filter></CR:filter>`, "c"},
		{"org", `<CR:filter><CR:prop-filter name="ORG"><CR:text-match>acme</CR:text-match></CR:prop-filter></CR:filter>`, "c"},
		{"anyof", `<CR:filter test="anyof"><CR:prop-filter name="FN"><CR:text-match>alice</CR:text-match></CR:prop-filter><CR:prop-filter name="ORG"><CR:text-match>acme</CR:text-match></CR:prop-filter></CR:filter>`, "a c"},
		{"allof", `<CR:filter test="allof"><CR:prop-filter name="FN"><CR:text-match>alice</CR:text-match></CR:prop-filter><CR:prop-filter name="ORG"><CR:text-match>acme</CR:text-match></CR:prop-filter></CR:filter>`, ""},
		{"negate", `<CR:filter><CR:prop-filter name="FN"><CR:text-match negate-condition="yes">alice</CR:text-match></CR:prop-filter></CR:filter>`, "b c"},
		{"is-not-defined", `<CR:filter><CR:prop-filter name="EMAIL"><CR:is-not-defined/></CR:prop-filter></CR:filter>`, "c"},
		{"defined", `<CR:filter><CR:prop-filter name="TEL"/></CR:filter>`, "c"},
		{"octet is case-sensitive", `<CR:filter><CR:prop-filter name="FN"><CR:text-match collation="i;octet">alice</CR:text-match></CR:prop-filter></CR:filter>`, ""},
	}
	for _, tc := range cases {
		r := do(t, app, "REPORT", book, query(tc.filter), "Depth", "1")
		if r.status != 207 {
			t.Errorf("%s: status %d %s", tc.name, r.status, r.body)
			continue
		}
		if got := strings.Join(hrefs(r.body), " "); got != tc.want {
			t.Errorf("%s: got %q, want %q\n%s", tc.name, got, tc.want, r.body)
		}
	}

	// limit/nresults cuts the result and says so with a 507 for the collection.
	r = do(t, app, "REPORT", book, query(`<CR:limit><CR:nresults>2</CR:nresults></CR:limit>`), "Depth", "1")
	if got := len(hrefs(r.body)); got != 2 {
		t.Errorf("limit: %d results\n%s", got, r.body)
	}
	mustContain(t, "limit", r.body, "507 Insufficient Storage", "<D:number-of-matches-within-limits/>")

	// Unsupported collation.
	r = do(t, app, "REPORT", book, query(`<CR:filter><CR:prop-filter name="FN"><CR:text-match collation="x;unknown">a</CR:text-match></CR:prop-filter></CR:filter>`))
	if r.status != 403 || !strings.Contains(r.body, "<CR:supported-collation/>") {
		t.Errorf("unknown collation = %d %s", r.status, r.body)
	}
}

func TestSyncCollection(t *testing.T) { eachStore(t, testSyncCollection) }

func testSyncCollection(t *testing.T, e env) {
	app := e.app
	book := defaultBook(t, e)
	sync := func(token string) result {
		return do(t, app, "REPORT", book, `<?xml version="1.0"?><D:sync-collection xmlns:D="DAV:" xmlns:CR="urn:ietf:params:xml:ns:carddav">
<D:sync-token>`+token+`</D:sync-token><D:sync-level>1</D:sync-level><D:prop><D:getetag/></D:prop></D:sync-collection>`)
	}
	tokenOf := func(body string) string {
		m := regexp.MustCompile(`<D:sync-token>([^<]*)</D:sync-token></D:multistatus>`).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("no sync-token in\n%s", body)
		}
		return m[1]
	}

	put(t, app, book+"a.vcf", card("ua", "A", "a@x"))
	put(t, app, book+"b.vcf", card("ub", "B", "b@x"))
	put(t, app, book+"gone.vcf", card("ug", "G", "g@x"))
	do(t, app, "DELETE", book+"gone.vcf", "")

	// Initial sync: every contact that exists now, nothing deleted.
	r := sync("")
	if r.status != 207 {
		t.Fatalf("initial sync = %d %s", r.status, r.body)
	}
	mustContain(t, "initial", r.body, book+"a.vcf", book+"b.vcf")
	if strings.Contains(r.body, "gone.vcf") {
		t.Errorf("initial sync must not list deleted contacts:\n%s", r.body)
	}
	tok := tokenOf(r.body)

	// Nothing changed: no responses, same token.
	r = sync(tok)
	if strings.Contains(r.body, "<D:response>") || tokenOf(r.body) != tok {
		t.Errorf("no-change sync:\n%s", r.body)
	}

	// Incremental: one modified, one deleted, one created.
	put(t, app, book+"a.vcf", card("ua", "A2", "a@x"))
	do(t, app, "DELETE", book+"b.vcf", "")
	put(t, app, book+"c.vcf", card("uc", "C", "c@x"))
	r = sync(tok)
	mustContain(t, "incremental", r.body,
		`<D:href>`+book+`a.vcf</D:href><D:propstat>`,
		`<D:href>`+book+`b.vcf</D:href><D:status>HTTP/1.1 404 Not Found</D:status>`,
		`<D:href>`+book+`c.vcf</D:href><D:propstat>`)
	if tokenOf(r.body) == tok {
		t.Error("token must change after writes")
	}

	// Unknown token: 403 valid-sync-token.
	r = sync("http://cal.example.com/sync/bogus")
	if r.status != 403 || !strings.Contains(r.body, "<D:valid-sync-token/>") {
		t.Errorf("invalid token = %d %s", r.status, r.body)
	}
}

func TestProppatchMkcolDeleteBook(t *testing.T) { eachStore(t, testProppatchMkcolDeleteBook) }

func testProppatchMkcolDeleteBook(t *testing.T, e env) {
	app, home := e.app, e.home
	book := defaultBook(t, e)

	r := do(t, app, "PROPPATCH", book, `<?xml version="1.0"?><D:propertyupdate xmlns:D="DAV:" xmlns:CR="urn:ietf:params:xml:ns:carddav">
<D:set><D:prop><D:displayname>Work</D:displayname><CR:addressbook-description>Colleagues</CR:addressbook-description></D:prop></D:set></D:propertyupdate>`)
	if r.status != 207 || !strings.Contains(r.body, "200 OK") {
		t.Fatalf("PROPPATCH = %d %s", r.status, r.body)
	}
	r = do(t, app, "PROPFIND", book, propfindBook, "Depth", "0")
	mustContain(t, "after PROPPATCH", r.body, "<D:displayname>Work</D:displayname>", "<CR:addressbook-description>Colleagues</CR:addressbook-description>")

	// A property that cannot be set fails the whole request.
	r = do(t, app, "PROPPATCH", book, `<D:propertyupdate xmlns:D="DAV:" xmlns:X="urn:x"><D:set><D:prop><D:displayname>Nope</D:displayname><X:color>red</X:color></D:prop></D:set></D:propertyupdate>`)
	mustContain(t, "failed PROPPATCH", r.body, "403 Forbidden", "424 Failed Dependency")
	r = do(t, app, "PROPFIND", book, propfindBook, "Depth", "0")
	mustContain(t, "after failed PROPPATCH", r.body, "<D:displayname>Work</D:displayname>")

	// Extended MKCOL creates an address book at the client's UUID.
	id := uuid.NewString()
	mk := `<?xml version="1.0"?><D:mkcol xmlns:D="DAV:" xmlns:CR="urn:ietf:params:xml:ns:carddav"><D:set><D:prop>
<D:resourcetype><D:collection/><CR:addressbook/></D:resourcetype><D:displayname>Family</D:displayname>
<CR:addressbook-description>Relatives</CR:addressbook-description></D:prop></D:set></D:mkcol>`
	if r := do(t, app, "MKCOL", home+id+"/", mk); r.status != 201 {
		t.Fatalf("MKCOL = %d %s", r.status, r.body)
	}
	r = do(t, app, "PROPFIND", home+id+"/", propfindBook, "Depth", "0")
	mustContain(t, "new book", r.body, "<D:displayname>Family</D:displayname>", "Relatives", "<CR:addressbook/>")
	if r := do(t, app, "MKCOL", home+id+"/", mk); r.status != 405 {
		t.Errorf("MKCOL on existing = %d", r.status)
	}
	if r := do(t, app, "MKCOL", home+"not-a-uuid/", mk); r.status != 403 {
		t.Errorf("MKCOL non-UUID = %d", r.status)
	}
	if r := do(t, app, "MKCOL", home+strings.ToUpper(uuid.NewString())+"/", mk); r.status != 403 {
		t.Errorf("MKCOL uppercase UUID = %d", r.status)
	}
	calendarMk := `<D:mkcol xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:set><D:prop><D:resourcetype><D:collection/><C:calendar/></D:resourcetype></D:prop></D:set></D:mkcol>`
	if r := do(t, app, "MKCOL", home+uuid.NewString()+"/", calendarMk); r.status != 403 || !strings.Contains(r.body, "valid-resourcetype") {
		t.Errorf("MKCOL calendar = %d %s", r.status, r.body)
	}

	// Home lists both books; DELETE removes one.
	r = do(t, app, "PROPFIND", home, "", "Depth", "1")
	mustContain(t, "home", r.body, book, home+id+"/")
	if r := do(t, app, "DELETE", home+id+"/", ""); r.status != 204 {
		t.Errorf("DELETE book = %d", r.status)
	}
	if r := do(t, app, "PROPFIND", home+id+"/", "", "Depth", "0"); r.status != 404 {
		t.Errorf("deleted book PROPFIND = %d", r.status)
	}
}

func TestOtherUsersPathIsRefused(t *testing.T) { eachStore(t, testOtherUsersPathIsRefused) }

func testOtherUsersPathIsRefused(t *testing.T, e env) {
	app, home := e.app, e.home
	// Another user's address book, addressed under their own path: the path check refuses it.
	o := e.user + 500000
	other := &models.AddressBook{TenantID: o, UserID: o, Name: "Theirs"}
	if err := e.store.CreateAddressBook(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	theirs := fmt.Sprintf("/dav/%d/%d/addressbooks/", o, o)
	for _, tc := range []struct{ method, path, body string }{
		{"PROPFIND", theirs, ""},
		{"PROPFIND", theirs + other.ID + "/", ""},
		{"GET", theirs + other.ID + "/x.vcf", ""},
		{"PUT", theirs + other.ID + "/x.vcf", card("x", "X", "x@x")},
		{"DELETE", theirs + other.ID + "/", ""},
		{"MKCOL", theirs + uuid.NewString() + "/", ""},
		{"REPORT", fmt.Sprintf("/dav/%d/%d/addressbooks/", e.user, o) + other.ID + "/", `<D:sync-collection xmlns:D="DAV:"><D:sync-token/></D:sync-collection>`},
	} {
		if r := do(t, app, tc.method, tc.path, tc.body, "Content-Type", "text/vcard"); r.status != 403 {
			t.Errorf("%s %s = %d, want 403", tc.method, tc.path, r.status)
		}
	}
	// Under one's own path, another user's book id is simply not found.
	if r := do(t, app, "PROPFIND", home+other.ID+"/", "", "Depth", "0"); r.status != 404 {
		t.Errorf("other book under own home = %d, want 404", r.status)
	}
	if r := put(t, app, home+other.ID+"/x.vcf", card("x", "X", "x@x")); r.status != 409 {
		t.Errorf("PUT into other book under own home = %d, want 409", r.status)
	}
}

func TestPrincipalAdvertisesAddressBookHome(t *testing.T) {
	e := newEnv(newFakeStore())
	app, home := e.app, e.home
	r := do(t, app, "PROPFIND", fmt.Sprintf("/dav/%d/%d/", e.user, e.user), `<D:propfind xmlns:D="DAV:" xmlns:CR="urn:ietf:params:xml:ns:carddav"><D:prop><CR:addressbook-home-set/></D:prop></D:propfind>`, "Depth", "0")
	if r.status != 207 {
		t.Fatalf("principal PROPFIND = %d %s", r.status, r.body)
	}
	mustContain(t, "principal", r.body, `<CR:addressbook-home-set xmlns:CR="urn:ietf:params:xml:ns:carddav"><D:href>`+home+`</D:href></CR:addressbook-home-set>`, "200 OK")

	o := do(t, app, "OPTIONS", home, "")
	if !strings.Contains(o.header.Get("DAV"), "addressbook") {
		t.Errorf("OPTIONS DAV = %q", o.header.Get("DAV"))
	}
}

func TestWellKnownCardDAV(t *testing.T) {
	app := newEnv(newFakeStore()).app
	for _, m := range []string{"GET", "PROPFIND"} {
		r := do(t, app, m, "/.well-known/carddav", "")
		if r.status != 307 || r.header.Get("Location") != "/dav/" {
			t.Errorf("%s /.well-known/carddav = %d %q", m, r.status, r.header.Get("Location"))
		}
	}
}
