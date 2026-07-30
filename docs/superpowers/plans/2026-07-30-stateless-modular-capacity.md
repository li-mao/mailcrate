# Stateless Modular Capacity Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Remove node affinity, persist owner-visible mailbox passwords, and let formal users spend generic unit codes on mailbox capacity or bounded continuous-day sending capacity, including JSON account export.

**Architecture:** Turso is the durable source of users, batches, mailboxes, code redemption, mailbox units, and Shanghai-date sending layers; Upstash remains the shared session/rate-limit cache, so every Go instance is interchangeable. A schema-rebuild migration removes node foreign keys while preserving live data, then focused services expose current credentials and atomic modular upgrades. Vue renders the server-computed state and produces the versioned JSON export entirely in the browser.

**Tech Stack:** Go 1.24, `database/sql` with libSQL/Turso, Redis/Upstash, Vue 3, TypeScript, Pinia, Vitest, Testing Library, Vite.

## Global Constraints

- Delete the node concept completely: no `nodes`, `home_node_id`, `node_id`, assignment, capacity, secret, heartbeat, node API, or node UI remains.
- All service instances share Turso and Upstash and may serve every user; SMTP/IMAP hostnames come only from global configuration.
- Trial remains 2 mailboxes for 24 hours, mailbox hourly limit 5, batch lifetime limit 20, and cannot redeem unit codes.
- Formal starts with 5 mailboxes and covers the opening Shanghai date plus the next 6 dates, expiring at `00:00:00` on date 8 in `Asia/Shanghai`.
- No user extension, extension count, extension route, or extension code remains.
- A formal activation code and a generic unit code are distinct code kinds; one generic unit costs USD 0.50.
- “加邮箱量” spends one unit to add 5 mailboxes until the current batch expires, with at most 99 mailbox units and 500 total mailboxes.
- “加邮件量” spends one unit per date per layer over a user-selected continuous Shanghai-date interval; a date has at most 3 added layers and 4 total multiples.
- Formal quota is `mailbox_hourly_limit = 15 * mail_multiplier` and `batch_daily_limit = 100 * (mailbox_count / 5) * mail_multiplier`.
- Generic-code redemption is all-or-nothing: exact code count, ownership, dates, limits, code consumption, records, and mailbox creation commit in one transaction.
- Mailbox passwords remain Argon2id-verifiable and are also persisted for repeated display only to the owning user; administrators never receive them.
- Passwords are masked by default, never written to browser storage, and JSON export is generated in-browser only after every mailbox has a readable password.
- JSON export is version 1, address-sorted, named `mailsendbox-<batch-id>.json`, and no CSV or server-side export file is added.
- SMTP, IMAP, message storage, delivery, and quota enforcement are not implemented by this plan.

---

### Task 1: Add Capacity and Password Storage Foundation

**Files:**
- Create: `internal/store/libsql/migrations/006_capacity_foundation.sql`
- Modify: `internal/store/libsql/migrate.go`
- Modify: `internal/domain/model.go`
- Modify: `internal/store/store.go`
- Modify: `internal/store/libsql/store.go`
- Test: `internal/store/libsql/store_test.go`

**Interfaces:**
- Keeps node fields and methods temporarily so the repository remains compilable until Task 2 removes schema and consumers together.
- Produces `domain.Mailbox.PasswordPlaintext *string` alongside the existing Task-2-to-be-removed `NodeID`.
- Produces `domain.ActivationCodeUnit = "unit"`, `domain.UnitPurposeMailbox = "mailbox"`, and `domain.UnitPurposeSending = "sending"`.
- Produces transaction methods used later: `ConsumeUnitCodes`, `CountMailboxUnits`, `InsertMailboxUnitRedemption`, `SendingLayers`, and `InsertSendingRedemption`.

- [ ] **Step 1: Write additive migration and store RED tests**

Add tests that migrate a version-005 database containing a node, assigned user, live batch, mailbox, and formal code, then assert all existing data remains readable, node compatibility remains intact for one task, and the new password/code/redemption schema exists. Add a fresh-schema test for nullable plaintext and unit-redemption constraints:

```go
func TestMigration006AddsCapacityWithoutLosingLifecycle(t *testing.T) {
    db := openDatabaseAtVersion005(t)
    seedVersion005Lifecycle(t, db)
    require.NoError(t, Migrate(context.Background(), db))
    assertTableExists(t, db, "nodes")
    assertColumnExists(t, db, "mailboxes", "password_plaintext")
    assertActivationKinds(t, db, "formal", "unit")
    assertTableExists(t, db, "unit_redemptions")
    assertPreservedLifecycle(t, db, "user-1", "batch-1", "mailbox-1")
}
```

Test `InsertMailbox`/`ListMailboxes` round-trip a non-nil plaintext password and a migrated nil password. Test unique `(batch_id, unit_code_id)` redemption, max-purpose values, and `(batch_id, local_date)` sending-layer aggregation.

- [ ] **Step 2: Run the focused tests and verify RED**

Run:

```bash
GOCACHE=.cache/go-build go test ./internal/store/libsql -run 'TestMigration006|TestMailboxPlaintext|TestUnitRedemption' -count=1 -v
```

Expected: FAIL because migration 006, stateless models, and unit persistence do not exist.

- [ ] **Step 3: Add the compatible schema upgrade and exact domain/store contracts**

Migration 006 must not disable connection-level safety. Add nullable `mailboxes.password_plaintext`, rebuild only `activation_codes` so its kind check permits `formal` and `unit` and rejects `extension`, preserving existing formal rows. Existing unused extension rows may be copied as disabled audit rows only after converting their kind to `unit` is forbidden; migration must fail with a sanitized error if such rows exist, because silently changing monetary meaning is unsafe. Create:

```sql
CREATE TABLE unit_redemptions (
    code_id TEXT PRIMARY KEY REFERENCES activation_codes(id),
    user_id TEXT NOT NULL REFERENCES users(id),
    batch_id TEXT NOT NULL REFERENCES batches(id) ON DELETE CASCADE,
    purpose TEXT NOT NULL CHECK (purpose IN ('mailbox', 'sending')),
    target_date TEXT,
    redeemed_at INTEGER NOT NULL,
    CHECK (
      (purpose = 'mailbox' AND target_date IS NULL) OR
      (purpose = 'sending' AND target_date IS NOT NULL)
    )
);
```

Use one row per consumed code. Each sending code is deterministically assigned to one selected date and one layer; sending layers are queried as `COUNT(*) GROUP BY target_date`. The request-level interval is represented by the complete set of atomic code/date rows, so concurrent limit checks and rollback remain simple. Define exact store inputs:

```go
type UnitPurpose string
const (
    UnitPurposeMailbox UnitPurpose = "mailbox"
    UnitPurposeSending UnitPurpose = "sending"
)

type UnitRedemption struct {
    CodeID, UserID, BatchID string
    Purpose UnitPurpose
    TargetDate *string
    RedeemedAt time.Time
}
```

Change password update to `UpdateMailboxPassword(ctx, mailboxID, passwordHash, passwordPlaintext string) error`. Leave node store methods untouched in this task.

- [ ] **Step 4: Register migration 006 and implement libSQL methods**

Embed `006_capacity_foundation.sql`, append it after migration 005, update mailbox scans/inserts, and implement atomic code selection by kind:

```go
ConsumeCodes(ctx context.Context, hashes [][]byte, kind domain.ActivationCodeKind, userID string, now time.Time) ([]domain.ActivationCode, error)
```

Reject the entire operation with `store.ErrNotFound` unless every distinct hash selects one enabled, unused, unexpired code of the requested kind; update all selected rows and require `RowsAffected == len(hashes)`.

- [ ] **Step 5: Run store and migration tests**

```bash
GOCACHE=.cache/go-build go test ./internal/store/libsql ./internal/domain -count=1
```

Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/domain internal/store
git commit -m "feat: add modular capacity storage"
```

---

### Task 2: Remove Node Services and Make Application Assembly Stateless

**Files:**
- Create: `internal/store/libsql/migrations/007_remove_nodes.sql`
- Modify: `internal/store/libsql/migrate.go`
- Modify: `internal/store/libsql/store.go`
- Modify: `internal/store/libsql/store_test.go`
- Modify: `internal/store/store.go`
- Modify: `internal/domain/model.go`
- Delete: `internal/service/node.go`
- Delete: `internal/service/node_test.go`
- Delete: `internal/httpapi/admin_node_handler.go`
- Delete: `internal/httpapi/admin_node_handler_test.go`
- Modify: `internal/config/config.go`
- Modify: `internal/config/config_test.go`
- Modify: `internal/application/application.go`
- Modify: `internal/application/application_test.go`
- Modify: `internal/httpapi/router.go`
- Modify: `internal/httpapi/router_test.go`
- Modify: `internal/service/admin.go`
- Modify: `internal/service/admin_test.go`
- Test: `tests/integration/control_plane_test.go`

**Interfaces:**
- Consumes Task 1 capacity/password storage while its compatibility node fields still exist.
- Produces final stateless `domain.User` without `HomeNodeID`, `domain.Batch` without `NodeID`/`ExtensionCount`, `domain.Mailbox` without `NodeID`, and store interfaces with no node operations.
- Produces `service.ProtocolConfig{SMTPHostname, IMAPHostname string}` injected into batch/code services; no request path references a node.

- [ ] **Step 1: Write RED assembly and routing tests**

Assert migration 007 preserves a version-006 assigned user, live batch, mailbox plaintext/hash, formal code, and unit redemption while removing the `nodes` table and every `home_node_id`/`node_id`/`extension_count` column. Assert development and production configuration no longer accept or require `NODE_ID`; global `SMTP_HOSTNAME` and `IMAP_HOSTNAME` remain required by server validation. Add tests that `/api/v1/admin/nodes` and `/api/v1/nodes/x/health` return 404, bootstrap users have no node state, and two `application.New` instances over the same database/cache can read the same user.

```go
func TestTwoApplicationsShareEveryUserWithoutNodeAffinity(t *testing.T) {
    first, second := newSharedApplications(t)
    client := loginThrough(t, first.Handler(), "user-1", testPassword)
    requireStatus(t, client.request(second.Handler(), http.MethodGet, "/api/v1/me", ""), http.StatusOK)
}
```

- [ ] **Step 2: Run focused tests and verify RED**

```bash
GOCACHE=.cache/go-build go test ./internal/config ./internal/application ./internal/httpapi ./internal/service ./tests/integration -run 'Node|Stateless|TwoApplications' -count=1
```

Expected: FAIL because node configuration, services, and routes still exist.

- [ ] **Step 3: Remove node code and update contracts**

Implement migration 007 by rebuilding users, batches, and mailboxes in foreign-key-safe order within the existing immediate transaction, copying every non-node field and preserving nullable plaintext and unit-redemption cascades. Then delete node handlers/services and route branches, remove node store methods and domain fields, and remove `NodeID` from `config.Config`; retain:

```go
type ProtocolConfig struct {
    SMTPHostname string
    IMAPHostname string
}
```

Validate both hostnames with the existing protocol-hostname rules. Construct batch/code services with this global value. Remove node assignment from trial creation and node metadata from administrator user responses.

- [ ] **Step 4: Update application and integration fixtures**

Remove node registration/heartbeat setup. A normal user must create a trial immediately after bootstrap, using only shared database and Redis dependencies.

- [ ] **Step 5: Run affected suites**

```bash
GOCACHE=.cache/go-build go test ./internal/config ./internal/application ./internal/httpapi ./internal/service ./tests/integration -count=1
```

Expected: PASS and no test registers a node.

- [ ] **Step 6: Commit**

```bash
git add internal tests/integration
git commit -m "refactor: remove mailbox nodes"
```

---

### Task 3: Persist and Return Current Mailbox Passwords

**Files:**
- Modify: `internal/service/batch.go`
- Modify: `internal/service/batch_test.go`
- Modify: `internal/service/code.go`
- Modify: `internal/service/code_test.go`
- Modify: `internal/httpapi/batch_handler.go`
- Modify: `internal/httpapi/batch_handler_test.go`
- Modify: `internal/httpapi/code_handler_test.go`

**Interfaces:**
- Consumes Task 1 `Mailbox.PasswordPlaintext` and atomic password update.
- Produces `MailboxView{ID, Address string; Password *string}` in every current batch response.
- Keeps reset response as `{ "credential": { "mailbox_id", "address", "password" } }` for compatibility.

- [ ] **Step 1: Write RED service and API tests**

Add tests proving trial/formal creation stores hash plus plaintext, refresh returns the identical password, migrated nil plaintext omits `password`, reset persists the new password, and non-owner/admin metadata responses do not expose it:

```go
func TestCurrentReturnsPersistedMailboxPasswordsToOwner(t *testing.T) {
    created, _, err := harness.service.EnsureTrial(ctx, "user-1")
    require.NoError(t, err)
    current, err := harness.service.Current(ctx, "user-1")
    require.NoError(t, err)
    require.Equal(t, created.Mailboxes[0].Password, current.Mailboxes[0].Password)
    require.True(t, domain.Verify(harness.mailbox(created.Mailboxes[0].ID).PasswordHash, *current.Mailboxes[0].Password))
}
```

- [ ] **Step 2: Run focused tests and verify RED**

```bash
GOCACHE=.cache/go-build go test ./internal/service ./internal/httpapi -run 'PersistedMailboxPassword|CurrentReturns|PasswordReset' -count=1
```

Expected: FAIL because current views omit password and writes only persist hashes.

- [ ] **Step 3: Implement password persistence and owner view**

Define:

```go
type MailboxView struct {
    ID string `json:"id"`
    Address string `json:"address"`
    Password *string `json:"password,omitempty"`
}
```

Generate and hash before insertion, persist both values, copy only non-blank plaintext into the owner view, and treat a non-nil blank value as corrupt data. Reset both values in one transaction. Keep `Cache-Control: no-store` behavior.

- [ ] **Step 4: Remove one-time-only service assumptions**

Creation may keep the compatibility `credentials` array, but comments and types must call these current credentials rather than claiming the password is unrecoverable. Current batch data is authoritative.

- [ ] **Step 5: Run service and HTTP tests**

```bash
GOCACHE=.cache/go-build go test ./internal/service ./internal/httpapi -count=1
```

Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/service internal/httpapi
git commit -m "feat: expose current mailbox passwords to owners"
```

---

### Task 4: Use Seven Shanghai Dates for Formal Batches

**Files:**
- Create: `internal/service/shanghai_date.go`
- Create: `internal/service/shanghai_date_test.go`
- Modify: `internal/service/code.go`
- Modify: `internal/service/code_test.go`
- Modify: `internal/service/batch.go`
- Modify: `internal/service/batch_test.go`

**Interfaces:**
- Produces `ShanghaiDate string` in `YYYY-MM-DD` format.
- Produces `formalWindow(now time.Time) (createdAt, expiresAt time.Time, dates []ShanghaiDate)` where expiry is date 8 at Shanghai midnight represented in UTC.
- Produces date helpers later used by unit redemption.

- [ ] **Step 1: Write RED timezone boundary tests**

Cover opening before/after UTC day boundaries, Shanghai midnight, leap/month/year boundaries, and a late-night opening:

```go
func TestFormalWindowAlwaysCoversExactlySevenShanghaiDates(t *testing.T) {
    now := time.Date(2026, 7, 30, 15, 59, 59, 0, time.FixedZone("UTC", 0)) // 23:59:59 Shanghai
    _, expiresAt, dates := formalWindow(now)
    require.Equal(t, []ShanghaiDate{"2026-07-30", "2026-07-31", "2026-08-01", "2026-08-02", "2026-08-03", "2026-08-04", "2026-08-05"}, dates)
    require.Equal(t, time.Date(2026, 8, 5, 16, 0, 0, 0, time.UTC), expiresAt)
}
```

- [ ] **Step 2: Run the test and verify RED**

```bash
GOCACHE=.cache/go-build go test ./internal/service -run 'FormalWindow|ShanghaiDate' -count=1 -v
```

Expected: FAIL because date helpers do not exist and formal expiry is `now + 168h`.

- [ ] **Step 3: Implement exact date helpers**

Load `Asia/Shanghai` once; format/parse only canonical dates. Formal `CreatedAt` remains the actual UTC activation instant. Expiry is exclusive midnight immediately after the seventh selected date.

- [ ] **Step 4: Use the window in formal creation and views**

Replace `formalLifetime`; ensure formal activation, repeated activation after expiry, and trial fallback all compare timestamps against the new exclusive expiry.

- [ ] **Step 5: Run service tests**

```bash
GOCACHE=.cache/go-build go test ./internal/service -count=1
```

Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/service
git commit -m "feat: align formal batches to Shanghai dates"
```

---

### Task 5: Add Atomic Generic Unit Redemption API

**Files:**
- Create: `internal/service/capacity.go`
- Create: `internal/service/capacity_test.go`
- Create: `internal/httpapi/capacity_handler.go`
- Create: `internal/httpapi/capacity_handler_test.go`
- Modify: `internal/service/code.go`
- Modify: `internal/service/code_test.go`
- Modify: `internal/httpapi/code_handler.go`
- Modify: `internal/httpapi/router.go`
- Modify: `internal/application/application.go`
- Modify: `internal/service/batch.go`

**Interfaces:**
- Admin generation accepts `{kind:"formal"|"unit", count:1..100}`.
- User redemption endpoint is `POST /api/v1/capacity-redemptions`.
- Mailbox request: `{"purpose":"mailbox","codes":["...", "..."]}`.
- Sending request: `{"purpose":"sending","codes":["..."],"start_date":"YYYY-MM-DD","day_count":3,"layer_count":2}`.
- Response is `{ "batch": BatchView }`, with `BatchView.Capacity` and seven `DailyQuotaView` entries for formal batches.

- [ ] **Step 1: Write RED domain-service tests**

Test exact code count, malformed/duplicate/wrong-kind/used codes, trial rejection, expired batch, dates, continuous range, max 3 layers, max 99 mailbox units, all-or-nothing fault injection, same-code concurrency, concurrent caps, and operation-order invariance.

```go
func TestMailboxAndSendingUnitsUseMultiplicativeQuota(t *testing.T) {
    batch := formalBatch(t, 5)
    redeemMailboxUnits(t, batch, 19)
    redeemSendingUnits(t, batch, "2026-08-01", 3, 2)
    view := currentBatch(t, batch.UserID)
    require.Equal(t, 100, len(view.Mailboxes))
    require.Equal(t, 45, view.Daily[1].MailboxHourlyLimit)
    require.Equal(t, 6000, view.Daily[1].BatchDailyLimit)
}
```

- [ ] **Step 2: Run service tests and verify RED**

```bash
GOCACHE=.cache/go-build go test ./internal/service -run 'Unit|Capacity|Multiplicative' -count=1 -v
```

Expected: FAIL because capacity service and views do not exist.

- [ ] **Step 3: Implement service validation and transaction**

Define:

```go
type CapacityRequest struct {
    Purpose domain.UnitPurpose
    Codes []string
    StartDate *ShanghaiDate
    DayCount int
    LayerCount int
}

type CapacitySummary struct {
    MailboxUnits int `json:"mailbox_units"`
    MaxMailboxUnits int `json:"max_mailbox_units"`
}

type DailyQuotaView struct {
    Date ShanghaiDate `json:"date"`
    AddedLayers int `json:"added_layers"`
    MailMultiplier int `json:"mail_multiplier"`
    MailboxHourlyLimit int `json:"mailbox_hourly_limit"`
    BatchDailyLimit int `json:"batch_daily_limit"`
}
```

Canonicalize and digest all distinct codes before the transaction. Lock the user/current formal batch, validate requested totals, consume all `unit` codes, and insert one redemption per code. For sending purpose, map codes in input order across dates first and layers second so every selected date receives exactly `layer_count` rows. For mailbox purpose generate exactly `5 * len(codes)` unique mailbox/password/hash triples. Prepare expensive password hashes before opening the write transaction, but do not return or persist any unless the transaction succeeds.

- [ ] **Step 4: Write RED HTTP tests**

Cover JSON strictness, CSRF/origin/session, error codes, admin/trial rejection, exact response shape, and ensure code strings/passwords never appear in error responses.

- [ ] **Step 5: Implement routes and code generation kind**

Use stable errors:

```text
capacity_request_invalid -> 400
capacity_forbidden -> 403
capacity_rejected -> 409
```

Extend administrator generation with explicit kind; plaintext codes remain visible only in the generation response. Add the capacity handler to application assembly and router.

- [ ] **Step 6: Run normal and race-focused tests**

```bash
GOCACHE=.cache/go-build go test ./internal/service ./internal/httpapi -run 'Unit|Capacity|ActivationCode' -count=1
GOCACHE=.cache/go-build go test -race ./internal/service ./internal/httpapi -run 'Concurrent.*(Unit|Capacity)' -count=1
```

Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/service internal/httpapi internal/application
git commit -m "feat: add modular capacity redemption"
```

---

### Task 6: Replace Node and One-Time UI With Modular Controls and JSON Export

**Files:**
- Delete: `web/src/components/NodeManager.vue`
- Delete: `web/src/components/OneTimeCredentials.vue`
- Create: `web/src/components/MailboxList.vue`
- Create: `web/src/components/MailboxList.spec.ts`
- Create: `web/src/components/CapacityControls.vue`
- Create: `web/src/components/CapacityControls.spec.ts`
- Create: `web/src/lib/mailbox-export.ts`
- Create: `web/src/lib/mailbox-export.spec.ts`
- Modify: `web/src/views/UserDashboard.vue`
- Modify: `web/src/views/UserDashboard.spec.ts`
- Modify: `web/src/views/AdminDashboard.vue`
- Modify: `web/src/views/AdminDashboard.spec.ts`
- Modify: `web/src/test/fixtures.ts`
- Modify: `web/src/style.css`

**Interfaces:**
- Consumes Task 5 `BatchView.capacity`, `BatchView.daily`, and `POST /api/v1/capacity-redemptions`.
- Produces `buildMailboxExport(batch, now): MailboxExportV1` and `downloadMailboxExport(batch): void`.

- [ ] **Step 1: Write RED mailbox and export tests**

Test masked `<input type="password">`, independent reveal/hide, clipboard success/failure, in-place reset, missing-password count, JSON field order/content, address sorting, filename, and refusal of partial export:

```ts
it('exports sorted version 1 account configuration', () => {
  const result = buildMailboxExport(formalBatchWithPasswords, new Date('2026-07-30T10:00:00Z'))
  expect(result.version).toBe(1)
  expect(result.accounts.map(account => account.email)).toEqual([...addresses].sort())
  expect(result.accounts[0].imap).toEqual({ host: 'imap.mail.test', port: 993, security: 'tls' })
})
```

- [ ] **Step 2: Run focused Vue tests and verify RED**

```bash
cd web && npm test -- --run src/components/MailboxList.spec.ts src/lib/mailbox-export.spec.ts
```

Expected: FAIL because components and exporter do not exist.

- [ ] **Step 3: Implement mailbox list and browser-only JSON download**

Use lucide `Eye`, `EyeOff`, `Copy`, `Download`, and `KeyRound` icons with tooltips/accessible labels. Never store passwords outside component state and the loaded batch. Create a `Blob` with MIME `application/json`, click a temporary object URL, revoke it immediately, and report clipboard/download failures through the existing notice area.

- [ ] **Step 4: Write RED capacity and admin tests**

Assert “加邮箱量” and “加邮件量” exact copy, code-count/price calculation, continuous date selection, 3-layer cap, API bodies, updated quota rendering, node UI absence, extension copy absence, and formal/unit code-kind generation.

- [ ] **Step 5: Implement capacity controls and page integration**

Accept one code per trimmed non-empty line. For sending, display `requiredUnits = dayCount * layerCount` and `price = requiredUnits * 0.5`; for mailbox, display `5 * codeCount` new mailboxes and prevent totals above 500. On success replace the current batch from the response and mask every password.

Delete the one-time modal. Trial creation/formal activation reads passwords from returned `batch.mailboxes`. Remove node fetch/state/panel from the administrator dashboard and add a kind selector to code generation.

- [ ] **Step 6: Run Vue suite and build**

```bash
cd web && npm test -- --run
cd web && npm run build
```

Expected: all tests and `vue-tsc`/Vite build PASS.

- [ ] **Step 7: Commit**

```bash
git add web
git commit -m "feat: add modular mailbox controls"
```

---

### Task 7: Integration, Documentation, and Final Verification

**Files:**
- Modify: `tests/integration/control_plane_test.go`
- Modify: `.env.example`
- Modify: `docs/development.md`
- Modify: `docs/operations.md`
- Modify: `Makefile` only if a new verification target is required

**Interfaces:**
- Exercises the production application graph and public API from Tasks 1-6.
- Documents the stateless deployment and explicitly retains SMTP/IMAP as unimplemented.

- [ ] **Step 1: Add the end-to-end lifecycle verification test**

Exercise bootstrap without nodes, trial creation, formal activation near Shanghai day end, unit-code generation, 19 mailbox-unit redemption, 3 days at 2 added layers, password refresh/reset, ownership rejection, batch expiry, and trial recreation through two application instances sharing dependencies.

```go
func TestStatelessModularCapacityLifecycle(t *testing.T) {
    first, second := startSharedApplications(t, shanghaiTime(2026, 7, 30, 23, 30))
    user := login(t, first, "user-1")
    trial := user.ensureTrial(t, second)
    formal := user.activateFormal(t, first, adminCodes(t, first, "formal", 1)[0])
    require.Equal(t, 5, len(formal.Mailboxes))
    expanded := user.redeemMailboxUnits(t, second, adminCodes(t, first, "unit", 19))
    require.Equal(t, 100, len(expanded.Mailboxes))
    boosted := user.redeemSendingUnits(t, first, adminCodes(t, second, "unit", 6), "2026-07-31", 3, 2)
    require.Equal(t, 6000, boosted.Daily[1].BatchDailyLimit)
    requirePasswordsPersistAcross(t, user, first, second)
    requireTrialAfterExpiry(t, user, second)
}
```

- [ ] **Step 2: Run the integration test and fix only missing production wiring**

```bash
GOCACHE=.cache/go-build go test ./tests/integration -run TestStatelessModularCapacityLifecycle -count=1 -v
```

Expected: PASS when Tasks 1-6 are correctly wired. This step adds cross-component verification rather than new domain behavior; if it fails, diagnose the missing wiring, add a focused failing test in the owning package, make that test green, then rerun the integration test.

- [ ] **Step 3: Complete production wiring and documentation**

Remove `NODE_ID` from `.env.example`; retain global `SMTP_HOSTNAME`/`IMAP_HOSTNAME`. Document load-balanced stateless instances, shared Turso/Upstash, 7 Shanghai dates, both code kinds, USD 0.50 unit semantics, 99/3 caps, password/JSON sensitivity, and that live SMTP/IMAP and quota enforcement remain future work. Remove all instructions to register or heartbeat nodes.

- [ ] **Step 4: Run fresh full verification**

```bash
make test
make build
GOCACHE=.cache/go-build go vet ./...
GOCACHE=.cache/go-build go test -race ./... -count=1
git diff --check
```

Expected: every command exits 0; Vitest reports zero failed files/tests; race reports no data race.

- [ ] **Step 5: Run desktop/mobile visual verification**

Start the built server with local Redis and libSQL, create a 100-mailbox formal batch fixture, and use Playwright at `1440x900` and `390x844`. Verify login, masked passwords, reveal/reset, JSON export, both capacity forms, admin code kind selection, absence of node/extension UI, no overlap, and no horizontal overflow. Save screenshots only under the plan's ignored SDD workspace.

- [ ] **Step 6: Commit**

```bash
git add .env.example docs tests Makefile
git commit -m "test: verify stateless modular capacity"
```
