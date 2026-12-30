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
