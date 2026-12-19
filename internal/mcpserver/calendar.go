package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Limits of the calendar tools.
const (
	defaultEventLimit = 50
	maxEventLimit     = 200
	maxEventRange     = 366 * 24 * time.Hour
	maxAvailability   = 20 // people per get_availability call
)

// registerCalendarTools adds the calendar tools to s. Each one is a thin mapping between a
// model-friendly input/output and a JMAP method run as the caller.
func registerCalendarTools(s *mcp.Server, j JMAP) {
	t := &calendarTools{jmap: j}

	addTool(s, ToolSpec{
		Name:        "get_current_user",
		Title:       "Current user",
		Description: "Get the signed-in account: its email address (the organizer of events it creates) and user id.",
		ReadOnly:    true,
	}, t.currentUser)

	addTool(s, ToolSpec{
		Name:        "list_calendars",
		Title:       "List calendars",
		Description: "List the account's calendars with their ids, names, colors and time zones, and which one is the default. Read-only calendars (subscriptions) cannot hold new events.",
		ReadOnly:    true,
	}, t.listCalendars)

	addTool(s, ToolSpec{
		Name:  "list_events",
		Title: "List events",
		Description: "List events that overlap a time range, earliest first. A recurring event is returned once, as its series " +
			"(first start, recurrence_rule), when any occurrence falls in the range.",
		ReadOnly: true,
	}, t.listEvents)

	addTool(s, ToolSpec{
		Name:        "get_event",
		Title:       "Get event",
		Description: "Get one event by id (from list_events), with its attendees and their responses.",
		ReadOnly:    true,
	}, t.getEvent)

	addTool(s, ToolSpec{
		Name:  "create_event",
		Title: "Create event",
		Description: "Create an event in the account's calendar. The account is the organizer. Every attendee is emailed an " +
			"invitation, so confirm the details with the user before inviting people.",
		OpenWorld: true,
	}, t.createEvent)

	addTool(s, ToolSpec{
		Name:  "update_event",
		Title: "Update event",
		Description: "Change an event: only the fields given are changed. Changing a recurring event changes the whole series. " +
			"Attendees are emailed the update.",
		Destructive: true,
		Idempotent:  true,
		OpenWorld:   true,
	}, t.updateEvent)

	addTool(s, ToolSpec{
		Name:  "delete_event",
		Title: "Delete event",
		Description: "Delete an event (a recurring event: the whole series). Attendees are emailed a cancellation. " +
			"Confirm with the user first; this cannot be undone.",
		Destructive: true,
		Idempotent:  true,
		OpenWorld:   true,
	}, t.deleteEvent)

	addTool(s, ToolSpec{
		Name:  "get_availability",
		Title: "Check availability",
		Description: "Get when people are busy in a time range (at most 62 days), to find a meeting time. Shows busy periods " +
			"only, never event details. Works for people who shared their availability with the account or are in the same organization.",
		ReadOnly: true,
	}, t.getAvailability)
}

type calendarTools struct{ jmap JMAP }

// ---------------------------------------------------------------- outputs

// Calendar is one calendar of the account.
type Calendar struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Color       string `json:"color,omitempty"`
	TimeZone    string `json:"time_zone,omitempty"`
	IsDefault   bool   `json:"is_default"`
	ReadOnly    bool   `json:"read_only"`
}

// Event is a calendar event as the tools return it.
type Event struct {
	ID             string     `json:"id"`
	CalendarID     string     `json:"calendar_id"`
	Title          string     `json:"title"`
	Start          string     `json:"start" jsonschema:"RFC 3339"`
	End            string     `json:"end,omitempty" jsonschema:"RFC 3339"`
	Duration       string     `json:"duration,omitempty" jsonschema:"ISO 8601 duration, when the event has no end"`
	TimeZone       string     `json:"time_zone,omitempty" jsonschema:"IANA time zone of a timed event"`
	AllDay         bool       `json:"all_day"`
	Location       string     `json:"location,omitempty"`
	Description    string     `json:"description,omitempty"`
	Status         string     `json:"status,omitempty" jsonschema:"CONFIRMED, TENTATIVE or CANCELLED"`
	Organizer      string     `json:"organizer,omitempty"`
	RecurrenceRule string     `json:"recurrence_rule,omitempty" jsonschema:"RFC 5545 RRULE"`
	ChangedDates   int        `json:"changed_occurrences,omitempty" jsonschema:"number of occurrences of the series moved or edited on their own"`
	Attendees      []Attendee `json:"attendees,omitempty"`
	Updated        string     `json:"updated,omitempty"`
}

// Attendee is an invited person and their response.
type Attendee struct {
	Email  string `json:"email"`
	Name   string `json:"name,omitempty"`
	Status string `json:"status,omitempty" jsonschema:"NEEDS-ACTION, ACCEPTED, DECLINED or TENTATIVE"`
}

// ---------------------------------------------------------------- JMAP shapes

type jmapEvent struct {
	ID              string `json:"id"`
	CalendarID      string `json:"calendarId"`
	Title           string `json:"title"`
	Description     string `json:"description"`
	Location        string `json:"location"`
	Start           string `json:"start"`
	End             string `json:"end"`
	Duration        string `json:"duration"`
	TimeZone        string `json:"timeZone"`
	IsAllDay        bool   `json:"isAllDay"`
	Status          string `json:"status"`
	Organizer       string `json:"organizer"`
	Updated         string `json:"updated"`
	RecurrenceRules []struct {
		Rule string `json:"rule"`
	} `json:"recurrenceRules"`
	RecurrenceOverrides map[string]json.RawMessage `json:"recurrenceOverrides"`
	Participants        map[string]struct {
		Name                string `json:"name"`
		Email               string `json:"email"`
		ParticipationStatus string `json:"participationStatus"`
	} `json:"participants"`
}

func (e *jmapEvent) toEvent() Event {
	out := Event{
		ID:           e.ID,
		CalendarID:   e.CalendarID,
		Title:        e.Title,
		Start:        e.Start,
		End:          e.End,
		Duration:     e.Duration,
		TimeZone:     e.TimeZone,
		AllDay:       e.IsAllDay,
		Location:     e.Location,
		Description:  e.Description,
		Status:       e.Status,
		Organizer:    e.Organizer,
		ChangedDates: len(e.RecurrenceOverrides),
		Updated:      e.Updated,
	}
	if len(e.RecurrenceRules) > 0 {
		out.RecurrenceRule = e.RecurrenceRules[0].Rule
	}
	keys := make([]string, 0, len(e.Participants))
	for k := range e.Participants {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(a, b int) bool { // "1", "2", ..., "10": numeric order
		na, ea := strconv.Atoi(keys[a])
		nb, eb := strconv.Atoi(keys[b])
		if ea == nil && eb == nil {
			return na < nb
		}
		return keys[a] < keys[b]
	})
	for _, k := range keys {
		p := e.Participants[k]
		out.Attendees = append(out.Attendees, Attendee{Email: p.Email, Name: p.Name, Status: p.ParticipationStatus})
	}
	return out
}

type getEventsResult struct {
	List     []jmapEvent `json:"list"`
	NotFound []string    `json:"notFound"`
}

// setError is a per-object failure in a /set response.
type setError struct {
	Type        string `json:"type"`
	Description string `json:"description"`
}

func (e setError) err(action string) error {
	if e.Type == "notFound" {
		return errors.New("no event with this id; find ids with list_events")
	}
	if e.Description == "" {
		return fmt.Errorf("could not %s the event (%s)", action, e.Type)
	}
	return fmt.Errorf("could not %s the event: %s", action, e.Description)
}

type eventSetResult struct {
	Created map[string]struct {
		ID string `json:"id"`
	} `json:"created"`
	Updated      map[string]json.RawMessage `json:"updated"`
	Destroyed    []string                   `json:"destroyed"`
	NotCreated   map[string]setError        `json:"notCreated"`
	NotUpdated   map[string]setError        `json:"notUpdated"`
	NotDestroyed map[string]setError        `json:"notDestroyed"`
}

// fetchEvent reads one event by id.
func (t *calendarTools) fetchEvent(ctx context.Context, id Identity, eventID string) (Event, error) {
	res, err := call[getEventsResult](ctx, t.jmap, id, "CalendarEvent/get", map[string]any{"ids": []string{eventID}})
	if err != nil {
		return Event{}, err
	}
	if len(res.List) == 0 {
		return Event{}, errors.New("no event with this id; find ids with list_events")
	}
	return res.List[0].toEvent(), nil
}

// ---------------------------------------------------------------- get_current_user

type currentUserOutput struct {
	Email  string `json:"email"`
	UserID int    `json:"user_id"`
}

func (t *calendarTools) currentUser(_ context.Context, id Identity, _ struct{}) (currentUserOutput, error) {
	return currentUserOutput{Email: id.Email, UserID: id.UserID}, nil
}

// ---------------------------------------------------------------- list_calendars

type listCalendarsOutput struct {
	Calendars []Calendar `json:"calendars"`
}

func (t *calendarTools) listCalendars(ctx context.Context, id Identity, _ struct{}) (listCalendarsOutput, error) {
	res, err := call[struct {
		List []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Description string `json:"description"`
			Color       string `json:"color"`
			Timezone    string `json:"timezone"`
			IsDefault   bool   `json:"isDefault"`
			IsReadOnly  bool   `json:"isReadOnly"`
		} `json:"list"`
	}](ctx, t.jmap, id, "Calendar/get", map[string]any{"ids": nil})
	if err != nil {
		return listCalendarsOutput{}, err
	}
	out := listCalendarsOutput{Calendars: make([]Calendar, 0, len(res.List))}
	for _, c := range res.List {
		out.Calendars = append(out.Calendars, Calendar{
			ID: c.ID, Name: c.Name, Description: c.Description, Color: c.Color,
			TimeZone: c.Timezone, IsDefault: c.IsDefault, ReadOnly: c.IsReadOnly,
		})
	}
	return out, nil
}

// ---------------------------------------------------------------- list_events

type listEventsInput struct {
	Start      string `json:"start" jsonschema:"range start, RFC 3339, e.g. 2026-12-20T00:00:00+05:30"`
	End        string `json:"end" jsonschema:"range end, RFC 3339, at most 366 days after start"`
	CalendarID string `json:"calendar_id,omitempty" jsonschema:"only this calendar (id from list_calendars); default: all calendars"`
	Limit      int    `json:"limit,omitempty" jsonschema:"most events to return, 1-200 (default 50)"`
}

type listEventsOutput struct {
	Events    []Event `json:"events"`
	Total     int     `json:"total" jsonschema:"events in the range, including those past the limit"`
	Truncated bool    `json:"truncated" jsonschema:"true when more events exist than were returned: narrow the range"`
}

func (t *calendarTools) listEvents(ctx context.Context, id Identity, in listEventsInput) (listEventsOutput, error) {
	start, end, err := parseRange(in.Start, in.End, maxEventRange)
	if err != nil {
		return listEventsOutput{}, err
	}
	limit := in.Limit
	if limit <= 0 {
		limit = defaultEventLimit
	}
	if limit > maxEventLimit {
		limit = maxEventLimit
	}
	filter := map[string]any{"after": start, "before": end}
	if in.CalendarID != "" {
		filter["calendarId"] = in.CalendarID
	}
	q, err := call[struct {
		IDs   []string `json:"ids"`
		Total int      `json:"total"`
	}](ctx, t.jmap, id, "CalendarEvent/query", map[string]any{"filter": filter, "limit": limit})
	if err != nil {
		return listEventsOutput{}, err
	}
	out := listEventsOutput{Events: []Event{}, Total: q.Total, Truncated: q.Total > len(q.IDs)}
	if len(q.IDs) == 0 {
		return out, nil
	}
	res, err := call[getEventsResult](ctx, t.jmap, id, "CalendarEvent/get", map[string]any{"ids": q.IDs})
	if err != nil {
		return listEventsOutput{}, err
	}
	for i := range res.List {
		out.Events = append(out.Events, res.List[i].toEvent())
	}
	return out, nil
}

// ---------------------------------------------------------------- get_event

type eventIDInput struct {
	ID string `json:"id" jsonschema:"event id from list_events"`
}

func (t *calendarTools) getEvent(ctx context.Context, id Identity, in eventIDInput) (Event, error) {
	if strings.TrimSpace(in.ID) == "" {
		return Event{}, errors.New("id is required")
	}
	return t.fetchEvent(ctx, id, strings.TrimSpace(in.ID))
}

// ---------------------------------------------------------------- create_event

type attendeeInput struct {
	Email string `json:"email" jsonschema:"email address"`
	Name  string `json:"name,omitempty" jsonschema:"display name"`
}

type createEventInput struct {
	Title          string          `json:"title"`
	Start          string          `json:"start" jsonschema:"RFC 3339 (2026-12-20T09:00:00+05:30), a local time read in time_zone (2026-12-20T09:00:00), or a date (2026-12-20) for an all-day event"`
	End            string          `json:"end,omitempty" jsonschema:"same formats as start; for an all-day event the day after the last day. Omit to use duration"`
	Duration       string          `json:"duration,omitempty" jsonschema:"ISO 8601 duration such as PT30M, used when end is omitted. With neither, a timed event lasts 1 hour and an all-day event 1 day"`
	TimeZone       string          `json:"time_zone,omitempty" jsonschema:"IANA time zone such as Asia/Kolkata (default UTC); ignored for all-day events"`
	AllDay         bool            `json:"all_day,omitempty"`
	CalendarID     string          `json:"calendar_id,omitempty" jsonschema:"calendar id from list_calendars (default: the default calendar)"`
	Description    string          `json:"description,omitempty"`
	Location       string          `json:"location,omitempty"`
	Attendees      []attendeeInput `json:"attendees,omitempty" jsonschema:"people to invite; each is emailed an invitation"`
	RecurrenceRule string          `json:"recurrence_rule,omitempty" jsonschema:"RFC 5545 RRULE without the RRULE: prefix, e.g. FREQ=WEEKLY;BYDAY=MO,WE;COUNT=10"`
}

func (t *calendarTools) createEvent(ctx context.Context, id Identity, in createEventInput) (Event, error) {
	if strings.TrimSpace(in.Title) == "" {
		return Event{}, errors.New("title is required")
	}
	start := eventTime(in.Start, in.AllDay)
	if start == "" {
		return Event{}, errors.New("start is required")
	}
	props := map[string]any{
		"title":    strings.TrimSpace(in.Title),
		"start":    start,
		"isAllDay": in.AllDay,
	}
	switch {
	case in.End != "":
		props["end"] = eventTime(in.End, in.AllDay)
	case in.Duration != "":
		props["duration"] = in.Duration
	default: // an end, not a duration: every reader of the event handles DTEND
		d := time.Hour
		if in.AllDay {
			d = 24 * time.Hour
		}
		end, err := shiftTime(start, d)
		if err != nil {
			return Event{}, err
		}
		props["end"] = end
	}
	if in.TimeZone != "" && !in.AllDay {
		props["timeZone"] = in.TimeZone
	}
	if in.CalendarID != "" {
		props["calendarId"] = in.CalendarID
	}
	if in.Description != "" {
		props["description"] = in.Description
	}
	if in.Location != "" {
		props["location"] = in.Location
	}
	if in.RecurrenceRule != "" {
		props["recurrenceRules"] = []map[string]string{{"rule": strings.TrimPrefix(in.RecurrenceRule, "RRULE:")}}
	}
	if len(in.Attendees) > 0 {
		p, err := participants(in.Attendees)
		if err != nil {
			return Event{}, err
		}
		props["participants"] = p
	}

	res, err := call[eventSetResult](ctx, t.jmap, id, "CalendarEvent/set", map[string]any{
		"create": map[string]any{"new": props},
	})
	if err != nil {
		return Event{}, err
	}
	if e, failed := res.NotCreated["new"]; failed {
		return Event{}, e.err("create")
	}
	created, ok := res.Created["new"]
	if !ok || created.ID == "" {
		return Event{}, errors.New("the event was not created")
	}
	return t.fetchEvent(ctx, id, created.ID)
}

// ---------------------------------------------------------------- update_event

type updateEventInput struct {
	ID             string           `json:"id" jsonschema:"event id from list_events"`
	Title          *string          `json:"title,omitempty"`
	Start          *string          `json:"start,omitempty" jsonschema:"same formats as in create_event"`
	End            *string          `json:"end,omitempty" jsonschema:"same formats as in create_event"`
	Duration       *string          `json:"duration,omitempty" jsonschema:"ISO 8601 duration such as PT45M"`
	TimeZone       *string          `json:"time_zone,omitempty" jsonschema:"IANA time zone"`
	AllDay         *bool            `json:"all_day,omitempty"`
	CalendarID     *string          `json:"calendar_id,omitempty" jsonschema:"move the event to this calendar"`
	Description    *string          `json:"description,omitempty"`
	Location       *string          `json:"location,omitempty"`
	Status         *string          `json:"status,omitempty" jsonschema:"CONFIRMED, TENTATIVE or CANCELLED"`
	Attendees      *[]attendeeInput `json:"attendees,omitempty" jsonschema:"replaces the whole attendee list; [] removes everyone"`
	RecurrenceRule *string          `json:"recurrence_rule,omitempty" jsonschema:"RFC 5545 RRULE; empty string makes it a single event"`
}

func (t *calendarTools) updateEvent(ctx context.Context, id Identity, in updateEventInput) (Event, error) {
	eventID := strings.TrimSpace(in.ID)
	if eventID == "" {
		return Event{}, errors.New("id is required")
	}
	allDay := in.AllDay != nil && *in.AllDay
	props := map[string]any{}
	setStr := func(key string, v *string) {
		if v != nil {
			props[key] = *v
		}
	}
	setStr("title", in.Title)
	setStr("duration", in.Duration)
	setStr("timeZone", in.TimeZone)
	setStr("calendarId", in.CalendarID)
	setStr("description", in.Description)
	setStr("location", in.Location)
	setStr("status", in.Status)
	if in.Start != nil {
		props["start"] = eventTime(*in.Start, allDay)
	}
	if in.End != nil {
		props["end"] = eventTime(*in.End, allDay)
	}
	if in.AllDay != nil {
		props["isAllDay"] = *in.AllDay
	}
	if in.RecurrenceRule != nil {
		rules := []map[string]string{}
		if r := strings.TrimPrefix(strings.TrimSpace(*in.RecurrenceRule), "RRULE:"); r != "" {
			rules = append(rules, map[string]string{"rule": r})
		}
		props["recurrenceRules"] = rules
	}
	if in.Attendees != nil {
		p, err := participants(*in.Attendees)
		if err != nil {
			return Event{}, err
		}
		props["participants"] = p
	}
	if len(props) == 0 {
		return Event{}, errors.New("nothing to change: give at least one field besides id")
	}

	res, err := call[eventSetResult](ctx, t.jmap, id, "CalendarEvent/set", map[string]any{
		"update": map[string]any{eventID: props},
	})
	if err != nil {
		return Event{}, err
	}
	if e, failed := res.NotUpdated[eventID]; failed {
		return Event{}, e.err("update")
	}
	if _, ok := res.Updated[eventID]; !ok {
		return Event{}, errors.New("the event was not updated")
	}
	return t.fetchEvent(ctx, id, eventID)
}

// ---------------------------------------------------------------- delete_event

type deleteEventOutput struct {
	ID      string `json:"id"`
	Deleted bool   `json:"deleted"`
}

func (t *calendarTools) deleteEvent(ctx context.Context, id Identity, in eventIDInput) (deleteEventOutput, error) {
	eventID := strings.TrimSpace(in.ID)
	if eventID == "" {
		return deleteEventOutput{}, errors.New("id is required")
	}
	res, err := call[eventSetResult](ctx, t.jmap, id, "CalendarEvent/set", map[string]any{
		"destroy": []string{eventID},
	})
	if err != nil {
		return deleteEventOutput{}, err
	}
	if e, failed := res.NotDestroyed[eventID]; failed {
		return deleteEventOutput{}, e.err("delete")
	}
	for _, d := range res.Destroyed {
		if d == eventID {
			return deleteEventOutput{ID: eventID, Deleted: true}, nil
		}
	}
	return deleteEventOutput{}, errors.New("the event was not deleted")
}

// ---------------------------------------------------------------- get_availability

type availabilityInput struct {
	Emails []string `json:"emails" jsonschema:"email addresses of the people to check (1-20)"`
	Start  string   `json:"start" jsonschema:"range start, RFC 3339"`
	End    string   `json:"end" jsonschema:"range end, RFC 3339, at most 62 days after start"`
}

// BusyPeriod is a time a person is not free.
type BusyPeriod struct {
	Start  string `json:"start" jsonschema:"RFC 3339, UTC"`
	End    string `json:"end" jsonschema:"RFC 3339, UTC"`
	Status string `json:"status,omitempty" jsonschema:"busy or tentative"`
}

// PersonAvailability is one person's busy periods, or why they could not be read.
type PersonAvailability struct {
	Email string       `json:"email"`
	Busy  []BusyPeriod `json:"busy"`
	Error string       `json:"error,omitempty" jsonschema:"set when this person's availability is not visible to the account"`
}

type availabilityOutput struct {
	People []PersonAvailability `json:"people"`
}

func (t *calendarTools) getAvailability(ctx context.Context, id Identity, in availabilityInput) (availabilityOutput, error) {
	if len(in.Emails) == 0 || len(in.Emails) > maxAvailability {
		return availabilityOutput{}, fmt.Errorf("give 1 to %d email addresses", maxAvailability)
	}
	start, end, err := parseRange(in.Start, in.End, 62*24*time.Hour)
	if err != nil {
		return availabilityOutput{}, err
	}
	out := availabilityOutput{People: make([]PersonAvailability, 0, len(in.Emails))}
	for _, email := range in.Emails {
		email = strings.ToLower(strings.TrimSpace(email))
		person := PersonAvailability{Email: email, Busy: []BusyPeriod{}}
		res, err := call[struct {
			List []struct {
				UTCStart   string `json:"utcStart"`
				UTCEnd     string `json:"utcEnd"`
				BusyStatus string `json:"busyStatus"`
			} `json:"list"`
		}](ctx, t.jmap, id, "Principal/getAvailability", map[string]any{"id": email, "utcStart": start, "utcEnd": end})
		if err != nil {
			person.Error = availabilityError(err)
			out.People = append(out.People, person)
			continue
		}
		for _, b := range res.List {
			person.Busy = append(person.Busy, BusyPeriod{Start: b.UTCStart, End: b.UTCEnd, Status: b.BusyStatus})
		}
		out.People = append(out.People, person)
	}
	return out, nil
}

// availabilityError explains a failed lookup of one person without failing the whole call.
func availabilityError(err error) string {
	if strings.HasPrefix(err.Error(), "notFound") { // JMAP hides people you may not see as notFound
		return "not visible: no calendar account, or they have not shared their availability with you"
	}
	return err.Error()
}

// ---------------------------------------------------------------- helpers

// parseRange checks an RFC 3339 range and returns it in UTC, as the JMAP methods expect.
func parseRange(startS, endS string, max time.Duration) (string, string, error) {
	start, err := time.Parse(time.RFC3339, strings.TrimSpace(startS))
	if err != nil {
		return "", "", errors.New("start must be an RFC 3339 date-time such as 2026-12-20T00:00:00Z")
	}
	end, err := time.Parse(time.RFC3339, strings.TrimSpace(endS))
	if err != nil {
		return "", "", errors.New("end must be an RFC 3339 date-time such as 2026-12-21T00:00:00Z")
	}
	if !end.After(start) {
		return "", "", errors.New("end must be after start")
	}
	if end.Sub(start) > max {
		return "", "", fmt.Errorf("the range is too long: at most %d days", int(max.Hours()/24))
	}
	return start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339), nil
}

const (
	dateLayout      = "2006-01-02"
	localTimeLayout = "2006-01-02T15:04:05"
)

// eventTime normalizes an event start/end: a bare date becomes midnight (the form the JMAP
// methods accept for all-day events); anything else is passed through for JMAP to validate.
func eventTime(s string, allDay bool) string {
	s = strings.TrimSpace(s)
	if _, err := time.Parse(dateLayout, s); err == nil {
		return s + "T00:00:00"
	}
	if allDay {
		if t, err := time.Parse(localTimeLayout, s); err == nil {
			return t.Format(dateLayout) + "T00:00:00"
		}
	}
	return s
}

// shiftTime adds d to an RFC 3339 or local date-time, keeping its form.
func shiftTime(s string, d time.Duration) (string, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Add(d).Format(time.RFC3339), nil
	}
	if t, err := time.Parse(localTimeLayout, s); err == nil {
		return t.Add(d).Format(localTimeLayout), nil
	}
	return "", errors.New("start must be RFC 3339 (2026-12-20T09:00:00+05:30), a local date-time (2026-12-20T09:00:00) or a date (2026-12-20)")
}

// participants turns attendees into JMAP participants (each expected to reply).
func participants(in []attendeeInput) (map[string]any, error) {
	out := make(map[string]any, len(in))
	seen := make(map[string]bool, len(in))
	for _, a := range in {
		email := strings.ToLower(strings.TrimSpace(a.Email))
		if !strings.Contains(email, "@") {
			return nil, fmt.Errorf("attendee %q is not an email address", a.Email)
		}
		if seen[email] {
			continue
		}
		seen[email] = true
		p := map[string]any{"email": email, "expectReply": true}
		if name := strings.TrimSpace(a.Name); name != "" {
			p["name"] = name
		}
		// Keys are zero-padded so the backend's sorted key order is the given order.
		out[fmt.Sprintf("%04d", len(seen))] = p
	}
	return out, nil
}
