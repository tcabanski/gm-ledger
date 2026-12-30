// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustMarshal(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	return data
}

func entity(m map[string]any, key string, index int) map[string]any {
	arr, ok := m[key].([]any)
	if !ok || index < 0 || index >= len(arr) {
		panic("fixture entity missing: " + key)
	}
	item, ok := arr[index].(map[string]any)
	if !ok {
		panic("fixture entity is not an object: " + key)
	}
	return item
}

func cloneMap(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for key, value := range src {
		out[key] = value
	}
	return out
}

func addSecondCampaign(m map[string]any, id, folder string, tweak func(map[string]any)) {
	base := entity(m, "campaigns", 0)
	second := cloneMap(base)
	second["id"] = id
	settings := cloneMap(base["settings"].(map[string]any))
	settings["obsidianFolder"] = folder
	if tweak != nil {
		tweak(settings)
	}
	second["settings"] = settings
	m["campaigns"] = append(m["campaigns"].([]any), second)
}

func validFixture() map[string]any {
	return map[string]any{
		"schemaVersion": 1,
		"source": map[string]any{
			"name":    "gm-scheduler",
			"version": expectedPin,
			"pin":     expectedPin,
		},
		"environment": "synthetic-importer",
		"campaigns": []any{
			map[string]any{
				"id":          "camp-1",
				"name":        "Lanterns",
				"shortName":   "Lanterns",
				"system":      "Example System",
				"description": "Synthetic campaign",
				"status":      "active",
				"statusAt":    "2026-01-01T12:00:00+02:00",
				"startNumber": 1,
				"gmId":        "90000000000000001",
				"revision":    3,
				"settings": map[string]any{
					"mode":                "full",
					"updateNextTitle":     true,
					"updateNextTeaser":    false,
					"foundryPosting":      true,
					"prepDelivery":        true,
					"notesDelivery":       true,
					"titlePrefix":         " [L] ",
					"fixedTeaser":         " Fixed teaser ",
					"obsidianFolder":      "LanternsFolder",
					"foundryWorld":        "  lantern-world  ",
					"guildId":             "10000000000000001",
					"schedulingChannelId": "20000000000000001",
					"notesChannelId":      "30000000000000001",
					"recordingChannelId":  "40000000000000001",
				},
			},
		},
		"castMembers": []any{
			map[string]any{
				"id":          "cast-gm",
				"campaignId":  "camp-1",
				"character":   "GM",
				"discordId":   "90000000000000001",
				"discordName": "Game Master",
				"realName":    "Game Master",
				"is_gm":       true,
				"companions":  []any{},
				"retired":     false,
			},
			map[string]any{
				"id":          "cast-player",
				"campaignId":  "camp-1",
				"character":   "Aria",
				"discordId":   "80000000000000001",
				"discordName": "AriaPlayer",
				"realName":    "Player One",
				"isGm":        false,
				"companions":  []any{"Fox"},
				"retired":     false,
				"retiredAt":   nil,
			},
			map[string]any{
				"id":          "cast-retired",
				"campaignId":  "camp-1",
				"character":   "Old Hero",
				"discordId":   "80000000000000002",
				"discordName": "OldPlayer",
				"realName":    nil,
				"is_gm":       false,
				"companions":  []any{},
				"retired":     true,
				"retiredAt":   "2025-12-01T00:00:00Z",
			},
		},
		"rules": []any{
			map[string]any{
				"id":              "rule-1",
				"campaignId":      "camp-1",
				"effectiveDate":   "2026-01-01",
				"firstDate":       "2026-01-11",
				"localTime":       "18:00",
				"timezone":        "UTC",
				"honorsDst":       true,
				"durationMinutes": 240,
				"pattern":         "weekly",
			},
		},
		"slots": []any{
			map[string]any{
				"id":              "slot-0",
				"campaignId":      "camp-1",
				"date":            "2026-01-04",
				"startAt":         "2026-01-04T18:00:00Z",
				"durationMinutes": 180,
				"timezone":        "UTC",
				"number":          0,
				"sessionZero":     true,
				"locked":          true,
			},
			map[string]any{
				"id":                      "slot-1",
				"campaignId":              "camp-1",
				"date":                    "2026-01-11",
				"start":                   "2026-01-11T18:00:00Z",
				"duration":                240,
				"timezone":                "UTC",
				"number":                  1,
				"locked":                  true,
				"manual":                  false,
				"timeOverride":            "18:00",
				"durationOverrideMinutes": 240,
				"processing": map[string]any{
					"attempt":        1,
					"status":         "succeeded",
					"result":         map[string]any{"notes": "ok"},
					"progress":       map[string]any{"percent": 100},
					"startedAt":      "2026-01-11T18:00:00Z",
					"completedAt":    "2026-01-11T19:00:00Z",
					"retryRequested": true,
					"retryRequests":  []any{map[string]any{"at": "2026-01-11T19:05:00Z"}},
				},
			},
			map[string]any{
				"id":         "slot-skip",
				"campaignId": "camp-1",
				"date":       "2026-01-18",
				"start":      "2026-01-18T18:00:00Z",
				"duration":   240,
				"timezone":   "UTC",
				"number":     nil,
				"skipped":    true,
			},
			map[string]any{
				"id":         "slot-2",
				"campaignId": "camp-1",
				"date":       "2026-01-25",
				"start":      "2026-01-25T18:00:00Z",
				"duration":   240,
				"timezone":   "UTC",
				"number":     2,
			},
			map[string]any{
				"id":         "slot-cancel",
				"campaignId": "camp-1",
				"date":       "2026-02-01",
				"start":      "2026-02-01T18:00:00Z",
				"duration":   240,
				"timezone":   "UTC",
				"number":     nil,
				"cancelled":  true,
			},
		},
		"contents": []any{
			map[string]any{
				"id":           "content-0",
				"campaignId":   "camp-1",
				"number":       0,
				"title":        "Session Zero",
				"teaser":       "Intro",
				"titleManual":  true,
				"teaserManual": false,
			},
			map[string]any{
				"id":           "content-1",
				"campaignId":   "camp-1",
				"number":       1,
				"title":        "First Light",
				"teaser":       nil,
				"titleManual":  false,
				"teaserManual": true,
			},
		},
		"absences": []any{
			map[string]any{
				"id":             "absence-1",
				"campaignId":     "camp-1",
				"slotId":         "slot-1",
				"castMemberId":   "cast-player",
				"status":         "out",
				"reason":         "Ill",
				"shared":         true,
				"reasonAuthorId": "cast-player",
				"updatedBy":      "cast-gm",
				"updatedAt":      "2026-01-10T12:00:00Z",
				"notes":          "line one\nline two",
			},
			map[string]any{
				"id":            "absence-2",
				"campaignId":    "camp-1",
				"slotId":        "slot-2",
				"castMemberId":  "cast-player",
				"status":        "in",
				"privateReason": "Busy",
				"shared":        false,
				"updatedAt":     "2026-01-24T12:00:00Z",
			},
		},
		"discordReceipts": []any{
			map[string]any{
				"id":             "receipt-v",
				"campaignId":     "camp-1",
				"slotId":         "slot-1",
				"kind":           "attendance",
				"state":          "verified",
				"channelId":      "30000000000000001",
				"messageId":      "message-1",
				"idempotencyKey": "attendance-1",
				"payloadDigest":  "digest-1",
				"edition":        1,
				"createdAt":      "2026-01-10T12:00:00Z",
				"updatedAt":      "2026-01-10T12:00:01Z",
				"confirmedAt":    "2026-01-10T12:00:01Z",
			},
			map[string]any{
				"id":             "receipt-s",
				"campaignId":     "camp-1",
				"slotId":         "slot-1",
				"kind":           "attendance",
				"state":          "sending",
				"channelId":      "30000000000000001",
				"idempotencyKey": "attendance-2",
				"createdAt":      "2026-01-10T12:00:00Z",
				"updatedAt":      "2026-01-10T12:00:00Z",
			},
			map[string]any{
				"id":         "receipt-u",
				"campaignId": "camp-1",
				"slotId":     "slot-1",
				"kind":       "attendance",
				"state":      "uncertain",
				"createdAt":  "2026-01-10T12:00:00Z",
				"updatedAt":  "2026-01-10T12:00:00Z",
			},
		},
		"notesPublications": []any{
			map[string]any{
				"id":             "publication-1",
				"campaignId":     "camp-1",
				"slotId":         "slot-1",
				"kind":           "notes",
				"state":          "verified",
				"channelId":      "30000000000000001",
				"messageId":      "notes-message-1",
				"idempotencyKey": "notes-1",
				"createdAt":      "2026-01-12T12:00:00Z",
				"publishedAt":    "2026-01-12T12:00:01Z",
			},
		},
		"discordJobs": []any{
			map[string]any{
				"id":             "legacy-job-1",
				"campaignId":     "camp-1",
				"slotId":         "slot-2",
				"kind":           "discord",
				"status":         "queued",
				"attempts":       2,
				"idempotencyKey": "legacy-key-1",
				"payload":        map[string]any{"content": "historical"},
				"createdAt":      "2026-01-20T12:00:00Z",
				"updatedAt":      "2026-01-20T12:05:00Z",
				"nextAttemptAt":  "2026-01-21T12:00:00Z",
			},
		},
		"processingFacts": []any{
			map[string]any{
				"id":               "processing-1",
				"campaignId":       "camp-1",
				"slotId":           "slot-2",
				"attempt":          1,
				"status":           "failed",
				"errors":           []any{"timeout"},
				"startedAt":        "2026-01-25T18:00:00Z",
				"completedAt":      "2026-01-25T18:01:00Z",
				"retryRequested":   true,
				"retryRequests":    []any{},
				"retryRequestedAt": "2026-01-25T18:02:00Z",
				"retryRequestedBy": "cast-gm",
			},
		},
	}
}

func TestNormalizeValidExport(t *testing.T) {
	data := mustMarshal(t, validFixture())
	report, err := normalizeExport(data, "synthetic-importer")
	if err != nil {
		t.Fatalf("normalizeExport: %v", err)
	}
	if !report.DryRun || report.Mode != "dry-run" || report.DatabaseConnected || report.Imported {
		t.Fatalf("unexpected dry-run flags: %+v", report)
	}
	if report.Source.SchemaVersion != expectedSchema || report.Source.Version != expectedPin ||
		report.Source.Pin != expectedPin || report.Source.Environment != "synthetic-importer" {
		t.Fatalf("unexpected source: %+v", report.Source)
	}
	if report.ConverterVersion != converterVersion || len(report.Limits) == 0 {
		t.Fatalf("missing converter metadata or limits")
	}
	counts := report.Counts
	if counts.Campaigns != 1 || counts.CastMembers != 3 || counts.Rules != 1 ||
		counts.Slots != 5 || counts.Contents != 2 || counts.Absences != 2 ||
		counts.DeliveryFacts != 4 || counts.VerifiedDeliveryFacts != 2 ||
		counts.SendingDeliveryFacts != 1 || counts.UncertainDeliveryFacts != 1 ||
		counts.ProcessingFacts != 2 || counts.NeverReplayedSends != 1 || counts.Holds != 1 {
		t.Fatalf("unexpected counts: %+v", counts)
	}
	if len(report.Manifest.CanonicalDigest) != 64 || report.Manifest.RowCounts != counts {
		t.Fatalf("unexpected manifest: %+v", report.Manifest)
	}
	campaign := report.Target.Campaigns[0]
	if campaign.Settings.DocumentFolder != "LanternsFolder" ||
		campaign.Settings.Mode != "full" || !campaign.Settings.PrepDelivery ||
		campaign.Settings.FoundryWorld != "lantern-world" ||
		campaign.Settings.TitlePrefix != "[L]" ||
		campaign.Settings.FixedTeaser != "Fixed teaser" ||
		campaign.StatusAt != "2026-01-01T10:00:00Z" {
		t.Fatalf("unexpected normalized campaign: %+v", campaign)
	}
	if len(report.Holds) != 1 || report.Holds[0].Code != "prepDelivery_unsupported" ||
		report.Holds[0].CampaignID != "camp-1" {
		t.Fatalf("unexpected holds: %+v", report.Holds)
	}
	orderedSlots := make([]string, 0, len(report.Target.Slots))
	for _, slot := range report.Target.Slots {
		orderedSlots = append(orderedSlots, slot.ID)
		if slot.ID == "slot-2" && !slot.Locked {
			t.Fatal("processing attempt did not lock slot-2")
		}
		if slot.ID == "slot-0" && (slot.Number == nil || *slot.Number != 0) {
			t.Fatal("session zero number not preserved")
		}
	}
	wantSlots := "slot-0,slot-1,slot-skip,slot-2,slot-cancel"
	if strings.Join(orderedSlots, ",") != wantSlots {
		t.Fatalf("slot order = %v, want %s", orderedSlots, wantSlots)
	}
	absences := map[string]outAbsence{}
	for _, absence := range report.Target.Absences {
		absences[absence.SlotID] = absence
	}
	shared := absences["slot-1"]
	if shared.SharedReason == nil || *shared.SharedReason != "Ill" || shared.PrivateReason != nil ||
		!shared.ReasonShared || shared.Notes == nil || !strings.Contains(*shared.Notes, "\n") {
		t.Fatalf("unexpected shared absence: %+v", shared)
	}
	private := absences["slot-2"]
	if private.PrivateReason == nil || *private.PrivateReason != "Busy" ||
		private.SharedReason != nil || private.ReasonShared {
		t.Fatalf("unexpected private absence: %+v", private)
	}
	if len(report.Historical.Delivery.Verified) != 2 ||
		len(report.Historical.Delivery.Sending) != 1 ||
		len(report.Historical.Delivery.Uncertain) != 1 ||
		len(report.Historical.Processing) != 2 {
		t.Fatalf("historical facts not separated: %+v", report.Historical)
	}
	if report.Historical.Processing[0].SlotID != "slot-1" ||
		report.Historical.Processing[1].SlotID != "slot-2" ||
		report.Historical.Processing[0].NewRetryGrant ||
		!report.Historical.Processing[0].Restricted {
		t.Fatalf("unexpected processing facts: %+v", report.Historical.Processing)
	}
	send := report.Historical.NeverReplayedSends[0]
	if send.Replay || send.Reason != "historical_send_not_replayed" || send.ID != "legacy-job-1" {
		t.Fatalf("legacy send was not quarantined: %+v", send)
	}
}

func TestNormalizeDeterministicAcrossInputOrder(t *testing.T) {
	a := mustMarshal(t, validFixture())
	m := validFixture()
	for _, key := range []string{
		"campaigns", "castMembers", "rules", "slots", "contents", "absences",
		"discordReceipts", "notesPublications", "discordJobs", "processingFacts",
	} {
		arr := m[key].([]any)
		for i, j := 0, len(arr)-1; i < j; i, j = i+1, j-1 {
			arr[i], arr[j] = arr[j], arr[i]
		}
	}
	b := mustMarshal(t, m)
	first, err := normalizeExport(a, "synthetic-importer")
	if err != nil {
		t.Fatalf("normalize original: %v", err)
	}
	second, err := normalizeExport(b, "synthetic-importer")
	if err != nil {
		t.Fatalf("normalize reordered: %v", err)
	}
	firstJSON, _ := json.Marshal(first)
	secondJSON, _ := json.Marshal(second)
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Fatalf("normalized output depends on input ordering")
	}
}

func TestNormalizeCleanupOnlyModeAndHold(t *testing.T) {
	m := validFixture()
	settings := entity(m, "campaigns", 0)["settings"].(map[string]any)
	settings["mode"] = "recording-cleanup-only"
	settings["prepDelivery"] = false
	report, err := normalizeExport(mustMarshal(t, m), "synthetic-importer")
	if err != nil {
		t.Fatalf("normalizeExport: %v", err)
	}
	if report.Target.Campaigns[0].Settings.Mode != "recording-cleanup-only" {
		t.Fatalf("cleanup mode changed: %+v", report.Target.Campaigns[0].Settings)
	}
	if len(report.Holds) != 1 || report.Holds[0].Code != "recording_cleanup_only_disabled" {
		t.Fatalf("unexpected cleanup hold: %+v", report.Holds)
	}
}

func TestNormalizeRequiresSyntheticLedgerEnv(t *testing.T) {
	data := mustMarshal(t, validFixture())
	for _, env := range []string{"", "production", "synthetic-BAD"} {
		if _, err := normalizeExport(data, env); err == nil || !strings.Contains(err.Error(), "LEDGER_ENV") {
			t.Fatalf("LEDGER_ENV %q: error = %v", env, err)
		}
	}
}

func TestNormalizeRejectsMalformedJSON(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"invalid", []byte(`not-json`), "invalid JSON"},
		{"trailing", []byte(`{}{}`), "trailing token"},
		{"duplicate key", []byte(`{"schemaVersion":1,"schemaVersion":1}`), "duplicate JSON key"},
		{"invalid utf8", []byte{'{', '"', 'a', '"', ':', '"', 0xff, '"', '}'}, "invalid UTF-8"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := normalizeExport(tc.data, "synthetic-importer"); err == nil ||
				!strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestNormalizeRejectsDriftAndMalformedData(t *testing.T) {
	campaign := func(m map[string]any) map[string]any { return entity(m, "campaigns", 0) }
	settings := func(m map[string]any) map[string]any {
		return campaign(m)["settings"].(map[string]any)
	}
	rule := func(m map[string]any) map[string]any { return entity(m, "rules", 0) }
	slot := func(m map[string]any, i int) map[string]any { return entity(m, "slots", i) }
	absence := func(m map[string]any) map[string]any { return entity(m, "absences", 0) }
	appendEntity := func(m map[string]any, key string, item map[string]any) {
		m[key] = append(m[key].([]any), item)
	}
	cases := []struct {
		name   string
		mutate func(map[string]any)
		env    string
		want   string
	}{
		{"unknown root field", func(m map[string]any) { m["extraField"] = true }, "", "unknown field"},
		{"unknown setting", func(m map[string]any) { settings(m)["bogusSetting"] = true }, "", "unknown field"},
		{"unsupported schema", func(m map[string]any) { m["schemaVersion"] = 2 }, "", "unsupported schema version"},
		{"source version drift", func(m map[string]any) {
			m["source"].(map[string]any)["version"] = "deadbeef"
		}, "", "source.version"},
		{"source pin drift", func(m map[string]any) {
			m["source"].(map[string]any)["pin"] = "deadbeef"
		}, "", "source.pin"},
		{"non synthetic environment", func(m map[string]any) { m["environment"] = "production" }, "", "synthetic-<lowercase>"},
		{"ledger env mismatch", nil, "synthetic-other", "do not match synthetic environment"},
		{"duplicate campaign id", func(m map[string]any) {
			appendEntity(m, "campaigns", cloneMap(campaign(m)))
		}, "", "duplicate campaign id"},
		{"orphan cast campaign", func(m map[string]any) {
			entity(m, "castMembers", 0)["campaignId"] = "missing"
		}, "", "orphan cast member"},
		{"duplicate cast id", func(m map[string]any) {
			entity(m, "castMembers", 1)["id"] = "cast-gm"
		}, "", "duplicate cast id"},
		{"duplicate active character", func(m map[string]any) {
			entity(m, "castMembers", 1)["character"] = " gm "
		}, "", "duplicate active character"},
		{"duplicate active discord id", func(m map[string]any) {
			entity(m, "castMembers", 1)["discordId"] = "90000000000000001"
		}, "", "duplicate active Discord identity"},
		{"duplicate active discord name", func(m map[string]any) {
			entity(m, "castMembers", 0)["discordName"] = "ariaplayer"
		}, "", "duplicate active Discord name"},
		{"missing active gm seat", func(m map[string]any) {
			gm := entity(m, "castMembers", 0)
			gm["retired"] = true
			gm["retiredAt"] = "2025-01-01T00:00:00Z"
		}, "", "exactly one active GM cast seat"},
		{"two active gm seats", func(m map[string]any) {
			entity(m, "castMembers", 1)["isGm"] = true
		}, "", "exactly one active GM cast seat"},
		{"gm seat discord mismatch", func(m map[string]any) {
			entity(m, "castMembers", 0)["discordId"] = "90000000000000009"
		}, "", "GM cast seat must link discordId"},
		{"folder collision", func(m map[string]any) {
			addSecondCampaign(m, "camp-2", "LanternsFolder", nil)
		}, "", "folder binding collides"},
		{"scheduling route collision", func(m map[string]any) {
			addSecondCampaign(m, "camp-2", "OtherFolder", nil)
		}, "", "route collision on schedulingChannelId"},
		{"recording route collision", func(m map[string]any) {
			addSecondCampaign(m, "camp-2", "OtherFolder", func(s map[string]any) {
				s["schedulingChannelId"] = "50000000000000001"
			})
		}, "", "route collision on recordingChannelId"},
		{"world route collision", func(m map[string]any) {
			addSecondCampaign(m, "camp-2", "OtherFolder", func(s map[string]any) {
				s["schedulingChannelId"] = "50000000000000001"
				s["recordingChannelId"] = "60000000000000001"
				s["notesChannelId"] = "70000000000000001"
				s["foundryWorld"] = "LANTERN-WORLD"
			})
		}, "", "route collision on foundryWorld"},
		{"notes route collision", func(m map[string]any) {
			addSecondCampaign(m, "camp-2", "OtherFolder", func(s map[string]any) {
				s["schedulingChannelId"] = "50000000000000001"
				s["recordingChannelId"] = "60000000000000001"
				s["foundryWorld"] = "other-world"
			})
		}, "", "route collision on notesChannelId"},
		{"invalid discord route", func(m map[string]any) {
			settings(m)["schedulingChannelId"] = "123"
		}, "", "invalid Discord snowflake"},
		{"foundry posting without world", func(m map[string]any) {
			settings(m)["foundryWorld"] = ""
		}, "", "requires foundryWorld"},
		{"invalid document folder", func(m map[string]any) {
			settings(m)["obsidianFolder"] = "../evil"
		}, "", "invalid relative folder"},
		{"conflicting folder aliases", func(m map[string]any) {
			settings(m)["documentFolder"] = "OtherFolder"
		}, "", "conflicting alias fields"},
		{"invalid timestamp", func(m map[string]any) {
			campaign(m)["statusAt"] = "2026-01-01 12:00:00"
		}, "", "invalid timestamp"},
		{"invalid date", func(m map[string]any) {
			rule(m)["firstDate"] = "2026-02-30"
		}, "", "invalid date"},
		{"invalid timezone", func(m map[string]any) {
			rule(m)["timezone"] = "Mars/Olympus"
		}, "", "invalid IANA timezone"},
		{"invalid local time", func(m map[string]any) {
			rule(m)["localTime"] = "24:00"
		}, "", "invalid local time"},
		{"invalid pattern", func(m map[string]any) {
			rule(m)["pattern"] = "daily"
		}, "", "invalid pattern"},
		{"invalid monthly ordinal", func(m map[string]any) {
			rule(m)["pattern"] = "monthly"
			rule(m)["ordinal"] = 6
		}, "", "monthly pattern requires ordinal"},
		{"duration out of range", func(m map[string]any) {
			slot(m, 0)["durationMinutes"] = 0
		}, "", "out of range"},
		{"slot date mismatch", func(m map[string]any) {
			slot(m, 1)["date"] = "2026-01-12"
		}, "", "does not match start in timezone"},
		{"duplicate slot date", func(m map[string]any) {
			slot(m, 1)["date"] = "2026-01-04"
			slot(m, 1)["start"] = "2026-01-04T19:00:00Z"
			slot(m, 1)["timeOverride"] = "19:00"
		}, "", "duplicate slot date"},
		{"duplicate slot number", func(m map[string]any) {
			slot(m, 3)["number"] = 1
		}, "", "duplicate slot number"},
		{"skipped slot with number", func(m map[string]any) {
			slot(m, 2)["number"] = 9
		}, "", "skipped slot must not have a number"},
		{"unlocked slot numbering gap", func(m map[string]any) {
			m["processingFacts"] = []any{}
			slot(m, 3)["number"] = 5
		}, "", "not sequential"},
		{"slot number out of range", func(m map[string]any) {
			slot(m, 3)["number"] = 100001
		}, "", "out of range"},
		{"session zero nonzero number", func(m map[string]any) {
			slot(m, 0)["number"] = 7
		}, "", "session zero must have number 0"},
		{"session zero after regular slot", func(m map[string]any) {
			slot(m, 0)["date"] = "2026-01-15"
			slot(m, 0)["startAt"] = "2026-01-15T18:00:00Z"
		}, "", "session zero must precede regular sessions"},
		{"orphan rule campaign", func(m map[string]any) {
			rule(m)["campaignId"] = "missing"
		}, "", "orphan rule references unknown campaign"},
		{"duplicate rule effective date", func(m map[string]any) {
			duplicate := cloneMap(rule(m))
			delete(duplicate, "id")
			appendEntity(m, "rules", duplicate)
		}, "", "duplicate rule effective date"},
		{"orphan content campaign", func(m map[string]any) {
			entity(m, "contents", 0)["campaignId"] = "missing"
		}, "", "orphan content references unknown campaign"},
		{"duplicate content number", func(m map[string]any) {
			entity(m, "contents", 1)["number"] = 0
		}, "", "duplicate content number"},
		{"orphan absence slot", func(m map[string]any) {
			absence(m)["slotId"] = "missing-slot"
		}, "", "orphan attendance references unknown slot"},
		{"orphan absence cast", func(m map[string]any) {
			absence(m)["castMemberId"] = "missing-cast"
		}, "", "orphan attendance references unknown cast seat"},
		{"duplicate attendance key", func(m map[string]any) {
			duplicate := cloneMap(absence(m))
			delete(duplicate, "id")
			appendEntity(m, "absences", duplicate)
		}, "", "duplicate attendance key"},
		{"orphan receipt slot", func(m map[string]any) {
			entity(m, "discordReceipts", 0)["slotId"] = "missing-slot"
		}, "", "orphan delivery fact references unknown slot"},
		{"invalid receipt state", func(m map[string]any) {
			entity(m, "discordReceipts", 0)["state"] = "delivered"
		}, "", "must be verified, sending or uncertain"},
		{"duplicate receipt id", func(m map[string]any) {
			appendEntity(m, "discordReceipts", cloneMap(entity(m, "discordReceipts", 0)))
		}, "", "duplicate receipt id"},
		{"duplicate legacy send id", func(m map[string]any) {
			appendEntity(m, "discordJobs", cloneMap(entity(m, "discordJobs", 0)))
		}, "", "duplicate legacy send id"},
		{"duplicate processing attempt", func(m map[string]any) {
			duplicate := cloneMap(entity(m, "processingFacts", 0))
			delete(duplicate, "id")
			appendEntity(m, "processingFacts", duplicate)
		}, "", "duplicate processing fact for slot attempt"},
		{"processing cannot grant retry", func(m map[string]any) {
			entity(m, "processingFacts", 0)["newRetryGrant"] = true
		}, "", "unknown field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := validFixture()
			if tc.mutate != nil {
				tc.mutate(m)
			}
			env := tc.env
			if env == "" {
				env = "synthetic-importer"
			}
			_, err := normalizeExport(mustMarshal(t, m), env)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestRunDryRunWritesOnlyStdout(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "synthetic-export.json")
	if err := os.WriteFile(path, mustMarshal(t, validFixture()), 0o600); err != nil {
		t.Fatal(err)
	}
	getenv := func(key string) string {
		if key == "LEDGER_ENV" {
			return "synthetic-importer"
		}
		return ""
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"--dry-run", path}, getenv, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("code=%d stderr=%q", code, stderr.String())
	}
	var output map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
		t.Fatalf("stdout is not JSON: %v", err)
	}
	if output["dryRun"] != true || output["databaseConnected"] != false || output["imported"] != false {
		t.Fatalf("unexpected report flags: %v", output)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("dry-run created unexpected files: %v", entries)
	}
}

func TestNormalizeCompanionsRoundTrip(t *testing.T) {
	m := validFixture()
	entity(m, "castMembers", 1)["companions"] = []any{
		map[string]any{"type": "Familiar", "name": " Fox "},
		map[string]any{"type": "Animal Companion", "name": "Bear"},
		map[string]any{"type": "Eidolon", "name": "Echo"},
		map[string]any{"type": "Other", "name": "Owl"},
		" Mouse ",
	}
	report, err := normalizeExport(mustMarshal(t, m), "synthetic-importer")
	if err != nil {
		t.Fatalf("normalizeExport: %v", err)
	}
	var got []outCompanion
	for _, member := range report.Target.CastMembers {
		if member.ID == "cast-player" {
			got = member.Companions
		}
	}
	want := []outCompanion{
		{Type: "Familiar", Name: "Fox"},
		{Type: "Animal Companion", Name: "Bear"},
		{Type: "Eidolon", Name: "Echo"},
		{Type: "Other", Name: "Owl"},
		{Type: "Other", Name: "Mouse"},
	}
	if len(got) != len(want) {
		t.Fatalf("companions = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("companions[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestNormalizeRejectsInvalidCompanions(t *testing.T) {
	tooMany := make([]any, 0, 31)
	for i := 0; i < 31; i++ {
		tooMany = append(tooMany, "Fox")
	}
	cases := []struct {
		name       string
		companions []any
		want       string
	}{
		{"invalid enum", []any{map[string]any{"type": "Dragon", "name": "Fox"}}, "invalid companion type"},
		{"unknown field", []any{map[string]any{"type": "Familiar", "name": "Fox", "extra": true}}, "unknown field"},
		{"too many", tooMany, "too many entries"},
		{"name too long", []any{strings.Repeat("x", 121)}, "invalid text"},
		{"empty name", []any{map[string]any{"type": "Other", "name": " "}}, "invalid text"},
		{"wrong type", []any{42}, "must be a string or object"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := validFixture()
			entity(m, "castMembers", 1)["companions"] = tc.companions
			if _, err := normalizeExport(mustMarshal(t, m), "synthetic-importer"); err == nil ||
				!strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestRunRejectsOversizedInput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "too-large.json")
	if err := os.WriteFile(path, bytes.Repeat([]byte(" "), maxInputBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{path}, func(string) string { return "" }, &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "exceeds") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}
