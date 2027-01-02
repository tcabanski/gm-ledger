// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
)

func (a App) mountEditorialStop(mux *http.ServeMux) {
	if !a.ManagedEditorial {
		return
	}
	mux.HandleFunc("POST /api/campaigns/{id}/slots/{slot}/editorial/stop", a.stopEditorial)
	mux.HandleFunc("POST /api/campaigns/{id}/slots/{slot}/editorial/resume", a.resumeEditorial)
}

type editorialResumeRequest struct {
	Attempt int64 `json:"attempt"`
}

func editorialResumeAllowed(status, reason string, checkpoint bool) bool {
	return status == "held" && reason == "stopped" && checkpoint
}

func (a App) resumeEditorial(w http.ResponseWriter, r *http.Request) {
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
	if !a.ManagedEditorial {
		fail(w, http.StatusConflict, "conflict")
		return
	}
	var in editorialResumeRequest
	if err := readManagedScanJSON(w, r, &in); err != nil || in.Attempt < 1 {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	_, campaignWorker, campaignFolder, err := lockEditorialCampaign(ctx, tx, campaignID)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	var runID, runWorker, status, reason, storedMode string
	var runRevision, attempt int64
	var rowManaged, checkpoint, resumeRequested, stopRequested bool
	err = tx.QueryRowContext(ctx, `
		select id, worker_id, revision, status, attempt, coalesce(reason, ''),
			case when input->>'mode' = 'model' then 'model' else '' end,
			(input ? 'recording'),
			coalesce(input->>'resumeCheckpoint' = 'true', false),
			coalesce(resume_requested, false),
			coalesce(stop_requested, false)
		from editorial_run
		where campaign_id = $1 and slot_id = $2
		for update`, campaignID, slotID,
	).Scan(&runID, &runWorker, &runRevision, &status, &attempt, &reason, &storedMode, &rowManaged, &checkpoint, &resumeRequested, &stopRequested)
	if errors.Is(err, sql.ErrNoRows) {
		failSchedule(w, editorialUnavailable())
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if runRevision != current.Revision {
		fail(w, http.StatusConflict, "stale_revision")
		return
	}
	if storedMode != a.editorialModeName() || !rowManaged || runWorker != campaignWorker {
		fail(w, http.StatusConflict, "conflict")
		return
	}
	if !a.workerFolderAllowed(campaignFolder) {
		fail(w, http.StatusConflict, "conflict")
		return
	}
	granted, err := editorialFolderGranted(ctx, tx, campaignWorker, campaignFolder, a.Store.Environment)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if !granted {
		fail(w, http.StatusConflict, "conflict")
		return
	}
	if attempt != in.Attempt {
		fail(w, http.StatusConflict, "stale_generation")
		return
	}
	if !stopRequested || !editorialResumeAllowed(status, reason, checkpoint) {
		fail(w, http.StatusConflict, "conflict")
		return
	}
	if !resumeRequested {
		result, err := tx.ExecContext(ctx, `
			update editorial_run
			set resume_requested = true
			where id = $1 and status = 'held' and reason = 'stopped'
				and attempt = $2 and revision = $3
				and not resume_requested and coalesce(stop_requested, false)
				and input->>'resumeCheckpoint' = 'true'`,
			runID, in.Attempt, current.Revision,
		)
		if err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		affected, err := result.RowsAffected()
		if err != nil || affected != 1 {
			fail(w, http.StatusConflict, "conflict")
			return
		}
	}

	view, err := loadEditorialView(ctx, tx, campaignID, slotID, a.editorialModeName(), true)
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

func (a App) stopEditorial(w http.ResponseWriter, r *http.Request) {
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
	if !a.ManagedEditorial {
		fail(w, http.StatusConflict, "conflict")
		return
	}

	var runID, status, storedMode string
	var runRevision int64
	var rowManaged bool
	err = tx.QueryRowContext(ctx, `
		select id, revision, status,
			case when input->>'mode' = 'model' then 'model' else '' end,
			(input ? 'recording')
		from editorial_run
		where campaign_id = $1 and slot_id = $2
		for update`, campaignID, slotID,
	).Scan(&runID, &runRevision, &status, &storedMode, &rowManaged)
	if errors.Is(err, sql.ErrNoRows) {
		failSchedule(w, editorialUnavailable())
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if runRevision != current.Revision {
		fail(w, http.StatusConflict, "stale_revision")
		return
	}
	if storedMode != a.editorialModeName() || !rowManaged {
		fail(w, http.StatusConflict, "conflict")
		return
	}

	switch status {
	case "queued":
		if _, err := tx.ExecContext(ctx, `
			update editorial_run
			set status = 'held', attempt = attempt + 1,
				deadline = null, reason = 'stopped', stop_requested = true
			where id = $1 and status = 'queued'`,
			runID,
		); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
	case "running":
		if _, err := tx.ExecContext(ctx, `
			update editorial_run
			set stop_requested = true
			where id = $1 and status = 'running'`,
			runID,
		); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
	case "ready", "held":
	default:
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	view, err := loadEditorialView(ctx, tx, campaignID, slotID, a.editorialModeName(), true)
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
