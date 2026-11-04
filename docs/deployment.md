# 生产部署

## 构建与发布（版本目录 + 软链）

每次发布生成一个独立版本目录，`current` 软链指向当前版本，回退只需切换软链。

在开发机或 CI 上构建：

```sh
make build        # 构建 web 产物 + 二进制（build/mailcrate）
```

服务器目录布局（systemd `WorkingDirectory=/opt/mailcrate/current`）：

```text
/opt/mailcrate/
├── releases/
│   └── 2026-08-10-a584289/      # 每次发布一个目录：mailcrate + web/dist
└── current -> releases/2026-08-10-a584289
```

发布：

```sh
VER=$(date +%F)-$(git rev-parse --short HEAD)
mkdir -p /opt/mailcrate/releases/$VER
cp build/mailcrate /opt/mailcrate/releases/$VER/
cp -r web/dist /opt/mailcrate/releases/$VER/
ln -sfn /opt/mailcrate/releases/$VER /opt/mailcrate/current
sudo systemctl restart mailcrate
```

回退（`deploy/rollback.sh`）：

```sh
deploy/rollback.sh --list                        # 查看可用版本
sudo deploy/rollback.sh 2026-08-09-0e28f9b       # 切回旧版本并重启
```

首次部署（一键脚本，仅用于全新服务器的首次部署；日常升级请用下面的
`make deploy` 流程）：

1. 准备 stage 目录 `/home/<user>/mailcrate/stage/`，放入：
   - 版本目录 `<releases>/<版本>/`（`mailcrate` 二进制 + `web/dist/`）；
   - `env.prod`（生产环境变量，见 `docs/development.md`）；
   - `deploy/setup.sh`、`deploy/Caddyfile`、`deploy/mailcrate.service`；
2. 执行 `sudo bash /home/<user>/mailcrate/stage/setup.sh`，脚本会自动：
   - 安装 certbot 与 Caddy（Debian 13 无 Caddy 软件源，使用 GitHub release 二进制）；
   - 用 HTTP-01 为三个域名签发 Let's Encrypt 证书；
   - 给服务用户开放证书读取权限并写入续期钩子；
   - 建 `/opt/mailcrate/releases/<版本>` 与 `current` 软链、写 `/etc/mailcrate.env`；
   - 安装并启动 Caddy 与 mailcrate（systemd）。

验证：

```sh
curl https://mailcrate.dev/health/ready
openssl s_client -starttls smtp -connect smtp.mailcrate.dev:2525 -servername smtp.mailcrate.dev
openssl s_client -connect imap.mailcrate.dev:1143 -servername imap.mailcrate.dev
```

登录可用 `admin` 或 `user1` 从 `https://mailcrate.dev` 验证。

## GitHub OAuth 登录

访客通过 GitHub 登录，四个固定账号（admin/user1-3）继续用密码走隐藏入口
`/login`。首次部署后在 GitHub 注册一个 OAuth App：

1. GitHub → Settings → Developer settings → OAuth Apps → New OAuth App；
2. Homepage URL 填 `https://mailcrate.dev`；
3. Authorization callback URL 必须填 `https://mailcrate.dev/api/v1/auth/github/callback`；
4. 记下 Client ID 与 Client Secret（Secret 只写进服务器，不要提交到仓库）。

在服务器 `/etc/mailcrate.env` 追加（然后 `sudo systemctl restart mailcrate`）：

```sh
GITHUB_CLIENT_ID=<client-id>
GITHUB_CLIENT_SECRET=<client-secret>
```

两个变量必须同时设置或同时留空。未设置时首页按钮回退为“登录控制台”，
访客无法自助注册。首次 GitHub 登录会自动创建普通用户（角色 user），
用户名取 GitHub login，重名时追加 `-2`、`-3` 后缀；同一 GitHub 账号再次
登录会回到同一本地账号。OAuth state 存 Redis 10 分钟、一次性使用。

## 日常升级

本地一条命令完成构建、打包、本地冒烟并上传（需先导出 `DEPLOY_USER` 与
`DEPLOY_HOST`，可选 `DEPLOY_PORT`/`DEPLOY_STAGE`/`SSH_OPTS`）：

```sh
export DEPLOY_USER=<user>
export DEPLOY_HOST=<host>
export DEPLOY_PORT=<ssh-port>          # 默认 22；本服务器使用 9922
# 本机 ssh_config 异常时可用：export SSH_OPTS="-F /dev/null"
make deploy
```

上传完成后，按脚本提示在服务器上执行（sudo）：

```sh
sudo bash ~/mailcrate/stage/<版本>/prod.sh
```

`prod.sh` 会校验发布包、安装、切软链、重启并做健康检查；失败自动回退上一
版本。回退也可手动使用 `deploy/rollback.sh`（见下）。上传优先使用
`rsync -z`（服务器需安装 rsync），否则自动回退 `scp -C`；`make build`
产出的二进制仅去除 DWARF 调试信息（`-w`）以减小体积，保留符号表，panic
堆栈仍可读。

说明与注意事项：

- 保留最近 3~5 个版本，旧版本用 `rm -rf /opt/mailcrate/releases/<旧版本>` 清理。
- 本地 `file:` 数据库建议使用绝对路径 `TURSO_URL`，避免数据随版本目录移动；
  生产使用远程 Turso，不受影响。
- 回退只回退代码：迁移均为增量（加表/加列），旧代码可安全运行在新 schema 上。
  若某次发布包含破坏性/不可逆的数据改动，发布前先备份数据库
  （Turso 快照/导出），并谨慎评估“只回退代码”是否足够。
- 服务用户必须能读取证书私钥：`deploy/setup.sh` 会把 `/etc/letsencrypt/archive/<域名>/`
  目录设为 750、`.pem` 文件设为 640 且属组为 `mailcrate`，续期钩子会保持这些权限；
  手动配置时不要漏掉这一项。

## 组件

- **Caddy**（可选，负责 Web 反代与 HTTP 层安全头）。
- **mailcrate.dev 进程**：监听 HTTP（默认 8080）、SMTP（2525 STARTTLS）、
  IMAP（1143 隐式 TLS）。
- **Turso / Redis**：共享持久化与 Session/配额。生产校验要求
  `TURSO_URL` 为远程 `libsql://`（或 `https://`）地址、`REDIS_URL` 为 `rediss://`
  （TLS）；本地 `file:` 库与明文 `redis://` 仅限开发模式。
  应用对远程 Turso 会自动跳过本地 SQLite 的 PRAGMA 初始化。

## DNS

只需要三条记录（项目不收互联网邮件，不需要 MX）：

- `mailcrate.dev` A → 服务器 IPv4
- `smtp.mailcrate.dev` A → 同一 IP
- `imap.mailcrate.dev` A → 同一 IP

## 证书

一键脚本使用 certbot 的 HTTP-01 挑战（standalone）为三个域名签发证书，
需要 80 端口空闲且 DNS 已指向本机：

```sh
sudo certbot certonly --standalone --non-interactive --agree-tos -m <邮箱> \
  -d mailcrate.dev -d smtp.mailcrate.dev -d imap.mailcrate.dev
```

如需通配符（`*.mailcrate.dev`），可改用 DNS-01 挑战（一条 TXT 记录验证）。
证书位于 `/etc/letsencrypt/live/mailcrate.dev/`（归档在
`/etc/letsencrypt/archive/mailcrate.dev/`）。应用环境变量：

```sh
PROTOCOL_TLS_CERT=/etc/letsencrypt/live/mailcrate.dev/fullchain.pem
PROTOCOL_TLS_KEY=/etc/letsencrypt/live/mailcrate.dev/privkey.pem
```

续期后需要重启应用加载新证书；`deploy/setup.sh` 已配置 renew hook，
它会先恢复证书文件权限，再重启 `mailcrate`、`caddy`（及本地 Redis）。

由于证书由 certbot 的 standalone 模式续期，续期时 80 端口必须空闲：
`deploy/setup.sh` 会向 `/etc/letsencrypt/renewal/mailcrate.dev.conf` 写入
`pre_hook = systemctl stop caddy` 和 `post_hook = systemctl start caddy`，
续期前暂停 Caddy、完成后恢复。不要再让其他常驻进程占用 80 端口。

## Caddy（Web 反代）

参考 `deploy/Caddyfile`：Caddy 复用同一份证书文件，把
`https://mailcrate.dev` 转发到本机 8080。Caddy 只在证书文件变化时需要
reload（`systemctl reload caddy`）。`deploy/setup.sh` 会在 Debian 13 上从
GitHub release 安装 Caddy 二进制并注册 systemd 单元（官方 apt 仓库尚未覆盖 trixie）。

## systemd

参考 `deploy/mailcrate.service`：以专用用户 `mailcrate` 运行、限制系统调用。
`WorkingDirectory=/opt/mailcrate/current`，2525/1143 是非特权端口，无需 root 或
`CAP_NET_BIND_SERVICE`。环境变量放在 `/etc/mailcrate.env`（640 root:mailcrate，
参考 `docs/development.md` 的变量清单，`APP_ENV` 必须为 `production`，
并设置生产校验要求的全部变量）。

## 扩容

所有实例共享同一 Turso 数据库和 Redis，Web 层由负载均衡分摊，SMTP/IMAP
由 DNS 轮询或多 A 记录分摊。每实例的协议连接上限独立生效，总容量随实例数
线性增长；配额与批次清理由数据库/Redis 保证一致性，实例间无需协调。
