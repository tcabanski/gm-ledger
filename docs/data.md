# Data ownership and conversion specification

The GM sees one session. Preserve the distinction between a dated occurrence and the numbered story it currently hosts. A run is neither. Flattening these into a single row would break skip/restore, attendance and retry history.

## Server records (PostgreSQL)

Logical tables below, not executable DDL. Prefer stable opaque text IDs compatible with imported keys. External snowflakes remain strings through JavaScript and JSON. Store timestamps as UTC instants and keep local date, wall time and IANA zone separately. Use server time for transactions. Increment revisions on every meaningful change, including cast and destination changes. Validate in Go and constrain in SQL. Reject stale expected revisions with a conflict. Never overwrite by name.

| Baseline | Target shape and invariant |
| --- | --- |
| `Account`, `LoginSession`, `ActingEvent`, `ApiKey` | Identity and timezone by Discord ID. Preserve audit of acting, not sessions, OAuth state or keys. Reissue scoped credentials. Never derive an admin grant from a cast seat |
| `Campaign`, `CastMember` | Campaign ID, lifecycle, system, name, short name, description, GM, starting number, settings and revision. Preserve stable cast ID, stored names, account link if any, GM, companions and retirement. Require distinct trimmed case-insensitive current character and Discord names per campaign, reserved GM and unambiguous linked identities. Duplicate campaign titles are legal |
| `Rule` | Effective-dated local rules per campaign, first date, wall time, zone, honors-DST, duration, pattern and ordinal. Unique campaign/effective date |
| `Slot`, `Content` | Stable slot ID, campaign/date unique, instant, timezone, duration, overrides, extra/zero/skipped/cancelled, nullable number unique within campaign. Content key is campaign plus number, title/teaser and independent manual flags. Enforce campaign-consistent references. Avoid transient uniqueness failures during reassignment |
| `Absence`, `DiscordPreference`, `DiscordGuild` | Absence follows slot and cast seat, with sharing preference. Validate even legacy pairs without FKs. Preferences follow actual account. Keep guild digest channel, timezone and hour distinct from campaign routes |
| `Audit`, `DiscordJob`, `DiscordReceipt`, `NotesPublication` | Preserve audit, historical delivery facts and dedupe identities. Do not replay unsent legacy rows. Keep verified, sending and uncertain separate. One canonical notes intent per slot, not per lease |
| Slot processing columns | Preserve attempt numbers, result, last safe progress, timestamps, old retry requests and errors in restricted historical state. No inferred new retry grants. Reconcile failed or interrupted sessions before eligibility |
| New processing tables | Worker registration and grants, heartbeat, durable job, run/attempt, input revision and digest, ordered event, idempotent action, release edition, per-effect intent and receipt. Unique live job per slot and operation, immutable attempt identity, monotonically increasing lease generation. Separate private and rehearsal namespaces. Serialize publication for each campaign |

## Configuration migration

Map every `Campaign.settings` key explicitly. Store validated values under one campaign revision. Unrecognized data goes in a restricted conversion report and blocks automation, not into an ignored default.

- `obsidianFolder` → `documentFolder` (same exact relative value). `guildId`, `schedulingChannelId`, `recordingChannelId`, `notesChannelId` → distinct Discord routes. `notesDelivery` gates only the notes route. Validate the guild and destination separately. Do not substitute the scheduling channel.
- `mode` retains off/full/recording-cleanup-only distinctions. **Never** convert cleanup-only to full processing or schedule deletion. Preserve its configuration disabled pending separate review. `prepDelivery` is unsupported, not permission to invent prep. Surface the hold, don't silently lose the setting.
- `updateNextTitle`, `updateNextTeaser`, `fixedTeaser`, `titlePrefix` retain existing independent semantics. A prefix is for display, never part of stored session titles. `foundryPosting` requires a valid `foundryWorld`. Distinct nonblank recording channel IDs and normalized world IDs across active campaigns even with switches off. Reject colliding writable folder bindings, including nested aliases, case collisions and conflicting mounts.
- Add processing start boundary, intake source selection, automation opt-in and release policy. Defaults: disabled automation, manual release, external effects off. Import configured intent separately from permission to activate. Require both installation and campaign permission. Store worker connection labels, never service secrets. Private global model configuration is versioned on the worker. Server tracks authorized change requests and confirmed revision, not a second editable copy.

## Scheduling invariants for the port

Generate through twelve calendar months on startup, hourly and on demand, idempotently. First date anchors weekly, biweekly, monthly nth/last and manual. Skip a missing fifth weekday. With DST on, preserve local wall time, pick earlier on a fold and advance by the gap when nonexistent. With DST off, preserve anchored UTC time. Render in viewer timezone. Preserve latest started and four upcoming playable slots, extra dates, Session 0 placement and cancelled versus skipped. Ordinary saves never change recurrence. Apply changes by local effective date and retain matching overrides. No arbitrary backfill of historical play.

Serialize parallel schedule mutations per campaign. Preview restore with the current revision and move set, require a fresh preview on conflict. Move numbers and attached content, not absences, time or duration. Protect started history except baseline latest-eligible skip policy, and lock attempted slots. A calendar change before a queued job has been admitted must invalidate the stale job snapshot, not move a recording with a title. Check a time edit cannot change date in either relevant timezone. Preserve setup, active, paused and ended semantics. No new processing for inactive or skipped slots.

## Private worker records

Keep immutable private run inputs, source originals and provenance, reader and assignment revisions, memory, drafts, findings, corrections, approvals, usage, action receipts, effect journal and reconnect outbox in local SQLite plus private files. Never persist real file trees in Git or PostgreSQL. The authoritative cast is PostgreSQL. Store a frozen minimum cast per run, including retired status for historical interpretation, not a second active roster. No identity from `Cast.md`. Do not retrospectively assume the latest cast played every session.

Legacy SQLite `runs`, `events`, `actions`, `settings`, `local_campaigns`, `model_versions`, `model_bindings` and library tables are not PostgreSQL seed data. Keep an offline restorable archive when authorized. Default to new private state. For a requested historical migration, map legacy campaign/slot IDs explicitly, verify archive hashes, maintain read-only historical views and receipts, resolve overlapping published work, and never revive jobs. Never parse a free-text roster into verified Discord identities. Reimport source material with approved assignments and new reader checks. Test and private memory must never seed live processing.

## Converter contract

A future operator-invoked Go tool must default to dry-run. Consume a separately authorized, consistent **copy** of the correct source deployment. Verify source schema, migration IDs, provenance, revision and counts before selecting an adapter. Do not assume a dev dataset is production. No automatic startup conversion. Never write to the source. Reject unknown schema, same source/target, nonempty target without a matching manifest, or mixed environment IDs.

Record a restricted manifest of source snapshot identity, converter version, mapping of keys, row counts by entity and campaign, canonical digests, conflicts and excluded records. Import parents then dependents into a new isolated database. Validate references and uniqueness, numbering by date, starts, lock flags, settings, permissions, attendance visibility, receipt states and processing cutoff. Abort transaction on any unexplained mismatch. A second run of the same manifest must be a verified no-op. A conflicting manifest requires a fresh target. Never infer delivery from an absent row. If the old RPG workflow owns history not present in Scheduler, reconcile actual published slots and set a reviewed first eligible date/number rather than inventing receipts. See [cutover](migration.md).
