// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"gm-ledger/internal/editorial"
)

const (
	editorialPreviewWait = 4 * time.Second
	editorialPreviewMax  = 16
)

type editorialRelay struct {
	mu       sync.Mutex
	pending  []*previewRequest
	requests map[string]*previewRequest
}

type previewRequest struct {
	ID      string
	RunID   string
	Mode    string
	result  chan *editorial.Edition
	claimed bool
	settled bool
}

func editorialPreviewMode(edition *editorial.Edition) string {
	if edition != nil && len(edition.Documents) > 0 {
		return "model"
	}
	return ""
}

func editorialPreviewMatchesMode(edition *editorial.Edition, mode string) bool {
	return edition != nil && editorialPreviewMode(edition) == mode
}

func newEditorialRelay() *editorialRelay {
	return &editorialRelay{requests: make(map[string]*previewRequest)}
}

func (rel *editorialRelay) add(runID, mode string) (*previewRequest, bool) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	if rel.requests == nil {
		rel.requests = make(map[string]*previewRequest)
	}
	if len(rel.requests) >= editorialPreviewMax {
		return nil, false
	}
	requestID := id()
	for rel.requests[requestID] != nil {
		requestID = id()
	}
	request := &previewRequest{
		ID:     requestID,
		RunID:  runID,
		Mode:   mode,
		result: make(chan *editorial.Edition, 1),
	}
	rel.requests[requestID] = request
	rel.pending = append(rel.pending, request)
	return request, true
}

func (rel *editorialRelay) remove(requestID string) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	if _, ok := rel.requests[requestID]; !ok {
		return
	}
	delete(rel.requests, requestID)
	for i, request := range rel.pending {
		if request.ID == requestID {
			rel.pending = append(rel.pending[:i], rel.pending[i+1:]...)
			break
		}
	}
}

func (rel *editorialRelay) claim() (editorial.PreviewClaim, bool) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	for len(rel.pending) > 0 {
		request := rel.pending[0]
		rel.pending = rel.pending[1:]
		if _, ok := rel.requests[request.ID]; !ok || request.claimed {
			continue
		}
		request.claimed = true
		return editorial.PreviewClaim{ID: request.ID, RunID: request.RunID}, true
	}
	return editorial.PreviewClaim{}, false
}

func (rel *editorialRelay) settle(requestID string, edition *editorial.Edition) (bool, bool) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	request, ok := rel.requests[requestID]
	if !ok || !request.claimed || request.settled {
		return false, false
	}
	if edition != nil && !editorialPreviewMatchesMode(edition, request.Mode) {
		return false, true
	}
	select {
	case request.result <- edition:
		request.settled = true
		return true, false
	default:
		return false, false
	}
}

func previewUnavailable() error {
	return &apiError{status: http.StatusServiceUnavailable, code: "preview_unavailable"}
}

func editorialPreviewAccess(actor sessionInfo, _ scheduleCampaign) bool {
	return editorialOperator(actor)
}

func loadEditorialPreviewRun(ctx context.Context, tx *sql.Tx, campaignID, slotID string, actor sessionInfo, environment string, folderIDs []string, expectedRunID string) (string, string, error) {
	campaign, err := loadScheduleCampaign(ctx, tx, campaignID, false)
	if err != nil {
		return "", "", err
	}
	if !editorialPreviewAccess(actor, campaign) {
		return "", "", scheduleForbidden()
	}
	if len(folderIDs) == 0 {
		return "", "", previewUnavailable()
	}

	var runID, status, mode, folderID, folderLabel string
	var revisionMatch, designated, workerReady bool
	err = tx.QueryRowContext(ctx, `
		select r.id, r.status,
			case when r.input->>'mode' = 'model' then 'model' else '' end,
			r.revision = c.revision,
			r.worker_id = $3 and coalesce(c.worker_id, '') = $3 and coalesce(c.folder_id, '') = ANY($5::text[]),
			exists (
				select 1
				from worker w
				join worker_folder f on f.worker_id = w.id and f.id = c.folder_id
				where w.id = $3
					and w.environment = $4
					and w.last_seen > now() - interval '8 seconds'
			),
			coalesce(c.folder_id, ''),
			coalesce((
				select f.label
				from worker_folder f
				where f.worker_id = $3 and f.id = c.folder_id
			), '')
		from editorial_run r
		join campaign c on c.id = r.campaign_id
		join slot s on s.campaign_id = r.campaign_id and s.id = r.slot_id
		where r.campaign_id = $1 and r.slot_id = $2`,
		campaignID, slotID, campaignWorkerID, environment, folderIDs,
	).Scan(&runID, &status, &mode, &revisionMatch, &designated, &workerReady, &folderID, &folderLabel)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", editorialUnavailable()
	}
	if err != nil {
		return "", "", err
	}
	if !workerFolderIn(folderIDs, folderID) ||
		!workerFolderMatchesDigest(environment, folderID, folderLabel) {
		return "", "", previewUnavailable()
	}
	if expectedRunID != "" && runID != expectedRunID {
		return "", "", editorialUnavailable()
	}
	if status != "ready" {
		return "", "", editorialUnavailable()
	}
	if !revisionMatch {
		return "", "", scheduleConflict("stale_revision")
	}
	if !designated || !workerReady {
		return "", "", previewUnavailable()
	}
	return runID, mode, nil
}

func (a App) checkEditorialPreview(r *http.Request, campaignID, slotID string, actor sessionInfo, expectedRunID string) (string, string, error) {
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return "", "", err
	}
	defer func() { _ = tx.Rollback() }()
	runID, mode, err := loadEditorialPreviewRun(ctx, tx, campaignID, slotID, actor, a.Store.Environment, a.workerFolderIDs(), expectedRunID)
	if err != nil {
		return "", "", err
	}
	if err := tx.Commit(); err != nil {
		return "", "", err
	}
	return runID, mode, nil
}

func (a App) fetchEditorialPreview(w http.ResponseWriter, r *http.Request, campaignID, slotID string, actor sessionInfo) (*editorial.Edition, bool) {
	runID, mode, err := a.checkEditorialPreview(r, campaignID, slotID, actor, "")
	if err != nil {
		failSchedule(w, err)
		return nil, false
	}
	if a.editorialRelay == nil {
		failSchedule(w, previewUnavailable())
		return nil, false
	}
	request, ok := a.editorialRelay.add(runID, mode)
	if !ok {
		failSchedule(w, previewUnavailable())
		return nil, false
	}
	defer a.editorialRelay.remove(request.ID)

	timer := time.NewTimer(editorialPreviewWait)
	defer timer.Stop()
	select {
	case edition := <-request.result:
		if edition == nil || !editorial.ValidPreviewEdition(edition) ||
			!editorialPreviewMatchesMode(edition, request.Mode) {
			failSchedule(w, previewUnavailable())
			return nil, false
		}
		actor, ok = a.liveRole(w, r, false)
		if !ok {
			return nil, false
		}
		if !requireEditorialOperator(w, actor) {
			return nil, false
		}
		currentRunID, currentMode, err := a.checkEditorialPreview(r, campaignID, slotID, actor, runID)
		if err != nil {
			failSchedule(w, err)
			return nil, false
		}
		if currentRunID != runID || currentMode != request.Mode ||
			!editorialPreviewMatchesMode(edition, currentMode) {
			failSchedule(w, previewUnavailable())
			return nil, false
		}
		return edition, true
	case <-timer.C:
		failSchedule(w, previewUnavailable())
		return nil, false
	case <-r.Context().Done():
		return nil, false
	}
}

func (a App) previewEditorial(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := a.liveRole(w, r, false)
	if !ok {
		return
	}
	if !requireEditorialOperator(w, actor) {
		return
	}
	edition, ok := a.fetchEditorialPreview(w, r, r.PathValue("id"), r.PathValue("slot"), actor)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	send(w, http.StatusOK, *edition)
}

func (a App) authenticateEditorialWorker(w http.ResponseWriter, r *http.Request) bool {
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return false
	}
	defer func() { _ = tx.Rollback() }()
	if !a.authorizeWorker(w, r, ctx, tx) {
		return false
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return false
	}
	return true
}

func (a App) claimEditorialPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !a.authenticateEditorialWorker(w, r) {
		return
	}
	if !requireEmptyBody(w, r) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	if a.editorialRelay == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	claim, ok := a.editorialRelay.claim()
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	send(w, http.StatusOK, claim)
}

func (a App) settleEditorialPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !a.authenticateEditorialWorker(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, editorial.PreviewJSONBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var in editorial.PreviewResult
	if err := decoder.Decode(&in); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	if in.Edition != nil && !editorial.ValidPreviewEdition(in.Edition) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	if a.editorialRelay == nil {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	ok, mismatch := a.editorialRelay.settle(r.PathValue("request"), in.Edition)
	if mismatch {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	if !ok {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
