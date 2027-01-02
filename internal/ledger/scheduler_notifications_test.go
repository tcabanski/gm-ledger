// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestAttendanceNotificationKinds(t *testing.T) {
	if got := attendanceNotificationKinds(nil, attendanceRow{status: "in"}); len(got) != 0 {
		t.Fatalf("default in created kinds = %v", got)
	}
	if got := attendanceNotificationKinds(nil, attendanceRow{status: "out"}); len(got) != 1 || got[0] != notificationKindAttendance {
		t.Fatalf("new out kinds = %v", got)
	}
	prior := attendanceRow{
		status:       "out",
		sharedReason: sql.NullString{String: "family", Valid: true},
		reasonShared: true,
	}
	same := prior
	if got := attendanceNotificationKinds(&prior, same); len(got) != 0 {
		t.Fatalf("unchanged kinds = %v", got)
	}
	redacted := attendanceRow{
		status:        "out",
		privateReason: sql.NullString{String: "medical", Valid: true},
	}
	if got := attendanceNotificationKinds(&prior, redacted); len(got) != 1 || got[0] != notificationKindAttendanceRedaction {
		t.Fatalf("redaction kinds = %v", got)
	}
	redacted.status = "in"
	got := attendanceNotificationKinds(&prior, redacted)
	if len(got) != 2 || got[0] != notificationKindAttendance || got[1] != notificationKindAttendanceRedaction {
		t.Fatalf("status plus redaction kinds = %v", got)
	}
}

func TestAttendanceNotificationIntentPrivacyAndSnapshots(t *testing.T) {
	campaign := scheduleCampaign{ID: "campaign-1", GMID: "  gm-1  "}
	settings := scheduleSettings{
		GuildID:             " 111111111111111111 ",
		SchedulingChannelID: " 222222222222222222 ",
	}
	slot := CalendarSlot{ID: "slot-1", Date: "2026-01-10", Start: time.Date(2026, 1, 10, 19, 0, 0, 0, time.UTC)}
	member := scheduleCastMember{ID: "cast-1"}
	private := attendanceRow{
		status:        "out",
		privateReason: sql.NullString{String: "medical secret", Valid: true},
	}
	intents := buildAttendanceNotificationIntents(campaign, settings, slot, member, nil, private, 2)
	if len(intents) != 1 {
		t.Fatalf("intents = %+v", intents)
	}
	intent := intents[0]
	if intent.Kind != notificationKindAttendance || intent.RouteScope != notificationRouteCampaign ||
		intent.GuildID != "111111111111111111" || intent.ChannelID != "222222222222222222" ||
		intent.GMID != "gm-1" || intent.SlotID != "slot-1" || intent.CastMemberID != "cast-1" ||
		intent.Status != "out" {
		t.Fatalf("intent snapshot = %+v", intent)
	}
	encoded, err := json.Marshal(intents)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "medical") || strings.Contains(string(encoded), "secret") {
		t.Fatalf("private reason persisted in intent: %s", encoded)
	}
	repeat := buildAttendanceNotificationIntents(campaign, settings, slot, member, nil, private, 2)
	if repeat[0].IdempotencyID != intent.IdempotencyID {
		t.Fatalf("idempotency id changed: %q != %q", repeat[0].IdempotencyID, intent.IdempotencyID)
	}
	later := buildAttendanceNotificationIntents(campaign, settings, slot, member, nil, private, 3)
	if later[0].IdempotencyID == intent.IdempotencyID {
		t.Fatal("idempotency id ignored campaign revision")
	}

	shared := attendanceRow{
		status:       "out",
		sharedReason: sql.NullString{String: "family secret", Valid: true},
		reasonShared: true,
	}
	redactions := buildAttendanceNotificationIntents(campaign, settings, slot, member, &shared, private, 4)
	if len(redactions) != 1 || redactions[0].Kind != notificationKindAttendanceRedaction {
		t.Fatalf("redaction intents = %+v", redactions)
	}
	encoded, err = json.Marshal(redactions)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "family") || strings.Contains(string(encoded), "medical") {
		t.Fatalf("redaction leaked reason bytes: %s", encoded)
	}
	if got := buildAttendanceNotificationIntents(campaign, scheduleSettings{Mode: "off"}, slot, member, nil, private, 5); got != nil {
		t.Fatalf("unrouted intent = %+v", got)
	}
}

func TestPlanNotificationsUpcomingDueAndRouteScope(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	number := 2
	slots := []CalendarSlot{
		{ID: "too-far", Date: "2026-01-11", Start: now.Add(25 * time.Hour)},
		{ID: "due-24h", Date: "2026-01-11", Start: now.Add(24 * time.Hour)},
		{ID: "catchup-24h", Date: "2026-01-11", Start: now.Add(23 * time.Hour)},
		{ID: "missed-24h", Date: "2026-01-11", Start: now.Add(21*time.Hour + 59*time.Minute)},
		{ID: "due-1h", Date: "2026-01-10", Start: now.Add(time.Hour), Number: &number},
		{ID: "catchup-1h", Date: "2026-01-10", Start: now.Add(50 * time.Minute)},
		{ID: "missed-1h", Date: "2026-01-10", Start: now.Add(30 * time.Minute)},
		{ID: "started-now", Date: "2026-01-10", Start: now},
		{ID: "past", Date: "2026-01-10", Start: now.Add(-time.Hour)},
		{ID: "skipped", Date: "2026-01-10", Start: now.Add(50 * time.Minute), Skipped: true},
		{ID: "cancelled", Date: "2026-01-10", Start: now.Add(50 * time.Minute), Cancelled: true},
	}
	input := notificationPlanInput{
		Campaigns: []notificationPlanCampaign{{
			ID:                  "campaign-1",
			Status:              "active",
			GMID:                "  gm-1  ",
			GuildID:             " 111111111111111111 ",
			SchedulingChannelID: " 222222222222222222 ",
			Slots:               slots,
		}},
		GlobalRoutes: []notificationRoute{
			{GuildID: " 111111111111111111 ", ChannelID: " 333333333333333333 ", Timezone: "UTC", Hour: 9},
			{GuildID: " 111111111111111111 ", ChannelID: " 222222222222222222 ", Timezone: "UTC", Hour: 9},
			{GuildID: " 555555555555555555 ", ChannelID: " 666666666666666666 ", Timezone: "UTC", Hour: 9},
		},
	}
	plan, err := PlanNotifications(now, input)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	counts := make(map[string]int)
	for _, entry := range plan.Upcoming {
		switch entry.SlotID {
		case "due-24h", "catchup-24h":
			if entry.Kind != notificationKindUpcoming24h {
				t.Fatalf("24h slot got kind %q: %+v", entry.Kind, entry)
			}
		case "due-1h", "catchup-1h":
			if entry.Kind != notificationKindUpcoming1h {
				t.Fatalf("1h slot got kind %q: %+v", entry.Kind, entry)
			}
		default:
			t.Fatalf("unexpected slot in due plan: %+v", entry)
		}
		key := entry.SlotID + ":" + entry.Kind + ":" + entry.RouteScope
		counts[key]++
		if seen[entry.IdempotencyID] {
			t.Fatalf("duplicate idempotency id %q", entry.IdempotencyID)
		}
		seen[entry.IdempotencyID] = true
		if entry.GMID != "gm-1" {
			t.Fatalf("normalized gm snapshot = %q", entry.GMID)
		}
		if entry.GuildID != "111111111111111111" && entry.GuildID != "333333333333333333" {
			t.Fatalf("route crossed guild: %+v", entry)
		}
		if entry.RouteScope == notificationRouteCampaign {
			if entry.GuildID != "111111111111111111" || entry.ChannelID != "222222222222222222" {
				t.Fatalf("campaign route = %+v", entry)
			}
		} else if entry.RouteScope == notificationRouteGlobal {
			if entry.GuildID != "111111111111111111" || entry.ChannelID != "333333333333333333" {
				t.Fatalf("global route = %+v", entry)
			}
		} else {
			t.Fatalf("route scope = %q", entry.RouteScope)
		}
	}
	for _, key := range []string{
		"due-24h:upcoming_24h:campaign",
		"due-24h:upcoming_24h:global",
		"catchup-24h:upcoming_24h:campaign",
		"catchup-24h:upcoming_24h:global",
		"due-1h:upcoming_1h:campaign",
		"due-1h:upcoming_1h:global",
		"catchup-1h:upcoming_1h:campaign",
		"catchup-1h:upcoming_1h:global",
	} {
		if counts[key] != 1 {
			t.Fatalf("count %s = %d, all = %v", key, counts[key], counts)
		}
	}
	if len(plan.Upcoming) != 8 {
		t.Fatalf("upcoming count = %d: %+v", len(plan.Upcoming), plan.Upcoming)
	}
	again, err := PlanNotifications(now, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Upcoming) != len(plan.Upcoming) {
		t.Fatalf("unstable upcoming length: %d != %d", len(again.Upcoming), len(plan.Upcoming))
	}
	for i := range plan.Upcoming {
		if plan.Upcoming[i].IdempotencyID != again.Upcoming[i].IdempotencyID {
			t.Fatal("upcoming idempotency id not stable")
		}
	}
}

func TestPlanNotificationsIDsStableAcrossRenderedContent(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	number := 2
	slot := CalendarSlot{ID: "slot-1", Date: "2026-01-10", Start: now.Add(50 * time.Minute), Number: &number}
	input := notificationPlanInput{
		Campaigns: []notificationPlanCampaign{{
			ID: "campaign-1", Name: "First Name", Status: "active",
			GuildID: "111111111111111111", SchedulingChannelID: "222222222222222222",
			Slots: []CalendarSlot{slot},
		}},
	}
	first, err := PlanNotifications(now, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Upcoming) != 1 {
		t.Fatalf("upcoming = %+v", first.Upcoming)
	}
	input.Campaigns[0].Name = "Changed Name"
	changed, err := PlanNotifications(now, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed.Upcoming) != 1 || changed.Upcoming[0].IdempotencyID != first.Upcoming[0].IdempotencyID {
		t.Fatalf("changed campaign name changed id: %+v vs %+v", first.Upcoming[0], changed.Upcoming)
	}
	changedNumber := 3
	slot.Number = &changedNumber
	input.Campaigns[0].Name = "First Name"
	input.Campaigns[0].Slots = []CalendarSlot{slot}
	renumbered, err := PlanNotifications(now, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(renumbered.Upcoming) != 1 || renumbered.Upcoming[0].IdempotencyID != first.Upcoming[0].IdempotencyID {
		t.Fatalf("changed session number changed id: %+v vs %+v", first.Upcoming[0], renumbered.Upcoming)
	}

	route := notificationRoute{GuildID: "111111111111111111", ChannelID: "222222222222222222", Timezone: "UTC", Hour: 9}
	windowStart := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	windowEnd := time.Date(2026, 1, 12, 9, 0, 0, 0, time.UTC)
	if weeklyDigestNotificationID(route, windowStart, windowEnd) != weeklyDigestNotificationID(route, windowStart, windowEnd) {
		t.Fatal("weekly digest id not stable")
	}
}

func TestPlanWeeklyDigestMondayLocalHourWindow(t *testing.T) {
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	// Monday 2026-01-05 10:00 CST, inside the 09:00 local due time's 2h catchup.
	now := time.Date(2026, 1, 5, 16, 0, 0, 0, time.UTC)
	windowStart := time.Date(2026, 1, 5, 9, 0, 0, 0, loc)
	windowEnd := time.Date(2026, 1, 12, 9, 0, 0, 0, loc)
	one, two := 1, 2
	slots := []CalendarSlot{
		{ID: "before", Date: "2026-01-05", Start: windowStart.Add(-time.Minute)},
		{ID: "start", Date: "2026-01-05", Start: windowStart, Number: &one},
		{ID: "set", Date: "2026-01-06", Start: time.Date(2026, 1, 6, 19, 0, 0, 0, loc), Number: &two},
		{ID: "skip", Date: "2026-01-07", Start: time.Date(2026, 1, 7, 19, 0, 0, 0, loc), Skipped: true},
		{ID: "cancel", Date: "2026-01-08", Start: time.Date(2026, 1, 8, 19, 0, 0, 0, loc), Cancelled: true},
		{ID: "end", Date: "2026-01-12", Start: windowEnd, Number: &two},
	}
	input := notificationPlanInput{
		Campaigns: []notificationPlanCampaign{{
			ID:                  "campaign-1",
			Status:              "active",
			GMID:                "gm-1",
			GuildID:             "111111111111111111",
			SchedulingChannelID: "222222222222222222",
			DigestGuildID:       "555555555555555555",
			DigestChannelID:     "666666666666666666",
			DigestTimezone:      "UTC",
			Slots:               slots,
		}},
		GlobalRoutes: []notificationRoute{
			{GuildID: "111111111111111111", ChannelID: "333333333333333333", Timezone: "America/Chicago", Hour: 9},
			{GuildID: "111111111111111111", ChannelID: "222222222222222222", Timezone: "America/Chicago", Hour: 9},
			{GuildID: "555555555555555555", ChannelID: "666666666666666666", Timezone: "America/Chicago", Hour: 9},
		},
	}
	plan, err := PlanNotifications(now, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Digests) != 1 {
		t.Fatalf("digests = %+v", plan.Digests)
	}
	digest := plan.Digests[0]
	if digest.WindowStart != "2026-01-05" || digest.WindowEnd != "2026-01-12" ||
		digest.Timezone != "America/Chicago" {
		t.Fatalf("digest window = %+v", digest)
	}
	if digest.RouteScope != notificationRouteGlobal ||
		digest.GuildID != "111111111111111111" || digest.ChannelID != "333333333333333333" {
		t.Fatalf("digest route = %+v", digest)
	}
	if len(digest.Sets) != 2 || digest.Sets[0].SlotID != "start" || digest.Sets[1].SlotID != "set" {
		t.Fatalf("digest sets = %+v", digest.Sets)
	}
	if len(digest.Skips) != 0 {
		t.Fatalf("digest kept skipped slots = %+v", digest.Skips)
	}
	encoded, err := json.Marshal(plan.Digests)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), `"slotId":"skip"`) || strings.Contains(string(encoded), `"slotId":"cancel"`) ||
		strings.Contains(string(encoded), `"slotId":"before"`) || strings.Contains(string(encoded), `"slotId":"end"`) {
		t.Fatalf("digest contains non-playable slot: %s", encoded)
	}
	if strings.Contains(string(encoded), "reason") || strings.Contains(string(encoded), "private") ||
		strings.Contains(string(encoded), "notes") || strings.Contains(string(encoded), "medical") ||
		strings.Contains(string(encoded), "secret") {
		t.Fatalf("digest contains private context: %s", encoded)
	}

	// Monday afternoon is past the 2h catchup cutoff.
	afternoon := time.Date(2026, 1, 5, 21, 0, 0, 0, time.UTC) // 15:00 CST
	cutoff, err := PlanNotifications(afternoon, input)
	if err != nil {
		t.Fatal(err)
	}
	if len(cutoff.Digests) != 0 {
		t.Fatalf("afternoon digest = %+v", cutoff.Digests)
	}
	// Missed digest with only skipped/cancelled/earlier sessions stays absent.
	ignored := notificationPlanInput{
		Campaigns: []notificationPlanCampaign{{
			ID:                  "campaign-1",
			Status:              "active",
			GuildID:             "111111111111111111",
			SchedulingChannelID: "222222222222222222",
			Slots: []CalendarSlot{
				{ID: "earlier", Start: windowStart.Add(-time.Hour)},
				{ID: "skip", Start: windowStart.Add(time.Hour), Skipped: true},
				{ID: "cancel", Start: windowStart.Add(2 * time.Hour), Cancelled: true},
			},
		}},
		GlobalRoutes: []notificationRoute{{GuildID: "111111111111111111", ChannelID: "333333333333333333", Timezone: "America/Chicago", Hour: 9}},
	}
	ignoredPlan, err := PlanNotifications(now, ignored)
	if err != nil {
		t.Fatal(err)
	}
	if len(ignoredPlan.Digests) != 0 {
		t.Fatalf("ignored digest = %+v", ignoredPlan.Digests)
	}
}

func TestPlanWeeklyDigestUsesLocalDSTWeekBoundary(t *testing.T) {
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	// Monday 2026-03-02 10:00 CST, window ends Monday 2026-03-09 09:00 CDT.
	now := time.Date(2026, 3, 2, 16, 0, 0, 0, time.UTC)
	windowStart := time.Date(2026, 3, 2, 9, 0, 0, 0, loc)
	windowEnd := time.Date(2026, 3, 9, 9, 0, 0, 0, loc)
	slots := []CalendarSlot{
		{ID: "start", Date: "2026-03-02", Start: windowStart},
		{ID: "before-end", Date: "2026-03-09", Start: windowEnd.Add(-time.Minute)},
		{ID: "end", Date: "2026-03-09", Start: windowEnd},
	}
	plan, err := PlanNotifications(now, notificationPlanInput{
		Campaigns: []notificationPlanCampaign{{
			ID:                  "campaign-1",
			Status:              "active",
			GuildID:             "111111111111111111",
			SchedulingChannelID: "222222222222222222",
			Slots:               slots,
		}},
		GlobalRoutes: []notificationRoute{{
			GuildID:   "111111111111111111",
			ChannelID: "333333333333333333",
			Timezone:  "America/Chicago",
			Hour:      9,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Digests) != 1 {
		t.Fatalf("DST digest = %+v", plan.Digests)
	}
	digest := plan.Digests[0]
	if len(digest.Sets) != 2 || digest.Sets[0].SlotID != "start" || digest.Sets[1].SlotID != "before-end" {
		t.Fatalf("DST sets = %+v", digest.Sets)
	}
	if digest.WindowStart != "2026-03-02" || digest.WindowEnd != "2026-03-09" {
		t.Fatalf("DST window = %+v", digest)
	}
}
