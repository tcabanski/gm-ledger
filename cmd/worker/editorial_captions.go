// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gm-ledger/internal/chronicler"
	"gm-ledger/internal/editorial"
)

const (
	editorialCaptionsProvenance = "private supplied captions (unverified venue/identity)"
	editorialCaptionsInfoPath   = "private-captions/info.txt"
	editorialCaptionsLimit      = int64(editorial.MaxCaptionSubtitleBytes)
)

func privateCaptionFormat(path string) (string, error) {
	switch filepath.Ext(path) {
	case ".srt":
		return "srt", nil
	case ".vtt":
		return "vtt", nil
	default:
		return "", errors.New("private caption file must be .srt or .vtt")
	}
}

func validPrivateCaptionSnowflake(value string) bool {
	n, err := strconv.ParseUint(value, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == value
}

func privateCaptionRecordingID(runID string) string {
	return "private-captions-unverified-venue-identity-" + runID
}

func privateCaptionInfo(spec chronicler.Spec) (string, error) {
	if !validLowerHexID(spec.RunID) || spec.Start.IsZero() ||
		!validPrivateCaptionSnowflake(spec.GuildID) ||
		!validPrivateCaptionSnowflake(spec.RecordingChannelID) ||
		len(spec.Cast) == 0 || len(spec.Mapping) == 0 {
		return "", errors.New("private caption metadata invalid")
	}
	castByID := make(map[string]chronicler.Seat, len(spec.Cast))
	var gm chronicler.Seat
	gmCount := 0
	for _, seat := range spec.Cast {
		if !validEditorialModelLabel(seat.Character, 200) ||
			!validPrivateCaptionSnowflake(seat.DiscordID) {
			return "", errors.New("private caption cast invalid")
		}
		if _, duplicate := castByID[seat.DiscordID]; duplicate {
			return "", errors.New("private caption cast invalid")
		}
		castByID[seat.DiscordID] = seat
		if seat.IsGM {
			gm = seat
			gmCount++
		}
	}
	if gmCount != 1 {
		return "", errors.New("private caption cast invalid")
	}
	labels := make([]string, 0, len(spec.Mapping))
	seenIDs := make(map[string]bool, len(spec.Mapping))
	for label, id := range spec.Mapping {
		if !validEditorialModelLabel(label, 200) || !validPrivateCaptionSnowflake(id) {
			return "", errors.New("private caption mapping invalid")
		}
		if _, ok := castByID[id]; !ok || seenIDs[id] {
			return "", errors.New("private caption mapping invalid")
		}
		seenIDs[id] = true
		labels = append(labels, label)
	}
	sort.Strings(labels)
	var info strings.Builder
	info.WriteString("Recording ID: " + privateCaptionRecordingID(spec.RunID) + "\n")
	info.WriteString("Guild: Private supplied captions (" + spec.GuildID + ")\n")
	info.WriteString("Channel: Private supplied captions (" + spec.RecordingChannelID + ")\n")
	info.WriteString("Requester: " + gm.Character + " (" + gm.DiscordID + ")\n")
	info.WriteString("Start Time: " + spec.Start.UTC().Format(time.RFC3339Nano) + "\n")
	info.WriteString("Tracks:\n")
	for _, label := range labels {
		info.WriteString(label + " (" + spec.Mapping[label] + ")\n")
	}
	return info.String(), nil
}

func buildPrivateCaptionArchive(spec chronicler.Spec, format string, captions []byte) ([]byte, error) {
	if (format != "srt" && format != "vtt") || len(captions) == 0 || int64(len(captions)) > editorialCaptionsLimit {
		return nil, errors.New("private caption source invalid")
	}
	info, err := privateCaptionInfo(spec)
	if err != nil {
		return nil, err
	}
	entries := []struct {
		name string
		body []byte
	}{
		{editorialCaptionsInfoPath, []byte(info)},
		{"private-captions/captions." + format, captions},
	}
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	stamp := time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Deflate, Modified: stamp}
		header.SetMode(0o600)
		part, err := writer.CreateHeader(header)
		if err != nil {
			_ = writer.Close()
			return nil, errors.New("private caption archive failed")
		}
		if _, err := part.Write(entry.body); err != nil {
			_ = writer.Close()
			return nil, errors.New("private caption archive failed")
		}
	}
	if err := writer.Close(); err != nil {
		return nil, errors.New("private caption archive failed")
	}
	return archive.Bytes(), nil
}

func prepareEditorialCaptions(rootPath string, spec chronicler.Spec) (chronicler.Spec, func(), error) {
	noop := func() {}
	format, err := privateCaptionFormat(spec.ArchivePath)
	if err != nil {
		return chronicler.Spec{}, noop, err
	}
	if !validEditorialModelDigest(spec.ArchiveSHA256) {
		return chronicler.Spec{}, noop, errors.New("private caption digest invalid")
	}
	if rootPath != "" {
		if err := editorialInputFile(rootPath, spec.ArchivePath, editorialCaptionsLimit); err != nil {
			return chronicler.Spec{}, noop, err
		}
	}
	linfo, err := os.Lstat(spec.ArchivePath)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() ||
		!editorialOwner(linfo) || linfo.Mode().Perm()&0o077 != 0 ||
		linfo.Size() < 1 || linfo.Size() > editorialCaptionsLimit {
		return chronicler.Spec{}, noop, errors.New("private caption source invalid")
	}
	file, err := os.OpenFile(spec.ArchivePath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return chronicler.Spec{}, noop, errors.New("private caption source unavailable")
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(linfo, info) ||
		!editorialOwner(info) || info.Mode().Perm()&0o077 != 0 ||
		info.Size() < 1 || info.Size() > editorialCaptionsLimit {
		_ = file.Close()
		return chronicler.Spec{}, noop, errors.New("private caption source changed")
	}
	data, readErr := io.ReadAll(io.LimitReader(file, editorialCaptionsLimit+1))
	closeErr := file.Close()
	if readErr != nil || closeErr != nil || len(data) == 0 || int64(len(data)) > editorialCaptionsLimit {
		return chronicler.Spec{}, noop, errors.New("private caption source unavailable")
	}
	after, err := os.Lstat(spec.ArchivePath)
	if err != nil || after.Mode()&os.ModeSymlink != 0 || !os.SameFile(linfo, after) ||
		after.Size() != linfo.Size() || !after.ModTime().Equal(linfo.ModTime()) {
		return chronicler.Spec{}, noop, errors.New("private caption source changed")
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != spec.ArchiveSHA256 {
		return chronicler.Spec{}, noop, errors.New("private caption digest mismatch")
	}
	archive, err := buildPrivateCaptionArchive(spec, format, data)
	if err != nil {
		return chronicler.Spec{}, noop, err
	}
	parsed, err := editorial.ParseCaptionArchive(bytes.NewReader(archive), int64(len(archive)))
	if err != nil || parsed.Format != format {
		return chronicler.Spec{}, noop, errors.New("private caption parsing failed")
	}
	for _, cue := range parsed.Cues {
		if cue.Speaker == "" || strings.TrimSpace(cue.Text) == "" {
			return chronicler.Spec{}, noop, errors.New("private caption cue invalid")
		}
	}
	labels := editorial.SpeakerLabels(parsed.Cues)
	if len(labels) == 0 || len(labels) != len(spec.Mapping) {
		return chronicler.Spec{}, noop, errors.New("private caption mapping invalid")
	}
	for _, label := range labels {
		if _, ok := spec.Mapping[label]; !ok {
			return chronicler.Spec{}, noop, errors.New("private caption mapping invalid")
		}
	}
	zipSum := sha256.Sum256(archive)
	dir, err := os.MkdirTemp("", "ledger-editorial-captions-")
	if err != nil {
		return chronicler.Spec{}, noop, errors.New("private caption workspace unavailable")
	}
	path := filepath.Join(dir, "captions."+format+".zip")
	cleanup := func() {
		_ = os.Remove(path)
		_ = os.Remove(dir)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		cleanup()
		return chronicler.Spec{}, noop, errors.New("private caption workspace unavailable")
	}
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		cleanup()
		return chronicler.Spec{}, noop, errors.New("private caption workspace unavailable")
	}
	if _, err := out.Write(archive); err != nil {
		_ = out.Close()
		cleanup()
		return chronicler.Spec{}, noop, errors.New("private caption workspace write failed")
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		cleanup()
		return chronicler.Spec{}, noop, errors.New("private caption workspace sync failed")
	}
	if err := out.Close(); err != nil {
		cleanup()
		return chronicler.Spec{}, noop, errors.New("private caption workspace close failed")
	}
	spec.ArchivePath = path
	spec.ArchiveSHA256 = hex.EncodeToString(zipSum[:])
	return spec, cleanup, nil
}
