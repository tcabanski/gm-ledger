// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"testing"
	"time"
)

func TestSchedulerTickFutureOnlyGeneration(t *testing.T) {
	now := time.Date(2026, 1, 10, 20, 0, 0, 0, time.UTC)
	if desiredSlotAllowed(false, now, now) || desiredSlotAllowed(false, now.Add(-time.Minute), now) {
		t.Fatal("later reconciliation must not invent started slots")
	}
	if !desiredSlotAllowed(false, now.Add(time.Minute), now) {
		t.Fatal("future slot rejected")
	}
	if !desiredSlotAllowed(true, now.Add(-time.Minute), now) {
		t.Fatal("initial launch catalog rejected started slot")
	}
}

func TestRunSchedulerTickRequiresStore(t *testing.T) {
	if err := (App{}).RunSchedulerTick(nil, time.Time{}); err == nil {
		t.Fatal("tick without store must fail")
	}
}

func TestRunSchedulerNotificationTickRequiresStore(t *testing.T) {
	if err := (App{}).RunSchedulerNotificationTick(nil, time.Time{}); err == nil {
		t.Fatal("notification tick without store must fail")
	}
}
