# 部署脚本优化设计（dev.sh / prod.sh）

日期：2026-08-18

## 背景与问题

2026-08-18 线上发布暴露了当前部署流程的四个问题：

1. **打包结构靠手**：本地 `make build` 后手动 scp 到服务器，发布目录的
   `web/dist` 层级放错导致新版本启动即崩溃（`load static web bundle`），
   线上中断且无自动恢复。
2. **setup.sh 被当作升级工具**：它本质是首次部署引导（apt/certbot/Caddy/
   Redis/env/unit 全管），升级时却会无脑部署 stage 里最新的版本目录、覆盖
   `/etc/mailcrate.env`、重启 Redis/Caddy，动作面过大。
3. **无预检**：上传前不校验发布包结构，装完不自动验证健康。
4. **失败不回退**：新版本启动失败后只能手动回退，期间服务持续中断。

## 目标

- 本地一条命令完成：构建 → 打包（结构固定）→ 本地冒烟 → 上传服务器 → 打印
  服务器侧需执行的 sudo 命令。
- 服务器侧一条 sudo 命令完成：校验 → 安装 → 切软链 → 重启 → 健康检查；
  失败自动回退上一版本。
- `setup.sh` 职责收敛为“首次部署”，不再用于日常升级。
- 脚本薄、参数化，为将来的 Docker 部署留出替换点（不实现 Docker 逻辑）。

## 非目标

- 不实现 Docker 镜像/容器部署。
- 不改动应用代码（Go/Vue）。
- 不自动输入 sudo 密码；sudo 步骤保留为交互式执行。
- 不清理历史 release 目录（保留 3~5 个版本由人工/rollback.sh 管理）。

## 组件与职责

### deploy/dev.sh（本地，通过 `make deploy` 调用）

环境变量（均可覆盖）：

- `DEPLOY_USER`、`DEPLOY_HOST`、`DEPLOY_PORT`（默认 22）
- `DEPLOY_STAGE`（服务器上 stage 目录，默认 `mailcrate/stage`，相对用户主目录）
- `SMOKE_HTTP_PORT`（默认 18080）、`SMOKE_SMTP_PORT`（默认 12525）、
  `SMOKE_IMAP_PORT`（默认 11143）
- `REDIS_URL`（冒烟用，默认 `redis://127.0.0.1:6379`）

步骤：

1. `make build`（Web + 二进制）。
2. `VER=$(date +%F)-$(git rev-parse --short HEAD)`；打包到
   `build/release/$VER/`，结构固定为：
   - `mailcrate`（二进制）
   - `web/dist/`（前端产物，强制包含 `index.html`）
   - `prod.sh`（随版本一起上传，保证与代码版本匹配）
3. 本地冒烟：用临时 `file:` 数据库 + 冒烟端口 + 本地 Redis 启动打包后的
   二进制，轮询 `/health/ready` 返回 ok、首页返回 200，然后停止并清理。
   冒烟失败直接退出（退出码非 0），不执行上传。
4. 上传：`ssh mkdir -p $DEPLOY_STAGE/$VER`，优先用 `rsync -z`（压缩、断点
   续传）同步二进制、`web/dist/`、`prod.sh`，没有 rsync 时回退 `scp`。
   发布包整体约 20MB（Go 二进制 + 前端产物），对个人项目完全够快。
5. 打印服务器侧命令：
   `sudo bash ~/mailcrate/stage/$VER/prod.sh`

参数：

- `--skip-smoke`：跳过本地冒烟（仅调试用）。
- `--dry-run`：只打印步骤，不构建/不上传（用于本地验证脚本本身）。

### deploy/prod.sh（服务器端，sudo 执行）

环境变量（均可覆盖）：

- `MAILCRATE_ROOT`（默认 `/opt/mailcrate`）
- `SERVICE`（默认 `mailcrate`）
- `RESTART_CMD`（默认 `systemctl restart $SERVICE`，测试时可替换为桩命令）
- `HEALTH_URL`（默认 `http://127.0.0.1:8080/health/ready`）
- `WEB_URL`（默认 `http://127.0.0.1:8080/`）
- `HEALTH_RETRIES`（默认 15，每 1 秒一次）

步骤：

1. 校验发布包：`mailcrate` 存在且为 ELF 可执行文件；`web/dist/index.html`
   存在。不满足即退出（不安装）。
2. `VER=$(basename $(脚本所在目录))`；`PREV=$(readlink $MAILCRATE_ROOT/current)`。
3. 目标目录 `$MAILCRATE_ROOT/releases/$VER`：若已存在且不是当前/上一版本，
   先删除再安装（支持失败后重跑）；拷贝发布包内容并 `chown -R root:mailcrate`。
4. `ln -sfn` 切换到新版本，执行 `RESTART_CMD`。
5. 健康检查：轮询 `HEALTH_URL`（JSON 含 `"status":"ok"`）和 `WEB_URL` 返回
   200，最多 `HEALTH_RETRIES` 次。
6. 失败：切回 `PREV`，重新执行 `RESTART_CMD`，打印回退信息，退出码非 0。
7. 成功：打印已部署版本，保留旧版本目录（回退入口）。

安全约束：只操作 `MAILCRATE_ROOT` 和重启服务；不写 `/etc/mailcrate.env`、
不碰 Caddy/Redis/证书。以 root 执行时校验目标路径都在 `MAILCRATE_ROOT` 内。

### deploy/setup.sh（保留，职责收敛）

- 保持现有首次部署能力不变；文档明确其只用于全新服务器的首次部署。

### Makefile

- 新增 `deploy` 目标：`bash deploy/dev.sh`。
- `run` / `test` / `build` 保持不变。

### docs/deployment.md

- “更新与回退”章节改为：`make deploy` + 服务器执行
  `sudo bash ~/mailcrate/stage/<版本>/prod.sh`；
- 首次部署仍用 `setup.sh`；
- 回退仍用 `deploy/rollback.sh`。

## 数据流

```text
本地: make build
      → 打包 build/release/<VER>/（mailcrate + web/dist + prod.sh）
      → 本地冒烟（临时库+冒烟端口，/health/ready + 首页 200）
      → scp 上传到服务器 ~/mailcrate/stage/<VER>/
      → 打印: sudo bash ~/mailcrate/stage/<VER>/prod.sh

服务器: prod.sh 校验 → 安装 releases/<VER> → 切软链 → 重启
      → 健康检查 → 失败自动回退 PREV 并退出非 0
```

## 错误处理

- 冒烟失败：`dev.sh` 立即退出，不产生上传动作。
- 上传失败：`dev.sh` 报错退出，服务器状态不变。
- 校验失败：`prod.sh` 不安装直接退出，当前版本不受影响。
- 健康检查失败：自动回退上一版本并重启，尽力恢复服务。
- 回退本身失败：打印紧急人工回退命令
  （`deploy/rollback.sh <PREV>`），退出码非 0。

## 测试方式

- `bash -n deploy/dev.sh deploy/prod.sh` 语法检查；有 shellcheck 时执行。
- `dev.sh`：本地 `--dry-run` 验证步骤输出；`--skip-upload` 验证构建+冒烟
  （依赖本地 Redis）。
- `prod.sh`：用 `MAILCRATE_ROOT=/tmp/...`、`RESTART_CMD` 桩命令、
  `HEALTH_URL` 指向可控的假健康端点，本地验证成功与失败回退两条路径。
- 上线验证：正式执行一次 `make deploy` + `prod.sh`，确认健康检查通过、
  版本目录与软链正确。

## Docker 预留

- `dev.sh` 的“打包+冒烟”将来替换为“构建镜像+本地容器冒烟”；
- `prod.sh` 的“安装+重启”将来替换为“拉镜像+compose up”，健康检查与回退
  逻辑复用；
- 所有路径/命令均通过环境变量注入，Docker 化时只换命令不换骨架。
