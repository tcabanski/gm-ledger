// SPDX-License-Identifier: GPL-3.0-or-later
// Synthetic tests for the editorial slice, pinned commit 715edf30b9118df47958f99628a29ee92d3ecf08.

package editorial

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io/fs"
	"strings"
	"testing"
	"time"
)

type zipEntry struct {
	name string
	body string
	mode fs.FileMode
}

func makeTestZip(t *testing.T, entries []zipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		if entry.mode != 0 {
			header.SetMode(entry.mode)
		}
		w, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(entry.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const testInfo = "Recording ID: rec-synthetic\n" +
	"Guild: Fictional Guild (2001)\n" +
	"Channel: Fictional Channel (2002)\n" +
	"Requester: Fictional Requester (2003)\n" +
	"Start Time: 2026-01-02T19:00:00Z\n" +
	"Tracks:\tAlice (1001)\tBob (1002)\tGM (1003)\n"

const testSRT = "1\n00:00:00,000 --> 00:00:05,000\nAlice: We open the lantern.\n\n" +
	"2\n00:00:05,000 --> 00:00:10,000\nBob: I check the map.\n\n" +
	"3\n00:00:10,000 --> 00:00:15,000\nGM: A door creaks.\n"

func testInput() Input {
	return Input{
		GMID:               "1003",
		GuildID:            "2001",
		RecordingChannelID: "2002",
		Start:              time.Date(2026, 1, 2, 19, 0, 0, 0, time.UTC),
		DurationMinutes:    60,
		Cast: []CastMember{
			{Character: "Aria", DiscordID: "1001"},
			{Character: "Bram", DiscordID: "1002"},
			{Character: "Narrator", DiscordID: "1003", IsGM: true},
		},
	}
}

func TestRunAcceptedSynthetic(t *testing.T) {
	archive := makeTestZip(t, []zipEntry{
		{name: "session/info.txt", body: testInfo},
		{name: "session/captions.srt", body: testSRT},
	})
	edition, err := Run(archive, testInput())
	if err != nil {
		t.Fatal(err)
	}
	if edition.Revision != 1 {
		t.Fatalf("revision = %d", edition.Revision)
	}
	if edition.Review.Verdict != "clean" || len(edition.Review.Findings) != 0 {
		t.Fatalf("review = %+v", edition.Review)
	}
	if !strings.Contains(edition.Draft, "Aria: We open the lantern.") ||
		!strings.Contains(edition.Draft, "Bram: I check the map.") ||
		!strings.Contains(edition.Draft, "Narrator: A door creaks.") {
		t.Fatalf("draft missing mapped dialogue: %q", edition.Draft)
	}
	if len(edition.Draft) > MaxDraftBytes {
		t.Fatalf("draft length = %d", len(edition.Draft))
	}
	encoded, err := json.Marshal(edition)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"draft"`) || !strings.Contains(string(encoded), `"verdict"`) {
		t.Fatalf("unexpected edition JSON: %s", encoded)
	}
}

func TestRunRejectsMismatchAndUnsafeArchive(t *testing.T) {
	valid := []zipEntry{
		{name: "session/info.txt", body: testInfo},
		{name: "session/captions.srt", body: testSRT},
	}

	t.Run("loose SRT", func(t *testing.T) {
		if _, err := Run([]byte(testSRT), testInput()); err == nil {
			t.Fatal("expected loose SRT rejection")
		}
	})

	t.Run("cast track mismatch", func(t *testing.T) {
		in := testInput()
		in.Cast = in.Cast[:2]
		if _, err := Run(makeTestZip(t, valid), in); err == nil {
			t.Fatal("expected cast/track mismatch rejection")
		}
	})

	t.Run("unknown speaker", func(t *testing.T) {
		entries := []zipEntry{
			{name: "session/info.txt", body: testInfo},
			{name: "session/captions.srt", body: testSRT + "\n4\n00:00:15,000 --> 00:00:20,000\nCarol: Hello.\n"},
		}
		if _, err := Run(makeTestZip(t, entries), testInput()); err == nil {
			t.Fatal("expected unknown speaker rejection")
		}
	})

	t.Run("unsafe path", func(t *testing.T) {
		entries := append([]zipEntry{{name: "../evil.srt", body: testSRT}}, valid...)
		if _, err := Run(makeTestZip(t, entries), testInput()); err == nil {
			t.Fatal("expected unsafe path rejection")
		}
	})

	t.Run("duplicate path", func(t *testing.T) {
		entries := append([]zipEntry{{name: "session/captions.srt", body: testSRT}}, valid...)
		if _, err := Run(makeTestZip(t, entries), testInput()); err == nil {
			t.Fatal("expected duplicate path rejection")
		}
	})

	t.Run("nonregular entry", func(t *testing.T) {
		entries := append([]zipEntry{{name: "session/link.srt", body: "x", mode: fs.ModeSymlink | 0o777}}, valid...)
		if _, err := Run(makeTestZip(t, entries), testInput()); err == nil {
			t.Fatal("expected nonregular entry rejection")
		}
	})

	t.Run("timing mismatch", func(t *testing.T) {
		in := testInput()
		in.Start = in.Start.Add(31 * time.Minute)
		if _, err := Run(makeTestZip(t, valid), in); err == nil {
			t.Fatal("expected start timing rejection")
		}
	})

	t.Run("wrong channel", func(t *testing.T) {
		in := testInput()
		in.RecordingChannelID = "9999"
		if _, err := Run(makeTestZip(t, valid), in); err == nil {
			t.Fatal("expected recording channel mismatch rejection")
		}
	})

	t.Run("wrong guild", func(t *testing.T) {
		in := testInput()
		in.GuildID = "9999"
		if _, err := Run(makeTestZip(t, valid), in); err == nil {
			t.Fatal("expected recording guild mismatch rejection")
		}
	})

	t.Run("character name is not a speaker label", func(t *testing.T) {
		entries := []zipEntry{
			{name: "session/info.txt", body: testInfo},
			{name: "session/captions.srt", body: strings.Replace(testSRT, "Alice:", "Aria:", 1)},
		}
		if _, err := Run(makeTestZip(t, entries), testInput()); err == nil {
			t.Fatal("expected character-name label rejection")
		}
	})

	t.Run("empty cue text", func(t *testing.T) {
		entries := []zipEntry{
			{name: "session/info.txt", body: testInfo},
			{name: "session/captions.srt", body: strings.Replace(testSRT, "Alice: We open the lantern.", "Alice:", 1)},
		}
		if _, err := Run(makeTestZip(t, entries), testInput()); err == nil {
			t.Fatal("expected empty cue text rejection")
		}
	})

	t.Run("duration bounds", func(t *testing.T) {
		for _, minutes := range []int{-1, 0, 1441} {
			in := testInput()
			in.DurationMinutes = minutes
			if _, err := Run(makeTestZip(t, valid), in); err == nil {
				t.Fatalf("expected duration %d rejection", minutes)
			}
		}
	})

	t.Run("zero start", func(t *testing.T) {
		in := testInput()
		in.Start = time.Time{}
		if _, err := Run(makeTestZip(t, valid), in); err == nil {
			t.Fatal("expected zero start rejection")
		}
	})

	t.Run("overlapping late cue end", func(t *testing.T) {
		transcript := "1\n00:00:00,000 --> 04:00:00,000\nAlice: Long opening.\n\n" +
			"2\n00:00:05,000 --> 00:00:10,000\nBob: I check the map.\n\n" +
			"3\n00:00:10,000 --> 00:00:15,000\nGM: A door creaks.\n"
		entries := []zipEntry{
			{name: "session/info.txt", body: testInfo},
			{name: "session/captions.srt", body: transcript},
		}
		if _, err := Run(makeTestZip(t, entries), testInput()); err == nil {
			t.Fatal("expected max cue end rejection")
		}
	})

	t.Run("unknown track", func(t *testing.T) {
		entries := []zipEntry{
			{name: "session/info.txt", body: strings.Replace(testInfo, "GM (1003)\n", "GM (1003)\tEve (1004)\n", 1)},
			{name: "session/captions.srt", body: testSRT},
		}
		if _, err := Run(makeTestZip(t, entries), testInput()); err == nil {
			t.Fatal("expected unknown track rejection")
		}
	})

	t.Run("unreasonable recording ID", func(t *testing.T) {
		entries := []zipEntry{
			{name: "session/info.txt", body: strings.Replace(testInfo, "rec-synthetic", "../evil", 1)},
			{name: "session/captions.srt", body: testSRT},
		}
		if _, err := Run(makeTestZip(t, entries), testInput()); err == nil {
			t.Fatal("expected invalid recording ID rejection")
		}
	})

	t.Run("drive-letter path", func(t *testing.T) {
		entries := append([]zipEntry{{name: "C:evil.srt", body: testSRT}}, valid...)
		if _, err := Run(makeTestZip(t, entries), testInput()); err == nil {
			t.Fatal("expected drive-letter path rejection")
		}
	})
}

func TestAdmissionMajorityAndDistinctMappings(t *testing.T) {
	valid := func() []zipEntry {
		return []zipEntry{
			{name: "session/info.txt", body: testInfo},
			{name: "session/captions.srt", body: testSRT},
		}
	}

	t.Run("absent player allowed with strict majority", func(t *testing.T) {
		in := testInput()
		in.Cast = append(in.Cast, CastMember{Character: "Carol", DiscordID: "1004"})
		if _, err := Run(makeTestZip(t, valid()), in); err != nil {
			t.Fatalf("expected missing-track majority admission: %v", err)
		}
	})

	t.Run("silent known track does not count", func(t *testing.T) {
		entries := []zipEntry{
			{name: "session/info.txt", body: strings.Replace(testInfo, "GM (1003)\n", "Carol (1004)\tDave (1005)\tGM (1003)\n", 1)},
			{name: "session/captions.srt", body: testSRT},
		}
		in := testInput()
		in.Cast = append(in.Cast,
			CastMember{Character: "Carol", DiscordID: "1004"},
			CastMember{Character: "Dave", DiscordID: "1005"},
		)
		if _, err := Run(makeTestZip(t, entries), in); err == nil {
			t.Fatal("expected non-majority silent tracks rejection")
		}
	})

	t.Run("duplicate speaker mapping", func(t *testing.T) {
		info := strings.Replace(testInfo, "Alice (1001)", "Alice#0 (1001)", 1)
		transcript := "1\n00:00:00,000 --> 00:00:05,000\nAlice#0: We open the lantern.\n\n" +
			"2\n00:00:05,000 --> 00:00:10,000\nAlice: Same person again.\n\n" +
			"3\n00:00:10,000 --> 00:00:15,000\nBob: I check the map.\n\n" +
			"4\n00:00:15,000 --> 00:00:20,000\nGM: A door creaks.\n"
		entries := []zipEntry{
			{name: "session/info.txt", body: info},
			{name: "session/captions.srt", body: transcript},
		}
		if _, err := Run(makeTestZip(t, entries), testInput()); err == nil {
			t.Fatal("expected duplicate speaker mapping rejection")
		}
	})
}

func TestReviewDecisionAndLocalResolution(t *testing.T) {
	known := map[int][]string{1: {"We open the lantern."}, 2: {"I check the map."}}
	full := map[int]bool{1: true, 2: true}

	clean := `{"verdict":"clean","findings":[]}`
	review, err := parseReview(clean, known, full)
	if err != nil {
		t.Fatal(err)
	}
	if decision, err := EvaluateReview(review); err != nil || decision != ReviewAccept {
		t.Fatalf("clean decision = %v, %v", decision, err)
	}

	factual := `{"verdict":"minor","findings":[{"severity":"minor","code":"fact","description":"Attribute this to Bram.","verified":true,"citations":[{"cue":2}]}]}`
	review, err = parseReview(factual, known, full)
	if err != nil {
		t.Fatal(err)
	}
	if len(review.Findings) != 1 || review.Findings[0].Citations[0].Quote != "I check the map." {
		t.Fatalf("citation not resolved locally: %+v", review)
	}
	if decision, err := EvaluateReview(review); err != nil || decision != ReviewRewrite {
		t.Fatalf("finding decision = %v, %v", decision, err)
	}

	invalid := []string{
		`{"verdict":"clean","findings":[{"severity":"major","code":"unknown","description":"x","verified":true,"citations":[]}]}`,
		`{"verdict":"minor","findings":[{"severity":"minor","code":"safety","description":"x","verified":true,"citations":[]}]}`,
		`{"verdict":"minor","findings":[{"severity":"weird","code":"fact","description":"x","verified":true,"citations":[{"cue":1}]}]}`,
		`{"verdict":"clean","findings":[{"severity":"major","code":"fact","description":"x","verified":true,"citations":[{"cue":1}]}]}`,
		`{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"x","verified":true,"citations":null}]}`,
		`{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"x","verified":true,"citations":[{"cue":9}]}]}`,
		`{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"x","verified":true,"citations":[{"cue":1},{"cue":1}]}]}`,
		`{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"x","verified":true,"citations":[{"cue":1,"quote":"invented"}]}]}`,
		`{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"x","citations":[{"cue":1}]}]}`,
	}
	for _, text := range invalid {
		if _, err := parseReview(text, known, full); err == nil {
			t.Fatalf("expected invalid review error for %s", text)
		}
	}

	wire := fakeReviewer([]dialogueTurn{{Cue: 1, Speaker: "Aria", Text: "We open the lantern."}}, "tampered")
	encoded, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), `"quote"`) {
		t.Fatalf("fake reviewer returned a quote: %s", encoded)
	}
	review, err = parseReview(string(encoded), known, full)
	if err != nil {
		t.Fatal(err)
	}
	if review.Findings[0].Citations[0].Quote != "We open the lantern." {
		t.Fatalf("missing local quote resolution: %+v", review)
	}
	if decision, err := EvaluateReview(review); err != nil || decision != ReviewRewrite {
		t.Fatalf("tampered draft decision = %v, %v", decision, err)
	}
}

func TestRunFailClosedOnReviewAndDraft(t *testing.T) {
	archive := makeTestZip(t, []zipEntry{
		{name: "session/info.txt", body: testInfo},
		{name: "session/captions.srt", body: testSRT},
	})
	originalReviewer := reviewerFunc
	originalWriter := writerFunc
	defer func() {
		reviewerFunc = originalReviewer
		writerFunc = originalWriter
	}()

	reviewerFunc = func([]dialogueTurn, string) reviewWire {
		return reviewWire{Verdict: "major", Findings: []reviewWireFinding{
			wireFinding("major", "fact", "invented issue", 1),
		}}
	}
	if _, err := Run(archive, testInput()); err == nil {
		t.Fatal("expected findings not ready rejection")
	}

	reviewerFunc = originalReviewer
	writerFunc = func([]dialogueTurn) (string, error) {
		return strings.Repeat("x", MaxDraftBytes+1), nil
	}
	if _, err := Run(archive, testInput()); err == nil {
		t.Fatal("expected oversized draft rejection")
	}
}

func TestPreviewEvidenceValidationAndCompatibility(t *testing.T) {
	legacy := Edition{
		Draft:    "Session recap\n[1] Aria: Hello.\n",
		Review:   Review{Verdict: "clean", Findings: []ReviewFinding{}},
		Revision: 1,
	}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"draft":"Session recap\n[1] Aria: Hello.\n","review":{"verdict":"clean","findings":[]},"revision":1}` {
		t.Fatalf("legacy edition bytes changed: %s", raw)
	}
	if !ValidPreviewEdition(&legacy) {
		t.Fatal("legacy edition rejected")
	}
	if err := json.Unmarshal([]byte(`{"draft":"x","review":{"verdict":"clean","findings":[]},"revision":1,"evidence":{"facts":[],"coverage":{"total":0,"evidence":0,"noEvent":0,"recap":0},"omitted":0,"truncated":false}}`), &legacy); err == nil {
		t.Fatal("fake edition accepted evidence metadata")
	}
	legacyWithEvidence := Edition{
		Draft:    legacy.Draft,
		Review:   legacy.Review,
		Revision: 1,
		Evidence: &PreviewEvidence{Facts: []PreviewEvidenceFact{}, Coverage: PreviewEvidenceCoverage{}},
	}
	if ValidPreviewEdition(&legacyWithEvidence) {
		t.Fatal("legacy edition with evidence accepted")
	}

	edition := Edition{
		Documents: []PreviewDocument{},
		Evidence: &PreviewEvidence{
			Facts: []PreviewEvidenceFact{{Text: "Aria opened the lantern.", Cues: []int{1, 2}}},
			Coverage: PreviewEvidenceCoverage{
				Total: 3, Evidence: 2, NoEvent: 0, Recap: 1,
			},
		},
	}
	for _, kind := range []string{"full", "dramatic", "snarky", "limerick", "campaign so far", "teaser"} {
		edition.Documents = append(edition.Documents, PreviewDocument{
			Kind: kind, Draft: "Draft", State: "accepted", Revision: 1,
			Review: Review{Verdict: "clean", Findings: []ReviewFinding{}},
		})
	}
	if !ValidPreviewEdition(&edition) {
		t.Fatal("valid evidence preview rejected")
	}
	encoded, err := json.Marshal(edition)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), `"quote"`) || strings.Contains(string(encoded), `"citation"`) {
		t.Fatalf("evidence preview leaked quote/citation: %s", encoded)
	}

	valid := *edition.Evidence
	many := make([]PreviewEvidenceFact, MaxPreviewEvidenceFacts+1)
	for i := range many {
		many[i] = PreviewEvidenceFact{Text: "fact", Cues: []int{i + 1}}
	}
	tooManyCues := make([]int, MaxPreviewEvidenceCues+1)
	for i := range tooManyCues {
		tooManyCues[i] = i + 1
	}
	cases := []PreviewEvidence{valid, valid, valid, valid, valid, valid, valid, valid, valid, valid, valid, valid, valid}
	cases[0].Facts = nil
	cases[1].Coverage.Total = 4
	cases[2].Coverage.NoEvent = -1
	cases[3].Omitted = 1
	cases[4].Facts = many
	cases[5].Facts = []PreviewEvidenceFact{{Text: strings.Repeat("x", MaxPreviewEvidenceTextBytes+1), Cues: []int{1}}}
	cases[6].Facts = []PreviewEvidenceFact{{Text: " bad", Cues: []int{1}}}
	cases[7].Facts = []PreviewEvidenceFact{{Text: "bad\ncontrol", Cues: []int{1}}}
	cases[8].Facts = []PreviewEvidenceFact{{Text: "fact", Cues: []int{0}}}
	cases[9].Facts = []PreviewEvidenceFact{{Text: "fact", Cues: []int{MaxPreviewEvidenceCueID + 1}}}
	cases[10].Facts = []PreviewEvidenceFact{{Text: "fact", Cues: []int{1, 1}}}
	cases[11].Facts = []PreviewEvidenceFact{{Text: "fact", Cues: tooManyCues}}
	cases[12].Facts = []PreviewEvidenceFact{{Text: "fact", Cues: []int{}}}
	if ValidPreviewEvidence(nil) {
		t.Fatal("nil evidence accepted")
	}
	for i := range cases {
		if ValidPreviewEvidence(&cases[i]) {
			t.Fatalf("invalid evidence %d accepted", i)
		}
	}
	if err := json.Unmarshal([]byte(`{"facts":[],"coverage":{"total":0,"evidence":0,"noEvent":0,"recap":0},"omitted":0,"truncated":false,"facts":[]}`), &PreviewEvidence{}); err == nil {
		t.Fatal("duplicate evidence fields accepted")
	}
	if err := json.Unmarshal([]byte(`{"facts":[],"coverage":{"total":0,"evidence":0,"noEvent":0,"recap":0},"omitted":0,"truncated":false,"notes":"x"}`), &PreviewEvidence{}); err == nil {
		t.Fatal("unknown evidence field accepted")
	}
}

func TestTeaserGateCompatibilityAndPreviewKinds(t *testing.T) {
	var legacy Input
	if err := json.Unmarshal([]byte(`{"gmID":"1","guildID":"2","recordingChannelID":"3","start":"2026-01-02T19:00:00Z","durationMinutes":30}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.GenerateTeaser != nil || legacy.FixedTeaser != "" {
		t.Fatalf("legacy input policy changed: %+v", legacy)
	}
	enabled, disabled := true, false
	for _, tc := range []struct {
		name  string
		raw   string
		want  *bool
		fixed string
	}{
		{"legacy missing", `{}`, nil, ""},
		{"enabled", `{"generateTeaser":true}`, &enabled, ""},
		{"disabled", `{"generateTeaser":false}`, &disabled, ""},
		{"fixed", `{"generateTeaser":true,"fixedTeaser":"Prepared"}`, &enabled, "Prepared"},
	} {
		var in Input
		if err := json.Unmarshal([]byte(tc.raw), &in); err != nil {
			t.Fatal(err)
		}
		hasWant, hasGot := tc.want != nil, in.GenerateTeaser != nil
		if hasWant != hasGot || hasGot && *in.GenerateTeaser != *tc.want || in.FixedTeaser != tc.fixed {
			t.Fatalf("%s: input policy = %+v", tc.name, in)
		}
	}
	documents := []string{"full", "dramatic", "snarky", "limerick", "campaign so far", "teaser"}
	build := func(kinds []string) Edition {
		edition := Edition{}
		for _, kind := range kinds {
			edition.Documents = append(edition.Documents, PreviewDocument{
				Kind: kind, Draft: "Draft", State: "accepted", Revision: 1,
				Review: Review{Verdict: "clean", Findings: []ReviewFinding{}},
			})
		}
		return edition
	}
	gated := build(documents[:5])
	if !ValidPreviewEdition(&gated) {
		t.Fatal("gated five-document preview rejected")
	}
	withTeaser := build(append(append([]string(nil), documents[:4]...), "teaser"))
	if ValidPreviewEdition(&withTeaser) {
		t.Fatal("five-document preview with teaser accepted")
	}
}
