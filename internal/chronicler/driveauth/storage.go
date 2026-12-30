// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path internal/driveauth/storage.go (modified by tools/import-chronicler.py)

package driveauth

import (
	"time"
)

type credentials struct {
	ID     string `json:"client_id"`
	Secret string `json:"client_secret"`
}

type savedToken struct {
	ClientID     string    `json:"client_id"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	Expiry       time.Time `json:"expiry"`
}

const maxJSON = 1 << 20
