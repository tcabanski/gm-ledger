// SPDX-License-Identifier: GPL-3.0-or-later

package editorial

import "unicode/utf8"

const (
	maxScanCandidates    = 8
	maxRecordingSpeakers = 48
	maxSpeakerLabelBytes = 200
)

type ScanRequest struct {
	ID         string `json:"id"`
	CampaignID string `json:"campaignId"`
	SlotID     string `json:"slotId"`
	Revision   int64  `json:"revision"`
	Attempt    int64  `json:"attempt"`
	Input      Input  `json:"input"`
}

// RecordingCandidate is produced by the worker. Digest is the lowercase
// SHA-256 of the exact archive bytes; Identity is the lowercase SHA-256 of the
// normalized Craig recording ID.
type RecordingCandidate struct {
	Digest   string             `json:"digest"`
	Identity string             `json:"identity"`
	Speakers []RecordingSpeaker `json:"speakers"`
}

type RecordingSpeaker struct {
	Label       string `json:"label"`
	SuggestedID string `json:"suggestedId,omitempty"`
}

type ScanResult struct {
	Candidates []RecordingCandidate `json:"candidates"`
	Reason     string               `json:"reason,omitempty"`
}

type RecordingSelection struct {
	Digest   string            `json:"digest"`
	Identity string            `json:"identity"`
	Mapping  map[string]string `json:"mapping"`
}

func (v *ScanRequest) UnmarshalJSON(data []byte) error {
	type plain ScanRequest
	var value plain
	if err := strictJSON(string(data), &value); err != nil {
		return err
	}
	*v = ScanRequest(value)
	return nil
}

func (v *RecordingCandidate) UnmarshalJSON(data []byte) error {
	type plain RecordingCandidate
	var value plain
	if err := strictJSON(string(data), &value); err != nil {
		return err
	}
	*v = RecordingCandidate(value)
	return nil
}

func (v *RecordingSpeaker) UnmarshalJSON(data []byte) error {
	type plain RecordingSpeaker
	var value plain
	if err := strictJSON(string(data), &value); err != nil {
		return err
	}
	*v = RecordingSpeaker(value)
	return nil
}

func (v *ScanResult) UnmarshalJSON(data []byte) error {
	type plain ScanResult
	var value plain
	if err := strictJSON(string(data), &value); err != nil {
		return err
	}
	*v = ScanResult(value)
	return nil
}

func (v *RecordingSelection) UnmarshalJSON(data []byte) error {
	type plain RecordingSelection
	var value plain
	if err := strictJSON(string(data), &value); err != nil {
		return err
	}
	*v = RecordingSelection(value)
	return nil
}

func validManagedSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func validManagedDiscordID(value string) bool {
	if len(value) < 17 || len(value) > 20 || value[0] == '0' {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

func validManagedSpeakerLabel(value string) bool {
	if value == "" || len(value) > maxSpeakerLabelBytes || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validRecordingCandidate(candidate RecordingCandidate) bool {
	if !validManagedSHA256(candidate.Digest) || !validManagedSHA256(candidate.Identity) ||
		len(candidate.Speakers) == 0 || len(candidate.Speakers) > maxRecordingSpeakers {
		return false
	}
	labels := make(map[string]bool, len(candidate.Speakers))
	for _, speaker := range candidate.Speakers {
		if !validManagedSpeakerLabel(speaker.Label) || labels[speaker.Label] {
			return false
		}
		if speaker.SuggestedID != "" && !validManagedDiscordID(speaker.SuggestedID) {
			return false
		}
		labels[speaker.Label] = true
	}
	return true
}

func ValidScanResult(result ScanResult) bool {
	if len(result.Candidates) == 0 {
		switch result.Reason {
		case "no_recording", "source_rejected", "ambiguous", "state_unavailable":
			return true
		}
		return false
	}
	if result.Reason != "" || len(result.Candidates) > maxScanCandidates {
		return false
	}
	digests := make(map[string]bool, len(result.Candidates))
	for _, candidate := range result.Candidates {
		if !validRecordingCandidate(candidate) || digests[candidate.Digest] {
			return false
		}
		digests[candidate.Digest] = true
	}
	return true
}

func ValidRecordingSelection(selection RecordingSelection) bool {
	if !validManagedSHA256(selection.Digest) || !validManagedSHA256(selection.Identity) ||
		len(selection.Mapping) == 0 || len(selection.Mapping) > maxRecordingSpeakers {
		return false
	}
	ids := make(map[string]bool, len(selection.Mapping))
	for label, id := range selection.Mapping {
		if !validManagedSpeakerLabel(label) || !validManagedDiscordID(id) || ids[id] {
			return false
		}
		ids[id] = true
	}
	return true
}

func MatchesCandidate(selection RecordingSelection, candidate RecordingCandidate, cast []CastMember) bool {
	if !ValidRecordingSelection(selection) || !validRecordingCandidate(candidate) ||
		selection.Digest != candidate.Digest || selection.Identity != candidate.Identity ||
		len(selection.Mapping) != len(candidate.Speakers) {
		return false
	}
	for _, speaker := range candidate.Speakers {
		id, ok := selection.Mapping[speaker.Label]
		if !ok || (speaker.SuggestedID != "" && id != speaker.SuggestedID) {
			return false
		}
	}
	if len(cast) == 0 {
		return false
	}
	castByID := make(map[string]CastMember, len(cast))
	gmID := ""
	gmCount := 0
	for _, member := range cast {
		if !validManagedDiscordID(member.DiscordID) {
			return false
		}
		if _, duplicate := castByID[member.DiscordID]; duplicate {
			return false
		}
		castByID[member.DiscordID] = member
		if member.IsGM {
			gmCount++
			gmID = member.DiscordID
		}
	}
	if gmCount != 1 {
		return false
	}
	spoke := make(map[string]bool, len(selection.Mapping))
	for _, id := range selection.Mapping {
		if _, active := castByID[id]; !active {
			return false
		}
		spoke[id] = true
	}
	if !spoke[gmID] {
		return false
	}
	players, speakingPlayers := 0, 0
	for _, member := range cast {
		if member.IsGM {
			continue
		}
		players++
		if spoke[member.DiscordID] {
			speakingPlayers++
		}
	}
	return players > 0 && speakingPlayers*2 > players
}
