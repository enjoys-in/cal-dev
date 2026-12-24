# Drivers

A driver connects CalDev to the system its users come from. `CALDEV_MODE` picks it. Calendars,
CalDAV, JMAP, MCP and CalDev's own account table work the same with every driver. The driver
only decides three things:

| Part | Question it answers | `airsend` (default) | `standalone` |
|---|---|---|---|
| `Directory()` | Where do accounts come from besides CalDev's own table? | Airsend mailboxes (`public.mail_accounts`, calendar switch in `public.account_settings`) | none |
| `MailRelay()` | Who sends the calendar emails of those accounts? | airsend-api (`AIRSEND_INTERNAL_URL`, signed) | none: calendars use their own SMTP server or `SMTP_HOST` |
| `MCPKeys()` | Who checks `as_mcp_` API keys on `/mcp`? | airsend-api (introspection), cached 60 s | CalDev (`caldev.mcp_keys`), no cache; users manage keys at `/api/mcp-keys` |

Any part may be `nil`. The contract is in [`internal/driver/driver.go`](../internal/driver/driver.go).

A driver may also implement `driver.OAuthIssuer` (`IssuesOAuth() bool`). This says its users sign in to CalDev itself with
an app password, so CalDev runs its own OAuth server for MCP clients (`/oauth/*`, see
[API Reference §9b](API_REFERENCE.md)). `standalone` does this. `airsend` does not: airsend-api is the OAuth server there.

## How CalDev uses each part

**Directory.** The first time an email signs in, is onboarded or is invited, CalDev asks
`LookupEmail`. If the host account is usable (`Status` `ACTIVE` and `CalendarEnabled`), CalDev
copies it into its own table with the same id and `account_origin` `internal`. On every sign-in
of an internal account, CalDev asks `LookupID` and refuses the account if it is gone, not active
or has the calendar turned off. CalDev never writes to the host system. Return
`driver.ErrNoDirectory` when the host system is not reachable in a way that means "there is none"
(for example its tables are missing). CalDev then acts as if there were no directory.

**Mail relay.** For a calendar in `auto` or `relay` mail delivery whose sender is an internal
account, CalDev builds a `driver.CalendarMail` (the event, the `.ics`, RSVP and add-to-calendar
links) and calls `SendCalendarMail`. Return `nil` when accepted. Return a `*driver.SendError`
with `Retryable: false` for a final refusal, which marks the email failed. Any other error is
retried (5 m, 10 m, 15 m, 25 m, 1 h), with `RetryAfter` as a hint. Use `MessageID` as the
idempotency key: a retry sends the same id.

**MCP keys.** For a bearer token starting with `as_mcp_`, CalDev calls `Check`. An inactive
answer gives `401`. An error gives `500`, so clients do not drop a valid key while the check is
down. `Scope` must include `calendar`, and `Email` must belong to an active CalDev account.
Set `Cache` for a remote check. Set `Issue` if CalDev should issue the keys itself (serves
`/api/mcp-keys`).

## Writing a driver

1. Add a package under `internal/driver/<name>`. Implement `driver.Driver` and register it:

   ```go
   package acme

   func init() { driver.Register("acme", New) }

   func New(deps driver.Deps) (driver.Driver, error) {
       // deps.Config: all settings; deps.DB: CalDev's database; deps.Keys: CalDev's MCP key table;
       // deps.Resource: <CALDEV_PUBLIC_URL>/mcp
       return &Driver{...}, nil
   }
   ```

2. Import it in [`cmd/server/drivers.go`](../cmd/server/drivers.go):

   ```go
   _ "github.com/enjoys-in/cal-dev/internal/driver/acme"
   ```

3. Start with `CALDEV_MODE=acme`. An unknown name stops the server and lists the available
   drivers.

The built-in drivers are short and are good starting points:
[`internal/driver/airsend`](../internal/driver/airsend/airsend.go) (SQL directory, HTTP relay,
HTTP key check) and [`internal/driver/standalone`](../internal/driver/standalone/standalone.go).
