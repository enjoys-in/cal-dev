// Package jscontact converts between vCard (RFC 6350), the format CalDev stores contacts in,
// and JSContact cards (RFC 9553), the format JMAP Contacts (RFC 9610) speaks, following the
// mapping of RFC 9555.
//
// A JSContact card is handled as a generic JSON object (map[string]any, as encoding/json
// decodes it), so JMAP patches can be applied to it directly. FromVCard reads a card; Apply
// writes the properties a client changed back into the stored vCard and leaves every other
// vCard property — including ones JSContact has no mapping for — exactly as it was.
//
// Map ids (the keys of emails, phones, ...) are kept in the vCard PROP-ID parameter
// (RFC 9555 §3.3.1) when they differ from the positional default ("e1", "e2", ... for the
// first, second EMAIL). JSContact properties without a vCard mapping are kept in JSPROP
// properties (RFC 9555 §3.2.1).
package jscontact

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	govcard "github.com/emersion/go-vcard"
)

// Card is a JSContact card as a JSON object.
type Card = map[string]any

// PropError is a JSContact property value that cannot be written as vCard.
type PropError struct {
	Prop string // top-level JSContact property
	Msg  string
}

func (e *PropError) Error() string { return e.Prop + ": " + e.Msg }

func propErr(prop, format string, a ...any) error {
	return &PropError{Prop: prop, Msg: fmt.Sprintf(format, a...)}
}

// vCard parameters and properties used by the mapping that go-vcard has no constant for.
const (
	paramPropID      = "PROP-ID"
	paramLabel       = "LABEL"
	paramCC          = "CC"
	paramServiceType = "SERVICE-TYPE"
	paramJSPtr       = "JSPTR"
	fieldJSProp      = "JSPROP"
	fieldDeathDate   = "DEATHDATE"
)

// mapped lists the top-level JSContact properties that have a vCard mapping, with the vCard
// properties each one owns. Every other property except the fixed ones (see fixedProps) is
// stored in a JSPROP.
var mapped = map[string][]string{
	"uid":            {govcard.FieldUID},
	"kind":           {govcard.FieldKind},
	"prodId":         {govcard.FieldProductID},
	"updated":        {govcard.FieldRevision},
	"name":           {govcard.FieldName, govcard.FieldFormattedName},
	"nicknames":      {govcard.FieldNickname},
	"organizations":  {govcard.FieldOrganization},
	"titles":         {govcard.FieldTitle, govcard.FieldRole},
	"emails":         {govcard.FieldEmail},
	"phones":         {govcard.FieldTelephone},
	"addresses":      {govcard.FieldAddress},
	"links":          {govcard.FieldURL},
	"onlineServices": {govcard.FieldIMPP},
	"notes":          {govcard.FieldNote},
	"anniversaries":  {govcard.FieldBirthday, govcard.FieldAnniversary, fieldDeathDate},
	"keywords":       {govcard.FieldCategories},
	"members":        {govcard.FieldMember},
}

// fixedProps are JSContact properties that are never stored: their value is fixed.
var fixedProps = map[string]bool{"@type": true, "version": true}

// Positional map id prefixes, per vCard property.
var idPrefix = map[string]string{
	govcard.FieldNickname:     "n",
	govcard.FieldOrganization: "o",
	govcard.FieldTitle:        "t",
	govcard.FieldRole:         "r",
	govcard.FieldEmail:        "e",
	govcard.FieldTelephone:    "p",
	govcard.FieldAddress:      "a",
	govcard.FieldURL:          "l",
	govcard.FieldIMPP:         "s",
	govcard.FieldNote:         "c",
	govcard.FieldBirthday:     "bday",
	govcard.FieldAnniversary:  "anniv",
	fieldDeathDate:            "death",
}

// keyedField is a vCard field with its JSContact map id.
type keyedField struct {
	key   string
	field *govcard.Field
}

// keyed returns the fields of a vCard property with their map ids: the PROP-ID parameter, or
// the positional default (prefix + 1-based index) when it is absent or already taken.
func keyed(card govcard.Card, name string) []keyedField {
	fields := card[name]
	out := make([]keyedField, 0, len(fields))
	owner := map[string]int{} // PROP-ID -> index of the first field that has it
	for i, f := range fields {
		if id := f.Params.Get(paramPropID); id != "" {
			if _, dup := owner[id]; !dup {
				owner[id] = i
			}
		}
	}
	used := map[string]bool{}
	for id := range owner {
		used[id] = true
	}
	for i, f := range fields {
		key := f.Params.Get(paramPropID)
		if j, ok := owner[key]; key == "" || !ok || j != i {
			key = idPrefix[name] + strconv.Itoa(i+1)
			for used[key] {
				key += "x"
			}
			used[key] = true
		}
		out = append(out, keyedField{key, f})
	}
	return out
}

// sortedKeys returns map keys in natural order ("e2" before "e10").
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return naturalLess(keys[i], keys[j]) })
	return keys
}

func naturalLess(a, b string) bool {
	pa, na := splitNum(a)
	pb, nb := splitNum(b)
	if pa != pb || na < 0 || nb < 0 {
		return a < b
	}
	return na < nb
}

// splitNum splits "e12" into ("e", 12); n is -1 without a numeric suffix.
func splitNum(s string) (string, int) {
	i := len(s)
	for i > 0 && s[i-1] >= '0' && s[i-1] <= '9' {
		i--
	}
	if i == len(s) {
		return s, -1
	}
	n, err := strconv.Atoi(s[i:])
	if err != nil {
		return s, -1
	}
	return s[:i], n
}

// normalize round-trips v through JSON, so it compares equal to decoded client input.
func normalize(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

// Clone returns a deep copy of a card.
func Clone(c Card) Card {
	out, _ := normalize(c).(map[string]any)
	if out == nil {
		out = Card{}
	}
	return out
}

// isV3 reports whether a card is vCard 3.0 (pref is then TYPE=pref, not PREF=n).
func isV3(card govcard.Card) bool { return card.Value(govcard.FieldVersion) == "3.0" }

// lowerTypes returns the TYPE values of a field, lower case.
func lowerTypes(f *govcard.Field) []string {
	var out []string
	for _, t := range f.Params[govcard.ParamType] {
		for _, p := range strings.Split(t, ",") {
			if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// cloneField copies a field and its parameters.
func cloneField(f *govcard.Field) *govcard.Field {
	out := &govcard.Field{Value: f.Value, Group: f.Group}
	if f.Params != nil {
		out.Params = govcard.Params{}
		for k, v := range f.Params {
			out.Params[k] = append([]string(nil), v...)
		}
	}
	return out
}

// CloneVCard copies a vCard deeply.
func CloneVCard(card govcard.Card) govcard.Card {
	out := govcard.Card{}
	for k, fields := range card {
		for _, f := range fields {
			out[k] = append(out[k], cloneField(f))
		}
	}
	return out
}
