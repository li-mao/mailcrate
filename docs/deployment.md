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

首次部署步骤：

1. 创建专用用户与目录，初始化第一个 `releases/<版本>` 与 `current` 软链；
2. 把环境变量写入 `/etc/mailcrate.env`（`APP_ENV=production`，生产校验要求
   的全部变量，见 `docs/development.md`）；
3. 安装并启动 `deploy/mailcrate.service`：
   `sudo cp deploy/mailcrate.service /etc/systemd/system/ && sudo systemctl enable --now mailcrate`；
4. 配置 Caddy（`deploy/Caddyfile`）并 `systemctl reload caddy`；
5. 用 `curl https://mailcrate.dev/health/ready` 与
   `openssl s_client -starttls smtp -connect smtp.mailcrate.dev:2525` 验证。

说明与注意事项：

- 保留最近 3~5 个版本，旧版本用 `rm -rf /opt/mailcrate/releases/<旧版本>` 清理。
- 本地 `file:` 数据库建议使用绝对路径 `TURSO_URL`，避免数据随版本目录移动；
  生产使用远程 Turso，不受影响。
- 回退只回退代码：迁移均为增量（加表/加列），旧代码可安全运行在新 schema 上。
  若某次发布包含破坏性/不可逆的数据改动，发布前先备份数据库
  （Turso 快照/导出），并谨慎评估“只回退代码”是否足够。

## 组件

- **Caddy**（可选，负责 Web 反代与 HTTP 层安全头）。
- **mailcrate.dev 进程**：监听 HTTP（默认 8080）、SMTP（2525 STARTTLS）、
  IMAP（1143 隐式 TLS）。
- **Turso / Redis**：共享持久化与 Session/配额，与本地开发一致。

## DNS

只需要三条记录（项目不收互联网邮件，不需要 MX）：

- `mailcrate.dev` A → 服务器 IPv4
- `smtp.mailcrate.dev` A → 同一 IP
- `imap.mailcrate.dev` A → 同一 IP

## 证书

使用 certbot 的 DNS-01 挑战签发通配符证书（一条 TXT 记录验证，覆盖
`mailcrate.dev`、`smtp.`、`imap.` 三个主机名）：

```sh
sudo certbot certonly --manual --preferred-challenges dns \
  -d mailcrate.dev -d '*.mailcrate.dev'
```

证书位于 `/etc/letsencrypt/live/mailcrate.dev/`。应用环境变量：

```sh
PROTOCOL_TLS_CERT=/etc/letsencrypt/live/mailcrate.dev/fullchain.pem
PROTOCOL_TLS_KEY=/etc/letsencrypt/live/mailcrate.dev/privkey.pem
```

续期后需要重启应用加载新证书；可在 certbot renew hook 中加入
`systemctl restart mailcrate`。

## Caddy（Web 反代）

参考 `deploy/Caddyfile`：Caddy 复用同一份证书文件，把
`https://mailcrate.dev` 转发到本机 8080。Caddy 只在证书文件变化时需要
reload（`systemctl reload caddy`）。

## systemd

参考 `deploy/mailcrate.service`：以专用用户运行、限制系统调用。
2525/1143 是非特权端口，无需 root 或 `CAP_NET_BIND_SERVICE`。环境变量放在
`/etc/mailcrate.env`（参考 `docs/development.md` 的变量清单，`APP_ENV`
必须为 `production`，并设置生产校验要求的全部变量）。

## 扩容

所有实例共享同一 Turso 数据库和 Redis，Web 层由负载均衡分摊，SMTP/IMAP
由 DNS 轮询或多 A 记录分摊。每实例的协议连接上限独立生效，总容量随实例数
线性增长；配额与批次清理由数据库/Redis 保证一致性，实例间无需协调。
