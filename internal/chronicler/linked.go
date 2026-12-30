// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path linked.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"strings"
)

func linkedID(id string) bool {
	return integrationID(id) && !localNamespace(id) && !strings.HasPrefix(id, "private-") && !strings.HasPrefix(id, "test-")
}

type linkedSession struct {
	ID     string `json:"id"`
	Number int    `json:"number"`
	Date   string `json:"date"`
	Title  string `json:"title"`
}

type linkedFrozen struct {
	campaign SchedulerCampaign
	workflow SchedulerWorkflow
	settings CampaignSettings
	cast     []CastMember
	slot     SchedulerSession
}
