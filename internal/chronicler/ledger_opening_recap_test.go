// SPDX-License-Identifier: GPL-3.0-or-later
package chronicler

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestAnnouncedOpeningRecapDetection(t *testing.T) {
	cases := []struct {
		name    string
		texts   []string
		opening []bool
		want    []bool
	}{
		{
			name:  "announced with clear return",
			texts: []string{"Previously on our campaign, the party found the lantern.", "They carried it to the old hall.", "Back to the present.", "You are standing at the iron door."},
			want:  []bool{true, true, false, false},
		},
		{
			name:  "ambiguous generic return stays semantic",
			texts: []string{"Previously on our campaign, the party found the lantern.", "They carried it to the old hall.", "Okay, let's begin.", "You are standing at the iron door."},
			want:  []bool{false, false, false, false},
		},
		{
			name:  "pure sports previously on before fresh play is not hard-marked",
			texts: []string{"Previously on the Knicks game, they lost in overtime.", "I pick the lock on the iron door.", "Start the session."},
			want:  []bool{false, false, false},
		},
		{
			name:  "generic previously on without session stays semantic",
			texts: []string{"Previously on the nightly show, the guest escaped.", "Start the session.", "You are standing at the iron door."},
			want:  []bool{false, false, false},
		},
		{
			name:  "recapping with return",
			texts: []string{"Recapping last session, the party found the lantern.", "They carried it to the old hall.", "Back to the present.", "You are standing at the iron door."},
			want:  []bool{true, true, false, false},
		},
		{
			name:  "mixed transition turn retained",
			texts: []string{"Previously on our campaign, the party found the lantern.", "That is where we left off. Back to the present: what do you do?", "You are standing at the iron door."},
			want:  []bool{true, false, false},
		},
		{
			name:  "sports and side chatter do not close recap",
			texts: []string{"Recapping our last adventure, the party found the lantern.", "After the Knicks game we're live from the pizza place, back to the game. What do you do?", "Pass the napkins."},
			want:  []bool{false, false, false},
		},
		{
			name:  "sports recap mention is not a recap announcement",
			texts: []string{"Quick recap of the Knicks game: they lost. We're live and back to the game. What do you do?", "Okay, let's begin.", "You are standing at the iron door."},
			want:  []bool{false, false, false},
		},
		{
			name:  "recap mentioned but not begun",
			texts: []string{"Previously I watched a recap of the Knicks game, but never mind.", "Okay, let's begin.", "You are standing at the iron door."},
			want:  []bool{false, false, false},
		},
		{
			name:  "recap question not begun",
			texts: []string{"Recap? No, we already know what happened.", "Okay, let's begin.", "You are standing at the iron door."},
			want:  []bool{false, false, false},
		},
		{
			name:  "session recap mentioned but not begun",
			texts: []string{"Session recap is on the wiki, but we do not need it.", "Okay, let's begin.", "You are standing at the iron door."},
			want:  []bool{false, false, false},
		},
		{
			name:  "no clear return",
			texts: []string{"Previously on our campaign, the party found the lantern.", "They carried it to the old hall."},
			want:  []bool{false, false},
		},
		{
			name:  "no recap",
			texts: []string{"The lantern burns blue.", "I open the iron door."},
			want:  []bool{false, false},
		},
		{
			name:  "announcement and transition same turn retained",
			texts: []string{"Previously on our campaign. Let's begin!", "You are standing at the iron door."},
			want:  []bool{false, false},
		},
		{
			name:  "mixed announcement extra text retained",
			texts: []string{"Previously on our campaign. Let's start.", "You are standing at the iron door."},
			want:  []bool{false, false},
		},
		{
			name:  "generic start and play are not boundaries",
			texts: []string{"Previously on our campaign, the party found the lantern.", "They carried it to the old hall.", "Okay, let's start. Let's play.", "You are standing at the iron door."},
			want:  []bool{false, false, false, false},
		},
		{
			name:  "explicit start session remains a boundary",
			texts: []string{"Previously on our campaign, the party found the lantern.", "They carried it to the old hall.", "Start the session.", "You are standing at the iron door."},
			want:  []bool{true, true, false, false},
		},
		{
			name:    "end outside opening not scanned",
			texts:   []string{"Previously on our campaign, the party found the lantern.", "They carried it to the old hall.", "Start the session."},
			opening: []bool{true, true, false},
			want:    []bool{false, false, false},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := make([]SourceCue, len(tc.texts))
			for i, text := range tc.texts {
				opening := true
				if tc.opening != nil {
					opening = tc.opening[i]
				}
				base[i] = SourceCue{
					Number: i + 1, OriginalNumber: string(rune('1' + i)), Start: "00:01:00", End: "00:01:05",
					Speaker: "GM", Text: text, Opening: opening,
				}
			}
			cues := append([]SourceCue(nil), base...)
			markAnnouncedOpeningRecap(cues)
			for i, want := range tc.want {
				if cues[i].Recap != want {
					t.Fatalf("cue %d recap=%v, want %v", i+1, cues[i].Recap, want)
				}
				withoutRecap := cues[i]
				withoutRecap.Recap = false
				if !reflect.DeepEqual(withoutRecap, base[i]) {
					t.Fatalf("cue %d source metadata changed: got=%+v base=%+v", i+1, cues[i], base[i])
				}
			}
		})
	}
	long := make([]SourceCue, 40)
	for i := range long {
		long[i] = SourceCue{
			Number: i + 1, OriginalNumber: string(rune('a' + i%26)), Start: "00:01:00", End: "00:01:05",
			Speaker: "GM", Text: "They carried the lantern.", Opening: true,
		}
	}
	long[0].Text = "Previously on our campaign, the party found the lantern."
	long[35].Text = "Start the session."
	markAnnouncedOpeningRecap(long)
	for _, cue := range long {
		if cue.Recap {
			t.Fatalf("unbounded end scan marked recap cue %d", cue.Number)
		}
	}
}

func TestOpeningRecapSemanticPathAndHardExclusion(t *testing.T) {
	live := []SourceCue{
		{Number: 1, OriginalNumber: "1", Start: "00:01:00", End: "00:01:05", Speaker: "GM", Text: "They carried the lantern to the old hall.", Opening: true},
		{Number: 2, OriginalNumber: "2", Start: "00:02:00", End: "00:02:05", Speaker: "Player", Text: "I open the iron door.", Opening: true},
	}
	semantic, err := analysisEvidence(analysisResult{
		Facts:  []EvidenceFact{{Fact: "The iron door opens.", Citations: []Citation{{Cue: 2, Quote: "I open the iron door."}}}},
		Recap:  []analysisCueRange{{Start: 1, End: 1}},
		Memory: []analysisMemoryLead{},
	}, live)
	if err != nil {
		t.Fatalf("unannounced semantic opening recap rejected: %v", err)
	}
	if semantic.Coverage[0].Status != "recap" || semantic.Coverage[1].Status != "evidence" {
		t.Fatalf("semantic coverage=%+v", semantic.Coverage)
	}

	hard := append([]SourceCue(nil), live...)
	hard[0].Recap = true
	_, err = analysisEvidence(analysisResult{
		Facts:  []EvidenceFact{{Fact: "The party carried the lantern.", Citations: []Citation{{Cue: 1, Quote: "They carried the lantern to the old hall."}}}},
		Recap:  []analysisCueRange{},
		Memory: []analysisMemoryLead{},
	}, hard)
	if err == nil || !strings.Contains(err.Error(), "citation") {
		t.Fatalf("hard excluded cue became a citation: %v", err)
	}
	noModelRange, err := analysisEvidence(analysisResult{
		Facts:  []EvidenceFact{{Fact: "The iron door opens.", Citations: []Citation{{Cue: 2, Quote: "I open the iron door."}}}},
		Recap:  []analysisCueRange{},
		Memory: []analysisMemoryLead{},
	}, hard)
	if err != nil || noModelRange.Coverage[0].Status != "recap" {
		t.Fatalf("hard exclusion depended on model label: coverage=%+v err=%v", noModelRange.Coverage, err)
	}
}

func TestDocumentDialogueWithholdsRecapText(t *testing.T) {
	cues := []SourceCue{
		{Number: 1, Speaker: "GM", Text: "RECAP_SECRET recalled lantern", Recap: true, Opening: true},
		{Number: 2, Speaker: "GM", Text: "SEMANTIC_RECAP_SECRET remembered door", Opening: true},
		{Number: 3, Speaker: "Player", Text: "LIVE_PLAY the lantern burns blue", Opening: true},
	}
	evidence := []Evidence{{Coverage: []CueCoverage{{Cue: 1, Status: "recap"}, {Cue: 2, Status: "recap"}, {Cue: 3, Status: "evidence"}}}}
	turns := documentDialogue(DocumentInput{SourceCues: cues, Evidence: evidence})
	if len(turns) != 1 || turns[0].Cue != 3 || turns[0].Text != "LIVE_PLAY the lantern burns blue" {
		t.Fatalf("downstream dialogue leaked recap: %+v", turns)
	}
}

func TestNoRecapWithInterleavedSportsNewsAndFreshPlay(t *testing.T) {
	cues := []SourceCue{
		{Number: 1, OriginalNumber: "1", Start: "00:01:00", End: "00:01:05", Speaker: "GM", Text: "Before we start, did you see the Knicks game and the morning news?", Opening: true},
		{Number: 2, OriginalNumber: "2", Start: "00:02:00", End: "00:02:05", Speaker: "Player", Text: "The news can wait. I pick the lock on the iron door.", Opening: true},
		{Number: 3, OriginalNumber: "3", Start: "00:03:00", End: "00:03:05", Speaker: "GM", Text: "The lock clicks open and a blue lantern burns inside.", Opening: true},
		{Number: 4, OriginalNumber: "4", Start: "00:16:00", End: "00:16:05", Speaker: "GM", Text: "Hold on, the stock market dropped after the weather report."},
		{Number: 5, OriginalNumber: "5", Start: "00:17:00", End: "00:17:05", Speaker: "Player", Text: "Never mind the sports report. I take the lantern and head down the stairs."},
		{Number: 6, OriginalNumber: "6", Start: "00:18:00", End: "00:18:05", Speaker: "GM", Text: "The stairs end at a flooded chamber."},
		{Number: 7, OriginalNumber: "7", Start: "00:19:00", End: "00:19:05", Speaker: "Player", Text: "After the game, are we ordering pizza to the table?"},
	}
	markAnnouncedOpeningRecap(cues)
	for _, cue := range cues {
		if cue.Recap {
			t.Fatalf("no-recap opening/table chatter %d was marked recap: %+v", cue.Number, cue)
		}
	}

	analysis := analysisResult{
		Facts: []EvidenceFact{
			{Fact: "The player picks the iron door lock.", Citations: []Citation{{Cue: 2, Quote: "I pick the lock on the iron door."}}},
			{Fact: "A blue lantern burns inside the opened lock.", Citations: []Citation{{Cue: 3, Quote: "The lock clicks open and a blue lantern burns inside."}}},
			{Fact: "The player takes the lantern and heads down the stairs.", Citations: []Citation{{Cue: 5, Quote: "I take the lantern and head down the stairs."}}},
			{Fact: "The stairs end at a flooded chamber.", Citations: []Citation{{Cue: 6, Quote: "The stairs end at a flooded chamber."}}},
		},
		Recap:   []analysisCueRange{},
		Memory:  []analysisMemoryLead{},
		Queries: []string{},
	}

	mistaken := analysis
	mistaken.Recap = []analysisCueRange{{Start: 1, End: 1}}
	var removeRecap analysisVerification
	if err := strictJSON(`{"drop":[],"replace":[],"add":[],"recap_add":[],"recap_remove":[{"start":1,"end":1}],"memory":[]}`, &removeRecap); err != nil {
		t.Fatal(err)
	}
	excluded := 0
	verified, err := applyVerificationWithMemory(mistaken, removeRecap, cues, false, &excluded)
	if err != nil {
		t.Fatalf("verifier remove opening recap: %v", err)
	}
	evidence, err := analysisEvidence(verified, cues)
	if err != nil {
		t.Fatalf("no-recap evidence: %v", err)
	}
	for _, coverage := range evidence.Coverage {
		if coverage.Status == "recap" {
			t.Fatalf("unexpected recap coverage: %+v", evidence)
		}
	}
	if len(evidence.Facts) != 4 || len(evidence.Coverage) != len(cues) {
		t.Fatalf("no-recap evidence=%+v", evidence)
	}
	want := []string{"no_event", "evidence", "evidence", "no_event", "evidence", "evidence", "no_event"}
	for i, status := range want {
		if evidence.Coverage[i].Cue != i+1 || evidence.Coverage[i].Status != status {
			t.Fatalf("coverage %d=%+v, want cue %d %s", i, evidence.Coverage[i], i+1, status)
		}
	}

	dialogue := documentDialogue(DocumentInput{SourceCues: cues, Evidence: []Evidence{evidence}})
	var visible []int
	for _, turn := range dialogue {
		visible = append(visible, turn.Cue)
	}
	if !reflect.DeepEqual(visible, []int{2, 3, 5, 6}) {
		t.Fatalf("downstream dialogue=%v, want only positive fresh play", visible)
	}
	badLegacy := Evidence{
		Facts:    []EvidenceFact{{Fact: "Table chatter.", Citations: []Citation{{Cue: 1, Quote: "Knicks game"}}}},
		Coverage: evidence.Coverage,
	}
	if err := ValidateEvidence(badLegacy, cues); err == nil || !strings.Contains(err.Error(), "marked non-evidence") {
		t.Fatalf("legacy no_event citation accepted: %v", err)
	}

	known, recap, full, err := outlineCitationMaps([]Evidence{evidence}, cues)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NO_EVENT_REVIEW_KEY", "synthetic-review-secret")
	reviewer := ModelRoute{CredentialEnv: "NO_EVENT_REVIEW_KEY", Model: "Reviewer"}
	badReview := `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"Knicks chatter is not play.","verified":true,"citations":[{"cue":1}]}]}`
	if _, rejected, err := parseModelReview(badReview, reviewer, known, recap, full); err != nil || rejected == nil || !strings.Contains(rejected.Error(), "unsupported citation: unknown cue") {
		t.Fatalf("no_event review citation err=%v rejected=%v", err, rejected)
	}
	goodReview := `{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"The lock opens.","verified":true,"citations":[{"cue":2}]}]}`
	if _, rejected, err := parseModelReview(goodReview, reviewer, known, recap, full); err != nil || rejected != nil {
		t.Fatalf("positive fresh-play citation rejected: err=%v rejected=%v", err, rejected)
	}
}

func TestFrozenCueHashCompatibility(t *testing.T) {
	current := []SourceCue{
		{Number: 1, OriginalNumber: "1", Start: "00:01:00", End: "00:01:05", Speaker: "GM", Text: "They carried the lantern.", Opening: true, Recap: true},
		{Number: 2, OriginalNumber: "2", Start: "00:02:00", End: "00:02:05", Speaker: "Player", Text: "I open the iron door.", Opening: true},
	}
	legacy := cuesWithoutRecap(current)
	oldData := RunData{Analysis: &wholeAnalysis{CueHash: analysisCueHash(legacy)}}
	if got := preserveFrozenCueMarks(oldData, append([]SourceCue(nil), current...)); got[0].Recap {
		t.Fatal("old frozen analysis hash was not accepted")
	}
	newData := RunData{Analysis: &wholeAnalysis{CueHash: analysisCueHash(current)}}
	if got := preserveFrozenCueMarks(newData, append([]SourceCue(nil), current...)); !got[0].Recap {
		t.Fatal("current frozen analysis hash lost deterministic recap")
	}

	oldEvidence, err := json.Marshal([]Evidence{{
		Facts:    []EvidenceFact{{Fact: "The party carried the lantern.", Citations: []Citation{{Cue: 1, Quote: "They carried the lantern."}}}},
		Coverage: []CueCoverage{{Cue: 1, Status: "evidence"}, {Cue: 2, Status: "no_event"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	legacyData := RunData{Evidence: oldEvidence}
	if got := preserveFrozenCueMarks(legacyData, append([]SourceCue(nil), current...)); got[0].Recap {
		t.Fatal("old frozen evidence was invalidated by new deterministic recap")
	}
}
