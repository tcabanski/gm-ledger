// SPDX-License-Identifier: GPL-3.0-or-later

package editorial

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestEditStatusWireStrictAndBounded(t *testing.T) {
	id := strings.Repeat("a", 64)
	claimData := `{"id":"` + id + `","runId":"` + id + `","actionId":"` + id + `"}`
	var claim EditStatusClaim
	if err := json.Unmarshal([]byte(claimData), &claim); err != nil || !ValidEditStatusClaim(claim) {
		t.Fatalf("claim = %+v, %v", claim, err)
	}
	for _, raw := range []string{
		`{"id":"` + id + `","runId":"` + id + `"}`,
		`{"id":"` + id + `","runId":"` + id + `","actionId":"` + id + `","extra":1}`,
		`{"id":"` + id + `","id":"` + id + `","runId":"` + id + `","actionId":"` + id + `"}`,
		`{"id":"` + id + `","runId":"` + id + `","actionId":null}`,
	} {
		var c EditStatusClaim
		if err := json.Unmarshal([]byte(raw), &c); err == nil && ValidEditStatusClaim(c) {
			t.Fatalf("accepted invalid claim %s", raw)
		}
	}
	for _, status := range []string{"accepted", "held", "rejected", "uncertain", EditStatusMissing} {
		var result EditStatusResult
		raw := `{"status":"` + status + `"}`
		if err := json.Unmarshal([]byte(raw), &result); err != nil || !ValidEditStatusResult(result) {
			t.Fatalf("valid result %s rejected: %+v %v", status, result, err)
		}
	}
	for _, raw := range []string{
		`{}`,
		`{"status":"pending"}`,
		`{"status":"accepted","extra":true}`,
		`{"status":"accepted","status":"held"}`,
		`{"status":1}`,
	} {
		var r EditStatusResult
		if err := json.Unmarshal([]byte(raw), &r); err == nil && ValidEditStatusResult(r) {
			t.Fatalf("accepted invalid result %s", raw)
		}
	}
}
