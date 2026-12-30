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

type editorialModelViewRequest struct {
	ID      string
	result  chan *editorial.ModelView
	claimed bool
	settled bool
}

func newEditorialModelViewRelay() *editorialModelViewRelay {
	return &editorialModelViewRelay{requests: make(map[string]*editorialModelViewRequest)}
}

func (rel *editorialModelViewRelay) add() (*editorialModelViewRequest, bool) {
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
	request := &editorialModelViewRequest{
		ID:     requestID,
		result: make(chan *editorial.ModelView, 1),
	}
	rel.requests[requestID] = request
	rel.pending = append(rel.pending, request)
	return request, true
}

func (rel *editorialModelViewRelay) remove(requestID string) {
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

func (rel *editorialModelViewRelay) claim() (editorial.ModelViewClaim, bool) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	for len(rel.pending) > 0 {
		request := rel.pending[0]
		rel.pending = rel.pending[1:]
		if _, ok := rel.requests[request.ID]; !ok || request.claimed {
			continue
		}
		request.claimed = true
		return editorial.ModelViewClaim{ID: request.ID}, true
	}
	return editorial.ModelViewClaim{}, false
}

func (rel *editorialModelViewRelay) settle(requestID string, view *editorial.ModelView) (bool, bool) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	request, ok := rel.requests[requestID]
	if !ok || !request.claimed || request.settled {
		return false, false
	}
	if view != nil && !editorial.ValidModelView(view) {
		return false, true
	}
	select {
	case request.result <- view:
		request.settled = true
		return true, false
	default:
		return false, false
	}
}

func modelViewUnavailable() error {
	return &apiError{status: http.StatusServiceUnavailable, code: "model_view_unavailable"}
}

func (a *App) mountEditorialModelView(mux *http.ServeMux) {
	if a == nil || mux == nil || !a.ManagedEditorial {
		return
	}
	if a.editorialModelViewRelay == nil {
		a.editorialModelViewRelay = newEditorialModelViewRelay()
	}
	mux.HandleFunc("GET /api/campaigns/{id}/slots/{slot}/editorial/model-view", a.getEditorialModelView)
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
	if a.WorkerFolderID == "" {
		return modelViewUnavailable()
	}
	var designated, slotExists, workerReady bool
	err = tx.QueryRowContext(ctx, `
		select
			coalesce(c.worker_id, '') = $2 and coalesce(c.folder_id, '') = $3,
			exists (
				select 1 from slot s
				where s.campaign_id = c.id and s.id = $4
			),
			exists (
				select 1
				from worker w
				join worker_folder f on f.worker_id = w.id and f.id = $3
				where w.id = $2
					and w.environment = $5
					and w.last_seen > now() - interval '8 seconds'
			)
		from campaign c
		where c.id = $1`,
		campaignID, campaignWorkerID, a.WorkerFolderID, slotID, a.Store.Environment,
	).Scan(&designated, &slotExists, &workerReady)
	if errors.Is(err, sql.ErrNoRows) {
		return editorialUnavailable()
	}
	if err != nil {
		return err
	}
	if !slotExists {
		return editorialUnavailable()
	}
	if !designated || !workerReady {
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
	case view := <-request.result:
		if !editorial.ValidModelView(view) {
			failSchedule(w, modelViewUnavailable())
			return
		}
		actor, ok = a.liveRole(w, r, false)
		if !ok {
			return
		}
		if err := a.checkEditorialModelView(r, campaignID, slotID, actor); err != nil {
			failSchedule(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		send(w, http.StatusOK, *view)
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
	claim, ok := relay.claim()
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
	if in.View != nil && !editorial.ValidModelView(in.View) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	relay := a.editorialModelViewRelay
	if relay == nil {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	ok, mismatch := relay.settle(r.PathValue("request"), in.View)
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
