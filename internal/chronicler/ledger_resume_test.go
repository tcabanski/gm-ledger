// SPDX-License-Identifier: GPL-3.0-or-later
package chronicler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func ledgerStoppedRun(t *testing.T, spec Spec) {
	t.Helper()
	stop := make(chan struct{})
	close(stop)
	spec.StopRequested = stop
	result, err := Generate(context.Background(), spec)
	if !errors.Is(err, ErrRunStopped) || result.Status != "stopped" {
		t.Fatalf("stop setup: result=%+v err=%v", result, err)
	}
}

func rewriteLedgerRun(t *testing.T, spec Spec, mutate func(*Run)) {
	t.Helper()
	app, err := openApp(adapterConfig(spec))
	if err != nil {
		t.Fatalf("openApp: %v", err)
	}
	defer app.close()
	run, err := app.load(spec.RunID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	mutate(&run)
	if err := app.save(&run, "test", run.Reason); err != nil {
		t.Fatalf("save: %v", err)
	}
}

func makeLedgerRunResumable(t *testing.T, spec Spec) {
	t.Helper()
	rewriteLedgerRun(t, spec, func(r *Run) {
		data, err := runData(*r)
		if err != nil {
			t.Fatalf("runData: %v", err)
		}
		data.Analysis = nil
		setData(r, data)
	})
}

func TestLedgerResumeRejectsMissingHeldAndUncertainWithoutReplay(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		var calls atomic.Int64
		spec := ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			http.Error(w, "unexpected", http.StatusInternalServerError)
		})
		if _, err := Resume(context.Background(), spec); !errors.Is(err, ErrResumeUnavailable) {
			t.Fatalf("missing Resume err=%v, want ErrResumeUnavailable", err)
		}
		if calls.Load() != 0 {
			t.Fatalf("missing run made %d provider calls", calls.Load())
		}
		app, err := openApp(adapterConfig(spec))
		if err != nil {
			t.Fatalf("openApp: %v", err)
		}
		defer app.close()
		if _, err := app.load(spec.RunID); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("missing Resume created run: %v", err)
		}
	})

	t.Run("held", func(t *testing.T) {
		var calls atomic.Int64
		spec := ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			http.Error(w, "unexpected", http.StatusInternalServerError)
		})
		ledgerStoppedRun(t, spec)
		makeLedgerRunResumable(t, spec)
		rewriteLedgerRun(t, spec, func(r *Run) {
			r.Status, r.Reason = "held", "keep held"
		})
		before := readStoredRun(t, spec)
		if _, err := Resume(context.Background(), spec); !errors.Is(err, ErrResumeUnavailable) {
			t.Fatalf("held Resume err=%v, want ErrResumeUnavailable", err)
		}
		after := readStoredRun(t, spec)
		if calls.Load() != 0 || after.Version != before.Version || after.Status != "held" || after.Reason != "keep held" {
			t.Fatalf("held Resume replayed or advanced: calls=%d before=%d after=%+v", calls.Load(), before.Version, after)
		}
	})

	t.Run("uncertain", func(t *testing.T) {
		var calls atomic.Int64
		spec := ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			http.Error(w, "unexpected", http.StatusInternalServerError)
		})
		ledgerStoppedRun(t, spec)
		makeLedgerRunResumable(t, spec)
		rewriteLedgerRun(t, spec, func(r *Run) {
			r.Reason, r.StopUncertain = stopUncertainReason, true
		})
		before := readStoredRun(t, spec)
		if _, err := Resume(context.Background(), spec); !errors.Is(err, ErrResumeUnavailable) {
			t.Fatalf("uncertain Resume err=%v, want ErrResumeUnavailable", err)
		}
		after := readStoredRun(t, spec)
		if calls.Load() != 0 || after.Version != before.Version || !after.StopUncertain || after.Reason != stopUncertainReason {
			t.Fatalf("uncertain Resume replayed or advanced: calls=%d before=%d after=%+v", calls.Load(), before.Version, after)
		}
	})
}

func TestLedgerResumeDuplicateDoesNotReplay(t *testing.T) {
	var calls atomic.Int64
	spec := ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "controlled failure", http.StatusServiceUnavailable)
	})
	ledgerStoppedRun(t, spec)
	makeLedgerRunResumable(t, spec)
	if calls.Load() != 0 {
		t.Fatalf("stopped run made %d provider calls", calls.Load())
	}
	result, err := Resume(context.Background(), spec)
	if err == nil || errors.Is(err, ErrResumeUnavailable) {
		t.Fatalf("first Resume result=%+v err=%v", result, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("first Resume calls=%d, want 1", calls.Load())
	}
	before := readStoredRun(t, spec)
	if _, err := Resume(context.Background(), spec); !errors.Is(err, ErrResumeUnavailable) {
		t.Fatalf("duplicate Resume err=%v, want ErrResumeUnavailable", err)
	}
	after := readStoredRun(t, spec)
	if calls.Load() != 1 || after.Version != before.Version {
		t.Fatalf("duplicate Resume replayed or advanced: calls=%d before=%d after=%+v", calls.Load(), before.Version, after)
	}
}

func TestLedgerResumeUsesPinnedModelAndStagedArchive(t *testing.T) {
	var calls atomic.Int64
	var mu sync.Mutex
	var payload []byte
	spec := ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls.Add(1)
		payload = append([]byte(nil), body...)
		mu.Unlock()
		http.Error(w, "controlled failure", http.StatusServiceUnavailable)
	})
	ledgerStopped := spec
	ledgerStoppedRun(t, ledgerStopped)
	makeLedgerRunResumable(t, ledgerStopped)
	before := readStoredRun(t, ledgerStopped)
	if before.Version == 0 || before.ModelRevision == "" {
		t.Fatalf("stopped setup incomplete: %+v", before)
	}
	models, err := os.ReadFile(ledgerStopped.ModelsPath)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.ReplaceAll(string(models), "Sol", "Replacement")
	changed = strings.ReplaceAll(changed, "Astra", "Replacement")
	if err := os.WriteFile(ledgerStopped.ModelsPath, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(ledgerStopped.ArchivePath); err != nil {
		t.Fatal(err)
	}

	result, err := Resume(context.Background(), ledgerStopped)
	if err == nil || errors.Is(err, ErrResumeUnavailable) {
		t.Fatalf("Resume result=%+v err=%v", result, err)
	}
	if calls.Load() != 1 || result.RunID != ledgerStopped.RunID {
		t.Fatalf("Resume calls=%d run=%q", calls.Load(), result.RunID)
	}
	var request struct {
		Model    string `json:"model"`
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	mu.Lock()
	got := append([]byte(nil), payload...)
	mu.Unlock()
	if err := json.Unmarshal(got, &request); err != nil {
		t.Fatal(err)
	}
	if request.Model != "Astra" || len(request.Messages) == 0 ||
		!strings.Contains(request.Messages[len(request.Messages)-1].Content, "The lantern burns blue.") {
		t.Fatalf("Resume used wrong model or source: %s", got)
	}
	app, err := openResumeApp(ledgerStopped)
	if err != nil {
		t.Fatalf("openResumeApp: %v", err)
	}
	defer app.close()
	after, err := app.load(ledgerStopped.RunID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if after.ID != before.ID || after.ModelRevision != before.ModelRevision ||
		after.Status == "stopped" {
		t.Fatalf("Resume state mismatch: before=%+v after=%+v", before, after)
	}
}
