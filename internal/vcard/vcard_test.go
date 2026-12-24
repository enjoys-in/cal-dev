package vcard

import (
	"errors"
	"strings"
	"testing"

	govcard "github.com/emersion/go-vcard"
)

const v3 = "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:abc-123\r\nN:Doe;Jane;Q.;Dr.;\r\nEMAIL;TYPE=WORK:Jane@Example.com\r\nEMAIL:jane@example.com\r\nEMAIL:j@home.test\r\nTEL;TYPE=CELL:+1 555 0100\r\nORG:Acme;Research\r\nEND:VCARD\r\n"

func TestParse(t *testing.T) {
	card, info, err := Parse([]byte(v3))
	if err != nil {
		t.Fatal(err)
	}
	if info.UID != "abc-123" || info.FullName != "Dr. Jane Q. Doe" || info.Organization != "Acme Research" {
		t.Fatalf("info: %+v", info)
	}
	if strings.Join(info.Emails, ",") != "jane@example.com,j@home.test" || len(info.Phones) != 1 {
		t.Fatalf("emails/phones: %v %v", info.Emails, info.Phones)
	}
	out, err := Encode(card)
	if err != nil || !strings.Contains(string(out), "UID:abc-123") {
		t.Fatalf("encode: %s %v", out, err)
	}
}

func TestParseRejects(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		want error
	}{
		"empty":     {"", ErrNotOneCard},
		"two cards": {v3 + v3, ErrNotOneCard},
		"no uid":    {"BEGIN:VCARD\r\nVERSION:4.0\r\nFN:X\r\nEND:VCARD\r\n", ErrNoUID},
		"version 2": {"BEGIN:VCARD\r\nVERSION:2.1\r\nUID:x\r\nFN:X\r\nEND:VCARD\r\n", ErrVersion},
		"too large": {"BEGIN:VCARD\r\nNOTE:" + strings.Repeat("a", MaxSize) + "\r\nEND:VCARD\r\n", ErrTooLarge},
	} {
		if _, _, err := Parse([]byte(tc.raw)); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	if _, _, err := Parse([]byte("not a vcard")); err == nil {
		t.Error("garbage must fail")
	}
}

func TestDisplayNameFallbacks(t *testing.T) {
	c := govcard.Card{}
	c.SetValue(govcard.FieldUID, "u")
	c.AddValue(govcard.FieldEmail, "only@mail.test")
	if Extract(c).FullName != "only@mail.test" {
		t.Fatal("email fallback")
	}
	c.SetValue(govcard.FieldOrganization, "Org")
	if Extract(c).FullName != "Org" {
		t.Fatal("organization fallback")
	}
	c.SetValue(govcard.FieldFormattedName, "Named")
	if Extract(c).FullName != "Named" {
		t.Fatal("FN wins")
	}
}
