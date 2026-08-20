# 小型清理与文档同步实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 用纯重构和文档修正完成四类小优化，行为不变：标准库 `slices` 替换手写 helper、试用配额魔法数字命名常量、`BatchQuota` 去掉只读事务、同步三处文档。

**Architecture:** 均为现有文件内的小改动；store 层新增一个非事务 `ListRedemptions` 方法并与事务版共享扫描逻辑；文档修正以代码和测试为唯一事实来源。

**Tech Stack:** Go 1.24（`slices` 标准库）、libSQL、Markdown 文档。

## Global Constraints

- 行为不变：除文档外不得改变任何对外语义（协议、配额数值、错误类型）。
- Go 版本下限 1.24，可使用 `slices` 标准库。
- 试用配额数值保持 5 封/小时、20 封/生命周期（现有测试断言）。
- 所有改动必须通过 `go test ./...`、`go vet ./...`、`gofmt -l`（无输出）、`git diff --check`。

---

### Task 1: 用 slices 标准库替换手写 helper

**Files:**
- Modify: `internal/store/libsql/mail_store.go`（imports、`applyFlagsOperation`、expunge 处；删除 `appendUnique`/`containsString`）

- [ ] **Step 1:** 在 `mail_store.go` import 中加入 `"slices"`。
- [ ] **Step 2:** `applyFlagsOperation` 保持完全相同的语义（SetFlags 仍去重）：

```go
func applyFlagsOperation(current string, op imap.FlagsOp, flags []string) string {
	existing := strings.Fields(current)
	switch op {
	case imap.SetFlags:
		existing = nil
		for _, flag := range flags {
			if !slices.Contains(existing, flag) {
				existing = append(existing, flag)
			}
		}
	case imap.AddFlags:
		for _, flag := range flags {
			if !slices.Contains(existing, flag) {
				existing = append(existing, flag)
			}
		}
	case imap.RemoveFlags:
		filtered := existing[:0]
		for _, flag := range existing {
			if !slices.Contains(flags, flag) {
				filtered = append(filtered, flag)
			}
		}
		existing = filtered
	}
	return strings.Join(existing, " ")
}
```

- [ ] **Step 3:** expunge 处 `containsString(strings.Fields(flags), "\\Deleted")` 改为 `slices.Contains(strings.Fields(flags), "\\Deleted")`。
- [ ] **Step 4:** 删除 `appendUnique` 与 `containsString` 两个函数。
- [ ] **Step 5:** 验证：

```sh
GOCACHE=/tmp/mailsendbox-cleanup-go-build go test ./internal/store/libsql/ -run 'TestUpdateMailboxMessageFlagsAppliesOperations|TestExpungeMailboxMessagesRemovesDeletedMessagesAndOrphans' -count=1
```

预期：PASS。

### Task 2: 试用配额常量

**Files:**
- Modify: `internal/mail/service.go`

- [ ] **Step 1:** 在 `internal/mail/service.go` 顶部加常量（放在错误变量附近）：

```go
const (
	// trialHourlyLimit and trialLifetimeLimit are the fixed SMTP delivery
	// quotas for trial batches: per-mailbox hourly and whole-batch lifetime.
	trialHourlyLimit   = 5
	trialLifetimeLimit = 20
)
```

- [ ] **Step 2:** `quotaPlan` 中 `[]int64{5, 20}` 改为 `[]int64{trialHourlyLimit, trialLifetimeLimit}`。
- [ ] **Step 3:** 验证：

```sh
GOCACHE=/tmp/mailsendbox-cleanup-go-build go test ./internal/mail/ -count=1
```

预期：PASS（`TestDeliverReservesTrialQuotaPerRecipient` 仍断言 `[5 20]`）。

### Task 3: BatchQuota 去掉只读事务 + 特征测试

**Files:**
- Modify: `internal/store/libsql/capacity_store.go`（新增 `Store.ListRedemptions` + 共享 `scanUnitRedemptions`）
- Modify: `internal/store/libsql/mail_store.go`（`BatchQuota` 改用 `s.ListRedemptions`）
- Test: `internal/store/libsql/quota_reconcile_test.go`（新增 `TestBatchQuotaAggregatesMailboxAndSendingUnits`）

- [ ] **Step 1:** 先写特征测试（当前代码应能通过，保护后续重构）。插入 formal batch、3 个邮箱（2 个未过期 + 1 个已过期）、2 组 redemptions（mailbox 组 units=2、sending 组 units=1，窗口覆盖当天），断言：
  - `Kind == domain.BatchFormal`
  - `MailboxCount == 2`（只统计未过期邮箱）
  - `MailboxUnits == 3`（基础 1 + 组 2）
  - `SendingUnits == 1`

```go
func TestBatchQuotaAggregatesMailboxAndSendingUnits(t *testing.T) {
	db := openTestStore(t)
	now := time.Date(2026, time.August, 2, 10, 0, 0, 0, time.UTC)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchFormal)
	insertProtocolMailbox(t, db, "mailbox-1", "batch-1", "one@mail.test", now.Add(-time.Hour))
	insertProtocolMailbox(t, db, "mailbox-2", "batch-1", "two@mail.test", now.Add(-time.Hour))
	insertProtocolMailbox(t, db, "mailbox-expired", "batch-1", "expired@mail.test", now.Add(-48*time.Hour))
	for _, mailbox := range []struct {
		id        string
		expiresAt time.Time
	}{
		{"mailbox-1", now.Add(48 * time.Hour)},
		{"mailbox-2", now.Add(48 * time.Hour)},
		{"mailbox-expired", now.Add(-time.Hour)},
	} {
		if err := db.exec(context.Background(), `
			UPDATE mailboxes SET expires_at = ? WHERE id = ?
		`, unixNano(mailbox.expiresAt), mailbox.id); err != nil {
			t.Fatal(err)
		}
	}
	today := "2026-08-02"
	tomorrow := "2026-08-03"
	for _, code := range []string{"code-m", "code-s"} {
		if err := db.exec(context.Background(), `
			INSERT INTO activation_codes (id, code_hash, kind, created_at)
			VALUES (?, x'01', 'unit', ?)
		`, code, unixNano(now)); err != nil {
			t.Fatal(err)
		}
	}
	for _, redemption := range []domain.UnitRedemption{
		{CodeID: "code-m", UserID: user.ID, BatchID: "batch-1", Purpose: domain.UnitPurposeMailbox,
			RedemptionGroup: "group-m", StartDate: &today, EndDate: &tomorrow, Units: 2, RedeemedAt: now},
		{CodeID: "code-s", UserID: user.ID, BatchID: "batch-1", Purpose: domain.UnitPurposeSending,
			RedemptionGroup: "group-s", StartDate: &today, EndDate: &tomorrow, Units: 1, RedeemedAt: now},
	} {
		if err := db.exec(context.Background(), `
			INSERT INTO unit_redemptions (code_id, user_id, batch_id, purpose, redemption_group, start_date, end_date, units, redeemed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, redemption.CodeID, redemption.UserID, redemption.BatchID, redemption.Purpose,
			redemption.RedemptionGroup, *redemption.StartDate, *redemption.EndDate, redemption.Units, unixNano(redemption.RedeemedAt)); err != nil {
			t.Fatal(err)
		}
	}

	quota, err := db.BatchQuota(context.Background(), "batch-1", now)
	if err != nil {
		t.Fatal(err)
	}
	if quota.Kind != domain.BatchFormal || quota.MailboxCount != 2 ||
		quota.MailboxUnits != 3 || quota.SendingUnits != 1 {
		t.Fatalf("BatchQuota = kind=%s mailboxes=%d units=%d/%d, want formal/2/3/1",
			quota.Kind, quota.MailboxCount, quota.MailboxUnits, quota.SendingUnits)
	}
}
```

- [ ] **Step 2:** 跑该测试确认通过（特征测试，保护重构）：

```sh
GOCACHE=/tmp/mailsendbox-cleanup-go-build go test ./internal/store/libsql/ -run TestBatchQuotaAggregatesMailboxAndSendingUnits -count=1
```

- [ ] **Step 3:** 在 `capacity_store.go` 提取共享扫描函数并把 `transaction.ListRedemptions` 改为调用它：

```go
func scanUnitRedemptions(rows *sql.Rows) ([]domain.UnitRedemption, error) {
	redemptions := make([]domain.UnitRedemption, 0)
	for rows.Next() {
		var redemption domain.UnitRedemption
		var startDate, endDate string
		var redeemedAt int64
		if err := rows.Scan(&redemption.CodeID, &redemption.UserID, &redemption.BatchID,
			&redemption.Purpose, &redemption.RedemptionGroup, &startDate, &endDate,
			&redemption.Units, &redeemedAt); err != nil {
			return nil, fmt.Errorf("scan unit redemption: %w", err)
		}
		redemption.StartDate = &startDate
		redemption.EndDate = &endDate
		redemption.RedeemedAt = fromUnixNano(redeemedAt)
		redemptions = append(redemptions, redemption)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate unit redemptions: %w", err)
	}
	return redemptions, nil
}
```

- [ ] **Step 4:** 新增非事务方法（同一文件）：

```go
func (s *Store) ListRedemptions(ctx context.Context, batchID string) ([]domain.UnitRedemption, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT code_id, user_id, batch_id, purpose, redemption_group, start_date, end_date, units, redeemed_at
		FROM unit_redemptions WHERE batch_id = ? ORDER BY redeemed_at, code_id
	`, batchID)
	if err != nil {
		return nil, fmt.Errorf("list unit redemptions: %w", err)
	}
	defer rows.Close()
	return scanUnitRedemptions(rows)
}
```

- [ ] **Step 5:** `mail_store.go` 的 `BatchQuota` 把 `s.WithTx(...)` 包 redemptions 读的部分替换为：

```go
redemptions, err := s.ListRedemptions(ctx, batchID)
if err != nil {
	return mailservice.BatchQuota{}, fmt.Errorf("load batch quota redemptions: %w", err)
}
today := shanghai.Date(now)
quota.MailboxUnits = 1 + activeUnits(redemptions, today, domain.UnitPurposeMailbox)
quota.SendingUnits = activeUnits(redemptions, today, domain.UnitPurposeSending)
```

- [ ] **Step 6:** 验证全量 libsql 与 mail 包：

```sh
GOCACHE=/tmp/mailsendbox-cleanup-go-build go test ./internal/store/libsql/ ./internal/mail/ -count=1
```

预期：PASS。

### Task 4: 文档同步

**Files:**
- Modify: `docs/operations.md`（第 159 行附近 sending 层数表述）
- Modify: `docs/superpowers/specs/2026-08-18-store-imap-optimization-design.md`（顶部加已实现状态）
- Modify: `README.md`（代码分层一句补 store 拆分）
- Create: 本计划文件（已随本任务提交）

- [ ] **Step 1:** `docs/operations.md` 第 159 行附近：

原文：`Sending capacity may add at most three layers per covered date.`

改为：

```text
Sending capacity may add at most two layers per covered date (the
`MAX_SENDING_MULTIPLIER` cap minus one; default 3 gives a maximum 3x total
multiplier).
```

- [ ] **Step 2:** `docs/superpowers/specs/2026-08-18-store-imap-optimization-design.md` 标题下加：

```markdown
> 状态：已实现（2026-08-18，提交 `b8f44fa`、`d6a0ba8`）。
```

- [ ] **Step 3:** `README.md` 分层行改为：

```text
代码分层：`internal/service`（业务）、`internal/store/libsql`（持久化，
按 mail/user/batch/audit/capacity 域分文件）、`internal/httpapi`（Web API）、
`internal/protocol/*`（SMTP/IMAP 适配）。
```

### Task 5: 全量验证与提交

- [ ] **Step 1:** `gofmt -l internal && go vet ./...` 无输出、通过。
- [ ] **Step 2:** 沙箱外全量测试：

```sh
GOCACHE=/tmp/mailsendbox-cleanup-go-build go test ./... -count=1
```

预期：全部 ok（interop 需要可监听端口）。
- [ ] **Step 3:** `git diff --check` 无输出。
- [ ] **Step 4:** 提交（代码与测试一个 commit，文档与计划一个 commit）：

```sh
git add internal/mail/service.go internal/store/libsql/mail_store.go internal/store/libsql/capacity_store.go internal/store/libsql/quota_reconcile_test.go
git commit -m "refactor: use stdlib slices, name trial quota constants, drop read-only tx in BatchQuota"

git add docs/operations.md docs/superpowers/specs/2026-08-18-store-imap-optimization-design.md docs/superpowers/plans/2026-08-20-small-cleanup-docs-sync.md README.md
git commit -m "docs: correct sending-layer cap wording, mark store/IMAP optimization implemented"
```

- [ ] **Step 5:** 推送 `origin/master` 并报告。
