// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path local_discord.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"errors"
)

const localDiscordReceiptName = "Standalone Discord"
const localDiscordAPI = "https://discord.com/api/v10"

var errLocalDiscordUncertain = errors.New("Standalone Discord delivery uncertain; reconcile manually before continuing, do not resend")
