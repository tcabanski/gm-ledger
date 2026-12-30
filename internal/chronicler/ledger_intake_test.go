// SPDX-License-Identifier: GPL-3.0-or-later
package chronicler

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gm-ledger/internal/editorial"
)

func writeIntakeTestArchive(t *testing.T, entries []struct{ name, body string }) string {
	t.Helper()
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	for _, entry := range entries {
		h := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		h.SetMode(0o600)
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, entry.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "recording.zip")
	if err := os.WriteFile(archivePath, archive.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return archivePath
}

func TestIntakeSingleRecordingArchivePolicy(t *testing.T) {
	entries := func(extra ...struct{ name, body string }) []struct{ name, body string } {
		base := []struct{ name, body string }{
			{"session/info.txt", "metadata"},
			{"session/captions.srt", "captions"},
		}
		return append(base, extra...)
	}
	valid := writeIntakeTestArchive(t, entries(
		struct{ name, body string }{"session/raw/GM.srt", "raw GM"},
		struct{ name, body string }{"session/audio.raw/Player.vtt", "raw player"},
	))
	if err := validateIntakeSingleRecording(valid); err != nil {
		t.Fatalf("valid nested mixed track with raw streams rejected: %v", err)
	}
	tooMany := entries()
	for i := 0; i < editorial.MaxCaptionArchiveFiles; i++ {
		tooMany = append(tooMany, struct{ name, body string }{"session/raw/extra.vtt", "raw"})
	}
	cases := []struct {
		name    string
		entries []struct{ name, body string }
	}{
		{"duplicate metadata", entries(struct{ name, body string }{"other/info.txt", "metadata"})},
		{"duplicate captions", entries(struct{ name, body string }{"session/other.vtt", "WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nGM: other\n"})},
		{"parent path", entries(struct{ name, body string }{"../evil.srt", "captions"})},
		{"drive path", entries(struct{ name, body string }{"C:evil.srt", "captions"})},
		{"backslash path", entries(struct{ name, body string }{`session\evil.srt`, "captions"})},
		{"duplicate path", entries(struct{ name, body string }{"SESSION/INFO.TXT", "metadata"})},
		{"entry limit", tooMany},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateIntakeSingleRecording(writeIntakeTestArchive(t, tc.entries)); err == nil {
				t.Fatal("unsafe or ambiguous archive was accepted")
			}
		})
	}
	t.Run("nested captions accepted", func(t *testing.T) {
		archive := writeIntakeTestArchive(t, []struct{ name, body string }{
			{"session/nested/info.txt", "metadata"},
			{"session/nested/captions/recording.vtt", "captions"},
		})
		if err := validateIntakeSingleRecording(archive); err != nil {
			t.Fatalf("nested caption archive rejected: %v", err)
		}
	})
	t.Run("absent caption rejected", func(t *testing.T) {
		archive := writeIntakeTestArchive(t, []struct{ name, body string }{
			{"session/info.txt", "metadata"},
		})
		if err := validateIntakeSingleRecording(archive); err == nil {
			t.Fatal("archive without caption was accepted")
		}
	})
}

func TestInspectRecordingSyntheticFixture(t *testing.T) {
	calls := 0
	spec := ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, "unexpected provider call", http.StatusInternalServerError)
	})
	got, err := InspectRecording(spec.ArchivePath, spec.ArchiveSHA256, spec.GuildID, spec.RecordingChannelID, spec.Start, spec.DurationMinutes)
	if err != nil {
		t.Fatalf("InspectRecording: %v", err)
	}
	if got.RecordingID != "ledger-recording" || len(got.TrackIDs) != 2 ||
		got.TrackIDs[0] != "100000000000000001" || got.TrackIDs[1] != "100000000000000002" || len(got.Speakers) != 2 ||
		got.Speakers[0] != (RecordingVoice{Label: "GM", SuggestedID: "100000000000000001"}) ||
		got.Speakers[1] != (RecordingVoice{Label: "Player", SuggestedID: "100000000000000002"}) {
		t.Fatalf("unexpected inspection: %+v", got)
	}
	if calls != 0 {
		t.Fatalf("InspectRecording made %d provider calls", calls)
	}
	cases := []struct {
		name     string
		path     string
		digest   string
		guild    string
		channel  string
		start    time.Time
		duration int
		mismatch bool
	}{
		{"guild", spec.ArchivePath, spec.ArchiveSHA256, "100000000000000099", spec.RecordingChannelID, spec.Start, spec.DurationMinutes, true},
		{"channel", spec.ArchivePath, spec.ArchiveSHA256, spec.GuildID, "100000000000000099", spec.Start, spec.DurationMinutes, true},
		{"time", spec.ArchivePath, spec.ArchiveSHA256, spec.GuildID, spec.RecordingChannelID, spec.Start.Add(time.Hour), spec.DurationMinutes, true},
		{"duration", spec.ArchivePath, spec.ArchiveSHA256, spec.GuildID, spec.RecordingChannelID, spec.Start, 240, true},
		{"digest", spec.ArchivePath, strings.Repeat("0", 64), spec.GuildID, spec.RecordingChannelID, spec.Start, spec.DurationMinutes, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := InspectRecording(tc.path, tc.digest, tc.guild, tc.channel, tc.start, tc.duration)
			if err == nil || errors.Is(err, ErrRecordingMismatch) != tc.mismatch {
				t.Fatalf("err=%v mismatch=%v want=%v", err, errors.Is(err, ErrRecordingMismatch), tc.mismatch)
			}
		})
	}
	if calls != 0 {
		t.Fatalf("rejected inspections made %d provider calls", calls)
	}
}
