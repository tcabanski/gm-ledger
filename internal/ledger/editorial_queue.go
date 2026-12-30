// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"gm-ledger/internal/editorial"
)

const (
	editorialLeaseSeconds = 30
	editorialMaxCast      = 64
)

type editorialStatusView struct {
	ID     string `json:"id,omitempty"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

func (a App) mountEditorialQueue(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/campaigns/{id}/slots/{slot}/editorial", a.getEditorial)
	mux.HandleFunc("POST /api/campaigns/{id}/slots/{slot}/editorial", a.enqueueEditorial)
	mux.HandleFunc("POST /api/worker/v1/editorial/claim", a.claimEditorial)
	mux.HandleFunc("POST /api/worker/v1/editorial/", a.dispatchEditorialWorker)
}

func (a App) dispatchEditorialWorker(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/worker/v1/editorial/")
	parts := strings.Split(rest, "/")
	if len(parts) == 2 && parts[0] != "" && parts[1] == "settle" {
		r.SetPathValue("run", parts[0])
		a.settleEditorialRun(w, r)
		return
	}
	fail(w, http.StatusNotFound, "not_found")
}

func editorialUnavailable() error {
	return &apiError{status: http.StatusConflict, code: "state_unavailable"}
}

func editorialInvalidFolder() error {
	return &apiError{status: http.StatusUnprocessableEntity, code: "invalid_folder"}
}

func loadEditorialView(ctx context.Context, tx *sql.Tx, campaignID, slotID string) (editorialStatusView, error) {
	var view editorialStatusView
	var reason sql.NullString
	var expiredRunning, staleQueued bool
	err := tx.QueryRowContext(ctx, `
		select r.id, r.status, r.reason,
			(r.status = 'running' and (r.deadline is null or r.deadline <= clock_timestamp())),
			(r.status = 'queued' and r.revision <> c.revision)
		from editorial_run r
		join campaign c on c.id = r.campaign_id
		where r.campaign_id = $1 and r.slot_id = $2`,
		campaignID, slotID,
	).Scan(&view.ID, &view.Status, &reason, &expiredRunning, &staleQueued)
	if errors.Is(err, sql.ErrNoRows) {
		return editorialStatusView{Status: "none"}, nil
	}
	if err != nil {
		return editorialStatusView{}, err
	}
	if reason.Valid {
		view.Reason = reason.String
	}
	if view.Status == "running" && expiredRunning {
		view.Status = "held"
		view.Reason = "uncertain"
	} else if view.Status == "queued" && staleQueued {
		view.Status = "held"
		view.Reason = "state_unavailable"
	}
	return view, nil
}

func (a App) getEditorial(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, false)
	if !ok {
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

	campaignID := r.PathValue("id")
	if _, err := lockScheduleCampaign(ctx, tx, campaignID, actor, scheduleModeWrite); err != nil {
		failSchedule(w, err)
		return
	}
	view, err := loadEditorialView(ctx, tx, campaignID, r.PathValue("slot"))
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, view)
}

func editorialFolderGranted(ctx context.Context, tx *sql.Tx, workerID, folderID, environment string) (bool, error) {
	if workerID == "" || folderID == "" {
		return false, nil
	}
	var granted bool
	err := tx.QueryRowContext(ctx, `
		select exists (
			select 1
			from worker_folder f
			join worker w on w.id = f.worker_id
			where f.worker_id = $1 and f.id = $2 and w.environment = $3
		)`, workerID, folderID, environment).Scan(&granted)
	return granted, err
}

func editorialCastNumericID(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

func loadEditorialInput(ctx context.Context, tx *sql.Tx, campaignID, slotID, workerFolderID, environment string) (editorial.Input, error) {
	var workerID, folderID, gmID, mode, rawGuildID, rawRecordingChannelID string
	err := tx.QueryRowContext(ctx, `
		select coalesce(worker_id, ''), coalesce(folder_id, ''),
			coalesce(gm_id, ''), coalesce(settings->>'mode', ''),
			coalesce(settings->>'guildId', ''),
			coalesce(settings->>'recordingChannelId', '')
		from campaign
		where id = $1`, campaignID,
	).Scan(&workerID, &folderID, &gmID, &mode, &rawGuildID, &rawRecordingChannelID)
	if err != nil {
		return editorial.Input{}, err
	}

	if workerFolderID == "" || workerID != campaignWorkerID || folderID != workerFolderID {
		return editorial.Input{}, editorialInvalidFolder()
	}
	granted, err := editorialFolderGranted(ctx, tx, campaignWorkerID, folderID, environment)
	if err != nil {
		return editorial.Input{}, err
	}
	if !granted {
		return editorial.Input{}, editorialInvalidFolder()
	}

	guildID := strings.TrimSpace(rawGuildID)
	recordingChannelID := strings.TrimSpace(rawRecordingChannelID)
	if mode != "full" ||
		guildID == "" || !validScheduleDiscordRoute(guildID) ||
		recordingChannelID == "" || !validScheduleDiscordRoute(recordingChannelID) {
		return editorial.Input{}, editorialUnavailable()
	}
	if gmID == "" {
		return editorial.Input{}, editorialUnavailable()
	}

	var start time.Time
	var duration int
	err = tx.QueryRowContext(ctx, `
		select start_at, duration_minutes
		from slot
		where campaign_id = $1 and id = $2
			and number is not null
			and not skipped
			and not cancelled
			and start_at + duration_minutes * interval '1 minute' < clock_timestamp()`,
		campaignID, slotID,
	).Scan(&start, &duration)
	if errors.Is(err, sql.ErrNoRows) {
		return editorial.Input{}, calendarConflict()
	}
	if err != nil {
		return editorial.Input{}, err
	}

	rows, err := tx.QueryContext(ctx, `
		select character, discord_id, is_gm
		from cast_member
		where campaign_id = $1 and retired_at is null
		order by lower(character), id`, campaignID,
	)
	if err != nil {
		return editorial.Input{}, err
	}
	defer rows.Close()

	var gmRows, gmMatches int
	var gmMember editorial.CastMember
	players := make([]editorial.CastMember, 0)
	for rows.Next() {
		var character string
		var discordID sql.NullString
		var isGM bool
		if err := rows.Scan(&character, &discordID, &isGM); err != nil {
			return editorial.Input{}, err
		}
		if !discordID.Valid || !editorialCastNumericID(discordID.String) {
			return editorial.Input{}, editorialUnavailable()
		}
		if isGM {
			gmRows++
			if discordID.String == gmID {
				gmMatches++
				gmMember = editorial.CastMember{
					Character: character,
					DiscordID: discordID.String,
					IsGM:      true,
				}
			}
			continue
		}
		players = append(players, editorial.CastMember{
			Character: character,
			DiscordID: discordID.String,
			IsGM:      false,
		})
	}
	if err := rows.Err(); err != nil {
		return editorial.Input{}, err
	}
	if gmRows != 1 || gmMatches != 1 || len(players) == 0 || len(players)+1 > editorialMaxCast {
		return editorial.Input{}, editorialUnavailable()
	}

	cast := make([]editorial.CastMember, 0, 1+len(players))
	cast = append(cast, gmMember)
	cast = append(cast, players...)
	return editorial.Input{
		GMID:               gmID,
		GuildID:            guildID,
		RecordingChannelID: recordingChannelID,
		Start:              start.UTC(),
		DurationMinutes:    duration,
		Cast:               cast,
	}, nil
}

func (a App) enqueueEditorial(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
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

	campaignID := r.PathValue("id")
	slotID := r.PathValue("slot")
	current, err := lockScheduleCampaign(ctx, tx, campaignID, actor, scheduleModeWrite)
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

	var existingID string
	var existingRevision int64
	err = tx.QueryRowContext(ctx, `
		select id, revision
		from editorial_run
		where campaign_id = $1 and slot_id = $2
		for update`, campaignID, slotID,
	).Scan(&existingID, &existingRevision)
	if err == nil {
		if existingRevision != current.Revision {
			fail(w, http.StatusConflict, "stale_revision")
			return
		}
		view, err := loadEditorialView(ctx, tx, campaignID, slotID)
		if err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if err := tx.Commit(); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		send(w, http.StatusOK, view)
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	input, err := loadEditorialInput(ctx, tx, campaignID, slotID, a.WorkerFolderID, a.Store.Environment)
	if err != nil {
		failSchedule(w, err)
		return
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	runID := id()
	if _, err := tx.ExecContext(ctx, `
		insert into editorial_run (id, campaign_id, slot_id, revision, worker_id, input)
		values ($1, $2, $3, $4, $5, $6::jsonb)`,
		runID, campaignID, slotID, current.Revision, campaignWorkerID, string(encoded),
	); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := recordScheduleAudit(ctx, tx, campaignID, actor, "editorial.requested"); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	view, err := loadEditorialView(ctx, tx, campaignID, slotID)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusCreated, view)
}

func lockEditorialCampaign(ctx context.Context, tx *sql.Tx, campaignID string) (int64, string, string, error) {
	var revision int64
	var workerID, folderID sql.NullString
	err := tx.QueryRowContext(ctx, `
		select revision, worker_id, folder_id
		from campaign
		where id = $1
		for update`, campaignID,
	).Scan(&revision, &workerID, &folderID)
	return revision, workerID.String, folderID.String, err
}

func editorialExpireRuns(ctx context.Context, tx *sql.Tx) error {
	for {
		var runID, campaignID string
		err := tx.QueryRowContext(ctx, `
			select id, campaign_id
			from editorial_run
			where worker_id = $1 and status = 'running'
				and (deadline is null or deadline <= clock_timestamp())
			order by created_at, id
			limit 1`, campaignWorkerID,
		).Scan(&runID, &campaignID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, _, _, err := lockEditorialCampaign(ctx, tx, campaignID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return err
		}
		var status, workerID string
		var expired bool
		err = tx.QueryRowContext(ctx, `
			select status, worker_id,
				(deadline is null or deadline <= clock_timestamp())
			from editorial_run
			where id = $1 and campaign_id = $2
			for update`, runID, campaignID,
		).Scan(&status, &workerID, &expired)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if status == "running" && workerID == campaignWorkerID && expired {
			if _, err := tx.ExecContext(ctx, `
				update editorial_run
				set status = 'held', deadline = null, reason = 'uncertain'
				where id = $1 and worker_id = $2 and status = 'running'
					and (deadline is null or deadline <= clock_timestamp())`,
				runID, campaignWorkerID,
			); err != nil {
				return err
			}
		}
	}
}

func editorialHoldStaleQueued(ctx context.Context, tx *sql.Tx) error {
	for {
		var runID, campaignID string
		err := tx.QueryRowContext(ctx, `
			select r.id, r.campaign_id
			from editorial_run r
			join campaign c on c.id = r.campaign_id
			where r.worker_id = $1 and r.status = 'queued'
				and r.revision <> c.revision
			order by r.created_at, r.id
			limit 1`, campaignWorkerID,
		).Scan(&runID, &campaignID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		revision, _, _, err := lockEditorialCampaign(ctx, tx, campaignID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		var status, workerID string
		var runRevision int64
		err = tx.QueryRowContext(ctx, `
			select status, worker_id, revision
			from editorial_run
			where id = $1 and campaign_id = $2
			for update`, runID, campaignID,
		).Scan(&status, &workerID, &runRevision)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if status == "queued" && workerID == campaignWorkerID && runRevision != revision {
			if _, err := tx.ExecContext(ctx, `
				update editorial_run
				set status = 'held', attempt = attempt + 1,
					deadline = null, reason = 'state_unavailable'
				where id = $1 and status = 'queued' and revision <> $2`,
				runID, revision,
			); err != nil {
				return err
			}
		}
	}
}

func editorialClaimQueued(ctx context.Context, tx *sql.Tx, environment, folderID string) (*editorial.Claim, error) {
	if folderID == "" {
		return nil, nil
	}
	for {
		var runID, campaignID string
		err := tx.QueryRowContext(ctx, `
			select r.id, r.campaign_id
			from editorial_run r
			join campaign c on c.id = r.campaign_id
			join worker w on w.id = c.worker_id
			where r.worker_id = $1 and r.status = 'queued'
				and c.worker_id = $1 and c.folder_id = $2
				and w.environment = $3 and r.revision = c.revision
				and exists (
					select 1 from worker_folder f
					where f.worker_id = c.worker_id and f.id = c.folder_id
				)
			order by r.created_at, r.id
			limit 1`, campaignWorkerID, folderID, environment,
		).Scan(&runID, &campaignID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		revision, campaignWorker, campaignFolder, err := lockEditorialCampaign(ctx, tx, campaignID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var status, workerID, input string
		var runRevision int64
		err = tx.QueryRowContext(ctx, `
			select status, worker_id, revision, input::text
			from editorial_run
			where id = $1 and campaign_id = $2
			for update`, runID, campaignID,
		).Scan(&status, &workerID, &runRevision, &input)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if status != "queued" || workerID != campaignWorkerID {
			continue
		}
		if runRevision != revision {
			if _, err := tx.ExecContext(ctx, `
				update editorial_run
				set status = 'held', attempt = attempt + 1,
					deadline = null, reason = 'state_unavailable'
				where id = $1 and status = 'queued' and revision <> $2`,
				runID, revision,
			); err != nil {
				return nil, err
			}
			continue
		}
		if campaignWorker != campaignWorkerID || campaignFolder != folderID {
			continue
		}
		granted, err := editorialFolderGranted(ctx, tx, campaignWorker, campaignFolder, environment)
		if err != nil {
			return nil, err
		}
		if !granted {
			continue
		}
		var attempt int64
		err = tx.QueryRowContext(ctx, `
			update editorial_run
			set status = 'running', attempt = attempt + 1,
				deadline = clock_timestamp() + ($2::int * interval '1 second')
			where id = $1 and status = 'queued' and revision = $3
			returning attempt`,
			runID, editorialLeaseSeconds, revision,
		).Scan(&attempt)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		claim := &editorial.Claim{ID: runID, Attempt: attempt}
		if err := json.Unmarshal([]byte(input), &claim.Input); err != nil {
			return nil, err
		}
		return claim, nil
	}
}

func (a App) claimEditorial(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	if !a.authorizeWorker(w, r, ctx, tx) {
		return
	}
	if !requireEmptyBody(w, r) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	if err := editorialExpireRuns(ctx, tx); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := editorialHoldStaleQueued(ctx, tx); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	claim, err := editorialClaimQueued(ctx, tx, a.Store.Environment, a.WorkerFolderID)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if claim == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	send(w, http.StatusOK, claim)
}

func validEditorialSettlement(in editorial.Settlement) bool {
	if in.Attempt < 1 {
		return false
	}
	switch in.Status {
	case "ready":
		return in.Reason == ""
	case "held":
		return in.Reason == "source_rejected" ||
			in.Reason == "uncertain" ||
			in.Reason == "state_unavailable"
	default:
		return false
	}
}

func (a App) settleEditorialRun(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	if !a.authorizeWorker(w, r, ctx, tx) {
		return
	}
	var in editorial.Settlement
	if err := readJSON(w, r, &in); err != nil || !validEditorialSettlement(in) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}

	runID := r.PathValue("run")
	var campaignID string
	err = tx.QueryRowContext(ctx, `
		select campaign_id from editorial_run where id = $1`, runID,
	).Scan(&campaignID)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	campaignRevision, campaignWorker, campaignFolder, err := lockEditorialCampaign(ctx, tx, campaignID)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	var workerID, status string
	var runRevision, attempt int64
	var reason sql.NullString
	var expired, unexpired bool
	err = tx.QueryRowContext(ctx, `
		select worker_id, revision, status, attempt, reason,
			(status = 'running' and (deadline is null or deadline <= clock_timestamp())),
			(status = 'running' and deadline is not null and deadline > clock_timestamp())
		from editorial_run
		where id = $1 and campaign_id = $2
		for update`, runID, campaignID,
	).Scan(&workerID, &runRevision, &status, &attempt, &reason, &expired, &unexpired)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if workerID != campaignWorkerID || campaignWorker != campaignWorkerID {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	if status == "running" && expired {
		if _, err := tx.ExecContext(ctx, `
			update editorial_run
			set status = 'held', deadline = null, reason = 'uncertain'
			where id = $1 and status = 'running'
				and (deadline is null or deadline <= clock_timestamp())`,
			runID,
		); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if err := tx.Commit(); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		fail(w, http.StatusConflict, "stale_generation")
		return
	}
	if runRevision != campaignRevision {
		fail(w, http.StatusConflict, "stale_revision")
		return
	}
	if a.WorkerFolderID == "" || campaignFolder != a.WorkerFolderID {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	granted, err := editorialFolderGranted(ctx, tx, campaignWorker, campaignFolder, a.Store.Environment)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if !granted {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	if status == "ready" || status == "held" {
		identical := attempt == in.Attempt && status == in.Status
		if identical && status == "ready" {
			identical = in.Reason == "" && (!reason.Valid || reason.String == "")
		} else if identical && status == "held" {
			identical = reason.Valid && reason.String == in.Reason
		}
		if !identical {
			if attempt != in.Attempt {
				fail(w, http.StatusConflict, "stale_generation")
				return
			}
			fail(w, http.StatusConflict, "conflict")
			return
		}
		if err := tx.Commit(); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if status != "running" || attempt != in.Attempt || !unexpired {
		fail(w, http.StatusConflict, "stale_generation")
		return
	}

	var settleReason any
	if in.Status == "held" {
		settleReason = in.Reason
	}
	result, err := tx.ExecContext(ctx, `
		update editorial_run
		set status = $2, deadline = null, reason = $3
		where id = $1 and worker_id = $4 and status = 'running'
			and attempt = $5 and revision = $6
			and deadline is not null and deadline > clock_timestamp()`,
		runID, in.Status, settleReason, campaignWorkerID, in.Attempt, campaignRevision,
	)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	affected, err := result.RowsAffected()
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if affected != 1 {
		if _, err := tx.ExecContext(ctx, `
			update editorial_run
			set status = 'held', deadline = null, reason = 'uncertain'
			where id = $1 and status = 'running'
				and (deadline is null or deadline <= clock_timestamp())`,
			runID,
		); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if err := tx.Commit(); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		fail(w, http.StatusConflict, "stale_generation")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
