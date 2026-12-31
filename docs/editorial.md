# Editorial operations

This document covers the signed-off local synthetic M3 scope: worker-local inbox/Drive recording sources, per-campaign scan policy and manual/daily oldest-eligible selection, immutable recording selection, strict prior-history configured-library handling (signed-off Markdown/text; bounded explicit PDF indexing via `pdftotext` worker now also supported, not automatic discovery/import), automatic optional opening-recap/no-event classification, ready-run preview with bounded evidence summary and browser private edit, opt-in worker-local model-name/reasoning-effort changes, preview denial/no-leak checks, edit status readback, cooperative stop with explicit safe-checkpoint resume, and separate explicit nonpublishing worker `PrivateCaptions`/`PrivateEdit` paths. Canonical M3.1–M3.5 mapping and gate outcomes are in [HANDOFF](../HANDOFF.md). Publishing remains nonpublishing, not deployed, with live/publication/deployment/real-data scopes separate.

**Latest status (2026-12-30, signed off):** Final independent local synthetic gates passed on exact staged code export: locked Vite build, node syntax, `go test -race -count=1 ./...` (`CGO_ENABLED=1`/default; race needs cgo), `go vet`, `go mod verify`, all six browser modes (M1/M2/M3/MODEL/MANAGED/MULTIPART), opt-in socket-only PostgreSQL DB check, M3 schema `ad66717`→`006` and M4 migration `006`→`007`, DB next-content/dump/restore and actual previous server startup on restored pre-upgrade socket DB; integration harnesses used `CGO_ENABLED=0`. This establishes signed-off local synthetic M3.1–M3.5 only: not deployed, with no live provider/Drive validation proof, push or live operations, or publication. Canonical row-to-test/browser evidence is in [HANDOFF](../HANDOFF.md); remaining exclusions are listed below.

**Bounded M4 local synthetic checkpoint (not whole M4):** The split-only `LEDGER_CHECK_MULTIPART=1` browser fixture reached `ready` with both supported event statuses (`evidence` and `no_event`), preserved part SHA-256 digests and shifted cue offsets/provenance, and left managed inputs unchanged. The same run exercised actual worker `release-preview`/`release-apply` against the explicitly marked disposable `m4-release-fixture`: exact expected files/modes/digests were written with `delivery: "none"`, originals stayed unchanged, and replay was idempotent. Next-session Generate consumes released aggregate scenes and cumulative recap without replay; the simulated receipt chain (`TestM4ReleaseEffectsRehearsalIntegration`: actual verified file receipt to rendered PDF, fake Discord accepted-then-timeout/restart exactly once, Foundry queued) is exercised in Go but not the same operator flow. Browser accepted actual private PDF downloads are valid, and explicitly configured PDF library indexing is valid via bounded `pdftotext` worker (reader-version and physical-page tests; not automatic discovery/import). Exact staged code export passed locked Vite build, all six browser modes (M1/M2/M3/MODEL/MANAGED/MULTIPART), Go race/vet/module checks, DB migration `006`→`007`, DB next-content/dump/restore and actual previous server startup on restored pre-upgrade socket DB (`LEDGER_SCHEMA_BASELINE_BIN` starts the matching previous server; otherwise an explicit rollback gap is reported). **Open: unjoined source resolver, disk-full/sync-copy instrumentation, joined release operator workflow, next generation using every export, production cutover/post-write rollback; no broad M4 signoff.** This is nonpublishing disposable-fixture proof only: no production, real delivery, Sync, push, live operations or deployment. Commands, synthetic worker flags/manifest and outstanding M4.1–M4.6 gates are in [migration](migration.md) and [HANDOFF](../HANDOFF.md).

For local builds, shared prerequisites and the exact check-mode commands, see the [development guide](development.md). For the design boundary and recorded handoff state, see [Chronicler pipeline](chronicler.md) and [implementation handoff](../HANDOFF.md).

## Enable managed editorial

Server and worker flags must agree:

- `LEDGER_MODEL_EDITORIAL=1` and `LEDGER_MANAGED_EDITORIAL=1` enable managed editorial.
- `LEDGER_MANAGED_EDITORIAL=1` requires `LEDGER_MODEL_EDITORIAL=1`.
- `LEDGER_SYNTHETIC_EDITORIAL=1` and `LEDGER_MODEL_EDITORIAL=1` are mutually exclusive; `LEDGER_SYNTHETIC_EDITORIAL=1` is the optional old fake check path and cannot be used for managed mode.
- The server requires `LEDGER_WORKER_FOLDER_ID`, the designated worker/folder binding for the managed campaign.
- The server reads `LEDGER_EDITORIAL_SCAN_TZ` as an IANA timezone for the daily scan clock. It defaults to `UTC`; `Local` and invalid zones are rejected.
- The worker requires the usual marked synthetic sandbox variables and, for model work, `LEDGER_EDITORIAL_MODEL_ENDPOINT` and `LEDGER_EDITORIAL_CREDENTIAL_ENV` (an environment variable name, never the secret value). The endpoint must match the configured model-facing policy. Credentials stay in the worker environment and are never shown in the browser.

Migration `006` adds `editorial_scan`, `editorial_recording`, `editorial_scan_policy` and `editorial_scan_day`; migration `007` adds multipart `editorial_recording.part_index` with `(run_id, part_index)` uniqueness. Both must have been applied by `server migrate`; prior migrations remain `001.sql`–`005.sql`.

The server runs the managed scan tick on startup and on its periodic ticker; the worker polls the server for queued scans. Automatic scans remain off per campaign until that campaign's scan policy is opted in.

## Worker-local configuration

The worker reads `editorial-managed.json` at the sandbox root. It must be an owner-only regular file (no symlinks), strict JSON with no unknown or duplicate fields, and bounded to 64 KiB. All path values are sandbox-relative, symlink-free, and cannot overlap each other or the worker state directories (`editorial-state`, `model-state`, `managed-spool`). The vault must be an existing owner-only directory, and the model policy file must be an owner-only regular file.

Example (synthetic placeholders only):

```json
{
  "vaultDir": "vault",
  "modelsPath": "models/editorial-models.toml",
  "campaigns": [
    {
      "campaignId": "synthetic-campaign",
      "folder": "Synthetic Campaign",
      "inboxDir": "inbox",
      "drive": {
        "folderId": "synthetic-drive-folder-id",
        "tokenEnv": "LEDGER_DRIVE_READ_TOKEN"
      },
      "library": [
        {
          "path": "vault/rules.md",
          "role": "reference",
          "scope": "current",
          "number": 0
        }
      ]
    }
  ]
}
```

Rules enforced by the worker setup loader:

- `campaigns` has 1–64 entries with unique `campaignId` and `folder` values.
- `inboxDir` and `drive` are both optional, but each campaign must configure at least one of them.
- `inboxDir`, when present, must be an existing non-symlink sandbox directory. The worker does not upload or modify files there.
- A Drive binding has `folderId` and exactly one of `tokenEnv` or `refresh`. `tokenEnv` names an environment variable containing the current read-only bearer token; a missing, empty, whitespace-containing or oversized token is rejected. The optional `refresh` object is `{ "clientIdEnv": "...", "clientSecretEnv": "...", "refreshTokenEnv": "..." }` with three distinct valid environment-variable names, and is mutually exclusive with `tokenEnv`. Refresh credentials are read only by the worker from its environment; the operator obtains the refresh token separately through out-of-band Google consent/tooling, not an in-app OAuth flow. Short-lived read-only access tokens are cached only in worker process memory and refreshed before expiry; there is no browser/server credential exposure, durable credential store or production OAuth flow. Provisioning and credential lifecycle remain external (launcher/installer).
- `library` is optional per campaign. Each entry must resolve inside the vault to an existing owner-only regular non-symlink file: Markdown/text (`.md`, `.markdown`, `.txt`, 256 KiB per source and 1 MiB total) or explicitly configured `.pdf` (512 MiB per PDF and total, `%PDF-`/`%%EOF` signature checked, bounded `pdftotext` extraction), with no hard links or path overlap and at most 16 sources. PDF indexing requires explicit library configuration; it is not automatic discovery/import. `role`, `scope`, `number` and optional `restricted` metadata are validated, including history/transcript filename and numbering consistency.
- The model policy uses the existing `config/editorial-models.example.toml` shape: `writing`, `analysis_review`, optional `verifier`, and optional `creative_drafting` settings. Captions may be sent to the configured model provider and quota may be used.

## Recording discovery and immutable candidate spool

`Find recordings` queues a bounded worker scan for the selected slot. It performs discovery only: it does not call the model, queue a private recap or publish anything.

- **Local inbox:** the worker reads at most 64 directory entries, ignores non-`.zip` names, rejects symlinks and unstable files, and accepts regular single-link ZIP files within the archive size limit. Files are snapshotted into `managed-spool`; inbox files are not changed.
- **Drive:** the worker lists ZIP files in the configured folder (bounded pagination, at most 64 files/pages), validates file metadata and size, downloads the exact `headRevisionId`, verifies size and SHA-256, and never follows redirects. Drive auth uses either the launcher/externally provisioned read-only bearer token named by `tokenEnv` or the optional mutually exclusive `refresh` config (`clientIdEnv`, `clientSecretEnv`, `refreshTokenEnv`). Refresh credentials stay in the worker environment, are obtained out-of-band via Google consent/tooling (no interactive OAuth flow in the app), and refresh short-lived read-only tokens into a worker-process-only memory cache; no browser/server credential exposure or durable credential store exists. The default Drive API base is Google Drive v3 and the default token endpoint is `oauth2.googleapis.com/token`; loopback-only `LEDGER_EDITORIAL_DRIVE_TEST_ORIGIN` and `LEDGER_EDITORIAL_DRIVE_TEST_TOKEN_ORIGIN` overrides are for local/mocked tests, not live verification. This is not a live Drive credential store or production OAuth flow.
- **Managed intake validation:** accepted archives must be single-recording Craig ZIPs containing one `info.txt` and one `.srt` or `.vtt` caption file. Paths under `raw`/`*.raw` components are ignored; unsafe or duplicate paths, multipart archives, and invalid venue/timing/speaker metadata are rejected. Inspection makes no provider call.
- **Spool:** verified archives are stored as owner-only single-link `managed-spool/<sha256>.zip` files (maximum 128 files, bounded total bytes). Existing files are verified before reuse; candidate spool files created by a failed scan are cleaned up.
- **Candidates:** each candidate records the exact archive SHA-256 digest, a normalized Craig recording identity digest, and bounded speaker labels/suggested IDs. Up to 8 candidates may be returned. Duplicate bytes are deduplicated; one identity with different bytes, too many candidates, invalid/rejected sources, unavailable state or no matching `.zip` settle as bounded failure reasons (`ambiguous`, `source_rejected`, `state_unavailable`, `no_recording`). The browser never uploads files.

Scan requests and results are revision-bound and bounded. A worker claim uses a 90-second lease; an expired scan can be reclaimed with a new attempt, and stale attempts are rejected (`409 stale_generation`). Queued scans survive server restarts.

## Strict history and configured library

Managed model runs enable strict history enforcement before inference:

- The frozen aggregate digest is verified. Only the exact aggregate bytes before the first current/future numbered section are kept, and the in-memory context copy is sanitized to that prefix.
- Ambiguous, duplicate or unknown numbering, unparseable history, a malformed/missing prior chronicle cutoff, or a prior chronicle declaring current/future play hold before inference instead of guessing. Legacy route behavior when strict history is unset is unchanged.

A campaign may configure worker-local Markdown/text or explicitly configured PDF library sources as described above:

- Sources are read-only owner-only regular non-link files inside the vault; originals are never modified. Markdown/text limits are 256 KiB each and 1 MiB total; PDF indexing uses the bounded local `pdftotext` worker (page/line/byte/time limits, not automatic discovery/import) with 512 MiB PDF size limit; overall limits are 16 sources, 512 indexed parts per source and 1024 total.
- Role/scope/number metadata is validated, including filename consistency for `history` and `transcript` sources and allowed roles/scopes. Optional `restricted` excludes matching heading paths; an unresolved restriction fails closed for retrieval.
- Only eligible current/prior sources enter the index and frozen model context. `future` and `disabled` scopes, and history/transcript at or after the target session number, are excluded; history sources contribute only sections below the target. Eligible corrections are included, and current reference sources remain retrievable.

## Scan policy, manual selection and daily scheduling

Each campaign has a saved bounded scan policy:

- A **UTC cutoff** (`cutoff`) is required before manual or automatic selection is allowed. The browser date input is saved as `00:00` UTC on the selected date; the API requires an exact UTC RFC3339 timestamp. Completed numbered sessions starting after that instant are eligible.
- **Automatic scans** are off by default and opt-in per campaign. Updating or enabling a policy requires a current campaign revision (`If-Match`); stale writes return `409 stale_revision`. The policy response reports `enabled`, `cutoff`, `timezone`, local time `03:00` and the campaign `revision`.
- **Daily scans** run at 03:00 in `LEDGER_EDITORIAL_SCAN_TZ` (default `UTC`). The server computes the most recent eligible local calendar day, handles local wall-clock spring/fall behavior by day, and records a durable `editorial_scan_day` marker in the same transaction as scan enqueueing or empty-result refresh. Repeated ticks for the same campaign/day are suppressed.
- **Manual run:** `POST /api/campaigns/{id}/editorial/scan-policy/run` (the browser's `Find oldest eligible recording` action) selects the oldest eligible slot using the saved policy and current campaign revision. It requires a current revision and an existing saved policy.

Both paths apply the same eligibility rules: active full-mode campaign, designated worker/folder grant for the environment, ended numbered slot that is not skipped or cancelled, slot start after the UTC cutoff and slot end before now, and no existing editorial run for that slot. Candidates are ordered oldest first (`start_at`, `number`, `id`) and at most one slot scan job is queued, without admitting an editorial run. A ready scan with no candidates may be refreshed by a later eligible request or day; once a recording is selected and an editorial run exists, the slot is no longer a scan candidate.

## Queueing and the private run lifecycle

After a scan reports candidates, a normal live super admin with operator grant chooses one recording, maps every recorded speaker to a distinct active cast member, confirms the mapping, and queues the private recap; assigned GMs, acting GMs and players cannot perform private editorial actions. The selection is a revision-bound server admission:

- The selected digest and identity must exactly match exactly one current scan candidate, and the speaker mapping must satisfy the candidate/cast rules (including one GM, majority active cast and no duplicate mapping).
- `POST /api/campaigns/{id}/slots/{slot}/editorial` requires a current campaign revision and CSRF protection. Repeating the same selection for the same run is idempotent (`200`); a different selection or a conflicting archived recording returns `409 conflict` or `409 recording_conflict`.
- Recording digest and identity are unique across accepted recordings, so the same archive and repackage of the same recording identity cannot be admitted again. Rejected conflicts do not modify the vault, inbox, spool or existing run.
- A run moves through `none`, `queued`, `running`, `ready` and `held` UI states. A model run renews its server lease every 5 seconds; the server lease is 30 seconds. Losing the lease cancels in-flight engine work without settlement. Expired or uncertain work is shown held and is not replayed. `source_rejected`, `model_rejected`, `uncertain` and `state_unavailable` outcomes are held rather than retried.

All private state and results stay worker-local:

- `editorial-state/<run>.json` holds owner-only reservation/ready journals.
- `model-state/<run>/chronicler.sqlite` holds private engine state and `model-state/<run>/result.json` holds the private result JSON (written when a result is present).
- The worker vault and configured inbox are not written, and PostgreSQL stores no draft text or private model state. There is no server draft storage and no publication.
- Private preview is served only for `ready` runs. Stopped and other held runs show status/checkpoint information in the browser, not a preview. Browser private edit applies only to ready managed runs (see below); the explicit worker-local `PrivateEdit` manifest path remains separate and reviewed only. Held states other than a safely stopped managed run have no retry/requeue action.

### Cooperative stop

In managed mode, a normal live super admin with operator grant can stop a queued or running private recap with `POST /api/campaigns/{id}/slots/{slot}/editorial/stop` (empty body, current campaign revision, CSRF and live write role):

- A queued run settles immediately as `held` with reason `stopped` and `stopRequested`; a running run is marked `stopRequested` and the worker receives the stop signal/header. The browser shows `Stopping`, disables the Stop button, and explains that an in-flight model call may finish and the run will not resume automatically.
- Stop is cooperative: the worker checks the signal and finishes/settles without starting further work, preserving the private checkpoint and result JSON. The run settles `held`/`stopped` (or `uncertain` requiring reconciliation if outcome is uncertain) and is not automatically resumed, retried, requeued or replayed on reconnect or direct claim. Stopped/held runs do not expose a private preview; the browser shows held status/checkpoint information only. Explicit safe resume is described next; browser private editing applies only to ready managed runs and remains separate from worker-local `PrivateEdit`.

### Explicit resume of a safely stopped run

Resume is never automatic. The managed browser shows **Resume processing** only when the status response reports a safe checkpoint: status `held`, reason `stopped`, `resumeCheckpoint: true`, `resumeRequested: false`, a matching designated worker/folder/campaign revision and current model mode. `uncertain`, `source_rejected`, `state_unavailable` and other held states do not report a safe checkpoint and do not show the button; a resume attempt for them returns `409 conflict` without mutating the run.

- Choosing **Resume processing** submits `POST /api/campaigns/{id}/slots/{slot}/editorial/resume` with the current campaign revision (`If-Match`), CSRF, live write role and JSON body `{"attempt": <current attempt>}`. The button shows `Resuming…` while submitting, then the panel reports `Resume requested. The worker will continue from the saved checkpoint.`
- A resume request marks `resumeRequested` without replaying work. The designated worker claims it only if the run is still `held`/`stopped` with `stopRequested`, `resumeRequested` and the checkpoint marker, increments the attempt, resumes once from the private SQLite checkpoint, staged source and pinned model revision, and clears the checkpoint/resume flags. Reconnect or direct claim without that explicit request does not resume; uncertain or unavailable resume settles held/uncertain without replay.
- The managed browser check exercises safe-checkpoint stop/resume: stopping during the scripted compressor after the full recap, holding the stopped checkpoint, retaining explicit Resume across worker restart and page reload, continuing attempt 1→2 without changing accepted full text or replaying calls, and serving the no-store six-document ready preview without release. Unsafe-stop isolation and unsafe-resume denial remain a distinct browser negative (no button for unsafe checkpoints; `409 conflict` without mutation).

### Browser private edit (nonpublishing)

A normal live super admin with operator grant can edit a selected document of a ready model-mode managed run through **Edit draft** / **Save and review**. `POST /api/campaigns/{id}/slots/{slot}/editorial/edit` accepts a browser-generated unique edit ID, document kind, current document revision and replacement text with current campaign revision (`If-Match`), CSRF, live write role and matching designated worker/folder. Server edit text stays only in transient process memory (one pending relay, bounded payload TTL, cleared on worker claim or expiry; PostgreSQL stores no draft text), and server request status metadata is transient memory only. The worker claims the request once and owns the durable private revision and independent-review receipt in its worker-local SQLite/result JSON, using the run's pinned model revision and existing source/cues; no vault or publication write occurs.

On timeout, network failure or uncertain settlement after sending `POST .../editorial/edit`, the browser reads back `GET .../editorial/edit/{id}` for the same generated edit ID without resending the POST. Accepted status refreshes the private recap; unresolved status preserves local text and reports ambiguity without blind retry or resend; reopening the private recap remains authoritative. Status readback is `Cache-Control: no-store`, server status metadata is transient memory only and never draft text, and after server and worker restart it reads the accepted status from the worker-only owner receipt without replay while unknown IDs return `404 not_found` without replay or model calls. Stale revision or denied requests do not mutate the draft; held/rejected review retains or rolls back to the prior private revision as specified. This browser path is separate from the explicit worker-local `PrivateEdit` manifest path below.

## Private preview, model routing and opt-in model changes

For a `ready` run whose revision still matches the campaign, the browser can request `Show private recap`. The preview is read-only and bounded:

- Access requires a normal live super admin with operator grant (assigned GMs, acting GMs and player sessions are denied) and a designated, recently heartbeat-ready worker. The server rechecks the live role and run/revision after the worker responds. If the session or role is revoked after the worker claim, the response is an exact no-store `401 unauthorized` or `403 forbidden` error; an offline/unavailable worker returns exact no-store `503 preview_unavailable`. Denials contain no private draft or secret bytes, and the preview sequence writes no private draft or secret bytes to server logs.
- The server relays a bounded in-memory request (at most 16 pending/requests and a 512 KiB preview JSON limit) to the assigned worker; nothing is cached or persisted server-side. Responses are `Cache-Control: no-store` and contain all six formats (full, dramatic, snarky, limerick, campaign so far, teaser) with per-document state and revision. A worker restart re-reads the worker-local edition without replaying model calls.
- The preview route returns no draft text to anonymous or denied callers and does not write the vault or publish.
- Ready managed previews may include a bounded read-only **Verified evidence** summary: coverage counts (`total`, `evidence`, `no event`, `recap`), at most 12 facts with bounded text (512 bytes) and up to 16 cue IDs each, plus omitted/truncated notices. It excludes raw quote/citation objects and source dialogue; expanding it makes no request or model call. Opening recap and no-event classification is automatic and optional: sessions without a recap are handled, and real-world news, sports, weather, politics, logistics, dead air and unrelated table chatter are classified `no_event` rather than recap or evidence. Mixed turns retain their in-game decision, action or outcome as fresh-play evidence. Original numbered cues are preserved for audit. Classification is intentionally automatic only and manual classification is not offered; this bounded summary is read-only and is absent for legacy/unmanaged or non-ready previews.

Managed mode exposes **Show approved model routing** on demand for the selected slot through the authenticated worker relay (`GET`/`PUT /api/campaigns/{id}/slots/{slot}/editorial/model-view` via worker claim/settle endpoints):

- It shows the effective `writing` and `analysis_review` model and reasoning effort, `creative_drafting` temperature/effort (temperature defaults to 0.8), and the policy revision hash of the configured model file.
- It is `Cache-Control: no-store`, returns no endpoints, prompts or credentials, does not call model endpoints, and does not queue work. It is unavailable (`503 model_view_unavailable`) when the designated worker is offline or lacks valid configuration.
- By default routing is read-only. Setting `LEDGER_EDITORIAL_MODEL_SETTINGS=1` on the assigned worker only is the explicit opt-in for browser model changes. A normal live super admin with operator grant (not an assigned GM, acting GM or player) can then enter exact `writing` and `analysis_review` model names (free exact text, not a pick list or approved-model list) and choose default/low/medium/high for the writing, analysis-review and creative-drafting reasoning efforts with CSRF, current policy-revision compare-and-swap conflict checking and explicit confirmation.
- The assigned worker is the exclusive writer of its worker-local, owner-only single-link TOML model file. The server only relays one bounded in-memory request and never writes or stores model configuration. The worker atomically replaces that file while preserving all unrelated settings and configured model aliases, connections/endpoints, credentials references, budgets, temperature and verifier configuration. Only exact writing and analysis-review model names and reasoning efforts are editable; provider connections/endpoints, credentials, prompts and other aliases are not editable or returned. Changes apply globally to future runs on that worker; existing and older runs remain pinned to the model revision they started with, no work is queued and no provider call is made. Without the worker flag, invalid configuration, stale revision or an ineligible/unsafe target, routing remains read-only or unavailable.

## Standalone private captions (explicit, nonpublishing)

Separate from managed discovery, the explicit `worker editorial /abs/manifest.json` path can process private supplied captions when the manifest has the exact optional boolean `"PrivateCaptions": true` (wrong type, casing or duplicate fields are rejected; omission/false keeps the Craig ZIP path). Managed mode itself remains Craig ZIP-only and does not discover raw SRT/VTT in inbox/Drive or accept browser media upload; the separate explicit worker import above is the only private SRT/VTT path. This path is local-only and creates no managed scan candidate or run; its manifest-local speaker mapping is never transferred into managed inbox/Drive discovery or selection, which requires a fresh explicit managed choice and mapping.

- The source must be an owner-only regular non-symlink `.srt` or `.vtt` within bounds and matching the manifest SHA-256; speaker labels must match the explicit mapping and cast rules.
- The worker builds a deterministic temporary synthetic ZIP containing `private-captions/info.txt` and `private-captions/captions.<format>`, recording ID `private-captions-unverified-venue-identity-<runID>`, with guild/channel labeled as private supplied captions. The temporary workspace is cleaned up; only the explicit private result output is written, never the vault.
- Result JSON carries the exact provenance string `private supplied captions (unverified venue/identity)`. This marks venue/identity as unverified; it is not managed Craig verification, general upload or publication.
- `LEDGER_EDITORIAL_PREFLIGHT=1` validates the manifest/source/mapping without model calls or permanent output/state writes and leaves temporary files cleaned up.

## Explicit worker-local PrivateEdit (nonpublishing)

Separate from browser private editing, the same explicit `worker editorial /abs/manifest.json` path accepts an optional worker-local edit using the existing manifest syntax. The exact optional field is:

```json
"PrivateEdit": {
  "kind": "full",
  "expectedRevision": 2,
  "replacement": "Replacement text."
}
```

Field name and keys are exact (`PrivateEdit`, `kind`, `expectedRevision`, `replacement`); missing, null, extra or duplicate fields and wrong types are rejected. `PrivateEdit` cannot be combined with `"PrivateCaptions": true` or `LEDGER_EDITORIAL_PREFLIGHT=1`, and a rejected combination writes no output.

- The worker edits only a settled private draft in its existing worker-local SQLite run state for the manifest `RunID` (settled `review` or `held` run, not stopped, approved, uncertain or unsafe), using the run's pinned model revision, source cues and staged archive. The target document kind must exist and be editable; `expectedRevision` must match the current revision and the replacement must be valid non-empty changed text within bounds.
- The candidate revision is independently reviewed. A valid review saves it as the new document revision while preserving prior revision history; review findings or mechanical failures hold the new revision with findings; an invalid review restores the prior revision and run status without publishing. The worker writes only the explicit result JSON output, never the vault, publication receipts or approval.
- This manifest path remains separate from browser private editing; it is an explicit worker-local path, reviewed only at the worker/manifest boundary, nonpublishing and does not prove live validation/provider behavior or deployment.

## Checks

Prerequisites: build the web client first (`(cd web && npm ci --ignore-scripts --no-audit --no-fund && npm run build)`); Go, Node, Python 3, PostgreSQL server binaries on `PATH` (or `PGBIN`), and Chromium at `CHROME_BIN`; run as a non-root user. The harness uses disposable socket-only PostgreSQL, a loopback model provider and local inbox synthetic fixtures for managed browser checks; it is not live inference, live Drive or production verification. Drive discovery, auth refresh and immutable download are proved in Go tests against a local mocked Drive, not in the browser test.

```sh
# Web build prerequisite
(cd web && npm ci --ignore-scripts --no-audit --no-fund && npm run build)

# Focused refinement checks (retained; included in the final full run)
CGO_ENABLED=0 go test ./internal/chronicler -run '^(TestAnnouncedOpeningRecapDetection|TestNoRecapWithInterleavedSportsNewsAndFreshPlay|TestLedgerGenerateOpeningRecapNoEventPayloads|TestLedgerLimerickDeclinedCorrectionKeepsReviewedOriginalWithinBudget|TestLedgerEditPrivateDraftHoldsFindingsAndMechanicalFailures)$' -count=1

# Go package tests, race, vet and module checks (race needs cgo: CGO_ENABLED=1/default)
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

# Bounded M4 split-only browser fixture plus marked disposable release preview/apply
CGO_ENABLED=0 LEDGER_CHECK_MULTIPART=1 CHROME_BIN=/path/to/chromium bash integration/run.sh check

# Opt-in database tests (run separately on fresh empty socket DBs)
CGO_ENABLED=0 LEDGER_NOTIFY_TEST=1 LEDGER_ENV=synthetic-notify-test LEDGER_SANDBOX=/absolute/path/to/synthetic-sandbox LEDGER_DB_USER=ledger_test go test ./internal/ledger -run TestSchedulerNotifyIntegration -count=1
CGO_ENABLED=0 LEDGER_EDITORIAL_SCAN_TEST=1 LEDGER_ENV=synthetic-editorial-scan-test LEDGER_SANDBOX=/absolute/path/to/synthetic-sandbox LEDGER_DB_USER=ledger_test go test ./internal/ledger -run TestManagedEditorialScanScheduleIntegration -count=1

# Guarded schema-upgrade probe (M3 reviewed baseline ad66717 -> 006; M4 006 -> 007 verified in db-check)
CGO_ENABLED=0 LEDGER_CHECK_SCHEMA_UPGRADE=1 LEDGER_SCHEMA_BASELINE_BIN=/abs/path/to/earlier/server bash integration/check-schema-upgrade.sh
```

`LEDGER_CHECK_M2`, `LEDGER_CHECK_M3`, `LEDGER_CHECK_MODEL`, `LEDGER_CHECK_MANAGED` and bounded M4 `LEDGER_CHECK_MULTIPART` are mutually exclusive and were run as separate invocations; M1 is the default check mode. `LEDGER_TEST_RO=1` adds an OS read-only source mount for M1 and the old fake M3 check. `LEDGER_CHECK_MANAGED` sets `LEDGER_MODEL_EDITORIAL=1` and `LEDGER_MANAGED_EDITORIAL=1` inside the harness and runs `integration/check-model.mjs` in managed mode, exercising the actual engine with a loopback model provider and local inbox; the browser check does not exercise Drive or daily-tick scheduling. `LEDGER_CHECK_MULTIPART=1` is the split-only fast lane for the M4 fixture and marked disposable release preview/apply; it does not replace full M4 or the joined release operator workflow. Browser coverage targets scan jobs/restart, candidate spool/conflict denial, worker restart without replay, six-format preview/denial, preview revocation/offline/no-leak, managed evidence summary, MANAGED browser private edit with same-ID readback after a lost POST and after server/worker restart without replay, scan policy/manual oldest selection, scan lease recovery, safe-checkpoint stop/resume, distinct unsafe-stop isolation/unsafe-resume denial, automatic opening-recap/no-event classification with mixed fresh play original-cue audit, and opt-in model-name/effort changes with CAS and older-run pinning. Actual MANAGED assertions/logs also cover stale/no-store role preview/edit denials, unchanged provider counts, no private draft/secret bytes in server logs, and safe Stop/Resume/unsafe resume refusal. Go/DB tests cover strict history, configured Markdown/text library plus explicit PDF indexing with reader-version/physical-page checks, local/mocked Drive discovery, auth refresh, immutable download, standalone private captions and opt-in daily scan scheduling/dedupe. Final exact staged code export gates passed: locked Vite build, node syntax, `go test -race -count=1 ./...` (`CGO_ENABLED=1`/default; race needs cgo), `go vet`, `go mod verify`, all six browser modes (M1/M2/M3/MODEL/MANAGED/MULTIPART), opt-in socket-only PostgreSQL DB check, M3 schema `ad66717`→`006`, DB migration `006`→`007`, DB next-content/dump/restore and actual previous server startup on restored pre-upgrade socket DB; integration harnesses used `CGO_ENABLED=0`. Canonical M3.1–M3.5 row mapping is in [HANDOFF](../HANDOFF.md). These checks establish local synthetic scope only: not deployed and no live validation/provider/live Drive, push, live operations or publication proof.

Focused refinement checks retained (included in the final full run): `TestAnnouncedOpeningRecapDetection` and `TestNoRecapWithInterleavedSportsNewsAndFreshPlay` (Go opening-recap/no-recap mixed sports-news classification), `TestLedgerGenerateOpeningRecapNoEventPayloads` (loopback `Generate` opening-recap/no-event payloads), and M3.4 `TestLedgerLimerickDeclinedCorrectionKeepsReviewedOriginalWithinBudget` plus `TestLedgerEditPrivateDraftHoldsFindingsAndMechanicalFailures` (declined limerick correction, rewrite cap and protected finding). `TestLedgerVerifierRejectsReferenceOnlyInventedEvent` is a scripted loopback verifier proof, not a live-model guarantee. Browser private editing is implemented for ready managed runs; worker-local `PrivateEdit` remains separate and reviewed only. No live validation/provider, live Drive, publication, deployment or real-data migration claim is made.

Known exclusions are not M3 blockers: one-use retry belongs to legacy M2.6 parity; other non-text library formats remain excluded, and PDF export was excluded from M3 sign-off (now covered only by the bounded M4 private accepted-download checkpoint above, not delivery). Explicitly configured PDF library indexing via bounded `pdftotext` worker is supported (not automatic discovery/import). General browser upload, live validation/provider/live Drive, deployment, publication, release and real-data migration remain excluded. Within signed-off M3: worker-opt-in exact writing/analysis-review model-name and reasoning-effort changes only (no credential, endpoint, connection, other-alias or prompt editing); configured library supports Markdown/text plus explicit PDF indexing as noted; opening-recap and no-event classification intentionally automatic only with manual classification not offered; managed discovery Craig ZIP-only with private SRT/VTT only in the separate explicit worker `PrivateCaptions` path. Publishing remains nonpublishing: no vault/inbox writes, publication approval/receipts, Discord delivery, deployment, backup/restore or real-data migration; the bounded M4 release checkpoint writes only to an explicitly marked disposable fixture, not real publication.

## Implemented boundary and gaps

M3 publishing scope remains nonpublishing: private preview only, with no vault/inbox writes, publication receipts, Discord delivery or deployment. The bounded M4 checkpoint writes only to an explicitly marked disposable fixture for local rehearsal; it is not real publication or delivery. Its simulated receipt chain is exercised in Go but not the same operator flow; there is no real Discord/Foundry delivery. Next-session Generate consumes released aggregate scenes and cumulative recap, and the guarded db-check covers migration `006`→`007`, dump/restore and throwaway previous-server startup on restored pre-upgrade socket DB with an explicit baseline binary. Unjoined source resolver, disk-full/sync-copy instrumentation, joined release operator workflow, next generation using every export and production cutover/post-write rollback remain open; no broad M4 signoff.

| Area | Bounded current slice | Not implemented / excluded |
| --- | --- | --- |
| Recording sources | Worker-local optional inbox and/or Drive binding (tokenEnv or mutually exclusive refresh config with out-of-band consent and worker-only env credentials/in-memory token cache); bounded single-recording Craig ZIP validation; owner-only verified archive spool; separate explicit worker-side `.srt`/`.vtt` `PrivateCaptions` import with SHA-256 verification and provenance | General browser media upload (per protocol deferral); raw SRT/VTT in managed discovery; arbitrary source folders; interactive OAuth consent UI, durable credential store, production OAuth, deployment, release or live validation/Drive verification |
| Scanning | Per-campaign UTC cutoff, opt-in daily 03:00 tick, manual oldest-eligible scan, at most one queued scan job (not a run admission), revision checks, durable day dedupe | Acquisition parity beyond this bounded local synthetic slice; arbitrary schedule editing; production deployment/release or automatic upload/scan service |
| Recording identity and context | Digest + normalized recording identity uniqueness; immutable selection; conflict rejection; managed strict history cutoff/digest/sanitization with holds; configured Markdown/text library (`.md`, `.markdown`, `.txt`) plus explicitly configured PDF indexing via bounded `pdftotext` worker with reader-version/physical-page tests (not automatic discovery/import), role/scope and future/disabled/current exclusion; automatic optional opening recap and no-event news/sports/chatter classification retaining mixed fresh play and original cues for audit; classification intentionally automatic only (manual classification not offered) | Raw repair/repack ingestion; historical cast resolution beyond current bounded rules; other non-text library formats excluded |
| Editorial run | Actual engine bounded model path with loopback-provider checks, lease renewal, held states, private journal/result JSON, cooperative stop with no automatic resume/requeue/replay, explicit `Resume processing` only for a safely stopped checkpoint (exercised with safe-checkpoint stop/resume), distinct unsafe-stop isolation and unsafe-resume denial negative, browser private edit of ready managed runs (transient server memory only, worker-owned revision/review receipt, same-ID status readback after lost response without resend), separate worker-local `PrivateEdit` reviewed only with independent review and no publication; standalone private captions result provenance | Excluded, not M3 blockers: explicit terminal retry (legacy M2.6 parity); automatic resume/requeue of other held states; general browser media upload; other non-text library formats; automatic PDF discovery/import; PDF export was outside M3 sign-off (bounded M4 checkpoint covers accepted private download only, not delivery); live validation/provider/Drive; publication, vault writes, publication receipts, Discord delivery or deploy |
| Preview and browser edit | Normal live super admin with operator grant only (not assigned GM, acting GM or player); read-only private six-format preview for `ready` runs only, live role recheck after claim, no-store, no server draft-storage text, exact no-leak denial for revoked session/role and offline worker; browser private edit sends replacement through transient server memory to worker-owned private revision/review receipt, separate from worker-local `PrivateEdit`; same-ID `GET .../edit/{id}` status readback on lost/uncertain response; stopped/held runs expose no preview | Approving publication, player-visible recap, preview for stopped/held runs, automatic resume from stopped/held state or blind retry of uncertain edit, deployment or release |
| Managed evidence summary | Ready managed preview optionally shows bounded read-only `Verified evidence`: coverage counts, at most 12 facts, 16 cue IDs per fact, 512-byte fact text, omitted/truncated notices; no raw quote/citation objects or source dialogue; no extra request or model call; classification is intentionally automatic only (manual classification not offered) | Raw evidence browsing; evidence summary on legacy/unmanaged or stopped/held previews |
| Model routing | On-demand no-store route summary and policy hash; no endpoint/credential display; default read-only; with worker-only `LEDGER_EDITORIAL_MODEL_SETTINGS=1`, normal live super admin with operator grant can change exact writing/analysis-review model names (not a pick list) and writing/analysis-review/creative reasoning efforts in assigned worker's owner-only single-link TOML with revision CAS and atomic worker write; future runs only, existing/older runs pinned, no work queued/provider call | Credential/endpoint/connection/other-alias/prompt edits; settings writes without worker opt-in or outside assigned worker; live validation/provider proving, production model approval |
| Operations | Exact staged code export passed locked Vite build, node syntax, race tests (`CGO_ENABLED=1`/default; integration harnesses `CGO_ENABLED=0`), vet, module verify, all six browser modes (M1/M2/M3/MODEL/MANAGED/MULTIPART), opt-in socket-only DB check, M3 schema baseline `ad66717` to `006`, DB migration `006`→`007`, DB next-content/dump/restore and actual previous server startup on restored pre-upgrade socket DB, loopback-mocked Drive Go tests and daily scan schedule DB test; bounded M4 checkpoint adds split-only fixture and marked disposable release preview/apply, next-session Generate consuming released aggregate scenes/cumulative recap without replay; simulated receipt chain in Go (`TestM4ReleaseEffectsRehearsalIntegration` receipt→PDF/fake Discord timeout-restart exactly once/Foundry queued, not the same operator flow); actual browser PDF downloads and explicitly configured PDF library indexing via bounded `pdftotext` worker | Open: unjoined source resolver, disk-full/sync-copy instrumentation, joined release operator workflow, next generation using every export, production cutover/post-write rollback; excluded: live validation/provider/Drive proving; explicit terminal retry (legacy M2.6 parity); production deployment or release; production OAuth/consent or durable credential store; other non-text library formats; automatic PDF discovery/import; real Discord/Foundry delivery; real-data migration, backup/restore, publication, push or live operations |

This local synthetic scope is row-mapped to M3.1–M3.5 in [HANDOFF](../HANDOFF.md), including reproducible verification commands and separate worker/engine/DB/browser evidence. Permission boundaries limit GMs to scheduling their own campaigns (including effective Act as GM) and players to their own Discord `in`/`out`. See [acceptance matrix](acceptance.md) for the required rows; proof is scoped to the local synthetic M3 evidence recorded in HANDOFF.
