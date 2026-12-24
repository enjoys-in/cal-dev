package jmap

import (
	"encoding/json"
	"testing"

	"github.com/enjoys-in/cal-dev/internal/models"
)

func TestApplyPatch(t *testing.T) {
	var obj map[string]interface{}
	_ = json.Unmarshal([]byte(`{"name":{"full":"A","components":[]},"emails":{"e1":{"address":"a@x"},"e2":{"address":"b@x"}},"a~b":{"c/d":1}}`), &obj)
	err := applyPatch(obj, map[string]interface{}{
		"name/full":         "B",
		"emails/e2":         nil,
		"emails/e3":         map[string]interface{}{"address": "c@x"},
		"notes":             map[string]interface{}{"n1": map[string]interface{}{"note": "hi"}},
		"a~0b/c~1d":         2.0,
		"emails/e1/address": "z@x",
	})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(obj)
	want := `{"a~b":{"c/d":2},"emails":{"e1":{"address":"z@x"},"e3":{"address":"c@x"}},"name":{"components":[],"full":"B"},"notes":{"n1":{"note":"hi"}}}`
	if string(b) != want {
		t.Fatalf("got  %s\nwant %s", b, want)
	}
	for name, p := range map[string]map[string]interface{}{
		"missing parent": {"phones/p1/number": "1"},
		"into an array":  {"name/components/0": "x"},
		"overlap":        {"emails": nil, "emails/e1/address": "y"},
	} {
		if err := applyPatch(obj, p); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestContactFilters(t *testing.T) {
	row := &models.Contact{ID: "1", AddressBookID: "b1", UID: "u1", FullName: "Ada Lovelace", Organization: "Engines",
		Emails: []string{"ada@example.com"}, Phones: []string{"+44 1"},
		RawVCard: "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:u1\r\nFN:Ada Lovelace\r\nN:Lovelace;Ada;;;\r\nNICKNAME:Countess\r\nKIND:individual\r\nEND:VCARD\r\n"}
	for _, tc := range []struct {
		filter string
		want   bool
	}{
		{`{"text":"ENGINES"}`, true},
		{`{"email":"example.com"}`, true},
		{`{"name/surname":"love"}`, true},
		{`{"name/given":"love"}`, false},
		{`{"nickname":"count"}`, true},
		{`{"kind":"individual","inAddressBook":"b1"}`, true},
		{`{"uid":"u2"}`, false},
		{`{"operator":"AND","conditions":[{"name":"ada"},{"phone":"+44"}]}`, true},
		{`{"operator":"OR","conditions":[{"name":"bob"},{"phone":"+1"}]}`, false},
		{`{"operator":"NOT","conditions":[{"name":"bob"}]}`, true},
		{`{"createdAfter":"2100-01-01T00:00:00Z"}`, false},
	} {
		var f map[string]interface{}
		if err := json.Unmarshal([]byte(tc.filter), &f); err != nil {
			t.Fatal(err)
		}
		if err := validateFilter(f); err != nil {
			t.Errorf("%s: %v", tc.filter, err)
			continue
		}
		if got := matchFilter(f, &queryContact{row: row}); got != tc.want {
			t.Errorf("%s = %v, want %v", tc.filter, got, tc.want)
		}
	}
	for _, bad := range []string{`{"bogus":"x"}`, `{"name":1}`, `{"operator":"XOR","conditions":[]}`, `{"updatedAfter":"yesterday"}`} {
		var f map[string]interface{}
		_ = json.Unmarshal([]byte(bad), &f)
		if validateFilter(f) == nil {
			t.Errorf("%s must be rejected", bad)
		}
	}
}
