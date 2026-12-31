// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"gm-ledger/internal/editorial"
)

const editorialEditStatusMax = 16

type editorialEditStatusRelay struct {
	mu       sync.Mutex
	pending  []*editorialEditStatusRequest
	requests map[string]*editorialEditStatusRequest
}

type editorialEditStatusRequest struct {
	ID       string
	RunID    string
	ActionID string
	result   chan editorial.EditStatusResult
	claimed  bool
	settled  bool
}

func newEditorialEditStatusRelay() *editorialEditStatusRelay {
	return &editorialEditStatusRelay{requests: make(map[string]*editorialEditStatusRequest)}
}

func (rel *editorialEditStatusRelay) add(runID, actionID string) (*editorialEditStatusRequest, bool) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	if rel.requests == nil {
		rel.requests = make(map[string]*editorialEditStatusRequest)
	}
	if len(rel.requests) >= editorialEditStatusMax {
		return nil, false
	}
	requestID := id()
	for rel.requests[requestID] != nil {
		requestID = id()
	}
	request := &editorialEditStatusRequest{
		ID:       requestID,
		RunID:    runID,
		ActionID: actionID,
		result:   make(chan editorial.EditStatusResult, 1),
	}
	rel.requests[requestID] = request
	rel.pending = append(rel.pending, request)
	return request, true
}

func (rel *editorialEditStatusRelay) remove(requestID string) {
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

func (rel *editorialEditStatusRelay) claim() (editorial.EditStatusClaim, bool) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	for len(rel.pending) > 0 {
		request := rel.pending[0]
		rel.pending = rel.pending[1:]
		if _, ok := rel.requests[request.ID]; !ok || request.claimed || request.settled {
			continue
		}
		request.claimed = true
		return editorial.EditStatusClaim{
			ID:       request.ID,
			RunID:    request.RunID,
			ActionID: request.ActionID,
		}, true
	}
	return editorial.EditStatusClaim{}, false
}

func (rel *editorialEditStatusRelay) settle(requestID string, result editorial.EditStatusResult) (bool, bool) {
	rel.mu.Lock()
	defer rel.mu.Unlock()
	request, ok := rel.requests[requestID]
	if !ok || !request.claimed || request.settled {
		return false, false
	}
	if !editorial.ValidEditStatusResult(result) {
		return false, true
	}
	select {
	case request.result <- result:
		request.settled = true
		return true, false
	default:
		return false, false
	}
}

func editorialEditStatusFailure(err error) error {
	var ae *apiError
	if errors.As(err, &ae) && ae.status == http.StatusServiceUnavailable && ae.code == "preview_unavailable" {
		return editorialEditUnavailable()
	}
	return err
}

func sameEditorialEditActor(initial, current sessionInfo) bool {
	return initial.real == current.real &&
		initial.effective == current.effective &&
		initial.mode == current.mode &&
		initial.operator == current.operator &&
		initial.liveGrant == current.liveGrant
}

func (a App) getEditorialEditStatusFallback(w http.ResponseWriter, r *http.Request, actor sessionInfo, campaignID, slotID, runID, actionID string) {
	if !requireEditorialOperator(w, actor) {
		return
	}
	relay := a.editorialEditStatusRelay
	if relay == nil {
		failSchedule(w, editorialEditUnavailable())
		return
	}
	request, ok := relay.add(runID, actionID)
	if !ok {
		failSchedule(w, editorialEditUnavailable())
		return
	}
	defer relay.remove(request.ID)

	timer := time.NewTimer(editorialEditWait)
	defer timer.Stop()
	select {
	case result := <-request.result:
		if !editorial.ValidEditStatusResult(result) {
			failSchedule(w, editorialEditUnavailable())
			return
		}
		current, ok := a.liveRole(w, r, false)
		if !ok {
			return
		}
		if !requireEditorialOperator(w, current) {
			return
		}
		if !sameEditorialEditActor(actor, current) {
			failSchedule(w, scheduleForbidden())
			return
		}
		currentRunID, mode, err := a.checkEditorialPreview(r, campaignID, slotID, current, runID)
		if err != nil {
			failSchedule(w, editorialEditStatusFailure(err))
			return
		}
		if currentRunID != runID || mode != "model" {
			failSchedule(w, editorialUnavailable())
			return
		}
		if result.Status == editorial.EditStatusMissing {
			fail(w, http.StatusNotFound, "not_found")
			return
		}
		if !editorial.ValidEditOutcome(editorial.EditOutcome{Status: result.Status}) {
			failSchedule(w, editorialEditUnavailable())
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		send(w, http.StatusOK, editorial.EditOutcome{Status: result.Status})
	case <-timer.C:
		failSchedule(w, editorialEditUnavailable())
	case <-r.Context().Done():
		return
	}
}

func (a App) claimEditorialEditStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !a.authenticateEditorialWorker(w, r) {
		return
	}
	if !requireEmptyBody(w, r) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	relay := a.editorialEditStatusRelay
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

func (a App) settleEditorialEditStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !a.authenticateEditorialWorker(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, editorial.EditStatusJSONBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var in editorial.EditStatusResult
	if err := decoder.Decode(&in); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	if !editorial.ValidEditStatusResult(in) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	relay := a.editorialEditStatusRelay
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
