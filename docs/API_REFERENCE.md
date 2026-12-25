# CalDev Full API Reference (for UI Development)

This document provides complete endpoint specifications, authentication rules, JMAP/CalDAV payload formats, data models, and error responses needed to build frontend clients for CalDev.

**Base URL:** `http://localhost:8443`

---

## 1. Authentication

| Method | Send | Accepted on | Used by |
|---|---|---|---|
| **JWT** | `Authorization: Bearer <jwt>` header or `access_token` cookie | every authenticated route | Frontend apps, JMAP clients |
| **Basic Auth** | `Authorization: Basic base64(email:app-password)` | `/dav/*`, `/feeds/*` only | CalDAV clients, ICS feeds |

`/api/*` and `/jmap/*` accept only the JWT. A token in the URL (`?access_token=`) is accepted only on `/jmap/eventsource`. Onboarding and the admin routes have their own rules (§9).

JWT tokens are validated using a shared `AUTH_JWT_SECRET` + `AUTH_JWT_ISSUER` (same as your mail/auth system); during a secret rotation, tokens signed with an `AUTH_JWT_SECRET_PREVIOUS` entry are accepted too. The token's `email` identifies the user in `mail_accounts`; if a token has an email that isn't there it is refused, and the numeric `user_id`/`sub` is used only for tokens without an email. The `mid` and `tenant_id` claims are not used.

Basic Auth requires an **app password** (not the login password). App passwords are managed via the `/api/app-passwords/` endpoints. 10 failed logins for one email within 15 minutes lock Basic Auth for that email for 15 minutes (`429` with `Retry-After`).

All authenticated requests set `user_id`, `tenant_id`, and `email` in the request context, always from the authenticated account: `tenant_id == user_id ==` the integer `mail_accounts.id`. Headers such as `X-Tenant-ID` are ignored. All data is scoped by `tenant_id` + `user_id`.

---

## 2. CORS

CORS headers (with credentials) are returned only for allowed origins: `https://airsend.in`, `https://calender.airsend.in` (`CORS_DEFAULT_ORIGINS`), a fixed list of local dev ports, anything in `CORS_ALLOWED_ORIGINS`, and — only in dev (`CALDEV_PUBLIC_URL` is a localhost one; unset means the default `https://calender.airsend.in`) — any `http(s)://localhost:<port>` / `127.0.0.1:<port>`.
```
Access-Control-Allow-Origin: <the request's Origin>
Access-Control-Allow-Credentials: true
Access-Control-Allow-Methods: GET, POST, PUT, DELETE, OPTIONS, PROPFIND, PROPPATCH, REPORT, MKCALENDAR, MOVE, COPY, LOCK, UNLOCK
Access-Control-Expose-Headers: ETag, DAV, Allow, Lock-Token
```

Request bodies are limited to 10 MB, also after decompression. `Content-Encoding: gzip` and `deflate` are accepted; other encodings get `415`.

---

## 3. Health Endpoint

### `GET /health`
No authentication required.

**Response:**
```json
{
  "status": "ok",
  "service": "caldev",
  "time": "2026-02-26T12:00:00Z"
}
```

---

## 4. App Passwords — `/api/app-passwords/`

Auth: **JWT** (`Authorization: Bearer` header or `access_token` cookie)

A person lists, creates, renames, changes and revokes the passwords their CalDAV clients
(Apple Calendar, Thunderbird, AirSend Mail desktop) sign in with. Each app password belongs to
one user; another user's ID answers `404`. Hashes are never returned. A password appears in a
response only when the server generated it, and only in that one response.

Generated passwords are 16 random lowercase letters in groups of four (`abcd-efgh-ijkl-mnop`).
A password a person chooses must be 8 to 72 characters.

### `GET /api/app-passwords/`
The user's app passwords, newest first.

**Response (200):**
```json
{
  "success": true,
  "message": "App passwords",
  "result": [
    {
      "id": "uuid",
      "label": "MacBook Calendar",
      "scopes": ["caldav", "jmap"],
      "created_at": "2026-12-23T10:00:00Z",
      "last_used_at": "2026-12-23T11:30:00Z"
    }
  ]
}
```
`last_used_at` is `null` until the password is used, and is updated at most every 10 minutes.

### `POST /api/app-passwords/`
Create an app password. Leave out `password` to have the server generate one (recommended).

**Request:**
```json
{ "label": "MacBook Calendar" }
```
or, with a chosen password:
```json
{ "label": "MacBook Calendar", "password": "my-app-password" }
```
An empty `label` becomes `"App password"`.

**Response (201):**
```json
{
  "success": true,
  "message": "App password created. Use your email and this password to sign in to CalDAV.",
  "result": {
    "id": "uuid",
    "label": "MacBook Calendar",
    "scopes": [],
    "created_at": "2026-12-23T10:00:00Z",
    "last_used_at": null,
    "password": "abcd-efgh-ijkl-mnop"
  }
}
```
`password` is present only when the server generated it. Show it to the person once: it
cannot be read again.

**Errors:** `400` when the chosen password is not 8 to 72 characters or the label is longer
than 256 characters.

### `PATCH /api/app-passwords/:id`
Rename an app password, or change its password. Send any of:

| Field | Effect |
|---|---|
| `label` | New name (not empty, at most 256 characters). |
| `password` | Set a chosen new password (8 to 72 characters). |
| `generate: true` | Set a new generated password; the response returns it once. |

`password` and `generate` can't be combined. Changing the password signs out every client
using the old one at once and resets `last_used_at`.

**Request:**
```json
{ "generate": true }
```

**Response (200):** the updated app password, as in `GET`, plus `password` when generated.

**Errors:** `400` for an empty or invalid request, `404` when the user has no app password
with that ID.

### `DELETE /api/app-passwords/:id`
Revoke an app password. Clients using it are signed out at once.

**Response:** `204 No Content`

**Errors:** `404` when the user has no app password with that ID.

---

## 5. Calendar Subscriptions — `/api/subscriptions/`

Auth: **JWT** (`Authorization: Bearer` header or `access_token` cookie)

Subscribe to external ICS feeds (Google Calendar, Outlook, any public `.ics` URL). Events are synced into a local read-only calendar.

### `GET /api/subscriptions/`
List all subscriptions for the authenticated user.

**Response:**
```json
{
  "subscriptions": [
    {
      "id": "uuid",
      "tenant_id": "uuid",
      "user_id": "uuid",
      "calendar_id": "uuid",
      "source_type": "google",
      "source_url": "https://calendar.google.com/calendar/ical/.../basic.ics",
      "display_name": "Indian Holidays",
      "color": "#10B981",
      "auth_type": "none",
      "is_enabled": true,
      "sync_interval": 3600,
      "last_synced_at": "2026-02-26T12:00:00Z",
      "last_etag": "",
      "last_error": "",
      "error_count": 0,
      "events_count": 535,
      "created_at": "2026-02-26T10:00:00Z",
      "updated_at": "2026-02-26T12:00:00Z"
    }
  ],
  "help": {
    "google_calendar": "Settings → calendar → Integrate → Secret address in iCal format",
    "outlook": "Settings → Calendar → Shared calendars → Publish a calendar → ICS link",
    "any_ics": "Any public or authenticated .ics feed URL"
  }
}
```

### `POST /api/subscriptions/`
Create a new subscription. Automatically creates a read-only calendar and triggers the first sync.

**Request:**
```json
{
  "source_url": "https://calendar.google.com/calendar/ical/en.indian%23holiday%40group.v.calendar.google.com/public/basic.ics",
  "display_name": "Indian Holidays",
  "color": "#10B981",
  "source_type": "ics_url",
  "auth_type": "none",
  "auth_credentials": "",
  "sync_interval": 3600,
  "calendar_id": ""
}
```

| Field | Required | Default | Description |
|---|---|---|---|
| `source_url` | **Yes** | — | The ICS feed URL. `webcal://` is stored as `https://`. URLs that resolve to loopback, private, link-local or unspecified addresses are rejected (also checked on update and at every fetch) |
| `display_name` | No | `"Imported Calendar"` | Calendar display name |
| `color` | No | `"#6B7280"` | Hex color for UI |
| `source_type` | No | `"ics_url"` | Auto-detects `"google"` or `"outlook"` from URL |
| `auth_type` | No | `"none"` | `"none"`, `"basic"`, `"bearer"`, `"api_key"` |
| `auth_credentials` | No | `""` | Credentials for authenticated feeds |
| `sync_interval` | No | `3600` | Sync interval in seconds (minimum 300) |
| `calendar_id` | No | `""` | If empty, a new calendar is created. A given id must already be the calendar of one of your subscriptions (`403` otherwise): every sync replaces all events in that calendar, so it must never be a normal calendar |

Each sync applies the feed to the calendar in one transaction, and overlapping syncs of the same calendar run one after another. Events keep their ids across syncs: unchanged events are not rewritten, changed ones are updated in place (reported as modified), and events no longer in the feed are deleted.

**Response (201):**
```json
{
  "subscription": { ... },
  "calendar_id": "uuid",
  "message": "Subscription created. First sync is running in the background."
}
```

### `GET /api/subscriptions/:id`
Get a single subscription.

**Response:**
```json
{
  "subscription": { ... }
}
```

**Errors:** `404` — `{"error": "subscription not found"}`

### `PUT /api/subscriptions/:id`
Update a subscription. All fields are optional (partial update).

**Request:**
```json
{
  "display_name": "New Name",
  "color": "#EF4444",
  "source_url": "https://new-url.ics",
  "auth_type": "basic",
  "auth_credentials": "user:pass",
  "is_enabled": false,
  "sync_interval": 7200
}
```

**Response:**
```json
{
  "subscription": { ... }
}
```

### `DELETE /api/subscriptions/:id`
Delete a subscription. Optionally delete the linked calendar and all its events.

**Query params:**
- `delete_calendar=true` — also delete the calendar and all imported events

**Response:** `204 No Content`

### `POST /api/subscriptions/:id/sync`
Trigger an immediate sync. Runs synchronously and returns the updated subscription.

**Response:**
```json
{
  "message": "Sync completed successfully",
  "subscription": {
    "last_synced_at": "2026-02-26T12:30:00Z",
    "events_count": 535,
    "error_count": 0,
    "last_error": ""
  }
}
```

**Errors:** `500` — `{"error": "sync failed", "details": "..."}`

---

## 6. ICS Feeds — `/feeds/`

Auth: **Basic Auth** (email + app password) or **JWT**

Read-only ICS feeds for subscribing from Outlook, Google Calendar, Apple Calendar.

### `GET /feeds/{tenant}/{user}/`
JSON index of available feeds with subscribe URLs.

**Response:**
```json
{
  "user": "uuid",
  "tenant": "uuid",
  "feeds": [
    {
      "calendar_id": "uuid",
      "name": "Personal",
      "color": "#4F46E5",
      "event_count": 42,
      "feed_url": "/feeds/{tenant}/{user}/{calendar_id}.ics"
    }
  ],
  "merged_feed": "/feeds/{tenant}/{user}/all.ics"
}
```

### `GET /feeds/{tenant}/{user}/{calendar}.ics`
Full ICS file for a single calendar. Supports `ETag` + `If-None-Match` (returns `304` if unchanged).

**Response:** `text/calendar; charset=utf-8`

### `GET /feeds/{tenant}/{user}/all.ics`
Merged ICS of all user's calendars. Supports `ETag` + `If-None-Match`.

**Response:** `text/calendar; charset=utf-8`

---

## 7. Calendar BYO SMTP — `/api/calendars/:id/smtp`

Auth: **JWT** (`Authorization: Bearer` header or `access_token` cookie)

Manages Bring Your Own SMTP credentials per calendar collection.

### `GET /api/calendars/:id/smtp`
Get current SMTP configuration (password is never exposed).

**Response (Configured):**
```json
{
  "configured": true,
  "id": "uuid",
  "calendar_id": "cal-uuid",
  "host": "smtp.gmail.com",
  "port": 587,
  "username": "user@gmail.com",
  "from_email": "user@gmail.com",
  "from_name": "Alice Smith",
  "encryption": "starttls",
  "status": "active",
  "last_tested_at": "2026-11-15T12:00:00Z",
  "last_error": ""
}
```

**Response (Not Configured):**
```json
{
  "configured": false,
  "calendar_id": "cal-uuid"
}
```

### `PUT /api/calendars/:id/smtp`
Create or update SMTP configuration. Passwords are encrypted with AES-256-GCM.

- `encryption` must be `none`, `ssl` or `starttls` (empty: decided by port — `465` → `ssl`, otherwise `starttls`). `port` must be 1–65535 (default `587`). Otherwise `400`.
- `password` may be omitted to keep the saved one, but only when `host`, `port` and `username` are unchanged; changing any of them requires the password again (`400`).
- `reply_to` (optional) is sent as the `Reply-To` header of invitation emails.

**Request:**
```json
{
  "host": "smtp.gmail.com",
  "port": 587,
  "username": "user@gmail.com",
  "password": "app-specific-password",
  "from_email": "user@gmail.com",
  "from_name": "Alice Smith",
  "encryption": "starttls"
}
```

### `POST /api/calendars/:id/smtp/test`
Verify SMTP server connectivity, handshake, and authentication (60 s limit). The authentication mechanism (PLAIN or LOGIN) is chosen from what the server advertises; credentials are never sent over an unencrypted connection to a non-localhost host.

With no body the saved configuration is tested, and its `status` / `last_tested_at` / `last_error` are updated. With a body, the unsaved values are tested and the saved status is left alone; the saved password is reused only if `host`, `port` and `username` match the saved ones (otherwise send `password`). A failure returns `400` with a generic message; details are in the server log.

**Request (Optional payload to test unsaved values):**
```json
{
  "host": "smtp.gmail.com",
  "port": 587,
  "username": "user@gmail.com",
  "password": "secret",
  "encryption": "starttls"
}
```

**Response (Success):**
```json
{
  "success": true,
  "message": "SMTP connection verified successfully"
}
```

### `DELETE /api/calendars/:id/smtp`
Remove SMTP configuration for the calendar. A calendar set to `smtp` mail delivery goes back to `auto`.

**Response:** `204 No Content`

### Mail delivery — `/api/calendars/:id/mail-delivery`

How the calendar sends its invitation, update, cancellation and RSVP emails.

| Mode | Sends through |
|---|---|
| `auto` (default) | its own SMTP server while it is active, else the mail relay (accounts linked to the host mail system), else the server SMTP |
| `smtp` | only its own SMTP server (still tried while `failing`) |
| `relay` | only the mail relay |
| `system` | only the server-wide SMTP server (`SMTP_HOST`) |

When the chosen way is not available, the email is not sent: the scheduling message gets status `unconfigured_smtp` with the reason.

#### `GET /api/calendars/:id/mail-delivery`

```json
{
  "success": true,
  "message": "mail delivery loaded",
  "result": {
    "mode": "auto",
    "route": "system",
    "options": [
      { "mode": "auto", "label": "Automatic", "available": true },
      { "mode": "smtp", "label": "Own SMTP server", "available": false },
      { "mode": "relay", "label": "Mail relay", "available": false },
      { "mode": "system", "label": "Server SMTP", "available": true, "from_email": "calendar@example.com" }
    ]
  }
}
```

`route` is how the next email goes out (`smtp`, `relay`, `system`), or `""` with a `reason` when it would not be sent. The relay label comes from `MAIL_RELAY_LABEL`. The `smtp` option also carries `status` (`active`, `failing`, `disabled`) and `from_email` once a server is saved.

#### `PUT /api/calendars/:id/mail-delivery`

```json
{ "mode": "smtp" }
```

Returns the same body as `GET`. `400` for an unknown mode; `409` when the mode is not available now (no SMTP server saved for the calendar, the account cannot use the relay, or the server has no SMTP configured); `404` for a calendar that is not yours.

JMAP `Calendar/get` shows the setting as `mailDelivery`, and `canSendInvitations` is true when the setting has a way to send right now.

---

## 8. Public Web RSVP) — `/api/public/rsvp`

Auth: **None (protected by a signed HMAC token)**. No app headers needed.

Lets email recipients (e.g. Gmail Web, Yahoo) answer an invitation from the buttons in a BYO SMTP invitation email. The token is signed with a key derived from `AUTH_JWT_SECRET`, names the event and the attendee, and is valid for 30 days or until a day after the event ends, whichever is later.

### `GET /api/public/rsvp?token=...[&action=ACCEPTED|DECLINED|TENTATIVE]`
Only shows a page — it never records anything, so email security scanners that open links can't answer for the recipient. Without `action` the page offers Accept / Tentative / Decline; with `action` it asks to confirm that choice.

### `POST /api/public/rsvp` (form fields `token`, `action`)
Records the answer (sent by the page's buttons), updates the organizer's copy and other local attendees' copies, and shows a confirmation page. Invalid or expired token: `400`; unknown event or attendee: `404`.

---

## 9. User Onboarding & API Keys

### `POST /api/users/onboard` (same as `POST /api/calendar/onboard`)
Creates the user's account if it doesn't exist yet and makes sure they have a default calendar. No app headers needed. Two ways to authenticate:

| Caller | Send | May onboard |
|---|---|---|
| AirSend apps (internal) | `Authorization: Bearer <jwt>` or the `access_token` cookie | only the token's own email (the body `email` may be omitted; a different one → `403`) |
| External services (can't hold the JWT secret) | `X-API-Key: cdk_…` | any user whose email is in the key's domain (key linked to `admin@customer.com` → `*@customer.com`; other domains → `403`) |

**Request:** `{ "email": "bob@customer.com", "name": "Bob" }`

**Response:**
```json
{ "user_id": 42, "email": "bob@customer.com", "tenant_id": 42,
  "calendar_id": "uuid", "calendars": [ … ] }
```

- New accounts are created `ACTIVE`. Every onboarding sets `tenant_name` to the email's domain (that decides org visibility), also for an existing account — any previous value is overwritten.
- An existing account keeps its status: a suspended account is **not** reactivated, and onboarding it returns `403 account is not active`.
- No credentials → `401`; invalid or revoked key → `401`.

### Managing API keys
A key is shown **once**, when it is created; only its SHA-256 hash is stored. Keys don't expire; revoke them when no longer needed.

**Your own keys** (JWT, normal app headers) — scoped to your email's domain. Not allowed for public webmail domains (gmail.com, outlook.com, …); at most 10 active keys.
```
GET    /api/api-keys                 → { "api_keys": [ … ] }   (key text is never listed)
POST   /api/api-keys   {"label": ""} → 201 { "key": "cdk_…", "api_key": { … } }
DELETE /api/api-keys/:id             → 204 (404 if not yours or already revoked)
```

**Admin** (`X-API-Key: <ADMIN_API_KEY>`) — keys for any owner email, including public domains:
```
GET    /api/admin/api-keys[?owner_email=…]
POST   /api/admin/api-keys   {"owner_email": "admin@customer.com", "label": "Customer CRM"} → 201
DELETE /api/admin/api-keys/:id
POST   /api/admin/users      {"email": "…", "name": "…"}   → onboard any email (no domain limit)
```

---

## 9a. MCP API Keys — `/api/mcp-keys/` (standalone only)

Served only with `CALDEV_MODE=standalone`; in airsend mode these routes answer `404` and keys are made in Airsend. A key is sent as `Authorization: Bearer as_mcp_…` on `/mcp` (MCP clients such as Claude Code, Cursor or scripts). It is shown once, stored as a SHA-256 hash and checked in CalDev's database on every request (no cache: a revoked key stops working at once). At most 20 active keys per user.

```
GET    /api/mcp-keys/                                         → { "mcp_keys": [ … ] }   (key text is never listed)
POST   /api/mcp-keys/  {"label": "Claude Code", "expires_in_days": 90}  → 201 { "key": "as_mcp_…", "mcp_key": { … } }
DELETE /api/mcp-keys/:id                                      → 200 (404 if not yours or already revoked)
```

`label`: optional, at most 255 characters (default `MCP key`). `expires_in_days`: 0–3650; 0 or missing = never expires. The body may be empty. `409` when you already have 20 active keys. Results come in the usual `{ "success", "message", "result" }` envelope.

`mcp_key`: `{ "id": "<uuid>", "label": "…", "key_prefix": "as_mcp_XXXXXX", "created_at": "…", "expires_at": null, "last_used_at": null }`

---

## 9b. OAuth Server — `/oauth/` (standalone only)

Served when `CALDEV_MODE=standalone` and `MCP_AUTHORIZATION_SERVERS` lists `CALDEV_PUBLIC_URL` (the default there). These endpoints are for MCP clients (Claude, ChatGPT, IDEs). A web app only needs the connected-apps routes at the end.

**Discovery**
```
GET /.well-known/oauth-protected-resource/mcp → { "resource": "<public>/mcp", "authorization_servers": ["<public>"], … }
GET /.well-known/oauth-authorization-server   → issuer, authorization/token/registration/revocation endpoints,
                                                code_challenge_methods_supported ["S256"], scopes_supported ["calendar"]
```

**Registration (RFC 7591).** Open to anyone; 20 per hour per IP address.
```
POST /oauth/register  {"client_name": "Claude", "redirect_uris": ["https://claude.ai/api/mcp/auth_callback"],
                       "token_endpoint_auth_method": "none"}
→ 201 { "client_id": "…", "client_name": "Claude", "redirect_uris": […], "grant_types": ["authorization_code","refresh_token"],
        "response_types": ["code"], "token_endpoint_auth_method": "none", "scope": "calendar" }
```
- `token_endpoint_auth_method`: `none` (public), `client_secret_post` or `client_secret_basic` (the default). The last two return `client_secret`, shown once.
- `redirect_uris`: 1–10. Each must be `https`, `http` on localhost/127.0.0.1/[::1], or an app scheme (e.g. `cursor://…`); no fragments.
- Errors: `400 {"error": "invalid_redirect_uri" | "invalid_client_metadata", "error_description": "…"}`, `429 slow_down`.

**Authorization.** A browser page, with no session.
```
GET /oauth/authorize?response_type=code&client_id=…&redirect_uri=…&state=…
                    &code_challenge=<base64url(sha256(verifier))>&code_challenge_method=S256&resource=<public>/mcp
```
- **The page:** shows the app's name and where the user will be sent, and asks for email + app password. Allow sends the user to `redirect_uri?code=…&state=…&iss=<public>`. Cancel sends `error=access_denied`.
- **Unknown client or unregistered `redirect_uri`:** an error page, never a redirect.
- **Other request errors** go back to the app as `error=…`:
  - `unsupported_response_type`;
  - `invalid_request`, when PKCE is missing;
  - `invalid_target`, when `resource` is not `/mcp`.
- **Loopback redirects** may use any port.
- **Scope:** `calendar` is always what is granted.
- **Codes** last 5 minutes and work once.

**Token** (`application/x-www-form-urlencoded`)
```
POST /oauth/token  grant_type=authorization_code&code=…&code_verifier=…&client_id=…[&redirect_uri=…]
POST /oauth/token  grant_type=refresh_token&refresh_token=…&client_id=…
→ 200 { "access_token": "<JWT>", "token_type": "Bearer", "expires_in": 3600, "refresh_token": "…", "scope": "calendar" }
```
- **Client authentication:** public clients send `client_id`. Confidential clients use HTTP Basic or `client_secret` in the form.
- **Access token:** HS256 JWT, `typ: at+jwt`. Claims: `iss` = public URL, `aud` = `<public>/mcp`, `sub` = account id, `email`, `client_id`, `scope`, `exp` (1 hour).
- **Refresh tokens** last 30 days and are replaced on every refresh. Reusing a replaced one, or reusing a code, revokes that sign-in.
- **Errors:** `400 invalid_grant | invalid_request | unsupported_grant_type | invalid_target`, `401 invalid_client`.

**Revocation (RFC 7009)**
```
POST /oauth/revoke  token=<refresh token>  (+ client authentication)  → 200 (always, for an unknown token too)
```

**Connected apps (JWT)**
```
GET    /api/oauth-apps/             → { "apps": [ { "client_id", "client_name", "connected_at", "last_used_at" } ] }
DELETE /api/oauth-apps/:client_id   → 200 (404 if not connected): its refresh tokens are revoked
```

---

## 10. JMAP API
 — `/jmap/`

Auth: **JWT** (`Authorization: Bearer` header or `access_token` cookie)

### `GET /jmap/session`
JMAP Session resource (RFC 8620 §2). Returns capabilities, accounts, API URLs.

**Response:**
```json
{
  "capabilities": {
    "urn:ietf:params:jmap:core": { ... },
    "urn:ietf:params:jmap:calendars": {
      "supportsScheduling": true,
      "supportsAvailability": true,
      "maxCalendarsPerEvent": 1,
      "maxAttendeesPerEvent": 3000
    },
    "urn:ietf:params:jmap:contacts": {}
  },
  "accounts": {
    "{tenant}:{user}": {
      "name": "user@example.com",
      "isPersonal": true,
      "isReadOnly": false,
      "accountCapabilities": {
        "urn:ietf:params:jmap:calendars": {},
        "urn:ietf:params:jmap:contacts": { "maxAddressBooksPerCard": 1, "mayCreateAddressBook": true }
      }
    }
  },
  "primaryAccounts": {
    "urn:ietf:params:jmap:calendars": "{tenant}:{user}",
    "urn:ietf:params:jmap:contacts": "{tenant}:{user}"
  },
  "username": "user@example.com",
  "apiUrl": "http://localhost:8443/jmap/api",
  "downloadUrl": "http://localhost:8443/jmap/download/{accountId}/{blobId}/{name}",
  "uploadUrl": "http://localhost:8443/jmap/upload/{accountId}/",
  "eventSourceUrl": "http://localhost:8443/jmap/eventsource",
  "state": "a1b2c3d4"
}
```

### `POST /jmap/api`
JMAP API endpoint (RFC 8620 §3). Accepts batched method calls.

**Request:**
```json
{
  "using": ["urn:ietf:params:jmap:core", "urn:ietf:params:jmap:calendars"],
  "methodCalls": [
    ["Calendar/get", {"accountId": "{tenant}:{user}"}, "c0"],
    ["CalendarEvent/get", {"accountId": "{tenant}:{user}", "ids": ["event-uuid"]}, "e0"],
    ["CalendarEvent/query", {"accountId": "{tenant}:{user}", "filter": {"calendarIds": ["cal-uuid"]}}, "q0"]
  ]
}
```

**Supported methods:**
- `Calendar/get` — Get calendars
- `Calendar/set` — Create/update/delete calendars
- `CalendarEvent/get` — Get events by ID
- `CalendarEvent/set` — Create/update/delete events (maximum 3,000 attendees per event; requests exceeding 3,000 return `invalidProperties`)
- `CalendarEvent/query` — Query events with filters
- `CalendarEvent/changes` — Get changes since a sync state

**Contacts** (`urn:ietf:params:jmap:contacts`, RFC 9610). The `accountId` must be the session's
`{tenant}:{user}` (anything else is `accountNotFound`). Cards are JSContact (RFC 9553) objects with
`id` and `addressBookIds`; CalDev stores them as vCards (RFC 9555 mapping), so the same contacts
are on CardDAV. A card changed over JMAP keeps every vCard property JSContact has no mapping for,
and JSContact properties without a vCard mapping are kept in `JSPROP` lines.

- `AddressBook/get` — address books (`id`, `name`, `description`, `sortOrder`, `isDefault`,
  `isSubscribed`, `shareWith` = null, `myRights`)
- `AddressBook/changes` — empty for the current state, otherwise `cannotCalculateChanges` (refetch
  with `/get`)
- `AddressBook/set` — create / update / destroy; `onDestroyRemoveContents` (without it a book with
  contacts is `addressBookHasContents`), `onSuccessSetIsDefault`, `ifInState`. Sharing is refused
  (`forbidden`)
- `ContactCard/get` — cards by id (`ids: null` = all, at most 500), `properties`
- `ContactCard/changes` — created / updated / destroyed since a state, `maxChanges`
- `ContactCard/query` — filter `inAddressBook`, `uid`, `hasMember`, `kind`, `createdBefore/After`,
  `updatedBefore/After`, `text`, `name`, `name/given`, `name/surname`, `name/surname2`, `nickname`,
  `organization`, `email`, `phone`, `onlineService`, `address`, `note`, with `AND`/`OR`/`NOT`; sort
  by `name` (default), `name/given`, `name/surname`, `name/surname2`, `created`, `updated`;
  `position`, `anchor`, `limit` (at most 500)
- `ContactCard/queryChanges` — always `cannotCalculateChanges`
- `ContactCard/set` — create (default address book when `addressBookIds` is absent; a missing
  `uid` becomes `urn:uuid:…`), update with a PatchObject (moving between books through
  `addressBookIds`), destroy; `ifInState`; a duplicate `uid` is `alreadyExists`

```json
["ContactCard/set", {"accountId": "{tenant}:{user}", "create": {"c1": {
  "@type": "Card", "version": "1.0",
  "name": {"full": "Asha Rao", "components": [{"kind": "given", "value": "Asha"}, {"kind": "surname", "value": "Rao"}]},
  "emails": {"e1": {"address": "asha@example.com", "contexts": {"work": true}}},
  "phones": {"p1": {"number": "+91 90000 00000", "features": {"mobile": true}}}
}}}, "s0"]
```

`/jmap/eventsource` sends `ContactCard` and `AddressBook` states in its `StateChange` frames.

**Response:**
```json
{
  "methodResponses": [
    ["Calendar/get", { "accountId": "...", "state": "...", "list": [...] }, "c0"],
    ["CalendarEvent/get", { "accountId": "...", "state": "...", "list": [...] }, "e0"]
  ],
  "sessionState": "a1b2c3d4"
}
```

---

## 11. CalDAV — `/dav/`

Auth: **Basic Auth** (email + app password) or **JWT Bearer**

Full RFC 4791/4918 WebDAV/CalDAV implementation. Path structure:

```
/dav/{tenant}/{user}/                             → Principal resource
/dav/{tenant}/{user}/calendars/                   → Calendar home collection
/dav/{tenant}/{user}/calendars/{calendar}/        → Calendar collection
/dav/{tenant}/{user}/calendars/{calendar}/{uid}.ics → Event resource
```

**Supported WebDAV/CalDAV methods:**
- `OPTIONS` — Returns `Allow` + `DAV` headers
- `PROPFIND` — Query properties (Depth: 0, 1)
- `PROPPATCH` — Modify properties (displayname, color, description)
- `REPORT` — `calendar-query`, `calendar-multiget`, `sync-collection`
- `GET` — Retrieve ICS event
- `PUT` — Create/update event (uses `If-Match` ETag for conflict detection)
- `DELETE` — Delete event or calendar
- `MKCALENDAR` — Create a new calendar
- `MOVE` — Move event between calendars
- `COPY` — Copy event
- `LOCK` / `UNLOCK` — WebDAV locking

The principal also advertises `addressbook-home-set` for CardDAV (section 11a).

---

## 11a. CardDAV — `/dav/{tenant}/{user}/addressbooks/`

Auth: **Basic Auth** (email + app password) or **JWT Bearer**, as CalDAV. Only your own
`/dav/{tenant}/{user}/` is served (`403` otherwise).

```
/.well-known/carddav                                → 307 to /dav/ (public, RFC 6764)
/dav/{tenant}/{user}/addressbooks/                  → Address-book home (default "Contacts" book created on first use)
/dav/{tenant}/{user}/addressbooks/{book}/           → Address book
/dav/{tenant}/{user}/addressbooks/{book}/{name}.vcf → Contact
```

**Methods (RFC 6352):**
- `PROPFIND` — home (Depth 1 lists books), address book (`displayname`, `addressbook-description`,
  `getctag`, `sync-token`, `supported-address-data` 3.0/4.0, `max-resource-size` 1048576,
  `supported-report-set`; Depth 1 lists contacts), contact (`getetag`, `getcontenttype`,
  `getcontentlength`, `getlastmodified`, `address-data`)
- `PROPPATCH` — `displayname`, `addressbook-description` (all or nothing)
- `MKCOL` — extended MKCOL creates an address book; the `{book}` segment must be a lowercase UUID
- `GET` / `HEAD` — the stored vCard, `text/vcard; charset=utf-8`, with its ETag
- `PUT` — store a vCard exactly as sent. One card, `VERSION` 3.0 or 4.0, `UID` required, at most
  1 MiB. `201` new / `204` replaced, with the ETag. `If-Match` / `If-None-Match` → `412` when they
  fail. Errors: `415` not a vCard content type; `403 valid-address-data`; `403 max-resource-size`;
  `409 no-uid-conflict` (the UID is another contact's, its href in the body)
- `DELETE` — a contact (`If-Match` honoured) or an address book
- `REPORT` — `addressbook-multiget`; `addressbook-query` (`prop-filter` / `text-match` with
  `contains`, `equals`, `starts-with`, `ends-with`, negation, `is-not-defined`, `anyof`/`allof`;
  collations `i;ascii-casemap`, `i;unicode-casemap`, `i;octet`; `nresults`); `sync-collection`
  (deleted contacts as `404`, unknown token `403 valid-sync-token`)

Not supported: `param-filter` (`403 supported-filter`), `address-data` conversion between vCard
versions or property subsets (the stored card is returned), locks.

---

## 12. Data Models

All JSON field names match these models exactly.

### Calendar
```json
{
  "id": "uuid",
  "tenant_id": "uuid",
  "user_id": "uuid",
  "name": "Personal",
  "description": "My default calendar",
  "color": "#4F46E5",
  "timezone": "UTC",
  "sort_order": 0,
  "ctag": "...",
  "sync_token": "...",
  "is_default": true,
  "is_visible": true,
  "is_readonly": false,
  "supported_components": ["VEVENT", "VTODO"],
  "max_resource_size": 10485760,
  "properties": {},
  "created_at": "2026-02-26T10:00:00Z",
  "updated_at": "2026-02-26T10:00:00Z"
}
```

### Event
```json
{
  "id": "uuid",
  "tenant_id": "uuid",
  "user_id": "uuid",
  "calendar_id": "uuid",
  "uid": "unique-uid@caldev",
  "summary": "Team Meeting",
  "description": "Weekly standup",
  "location": "Room 42",
  "dtstart": "2026-02-26T14:00:00Z",
  "dtend": "2026-02-26T15:00:00Z",
  "duration": "",
  "all_day": false,
  "recurrence_rule": "FREQ=WEEKLY;BYDAY=MO",
  "recurrence_id": "",
  "sequence": 0,
  "status": "CONFIRMED",
  "transparency": "OPAQUE",
  "classification": "PUBLIC",
  "organizer": "mailto:user@example.com",
  "attendees": [
    {
      "email": "colleague@example.com",
      "display_name": "Jane Doe",
      "role": "REQ-PARTICIPANT",
      "status": "NEEDS-ACTION",
      "rsvp": true,
      "type": "INDIVIDUAL"
    }
  ],
  "categories": ["Work", "Meeting"],
  "priority": 0,
  "url": "",
  "geo": "",
  "dtstamp": "2026-02-26T10:00:00Z",
  "etag": "\"abc123\"",
  "raw_ics": "BEGIN:VCALENDAR...",
  "size_bytes": 1234,
  "component_type": "VEVENT",
  "properties": {},
  "created_at": "2026-02-26T10:00:00Z",
  "updated_at": "2026-02-26T10:00:00Z"
}
```

### CalendarSubscription
```json
{
  "id": "uuid",
  "tenant_id": "uuid",
  "user_id": "uuid",
  "calendar_id": "uuid",
  "source_type": "google | outlook | ics_url",
  "source_url": "https://...",
  "display_name": "Indian Holidays",
  "color": "#10B981",
  "auth_type": "none | basic | bearer | api_key",
  "is_enabled": true,
  "sync_interval": 3600,
  "last_synced_at": "2026-02-26T12:00:00Z",
  "last_etag": "",
  "last_error": "",
  "error_count": 0,
  "events_count": 535,
  "created_at": "2026-02-26T10:00:00Z",
  "updated_at": "2026-02-26T12:00:00Z"
}
```

> **Note:** `auth_credentials` is never returned in API responses (redacted with `json:"-"`).

### AppPassword
```json
{
  "id": "uuid",
  "user_id": "uuid",
  "label": "MacBook Calendar",
  "scopes": [],
  "last_used_at": "2026-02-26T12:00:00Z",
  "created_at": "2026-02-26T10:00:00Z"
}
```

> **Note:** `password_hash` is never returned in API responses.

---

## 13. Route Summary Table

| Method | Path | Auth | Description |
|---|---|---|---|
| `GET` | `/health` | None | Health check |
| `ALL` | `/.well-known/caldav` | None (public) | CalDAV discovery (RFC 6764): `307` → `/dav/` |
| `ALL` | `/.well-known/carddav` | None (public) | CardDAV discovery (RFC 6764): `307` → `/dav/` |
| `GET` | `/.well-known/jmap` | None (public) | JMAP autodiscovery (RFC 8620 §2.2): `307` → `/jmap/session` |
| `PROPFIND` | `/dav/` | Basic/JWT | DAV context root: returns `current-user-principal` |
| `*` | `/dav/{tenant}/{user}/...` | Basic/JWT | CalDAV (WebDAV methods) |
| `*` | `/dav/{tenant}/{user}/addressbooks/...` | Basic/JWT | CardDAV address books and contacts |
| `GET` | `/jmap/session` | JWT | JMAP session resource |
| `POST` | `/jmap/api` | JWT | JMAP method calls (calendars and contacts) |
| `GET` | `/feeds/{tenant}/{user}/` | Basic/JWT | ICS feed index (JSON) |
| `GET` | `/feeds/{tenant}/{user}/{cal}.ics` | Basic/JWT | Single calendar ICS feed |
| `GET` | `/feeds/{tenant}/{user}/all.ics` | Basic/JWT | Merged ICS feed |
| `GET` | `/api/app-passwords/` | JWT | List app passwords |
| `POST` | `/api/app-passwords/` | JWT | Create app password (generated or chosen) |
| `PATCH` | `/api/app-passwords/:id` | JWT | Rename or change password |
| `DELETE` | `/api/app-passwords/:id` | JWT | Revoke app password |
| `GET` | `/api/subscriptions/` | JWT | List subscriptions |
| `POST` | `/api/subscriptions/` | JWT | Create subscription |
| `GET` | `/api/subscriptions/:id` | JWT | Get subscription |
| `PUT` | `/api/subscriptions/:id` | JWT | Update subscription |
| `DELETE` | `/api/subscriptions/:id` | JWT | Delete subscription |
| `POST` | `/api/subscriptions/:id/sync` | JWT | Trigger manual sync |
| `GET` | `/api/calendars/:id/smtp` | JWT | Get calendar SMTP configuration |
| `PUT` | `/api/calendars/:id/smtp` | JWT | Upsert calendar SMTP configuration |
| `POST` | `/api/calendars/:id/smtp/test` | JWT | Test calendar SMTP connectivity |
| `DELETE` | `/api/calendars/:id/smtp` | JWT | Delete calendar SMTP configuration |
| `GET` | `/api/calendars/:id/mail-delivery` | JWT | How the calendar sends its emails, and its options |
| `PUT` | `/api/calendars/:id/mail-delivery` | JWT | Choose auto / smtp / relay / system |
| `GET` | `/api/public/rsvp` | Signed token | Public web RSVP page (shows choices / asks to confirm) |
| `POST` | `/api/public/rsvp` | Signed token | Public web RSVP: records the answer |
| `POST` | `/api/scheduling/rsvp` | JWT | In-app user RSVP endpoint |
| `POST` | `/api/scheduling/incoming` | JWT | Inbound iMIP webhook (mail server) |
| `POST` | `/api/users/onboard`, `/api/calendar/onboard` | JWT (own email) or `X-API-Key` (key's domain) | Create account + default calendar |
| `GET` | `/api/api-keys` | JWT | List your onboarding API keys |
| `POST` | `/api/api-keys` | JWT | Create an onboarding API key (shown once) |
| `DELETE` | `/api/api-keys/:id` | JWT | Revoke one of your keys |
| `GET` | `/api/mcp-keys/` | JWT (standalone) | List your MCP API keys |
| `POST` | `/api/mcp-keys/` | JWT (standalone) | Create an MCP API key `as_mcp_…` (shown once) |
| `DELETE` | `/api/mcp-keys/:id` | JWT (standalone) | Revoke one of your MCP API keys |
| `GET` | `/.well-known/oauth-authorization-server` | None (standalone) | OAuth server metadata (RFC 8414) |
| `POST` | `/oauth/register` | None (standalone) | Register an OAuth client (RFC 7591) |
| `GET`/`POST` | `/oauth/authorize` | Email + app password on the page (standalone) | Sign-in and consent |
| `POST` | `/oauth/token` | OAuth client (standalone) | Exchange a code or refresh token |
| `POST` | `/oauth/revoke` | OAuth client (standalone) | Revoke a refresh token |
| `GET` | `/api/oauth-apps/` | JWT (standalone) | Apps you allowed |
| `DELETE` | `/api/oauth-apps/:client_id` | JWT (standalone) | Disconnect an app |
| `GET` | `/api/admin/api-keys` | Admin key | List all keys (`?owner_email=`) |
| `POST` | `/api/admin/api-keys` | Admin key | Create a key for any owner email |
| `DELETE` | `/api/admin/api-keys/:id` | Admin key | Revoke any key |
| `POST` | `/api/admin/users` | Admin key | Onboard any email |

---

## 14. Error Responses

All REST API errors follow this format:
```json
{
  "error": "description of the error"
}
```

Sync errors may include additional detail:
```json
{
  "error": "sync failed",
  "details": "HTTP 404: Not Found"
}
```

Common HTTP status codes:
- `200` — Success
- `201` — Created
- `204` — No Content (successful delete)
- `304` — Not Modified (ETag match on feeds)
- `400` — Bad Request (validation error)
- `401` — Unauthorized (missing or invalid credentials)
- `403` — Forbidden (e.g. onboarding outside your scope, read-only calendar, suspended account)
- `404` — Not Found
- `409` — Conflict (e.g. too many API keys)
- `412` — Precondition Failed (CalDAV `If-Match` / `If-None-Match`)
- `413` — Request body too large (10 MB, also after decompression)
- `415` — Unsupported `Content-Encoding`
- `429` — Too Many Requests (rate limited, or Basic Auth locked after failed logins)
- `500` — Internal Server Error
