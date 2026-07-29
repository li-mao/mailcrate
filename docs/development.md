# Development Guide

This repository currently delivers the Web control plane only. It creates and
manages sandbox mailbox identities and batches, but it does not yet implement
SMTP Submission, IMAP, Thunderbird protocol access, message storage, MIME and
attachment enforcement, or runtime delivery quotas.

## Prerequisites

- Go 1.24.4 or a compatible Go 1.24 toolchain.
- Node.js `^20.19.0` or `>=22.12.0`, plus npm. This matches Vite and the
  audited transitive dependency graph in `web/package-lock.json`.
- A Redis-compatible server for local sessions and login rate limits.
- A local filesystem directory writable by the process for a development
  libSQL database, or a Turso database and token.

Install the locked frontend dependencies with `cd web && npm install`. Do not
commit `web/node_modules`, `web/dist`, `build`, `.env`, databases, or generated
credentials.

## Configuration

Copy the variable names from `.env.example` into an ignored local environment
file or a process-secret manager. Export them before running the server. The
application does not parse `.env` files itself.

For local libSQL, use a `file:` URL without credentials, for example
`file:var/mailsendbox.db`. Create the parent directory first. Relative paths are
resolved from the server process working directory. For Turso, use the
provider's `libsql://` or HTTPS URL and set `TURSO_AUTH_TOKEN`; never append a
token to `TURSO_URL`. Production validates remote URLs and requires the token.

Development Redis may use `redis://localhost:6379`. Production requires a
`rediss://` URL. User information in a Redis URL is secret and must be supplied
through the deployment secret store, never source control, frontend variables,
command history, screenshots, test fixtures, or logs.

Set `WEB_DIST_DIR=web/dist` when running from the repository root. Startup
fails closed if that directory has no regular `index.html`. The Go process
serves the built Vue assets and SPA routes itself; `/api` and `/health` always
take precedence over the SPA fallback.

Exactly four initial accounts are configured only through these environment
variables:

- `BOOTSTRAP_ADMIN_USERNAME` and `BOOTSTRAP_ADMIN_PASSWORD`
- `BOOTSTRAP_USER_1_USERNAME` and `BOOTSTRAP_USER_1_PASSWORD`
- `BOOTSTRAP_USER_2_USERNAME` and `BOOTSTRAP_USER_2_PASSWORD`
- `BOOTSTRAP_USER_3_USERNAME` and `BOOTSTRAP_USER_3_PASSWORD`

Use unique development-only values. Bootstrap is idempotent and does not
replace an existing account's role or password on restart. No real or example
password belongs in this document.

`SESSION_SECRET` authenticates CSRF tokens and must be random. Set
`ACTIVATION_CODE_PEPPER` to an independent random secret used when hashing
formal activation codes. Neither value may be reused as a bootstrap password,
node secret, Turso token, or Redis credential. `PUBLIC_ORIGIN` must be the exact
browser origin, such as `http://localhost:8080`, with no trailing slash.

`MAIL_DOMAIN=mail.test` is suitable for local mailbox identities. It does not
make the domain resolvable. The Web server can be opened as `localhost`; a
browser on another machine must use a reachable host and an exactly matching
`PUBLIC_ORIGIN`. Thunderbird cannot connect yet because SMTP and IMAP listeners
are not implemented. Future local protocol testing will also require hosts or
DNS entries that resolve the configured protocol hostnames.

## Build, Test, and Run

From the repository root:

```sh
make test
make build
make run
```

`make test` runs all Go tests and the Vue test suite. The Go integration tests
open a loopback miniredis listener. `make build` writes the Vue bundle to
`web/dist` and the Go executable to `build/mailsendbox`; both paths are ignored.
`make run` rebuilds the Vue bundle and runs the Go server using the exported
environment.

After startup, `GET /health/live` verifies only that the HTTP handler is alive.
`GET /health/ready` probes libSQL/Turso and Redis. A dependency failure returns
HTTP 503 without returning an endpoint, token, credential, or raw driver error.

Before an ordinary user can receive a trial batch, an administrator must use
the control plane to register a node and securely capture its one-time node
secret. The node must then report healthy through
`POST /api/v1/nodes/{node-id}/health`. Startup intentionally does not generate
or print a replacement node secret.

## Current Limits

The control plane does not make this a complete or production-ready mailbox
service. SMTP/IMAP listeners, Thunderbird compatibility, protocol TLS,
16 KiB raw-message and 2 KiB decoded-body limits, MIME allowlisting, attachment
rejection, recipient and quota enforcement, cleanup workers, TOTP, operational
metrics, and live Turso/Upstash smoke tests remain separate work. Do not expose
the administrator console publicly until the production controls in
`docs/operations.md` are implemented.
