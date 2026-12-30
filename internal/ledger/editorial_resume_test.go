// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import "testing"

func TestEditorialResumeGate(t *testing.T) {
	for _, tc := range []struct {
		status, reason string
		checkpoint     bool
		want           bool
	}{
		{"held", "stopped", true, true},
		{"held", "stopped", false, false},
		{"held", "source_rejected", true, false},
		{"held", "uncertain", true, false},
		{"held", "state_unavailable", true, false},
		{"running", "stopped", true, false},
		{"ready", "stopped", true, false},
		{"queued", "stopped", true, false},
	} {
		if got := editorialResumeAllowed(tc.status, tc.reason, tc.checkpoint); got != tc.want {
			t.Fatalf("gate(%q, %q, %v)=%v, want %v", tc.status, tc.reason, tc.checkpoint, got, tc.want)
		}
	}
}
