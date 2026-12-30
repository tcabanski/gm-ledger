// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sort"
	"time"
)

func calendarConflict() error {
	return &apiError{status: http.StatusConflict, code: "slot_conflict"}
}

func desiredSlotAllowed(allowStarted bool, start, now time.Time) bool {
	return allowStarted || start.After(now)
}

// listRules loads effective-dated rules. Callers serialize schedule mutations
// by locking the campaign row first.
func listRules(ctx context.Context, tx *sql.Tx, campaignID string) ([]RuleVersion, error) {
	rows, err := tx.QueryContext(ctx, `
		select effective_date::text, first_date::text, local_time, timezone,
			honors_dst, duration_minutes, pattern, monthly_ordinal
		from recurrence_rule
		where campaign_id = $1
		order by effective_date`, campaignID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	rules := make([]RuleVersion, 0)
	for rows.Next() {
		var rule RuleVersion
		var ordinal sql.NullInt64
		if err := rows.Scan(
			&rule.Effective, &rule.Rule.FirstDate, &rule.Rule.LocalTime, &rule.Rule.Timezone,
			&rule.Rule.HonorsDST, &rule.Duration, &rule.Rule.Pattern, &ordinal,
		); err != nil {
			return nil, err
		}
		if ordinal.Valid {
			rule.Rule.MonthlyOrdinal = int(ordinal.Int64)
		}
		rules = append(rules, rule)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return rules, nil
}

// listCalendarSlots loads stored slots with attempted history locks. Callers
// serialize schedule mutations by locking the campaign row first.
func listCalendarSlots(ctx context.Context, tx *sql.Tx, campaignID string) ([]CalendarSlot, error) {
	rows, err := tx.QueryContext(ctx, `
		select s.id, s.date::text, s.start_at, s.duration_minutes, s.timezone,
			s.number, s.skipped, s.cancelled, s.extra, s.session_zero,
			s.m1_manual, s.time_override, s.duration_override_minutes,
			exists (
				select 1 from job j
				where j.campaign_id = s.campaign_id
					and j.slot_id = s.id
					and j.attempt > 0
			)
		from slot s
		where s.campaign_id = $1
		order by s.start_at, s.date, s.id`, campaignID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	slots := make([]CalendarSlot, 0)
	for rows.Next() {
		var slot CalendarSlot
		var number, durationOverride sql.NullInt64
		var timeOverride sql.NullString
		if err := rows.Scan(
			&slot.ID, &slot.Date, &slot.Start, &slot.Duration, &slot.Timezone,
			&number, &slot.Skipped, &slot.Cancelled, &slot.Extra, &slot.SessionZero,
			&slot.Manual, &timeOverride, &durationOverride, &slot.Locked,
		); err != nil {
			return nil, err
		}
		slot.Start = slot.Start.UTC()
		if number.Valid {
			v := int(number.Int64)
			slot.Number = &v
		}
		if timeOverride.Valid {
			v := timeOverride.String
			slot.TimeOverride = &v
		}
		if durationOverride.Valid {
			v := int(durationOverride.Int64)
			slot.DurationOverrideMinutes = &v
		}
		slots = append(slots, slot)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return slots, nil
}

// reconcileCalendar expands rules and applies bounded schedule changes. Only
// unlocked future normal non-manual slots are updated or cancelled; extras,
// session zero, started/history and attempted slots are retained.
func reconcileCalendar(ctx context.Context, tx *sql.Tx, campaignID string, startNumber int, now time.Time, revise bool) error {
	return reconcileCalendarWith(ctx, tx, campaignID, startNumber, now, revise, false)
}

// reconcileCalendarWith additionally permits started occurrences only for an
// explicit initial catalog (campaign launch); later reconciles are future-only.
func reconcileCalendarWith(ctx context.Context, tx *sql.Tx, campaignID string, startNumber int, now time.Time, revise, allowStarted bool) error {
	if startNumber < 1 || startNumber > 100000 {
		return invalidInput()
	}
	rules, err := listRules(ctx, tx, campaignID)
	if err != nil {
		return err
	}
	desired, err := DesiredSlots(rules, now)
	if err != nil {
		return invalidInput()
	}
	slots, err := listCalendarSlots(ctx, tx, campaignID)
	if err != nil {
		return err
	}

	byDate := make(map[string]CalendarSlot, len(slots))
	for _, slot := range slots {
		byDate[slot.Date] = slot
	}

	dates := make([]string, 0, len(desired))
	for date := range desired {
		dates = append(dates, date)
	}
	sort.Strings(dates)

	// Validate before any write so a rejected revision leaves the schedule intact.
	for _, date := range dates {
		want := desired[date]
		existing, exists := byDate[date]
		if !exists {
			if revise && !want.Start.After(now) {
				return calendarConflict()
			}
			continue
		}
		if existing.Manual || existing.Extra || existing.SessionZero ||
			existing.Locked {
			continue
		}
		if existing.Cancelled {
			if !existing.Start.After(now) {
				continue
			}
			start := want.Start
			if existing.TimeOverride != nil {
				start = existing.Start
			}
			if !start.After(now) {
				if revise {
					return calendarConflict()
				}
				continue
			}
			continue
		}
		if !revise || !existing.Start.After(now) {
			continue
		}
		start := want.Start
		if existing.TimeOverride != nil {
			start = existing.Start
		}
		if !start.After(now) {
			return calendarConflict()
		}
	}

	for _, date := range dates {
		want := desired[date]
		existing, exists := byDate[date]
		if exists {
			if existing.Manual || existing.Extra || existing.SessionZero ||
				existing.Locked {
				continue
			}
			if existing.Cancelled {
				if !existing.Start.After(now) {
					continue
				}
				start := want.Start
				if existing.TimeOverride != nil {
					start = existing.Start
				}
				if !start.After(now) {
					if revise {
						return calendarConflict()
					}
					continue
				}
				duration := want.Duration
				if existing.DurationOverrideMinutes != nil {
					duration = *existing.DurationOverrideMinutes
				}
				if _, err := tx.ExecContext(ctx, `
					update slot
					set start_at = $1, duration_minutes = $2, timezone = $3,
						cancelled = false
					where campaign_id = $4 and id = $5 and not m1_manual`,
					start, duration, want.Timezone, campaignID, existing.ID,
				); err != nil {
					return err
				}
				continue
			}
			if !revise || !existing.Start.After(now) {
				continue
			}
			start := want.Start
			if existing.TimeOverride != nil {
				start = existing.Start
			}
			if !start.After(now) {
				return calendarConflict()
			}
			duration := want.Duration
			if existing.DurationOverrideMinutes != nil {
				duration = *existing.DurationOverrideMinutes
			}
			if existing.Start.Equal(start) && existing.Duration == duration &&
				existing.Timezone == want.Timezone {
				continue
			}
			if _, err := tx.ExecContext(ctx, `
				update slot
				set start_at = $1, duration_minutes = $2, timezone = $3
				where campaign_id = $4 and id = $5 and not m1_manual`,
				start, duration, want.Timezone, campaignID, existing.ID,
			); err != nil {
				return err
			}
			continue
		}
		if !desiredSlotAllowed(allowStarted, want.Start, now) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			insert into slot (
				campaign_id, id, date, start_at, duration_minutes, timezone
			) values ($1, $2, $3, $4, $5, $6)`,
			campaignID, id(), want.Date, want.Start, want.Duration, want.Timezone,
		); err != nil {
			return err
		}
	}

	if revise {
		for _, existing := range slots {
			if _, exists := desired[existing.Date]; exists {
				continue
			}
			if existing.Manual || existing.Extra || existing.SessionZero ||
				existing.Cancelled || existing.Locked || !existing.Start.After(now) {
				continue
			}
			if _, err := tx.ExecContext(ctx, `
				update slot set cancelled = true
				where campaign_id = $1 and id = $2 and not m1_manual`,
				campaignID, existing.ID,
			); err != nil {
				return err
			}
		}
	}

	return renumberCalendar(ctx, tx, campaignID, startNumber, now, "")
}

// renumberCalendar assigns numbers in two phases to avoid transient uniqueness
// conflicts, then creates missing numbered content rows. Manual M1 slots keep
// their identity and number. Repeated calls are no-ops when state is unchanged.
func renumberCalendar(ctx context.Context, tx *sql.Tx, campaignID string, startNumber int, now time.Time, mutableStartedID string) error {
	if startNumber == 0 {
		err := tx.QueryRowContext(ctx, `
			select start_number from campaign where id = $1`, campaignID,
		).Scan(&startNumber)
		if errors.Is(err, sql.ErrNoRows) {
			return &apiError{status: http.StatusNotFound, code: "not_found"}
		}
		if err != nil {
			return err
		}
	}
	if startNumber < 1 || startNumber > 100000 {
		return invalidInput()
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	slots, err := listCalendarSlots(ctx, tx, campaignID)
	if err != nil {
		return err
	}
	numbering := make([]CalendarSlot, len(slots))
	copy(numbering, slots)
	for i := range numbering {
		if numbering[i].Manual {
			// Manual M1 slots retain their existing number but still anchor order.
			numbering[i].Locked = true
		}
	}
	numbers, err := NumberSlots(numbering, startNumber, now, mutableStartedID)
	if err != nil {
		return calendarConflict()
	}

	type numberChange struct {
		id     string
		number *int
	}
	changes := make([]numberChange, 0)
	targets := make(map[string]*int, len(slots))
	for _, slot := range slots {
		if slot.Manual {
			continue
		}
		target, ok := numbers[slot.ID]
		if !ok {
			target = nil
		}
		targets[slot.ID] = target
		if slot.Number == nil && target == nil {
			continue
		}
		if slot.Number != nil && target != nil && *slot.Number == *target {
			continue
		}
		changes = append(changes, numberChange{id: slot.ID, number: target})
	}

	// Phase one clears all changing numbers before phase two writes targets.
	for _, change := range changes {
		if _, err := tx.ExecContext(ctx, `
			update slot set number = null
			where campaign_id = $1 and id = $2 and not m1_manual`,
			campaignID, change.id,
		); err != nil {
			return err
		}
	}
	for _, change := range changes {
		if change.number == nil {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			update slot set number = $1
			where campaign_id = $2 and id = $3 and not m1_manual`,
			*change.number, campaignID, change.id,
		); err != nil {
			return err
		}
	}

	finalNumbers := make(map[int]struct{})
	for _, slot := range slots {
		var number *int
		if slot.Manual {
			number = slot.Number
		} else {
			number = targets[slot.ID]
		}
		if number != nil {
			finalNumbers[*number] = struct{}{}
		}
	}

	rows, err := tx.QueryContext(ctx, `
		select number from content where campaign_id = $1`, campaignID)
	if err != nil {
		return err
	}
	existingContent := make(map[int]struct{})
	for rows.Next() {
		var number int
		if err := rows.Scan(&number); err != nil {
			_ = rows.Close()
			return err
		}
		existingContent[number] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	missing := make([]int, 0)
	for number := range finalNumbers {
		if _, exists := existingContent[number]; !exists {
			missing = append(missing, number)
		}
	}
	sort.Ints(missing)
	for _, number := range missing {
		if _, err := tx.ExecContext(ctx, `
			insert into content (campaign_id, number)
			values ($1, $2)
			on conflict (campaign_id, number) do nothing`,
			campaignID, number,
		); err != nil {
			return err
		}
	}
	return nil
}
