// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"gm-ledger/internal/editorial"
)

func TestEditorialEditStatusRelayLifecycleAndBound(t *testing.T) {
	relay := newEditorialEditStatusRelay()
	runID := strings.Repeat("a", 64)
	actionID := strings.Repeat("b", 64)
	request, ok := relay.add(runID, actionID)
	if !ok || request == nil {
		t.Fatal("add request failed")
	}
	claim, ok := relay.claim()
	if !ok || claim.ID != request.ID || claim.RunID != runID || claim.ActionID != actionID {
		t.Fatalf("claim = %+v, %v", claim, ok)
	}
	if _, ok := relay.claim(); ok {
		t.Fatal("request was claimed twice")
	}
	if ok, mismatch := relay.settle(request.ID, editorial.EditStatusResult{Status: "pending"}); ok || !mismatch {
		t.Fatalf("invalid settle = %v, %v", ok, mismatch)
	}
	if ok, mismatch := relay.settle(request.ID, editorial.EditStatusResult{Status: editorial.EditStatusMissing}); !ok || mismatch {
		t.Fatalf("missing settle = %v, %v", ok, mismatch)
	}
	if ok, mismatch := relay.settle(request.ID, editorial.EditStatusResult{Status: "accepted"}); ok || mismatch {
		t.Fatalf("duplicate settle = %v, %v", ok, mismatch)
	}
	result := <-request.result
	if result.Status != editorial.EditStatusMissing {
		t.Fatalf("result = %+v", result)
	}
	relay.remove(request.ID)

	bounded := newEditorialEditStatusRelay()
	requests := make([]*editorialEditStatusRequest, 0, editorialEditStatusMax)
	for i := 0; i < editorialEditStatusMax; i++ {
		request, ok := bounded.add(runID, strings.Repeat("c", 64))
		if !ok {
			t.Fatalf("add %d failed", i)
		}
		requests = append(requests, request)
	}
	if _, ok := bounded.add(runID, actionID); ok {
		t.Fatal("over-bound request accepted")
	}
	bounded.remove(requests[0].ID)
	if _, ok := bounded.add(runID, actionID); !ok {
		t.Fatal("removed request did not free bound")
	}
}

func TestEditorialEditStatusOfflineMapping(t *testing.T) {
	var ae *apiError
	err := editorialEditStatusFailure(previewUnavailable())
	if !errors.As(err, &ae) || ae.status != http.StatusServiceUnavailable || ae.code != "edit_unavailable" {
		t.Fatalf("mapped error = %#v", err)
	}
}
