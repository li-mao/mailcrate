# 按“单元 × 天”计价的容量兑换实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 把正式版容量兑换改为“1 码 = 1 单元 × 1 天”的租用模型：兑换窗口从当天开始连续 N 天，邮箱按天存在、到期清理，批次到期由兑换窗口决定，发件额度按“每邮箱每小时 15×倍率、每 5 邮箱单元每天 100×倍率”计算（倍率最多 3 倍），并在兑换前实时预览应用后变化。

**Architecture:** 后端在 store 层新增 migration 011（`mailboxes.expires_at`、`unit_redemptions` 增加兑换组/窗口/单元列），service 层重写兑换与批次视图（按天聚合 redemptions 计算并发单元与每日额度），mail 层配额扣减改为读取生效单元数与可调配额策略（`domain.QuotaPolicy`）。前端把两个兑换表单合并为一个（天数 + 邮箱单元 + 发件单元 + 兑换码），`capacity/form.ts` 重写为纯函数预览。

**Tech Stack:** Go 1.x（net/http、libsql/SQLite、argon2id）、Vue 3 + TypeScript + Vite + Vitest、Redis（配额计数器）。

## Global Constraints

- 上海时区（Asia/Shanghai）为业务日期基准；窗口结束 = 兑换当天零点 + `days` 天（兑换 2 天 = 今天、明天，第 3 天零点失效）。
- 兑换永远从当天开始，不允许选择开始日期或跳日期。
- 码数 =（新增邮箱单元 + 新增发件单元）× 天数；1 码 = 1 单元 × 1 天。
- 上限：窗口内任一天并发邮箱单元 ≤ 99、邮箱数 ≤ 500；当天生效发件单元 ≤ `MaxSendingMultiplier - 1`（默认 2）。
- 批次总生命周期 ≤ 30 天（自批次创建起）；无兑换的正式批次保持 7 天窗口；一旦有兑换，批次到期 = 所有兑换窗口结束的最大值（可缩短免费期）。
- 可调配置（环境变量，默认值）：`MAILBOX_HOURLY_BASE=15`、`MAILBOX_DAILY_UNIT_BASE=100`、`MAX_SENDING_MULTIPLIER=3`。
- 每小时上限 = 基础 × 倍率（不做单邮箱每天约束）；每天上限 = 每单元基础 × 当天生效邮箱单元 × 倍率。
- 每张被消耗的兑换码在 `unit_redemptions` 落一行；同一兑换动作共享 `redemption_group`，行数 = 组单元数 × 天数。
- 测试命令（Go）：`GOCACHE=/home/limao/workspace/mailsendbox/.cache/go-build go test ./... -count=1`；Web：`cd web && npm test -- --run`。
- 每个任务必须 TDD（先写失败测试 → 确认失败 → 实现 → 确认通过 → 提交），提交信息用英文 `feat:`/`refactor:`/`test:` 前缀。

---

## File Structure

- `internal/domain/model.go`：新增 `QuotaPolicy`；`UnitRedemption` 增加 `RedemptionGroup/StartDate/EndDate/Units`；`Mailbox` 增加 `ExpiresAt`。
- `internal/config/config.go`：新增三个可调配置项与校验。
- `internal/store/store.go`：`Tx` 接口新增 `InsertUnitRedemption/ListRedemptions/UpdateBatchExpiry`，移除旧兑换方法；`Repository` 接口（`internal/mail`）签名调整。
- `internal/store/libsql/migrate.go` + `migrations/011_unit_day_capacity.sql`：注册新迁移。
- `internal/store/libsql/store.go`：新方法实现、`LookupMailbox` 到期过滤、`BatchQuota` 按天聚合、`CleanupExpiredMailboxes`。
- `internal/mail/service.go`：`NewService` 接收 `domain.QuotaPolicy`；`quotaPlan` 新公式；`BatchQuota` 增加生效单元字段。
- `internal/service/capacity.go`：`CapacityRequest` 改为 `{Days, MailboxUnits, SendingUnits, Codes}`，新校验与按天并发检查，写入兑换组，重算批次到期。
- `internal/service/batch.go`：`batchView` 改为基于 redemptions 生成逐日额度；`DailyQuotaView` 字段更新。
- `internal/service/code.go`：`NewCodeService` 接收 policy；调用新 `batchView`。
- `internal/application/application.go`：构造 `domain.QuotaPolicy` 并注入各服务。
- `internal/httpapi/capacity_handler.go`：新请求体解析。
- `web/src/domain/batch.ts`：`DailyQuotaView`/`CapacitySummary` 类型更新。
- `web/src/capacity/form.ts` + `form.spec.ts`：`capacityQuote` 重写。
- `web/src/components/CapacityManager.vue` + `CapacityManager.spec.ts`：统一表单 + 预览 + 到期提示。
- `web/src/test/fixtures.ts`：formalBatch 每日数据新字段。
- `.env.example`：新增三个配置项注释。

---

### Task 1: 可调配额策略（domain + config）

**Files:**
- Modify: `internal/domain/model.go`
- Modify: `internal/config/config.go`
- Modify: `internal/config/config_test.go`
- Modify: `.env.example`

**Interfaces:**
- Produces: `domain.QuotaPolicy{ MailboxHourlyBase, MailboxDailyUnitBase, MaxSendingMultiplier int }`；
  `config.Config` 新增同名字段（`MailboxHourlyBase`、`MailboxDailyUnitBase`、`MaxSendingMultiplier`）。

- [ ] **Step 1: 写失败测试（config 读取与校验）**

在 `internal/config/config_test.go` 追加：

```go
func TestLoadReadsQuotaPolicy(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("MAILBOX_HOURLY_BASE", "30")
	t.Setenv("MAILBOX_DAILY_UNIT_BASE", "200")
	t.Setenv("MAX_SENDING_MULTIPLIER", "5")
	config, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if config.MailboxHourlyBase != 30 || config.MailboxDailyUnitBase != 200 || config.MaxSendingMultiplier != 5 {
		t.Fatalf("quota policy = %d/%d/%d", config.MailboxHourlyBase, config.MailboxDailyUnitBase, config.MaxSendingMultiplier)
	}
}

func TestLoadDefaultsQuotaPolicy(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	config, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if config.MailboxHourlyBase != 15 || config.MailboxDailyUnitBase != 100 || config.MaxSendingMultiplier != 3 {
		t.Fatalf("default quota policy = %d/%d/%d", config.MailboxHourlyBase, config.MailboxDailyUnitBase, config.MaxSendingMultiplier)
	}
}
```

- [ ] **Step 2: 运行确认失败**

Run: `GOCACHE=/home/limao/workspace/mailsendbox/.cache/go-build go test ./internal/config -count=1`
Expected: FAIL（字段不存在）。

- [ ] **Step 3: 实现**

`internal/domain/model.go` 追加：

```go
// QuotaPolicy carries the performance-tunable sending limits. Values must be
// positive; MaxSendingMultiplier caps the daily/hourly multiplier (1 + units).
type QuotaPolicy struct {
	MailboxHourlyBase    int
	MailboxDailyUnitBase int
	MaxSendingMultiplier int
}
```

`internal/config/config.go` 的 `Config` 结构体与 `Load()` 初始化追加：

```go
MailboxHourlyBase:    envIntOr("MAILBOX_HOURLY_BASE", 15),
MailboxDailyUnitBase: envIntOr("MAILBOX_DAILY_UNIT_BASE", 100),
MaxSendingMultiplier: envIntOr("MAX_SENDING_MULTIPLIER", 3),
```

在 `Load()` 的 `validateAppEnv` 之后、development 提前返回之前加校验（development 也校验）：

```go
if config.MailboxHourlyBase < 1 || config.MailboxDailyUnitBase < 1 || config.MaxSendingMultiplier < 1 {
	return Config{}, fmt.Errorf("MAILBOX_HOURLY_BASE, MAILBOX_DAILY_UNIT_BASE, MAX_SENDING_MULTIPLIER must be positive")
}
```

`.env.example` 在“连接上限”段后追加：

```text
# --- 发件额度（性能可调；倍率上限 = 发件单元上限 + 1）---
MAILBOX_HOURLY_BASE=<single-mailbox-hourly-base>      # 默认 15
MAILBOX_DAILY_UNIT_BASE=<daily-base-per-5-mailbox>    # 默认 100
MAX_SENDING_MULTIPLIER=<max-multiplier>               # 默认 3
```

- [ ] **Step 4: 运行确认通过**

Run: `GOCACHE=/home/limao/workspace/mailsendbox/.cache/go-build go test ./internal/config ./internal/domain -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/domain/model.go internal/config/config.go internal/config/config_test.go .env.example
git commit -m "feat: add tunable quota policy configuration"
```

---

### Task 2: 迁移 011 与 store 新类型

**Files:**
- Create: `internal/store/libsql/migrations/011_unit_day_capacity.sql`
- Modify: `internal/store/libsql/migrate.go`
- Modify: `internal/domain/model.go`
- Modify: `internal/store/store.go`
- Modify: `internal/store/libsql/store.go`
- Modify: `internal/store/libsql/store_test.go`

**Interfaces:**
- Consumes: `domain.UnitRedemption` 新字段、`domain.Mailbox.ExpiresAt`。
- Produces:
  - `store.Tx` 新增 `InsertUnitRedemption(context.Context, domain.UnitRedemption) error`、
    `ListRedemptions(context.Context, string) ([]domain.UnitRedemption, error)`、
    `UpdateBatchExpiry(context.Context, string, time.Time) error`；
  - `InsertMailbox` 写入 `expires_at`；`LookupMailbox` 增加 `m.expires_at > now` 条件。

- [ ] **Step 1: 写迁移文件**

`internal/store/libsql/migrations/011_unit_day_capacity.sql`：

```sql
-- Unit-day capacity rental: mailboxes and redemption windows carry explicit
-- expiry so redeemed capacity is rented per calendar day.
ALTER TABLE mailboxes ADD COLUMN expires_at INTEGER NOT NULL DEFAULT 0;

ALTER TABLE unit_redemptions ADD COLUMN redemption_group TEXT NOT NULL DEFAULT '';
ALTER TABLE unit_redemptions ADD COLUMN start_date TEXT NOT NULL DEFAULT '';
ALTER TABLE unit_redemptions ADD COLUMN end_date TEXT NOT NULL DEFAULT '';
ALTER TABLE unit_redemptions ADD COLUMN units INTEGER NOT NULL DEFAULT 1;

UPDATE mailboxes SET expires_at = (SELECT b.expires_at FROM batches b WHERE b.id = mailboxes.batch_id);
UPDATE unit_redemptions SET redemption_group = 'legacy:' || rowid,
  start_date = COALESCE(target_date, ''),
  end_date = COALESCE(target_date, '');
```

`internal/store/libsql/migrate.go`：新增常量 `const unitDayCapacityMigrationVersion = "011_unit_day_capacity"`、`//go:embed migrations/011_unit_day_capacity.sql` 变量，并追加到 `migrations` 切片。

- [ ] **Step 2: 写失败测试（store）**

在 `internal/store/libsql/store_test.go` 追加：

```go
func TestInsertAndListRedemptions(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchFormal)
	if err := db.exec(context.Background(), `
		INSERT INTO activation_codes (id, code_hash, kind, disabled, created_at, redeemed_by_user_id, redeemed_at)
		VALUES ('code-1', x'01', 'unit', 0, ?, ?, ?)
	`, time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC), user.ID,
		time.Date(2026, time.July, 26, 1, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	start := "2026-08-10"
	end := "2026-08-12"
	group := "group-1"
	redemption := domain.UnitRedemption{
		CodeID: "code-1", UserID: user.ID, BatchID: "batch-1",
		Purpose: domain.UnitPurposeSending, RedemptionGroup: group,
		StartDate: &start, EndDate: &end, Units: 1, RedeemedAt: time.Date(2026, time.July, 26, 1, 0, 0, 0, time.UTC),
	}
	err := db.WithTx(context.Background(), func(tx store.Tx) error {
		return tx.InsertUnitRedemption(context.Background(), redemption)
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []domain.UnitRedemption
	err = db.WithTx(context.Background(), func(tx store.Tx) error {
		var listErr error
		got, listErr = tx.ListRedemptions(context.Background(), "batch-1")
		return listErr
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].RedemptionGroup != group || got[0].Units != 1 {
		t.Fatalf("redemptions = %#v", got)
	}
}

func TestLookupMailboxRejectsExpiredMailbox(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchFormal)
	createdAt := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		id        string
		address   string
		expiresAt time.Time
	}{
		{"mailbox-expired", "expired@mail.test", time.Date(2026, time.July, 26, 10, 0, 0, 0, time.UTC)},
		{"mailbox-live", "live@mail.test", time.Date(2026, time.July, 26, 20, 0, 0, 0, time.UTC)},
	} {
		if err := db.exec(context.Background(), `
			INSERT INTO mailboxes (id, batch_id, local_part, address, password_hash, created_at, expires_at)
			VALUES (?, 'batch-1', ?, ?, 'hash', ?, ?)
		`, row.id, row.id, row.address, createdAt, row.expiresAt); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, time.July, 26, 12, 0, 0, 0, time.UTC)
	if _, err := db.LookupMailbox(context.Background(), "live@mail.test", now); err != nil {
		t.Fatalf("live mailbox lookup = %v", err)
	}
	if _, err := db.LookupMailbox(context.Background(), "expired@mail.test", now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expired mailbox lookup = %v, want ErrNotFound", err)
	}
}
```

- [ ] **Step 3: 运行确认失败**

Run: `GOCACHE=/home/limao/workspace/mailsendbox/.cache/go-build go test ./internal/store/libsql -count=1`
Expected: FAIL（编译错误：`InsertUnitRedemption`/`ListRedemptions` 不存在；`expires_at` 列缺失）。

- [ ] **Step 4: 实现 store 层**

`internal/domain/model.go`：

```go
type UnitRedemption struct {
	CodeID          string
	UserID          string
	BatchID         string
	Purpose         UnitPurpose
	RedemptionGroup string
	StartDate       *string
	EndDate         *string
	Units           int
	RedeemedAt      time.Time
}
```

`Mailbox` 增加 `ExpiresAt time.Time`。

`internal/store/store.go` 的 `Tx` 接口：新增三个方法；保留旧方法到 Task 3 再移除（避免本任务破坏编译）。

`internal/store/libsql/store.go`：

- `InsertMailbox` 的 INSERT 增加 `expires_at` 列（`unixNano(mailbox.ExpiresAt)`）。
- `LookupMailbox` 查询增加 `AND m.expires_at > ?`（参数 `unixNano(now)`）。
- 新增：

```go
func (t transaction) InsertUnitRedemption(ctx context.Context, redemption domain.UnitRedemption) error {
	if redemption.RedemptionGroup == "" || redemption.Units < 1 ||
		redemption.StartDate == nil || redemption.EndDate == nil || !canonicalTargetDate(redemption.StartDate) || !canonicalTargetDate(redemption.EndDate) {
		return store.ErrConflict
	}
	targetDate := optionalString(redemption.StartDate)
	if redemption.Purpose == domain.UnitPurposeMailbox {
		targetDate = nil
	}
	result, err := t.tx.ExecContext(ctx, `
		INSERT INTO unit_redemptions (code_id, user_id, batch_id, purpose, target_date, redemption_group, start_date, end_date, units, redeemed_at)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?
		FROM activation_codes
		WHERE id = ? AND kind = 'unit' AND redeemed_by_user_id = ? AND redeemed_at IS NOT NULL
	`, redemption.CodeID, redemption.UserID, redemption.BatchID, redemption.Purpose,
		targetDate, redemption.RedemptionGroup, *redemption.StartDate, *redemption.EndDate,
		redemption.Units, unixNano(redemption.RedeemedAt),
		redemption.CodeID, redemption.UserID)
	if err != nil {
		return fmt.Errorf("insert unit redemption: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read insert unit redemption result: %w", err)
	}
	if changed == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (t transaction) ListRedemptions(ctx context.Context, batchID string) ([]domain.UnitRedemption, error) {
	rows, err := t.tx.QueryContext(ctx, `
		SELECT code_id, user_id, batch_id, purpose, redemption_group, start_date, end_date, units, redeemed_at
		FROM unit_redemptions WHERE batch_id = ? ORDER BY redeemed_at, code_id
	`, batchID)
	if err != nil {
		return nil, fmt.Errorf("list unit redemptions: %w", err)
	}
	defer rows.Close()
	redemptions := make([]domain.UnitRedemption, 0)
	for rows.Next() {
		var redemption domain.UnitRedemption
		var startDate, endDate string
		if err := rows.Scan(&redemption.CodeID, &redemption.UserID, &redemption.BatchID,
			&redemption.Purpose, &redemption.RedemptionGroup, &startDate, &endDate,
			&redemption.Units, &redemption.RedeemedAt); err != nil {
			return nil, fmt.Errorf("scan unit redemption: %w", err)
		}
		redemption.StartDate = &startDate
		redemption.EndDate = &endDate
		redemption.RedeemedAt = fromUnixNano(redemption.RedeemedAt)
		redemptions = append(redemptions, redemption)
	}
	return redemptions, rows.Err()
}

func (t transaction) UpdateBatchExpiry(ctx context.Context, batchID string, expiresAt time.Time) error {
	result, err := t.tx.ExecContext(ctx, `
		UPDATE batches SET expires_at = ? WHERE id = ? AND cleaned_at IS NULL
	`, unixNano(expiresAt), batchID)
	if err != nil {
		return fmt.Errorf("update batch expiry: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read update batch expiry result: %w", err)
	}
	if changed == 0 {
		return store.ErrNotFound
	}
	return nil
}
```

- [ ] **Step 5: 运行确认通过**

Run: `GOCACHE=/home/limao/workspace/mailsendbox/.cache/go-build go test ./internal/store/... ./internal/domain -count=1`
Expected: PASS。

- [ ] **Step 6: 提交**

```bash
git add internal/store/libsql/migrations/011_unit_day_capacity.sql internal/store/libsql/migrate.go internal/domain/model.go internal/store/store.go internal/store/libsql/store.go internal/store/libsql/store_test.go
git commit -m "feat: add unit-day capacity schema and redemption window storage"
```

---

### Task 3: 兑换服务新模型（capacity + httpapi）

**Files:**
- Modify: `internal/service/capacity.go`
- Modify: `internal/service/capacity_test.go`
- Modify: `internal/httpapi/capacity_handler.go`
- Modify: `internal/httpapi/capacity_handler_test.go`
- Modify: `internal/httpapi/code_handler_test.go`（harness 构造 `NewCapacityService`）
- Modify: `internal/application/application.go`（构造 policy 并传入）
- Modify: `internal/store/store.go`、`internal/store/libsql/store.go`（移除旧兑换方法
  `CountMailboxUnits`/`SendingLayers`/`InsertMailboxUnitRedemption`/`InsertSendingRedemption`，
  以及 `internal/service` 中对应的旧调用；相关旧测试同步删除/改写）

**Interfaces:**
- Consumes: `domain.QuotaPolicy`、`store.Tx.InsertUnitRedemption/ListRedemptions/UpdateBatchExpiry`。
- Produces: `service.CapacityRequest{ Days, MailboxUnits, SendingUnits int; Codes []string }`；
  `service.NewCapacityService(store, clock, mailDomain, pepper string, policy domain.QuotaPolicy, protocol ProtocolConfig, preparers ...MailboxPreparer)`；
  常量 `maxRentalDays = 30`。

- [ ] **Step 1: 写失败测试（码数公式与校验）**

`internal/service/capacity_test.go` 追加：

```go
func TestValidateRequestUnitDayFormula(t *testing.T) {
	harness := newCapacityServiceHarness(t, time.Date(2026, time.July, 30, 15, 0, 0, 0, time.UTC))
	service, err := NewCapacityService(harness.database, harness.clock, "mail.test", testActivationPepper,
		domain.QuotaPolicy{MailboxHourlyBase: 15, MailboxDailyUnitBase: 100, MaxSendingMultiplier: 3},
		testProtocolConfig)
	if err != nil {
		t.Fatal(err)
	}
	err := service.validateRequest(CapacityRequest{Days: 2, MailboxUnits: 1, SendingUnits: 1, Codes: []string{"A", "B", "C", "D"}})
	if err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
	for _, request := range []CapacityRequest{
		{Days: 2, MailboxUnits: 1, SendingUnits: 1, Codes: []string{"A", "B", "C"}}, // 码数不足
		{Days: 0, MailboxUnits: 1, SendingUnits: 0, Codes: []string{"A"}},
		{Days: 31, MailboxUnits: 1, SendingUnits: 0, Codes: append([]string{"A"}, make([]string, 30)...)},
		{Days: 1, MailboxUnits: 0, SendingUnits: 0, Codes: nil},
		{Days: 1, MailboxUnits: 0, SendingUnits: 3, Codes: []string{"A", "B", "C"}}, // 超过倍率上限-1（默认 2）
	} {
		if err := service.validateRequest(request); err == nil {
			t.Fatalf("invalid request accepted: %#v", request)
		}
	}
}
```

- [ ] **Step 2: 运行确认失败**

Run: `GOCACHE=/home/limao/workspace/mailsendbox/.cache/go-build go test ./internal/service -run TestValidateRequestUnitDayFormula -count=1`
Expected: FAIL（`validateRequest` 签名/字段不符或校验不通过）。

- [ ] **Step 3: 实现 capacity 服务**

`internal/service/capacity.go` 改动要点：

```go
const maxRentalDays = 30

type CapacityRequest struct {
	Days         int
	MailboxUnits int
	SendingUnits int
	Codes        []string
}
```

`CapacityService` 增加 `policy domain.QuotaPolicy` 字段；`NewCapacityService` 增加 `policy domain.QuotaPolicy` 参数并保存。

`validateRequest`：

```go
func (s *CapacityService) validateRequest(request CapacityRequest) ([]string, [][]byte, error) {
	maxSendingUnits := s.policy.MaxSendingMultiplier - 1
	if request.Days < 1 || request.Days > maxRentalDays ||
		request.MailboxUnits < 0 || request.SendingUnits < 0 ||
		request.MailboxUnits+request.SendingUnits == 0 ||
		request.SendingUnits > maxSendingUnits ||
		len(request.Codes) != (request.MailboxUnits+request.SendingUnits)*request.Days {
		return nil, nil, ErrCapacityRequestInvalid
	}
	canonicalCodes := make([]string, 0, len(request.Codes))
	hashes := make([][]byte, 0, len(request.Codes))
	seen := make(map[string]struct{}, len(request.Codes))
	for _, plain := range request.Codes {
		canonical, ok := canonicalActivationCode(plain)
		if !ok {
			return nil, nil, ErrCapacityRequestInvalid
		}
		if _, duplicate := seen[canonical]; duplicate {
			return nil, nil, ErrCapacityRequestInvalid
		}
		seen[canonical] = struct{}{}
		canonicalCodes = append(canonicalCodes, canonical)
		hashes = append(hashes, s.digest(canonical))
	}
	return canonicalCodes, hashes, nil
}
```

新增窗口与并发校验（`preflight`/`Redeem` 内事务前调用；事务内也保留二次校验）：

```go
func windowDates(now time.Time, days int) ([]ShanghaiDate, error) {
	today, err := parseShanghaiDate(string(shanghaiDate(now)))
	if err != nil {
		return nil, err
	}
	dates := make([]ShanghaiDate, days)
	for index := range dates {
		dates[index] = shanghaiDate(today.AddDate(0, 0, index))
	}
	return dates, nil
}

func windowEnd(now time.Time, days int) (time.Time, error) {
	start, err := parseShanghaiDate(string(shanghaiDate(now)))
	if err != nil {
		return time.Time{}, err
	}
	return start.AddDate(0, 0, days).UTC(), nil
}
```

按天聚合（供并发校验与后续 Task 4 复用，放在本文件）：

```go
// perDayUnits returns, for each date, the active mailbox units (base 1 plus
// redeemed mailbox groups) and sending units (redeemed sending groups).
func perDayUnits(redemptions []domain.UnitRedemption, dates []ShanghaiDate) (map[ShanghaiDate]int, map[ShanghaiDate]int) {
	mailboxUnits := make(map[ShanghaiDate]int, len(dates))
	sendingUnits := make(map[ShanghaiDate]int, len(dates))
	for _, date := range dates {
		mailboxUnits[date] = 1
	}
	covering := func(group string, purpose domain.UnitPurpose, start, end *string, units int) {
		if units < 1 || start == nil || end == nil {
			return
		}
		startDate, err1 := parseShanghaiDate(*start)
		endDate, err2 := parseShanghaiDate(*end)
		if err1 != nil || err2 != nil {
			return
		}
		for date, _ := range mailboxUnits {
			day, err := parseShanghaiDate(string(date))
			if err != nil {
				continue
			}
			// 窗口覆盖 [start, end)：day >= start && day < end
			if !day.Before(startDate) && day.Before(endDate) {
				if purpose == domain.UnitPurposeMailbox {
					mailboxUnits[date] += units
				} else {
					sendingUnits[date] += units
				}
			}
		}
	}
	seen := make(map[string]bool)
	for _, redemption := range redemptions {
		if seen[redemption.RedemptionGroup] {
			continue
		}
		seen[redemption.RedemptionGroup] = true
		covering(redemption.RedemptionGroup, redemption.Purpose, redemption.StartDate, redemption.EndDate, redemption.Units)
	}
	return mailboxUnits, sendingUnits
}
```

`Redeem` 主流程改动（保留原子事务）：

1. `now := s.clock.Now().UTC()`；`dates, _ := windowDates(now, request.Days)`；`end, _ := windowEnd(now, request.Days)`。
2. 事务内：锁定用户与活跃正式批次；`ListRedemptions` 载入现有；`perDayUnits` 叠加本次窗口内并发（校验 `mailboxUnits ≤ maxMailboxUnits`、`mailboxUnits*5 ≤ maxMailboxes`、`sendingUnits ≤ s.policy.MaxSendingMultiplier-1`）；计算 `newExpiry = max(现有 redemptions 的 end 时间, end)`（无现有兑换时 `= end`）；校验 `newExpiry` 不晚于 `batch.CreatedAt.Add(30 * 24 * time.Hour)`。
3. `ConsumeUnitCodes(ctx, hashes, userID, now)`；生成 `redemptionGroup = randomUUID()`（mailbox 组）与第二个 group（sending 组，若 `SendingUnits > 0`）。
4. 邮箱：`prepareMailboxes(ctx, request.MailboxUnits*formalMailboxCount, now)`，每个 `Mailbox.ExpiresAt = end`，`InsertMailbox`。
5. 落库：mailbox 组 `request.MailboxUnits` 单元 × `days` 行；sending 组 `request.SendingUnits` 单元 × `days` 行；每行 `StartDate = *dates[0]`、`EndDate = shanghaiDate(end)`、`Units = 组单元数`。
6. `UpdateBatchExpiry(ctx, batch.ID, newExpiry)`；重新 `ListRedemptions` 后调用新 `batchView`（Task 4 签名）。
7. 审计沿用。

`internal/httpapi/capacity_handler.go`：请求体改为

```go
var input struct {
	Days         int      `json:"days"`
	MailboxUnits int      `json:"mailbox_units"`
	SendingUnits int      `json:"sending_units"`
	Codes        []string `json:"codes"`
}
```

并映射到新 `CapacityRequest`。

`internal/application/application.go`：构造 policy 并传入 `NewCapacityService`（同时为 Task 4/5 预留 `NewBatchService`/`NewCodeService`/`mail.NewService` 的 policy 参数——本任务先只改 `NewCapacityService` 调用点，其余在对应任务改）。

- [ ] **Step 4: 运行确认通过（含修复 harness）**

Run: `GOCACHE=/home/limao/workspace/mailsendbox/.cache/go-build go test ./internal/service ./internal/httpapi -count=1`
Expected: PASS（旧测试按新请求体/签名同步更新；`capacity_handler_test.go` 中 `purpose/start_date/day_count/layer_count` 请求改为 `days/mailbox_units/sending_units/codes`，`code_handler_test.go` 的 harness 增加 policy 参数）。

- [ ] **Step 5: 提交**

```bash
git add internal/service/capacity.go internal/service/capacity_test.go internal/httpapi/capacity_handler.go internal/httpapi/capacity_handler_test.go internal/httpapi/code_handler_test.go internal/application/application.go
git commit -m "feat: implement unit-day capacity redemption rules"
```

---

### Task 4: 批次视图与每日额度（batchView 重写）

**Files:**
- Modify: `internal/service/batch.go`
- Modify: `internal/service/batch_test.go`
- Modify: `internal/service/code.go`
- Modify: `internal/service/capacity.go`（Redeem 末尾改调用新 batchView）
- Modify: `internal/service/code_test.go`
- Modify: `internal/application/application.go`

**Interfaces:**
- Consumes: `service.perDayUnits`、`domain.QuotaPolicy`。
- Produces:
  - `DailyQuotaView{ Date ShanghaiDate; MailboxUnits, SendingUnits, MailboxHourlyLimit, BatchDailyLimit int }`；
  - `batchView(batch domain.Batch, user domain.User, mailboxes []domain.Mailbox, redemptions []domain.UnitRedemption, policy domain.QuotaPolicy, now time.Time, protocol ProtocolConfig) (BatchView, error)`；
  - `NewBatchService(..., policy domain.QuotaPolicy)`、`NewCodeService(..., policy domain.QuotaPolicy)`。

- [ ] **Step 1: 写失败测试（每日视图与到期）**

`internal/service/batch_test.go` 追加：

```go
func TestFormalDailyQuotasUnitDay(t *testing.T) {
	now := time.Date(2026, 8, 8, 16, 0, 0, 0, time.UTC) // 上海 2026-08-09 00:00
	start := "2026-08-09"
	end := "2026-08-11"
	redemptions := []domain.UnitRedemption{
		{CodeID: "c1", Purpose: domain.UnitPurposeMailbox, RedemptionGroup: "g1", StartDate: &start, EndDate: &end, Units: 1, RedeemedAt: now},
		{CodeID: "c2", Purpose: domain.UnitPurposeSending, RedemptionGroup: "g2", StartDate: &start, EndDate: &end, Units: 1, RedeemedAt: now},
	}
	batch := domain.Batch{ID: "b1", UserID: "u1", Kind: domain.BatchFormal, CreatedAt: now, ExpiresAt: now.AddDate(0, 0, 2)}
	view, err := batchView(batch, domain.User{ID: "u1"}, nil, redemptions,
		domain.QuotaPolicy{MailboxHourlyBase: 15, MailboxDailyUnitBase: 100, MaxSendingMultiplier: 3},
		now, testProtocolConfig)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Daily) != 2 {
		t.Fatalf("daily rows = %d, want 2", len(view.Daily))
	}
	first := view.Daily[0]
	if first.MailboxUnits != 2 || first.SendingUnits != 1 || first.MailboxHourlyLimit != 30 || first.BatchDailyLimit != 400 {
		t.Fatalf("first daily row = %#v", first)
	}
}
```

- [ ] **Step 2: 运行确认失败**

Run: `GOCACHE=/home/limao/workspace/mailsendbox/.cache/go-build go test ./internal/service -run TestFormalDailyQuotasUnitDay -count=1`
Expected: FAIL。

- [ ] **Step 3: 实现**

`internal/service/batch.go`：

```go
type DailyQuotaView struct {
	Date               ShanghaiDate `json:"date"`
	MailboxUnits       int          `json:"mailbox_units"`
	SendingUnits       int          `json:"sending_units"`
	MailboxHourlyLimit int          `json:"mailbox_hourly_limit"`
	BatchDailyLimit    int          `json:"batch_daily_limit"`
}
```

删除 `capacityState`/`formalDailyQuotas` 的旧实现，替换为：

```go
func dailyQuotas(batch domain.Batch, redemptions []domain.UnitRedemption, policy domain.QuotaPolicy) []DailyQuotaView {
	firstDate := shanghaiDate(batch.CreatedAt)
	firstMidnight, _ := parseShanghaiDate(string(firstDate))
	expiryDate, _ := parseShanghaiDate(string(shanghaiDate(batch.ExpiresAt)))
	if expiryDate.Before(firstMidnight) || expiryDate.Equal(firstMidnight) {
		return nil
	}
	dayCount := int(expiryDate.Sub(firstMidnight).Hours() / 24)
	dates := make([]ShanghaiDate, dayCount)
	for index := range dates {
		dates[index] = shanghaiDate(firstMidnight.AddDate(0, 0, index))
	}
	mailboxUnits, sendingUnits := perDayUnits(redemptions, dates)
	daily := make([]DailyQuotaView, dayCount)
	for index, date := range dates {
		units := mailboxUnits[date]
		sending := sendingUnits[date]
		multiplier := 1 + sending
		if multiplier > policy.MaxSendingMultiplier {
			multiplier = policy.MaxSendingMultiplier
		}
		daily[index] = DailyQuotaView{
			Date: date, MailboxUnits: units, SendingUnits: sending,
			MailboxHourlyLimit: policy.MailboxHourlyBase * multiplier,
			BatchDailyLimit:    policy.MailboxDailyUnitBase * units * multiplier,
		}
	}
	return daily
}
```

`batchView` 新签名（见 Interfaces），formal 分支：

```go
if batch.Kind == domain.BatchFormal {
	view.Capacity = &CapacitySummary{
		MailboxUnits:    currentMailboxUnits(redemptions, now),
		MaxMailboxUnits: maxMailboxUnits,
	}
	view.Daily = dailyQuotas(batch, redemptions, policy)
}
```

`currentMailboxUnits`（本文件）：

```go
func currentMailboxUnits(redemptions []domain.UnitRedemption, now time.Time) int {
	today := shanghaiDate(now)
	units := 1
	seen := make(map[string]bool)
	for _, redemption := range redemptions {
		if redemption.Purpose != domain.UnitPurposeMailbox || redemption.StartDate == nil || redemption.EndDate == nil {
			continue
		}
		if seen[redemption.RedemptionGroup] {
			continue
		}
		seen[redemption.RedemptionGroup] = true
		start, err1 := parseShanghaiDate(*redemption.StartDate)
		end, err2 := parseShanghaiDate(*redemption.EndDate)
		day, err3 := parseShanghaiDate(string(today))
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		if !day.Before(start) && day.Before(end) {
			units += redemption.Units
		}
	}
	return units
}
```

`quotaFor` 保持不变（基础展示值）。`EnsureTrial`/`ActivateFormal`/`UpgradeToFormal`/`Redeem` 改为调用新 `batchView`（传 `redemptions`、`policy`、`now`）。`NewBatchService`/`NewCodeService` 增加 `policy domain.QuotaPolicy` 参数并保存；`application.go` 传同一 policy。

- [ ] **Step 4: 运行确认通过（更新受影响测试）**

Run: `GOCACHE=/home/limao/workspace/mailsendbox/.cache/go-build go test ./internal/service ./internal/application -count=1`
Expected: PASS（同步更新 `batch_test.go`/`code_test.go`/`capacity_test.go` 的视图断言与构造函数调用）。

- [ ] **Step 5: 提交**

```bash
git add internal/service/batch.go internal/service/batch_test.go internal/service/code.go internal/service/code_test.go internal/service/capacity.go internal/service/capacity_test.go internal/application/application.go
git commit -m "feat: derive daily quota view from redemption windows"
```

---

### Task 5: 配额扣减新公式（mail + store.BatchQuota）

**Files:**
- Modify: `internal/mail/service.go`
- Modify: `internal/mail/service_test.go`
- Modify: `internal/mail/mime_test.go`
- Modify: `internal/mail/quota_test.go`
- Modify: `internal/store/libsql/store.go`（`BatchQuota`）
- Modify: `internal/store/libsql/store_test.go`
- Modify: `internal/application/application.go`（`mail.NewService` 传 policy）

**Interfaces:**
- Consumes: `domain.QuotaPolicy`。
- Produces:
  - `mail.BatchQuota{ ID string; Kind domain.BatchKind; MailboxCount, MailboxUnits, SendingUnits int; ExpiresAt time.Time }`；
  - `Repository.BatchQuota(context.Context, string, time.Time) (BatchQuota, error)`；
  - `mail.NewService(repository Repository, quota QuotaStore, now func() time.Time, policy domain.QuotaPolicy) *Service`。

- [ ] **Step 1: 写失败测试（quotaPlan 新公式）**

`internal/mail/quota_test.go` 追加（沿用现有 `fakeRepository`/`fakeQuotaStore`，见该文件）：

```go
func TestQuotaPlanFormalUnitDay(t *testing.T) {
	policy := domain.QuotaPolicy{MailboxHourlyBase: 15, MailboxDailyUnitBase: 100, MaxSendingMultiplier: 3}
	service := NewService(&memoryRepository{quota: BatchQuota{ID: "b", Kind: domain.BatchFormal, MailboxUnits: 2, SendingUnits: 1}},
		&fakeQuotaStore{}, fixedNow(), policy)
	keys, limits, _, err := service.quotaPlan(context.Background(), Account{MailboxID: "m", BatchID: "b"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || limits[0] != 30 || limits[1] != 400 {
		t.Fatalf("keys=%v limits=%v", keys, limits)
	}
}
```

- [ ] **Step 2: 运行确认失败**

Run: `GOCACHE=/home/limao/workspace/mailsendbox/.cache/go-build go test ./internal/mail -run TestQuotaPlanFormalUnitDay -count=1`
Expected: FAIL（`NewService` 签名/BatchQuota 字段不符）。

- [ ] **Step 3: 实现**

`internal/mail/service.go`：

```go
type BatchQuota struct {
	ID           string
	Kind         domain.BatchKind
	MailboxCount int
	MailboxUnits int
	SendingUnits int
	ExpiresAt    time.Time
}
```

`Repository` 接口：`BatchQuota(context.Context, string, time.Time) (BatchQuota, error)`。

`NewService(repository Repository, quota QuotaStore, now func() time.Time, policy domain.QuotaPolicy) *Service`；`Service` 增加 `policy domain.QuotaPolicy`；构造时零值回填默认（15/100/3）。

`quotaPlan` formal 分支：

```go
case domain.BatchFormal:
	multiplier := int64(1 + quota.SendingUnits)
	if multiplier > int64(s.policy.MaxSendingMultiplier) {
		multiplier = int64(s.policy.MaxSendingMultiplier)
	}
	return []string{
			hourKey,
			fmt.Sprintf("quota:batch:%s:day:%s", account.BatchID, day),
		},
		[]int64{int64(s.policy.MailboxHourlyBase) * multiplier,
			int64(s.policy.MailboxDailyUnitBase) * int64(quota.MailboxUnits) * multiplier},
		[]time.Duration{hourTTL, shanghaiDayEnd(now).Sub(now)},
		nil
```

`internal/store/libsql/store.go` `BatchQuota`：签名加 `now time.Time`；查询活跃邮箱数（`m.expires_at > ?`）；加载 redemptions 并用与 service 相同的日期聚合逻辑计算 `MailboxUnits`（base 1 + 覆盖今天的 mailbox 组 units）与 `SendingUnits`（覆盖今天的 sending 组 units）。聚合逻辑放在 store 包内小 helper（`activeUnits(redemptions []domain.UnitRedemption, today string, purpose domain.UnitPurpose) int`，覆盖判断 `today >= start && today < end`）。

> 注意：`activeUnits` 与 service 的聚合一样，必须按 `redemption_group` 去重——同一组内有多行（单元数 × 天数），每组只计一次 `units`，否则会重复计数。

`internal/mail/service_test.go`/`mime_test.go`/`quota_test.go`：所有 `NewService(...)` 调用补 `domain.QuotaPolicy{15, 100, 3}` 参数；fake repository 的 `BatchQuota` 方法签名同步；`application.go` 构造 policy 传入 `mail.NewService`。

- [ ] **Step 4: 运行确认通过**

Run: `GOCACHE=/home/limao/workspace/mailsendbox/.cache/go-build go test ./internal/mail ./internal/store/libsql ./internal/application -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/mail internal/store/libsql/store.go internal/store/libsql/store_test.go internal/application/application.go
git commit -m "feat: enforce unit-day quota formula in mail delivery"
```

---

### Task 6: 到期邮箱清理

**Files:**
- Modify: `internal/store/store.go`（`CleanupExpiredMailboxes` 加入 `Store` 或维护接口）
- Modify: `internal/store/libsql/store.go`
- Modify: `internal/store/libsql/store_test.go`
- Modify: `internal/application/application.go`（worker 调用）

**Interfaces:**
- Consumes: `mailboxes.expires_at`。
- Produces: `Store.CleanupExpiredMailboxes(context.Context, time.Time, int) (int, error)`。

- [ ] **Step 1: 写失败测试**

`internal/store/libsql/store_test.go`：

```go
func TestCleanupExpiredMailboxes(t *testing.T) {
	db := openTestStore(t)
	user := insertUser(t, db, domain.RoleUser)
	insertActiveBatch(t, db, user.ID, domain.BatchFormal)
	createdAt := time.Date(2026, time.July, 26, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		id        string
		address   string
		expiresAt time.Time
	}{
		{"mailbox-expired", "expired@mail.test", time.Date(2026, time.July, 26, 10, 0, 0, 0, time.UTC)},
		{"mailbox-live", "live@mail.test", time.Date(2026, time.July, 26, 20, 0, 0, 0, time.UTC)},
	} {
		if err := db.exec(context.Background(), `
			INSERT INTO mailboxes (id, batch_id, local_part, address, password_hash, created_at, expires_at)
			VALUES (?, 'batch-1', ?, ?, 'hash', ?, ?)
		`, row.id, row.id, row.address, createdAt, row.expiresAt); err != nil {
			t.Fatal(err)
		}
	}
	cleaned, err := db.CleanupExpiredMailboxes(context.Background(), time.Date(2026, time.July, 26, 12, 0, 0, 0, time.UTC), 10)
	if err != nil {
		t.Fatal(err)
	}
	if cleaned != 1 {
		t.Fatalf("cleaned = %d, want 1", cleaned)
	}
	var remaining int
	if err := db.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM mailboxes`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Fatalf("remaining mailboxes = %d, want 1", remaining)
	}
}
```

- [ ] **Step 2: 运行确认失败**

Run: `GOCACHE=/home/limao/workspace/mailsendbox/.cache/go-build go test ./internal/store/libsql -run TestCleanupExpiredMailboxes -count=1`
Expected: FAIL（方法不存在）。

- [ ] **Step 3: 实现**

`internal/store/libsql/store.go`：

```go
func (s *Store) CleanupExpiredMailboxes(ctx context.Context, now time.Time, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.id FROM mailboxes m
		JOIN batches b ON b.id = m.batch_id
		WHERE b.cleaned_at IS NULL AND m.expires_at <= ?
		ORDER BY m.expires_at LIMIT ?
	`, unixNano(now), limit)
	if err != nil {
		return 0, fmt.Errorf("list expired mailboxes: %w", err)
	}
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan expired mailbox: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("close expired mailbox list: %w", err)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate expired mailboxes: %w", err)
	}
	cleaned := 0
	for _, id := range ids {
		err := s.WithTx(ctx, func(tx store.Tx) error {
			databaseTx := tx.(transaction)
			if _, err := databaseTx.tx.ExecContext(ctx, `DELETE FROM mailboxes WHERE id = ?`, id); err != nil {
				return err
			}
			return nil
		})
		if err != nil {
			return cleaned, fmt.Errorf("cleanup expired mailbox %s: %w", id, err)
		}
		cleaned++
	}
	return cleaned, nil
}
```

（messages/mailbox_messages 通过外键级联删除，沿用现有表定义。）

`internal/application/application.go`：`maintenanceStore` 接口增加 `CleanupExpiredMailboxes`；`newBatchCleanupWorker` 的周期函数在 `CleanupExpiredBatches` 后调用 `cleaner.CleanupExpiredMailboxes(ctx, now().UTC(), 200)`（日志处理同现有）。

- [ ] **Step 4: 运行确认通过**

Run: `GOCACHE=/home/limao/workspace/mailsendbox/.cache/go-build go test ./internal/store/libsql ./internal/application -count=1`
Expected: PASS。

- [ ] **Step 5: 提交**

```bash
git add internal/store/store.go internal/store/libsql/store.go internal/store/libsql/store_test.go internal/application/application.go
git commit -m "feat: clean up expired rented mailboxes"
```

---

### Task 7: 前端统一兑换表单与预览

**Files:**
- Modify: `web/src/domain/batch.ts`
- Modify: `web/src/test/fixtures.ts`
- Modify: `web/src/capacity/form.ts`
- Modify: `web/src/capacity/form.spec.ts`
- Modify: `web/src/components/CapacityManager.vue`
- Modify: `web/src/components/CapacityManager.spec.ts`

**Interfaces:**
- Consumes: `BatchView.daily` 新字段、`CapacitySummary` 新字段。
- Produces:
  - `capacityQuote(batch: BatchView, days: number, mailboxUnits: number, sendingUnits: number, codeText: string): CapacityQuote`；
  - `CapacityRedemptionRequest = { days: number; mailbox_units: number; sending_units: number; codes: string[] }`。

- [ ] **Step 1: 写失败测试（form）**

`web/src/capacity/form.spec.ts` 重写为：

```ts
import { describe, expect, it } from 'vitest'
import { formalBatch } from '../test/fixtures'
import { capacityQuote, parseCodes } from './form'

describe('capacity form helpers', () => {
  it('splits codes on commas, whitespace, and newlines', () => {
    expect(parseCodes(' A\nB, C A ')).toEqual(['A', 'B', 'C', 'A'])
  })

  it('quotes unit-day redemption with fixed code count', () => {
    expect(capacityQuote(formalBatch, 2, 1, 1, 'A B C D')).toMatchObject({
      codeCount: 4, priceUSD: 2, addedMailboxes: 5, totalMailboxes: 7, enabled: true,
    })
  })

  it('derives post-redemption daily limits', () => {
    const quote = capacityQuote(formalBatch, 2, 1, 1, 'A B C D')
    expect(quote.dailyAfter?.[0]).toMatchObject({ mailbox_units: 2, sending_units: 1, mailbox_hourly_limit: 30, batch_daily_limit: 400 })
  })

  it('disables invalid days and unit ranges', () => {
    expect(capacityQuote(formalBatch, 0, 1, 0, 'A')).toMatchObject({ enabled: false })
    expect(capacityQuote(formalBatch, 31, 1, 0, 'A')).toMatchObject({ enabled: false })
    expect(capacityQuote(formalBatch, 1, 0, 3, 'A B C')).toMatchObject({ enabled: false, reason: '发件单元不能超过 2' })
    expect(capacityQuote(formalBatch, 1, 1, 1, 'A')).toMatchObject({ enabled: false })
  })
})
```

- [ ] **Step 2: 运行确认失败**

Run: `cd web && npm test -- --run`
Expected: FAIL（`capacityQuote` 不存在、类型不匹配）。

- [ ] **Step 3: 实现**

`web/src/domain/batch.ts`：

```ts
export interface DailyQuotaView {
  date: string
  mailbox_units: number
  sending_units: number
  mailbox_hourly_limit: number
  batch_daily_limit: number
}

export interface CapacitySummary {
  mailbox_units: number
  max_mailbox_units: number
}
```

`web/src/capacity/form.ts` 重写核心：

```ts
export interface CapacityQuote {
  codeCount: number
  priceUSD: number
  enabled: boolean
  reason: string
  addedMailboxes: number
  totalMailboxes: number
  newExpiresAt: string
  dailyAfter?: DailyQuotaView[]
}

export type CapacityRedemptionRequest = {
  days: number
  mailbox_units: number
  sending_units: number
  codes: string[]
}

const mailboxesPerUnit = 5
const unitPriceUSD = 0.5
const maxRentalDays = 30
const maxMailboxUnits = 99
const maxMailboxes = 500

export function capacityQuote(batch: BatchView, days: number, mailboxUnits: number, sendingUnits: number, codeText: string): CapacityQuote {
  const codes = parseCodes(codeText)
  const codeCount = (mailboxUnits + sendingUnits) * days
  const base = {
    codeCount, priceUSD: codeCount * unitPriceUSD,
    addedMailboxes: mailboxUnits * mailboxesPerUnit,
    totalMailboxes: batch.mailboxes.length + mailboxUnits * mailboxesPerUnit,
    newExpiresAt: '',
  }
  const fail = (reason: string): CapacityQuote => ({ ...base, enabled: false, reason, newExpiresAt: '' })
  if (!batch.capacity) return fail('当前批次不支持容量兑换')
  if (!Number.isInteger(days) || days < 1 || days > maxRentalDays) return fail(`天数必须为 1 到 ${maxRentalDays}`)
  if (!Number.isInteger(mailboxUnits) || !Number.isInteger(sendingUnits) || mailboxUnits < 0 || sendingUnits < 0 || mailboxUnits + sendingUnits === 0) return fail('邮箱单元与发件单元至少一个大于 0')
  if (sendingUnits > 2) return fail('发件单元不能超过 2')
  if (batch.capacity.mailbox_units + mailboxUnits > maxMailboxUnits) return fail(`邮箱加量单位不能超过 ${maxMailboxUnits}`)
  if (base.totalMailboxes > maxMailboxes) return fail(`邮箱总数不能超过 ${maxMailboxes}`)
  if (codes.length !== codeCount) return fail(`需要 ${codeCount} 个兑换码，已输入 ${codes.length} 个`)

  const first = batch.daily?.[0]
  const hourlyBase = first ? first.mailbox_hourly_limit / (1 + first.sending_units) : 15
  const unitBase = first ? first.batch_daily_limit / Math.max(1, first.mailbox_units * (1 + first.sending_units)) : 100
  const today = shanghaiToday()
  const newExpiresAt = maxDate(batch.expires_at, addDays(today, days))
  const dailyAfter = (batch.daily ?? []).map((row) => {
    const inWindow = row.date >= today && row.date < addDays(today, days)
    const mailboxUnitsAfter = row.mailbox_units + (inWindow ? mailboxUnits : 0)
    const sendingUnitsAfter = row.sending_units + (inWindow ? sendingUnits : 0)
    const multiplier = Math.min(1 + sendingUnitsAfter, 3)
    return {
      ...row,
      mailbox_units: mailboxUnitsAfter,
      sending_units: sendingUnitsAfter,
      mailbox_hourly_limit: hourlyBase * multiplier,
      batch_daily_limit: unitBase * mailboxUnitsAfter * multiplier,
    }
  })
  return { ...base, enabled: true, reason: '', newExpiresAt, dailyAfter }
}
```

（`shanghaiToday`/`addDays`/`maxDate` 为本地日期工具，按 Asia/Shanghai 生成 `YYYY-MM-DD`；`sendingUnits > 2` 中的 2 与后端 `MaxSendingMultiplier - 1` 对应，若后端配置变化此处随 `batch.daily` 首行的 multiplier 推导上限：`maxSending = batch.daily?.[0] ? 2 : 2`，计划采用常量 2 并注释与后端默认一致。）

`web/src/components/CapacityManager.vue`：合并为一个表单（天数、邮箱单元、发件单元、兑换码 textarea），实时调用 `capacityQuote` 展示：所需码数/价格、新增邮箱、`newExpiresAt` 醒目提示（“批次将于 X 到期；开始兑换后免费 7 天窗口将被兑换窗口替换”）、每日变化表（逐天：日期、邮箱单元、发件单元、每小时、每天）；提交 `props.redeem({ days, mailbox_units, sending_units, codes })`。

`web/src/test/fixtures.ts`：`formalBatch.capacity` 去掉 `earliest_redeemable_date`；`daily` 每行改为 `{ date, mailbox_units: 1, sending_units: 0, mailbox_hourly_limit: 15, batch_daily_limit: 100 }`。

`CapacityManager.spec.ts`：按新 props（`redeem` 收到 `{days, mailbox_units, sending_units, codes}`）与新增量提示更新断言。

- [ ] **Step 4: 运行确认通过**

Run: `cd web && npm test -- --run && npm run build`
Expected: PASS，构建成功。

- [ ] **Step 5: 提交**

```bash
git add web/src/domain/batch.ts web/src/test/fixtures.ts web/src/capacity/form.ts web/src/capacity/form.spec.ts web/src/components/CapacityManager.vue web/src/components/CapacityManager.spec.ts
git commit -m "feat: unified capacity redemption form with unit-day preview"
```

---

### Task 8: 收尾验证与文档

**Files:**
- Modify: `internal/service/capacity_test.go` / `internal/httpapi/capacity_handler_test.go`（如 Task 3 有遗漏断言）
- Modify: `docs/development.md`（可选，端口/配置说明处补充三个新环境变量）

- [ ] **Step 1: 全量测试**

Run: `GOCACHE=/home/limao/workspace/mailsendbox/.cache/go-build go test ./... -count=1`
Expected: PASS。

Run: `cd web && npm test -- --run`
Expected: PASS。

Run: `cd web && npm run build`
Expected: 构建成功。

- [ ] **Step 2: 手工冒烟（本地）**

```bash
set -a; source .env; set +a
GOCACHE=/home/limao/workspace/mailsendbox/.cache/go-build go run ./cmd/server
```
Expected：启动无 bind 错误；浏览器 `http://localhost:8080` 用 `user1/user1-dev-password` 登录，容量面板显示统一表单；粘贴码数不匹配时预览提示；兑换成功后每日表与到期提示更新。

- [ ] **Step 3: 提交**

```bash
git add -A
git commit -m "chore: finalize unit-day capacity redemption"
```
