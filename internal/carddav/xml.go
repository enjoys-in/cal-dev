package carddav

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/enjoys-in/cal-dev/internal/xmlutil"
)

// XML namespaces used in CardDAV bodies.
const (
	nsDAV     = xmlutil.NSDAVUrl
	nsCardDAV = "urn:ietf:params:xml:ns:carddav"
	nsCS      = xmlutil.NSCSUrl
)

// ============================================================
// Multi-status responses
// ============================================================

// response is one <D:response> of a multistatus.
type response struct {
	Href      string
	PropStats []propStat
	Status    int    // used when there are no propstats
	Error     string // inner XML of a <D:error> element, e.g. "<D:number-of-matches-within-limits/>"
	Desc      string // responsedescription
}

// propStat groups properties (already rendered as XML, keyed by local name) under one status.
type propStat struct {
	Props  map[string]string
	Status int
}

// writeMultiStatus renders a 207 body. syncToken, when not empty, is added as the
// sync-collection REPORT's new token (RFC 6578 §6.4).
func writeMultiStatus(w io.Writer, responses []response, syncToken string) {
	fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>`)
	fmt.Fprint(w, `<D:multistatus xmlns:D="DAV:" xmlns:CR="urn:ietf:params:xml:ns:carddav" xmlns:CS="http://calendarserver.org/ns/">`)
	for _, r := range responses {
		fmt.Fprint(w, `<D:response>`)
		fmt.Fprintf(w, `<D:href>%s</D:href>`, xmlEscape(r.Href))
		if len(r.PropStats) == 0 {
			status := r.Status
			if status == 0 {
				status = 200
			}
			fmt.Fprintf(w, `<D:status>HTTP/1.1 %d %s</D:status>`, status, statusText(status))
		}
		for _, ps := range r.PropStats {
			fmt.Fprint(w, `<D:propstat><D:prop>`)
			for _, v := range ps.Props {
				fmt.Fprint(w, v)
			}
			fmt.Fprintf(w, `</D:prop><D:status>HTTP/1.1 %d %s</D:status></D:propstat>`, ps.Status, statusText(ps.Status))
		}
		if r.Error != "" {
			fmt.Fprintf(w, `<D:error>%s</D:error>`, r.Error)
		}
		if r.Desc != "" {
			fmt.Fprintf(w, `<D:responsedescription>%s</D:responsedescription>`, xmlEscape(r.Desc))
		}
		fmt.Fprint(w, `</D:response>`)
	}
	if syncToken != "" {
		fmt.Fprintf(w, `<D:sync-token>%s</D:sync-token>`, xmlEscape(syncToken))
	}
	fmt.Fprint(w, `</D:multistatus>`)
}

// errorBody is a DAV:error body naming a failed precondition (RFC 4918 §16), such as
// `<CR:valid-address-data/>`.
func errorBody(inner string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><D:error xmlns:D="DAV:" xmlns:CR="urn:ietf:params:xml:ns:carddav">` + inner + `</D:error>`
}

// selectProps keeps only the requested properties of a single-propstat response and reports the
// requested ones it does not have as 404. names == nil (allprop) keeps the response as built.
func selectProps(r response, names []xml.Name) response {
	if names == nil || len(r.PropStats) != 1 {
		return r
	}
	have := r.PropStats[0].Props
	found := map[string]string{}
	missing := map[string]string{}
	for _, n := range names {
		if v, ok := have[n.Local]; ok {
			found[n.Local] = v
		} else {
			missing[n.Space+" "+n.Local] = emptyPropXML(n)
		}
	}
	r.PropStats = nil
	if len(found) > 0 {
		r.PropStats = append(r.PropStats, propStat{Props: found, Status: 200})
	}
	if len(missing) > 0 {
		r.PropStats = append(r.PropStats, propStat{Props: missing, Status: 404})
	}
	if len(r.PropStats) == 0 {
		r.Status = 200
	}
	return r
}

// emptyPropXML renders an empty property element in its own namespace.
func emptyPropXML(n xml.Name) string {
	return fmt.Sprintf(`<%s xmlns="%s"/>`, n.Local, xmlEscape(n.Space))
}

// reportNames turns a REPORT's <D:prop> into the names to return: nil (no <D:prop>) means every
// property but address-data; an empty <D:prop/> asks for nothing.
func reportNames(p *xmlutil.Prop) []xml.Name {
	if p == nil {
		return []xml.Name{
			{Space: nsDAV, Local: "getetag"},
			{Space: nsDAV, Local: "getcontenttype"},
		}
	}
	if names := xmlutil.RequestedProps(p); names != nil {
		return names
	}
	return []xml.Name{}
}

// ============================================================
// Request bodies
// ============================================================

// checkXMLSafety refuses DOCTYPE/ENTITY declarations (entity expansion attacks).
func checkXMLSafety(data []byte) error {
	if bytes.Contains(data, []byte("<!ENTITY")) || bytes.Contains(data, []byte("<!DOCTYPE")) {
		return errors.New("DOCTYPE/ENTITY declarations are not allowed")
	}
	return nil
}

// rootElement returns the name of the first element of an XML body.
func rootElement(data []byte) (xml.Name, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err != nil {
			return xml.Name{}, err
		}
		if se, ok := tok.(xml.StartElement); ok {
			return se.Name, nil
		}
	}
}

// multigetRequest is an addressbook-multiget REPORT body (RFC 6352 §8.7).
type multigetRequest struct {
	XMLName xml.Name      `xml:"urn:ietf:params:xml:ns:carddav addressbook-multiget"`
	Prop    *xmlutil.Prop `xml:"DAV: prop,omitempty"`
	Hrefs   []string      `xml:"DAV: href"`
}

// queryRequest is an addressbook-query REPORT body (RFC 6352 §8.6).
type queryRequest struct {
	XMLName xml.Name      `xml:"urn:ietf:params:xml:ns:carddav addressbook-query"`
	Prop    *xmlutil.Prop `xml:"DAV: prop,omitempty"`
	Filter  *queryFilter  `xml:"urn:ietf:params:xml:ns:carddav filter"`
	Limit   *struct {
		NResults int `xml:"urn:ietf:params:xml:ns:carddav nresults"`
	} `xml:"urn:ietf:params:xml:ns:carddav limit"`
}

// queryFilter is CARDDAV:filter: prop-filters combined with test="anyof" (default) or "allof".
type queryFilter struct {
	Test        string       `xml:"test,attr"`
	PropFilters []propFilter `xml:"urn:ietf:params:xml:ns:carddav prop-filter"`
}

// propFilter is CARDDAV:prop-filter on one vCard property.
type propFilter struct {
	Name         string      `xml:"name,attr"`
	Test         string      `xml:"test,attr"`
	IsNotDefined *struct{}   `xml:"urn:ietf:params:xml:ns:carddav is-not-defined"`
	TextMatches  []textMatch `xml:"urn:ietf:params:xml:ns:carddav text-match"`
	ParamFilters []struct {
		Name string `xml:"name,attr"`
	} `xml:"urn:ietf:params:xml:ns:carddav param-filter"`
}

// textMatch is CARDDAV:text-match.
type textMatch struct {
	Collation       string `xml:"collation,attr"`
	NegateCondition string `xml:"negate-condition,attr"`
	MatchType       string `xml:"match-type,attr"`
	Value           string `xml:",chardata"`
}

// mkcolRequest is an extended MKCOL body (RFC 5689).
type mkcolRequest struct {
	XMLName xml.Name `xml:"DAV: mkcol"`
	Set     []struct {
		Prop struct {
			ResourceType *struct {
				Types []xml.Name `xml:",any"`
			} `xml:"DAV: resourcetype"`
			DisplayName *string `xml:"DAV: displayname"`
			Description *string `xml:"urn:ietf:params:xml:ns:carddav addressbook-description"`
		} `xml:"DAV: prop"`
	} `xml:"DAV: set"`
}

// ============================================================
// Paths: /dav/{tenant}/{user}/addressbooks/{bookID}/{name}.vcf
// ============================================================

// splitPath returns the percent-decoded segments of a path.
func splitPath(path string) []string {
	if u, err := url.Parse(path); err == nil && u.Path != "" {
		path = u.Path
	}
	path = strings.Trim(path, "/")
	if path == "" {
		return nil
	}
	return strings.Split(path, "/")
}

func isHome(path string) bool {
	p := splitPath(path)
	return len(p) == 4 && p[0] == "dav" && p[3] == "addressbooks"
}

func isBook(path string) bool {
	p := splitPath(path)
	return len(p) == 5 && p[0] == "dav" && p[3] == "addressbooks"
}

func isCard(path string) bool {
	p := splitPath(path)
	return len(p) == 6 && p[0] == "dav" && p[3] == "addressbooks" && strings.HasSuffix(p[5], ".vcf")
}

// bookID returns the address book segment of a path, "" when there is none.
func bookID(path string) string {
	if p := splitPath(path); len(p) >= 5 && p[0] == "dav" && p[3] == "addressbooks" {
		return p[4]
	}
	return ""
}

// resourceName returns the contact named by the last "<name>.vcf" segment, percent-decoded once.
func resourceName(path string) string {
	if u, err := url.Parse(path); err == nil && u.Path != "" {
		path = u.EscapedPath() // still encoded: the segment is decoded below, exactly once
	}
	path = strings.TrimRight(path, "/")
	last := path[strings.LastIndex(path, "/")+1:]
	if !strings.HasSuffix(last, ".vcf") {
		return ""
	}
	raw := strings.TrimSuffix(last, ".vcf")
	if s, err := url.PathUnescape(raw); err == nil {
		return s
	}
	return raw
}

// pathMatchesUser reports whether /dav/{tenant}/{user}/... is the caller's own space.
func pathMatchesUser(path string, tenantID, userID int) bool {
	p := splitPath(path)
	return len(p) >= 3 && p[1] == fmt.Sprint(tenantID) && p[2] == fmt.Sprint(userID)
}

func homePath(tenantID, userID int) string {
	return fmt.Sprintf("/dav/%d/%d/addressbooks/", tenantID, userID)
}

func principalPath(tenantID, userID int) string {
	return fmt.Sprintf("/dav/%d/%d/", tenantID, userID)
}

func cardHref(bookPath, name string) string {
	return bookPath + url.PathEscape(name) + ".vcf"
}

func ensureTrailingSlash(path string) string {
	if !strings.HasSuffix(path, "/") {
		return path + "/"
	}
	return path
}

// etagMatches reports whether an If-Match / If-None-Match header ("*" or a comma-separated
// list of entity tags) matches etag.
func etagMatches(header, etag string) bool {
	for _, t := range strings.Split(header, ",") {
		t = strings.TrimSpace(t)
		if t == "*" || t == etag || strings.TrimPrefix(t, "W/") == etag {
			return true
		}
	}
	return false
}

// xmlEscape escapes s for XML text or attribute content, dropping characters XML 1.0 forbids.
func xmlEscape(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == 0x9 || r == 0xA || r == 0xD || (r >= 0x20 && r <= 0xD7FF) || (r >= 0xE000 && r <= 0xFFFD) || r >= 0x10000 {
			return r
		}
		return -1
	}, s)
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}

func statusText(code int) string {
	switch code {
	case 200:
		return "OK"
	case 201:
		return "Created"
	case 204:
		return "No Content"
	case 403:
		return "Forbidden"
	case 404:
		return "Not Found"
	case 409:
		return "Conflict"
	case 412:
		return "Precondition Failed"
	case 424:
		return "Failed Dependency"
	case 500:
		return "Internal Server Error"
	case 507:
		return "Insufficient Storage"
	default:
		return "Unknown"
	}
}
