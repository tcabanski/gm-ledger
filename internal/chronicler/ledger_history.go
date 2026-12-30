// SPDX-License-Identifier: GPL-3.0-or-later
// Strict history gate for managed Ledger runs.

package chronicler

import (
	"fmt"
	"strconv"
	"strings"
)

type strictHeading struct {
	line           int
	level          int
	label          string
	number         int
	numbered       bool
	malformed      bool
	validationLine string
}

func strictHold(reason string) error {
	return fmt.Errorf("%w: %s", errHistoryHold, reason)
}

func strictNumberHeadings(lines []string) ([]strictHeading, []bool) {
	var headings []strictHeading
	body := make([]bool, len(lines))
	front, first := false, true
	fence, comment := "", ""
	paragraph := -1
	for i, rawLine := range lines {
		trim := strings.TrimSpace(rawLine)
		if first && trim != "" {
			first, front = false, trim == "---"
			if front {
				continue
			}
		}
		if front {
			front = trim != "---" && trim != "..."
			continue
		}
		if fence != "" {
			if strings.HasPrefix(trim, fence) && strings.Trim(trim, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		if comment == "" && (strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~")) {
			fence = trim[:len(trim)-len(strings.TrimLeft(trim, trim[:1]))]
			paragraph = -1
			continue
		}
		line := rawLine
		hasComment := comment != "" || materialCommentMarker.MatchString(line)
		if hasComment {
			line = materialVisibleLine(line, &comment)
			trim = strings.TrimSpace(line)
		}
		if m := historyHeading.FindStringSubmatch(line); m != nil {
			label := ""
			if !hasComment {
				label = strings.TrimSpace(materialClosingHashes.ReplaceAllString(m[2], ""))
			}
			h := strictHeading{line: i, level: len(m[1]), label: label}
			strictHeadingNumber(&h, rawLine)
			headings = append(headings, h)
			paragraph = -1
		} else if quoted, ok := strings.CutPrefix(trim, ">"); ok && strings.HasPrefix(strings.TrimSpace(quoted), "[!") {
			paragraph = -1
		} else if paragraph >= 0 && materialSetext.MatchString(line) {
			level := 2
			if strings.HasPrefix(trim, "=") {
				level = 1
			}
			label := ""
			if paragraph == i-1 {
				label = strings.TrimSpace(lines[paragraph])
			}
			h := strictHeading{line: paragraph, level: level, label: label}
			strictHeadingNumber(&h, lines[paragraph])
			headings = append(headings, h)
			for j := paragraph; j < i; j++ {
				body[j] = false
			}
			paragraph = -1
		} else if !hasComment && trim != "" && trim != "---" && trim != "***" && trim != "___" {
			body[i] = true
			if strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") || strings.HasPrefix(trim, ">") {
				paragraph = -1
			} else if paragraph < 0 {
				paragraph = i
			}
		} else {
			paragraph = -1
		}
	}
	return headings, body
}

func strictHeadingNumber(h *strictHeading, rawLine string) {
	numbers := map[int]bool{}
	if m := publishedHistoryHeading.FindStringSubmatch(rawLine); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n <= 100000 {
			numbers[n] = true
		} else {
			h.malformed = true
		}
	}
	if h.label != "" {
		if m := historyNumber.FindStringSubmatch(h.label); m != nil {
			title := strings.TrimSpace(m[2])
			n, err := strconv.Atoi(m[1])
			if title == "" || err != nil || n > 100000 {
				h.malformed = true
			} else {
				numbers[n] = true
			}
		} else if m := sourceNumbered.FindStringSubmatch(h.label); m != nil {
			title := strings.TrimSpace(m[2])
			n, err := strconv.Atoi(m[1])
			if title == "" || err != nil || n > 100000 {
				h.malformed = true
			} else {
				numbers[n] = true
				h.validationLine = strings.Repeat("#", h.level) + " " + strconv.Itoa(n) + ": " + title
			}
		} else {
			for _, m := range teaserNumber.FindAllStringSubmatch(h.label, -1) {
				n, err := strconv.Atoi(m[1])
				if err != nil || n > 100000 {
					h.malformed = true
					continue
				}
				numbers[n] = true
			}
			if len(numbers) == 0 && historyNumberLike.MatchString(h.label) {
				h.malformed = true
			}
		}
	}
	if len(numbers) > 1 {
		h.malformed = true
	}
	for n := range numbers {
		h.number, h.numbered = n, true
	}
}

func strictRawLineStarts(raw string) []int {
	starts := []int{0}
	for i := 0; i < len(raw); {
		j := i
		for j < len(raw) && raw[j] != '\n' && raw[j] != '\r' {
			j++
		}
		if j >= len(raw) {
			break
		}
		if raw[j] == '\r' && j+1 < len(raw) && raw[j+1] == '\n' {
			j += 2
		} else {
			j++
		}
		starts = append(starts, j)
		i = j
	}
	return starts
}

func strictChronicleOK(chronicle *ChronicleBase, number int) error {
	if chronicle == nil {
		return nil
	}
	text, err := sourceText([]byte(chronicle.Text))
	if err != nil {
		return strictHold("prior chronicle is not valid text")
	}
	if strings.TrimSpace(visibleHistory(text)) == "" {
		return nil
	}
	headings, _ := strictNumberHeadings(strings.Split(text, "\n"))
	sawPrior := false
	for _, h := range headings {
		if h.malformed {
			return strictHold("prior chronicle numbering is ambiguous")
		}
		if !h.numbered {
			continue
		}
		if h.number >= number {
			return strictHold("prior chronicle declares current or future play")
		}
		sawPrior = true
	}
	if !sawPrior {
		return strictHold("prior chronicle cutoff is unknown")
	}
	return nil
}

// applyStrictHistory keeps only the exact aggregate bytes before the first
// current/future numbered session and sanitizes the in-memory context copy.
func applyStrictHistory(data *RunData, number int) error {
	raw := data.Aggregate
	if data.AggregateHash != "" || raw != "" {
		if data.AggregateHash != hash([]byte(raw)) {
			return strictHold("frozen aggregate digest mismatch")
		}
	}
	text, err := sourceText([]byte(raw))
	if err != nil {
		return strictHold("aggregate is not valid text")
	}
	lines := strings.Split(text, "\n")
	headings, body := strictNumberHeadings(lines)

	cut, firstNumbered := len(lines), len(lines)
	seen := map[int]bool{}
	for _, h := range headings {
		if h.malformed {
			return strictHold("aggregate numbering is ambiguous")
		}
		if !h.numbered {
			continue
		}
		if seen[h.number] {
			return strictHold("duplicate numbered history section")
		}
		seen[h.number] = true
		if h.line < firstNumbered {
			firstNumbered = h.line
		}
		if h.number >= number && h.line < cut {
			cut = h.line
		}
	}
	for _, h := range headings {
		if h.numbered && h.number < number && h.line >= cut {
			return strictHold("history chronology is ambiguous")
		}
		if !h.numbered && h.level == 1 && h.line > firstNumbered && h.line < cut {
			return strictHold("ambiguous unnumbered history section")
		}
	}
	for i := 0; i < firstNumbered; i++ {
		if body[i] {
			return strictHold("unparseable nonblank history")
		}
	}

	validation := append([]string(nil), lines...)
	for _, h := range headings {
		if h.numbered && h.validationLine != "" {
			validation[h.line] = h.validationLine
		}
	}
	if _, err := splitHistory("", []byte(strings.Join(validation, "\n")), unspecifiedHistory); err != nil {
		return strictHold("ambiguous or unparseable history")
	}
	if err := strictChronicleOK(data.Chronicle, number); err != nil {
		return err
	}

	prefix := raw
	if cut < len(lines) {
		starts := strictRawLineStarts(raw)
		if cut >= len(starts) {
			return strictHold("aggregate line mapping failed")
		}
		prefix = raw[:starts[cut]]
	}
	oldAggregate := data.Aggregate
	if oldAggregate != "" {
		suffix := "\n--- Session Notes.md ---\n" + oldAggregate
		if strings.HasSuffix(data.Context, suffix) {
			data.Context = strings.TrimSuffix(data.Context, suffix)
		} else if strings.Contains(data.Context, oldAggregate) {
			data.Context = strings.ReplaceAll(data.Context, oldAggregate, prefix)
		}
	}
	data.Aggregate = prefix
	if oldAggregate != "" || data.AggregateHash != "" || prefix != "" {
		data.AggregateHash = hash([]byte(prefix))
	}
	return nil
}
