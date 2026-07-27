# Task 4 Report - Secure bootstrap and web authentication

## Status

DONE_WITH_CONCERNS. Task 4 is implemented and verified.

## Change summary

- Added idempotent bootstrap validation for exactly one administrator and three
  ordinary accounts. Usernames are normalized; existing users are never
  updated, so configuration drift cannot change their role or password.
- Added libSQL account lookup and atomic create-if-absent operations using the
  case-insensitive username constraint.
- Added password login, authentication, logout, expiring sessions, and a
  same-cost dummy Argon2 verification path for unknown usernames.
- Session tokens contain 256 bits of randomness. Only their SHA-256 hex digest
  reaches Redis; the raw token is returned only in the session Cookie.
- Added exact JSON routes for `POST /api/v1/session`,
  `DELETE /api/v1/session`, and `GET /api/v1/me`.
- Added strict Origin/CORS checks, signed double-submit CSRF, CSP, nosniff,
  no-referrer, frame denial, no-store, production-only HSTS, request IDs,
  request body limits, panic recovery, and unified JSON errors.
- Production cookies are `Secure`, session cookies are `HttpOnly`, and both use
  `SameSite=Lax`. Development may explicitly use non-Secure cookies with an
  HTTP origin.
- Added fail-closed Redis login limits before Argon2 work: 10 attempts per
  normalized-username SHA-256 digest and 30 per `RemoteAddr` IP digest in a
  fixed 15-minute window. The API returns `429` and `Retry-After: 900` when
  exceeded. `X-Forwarded-For` is not trusted.
- Production requires `rediss://`. Server startup separately validates all
  development dependencies and accepts local `file:` libSQL, `redis://`, and
  canonical HTTP origins without creating insecure empty defaults.
- Canonical origins reject paths, trailing slashes, explicit default ports,
  host/scheme casing differences, credentials, queries, and fragments before
  exact middleware comparison.
- Wired configuration, libSQL, Redis, bootstrap, authentication, rate limiting,
  and a bounded `http.Server` in `cmd/server`.

## TDD record

| Command | Result |
| --- | --- |
| `go test ./internal/service ./internal/httpapi -run 'TestLogin\|TestInvalidLogin' -v` before implementation | Expected RED: authentication, bootstrap, and router symbols did not exist. |
| `go test ./internal/config -run TestLoadRejectsPlaintextRedisInProduction -v` before the TLS fix | Expected RED: production accepted `redis://`. |
| `go test ./internal/config ./internal/httpapi -run 'TestLoadRejectsNonCanonical\|TestDevelopmentLogin\|TestLoginRateLimit\|TestExpiredSession\|TestMePreserves\|TestRecoveryAndNonCanonical' -count=1 -v` before review fixes | Expected RED: default-port and mixed-case origins were accepted; rate-limit, recovery, and explicit Cookie security contracts were absent. |
| The same focused config/HTTP command after implementation | PASS. |
| `go test ./internal/service ./internal/httpapi ./internal/config ./internal/store/libsql -count=1 -v` | PASS; bootstrap, login/logout, role, expiry, CSRF, CORS, headers, body cap, limiter, recovery, configuration, and persistence tests passed. |
| `go vet ./...` | PASS; no diagnostics. |
| `go test -race ./internal/service ./internal/httpapi ./internal/config ./internal/store/libsql -count=1` | PASS. |
| `go test ./... -count=1` | PASS for every package. Existing miniredis tests required the approved unsandboxed run because they bind `127.0.0.1:0`. |
| `git diff --check` | PASS. |

## Self-review

- Confirmed raw passwords are used only for Argon2 verification/hashing and are
  not included in errors or logs.
- Confirmed raw Session Tokens are written only to the Cookie; Redis receives
  the SHA-256 digest and user ID.
- Confirmed known and unknown usernames produce the same API error and both pay
  one Argon2 verification cost when the limiter permits the request.
- Confirmed existing bootstrap roles and password hashes remain unchanged on
  repeated initialization, including case-insensitive username matches.
- Confirmed production forces TLS Redis, HTTPS canonical origins, Secure
  cookies, and HSTS; development startup requires explicit usable dependencies.
- Confirmed all early HTTP errors receive security headers, a request ID, and a
  JSON envelope; exact routing avoids ServeMux HTML path redirects.
- Confirmed login keys contain only SHA-256 digests and the implementation never
  reads `X-Forwarded-For`.

## Concerns

- No live authenticated Turso or Upstash credentials are available, so remote
  dependency integration is covered through local libSQL/miniredis tests.
- When deployed behind a reverse proxy, `RemoteAddr` identifies that proxy.
  Because forwarded headers are deliberately untrusted, all clients then share
  the 30-attempt IP bucket until a separately authenticated proxy-address
  mechanism is designed.

## Commit

Pending at report creation; the final commit is reported to the coordinator.

---

## Review fix round 1 - bounded recovery and address validation

### Status

DONE_WITH_CONCERNS. All five review findings were reproduced or characterized,
fixed where required, and verified.

### Changes

- Canonical `PUBLIC_ORIGIN` ports are parsed as unsigned 16-bit integers and
  must be in the inclusive range 1..65535. Leading-zero forms, default ports,
  zero, and values above 65535 are rejected. Boundary tests retain ports 1 and
  65535 as valid.
- Panic recovery now runs handlers through a transactional response writer.
  It buffers downstream headers and status plus at most 64 KiB of body,
  committing them only after a normal handler return. A panic discards partial
  output and returns only the unified 500 JSON error.
- A response body exceeding 64 KiB marks the transaction failed, releases its
  body buffer, and returns the same small unified 500 JSON error. The API does
  not expose streaming or large-response endpoints in this task.
- Logout tests now verify the deletion Cookie retains the creation Cookie's
  Path, Secure, HttpOnly, and SameSite attributes.
- Added a regression test proving a forged CSRF Cookie remains invalid even
  when its forged value is reflected exactly in the CSRF header.
- Replaced `net.SplitHostPort` plus `net.ParseIP` with `netip.ParseAddrPort`.
  Rate limiting now accepts and preserves legitimate IPv6 zones, canonicalizes
  IPv4-mapped addresses with `Unmap`, rejects port zero/non-numeric ports and
  malformed zones, and continues to ignore forwarded-address headers.

### TDD and verification record

| Command | Result |
| --- | --- |
| `go test ./internal/config -run TestLoadValidatesPublicOriginPortRange -count=1 -v` before the port fix | Expected RED: ports 0 and 65536 were accepted; ports 1 and 65535 passed. |
| `go test ./internal/httpapi -run 'TestRecoveryDiscards\|TestRecoveryFails\|TestRemoteIP\|TestForgedCSRF\|TestLogout' -count=1 -v` before fixes | Expected RED/build failure: response buffer contract was absent; after adding its test constant, zoned IPv6 and malformed non-numeric ports failed. Existing logout and forged-CSRF behavior passed and is now locked by regression coverage. |
| Focused config origin tests after the port fix | PASS. |
| Focused recovery, overflow, Cookie, CSRF, and remote-address tests after fixes | PASS. |
| `go test ./internal/config ./internal/service ./internal/httpapi -count=1 -v` | PASS. |
| `go test -race ./internal/config ./internal/service ./internal/httpapi -count=1` | PASS. |
| `go vet ./...` | PASS; no diagnostics. |
| `go test ./... -count=1` | PASS for every package; the approved unsandboxed run allowed existing miniredis tests to bind localhost. |
| `git diff --check` | PASS. |

### Concerns

- Transactional response recovery deliberately caps all Task 4 API response
  bodies at 64 KiB. A future download or streaming API must be placed outside
  this middleware or use a separately designed bounded streaming error contract.
- Live authenticated Turso and Upstash integration remains unavailable in this
  workspace.

---

## Review fix round 2 - bounded and transactional response metadata

### Status

DONE_WITH_CONCERNS. All open re-review findings are fixed and verified.

### Changes

- Added a separate 16 KiB response-header limit. The check covers the final
  merged application headers and outer request-ID/security headers using HTTP/1
  key/value line serialization size plus the terminating CRLF.
- Header accounting subtracts each component from a bounded remaining budget;
  it never adds attacker-influenced lengths and therefore cannot overflow.
- Headers are checked before their snapshot is cloned. Oversized buffered
  headers are marked failed immediately, discarded, and replaced with the
  unified 500 JSON response. The merged headers are checked again before any
  status, header, or body reaches the live writer.
- `WriteHeader` and the first body `Write` now freeze a cloned header snapshot.
  Subsequent mutations through `Header()` cannot change the successful response.
- `WriteHeader` validates the standard 100..999 range immediately. Invalid
  codes panic inside the protected handler call and become the unified 500 JSON
  response instead of panicking during deferred live commit.
- Body overflow remains atomic: a previously buffered prefix is discarded when
  a later write exceeds the 64 KiB body budget.
- The transactional writer intentionally does not implement `http.Flusher`,
  `http.Hijacker`, or streaming behavior.

### TDD and verification record

| Command | Result |
| --- | --- |
| `go test ./internal/httpapi -run 'TestRecoveryFailsSafelyWhenResponseHeadersExceedLimit\|TestBufferedResponseFreezesHeadersWhenStatusIsWritten\|TestRecoveryConvertsInvalidStatusCodeToJSONError\|TestRecoveryFailsSafelyWhenResponseExceedsBufferLimit' -count=1 -v` before fixes | Expected RED: a 16 KiB header returned 204; post-WriteHeader mutations escaped; invalid status 99 panicked from deferred live commit. Existing partial-body overflow remained safe. |
| Focused header-limit, header-freeze, invalid-status, panic, and body-overflow tests after fixes | PASS. |
| `go test ./internal/config ./internal/service ./internal/httpapi -count=1 -v` | PASS. |
| `go test -race ./internal/config ./internal/service ./internal/httpapi -count=1` | PASS. |
| `go vet ./...` | PASS; no diagnostics. |
| `go test ./... -count=1` | PASS for every package; the approved unsandboxed run allowed existing miniredis tests to bind localhost. |
| `git diff --check` | PASS. |

### Concerns

- Task 4 API responses are deliberately limited to 16 KiB of serialized
  application headers and 64 KiB of body. Future streaming/download endpoints
  require a different middleware contract.
- Live authenticated Turso and Upstash integration remains unavailable.

---

## Review fix round 3 - implicit status and repeated WriteHeader

### Status

DONE_WITH_CONCERNS. Both open response-writer state-machine findings are fixed
and verified.

### Changes

- `commit` now checks the overflow flag immediately after selecting an implicit
  200 status. A handler that only sets oversized headers and returns cannot
  commit status or buffered headers; recovery emits the unified 500 JSON error.
- `WriteHeader` now ignores every call after the first selected status before
  validating its argument. `WriteHeader(201)` followed by `WriteHeader(99)`
  therefore preserves 201 without panic, while a first call with 99 or 1000 is
  still caught and converted to the unified 500 JSON error.

### TDD and verification record

| Command | Result |
| --- | --- |
| `go test ./internal/httpapi -run 'TestRecoveryRejectsOversizedHeadersOnImplicitOK\|TestBufferedResponseIgnoresInvalidStatusAfterFirstWriteHeader\|TestRecoveryConvertsInvalidStatusCodeToJSONError' -count=1 -v` before fixes | Expected RED: header-only implicit response returned 200; the second invalid status changed the response to recovery 500. First invalid status remained 500. |
| The same focused command after fixes | PASS. |
| `go test ./internal/config ./internal/service ./internal/httpapi -count=1` | PASS. |
| `go test -race ./internal/config ./internal/service ./internal/httpapi -count=1` | PASS. |
| `go vet ./...` | PASS; no diagnostics. |
| `go test ./... -count=1` | PASS for every package; the approved unsandboxed run allowed existing miniredis tests to bind localhost. |
| `git diff --check` | PASS. |

### Concerns

- Task 4 API responses remain intentionally bounded to 16 KiB of serialized
  headers and 64 KiB of body; streaming requires a different contract.
- Live authenticated Turso and Upstash integration remains unavailable.
