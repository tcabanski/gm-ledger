// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"fmt"
	"time"
)

const (
	dateLayout = "2006-01-02"

	// MonthlyLast selects the last occurrence of the first date's weekday.
	MonthlyLast = -1
)

// Rule describes a bounded local-calendar recurrence.
type Rule struct {
	FirstDate      string `json:"firstDate"`
	LocalTime      string `json:"localTime"`
	Timezone       string `json:"timezone"`
	HonorsDST      bool   `json:"honorsDst"`
	Pattern        string `json:"pattern"`
	MonthlyOrdinal int    `json:"monthlyOrdinal,omitempty"`
}

// Occurrence is one local calendar date and its resolved UTC instant.
type Occurrence struct {
	Date  string    `json:"date"`
	Start time.Time `json:"start"`
}

type parsedRule struct {
	first   time.Time
	hour    int
	minute  int
	loc     *time.Location
	pattern string
	ordinal int
}

// Occurrences expands rule between the inclusive local bounds. Empty bounds
// are unbounded within the supported 1900-2099 calendar range.
func Occurrences(rule Rule, from, through string) ([]Occurrence, error) {
	p, err := parseRule(rule)
	if err != nil {
		return nil, err
	}

	fromDate := p.first
	if from != "" {
		fromDate, err = parseCalendarDate(from)
		if err != nil {
			return nil, fmt.Errorf("ledger: invalid recurrence from date: %w", err)
		}
	}
	throughDate := time.Date(2099, time.December, 31, 0, 0, 0, 0, time.UTC)
	if through != "" {
		throughDate, err = parseCalendarDate(through)
		if err != nil {
			return nil, fmt.Errorf("ledger: invalid recurrence through date: %w", err)
		}
	}

	out := make([]Occurrence, 0)
	if throughDate.Before(p.first) || fromDate.After(throughDate) {
		return out, nil
	}

	dates := make([]time.Time, 0, 8)
	dates = append(dates, p.first)
	switch p.pattern {
	case "weekly", "biweekly":
		step := 7
		if p.pattern == "biweekly" {
			step = 14
		}
		for d := p.first.AddDate(0, 0, step); !d.After(throughDate); d = d.AddDate(0, 0, step) {
			dates = append(dates, d)
		}
	case "monthly":
		dates = appendMonthlyDates(dates, p, throughDate)
	case "manual":
	}

	anchor := instantInLocation(p.first.Year(), p.first.Month(), p.first.Day(), p.hour, p.minute, p.loc)
	var last time.Time
	haveLast := false
	for _, d := range dates {
		if d.Before(fromDate) || d.After(throughDate) {
			continue
		}
		if haveLast && d.Equal(last) {
			continue
		}
		start := anchor
		if rule.HonorsDST {
			start = instantInLocation(d.Year(), d.Month(), d.Day(), p.hour, p.minute, p.loc)
		} else {
			days := int(d.Sub(p.first) / (24 * time.Hour))
			start = anchor.Add(time.Duration(days) * 24 * time.Hour).UTC()
		}
		out = append(out, Occurrence{Date: d.Format(dateLayout), Start: start.UTC()})
		last = d
		haveLast = true
	}
	return out, nil
}

// LocalInstant resolves a strict local date and HH:MM wall time in an IANA zone.
// Overlaps choose the earlier UTC instant; gaps use the offset just before the
// transition, advancing by the actual gap length.
func LocalInstant(date, localTime, timezone string) (time.Time, error) {
	d, err := parseCalendarDate(date)
	if err != nil {
		return time.Time{}, err
	}
	hour, minute, err := parseClock(localTime)
	if err != nil {
		return time.Time{}, err
	}
	loc, err := loadZone(timezone)
	if err != nil {
		return time.Time{}, err
	}
	return instantInLocation(d.Year(), d.Month(), d.Day(), hour, minute, loc), nil
}

// Horizon returns the inclusive through date twelve local-calendar months after
// from, clamping to the target month and to 2099-12-31.
func Horizon(from string) (string, error) {
	d, err := parseCalendarDate(from)
	if err != nil {
		return "", fmt.Errorf("ledger: invalid horizon date: %w", err)
	}
	year, month, day := d.Date()
	targetYear := year + 1
	targetMonth := month
	days := daysInMonth(targetYear, targetMonth)
	if day > days {
		day = days
	}
	if targetYear > 2099 {
		return "2099-12-31", nil
	}
	return fmt.Sprintf("%04d-%02d-%02d", targetYear, targetMonth, day), nil
}

func parseRule(rule Rule) (parsedRule, error) {
	first, err := parseCalendarDate(rule.FirstDate)
	if err != nil {
		return parsedRule{}, fmt.Errorf("ledger: invalid recurrence first date: %w", err)
	}
	hour, minute, err := parseClock(rule.LocalTime)
	if err != nil {
		return parsedRule{}, fmt.Errorf("ledger: invalid recurrence local time: %w", err)
	}
	loc, err := loadZone(rule.Timezone)
	if err != nil {
		return parsedRule{}, err
	}
	switch rule.Pattern {
	case "weekly", "biweekly", "manual":
	case "monthly":
		if rule.MonthlyOrdinal != MonthlyLast && (rule.MonthlyOrdinal < 1 || rule.MonthlyOrdinal > 5) {
			return parsedRule{}, fmt.Errorf("ledger: invalid monthly ordinal %d", rule.MonthlyOrdinal)
		}
	default:
		return parsedRule{}, fmt.Errorf("ledger: invalid recurrence pattern %q", rule.Pattern)
	}
	return parsedRule{
		first:   first,
		hour:    hour,
		minute:  minute,
		loc:     loc,
		pattern: rule.Pattern,
		ordinal: rule.MonthlyOrdinal,
	}, nil
}

func parseCalendarDate(value string) (time.Time, error) {
	if len(value) != 10 || value[4] != '-' || value[7] != '-' {
		return time.Time{}, fmt.Errorf("invalid date %q", value)
	}
	for i, c := range value {
		if i == 4 || i == 7 {
			continue
		}
		if c < '0' || c > '9' {
			return time.Time{}, fmt.Errorf("invalid date %q", value)
		}
	}
	d, err := time.Parse(dateLayout, value)
	if err != nil || d.Format(dateLayout) != value {
		return time.Time{}, fmt.Errorf("invalid date %q", value)
	}
	if d.Year() < 1900 || d.Year() > 2099 {
		return time.Time{}, fmt.Errorf("date %q outside 1900-2099", value)
	}
	return d, nil
}

func parseClock(value string) (int, int, error) {
	if len(value) != 5 || value[2] != ':' {
		return 0, 0, fmt.Errorf("invalid local time %q", value)
	}
	for i, c := range value {
		if i == 2 {
			continue
		}
		if c < '0' || c > '9' {
			return 0, 0, fmt.Errorf("invalid local time %q", value)
		}
	}
	hour := int(value[0]-'0')*10 + int(value[1]-'0')
	minute := int(value[3]-'0')*10 + int(value[4]-'0')
	if hour > 23 || minute > 59 {
		return 0, 0, fmt.Errorf("invalid local time %q", value)
	}
	return hour, minute, nil
}

func loadZone(name string) (*time.Location, error) {
	if name == "" || name == "Local" {
		return nil, fmt.Errorf("ledger: invalid IANA timezone %q", name)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("ledger: invalid IANA timezone %q: %w", name, err)
	}
	return loc, nil
}

func instantInLocation(year int, month time.Month, day, hour, minute int, loc *time.Location) time.Time {
	wall := time.Date(year, month, day, hour, minute, 0, 0, time.UTC)
	return resolveZoneWall(wall, loc).UTC()
}

func resolveZoneWall(wall time.Time, loc *time.Location) time.Time {
	offsets := make(map[int]struct{})
	transitions := make([]time.Time, 0, 4)
	seenTransitions := make(map[int64]struct{})
	addProbe := func(t time.Time) {
		zt := t.In(loc)
		_, offset := zt.Zone()
		offsets[offset] = struct{}{}
		start, end := zt.ZoneBounds()
		if !start.IsZero() {
			_, before := start.Add(-time.Nanosecond).In(loc).Zone()
			offsets[before] = struct{}{}
			key := start.UnixNano()
			if _, ok := seenTransitions[key]; !ok {
				seenTransitions[key] = struct{}{}
				transitions = append(transitions, start)
			}
		}
		if !end.IsZero() {
			_, after := end.In(loc).Zone()
			offsets[after] = struct{}{}
			key := end.UnixNano()
			if _, ok := seenTransitions[key]; !ok {
				seenTransitions[key] = struct{}{}
				transitions = append(transitions, end)
			}
		}
	}
	for _, delta := range []time.Duration{-48 * time.Hour, -24 * time.Hour, 0, 24 * time.Hour, 48 * time.Hour} {
		addProbe(wall.Add(delta))
	}

	var earlier time.Time
	found := false
	for offset := range offsets {
		candidate := wall.Add(-time.Duration(offset) * time.Second).UTC()
		local := candidate.In(loc)
		_, actualOffset := local.Zone()
		if actualOffset != offset || !sameWallClock(local, wall) {
			continue
		}
		if !found || candidate.Before(earlier) {
			earlier = candidate
			found = true
		}
	}
	if found {
		return earlier
	}

	for _, at := range transitions {
		before := at.Add(-time.Nanosecond).In(loc)
		after := at.In(loc)
		beforeWall := wallClock(before)
		afterWall := wallClock(after)
		if wall.After(beforeWall) && wall.Before(afterWall) {
			_, beforeOffset := before.Zone()
			return wall.Add(-time.Duration(beforeOffset) * time.Second).UTC()
		}
	}

	// A forward gap always has a larger offset after the transition.
	beforeOffset := 0
	first := true
	for offset := range offsets {
		if first || offset < beforeOffset {
			beforeOffset = offset
			first = false
		}
	}
	return wall.Add(-time.Duration(beforeOffset) * time.Second).UTC()
}

func sameWallClock(local, wall time.Time) bool {
	ly, lm, ld := local.Date()
	lh, lmin, ls := local.Clock()
	wy, wm, wd := wall.Date()
	wh, wmin, ws := wall.Clock()
	return ly == wy && lm == wm && ld == wd && lh == wh && lmin == wmin && ls == ws
}

func wallClock(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
}

func appendMonthlyDates(dates []time.Time, p parsedRule, through time.Time) []time.Time {
	year, month := p.first.Year(), p.first.Month()
	weekday := p.first.Weekday()
	for {
		firstOfMonth := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
		if firstOfMonth.After(through) {
			break
		}
		if day := monthlyDay(year, month, weekday, p.ordinal); day != 0 {
			d := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
			if !d.Before(p.first) && !d.After(through) {
				dates = append(dates, d)
			}
		}
		month++
		if month > time.December {
			month = time.January
			year++
		}
	}
	return dates
}

func monthlyDay(year int, month time.Month, weekday time.Weekday, ordinal int) int {
	days := daysInMonth(year, month)
	if ordinal == MonthlyLast {
		lastWeekday := time.Date(year, month, days, 0, 0, 0, 0, time.UTC).Weekday()
		return days - (int(lastWeekday)-int(weekday)+7)%7
	}
	firstWeekday := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC).Weekday()
	day := 1 + (int(weekday)-int(firstWeekday)+7)%7 + 7*(ordinal-1)
	if day > days {
		return 0
	}
	return day
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}
