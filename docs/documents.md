# Document access, compatibility and rehearsal

**The folders belong to the GM.** The application must work against the existing tree without a reorganization, dependency on a running Obsidian app, dotfiles, schema markers in user notes, or a second sync tool. No migration of existing document bytes is required. The worker is the sole application filesystem client.

## Bindings

- Worker installation: document root, campaigns prefix (compatible default `RPG/Campaigns`), authorized campaign paths and optional shared read-only subtrees. Preserve root-relative addressing even if only selected subtrees are mounted. A particular `Books` folder is not required. No global home directory access. Credentials, models, originals, SQLite, detailed journals and temporary work live in private nonsynced storage.
- Server campaign: select one exact relative folder by scoped discovery from the worker. For example `5 Friday - Lanterns` and `5a Friday - Another Table` are unrelated. Never strip prefixes, infer from title, or choose by weekday. The server stores the relative value and worker-environment binding, not an absolute host path. List only permitted folders. Selecting a folder neither enables writes nor changes the disk.
- Validate with rooted filesystem operations at use, not just a string prefix. Reject absolute paths, escaping components, hidden/private directories, symlinks and unsafe non-regular files. Prevent aliasing by hard links or alternate mounts for writable targets. Check actual OS access under the worker account. Missing, ambiguous, moved, read-only or not-yet-synced roots block the relevant operation. Never turn a typo into an empty new campaign. Explicit creation is a separate future task.

## Inputs

| Input | Behavior |
| --- | --- |
| PostgreSQL roster | Sole operational cast via authenticated snapshot. `Cast.md` remains untouched for the old process, not read as an alternate cast, not synced or overwritten |
| `Glossary.md` | Terminology guidance, not dialogue replacement or roster authority. Never automatically edit |
| `Corrections.md`, `Campaign Corrections.md`, `Boundaries.md`, `Player Boundaries.md`, `Campaign Corrections and Player Boundaries.md` | Include applicable instructions independently of search rank. Report conflicts or missing required controls, never publish a private explanation |
| `Session Notes.md` | Freeze exact bytes and digest. Extract only declared numbered prior play strictly before target. Preserve irregular legacy content and fail closed on ambiguous history |
| `Campaign Summary So Far.md` or `* Campaign Summary So Far.md` | Continue exactly one existing file, preserving its name and prefix bytes. Multiple matches are a hold. If absent, explicitly select the expected display-name filename, do not silently use a guessed alias |
| `Sources.md`, numbered `Session Notes/` and `Transcripts/` | Optional discovery and controlled library import, not instructions to use every book or recursive inclusion |
| Other notes, `Campaign Summary.md`, prep, assets, audits | Not ordinary context. No automatic modifications. Unplayed adventure background is not played history |

### Resolving books without moving files

Support Markdown destinations and WikiLinks including `[[Book One.pdf|Volume I]]`, explicit vault-relative links and `#page=` fragments. Use the existing structural exclusions for comments, code, planning and private sections. Split alias and fragment for resolution, preserve provenance. Resolve explicit paths against the correct approved root or campaign-relative location. Reject remote schemes, escapes and links into other campaigns. No following links from inside a linked book.

For filename-only references, build a bounded metadata index across the selected campaign and **authorized shared trees only**, not every vault or campaign. Match full filenames with stable case handling. If an extension is omitted, require uniqueness across supported formats. One legal match resolves. Zero or multiple matches are reported with the permitted candidates and a way to choose the correct file privately. Never use the first match, a guessed fuzzy title or a silent local preference. Recheck a stored selection if target, grant or digest changes. Do not rewrite `Sources.md`. Test a bare name that exists only in the shared tree. That is a gap in the original resolver, not hypothetical compatibility.

Index only selected or approved sources. Key material by digest and reader revision, assignments by campaign and revision. Reimport unchanged bytes idempotently. Preserve earlier pins, declared scopes and classifications. Detect missing/changed targets and retired assignments. Text extraction and private previews stay on the worker. Discovery never authorizes disclosure to models, player access or use of future volumes.

## Publication contract

Example below is invented. `NNNN` is the played number padded to at least four digits. Use the **played** title for a single safe filename stem. Do not use the next-session teaser. Preserve Unicode and punctuation where safe. Reject path injection, truncation collisions, missing titles and conflicting files for the same session number. Require operator resolution when a safe name cannot be established.

| Path under the selected folder | Operation |
| --- | --- |
| `Transcripts/0042 - The Crossing.notes-transcript.md` | Create plain speaker-labelled dialogue with stable paragraph order |
| `Transcripts/0042 - The Crossing.srt` | Create paired timed subtitles from the same verified cues and speaker map |
| `Session Notes/0042 - The Crossing.md` | Create accepted full account |
| `Session Notes (dramatic)/0042 - The Crossing - dramatic.md` | Create accepted dramatic opener |
| `Session Notes (snarky)/0042 - The Crossing - snarky.md` | Create accepted snarky opener |
| `Session Notes (limerick)/0042 - The Crossing - limerick.md` | Create accepted verse opener |
| `Session Notes.md` | Append exactly one accepted full account, no other variants |
| `<Campaign> Campaign Summary So Far.md` | Continue the selected existing summary once, if included |

Retain the local heading/date convention (for example `# #42: The Crossing`, blank line, local long-form played date). Verify mixed older headings and newer scene headings round-trip as played text in the reader, not just the first scene. Design a reader-compatible append format against synthetic fixtures before writing anything. No new hidden markers solely for deduplication. The journal lives outside the tree. Check paired transcript speaker/word order, numbering, zero-duration cues and cue boundaries by reimport. Missing timing is not permission to synthesize it. No `Session 42/`, backups, indexes, caches, working PDFs, per-run logs, auto-prep or cleanup inside the vault. A deliberately omitted optional document has no new file. PDFs are private downloads or approved delivery artifacts only.

## Write safety

Freeze all bases including absence, compare exact directory identity, existing numbered siblings, digest, campaign revision, control versions and expected environment again at release. Serialize by campaign. Prepare the entire write set before the first change. Record path, old and intended digest, edition and state privately. Preserve old bytes outside sync in protected recovery storage under the approved retention policy. Use safe same-filesystem no-clobber creates and atomic replacement of verified aggregate bases, durable flush and readback. Keep staging outside the synced tree on the same filesystem. If this cannot be ensured, block rather than falling back to unsafe writes. Avoid check-then-overwrite races. A local lock cannot exclude a remote sync edit: require a settled sync window and stop on conflicts. No claim of an atomic multi-file or multi-device transaction.

After restart, intended digest means verify and adopt, original unchanged means continue only with valid authority, any third digest means hold. Never append twice, overwrite personal edits, or roll back an entire synced directory. Verify no unrelated path changed and no residue remains. A successful local write is not proof of remote sync.

## Test vault and production boundary

| Mode | Allowed | Forbidden |
| --- | --- | --- |
| Private test | Isolated inputs, private results and download | Any document publication, live claim, external delivery or source cleanup, even after a flag change |
| Rehearsal | Explicitly approved edition written by the real publisher **only** to a verified disposable root or separately authorized test vault | Production mounts, live destinations, real schedule updates, cleanup, promotion of a test run |
| Production | Fresh live run, eligible campaign and approved effects under production identity | Inheriting rehearsal jobs, assignments, tokens, queued sends or receipts |

For the later home-network handoff: create a separate local test vault and **new, independent remote Sync vault**, with a deliberate one-time copy of authorized RPG material preserving all relative paths. Exclude personal data, `.obsidian` settings, plugins, sync identity, secrets and unrelated trees. No nested vaults, links, two-way sync with production or automatic refresh. Do not disturb any device required by the existing workflow. Verify remote identity and two-way test-only sync using a unique temporary test note and independent readback, plus PDF sizes and hashes on both devices. Remove only the test note. Check omitted oversized or excluded attachments. Keep production inaccessible to the test worker under OS permissions, not just a checkbox. Require an operator-confirmed environment identifier and root binding stored outside the synced documents. No sync setup is authorized by this document.

For a historical comparison, use a separate pre-session snapshot with the target and future material removed from every input, including cumulative narrative and controls where necessary. A current copy is not a time machine. For cutover provision clean production state, revalidate every folder, reindex and review eligibility. Never repoint the rehearsal worker with pending writes at a live root.
