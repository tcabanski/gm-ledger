// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"strings"
	"testing"

	"gm-ledger/internal/editorial"
)

func TestSameRecordingSelectionParts(t *testing.T) {
	parts := []editorial.RecordingPart{
		{Digest: strings.Repeat("c", 64), Identity: strings.Repeat("d", 64)},
		{Digest: strings.Repeat("e", 64), Identity: strings.Repeat("f", 64)},
	}
	selection := editorial.RecordingSelection{
		Parts: parts,
		Mapping: map[string]string{
			"GM": "12345678901234567",
		},
	}
	if !sameRecordingSelection(selection, selection) {
		t.Fatal("identical multipart selection rejected")
	}
	reordered := selection
	reordered.Parts = []editorial.RecordingPart{parts[1], parts[0]}
	if sameRecordingSelection(selection, reordered) {
		t.Fatal("reordered multipart selection accepted as identical")
	}
	changed := selection
	changed.Parts = []editorial.RecordingPart{parts[0]}
	if sameRecordingSelection(selection, changed) {
		t.Fatal("different multipart part count accepted as identical")
	}
}
