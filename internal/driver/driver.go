// Package driver is what CalDev needs from the system its users come from. CALDEV_MODE names the
// driver; CalDev itself (calendars, CalDAV, JMAP, MCP, its own account table) is the same with
// every driver.
//
// Built in:
//
//	airsend     Airsend mailboxes become CalDev accounts, calendar emails of those accounts go
//	            through airsend-api, and as_mcp_ keys are checked by airsend-api (the default).
//	standalone  CalDev on its own: its own accounts only, no mail relay, as_mcp_ keys issued
//	            and checked by CalDev (/api/mcp-keys).
//
// To connect another system, write a package under internal/driver/<name> that calls Register
// in its init function, import it in cmd/server/drivers.go and set CALDEV_MODE=<name>. Each part
// of a Driver is optional: return nil for what the system does not have.
package driver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/enjoys-in/cal-dev/internal/config"
	"github.com/enjoys-in/cal-dev/internal/models"
)

// Driver connects CalDev to a host system.
type Driver interface {
	// Name is the CALDEV_MODE value.
	Name() string
	// Directory is the host system's account list, or nil when CalDev has only its own accounts.
	Directory() Directory
	// MailRelay sends calendar emails of accounts linked to the host system, or nil when there is
	// none (calendars then send with their own SMTP server or the server-wide one).
	MailRelay() MailRelay
	// MCPKeys checks personal MCP API keys (as_mcp_...), or nil when /mcp accepts no API keys.
	MCPKeys() *MCPKeys
}

// Deps is what a driver may use.
type Deps struct {
	Config *config.Config
	// DB is CalDev's database connection (search_path: CalDev's schema, then public).
	DB *sql.DB
	// Keys looks up MCP keys CalDev issued (caldev.mcp_keys).
	Keys KeyStore
	// Resource is the MCP endpoint URL (<CALDEV_PUBLIC_URL>/mcp), the audience of API keys.
	Resource string
}

// KeyStore is CalDev's own MCP key table.
type KeyStore interface {
	// LookupMCPKey returns the active key and its owner's email; nil for an unknown, revoked or
	// expired key.
	LookupMCPKey(ctx context.Context, key string) (*models.MCPKey, string, error)
}

// ----- Directory ---------------------------------------------------------------------------

// HostAccount is an account of the host system.
type HostAccount struct {
	ID         int    // becomes the CalDev account id: keep it stable
	Email      string // lower case
	Name       string
	TenantName string
	Type       string // USER, ...
	Status     string // upper case; ACTIVE may use CalDev
	// CalendarEnabled says the host system lets this account use the calendar.
	CalendarEnabled bool
}

// Usable reports whether the account may use CalDev.
func (a *HostAccount) Usable() bool {
	return a != nil && a.Status == "ACTIVE" && a.CalendarEnabled
}

// ErrNoDirectory is returned by a Directory whose host system is not there (for example its
// tables do not exist): CalDev then acts as if there were no directory.
var ErrNoDirectory = errors.New("driver: host directory is not available")

// Directory finds accounts of the host system. CalDev copies a usable host account into its own
// table the first time the email signs in or is invited (account_origin 'internal', same id),
// and checks it again on sign-in.
type Directory interface {
	// LookupEmail returns the host account with this (lower-case) email: a usable one when
	// there are several. nil when the host system has none.
	LookupEmail(ctx context.Context, email string) (*HostAccount, error)
	// LookupID returns the host account with this id, nil when it is gone.
	LookupID(ctx context.Context, id int) (*HostAccount, error)
}

// ----- Mail relay --------------------------------------------------------------------------

// MailRelay sends a calendar email for an account linked to the host system. A *SendError tells
// CalDev whether to retry; any other error is retried.
type MailRelay interface {
	SendCalendarMail(ctx context.Context, mail *CalendarMail) error
}

// Person is a name + email.
type Person struct {
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
}

// Sender is the host account the email is sent from.
type Sender struct {
	AccountID int    `json:"account_id"`
	Email     string `json:"email"`
	Name      string `json:"name,omitempty"`
}

// Attendee is one guest of the event.
type Attendee struct {
	Email  string `json:"email"`
	Name   string `json:"name,omitempty"`
	Role   string `json:"role,omitempty"`
	Status string `json:"status,omitempty"`
}

// Event is the part of the event the email shows.
type Event struct {
	UID            string     `json:"uid"`
	Sequence       int        `json:"sequence"`
	Summary        string     `json:"summary"`
	Description    string     `json:"description,omitempty"`
	Location       string     `json:"location,omitempty"`
	MeetingURL     string     `json:"meeting_url,omitempty"`
	Start          string     `json:"start"`
	End            string     `json:"end,omitempty"`
	AllDay         bool       `json:"all_day"`
	TimeZone       string     `json:"time_zone,omitempty"`
	RecurrenceRule string     `json:"recurrence_rule,omitempty"`
	Organizer      string     `json:"organizer,omitempty"`
	Attendees      []Attendee `json:"attendees,omitempty"`
}

// RSVP holds the one-click answer links of CalDev's public RSVP page for this recipient.
type RSVP struct {
	AcceptURL    string `json:"accept_url"`
	TentativeURL string `json:"tentative_url"`
	DeclineURL   string `json:"decline_url"`
}

// AddToCalendar holds the "Add to calendar" links of an invitation: prefilled Google Calendar
// and Outlook.com pages, and a download of the event's .ics (Apple Calendar and other apps).
type AddToCalendar struct {
	GoogleURL  string `json:"google_url"`
	OutlookURL string `json:"outlook_url"`
	ICSURL     string `json:"ics_url"`
}

// CalendarMail is one calendar email (version 1). As JSON it is the body airsend-api's
// POST /internal/calendar/mail takes.
type CalendarMail struct {
	Version   int    `json:"version"`
	MessageID string `json:"message_id"` // scheduling_messages.id — idempotency key
	Type      string `json:"type"`       // invitation | update | cancellation | reply
	Method    string `json:"method"`     // REQUEST | CANCEL | REPLY
	TenantID  int    `json:"tenant_id"`
	Sender    Sender `json:"sender"`
	Recipient Person `json:"recipient"`
	Event     Event  `json:"event"`
	ICS       string `json:"ics"`
	RSVP      *RSVP  `json:"rsvp,omitempty"`
	Attempt   int    `json:"attempt"`
	CreatedAt string `json:"created_at"`
	// REQUEST only
	AddToCalendar *AddToCalendar `json:"add_to_calendar,omitempty"`
}

// SendError is a failed send. Retryable says whether trying again later can help; RetryAfter
// is the relay's hint (0 = none).
type SendError struct {
	Relay      string // shown in messages, e.g. "airsend"
	Status     int    // HTTP status, 0 when there was no answer
	Retryable  bool
	RetryAfter time.Duration
	Message    string
}

func (e *SendError) Error() string {
	relay := e.Relay
	if relay == "" {
		relay = "relay"
	}
	if e.Status == 0 {
		return relay + ": " + e.Message
	}
	return fmt.Sprintf("%s: HTTP %d: %s", relay, e.Status, e.Message)
}

// ----- MCP API keys ------------------------------------------------------------------------

// KeyInfo is the answer about an MCP API key. Inactive (the zero value) means refuse it.
type KeyInfo struct {
	Active bool
	Email  string    // the account the key acts as
	Scope  string    // space-separated; must include "calendar"
	Exp    time.Time // zero = no expiry
}

// MCPKeys checks as_mcp_ keys.
type MCPKeys struct {
	// Check answers for one key. An error means the check could not be made (the request fails
	// with 500, not 401, so clients keep a valid key), not that the key is bad.
	Check func(ctx context.Context, key string) (KeyInfo, error)
	// Cache lets CalDev keep answers for a short time (60 s active, 15 s inactive): for a remote
	// check. Off for a local one, so a revoked key stops at once.
	Cache bool
	// Issue: CalDev issues the keys, and users manage them at /api/mcp-keys.
	Issue bool
}

// ----- Registry ----------------------------------------------------------------------------

// Factory builds a driver.
type Factory func(Deps) (Driver, error)

var (
	mu        sync.RWMutex
	factories = map[string]Factory{}
)

// Register makes a driver available under name (lower case). It panics on a duplicate name.
func Register(name string, f Factory) {
	mu.Lock()
	defer mu.Unlock()
	name = strings.ToLower(name)
	if _, dup := factories[name]; dup {
		panic("driver: " + name + " registered twice")
	}
	factories[name] = f
}

// Names lists the registered drivers.
func Names() []string {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]string, 0, len(factories))
	for n := range factories {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Open builds the driver called name.
func Open(name string, deps Deps) (Driver, error) {
	mu.RLock()
	f := factories[strings.ToLower(name)]
	mu.RUnlock()
	if f == nil {
		return nil, fmt.Errorf("driver: unknown CALDEV_MODE %q (available: %s)", name, strings.Join(Names(), ", "))
	}
	return f(deps)
}

// OAuthIssuer is implemented by a driver whose users sign in to CalDev itself (with an app
// password), so CalDev runs its own OAuth authorization server for MCP clients
// (internal/oauthserver). It is served when MCP_AUTHORIZATION_SERVERS lists CALDEV_PUBLIC_URL,
// which is the default for such a driver.
type OAuthIssuer interface {
	IssuesOAuth() bool
}
