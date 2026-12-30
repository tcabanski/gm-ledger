// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import "testing"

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
