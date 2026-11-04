# mailcrate.dev

面向开发与软件测试的短期邮件沙箱：用户领取一批临时邮箱，通过 Thunderbird
等客户端在同一批次的邮箱之间使用 SMTP/IMAP 受限收发。Web 控制台只管理
账号、邮箱凭据、批次、容量与连接配置，不展示邮件内容。

本项目不接收互联网邮件、不向公网投递，也不提供 Webmail。需要正式长期邮箱
的用户请引导至商业邮箱服务。

## 快速开始（本地开发）

依赖：Go 1.25+、Node.js 20/22+、Redis（本地或可访问实例）。

```sh
cp .env.example .env        # 填写本地值，参考 docs/development.md
mkdir -p var
redis-server --daemonize yes
set -a && source .env && set +a
make run                    # 构建 Vue 并启动 Web/SMTP/IMAP
```

开发默认监听：Web `:8080`、SMTP `:2525`、IMAP `:1143`（不配 TLS 时以明文
模式运行，仅限本地）。初始账户见 `.env` 的 `BOOTSTRAP_*`。

完整配置与开发说明见 [docs/development.md](docs/development.md)。

## 测试与构建

```sh
make test                   # Go 全包 + Vue 测试
make build                  # 产物 build/mailcrate + web/dist
make deploy                 # 构建→打包→本地冒烟→上传服务器（DEPLOY_* 见 .env）
```

`tests/interop` 用真实协议客户端按 Thunderbird 行为完整走一遍
SMTP/IMAP 流程，改动协议相关代码后务必跑 `go test ./tests/interop`。

线上发布：`make deploy` 上传后，在服务器执行
`sudo bash ~/mailcrate/stage/<版本>/prod.sh`（校验、安装、健康检查，失败自动
回退）。详见 [docs/deployment.md](docs/deployment.md)。

## 文档地图（按阅读顺序）

1. [docs/capacity-model.md](docs/capacity-model.md) —— 试用/正式/自定义版、容量与兑换码的权威业务口径。
2. [docs/development.md](docs/development.md) —— 开发、配置、迁移与测试说明。
3. [docs/deployment.md](docs/deployment.md) —— 生产部署：DNS、证书、Caddy、systemd、扩容。
4. [docs/operations.md](docs/operations.md) —— 运维手册：备份恢复、密钥轮换、容量与审计约定。
5. [docs/monitoring.md](docs/monitoring.md) —— `/metrics` 指标、Prometheus、告警规则。
6. [docs/maintenance.md](docs/maintenance.md) —— 维护手册：分层、迁移、配额、安全、测试与发布速查。
7. [docs/archive/2026-07-31-current-requirements-backup.md](docs/archive/2026-07-31-current-requirements-backup.md) —— 早期需求快照（已归档，以 development.md 为准）。

## 维护说明

- 这是个人维护的公益项目，以“简单、可读、低维护”为优先；一般不做大功能升级。
- 代码分层：`internal/service`（业务）、`internal/quota`（独立配额对账）、
  `internal/store/libsql`（持久化，按 mail/user/batch/audit/capacity 域分文件）、
  `internal/httpapi`（Web API）、`internal/protocol/*`（SMTP/IMAP 适配）。
- 数据库变更：在 `internal/store/libsql/migrations/` 新增下一个版本号 SQL，
  并在 `migrate.go` 注册；迁移文件不可修改历史版本。
- 正式版可免费一键升级；盈利点是加量单位兑换码（管理员生成后线下售卖）的
  销售收入，以及向需要长期邮箱的用户推荐商业邮箱服务。相关操作都记录在
  审计事件中。
