// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
	"unicode/utf8"

	"gm-ledger/internal/editorial"
)

const (
	managedScanLeaseSeconds = 90
	managedScanMaxBody      = 128 << 10
)

type managedScanView struct {
	Status     string                         `json:"status"`
	Candidates []editorial.RecordingCandidate `json:"candidates,omitempty"`
	Reason     string                         `json:"reason,omitempty"`
}

type managedScanSettlement struct {
	Attempt int64                `json:"attempt"`
	Result  editorial.ScanResult `json:"result"`
}

func (a App) mountManagedScan(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/campaigns/{id}/slots/{slot}/editorial/recordings", a.getManagedRecordings)
	mux.HandleFunc("POST /api/campaigns/{id}/slots/{slot}/editorial/recordings", a.requestManagedRecordings)
	mux.HandleFunc("POST /api/worker/v1/editorial/scans/claim", a.claimManagedScan)
	mux.HandleFunc("POST /api/worker/v1/editorial/scans/{scan}/settle", a.settleManagedScan)
}

func readManagedScanJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	if r.Body == nil {
		return errors.New("invalid JSON")
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, managedScanMaxBody))
	if err != nil || !utf8.Valid(body) {
		return errors.New("invalid JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	if err := scanManagedJSON(decoder, 0); err != nil {
		return err
	}
	decoder = json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid JSON")
	}
	return nil
}

func scanManagedJSON(decoder *json.Decoder, depth int) error {
	if depth > 64 {
		return errors.New("too deeply nested")
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]bool)
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok || seen[key] {
				return errors.New("invalid JSON")
			}
			seen[key] = true
			if err := scanManagedJSON(decoder, depth+1); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim('}') {
			return errors.New("invalid JSON")
		}
	case '[':
		for decoder.More() {
			if err := scanManagedJSON(decoder, depth+1); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim(']') {
			return errors.New("invalid JSON")
		}
	default:
		return errors.New("invalid JSON")
	}
	return nil
}

func decodeManagedScanResult(raw string) (editorial.ScanResult, error) {
	var result editorial.ScanResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		return editorial.ScanResult{}, err
	}
	if !editorial.ValidScanResult(result) {
		return editorial.ScanResult{}, errors.New("invalid managed scan result")
	}
	return result, nil
}

func sameManagedScanResult(a, b editorial.ScanResult) bool {
	if a.Reason != b.Reason || len(a.Candidates) != len(b.Candidates) {
		return false
	}
	for i := range a.Candidates {
		ca, cb := a.Candidates[i], b.Candidates[i]
		if ca.Digest != cb.Digest || ca.Identity != cb.Identity ||
			!sameRecordingParts(ca.Parts, cb.Parts) ||
			len(ca.Speakers) != len(cb.Speakers) {
			return false
		}
		for j := range ca.Speakers {
			if ca.Speakers[j] != cb.Speakers[j] {
				return false
			}
		}
	}
	return true
}

func loadManagedScanView(ctx context.Context, tx *sql.Tx, campaignID, slotID string, revision int64) (managedScanView, error) {
	var state string
	var results sql.NullString
	err := tx.QueryRowContext(ctx, `
		select state, results::text
		from editorial_scan
		where campaign_id = $1 and slot_id = $2 and revision = $3`,
		campaignID, slotID, revision,
	).Scan(&state, &results)
	if errors.Is(err, sql.ErrNoRows) {
		return managedScanView{Status: "none"}, nil
	}
	if err != nil {
		return managedScanView{}, err
	}
	view := managedScanView{Status: state}
	if state == "ready" {
		if !results.Valid {
			return managedScanView{}, errors.New("invalid managed scan result")
		}
		result, err := decodeManagedScanResult(results.String)
		if err != nil {
			return managedScanView{}, err
		}
		view.Candidates = result.Candidates
		view.Reason = result.Reason
	}
	return view, nil
}

func (a App) getManagedRecordings(w http.ResponseWriter, r *http.Request) {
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

	campaignID := r.PathValue("id")
	slotID := r.PathValue("slot")
	current, err := lockScheduleCampaign(ctx, tx, campaignID, actor, scheduleModeWrite)
	if err != nil {
		failSchedule(w, err)
		return
	}
	view, err := loadManagedScanView(ctx, tx, campaignID, slotID, current.Revision)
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

func (a App) requestManagedRecordings(w http.ResponseWriter, r *http.Request) {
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
	if _, err := loadEditorialInput(ctx, tx, campaignID, slotID, a.workerFolderIDs(), a.Store.Environment, true); err != nil {
		failSchedule(w, err)
		return
	}

	var runExists bool
	err = tx.QueryRowContext(ctx, `
		select exists (
			select 1 from editorial_run
			where campaign_id = $1 and slot_id = $2
		)`, campaignID, slotID,
	).Scan(&runExists)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	created := false
	if !runExists {
		var state string
		err := tx.QueryRowContext(ctx, `
			select state
			from editorial_scan
			where campaign_id = $1 and slot_id = $2 and revision = $3
			for update`, campaignID, slotID, current.Revision,
		).Scan(&state)
		switch {
		case err == nil:
			if state == "ready" {
				if _, err := tx.ExecContext(ctx, `
					update editorial_scan
					set state = 'queued', results = null, deadline = null
					where campaign_id = $1 and slot_id = $2 and revision = $3
						and state = 'ready'`,
					campaignID, slotID, current.Revision,
				); err != nil {
					fail(w, http.StatusInternalServerError, "internal_error")
					return
				}
			}
		case errors.Is(err, sql.ErrNoRows):
			if err := enqueueManagedScan(ctx, tx, campaignID, slotID, campaignWorkerID, current.Revision, nil); err != nil {
				fail(w, http.StatusInternalServerError, "internal_error")
				return
			}
			created = true
		default:
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
	}

	view, err := loadManagedScanView(ctx, tx, campaignID, slotID, current.Revision)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	send(w, status, view)
}

func enqueueManagedScan(ctx context.Context, tx *sql.Tx, campaignID, slotID, workerID string, revision int64, day *time.Time) error {
	var workerValue any
	if workerID != "" {
		workerValue = workerID
	}
	var dayValue any
	if day != nil {
		dayValue = day.Format(dateLayout)
	}
	_, err := tx.ExecContext(ctx, `
		insert into editorial_scan (id, campaign_id, slot_id, revision, worker_id, day)
		values ($1, $2, $3, $4, $5, $6::date)
		on conflict (campaign_id, slot_id, revision) do nothing`,
		id(), campaignID, slotID, revision, workerValue, dayValue,
	)
	return err
}

func readManagedScanResult(ctx context.Context, tx *sql.Tx, campaignID, slotID string, revision int64) (editorial.ScanResult, error) {
	var raw string
	err := tx.QueryRowContext(ctx, `
		select results::text
		from editorial_scan
		where campaign_id = $1 and slot_id = $2 and revision = $3
			and state = 'ready' and results is not null`,
		campaignID, slotID, revision,
	).Scan(&raw)
	if err != nil {
		return editorial.ScanResult{}, err
	}
	return decodeManagedScanResult(raw)
}

func managedScanClaim(ctx context.Context, tx *sql.Tx, environment string, folderIDs []string) (*editorial.ScanRequest, error) {
	folderIDs, err := validWorkerFolders(ctx, tx, environment, folderIDs)
	if err != nil {
		return nil, err
	}
	if len(folderIDs) == 0 {
		return nil, nil
	}
	for {
		var scanID, campaignID string
		err := tx.QueryRowContext(ctx, `
			select s.id, s.campaign_id
			from editorial_scan s
			join campaign c on c.id = s.campaign_id
			join worker w on w.id = c.worker_id
			where s.worker_id = $1
				and c.worker_id = $1
				and c.folder_id = ANY($2::text[])
				and w.environment = $3
				and s.revision = c.revision
				and (
					s.state = 'queued'
					or (s.state = 'running' and (s.deadline is null or s.deadline <= clock_timestamp()))
				)
				and exists (
					select 1 from worker_folder f
					where f.worker_id = c.worker_id and f.id = c.folder_id
				)
				and not exists (
					select 1 from editorial_run r
					where r.campaign_id = s.campaign_id and r.slot_id = s.slot_id
				)
			order by s.created_at, s.id
			limit 1`, campaignWorkerID, folderIDs, environment,
		).Scan(&scanID, &campaignID)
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

		var state, workerID, slotID string
		var scanRevision, attempt int64
		var expired bool
		err = tx.QueryRowContext(ctx, `
			select state, coalesce(worker_id, ''), slot_id, revision, attempt,
				(state = 'running' and (deadline is null or deadline <= clock_timestamp()))
			from editorial_scan
			where id = $1 and campaign_id = $2
			for update`, scanID, campaignID,
		).Scan(&state, &workerID, &slotID, &scanRevision, &attempt, &expired)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if state != "queued" && !(state == "running" && expired) {
			continue
		}
		if workerID != campaignWorkerID || campaignWorker != campaignWorkerID ||
			!workerFolderIn(folderIDs, campaignFolder) {
			continue
		}
		if scanRevision != revision {
			continue
		}
		granted, err := editorialFolderGranted(ctx, tx, campaignWorker, campaignFolder, environment)
		if err != nil {
			return nil, err
		}
		if !granted {
			continue
		}
		input, err := loadEditorialInput(ctx, tx, campaignID, slotID, folderIDs, environment, true)
		if err != nil {
			return nil, err
		}

		var newAttempt int64
		err = tx.QueryRowContext(ctx, `
			update editorial_scan
			set state = 'running', attempt = attempt + 1,
				deadline = clock_timestamp() + ($2::int * interval '1 second'),
				worker_id = $3
			where id = $1 and campaign_id = $4
				and worker_id = $3 and revision = $5
				and (
					state = 'queued'
					or (state = 'running' and (deadline is null or deadline <= clock_timestamp()))
				)
				and not exists (
					select 1 from editorial_run r
					where r.campaign_id = $4 and r.slot_id = $6
				)
			returning attempt`,
			scanID, managedScanLeaseSeconds, campaignWorkerID, campaignID, revision, slotID,
		).Scan(&newAttempt)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return &editorial.ScanRequest{
			ID:         scanID,
			CampaignID: campaignID,
			SlotID:     slotID,
			Revision:   revision,
			Attempt:    newAttempt,
			Input:      input,
		}, nil
	}
}

func (a App) claimManagedScan(w http.ResponseWriter, r *http.Request) {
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
	claim, err := managedScanClaim(ctx, tx, a.Store.Environment, a.workerFolderIDs())
	if err != nil {
		failSchedule(w, err)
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

func (a App) settleManagedScan(w http.ResponseWriter, r *http.Request) {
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
	var in managedScanSettlement
	if err := readManagedScanJSON(w, r, &in); err != nil ||
		in.Attempt < 1 || !editorial.ValidScanResult(in.Result) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}

	scanID := r.PathValue("scan")
	var campaignID string
	err = tx.QueryRowContext(ctx, `
		select campaign_id from editorial_scan where id = $1`, scanID,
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

	var workerID, slotID, state string
	var scanRevision, attempt int64
	var stored sql.NullString
	var expired, unexpired bool
	err = tx.QueryRowContext(ctx, `
		select coalesce(worker_id, ''), slot_id, revision, state, attempt, results::text,
			(state = 'running' and (deadline is null or deadline <= clock_timestamp())),
			(state = 'running' and deadline is not null and deadline > clock_timestamp())
		from editorial_scan
		where id = $1 and campaign_id = $2
		for update`, scanID, campaignID,
	).Scan(&workerID, &slotID, &scanRevision, &state, &attempt, &stored, &expired, &unexpired)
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
	if state == "running" && expired {
		fail(w, http.StatusConflict, "stale_generation")
		return
	}
	if scanRevision != campaignRevision {
		fail(w, http.StatusConflict, "stale_revision")
		return
	}
	if !a.workerFolderAllowed(campaignFolder) {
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
	if state == "ready" {
		if attempt != in.Attempt {
			fail(w, http.StatusConflict, "stale_generation")
			return
		}
		if !stored.Valid {
			fail(w, http.StatusConflict, "conflict")
			return
		}
		saved, err := decodeManagedScanResult(stored.String)
		if err != nil || !sameManagedScanResult(saved, in.Result) {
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
	if state != "running" || attempt != in.Attempt || !unexpired {
		fail(w, http.StatusConflict, "stale_generation")
		return
	}

	var runExists bool
	err = tx.QueryRowContext(ctx, `
		select exists (
			select 1 from editorial_run
			where campaign_id = $1 and slot_id = $2
		)`, campaignID, slotID,
	).Scan(&runExists)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if runExists {
		fail(w, http.StatusConflict, "conflict")
		return
	}

	encoded, err := json.Marshal(in.Result)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	result, err := tx.ExecContext(ctx, `
		update editorial_scan
		set state = 'ready', deadline = null, results = $3::jsonb
		where id = $1 and campaign_id = $2 and worker_id = $4
			and state = 'running' and attempt = $5 and revision = $6
			and deadline is not null and deadline > clock_timestamp()`,
		scanID, campaignID, string(encoded), campaignWorkerID, in.Attempt, campaignRevision,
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
		fail(w, http.StatusConflict, "stale_generation")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
