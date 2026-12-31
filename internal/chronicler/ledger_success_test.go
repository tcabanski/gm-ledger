// SPDX-License-Identifier: GPL-3.0-or-later
package chronicler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
)

const (
	ledgerCleanReview       = `{"verdict":"clean","findings":[]}`
	ledgerMajorReview       = `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"State that the lantern burns blue, matching the recorded event.","verified":true,"citations":[{"cue":1}]}]}`
	ledgerCleanVerification = `{"drop":[],"replace":[],"add":[],"recap_add":[],"recap_remove":[],"memory":[]}`
	ledgerAnalysis          = `{"facts":[{"fact":"The lantern burns blue.","citations":[{"cue":1}]},{"fact":"The player opens the iron door.","citations":[{"cue":2}]}],"recap":[],"queries":[],"memory":[]}`
	ledgerFullDraft         = "The lantern burned blue.\n\nThe iron door opened."
	ledgerFullRevised       = "The lantern burns blue.\n\nThe iron door opened."
	ledgerFullRewriteEdits  = `{"edits":[{"before":"The lantern burned blue.","after":"The lantern burns blue."}]}`
	ledgerLimerickWinner    = "A lantern burned blue in the hall\nAn iron door stood sturdy and tall\nThe player walked through\nTo find something new\nAnd the blue lantern light covered all"
	ledgerLimerickOtherOne  = "The lantern burned brighter at noon\nThe door opened up very soon\nOne step brought a test\nWhich raised up the rest\nAnd the party all laughed at the boon"
	ledgerLimerickOtherTwo  = "A lantern once lit up the way\nAn iron door opened that day\nA choice made in jest\nBrought more than a test\nAnd the blue light invited them stay"
)

type ledgerCall struct {
	version     string
	operation   string
	model       string
	effort      string
	temperature json.RawMessage
}

func ledgerOperation(t *testing.T, version, user string) string {
	t.Helper()
	switch {
	case strings.HasPrefix(version, analysisVersion):
		return "analysis"
	case strings.HasPrefix(version, researchSelectionVersion):
		return "research selection"
	case strings.HasPrefix(version, verifierVersion):
		return "verification"
	case strings.HasPrefix(version, outlineVersion):
		return "outline"
	case strings.HasPrefix(version, outlineReviewVersion):
		return "outline review"
	case strings.HasPrefix(version, limerickCandidateVersion):
		return "limerick candidate"
	case strings.HasPrefix(version, limerickSelectionVersion):
		return "limerick selection"
	case strings.HasPrefix(version, compressorVersion):
		return "compression"
	case strings.HasPrefix(version, WriterPromptVersion):
		var in struct {
			Previous string `json:"previous"`
		}
		if err := json.Unmarshal([]byte(user), &in); err != nil {
			t.Errorf("writer input: %v", err)
			return "invalid"
		}
		if in.Previous != "" {
			return "rewrite"
		}
		return "draft"
	case strings.HasPrefix(version, ReviewPromptVersion):
		return "review"
	default:
		return "unexpected"
	}
}

func ledgerModelResponse(w http.ResponseWriter, content string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": "test-receipt",
		"choices": []any{map[string]any{
			"message":       map[string]string{"content": content},
			"finish_reason": "stop",
		}},
		"usage": map[string]int{"prompt_tokens": 50, "completion_tokens": 30, "total_tokens": 80},
	})
}

func ledgerOutlineResponse(t *testing.T, w http.ResponseWriter, user string) {
	t.Helper()
	var in outlineWireInput
	if err := json.Unmarshal([]byte(user), &in); err != nil {
		t.Errorf("outline input: %v", err)
		http.Error(w, "bad outline input", http.StatusInternalServerError)
		return
	}
	beats := make([]outlineWireBeat, 0, len(in.VerifiedFacts))
	for _, fact := range in.VerifiedFacts {
		if len(fact.Citations) == 0 {
			continue
		}
		beats = append(beats, outlineWireBeat{
			Beat:      fact.Fact,
			Citations: []outlineWireCitation{{ID: fact.Citations[0].ID}},
		})
	}
	encoded, _ := json.Marshal(outlineWireOutline{
		Version:       outlineVersion,
		Beats:         beats,
		Uncertainty:   []string{},
		StoppingPoint: "Verified play stops at the final cited point.",
	})
	ledgerModelResponse(w, string(encoded))
}

func ledgerWriterResponse(t *testing.T, w http.ResponseWriter, user string) {
	t.Helper()
	var in struct {
		Kind     string `json:"kind"`
		Style    string `json:"style"`
		Previous string `json:"previous"`
	}
	if err := json.Unmarshal([]byte(user), &in); err != nil {
		t.Errorf("writer input: %v", err)
		http.Error(w, "bad writer input", http.StatusInternalServerError)
		return
	}
	var text string
	switch {
	case in.Kind == "full" && in.Previous != "":
		if in.Previous != ledgerFullDraft {
			t.Errorf("unexpected full rewrite prior: %q", in.Previous)
			http.Error(w, "unexpected full rewrite prior", http.StatusInternalServerError)
			return
		}
		text = ledgerFullRewriteEdits
	case in.Kind == "full":
		text = ledgerFullDraft
	case in.Kind == "variant" && in.Style == "snarky":
		text = "The lantern burned blue, and then the iron door opened."
	case in.Kind == "variant" && in.Style == "dramatic":
		text = "A blue lantern burned in the dark. Then the iron door opened."
	case in.Kind == "cumulative":
		text = "The lantern burned blue and the iron door opened."
	case in.Kind == "teaser":
		text = "Beyond the Iron Door\n\nA blue lantern burns while the iron door waits."
	default:
		t.Errorf("unexpected writer input: %+v", in)
		http.Error(w, "unexpected writer input", http.StatusInternalServerError)
		return
	}
	ledgerModelResponse(w, text)
}

func ledgerReviewResponse(t *testing.T, w http.ResponseWriter, user string) {
	t.Helper()
	var in struct {
		Input struct {
			Kind string `json:"kind"`
		} `json:"input"`
		Candidate string `json:"candidate"`
	}
	if err := json.Unmarshal([]byte(user), &in); err != nil {
		t.Errorf("review input: %v", err)
		http.Error(w, "bad review input", http.StatusInternalServerError)
		return
	}
	if in.Input.Kind == "full" && in.Candidate == ledgerFullDraft {
		ledgerModelResponse(w, ledgerMajorReview)
		return
	}
	ledgerModelResponse(w, ledgerCleanReview)
}

func TestLedgerGenerateOpeningRecapNoEventPayloads(t *testing.T) {
	const captions = "1\n00:01:00,000 --> 00:01:05,000\nGM: Previously on our campaign, the party met the bronze ferryman.\n\n" +
		"2\n00:01:10,000 --> 00:01:15,000\nGM: They followed him across the Vesper Bridge.\n\n" +
		"3\n00:01:20,000 --> 00:01:25,000\nGM: Start the session.\n\n" +
		"4\n00:01:30,000 --> 00:01:35,000\nGM: After the Knicks game the morning news reported the stock market fell.\n\n" +
		"5\n00:01:40,000 --> 00:01:45,000\nPlayer: I choose to open the iron door.\n"
	const analysis = `{"facts":[{"fact":"The player chooses to open the iron door.","citations":[{"cue":5,"quote":"I choose to open the iron door."}]}],"recap":[],"queries":[],"memory":[]}`
	var mu sync.Mutex
	var requests []ledgerObservedRequest
	spec := ledgerTestSpecCaptions(t, func(w http.ResponseWriter, r *http.Request) {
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
			ledgerModelResponse(w, analysis)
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
			ledgerModelResponse(w, ledgerCleanReview)
		default:
			t.Errorf("unexpected model request version %q", observed.version)
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		}
	}, captions)
	result, err := Generate(context.Background(), spec)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if result.Status != "review" || len(result.Documents) != 6 || len(result.Receipts) != 0 {
		t.Fatalf("unexpected result status=%q documents=%d receipts=%d reason=%q", result.Status, len(result.Documents), len(result.Receipts), result.Reason)
	}
	var evidence []Evidence
	if err := json.Unmarshal(result.Evidence, &evidence); err != nil || len(evidence) != 1 {
		t.Fatalf("unexpected evidence: %s err=%v", result.Evidence, err)
	}
	wantCoverage := []CueCoverage{{1, "recap"}, {2, "recap"}, {3, "no_event"}, {4, "no_event"}, {5, "evidence"}}
	if len(evidence[0].Coverage) != len(wantCoverage) {
		t.Fatalf("coverage=%+v, want %+v", evidence[0].Coverage, wantCoverage)
	}
	for i, want := range wantCoverage {
		if evidence[0].Coverage[i] != want {
			t.Fatalf("coverage[%d]=%+v, want %+v; all=%+v", i, evidence[0].Coverage[i], want, evidence[0].Coverage)
		}
	}
	if len(evidence[0].Facts) != 1 || len(evidence[0].Facts[0].Citations) != 1 || evidence[0].Facts[0].Citations[0].Cue != 5 {
		t.Fatalf("unexpected facts: %+v", evidence[0].Facts)
	}

	mu.Lock()
	recorded := append([]ledgerObservedRequest(nil), requests...)
	mu.Unlock()
	counts := map[string]int{}
	for _, request := range recorded {
		counts[request.operation]++
		if request.operation == "analysis" || request.operation == "verification" {
			continue
		}
		for _, forbidden := range []string{
			"Previously on our campaign", "bronze ferryman", "Vesper Bridge",
			"Start the session", "Knicks", "morning news", "stock market",
		} {
			if strings.Contains(request.body, forbidden) {
				t.Fatalf("post-evidence %s payload leaked %q: %s", request.operation, forbidden, request.body)
			}
		}
		keepsLive := request.operation == "outline" || request.operation == "outline review" || request.operation == "review" ||
			request.operation == "draft" && strings.Contains(request.user, `"kind":"full"`)
		if keepsLive && !strings.Contains(request.user, "I choose to open the iron door.") {
			t.Fatalf("post-evidence %s payload dropped live cue: %s", request.operation, request.user)
		}
	}
	if len(recorded) != 20 || counts["analysis"] != 1 || counts["verification"] != 1 || counts["outline"] != 1 ||
		counts["outline review"] != 1 || counts["limerick candidate"] != 3 || counts["limerick selection"] != 1 ||
		counts["compression"] != 1 || counts["rewrite"] != 0 {
		t.Fatalf("unexpected model call mix: total=%d %v", len(recorded), counts)
	}
	entries, err := os.ReadDir(spec.VaultDir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("vault changed without release: entries=%d err=%v", len(entries), err)
	}
	if err := verifyArchiveDigest(spec.ArchivePath, spec.ArchiveSHA256); err != nil {
		t.Fatalf("source archive changed: %v", err)
	}
}

func TestLedgerGenerateCompletesSuccessFlowWithoutPublishing(t *testing.T) {
	var mu sync.Mutex
	var calls []ledgerCall
	spec := ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Model       string          `json:"model"`
			Effort      string          `json:"reasoning_effort"`
			Temperature json.RawMessage `json:"temperature"`
			Messages    []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(body, &req); err != nil || len(req.Messages) != 2 {
			t.Errorf("model request malformed: %v %s", err, body)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		version, _, _ := strings.Cut(req.Messages[0].Content, "\n")
		user := req.Messages[1].Content
		operation := ledgerOperation(t, version, user)
		mu.Lock()
		calls = append(calls, ledgerCall{version, operation, req.Model, req.Effort, append(json.RawMessage(nil), req.Temperature...)})
		mu.Unlock()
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
			t.Errorf("unexpected model request version %q", version)
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		}
	})
	first, err := Generate(context.Background(), spec)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if first.Status != "review" || len(first.Receipts) != 0 {
		t.Fatalf("unexpected publication state: status=%q receipts=%d reason=%q", first.Status, len(first.Receipts), first.Reason)
	}
	if len(first.Documents) != 6 {
		t.Fatalf("documents=%d, want 6", len(first.Documents))
	}
	want := map[string]bool{
		"full": true, "snarky": true, "limerick": true,
		"dramatic": true, "campaign so far": true, "teaser": true,
	}
	for _, d := range first.Documents {
		if !want[d.Kind] || d.State != "accepted" || !accepted(d) {
			t.Fatalf("document %q state=%q findings=%v", d.Kind, d.State, d.Findings)
		}
		delete(want, d.Kind)
		if d.Kind == "limerick" && d.Text != ledgerLimerickWinner {
			t.Fatalf("limerick did not select slot 1: %q", d.Text)
		}
		if d.Kind == "full" && (d.Used != 1 || d.Text != ledgerFullRevised) {
			t.Fatalf("full document used=%d text=%q, want used=1 text=%q", d.Used, d.Text, ledgerFullRevised)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing documents: %v", want)
	}
	stages := map[string]bool{}
	for _, event := range first.Events {
		stages[event.Stage] = true
		if strings.Contains(event.Stage, "publish") || strings.Contains(event.Stage, "release") {
			t.Fatalf("unexpected publication event: %+v", event)
		}
	}
	for _, stage := range []string{"evidence", "outline ready", "draft", "review", "verdict", "limerick selection", "scene compression", "checkpoint"} {
		if !stages[stage] {
			t.Errorf("missing checkpoint stage %q", stage)
		}
	}
	entries, err := os.ReadDir(spec.VaultDir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("vault changed without release: entries=%d err=%v", len(entries), err)
	}

	mu.Lock()
	recorded := append([]ledgerCall(nil), calls...)
	mu.Unlock()
	seen := map[string]int{}
	for _, call := range recorded {
		if call.effort != "high" {
			t.Fatalf("call %s %s reasoning_effort=%q, want high", call.version, call.operation, call.effort)
		}
		wantModel := "Sol"
		switch call.operation {
		case "analysis", "outline", "outline review", "review", "limerick selection":
			wantModel = "Astra"
		}
		if call.model != wantModel {
			t.Fatalf("call %s %s model=%q, want %q", call.version, call.operation, call.model, wantModel)
		}
		firstDraft := call.operation == "draft" || call.operation == "limerick candidate"
		if firstDraft {
			var temperature float64
			if len(call.temperature) == 0 || json.Unmarshal(call.temperature, &temperature) != nil || temperature != defaultCreativeDraftTemperature {
				t.Fatalf("call %s %s temperature=%s, want %v", call.version, call.operation, call.temperature, defaultCreativeDraftTemperature)
			}
		} else if len(call.temperature) != 0 {
			t.Fatalf("call %s %s unexpectedly set temperature=%s", call.version, call.operation, call.temperature)
		}
		for _, prefix := range []string{analysisVersion, verifierVersion, outlineVersion, outlineReviewVersion, limerickCandidateVersion, limerickSelectionVersion, compressorVersion, WriterPromptVersion, ReviewPromptVersion} {
			if strings.HasPrefix(call.version, prefix) {
				seen[prefix]++
				break
			}
		}
	}
	if seen[analysisVersion] != 1 || seen[verifierVersion] != 1 || seen[limerickCandidateVersion] != 3 || seen[limerickSelectionVersion] != 1 || seen[compressorVersion] != 1 {
		t.Fatalf("unexpected model call mix: %v", seen)
	}

	mu.Lock()
	before := len(calls)
	mu.Unlock()
	again, err := Generate(context.Background(), spec)
	if err != nil || again.Status != "review" || len(again.Documents) != 6 || len(again.Receipts) != 0 {
		t.Fatalf("repeat Generate: %+v %v", again, err)
	}
	mu.Lock()
	after := len(calls)
	mu.Unlock()
	if after != before {
		t.Fatalf("repeat Generate replayed %d model calls", after-before)
	}
}
