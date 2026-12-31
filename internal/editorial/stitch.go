// SPDX-License-Identifier: GPL-3.0-or-later

package editorial

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	MaxTranscriptParts = 8
	MaxTranscriptCues  = MaxCaptionCues
)

// TranscriptPart is one already-read, verified Craig SRT archive part. Digest
// is the exact original archive SHA-256. Source is never modified.
type TranscriptPart struct {
	Digest string `json:"digest"`
	Source Source `json:"source"`
}

type TranscriptPartInfo struct {
	RecordingID string        `json:"recordingID"`
	Digest      string        `json:"digest"`
	Start       time.Time     `json:"start"`
	End         time.Time     `json:"end"`
	Offset      time.Duration `json:"offset"`
	CueCount    int           `json:"cueCount"`
}

// TranscriptCueOrigin retains the exact parsed cue and its original part.
type TranscriptCueOrigin struct {
	RecordingID string        `json:"recordingID"`
	Digest      string        `json:"digest"`
	Number      string        `json:"number"`
	Start       time.Duration `json:"start"`
	End         time.Duration `json:"end"`
	Raw         string        `json:"raw"`
}

type TranscriptCue struct {
	Start     time.Duration       `json:"start"`
	End       time.Duration       `json:"end"`
	StartUTC  time.Time           `json:"startUTC"`
	EndUTC    time.Time           `json:"endUTC"`
	Speaker   string              `json:"speaker"`
	DiscordID string              `json:"discordID"`
	Text      string              `json:"text"`
	Origin    TranscriptCueOrigin `json:"origin"`
}

type TranscriptGap struct {
	Start    time.Duration `json:"start"`
	End      time.Duration `json:"end"`
	StartUTC time.Time     `json:"startUTC"`
	EndUTC   time.Time     `json:"endUTC"`
}

// TranscriptTimeline is ordered from the earliest authoritative UTC part start.
// Cues and gaps are offsets from Start; gaps between parts are never cues.
type TranscriptTimeline struct {
	Start time.Time            `json:"start"`
	End   time.Time            `json:"end"`
	Parts []TranscriptPartInfo `json:"parts"`
	Cues  []TranscriptCue      `json:"cues"`
	Gaps  []TranscriptGap      `json:"gaps"`
}

type resolvedTranscriptPart struct {
	part  TranscriptPart
	start time.Time
	end   time.Time
	cues  []resolvedTranscriptCue
}

type resolvedTranscriptCue struct {
	cue       Cue
	discordID string
}

func canonicalUTC(value time.Time) time.Time {
	return value.UTC().Round(0)
}

func transcriptCast(in Input) (map[string]CastMember, error) {
	if len(in.Cast) == 0 {
		return nil, errors.New("active cast is required")
	}
	castByID := make(map[string]CastMember, len(in.Cast))
	gmCount := 0
	for _, member := range in.Cast {
		if strings.TrimSpace(member.Character) == "" {
			return nil, errors.New("invalid cast character name")
		}
		if !numericID(member.DiscordID) {
			return nil, errors.New("invalid cast Discord ID")
		}
		if _, duplicate := castByID[member.DiscordID]; duplicate {
			return nil, errors.New("duplicate cast Discord ID")
		}
		if member.IsGM {
			gmCount++
			if member.DiscordID != in.GMID {
				return nil, errors.New("GM ID does not match GM cast member")
			}
		}
		castByID[member.DiscordID] = member
	}
	if gmCount != 1 {
		return nil, errors.New("expected exactly one active GM")
	}
	return castByID, nil
}

func validTranscriptIdentity(identity Identity) bool {
	return strings.TrimSpace(identity.Name) != "" && numericID(identity.ID)
}

func transcriptTrackBase(name string) string {
	name = strings.TrimSpace(name)
	hash := strings.LastIndexByte(name, '#')
	if hash <= 0 || hash == len(name)-1 {
		return name
	}
	for i := hash + 1; i < len(name); i++ {
		if name[i] < '0' || name[i] > '9' {
			return name
		}
	}
	return strings.TrimSpace(name[:hash])
}

// resolveTranscriptSpeaker uses exact labels first, then a unique exact base
// label after a #N track number. It never guesses or fuzzy matches names.
func resolveTranscriptSpeaker(label string, tracks []Identity) (string, error) {
	if strings.TrimSpace(label) == "" {
		return "", errors.New("unknown speaker")
	}
	var matches []string
	for _, track := range tracks {
		if strings.EqualFold(label, track.Name) {
			matches = append(matches, track.ID)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return "", errors.New("ambiguous speaker")
	}
	base := transcriptTrackBase(label)
	for _, track := range tracks {
		if strings.EqualFold(base, transcriptTrackBase(track.Name)) {
			matches = append(matches, track.ID)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return "", errors.New("ambiguous speaker")
	}
	return "", errors.New("unknown speaker")
}

// StitchTranscript validates and joins verified Craig SRT restart parts into
// one deterministic timeline. It performs no IO and does not change inputs.
func StitchTranscript(parts []TranscriptPart, in Input) (TranscriptTimeline, error) {
	var empty TranscriptTimeline
	if len(parts) == 0 {
		return empty, errors.New("no transcript parts")
	}
	if len(parts) > MaxTranscriptParts {
		return empty, errors.New("transcript exceeds part limit")
	}
	if in.DurationMinutes < 1 || in.DurationMinutes > 1440 {
		return empty, errors.New("invalid session duration")
	}
	if in.Start.IsZero() {
		return empty, errors.New("invalid session start")
	}
	if !numericID(in.GMID) {
		return empty, errors.New("invalid GM ID")
	}
	if !numericID(in.GuildID) {
		return empty, errors.New("invalid guild ID")
	}
	if !numericID(in.RecordingChannelID) {
		return empty, errors.New("invalid recording channel ID")
	}
	castByID, err := transcriptCast(in)
	if err != nil {
		return empty, err
	}
	sessionStart := canonicalUTC(in.Start)

	resolved := make([]resolvedTranscriptPart, 0, len(parts))
	seenIDs := make(map[string]bool, len(parts))
	seenDigests := make(map[string]bool, len(parts))
	spoke := make(map[string]bool, len(in.Cast))
	totalCues := 0

	for _, part := range parts {
		if !validManagedSHA256(part.Digest) {
			return empty, errors.New("invalid transcript part digest")
		}
		source := part.Source
		if source.Format != "srt" {
			return empty, errors.New("transcript part must be SRT")
		}
		info := source.Info
		if !validRecordingID(info.RecordingID) {
			return empty, errors.New("invalid transcript part recording ID")
		}
		if info.StartTime.IsZero() {
			return empty, errors.New("missing transcript part start time")
		}
		if !validTranscriptIdentity(info.Guild) ||
			!validTranscriptIdentity(info.Channel) ||
			!validTranscriptIdentity(info.Requester) {
			return empty, errors.New("incomplete transcript part metadata")
		}
		if len(info.Tracks) == 0 {
			return empty, errors.New("missing recorded tracks")
		}
		if len(info.Tracks) > maxRecordingSpeakers {
			return empty, errors.New("too many recorded tracks")
		}
		if info.Guild.ID != in.GuildID {
			return empty, errors.New("recording guild mismatch")
		}
		if info.Channel.ID != in.RecordingChannelID {
			return empty, errors.New("recording channel mismatch")
		}
		if seenIDs[info.RecordingID] || seenDigests[part.Digest] {
			return empty, errors.New("duplicate or repacked transcript part")
		}
		seenIDs[info.RecordingID] = true
		seenDigests[part.Digest] = true

		trackIDs := make(map[string]bool, len(info.Tracks))
		for _, track := range info.Tracks {
			if strings.TrimSpace(track.Name) == "" || !numericID(track.ID) {
				return empty, errors.New("invalid recorded track")
			}
			if trackIDs[track.ID] {
				return empty, errors.New("duplicate recorded track")
			}
			if _, ok := castByID[track.ID]; !ok {
				return empty, errors.New("track does not match active cast")
			}
			trackIDs[track.ID] = true
		}

		if len(source.Cues) == 0 {
			return empty, errors.New("no transcript cues")
		}
		if len(source.Cues) > MaxTranscriptCues-totalCues {
			return empty, errors.New("transcript exceeds cue limit")
		}
		totalCues += len(source.Cues)
		next := resolvedTranscriptPart{
			part:  part,
			start: canonicalUTC(info.StartTime),
			cues:  make([]resolvedTranscriptCue, 0, len(source.Cues)),
		}
		seenNumbers := make(map[uint64]bool, len(source.Cues))
		var maxEnd time.Duration
		for i, cue := range source.Cues {
			number, numberErr := strconv.ParseUint(cue.Number, 10, 64)
			if numberErr != nil || number == 0 {
				return empty, fmt.Errorf("invalid source cue number cue %d", i+1)
			}
			if seenNumbers[number] {
				return empty, fmt.Errorf("invalid source cue number cue %d", i+1)
			}
			seenNumbers[number] = true
			if cue.Start < 0 || cue.End < cue.Start {
				return empty, fmt.Errorf("invalid cue timing at cue %d", i+1)
			}
			if strings.TrimSpace(cue.Text) == "" {
				return empty, fmt.Errorf("cue %d has empty text", i+1)
			}
			id, resolveErr := resolveTranscriptSpeaker(cue.Speaker, info.Tracks)
			if resolveErr != nil {
				return empty, fmt.Errorf("cue %d: %w", i+1, resolveErr)
			}
			if _, ok := castByID[id]; !ok {
				return empty, fmt.Errorf("cue %d has unknown speaker", i+1)
			}
			spoke[id] = true
			next.cues = append(next.cues, resolvedTranscriptCue{cue: cue, discordID: id})
			if cue.End > maxEnd {
				maxEnd = cue.End
			}
		}
		next.end = next.start.Add(maxEnd)
		resolved = append(resolved, next)
	}

	if !spoke[in.GMID] {
		return empty, errors.New("GM did not speak")
	}
	players, speakingPlayers := 0, 0
	for _, member := range in.Cast {
		if member.IsGM {
			continue
		}
		players++
		if spoke[member.DiscordID] {
			speakingPlayers++
		}
	}
	if players == 0 || speakingPlayers*2 <= players {
		return empty, errors.New("strict majority players must speak")
	}

	sort.SliceStable(resolved, func(i, j int) bool {
		return resolved[i].start.Before(resolved[j].start)
	})
	anchor := resolved[0].start
	timeline := TranscriptTimeline{
		Start: anchor,
		Parts: make([]TranscriptPartInfo, 0, len(resolved)),
		Cues:  make([]TranscriptCue, 0, totalCues),
		Gaps:  make([]TranscriptGap, 0),
	}
	timelineEnd := resolved[0].end
	for i, current := range resolved {
		if i > 0 {
			previous := resolved[i-1]
			if !current.start.After(previous.start) {
				return empty, errors.New("overlapping or competing transcript parts")
			}
			if current.start.Before(previous.end) {
				return empty, errors.New("overlapping transcript parts")
			}
			if current.start.After(previous.end) {
				timeline.Gaps = append(timeline.Gaps, TranscriptGap{
					Start:    previous.end.Sub(anchor),
					End:      current.start.Sub(anchor),
					StartUTC: previous.end,
					EndUTC:   current.start,
				})
			}
		}
		if current.end.After(timelineEnd) {
			timelineEnd = current.end
		}
		offset := current.start.Sub(anchor)
		for _, item := range current.cues {
			if offset > time.Duration(1<<63-1)-item.cue.End {
				return empty, errors.New("transcript timeline overflow")
			}
			cueStart := offset + item.cue.Start
			cueEnd := offset + item.cue.End
			timeline.Cues = append(timeline.Cues, TranscriptCue{
				Start:     cueStart,
				End:       cueEnd,
				StartUTC:  anchor.Add(cueStart),
				EndUTC:    anchor.Add(cueEnd),
				Speaker:   item.cue.Speaker,
				DiscordID: item.discordID,
				Text:      item.cue.Text,
				Origin: TranscriptCueOrigin{
					RecordingID: current.part.Source.Info.RecordingID,
					Digest:      current.part.Digest,
					Number:      item.cue.Number,
					Start:       item.cue.Start,
					End:         item.cue.End,
					Raw:         item.cue.Raw,
				},
			})
		}
		timeline.Parts = append(timeline.Parts, TranscriptPartInfo{
			RecordingID: current.part.Source.Info.RecordingID,
			Digest:      current.part.Digest,
			Start:       current.start,
			End:         current.end,
			Offset:      offset,
			CueCount:    len(current.cues),
		})
	}
	timeline.End = timelineEnd

	startDelta := anchor.Sub(sessionStart)
	if startDelta < -30*time.Minute || startDelta > 30*time.Minute {
		return empty, errors.New("recording start outside allowed window")
	}
	duration := time.Duration(in.DurationMinutes) * time.Minute
	endDelta := timelineEnd.Sub(sessionStart)
	if endDelta < duration-90*time.Minute || endDelta > duration+120*time.Minute {
		return empty, errors.New("last cue end outside allowed window")
	}
	return timeline, nil
}
