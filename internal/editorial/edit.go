// SPDX-License-Identifier: GPL-3.0-or-later

package editorial

import (
	"strings"
	"unicode/utf8"
)

type EditAction struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Revision    int    `json:"revision"`
	Replacement string `json:"replacement"`
}

type EditClaim struct {
	ID          string `json:"id"`
	RunID       string `json:"runId"`
	Kind        string `json:"kind"`
	Revision    int    `json:"revision"`
	Replacement string `json:"replacement"`
	Input       Input  `json:"input"`
}

type EditOutcome struct {
	Status string `json:"status"`
}

func (v *EditAction) UnmarshalJSON(data []byte) error {
	type plain EditAction
	var value plain
	if err := strictJSON(string(data), &value); err != nil {
		return err
	}
	*v = EditAction(value)
	return nil
}

func (v *EditClaim) UnmarshalJSON(data []byte) error {
	type plain EditClaim
	var value plain
	if err := strictJSON(string(data), &value); err != nil {
		return err
	}
	*v = EditClaim(value)
	return nil
}

func (v *EditOutcome) UnmarshalJSON(data []byte) error {
	type plain EditOutcome
	var value plain
	if err := strictJSON(string(data), &value); err != nil {
		return err
	}
	*v = EditOutcome(value)
	return nil
}

func ValidEditAction(action EditAction) bool {
	if !validManagedSHA256(action.ID) || !supportedPreviewKind(action.Kind) ||
		action.Revision < 1 {
		return false
	}
	return strings.TrimSpace(action.Replacement) != "" &&
		utf8.ValidString(action.Replacement) &&
		!strings.ContainsRune(action.Replacement, 0) &&
		len(action.Replacement) <= maxPreviewDraftBytes
}

func ValidEditOutcome(outcome EditOutcome) bool {
	switch outcome.Status {
	case "accepted", "held", "rejected", "uncertain":
		return true
	}
	return false
}
