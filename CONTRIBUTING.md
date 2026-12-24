# Contributing to CalDev

Thanks for helping. Bug reports, fixes, documentation and features are all welcome.

## Before you start

- For anything larger than a small fix, open an issue first so we can agree on the approach.
- Security problems: do **not** open a public issue. See [SECURITY.md](SECURITY.md).
- By contributing you agree that your contribution is licensed under the
  [Apache License 2.0](LICENSE), the license of this project.

## Development setup

You need Go 1.25+, PostgreSQL 14+ and Redis or Valkey. To run the server from source:

```sh
cp .env.example .env          # point DB_* and REDIS_URL at your services
go run ./cmd/server           # creates the schema and runs every migration on start
```

Requests are authenticated with JWTs signed with `AUTH_JWT_SECRET` (see [README.md](README.md#authentication)).

## Tests

Run all three before you open a pull request when your change touches what they cover.

```sh
gofmt -l .                    # must print nothing for the files you changed
go vet ./...
go test ./...                 # unit tests; no services needed
```

**Integration tests** (store, migrations, sync tokens) run against a real PostgreSQL. Each test
creates and drops its own database, so use a server you do not mind tests writing to:

```sh
CALDEV_TEST_DATABASE_URL='postgres://postgres:PASSWORD@127.0.0.1:5432/postgres?sslmode=disable' \
  go test ./internal/store/
```

Without `CALDEV_TEST_DATABASE_URL` these tests are skipped.

**End-to-end test** builds the server, starts it against a fresh database and drives it over HTTP
(CalDAV, JMAP, MCP, mail delivery). See [test/e2e/README.md](test/e2e/README.md):

```sh
E2E_PG_HOST=127.0.0.1 E2E_PG_USER=postgres E2E_PG_PASSWORD=... E2E_REDIS_ADDR=127.0.0.1:6379 \
  go run ./test/e2e
```

## Making changes

- **Database:** never edit a migration that has been released. Add a new numbered file in
  `migrations/`, list it in `cmd/server/main.go`, make it safe to run twice (`IF NOT EXISTS`), and
  update `schema/full_init.sql` to the new final shape.
- **Settings:** add new environment variables to `internal/config`, `.env.example` and the README.
  Renaming one? Keep reading the old name as a fallback so running deployments do not break.
- **Version:** the version lives only in `internal/version/version.go`. A release bumps it and adds
  a `CHANGELOG.md` entry in the same commit.
- **API changes:** update `docs/API_REFERENCE.md` (and `docs/UI_GUIDE.md` for anything a web client
  uses).
- Keep pull requests focused: one change per pull request is easier to review.

## Commit messages

We use [Conventional Commits](https://www.conventionalcommits.org/):

```
feat(mail): per-calendar mail delivery
fix(sync): keep a calendar's creation sync token valid after changes
docs: CalDAV client setup for DAVx5
test(e2e): check the email footer
```

The scope is the area you changed (`caldav`, `jmap`, `mcp`, `mail`, `store`, `config`, ...).
Say in the body why the change is needed when the title does not make it obvious.
