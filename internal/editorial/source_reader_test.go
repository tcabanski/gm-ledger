// SPDX-License-Identifier: GPL-3.0-or-later

package editorial

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"
)

type readerZipEntry struct {
	name   string
	body   []byte
	stored bool
}

func makeReaderTestZip(t *testing.T, entries []readerZipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for _, entry := range entries {
		method := zip.Deflate
		if entry.stored {
			method = zip.Store
		}
		header := &zip.FileHeader{Name: entry.name, Method: method}
		header.SetMode(0o644)
		w, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(entry.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func readerSRTTime(seconds int) string {
	return fmt.Sprintf("%02d:%02d:%02d,000", seconds/3600, (seconds/60)%60, seconds%60)
}

func makeReaderSRT(count int) string {
	var b strings.Builder
	speakers := []string{"Alice", "Bob", "GM"}
	for i := 1; i <= count; i++ {
		fmt.Fprintf(&b, "%d\n%s --> %s\n%s: Line %d.\n\n",
			i, readerSRTTime(i-1), readerSRTTime(i), speakers[(i-1)%len(speakers)], i)
	}
	return b.String()
}

type audioReadSpy struct {
	reader    io.ReaderAt
	start     int64
	end       int64
	audioRead bool
}

func (spy *audioReadSpy) ReadAt(p []byte, off int64) (int, error) {
	if len(p) > 0 && off < spy.end && off+int64(len(p)) > spy.start {
		spy.audioRead = true
		return 0, errors.New("audio entry read")
	}
	return spy.reader.ReadAt(p, off)
}

func TestParseCaptionArchiveReader(t *testing.T) {
	t.Run("above legacy cue limit accepted only by reader", func(t *testing.T) {
		const cueCount = 201
		archive := makeReaderTestZip(t, []readerZipEntry{
			{name: "session/info.txt", body: []byte(testInfo)},
			{name: "session/captions.srt", body: []byte(makeReaderSRT(cueCount))},
		})
		if len(archive) > MaxArchiveBytes {
			t.Fatalf("synthetic archive bytes = %d", len(archive))
		}
		if _, err := ParseSource(archive, "zip"); err == nil || err.Error() != "subtitles exceed cue limit" {
			t.Fatalf("legacy ParseSource error = %v, want cue limit", err)
		}
		source, err := ParseCaptionArchive(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			t.Fatal(err)
		}
		if len(source.Cues) != cueCount {
			t.Fatalf("cues = %d, want %d", len(source.Cues), cueCount)
		}
		if source.Cues[0].Number != "1" || source.Cues[len(source.Cues)-1].Number != strconv.Itoa(cueCount) {
			t.Fatalf("cue IDs not preserved: first=%q last=%q",
				source.Cues[0].Number, source.Cues[len(source.Cues)-1].Number)
		}
	})

	t.Run("above legacy archive cap accepted and audio not read", func(t *testing.T) {
		audio := make([]byte, MaxArchiveBytes+1024)
		// Stored padding after audio keeps archive/zip's backward directory scan
		// and directory prefetch out of the guarded audio payload.
		padding := make([]byte, 128<<10)
		archive := makeReaderTestZip(t, []readerZipEntry{
			{name: "session/info.txt", body: []byte(testInfo)},
			{name: "session/captions.srt", body: []byte(testSRT)},
			{name: "session/audio.ogg", body: audio, stored: true},
			{name: "session/padding.bin", body: padding, stored: true},
		})
		if len(archive) <= MaxArchiveBytes || int64(len(archive)) >= MaxCaptionArchiveBytes {
			t.Fatalf("synthetic archive bytes = %d", len(archive))
		}
		zipped, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			t.Fatal(err)
		}
		audioStart, audioEnd := int64(-1), int64(-1)
		for _, file := range zipped.File {
			if file.Name != "session/audio.ogg" {
				continue
			}
			offset, err := file.DataOffset()
			if err != nil {
				t.Fatal(err)
			}
			audioStart, audioEnd = offset, offset+int64(file.CompressedSize64)
		}
		if audioStart < 0 {
			t.Fatal("audio entry missing")
		}
		if _, err := ParseSource(archive, "zip"); err == nil {
			t.Fatal("legacy ParseSource accepted archive above cap")
		}
		spy := &audioReadSpy{reader: bytes.NewReader(archive), start: audioStart, end: audioEnd}
		source, err := ParseCaptionArchive(spy, int64(len(archive)))
		if err != nil {
			t.Fatal(err)
		}
		if spy.audioRead {
			t.Fatal("audio entry read")
		}
		if len(source.Cues) != 3 {
			t.Fatalf("cues = %d, want 3", len(source.Cues))
		}
	})
}

func TestAdmissionConfirmedSpeakerMapping(t *testing.T) {
	parse := func(t *testing.T, info, captions string) Source {
		t.Helper()
		archive := makeReaderTestZip(t, []readerZipEntry{
			{name: "session/info.txt", body: []byte(info)},
			{name: "session/captions.srt", body: []byte(captions)},
		})
		source, err := ParseCaptionArchive(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			t.Fatal(err)
		}
		return source
	}
	const explicitSRT = "1\n00:00:00,000 --> 00:00:05,000\nSpeakerOne: First.\n\n" +
		"2\n00:00:05,000 --> 00:00:10,000\nSpeakerTwo: Second.\n\n" +
		"3\n00:00:10,000 --> 00:00:15,000\nSpeakerThree: Third.\n"

	t.Run("matching mapping", func(t *testing.T) {
		source := parse(t, testInfo, explicitSRT)
		dialogue, err := admitWithConfirmedMapping(source, testInput(), map[string]string{
			"SpeakerOne":   "1001",
			"SpeakerTwo":   "1002",
			"SpeakerThree": "1003",
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(dialogue) != 3 ||
			dialogue[0].Speaker != "Aria" ||
			dialogue[1].Speaker != "Bram" ||
			dialogue[2].Speaker != "Narrator" {
			t.Fatalf("dialogue = %+v", dialogue)
		}
	})

	t.Run("missing mapping", func(t *testing.T) {
		source := parse(t, testInfo, explicitSRT)
		_, err := admitWithConfirmedMapping(source, testInput(), map[string]string{
			"SpeakerOne": "1001",
			"SpeakerTwo": "1002",
		})
		if err == nil || err.Error() != "speaker mapping missing label" {
			t.Fatalf("error = %v, want missing label", err)
		}
	})

	t.Run("surplus mapping", func(t *testing.T) {
		source := parse(t, testInfo, explicitSRT)
		_, err := admitWithConfirmedMapping(source, testInput(), map[string]string{
			"SpeakerOne":   "1001",
			"SpeakerTwo":   "1002",
			"SpeakerThree": "1003",
			"Extra":        "1001",
		})
		if err == nil || err.Error() != "speaker mapping references unknown label" {
			t.Fatalf("error = %v, want unknown label", err)
		}
	})

	t.Run("wrong mapping", func(t *testing.T) {
		source := parse(t, testInfo, explicitSRT)
		_, err := admitWithConfirmedMapping(source, testInput(), map[string]string{
			"SpeakerOne":   "9999",
			"SpeakerTwo":   "1002",
			"SpeakerThree": "1003",
		})
		if err == nil || err.Error() != "speaker mapping must identify exactly one Craig track" {
			t.Fatalf("error = %v, want single track mapping", err)
		}
	})

	t.Run("conflicting exact match", func(t *testing.T) {
		source := parse(t, testInfo, testSRT)
		_, err := admitWithConfirmedMapping(source, testInput(), map[string]string{
			"Alice": "1002",
			"Bob":   "1001",
			"GM":    "1003",
		})
		if err == nil || err.Error() != "speaker mapping conflicts with track match" {
			t.Fatalf("error = %v, want track conflict", err)
		}
	})

	t.Run("duplicate mapping", func(t *testing.T) {
		source := parse(t, testInfo, explicitSRT)
		_, err := admitWithConfirmedMapping(source, testInput(), map[string]string{
			"SpeakerOne":   "1001",
			"SpeakerTwo":   "1001",
			"SpeakerThree": "1003",
		})
		if err == nil || err.Error() != "duplicate speaker mapping" {
			t.Fatalf("error = %v, want duplicate mapping", err)
		}
	})
}
