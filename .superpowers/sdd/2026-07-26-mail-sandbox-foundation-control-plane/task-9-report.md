# Task 9 Report: Control Plane Acceptance and Operations

## Status

DONE_WITH_CONCERNS. The local control-plane lifecycle, production assembly,
health endpoints, static delivery, shutdown behavior, build commands, and
operator documentation are implemented and verified. Live Turso/Upstash
verification and a successful final npm registry audit remain external checks.

Implementation commit: `d74d119`.

## Implementation

- Added a real lifecycle integration suite using temporary libSQL and
  miniredis. It covers node readiness, trial creation, refresh without old
  credentials, administrator code generation, formal activation, repeat-use
  rejection, administrator batch absence, and JSON 404 message routes.
- Added `internal/application` as the production assembly and resource owner,
  including migrations/bootstrap, HTTP serving, sanitized errors, and bounded
  shutdown in HTTP, database, then Redis order. A second termination signal
  regains default process behavior after the first cancellation.
- Added independent bounded `/health/live` and `/health/ready` handlers with
  security headers, body limits, request cancellation, and sanitized dependency
  states.
- Added configurable SPA delivery from `WEB_DIST_DIR`, with API/health route
  precedence, route-only fallback, startup snapshots, symlink/traversal
  rejection, and support for assets larger than the API response buffer.
- Registered the local SQLite driver in production, added dependency `Ping`
  methods, and added `make test`, `make build`, and `make run`.
- Added development and operations guides covering local dependencies,
  bootstrap accounts, secrets, health, nodes, backups, rotation, failure
  behavior, retention gaps, audit requirements, and production release gates.
- Kept `minimatch@9.0.9` within both consumers' declared `^9` ranges and
  overrode only its `brace-expansion` dependency to patched version `2.0.2`,
  within minimatch's declared `^2.0.2` range.

## TDD Evidence

- Lifecycle RED: `TestControlPlaneLifecycle` could not compile because the
  production application assembly did not exist. GREEN: the real application
  graph completed the ordinary-user/admin activation lifecycle.
- Health RED/GREEN covered missing endpoints, dependency status redaction,
  timeouts, cancellation, body limits, and independent probes. The independence
  regression initially reported a healthy Redis probe unavailable after a slow
  database probe; concurrent child contexts fixed it.
- Static RED/GREEN covered missing SPA delivery, API precedence, large assets,
  traversal, and missing assets. The review regression initially served an
  out-of-root symlink; startup snapshotting through `os.OpenRoot` now rejects
  root and child symlinks.
- Shutdown RED: blocking force-close and database-close tests exceeded 250 ms,
  and the signal test failed to compile because `restoreSignalBehavior` was
  absent. GREEN: one overall deadline now bounds graceful shutdown,
  force-close, serve completion, and dependency teardown; focused normal and
  race tests pass.
- Configuration RED/GREEN covered `WEB_DIST_DIR` defaulting and override.

## Fresh Verification

- `make test`: PASS. All Go packages passed, including integration tests; Vue
  passed 8 files and 18 tests.
- `make build`: PASS. Vite built the production bundle and Go built
  `build/mailsendbox`.
- `GOCACHE=/tmp/mailsendbox-task9-final-vet-go-build go vet ./...`: PASS.
- `go test -race ./... -count=1`: PASS for every Go package and the integration
  suite.
- Focused shutdown/signal normal and race suites: PASS.
- `npm explain minimatch` / `npm explain brace-expansion`: PASS evidence shows
  two `minimatch@9.0.9` instances and two overridden
  `brace-expansion@2.0.2` instances, all inside their parents' ranges.
- `npm ls --all`: PASS; only expected unmet optional platform dependencies are
  reported.
- `npm test -- --run` and `npm run build` after the final override: PASS.
- `npm audit --audit-level=high`: no result. The npm bulk advisory endpoint
  returned 503 repeatedly; npm 9 then fell back to the retiring quick endpoint,
  which returned 400 or 504. This is an external verification concern, not a
  passing audit claim.
- `git diff --check`: PASS before the implementation commit.
- Built frontend artifact scan found no Turso, Redis, session, or bootstrap
  environment-secret names.

## Manual Acceptance

- A built-artifact smoke run used local Redis and file-backed libSQL:
  `/health/live` and `/health/ready` returned 200, `/dashboard` served the SPA,
  the 119,748-byte JavaScript asset was served completely, and
  `/api/v1/messages` returned JSON 404 rather than the SPA.
- The integration lifecycle verifies a user begins without a batch, receives
  two trial mailboxes on POST, retains the batch on refresh without receiving
  old passwords, redeems an administrator-generated one-time code for five
  formal mailboxes, and cannot reuse the code. The administrator receives no
  mailbox batch and message-content routes remain absent.
- Live authenticated Turso and Upstash checks were not run because repository
  verification has no deployment-managed provider credentials.

## Security Self-Check

- Health and lifecycle errors expose fixed categories rather than dependency
  URLs, credentials, or provider payloads.
- Static files are regular-file snapshots under the configured root; symlinks,
  traversal, missing assets, API paths, and health paths cannot fall through to
  arbitrary filesystem or SPA content.
- Health routes retain method handling, request body limits, request IDs,
  no-store behavior, and content-type protections.
- No real credentials were added to source, documentation, configuration
  examples, or frontend build artifacts. Test-only `.example` values exercise
  redaction deliberately.

## Concerns and Deferred Work

- Re-run `npm audit --audit-level=high` when the npm bulk advisory service is
  available; no final vulnerability count was produced for this lockfile.
- Production administrator TOTP, trusted-proxy client IP parsing, node heartbeat
  timestamps/stale expiry, bootstrap password rotation, cleanup workers,
  complete audit emission/alerts, SMTP, IMAP, MIME/attachment handling, quota
  enforcement, and protocol TLS are not implemented. The administrator UI must
  remain off the public Internet until its release gates are complete.
- Expired batches are denied active service access, but expired rows may remain
  persisted until a future cleanup worker exists.
- Live authenticated Turso and Upstash smoke checks remain deployment tasks.

## Formal Review Fix Round 1

Two Important findings were addressed; the three Minor findings remain in the
review ledger and were intentionally not changed in this round.

### Readiness outward deadline

- Root cause: each checker received a bounded context, but the handler then
  received directly from both result channels. A checker that ignored context
  cancellation could therefore block the HTTP request indefinitely.
- RED: `TestHealthReadyReturnsWhenCheckerIgnoresCancellation` used a checker
  that never returns. Both the configured probe-timeout and request-cancel
  subtests exceeded the test's 250 ms outward bound against the old handler.
- GREEN: probe contexts are now created before launch, results use a one-item
  buffered channel, and the handler selects each result against that probe's
  deadline/request context. Already-buffered results are preferred so a slow
  database does not incorrectly mark a completed healthy Redis probe down.
- Residual boundary: Go cannot terminate a third-party `Ping` implementation
  that ignores cancellation forever. Such a checker goroutine may remain, but
  it cannot hold the HTTP request open or block trying to send its eventual
  result after the handler returns.

### Static root identity

- Root cause: pathname `Lstat` and `os.OpenRoot` were separate operations, and
  construction did not verify that the acquired handle referenced the object
  that passed the pre-open validation.
- RED: `TestSPAHandlerRejectsOpenedRootIdentityMismatch` injects an opener that
  deterministically returns a different external directory. The wished-for
  construction seam was absent in the old implementation.
- GREEN: after opening, construction calls `rootHandle.Stat(".")` and compares
  it with the pre-open `Lstat` result using `os.SameFile`. A mismatch fails
  before walking or reading files, and the deferred close releases the opened
  root. The regression verifies both rejection and handle closure.

### Fix-round verification

- Focused regressions, normal and race: PASS.
- Full `internal/httpapi` package, normal and race: PASS.
- `make test`: PASS; every Go package passed and Vue passed 8 files / 18 tests.
- `make build`: PASS; Vite and the Go production binary built successfully.
- `go vet ./...`: PASS.
- `go test -race ./... -count=1`: PASS for every package and integration test.
- `git diff --check`: PASS.
- `npm audit` was not repeated because package files did not change in this
  fix round. The previously documented registry availability gap remains.
