# GM Ledger

One campaign, one cast, one session history. Schedule the game, track attendance, then turn the recording into reviewed recaps and the hook for next time. A player checking a date should never have to wait for a GM's recording to finish processing.

**Project state: M1 local synthetic slice.** The Go server, Go worker and JavaScript/JSX client are one product. The slice can save and reopen a campaign, cast, folder binding and completed manual slot, then queue and verify a read-only inspection. This is not a production release or Scheduler parity. No existing database, documents or running services have been migrated.

## Try the slice locally

From this checkout, use Go 1.26 or newer, Node 26 (tested with 26.15.0), Python 3 and local PostgreSQL tools (`initdb`, `pg_ctl`, `postgres`, `createdb`, `psql`). The runner creates and stops its own Unix-socket database; it does not use a running PostgreSQL service. Set `PGBIN` if the PostgreSQL binaries are not on `PATH`; extracted packages may also need `PG_SHARE` and `LD_LIBRARY_PATH`. Use a short, private `TMPDIR` so the Unix socket fits. No real credentials or folders are needed.

```sh
(cd web && npm ci --ignore-scripts --no-audit --no-fund && npm run build)
bash integration/run.sh demo
```

Open `http://127.0.0.1:18721`, select **Sign in with test provider → Continue as operator**, then **New campaign**. Pick **Fictional Lanterns**, enter a fictional character and a past completed UTC session, and save. In the demo terminal press **Enter** to stop the worker. Wait for **Worker offline**, then select **Queue inspection**. Press **Enter** again to reconnect; the session will show **Verified inspection**. Press **Ctrl+C** to stop and clean up the disposable environment. If either port is occupied, pass a different base port to `demo`; the fake provider uses the next port.

For the automated restart, browser, and database checks, run `CHROME_BIN=/path/to/chromium LEDGER_TEST_RO=1 bash integration/run.sh check` with Bubblewrap available. `LEDGER_TEST_RO=1` gives the worker an OS read-only source mount. The [handoff](HANDOFF.md) records the extra network isolation used for verification.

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
