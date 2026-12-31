// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gm-ledger/internal/editorial"
)

const (
	managedDerivedDir          = "managed-derived"
	managedDerivedSRTPath      = "private-captions/captions.srt"
	managedDerivedProvenance   = "private-captions/provenance.json"
	managedDerivedProvisionMax = int64(64 << 20)
)

type managedSRTInspectStatus int

const (
	managedSRTSkip managedSRTInspectStatus = iota
	managedSRTReject
	managedSRTRejectCandidate
	managedSRTOK
)

type managedScanPart struct {
	order       int
	digestHex   string
	identity    string
	recordingID string
	format      string
	start       time.Time
	end         time.Time
	speakers    []editorial.RecordingSpeaker
}

type managedScanGroup []int

type managedDerivedProvenanceInfo struct {
	editorial.TranscriptTimeline
	Mapping map[string]string `json:"mapping"`
}

func parseManagedCaptionFile(filePath string) (editorial.Source, error) {
	linfo, err := os.Lstat(filePath)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() ||
		!editorialOwner(linfo) || linfo.Mode().Perm()&0o077 != 0 || !managedSingleLink(linfo) ||
		linfo.Size() < 1 || linfo.Size() > editorialArchiveLimit {
		return editorial.Source{}, errors.New("managed archive invalid")
	}
	file, err := os.OpenFile(filePath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return editorial.Source{}, errors.New("managed archive unavailable")
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(linfo, opened) ||
		!editorialOwner(opened) || opened.Mode().Perm()&0o077 != 0 || !managedSingleLink(opened) ||
		opened.Size() != linfo.Size() {
		return editorial.Source{}, errors.New("managed archive changed")
	}
	source, parseErr := editorial.ParseCaptionArchive(file, opened.Size())
	after, err := os.Lstat(filePath)
	if err != nil || after.Mode()&os.ModeSymlink != 0 || !os.SameFile(linfo, after) ||
		after.Size() != linfo.Size() || !after.ModTime().Equal(linfo.ModTime()) || !managedSingleLink(after) {
		return editorial.Source{}, errors.New("managed archive changed")
	}
	if parseErr != nil {
		return source, parseErr
	}
	return source, nil
}

func readManagedPrivateFile(filePath string, maxBytes int64) ([]byte, error) {
	linfo, err := os.Lstat(filePath)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() ||
		!editorialOwner(linfo) || linfo.Mode().Perm()&0o077 != 0 || !managedSingleLink(linfo) ||
		linfo.Size() < 1 || linfo.Size() > maxBytes {
		return nil, errors.New("managed file invalid")
	}
	file, err := os.OpenFile(filePath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("managed file unavailable")
	}
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(linfo, opened) ||
		!editorialOwner(opened) || opened.Mode().Perm()&0o077 != 0 || !managedSingleLink(opened) ||
		opened.Size() != linfo.Size() {
		_ = file.Close()
		return nil, errors.New("managed file changed")
	}
	data, readErr := io.ReadAll(io.LimitReader(file, maxBytes+1))
	closeErr := file.Close()
	if readErr != nil || closeErr != nil || int64(len(data)) < 1 || int64(len(data)) > maxBytes {
		return nil, errors.New("managed file unavailable")
	}
	after, err := os.Lstat(filePath)
	if err != nil || after.Mode()&os.ModeSymlink != 0 || !os.SameFile(linfo, after) ||
		after.Size() != linfo.Size() || !after.ModTime().Equal(linfo.ModTime()) || !managedSingleLink(after) {
		return nil, errors.New("managed file changed")
	}
	return data, nil
}

func managedSRTInWindow(start time.Time, maxEnd time.Duration, in editorial.Input) bool {
	if in.DurationMinutes < 1 || in.DurationMinutes > 24*60 || in.Start.IsZero() || start.IsZero() {
		return false
	}
	sessionStart := in.Start.UTC().Round(0)
	partStart := start.UTC().Round(0)
	partEnd := partStart.Add(maxEnd)
	return !partStart.Before(sessionStart.Add(-30*time.Minute)) &&
		!partEnd.After(sessionStart.Add(time.Duration(in.DurationMinutes)*time.Minute+120*time.Minute)) &&
		!partStart.After(sessionStart.Add(time.Duration(in.DurationMinutes)*time.Minute+120*time.Minute))
}

func managedSRTRejectStatus(info editorial.CraigInfo, in editorial.Input) managedSRTInspectStatus {
	if managedSRTInWindow(info.StartTime, 0, in) {
		return managedSRTRejectCandidate
	}
	return managedSRTReject
}

func inspectManagedSRTPart(filePath, digestHex string, in editorial.Input) (managedScanPart, managedSRTInspectStatus) {
	var part managedScanPart
	source, err := parseManagedCaptionFile(filePath)
	info := source.Info
	if info.RecordingID != "" && (info.Guild.ID != in.GuildID || info.Channel.ID != in.RecordingChannelID) {
		return part, managedSRTSkip
	}
	rejectStatus := managedSRTReject
	if info.RecordingID != "" {
		rejectStatus = managedSRTRejectStatus(info, in)
	}
	if err != nil {
		return part, rejectStatus
	}
	if info.Guild.ID != in.GuildID || info.Channel.ID != in.RecordingChannelID {
		return part, managedSRTSkip
	}
	if source.Format != "srt" && source.Format != "vtt" {
		return part, rejectStatus
	}
	if len(info.Tracks) == 0 || len(info.Tracks) > 48 {
		return part, rejectStatus
	}
	trackIDs := make(map[string]bool, len(info.Tracks))
	for _, track := range info.Tracks {
		if !validPrivateCaptionSnowflake(track.ID) || trackIDs[track.ID] || strings.TrimSpace(track.Name) == "" {
			return part, rejectStatus
		}
		trackIDs[track.ID] = true
	}
	if len(source.Cues) == 0 {
		return part, rejectStatus
	}
	labels := editorial.SpeakerLabels(source.Cues)
	if len(labels) == 0 || len(labels) > 48 {
		return part, rejectStatus
	}
	seenCues := make(map[int]bool, len(source.Cues))
	var maxEnd time.Duration
	for _, cue := range source.Cues {
		if cue.Speaker == "" || strings.TrimSpace(cue.Text) == "" || cue.Start < 0 || cue.End < cue.Start {
			return part, rejectStatus
		}
		if source.Format == "srt" {
			number, numberErr := strconv.Atoi(cue.Number)
			if numberErr != nil || number <= 0 || seenCues[number] {
				return part, rejectStatus
			}
			seenCues[number] = true
		}
		if cue.End > maxEnd {
			maxEnd = cue.End
		}
	}
	for _, label := range labels {
		if !validEditorialModelLabel(label, 200) {
			return part, rejectStatus
		}
	}
	natural, err := editorial.ResolveSpeakers(source, nil)
	if err != nil {
		return part, rejectStatus
	}
	speakers := make([]editorial.RecordingSpeaker, 0, len(labels))
	for _, label := range labels {
		voice := editorial.RecordingSpeaker{Label: label}
		if match, ok := natural[label]; ok {
			if !trackIDs[match.ID] {
				return part, rejectStatus
			}
			voice.SuggestedID = match.ID
		}
		speakers = append(speakers, voice)
	}
	if in.DurationMinutes < 1 || in.DurationMinutes > 24*60 || in.Start.IsZero() {
		return part, managedSRTReject
	}
	partStart := info.StartTime.UTC().Round(0)
	partEnd := partStart.Add(maxEnd)
	if !managedSRTInWindow(info.StartTime, maxEnd, in) {
		return part, managedSRTSkip
	}
	part = managedScanPart{
		digestHex:   digestHex,
		identity:    digest(info.RecordingID),
		recordingID: info.RecordingID,
		format:      source.Format,
		start:       partStart,
		end:         partEnd,
		speakers:    speakers,
	}
	return part, managedSRTOK
}

func managedGroupTimingValid(parts []managedScanPart, group managedScanGroup, in editorial.Input) bool {
	if len(group) < 1 || len(group) > editorial.MaxTranscriptParts {
		return false
	}
	sessionStart := in.Start.UTC().Round(0)
	startDelta := parts[group[0]].start.Sub(sessionStart)
	if startDelta < -30*time.Minute || startDelta > 30*time.Minute {
		return false
	}
	duration := time.Duration(in.DurationMinutes) * time.Minute
	endDelta := parts[group[len(group)-1]].end.Sub(sessionStart)
	return endDelta >= duration-90*time.Minute && endDelta <= duration+120*time.Minute
}

func managedGroupChainValid(parts []managedScanPart, group managedScanGroup) bool {
	for i, index := range group {
		if index < 0 || index >= len(parts) {
			return false
		}
		if i == 0 {
			continue
		}
		current := parts[index]
		previous := parts[group[i-1]]
		if !current.start.After(previous.start) || current.start.Before(previous.end) {
			return false
		}
	}
	return true
}

func managedPartCompetes(a, b managedScanPart) bool {
	if a.start.Equal(b.start) {
		return true
	}
	return a.start.Before(b.end) && b.start.Before(a.end)
}

func managedSRTPartsOnly(parts []managedScanPart) bool {
	for _, part := range parts {
		if part.format != "srt" {
			return false
		}
	}
	return true
}

func managedCompetingSingles(parts []managedScanPart, in editorial.Input) bool {
	if len(parts) < 2 || len(parts) > managedScanMaxCandidates {
		return false
	}
	for i := range parts {
		if !managedGroupTimingValid(parts, managedScanGroup{i}, in) {
			return false
		}
		for j := i + 1; j < len(parts); j++ {
			if !managedPartCompetes(parts[i], parts[j]) {
				return false
			}
		}
	}
	return true
}

func managedGroupSpeakers(parts []managedScanPart, group managedScanGroup) ([]editorial.RecordingSpeaker, bool) {
	var order []string
	ids := make(map[string]map[string]bool)
	for _, index := range group {
		for _, speaker := range parts[index].speakers {
			if _, seen := ids[speaker.Label]; !seen {
				order = append(order, speaker.Label)
				ids[speaker.Label] = make(map[string]bool)
			}
			if speaker.SuggestedID != "" {
				ids[speaker.Label][speaker.SuggestedID] = true
			}
		}
	}
	if len(order) == 0 || len(order) > 48 {
		return nil, false
	}
	speakers := make([]editorial.RecordingSpeaker, 0, len(order))
	for _, label := range order {
		voice := editorial.RecordingSpeaker{Label: label}
		if set := ids[label]; len(set) == 1 {
			for id := range set {
				voice.SuggestedID = id
			}
		}
		speakers = append(speakers, voice)
	}
	return speakers, true
}

func buildManagedScanCandidates(parts []managedScanPart, in editorial.Input) ([]editorial.RecordingCandidate, bool) {
	if len(parts) == 0 || len(parts) > 16 {
		return nil, false
	}
	var groups []managedScanGroup
	if len(parts) == 1 {
		single := managedScanGroup{0}
		if !managedGroupTimingValid(parts, single, in) {
			return nil, false
		}
		groups = []managedScanGroup{single}
	} else {
		chain := make(managedScanGroup, len(parts))
		for i := range chain {
			chain[i] = i
		}
		if len(parts) <= editorial.MaxTranscriptParts && managedSRTPartsOnly(parts) &&
			managedGroupChainValid(parts, chain) && managedGroupTimingValid(parts, chain, in) {
			groups = []managedScanGroup{chain}
		} else if managedCompetingSingles(parts, in) {
			groups = make([]managedScanGroup, len(parts))
			for i := range parts {
				groups[i] = managedScanGroup{i}
			}
		} else {
			return nil, false
		}
	}
	candidates := make([]editorial.RecordingCandidate, 0, len(groups))
	for _, group := range groups {
		speakers, ok := managedGroupSpeakers(parts, group)
		if !ok {
			return nil, false
		}
		candidate := editorial.RecordingCandidate{Speakers: speakers}
		if len(group) == 1 {
			part := parts[group[0]]
			candidate.Digest = part.digestHex
			candidate.Identity = part.identity
		} else {
			candidate.Parts = make([]editorial.RecordingPart, 0, len(group))
			for _, index := range group {
				part := parts[index]
				candidate.Parts = append(candidate.Parts, editorial.RecordingPart{
					Digest: part.digestHex, Identity: part.identity,
				})
			}
		}
		candidates = append(candidates, candidate)
	}
	result := editorial.ScanResult{Candidates: candidates}
	if !editorial.ValidScanResult(result) {
		return nil, false
	}
	return candidates, true
}

func managedDerivedRecordingID(parts []editorial.TranscriptPartInfo) string {
	hash := sha256.New()
	for _, part := range parts {
		_, _ = io.WriteString(hash, part.RecordingID)
		_, _ = io.WriteString(hash, "\x00")
		_, _ = io.WriteString(hash, part.Digest)
		_, _ = io.WriteString(hash, "\n")
	}
	return "derived-multipart-" + hex.EncodeToString(hash.Sum(nil))
}

func formatManagedSRTTime(value time.Duration) (string, error) {
	if value < 0 {
		return "", errors.New("negative transcript time")
	}
	ms := int64(value / time.Millisecond)
	hours := ms / (60 * 60 * 1000)
	ms %= 60 * 60 * 1000
	minutes := ms / (60 * 1000)
	ms %= 60 * 1000
	seconds := ms / 1000
	millis := ms % 1000
	return fmt.Sprintf("%02d:%02d:%02d,%03d", hours, minutes, seconds, millis), nil
}

type managedCaptionArchiveEntry struct {
	name string
	body []byte
}

func buildManagedCaptionZip(entries []managedCaptionArchiveEntry) ([]byte, error) {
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

func managedDerivedInfo(in editorial.Input, mapping map[string]string, timeline editorial.TranscriptTimeline, labels []string) (string, error) {
	if timeline.Start.IsZero() || !validPrivateCaptionSnowflake(in.GuildID) || !validPrivateCaptionSnowflake(in.RecordingChannelID) {
		return "", errors.New("derived transcript metadata invalid")
	}
	gmCount := 0
	var gm editorial.CastMember
	for _, member := range in.Cast {
		if member.IsGM {
			gm = member
			gmCount++
		}
	}
	if gmCount != 1 || gm.DiscordID != in.GMID || !validPrivateCaptionSnowflake(gm.DiscordID) ||
		!validEditorialModelLabel(gm.Character, 200) {
		return "", errors.New("derived transcript cast invalid")
	}
	var info strings.Builder
	info.WriteString("Recording ID: " + managedDerivedRecordingID(timeline.Parts) + "\n")
	info.WriteString("Guild: Derived multipart transcript (" + in.GuildID + ")\n")
	info.WriteString("Channel: Derived multipart transcript (" + in.RecordingChannelID + ")\n")
	info.WriteString("Requester: " + gm.Character + " (" + gm.DiscordID + ")\n")
	info.WriteString("Start Time: " + timeline.Start.UTC().Format(time.RFC3339Nano) + "\n")
	info.WriteString("Tracks:\n")
	for _, label := range labels {
		info.WriteString(label + " (" + mapping[label] + ")\n")
	}
	return info.String(), nil
}

func buildManagedMultipartArchive(in editorial.Input, mapping map[string]string, timeline editorial.TranscriptTimeline) ([]byte, error) {
	if len(timeline.Cues) == 0 || len(timeline.Parts) < 2 || len(timeline.Parts) > editorial.MaxTranscriptParts || len(mapping) == 0 {
		return nil, errors.New("derived transcript invalid")
	}
	labels := make([]string, 0, len(mapping))
	idToLabel := make(map[string]string, len(mapping))
	seenIDs := make(map[string]bool, len(mapping))
	for label, id := range mapping {
		if !validEditorialModelLabel(label, 200) || !validPrivateCaptionSnowflake(id) || seenIDs[id] {
			return nil, errors.New("derived transcript mapping invalid")
		}
		seenIDs[id] = true
		labels = append(labels, label)
		idToLabel[id] = label
	}
	sort.Strings(labels)
	seenBases := make(map[string]bool, len(labels))
	for _, label := range labels {
		base := strings.ToLower(strings.TrimSuffix(label, "#0"))
		if seenBases[base] {
			return nil, errors.New("derived transcript track collision")
		}
		seenBases[base] = true
	}
	var srt strings.Builder
	for i, cue := range timeline.Cues {
		label, ok := idToLabel[cue.DiscordID]
		if !ok || label != cue.Speaker || mapping[cue.Speaker] != cue.DiscordID {
			return nil, errors.New("derived transcript cue mapping invalid")
		}
		if cue.Start < 0 || cue.End < cue.Start || strings.TrimSpace(cue.Text) == "" {
			return nil, errors.New("derived transcript cue invalid")
		}
		start, err := formatManagedSRTTime(cue.Start)
		if err != nil {
			return nil, err
		}
		end, err := formatManagedSRTTime(cue.End)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&srt, "%d\n%s --> %s\n", i+1, start, end)
		text := cue.Text
		if before, after, found := strings.Cut(text, "\n"); found {
			srt.WriteString(label + ": " + before + "\n" + after)
		} else {
			srt.WriteString(label + ": " + text)
		}
		srt.WriteString("\n\n")
	}
	info, err := managedDerivedInfo(in, mapping, timeline, labels)
	if err != nil {
		return nil, err
	}
	provenanceMapping := make(map[string]string, len(mapping))
	for label, id := range mapping {
		provenanceMapping[label] = id
	}
	provenance, err := json.Marshal(managedDerivedProvenanceInfo{
		TranscriptTimeline: timeline,
		Mapping:            provenanceMapping,
	})
	if err != nil {
		return nil, errors.New("derived transcript provenance failed")
	}
	return buildManagedCaptionZip([]managedCaptionArchiveEntry{
		{editorialCaptionsInfoPath, []byte(info)},
		{managedDerivedSRTPath, []byte(srt.String())},
		{managedDerivedProvenance, provenance},
	})
}

func mappingEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for label, id := range a {
		if b[label] != id {
			return false
		}
	}
	return true
}

func validateManagedMultipartArchive(data []byte, wantParts []editorial.RecordingPart, wantMapping map[string]string, in editorial.Input) (managedDerivedProvenanceInfo, error) {
	var provenance managedDerivedProvenanceInfo
	if len(wantParts) < 2 || len(wantParts) > editorial.MaxTranscriptParts || len(wantMapping) == 0 {
		return provenance, errors.New("derived transcript identity invalid")
	}
	if int64(len(data)) > editorialArchiveLimit || len(data) == 0 {
		return provenance, errors.New("derived transcript archive invalid")
	}
	source, err := editorial.ParseCaptionArchive(bytes.NewReader(data), int64(len(data)))
	if err != nil || source.Format != "srt" {
		return provenance, errors.New("derived transcript archive invalid")
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return provenance, errors.New("derived transcript archive invalid")
	}
	expected := map[string]bool{
		editorialCaptionsInfoPath: true,
		managedDerivedSRTPath:     true,
		managedDerivedProvenance:  true,
	}
	seen := make(map[string]bool, len(expected))
	var provenanceRaw []byte
	for _, entry := range reader.File {
		if entry.FileInfo().IsDir() || !expected[entry.Name] || seen[entry.Name] {
			return provenance, errors.New("derived transcript archive invalid")
		}
		seen[entry.Name] = true
		if entry.Name == managedDerivedProvenance {
			if entry.UncompressedSize64 > uint64(managedDerivedProvisionMax) {
				return provenance, errors.New("derived transcript provenance invalid")
			}
			part, openErr := entry.Open()
			if openErr != nil {
				return provenance, errors.New("derived transcript provenance invalid")
			}
			provenanceRaw, openErr = io.ReadAll(io.LimitReader(part, managedDerivedProvisionMax+1))
			_ = part.Close()
			if openErr != nil || len(provenanceRaw) == 0 || int64(len(provenanceRaw)) > managedDerivedProvisionMax {
				return provenance, errors.New("derived transcript provenance invalid")
			}
		}
	}
	if len(seen) != len(expected) || len(provenanceRaw) == 0 {
		return provenance, errors.New("derived transcript archive invalid")
	}
	if err := json.Unmarshal(provenanceRaw, &provenance); err != nil {
		return provenance, errors.New("derived transcript provenance invalid")
	}
	if !mappingEqual(provenance.Mapping, wantMapping) {
		return provenance, errors.New("derived transcript mapping mismatch")
	}
	if len(provenance.Parts) != len(wantParts) || len(provenance.Cues) == 0 || provenance.Start.IsZero() || !provenance.End.After(provenance.Start) {
		return provenance, errors.New("derived transcript provenance invalid")
	}
	partByDigest := make(map[string]string, len(wantParts))
	for i, part := range provenance.Parts {
		want := wantParts[i]
		if part.Digest != want.Digest || part.RecordingID == "" || digest(part.RecordingID) != want.Identity ||
			part.Start.IsZero() || !part.End.After(part.Start) || part.CueCount < 1 {
			return provenance, errors.New("derived transcript part mismatch")
		}
		if i == 0 {
			if !part.Start.Equal(provenance.Start) {
				return provenance, errors.New("derived transcript start invalid")
			}
		} else {
			previous := provenance.Parts[i-1]
			if !part.Start.After(previous.Start) || part.Start.Before(previous.End) || part.Offset != part.Start.Sub(provenance.Start) {
				return provenance, errors.New("derived transcript parts invalid")
			}
		}
		if part.Offset != part.Start.Sub(provenance.Start) {
			return provenance, errors.New("derived transcript offset invalid")
		}
		partByDigest[part.Digest] = part.RecordingID
	}
	if source.Info.RecordingID != managedDerivedRecordingID(provenance.Parts) ||
		!source.Info.StartTime.Equal(provenance.Start) ||
		source.Info.Guild.ID != in.GuildID || source.Info.Channel.ID != in.RecordingChannelID ||
		len(source.Info.Tracks) != len(wantMapping) || len(source.Cues) != len(provenance.Cues) {
		return provenance, errors.New("derived transcript metadata mismatch")
	}
	seenTrackIDs := make(map[string]bool, len(wantMapping))
	seenTrackNames := make(map[string]bool, len(wantMapping))
	seenBaseNames := make(map[string]bool, len(wantMapping))
	for _, track := range source.Info.Tracks {
		if !validEditorialModelLabel(track.Name, 200) || !validPrivateCaptionSnowflake(track.ID) ||
			wantMapping[track.Name] != track.ID || seenTrackIDs[track.ID] || seenTrackNames[track.Name] {
			return provenance, errors.New("derived transcript track invalid")
		}
		base := strings.ToLower(strings.TrimSuffix(track.Name, "#0"))
		if seenBaseNames[base] {
			return provenance, errors.New("derived transcript track collision")
		}
		seenBaseNames[base] = true
		seenTrackIDs[track.ID] = true
		seenTrackNames[track.Name] = true
	}
	for i, cue := range source.Cues {
		item := provenance.Cues[i]
		if cue.Number != strconv.Itoa(i+1) || cue.Start != item.Start || cue.End != item.End ||
			cue.Speaker == "" || cue.Speaker != item.Speaker || strings.TrimSpace(cue.Text) == "" || cue.Text != item.Text {
			return provenance, errors.New("derived transcript cue mismatch")
		}
		if wantMapping[cue.Speaker] != item.DiscordID || !seenTrackIDs[item.DiscordID] {
			return provenance, errors.New("derived transcript cue mapping invalid")
		}
		originalID, ok := partByDigest[item.Origin.Digest]
		if !ok || originalID != item.Origin.RecordingID {
			return provenance, errors.New("derived transcript cue provenance invalid")
		}
	}
	for _, gap := range provenance.Gaps {
		if gap.End <= gap.Start || gap.StartUTC.IsZero() || gap.EndUTC.IsZero() {
			return provenance, errors.New("derived transcript gap invalid")
		}
		for _, cue := range provenance.Cues {
			if cue.Start < gap.End && gap.Start < cue.End {
				return provenance, errors.New("derived transcript cue overlaps gap")
			}
		}
	}
	natural, err := editorial.ResolveSpeakers(source, nil)
	if err != nil {
		return provenance, errors.New("derived transcript speaker invalid")
	}
	for label, id := range wantMapping {
		if match, ok := natural[label]; ok && match.ID != id {
			return provenance, errors.New("derived transcript speaker conflict")
		}
	}
	resolved, err := editorial.ResolveSpeakers(source, wantMapping)
	if err != nil || len(resolved) != len(wantMapping) {
		return provenance, errors.New("derived transcript speaker invalid")
	}
	usedIDs := make(map[string]bool, len(resolved))
	for _, identity := range resolved {
		if usedIDs[identity.ID] || identity.ID != wantMapping[identity.Name] {
			return provenance, errors.New("derived transcript speaker invalid")
		}
		usedIDs[identity.ID] = true
	}
	if in.Start.IsZero() || in.DurationMinutes < 1 || in.DurationMinutes > 24*60 {
		return provenance, errors.New("derived transcript timing invalid")
	}
	startDelta := source.Info.StartTime.Sub(in.Start)
	if startDelta < -30*time.Minute || startDelta > 30*time.Minute {
		return provenance, errors.New("derived transcript timing invalid")
	}
	var maxEnd time.Duration
	for _, cue := range source.Cues {
		if cue.End > maxEnd {
			maxEnd = cue.End
		}
	}
	duration := time.Duration(in.DurationMinutes) * time.Minute
	if maxEnd < duration-startDelta-90*time.Minute || maxEnd > duration-startDelta+120*time.Minute {
		return provenance, errors.New("derived transcript timing invalid")
	}
	return provenance, nil
}

func (w *worker) ensureManagedDerivedDir(rootPath string) (string, error) {
	abs := filepath.Join(rootPath, managedDerivedDir)
	info, err := w.root.Lstat(managedDerivedDir)
	if errors.Is(err, os.ErrNotExist) {
		if err := w.root.Mkdir(managedDerivedDir, 0o700); err != nil {
			return "", errors.New("managed derived directory unavailable")
		}
		if err := syncWorkerDir(w.root, "."); err != nil {
			return "", errors.New("managed derived directory unavailable")
		}
		info, err = w.root.Lstat(managedDerivedDir)
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", errors.New("managed derived directory invalid")
	}
	if err := requireOwnerOnly(info, "managed derived directory"); err != nil {
		return "", errors.New("managed derived directory invalid")
	}
	if err := editorialPrivateDir(rootPath, abs, true); err != nil {
		return "", errors.New("managed derived directory invalid")
	}
	return abs, nil
}

func (w *worker) persistManagedDerivedArchive(rootPath string, archive []byte) (string, string, error) {
	if len(archive) == 0 || int64(len(archive)) > editorialArchiveLimit {
		return "", "", errors.New("managed derived archive invalid")
	}
	sum := sha256.Sum256(archive)
	digestHex := hex.EncodeToString(sum[:])
	dirAbs, err := w.ensureManagedDerivedDir(rootPath)
	if err != nil {
		return "", "", err
	}
	name := digestHex + ".zip"
	rel := path.Join(managedDerivedDir, name)
	abs := filepath.Join(dirAbs, name)
	if _, err := w.root.Lstat(rel); err == nil {
		data, readErr := readManagedPrivateFile(abs, editorialArchiveLimit)
		if readErr != nil {
			return "", "", errors.New("managed derived archive invalid")
		}
		existing := sha256.Sum256(data)
		if hex.EncodeToString(existing[:]) != digestHex {
			return "", "", errors.New("managed derived archive invalid")
		}
		return abs, digestHex, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", errors.New("managed derived archive unavailable")
	}
	tempID, err := newRequestID()
	if err != nil {
		return "", "", err
	}
	tempRel := path.Join(managedDerivedDir, ".tmp-"+tempID)
	tempAbs := filepath.Join(rootPath, filepath.FromSlash(tempRel))
	out, err := w.root.OpenFile(tempRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", "", errors.New("managed derived archive unavailable")
	}
	kept := false
	defer func() {
		if !kept {
			_ = out.Close()
			_ = w.root.Remove(tempRel)
		}
	}()
	if _, err := out.Write(archive); err != nil {
		return "", "", errors.New("managed derived archive write failed")
	}
	if err := out.Sync(); err != nil {
		return "", "", errors.New("managed derived archive sync failed")
	}
	if err := out.Close(); err != nil {
		return "", "", errors.New("managed derived archive close failed")
	}
	if err := os.Link(tempAbs, abs); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return "", "", errors.New("managed derived archive publish failed")
		}
		data, readErr := readManagedPrivateFile(abs, editorialArchiveLimit)
		if readErr != nil {
			return "", "", errors.New("managed derived archive invalid")
		}
		existing := sha256.Sum256(data)
		if hex.EncodeToString(existing[:]) != digestHex {
			return "", "", errors.New("managed derived archive invalid")
		}
	} else {
		kept = true
	}
	if err := w.root.Remove(tempRel); err != nil {
		if kept {
			_ = w.root.Remove(rel)
			_ = syncWorkerDir(w.root, managedDerivedDir)
		}
		return "", "", errors.New("managed derived archive cleanup failed")
	}
	if err := syncWorkerDir(w.root, managedDerivedDir); err != nil {
		return "", "", errors.New("managed derived archive sync failed")
	}
	return abs, digestHex, nil
}

func (w *worker) loadManagedStagedDerivedArchive(rootPath, runID string) (string, []byte, string, error) {
	if rootPath == "" || !validEditorialModelDigest(runID) {
		return "", nil, "", errors.New("staged archive invalid")
	}
	rel := path.Join(modelStateDir, runID, runID+".zip")
	abs := filepath.Join(rootPath, filepath.FromSlash(rel))
	if err := editorialInputFile(rootPath, abs, editorialArchiveLimit); err != nil {
		return "", nil, "", errors.New("staged archive invalid")
	}
	data, err := readManagedPrivateFile(abs, editorialArchiveLimit)
	if err != nil {
		return "", nil, "", err
	}
	sum := sha256.Sum256(data)
	return abs, data, hex.EncodeToString(sum[:]), nil
}

func (w *worker) prepareManagedMultipartClaim(ctx context.Context, rootPath string, claim *editorial.Claim, selection editorial.RecordingSelection, mapping map[string]string, in editorial.Input) (string, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !claim.Resume {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		transcript := make([]editorial.TranscriptPart, 0, len(selection.Parts))
		scanned := make([]managedScanPart, 0, len(selection.Parts))
		for _, want := range selection.Parts {
			expectedPath := filepath.Join(rootPath, managedSpoolDir, want.Digest+".zip")
			verified, err := w.verifyManagedSpool(ctx, rootPath, want.Digest)
			if err != nil || verified != expectedPath {
				return "", "", errors.New("multipart source invalid")
			}
			source, err := parseManagedCaptionFile(verified)
			if err != nil || source.Format != "srt" || digest(source.Info.RecordingID) != want.Identity {
				return "", "", errors.New("multipart source invalid")
			}
			scan, status := inspectManagedSRTPart(verified, want.Digest, in)
			if status != managedSRTOK || scan.digestHex != want.Digest || scan.identity != want.Identity || scan.format != "srt" {
				return "", "", errors.New("multipart source invalid")
			}
			scanned = append(scanned, scan)
			transcript = append(transcript, editorial.TranscriptPart{Digest: want.Digest, Source: source})
		}
		group := make(managedScanGroup, len(scanned))
		for i := range group {
			group[i] = i
		}
		speakers, ok := managedGroupSpeakers(scanned, group)
		if !ok {
			return "", "", errors.New("multipart speakers invalid")
		}
		candidate := editorial.RecordingCandidate{
			Parts:    append([]editorial.RecordingPart(nil), selection.Parts...),
			Speakers: speakers,
		}
		if !editorial.MatchesCandidate(selection, candidate, in.Cast) {
			return "", "", errors.New("multipart selection invalid")
		}
		timeline, err := editorial.StitchTranscript(transcript, in)
		if err != nil || len(timeline.Parts) != len(selection.Parts) {
			return "", "", errors.New("multipart transcript invalid")
		}
		for i, part := range timeline.Parts {
			want := selection.Parts[i]
			if part.Digest != want.Digest || digest(part.RecordingID) != want.Identity {
				return "", "", errors.New("multipart order invalid")
			}
		}
		archive, err := buildManagedMultipartArchive(in, mapping, timeline)
		if err != nil {
			return "", "", err
		}
		if _, err := validateManagedMultipartArchive(archive, selection.Parts, mapping, in); err != nil {
			return "", "", err
		}
		return w.persistManagedDerivedArchive(rootPath, archive)
	}
	archivePath, data, archiveDigest, err := w.loadManagedStagedDerivedArchive(rootPath, claim.ID)
	if err != nil {
		return "", "", err
	}
	if _, err := validateManagedMultipartArchive(data, selection.Parts, mapping, in); err != nil {
		return "", "", err
	}
	return archivePath, archiveDigest, nil
}
