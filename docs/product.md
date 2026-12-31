# Product behavior and permission boundaries

## A session in use

An administrator creates a campaign in Setup, selects its exact folder and assigns a GM. The GM maintains the cast and schedule. Players see the upcoming date and can mark themselves out. When the session ends, the operator sees the recording match or the reason it is waiting. Opening that same session shows the operator the progress, private review and release actions. The next session receives only approved, unlocked player-facing content. Skipping next week changes the date, not the story. No second campaign creation, cast entry, app login or worker URL.

## Navigation

| View | Main job | When something fails |
| --- | --- | --- |
| Dashboard | Next sessions, attendance changes, last night's outcomes and actionable exceptions | Worker offline banner with last contact. Scheduling remains usable |
| Campaigns → Overview, Cast, Schedule, Sessions, Sources, Configure | One campaign and roster, future and played sessions, authorized configuration | Keep unsaved changes. On revision conflict show what changed, reload or copy local edits, never overwrite silently |
| Calendar | Timeline and agenda in viewer timezone, status and skipped filters, date navigation | Preserve week and filters on return. Distinguish cancelled dates from paused campaigns |
| Session detail | One route for slot, number, title, timing, attendance, authorized processing and published status | Show stale preview if numbering, timing, routing or locks changed. Require fresh confirmation |
| Chronicler → Processing, Attention, Activity | Ongoing work, only decisions needing an operator, then read-only audit | Open the exact run. Show last settled action and a safe next step. Never add a second retry queue |
| Sources, Models & Prompts, Settings | Review imported sources and private processing, see model routing and installation/automation policy | No secrets, arbitrary endpoints or credential entry. No classification settings or manual classification workbench. Show worker availability and last confirmed revision. Explicit save/discard |

Use real deep links, Back/Forward, refresh, server-side authorization on every object, tab isolation on role change, visible focus, accessible labels, full keyboard control and readable errors. Preserve the dark plum and gold Ledger styling. Scheduling is phone-first. Private evidence and review should use wide screens, with stacked alternatives. Do not hide material actions on phones. Test 320/390, tablet, 1440/1920/2560 and adjacent breakpoints. No fabricated percentages. Render parallel drafts as equal lanes with stage, revision, elapsed time and last verified checkpoint.

## Access model

- Authenticate through Discord OAuth using established libraries, browser state checks, secure session cookies, server expiry and logout. Regenerate state on role changes. Never grant access by display name, guild role or recorded voice. Check authorization on reads, actions, streams, preview, exports, job creation and final release, not just menu visibility.
- A player sees authorized future sessions and can change only their own attendance; on Discord a player can use only their own `in`/`out`. In unless out. Shared reasons are visible only as allowed by the current attendance policy. A private reason stays with its author, assigned GM and authorized administrators. Never include reasons in AI context or public announcements.
- An assigned GM can perform only scheduling actions for their own campaigns (including when a superadmin effectively acts as GM) and keeps their own player seats elsewhere. Preserve restricted player mode and real Act as GM with effective permissions, no nesting and dual audit identity. No editorial processing, private preview/edit, model routing, raw transcripts, sources, delivery controls or other campaigns. A superadmin acting as a GM loses unrestricted controls.
- Unrestricted installation administrators configure campaigns, calendar, integrations, processing, retry and audit. Require a normal live superadmin operator grant for private editorial work and release; an acting GM does not inherit it. A normal live superadmin (not an acting GM) can change exact writing and analysis/review model names (not a pick list) only when the assigned worker opts in, with CAS and older-run pinning; credentials, endpoints and connections are not editable. Map old administrator lists deliberately, not by union. Start with no inferred private grants. Check current grant on every delivery of private data, including after a request was queued. This is a proposed tightening, not a claim about either old app.
- APIs for external clients, signed Discord interactions and the worker each have separate authentication and permissions. A worker may not select its own campaigns, actors, channel, new file roots or destination URL. A scheduler API key is not a private-review credential.

## Configure once

Keep one atomic Configure save with sections for identity and status, scheduling, Discord, session processing, Foundry and advanced options. Required fields vary by active features. Preserve hidden values. Changing ordinary fields must not rewrite recurrence. Explicit status transitions confirm independently and must not save unrelated drafts. Allow a GM to use scheduling without recording. Do not build a second standalone campaign mode.

When enabling processing, show the campaign-relative directory, recording route, destination switches, earliest eligible session, manual versus automatic release policy and worker readiness. Display the configured root label rather than private machine paths. With a worker online, list permitted folders, confirm the selected campaign, preview missing controls and unresolved sources. Distinguish not yet checked from empty. No implicit folder creation. Keep model assignment global and credential binding outside the browser. Opening recap and no-event news/sports/chatter classification is automatic with no classification settings or manual workbench; mixed fresh play is retained and original cues are kept for audit. Show the effective safety mode and whether the action could incur provider cost before import.

Keep Act as GM, skipped-date restore preview, confirmation of actual changes, strict role-based tabs, signed attendance interactions, opt-in DM behavior, scoped integration keys and audit visibility. Never expand player access merely because two interfaces have merged. A new public archive, automatic prep writer, cast export and general-purpose file editor are outside this migration.
