// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

type inspectionResult struct {
	GlossaryPresent  bool `json:"glossaryPresent"`
	NotesPresent     bool `json:"notesPresent"`
	RosterConsistent bool `json:"rosterConsistent"`
	CastCount        int  `json:"castCount"`
}

type inspectionEvent struct {
	Seq   int64  `json:"seq"`
	Stage string `json:"stage"`
}

type inspectionJob struct {
	ID      string            `json:"id"`
	Status  string            `json:"status"`
	Attempt int64             `json:"attempt"`
	Events  []inspectionEvent `json:"events"`
	Result  *inspectionResult `json:"result"`
}

type inspectionView struct {
	Job          *inspectionJob `json:"job"`
	WorkerOnline bool           `json:"workerOnline"`
}

func safeInspectionStage(raw string) (string, bool) {
	var payload any
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return "", false
	}
	switch p := payload.(type) {
	case string:
		if p == "inspect" {
			return "inspect", true
		}
	case map[string]any:
		stage, ok := p["stage"].(string)
		if ok && stage == "inspect" {
			return "inspect", true
		}
	}
	return "", false
}

func safeInspectionResult(raw string) *inspectionResult {
	var wire struct {
		GlossaryPresent  *bool `json:"glossaryPresent"`
		NotesPresent     *bool `json:"notesPresent"`
		RosterConsistent *bool `json:"rosterConsistent"`
		CastCount        *int  `json:"castCount"`
	}
	if err := json.Unmarshal([]byte(raw), &wire); err != nil {
		return nil
	}
	if wire.GlossaryPresent == nil || wire.NotesPresent == nil ||
		wire.RosterConsistent == nil || wire.CastCount == nil || *wire.CastCount < 0 {
		return nil
	}
	return &inspectionResult{
		GlossaryPresent:  *wire.GlossaryPresent,
		NotesPresent:     *wire.NotesPresent,
		RosterConsistent: *wire.RosterConsistent,
		CastCount:        *wire.CastCount,
	}
}

func loadInspection(ctx context.Context, tx *sql.Tx, campaignID, ownerID, environment string, folderIDs []string) (inspectionView, error) {
	var revision int64
	var slotID, workerID, folderID string
	err := tx.QueryRowContext(ctx, `
		select c.revision, s.id, c.worker_id, c.folder_id
		from campaign c
		join slot s on s.campaign_id = c.id and s.m1_manual
		where c.id = $1 and c.owner_id = $2`,
		campaignID, ownerID,
	).Scan(&revision, &slotID, &workerID, &folderID)
	if err != nil {
		return inspectionView{}, err
	}

	var out inspectionView
	var label string
	err = tx.QueryRowContext(ctx, `
		select w.last_seen > now() - interval '8 seconds'
			and exists (
				select 1
				from worker_folder f
				where f.worker_id = w.id and f.id = $3 and f.id = ANY($4::text[])
			),
			coalesce((
				select f.label
				from worker_folder f
				where f.worker_id = w.id and f.id = $3
			), '')
		from worker w
		where w.id = $1 and w.environment = $2`,
		workerID, environment, folderID, folderIDs,
	).Scan(&out.WorkerOnline, &label)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return inspectionView{}, err
	}
	if errors.Is(err, sql.ErrNoRows) || !workerFolderIn(folderIDs, folderID) ||
		!workerFolderMatchesDigest(environment, folderID, label) {
		out.WorkerOnline = false
	}

	var job inspectionJob
	var result sql.NullString
	err = tx.QueryRowContext(ctx, `
		select id, status, attempt, result::text
		from job
		where campaign_id = $1 and slot_id = $2 and revision = $3`,
		campaignID, slotID, revision,
	).Scan(&job.ID, &job.Status, &job.Attempt, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return inspectionView{}, err
	}
	job.Events = make([]inspectionEvent, 0)
	if (job.Status == "succeeded" || job.Status == "failed") && result.Valid {
		job.Result = safeInspectionResult(result.String)
	}

	rows, err := tx.QueryContext(ctx, `
		select seq, payload::text
		from job_event
		where job_id = $1 and attempt = $2
		order by seq`,
		job.ID, job.Attempt,
	)
	if err != nil {
		return inspectionView{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var seq int64
		var payload sql.NullString
		if err := rows.Scan(&seq, &payload); err != nil {
			return inspectionView{}, err
		}
		if stage, ok := safeInspectionStage(payload.String); payload.Valid && ok {
			job.Events = append(job.Events, inspectionEvent{Seq: seq, Stage: stage})
		}
	}
	if err := rows.Err(); err != nil {
		return inspectionView{}, err
	}
	out.Job = &job
	return out, nil
}

func requireEmptyBody(w http.ResponseWriter, r *http.Request) bool {
	if r.Body == nil {
		return true
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1)
	n, err := io.Copy(io.Discard, r.Body)
	return n == 0 && err == nil
}

func (a App) getInspection(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.authorize(w, r, true, false)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	out, err := loadInspection(ctx, tx, r.PathValue("id"), actor, a.Store.Environment, a.workerFolderIDs())
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, out)
}

func (a App) enqueueInspection(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.authorize(w, r, true, true)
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
	var lockedRevision int64
	var workerID string
	err = tx.QueryRowContext(ctx, `
		select revision, worker_id
		from campaign
		where id = $1 and owner_id = $2
		for update`,
		campaignID, actor,
	).Scan(&lockedRevision, &workerID)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	expected, ok := ifMatchRevision(r)
	if !ok {
		fail(w, http.StatusUnprocessableEntity, "invalid_if_match")
		return
	}
	if expected != lockedRevision {
		fail(w, http.StatusConflict, "stale_revision")
		return
	}
	if !requireEmptyBody(w, r) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}

	c, err := loadCampaign(ctx, tx, campaignID, actor)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if workerID != campaignWorkerID || !a.workerFolderAllowed(c.FolderID) {
		failSchedule(w, editorialInvalidFolder())
		return
	}
	granted, err := editorialFolderGranted(ctx, tx, workerID, c.FolderID, a.Store.Environment)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if !granted {
		failSchedule(w, editorialInvalidFolder())
		return
	}
	input, err := json.Marshal(c)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	var jobID string
	err = tx.QueryRowContext(ctx, `
		insert into job (id, campaign_id, slot_id, revision, worker_id, input, status)
		values ($1, $2, $3, $4, $5, $6::jsonb, 'queued')
		on conflict (campaign_id, slot_id, revision) do nothing
		returning id`,
		id(), campaignID, c.Slot.ID, lockedRevision, workerID, string(input),
	).Scan(&jobID)
	created := err == nil
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, `
			select id
			from job
			where campaign_id = $1 and slot_id = $2 and revision = $3`,
			campaignID, c.Slot.ID, lockedRevision,
		).Scan(&jobID)
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if created {
		if _, err := tx.ExecContext(ctx, `
			insert into audit (campaign_id, actor, action)
			values ($1, $2, 'inspection.requested')`,
			campaignID, actor,
		); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
	}

	out, err := loadInspection(ctx, tx, campaignID, actor, a.Store.Environment, a.workerFolderIDs())
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	status := http.StatusCreated
	if !created {
		status = http.StatusOK
	}
	send(w, status, out)
}
