# Implementation handoff

**M0–M2 local synthetic work and the tested first M3 slice are recorded; stop for review before full M3.** M2 is a verified local synthetic Scheduler port, not exact parity, production readiness, or a migration. The M3 entry covers only a tested first editorial slice, not full M3. See the [parity inventory](docs/parity-inventory.json) for pinned reference behavior and the [README](README.md#try-it-locally) to try the synthetic slice. This is the permanent application checkout. No production data, database conversion, Sync, or deployment is involved.

1. Read [README](README.md), the [documentation map](docs/README.md) and [architecture](ARCHITECTURE.md). Follow the docs map to the contract and migration documents. Treat older standalone-product recommendations as source history, not the new design.
2. Inspect [pinned baselines](docs/port-map.md) in the original sibling checkouts first. Verify both commit and tree IDs. Never run their installers or tests there. Report differences, do not adopt new revisions silently. If supplied only a ZIP, obtain access to the original sources before deriving any implementation.
3. Start [M0 and M1](docs/migration.md) on synthetic inputs only when asked to implement. Deliver an end-to-end thin slice, not another design, not a combined dump of two repositories. The [acceptance gates](docs/acceptance.md) distinguish engineering evidence from actual compatibility.
4. Stop at the authorized milestone. Leave a short, factual handoff here even for partial work. Do not mark a skipped or blocked check as passed.

## Milestone ledger

| Stage | State | Evidence needed to advance |
| --- | --- | --- |
| M0 Reference contracts | Complete for pinned local references | Verified sources, machine-readable port inventory and synthetic baseline vectors |
| M1 First slice | Complete on disposable synthetic data | Built browser, server and worker verified against socket-only PostgreSQL; see below |
| M2 Schedule and community | Verified local synthetic port; not exact parity sign-off | Synthetic M2 harness, pinned parity vectors and dry-run importer below; isolated conversion, restored backups and operator sign-off still required |
| M3 Private editorial work | First local synthetic slice, explicit nonpublishing editorial worker and fresh-database M2→M3 schema check documented; model browser path has no claimed live success; not full M3 | Dedicated single-slot model browser path reads worker-local owner-only `editorial-model.json` and runs pinned Chronicler engine for six formats with no-store preview and worker-local state/result JSON; optional old fake check path; explicit nonpublishing worker; not general upload, publication or deployment; automatic scan/upload and production deployment not shipped; release/deploy/live approval remains separate, including real providers, publication/deploy and live data |
| M4 Safe file publication | Not started | Disposable folder round trip, conflicts, restart and simulated delivery |
| M5 Rehearsal | Not authorized | Separate test vault, isolated conversion, restored backups and operator sign-off |
| M6 Production | Not authorized | Explicit cutover, one writer, reconciliation and rollback evidence |

## M0 reference evidence

M0 added `docs/parity-inventory.json`. Both sibling HEADs, tree IDs and tracked path counts match [the pins](docs/port-map.md); both remained clean on `main`, with the same ignored-path status before and after. Only `git --no-optional-locks` checks and pinned archive exports accessed the originals. No ignored files were copied or opened; no original builds, Git writes or counter updates. No baseline application code was reused.

Checks ran in disposable exports with separate caches and browser profiles. Runtime tests used a loopback-only network sandbox namespace, local browser, fake peers and, for Scheduler, a private PostgreSQL Unix socket (no TCP). The test database identified itself as `scheduler_reference`, role `ledger_test`, Unix connection. No production deployment identity or external API consumer was probed.

| Reference check | Result |
| --- | --- |
| Scheduler, Node 26.15.0: `npm ci --no-audit --no-fund` | Passed; Prisma Client 6.19.3 generated. npm blocked three dependency lifecycle scripts but the root generation succeeded. |
| Scheduler: `npm run test:all` with explicit `TEST_DATABASE_URL` | First run: 143 passed, 91 failed during Prisma test setup; coverage gates failed. Reproduced migration in the disposable database after adding a read-only `/etc/os-release` to the sandbox; all four migrations passed. Full rerun with that mount: **234 passed, 0 failed/skipped**, exit 0. Backend 98.63% lines/93.26% branches; scheduling 100%/99.23%; frontend 96.47%/92.70%. PostgreSQL 18.3 was used, not the packaged 18.7 image. |
| Chronicler web: `npm ci --ignore-scripts --no-audit --no-fund`, `node node_modules/typescript/bin/tsc --noEmit`, `node node_modules/vite/bin/vite.js build` with a scratch `GM_CHRONICLER_BUILD_COUNTER` | Passed; Vite ignored dependency `use client` directives. |
| Chronicler browser: `node --test --test-concurrency=2 test/*.test.mjs` | **9 passed, 0 failed/skipped**. |
| Chronicler Go: `CGO_ENABLED=0 go test -json -count=1 ./...` and `CGO_ENABLED=0 go vet ./...` | Both exit 0; **302 top-level tests**, 1,086 passes including subtests, no skips. Initial sandbox wrapper could not resolve the host's `go` symlink; using the real toolchain directory exposed a missing external linker. Pure-Go rerun passed without changing the source. |

## M1 implementation and evidence

Changed paths: `cmd/{server,worker}/main.go`, `internal/ledger/` (SQL, store, auth, configuration and queue), `go.mod`, `go.sum`, `web/` (JSX/CSS, embedded Vite assets, manifest/lock and notices), `integration/{run.sh,provider.py,check.mjs}`, `README.md` and this handoff. `web/dist/` and `web/node_modules/` are ignored build products.

| Acceptance | Verified observation |
| --- | --- |
| M1.1 | Missing/wrong marker and unmigrated serve refused. Migration and worker registration each ran twice. Real OAuth code flow with the loopback fake provider. Campaign, folder, two string cast IDs, completed UTC slot and login reopened after server relaunch. |
| M1.2 | Anonymous `401`, signed-in outsider `403`, foreign cast/path ID rejected, wrong CSRF `403`, stale two-tab save `409` with unsaved text retained, wrong worker folder `422`. Rejected changes did not mutate the campaign. |
| M1.3–M1.4 | With the actual worker stopped, the browser queued work and the same job survived a server restart. Concurrent claims produced `200`/`204`; identical request IDs replayed. Wrong token `401`, mixed environment `403`. The harness discarded the first event acknowledgement body, replayed the same event with `200` and no duplicate, and rejected sequence 2. Expired lease event/settle both returned `409`; the real worker claimed attempt 2. Identical settle replay `200`, divergent settle `409`, post-terminal event `409`. Database: one job, one verified result and two progress rows (one per attempt); browser shows only the current attempt's row. |
| M1.3 no source writes | Worker operated on an OS read-only bind mount. A write probe failed; before/after path, mode and byte-hash manifests matched. Inspection reported glossary/notes presence and a consistent authoritative roster of two, not source contents. |
| M1.5 | Built Chromium checks at 320, 390 and 1440 px: no horizontal overflow, retained values on reload, Back navigation, visible keyboard focus and no page errors. |

Exact gates: `npm ci --offline --ignore-scripts --no-audit --no-fund`, `npm run build`, `cmp web/public/THIRD_PARTY_NOTICES.txt web/dist/THIRD_PARTY_NOTICES.txt`, `gofmt -l cmd internal web/assets.go` (no output), `CGO_ENABLED=0 go test ./...` (M1 checkpoint compile only; no Go test files then), `CGO_ENABLED=0 go vet ./...`, `bash -n integration/run.sh`, `node --check integration/check.mjs`, Python AST parse of `integration/provider.py`, and `LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check` all passed. The last gate ran inside a loopback-only network sandbox namespace on ports 18721/18722 with fresh default-durability PostgreSQL on a private Unix socket, Go 1.27.5, Node 26.15.0 and Chromium 159. The initial pgx configuration failed (lookup panic, then empty service-name lookup); the corrected Unix-only configuration passed. Early browser checks also exposed a fake-provider CSP redirect refusal and an ambiguous queued-state locator; both were corrected and the full gate reran. The first M1 isolated launcher failed before testing because `/trial` did not exist in the read-only OS view; the corrected launcher used a scratch bind at `/tmp`. No test services were left running.

**Scope limits:** Synthetic local sign-in, single designated worker/folder, manual completed slot, polling, 8-second test leases and read-only inspection. No live OAuth, recurrence/attendance, Discord, editorial work, real file access, or effect delivery. No production outage or database power-loss simulation.

## M2 local synthetic Scheduler port evidence

M2 added the verified local synthetic Scheduler slice across `internal/ledger/` (scheduler campaigns/settings/rules/slots/cast/attendance, keys, legacy routes, signed Discord interactions, notification planning/dispatch classification, tick and `003.sql`), `cmd/server/main.go`, `cmd/scheduler-import/`, `web/src/` schedule UI, `integration/{run.sh,check-m2.mjs,reference-m2.mjs}`, `web/` build artifacts, `README.md` and this handoff. No production database or data was inspected or converted.

The existing disposable demo now exposes `/schedule` (and the **Schedule** navigation link): sign in with the loopback test provider, create a schedule campaign, configure cast and a recurrence rule, launch it to materialize sessions, then inspect agenda/timeline, skipped sessions, settings and attendance. M1 behavior remains available in the same demo.

Check commands (M1 and M2 harnesses share the disposable PostgreSQL/Chromium setup described above; both passed after fixing the M1 keyboard assertion for the new role control):

```sh
# M1
LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check

# M2 local synthetic scheduler harness
LEDGER_CHECK_M2=1 LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check
```

M2 harness coverage includes `/schedule` campaign lifecycle, recurrence and slot behavior, role/ownership/CSRF/revision checks, attendance, scoped API keys, legacy read shapes and `410 legacy_write_disabled` mutation responses, signed synthetic Discord interaction panels/buttons, fresh database setup and repeat migrations, responsive browser reload/Back behavior and unchanged source path/hash/mode manifest. Go test, vet, format and race runs passed. It does not validate production cutover; this harness is distinct from the separate M1→M2 Ledger schema upgrade probe below.

Pinned reference vectors are generated only from an absolute path to a disposable Scheduler export (the generator rejects `.git`, missing `server/schedule.js` or non-absolute paths), then consumed by the Go parity test:

```sh
node integration/reference-m2.mjs /absolute/path/to/disposable-scheduler-export > /absolute/path/to/vectors.json
LEDGER_PARITY_VECTORS=/absolute/path/to/vectors.json go test ./internal/ledger -run TestSchedulerParityVectors -count=1
```

The unset `LEDGER_PARITY_VECTORS` test is skipped. The verified pinned fixture passed 9 recurrence and 4 numbering cases (recurrence/DST and slot-numbering); passing them is narrow arithmetic parity, not full product parity.

Normal schema changes stay in the guarded migration path: embedded `001.sql`–`004.sql` are applied and checksum-verified by `server migrate` on disposable synthetic databases. Fresh database setup and repeat migrations passed, including guarded migration `004` in fresh and repeat runs. The M1→M2 Ledger schema upgrade was independently verified with the actual previously published M1 binary on fresh socket-only PostgreSQL 18.3: with a synthetic preexisting campaign and manual slot, M2 serve refused the old schema, two `server migrate` runs succeeded, and the original campaign owner/assigned GM, slot identity and numbered content persisted. The measured M2→M3 Ledger schema check on a fresh Unix-socket synthetic database is recorded under M3 below. These are Ledger schema upgrade checks, not legacy Scheduler data import, backup/restore, deployment, real data migration or full M3. The Scheduler importer is separate, dry-run only and read-only. Set `LEDGER_ENV` to the export snapshot environment because the environment must match the snapshot:

```sh
LEDGER_ENV=synthetic-lanterns go run ./cmd/scheduler-import --dry-run /absolute/path/to/synthetic-export.json
```

It never opens a database, writes only canonical JSON report to stdout on success, rejects unknown schemas/fields/duplicate keys/trailing JSON, preserves historical delivery/processing facts without replaying unsent sends, and marks restricted attendance history as not for publication. No actual legacy live import or restore was performed.

Legacy compatibility is partial: scoped bearer keys serve `GET /api/v1/schedule`, `/api/v1/campaigns`, `/api/v1/campaigns/{id}/schedule`, `/api/v1/campaigns/{id}/workflow` and `/api/v1/campaigns/{id}/sessions` (including offset pagination). Legacy mutation routes for processing start/result/progress, retries claim, notes read/write and next-content return `410 legacy_write_disabled` only after validating the matching scope; missing/invalid keys return `401` and insufficient scope returns `403`. Legacy shapes are a compatibility surface, not proof of exact Scheduler parity.

Notification execution is fake-only: scheduler ticks materialize plans/intents/jobs in synthetic PostgreSQL. The injected PostgreSQL notification integration test (`TestSchedulerNotifyIntegration`) passed dispatch, independent retry, held/no resend, redaction and privacy checks. It needs the dedicated environment and a fresh socket-only `gm_ledger_test` database because it refuses non-empty tables and verifies a Unix-only connection identity:

```sh
LEDGER_NOTIFY_TEST=1 LEDGER_ENV=synthetic-notify-test LEDGER_SANDBOX=/absolute/path/to/synthetic-sandbox LEDGER_DB_USER=ledger_test go test ./internal/ledger -run TestSchedulerNotifyIntegration -count=1
```

The sandbox marker must contain `synthetic-notify-test` and its socket directory must be private. The normal server wires no sender, so `POST /api/scheduler/notifications/dispatch` returns `503 notification_dispatch_disabled`; no real Discord delivery occurs.

**M2 limitations:** **Typed companions:** typed companions are preserved; older string-only companions default to `Other`. **Unported Discord controls:** signed synthetic interactions cover only `in`/`out` commands (with their options) and moderation skip/restore preview/confirm buttons; command registration and other Discord controls are unported, with no real Discord connection or delivery. OAuth is only the loopback synthetic fake provider; notifications have synthetic planning and fake-sender execution only. **Historical adapter limitations:** the importer is dry-run only and performs no actual legacy live import; it preserves historical delivery/processing facts without replaying unsent sends, holds prep delivery, recording-cleanup-only execution, uncertified multipart recording admission and installation-specific account/role mapping/external-consumer settings for review, and does not seed historical worker state into PostgreSQL. No live legacy Scheduler data import, backup restore, production data conversion or deployment is claimed. This is not exact Scheduler parity.

### M3 first slice evidence (tested; not full M3)

Changed paths: M3 server/worker/editorial implementation, guarded `004.sql`, integration M3 check and first-slice M3 browser check, `config/editorial-models.example.toml`, `README.md` and this handoff. This is a local synthetic slice only.

Canonical check, after the web build:

```sh
LEDGER_CHECK_M3=1 LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check
```

- Check-only with an automatic synthetic fixture and a fixed fixture name; there is no M3 demo and no source writes.
- The fixture is a synthetic nested Craig ZIP. The Ledger server is authoritative and freezes the cast; the designated worker's preflight validates the marked sandbox, private snapshot paths, hash-verified ZIP, completed session venue/timing and confirmed speaker mapping without inference.
- The check-only worker keeps an owner-only file journal (not SQLite). The explicit editorial worker below persists private SQLite state and result JSON. The server keeps no draft storage; preview is bounded, in-memory, and no-store with a live role recheck.
- Recap is fake, deterministic, and dialogue-based; review is simulated.
- The first-slice M3 browser check passed: player/anonymous/CSRF/stale denial; queued server restart; ready worker restart with exact bytes; mid-flight logout denied; expired attempt held and not replayed; terminal settle replay; geometry at 320/390/1440.
- Migration `004` is guarded. Fresh and repeat runs passed. Measured M2→M3 check on a fresh Unix-socket synthetic database: the actual previously published M2 binary ran migrate, then test SQL seeded a fixture campaign and manual slot; actual M3 serve refused the old schema; two M3 `server migrate` runs left both rows byte-identical with no editorial runs, and the checksum for `004` was recorded. This is not deployment, real data migration or full M3.

### M3 explicit editorial worker (nonpublishing)

Changed in this entry: `config/editorial-models.example.toml`, `README.md`, this handoff. No credentials or real data; no implicit browser run.

- Invocation: `worker editorial /abs/manifest.json`. Nonpublishing; persists private SQLite state and the explicit new result JSON, never the vault. Normal runs call the real pinned Chronicler engine after launcher approval; scripted tests exercise the actual engine but not live model inference. `LEDGER_EDITORIAL_PREFLIGHT=1` validates the marked sandbox, private snapshot paths, hash-verified ZIP, completed session venue/timing and confirmed speaker mapping without inference (no model call or output write). Sol exact-span correction is covered; no replay.
- Manifest: owner-only canonical absolute strict JSON inside sandbox (no unknown/duplicate fields), exact fields from `edition.go`/`ledger.go`: `RunID`, `CampaignID`, `Campaign`, `Folder`, `SlotID`, `Number`, `Start` (RFC3339), `DurationMinutes`, `GuildID`, `RecordingChannelID`, `Timezone`, `ArchivePath`, `ArchiveSHA256`, `StateDir`, `VaultDir`, `ModelsPath`, `ModelEndpoint`, `CredentialEnv`, `Cast` (`character`, `discordId`, `isGm`), `Mapping`, plus required `output` (new, non-overlapping result JSON path: `status`, optional `reason`, `runId`, `modelRevision`, `documents`, `events`, `receipts`, `modelReceipts`, optional `evidence`). Paths must be symlink-free inside sandbox; archive must pass hash-verified synthetic Craig ZIP checks.
- Environment: `LEDGER_ENV=synthetic-<lowercase>` matches `.gm-ledger-synthetic` marker in absolute owner-only (0700) `LEDGER_SANDBOX`; launcher approval vars `LEDGER_EDITORIAL_MODEL_ENDPOINT` and `LEDGER_EDITORIAL_CREDENTIAL_ENV` must exactly equal manifest `ModelEndpoint` and `CredentialEnv` (env var name, never a secret). Unknown/held work is not replayed.
- Model example: configurable `writing` sol/high and `analysis_review` astra/high, local placeholder exact `/chat/completions` endpoint, empty `[verifier]` table enabling verification via the writing route, bounded budgets, creative temperature 0.8 default when blank with writer effort not overridden.
- Recorded synthetic evidence: actual engine + loopback mock provider, not live model inference. `TestLedgerGenerateReachesAnalystAndDoesNotReplay` passed single astra/high analyst call, no temperature, repeated Generate held with no replay; `TestLedgerGenerateCompletesSuccessFlowWithoutPublishing` passed six formats (full, snarky, limerick, dramatic, campaign so far, teaser), review status, no publication receipts, unchanged vault, high effort, 0.8 only on creative writer/limerick calls, and repeat no replay. Covers Sol exact-span correction and no replay.

### M3 dedicated single-slot model browser path

Changed paths include `cmd/worker/editorial_model.go`, `internal/ledger/005.sql`, `integration/check-model.mjs`, `integration/model-fixture.py`, `integration/model-provider.py`, `integration/run.sh`, `README.md` and `HANDOFF.md`.

- Current dedicated single-slot path: `LEDGER_MODEL_EDITORIAL=1` on server and worker; worker reads worker-local owner-only `editorial-model.json` strict JSON read struct (`campaignId`, `slotId`, `folder`, `archivePath`, `archiveSha256`, `vaultDir`, `modelsPath`, `mapping`) and claims only that configured campaign/slot.
- Flags: `LEDGER_MODEL_EDITORIAL=1` and `LEDGER_SYNTHETIC_EDITORIAL=1` are mutually exclusive; old fake deterministic path is optional. Worker requires launcher approval env `LEDGER_EDITORIAL_MODEL_ENDPOINT` and `LEDGER_EDITORIAL_CREDENTIAL_ENV` (env var name, never secret). Explicit nonpublishing `worker editorial /abs/manifest.json` command remains separate.
- Leases renew every 5 seconds; failed renewal cancels in-flight engine work without settlement; expired or uncertain leases are held, not replayed.
- Browser preview returns all six formats bounded in-memory with `Cache-Control: no-store`, live role recheck and no server draft storage; private state/result JSON stays worker-local; no vault write or publication. This is not general upload, publication or deployment.
- Migration `005` extends the `editorial_run` reason constraint to allow `model_rejected`, with migration checksum metadata.
- Canonical check command (no live test success claim):

```sh
LEDGER_CHECK_MODEL=1 LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check
```

Provenance:

| Source | Pin / SHA256 | Use |
| --- | --- | --- |
| `gm-chronicler` | commit `715edf30b9118df47958f99628a29ee92d3ecf08` | Pinned upstream reference |
| `source.go` | `f29120d17d58abd6e762d998d713e9ffc0cae3124395f7c03f847c36101e5860` | Reused parser/resolver |
| `models.go` | `00e0b47edac200a7de4a30247e08b3f0f594734e692963e714f59666d11fa778` | Adapted small review verdict/citation validation subset |

License: `GPL-3.0-or-later`.

Explicitly not shipped: automatic scan/upload and production deployment; the current browser path is the dedicated single-slot model path, the old fake check path is optional, and this is not general upload, publication or deployment. The real pinned Chronicler engine and all six formats are also available via the explicit nonpublishing worker using private SQLite state and result JSON. Later release/deploy/live approval is separate and includes real providers, publication/deploy and live data. Uncertain work is held explicitly rather than automatically recovered; no replay.

Next entry format: milestone, changed paths, revision state, exact checks and outcomes, known gaps, decision needed, next runnable task. Do not put installation names, private logs or credentials here.
