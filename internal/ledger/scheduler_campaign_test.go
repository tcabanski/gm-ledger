// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import "testing"

func TestScheduleCampaignControlHelpers(t *testing.T) {
	if scheduleModeKind("read") != scheduleModeRead || scheduleModeKind("write") != scheduleModeWrite {
		t.Fatal("schedule mode aliases must map to read/write")
	}
	if got, action, err := scheduleNextStatus("launch", "setup"); err != nil ||
		got != "active" || action != "campaign.launched" {
		t.Fatalf("launch setup = %q, %q, %v", got, action, err)
	}
	if got, _, err := scheduleNextStatus("activate", "paused"); err != nil || got != "active" {
		t.Fatalf("activate paused = %q, %v", got, err)
	}
	if _, _, err := scheduleNextStatus("activate", "ended"); err == nil {
		t.Fatal("ended campaign must remain terminal")
	}
	if _, ok := boundedScheduleText("   ", 200, true); ok {
		t.Fatal("required text accepted whitespace")
	}
	if got, ok := boundedScheduleText("  Name  ", 200, true); !ok || got != "Name" {
		t.Fatalf("bounded text = %q, %v", got, ok)
	}
}
