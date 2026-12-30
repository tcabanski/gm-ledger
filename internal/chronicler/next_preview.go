// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path next_preview.go (modified by tools/import-chronicler.py)
package chronicler

type nextPreviewField struct {
	Action   string `json:"action"`
	Current  string `json:"current"`
	Proposed string `json:"proposed"`
}

type nextPreview struct {
	State      string           `json:"state"`
	Number     *int             `json:"number,omitempty"`
	StartsAt   string           `json:"startsAt,omitempty"`
	Title      nextPreviewField `json:"title"`
	Teaser     nextPreviewField `json:"teaser"`
	Message    string           `json:"message,omitempty"`
	Token      string           `json:"token"`
	patch      SchedulerNextContent
	superseded bool
}
