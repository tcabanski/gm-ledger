# GM Ledger

GM Ledger is a tabletop campaign ledger for game masters, players, and helpers: schedule sessions, keep the cast and attendance straight, and review private recaps before sharing them. Every active campaign requires scheduling, its folder, cast, transcription and summaries, Discord recap and reminders. One campaign, one cast, one session history; a player checking a date never waits for recording processing.

**Early development, not production.** The local demo uses a fake sign-in provider and synthetic data, with no live sign-in, no real Discord connection or delivery, and no publication workflow. Hosted operation is a separate, explicitly configured mode documented in the [hosting runbook](docs/hosting.md). The unified flow keeps one campaign with Configure on that campaign, with no second standalone campaign mode; every active campaign requires scheduling, its folder, cast, transcription and summaries, Discord recap and reminders. Installation opt-ins only gate effects and are not campaign types: all hosted effects are off by default, and hosted scheduling notifications, managed manual drafts, operator-confirmed hosted publishing, and the one-off hosted worker transcribe CLI are separate explicit opt-ins. Hosted vault publication, fully unattended processing, and running-campaign conversion are not enabled or complete. Historical conversion is a separate one-time approved procedure into a clean target; the bundled Scheduler importer remains dry-run/synthetic-rehearsal only, not a running-campaign converter. Private Git-backed Portainer stacks use prebuilt versioned static binaries; Portainer does not build app binaries. No deployment is claimed.

## What works in the demo

- Create a campaign, add its cast, and log a completed session.
- Stop the worker while the app stays up, then reconnect it to complete a read-only inspection.
- Schedule campaigns with cast, recurrence rules, generated calendar slots, agenda and timeline views, skipped sessions, settings and attendance.
- Keep auto-publish and prep delivery disabled in Configure as not available for hosted use while preserving stored values; operator-only capability flags on `/api/me` show actual hosted notification and publishing availability.

Private recap review is tested separately on a prepared recording archive for one completed session. See the [development guide](docs/development.md#try-the-dedicated-single-slot-model-browser-path). Worker transcribe CLI flags and hosted opt-ins are in the [hosting runbook](docs/hosting.md#hosted-transcribe-cli-separate-opt-in).

## Try it locally

Requirements: Go 1.26 or newer, Node 26 (tested with 26.15.0), Python 3, and local PostgreSQL binaries (`initdb`, `pg_ctl`, `postgres`, `createdb`, `psql`) on `PATH` or via `PGBIN`. Use a short private `TMPDIR` so the Unix socket fits. No real files or credentials are needed. Start the demo in an interactive terminal (the worker pause and reconnect use **Enter**), and run PostgreSQL as a non-root user.

```sh
git clone https://github.com/tcabanski/gm-ledger.git
cd gm-ledger
(cd web && npm ci --ignore-scripts --no-audit --no-fund && npm run build)
bash integration/run.sh demo
```

Open [http://127.0.0.1:18721](http://127.0.0.1:18721), select **Sign in with test provider → Continue as operator**, then **New campaign**. Fill **Name**, select **Fictional Lanterns** in **Folder**, add a **Character** with **Add cast member**, and enter a past **Completed session date**, **UTC time**, **Number**, and **Duration (minutes)**. Select **Save campaign**. In the demo terminal press **Enter** to stop the worker, wait for **Worker offline**, select **Queue inspection**, then press **Enter** again to reconnect and see **Verified inspection**.

For the unified campaign flow, open [http://127.0.0.1:18721/schedule](http://127.0.0.1:18721/schedule) or select **Schedule**. Select **New campaign**, fill **Name**, **Start number**, and **GM account ID**, then select **Create campaign** (there is one campaign type; processing and private review are not separate campaigns). Open the campaign in Setup to add cast and settings with **Add cast member** and **Save settings**, save a **Recurrence rule** with **Save rule**, then select **Launch campaign** and **Confirm launch** to generate calendar slots. Switch between **Agenda** and **Timeline**, then open **Attendance** and use **Save attendance**. Press **Ctrl+C** to stop and clean up the disposable environment. If either port is occupied, pass a different base port to `demo`; the fake provider uses the next port.

## Documentation

Start with the [documentation map](docs/README.md) for product behavior, contracts, design decisions and developer setup. Developer setup, automated checks and advanced editorial, importer, notification and migration commands are in the [development guide](docs/development.md).

## License

GM Ledger's original code and documentation are free software under the **GNU General Public License, version 3 or (at your option) any later version** (SPDX: `GPL-3.0-or-later`), distributed without warranty. See [LICENSE](LICENSE) for the full GNU GPL v3 text. Keep upstream copyright and license notices; third-party components retain their own terms. User-owned recordings, books, credentials and campaign material are not included in or licensed by this project.
