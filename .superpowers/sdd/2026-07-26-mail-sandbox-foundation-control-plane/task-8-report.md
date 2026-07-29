# Task 8 Report: Vue Control Plane

## Scope and implementation

- Added the Vue 3 control plane under `web/` with login, role-aware routing,
  cookie-backed in-memory session state, CSRF cookie-to-header handling, and
  Chinese responsive user and administrator dashboards.
- The user dashboard creates an initial trial batch only after a `GET /batch`
  404, refreshes through GET only, exposes one-time credentials for initial
  creation, password reset, and formal activation, and clears them when the
  dialog closes.
- The administrator dashboard shows runtime metadata and quota limits only,
  manages node assignment availability, and generates, copies, disables, then
  clears one-time activation codes.
- Added read-only `GET /api/v1/admin/users`. Its response intentionally
  excludes mailbox addresses, credentials, secrets, activation-code values,
  and all message data.
- `web/.gitignore` now excludes generated Vite configuration outputs so they
  cannot be committed accidentally.

## TDD evidence

- Inherited frontend tests cover CSRF/credentials, 401 logout redirect, 403
  propagation, route roles, no storage-backed session token, first-batch 404
  creation, refresh without old passwords, one-time credential clearing,
  activation-code clearing, node toggle updates, and absent message-content
  UI. The completed RED-stage command history is not available in this
  worktree, so no RED result is asserted.
- Inherited Go tests cover administrator metadata authorization and response
  redaction, service mapping, and libSQL ordering/metadata behavior.

## Verification

- `cd web && npm test -- --run`: PASS, 6 files and 14 tests.
- `cd web && npm run build`: PASS (Vite production bundle built).
- Targeted Go test for `internal/service`, `internal/httpapi`, and
  `internal/store/libsql`: PASS before final verification.
- `go vet ./...`: PASS.
- `git diff --check`: PASS.
- `npm audit --audit-level=high`: unavailable because the npm audit endpoint
  could not resolve `registry.npmjs.org` (`EAI_AGAIN`), so no vulnerability
  result was produced.
- `go test ./... -count=1` and `go test -race ./... -count=1`: blocked during
  compilation by `/tmp` exhaustion (`no space left on device`; 223 MB free on
  a 7.8 GB tmpfs). These commands did not report a test assertion failure.
- Built assets were searched for Turso, Upstash, bootstrap/initial-account,
  and secret/token markers; no application secret or preconfigured account
  value was found. Frontend source/tests contain only negative assertions for
  prohibited message fields.

## Visual verification

- System Chrome is available at `/usr/bin/google-chrome`.
- Vite startup on `127.0.0.1:4173` was blocked by sandbox socket policy
  (`listen EPERM`). The requested elevated retry was interrupted before a
  server/session could be established. Therefore no browser screenshot,
  desktop/mobile overlap result, or interactive visual claim is made.
- Static responsive review confirms bounded workspace widths, `overflow-wrap`
  for identifiers, mobile table reflow, modal viewport constraints, and
  one-column layouts at narrow breakpoints. This is not a substitute for the
  required browser visual test.

## Viewport regression fix

- Playwright visual verification reported a 375 px viewport retaining a 1280
  px document width. The entry HTML used `initial-scale=1.0` rather than the
  required canonical mobile viewport declaration.
- RED: `web/src/index-html.spec.ts` failed against the old entry document
  because it did not contain `width=device-width, initial-scale=1`.
- GREEN: normalized the entry declaration to
  `<meta name="viewport" content="width=device-width, initial-scale=1">`.
  The focused regression test and the full frontend suite now pass (7 files,
  15 tests); production build and `git diff --check` also pass.

## Review fix round 1

- RED: `npm test -- --run src/views/UserDashboard.spec.ts src/App.logout.spec.ts`
  reproduced trial-creation POST 403/503 leaving the initial loading state
  active with unhandled rejections, and logout DELETE 503 retaining the user
  dashboard and one-time credential DOM.
- GREEN: isolated trial creation in its own `try/catch`, cleared initial
  loading in the mounted hook's `finally`, and made App logout navigate to
  `/login` in `finally` after the session store clears local authorization.
- Added component/route tests for both trial POST failure statuses and for
  failed logout unmounting a displayed one-time credential. Full frontend
  verification now passes: `npm test -- --run` reports 8 files and 18 tests;
  `npm run build` and `git diff --check` pass.

## Concerns

- Re-run the full and race Go suites once `/tmp` has sufficient space.
- Re-run npm audit when DNS/network access to the npm registry is available.
- Start Vite/preview outside the restricted listener sandbox and capture
  desktop and mobile screenshots before release.
