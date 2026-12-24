package jscontact

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	govcard "github.com/emersion/go-vcard"

	"github.com/enjoys-in/cal-dev/internal/vcard"
)

const sampleCard = "BEGIN:VCARD\r\n" +
	"VERSION:4.0\r\n" +
	"UID:urn:uuid:4fbe8971-0bc3-424c-9c26-36c3e1eff6b1\r\n" +
	"KIND:individual\r\n" +
	"FN:Dr. John Q. Public\r\n" +
	"N:Public;John;Quinlan;Dr.;Esq.\r\n" +
	"NICKNAME:Johnny,JQ\r\n" +
	"ORG:Example Corp;Sales;East\r\n" +
	"TITLE:Research Scientist\r\n" +
	"ROLE:Project Leader\r\n" +
	"EMAIL;TYPE=work;PREF=1:john@example.com\r\n" +
	"EMAIL;TYPE=home:jq@home.example\r\n" +
	"item1.EMAIL:other@example.org\r\n" +
	"item1.X-ABLABEL:School\r\n" +
	"TEL;VALUE=uri;TYPE=cell,voice;PREF=1:tel:+1-555-555-5555\r\n" +
	"TEL;TYPE=work,fax:+1 555 555 0000\r\n" +
	"ADR;TYPE=home;LABEL=\"1 Main St\\nSpringfield\":;Apt 4;1 Main St;Springfield;IL;62701;USA\r\n" +
	"URL;TYPE=work:https://example.com/john\r\n" +
	"IMPP;SERVICE-TYPE=XMPP:xmpp:john@example.com\r\n" +
	"NOTE:Met at the conference\r\n" +
	"BDAY:19850412\r\n" +
	"ANNIVERSARY:--0615\r\n" +
	"CATEGORIES:friends,work\r\n" +
	"REV:20240102T030405Z\r\n" +
	"PHOTO:https://example.com/photo.jpg\r\n" +
	"X-CUSTOM;X-PARAM=a:keep me\r\n" +
	"GENDER:M\r\n" +
	"END:VCARD\r\n"

func parse(t *testing.T, raw string) govcard.Card {
	t.Helper()
	card, _, err := vcard.Parse([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, raw)
	}
	return card
}

func encode(t *testing.T, card govcard.Card) string {
	t.Helper()
	b, err := vcard.Encode(card)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func get(t *testing.T, v any, path ...string) any {
	t.Helper()
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("%v: not an object at %q", path, p)
		}
		v = m[p]
	}
	return v
}

func TestFromVCard(t *testing.T) {
	js := FromVCard(parse(t, sampleCard))
	want := map[string]any{
		"@type":   "Card",
		"version": "1.0",
		"uid":     "urn:uuid:4fbe8971-0bc3-424c-9c26-36c3e1eff6b1",
		"kind":    "individual",
		"updated": "2024-01-02T03:04:05Z",
	}
	for k, v := range want {
		if js[k] != v {
			t.Errorf("%s = %v, want %v", k, js[k], v)
		}
	}
	if got := get(t, js, "name", "full"); got != "Dr. John Q. Public" {
		t.Errorf("name.full = %v", got)
	}
	comps, _ := get(t, js, "name", "components").([]any)
	var kinds []string
	for _, c := range comps {
		kinds = append(kinds, c.(map[string]any)["kind"].(string)+"="+c.(map[string]any)["value"].(string))
	}
	if got := strings.Join(kinds, ","); got != "title=Dr.,given=John,given2=Quinlan,surname=Public,credential=Esq." {
		t.Errorf("name components = %s", got)
	}
	if get(t, js, "nicknames", "n1", "name") != "Johnny" || get(t, js, "nicknames", "n1.2", "name") != "JQ" {
		t.Errorf("nicknames = %v", js["nicknames"])
	}
	if get(t, js, "organizations", "o1", "name") != "Example Corp" ||
		len(get(t, js, "organizations", "o1", "units").([]any)) != 2 {
		t.Errorf("organizations = %v", js["organizations"])
	}
	if get(t, js, "titles", "t1", "name") != "Research Scientist" || get(t, js, "titles", "r1", "kind") != "role" {
		t.Errorf("titles = %v", js["titles"])
	}
	if get(t, js, "emails", "e1", "address") != "john@example.com" || get(t, js, "emails", "e1", "pref") != float64(1) ||
		get(t, js, "emails", "e1", "contexts", "work") != true || get(t, js, "emails", "e2", "contexts", "private") != true ||
		get(t, js, "emails", "e3", "address") != "other@example.org" {
		t.Errorf("emails = %v", js["emails"])
	}
	if get(t, js, "phones", "p1", "number") != "tel:+1-555-555-5555" || get(t, js, "phones", "p1", "features", "mobile") != true ||
		get(t, js, "phones", "p2", "features", "fax") != true || get(t, js, "phones", "p2", "contexts", "work") != true {
		t.Errorf("phones = %v", js["phones"])
	}
	if get(t, js, "addresses", "a1", "full") != "1 Main St\nSpringfield" {
		t.Errorf("address full = %q", get(t, js, "addresses", "a1", "full"))
	}
	if n := len(get(t, js, "addresses", "a1", "components").([]any)); n != 6 {
		t.Errorf("address components = %d, want 6", n)
	}
	if get(t, js, "links", "l1", "uri") != "https://example.com/john" ||
		get(t, js, "onlineServices", "s1", "service") != "XMPP" || get(t, js, "notes", "c1", "note") != "Met at the conference" {
		t.Errorf("links/online/notes: %v %v %v", js["links"], js["onlineServices"], js["notes"])
	}
	bday := get(t, js, "anniversaries", "bday1").(map[string]any)
	if bday["kind"] != "birthday" || get(t, bday, "date", "year") != float64(1985) || get(t, bday, "date", "day") != float64(12) {
		t.Errorf("birthday = %v", bday)
	}
	if get(t, js, "anniversaries", "anniv1", "date", "month") != float64(6) || get(t, js, "anniversaries", "anniv1", "date", "year") != nil {
		t.Errorf("anniversary = %v", get(t, js, "anniversaries", "anniv1"))
	}
	if !reflect.DeepEqual(js["keywords"], map[string]any{"friends": true, "work": true}) {
		t.Errorf("keywords = %v", js["keywords"])
	}
}

// Changing a few JSContact properties rewrites only their vCard properties; everything
// JSContact does not cover stays as it was.
func TestApplyKeepsUnknownProperties(t *testing.T) {
	base := parse(t, sampleCard)
	old := FromVCard(base)
	next := Clone(old)
	next["emails"].(map[string]any)["e2"].(map[string]any)["address"] = "new@home.example"
	delete(next["phones"].(map[string]any), "p2")
	next["notes"] = map[string]any{"c1": map[string]any{"note": "Updated, with a comma"}}
	next["example.com:flag"] = map[string]any{"x": 1.0}

	out, err := Apply(base, old, next)
	if err != nil {
		t.Fatal(err)
	}
	raw := encode(t, out)
	card, info, err := vcard.Parse([]byte(raw))
	if err != nil {
		t.Fatalf("result does not parse: %v\n%s", err, raw)
	}
	for _, keep := range []string{"PHOTO:https://example.com/photo.jpg", "X-CUSTOM;X-PARAM=a:keep me", "GENDER:M",
		"item1.X-ABLABEL:School", "item1.EMAIL:other@example.org", "ROLE:Project Leader", "BDAY:19850412"} {
		if !strings.Contains(raw, keep) {
			t.Errorf("lost %q:\n%s", keep, raw)
		}
	}
	if !reflect.DeepEqual(info.Emails, []string{"john@example.com", "new@home.example", "other@example.org"}) {
		t.Errorf("emails = %v", info.Emails)
	}
	if len(card[govcard.FieldTelephone]) != 1 {
		t.Errorf("TEL count = %d, want 1:\n%s", len(card[govcard.FieldTelephone]), raw)
	}
	// e2 kept its TYPE=home.
	if f := card[govcard.FieldEmail][1]; f.Value != "new@home.example" || !f.Params.HasType("home") {
		t.Errorf("e2 = %+v", f)
	}

	// Read back: the edited values, the same map ids, and the unmapped property.
	again := FromVCard(card)
	if get(t, again, "emails", "e2", "address") != "new@home.example" || get(t, again, "emails", "e3", "address") != "other@example.org" {
		t.Errorf("emails after = %v", again["emails"])
	}
	if get(t, again, "notes", "c1", "note") != "Updated, with a comma" {
		t.Errorf("note after = %v", again["notes"])
	}
	if get(t, again, "example.com:flag", "x") != float64(1) {
		t.Errorf("JSPROP lost: %v\n%s", again["example.com:flag"], raw)
	}
	if _, ok := get(t, again, "phones").(map[string]any)["p2"]; ok {
		t.Errorf("p2 must be gone: %v", again["phones"])
	}
	// Nothing changed: reading again and applying again is stable.
	out2, err := Apply(card, again, Clone(again))
	if err != nil {
		t.Fatal(err)
	}
	if encode(t, out2) != raw {
		t.Errorf("an unchanged card must encode the same:\n%s\nvs\n%s", encode(t, out2), raw)
	}
}

// Deleting the first of several entries keeps the ids of the rest (via PROP-ID).
func TestApplyKeepsMapIDs(t *testing.T) {
	base := parse(t, sampleCard)
	old := FromVCard(base)
	next := Clone(old)
	delete(next["emails"].(map[string]any), "e1")
	next["emails"].(map[string]any)["work"] = map[string]any{"address": "w@example.com", "contexts": map[string]any{"work": true}}
	out, err := Apply(base, old, next)
	if err != nil {
		t.Fatal(err)
	}
	again := FromVCard(parse(t, encode(t, out)))
	emails := again["emails"].(map[string]any)
	if len(emails) != 3 || get(t, emails, "e2", "address") != "jq@home.example" || get(t, emails, "e3", "address") != "other@example.org" ||
		get(t, emails, "work", "address") != "w@example.com" {
		t.Errorf("emails = %v\n%s", emails, encode(t, out))
	}
}

func TestNewVCardFromJSContact(t *testing.T) {
	var js Card
	if err := json.Unmarshal([]byte(`{
		"@type": "Card", "version": "1.0", "uid": "urn:uuid:0b5c5d2e-1111-4222-8333-944455556666", "kind": "individual",
		"name": {"components": [{"kind": "given", "value": "Ada"}, {"kind": "surname", "value": "Lovelace"}]},
		"nicknames": {"k1": {"name": "Countess"}},
		"organizations": {"o1": {"name": "Analytical Engines", "units": [{"name": "Research"}]}},
		"titles": {"t1": {"name": "Mathematician"}},
		"emails": {"e1": {"address": "ada@example.com", "contexts": {"private": true}, "pref": 1}},
		"phones": {"p1": {"number": "+44 20 7946 0000", "features": {"mobile": true, "voice": true}, "contexts": {"work": true}}},
		"addresses": {"a1": {"components": [{"kind": "number", "value": "12"}, {"kind": "name", "value": "St James's Square"},
			{"kind": "locality", "value": "London"}, {"kind": "country", "value": "UK"}], "countryCode": "GB"}},
		"links": {"l1": {"uri": "https://example.com/ada"}},
		"onlineServices": {"s1": {"uri": "xmpp:ada@example.com", "service": "XMPP"}},
		"notes": {"n1": {"note": "First programmer"}},
		"anniversaries": {"b": {"kind": "birthday", "date": {"@type": "PartialDate", "year": 1815, "month": 12, "day": 10}}},
		"keywords": {"history": true},
		"updated": "2024-05-06T07:08:09Z"
	}`), &js); err != nil {
		t.Fatal(err)
	}
	card, err := NewVCard(js)
	if err != nil {
		t.Fatal(err)
	}
	raw := encode(t, card)
	_, info, err := vcard.Parse([]byte(raw))
	if err != nil {
		t.Fatalf("vcard.Parse rejects the result: %v\n%s", err, raw)
	}
	if info.UID != "urn:uuid:0b5c5d2e-1111-4222-8333-944455556666" || info.FullName != "Ada Lovelace" ||
		info.Organization != "Analytical Engines Research" || info.Emails[0] != "ada@example.com" {
		t.Errorf("info = %+v\n%s", info, raw)
	}
	for _, want := range []string{"VERSION:4.0", "N:Lovelace;Ada;;;", "FN:Ada Lovelace", "BDAY;PROP-ID=b:18151210", "REV:20240506T070809Z",
		"TEL;TYPE=cell;TYPE=voice;TYPE=work:+44 20 7946 0000", "EMAIL;PREF=1;TYPE=home:ada@example.com",
		"CATEGORIES:history", "ADR;CC=GB:;;12 St James's Square;London;;;UK", "IMPP;SERVICE-TYPE=XMPP:xmpp:ada@example.com",
		"NICKNAME;PROP-ID=k1:Countess", "NOTE;PROP-ID=n1:First programmer"} {
		if !strings.Contains(raw, want) {
			t.Errorf("missing %q in\n%s", want, raw)
		}
	}
	// And back: the same values and ids.
	back := FromVCard(parse(t, raw))
	for _, k := range []string{"uid", "kind", "nicknames", "titles", "emails", "phones", "links", "onlineServices", "notes",
		"anniversaries", "keywords", "updated", "organizations"} {
		if !equalJSON(back[k], js[k]) {
			t.Errorf("%s: got %v, want %v", k, normalize(back[k]), normalize(js[k]))
		}
	}
}

func TestApplyRejectsBadValues(t *testing.T) {
	for name, js := range map[string]Card{
		"@type":         {"@type": "Group", "uid": "x"},
		"emails":        {"uid": "x", "emails": map[string]any{"e1": map[string]any{"address": 5.0}}},
		"phones":        {"uid": "x", "phones": "nope"},
		"anniversaries": {"uid": "x", "anniversaries": map[string]any{"a": map[string]any{"kind": "birthday", "date": map[string]any{"month": 13.0}}}},
		"kind":          {"uid": "x", "kind": "robot"},
		"pref":          {"uid": "x", "emails": map[string]any{"e1": map[string]any{"address": "a@b", "pref": 0.0}}},
	} {
		_, err := NewVCard(js)
		pe, ok := err.(*PropError)
		if !ok {
			t.Errorf("%s: err = %v, want *PropError", name, err)
			continue
		}
		want := name
		if name == "pref" {
			want = "emails"
		}
		if pe.Prop != want {
			t.Errorf("%s: Prop = %q", name, pe.Prop)
		}
	}
}

func TestVCard3PrefAndDates(t *testing.T) {
	raw := "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:v3\r\nFN:Old Card\r\nEMAIL;TYPE=INTERNET,WORK,pref:old@example.com\r\nBDAY:1970-01-02\r\nEND:VCARD\r\n"
	base := parse(t, raw)
	js := FromVCard(base)
	if get(t, js, "emails", "e1", "pref") != float64(1) || get(t, js, "emails", "e1", "contexts", "work") != true {
		t.Fatalf("emails = %v", js["emails"])
	}
	next := Clone(js)
	next["emails"].(map[string]any)["e1"].(map[string]any)["address"] = "new@example.com"
	next["anniversaries"].(map[string]any)["bday1"].(map[string]any)["date"].(map[string]any)["day"] = 3.0
	out, err := Apply(base, js, next)
	if err != nil {
		t.Fatal(err)
	}
	s := encode(t, out)
	if !strings.Contains(s, "VERSION:3.0") || !strings.Contains(s, "BDAY:1970-01-03") ||
		!strings.Contains(strings.ToLower(s), "email;type=internet;type=work;type=pref:new@example.com") {
		t.Errorf("v3 output:\n%s", s)
	}
}

func TestParseDate(t *testing.T) {
	for in, want := range map[string]string{
		"19850412":         `{"@type":"PartialDate","day":12,"month":4,"year":1985}`,
		"1985-04-12":       `{"@type":"PartialDate","day":12,"month":4,"year":1985}`,
		"--0412":           `{"@type":"PartialDate","day":12,"month":4}`,
		"1985":             `{"@type":"PartialDate","year":1985}`,
		"1985-04":          `{"@type":"PartialDate","month":4,"year":1985}`,
		"19850412T103000Z": `{"@type":"Timestamp","utc":"1985-04-12T10:30:00Z"}`,
	} {
		d, ok := parseDate(in)
		b, _ := json.Marshal(d)
		if !ok || string(b) != want {
			t.Errorf("parseDate(%q) = %s %v, want %s", in, b, ok, want)
		}
	}
	if _, ok := parseDate("circa 1800"); ok {
		t.Error("text is not a date")
	}
}
