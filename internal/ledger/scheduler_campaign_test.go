// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestHostedCastRosterReadiness(t *testing.T) {
	if !hostedCastRosterReady(2, 1, 1, 0, true) {
		t.Fatal("valid roster rejected")
	}
	for _, tc := range []struct {
		name                                 string
		active, gmSeats, players, invalidIDs int
		gmAligned                            bool
	}{
		{"empty", 0, 0, 0, 0, false},
		{"missing GM", 1, 0, 1, 0, false},
		{"missing player", 1, 1, 0, 0, true},
		{"non-numeric Discord ID", 2, 1, 1, 1, true},
		{"unaligned GM", 2, 1, 1, 0, false},
	} {
		if hostedCastRosterReady(tc.active, tc.gmSeats, tc.players, tc.invalidIDs, tc.gmAligned) {
			t.Fatalf("%s roster accepted", tc.name)
		}
	}
	if !editorialCastNumericID("123456789012345678") || editorialCastNumericID("player-1") ||
		editorialCastNumericID("") {
		t.Fatal("cast numeric ID helper mismatch with editorial queue")
	}
}

func TestPublicScheduleViewOmitsPrivateSettings(t *testing.T) {
	campaign := scheduleCampaign{
		ID: "campaign-public", Name: "Public", ShortName: "Pub", System: "Synthetic",
		Status: "active", Revision: 3,
	}
	raw, err := json.Marshal(campaign)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{
		"settings", "guildId", "schedulingChannelId", "notesChannelId",
		"recordingChannelId", "documentFolder", "calendarId", "fixedTeaser",
	} {
		if strings.Contains(string(raw), `"`+private+`"`) {
			t.Fatalf("public campaign view exposed %s: %s", private, raw)
		}
	}
}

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

func TestScheduleRolePolicy(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	admin := sessionInfo{mode: "normal", operator: true, liveGrant: true, real: "super", effective: "super"}
	gm := sessionInfo{mode: "normal", real: "gm", effective: "gm"}
	acting := sessionInfo{mode: "acting", liveGrant: true, real: "super", effective: "gm"}
	player := sessionInfo{mode: "player", liveGrant: true, real: "gm", effective: "gm"}
	stale := sessionInfo{mode: "normal", operator: true, real: "super", effective: "super"}
	revoked := sessionInfo{mode: "normal", real: "super", effective: "super"}
	campaign := scheduleCampaign{GMID: "gm"}
	upcoming := CalendarSlot{ID: "future", Start: now.Add(time.Hour)}
	past := CalendarSlot{ID: "past", Start: now.Add(-time.Hour)}
	title := "Title"
	contentPatch := scheduleContentInput{Title: &title}

	for _, tc := range []struct {
		name  string
		actor sessionInfo
		want  bool
	}{
		{"normal granted", admin, true},
		{"assigned GM", gm, false},
		{"player", player, false},
		{"act as GM", acting, false},
		{"revoked", revoked, false},
		{"stale grant", stale, false},
	} {
		if got := isScheduleAdmin(tc.actor); got != tc.want {
			t.Fatalf("%s: isScheduleAdmin() = %v, want %v", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name  string
		actor sessionInfo
		want  bool
	}{
		{"assigned GM", gm, true},
		{"act as GM", acting, true},
		{"super admin not GM", admin, false},
		{"player", player, false},
		{"stale grant", stale, false},
	} {
		if got := scheduleIsGM(tc.actor, campaign); got != tc.want {
			t.Fatalf("%s: scheduleIsGM() = %v, want %v", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct {
		name  string
		actor sessionInfo
		slot  CalendarSlot
		want  bool
	}{
		{"admin past", admin, past, true},
		{"GM upcoming", gm, upcoming, true},
		{"GM past", gm, past, false},
		{"acting GM upcoming", acting, upcoming, true},
		{"acting GM past", acting, past, false},
		{"player upcoming", player, upcoming, false},
	} {
		if got := scheduleSlotMutationAllowed(tc.actor, campaign, tc.slot, now); got != tc.want {
			t.Fatalf("%s: scheduleSlotMutationAllowed() = %v, want %v", tc.name, got, tc.want)
		}
	}
	if !scheduleContentMutationAllowed(gm, scheduleContentInput{}) {
		t.Fatal("GM empty content patch denied")
	}
	if scheduleContentMutationAllowed(gm, contentPatch) {
		t.Fatal("GM content metadata patch allowed")
	}
	if scheduleContentMutationAllowed(acting, contentPatch) {
		t.Fatal("acting GM content metadata patch allowed")
	}
	if !scheduleContentMutationAllowed(admin, contentPatch) {
		t.Fatal("admin content metadata patch denied")
	}
	if !discordManageIsModerator(admin, campaign) || !discordManageIsModerator(gm, campaign) ||
		!discordManageIsModerator(acting, campaign) {
		t.Fatal("admin or assigned GM denied Discord management")
	}
	if discordManageIsModerator(player, campaign) || discordManageIsModerator(stale, campaign) ||
		discordManageIsModerator(revoked, campaign) {
		t.Fatal("non-moderator allowed Discord management")
	}
	if discordManageSlotActionAllowed(player, campaign, upcoming, discordManagePanel, now) ||
		discordManageSlotActionAllowed(stale, campaign, upcoming, discordManagePanel, now) {
		t.Fatal("non-moderator Discord panel action allowed")
	}
	if discordManageSlotActionAllowed(gm, campaign, past, discordManageConfirmRestore, now) {
		t.Fatal("GM past restore action allowed")
	}
	if !discordManageSlotActionAllowed(admin, campaign, past, discordManageConfirmRestore, now) {
		t.Fatal("admin past restore action denied")
	}
	if view := meView(admin); view["liveGrant"] != true || view["operator"] != true {
		t.Fatalf("admin /api/me view = %#v", view)
	}
}
