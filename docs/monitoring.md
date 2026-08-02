# 监控与告警

MailSendBox 暴露一个零依赖的 Prometheus 文本格式指标端点 `GET /metrics`，随
Web 进程一起提供。当前指标：

- `mailsendbox_http_requests_total{method,status}`：HTTP 请求计数。
- `mailsendbox_smtp_connections_total` / `mailsendbox_imap_connections_total`：协议累计连接数。
- `mailsendbox_smtp_connections_rejected_total` / `mailsendbox_imap_connections_rejected_total`：超连接上限被拒绝的次数。
- `mailsendbox_smtp_active_connections` / `mailsendbox_imap_active_connections`：当前活跃连接数（进程内）。

## Prometheus

参考 `deploy/prometheus.yml` 与 `deploy/alerts.yml`，将二者放入 Prometheus
配置目录（`/etc/prometheus/`），并在全局配置中 `rule_files` 引用告警规则。
告警由 Alertmanager 或任何兼容接收器（企业微信/钉钉 webhook 等）转发。

## Grafana

添加 Prometheus 数据源后建议创建三个面板：

1. **HTTP 请求**：`sum(rate(mailsendbox_http_requests_total[5m])) by (status)`。
2. **协议连接**：`mailsendbox_smtp_active_connections` 与
   `mailsendbox_imap_active_connections`（叠加上限水平线）。
3. **拒绝趋势**：`sum(rate(mailsendbox_smtp_connections_rejected_total[5m]))`
   与 IMAP 同款。

## 证书到期

指标端不包含证书信息；建议在部署机用外部探针（blackbox exporter 或
`openssl s_client` 定时任务）监控 443/587/993 证书剩余有效期，并在剩余 30
天内告警。
