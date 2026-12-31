// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import "testing"

func TestEditorialOperatorPolicy(t *testing.T) {
	for _, tc := range []struct {
		name  string
		actor sessionInfo
		want  bool
	}{
		{"normal granted", sessionInfo{mode: "normal", operator: true, liveGrant: true, real: "super", effective: "super"}, true},
		{"assigned GM", sessionInfo{mode: "normal", real: "gm", effective: "gm"}, false},
		{"player", sessionInfo{mode: "player", liveGrant: true, real: "super", effective: "super"}, false},
		{"act as GM", sessionInfo{mode: "acting", liveGrant: true, real: "super", effective: "gm"}, false},
		{"revoked", sessionInfo{mode: "normal", real: "super", effective: "super"}, false},
		{"stale grant", sessionInfo{mode: "normal", operator: true, real: "super", effective: "super"}, false},
	} {
		campaign := scheduleCampaign{GMID: tc.actor.effective}
		if got := editorialOperator(tc.actor); got != tc.want {
			t.Fatalf("%s: editorialOperator() = %v, want %v", tc.name, got, tc.want)
		}
		if got := editorialPreviewAccess(tc.actor, campaign); got != tc.want {
			t.Fatalf("%s: editorialPreviewAccess() = %v, want %v", tc.name, got, tc.want)
		}
		if got := editorialModelViewOperator(tc.actor); got != tc.want {
			t.Fatalf("%s: editorialModelViewOperator() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
