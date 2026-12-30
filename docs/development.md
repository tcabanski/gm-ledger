# Development guide

Local setup, the synthetic demo flow and license scope are in the [root README](../README.md#try-it-locally). See the [documentation map](README.md) for architecture and design documents. Use disposable synthetic databases, folders and credentials for every command below. Extracted PostgreSQL packages may also need `PG_SHARE` and `LD_LIBRARY_PATH`.

## Build the web client

```sh
(cd web && npm ci --ignore-scripts --no-audit --no-fund && npm run build)
```

## Run automated checks

The integration harness creates disposable PostgreSQL and Chromium environments. Build the web client first, then run one harness at a time. In the M1 and optional old fake M3 checks, `LEDGER_TEST_RO=1` gives the worker an OS read-only source mount through `bwrap` (bubblewrap), which must be installed. The M2 and dedicated model checks do not use `LEDGER_TEST_RO`; the dedicated model check uses a fake loopback model provider, not live model inference:

```sh
# M1 restart/browser/database check
LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check

# M2 local synthetic scheduler check
LEDGER_CHECK_M2=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check

# Dedicated single-slot model browser check (fake loopback provider)
LEDGER_CHECK_MODEL=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check

# Optional old fake editorial path (check-only automatic fixture; no M3 demo)
LEDGER_CHECK_M3=1 LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check
```

## Try the dedicated single-slot model browser path

`LEDGER_MODEL_EDITORIAL=1` on both server and worker enables the dedicated single-slot model path. It is mutually exclusive with `LEDGER_SYNTHETIC_EDITORIAL=1`, which selects the optional old fake deterministic check path.

The worker reads worker-local owner-only `editorial-model.json` (an owner-only regular file, no symlinks) with fields `campaignId`, `slotId`, `folder`, `archivePath`, `archiveSha256`, `vaultDir`, `modelsPath`, and `mapping`. It claims only that configured campaign/slot and requires launcher approval env `LEDGER_EDITORIAL_MODEL_ENDPOINT` and `LEDGER_EDITORIAL_CREDENTIAL_ENV` (an environment variable name, never a secret). Leases renew every 5 seconds; failed renewal cancels in-flight engine work without settlement, and expired or uncertain leases are held, not replayed.

Browser previews return all six formats bounded in memory with `Cache-Control: no-store`, a live role recheck and no server draft storage; private state and result JSON stay worker-local, with no vault write or publication. Captions may be sent to the configured model provider. This is not general upload, publication or deployment. Migration `005` extends the `editorial_run` reason constraint to allow `model_rejected` and records its checksum.

## Run the explicit editorial worker

`worker editorial /abs/manifest.json` is the explicit entry point for the pinned Chronicler engine. It is nonpublishing, persists private SQLite state and the new result JSON, and never writes the vault. No browser, demo or check path invokes it implicitly; normal runs call the real engine after launcher approval. `LEDGER_EDITORIAL_PREFLIGHT=1` validates the marked sandbox, private snapshot paths, hash-verified ZIP, completed session venue/timing and confirmed speaker mapping without inference (no model call or output write).

The manifest is owner-only canonical absolute strict JSON inside the sandbox (no unknown or duplicate fields) containing the exact `chronicler.Spec` fields plus required `output`: `RunID`, `CampaignID`, `Campaign`, `Folder`, `SlotID`, `Number`, `Start` (RFC3339), `DurationMinutes`, `GuildID`, `RecordingChannelID`, `Timezone`, `ArchivePath`, `ArchiveSHA256`, `StateDir`, `VaultDir`, `ModelsPath`, `ModelEndpoint`, `CredentialEnv`, `Cast` (`character`, `discordId`, `isGm`), `Mapping`, and `output`. Paths must stay symlink-free in the sandbox, the archive must pass the synthetic Craig ZIP source checks, and `output` must be a new non-overlapping result JSON path (`status`, optional `reason`, `runId`, `modelRevision`, `documents`, `events`, `receipts`, `modelReceipts`, optional `evidence`).

[config/editorial-models.example.toml](../config/editorial-models.example.toml) shows configurable defaults: `writing` sol/high, `analysis_review` astra/high, enabled `[verifier]`, a local placeholder exact `/chat/completions` endpoint, bounded budgets, and source-default 0.8 creative temperature when blank (writer effort is not overridden).

`LEDGER_ENV=synthetic-<lowercase>` must match the `.gm-ledger-synthetic` marker in the absolute canonical owner-only (0700) `LEDGER_SANDBOX`. A normal run requires launcher approval env `LEDGER_EDITORIAL_MODEL_ENDPOINT` and `LEDGER_EDITORIAL_CREDENTIAL_ENV` to exactly equal manifest `ModelEndpoint` and `CredentialEnv` (an environment variable name, never a secret). No credentials or real data belong here. Unknown or uncertain editorial work is held, never replayed.

Recorded synthetic evidence: scripted tests exercise the actual engine against a loopback mock provider, not live model inference. `TestLedgerGenerateReachesAnalystAndDoesNotReplay` passed the single astra/high analyst request with no temperature and held no-replay on repeat; `TestLedgerGenerateCompletesSuccessFlowWithoutPublishing` passed six formats (full, snarky, limerick, dramatic, campaign so far, teaser) with review status, no publication receipts, unchanged vault, high effort, 0.8 only on creative writer/limerick calls, and no replay. Tests cover Sol exact-span correction and no replay. Detailed evidence is in the [implementation handoff](../HANDOFF.md).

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

Notification execution is fake-sender-only in tests. The injected PostgreSQL notification integration test passed dispatch, independent retry, held/no resend, redaction and privacy checks. To run it, use the dedicated environment and a fresh socket-only database (the test refuses non-empty tables and verifies a Unix-only connection):

```sh
LEDGER_NOTIFY_TEST=1 LEDGER_ENV=synthetic-notify-test LEDGER_SANDBOX=/absolute/path/to/synthetic-sandbox LEDGER_DB_USER=ledger_test go test ./internal/ledger -run TestSchedulerNotifyIntegration -count=1
```

The normal server's `POST /api/scheduler/notifications/dispatch` returns `503 notification_dispatch_disabled`; scheduler ticks materialize notification plans without sending. Legacy read routes (`/api/v1/schedule`, `/api/v1/campaigns`, `/api/v1/campaigns/{id}/schedule`, `/workflow`, `/sessions`, including offset pagination) use scoped legacy bearer keys. Legacy mutation routes return `410 legacy_write_disabled` only with the matching scope (`401` for missing/invalid keys, `403` for insufficient scope). These legacy shapes are a compatibility surface, not proof of exact Scheduler parity.

## Migrations and schema upgrades

Current migrations are embedded as `001.sql`–`005.sql` and applied/checksum-verified by `server migrate` on disposable synthetic databases only. Migration `005` extends the `editorial_run` reason constraint to allow `model_rejected` and records its checksum in migration metadata. Historical verification of the earlier migrations: fresh database setup and repeat runs passed, including guarded migration `004`.

Historical verification, not a deployment or real-data migration claim: the M1→M2 Ledger schema upgrade was checked with the actual previously published M1 binary on fresh socket-only PostgreSQL 18.3. With a synthetic preexisting campaign and manual slot, M2 serve refused the old schema, two `server migrate` runs succeeded, and the original campaign owner/assigned GM, slot identity and numbered content persisted. A measured M2→M3 check on a fresh Unix-socket synthetic database ran the actual previously published M2 binary, seeded a fixture campaign and manual slot, observed M3 serve refuse the old schema, and saw two M3 `server migrate` runs leave both rows byte-identical with no editorial runs and checksum `004` recorded. These are Ledger schema checks, not legacy Scheduler data import, backup/restore, deployment, real-data migration or full M3.

## Synthetic boundaries and limits

The local demo uses a loopback synthetic OAuth provider, not live OAuth. Discord coverage is limited to signed synthetic `in`/`out` commands (with their options) and moderation skip/restore preview/confirm buttons; command registration and other Discord controls are unported, with no real Discord connection or delivery. Notification execution is synthetic/fake-only in tests, with no live delivery. Fake-provider checks run with synthetic data only.

Typed companions are preserved; older string-only companions default to `Other`. The Scheduler importer is dry-run only and performs no actual legacy live import. It holds prep delivery and recording-cleanup-only execution for review, does not admit uncertified multipart recordings, and leaves installation-specific account/role mapping and external-consumer settings for review; it does not seed historical worker state into PostgreSQL. No automatic scan/upload, production deployment, backup restore, production data conversion, live legacy Scheduler data import, or exact Scheduler parity is claimed. The [handoff](../HANDOFF.md) records detailed evidence and remaining gaps.
