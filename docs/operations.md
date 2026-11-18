# Operations Guide

This guide covers the Web control plane plus the SMTP/IMAP protocol layer. It
is not a production-readiness declaration for a general mailbox service.
Thunderbird-style interoperability tests, delivery quota enforcement, IMAP
mutations, and the expiry cleanup worker are implemented.

## Known Limitations

- Password-login rate limiting counts by socket peer address and ignores
  `X-Forwarded-For`, so behind the Caddy reverse proxy every request shares
  the same peer address and the IP counter is effectively global. Username
  limits still apply per account, and GitHub OAuth is the primary login path,
  so the practical risk is low.
- Administrator TOTP has no recovery codes and the TOTP secret is stored in
  the database without application-layer encryption. Keep the administrator
  console on an authenticated private network.

## Deployment Boundary

Build with `make build`. Deploy `build/mailcrate` together with the complete
`web/dist` directory and set `WEB_DIST_DIR` to that directory. Startup must
fail when the bundle, database, bootstrap accounts, or security configuration
cannot be initialized. Redis client construction is lazy: an unreachable
Redis endpoint may not prevent process startup, but readiness must remain
unavailable and session/rate-limited operations must fail closed until Redis
is reachable. Static assets are an explicit deployable artifact; `/api` and
`/health` must never fall through to the SPA.

All application instances are interchangeable. Configure every instance with:

- the same Turso database and migration history;
- the same Redis or Upstash namespace;
- the same `MAIL_DOMAIN`, `SMTP_HOSTNAME`, and `IMAP_HOSTNAME` values;
- compatible Web origin, bootstrap, and security settings.

Keep business state in Turso and shared session/rate-limit state in Redis. Do
not rely on a process filesystem or memory for durable user, batch, mailbox, or
redemption state. Add or remove identical instances behind the load balancer
without moving users. Drain an instance before shutdown and require readiness
before returning it to traffic.

Public Web traffic requires TLS at a hardened reverse proxy such as Caddy.
Restrict the Go listener to the proxy network. The server currently limits
login attempts by socket peer address and does not trust `X-Forwarded-For`.
See "Known Limitations" above for the consequence.

Administrator TOTP (RFC 6238) is implemented and sensitive operations are
recorded in audit events.

## Health, Scaling, and Dependency Failure

- `GET /health/live` checks only whether the HTTP handler is responsive.
- `GET /health/ready` performs bounded libSQL/Turso and Redis pings. It returns
  HTTP 200 only when both shared dependencies are ready; otherwise it returns
  HTTP 503 with sanitized `libsql` and `redis` status labels.
- `GET /metrics` exposes Prometheus text metrics (HTTP request counts, SMTP/IMAP
  connection totals, rejections, and active connections) without requiring a
  session. See `docs/monitoring.md`.
- Both routes keep request IDs, security headers, method checks, and HTTP
  boundary limits without requiring a session or CSRF token.

Scale horizontally by deploying another identical process with the same
configuration and placing it behind the load balancer after readiness succeeds.
Because sessions and durable data are shared, no client affinity is required.
Monitor readiness latency, dependency errors, request saturation, and Redis
rate-limit behavior during every scaling change.

Remove an unready instance from traffic. Turso failure must reject work that
needs durable state; never create a local shadow database. Redis failure must
reject new sessions and rate-limited operations. SMTP quota enforcement fails
closed when Redis is unavailable. Do not bypass authorization, code
consumption transactions, batch limits, or quotas to improve apparent
availability.

Authenticated Turso and Upstash smoke checks must run from the deployment
environment. Never print service URLs, tokens, response headers, or provider
diagnostic payloads into CI logs.

## Backup and Restore Drill

Use Turso point-in-time recovery or snapshots for the durable database. For a
local libSQL deployment, stop writes and use a SQLite-aware snapshot that
includes sidecar state; a raw copy of an active database file is not accepted.
Redis contains ephemeral sessions and rate-limit counters and is not the source
of truth for users, batches, mailboxes, activation codes, or custom capacity.

At least quarterly and before schema changes:

1. Record the application version, migration ledger, snapshot identifier, and
   UTC recovery point without credentials.
2. Restore into an isolated database and isolated Redis namespace.
3. Start the exact built artifact against the restore and require readiness.
4. Verify user and role counts, active-batch uniqueness, batch kinds and expiry,
   mailbox counts and password metadata, activation-code states, and batch
   mailbox_units/sending_units/expiry.
5. Confirm each formal batch expires at the start of the eighth Shanghai date
   after covering its activation date and the following six dates.
6. Exercise login, disposable trial creation, a free formal upgrade, and one
   formal-to-custom or custom-extension redemption, then verify that the
   transaction affected only the intended user and batch.
7. Destroy the isolated restore through the provider's approved process and
   record duration, integrity results, operators, and remediation items.

Drill records must not contain Web or mailbox passwords, plaintext codes,
Turso/Redis credentials, or mail data.

## Secret Rotation

- Session/CSRF secret: deploy a new independent `SESSION_SECRET`. Existing
  CSRF cookies become invalid. To force Web reauthentication, remove only
  bounded `session:*` keys from the dedicated Redis namespace; never flush a
  shared Redis database.
- Activation-code pepper: changing `ACTIVATION_CODE_PEPPER` makes every
  outstanding unit code unverifiable. Disable or abandon old codes,
  rotate during a maintenance window, and issue replacements. Already consumed
  codes remain bound to their user and batch.
- Turso token and Redis credentials: create least-privilege replacements,
  update the deployment secret, roll instances while readiness removes failed
  instances from traffic, verify service behavior, and then revoke old values.
- Bootstrap credentials: changing bootstrap environment variables does not
  replace existing password hashes. A compromised bootstrap account requires
  restricted incident maintenance until a reviewed online password-reset
  workflow exists.
- Mailbox passwords: users can reset individual mailbox passwords through the
  control plane. Operators must not retrieve or log them and must not perform
  unrequested bulk resets.
- TOTP secrets: enrollments are stored in the database and managed through the
  administrator console. Recovery codes and encrypted-at-rest storage are not
  implemented; rotating requires an administrator to disable and re-enroll.

Never reuse secrets across categories. Rotation output must not enter shell
history, issue trackers, chat, build artifacts, frontend variables, or logs.

## Fixed Expiry and Custom Capacity

The authoritative business rules are in
[capacity-model.md](capacity-model.md). Summary:

- Trial: two mailboxes, 24 hours, one sending unit.
- Formal: one mailbox unit (five mailboxes), one sending unit, seven Shanghai
  calendar dates, free from trial.
- Custom: created only from a live formal batch by consuming codes. The formal
  batch and all its mailboxes/messages are permanently deleted; remaining
  formal time is not credited. The new custom batch starts with `U` mailbox
  units, `S` sending units (1–2), and `R` remaining days (1–30).
- Custom quota: per-mailbox hourly `MAILBOX_HOURLY_BASE × S`; batch daily
  `MAILBOX_DAILY_UNIT_BASE × U × S`. `S` is total, so the maximum is 2x.
- Code cost: one code = one `U × S × day`. Creating custom costs `U×S×R`.
  Extending costs `U_new×S_new×R_new - U_current×S_current×R_current`, with
  `U_new ≥ U_current`, `S_new ≥ S_current`, `R_current ≤ R_new ≤ 30`.
- Custom versions have no cumulative lifetime cap; only the target remaining
  days must be at most 30. New U/S applies only to remaining days.
- Unit codes are all-or-nothing inputs. Validate the current formal/custom
  stack, exact code count, code state, target limits, and capacity limits before
  consuming them. A consumed code stays bound to its user and batch; it cannot
  be refunded, moved, or repurposed. Disable unused codes when distribution is
  cancelled or exposure is suspected.
- Expired batches are unavailable and cannot be restored; the cleanup worker
  permanently deletes them and their messages.

The database client pool is capped at 16 open connections and 4 idle
connections; `MaxOpenConns` is a ceiling, not a pre-opened count. The admin
runtime panel shows open/max/idle/wait counts. SQLite/Turso still permits only
one writer, which is serialized in the mail delivery path.

SMTP quotas are enforced in Redis with compensation on storage failure and a
periodic reconciliation worker (`QUOTA_RECONCILE_INTERVAL`, default 30m). Only
advertise limits that match these enforced values.

## Optional asynchronous delivery queue

When `DELIVERY_QUEUE_ENABLED=true`, SMTP validates the sender, recipients, and
quota, then writes the message to the Redis Stream `mailcrate:delivery` and
returns 250. A single worker consumes the stream and persists to Turso.

- Maximum queue length: 10,000; full queue returns a temporary SMTP error.
- Retries: 3 after the first attempt; terminal failures go to
  `mailcrate:delivery:dlq` and release the reserved quota.
- `delivery_id` makes retries idempotent at the `messages.id` level.
- A 30-second long block is used for the worker; the dedicated queue client
  has a 35-second read timeout. Pending entries older than 60 seconds are
  recovered with `XAUTOCLAIM` on the next idle cycle.
- Inspect `XLEN mailcrate:delivery`, `XPENDING`, and
  `XLEN mailcrate:delivery:dlq` during an incident. The queue is empty when
  those are all zero.
- The worker is process-local. Do not enable the queue worker on multiple
  application instances without a leader/only-one-worker policy; the Redis
  consumer group can distribute jobs, but multiple workers would reintroduce
  Turso write contention.
- Turso remains the single writer; the queue improves SMTP response time
  and burst absorption, not write throughput.

Messages are retained for at most 168 hours from `messages.created_at`. A
separate cleanup worker runs every `CLEANUP_INTERVAL` (default 30m) and deletes
older message rows; mailbox copies cascade. Effective retention is the earlier
of batch/mailbox expiry and 7 days, with at most one cleanup interval of delay.
Each run is one indexed DELETE; query count is fixed, row writes scale with the
number of expired messages.

## Audit, Logs, and Alerts

Logs may contain request IDs, UTC timestamps, result categories, latency,
roles, code kinds, and aggregate counts. They must never contain Web or mailbox
passwords, session/CSRF cookies, plaintext codes or peppers, Turso/Redis URLs or
tokens, email subjects, bodies, raw MIME, headers, recipient lists, attachment
data, or credential-bearing provider errors.

Audit events are emitted for login success/failure, logout, TOTP changes, code
generation/disable, formal activation, custom capacity redemption, and mailbox password
resets, and are shown in the administrator console; events are pruned after 90
days. Configuration changes, secret rotation, and restore drills still require
manual records. Alert rules in `deploy/alerts.yml` cover instance availability,
HTTP 5xx rate, and connection-cap pressure; extend them for repeated
authentication failure, capacity exhaustion, and rotation failure. Alert
payloads must not contain secrets or mail content.

## Product and Promotion Boundary

The Web API and administrator UI expose lifecycle and operational metadata
only. They must not add a message list, sender/recipient view, subject, body,
raw MIME, attachment, recovery, or administrator impersonation endpoint.
Promotional or affiliate features remain isolated from mailbox data and must
not disclose addresses, usage history, message metadata, or content.

The protocol layer implements STARTTLS/IMAPS certificates, sender and
same-batch recipient authorization, size and connection bounds, quotas, expiry
boundaries, shared storage, and Thunderbird-style interoperability tests.
Treat any future change to these areas with the same threat-model and
verification review.
