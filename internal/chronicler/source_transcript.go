// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path source_transcript.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"regexp"
	"strings"
)

type transcriptWitnessError struct {
	name   string
	line   int
	reason string
}

// No subtitle or Markdown markup decoding: proof compares literal words and
// explicit labels, not what an exporter might have meant by them.
var transcriptLabel = regexp.MustCompile(`^([\pL\pN][\pL\pM\pN\p{Zs}\t._'’()-]*):[\p{Zs}\t]+(\S.*)$`)
var transcriptTiming = regexp.MustCompile(`^(\d{2,6}:[0-5]\d:[0-5]\d,\d{3})[ \t]+-->[ \t]+(\d{2,6}:[0-5]\d:[0-5]\d,\d{3})$`)

type transcriptStream struct {
	strings.Builder
	speaker string
}
