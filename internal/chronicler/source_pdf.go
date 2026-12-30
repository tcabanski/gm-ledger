// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path source_pdf.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"bytes"
)

const maxSourcePages = 2000

type materialOutput struct {
	buf   bytes.Buffer
	limit int
}
