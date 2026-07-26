# Temporary Mail Sandbox Design

## 1. Purpose

Build a lightweight, public-facing temporary email sandbox for software testing. Users obtain short-lived mailbox batches and use Thunderbird over SMTP and IMAP. The web application manages accounts and lifecycle only; it never displays email content.

The service is intentionally not a general-purpose email provider. Mail can only be exchanged between mailboxes in the same batch. It does not receive mail from the Internet, deliver mail to external domains, support attachments, or retain expired mail.

The initial capacity target is one server with 1 CPU core and 1 GB RAM, serving about 100 active users and roughly 500 formal mailboxes. The design permits simple horizontal expansion without requiring a distributed mail platform.

## 2. Product boundaries

### Included

- Vue 3 web console.
- Go HTTP API, authenticated SMTP Submission service, restricted IMAP service, and lifecycle cleanup worker.
- Turso/libSQL for durable data.
- Upstash Redis for sessions, authentication throttles, quotas, and short-lived coordination.
- One administrator account and three ordinary test accounts at launch.
- Trial and formal mailbox batches.
- One-time formal activation codes.
- Future 15-day extension codes, limited to two extensions per formal batch.
- `INBOX`, `Sent`, and `Trash` in Thunderbird.
- Plain text, HTML, and `multipart/alternative` messages.
- Fixed user-to-node ownership for future horizontal expansion.

### Explicitly excluded

- Direct user registration.
- Receiving Internet mail, sending Internet mail, MX handling, or listening on public SMTP port 25.
- Webmail or any web API that returns message subjects or bodies.
- Attachments, inline images, binary MIME parts, drafts, custom folders, aliases, custom domains, server-side full-text search, spam filtering, or mail recovery.
- Automatic user migration, distributed consensus, cross-node mail proxying, or a general-purpose mail-server control plane.
- Extensions beyond 37 days.

Future GitHub login may bind a GitHub identity to an existing application user. It does not change the mailbox, batch, or node-ownership model.

## 3. Architecture

The recommended implementation is a single Go application plus a Vue 3 static frontend.

The Go application exposes four bounded components:

1. **HTTP API** — authenticates web users, manages mailbox batches and redemption codes, returns Thunderbird configuration, and exposes administrator operations.
2. **SMTP Submission** — accepts authenticated mail only, validates all sandbox rules, applies quotas, and stores successful deliveries.
3. **Restricted IMAP** — provides the minimum Thunderbird-compatible behavior for `INBOX`, `Sent`, and `Trash`.
4. **Lifecycle worker** — expires batches and deletes their mail, accounts, and related state using idempotent jobs.

The components share domain services for authentication, batch policy, quota policy, node ownership, and storage. Protocol adapters must not duplicate these rules.

Turso stores durable records: users, external identities, nodes, batches, mailboxes, password hashes, redemption codes, messages, folders, flags, expiry jobs, and audit events. Upstash stores web sessions, authentication-failure counters, SMTP quota counters, and short-lived coordination keys.

The initial deployment has one node named `node-01`. All ordinary users have `home_node=node-01`.

## 4. User roles and authentication

### Initial users

- One administrator account, which cannot create or use mailbox batches.
- Three ordinary test accounts, which receive mailbox batches.
- Direct registration is disabled.

Bootstrap credentials are supplied through server-side secrets or a one-time initialization command. On first initialization, the service writes only Argon2id password hashes to Turso. Bootstrap plaintext passwords must not be logged.

Web authentication uses server-side sessions stored in Upstash. Session cookies are `HttpOnly`, `Secure`, and `SameSite`. State-changing requests require CSRF protection. CORS is restricted to the configured web origin.

SMTP and IMAP use individual mailbox addresses and mailbox passwords. Web credentials never authenticate mail protocols. A generated mailbox password is shown once. The old password cannot be retrieved; a user may reset an individual mailbox password without changing the address, stored mail, batch type, or expiry.

Administrator authorization is separate from ordinary-user authorization. Production administration should require TOTP as a second factor. Sensitive administrator actions generate audit events.

## 5. Batch lifecycle

Each ordinary user may have at most one live batch. Batch creation and transitions are serialized per user and protected by database uniqueness constraints.

### Trial batch

- Created lazily when an authenticated ordinary user opens or refreshes the console and has no live batch.
- Contains exactly two mailboxes.
- Expires exactly 24 hours after creation.
- Cannot be extended.
- Cannot be voluntarily destroyed merely to refresh its quota.
- Can only be replaced early by successfully redeeming a formal activation code.

When a trial expires, its mailboxes and messages become inaccessible immediately. Cleanup permanently deletes them. The service does not create another trial in the background; the next authenticated console access creates a new one.

### Formal batch

- Created by atomically redeeming a valid, unused formal activation code.
- Replaces and permanently destroys the current trial batch.
- Contains exactly five mailboxes.
- Initially expires seven days after creation.
- Cannot be voluntarily destroyed or regenerated.
- An expired formal batch cannot be restored or extended.

The first release exposes activation codes only. The data model reserves a 15-day extension-code type for a later release. Each successful extension adds 15 days to the current expiry. A formal batch may use at most two extension codes:

- Initial term: 7 days.
- After one extension: 22 days total.
- After two extensions: 37 days total.

The service enforces both `extension_count <= 2` and `expires_at <= created_at + 37 days` in domain logic and database constraints where practical. No administrator operation may bypass the limit.

After a formal batch expires and is deleted, the user's next authenticated console access creates a new trial batch.

### Redemption transactions

Activation and extension codes are random, one-time values stored as secure hashes. Each code records its type, status, creation time, optional expiry, redemption user, and redemption time.

Formal activation is one atomic operation: validate and consume the code, invalidate the trial, delete the trial mailboxes and messages, and create the formal batch and its five mailboxes. Either every change commits or none does. Invalid, expired, disabled, or already-used codes leave the current batch unchanged.

## 6. Mailbox identity and node ownership

Mailbox local parts are UUIDs with a database uniqueness constraint. The email domain is configurable. A development address may look like `uuid@mail.test`; a production address may use a real subdomain.

Email address domain and protocol hostname are separate. A future multi-node deployment can retain one email domain while showing a node-specific Thunderbird hostname:

```text
Email: uuid@mail.example.com
IMAP: node-01.mail.example.com
SMTP: node-01.mail.example.com
```

Each user has a stable `home_node`; all current and future batches and mailboxes for that user belong to that node. Each protocol request validates node ownership. A node must reject users assigned elsewhere and direct them, through the web console, to the correct hostname.

Expansion uses a fixed-ownership, add-only model:

- New nodes receive new users.
- Existing users are not automatically migrated.
- No cross-node mail proxy is required.
- An administrator-only offline migration tool may be designed later if operationally necessary.

Initially all nodes may share Turso and Upstash. At larger scale, each node may receive a separate Turso database while a small central directory retains only user-to-node mapping. This later isolation prevents a compromised node credential from reading mail assigned to another node.

## 7. SMTP behavior

Production exposes authenticated SMTP Submission on port 587 with STARTTLS. It does not expose public port 25, query MX records, accept unauthenticated mail, or connect to external SMTP servers. Development may explicitly enable a non-TLS listener on a non-privileged port such as 1587.

A submission succeeds only when all conditions hold:

1. The mailbox authenticates successfully and its batch is active.
2. The authenticated mailbox belongs to the current node.
3. The envelope sender exactly matches the authenticated mailbox.
4. Every recipient is an active mailbox in the same batch.
5. The number of recipients does not exceed four.
6. The complete raw message is at most 16 KiB.
7. Decoded text bodies total at most 2 KiB.
8. The MIME structure is allowed and contains no attachment or inline binary content.
9. Account and batch quotas permit every recipient delivery.
10. Turso durably commits every delivery.

The transaction is all-or-nothing. It never partially delivers to a recipient list. Failed validation, quota checks, or storage operations do not consume quota.

One successfully delivered recipient copy consumes one quota unit. A message sent to four eligible recipients consumes four units.

### Quotas

Trial batch:

- Each sender: at most 5 units per UTC clock-hour bucket (for example, 10:00:00 through 10:59:59 UTC).
- Entire batch: at most 20 successful units during its lifetime.

Formal batch:

- Each sender: at most 15 units per UTC clock-hour bucket.
- Entire batch: at most 100 successful units per UTC day.

Upstash updates quotas atomically. Quota capacity must be reserved consistently with database delivery so that concurrency cannot exceed a limit. The implementation plan must define rollback or reconciliation for the rare case where quota reservation succeeds and durable delivery fails.

If Upstash is unavailable, SMTP defaults to rejecting submissions. It never sends without quota enforcement.

## 8. Message format policy

Allowed content types are:

- `text/plain`
- `text/html`
- `multipart/alternative` containing only allowed text parts

Common transfer encodings and character sets may be decoded, with UTF-8 used internally where normalization is required. Decoded body sizes are summed across all text parts.

Attachments, `multipart/mixed`, inline images, binary MIME parts, nested unsupported multiparts, and malformed structures are rejected. Parsing is whitelist-based and fail-closed. The raw-message limit is enforced while reading SMTP data, before unbounded allocation. Header count, individual line length, command length, connection count, concurrent connections, and idle duration also receive conservative limits.

HTML is stored and returned only through IMAP. No HTTP endpoint returns it, and the web console never renders it.

## 9. IMAP behavior

Production exposes IMAPS on port 993. Development may explicitly enable a non-TLS listener on a non-privileged port such as 1993.

The implementation supports the minimum command and state subset required by the targeted Thunderbird version for:

- Authentication.
- Listing and selecting `INBOX`, `Sent`, and `Trash`.
- Fetching messages and flags.
- Marking messages read or unread.
- Moving messages between the three folders.
- Marking and permanently deleting messages.
- Appending Thunderbird's sent copy to `Sent`.

Users cannot create, rename, or delete folders. Drafts and server-side full-text search are not supported. SMTP does not create a second sent copy; Thunderbird is responsible for `APPEND` to `Sent`.

Every command revalidates batch activity at an appropriate boundary. If a batch expires during a connection, the next command is rejected and the connection is closed. An expired batch cannot authenticate.

## 10. Web console and administration

The ordinary-user console displays:

- Batch type and lifecycle status.
- Creation and expiry times.
- Mailbox addresses.
- One-time generated passwords or password-reset actions.
- Quota usage and limits.
- Node-specific Thunderbird server, port, and TLS settings.
- Formal activation-code entry.
- Clearly labelled future commercial-email referral links.

It does not display message lists, senders, recipients, subjects, bodies, or raw mail.

The administrator console displays operational metadata only:

- Users, status, role, and assigned node.
- Batch type, timestamps, aggregate quotas, and extension count.
- Node health.
- Activation-code generation and disabling.
- Future extension-code generation and disabling.
- Security audit events.

Administrators cannot read mail content, recover expired mail, edit messages, exceed the extension limit, or impersonate mailbox protocol sessions.

Referral features remain separate from email data. The UI identifies affiliate relationships, and the service does not disclose mailbox or message data to commercial providers.

## 11. Security model

The design minimizes attack surface rather than claiming absolute absence of vulnerabilities.

Primary controls include:

- No Internet mail path and no open relay behavior.
- TLS for all production web and mail protocols.
- Exact sender authentication and same-batch recipient authorization.
- Strict raw-message, decoded-body, recipient, command, connection, concurrency, and timeout limits.
- Fail-closed MIME parsing.
- Argon2id password hashing and one-time credential display.
- IP-level and account-level throttling for Web, SMTP, and IMAP authentication failures.
- Strict CORS, CSRF protection, CSP, secure cookies, request-body limits, and output encoding.
- Parameterized database access and centralized authorization checks.
- Least-privilege Turso and Upstash credentials stored only as deployment secrets.
- Metadata-only logs that exclude passwords, message subjects, and bodies.
- Idempotent cleanup scoped by batch, user, and node.
- UTC timestamps for all policy decisions.
- Dependency scanning, static analysis, protocol fuzzing, and backup/restore exercises.

The system must not make outbound requests based on message content, URLs, headers, or recipients. This prevents messages from becoming an SSRF mechanism.

## 12. Failure handling

- **Turso unavailable:** HTTP operations requiring data, SMTP, and new IMAP operations return temporary-unavailable errors. The service does not create a local shadow store.
- **Upstash unavailable:** new web sessions and SMTP submissions fail closed. An already authenticated IMAP session may continue reading if Turso is available and batch validity can be confirmed.
- **Node mismatch:** mail authentication is rejected. The web console provides the correct configured hostname; protocol services do not proxy across nodes.
- **Batch expiry:** protocol access stops immediately at the next command boundary. Cleanup permanently removes associated state.
- **Cleanup retries:** jobs are idempotent and narrowly scoped, so retries cannot delete another batch.
- **Concurrent redemption:** database constraints and transactions permit a code to be consumed once and a user to have one active batch.
- **Partial quota/storage failure:** the implementation must reconcile quota reservations without permitting quota bypass or duplicate delivery.

Protocol errors should distinguish permanent policy rejection from temporary dependency failure so Thunderbird does not misleadingly report success.

## 13. Deployment

The Vue 3 application is built as static assets and may be served by the Go service or a small reverse proxy such as Caddy. Caddy can terminate HTTPS and manage web certificates. The Go process terminates SMTP STARTTLS and IMAPS using configured certificates.

Recommended production ports:

- HTTPS: 443
- SMTP Submission with STARTTLS: 587
- IMAPS: 993

Recommended development ports:

- HTTP: 8080
- SMTP: 1587
- IMAP: 1993

Development can use addresses under `mail.test`. Thunderbird on the same machine may connect to `localhost`; a different LAN machine must use the server's LAN address or an internal DNS/hosts mapping. Development plaintext mode must require an explicit configuration flag and must never be enabled by the production configuration.

Required configuration categories include public origins, email domain, node ID, protocol hostnames and ports, TLS certificates, Turso URL/token, Upstash TLS or REST credentials, session secrets, bootstrap users, and security limits. Secrets are never compiled into frontend assets or committed to version control.

Health endpoints separately report process liveness and dependency readiness. Operational metrics include active connections, authentication failures, accepted and rejected submissions by reason, quota rejections, dependency latency, cleanup backlog, and node-assigned users. Metrics do not include mail content.

## 14. Testing strategy

### Unit tests

- Trial creation and lazy regeneration.
- One-active-batch invariant.
- Atomic trial-to-formal transition.
- Code uniqueness, disabling, expiry, and concurrent redemption.
- Seven-day initial term, two 15-day extensions, and the 37-day hard ceiling.
- Trial and formal quota calculations.
- Node-ownership authorization.
- Expiry and cleanup using an injected clock.

### SMTP integration tests

- Correct authentication and sender matching.
- External recipient and cross-batch rejection.
- Multi-recipient all-or-nothing delivery and quota-unit accounting.
- Raw size, decoded size, recipient count, MIME, attachment, line, timeout, and concurrency limits.
- Turso and Upstash failure behavior.
- Concurrent submissions at quota boundaries.

### IMAP integration tests

- Thunderbird-required authentication and capability behavior.
- `INBOX`, `Sent`, and `Trash` listing and selection.
- Fetch, flags, move, deletion, expunge, and sent-message append.
- Folder-creation rejection.
- Expiry during an active connection.
- Node mismatch.

### HTTP and frontend tests

- Role separation, CSRF, CORS, cookie, CSP, and authorization behavior.
- Ordinary-user isolation.
- Administrator actions and audit events.
- Absence of any web endpoint or component that exposes mail content.
- Correct one-time password display and reset flow.
- Correct node-specific Thunderbird instructions.

### Security and compatibility tests

- Fuzz SMTP commands, message parsing, MIME parsing, and selected IMAP commands.
- Run static analysis and dependency vulnerability scans in CI.
- Test authentication throttling and resource-exhaustion limits.
- Verify that the application never attempts external SMTP or URL connections from message input.
- Perform an end-to-end test with the targeted Thunderbird version: authenticate two same-batch accounts, exchange messages, save sent mail, change flags, move to trash, delete, and confirm cross-batch rejection.

### Capacity test

Run a representative workload on 1 CPU core and 1 GB RAM with 100 active users and approximately 500 formal mailboxes. Record protocol latency, memory, connection limits, Turso latency, Upstash operations, and cleanup behavior.

## 15. Acceptance criteria

- An ordinary user's first authenticated console access creates exactly two 24-hour trial mailboxes.
- A trial sender is limited to 5 recipient-delivery units per hour and its batch to 20 lifetime units.
- A valid activation code atomically destroys the trial and creates exactly five seven-day formal mailboxes.
- A formal sender is limited to 15 units per hour and its batch to 100 units per UTC day.
- Future extension codes can add 15 days at most twice; no batch can exceed 37 days.
- Only active mailboxes in the same batch can exchange mail.
- External addresses, cross-batch recipients, spoofed senders, attachments, unsupported MIME, raw mail over 16 KiB, and decoded bodies over 2 KiB are rejected.
- Thunderbird can use the required operations for `INBOX`, `Sent`, and `Trash`.
- Expired batches cannot authenticate or be recovered, and their data is permanently deleted.
- The web application and administrator cannot read email content.
- A single low-resource node meets the stated capacity target.
- Adding a node does not require changing mailbox semantics: new users receive a fixed `home_node`, and existing users remain in place.

## 16. Deliberate simplicity

This product ends at temporary, isolated testing mailboxes plus clearly disclosed commercial-email referrals. It does not evolve into a full email provider. New features must be rejected if they require Internet mail exchange, permanent mail, attachment handling, webmail, automatic cross-node movement, or administration of user message content.
