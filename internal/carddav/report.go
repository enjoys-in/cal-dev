package carddav

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/xml"
	"errors"
	"fmt"
	"strings"

	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/enjoys-in/cal-dev/internal/vcard"
	"github.com/enjoys-in/cal-dev/internal/xmlutil"
	"github.com/gofiber/fiber/v2"
)

// ============================================================
// REPORT (RFC 6352 §8, RFC 6578)
// ============================================================

// Report answers addressbook-multiget, addressbook-query and sync-collection on an address book.
func (h *Handler) Report(c *fiber.Ctx) error {
	ctx := c.UserContext()
	tenantID, userID := ids(c)
	path := reqPath(c)
	body := c.Body()

	if err := checkXMLSafety(body); err != nil {
		return c.Status(400).SendString("Bad Request: " + err.Error())
	}
	root, err := rootElement(body)
	if err != nil {
		return c.Status(400).SendString("Bad Request: " + err.Error())
	}
	if !isBook(path) {
		return c.Status(403).SendString("Forbidden: address book REPORTs are made on an address book")
	}
	b, err := h.ownBook(ctx, tenantID, userID, path)
	if err != nil {
		return c.Status(500).SendString("Internal Server Error")
	}
	if b == nil {
		return c.Status(404).SendString("Not Found")
	}
	bookPath := ensureTrailingSlash(path)

	switch root {
	case xml.Name{Space: nsCardDAV, Local: "addressbook-multiget"}:
		return h.reportMultiget(c, ctx, tenantID, b, bookPath, body)
	case xml.Name{Space: nsCardDAV, Local: "addressbook-query"}:
		return h.reportQuery(c, ctx, tenantID, b, bookPath, body)
	case xml.Name{Space: nsDAV, Local: "sync-collection"}:
		return h.reportSyncCollection(c, ctx, tenantID, b, bookPath, body)
	default:
		c.Set("Content-Type", "application/xml; charset=utf-8")
		return c.Status(403).SendString(errorBody(`<D:supported-report/>`))
	}
}

// reportMultiget returns the contacts named by the hrefs; an href outside this address book or
// without a contact is a 404 response.
func (h *Handler) reportMultiget(c *fiber.Ctx, ctx context.Context, tenantID int, b *models.AddressBook, bookPath string, body []byte) error {
	var req multigetRequest
	if err := xml.Unmarshal(body, &req); err != nil {
		return c.Status(400).SendString("Bad Request: " + err.Error())
	}
	names := reportNames(req.Prop)
	var responses []response
	for _, href := range req.Hrefs {
		href = strings.TrimSpace(href)
		var ct *models.Contact
		if isCard(href) && bookID(href) == bookID(bookPath) && pathMatchesUser(href, tenantID, b.UserID) {
			var err error
			if ct, err = h.store.GetContact(ctx, tenantID, b.ID, resourceName(href)); err != nil {
				return c.Status(500).SendString("Internal Server Error")
			}
		}
		if ct == nil {
			responses = append(responses, response{Href: href, Status: 404})
			continue
		}
		responses = append(responses, selectProps(contactResponse(href, ct, names), names))
	}
	return sendMultiStatus(c, responses, "")
}

// reportQuery returns the contacts matching the filter, at most limit/nresults of them. The
// cards are filtered here in Go after parsing each one.
func (h *Handler) reportQuery(c *fiber.Ctx, ctx context.Context, tenantID int, b *models.AddressBook, bookPath string, body []byte) error {
	var req queryRequest
	if err := xml.Unmarshal(body, &req); err != nil {
		return c.Status(400).SendString("Bad Request: " + err.Error())
	}
	if req.Filter != nil {
		if precondition := checkFilter(req.Filter); precondition != "" {
			c.Set("Content-Type", "application/xml; charset=utf-8")
			return c.Status(403).SendString(errorBody(precondition))
		}
	}
	contacts, err := h.store.ListContacts(ctx, tenantID, b.ID)
	if err != nil {
		return c.Status(500).SendString("Internal Server Error")
	}
	names := reportNames(req.Prop)
	limit := 0
	if req.Limit != nil && req.Limit.NResults > 0 {
		limit = req.Limit.NResults
	}

	var responses []response
	truncated := false
	for _, ct := range contacts {
		if req.Filter != nil && len(req.Filter.PropFilters) > 0 {
			card, _, err := vcard.Parse([]byte(ct.RawVCard))
			if err != nil || !matchFilter(card, req.Filter) {
				continue
			}
		}
		if limit > 0 && len(responses) == limit {
			truncated = true
			break
		}
		responses = append(responses, selectProps(contactResponse(cardHref(bookPath, ct.ResourceName), ct, names), names))
	}
	if truncated {
		// RFC 6352 §8.6.1: say that the result was cut at the client's limit.
		responses = append(responses, response{
			Href:   bookPath,
			Status: 507,
			Error:  `<D:number-of-matches-within-limits/>`,
			Desc:   fmt.Sprintf("Only %d matching contacts were returned", limit),
		})
	}
	return sendMultiStatus(c, responses, "")
}

// reportSyncCollection answers RFC 6578 sync-collection. An empty token lists every contact; a
// known token lists the contacts changed since (deleted ones as 404); an unknown one is 403
// valid-sync-token, which makes the client start again with an empty token.
func (h *Handler) reportSyncCollection(c *fiber.Ctx, ctx context.Context, tenantID int, b *models.AddressBook, bookPath string, body []byte) error {
	req, err := xmlutil.ParseSyncCollection(bytes.NewReader(body))
	if err != nil {
		return c.Status(400).SendString("Bad Request: " + err.Error())
	}
	names := reportNames(req.Prop)
	// The token is the book's as read before the changes: a write in between is then reported
	// again on the next sync rather than missed.
	newToken := b.SyncToken
	token := strings.TrimSpace(req.SyncToken)

	var responses []response
	if token == "" {
		contacts, err := h.store.ListContacts(ctx, tenantID, b.ID)
		if err != nil {
			return c.Status(500).SendString("Internal Server Error")
		}
		for _, ct := range contacts {
			responses = append(responses, selectProps(contactResponse(cardHref(bookPath, ct.ResourceName), ct, names), names))
		}
		return sendMultiStatus(c, responses, newToken)
	}

	changes, err := h.store.GetContactSyncChanges(ctx, tenantID, b.ID, token)
	if errors.Is(err, sql.ErrNoRows) {
		c.Set("Content-Type", "application/xml; charset=utf-8")
		return c.Status(403).SendString(errorBody(`<D:valid-sync-token/>`))
	}
	if err != nil {
		return c.Status(500).SendString("Internal Server Error")
	}

	// Report each resource once, by what exists now: present -> its current state, gone -> 404.
	seen := map[string]bool{}
	var changed []string
	for _, ch := range changes {
		if !seen[ch.ResourceName] {
			seen[ch.ResourceName] = true
			changed = append(changed, ch.ResourceName)
		}
	}
	current, err := h.contactsByName(ctx, tenantID, b.ID, changed)
	if err != nil {
		return c.Status(500).SendString("Internal Server Error")
	}
	for _, name := range changed {
		href := cardHref(bookPath, name)
		if ct := current[name]; ct != nil {
			responses = append(responses, selectProps(contactResponse(href, ct, names), names))
		} else {
			responses = append(responses, response{Href: href, Status: 404})
		}
	}
	return sendMultiStatus(c, responses, newToken)
}

// contactsByName looks up the named contacts of a book: one by one for a few, else by listing
// the whole book once.
func (h *Handler) contactsByName(ctx context.Context, tenantID int, bookID string, names []string) (map[string]*models.Contact, error) {
	out := make(map[string]*models.Contact, len(names))
	if len(names) <= 20 {
		for _, n := range names {
			ct, err := h.store.GetContact(ctx, tenantID, bookID, n)
			if err != nil {
				return nil, err
			}
			if ct != nil {
				out[n] = ct
			}
		}
		return out, nil
	}
	all, err := h.store.ListContacts(ctx, tenantID, bookID)
	if err != nil {
		return nil, err
	}
	for _, ct := range all {
		out[ct.ResourceName] = ct
	}
	return out, nil
}

// ============================================================
// addressbook-query filters (RFC 6352 §10.5)
// ============================================================

// checkFilter returns the failed precondition for a filter CalDev cannot evaluate, "" when it
// can: param-filter is not supported, nor collations other than i;ascii-casemap,
// i;unicode-casemap and i;octet.
func checkFilter(f *queryFilter) string {
	for _, pf := range f.PropFilters {
		if len(pf.ParamFilters) > 0 {
			return `<CR:supported-filter><CR:param-filter name="` + xmlEscape(pf.ParamFilters[0].Name) + `"/></CR:supported-filter>`
		}
		for _, tm := range pf.TextMatches {
			switch tm.Collation {
			case "", "i;ascii-casemap", "i;unicode-casemap", "i;octet":
			default:
				return `<CR:supported-collation/>`
			}
			switch tm.MatchType {
			case "", "equals", "contains", "starts-with", "ends-with":
			default:
				return `<CR:supported-filter/>`
			}
		}
	}
	return ""
}

// matchFilter reports whether a card passes the filter: any (test="anyof", the default) or all
// (test="allof") of its prop-filters match.
func matchFilter(card vcard.Card, f *queryFilter) bool {
	allOf := f.Test == "allof"
	for _, pf := range f.PropFilters {
		ok := matchPropFilter(card, pf)
		if allOf && !ok {
			return false
		}
		if !allOf && ok {
			return true
		}
	}
	return allOf
}

// matchPropFilter matches one prop-filter. is-not-defined matches a card without the property;
// with no text-match the property only has to be present; otherwise some instance of the property
// must pass its text-matches, combined by the prop-filter's test (anyof by default).
func matchPropFilter(card vcard.Card, pf propFilter) bool {
	fields := card[strings.ToUpper(strings.TrimSpace(pf.Name))]
	if pf.IsNotDefined != nil {
		return len(fields) == 0
	}
	if len(fields) == 0 {
		return false
	}
	if len(pf.TextMatches) == 0 {
		return true
	}
	allOf := pf.Test == "allof"
	for _, field := range fields {
		ok := allOf
		for _, tm := range pf.TextMatches {
			m := matchText(field.Value, tm)
			if allOf && !m {
				ok = false
				break
			}
			if !allOf && m {
				ok = true
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// matchText applies one text-match to a property value.
func matchText(value string, tm textMatch) bool {
	want := tm.Value
	switch tm.Collation {
	case "i;octet":
	case "i;unicode-casemap":
		value, want = strings.ToLower(value), strings.ToLower(want)
	default: // i;ascii-casemap
		value, want = asciiLower(value), asciiLower(want)
	}
	var m bool
	switch tm.MatchType {
	case "equals":
		m = value == want
	case "starts-with":
		m = strings.HasPrefix(value, want)
	case "ends-with":
		m = strings.HasSuffix(value, want)
	default: // contains
		m = strings.Contains(value, want)
	}
	if tm.NegateCondition == "yes" {
		return !m
	}
	return m
}

// asciiLower lower-cases ASCII letters only (the i;ascii-casemap collation).
func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}
