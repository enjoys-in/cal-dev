package jscontact

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	govcard "github.com/emersion/go-vcard"

	"github.com/enjoys-in/cal-dev/internal/vcard"
)

// NewVCard converts a JSContact card to a new vCard 4.0 (for a contact created over JMAP).
func NewVCard(js Card) (govcard.Card, error) {
	return Apply(nil, nil, js)
}

// Apply writes a JSContact card into a copy of base, the stored vCard that oldJS was read
// from (FromVCard(base)). Only the vCard properties of JSContact properties that differ
// between oldJS and newJS are rewritten; every other property of base is kept as it was. When
// a changed entry keeps its map id, its vCard property keeps its group and the parameters the
// mapping does not use. A nil base starts a new vCard 4.0.
func Apply(base govcard.Card, oldJS, newJS Card) (govcard.Card, error) {
	if typ, present := newJS["@type"]; present && typ != "Card" {
		return nil, propErr("@type", `must be "Card"`)
	}
	var out govcard.Card
	if base == nil {
		base = govcard.Card{}
		out = govcard.Card{}
		out.SetValue(govcard.FieldVersion, "4.0")
	} else {
		out = CloneVCard(base)
	}
	w := &writer{orig: base, out: out, v3: isV3(out)}

	props := make([]string, 0, len(mapped))
	for p := range mapped {
		props = append(props, p)
	}
	sort.Strings(props)
	for _, prop := range props {
		nv, present := newJS[prop]
		if equalJSON(oldJS[prop], nv) {
			continue
		}
		for _, name := range mapped[prop] {
			delete(out, name)
		}
		if !present || nv == nil {
			continue
		}
		if err := writers[prop](w, prop, nv); err != nil {
			return nil, err
		}
	}
	if err := w.jsProps(oldJS, newJS); err != nil {
		return nil, err
	}
	if len(out[govcard.FieldFormattedName]) == 0 { // FN is required in vCard 4.0
		out.SetValue(govcard.FieldFormattedName, vcard.Extract(out).FullName)
	}
	quoteParams(out)
	return out, nil
}

// writer holds the cards Apply works on.
type writer struct {
	orig govcard.Card // the stored card, to reuse fields by map id
	out  govcard.Card
	v3   bool
}

var writers = map[string]func(w *writer, prop string, v any) error{
	"uid":            (*writer).uid,
	"kind":           (*writer).kind,
	"prodId":         (*writer).prodID,
	"updated":        (*writer).updated,
	"name":           (*writer).name,
	"nicknames":      (*writer).nicknames,
	"organizations":  (*writer).organizations,
	"titles":         (*writer).titles,
	"emails":         (*writer).emails,
	"phones":         (*writer).phones,
	"addresses":      (*writer).addresses,
	"links":          (*writer).links,
	"onlineServices": (*writer).onlineServices,
	"notes":          (*writer).notes,
	"anniversaries":  (*writer).anniversaries,
	"keywords":       (*writer).keywords,
	"members":        (*writer).members,
}

func equalJSON(a, b any) bool { return reflect.DeepEqual(normalize(a), normalize(b)) }

func str(prop string, v any) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", propErr(prop, "must be a string")
	}
	return s, nil
}

func (w *writer) uid(prop string, v any) error {
	s, err := str(prop, v)
	if err != nil || strings.TrimSpace(s) == "" {
		return propErr(prop, "must be a non-empty string")
	}
	w.out.SetValue(govcard.FieldUID, s)
	return nil
}

var cardKinds = map[string]bool{"individual": true, "group": true, "org": true, "location": true, "device": true, "application": true}

func (w *writer) kind(prop string, v any) error {
	s, err := str(prop, v)
	if err != nil {
		return err
	}
	s = strings.ToLower(s)
	if !cardKinds[s] {
		return propErr(prop, "must be individual, group, org, location, device or application")
	}
	w.out.SetValue(govcard.FieldKind, s)
	return nil
}

func (w *writer) prodID(prop string, v any) error {
	s, err := str(prop, v)
	if err != nil {
		return err
	}
	w.out.SetValue(govcard.FieldProductID, s)
	return nil
}

func (w *writer) updated(prop string, v any) error {
	s, err := str(prop, v)
	if err != nil {
		return err
	}
	t, perr := time.Parse(time.RFC3339, s)
	if perr != nil {
		return propErr(prop, "must be an RFC 3339 UTC date-time")
	}
	w.out.SetValue(govcard.FieldRevision, t.UTC().Format("20060102T150405Z"))
	return nil
}

// name writes N (from components) and FN (full, else the components joined).
func (w *writer) name(prop string, v any) error {
	obj, ok := v.(map[string]any)
	if !ok {
		return propErr(prop, "must be a Name object")
	}
	var parts [7][]string // surname;given;given2;title;credential;surname2;generation
	idx := map[string]int{"surname": 0, "given": 1, "given2": 2, "title": 3, "credential": 4, "surname2": 5, "generation": 6}
	var display []string
	if raw, present := obj["components"]; present && raw != nil {
		list, ok := raw.([]any)
		if !ok {
			return propErr(prop, "components must be an array")
		}
		for _, item := range list {
			comp, ok := item.(map[string]any)
			if !ok {
				return propErr(prop, "each component must be a NameComponent object")
			}
			kind, _ := comp["kind"].(string)
			value, ok := comp["value"].(string)
			if !ok {
				return propErr(prop, "each component needs a string value")
			}
			i, known := idx[kind]
			if !known {
				if kind == "separator" {
					continue
				}
				return propErr(prop, "unknown name component kind %q", kind)
			}
			if value = strings.TrimSpace(value); value != "" {
				parts[i] = append(parts[i], value)
				display = append(display, value)
			}
		}
	}
	n := 5
	if len(parts[5]) > 0 || len(parts[6]) > 0 {
		n = 7
	}
	if len(display) > 0 {
		vals := make([]string, n)
		for i := 0; i < n; i++ {
			vals[i] = component(strings.Join(parts[i], " "))
		}
		f := w.reuse(govcard.FieldName, "", nil)
		f.Value = strings.Join(vals, ";")
		w.out.Add(govcard.FieldName, f)
	}
	full := ""
	if raw, present := obj["full"]; present && raw != nil {
		s, ok := raw.(string)
		if !ok {
			return propErr(prop, "full must be a string")
		}
		full = strings.TrimSpace(s)
	}
	if full == "" {
		// Western order for a display name: title given given2 surname surname2 generation credential.
		var order []string
		for _, i := range []int{3, 1, 2, 0, 5, 6, 4} {
			order = append(order, parts[i]...)
		}
		full = strings.Join(order, " ")
	}
	if full != "" {
		f := w.reuse(govcard.FieldFormattedName, "", nil)
		f.Value = full
		w.out.Add(govcard.FieldFormattedName, f)
	}
	return nil
}

// component makes a value safe as one part of a structured vCard value (go-vcard does not
// escape semicolons).
func component(s string) string { return strings.ReplaceAll(s, ";", ",") }

func (w *writer) nicknames(prop string, v any) error {
	return w.eachEntry(prop, v, func(key string, e map[string]any) error {
		name, ok := e["name"].(string)
		if !ok || strings.TrimSpace(name) == "" {
			return propErr(prop, "%s: name must be a non-empty string", key)
		}
		w.add(govcard.FieldNickname, key, &govcard.Field{Value: name, Params: govcard.Params{}})
		return nil
	})
}

func (w *writer) organizations(prop string, v any) error {
	return w.eachEntry(prop, v, func(key string, e map[string]any) error {
		name, _ := e["name"].(string)
		vals := []string{component(name)}
		if raw, present := e["units"]; present && raw != nil {
			units, ok := raw.([]any)
			if !ok {
				return propErr(prop, "%s: units must be an array", key)
			}
			for _, u := range units {
				um, _ := u.(map[string]any)
				un, ok := um["name"].(string)
				if !ok {
					return propErr(prop, "%s: each unit needs a name", key)
				}
				vals = append(vals, component(un))
			}
		}
		if strings.TrimSpace(strings.Join(vals, "")) == "" {
			return propErr(prop, "%s: needs a name or units", key)
		}
		f := w.reuse(govcard.FieldOrganization, key, nil)
		f.Value = strings.Join(vals, ";")
		w.add(govcard.FieldOrganization, key, f)
		return nil
	})
}

func (w *writer) titles(prop string, v any) error {
	return w.eachEntry(prop, v, func(key string, e map[string]any) error {
		name, ok := e["name"].(string)
		if !ok || strings.TrimSpace(name) == "" {
			return propErr(prop, "%s: name must be a non-empty string", key)
		}
		field := govcard.FieldTitle
		if kind, _ := e["kind"].(string); kind == "role" {
			field = govcard.FieldRole
		}
		f := w.reuse(field, key, nil)
		f.Value = name
		w.add(field, key, f)
		return nil
	})
}

func (w *writer) emails(prop string, v any) error {
	return w.eachEntry(prop, v, func(key string, e map[string]any) error {
		addr, ok := e["address"].(string)
		if !ok || strings.TrimSpace(addr) == "" {
			return propErr(prop, "%s: address must be a non-empty string", key)
		}
		f := w.reuse(govcard.FieldEmail, key, contextTypes)
		f.Value = strings.TrimSpace(addr)
		if err := w.common(prop, key, f, e, nil); err != nil {
			return err
		}
		w.add(govcard.FieldEmail, key, f)
		return nil
	})
}

// phoneTypes are the TEL TYPE values the mapping manages.
var phoneTypes = map[string]bool{"work": true, "home": true, "pref": true, "voice": true, "cell": true, "fax": true,
	"pager": true, "text": true, "video": true, "textphone": true, "main-number": true}

func (w *writer) phones(prop string, v any) error {
	return w.eachEntry(prop, v, func(key string, e map[string]any) error {
		num, ok := e["number"].(string)
		if !ok || strings.TrimSpace(num) == "" {
			return propErr(prop, "%s: number must be a non-empty string", key)
		}
		f := w.reuse(govcard.FieldTelephone, key, phoneTypes)
		f.Value = strings.TrimSpace(num)
		delete(f.Params, govcard.ParamValue)
		if !w.v3 && (strings.HasPrefix(f.Value, "tel:") || strings.HasPrefix(f.Value, "sip:")) {
			f.Params.Set(govcard.ParamValue, "uri")
		}
		var types []string
		if raw, present := e["features"]; present && raw != nil {
			feats, ok := raw.(map[string]any)
			if !ok {
				return propErr(prop, "%s: features must be an object", key)
			}
			for _, feat := range sortedKeys(feats) {
				if feats[feat] != true {
					continue
				}
				t := feat
				if feat == "mobile" {
					t = "cell"
				}
				if phoneTypes[t] {
					types = append(types, t)
				}
			}
		}
		if err := w.common(prop, key, f, e, types); err != nil {
			return err
		}
		w.add(govcard.FieldTelephone, key, f)
		return nil
	})
}

// adrPart maps JSContact address component kinds to ADR parts (see adrKinds).
var adrPart = map[string]int{
	"postOfficeBox": 0, "apartment": 1, "room": 1, "floor": 1, "building": 1,
	"name": 2, "number": 2, "block": 2, "direction": 2, "landmark": 2,
	"locality": 3, "district": 3, "subdistrict": 3, "region": 4, "postcode": 5, "country": 6,
}

func (w *writer) addresses(prop string, v any) error {
	return w.eachEntry(prop, v, func(key string, e map[string]any) error {
		var parts [7][]string
		if raw, present := e["components"]; present && raw != nil {
			list, ok := raw.([]any)
			if !ok {
				return propErr(prop, "%s: components must be an array", key)
			}
			for _, item := range list {
				comp, _ := item.(map[string]any)
				kind, _ := comp["kind"].(string)
				value, ok := comp["value"].(string)
				if !ok {
					return propErr(prop, "%s: each component needs a string value", key)
				}
				if kind == "separator" || strings.TrimSpace(value) == "" {
					continue
				}
				i, known := adrPart[kind]
				if !known {
					i = 2
				}
				parts[i] = append(parts[i], strings.TrimSpace(value))
			}
		}
		f := w.reuse(govcard.FieldAddress, key, contextTypes)
		delete(f.Params, paramLabel)
		delete(f.Params, paramCC)
		vals := make([]string, 7)
		for i := range parts {
			vals[i] = component(strings.Join(parts[i], " "))
		}
		f.Value = strings.Join(vals, ";")
		full, _ := e["full"].(string)
		if full != "" {
			f.Params.Set(paramLabel, full)
		}
		if cc, _ := e["countryCode"].(string); cc != "" {
			f.Params.Set(paramCC, cc)
		}
		if full == "" && strings.Trim(f.Value, ";") == "" {
			return propErr(prop, "%s: needs components or full", key)
		}
		if err := w.common(prop, key, f, e, nil); err != nil {
			return err
		}
		w.add(govcard.FieldAddress, key, f)
		return nil
	})
}

func (w *writer) links(prop string, v any) error {
	return w.eachEntry(prop, v, func(key string, e map[string]any) error {
		uri, ok := e["uri"].(string)
		if !ok || strings.TrimSpace(uri) == "" {
			return propErr(prop, "%s: uri must be a non-empty string", key)
		}
		f := w.reuse(govcard.FieldURL, key, contextTypes)
		f.Value = strings.TrimSpace(uri)
		if err := w.common(prop, key, f, e, nil); err != nil {
			return err
		}
		w.add(govcard.FieldURL, key, f)
		return nil
	})
}

func (w *writer) onlineServices(prop string, v any) error {
	return w.eachEntry(prop, v, func(key string, e map[string]any) error {
		uri, _ := e["uri"].(string)
		if strings.TrimSpace(uri) == "" {
			uri, _ = e["user"].(string)
		}
		if strings.TrimSpace(uri) == "" {
			return propErr(prop, "%s: needs a uri or user", key)
		}
		f := w.reuse(govcard.FieldIMPP, key, contextTypes)
		delete(f.Params, paramServiceType)
		f.Value = strings.TrimSpace(uri)
		if s, _ := e["service"].(string); s != "" {
			f.Params.Set(paramServiceType, s)
		}
		if err := w.common(prop, key, f, e, nil); err != nil {
			return err
		}
		w.add(govcard.FieldIMPP, key, f)
		return nil
	})
}

func (w *writer) notes(prop string, v any) error {
	return w.eachEntry(prop, v, func(key string, e map[string]any) error {
		note, ok := e["note"].(string)
		if !ok || note == "" {
			return propErr(prop, "%s: note must be a non-empty string", key)
		}
		f := w.reuse(govcard.FieldNote, key, nil)
		f.Value = note
		w.add(govcard.FieldNote, key, f)
		return nil
	})
}

var annivField = map[string]string{"birthday": govcard.FieldBirthday, "wedding": govcard.FieldAnniversary, "death": fieldDeathDate}

func (w *writer) anniversaries(prop string, v any) error {
	return w.eachEntry(prop, v, func(key string, e map[string]any) error {
		kind, _ := e["kind"].(string)
		field, ok := annivField[kind]
		if !ok {
			return propErr(prop, "%s: kind must be birthday, wedding or death", key)
		}
		d, err := formatDate(e["date"], w.v3)
		if err != nil {
			return propErr(prop, "%s: %v", key, err)
		}
		f := w.reuse(field, key, nil)
		delete(f.Params, govcard.ParamValue)
		if strings.Contains(d, "T") && !w.v3 {
			f.Params.Set(govcard.ParamValue, "date-time")
		}
		f.Value = d
		w.add(field, key, f)
		return nil
	})
}

func (w *writer) keywords(prop string, v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return propErr(prop, "must be an object of keyword: true")
	}
	for _, k := range sortedKeys(m) {
		if m[k] != true {
			return propErr(prop, "values must be true")
		}
		w.out.Add(govcard.FieldCategories, &govcard.Field{Value: k})
	}
	return nil
}

func (w *writer) members(prop string, v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return propErr(prop, "must be an object of uid: true")
	}
	for _, k := range sortedKeys(m) {
		if m[k] != true {
			return propErr(prop, "values must be true")
		}
		w.out.Add(govcard.FieldMember, &govcard.Field{Value: k})
	}
	return nil
}

// jsProps rewrites the JSPROP properties when a JSContact property without a vCard mapping
// changed.
func (w *writer) jsProps(oldJS, newJS Card) error {
	changed := false
	var keep []string
	for k := range newJS {
		if storedAsJSProp(k) {
			keep = append(keep, k)
			if !equalJSON(oldJS[k], newJS[k]) {
				changed = true
			}
		}
	}
	for k := range oldJS {
		if _, still := newJS[k]; storedAsJSProp(k) && !still {
			changed = true
		}
	}
	if !changed {
		return nil
	}
	var others []*govcard.Field // JSPROPs for nested pointers, which are not ours to manage
	for _, f := range w.out[fieldJSProp] {
		ptr := strings.TrimPrefix(f.Params.Get(paramJSPtr), "/")
		if ptr == "" || strings.Contains(ptr, "/") || !storedAsJSProp(ptr) {
			others = append(others, f)
		}
	}
	delete(w.out, fieldJSProp)
	w.out[fieldJSProp] = others
	sort.Strings(keep)
	for _, k := range keep {
		if newJS[k] == nil {
			continue
		}
		if strings.ContainsAny(k, `",`) || strings.TrimSpace(k) == "" {
			return propErr(k, "property names with quotes or commas cannot be stored")
		}
		b, err := json.Marshal(newJS[k])
		if err != nil {
			return propErr(k, "cannot be encoded")
		}
		w.out.Add(fieldJSProp, &govcard.Field{Value: string(b), Params: govcard.Params{paramJSPtr: {k}}})
	}
	if len(w.out[fieldJSProp]) == 0 {
		delete(w.out, fieldJSProp)
	}
	return nil
}

// ---- helpers ------------------------------------------------------------------------------

// contextTypes are the TYPE values contexts and pref manage.
var contextTypes = map[string]bool{"work": true, "home": true, "pref": true}

// eachEntry calls fn for every entry of a JSContact map (an object of objects), in key order.
func (w *writer) eachEntry(prop string, v any, fn func(key string, e map[string]any) error) error {
	m, ok := v.(map[string]any)
	if !ok {
		return propErr(prop, "must be an object")
	}
	for _, key := range sortedKeys(m) {
		e, ok := m[key].(map[string]any)
		if !ok {
			return propErr(prop, "%s must be an object", key)
		}
		if err := fn(key, e); err != nil {
			return err
		}
	}
	return nil
}

// reuse returns the field to write for a map entry: a copy of the stored field with the same
// map id (keeping its group and the parameters the mapping does not manage) or a new one.
// managedTypes are the TYPE values the writer sets itself. key "" reuses the first field.
func (w *writer) reuse(name, key string, managedTypes map[string]bool) *govcard.Field {
	var src *govcard.Field
	if key == "" {
		src = w.orig.Get(name)
	} else {
		for _, kf := range keyed(w.orig, name) {
			if kf.key == key {
				src = kf.field
				break
			}
		}
	}
	if src == nil {
		return &govcard.Field{Params: govcard.Params{}}
	}
	f := cloneField(src)
	if f.Params == nil {
		f.Params = govcard.Params{}
	}
	delete(f.Params, paramPropID)
	delete(f.Params, govcard.ParamPreferred)
	var types []string
	for _, t := range lowerTypes(f) {
		if !managedTypes[t] && t != "pref" {
			types = append(types, t)
		}
	}
	delete(f.Params, govcard.ParamType)
	if len(types) > 0 {
		f.Params[govcard.ParamType] = types
	}
	return f
}

// common sets TYPE (extra types plus contexts) and pref on f.
func (w *writer) common(prop, key string, f *govcard.Field, e map[string]any, types []string) error {
	if raw, present := e["contexts"]; present && raw != nil {
		ctx, ok := raw.(map[string]any)
		if !ok {
			return propErr(prop, "%s: contexts must be an object", key)
		}
		if ctx["work"] == true {
			types = append(types, "work")
		}
		if ctx["private"] == true {
			types = append(types, "home")
		}
	}
	if raw, present := e["pref"]; present && raw != nil {
		p, ok := raw.(float64)
		if !ok || p != float64(int(p)) || p < 1 || p > 100 {
			return propErr(prop, "%s: pref must be an integer from 1 to 100", key)
		}
		if w.v3 {
			types = append(types, "pref")
		} else {
			f.Params.Set(govcard.ParamPreferred, strconv.Itoa(int(p)))
		}
	}
	for _, t := range types {
		f.Params.Add(govcard.ParamType, t)
	}
	return nil
}

// add appends f to the card, with PROP-ID set when key is not the id its position gives.
func (w *writer) add(name, key string, f *govcard.Field) {
	if f.Params == nil {
		f.Params = govcard.Params{}
	}
	if key != idPrefix[name]+strconv.Itoa(len(w.out[name])+1) {
		f.Params.Set(paramPropID, key)
	} else {
		delete(f.Params, paramPropID)
	}
	if len(f.Params) == 0 {
		f.Params = nil
	}
	w.out.Add(name, f)
}

// quoteParams quotes parameter values that contain ':' or ';' (go-vcard writes them bare,
// which would end the parameter list early). go-vcard reads the quotes back off.
func quoteParams(card govcard.Card) {
	for _, fields := range card {
		for _, f := range fields {
			for k, vals := range f.Params {
				for i, v := range vals {
					if !strings.ContainsAny(v, ":;") || strings.HasPrefix(v, `"`) {
						continue
					}
					if strings.Contains(v, ",") {
						// go-vcard escapes the comma, and a quoted "\," does not parse: drop the delimiters instead.
						vals[i] = strings.NewReplacer(":", " ", ";", " ").Replace(v)
						continue
					}
					vals[i] = `"` + strings.ReplaceAll(v, `"`, `'`) + `"`
				}
				f.Params[k] = vals
			}
		}
	}
}

// String renders a card for error messages and tests.
func String(card govcard.Card) string {
	b, err := vcard.Encode(card)
	if err != nil {
		return fmt.Sprintf("<invalid vCard: %v>", err)
	}
	return string(b)
}
