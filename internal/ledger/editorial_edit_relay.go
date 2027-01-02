// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"gm-ledger/internal/editorial"
)

const (
	editorialEditWait              = 4 * time.Second
	editorialEditPayloadTTL        = 4 * time.Second
	editorialEditMetadataTTL       = 10 * time.Minute
	editorialEditMaxRetained       = 64
	editorialEditStatusPending     = "pending"
	editorialEditStatusClaimed     = "claimed"
	editorialEditStatusUnavailable = "held"
)

type editorialEditRelay struct {
	mu       sync.Mutex
	pending  *editorialEditRequest
	requests map[string]*editorialEditRequest
}

type editorialEditActor struct {
	sessionHash string
	real        string
	effective   string
	mode        string
}

type editorialEditRequest struct {
	ID              string
	CampaignID      string
	SlotID          string
	RunID           string
	Kind            string
	Revision        int
	Actor           editorialEditActor
	replacement     string
	payloadExpires  time.Time
	metadataExpires time.Time
	status          string
	claiming        bool
	issued          bool
	workerClaimed   bool
	notified        bool
	result          chan error
}

type editorialEditPending struct {
	ID          string
	CampaignID  string
	SlotID      string
	RunID       string
	Kind        string
	Revision    int
	Replacement string
	Actor       editorialEditActor
}

func newEditorialEditRelay() *editorialEditRelay {
	return &editorialEditRelay{requests: make(map[string]*editorialEditRequest)}
}

func editorialEditUnavailable() error {
	return &apiError{status: http.StatusServiceUnavailable, code: "edit_unavailable"}
}

func editorialEditNotFound() error {
	return &apiError{status: http.StatusNotFound, code: "not_found"}
}

func editorialEditConflict() error {
	return &apiError{status: http.StatusConflict, code: "conflict"}
}

func (rel *editorialEditRelay) notifyLocked(request *editorialEditRequest, err error) {
	if request.notified {
		return
	}
	request.notified = true
	select {
	case request.result <- err:
	default:
	}
}

func (rel *editorialEditRelay) pruneLocked(now time.Time) {
	for id, request := range rel.requests {
		if !now.Before(request.metadataExpires) {
			request.replacement = ""
			if rel.pending == request {
				rel.pending = nil
			}
			if !request.issued {
				request.issued = true
				request.claiming = false
				request.status = editorialEditStatusUnavailable
				rel.notifyLocked(request, editorialEditUnavailable())
			}
			delete(rel.requests, id)
			continue
		}
		if request.replacement != "" && !now.Before(request.payloadExpires) {
			request.replacement = ""
			if !request.issued {
				request.claiming = false
				request.issued = true
				request.status = editorialEditStatusUnavailable
				if rel.pending == request {
					rel.pending = nil
				}
				rel.notifyLocked(request, editorialEditUnavailable())
			}
		}
	}
}

func (rel *editorialEditRelay) add(action editorial.EditAction, campaignID, slotID, runID string, actor editorialEditActor, now time.Time) (*editorialEditRequest, error) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	if rel.requests == nil {
		rel.requests = make(map[string]*editorialEditRequest)
	}
	rel.pruneLocked(now)
	if _, exists := rel.requests[action.ID]; exists {
		return nil, editorialEditConflict()
	}
	if rel.pending != nil || len(rel.requests) >= editorialEditMaxRetained {
		return nil, editorialEditUnavailable()
	}
	request := &editorialEditRequest{
		ID:              action.ID,
		CampaignID:      campaignID,
		SlotID:          slotID,
		RunID:           runID,
		Kind:            action.Kind,
		Revision:        action.Revision,
		Actor:           actor,
		replacement:     action.Replacement,
		payloadExpires:  now.Add(editorialEditPayloadTTL),
		metadataExpires: now.Add(editorialEditMetadataTTL),
		status:          editorialEditStatusPending,
		result:          make(chan error, 1),
	}
	rel.requests[request.ID] = request
	rel.pending = request
	return request, nil
}

func (rel *editorialEditRelay) expirePending(id string) bool {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	rel.pruneLocked(time.Now())
	request, ok := rel.requests[id]
	if !ok || request.issued {
		return false
	}
	request.replacement = ""
	request.claiming = false
	request.issued = true
	request.status = editorialEditStatusUnavailable
	if rel.pending == request {
		rel.pending = nil
	}
	return true
}

func (rel *editorialEditRelay) peek(now time.Time) (*editorialEditPending, bool) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	rel.pruneLocked(now)
	request := rel.pending
	if request == nil || request.issued || request.claiming || request.replacement == "" {
		return nil, false
	}
	request.claiming = true
	return &editorialEditPending{
		ID:          request.ID,
		CampaignID:  request.CampaignID,
		SlotID:      request.SlotID,
		RunID:       request.RunID,
		Kind:        request.Kind,
		Revision:    request.Revision,
		Replacement: request.replacement,
		Actor:       request.Actor,
	}, true
}

func (rel *editorialEditRelay) cancelClaim(id string, err error) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	request, ok := rel.requests[id]
	if !ok || request.issued {
		return
	}
	request.replacement = ""
	request.claiming = false
	request.issued = true
	request.status = editorialEditStatusUnavailable
	if rel.pending == request {
		rel.pending = nil
	}
	rel.notifyLocked(request, err)
}

func (rel *editorialEditRelay) commitClaim(id string, now time.Time) bool {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	rel.pruneLocked(now)
	request, ok := rel.requests[id]
	if !ok || !request.claiming || request.issued || request.replacement == "" {
		return false
	}
	request.claiming = false
	request.replacement = ""
	request.issued = true
	request.workerClaimed = true
	request.status = editorialEditStatusClaimed
	if rel.pending == request {
		rel.pending = nil
	}
	rel.notifyLocked(request, nil)
	return true
}

func (rel *editorialEditRelay) outcome(id, status string, now time.Time) error {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	rel.pruneLocked(now)
	request, ok := rel.requests[id]
	if !ok {
		return editorialEditNotFound()
	}
	if !request.workerClaimed {
		return editorialEditConflict()
	}
	switch request.status {
	case editorialEditStatusClaimed:
	case "accepted", "held", "rejected", "uncertain":
		if request.status == status {
			return nil
		}
		return editorialEditConflict()
	default:
		return editorialEditConflict()
	}
	request.status = status
	request.metadataExpires = now.Add(editorialEditMetadataTTL)
	return nil
}

func (rel *editorialEditRelay) status(id, campaignID, slotID, runID string, now time.Time) (string, bool) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	rel.pruneLocked(now)
	request, ok := rel.requests[id]
	if !ok || request.CampaignID != campaignID || request.SlotID != slotID || request.RunID != runID {
		return "", false
	}
	return request.status, true
}

func (a *App) mountEditorialEdit(mux *http.ServeMux) {
	if a == nil || mux == nil || !a.ManagedEditorial {
		return
	}
	if a.editorialEditRelay == nil {
		a.editorialEditRelay = newEditorialEditRelay()
	}
	if a.editorialEditStatusRelay == nil {
		a.editorialEditStatusRelay = newEditorialEditStatusRelay()
	}
	mux.HandleFunc("POST /api/campaigns/{id}/slots/{slot}/editorial/edit", a.requestEditorialEdit)
	mux.HandleFunc("GET /api/campaigns/{id}/slots/{slot}/editorial/edit/{action}", a.getEditorialEdit)
	mux.HandleFunc("POST /api/worker/v1/editorial/edits/claim", a.claimEditorialEdit)
	mux.HandleFunc("POST /api/worker/v1/editorial/edits/{action}", a.settleEditorialEdit)
	mux.HandleFunc("POST /api/worker/v1/editorial/edit-status/claim", a.claimEditorialEditStatus)
	mux.HandleFunc("POST /api/worker/v1/editorial/edit-status/{request}", a.settleEditorialEditStatus)
}

func (a App) authorizeEditorialEdit(r *http.Request, campaignID, slotID string, actor sessionInfo) (string, error) {
	if !editorialOperator(actor) {
		return "", scheduleForbidden()
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	current, err := lockScheduleCampaign(ctx, tx, campaignID, actor, scheduleModeWrite)
	if err != nil {
		return "", err
	}
	expected, ok := ifMatchRevision(r)
	if !ok {
		return "", &apiError{status: http.StatusUnprocessableEntity, code: "invalid_if_match"}
	}
	if expected != current.Revision {
		return "", scheduleConflict("stale_revision")
	}
	runID, mode, err := a.checkEditorialPreview(r, campaignID, slotID, actor, "")
	if err != nil {
		return "", err
	}
	if mode != "model" {
		return "", editorialUnavailable()
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return runID, nil
}

func (a App) finishEditorialEdit(w http.ResponseWriter, r *http.Request, err error, campaignID, slotID, runID string) {
	if err != nil {
		failSchedule(w, err)
		return
	}
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if !requireEditorialOperator(w, actor) {
		return
	}
	currentRunID, mode, err := a.checkEditorialPreview(r, campaignID, slotID, actor, runID)
	if err != nil {
		failSchedule(w, err)
		return
	}
	if currentRunID != runID || mode != "model" {
		failSchedule(w, editorialUnavailable())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusAccepted)
}

func (a App) requestEditorialEdit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if !requireEditorialOperator(w, actor) {
		return
	}
	campaignID := r.PathValue("id")
	slotID := r.PathValue("slot")
	runID, err := a.authorizeEditorialEdit(r, campaignID, slotID, actor)
	if err != nil {
		failSchedule(w, err)
		return
	}
	var action editorial.EditAction
	if err := readJSONLimit(w, r, &action, editorial.PreviewJSONBytes); err != nil || !editorial.ValidEditAction(action) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || cookie.Value == "" {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	relay := a.editorialEditRelay
	if relay == nil {
		failSchedule(w, editorialEditUnavailable())
		return
	}
	request, err := relay.add(action, campaignID, slotID, runID, editorialEditActor{
		sessionHash: digest(cookie.Value),
		real:        actor.real,
		effective:   actor.effective,
		mode:        actor.mode,
	}, time.Now())
	if err != nil {
		failSchedule(w, err)
		return
	}
	action = editorial.EditAction{}
	timer := time.NewTimer(editorialEditWait)
	defer timer.Stop()
	select {
	case err := <-request.result:
		a.finishEditorialEdit(w, r, err, campaignID, slotID, runID)
	case <-timer.C:
		if relay.expirePending(request.ID) {
			failSchedule(w, editorialEditUnavailable())
			return
		}
		select {
		case err := <-request.result:
			a.finishEditorialEdit(w, r, err, campaignID, slotID, runID)
		default:
			failSchedule(w, editorialEditUnavailable())
		}
	case <-r.Context().Done():
		relay.expirePending(request.ID)
	}
}

func (a App) getEditorialEdit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := a.liveRole(w, r, false)
	if !ok {
		return
	}
	if !requireEditorialOperator(w, actor) {
		return
	}
	campaignID := r.PathValue("id")
	slotID := r.PathValue("slot")
	runID, mode, err := a.checkEditorialPreview(r, campaignID, slotID, actor, "")
	if err != nil {
		failSchedule(w, editorialEditStatusFailure(err))
		return
	}
	if mode != "model" {
		failSchedule(w, editorialUnavailable())
		return
	}
	actionID := r.PathValue("action")
	if !isLowerHexDigest(actionID) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if relay := a.editorialEditRelay; relay != nil {
		if status, ok := relay.status(actionID, campaignID, slotID, runID, time.Now()); ok {
			w.Header().Set("Cache-Control", "no-store")
			send(w, http.StatusOK, editorial.EditOutcome{Status: status})
			return
		}
	}
	a.getEditorialEditStatusFallback(w, r, actor, campaignID, slotID, runID, actionID)
}

func (a App) loadEditorialEditClaim(ctx context.Context, tx *sql.Tx, pending *editorialEditPending) (editorial.EditClaim, error) {
	var runID, status, mode, inputRaw, folderID, folderLabel string
	var revisionMatch, designated, folderScoped, actorSession, actorAdmin bool
	err := tx.QueryRowContext(ctx, `
		select r.id, r.status,
			case when r.input->>'mode' = 'model' then 'model' else '' end,
			r.input::text,
			r.revision = c.revision,
			r.worker_id = $4 and c.worker_id = $4 and coalesce(c.folder_id, '') = ANY($10::text[]),
			exists (
				select 1
				from worker_folder f
				join worker w on w.id = f.worker_id
				where f.worker_id = $4 and f.id = c.folder_id and w.environment = $5
			),
			exists (
				select 1
				from login_session s
				where s.token_hash = $6 and s.expires_at > now()
					and s.account_id = $7 and s.mode = 'normal' and s.mode = $8
					and coalesce(s.acting_account_id, s.account_id) = $9
			),
			exists (select 1 from operator_grant g where g.account_id = $7),
			coalesce(c.folder_id, ''),
			coalesce((
				select f.label
				from worker_folder f
				where f.worker_id = $4 and f.id = c.folder_id
			), '')
		from editorial_run r
		join campaign c on c.id = r.campaign_id
		join slot s on s.campaign_id = r.campaign_id and s.id = r.slot_id
		where r.campaign_id = $1 and r.slot_id = $2 and r.id = $3`,
		pending.CampaignID, pending.SlotID, pending.RunID,
		campaignWorkerID, a.Store.Environment,
		pending.Actor.sessionHash, pending.Actor.real, pending.Actor.mode, pending.Actor.effective,
		a.workerFolderIDs(),
	).Scan(&runID, &status, &mode, &inputRaw, &revisionMatch, &designated,
		&folderScoped, &actorSession, &actorAdmin, &folderID, &folderLabel)
	if errors.Is(err, sql.ErrNoRows) {
		return editorial.EditClaim{}, editorialUnavailable()
	}
	if err != nil {
		return editorial.EditClaim{}, err
	}
	if status != "ready" {
		return editorial.EditClaim{}, editorialUnavailable()
	}
	if !revisionMatch {
		return editorial.EditClaim{}, scheduleConflict("stale_revision")
	}
	if !designated || !folderScoped || mode != "model" ||
		!workerFolderIn(a.workerFolderIDs(), folderID) ||
		!workerFolderMatchesDigest(a.Store.Environment, folderID, folderLabel) {
		return editorial.EditClaim{}, scheduleForbidden()
	}
	if pending.Actor.mode != "normal" || pending.Actor.effective == "" ||
		!actorSession || !actorAdmin {
		return editorial.EditClaim{}, scheduleForbidden()
	}
	var input editorial.Input
	if err := json.Unmarshal([]byte(inputRaw), &input); err != nil {
		return editorial.EditClaim{}, err
	}
	input.FolderID = folderID
	return editorial.EditClaim{
		ID:          pending.ID,
		RunID:       runID,
		Kind:        pending.Kind,
		Revision:    pending.Revision,
		Replacement: pending.Replacement,
		Input:       input,
	}, nil
}

func (a App) claimEditorialEdit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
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
	relay := a.editorialEditRelay
	if relay == nil {
		if err := tx.Commit(); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	pending, ok := relay.peek(time.Now())
	if !ok {
		if err := tx.Commit(); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	claim, err := a.loadEditorialEditClaim(ctx, tx, pending)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			relay.cancelClaim(pending.ID, ae)
			failSchedule(w, ae)
			return
		}
		relay.cancelClaim(pending.ID, editorialEditUnavailable())
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		relay.cancelClaim(pending.ID, editorialEditUnavailable())
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if !relay.commitClaim(pending.ID, time.Now()) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	send(w, http.StatusOK, claim)
}

func (a App) settleEditorialEdit(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !a.authenticateEditorialWorker(w, r) {
		return
	}
	var in editorial.EditOutcome
	if err := readJSON(w, r, &in); err != nil || !editorial.ValidEditOutcome(in) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	relay := a.editorialEditRelay
	if relay == nil {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err := relay.outcome(r.PathValue("action"), in.Status, time.Now()); err != nil {
		failSchedule(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
