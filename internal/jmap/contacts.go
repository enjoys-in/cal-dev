package jmap

// JMAP for Contacts (RFC 9610): AddressBook and ContactCard. Cards are stored as vCards (the
// CardDAV format); ContactCard objects are JSContact cards (RFC 9553) converted on the fly by
// package jscontact. A card's JMAP id is its contact id; it is in exactly one address book.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/enjoys-in/cal-dev/internal/jscontact"
	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/enjoys-in/cal-dev/internal/store"
	"github.com/enjoys-in/cal-dev/internal/vcard"
	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
)

// contactsCapability is the JMAP Contacts capability (RFC 9610 §1.4).
const contactsCapability = "urn:ietf:params:jmap:contacts"

// contactsAccountCapability is the account's urn:ietf:params:jmap:contacts value: a card is in
// exactly one address book, and the user may create address books.
var contactsAccountCapability = map[string]interface{}{
	"maxAddressBooksPerCard": 1,
	"mayCreateAddressBook":   true,
}

// maxContactsScan bounds how many contacts a ContactCard/query that filters or sorts in Go
// may load.
const maxContactsScan = 50000

// ============================================================
// Creation ids (RFC 8620 §5.3)
// ============================================================

// createdIDsKey is the request-local map of creation id -> server id, so a later call in the
// same request can refer to an object created earlier as "#<creation id>".
const createdIDsKey = "jmap.createdIds"

func createdIDs(c *fiber.Ctx) map[string]string {
	if m, ok := c.Locals(createdIDsKey).(map[string]string); ok {
		return m
	}
	m := map[string]string{}
	c.Locals(createdIDsKey, m)
	return m
}

// resolveID turns "#<creation id>" into the id created earlier in this request. An unknown
// reference stays as it is (and is then not found).
func resolveID(c *fiber.Ctx, id string) string {
	if strings.HasPrefix(id, "#") {
		if real, ok := createdIDs(c)[id[1:]]; ok {
			return real
		}
	}
	return id
}

// ============================================================
// Shared helpers
// ============================================================

func accountIDOf(tenantID, userID int) string { return fmt.Sprintf("%d:%d", tenantID, userID) }

// checkAccount reports accountNotFound for an accountId other than the caller's own.
func checkAccount(accountID string, tenantID, userID int, callID string) interface{} {
	if accountID != "" && accountID != accountIDOf(tenantID, userID) {
		return jmapMethodError("accountNotFound", "unknown accountId", callID)
	}
	return nil
}

// ensureAddressBook makes sure the user has their default address book (every contacts
// method calls it first) and returns it.
func (h *Handler) ensureAddressBook(c *fiber.Ctx, tenantID, userID int) (*models.AddressBook, error) {
	return h.store.EnsureDefaultAddressBook(c.UserContext(), tenantID, userID)
}

// ownBook returns one of the caller's address books, nil when there is no such book.
func (h *Handler) ownBook(ctx context.Context, tenantID, userID int, id string) (*models.AddressBook, error) {
	b, err := h.store.GetAddressBook(ctx, tenantID, id)
	if err != nil || b == nil || b.UserID != userID {
		return nil, err
	}
	return b, nil
}

func setError(typ, desc string) map[string]interface{} {
	return map[string]interface{}{"type": typ, "description": desc}
}

func invalidProps(desc string, props ...string) map[string]interface{} {
	out := setError("invalidProperties", desc)
	if len(props) > 0 {
		out["properties"] = props
	}
	return out
}

// filterProperties keeps only the requested properties of obj (and always "id").
func filterProperties(obj map[string]interface{}, props []string) map[string]interface{} {
	if props == nil {
		return obj
	}
	out := map[string]interface{}{"id": obj["id"]}
	for _, p := range props {
		if v, ok := obj[p]; ok {
			out[p] = v
		}
	}
	return out
}

// applyPatch applies a JMAP PatchObject (RFC 8620 §5.3) to obj: each key is a JSON pointer
// (without the leading "/") whose value replaces the target, or removes it when null. Every
// parent on the path must already be an object, and no path may be a prefix of another.
func applyPatch(obj map[string]interface{}, patch map[string]interface{}) error {
	keys := make([]string, 0, len(patch))
	for k := range patch {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i := 1; i < len(keys); i++ {
		if strings.HasPrefix(keys[i], keys[i-1]+"/") {
			return fmt.Errorf("patch %q overlaps %q", keys[i], keys[i-1])
		}
	}
	for _, k := range keys {
		parts := strings.Split(strings.TrimPrefix(k, "/"), "/")
		for i, p := range parts {
			parts[i] = strings.ReplaceAll(strings.ReplaceAll(p, "~1", "/"), "~0", "~")
		}
		parent := obj
		for _, p := range parts[:len(parts)-1] {
			next, ok := parent[p].(map[string]interface{})
			if !ok {
				return fmt.Errorf("patch %q: %q is not an object", k, p)
			}
			parent = next
		}
		last := parts[len(parts)-1]
		if patch[k] == nil {
			delete(parent, last)
		} else {
			parent[last] = patch[k]
		}
	}
	return nil
}

// ============================================================
// AddressBook/get
// ============================================================

type contactsGetArgs struct {
	AccountID  string   `json:"accountId"`
	IDs        []string `json:"ids"`
	Properties []string `json:"properties"`
}

func addressBookToJMAP(b *models.AddressBook) map[string]interface{} {
	return map[string]interface{}{
		"id":           b.ID,
		"name":         b.Name,
		"description":  nullIfEmpty(b.Description),
		"sortOrder":    b.SortOrder,
		"isDefault":    b.IsDefault,
		"isSubscribed": true,
		"shareWith":    nil,
		"myRights": map[string]bool{
			"mayRead":   true,
			"mayWrite":  true,
			"mayShare":  false,
			"mayDelete": true,
		},
	}
}

func nullIfEmpty(s string) interface{} {
	if s == "" {
		return nil
	}
	return s
}

func (h *Handler) addressBookGet(c *fiber.Ctx, tenantID, userID int, call *JMAPMethodCall) interface{} {
	var args contactsGetArgs
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return jmapMethodError("invalidArguments", "Invalid arguments", call.CallID)
	}
	if e := checkAccount(args.AccountID, tenantID, userID, call.CallID); e != nil {
		return e
	}
	ctx := c.UserContext()
	if _, err := h.ensureAddressBook(c, tenantID, userID); err != nil {
		return jmapMethodError("serverFail", err.Error(), call.CallID)
	}
	state, _ := h.store.GetJMAPState(ctx, tenantID, userID, "AddressBook")
	books, err := h.store.GetAddressBooksByUser(ctx, tenantID, userID)
	if err != nil {
		return jmapMethodError("serverFail", err.Error(), call.CallID)
	}
	byID := make(map[string]*models.AddressBook, len(books))
	for _, b := range books {
		byID[b.ID] = b
	}
	list := []map[string]interface{}{}
	notFound := []string{}
	if args.IDs == nil {
		for _, b := range books {
			list = append(list, filterProperties(addressBookToJMAP(b), args.Properties))
		}
	} else {
		if len(args.IDs) > maxObjectsInGet {
			return jmapMethodError("requestTooLarge", fmt.Sprintf("at most %d ids per call", maxObjectsInGet), call.CallID)
		}
		for _, id := range args.IDs {
			if b := byID[resolveID(c, id)]; b != nil {
				list = append(list, filterProperties(addressBookToJMAP(b), args.Properties))
			} else {
				notFound = append(notFound, id)
			}
		}
	}
	return []interface{}{"AddressBook/get", map[string]interface{}{
		"accountId": accountIDOf(tenantID, userID),
		"state":     state,
		"list":      list,
		"notFound":  notFound,
	}, call.CallID}
}

// ============================================================
// AddressBook/changes
// ============================================================

type contactsChangesArgs struct {
	AccountID  string `json:"accountId"`
	SinceState string `json:"sinceState"`
	MaxChanges int    `json:"maxChanges"`
}

// addressBookChanges: the AddressBook state is a single token with no history behind it, so
// any state other than the current one cannot be resolved into changes; the client then
// refetches the (few) address books with AddressBook/get.
func (h *Handler) addressBookChanges(c *fiber.Ctx, tenantID, userID int, call *JMAPMethodCall) interface{} {
	var args contactsChangesArgs
	if err := json.Unmarshal(call.Args, &args); err != nil || args.MaxChanges < 0 {
		return jmapMethodError("invalidArguments", "Invalid arguments", call.CallID)
	}
	if e := checkAccount(args.AccountID, tenantID, userID, call.CallID); e != nil {
		return e
	}
	if _, err := h.ensureAddressBook(c, tenantID, userID); err != nil {
		return jmapMethodError("serverFail", err.Error(), call.CallID)
	}
	state, _ := h.store.GetJMAPState(c.UserContext(), tenantID, userID, "AddressBook")
	if args.SinceState == "" || args.SinceState != state {
		return jmapMethodError("cannotCalculateChanges", "address book changes are not tracked; refetch with AddressBook/get", call.CallID)
	}
	return []interface{}{"AddressBook/changes", map[string]interface{}{
		"accountId":      accountIDOf(tenantID, userID),
		"oldState":       args.SinceState,
		"newState":       state,
		"hasMoreChanges": false,
		"created":        []string{},
		"updated":        []string{},
		"destroyed":      []string{},
	}, call.CallID}
}

// ============================================================
// AddressBook/set
// ============================================================

type addressBookSetArgs struct {
	AccountID               string                            `json:"accountId"`
	IfInState               string                            `json:"ifInState,omitempty"`
	Create                  map[string]map[string]interface{} `json:"create,omitempty"`
	Update                  map[string]map[string]interface{} `json:"update,omitempty"`
	Destroy                 []string                          `json:"destroy,omitempty"`
	OnDestroyRemoveContents bool                              `json:"onDestroyRemoveContents"`
	OnSuccessSetIsDefault   *string                           `json:"onSuccessSetIsDefault"`
}

// applyAddressBookProps sets the client-settable AddressBook properties from props. It
// returns wantDefault when isDefault: true was given.
func applyAddressBookProps(b *models.AddressBook, props map[string]interface{}, creating bool) (wantDefault bool, setErr map[string]interface{}) {
	for k, v := range props {
		switch k {
		case "name":
			s, ok := v.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return false, invalidProps("name must be a non-empty string", k)
			}
			b.Name = strings.TrimSpace(s)
		case "description":
			if v == nil {
				b.Description = ""
				continue
			}
			s, ok := v.(string)
			if !ok {
				return false, invalidProps("description must be a string or null", k)
			}
			b.Description = s
		case "sortOrder":
			f, ok := v.(float64)
			if !ok || f < 0 || f != float64(int(f)) {
				return false, invalidProps("sortOrder must be an unsigned integer", k)
			}
			b.SortOrder = int(f)
		case "isDefault":
			d, ok := v.(bool)
			if !ok {
				return false, invalidProps("isDefault must be a boolean", k)
			}
			if !d && b.IsDefault {
				return false, invalidProps("make another address book the default instead", k)
			}
			wantDefault = d
		case "isSubscribed":
			if _, ok := v.(bool); !ok {
				return false, invalidProps("isSubscribed must be a boolean", k)
			}
			// Always subscribed: there is nothing else to subscribe to.
		case "shareWith":
			if v != nil {
				return false, setError("forbidden", "address books cannot be shared")
			}
		case "id", "myRights":
			if creating {
				return false, invalidProps(k+" is set by the server", k)
			}
		default:
			return false, invalidProps("unknown property "+k, k)
		}
	}
	if creating && b.Name == "" {
		return false, invalidProps("name is required", "name")
	}
	return wantDefault, nil
}

func (h *Handler) addressBookSet(c *fiber.Ctx, tenantID, userID int, call *JMAPMethodCall) interface{} {
	var args addressBookSetArgs
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return jmapMethodError("invalidArguments", "Invalid arguments", call.CallID)
	}
	if e := checkAccount(args.AccountID, tenantID, userID, call.CallID); e != nil {
		return e
	}
	if len(args.Create)+len(args.Update)+len(args.Destroy) > maxObjectsInSet {
		return jmapMethodError("requestTooLarge", fmt.Sprintf("at most %d objects per call", maxObjectsInSet), call.CallID)
	}
	ctx := c.UserContext()
	unlock, err := h.lockAccount(ctx, tenantID, userID)
	if err != nil {
		log.Printf("jmap: %s lock for account %d: %v", call.MethodName, tenantID, err)
		return jmapMethodError("serverUnavailable", "account is busy, retry later", call.CallID)
	}
	defer unlock()
	if _, err := h.ensureAddressBook(c, tenantID, userID); err != nil {
		return jmapMethodError("serverFail", err.Error(), call.CallID)
	}
	oldState, _ := h.store.GetJMAPState(ctx, tenantID, userID, "AddressBook")
	if args.IfInState != "" && args.IfInState != oldState {
		return jmapMethodError("stateMismatch", "State mismatch", call.CallID)
	}
	oldDefault := h.defaultBookID(ctx, tenantID, userID)

	created := map[string]map[string]interface{}{}
	updated := map[string]map[string]interface{}{}
	destroyed := []string{}
	notCreated := map[string]interface{}{}
	notUpdated := map[string]interface{}{}
	notDestroyed := map[string]interface{}{}

	makeDefault := func(b *models.AddressBook) error {
		b.IsDefault = true
		return h.store.UpdateAddressBook(ctx, b)
	}

	for _, tempID := range sortedMapKeys(args.Create) {
		b := &models.AddressBook{TenantID: tenantID, UserID: userID}
		wantDefault, setErr := applyAddressBookProps(b, args.Create[tempID], true)
		if setErr != nil {
			notCreated[tempID] = setErr
			continue
		}
		if err := h.store.CreateAddressBook(ctx, b); err != nil {
			notCreated[tempID] = setError("serverFail", err.Error())
			continue
		}
		if wantDefault {
			if err := makeDefault(b); err != nil {
				log.Printf("jmap: make address book %s default: %v", b.ID, err)
			}
		}
		createdIDs(c)[tempID] = b.ID
		created[tempID] = map[string]interface{}{
			"id":           b.ID,
			"isDefault":    b.IsDefault,
			"isSubscribed": true,
			"shareWith":    nil,
			"myRights":     addressBookToJMAP(b)["myRights"],
		}
	}

	for _, id := range sortedMapKeys(args.Update) {
		b, err := h.ownBook(ctx, tenantID, userID, resolveID(c, id))
		if err != nil {
			notUpdated[id] = setError("serverFail", err.Error())
			continue
		}
		if b == nil {
			notUpdated[id] = setError("notFound", "Address book not found")
			continue
		}
		wantDefault, setErr := applyAddressBookProps(b, args.Update[id], false)
		if setErr != nil {
			notUpdated[id] = setErr
			continue
		}
		if wantDefault {
			b.IsDefault = true
		}
		if err := h.store.UpdateAddressBook(ctx, b); err != nil {
			notUpdated[id] = setError("serverFail", err.Error())
			continue
		}
		updated[id] = nil
	}

	for _, id := range args.Destroy {
		real := resolveID(c, id)
		b, err := h.ownBook(ctx, tenantID, userID, real)
		if err != nil {
			notDestroyed[id] = setError("serverFail", err.Error())
			continue
		}
		if b == nil {
			notDestroyed[id] = setError("notFound", "Address book not found")
			continue
		}
		_, total, err := h.store.QueryContacts(ctx, store.ContactQuery{TenantID: tenantID, UserID: userID, AddressBookID: b.ID, Limit: 1})
		if err != nil {
			notDestroyed[id] = setError("serverFail", err.Error())
			continue
		}
		if total > 0 && !args.OnDestroyRemoveContents {
			notDestroyed[id] = setError("addressBookHasContents", "the address book has contacts; pass onDestroyRemoveContents to delete them too")
			continue
		}
		if _, err := h.store.DeleteAddressBook(ctx, tenantID, b.ID); err != nil {
			notDestroyed[id] = setError("serverFail", err.Error())
			continue
		}
		destroyed = append(destroyed, id)
	}

	if args.OnSuccessSetIsDefault != nil {
		if b, _ := h.ownBook(ctx, tenantID, userID, resolveID(c, *args.OnSuccessSetIsDefault)); b != nil && !b.IsDefault {
			if err := makeDefault(b); err != nil {
				log.Printf("jmap: make address book %s default: %v", b.ID, err)
			}
		}
	}

	// Keep exactly one default: when the default was destroyed, the first remaining book takes over.
	books, _ := h.store.GetAddressBooksByUser(ctx, tenantID, userID)
	if len(books) > 0 && !books[0].IsDefault {
		if err := makeDefault(books[0]); err != nil {
			log.Printf("jmap: make address book %s default: %v", books[0].ID, err)
		}
	}
	// Report isDefault changes the client did not ask for directly (RFC 9610 §2.3).
	if newDefault := h.defaultBookID(ctx, tenantID, userID); newDefault != oldDefault {
		markDefault := func(id string, value bool) {
			for _, info := range created {
				if info["id"] == id {
					info["isDefault"] = value
					return
				}
			}
			if updated[id] == nil {
				updated[id] = map[string]interface{}{}
			}
			updated[id]["isDefault"] = value
		}
		if newDefault != "" {
			markDefault(newDefault, true)
		}
		if oldDefault != "" {
			if b, _ := h.ownBook(ctx, tenantID, userID, oldDefault); b != nil {
				markDefault(oldDefault, false)
			}
		}
	}

	newState, _ := h.store.GetJMAPState(ctx, tenantID, userID, "AddressBook")
	return []interface{}{"AddressBook/set", map[string]interface{}{
		"accountId":    accountIDOf(tenantID, userID),
		"oldState":     oldState,
		"newState":     newState,
		"created":      created,
		"updated":      updatedMap(updated),
		"destroyed":    destroyed,
		"notCreated":   notCreated,
		"notUpdated":   notUpdated,
		"notDestroyed": notDestroyed,
	}, call.CallID}
}

// defaultBookID is the id of the user's default address book, "" when none is flagged.
func (h *Handler) defaultBookID(ctx context.Context, tenantID, userID int) string {
	books, err := h.store.GetAddressBooksByUser(ctx, tenantID, userID)
	if err != nil || len(books) == 0 || !books[0].IsDefault {
		return ""
	}
	return books[0].ID
}

// updatedMap renders /set "updated": an entry is null unless the server changed something.
func updatedMap(m map[string]map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(m))
	for k, v := range m {
		if len(v) == 0 {
			out[k] = nil
		} else {
			out[k] = v
		}
	}
	return out
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ============================================================
// ContactCard/get
// ============================================================

// contactToJMAP renders a stored contact as a ContactCard. A card that no longer parses is
// shown with the fields stored beside it.
func contactToJMAP(ct *models.Contact) map[string]interface{} {
	var obj map[string]interface{}
	if card, _, err := vcard.Parse([]byte(ct.RawVCard)); err == nil {
		obj = jscontact.FromVCard(card)
	} else {
		obj = map[string]interface{}{"@type": "Card", "version": "1.0", "uid": ct.UID}
		if ct.FullName != "" {
			obj["name"] = map[string]interface{}{"full": ct.FullName}
		}
	}
	obj["id"] = ct.ID
	obj["addressBookIds"] = map[string]bool{ct.AddressBookID: true}
	return obj
}

// userContacts loads the user's contacts matching q (all pages), at most limit of them;
// truncated reports that there were more.
func (h *Handler) userContacts(ctx context.Context, q store.ContactQuery, limit int) (list []*models.Contact, truncated bool, err error) {
	seen := map[string]bool{}
	q.Limit = 1000
	for q.Offset = 0; ; q.Offset += q.Limit {
		page, total, err := h.store.QueryContacts(ctx, q)
		if err != nil {
			return nil, false, err
		}
		for _, ct := range page {
			if !seen[ct.ID] {
				seen[ct.ID] = true
				list = append(list, ct)
			}
		}
		if len(list) > limit {
			return list[:limit], true, nil
		}
		if len(page) < q.Limit || q.Offset+q.Limit >= total {
			return list, false, nil
		}
	}
}

func (h *Handler) contactCardGet(c *fiber.Ctx, tenantID, userID int, call *JMAPMethodCall) interface{} {
	var args contactsGetArgs
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return jmapMethodError("invalidArguments", "Invalid arguments", call.CallID)
	}
	if e := checkAccount(args.AccountID, tenantID, userID, call.CallID); e != nil {
		return e
	}
	ctx := c.UserContext()
	if _, err := h.ensureAddressBook(c, tenantID, userID); err != nil {
		return jmapMethodError("serverFail", err.Error(), call.CallID)
	}
	// State first: a change landing while the data is read then shows up in the next /changes.
	state, _ := h.store.GetJMAPState(ctx, tenantID, userID, "ContactCard")

	list := []map[string]interface{}{}
	notFound := []string{}
	if args.IDs == nil {
		contacts, truncated, err := h.userContacts(ctx, store.ContactQuery{TenantID: tenantID, UserID: userID}, maxObjectsInGet)
		if err != nil {
			return jmapMethodError("serverFail", err.Error(), call.CallID)
		}
		if truncated {
			return jmapMethodError("requestTooLarge", fmt.Sprintf("more than %d contacts; use ContactCard/query and pass ids", maxObjectsInGet), call.CallID)
		}
		for _, ct := range contacts {
			list = append(list, filterProperties(contactToJMAP(ct), args.Properties))
		}
	} else {
		if len(args.IDs) > maxObjectsInGet {
			return jmapMethodError("requestTooLarge", fmt.Sprintf("at most %d ids per call", maxObjectsInGet), call.CallID)
		}
		ids := make([]string, len(args.IDs))
		for i, id := range args.IDs {
			ids[i] = resolveID(c, id)
		}
		rows, err := h.store.GetContactsByIDs(ctx, tenantID, ids)
		if err != nil {
			return jmapMethodError("serverFail", err.Error(), call.CallID)
		}
		byID := make(map[string]*models.Contact, len(rows))
		for _, ct := range rows {
			if ct.UserID == userID {
				byID[ct.ID] = ct
			}
		}
		for i, id := range ids {
			ct := byID[id]
			if ct == nil {
				if u, err := uuid.Parse(id); err == nil {
					ct = byID[u.String()]
				}
			}
			if ct == nil {
				notFound = append(notFound, args.IDs[i])
				continue
			}
			list = append(list, filterProperties(contactToJMAP(ct), args.Properties))
		}
	}
	return []interface{}{"ContactCard/get", map[string]interface{}{
		"accountId": accountIDOf(tenantID, userID),
		"state":     state,
		"list":      list,
		"notFound":  notFound,
	}, call.CallID}
}

// ============================================================
// ContactCard/changes
// ============================================================

func (h *Handler) contactCardChanges(c *fiber.Ctx, tenantID, userID int, call *JMAPMethodCall) interface{} {
	var args contactsChangesArgs
	if err := json.Unmarshal(call.Args, &args); err != nil || args.MaxChanges < 0 {
		return jmapMethodError("invalidArguments", "Invalid arguments", call.CallID)
	}
	if e := checkAccount(args.AccountID, tenantID, userID, call.CallID); e != nil {
		return e
	}
	ctx := c.UserContext()
	if _, err := h.ensureAddressBook(c, tenantID, userID); err != nil {
		return jmapMethodError("serverFail", err.Error(), call.CallID)
	}
	current, _ := h.store.GetJMAPState(ctx, tenantID, userID, "ContactCard")
	since, perr := strconv.ParseInt(args.SinceState, 10, 64)
	cur, _ := strconv.ParseInt(current, 10, 64)
	// Unparsable, or a state this server never handed out (ahead of the current one).
	if perr != nil || since < 0 || since > cur {
		return jmapMethodError("cannotCalculateChanges", "Unknown or future sinceState; refetch everything", call.CallID)
	}
	ch, err := h.store.GetContactChangesSince(ctx, tenantID, args.SinceState, args.MaxChanges)
	if err != nil {
		return jmapMethodError("cannotCalculateChanges", err.Error(), call.CallID)
	}
	newState := ch.NewState
	if !ch.HasMore {
		newState = current
	}
	return []interface{}{"ContactCard/changes", map[string]interface{}{
		"accountId":      accountIDOf(tenantID, userID),
		"oldState":       args.SinceState,
		"newState":       newState,
		"hasMoreChanges": ch.HasMore,
		"created":        ch.Created,
		"updated":        ch.Updated,
		"destroyed":      ch.Destroyed,
	}, call.CallID}
}

// ============================================================
// ContactCard/query and queryChanges
// ============================================================

type contactQueryArgs struct {
	AccountID      string                   `json:"accountId"`
	Filter         map[string]interface{}   `json:"filter"`
	Sort           []map[string]interface{} `json:"sort"`
	Position       int                      `json:"position"`
	Anchor         *string                  `json:"anchor"`
	AnchorOffset   int                      `json:"anchorOffset"`
	Limit          *int                     `json:"limit"`
	CalculateTotal bool                     `json:"calculateTotal"`
}

// queryContact is a contact under evaluation; its JSContact form is built only when a filter
// or sort needs it.
type queryContact struct {
	row *models.Contact
	js  map[string]interface{}
}

func (q *queryContact) card() map[string]interface{} {
	if q.js == nil {
		q.js = contactToJMAP(q.row)
	}
	return q.js
}

// filterError is an unsupported or malformed filter.
type filterError struct{ msg string }

func (e *filterError) Error() string { return e.msg }

// contactFilterKeys are the FilterCondition properties of RFC 9610 §3.4.1 this server supports.
var contactFilterKeys = map[string]bool{
	"inAddressBook": true, "uid": true, "hasMember": true, "kind": true,
	"createdBefore": true, "createdAfter": true, "updatedBefore": true, "updatedAfter": true,
	"text": true, "name": true, "name/given": true, "name/surname": true, "name/surname2": true,
	"nickname": true, "organization": true, "email": true, "phone": true, "onlineService": true,
	"address": true, "note": true,
}

// validateFilter checks a FilterOperator / FilterCondition tree.
func validateFilter(f map[string]interface{}) error {
	if op, isOp := f["operator"]; isOp {
		switch op {
		case "AND", "OR", "NOT":
		default:
			return &filterError{"operator must be AND, OR or NOT"}
		}
		conds, ok := f["conditions"].([]interface{})
		if !ok {
			return &filterError{"conditions must be an array"}
		}
		for _, sub := range conds {
			m, ok := sub.(map[string]interface{})
			if !ok {
				return &filterError{"each condition must be an object"}
			}
			if err := validateFilter(m); err != nil {
				return err
			}
		}
		return nil
	}
	for k, v := range f {
		if !contactFilterKeys[k] {
			return &filterError{"unsupported filter property " + k}
		}
		s, ok := v.(string)
		if !ok {
			return &filterError{k + " must be a string"}
		}
		if strings.HasSuffix(k, "Before") || strings.HasSuffix(k, "After") {
			if _, err := time.Parse(time.RFC3339, s); err != nil {
				return &filterError{k + " must be a UTCDate"}
			}
		}
	}
	return nil
}

// matchFilter evaluates a validated filter against a contact.
func matchFilter(f map[string]interface{}, q *queryContact) bool {
	if op, isOp := f["operator"]; isOp {
		conds, _ := f["conditions"].([]interface{})
		for _, sub := range conds {
			m := matchFilter(sub.(map[string]interface{}), q)
			switch {
			case op == "AND" && !m:
				return false
			case op == "OR" && m:
				return true
			case op == "NOT" && m:
				return false
			}
		}
		return op != "OR"
	}
	for k, v := range f {
		if !matchCondition(k, v.(string), q) {
			return false
		}
	}
	return true
}

func containsFold(haystack []string, needle string) bool {
	needle = strings.ToLower(needle)
	for _, h := range haystack {
		if strings.Contains(strings.ToLower(h), needle) {
			return true
		}
	}
	return false
}

// strings at path of every entry of a JSContact map property (emails.*.address and so on).
func entryStrings(card map[string]interface{}, prop string, fields ...string) []string {
	var out []string
	m, _ := card[prop].(map[string]interface{})
	for _, e := range m {
		em, _ := e.(map[string]interface{})
		for _, f := range fields {
			switch v := em[f].(type) {
			case string:
				out = append(out, v)
			case []interface{}: // components / units
				for _, item := range v {
					im, _ := item.(map[string]interface{})
					if s, ok := im["value"].(string); ok {
						out = append(out, s)
					} else if s, ok := im["name"].(string); ok {
						out = append(out, s)
					}
				}
			}
		}
	}
	return out
}

// nameStrings returns name.full and the name components (of kind, or all when kind is "").
func nameStrings(card map[string]interface{}, kind string) []string {
	var out []string
	n, _ := card["name"].(map[string]interface{})
	if kind == "" {
		if full, ok := n["full"].(string); ok {
			out = append(out, full)
		}
	}
	comps, _ := n["components"].([]interface{})
	for _, c := range comps {
		cm, _ := c.(map[string]interface{})
		if k, _ := cm["kind"].(string); kind == "" || k == kind {
			if v, ok := cm["value"].(string); ok {
				out = append(out, v)
			}
		}
	}
	return out
}

func matchCondition(k, v string, q *queryContact) bool {
	row := q.row
	switch k {
	case "inAddressBook":
		return row.AddressBookID == v
	case "uid":
		return row.UID == v
	case "kind":
		kind, _ := q.card()["kind"].(string)
		if kind == "" {
			kind = "individual"
		}
		return kind == v
	case "hasMember":
		m, _ := q.card()["members"].(map[string]interface{})
		return m[v] == true
	case "createdBefore", "createdAfter", "updatedBefore", "updatedAfter":
		t, _ := time.Parse(time.RFC3339, v)
		at := row.CreatedAt
		if strings.HasPrefix(k, "updated") {
			at = row.UpdatedAt
		}
		if strings.HasSuffix(k, "Before") {
			return at.Before(t)
		}
		return !at.Before(t)
	case "text":
		// The same fields the store searches (store.ContactQuery.Text), so a text filter gives
		// the same answer whether the store or this code evaluates it.
		hay := append([]string{row.FullName, row.Organization}, row.Emails...)
		return containsFold(append(hay, row.Phones...), strings.TrimSpace(v))
	case "name":
		return containsFold(append(nameStrings(q.card(), ""), row.FullName), v)
	case "name/given", "name/surname", "name/surname2":
		return containsFold(nameStrings(q.card(), strings.TrimPrefix(k, "name/")), v)
	case "nickname":
		return containsFold(entryStrings(q.card(), "nicknames", "name"), v)
	case "organization":
		return containsFold(entryStrings(q.card(), "organizations", "name", "units"), v)
	case "email":
		return containsFold(row.Emails, v)
	case "phone":
		return containsFold(row.Phones, v)
	case "onlineService":
		return containsFold(entryStrings(q.card(), "onlineServices", "uri", "user", "service"), v)
	case "address":
		return containsFold(entryStrings(q.card(), "addresses", "full", "components"), v)
	case "note":
		return containsFold(entryStrings(q.card(), "notes", "note"), v)
	}
	return false
}

// contactSortKeys are the sort properties supported: RFC 9610 §3.4.2 plus "name" (the
// display name, the default order).
var contactSortKeys = map[string]bool{
	"name": true, "name/given": true, "name/surname": true, "name/surname2": true, "created": true, "updated": true,
}

func sortValue(q *queryContact, prop string) string {
	switch prop {
	case "name":
		return strings.ToLower(q.row.FullName)
	case "created":
		return q.row.CreatedAt.UTC().Format(time.RFC3339Nano)
	case "updated":
		return q.row.UpdatedAt.UTC().Format(time.RFC3339Nano)
	}
	return strings.ToLower(strings.Join(nameStrings(q.card(), strings.TrimPrefix(prop, "name/")), " "))
}

func (h *Handler) contactCardQuery(c *fiber.Ctx, tenantID, userID int, call *JMAPMethodCall) interface{} {
	var args contactQueryArgs
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return jmapMethodError("invalidArguments", "Invalid arguments", call.CallID)
	}
	if e := checkAccount(args.AccountID, tenantID, userID, call.CallID); e != nil {
		return e
	}
	limit := maxObjectsInGet
	if args.Limit != nil {
		if *args.Limit < 0 {
			return jmapMethodError("invalidArguments", "limit must not be negative", call.CallID)
		}
		limit = min(*args.Limit, maxObjectsInGet)
	}
	if args.Filter != nil {
		if err := validateFilter(args.Filter); err != nil {
			return jmapMethodError("unsupportedFilter", err.Error(), call.CallID)
		}
	}
	type sortBy struct {
		prop string
		asc  bool
	}
	var sorts []sortBy
	for _, s := range args.Sort {
		prop, _ := s["property"].(string)
		if !contactSortKeys[prop] {
			return jmapMethodError("unsupportedSort", "cannot sort by "+prop, call.CallID)
		}
		asc := true
		if v, ok := s["isAscending"].(bool); ok {
			asc = v
		}
		sorts = append(sorts, sortBy{prop, asc})
	}

	ctx := c.UserContext()
	if _, err := h.ensureAddressBook(c, tenantID, userID); err != nil {
		return jmapMethodError("serverFail", err.Error(), call.CallID)
	}
	state, _ := h.store.GetJMAPState(ctx, tenantID, userID, "ContactCard")
	result := func(pos int, ids []string, total int) interface{} {
		return []interface{}{"ContactCard/query", map[string]interface{}{
			"accountId":           accountIDOf(tenantID, userID),
			"queryState":          state,
			"canCalculateChanges": false,
			"position":            pos,
			"ids":                 ids,
			"total":               total,
		}, call.CallID}
	}

	// The store filters by address book and text and sorts by display name itself.
	q := store.ContactQuery{TenantID: tenantID, UserID: userID}
	goFilter := false
	if args.Filter != nil {
		if _, isOp := args.Filter["operator"]; isOp {
			goFilter = true
		} else {
			for k, v := range args.Filter {
				switch k {
				case "inAddressBook":
					q.AddressBookID = resolveID(c, v.(string))
				case "text":
					q.Text = v.(string)
				default:
					goFilter = true
				}
			}
		}
	}
	defaultSort := len(sorts) == 0 || (len(sorts) == 1 && sorts[0].prop == "name" && sorts[0].asc)

	if !goFilter && defaultSort && args.Anchor == nil {
		count := func() (int, error) {
			cq := q
			cq.Limit = 1
			_, total, err := h.store.QueryContacts(ctx, cq)
			return total, err
		}
		pos := args.Position
		if pos < 0 {
			total, err := count()
			if err != nil {
				return jmapMethodError("serverFail", err.Error(), call.CallID)
			}
			pos = max(0, total+pos)
		}
		ids := []string{}
		if limit == 0 {
			total, err := count()
			if err != nil {
				return jmapMethodError("serverFail", err.Error(), call.CallID)
			}
			return result(min(pos, total), ids, total)
		}
		q.Limit, q.Offset = limit, pos
		rows, total, err := h.store.QueryContacts(ctx, q)
		if err != nil {
			return jmapMethodError("serverFail", err.Error(), call.CallID)
		}
		for _, ct := range rows {
			ids = append(ids, ct.ID)
		}
		return result(min(pos, total), ids, total)
	}

	// Filter, sort and page in Go; the store narrows the candidates by address book and text.
	rows, truncated, err := h.userContacts(ctx, q, maxContactsScan)
	if err != nil {
		return jmapMethodError("serverFail", err.Error(), call.CallID)
	}
	if truncated {
		return jmapMethodError("requestTooLarge", fmt.Sprintf("more than %d contacts match; narrow the filter", maxContactsScan), call.CallID)
	}
	matched := make([]*queryContact, 0, len(rows))
	for _, ct := range rows {
		qc := &queryContact{row: ct}
		if args.Filter == nil || matchFilter(args.Filter, qc) {
			matched = append(matched, qc)
		}
	}
	sort.SliceStable(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		for _, s := range sorts {
			va, vb := sortValue(a, s.prop), sortValue(b, s.prop)
			if va != vb {
				return (va < vb) == s.asc
			}
		}
		if na, nb := strings.ToLower(a.row.FullName), strings.ToLower(b.row.FullName); na != nb {
			return na < nb
		}
		if a.row.UID != b.row.UID {
			return a.row.UID < b.row.UID
		}
		return a.row.ID < b.row.ID
	})

	total := len(matched)
	pos := args.Position
	if args.Anchor != nil {
		anchor := resolveID(c, *args.Anchor)
		idx := -1
		for i, m := range matched {
			if m.row.ID == anchor {
				idx = i
				break
			}
		}
		if idx < 0 {
			return jmapMethodError("anchorNotFound", "anchor is not in the results", call.CallID)
		}
		pos = max(0, idx+args.AnchorOffset)
	} else if pos < 0 {
		pos = max(0, total+pos)
	}
	pos = min(pos, total)
	end := min(total, pos+limit)
	ids := make([]string, 0, end-pos)
	for _, m := range matched[pos:end] {
		ids = append(ids, m.row.ID)
	}
	return result(pos, ids, total)
}

// contactCardQueryChanges: query results are not tracked over time.
func (h *Handler) contactCardQueryChanges(c *fiber.Ctx, tenantID, userID int, call *JMAPMethodCall) interface{} {
	return jmapMethodError("cannotCalculateChanges", "query changes are not tracked; rerun ContactCard/query", call.CallID)
}

// ============================================================
// ContactCard/set
// ============================================================

type contactCardSetArgs struct {
	AccountID string                            `json:"accountId"`
	IfInState string                            `json:"ifInState,omitempty"`
	Create    map[string]map[string]interface{} `json:"create,omitempty"`
	Update    map[string]map[string]interface{} `json:"update,omitempty"`
	Destroy   []string                          `json:"destroy,omitempty"`
}

// cardBook reads addressBookIds: exactly one address book of the caller, set to true.
func (h *Handler) cardBook(c *fiber.Ctx, tenantID, userID int, v interface{}) (string, map[string]interface{}) {
	m, ok := v.(map[string]interface{})
	if !ok {
		return "", invalidProps("addressBookIds must be an object", "addressBookIds")
	}
	var ids []string
	for k, val := range m {
		if val != true {
			return "", invalidProps("addressBookIds values must be true", "addressBookIds")
		}
		ids = append(ids, k)
	}
	if len(ids) != 1 {
		return "", invalidProps("a card must be in exactly one address book", "addressBookIds")
	}
	b, err := h.ownBook(c.UserContext(), tenantID, userID, resolveID(c, ids[0]))
	if err != nil {
		return "", setError("serverFail", err.Error())
	}
	if b == nil {
		return "", invalidProps("address book not found", "addressBookIds")
	}
	return b.ID, nil
}

// encodeCard writes a vCard and reads it back as CalDev stores it.
func encodeCard(card vcard.Card) (string, *vcard.Info, map[string]interface{}) {
	raw, err := vcard.Encode(card)
	if err != nil {
		return "", nil, setError("invalidProperties", err.Error())
	}
	_, info, err := vcard.Parse(raw)
	if errors.Is(err, vcard.ErrTooLarge) {
		return "", nil, setError("tooLarge", err.Error())
	}
	if err != nil {
		return "", nil, setError("invalidProperties", "the card cannot be stored: "+err.Error())
	}
	return string(raw), info, nil
}

func propSetError(err error) map[string]interface{} {
	var pe *jscontact.PropError
	if errors.As(err, &pe) {
		return invalidProps(pe.Msg, pe.Prop)
	}
	return setError("invalidProperties", err.Error())
}

func nowUTC() string { return time.Now().UTC().Truncate(time.Second).Format(time.RFC3339) }

func (h *Handler) contactCardSet(c *fiber.Ctx, tenantID, userID int, call *JMAPMethodCall) interface{} {
	var args contactCardSetArgs
	if err := json.Unmarshal(call.Args, &args); err != nil {
		return jmapMethodError("invalidArguments", "Invalid arguments", call.CallID)
	}
	if e := checkAccount(args.AccountID, tenantID, userID, call.CallID); e != nil {
		return e
	}
	if len(args.Create)+len(args.Update)+len(args.Destroy) > maxObjectsInSet {
		return jmapMethodError("requestTooLarge", fmt.Sprintf("at most %d objects per call", maxObjectsInSet), call.CallID)
	}
	ctx := c.UserContext()
	unlock, err := h.lockAccount(ctx, tenantID, userID)
	if err != nil {
		log.Printf("jmap: %s lock for account %d: %v", call.MethodName, tenantID, err)
		return jmapMethodError("serverUnavailable", "account is busy, retry later", call.CallID)
	}
	defer unlock()
	def, err := h.ensureAddressBook(c, tenantID, userID)
	if err != nil {
		return jmapMethodError("serverFail", err.Error(), call.CallID)
	}
	oldState, _ := h.store.GetJMAPState(ctx, tenantID, userID, "ContactCard")
	if args.IfInState != "" && args.IfInState != oldState {
		return jmapMethodError("stateMismatch", "State mismatch", call.CallID)
	}

	created := map[string]interface{}{}
	updated := map[string]map[string]interface{}{}
	destroyed := []string{}
	notCreated := map[string]interface{}{}
	notUpdated := map[string]interface{}{}
	notDestroyed := map[string]interface{}{}

	for _, tempID := range sortedMapKeys(args.Create) {
		js := jscontact.Clone(args.Create[tempID])
		if _, set := js["id"]; set {
			notCreated[tempID] = invalidProps("id is set by the server", "id")
			continue
		}
		bookID := def.ID
		if v, set := js["addressBookIds"]; set {
			id, setErr := h.cardBook(c, tenantID, userID, v)
			if setErr != nil {
				notCreated[tempID] = setErr
				continue
			}
			bookID = id
		}
		delete(js, "addressBookIds")
		if v, set := js["uid"]; !set || v == nil || v == "" {
			js["uid"] = "urn:uuid:" + uuid.NewString()
		}
		if _, set := js["updated"]; !set {
			js["updated"] = nowUTC()
		}
		card, err := jscontact.NewVCard(js)
		if err != nil {
			notCreated[tempID] = propSetError(err)
			continue
		}
		raw, info, setErr := encodeCard(card)
		if setErr != nil {
			notCreated[tempID] = setErr
			continue
		}
		id := uuid.NewString()
		ct := &models.Contact{ID: id, TenantID: tenantID, UserID: userID, AddressBookID: bookID, UID: info.UID,
			ResourceName: id, FullName: info.FullName, Organization: info.Organization, Emails: info.Emails,
			Phones: info.Phones, RawVCard: raw}
		if _, err := h.store.PutContact(ctx, ct); err != nil {
			if errors.Is(err, store.ErrContactUIDExists) {
				e := setError("alreadyExists", "a card with this uid is already in the address book")
				if other, _ := h.store.GetContactByUID(ctx, tenantID, bookID, info.UID); other != nil {
					e["existingId"] = other.ID
				}
				notCreated[tempID] = e
				continue
			}
			notCreated[tempID] = setError("serverFail", err.Error())
			continue
		}
		createdIDs(c)[tempID] = ct.ID
		created[tempID] = map[string]interface{}{
			"id":             ct.ID,
			"uid":            info.UID,
			"addressBookIds": map[string]bool{bookID: true},
			"updated":        js["updated"],
		}
	}

	for _, rawID := range sortedMapKeys(args.Update) {
		id := resolveID(c, rawID)
		ct, err := h.store.GetContactByID(ctx, tenantID, id)
		if err != nil {
			notUpdated[rawID] = setError("serverFail", err.Error())
			continue
		}
		if ct == nil || ct.UserID != userID {
			notUpdated[rawID] = setError("notFound", "Card not found")
			continue
		}
		base, _, err := vcard.Parse([]byte(ct.RawVCard))
		if err != nil {
			notUpdated[rawID] = setError("serverFail", "the stored card cannot be read: "+err.Error())
			continue
		}
		oldJS := jscontact.FromVCard(base)
		full := jscontact.Clone(oldJS)
		full["id"] = ct.ID
		full["addressBookIds"] = map[string]interface{}{ct.AddressBookID: true}
		if err := applyPatch(full, args.Update[rawID]); err != nil {
			notUpdated[rawID] = setError("invalidPatch", err.Error())
			continue
		}
		if full["id"] != ct.ID {
			notUpdated[rawID] = invalidProps("id cannot be changed", "id")
			continue
		}
		if full["uid"] != oldJS["uid"] {
			notUpdated[rawID] = invalidProps("uid cannot be changed", "uid")
			continue
		}
		bookID, setErr := h.cardBook(c, tenantID, userID, full["addressBookIds"])
		if setErr != nil {
			notUpdated[rawID] = setErr
			continue
		}
		delete(full, "id")
		delete(full, "addressBookIds")
		serverSet := map[string]interface{}{}
		if equalJSONValue(full["updated"], oldJS["updated"]) {
			full["updated"] = nowUTC()
			serverSet["updated"] = full["updated"]
		}
		card, err := jscontact.Apply(base, oldJS, full)
		if err != nil {
			notUpdated[rawID] = propSetError(err)
			continue
		}
		raw, info, setErr := encodeCard(card)
		if setErr != nil {
			notUpdated[rawID] = setErr
			continue
		}
		if bookID != ct.AddressBookID {
			if err := h.store.MoveContact(ctx, tenantID, ct.ID, bookID); err != nil {
				if errors.Is(err, store.ErrContactUIDExists) {
					notUpdated[rawID] = setError("alreadyExists", "the target address book already has a card with this uid")
				} else {
					notUpdated[rawID] = setError("serverFail", err.Error())
				}
				continue
			}
		}
		ct.AddressBookID = bookID
		ct.UID, ct.FullName, ct.Organization, ct.Emails, ct.Phones = info.UID, info.FullName, info.Organization, info.Emails, info.Phones
		ct.RawVCard = raw
		if _, err := h.store.PutContact(ctx, ct); err != nil {
			notUpdated[rawID] = setError("serverFail", err.Error())
			continue
		}
		updated[rawID] = serverSet
	}

	for _, rawID := range args.Destroy {
		id := resolveID(c, rawID)
		ct, err := h.store.GetContactByID(ctx, tenantID, id)
		if err != nil {
			notDestroyed[rawID] = setError("serverFail", err.Error())
			continue
		}
		if ct == nil || ct.UserID != userID {
			notDestroyed[rawID] = setError("notFound", "Card not found")
			continue
		}
		if _, err := h.store.DeleteContactByID(ctx, tenantID, ct.ID); err != nil {
			notDestroyed[rawID] = setError("serverFail", err.Error())
			continue
		}
		destroyed = append(destroyed, rawID)
	}

	newState, _ := h.store.GetJMAPState(ctx, tenantID, userID, "ContactCard")
	return []interface{}{"ContactCard/set", map[string]interface{}{
		"accountId":    accountIDOf(tenantID, userID),
		"oldState":     oldState,
		"newState":     newState,
		"created":      created,
		"updated":      updatedMap(updated),
		"destroyed":    destroyed,
		"notCreated":   notCreated,
		"notUpdated":   notUpdated,
		"notDestroyed": notDestroyed,
	}, call.CallID}
}

// equalJSONValue compares two decoded JSON values.
func equalJSONValue(a, b interface{}) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}
