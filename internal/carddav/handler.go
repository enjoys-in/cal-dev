// Package carddav serves address books over CardDAV (RFC 6352) under
// /dav/{tenant}/{user}/addressbooks/. It shares the /dav tree, authentication and the
// principal with CalDAV (internal/caldav), which advertises the address-book home.
package carddav

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/enjoys-in/cal-dev/internal/store"
	"github.com/enjoys-in/cal-dev/internal/vcard"
	"github.com/enjoys-in/cal-dev/internal/xmlutil"
	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
)

// Store is the part of the store the CardDAV handler uses (*store.Store implements it).
type Store interface {
	CreateAddressBook(ctx context.Context, b *models.AddressBook) error
	GetAddressBook(ctx context.Context, tenantID int, id string) (*models.AddressBook, error)
	GetAddressBooksByUser(ctx context.Context, tenantID, userID int) ([]*models.AddressBook, error)
	EnsureDefaultAddressBook(ctx context.Context, tenantID, userID int) (*models.AddressBook, error)
	UpdateAddressBook(ctx context.Context, b *models.AddressBook) error
	DeleteAddressBook(ctx context.Context, tenantID int, id string) (bool, error)
	PutContact(ctx context.Context, c *models.Contact) (created bool, err error)
	GetContact(ctx context.Context, tenantID int, bookID, resourceName string) (*models.Contact, error)
	GetContactByUID(ctx context.Context, tenantID int, bookID, uid string) (*models.Contact, error)
	ListContacts(ctx context.Context, tenantID int, bookID string) ([]*models.Contact, error)
	DeleteContact(ctx context.Context, tenantID int, bookID, resourceName string) (bool, error)
	GetContactSyncChanges(ctx context.Context, tenantID int, bookID, syncToken string) ([]*models.ContactChange, error)
}

var _ Store = (*store.Store)(nil)

// Handler provides the CardDAV endpoint handlers.
type Handler struct {
	store Store
}

// NewHandler creates a CardDAV handler.
func NewHandler(s Store) *Handler {
	return &Handler{store: s}
}

// Handle dispatches a request under /dav/{tenant}/{user}/addressbooks/ by method. Only the
// caller's own /dav/{tenant}/{user}/ space is served; anything else is 403.
func (h *Handler) Handle(c *fiber.Ctx) error {
	tenantID, _ := c.Locals("tenant_id").(int)
	userID, _ := c.Locals("user_id").(int)
	if !pathMatchesUser(c.Path(), tenantID, userID) {
		return c.Status(403).SendString("Forbidden")
	}
	switch c.Method() {
	case "OPTIONS":
		return h.Options(c)
	case "PROPFIND":
		return h.Propfind(c)
	case "PROPPATCH":
		return h.Proppatch(c)
	case "REPORT":
		return h.Report(c)
	case "GET", "HEAD":
		return h.Get(c)
	case "PUT":
		return h.Put(c)
	case "DELETE":
		return h.Delete(c)
	case "MKCOL":
		return h.Mkcol(c)
	default:
		return c.Status(405).SendString("Method Not Allowed")
	}
}

// reqPath returns the request path, copied: c.Path() aliases Fiber's reusable request buffer,
// and parts of the path (address book id, resource name) are kept beyond the request.
func reqPath(c *fiber.Ctx) string { return strings.Clone(c.Path()) }

// ids returns the caller's tenant and user ids set by the DAV authentication middleware.
func ids(c *fiber.Ctx) (tenantID, userID int) {
	tenantID, _ = c.Locals("tenant_id").(int)
	userID, _ = c.Locals("user_id").(int)
	return tenantID, userID
}

// ownBook returns the caller's address book named in path, nil when there is none (or it is
// someone else's).
func (h *Handler) ownBook(ctx context.Context, tenantID, userID int, path string) (*models.AddressBook, error) {
	b, err := h.store.GetAddressBook(ctx, tenantID, bookID(path))
	if err != nil || b == nil || b.UserID != userID {
		return nil, err
	}
	return b, nil
}

// ============================================================
// OPTIONS (RFC 6352 §6.1)
// ============================================================

// Options advertises CardDAV support.
func (h *Handler) Options(c *fiber.Ctx) error {
	c.Set("DAV", "1, 2, 3, addressbook, extended-mkcol")
	c.Set("Allow", "OPTIONS, GET, HEAD, PUT, DELETE, PROPFIND, PROPPATCH, REPORT, MKCOL")
	return c.SendStatus(200)
}

// ============================================================
// PROPFIND (RFC 4918 §9.1)
// ============================================================

// Propfind lists the address-book home, an address book or a contact.
func (h *Handler) Propfind(c *fiber.Ctx) error {
	ctx := c.UserContext()
	tenantID, userID := ids(c)
	path := reqPath(c)
	depth := c.Get("Depth", "1")
	deep := depth == "1" || strings.EqualFold(depth, "infinity")

	req, err := xmlutil.ParsePropfindRequest(bytes.NewReader(c.Body()))
	if err != nil {
		return c.Status(400).SendString("Bad Request: " + err.Error())
	}
	var names []xml.Name // nil: allprop (also propname and an empty body)
	if req.AllProp == nil && req.PropName == nil && req.Prop != nil {
		names = xmlutil.RequestedProps(req.Prop)
	}

	var responses []response
	switch {
	case isHome(path):
		if _, err := h.store.EnsureDefaultAddressBook(ctx, tenantID, userID); err != nil {
			log.Printf("carddav: ensure default address book: %v", err)
		}
		home := ensureTrailingSlash(path)
		responses = append(responses, h.homeResponse(tenantID, userID, home))
		if deep {
			books, err := h.store.GetAddressBooksByUser(ctx, tenantID, userID)
			if err != nil {
				return c.Status(500).SendString("Internal Server Error")
			}
			for _, b := range books {
				responses = append(responses, h.bookResponse(tenantID, userID, home+b.ID+"/", b))
			}
		}

	case isBook(path):
		b, err := h.ownBook(ctx, tenantID, userID, path)
		if err != nil {
			return c.Status(500).SendString("Internal Server Error")
		}
		if b == nil {
			return c.Status(404).SendString("Not Found")
		}
		bookPath := ensureTrailingSlash(path)
		responses = append(responses, h.bookResponse(tenantID, userID, bookPath, b))
		if deep {
			contacts, err := h.store.ListContacts(ctx, tenantID, b.ID)
			if err != nil {
				return c.Status(500).SendString("Internal Server Error")
			}
			for _, ct := range contacts {
				responses = append(responses, contactResponse(cardHref(bookPath, ct.ResourceName), ct, names))
			}
		}

	case isCard(path):
		b, err := h.ownBook(ctx, tenantID, userID, path)
		if err != nil {
			return c.Status(500).SendString("Internal Server Error")
		}
		if b == nil {
			return c.Status(404).SendString("Not Found")
		}
		ct, err := h.store.GetContact(ctx, tenantID, b.ID, resourceName(path))
		if err != nil {
			return c.Status(500).SendString("Internal Server Error")
		}
		if ct == nil {
			return c.Status(404).SendString("Not Found")
		}
		responses = append(responses, contactResponse(path, ct, names))

	default:
		return c.Status(404).SendString("Not Found")
	}

	for i := range responses {
		responses[i] = selectProps(responses[i], names)
	}
	return sendMultiStatus(c, responses, "")
}

func sendMultiStatus(c *fiber.Ctx, responses []response, syncToken string) error {
	var buf bytes.Buffer
	writeMultiStatus(&buf, responses, syncToken)
	c.Set("Content-Type", "application/xml; charset=utf-8")
	return c.Status(207).Send(buf.Bytes())
}

func (h *Handler) homeResponse(tenantID, userID int, path string) response {
	return response{Href: path, PropStats: []propStat{{Status: 200, Props: map[string]string{
		"resourcetype":               `<D:resourcetype><D:collection/></D:resourcetype>`,
		"displayname":                `<D:displayname>addressbooks</D:displayname>`,
		"current-user-principal":     fmt.Sprintf(`<D:current-user-principal><D:href>%s</D:href></D:current-user-principal>`, principalPath(tenantID, userID)),
		"owner":                      fmt.Sprintf(`<D:owner><D:href>%s</D:href></D:owner>`, principalPath(tenantID, userID)),
		"current-user-privilege-set": privileges,
	}}}}
}

// privileges is what the owner may do in the home, an address book or a contact.
const privileges = `<D:current-user-privilege-set>` +
	`<D:privilege><D:read/></D:privilege>` +
	`<D:privilege><D:write/></D:privilege>` +
	`<D:privilege><D:write-content/></D:privilege>` +
	`<D:privilege><D:write-properties/></D:privilege>` +
	`<D:privilege><D:bind/></D:privilege>` +
	`<D:privilege><D:unbind/></D:privilege>` +
	`</D:current-user-privilege-set>`

func (h *Handler) bookResponse(tenantID, userID int, path string, b *models.AddressBook) response {
	return response{Href: path, PropStats: []propStat{{Status: 200, Props: map[string]string{
		"resourcetype":            `<D:resourcetype><D:collection/><CR:addressbook/></D:resourcetype>`,
		"displayname":             fmt.Sprintf(`<D:displayname>%s</D:displayname>`, xmlEscape(b.Name)),
		"addressbook-description": fmt.Sprintf(`<CR:addressbook-description>%s</CR:addressbook-description>`, xmlEscape(b.Description)),
		"getctag":                 fmt.Sprintf(`<CS:getctag>%s</CS:getctag>`, xmlEscape(b.CTag)),
		"sync-token":              fmt.Sprintf(`<D:sync-token>%s</D:sync-token>`, xmlEscape(b.SyncToken)),
		"supported-address-data": `<CR:supported-address-data>` +
			`<CR:address-data-type content-type="text/vcard" version="3.0"/>` +
			`<CR:address-data-type content-type="text/vcard" version="4.0"/>` +
			`</CR:supported-address-data>`,
		"max-resource-size": fmt.Sprintf(`<CR:max-resource-size>%d</CR:max-resource-size>`, vcard.MaxSize),
		"supported-report-set": `<D:supported-report-set>` +
			`<D:supported-report><D:report><CR:addressbook-query/></D:report></D:supported-report>` +
			`<D:supported-report><D:report><CR:addressbook-multiget/></D:report></D:supported-report>` +
			`<D:supported-report><D:report><D:sync-collection/></D:report></D:supported-report>` +
			`</D:supported-report-set>`,
		"current-user-privilege-set": privileges,
		"current-user-principal":     fmt.Sprintf(`<D:current-user-principal><D:href>%s</D:href></D:current-user-principal>`, principalPath(tenantID, userID)),
		"owner":                      fmt.Sprintf(`<D:owner><D:href>%s</D:href></D:owner>`, principalPath(tenantID, userID)),
	}}}}
}

// contactResponse builds a contact's properties. address-data is only rendered when names (the
// requested properties; nil for allprop) asks for it.
func contactResponse(href string, ct *models.Contact, names []xml.Name) response {
	props := map[string]string{
		"resourcetype":     `<D:resourcetype/>`,
		"getcontenttype":   `<D:getcontenttype>text/vcard; charset=utf-8</D:getcontenttype>`,
		"getetag":          fmt.Sprintf(`<D:getetag>%s</D:getetag>`, xmlEscape(ct.ETag)),
		"getcontentlength": fmt.Sprintf(`<D:getcontentlength>%d</D:getcontentlength>`, ct.SizeBytes),
		"getlastmodified":  fmt.Sprintf(`<D:getlastmodified>%s</D:getlastmodified>`, ct.UpdatedAt.UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT")),
		"displayname":      fmt.Sprintf(`<D:displayname>%s</D:displayname>`, xmlEscape(ct.FullName)),
	}
	if xmlutil.HasProp(names, nsCardDAV, "address-data") {
		props["address-data"] = fmt.Sprintf(`<CR:address-data>%s</CR:address-data>`, xmlEscape(ct.RawVCard))
	}
	return response{Href: href, PropStats: []propStat{{Props: props, Status: 200}}}
}

// ============================================================
// PROPPATCH (RFC 4918 §9.2): an address book's name and description
// ============================================================

// Proppatch sets an address book's displayname and addressbook-description.
func (h *Handler) Proppatch(c *fiber.Ctx) error {
	ctx := c.UserContext()
	tenantID, userID := ids(c)
	path := reqPath(c)

	if _, err := xmlutil.ParseProppatch(bytes.NewReader(c.Body())); err != nil {
		return c.Status(400).SendString("Bad Request: " + err.Error())
	}
	if !isBook(path) {
		return c.Status(403).SendString("Forbidden")
	}
	b, err := h.ownBook(ctx, tenantID, userID, path)
	if err != nil {
		return c.Status(500).SendString("Internal Server Error")
	}
	if b == nil {
		return c.Status(404).SendString("Not Found")
	}

	updated := map[string]string{}
	failed := map[string]string{} // properties that cannot be set: reported as 403
	// Walk the whole body and visit each property element of propertyupdate/set/prop (as CalDAV
	// does: the prop's inner XML would lose namespace declarations made on outer elements).
	dec := xml.NewDecoder(bytes.NewReader(c.Body()))
	var open []xml.Name
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		if _, ok := tok.(xml.EndElement); ok && len(open) > 0 {
			open = open[:len(open)-1]
			continue
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if len(open) != 3 || open[1] != (xml.Name{Space: nsDAV, Local: "set"}) || open[2] != (xml.Name{Space: nsDAV, Local: "prop"}) {
			open = append(open, se.Name)
			continue
		}
		var val string
		_ = dec.DecodeElement(&val, &se)
		switch se.Name {
		case xml.Name{Space: nsDAV, Local: "displayname"}:
			b.Name = val
			updated["displayname"] = "<D:displayname/>"
		case xml.Name{Space: nsCardDAV, Local: "addressbook-description"}:
			b.Description = val
			updated["addressbook-description"] = "<CR:addressbook-description/>"
		default:
			failed[se.Name.Space+" "+se.Name.Local] = emptyPropXML(se.Name)
		}
	}

	// RFC 4918 §9.2: the instructions are applied all or nothing, so when one property cannot be
	// set the others are not either (424 Failed Dependency).
	if len(failed) > 0 && len(updated) > 0 {
		r := response{Href: path, PropStats: []propStat{{Props: failed, Status: 403}, {Props: updated, Status: 424}}}
		return sendMultiStatus(c, []response{r}, "")
	}
	if len(updated) > 0 {
		if err := h.store.UpdateAddressBook(ctx, b); err != nil {
			log.Printf("carddav: PROPPATCH update error: %v", err)
			return c.Status(500).SendString("Internal Server Error")
		}
	}
	r := response{Href: path}
	if len(updated) > 0 {
		r.PropStats = append(r.PropStats, propStat{Props: updated, Status: 200})
	}
	if len(failed) > 0 {
		r.PropStats = append(r.PropStats, propStat{Props: failed, Status: 403})
	}
	return sendMultiStatus(c, []response{r}, "")
}

// ============================================================
// MKCOL (RFC 4918 §9.3, extended MKCOL RFC 5689): create an address book
// ============================================================

// Mkcol creates an address book at /dav/{t}/{u}/addressbooks/{id}/. The id must be a UUID: it
// becomes the address book's id, so the URL the client chose stays valid.
func (h *Handler) Mkcol(c *fiber.Ctx) error {
	ctx := c.UserContext()
	tenantID, userID := ids(c)
	path := reqPath(c)

	if !isBook(path) {
		return c.Status(403).SendString("Forbidden: address books can only be created in the address-book home")
	}
	id := bookID(path)
	// Canonical (lowercase, hyphenated) only: the id is stored as a UUID and listed back in that
	// form, so any other spelling would come back under an href the client did not create.
	if u, err := uuid.Parse(id); err != nil || u.String() != id {
		return c.Status(403).SendString("Forbidden: the address book's URL segment must be a lowercase UUID")
	}

	b := &models.AddressBook{ID: id, TenantID: tenantID, UserID: userID, Name: "New Address Book"}
	if body := c.Body(); len(bytes.TrimSpace(body)) > 0 {
		if err := checkXMLSafety(body); err != nil {
			return c.Status(400).SendString("Bad Request: " + err.Error())
		}
		var req mkcolRequest
		if err := xml.Unmarshal(body, &req); err != nil {
			return c.Status(415).SendString("Unsupported Media Type: expected an extended MKCOL body")
		}
		for _, set := range req.Set {
			p := set.Prop
			if p.ResourceType != nil {
				isAddressBook := false
				for _, t := range p.ResourceType.Types {
					if t == (xml.Name{Space: nsCardDAV, Local: "addressbook"}) {
						isAddressBook = true
					} else if t != (xml.Name{Space: nsDAV, Local: "collection"}) {
						isAddressBook = false
						break
					}
				}
				if !isAddressBook {
					c.Set("Content-Type", "application/xml; charset=utf-8")
					return c.Status(403).SendString(errorBody(`<D:valid-resourcetype/>`))
				}
			}
			if p.DisplayName != nil {
				b.Name = *p.DisplayName
			}
			if p.Description != nil {
				b.Description = *p.Description
			}
		}
	}

	existing, err := h.store.GetAddressBook(ctx, tenantID, id)
	if err != nil {
		return c.Status(500).SendString("Internal Server Error")
	}
	if existing != nil {
		return c.Status(405).SendString("Method Not Allowed: the address book already exists") // RFC 4918 §9.3.1
	}
	if err := h.store.CreateAddressBook(ctx, b); err != nil {
		log.Printf("carddav: MKCOL error: %v", err)
		return c.Status(500).SendString("Internal Server Error")
	}
	return c.SendStatus(201)
}

// ============================================================
// GET / HEAD — a contact's vCard
// ============================================================

// Get returns a contact's vCard as it was stored.
func (h *Handler) Get(c *fiber.Ctx) error {
	ctx := c.UserContext()
	tenantID, userID := ids(c)
	path := reqPath(c)
	if !isCard(path) {
		return c.Status(404).SendString("Not Found")
	}
	b, err := h.ownBook(ctx, tenantID, userID, path)
	if err != nil {
		return c.Status(500).SendString("Internal Server Error")
	}
	if b == nil {
		return c.Status(404).SendString("Not Found")
	}
	ct, err := h.store.GetContact(ctx, tenantID, b.ID, resourceName(path))
	if err != nil {
		return c.Status(500).SendString("Internal Server Error")
	}
	if ct == nil {
		return c.Status(404).SendString("Not Found")
	}
	c.Set("Content-Type", "text/vcard; charset=utf-8")
	c.Set("ETag", ct.ETag)
	return c.SendString(ct.RawVCard)
}

// ============================================================
// PUT — create or replace a contact (RFC 6352 §6.3.2)
// ============================================================

// Put stores a vCard under {name}.vcf. The body is kept byte for byte, so the ETag returned is
// that of what a later GET returns.
func (h *Handler) Put(c *fiber.Ctx) error {
	ctx := c.UserContext()
	tenantID, userID := ids(c)
	path := reqPath(c)

	if !isCard(path) {
		return c.Status(403).SendString("Forbidden: contacts are stored as {name}.vcf in an address book")
	}
	name := resourceName(path)
	if name == "" {
		return c.Status(403).SendString("Forbidden: empty resource name")
	}
	b, err := h.ownBook(ctx, tenantID, userID, path)
	if err != nil {
		return c.Status(500).SendString("Internal Server Error")
	}
	if b == nil {
		return c.Status(409).SendString("Conflict: the address book does not exist") // RFC 4918 §9.7.1
	}

	if ct := strings.ToLower(c.Get("Content-Type")); ct != "" &&
		!strings.Contains(ct, "text/vcard") && !strings.Contains(ct, "text/x-vcard") && !strings.Contains(ct, "text/directory") {
		return c.Status(415).SendString("Unsupported Media Type: expected text/vcard")
	}

	raw := c.Body()
	_, info, err := vcard.Parse(raw)
	if err != nil {
		c.Set("Content-Type", "application/xml; charset=utf-8")
		if errors.Is(err, vcard.ErrTooLarge) {
			return c.Status(403).SendString(errorBody(`<CR:max-resource-size/>`))
		}
		return c.Status(403).SendString(errorBody(`<CR:valid-address-data/>`))
	}

	existing, err := h.store.GetContact(ctx, tenantID, b.ID, name)
	if err != nil {
		return c.Status(500).SendString("Internal Server Error")
	}
	if inm := c.Get("If-None-Match"); inm != "" && existing != nil && etagMatches(inm, existing.ETag) {
		return c.Status(412).SendString("Precondition Failed: the contact already exists")
	}
	if im := c.Get("If-Match"); im != "" && (existing == nil || !etagMatches(im, existing.ETag)) {
		return c.Status(412).SendString("Precondition Failed: ETag mismatch")
	}

	ct := &models.Contact{
		TenantID:      tenantID,
		UserID:        userID,
		AddressBookID: b.ID,
		UID:           info.UID,
		ResourceName:  name,
		FullName:      info.FullName,
		Organization:  info.Organization,
		Emails:        info.Emails,
		Phones:        info.Phones,
		RawVCard:      string(raw),
	}
	if existing != nil {
		ct.ID = existing.ID
	}
	created, err := h.store.PutContact(ctx, ct)
	if errors.Is(err, store.ErrContactUIDExists) {
		// RFC 6352 §6.3.2.1: name the resource that already has the UID.
		href := ""
		if other, _ := h.store.GetContactByUID(ctx, tenantID, b.ID, info.UID); other != nil {
			href = `<D:href>` + xmlEscape(cardHref(homePath(tenantID, userID)+b.ID+"/", other.ResourceName)) + `</D:href>`
		}
		c.Set("Content-Type", "application/xml; charset=utf-8")
		return c.Status(409).SendString(errorBody(`<CR:no-uid-conflict>` + href + `</CR:no-uid-conflict>`))
	}
	if err != nil {
		log.Printf("carddav: PUT error: %v", err)
		return c.Status(500).SendString("Internal Server Error")
	}
	c.Set("ETag", ct.ETag)
	if created {
		return c.SendStatus(201)
	}
	return c.SendStatus(204)
}

// ============================================================
// DELETE — a contact or an address book
// ============================================================

// Delete removes a contact (honouring If-Match) or a whole address book. When the last address
// book is deleted, the next home PROPFIND creates a new default one.
func (h *Handler) Delete(c *fiber.Ctx) error {
	ctx := c.UserContext()
	tenantID, userID := ids(c)
	path := reqPath(c)

	if !isBook(path) && !isCard(path) {
		return c.Status(403).SendString("Forbidden")
	}
	b, err := h.ownBook(ctx, tenantID, userID, path)
	if err != nil {
		return c.Status(500).SendString("Internal Server Error")
	}
	if b == nil {
		return c.Status(404).SendString("Not Found")
	}

	if isBook(path) {
		if _, err := h.store.DeleteAddressBook(ctx, tenantID, b.ID); err != nil {
			return c.Status(500).SendString("Internal Server Error")
		}
		return c.SendStatus(204)
	}

	name := resourceName(path)
	ct, err := h.store.GetContact(ctx, tenantID, b.ID, name)
	if err != nil {
		return c.Status(500).SendString("Internal Server Error")
	}
	if ct == nil {
		return c.Status(404).SendString("Not Found")
	}
	if im := c.Get("If-Match"); im != "" && !etagMatches(im, ct.ETag) {
		return c.Status(412).SendString("Precondition Failed")
	}
	if _, err := h.store.DeleteContact(ctx, tenantID, b.ID, name); err != nil {
		return c.Status(500).SendString("Internal Server Error")
	}
	return c.SendStatus(204)
}

// ============================================================
// WellKnown handles /.well-known/carddav (RFC 6764 §6)
// ============================================================

// WellKnown is the public CardDAV discovery entry point, the same as /.well-known/caldav: it
// redirects (307) to the DAV context path, whose PROPFIND gives the current-user-principal;
// the principal names the address-book home (addressbook-home-set).
func (h *Handler) WellKnown(c *fiber.Ctx) error {
	c.Set("Location", "/dav/")
	return c.SendStatus(fiber.StatusTemporaryRedirect)
}
