# 维护手册

面向后续维护者的速查手册。项目以“简单、可读、低维护”为优先：新功能先
考虑能否不做、能否用最小实现，不为扩展性提前加抽象。本文按“红线 → 日常
改动 → 验证 → 发布”的顺序组织。

## 1. 代码结构与分层

新增代码必须按层落位，不要在薄适配层里塞业务逻辑：

- `internal/service`：业务工作流（批次、容量、认证、审计、统计）。
- `internal/quota`：独立配额对账（单次聚合 SQL + 单次 Lua EVAL），不参与
  SMTP/IMAP 发信路径，也不与其他业务工作流混合。
- `internal/store/libsql`：全部 SQL。按域分文件：
  - `store.go`：核心（Open/Close/Ping/WithTx/事务/时间转换/连接器）；
  - `mail_store.go`：投递、消息列表、flags、复制移动、expunge、清理；
  - `quota_reconcile_store.go`：配额对账的聚合查询；
  - `user_store.go`：用户、外部身份、管理员列表、TOTP；
  - `batch_store.go`：批次与邮箱 CRUD；
  - `audit_store.go`：审计事件；
  - `capacity_store.go`：激活码与容量兑换。
- `internal/httpapi`：Web API 与安全中间件。
- `internal/protocol/*`：SMTP/IMAP 协议适配，不含持久化与批次策略。
- `internal/domain`：持久化实体与密码/TOTP 原语。
- `internal/shanghai`：Asia/Shanghai 业务日工具（全项目唯一时区来源）。

邮件存储：整封邮件（头部、正文、附件字节）作为一个 BLOB 存入
`messages.raw_message`，文件夹归属在 `mailbox_messages`；**没有独立的文件
存储**。16 KiB 原始大小上限保证单条记录有界，这也是唯一的“附件”约束。

## 2. 数据库与迁移（不可逆红线）

- 迁移文件是升级历史，**不可修改**。改 schema 只能新增下一个版本号 SQL：
  放在 `internal/store/libsql/migrations/`，并在 `migrate.go` 中注册
  （const 版本号 + embed 变量 + migrations 数组三处）。
- 每个迁移要同时补“全新库”与“旧库升级”两种测试（参考 `store_test.go` 中
  的迁移测试）。
- 生产回退只回退代码、不回退 schema。发布含破坏性/不可逆数据改动前，先
  备份 Turso 并谨慎评估。
- 外键与 busy_timeout 由 `foreignKeyConnector` 按连接初始化；不要依赖单条
  池化连接存活。

## 3. 时区与业务日

- 数据库时间戳一律 UTC（`unixNano`/`fromUnixNano`）。
- 所有“按天”的业务判断（正式批次 7 天窗口、自定义版剩余天数、每日配额）
  必须经 `internal/shanghai` 的 `Date`/`ParseDate`/`DayStart` 转换，不要在
  业务层自己写时区逻辑。
- 日历日期是规范 `YYYY-MM-DD` 字符串，字典序即时间序（`Covers` 依赖此
  性质）。

## 4. 配额模型

代码事实（`internal/mail/service.go` 的 `quotaPlan`）：

- 完整业务口径以 [capacity-model.md](capacity-model.md) 为准。
- 计费单位是**收件人**：1 封发给 N 人 = N 点 = N 份 INBOX 副本。显示层按
  “封数”表述，群发按收件人数折算。
- 试用批次：每邮箱每小时 5 封（`trialHourlyLimit`），整批生命周期 20 封
  （`trialLifetimeLimit`）。
- 正式/自定义批次：
  - 每邮箱每小时：`MAILBOX_HOURLY_BASE × S`（默认基础 15）；
  - 整批每天：`MAILBOX_DAILY_UNIT_BASE × U × S`（默认每单元 100）；
  - `S` 是总发件单元数，1–2，`MAX_SENDING_MULTIPLIER` 默认 2，即最多 2 倍。
- 自定义版：`U` 1–99、`S` 1–2、剩余天数 `R` 1–30；1 码 = 1 个
  `U×S×天`。创建收 `U×S×R`，扩容收 `U'×S'×R' - U×S×R`；正式版转自定义
  时旧批次全部清理且不抵扣。剩余天数最多补到 30，无累计生命周期上限。
- 邮件写入后固定保留 168 小时；独立清理任务每 `CLEANUP_INTERVAL`（默认
  30m）执行一条按 `messages.created_at` 索引的 DELETE。实际最晚保留
  7 天 30 分钟。
- Redis 计数器只增（预留）与只降（修复）：`ReserveQuota` 原子检查全部上限，
  `ReleaseQuota` 补偿存储失败，独立的 `internal/quota` 对账器只降不升，
  修复崩溃残留。改动配额时，代码、`development.md`、`operations.md`、
  `capacity-model.md` 四处口径必须一致。

## 5. 安全不变量

- 密码：`domain.Hash`（Argon2id）存储，`Verify` 校验；绝无明文落库。
- 会话令牌：服务端只存 SHA-256 哈希，明文只进安全 Cookie；登录对未知用户
  用同成本伪哈希，错误信息不区分“用户不存在/密码错误”。
- 激活码：只存 pepper+SHA-256 摘要，明文仅在生成响应中返回一次；禁用不可
  逆；已消费码不可改用途。
- TOTP：RFC 6238（SHA-1，6 位，30 秒步长），仅管理员可管理绑定。
- 审计元数据：绝不能包含凭据、明文码或消息内容。
- HTTP：CSRF 双重校验、CORS 只放行 `PUBLIC_ORIGIN`、登录限流
  fail-closed、错误响应统一且不泄露内部细节。
- 密钥分类：`SESSION_SECRET`、`ACTIVATION_CODE_PEPPER`、bootstrap 密码、
  Turso 令牌、Redis 凭据彼此独立，不复用；轮换结果不得进入 shell 历史、
  日志或前端。
- 会话 TTL 目前硬编码为 24 小时（`internal/application/application.go` 中
  的 `NewAuthService` 调用），没有环境变量可调；需要时可先改为配置项。

## 6. 并发与事务模式

新增“读-判-写”业务时沿用现有模式，不要发明新的：

- 需要串行化用户级操作时：`GetUserForUpdate`（`UPDATE users SET id=id` 锁
  行）后再读写。
- 兑换码多码消耗：`SAVEPOINT` 保证失败回滚后外层事务可继续
  （`ConsumeCodes`/`rollbackConsumeCodes`）。
- SMTP 异步队列（可选）：`DELIVERY_QUEUE_ENABLED=true` 时写 Redis Stream
  `mailcrate:delivery`，单 Worker 落库；上限 10,000、重试 3 次、DLQ
  `mailcrate:delivery:dlq`。Worker 使用 30 秒长阻塞和独立 35 秒读超时；
  每轮空闲会用 `XAUTOCLAIM` 恢复超过 60 秒的 pending 消息。

  2026-11-18 线上队列测试（单批 U5/S2，8 个并发 SMTP 客户端）：
  50 封入队 1.7s、端到端约 6.0s；100 封入队 1.4s、约 9.1s；200 封
  入队 1.7s、约 19.0s；0 错误，IMAP 数量全部匹配，Stream/Pending/DLQ
  均为 0。异步队列显著降低 SMTP 响应时间，端到端落库仍受单写者约
  10–12 封/秒限制。
- 数据库连接池：`MaxOpenConns=16`（并发上限，非预打开）、`MaxIdleConns=4`、
  空闲 5 分钟回收、最长生命周期 30 分钟；管理面板显示连接/等待统计。
- 认证并发闸门：Web 登录与 SMTP/IMAP 密码校验共享一个
  `internal/authgate` 信号量，最多 **4** 个 Argon2 校验同时执行；其余请求
  排队。按 64 MiB/次计算，峰值约 256 MiB。容量兑换创建邮箱时的哈希不走
  这个闸门，仍由邮箱准备 worker 限制为 2 并发。
- SMTP 投递写入：`mail.Service` 用进程内 `deliveryMu` 串行化
  `StoreDelivery`，避免多个客户端同时写 Turso 时直接返回
  `database is locked`；`StoreDelivery` 本身对 busy 错误做 5 次退避重试
  （25/50/100/200ms）。该锁是单进程方案；多应用实例部署时仍需依赖重试，
  不能假设跨实例串行。

  2026-11-18 8 客户端/200 封压测：200/200 成功、p95 约 600ms，但 8 个
  并发 Argon2 登录使内存最低约 61 MB、Swap 约 32 MB；因此加入 4 并发
  认证闸门后再测 16 认证/发件。

  2026-11-18 认证闸门后 16 并发认证：16/16 成功，登录 p95 2.2s，最低可用
  内存约 315 MB，测试期间无 Swap。16 并发/400 封：400/400 成功，26.1s，
  15.3 封/秒，发送 p50 949ms、p95 1.19s、最大 1.37s，最低可用内存约
  299 MB，无测试期 Swap。16 并发功能可用但略超 1s p95 目标；8 并发是
  更稳的公开目标。
  2026-11-18 线上压测：4 个 SMTP 客户端并发、每账户 25 封，修复前仅
  25/100 成功（3 个连接收到 database is locked）；加锁后 100/100 成功，
  总耗时 7.8 秒（约 12.8 封/秒），p50 239ms、p95 469ms、最大 794ms，
  CPU 峰值约 46%，内存和 Swap 正常。
- 清理类删除：按批次原子认领（`DELETE ... WHERE cleaned_at IS NULL`），
  并发实例不会重复清理。
- `WithTx` 语义：回调返回错误即回滚；只读查询不要包事务（`BatchQuota`
  直接读取 `batches.mailbox_units`/`sending_units`，不再依赖兑换记录）。

## 7. 协议层注意点

- IMAP：
  - 服务器基于 go-imap/v2（`imapserver` 会话实现见
    `internal/protocol/imapserver/session.go`），测试为 wire 级，需要本地
    监听端口；
  - `UIDNEXT = max(uid) + 1`（expunge 后不回落），空文件夹为 1；
  - 消息列表按需取列（`MessageFields`），只有请求 Envelope/Body 等才加载
    `Raw`；不要改回无条件全量加载；
  - copy/move 保留 flags 与内部日期并分配新 UID，move 同事务删源；
  - expunge 后清理同批次无引用的原始消息行。
- SMTP：投递前校验收件人同批次（数量不限）、每封 ≤16 KiB；不做 MIME/附件
  检查，正文（含附件字节）原样入库。
- 任何协议改动后**必须**跑 `go test ./tests/interop`（真实客户端按
  Thunderbird 行为走完整流程）。

## 8. 测试与验证

```sh
make test            # Go 全包 + Vue 测试
go test ./...        # 需要本地端口（miniredis/interop），沙箱内会失败
go test ./tests/interop
go vet ./...
gofmt -l internal tests cmd
```

约定：

- 单测断言业务语义而非实现；测试变红时先判断是测试错还是代码错，不要为
  了变绿而改测试。
- 新功能先写失败测试再实现（红-绿-重构）。
- 集成/interop 测试需要监听端口，请在本地环境运行。

已知覆盖薄弱点（加功能时顺手补）：

- `internal/application`（约 37.7%）：成功启动路径覆盖偏少。
- `internal/protocol/smtpserver`（约 8.1%）：真实流程靠 interop 兜底。
- `internal/shanghai`：无独立测试文件，逻辑经 service/store 间接覆盖。

## 9. 发布与回退

```sh
export DEPLOY_USER=<user>
export DEPLOY_HOST=<host>
make deploy          # 构建 → 打包 → 本地冒烟 → 上传（rsync -z，缺 rsync 退 scp）
```

上传后在服务器执行 `sudo bash ~/mailcrate/stage/<版本>/prod.sh`（校验、
安装、切软链、重启、健康检查，失败自动回退上一版本）。手动回退用
`deploy/rollback.sh`。详见 `docs/deployment.md`。

- 保留最近 3~5 个版本目录，旧的用
  `rm -rf /opt/mailcrate/releases/<旧版本>` 清理。
- 回退只回退代码；迁移必须是增量，破坏性迁移需先备份。

## 10. 运维要点

- 备份：Turso 快照/导出；本地 `file:` 数据库用绝对路径 `TURSO_URL`。
- 证书：Let's Encrypt 续期钩子需保持 `/etc/letsencrypt/archive/<域名>/`
  目录 750、`.pem` 640 且属组 `mailcrate`。
- 清理 worker：过期批次（每轮 50）、过期邮箱（每轮 200）、审计事件
  （90 天）由后台周期执行，间隔由 `CLEANUP_INTERVAL` 控制（默认 30m）；
  配额对账由 `QUOTA_RECONCILE_INTERVAL` 控制（默认 30m）。调大间隔可降低
  免费 Turso/Upstash 用量，但过期数据清理和崩溃后配额修复会相应延后。
- 监控：`GET /metrics`（Prometheus 文本格式）与 `docs/monitoring.md` 的
  告警规则；证书有效期建议外部探针监控。

## 11. 日常维护速查

- 改 schema → 新增迁移 + 注册 + 双路径测试，不可改历史文件。
- 改配额 → 公式代码 + development.md + operations.md 同步，跑 mail 与
  libsql 测试。
- 改协议 → 跑 interop；IMAP 别回归 UIDNEXT/按需取列/复制移动语义。
- 加 HTTP 端点 → 校验 CSRF/Origin/权限/错误统一，参照现有 handler 测试。
- 加业务规则 → 用 `GetUserForUpdate`/savepoint/原子认领等既有模式。
- 提交前 → `gofmt -l`、`go vet ./...`、`go test ./...`（本地）、
  `git diff --check`。
- 注释用中文，与现状一致。

## 12. 历史教训（易错点）

- `store.go` 拆分时曾把注释错位/悬空（`Ping`/`LookupMailbox`/
  `GetUserByUsername`/`InsertAuditEvent`），动文件时注意注释跟随函数。
- 发送单元曾按“额外层”实现（`1 + units`，最多 3 倍），现统一为总层数
  `S`（1–2，最多 2 倍）。不要把旧口径带回代码或文档。
- 迁移 006 曾出现不兼容的旧 `extension` 类型激活码，启动时会被拒绝；升级
  前确认数据兼容。
- 未跟踪目录 `web/dist.stale-20260809/` 为历史构建备份，确认无用后删除，
  不要提交。
- 2026-08-20：按“仅大小限制”决策（方案 B）移除了 MIME/附件检查，测试与
  文档已同步。若未来恢复“拒绝附件”，必须同时覆盖 SMTP 投递与 IMAP APPEND
  两条写入路径，不能只查一处。
- 2026-11-18：4 并发 SMTP 压测曾出现 Turso `database is locked`，导致
  3/4 连接收到 554；已增加单写者投递锁和 busy 退避。不要移除这两个保护，
  除非先完成写入队列/数据库并发方案并重跑并发测试。
- 2026-08-20：IMAP 服务器从 go-imap v1 迁移到 go-imap/v2（v1 已停止维护）。
  迁移同时修正了 SMTP `MaxRecipients` 未真正放开的遗留问题（库层仍限 4
  个收件人），并新增 interop 多收件人回归测试。

## 13. 后续优化（未实现）

状态：**待评估，暂不实施**。先观察当前 7 天邮件保留和后台任务的实际用量。

目标：在长时间没有发件时降低后台 Turso/Upstash 查询，但不改变业务规则。

当前固定后台成本（无过期数据时）：

- 每 30 分钟约 5 条 Turso 查询：批次清理、邮箱清理、审计清理、邮件保留
  清理、配额对账各 1 条；约 240 条/天、7,200 条/月。
- 配额对账每轮约 2 条 Upstash 命令；约 96 条/天、2,880 条/月。
- 有实际过期批次/邮箱/邮件时，才额外产生相应 DELETE。

候选方案：

1. 在进程内存中维护 `lastSendAt` 和 `lastReconcileAt`，每次成功投递只做
   原子更新，不写本地 SQLite。
2. 如果上次对账后没有发件，跳过该轮配额对账；最后一封邮件之后仍执行一次
   对账。重启后时间戳归零，自动恢复常规对账。
3. 无发件时，把过期批次、邮箱、审计清理降到最多 24 小时一次。
4. **7 天邮件保留清理必须保持 30 分钟一次**，否则最晚保留会从
   `7 天 + 30 分钟` 退化为 `7 天 + 24 小时`。

预期节省：约 5,000–7,000 条 Turso 查询/月，约 2,900 条 Upstash 命令/月。
相对免费额度占比很小；真正的 Upstash 成本仍在每封邮件的配额预留命令。
因此不引入 SQLite、本地文件和备份复杂度；若未来实现，优先用内存时间戳。

实现时必须补充：活动标记的并发安全、重启后的首轮正常对账、空闲清理不影响
过期数据的最终删除，以及文档/测试中的查询成本口径。
