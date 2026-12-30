// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path campaigns.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

const localPrefix = "local-"
const testLocalPrefix = "test-local-"

type Campaign struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	ObsidianFolder string `json:"obsidianFolder"`
	Roster         string `json:"roster"`
	GuildID        string `json:"guildId"`
	NotesChannelID string `json:"notesChannelId"`
	NotesDelivery  bool   `json:"notesDelivery"`
	FoundryWorld   string `json:"foundryWorld"`
	FoundryPosting bool   `json:"foundryPosting"`
	Revision       int    `json:"revision"`
}

func localNamespace(id string) bool {
	return strings.HasPrefix(id, localPrefix) || strings.HasPrefix(id, testLocalPrefix)
}

func localID(id string) bool {
	if !strings.HasPrefix(id, localPrefix) || len(id) != len(localPrefix)+32 {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(id, localPrefix))
	return err == nil
}

func (a *App) localCampaign(id string) (Campaign, error) {
	var c Campaign
	if !localID(id) {
		return c, errors.New("Not a local campaign ID")
	}
	var b []byte
	if err := a.db.QueryRow(`SELECT body FROM local_campaigns WHERE id=?`, id).Scan(&b); err != nil {
		return c, err
	}
	return c, json.Unmarshal(b, &c)
}

func snowflake(s string) bool {
	n, err := strconv.ParseUint(s, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == s
}
