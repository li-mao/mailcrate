# 按“单元 × 天”计价的容量兑换与到期设计

日期：2026-08-09

## 1. 背景与目标

当前正式版容量兑换采用“邮箱单元 + 按天加层（倍率）”模型：邮箱单元 1 个码 = 5 个邮箱，
发件加层 1 个码 = 某天 +1 层（当天整体 ×2 倍率），并存在“先兑发件、后加邮箱导致兑换码价值
膨胀”的路径问题。

本次改为**按“单元 × 天”计价**的租用模型，目标：

- 1 个兑换码 = 1 个单元（邮箱或发件）× 1 天，价值固定，路径无关，无倍率计算。
- 兑换窗口从兑换当天开始，连续 N 个自然日，不允许跳日期。
- 兑换的邮箱按天存在，到期自动失效；批次到期由兑换窗口决定。
- 兑换前实时预览“应用后变化”（邮箱数、发件上限、批次新到期日）。

## 2. 现状（改动涉及位置）

- 试用版：`internal/service/batch.go` `trialMailboxCount = 2`、`trialLifetime = 24h`（不变）。
- 正式版：`internal/service/code.go` `createFormal` + `formalWindow`（5 邮箱、上海时区 7 天窗口，不变）。
- 兑换服务：`internal/service/capacity.go`（`CapacityRequest`、`validateRequest`、`preflight`、`Redeem`）。
- 兑换接口：`internal/httpapi/capacity_handler.go`（请求体 `purpose/codes/start_date/day_count/layer_count`）。
- 配额扣减：`internal/mail/service.go` `quotaPlan`（formal 分支：`15 × 倍率`/邮箱/小时、
  `100 × 邮箱单元 × 倍率`/批/天）。
- 邮箱查询：`internal/store/libsql/store.go` `LookupMailbox`（只校验批次 `expires_at`）。
- 清理：`internal/application/application.go` `newBatchCleanupWorker` +
  `internal/store/libsql/store.go` `CleanupExpiredBatches`。
- 前端：`web/src/components/CapacityManager.vue`、`web/src/capacity/form.ts`、
  `web/src/domain/batch.ts`。
- 数据表：`unit_redemptions`（migration 006）、`mailboxes`、`batches`（migration 007）。

## 3. 兑换模型（已确认规则）

### 3.1 基本单位

- 1 个兑换码 = 1 个单元 × 1 天。
- 码数 =（新增邮箱单元 + 新增发件单元）× 天数，不随当前批次状态缩放，路径无关。
- 邮箱单元：1 单元 = 5 个邮箱（沿用 `formalMailboxCount`）。
- 发件单元：+1 倍率（倍率 = 1 + 当天生效发件单元数），发件单元最多 2 个（倍率最多 3 倍）。
- 每小时上限：每邮箱 15 × 倍率（基础 15，最多 45）；**不做单邮箱每天约束**。
- 每天上限：按“5 邮箱单元”约束，每单元 100 × 倍率；
  整批每天 = 100 × 当天生效邮箱单元数 × 倍率（5 邮箱最多 300、10 邮箱最多 600）。

> 说明：每小时基础值（15）、每日每单元基础值（100）与倍率上限（3 倍，即发件单元 ≤ 2）
> 是**当前机器性能决定的工程参数**，不是固定业务规则。性能提升后可放宽
> （例如翻 5 倍、10 倍），设计上应作为可调配置项而非写死的常量。

### 3.2 兑换请求

```
POST /api/v1/capacity-redemptions
{
  "days": 2,             // 1..30，从当天（上海时区）开始连续 N 个自然日
  "mailbox_units": 1,    // >= 0
  "sending_units": 1,    // >= 0
  "codes": ["..."]       // 数量必须 = (mailbox_units + sending_units) * days
}
```

- `mailbox_units` 与 `sending_units` 至少一个 > 0。
- 仅正式批次可兑换；批次必须未过期（`cleaned_at IS NULL AND expires_at > now`）。
- 窗口 = 兑换当天上海时区零点起，共 `days` 个自然日；结束时刻 = 当天零点 + `days` 天
  （与 `formalWindow` 的结束语义一致：兑换 2 天 = 今天、明天，第 3 天零点失效）。
- 窗口内任一天并发邮箱单元数 ≤ 99、并发邮箱数 ≤ 500；当天生效发件单元数 ≤ 2（倍率 ≤ 3）。
- 兑换产生的邮箱在兑换时立即创建（沿用 `prepareMailboxes`），密码返回给用户，
  邮箱 `expires_at` = 本次窗口结束。
- 兑换产生的发件单元仅在其窗口覆盖的每一天计入当日上限。

### 3.3 到期规则

- 无任何兑换的正式批次：到期 = 激活当天零点 + 7 天（沿用 `formalWindow`），基础 5 邮箱随批次到期。
- 一旦存在兑换：批次到期时间 = 所有兑换窗口结束时间的最大值；激活的 7 天默认窗口不再约束
  （兑换可以“缩短”剩余免费期，这是产品特性）。
- 到期前没有新的兑换（续兑）→ 整批过期失效，基础邮箱与兑换邮箱全部失效，数据被清理。
- 最大租期：单次兑换 `days <= 30`，且**批次总生命周期不超过 30 天（从批次创建起）**，
  续兑窗口仍从续兑当天开始，但不得把批次到期日推到创建后第 30 天之外
  （与现有 `batches.expires_at <= created_at + 37 天` 约束兼容，无需放宽）。

## 4. 数据模型改动（migration 011）

```sql
ALTER TABLE mailboxes ADD COLUMN expires_at INTEGER NOT NULL DEFAULT 0;

ALTER TABLE unit_redemptions ADD COLUMN redemption_group TEXT NOT NULL DEFAULT '';
ALTER TABLE unit_redemptions ADD COLUMN start_date TEXT NOT NULL DEFAULT '';
ALTER TABLE unit_redemptions ADD COLUMN end_date TEXT NOT NULL DEFAULT '';
ALTER TABLE unit_redemptions ADD COLUMN units INTEGER NOT NULL DEFAULT 1;
```

- `mailboxes.expires_at`：非空。基础邮箱 = 创建时批次到期时间；兑换邮箱 = 兑换窗口结束。
- `unit_redemptions`：**每张被消耗的兑换码一行**（保留 `code_id` 主键），
  同一兑换动作的所有行共享 `redemption_group`（随机 UUID）；每行携带
  `purpose`（`mailbox`/`sending`）、`start_date`/`end_date`（该单元的生效窗口，上海日期）、
  `units`（当前恒为 1，一码一单元）。
- 行数 = 该组 `units × days`（每张码一行）；`units` 记录该兑换组的单元数（同组每行相同）。
- 聚合口径：某天生效的邮箱单元数 = 基础 1 单元 + 覆盖该天的 `mailbox` 组 `units` 求和；
  当天生效发件单元数 = 覆盖该天的 `sending` 组 `units` 求和。
- 移除旧约束（`purpose = 'mailbox' AND target_date IS NULL` 等）与 `target_date` 语义；
  `target_date` 列可保留但不再使用，或在迁移中删除。
- 存量 backfill：`mailboxes.expires_at` = 所属批次 `expires_at`；
  `unit_redemptions` 中 sending 行 `start_date = end_date = target_date`、`units = 1`；
  mailbox 行按批次窗口回填；`redemption_group` 用每行唯一值（如 `legacy:<rowid>`）。
  开发阶段存量极少（当前本地库为 0 行），必要时允许重置本地库。

## 5. 服务端改动

### 5.1 兑换服务（internal/service/capacity.go）

- `CapacityRequest` 改为 `{ Days int, MailboxUnits int, SendingUnits int, Codes []string }`。
- `validateRequest`：解析/规范兑换码（沿用现有 hash 与去重），校验
  `codes == (MailboxUnits + SendingUnits) * Days`、`1 <= Days <= 30`、
  单元数非负且至少一个 > 0。
- `preflight`/`Redeem`：校验正式未过期批次；按天计算窗口内并发单元数并校验上限
  （邮箱单元 99 / 邮箱数 500，发件单元 ≤ 2 即倍率 ≤ 3）；
  校验续兑后的批次到期日不超过创建后第 30 天。
  超出返回 `ErrCapacityRejected`。
- 兑换写入：每张被消耗的码落一行 `unit_redemptions`（目的、窗口），
  同一兑换动作共享一个 `redemption_group`，行数 = `units × days`，`units` 记录组单元数；
  聚合按组求和。
  邮箱单元立即创建 5 个邮箱（`expires_at` = 窗口结束）。
- 批次到期重算：`batch.expires_at = max(所有 redemptions 的 end_date 对应时刻)`；
  无兑换时维持 `formalWindow`。更新批次行。
- 审计事件沿用 `unit_redeemed`（目的与单元数入明细）。

### 5.2 配额扣减（internal/mail/service.go）

- `BatchQuota` 增加当日生效单元数：`MailboxUnits`、`SendingUnits`（按当天日期聚合 redemptions）。
- formal 分支：
  - 小时 key/限制：每邮箱 `15 × (1 + SendingUnits)` 封/小时（最多 45），TTL 一小时内。
  - 天 key：`100 × MailboxUnits × (1 + SendingUnits)`，TTL 到上海当天结束。
- `BatchQuota` 的邮箱计数只统计 `expires_at > now` 的邮箱。

### 5.3 邮箱到期（internal/store/libsql/store.go）

- `LookupMailbox`：`WHERE ... AND b.cleaned_at IS NULL AND b.expires_at > ? AND m.expires_at > ?`。
- `StoreDelivery` 事务内重复校验同样带上邮箱到期条件。
- SMTP/IMAP 认证与投递自动拒绝已到期邮箱（无需改协议层）。

### 5.4 清理

- 新增 `CleanupExpiredMailboxes(ctx, now, limit)`：删除 `expires_at <= now` 且批次未清理的邮箱
  （邮件数据级联删除），供清理 worker 周期调用。
- `CleanupExpiredBatches` 保持不变；worker 同时运行两者。

### 5.5 批次视图与每日额度

- `BatchView.Daily` 从旧“7 天固定加层表”改为按批次生命周期（激活日 → 到期日，上限 30 天）逐天生成：
  每行 `date`、`mailbox_units`、`sending_units`、`mailbox_hourly_limit`（15 × 倍率）、`batch_daily_limit`
  （100 × 邮箱单元 × 倍率）。
- `QuotaSummary` 保留基础展示值（formal：15 小时 / 100 天）。
- `CapacitySummary` 移除 `earliest_redeemable_date`（不再选择开始日期），或恒返回当天以兼容前端。

### 5.6 可调配置

- 新增配置项（`internal/config`，环境变量）：
  - `MAILBOX_HOURLY_BASE`（默认 15）：单邮箱每小时基础封数；
  - `MAILBOX_DAILY_UNIT_BASE`（默认 100）：每 5 邮箱单元每天基础封数；
  - `MAX_SENDING_MULTIPLIER`（默认 3）：倍率上限（发件单元上限 = 倍率上限 − 1）。
- 配额扣减与前端预览均读取配置值，后续调参不需要改代码。

## 6. API 改动

- `POST /api/v1/capacity-redemptions` 请求体改为 `{ days, mailbox_units, sending_units, codes }`；
  响应不变（`{ batch }`，含新 `daily` 与 `expires_at`）。
- 错误码沿用：`capacity_request_invalid`（格式/码数不符）、`capacity_forbidden`（非用户）、
  `capacity_rejected`（非正式/已过期/超上限/码不可用）。

## 7. 前端改动

### 7.1 兑换表单（web/src/components/CapacityManager.vue）

统一为一个表单：

- 输入：天数（1..30）、邮箱单元数、发件单元数、兑换码 textarea。
- 实时预览（web/src/capacity/form.ts 重写）：
  - 所需码数 = `(mailbox_units + sending_units) * days`；
  - 价格（沿用每码 USD 0.5）；
  - 新增邮箱 = `mailbox_units * 5`；
  - 每日变化表：逐天显示生效邮箱单元、发件单元、每小时上限（15 × 倍率，30 / 45）、
    每日上限（100 × 邮箱单元 × 倍率）；
  - 醒目提示：“批次将于 X 到期；开始兑换后免费 7 天窗口将被兑换窗口替换”。
- 提交校验：码数一致、单元/天数合法、未超上限、批次未过期。

### 7.2 类型（web/src/domain/batch.ts）

- `DailyQuotaView` 字段改为 `date / mailbox_units / sending_units / mailbox_hourly_limit / batch_daily_limit`。
- `CapacitySummary` 移除或兼容 `earliest_redeemable_date`。

## 8. 测试计划

- service：
  - 码数公式（含两种单元组合、days 边界 1/30、码数不符拒绝）。
  - 到期规则：首次兑换缩短免费窗口；续兑取最晚结束；无兑换保持 7 天。
  - 按天并发上限校验（邮箱单元 99 / 邮箱数 500 / 发件单元 ≤ 2）。
- store：迁移 backfill；`LookupMailbox` 拒绝过期邮箱；`CleanupExpiredMailboxes`。
- mail：formal `quotaPlan` 新公式与按天聚合。
- httpapi：新请求体解析与错误映射。
- web：`form.ts` 预览计算、`CapacityManager.vue` 展示与提示。
- 更新现有受影响测试（capacity/batch/store/mail/web fixtures）。

## 9. 明确不做（YAGNI）

- 不支持跳过日期选择开始日；兑换永远从当天开始。
- 不做兑换码按用途绑定（仍是一码通用，用途由兑换时选择）。
- 发件单元不影响每小时上限（保持每邮箱 15 封）。
- 不做自动续费/到期提醒（仅界面提示到期日）。
- 不做邮件数据跨窗口保留（到期即清理）。
