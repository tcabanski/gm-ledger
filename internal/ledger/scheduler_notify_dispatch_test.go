// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import "testing"

func TestValidateNotificationRoute(t *testing.T) {
	route := notificationRoute{
		GuildID:   " 111111111111111111 ",
		ChannelID: "222222222222222222",
		Timezone:  "America/Chicago",
		Hour:      9,
	}
	if err := validateNotificationRoute(&route); err != nil {
		t.Fatalf("valid route rejected: %v", err)
	}
	if route.GuildID != "111111111111111111" || route.Timezone != "America/Chicago" {
		t.Fatalf("route not normalized: %+v", route)
	}
	for _, bad := range []notificationRoute{
		{GuildID: "short", ChannelID: "222222222222222222", Timezone: "UTC"},
		{GuildID: "111111111111111111", ChannelID: "not-a-channel", Timezone: "UTC"},
		{GuildID: "111111111111111111", ChannelID: "222222222222222222", Timezone: ""},
		{GuildID: "111111111111111111", ChannelID: "222222222222222222", Timezone: "Not/AZone"},
		{GuildID: "111111111111111111", ChannelID: "222222222222222222", Timezone: "UTC", Hour: 24},
	} {
		if err := validateNotificationRoute(&bad); err == nil {
			t.Fatalf("invalid route accepted: %+v", bad)
		}
	}
}

func TestNotificationRouteInputAliases(t *testing.T) {
	zone, other := "UTC", "America/New_York"
	if _, ok := optionalNotificationString(&zone, &other); ok {
		t.Fatal("conflicting timezone aliases accepted")
	}
	if got, ok := optionalNotificationString(nil, &zone); !ok || got != "UTC" {
		t.Fatalf("zone alias = %q, %v", got, ok)
	}
	one, nine := 1, 9
	if _, ok := optionalNotificationInt(&one, &nine); ok {
		t.Fatal("conflicting hour aliases accepted")
	}
	if got, ok := optionalNotificationInt(nil, &nine); !ok || got != 9 {
		t.Fatalf("monday hour alias = %d, %v", got, ok)
	}
}
