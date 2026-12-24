// Package vcard reads and writes vCards (RFC 6350 version 4.0, RFC 2426 version 3.0) with
// github.com/emersion/go-vcard, and takes from a card what CalDev stores beside it: UID, a
// display name, organization, emails and phone numbers.
package vcard

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	govcard "github.com/emersion/go-vcard"
)

// MaxSize is the largest vCard CalDev stores (photos are inline in vCards).
const MaxSize = 1 << 20 // 1 MiB

// Card is a parsed vCard.
type Card = govcard.Card

// Errors for cards CalDev does not store.
var (
	ErrTooLarge   = errors.New("vcard: card is larger than 1 MiB")
	ErrNotOneCard = errors.New("vcard: the body must hold exactly one vCard")
	ErrNoUID      = errors.New("vcard: the card has no UID")
	ErrVersion    = errors.New("vcard: VERSION must be 3.0 or 4.0")
)

// Info is what CalDev stores beside the raw card.
type Info struct {
	UID          string
	FullName     string
	Organization string
	Emails       []string // lower case, unique, in card order
	Phones       []string
}

// Parse reads exactly one vCard 3.0 or 4.0 with a UID.
func Parse(raw []byte) (Card, *Info, error) {
	if len(raw) > MaxSize {
		return nil, nil, ErrTooLarge
	}
	dec := govcard.NewDecoder(bytes.NewReader(raw))
	card, err := dec.Decode()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil, ErrNotOneCard
		}
		return nil, nil, fmt.Errorf("vcard: %w", err)
	}
	if _, err := dec.Decode(); !errors.Is(err, io.EOF) {
		return nil, nil, ErrNotOneCard
	}
	if v := card.Value(govcard.FieldVersion); v != "3.0" && v != "4.0" {
		return nil, nil, ErrVersion
	}
	info := Extract(card)
	if info.UID == "" {
		return nil, nil, ErrNoUID
	}
	return card, info, nil
}

// Extract takes the stored fields from a card. The display name is FN, else the N parts, else
// the organization, else the first email.
func Extract(card Card) *Info {
	info := &Info{
		UID:          strings.TrimSpace(card.Value(govcard.FieldUID)),
		FullName:     strings.TrimSpace(card.PreferredValue(govcard.FieldFormattedName)),
		Organization: strings.TrimSpace(strings.ReplaceAll(card.Value(govcard.FieldOrganization), ";", " ")),
	}
	seen := map[string]bool{}
	for _, e := range card.Values(govcard.FieldEmail) {
		e = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(e, "mailto:")))
		if e != "" && !seen[e] {
			seen[e] = true
			info.Emails = append(info.Emails, e)
		}
	}
	for _, p := range card.Values(govcard.FieldTelephone) {
		if p = strings.TrimSpace(strings.TrimPrefix(p, "tel:")); p != "" {
			info.Phones = append(info.Phones, p)
		}
	}
	if info.FullName == "" {
		if n := card.Name(); n != nil {
			parts := []string{n.HonorificPrefix, n.GivenName, n.AdditionalName, n.FamilyName, n.HonorificSuffix}
			info.FullName = strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
		}
	}
	if info.FullName == "" {
		info.FullName = info.Organization
	}
	if info.FullName == "" && len(info.Emails) > 0 {
		info.FullName = info.Emails[0]
	}
	return info
}

// Encode writes a card. A card without VERSION gets 4.0.
func Encode(card Card) ([]byte, error) {
	if card.Value(govcard.FieldVersion) == "" {
		card.SetValue(govcard.FieldVersion, "4.0")
	}
	var b bytes.Buffer
	if err := govcard.NewEncoder(&b).Encode(card); err != nil {
		return nil, fmt.Errorf("vcard: %w", err)
	}
	return b.Bytes(), nil
}
