# Reference inventory and port map

Source inspection only. These are local Git objects, not statements about running binaries or current remote branches. Both reference checkouts were clean on `main` at inventory. Retain both unchanged, with their histories. Use the exact commits below for comparison.

| Sibling | Commit | Tree | Tracked paths |
| --- | --- | --- | ---: |
| `gm-scheduler` | `efbba72d07c04d04c9081a1f47b106ef73111da8` | `30e16d050bafbc234a343b7b44e5e83316220943` | 77 |
| `gm-chronicler` | `715edf30b9118df47958f99628a29ee92d3ecf08` | `7b2728c5dd95c71a7721fd1b1623280cb4ed64ed` | 143 |

From the new checkout, `git --no-optional-locks -C ../gm-scheduler status -sb` and `git --no-optional-locks -C ../gm-scheduler log -1 --format='%H %T'` are read-only. Repeat for Chronicler. Compare `git ls-tree -r --name-only <commit>` in each. Use an exact pinned `git archive` exported to a new isolated directory for reference builds. No shared `.git`, linked worktree, `npm ci`, caches, builds or writes in the originals. Do not use recursive filesystem copies. Excluded files include machine-specific material, not distributable inputs. If authorized to view local engineering background, read Chronicler's untracked `HANDOFF.md` and `ARCHITECTURE.md` in place, not via export. Never copy them. Old operational directions do not authorize live tests.

Keep a provenance ledger of upstream commit, relative path, original digest, notices, new path and intentional changes for reused material. Preserve authorship. Do not merge full histories by default: two unrelated histories can import removed private content. If full ancestry is desired, obtain separate approval after an all-refs privacy review. The old repositories remain available for history and rollback. Preserve the GPL-3.0-or-later grant and both parties' notices. Recalculate third-party notices from the final dependency locks. No publication by implication.

## Scheduler → Go server and common browser

| Source | Port and prove |
| --- | --- |
| `prisma/schema.prisma`, `prisma/migrations/`, `server/input.js`, `server/campaigns.js` | SQL identity, constraints, transaction locking, defaults, activation, casts and settings validation. Use the four baseline migrations as evidence, not new production upgrade commands |
| `server/schedule.js` | Reproduce Temporal calendar calculations, effective rules, horizon, slot reconciliation, numbering and content locks. Capture reference vectors before porting. Go time resolution alone need not match Temporal |
| `server/auth.js`, `server/app.js`, `server/index.js` | Port OAuth state, session expiry, actors, route protections, throttles and startup checks. Preserve denial cases, not just happy paths |
| `server/attendance.js`, `server/discord-ui.js`, `server/interactions.js`, `server/register.js`, `server/delivery.js`, `server/notes.js`, `docs/discord.md` | Preserve signed request handling, opt-outs, moderation, privacy edits, reminder invalidation, DM consent and durable notes receipts. Registration is a separately approved operation |
| `server/workflows.js`, `openapi.yaml` | Inventory every `/api/v1` endpoint, caller, scope, response and error. Keep read contracts. Restrict legacy mutating consumers to one designated authority or disable them with an explicit migration notice before enabling new work. Never run parallel dispatchers |
| `web/*.jsx`, CSS, `public/THIRD_PARTY_NOTICES.md` | Reuse responsive Ledger shell, forms, calendar, cast, drafts, role flows and navigation. No second bundled app |
| `test/unit/`, `test/integration/`, `test/browser.test.js`, `test/e2e.test.js`, `test/hardening.test.js` | Port behavior and negative cases, not Express-specific setup. Verify against real disposable PostgreSQL and time-controlled fixtures |

## Chronicler → Go worker and common browser

| Source | Port and prove |
| --- | --- |
| `main.go`, `workflow.go`, `processing.go`, `progress.go`, `automation.go` | Extract checkpoints, stop/resume, events, journal and policy checks. Replace independent campaign/authority resolution with a versioned job snapshot. No worker-owned calendar |
| `campaigns.go`, `linked.go`, `auth.go`, `integration.go`, `local_discord.go`, `local_publication.go` | Study both old modes. Retire duplicate roster, login, private bot and standalone publication authority. Keep private tests and manual intake. Replace linked polling with scoped job transport, not SQL access |
| `ingest.go`, `source.go`, `scan.go`, `local_inbox.go`, `drive.go`, `internal/driveauth/` | Retain verified intake, exact source identity, speaker checking, original retention and credential policy. Isolate Drive consent from the worker's lack of an inbound listener |
| `library*.go`, `source_*.go`, `chronicle.go` | Retain digest, reader versions, assignment history, declared played history and disclosure. Change folder resolution and broaden safe filename-only discovery. Do not broaden retrieval policy |
| `analysis.go`, `evidence.go`, `quotes.go`, `outline.go`, `editorial.go`, `edits.go`, `creative_drafting.go`, `limerick.go`, `variants.go`, `format_prompts.go` | Preserve actual call order, prompts, planning, review, comparison, bounded concurrency and accepted bytes. Reuse Go before attempting algorithm changes |
| `models.go`, `model_*.go`, `diagnostics.go` | Keep pinned routes, tokenizer budgets, usage, safe diagnostics and private credentials. Split public preferences from worker transport settings |
| `release.go`, `publish.go`, `next_preview.go`, `teaser_number.go` | Reuse conflict and delivery safeguards. Replace output layout and add actual paired transcript publication. Next-slot changes are server transactions |
| `web/src/`, `web/test/`, `*_test.go` | Adapt TS/TSX behaviors to plain JS/JSX with runtime validation. Keep workbench, library, activity, progress and model UX. Move tests with logic. Identify intentional deletions |

The pinned Chronicler Go code is predominantly `package main`. Avoid a simultaneous algorithm rewrite and package refactor. First run unchanged tests in isolation. Move small dependency groups with their tests, replacing external effects at their boundaries. Keep a per-case comparison of old, new and deliberately different. Do not carry dormant code just to claim parity.

## Known changes, not existing features

The existing Scheduler is Node/Prisma, not Go. Its API starts processing on started slots, but Chronicler admission requires an ended slot. The existing worker can read `Cast.md` in addition to the roster, hardcodes `RPG/Campaigns`, searches bare references locally and writes `Session N/Full.md` plus variants. It has separate OAuth and local campaigns. The new design removes those duplications, adds a durable server queue and changes document publishing. Existing private Test mode does **not** write a rehearsal vault. Do not describe any of these changes as shipped.
