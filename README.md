# CalDev — CalDAV + JMAP Calendar Server

Production-grade calendar server written in Go with [Fiber](https://gofiber.io), PostgreSQL, and Valkey.

Supports Apple Calendar, Thunderbird, Google Calendar interop, and modern JMAP clients — and address books over
CardDAV and JMAP Contacts (Apple Contacts, Thunderbird, DAVx5).

## Architecture

```
                   ┌─────────────────────────────────────────┐
                   │               Client Tier               │
                   │  - Web Client (imap-web)                │
                   │  - CalDAV Clients (Apple / Thunderbird) │
                   │  - External ICS Subscriptions (Outlook) │
                   └────────────────────┬────────────────────┘
                                        │ HTTP / HTTPS (Port 8443)
                                        ▼
┌─────────────────────────────────────────────────────────────────────────────────┐
│                           CalDev Server (Go / Fiber)                            │
├───────────────────────┬─────────────────────────┬───────────────────────────────┤
│   CalDAV Subsystem    │     JMAP Subsystem      │        REST / Sync API        │
│   (RFC 4791 / 4918)   │   (RFC 8620 / Calendar) │  (Feeds, Availability, Share) │
├───────────────────────┴─────────────────────────┴───────────────────────────────┤
│                               Auth Middleware                                   │
│            JWT (Shared Issuer/Secret)  |  App Passwords (Basic Auth)            │
├─────────────────────────────────────────────────────────────────────────────────┤
│                               Core Engines                                      │
│  - Recurrence Engine: RRULE, EXDATE, RDATE & RECURRENCE-ID Overrides            │
│  - Scheduling Engine: RFC 6638 Internal Fan-out & External iMIP                 │
│  - Reminders Daemon: 24h Window Sweeper & Countdown Milestones (15m, 10m, 5m, 0m│
│  - Live Realtime Engine: SSE EventSource Stream                                 │
└───────────────┬─────────────────────────────────────────────────┬───────────────┘
                │                                                 │
                ▼                                                 ▼
┌───────────────────────────────┐               ┌─────────────────────────────────┐
│     PostgreSQL 16+ Store      │               │    Valkey / Redis (Port 6379)   │
├───────────────────────────────┤               ├─────────────────────────────────┤
│ calendars              │               │ Job Queue (LPUSH / BRPOP):      │
│ events                 │               │  - Delayed Countdown Reminders  │
│ sync_changes           │               │  - Periodic 1h Window Sweeps    │
│ caldev_reminder_deliv.        │               │  - Scheduling Email Generation  │
│ caldev_scheduling_msgs        │               ├─────────────────────────────────┤
│ caldev_subscriptions          │               │ Reminders: Postgres NOTIFY →    │
│ public.mail_accounts (shared) │               │  SSE `reminder` event           │
└───────────────────────────────┘               │  (mail: HTTP to airsend-api)    │
                                                └────────────────┬────────────────┘
                                                                 │
                                                                 ▼
                                                ┌─────────────────────────────────┐
                                                │   External Mail / SMTP Worker   │
                                                │  (Processes .ics invites &      │
                                                │   sends email to invitees)      │
                                                └─────────────────────────────────┘
```

## Documentation & Guides

Comprehensive guides for development, architecture, and client/service integration:

| Document | Purpose |
|---|---|
| [**Architecture Specification**](docs/ARCHITECTURE.md) | In-depth topology, database schemas, recurrence engine, reminder daemon, and attendee fan-out. |
| [**Integration Guide**](docs/INTEGRATION_GUIDE.md) | How to integrate CalDev with web apps, external mail relays, push workers, and CalDAV clients. |
| [**Drivers**](docs/DRIVERS.md) | What `CALDEV_MODE` (airsend, standalone) changes and how to connect CalDev to your own system with a driver. |
| [**Full API Reference**](docs/API_REFERENCE.md) | Complete endpoint specifications, data models, app passwords, subscriptions, and error codes. |
| [**UI Integration Guide**](docs/UI_GUIDE.md) | Complete frontend manual: sign-in, JMAP calls, recurrence overrides, free/busy, and SSE stream. |
| [**API Guide**](API_GUIDE.txt) | Detailed reference for REST, JMAP, and WebDAV routes and payloads. |

## Key Features

- **CalDAV** — Full RFC 4791/4918 (PROPFIND, PROPPATCH, REPORT, MKCALENDAR, PUT, DELETE, MOVE, COPY, LOCK/UNLOCK)
- **JMAP** — RFC 8620 session + API (CalendarEvent/get, set, query, changes; Calendar/get, set)
- **Contacts** — CardDAV (RFC 6352) and JMAP Contacts (RFC 9610, JSContact cards per RFC 9553/9555) over the same address books; vCard 3.0/4.0 parsed with [go-vcard](https://github.com/emersion/go-vcard), stored byte for byte, with sync tokens and push
- **Recurrence & Series Engine** — Full RFC 5545 recurrence (`FREQ`, `INTERVAL`, `COUNT`, `UNTIL`, `BYDAY`, `EXDATE`, `RDATE`) with single-occurrence modifications and cancellations (`RECURRENCE-ID` overrides)
- **Server-Side Background Reminders** — Built-in background daemon evaluating upcoming events in a strict 24-hour window $[NOW(), NOW() + 24\text{ hours}]$, scheduling countdown milestone alerts (15m, 10m, 5m, 0m) as `reminder` events on the SSE stream
- **Dual Sweeper & Triggering** — 1-hour periodic safety sweep ticker + instant on-demand scheduling when events are created or updated
- **Attendee Fan-Out & Role Demarcation** — Local attendees get meetings directly in their calendar via `deliverLocal`; external attendees have `.ics` invites sent the way the calendar chooses (`/api/calendars/:id/mail-delivery`): `auto` (its own SMTP server, else the mail relay for linked accounts, else the server SMTP), or only one of `smtp`, `relay`, `system`
- **1 Calendar Per Email** — Enforces single-calendar-per-account architecture with onboarding ("Start Using Calendar") and customizable feature settings
- **Multi-tenant** — Full tenant isolation; `mail_accounts.id` serves as both user ID and tenant ID
- **Own accounts** — `caldev.mail_accounts`: Airsend mailboxes are copied in (same id and email) on first use while the calendar is enabled; external accounts exist only there. `public.mail_accounts` is read, never written
- **App Passwords** — CalDAV clients use `email + app-password` for Basic Auth
- **JWT** — Shared secret & issuer with your other services
- **Background Jobs** — Valkey-backed queue with retry, dead-letter, delayed scheduling
- **Sync Tokens** — Efficient delta sync for CalDAV clients
- **ICS Feeds** — Read-only `.ics` feed endpoints for Outlook, Google Calendar, Apple subscription
- **External Calendar Import** — Subscribe to Google Calendar, Outlook, or any ICS URL — events synced automatically
- **One-Command Build & Deploy** — Automated `build.sh` script (builds fresh image, stops old container, runs new container with `.env`)

## Project Structure

```
cal-dev/
├── cmd/
│   ├── server/main.go           # Entry point, routing, graceful shutdown
│   ├── token/main.go            # Signs a login JWT (setups without a token issuer, local testing)
│   └── demo/demo.go             # Standalone demo (no external deps)
├── docs/
│   ├── API_REFERENCE.md         # Complete endpoint specifications, models & payloads
│   ├── ARCHITECTURE.md          # Complete architectural specification & schemas
│   ├── DRIVERS.md               # Drivers: what CALDEV_MODE changes, writing your own
│   ├── INTEGRATION_GUIDE.md     # Client and service integration manual
│   └── UI_GUIDE.md              # Frontend UI integration guide
├── internal/
│   ├── auth/auth.go             # JWT (shared issuer) + app password auth + tenant resolution
│   ├── availability/            # Team availability & free/busy calculations
│   ├── caldav/handler.go        # All WebDAV/CalDAV method handlers
│   ├── carddav/                 # CardDAV address books (RFC 6352)
│   ├── config/config.go         # Environment-based configuration
│   ├── driver/                  # Host system drivers (CALDEV_MODE): airsend, standalone
│   ├── feeds/handler.go         # ICS feed endpoints for Outlook/Google/Apple
│   ├── ics/ics.go               # RFC 5545 ICS parser & generator
│   ├── jmap/                    # JMAP session + API handlers (calendars, contacts)
│   ├── jscontact/               # vCard ⇄ JSContact (RFC 9553/9555)
│   ├── mcpserver/               # MCP endpoint (/mcp): bearer auth + calendar and contact tools over JMAP
│   ├── jobs/
│   │   ├── queue.go             # Valkey-backed job queue (LPUSH/BRPOP)
│   │   └── worker.go            # Worker pool with 1h maintenance sweep & retry
│   ├── middleware/middleware.go  # Security, rate limiting, CORS, auth
│   ├── models/models.go         # Domain models
│   ├── realtime/                # SSE stream (/jmap/eventsource)
│   ├── recurrence/              # Series expansion & RECURRENCE-ID overrides
│   ├── scheduling/              # RFC 6638 fan-out, deliverLocal, & reminder scheduler
│   ├── store/store.go           # PostgreSQL repository layer & reminder queries
│   ├── sync/                    # Sync engine for external calendar feeds
│   ├── vcard/                   # vCard parsing and checks (go-vcard)
│   └── xmlutil/xmlutil.go       # WebDAV XML parsing & response generation
├── migrations/
│   ├── 001_init.sql                 # Full CalDev schema
│   ├── 002_sharing_realtime.sql     # Availability & calendar shares, LISTEN/NOTIFY
│   ├── 003_recurrence_overrides.sql # One row per RECURRENCE-ID override
│   ├── 004_reminders.sql            # Reminder deliveries deduplication table
│   ├── 005_calendar_byo_smtp.sql    # Per-calendar BYO SMTP settings
│   ├── 006_change_log_fixes.sql     # Change log: calendar delete/move, ordered ids
│   ├── 007_onboarding_api_keys.sql  # Onboarding API keys (hashed, domain-scoped)
│   ├── 008_mail_accounts_email_lower.sql # Index for case-insensitive account lookups
│   ├── 009_drop_table_prefix.sql    # caldev_ prefix dropped (own schema)
│   ├── 010_caldev_mail_accounts.sql # CalDev's own accounts table
│   ├── 011_sync_token_prefix.sql    # Sync tokens keep their calendar's prefix
│   ├── 012_initial_sync_token.sql   # Creation sync token stays valid
│   ├── 013_calendar_mail_delivery.sql # Per-calendar invitation mail route
│   ├── 014_mcp_keys.sql             # Standalone MCP API keys
│   ├── 015_oauth.sql                # Standalone OAuth server
│   └── 016_contacts.sql             # Address books, contacts, contact change log
├── schema/
│   └── full_init.sql            # The whole schema in its final state, in one file, for new databases
├── test/e2e/                    # End-to-end test (go run ./test/e2e)
├── build.sh                     # Automated build, stop-old, run-new deployment
├── run.sh                       # Quick run script
├── docker-compose.yml           # Valkey + CalDev (database elsewhere, settings from .env)
├── docker-compose.example.yml   # PostgreSQL + Valkey + Mailpit + CalDev, for local use
├── Dockerfile                   # Multi-stage production build
└── .env.example                 # Environment configuration template
```

## Prerequisites

- Go 1.25+
- PostgreSQL 14+
- Valkey 8+ (or Redis 7+ — wire-compatible)
- Optional: the mail system's `public.mail_accounts` (+ `public.account_settings`) — internal accounts are copied from it

## Quick Start

### 1. Standalone Container Deployment (`build.sh`)

Automated one-command deployment that builds the image first, stops the old container, and starts the new container with `.env`:

```bash
# Configure environment (copy and adjust secrets/DB host)
cp .env.example .env

# Build new image, stop old container, and run new container
./build.sh
```

### 2. Docker Compose (CalDev + local Valkey, database elsewhere)

```bash
# Put the shared JWT secret in .env (compose refuses to start without it; never hard-code it in
# docker-compose.yml — it is shared with the mail services)
echo 'AUTH_JWT_SECRET=your-shared-secret' >> .env
# Valkey's password (CalDev's REDIS_URL is built from it)
echo "REDIS_PASSWORD=$(openssl rand -hex 32)" >> .env

# Start everything
docker compose up --build -d
```

Valkey requires `REDIS_PASSWORD` from `.env` (compose refuses to start without it; use a hex value such as `openssl rand -hex 32` so it can sit in the `REDIS_URL` compose builds for CalDev). It is published on `127.0.0.1:6382` only, because Docker's published ports bypass host firewalls such as ufw; from the host use `redis://:$REDIS_PASSWORD@127.0.0.1:6382/0`.

### 3. Run everything with Docker Compose (PostgreSQL, Valkey, Mailpit, CalDev)

[`docker-compose.example.yml`](docker-compose.example.yml) starts a complete local setup. Every
email CalDev sends lands in [Mailpit](https://mailpit.axllent.org) instead of a real inbox.

```bash
export AUTH_JWT_SECRET=$(openssl rand -hex 32)
docker compose -f docker-compose.example.yml up -d --build
```

CalDev listens on `http://localhost:8443`; sent emails show up at `http://localhost:8025`.

Without a mail system issuing tokens, sign one with `caldev-token` (built into the image from
[`cmd/token`](cmd/token/main.go)), then create the account and an app password for CalDAV clients:

```bash
TOKEN=$(docker compose -f docker-compose.example.yml exec caldev /app/caldev-token -email alice@example.com)
H=(-H "Authorization: Bearer $TOKEN" -H "X-App-Name: curl" -H "X-App-Version: 1" -H "Content-Type: application/json")

# create the account and its default calendar
curl -s "${H[@]}" -d '{"name": "Alice"}' http://localhost:8443/api/users/onboard

# an app password for Apple Calendar, Thunderbird, DAVx5, ... (shown once)
curl -s "${H[@]}" -d '{"label": "Laptop"}' http://localhost:8443/api/app-passwords/
```

Outside Docker: `go run ./cmd/token -email alice@example.com` (signs with `AUTH_JWT_SECRET`, never a previous secret), with `AUTH_JWT_SECRET` and
`AUTH_JWT_ISSUER` in the environment. Anyone holding the secret can sign in as any account.

### 4. Manual Setup

```bash
# Clone and build
git clone https://github.com/enjoys-in/cal-dev.git
cd cal-dev
go build -o caldev ./cmd/server

# Configure (copy and edit)
cp .env.example .env

# Start (run from the repo root: migrations in ./migrations are applied automatically at startup,
# and startup stops if one is missing or fails)
./caldev
```

**Optional — new empty database in one step.** Instead of letting the server run the migrations one by one, load the whole schema first. It records migrations 001–008 as applied, so the server then runs only newer ones:

```bash
psql -U caldev -d caldev -v ON_ERROR_STOP=1 -f schema/full_init.sql
```

`schema/full_init.sql` is the **raw final-state** schema in the `caldev` schema: every table created once with its final columns, types and indexes (no ALTER steps), plus functions and triggers. It contains no migration history table and no list of applied migrations — when the server starts on a database built from it, it recognises that (the history is empty but the tables exist), records the original migrations 001–008 as applied by itself, and runs only the later ones. It is safe to run again. When a migration changes the schema, change the table in this file to its new final shape (don't append the change).

### 5. Demo Mode (no external dependencies)

```bash
go run cmd/demo/demo.go
```

Runs an in-memory demo that tests the ICS parser, auth, and prints sample CalDAV/JMAP responses.

## Configuration

All configuration via environment variables. See `.env.example` for the full list.

| Variable | Default | Description |
|---|---|---|
| `CALDEV_MODE` | `airsend` | `airsend`: runs with Airsend (mail accounts, mail relay, `as_mcp_` keys checked by airsend-api). `standalone`: uses only CalDev's own tables and never calls Airsend; users create `as_mcp_` keys at `/api/mcp-keys`, checked in CalDev's database. Another value names your own driver: see [Drivers](docs/DRIVERS.md) |
| `SERVER_PORT` | `8443` | HTTP listen port |
| `DB_HOST` | `localhost` | PostgreSQL host |
| `DB_SCHEMA` | `caldev` | CalDev's own schema, first on `search_path` (then `public`). On start, CalDev objects an older version left in `public` are moved into it (`ALTER … SET SCHEMA`: data kept, nothing dropped) |
| `CALDEV_PUBLIC_URL` | `https://calender.airsend.in` | Public base URL used for RSVP links in emails, feeds and the JMAP session URLs. **Set it for any other deployment.** A localhost URL makes the server a dev server, which allows CORS from any localhost port |
| `CALDEV_SMTP_ENCRYPTION_KEY` | — | Key for encrypting BYO SMTP passwords. When unset, a key derived from `AUTH_JWT_SECRET` is used (after a rotation, saved passwords still decrypt while the old secret is in `AUTH_JWT_SECRET_PREVIOUS`, and are re-encrypted when next saved). Passwords saved before the key was set still decrypt |
| `SMTP_HOST` | — | Server-wide SMTP server: the last step of a calendar's `auto` mail delivery, or the only one for `system`. Off while empty. Emails go out From `"<sender> via SMTP_FROM_NAME" <SMTP_FROM_EMAIL>` with Reply-To the sender |
| `SMTP_PORT` / `SMTP_ENCRYPTION` | `587` / by port | Encryption: empty (465 ssl, 587 starttls), `none`, `ssl` or `starttls` |
| `SMTP_USERNAME` / `SMTP_PASSWORD` | — | Sign-in for the server-wide SMTP server (none when empty) |
| `SMTP_FROM_EMAIL` / `SMTP_FROM_NAME` | — / `Calendar` | Sender address (required with `SMTP_HOST`; its domain must allow this server to send) and the name after "via" |
| `MAIL_RELAY_LABEL` | `Mail relay` | Name users see for the mail relay option of a calendar's mail delivery |
| `CORS_ALLOWED_ORIGINS` | — | Extra allowed browser origins, comma-separated, exact match |
| `CORS_DEFAULT_ORIGINS` | `https://airsend.in,https://calender.airsend.in` | Origins allowed besides `CORS_ALLOWED_ORIGINS` and the local dev ports. Set it to an empty value for a deployment that is not airsend.in |
| `TRUSTED_PROXIES` | loopback + private ranges | IPs/CIDRs of reverse proxies whose client-IP header is trusted (rate limiting, logs) |
| `PROXY_HEADER` | `X-Forwarded-For` | Header the reverse proxy puts the client IP in |
| `REDIS_URL` | `redis://localhost:6379/0` | Valkey/Redis server (`redis://:password@host:6379/0`) |
| `AUTH_JWT_SECRET` | — | **Required**, no default. Same secret as your mail/auth services (airsend-api `JWT_SECRET_TOKEN`). The server refuses to start if it is empty, shorter than 32 bytes or a known placeholder (`change-me-in-production`, `test`, …); short/placeholder values only pass with `ALLOW_INSECURE_DEFAULTS=true` (local development) |
| `AUTH_JWT_SECRET_PREVIOUS` | — | Rotation: comma-separated old secrets, accepted for **verification only** — login JWTs, OAuth access tokens (one derived key per secret), RSVP links, and decrypting saved SMTP passwords. Everything new is signed with `AUTH_JWT_SECRET`. Startup logs how many are accepted. Remove an entry once what it signed has expired |
| `AUTH_JWT_ISSUER` | — | JWT issuer to enforce (shared with other services). Strongly recommended |
| `AUTH_REQUIRE_EXP` | `true` | Reject tokens without an `exp` claim. Set `false` only if your auth system issues non-expiring tokens |
| `ALLOW_INSECURE_DEFAULTS` | `false` | Local development only: turn the startup security errors into warnings |
| `AVAILABILITY_ORG_VISIBLE` | `false` | Let users with the same non-empty `mail_accounts.tenant_name` see each other's free/busy without an explicit share. Only enable if `tenant_name` really identifies an organisation |
| `SSE_HEARTBEAT_SECONDS` | `20` | Keep-alive interval for `/jmap/eventsource` |
| `MCP_ENABLED` | `true` | Serve the MCP endpoint `/mcp` and its OAuth protected-resource metadata |
| `MCP_AUTHORIZATION_SERVERS` | `https://api.airsend.in` (airsend mode), `CALDEV_PUBLIC_URL` (standalone) | Comma-separated OAuth authorization server issuer URLs: listed as `authorization_servers` in `/.well-known/oauth-protected-resource/mcp` and accepted as the `iss` of OAuth access tokens. In standalone, listing `CALDEV_PUBLIC_URL` turns on CalDev's own OAuth server (`/oauth/*`). Set it to an empty value to advertise none |
| `AIRSEND_MCP_INTROSPECT_URL` | derived from `AIRSEND_INTERNAL_URL` | airsend-api route that checks `as_mcp_` API keys (airsend mode only) |
| `MCP_ACCESS_TOKEN_KEY_LABEL` | `airsend:mcp:access-token:v1` | Label of the OAuth access-token key, `HMAC-SHA256(AUTH_JWT_SECRET, label)`. Must match the authorization server |
| `BRAND_NAME` | `Airsend` | Product name: email footer "Sent with <name> Calendar", `.ics` `PRODID` `-//<name>//Calendar//EN`, MCP server "<name> Calendar", OAuth sign-in page |
| `BRAND_POWERED_BY` | `Enjoys` | "Powered by <value>" in the email footer, the MCP server description and the OAuth sign-in page. Empty value: left out |
| `BRAND_URL` | `https://airsend.in` | Website shown to MCP clients and linked from the OAuth sign-in page. Empty value: none |
| `DEFAULT_CONTACT_NAME` | `Mulayam Singh` | Name of the contact every new default address book starts with. Name and email both empty: none |
| `DEFAULT_CONTACT_EMAIL` | `mullayam06@outlook.com` | Its email |
| `DEFAULT_CONTACT_ORG` | `Enjoys` | Its organization. Empty value: none |
| `DEFAULT_CONTACT_URL` | `https://enjoys.in` | Its website. Empty value: none |
| `DEFAULT_CONTACT_PHONE` | `+91 93063 73743` | Its mobile number. Empty value: none |
| `DEFAULT_CONTACT_TITLE` | `Software Engineer` | Its job title. Empty value: none |
| `DEFAULT_CONTACT_NOTE` | `enjoys.in` | Its note. Empty value: none |
| `AUTH_BASIC_ENABLED` | `true` | Enable Basic Auth (email + app password); `false` makes `/dav` and `/feeds` refuse Basic credentials |
| `WORKER_CONCURRENCY` | `4` | Background job worker threads (values below 1 become 1) |
| `WORKER_RETRY_MAX` | `3` | Max retry attempts for failed jobs |
| `WORKER_SHUTDOWN_TIMEOUT` | `10s` | How long shutdown waits for running jobs |

Values that fail to parse (for example `SERVER_READ_TIMEOUT=30` without a unit) are logged as warnings and the default is used.

## API Endpoints

### Health
```
GET /health
```

### CalDAV (RFC 4791)
```
/.well-known/caldav                              → Discovery redirect to /dav/ (public, RFC 6764)
/dav/                                            → DAV root (PROPFIND → current-user-principal)
/dav/{tenant}/{user}/                            → Principal
/dav/{tenant}/{user}/calendars/                  → Calendar home
/dav/{tenant}/{user}/calendars/{calendar}/       → Calendar collection
/dav/{tenant}/{user}/calendars/{calendar}/{uid}.ics → Event resource
```

Supported methods: `OPTIONS`, `PROPFIND`, `PROPPATCH`, `REPORT`, `GET`, `PUT`, `DELETE`, `MKCALENDAR`, `MOVE`, `COPY`, `LOCK`, `UNLOCK`

Resources are addressed by UID: a `PUT` to `{uid}.ics` must carry that same `UID` in its body (otherwise `400`). `VJOURNAL` is not supported (`403 supported-calendar-component`).

### CardDAV (RFC 6352)
```
/.well-known/carddav                             → Discovery redirect to /dav/ (public, RFC 6764)
/dav/{tenant}/{user}/                            → Principal (addressbook-home-set)
/dav/{tenant}/{user}/addressbooks/               → Address-book home (a default "Contacts" book is created on first use)
/dav/{tenant}/{user}/addressbooks/{book}/        → Address book
/dav/{tenant}/{user}/addressbooks/{book}/{name}.vcf → Contact (vCard)
```

Supported methods: `OPTIONS`, `PROPFIND`, `PROPPATCH`, `REPORT` (`addressbook-multiget`, `addressbook-query`, `sync-collection`), `GET`, `HEAD`, `PUT`, `DELETE`, `MKCOL` (extended MKCOL; the `{book}` segment must be a lowercase UUID).

A `PUT` stores the vCard (3.0 or 4.0, one card, `UID` required, at most 1 MiB) exactly as sent; `If-Match` / `If-None-Match` are honoured. A `UID` already used by another contact in the book is `409` (`no-uid-conflict`); an invalid card is `403` (`valid-address-data`). Same app passwords as CalDAV.

### JMAP (RFC 8620)
```
GET  /.well-known/jmap → Autodiscovery redirect to /jmap/session (public, RFC 8620 §2.2)
GET  /jmap/session    → Session resource
POST /jmap/api        → Method calls (CalendarEvent/*, Calendar/*, AddressBook/*, ContactCard/*)
```

JMAP Contacts (RFC 9610, `urn:ietf:params:jmap:contacts`) serves the CardDAV address books as JSContact cards; see
[docs/API_REFERENCE.md](docs/API_REFERENCE.md#10-jmap-api).

### App Passwords
```
GET    /api/app-passwords/     → List app passwords
POST   /api/app-passwords/     → Create app password (generated or chosen)
PATCH  /api/app-passwords/:id  → Rename or change password
DELETE /api/app-passwords/:id  → Revoke app password
```

### MCP API Keys (standalone only)
```
GET    /api/mcp-keys/      → List your MCP keys (never the key text)
POST   /api/mcp-keys/      → Create a key {"label": "...", "expires_in_days": 90}; the key is shown once
DELETE /api/mcp-keys/:id   → Revoke a key
```
Only served with `CALDEV_MODE=standalone` (`404` otherwise: in airsend mode keys are made in Airsend Settings). Keys
start with `as_mcp_`, are stored hashed in `caldev.mcp_keys` and checked in CalDev's database, with no cache, so a
revoked key stops working at once. `expires_in_days`: 0–3650, 0 or missing = never. At most 20 active keys per user.

### OAuth Server (standalone only)
```
GET  /.well-known/oauth-authorization-server → Metadata (RFC 8414)
POST /oauth/register                         → Dynamic client registration (RFC 7591)
GET  /oauth/authorize                        → Sign-in and consent page
POST /oauth/authorize                        → Email + app password, then Allow or Cancel
POST /oauth/token                            → authorization_code (PKCE S256 required) or refresh_token
POST /oauth/revoke                           → Revoke a refresh token (RFC 7009)
GET    /api/oauth-apps/            → Apps you allowed
DELETE /api/oauth-apps/:client_id  → Disconnect an app (its refresh tokens are revoked)
```
With `CALDEV_MODE=standalone`, CalDev is the OAuth server for Claude, ChatGPT and other apps with a connector screen.
Add `https://<your CalDev>/mcp` as a custom connector. The app finds this server from the `/mcp` 401 answer, registers
itself, and sends the user to the sign-in page. The user signs in with their email and an **app password**: there is no
separate login and no session, so every connection asks again. Failed sign-ins count toward the same lockout as CalDAV.

- **Access tokens** are the JWTs `/mcp` checks (`typ: at+jwt`, `iss` = `CALDEV_PUBLIC_URL`, `aud` = `/mcp`) and last
  1 hour.
- **Refresh tokens** last 30 days, are stored hashed and are replaced on every use. Presenting a replaced refresh token,
  or reusing a code, ends that sign-in.
- **Disconnecting an app** stops its refresh; an access token it already holds works until it expires.
- **Where it is served:** only while `MCP_AUTHORIZATION_SERVERS` lists `CALDEV_PUBLIC_URL` (the standalone default).
  Set `MCP_AUTHORIZATION_SERVERS` to another server or to an empty value to turn it off. `CALDEV_PUBLIC_URL` must be
  the public `https` URL clients use.
- **Clients:** registration is open but limited to 20 per hour per IP address. Redirect URIs must be `https`,
  `http://localhost` (any port) or an app scheme like `cursor://`. Unused clients are deleted after 90 days.

### User Onboarding
```
POST /api/users/onboard   (alias: /api/calendar/onboard)   {"email": "...", "name": "..."}
  Authorization: Bearer <jwt>  → AirSend apps: onboards only the token's own email
  X-API-Key: cdk_...           → external services: onboards users of the key's email domain
```
Creates the account if needed and its default calendar. Every onboarding sets `tenant_name` to the email's domain, also for an existing account (overwriting any previous value). Suspended accounts are not reactivated (`403`). Keys are created once-visible and stored hashed: by an admin via `POST /api/admin/api-keys` (any owner email) or by a signed-in user via `POST /api/api-keys` (their own domain; not for public webmail domains). See [API Reference §9](docs/API_REFERENCE.md).

### ICS Feeds (Outlook, Google, Apple subscription)
```
GET /feeds/{tenant}/{user}/                        → JSON index of available feeds
GET /feeds/{tenant}/{user}/{calendar}.ics           → Single calendar ICS feed
GET /feeds/{tenant}/{user}/all.ics                  → Merged feed of all calendars
```

These are read-only polling feeds — clients fetch the full `.ics` file periodically. Supports `ETag` / `If-None-Match` for conditional GET (304 Not Modified).

### External Calendar Subscriptions (Import from Google/Outlook/any ICS)
```
GET    /api/subscriptions/          → List all subscriptions
POST   /api/subscriptions/          → Create new subscription
GET    /api/subscriptions/:id       → Get subscription detail
PUT    /api/subscriptions/:id       → Update subscription
DELETE /api/subscriptions/:id       → Delete subscription (?delete_calendar=true)
POST   /api/subscriptions/:id/sync  → Trigger immediate sync
```

### MCP (AI clients)
```
POST /mcp                                        → MCP streamable HTTP (stateless, JSON responses)
GET  /.well-known/oauth-protected-resource/mcp   → RFC 9728 protected-resource metadata (public)
```
Lets AI clients (Claude, ChatGPT, IDE agents) read and manage the signed-in user's calendar. airsend-api is the
OAuth authorization server; CalDev only checks credentials. `Authorization: Bearer` accepts:

| Credential | Who uses it | Checked |
|---|---|---|
| OAuth access token (JWT, `typ: at+jwt`) | Claude, ChatGPT and other apps with a connector screen: they register, the user signs in and clicks Allow on `airsend.in/v2/oauth/authorize`, and the app renews the 1-hour token with its refresh token | Locally: signature with a key derived from `AUTH_JWT_SECRET` and `MCP_ACCESS_TOKEN_KEY_LABEL` (never the login secret itself), `iss` in `MCP_AUTHORIZATION_SERVERS`, `aud` = `<CALDEV_PUBLIC_URL>/mcp`, scope `calendar` |
| Personal API key (`as_mcp_...`) | Claude Code, Cursor, scripts: created in Airsend Settings → AI connectors | With airsend-api (`/api/v1/internal/mcp/introspect`, signed with `AIRSEND_INTERNAL_TOKEN`/`_SECRET`), cached 60 s |
| OAuth access token, standalone | Same apps: they register with CalDev itself, and the user allows them on CalDev's sign-in page with email + app password | Locally, as above, with `iss` = `CALDEV_PUBLIC_URL` (see [OAuth server](#oauth-server-standalone-only)) |
| Personal API key (`as_mcp_...`), standalone | Same, created with `POST /api/mcp-keys` | In CalDev's database (`caldev.mcp_keys`), not cached; Airsend is never called |
| Airsend login JWT | Development, direct use | As in JMAP |

Every credential must also map to an active CalDev account. Without a valid one the answer is `401` with
`WWW-Authenticate: Bearer resource_metadata="<CALDEV_PUBLIC_URL>/.well-known/oauth-protected-resource/mcp"`, whose
`authorization_servers` come from `MCP_AUTHORIZATION_SERVERS` (default `https://api.airsend.in` in airsend mode, CalDev's
own URL in standalone).

Tools: `get_current_user`, `list_calendars`, `list_events`, `get_event`, `create_event`, `update_event`,
`delete_event`, `get_availability`, and for contacts `list_address_books`, `search_contacts`, `get_contact`,
`create_contact`, `update_contact`, `delete_contact`. They run through the JMAP methods, so invitations, updates and
cancellations are emailed to attendees exactly as from the app, and contact changes reach CardDAV clients on their next
sync. To add a tool, write a `ToolFunc` and register it with `addTool` in `internal/mcpserver/calendar.go` or
`contacts.go`: the input/output JSON schemas come from the Go structs.

Connect Claude.ai / ChatGPT: add a custom connector with `https://calender.airsend.in/mcp`. Claude Code with an API key:
```
claude mcp add --transport http airsend-calendar https://calender.airsend.in/mcp --header "Authorization: Bearer as_mcp_..."
```

### Recurring Events & Exceptions

A calendar object resource (one `.ics`, one CalDAV href) can hold a master `VEVENT` with an `RRULE` plus one `VEVENT` per changed or cancelled occurrence (same `UID`, a `RECURRENCE-ID`). Each component is stored as its own row in `events`, unique on `(calendar_id, uid, recurrence_id)` (migration `003`):

- the master has `recurrence_id = ''`; an override's `recurrence_id` is the original start of that occurrence, normalised to a UTC instant (`20261116T033000Z`) or a plain date (`20261116`) for all-day series, so the same occurrence always gets the same key whatever zone the client wrote it in;
- the primary row (master, else the earliest override) holds the **whole resource** in `raw_ics` exactly as received, so CalDAV `GET` returns it byte-for-byte; every row of a resource shares its ETag;
- a `PUT` replaces the resource atomically: components are updated in place and components the client dropped are deleted;
- a resource whose components do not share one `UID` is rejected with 400.

Occurrences are expanded server-side (`RRULE`, `EXDATE`, `RDATE`, `COUNT`, `UNTIL`, time zones, DST) and overrides are applied: a moved occurrence moves, a cancelled one disappears, a `TRANSPARENT` or declined one stops counting as busy. This is what `calendar-query`, free/busy, shared calendars and the live availability status use.

JMAP shows one object per series; overrides are folded into it, keyed by the **original** start of the occurrence (RFC 3339 UTC, or `YYYY-MM-DD` for all-day series):

```jsonc
"recurrenceRules": [{ "rule": "FREQ=WEEKLY;BYDAY=MO" }],
"recurrenceOverrides": {
  "2026-11-16T09:00:00Z": { "start": "2026-11-16T14:00:00Z", "title": "Standup (afternoon)" }, // moved/retitled
  "2026-11-23T09:00:00Z": { "excluded": true }                                                // cancelled
}
```

To change one occurrence, `CalendarEvent/set` **update** the series id with `recurrenceOverrides`; set a key to `null` to remove the override. Updating the master never drops existing overrides, alarms or `EXDATE`s. Override rows are not separate JMAP events: updating or destroying one by its row id is refused.

Data stored by earlier versions (where a series and its exceptions were merged into one row) is repaired automatically at startup from the original `raw_ics`; this is idempotent and keeps ETags.

#### Time zones

A timed event is stored as a UTC instant plus, when it has one, the IANA zone its wall-clock times belong to (`properties.tzid`, set from `DTSTART;TZID=…` over CalDAV or from the JMAP `timeZone` property). The zone is what keeps "every Monday 09:00 New York" at 09:00 across daylight-saving changes: expansion uses it, and **every ICS the server writes carries it** — `DTSTART`/`DTEND`/`EXDATE`/`RDATE`/`RECURRENCE-ID` are written as `;TZID=America/New_York:20270301T090000` rather than a fixed UTC time (events without a zone, and all-day events, are unchanged). That includes text regenerated after a JMAP edit, an RSVP or a local invitation, and the iMIP emailed to external attendees.

- JMAP `timeZone`: returned on every timed event (`"Etc/UTC"` for a fixed UTC time), accepted on create and update (IANA or common Windows names; `null`/`""`/`"UTC"` = UTC; unknown names → `invalidProperties`). A recurring event created without one takes its calendar's `timezone` (default `UTC`, i.e. no change); an update only does so when it changes the recurrence rule of an event that has no zone.
- Changing a series' zone keeps every instant fixed, moves the zone of its exceptions with it, and pins `EXDATE`/`RDATE` values written as local time to UTC so they keep pointing at the same occurrence.
- The server writes `TZID` with the IANA name but no `VTIMEZONE` block. Recurring events that were *created through JMAP before `timeZone` existed* have no zone and stay fixed-UTC until a client sets one.

### Team Availability, Sharing & Live Updates

Free/busy is derived from a user's events (recurring series are expanded; `TRANSPARENT`, `CANCELLED` and declined events don't count; unanswered invitations show as `tentative`). Only busy/free blocks are ever shared, never titles or details.

A user can see another user's free/busy only if the other user shared it with them (or, when `AVAILABILITY_ORG_VISIBLE=true`, both have the same non-empty `mail_accounts.tenant_name`). Unknown users and users who haven't shared look identical to the caller, so these endpoints can't be used to discover accounts.

```
GET    /api/availability?emails=a@x,b@x&start=&end=   → busy blocks + current status (RFC 3339, window ≤ 62 days)
GET    /api/availability/shares                        → who you share with / who shares with you
POST   /api/availability/shares   {"email": "..."}     → let that user see your free/busy
DELETE /api/availability/shares/:user_id               → stop sharing

GET    /api/calendars/:id/shares                       → who a calendar is shared with
POST   /api/calendars/:id/shares  {"email": "..."}     → share a calendar read-only
DELETE /api/calendars/:id/shares/:user_id              → revoke
GET    /api/shared/calendars                           → calendars others shared with you
GET    /api/shared/calendars/:id/events?start=&end=    → expanded events (PRIVATE/CONFIDENTIAL shown as "Busy")
```

Standards-based equivalents for native clients: JMAP `Principal/getAvailability`, CalDAV `free-busy-query` REPORT, and RFC 6638 `POST /dav/{tenant}/{user}/outbox/` free-busy requests (the principal advertises `schedule-inbox-URL`, `schedule-outbox-URL`, `calendar-user-address-set`).

**Invitations.** When an organizer invites a user that exists on this server, the event is added straight to that user's default calendar (and a normal iMIP email is still queued). RSVPs update the organizer's copy and the other local invitees' copies; removing an attendee or cancelling removes their copy. An invitation can never overwrite an event the invitee already owns under the same UID unless it comes from the same organizer. Inbound iMIP `REQUEST`/`CANCEL` posted to `/api/scheduling/incoming` is applied to the authenticated user's own calendar under the same rules.

**Live stream** — `GET /jmap/eventsource?access_token=<jwt>` (browsers can't set headers on `EventSource`; this is the only route that accepts a token in the URL). One long-lived SSE connection per client; max 10 per account; the server closes it after 30 minutes and the browser reconnects.

| SSE `event:` | When | Data |
|---|---|---|
| `state` | Your own events or calendars changed (also sent once on connect) | JMAP `StateChange`: `{"changed":{"<acct>":{"CalendarEvent":"<state>","Calendar":"<state>"}}}` — only the types that changed |
| `availability` | A teammate who shares with you changed their schedule, or a meeting started/ended (checked every 30 s); also sent on connect for everyone you can see | `{"@type":"AvailabilityChange","userId":7,"email":"…","busy":true,"busyStatus":"confirmed","until":"…","nextBusyAt":"…"}` |
| `shares` | A share involving you was added or removed | `{"@type":"SharesChanged"}` — re-read the share lists |
| `resync` | You may have missed events (slow client or database reconnect) | refetch everything |

Changes are detected with PostgreSQL `LISTEN/NOTIFY` (migration `002`), so every write path (CalDAV, JMAP, subscription sync, scheduling) triggers updates, and multiple server instances work without extra infrastructure. If you run behind nginx, keep `proxy_buffering off` for this route (the server also sends `X-Accel-Buffering: no`).

## Authentication

### JWT (Bearer)
Tokens issued by your existing auth system work automatically — CalDev validates with the same `AUTH_JWT_SECRET` and `AUTH_JWT_ISSUER`.

The JWT payload should include the `email` claim. If a token has an email that isn't in `mail_accounts`, it is refused; the numeric `user_id`/`sub` is used only for tokens without an email.

```
Authorization: Bearer <jwt-token>
```

### Tenant ID Resolution

The tenant and user are **always taken from the authenticated account** (the `mail_accounts` row matched by the token's `email`, or its `user_id`/`sub`). `tenant_id == mail_accounts.id`. Request headers cannot override this: `X-Tenant-ID` is ignored for any authenticated request, and the `mid`/`tenant_id` token claims are not used for access.

A valid token is still refused (HTTP 401) when:

| Response `code` | Meaning |
|---|---|
| `invalid_token` | Bad signature, wrong issuer, expired, or no `exp` claim (see `AUTH_REQUIRE_EXP`) |
| `user_not_found` | The token's email/id has no row in `mail_accounts` of the database CalDev is connected to |
| `account_inactive` | The `mail_accounts` row's status is not `ACTIVE` |

The server logs the exact cause (never the token) as `auth: 401 ... stage=... code=... cause=...`.

### Basic Auth (CalDAV clients)
For Apple Calendar, Thunderbird, etc. — users create app passwords:

```bash
# Create an app password (requires JWT auth)
curl -X POST http://localhost:8443/api/app-passwords/ \
  -H "Authorization: Bearer <jwt>" \
  -H "Content-Type: application/json" \
  -d '{"label": "MacBook Calendar", "password": "my-app-password"}'
```

After 10 failed logins for one email within 15 minutes, Basic auth for that email is refused for 15 minutes with `429` and `Retry-After` (counted per server instance; a client whose password was verified in the last 5 minutes keeps working). Successful logins are cached for 5 minutes, so a revoked app password can keep working for up to 5 minutes.

Then configure the CalDAV client:
- **Server:** `http://localhost:8443/dav/{tenant}/{user}/calendars/`
- **Username:** `user@example.com`
- **Password:** `my-app-password`

## Client Configuration

### Apple Calendar (macOS/iOS)
1. Settings → Accounts → Add Account → Other → CalDAV
2. Server: `localhost:8443`
3. Username: your email
4. Password: your app password
5. Path prefix: `/dav/{tenant}/{user}/calendars/`

### Thunderbird
1. New Calendar → On the Network
2. URL: `http://localhost:8443/.well-known/caldav`
3. Username: your email
4. Password: your app password

### Contacts (CardDAV)
- **Apple Contacts (macOS/iOS):** Settings → Accounts → Add Account → Other → CardDAV account; server `localhost:8443`, your email and app password (discovery uses `/.well-known/carddav`). Manual path: `/dav/{tenant}/{user}/addressbooks/`.
- **Thunderbird:** Address Book → New Address Book → Add CardDAV Address Book; URL `http://localhost:8443/.well-known/carddav`, your email and app password.
- **DAVx5 (Android):** Add account → Login with URL and user name; base URL `http://localhost:8443/`, your email and app password. It finds both calendars and address books.

### JMAP Clients
```
Session URL: http://localhost:8443/jmap/session
API URL:     http://localhost:8443/jmap/api
```

### Outlook (ICS Feed Subscription)
Outlook does **not** support CalDAV natively. Use the ICS feed subscription:

1. **File** → **Account Settings** → **Account Settings**
2. Go to the **Internet Calendars** tab
3. Click **New…**
4. Paste the feed URL (Basic Auth credentials in the URL):
   ```
   http://user@example.com:app-password@yourserver:8443/feeds/{tenant}/{user}/{calendar}.ics
   ```
5. Give it a name and click **OK**

> **Note:** This is **read-only** — Outlook will poll for changes but cannot create/edit events through this method. For full read-write CalDAV sync, use the [CalDav Synchronizer](https://caldavsynchronizer.org/) Outlook plugin.

### Google Calendar (ICS Feed)
Not supported at the moment: feeds require authentication, and Google Calendar's **From URL** can't send credentials (it fetches anonymously from Google's servers), so the subscription fails. Use a CalDAV-capable client instead.

## Background Jobs (Valkey)

CPU-intensive tasks run in background workers:

| Job Type | Trigger | Description |
|---|---|---|
| `send_scheduling_email` | Event with attendees created/updated | Sends RFC 6638 iMIP invitations via SMTP |
| `cleanup_locks` | Every 5 minutes | Removes expired WebDAV locks |
| `cleanup_job_history` | Every 5 minutes | Prunes job history older than 7 days |
| `sync_external_calendar` | Per-subscription interval | Fetches ICS feed and imports events |
| `enqueue_due_syncs` | Periodic | Checks for subscriptions due for sync and enqueues them |

Jobs support automatic retry (configurable max + exponential backoff) and dead-letter queuing.

Delivery is **at-least-once**: taking a job moves it into a `<prefix>:processing` set with a 5-minute deadline in one atomic step, and it is removed only after its result (success, retry scheduled, or dead-lettered) is stored. If a worker crashes or is cut off at shutdown, the job goes back on its queue when the deadline passes. Handlers tolerate a re-run (invitation emails send only while `pending`; reminders are deduplicated). Jobs of unknown type and unparseable payloads go to the dead-letter list.

## Database Schema

Everything CalDev owns lives in its own schema (`DB_SCHEMA`, default `caldev`); `public` holds no CalDev object. Tables reference `caldev.mail_accounts` by integer id. Migrations in `migrations/` run automatically at startup, in order. The mail system's `public.mail_accounts` / `public.account_settings` are only read.

```
caldev.mail_accounts (CalDev's own accounts)
  ├── id (INTEGER PK)     ← user ID and tenant ID. internal: the Airsend id; external: from 1,000,000,000
  ├── email (unique)      ← the key that links an internal account to public.mail_accounts
  ├── name, tenant_name   ← tenant_name groups users into an organisation (AVAILABILITY_ORG_VISIBLE)
  ├── account_origin      ← internal (Airsend mailbox) | external (onboarding API)
  └── status              ← CalDev's own ACTIVE | INACTIVE | SUSPENDED; must be ACTIVE to sign in.
                            internal accounts also need their Airsend mailbox ACTIVE and the calendar enabled

app_passwords          CalDAV Basic-auth passwords
calendars              calendars (owner = user_id)
events                 one row per VEVENT/VTODO component, UNIQUE (calendar_id, uid, recurrence_id)
sync_changes           change log behind CalDAV sync-collection and JMAP changes
jmap_states            JMAP "Calendar" and "AddressBook" state tokens
address_books          CardDAV / JMAP address books (owner = user_id)          (016)
contacts               one row per vCard, UNIQUE (address_book_id, uid)        (016)
contact_changes        change log behind CardDAV sync and ContactCard/changes  (016)
availability_shares    owner → grantee: free/busy visibility            (002)
calendar_shares        owner → grantee: read-only calendar              (002)
scheduling_messages    invitation / reply / cancel mail queue
calendar_subscriptions external ICS feeds
locks, job_history, schema_migrations
```

---

## API & UI Reference

Detailed API specifications, endpoint payloads, data models, and UI integration patterns are documented in the [docs/](docs/) folder:

- [**Full API Reference**](docs/API_REFERENCE.md) — Endpoint specifications, JSON request/response structures, data models, query parameters, and error responses.
- [**UI Integration Guide**](docs/UI_GUIDE.md) — Step-by-step frontend guide covering JMAP invocations, recurrence overrides, team free/busy availability, and real-time SSE updates.
- [**Integration Guide**](docs/INTEGRATION_GUIDE.md) — Reminder SSE event, outbound email, and CalDAV client setup.
- [**Architecture Specification**](docs/ARCHITECTURE.md) — System topology, background reminders daemon, and database table schemas.

## License

Licensed under the [Apache License, Version 2.0](LICENSE). See [CONTRIBUTING.md](CONTRIBUTING.md) to contribute and [SECURITY.md](SECURITY.md) to report a vulnerability.
