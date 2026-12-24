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

func TestStarterCard(t *testing.T) {
	if (Starter{}).Enabled() || !(Starter{Email: "a@b.c"}).Enabled() {
		t.Fatal("Enabled")
	}
	raw, err := StarterCard(Starter{Name: "Mulayam Singh", Email: "mullayam06@outlook.com", Organization: "Enjoys",
		URL: "https://enjoys.in", Phone: "+91 93063 73743", Title: "Software Engineer", Note: "enjoys.in"}, "urn:uuid:1")
	if err != nil {
		t.Fatal(err)
	}
	card, info, err := Parse(raw)
	if err != nil {
		t.Fatalf("%v\n%s", err, raw)
	}
	if info.UID != "urn:uuid:1" || info.FullName != "Mulayam Singh" || info.Organization != "Enjoys" ||
		len(info.Emails) != 1 || info.Emails[0] != "mullayam06@outlook.com" {
		t.Fatalf("info = %+v", info)
	}
	if n := card.Name(); n == nil || n.GivenName != "Mulayam" || n.FamilyName != "Singh" {
		t.Fatalf("N = %+v", n)
	}
	if card.Value("URL") != "https://enjoys.in" {
		t.Fatalf("URL = %q", card.Value("URL"))
	}
	if len(info.Phones) != 1 || info.Phones[0] != "+91 93063 73743" || card.Value("TITLE") != "Software Engineer" || card.Value("NOTE") != "enjoys.in" {
		t.Fatalf("phone/title/note: %v %q %q\n%s", info.Phones, card.Value("TITLE"), card.Value("NOTE"), raw)
	}
	if tel := card.Get("TEL"); tel == nil || tel.Params.Get("TYPE") != "cell" {
		t.Fatalf("TEL = %+v", tel)
	}
}
