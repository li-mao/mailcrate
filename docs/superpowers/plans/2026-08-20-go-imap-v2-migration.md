# go-imap v1 → v2 迁移实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 把 IMAP 服务器从已停止维护的 go-imap v1 迁移到 go-imap/v2（`imapserver` + `imapclient`），移除 v1 依赖，行为不变。

**Architecture:** 保留 `Repository` 接口与 store 层的消息模型，仅扩展三处签名（APPEND 返回 UID、EXPUNGE 支持 UID 过滤、COPY/MOVE 返回新 UID）。`internal/protocol/imapserver` 重写为 v2 `Session` 实现；`application.go` 改用 v2 构造方式；interop 测试客户端迁移到 v2。

**Tech Stack:** `github.com/emersion/go-imap/v2 v2.0.0-beta.8`（当前最新，v2 尚无稳定版）、`go-message v0.18.2`、`go-sasl`。

## Global Constraints

- 行为不变：文件夹（INBOX/Sent/Trash）、UIDNEXT=max(uid)+1、按需取列、APPEND 16 KiB 上限、STORE/COPY/MOVE/EXPUNGE/SEARCH 语义与现状一致。
- v2 的 Fetch/Store/List/Expunge/Move 需要 `Conn` 关联的 writer，无法直接构造，因此相关测试改为 **wire 级**（真实 server + 真实 client），需要监听端口；全量测试用沙箱外命令。
- 移除 `github.com/emersion/go-imap`（v1）依赖；`go-message` 升到 v0.18.2。
- 注释保持中文。

---

### Task 1: Repository 接口与 store 层签名扩展

**Files:**
- Modify: `internal/protocol/imapserver/server.go`（把接口定义拆到 `repository.go`）
- Modify: `internal/store/libsql/mail_store.go`
- Test: `internal/store/libsql/protocol_operations_test.go`、`internal/store/libsql/quota_reconcile_test.go`

**Interfaces:**
- Produces: `imapserver.Repository` 新签名：

```go
type FlagsOp int

const (
	FlagsOpSet FlagsOp = iota
	FlagsOpAdd
	FlagsOpDel
)

type Repository interface {
	ListMailboxMessages(context.Context, string, string, MessageFields) ([]Message, error)
	AppendMailboxMessage(context.Context, string, string, []byte, []string, time.Time) (uint32, error)
	UpdateMailboxMessageFlags(context.Context, string, string, []uint32, FlagsOp, []string, time.Time) error
	CopyMailboxMessages(context.Context, string, string, []uint32, string, time.Time) ([]uint32, error)
	MoveMailboxMessages(context.Context, string, string, []uint32, string, time.Time) ([]uint32, error)
	ExpungeMailboxMessages(context.Context, string, string, []uint32, time.Time) error
}
```

- [ ] **Step 1:** 新建 `internal/protocol/imapserver/repository.go`，从 server.go 移入 `Message`、`MessageFields`、`FlagsOp`、`Repository`。
- [ ] **Step 2:** `mail_store.go`：
  - `applyFlagsOperation` 的 `imap.FlagsOp` 改为 `imapserver.FlagsOp`，分支映射 Set/Add/Del；
  - `AppendMailboxMessage` 返回 `(uint32, error)`：事务内读出已分配的 uid；
  - `copyMailboxMessages` 收集 `nextUID` 序列并让 `CopyMailboxMessages`/`MoveMailboxMessages` 返回 `[]uint32`；
  - `ExpungeMailboxMessages`/`expungeMailboxMessages` 增加 `uids []uint32` 参数：nil 表示全部 \Deleted，非 nil 时只删其中带 \Deleted 的。
- [ ] **Step 3:** 更新 store 测试调用签名与断言（新 UID 返回值、expunge 过滤）。
- [ ] **Step 4:** 验证 `go build ./...`、`go test ./internal/store/libsql/`。

### Task 2: 重写 imapserver 为 v2 Session

**Files:**
- Modify: `internal/protocol/imapserver/server.go`（保留 NewServer 入口）
- Create: `internal/protocol/imapserver/session.go`

**Interfaces:**
- Produces: `NewServer(service *mail.Service, repository Repository, tlsConfig *tls.Config) *Server`，其中 `Server` 包装 v2 server 并暴露 `TLSConfig`（供隐式 TLS）。

- [ ] **Step 1:** `server.go`：

```go
type Server struct {
	*goimapserver.Server
	TLSConfig *tls.Config
}

func NewServer(service *mail.Service, repository Repository, tlsConfig *tls.Config) *Server {
	return &Server{
		Server: goimapserver.New(&goimapserver.Options{
			Caps: imap.CapSet{
				imap.CapIMAP4rev1: {},
				imap.CapUIDPLUS:   {},
				imap.CapMove:      {},
			},
			InsecureAuth: tlsConfig == nil,
			TLSConfig:    tlsConfig,
			NewSession: func(conn *goimapserver.Conn) (goimapserver.Session, *goimapserver.GreetingData, error) {
				return newSession(service, repository), nil, nil
			},
		}),
		TLSConfig: tlsConfig,
	}
}
```

- [ ] **Step 2:** `session.go` 实现 `imapserver.Session` + `imapserver.SessionMove`：
  - `Login`：调用 `service.Authenticate`，失败返回 `imapserver.ErrAuthFailed`；成功保存 `account`；
  - `Close`/`Unselect`/`Subscribe`/`Unsubscribe`/`Poll`：返回 nil；
  - `Create`/`Delete`/`Rename`：返回 `&imap.Error{Type: imap.StatusResponseTypeNo, Text: "..."}`；
  - `Idle`：`<-stop; return nil`；
  - `Select`：校验文件夹名 → 加载 UID+Flags → 返回 `SelectData{Flags: [], PermanentFlags: [\Seen \Deleted], NumMessages, NumRecent, FirstUnseenSeqNum, UIDNext: max+1, UIDValidity: 1}`；
  - `List`：对 INBOX/Sent/Trash 用 `imapserver.MatchList(name, '/', ref, pattern)` 过滤，`w.WriteList(&imap.ListData{Mailbox, Delim: '/', Attrs})`；`options.ReturnStatus` 非 nil 时附 `data.Status`；
  - `Status`：按 `StatusOptions` 计算（NumMessages/NumUnseen/UIDNext/UIDValidity/NumRecent），只读 UID+Flags；
  - `Append`：16 KiB 上限（`io.LimitReader(r, 16*1024+1)`）→ `repository.AppendMailboxMessage` → 返回 `AppendData{UID: 新UID, UIDValidity: 1}`；
  - `Expunge(w, uids)`：解析 uids（nil=全部）→ `repository.ExpungeMailboxMessages` → 对每个被删 seq 调 `w.WriteExpunge(seqNum)`（按序加载后倒序写）；
  - `Search`：加载 UID+Flags，按 `SearchCriteria`（SeqNum/UID/Flag/NotFlag/Not/Or）过滤，返回 `SearchData{All, Min, Max, Count}`；
  - `Fetch(w, numSet, options)`：由 options 推导 `MessageFields`（Envelope/BodyStructure/BodySection→Raw）；解析动态 numSet（0→max）；逐条 `fw := w.CreateMessage(seq)`，写 UID/Flags/InternalDate/RFC822Size/Envelope（`imapserver.ExtractEnvelope`）/BodyStructure（`imapserver.ExtractBodyStructure`）/BodySection（`imapserver.ExtractBodySection` + `fw.WriteBodySection`）；非 Peek section 后补 `\Seen`（`repository.UpdateMailboxMessageFlags`）；`fw.Close()`；
  - `Store(w, numSet, flags, options)`：解析 uids → 映射 `StoreFlagsOp`→`FlagsOp` → `repository.UpdateMailboxMessageFlags`；`!flags.Silent` 时回读并 `Fetch` 写响应；
  - `Copy`：校验目标 → 解析 uids → `repository.CopyMailboxMessages` → `CopyData{UIDValidity: 1, SourceUIDs, DestUIDs}`；
  - `Move(w, numSet, dest)`（SessionMove）：校验目标 → 解析 (seq,uid) 列表 → `repository.MoveMailboxMessages` → `w.WriteCopyData(&CopyData{...})` → 按倒序 `w.WriteExpunge(seq)`。
- [ ] **Step 3:** 删除 v1 的 `backend`/`backendutil`/`imap.NewMessage` 使用；`headerAndBody` 改为只在需要时解析 header。
- [ ] **Step 4:** `go build ./internal/protocol/imapserver/` 编译通过（测试暂未适配，允许失败）。

### Task 3: imapserver 测试重写（wire 级）

**Files:**
- Modify: `internal/protocol/imapserver/server_test.go`
- Modify: `internal/protocol/imapserver/operations_test.go`
- Create: `internal/protocol/imapserver/wire_test.go`（共享 helper）

- [ ] **Step 1:** 更新 `fakeRepository` 到新签名；保留 `flagCalls`/`copyCalls`/`moveCalls`/`expunges`/`appends` 记录。
- [ ] **Step 2:** `wire_test.go` helper：`startTestServer(t, repo) (addr string, client *imapclient.Client)`——用真实 v2 server + `net.Listen("tcp", "127.0.0.1:0")` + `imapclient.DialInsecure`；`t.Cleanup` 关闭。
- [ ] **Step 3:** 重写用例：
  - 登录失败/成功、LIST 返回三个文件夹、SELECT/STATUS 的 UIDNEXT=max+1；
  - FETCH 按需字段（轻量列表不带 raw、envelope/body section 正确）；
  - STORE 增/删/设 flags；COPY/MOVE 保留元数据；EXPUNGE 只删 \Deleted；APPEND 16 KiB 上限与 UID 返回；
  - SEARCH 按 flags 过滤。
- [ ] **Step 4:** 说明：这些测试需要监听端口（与 interop 一致）。

### Task 4: interop 客户端迁移 v2

**Files:**
- Modify: `tests/interop/interop_test.go`

- [ ] **Step 1:** 导入改为 `github.com/emersion/go-imap/v2` + `.../imapclient`。
- [ ] **Step 2:** 客户端调用改写：
  - `imapclient.DialInsecure(addr, nil)`；
  - `c.Login(...).Wait()`；
  - `c.List("", "*", nil)` + `cmd.Next()` 循环 + `cmd.Close()`；
  - `c.Select("INBOX", nil).Wait()`；
  - `c.Fetch(numSet, opts)` + `cmd.Next()` 读 `FetchMessageData`（Envelope/BodyStructure/Size/BodySection）+ `cmd.Close()`；
  - `c.Store(numSet, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Flags: ...}, nil)`；
  - `c.Copy(numSet, "Sent").Wait()`；`c.Move(numSet, "Trash").Wait()`；
  - `c.Expunge()` + `cmd.Next()` 消费；
  - `c.Append("Sent", size, &imap.AppendOptions{Flags: ...})` + `cmd.Write` + `cmd.Close()`。
- [ ] **Step 3:** 保持全部断言（envelope subject、body structure、flags、Sent/Trash 计数）。

### Task 5: application.go 接线

**Files:**
- Modify: `internal/application/application.go`

- [ ] **Step 1:** `New` 中先加载协议 TLS（`loadProtocolTLS(configuration)`，无证书返回 nil），`imapProtocol := imapserver.NewServer(mailService, database, protocolTLSConfig)`；SMTP 仍用现有 `configureProtocolTLS` 设置。
- [ ] **Step 2:** `configureProtocolTLS` 改为只接收 smtp；返回 `(protocolTLS bool, tlsConfig *tls.Config, err error)`。
- [ ] **Step 3:** `serveIMAP` 继续用 `a.imap.TLSConfig` 做隐式 TLS 包装（wrapper 字段不变）。
- [ ] **Step 4:** `go build ./...`。

### Task 6: 依赖清理

**Files:**
- Modify: `go.mod`、`go.sum`

- [ ] **Step 1:** `go get github.com/emersion/go-imap/v2@v2.0.0-beta.8`（escalated，GOPROXY=https://proxy.golang.org）。
- [ ] **Step 2:** 全部代码迁移完成后 `go mod tidy`（escalated），确认 `github.com/emersion/go-imap`（v1）从 go.mod 消失、`go-message` 为 v0.18.2。
- [ ] **Step 3:** 检查 v1 残留：`rg "github.com/emersion/go-imap[^/v]" --glob '*.go'` 无输出。

### Task 7: 全量验证与提交

- [ ] **Step 1:** `gofmt -l internal tests cmd`、`go vet ./...`、`git diff --check`。
- [ ] **Step 2:** 沙箱外 `GOCACHE=/tmp/mailsendbox-v2-go-build go test ./... -count=1` 全绿（含 wire 测试与 interop）。
- [ ] **Step 3:** 分 commit：
  1. `refactor(imap): migrate go-imap v1 to v2 server API`
  2. `test(interop): use go-imap v2 client`
  3. `build: drop go-imap v1 dependency`
- [ ] **Step 4:** 推送 `origin/master`。
