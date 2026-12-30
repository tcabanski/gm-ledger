// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path source_material.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"errors"
	"fmt"
	_ "image/jpeg"
	_ "image/png"
	"path/filepath"
	"regexp"
	"strings"

	_ "golang.org/x/image/webp"
)

const (
	maxMaterialBytes = 64 << 20
	maxPDFBytes      = 512 << 20
	maxPDFText       = 32 << 20
	maxPDFLines      = 400000
	maxPDFParts      = 40000
	maxPDFIndexed    = 128 << 20
	maxMaterialText  = 16 << 20
	maxMaterialLines = 200000
	maxMaterialParts = 20000
	maxPartBytes     = 32 << 10
)

type SourcePart struct {
	Locator, Heading, Text string
	Page, Start, End       int
}

func supportedMaterial(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".md", ".markdown", ".txt", ".pdf", ".docx", ".png", ".jpg", ".jpeg", ".webp":
		return true
	}
	return false
}

var (
	errPDFSize      = errors.New("PDF exceeds the 512 MiB limit")
	errMaterialSize = errors.New("Non-PDF file exceeds the 64 MiB limit")
)

var materialATX = regexp.MustCompile(`^ {0,3}(#{1,6})[\t ]+(.+?)\s*$`)
var materialSetext = regexp.MustCompile(`^ {0,3}(=+|-+)\s*$`)
var materialClosingHashes = regexp.MustCompile(`[ \t]+#+$`)
var materialWiki = regexp.MustCompile(`!?\[\[([^\[\]\n]+)\]\]`)
var materialCommentMarker = regexp.MustCompile(`<!--|%%`)

// Heading levels retain document context rather than attributing text to a nearby unrelated key.
type materialHeadings [6]string

func (h *materialHeadings) set(level int, title string) error {
	if len(title) > 1024 {
		return errors.New("material heading exceeds size limit")
	}
	h[level-1] = title
	clear(h[level:])
	return nil
}

func (h *materialHeadings) label() string {
	var items []string
	for _, s := range h {
		if s != "" {
			items = append(items, s)
		}
	}
	return strings.Join(items, " > ")
}

type materialBlocks struct {
	parts                          []SourcePart
	headings                       materialHeadings
	lines                          []string
	start, end, page, bytes, total int
}

func (b *materialBlocks) flush() error {
	if len(b.lines) == 0 {
		return nil
	}
	partLimit, indexLimit := maxMaterialParts, maxMaterialBytes
	if b.page > 0 {
		partLimit, indexLimit = maxPDFParts, maxPDFIndexed
	}
	if len(b.parts) >= partLimit {
		return errors.New("material exceeds part limit")
	}
	locator := fmt.Sprintf("lines %d-%d", b.start, b.end)
	if b.page > 0 {
		locator = fmt.Sprintf("page %d, %s", b.page, locator)
	}
	heading := b.headings.label()
	b.total += len(locator) + len(heading) + b.bytes
	if b.total > indexLimit {
		return errors.New("material exceeds indexed size limit")
	}
	b.parts = append(b.parts, SourcePart{Locator: locator, Heading: heading, Text: strings.Join(b.lines, "\n"), Page: b.page, Start: b.start, End: b.end})
	b.lines, b.bytes = nil, 0
	return nil
}

func (b *materialBlocks) line(line string, n, level int, title string) error {
	if len(line) > maxPartBytes {
		return errors.New("material line exceeds size limit")
	}
	if level > 0 || strings.TrimSpace(line) == "" || b.bytes+len(line)+1 > maxPartBytes || len(b.lines) >= 80 || (len(b.lines) > 0 && n != b.end+1) {
		if err := b.flush(); err != nil {
			return err
		}
	}
	if level > 0 {
		if err := b.headings.set(level, title); err != nil {
			return err
		}
	}
	if strings.TrimSpace(line) == "" {
		return nil
	}
	if len(b.lines) == 0 {
		b.start = n
	}
	b.end = n
	b.lines = append(b.lines, line)
	b.bytes += len(line) + 1
	return nil
}

// Hidden Markdown comments are not source prose. Keep line numbering unchanged.
func materialVisibleLine(line string, comment *string) string {
	var visible strings.Builder
	for line != "" {
		if *comment != "" {
			_, rest, found := strings.Cut(line, *comment)
			if !found {
				break
			}
			line, *comment = rest, ""
			continue
		}
		marker := materialCommentMarker.FindStringIndex(line)
		if marker == nil {
			visible.WriteString(line)
			break
		}
		visible.WriteString(line[:marker[0]])
		*comment = "%%"
		if line[marker[0]:marker[1]] == "<!--" {
			*comment = "-->"
		}
		line = line[marker[1]:]
	}
	return visible.String()
}
