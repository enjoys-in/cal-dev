package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Limits of the contact tools.
const (
	defaultContactLimit = 25
	maxContactLimit     = 100
	maxContactValues    = 20 // emails or phones per contact in create_contact / update_contact
)

// registerContactTools adds the address-book tools to s. They run JMAP Contacts (RFC 9610)
// methods as the caller; cards are JSContact (RFC 9553), mapped here to a flat shape.
func registerContactTools(s *mcp.Server, j JMAP) {
	t := &contactTools{jmap: j}

	addTool(s, ToolSpec{
		Name:        "list_address_books",
		Title:       "List address books",
		Description: "List the account's address books with their ids and names, and which one is the default.",
		ReadOnly:    true,
	}, t.listAddressBooks)

	addTool(s, ToolSpec{
		Name:  "search_contacts",
		Title: "Search contacts",
		Description: "Find contacts in the account's address books whose name, email, phone, organization or notes contain " +
			"the query (case-insensitive). With no query, lists contacts. Use it to look up someone's email address before " +
			"inviting them to an event.",
		ReadOnly: true,
	}, t.searchContacts)

	addTool(s, ToolSpec{
		Name:        "get_contact",
		Title:       "Get contact",
		Description: "Get one contact by id (from search_contacts).",
		ReadOnly:    true,
	}, t.getContact)

	addTool(s, ToolSpec{
		Name:        "create_contact",
		Title:       "Create contact",
		Description: "Add a contact to an address book (default: the default address book). Nobody is notified.",
	}, t.createContact)

	addTool(s, ToolSpec{
		Name:  "update_contact",
		Title: "Update contact",
		Description: "Change a contact: only the fields given are changed. emails and phones, when given, replace the " +
			"contact's whole list; an empty string clears organization, title or note. Other details the contact has " +
			"(addresses, birthday, photos, ...) are kept.",
		Destructive: true,
		Idempotent:  true,
	}, t.updateContact)

	addTool(s, ToolSpec{
		Name:        "delete_contact",
		Title:       "Delete contact",
		Description: "Delete a contact. Confirm with the user first; this cannot be undone.",
		Destructive: true,
		Idempotent:  true,
	}, t.deleteContact)
}

type contactTools struct{ jmap JMAP }

// ---------------------------------------------------------------- outputs

// AddressBook is one address book of the account.
type AddressBook struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	IsDefault   bool   `json:"is_default"`
}

// Contact is a contact as the tools return it.
type Contact struct {
	ID            string         `json:"id"`
	AddressBookID string         `json:"address_book_id,omitempty"`
	Name          string         `json:"name"`
	GivenName     string         `json:"given_name,omitempty"`
	Surname       string         `json:"surname,omitempty"`
	Emails        []ContactEmail `json:"emails,omitempty"`
	Phones        []ContactPhone `json:"phones,omitempty"`
	Organization  string         `json:"organization,omitempty"`
	Title         string         `json:"title,omitempty" jsonschema:"job title"`
	Note          string         `json:"note,omitempty"`
	Updated       string         `json:"updated,omitempty"`
}

// ContactEmail is one email address of a contact.
type ContactEmail struct {
	Address string `json:"address"`
	Type    string `json:"type,omitempty" jsonschema:"work, home or other"`
}

// ContactPhone is one phone number of a contact.
type ContactPhone struct {
	Number string `json:"number"`
	Type   string `json:"type,omitempty" jsonschema:"mobile, work, home, fax or other"`
}

// ---------------------------------------------------------------- JSContact shapes

type jsName struct {
	Full       string `json:"full"`
	Components []struct {
		Kind  string `json:"kind"`
		Value string `json:"value"`
	} `json:"components"`
}

type jsEmail struct {
	Address  string          `json:"address"`
	Contexts map[string]bool `json:"contexts"`
	Pref     int             `json:"pref"`
}

type jsPhone struct {
	Number   string          `json:"number"`
	Features map[string]bool `json:"features"`
	Contexts map[string]bool `json:"contexts"`
	Pref     int             `json:"pref"`
}

type jsCard struct {
	ID             string             `json:"id"`
	AddressBookIDs map[string]bool    `json:"addressBookIds"`
	Name           *jsName            `json:"name"`
	Emails         map[string]jsEmail `json:"emails"`
	Phones         map[string]jsPhone `json:"phones"`
	Organizations  map[string]jsNamed `json:"organizations"`
	Titles         map[string]jsNamed `json:"titles"`
	Notes          map[string]jsNote  `json:"notes"`
	Updated        string             `json:"updated"`
}

// jsNamed is an Organization or a Title.
type jsNamed struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

type jsNote struct {
	Note string `json:"note"`
}

// contactProperties are the ContactCard properties the tools read.
var contactProperties = []string{"id", "addressBookIds", "name", "emails", "phones", "organizations", "titles", "notes", "updated"}

// sortedKeys returns m's keys in a stable order: by pref (1 is most preferred, 0 = none) when
// pref gives one, then by key.
func sortedKeys[V any](m map[string]V, pref func(V) int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		pi, pj := pref(m[keys[i]]), pref(m[keys[j]])
		if pi == 0 {
			pi = 101
		}
		if pj == 0 {
			pj = 101
		}
		if pi != pj {
			return pi < pj
		}
		return keys[i] < keys[j]
	})
	return keys
}

// noPref orders entries that have no pref by key alone.
func noPref[V any](V) int { return 0 }

func contextType(c map[string]bool) string {
	switch {
	case c["work"]:
		return "work"
	case c["private"]:
		return "home"
	case len(c) > 0:
		return "other"
	}
	return ""
}

func (c *jsCard) toContact() Contact {
	out := Contact{ID: c.ID, Updated: c.Updated}
	for id, ok := range c.AddressBookIDs {
		if ok {
			out.AddressBookID = id
			break
		}
	}
	if c.Name != nil {
		var parts []string
		for _, comp := range c.Name.Components {
			switch comp.Kind {
			case "given":
				out.GivenName = joinNonEmpty(out.GivenName, comp.Value)
			case "surname":
				out.Surname = joinNonEmpty(out.Surname, comp.Value)
			}
			if comp.Kind != "separator" && strings.TrimSpace(comp.Value) != "" {
				parts = append(parts, comp.Value)
			}
		}
		out.Name = c.Name.Full
		if out.Name == "" {
			out.Name = strings.Join(parts, " ")
		}
	}
	for _, k := range sortedKeys(c.Emails, func(e jsEmail) int { return e.Pref }) {
		e := c.Emails[k]
		out.Emails = append(out.Emails, ContactEmail{Address: e.Address, Type: contextType(e.Contexts)})
	}
	for _, k := range sortedKeys(c.Phones, func(p jsPhone) int { return p.Pref }) {
		p := c.Phones[k]
		typ := contextType(p.Contexts)
		switch {
		case p.Features["mobile"]:
			typ = "mobile"
		case p.Features["fax"]:
			typ = "fax"
		}
		out.Phones = append(out.Phones, ContactPhone{Number: p.Number, Type: typ})
	}
	for _, k := range sortedKeys(c.Organizations, noPref[jsNamed]) {
		if n := c.Organizations[k].Name; n != "" {
			out.Organization = n
			break
		}
	}
	for _, k := range sortedKeys(c.Titles, noPref[jsNamed]) {
		if t := c.Titles[k]; t.Name != "" && t.Kind != "role" {
			out.Title = t.Name
			break
		}
	}
	for _, k := range sortedKeys(c.Notes, noPref[jsNote]) {
		if n := c.Notes[k].Note; n != "" {
			out.Note = n
			break
		}
	}
	if out.Name == "" && len(out.Emails) > 0 {
		out.Name = out.Emails[0].Address
	}
	return out
}

func joinNonEmpty(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + " " + b
}

type getContactsResult struct {
	List     []jsCard `json:"list"`
	NotFound []string `json:"notFound"`
}

// contactSetError turns a ContactCard/set failure into a message the model can act on.
func contactSetError(e setError, action string) error {
	if e.Type == "notFound" {
		return errors.New("no contact with this id; find ids with search_contacts")
	}
	if e.Description == "" {
		return fmt.Errorf("could not %s the contact (%s)", action, e.Type)
	}
	return fmt.Errorf("could not %s the contact: %s", action, e.Description)
}

func (t *contactTools) fetchContact(ctx context.Context, id Identity, contactID string) (Contact, error) {
	res, err := call[getContactsResult](ctx, t.jmap, id, "ContactCard/get", map[string]any{
		"ids": []string{contactID}, "properties": contactProperties,
	})
	if err != nil {
		return Contact{}, err
	}
	if len(res.List) == 0 {
		return Contact{}, errors.New("no contact with this id; find ids with search_contacts")
	}
	return res.List[0].toContact(), nil
}

// ---------------------------------------------------------------- list_address_books

type listAddressBooksOutput struct {
	AddressBooks []AddressBook `json:"address_books"`
}

type jmapAddressBook struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	IsDefault   bool   `json:"isDefault"`
}

func (t *contactTools) addressBooks(ctx context.Context, id Identity) ([]jmapAddressBook, error) {
	res, err := call[struct {
		List []jmapAddressBook `json:"list"`
	}](ctx, t.jmap, id, "AddressBook/get", map[string]any{"ids": nil})
	return res.List, err
}

func (t *contactTools) listAddressBooks(ctx context.Context, id Identity, _ struct{}) (listAddressBooksOutput, error) {
	books, err := t.addressBooks(ctx, id)
	if err != nil {
		return listAddressBooksOutput{}, err
	}
	out := listAddressBooksOutput{AddressBooks: make([]AddressBook, 0, len(books))}
	for _, b := range books {
		out.AddressBooks = append(out.AddressBooks, AddressBook{ID: b.ID, Name: b.Name, Description: b.Description, IsDefault: b.IsDefault})
	}
	return out, nil
}

// ---------------------------------------------------------------- search_contacts

type searchContactsInput struct {
	Query         string `json:"query,omitempty" jsonschema:"text to look for in names, emails, phones, organizations and notes; empty lists contacts"`
	AddressBookID string `json:"address_book_id,omitempty" jsonschema:"only this address book (id from list_address_books); default: all"`
	Limit         int    `json:"limit,omitempty" jsonschema:"most contacts to return, 1-100 (default 25)"`
}

type searchContactsOutput struct {
	Contacts  []Contact `json:"contacts"`
	Total     int       `json:"total" jsonschema:"matching contacts, including those past the limit"`
	Truncated bool      `json:"truncated" jsonschema:"true when more contacts match than were returned: refine the query"`
}

func (t *contactTools) searchContacts(ctx context.Context, id Identity, in searchContactsInput) (searchContactsOutput, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = defaultContactLimit
	}
	if limit > maxContactLimit {
		limit = maxContactLimit
	}
	filter := map[string]any{}
	if q := strings.TrimSpace(in.Query); q != "" {
		filter["text"] = q
	}
	if b := strings.TrimSpace(in.AddressBookID); b != "" {
		filter["inAddressBook"] = b
	}
	args := map[string]any{"limit": limit, "calculateTotal": true}
	if len(filter) > 0 {
		args["filter"] = filter
	}
	q, err := call[struct {
		IDs   []string `json:"ids"`
		Total int      `json:"total"`
	}](ctx, t.jmap, id, "ContactCard/query", args)
	if err != nil {
		return searchContactsOutput{}, err
	}
	out := searchContactsOutput{Contacts: []Contact{}, Total: q.Total, Truncated: q.Total > len(q.IDs)}
	if len(q.IDs) == 0 {
		return out, nil
	}
	res, err := call[getContactsResult](ctx, t.jmap, id, "ContactCard/get", map[string]any{
		"ids": q.IDs, "properties": contactProperties,
	})
	if err != nil {
		return searchContactsOutput{}, err
	}
	byID := make(map[string]*jsCard, len(res.List))
	for i := range res.List {
		byID[res.List[i].ID] = &res.List[i]
	}
	for _, cid := range q.IDs { // keep the query's order
		if c := byID[cid]; c != nil {
			out.Contacts = append(out.Contacts, c.toContact())
		}
	}
	return out, nil
}

// ---------------------------------------------------------------- get_contact

type contactIDInput struct {
	ID string `json:"id" jsonschema:"contact id from search_contacts"`
}

func (t *contactTools) getContact(ctx context.Context, id Identity, in contactIDInput) (Contact, error) {
	contactID := strings.TrimSpace(in.ID)
	if contactID == "" {
		return Contact{}, errors.New("id is required")
	}
	return t.fetchContact(ctx, id, contactID)
}

// ---------------------------------------------------------------- create_contact / update_contact

type createContactInput struct {
	Name          string         `json:"name,omitempty" jsonschema:"full name as displayed, e.g. Asha Rao; needed unless given_name, surname or an email is given"`
	GivenName     string         `json:"given_name,omitempty"`
	Surname       string         `json:"surname,omitempty"`
	Emails        []ContactEmail `json:"emails,omitempty"`
	Phones        []ContactPhone `json:"phones,omitempty"`
	Organization  string         `json:"organization,omitempty"`
	Title         string         `json:"title,omitempty" jsonschema:"job title"`
	Note          string         `json:"note,omitempty"`
	AddressBookID string         `json:"address_book_id,omitempty" jsonschema:"address book id from list_address_books; default: the default address book"`
}

type updateContactInput struct {
	ID           string         `json:"id" jsonschema:"contact id from search_contacts"`
	Name         *string        `json:"name,omitempty" jsonschema:"new full name"`
	GivenName    *string        `json:"given_name,omitempty"`
	Surname      *string        `json:"surname,omitempty"`
	Emails       []ContactEmail `json:"emails,omitempty" jsonschema:"replaces every email address of the contact"`
	Phones       []ContactPhone `json:"phones,omitempty" jsonschema:"replaces every phone number of the contact"`
	Organization *string        `json:"organization,omitempty" jsonschema:"empty string clears it"`
	Title        *string        `json:"title,omitempty" jsonschema:"job title; empty string clears it"`
	Note         *string        `json:"note,omitempty" jsonschema:"empty string clears it"`
}

// jsNameValue builds a JSContact Name, nil when every part is empty.
func jsNameValue(full, given, surname string) map[string]any {
	full, given, surname = strings.TrimSpace(full), strings.TrimSpace(given), strings.TrimSpace(surname)
	if full == "" && given == "" && surname == "" {
		return nil
	}
	n := map[string]any{"@type": "Name"}
	var comps []any
	if given != "" {
		comps = append(comps, map[string]any{"kind": "given", "value": given})
	}
	if surname != "" {
		comps = append(comps, map[string]any{"kind": "surname", "value": surname})
	}
	if len(comps) > 0 {
		n["components"] = comps
	}
	if full == "" {
		full = joinNonEmpty(given, surname)
	}
	n["full"] = full
	return n
}

func jsEmails(in []ContactEmail) (map[string]any, error) {
	if len(in) > maxContactValues {
		return nil, fmt.Errorf("give at most %d email addresses", maxContactValues)
	}
	out := map[string]any{}
	for i, e := range in {
		addr := strings.TrimSpace(strings.TrimPrefix(e.Address, "mailto:"))
		if addr == "" || !strings.Contains(addr, "@") || strings.ContainsAny(addr, " \t\r\n") {
			return nil, fmt.Errorf("emails[%d]: %q is not an email address", i, e.Address)
		}
		v := map[string]any{"@type": "EmailAddress", "address": addr}
		switch strings.ToLower(strings.TrimSpace(e.Type)) {
		case "work":
			v["contexts"] = map[string]bool{"work": true}
		case "home", "private", "personal":
			v["contexts"] = map[string]bool{"private": true}
		case "", "other":
		default:
			return nil, fmt.Errorf("emails[%d]: type must be work, home or other", i)
		}
		if i == 0 && len(in) > 1 {
			v["pref"] = 1
		}
		out[fmt.Sprintf("e%d", i+1)] = v
	}
	return out, nil
}

func jsPhones(in []ContactPhone) (map[string]any, error) {
	if len(in) > maxContactValues {
		return nil, fmt.Errorf("give at most %d phone numbers", maxContactValues)
	}
	out := map[string]any{}
	for i, p := range in {
		num := strings.TrimSpace(p.Number)
		if num == "" || strings.ContainsAny(num, "\r\n") {
			return nil, fmt.Errorf("phones[%d]: a number is required", i)
		}
		v := map[string]any{"@type": "Phone", "number": num}
		switch strings.ToLower(strings.TrimSpace(p.Type)) {
		case "mobile", "cell":
			v["features"] = map[string]bool{"mobile": true}
		case "work":
			v["contexts"] = map[string]bool{"work": true}
		case "home", "private", "personal":
			v["contexts"] = map[string]bool{"private": true}
		case "fax":
			v["features"] = map[string]bool{"fax": true}
		case "", "other":
		default:
			return nil, fmt.Errorf("phones[%d]: type must be mobile, work, home, fax or other", i)
		}
		if i == 0 && len(in) > 1 {
			v["pref"] = 1
		}
		out[fmt.Sprintf("p%d", i+1)] = v
	}
	return out, nil
}

// single is a one-entry JSContact map (organizations, titles, notes) or nil (JSON null: remove)
// when value is empty.
func single(key, typ, field, value string, extra map[string]any) any {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	v := map[string]any{"@type": typ, field: value}
	for k, x := range extra {
		v[k] = x
	}
	return map[string]any{key: v}
}

func (t *contactTools) defaultBook(ctx context.Context, id Identity) (string, error) {
	books, err := t.addressBooks(ctx, id)
	if err != nil {
		return "", err
	}
	for _, b := range books {
		if b.IsDefault {
			return b.ID, nil
		}
	}
	if len(books) > 0 {
		return books[0].ID, nil
	}
	return "", errors.New("the account has no address book")
}

type contactSetResult struct {
	Created map[string]struct {
		ID string `json:"id"`
	} `json:"created"`
	Destroyed    []string            `json:"destroyed"`
	NotCreated   map[string]setError `json:"notCreated"`
	NotUpdated   map[string]setError `json:"notUpdated"`
	NotDestroyed map[string]setError `json:"notDestroyed"`
}

func (t *contactTools) createContact(ctx context.Context, id Identity, in createContactInput) (Contact, error) {
	card := map[string]any{"@type": "Card", "version": "1.0", "kind": "individual"}
	if n := jsNameValue(in.Name, in.GivenName, in.Surname); n != nil {
		card["name"] = n
	} else if len(in.Emails) == 0 {
		return Contact{}, errors.New("give a name, given_name, surname or an email address")
	}
	if len(in.Emails) > 0 {
		m, err := jsEmails(in.Emails)
		if err != nil {
			return Contact{}, err
		}
		card["emails"] = m
	}
	if len(in.Phones) > 0 {
		m, err := jsPhones(in.Phones)
		if err != nil {
			return Contact{}, err
		}
		card["phones"] = m
	}
	if v := single("o1", "Organization", "name", in.Organization, nil); v != nil {
		card["organizations"] = v
	}
	if v := single("t1", "Title", "name", in.Title, map[string]any{"kind": "title"}); v != nil {
		card["titles"] = v
	}
	if v := single("n1", "Note", "note", in.Note, nil); v != nil {
		card["notes"] = v
	}
	book := strings.TrimSpace(in.AddressBookID)
	if book == "" {
		var err error
		if book, err = t.defaultBook(ctx, id); err != nil {
			return Contact{}, err
		}
	}
	card["addressBookIds"] = map[string]bool{book: true}

	res, err := call[contactSetResult](ctx, t.jmap, id, "ContactCard/set", map[string]any{
		"create": map[string]any{"c": card},
	})
	if err != nil {
		return Contact{}, err
	}
	if e, failed := res.NotCreated["c"]; failed {
		return Contact{}, contactSetError(e, "create")
	}
	created, ok := res.Created["c"]
	if !ok || created.ID == "" {
		return Contact{}, errors.New("the contact was not created")
	}
	return t.fetchContact(ctx, id, created.ID)
}

func (t *contactTools) updateContact(ctx context.Context, id Identity, in updateContactInput) (Contact, error) {
	contactID := strings.TrimSpace(in.ID)
	if contactID == "" {
		return Contact{}, errors.New("id is required")
	}
	patch := map[string]any{}
	if in.Name != nil || in.GivenName != nil || in.Surname != nil {
		cur, err := t.fetchContact(ctx, id, contactID)
		if err != nil {
			return Contact{}, err
		}
		full, given, surname := cur.Name, cur.GivenName, cur.Surname
		if in.GivenName != nil {
			given = *in.GivenName
		}
		if in.Surname != nil {
			surname = *in.Surname
		}
		if in.Name != nil {
			full = *in.Name
		} else if in.GivenName != nil || in.Surname != nil {
			full = "" // derived from the new parts
		}
		n := jsNameValue(full, given, surname)
		if n == nil {
			return Contact{}, errors.New("a contact needs a name: give name, given_name or surname")
		}
		patch["name"] = n
	}
	if in.Emails != nil {
		m, err := jsEmails(in.Emails)
		if err != nil {
			return Contact{}, err
		}
		patch["emails"] = nilIfEmpty(m)
	}
	if in.Phones != nil {
		m, err := jsPhones(in.Phones)
		if err != nil {
			return Contact{}, err
		}
		patch["phones"] = nilIfEmpty(m)
	}
	if in.Organization != nil {
		patch["organizations"] = single("o1", "Organization", "name", *in.Organization, nil)
	}
	if in.Title != nil {
		patch["titles"] = single("t1", "Title", "name", *in.Title, map[string]any{"kind": "title"})
	}
	if in.Note != nil {
		patch["notes"] = single("n1", "Note", "note", *in.Note, nil)
	}
	if len(patch) == 0 {
		return Contact{}, errors.New("nothing to change: give at least one field besides id")
	}
	res, err := call[contactSetResult](ctx, t.jmap, id, "ContactCard/set", map[string]any{
		"update": map[string]any{contactID: patch},
	})
	if err != nil {
		return Contact{}, err
	}
	if e, failed := res.NotUpdated[contactID]; failed {
		return Contact{}, contactSetError(e, "update")
	}
	return t.fetchContact(ctx, id, contactID)
}

// nilIfEmpty returns nil (JSON null: remove the property) for an empty map.
func nilIfEmpty(m map[string]any) any {
	if len(m) == 0 {
		return nil
	}
	return m
}

// ---------------------------------------------------------------- delete_contact

type deleteContactOutput struct {
	ID      string `json:"id"`
	Deleted bool   `json:"deleted"`
}

func (t *contactTools) deleteContact(ctx context.Context, id Identity, in contactIDInput) (deleteContactOutput, error) {
	contactID := strings.TrimSpace(in.ID)
	if contactID == "" {
		return deleteContactOutput{}, errors.New("id is required")
	}
	res, err := call[contactSetResult](ctx, t.jmap, id, "ContactCard/set", map[string]any{
		"destroy": []string{contactID},
	})
	if err != nil {
		return deleteContactOutput{}, err
	}
	if e, failed := res.NotDestroyed[contactID]; failed {
		return deleteContactOutput{}, contactSetError(e, "delete")
	}
	for _, d := range res.Destroyed {
		if d == contactID {
			return deleteContactOutput{ID: contactID, Deleted: true}, nil
		}
	}
	return deleteContactOutput{}, errors.New("the contact was not deleted")
}
