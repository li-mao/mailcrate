# Final Fix Report

Date: 2026-07-29

Base commit: `320de95`

## Scope

This fix wave addresses only the two Important final-review findings:

1. Logout clears the browser session cookie even when server-side session
   deletion cannot be confirmed, and the login page reports that uncertainty.
2. A user may redeem a new formal activation code after an earlier formal
   batch expires and `EnsureTrial` legally creates the next trial lifecycle.

No extension, SMTP, IMAP, deployment-gate, or unrelated feature work was
included.

## Logout RED and GREEN

- Root cause: `authHandler.logout` returned a 503 before calling
  `http.SetCookie`, while the Vue store cleared in-memory authorization and
  `App.vue` swallowed the error before routing to login.
- RED: `TestLogoutClearsCookieWhenSessionDeletionFails` received a 503 with no
  session cookie. The real Vue logout flow reached login and removed the
  dashboard/one-time credentials, but no warning was rendered. The store also
  retained a prior warning after successful login.
- GREEN: the handler now emits the expired `MaxAge=-1`, past-expiry, HttpOnly
  cookie before attempting server-side deletion. A deletion failure still
  returns the generic 503 response. The in-memory session store records a
  generic warning, clears local authorization in `finally`, and `LoginView`
  renders it. A successful login clears the warning.
- Disclosure check: the Vue flow asserts that neither the backend message nor
  Redis/internal terminology appears in the warning.

## Formal Lifecycle RED and GREEN

- Root cause: the lifetime restriction existed in two independent database
  mechanisms: the 004 partial unique index and both the SELECT and UPDATE
  historical-user `NOT EXISTS` clauses in `ConsumeActivationCode`.
- RED: the updated lifecycle test was rejected on the second formal activation;
  the store rejected the second distinct code for the same user; fresh and 004
  upgrade migration tests retained the lifetime index; the migration ledger
  still contained four versions.
- GREEN: migration `005_allow_repeat_formal_activation` drops only
  `activation_codes_one_formal_per_user`. Both historical-user filters were
  removed from code consumption. The formal, enabled, unused, and unexpired
  predicates remain in the read and atomic update paths.
- Current formal protection remains at the service boundary: activation locks
  the user and requires `GetActiveBatch` to return a live trial before code
  consumption. The active-batch database index continues to enforce one
  uncleaned batch per user.
- One-time semantics remain covered: concurrent redemption of one code produces
  one success; concurrent distinct codes for one user create one formal batch,
  and the code rejected on eligibility remains redeemable by another eligible
  user; direct reuse of a redeemed code returns not found.

## Migration Strategy

- Published migration 004 was not modified.
- Fresh databases apply 004 and then 005, leaving the activation table present
  without the lifetime unique index.
- A fixture representing a database with versions 001 through 004 applied
  verifies that 005 removes the existing index and records exactly one 005
  ledger entry.
- `DROP INDEX IF EXISTS` makes the schema correction safe for repaired legacy
  databases where the index may already be absent.

## Verification

- Focused normal Go and Vue regressions: PASS.
- Focused Go race across `internal/httpapi`, `internal/service`, and
  `internal/store/libsql`: PASS.
- `make test`: PASS; all Go packages and integration tests passed, and Vitest
  passed 8 files / 19 tests.
- `make build`: PASS; Vue type-check/Vite build and Go server build passed.
- `go vet ./...`: PASS.
- `go test -race ./... -count=1`: PASS for all packages and integration tests
  when run with loopback-listener permission. The initial sandboxed attempt
  failed only because Redis fixtures could not bind `127.0.0.1:0`.
- `git diff --check`: PASS.

## Concerns

- When server-side deletion fails, that Redis session may remain until its TTL
  expires or a later server-side action removes it. The browser bearer cookie is
  nevertheless expired immediately, and the UI no longer presents the outcome
  as confirmed logout.
- Package manifests and lockfiles did not change, so npm audit was not repeated.
  The previously documented npm registry availability gap remains.
