// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path source_import.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// SourceImport is a metadata-only selection from the campaign's source index or played history.
type SourceImport struct {
	Name, Path, Description, Role string
	Number                        int
}

var (
	sourceLinks    = regexp.MustCompile(`!?\[\[([^\]\n]+)\]\]|!?\[([^\]\n]+)\]\((<[^>\n]+>(?:\s+["'][^\n]*?["'])?|(?:[^()\n]|\([^()\n]*\))+)\)`)
	sourceNumbered = regexp.MustCompile(`^(\d{4}) - (.*)$`)
)

const transcriptSuffix = ".notes-transcript.md"

func protectedSourceLabel(label string) bool {
	return privateHistoryTitle(label) || backupFileTrailer(label)
}

func sourceSessionNumber(name, role string) (int, bool) {
	if !playedRole(role) || !strings.HasSuffix(name, ".md") {
		return 0, false
	}
	match := sourceNumbered.FindStringSubmatch(sourceFileStem(name))
	if match == nil || strings.TrimSpace(match[2]) == "" {
		return 0, false
	}
	n, _ := strconv.Atoi(match[1])
	return n, true
}

func transcriptFileNumber(name string) (int, bool) {
	n, numbered := sourceSessionNumber(name, "transcript")
	return n, numbered && strings.HasSuffix(name, transcriptSuffix)
}

func legacyZeroTranscript(name string) bool {
	n, numbered := transcriptFileNumber(name)
	return numbered && n == 0 && !excludedSourceTitle(name)
}

func sourceFileStem(name string) string {
	if supportedMaterial(name) {
		name = strings.TrimSuffix(name, filepath.Ext(name))
	}
	return strings.TrimSuffix(name, ".notes-transcript")
}

func sourceFileTitle(name string) string {
	stem := sourceFileStem(name)
	if m := sourceNumbered.FindStringSubmatch(stem); m != nil {
		return m[2]
	}
	return stem
}

// Legacy backup trailers are reserved filename metadata.
func backupFileTrailer(title string) bool {
	title = strings.ToLower(strings.TrimSpace(title))
	i := strings.LastIndexByte(title, ' ')
	return i >= 0 && slices.Contains([]string{"backup", "backups", "bak", "copy"}, title[i+1:])
}

func excludedSourceTitle(name string) bool {
	title := sourceFileTitle(name)
	return protectedSourceLabel(title) || excludedHistoryTitle(title)
}

const maxSourceEntries = 20000
const maxSourceDepth = 24
