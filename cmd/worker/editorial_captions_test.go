// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gm-ledger/internal/chronicler"
	"gm-ledger/internal/editorial"
)

func captionTestSpec(t *testing.T, dir, ext string) (chronicler.Spec, string) {
	t.Helper()
	const (
		gmID      = "100000000000000001"
		playerID  = "100000000000000002"
		guildID   = "100000000000000010"
		channelID = "100000000000000011"
	)
	caption := "1\n00:10:00,000 --> 00:10:10,000\nGM: The lantern burns.\n\n" +
		"2\n00:29:00,000 --> 00:29:10,000\nPlayer: I open the door.\n"
	if ext == ".vtt" {
		caption = "WEBVTT\n\n1\n00:10:00.000 --> 00:10:10.000\nGM: The lantern burns.\n\n" +
			"2\n00:29:00.000 --> 00:29:10.000\nPlayer: I open the door.\n"
	}
	captionPath := filepath.Join(dir, "captions"+ext)
	if err := os.WriteFile(captionPath, []byte(caption), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(caption))
	start := time.Date(2026, 1, 2, 19, 0, 0, 0, time.UTC)
	return chronicler.Spec{
		RunID:              strings.Repeat("a", 64),
		CampaignID:         "campaign-one",
		Campaign:           "Test Campaign",
		Folder:             "Fixture",
		SlotID:             "slot-one",
		Number:             1,
		Start:              start,
		DurationMinutes:    30,
		GuildID:            guildID,
		RecordingChannelID: channelID,
		Timezone:           "UTC",
		ArchivePath:        captionPath,
		ArchiveSHA256:      hex.EncodeToString(sum[:]),
		ModelEndpoint:      "https://model.example.test/v1/chat/completions",
		CredentialEnv:      "LEDGER_TEST_CAPTION_KEY",
		Cast: []chronicler.Seat{
			{Character: "GM", DiscordID: gmID, IsGM: true},
			{Character: "Player", DiscordID: playerID},
		},
		Mapping: map[string]string{"GM": gmID, "Player": playerID},
	}, caption
}

func TestPrivateCaptionsManifestFieldExactOptional(t *testing.T) {
	runID := strings.Repeat("a", 64)
	base := `"RunID":"` + runID + `","output":"/tmp/out"`
	spec, output, privateCaptions, err := decodeEditorialManifestMode([]byte(`{` + base + `,"PrivateCaptions":true}`))
	if err != nil || !privateCaptions || output != "/tmp/out" || spec.RunID != runID {
		t.Fatalf("decode enabled = %+v %q %v %v", spec, output, privateCaptions, err)
	}
	if _, _, err := decodeEditorialManifest([]byte(`{` + base + `,"PrivateCaptions":true}`)); err != nil {
		t.Fatalf("legacy decode wrapper: %v", err)
	}
	if _, _, privateCaptions, err := decodeEditorialManifestMode([]byte(`{` + base + `,"PrivateCaptions":false}`)); err != nil || privateCaptions {
		t.Fatalf("decode disabled = %v %v", privateCaptions, err)
	}
	for _, raw := range []string{
		`{` + base + `,"privateCaptions":true}`,
		`{` + base + `,"PrivateCaptions":"true"}`,
		`{` + base + `,"PrivateCaptions":true,"PrivateCaptions":false}`,
	} {
		if _, _, _, err := decodeEditorialManifestMode([]byte(raw)); err == nil {
			t.Fatalf("expected rejection for %s", raw)
		}
	}
}

func TestPrivateCaptionsDeterministicArchiveAndMetadata(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	spec, caption := captionTestSpec(t, dir, ".srt")

	first, cleanupFirst, err := prepareEditorialCaptions("", spec)
	if err != nil {
		t.Fatal(err)
	}
	second, cleanupSecond, err := prepareEditorialCaptions("", spec)
	if err != nil {
		cleanupFirst()
		t.Fatal(err)
	}
	dataFirst, err := os.ReadFile(first.ArchivePath)
	if err != nil {
		cleanupSecond()
		cleanupFirst()
		t.Fatal(err)
	}
	dataSecond, err := os.ReadFile(second.ArchivePath)
	if err != nil {
		cleanupSecond()
		cleanupFirst()
		t.Fatal(err)
	}
	if !bytes.Equal(dataFirst, dataSecond) {
		cleanupSecond()
		cleanupFirst()
		t.Fatal("private caption archive must be deterministic")
	}
	parsed, err := editorial.ParseCaptionArchive(bytes.NewReader(dataFirst), int64(len(dataFirst)))
	if err != nil {
		cleanupSecond()
		cleanupFirst()
		t.Fatal(err)
	}
	if parsed.Format != "srt" || parsed.Info.RecordingID != privateCaptionRecordingID(spec.RunID) ||
		parsed.Info.Guild.ID != spec.GuildID || parsed.Info.Channel.ID != spec.RecordingChannelID ||
		!parsed.Info.StartTime.Equal(spec.Start) || len(parsed.Info.Tracks) != 2 ||
		parsed.Info.Tracks[0].Name != "GM" || parsed.Info.Tracks[0].ID != spec.Mapping["GM"] ||
		parsed.Info.Tracks[1].Name != "Player" || parsed.Info.Tracks[1].ID != spec.Mapping["Player"] {
		cleanupSecond()
		cleanupFirst()
		t.Fatalf("parsed private caption archive = %+v", parsed.Info)
	}
	if len(parsed.Cues) != 2 || !strings.Contains(parsed.Cues[0].Text, "lantern") ||
		!strings.Contains(caption, "lantern") {
		cleanupSecond()
		cleanupFirst()
		t.Fatalf("cues = %+v", parsed.Cues)
	}
	firstPath, secondPath := first.ArchivePath, second.ArchivePath
	cleanupSecond()
	cleanupFirst()
	for _, path := range []string{firstPath, secondPath} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			cleanupFirst()
			t.Fatalf("temporary caption archive not removed: %s %v", path, err)
		}
	}
}

func TestPrivateCaptionsVTTAndOutputProvenance(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	spec, _ := captionTestSpec(t, dir, ".vtt")
	prepared, cleanup, err := prepareEditorialCaptions("", spec)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(prepared.ArchivePath)
	if err != nil {
		cleanup()
		t.Fatal(err)
	}
	parsed, err := editorial.ParseCaptionArchive(bytes.NewReader(archive), int64(len(archive)))
	if err != nil || parsed.Format != "vtt" {
		cleanup()
		t.Fatalf("vtt archive = %+v %v", parsed, err)
	}
	cleanup()
	output := filepath.Join(dir, "result.json")
	result := chronicler.Result{Status: "ready", RunID: spec.RunID}
	if err := writeEditorialResult(output, result, editorialCaptionsProvenance); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Status     string `json:"status"`
		Provenance string `json:"provenance"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil ||
		decoded.Status != "ready" || decoded.Provenance != editorialCaptionsProvenance {
		t.Fatalf("provenance output = %+v %v", decoded, err)
	}
}

func TestPrivateCaptionsRejectsInvalidSourcesAndMappings(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	base, _ := captionTestSpec(t, dir, ".srt")
	cases := []struct {
		name   string
		mutate func(t *testing.T, spec *chronicler.Spec)
	}{
		{"hash mismatch", func(t *testing.T, spec *chronicler.Spec) {
			spec.ArchiveSHA256 = strings.Repeat("0", 64)
		}},
		{"wrong extension", func(t *testing.T, spec *chronicler.Spec) {
			path := filepath.Join(dir, "captions.txt")
			if err := os.WriteFile(path, []byte("1\n00:10:00,000 --> 00:10:10,000\nGM: text\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte("1\n00:10:00,000 --> 00:10:10,000\nGM: text\n"))
			spec.ArchivePath = path
			spec.ArchiveSHA256 = hex.EncodeToString(sum[:])
		}},
		{"missing label mapping", func(t *testing.T, spec *chronicler.Spec) {
			delete(spec.Mapping, "Player")
		}},
		{"mapping outside cast", func(t *testing.T, spec *chronicler.Spec) {
			spec.Mapping["Player"] = "100000000000000099"
		}},
		{"duplicate mapped cast", func(t *testing.T, spec *chronicler.Spec) {
			spec.Mapping["Player"] = spec.Mapping["GM"]
		}},
		{"malformed captions", func(t *testing.T, spec *chronicler.Spec) {
			body := "1\n00:10:00,000 --> bad\nGM: text\n"
			path := filepath.Join(dir, "bad.srt")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte(body))
			spec.ArchivePath = path
			spec.ArchiveSHA256 = hex.EncodeToString(sum[:])
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := base
			spec.Mapping = map[string]string{}
			for k, v := range base.Mapping {
				spec.Mapping[k] = v
			}
			tc.mutate(t, &spec)
			if _, cleanup, err := prepareEditorialCaptions("", spec); err == nil {
				cleanup()
				t.Fatal("expected private caption rejection")
			}
		})
	}
}

func TestPrivateCaptionsPreflightNoPermanentOutputs(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, markerName), []byte("synthetic-captions\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	vault := filepath.Join(root, "vault")
	source := filepath.Join(root, "source")
	outputDir := filepath.Join(root, "out")
	for _, dir := range []string{vault, source, outputDir} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sentinel := filepath.Join(source, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	models := filepath.Join(root, "models.toml")
	if err := os.WriteFile(models, []byte("model-policy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec, _ := captionTestSpec(t, root, ".srt")
	spec.StateDir = filepath.Join(root, "state")
	spec.VaultDir = vault
	spec.ModelsPath = models
	output := filepath.Join(outputDir, "result.json")
	manifest := map[string]any{
		"RunID": spec.RunID, "CampaignID": spec.CampaignID, "Campaign": spec.Campaign,
		"Folder": spec.Folder, "SlotID": spec.SlotID, "Number": spec.Number, "Start": spec.Start,
		"DurationMinutes": spec.DurationMinutes, "GuildID": spec.GuildID,
		"RecordingChannelID": spec.RecordingChannelID, "Timezone": spec.Timezone,
		"ArchivePath": spec.ArchivePath, "ArchiveSHA256": spec.ArchiveSHA256,
		"StateDir": spec.StateDir, "VaultDir": spec.VaultDir, "ModelsPath": spec.ModelsPath,
		"ModelEndpoint": spec.ModelEndpoint, "CredentialEnv": spec.CredentialEnv,
		"Cast": spec.Cast, "Mapping": spec.Mapping, "output": output, "PrivateCaptions": true,
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(root, "manifest.json")
	if err := os.WriteFile(manifestPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("LEDGER_ENV", "synthetic-captions")
	t.Setenv("LEDGER_SANDBOX", root)
	t.Setenv(editorialPreflightEnv, "1")
	t.Setenv("LEDGER_EDITORIAL_MODEL_ENDPOINT", "")
	t.Setenv("LEDGER_EDITORIAL_CREDENTIAL_ENV", "")
	if err := runEditorial(context.Background(), manifestPath); err != nil {
		t.Fatalf("preflight: %v", err)
	}
	if _, err := os.Lstat(output); !os.IsNotExist(err) {
		t.Fatalf("preflight wrote output: %v", err)
	}
	if _, err := os.Lstat(spec.StateDir); !os.IsNotExist(err) {
		t.Fatalf("preflight created state: %v", err)
	}
	entries, err := os.ReadDir(tmp)
	if err != nil || len(entries) != 0 {
		t.Fatalf("preflight left temporary files: %v %v", entries, err)
	}
	kept, err := os.ReadFile(sentinel)
	if err != nil || string(kept) != "unchanged" {
		t.Fatalf("source changed: %q %v", kept, err)
	}
}
