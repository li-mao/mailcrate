# 存储层与 IMAP 优化设计（按需取列 / 批量复制移动 / 拆文件 / UIDNEXT）

> 状态：已实现（2026-08-18，提交 `b8f44fa`、`d6a0ba8`）。

日期：2026-08-18

## 目标

1. IMAP 消息列表按客户端请求的字段读取，避免每次把完整正文读进内存。
2. 移动/复制邮件由每封 3~4 条 SQL 改为批量读取（读查询数降为常数）。
3. `internal/store/libsql/store.go`（1541 行）按域拆分，纯结构重构。
4. `Status.UIDNEXT` 改为 `max(uid)+1`，符合 RFC 3501（当前按 `len+1` 在
   expunge 后会低估）。

## 非目标

- 不改消息存储 schema（`messages` / `mailbox_messages` 表结构不变）。
- 不做前端重构、不改协议行为。

## 设计

### 1. 按需取列

`imapserver.Repository.ListMailboxMessages` 增加字段选择参数：

```go
type MessageFields struct {
    UID          bool
    Flags        bool
    InternalDate bool
    Size         bool
    Raw          bool
}
```

store 按字段动态拼 SELECT：

- `UID` 恒选（作为消息身份）；
- `Flags` / `InternalDate` 按需选列；
- `Size` 用 `LENGTH(raw_message)`；
- `Raw` 仅当请求 Envelope/Body/BodyStructure/头字段时选择；
- 当既不选 `Raw` 也不选 `Size` 时，不需要 JOIN `messages` 表。

消费方：

- `ListMessages`：由客户端 FetchItem 推导字段（Envelope/Body 等 → Raw）；
- `Status`：只读 UID+Flags；MESSAGES/RECENT=len，UNSEEN 按 flags，UIDNEXT
  = max(uid)+1（空文件夹为 1）；
- `SearchMessages`：只读 UID+Flags。

### 2. 批量复制/移动

`copyMailboxMessages` 改为：

- 一次 `SELECT uid, message_id, flags, internal_date ... WHERE uid IN (...)`；
- 一次 `SELECT COALESCE(MAX(uid),0)` 计算目标文件夹下一个 UID；
- 循环插入目标行（写操作仍逐条，读查询降为常数）；
- move 时一次 `DELETE ... WHERE uid IN (...)`。

### 3. store.go 拆分

按域拆为：

- `store.go`：核心（Open/Close/Ping/WithTx/transaction/时间转换/连接器）；
- `mail_store.go`：投递、消息列表、flags、复制移动、expunge、配额、清理；
- `user_store.go`：用户、外部身份、管理员用户列表；
- `batch_store.go`：批次与邮箱 CRUD；
- `audit_store.go`：审计事件；
- `capacity_store.go`：容量兑换相关。

只移动代码，不改行为。

### 4. UIDNEXT

随 Status 一起：`UidNext = max(uid)+1`，无消息时为 1。

## 测试

- 更新 store 与 imapserver 单测适配新签名（fakeRepository）。
- 完整套件：`go test ./...`（含 interop 真实协议流程）、`go vet ./...`。
