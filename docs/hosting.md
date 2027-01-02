# Hosted operations runbook

This runbook describes the hosted runtime implemented by the current code. It is an operational guide, not a record of a deployment, drill or completed verification. All hosts, accounts, paths, identifiers and credentials below are generic placeholders. Use non-root service accounts and keep private configuration out of the repository and synchronized folders.

## Hosted shape and current boundaries

Hosted mode is two processes with distinct trust boundaries:

- `server serve` serves the embedded web client and API on a loopback HTTP listener behind a TLS reverse proxy, and owns the PostgreSQL connection.
- `worker` has no inbound listener and no database credentials. It makes outbound HTTPS requests to the server, polls for work and sends heartbeats.

The server sandbox and worker sandbox are separate, owner-only directories even when both processes run on one host. The worker can read its configured source directory and, when managed drafts are enabled, its own private configuration and state directories. It must not be able to read the server sandbox, PostgreSQL socket, OAuth secret files or server environment file.

Hosted mode rejects specific named synthetic variables when set, not every possible rehearsal or fake-only variable. Server rejects `LEDGER_SYNTHETIC_EDITORIAL`, `LEDGER_PROVIDER_ORIGIN`, `LEDGER_DISCORD_SYNTHETIC_PUBLIC_KEY`, `LEDGER_DISCORD_SYNTHETIC_APP_ID`, `LEDGER_EDITORIAL_DRIVE_TEST_ORIGIN`, `LEDGER_EDITORIAL_DRIVE_TEST_TOKEN_ORIGIN`. Worker rejects those plus `LEDGER_EDITORIAL_MODEL_SETTINGS`, `LEDGER_EDITORIAL_PREFLIGHT`, `LEDGER_WORKER_TOKEN`, `LEDGER_M4_REHEARSAL`, `LEDGER_M4_REHEARSAL_ENV`, and rejects `LEDGER_EDITORIAL_MODEL_ENDPOINT`/`LEDGER_EDITORIAL_CREDENTIAL_ENV` unless hosted managed editorial is enabled. Do not set any other synthetic, rehearsal or fake-only configuration in hosted deployments. There is no hosted fake sign-in provider or test bypass. Hosted `serve` uses the configured Discord OAuth credential files and callback at `https://<host>/auth/callback`.

Every active campaign requires scheduling, its folder, cast, transcription and summaries, Discord recap and reminders; installation opt-ins gate effects and are not campaign types. Hosted mode has effects off by default: it does not publish files, write to or synchronize a vault, send Discord or Foundry messages, or deliver notifications unless the matching separate opt-in below is configured. Hosted vault publication, fully unattended processing, and running-campaign conversion are not enabled or complete. Worker release subcommands are rejected in hosted mode; only daemon mode and the separately opted-in transcribe CLI are accepted. Source recordings, vault documents and library files are read-only inputs. Managed model requests can be billable outbound requests, but their output remains a private draft and is not automatically released.

No historical data is imported automatically. A new hosted deployment starts with an empty Ledger database and operator grants created explicitly. Running-campaign conversion is not enabled or complete. Historical conversion is a separate one-time, explicitly approved procedure from a verified copy into a clean target; the bundled Scheduler importer is a dry-run/synthetic-rehearsal tool only, not a production or running-campaign converter. Do not seed the hosted database with rehearsal data or an ad hoc dump.

## Source and runtime layout

Relevant repository paths:

```text
cmd/server/       hosted server, commands and embedded web entry point
cmd/worker/       hosted worker and local editing/release tools
internal/         ledger domain, PostgreSQL stores, embedded SQL migrations and editorial engine
web/              React client; build it before building the server
config/           example model policy without credentials or real endpoints
integration/      disposable local harness, not a production installer
docs/             operations and design documentation
```

The server embeds `web/dist`; build the client first and deploy only the built binaries plus configuration. Node is build tooling, not a hosted runtime dependency. Give the server and worker separate read-only executable directories, for example under `/opt/gm-ledger/server` and `/opt/gm-ledger/worker`. Root `Dockerfile` packages prebuilt static Linux `bin/server` and `bin/worker` binaries into pinned `debian:12.11-slim` with `ca-certificates` and `tzdata`, running as UID/GID `10001`. It does not include Node, PostgreSQL, a reverse proxy, OAuth configuration, sandbox directories or optional `pdftotext`; run server and worker as separate containers with separate sandboxes owned by the container UID. Private Git-backed Portainer stacks use those prebuilt versioned static binaries; Portainer does not build app binaries. This is a deployment artifact, not a deployed service or installer; no deployment is claimed.

Server sandbox (`LEDGER_SANDBOX`, example `/srv/gm-ledger/server`):

```text
/srv/gm-ledger/server/                 mode 0700, owned by server service account
  .gm-ledger-hosted                    mode 0600, regular file, content is LEDGER_ENV
  pgsock/                              mode 0700, no symlinks
    .s.PGSQL.5432                      local PostgreSQL Unix socket
```

Worker sandbox (`LEDGER_SANDBOX`, example `/srv/gm-ledger/worker`):

```text
/srv/gm-ledger/worker/                 mode 0700, owned by worker service account
  .gm-ledger-hosted                    mode 0600, same content as LEDGER_ENV
  source/                              source directory, no symlinks
    <LEDGER_FOLDER_LABEL>/             configured campaign folder (plus LEDGER_FOLDER_LABELS)
      Glossary.md, Session Notes.md    regular files when present
  editorial-managed.json               optional managed config, 0600, single link
  vault/                               optional managed read-only vault, 0700
  models/editorial-models.toml         optional managed policy, 0600
  inbox/                               optional managed read-only recording inbox
  editorial-state/, model-state/       worker-created private state, 0700
  managed-spool/, managed-derived/     worker-created private state, 0700
```

`LEDGER_FOLDER_LABEL` must be one safe path component and the corresponding directory must already exist below `source/`; the worker does not create source folders. Optional `LEDGER_FOLDER_LABELS` is a JSON array of additional exact safe folder labels under `source/` (no paths); the server must allowlist each label's `SHA-256(LEDGER_ENV + "\n" + label)` digest. Keep source, vault and inbox mounts read-only where the platform permits it. Managed paths are sandbox-relative, symlink-free and must not overlap the worker state directories. Read the existing [editorial operations guide](editorial.md) for the strict managed configuration schema and limits.

Every `LEDGER_SANDBOX` path must be absolute and canonical, with no symlink component, owned by the process UID and exactly `0700`. The `.gm-ledger-hosted` marker must be a regular non-symlink `0600` file whose trimmed content exactly equals `LEDGER_ENV`. `LEDGER_ENV` matches `hosted-[a-z0-9-]{1,40}`. Synthetic markers do not satisfy hosted validation.

## PostgreSQL socket and role

Hosted mode uses the fixed database name `gm_ledger` and the socket path `<LEDGER_SANDBOX>/pgsock/.s.PGSQL.5432`. The `pgsock` directory must be `0700`, owned by the service UID, canonical and symlink-free. The connection is forced over Unix sockets on port 5432 with password authentication disabled (`passfile=/dev/null`, empty password); `PGSERVICE` is refused and TCP/fallback hosts are not used. At startup, the server checks that `current_user` equals `LEDGER_DB_USER`, the database is `gm_ledger`, and the connection is socket-only.

Provision PostgreSQL and socket access outside Ledger so those constraints hold, without loosening directory modes. Use a dedicated role for this database, for example `gm_ledger_app`, with no superuser, `CREATEDB` or `CREATEROLE`, and no access to unrelated databases. If the migration owner is a separate role, grant the runtime role only the DML it needs after migration. The server, migration command and provisioning commands all read the same `LEDGER_DB_USER` variable; prepare the role's ownership/grants deliberately and do not reuse a shared administrative role.

## Runtime environment files

Use separate owner-only environment files, for example `/etc/gm-ledger/server.env` and `/etc/gm-ledger/worker.env`, loaded by the service manager. Mode `0600` is appropriate because they contain internal paths and configuration; secret values should be in separate canonical, non-symlink, regular `0600` credential files, not in the environment file or command line. Do not expose the server file to the worker UID or copy either file into the checkout.

Server environment (comments show the optional managed pair):

```sh
LEDGER_RUNTIME=hosted
LEDGER_SANDBOX=/srv/gm-ledger/server
LEDGER_ENV=hosted-example
LEDGER_DB_USER=gm_ledger_app
LEDGER_ORIGIN=https://ledger.example.invalid
LEDGER_LISTEN=127.0.0.1:18721
LEDGER_DISCORD_CLIENT_ID_FILE=/run/secrets/gm-ledger-discord-client-id
LEDGER_DISCORD_CLIENT_SECRET_FILE=/run/secrets/gm-ledger-discord-client-secret
# Hosted scheduling notifications only:
# LEDGER_HOSTED_NOTIFICATIONS=1
# LEDGER_DISCORD_BOT_TOKEN_FILE=/run/secrets/gm-ledger-discord-bot-token
# Hosted publication only (requires managed editorial and bot token file):
# LEDGER_HOSTED_PUBLISH=1
# LEDGER_CALENDAR_TOKEN_FILE=/run/secrets/gm-ledger-calendar-token
# LEDGER_FOUNDRY_BASE=https://foundry.example.invalid
# LEDGER_FOUNDRY_TOKEN_FILE=/run/secrets/gm-ledger-foundry-token
# LEDGER_MODEL_EDITORIAL=1
# LEDGER_MANAGED_EDITORIAL=1
# LEDGER_WORKER_FOLDER_ID=<64 lowercase hex>
# LEDGER_WORKER_FOLDER_IDS=<comma-separated 64 lowercase hex> (optional extra allowlisted folders)
```

The two Discord OAuth credential files must be absolute canonical regular `0600` files with no symlinks. Hosted scheduling notifications are off by default; enabling them requires exact `LEDGER_HOSTED_NOTIFICATIONS=1` and an owner-only `LEDGER_DISCORD_BOT_TOKEN_FILE` that is also an absolute canonical regular non-symlink `0600` file containing only the bot token. Partial or other values are rejected at startup, and the bot token never belongs in the environment file, command line or worker configuration. `LEDGER_LISTEN` is a canonical loopback `127.0.0.1:<port>` address. `LEDGER_ORIGIN` is a canonical lowercase `https://` DNS origin, not a loopback address and not an origin containing a path, query or credentials.

Worker environment:

```sh
LEDGER_RUNTIME=hosted
LEDGER_SANDBOX=/srv/gm-ledger/worker
LEDGER_ENV=hosted-example
LEDGER_FOLDER_LABEL=example-campaign
# LEDGER_FOLDER_LABELS=["second-campaign","third-campaign"]
LEDGER_ORIGIN=https://ledger.example.invalid
LEDGER_WORKER_TOKEN_FILE=/run/secrets/gm-ledger-worker-token
# Managed drafts only:
# LEDGER_MODEL_EDITORIAL=1
# LEDGER_MANAGED_EDITORIAL=1
# LEDGER_EDITORIAL_MODEL_ENDPOINT=https://model.example.invalid/v1/chat/completions
# LEDGER_EDITORIAL_CREDENTIAL_ENV=MODEL_API_KEY_FILE
# MODEL_API_KEY_FILE=/run/secrets/gm-ledger-model-token
# Hosted transcribe CLI only:
# LEDGER_HOSTED_TRANSCRIBE=1
# LEDGER_RPG_NOTES_BIN=/opt/gm-ledger/rpg-notes
# LEDGER_RPG_NOTES_CONFIG=/run/secrets/gm-ledger-rpg-notes.env
```

`LEDGER_ORIGIN` must match the server origin exactly. `LEDGER_WORKER_TOKEN_FILE` must be an absolute canonical regular non-symlink exact `0600` file containing one 64-character lowercase hexadecimal token, optionally followed by a newline. The worker sends that token as a bearer credential only over HTTPS to `LEDGER_ORIGIN`. The server receives only its SHA-256 hex digest through `LEDGER_WORKER_TOKEN_HASH` for `register-worker`; do not put the raw token in the server file. The hosted worker transport uses the system TLS trust store, ignores proxy environment variables, pins the dial target to the configured origin host/port and refuses redirects.

For managed model access, `LEDGER_EDITORIAL_MODEL_ENDPOINT` and `LEDGER_EDITORIAL_CREDENTIAL_ENV` must be worker-only. `LEDGER_EDITORIAL_CREDENTIAL_ENV` names another worker environment variable that holds the credential, never the credential itself. If that variable name ends in `_FILE`, its value is read as a credential file path and must be a clean path under `/run/secrets/` to a regular file (provision it owner-only without symlinks). Never place model, Drive or OAuth credentials in the browser, PostgreSQL, source tree or shared worker files. If Drive is configured, keep credentials and refresh configuration worker-only; Drive access is read-only and loopback test overrides are rejected in hosted mode.

## Provisioning order

Load the server environment for the one-off commands below; load the worker environment only for the worker process. Commands are shown without real values.

1. Prepare the local PostgreSQL cluster, dedicated database role and `gm_ledger` database, the server and worker sandboxes/markers, source directories, credential files (including the optional bot token file when hosted notifications or hosted publishing are enabled) and TLS proxy configuration. Register the Discord OAuth redirect URI `https://ledger.example.invalid/auth/callback` with generic placeholder host replaced by the approved host.
2. Run `/opt/gm-ledger/server migrate` with the server environment. Serving requires an already migrated database and refuses a missing, stale or mismatched schema. Migrations are checksum-verified; never point an older binary at a newer schema.
3. Put a generated worker bearer token in the worker's exact `0600` token file. Derive its SHA-256 lowercase hex digest with operator tooling and run `/opt/gm-ledger/server register-worker` with `LEDGER_WORKER_TOKEN_HASH` set only for that invocation. Repeating the same hash is idempotent; a conflicting token or environment is rejected. There is no implicit production token rotation command; plan credential changes explicitly.
4. Grant the initial operator by running `/opt/gm-ledger/server grant-operator <DiscordSnowflake>`. The argument must be a canonical positive Discord snowflake. This creates/grants one operator account and is idempotent. It does not create campaigns or import history.
5. Start `/opt/gm-ledger/server serve` under the service manager and confirm the reverse proxy reaches it. Then start `/opt/gm-ledger/worker` with no arguments. Hosted workers run as a daemon with no arguments and accept only the separately opted-in `transcribe` subcommand.

The server starts its scheduler tick, but no automatic managed-editorial scan ticker is started in hosted `serve`; fully unattended processing is not enabled or complete. When hosted notifications are opted in, the server also runs the notification planner/dispatcher once per minute independently of the worker. Hosted publishing remains manual operator preview/confirm and off by default. Do not assume a local synthetic harness or rehearsal script provisions hosted services.

## TLS reverse proxy and Host handling

The application itself listens only on HTTP over loopback. Terminate TLS at a reverse proxy and forward to `LEDGER_LISTEN`. The proxy must preserve the public `Host` header exactly; the application compares `r.Host` with the host from `LEDGER_ORIGIN` and returns `400 invalid_host` on mismatch. It does not trust `X-Forwarded-Host` or `X-Forwarded-Proto` for this check. Do not rewrite `Host` to `127.0.0.1:<port>` or replace it with an internal service name. Forward the original public host and port as appropriate, and do not expose the loopback listener directly.

Hosted responses set `Strict-Transport-Security: max-age=31536000; includeSubDomains` (one year including subdomains, no preload directive). `/api` and `/auth` responses are `no-store`; configure the proxy not to cache or log request/response bodies, cookies or credentials. Use the dedicated public hostname from `LEDGER_ORIGIN`; do not add another hostname to the same app without updating configuration and reviewing cookie/origin behavior.

Reusing an existing production shared ingress, reverse proxy, TLS certificate/virtual host or DNS name requires separate approval and change review. This runbook does not authorize changes to existing production services, shared listeners or unrelated routes. Prefer an isolated proxy/server block and verify that it cannot expose loopback-only endpoints or interfere with existing traffic.

## Least privilege and outbound access

Server service account: read/execute only its release and server environment, own its `0700` sandbox and socket directory, read its exact `0600` OAuth/credential files (including optional bot token and publishing credential files), and connect to the dedicated local PostgreSQL socket/database role. It does not need source/vault access, worker state, the raw worker token, model credentials or Drive credentials. Allow only the loopback listener behind the proxy plus outbound HTTPS needed for Discord OAuth and the configured origin if applicable; when hosted notifications or hosted publishing are opted in, also allow outbound HTTPS to the Discord API (`discord.com`), and for publishing only the configured calendar/Foundry endpoints. No arbitrary inbound ports.

Worker service account: read/execute its release and worker environment, read its `0600` token and managed credentials/config, own its sandbox private state/spool directories, and read its configured source/vault/inbox mounts. It must not have the server environment, OAuth secrets, database credentials, PostgreSQL socket access or server sandbox. Give it no public listener and no inbound firewall rule. Permit outbound DNS/TLS only to the exact server origin and, only when managed drafts are separately enabled, the approved model provider and optional read-only Drive endpoints. Do not grant shell-wide home directory access, container runtime sockets, extra Linux capabilities or root.

Apply process memory/CPU/file-descriptor limits and a disk reserve suitable for the host. Bound access to the worker sandbox with OS ownership/modes, not merely application flags. The worker's private state is sensitive: it can contain transcripts, drafts and edit receipts.

## Managed manual drafts: installation opt-in

Managed manual drafts are a separate installation opt-in, disabled by default, not a campaign type. Leave both variables unset for the default hosted server and worker. To enable the separately approved manual-draft path, set the exact pair on both the server and the worker, plus the worker-only `LEDGER_EDITORIAL_MODEL_ENDPOINT` and `LEDGER_EDITORIAL_CREDENTIAL_ENV` variables shown above:

```sh
LEDGER_MODEL_EDITORIAL=1
LEDGER_MANAGED_EDITORIAL=1
```

Use the actual names `LEDGER_MODEL_EDITORIAL=1` and `LEDGER_MANAGED_EDITORIAL=1`. Setting only one, setting either to another value, or enabling the synthetic editorial variable is rejected. The server also requires `LEDGER_WORKER_FOLDER_ID` and/or comma-separated `LEDGER_WORKER_FOLDER_IDS`, each the SHA-256 lowercase hex digest of `LEDGER_ENV + "\n" + label`; this binds the designated worker/folder grant(s). The worker also requires `LEDGER_EDITORIAL_MODEL_ENDPOINT` and `LEDGER_EDITORIAL_CREDENTIAL_ENV` from its own environment, plus its owner-only `editorial-managed.json`, vault, model policy and recording inbox and/or Drive binding. The endpoint must match the worker policy's exact allowlisted `/chat/completions` endpoint, and the credential variable name must match the policy; a credential variable name ending in `_FILE` is read from the `/run/secrets/` file path in that variable, not used as a credential value.

In hosted mode this opt-in provides manual scan/draft review only: hosted `serve` does not run the automatic managed scan schedule, and the browser does not gain an automatic publication or send path. Do not create an automatic scan policy unless a separate explicit approval covers it outside this runbook. Even with the pair enabled, release/publication, Discord/Foundry delivery, Sync/vault writes and external file delivery remain off except for the separate hosted notifications and operator-confirmed hosted publishing opt-ins below; hosted vault publication is not enabled or complete. Only private worker-local drafts/state and explicitly requested model reads are permitted. Disable managed drafts by stopping the worker, removing both flags and any worker-only managed state/config as appropriate, and restarting; do not leave half-configured credentials in a default deployment.

## Hosted scheduling notifications: installation opt-in

Hosted scheduling notification delivery is a separate installation opt-in, disabled by default, not a campaign type. Leave both variables unset for the default server. To enable the separately approved path, set exact `LEDGER_HOSTED_NOTIFICATIONS=1` and point `LEDGER_DISCORD_BOT_TOKEN_FILE` at a canonical, non-symlink, regular `0600` owner-only file containing only the Discord bot token, as shown above. Setting only one variable, setting either to another value, an invalid token or an unsafe file is rejected. Do not put the token in the server environment file, command line, repository, worker environment or logs.

When enabled, the hosted server runs the existing notification planner and dispatcher once per minute independently of the worker. It delivers safe `upcoming_24h`, `upcoming_1h` and `weekly_digest` messages only to the configured guild/channel routes, using Discord's REST API with a fixed `https://discord.com/api/v10` origin, bounded timeout, no proxy environment use and no redirect following. Before sending, the dispatcher rechecks stale routes, destinations and schedule state, and the sender verifies the outbound route/guild/channel and payload agree. Messages include Discord `<t:...:f>` timestamps and `allowed_mentions: {"parse": []}` to suppress mentions. Only campaign display names, session number/date/time and digest window/timezone are rendered; private attendance reasons, notes, raw payload JSON, tokens and internal IDs are not sent. Attendance and attendance-redaction delivery and DM destinations are unsupported on this hosted path and are held rather than sent with an unsafe fallback. HTTP 4xx/redirects are recorded as definite failures, while transport errors and 5xx responses stay held as uncertain to avoid duplicate delivery; existing idempotency, retry and stale handling remain in effect.

The Discord bot needs only the permissions required to view the configured channels and send messages there (for example, View Channel and Send Messages on those exact channels). Grant no broader role permissions than needed. Do not expose the token to the worker. Disable hosted notifications by stopping the server, removing `LEDGER_HOSTED_NOTIFICATIONS` and `LEDGER_DISCORD_BOT_TOKEN_FILE`, and restarting; no notification sender is configured when the opt-in is off.

## Hosted publication: installation opt-in

Hosted publishing is a separate installation opt-in, off by default, not a campaign type; hosted vault publication is not enabled or complete. Leave `LEDGER_HOSTED_PUBLISH` unset for the default deployment. To enable the separately approved operator-confirmed path, configure the managed editorial pair, set exact `LEDGER_HOSTED_PUBLISH=1`, and point `LEDGER_DISCORD_BOT_TOKEN_FILE` at the owner-only bot token file shown above. Optional calendar and Foundry destinations use the owner-only `LEDGER_CALENDAR_TOKEN_FILE`, `LEDGER_FOUNDRY_BASE` and `LEDGER_FOUNDRY_TOKEN_FILE` variables; Foundry base and token must be configured together. Partial, other values, invalid credentials or an unsafe file are rejected.

When enabled, a live operator can preview and explicitly confirm publishing an approved recap to the configured Discord, next-content, calendar and/or Foundry destinations. This is not automatic or unattended processing and never writes to a vault or Sync folder. `/api/me` reports only operator-only boolean capability flags for notification and publishing availability, with no secrets or endpoints. Disable publishing by removing `LEDGER_HOSTED_PUBLISH` and its credential files and restarting.

## Hosted transcribe CLI: installation opt-in

Hosted transcribe is a one-off CLI and installation opt-in, not a daemon, automatic processing path or campaign type. It requires `LEDGER_RUNTIME=hosted`, the hosted `LEDGER_ENV`/`LEDGER_SANDBOX` marker validation, `LEDGER_HOSTED_TRANSCRIBE=1`, an allowlisted `LEDGER_FOLDER_LABEL`, and trusted owner-only `LEDGER_RPG_NOTES_BIN` and `LEDGER_RPG_NOTES_CONFIG`. Nonhosted dispatch also rejects a hosted `LEDGER_ENV` unless both `LEDGER_RUNTIME=hosted` and `LEDGER_HOSTED_TRANSCRIBE=1` are set.

The exact flags are all required:

```sh
worker transcribe --campaign <label> --input <audio.zip> --output <new-dir> \
  --guild <discord-guild-id> --channel <discord-channel-id> \
  --recording <recording-id> --digest <sha256> --start <RFC3339>
```

Output must be a new directory and is never overwritten or re-run. Input audio is read-only and verified against the supplied digest and metadata before packaging. Disable hosted transcribe by removing `LEDGER_HOSTED_TRANSCRIBE` and the worker-only transcribe configuration; no hosted daemon accepts the subcommand without the opt-in.

## Health, restart and routine checks

`GET /health` on the hosted server, requested through the validated HTTPS origin/Host, returns `{"status":"ok"}` after startup has validated configuration, opened the database and built the handler. It is a process liveness endpoint, not proof that PostgreSQL remains writable, OAuth works, a worker is connected, a queue is advancing or a model provider is reachable. Check process status, server logs, PostgreSQL availability and worker last-seen/queue state separately.

The worker has no HTTP health endpoint. Its heartbeat runs about once per second over outbound HTTPS; an unavailable worker is a degraded processing state, not a reason to restart the server. Scheduling and server data remain available while the worker is offline, and work waits for reconnect. Check the worker process, its stderr categories and the server's worker/folder status rather than probing a worker port.

Stop the worker before planned server/PostgreSQL maintenance. Send `SIGTERM` and allow graceful shutdown; the server drains for up to ten seconds before closing remaining connections. Keep the worker stopped during a database restore or incompatible upgrade. Start PostgreSQL, then the server, then the worker. On restart, verify `/health`, sign-in/roles, a harmless schedule read and worker reconnection before allowing processing. Never restart the server merely because the worker is behind; investigate queue age, stale claims, disk reserve and database waits. Logs should contain opaque IDs/categories, not private content, tokens or credentials.

## Verified backup and rollback

Define a recovery point before any upgrade or configuration change. Record the exact server/worker release, schema migration checksums, environment identifiers, source-folder binding and worker configuration outside the repo. A database dump alone is not a verified backup or a rollback drill.

For a consistent backup, stop the worker and quiesce server writes (or take an application-consistent PostgreSQL snapshot), then dump only the hosted `gm_ledger` database over the local Unix socket using an authorized role. Store the dump privately, encrypted and off the service host. Snapshot the worker's private `editorial-state`, `model-state`, `managed-spool` and `managed-derived` directories and its private config while stopped; do not copy source recordings, credentials or secrets into the repository. Database and worker state must correspond to the same recovery point, otherwise private drafts and receipts will not match the database.

Verify the backup by restoring the dump into a fresh, isolated PostgreSQL cluster with the same schema expectations, starting a matching server version against it and checking migration metadata plus representative rows/queries. Check that the restored worker state opens under the same environment without replaying old effects. Keep the restored copy isolated; a successful restore into a shared or production database is not a drill. Record the restore check and keep the previous matching binaries available.

To roll back, stop the worker and server, choose a verified recovery point and restore the database and corresponding worker state into a clean destination. Start the matching earlier server/worker release and recheck health, sign-in, schedule/campaign data and worker reconnection. Do not run an older binary against a newer schema or restore over a live database with unknown writes. If any writes or deliveries occurred after the recovery point, first account for new edits, receipts and external effects; restoring the database alone can lose them. Reconcile explicitly and never replay outbox sends or publication effects; account for any scheduled notifications delivered under the opt-in and any operator-confirmed hosted publication effects as well. Hosted mode has no automatic publication or other sends by default and no automatic rollback; any cutover or post-write recovery remains an operator-approved procedure.
