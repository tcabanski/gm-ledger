// SPDX-License-Identifier: GPL-3.0-or-later

package chronicler

import (
	"archive/zip"
	"errors"
	"os"
	"path"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"gm-ledger/internal/editorial"
)

const adapterMaxRecordingTracks = 48

// ErrRecordingMismatch reports a valid recording for another venue or time.
var ErrRecordingMismatch = errors.New("recording does not match session")

type RecordingInspection struct {
	RecordingID string
	TrackIDs    []string
	Speakers    []RecordingVoice
}

type RecordingVoice struct {
	Label       string
	SuggestedID string
}

func validIntakeLabel(value string) bool {
	if value == "" || len(value) > 200 || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validIntakeArchivePath(name string) (string, bool) {
	if name == "" || !utf8.ValidString(name) || strings.ContainsRune(name, 0) ||
		strings.Contains(name, "\\") || strings.HasPrefix(name, "/") || path.IsAbs(name) {
		return "", false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	if len(name) >= 2 && name[0] != '/' && name[1] == ':' &&
		((name[0] >= 'a' && name[0] <= 'z') || (name[0] >= 'A' && name[0] <= 'Z')) {
		return "", false
	}
	trimmed := strings.TrimSuffix(name, "/")
	if trimmed == "" || strings.HasSuffix(trimmed, "/") {
		return "", false
	}
	if path.Clean(trimmed) != trimmed || strings.Contains(trimmed, ":") {
		return "", false
	}
	for _, part := range strings.Split(trimmed, "/") {
		if part == "" || part == "." || part == ".." {
			return "", false
		}
	}
	return trimmed, true
}

func validateIntakeSingleRecording(filePath string) error {
	info, err := adapterRegular(filePath, adapterMaxArchiveBytes, false)
	if err != nil {
		return errors.New("source rejected")
	}
	file, err := os.OpenFile(filePath, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return errors.New("source unavailable")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return errors.New("source changed")
	}
	archive, err := zip.NewReader(file, opened.Size())
	if err != nil {
		return errors.New("source rejected")
	}
	if len(archive.File) > editorial.MaxCaptionArchiveFiles {
		return errors.New("source rejected")
	}
	seenPaths := make(map[string]bool, len(archive.File))
	infoCount, captionCount := 0, 0
	for _, entry := range archive.File {
		name, ok := validIntakeArchivePath(entry.Name)
		if !ok {
			return errors.New("source rejected")
		}
		mode := entry.Mode()
		if !mode.IsRegular() && !mode.IsDir() {
			return errors.New("source rejected")
		}
		key := strings.ToLower(name)
		if seenPaths[key] {
			return errors.New("source rejected")
		}
		seenPaths[key] = true
		if mode.IsDir() {
			continue
		}
		ignore := false
		for _, component := range strings.Split(strings.ToLower(path.Dir(name)), "/") {
			if component == "raw" || strings.HasSuffix(component, ".raw") {
				ignore = true
				break
			}
		}
		if ignore {
			continue
		}
		base := strings.ToLower(path.Base(name))
		switch {
		case base == "info.txt":
			infoCount++
		case strings.HasSuffix(base, ".vtt"), strings.HasSuffix(base, ".srt"):
			captionCount++
		}
	}
	if infoCount != 1 || captionCount != 1 {
		return errors.New("unsupported multipart source")
	}
	return nil
}

func InspectRecording(filePath, digest string, guild, channel string, start time.Time, duration int) (RecordingInspection, error) {
	if !snowflake(guild) || !snowflake(channel) {
		return RecordingInspection{}, errors.New("invalid recording venue")
	}
	if start.IsZero() || duration < 1 || duration > 24*60 {
		return RecordingInspection{}, errors.New("invalid session timing")
	}
	source, err := loadAdapterSource(filePath, digest)
	if err != nil {
		return RecordingInspection{}, err
	}
	if err := validateIntakeSingleRecording(filePath); err != nil {
		return RecordingInspection{}, err
	}
	if !validIntakeLabel(source.Info.RecordingID) {
		return RecordingInspection{}, errors.New("invalid recording identity")
	}
	if len(source.Info.Tracks) == 0 || len(source.Info.Tracks) > adapterMaxRecordingTracks {
		return RecordingInspection{}, errors.New("invalid recorded tracks")
	}
	trackIDs := make(map[string]bool, len(source.Info.Tracks))
	trackIDList := make([]string, 0, len(source.Info.Tracks))
	for _, track := range source.Info.Tracks {
		if !snowflake(track.ID) || trackIDs[track.ID] {
			return RecordingInspection{}, errors.New("invalid recorded tracks")
		}
		trackIDs[track.ID] = true
		trackIDList = append(trackIDList, track.ID)
	}
	if err := validateAdapterCueStructure(source); err != nil {
		return RecordingInspection{}, err
	}
	labels := SpeakerLabels(source.Cues)
	if len(labels) > adapterMaxRecordingTracks {
		return RecordingInspection{}, errors.New("too many recorded speakers")
	}
	natural, err := ResolveSpeakers(source, nil)
	if err != nil {
		return RecordingInspection{}, err
	}
	speakers := make([]RecordingVoice, 0, len(labels))
	for _, label := range labels {
		if !validIntakeLabel(label) {
			return RecordingInspection{}, errors.New("invalid speaker label")
		}
		voice := RecordingVoice{Label: label}
		if match, ok := natural[label]; ok {
			if !trackIDs[match.ID] {
				return RecordingInspection{}, errors.New("invalid speaker suggestion")
			}
			voice.SuggestedID = match.ID
		}
		speakers = append(speakers, voice)
	}
	if err := validateAdapterVenue(source, guild, channel); err != nil {
		return RecordingInspection{}, ErrRecordingMismatch
	}
	if err := validateAdapterTiming(source, start, duration); err != nil {
		return RecordingInspection{}, ErrRecordingMismatch
	}
	return RecordingInspection{RecordingID: source.Info.RecordingID, TrackIDs: trackIDList, Speakers: speakers}, nil
}
