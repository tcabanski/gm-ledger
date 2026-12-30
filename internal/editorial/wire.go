// SPDX-License-Identifier: GPL-3.0-or-later

package editorial

type Claim struct {
	ID      string `json:"id"`
	Attempt int64  `json:"attempt"`
	Input   Input  `json:"input"`
	Resume  bool   `json:"resume,omitempty"`
}

type Settlement struct {
	Attempt int64  `json:"attempt"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
}

type PreviewClaim struct {
	ID    string `json:"id"`
	RunID string `json:"runId"`
}

type PreviewResult struct {
	Edition *Edition `json:"edition"`
}

type LeaseRenewal struct {
	Attempt int64 `json:"attempt"`
}

const (
	StopHeader      = "X-Ledger-Editorial-Stop"
	StopHeaderValue = "1"
)

const PreviewJSONBytes = 512 << 10
