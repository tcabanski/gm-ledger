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

func teaserGateBool(value bool) *bool { return &value }

func TestLedgerGenerateTeaserGate(t *testing.T) {
	const recapCaptions = "1\n00:01:00,000 --> 00:01:05,000\nGM: Previously on our campaign, the party met the bronze ferryman.\n\n" +
		"2\n00:01:10,000 --> 00:01:15,000\nGM: They followed him across the Vesper Bridge.\n\n" +
		"3\n00:01:20,000 --> 00:01:25,000\nGM: Start the session.\n\n" +
		"4\n00:01:30,000 --> 00:01:35,000\nGM: After the Knicks game the morning news reported the stock market fell.\n\n" +
		"5\n00:01:40,000 --> 00:01:45,000\nPlayer: I choose to open the iron door.\n"
	const recapAnalysis = `{"facts":[{"fact":"The player chooses to open the iron door.","citations":[{"cue":5,"quote":"I choose to open the iron door."}]}],"recap":[],"queries":[],"memory":[]}`
	cases := []struct {
		name      string
		captions  string
		analysis  string
		generate  *bool
		fixed     string
		wantRecap bool
	}{
		{name: "disabled", generate: teaserGateBool(false)},
		{name: "fixed teaser", generate: teaserGateBool(true), fixed: "A prepared teaser"},
		{name: "disabled and fixed", generate: teaserGateBool(false), fixed: "A prepared teaser"},
		{name: "disabled preserves opening recap", captions: recapCaptions, analysis: recapAnalysis, generate: teaserGateBool(false), wantRecap: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			captions, analysis := tc.captions, tc.analysis
			if captions == "" {
				captions = "1\n00:10:00,000 --> 00:10:10,000\nGM: The lantern burns blue.\n\n2\n00:29:00,000 --> 00:29:10,000\nPlayer: I open the iron door.\n"
			}
			if analysis == "" {
				analysis = ledgerAnalysis
			}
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
					if tc.wantRecap {
						ledgerModelResponse(w, ledgerCleanReview)
					} else {
						ledgerReviewResponse(t, w, observed.user)
					}
				default:
					t.Errorf("unexpected model request version %q", observed.version)
					http.Error(w, "unexpected request", http.StatusInternalServerError)
				}
			}, captions)
			spec.GenerateTeaser = tc.generate
			spec.FixedTeaser = tc.fixed
			result, err := Generate(context.Background(), spec)
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			if result.Status != "review" || len(result.Documents) != 5 || len(result.Receipts) != 0 {
				t.Fatalf("unexpected result status=%q documents=%d receipts=%d reason=%q",
					result.Status, len(result.Documents), len(result.Receipts), result.Reason)
			}
			want := map[string]bool{"full": true, "snarky": true, "limerick": true, "dramatic": true, "campaign so far": true}
			for _, d := range result.Documents {
				if !want[d.Kind] || d.State != "accepted" || !accepted(d) {
					t.Fatalf("document %q state=%q findings=%v", d.Kind, d.State, d.Findings)
				}
				delete(want, d.Kind)
			}
			if len(want) != 0 {
				t.Fatalf("missing documents: %v", want)
			}
			if tc.wantRecap {
				var evidence []Evidence
				if err := json.Unmarshal(result.Evidence, &evidence); err != nil || len(evidence) != 1 ||
					len(evidence[0].Coverage) != 5 || evidence[0].Coverage[0].Status != "recap" ||
					evidence[0].Coverage[2].Status != "no_event" {
					t.Fatalf("opening recap requirements changed: %s, %v", result.Evidence, err)
				}
			}
			mu.Lock()
			recorded := append([]ledgerObservedRequest(nil), requests...)
			mu.Unlock()
			if len(recorded) == 0 {
				t.Fatal("no model calls recorded")
			}
			for _, request := range recorded {
				if strings.Contains(request.user, `"kind":"teaser"`) || strings.Contains(request.version, "teaser") {
					t.Fatalf("gated run made teaser model call: %s %s", request.version, request.user)
				}
			}
			entries, err := os.ReadDir(spec.VaultDir)
			if err != nil || len(entries) != 0 {
				t.Fatalf("vault changed without release: entries=%d err=%v", len(entries), err)
			}
		})
	}
}

func TestTeaserGateLegacyRunDataDefaults(t *testing.T) {
	var legacy RunData
	if err := json.Unmarshal([]byte(`{"settings":{"mode":"full"}}`), &legacy); err != nil {
		t.Fatal(err)
	}
	enabled, disabled := true, false
	for _, tc := range []struct {
		name     string
		settings CampaignSettings
		want     bool
	}{
		{"legacy missing field", legacy.Settings, false},
		{"explicit enabled", CampaignSettings{GenerateTeaser: &enabled}, false},
		{"explicit disabled", CampaignSettings{GenerateTeaser: &disabled}, true},
		{"fixed teaser", CampaignSettings{GenerateTeaser: &enabled, FixedTeaser: " Prepared "}, true},
		{"disabled and fixed", CampaignSettings{GenerateTeaser: &disabled, FixedTeaser: "Prepared"}, true},
	} {
		if got := teaserGated(tc.settings); got != tc.want {
			t.Fatalf("%s: teaserGated() = %v, want %v", tc.name, got, tc.want)
		}
	}
	spec := Spec{Folder: "Folder", GuildID: "1", RecordingChannelID: "2", GenerateTeaser: &disabled, FixedTeaser: " Prepared "}
	data := adapterRunData(spec)
	if data.Settings.GenerateTeaser == nil || *data.Settings.GenerateTeaser ||
		data.Settings.FixedTeaser != " Prepared " || !teaserGated(data.Settings) {
		t.Fatalf("adapter settings did not carry teaser policy: %+v", data.Settings)
	}
	legacyData := adapterRunData(Spec{Folder: "Folder", GuildID: "1", RecordingChannelID: "2"})
	if legacyData.Settings.GenerateTeaser != nil || teaserGated(legacyData.Settings) {
		t.Fatalf("legacy adapter settings changed default: %+v", legacyData.Settings)
	}
}
