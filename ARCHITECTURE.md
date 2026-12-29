# GM Ledger architecture

**Decision:** one application and one product release, deployed in two processes. A campaign can opt out of processing. That is not a second product or an alternate campaign registry. Preserve the ability to play and schedule when the machine that processes recordings is off.

```text
Players, GMs, operators ── HTTPS ──> Go application server ──> PostgreSQL
                                  │          │
                   embedded React client     ├── Discord OAuth / interactions / bot
                                             └── authenticated work and review API
                                                        ▲
                            worker-initiated HTTPS only │
                                             Go worker ─┬── private SQLite + spool
                                                        ├── campaign directories + sources
                                                        └── recording, model and bridge clients
```

## Placement and failure boundaries

| Always-on public host, shared CPU | Private worker, higher CPU and storage |
| --- | --- |
| Serve versioned static assets, sign-in, roles, campaign settings, roster, schedule, attendance, reminder timers and API | Outbound authenticated requests from a dynamic address. No public listener, inbound firewall rule, database password or public storage share |
| Small durable records, job requests, ownership, safe progress, approval metadata, canonical title/teaser, notification outbox and Discord receipts | Recording acquisition, safe archive reads, mapping, indexing and document search, model orchestration, working edits, render, file journal and private receipts |
| No PDF generation, parsing of books, source synchronization, transcript storage, AI inference or generic file browser | No calendar ownership, Discord bot token, independent administrator registry or alternate configuration authority |

Keep the public interface and PostgreSQL together. Use a resource-limited application process and bounded DB pool, response sizes, upload concurrency, statement timeouts and SSE connections. Prefer direct worker acquisition over relay of large recordings. Check actual game-night contention before increasing limits. If the public host is saturated, shed or defer background work first. Never run a fallback processor there.

If the home site loses power, the public app keeps accepting schedule changes and queuing work. Show last contact, pending work and last verified stage. Private review, discovery and publication may be unavailable. Never show a cached result as live. If the public host fails, the worker saves settled local results, starts no new external operations, reconnects and revalidates. No two-way DB replication. See [protocol](docs/protocol.md) for recovery.

## Repository shape when implemented

```text
cmd/server/           Go public entry point, serves built assets
cmd/worker/           Go private entry point, no public web app
internal/             small domain packages as needed, shared job contracts here
migrations/           ordered, checksummed PostgreSQL SQL and separate worker revisions
web/                  React, plain JS/JSX, CSS, Vite, browser checks
contracts/            versioned HTTP/event definitions and synthetic examples
integration/          disposable cross-process acceptance harness
deploy/               packaging and example settings without actual destinations
docs/                 decisions, contracts, operations, parity evidence
```

Use one Go module, pinned supported toolchain compatible with the baseline worker, Go HTTP server and standard library first, a maintained PostgreSQL driver, SQL transactions and constraints. No Express, Prisma or Node runtime in production. Reuse worker SQLite and proven libraries. React JavaScript ES modules, not TypeScript. Node is build/test tooling only. Build the web bundle once and embed in the Go server. Pin dependencies, retain GPL notices and verify required third-party notices in both artifacts. No mandatory broker, Kubernetes, third daemon, external indexing service, VTT login, Obsidian plugin or Google Calendar dependency.

One release identifies commit, client build, server, worker, protocol ranges, reader and schema versions. Package the server separately from a native worker and optional worker container. A local pair may run on one host using identical boundaries. Health reports distinguish ready server, reachable database, connected worker, accessible documents and delivery readiness. Unavailable worker is a degraded capability, not a reason to restart the server. Block incompatible claims visibly. Maintain at least one rollback-compatible schema window during rolling upgrades. Do not rewrite frozen historical inputs on upgrade.

## Authority and information flow

1. An operator selects a campaign and date in one UI. There is one shared Configure form, one cast editor and one session detail. The server checks authorization and writes settings, change revision and audit together.
2. A request for work references immutable IDs. The worker resolves the selected folder under a local grant, not by evaluating a path supplied by a browser. The cast comes from PostgreSQL via the server. Snapshot settings, cast, recording, document inputs and model revision. Pin eligible library revisions at analysis. Snapshots are evidence, never another editable registry.
3. Only reduced state returns to the general application. A private operator can open the worker's review tools through the same UI. That needs an explicit private data channel, not a public preview endpoint. The proposed transient relay trusts the application server with in-flight content. No claim of end-to-end privacy from that host. Operator acceptance is required before enabling real data. Otherwise keep that feature off and design a private path separately.
4. Release is a distinct decision bound to an exact edition and destinations. Server owns next-session changes and Discord. Worker owns files and any enabled Foundry bridge action. Durable matching receipts coordinate both. Delivery cannot be inferred from an accepted draft.

## Security and operating policy

Use TLS, independent per-environment service identities with least privilege, immutable account IDs, server-side sessions, rotation/revocation, CSRF and origin checks. Separate OAuth secrets, signing verification keys and bot credentials from worker API, model and recording secrets. Keep secrets, local allowlists, caches, backups and state out of both checkout and synchronized folders. No secrets in job data, client JS, query strings, errors or telemetry. Logs use opaque IDs, stage codes, duration, counts and safe categories. Monitor worker last seen, queue age, frozen jobs, pending sends, disk reserve, DB waits and backup age. Audit real and effective actors without logging private content.

Test and production have distinct credentials, databases, job namespaces, endpoints, state directories, document identities and host grants. Never make a database flag the only safeguard. The [migration runbook](docs/migration.md) specifies what must remain blocked until an explicit cutover.
