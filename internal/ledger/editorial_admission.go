// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"gm-ledger/internal/editorial"
)

const editorialManagedHeader = "X-Ledger-Editorial-Managed"

func editorialRecordingConflict() error {
	return &apiError{status: http.StatusConflict, code: "recording_conflict"}
}

func sameRecordingSelection(a, b editorial.RecordingSelection) bool {
	if a.Digest != b.Digest || a.Identity != b.Identity || len(a.Mapping) != len(b.Mapping) {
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
		return editorial.Input{}, editorialUnavailable()
	}
	var candidate editorial.RecordingCandidate
	identityMatches, exactMatches := 0, 0
	for _, item := range scan.Candidates {
		if item.Identity != selection.Identity {
			continue
		}
		identityMatches++
		if item.Digest == selection.Digest {
			exactMatches++
			candidate = item
		}
	}
	if identityMatches != 1 || exactMatches != 1 {
		return editorial.Input{}, editorialUnavailable()
	}
	if !editorial.MatchesCandidate(selection, candidate, input.Cast) {
		return editorial.Input{}, editorialUnavailable()
	}
	recording := selection
	input.Recording = &recording
	return input, nil
}

func insertManagedRecording(
	ctx context.Context,
	tx *sql.Tx,
	runID, campaignID, slotID string,
	selection editorial.RecordingSelection,
) error {
	result, err := tx.ExecContext(ctx, `
		insert into editorial_recording (run_id, campaign_id, slot_id, digest, identity)
		values ($1, $2, $3, $4, $5)
		on conflict do nothing`,
		runID, campaignID, slotID, selection.Digest, selection.Identity,
	)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return editorialRecordingConflict()
	}
	return nil
}
