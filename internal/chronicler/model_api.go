// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path model_api.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"encoding/json"
)

var preferenceFormats = []string{"full", "snarky", "dramatic", "limerick", "cumulative", "teaser"}

const readOnlyModelSettingsMessage = "Update models.toml on the server to edit these settings."

type modelSettingsRequest struct {
	Revision         string          `json:"revision"`
	Models           *roleSettings   `json:"models,omitempty"`
	CreativeDrafting json.RawMessage `json:"creativeDrafting,omitempty"`
}

type modelsReadResponse struct {
	Revision         string                   `json:"revision"`
	Format           string                   `json:"format"`
	Models           *roleSettings            `json:"models,omitempty"`
	CreativeDrafting creativeDraftingSettings `json:"creativeDrafting"`
	Connections      []string                 `json:"connections"`
	Overrides        []ModelOverride          `json:"overrides,omitempty"`
}

type writingPreferencesResponse struct {
	Revision    string            `json:"revision"`
	Format      string            `json:"format"`
	Writable    bool              `json:"writable"`
	Preferences map[string]string `json:"preferences"`
	Inherited   map[string]string `json:"inherited"`
	Message     string            `json:"message,omitempty"`
}
