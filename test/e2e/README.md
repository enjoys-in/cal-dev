# End-to-end test: mail delivery (standalone)

Builds the server from this checkout, starts it with no mail relay configured, and drives it over
HTTP: admin API, CalDAV, CardDAV, JMAP, `/api/calendars/:id/mail-delivery` and MCP. Two fake SMTP servers
stand in for the server-wide SMTP server (`SMTP_HOST`) and a calendar's own SMTP server.

What it checks:

- a new calendar is `auto`, and its invitations go out through the server-wide SMTP server, sent
  as `"<sender> via <SMTP_FROM_NAME>"` with Reply-To set to the sender
- with an SMTP server saved for the calendar, `auto` uses that server and signs in with its login
- `system` and `smtp` each use only their own way out
- a failing calendar SMTP server: `auto` falls back to the server-wide one, `smtp` keeps trying it
- modes that cannot work are refused (409); unknown modes get 400; another user's calendar gets 404
- deleting a calendar's SMTP server puts an `smtp` calendar back on `auto`
- delivered messages are marked `sent`; with nothing configured they are marked
  `unconfigured_smtp` with the reason, and no email is sent
- JMAP `Calendar/get` shows `mailDelivery` and the right `canSendInvitations`
- MCP is on by default and accepts a CalDev JWT
- the email footer and the .ics `PRODID` carry the default brand (Airsend, powered by Enjoys)
- with `CALDEV_MODE=standalone`, `/api/mcp-keys` creates `as_mcp_` keys that `/mcp` accepts (checked in
  CalDev's database) and refuses as soon as they are revoked
- in standalone CalDev is the OAuth server: an MCP client registers itself, the user allows it with
  email + app password (a wrong one is refused), the code is exchanged once (PKCE) for tokens that
  `/mcp` accepts, the refresh token rotates, and a disconnected app can no longer refresh
- `cmd/token` signs a JWT that onboards a new account and works on JMAP; it refuses to run without
  `AUTH_JWT_SECRET`
- contacts: `/.well-known/carddav` and the principal lead to the address-book home and its default
  book; a CardDAV `PUT` (app password) is returned byte for byte, `If-None-Match` and a duplicate
  UID are refused, `sync-collection` and `addressbook-query` find the card; JMAP
  `ContactCard/query`/`get` see it as JSContact, and a JMAP patch reaches CardDAV with unknown vCard
  properties kept; the MCP `search_contacts` and `create_contact` tools work on the same book; a
  CardDAV `DELETE` shows up as `404` in `sync-collection` and as destroyed in
  `ContactCard/changes`; another user is refused
- migration 013 is applied, and the database refuses unknown modes

## Run

From the repository root, with a Postgres user that may `CREATE DATABASE` and a Redis/Valkey server
that has an empty DB number between 8 and 15:

```sh
E2E_PG_HOST=127.0.0.1 E2E_PG_PORT=5432 E2E_PG_USER=postgres E2E_PG_PASSWORD=... \
E2E_REDIS_ADDR=127.0.0.1:6379 go run ./test/e2e
```

| Variable | Default | Meaning |
|---|---|---|
| `E2E_PG_HOST` / `E2E_PG_PORT` | `127.0.0.1` / `5432` | Postgres server |
| `E2E_PG_USER` / `E2E_PG_PASSWORD` | `postgres` / empty | Login that may create databases |
| `E2E_PG_DB` | `postgres` | Database to connect to for `CREATE DATABASE` |
| `E2E_REDIS_ADDR` | `127.0.0.1:6379` | Redis/Valkey server (no password) |
| `E2E_PORT` | `18443` | Port the server under test listens on |
| `E2E_REPO` | `.` | Repository root |
| `E2E_WORK` | temporary directory | Where the server binary and `server.log` go |

It creates `caldev_e2e_<timestamp>` and drops it at the end. It also deletes its Redis keys, which
use their own prefix, and removes the temporary directory when every check passed. When a check
fails, the server log path is printed.

Exit status: `0` all checks passed, `1` a check failed, `2` the setup failed. The server runs on
`127.0.0.1` and the fake SMTP servers on random local ports, so nothing leaves the machine.
