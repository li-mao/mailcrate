# Development Guide

mailcrate.dev delivers a Web control plane plus an SMTP Submission and IMAP
implementation for short-lived test mailbox batches. Protocol messages are
stored in libSQL/Turso. The IMAP service supports reading, flags, COPY/MOVE and
EXPUNGE. SMTP delivery quotas are enforced atomically through Redis, and a
background worker deletes expired batches and their messages. A reconciliation
worker periodically lowers Redis quota counters to database usage.

## Prerequisites

- Go 1.25.0 or a compatible Go 1.25 toolchain.
- Node.js `^20.19.0` or `>=22.12.0`, plus npm.
- A Redis-compatible server for sessions and login rate limits.
- A writable local directory for a development libSQL database, or a shared
  Turso database and token.

Install the locked frontend dependencies once:

```sh
cd web
npm install
```

Do not commit `web/node_modules`, `web/dist`, `build`, `.env`, database files,
or generated credentials.

## Configuration

The application reads configuration from the process environment; it does not
load `.env` files. Use an ignored local file or a process-secret manager and
export only the variables consumed by the current configuration.

For local libSQL, set `TURSO_URL` to a `file:` URL such as
`file:var/mailcrate.db` and create its parent directory first. Relative paths
are resolved from the server working directory. For Turso, use the provider's
`libsql://` or HTTPS URL, keep `TURSO_AUTH_TOKEN` separate, and never append the
token to the URL.

Development Redis may use `redis://localhost:6379`. Production requires a
shared `rediss://` endpoint. Every application instance in an environment must
use the same Turso database and Redis namespace so requests and sessions can be
handled by any instance.

Set the application-wide mailbox connection metadata with:

- `MAIL_DOMAIN`, for generated mailbox addresses;
- `SMTP_HOSTNAME`, for the global SMTP hostname;
- `IMAP_HOSTNAME`, for the global IMAP hostname.
- `SMTP_ADDR` and `IMAP_ADDR`, for listener addresses (development defaults
  are `:2525` and `:1143`);
- `SMTP_PORT` and `IMAP_PORT`, for the ports advertised to clients (defaults
  are `2525` and `1143`).

These hostnames are returned to every batch and are not tied to an application
instance. DNS remains an operator responsibility. Production requires
`PROTOCOL_TLS_CERT` and `PROTOCOL_TLS_KEY`; whenever both are configured in any
environment, SMTP offers STARTTLS and IMAP serves implicit TLS. Without them,
the protocol listeners run unencrypted with plaintext authentication, which is
intended only for local development.

Set `HTTP_ADDR`, `WEB_DIST_DIR`, and `PUBLIC_ORIGIN` for the Web process.
`WEB_DIST_DIR=web/dist` is appropriate from the repository root. The directory
must contain a regular `index.html`; `/api` and `/health` take precedence over
the SPA fallback. `PUBLIC_ORIGIN` must exactly match the browser origin and
must not have a trailing slash.

`SESSION_SECRET` authenticates CSRF tokens. `ACTIVATION_CODE_PEPPER` hashes
formal and unit codes. Use independent random values and do not reuse a
bootstrap password, Turso token, or Redis credential.

Sending quotas are counted per recipient: a message to N recipients consumes
N of the quota (1 message to 4 people = 4 units), and each unit corresponds to
one stored INBOX copy. `MAILBOX_HOURLY_BASE` (default 15) is the per-mailbox
hourly base, `MAILBOX_DAILY_UNIT_BASE` (default 100) is the whole-batch daily
base per five-mailbox unit, and `MAX_SENDING_MULTIPLIER` (default **2**) is the
maximum total sending multiplier. A sending unit is a total layer, not an extra
layer: `S=1` is 1x, `S=2` is 2x. A group send is prorated: one message to N
recipients counts as N.

Web login and SMTP/IMAP password verification share an `internal/authgate`
semaphore capped at 4 concurrent Argon2 checks (about 256 MiB at 64 MiB each).
Additional checks queue; capacity mailbox creation hashing is separate.

The database pool is bounded in `internal/store/libsql`:

- `MaxOpenConns=16`（并发上限，不会预先打开 16 条）
- `MaxIdleConns=4`（空闲通常只保留 1–4 条）
- `ConnMaxIdleTime=5m`、`ConnMaxLifetime=30m`

The complete version, custom-capacity, and redemption rules are defined in
[capacity-model.md](capacity-model.md).

`DELIVERY_QUEUE_ENABLED` (default `false`) selects the optional asynchronous
SMTP path. When true, SMTP validates the sender/recipients/quota, writes the
job to the Redis Stream `mailcrate:delivery`, and returns 250; one worker
persists it to Turso. The queue cap is 10,000, retries are 3 after the first
attempt, terminal failures go to `mailcrate:delivery:dlq`, and
`delivery_id` makes redelivery idempotent. The worker uses a 30-second block,
a dedicated 35-second Redis read timeout, and `XAUTOCLAIM` for pending entries
older than 60 seconds. Leave false for the original synchronous behavior.

`ADMIN_STATS_INTERVAL` (default `30m`) controls how often the admin runtime
panel refreshes its snapshot (Redis/database counts, CPU, disk).

`CLEANUP_INTERVAL` (default `30m`) controls expired batch/mailbox/audit cleanup
and the independent 168-hour message-retention cleanup. Message retention is
fixed at 7 days and is not configurable.
`QUOTA_RECONCILE_INTERVAL` (default `30m`) controls how often Redis quota
counters are lowered to database usage after crashes. Raising these intervals
reduces Turso requests and Upstash commands; lowering them deletes expired data
or repairs quota reservations sooner. Empty, invalid, or non-positive values
fall back to the defaults.

Production requires `TURSO_URL` to be a remote `libsql://` (or `https://`)
database and `REDIS_URL` to be `rediss://` with TLS; local `file:` databases
and plain `redis://` are development-only.

Exactly four initial accounts are configured with:

- `BOOTSTRAP_ADMIN_USERNAME` and `BOOTSTRAP_ADMIN_PASSWORD`;
- `BOOTSTRAP_USER_1_USERNAME` and `BOOTSTRAP_USER_1_PASSWORD`;
- `BOOTSTRAP_USER_2_USERNAME` and `BOOTSTRAP_USER_2_PASSWORD`;
- `BOOTSTRAP_USER_3_USERNAME` and `BOOTSTRAP_USER_3_PASSWORD`.

Usernames must be unique. Bootstrap is idempotent: restarting the service does
not replace an existing account's role or password. Use development-only
values locally and keep all real credentials out of source control and logs.

## GitHub OAuth Login

Visitor logins use GitHub OAuth; the four fixed bootstrap accounts continue to
log in with passwords through the hidden `/login` page. Configure the OAuth
application with:

- `GITHUB_CLIENT_ID` and `GITHUB_CLIENT_SECRET` — set both or neither. When
  both are set, the home page offers "使用 GitHub 登录" and `POST /login`'s
  password form becomes the secondary path;
- the callback URL must be `<PUBLIC_ORIGIN>/api/v1/auth/github/callback`
  (production: `https://mailcrate.dev/api/v1/auth/github/callback`).

The first GitHub login creates a normal user account named after the GitHub
login (suffixed with `-2`, `-3`, … when the name is already taken) and binds it
to the GitHub identity, so subsequent logins resolve to the same account.
OAuth state lives in Redis for ten minutes and is consumed after one use.
GitHub users can only be `user` role; administrators must remain in the four
fixed accounts (or have an existing identity upgraded manually).

## Database Migrations

The server applies the embedded, versioned libSQL migrations automatically
when it opens the database. Migration application is serialized with an
immediate database write lock and recorded in `schema_migrations`; there is no
separate migration command for normal startup.

Treat committed migration files as immutable upgrade history. A schema change
must add the next migration file, register it in
`internal/store/libsql/migrate.go`, and add both fresh-database and upgrade-path
tests. Test rollback and incompatible historical data explicitly. Back up a
real deployment before releasing a new migration and never edit the migration
ledger manually.

## Formal Upgrade and Activation-Code Kinds

A user with a live trial batch can upgrade to a formal batch for free through
the Web console (`POST /api/v1/formal-upgrade`). The upgrade replaces the trial
immediately and is repeatable whenever a live trial exists; the seven-date
lifetime in `Asia/Shanghai` stays fixed. No formal activation codes are issued.

Administrators generate unit codes through the Web console or
`POST /api/v1/admin/activation-codes`; `unit` adds mailbox capacity or sending
capacity to a current formal batch.

Generated plaintext codes are shown only in the generation response. The
database stores their hashes. Copy the result into an approved secret-delivery
channel before closing the result view. An unused code can be disabled, but a
consumed code cannot be reassigned or changed to another kind or purpose.

## Build, Test, and Run

From the repository root:

```sh
make test
make build
make run
```

`make test` runs all Go tests and the Vue test suite. `make build` writes the
Vue bundle to `web/dist` and the Go executable to `build/mailcrate`.
`make run` rebuilds the Vue bundle and starts the Go server with the exported
environment.

Useful focused commands are:

```sh
go test ./...
go test -race ./...
go vet ./...
cd web && npm test -- --run
cd web && npm run build
```

For frontend hot reload, start the configured Go server on port 8080 and run
`cd web && npm run dev` in another terminal. Vite proxies `/api` to
`http://127.0.0.1:8080`; set `PUBLIC_ORIGIN` to the Vite browser origin for
that workflow.

After startup, `GET /health/live` checks the HTTP handler only.
`GET /health/ready` probes libSQL/Turso and Redis and returns HTTP 503 with
sanitized dependency labels when either shared dependency is unavailable.

## Current Limits

The protocol layer authenticates current mailbox credentials, rejects expired
batches, restricts SMTP recipients to the sender's batch, limits messages to
16 KiB, accepts any number of recipients within the sender's batch, and accepts
arbitrary MIME content (attachments included); the raw message bytes are stored
as-is in the database with no attachment-specific handling. IMAP lists `INBOX`,
`Sent`, and `Trash`, fetches messages, searches, appends client-side sent
copies, updates flags, copies and moves, and expunges. Runtime SMTP quotas are
enforced through Redis and expired batches are cleaned by a background worker at
`CLEANUP_INTERVAL` (default 30m). Each process
caps concurrent SMTP and IMAP connections (`SMTP_MAX_CONNECTIONS`,
`IMAP_MAX_CONNECTIONS`; zero disables the cap); over-capacity connections are
rejected with `421` on SMTP and closed on IMAP, and total capacity scales
horizontally with the number of instances. A quota reconciliation worker runs at
`QUOTA_RECONCILE_INTERVAL` (default 30m) and lowers Redis batch counters to
database usage (never raises them), repairing reservations lost to crashes.
Administrator logins can
require RFC 6238 time-based one-time codes, a zero-dependency `GET /metrics`
endpoint exposes HTTP and protocol connection metrics for Prometheus, and
security-relevant actions are recorded in `audit_events` and shown in the
administrator console with events pruned after 90 days. The `tests/interop`
package drives real SMTP and IMAP sessions the way Thunderbird does, covering
delivery to many same-batch recipients, fetch, flags, copy, move, expunge, and
append. IMAP runs on go-imap/v2; its protocol tests are wire-level and need a
local port. See `docs/operations.md` before exposing any deployment.
