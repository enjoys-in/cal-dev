package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/adaptor"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const testToken = "good-token"

// fakeJMAP records every call and answers from a per-method function.
type fakeJMAP struct {
	mu      sync.Mutex
	calls   []fakeCall
	answers map[string]func(args map[string]any) (any, error)
}

type fakeCall struct {
	Identity Identity
	Method   string
	Args     map[string]any
}

func (f *fakeJMAP) Invoke(_ context.Context, tenantID, userID int, email, method string, args any) (json.RawMessage, error) {
	raw, _ := json.Marshal(args)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{Identity{userID, tenantID, email}, method, m})
	f.mu.Unlock()
	answer, ok := f.answers[method]
	if !ok {
		return nil, fmt.Errorf("unexpected method %s", method)
	}
	out, err := answer(m)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func (f *fakeJMAP) call(method string) (fakeCall, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c.Method == method {
			return c, true
		}
	}
	return fakeCall{}, false
}

var testIdentity = Identity{UserID: 42, TenantID: 42, Email: "me@airsend.in"}

func testVerifier(_ context.Context, token string, _ *http.Request) (*mcpauth.TokenInfo, error) {
	if token != testToken {
		return nil, fmt.Errorf("%w: bad token", mcpauth.ErrInvalidToken)
	}
	return &mcpauth.TokenInfo{
		UserID:     "42",
		Expiration: time.Now().Add(time.Hour),
		Extra:      map[string]any{identityKey: testIdentity},
	}, nil
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func startServer(t *testing.T, j *fakeJMAP) (*httptest.Server, *mcp.ClientSession) {
	t.Helper()
	srv := httptest.NewServer(Handler(Options{PublicURL: "https://cal.example", Verify: testVerifier, JMAP: j}))
	t.Cleanup(srv.Close)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   srv.URL,
		HTTPClient: &http.Client{Transport: bearer{testToken}},
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return srv, session
}

func callTool(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res
}

func resultText(r *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func TestUnauthenticatedRequestPointsAtResourceMetadata(t *testing.T) {
	srv := httptest.NewServer(Handler(Options{PublicURL: "https://cal.example", Verify: testVerifier, JMAP: &fakeJMAP{}}))
	defer srv.Close()

	for _, auth := range []string{"", "Bearer wrong"} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("auth %q: status %d, want 401", auth, resp.StatusCode)
		}
		want := `resource_metadata="https://cal.example/.well-known/oauth-protected-resource/mcp"`
		if got := resp.Header.Get("WWW-Authenticate"); !strings.Contains(got, want) {
			t.Fatalf("auth %q: WWW-Authenticate %q, want it to contain %s", auth, got, want)
		}
	}
}

func TestResourceMetadata(t *testing.T) {
	m := ResourceMetadata("https://cal.example", []string{"https://api.example/api"}, Brand{})
	if m.Resource != "https://cal.example/mcp" || len(m.AuthorizationServers) != 1 {
		t.Fatalf("metadata = %+v", m)
	}
}

func TestToolList(t *testing.T) {
	_, s := startServer(t, &fakeJMAP{})
	res, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	tools := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		tools[tool.Name] = tool
	}
	for _, name := range []string{"get_current_user", "list_calendars", "list_events", "get_event", "create_event", "update_event", "delete_event", "get_availability",
		"list_address_books", "search_contacts", "get_contact", "create_contact", "update_contact", "delete_contact"} {
		if tools[name] == nil {
			t.Errorf("tool %s missing", name)
		}
	}
	if a := tools["list_events"].Annotations; a == nil || !a.ReadOnlyHint {
		t.Errorf("list_events should be read-only: %+v", a)
	}
	if a := tools["delete_event"].Annotations; a == nil || a.DestructiveHint == nil || !*a.DestructiveHint {
		t.Errorf("delete_event should be destructive: %+v", a)
	}
}

func TestCurrentUserUsesTokenIdentity(t *testing.T) {
	_, s := startServer(t, &fakeJMAP{})
	res := callTool(t, s, "get_current_user", map[string]any{})
	if res.IsError || !strings.Contains(resultText(res), "me@airsend.in") {
		t.Fatalf("result = %s", resultText(res))
	}
}

func TestCreateEventMapsToJMAP(t *testing.T) {
	j := &fakeJMAP{answers: map[string]func(map[string]any) (any, error){
		"CalendarEvent/set": func(map[string]any) (any, error) {
			return map[string]any{"created": map[string]any{"new": map[string]any{"id": "evt-1"}}}, nil
		},
		"CalendarEvent/get": func(map[string]any) (any, error) {
			return map[string]any{"list": []any{map[string]any{
				"id": "evt-1", "calendarId": "cal-1", "title": "Sync", "start": "2026-12-20T09:00:00+05:30",
				"participants": map[string]any{
					"2":  map[string]any{"email": "b@x.in", "participationStatus": "NEEDS-ACTION"},
					"10": map[string]any{"email": "c@x.in"},
					"1":  map[string]any{"email": "a@x.in", "name": "A"},
				},
			}}}, nil
		},
	}}
	_, s := startServer(t, j)
	res := callTool(t, s, "create_event", map[string]any{
		"title":     "Sync",
		"start":     "2026-12-20T09:00:00",
		"time_zone": "Asia/Kolkata",
		"attendees": []any{map[string]any{"email": " A@X.in ", "name": "A"}, map[string]any{"email": "b@x.in"}, map[string]any{"email": "a@x.in"}},
	})
	if res.IsError {
		t.Fatalf("create_event failed: %s", resultText(res))
	}

	set, _ := j.call("CalendarEvent/set")
	if set.Identity != testIdentity {
		t.Fatalf("ran as %+v, want %+v", set.Identity, testIdentity)
	}
	props := set.Args["create"].(map[string]any)["new"].(map[string]any)
	if props["end"] != "2026-12-20T10:00:00" || props["timeZone"] != "Asia/Kolkata" || props["title"] != "Sync" {
		t.Fatalf("props = %v", props)
	}
	parts := props["participants"].(map[string]any)
	if len(parts) != 2 || parts["0001"].(map[string]any)["email"] != "a@x.in" || parts["0002"].(map[string]any)["email"] != "b@x.in" {
		t.Fatalf("participants = %v", parts)
	}

	var evt Event
	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, &evt); err != nil {
		t.Fatal(err)
	}
	if evt.ID != "evt-1" || len(evt.Attendees) != 3 || evt.Attendees[0].Email != "a@x.in" || evt.Attendees[2].Email != "c@x.in" {
		t.Fatalf("event = %+v", evt)
	}
}

func TestCreateEventReportsRejection(t *testing.T) {
	j := &fakeJMAP{answers: map[string]func(map[string]any) (any, error){
		"CalendarEvent/set": func(map[string]any) (any, error) {
			return map[string]any{"notCreated": map[string]any{"new": map[string]any{"type": "invalidProperties", "description": "unknown time zone"}}}, nil
		},
	}}
	_, s := startServer(t, j)
	res := callTool(t, s, "create_event", map[string]any{"title": "x", "start": "2026-12-20", "all_day": true})
	if !res.IsError || !strings.Contains(resultText(res), "unknown time zone") {
		t.Fatalf("want tool error with the reason, got %v %s", res.IsError, resultText(res))
	}
	set, _ := j.call("CalendarEvent/set")
	props := set.Args["create"].(map[string]any)["new"].(map[string]any)
	if props["start"] != "2026-12-20T00:00:00" || props["end"] != "2026-12-21T00:00:00" {
		t.Fatalf("all-day props = %v", props)
	}
}

func TestUpdateEventSendsOnlyGivenFields(t *testing.T) {
	j := &fakeJMAP{answers: map[string]func(map[string]any) (any, error){
		"CalendarEvent/set": func(map[string]any) (any, error) {
			return map[string]any{"updated": map[string]any{"evt-1": nil}}, nil
		},
		"CalendarEvent/get": func(map[string]any) (any, error) {
			return map[string]any{"list": []any{map[string]any{"id": "evt-1", "title": "Renamed"}}}, nil
		},
	}}
	_, s := startServer(t, j)

	if res := callTool(t, s, "update_event", map[string]any{"id": "evt-1"}); !res.IsError {
		t.Fatal("an update without fields should fail")
	}
	res := callTool(t, s, "update_event", map[string]any{"id": "evt-1", "title": "Renamed", "recurrence_rule": ""})
	if res.IsError {
		t.Fatalf("update_event failed: %s", resultText(res))
	}
	set, _ := j.call("CalendarEvent/set")
	props := set.Args["update"].(map[string]any)["evt-1"].(map[string]any)
	if len(props) != 2 || props["title"] != "Renamed" || len(props["recurrenceRules"].([]any)) != 0 {
		t.Fatalf("update props = %v", props)
	}
}

func TestDeleteEventNotFound(t *testing.T) {
	j := &fakeJMAP{answers: map[string]func(map[string]any) (any, error){
		"CalendarEvent/set": func(map[string]any) (any, error) {
			return map[string]any{"notDestroyed": map[string]any{"evt-9": map[string]any{"type": "notFound"}}}, nil
		},
	}}
	_, s := startServer(t, j)
	res := callTool(t, s, "delete_event", map[string]any{"id": "evt-9"})
	if !res.IsError || !strings.Contains(resultText(res), "list_events") {
		t.Fatalf("got %v %s", res.IsError, resultText(res))
	}
}

func TestListEventsValidatesRangeAndQueriesUTC(t *testing.T) {
	j := &fakeJMAP{answers: map[string]func(map[string]any) (any, error){
		"CalendarEvent/query": func(map[string]any) (any, error) {
			return map[string]any{"ids": []string{"e1"}, "total": 3}, nil
		},
		"CalendarEvent/get": func(map[string]any) (any, error) {
			return map[string]any{"list": []any{map[string]any{"id": "e1", "recurrenceRules": []any{map[string]any{"rule": "FREQ=DAILY"}}}}}, nil
		},
	}}
	_, s := startServer(t, j)

	if res := callTool(t, s, "list_events", map[string]any{"start": "tomorrow", "end": "2026-12-21T00:00:00Z"}); !res.IsError {
		t.Fatal("a non-RFC 3339 start should fail")
	}
	res := callTool(t, s, "list_events", map[string]any{"start": "2026-12-20T00:00:00+05:30", "end": "2026-12-21T00:00:00+05:30", "limit": 1000})
	if res.IsError {
		t.Fatalf("list_events failed: %s", resultText(res))
	}
	q, _ := j.call("CalendarEvent/query")
	filter := q.Args["filter"].(map[string]any)
	if filter["after"] != "2026-12-19T18:30:00Z" || q.Args["limit"] != float64(maxEventLimit) {
		t.Fatalf("query args = %v", q.Args)
	}
	var out listEventsOutput
	raw, _ := json.Marshal(res.StructuredContent)
	_ = json.Unmarshal(raw, &out)
	if !out.Truncated || out.Total != 3 || len(out.Events) != 1 || out.Events[0].RecurrenceRule != "FREQ=DAILY" {
		t.Fatalf("output = %+v", out)
	}
}

func TestAvailabilityReportsPerPerson(t *testing.T) {
	j := &fakeJMAP{answers: map[string]func(map[string]any) (any, error){
		"Principal/getAvailability": func(args map[string]any) (any, error) {
			if args["id"] == "hidden@x.in" {
				return nil, errors.New("notFound: No such principal")
			}
			return map[string]any{"list": []any{map[string]any{"utcStart": "2026-12-20T10:00:00Z", "utcEnd": "2026-12-20T11:00:00Z", "busyStatus": "busy"}}}, nil
		},
	}}
	_, s := startServer(t, j)
	res := callTool(t, s, "get_availability", map[string]any{
		"emails": []string{"ok@x.in", "hidden@x.in"}, "start": "2026-12-20T00:00:00Z", "end": "2026-12-21T00:00:00Z",
	})
	if res.IsError {
		t.Fatalf("get_availability failed: %s", resultText(res))
	}
	var out availabilityOutput
	raw, _ := json.Marshal(res.StructuredContent)
	_ = json.Unmarshal(raw, &out)
	if len(out.People) != 2 || len(out.People[0].Busy) != 1 || out.People[1].Error == "" || out.People[1].Busy == nil {
		t.Fatalf("output = %+v", out)
	}
}

// TestThroughFiberAdaptor serves the handler the way cmd/server mounts it.
func TestThroughFiberAdaptor(t *testing.T) {
	app := fiber.New(fiber.Config{DisableStartupMessage: true})
	app.All(Path, adaptor.HTTPHandler(Handler(Options{PublicURL: "https://cal.example", Verify: testVerifier, JMAP: &fakeJMAP{}})))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = app.Listener(ln) }()
	t.Cleanup(func() { _ = app.Shutdown() })
	endpoint := "http://" + ln.Addr().String() + Path

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   endpoint,
		HTTPClient: &http.Client{Transport: bearer{testToken}},
	}, nil)
	if err != nil {
		t.Fatalf("connect through fiber: %v", err)
	}
	defer session.Close()
	res := callTool(t, session, "get_current_user", map[string]any{})
	if res.IsError || !strings.Contains(resultText(res), "me@airsend.in") {
		t.Fatalf("result = %s", resultText(res))
	}

	resp, err := http.Post(endpoint, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") == "" {
		t.Fatalf("unauthenticated through fiber: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
}

func TestBrand(t *testing.T) {
	for _, c := range []struct {
		in                       Brand
		title, slug, description string
	}{
		{Brand{Name: "Airsend", PoweredBy: "Enjoys"}, "Airsend Calendar", "airsend-calendar", "Airsend Calendar: read and manage your calendar and contacts. Powered by Enjoys"},
		{Brand{}, "Airsend Calendar", "airsend-calendar", "Airsend Calendar: read and manage your calendar and contacts."},
		{Brand{Name: "Acme Corp"}, "Acme Corp Calendar", "acme-corp-calendar", "Acme Corp Calendar: read and manage your calendar and contacts."},
	} {
		if c.in.Title() != c.title || c.in.slug() != c.slug || c.in.Description() != c.description {
			t.Errorf("%+v: %q %q %q", c.in, c.in.Title(), c.in.slug(), c.in.Description())
		}
	}
	if m := ResourceMetadata("https://cal.example", nil, Brand{Name: "Acme"}); m.ResourceName != "Acme Calendar" {
		t.Errorf("resource name = %q", m.ResourceName)
	}
}
