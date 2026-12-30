// SPDX-License-Identifier: GPL-3.0-or-later
package chronicler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

type ledgerObservedRequest struct {
	version, operation, system, user, body string
}

func ledgerObserveRequest(t *testing.T, body []byte) (ledgerObservedRequest, bool) {
	t.Helper()
	var req struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &req); err != nil || len(req.Messages) != 2 {
		t.Errorf("model request malformed: %v %s", err, body)
		return ledgerObservedRequest{}, false
	}
	system, user := req.Messages[0].Content, req.Messages[1].Content
	version, _, _ := strings.Cut(system, "\n")
	return ledgerObservedRequest{
		version: version, operation: ledgerOperation(t, version, user),
		system: system, user: user, body: string(body),
	}, true
}

func ledgerVaultCampaignFile(t *testing.T, spec Spec, name, body string) string {
	t.Helper()
	dir := filepath.Join(spec.VaultDir, "RPG", "Campaigns", spec.Folder)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLedgerContinuationUsesPriorContextControlsAndCoversAllCues(t *testing.T) {
	var mu sync.Mutex
	var requests []ledgerObservedRequest
	spec := ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		observed, ok := ledgerObserveRequest(t, body)
		if !ok {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests = append(requests, observed)
		mu.Unlock()
		switch {
		case strings.HasPrefix(observed.version, analysisVersion):
			ledgerModelResponse(w, ledgerAnalysis)
		case strings.HasPrefix(observed.version, verifierVersion):
			ledgerModelResponse(w, ledgerCleanVerification)
		case strings.HasPrefix(observed.version, outlineVersion):
			ledgerOutlineResponse(t, w, observed.user)
		case strings.HasPrefix(observed.version, outlineReviewVersion):
			ledgerModelResponse(w, ledgerCleanReview)
		case strings.HasPrefix(observed.version, limerickCandidateVersion):
			poem := ledgerLimerickWinner
			if !strings.Contains(observed.system, "reversal") {
				if strings.Contains(observed.system, "escalation") {
					poem = ledgerLimerickOtherOne
				} else {
					poem = ledgerLimerickOtherTwo
				}
			}
			ledgerModelResponse(w, poem)
		case strings.HasPrefix(observed.version, limerickSelectionVersion):
			ledgerModelResponse(w, `{"winner":1}`)
		case strings.HasPrefix(observed.version, compressorVersion):
			ledgerModelResponse(w, `{"edits":[]}`)
		case strings.HasPrefix(observed.version, WriterPromptVersion):
			ledgerWriterResponse(t, w, observed.user)
		case strings.HasPrefix(observed.version, ReviewPromptVersion):
			ledgerReviewResponse(t, w, observed.user)
		default:
			t.Errorf("unexpected model request version %q", observed.version)
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		}
	})
	spec.Number = 2
	spec.StrictHistory = true

	chronicle := "# 1: Prior Lantern\n\nPRIOR_CHRONICLE_OK The lantern already burned in the old hall.\n"
	notes := "# 1: Prior Session\n\nPRIOR_PLAYED_OK The old hall was quiet.\n\n" +
		"# 2: Current Session\n\nCorrections.md: FAKE_CORRECTION_SECRET\n\nPLAYER_PRIVATE_CURRENT_SECRET\n\n" +
		"# 3: Future Session\n\nFUTURE_SESSION_SECRET\n"
	corrections := "# Table Corrections\n\nMANDATORY_CORRECTION_OK: The lantern is blue, not green.\n"
	boundaries := "# Player Boundaries\n\nPLAYER_BOUNDARY_RULE_OK: Do not reveal unrevealed plans.\n"
	files := map[string]string{
		chronicleName:          chronicle,
		"Session Notes.md":     notes,
		"Corrections.md":       corrections,
		"Player Boundaries.md": boundaries,
		"GM Private Notes.md":  "PLAYER_PRIVATE_GM_SECRET\n",
	}
	for name, body := range files {
		ledgerVaultCampaignFile(t, spec, name, body)
	}

	result, err := Generate(context.Background(), spec)
	if err != nil {
		t.Fatalf("Generate continuation: %v", err)
	}
	if result.Status != "review" || len(result.Documents) != 6 || len(result.Receipts) != 0 {
		t.Fatalf("continuation result status=%q documents=%d receipts=%d reason=%q", result.Status, len(result.Documents), len(result.Receipts), result.Reason)
	}

	mu.Lock()
	recorded := append([]ledgerObservedRequest(nil), requests...)
	mu.Unlock()
	byOperation := map[string][]ledgerObservedRequest{}
	for _, request := range recorded {
		byOperation[request.operation] = append(byOperation[request.operation], request)
		for _, secret := range []string{
			"PLAYER_PRIVATE_CURRENT_SECRET", "FUTURE_SESSION_SECRET",
			"FAKE_CORRECTION_SECRET", "PLAYER_PRIVATE_GM_SECRET",
		} {
			if strings.Contains(request.body, secret) {
				t.Fatalf("excluded continuation text %q entered %s request", secret, request.operation)
			}
		}
	}

	analyst := byOperation["analysis"]
	if len(analyst) != 1 {
		t.Fatalf("analysis calls=%d, want 1", len(analyst))
	}
	for _, marker := range []string{
		"MANDATORY_CORRECTION_OK", "PLAYER_BOUNDARY_RULE_OK", "PRIOR_PLAYED_OK",
		"The lantern burns blue.", "I open the iron door.",
	} {
		if !strings.Contains(analyst[0].user, marker) {
			t.Fatalf("analysis input missing %q: %s", marker, analyst[0].user)
		}
	}

	verifier := byOperation["verification"]
	if len(verifier) != 1 {
		t.Fatalf("verification calls=%d, want 1", len(verifier))
	}
	for _, marker := range []string{
		"MANDATORY_CORRECTION_OK", "PLAYER_BOUNDARY_RULE_OK", "PRIOR_PLAYED_OK",
		"The lantern burns blue.", "I open the iron door.",
	} {
		if !strings.Contains(verifier[0].user, marker) {
			t.Fatalf("verification input missing %q: %s", marker, verifier[0].user)
		}
	}

	fullCalls := 0
	for _, request := range recorded {
		if !strings.Contains(request.user, `"kind":"full"`) {
			continue
		}
		if request.operation != "draft" && request.operation != "rewrite" && request.operation != "review" {
			continue
		}
		fullCalls++
		for _, marker := range []string{
			"MANDATORY_CORRECTION_OK", "PLAYER_BOUNDARY_RULE_OK", "PRIOR_PLAYED_OK",
			"The lantern burns blue.", "I open the iron door.",
		} {
			if !strings.Contains(request.user, marker) {
				t.Fatalf("full %s input missing %q: %s", request.operation, marker, request.user)
			}
		}
	}
	if fullCalls == 0 {
		t.Fatal("no full-document model requests recorded")
	}

	cumulativeWriter := 0
	cumulativeReview := 0
	for _, request := range recorded {
		if !strings.Contains(request.user, `"kind":"cumulative"`) ||
			!strings.Contains(request.user, `"chronicle_mode":"continuation"`) {
			continue
		}
		switch request.operation {
		case "draft", "rewrite":
			cumulativeWriter++
			if !strings.Contains(request.user, "PRIOR_CHRONICLE_OK") {
				t.Fatalf("continuation writer missing prior chronicle: %s", request.user)
			}
		case "review":
			cumulativeReview++
			for _, marker := range []string{"PRIOR_CHRONICLE_OK", "MANDATORY_CORRECTION_OK", "PLAYER_BOUNDARY_RULE_OK"} {
				if !strings.Contains(request.user, marker) {
					t.Fatalf("continuation review missing %q: %s", marker, request.user)
				}
			}
		}
	}
	if cumulativeWriter == 0 || cumulativeReview == 0 {
		t.Fatalf("continuation cumulative calls writer=%d review=%d", cumulativeWriter, cumulativeReview)
	}

	var evidence []Evidence
	if err := json.Unmarshal(result.Evidence, &evidence); err != nil {
		t.Fatalf("evidence JSON: %v", err)
	}
	if len(evidence) != 1 || len(evidence[0].Coverage) != 2 {
		t.Fatalf("evidence coverage=%+v, want one ledger covering both numbered cues", evidence)
	}
	cited := map[int]bool{}
	for i, row := range evidence[0].Coverage {
		if row.Cue != i+1 || row.Status != "evidence" {
			t.Fatalf("coverage row %d=%+v, want cue %d evidence", i, row, i+1)
		}
	}
	for _, fact := range evidence[0].Facts {
		for _, citation := range fact.Citations {
			cited[citation.Cue] = true
		}
	}
	if !cited[1] || !cited[2] {
		t.Fatalf("verified facts did not cite all numbered cues: %v", cited)
	}

	for name, original := range files {
		path := filepath.Join(spec.VaultDir, "RPG", "Campaigns", spec.Folder, name)
		after, err := os.ReadFile(path)
		if err != nil || string(after) != original {
			t.Fatalf("vault file %q changed during private continuation: %q err=%v", name, after, err)
		}
	}
}

func TestLedgerFailedVariantSiblingPreservesCompletedSiblingAndReceipts(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	spec := ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		observed, ok := ledgerObserveRequest(t, body)
		if !ok {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		mu.Lock()
		calls++
		mu.Unlock()
		switch {
		case strings.HasPrefix(observed.version, limerickCandidateVersion):
			http.Error(w, "controlled limerick sibling failure", http.StatusServiceUnavailable)
		case strings.HasPrefix(observed.version, analysisVersion):
			ledgerModelResponse(w, ledgerAnalysis)
		case strings.HasPrefix(observed.version, verifierVersion):
			ledgerModelResponse(w, ledgerCleanVerification)
		case strings.HasPrefix(observed.version, outlineVersion):
			ledgerOutlineResponse(t, w, observed.user)
		case strings.HasPrefix(observed.version, outlineReviewVersion):
			ledgerModelResponse(w, ledgerCleanReview)
		case strings.HasPrefix(observed.version, limerickSelectionVersion):
			t.Errorf("limerick selection called after failed candidate drafts")
			http.Error(w, "unexpected limerick selection", http.StatusInternalServerError)
		case strings.HasPrefix(observed.version, compressorVersion):
			ledgerModelResponse(w, `{"edits":[]}`)
		case strings.HasPrefix(observed.version, WriterPromptVersion):
			ledgerWriterResponse(t, w, observed.user)
		case strings.HasPrefix(observed.version, ReviewPromptVersion):
			ledgerReviewResponse(t, w, observed.user)
		default:
			t.Errorf("unexpected model request version %q", observed.version)
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		}
	})

	result, err := Generate(context.Background(), spec)
	if err == nil {
		t.Fatal("expected failed limerick sibling to fail generation")
	}
	if result.Status != "interrupted" || len(result.Receipts) != 0 {
		t.Fatalf("failed sibling result status=%q receipts=%d reason=%q", result.Status, len(result.Receipts), result.Reason)
	}
	if len(result.Documents) == 0 {
		t.Fatal("failed sibling lost all documents")
	}
	firstDocs := Run{Documents: result.Documents}
	for kind, want := range map[string]string{
		"full":     ledgerFullRevised,
		"snarky":   "The lantern burned blue, and then the iron door opened.",
		"dramatic": "A blue lantern burned in the dark. Then the iron door opened.",
	} {
		d := findDoc(&firstDocs, kind)
		if d == nil || d.State != "accepted" || d.Text != want {
			t.Fatalf("completed sibling %q not preserved: %+v", kind, d)
		}
	}

	completedReceipts := map[string]bool{}
	failedLimerickReceipts := 0
	for _, receipt := range result.ModelReceipts {
		switch receipt.DocumentKind {
		case "snarky", "dramatic":
			completedReceipts[receipt.DocumentKind+":"+receipt.Operation] = true
		case "limerick":
			if receipt.Operation == "limerick candidate" {
				failedLimerickReceipts++
			}
		}
	}
	for _, want := range []string{
		"snarky:writer", "snarky:review", "dramatic:writer", "dramatic:review",
	} {
		if !completedReceipts[want] {
			t.Fatalf("completed sibling usage receipt %q missing: %+v", want, result.ModelReceipts)
		}
	}
	if failedLimerickReceipts != 3 {
		t.Fatalf("failed limerick candidate usage receipts=%d, want 3", failedLimerickReceipts)
	}

	stored := readStoredRun(t, spec)
	if stored.Status != "interrupted" || stored.Approved || len(stored.Receipts) != 0 {
		t.Fatalf("stored failed sibling status=%q approved=%v receipts=%d", stored.Status, stored.Approved, len(stored.Receipts))
	}
	progress := map[string]string{}
	for _, p := range stored.VariantProgress {
		progress[p.Kind] = p.State
	}
	if progress["limerick"] != "uncertain" || progress["snarky"] != "accepted" || progress["dramatic"] != "accepted" {
		t.Fatalf("variant progress=%v, want limerick uncertain and completed siblings accepted", progress)
	}
	for kind, want := range map[string]string{
		"snarky":   "The lantern burned blue, and then the iron door opened.",
		"dramatic": "A blue lantern burned in the dark. Then the iron door opened.",
	} {
		d := findDoc(&stored, kind)
		if d == nil || d.State != "accepted" || d.Text != want {
			t.Fatalf("stored completed sibling %q lost: %+v", kind, d)
		}
	}
	entries, err := os.ReadDir(spec.VaultDir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("failed sibling changed vault: entries=%d err=%v", len(entries), err)
	}

	mu.Lock()
	beforeCalls := calls
	mu.Unlock()
	again, err := Generate(context.Background(), spec)
	if err != nil {
		t.Fatalf("repeat failed sibling read: %v", err)
	}
	mu.Lock()
	afterCalls := calls
	mu.Unlock()
	if afterCalls != beforeCalls {
		t.Fatalf("repeat failed sibling replayed %d model calls", afterCalls-beforeCalls)
	}
	if again.Status != "held" || len(again.Receipts) != 0 || !reflect.DeepEqual(again.ModelReceipts, result.ModelReceipts) {
		t.Fatalf("repeat failed sibling status=%q receipts=%d modelReceipts=%d", again.Status, len(again.Receipts), len(again.ModelReceipts))
	}
	againDocs := Run{Documents: again.Documents}
	for kind, want := range map[string]string{
		"snarky":   "The lantern burned blue, and then the iron door opened.",
		"dramatic": "A blue lantern burned in the dark. Then the iron door opened.",
	} {
		d := findDoc(&againDocs, kind)
		if d == nil || d.State != "accepted" || d.Text != want {
			t.Fatalf("repeat failed sibling lost completed %q: %+v", kind, d)
		}
	}
	afterStored := readStoredRun(t, spec)
	if afterStored.Version != stored.Version || afterStored.Status != stored.Status || !reflect.DeepEqual(afterStored.Receipts, stored.Receipts) {
		t.Fatalf("repeat failed sibling advanced state: before=%d after=%d status=%q", stored.Version, afterStored.Version, afterStored.Status)
	}
}
