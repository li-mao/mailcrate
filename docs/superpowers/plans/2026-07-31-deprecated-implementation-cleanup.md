# Deprecated Implementation Cleanup Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Remove all runtime, Vue, test, and current-documentation remnants of node affinity, formal extensions, and one-time mailbox credentials while making the current password, JSON export, modular capacity, and code-generation workflows fully usable in the control plane.

**Architecture:** Keep historical migrations and migration-only legacy detection intact, but make current domain and HTTP contracts express only the stateless model. Replace the stale Vue dashboards with typed views of the existing batch/capacity APIs and browser-only export helpers. Finish by updating operator documentation and running focused residue scans plus the full verification matrix.

**Tech Stack:** Go 1.24, `net/http`, libSQL/Turso, Redis/Upstash, Vue 3, TypeScript, Pinia, Vitest, Testing Library, Vite.

## Global Constraints

- Historical migrations `001` through `007` remain immutable and must still upgrade old node-bearing databases.
- Migration-only handling of legacy `extension` rows remains fail-safe and must not silently change monetary meaning.
- Runtime code, current Vue code, and current operator documentation must not expose node affinity, extension counts, or one-time mailbox-password semantics.
- Trial remains 2 mailboxes for 24 hours and cannot redeem unit codes.
- Formal remains 5 base mailboxes over 7 `Asia/Shanghai` dates, expiring at midnight on date 8.
- One mailbox unit adds 5 mailboxes; the maximum is 99 units and 500 total mailboxes.
- One sending unit covers one date and one added layer; each date allows at most 3 added layers.
- Mailbox passwords remain Argon2id-verifiable and owner-readable; administrators never receive them.
- JSON export is version 1, address-sorted, browser-only, and blocked when any mailbox lacks a readable password.
- SMTP, IMAP, message storage, delivery quota enforcement, payment, and code-inventory browsing remain out of scope.

---

### Task 1: Remove Legacy Runtime Contracts

**Files:**
- Modify: `internal/domain/model.go`
- Modify: `internal/store/libsql/migrate.go`
- Modify: `internal/store/libsql/store_test.go`
- Modify: `internal/service/batch.go`
- Modify: `internal/service/batch_test.go`
- Modify: `internal/service/code.go`
- Modify: `internal/service/code_test.go`
- Modify: `internal/httpapi/router.go`
- Modify: `internal/httpapi/auth_handler_test.go`
- Modify: `internal/httpapi/batch_handler.go`
- Modify: `internal/httpapi/batch_handler_test.go`
- Modify: `internal/httpapi/code_handler.go`
- Modify: `internal/httpapi/code_handler_test.go`
- Modify: `tests/integration/control_plane_test.go`

**Interfaces:**
- Produces: `BatchService.EnsureTrial(context.Context, string) (BatchView, error)`.
- Produces: `CodeService.ActivateFormal(context.Context, string, string) (BatchView, error)`.
- Keeps: `BatchService.ResetMailboxPassword(context.Context, string, string) (MailboxCredential, error)`; rename the type to `CurrentMailboxCredential`.
- Produces: trial creation and formal activation HTTP responses shaped only as `{ "batch": BatchView }`.
- Keeps migration-only legacy extension marker private to `internal/store/libsql`.

- [ ] **Step 1: Write failing service tests for simplified current contracts**

Update trial and formal activation tests to compile against:

```go
trial, err := batches.EnsureTrial(ctx, "user-1")
if err != nil { t.Fatal(err) }
if trial.Mailboxes[0].Password == nil { t.Fatal("current password missing") }

formal, err := codes.ActivateFormal(ctx, "user-1", plainCode)
if err != nil { t.Fatal(err) }
if formal.Mailboxes[0].Password == nil { t.Fatal("current password missing") }
```

Rename password-reset assertions from `MailboxCredential` to `CurrentMailboxCredential`.

- [ ] **Step 2: Write failing HTTP contract tests**

Assert creation and activation omit the legacy top-level field:

```go
var body map[string]json.RawMessage
if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil { t.Fatal(err) }
if _, exists := body["credentials"]; exists {
    t.Fatalf("legacy credentials field present: %s", rr.Body.String())
}
if string(body["batch"]) == "null" { t.Fatal("batch missing") }
```

Replace node-path-specific middleware expectations with ordinary API 404 assertions for `/api/v1/admin/nodes` and `/api/v1/nodes/old/health`.

- [ ] **Step 3: Run focused tests and verify RED**

Run:

```bash
GOCACHE=.cache/go-build go test ./internal/service ./internal/httpapi ./tests/integration -run 'EnsureTrial|ActivateFormal|Credentials|RemovedNode|NodeRoute' -count=1
```

Expected: FAIL because service signatures, HTTP response fields, credential type names, and node-path handling still use legacy contracts.

- [ ] **Step 4: Simplify service return values and naming**

Change the public signatures and remove credential slices from trial/formal creation internals:

```go
func (s *BatchService) EnsureTrial(ctx context.Context, userID string) (BatchView, error)
func (s *CodeService) ActivateFormal(ctx context.Context, userID, plainCode string) (BatchView, error)

type CurrentMailboxCredential struct {
    MailboxID string `json:"mailbox_id"`
    Address   string `json:"address"`
    Password  string `json:"password"`
}
```

`createTrial` and formal mailbox creation return persisted mailboxes only. Passwords remain available through `BatchView.Mailboxes[].Password`.

- [ ] **Step 5: Remove legacy HTTP response and node routing branches**

Write only the batch response:

```go
writeJSON(response, http.StatusOK, map[string]any{"batch": batch})
```

Delete `removedNodePath`. Let all unmatched `/api/...` requests reach the existing generic JSON 404 path. Preserve static-route protection through `reservedHTTPPath`.

- [ ] **Step 6: Internalize migration-only extension detection**

Remove `domain.ActivationCodeExtension`. In `internal/store/libsql/migrate.go`, use a private migration-only string constant:

```go
const legacyExtensionCodeKind = "extension"
```

Use it only while validating migration input. Update migration tests to make clear that extension rows are legacy fixtures and continue to fail safely.

- [ ] **Step 7: Run affected suites**

Run:

```bash
GOCACHE=.cache/go-build go test ./internal/domain ./internal/store/libsql ./internal/service ./internal/httpapi ./tests/integration -count=1
```

Expected: PASS.

- [ ] **Step 8: Commit**

```bash
git add internal tests/integration
git commit -m "refactor: remove legacy control plane contracts"
```

---

### Task 2: Add Typed Vue Batch, Export, and Capacity Helpers

**Files:**
- Create: `web/src/domain/batch.ts`
- Create: `web/src/domain/batch.spec.ts`
- Create: `web/src/export/mailbox-config.ts`
- Create: `web/src/export/mailbox-config.spec.ts`
- Create: `web/src/capacity/form.ts`
- Create: `web/src/capacity/form.spec.ts`
- Modify: `web/src/test/fixtures.ts`

**Interfaces:**
- Produces: `BatchView`, `MailboxView`, `DailyQuotaView`, `CapacitySummary`, and `ThunderbirdView` TypeScript interfaces matching Go JSON.
- Produces: `buildMailboxExport(batch: BatchView, exportedAt: Date): MailboxExport`.
- Produces: `downloadMailboxExport(batch: BatchView, exportedAt?: Date): void`.
- Produces: `parseCodes(text: string): string[]`.
- Produces: `mailboxQuote(batch: BatchView, codeText: string): CapacityQuote`.
- Produces: `sendingQuote(batch: BatchView, startDate: string, dayCount: number, layerCount: number): CapacityQuote`.

- [ ] **Step 1: Write failing domain and export tests**

Define current fixtures with no node or extension fields and assert export behavior:

```ts
expect(buildMailboxExport(formalBatch, now)).toEqual({
  version: 1,
  batch_id: formalBatch.id,
  exported_at: now.toISOString(),
  expires_at: formalBatch.expires_at,
  accounts: [...formalBatch.mailboxes]
    .sort((a, b) => a.address.localeCompare(b.address))
    .map(mailbox => ({
      email: mailbox.address,
      password: mailbox.password,
      imap: { host: formalBatch.thunderbird.imap_hostname, port: 993, security: 'tls' },
      smtp: { host: formalBatch.thunderbird.smtp_hostname, port: 587, security: 'starttls' },
    })),
})
```

Assert an error containing the missing count when one or more passwords are absent.

- [ ] **Step 2: Write failing capacity-helper tests**

Cover newline/comma/space code parsing, deduplication left to the backend, mailbox maximum preview, and sending count:

```ts
expect(parseCodes('A\nB, C')).toEqual(['A', 'B', 'C'])
expect(mailboxQuote(formalBatch, 'A\nB')).toMatchObject({ codeCount: 2, addedMailboxes: 10, priceUSD: 1 })
expect(sendingQuote(formalBatch, '2026-07-31', 3, 2)).toMatchObject({ codeCount: 6, priceUSD: 3 })
```

Invalid dates, ranges outside `batch.daily`, and totals above 99 units must return a disabled quote with a specific Chinese reason.

- [ ] **Step 3: Run tests and verify RED**

Run:

```bash
cd web && npm test -- --run src/domain/batch.spec.ts src/export/mailbox-config.spec.ts src/capacity/form.spec.ts
```

Expected: FAIL because the modules do not exist.

- [ ] **Step 4: Implement exact current TypeScript contracts**

Use the Go JSON field names without compatibility defaults:

```ts
export interface MailboxView { id: string; address: string; password?: string }
export interface CapacitySummary { mailbox_units: number; max_mailbox_units: number }
export interface DailyQuotaView {
  date: string; added_layers: number; mail_multiplier: number
  mailbox_hourly_limit: number; batch_daily_limit: number
}
export interface BatchView {
  id: string; kind: 'trial' | 'formal'; created_at: string; expires_at: string
  mailboxes: MailboxView[]; quota: QuotaSummary
  capacity?: CapacitySummary; daily?: DailyQuotaView[]; thunderbird: ThunderbirdView
}
```

- [ ] **Step 5: Implement browser-only export and capacity quotes**

`buildMailboxExport` throws before creating output if any password is missing. `downloadMailboxExport` uses `Blob`, `URL.createObjectURL`, a temporary anchor, and `URL.revokeObjectURL`; it does not call the API or browser storage.

Quotes use `USD 0.50` per code and return `{ codeCount, priceUSD, enabled, reason }` plus purpose-specific preview fields.

- [ ] **Step 6: Run helper tests**

Run:

```bash
cd web && npm test -- --run src/domain/batch.spec.ts src/export/mailbox-config.spec.ts src/capacity/form.spec.ts
```

Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add web/src/domain web/src/export web/src/capacity web/src/test/fixtures.ts
git commit -m "feat: add current mailbox capacity helpers"
```

---

### Task 3: Replace the User Dashboard Legacy UI

**Files:**
- Delete: `web/src/components/OneTimeCredentials.vue`
- Create: `web/src/components/MailboxList.vue`
- Create: `web/src/components/MailboxList.spec.ts`
- Create: `web/src/components/CapacityManager.vue`
- Create: `web/src/components/CapacityManager.spec.ts`
- Modify: `web/src/views/UserDashboard.vue`
- Modify: `web/src/views/UserDashboard.spec.ts`
- Modify: `web/src/styles.css`

**Interfaces:**
- Consumes Task 2 `BatchView`, export helpers, code parsing, and quote helpers.
- `MailboxList` emits `reset: [mailbox: MailboxView]` and `error: [message: string]`.
- `CapacityManager` emits `updated: [batch: BatchView]` and `error: [message: string]`.

- [ ] **Step 1: Write failing mailbox interaction tests**

Assert passwords begin masked, toggles are mailbox-local, copying calls the clipboard, missing passwords show the reset message, and reset emits the mailbox:

```ts
expect(screen.queryByText('mailbox-secret')).not.toBeInTheDocument()
await user.click(screen.getByRole('button', { name: /显示 .* 密码/ }))
expect(screen.getByText('mailbox-secret')).toBeInTheDocument()
await user.click(screen.getByRole('button', { name: /复制 .* 密码/ }))
expect(navigator.clipboard.writeText).toHaveBeenCalledWith('mailbox-secret')
```

- [ ] **Step 2: Write failing capacity-manager tests**

Cover mailbox and sending requests exactly:

```ts
expect(fetch).toHaveBeenCalledWith('/api/v1/capacity-redemptions', expect.objectContaining({
  method: 'POST',
  body: JSON.stringify({ purpose: 'mailbox', codes: ['A', 'B'] }),
}))

expect(fetch).toHaveBeenCalledWith('/api/v1/capacity-redemptions', expect.objectContaining({
  body: JSON.stringify({
    purpose: 'sending', codes: ['A', 'B'], start_date: '2026-07-31', day_count: 2, layer_count: 1,
  }),
}))
```

Assert the quote displays code count and USD price before submission.

- [ ] **Step 3: Write failing dashboard tests**

Assert the dashboard has no extension copy or one-time modal, replaces a reset mailbox password in place, blocks export for missing passwords, downloads a valid batch, and renders capacity controls only for formal batches.

- [ ] **Step 4: Run focused tests and verify RED**

Run:

```bash
cd web && npm test -- --run src/components/MailboxList.spec.ts src/components/CapacityManager.spec.ts src/views/UserDashboard.spec.ts
```

Expected: FAIL because the new components and behavior do not exist.

- [ ] **Step 5: Implement `MailboxList`**

Keep reveal state in a `Set<string>` held by the component. Never store passwords or reveal state outside Vue memory. On reset, the parent replaces only the matching mailbox with:

```ts
batch.value = {
  ...batch.value,
  mailboxes: batch.value.mailboxes.map(item =>
    item.id === credential.mailbox_id ? { ...item, password: credential.password } : item,
  ),
}
```

- [ ] **Step 6: Implement `CapacityManager` and current dashboard**

Use the existing API for both purposes. Replace local batch state with the successful response. Render the seven daily rows directly from `batch.daily`. Trial creation and formal activation now consume `{ batch }` only.

Add the JSON export action and display a recoverable error when export or clipboard access fails. Remove all `credentials`, `extension_count`, and `OneTimeCredentials` state/imports.

- [ ] **Step 7: Run user UI tests and build**

Run:

```bash
cd web && npm test -- --run src/components/MailboxList.spec.ts src/components/CapacityManager.spec.ts src/views/UserDashboard.spec.ts && npm run build
```

Expected: PASS.

- [ ] **Step 8: Commit**

```bash
git add web/src/components web/src/views/UserDashboard.vue web/src/views/UserDashboard.spec.ts web/src/styles.css
git commit -m "feat: align user console with modular capacity"
```

---

### Task 4: Replace the Administrator Dashboard Legacy UI

**Files:**
- Delete: `web/src/components/NodeManager.vue`
- Modify: `web/src/views/AdminDashboard.vue`
- Modify: `web/src/views/AdminDashboard.spec.ts`
- Modify: `web/src/styles.css`

**Interfaces:**
- Consumes current `GET /api/v1/admin/users` response with no node or extension fields.
- Sends `POST /api/v1/admin/activation-codes` with `{ kind: 'formal' | 'unit', count: number }`.
- Keeps current one-time display of newly generated activation-code plaintext.

- [ ] **Step 1: Write failing current-admin tests**

Assert load makes only the users request, the table contains no node or extension headings, and current batch metadata renders.

Assert both code kinds and count are sent:

```ts
await user.selectOptions(screen.getByLabelText('兑换码类型'), 'unit')
await user.clear(screen.getByLabelText('生成数量'))
await user.type(screen.getByLabelText('生成数量'), '3')
await user.click(screen.getByRole('button', { name: '生成兑换码' }))

expect(fetch).toHaveBeenCalledWith('/api/v1/admin/activation-codes', expect.objectContaining({
  body: JSON.stringify({ kind: 'unit', count: 3 }),
}))
```

- [ ] **Step 2: Run test and verify RED**

Run:

```bash
cd web && npm test -- --run src/views/AdminDashboard.spec.ts
```

Expected: FAIL because the dashboard still requests nodes and hard-codes old code generation.

- [ ] **Step 3: Implement current administrator UI**

Remove `NodeManager`, node state, node request, node column, `home_node_id`, and `extension_count`. Add controlled `codeKind` and `codeCount` fields with `formal` default and a server-compatible range of `1..100`.

Label generated results according to their selected kind while retaining copy and disable operations. Do not add a historical code-list API.

- [ ] **Step 4: Run admin and application tests**

Run:

```bash
cd web && npm test -- --run src/views/AdminDashboard.spec.ts src/App.logout.spec.ts src/router.spec.ts
```

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add web/src/components/NodeManager.vue web/src/views/AdminDashboard.vue web/src/views/AdminDashboard.spec.ts web/src/styles.css
git commit -m "feat: remove legacy admin node controls"
```

---

### Task 5: Replace Current Operator Documentation and Mark Historical Specs

**Files:**
- Modify: `docs/development.md`
- Modify: `docs/operations.md`
- Modify: `docs/current-requirements-backup.md`
- Modify: `docs/superpowers/specs/2026-07-26-temporary-mail-sandbox-design.md`
- Modify: `docs/superpowers/specs/2026-07-30-persistent-mailbox-password-display-design.md`

**Interfaces:**
- Produces current development and operations guides containing no active node-affinity or extension instructions.
- Keeps historical specs, each with a replacement notice linking to `2026-07-30-stateless-modular-capacity-design.md` and `docs/current-requirements-backup.md`.

- [ ] **Step 1: Write documentation residue checks**

Define the exact command used for current docs:

```bash
rg -n 'home_node|node-01|node secret|节点容量|允许分配|extension_count|延期次数|37 天|37天' \
  docs/development.md docs/operations.md docs/current-requirements-backup.md
```

Expected before edits: matches in development/operations and the backup's recorded gap section.

- [ ] **Step 2: Rewrite development guidance**

Document shared Turso/Redis dependencies, global SMTP/IMAP hostname configuration, bootstrap users, migrations, code generation kinds, test commands, and local startup. Remove all node registration and health-reporting prerequisites.

- [ ] **Step 3: Rewrite operations guidance**

Document stateless horizontal scaling, dependency readiness, backup/restore checks for users/batches/mailboxes/unit redemptions, secret rotation, fixed Shanghai-date expiry, unit-code operations, and safe failure behavior. Remove node secrets, node capacity, fixed assignment, extension operations, and 37-day verification.

- [ ] **Step 4: Mark historical specs and update backup status**

Add this notice immediately below each historical title:

```markdown
> **历史文档：** 本设计中关于节点归属、正式版延期或一次性邮箱密码的规则已被
> `2026-07-30-stateless-modular-capacity-design.md` 取代。当前基线见
> `docs/current-requirements-backup.md`。
```

Update the backup to move completed frontend/documentation gaps into the implemented section while keeping SMTP/IMAP and other genuine future work outstanding.

- [ ] **Step 5: Run residue and formatting checks**

Run:

```bash
rg -n 'home_node|node-01|node secret|节点容量|允许分配|extension_count|延期次数|37 天|37天' \
  docs/development.md docs/operations.md
git diff --check
```

Expected: `rg` exits 1 with no matches; `git diff --check` exits 0.

- [ ] **Step 6: Commit**

```bash
git add docs
git commit -m "docs: remove deprecated node and extension guidance"
```

---

### Task 6: Verify Complete Removal and Product Behavior

**Files:**
- Modify only if verification exposes a defect in files already covered by Tasks 1-5.

**Interfaces:**
- Consumes the final runtime, Vue, tests, migrations, and current docs.
- Produces a clean branch ready for integration.

- [ ] **Step 1: Scan runtime and Vue residues**

Run:

```bash
rg -n 'home_node|home_node_id|node_id|NodeManager|extension_count|OneTimeCredential|一次性邮箱密码|延期次数' \
  cmd internal web/src docs/development.md docs/operations.md
```

Expected: no matches outside explicitly reviewed migration fixtures or historical test names. Any runtime, Vue, or current-doc match must be removed.

- [ ] **Step 2: Verify migration-only legacy references**

Run:

```bash
rg -n 'nodes|home_node|node_id|extension' internal/store/libsql
```

Expected: matches are limited to immutable historical migrations, migration orchestration, and tests that exercise old database upgrades. Review every match manually.

- [ ] **Step 3: Run Go tests, race detector, and vet**

Run:

```bash
TMPDIR=.cache/tmp GOCACHE=.cache/go-build go test ./... -count=1
TMPDIR=.cache/tmp GOCACHE=.cache/go-build go test -race ./... -count=1
GOCACHE=.cache/go-build go vet ./...
```

Expected: all commands PASS.

- [ ] **Step 4: Run Vue tests and production builds**

Run:

```bash
cd web && npm test -- --run && npm run build
cd .. && GOCACHE=.cache/go-build go build -trimpath -o build/mailsendbox ./cmd/server
```

Expected: all tests and builds PASS.

- [ ] **Step 5: Inspect desktop and mobile layouts**

Run the production-like application with test dependencies and inspect login, trial user, formal user with capacity, and admin views at approximately 1440×900 and 390×844. Verify no horizontal overflow, clipped controls, exposed passwords by default, or inaccessible form actions.

- [ ] **Step 6: Run final repository checks**

Run:

```bash
git diff --check
git status --short
git log --oneline --decorate -8
```

Expected: no whitespace errors; only intended tracked changes exist before the final commit.

- [ ] **Step 7: Commit verification fixes if needed**

If verification required changes:

```bash
git add <only-files-changed-for-verification>
git commit -m "fix: complete deprecated implementation cleanup"
```

If no fixes were needed, do not create an empty commit.

