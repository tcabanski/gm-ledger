// SPDX-License-Identifier: GPL-3.0-or-later
package chronicler

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
)

func TestLedgerGenerateStoppedBeforeFirstCall(t *testing.T) {
	var calls atomic.Int64
	spec := ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "unexpected provider call", http.StatusInternalServerError)
	})
	stop := make(chan struct{})
	close(stop)
	spec.StopRequested = stop

	result, err := Generate(context.Background(), spec)
	if !errors.Is(err, ErrRunStopped) || !errors.Is(err, ErrStopped) {
		t.Fatalf("Generate error=%v, want stopped sentinel", err)
	}
	if result.Status != "stopped" || result.Reason != stopStoppedReason {
		t.Fatalf("result status=%q reason=%q", result.Status, result.Reason)
	}
	if len(result.Documents) != 0 || len(result.Receipts) != 0 {
		t.Fatalf("unexpected work: documents=%d receipts=%d", len(result.Documents), len(result.Receipts))
	}
	if calls.Load() != 0 {
		t.Fatalf("stop before first call made %d provider calls", calls.Load())
	}

	stored := readStoredRun(t, spec)
	if stored.Status != "stopped" || stored.Reason != stopStoppedReason || stored.StopUncertain || stored.StopResume != "" {
		t.Fatalf("stored run status=%q reason=%q uncertain=%v resume=%q", stored.Status, stored.Reason, stored.StopUncertain, stored.StopResume)
	}
	version := stored.Version

	again, err := Generate(context.Background(), spec)
	if err != nil {
		t.Fatalf("existing result read: %v", err)
	}
	if again.RunID != spec.RunID {
		t.Fatalf("existing result run=%q", again.RunID)
	}
	if calls.Load() != 0 {
		t.Fatalf("existing result read made %d provider calls", calls.Load())
	}
	after := readStoredRun(t, spec)
	if after.Version != version || after.Status != "stopped" || after.Reason != stopStoppedReason {
		t.Fatalf("existing result read advanced run: version=%d status=%q reason=%q", after.Version, after.Status, after.Reason)
	}
}

func readStoredRun(t *testing.T, spec Spec) Run {
	t.Helper()
	app, err := openApp(adapterConfig(spec))
	if err != nil {
		t.Fatalf("openApp: %v", err)
	}
	defer app.close()
	stored, err := app.load(spec.RunID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return stored
}

func TestStopSignalDoesNotAdvanceMissingOrHeldRun(t *testing.T) {
	spec := ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unexpected provider call", http.StatusInternalServerError)
	})
	app, err := openApp(adapterConfig(spec))
	if err != nil {
		t.Fatalf("openApp: %v", err)
	}
	if err := app.markStopping(spec.RunID); err != nil {
		t.Fatalf("mark missing stopping: %v", err)
	}
	if _, err := app.load(spec.RunID); err == nil {
		t.Fatal("stop recreated a missing run")
	}
	held := Run{ID: spec.RunID, CampaignID: adapterCampaignID(spec.CampaignID), Slot: spec.SlotID, Status: "held", Reason: "keep held", Private: true}
	if err := app.save(&held, "attention", held.Reason); err != nil {
		t.Fatalf("save held: %v", err)
	}
	version := held.Version
	if err := app.markStopping(spec.RunID); err != nil {
		t.Fatalf("mark held stopping: %v", err)
	}
	stored, err := app.load(spec.RunID)
	app.close()
	if err != nil {
		t.Fatalf("load held: %v", err)
	}
	if stored.Status != "held" || stored.Reason != "keep held" || stored.Version != version {
		t.Fatalf("stop changed held run: status=%q reason=%q version=%d want=%d", stored.Status, stored.Reason, stored.Version, version)
	}
}

func TestFinishStoppedRunClassifiesUnresolvedDispatch(t *testing.T) {
	spec := ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unexpected provider call", http.StatusInternalServerError)
	})
	app, err := openApp(adapterConfig(spec))
	if err != nil {
		t.Fatalf("openApp: %v", err)
	}
	defer app.close()
	base := Run{
		ID: spec.RunID, CampaignID: adapterCampaignID(spec.CampaignID),
		Campaign: spec.Campaign, Slot: spec.SlotID, Number: spec.Number,
		Status: "stopping", Reason: stopStoppingReason, Private: true,
	}
	unresolved := base
	unresolved.Documents = []Document{{Kind: "full", State: "drafting"}}
	if err := app.save(&unresolved, "draft", "reserved"); err != nil {
		t.Fatalf("save unresolved: %v", err)
	}
	result, stopped, err := finishStoppedRun(app, &unresolved, true, nil)
	if !stopped || !errors.Is(err, ErrRunStopped) || result.Status != "stopped" ||
		result.Reason != stopUncertainReason || !result.StopUncertain {
		t.Fatalf("unresolved stop result=%+v stopped=%v err=%v", result, stopped, err)
	}
	stored, err := app.load(spec.RunID)
	if err != nil || !stored.StopUncertain || stored.Status != "stopped" || stored.Reason != stopUncertainReason {
		t.Fatalf("stored unresolved stop=%+v err=%v", stored, err)
	}

	completed := base
	completed.Documents = []Document{{Kind: "full", State: "accepted"}}
	if err := app.save(&completed, "verdict", "accepted"); err != nil {
		t.Fatalf("save completed: %v", err)
	}
	result, stopped, err = finishStoppedRun(app, &completed, true, nil)
	if !stopped || !errors.Is(err, ErrRunStopped) || result.StopUncertain || result.Reason != stopStoppedReason {
		t.Fatalf("completed stop result=%+v stopped=%v err=%v", result, stopped, err)
	}

	failed := base
	failed.Documents = []Document{{Kind: "full", State: "accepted"}}
	if err := app.save(&failed, "verdict", "accepted"); err != nil {
		t.Fatalf("save failed: %v", err)
	}
	result, stopped, err = finishStoppedRun(app, &failed, true, errors.New("model failed"))
	if !stopped || !errors.Is(err, ErrRunStopped) || !result.StopUncertain || result.Reason != stopUncertainReason {
		t.Fatalf("model error stop result=%+v stopped=%v err=%v", result, stopped, err)
	}
}
