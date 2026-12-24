package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"
)

func decode[T any](t *testing.T, v any) T {
	t.Helper()
	var out T
	raw, _ := json.Marshal(v)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

var sampleJSCard = map[string]any{
	"id": "card-1", "addressBookIds": map[string]any{"book-1": true},
	"name": map[string]any{"full": "Asha Rao", "components": []any{
		map[string]any{"kind": "given", "value": "Asha"}, map[string]any{"kind": "surname", "value": "Rao"},
	}},
	"emails": map[string]any{
		"e2": map[string]any{"address": "asha@home.in", "contexts": map[string]any{"private": true}},
		"e1": map[string]any{"address": "asha@work.in", "contexts": map[string]any{"work": true}, "pref": 1},
	},
	"phones": map[string]any{
		"p1": map[string]any{"number": "+91 90000 00000", "features": map[string]any{"mobile": true}},
	},
	"organizations": map[string]any{"o1": map[string]any{"name": "Example Ltd"}},
	"titles":        map[string]any{"t1": map[string]any{"name": "Engineer", "kind": "title"}},
	"notes":         map[string]any{"n1": map[string]any{"note": "met at the conference"}},
}

func TestSearchContactsQueriesThenGets(t *testing.T) {
	j := &fakeJMAP{answers: map[string]func(map[string]any) (any, error){
		"ContactCard/query": func(map[string]any) (any, error) {
			return map[string]any{"ids": []any{"card-1"}, "total": 3}, nil
		},
		"ContactCard/get": func(map[string]any) (any, error) {
			return map[string]any{"list": []any{sampleJSCard}}, nil
		},
	}}
	_, s := startServer(t, j)
	res := callTool(t, s, "search_contacts", map[string]any{"query": " asha ", "limit": 1})
	if res.IsError {
		t.Fatalf("search_contacts: %s", resultText(res))
	}
	q, _ := j.call("ContactCard/query")
	if q.Identity != testIdentity {
		t.Fatalf("ran as %+v", q.Identity)
	}
	if f := q.Args["filter"].(map[string]any); f["text"] != "asha" || q.Args["limit"] != float64(1) {
		t.Fatalf("query args = %v", q.Args)
	}
	out := decode[searchContactsOutput](t, res.StructuredContent)
	if out.Total != 3 || !out.Truncated || len(out.Contacts) != 1 {
		t.Fatalf("out = %+v", out)
	}
	c := out.Contacts[0]
	if c.Name != "Asha Rao" || c.GivenName != "Asha" || c.Surname != "Rao" || c.AddressBookID != "book-1" ||
		c.Organization != "Example Ltd" || c.Title != "Engineer" || c.Note != "met at the conference" {
		t.Fatalf("contact = %+v", c)
	}
	// The preferred email first, then by key; types from contexts and features.
	if len(c.Emails) != 2 || c.Emails[0] != (ContactEmail{"asha@work.in", "work"}) || c.Emails[1] != (ContactEmail{"asha@home.in", "home"}) {
		t.Fatalf("emails = %+v", c.Emails)
	}
	if len(c.Phones) != 1 || c.Phones[0] != (ContactPhone{"+91 90000 00000", "mobile"}) {
		t.Fatalf("phones = %+v", c.Phones)
	}
}

func TestCreateContactUsesDefaultBook(t *testing.T) {
	j := &fakeJMAP{answers: map[string]func(map[string]any) (any, error){
		"AddressBook/get": func(map[string]any) (any, error) {
			return map[string]any{"list": []any{
				map[string]any{"id": "book-2", "name": "Work"},
				map[string]any{"id": "book-1", "name": "Contacts", "isDefault": true},
			}}, nil
		},
		"ContactCard/set": func(map[string]any) (any, error) {
			return map[string]any{"created": map[string]any{"c": map[string]any{"id": "card-1"}}}, nil
		},
		"ContactCard/get": func(map[string]any) (any, error) {
			return map[string]any{"list": []any{sampleJSCard}}, nil
		},
	}}
	_, s := startServer(t, j)
	res := callTool(t, s, "create_contact", map[string]any{
		"given_name": "Asha", "surname": "Rao",
		"emails":       []any{map[string]any{"address": "asha@work.in", "type": "work"}, map[string]any{"address": "mailto:asha@home.in"}},
		"phones":       []any{map[string]any{"number": "+91 90000 00000", "type": "mobile"}},
		"organization": "Example Ltd",
	})
	if res.IsError {
		t.Fatalf("create_contact: %s", resultText(res))
	}
	set, _ := j.call("ContactCard/set")
	card := set.Args["create"].(map[string]any)["c"].(map[string]any)
	if books := card["addressBookIds"].(map[string]any); len(books) != 1 || books["book-1"] != true {
		t.Fatalf("addressBookIds = %v", card["addressBookIds"])
	}
	name := card["name"].(map[string]any)
	if name["full"] != "Asha Rao" || len(name["components"].([]any)) != 2 {
		t.Fatalf("name = %v", name)
	}
	emails := card["emails"].(map[string]any)
	e1, e2 := emails["e1"].(map[string]any), emails["e2"].(map[string]any)
	if e1["address"] != "asha@work.in" || e1["pref"] != float64(1) || e1["contexts"].(map[string]any)["work"] != true ||
		e2["address"] != "asha@home.in" || e2["contexts"] != nil {
		t.Fatalf("emails = %v", emails)
	}
	if p := card["phones"].(map[string]any)["p1"].(map[string]any); p["features"].(map[string]any)["mobile"] != true {
		t.Fatalf("phones = %v", card["phones"])
	}
	if o := card["organizations"].(map[string]any)["o1"].(map[string]any); o["name"] != "Example Ltd" {
		t.Fatalf("organizations = %v", card["organizations"])
	}
	if _, ok := card["notes"]; ok {
		t.Fatalf("notes sent without a note: %v", card)
	}
	if out := decode[Contact](t, res.StructuredContent); out.ID != "card-1" {
		t.Fatalf("out = %+v", out)
	}
}

func TestCreateContactValidates(t *testing.T) {
	_, s := startServer(t, &fakeJMAP{})
	for _, args := range []map[string]any{
		{}, // no name and no email
		{"name": "A", "emails": []any{map[string]any{"address": "not-an-email"}}},
		{"name": "A", "phones": []any{map[string]any{"number": "1", "type": "pager"}}},
	} {
		if res := callTool(t, s, "create_contact", args); !res.IsError {
			t.Errorf("create_contact %v: want an error", args)
		}
	}
}

func TestUpdateContactPatchesOnlyGivenFields(t *testing.T) {
	j := &fakeJMAP{answers: map[string]func(map[string]any) (any, error){
		"ContactCard/set": func(map[string]any) (any, error) {
			return map[string]any{"updated": map[string]any{"card-1": nil}}, nil
		},
		"ContactCard/get": func(map[string]any) (any, error) {
			return map[string]any{"list": []any{sampleJSCard}}, nil
		},
	}}
	_, s := startServer(t, j)
	res := callTool(t, s, "update_contact", map[string]any{"id": "card-1", "organization": "", "phones": []any{}})
	if res.IsError {
		t.Fatalf("update_contact: %s", resultText(res))
	}
	set, _ := j.call("ContactCard/set")
	patch := set.Args["update"].(map[string]any)["card-1"].(map[string]any)
	if len(patch) != 2 || patch["organizations"] != nil || patch["phones"] != nil {
		t.Fatalf("patch = %v", patch)
	}
	if _, ok := patch["organizations"]; !ok {
		t.Fatalf("organizations not cleared: %v", patch)
	}

	if res := callTool(t, s, "update_contact", map[string]any{"id": "card-1"}); !res.IsError {
		t.Fatal("update_contact with no fields: want an error")
	}
}

func TestUpdateContactNameKeepsOtherParts(t *testing.T) {
	j := &fakeJMAP{answers: map[string]func(map[string]any) (any, error){
		"ContactCard/set": func(map[string]any) (any, error) {
			return map[string]any{"updated": map[string]any{"card-1": nil}}, nil
		},
		"ContactCard/get": func(map[string]any) (any, error) {
			return map[string]any{"list": []any{sampleJSCard}}, nil
		},
	}}
	_, s := startServer(t, j)
	if res := callTool(t, s, "update_contact", map[string]any{"id": "card-1", "surname": "Iyer"}); res.IsError {
		t.Fatalf("update_contact: %s", resultText(res))
	}
	set, _ := j.call("ContactCard/set")
	name := set.Args["update"].(map[string]any)["card-1"].(map[string]any)["name"].(map[string]any)
	if name["full"] != "Asha Iyer" {
		t.Fatalf("name = %v", name)
	}
}

func TestDeleteContactNotFound(t *testing.T) {
	j := &fakeJMAP{answers: map[string]func(map[string]any) (any, error){
		"ContactCard/set": func(map[string]any) (any, error) {
			return map[string]any{"notDestroyed": map[string]any{"nope": map[string]any{"type": "notFound"}}}, nil
		},
	}}
	_, s := startServer(t, j)
	res := callTool(t, s, "delete_contact", map[string]any{"id": "nope"})
	if !res.IsError || !strings.Contains(resultText(res), "search_contacts") {
		t.Fatalf("want a not-found tool error, got %v %s", res.IsError, resultText(res))
	}
}
