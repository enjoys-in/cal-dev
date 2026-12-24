package jmap

// Integration tests for JMAP Contacts (RFC 9610) against a real database. Needs a disposable
// PostgreSQL server:
//
//	CALDEV_TEST_DATABASE_URL=postgres://postgres@localhost:55432/postgres?sslmode=disable \
//	    go test ./internal/jmap -run Contacts -v
//
// Each test creates (and drops) its own database and applies every migration.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/enjoys-in/cal-dev/internal/config"
	airsenddrv "github.com/enjoys-in/cal-dev/internal/driver/airsend"
	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/enjoys-in/cal-dev/internal/store"
	"github.com/gofiber/fiber/v2"
)

// newContactsTestStore creates (and drops at the end) a database with every migration
// applied, as a new server does (a copy of the store package's newSyncTestStore).
func newContactsTestStore(t *testing.T) *store.Store {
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
	dbName := fmt.Sprintf("caldev_jmapcontacts_%d", time.Now().UnixNano())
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
	return s
}

const ctUser = 61

type jmapTester struct {
	t *testing.T
	h *Handler
}

// call runs a method; it fails the test on a method error.
func (j jmapTester) call(method string, args map[string]any) map[string]any {
	j.t.Helper()
	out, err := j.try(method, args)
	if err != nil {
		j.t.Fatalf("%s: %v", method, err)
	}
	return out
}

// try runs a method and returns its response or its *MethodError.
func (j jmapTester) try(method string, args map[string]any) (map[string]any, error) {
	j.t.Helper()
	raw, err := j.h.Invoke(context.Background(), ctUser, ctUser, "ann@contacts.test", method, args)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		j.t.Fatal(err)
	}
	return out, nil
}

func methodErrType(err error) string {
	var me *MethodError
	if errors.As(err, &me) {
		return me.Type
	}
	return ""
}

// ids returns the strings of a JSON array.
func ids(v any) []string {
	out := []string{}
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	sort.Strings(out)
	return out
}

func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }

func TestContactsSessionCapability(t *testing.T) {
	h := &Handler{}
	sess := h.session(ctUser, ctUser, "ann@contacts.test")
	if _, ok := sess.Capabilities[contactsCapability]; !ok {
		t.Fatal("session must advertise " + contactsCapability)
	}
	acct := asMap(sess.Accounts[accountIDOf(ctUser, ctUser)])
	caps := asMap(acct["accountCapabilities"])
	cc, ok := caps[contactsCapability].(map[string]interface{})
	if !ok || cc["maxAddressBooksPerCard"] != 1 || cc["mayCreateAddressBook"] != true {
		t.Fatalf("account capability = %#v", caps[contactsCapability])
	}
	if sess.PrimaryAccounts[contactsCapability] != accountIDOf(ctUser, ctUser) {
		t.Fatalf("primaryAccounts = %v", sess.PrimaryAccounts)
	}
}

func TestContactsJMAP(t *testing.T) {
	s := newContactsTestStore(t)
	ctx := context.Background()
	j := jmapTester{t, NewHandler(s, "http://cal.test", nil)}
	acct := accountIDOf(ctUser, ctUser)

	// The default address book exists after the first call.
	books := j.call("AddressBook/get", map[string]any{"accountId": acct, "ids": nil})
	list := books["list"].([]any)
	if len(list) != 1 || asMap(list[0])["name"] != store.DefaultAddressBookName || asMap(list[0])["isDefault"] != true {
		t.Fatalf("AddressBook/get = %v", books)
	}
	defBook := asMap(list[0])["id"].(string)
	if _, err := j.try("AddressBook/get", map[string]any{"accountId": "999:999"}); methodErrType(err) != "accountNotFound" {
		t.Fatalf("foreign accountId: %v", err)
	}

	state0 := j.call("ContactCard/get", map[string]any{"ids": []string{}})["state"].(string)

	// Create.
	set := j.call("ContactCard/set", map[string]any{"accountId": acct, "create": map[string]any{
		"c1": map[string]any{
			"@type":  "Card",
			"name":   map[string]any{"components": []any{map[string]any{"kind": "given", "value": "Ada"}, map[string]any{"kind": "surname", "value": "Lovelace"}}},
			"emails": map[string]any{"e1": map[string]any{"address": "ada@example.com", "contexts": map[string]any{"work": true}}},
			"phones": map[string]any{"p1": map[string]any{"number": "+44 20 7946 0000", "features": map[string]any{"mobile": true}}},
			"notes":  map[string]any{"n1": map[string]any{"note": "First programmer"}},
		},
		"bad": map[string]any{"emails": "not an object"},
	}})
	created := asMap(asMap(set["created"])["c1"])
	cardID, _ := created["id"].(string)
	if cardID == "" || !strings.HasPrefix(created["uid"].(string), "urn:uuid:") || asMap(created["addressBookIds"])[defBook] != true {
		t.Fatalf("create = %v", set)
	}
	if e := asMap(asMap(set["notCreated"])["bad"]); e["type"] != "invalidProperties" || fmt.Sprint(e["properties"]) != "[emails]" {
		t.Fatalf("notCreated = %v", set["notCreated"])
	}
	state1 := set["newState"].(string)
	if state1 == state0 || set["oldState"] != state0 {
		t.Fatalf("states: %v -> %v", set["oldState"], state1)
	}
	stored, err := s.GetContactByID(ctx, ctUser, cardID)
	if err != nil || stored == nil || stored.FullName != "Ada Lovelace" || stored.ResourceName != cardID ||
		!strings.Contains(stored.RawVCard, "VERSION:4.0") || fmt.Sprint(stored.Emails) != "[ada@example.com]" {
		t.Fatalf("stored = %+v %v", stored, err)
	}

	// Get.
	got := j.call("ContactCard/get", map[string]any{"ids": []string{cardID, "00000000-0000-0000-0000-000000000000"}})
	card := asMap(got["list"].([]any)[0])
	if card["id"] != cardID || asMap(card["name"])["full"] != "Ada Lovelace" || asMap(asMap(card["emails"])["e1"])["address"] != "ada@example.com" ||
		asMap(card["addressBookIds"])[defBook] != true || got["state"] != state1 || len(got["notFound"].([]any)) != 1 {
		t.Fatalf("get = %v", got)
	}
	got = j.call("ContactCard/get", map[string]any{"ids": nil, "properties": []string{"name"}})
	if card := asMap(got["list"].([]any)[0]); len(card) != 2 || card["name"] == nil {
		t.Fatalf("properties filter = %v", card)
	}

	// A card written over CardDAV, with properties JSContact has no mapping for.
	raw := "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:dav-card-1\r\nFN:Charles Babbage\r\nN:Babbage;Charles;;;\r\n" +
		"EMAIL;TYPE=home:charles@example.org\r\nX-CUSTOM;X-PARAM=a:keep me\r\nPHOTO:https://example.org/c.jpg\r\nEND:VCARD\r\n"
	dav := &models.Contact{TenantID: ctUser, UserID: ctUser, AddressBookID: defBook, UID: "dav-card-1", ResourceName: "dav-card-1",
		FullName: "Charles Babbage", Emails: []string{"charles@example.org"}, RawVCard: raw}
	if _, err := s.PutContact(ctx, dav); err != nil {
		t.Fatal(err)
	}

	// Query.
	query := func(filter map[string]any, extra ...any) []string {
		t.Helper()
		args := map[string]any{"filter": filter}
		if len(extra) == 2 {
			args[extra[0].(string)] = extra[1]
		}
		res := j.call("ContactCard/query", args)
		return ids(res["ids"])
	}
	all := j.call("ContactCard/query", map[string]any{})
	if fmt.Sprint(all["ids"]) != fmt.Sprintf("[%s %s]", cardID, dav.ID) || all["total"] != float64(2) {
		t.Fatalf("query all (by name) = %v", all)
	}
	for name, tc := range map[string]struct {
		filter map[string]any
		want   []string
	}{
		"text":          {map[string]any{"text": "lovelace"}, []string{cardID}},
		"email":         {map[string]any{"email": "ada@example.com"}, []string{cardID}},
		"email partial": {map[string]any{"email": "example.org"}, []string{dav.ID}},
		"name":          {map[string]any{"name": "Babbage"}, []string{dav.ID}},
		"name/given":    {map[string]any{"name/given": "ada"}, []string{cardID}},
		"note":          {map[string]any{"note": "programmer"}, []string{cardID}},
		"inAddressBook": {map[string]any{"inAddressBook": defBook}, ids([]any{cardID, dav.ID})},
		"phone":         {map[string]any{"phone": "7946"}, []string{cardID}},
		"no match":      {map[string]any{"email": "nobody@example.com"}, []string{}},
		"OR":            {map[string]any{"operator": "OR", "conditions": []any{map[string]any{"name": "ada"}, map[string]any{"name": "charles"}}}, ids([]any{cardID, dav.ID})},
		"NOT":           {map[string]any{"operator": "NOT", "conditions": []any{map[string]any{"name": "ada"}}}, []string{dav.ID}},
	} {
		if got := query(tc.filter); fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("query %s = %v, want %v", name, got, tc.want)
		}
	}
	if res := j.call("ContactCard/query", map[string]any{"position": 1, "limit": 1}); fmt.Sprint(res["ids"]) != fmt.Sprintf("[%s]", dav.ID) || res["total"] != float64(2) {
		t.Errorf("paging = %v", res)
	}
	if res := j.call("ContactCard/query", map[string]any{"sort": []any{map[string]any{"property": "name", "isAscending": false}}}); fmt.Sprint(res["ids"]) != fmt.Sprintf("[%s %s]", dav.ID, cardID) {
		t.Errorf("descending = %v", res)
	}
	if _, err := j.try("ContactCard/query", map[string]any{"filter": map[string]any{"bogus": "x"}}); methodErrType(err) != "unsupportedFilter" {
		t.Errorf("bogus filter: %v", err)
	}
	if _, err := j.try("ContactCard/queryChanges", map[string]any{"sinceQueryState": "1"}); methodErrType(err) != "cannotCalculateChanges" {
		t.Errorf("queryChanges: %v", err)
	}

	// Update with a patch; the CardDAV card keeps what JSContact does not cover.
	stateBeforeUpdate := j.call("ContactCard/get", map[string]any{"ids": []string{}})["state"].(string)
	set = j.call("ContactCard/set", map[string]any{"update": map[string]any{
		dav.ID: map[string]any{"emails/e1/address": "babbage@example.org", "titles": map[string]any{"t1": map[string]any{"name": "Inventor"}}},
		cardID: map[string]any{"notes/n1": nil},
	}})
	if _, ok := asMap(set["updated"])[dav.ID]; !ok || len(asMap(set["notUpdated"])) != 0 {
		t.Fatalf("update = %v", set)
	}
	dav2, _ := s.GetContactByID(ctx, ctUser, dav.ID)
	for _, want := range []string{"X-CUSTOM;X-PARAM=a:keep me", "PHOTO:https://example.org/c.jpg", "EMAIL;TYPE=home:babbage@example.org", "TITLE:Inventor", "UID:dav-card-1"} {
		if !strings.Contains(dav2.RawVCard, want) {
			t.Errorf("after update the card lacks %q:\n%s", want, dav2.RawVCard)
		}
	}
	if fmt.Sprint(dav2.Emails) != "[babbage@example.org]" || dav2.ResourceName != "dav-card-1" {
		t.Errorf("stored fields after update: %+v", dav2)
	}
	if c1, _ := s.GetContactByID(ctx, ctUser, cardID); strings.Contains(c1.RawVCard, "NOTE") {
		t.Errorf("note must be gone:\n%s", c1.RawVCard)
	}
	for name, patch := range map[string]map[string]any{
		"uid":            {"uid": "other"},
		"bad patch":      {"nosuch/address": "x"},
		"two books":      {"addressBookIds": map[string]any{defBook: true, "00000000-0000-0000-0000-000000000001": true}},
		"unknown book":   {"addressBookIds": map[string]any{"00000000-0000-0000-0000-000000000001": true}},
		"bad email type": {"emails/e1": "x"},
	} {
		res := j.call("ContactCard/set", map[string]any{"update": map[string]any{cardID: patch}})
		if e := asMap(asMap(res["notUpdated"])[cardID]); e == nil {
			t.Errorf("%s: update must fail: %v", name, res)
		}
	}

	// Changes since before the update: both cards updated.
	ch := j.call("ContactCard/changes", map[string]any{"sinceState": stateBeforeUpdate})
	if fmt.Sprint(ids(ch["updated"])) != fmt.Sprint(ids([]any{cardID, dav.ID})) || len(ch["created"].([]any)) != 0 || len(ch["destroyed"].([]any)) != 0 {
		t.Fatalf("changes after update = %v", ch)
	}
	// From the beginning: both created.
	if ch := j.call("ContactCard/changes", map[string]any{"sinceState": state0}); len(ch["created"].([]any)) != 2 {
		t.Fatalf("changes from state0 = %v", ch)
	}
	if ch := j.call("ContactCard/changes", map[string]any{"sinceState": state0, "maxChanges": 1}); ch["hasMoreChanges"] != true || len(ch["created"].([]any)) != 1 {
		t.Fatalf("changes maxChanges = %v", ch)
	}
	for _, bad := range []string{"garbage", "999999999", ""} {
		if _, err := j.try("ContactCard/changes", map[string]any{"sinceState": bad}); methodErrType(err) != "cannotCalculateChanges" {
			t.Errorf("sinceState %q: %v", bad, err)
		}
	}

	// ifInState.
	if _, err := j.try("ContactCard/set", map[string]any{"ifInState": state0, "destroy": []string{cardID}}); methodErrType(err) != "stateMismatch" {
		t.Fatalf("ifInState mismatch: %v", err)
	}
	cur := j.call("ContactCard/get", map[string]any{"ids": []string{}})["state"].(string)

	// Duplicate uid.
	res := j.call("ContactCard/set", map[string]any{"create": map[string]any{"dup": map[string]any{"uid": "dav-card-1", "name": map[string]any{"full": "Dup"}}}})
	if e := asMap(asMap(res["notCreated"])["dup"]); e["type"] != "alreadyExists" || e["existingId"] != dav.ID {
		t.Fatalf("duplicate uid = %v", res)
	}

	// Destroy, then changes shows it destroyed.
	res = j.call("ContactCard/set", map[string]any{"ifInState": cur, "destroy": []string{cardID, "00000000-0000-0000-0000-000000000000"}})
	if fmt.Sprint(res["destroyed"]) != fmt.Sprintf("[%s]", cardID) || len(asMap(res["notDestroyed"])) != 1 {
		t.Fatalf("destroy = %v", res)
	}
	ch = j.call("ContactCard/changes", map[string]any{"sinceState": cur})
	if fmt.Sprint(ch["destroyed"]) != fmt.Sprintf("[%s]", cardID) || ch["newState"] != res["newState"] {
		t.Fatalf("changes after destroy = %v (set %v)", ch, res)
	}

	// Address books: create, move a card in, destroy needs onDestroyRemoveContents.
	bookState := j.call("AddressBook/get", map[string]any{})["state"].(string)
	if ch := j.call("AddressBook/changes", map[string]any{"sinceState": bookState}); len(ch["updated"].([]any)) != 0 || ch["newState"] != bookState {
		t.Fatalf("AddressBook/changes same state = %v", ch)
	}
	res = j.call("AddressBook/set", map[string]any{"ifInState": bookState, "create": map[string]any{
		"w":    map[string]any{"name": "Work", "description": "colleagues", "sortOrder": 2},
		"bad":  map[string]any{"name": ""},
		"bad2": map[string]any{"name": "x", "color": "red"},
	}})
	work := asMap(asMap(res["created"])["w"])["id"].(string)
	if work == "" || len(asMap(res["notCreated"])) != 2 || res["newState"] == bookState {
		t.Fatalf("AddressBook/set create = %v", res)
	}
	if _, err := j.try("AddressBook/changes", map[string]any{"sinceState": bookState}); methodErrType(err) != "cannotCalculateChanges" {
		t.Fatalf("AddressBook/changes old state: %v", err)
	}
	if _, err := j.try("AddressBook/set", map[string]any{"ifInState": bookState, "destroy": []string{work}}); methodErrType(err) != "stateMismatch" {
		t.Fatalf("AddressBook ifInState: %v", err)
	}
	res = j.call("ContactCard/set", map[string]any{"update": map[string]any{dav.ID: map[string]any{"addressBookIds": map[string]any{work: true}}}})
	if _, ok := asMap(res["updated"])[dav.ID]; !ok {
		t.Fatalf("move = %v", res)
	}
	if moved, _ := s.GetContactByID(ctx, ctUser, dav.ID); moved.AddressBookID != work {
		t.Fatalf("card is in %s, want %s", moved.AddressBookID, work)
	}
	if q := query(map[string]any{"inAddressBook": work}); fmt.Sprint(q) != fmt.Sprintf("[%s]", dav.ID) {
		t.Fatalf("inAddressBook work = %v", q)
	}
	res = j.call("AddressBook/set", map[string]any{"destroy": []string{work}})
	if e := asMap(asMap(res["notDestroyed"])[work]); e["type"] != "addressBookHasContents" {
		t.Fatalf("destroy non-empty book = %v", res)
	}
	res = j.call("AddressBook/set", map[string]any{"update": map[string]any{work: map[string]any{"isDefault": true, "name": "Work stuff"}}})
	if asMap(asMap(res["updated"])[defBook])["isDefault"] != false {
		t.Fatalf("the old default must be reported: %v", res)
	}
	res = j.call("AddressBook/set", map[string]any{"destroy": []string{work}, "onDestroyRemoveContents": true})
	if fmt.Sprint(res["destroyed"]) != fmt.Sprintf("[%s]", work) {
		t.Fatalf("destroy with contents = %v", res)
	}
	if gone, _ := s.GetContactByID(ctx, ctUser, dav.ID); gone != nil {
		t.Fatal("the card must be gone with its address book")
	}
	books = j.call("AddressBook/get", map[string]any{})
	if l := books["list"].([]any); len(l) != 1 || asMap(l[0])["id"] != defBook || asMap(l[0])["isDefault"] != true {
		t.Fatalf("the remaining book must be the default again: %v", books)
	}
}

// One request: create an address book and a card in it with a "#creation id" reference.
func TestContactsCreationReferences(t *testing.T) {
	s := newContactsTestStore(t)
	h := NewHandler(s, "http://cal.test", nil)
	app := fiber.New()
	app.Post("/jmap/api", func(c *fiber.Ctx) error {
		c.Locals("tenant_id", ctUser)
		c.Locals("user_id", ctUser)
		c.Locals("email", "ann@contacts.test")
		return c.Next()
	}, h.API)
	body := `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:contacts"],"methodCalls":[
		["AddressBook/set",{"create":{"fam":{"name":"Family"}}},"0"],
		["ContactCard/set",{"create":{"mum":{"addressBookIds":{"#fam":true},"name":{"full":"Mum"}}}},"1"],
		["ContactCard/get",{"ids":["#mum"],"properties":["addressBookIds"]},"2"]
	]}`
	req := httptest.NewRequest("POST", "/jmap/api", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, 10000)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	var out struct {
		MethodResponses [][]json.RawMessage `json:"methodResponses"`
	}
	if err := json.Unmarshal(b, &out); err != nil || len(out.MethodResponses) != 3 {
		t.Fatalf("response %s: %v", b, err)
	}
	var books, get map[string]any
	json.Unmarshal(out.MethodResponses[0][1], &books)
	json.Unmarshal(out.MethodResponses[2][1], &get)
	fam := asMap(asMap(books["created"])["fam"])["id"]
	list, _ := get["list"].([]any)
	if fam == nil || len(list) != 1 || asMap(asMap(list[0])["addressBookIds"])[fam.(string)] != true {
		t.Fatalf("response: %s", b)
	}
}
