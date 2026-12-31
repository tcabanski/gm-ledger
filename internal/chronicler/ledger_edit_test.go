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
	"sync/atomic"
	"testing"
)

type ledgerEditReviewCall struct {
	model, candidate string
}

type ledgerEditFixture struct {
	spec    Spec
	reply   func(string) string
	after   func(http.ResponseWriter, string, string)
	calls   atomic.Int64
	editing atomic.Bool
	mu      sync.Mutex
	reviews []ledgerEditReviewCall
}

func newLedgerEditFixture(t *testing.T, reply func(string) string, after ...func(http.ResponseWriter, string, string)) *ledgerEditFixture {
	t.Helper()
	f := &ledgerEditFixture{reply: reply}
	if len(after) != 0 {
		f.after = after[0]
	}
	f.spec = ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.calls.Add(1)
		var req struct {
			Model    string `json:"model"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(body, &req); err != nil || len(req.Messages) != 2 {
			t.Errorf("model request malformed: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		version, _, _ := strings.Cut(req.Messages[0].Content, "\n")
		user := req.Messages[1].Content
		if f.editing.Load() {
			if f.after != nil {
				f.after(w, version, user)
				return
			}
			if !strings.HasPrefix(version, ReviewPromptVersion) {
				t.Errorf("edit made unexpected model request %q", version)
				http.Error(w, "unexpected request", http.StatusInternalServerError)
				return
			}
			var in struct {
				Input struct {
					Kind string `json:"kind"`
				} `json:"input"`
				Candidate string `json:"candidate"`
			}
			if err := json.Unmarshal([]byte(user), &in); err != nil {
				t.Errorf("edit review input: %v", err)
				http.Error(w, "bad review input", http.StatusInternalServerError)
				return
			}
			f.mu.Lock()
			f.reviews = append(f.reviews, ledgerEditReviewCall{req.Model, in.Candidate})
			f.mu.Unlock()
			ledgerModelResponse(w, f.reply(in.Candidate))
			return
		}
		switch {
		case strings.HasPrefix(version, analysisVersion):
			ledgerModelResponse(w, ledgerAnalysis)
		case strings.HasPrefix(version, verifierVersion):
			ledgerModelResponse(w, ledgerCleanVerification)
		case strings.HasPrefix(version, outlineVersion):
			ledgerOutlineResponse(t, w, user)
		case strings.HasPrefix(version, outlineReviewVersion):
			ledgerModelResponse(w, ledgerCleanReview)
		case strings.HasPrefix(version, limerickCandidateVersion):
			poem := ledgerLimerickWinner
			if !strings.Contains(req.Messages[0].Content, "reversal") {
				if strings.Contains(req.Messages[0].Content, "escalation") {
					poem = ledgerLimerickOtherOne
				} else {
					poem = ledgerLimerickOtherTwo
				}
			}
			ledgerModelResponse(w, poem)
		case strings.HasPrefix(version, limerickSelectionVersion):
			ledgerModelResponse(w, `{"winner":1}`)
		case strings.HasPrefix(version, compressorVersion):
			ledgerModelResponse(w, `{"edits":[]}`)
		case strings.HasPrefix(version, WriterPromptVersion):
			ledgerWriterResponse(t, w, user)
		case strings.HasPrefix(version, ReviewPromptVersion):
			ledgerReviewResponse(t, w, user)
		default:
			t.Errorf("unexpected generation model request %q", version)
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		}
	})
	first, err := Generate(context.Background(), f.spec)
	if err != nil || first.Status != "review" {
		t.Fatalf("baseline Generate: result=%+v err=%v", first, err)
	}
	f.editing.Store(true)
	return f
}

func ledgerEditDocument(t *testing.T, docs []Document, kind string) Document {
	t.Helper()
	for _, d := range docs {
		if d.Kind == kind {
			return d
		}
	}
	t.Fatalf("missing document %q", kind)
	return Document{}
}

func TestLedgerEditPrivateDraftReviewsNewRevisionWithoutRelease(t *testing.T) {
	f := newLedgerEditFixture(t, func(string) string { return ledgerCleanReview })
	before := readStoredRun(t, f.spec)
	prior := *findDoc(&before, "full")
	replacement := "The lantern burns bright blue.\n\nThe iron door opened."

	result, err := EditPrivateDraft(context.Background(), f.spec, "full", prior.Revision, replacement)
	if err != nil {
		t.Fatalf("EditPrivateDraft: %v", err)
	}
	if result.Status != "review" || len(result.Receipts) != 0 {
		t.Fatalf("result status=%q receipts=%d", result.Status, len(result.Receipts))
	}
	edited := ledgerEditDocument(t, result.Documents, "full")
	if edited.Revision != prior.Revision+1 || edited.Text != replacement || edited.State != "accepted" {
		t.Fatalf("edited document revision=%d state=%q text=%q", edited.Revision, edited.State, edited.Text)
	}
	wantPrior := Candidate{Revision: prior.Revision, Text: prior.Text, State: prior.State}
	if len(edited.History) != len(prior.History)+1 || edited.History[len(edited.History)-1] != wantPrior {
		t.Fatalf("prior accepted copy not retained in history: %+v", edited.History)
	}
	f.mu.Lock()
	reviews := append([]ledgerEditReviewCall(nil), f.reviews...)
	f.mu.Unlock()
	if len(reviews) != 1 || reviews[0].model != "Astra" || reviews[0].candidate != replacement {
		t.Fatalf("edit review calls=%+v", reviews)
	}
	stored := readStoredRun(t, f.spec)
	if stored.Approved || stored.Status != "review" || len(stored.Receipts) != 0 {
		t.Fatalf("stored run approved=%v status=%q receipts=%d", stored.Approved, stored.Status, len(stored.Receipts))
	}
	entries, err := os.ReadDir(f.spec.VaultDir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("vault changed without release: entries=%d err=%v", len(entries), err)
	}
	editedEvent := false
	for _, event := range result.Events {
		if strings.Contains(event.Stage, "publish") || strings.Contains(event.Stage, "release") {
			t.Fatalf("unexpected publication event: %+v", event)
		}
		if event.Stage == "edit" {
			editedEvent = true
		}
	}
	if !editedEvent {
		t.Fatal("missing edit review event")
	}
}

func TestLedgerEditPrivateDraftHoldsFindingsAndMechanicalFailures(t *testing.T) {
	t.Run("major review", func(t *testing.T) {
		f := newLedgerEditFixture(t, func(string) string { return ledgerMajorReview })
		before := readStoredRun(t, f.spec)
		prior := *findDoc(&before, "full")
		replacement := "The lantern burns bright blue.\n\nThe iron door opened."
		result, err := EditPrivateDraft(context.Background(), f.spec, "full", prior.Revision, replacement)
		if err != nil {
			t.Fatalf("EditPrivateDraft: %v", err)
		}
		edited := ledgerEditDocument(t, result.Documents, "full")
		if result.Status != "held" || edited.State != "held" || edited.Revision != prior.Revision+1 ||
			edited.Text != replacement || len(edited.Review) == 0 {
			t.Fatalf("major review result=%q document=%+v", result.Status, edited)
		}
		if last := edited.History[len(edited.History)-1]; last.Text != prior.Text || last.State != "accepted" {
			t.Fatalf("prior accepted history missing: %+v", last)
		}
		entries, err := os.ReadDir(f.spec.VaultDir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("vault changed without release: entries=%d err=%v", len(entries), err)
		}
	})

	t.Run("mechanical", func(t *testing.T) {
		f := newLedgerEditFixture(t, func(string) string { return ledgerCleanReview })
		before := readStoredRun(t, f.spec)
		prior := *findDoc(&before, "teaser")
		replacement := "Missing the required blank line"
		result, err := EditPrivateDraft(context.Background(), f.spec, "teaser", prior.Revision, replacement)
		if err != nil {
			t.Fatalf("EditPrivateDraft: %v", err)
		}
		edited := ledgerEditDocument(t, result.Documents, "teaser")
		if result.Status != "held" || edited.State != "held" || edited.Text != replacement {
			t.Fatalf("mechanical result=%q document=%+v", result.Status, edited)
		}
		mechanical := false
		for _, finding := range edited.Findings {
			if strings.Contains(finding, "Mechanical check: title, blank line, teaser required") {
				mechanical = true
			}
		}
		if !mechanical {
			t.Fatalf("missing mechanical finding: %v", edited.Findings)
		}
	})

	t.Run("protected at rewrite cap", func(t *testing.T) {
		protectedReview := `{"verdict":"major","findings":[{"severity":"major","code":"privacy","description":"Remove private material.","verified":true,"citations":[]}]}`
		f := newLedgerEditFixture(t, func(string) string { return protectedReview })
		rewriteLedgerRun(t, f.spec, func(r *Run) {
			d := findDoc(r, "full")
			d.Used = d.Max
		})
		before := readStoredRun(t, f.spec)
		prior := *findDoc(&before, "full")
		result, err := EditPrivateDraft(context.Background(), f.spec, "full", prior.Revision, "The lantern burns bright blue.\n\nThe iron door opened.")
		if err != nil {
			t.Fatalf("EditPrivateDraft: %v", err)
		}
		edited := ledgerEditDocument(t, result.Documents, "full")
		if edited.State != "held" || result.Status != "held" {
			t.Fatalf("protected finding was accepted: state=%q status=%q findings=%v", edited.State, result.Status, edited.Findings)
		}
	})

	t.Run("eligible finding at rewrite cap", func(t *testing.T) {
		f := newLedgerEditFixture(t, func(string) string { return ledgerMajorReview })
		rewriteLedgerRun(t, f.spec, func(r *Run) {
			d := findDoc(r, "full")
			d.Used = d.Max
		})
		before := readStoredRun(t, f.spec)
		prior := *findDoc(&before, "full")
		replacement := "The lantern burns bright blue.\n\nThe iron door opened."
		result, err := EditPrivateDraft(context.Background(), f.spec, "full", prior.Revision, replacement)
		if err != nil {
			t.Fatalf("EditPrivateDraft: %v", err)
		}
		edited := ledgerEditDocument(t, result.Documents, "full")
		if edited.State != "accepted with warnings" || result.Status != "review" || len(edited.Findings) != 1 {
			t.Fatalf("eligible finding at rewrite cap: state=%q status=%q findings=%v", edited.State, result.Status, edited.Findings)
		}
		if edited.Text != replacement || edited.Revision != prior.Revision+1 || edited.Used != edited.Max {
			t.Fatalf("eligible finding did not retain bounded revision: %+v", edited)
		}
	})
}

func TestLedgerEditPrivateDraftRollsBackInvalidReview(t *testing.T) {
	f := newLedgerEditFixture(t, func(string) string { return "not-json" })
	before := readStoredRun(t, f.spec)
	prior := *findDoc(&before, "full")

	if _, err := EditPrivateDraft(context.Background(), f.spec, "full", prior.Revision, "The lantern burns bright blue.\n\nThe iron door opened."); err == nil {
		t.Fatal("invalid review unexpectedly succeeded")
	}
	after := readStoredRun(t, f.spec)
	restored := *findDoc(&after, "full")
	if !reflect.DeepEqual(restored, prior) {
		t.Fatalf("invalid review replaced prior revision: before=%+v after=%+v", prior, restored)
	}
	if after.Status != before.Status || after.Reason != before.Reason || after.Approved {
		t.Fatalf("invalid review changed run state: status=%q reason=%q approved=%v", after.Status, after.Reason, after.Approved)
	}
	f.mu.Lock()
	reviews := len(f.reviews)
	f.mu.Unlock()
	if reviews == 0 {
		t.Fatal("invalid review was not attempted")
	}
	entries, err := os.ReadDir(f.spec.VaultDir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("vault changed without release: entries=%d err=%v", len(entries), err)
	}
}

func TestLedgerEditBrowserHeldRetainsPriorRevision(t *testing.T) {
	var calls atomic.Int32
	f := newLedgerEditFixture(t, func(string) string {
		if calls.Add(1) == 1 {
			return ledgerMajorReview
		}
		return ledgerCleanReview
	})
	before := readStoredRun(t, f.spec)
	prior := *findDoc(&before, "full")
	replacement := "The lantern burns bright blue.\n\nThe iron door opened."
	result, err := EditPrivateDraftForBrowser(context.Background(), f.spec, "full", prior.Revision, replacement)
	if err != nil {
		t.Fatalf("held browser edit: %v", err)
	}
	if result.Status != "held" {
		t.Fatalf("held result status=%q", result.Status)
	}
	kept := ledgerEditDocument(t, result.Documents, "full")
	if kept.Revision != prior.Revision || kept.Text != prior.Text || kept.State != prior.State {
		t.Fatalf("held edit replaced current revision: %+v", kept)
	}
	found := false
	for _, event := range result.Events {
		if event.Review != nil && event.Review.Revision == prior.Revision+1 && len(event.Review.Findings) != 0 {
			found = true
		}
		if strings.Contains(event.Detail, replacement) || strings.Contains(event.Detail, prior.Text) {
			t.Fatalf("event leaked draft text: %+v", event)
		}
	}
	if !found {
		t.Fatal("held review findings were not preserved privately")
	}
	corrected := "The lantern burns bright blue.\n\nThe iron door stayed shut."
	next, err := EditPrivateDraftForBrowser(context.Background(), f.spec, "full", prior.Revision, corrected)
	if err != nil {
		t.Fatalf("corrected browser edit: %v", err)
	}
	edited := ledgerEditDocument(t, next.Documents, "full")
	if next.Status != "review" || edited.Revision != prior.Revision+1 || edited.Text != corrected || edited.State != "accepted" {
		t.Fatalf("corrected edit result=%q document=%+v", next.Status, edited)
	}
}

func TestLedgerEditPrivateDraftRejectsUnsafeRequests(t *testing.T) {
	f := newLedgerEditFixture(t, func(string) string { return ledgerCleanReview })
	before := readStoredRun(t, f.spec)
	prior := *findDoc(&before, "full")
	calls := f.calls.Load()
	cases := []struct {
		name  string
		kind  string
		rev   int
		value string
	}{
		{"stale revision", "full", prior.Revision - 1, "The lantern burns bright blue.\n\nThe iron door opened."},
		{"unknown kind", "unknown", prior.Revision, "The lantern burns bright blue.\n\nThe iron door opened."},
		{"unchanged", "full", prior.Revision, prior.Text},
		{"empty", "full", prior.Revision, " \n\t "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := EditPrivateDraft(context.Background(), f.spec, tc.kind, tc.rev, tc.value); err == nil {
				t.Fatal("unsafe edit unexpectedly succeeded")
			}
		})
	}
	after := readStoredRun(t, f.spec)
	if after.Version != before.Version || !reflect.DeepEqual(*findDoc(&after, "full"), prior) {
		t.Fatalf("rejected edit changed run: version=%d want=%d", after.Version, before.Version)
	}
	if f.calls.Load() != calls {
		t.Fatalf("rejected edits made %d provider calls", f.calls.Load()-calls)
	}

	rewriteLedgerRun(t, f.spec, func(r *Run) {
		r.Status, r.Reason = "stopped", stopStoppedReason
	})
	stopped := readStoredRun(t, f.spec)
	stoppedFull := *findDoc(&stopped, "full")
	if _, err := EditPrivateDraft(context.Background(), f.spec, "full", stoppedFull.Revision, "The lantern burns bright blue.\n\nThe iron door opened."); err == nil {
		t.Fatal("stopped run edit unexpectedly succeeded")
	}
	stillStopped := readStoredRun(t, f.spec)
	if stillStopped.Version != stopped.Version || !reflect.DeepEqual(*findDoc(&stillStopped, "full"), stoppedFull) {
		t.Fatal("stopped run edit changed state")
	}
	if f.calls.Load() != calls {
		t.Fatalf("stopped edit made provider calls")
	}
}

func TestLedgerEditPrivateDraftLockAndSourceValidation(t *testing.T) {
	t.Run("writer lock", func(t *testing.T) {
		f := newLedgerEditFixture(t, func(string) string { return ledgerCleanReview })
		before := readStoredRun(t, f.spec)
		prior := *findDoc(&before, "full")
		lock, err := openResumeApp(f.spec)
		if err != nil {
			t.Fatalf("openResumeApp lock: %v", err)
		}
		closed := false
		defer func() {
			if !closed {
				lock.close()
			}
		}()
		calls := f.calls.Load()
		if _, err := EditPrivateDraft(context.Background(), f.spec, "full", prior.Revision, "The lantern burns bright blue.\n\nThe iron door opened."); err == nil {
			t.Fatal("edit with held writer lock unexpectedly succeeded")
		}
		if f.calls.Load() != calls {
			t.Fatal("locked edit made provider calls")
		}
		lock.close()
		closed = true
		after := readStoredRun(t, f.spec)
		if after.Version != before.Version || !reflect.DeepEqual(*findDoc(&after, "full"), prior) {
			t.Fatal("locked edit changed run")
		}
	})

	t.Run("staged archive", func(t *testing.T) {
		f := newLedgerEditFixture(t, func(string) string { return ledgerCleanReview })
		before := readStoredRun(t, f.spec)
		prior := *findDoc(&before, "full")
		if err := os.Remove(filepath.Join(f.spec.StateDir, f.spec.RunID+".zip")); err != nil {
			t.Fatal(err)
		}
		calls := f.calls.Load()
		if _, err := EditPrivateDraft(context.Background(), f.spec, "full", prior.Revision, "The lantern burns bright blue.\n\nThe iron door opened."); err == nil {
			t.Fatal("edit with missing staged archive unexpectedly succeeded")
		}
		if f.calls.Load() != calls {
			t.Fatal("missing archive edit made provider calls")
		}
		after := readStoredRun(t, f.spec)
		if after.Version != before.Version || !reflect.DeepEqual(*findDoc(&after, "full"), prior) {
			t.Fatal("missing archive edit changed run")
		}
	})

	t.Run("pinned model", func(t *testing.T) {
		f := newLedgerEditFixture(t, func(string) string { return ledgerCleanReview })
		before := readStoredRun(t, f.spec)
		prior := *findDoc(&before, "full")
		models, err := os.ReadFile(f.spec.ModelsPath)
		if err != nil {
			t.Fatal(err)
		}
		changed := strings.ReplaceAll(strings.ReplaceAll(string(models), "Sol", "Replacement"), "Astra", "Replacement")
		if err := os.WriteFile(f.spec.ModelsPath, []byte(changed), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(f.spec.ArchivePath); err != nil {
			t.Fatal(err)
		}
		replacement := "The lantern burns bright blue.\n\nThe iron door opened."
		result, err := EditPrivateDraft(context.Background(), f.spec, "full", prior.Revision, replacement)
		if err != nil {
			t.Fatalf("pinned EditPrivateDraft: %v", err)
		}
		if result.ModelRevision != before.ModelRevision {
			t.Fatalf("model revision changed: %q -> %q", before.ModelRevision, result.ModelRevision)
		}
		app, err := openResumeApp(f.spec)
		if err != nil {
			t.Fatalf("openResumeApp: %v", err)
		}
		defer app.close()
		after, err := app.load(f.spec.RunID)
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		edited := *findDoc(&after, "full")
		if edited.Revision != prior.Revision+1 || edited.Text != replacement {
			t.Fatalf("edit not retained after config invalidation: %+v", edited)
		}
		f.mu.Lock()
		reviews := append([]ledgerEditReviewCall(nil), f.reviews...)
		f.mu.Unlock()
		if len(reviews) != 1 || reviews[0].model != "Astra" {
			t.Fatalf("pinned review calls=%+v", reviews)
		}
		if err := os.WriteFile(f.spec.ModelsPath, models, 0o600); err != nil {
			t.Fatal(err)
		}
	})
}

func TestLedgerLimerickDeclinedCorrectionKeepsReviewedOriginalWithinBudget(t *testing.T) {
	const proposedLine = "And the blue lantern lit up the hall"
	var writerCalls, comparisonCalls atomic.Int64
	f := newLedgerEditFixture(t, func(string) string { return ledgerCleanReview },
		func(w http.ResponseWriter, version, _ string) {
			switch {
			case strings.HasPrefix(version, WriterPromptVersion):
				writerCalls.Add(1)
				ledgerModelResponse(w, `{"edits":[{"stanza":1,"lines":["A lantern burned blue in the hall","An iron door stood sturdy and tall","The player walked through","To find something new","`+proposedLine+`"]}]}`)
			case strings.HasPrefix(version, limerickComparisonVersion):
				comparisonCalls.Add(1)
				ledgerModelResponse(w, `{"assessments":[{"issue_id":1,"status":"still_present","rationale":"The poem still omits the recorded blue lantern fact.","stanza":1,"citations":[]}],"regressions":[]}`)
			default:
				t.Errorf("unexpected limerick correction request %q", version)
				http.Error(w, "unexpected request", http.StatusInternalServerError)
			}
		})
	rewriteLedgerRun(t, f.spec, func(r *Run) {
		d := findDoc(r, "limerick")
		if d.Max < 2 {
			t.Fatalf("limerick rewrite cap=%d, want at least 2", d.Max)
		}
		d.State = "held"
		d.Review = []byte(ledgerMajorReview)
		d.Findings = []string{"major / fact: State that the lantern burns blue, matching the recorded event."}
		d.Used = d.Max - 1
	})
	before := readStoredRun(t, f.spec)
	original := *findDoc(&before, "limerick")
	app, err := openResumeApp(f.spec)
	if err != nil {
		t.Fatalf("openResumeApp: %v", err)
	}
	defer app.close()
	run, err := app.load(f.spec.RunID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	m, err := app.pinnedModels(run)
	if err != nil {
		t.Fatalf("pinnedModels: %v", err)
	}
	cues, err := app.cues(run)
	if err != nil {
		t.Fatalf("cues: %v", err)
	}
	data, err := runData(run)
	if err != nil {
		t.Fatalf("runData: %v", err)
	}
	evidence, covered, err := evidencePrefix(data, cues)
	if err != nil || covered != len(cues) {
		t.Fatalf("evidencePrefix: covered=%d/%d err=%v", covered, len(cues), err)
	}
	d := findDoc(&run, "limerick")
	if err := app.correctLimerick(&run, d, m, cues, evidence); err != nil {
		t.Fatalf("correctLimerick: %v", err)
	}
	if d.Text != original.Text || d.Revision != original.Revision {
		t.Fatalf("declined correction replaced reviewed original: before=%+v after=%+v", original, *d)
	}
	if strings.Contains(d.Text, proposedLine) {
		t.Fatalf("declined correction retained proposed text: %q", d.Text)
	}
	if d.Used != original.Used+1 || d.Used > d.Max {
		t.Fatalf("declined correction budget used=%d max=%d original=%d", d.Used, d.Max, original.Used)
	}
	if writerCalls.Load() != int64(d.Used-original.Used) || comparisonCalls.Load() != writerCalls.Load() {
		t.Fatalf("declined correction calls writer=%d comparison=%d budget=%d", writerCalls.Load(), comparisonCalls.Load(), d.Used-original.Used)
	}
	persisted, err := app.load(run.ID)
	if err != nil {
		t.Fatalf("load persisted: %v", err)
	}
	stored := *findDoc(&persisted, "limerick")
	if stored.Text != original.Text || stored.Revision != original.Revision || stored.Used != stored.Max || !reflect.DeepEqual(stored.Review, original.Review) {
		t.Fatalf("persisted declined correction did not retain reviewed original: before=%+v after=%+v", original, stored)
	}
}
