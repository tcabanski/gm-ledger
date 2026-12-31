# Implementation handoff

**M0–M2 local synthetic work and bounded M3 local synthetic scope; owner approved continuing.** M2 is a verified local synthetic Scheduler port, not exact parity, production readiness, or a migration. The M3 section covers only the final local synthetic bounded editorial scope, including the bounded managed slice, not full M3 or a complete M3.1–M3.5 matrix. See the [parity inventory](docs/parity-inventory.json) for pinned reference behavior and the [README](README.md#try-it-locally) to try the synthetic slice. This is the permanent application checkout. No production data, database conversion, Sync, or deployment is involved. **Latest bounded M3 local synthetic scope (2026-12-30):** the final scope adds automatic optional opening-recap and no-event news/sports/chatter classification (retaining mixed fresh play and original cues for audit; classification is intentionally automatic only, manual classification not offered), normal-live-superadmin exact writing and analysis/review model-name changes when the assigned worker opts in (CAS and older-run pinning; no credential or endpoint changes), and stricter role boundaries (GMs only scheduling their own campaigns, including effective Act as GM; players only their own Discord `in`/`out`). An earlier independently verified revision passed the full isolated regression batch recorded below before the final refinements. Focused checks for the final refinements have passed: Go tests for announced opening-recap detection and no-recap mixed sports/news/fresh play, loopback `Generate` opening-recap/no-event payloads, and M3.4 declined limerick correction, rewrite cap and protected finding. The final full rerun has not yet been recorded. The bounded local synthetic editorial slice includes the dedicated model path, managed inbox/Drive path with worker-only Drive refresh and opt-in daily 03:00 discovery, cooperative stop, explicit safe-checkpoint resume, browser private edit of ready managed runs, standalone worker-side private SRT/VTT import, separate worker-local `PrivateEdit`, and the additions below. Managed browser coverage exercises safe-checkpoint stop/resume and keeps unsafe-stop isolation/unsafe-resume denial as a distinct negative. Private preview serves ready runs only. Coverage targets and explicit remaining limits are in [editorial operations](docs/editorial.md); no individual M3.1–M3.5 matrix rows are claimed proved. The ready managed preview evidence summary is bounded and read-only; classification is intentionally automatic only and manual classification is not offered. No commit SHA is asserted here; no complete matrix, deployment, live validation/providers, publication or complete M3 is claimed.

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
| M3 Private editorial work | Bounded final local synthetic M3 scope; prior full isolated regression batch passed before final refinements; focused final-refinement checks passed; final full rerun not yet recorded; not full M3 or a complete M3.1–M3.5 matrix | Dedicated single-slot model path and bounded managed path (worker-local inbox/Drive intake with worker-only Drive refresh, opt-in daily 03:00 discovery, scan policy and migration `006`, strict history/library, cooperative stop, explicit safe-checkpoint resume, standalone worker-side private SRT/VTT import); automatic optional opening-recap and no-event news/sports/chatter classification (mixed fresh play retained, original cues audited; classification intentionally automatic only, manual classification not offered); optional old fake check path; browser private edit of ready managed runs with same-ID status readback after lost response; ready managed preview bounded evidence summary; preview revocation/offline/no-leak; separate worker-local `PrivateEdit` reviewed only; worker-opt-in exact writing/analysis-review model-name and reasoning-effort changes (normal live superadmin only, assigned worker owner-only TOML, CAS, future runs only, older runs pinned, no credential/endpoint/other-alias editing); GMs only scheduling own campaigns including effective Act as GM, players own Discord `in`/`out` only; remaining limits: non-text library formats excluded, worker-only SRT/VTT, general browser upload deferred per protocol, explicit terminal retry not implemented (held, no retry), no live validation/provider/Drive, no publication/deployment/release; no real-data migration or complete M3 claim |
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

## M3 bounded editorial slice evidence (local synthetic; not full M3)

M3 is a local synthetic slice only, not complete M3, deployment, production publication or real-data migration. It adds guarded migrations `004.sql`–`006.sql`, server/worker editorial code, minimal web UI and opt-in harnesses on top of M0–M2. No real credentials, live provider inference, live Drive, vault/inbox writes, publication receipts, Discord delivery or production data are involved.

Implemented bounded paths:

- **Optional old fake check path:** check-only deterministic fixture (`LEDGER_SYNTHETIC_EDITORIAL=1` with `LEDGER_CHECK_M3=1`), no M3 demo and no source writes. The Ledger server remains authoritative and freezes cast; preflight validates the marked sandbox, private snapshot paths, hash-verified ZIP, completed session venue/timing and confirmed speaker mapping without inference.
- **Dedicated single-slot model path:** `LEDGER_MODEL_EDITORIAL=1`; the worker reads worker-local owner-only strict `editorial-model.json` (`campaignId`, `slotId`, `folder`, `archivePath`, `archiveSha256`, `vaultDir`, `modelsPath`, `mapping`) and claims only that campaign/slot. Leases renew every 5 seconds (30-second server lease); failed renewal cancels in-flight engine work without settlement, and expired or uncertain leases are held, not replayed. Browser preview returns all six formats from the pinned Chronicler engine with `Cache-Control: no-store`; private state/result JSON stays worker-local.
- **Bounded managed path:** `LEDGER_MODEL_EDITORIAL=1` and `LEDGER_MANAGED_EDITORIAL=1` enable managed editorial. Worker-local owner-only strict `editorial-managed.json` binds 1–64 unique campaign/folder pairs with optional local inbox and/or Drive binding and optional `library`. Local inbox discovery is non-mutating and bounded to 64 entries/regular single-link ZIPs; accepted single-recording Craig ZIPs require one `info.txt` and one `.srt`/`.vtt`, ignore `raw`/`*.raw`, reject unsafe/duplicate/multipart inputs, and enter owner-only `managed-spool/<sha256>.zip` after size/SHA-256 checks. Duplicate bytes deduplicate; same normalized identity with different bytes settles `ambiguous`; invalid/rejected/unavailable/empty scans settle bounded failure reasons. Scan policy adds UTC cutoff, opt-in daily 03:00 tick with durable day dedupe, manual oldest-eligible selection, revision checks and one queued slot. Managed runs enforce strict prior-history cutoff/digest/sanitization and configured Markdown/text library role/scope/number filtering before inference. Model analysis automatically excludes an optional opening recap (plainly announced with clear return to live play, or semantic opening past-play narration) and classifies no-event real-world news, sports, weather, politics, logistics, dead air and unrelated table chatter as `no_event`, never recap or evidence; mixed turns retain their in-game fresh-play beat and original numbered cues are preserved for audit. Classification is intentionally automatic only; manual classification is not offered. Managed browser previews are no-store; ready managed previews include the bounded read-only `Verified evidence` summary. Routing defaults to read-only/no-store and calls no provider.
- **Drive:** configured `folderId` with exactly one of `tokenEnv` or `refresh`. Refresh uses worker-only environment credentials obtained out-of-band (no in-app OAuth flow) and keeps short-lived read-only access tokens only in worker process memory. Listing is bounded to 64 files/pages; downloads pin `headRevisionId`, verify size/SHA-256 and block redirects. Matching loopback overrides exist only for mocked tests. Browser checks use local inbox, not Drive.
- **Cooperative stop and explicit resume:** managed stop requires current campaign revision, CSRF and live write role. Queued work settles `held`/`stopped` with `stopRequested`; running work receives a stop signal and settles without automatic resume, retry, requeue or replay. `Resume processing` is shown only for a safe checkpoint (`held`, reason `stopped`, `resumeCheckpoint: true`, `resumeRequested: false`, matching worker/folder/campaign revision and model mode); the explicit resume POST requires current revision, CSRF, live write role and current attempt, resumes once from the private SQLite checkpoint with pinned model revision and staged archive, and clears checkpoint/resume flags. Other held/uncertain states are not shown a resume control and return `409 conflict` without mutation. Managed browser coverage exercises safe-checkpoint stop/resume as summarized above; unsafe-stop isolation and unsafe-resume denial remain a distinct browser negative.
- **Browser private edit:** a normal live super admin with operator grant can edit a selected document of a ready managed run with current campaign/document revisions, CSRF, live write role and designated worker/folder; assigned GMs, acting GMs and players cannot perform private editorial actions. Server edit text stays only in transient process memory (one pending relay, bounded TTL, cleared on claim or expiry; PostgreSQL stores no draft text) and is sent once to the worker; the worker owns the durable private revision and independent-review receipt in worker-local SQLite/result JSON. On lost/timeout/uncertain POST response, the browser reads back `GET .../edit/{id}` for the same edit ID without resending; accepted status refreshes the preview, while unresolved status preserves local text and reports ambiguity. Reopening the private recap is the authoritative check; no blind retry or resend occurs. After a server and worker restart, same-ID status readback returns the accepted worker-only receipt with `no-store`, unknown edit IDs return `404 not_found` without replay, and model calls and preview stay unchanged.
- **Explicit nonpublishing worker paths:** `worker editorial /abs/manifest.json` persists private SQLite state and explicit new result JSON, never the vault, and supports exact optional `PrivateCaptions: true` for separate worker-side private SRT/VTT import (owner-only `.srt`/`.vtt`, deterministic temporary synthetic ZIP, provenance `private supplied captions (unverified venue/identity)`, preflight without model/output writes) and exact optional `PrivateEdit` (`kind`, `expectedRevision`, `replacement`; independent review, revision history, rollback on invalid review, no vault/publication/approval). Worker-local `PrivateEdit` remains separate from browser private editing and is reviewed only at the local manifest/worker boundary. `LEDGER_EDITORIAL_PREFLIGHT=1` validates without inference or permanent writes. Normal manifest runs require launcher endpoint/credential-env approval matching the manifest; secret values stay out of manifests and docs.
- **Preview denials and no leak:** the private preview route serves only `ready` runs; stopped or held runs expose status/checkpoint information, not a preview. Preview access rechecks live session/role after the worker claim: revoked session/role and offline workers return exact no-store denials with no private draft/secret bytes, and the preview sequence writes no private draft/secret bytes to server logs.
- **Opt-in worker-local model changes:** model routing defaults to read-only. With assigned-worker-only `LEDGER_EDITORIAL_MODEL_SETTINGS=1`, a normal live super admin with operator grant (not an assigned GM, acting GM or player) can change exact `writing` and `analysis_review` model names (free exact text, not a pick list) plus writing, analysis-review and creative-drafting reasoning efforts in that worker's owner-only single-link TOML (exclusive worker writer, revision-checked CAS atomic update). Changes apply to future runs only, leave existing and older runs pinned to their model revision, queue no work and make no provider call; credential references, connections/endpoints, prompts and other aliases/settings are not editable or changed (endpoints, prompts and credentials are not exposed). Without the flag, stale revision or invalid config it remains read-only/unavailable. See [Editorial operations](docs/editorial.md).

### Independently verified revision results (full isolated regression batch)

The earlier independently verified revision passed the full isolated regression batch below before the final refinements. No commit SHA is asserted here; these are historical recorded batch outcomes, not a final rerun after the latest refinements and not a complete-matrix claim:

- Web and syntax checks: Vite production build passed; JavaScript syntax check passed; `gofmt` and diff check passed with no formatting delta.
- Go checks: `go test -race -count=1 ./...` passed with synthetic Scheduler parity vectors; `go vet ./...` passed; `go mod verify` passed.
- Browser checks: all five modes passed, run one at a time against built artifacts: M1, M2 (including the fixed legacy response shape after recheck), legacy fake M3, dedicated MODEL and managed MANAGED. Coverage targets geometry/role/CSRF/stale/restart/no-replay, managed/local-inbox flows, browser private edit with same-ID status readback after a lost POST response and after server/worker restart from the worker-only receipt without replay or model calls, safe-checkpoint stop/resume, ready managed evidence summary, preview revocation/offline/no-leak, and opt-in worker-local reasoning-effort changes with read-only default. Unsafe-stop isolation and unsafe-resume denial remain a distinct browser negative; other modes are unchanged. Managed browser coverage also targets a 409 `stale_revision` no-store preview with an exact `{"error":"stale_revision"}` body and no extra provider calls after the scan policy revision bump. No browser check exercises Drive, daily-tick scheduling or live inference; Go/DB checks cover Drive discovery/refresh and the daily scan schedule separately.
- Database opt-in tests: `bash integration/run.sh db-check` passed both tests, each on a fresh empty disposable socket-only cluster: `TestSchedulerNotifyIntegration` and `TestManagedEditorialScanScheduleIntegration`. The wrapper prepares the exact synthetic environment, 0600 marker and only its intended opt-in environment variable, and fails closed on skip.
- Schema baseline upgrade/refusal: passed from baseline `ad66717` to current migration `006` on a fresh disposable Unix-socket database: baseline migrate, explicit synthetic account row insert, current `server migrate` run twice preserving the account row and recording the `006` checksum, and baseline refusal of the `006` schema.

Ready managed previews expose only the bounded read-only Verified evidence summary; opening-recap and no-event classification is intentionally automatic only (manual classification not offered), and legacy, unmanaged, stopped and held previews do not expose the summary. Browser private editing is scoped to ready managed runs; worker-local `PrivateEdit` remains separate and reviewed only. The schema probe and database tests use disposable local synthetic data only. No live validation/provider/live Drive run, production OAuth/consent, publication, deployment, real-data migration or complete M3 pass is claimed.

### Earlier bounded M3 evidence retained (historical local synthetic checks)

These earlier local checks are retained for context; they are not additional pass claims beyond the independently verified batch above:

- The first fake-slice browser check passed player/anonymous/CSRF/stale denial, queued server restart, ready worker restart with exact bytes, mid-flight logout denial, expired-attempt hold without replay, terminal-settle replay and 320/390/1440 geometry. Migration `004` passed fresh/repeat checks and the measured M2→M3 probe preserved seeded campaign/slot rows with no editorial runs; migration `005` added the `model_rejected` run reason. These do not prove deployment, real data migration or full M3.
- Actual-engine tests with a loopback mock provider recorded all six formats, review status, no publication receipts, unchanged vault and no replay; preflight recorded no model call or output write, and Sol exact-span correction did not replay.
- Managed local synthetic checks recorded offline scan queue/restart, empty/rejected scans, verified spool, confirmed mapping/idempotent queue/conflict denial, worker restart returning identical six-format preview without model replay, anonymous/role denial without draft leak, duplicate digest/repack `recording_conflict` without mutation, and on-demand no-store routing inspection with no provider call. Drive discovery, auth refresh and immutable download are covered only by Go tests against local mocked Drive, not the browser.

### Final-refinement focused checks (passed)

The prior full isolated regression batch passed before the final refinements. Focused checks for the final refinements passed:

- Go opening-recap classification: `TestAnnouncedOpeningRecapDetection`, `TestNoRecapWithInterleavedSportsNewsAndFreshPlay` (`internal/chronicler`).
- Loopback `Generate` opening-recap/no-event payloads: `TestLedgerGenerateOpeningRecapNoEventPayloads` (`internal/chronicler`).
- M3.4 edit behavior: `TestLedgerLimerickDeclinedCorrectionKeepsReviewedOriginalWithinBudget` and `TestLedgerEditPrivateDraftHoldsFindingsAndMechanicalFailures` (including `protected at rewrite cap` and `eligible finding at rewrite cap`; `internal/chronicler`).

The final full rerun against these final refinements has not yet been recorded.

Reproduce the focused checks:

```sh
CGO_ENABLED=0 go test ./internal/chronicler -run '^(TestAnnouncedOpeningRecapDetection|TestNoRecapWithInterleavedSportsNewsAndFreshPlay|TestLedgerGenerateOpeningRecapNoEventPayloads|TestLedgerLimerickDeclinedCorrectionKeepsReviewedOriginalWithinBudget|TestLedgerEditPrivateDraftHoldsFindingsAndMechanicalFailures)$' -count=1
```

### Reproducible verification commands

```sh
# Web build prerequisite
(cd web && npm ci --ignore-scripts --no-audit --no-fund && npm run build)

# Go full package batch and static gates
gofmt -l cmd internal web/assets.go
CGO_ENABLED=0 go test -race -count=1 ./...
CGO_ENABLED=0 go vet ./...
go mod verify

# Five browser modes (run one at a time)
LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check
LEDGER_CHECK_M2=1 LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check
LEDGER_CHECK_M3=1 LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check
LEDGER_CHECK_MODEL=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check
LEDGER_CHECK_MANAGED=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check

# Repeatable wrapper for both opt-in database tests (fresh separate disposable socket-only clusters)
bash integration/run.sh db-check

# Individual opt-in database tests (run separately on fresh empty socket DBs)
LEDGER_NOTIFY_TEST=1 LEDGER_ENV=synthetic-notify-test LEDGER_SANDBOX=/absolute/path/to/synthetic-sandbox LEDGER_DB_USER=ledger_test go test ./internal/ledger -run TestSchedulerNotifyIntegration -count=1
LEDGER_EDITORIAL_SCAN_TEST=1 LEDGER_ENV=synthetic-editorial-scan-test LEDGER_SANDBOX=/absolute/path/to/synthetic-sandbox LEDGER_DB_USER=ledger_test go test ./internal/ledger -run TestManagedEditorialScanScheduleIntegration -count=1

# Guarded schema-upgrade probe (reviewed baseline ad66717 -> 006)
LEDGER_CHECK_SCHEMA_UPGRADE=1 LEDGER_SCHEMA_BASELINE_BIN=/abs/path/to/earlier/server bash integration/check-schema-upgrade.sh
```

The browser modes are mutually exclusive; `LEDGER_TEST_RO=1` adds the OS read-only source mount for M1 and the old fake M3 check. Browser checks use disposable PostgreSQL, Chromium and loopback model/local fixtures, not production or live services.

### Known gaps and exclusions

**Blocked old parity items (individually; not resolved by this batch):**

- Legacy Scheduler API compatibility is partial: scoped read routes and offset pagination exist, and legacy mutations return `410 legacy_write_disabled`; this is not exact Scheduler parity.
- Unported Discord controls: signed synthetic interactions cover only `in`/`out` commands and moderation skip/restore preview/confirm; command registration and other Discord controls remain unported.
- No real Discord connection or delivery.
- Historical Scheduler importer remains dry-run only: no live legacy data import, no historical worker-state seeding into PostgreSQL, and no backup/restore or production data conversion.
- OAuth remains a loopback synthetic fake provider: no interactive OAuth consent UI, durable credential store, production OAuth, live validation or live Drive verification.
- Ready managed previews contain only the bounded read-only Verified evidence summary; legacy, unmanaged, stopped and held previews expose no summary.
- Raw evidence browsing and raw repair/repack ingestion are not implemented.
- Configured library remains text-only (`.md`, `.markdown`, `.txt`); non-text library formats remain excluded.
- Only normal-live-superadmin, worker-opt-in exact writing/analysis-review model-name and reasoning-effort changes are exposed for future runs with CAS and older-run pinning; credential, connection/endpoint, other-alias and prompt editing are not supported.
- Explicit terminal retry is not implemented (held, no retry), and there is no automatic retry/requeue for held or uncertain work: stop/resume is limited to explicit safe-checkpoint `Resume processing`; unsafe-stop isolation and unsafe-resume denial remain distinct browser negatives; browser controls for other held states have no retry/requeue.
- Preview serves ready runs only; stopped and held runs expose no preview.
- Worker-local `PrivateEdit` remains separate and reviewed only; it is not general browser upload or workbench editing.

**Intentional deferrals (documented scope choices):**

- General browser media upload is deferred per protocol.
- Managed discovery remains Craig ZIP-only; standalone private SRT/VTT import exists only through the separate explicit worker `PrivateCaptions` path.
- Browser coverage does not exercise Drive, daily-tick scheduling or live inference; Go/DB tests cover Drive discovery/refresh and daily scan scheduling separately.
- Automatic production scan/upload service deployment is not shipped.
- The schema/database checks use disposable local synthetic data only; no real-data migration or complete M3 is claimed.

**Publication and deployment boundary:**

- No live or publishing effects are included: no vault/inbox writes, publication approval/receipts, Discord delivery, production deployment/release, backup/restore or live data.
- No live model inference, live validation/provider/Drive run, or production OAuth/consent is claimed.
- Release/deploy/live approval remains separate and includes real providers, publication/deploy and live data. The bounded slice still includes worker-local inbox/Drive discovery, worker-only Drive refresh and opt-in daily 03:00 discovery.

Provenance:

| Source | Pin / SHA256 | Use |
| --- | --- | --- |
| `gm-chronicler` | commit `715edf30b9118df47958f99628a29ee92d3ecf08` | Pinned upstream reference |
| `source.go` | `f29120d17d58abd6e762d998d713e9ffc0cae3124395f7c03f847c36101e5860` | Reused parser/resolver |
| `models.go` | `00e0b47edac200a7de4a30247e08b3f0f594734e692963e714f59666d11fa778` | Adapted small review verdict/citation validation subset |

License: `GPL-3.0-or-later`.

Explicitly not shipped: automatic production scan/upload deployment, general browser media upload (per protocol deferral), non-text library formats, worker-only SRT/VTT, explicit terminal retry (held, no retry), live validation/providers/Drive, production OAuth/consent, credential/endpoint/connection/other-alias/prompt editing, publication, deployment or release, backup/restore, real-data migration or complete M3. The bounded local synthetic scope has automatic optional opening-recap and no-event news/sports/chatter classification retaining mixed fresh play and original cues for audit, an optional fake check path, dedicated single-slot model path, bounded managed path with inbox/Drive discovery (worker-only Drive refresh and opt-in daily 03:00 scans), explicit nonpublishing worker paths with standalone worker-side private SRT/VTT import and separate worker-local `PrivateEdit` (reviewed only), browser private edit of ready managed runs with same-ID status readback after lost response, bounded read-only ready managed evidence summary, preview revocation/offline/no-leak checks, normal-live-superadmin worker-opt-in exact writing/analysis-review model-name and reasoning-effort changes with CAS and older-run pinning, and managed browser controls covering safe-checkpoint stop/resume plus distinct unsafe-stop isolation/unsafe-resume denial negative. The configured library is text-only. Worker-side Drive refresh uses out-of-band consent and worker-only credentials, but live validation/Drive verification and production OAuth/consent remain unshipped. Private preview serves ready runs only; stopped/held runs expose no preview. Uncertain work is held explicitly rather than automatically recovered; no blind retry/replay. Later release/deploy/live approval is separate and includes real providers, publication/deploy and live data.

Next entry format: milestone, changed paths, revision state, exact checks and outcomes, known gaps, decision needed, next runnable task. Do not put installation names, private logs or credentials here.
