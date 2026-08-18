# 部署脚本优化（dev.sh / prod.sh）实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 新增 `deploy/dev.sh`（本地构建→打包→冒烟→上传）与 `deploy/prod.sh`（服务器安装→健康检查→自动回退），并接入 Makefile 与文档。

**Architecture:** 两个薄脚本 + 参数化环境变量。`dev.sh` 在本地把编译产物按固定结构（`mailcrate` + `web/dist/` + `prod.sh`）打包进 `build/release/<日期>-<commit>/`，本地冒烟通过后用 `rsync -z`（回退 scp）上传；`prod.sh` 随版本上传，服务器端校验→安装→切软链→重启→健康检查，失败自动回退。

**Tech Stack:** Bash（兼容 bash 3.2+）、Make、rsync/scp、ssh、curl、redis-cli。

## Global Constraints

- 发布包结构固定：`mailcrate`（ELF 可执行）、`web/dist/index.html`、`prod.sh`。
- `prod.sh` 只操作 `MAILCRATE_ROOT` 与重启服务；不写 `/etc/mailcrate.env`、不碰 Caddy/Redis/证书。
- 所有路径/命令通过环境变量注入（默认值见各脚本），不硬编码服务器 IP。
- 依赖最小化：只用 `bash`、`make`、`curl`、`grep`、`seq`、`openssl`、`mktemp`、`readlink`、`file`、`install`、`cp`、`rm`、`ssh`、`scp`/`rsync`、`redis-cli`（冒烟用）；不引入 jq/python。
- 复用现有 `make build` 产物与 `deploy/rollback.sh`；不改 Go/Vue 代码。
- 每个任务结束单独提交。

---

### Task 1: dev.sh 骨架（参数解析 + dry-run）

**Files:**
- Create: `deploy/dev.sh`

**Interfaces:**
- Produces: `deploy/dev.sh`，参数 `--dry-run`、`--skip-smoke`、`--skip-upload`；环境变量 `DEPLOY_USER`、`DEPLOY_HOST`、`DEPLOY_PORT`（默认 22）、`DEPLOY_STAGE`（默认 `mailcrate/stage`）、`SMOKE_HTTP_PORT`（默认 18080）、`SMOKE_SMTP_PORT`（默认 12525）、`SMOKE_IMAP_PORT`（默认 11143）、`REDIS_URL`（默认 `redis://127.0.0.1:6379`）。

- [ ] **Step 1: 创建 `deploy/dev.sh` 骨架**

```bash
#!/usr/bin/env bash
# Build, package, smoke-test, and upload a mailcrate release to the deploy host.
# Usage: deploy/dev.sh [--dry-run] [--skip-smoke] [--skip-upload]
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

DEPLOY_USER="${DEPLOY_USER:-}"
DEPLOY_HOST="${DEPLOY_HOST:-}"
DEPLOY_PORT="${DEPLOY_PORT:-22}"
DEPLOY_STAGE="${DEPLOY_STAGE:-mailcrate/stage}"
SMOKE_HTTP_PORT="${SMOKE_HTTP_PORT:-18080}"
SMOKE_SMTP_PORT="${SMOKE_SMTP_PORT:-12525}"
SMOKE_IMAP_PORT="${SMOKE_IMAP_PORT:-11143}"
REDIS_URL="${REDIS_URL:-redis://127.0.0.1:6379}"

DRY_RUN=0
SKIP_SMOKE=0
SKIP_UPLOAD=0
for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=1 ;;
    --skip-smoke) SKIP_SMOKE=1 ;;
    --skip-upload) SKIP_UPLOAD=1 ;;
    *) echo "unknown argument: $arg" >&2; exit 2 ;;
  esac
done

run() {
  if [[ $DRY_RUN -eq 1 ]]; then
    echo "[dry-run] $*"
  else
    echo "[run] $*"
    "$@"
  fi
}

require_var() { # name value
  if [[ -z "${2:-}" ]]; then
    echo "missing required variable: $1 (export it or set in .env)" >&2
    exit 2
  fi
}

echo "deploy dev.sh: dry_run=$DRY_RUN skip_smoke=$SKIP_SMOKE skip_upload=$SKIP_UPLOAD"
require_var DEPLOY_USER "$DEPLOY_USER"
require_var DEPLOY_HOST "$DEPLOY_HOST"
```

- [ ] **Step 2: 语法与 dry-run 验证**

Run:
```sh
bash -n deploy/dev.sh
bash deploy/dev.sh --dry-run
```
Expected: `bash -n` 无输出；dry-run 输出参数摘要并因缺少 `DEPLOY_USER` 以退出码 2 结束（未导出时）。

- [ ] **Step 3: 提交**

```bash
git add deploy/dev.sh
git commit -m "deploy: add dev.sh release pipeline skeleton"
```

---

### Task 2: dev.sh 打包与结构校验

**Files:**
- Modify: `deploy/dev.sh`（在 Task 1 骨架末尾追加步骤 1~2）

**Interfaces:**
- Consumes: `make build` 产物 `build/mailcrate`、`web/dist/`、`deploy/prod.sh`。
- Produces: 版本目录 `build/release/<日期>-<commit>/`，内含 `mailcrate`、`web/dist/index.html`、`prod.sh`。

- [ ] **Step 1: 在骨架末尾追加构建与打包逻辑（`require_var` 之后）**

```bash
# 1. Build
run make -C "$ROOT" build

VER="$(date +%F)-$(cd "$ROOT" && git rev-parse --short HEAD)"
PKG="$ROOT/build/release/$VER"

# 2. Package with a fixed layout
if [[ $DRY_RUN -eq 0 ]]; then
  rm -rf "$PKG"
  mkdir -p "$PKG/web"
  cp "$ROOT/build/mailcrate" "$PKG/mailcrate"
  cp -r "$ROOT/web/dist" "$PKG/web/dist"
  cp "$ROOT/deploy/prod.sh" "$PKG/prod.sh"
  chmod +x "$PKG/prod.sh"
fi
echo "packaged: $PKG"
test -f "$PKG/mailcrate"
test -f "$PKG/web/dist/index.html"
test -f "$PKG/prod.sh"
```

- [ ] **Step 2: 验证打包结构与脚本能走到上传前置**

Run:
```sh
bash deploy/dev.sh --skip-smoke --skip-upload
```
Expected: 构建成功；输出 `packaged: .../build/release/<日期>-<commit>`；该目录下存在 `mailcrate`、`web/dist/index.html`、`prod.sh`。

- [ ] **Step 3: 提交**

```bash
git add deploy/dev.sh
git commit -m "deploy: package release with fixed layout and validate structure"
```

---

### Task 3: dev.sh 本地冒烟

**Files:**
- Modify: `deploy/dev.sh`（在打包校验后追加步骤 3）

**Interfaces:**
- Consumes: 打包目录 `$PKG`、本地 Redis（`REDIS_URL`）。
- Produces: 冒烟通过（`/health/ready` 含 `"status":"ok"` 且首页 200）后继续；失败退出码 1。

- [ ] **Step 1: 追加冒烟逻辑（打包校验之后）**

```bash
# 3. Local smoke test
if [[ $SKIP_SMOKE -eq 1 ]]; then
  echo "skipping local smoke test"
else
  if ! redis-cli -u "$REDIS_URL" ping >/dev/null 2>&1; then
    echo "local Redis unreachable at $REDIS_URL (start it or pass --skip-smoke)" >&2
    exit 1
  fi
  SMOKE_DIR="$(mktemp -d)"
  SMOKE_PID=""
  cleanup() { [[ -n "$SMOKE_PID" ]] && kill "$SMOKE_PID" 2>/dev/null || true; rm -rf "$SMOKE_DIR"; }
  trap cleanup EXIT
  if [[ $DRY_RUN -eq 0 ]]; then
    env \
      APP_ENV=development \
      HTTP_ADDR="127.0.0.1:$SMOKE_HTTP_PORT" \
      SMTP_ADDR="127.0.0.1:$SMOKE_SMTP_PORT" \
      IMAP_ADDR="127.0.0.1:$SMOKE_IMAP_PORT" \
      PUBLIC_ORIGIN="http://127.0.0.1:$SMOKE_HTTP_PORT" \
      WEB_DIST_DIR="$PKG/web/dist" \
      TURSO_URL="file:$SMOKE_DIR/smoke.db" \
      REDIS_URL="$REDIS_URL" \
      SESSION_SECRET="$(openssl rand -hex 32)" \
      ACTIVATION_CODE_PEPPER="$(openssl rand -hex 32)" \
      MAIL_DOMAIN="localhost" \
      SMTP_HOSTNAME="localhost" \
      IMAP_HOSTNAME="localhost" \
      BOOTSTRAP_ADMIN_USERNAME="smoke-admin" \
      BOOTSTRAP_ADMIN_PASSWORD="smoke-admin-pass" \
      BOOTSTRAP_USER_1_USERNAME="smoke-user1" \
      BOOTSTRAP_USER_1_PASSWORD="smoke-pass-1" \
      BOOTSTRAP_USER_2_USERNAME="smoke-user2" \
      BOOTSTRAP_USER_2_PASSWORD="smoke-pass-2" \
      BOOTSTRAP_USER_3_USERNAME="smoke-user3" \
      BOOTSTRAP_USER_3_PASSWORD="smoke-pass-3" \
      "$PKG/mailcrate" >"$SMOKE_DIR/server.log" 2>&1 &
    SMOKE_PID=$!
  fi
  ok=0
  for _ in $(seq 1 30); do
    if curl -fsS "http://127.0.0.1:$SMOKE_HTTP_PORT/health/ready" | grep -q '"status":"ok"'; then
      ok=1
      break
    fi
    sleep 1
  done
  if [[ $ok -eq 1 ]]; then
    code="$(curl -sS -o /dev/null -w '%{http_code}' "http://127.0.0.1:$SMOKE_HTTP_PORT/")"
    if [[ "$code" != "200" ]]; then
      echo "smoke failed: web bundle returned $code" >&2
      exit 1
    fi
    echo "smoke passed (health ok, web 200)"
  else
    echo "smoke failed: server did not become healthy" >&2
    [[ -f "$SMOKE_DIR/server.log" ]] && tail -20 "$SMOKE_DIR/server.log" >&2 || true
    exit 1
  fi
fi
```

- [ ] **Step 2: 验证冒烟通过**

Run:
```sh
redis-cli ping   # 确认本地 Redis 在运行
bash deploy/dev.sh --skip-upload
```
Expected: 构建+打包后输出 `smoke passed (health ok, web 200)`，退出码 0。

- [ ] **Step 3: 提交**

```bash
git add deploy/dev.sh
git commit -m "deploy: smoke-test packaged release locally before upload"
```

---

### Task 4: dev.sh 上传与提示

**Files:**
- Modify: `deploy/dev.sh`（冒烟之后追加步骤 4）

**Interfaces:**
- Consumes: `DEPLOY_USER`/`DEPLOY_HOST`/`DEPLOY_PORT`/`DEPLOY_STAGE`、`$PKG`。
- Produces: 服务器 `~/$DEPLOY_STAGE/$VER/` 下包含完整发布包；打印 sudo 部署命令。

- [ ] **Step 1: 追加上传逻辑（冒烟之后）**

```bash
# 4. Upload
require_var DEPLOY_USER "$DEPLOY_USER"
require_var DEPLOY_HOST "$DEPLOY_HOST"
SSH_TARGET="$DEPLOY_USER@$DEPLOY_HOST"
if [[ $SKIP_UPLOAD -eq 1 ]]; then
  echo "skipping upload (--skip-upload)"
else
  run ssh -p "$DEPLOY_PORT" "$SSH_TARGET" "mkdir -p ~/$DEPLOY_STAGE/$VER"
  if command -v rsync >/dev/null 2>&1; then
    run rsync -az -e "ssh -p $DEPLOY_PORT" "$PKG/" "$SSH_TARGET:~/$DEPLOY_STAGE/$VER/"
  else
    run scp -P "$DEPLOY_PORT" -r "$PKG/mailcrate" "$PKG/web" "$PKG/prod.sh" "$SSH_TARGET:~/$DEPLOY_STAGE/$VER/"
  fi
fi

echo
echo "=== next step on the server ==="
echo "ssh -p $DEPLOY_PORT $SSH_TARGET"
echo "sudo bash ~/$DEPLOY_STAGE/$VER/prod.sh"
```

- [ ] **Step 2: dry-run 验证上传命令与提示**

Run:
```sh
DEPLOY_USER=limao DEPLOY_HOST=example.invalid bash deploy/dev.sh --dry-run
```
Expected: 输出 `[dry-run] ssh ... mkdir -p ...`、`[dry-run] rsync -az ...`（或 scp 回退），以及 `sudo bash ~/mailcrate/stage/<VER>/prod.sh` 提示；退出码 0。

- [ ] **Step 3: 提交**

```bash
git add deploy/dev.sh
git commit -m "deploy: upload release with rsync -z and print deploy command"
```

---

### Task 5: prod.sh（校验/安装/健康检查/自动回退）

**Files:**
- Create: `deploy/prod.sh`

**Interfaces:**
- Consumes: 环境变量 `MAILCRATE_ROOT`（默认 `/opt/mailcrate`）、`SERVICE`（默认 `mailcrate`）、`RESTART_CMD`（默认 `systemctl restart $SERVICE`）、`HEALTH_URL`（默认 `http://127.0.0.1:8080/health/ready`）、`WEB_URL`（默认 `http://127.0.0.1:8080/`）、`HEALTH_RETRIES`（默认 15）。
- Produces: 成功时 `$MAILCRATE_ROOT/current` 指向新版本并返回 0；失败时回退 `PREV` 并返回非 0。

- [ ] **Step 1: 创建 `deploy/prod.sh`**

```bash
#!/usr/bin/env bash
# Install a staged mailcrate release, switch the symlink, restart, health-check,
# and roll back automatically on failure. Run with sudo on the deploy host.
set -euo pipefail

MAILCRATE_ROOT="${MAILCRATE_ROOT:-/opt/mailcrate}"
SERVICE="${SERVICE:-mailcrate}"
RESTART_CMD="${RESTART_CMD:-systemctl restart $SERVICE}"
HEALTH_URL="${HEALTH_URL:-http://127.0.0.1:8080/health/ready}"
WEB_URL="${WEB_URL:-http://127.0.0.1:8080/}"
HEALTH_RETRIES="${HEALTH_RETRIES:-15}"

STAGED="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
VER="$(basename "$STAGED")"
RELEASES="$MAILCRATE_ROOT/releases"
CURRENT="$MAILCRATE_ROOT/current"

fail() { echo "error: $*" >&2; exit 1; }

[[ -f "$STAGED/mailcrate" ]] || fail "missing $STAGED/mailcrate"
file "$STAGED/mailcrate" | grep -q ELF || fail "$STAGED/mailcrate is not an ELF executable"
[[ -f "$STAGED/web/dist/index.html" ]] || fail "missing $STAGED/web/dist/index.html"
[[ -n "$VER" && "$VER" != "." && "$VER" != "/" ]] || fail "cannot determine release version from $STAGED"

PREV="$(readlink "$CURRENT" 2>/dev/null || true)"
TARGET="$RELEASES/$VER"
if [[ -e "$TARGET" && "$(readlink -f "$CURRENT")" != "$(readlink -f "$TARGET")" && "$PREV" != "$VER" ]]; then
  rm -rf "$TARGET"
fi
install -d "$TARGET"
cp -a "$STAGED/." "$TARGET/"
if [[ "$(id -u)" -eq 0 ]]; then
  chown -R root:mailcrate "$TARGET"
fi

ln -sfn "$TARGET" "$CURRENT"
echo "current -> $TARGET"
eval "$RESTART_CMD"

healthy=0
for _ in $(seq 1 "$HEALTH_RETRIES"); do
  if curl -fsS "$HEALTH_URL" | grep -q '"status":"ok"' && curl -fsS -o /dev/null "$WEB_URL"; then
    healthy=1
    break
  fi
  sleep 1
done

if [[ $healthy -eq 1 ]]; then
  echo "deployed $VER (previous release kept at $PREV)"
  exit 0
fi

echo "health check failed; rolling back to $PREV" >&2
if [[ -n "$PREV" && -d "$PREV" ]]; then
  ln -sfn "$PREV" "$CURRENT"
  if ! eval "$RESTART_CMD"; then
    echo "rollback restart failed; run manually: sudo deploy/rollback.sh $(basename "$PREV")" >&2
  fi
  echo "rolled back to $PREV" >&2
else
  echo "no previous release to roll back to; current points to $CURRENT" >&2
fi
exit 1
```

- [ ] **Step 2: 写成功路径测试（本地，非 root）**

```sh
TEST_ROOT="$(mktemp -d)"
mkdir -p "$TEST_ROOT/releases/old-rel" "$TEST_ROOT/releases/new-rel"
ln -sfn "$TEST_ROOT/releases/old-rel" "$TEST_ROOT/current"
cp /bin/true "$TEST_ROOT/releases/new-rel/mailcrate"
mkdir -p "$TEST_ROOT/releases/new-rel/web/dist"
echo ok > "$TEST_ROOT/releases/new-rel/web/dist/index.html"
STAGE="$(mktemp -d)/2026-08-18-testrel"
mkdir -p "$STAGE/web/dist"
cp /bin/true "$STAGE/mailcrate"
echo ok > "$STAGE/web/dist/index.html"
cp deploy/prod.sh "$STAGE/prod.sh"
printf '{"status":"ok"}\n' > "$TEST_ROOT/health.json"
echo hello > "$TEST_ROOT/index.html"
cd "$STAGE"
MAILCRATE_ROOT="$TEST_ROOT" \
RESTART_CMD="echo restart >> $TEST_ROOT/restart.log" \
HEALTH_URL="file://$TEST_ROOT/health.json" \
WEB_URL="file://$TEST_ROOT/index.html" \
bash prod.sh
echo "exit=$?"
```
Expected: `exit=0`；`readlink "$TEST_ROOT/current"` 指向 `releases/new-rel`；`restart.log` 有 1 行；输出 `deployed ... (previous release kept at .../old-rel)`。

- [ ] **Step 3: 写失败回退路径测试**

```sh
TEST_ROOT="$(mktemp -d)"
mkdir -p "$TEST_ROOT/releases/old-rel" "$TEST_ROOT/releases/new-rel"
ln -sfn "$TEST_ROOT/releases/old-rel" "$TEST_ROOT/current"
cp /bin/true "$TEST_ROOT/releases/new-rel/mailcrate"
mkdir -p "$TEST_ROOT/releases/new-rel/web/dist"
echo ok > "$TEST_ROOT/releases/new-rel/web/dist/index.html"
STAGE="$(mktemp -d)/2026-08-18-testrel"
mkdir -p "$STAGE/web/dist"
cp /bin/true "$STAGE/mailcrate"
echo ok > "$STAGE/web/dist/index.html"
cp deploy/prod.sh "$STAGE/prod.sh"
cd "$STAGE"
MAILCRATE_ROOT="$TEST_ROOT" \
RESTART_CMD="echo restart >> $TEST_ROOT/restart.log" \
HEALTH_URL="file://$TEST_ROOT/missing-health.json" \
WEB_URL="file://$TEST_ROOT/missing-index.html" \
bash prod.sh
echo "exit=$?"
```
Expected: `exit=1`；`readlink "$TEST_ROOT/current"` 回到 `releases/old-rel`；`restart.log` 有 2 行；输出 `rolled back to .../old-rel`。

- [ ] **Step 4: 写校验失败路径测试**

```sh
STAGE="$(mktemp -d)/bad-rel"
mkdir -p "$STAGE"
cp /bin/true "$STAGE/mailcrate"   # 故意缺 web/dist/index.html
cp deploy/prod.sh "$STAGE/prod.sh"
cd "$STAGE"
MAILCRATE_ROOT="$(mktemp -d)" bash prod.sh
echo "exit=$?"
```
Expected: `exit=1`，错误信息为 `missing .../web/dist/index.html`；目标 releases 目录未被创建。

- [ ] **Step 5: 语法与 shellcheck**

Run:
```sh
bash -n deploy/prod.sh
command -v shellcheck >/dev/null && shellcheck deploy/prod.sh || true
```
Expected: `bash -n` 无输出；shellcheck（若存在）无 error 级问题。

- [ ] **Step 6: 提交**

```bash
git add deploy/prod.sh
git commit -m "deploy: add prod.sh install script with health check and auto-rollback"
```

---

### Task 6: Makefile 与文档

**Files:**
- Modify: `Makefile`（新增 `deploy` 目标）
- Modify: `docs/deployment.md`（更新“更新与回退”章节）

**Interfaces:**
- Consumes: `deploy/dev.sh`、`deploy/prod.sh`。
- Produces: `make deploy` 入口；文档中首次部署=setup.sh、日常升级=make deploy+prod.sh、回退=rollback.sh。

- [ ] **Step 1: Makefile 增加 deploy 目标**

在 `Makefile` 的 `.PHONY` 行加入 `deploy`，并追加：

```make
deploy:
	bash deploy/dev.sh
```

- [ ] **Step 2: 更新 docs/deployment.md 的“更新与回退”章节**

将原“更新与回退”小节替换为：

```markdown
## 日常升级

本地一条命令构建、打包、本地冒烟并上传（需先导出 `DEPLOY_USER` 与
`DEPLOY_HOST`，可选 `DEPLOY_PORT`/`DEPLOY_STAGE`）：

```sh
export DEPLOY_USER=<user>
export DEPLOY_HOST=<host>
make deploy
```

上传完成后按脚本提示在服务器上执行（sudo）：

```sh
sudo bash ~/mailcrate/stage/<版本>/prod.sh
```

`prod.sh` 会校验发布包、安装、切软链、重启并健康检查；失败自动回退上一版本。
回退也可手动使用 `deploy/rollback.sh`（见下）。
```

同时把“首次部署”小节开头的说明改为“`setup.sh` 仅用于全新服务器的首次部署；
日常升级请使用上面的 `make deploy` 流程”。

- [ ] **Step 3: 验证 make deploy 入口与文档一致性**

Run:
```sh
make -n deploy
DEPLOY_USER=x DEPLOY_HOST=y bash deploy/dev.sh --dry-run
```
Expected: `make -n deploy` 打印 `bash deploy/dev.sh`；dry-run 正常输出并结束（退出码 0）。

- [ ] **Step 4: 提交**

```bash
git add Makefile docs/deployment.md
git commit -m "deploy: add make deploy entry and document upgrade flow"
```

---

## Self-Review 结果

- Spec 覆盖：dev.sh（构建/打包/冒烟/rsync 上传/提示）、prod.sh（校验/安装/回退）、Makefile、文档、setup.sh 职责收敛（文档声明）、Docker 预留（参数化）均有对应任务。
- 占位符扫描：无 TBD/TODO，所有代码块为完整实现。
- 类型/名称一致性：`SMOKE_HTTP_PORT`/`SMOKE_SMTP_PORT`/`SMOKE_IMAP_PORT` 在 Task 1/3 中一致；`HEALTH_URL`/`WEB_URL`/`RESTART_CMD` 在 Task 5 的脚本与测试中一致；`MAILCRATE_ROOT`/`CURRENT`/`RELEASES` 命名一致。
- 范围：单计划即可完成，无需拆分。
