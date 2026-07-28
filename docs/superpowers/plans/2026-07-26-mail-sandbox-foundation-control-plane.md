# 邮件沙箱基础与控制面实施计划

> **供智能代理执行：** 必须使用 `superpowers:subagent-driven-development`（推荐）或 `superpowers:executing-plans`，逐任务实施本计划。所有步骤使用复选框跟踪进度。

**Goal（目标）：** 交付可运行的 Go + Vue 3 控制面，完成 Turso/Upstash 接入、预置用户登录、固定节点分配、试用/正式批次生命周期、邮箱凭据、兑换码和管理员页面；暂不开放 SMTP/IMAP 监听。

**Architecture（架构）：** Go 应用采用 `cmd/server` 启动入口和按业务边界划分的 `internal` 包。Turso/libSQL 保存持久数据，Upstash Redis 保存 Session 与短期限流状态。Vue 3 静态前端只调用控制面 API，不提供任何邮件内容接口。协议服务将在后续独立计划中复用本计划产出的领域接口。

**Tech Stack（技术栈）：** Go 1.24+、`net/http`、`github.com/go-chi/chi/v5`、`github.com/tursodatabase/libsql-client-go/libsql`、`github.com/redis/go-redis/v9`、`golang.org/x/crypto/argon2`、Vue 3、TypeScript、Vite、Pinia、Vue Router、Vitest、Playwright。

## Global Constraints（全局约束）

- 普通用户同时最多拥有一个有效批次；管理员不能拥有邮箱批次。
- 试用版固定 2 个邮箱、24 小时有效、不可延期、不可主动刷新。
- 正式版固定 5 个邮箱、初始 7 天；后续最多使用两次 15 天延期，生命周期硬上限 37 天。
- 首版只开放 7 天正式版开通码，不开放延期码界面。
- 邮箱本地部分使用 UUID，邮箱域名由配置提供，数据库必须保证完整地址唯一。
- 邮箱密码只在创建或重置时返回一次，持久层只保存 Argon2id 哈希。
- Web 页面和 Web API 不得提供邮件列表、主题、正文或原始邮件内容。
- 首版只有 `node-01`，但用户必须持久化固定 `home_node`；节点编号全局唯一。
- 所有业务时间使用 UTC；测试必须使用可注入时钟。
- Turso 或 Upstash 依赖异常时，敏感操作默认失败，不创建本地影子数据。
- Secret 不得进入前端、Git 或日志。
- 本计划完成后，后续分别编写并执行 SMTP、IMAP、生产部署与安全加固计划。

---

## 文件结构

```text
cmd/server/main.go                         # 进程入口与依赖装配
internal/config/config.go                 # 环境变量配置与校验
internal/clock/clock.go                   # 可替换 UTC 时钟
internal/store/store.go                   # 持久层接口和事务接口
internal/store/libsql/store.go            # Turso/libSQL 实现
internal/store/libsql/migrations/*.sql    # 数据库结构
internal/cache/cache.go                   # Session/限流缓存接口
internal/cache/redis/cache.go             # Upstash Redis 实现
internal/domain/model.go                  # 用户、节点、批次、邮箱和兑换码类型
internal/domain/password.go               # 密码生成与 Argon2id 哈希
internal/service/auth.go                  # Web 登录与 Session
internal/service/node.go                  # 节点登记和新用户分配
internal/service/batch.go                 # 批次生命周期和邮箱凭据
internal/service/code.go                  # 正式版开通码
internal/httpapi/router.go                # 路由、中间件与安全头
internal/httpapi/auth_handler.go           # 登录/退出/当前用户
internal/httpapi/batch_handler.go          # 普通用户控制面 API
internal/httpapi/admin_handler.go          # 管理员 API
web/                                      # Vue 3 前端
tests/integration/                        # 使用临时 libSQL/Redis 替身的集成测试
```

### Task 1：建立 Go 工程、配置和可测试时钟

**文件：**
- 新建：`go.mod`
- 新建：`cmd/server/main.go`
- 新建：`internal/config/config.go`
- 新建：`internal/config/config_test.go`
- 新建：`internal/clock/clock.go`
- 新建：`internal/clock/clock_test.go`
- 新建：`.env.example`
- 新建：`.gitignore`

**接口：**
- 产出：`config.Load() (config.Config, error)`
- 产出：`clock.Clock`、`clock.System`、`clock.Fixed`

- [ ] **步骤 1：编写失败的配置测试**

```go
func TestLoadRejectsMissingSecrets(t *testing.T) {
    t.Setenv("APP_ENV", "production")
    t.Setenv("SESSION_SECRET", "")
    _, err := Load()
    if err == nil || !strings.Contains(err.Error(), "SESSION_SECRET") {
        t.Fatalf("expected SESSION_SECRET error, got %v", err)
    }
}

func TestLoadRejectsDuplicatePublicAndNodeIdentity(t *testing.T) {
    setValidEnv(t)
    t.Setenv("NODE_ID", "")
    _, err := Load()
    if err == nil || !strings.Contains(err.Error(), "NODE_ID") {
        t.Fatalf("expected NODE_ID error, got %v", err)
    }
}
```

- [ ] **步骤 2：运行测试并确认失败**

运行：`go test ./internal/config ./internal/clock`

预期：失败，提示 `Load`、`Clock` 等符号尚未定义。

- [ ] **步骤 3：实现最小配置结构和 UTC 时钟**

```go
type Config struct {
    AppEnv          string
    HTTPAddr        string
    PublicOrigin    string
    MailDomain      string
    NodeID          string
    SMTPHostname    string
    IMAPHostname    string
    TursoURL        string
    TursoAuthToken  string
    RedisURL        string
    SessionSecret   string
    BootstrapAdmin  BootstrapUser
    BootstrapUsers  []BootstrapUser
}

type Clock interface { Now() time.Time }
type System struct{}
func (System) Now() time.Time { return time.Now().UTC() }
type Fixed struct { Value time.Time }
func (f Fixed) Now() time.Time { return f.Value.UTC() }
```

`Load` 必须校验生产环境的来源地址、节点编号、邮件域名、Turso、Redis、Session Secret 和 4 个预置账号配置；`.env.example` 只能包含示例占位值。

- [ ] **步骤 4：运行测试和静态检查**

运行：`go test ./internal/config ./internal/clock && go vet ./...`

预期：全部通过。

- [ ] **步骤 5：提交**

```bash
git add go.mod cmd internal/config internal/clock .env.example .gitignore
git commit -m "chore: bootstrap Go service configuration"
```

### Task 2：定义领域模型和数据库结构

**文件：**
- 新建：`internal/domain/model.go`
- 新建：`internal/domain/model_test.go`
- 新建：`internal/store/store.go`
- 新建：`internal/store/libsql/store.go`
- 新建：`internal/store/libsql/migrate.go`
- 新建：`internal/store/libsql/migrations/001_initial.sql`
- 新建：`internal/store/libsql/store_test.go`

**接口：**
- 产出：`store.Store` 和 `store.Tx`
- 产出：`domain.User`、`Node`、`Batch`、`Mailbox`、`ActivationCode`
- 供后续服务使用：`Store.WithTx(ctx, func(store.Tx) error) error`

- [ ] **步骤 1：编写数据库约束测试**

```go
func TestDatabaseEnforcesOneActiveBatchPerUser(t *testing.T) {
    db := openTestStore(t)
    user := insertUser(t, db, domain.RoleUser)
    insertActiveBatch(t, db, user.ID, domain.BatchTrial)
    err := insertSecondActiveBatch(db, user.ID, domain.BatchFormal)
    if err == nil { t.Fatal("expected unique active batch violation") }
}

func TestDatabaseRejectsMoreThanTwoExtensions(t *testing.T) {
    db := openTestStore(t)
    err := insertBatchWithExtensionCount(db, 3)
    if err == nil { t.Fatal("expected extension_count constraint") }
}
```

- [ ] **步骤 2：运行测试并确认失败**

运行：`go test ./internal/store/libsql -run 'TestDatabase' -v`

预期：失败，因为迁移和 Store 尚不存在。

- [ ] **步骤 3：定义领域类型和存储接口**

```go
type Role string
const (RoleAdmin Role = "admin"; RoleUser Role = "user")
type BatchKind string
const (BatchTrial BatchKind = "trial"; BatchFormal BatchKind = "formal")

type Batch struct {
    ID string; UserID string; NodeID string; Kind BatchKind
    CreatedAt time.Time; ExpiresAt time.Time; ExtensionCount int
}

type Tx interface {
    GetUserForUpdate(context.Context, string) (domain.User, error)
    GetActiveBatch(context.Context, string, time.Time) (*domain.Batch, error)
    InsertBatch(context.Context, domain.Batch) error
    ExpireBatch(context.Context, string, time.Time) error
    InsertMailbox(context.Context, domain.Mailbox) error
    DeleteBatchData(context.Context, string) error
    ConsumeActivationCode(context.Context, []byte, string, time.Time) (domain.ActivationCode, error)
}
```

迁移必须包含：`nodes`、`users`、`external_identities`、`batches`、`mailboxes`、`activation_codes`、`audit_events`。通过部分唯一索引或等价机制保证每个用户只有一个未清理的有效批次；`extension_count` 限制为 0–2；节点编号和邮箱地址唯一。

- [ ] **步骤 4：实现 libSQL Store 和迁移执行器**

所有 SQL 使用参数绑定。时间以 UTC RFC3339Nano 或整数 Unix 时间统一保存，不允许混用。测试使用临时本地 libSQL 文件运行同一套迁移。

- [ ] **步骤 5：运行测试**

运行：`go test ./internal/domain ./internal/store/libsql -v && go vet ./...`

预期：约束测试和模型测试全部通过。

- [ ] **步骤 6：提交**

```bash
git add internal/domain internal/store
git commit -m "feat: add mail sandbox domain schema"
```

### Task 3：实现安全密码和 Upstash 缓存接口

**文件：**
- 新建：`internal/domain/password.go`
- 新建：`internal/domain/password_test.go`
- 新建：`internal/cache/cache.go`
- 新建：`internal/cache/redis/cache.go`
- 新建：`internal/cache/redis/cache_test.go`

**接口：**
- 产出：`password.Generate(bytes int) (string, error)`
- 产出：`password.Hash(string) (string, error)`、`password.Verify(encoded, candidate string) bool`
- 产出：`cache.Cache` 的 Session 和原子计数接口

- [ ] **步骤 1：编写密码测试**

```go
func TestHashNeverStoresPlaintextAndVerifies(t *testing.T) {
    encoded, err := Hash("correct horse battery staple")
    if err != nil { t.Fatal(err) }
    if strings.Contains(encoded, "correct horse") { t.Fatal("plaintext leaked") }
    if !Verify(encoded, "correct horse battery staple") { t.Fatal("verify failed") }
    if Verify(encoded, "wrong") { t.Fatal("wrong password accepted") }
}
```

- [ ] **步骤 2：编写缓存契约测试**

```go
func TestSessionExpires(t *testing.T) {
    c := newTestCache(t)
    err := c.PutSession(ctx, "token-hash", "user-1", time.Minute)
    if err != nil { t.Fatal(err) }
    if got, _ := c.GetSession(ctx, "token-hash"); got != "user-1" { t.Fatal(got) }
    advanceRedisClockOrTTL(t, c, time.Minute)
    if _, err := c.GetSession(ctx, "token-hash"); !errors.Is(err, cache.ErrNotFound) { t.Fatal(err) }
}
```

- [ ] **步骤 3：运行测试并确认失败**

运行：`go test ./internal/domain ./internal/cache/redis -run 'TestHash|TestSession' -v`

预期：失败，密码与缓存实现尚不存在。

- [ ] **步骤 4：实现 Argon2id、随机令牌和 Cache**

Argon2id 编码串必须包含版本、内存、迭代次数、并行度、Salt 和哈希。比较使用 `subtle.ConstantTimeCompare`。随机密码和 Session Token 使用 `crypto/rand`。

```go
type Cache interface {
    PutSession(ctx context.Context, tokenHash, userID string, ttl time.Duration) error
    GetSession(ctx context.Context, tokenHash string) (string, error)
    DeleteSession(ctx context.Context, tokenHash string) error
    Increment(ctx context.Context, key string, ttl time.Duration) (int64, error)
}
```

- [ ] **步骤 5：运行测试**

运行：`go test ./internal/domain ./internal/cache/... -v && go vet ./...`

预期：全部通过，包括并发原子计数测试。

- [ ] **步骤 6：提交**

```bash
git add internal/domain/password.go internal/domain/password_test.go internal/cache
git commit -m "feat: add secure credentials and Redis cache"
```

### Task 4：实现初始化、登录和安全 HTTP 骨架

**文件：**
- 新建：`internal/service/bootstrap.go`
- 新建：`internal/service/auth.go`
- 新建：`internal/service/auth_test.go`
- 新建：`internal/httpapi/router.go`
- 新建：`internal/httpapi/middleware.go`
- 新建：`internal/httpapi/auth_handler.go`
- 新建：`internal/httpapi/auth_handler_test.go`
- 修改：`cmd/server/main.go`

**接口：**
- 产出：`AuthService.Login(ctx, username, password) (Session, error)`
- 产出：`AuthService.Authenticate(ctx, rawToken) (domain.User, error)`
- HTTP：`POST /api/v1/session`、`DELETE /api/v1/session`、`GET /api/v1/me`

- [ ] **步骤 1：编写登录与角色隔离测试**

```go
func TestLoginSetsSecureSessionCookie(t *testing.T) {
    rr := performLogin(t, validUserCredentials())
    c := rr.Result().Cookies()[0]
    if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode {
        t.Fatalf("insecure cookie: %#v", c)
    }
}

func TestInvalidLoginDoesNotRevealAccountExistence(t *testing.T) {
    a := loginError(t, "known-user", "wrong")
    b := loginError(t, "unknown-user", "wrong")
    if a != b { t.Fatalf("account enumeration: %q != %q", a, b) }
}
```

- [ ] **步骤 2：运行测试并确认失败**

运行：`go test ./internal/service ./internal/httpapi -run 'TestLogin|TestInvalidLogin' -v`

预期：失败，因为服务与路由尚未实现。

- [ ] **步骤 3：实现幂等初始化和 Session 登录**

初始化必须验证正好存在 1 个管理员配置和 3 个普通账号配置；按规范化用户名幂等创建，禁止修改已存在用户的角色。Session 原始令牌只写入 Cookie，Redis 键和值均不得包含原始密码。

- [ ] **步骤 4：实现安全中间件**

路由必须设置 CSP、`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`、HSTS（仅生产）、请求体上限、统一 JSON 错误和请求 ID。修改状态的请求校验 Origin 与 CSRF Token。

- [ ] **步骤 5：运行测试**

运行：`go test ./internal/service ./internal/httpapi -v && go vet ./...`

预期：登录、退出、Session 到期、CSRF、CORS、安全头和角色测试全部通过。

- [ ] **步骤 6：提交**

```bash
git add cmd/server internal/service/bootstrap.go internal/service/auth* internal/httpapi
git commit -m "feat: add secure web authentication"
```

### Task 5：实现节点登记和固定用户分配

**文件：**
- 新建：`internal/service/node.go`
- 新建：`internal/service/node_test.go`
- 新建：`internal/httpapi/admin_node_handler.go`
- 新建：`internal/httpapi/admin_node_handler_test.go`
- 修改：`internal/store/store.go`
- 修改：`internal/store/libsql/store.go`
- 修改：`internal/httpapi/router.go`

**接口：**
- 产出：`NodeService.Register(ctx, RegisterNodeInput) (domain.Node, error)`
- 产出：`NodeService.AssignHomeNode(ctx, userID string) (domain.Node, error)`
- HTTP：`GET/POST /api/v1/admin/nodes`、`PATCH /api/v1/admin/nodes/{id}`

- [ ] **步骤 1：编写固定归属测试**

```go
func TestAssignHomeNodeNeverMovesExistingUser(t *testing.T) {
    svc := newNodeService(t, nodes("node-01", "node-02"))
    first, _ := svc.AssignHomeNode(ctx, "user-1")
    markNodeFull(t, first.ID)
    second, _ := svc.AssignHomeNode(ctx, "user-1")
    if first.ID != second.ID { t.Fatalf("user moved from %s to %s", first.ID, second.ID) }
}

func TestDuplicateNodeIDIsRejected(t *testing.T) {
    svc := newNodeService(t, nodes("node-01"))
    _, err := svc.Register(ctx, RegisterNodeInput{ID: "node-01"})
    if !errors.Is(err, ErrNodeAlreadyExists) { t.Fatal(err) }
}
```

- [ ] **步骤 2：运行测试并确认失败**

运行：`go test ./internal/service ./internal/httpapi -run 'TestAssignHomeNode|TestDuplicateNode' -v`

预期：失败，节点服务和 API 尚不存在。

- [ ] **步骤 3：实现最简单的分配算法**

只从 `enabled=true`、`healthy=true`、`assigned_users < user_capacity` 的节点中选择；容量只按固定归属用户数计算，试用版 2 个邮箱和正式版 5 个邮箱不额外占用节点容量。按已分配用户数升序、节点 ID 升序取第一个。用户已有 `home_node` 时原样返回，绝不重新平衡。

- [ ] **步骤 4：实现管理员节点 API**

普通用户访问必须返回 403。节点注册字段固定为节点 ID、SMTP 主机名、IMAP 主机名、用户容量和是否允许分配。健康上报认证单独使用节点 Secret，不复用管理员 Session。

- [ ] **步骤 5：运行测试**

运行：`go test ./internal/service ./internal/httpapi -run 'Node' -v`

预期：固定归属、容量、禁用节点、重复 ID 和角色隔离测试全部通过。

- [ ] **步骤 6：提交**

```bash
git add internal/service/node* internal/httpapi/admin_node* internal/store
git commit -m "feat: add fixed node assignment"
```

### Task 6：实现批次生命周期和邮箱凭据

**文件：**
- 新建：`internal/service/batch.go`
- 新建：`internal/service/batch_test.go`
- 新建：`internal/httpapi/batch_handler.go`
- 新建：`internal/httpapi/batch_handler_test.go`
- 修改：`internal/store/store.go`
- 修改：`internal/store/libsql/store.go`
- 修改：`internal/httpapi/router.go`

**接口：**
- 产出：`BatchService.EnsureTrial(ctx, userID string) (BatchView, []OneTimeCredential, error)`
- 产出：`BatchService.Current(ctx, userID string) (BatchView, error)`
- 产出：`BatchService.ResetMailboxPassword(ctx, userID, mailboxID string) (OneTimeCredential, error)`
- HTTP：`GET /api/v1/batch`、`POST /api/v1/mailboxes/{id}/password-reset`

- [ ] **步骤 1：编写生命周期测试**

```go
func TestEnsureTrialCreatesExactlyTwoMailboxes(t *testing.T) {
    now := time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
    svc := newBatchService(t, clock.Fixed{Value: now})
    view, creds, err := svc.EnsureTrial(ctx, "user-1")
    if err != nil { t.Fatal(err) }
    if view.Kind != domain.BatchTrial || len(view.Mailboxes) != 2 || len(creds) != 2 { t.Fatal(view) }
    if !view.ExpiresAt.Equal(now.Add(24*time.Hour)) { t.Fatal(view.ExpiresAt) }
}

func TestEnsureTrialDoesNotRegenerateLiveBatch(t *testing.T) {
    svc := newBatchService(t, fixedClock())
    first, _, _ := svc.EnsureTrial(ctx, "user-1")
    second, creds, _ := svc.EnsureTrial(ctx, "user-1")
    if first.ID != second.ID || len(creds) != 0 { t.Fatal("live batch regenerated or password leaked") }
}
```

- [ ] **步骤 2：运行测试并确认失败**

运行：`go test ./internal/service -run 'TestEnsureTrial' -v`

预期：失败，批次服务尚不存在。

- [ ] **步骤 3：实现原子试用批次创建**

`EnsureTrial` 必须拒绝管理员；先固定分配 `home_node`，再在事务中锁定用户、删除已到期批次数据、检查有效批次并按需创建 2 个 UUID 邮箱。只有本次新建时返回明文密码。

- [ ] **步骤 4：实现查询和密码重置**

`Current` 只返回批次元数据、邮箱地址、额度摘要和 Thunderbird 配置，不返回密码哈希或邮件字段。重置必须验证邮箱属于当前用户的有效批次，并只返回一次新密码。

- [ ] **步骤 5：运行测试**

运行：`go test ./internal/service ./internal/httpapi -run 'Batch|Mailbox' -v`

预期：并发创建、管理员拒绝、过期再生成、一次性密码和越权重置测试全部通过。

- [ ] **步骤 6：提交**

```bash
git add internal/service/batch* internal/httpapi/batch* internal/store
git commit -m "feat: add mailbox batch lifecycle"
```

### Task 7：实现正式版开通码与原子切换

**文件：**
- 新建：`internal/service/code.go`
- 新建：`internal/service/code_test.go`
- 新建：`internal/httpapi/code_handler.go`
- 新建：`internal/httpapi/code_handler_test.go`
- 修改：`internal/httpapi/admin_handler.go`
- 修改：`internal/store/store.go`
- 修改：`internal/store/libsql/store.go`
- 修改：`internal/httpapi/router.go`

**接口：**
- 产出：`CodeService.GenerateActivationCodes(ctx, adminID string, count int) ([]PlainCode, error)`
- 产出：`CodeService.ActivateFormal(ctx, userID, plainCode string) (BatchView, []OneTimeCredential, error)`
- HTTP：`POST /api/v1/admin/activation-codes`、`POST /api/v1/formal-activation`

- [ ] **步骤 1：编写原子兑换和并发测试**

```go
func TestActivationAtomicallyReplacesTrialWithFiveMailboxes(t *testing.T) {
    svc, userID, code := activationFixture(t)
    view, creds, err := svc.ActivateFormal(ctx, userID, code)
    if err != nil { t.Fatal(err) }
    if view.Kind != domain.BatchFormal || len(view.Mailboxes) != 5 || len(creds) != 5 { t.Fatal(view) }
    if got := countTrialMessages(t, userID); got != 0 { t.Fatalf("trial data remains: %d", got) }
}

func TestActivationCodeCanBeConsumedOnce(t *testing.T) {
    svc, users, code := concurrentActivationFixture(t)
    successes := runConcurrentActivations(t, svc, users, code)
    if successes != 1 { t.Fatalf("successes=%d", successes) }
}
```

- [ ] **步骤 2：运行测试并确认失败**

运行：`go test ./internal/service -run 'TestActivation' -v`

预期：失败，兑换服务尚不存在。

- [ ] **步骤 3：实现兑换码生成**

使用 `crypto/rand` 生成至少 128 bit 熵的可读代码；数据库只保存带服务器端 Pepper 的 SHA-256 摘要。单次批量生成数量限制为 1–100。只有管理员可生成或禁用代码，明文代码只在生成响应中返回一次。

- [ ] **步骤 4：实现正式版原子切换**

同一事务内锁定用户和代码、验证当前批次是有效试用版、消费代码、永久删除试用批次数据、创建有效期 7 天的正式批次和 5 个邮箱。任何失败必须回滚，且不能返回部分明文密码。

- [ ] **步骤 5：运行测试**

运行：`go test ./internal/service ./internal/httpapi -run 'Activation|Code' -v`

预期：一次性代码、并发兑换、无效代码不影响试用版、管理员权限和 7 天到期测试全部通过。

- [ ] **步骤 6：提交**

```bash
git add internal/service/code* internal/httpapi/code* internal/httpapi/admin_handler.go internal/store
git commit -m "feat: add formal activation codes"
```

### Task 8：建立 Vue 3 控制台

**文件：**
- 新建：`web/package.json`
- 新建：`web/vite.config.ts`
- 新建：`web/src/main.ts`
- 新建：`web/src/router.ts`
- 新建：`web/src/api/client.ts`
- 新建：`web/src/stores/session.ts`
- 新建：`web/src/views/LoginView.vue`
- 新建：`web/src/views/UserDashboard.vue`
- 新建：`web/src/views/AdminDashboard.vue`
- 新建：`web/src/components/OneTimeCredentials.vue`
- 新建：`web/src/components/ThunderbirdConfig.vue`
- 新建：`web/src/components/NodeManager.vue`
- 新建：`web/src/**/*.spec.ts`

**接口：**
- 消费：任务 4–7 的 `/api/v1` JSON API
- 产出：登录页、普通用户控制台、管理员控制台

- [ ] **步骤 1：编写前端失败测试**

```ts
it('never renders mail content fields', async () => {
  render(UserDashboard, { global: testPlugins() })
  expect(screen.queryByText(/邮件正文|message body|subject/i)).toBeNull()
})

it('shows one-time password warning', async () => {
  mockNewTrialBatch()
  render(UserDashboard, { global: testPlugins() })
  expect(await screen.findByText('密码只显示一次')).toBeVisible()
})
```

- [ ] **步骤 2：运行测试并确认失败**

运行：`cd web && npm install && npm test -- --run`

预期：失败，Vue 应用和组件尚不存在。

- [ ] **步骤 3：实现登录和路由守卫**

前端不得将 Session Token 保存到 LocalStorage；只依赖 HttpOnly Cookie。API Client 必须携带 CSRF Token，并对 401 跳转登录页、403 展示权限错误。

- [ ] **步骤 4：实现普通用户控制台**

展示批次类型、UTC 到期时间的本地化结果、邮箱地址、一次性密码、额度、SMTP/IMAP 主机名和端口、密码重置、正式版开通码。不得定义邮件主题或正文的数据类型。

- [ ] **步骤 5：实现管理员控制台**

展示用户/批次元数据、生成开通码、节点列表、用户容量和允许分配开关。兑换码明文只在生成后的临时对话框显示，并提供复制与关闭；关闭后不得从 API 再次读取。

- [ ] **步骤 6：运行测试和构建**

运行：`cd web && npm test -- --run && npm run build`

预期：组件测试通过，生产构建成功，产物中不存在 Turso、Upstash 或初始账号 Secret。

- [ ] **步骤 7：提交**

```bash
git add web
git commit -m "feat: add mailbox management console"
```

### Task 9：完成控制面端到端验收和运行文档

**文件：**
- 新建：`tests/integration/control_plane_test.go`
- 新建：`docs/development.md`
- 新建：`docs/operations.md`
- 新建：`Makefile`
- 修改：`cmd/server/main.go`
- 修改：`internal/httpapi/router.go`

**接口：**
- 产出：`make test`、`make run`、`make build`
- 产出：`GET /health/live`、`GET /health/ready`

- [ ] **步骤 1：编写控制面端到端测试**

```go
func TestControlPlaneLifecycle(t *testing.T) {
    app := startTestApplication(t)
    loginAsOrdinaryUser(t, app)
    trial := getCurrentBatch(t, app)
    require.Equal(t, "trial", trial.Kind)
    require.Len(t, trial.Mailboxes, 2)
    code := loginAsAdminAndGenerateCode(t, app)
    loginAsOrdinaryUser(t, app)
    formal := activateFormal(t, app, code)
    require.Equal(t, "formal", formal.Kind)
    require.Len(t, formal.Mailboxes, 5)
}
```

- [ ] **步骤 2：运行端到端测试并确认失败**

运行：`go test ./tests/integration -run TestControlPlaneLifecycle -v`

预期：失败，完整应用装配和测试夹具尚未完成。

- [ ] **步骤 3：完成依赖装配和健康检查**

`/health/live` 只报告进程存活；`/health/ready` 分别探测 Turso 与 Upstash，并返回不含凭据的依赖状态。关闭进程时按顺序停止 HTTP 接入、等待请求完成、关闭数据库和 Redis 客户端。

- [ ] **步骤 4：编写开发和运维文档**

`docs/development.md` 必须写明本地 Turso/libSQL、Redis、4 个预置账号、启动命令和 Secret 规则。`docs/operations.md` 必须写明节点登记、健康检查、备份、密钥轮换、管理员 TOTP、日志禁止项和故障时默认拒绝策略。

- [ ] **步骤 5：运行完整验证**

运行：

```bash
make test
make build
go vet ./...
cd web && npm audit --audit-level=high
```

预期：Go 与 Vue 测试全部通过、构建成功、无高危依赖漏洞。

- [ ] **步骤 6：人工验收控制面**

依次验证：普通用户首次访问得到 2 个试用邮箱；刷新不泄露旧密码且不重建批次；管理员生成一次性开通码；普通用户兑换后得到 5 个正式邮箱；重复兑换失败；管理员没有邮箱页面；所有页面均没有邮件内容入口。

- [ ] **步骤 7：提交**

```bash
git add cmd internal tests docs Makefile
git commit -m "test: verify mail sandbox control plane"
```

## 后续独立计划

完成本计划并验收后，按顺序编写和执行：

1. **SMTP Submission 计划**：认证、同批次路由、MIME 白名单、16 KiB/2 KiB 限制、Upstash 原子额度和 Turso 投递。
2. **IMAP 计划**：Thunderbird 兼容的 `INBOX`、`Sent`、`Trash`、标记、移动、删除与 `APPEND`。
3. **生产部署与安全计划**：TLS、Caddy、节点健康上报、TOTP、审计、模糊测试、容量测试和依赖故障演练。

每个后续计划都必须以当前设计规格为全局约束，不得增加互联网邮件、附件、网页邮箱或自动跨节点迁移。
