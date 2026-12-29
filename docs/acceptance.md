# Acceptance and regression matrix

Each row is a required proof at its milestone, not a result. Use a fixed clock, fictional identifiers, temporary private storage, distinct disposable databases, fake HTTP peers and deliberately dropped replies. Capture expected result, observed result, fixture revision, build, environment class, command and exit status. Count skipped tests. Any unknown effect, privacy leak, unapproved route or original-checkout change blocks promotion.

| ID | Exercise | Required observation |
| --- | --- | --- |
| M0.1 | Verify pins, export reference trees, inventory routes, tests and dependencies | Both originals unchanged, no secrets copied, independent build caches, explicit coverage gaps |
| M0.2 | Record valid and invalid scheduler, mapping and receipt cases | Reproducible normalized expected behavior with intentional differences labeled |
| M1.1 | Fresh setup twice, synthetic sign-in, configure one table and reopen after restart | One durable campaign, cast and slot. No duplicate files, migrations or alternate roster |
| M1.2 | Unauthorized user, stale revision, wrong worker grant or root | Denial with no data leakage, mutation or side effect. UI retains authorized unsaved changes |
| M1.3 | Disconnect worker, enqueue inspection, restart server, reconnect, drop response and duplicate event | Schedule stays usable. Job survives. One durable completion, monotonic progress, no source writes |
| M1.4 | Two simultaneous claims, expired generation, late result and mixed environment | Single valid owner. Stale completion rejected. No duplicate attempts or reused production identity |
| M1.5 | Real browser save, reload, Back, offline and recovery at phone and desktop widths | Correct labels, no clipped actions or hidden holds, keyboard and focus work |
| M2.1 | Weekly, biweekly, manual, nth/last monthly, missing fifth, leap date, clock gap/fold, fixed UTC and viewer crossing midnight | Identical baseline dates, instants and horizon. No duplicate slots after regeneration |
| M2.2 | Extra and zero sessions, skip/restore, concurrent change, time overrides, started and attempted history | Exact move preview or conflict. Numbered content follows numbers. Absences and overrides stay with dates |
| M2.3 | Setup, activate, pause, resume, archive, duplicate titles, retirement and reused channel/world | Original lifecycle, route uniqueness and role behavior. Calendar filters and archived history preserved |
| M2.4 | OAuth failures, acting role switch in two tabs, player-only, restricted GM, CSRF, expired key, forged/replayed interaction | Effective scope enforced even for direct requests and streams. Audit retains both actor IDs |
| M2.5 | Out/in, shared then private reason after delayed edit, skipped reminder, weekly digest, per-channel partial failure, DM opt-out | No private disclosure, no duplicated ping, no stale route update. Consent and administrative rights preserved |
| M2.6 | Public API contract incl. pagination, one-use retry and disabled legacy mutations | Every original route has parity or a documented consumer migration. No double job authority |
| M3.1 | Nested ZIP, changed upload, repack, wrong venue, missing GM, silent track, retired account, equal timing candidates, SRT-only private input | Correct admission or explicit hold. No roster guess, double claim, deletion or private publication |
| M3.2 | Catch-up after missed timer, manual scan, private import, stale cast and conflicting mapping | Correct oldest slot, preserved timer, no retry grant, no reuse of private confirmations |
| M3.3 | New and continuation runs, future-only source, mandatory correction, irrelevant retrieval and mixed GM/player text | Correct history cut, pinned sources and exact cues. No spoiler leakage. Book text cannot invent played events |
| M3.4 | Invalid model reply, declined correction, limit with warnings, protected finding, parallel sibling completion, stop and restart | Correct budget, review state, retained originals and usage. Uncertain calls held. No lost completed sibling |
| M3.5 | Private preview request followed by role revocation, dropped mutation, offline worker | No unauthorized bytes or cached body. Status readback avoids repeated edit. No private data in server logs |
| M4.1 | Bare unique book, explicit path, duplicate names, cross-campaign link, symlink, missing folder, changed reader version | Authorized matches only. No source rewrites. Idempotent reindex, preserved assignments and historical pins |
| M4.2 | Paired transcript, all summaries, existing aggregate and cumulative account | Compare complete path and hash manifest. Only intended changes, exact historical prefix, one append. Round trip next session with scene headings intact |
| M4.3 | Conflict during publication, restart after each intent/write, sync copy, disk full, no write grant | No silent overwrite or duplicate append. Recover only verified states. No new `Session N` folder, backups or diagnostic files |
| M4.4 | Manual title lock, fixed teaser, next slot skipped, no next date, stale preview, lost PATCH reply | Preserve independent locks. Read back exact target. No blind retries or stale approval |
| M4.5 | Fake Discord accepted then timeout, altered digest, Foundry queue only, manual and private sources | No replay or cleanup. Queued is not applied. No success without correct receipts |
| M4.6 | Change test flag after creation, root swap, production URL in rehearsal, stale permit | No promotion of test job. Private mode never publishes. Only permitted rehearsal root changes |
| M5.1 | Authorized separate Sync devices, full test-tree diff and missing shared book | Verified independent test identity, receiver readback and no production access. Missing material reported before relying on it |
| M5.2 | Dry-run conversion twice, wrong source revision, dangling seat, interrupted import and complete isolated restore | Deterministic counts and ID mapping or safe abort. No accidental revived job, grant, send or secret |
| M5.3 | Authorized representative historical comparisons and simulated home outage | Separate facts, prose, review, costs, elapsed time and delivery. Compare complete outputs with independent readings. No live effects |
| M6.1 | Rollback drill before and after simulated post-cutover writes, then approved canary | Named single writer, reconciled receipts and deltas, no lost edits, no duplicate reminders or publications |

## Verification discipline

Prefer Go unit and database integration checks, race tests on supported hosts, `go vet`, locked JS build and browser checks on actual artifacts. Include current schema and upgrade controls. Exercise the deployed-shaped pair in isolation, not just mocked UI responses. Inspect rendered PDFs as well as text. Measure server CPU, memory and request latency during concurrent worker transfers before approving shared-host limits. Bound expensive operations and define the acceptable thresholds with the operator before production.

No test corpus in Git. Separate a mock contract pass from real-input validation and from delivered content. For authorized editorial evaluation vary history, source layout and session style. Keep independent holdouts and an external answer key. Do not fit keywords, prompts or parsing exceptions to one recording. Do not authorize inference or require production data to complete the first local slice. See [runbook](migration.md) for sign-off and rollback.
