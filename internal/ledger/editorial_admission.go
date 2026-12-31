// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"gm-ledger/internal/editorial"
)

const editorialManagedHeader = "X-Ledger-Editorial-Managed"

func editorialRecordingConflict() error {
	return &apiError{status: http.StatusConflict, code: "recording_conflict"}
}

func sameRecordingParts(a, b []editorial.RecordingPart) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sameRecordingSelection(a, b editorial.RecordingSelection) bool {
	if a.Digest != b.Digest || a.Identity != b.Identity ||
		!sameRecordingParts(a.Parts, b.Parts) || len(a.Mapping) != len(b.Mapping) {
		return false
	}
	for label, id := range a.Mapping {
		other, ok := b.Mapping[label]
		if !ok || other != id {
			return false
		}
	}
	return true
}

func (a App) editorialManagedClaim(r *http.Request) (bool, bool) {
	values := r.Header.Values(editorialManagedHeader)
	if len(values) == 0 {
		return false, true
	}
	if !a.ManagedEditorial || len(values) != 1 || values[0] != "1" {
		return false, false
	}
	if len(r.Header.Values(editorialModeHeader)) != 0 ||
		len(r.Header.Values(editorialCampaignHeader)) != 0 ||
		len(r.Header.Values(editorialSlotHeader)) != 0 {
		return false, false
	}
	return true, true
}

func recordingCandidateIdentities(candidate editorial.RecordingCandidate) []string {
	if len(candidate.Parts) > 0 {
		identities := make([]string, len(candidate.Parts))
		for i, part := range candidate.Parts {
			identities[i] = part.Identity
		}
		return identities
	}
	return []string{candidate.Identity}
}

func recordingSelectionIdentities(selection editorial.RecordingSelection) []string {
	if len(selection.Parts) > 0 {
		identities := make([]string, len(selection.Parts))
		for i, part := range selection.Parts {
			identities[i] = part.Identity
		}
		return identities
	}
	return []string{selection.Identity}
}

func recordingSelectionMatchesCandidate(selection editorial.RecordingSelection, candidate editorial.RecordingCandidate) bool {
	if len(selection.Parts) > 0 || len(candidate.Parts) > 0 {
		return len(selection.Parts) > 0 && len(candidate.Parts) > 0 &&
			sameRecordingParts(selection.Parts, candidate.Parts)
	}
	return selection.Digest == candidate.Digest && selection.Identity == candidate.Identity
}

func admitManagedEditorialSelection(
	ctx context.Context,
	tx *sql.Tx,
	input editorial.Input,
	campaignID, slotID string,
	revision int64,
	selection editorial.RecordingSelection,
) (editorial.Input, error) {
	scan, err := readManagedScanResult(ctx, tx, campaignID, slotID, revision)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return editorial.Input{}, editorialUnavailable()
		}
		return editorial.Input{}, err
	}
	var candidate editorial.RecordingCandidate
	exactMatches := 0
	identityCounts := make(map[string]int)
	for _, item := range scan.Candidates {
		for _, identity := range recordingCandidateIdentities(item) {
			identityCounts[identity]++
		}
		if recordingSelectionMatchesCandidate(selection, item) {
			exactMatches++
			candidate = item
		}
	}
	if exactMatches != 1 {
		return editorial.Input{}, editorialUnavailable()
	}
	for _, identity := range recordingSelectionIdentities(selection) {
		if identityCounts[identity] != 1 {
			return editorial.Input{}, editorialUnavailable()
		}
	}
	if !editorial.MatchesCandidate(selection, candidate, input.Cast) {
		return editorial.Input{}, editorialUnavailable()
	}
	recording := selection
	if len(selection.Parts) > 0 {
		recording.Parts = append([]editorial.RecordingPart(nil), selection.Parts...)
	}
	if selection.Mapping != nil {
		recording.Mapping = make(map[string]string, len(selection.Mapping))
		for label, id := range selection.Mapping {
			recording.Mapping[label] = id
		}
	}
	input.Recording = &recording
	return input, nil
}

func managedRecordingParts(selection editorial.RecordingSelection) []editorial.RecordingPart {
	if len(selection.Parts) > 0 {
		return selection.Parts
	}
	return []editorial.RecordingPart{{Digest: selection.Digest, Identity: selection.Identity}}
}

func insertManagedRecording(
	ctx context.Context,
	tx *sql.Tx,
	runID, campaignID, slotID string,
	selection editorial.RecordingSelection,
) error {
	parts := managedRecordingParts(selection)
	if len(parts) < 1 || len(parts) > 8 {
		return editorialRecordingConflict()
	}
	var existing bool
	if err := tx.QueryRowContext(ctx, `
		select exists (select 1 from editorial_recording where run_id = $1)`, runID,
	).Scan(&existing); err != nil {
		return err
	}
	if existing {
		return editorialRecordingConflict()
	}
	var query strings.Builder
	query.WriteString(`insert into editorial_recording (run_id, campaign_id, slot_id, digest, identity, part_index) values `)
	args := []any{runID, campaignID, slotID}
	for i, part := range parts {
		if i > 0 {
			query.WriteByte(',')
		}
		fmt.Fprintf(&query, "($1,$2,$3,$%d,$%d,%d)", len(args)+1, len(args)+2, i)
		args = append(args, part.Digest, part.Identity)
	}
	query.WriteString(` on conflict do nothing`)
	result, err := tx.ExecContext(ctx, query.String(), args...)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != int64(len(parts)) {
		if _, err := tx.ExecContext(ctx, `delete from editorial_recording where run_id = $1`, runID); err != nil {
			return err
		}
		return editorialRecordingConflict()
	}
	return nil
}
