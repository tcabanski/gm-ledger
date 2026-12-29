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
)

type inspectionResultInput struct {
	GlossaryPresent  *bool `json:"glossaryPresent"`
	NotesPresent     *bool `json:"notesPresent"`
	RosterConsistent *bool `json:"rosterConsistent"`
	CastCount        *int  `json:"castCount"`
}

type workerEventRequest struct {
	Attempt int64  `json:"attempt"`
	Seq     int64  `json:"seq"`
	Stage   string `json:"stage"`
}

type workerSettleRequest struct {
	Attempt int64                  `json:"attempt"`
	Result  *inspectionResultInput `json:"result"`
}

type workerRenewRequest struct {
	Attempt int64 `json:"attempt"`
}

type workerJobState struct {
	ID                string
	CampaignID        string
	Status            string
	Attempt           int64
	Revision          int64
	Deadline          sql.NullTime
	Result            sql.NullString
	SnapshotCastCount int
	Unexpired         bool
}

type workerJobView struct {
	ID       string            `json:"id"`
	Status   string            `json:"status"`
	Attempt  int64             `json:"attempt"`
	Deadline *string           `json:"deadline"`
	Events   []inspectionEvent `json:"events"`
	Result   *inspectionResult `json:"result"`
}

func normalizeInspectionResult(wire *inspectionResultInput) (inspectionResult, bool) {
	if wire == nil || wire.GlossaryPresent == nil || wire.NotesPresent == nil ||
		wire.RosterConsistent == nil || wire.CastCount == nil || *wire.CastCount < 0 {
		return inspectionResult{}, false
	}
	return inspectionResult{
		GlossaryPresent:  *wire.GlossaryPresent,
		NotesPresent:     *wire.NotesPresent,
		RosterConsistent: *wire.RosterConsistent,
		CastCount:        *wire.CastCount,
	}, true
}

func decodeInspectionResult(raw string) (inspectionResult, bool) {
	var wire inspectionResultInput
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wire); err != nil {
		return inspectionResult{}, false
	}
	return normalizeInspectionResult(&wire)
}

func failWorkerProgress(w http.ResponseWriter, err error) {
	var ae *apiError
	if errors.As(err, &ae) {
		fail(w, ae.status, ae.code)
		return
	}
	fail(w, http.StatusInternalServerError, "internal_error")
}

func requireWorkerGeneration(state workerJobState, attempt int64) error {
	if state.Status != "leased" && state.Status != "running" {
		return &apiError{status: http.StatusConflict, code: "stale_generation"}
	}
	if state.Attempt != attempt {
		return &apiError{status: http.StatusConflict, code: "stale_generation"}
	}
	if !state.Deadline.Valid || !state.Unexpired {
		return &apiError{status: http.StatusConflict, code: "stale_generation"}
	}
	return nil
}

// lockWorkerJob locks the job and its current campaign revision after the
// caller has already locked the worker row. When attempt is non-nil it also
// requires an unexpired leased/running generation for that attempt.
func lockWorkerJob(ctx context.Context, tx *sql.Tx, jobID string, attempt *int64) (workerJobState, error) {
	var state workerJobState
	var jobWorker, ownerWorker string
	var campaignRevision int64
	err := tx.QueryRowContext(ctx, `
		select j.id, j.campaign_id, j.status, j.attempt, j.revision, j.worker_id,
		       c.worker_id, c.revision, j.deadline, j.result::text,
		       case when jsonb_typeof(j.input -> 'cast') = 'array'
		            then jsonb_array_length(j.input -> 'cast') else -1 end,
		       (j.deadline is not null and j.deadline > clock_timestamp())
		from job j
		join campaign c on c.id = j.campaign_id
		where j.id = $1
		for update of j
		for share of c`,
		jobID,
	).Scan(
		&state.ID, &state.CampaignID, &state.Status, &state.Attempt, &state.Revision,
		&jobWorker, &ownerWorker, &campaignRevision, &state.Deadline, &state.Result,
		&state.SnapshotCastCount, &state.Unexpired,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return workerJobState{}, &apiError{status: http.StatusNotFound, code: "not_found"}
	}
	if err != nil {
		return workerJobState{}, err
	}
	if jobWorker != campaignWorkerID || ownerWorker != campaignWorkerID {
		return workerJobState{}, &apiError{status: http.StatusForbidden, code: "forbidden"}
	}
	if state.Revision != campaignRevision {
		return workerJobState{}, &apiError{status: http.StatusConflict, code: "stale_revision"}
	}
	if attempt != nil {
		if err := requireWorkerGeneration(state, *attempt); err != nil {
			return workerJobState{}, err
		}
	}
	return state, nil
}

func buildWorkerJobView(ctx context.Context, tx *sql.Tx, state workerJobState) (workerJobView, error) {
	out := workerJobView{
		ID:      state.ID,
		Status:  state.Status,
		Attempt: state.Attempt,
		Events:  make([]inspectionEvent, 0),
	}
	if state.Deadline.Valid {
		v := state.Deadline.Time.UTC().Format(time.RFC3339Nano)
		out.Deadline = &v
	}
	if (state.Status == "succeeded" || state.Status == "failed") && state.Result.Valid {
		if result, ok := decodeInspectionResult(state.Result.String); ok {
			r := result
			out.Result = &r
		}
	}

	rows, err := tx.QueryContext(ctx, `
		select seq, payload::text
		from job_event
		where job_id = $1 and attempt = $2
		order by seq`,
		state.ID, state.Attempt,
	)
	if err != nil {
		return workerJobView{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var seq int64
		var payload sql.NullString
		if err := rows.Scan(&seq, &payload); err != nil {
			return workerJobView{}, err
		}
		if stage, ok := safeInspectionStage(payload.String); payload.Valid && ok {
			out.Events = append(out.Events, inspectionEvent{Seq: seq, Stage: stage})
		}
	}
	if err := rows.Err(); err != nil {
		return workerJobView{}, err
	}
	return out, nil
}

func (a App) getWorkerJob(w http.ResponseWriter, r *http.Request) {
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
	state, err := lockWorkerJob(ctx, tx, r.PathValue("id"), nil)
	if err != nil {
		failWorkerProgress(w, err)
		return
	}
	out, err := buildWorkerJobView(ctx, tx, state)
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

func (a App) renewWorkerJob(w http.ResponseWriter, r *http.Request) {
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
	var in workerRenewRequest
	if err := readJSON(w, r, &in); err != nil || in.Attempt < 1 {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	state, err := lockWorkerJob(ctx, tx, r.PathValue("id"), &in.Attempt)
	if err != nil {
		failWorkerProgress(w, err)
		return
	}

	var deadline time.Time
	err = tx.QueryRowContext(ctx, `
		update job
		set deadline = clock_timestamp() + ($2::int * interval '1 second')
		where id = $1
			and worker_id = $3
			and attempt = $4
			and status in ('leased', 'running')
			and deadline is not null
			and deadline > clock_timestamp()
		returning deadline`,
		state.ID, workerOfflineSeconds, campaignWorkerID, in.Attempt,
	).Scan(&deadline)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusConflict, "stale_generation")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	state.Deadline = sql.NullTime{Time: deadline, Valid: true}
	out, err := buildWorkerJobView(ctx, tx, state)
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

func (a App) postWorkerEvent(w http.ResponseWriter, r *http.Request) {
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
	var in workerEventRequest
	if err := readJSON(w, r, &in); err != nil || in.Attempt < 1 || in.Seq != 1 || in.Stage != "inspect" {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	state, err := lockWorkerJob(ctx, tx, r.PathValue("id"), &in.Attempt)
	if err != nil {
		failWorkerProgress(w, err)
		return
	}

	var payload string
	var identical bool
	err = tx.QueryRowContext(ctx, `
		select payload::text, payload = jsonb_build_object('stage', $4::text)
		from job_event
		where job_id = $1 and attempt = $2 and seq = $3`,
		state.ID, in.Attempt, in.Seq, in.Stage,
	).Scan(&payload, &identical)
	switch {
	case err == nil:
		if !identical {
			fail(w, http.StatusConflict, "conflict")
			return
		}
	case errors.Is(err, sql.ErrNoRows):
		var inserted int64
		err := tx.QueryRowContext(ctx, `
			insert into job_event (job_id, attempt, seq, payload)
			select $1, $2, $3, jsonb_build_object('stage', $4::text)
			from job
			where id = $1
				and attempt = $2
				and status in ('leased', 'running')
				and deadline is not null
				and deadline > clock_timestamp()
			returning seq`,
			state.ID, in.Attempt, in.Seq, in.Stage,
		).Scan(&inserted)
		if errors.Is(err, sql.ErrNoRows) {
			fail(w, http.StatusConflict, "stale_generation")
			return
		}
		if err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
	default:
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	out, err := buildWorkerJobView(ctx, tx, state)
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

func (a App) settleWorkerJob(w http.ResponseWriter, r *http.Request) {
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
	var in workerSettleRequest
	if err := readJSON(w, r, &in); err != nil || in.Attempt < 1 {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	result, ok := normalizeInspectionResult(in.Result)
	if !ok {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	state, err := lockWorkerJob(ctx, tx, r.PathValue("id"), nil)
	if err != nil {
		failWorkerProgress(w, err)
		return
	}
	if result.CastCount != state.SnapshotCastCount {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}

	if state.Status == "succeeded" {
		if state.Attempt != in.Attempt {
			fail(w, http.StatusConflict, "stale_generation")
			return
		}
		saved, ok := decodeInspectionResult(state.Result.String)
		if !state.Result.Valid || !ok || saved != result {
			fail(w, http.StatusConflict, "conflict")
			return
		}
		out, err := buildWorkerJobView(ctx, tx, state)
		if err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if err := tx.Commit(); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		send(w, http.StatusOK, out)
		return
	}

	if err := requireWorkerGeneration(state, in.Attempt); err != nil {
		failWorkerProgress(w, err)
		return
	}

	var eventPayload string
	err = tx.QueryRowContext(ctx, `
		select payload::text
		from job_event
		where job_id = $1 and attempt = $2 and seq = 1`,
		state.ID, state.Attempt,
	).Scan(&eventPayload)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusConflict, "conflict")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if stage, ok := safeInspectionStage(eventPayload); !ok || stage != "inspect" {
		fail(w, http.StatusConflict, "conflict")
		return
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	var savedRaw string
	err = tx.QueryRowContext(ctx, `
		update job
		set status = 'succeeded', result = $3::jsonb
		where id = $1
			and attempt = $2
			and status in ('leased', 'running')
			and deadline is not null
			and deadline > clock_timestamp()
		returning result::text`,
		state.ID, in.Attempt, string(encoded),
	).Scan(&savedRaw)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusConflict, "stale_generation")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	state.Status = "succeeded"
	state.Result = sql.NullString{String: savedRaw, Valid: true}
	out, err := buildWorkerJobView(ctx, tx, state)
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
