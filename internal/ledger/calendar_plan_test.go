// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"testing"
	"time"
)

func calInt(v int) *int { return &v }

func calDate(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parse test time %q: %v", value, err)
	}
	return parsed
}

func TestNumberSlotsZeroSkipExtraAndCancel(t *testing.T) {
	now := calDate(t, "2026-01-10T00:00:00Z")
	slots := []CalendarSlot{
		{ID: "future-b", Date: "2026-01-14", Start: calDate(t, "2026-01-14T19:00:00Z"), Number: calInt(99)},
		{ID: "zero", Date: "2026-01-01", Start: calDate(t, "2026-01-01T19:00:00Z"), SessionZero: true},
		{ID: "skip", Date: "2026-01-03", Start: calDate(t, "2026-01-03T19:00:00Z"), Skipped: true},
		{ID: "future-a", Date: "2026-01-11", Start: calDate(t, "2026-01-11T19:00:00Z"), Extra: true},
		{ID: "cancelled", Date: "2026-01-12", Start: calDate(t, "2026-01-12T19:00:00Z"), Cancelled: true},
	}
	got, err := NumberSlots(slots, 1, now, "")
	if err != nil {
		t.Fatalf("NumberSlots() error = %v", err)
	}
	if got["zero"] == nil || *got["zero"] != 0 {
		t.Fatalf("zero number = %v, want 0", got["zero"])
	}
	if number, ok := got["skip"]; !ok || number != nil {
		t.Fatalf("skip number = %v (present %v), want nil", number, ok)
	}
	if got["future-a"] == nil || *got["future-a"] != 1 {
		t.Fatalf("future-a number = %v, want 1", got["future-a"])
	}
	if got["future-b"] == nil || *got["future-b"] != 2 {
		t.Fatalf("future-b number = %v, want 2", got["future-b"])
	}
	if number, ok := got["cancelled"]; !ok || number != nil {
		t.Fatalf("cancelled slot present=%v number=%v, want present with nil", ok, number)
	}
}

func TestNumberSlotsConflicts(t *testing.T) {
	now := calDate(t, "2026-01-10T00:00:00Z")
	start := calDate(t, "2026-01-11T19:00:00Z")
	tests := []struct {
		name  string
		slots []CalendarSlot
	}{
		{
			name: "duplicate start",
			slots: []CalendarSlot{
				{ID: "a", Date: "2026-01-11", Start: start},
				{ID: "b", Date: "2026-01-12", Start: start},
			},
		},
		{
			name: "duplicate session zero",
			slots: []CalendarSlot{
				{ID: "z1", Date: "2026-01-01", Start: calDate(t, "2026-01-01T19:00:00Z"), SessionZero: true},
				{ID: "z2", Date: "2026-01-02", Start: calDate(t, "2026-01-02T19:00:00Z"), SessionZero: true},
			},
		},
		{
			name: "zero after regular session",
			slots: []CalendarSlot{
				{ID: "a", Date: "2026-01-01", Start: calDate(t, "2026-01-01T19:00:00Z")},
				{ID: "z", Date: "2026-01-02", Start: calDate(t, "2026-01-02T19:00:00Z"), SessionZero: true},
			},
		},
		{
			name: "cancelled duplicate does not conflict",
			slots: []CalendarSlot{
				{ID: "a", Date: "2026-01-11", Start: start},
				{ID: "b", Date: "2026-01-12", Start: start, Cancelled: true},
			},
			// handled below as a success case
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NumberSlots(tt.slots, 1, now, "")
			if tt.name == "cancelled duplicate does not conflict" {
				if err != nil {
					t.Fatalf("NumberSlots() error = %v, want success", err)
				}
				return
			}
			if err == nil {
				t.Fatal("NumberSlots() error = nil, want conflict")
			}
		})
	}
}

func TestNumberSlotsFrozenHistoryAndMutableLatest(t *testing.T) {
	now := calDate(t, "2026-01-10T00:00:00Z")
	base := []CalendarSlot{
		{ID: "s1", Date: "2026-01-01", Start: calDate(t, "2026-01-01T19:00:00Z"), Number: calInt(1)},
		{ID: "s2", Date: "2026-01-02", Start: calDate(t, "2026-01-02T19:00:00Z"), Number: calInt(2)},
		{ID: "s3", Date: "2026-01-11", Start: calDate(t, "2026-01-11T19:00:00Z"), Number: calInt(99)},
	}
	got, err := NumberSlots(base, 1, now, "")
	if err != nil {
		t.Fatalf("NumberSlots() error = %v", err)
	}
	if *got["s1"] != 1 || *got["s2"] != 2 || *got["s3"] != 3 {
		t.Fatalf("preserved numbers = %v,%v,%v, want 1,2,3", *got["s1"], *got["s2"], *got["s3"])
	}

	skippedLatest := append([]CalendarSlot(nil), base...)
	skippedLatest[1].Skipped = true
	got, err = NumberSlots(skippedLatest, 1, now, "s2")
	if err != nil {
		t.Fatalf("mutable latest skip error = %v", err)
	}
	if got["s2"] != nil {
		t.Fatalf("mutable latest skipped number = %v, want nil", got["s2"])
	}
	if *got["s1"] != 1 || *got["s3"] != 2 {
		t.Fatalf("mutable latest future number = %d, want 2", *got["s3"])
	}

	if _, err := NumberSlots(skippedLatest, 1, now, "s1"); err == nil {
		t.Fatal("non-latest mutable started slot accepted")
	}

	lockedLatest := append([]CalendarSlot(nil), base...)
	lockedLatest[1].Locked = true
	lockedLatest[1].Number = calInt(7)
	got, err = NumberSlots(lockedLatest, 1, now, "s2")
	if err != nil {
		t.Fatalf("locked latest error = %v", err)
	}
	if *got["s2"] != 7 || *got["s3"] != 8 {
		t.Fatalf("locked latest numbers = %d,%d, want 7,8", *got["s2"], *got["s3"])
	}

	lockedNil := append([]CalendarSlot(nil), base...)
	lockedNil[0].Locked = true
	lockedNil[0].Number = nil
	if _, err := NumberSlots(lockedNil, 1, now, ""); err == nil {
		t.Fatal("locked nil number accepted")
	}

	manualNil := append([]CalendarSlot(nil), base...)
	manualNil[0].Manual = true
	manualNil[0].Number = nil
	if _, err := NumberSlots(manualNil, 1, now, ""); err == nil {
		t.Fatal("manual nil number accepted")
	}

	regression := append([]CalendarSlot(nil), base...)
	regression[0].Number = calInt(2)
	regression[1].Number = calInt(1)
	if _, err := NumberSlots(regression, 1, now, ""); err == nil {
		t.Fatal("number regression accepted")
	}

	lockedFuture := []CalendarSlot{
		{ID: "a", Date: "2026-01-11", Start: calDate(t, "2026-01-11T19:00:00Z"), Locked: true, Number: calInt(4)},
		{ID: "b", Date: "2026-01-12", Start: calDate(t, "2026-01-12T19:00:00Z")},
	}
	got, err = NumberSlots(lockedFuture, 1, now, "")
	if err != nil {
		t.Fatalf("locked future error = %v", err)
	}
	if *got["a"] != 4 || *got["b"] != 5 {
		t.Fatalf("locked future numbers = %d,%d, want 4,5", *got["a"], *got["b"])
	}
}

func TestNumberSlotsStartedWithoutPreviousNumberGetsInitialNumber(t *testing.T) {
	now := calDate(t, "2026-01-10T00:00:00Z")
	slots := []CalendarSlot{
		{ID: "past", Date: "2026-01-01", Start: calDate(t, "2026-01-01T19:00:00Z")},
		{ID: "future", Date: "2026-01-11", Start: calDate(t, "2026-01-11T19:00:00Z")},
	}
	got, err := NumberSlots(slots, 3, now, "")
	if err != nil {
		t.Fatalf("NumberSlots() error = %v", err)
	}
	if got["past"] == nil {
		t.Fatal("past number = nil, want 3")
	}
	if *got["past"] != 3 {
		t.Fatalf("past number = %d, want 3", *got["past"])
	}
	if got["future"] == nil {
		t.Fatal("future number = nil, want 4")
	}
	if *got["future"] != 4 {
		t.Fatalf("future number = %d, want 4", *got["future"])
	}
}

func TestCheckSkippablePolicy(t *testing.T) {
	now := calDate(t, "2026-01-10T12:00:00Z")
	slots := []CalendarSlot{
		{ID: "old", Date: "2026-01-01", Start: calDate(t, "2026-01-01T19:00:00Z")},
		{ID: "latest", Date: "2026-01-05", Start: calDate(t, "2026-01-05T19:00:00Z")},
		{ID: "future", Date: "2026-01-15", Start: calDate(t, "2026-01-15T19:00:00Z")},
		{ID: "locked-future", Date: "2026-01-16", Start: calDate(t, "2026-01-16T19:00:00Z"), Locked: true},
		{ID: "cancelled", Date: "2026-01-17", Start: calDate(t, "2026-01-17T19:00:00Z"), Cancelled: true},
	}
	find := func(id string) CalendarSlot {
		for _, slot := range slots {
			if slot.ID == id {
				return slot
			}
		}
		t.Fatalf("missing fixture slot %q", id)
		return CalendarSlot{}
	}

	if err := CheckSkippable(slots, find("future"), now); err != nil {
		t.Fatalf("future skip error = %v", err)
	}
	if err := CheckSkippable(slots, find("latest"), now); err != nil {
		t.Fatalf("latest started skip error = %v", err)
	}
	if err := CheckSkippable(slots, find("old"), now); err == nil {
		t.Fatal("non-latest started skip accepted")
	}
	if err := CheckSkippable(slots, find("locked-future"), now); err == nil {
		t.Fatal("locked future skip accepted")
	}
	if err := CheckSkippable(slots, find("cancelled"), now); err == nil {
		t.Fatal("cancelled skip accepted")
	}
	if err := CheckSkippable(slots, CalendarSlot{ID: "missing"}, now); err == nil {
		t.Fatal("missing slot skip accepted")
	}

	lockedLatest := append([]CalendarSlot(nil), slots...)
	lockedLatest[1].Locked = true
	if err := CheckSkippable(lockedLatest, lockedLatest[1], now); err == nil {
		t.Fatal("locked latest started skip accepted")
	}
}

func TestDesiredSlotsRuleBoundaries(t *testing.T) {
	now := calDate(t, "2026-01-01T12:00:00Z")
	rules := []RuleVersion{
		{
			Effective: "2026-01-15",
			Rule: Rule{
				FirstDate: "2026-01-01",
				LocalTime: "20:00",
				Timezone:  "UTC",
				Pattern:   "weekly",
			},
			Duration: 60,
		},
		{
			Effective: "2026-01-01",
			Rule: Rule{
				FirstDate: "2026-01-01",
				LocalTime: "19:00",
				Timezone:  "UTC",
				Pattern:   "weekly",
			},
			Duration: 90,
		},
	}
	got, err := DesiredSlots(rules, now)
	if err != nil {
		t.Fatalf("DesiredSlots() error = %v", err)
	}
	if _, ok := got["2026-01-01"]; !ok {
		t.Fatal("first effective occurrence missing")
	}
	if slot := got["2026-01-01"]; slot.Start.Format(time.RFC3339) != "2026-01-01T19:00:00Z" || slot.Duration != 90 {
		t.Fatalf("2026-01-01 slot = %+v", slot)
	}
	if slot := got["2026-01-08"]; slot.Duration != 90 || slot.Timezone != "UTC" {
		t.Fatalf("2026-01-08 slot = %+v", slot)
	}
	if slot := got["2026-01-15"]; slot.Start.Format(time.RFC3339) != "2026-01-15T20:00:00Z" || slot.Duration != 60 {
		t.Fatalf("boundary slot = %+v, want new rule at 20:00 for 60 minutes", slot)
	}
	if slot := got["2026-01-08"]; slot.Number != nil {
		t.Fatal("desired slot must not assign a number")
	}
}

func TestDesiredSlotsLocalHorizonAndFirstDate(t *testing.T) {
	now := calDate(t, "2026-01-01T02:00:00Z") // 2025-12-31 in Chicago
	rule := RuleVersion{
		Effective: "2025-12-31",
		Rule: Rule{
			FirstDate: "2026-01-02",
			LocalTime: "19:00",
			Timezone:  "America/Chicago",
			Pattern:   "weekly",
		},
		Duration: 120,
	}
	got, err := DesiredSlots([]RuleVersion{rule}, now)
	if err != nil {
		t.Fatalf("DesiredSlots() error = %v", err)
	}
	if _, ok := got["2026-01-02"]; !ok {
		t.Fatal("firstDate occurrence missing")
	}
	if _, ok := got["2027-01-01"]; ok {
		t.Fatal("occurrence beyond local horizon included")
	}
	if slot := got["2026-01-02"]; slot.Start.Format(time.RFC3339) != "2026-01-03T01:00:00Z" {
		t.Fatalf("local start = %s", slot.Start.Format(time.RFC3339))
	}
}

func TestDesiredSlotsRejectsInvalidRules(t *testing.T) {
	now := calDate(t, "2026-01-01T12:00:00Z")
	base := RuleVersion{
		Effective: "2026-01-01",
		Rule: Rule{
			FirstDate: "2026-01-01",
			LocalTime: "19:00",
			Timezone:  "UTC",
			Pattern:   "weekly",
		},
		Duration: 90,
	}
	tests := []struct {
		name  string
		rules []RuleVersion
	}{
		{
			name:  "duplicate effective",
			rules: []RuleVersion{base, base},
		},
		{
			name: "invalid effective",
			rules: []RuleVersion{func() RuleVersion {
				r := base
				r.Effective = "2026-1-1"
				return r
			}()},
		},
		{
			name: "invalid duration",
			rules: []RuleVersion{func() RuleVersion {
				r := base
				r.Duration = 0
				return r
			}()},
		},
		{
			name: "invalid recurrence",
			rules: []RuleVersion{func() RuleVersion {
				r := base
				r.Pattern = "daily"
				return r
			}()},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := DesiredSlots(tt.rules, now); err == nil {
				t.Fatal("DesiredSlots() error = nil, want rejection")
			}
		})
	}
}
