# Implementation handoff

**M0–M3 local synthetic scope is signed off (M3: 2026-12-30); owner approved continuing.** M2 is a verified local synthetic Scheduler port, not exact parity, production readiness, or migration. M3 local synthetic bounded editorial scope M3.1–M3.5 is complete and row-mapped below: automatic optional opening-recap/no-event classification, opt-in worker-local writing/analysis-review model-name/reasoning-effort changes, stricter GM/player role boundaries, optional old fake check path, dedicated single-slot model path, bounded managed inbox/Drive path, cooperative stop with explicit safe-checkpoint resume, browser private edit of ready managed runs, standalone private SRT/VTT captions, separate worker-local `PrivateEdit`, and ready managed evidence summary. Final independent gates passed. Local synthetic only; not deployed; no live-provider, live-Drive, publication, production-data, database-conversion, Sync, or real-data-migration proof. See the [parity inventory](docs/parity-inventory.json) for pinned reference behavior and the [README](README.md#try-it-locally) to try the synthetic slice.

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
| M3 Private editorial work | Signed off for local synthetic M3.1–M3.5 scope (2026-12-30) | Compact row-to-test/browser evidence table and final independent gate results below: Vite build, node syntax, race tests (parity vectors), vet, module verify, five separate browser invocations (M1/M2/M3/MODEL/MANAGED), opt-in socket-only PostgreSQL DB check and schema `ad66717`→`006`. Live providers/Drive, publication/deployment and real-data migration remain separate scopes |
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

Normal schema changes stay in the guarded migration path: embedded `001.sql`–`004.sql` are applied and checksum-verified by `server migrate` on disposable synthetic databases. Fresh database setup and repeat migrations passed, including guarded migration `004` in fresh and repeat runs. The M1→M2 Ledger schema upgrade was independently verified with the actual previously published M1 binary on fresh socket-only PostgreSQL 18.3: with a synthetic preexisting campaign and manual slot, M2 serve refused the old schema, two `server migrate` runs succeeded, and the original campaign owner/assigned GM, slot identity and numbered content persisted. The measured M2→M3 Ledger schema check on a fresh Unix-socket synthetic database is recorded under M3 below. These are Ledger schema upgrade checks, not legacy Scheduler data import, backup/restore, deployment or real data migration. The Scheduler importer is separate, dry-run only and read-only. Set `LEDGER_ENV` to the export snapshot environment because the environment must match the snapshot:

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

## M3 local synthetic editorial sign-off

M3 local synthetic editorial scope is signed off on 2026-12-30 for M3.1–M3.5 as mapped below. It adds guarded migrations `004.sql`–`006.sql`, server/worker editorial code, minimal web UI and opt-in harnesses on top of M0–M2. No real credentials, live provider inference, live Drive, vault/inbox writes, publication receipts, Discord delivery or production data are involved; live validation/providers/Drive, publication, deployment and real-data migration remain separate scopes.

Implemented bounded paths:

- **Optional old fake check path:** check-only deterministic fixture (`LEDGER_SYNTHETIC_EDITORIAL=1` with `LEDGER_CHECK_M3=1`), no M3 demo and no source writes. The Ledger server remains authoritative and freezes cast; preflight validates the marked sandbox, private snapshot paths, hash-verified ZIP, completed session venue/timing and confirmed speaker mapping without inference.
- **Dedicated single-slot model path:** `LEDGER_MODEL_EDITORIAL=1`; the worker reads worker-local owner-only strict `editorial-model.json` (`campaignId`, `slotId`, `folder`, `archivePath`, `archiveSha256`, `vaultDir`, `modelsPath`, `mapping`) and claims only that campaign/slot. Leases renew every 5 seconds (30-second server lease); failed renewal cancels in-flight engine work without settlement, and expired or uncertain leases are held, not replayed. Browser preview returns all six formats from the pinned Chronicler engine with `Cache-Control: no-store`; private state/result JSON stays worker-local.
- **Bounded managed path:** `LEDGER_MODEL_EDITORIAL=1` and `LEDGER_MANAGED_EDITORIAL=1` enable managed editorial. Worker-local owner-only strict `editorial-managed.json` binds 1–64 unique campaign/folder pairs with optional local inbox and/or Drive binding and optional `library`. Local inbox discovery is non-mutating and bounded to 64 entries/regular single-link ZIPs; accepted single-recording Craig ZIPs require one `info.txt` and one `.srt`/`.vtt`, ignore `raw`/`*.raw`, reject unsafe/duplicate/multipart inputs, and enter owner-only `managed-spool/<sha256>.zip` after size/SHA-256 checks. Duplicate bytes deduplicate; same normalized identity with different bytes settles `ambiguous`; invalid/rejected/unavailable/empty scans settle bounded failure reasons. Scan policy adds UTC cutoff, opt-in daily 03:00 tick with durable day dedupe, manual oldest-eligible selection, revision checks and at most one queued scan job (not a run admission). Managed runs enforce strict prior-history cutoff/digest/sanitization and configured Markdown/text library role/scope/number filtering before inference. Model analysis automatically excludes an optional opening recap (plainly announced with clear return to live play, or semantic opening past-play narration) and classifies no-event real-world news, sports, weather, politics, logistics, dead air and unrelated table chatter as `no_event`, never recap or evidence; mixed turns retain their in-game fresh-play beat and original numbered cues are preserved for audit. Classification is intentionally automatic only; manual classification is not offered. Managed browser previews are no-store; ready managed previews include the bounded read-only `Verified evidence` summary. Routing defaults to read-only/no-store and calls no provider.
- **Drive:** configured `folderId` with exactly one of `tokenEnv` or `refresh`. Refresh uses worker-only environment credentials obtained out-of-band (no in-app OAuth flow) and keeps short-lived read-only access tokens only in worker process memory. Listing is bounded to 64 files/pages; downloads pin `headRevisionId`, verify size/SHA-256 and block redirects. Matching loopback overrides exist only for mocked tests. Browser checks use local inbox, not Drive.
- **Cooperative stop and explicit resume:** managed stop requires current campaign revision, CSRF and live write role. Queued work settles `held`/`stopped` with `stopRequested`; running work receives a stop signal and settles without automatic resume, retry, requeue or replay. `Resume processing` is shown only for a safe checkpoint (`held`, reason `stopped`, `resumeCheckpoint: true`, `resumeRequested: false`, matching worker/folder/campaign revision and model mode); the explicit resume POST requires current revision, CSRF, live write role and current attempt, resumes once from the private SQLite checkpoint with pinned model revision and staged archive, and clears checkpoint/resume flags. Other held/uncertain states are not shown a resume control and return `409 conflict` without mutation. Managed browser coverage exercises safe-checkpoint stop/resume as summarized above; unsafe-stop isolation and unsafe-resume denial remain a distinct browser negative.
- **Browser private edit:** a normal live super admin with operator grant can edit a selected document of a ready managed run with current campaign/document revisions, CSRF, live write role and designated worker/folder; assigned GMs, acting GMs and players cannot perform private editorial actions. Server edit text stays only in transient process memory (one pending relay, bounded TTL, cleared on claim or expiry; PostgreSQL stores no draft text) and is sent once to the worker; the worker owns the durable private revision and independent-review receipt in worker-local SQLite/result JSON. On lost/timeout/uncertain POST response, the browser reads back `GET .../edit/{id}` for the same edit ID without resending; accepted status refreshes the preview, while unresolved status preserves local text and reports ambiguity. Reopening the private recap is the authoritative check; no blind retry or resend occurs. After a server and worker restart, same-ID status readback returns the accepted worker-only receipt with `no-store`, unknown edit IDs return `404 not_found` without replay, and model calls and preview stay unchanged.
- **Explicit nonpublishing worker paths:** `worker editorial /abs/manifest.json` persists private SQLite state and explicit new result JSON, never the vault, and supports exact optional `PrivateCaptions: true` for separate worker-side private SRT/VTT import (owner-only `.srt`/`.vtt`, deterministic temporary synthetic ZIP, provenance `private supplied captions (unverified venue/identity)`, preflight without model/output writes) and exact optional `PrivateEdit` (`kind`, `expectedRevision`, `replacement`; independent review, revision history, rollback on invalid review, no vault/publication/approval). Worker-local `PrivateEdit` remains separate from browser private editing and is reviewed only at the local manifest/worker boundary. `PrivateCaptions` is local-only: it creates no managed scan candidate or run, uses synthetic recording ID `private-captions-unverified-venue-identity-<runID>`, and its manifest-local speaker mapping is never transferred into managed inbox/Drive discovery or selection. `LEDGER_EDITORIAL_PREFLIGHT=1` validates without inference or permanent writes. Normal manifest runs require launcher endpoint/credential-env approval matching the manifest; secret values stay out of manifests and docs.
- **Preview denials and no leak:** the private preview route serves only `ready` runs; stopped or held runs expose status/checkpoint information, not a preview. Preview access rechecks live session/role after the worker claim: revoked session/role and offline workers return exact no-store denials with no private draft/secret bytes, and the preview sequence writes no private draft/secret bytes to server logs.
- **Opt-in worker-local model changes:** model routing defaults to read-only. With assigned-worker-only `LEDGER_EDITORIAL_MODEL_SETTINGS=1`, a normal live super admin with operator grant (not an assigned GM, acting GM or player) can change exact `writing` and `analysis_review` model names (free exact text, not a pick list) plus writing, analysis-review and creative-drafting reasoning efforts in that worker's owner-only single-link TOML (exclusive worker writer, revision-checked CAS atomic update). Changes apply to future runs only, leave existing and older runs pinned to their model revision, queue no work and make no provider call; credential references, connections/endpoints, prompts and other aliases/settings are not editable or changed (endpoints, prompts and credentials are not exposed). Without the flag, stale revision or invalid config it remains read-only/unavailable. See [Editorial operations](docs/editorial.md).

### Final independent local synthetic sign-off (2026-12-30)

Final independent gates passed against the current working tree:

- Vite production build and node syntax checks passed.
- `go test -race -count=1 ./...` passed with `CGO_ENABLED=1`/default (race needs cgo; including synthetic Scheduler parity vectors); `gofmt` clean; `go vet ./...` passed; `go mod verify` passed; integration harnesses used `CGO_ENABLED=0`.
- All five isolated browser modes passed as separate invocations: M1, M2, M3, MODEL and MANAGED.
- Opt-in socket-only PostgreSQL `bash integration/run.sh db-check` passed both `TestSchedulerNotifyIntegration` and `TestManagedEditorialScanScheduleIntegration` on fresh empty clusters; guarded schema upgrade `ad66717`→`006` passed (baseline migrate, synthetic account insert, current migrate twice preserving the row and recording the `006` checksum, and baseline refusal of `006`).

Earlier retained evidence follows the compact canonical table below.

### Canonical M3.1–M3.5 evidence table

| Row | Exact worker/engine tests | DB/browser/log evidence |
| --- | --- | --- |
| M3.1 | `cmd/worker`: `TestManagedInboxDiscoveryReasons` (identity conflict ambiguous, venue mismatch filtered, wrong channel filtered, equal timing candidates deterministic, corrupt source rejected), `TestManagedInboxDiscoveryPublishesDedupedSnapshot`, `TestManagedClaimPreparationRequiresRecordedTrackMapping`, `TestManagedClaimPreparationRejectsUnsafeBoundaries` (wrong venue rejected, missing GM rejected, retired cast rejected, stale cast conflicting mapping rejected, silent GM rejected), `TestManagedClaimPreparationReusesModelSetup` (changed source identity and staged spool bytes rejected), `TestPrivateCaptionsManifestFieldExactOptional`, `TestPrivateCaptionsDeterministicArchiveAndMetadata`, `TestPrivateCaptionsVTTAndOutputProvenance`, `TestPrivateCaptionsRejectsInvalidSourcesAndMappings`, `TestPrivateCaptionsPreflightNoPermanentOutputs`. `internal/chronicler`: `TestIntakeSingleRecordingArchivePolicy`, `TestInspectRecordingSyntheticFixture`. `internal/editorial`: `TestParseCaptionArchiveReader`, `TestAdmissionConfirmedSpeakerMapping`, `TestRunRejectsMismatchAndUnsafeArchive`, `TestAdmissionMajorityAndDistinctMappings`, `TestValidRecordingSelection`, `TestMatchesCandidate`. | MANAGED browser (`integration/check-model.mjs`): both recordings offered without preselection; explicit choice, mapping and confirmation queue one run with PostgreSQL readback; same POST idempotent; divergent selection conflicts; repacked recording ID yields `recording_conflict`; ZIPs/vault/inbox unchanged, no publication. |
| M3.2 | `cmd/worker`: `TestManagedInboxDiscoveryReasons`, `TestManagedClaimPreparationRejectsUnsafeBoundaries`, and private-caption tests above for the separate explicit path. `internal/editorial`: `TestValidScanResult`, `TestValidRecordingSelection`, `TestMatchesCandidate`. `internal/ledger`: `TestManagedScanDueDayClock`, `TestManagedEditorialScanScheduleIntegration` (manual oldest-eligible slot, daily dedupe, at most one queued scan job, no duplicate scan job or run admission). | MODEL/MANAGED browser (scan jobs, not admissions): scan queue survives restart and absent recording settles `no_recording`; policy opt-in persists enabled/cutoff/revision; revised campaign invalidates prior candidates; manual scanning status visible; stale old policy `409 conflict` without provider call or source change. No private-caption mapping becomes a managed candidate. |
| M3.3 | `internal/chronicler`: `TestLedgerContinuationUsesPriorContextControlsAndCoversAllCues`, `TestAnnouncedOpeningRecapDetection`, `TestOpeningRecapSemanticPathAndHardExclusion`, `TestDocumentDialogueWithholdsRecapText`, `TestNoRecapWithInterleavedSportsNewsAndFreshPlay`, `TestFrozenCueHashCompatibility`, `TestLedgerGenerateOpeningRecapNoEventPayloads`, `TestStrictHistoryKeepsOnlyExactPriorPrefixAndSanitizesContext`, `TestStrictHistoryHoldsAmbiguousOrUnknownHistory`, `TestStrictHistoryFlagHoldsBeforeInference`, `TestStrictHistoryFlagLeavesLegacyRouteUnchanged`, `TestLedgerLibraryIndexesEligibleSourcesAndFiltersHistory`, `TestLedgerGenerateSendsOnlyEligibleLibraryContext`, `TestLedgerVerifierRejectsReferenceOnlyInventedEvent` (scripted loopback verifier, not live-model proof). `cmd/worker`: `TestManagedLibraryConfigResolvesInsideVault`, `TestManagedLibraryConfigRejectsUnsafeSources`, `TestModelPreviewEvidenceSummary`, `TestModelPreviewLegacyAndOversizedEvidenceFallback`. | MANAGED browser: Verified evidence keyboard-open details match private fixture at 320/1440 without requests or storage retention; six-document no-store preview and anonymous `401` no leak. Engine tests, not browser, prove history cut, library filtering and verifier; sources remain Markdown/text only. |
| M3.4 | `internal/chronicler`: `TestLedgerGenerateReachesAnalystAndDoesNotReplay`, `TestLedgerFailedVariantSiblingPreservesCompletedSiblingAndReceipts`, `TestLedgerGenerateStoppedBeforeFirstCall`, `TestStopSignalDoesNotAdvanceMissingOrHeldRun`, `TestFinishStoppedRunClassifiesUnresolvedDispatch`, `TestLedgerResumeRejectsMissingHeldAndUncertainWithoutReplay`, `TestLedgerResumeDuplicateDoesNotReplay`, `TestLedgerResumeUsesPinnedModelAndStagedArchive`, `TestLedgerEditPrivateDraftReviewsNewRevisionWithoutRelease`, `TestLedgerEditPrivateDraftHoldsFindingsAndMechanicalFailures`, `TestLedgerEditPrivateDraftRollsBackInvalidReview`, `TestLedgerEditPrivateDraftRejectsUnsafeRequests`, `TestLedgerLimerickDeclinedCorrectionKeepsReviewedOriginalWithinBudget`. `cmd/worker`: `TestEditorialModelViewCapability`, `TestEditorialModelSettingsWritePreservesConfigAndCAS`, `TestEditorialModelSettingsUpdatesEffectiveRoleOverrides`, `TestEditorialModelSettingsCustomModelNamesAndStaleCAS`, `TestEditorialModelSettingsRejectsIncompatibleCustomModelOverrides`, `TestEditorialModelSettingsRejectsUnsafeTargets`, `TestPrivateEditManifestFieldExactOptional`, `TestPrivateEditRejectsCaptionsAndPreflight`. `internal/ledger`: `TestEditorialResumeGate`. | MANAGED browser: cooperative Stop finishes in-flight call and settles held/uncertain without replay, refuses unsafe resume and preserves checkpoint on reconnect; safe Stop/Resume preserves checkpoint, receipts, source, calls/routes and serves no-store six-document preview without publication; routing read-only before opt-in and opted-in heartbeat makes no provider call; authorized model-settings PUT atomic/no-provider/source-unchanged; stale/missing-CSRF/role denials. Schema `ad66717`→`006` passed. |
| M3.5 | `cmd/worker`: `TestEditorialWebEditRecordsCapWithoutEviction`, `TestEditorialWebEditStatusRecordDistinguishesMissingAndCorrupt`, `TestEditorialEditStatusProcessPostsStrictResult`. `internal/editorial`: `TestEditStatusWireStrictAndBounded`, `TestPreviewEvidenceValidationAndCompatibility`, `TestModelViewChangeWireStrictness`, `TestModelViewOptionalEditableAndStatus`. `internal/ledger`: `TestEditorialOperatorPolicy`, `TestEditorialEditRelayLifecycle`, `TestEditorialEditStatusRelayLifecycleAndBound`, `TestEditorialEditStatusOfflineMapping`. `internal/chronicler`: `TestLedgerEditPrivateDraftRollsBackInvalidReview`, `TestLedgerEditBrowserHeldRetainsPriorRevision`. | M3 browser: revoked preview `401 no-store no bytes`, offline preview `503 no cached body`, preview geometry 320/390/1440 and reload/Back preview. MODEL browser: restarted worker returns identical preview without model replay; DB row ready attempt 1 with no private state in PostgreSQL; anonymous preview `401 no-store no text`. MANAGED browser/logs: fresh role/session revocation after claim exact no-store; role denials no-store/no provider call; lost edit POST followed by same-ID GET readback; after server+worker restart same-ID GET returns accepted worker-only receipt with exact no-store, unknown ID `404` without replay, preview/model calls unchanged; preview sequence server log contains no private draft or secret bytes; 320/1440 choice/mapping/ready and keyboard checks recorded. |

**Selection regression (actual baseline web bundle vs fixed candidate):** the baseline bundle failed exactly `recording preselected before explicit choice`. The fixed candidate passed both offered recordings with no selection, speaker mapping, confirmation, queue, run, recording claim or provider call before explicit choice; switching recordings invalidated confirmation (`switching recording did not clear confirmation`); after renewed choice/confirmation the harness verified exactly one durable run and recording claim in PostgreSQL, the unselected recording unclaimed, immutable vault/inbox snapshots, idempotent same POST and `409 conflict` for a divergent mapping. Actual Chromium renders were reviewed at 320 and 1440 for choice, mapping and ready states, including visible keyboard focus (Space selects the radio; native evidence details open/close with Enter/Space).

**Private captions boundary:** `PrivateCaptions: true` is only the explicit worker-manifest path. It builds a temporary deterministic synthetic ZIP with recording ID `private-captions-unverified-venue-identity-<runID>` and result provenance `private supplied captions (unverified venue/identity)`; its cast mapping is manifest-local, it writes no managed candidate/scan/run and never transfers speaker choices into managed inbox/Drive scan selection. Managed discovery remains Craig ZIP-only and requires a fresh explicit browser choice and mapping. Worker tests above prove the separate path and cleanup; browser checks do not exercise it.

**Exclusions are not M3 blockers:** one-use retry belongs to legacy M2.6 parity; non-text/PDF library sources and PDF export are M4/excluded; general upload, live providers/Drive, deployment, publication and real-data migration remain excluded scopes. These do not reopen local synthetic M3.1–M3.5 sign-off.

### Earlier focused checks retained (historical)

Earlier focused refine checks are retained as reproduction evidence and are covered by the final full package run above:

- Go opening-recap classification: `TestAnnouncedOpeningRecapDetection`, `TestNoRecapWithInterleavedSportsNewsAndFreshPlay` (`internal/chronicler`).
- Loopback `Generate` opening-recap/no-event payloads: `TestLedgerGenerateOpeningRecapNoEventPayloads` (`internal/chronicler`).
- M3.4 edit behavior: `TestLedgerLimerickDeclinedCorrectionKeepsReviewedOriginalWithinBudget` and `TestLedgerEditPrivateDraftHoldsFindingsAndMechanicalFailures` (including `protected at rewrite cap` and `eligible finding at rewrite cap`; `internal/chronicler`).

```sh
CGO_ENABLED=0 go test ./internal/chronicler -run '^(TestAnnouncedOpeningRecapDetection|TestNoRecapWithInterleavedSportsNewsAndFreshPlay|TestLedgerGenerateOpeningRecapNoEventPayloads|TestLedgerLimerickDeclinedCorrectionKeepsReviewedOriginalWithinBudget|TestLedgerEditPrivateDraftHoldsFindingsAndMechanicalFailures)$' -count=1
```

### Reproducible verification commands

```sh
# Web build prerequisite
(cd web && npm ci --ignore-scripts --no-audit --no-fund && npm run build)

# Go full package batch/static gates (race needs cgo: CGO_ENABLED=1/default)
gofmt -l cmd internal web/assets.go
go test -race -count=1 ./...
CGO_ENABLED=0 go vet ./...
go mod verify

# Five browser modes (separate invocations; integration harnesses used CGO_ENABLED=0)
CGO_ENABLED=0 LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check
CGO_ENABLED=0 LEDGER_CHECK_M2=1 LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check
CGO_ENABLED=0 LEDGER_CHECK_M3=1 LEDGER_TEST_RO=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check
CGO_ENABLED=0 LEDGER_CHECK_MODEL=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check
CGO_ENABLED=0 LEDGER_CHECK_MANAGED=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check

# Repeatable wrapper for both opt-in database tests (fresh separate disposable socket-only clusters)
CGO_ENABLED=0 bash integration/run.sh db-check

# Individual opt-in database tests (run separately on fresh empty socket DBs)
CGO_ENABLED=0 LEDGER_NOTIFY_TEST=1 LEDGER_ENV=synthetic-notify-test LEDGER_SANDBOX=/absolute/path/to/synthetic-sandbox LEDGER_DB_USER=ledger_test go test ./internal/ledger -run TestSchedulerNotifyIntegration -count=1
CGO_ENABLED=0 LEDGER_EDITORIAL_SCAN_TEST=1 LEDGER_ENV=synthetic-editorial-scan-test LEDGER_SANDBOX=/absolute/path/to/synthetic-sandbox LEDGER_DB_USER=ledger_test go test ./internal/ledger -run TestManagedEditorialScanScheduleIntegration -count=1

# Guarded schema-upgrade probe (reviewed baseline ad66717 -> 006)
CGO_ENABLED=0 LEDGER_CHECK_SCHEMA_UPGRADE=1 LEDGER_SCHEMA_BASELINE_BIN=/abs/path/to/earlier/server bash integration/check-schema-upgrade.sh
```

The browser modes are mutually exclusive and were run as separate invocations; `LEDGER_TEST_RO=1` adds the OS read-only source mount for M1 and the old fake M3 check. Browser checks use disposable PostgreSQL, Chromium and loopback model/local fixtures, not production or live services.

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
- The schema/database checks use disposable local synthetic data only; no real-data migration or deployment is claimed.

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

Explicitly not shipped (known exclusions, not M3 blockers): automatic production scan/upload deployment, general browser media upload, non-text/PDF library formats, PDF export (M4), managed discovery of raw SRT/VTT (the separate explicit `PrivateCaptions` path is shipped local-only), explicit terminal retry (legacy M2.6 parity), live validation/providers/Drive, production OAuth/consent, credential/endpoint/connection/other-alias/prompt editing, publication, deployment or release, backup/restore or real-data migration. The bounded local synthetic scope has automatic optional opening-recap and no-event news/sports/chatter classification retaining mixed fresh play and original cues for audit, an optional fake check path, dedicated single-slot model path, bounded managed path with inbox/Drive discovery (worker-only Drive refresh and opt-in daily 03:00 scans), explicit nonpublishing worker paths with standalone worker-side private SRT/VTT import and separate worker-local `PrivateEdit` (reviewed only), browser private edit of ready managed runs with same-ID status readback after lost response, bounded read-only ready managed evidence summary, preview revocation/offline/no-leak checks, normal-live-superadmin worker-opt-in exact writing/analysis-review model-name and reasoning-effort changes with CAS and older-run pinning, and managed browser controls covering safe-checkpoint stop/resume plus distinct unsafe-stop isolation/unsafe-resume denial negative. The configured library is text-only. Worker-side Drive refresh uses out-of-band consent and worker-only credentials, but live validation/Drive verification and production OAuth/consent remain unshipped. Private preview serves ready runs only; stopped/held runs expose no preview. Uncertain work is held explicitly rather than automatically recovered; no blind retry/replay. Later release/deploy/live approval is separate and includes real providers, publication/deploy and live data.

Next entry format: milestone, changed paths, revision state, exact checks and outcomes, known gaps, decision needed, next runnable task. Do not put installation names, private logs or credentials here.
