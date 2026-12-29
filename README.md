# coredraw

Whiteboards for the Core dashboard, served as a downstream service behind
[coregateway](https://github.com/ejsadiarin/coregateway/blob/main/README.md).
The dashboard's **Draw** section (`web/` in coregateway) is its UI; decisions: `docs/adr/`. Each
board belongs to one user and is saved whole, as a snapshot.

## Quick start

**The easy way: run it with everything else.** From a coregateway checkout,
its `local-up` target builds and starts coredraw, the gateway, the other services
and the dashboard, with their own Postgres. See coregateway's
[Quick start](https://github.com/ejsadiarin/coregateway/blob/main/README.md#quick-start-the-whole-stack-locally).

**Run this repo's code against that stack.** With coregateway's `local-up` target
running, a native coredraw can use the same database and gateway. Put
this in `.env`:

```sh
DATABASE_URL=postgresql://coredraw_role:cdpw@localhost:25432/coredb?sslmode=disable
MIGRATION_URL=postgresql://neondb_owner:owner@localhost:25432/coredb?sslmode=disable&options=-c%20search_path%3Dcoredraw
PORT=16971
JWT_ISSUER=https://gateway.internal
JWT_AUDIENCE=coredraw
JWT_JWKS_URL=http://localhost:28080/.well-known/jwks.json
```

```sh
make run
```

The stack's gateway keeps sending dashboard traffic to its own coredraw
container, so use this to run code against real tables, not to replace the
container.

## Production prerequisites

- **Database:** the `coredraw` schema and `coredraw_role`. With `MIGRATION_URL`
  (as the owner) and `DATABASE_URL` (as `coredraw_role`, any password) in
  `.env` (see below), run:

  ```sh
  make db-setup
  ```

  It creates the role with a generated password and writes it into `.env`,
  runs `internal/db/bootstrap.sql` and the migrations, and checks that the
  role lands in its schema. It is safe to run again. It needs `psql`,
  `openssl` and [goose](https://github.com/pressly/goose)
  (`go install github.com/pressly/goose/v3/cmd/goose@latest`).
- **The gateway:** running and reachable at `JWT_JWKS_URL`. coredraw refuses
  to start without its signing keys.
- **`.env`:** copy `.env.example`. `JWT_AUDIENCE` is `coredraw` alone, never
  the gateway's comma-separated list.
- **One image:** `Dockerfile.coredraw-api`. Run `make migrate-up` before
  deploying a new image; nothing migrates at start, and an image whose newest
  migration has not run exits and says which.
- **Stopping:** on SIGTERM it takes no new requests and lets those under way
  finish, for up to 20 seconds.

The database is Postgres 18, in coregateway's own stack (`coredb`, port 5433;
on Neon until 2026-11-30, which is where the owner role's name,
`neondb_owner`, comes from). In `.env`:

```sh
DATABASE_URL=postgresql://coredraw_role:<password>@coredb:5433/coredb?sslmode=disable
MIGRATION_URL=postgresql://neondb_owner:<password>@coredb:5433/coredb?options=-c%20search_path%3Dcoredraw&sslmode=disable
```

`coredb` resolves inside the Compose network, and on the host with
`127.0.0.1 coredb` in `/etc/hosts`. On k3s, `DATABASE_URL` goes through the
pooler and `MIGRATION_URL` straight to the primary: [the k3s guide](https://github.com/ejsadiarin/core-infra/blob/main/docs/homelab-k3s.md) section 15.2.

No other accounts are needed. For the whole stack's database setup, see
coregateway's [Setting up the database](https://github.com/ejsadiarin/coregateway/blob/main/README.md#setting-up-the-database). To
deploy a change to production, on k3s: [coregateway's runbook](https://github.com/ejsadiarin/coregateway/blob/main/docs/runbooks/core-on-k3s.md)
(`scripts/deploy.sh "<why>" coredraw`, from that repository).

## Environment variables

| Variable | Default | What |
|---|---|---|
| `DATABASE_URL` | (required) | Runtime connection, as `coredraw_role` |
| `MIGRATION_URL` | (required to migrate) | Migrations and `db-setup` only, as the owner |
| `PORT` | `6971` | |
| `JWT_JWKS_URL` | `https://gateway.internal/.well-known/jwks.json` | The gateway's signing keys; on Compose `http://coregateway-api:8080/.well-known/jwks.json` |
| `JWT_ISSUER` | `https://gateway.internal` | Must match the gateway's |
| `JWT_AUDIENCE` | `coredraw` | |

## API

Every `/api/coredraw` route needs a gateway-minted internal token (audience
`coredraw`), and only sees the caller's own boards. The one exception is the
gateway's targeted read, which lets an admin read another user's.

| Method | Path | What it does |
|---|---|---|
| GET | `/health` | Liveness and connection pool counts, no token; never queries the database |
| GET | `/api/coredraw/boards` | List your boards |
| POST | `/api/coredraw/boards` | Create a board |
| GET | `/api/coredraw/boards/{id}` | Read a board |
| GET | `/api/coredraw/boards/{id}/preview` | A board's preview (PNG) |
| PUT | `/api/coredraw/boards/{id}` | Save a board's contents |
| PATCH | `/api/coredraw/boards/{id}` | Rename a board |
| DELETE | `/api/coredraw/boards/{id}` | Delete a board |
| GET | `/api/coredraw/export` | The draw part of a coregateway export (`schemas/draw.v1.json`) |
| DELETE | `/api/coredraw/owner` | Delete everything of the token's user: only the gateway can call it, for a user whose deletion is due, and it is safe to repeat (coregateway ADR-0011). A new table with a user column joins the list in `internal/erase/erase.go` |
| POST | `/api/coredraw/import` | Import a draw part, at most 25 MB; `?dry_run=true` only reports. Your own file keeps its ids, another account's is copied under ids derived for you; the demo account can't import |

A create may carry the web's `id` (a UUID): resending one you hold returns
that board (200), and another user's is a plain 409. A create, save or rename
may carry `edited_at` (RFC 3339, capped at now, absent means now): the title
and doc each apply only when it is at or after their stored edit time; the
snapshot is guarded by `revision` alone (409 when stale). See
[ADR-0001](docs/adr/0001-offline-saves-merge-per-element.md).

A save may also carry `preview`, the drawing as a base64 PNG of at most
256 KiB: absent keeps the board's preview, empty clears it. The list and a
board read carry `preview_revision` (null with no preview), and
`/boards/{id}/preview` serves it. See
[ADR-0002](docs/adr/0002-the-web-sends-each-boards-preview.md).

Example requests: `coredraw-api.http`.

## Development

Go 1.26+, with [sqlc](https://sqlc.dev) and goose. Docker is needed for the
integration tests.

| Command | What it does |
|---|---|
| `make run` | Run the API |
| `make build` | Build `bin/coredraw-api` |
| `make test` | Unit and Docker-backed integration tests |
| `make test-unit` | Unit tests only, no Docker |
| `make db-setup` | One-time database setup (above) |
| `make db-rotate-password` | New `coredraw_role` password into `.env`; restart afterwards |
| `make migrate-up` / `migrate-down` / `migrate-status` | Migrations against `MIGRATION_URL` |
| `make migrate-create` | New migration |
| `make sqlc` | Regenerate after editing SQL in `internal/db/queries/` |
| `make sqlc-check` | Fail when the generated code is stale |
| `make docker-build` | Build the image |
