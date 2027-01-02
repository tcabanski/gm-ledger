// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"gm-ledger/internal/editorial"
)

const (
	managedScanTimezoneEnv     = "LEDGER_EDITORIAL_SCAN_TZ"
	managedScanDefaultTimezone = "UTC"
	managedScanLocalTime       = "03:00"
	managedScanHour            = 3
)

type managedScanPolicy struct {
	exists  bool
	enabled bool
	cutoff  time.Time
}

type managedScanPolicyView struct {
	Enabled   bool       `json:"enabled"`
	Cutoff    *time.Time `json:"cutoff"`
	Timezone  string     `json:"timezone"`
	LocalTime string     `json:"localTime"`
	Revision  int64      `json:"revision"`
}

type managedScanPolicyInput struct {
	Enabled *bool   `json:"enabled"`
	Cutoff  *string `json:"cutoff"`
}

type managedScanRunView struct {
	Status     string                         `json:"status"`
	SlotID     string                         `json:"slotId,omitempty"`
	Candidates []editorial.RecordingCandidate `json:"candidates,omitempty"`
	Reason     string                         `json:"reason,omitempty"`
}

type managedScanRunResult struct {
	SlotID  string
	View    managedScanView
	Changed bool
}

func (r managedScanRunResult) response() managedScanRunView {
	status := r.View.Status
	if status == "" {
		status = "none"
	}
	return managedScanRunView{
		Status:     status,
		SlotID:     r.SlotID,
		Candidates: r.View.Candidates,
		Reason:     r.View.Reason,
	}
}

func (a App) mountManagedScanSchedule(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/campaigns/{id}/editorial/scan-policy", a.getManagedScanPolicy)
	mux.HandleFunc("PUT /api/campaigns/{id}/editorial/scan-policy", a.putManagedScanPolicy)
	mux.HandleFunc("POST /api/campaigns/{id}/editorial/scan-policy/run", a.runManagedScanNow)
}

func managedScanTimezone() string {
	if zone := os.Getenv(managedScanTimezoneEnv); zone != "" {
		return zone
	}
	return managedScanDefaultTimezone
}

func managedScanLocation(zone string) (*time.Location, error) {
	if zone == "" {
		zone = managedScanTimezone()
	}
	return loadZone(zone)
}

// managedScanDueDay returns the most recent eligible local calendar day. The
// wall-clock gate implements the default 03:00 local scan, including spring
// gaps (the next valid wall time has hour >= 3) and repeated fall hours (one
// key per local day).
func managedScanDueDay(now time.Time, loc *time.Location) time.Time {
	local := now.In(loc)
	day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	if local.Hour() < managedScanHour {
		day = day.AddDate(0, 0, -1)
	}
	return day
}

func loadManagedScanPolicy(ctx context.Context, tx *sql.Tx, campaignID string) (managedScanPolicy, error) {
	var policy managedScanPolicy
	var cutoff time.Time
	err := tx.QueryRowContext(ctx, `
		select cutoff, enabled
		from editorial_scan_policy
		where campaign_id = $1`, campaignID).Scan(&cutoff, &policy.enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return policy, nil
	}
	if err != nil {
		return managedScanPolicy{}, err
	}
	policy.exists = true
	policy.cutoff = cutoff.UTC()
	return policy, nil
}

func managedScanPolicyViewFor(policy managedScanPolicy, revision int64) managedScanPolicyView {
	view := managedScanPolicyView{
		Enabled:   policy.enabled,
		Timezone:  managedScanTimezone(),
		LocalTime: managedScanLocalTime,
		Revision:  revision,
	}
	if policy.exists {
		cutoff := policy.cutoff.UTC()
		view.Cutoff = &cutoff
	}
	return view
}

func parseManagedScanCutoff(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, false
	}
	_, offset := parsed.Zone()
	if offset != 0 {
		return time.Time{}, false
	}
	return parsed.UTC(), true
}

func (a App) getManagedScanPolicy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := a.liveRole(w, r, false)
	if !ok {
		return
	}
	if !requireEditorialOperator(w, actor) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	current, err := lockScheduleCampaign(ctx, tx, r.PathValue("id"), actor, scheduleModeWrite)
	if err != nil {
		failSchedule(w, err)
		return
	}
	policy, err := loadManagedScanPolicy(ctx, tx, current.ID)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, managedScanPolicyViewFor(policy, current.Revision))
}

func (a App) putManagedScanPolicy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if !requireEditorialOperator(w, actor) {
		return
	}
	var in managedScanPolicyInput
	if err := readJSON(w, r, &in); err != nil || in.Enabled == nil || in.Cutoff == nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	cutoff, ok := parseManagedScanCutoff(*in.Cutoff)
	if !ok {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	current, err := lockScheduleCampaign(ctx, tx, r.PathValue("id"), actor, scheduleModeWrite)
	if err != nil {
		failSchedule(w, err)
		return
	}
	expected, ok := ifMatchRevision(r)
	if !ok {
		fail(w, http.StatusUnprocessableEntity, "invalid_if_match")
		return
	}
	if expected != current.Revision {
		fail(w, http.StatusConflict, "stale_revision")
		return
	}

	if _, err := tx.ExecContext(ctx, `
		insert into editorial_scan_policy (campaign_id, cutoff, enabled, updated_at)
		values ($1, $2, $3, now())
		on conflict (campaign_id) do update
		set cutoff = excluded.cutoff, enabled = excluded.enabled, updated_at = now()`,
		current.ID, cutoff, *in.Enabled,
	); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	revision := current.Revision + 1
	if _, err := tx.ExecContext(ctx, `
		update campaign set revision = $1 where id = $2`,
		revision, current.ID,
	); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	policy := managedScanPolicy{exists: true, enabled: *in.Enabled, cutoff: cutoff}
	send(w, http.StatusOK, managedScanPolicyViewFor(policy, revision))
}

func (a App) runManagedScanNow(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if !requireEditorialOperator(w, actor) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	current, err := lockScheduleCampaign(ctx, tx, r.PathValue("id"), actor, scheduleModeWrite)
	if err != nil {
		failSchedule(w, err)
		return
	}
	expected, ok := ifMatchRevision(r)
	if !ok {
		fail(w, http.StatusUnprocessableEntity, "invalid_if_match")
		return
	}
	if expected != current.Revision {
		fail(w, http.StatusConflict, "stale_revision")
		return
	}
	if !requireEmptyBody(w, r) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	policy, err := loadManagedScanPolicy(ctx, tx, current.ID)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if !policy.exists {
		failSchedule(w, editorialUnavailable())
		return
	}

	result, err := a.enqueueEligibleManagedScan(ctx, tx, current.ID, current.Revision, policy.cutoff, time.Now().UTC(), nil)
	if err != nil {
		failSchedule(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, result.response())
}

func (a App) enqueueEligibleManagedScan(ctx context.Context, tx *sql.Tx, campaignID string, revision int64, cutoff, now time.Time, day *time.Time) (managedScanRunResult, error) {
	var status, mode, workerID, folderID string
	err := tx.QueryRowContext(ctx, `
		select status, coalesce(settings->>'mode', ''),
			coalesce(worker_id, ''), coalesce(folder_id, '')
		from campaign
		where id = $1`, campaignID,
	).Scan(&status, &mode, &workerID, &folderID)
	if errors.Is(err, sql.ErrNoRows) {
		return managedScanRunResult{}, nil
	}
	if err != nil {
		return managedScanRunResult{}, err
	}
	if status != "active" || mode != "full" || !a.hasWorkerFolder() ||
		workerID != campaignWorkerID || !a.workerFolderAllowed(folderID) {
		return managedScanRunResult{}, nil
	}
	granted, err := editorialFolderGranted(ctx, tx, campaignWorkerID, folderID, a.Store.Environment)
	if err != nil {
		return managedScanRunResult{}, err
	}
	if !granted {
		return managedScanRunResult{}, nil
	}

	var slotID string
	err = tx.QueryRowContext(ctx, `
		select s.id
		from slot s
		where s.campaign_id = $1
			and s.number is not null
			and not s.skipped
			and not s.cancelled
			and s.start_at > $2
			and s.start_at + s.duration_minutes * interval '1 minute' < $3
			and not exists (
				select 1 from editorial_run r
				where r.campaign_id = s.campaign_id and r.slot_id = s.id
			)
		order by s.start_at, s.number, s.id
		limit 1`, campaignID, cutoff.UTC(), now.UTC(),
	).Scan(&slotID)
	if errors.Is(err, sql.ErrNoRows) {
		return managedScanRunResult{}, nil
	}
	if err != nil {
		return managedScanRunResult{}, err
	}
	if _, err := loadEditorialInput(ctx, tx, campaignID, slotID, a.workerFolderIDs(), a.Store.Environment, true); err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			return managedScanRunResult{}, nil
		}
		return managedScanRunResult{}, err
	}

	var state string
	var results sql.NullString
	err = tx.QueryRowContext(ctx, `
		select state, results::text
		from editorial_scan
		where campaign_id = $1 and slot_id = $2 and revision = $3
		for update`, campaignID, slotID, revision,
	).Scan(&state, &results)
	if errors.Is(err, sql.ErrNoRows) {
		if err := enqueueManagedScan(ctx, tx, campaignID, slotID, campaignWorkerID, revision, day); err != nil {
			return managedScanRunResult{}, err
		}
		return managedScanRunResult{
			SlotID:  slotID,
			View:    managedScanView{Status: "queued"},
			Changed: true,
		}, nil
	}
	if err != nil {
		return managedScanRunResult{}, err
	}
	if state == "ready" {
		if !results.Valid {
			return managedScanRunResult{}, errors.New("invalid managed scan result")
		}
		result, err := decodeManagedScanResult(results.String)
		if err != nil {
			return managedScanRunResult{}, err
		}
		if len(result.Candidates) == 0 {
			if day != nil {
				_, err = tx.ExecContext(ctx, `
					update editorial_scan
					set state = 'queued', results = null, deadline = null, day = $4::date
					where campaign_id = $1 and slot_id = $2 and revision = $3
						and state = 'ready'`,
					campaignID, slotID, revision, day.Format(dateLayout),
				)
			} else {
				_, err = tx.ExecContext(ctx, `
					update editorial_scan
					set state = 'queued', results = null, deadline = null
					where campaign_id = $1 and slot_id = $2 and revision = $3
						and state = 'ready'`,
					campaignID, slotID, revision,
				)
			}
			if err != nil {
				return managedScanRunResult{}, err
			}
			return managedScanRunResult{
				SlotID:  slotID,
				View:    managedScanView{Status: "queued"},
				Changed: true,
			}, nil
		}
		return managedScanRunResult{
			SlotID: slotID,
			View: managedScanView{
				Status:     "ready",
				Candidates: result.Candidates,
				Reason:     result.Reason,
			},
		}, nil
	}
	return managedScanRunResult{
		SlotID: slotID,
		View:   managedScanView{Status: state},
	}, nil
}

// RunManagedEditorialScanTick processes the most recent eligible local scan
// day for enabled policies. Each campaign/day marker is durable and committed
// in the same transaction as any scan enqueue or empty-result refresh.
func (a App) RunManagedEditorialScanTick(ctx context.Context, now time.Time, zone any) error {
	if !a.ManagedEditorial {
		return nil
	}
	if a.Store == nil || a.Store.DB == nil {
		return errors.New("managed editorial scan tick: store is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	var loc *time.Location
	var err error
	switch value := zone.(type) {
	case nil:
		loc, err = managedScanLocation("")
	case string:
		loc, err = managedScanLocation(value)
	case *time.Location:
		if value == nil {
			loc, err = managedScanLocation("")
		} else {
			loc = value
		}
	default:
		return fmt.Errorf("managed editorial scan tick: invalid timezone")
	}
	if err != nil {
		return fmt.Errorf("managed editorial scan tick: %w", err)
	}
	day := managedScanDueDay(now, loc)
	dayText := day.Format(dateLayout)
	local := now.In(loc)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	todayText := today.Format(dateLayout)

	listCtx, cancelList := context.WithTimeout(ctx, operationTimeout)
	rows, err := a.Store.DB.QueryContext(listCtx, `
		select p.campaign_id
		from editorial_scan_policy p
		join campaign c on c.id = p.campaign_id
		where p.enabled and c.status = 'active'
		order by p.campaign_id`)
	if err != nil {
		cancelList()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("managed editorial scan tick: list campaigns: %w", err)
	}
	campaignIDs := make([]string, 0)
	for rows.Next() {
		var campaignID string
		if err := rows.Scan(&campaignID); err != nil {
			_ = rows.Close()
			cancelList()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("managed editorial scan tick: list campaigns: %w", err)
		}
		campaignIDs = append(campaignIDs, campaignID)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		cancelList()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("managed editorial scan tick: list campaigns: %w", err)
	}
	_ = rows.Close()
	cancelList()

	var errs []error
	for _, campaignID := range campaignIDs {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(errs, err)...)
		}
		if err := a.runManagedScanTickCampaign(ctx, campaignID, now, day, dayText, todayText); err != nil {
			errs = append(errs, fmt.Errorf("managed editorial scan campaign %s: %w", campaignID, err))
			if ctx.Err() != nil {
				return errors.Join(append(errs, ctx.Err())...)
			}
		}
	}
	return errors.Join(errs...)
}

func (a App) runManagedScanTickCampaign(ctx context.Context, campaignID string, now, day time.Time, dayText, todayText string) error {
	txCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(txCtx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	revision, workerID, folderID, err := lockEditorialCampaign(txCtx, tx, campaignID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var status, mode string
	err = tx.QueryRowContext(txCtx, `
		select status, coalesce(settings->>'mode', '')
		from campaign where id = $1`, campaignID,
	).Scan(&status, &mode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if status != "active" || mode != "full" ||
		!a.hasWorkerFolder() || workerID != campaignWorkerID || !a.workerFolderAllowed(folderID) {
		return nil
	}
	granted, err := editorialFolderGranted(txCtx, tx, campaignWorkerID, folderID, a.Store.Environment)
	if err != nil {
		return err
	}
	if !granted {
		return nil
	}
	policy, err := loadManagedScanPolicy(txCtx, tx, campaignID)
	if err != nil {
		return err
	}
	if !policy.exists || !policy.enabled {
		return nil
	}
	if dayText != todayText {
		var todayDone bool
		err = tx.QueryRowContext(txCtx, `
			select exists (
				select 1 from editorial_scan_day
				where campaign_id = $1 and day = $2::date
			)`, campaignID, todayText).Scan(&todayDone)
		if err != nil {
			return err
		}
		if todayDone {
			return nil
		}
	}

	result, err := tx.ExecContext(txCtx, `
		insert into editorial_scan_day (campaign_id, day)
		values ($1, $2::date)
		on conflict (campaign_id, day) do nothing`, campaignID, dayText)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return nil
	}
	if _, err := a.enqueueEligibleManagedScan(txCtx, tx, campaignID, revision, policy.cutoff, now, &day); err != nil {
		return err
	}
	return tx.Commit()
}
