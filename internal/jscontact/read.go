package jscontact

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	govcard "github.com/emersion/go-vcard"
)

// FromVCard converts a vCard to a JSContact card. vCard properties without a JSContact
// mapping are left out (they stay in the stored vCard).
func FromVCard(card govcard.Card) Card {
	c := map[string]any{"@type": "Card", "version": "1.0"}
	v3 := isV3(card)

	if v := strings.TrimSpace(card.Value(govcard.FieldUID)); v != "" {
		c["uid"] = v
	}
	if v := strings.ToLower(strings.TrimSpace(card.Value(govcard.FieldKind))); v != "" {
		c["kind"] = v
	}
	if v := strings.TrimSpace(card.Value(govcard.FieldProductID)); v != "" {
		c["prodId"] = v
	}
	if t, ok := parseTimestamp(card.Value(govcard.FieldRevision)); ok {
		c["updated"] = t
	}
	if n := readName(card); n != nil {
		c["name"] = n
	}

	setMap(c, "nicknames", readNicknames(card))
	setMap(c, "organizations", readEach(card, govcard.FieldOrganization, func(f *govcard.Field) map[string]any {
		parts := splitStructured(f.Value)
		o := map[string]any{}
		if len(parts) > 0 && parts[0] != "" {
			o["name"] = parts[0]
		}
		var units []any
		for _, u := range parts[min(1, len(parts)):] {
			if u != "" {
				units = append(units, map[string]any{"name": u})
			}
		}
		if len(units) > 0 {
			o["units"] = units
		}
		if len(o) == 0 {
			return nil
		}
		return o
	}))
	titles := readEach(card, govcard.FieldTitle, func(f *govcard.Field) map[string]any {
		return textEntry("name", f.Value, nil) // kind defaults to "title"
	})
	for k, v := range readEach(card, govcard.FieldRole, func(f *govcard.Field) map[string]any {
		return textEntry("name", f.Value, map[string]any{"kind": "role"})
	}) {
		titles[k] = v
	}
	setMap(c, "titles", titles)
	setMap(c, "emails", readEach(card, govcard.FieldEmail, func(f *govcard.Field) map[string]any {
		e := textEntry("address", strings.TrimPrefix(strings.TrimSpace(f.Value), "mailto:"), nil)
		addCommon(e, f, v3)
		return e
	}))
	setMap(c, "phones", readEach(card, govcard.FieldTelephone, func(f *govcard.Field) map[string]any {
		p := textEntry("number", strings.TrimSpace(f.Value), nil)
		if p == nil {
			return nil
		}
		features := map[string]any{}
		for _, t := range lowerTypes(f) {
			if feat, ok := phoneFeatureOf[t]; ok {
				features[feat] = true
			}
		}
		if len(features) > 0 {
			p["features"] = features
		}
		addCommon(p, f, v3)
		return p
	}))
	setMap(c, "addresses", readEach(card, govcard.FieldAddress, func(f *govcard.Field) map[string]any {
		a := map[string]any{}
		var comps []any
		for i, part := range splitStructured(f.Value) {
			if part == "" || i >= len(adrKinds) {
				continue
			}
			comps = append(comps, map[string]any{"kind": adrKinds[i], "value": part})
		}
		if len(comps) > 0 {
			a["components"] = comps
		}
		if l := paramText(f, paramLabel); l != "" {
			a["full"] = l
		}
		if cc := f.Params.Get(paramCC); cc != "" {
			a["countryCode"] = cc
		}
		if len(a) == 0 {
			return nil
		}
		addCommon(a, f, v3)
		return a
	}))
	setMap(c, "links", readEach(card, govcard.FieldURL, func(f *govcard.Field) map[string]any {
		l := textEntry("uri", strings.TrimSpace(f.Value), nil)
		addCommon(l, f, v3)
		return l
	}))
	setMap(c, "onlineServices", readEach(card, govcard.FieldIMPP, func(f *govcard.Field) map[string]any {
		s := textEntry("uri", strings.TrimSpace(f.Value), nil)
		if s != nil {
			if st := f.Params.Get(paramServiceType); st != "" {
				s["service"] = st
			}
		}
		addCommon(s, f, v3)
		return s
	}))
	setMap(c, "notes", readEach(card, govcard.FieldNote, func(f *govcard.Field) map[string]any {
		return textEntry("note", f.Value, nil)
	}))
	anniv := map[string]any{}
	for name, kind := range annivKindOf {
		for k, v := range readEach(card, name, func(f *govcard.Field) map[string]any {
			d, ok := parseDate(f.Value)
			if !ok {
				return nil
			}
			return map[string]any{"kind": kind, "date": d}
		}) {
			anniv[k] = v
		}
	}
	setMap(c, "anniversaries", anniv)

	keywords := map[string]any{}
	for _, f := range card[govcard.FieldCategories] {
		for _, k := range strings.Split(f.Value, ",") {
			if k = strings.TrimSpace(k); k != "" {
				keywords[k] = true
			}
		}
	}
	setMap(c, "keywords", keywords)
	members := map[string]any{}
	for _, f := range card[govcard.FieldMember] {
		if m := strings.TrimSpace(f.Value); m != "" {
			members[m] = true
		}
	}
	setMap(c, "members", members)

	// JSContact properties without a vCard mapping, kept by Apply (RFC 9555 JSPROP).
	for _, f := range card[fieldJSProp] {
		ptr := strings.TrimPrefix(f.Params.Get(paramJSPtr), "/")
		if ptr == "" || strings.Contains(ptr, "/") || !storedAsJSProp(ptr) {
			continue
		}
		if _, set := c[ptr]; set {
			continue
		}
		var v any
		if json.Unmarshal([]byte(f.Value), &v) == nil {
			c[ptr] = v
		}
	}
	return Clone(c)
}

// storedAsJSProp reports whether a top-level JSContact property is kept in a JSPROP.
func storedAsJSProp(prop string) bool {
	_, isMapped := mapped[prop]
	return !isMapped && !fixedProps[prop] && prop != "id" && prop != "addressBookIds"
}

// readName builds name from N and FN.
func readName(card govcard.Card) map[string]any {
	n := map[string]any{}
	if f := card.Get(govcard.FieldName); f != nil {
		parts := splitStructured(f.Value)
		get := func(i int) string {
			if i < len(parts) {
				return strings.TrimSpace(parts[i])
			}
			return ""
		}
		var comps []any
		// N is surname;given;given2;title;credential[;surname2;generation] (RFC 9554 adds the last two).
		for _, ci := range []struct {
			kind string
			i    int
		}{{"title", 3}, {"given", 1}, {"given2", 2}, {"surname", 0}, {"surname2", 5}, {"generation", 6}, {"credential", 4}} {
			if v := get(ci.i); v != "" {
				comps = append(comps, map[string]any{"kind": ci.kind, "value": v})
			}
		}
		if len(comps) > 0 {
			n["components"] = comps
		}
	}
	if fn := strings.TrimSpace(card.PreferredValue(govcard.FieldFormattedName)); fn != "" {
		n["full"] = fn
	}
	if len(n) == 0 {
		return nil
	}
	return n
}

// readNicknames reads NICKNAME, a comma-separated list: the second and later names of one
// property get the property's id with ".2", ".3", ... appended.
func readNicknames(card govcard.Card) map[string]any {
	out := map[string]any{}
	for _, kf := range keyed(card, govcard.FieldNickname) {
		j := 0
		for _, n := range strings.Split(kf.field.Value, ",") {
			if n = strings.TrimSpace(n); n == "" {
				continue
			}
			j++
			key := kf.key
			if j > 1 {
				key += "." + strconv.Itoa(j)
			}
			out[key] = map[string]any{"name": n}
		}
	}
	return out
}

// readEach maps every field of a vCard property to a JSContact map entry, keyed by map id.
// A nil entry is left out.
func readEach(card govcard.Card, name string, conv func(*govcard.Field) map[string]any) map[string]any {
	out := map[string]any{}
	for _, kf := range keyed(card, name) {
		if e := conv(kf.field); e != nil {
			out[kf.key] = e
		}
	}
	return out
}

func setMap(c map[string]any, prop string, m map[string]any) {
	if len(m) > 0 {
		c[prop] = m
	}
}

// textEntry is {key: value, extra...}, or nil when value is blank.
func textEntry(key, value string, extra map[string]any) map[string]any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	e := map[string]any{key: value}
	for k, v := range extra {
		e[k] = v
	}
	return e
}

// addCommon adds contexts and pref from TYPE and PREF.
func addCommon(e map[string]any, f *govcard.Field, v3 bool) {
	if e == nil {
		return
	}
	ctx := map[string]any{}
	for _, t := range lowerTypes(f) {
		switch t {
		case "work":
			ctx["work"] = true
		case "home":
			ctx["private"] = true
		case "pref":
			e["pref"] = 1
		}
	}
	if len(ctx) > 0 {
		e["contexts"] = ctx
	}
	if !v3 {
		if p, err := strconv.Atoi(f.Params.Get(govcard.ParamPreferred)); err == nil && p >= 1 && p <= 100 {
			e["pref"] = p
		}
	}
}

// phoneFeatureOf maps TEL TYPE values to JSContact phone features.
var phoneFeatureOf = map[string]string{
	"voice": "voice", "cell": "mobile", "fax": "fax", "pager": "pager", "text": "text",
	"video": "video", "textphone": "textphone", "main-number": "main-number",
}

// adrKinds are the JSContact address component kinds of the seven ADR parts.
var adrKinds = []string{"postOfficeBox", "apartment", "name", "locality", "region", "postcode", "country"}

// annivKindOf maps vCard date properties to JSContact anniversary kinds.
var annivKindOf = map[string]string{
	govcard.FieldBirthday:    "birthday",
	govcard.FieldAnniversary: "wedding",
	fieldDeathDate:           "death",
}

// splitStructured splits a structured vCard value at unescaped semicolons.
func splitStructured(v string) []string {
	var parts []string
	var cur strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] == '\\' && i+1 < len(v) && v[i+1] == ';' {
			cur.WriteByte(';')
			i++
			continue
		}
		if v[i] == ';' {
			parts = append(parts, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(v[i])
	}
	return append(parts, cur.String())
}

// timestampLayouts are the date-time forms accepted in REV and in date properties.
var timestampLayouts = []string{
	"20060102T150405Z", "20060102T150405Z0700", "20060102T150405Z07", "20060102T150405",
	time.RFC3339, "2006-01-02T15:04:05Z0700", "2006-01-02T15:04:05",
}

// parseTimestamp reads a vCard timestamp as a JSContact UTCDateTime.
func parseTimestamp(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}
	for _, l := range timestampLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t.UTC().Format(time.RFC3339), true
		}
	}
	return "", false
}

// parseDate reads a vCard date or date-time (BDAY, ANNIVERSARY, DEATHDATE) as a JSContact
// PartialDate or Timestamp. Text values ("circa 1800") are not dates.
func parseDate(s string) (map[string]any, bool) {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "T") && !strings.HasPrefix(s, "T") {
		if ts, ok := parseTimestamp(s); ok {
			return map[string]any{"@type": "Timestamp", "utc": ts}, true
		}
		if i := strings.Index(s, "T"); i > 0 {
			s = s[:i] // a date-time with a local time: keep the date
		}
	}
	var y, m, d int
	num := func(v string) (int, bool) {
		for _, r := range v {
			if r < '0' || r > '9' {
				return 0, false
			}
		}
		n, err := strconv.Atoi(v)
		return n, err == nil
	}
	ok := true
	switch {
	case strings.HasPrefix(s, "---") && len(s) == 5: // ---DD
		d, ok = num(s[3:])
	case strings.HasPrefix(s, "--") && len(s) == 6: // --MMDD
		var ok2 bool
		m, ok = num(s[2:4])
		d, ok2 = num(s[4:])
		ok = ok && ok2
	case strings.HasPrefix(s, "--") && len(s) == 7 && s[4] == '-': // --MM-DD
		var ok2 bool
		m, ok = num(s[2:4])
		d, ok2 = num(s[5:])
		ok = ok && ok2
	case strings.HasPrefix(s, "--") && len(s) == 4: // --MM
		m, ok = num(s[2:])
	case len(s) == 8: // YYYYMMDD
		var ok2, ok3 bool
		y, ok = num(s[:4])
		m, ok2 = num(s[4:6])
		d, ok3 = num(s[6:])
		ok = ok && ok2 && ok3
	case len(s) == 10 && s[4] == '-' && s[7] == '-': // YYYY-MM-DD
		var ok2, ok3 bool
		y, ok = num(s[:4])
		m, ok2 = num(s[5:7])
		d, ok3 = num(s[8:])
		ok = ok && ok2 && ok3
	case len(s) == 7 && s[4] == '-': // YYYY-MM
		var ok2 bool
		y, ok = num(s[:4])
		m, ok2 = num(s[5:])
		ok = ok && ok2
	case len(s) == 4: // YYYY
		y, ok = num(s)
	default:
		return nil, false
	}
	if !ok || m > 12 || d > 31 || (y == 0 && m == 0 && d == 0) {
		return nil, false
	}
	out := map[string]any{"@type": "PartialDate"}
	if y > 0 {
		out["year"] = y
	}
	if m > 0 {
		out["month"] = m
	}
	if d > 0 {
		out["day"] = d
	}
	return out, true
}

// formatDate writes a JSContact PartialDate or Timestamp as a vCard date or date-time.
func formatDate(v any, v3 bool) (string, error) {
	obj, ok := v.(map[string]any)
	if !ok {
		return "", fmt.Errorf("date must be a PartialDate or Timestamp object")
	}
	if typ, _ := obj["@type"].(string); typ == "Timestamp" || obj["utc"] != nil {
		s, _ := obj["utc"].(string)
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return "", fmt.Errorf("date.utc must be an RFC 3339 date-time")
		}
		return t.UTC().Format("20060102T150405Z"), nil
	}
	part := func(k string, max int) (int, error) {
		raw, present := obj[k]
		if !present || raw == nil {
			return 0, nil
		}
		f, ok := raw.(float64)
		if !ok || f != float64(int(f)) || f < 1 || f > float64(max) {
			return 0, fmt.Errorf("date.%s must be an integer from 1 to %d", k, max)
		}
		return int(f), nil
	}
	y, err := part("year", 9999)
	if err != nil {
		return "", err
	}
	m, err := part("month", 12)
	if err != nil {
		return "", err
	}
	d, err := part("day", 31)
	if err != nil {
		return "", err
	}
	switch {
	case y > 0 && m > 0 && d > 0:
		if v3 {
			return fmt.Sprintf("%04d-%02d-%02d", y, m, d), nil
		}
		return fmt.Sprintf("%04d%02d%02d", y, m, d), nil
	case y > 0 && m > 0 && d == 0:
		return fmt.Sprintf("%04d-%02d", y, m), nil
	case y > 0 && m == 0 && d == 0:
		return fmt.Sprintf("%04d", y), nil
	case y == 0 && m > 0 && d > 0:
		return fmt.Sprintf("--%02d%02d", m, d), nil
	case y == 0 && m > 0:
		return fmt.Sprintf("--%02d", m), nil
	case y == 0 && m == 0 && d > 0:
		return fmt.Sprintf("---%02d", d), nil
	}
	return "", fmt.Errorf("date needs a year, month or day (a year with a day but no month cannot be written)")
}

// paramText reads a free-text parameter value. go-vcard splits parameter values at commas
// (escaped or not), so the parts are joined back.
func paramText(f *govcard.Field, name string) string {
	vals := f.Params[name]
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = strings.TrimSuffix(v, `\`)
	}
	return strings.Join(parts, ",")
}
