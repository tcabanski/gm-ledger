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

type editorialModelViewRelay struct {
	mu       sync.Mutex
	pending  []*editorialModelViewRequest
	requests map[string]*editorialModelViewRequest
}

type editorialModelViewActor struct {
	sessionHash string
	real        string
	effective   string
	mode        string
}

type editorialModelViewOutcome struct {
	result editorial.ModelViewResult
	err    error
}

type editorialModelViewRequest struct {
	ID         string
	result     chan editorialModelViewOutcome
	Change     *editorial.ModelViewChange
	CampaignID string
	SlotID     string
	Actor      editorialModelViewActor
	claimed    bool
	settled    bool
}

type editorialModelViewPending struct {
	ID         string
	Change     *editorial.ModelViewChange
	CampaignID string
	SlotID     string
	Actor      editorialModelViewActor
}

func newEditorialModelViewRelay() *editorialModelViewRelay {
	return &editorialModelViewRelay{requests: make(map[string]*editorialModelViewRequest)}
}

func (rel *editorialModelViewRelay) addRequest(change *editorial.ModelViewChange, campaignID, slotID string, actor editorialModelViewActor) (*editorialModelViewRequest, bool) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	if rel.requests == nil {
		rel.requests = make(map[string]*editorialModelViewRequest)
	}
	if len(rel.requests) >= 1 {
		return nil, false
	}
	requestID := id()
	for rel.requests[requestID] != nil {
		requestID = id()
	}
	var stored *editorial.ModelViewChange
	if change != nil {
		copy := *change
		stored = &copy
	}
	request := &editorialModelViewRequest{
		ID:         requestID,
		result:     make(chan editorialModelViewOutcome, 1),
		Change:     stored,
		CampaignID: campaignID,
		SlotID:     slotID,
		Actor:      actor,
	}
	rel.requests[requestID] = request
	rel.pending = append(rel.pending, request)
	return request, true
}

func (rel *editorialModelViewRelay) add() (*editorialModelViewRequest, bool) {
	return rel.addRequest(nil, "", "", editorialModelViewActor{})
}

func (rel *editorialModelViewRelay) addChange(change editorial.ModelViewChange, campaignID, slotID string, actor editorialModelViewActor) (*editorialModelViewRequest, bool) {
	return rel.addRequest(&change, campaignID, slotID, actor)
}

func (rel *editorialModelViewRelay) remove(requestID string) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	request, ok := rel.requests[requestID]
	if !ok {
		return
	}
	delete(rel.requests, requestID)
	for i, pending := range rel.pending {
		if pending.ID == requestID {
			rel.pending = append(rel.pending[:i], rel.pending[i+1:]...)
			break
		}
	}
	request.Change = nil
	request.Actor = editorialModelViewActor{}
}

func (rel *editorialModelViewRelay) peek() (editorialModelViewPending, bool) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	for _, request := range rel.pending {
		if _, ok := rel.requests[request.ID]; !ok || request.claimed || request.settled {
			continue
		}
		pending := editorialModelViewPending{
			ID:         request.ID,
			CampaignID: request.CampaignID,
			SlotID:     request.SlotID,
			Actor:      request.Actor,
		}
		if request.Change != nil {
			change := *request.Change
			pending.Change = &change
		}
		return pending, true
	}
	return editorialModelViewPending{}, false
}

func (rel *editorialModelViewRelay) commitClaim(requestID string) (editorial.ModelViewClaim, bool) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	request, ok := rel.requests[requestID]
	if !ok || request.claimed || request.settled {
		return editorial.ModelViewClaim{}, false
	}
	index := -1
	for i, pending := range rel.pending {
		if pending.ID == requestID {
			index = i
			break
		}
	}
	if index < 0 {
		return editorial.ModelViewClaim{}, false
	}
	rel.pending = append(rel.pending[:index], rel.pending[index+1:]...)
	request.claimed = true
	claim := editorial.ModelViewClaim{ID: request.ID}
	if request.Change != nil {
		change := *request.Change
		claim.Change = &change
		request.Change = nil
	}
	return claim, true
}

func (rel *editorialModelViewRelay) cancel(requestID string, err error) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	request, ok := rel.requests[requestID]
	if !ok || request.claimed || request.settled {
		return
	}
	request.settled = true
	request.Change = nil
	for i, pending := range rel.pending {
		if pending.ID == requestID {
			rel.pending = append(rel.pending[:i], rel.pending[i+1:]...)
			break
		}
	}
	select {
	case request.result <- editorialModelViewOutcome{err: err}:
	default:
	}
}

func validEditorialModelViewResult(result editorial.ModelViewResult) bool {
	if result.View != nil {
		return result.Status == "" && editorial.ValidModelView(result.View)
	}
	return editorial.ValidModelViewStatus(result.Status)
}

func (rel *editorialModelViewRelay) settle(requestID string, result editorial.ModelViewResult) (bool, bool) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	request, ok := rel.requests[requestID]
	if !ok || !request.claimed || request.settled {
		return false, false
	}
	if !validEditorialModelViewResult(result) {
		return false, true
	}
	select {
	case request.result <- editorialModelViewOutcome{result: result}:
		request.settled = true
		request.Change = nil
		return true, false
	default:
		return false, false
	}
}

func modelViewUnavailable() error {
	return &apiError{status: http.StatusServiceUnavailable, code: "model_view_unavailable"}
}

func editorialModelViewOperator(actor sessionInfo) bool {
	return editorialOperator(actor)
}

func editorialModelViewForActor(view editorial.ModelView, actor sessionInfo) editorial.ModelView {
	if !editorialModelViewOperator(actor) {
		view.Editable = nil
	}
	return view
}

func (a *App) mountEditorialModelView(mux *http.ServeMux) {
	if a == nil || mux == nil || !a.ManagedEditorial {
		return
	}
	if a.editorialModelViewRelay == nil {
		a.editorialModelViewRelay = newEditorialModelViewRelay()
	}
	mux.HandleFunc("GET /api/campaigns/{id}/slots/{slot}/editorial/model-view", a.getEditorialModelView)
	mux.HandleFunc("PUT /api/campaigns/{id}/slots/{slot}/editorial/model-view", a.putEditorialModelView)
	mux.HandleFunc("POST /api/worker/v1/editorial/model-view/claim", a.claimEditorialModelView)
	mux.HandleFunc("POST /api/worker/v1/editorial/model-view/{request}", a.settleEditorialModelView)
}

func (a App) checkEditorialModelView(r *http.Request, campaignID, slotID string, actor sessionInfo) error {
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	campaign, err := loadScheduleCampaign(ctx, tx, campaignID, false)
	if err != nil {
		return err
	}
	if !editorialPreviewAccess(actor, campaign) {
		return scheduleForbidden()
	}
	folderIDs := a.workerFolderIDs()
	if len(folderIDs) == 0 {
		return modelViewUnavailable()
	}
	var designated, slotExists, workerReady bool
	var folderID, folderLabel string
	err = tx.QueryRowContext(ctx, `
		select
			coalesce(c.worker_id, '') = $2 and coalesce(c.folder_id, '') = ANY($5::text[]),
			exists (
				select 1 from slot s
				where s.campaign_id = c.id and s.id = $3
			),
			exists (
				select 1
				from worker w
				join worker_folder f on f.worker_id = w.id and f.id = c.folder_id
				where w.id = $2
					and w.environment = $4
					and w.last_seen > now() - interval '8 seconds'
			),
			coalesce(c.folder_id, ''),
			coalesce((
				select f.label
				from worker_folder f
				where f.worker_id = $2 and f.id = c.folder_id
			), '')
		from campaign c
		where c.id = $1`,
		campaignID, campaignWorkerID, slotID, a.Store.Environment, folderIDs,
	).Scan(&designated, &slotExists, &workerReady, &folderID, &folderLabel)
	if errors.Is(err, sql.ErrNoRows) {
		return modelViewUnavailable()
	}
	if err != nil {
		return err
	}
	if !slotExists || !designated || !workerReady ||
		!workerFolderIn(folderIDs, folderID) ||
		!workerFolderMatchesDigest(a.Store.Environment, folderID, folderLabel) {
		return modelViewUnavailable()
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return nil
}

func (a App) checkEditorialModelViewPending(r *http.Request, pending editorialModelViewPending) error {
	if pending.Change == nil {
		return nil
	}
	if pending.Actor.mode != "normal" || pending.Actor.sessionHash == "" || pending.Actor.real == "" ||
		pending.Actor.effective == "" {
		return scheduleForbidden()
	}
	folderIDs := a.workerFolderIDs()
	if len(folderIDs) == 0 {
		return modelViewUnavailable()
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var sessionOK, operatorOK, designated, slotExists, workerReady bool
	var folderID, folderLabel string
	err = tx.QueryRowContext(ctx, `
		select
			exists (
				select 1
				from login_session s
				where s.token_hash = $1
					and s.expires_at > now()
					and s.account_id = $2
					and s.mode = 'normal'
					and s.mode = $3
					and coalesce(s.acting_account_id, s.account_id) = $4
			),
			exists (
				select 1 from operator_grant g
				where g.account_id = $2
			),
			coalesce(c.worker_id, '') = $5 and coalesce(c.folder_id, '') = ANY($9::text[]),
			exists (
				select 1 from slot s
				where s.campaign_id = c.id and s.id = $6
			),
			exists (
				select 1
				from worker w
				join worker_folder f on f.worker_id = w.id and f.id = c.folder_id
				where w.id = $5
					and w.environment = $8
					and w.last_seen > now() - interval '8 seconds'
			),
			coalesce(c.folder_id, ''),
			coalesce((
				select f.label
				from worker_folder f
				where f.worker_id = $5 and f.id = c.folder_id
			), '')
		from campaign c
		where c.id = $7`,
		pending.Actor.sessionHash, pending.Actor.real, pending.Actor.mode, pending.Actor.effective,
		campaignWorkerID, pending.SlotID, pending.CampaignID, a.Store.Environment, folderIDs,
	).Scan(&sessionOK, &operatorOK, &designated, &slotExists, &workerReady, &folderID, &folderLabel)
	if errors.Is(err, sql.ErrNoRows) {
		return modelViewUnavailable()
	}
	if err != nil {
		return err
	}
	if !sessionOK || !operatorOK {
		return scheduleForbidden()
	}
	if !slotExists || !designated || !workerReady ||
		!workerFolderIn(folderIDs, folderID) ||
		!workerFolderMatchesDigest(a.Store.Environment, folderID, folderLabel) {
		return modelViewUnavailable()
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return nil
}

func (a App) getEditorialModelView(w http.ResponseWriter, r *http.Request) {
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
	if err := a.checkEditorialModelView(r, campaignID, slotID, actor); err != nil {
		failSchedule(w, err)
		return
	}
	relay := a.editorialModelViewRelay
	if relay == nil {
		failSchedule(w, modelViewUnavailable())
		return
	}
	request, ok := relay.add()
	if !ok {
		failSchedule(w, modelViewUnavailable())
		return
	}
	defer relay.remove(request.ID)

	timer := time.NewTimer(editorialPreviewWait)
	defer timer.Stop()
	select {
	case outcome := <-request.result:
		if outcome.err != nil || outcome.result.View == nil || !editorial.ValidModelView(outcome.result.View) {
			failSchedule(w, modelViewUnavailable())
			return
		}
		actor, ok = a.liveRole(w, r, false)
		if !ok {
			return
		}
		if !requireEditorialOperator(w, actor) {
			return
		}
		if err := a.checkEditorialModelView(r, campaignID, slotID, actor); err != nil {
			failSchedule(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		send(w, http.StatusOK, editorialModelViewForActor(*outcome.result.View, actor))
	case <-timer.C:
		failSchedule(w, modelViewUnavailable())
	case <-r.Context().Done():
		return
	}
}

func (a App) putEditorialModelView(w http.ResponseWriter, r *http.Request) {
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
	if err := a.checkEditorialModelView(r, campaignID, slotID, actor); err != nil {
		failSchedule(w, err)
		return
	}
	var change editorial.ModelViewChange
	if err := readJSONLimit(w, r, &change, editorial.ModelViewJSONBytes); err != nil ||
		!editorial.ValidModelViewChange(&change) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || cookie.Value == "" {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	relay := a.editorialModelViewRelay
	if relay == nil {
		failSchedule(w, modelViewUnavailable())
		return
	}
	request, ok := relay.addChange(change, campaignID, slotID, editorialModelViewActor{
		sessionHash: digest(cookie.Value),
		real:        actor.real,
		effective:   actor.effective,
		mode:        actor.mode,
	})
	if !ok {
		failSchedule(w, modelViewUnavailable())
		return
	}
	defer relay.remove(request.ID)

	timer := time.NewTimer(editorialPreviewWait)
	defer timer.Stop()
	select {
	case outcome := <-request.result:
		current, ok := a.liveRole(w, r, true)
		if !ok {
			return
		}
		if !editorialModelViewOperator(current) || current.real != actor.real ||
			current.effective != actor.effective || current.mode != actor.mode {
			failSchedule(w, scheduleForbidden())
			return
		}
		if err := a.checkEditorialModelView(r, campaignID, slotID, current); err != nil {
			failSchedule(w, err)
			return
		}
		if outcome.err != nil {
			failSchedule(w, outcome.err)
			return
		}
		result := outcome.result
		if result.View != nil && result.Status == "" {
			if !editorial.ValidModelView(result.View) {
				failSchedule(w, modelViewUnavailable())
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			send(w, http.StatusOK, editorialModelViewForActor(*result.View, current))
			return
		}
		switch result.Status {
		case editorial.ModelViewStatusConflict:
			fail(w, http.StatusConflict, "conflict")
		default:
			failSchedule(w, modelViewUnavailable())
		}
	case <-timer.C:
		failSchedule(w, modelViewUnavailable())
	case <-r.Context().Done():
		return
	}
}

func (a App) claimEditorialModelView(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !a.authenticateEditorialWorker(w, r) {
		return
	}
	if !requireEmptyBody(w, r) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	relay := a.editorialModelViewRelay
	if relay == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	pending, ok := relay.peek()
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if pending.Change != nil {
		if err := a.checkEditorialModelViewPending(r, pending); err != nil {
			relay.cancel(pending.ID, err)
			failSchedule(w, err)
			return
		}
	}
	claim, ok := relay.commitClaim(pending.ID)
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	send(w, http.StatusOK, claim)
}

func (a App) settleEditorialModelView(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !a.authenticateEditorialWorker(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, editorial.ModelViewJSONBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var in editorial.ModelViewResult
	if err := decoder.Decode(&in); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	if !validEditorialModelViewResult(in) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	relay := a.editorialModelViewRelay
	if relay == nil {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	ok, mismatch := relay.settle(r.PathValue("request"), in)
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
