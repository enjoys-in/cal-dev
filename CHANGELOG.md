# Changelog

All notable changes to CalDev. The version lives in one place, `internal/version/version.go`:
bump it and add an entry here in the same commit.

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
