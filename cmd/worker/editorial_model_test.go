// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"encoding/json"
	"strings"
	"testing"

	"gm-ledger/internal/chronicler"
	"gm-ledger/internal/editorial"
)

func modelTestEdition() editorial.Edition {
	kinds := []string{"full", "dramatic", "snarky", "limerick", "campaign so far", "teaser"}
	documents := make([]editorial.PreviewDocument, len(kinds))
	for i, kind := range kinds {
		documents[i] = editorial.PreviewDocument{
			Kind: kind, Draft: "Draft " + kind, State: "accepted", Revision: 1,
			Review: editorial.Review{Verdict: "clean", Findings: []editorial.ReviewFinding{}},
		}
	}
	return editorial.Edition{Documents: documents}
}

func TestModelEditorialPreviewAllowsGatedFiveDocuments(t *testing.T) {
	gated := modelTestEdition()
	gated.Documents = gated.Documents[:5]
	if !editorial.ValidPreviewEdition(&gated) || !validModelEditorialEdition(&gated) {
		t.Fatal("gated five-document edition rejected")
	}
	result := modelTestResult(gated, nil)
	projected, ok := projectModelEditorialEdition(result.RunID, result, true)
	if !ok || len(projected.Documents) != 5 {
		t.Fatalf("gated projection = %d documents, %v", len(projected.Documents), ok)
	}
	for _, doc := range projected.Documents {
		if doc.Kind == "teaser" {
			t.Fatal("gated projection included teaser")
		}
	}
	bad := modelTestEdition()
	bad.Documents = append(append([]editorial.PreviewDocument(nil), bad.Documents[:4]...), bad.Documents[5])
	if editorial.ValidPreviewEdition(&bad) || validModelEditorialEdition(&bad) {
		t.Fatal("five-document edition with teaser accepted")
	}
	if _, ok := projectModelEditorialEdition(result.RunID, modelTestResult(bad, nil), true); ok {
		t.Fatal("projection accepted five-document edition with teaser")
	}
}

func TestModelProjectionPreservesEngineFindings(t *testing.T) {
	description := strings.Repeat("a", 600)
	source := chronicler.Review{Verdict: "major", Findings: []chronicler.ReviewFinding{{
		Severity: "major", Code: "fact", Description: description, Verified: false,
		Citations: []chronicler.Citation{{Cue: 1, Quote: "private"}},
	}}}
	raw, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	review, ok := projectModelReview(chronicler.Document{Review: raw})
	if !ok || review.Verdict != "major" || len(review.Findings) != 1 {
		t.Fatalf("review = %+v, %v", review, ok)
	}
	finding := review.Findings[0]
	if finding.Severity != "major" || finding.Code != "fact" || finding.Description != description ||
		finding.Verified || len(finding.Citations) != 0 {
		t.Fatalf("finding = %+v", finding)
	}

	compression, err := json.Marshal(chronicler.Review{Verdict: "major", Findings: []chronicler.ReviewFinding{{
		Severity: "major", Code: "accuracy", Description: "kept code", Verified: true,
		Citations: []chronicler.Citation{},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	review, ok = projectModelReview(chronicler.Document{Review: compression})
	if !ok || review.Findings[0].Code != "accuracy" {
		t.Fatalf("compression review = %+v, %v", review, ok)
	}

	if _, ok := projectModelReview(chronicler.Document{Review: json.RawMessage(
		`{"verdict":"major","findings":[{"severity":"major","code":"fact","description":"x","citations":[]}]}`,
	)}); ok {
		t.Fatal("missing verification must be rejected")
	}
	if _, ok := projectModelReview(chronicler.Document{Findings: []string{"major / fact: fabricated"}}); ok {
		t.Fatal("fallback findings must be rejected")
	}
}

func TestModelEditorialPreviewSizeIncludesOuterResult(t *testing.T) {
	edition := modelTestEdition()
	doc := &edition.Documents[0]
	doc.Review.Verdict = "major"
	target := editorial.PreviewJSONBytes - 5 // outer PreviewResult adds 12 bytes
	marshalLen := func() int {
		data, err := json.Marshal(edition)
		if err != nil {
			t.Fatal(err)
		}
		return len(data)
	}
	add := func(description string) {
		doc.Review.Findings = append(doc.Review.Findings, editorial.ReviewFinding{
			Severity: "major", Code: "fact", Description: description,
			Verified: true, Citations: []editorial.Citation{},
		})
	}
	for {
		remaining := target - marshalLen()
		add("")
		cost := marshalLen() - (target - remaining)
		doc.Review.Findings = doc.Review.Findings[:len(doc.Review.Findings)-1]
		if remaining >= cost+8192 {
			add(strings.Repeat("x", 8192))
			continue
		}
		if remaining >= cost+1 {
			add(strings.Repeat("x", remaining-cost))
			break
		}
		last := &doc.Review.Findings[len(doc.Review.Findings)-1]
		need := cost - remaining + 1
		last.Description = last.Description[:len(last.Description)-need]
		add(strings.Repeat("x", 1))
		break
	}
	if got := marshalLen(); got != target {
		t.Fatalf("edition size = %d, want %d", got, target)
	}
	if !editorial.ValidPreviewEdition(&edition) {
		t.Fatal("inner edition must be valid")
	}
	if validModelEditorialEdition(&edition) {
		t.Fatal("outer PreviewResult size must be enforced")
	}
}

func modelTestResult(edition editorial.Edition, evidence json.RawMessage) chronicler.Result {
	result := chronicler.Result{
		RunID: strings.Repeat("a", 64), ModelRevision: "revision", Status: "review", Evidence: evidence,
	}
	for _, doc := range edition.Documents {
		findings := make([]chronicler.ReviewFinding, 0, len(doc.Review.Findings))
		for _, finding := range doc.Review.Findings {
			findings = append(findings, chronicler.ReviewFinding{
				Severity: finding.Severity, Code: chronicler.FindingCode(finding.Code),
				Description: finding.Description, Verified: finding.Verified,
				Citations: []chronicler.Citation{},
			})
		}
		review, _ := json.Marshal(chronicler.Review{Verdict: doc.Review.Verdict, Findings: findings})
		result.Documents = append(result.Documents, chronicler.Document{
			Kind: doc.Kind, Text: doc.Draft, State: doc.State, Revision: doc.Revision, Review: review,
		})
	}
	return result
}

func TestModelPreviewEvidenceSummary(t *testing.T) {
	coverage := make([]chronicler.CueCoverage, 0, 8)
	for i := 1; i <= 8; i++ {
		status := "evidence"
		if i == 6 || i == 7 {
			status = "no_event"
		} else if i == 8 {
			status = "recap"
		}
		coverage = append(coverage, chronicler.CueCoverage{Cue: i, Status: status})
	}
	facts := make([]chronicler.EvidenceFact, 0, 15)
	for i := 0; i < 15; i++ {
		text := "Verified fact " + string(rune('a'+i))
		if i == 0 {
			text = strings.Repeat("long fact ", 100)
		}
		citationCount := 1
		if i == 1 {
			citationCount = editorial.MaxPreviewEvidenceCues + 5
		}
		citations := make([]chronicler.Citation, 0, citationCount)
		for j := 0; j < citationCount; j++ {
			cue := (j % 5) + 1
			if i == 1 {
				cue = j + 1
			}
			citations = append(citations, chronicler.Citation{Cue: cue, Quote: "raw transcript secret"})
		}
		facts = append(facts, chronicler.EvidenceFact{Fact: text, Citations: citations})
	}
	raw, err := json.Marshal([]chronicler.Evidence{{Coverage: coverage, Facts: facts}})
	if err != nil {
		t.Fatal(err)
	}
	result := modelTestResult(modelTestEdition(), raw)
	edition, ok := projectModelEditorialEdition(result.RunID, result, true)
	if !ok || edition.Evidence == nil {
		t.Fatalf("projection = %+v, %v", edition.Evidence, ok)
	}
	evidence := edition.Evidence
	if len(evidence.Facts) != editorial.MaxPreviewEvidenceFacts || evidence.Omitted != 3 || !evidence.Truncated {
		t.Fatalf("evidence bounds = %+v", evidence)
	}
	if evidence.Coverage.Total != 8 || evidence.Coverage.Evidence != 5 ||
		evidence.Coverage.NoEvent != 2 || evidence.Coverage.Recap != 1 {
		t.Fatalf("coverage = %+v", evidence.Coverage)
	}
	if len(evidence.Facts[0].Text) > editorial.MaxPreviewEvidenceTextBytes {
		t.Fatalf("fact text not bounded: %d", len(evidence.Facts[0].Text))
	}
	if len(evidence.Facts[1].Cues) != editorial.MaxPreviewEvidenceCues {
		t.Fatalf("cues not bounded: %d", len(evidence.Facts[1].Cues))
	}
	for _, fact := range evidence.Facts {
		if fact.Text == "" {
			t.Fatal("empty fact")
		}
		for _, cue := range fact.Cues {
			if cue <= 0 || cue > editorial.MaxPreviewEvidenceCueID {
				t.Fatalf("cue = %d", cue)
			}
		}
	}
	data, err := json.Marshal(edition)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"quote"`) || strings.Contains(string(data), "raw transcript secret") {
		t.Fatalf("raw evidence leaked: %s", data)
	}

	shortRaw, err := json.Marshal([]chronicler.Evidence{{
		Coverage: []chronicler.CueCoverage{{Cue: 1, Status: "evidence"}},
		Facts: []chronicler.EvidenceFact{{
			Fact: "Short fact", Citations: []chronicler.Citation{{Cue: 1, Quote: "q"}},
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	short, ok := projectModelEditorialEdition(result.RunID, modelTestResult(modelTestEdition(), shortRaw), true)
	if !ok || short.Evidence == nil || short.Evidence.Omitted != 0 || short.Evidence.Truncated ||
		len(short.Evidence.Facts) != 1 || len(short.Evidence.Facts[0].Cues) != 1 {
		t.Fatalf("short evidence = %+v, %v", short.Evidence, ok)
	}

	unmanaged, ok := projectModelEditorialEdition(result.RunID, modelTestResult(modelTestEdition(), raw), false)
	if !ok || unmanaged.Evidence != nil {
		t.Fatalf("unmanaged projection = %+v, %v", unmanaged.Evidence, ok)
	}
	unmanagedData, err := json.Marshal(unmanaged)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(unmanagedData), `"evidence"`) {
		t.Fatalf("unmanaged preview gained evidence field: %s", unmanagedData)
	}

	for _, invalid := range []string{
		`{`,
		`[{"coverage":[{"cue":1,"status":"unknown"}],"facts":[]}]`,
		`[{"coverage":[{"cue":1,"status":"evidence"}],"facts":[{"fact":"","citations":[{"cue":1,"quote":"q"}]}]}]`,
		`[{"coverage":[{"cue":1,"status":"evidence"}],"facts":[{"fact":"fact","citations":[{"cue":0,"quote":"q"}]}]}]`,
		`[{"coverage":[],"facts":[{"fact":"` + strings.Repeat("x", editorial.PreviewJSONBytes) + `","citations":[{"cue":1,"quote":"q"}]}]}]`,
	} {
		if _, ok := projectModelEditorialEdition(result.RunID, modelTestResult(modelTestEdition(), json.RawMessage(invalid)), true); ok {
			t.Fatalf("invalid evidence accepted: %s", invalid)
		}
	}
}

func TestModelPreviewLegacyAndOversizedEvidenceFallback(t *testing.T) {
	legacy := modelTestEdition()
	result := modelTestResult(legacy, nil)
	edition, ok := projectModelEditorialEdition(result.RunID, result, true)
	if !ok || edition.Evidence != nil {
		t.Fatalf("legacy projection = %+v, %v", edition.Evidence, ok)
	}
	data, err := json.Marshal(edition)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"evidence"`) {
		t.Fatalf("legacy preview gained evidence field: %s", data)
	}

	near := modelTestEdition()
	doc := &near.Documents[0]
	doc.Review.Verdict = "major"
	target := editorial.PreviewJSONBytes - 12
	marshalLen := func(e editorial.Edition) int {
		data, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		return len(data)
	}
	add := func(description string) {
		doc.Review.Findings = append(doc.Review.Findings, editorial.ReviewFinding{
			Severity: "major", Code: "fact", Description: description,
			Verified: true, Citations: []editorial.Citation{},
		})
	}
	for {
		remaining := target - marshalLen(near)
		add("")
		cost := marshalLen(near) - (target - remaining)
		doc.Review.Findings = doc.Review.Findings[:len(doc.Review.Findings)-1]
		if remaining >= cost+8192 {
			add(strings.Repeat("x", 8192))
			continue
		}
		if remaining >= cost+1 {
			add(strings.Repeat("x", remaining-cost))
			break
		}
		last := &doc.Review.Findings[len(doc.Review.Findings)-1]
		need := cost - remaining + 1
		last.Description = last.Description[:len(last.Description)-need]
		add(strings.Repeat("x", 1))
		break
	}
	if marshalLen(near) != target || !validModelEditorialEdition(&near) {
		t.Fatalf("near-limit legacy preview invalid: %d", marshalLen(near))
	}
	evidenceRaw, err := json.Marshal([]chronicler.Evidence{{
		Coverage: []chronicler.CueCoverage{{Cue: 1, Status: "evidence"}},
		Facts: []chronicler.EvidenceFact{{
			Fact: "Bounded fact", Citations: []chronicler.Citation{{Cue: 1, Quote: "q"}},
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	projected, ok := projectModelEditorialEdition(result.RunID, modelTestResult(near, evidenceRaw), true)
	if !ok || projected.Evidence != nil || !validModelEditorialEdition(&projected) {
		t.Fatalf("near-limit preview with extension = %+v, %v", projected.Evidence, ok)
	}
}
