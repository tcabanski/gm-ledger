# GM Ledger

One campaign, one cast, one session history. Schedule the game, track attendance, then turn the recording into reviewed recaps and the hook for next time. A player checking a date should never have to wait for a GM's recording to finish processing.

**Project state: M2 verified local synthetic scheduler port plus a first M3 slice (not full M3).** The Go server, Go worker and JavaScript/JSX client are one product. M1 can save and reopen a campaign, cast, folder binding and completed manual slot, then queue and verify a read-only inspection. M2 adds the verified local synthetic scheduler port: `/schedule` campaign settings, recurrence rules, calendar slots, cast and attendance; scoped API keys; legacy read routes with disabled legacy mutations; signed synthetic Discord interactions; and notification planning with a dry-run importer. The current first M3 slice adds a dedicated single-slot browser editorial path: the worker reads worker-local owner-only `editorial-model.json` (strict JSON read struct `campaignId`, `slotId`, `folder`, `archivePath`, `archiveSha256`, `vaultDir`, `modelsPath`, `mapping`), runs the pinned Chronicler engine for all six formats against the approved model endpoint with private worker-local state and result JSON, and the server stores no draft, serving bounded in-memory no-store previews with live role recheck. The old fake deterministic check-only path remains optional behind `LEDGER_SYNTHETIC_EDITORIAL=1`; explicit `worker editorial /abs/manifest.json` remains a separate nonpublishing command. This is not general upload, publication or deployment. This is not a production release, full M3, or exact Scheduler parity. No existing database, documents or running services have been migrated or deployed, and no real-data M3 upgrade is claimed.

## Try the slice locally

From this checkout, use Go 1.26 or newer, Node 26 (tested with 26.15.0), Python 3 and local PostgreSQL tools (`initdb`, `pg_ctl`, `postgres`, `createdb`, `psql`). The runner creates and stops its own Unix-socket database; it does not use a running PostgreSQL service. Set `PGBIN` if the PostgreSQL binaries are not on `PATH`; extracted packages may also need `PG_SHARE` and `LD_LIBRARY_PATH`. Use a short, private `TMPDIR` so the Unix socket fits. No real credentials or folders are needed.

```sh
(cd web && npm ci --ignore-scripts --no-audit --no-fund && npm run build)
bash integration/run.sh demo
```

Open `http://127.0.0.1:18721`, select **Sign in with test provider → Continue as operator**, then **New campaign**. Pick **Fictional Lanterns**, enter a fictional character and a past completed UTC session, and save. In the demo terminal press **Enter** to stop the worker. Wait for **Worker offline**, then select **Queue inspection**. Press **Enter** again to reconnect; the session will show **Verified inspection**. Press **Ctrl+C** to stop and clean up the disposable environment. If either port is occupied, pass a different base port to `demo`; the fake provider uses the next port.

To try the scheduler port in the same demo, sign in and open `http://127.0.0.1:18721/schedule` (or **Schedule** in the navigation). Use **New schedule campaign** to create a synthetic campaign, configure cast and a recurrence rule, then launch it to generate calendar slots. Open the campaign to switch between agenda and timeline views, show or hide skipped sessions, edit settings, and record attendance. Scheduler calendar and Discord checks run with synthetic data only; normal server notification dispatch is disabled without an injected sender.

For automated checks, build the client as above, then run the M1, M2, first-M3-slice or single-slot model browser/database harness in an isolated sandbox (`LEDGER_TEST_RO=1` gives the worker an OS read-only source mount):

```sh
# M1 restart/browser/database check
LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check

# M2 local synthetic scheduler check
LEDGER_CHECK_M2=1 LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check

# M3 dedicated single-slot model browser check
LEDGER_CHECK_MODEL=1 LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check

# Optional old fake path (check-only auto fixture; no M3 demo)
LEDGER_CHECK_M3=1 LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check
```

Verified synthetic closeout: M1, M2 and the first M3 slice PostgreSQL/Chromium harnesses passed; the source path/hash/mode manifest stayed unchanged. The M3 slice uses a fixed fixture name and a synthetic nested Craig ZIP; the Ledger server is authoritative and freezes the cast, and the designated worker validates ZIP venue/timing from the completed slot and resolves speakers against that snapshot. The first-slice M3 browser check passed player/anonymous/CSRF/stale denial, queued server restart, ready worker restart exact bytes, mid-flight logout denied, expired attempt held and not replayed, terminal settle replay, and geometry at 320/390/1440 px. Migration `004` fresh and repeat runs passed. Measured M2→M3 check on a fresh Unix-socket synthetic database: the actual previously published M2 binary ran migrate, then test SQL seeded a fixture campaign and manual slot; actual M3 serve refused the old schema; two M3 `server migrate` runs left both rows byte-identical with no editorial runs, and the checksum for `004` was recorded. This is not deployment, real data migration or full M3. Go format, test, vet and race runs passed. The pinned vector fixture passed 9 recurrence and 4 numbering cases. The M3 slice has no source/vault writes. Automatic scan/upload and production deployment are not shipped; the current browser path is the dedicated single-slot model path, the old synthetic path is optional, and this is not general upload, publication or deployment. Release/deploy/live approval is separate and includes real providers, publication/deploy and live data. Uncertain work is held explicitly rather than automatically recovered. Provenance is recorded in the [handoff](HANDOFF.md).

### Single-slot model browser path (not general upload, publication or deployment)

`LEDGER_MODEL_EDITORIAL=1` on both server and worker enables the dedicated single-slot model path; it is mutually exclusive with `LEDGER_SYNTHETIC_EDITORIAL=1`, which selects the optional old fake deterministic path. The worker reads strict owner-only `editorial-model.json` from the sandbox root (owner-only regular file, no symlinks, fields `campaignId`, `slotId`, `folder`, `archivePath`, `archiveSha256`, `vaultDir`, `modelsPath`, `mapping`), claims only that configured campaign/slot, and requires launcher approval env `LEDGER_EDITORIAL_MODEL_ENDPOINT` `LEDGER_EDITORIAL_CREDENTIAL_ENV` (env var name, never secret). It renews its lease every 5 seconds; failed renewal cancels in-flight engine work without settlement, and expired/uncertain leases are held, not replayed. Browser preview returns all six formats with `Cache-Control: no-store`, bounded in memory, live role recheck and no server draft storage; there is no vault write or publication. Captions may be sent to the configured model provider. Migration `005` extends the `editorial_run` reason constraint to allow `model_rejected`, with its checksum recorded in migration metadata. The old fake path is optional via `LEDGER_SYNTHETIC_EDITORIAL=1` with `LEDGER_CHECK_M3=1 ... integration/run.sh check`; the explicit nonpublishing `worker editorial /abs/manifest.json` command below is separate.

### Explicit M3 editorial worker (nonpublishing)

`worker editorial /abs/manifest.json` is the explicit entry point for the pinned Chronicler engine; it is nonpublishing, persists private SQLite state and the result JSON, and never writes the vault. No browser/demo/check path invokes it implicitly. Normal runs call the real engine after launcher approval. `LEDGER_EDITORIAL_PREFLIGHT=1` validates the marked sandbox, private snapshot paths, hash-verified ZIP, completed session venue/timing and confirmed speaker mapping without inference (no model call or output write).

The owner-only canonical absolute manifest inside the sandbox is strict JSON (no unknown or duplicate fields) containing exact `chronicler.Spec` fields plus required `output`: `RunID`, `CampaignID`, `Campaign`, `Folder`, `SlotID`, `Number`, `Start` (RFC3339), `DurationMinutes`, `GuildID`, `RecordingChannelID`, `Timezone`, `ArchivePath`, `ArchiveSHA256`, `StateDir`, `VaultDir`, `ModelsPath`, `ModelEndpoint`, `CredentialEnv`, `Cast` (`character`, `discordId`, `isGm`), `Mapping`, and `output`. Paths must stay symlink-free in the sandbox, the archive must pass the synthetic Craig ZIP source checks, and `output` must be a new non-overlapping result JSON path (`status`, optional `reason`, `runId`, `modelRevision`, `documents`, `events`, `receipts`, `modelReceipts`, optional `evidence`). [config/editorial-models.example.toml](config/editorial-models.example.toml) shows configurable defaults: `writing` sol/high, `analysis_review` astra/high, enabled `[verifier]`, a local placeholder exact `/chat/completions` endpoint, bounded budgets, and source-default 0.8 creative temperature when blank (writer effort is not overridden).

`LEDGER_ENV=synthetic-<lowercase>` must match the `.gm-ledger-synthetic` marker in the absolute canonical owner-only (0700) `LEDGER_SANDBOX`. A normal run requires launcher approval env `LEDGER_EDITORIAL_MODEL_ENDPOINT` and `LEDGER_EDITORIAL_CREDENTIAL_ENV` to exactly equal manifest `ModelEndpoint` and `CredentialEnv` (an environment variable name, never a secret). No credentials or real data are stored here. Unknown or uncertain editorial work is held, never replayed.

Recorded synthetic evidence: scripted tests exercise the actual engine against a loopback mock provider, not live model inference. `TestLedgerGenerateReachesAnalystAndDoesNotReplay` passed the single astra/high analyst request, no temperature, and held no-replay on repeat; `TestLedgerGenerateCompletesSuccessFlowWithoutPublishing` passed six formats (full, snarky, limerick, dramatic, campaign so far, teaser) with review status, no publication receipts, unchanged vault, high effort, 0.8 only on creative writer/limerick calls, and no replay. The tests cover the Sol exact-span correction and no replay.

Optional M2 parity vectors come from a disposable pinned Scheduler export, never a production checkout or `.git` directory; generate once, then point the Go test at the absolute vectors path:

```sh
node integration/reference-m2.mjs /absolute/path/to/disposable-scheduler-export > /absolute/path/to/vectors.json
LEDGER_PARITY_VECTORS=/absolute/path/to/vectors.json go test ./internal/ledger -run TestSchedulerParityVectors -count=1
```

The dry-run Scheduler importer is read-only, never connects to a database, and reports deterministic JSON to stdout. Set `LEDGER_ENV` to the export snapshot environment because the environment must match the snapshot:

```sh
LEDGER_ENV=synthetic-lanterns go run ./cmd/scheduler-import --dry-run /absolute/path/to/synthetic-export.json
```

Normal migrations are embedded as `001.sql`–`004.sql` and applied/checksum-verified by `server migrate` on disposable synthetic databases only. Fresh database setup and repeat migrations passed, including guarded migration `004` (fresh and repeat runs); the measured M2→M3 check is recorded above, but this is not deployment, real data migration or full M3. The M1→M2 Ledger schema upgrade was independently verified with the actual previously published M1 binary on fresh socket-only PostgreSQL 18.3: with a synthetic preexisting campaign and manual slot, M2 serve refused the old schema, two `server migrate` runs succeeded, and the original campaign owner/assigned GM, slot identity and numbered content persisted. This is a Ledger schema upgrade, not legacy Scheduler data import, backup/restore or deployment. Legacy read routes (`/api/v1/schedule`, `/api/v1/campaigns`, `/api/v1/campaigns/{id}/schedule`, `/workflow`, `/sessions`) use scoped legacy bearer keys; legacy mutation routes return `410 legacy_write_disabled` only with the matching scope (`401`/`403` otherwise). Notification execution is fake-sender-only in tests; the injected PostgreSQL notification integration test passed dispatch, independent retry, held/no resend, redaction and privacy checks. The normal server's `POST /api/scheduler/notifications/dispatch` returns `503 notification_dispatch_disabled`. Scheduler ticks materialize notification plans without sending.

To run the injected PostgreSQL notification integration test, use the dedicated environment and a fresh socket-only database (the test refuses non-empty tables and verifies a Unix-only connection):

```sh
LEDGER_NOTIFY_TEST=1 LEDGER_ENV=synthetic-notify-test LEDGER_SANDBOX=/absolute/path/to/synthetic-sandbox LEDGER_DB_USER=ledger_test go test ./internal/ledger -run TestSchedulerNotifyIntegration -count=1
```

**Limitations:** **Not full M3:** browser editorial is the dedicated single-slot model path, the old fake path is optional, and this is not general upload, publication or deployment; automatic scan/upload and production deployment are not shipped. Release/deploy/live approval is separate and includes real providers, publication/deploy and live data. Uncertain work is held explicitly rather than automatically recovered. The measured M2→M3 check is only a fresh synthetic Ledger schema check, not deployment, real data migration or full M3. **Typed companions** are preserved; older string-only companions default to `Other`. **Unported Discord controls:** only signed synthetic `in`/`out` commands (with their options) and moderation skip/restore preview/confirm buttons are covered; command registration and other Discord controls are unported, with no real Discord connection or delivery. OAuth is a loopback synthetic test provider, not live OAuth. Notification execution is synthetic/fake-only in tests, with no live delivery. **Historical adapter limitations:** the Scheduler importer is dry-run only and performs no actual legacy live import; it preserves historical delivery/processing facts without replaying unsent sends, holds prep delivery, recording-cleanup-only execution, uncertified multipart recording admission, installation-specific account/role mapping and external-consumer settings for review, and does not seed historical worker state into PostgreSQL. There is no live legacy Scheduler data import, backup restore, production data conversion, deployment or exact Scheduler parity claim. The [handoff](HANDOFF.md) records detailed evidence and remaining gaps.

## Start here

| Question | Read |
| --- | --- |
| What is being built, where does it run, and who sees what? | [Architecture](ARCHITECTURE.md) |
| What does the GM or player actually do? | [Product and workflow](docs/product.md) |
| Where do the two existing codebases fit? | [Baseline and port map](docs/port-map.md) |
| What are the records, invariants and migration rules? | [Data and conversion](docs/data.md) |
| How do jobs, private review, recovery and delivery work? | [Server and worker contract](docs/protocol.md) |
| How do we use existing folders without changing them? | [Campaign documents](docs/documents.md) |
| What must the editorial engine preserve? | [Chronicler pipeline](docs/chronicler.md) |
| What do I implement first, and when can we switch? | [Migration runbook](docs/migration.md) and [acceptance matrix](docs/acceptance.md) |
| Where do I resume? | [Implementation handoff](HANDOFF.md) |

The design describes a target. The port map describes inspected source, not a deployed version. Only the handoff records completed milestones. Use synthetic material until the operator explicitly approves a separate test environment. No production action is implied by a documented step.

## License

GM Ledger's original code and documentation are free software and documentation under the **GNU General Public License, version 3 or (at your option) any later version** (SPDX: `GPL-3.0-or-later`). Distributed without warranty. See [LICENSE](LICENSE) for the full GNU GPL v3 text. Keep upstream copyright and license notices. Third-party components retain their own terms. User-owned recordings, books, credentials and campaign material are not included or licensed by this project.
