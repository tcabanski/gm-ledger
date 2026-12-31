// SPDX-License-Identifier: GPL-3.0-or-later

package editorial

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestModelViewChangeWireStrictness(t *testing.T) {
	revision := strings.Repeat("a", 64)
	raw := `{"id":"` + strings.Repeat("b", 64) + `","change":{"revision":"` + revision +
		`","writingEffort":"low","analysisReviewEffort":"medium","creativeEffort":"high"}}`
	var claim ModelViewClaim
	if err := json.Unmarshal([]byte(raw), &claim); err != nil {
		t.Fatal(err)
	}
	if claim.Change == nil || !ValidModelViewChange(claim.Change) || claim.Change.Revision != revision {
		t.Fatalf("claim = %+v", claim)
	}
	for _, invalid := range []string{
		`{"id":"id","change":{"revision":"` + revision + `","writingEffort":"max","analysisReviewEffort":"","creativeEffort":""}}`,
		`{"id":"id","change":{"revision":"short","writingEffort":"","analysisReviewEffort":"","creativeEffort":""}}`,
		`{"id":"id","change":{"revision":"` + revision + `","writingEffort":"","analysisReviewEffort":"","creativeEffort":"","extra":true}}`,
		`{"id":"id","change":{"revision":"` + revision + `","revision":"` + revision + `","writingEffort":"","analysisReviewEffort":"","creativeEffort":""}}`,
	} {
		var candidate ModelViewClaim
		if err := json.Unmarshal([]byte(invalid), &candidate); err == nil &&
			(candidate.Change == nil || ValidModelViewChange(candidate.Change)) {
			t.Fatalf("invalid change accepted: %s", invalid)
		}
	}
	if ValidModelViewChange(nil) || ValidModelViewChange(&ModelViewChange{
		Revision: revision, WritingEffort: "max",
	}) {
		t.Fatal("invalid change validated")
	}
	custom := `{"id":"id","change":{"revision":"` + revision +
		`","writingModel":"custom/writer-v2","analysisReviewModel":"provider:review-2","writingEffort":"low","analysisReviewEffort":"high","creativeEffort":""}}`
	var customClaim ModelViewClaim
	if err := json.Unmarshal([]byte(custom), &customClaim); err != nil {
		t.Fatal(err)
	}
	if customClaim.Change == nil || !ValidModelViewChange(customClaim.Change) ||
		customClaim.Change.WritingModel != "custom/writer-v2" ||
		customClaim.Change.AnalysisReviewModel != "provider:review-2" {
		t.Fatalf("custom claim = %+v", customClaim)
	}
	for _, invalid := range []ModelViewChange{
		{Revision: revision, WritingModel: " padded"},
		{Revision: revision, AnalysisReviewModel: "line\nbreak"},
		{Revision: revision, WritingModel: strings.Repeat("x", 201)},
	} {
		if ValidModelViewChange(&invalid) {
			t.Fatalf("invalid model name accepted: %+v", invalid)
		}
	}
}

func TestModelViewOptionalEditableAndStatus(t *testing.T) {
	view := &ModelView{
		Revision:       strings.Repeat("c", 64),
		Writing:        ModelViewRole{Model: "Sol", ReasoningEffort: "low"},
		AnalysisReview: ModelViewRole{Model: "Astra", ReasoningEffort: "high"},
		CreativeDrafting: ModelViewCreativeDrafting{
			ReasoningEffort: "", Temperature: func() *float64 { v := 0.8; return &v }(),
		},
	}
	if !ValidModelView(view) {
		t.Fatal("base view invalid")
	}
	data, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"editable"`) {
		t.Fatalf("optional editable emitted by default: %s", data)
	}
	editable := true
	view.Editable = &editable
	if !ValidModelView(view) {
		t.Fatal("editable view invalid")
	}
	data, err = json.Marshal(ModelViewResult{View: view})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"editable":true`) {
		t.Fatalf("editable missing: %s", data)
	}
	resultData := `{"view":null,"status":"model_settings_conflict"}`
	var result ModelViewResult
	if err := json.Unmarshal([]byte(resultData), &result); err != nil {
		t.Fatal(err)
	}
	if result.View != nil || !ValidModelViewStatus(result.Status) {
		t.Fatalf("result = %+v", result)
	}
	if ValidModelViewStatus("other") {
		t.Fatal("unbounded status accepted")
	}
}
