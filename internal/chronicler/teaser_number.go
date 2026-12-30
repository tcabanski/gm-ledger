// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path teaser_number.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Next is the Scheduler snapshot obtained at handoff, never a drafting lookup.
func teaserTarget(r Run) (int, bool) {
	data, _ := runData(r)
	var next *SchedulerSession
	if !r.Private && !r.Standalone && json.Unmarshal(data.Next, &next) == nil && next != nil && !next.Skipped && next.Number != nil {
		return *next.Number, *next.Number >= 0
	}
	if r.Number < 0 || r.Number == math.MaxInt {
		return 0, false
	}
	return r.Number + 1, true
}

var teaserNumber = regexp.MustCompile(`(?i)(?:\bsession[\p{Zs}\t]*(?:(?:no\.?|number|№)[\p{Zs}\t]*)?:?[\p{Zs}\t]*#?[\p{Zs}\t]*|#[\p{Zs}\t]*)([0-9]+)`)
var teaserPlaceholder = regexp.MustCompile(`(?i)^(?:session(?:\s+(?:no\.?|number|№))?)?[\s#.:;\-–—]*$`)

// Validate every explicit label, not ordinary numerals in a subtitle. Return a
// subtitle for delivery only; the reviewed document is never rewritten here.
func teaserSubtitle(title, prefix string, number int) (string, string) {
	matches := teaserNumber.FindAllStringSubmatch(title, -1)
	for _, m := range matches {
		digits := strings.TrimLeft(m[1], "0")
		if digits == "" {
			digits = "0"
		}
		if digits != strconv.Itoa(number) {
			return "", fmt.Sprintf("Mechanical check: teaser title must refer only to next Session %d, not another session number", number)
		}
	}
	subtitle := title
	if len(matches) != 0 {
		subtitle = strings.TrimPrefix(title, prefix)
		// A campaign-name hash heading followed by a separator is also a
		// delivery label (e.g. Campaign #45: The Return).
		if m := teaserNumber.FindStringIndex(subtitle); m != nil && strings.HasPrefix(subtitle[m[0]:], "#") && strings.HasPrefix(strings.TrimSpace(subtitle[m[1]:]), ":") {
			subtitle = subtitle[m[0]:]
		}
		subtitle = teaserNumber.ReplaceAllString(subtitle, "")
		subtitle = strings.Trim(subtitle, " \t:#;.-–—()[]")
		subtitle = strings.Join(strings.Fields(subtitle), " ")
	}
	if teaserPlaceholder.MatchString(strings.TrimSpace(subtitle)) || len(matches) != 0 && !strings.ContainsFunc(subtitle, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
		return "", fmt.Sprintf("Mechanical check: next Session %d teaser needs an evocative subtitle, not a session-number placeholder", number)
	}
	if len(matches) == 0 {
		return title, ""
	}
	return subtitle, ""
}

func (a *App) holdStaleTeaser(r *Run, d *Document, finding string) error {
	d.State = "held"
	d.Findings = append(d.Findings, finding)
	r.Approved, r.Status, r.Reason = false, "held", finding
	var review Review
	if json.Unmarshal(d.Review, &review) != nil {
		review = Review{}
	}
	return a.reviewVerdict(r, d, "teaser: stale title held", &review)
}

func editionTeaserError(r Run) error {
	if d := findDoc(&r, "teaser"); d != nil {
		if finding := mechanicalFinding(*d, r); finding != "" {
			return fmt.Errorf("%s", finding)
		}
	}
	return nil
}

func teaserNumberFinding(r Run, d Document) string {
	if d.Kind != "teaser" {
		return ""
	}
	number, ok := teaserTarget(r)
	if !ok {
		return "Mechanical check: next session number unavailable or out of range"
	}
	data, _ := runData(r)
	title, _, _ := strings.Cut(strings.TrimSpace(d.Text), "\n\n")
	_, finding := teaserSubtitle(title, data.Settings.TitlePrefix, number)
	return finding
}
