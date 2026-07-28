# Task 7 Report - Formal activation codes and atomic trial replacement

## Status

DONE_WITH_CONCERNS. Administrator code generation, one-time formal activation,
atomic trial replacement, configuration, migration compatibility, and HTTP
routes are implemented and verified. Extension-code behavior remains outside
the first release as required.

## Change summary

- Added `CodeService.GenerateActivationCodes`. It accepts administrators only,
  enforces a batch size of 1-100, and generates each readable grouped Base32
  code from 16 bytes (128 bits) read directly from `crypto/rand`.
- Added mandatory `ACTIVATION_CODE_PEPPER` server configuration. Production
  loading and server validation fail closed when it is blank. The value is
  passed only to `CodeService`; no log or response includes it.
- Activation-code persistence contains only
  `SHA-256(pepper || 0x00 || canonical-code)` and metadata. Plaintext exists in
  the generation result only and cannot be listed or recovered later.
- Added transactional activation-code insertion and conditional formal-code
  consumption. Disabled, expired, used, extension-kind, and unknown codes all
  fail the same service contract. A consumed formal code is unique per user;
  a second code rejected for that user remains available to another user.
- Added migration 004. It idempotently repairs a partial legacy schema missing
  `activation_codes` and creates a partial unique index allowing at most one
  redeemed formal code per user.
- Added `CodeService.ActivateFormal`. One transaction locks the user, requires
  an ordinary user with a live trial, verifies fixed node ownership,
  conditionally consumes the code, permanently deletes the trial batch and its
  cascaded mailboxes, and creates exactly five formal mailboxes for 7*24 hours.
- Formal mailbox passwords are independently generated and stored only as
  Argon2id hashes. The five plaintext credentials are published only after the
  complete database transaction commits; every error returns no partial view
  or credentials.
- Added `POST /api/v1/admin/activation-codes` and
  `POST /api/v1/formal-activation`. They retain the existing session, exact
  Origin, signed double-submit CSRF, body limit, no-store, recovery, and
  security-header middleware. JSON is strict and empty bodies are rejected.
- Used-code and invalid-code HTTP requests share status 409,
  `activation_rejected`, and the same message. Administrator and ordinary-user
  role violations remain explicit 403 responses.
- Kept node capacity user-based. Formal replacement reuses the user's existing
  home node and does not consume another node assignment.

## TDD record

| Command | Result |
| --- | --- |
| `go test ./internal/service -run 'TestGenerateActivationCodes\|TestActivation\|TestConcurrentCodes\|TestRejectedActivation\|TestUserCannot' -count=1` before service implementation | Expected RED/build failure: `CodeService`, its errors, and activation insertion did not exist. |
| `go test ./internal/store/libsql -run 'TestInsertActivationCode\|TestConsumeActivationCodeRejectsSecond' -count=1` before persistence implementation | Expected RED/build failure: `Tx.InsertActivationCode` did not exist. |
| Focused libSQL tests after transactional insertion and conditional consumption | PASS. |
| Focused service tests after the minimal `CodeService` implementation | PASS, including one code across six users, two codes for one user, lifetime one-formal enforcement, invalid-state trial preservation, Argon2id persistence, and injected rollback. |
| `go test ./internal/config -run 'TestLoadRejectsMissingActivationCodePepper\|TestLoadReadsProductionConfiguration\|TestValidateServerAllowsDevelopment' -count=1` before configuration implementation | Expected RED/build failure: `Config.ActivationCodePepper` did not exist. |
| The same focused configuration tests after implementation | PASS. |
| `go test ./internal/httpapi -run 'TestAdminActivation\|TestFormalActivation\|TestActivationCodeRoutes' -count=1` before HTTP routing | Expected RED/build failure: `NewRouter` had no code-service dependency or routes. |
| The same focused HTTP tests after handler and routing implementation | PASS. |
| `go test ./internal/store/libsql -run TestFormalActivationMigrationRepairsLegacyDatabaseMissingActivationCodes -count=1 -v` before the migration compatibility fix | Expected RED: `apply 004_formal_activation: no such table: main.activation_codes`. |
| `go test ./internal/store/libsql -run 'TestFormalActivationMigrationRepairsLegacyDatabaseMissingActivationCodes\|TestMigrateUpgradesInitialNodeForUserCapacityAndSecretReset' -count=1 -v` after the single migration fix | PASS. |

## Verification

| Command | Result |
| --- | --- |
| `GOCACHE=/tmp/mailsendbox-task7-go-build go test ./... -count=1` | PASS for every package in an approved unsandboxed run required by existing miniredis listeners. |
| `GOCACHE=/tmp/mailsendbox-task7-race-go-build go test -race ./... -count=1` | PASS for every package in an approved unsandboxed run. |
| `GOCACHE=/tmp/mailsendbox-task7-go-build go vet ./...` | PASS; no diagnostics. |
| `git diff --check` | PASS. |

The initial sandboxed full run failed only because existing miniredis tests
could not listen on `127.0.0.1:0`; the approved unsandboxed full and race runs
both passed with exit code 0.

## Self-review

- Confirmed the code digest is deterministic only for the same Pepper and
  canonical code while plaintext is absent from the persistent entity and
  schema. Generation failures and transaction commit failures return no codes.
- Confirmed the user no-op update obtains the transaction write lock before
  eligibility and code state are checked. Both one-code/many-user and
  one-user/many-code races produce exactly one successful formal activation.
- Confirmed code consumption occurs before trial deletion but within the same
  transaction. Invalid state rolls back the user lock only; downstream mailbox
  failure rolls back consumption, deletion, formal insertion, and all earlier
  mailbox insertions.
- Confirmed `expires_at == now` is not live for either trial eligibility or code
  validity. Disabled, expired, used, extension, and unknown codes preserve the
  current trial and return no passwords.
- Confirmed a user with any previous formal redemption cannot redeem another
  after expiry and cleanup. The rejected second code is not consumed.
- Confirmed formal creation reuses `home_node_id`, creates exactly five unique
  UUID mailboxes, sets exactly seven days of lifetime, and leaves node assigned
  user counts unchanged.
- Confirmed all new state-changing routes are behind exact-Origin and CSRF
  checks. Failed security checks occur before service invocation and do not
  consume the supplied code.
- Confirmed responses carrying codes or mailbox passwords inherit global
  `Cache-Control: no-store`; neither Pepper nor password hashes enter HTTP
  DTOs, errors, or logs.

## Concerns

- No live authenticated Turso endpoint is available. Atomicity, locking,
  cascade, uniqueness, rollback, and race behavior are verified through the
  official local libSQL connector and the process race detector.
- Migration 004 intentionally fails if pre-feature data already contains more
  than one redeemed formal code for a user. The application had no formal
  redemption path before this task, so such rows would indicate manual or
  out-of-band data that must be reconciled before deployment.
- The first release exposes irreversible code disabling by stable ID but no
  extension-code UI/logic. Persisted extension-kind rows remain safely
  rejected; their management flow remains later scope.

## Commit

Pending at report creation; the final commit is reported to the coordinator.

---

## Review fix round 1 - Administrator code disabling

### Status

DONE_WITH_CONCERNS. The Important review finding is fixed. Administrators can
now irreversibly disable an unused activation code through its stable generated
ID. Plaintext codes and the server Pepper are not identifiers in this flow.

### Root cause

The initial Task 7 implementation persisted and checked the `disabled` column
but exposed no write operation at the transaction, service, or HTTP layers.
Consequently an issued code could not transition from active to disabled.

### Changes

- Added `Tx.DisableActivationCode(ctx, codeID)`. Its parameter-bound conditional
  update changes only an unused enabled row. A parameter-bound state read maps
  missing IDs to `store.ErrNotFound` and already-disabled or redeemed IDs to
  `store.ErrConflict`; failed operations do not alter any code row.
- Added `CodeService.DisableActivationCode(ctx, adminID, codeID)`. It locks and
  verifies the administrator in the same transaction as the code update.
  Missing, disabled, and redeemed IDs share
  `ErrActivationCodeNotDisableable` outside the persistence boundary.
- Added `DELETE /api/v1/admin/activation-codes/{id}`. It requires an
  administrator Session, exact Origin, signed CSRF token, and a strictly empty
  body. Success returns 204. All non-disableable states return the same 409
  `activation_code_not_disableable` envelope.
- Kept disabling irreversible and ID-based. No endpoint accepts a plaintext
  code or exposes/logs the code digest or Pepper.

### TDD record

| Command | Result |
| --- | --- |
| `GOCACHE=/tmp/mailsendbox-task7-fix1-go-build go test ./internal/store/libsql -run TestDisableActivationCode -count=1` before implementation | Expected RED/build failure: `store.Tx.DisableActivationCode` did not exist. |
| `GOCACHE=/tmp/mailsendbox-task7-fix1-go-build go test ./internal/service -run TestDisableActivationCode -count=1` before implementation | Expected RED/build failure: `CodeService.DisableActivationCode` and `ErrActivationCodeNotDisableable` did not exist. |
| `GOCACHE=/tmp/mailsendbox-task7-fix1-go-build go test ./internal/httpapi -run 'TestAdminCanDisableActivationCode\|TestActivationCodeDisable' -count=1 -v` before implementation | Expected RED: all item DELETE requests returned the existing 404 `not_found`. |
| The same three focused commands after the minimal implementation | PASS. |
| `GOCACHE=/tmp/mailsendbox-task7-fix1-go-build go test ./internal/store/libsql ./internal/service ./internal/httpapi -count=1` | PASS. |

Coverage includes administrator success, ordinary-user rejection followed by
successful redemption, disabled-code redemption rejection with an unchanged
trial, missing/disabled/redeemed state handling, unrelated-code preservation,
uniform HTTP failures, wrong method, nonempty body, missing Origin, and missing
CSRF.

### Complete verification

| Command | Result |
| --- | --- |
| `GOCACHE=/tmp/mailsendbox-task7-go-build go test ./... -count=1` | PASS for every package in an approved unsandboxed run required by existing miniredis listeners. |
| `GOCACHE=/tmp/mailsendbox-task7-race-go-build go test -race ./... -count=1` | PASS for every package in an approved unsandboxed run. |
| `GOCACHE=/tmp/mailsendbox-task7-go-build go vet ./...` | PASS; no diagnostics. |
| `git diff --check` | PASS. |

### Self-review

- Confirmed the conditional update cannot disable a redeemed code and never
  transitions a disabled code back to enabled.
- Confirmed missing, already-disabled, and redeemed IDs are distinguished only
  inside persistence and collapse to one service/HTTP error, limiting state
  enumeration.
- Confirmed ordinary users are rejected before any code update. The test then
  redeems the same code, proving the failed authorization left it active.
- Confirmed missing-ID failure leaves another generated code active, and HTTP
  security/malformed-body failures occur before service invocation.
- Confirmed disable-versus-redeem races serialize on the existing database
  write transaction: whichever state transition commits first makes the other
  conditional transition fail without partial state.

### Concerns

- No live authenticated Turso endpoint is available; the new transaction and
  race behavior are verified with the official local libSQL connector and the
  full Go race run.
- Disabled-code listing or re-enabling is intentionally absent. Disabling is an
  irreversible administrative safety action, and extension-code management
  remains outside Task 7.

### Commit

Pending at report update; the final fix commit is reported to the coordinator.
