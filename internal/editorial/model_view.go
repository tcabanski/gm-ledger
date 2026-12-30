// SPDX-License-Identifier: GPL-3.0-or-later

package editorial

import (
	"math"
	"strings"
	"unicode/utf8"
)

const ModelViewJSONBytes = 8 << 10

type ModelViewClaim struct {
	ID string `json:"id"`
}

type ModelViewRole struct {
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort"`
}

type ModelViewCreativeDrafting struct {
	ReasoningEffort string   `json:"reasoningEffort"`
	Temperature     *float64 `json:"temperature"`
}

type ModelView struct {
	Revision         string                    `json:"revision"`
	Writing          ModelViewRole             `json:"writing"`
	AnalysisReview   ModelViewRole             `json:"analysisReview"`
	CreativeDrafting ModelViewCreativeDrafting `json:"creativeDrafting"`
}

type ModelViewResult struct {
	View *ModelView `json:"view"`
}

func (v *ModelViewClaim) UnmarshalJSON(data []byte) error {
	type plain ModelViewClaim
	var value plain
	if err := strictJSON(string(data), &value); err != nil {
		return err
	}
	*v = ModelViewClaim(value)
	return nil
}

func (v *ModelViewResult) UnmarshalJSON(data []byte) error {
	type plain ModelViewResult
	var value plain
	if err := strictJSON(string(data), &value); err != nil {
		return err
	}
	*v = ModelViewResult(value)
	return nil
}

func validModelViewAlias(value string) bool {
	if value == "" || len(value) > 200 || strings.TrimSpace(value) != value || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validModelViewEffort(value string) bool {
	switch value {
	case "", "low", "medium", "high":
		return true
	}
	return false
}

func validModelViewRole(role ModelViewRole) bool {
	return validModelViewAlias(role.Model) && validModelViewEffort(role.ReasoningEffort)
}

func ValidModelView(view *ModelView) bool {
	if view == nil || !validManagedSHA256(view.Revision) ||
		!validModelViewRole(view.Writing) || !validModelViewRole(view.AnalysisReview) ||
		!validModelViewEffort(view.CreativeDrafting.ReasoningEffort) ||
		view.CreativeDrafting.Temperature == nil {
		return false
	}
	temperature := *view.CreativeDrafting.Temperature
	if math.IsNaN(temperature) || math.IsInf(temperature, 0) || temperature < 0 || temperature > 2 {
		return false
	}
	return true
}
