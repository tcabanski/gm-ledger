// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func testAPIErrorCode(err error) string {
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		return apiErr.code
	}
	return ""
}

func TestValidateScheduleSettings(t *testing.T) {
	settings := scheduleSettings{Mode: "off"}
	if err := validateScheduleSettings(&settings); err != nil {
		t.Fatalf("default settings rejected: %v", err)
	}
	settings = scheduleSettings{
		Mode:           "full",
		FoundryWorld:   "  MyWorld ",
		GuildID:        "123456789012345678",
		DocumentFolder: "Campaign Folder",
	}
	if err := validateScheduleSettings(&settings); err != nil {
		t.Fatalf("valid settings rejected: %v", err)
	}
	if settings.FoundryWorld != "MyWorld" {
		t.Fatalf("foundry world = %q", settings.FoundryWorld)
	}
	for _, bad := range []scheduleSettings{
		{Mode: "other"},
		{Mode: "off", DocumentFolder: "../escape"},
		{Mode: "off", DocumentFolder: ".hidden"},
		{Mode: "off", GuildID: "not-a-snowflake"},
		{Mode: "off", RecordingChannelID: "123"},
		{Mode: "off", FoundryPosting: true},
	} {
		if err := validateScheduleSettings(&bad); err == nil {
			t.Fatalf("invalid settings accepted: %+v", bad)
		}
	}
}

func TestValidateScheduleSettingsCalendarFields(t *testing.T) {
	settings := scheduleSettings{
		Mode:             "off",
		CalendarPosting:  true,
		CalendarID:       " calendar-1 ",
		CalendarSeriesID: " series-1 ",
	}
	if err := validateScheduleSettings(&settings); err != nil {
		t.Fatalf("valid calendar binding rejected: %v", err)
	}
	if settings.CalendarID != "calendar-1" || settings.CalendarSeriesID != "series-1" {
		t.Fatalf("calendar binding not normalized: %+v", settings)
	}
	for _, bad := range []scheduleSettings{
		{Mode: "off", CalendarPosting: true},
		{Mode: "off", CalendarPosting: true, CalendarID: "calendar-1"},
		{Mode: "off", CalendarPosting: true, CalendarSeriesID: "series-1"},
		{Mode: "off", CalendarID: "bad\nid"},
		{Mode: "off", CalendarSeriesID: "bad\x00id"},
	} {
		if err := validateScheduleSettings(&bad); err == nil {
			t.Fatalf("invalid calendar settings accepted: %+v", bad)
		}
	}
	missing := scheduleSettings{Mode: "off", CalendarPosting: true, CalendarID: "calendar-1"}
	if code := testAPIErrorCode(validateScheduleSettings(&missing)); code != "calendar_binding_required" {
		t.Fatalf("missing calendar binding code = %q", code)
	}
}

func TestScheduleSettingsPatchPreservesHiddenValues(t *testing.T) {
	stored := scheduleSettings{
		Mode:            "off",
		UpdateNextTitle: true,
		TitlePrefix:     "Prefix",
		FixedTeaser:     "Teaser",
		DocumentFolder:  "Folder",
	}
	var patch scheduleSettingsPatch
	if err := json.Unmarshal([]byte(`{"generateTeaser":true}`), &patch); err != nil {
		t.Fatal(err)
	}
	next := stored
	applyScheduleSettingsPatch(&next, patch)
	if !next.GenerateTeaser || next.CalendarPosting || next.AutoPublish ||
		!next.UpdateNextTitle || next.UpdateNextTeaser || next.FoundryPosting ||
		next.TitlePrefix != "Prefix" || next.FixedTeaser != "Teaser" ||
		next.DocumentFolder != "Folder" {
		t.Fatalf("patch silently changed settings: %+v", next)
	}

	patch = scheduleSettingsPatch{}
	if err := json.Unmarshal([]byte(`{"calendarPosting":true,"calendarId":"cal-1","calendarSeriesId":"series-1","autoPublish":true}`), &patch); err != nil {
		t.Fatal(err)
	}
	next = stored
	applyScheduleSettingsPatch(&next, patch)
	if !next.CalendarPosting || next.CalendarID != "cal-1" || next.CalendarSeriesID != "series-1" ||
		!next.AutoPublish || next.UpdateNextTeaser {
		t.Fatalf("calendar patch changed unrelated settings: %+v", next)
	}
}

func TestValidateHostedWorkflowSettings(t *testing.T) {
	base := scheduleSettings{
		Mode:                "full",
		NotesDelivery:       true,
		GuildID:             "123456789012345678",
		RecordingChannelID:  "223456789012345678",
		SchedulingChannelID: "323456789012345678",
		NotesChannelID:      "423456789012345678",
	}
	if err := validateHostedWorkflowSettings(base); err != nil {
		t.Fatalf("ready workflow rejected: %v", err)
	}
	for _, tc := range []struct {
		mutate func(*scheduleSettings)
		code   string
	}{
		{func(s *scheduleSettings) { s.Mode = "off" }, "workflow_required"},
		{func(s *scheduleSettings) { s.Mode = "recording-cleanup-only" }, "workflow_required"},
		{func(s *scheduleSettings) { s.NotesDelivery = false }, "notes_delivery_required"},
		{func(s *scheduleSettings) { s.GuildID = "" }, "guild_required"},
		{func(s *scheduleSettings) { s.RecordingChannelID = "" }, "voice_route_required"},
		{func(s *scheduleSettings) { s.SchedulingChannelID = "" }, "text_route_required"},
		{func(s *scheduleSettings) { s.NotesChannelID = "" }, "notes_route_required"},
		{func(s *scheduleSettings) { s.RecordingChannelID = s.SchedulingChannelID }, "route_conflict"},
		{func(s *scheduleSettings) { s.NotesChannelID = s.RecordingChannelID }, "route_conflict"},
	} {
		settings := base
		tc.mutate(&settings)
		if code := testAPIErrorCode(validateHostedWorkflowSettings(settings)); code != tc.code {
			t.Fatalf("mutated %+v code = %q, want %q", settings, code, tc.code)
		}
	}
	sameText := base
	sameText.NotesChannelID = sameText.SchedulingChannelID
	if err := validateHostedWorkflowSettings(sameText); err != nil {
		t.Fatalf("same text channel rejected: %v", err)
	}
}

func TestCalendarHasPlayableSchedule(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	future := CalendarSlot{Date: "2026-01-08", Start: now.Add(7 * 24 * time.Hour)}
	if !calendarHasPlayableSchedule([]CalendarSlot{future}, nil, now) {
		t.Fatal("future playable slot not detected")
	}
	skipped := future
	skipped.Skipped = true
	if calendarHasPlayableSchedule([]CalendarSlot{skipped}, nil, now) {
		t.Fatal("skipped slot declared playable")
	}
	cancelled := future
	cancelled.Cancelled = true
	if calendarHasPlayableSchedule([]CalendarSlot{cancelled}, nil, now) {
		t.Fatal("cancelled slot declared playable")
	}
	desired := map[string]CalendarSlot{"2026-01-08": future}
	if calendarHasPlayableSchedule([]CalendarSlot{skipped}, desired, now) {
		t.Fatal("skipped-only schedule declared playable")
	}
	if calendarHasPlayableSchedule([]CalendarSlot{cancelled}, desired, now) {
		t.Fatal("cancelled-only schedule declared playable")
	}
	if !calendarHasPlayableSchedule(nil, desired, now) {
		t.Fatal("desired future setup occurrence not detected")
	}
	otherDesired := map[string]CalendarSlot{
		"2026-01-08": future,
		"2026-01-15": {Date: "2026-01-15", Start: now.Add(14 * 24 * time.Hour)},
	}
	if !calendarHasPlayableSchedule([]CalendarSlot{skipped}, otherDesired, now) {
		t.Fatal("unblocked desired future occurrence not detected")
	}
	past := future
	past.Start = now.Add(-time.Hour)
	if calendarHasPlayableSchedule([]CalendarSlot{past}, map[string]CalendarSlot{past.Date: past}, now) {
		t.Fatal("past slot declared playable")
	}
}
