// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"
)

func TestM4NextContentIntegration(t *testing.T) {
	if os.Getenv("LEDGER_M4_NEXT_TEST") != "1" {
		t.Skip("set LEDGER_M4_NEXT_TEST=1 to run synthetic PostgreSQL M4 next content integration test")
	}
	const testEnvironment = "synthetic-m4-next-test"
	root, environment, role := os.Getenv("LEDGER_SANDBOX"), os.Getenv("LEDGER_ENV"), os.Getenv("LEDGER_DB_USER")
	if root == "" || environment == "" || role == "" {
		t.Fatal("LEDGER_M4_NEXT_TEST=1 requires LEDGER_SANDBOX, LEDGER_ENV and LEDGER_DB_USER")
	}
	if environment != testEnvironment {
		t.Fatalf("LEDGER_ENV must be exactly %q, got %q", testEnvironment, environment)
	}
	ctx := context.Background()
	store, err := Open(ctx, root, environment, role, true)
	if err != nil {
		t.Fatalf("Open guarded synthetic store: %v", err)
	}
	t.Cleanup(func() { _ = store.DB.Close() })
	requireEmptyM4NextTestDB(t, store.DB)

	const gmID = "synthetic-m4-next-gm"
	m4NextTestExec(t, store.DB, `insert into account (id, name) values ($1, 'Synthetic M4 Next GM')`, gmID)

	t.Run("ManualTitleLock", func(t *testing.T) {
		campaign := "synthetic-m4-next-manual"
		m4NextTestInsertCampaign(t, store.DB, campaign, gmID,
			`{"mode":"full","updateNextTitle":true,"updateNextTeaser":true}`)
		m4NextTestInsertSlot(t, store.DB, campaign, "manual-played", 1,
			time.Date(2026, time.January, 1, 19, 0, 0, 0, time.UTC), false)
		m4NextTestInsertSlot(t, store.DB, campaign, "manual-next", 2,
			time.Date(2026, time.January, 15, 19, 0, 0, 0, time.UTC), false)
		m4NextTestInsertContent(t, store.DB, campaign, 2,
			"Synthetic Manual Title", "Synthetic Old Teaser", true, false)
		now := time.Date(2026, time.January, 10, 12, 0, 0, 0, time.UTC)

		preview := m4NextTestPreview(t, store, M4NextContentRequest{
			CampaignID:   campaign,
			PlayedSlotID: "manual-played",
			Title:        m4TestText(" Synthetic Generated Title "),
			Teaser:       m4TestText("Synthetic Generated Teaser"),
			Now:          now,
		})
		if preview.State != M4NextStateReady || preview.Revision != 1 ||
			preview.Target == nil || preview.Target.SlotID != "manual-next" || preview.Target.Number != 2 {
			t.Fatalf("manual preview = %+v", preview)
		}
		if preview.Title.Action != M4NextActionManual || !preview.Title.Manual ||
			preview.Title.Current == nil || *preview.Title.Current != "Synthetic Manual Title" {
			t.Fatalf("manual title field = %+v", preview.Title)
		}
		if preview.Teaser.Action != M4NextActionUpdate || preview.Teaser.Proposed == nil ||
			*preview.Teaser.Proposed != "Synthetic Generated Teaser" {
			t.Fatalf("teaser field = %+v", preview.Teaser)
		}
		m4NextTestRequireContent(t, store.DB, campaign, 2,
			"Synthetic Manual Title", "Synthetic Old Teaser", true, false)
		m4NextTestRequireRevision(t, store.DB, campaign, 1)

		application, err := m4NextTestApply(t, store, preview, now)
		if err != nil {
			t.Fatal(err)
		}
		if !application.Changed || application.Outcome != M4NextOutcomeApplied ||
			application.Revision != 2 || application.Target == nil ||
			application.Target.SlotID != "manual-next" || application.Target.Number != 2 {
			t.Fatalf("manual application = %+v", application)
		}
		if application.Target.Title == nil || *application.Target.Title != "Synthetic Manual Title" ||
			!application.Target.TitleManual ||
			application.Target.Teaser == nil || *application.Target.Teaser != "Synthetic Generated Teaser" ||
			application.Target.TeaserManual {
			t.Fatalf("manual application target = %+v", application.Target)
		}
		m4NextTestRequireContent(t, store.DB, campaign, 2,
			"Synthetic Manual Title", "Synthetic Generated Teaser", true, false)
		m4NextTestRequireRevision(t, store.DB, campaign, 2)
	})

	t.Run("FixedTeaser", func(t *testing.T) {
		campaign := "synthetic-m4-next-fixed"
		m4NextTestInsertCampaign(t, store.DB, campaign, gmID,
			`{"mode":"full","updateNextTitle":true,"updateNextTeaser":true,"fixedTeaser":"  Synthetic Fixed Teaser  "}`)
		m4NextTestInsertSlot(t, store.DB, campaign, "fixed-played", 1,
			time.Date(2026, time.January, 1, 19, 0, 0, 0, time.UTC), false)
		m4NextTestInsertSlot(t, store.DB, campaign, "fixed-next", 2,
			time.Date(2026, time.January, 15, 19, 0, 0, 0, time.UTC), false)
		m4NextTestInsertContent(t, store.DB, campaign, 2,
			"Synthetic Old Title", "Synthetic Old Teaser", false, false)
		now := time.Date(2026, time.January, 10, 12, 0, 0, 0, time.UTC)

		preview := m4NextTestPreview(t, store, M4NextContentRequest{
			CampaignID:   campaign,
			PlayedSlotID: "fixed-played",
			Title:        m4TestText("Synthetic New Title"),
			Teaser:       m4TestText("Synthetic Ignored Teaser"),
			Now:          now,
		})
		if preview.Title.Action != M4NextActionUpdate || preview.Title.Proposed == nil ||
			*preview.Title.Proposed != "Synthetic New Title" ||
			preview.Teaser.Action != M4NextActionUpdate || preview.Teaser.Proposed == nil ||
			*preview.Teaser.Proposed != "Synthetic Fixed Teaser" {
			t.Fatalf("fixed teaser preview = %+v", preview)
		}
		application, err := m4NextTestApply(t, store, preview, now)
		if err != nil {
			t.Fatal(err)
		}
		if !application.Changed || application.Outcome != M4NextOutcomeApplied ||
			application.Revision != 2 || application.Target == nil ||
			application.Target.Title == nil || *application.Target.Title != "Synthetic New Title" ||
			application.Target.Teaser == nil || *application.Target.Teaser != "Synthetic Fixed Teaser" ||
			application.Target.TitleManual || application.Target.TeaserManual {
			t.Fatalf("fixed teaser application = %+v", application)
		}
		m4NextTestRequireContent(t, store.DB, campaign, 2,
			"Synthetic New Title", "Synthetic Fixed Teaser", false, false)
		m4NextTestRequireRevision(t, store.DB, campaign, 2)
	})

	t.Run("SkippedAndNoNext", func(t *testing.T) {
		campaign := "synthetic-m4-next-skipped"
		m4NextTestInsertCampaign(t, store.DB, campaign, gmID,
			`{"mode":"full","updateNextTitle":true,"updateNextTeaser":true}`)
		m4NextTestInsertSlot(t, store.DB, campaign, "skipped-played", 1,
			time.Date(2026, time.January, 1, 19, 0, 0, 0, time.UTC), false)
		m4NextTestInsertSlot(t, store.DB, campaign, "skipped-skipped", 2,
			time.Date(2026, time.January, 8, 19, 0, 0, 0, time.UTC), true)
		m4NextTestInsertSlot(t, store.DB, campaign, "skipped-next", 3,
			time.Date(2026, time.January, 15, 19, 0, 0, 0, time.UTC), false)
		m4NextTestInsertSlot(t, store.DB, campaign, "skipped-future-skipped", 4,
			time.Date(2026, time.January, 22, 19, 0, 0, 0, time.UTC), true)
		m4NextTestInsertContent(t, store.DB, campaign, 2,
			"Synthetic Skipped Title", "Synthetic Skipped Teaser", false, false)
		m4NextTestInsertContent(t, store.DB, campaign, 3,
			"Synthetic Old Three Title", "Synthetic Old Three Teaser", false, false)
		now := time.Date(2026, time.January, 10, 12, 0, 0, 0, time.UTC)

		preview := m4NextTestPreview(t, store, M4NextContentRequest{
			CampaignID:   campaign,
			PlayedSlotID: "skipped-played",
			Title:        m4TestText("Synthetic Session Three Title"),
			Teaser:       m4TestText("Synthetic Session Three Teaser"),
			Now:          now,
		})
		if preview.State != M4NextStateReady || preview.Target == nil ||
			preview.Target.SlotID != "skipped-next" || preview.Target.Number != 3 {
			t.Fatalf("skipped preview = %+v", preview)
		}
		application, err := m4NextTestApply(t, store, preview, now)
		if err != nil {
			t.Fatal(err)
		}
		if !application.Changed || application.Outcome != M4NextOutcomeApplied ||
			application.Revision != 2 || application.Target == nil ||
			application.Target.SlotID != "skipped-next" || application.Target.Number != 3 {
			t.Fatalf("skipped application = %+v", application)
		}
		m4NextTestRequireContent(t, store.DB, campaign, 2,
			"Synthetic Skipped Title", "Synthetic Skipped Teaser", false, false)
		m4NextTestRequireContent(t, store.DB, campaign, 3,
			"Synthetic Session Three Title", "Synthetic Session Three Teaser", false, false)

		later := time.Date(2026, time.January, 16, 12, 0, 0, 0, time.UTC)
		waiting := m4NextTestPreview(t, store, M4NextContentRequest{
			CampaignID:   campaign,
			PlayedSlotID: "skipped-next",
			Title:        m4TestText("Synthetic No Next Title"),
			Teaser:       m4TestText("Synthetic No Next Teaser"),
			Now:          later,
		})
		if waiting.State != M4NextStateWaiting || waiting.Target != nil ||
			waiting.Revision != 2 || waiting.Title.Action != M4NextActionWaiting ||
			waiting.Teaser.Action != M4NextActionWaiting ||
			waiting.Title.Proposed == nil || *waiting.Title.Proposed != "Synthetic No Next Title" ||
			waiting.Teaser.Proposed == nil || *waiting.Teaser.Proposed != "Synthetic No Next Teaser" {
			t.Fatalf("waiting preview = %+v", waiting)
		}
		waitingApplication, err := m4NextTestApply(t, store, waiting, later)
		if err != nil {
			t.Fatal(err)
		}
		if waitingApplication.State != M4NextStateWaiting || waitingApplication.Target != nil ||
			waitingApplication.Changed || waitingApplication.Outcome != M4NextOutcomeWaiting ||
			waitingApplication.Reason != M4NextStateWaiting || waitingApplication.Revision != 2 {
			t.Fatalf("waiting application = %+v", waitingApplication)
		}
		m4NextTestRequireRevision(t, store.DB, campaign, 2)
		var noNextRows int
		if err := store.DB.QueryRowContext(ctx, `
			select count(*) from content where campaign_id = $1 and number = 4`,
			campaign).Scan(&noNextRows); err != nil {
			t.Fatal(err)
		}
		if noNextRows != 0 {
			t.Fatalf("waiting apply created %d content row(s)", noNextRows)
		}
	})

	t.Run("StaleAndExactReplay", func(t *testing.T) {
		campaign := "synthetic-m4-next-stale"
		m4NextTestInsertCampaign(t, store.DB, campaign, gmID,
			`{"mode":"full","updateNextTitle":true,"updateNextTeaser":true}`)
		m4NextTestInsertSlot(t, store.DB, campaign, "stale-played", 1,
			time.Date(2026, time.January, 1, 19, 0, 0, 0, time.UTC), false)
		m4NextTestInsertSlot(t, store.DB, campaign, "stale-next", 2,
			time.Date(2026, time.January, 15, 19, 0, 0, 0, time.UTC), false)
		m4NextTestInsertContent(t, store.DB, campaign, 2,
			"Synthetic Old Winner Title", "Synthetic Old Winner Teaser", false, false)
		now := time.Date(2026, time.January, 10, 12, 0, 0, 0, time.UTC)

		stale := m4NextTestPreview(t, store, M4NextContentRequest{
			CampaignID:   campaign,
			PlayedSlotID: "stale-played",
			Title:        m4TestText("Synthetic Stale Title"),
			Teaser:       m4TestText("Synthetic Stale Teaser"),
			Now:          now,
		})
		winner := m4NextTestPreview(t, store, M4NextContentRequest{
			CampaignID:   campaign,
			PlayedSlotID: "stale-played",
			Title:        m4TestText("Synthetic Winner Title"),
			Teaser:       m4TestText("Synthetic Winner Teaser"),
			Now:          now,
		})
		if stale.Revision != 1 || winner.Revision != 1 {
			t.Fatalf("initial previews stale=%d winner=%d", stale.Revision, winner.Revision)
		}

		first, err := m4NextTestApply(t, store, winner, now)
		if err != nil {
			t.Fatal(err)
		}
		if !first.Changed || first.Outcome != M4NextOutcomeApplied || first.Revision != 2 ||
			first.Target == nil || first.Target.Title == nil ||
			*first.Target.Title != "Synthetic Winner Title" ||
			first.Target.Teaser == nil || *first.Target.Teaser != "Synthetic Winner Teaser" {
			t.Fatalf("winner application = %+v", first)
		}

		if _, err := m4NextTestApply(t, store, stale, now); m4TestCode(t, err) != "stale_preview" {
			t.Fatalf("stale apply error = %v", err)
		}
		m4NextTestRequireContent(t, store.DB, campaign, 2,
			"Synthetic Winner Title", "Synthetic Winner Teaser", false, false)
		m4NextTestRequireRevision(t, store.DB, campaign, 2)

		replay, err := m4NextTestApply(t, store, winner, now)
		if err != nil {
			t.Fatal(err)
		}
		if replay.CampaignID != first.CampaignID || replay.PlayedSlotID != first.PlayedSlotID ||
			replay.State != first.State || replay.Revision != first.Revision ||
			replay.Changed != first.Changed || replay.Outcome != first.Outcome ||
			replay.Reason != first.Reason || !m4NextTargetEqual(replay.Target, first.Target) {
			t.Fatalf("exact replay = %+v, want %+v", replay, first)
		}
		m4NextTestRequireContent(t, store.DB, campaign, 2,
			"Synthetic Winner Title", "Synthetic Winner Teaser", false, false)
		m4NextTestRequireRevision(t, store.DB, campaign, 2)
	})
}

func requireEmptyM4NextTestDB(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	checks := []struct {
		table string
		query string
	}{
		{"account", `select count(*) from account where id <> 'fixture-operator'`},
		{"campaign", `select count(*) from campaign`},
		{"cast_member", `select count(*) from cast_member`},
		{"content", `select count(*) from content`},
		{"slot", `select count(*) from slot`},
		{"worker", `select count(*) from worker`},
		{"worker_folder", `select count(*) from worker_folder`},
	}
	for _, check := range checks {
		var count int
		if err := db.QueryRowContext(ctx, check.query).Scan(&count); err != nil {
			t.Fatalf("inspect %s before M4 next content integration test: %v", check.table, err)
		}
		if count != 0 {
			t.Fatalf("refusing M4 next content integration test: %s contains %d unexpected data row(s); use a fresh %s database",
				check.table, count, "synthetic-m4-next-test")
		}
	}
}

func m4NextTestExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("exec %s: %v", query, err)
	}
}

func m4NextTestInsertCampaign(t *testing.T, db *sql.DB, campaignID, gmID, settings string) {
	t.Helper()
	m4NextTestExec(t, db, `
		insert into campaign (id, owner_id, name, revision, status, gm_id, settings)
		values ($1, $2, $3, 1, 'active', $2, $4::jsonb)`,
		campaignID, gmID, "Synthetic "+campaignID, settings)
}

func m4NextTestInsertSlot(t *testing.T, db *sql.DB, campaignID, slotID string, number int, start time.Time, skipped bool) {
	t.Helper()
	m4NextTestExec(t, db, `
		insert into slot (
			campaign_id, id, number, date, start_at, duration_minutes, skipped
		) values ($1, $2, $3, $4::date, $5, 60, $6)`,
		campaignID, slotID, number, start.UTC().Format(dateLayout), start.UTC(), skipped)
}

func m4NextTestInsertContent(t *testing.T, db *sql.DB, campaignID string, number int, title, teaser string, titleManual, teaserManual bool) {
	t.Helper()
	m4NextTestExec(t, db, `
		insert into content (campaign_id, number, title, teaser, title_manual, teaser_manual)
		values ($1, $2, $3, $4, $5, $6)`,
		campaignID, number, title, teaser, titleManual, teaserManual)
}

func m4NextTestPreview(t *testing.T, store *Store, in M4NextContentRequest) M4NextContentPreview {
	t.Helper()
	ctx := context.Background()
	tx, err := store.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	preview, err := M4PreviewNextContent(ctx, tx, in)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("preview next content: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return preview
}

func m4NextTestApply(t *testing.T, store *Store, preview M4NextContentPreview, now time.Time) (M4NextContentApplication, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	application, err := M4ApplyNextContent(ctx, tx, preview, now)
	if err != nil {
		return M4NextContentApplication{}, err
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return application, nil
}

func m4NextTestRequireContent(t *testing.T, db *sql.DB, campaignID string, number int, wantTitle, wantTeaser string, wantTitleManual, wantTeaserManual bool) {
	t.Helper()
	var title, teaser sql.NullString
	var titleManual, teaserManual bool
	err := db.QueryRowContext(context.Background(), `
		select title, teaser, title_manual, teaser_manual
		from content
		where campaign_id = $1 and number = $2`,
		campaignID, number).Scan(&title, &teaser, &titleManual, &teaserManual)
	if errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("content %s/%d missing", campaignID, number)
	}
	if err != nil {
		t.Fatal(err)
	}
	if !title.Valid || title.String != wantTitle || !teaser.Valid || teaser.String != wantTeaser ||
		titleManual != wantTitleManual || teaserManual != wantTeaserManual {
		t.Fatalf("content %s/%d = title:%q teaser:%q titleManual:%v teaserManual:%v, want %q %q %v %v",
			campaignID, number, title.String, teaser.String, titleManual, teaserManual,
			wantTitle, wantTeaser, wantTitleManual, wantTeaserManual)
	}
}

func m4NextTestRequireRevision(t *testing.T, db *sql.DB, campaignID string, want int64) {
	t.Helper()
	var revision int64
	if err := db.QueryRowContext(context.Background(),
		`select revision from campaign where id = $1`, campaignID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if revision != want {
		t.Fatalf("campaign %s revision = %d, want %d", campaignID, revision, want)
	}
}
