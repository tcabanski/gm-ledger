// SPDX-License-Identifier: GPL-3.0-or-later

package editorial

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const (
	testManagedGM = "12345678901234567"
	testManagedP1 = "12345678901234568"
	testManagedP2 = "12345678901234569"
	testManagedP3 = "12345678901234570"
)

func testManagedCandidate() RecordingCandidate {
	return RecordingCandidate{
		Digest:   strings.Repeat("a", 64),
		Identity: strings.Repeat("b", 64),
		Speakers: []RecordingSpeaker{
			{Label: "GM", SuggestedID: testManagedGM},
			{Label: "Alice", SuggestedID: testManagedP1},
			{Label: "Bob", SuggestedID: testManagedP2},
		},
	}
}

func testManagedSelection() RecordingSelection {
	return RecordingSelection{
		Digest:   strings.Repeat("a", 64),
		Identity: strings.Repeat("b", 64),
		Mapping: map[string]string{
			"GM":    testManagedGM,
			"Alice": testManagedP1,
			"Bob":   testManagedP2,
		},
	}
}

func testManagedCast() []CastMember {
	return []CastMember{
		{Character: "Narrator", DiscordID: testManagedGM, IsGM: true},
		{Character: "Aria", DiscordID: testManagedP1},
		{Character: "Bram", DiscordID: testManagedP2},
	}
}

func TestManagedWireJSON(t *testing.T) {
	recording := testManagedSelection()
	in := Input{GMID: testManagedGM, Mode: "model", Recording: &recording}
	data, err := json.Marshal(in)
	if err != nil || !strings.Contains(string(data), `"recording"`) || !strings.Contains(string(data), `"mode":"model"`) {
		t.Fatalf("managed input JSON = %s, %v", data, err)
	}
	var decoded Input
	if err := json.Unmarshal(data, &decoded); err != nil || !ValidRecordingSelection(*decoded.Recording) {
		t.Fatalf("managed input decode = %+v, %v", decoded, err)
	}
	legacy, err := json.Marshal(Input{GMID: testManagedGM})
	if err != nil || strings.Contains(string(legacy), `"recording"`) {
		t.Fatalf("legacy input JSON = %s, %v", legacy, err)
	}

	request := ScanRequest{ID: "run", CampaignID: "campaign", SlotID: "slot", Revision: 1, Input: in}
	if data, err = json.Marshal(request); err != nil ||
		!strings.Contains(string(data), `"campaignId"`) || !strings.Contains(string(data), `"slotId"`) {
		t.Fatalf("scan request JSON = %s, %v", data, err)
	}
	for _, raw := range []string{
		`{"digest":"` + strings.Repeat("a", 64) + `","identity":"` + strings.Repeat("b", 64) + `","mapping":{},"extra":1}`,
		`{"digest":"` + strings.Repeat("a", 64) + `","identity":"` + strings.Repeat("b", 64) + `","mapping":{"x":"` + testManagedP1 + `","x":"` + testManagedP2 + `"}}`,
	} {
		var selection RecordingSelection
		if err := json.Unmarshal([]byte(raw), &selection); err == nil {
			t.Fatalf("expected strict recording selection rejection: %s", raw)
		}
	}
}

func TestValidScanResult(t *testing.T) {
	candidate := testManagedCandidate()
	if !ValidScanResult(ScanResult{Candidates: []RecordingCandidate{candidate}}) {
		t.Fatal("valid scan result rejected")
	}
	for _, reason := range []string{"no_recording", "source_rejected", "ambiguous", "state_unavailable"} {
		if !ValidScanResult(ScanResult{Reason: reason}) {
			t.Fatalf("valid empty result reason rejected: %s", reason)
		}
	}
	if ValidScanResult(ScanResult{Reason: "missing"}) || ValidScanResult(ScanResult{}) ||
		ValidScanResult(ScanResult{Candidates: []RecordingCandidate{candidate}, Reason: "ambiguous"}) {
		t.Fatal("invalid empty/nonempty scan reason accepted")
	}

	ambiguous := candidate
	ambiguous.Digest = strings.Repeat("c", 64)
	if !ValidScanResult(ScanResult{Candidates: []RecordingCandidate{candidate, ambiguous}}) {
		t.Fatal("duplicate identity ambiguity rejected")
	}
	duplicate := candidate
	if ValidScanResult(ScanResult{Candidates: []RecordingCandidate{candidate, duplicate}}) {
		t.Fatal("duplicate digest accepted")
	}
	many := ScanResult{}
	for i := 0; i < 9; i++ {
		item := candidate
		item.Digest = fmt.Sprintf("%064x", i+1)
		many.Candidates = append(many.Candidates, item)
	}
	if ValidScanResult(many) || !ValidScanResult(ScanResult{Candidates: many.Candidates[:8]}) {
		t.Fatal("candidate limit not enforced")
	}

	bad := []RecordingCandidate{
		func() RecordingCandidate { c := candidate; c.Digest = strings.ToUpper(c.Digest); return c }(),
		func() RecordingCandidate { c := candidate; c.Identity = "short"; return c }(),
		func() RecordingCandidate { c := candidate; c.Speakers = nil; return c }(),
		func() RecordingCandidate { c := candidate; c.Speakers[0].Label = ""; return c }(),
		func() RecordingCandidate { c := candidate; c.Speakers[0].Label = "bad\nlabel"; return c }(),
		func() RecordingCandidate { c := candidate; c.Speakers[0].Label = string(make([]byte, 201)); return c }(),
		func() RecordingCandidate { c := candidate; c.Speakers[0].SuggestedID = "01234567890123456"; return c }(),
		func() RecordingCandidate { c := candidate; c.Speakers[0].SuggestedID = "1234567890123456"; return c }(),
		func() RecordingCandidate { c := candidate; c.Speakers[1].Label = c.Speakers[0].Label; return c }(),
	}
	for i, item := range bad {
		if ValidScanResult(ScanResult{Candidates: []RecordingCandidate{item}}) {
			t.Fatalf("invalid candidate %d accepted", i)
		}
	}
	tooMany := candidate
	tooMany.Speakers = nil
	for i := 0; i < 49; i++ {
		tooMany.Speakers = append(tooMany.Speakers, RecordingSpeaker{Label: fmt.Sprintf("speaker-%d", i)})
	}
	if ValidScanResult(ScanResult{Candidates: []RecordingCandidate{tooMany}}) {
		t.Fatal("speaker limit not enforced")
	}
}

func TestValidRecordingSelection(t *testing.T) {
	selection := testManagedSelection()
	if !ValidRecordingSelection(selection) {
		t.Fatal("valid selection rejected")
	}
	bad := []RecordingSelection{
		func() RecordingSelection { s := selection; s.Digest = "x"; return s }(),
		func() RecordingSelection { s := selection; s.Mapping = nil; return s }(),
		func() RecordingSelection { s := selection; s.Mapping[""] = testManagedP3; return s }(),
		func() RecordingSelection { s := selection; s.Mapping["Bad\n"] = testManagedP3; return s }(),
		func() RecordingSelection { s := selection; s.Mapping["Alice"] = testManagedGM; return s }(),
		func() RecordingSelection { s := selection; s.Mapping["Alice"] = "01234567890123456"; return s }(),
	}
	for i, item := range bad {
		if ValidRecordingSelection(item) {
			t.Fatalf("invalid selection %d accepted", i)
		}
	}
}

func TestMatchesCandidate(t *testing.T) {
	selection := testManagedSelection()
	candidate := testManagedCandidate()
	cast := testManagedCast()
	if !MatchesCandidate(selection, candidate, cast) {
		t.Fatal("matching candidate rejected")
	}

	wrongDigest := selection
	wrongDigest.Digest = strings.Repeat("c", 64)
	if MatchesCandidate(wrongDigest, candidate, cast) {
		t.Fatal("digest mismatch accepted")
	}
	extraLabel := testManagedSelection()
	extraLabel.Mapping["Carol"] = testManagedP3
	if MatchesCandidate(extraLabel, candidate, cast) {
		t.Fatal("extra mapping label accepted")
	}
	missingLabel := testManagedSelection()
	delete(missingLabel.Mapping, "Bob")
	if MatchesCandidate(missingLabel, candidate, cast) {
		t.Fatal("missing mapping label accepted")
	}
	suggested := testManagedSelection()
	suggested.Mapping["Alice"] = testManagedP2
	suggested.Mapping["Bob"] = testManagedP1
	if MatchesCandidate(suggested, candidate, cast) {
		t.Fatal("suggested ID conflict accepted")
	}
	inactive := testManagedSelection()
	inactive.Mapping["Bob"] = testManagedP3
	if MatchesCandidate(inactive, candidate, cast) {
		t.Fatal("inactive mapped ID accepted")
	}
	gmAbsent := testManagedSelection()
	delete(gmAbsent.Mapping, "GM")
	gmAbsent.Mapping["Bob"] = testManagedP2
	gmAbsent.Mapping["Alice"] = testManagedP1
	candidateNoGM := candidate
	candidateNoGM.Speakers = []RecordingSpeaker{{Label: "Alice", SuggestedID: testManagedP1}, {Label: "Bob", SuggestedID: testManagedP2}}
	if MatchesCandidate(gmAbsent, candidateNoGM, cast) {
		t.Fatal("non-speaking GM accepted")
	}
	noMajority := testManagedSelection()
	noMajority.Mapping = map[string]string{"GM": testManagedGM, "Alice": testManagedP1}
	noMajorityCandidate := candidate
	noMajorityCandidate.Speakers = []RecordingSpeaker{{Label: "GM", SuggestedID: testManagedGM}, {Label: "Alice", SuggestedID: testManagedP1}}
	majorityCast := append(testManagedCast(), CastMember{Character: "Carol", DiscordID: testManagedP3})
	if MatchesCandidate(noMajority, noMajorityCandidate, majorityCast) {
		t.Fatal("non-majority player speech accepted")
	}
}

func testManagedParts() []RecordingPart {
	return []RecordingPart{
		{Digest: strings.Repeat("c", 64), Identity: strings.Repeat("d", 64)},
		{Digest: strings.Repeat("e", 64), Identity: strings.Repeat("f", 64)},
	}
}

func testManagedMultipartCandidate() RecordingCandidate {
	return RecordingCandidate{
		Parts: testManagedParts(),
		Speakers: []RecordingSpeaker{
			{Label: "GM", SuggestedID: testManagedGM},
			{Label: "Alice", SuggestedID: testManagedP1},
			{Label: "Bob", SuggestedID: testManagedP2},
		},
	}
}

func testManagedMultipartSelection() RecordingSelection {
	return RecordingSelection{
		Parts: testManagedParts(),
		Mapping: map[string]string{
			"GM": testManagedGM, "Alice": testManagedP1, "Bob": testManagedP2,
		},
	}
}

func TestManagedMultipartWireJSON(t *testing.T) {
	selection := testManagedMultipartSelection()
	data, err := json.Marshal(selection)
	if err != nil {
		t.Fatalf("multipart selection JSON = %s, %v", data, err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatalf("multipart selection JSON = %s, %v", data, err)
	}
	_, hasParts := wire["parts"]
	_, hasDigest := wire["digest"]
	_, hasIdentity := wire["identity"]
	if !hasParts || hasDigest || hasIdentity || len(wire) != 2 {
		t.Fatalf("multipart selection JSON = %s", data)
	}
	var decoded RecordingSelection
	if err := json.Unmarshal(data, &decoded); err != nil || !reflect.DeepEqual(decoded, selection) ||
		!ValidRecordingSelection(decoded) ||
		!MatchesCandidate(decoded, testManagedMultipartCandidate(), testManagedCast()) {
		t.Fatalf("multipart selection decode = %+v, %v", decoded, err)
	}
	if !ValidScanResult(ScanResult{Candidates: []RecordingCandidate{testManagedMultipartCandidate()}}) {
		t.Fatal("valid multipart scan result rejected")
	}
	for _, raw := range []string{
		`{"parts":[{"digest":"` + strings.Repeat("c", 64) + `","identity":"` + strings.Repeat("d", 64) + `"}],"mapping":{}}`,
		`{"digest":"` + strings.Repeat("a", 64) + `","identity":"` + strings.Repeat("b", 64) + `","parts":null,"mapping":{}}`,
		`{"digest":"` + strings.Repeat("a", 64) + `","identity":"` + strings.Repeat("b", 64) + `","parts":[{"digest":"` + strings.Repeat("c", 64) + `","identity":"` + strings.Repeat("d", 64) + `"}],"mapping":{}}`,
	} {
		var selection RecordingSelection
		if err := json.Unmarshal([]byte(raw), &selection); err == nil {
			t.Fatalf("expected strict multipart selection rejection: %s", raw)
		}
	}
}

func TestValidMultipartSelection(t *testing.T) {
	selection := testManagedMultipartSelection()
	if !ValidRecordingSelection(selection) {
		t.Fatal("valid multipart selection rejected")
	}
	parts := testManagedParts()
	many := make([]RecordingPart, 9)
	for i := range many {
		many[i] = RecordingPart{
			Digest:   fmt.Sprintf("%064x", i+1),
			Identity: fmt.Sprintf("%064x", i+101),
		}
	}
	bad := []RecordingSelection{
		func() RecordingSelection { s := selection; s.Parts = parts[:1]; return s }(),
		func() RecordingSelection { s := selection; s.Parts = many; return s }(),
		func() RecordingSelection {
			s := selection
			s.Parts = []RecordingPart{parts[0], parts[0]}
			return s
		}(),
		func() RecordingSelection {
			s := selection
			p := parts[1]
			p.Identity = parts[0].Identity
			s.Parts = []RecordingPart{parts[0], p}
			return s
		}(),
		func() RecordingSelection {
			s := selection
			s.Digest = strings.Repeat("a", 64)
			s.Identity = strings.Repeat("b", 64)
			return s
		}(),
	}
	for i, item := range bad {
		if ValidRecordingSelection(item) {
			t.Fatalf("invalid multipart selection %d accepted", i)
		}
	}
	reordered := testManagedMultipartSelection()
	reordered.Parts = []RecordingPart{parts[1], parts[0]}
	candidate := testManagedMultipartCandidate()
	if MatchesCandidate(reordered, candidate, testManagedCast()) {
		t.Fatal("reordered multipart selection accepted")
	}
	single := testManagedSelection()
	if MatchesCandidate(single, candidate, testManagedCast()) ||
		MatchesCandidate(selection, testManagedCandidate(), testManagedCast()) {
		t.Fatal("single/multipart cross match accepted")
	}
	duplicate := candidate
	duplicate.Parts = []RecordingPart{parts[0], parts[0]}
	if ValidScanResult(ScanResult{Candidates: []RecordingCandidate{duplicate}}) {
		t.Fatal("duplicate multipart candidate part accepted")
	}
}
