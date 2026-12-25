# Changelog

All notable changes to CalDev. The version lives in one place, `internal/version/version.go`:
bump it and add an entry here in the same commit.

## 1.5.0 — 2026-12-25

### Added
- **JWT secret rotation**: `AUTH_JWT_SECRET_PREVIOUS` lists old secrets (comma-separated) that
  are still accepted for verification: login JWTs, OAuth access tokens (one derived key per
  secret), RSVP links and saved SMTP passwords encrypted with the JWT-derived key. Everything
  new is signed with `AUTH_JWT_SECRET`. Startup logs how many previous secrets are accepted.

### Changed
- `AUTH_JWT_SECRET` has no built-in default any more and must be at least 32 bytes; a short or
  placeholder value refuses to start (bypass only with `ALLOW_INSECURE_DEFAULTS=true`), an empty
  one always does.
- `docker-compose.yml`: Valkey now requires `REDIS_PASSWORD` (from `.env`; compose refuses to
  start without it) and CalDev's `REDIS_URL` carries it. Valkey stays on `127.0.0.1:6382`.

## 1.4.0 — 2026-12-24

### Added
- **Contacts** (migration `016`), stored as vCards in CalDev's own tables in every mode. Every
  account gets a "Contacts" address book.
  - **CardDAV** (RFC 6352) under `/dav/{tenant}/{user}/addressbooks/`, found through
    `/.well-known/carddav` and the principal's `addressbook-home-set`: Apple Contacts (macOS, iOS),
    Thunderbird, DAVx5 and other clients sync contacts with email + app password.
  - **JMAP Contacts** (RFC 9610): `AddressBook/*` and `ContactCard/*` with JSContact cards
    (RFC 9553), converted to and from the stored vCard; push updates on `/jmap/eventsource`.
  - **MCP tools** `list_address_books`, `search_contacts`, `get_contact`, `create_contact`,
    `update_contact` and `delete_contact`, run through JMAP Contacts like the calendar tools.
  - vCard 3.0 and 4.0 read with `github.com/emersion/go-vcard`. A card sent over CardDAV is stored
    byte for byte; a JMAP change rewrites only the vCard properties it touches.
  - Contacts deleted along with their address book are still reported destroyed by
    `ContactCard/changes`.
  - Every new default address book starts with one contact: Mulayam Singh, Software Engineer at
    Enjoys (mullayam06@outlook.com, +91 93063 73743, https://enjoys.in, note "enjoys.in"). Change it
    with `DEFAULT_CONTACT_NAME`, `_EMAIL`, `_PHONE`, `_ORG`, `_TITLE`, `_URL` and `_NOTE`; set name and
    email empty for none.

### Changed
- The MCP server describes itself as "<Brand> Calendar: read and manage your calendar and contacts."
- The CalDAV `OPTIONS` `DAV` header adds `addressbook, extended-mkcol`, and `Allow` adds `MKCOL`.

## 1.3.0 — 2026-12-24

### Added
- **`CALDEV_MODE`**: `airsend` (default, unchanged behaviour) or `standalone`. Standalone uses only
  CalDev's own tables and never calls Airsend: it does not read Airsend's `public.mail_accounts`
  or `account_settings`, does not copy Airsend mailboxes into CalDev and ignores `AIRSEND_INTERNAL_URL` and
  `AIRSEND_MCP_INTROSPECT_URL` (with a warning when they are set).
- **Standalone MCP API keys** (`GET`/`POST /api/mcp-keys`, `DELETE /api/mcp-keys/:id`, migration
  `014`): users create `as_mcp_` keys for Claude Code, Cursor and scripts. They are stored hashed in
  `caldev.mcp_keys` and checked in CalDev's database without a cache. Only served in standalone mode.
- **Drivers** (`internal/driver`, [docs/DRIVERS.md](docs/DRIVERS.md)): what depends on the host
  system (account directory, mail relay, MCP key check) is behind one interface, and
  `CALDEV_MODE` names the driver: `airsend` and `standalone` are built in, and another system can be
  connected with its own driver package. Behaviour of both modes is unchanged.
- **OAuth server in standalone** (migration `015`, [API Reference §9b](docs/API_REFERENCE.md)): Claude,
  ChatGPT and other MCP clients register themselves (RFC 7591), the user allows them on CalDev's
  sign-in page with email + app password, and the app gets 1-hour access tokens and rotating
  30-day refresh tokens (PKCE S256 required; reusing a code or a replaced refresh token ends the
  sign-in). Users see and disconnect apps at `/api/oauth-apps`.
- Standalone carries the same branding as airsend mode (defaults Airsend, powered by Enjoys): emails,
  `.ics`, MCP and the OAuth sign-in page.

### Changed
- `MCP_AUTHORIZATION_SERVERS` defaults to `https://api.airsend.in` in airsend mode and to
  `CALDEV_PUBLIC_URL` in standalone (CalDev's own OAuth server). An empty value still advertises none.
- `docker-compose.example.yml` runs with `CALDEV_MODE=standalone`.

### Removed
- `MCP_API_KEY_PREFIX`: MCP API keys always start with `as_mcp_`, in both modes.

## 1.2.0 — 2026-12-24

### Added
- **Per-calendar mail delivery** (`GET`/`PUT /api/calendars/:id/mail-delivery`, migration `013`):
  `auto` (the calendar's own SMTP server while it works, else airsend-api for Airsend accounts,
  else the server-wide SMTP server), or only one of `smtp`, `relay`, `system`.
- **Server-wide SMTP server** (`SMTP_HOST` and the other `SMTP_*` settings) so any account can send
  invitations, as `"<sender> via <SMTP_FROM_NAME>"` with `Reply-To` set to the sender.
- Settings for what was fixed to the Airsend deployment. The defaults are unchanged, so existing
  deployments need no change:
  - `BRAND_NAME` (`Airsend`), `BRAND_POWERED_BY` (`Enjoys`), `BRAND_URL` (`https://airsend.in`): email
    footer, `.ics` `PRODID` and MCP server info;
  - `CORS_DEFAULT_ORIGINS` (`https://airsend.in,https://calender.airsend.in`);
  - `MCP_ACCESS_TOKEN_KEY_LABEL` (`airsend:mcp:access-token:v1`) and `MCP_API_KEY_PREFIX` (`as_mcp_`).
- `cmd/token` (`/app/caldev-token` in the image): signs a login JWT for setups where no other service
  issues tokens.
- End-to-end test (`go run ./test/e2e`).

### Changed
- The email footer reads "Sent with Airsend Calendar · Powered by Enjoys" and the MCP server
  description ends in "Powered by Enjoys".
- `docker-compose.example.yml` is a complete local setup (PostgreSQL, Valkey, Mailpit, CalDev); it
  used a placeholder secret the server refuses and loaded only the first migration.

### Fixed
- Delivered invitation emails stayed `pending`: marking a message `sent` failed.
- `schema/full_init.sql` lacked the `calendars.mail_delivery` column.
- `.env.example` listed `REDIS_HOST` / `REDIS_PORT` / `REDIS_PASSWORD` / `REDIS_DB`, which are not
  read; the setting is `REDIS_URL`.
- A broken local file link in the Integration Guide.

## 1.1.0 — 2026-12-19

### Added
- **MCP server** at `POST /mcp` (streamable HTTP, stateless, JSON responses) so AI assistants such as
  Claude, ChatGPT, Claude Code and Cursor can use the calendar. Tools: `get_current_user`,
  `list_calendars`, `list_events`, `get_event`, `create_event`, `update_event`, `delete_event`,
  `get_availability`. They run through the JMAP methods, so locking, invitations, updates,
  cancellations and reminders behave exactly as in the app.
- OAuth protected-resource metadata (RFC 9728) at `/.well-known/oauth-protected-resource/mcp`; a
  request without valid credentials gets `401` pointing at it.
- `/mcp` accepts three kinds of `Authorization: Bearer` credential:
  - OAuth access tokens issued by airsend-api to connector apps (checked locally: signature with a
    key derived from `AUTH_JWT_SECRET` as HMAC-SHA256 of `airsend:mcp:access-token:v1`, issuer,
    audience `<CALDEV_PUBLIC_URL>/mcp`, scope `calendar`). No separate secret to configure, and the
    tokens never verify as Airsend logins;
  - personal API keys `as_mcp_...`, checked with airsend-api and cached for 60 seconds;
  - Airsend login JWTs, as for JMAP.
- Settings `MCP_ENABLED` (default `true`), `MCP_AUTHORIZATION_SERVERS`,
  `AIRSEND_MCP_INTROSPECT_URL`.
- `internal/version`: the single version constant, now reported in the `Server` header, `/health`,
  outgoing `User-Agent` headers and the MCP server info.

### Changed
- Go 1.25 (required by the MCP Go SDK); the Docker build image is `golang:1.25-alpine`.

## 1.0.0

First release: CalDAV (RFC 4791) and JMAP for Calendars, recurring events with overrides, iMIP
invitations and RSVP (web and email), reminders, ICS feeds and subscriptions, team availability
and calendar sharing, realtime updates over SSE, onboarding API keys, and calendar email through
airsend-api for Airsend accounts.
