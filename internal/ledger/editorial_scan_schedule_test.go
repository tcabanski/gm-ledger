// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"gm-ledger/internal/editorial"
)

func TestManagedScanDueDayClock(t *testing.T) {
	newYork, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		now  time.Time
		loc  *time.Location
		want string
	}{
		{
			name: "UTC before 03:00 stays on previous local day",
			now:  time.Date(2025, time.June, 15, 2, 59, 0, 0, time.UTC),
			loc:  time.UTC,
			want: "2025-06-14",
		},
		{
			name: "UTC at 03:00 advances local day",
			now:  time.Date(2025, time.June, 15, 3, 0, 0, 0, time.UTC),
			loc:  time.UTC,
			want: "2025-06-15",
		},
		{
			name: "spring gap before 03:00 local stays on previous day",
			now:  time.Date(2025, time.March, 9, 6, 59, 0, 0, time.UTC),
			loc:  newYork,
			want: "2025-03-08",
		},
		{
			name: "spring gap at 03:00 local advances day",
			now:  time.Date(2025, time.March, 9, 7, 0, 0, 0, time.UTC),
			loc:  newYork,
			want: "2025-03-09",
		},
		{
			name: "fall repeated 01:30 first pass stays on previous day",
			now:  time.Date(2025, time.November, 2, 5, 30, 0, 0, time.UTC),
			loc:  newYork,
			want: "2025-11-01",
		},
		{
			name: "fall repeated 01:30 second pass stays on previous day",
			now:  time.Date(2025, time.November, 2, 6, 30, 0, 0, time.UTC),
			loc:  newYork,
			want: "2025-11-01",
		},
		{
			name: "fall at 03:00 local advances day once",
			now:  time.Date(2025, time.November, 2, 8, 0, 0, 0, time.UTC),
			loc:  newYork,
			want: "2025-11-02",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := managedScanDueDay(tc.now, tc.loc)
			if got.Format(dateLayout) != tc.want {
				t.Fatalf("due day for %s in %s = %s, want %s",
					tc.now.Format(time.RFC3339), tc.loc, got.Format(dateLayout), tc.want)
			}
		})
	}
}

func TestManagedEditorialScanScheduleIntegration(t *testing.T) {
	if os.Getenv("LEDGER_EDITORIAL_SCAN_TEST") != "1" {
		t.Skip("set LEDGER_EDITORIAL_SCAN_TEST=1 to run synthetic PostgreSQL managed editorial scan integration test")
	}
	const testEnvironment = "synthetic-editorial-scan-test"
	root, environment, role := os.Getenv("LEDGER_SANDBOX"), os.Getenv("LEDGER_ENV"), os.Getenv("LEDGER_DB_USER")
	if root == "" || environment == "" || role == "" {
		t.Fatal("LEDGER_EDITORIAL_SCAN_TEST=1 requires LEDGER_SANDBOX, LEDGER_ENV and LEDGER_DB_USER")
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
	requireEmptyEditorialScanTestDB(t, store.DB)

	const (
		mainCampaign          = "synthetic-scan-schedule-campaign"
		futureCampaign        = "synthetic-scan-schedule-future"
		gmID                  = "920000000000000001"
		playerID              = "920000000000000002"
		mainGuildID           = "820000000000000001"
		mainRecordingChannel  = "820000000000000002"
		futureGuildID         = "820000000000000003"
		futureRecording       = "820000000000000004"
		slotHeld              = "synthetic-scan-slot-held"
		slotOutOfCutoff       = "synthetic-scan-slot-out-of-cutoff"
		slotSkipped           = "synthetic-scan-slot-skipped"
		slotCancelled         = "synthetic-scan-slot-cancelled"
		slotUnnumbered        = "synthetic-scan-slot-unnumbered"
		slotOldest            = "synthetic-scan-slot-oldest"
		slotNewer             = "synthetic-scan-slot-newer"
		slotFuture            = "synthetic-scan-slot-future"
		mainGM                = "synthetic-scan-main-gm"
		mainPlayer            = "synthetic-scan-main-player"
		futureGM              = "synthetic-scan-future-gm"
		futurePlayer          = "synthetic-scan-future-player"
		heldRunID             = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
		heldRunReason         = "uncertain"
		mainPolicyDisabledMsg = "disabled policy tick"
	)
	mainFolderID := digest(testEnvironment + "\nSynthetic Scan Main")
	futureFolderID := digest(testEnvironment + "\nSynthetic Scan Future")
	cutoff := time.Date(2025, time.June, 1, 0, 0, 0, 0, time.UTC)
	now := time.Date(2025, time.June, 15, 12, 0, 0, 0, time.UTC)
	t.Cleanup(func() {
		cleanupEditorialScanFixture(t, store.DB,
			[]string{mainCampaign, futureCampaign}, []string{mainFolderID, futureFolderID}, gmID)
	})

	scanScheduleTestExec(t, store.DB, `
		insert into worker (id, environment, token_hash)
		values ($1, $2, 'synthetic-scan-schedule-worker-token-hash')`,
		campaignWorkerID, environment)
	scanScheduleTestExec(t, store.DB, `
		insert into worker_folder (worker_id, id, label)
		values ($1, $2, 'Synthetic Scan Main'), ($1, $3, 'Synthetic Scan Future')`,
		campaignWorkerID, mainFolderID, futureFolderID)
	scanScheduleTestExec(t, store.DB, `insert into account (id, name) values ($1, 'Synthetic Scan GM')`, gmID)
	insertScanScheduleCampaign(t, store.DB, mainCampaign, gmID, mainFolderID, mainGuildID, mainRecordingChannel)
	insertScanScheduleCampaign(t, store.DB, futureCampaign, gmID, futureFolderID, futureGuildID, futureRecording)
	insertScanScheduleCast(t, store.DB, mainCampaign, mainGM, "Synthetic Scan Main GM", gmID, true)
	insertScanScheduleCast(t, store.DB, mainCampaign, mainPlayer, "Synthetic Scan Main Player", playerID, false)
	insertScanScheduleCast(t, store.DB, futureCampaign, futureGM, "Synthetic Scan Future GM", gmID, true)
	insertScanScheduleCast(t, store.DB, futureCampaign, futurePlayer, "Synthetic Scan Future Player", playerID, false)

	insertScanScheduleSlot(t, store.DB, mainCampaign, slotOutOfCutoff, 3,
		time.Date(2025, time.May, 31, 10, 0, 0, 0, time.UTC), false, false)
	insertScanScheduleSlot(t, store.DB, mainCampaign, slotHeld, 10,
		time.Date(2025, time.June, 5, 10, 0, 0, 0, time.UTC), false, false)
	insertScanScheduleSlot(t, store.DB, mainCampaign, slotSkipped, 4,
		time.Date(2025, time.June, 6, 10, 0, 0, 0, time.UTC), true, false)
	insertScanScheduleSlot(t, store.DB, mainCampaign, slotCancelled, 5,
		time.Date(2025, time.June, 7, 10, 0, 0, 0, time.UTC), false, true)
	insertScanScheduleSlot(t, store.DB, mainCampaign, slotUnnumbered, nil,
		time.Date(2025, time.June, 8, 10, 0, 0, 0, time.UTC), false, false)
	insertScanScheduleSlot(t, store.DB, mainCampaign, slotOldest, 1,
		time.Date(2025, time.June, 10, 10, 0, 0, 0, time.UTC), false, false)
	insertScanScheduleSlot(t, store.DB, mainCampaign, slotNewer, 2,
		time.Date(2025, time.June, 11, 10, 0, 0, 0, time.UTC), false, false)
	insertScanScheduleSlot(t, store.DB, futureCampaign, slotFuture, 1,
		now.Add(24*time.Hour), false, false)

	scanScheduleTestExec(t, store.DB, `
		insert into editorial_run (
			id, campaign_id, slot_id, revision, worker_id, input, status, attempt, reason
		) values ($1, $2, $3, 1, $4, '{}'::jsonb, 'held', 1, $5)`,
		heldRunID, mainCampaign, slotHeld, campaignWorkerID, heldRunReason)
	scanScheduleTestExec(t, store.DB, `
		insert into editorial_scan_policy (campaign_id, cutoff, enabled)
		values ($1, $2, false), ($3, $2, true)`,
		mainCampaign, cutoff, futureCampaign)

	app := App{Store: store, WorkerFolderID: mainFolderID, ManagedEditorial: true}
	futureApp := App{Store: store, WorkerFolderID: futureFolderID, ManagedEditorial: true}

	// Disabled policy is excluded even though the campaign is active and bound
	// to the configured worker folder.
	requireScanScheduleTick(t, app, now, "UTC")
	requireScanScheduleCounts(t, store.DB, mainPolicyDisabledMsg, mainCampaign, 0, 0)
	requireScanScheduleRunCount(t, store.DB, mainPolicyDisabledMsg, mainCampaign, 1)

	// Inactive campaign is excluded even with an enabled policy.
	scanScheduleTestExec(t, store.DB, `update campaign set status = 'paused' where id = $1`, mainCampaign)
	scanScheduleTestExec(t, store.DB, `update editorial_scan_policy set enabled = true where campaign_id = $1`, mainCampaign)
	requireScanScheduleTick(t, app, now, "UTC")
	requireScanScheduleCounts(t, store.DB, "inactive campaign tick", mainCampaign, 0, 0)
	requireScanScheduleRunCount(t, store.DB, "inactive campaign tick", mainCampaign, 1)
	scanScheduleTestExec(t, store.DB, `update campaign set status = 'active' where id = $1`, mainCampaign)

	// Manual-now eligibility uses the same exclusions and picks the oldest
	// eligible slot without creating a local-day marker or admitting a run.
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	nowResult, err := app.enqueueEligibleManagedScan(ctx, tx, mainCampaign, 1, cutoff, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if nowResult.SlotID != slotOldest || !nowResult.Changed || nowResult.View.Status != "queued" {
		t.Fatalf("now eligibility result = %+v, want queued %s", nowResult, slotOldest)
	}
	var nowScanCount, nowDayCount, nowRunCount int
	if err := tx.QueryRowContext(ctx, `select count(*) from editorial_scan where campaign_id = $1`, mainCampaign).Scan(&nowScanCount); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx, `select count(*) from editorial_scan_day where campaign_id = $1`, mainCampaign).Scan(&nowDayCount); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx, `select count(*) from editorial_run where campaign_id = $1`, mainCampaign).Scan(&nowRunCount); err != nil {
		t.Fatal(err)
	}
	var nowSlot, nowState string
	var nowDay sql.NullString
	if err := tx.QueryRowContext(ctx, `
		select slot_id, state, day::text
		from editorial_scan
		where campaign_id = $1`, mainCampaign).Scan(&nowSlot, &nowState, &nowDay); err != nil {
		t.Fatal(err)
	}
	if nowScanCount != 1 || nowDayCount != 0 || nowRunCount != 1 ||
		nowSlot != slotOldest || nowState != "queued" || nowDay.Valid {
		t.Fatalf("now eligibility rows = scans:%d days:%d runs:%d slot:%q state:%q day:%v",
			nowScanCount, nowDayCount, nowRunCount, nowSlot, nowState, nowDay)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	requireScanScheduleCounts(t, store.DB, "now rollback", mainCampaign, 0, 0)
	requireScanScheduleRunCount(t, store.DB, "now rollback", mainCampaign, 1)

	// First daily tick queues the oldest eligible slot and records its day.
	requireScanScheduleTick(t, app, now, "UTC")
	requireScanScheduleCounts(t, store.DB, "first daily tick", mainCampaign, 1, 1)
	requireScanScheduleDays(t, store.DB, mainCampaign, []string{"2025-06-15"})
	requireScanScheduleScan(t, store.DB, mainCampaign, slotOldest, "2025-06-15")
	requireScanScheduleRunCount(t, store.DB, "first daily tick", mainCampaign, 1)

	// A second tick in the same local day does not add another day or scan.
	requireScanScheduleTick(t, app, now.Add(90*time.Minute), "UTC")
	requireScanScheduleCounts(t, store.DB, "same-day daily tick", mainCampaign, 1, 1)
	requireScanScheduleDays(t, store.DB, mainCampaign, []string{"2025-06-15"})
	requireScanScheduleScan(t, store.DB, mainCampaign, slotOldest, "2025-06-15")

	// A missed 03:00 timer is caught up on the next day before 03:00 without
	// marking the next local day early; the regular 03:00 schedule remains.
	catchUpNow := time.Date(2025, time.June, 17, 1, 0, 0, 0, time.UTC)
	requireScanScheduleTick(t, app, catchUpNow, "UTC")
	requireScanScheduleCounts(t, store.DB, "catch-up daily tick", mainCampaign, 2, 1)
	requireScanScheduleDays(t, store.DB, mainCampaign, []string{"2025-06-15", "2025-06-16"})
	requireScanScheduleScan(t, store.DB, mainCampaign, slotOldest, "2025-06-15")
	requireScanScheduleRunCount(t, store.DB, "catch-up daily tick", mainCampaign, 1)

	requireScanScheduleTick(t, app, time.Date(2025, time.June, 17, 3, 0, 0, 0, time.UTC), "UTC")
	requireScanScheduleCounts(t, store.DB, "regular daily tick after catch-up", mainCampaign, 3, 1)
	requireScanScheduleDays(t, store.DB, mainCampaign, []string{"2025-06-15", "2025-06-16", "2025-06-17"})
	requireScanScheduleRunCount(t, store.DB, "regular daily tick after catch-up", mainCampaign, 1)

	// A future-only campaign reaches the daily tick but has no eligible scan.
	requireScanScheduleTick(t, futureApp, now, "UTC")
	requireScanScheduleCounts(t, store.DB, "future-only daily tick", futureCampaign, 1, 0)
	requireScanScheduleDays(t, store.DB, futureCampaign, []string{"2025-06-15"})
	requireScanScheduleRunCount(t, store.DB, "future-only daily tick", futureCampaign, 0)

	var heldRuns int
	if err := store.DB.QueryRowContext(ctx, `
		select count(*) from editorial_run
		where id = $1 and campaign_id = $2 and slot_id = $3
			and status = 'held' and reason = $4`,
		heldRunID, mainCampaign, slotHeld, heldRunReason).Scan(&heldRuns); err != nil {
		t.Fatal(err)
	}
	if heldRuns != 1 {
		t.Fatalf("held fixture run count = %d, want 1", heldRuns)
	}

	loadInput := func(folderIDs []string) (editorial.Input, error) {
		t.Helper()
		tx, err := store.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		return loadEditorialInput(ctx, tx, mainCampaign, slotOldest, folderIDs, environment, true)
	}
	input, err := loadInput(app.workerFolderIDs())
	if err != nil {
		t.Fatalf("load admission input: %v", err)
	}
	if input.Mode != "model" || input.GenerateTeaser == nil || !*input.GenerateTeaser || input.FixedTeaser != "" {
		t.Fatalf("legacy absent generateTeaser default = %+v", input)
	}
	scanScheduleTestExec(t, store.DB, `
		update campaign
		set settings = settings || '{"generateTeaser":false,"fixedTeaser":"  Prepared teaser  "}'::jsonb
		where id = $1`, mainCampaign)
	input, err = loadInput(app.workerFolderIDs())
	if err != nil || input.GenerateTeaser == nil || *input.GenerateTeaser ||
		input.FixedTeaser != "Prepared teaser" {
		t.Fatalf("saved teaser policy admission = %+v, %v", input, err)
	}
	scanScheduleTestExec(t, store.DB, `update campaign set status = 'paused' where id = $1`, mainCampaign)
	if _, err := loadInput(app.workerFolderIDs()); testAPIErrorCode(err) != "state_unavailable" {
		t.Fatalf("inactive campaign admission error = %v", err)
	}
	scanScheduleTestExec(t, store.DB, `update campaign set status = 'active' where id = $1`, mainCampaign)
	if _, err := loadInput([]string{}); testAPIErrorCode(err) != "invalid_folder" {
		t.Fatalf("unapproved folder admission error = %v", err)
	}
	scanScheduleTestExec(t, store.DB, `
		update cast_member set retired_at = now()
		where campaign_id = $1 and id = $2`, mainCampaign, mainPlayer)
	if _, err := loadInput(app.workerFolderIDs()); testAPIErrorCode(err) != "state_unavailable" {
		t.Fatalf("retired full cast admission error = %v", err)
	}
}

func requireEmptyEditorialScanTestDB(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	checks := []struct {
		table string
		query string
	}{
		{"account", `select count(*) from account where id <> 'fixture-operator'`},
		{"acting_audit", `select count(*) from acting_audit`},
		{"api_key", `select count(*) from api_key`},
		{"attendance", `select count(*) from attendance`},
		{"audit", `select count(*) from audit`},
		{"campaign", `select count(*) from campaign`},
		{"cast_member", `select count(*) from cast_member`},
		{"claim_receipt", `select count(*) from claim_receipt`},
		{"content", `select count(*) from content`},
		{"discord_guild", `select count(*) from discord_guild`},
		{"discord_interaction_receipt", `select count(*) from discord_interaction_receipt`},
		{"discord_preference", `select count(*) from discord_preference`},
		{"editorial_recording", `select count(*) from editorial_recording`},
		{"editorial_run", `select count(*) from editorial_run`},
		{"editorial_scan", `select count(*) from editorial_scan`},
		{"editorial_scan_day", `select count(*) from editorial_scan_day`},
		{"editorial_scan_policy", `select count(*) from editorial_scan_policy`},
		{"job", `select count(*) from job`},
		{"job_event", `select count(*) from job_event`},
		{"login_session", `select count(*) from login_session`},
		{"notification_delivery", `select count(*) from notification_delivery`},
		{"notification_intent", `select count(*) from notification_intent`},
		{"notification_job", `select count(*) from notification_job`},
		{"notification_redaction_target", `select count(*) from notification_redaction_target`},
		{"oauth_state", `select count(*) from oauth_state`},
		{"operator_grant", `select count(*) from operator_grant where account_id <> 'fixture-operator'`},
		{"recurrence_rule", `select count(*) from recurrence_rule`},
		{"slot", `select count(*) from slot`},
		{"worker", `select count(*) from worker`},
		{"worker_folder", `select count(*) from worker_folder`},
	}
	for _, check := range checks {
		var count int
		if err := db.QueryRowContext(ctx, check.query).Scan(&count); err != nil {
			t.Fatalf("inspect %s before editorial scan integration test: %v", check.table, err)
		}
		if count != 0 {
			t.Fatalf("refusing editorial scan integration test: %s contains %d unexpected data row(s); use a fresh %s database",
				check.table, count, "synthetic-editorial-scan-test")
		}
	}
}

func scanScheduleTestExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("exec %s: %v", query, err)
	}
}

func insertScanScheduleCampaign(t *testing.T, db *sql.DB, campaignID, gmID, folderID, guildID, recordingChannelID string) {
	t.Helper()
	settings := fmt.Sprintf(`{"mode":"full","guildId":%q,"recordingChannelId":%q,"timezone":"UTC"}`,
		guildID, recordingChannelID)
	scanScheduleTestExec(t, db, `
		insert into campaign (
			id, owner_id, name, revision, status, gm_id, worker_id, folder_id, settings
		) values ($1, $2, $3, 1, 'active', $2, $4, $5, $6::jsonb)`,
		campaignID, gmID, "Synthetic "+campaignID, campaignWorkerID, folderID, settings)
}

func insertScanScheduleCast(t *testing.T, db *sql.DB, campaignID, castID, character, discordID string, isGM bool) {
	t.Helper()
	scanScheduleTestExec(t, db, `
		insert into cast_member (campaign_id, id, character, discord_id, is_gm)
		values ($1, $2, $3, $4, $5)`,
		campaignID, castID, character, discordID, isGM)
}

func insertScanScheduleSlot(t *testing.T, db *sql.DB, campaignID, slotID string, number any, start time.Time, skipped, cancelled bool) {
	t.Helper()
	scanScheduleTestExec(t, db, `
		insert into slot (
			campaign_id, id, number, date, start_at, duration_minutes, skipped, cancelled
		) values ($1, $2, $3, $4::date, $5, 60, $6, $7)`,
		campaignID, slotID, number, start.UTC().Format(dateLayout), start.UTC(), skipped, cancelled)
}

func requireScanScheduleTick(t *testing.T, app App, now time.Time, zone any) {
	t.Helper()
	if err := app.RunManagedEditorialScanTick(context.Background(), now, zone); err != nil {
		t.Fatalf("managed editorial scan tick at %s: %v", now.Format(time.RFC3339), err)
	}
}

func requireScanScheduleCounts(t *testing.T, db *sql.DB, label, campaignID string, wantDays, wantScans int) {
	t.Helper()
	ctx := context.Background()
	var days, scans int
	if err := db.QueryRowContext(ctx,
		`select count(*) from editorial_scan_day where campaign_id = $1`, campaignID).Scan(&days); err != nil {
		t.Fatalf("%s: editorial_scan_day count: %v", label, err)
	}
	if err := db.QueryRowContext(ctx,
		`select count(*) from editorial_scan where campaign_id = $1`, campaignID).Scan(&scans); err != nil {
		t.Fatalf("%s: editorial_scan count: %v", label, err)
	}
	if days != wantDays || scans != wantScans {
		t.Fatalf("%s: day rows = %d, scan rows = %d, want %d and %d",
			label, days, scans, wantDays, wantScans)
	}
}

func requireScanScheduleDays(t *testing.T, db *sql.DB, campaignID string, want []string) {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), `
		select day::text from editorial_scan_day
		where campaign_id = $1
		order by day`, campaignID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var day string
		if err := rows.Scan(&day); err != nil {
			t.Fatal(err)
		}
		got = append(got, day)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("editorial_scan_day rows = %v, want %v", got, want)
	}
}

func requireScanScheduleScan(t *testing.T, db *sql.DB, campaignID, wantSlot, wantDay string) {
	t.Helper()
	var slot, state string
	var day sql.NullString
	if err := db.QueryRowContext(context.Background(), `
		select slot_id, state, day::text
		from editorial_scan
		where campaign_id = $1`, campaignID).Scan(&slot, &state, &day); err != nil {
		t.Fatal(err)
	}
	if slot != wantSlot || state != "queued" || !day.Valid || day.String != wantDay {
		t.Fatalf("editorial_scan = slot:%q state:%q day:%v, want slot:%q state:queued day:%q",
			slot, state, day, wantSlot, wantDay)
	}
}

func requireScanScheduleRunCount(t *testing.T, db *sql.DB, label, campaignID string, want int) {
	t.Helper()
	var count int
	if err := db.QueryRowContext(context.Background(),
		`select count(*) from editorial_run where campaign_id = $1`, campaignID).Scan(&count); err != nil {
		t.Fatalf("%s: editorial_run count: %v", label, err)
	}
	if count != want {
		t.Fatalf("%s: editorial_run rows = %d, want %d", label, count, want)
	}
}

func cleanupEditorialScanFixture(t *testing.T, db *sql.DB, campaignIDs, folderIDs []string, accountID string) {
	ctx := context.Background()
	for _, campaignID := range campaignIDs {
		for _, query := range []string{
			`delete from editorial_recording where campaign_id = $1`,
			`delete from editorial_scan_day where campaign_id = $1`,
			`delete from editorial_scan where campaign_id = $1`,
			`delete from editorial_run where campaign_id = $1`,
			`delete from editorial_scan_policy where campaign_id = $1`,
			`delete from slot where campaign_id = $1`,
			`delete from cast_member where campaign_id = $1`,
			`delete from campaign where id = $1`,
		} {
			if _, err := db.ExecContext(ctx, query, campaignID); err != nil {
				t.Errorf("cleanup editorial scan fixture %s: %v", campaignID, err)
			}
		}
	}
	for _, folderID := range folderIDs {
		if _, err := db.ExecContext(ctx,
			`delete from worker_folder where worker_id = $1 and id = $2`,
			campaignWorkerID, folderID); err != nil {
			t.Errorf("cleanup editorial scan folder %s: %v", folderID, err)
		}
	}
	if _, err := db.ExecContext(ctx, `delete from worker where id = $1`, campaignWorkerID); err != nil {
		t.Errorf("cleanup editorial scan worker: %v", err)
	}
	if _, err := db.ExecContext(ctx, `delete from account where id = $1`, accountID); err != nil {
		t.Errorf("cleanup editorial scan account: %v", err)
	}
}
