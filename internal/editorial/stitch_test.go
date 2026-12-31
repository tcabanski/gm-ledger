// SPDX-License-Identifier: GPL-3.0-or-later

package editorial

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func stitchDigest(n uint64) string {
	return fmt.Sprintf("%064x", n)
}

func stitchTestPart(t *testing.T, digest, recordingID, start, tracks, srt string) TranscriptPart {
	t.Helper()
	info, err := stitchTestInfo(recordingID, start, tracks)
	if err != nil {
		t.Fatal(err)
	}
	cues, err := ParseSubtitles([]byte(srt), "srt")
	if err != nil {
		t.Fatal(err)
	}
	return TranscriptPart{
		Digest: digest,
		Source: Source{Format: "srt", Info: info, Cues: cues},
	}
}

func stitchTestInfo(recordingID, start, tracks string) (CraigInfo, error) {
	info := "Recording ID: " + recordingID + "\n" +
		"Guild: Fictional Guild (2001)\n" +
		"Channel: Fictional Channel (2002)\n" +
		"Requester: Fictional Requester (2003)\n" +
		"Start Time: " + start + "\n" +
		"Tracks:\t" + tracks + "\n"
	return ParseCraigInfo([]byte(info))
}

func cloneStitchPart(part TranscriptPart) TranscriptPart {
	cloned := part
	cloned.Source.Info.Tracks = append([]Identity(nil), part.Source.Info.Tracks...)
	cloned.Source.Cues = append([]Cue(nil), part.Source.Cues...)
	return cloned
}

func expectStitchError(t *testing.T, parts []TranscriptPart, in Input, want string) {
	t.Helper()
	if _, err := StitchTranscript(parts, in); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("StitchTranscript error = %v, want containing %q", err, want)
	}
}

func TestStitchTranscriptLateContinuationAndGap(t *testing.T) {
	in := testInput()
	in.DurationMinutes = 120
	partA := stitchTestPart(t, stitchDigest(1), "part-a", "2026-01-02T19:00:00Z",
		"Alice#0 (1001)\tBob#0 (1002)\tGM#0 (1003)",
		"1\n00:00:00,000 --> 00:00:05,000\nAlice#0: <i>We open</i> the lantern.\n\n"+
			"2\n00:00:05,000 --> 00:00:08,000\nBob#0: I check the map.\n\n"+
			"3\n00:00:08,000 --> 00:00:12,000\nGM#0: A door creaks.\n")
	// The continuation starts late, mid-slot, with renumbered and reordered
	// tracks. Its RFC3339 offset is normalized to the authoritative UTC instant.
	partB := stitchTestPart(t, stitchDigest(2), "part-b", "2026-01-02T21:40:00+02:00",
		"GM#1 (1003)\tAlice#1 (1001)\tBob#1 (1002)",
		"1\n00:00:00,000 --> 00:00:04,000\nGM#1: The lantern dims.\n\n"+
			"2\n00:00:04,000 --> 00:00:08,000\nAlice#1: I raise it again.\n\n"+
			"3\n00:00:08,000 --> 00:00:12,000\nBob#1: Footsteps approach.\n")

	parts := []TranscriptPart{partB, partA}
	beforeCues := make([][]Cue, len(parts))
	beforeTracks := make([][]Identity, len(parts))
	for i := range parts {
		beforeCues[i] = append([]Cue(nil), parts[i].Source.Cues...)
		beforeTracks[i] = append([]Identity(nil), parts[i].Source.Info.Tracks...)
	}

	timeline, err := StitchTranscript(parts, in)
	if err != nil {
		t.Fatal(err)
	}
	sessionStart := time.Date(2026, 1, 2, 19, 0, 0, 0, time.UTC)
	wantEnd := sessionStart.Add(40*time.Minute + 12*time.Second)
	if !timeline.Start.Equal(sessionStart) || !timeline.End.Equal(wantEnd) {
		t.Fatalf("timeline bounds = %v..%v, want %v..%v", timeline.Start, timeline.End, sessionStart, wantEnd)
	}
	if len(timeline.Parts) != 2 || len(timeline.Cues) != 6 || len(timeline.Gaps) != 1 {
		t.Fatalf("timeline sizes parts=%d cues=%d gaps=%d", len(timeline.Parts), len(timeline.Cues), len(timeline.Gaps))
	}
	if timeline.Parts[0].RecordingID != "part-a" || timeline.Parts[0].Digest != stitchDigest(1) ||
		timeline.Parts[0].Offset != 0 || !timeline.Parts[0].End.Equal(sessionStart.Add(12*time.Second)) ||
		timeline.Parts[0].CueCount != 3 {
		t.Fatalf("first part = %+v", timeline.Parts[0])
	}
	if timeline.Parts[1].RecordingID != "part-b" || timeline.Parts[1].Digest != stitchDigest(2) ||
		timeline.Parts[1].Offset != 40*time.Minute ||
		!timeline.Parts[1].Start.Equal(sessionStart.Add(40*time.Minute)) ||
		!timeline.Parts[1].End.Equal(wantEnd) || timeline.Parts[1].CueCount != 3 {
		t.Fatalf("second part = %+v", timeline.Parts[1])
	}

	first := timeline.Cues[0]
	if first.Start != 0 || first.End != 5*time.Second ||
		first.Speaker != "Alice#0" || first.DiscordID != "1001" ||
		first.Text != "We open the lantern." ||
		first.Origin.RecordingID != "part-a" || first.Origin.Digest != stitchDigest(1) ||
		first.Origin.Number != "1" || first.Origin.Start != 0 || first.Origin.End != 5*time.Second ||
		first.Origin.Raw != "Alice#0: <i>We open</i> the lantern." {
		t.Fatalf("first cue lost origin: %+v", first)
	}
	continuation := timeline.Cues[3]
	if continuation.Start != 40*time.Minute || continuation.End != 40*time.Minute+4*time.Second ||
		!continuation.StartUTC.Equal(sessionStart.Add(40*time.Minute)) ||
		!continuation.EndUTC.Equal(sessionStart.Add(40*time.Minute+4*time.Second)) ||
		continuation.Speaker != "GM#1" || continuation.DiscordID != "1003" ||
		continuation.Text != "The lantern dims." ||
		continuation.Origin.RecordingID != "part-b" || continuation.Origin.Digest != stitchDigest(2) ||
		continuation.Origin.Number != "1" || continuation.Origin.Start != 0 ||
		continuation.Origin.End != 4*time.Second || continuation.Origin.Raw != "GM#1: The lantern dims." {
		t.Fatalf("continuation cue = %+v", continuation)
	}
	if timeline.Cues[4].DiscordID != "1001" || timeline.Cues[5].DiscordID != "1002" {
		t.Fatalf("renumbered tracks did not retain stable IDs: %+v", timeline.Cues[3:])
	}

	gap := timeline.Gaps[0]
	if gap.Start != 12*time.Second || gap.End != 40*time.Minute ||
		!gap.StartUTC.Equal(sessionStart.Add(12*time.Second)) ||
		!gap.EndUTC.Equal(sessionStart.Add(40*time.Minute)) {
		t.Fatalf("gap = %+v", gap)
	}
	for _, cue := range timeline.Cues {
		if cue.Start > gap.Start && cue.Start < gap.End {
			t.Fatalf("gap represented as dialogue cue: %+v", cue)
		}
	}

	if parts[0].Digest != stitchDigest(2) || parts[1].Digest != stitchDigest(1) {
		t.Fatal("input part order was mutated")
	}
	for i := range parts {
		if !reflect.DeepEqual(parts[i].Source.Cues, beforeCues[i]) ||
			!reflect.DeepEqual(parts[i].Source.Info.Tracks, beforeTracks[i]) {
			t.Fatalf("input part %d was mutated", i)
		}
	}
}

func TestStitchTranscriptValidation(t *testing.T) {
	newBase := func() TranscriptPart {
		return stitchTestPart(t, stitchDigest(1), "part-a", "2026-01-02T19:00:00Z",
			"Alice#0 (1001)\tBob#0 (1002)\tGM#0 (1003)",
			"1\n00:00:00,000 --> 00:00:05,000\nAlice#0: First.\n\n"+
				"2\n00:00:05,000 --> 00:00:10,000\nBob#0: Second.\n\n"+
				"3\n00:00:10,000 --> 00:00:15,000\nGM#0: Third.\n")
	}

	t.Run("no parts", func(t *testing.T) {
		expectStitchError(t, nil, testInput(), "no transcript parts")
	})
	t.Run("too many parts", func(t *testing.T) {
		expectStitchError(t, make([]TranscriptPart, MaxTranscriptParts+1), testInput(), "exceeds part limit")
	})
	t.Run("too many cues", func(t *testing.T) {
		part := newBase()
		part.Source.Cues = make([]Cue, MaxTranscriptCues+1)
		expectStitchError(t, []TranscriptPart{part}, testInput(), "exceeds cue limit")
	})
	t.Run("invalid cast", func(t *testing.T) {
		in := testInput()
		in.GMID = "9999"
		expectStitchError(t, []TranscriptPart{newBase()}, in, "GM ID does not match")
	})

	for _, tc := range []struct {
		name   string
		want   string
		mutate func(*TranscriptPart)
	}{
		{"invalid digest", "invalid transcript part digest", func(p *TranscriptPart) { p.Digest = "bad" }},
		{"not SRT", "must be SRT", func(p *TranscriptPart) { p.Source.Format = "vtt" }},
		{"missing recording ID", "recording ID", func(p *TranscriptPart) { p.Source.Info.RecordingID = "" }},
		{"missing start", "start time", func(p *TranscriptPart) { p.Source.Info.StartTime = time.Time{} }},
		{"missing guild name", "metadata", func(p *TranscriptPart) { p.Source.Info.Guild.Name = " " }},
		{"missing requester", "metadata", func(p *TranscriptPart) { p.Source.Info.Requester.ID = "" }},
		{"missing tracks", "missing recorded tracks", func(p *TranscriptPart) { p.Source.Info.Tracks = nil }},
		{"wrong guild", "recording guild mismatch", func(p *TranscriptPart) { p.Source.Info.Guild.ID = "9999" }},
		{"wrong channel", "recording channel mismatch", func(p *TranscriptPart) { p.Source.Info.Channel.ID = "9999" }},
		{"unknown track", "track does not match active cast", func(p *TranscriptPart) {
			p.Source.Info.Tracks = append(p.Source.Info.Tracks, Identity{Name: "Eve", ID: "1004"})
		}},
		{"duplicate track", "duplicate recorded track", func(p *TranscriptPart) {
			p.Source.Info.Tracks = append(p.Source.Info.Tracks, Identity{Name: "Alice#1", ID: "1001"})
		}},
		{"unknown speaker", "unknown speaker", func(p *TranscriptPart) { p.Source.Cues[0].Speaker = "Mallory" }},
		{"fuzzy speaker rejected", "unknown speaker", func(p *TranscriptPart) { p.Source.Cues[0].Speaker = "Alicia" }},
		{"empty text", "empty text", func(p *TranscriptPart) { p.Source.Cues[0].Text = " \n" }},
		{"zero cue number", "invalid source cue number", func(p *TranscriptPart) { p.Source.Cues[0].Number = "0" }},
		{"duplicate cue number", "invalid source cue number", func(p *TranscriptPart) { p.Source.Cues[1].Number = "1" }},
		{"negative cue start", "invalid cue timing", func(p *TranscriptPart) { p.Source.Cues[0].Start = -time.Second }},
		{"reverse cue", "invalid cue timing", func(p *TranscriptPart) { p.Source.Cues[0].End = -time.Second }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			part := newBase()
			tc.mutate(&part)
			expectStitchError(t, []TranscriptPart{part}, testInput(), tc.want)
		})
	}

	t.Run("ambiguous base label", func(t *testing.T) {
		in := testInput()
		in.Cast = append(in.Cast, CastMember{Character: "Other", DiscordID: "1004"})
		part := newBase()
		part.Source.Info.Tracks = append(part.Source.Info.Tracks, Identity{Name: "Alice#1", ID: "1004"})
		part.Source.Cues[0].Speaker = "Alice"
		expectStitchError(t, []TranscriptPart{part}, in, "ambiguous speaker")
	})

	t.Run("start outside allowed window", func(t *testing.T) {
		part := newBase()
		part.Source.Info.StartTime = part.Source.Info.StartTime.Add(-31 * time.Minute)
		expectStitchError(t, []TranscriptPart{part}, testInput(), "recording start outside allowed window")
	})
	t.Run("last cue end outside allowed window", func(t *testing.T) {
		part := newBase()
		part.Source.Info.StartTime = part.Source.Info.StartTime.Add(10 * time.Minute)
		last := &part.Source.Cues[len(part.Source.Cues)-1]
		last.Start = 0
		last.End = 4 * time.Hour
		expectStitchError(t, []TranscriptPart{part}, testInput(), "last cue end outside allowed window")
	})
	t.Run("GM did not speak", func(t *testing.T) {
		part := newBase()
		part.Source.Cues[2].Speaker = "Alice#0"
		expectStitchError(t, []TranscriptPart{part}, testInput(), "GM did not speak")
	})
	t.Run("strict player majority", func(t *testing.T) {
		in := testInput()
		in.Cast = append(in.Cast,
			CastMember{Character: "Carol", DiscordID: "1004"},
			CastMember{Character: "Dave", DiscordID: "1005"},
		)
		expectStitchError(t, []TranscriptPart{newBase()}, in, "strict majority players must speak")
	})
}

func TestStitchTranscriptRejectsFalsePartsAndOverlap(t *testing.T) {
	in := testInput()
	in.DurationMinutes = 120
	partA := stitchTestPart(t, stitchDigest(1), "part-a", "2026-01-02T19:00:00Z",
		"Alice#0 (1001)\tBob#0 (1002)\tGM#0 (1003)",
		"1\n00:00:00,000 --> 00:00:05,000\nAlice#0: First.\n\n"+
			"2\n00:00:05,000 --> 00:00:08,000\nBob#0: Second.\n\n"+
			"3\n00:00:08,000 --> 00:00:12,000\nGM#0: Third.\n")
	partB := stitchTestPart(t, stitchDigest(2), "part-b", "2026-01-02T19:40:00Z",
		"GM#1 (1003)\tAlice#1 (1001)\tBob#1 (1002)",
		"1\n00:00:00,000 --> 00:00:04,000\nGM#1: Fourth.\n\n"+
			"2\n00:00:04,000 --> 00:00:08,000\nAlice#1: Fifth.\n\n"+
			"3\n00:00:08,000 --> 00:00:12,000\nBob#1: Sixth.\n")

	t.Run("repack same recording ID different digest", func(t *testing.T) {
		repacked := cloneStitchPart(partB)
		repacked.Source.Info.RecordingID = partA.Source.Info.RecordingID
		expectStitchError(t, []TranscriptPart{partA, repacked}, in, "duplicate or repacked")
	})
	t.Run("duplicate digest different recording ID", func(t *testing.T) {
		duplicate := cloneStitchPart(partB)
		duplicate.Digest = partA.Digest
		expectStitchError(t, []TranscriptPart{partA, duplicate}, in, "duplicate or repacked")
	})
	t.Run("overlapping competing recording", func(t *testing.T) {
		competing := cloneStitchPart(partB)
		competing.Digest = stitchDigest(3)
		competing.Source.Info.RecordingID = "part-competing"
		competing.Source.Info.StartTime = partA.Source.Info.StartTime.Add(5 * time.Second)
		expectStitchError(t, []TranscriptPart{partA, competing}, in, "overlapping transcript parts")
	})
	t.Run("same start competing recording", func(t *testing.T) {
		competing := cloneStitchPart(partB)
		competing.Digest = stitchDigest(3)
		competing.Source.Info.RecordingID = "part-competing"
		competing.Source.Info.StartTime = partA.Source.Info.StartTime
		expectStitchError(t, []TranscriptPart{partA, competing}, in, "overlapping or competing")
	})
	t.Run("wrong venue competing recording", func(t *testing.T) {
		competing := cloneStitchPart(partB)
		competing.Digest = stitchDigest(3)
		competing.Source.Info.RecordingID = "part-competing"
		competing.Source.Info.Channel.ID = "9999"
		expectStitchError(t, []TranscriptPart{partA, competing}, in, "recording channel mismatch")
	})
}
