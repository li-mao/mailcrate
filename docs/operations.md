# Operations Guide

This guide covers the current Web control plane. It is not a production
readiness declaration for a mailbox service. SMTP Submission, IMAP,
Thunderbird compatibility, message/MIME processing, attachment rejection,
delivery quota enforcement, protocol TLS, cleanup workers, production TOTP,
complete audit emission, metrics, and alert delivery are not implemented yet.

## Deployment Boundary

Build with `make build`. Deploy `build/mailsendbox` together with the complete
`web/dist` directory and set `WEB_DIST_DIR` to that directory. The application
must fail startup when the bundle, libSQL/Turso, Redis, bootstrap configuration,
or security configuration cannot be initialized. Do not use `go:embed`; static
assets remain an explicit deployable artifact and `/api` and `/health` cannot
fall through to the SPA.

Public Web traffic requires TLS at a hardened reverse proxy such as Caddy.
Restrict the Go HTTP listener to the proxy network interface, reject direct
public access, and preserve the original Host and scheme. The current server
uses the socket peer address for login limiting and does not trust
`X-Forwarded-For`. A reviewed trusted-proxy allowlist and canonical client-IP
parser are mandatory before public deployment; blindly trusting forwarding
headers permits rate-limit spoofing, while treating every request as the proxy
collapses all users into one limit bucket.

Administrator TOTP is a mandatory release gate. It is not implemented in the
current control plane, so the administrator console must not be exposed to the
public Internet. Restrict it to an authenticated private network until TOTP,
recovery procedures, and audited sensitive operations are implemented and
tested.

## Nodes and Capacity

Register every node through the administrator control plane with a globally
unique node ID, SMTP and IMAP hostnames, fixed-user capacity, and the assignment
switch. Capture the returned node secret once in the node's secret store, then
send authenticated health reports. Never log or persist the plaintext response
outside that store.

User capacity counts users with fixed `home_node` assignments, not mailbox
count. Choose only a healthy, assignment-enabled node below its user capacity
for a user's first assignment. The stored `home_node` is permanent for current
and future trial or formal batches. New nodes accept new users only. Existing
users are not automatically moved, and the Web or future protocol servers must
not proxy across nodes. Any migration requires a separately designed,
offline, audited tool and is outside the current release.

The current database stores only the latest health boolean and has no heartbeat
timestamp or automatic expiry. Before operating more than one node, implement
and test this target policy: report every 15 seconds, mark a report stale after
60 seconds, exclude stale nodes from assignment immediately, and expire its
runtime registration after 5 minutes without a valid report while retaining
the durable node and `home_node` records. Until then, operators must explicitly
mark an impaired node unhealthy; automated multi-node assignment is not
production-ready.

## Health and Dependency Failure

- `GET /health/live` is a process-handler check only. It stays independent of
  Turso and Redis and is suitable for deciding whether to restart a wedged
  process.
- `GET /health/ready` executes bounded libSQL/Turso and Redis pings. It returns
  HTTP 200 only when both are ready, otherwise HTTP 503 with only `libsql` and
  `redis` status labels.
- Neither route requires login or CSRF. Both retain security headers, request
  IDs, method handling, and the HTTP boundary limits.

Remove an unready instance from traffic. Turso failure must reject HTTP work
that needs persisted state; do not create a local shadow database. Redis or
Upstash failure must reject new sessions and rate-limited operations. Future
SMTP quota enforcement must also fail closed when Redis is unavailable. Never
bypass quotas, activation transactions, or authorization to improve apparent
availability.

Live authenticated Turso and Upstash smoke checks require deployment-managed
credentials and are deferred in repository verification. Run them from the
deployment environment without printing URLs, tokens, response headers, or
provider diagnostic payloads into CI logs.

## Backup and Restore Drill

Use Turso's point-in-time recovery or snapshot facility for the durable
database. For a local libSQL deployment, stop writes and copy the database plus
its SQLite sidecar files using a SQLite-aware snapshot procedure; a raw copy of
an active file is not an accepted backup. Redis contains ephemeral sessions and
rate-limit state and is not the source of truth for users, batches, mailboxes,
nodes, or activation records.

At least quarterly and before schema changes:

1. Record the application version, migration ledger, snapshot identifier, and
   UTC recovery point without credentials.
2. Restore into an isolated database and isolated Redis namespace.
3. Start the exact built artifact against the restore and require readiness.
4. Verify account counts, fixed `home_node` values, node capacities, active
   batch uniqueness, activation-code states, the two-extension constraint, and
   the 37-day expiry ceiling using metadata only.
5. Exercise login, a disposable trial creation, and an activation transaction,
   then destroy the isolated restore through the provider's approved process.
6. Record duration, integrity results, operators, and remediation items in the
   audit system. Do not include mailbox passwords, activation codes, or mail
   data in the drill record.

## Secret Rotation

- Session/CSRF secret: deploy a new independent `SESSION_SECRET`. Existing CSRF
  cookies become invalid and are reissued. To force Web reauthentication,
  remove only `session:*` Redis keys using an audited, bounded operation; never
  flush a shared Redis database.
- Activation pepper: changing `ACTIVATION_CODE_PEPPER` intentionally makes all
  outstanding codes unverifiable. Schedule a maintenance window, disable or
  abandon old codes, rotate the secret, and generate replacements. Used batch
  state is unaffected.
- Node secret: use the administrator node secret-reset endpoint, deliver the
  new one-time value through the node secret store, update the reporter, and
  confirm the old value fails before returning the node to assignment.
- Turso token and Redis credentials: create least-privilege replacements at
  the provider, update the deployment secret, roll instances while readiness
  removes failures from traffic, verify, then revoke the old credentials.
- Bootstrap credentials: changing bootstrap environment variables does not
  modify existing password hashes. There is no supported online password
  rotation workflow yet. This is a production operations gap; a compromised
  bootstrap account requires restricted incident maintenance and a separately
  reviewed password-reset mechanism before service restoration.
- TOTP keys and recovery codes: no implementation exists. Define encrypted
  storage, enrollment, recovery, revocation, and audit semantics before the
  public administrator release gate can be lifted.

Never reuse secrets across these categories. Rotation output must not enter
shell history, issue trackers, chat, build artifacts, frontend variables, or
logs.

## Retention, Audit, and Alerts

Trial batches expire after 24 hours. Formal batches start at 7 days and may
eventually receive at most two 15-day extensions, with an absolute lifetime of
37 days. The control plane excludes expired batches and mailbox credentials
from active user access, but no cleanup worker is implemented: expired rows may
remain in durable storage and must not be described as permanently deleted.
Extension-code handling, message retention, and cleanup workers remain future
work; do not advertise them as active controls.

Logs may contain request IDs, UTC timestamps, result categories, latency,
roles, node IDs, and aggregate counts. They must never contain Web or mailbox
passwords, session/CSRF cookies, activation codes or pepper, node secrets,
Turso/Redis URLs or tokens, email subjects, bodies, raw MIME, headers,
recipient lists, attachment data, or provider credential-bearing errors.

The schema contains audit-event storage, but complete audit emission and an
operator review UI are not finished. Before production, emit immutable events
for administrator login/TOTP outcomes, node registration and secret rotation,
activation-code generation/disable/redeem, configuration changes, restore
drills, and privileged failures. Alert on repeated authentication failure,
unexpected code generation, node stale/expiry transitions, capacity
exhaustion, readiness failures, cleanup backlog, rotation failure, and audit
pipeline interruption. No alert payload may contain a secret or mail content.

## Product and Promotion Boundary

The Web API and administrator UI expose lifecycle and operational metadata
only. They must never add a message list, sender/recipient view, subject, body,
raw MIME, attachment, recovery, or administrator impersonation endpoint.
Promotional or affiliate business is isolated from mailbox and message data:
disclose the relationship and send no mailbox address, usage history, message
metadata, or content to a provider.

Future SMTP/IMAP releases require their own threat model and verification for
STARTTLS/IMAPS certificates, sender and same-batch recipient authorization,
MIME allowlisting, attachment rejection, size and connection bounds, quotas,
expiration boundaries, and Thunderbird interoperability. Until those plans are
implemented, this control plane is not a complete temporary mail service.
