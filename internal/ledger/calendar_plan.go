// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"fmt"
	"sort"
	"time"
)

// CalendarSlot is the pure scheduling view of a campaign slot.
type CalendarSlot struct {
	ID                      string    `json:"id"`
	Date                    string    `json:"date"`
	Start                   time.Time `json:"start"`
	Duration                int       `json:"duration"`
	Timezone                string    `json:"timezone"`
	Number                  *int      `json:"number"`
	Skipped                 bool      `json:"skipped"`
	Cancelled               bool      `json:"cancelled"`
	Extra                   bool      `json:"extra"`
	SessionZero             bool      `json:"sessionZero"`
	Locked                  bool      `json:"locked"`
	Manual                  bool      `json:"manual"`
	TimeOverride            *string   `json:"timeOverride"`
	DurationOverrideMinutes *int      `json:"durationOverrideMinutes"`
}

// RuleVersion is an effective-dated recurrence rule with its session duration.
type RuleVersion struct {
	Effective string `json:"effective"`
	Rule
	Duration int `json:"duration"`
}

// NumberSlots computes the desired slot number for every slot.
// Skipped and cancelled slots receive a nil number, while cancelled slots are
// excluded from chronological checks.
func NumberSlots(slots []CalendarSlot, start int, now time.Time, mutableStartedID string) (map[string]*int, error) {
	if start < 1 || start > 100000 {
		return nil, fmt.Errorf("ledger: invalid starting number %d", start)
	}

	out := make(map[string]*int, len(slots))
	active := make([]CalendarSlot, 0, len(slots))
	seenIDs := make(map[string]struct{}, len(slots))
	for _, slot := range slots {
		if slot.Cancelled {
			out[slot.ID] = nil
			continue
		}
		if _, exists := seenIDs[slot.ID]; exists {
			return nil, fmt.Errorf("ledger: duplicate slot id %q", slot.ID)
		}
		seenIDs[slot.ID] = struct{}{}
		active = append(active, slot)
	}
	sort.SliceStable(active, func(i, j int) bool {
		if !active[i].Start.Equal(active[j].Start) {
			return active[i].Start.Before(active[j].Start)
		}
		return active[i].Date < active[j].Date
	})
	for i := 1; i < len(active); i++ {
		if active[i].Start.Equal(active[i-1].Start) {
			return nil, fmt.Errorf("ledger: duplicate slot start %s", active[i].Start.UTC().Format(time.RFC3339))
		}
	}

	zeroIndex := -1
	for i, slot := range active {
		if !slot.SessionZero {
			continue
		}
		if zeroIndex != -1 {
			return nil, fmt.Errorf("ledger: multiple session zero slots")
		}
		zeroIndex = i
	}
	if zeroIndex != -1 {
		zero := active[zeroIndex]
		for i, slot := range active {
			if i != zeroIndex && !zero.Start.Before(slot.Start) {
				return nil, fmt.Errorf("ledger: session zero must start before regular sessions")
			}
		}
	}

	latestStarted := -1
	for i, slot := range active {
		if !slot.Start.After(now) {
			latestStarted = i
		}
	}
	if mutableStartedID != "" && (latestStarted == -1 || active[latestStarted].ID != mutableStartedID) {
		return nil, fmt.Errorf("ledger: mutable started slot %q is not the latest started slot", mutableStartedID)
	}

	previous := start - 1
	for i, slot := range active {
		if slot.Skipped {
			out[slot.ID] = nil
			continue
		}

		if slot.SessionZero {
			number := 0
			out[slot.ID] = &number
			continue
		}

		mutableLatest := i == latestStarted && slot.ID == mutableStartedID
		lockedOrManual := slot.Locked || slot.Manual
		frozen := lockedOrManual || (!slot.Start.After(now) && !mutableLatest)

		if frozen {
			if slot.Number == nil {
				if lockedOrManual {
					return nil, fmt.Errorf("ledger: frozen slot %q has no number", slot.ID)
				}
			} else {
				number := *slot.Number
				if number <= previous {
					return nil, fmt.Errorf("ledger: frozen slot %q number %d regresses after %d", slot.ID, number, previous)
				}
				previous = number
				out[slot.ID] = &number
				continue
			}
		}

		previous++
		if previous > 100000 {
			return nil, fmt.Errorf("ledger: slot number exceeds 100000")
		}
		number := previous
		out[slot.ID] = &number
	}
	return out, nil
}

// CheckSkippable reports whether target may be skipped. Only visible, unlocked
// future slots or the latest visible started slot may be skipped.
func CheckSkippable(slots []CalendarSlot, target CalendarSlot, now time.Time) error {
	storedIndex := -1
	for i := range slots {
		if slots[i].ID == target.ID {
			storedIndex = i
			break
		}
	}
	if storedIndex == -1 {
		return fmt.Errorf("ledger: slot %q is not visible", target.ID)
	}
	stored := slots[storedIndex]
	if stored.Cancelled || target.Cancelled {
		return fmt.Errorf("ledger: cancelled slot %q cannot be skipped", target.ID)
	}
	if stored.Locked || target.Locked {
		return fmt.Errorf("ledger: locked slot %q cannot be skipped", target.ID)
	}
	if stored.Start.After(now) {
		return nil
	}

	latestIndex := -1
	for i := range slots {
		slot := slots[i]
		if slot.Cancelled || slot.Start.After(now) {
			continue
		}
		if latestIndex == -1 {
			latestIndex = i
			continue
		}
		latest := slots[latestIndex]
		if slot.Start.After(latest.Start) ||
			(slot.Start.Equal(latest.Start) && slot.Date > latest.Date) {
			latestIndex = i
		}
	}
	if latestIndex == -1 || slots[latestIndex].ID != target.ID {
		return fmt.Errorf("ledger: started slot %q is not the latest started slot", target.ID)
	}
	return nil
}

// DesiredSlots expands effective-dated rules through the local twelve-month
// horizon. Later effective dates strictly end the previous rule.
func DesiredSlots(rules []RuleVersion, now time.Time) (map[string]CalendarSlot, error) {
	out := make(map[string]CalendarSlot)
	if len(rules) == 0 {
		return out, nil
	}

	ordered := make([]RuleVersion, len(rules))
	copy(ordered, rules)
	for _, rule := range ordered {
		if _, err := parseCalendarDate(rule.Effective); err != nil {
			return nil, fmt.Errorf("ledger: invalid rule effective date: %w", err)
		}
		if rule.Duration < 1 || rule.Duration > 1440 {
			return nil, fmt.Errorf("ledger: invalid rule duration %d", rule.Duration)
		}
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].Effective < ordered[j].Effective
	})
	for i := 1; i < len(ordered); i++ {
		if ordered[i].Effective == ordered[i-1].Effective {
			return nil, fmt.Errorf("ledger: duplicate rule effective date %s", ordered[i].Effective)
		}
	}

	for i, version := range ordered {
		parsed, err := parseRule(version.Rule)
		if err != nil {
			return nil, err
		}
		localNow := now.In(parsed.loc).Format(dateLayout)
		horizon, err := Horizon(localNow)
		if err != nil {
			return nil, err
		}
		from := localNow
		if version.Effective > from {
			from = version.Effective
		}
		through := horizon
		if i+1 < len(ordered) {
			next, err := parseCalendarDate(ordered[i+1].Effective)
			if err != nil {
				return nil, err
			}
			beforeNext := next.AddDate(0, 0, -1).Format(dateLayout)
			if beforeNext < through {
				through = beforeNext
			}
		}
		if from > through {
			continue
		}

		occurrences, err := Occurrences(version.Rule, from, through)
		if err != nil {
			return nil, err
		}
		for _, occurrence := range occurrences {
			if _, exists := out[occurrence.Date]; exists {
				return nil, fmt.Errorf("ledger: duplicate occurrence date %s", occurrence.Date)
			}
			out[occurrence.Date] = CalendarSlot{
				Date:     occurrence.Date,
				Start:    occurrence.Start,
				Duration: version.Duration,
				Timezone: version.Rule.Timezone,
			}
		}
	}
	return out, nil
}
