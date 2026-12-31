# Development guide

Local setup, the synthetic demo flow and license scope are in the [root README](../README.md#try-it-locally). The [documentation map](README.md) links the architecture and design documents. Use disposable synthetic databases, folders and credentials only. Extracted PostgreSQL packages may also need `PG_SHARE` or `LD_LIBRARY_PATH`.

## Prerequisites

- Go, Node, npm and Python 3.
- PostgreSQL server binaries (`initdb`, `pg_ctl`, `postgres`, `createdb`, `psql`) on `PATH`, or set `PGBIN`. The integration harness runs PostgreSQL on a private Unix socket and must not run as root.
- Chromium for browser checks, passed as `CHROME_BIN=/path/to/chromium`.
- A built web client before any integration check:

```sh
(cd web && npm ci --ignore-scripts --no-audit --no-fund && npm run build)
```

## Run automated checks

The integration harness creates disposable PostgreSQL and Chromium environments under a private temporary directory, builds fresh server and worker binaries, and uses a fake loopback provider. It runs one check mode at a time; `LEDGER_CHECK_M2`, `LEDGER_CHECK_M3`, `LEDGER_CHECK_MODEL`, `LEDGER_CHECK_MANAGED` and bounded M4 `LEDGER_CHECK_MULTIPART` cannot be combined. `LEDGER_CHECK_MODEL` and `LEDGER_CHECK_MANAGED` select `integration/check-model.mjs` with fake loopback providers, not live model inference. `LEDGER_TEST_RO=1` adds an OS read-only source mount through `bwrap` (bubblewrap) for the M1 and old fake M3 checks.

```sh
# Go tests (unit and package tests)
CGO_ENABLED=0 go test ./... -count=1

# M1 restart/browser/database check
LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check

# M2 local synthetic scheduler check
LEDGER_CHECK_M2=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check

# Optional old fake editorial path (check-only automatic fixture; no M3 demo)
LEDGER_CHECK_M3=1 LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check

# Dedicated single-slot model browser check (fake loopback provider)
LEDGER_CHECK_MODEL=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check

# Managed M3 browser check (fake loopback model and local inbox only; no fake Drive provider)
LEDGER_CHECK_MANAGED=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check

# Repeatable opt-in PostgreSQL integration checks (requires prebuilt web/dist)
bash integration/run.sh db-check

# Real ENOSPC recovery on a fresh 1-16 MiB Linux tmpfs (point TMPDIR there)
CGO_ENABLED=0 LEDGER_M4_ENOSPC_TEST=1 go test ./internal/chronicler -run '^TestM4ReleaseRealENOSPC$' -count=1
```

The managed check exercises worker-local inbox scanning, immutable recording selection, model routing, private preview, browser private edit (including same-ID status readback after a lost POST response and after server/worker restart from the worker-only receipt without replay or model calls, one pinned reviewer call, no-store identical reopen, no source writes), scan policy (including the stale preview 409 `stale_revision` no-store negative), manual oldest-eligible selection and lease recovery. Candidate checks also target preview revocation/offline/no-leak, the bounded ready managed evidence summary, and opt-in worker-local reasoning-effort changes with read-only default. It also exercises safe-checkpoint stop/resume: stopping during the scripted compressor after the full recap, holding the stopped checkpoint, retaining explicit Resume across worker restart and page reload, continuing attempt 1→2 without changing accepted full text or replaying calls, and serving the no-store six-document ready preview without release. Unsafe-stop isolation and unsafe-resume denial remain a distinct browser negative. Other check modes are unchanged. Drive discovery/refresh and opt-in daily discovery scheduling are covered by separate mocked Go/DB checks, not the browser check. These are candidate check scopes, not final test results, and do not prove live validation/provider behavior, publication or full M3.

`bash integration/run.sh db-check` requires Go, the PostgreSQL server binaries on `PATH` (or `PGBIN`), a non-root user and the embedded `web/dist` already built; in a fresh checkout run the web build above first because the server embeds it. Node is not needed at runtime once `web/dist` is prebuilt; Chromium, Python provider and source fixtures are not needed. It runs `TestManagedEditorialScanScheduleIntegration`, `TestSchedulerNotifyIntegration`, `TestM4NextContentIntegration`, joined synthetic `TestM4ReleaseOperatorRehearsalIntegration` (actual worker release files/digest-verified player PDFs, next-content apply/wait, fake Discord timeout/restart exactly once, Foundry queued and restart readback), `TestApplyRehearsalIntegration` and synthetic fixed-clock `TestApplyBackupFutureCalendarIntegration` (four future playable dates, skipped date and DST offset), each in a fresh separate empty disposable socket-only PostgreSQL cluster with the exact synthetic environment, owner-only 0600 marker and only its intended opt-in environment variable, then dumps/restores the M4 database into another fresh socket-only cluster and compares the exact query. Backup dry-run and apply require the three owner-only sandbox markers `.gm-ledger-synthetic`, `.gm-ledger-import-rehearsal` and `.gm-ledger-import-backup-rehearsal`. It fails closed if any test is skipped and uses no credentials, shared databases or TCP; this narrow repeatable regression wrapper does not change `demo`/`check` behavior or establish full M3/full M4. With `LEDGER_SCHEMA_BASELINE_BIN` set to an absolute matching earlier server binary it also migrates a fresh pre-upgrade throwaway database, dumps/restores it into another fresh cluster, starts that earlier server against the restored database, checks `/health` and preserves its synthetic row; without the binary it prints an explicit rollback gap (dump/restore alone is not operator rollback proof). That branch also requires Python 3 for free loopback port allocation and readiness polling. The guarded `LEDGER_M4_ENOSPC_TEST=1` test requires a fresh Linux tmpfs with 1–16 MiB free/total (`TMPDIR` inside it), fills to real `ENOSPC`, confirms vault/prior bytes stay unchanged, frees the filler and recovers with exactly one append; it is not real Sync proof.

`integration/run.sh demo` runs the local synthetic browser demo. It is separate from the managed editorial check.

## Try the dedicated single-slot model browser path

`LEDGER_MODEL_EDITORIAL=1` on both server and worker enables the dedicated single-slot model path. It is mutually exclusive with `LEDGER_SYNTHETIC_EDITORIAL=1`, which selects the optional old fake deterministic check path. Managed editorial additionally requires `LEDGER_MODEL_EDITORIAL=1` and `LEDGER_MANAGED_EDITORIAL=1`; see [Editorial operations](editorial.md).

The worker reads worker-local owner-only `editorial-model.json` (an owner-only regular file, no symlinks) with fields `campaignId`, `slotId`, `folder`, `archivePath`, `archiveSha256`, `vaultDir`, `modelsPath` and `mapping`. It claims only that configured campaign/slot and requires launcher approval env `LEDGER_EDITORIAL_MODEL_ENDPOINT` and `LEDGER_EDITORIAL_CREDENTIAL_ENV` (an environment variable name, never a secret). Leases renew every 5 seconds; failed renewal cancels in-flight engine work without settlement, and expired or uncertain leases are held, not replayed.

Browser previews return all six formats bounded in memory with `Cache-Control: no-store`, live role rechecks and no server draft storage; private state and result JSON stay worker-local, with no vault write or publication. Ready managed previews include the bounded read-only `Verified evidence` summary, not full evidence classification/workbench parity. Revoked session/role and offline preview requests return exact no-store denials with no private draft/secret leak, and preview sequencing writes no private draft/secret bytes to server logs. Browser private edit allows a live GM/schedule admin to change a selected document of a ready managed run: server replacement text stays only in transient process memory and is never stored in PostgreSQL, the worker owns the durable private revision and independent-review receipt in worker-local state, and a lost/uncertain POST response reads back `GET .../edit/{id}` for the same edit ID without resending; unresolved outcomes remain ambiguous. Worker-local `PrivateEdit` remains a separate explicit manifest path. Captions may be sent to the configured model provider. This is not general browser media upload, publication or deployment. Migration `005` extends the `editorial_run` reason constraint to allow `model_rejected` and records its checksum.

## Managed editorial setup

The bounded managed M3 candidate uses `LEDGER_MANAGED_EDITORIAL=1` with `LEDGER_MODEL_EDITORIAL=1` on the server and worker, a worker-local owner-only `editorial-managed.json` binding campaigns to a local inbox and/or Drive, per-campaign scan policy, and migration `006`. It requires `LEDGER_WORKER_FOLDER_ID` on the server and uses the designated worker/folder grant. The server schedules at most one oldest eligible slot per campaign and day; manual scan requests and candidate selection remain bounded. Model routing is read-only by default; with assigned-worker-only `LEDGER_EDITORIAL_MODEL_SETTINGS=1`, a live operator can change only writing, analysis-review and creative-drafting reasoning efforts in that worker's owner-only single-link TOML (exclusive worker writer, revision-checked atomic update, future runs only; configured aliases, connections/endpoints and credentials are not editable). Worker config supports global/campaign `sharedRoots`; explicit `Sources.md` links resolve unique campaign/approved-shared matches and pin path/root/digest/size/reader revision, rejecting ambiguity, escapes, changed bytes and reader-version changes without rewriting sources. Full setup, config schema, behavior and gaps are documented in [Editorial operations](editorial.md).

## Run the explicit editorial worker

`worker editorial /abs/manifest.json` is the explicit entry point for the pinned Chronicler engine. It is nonpublishing, persists private SQLite state and the new result JSON, and never writes the vault. It also supports the separate explicit `PrivateCaptions: true` worker-side private SRT/VTT import and optional worker-local `PrivateEdit`; neither is managed discovery, browser upload or browser editing. No browser, demo or check path invokes the manifest path implicitly; normal runs call the real engine after launcher approval. `LEDGER_EDITORIAL_PREFLIGHT=1` validates the marked sandbox, private snapshot paths, hash-verified ZIP, completed session venue/timing and confirmed speaker mapping without inference (no model call or output write).

The manifest is owner-only canonical absolute strict JSON inside the sandbox (no unknown or duplicate fields) containing the exact `chronicler.Spec` fields plus required `output`: `RunID`, `CampaignID`, `Campaign`, `Folder`, `SlotID`, `Number`, `Start` (RFC3339), `DurationMinutes`, `GuildID`, `RecordingChannelID`, `Timezone`, `ArchivePath`, `ArchiveSHA256`, `StateDir`, `VaultDir`, `ModelsPath`, `ModelEndpoint`, `CredentialEnv`, `Cast` (`character`, `discordId`, `isGm`), `Mapping`, and `output`. Paths must stay symlink-free in the sandbox, the archive must pass the synthetic Craig ZIP source checks, and `output` must be a new non-overlapping result JSON path (`status`, optional `reason`, `runId`, `modelRevision`, `documents`, `events`, `receipts`, `modelReceipts`, optional `evidence`).

[config/editorial-models.example.toml](../config/editorial-models.example.toml) shows configurable defaults: `writing` sol/high, `analysis_review` astra/high, an empty `[verifier]` table enabling independent verification by inheriting the writing route, a local placeholder exact `/chat/completions` endpoint, bounded budgets, and source-default 0.8 creative temperature when blank (writer effort is not overridden).

`LEDGER_ENV=synthetic-<lowercase>` must match the `.gm-ledger-synthetic` marker in the absolute canonical owner-only (0700) `LEDGER_SANDBOX`. A normal run requires launcher approval env `LEDGER_EDITORIAL_MODEL_ENDPOINT` and `LEDGER_EDITORIAL_CREDENTIAL_ENV` to exactly equal manifest `ModelEndpoint` and `CredentialEnv` (an environment variable name, never a secret). No credentials or real data belong here. Unknown or uncertain editorial work is held, never replayed.

Scripted tests exercise the actual engine against a loopback mock provider, not live model inference. The [implementation handoff](../HANDOFF.md) records the synthetic model and editorial evidence; this guide does not claim live provider results or full M3 completion.

## Generate Scheduler parity vectors

Optional M2 parity vectors come from a disposable pinned Scheduler export, never a production checkout or `.git` directory. Generate once, then point the Go test at the absolute vectors path:

```sh
node integration/reference-m2.mjs /absolute/path/to/disposable-scheduler-export > /absolute/path/to/vectors.json
LEDGER_PARITY_VECTORS=/absolute/path/to/vectors.json go test ./internal/ledger -run TestSchedulerParityVectors -count=1
```

Unsetting `LEDGER_PARITY_VECTORS` skips the test.

## Dry-run the Scheduler importer

The dry-run Scheduler importer is read-only, never connects to a database, and reports deterministic JSON to stdout. Set `LEDGER_ENV` to the export snapshot environment because the environment must match the snapshot:

```sh
LEDGER_ENV=synthetic-lanterns go run ./cmd/scheduler-import --dry-run /absolute/path/to/synthetic-export.json
```

On success it writes only the canonical JSON report to stdout. It rejects unknown schemas, fields, duplicate keys and trailing JSON; preserves historical delivery/processing facts without replaying unsent sends; and marks restricted attendance history as not published.

## Inspect notifications and legacy compatibility

Notification execution is fake-sender-only in tests. To run the injected PostgreSQL notification integration test, use the dedicated environment and a fresh socket-only database; the test refuses non-empty tables and verifies a Unix-only connection:

```sh
LEDGER_NOTIFY_TEST=1 LEDGER_ENV=synthetic-notify-test LEDGER_SANDBOX=/absolute/path/to/synthetic-sandbox LEDGER_DB_USER=ledger_test go test ./internal/ledger -run TestSchedulerNotifyIntegration -count=1
```

The normal server's `POST /api/scheduler/notifications/dispatch` returns `503 notification_dispatch_disabled`; scheduler ticks materialize notification plans without sending. Legacy read routes (`/api/v1/schedule`, `/api/v1/campaigns`, `/api/v1/campaigns/{id}/schedule`, `/workflow`, `/sessions`, including offset pagination) use scoped legacy bearer keys. Legacy mutation routes return `410 legacy_write_disabled` only with the matching scope (`401` for missing/invalid keys, `403` for insufficient scope). These legacy shapes are a compatibility surface, not proof of exact Scheduler parity.

## Migrations and schema upgrades

Current migrations are embedded as `001.sql`–`007.sql` and are applied and checksum-verified by `server migrate` on disposable synthetic databases only. Run `server migrate` twice to verify repeat migration behavior. Migration `005` extends the `editorial_run` reason constraint to allow `model_rejected` and records its checksum in migration metadata. Migration `006` adds `editorial_scan`, `editorial_recording`, `editorial_scan_policy` and `editorial_scan_day` for the bounded managed editorial slice; migration `007` adds multipart `editorial_recording.part_index` and `(run_id, part_index)` uniqueness.

The optional managed scan schedule PostgreSQL test needs a fresh guarded synthetic database with `LEDGER_ENV=synthetic-editorial-scan-test`, `LEDGER_SANDBOX`, `LEDGER_DB_USER` and `LEDGER_EDITORIAL_SCAN_TEST=1`:

```sh
LEDGER_EDITORIAL_SCAN_TEST=1 LEDGER_ENV=synthetic-editorial-scan-test LEDGER_SANDBOX=/absolute/path/to/synthetic-sandbox LEDGER_DB_USER=ledger_test go test ./internal/ledger -run TestManagedEditorialScanScheduleIntegration -count=1
```

The [implementation handoff](../HANDOFF.md) records earlier synthetic schema checks. These are Ledger schema checks, not legacy Scheduler data import, backup/restore, deployment, real-data migration, full M3 or broad M4 signoff; migrations `006`/`007` are not claims of production readiness.

## Synthetic boundaries and limits

The local demo uses a loopback synthetic OAuth provider, not live OAuth. Discord coverage is limited to signed synthetic `in`/`out` commands (with their options) and moderation skip/restore preview/confirm buttons; command registration and other Discord controls are unported, with no real Discord connection or delivery. Notification execution is synthetic/fake-only in tests, with no live delivery. Fake-provider checks run with synthetic data only.

Typed companions are preserved; older string-only companions default to `Other`. The Scheduler importer is dry-run only and performs no actual legacy live import. It holds prep delivery and recording-cleanup-only execution for review, does not admit uncertified multipart recordings, and leaves installation-specific account/role mapping and external-consumer settings for review; it does not seed historical worker state into PostgreSQL.

Managed editorial is a bounded local synthetic M3 candidate, not full M3 or a complete M3.1–M3.5 matrix (coverage names and limits are in [Editorial operations](editorial.md)). Browser private edit of ready managed runs includes same-ID status readback after lost response (separate from worker-local `PrivateEdit`); explicit worker-side private SRT/VTT import exists via `PrivateCaptions: true`, while managed discovery remains Craig ZIP-only; Drive supports worker-only out-of-band refresh credentials with an in-memory token cache; and opt-in daily 03:00 discovery with durable day dedupe exists. Remaining limits are: no full evidence classification/workbench parity (ready managed preview only has a bounded read-only summary), opt-in reasoning-effort changes only (no configured alias/connection/endpoint/credential/prompt editing), configured Markdown/text plus explicit PDF indexing (`.md`, `.markdown`, `.txt`, `.pdf`; not automatic discovery/import), worker-only SRT/VTT, no live validation/provider/Drive, and no publication outside the explicitly marked disposable M4 rehearsal fixture; automatic retry/requeue of held states other than explicit safe-stop resume is not implemented. Publication and deployment are separate and excluded outside the explicitly marked disposable M4 rehearsal fixture: no real vault/inbox writes, publication approval/receipts, Discord delivery, production deployment, backup/restore or production data conversion, and no automatic production scan/publication service. Synthetic M4.1–M4.6 acceptance is mapped to tests actually present (see [migration](migration.md) and [handoff](../HANDOFF.md)) and is met once independent final gates pass; real ENOSPC and matching-baseline rollback already passed. Joined `server rehearse-release` checks all five exact player PDF digests plus paired transcript exports, rejects explicit flag revocation/environment mismatch/unknown live URL field before effects, and next-session history intentionally uses only aggregate/cumulative prose (alternate summaries are not independent evidence). Authorized M5 rehearsal is closed with operator sign-off (bounded rehearsal only, not production); production/live scopes remain separate and unauthorized; no final push claimed. The [handoff](../HANDOFF.md) records scope and exclusions.
