// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path creative_drafting.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"errors"
	"math"
)

const defaultCreativeDraftTemperature = 0.8

// CreativeDraftingConfig is the optional [creative_drafting] table. Empty
// reasoning_effort keeps each format writer's configured effort; a nil
// temperature uses defaultCreativeDraftTemperature.
type CreativeDraftingConfig struct {
	ReasoningEffort string   `toml:"reasoning_effort,omitempty"`
	Temperature     *float64 `toml:"temperature,omitempty"`
}

type creativeDraftingSettings struct {
	ReasoningEffort string   `json:"reasoningEffort"`
	Temperature     *float64 `json:"temperature"`
}

func cloneTemperature(value *float64) *float64 {
	if value == nil {
		return nil
	}
	v := *value
	return &v
}

func cloneCreativeDrafting(value *CreativeDraftingConfig) *CreativeDraftingConfig {
	if value == nil {
		return nil
	}
	return &CreativeDraftingConfig{ReasoningEffort: value.ReasoningEffort, Temperature: cloneTemperature(value.Temperature)}
}

func validCreativeTemperature(value *float64) bool {
	if value == nil {
		return true
	}
	v := *value
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 2
}

func validateCreativeDrafting(value *CreativeDraftingConfig) error {
	if value == nil {
		return nil
	}
	switch value.ReasoningEffort {
	case "", "low", "medium", "high":
	default:
		return errors.New("invalid creative drafting reasoning effort")
	}
	if !validCreativeTemperature(value.Temperature) {
		return errors.New("invalid creative drafting temperature")
	}
	return nil
}

// creativeDraftRoute returns an unexported, config-only copy of a format's
// normal writer at initial writing, keeping every other route untouched.
func (m *Models) creativeDraftRoute(kind string) ModelRoute {
	route := m.writerRoute(kind, 0)
	temperature := defaultCreativeDraftTemperature
	if value := m.CreativeDrafting; value != nil {
		if value.ReasoningEffort != "" {
			route.ReasoningEffort = value.ReasoningEffort
		}
		if value.Temperature != nil {
			temperature = *value.Temperature
		}
	}
	route.temperature = &temperature
	return route
}
