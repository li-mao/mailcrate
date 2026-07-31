# Deprecated Implementation Cleanup Final Fixes Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Resolve all five Important final-review findings and the three listed Minor findings without changing historical migrations or widening sensitive-data access.

**Architecture:** `UserDashboard` becomes the sole owner of batch-changing requests and protects commits with a monotonically increasing state-request version plus one active mutation descriptor. The batch contract exposes the server-computed earliest redeemable Shanghai date, while admin metadata gains only aggregate counts derived in SQL and mapped through explicit service/UI contracts.

**Tech Stack:** Go 1.24, libSQL/SQLite, Vue 3, TypeScript, Vitest, Testing Library, Vite.

## Global Constraints

- Historical migrations remain byte-for-byte unchanged.
- Administrators receive aggregate counts only; mailbox addresses, mailbox passwords, user password hashes, activation-code material, and message data remain absent.
- Owner password responses and `Cache-Control: no-store` remain unchanged.
- Formal batches keep seven `Asia/Shanghai` calendar dates, the existing 99-unit/500-mailbox limits, and the existing three-layer-per-date limit.
- SMTP, IMAP, payment, code inventory browsing, and message-delivery behavior remain out of scope.
- Every behavioral production change is preceded by an observed failing test.

---

### Task 1: Mask Rotated Passwords and Serialize User-Dashboard Mutations

**Files:**
- Modify: `web/src/components/MailboxList.spec.ts`
- Modify: `web/src/components/MailboxList.vue`
- Modify: `web/src/components/CapacityManager.spec.ts`
- Modify: `web/src/components/CapacityManager.vue`
- Modify: `web/src/views/UserDashboard.spec.ts`
- Modify: `web/src/views/UserDashboard.vue`
- Modify: `web/src/capacity/form.ts`

**Interfaces:**
- `MailboxList` consumes `disabled: boolean` and `resettingMailboxID: string` and still emits `reset(mailbox)`.
- `CapacityManager` consumes `busy: boolean` and `redeem(request): Promise<boolean>`; it no longer owns `apiRequest` or emits a replacement batch.
- `CapacityRedemptionRequest` is the exact mailbox/sending request union used by the parent callback.
- `UserDashboard` owns every `BatchView` write and applies a response only when its request version is still current.

- [ ] **Step 1: Write password-change and reset-busy regression tests**

Add a `MailboxList` rerender test that reveals `mailbox-secret`, changes that mailbox prop to `replacement-password`, and asserts the replacement is absent while the button label returns to `显示 first@mail.test 的密码`. Also assert copied state is cleared by expecting the copy icon state to reset.

Update the dashboard reset test to reveal the old password before clicking reset, hold the reset response in a deferred Promise, assert only the matching reset button reports `aria-busy="true"` while all server-mutation buttons are disabled, then resolve and assert the new password remains masked.

- [ ] **Step 2: Write stale-response regression tests**

For formal activation, mailbox capacity, and password reset, use deferred refresh responses:

```ts
let resolveRefresh!: (response: Response) => void
const refreshResponse = new Promise<Response>((resolve) => { resolveRefresh = resolve })
```

Start refresh, complete the newer mutation, then resolve the older refresh with `currentTrial`. Assert the visible batch kind/capacity/password remains the newer result. These tests fail if any async response writes `batch.value` outside the parent request-version gate.

- [ ] **Step 3: Run focused Vue tests and verify RED**

Run:

```bash
cd web && npm test -- --run src/components/MailboxList.spec.ts src/components/CapacityManager.spec.ts src/views/UserDashboard.spec.ts
```

Expected: FAIL because reveal/copy state survives password replacement, capacity mutations are still child-owned, no shared mutation busy state exists, and stale refreshes overwrite newer responses.

- [ ] **Step 4: Implement the minimal parent-owned mutation coordinator**

Use one increasing counter and one active mutation record:

```ts
let stateRequestVersion = 0
const activeMutation = ref<{ version: number; kind: 'activation' | 'capacity' | 'password'; mailboxID?: string } | null>(null)

function nextStateRequestVersion() {
  stateRequestVersion += 1
  return stateRequestVersion
}

function isCurrent(version: number) {
  return version === stateRequestVersion
}
```

`load`, trial creation, refresh, activation, capacity redemption, and password reset capture a version and check `isCurrent(version)` before changing batch/notices. Mutation entry points return early when `activeMutation` is non-null, set the descriptor synchronously, and clear it in `finally` only when the same version still owns it.

Move both capacity POST requests into `UserDashboard`; pass an async callback to `CapacityManager`. Disable refresh, activation, capacity submission, and mailbox reset controls while a mutation is active. Keep `resettingMailboxID` tied to the active password mutation.

- [ ] **Step 5: Clear local credential UI state when password props change**

Watch mailbox ID/password pairs in `MailboxList`; when a password changes or a mailbox disappears, remove that ID from `revealed` and clear `copied` if it matches. Disable reveal/copy/reset buttons according to the parent mutation props and expose `aria-busy` only on the mailbox actually being reset.

- [ ] **Step 6: Make user timestamps explicitly Shanghai-labelled**

Format with `timeZone: 'Asia/Shanghai'` and append `（Asia/Shanghai）`. Add a dashboard assertion using a UTC instant that crosses the Shanghai date boundary.

- [ ] **Step 7: Run focused Vue tests and verify GREEN**

Run the Step 3 command. Expected: PASS with delayed responses unable to roll back newer user state.

---

### Task 2: Expose and Enforce the Earliest Redeemable Date and Complete Capacity Preview

**Files:**
- Modify: `internal/service/batch.go`
- Modify: `internal/service/batch_test.go`
- Modify: `internal/service/code.go`
- Modify: `internal/service/capacity.go`
- Modify: `web/src/domain/batch.ts`
- Modify: `web/src/domain/batch.spec.ts`
- Modify: `web/src/test/fixtures.ts`
- Modify: `web/src/capacity/form.spec.ts`
- Modify: `web/src/capacity/form.ts`
- Modify: `web/src/components/CapacityManager.spec.ts`
- Modify: `web/src/components/CapacityManager.vue`

**Interfaces:**
- `CapacitySummary` adds `earliest_redeemable_date: ShanghaiDate` / `string` for formal batches.
- Every `batchView` caller supplies the same server clock instant used for lifecycle validation.
- `sendingQuote` rejects a start date before `batch.capacity.earliest_redeemable_date` and still rejects an interval whose final date is outside `batch.daily`.

- [ ] **Step 1: Write failing Go contract test**

Activate a formal batch, advance the fake clock to formal day 3 in Shanghai, call `BatchService.Current`, and assert:

```go
if got := view.Capacity.EarliestRedeemableDate; got != "2026-08-01" {
    t.Fatalf("earliest redeemable date = %q, want 2026-08-01", got)
}
```

Marshal the view and assert the JSON capacity object contains `"earliest_redeemable_date":"2026-08-01"`.

- [ ] **Step 2: Run focused Go test and verify RED**

Run:

```bash
GOCACHE=.cache/go-build go test ./internal/service -run 'EarliestRedeemable' -count=1 -v
```

Expected: FAIL to compile because the capacity field is absent.

- [ ] **Step 3: Implement the server-sourced date**

Add the field to `CapacitySummary`. Change `batchView` to accept `now time.Time`; formal views use the later of `shanghaiDate(batch.CreatedAt)` and `shanghaiDate(now)`. Pass the existing operation timestamp from `EnsureTrial`, `Current`, formal activation, and capacity redemption. Do not alter `validateCapacityLimits` or any migration.

- [ ] **Step 4: Run focused Go tests and verify GREEN**

Run:

```bash
GOCACHE=.cache/go-build go test ./internal/service -run 'EarliestRedeemable|FormalWindow|CapacityAcceptsEveryOneThroughSevenDayBoundary' -count=1 -v
```

Expected: PASS.

- [ ] **Step 5: Write failing frontend date and preview tests**

Set a formal fixture whose daily array begins `2026-07-31` but whose capacity earliest date is `2026-08-01`. Assert `sendingQuote(..., '2026-07-31', 1, 1)` returns `日期早于当前可兑换日期`; assert `2026-08-05` for two days is accepted and `2026-08-06` for two days is rejected.

Render `CapacityManager` and assert the date input has `min="2026-08-01"`, `max="2026-08-06"`, and value `2026-08-01`. Assert visible text for current mailbox count, `mailbox_units / max_mailbox_units`, added mailbox count, total mailbox count, code count, and USD price.

- [ ] **Step 6: Run focused frontend tests and verify RED**

Run:

```bash
cd web && npm test -- --run src/domain/batch.spec.ts src/capacity/form.spec.ts src/components/CapacityManager.spec.ts
```

Expected: FAIL because the TypeScript contract, lower date bound, date attributes, and mailbox preview text are absent.

- [ ] **Step 7: Implement the frontend contract and UI**

Add `earliest_redeemable_date` to `CapacitySummary` and fixtures. Initialize `startDate` from it, bind date `min` to it and `max` to the final daily date, and reject earlier values before daily membership lookup.

Render these exact summaries:

```text
当前邮箱 <mailboxes.length> 个
邮箱加量单位 <mailbox_units> / <max_mailbox_units>
新增邮箱 <addedMailboxes> 个，总计 <totalMailboxes> 个
需要 <codeCount> 个兑换码，价格 USD <price>
```

- [ ] **Step 8: Run focused frontend tests and verify GREEN**

Run the Step 6 command. Expected: PASS.

---

### Task 3: Add Safe Admin Capacity Aggregates and Recover Clipboard Errors

**Files:**
- Modify: `internal/store/store.go`
- Modify: `internal/store/libsql/store.go`
- Modify: `internal/store/libsql/store_test.go`
- Modify: `internal/service/admin.go`
- Modify: `internal/service/admin_test.go`
- Modify: `internal/httpapi/admin_user_handler_test.go`
- Modify: `web/src/views/AdminDashboard.spec.ts`
- Modify: `web/src/views/AdminDashboard.vue`

**Interfaces:**
- Store batch metadata adds `MailboxCount`, `MailboxUnits`, `SendingDays`, and `SendingLayers` integer aggregates.
- Admin JSON adds `mailbox_count` and, for formal batches only, `capacity: { mailbox_units, max_mailbox_units, sending_days, sending_layers }`.
- No admin JSON type contains mailbox addresses or password fields.

- [ ] **Step 1: Write failing store/service/API aggregate tests**

Seed a formal batch with two mailboxes (including sentinel address/password plaintext), one mailbox-unit redemption, and three sending redemptions across two dates. Assert store metadata returns `2, 1, 2, 3`; assert service JSON returns:

```json
{"mailbox_count":2,"capacity":{"mailbox_units":1,"max_mailbox_units":99,"sending_days":2,"sending_layers":3}}
```

At the HTTP boundary assert those aggregates are present while the sentinel address/password and the keys `password`, `address`, `code_hash`, `subject`, `body`, and `raw` are absent.

- [ ] **Step 2: Run focused Go tests and verify RED**

Run:

```bash
GOCACHE=.cache/go-build go test ./internal/store/libsql ./internal/service ./internal/httpapi -run 'Admin|ListAdminUsers' -count=1 -v
```

Expected: FAIL because aggregate fields and query columns are absent.

- [ ] **Step 3: Implement aggregate-only persistence and service mapping**

Extend `ListAdminUsers` with correlated aggregate subqueries over `mailboxes` and `unit_redemptions`; do not select address, password, hash, or code columns. Scan the four non-null counts and map formal batches to an `AdminCapacityView`, using the existing `maxMailboxUnits` constant for the maximum.

- [ ] **Step 4: Run focused Go tests and verify GREEN**

Run the Step 2 command. Expected: PASS.

- [ ] **Step 5: Write failing admin UI and clipboard tests**

Extend the admin fixture with safe aggregates and assert visible text `邮箱 2 个`, `邮箱单元 1 / 99`, and `发信加量 3 层 / 2 天`; keep sentinel secret assertions. Make `navigator.clipboard.writeText` reject, click copy, and assert the existing alert area shows `复制兑换码失败，请检查浏览器权限。`.

- [ ] **Step 6: Run focused Vue test and verify RED**

Run:

```bash
cd web && npm test -- --run src/views/AdminDashboard.spec.ts
```

Expected: FAIL because capacity aggregates are not rendered and clipboard rejection escapes the handler.

- [ ] **Step 7: Implement admin UI mapping and clipboard recovery**

Add the aggregate fields to the local TypeScript contracts and a `容量状态` table column. Render only the safe counts. Wrap `copyCode` in `try/catch`, preserve existing copied state on success, and route the localized failure through the existing `error` notice.

- [ ] **Step 8: Run focused Vue test and verify GREEN**

Run the Step 6 command. Expected: PASS.

---

### Task 4: Full Verification, Review, Report, and Commit

**Files:**
- Create: `.superpowers/sdd/2026-07-31-deprecated-implementation-cleanup/final-fix-report.md`
- Modify only if verification reveals an in-scope regression: files already listed above.

**Interfaces:**
- The report maps findings 1–8 to files, RED/GREEN evidence, full commands, self-review, and unresolved issues.

- [ ] **Step 1: Run formatting and focused regression suites**

Run `gofmt -w` on changed Go files, then rerun every focused command from Tasks 1–3.

- [ ] **Step 2: Run the complete verification matrix**

Run fresh commands and capture exit codes/output:

```bash
make test
GOCACHE=.cache/go-build go test -race ./... -count=1
GOCACHE=.cache/go-build go vet ./...
make build
git diff --check
```

Run the design-specified residual scan over runtime Go, current Vue, and current docs, excluding historical migrations/specifications and migration-only tests; classify every allowed hit.

- [ ] **Step 3: Self-review the complete diff**

Check findings 1–8 line by line, verify no migration file changed, inspect admin JSON for secret-bearing names/values, and run `git status --short` plus `git log --oneline --decorate -8` for report evidence.

- [ ] **Step 4: Write the final fix report**

Record each finding, exact RED/GREEN failure/pass evidence, touched files, full verification outputs, residue scan disposition, self-review, and unresolved issues in the required report path.

- [ ] **Step 5: Commit and request independent review**

Stage only this wave's changes and commit with a focused message such as:

```bash
git commit -m "fix: close final cleanup review gaps"
```

Dispatch a read-only reviewer for the range `cce6fabb1f260e70545377fd1c8d4e1efc86176e..HEAD`; fix every Critical/Important issue with a new RED/GREEN cycle and rerun the complete matrix before final handoff.
