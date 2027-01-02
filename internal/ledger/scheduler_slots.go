// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"
)

type scheduleNumberMove struct {
	SlotID  string `json:"slotId"`
	From    *int   `json:"from"`
	To      *int   `json:"to"`
	fromSet bool
	toSet   bool
}

func (m *scheduleNumberMove) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	first := func(names ...string) (json.RawMessage, bool) {
		for _, name := range names {
			if value, ok := raw[name]; ok {
				return value, true
			}
		}
		return nil, false
	}
	decodeNumber := func(value json.RawMessage) (*int, error) {
		if strings.TrimSpace(string(value)) == "null" {
			return nil, nil
		}
		var n int
		if err := json.Unmarshal(value, &n); err != nil {
			return nil, err
		}
		return &n, nil
	}
	if value, ok := first("slotId", "id"); ok {
		if err := json.Unmarshal(value, &m.SlotID); err != nil {
			return err
		}
	}
	if value, ok := first("from", "fromNumber"); ok {
		n, err := decodeNumber(value)
		if err != nil {
			return err
		}
		m.From = n
		m.fromSet = true
	}
	if value, ok := first("to", "toNumber", "number"); ok {
		n, err := decodeNumber(value)
		if err != nil {
			return err
		}
		m.To = n
		m.toSet = true
	}
	return nil
}

type scheduleMoveList []scheduleNumberMove

func (l *scheduleMoveList) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if strings.HasPrefix(trimmed, "[") {
		var moves []scheduleNumberMove
		if err := json.Unmarshal(data, &moves); err != nil {
			return err
		}
		if moves == nil {
			moves = make([]scheduleNumberMove, 0)
		}
		*l = moves
		return nil
	}
	var bySlot map[string]json.RawMessage
	if err := json.Unmarshal(data, &bySlot); err != nil {
		return err
	}
	moves := make([]scheduleNumberMove, 0, len(bySlot))
	for slotID, raw := range bySlot {
		move := scheduleNumberMove{SlotID: slotID}
		value := strings.TrimSpace(string(raw))
		if strings.HasPrefix(value, "{") {
			if err := json.Unmarshal(raw, &move); err != nil {
				return err
			}
			if move.SlotID == "" {
				move.SlotID = slotID
			}
		} else {
			var n *int
			if value != "null" {
				var v int
				if err := json.Unmarshal(raw, &v); err != nil {
					return err
				}
				n = &v
			}
			move.To = n
			move.toSet = true
		}
		moves = append(moves, move)
	}
	sort.Slice(moves, func(i, j int) bool { return moves[i].SlotID < moves[j].SlotID })
	*l = moves
	return nil
}

type scheduleRestorePreview struct {
	Revision    int64                `json:"revision"`
	SlotID      string               `json:"slotId"`
	Moves       []scheduleNumberMove `json:"moves"`
	NumberMoves []scheduleNumberMove `json:"numberMoves"`
}

type scheduleRestoreInput struct {
	Revision         *int64                `json:"revision"`
	ExpectedRevision *int64                `json:"expectedRevision"`
	SlotID           string                `json:"slotId"`
	Moves            scheduleMoveList      `json:"moves"`
	NumberMoves      scheduleMoveList      `json:"numberMoves"`
	Preview          *scheduleRestoreInput `json:"preview"`
}

type scheduleSlotResult struct {
	scheduleSlotView
	Revision int64                `json:"revision"`
	Moves    []scheduleNumberMove `json:"moves,omitempty"`
}

type scheduleContentInput struct {
	Title        *string `json:"title"`
	Teaser       *string `json:"teaser"`
	TitleManual  *bool   `json:"titleManual"`
	TeaserManual *bool   `json:"teaserManual"`
}

type scheduleSlotInput struct {
	Date            string                `json:"date"`
	Start           *string               `json:"start"`
	StartAt         *string               `json:"startAt"`
	LocalTime       *string               `json:"localTime"`
	Time            *string               `json:"time"`
	Timezone        string                `json:"timezone"`
	ViewerTimezone  string                `json:"viewerTimezone"`
	ViewerTZ        string                `json:"viewerTz"`
	Duration        *int                  `json:"duration"`
	DurationMinutes *int                  `json:"durationMinutes"`
	Extra           *bool                 `json:"extra"`
	OneOff          *bool                 `json:"oneOff"`
	SessionZero     *bool                 `json:"sessionZero"`
	Zero            *bool                 `json:"zero"`
	Title           *string               `json:"title"`
	Teaser          *string               `json:"teaser"`
	TitleManual     *bool                 `json:"titleManual"`
	TeaserManual    *bool                 `json:"teaserManual"`
	Content         *scheduleContentInput `json:"content"`
}

func (in scheduleSlotInput) contentPatch() scheduleContentInput {
	out := scheduleContentInput{
		Title:        in.Title,
		Teaser:       in.Teaser,
		TitleManual:  in.TitleManual,
		TeaserManual: in.TeaserManual,
	}
	if in.Content != nil {
		if in.Content.Title != nil {
			out.Title = in.Content.Title
		}
		if in.Content.Teaser != nil {
			out.Teaser = in.Content.Teaser
		}
		if in.Content.TitleManual != nil {
			out.TitleManual = in.Content.TitleManual
		}
		if in.Content.TeaserManual != nil {
			out.TeaserManual = in.Content.TeaserManual
		}
	}
	return out
}

func (in scheduleContentInput) empty() bool {
	return in.Title == nil && in.Teaser == nil &&
		in.TitleManual == nil && in.TeaserManual == nil
}

func scheduleInputDuration(in scheduleSlotInput) (int, bool) {
	if in.Duration != nil {
		return *in.Duration, true
	}
	if in.DurationMinutes != nil {
		return *in.DurationMinutes, true
	}
	return 0, false
}

func scheduleInputTime(in scheduleSlotInput, date, timezone string) (time.Time, bool, error) {
	for _, raw := range []*string{in.Start, in.StartAt} {
		if raw == nil || strings.TrimSpace(*raw) == "" {
			continue
		}
		parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(*raw))
		if err != nil {
			return time.Time{}, true, err
		}
		return parsed.UTC(), true, nil
	}
	if in.LocalTime != nil && strings.TrimSpace(*in.LocalTime) != "" {
		parsed, err := LocalInstant(date, strings.TrimSpace(*in.LocalTime), timezone)
		return parsed, true, err
	}
	if in.Time != nil && strings.TrimSpace(*in.Time) != "" {
		raw := strings.TrimSpace(*in.Time)
		if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return parsed.UTC(), true, nil
		}
		parsed, err := LocalInstant(date, raw, timezone)
		return parsed, true, err
	}
	return time.Time{}, false, nil
}

func scheduleViewerTimezone(r *http.Request, in scheduleSlotInput) string {
	if value := strings.TrimSpace(in.ViewerTimezone); value != "" {
		return value
	}
	if value := strings.TrimSpace(in.ViewerTZ); value != "" {
		return value
	}
	for _, key := range []string{"viewerTimezone", "viewerTz", "tz"} {
		if value := strings.TrimSpace(r.URL.Query().Get(key)); value != "" {
			return value
		}
	}
	return ""
}

func scheduleFindSlot(slots []CalendarSlot, slotID string) (int, CalendarSlot) {
	for i := range slots {
		if slots[i].ID == slotID {
			return i, slots[i]
		}
	}
	return -1, CalendarSlot{}
}

func scheduleSlotNotFound() error {
	return &apiError{status: http.StatusNotFound, code: "not_found"}
}

func scheduleCloneNumber(number *int) *int {
	if number == nil {
		return nil
	}
	value := *number
	return &value
}

func sameScheduleNumber(a, b *int) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func scheduleSlotViewFor(slot CalendarSlot, contents map[int]scheduleContent) scheduleSlotView {
	view := scheduleSlotView{CalendarSlot: slot}
	if slot.Number != nil {
		if content, ok := contents[*slot.Number]; ok {
			view.Title = content.title
			view.Teaser = content.teaser
		}
	}
	return view
}

func loadScheduleSlotResult(st *scheduleTx, slotID string, revision int64, moves []scheduleNumberMove) (scheduleSlotResult, error) {
	slots, err := listCalendarSlots(st.ctx, st.tx, st.campaign.ID)
	if err != nil {
		return scheduleSlotResult{}, err
	}
	index, slot := scheduleFindSlot(slots, slotID)
	if index < 0 {
		return scheduleSlotResult{}, scheduleSlotNotFound()
	}
	contents, err := loadScheduleContent(st.ctx, st.tx, st.campaign.ID)
	if err != nil {
		return scheduleSlotResult{}, err
	}
	return scheduleSlotResult{
		scheduleSlotView: scheduleSlotViewFor(slot, contents),
		Revision:         revision,
		Moves:            moves,
	}, nil
}

func bumpScheduleCampaignRevision(st *scheduleTx) (scheduleCampaign, error) {
	return scanScheduleCampaign(st.tx.QueryRowContext(st.ctx, `
		update campaign
		set revision = $1
		where id = $2
		returning `+scheduleCampaignColumns,
		st.campaign.Revision+1, st.campaign.ID))
}

func applyScheduleContent(ctx context.Context, tx *sql.Tx, campaignID string, slot CalendarSlot, patch scheduleContentInput) (bool, error) {
	if patch.empty() {
		return false, nil
	}
	if slot.Number == nil {
		return false, calendarConflict()
	}
	number := *slot.Number
	if _, err := tx.ExecContext(ctx, `
		insert into content (campaign_id, number)
		values ($1, $2)
		on conflict (campaign_id, number) do nothing`,
		campaignID, number,
	); err != nil {
		return false, err
	}
	var title, teaser sql.NullString
	var titleManual, teaserManual bool
	if err := tx.QueryRowContext(ctx, `
		select title, teaser, title_manual, teaser_manual
		from content
		where campaign_id = $1 and number = $2
		for update`,
		campaignID, number,
	).Scan(&title, &teaser, &titleManual, &teaserManual); err != nil {
		return false, err
	}
	nextTitle, nextTeaser := title, teaser
	nextTitleManual, nextTeaserManual := titleManual, teaserManual
	if patch.Title != nil {
		value, ok := boundedScheduleText(*patch.Title, 200, false)
		if !ok {
			return false, invalidInput()
		}
		if value == "" {
			nextTitle = sql.NullString{}
		} else {
			nextTitle = sql.NullString{String: value, Valid: true}
		}
		if patch.TitleManual != nil {
			nextTitleManual = *patch.TitleManual
		} else {
			nextTitleManual = true
		}
	} else if patch.TitleManual != nil {
		nextTitleManual = *patch.TitleManual
	}
	if patch.Teaser != nil {
		value, ok := boundedScheduleText(*patch.Teaser, 10000, false)
		if !ok {
			return false, invalidInput()
		}
		if value == "" {
			nextTeaser = sql.NullString{}
		} else {
			nextTeaser = sql.NullString{String: value, Valid: true}
		}
		if patch.TeaserManual != nil {
			nextTeaserManual = *patch.TeaserManual
		} else {
			nextTeaserManual = true
		}
	} else if patch.TeaserManual != nil {
		nextTeaserManual = *patch.TeaserManual
	}
	if title == nextTitle && teaser == nextTeaser &&
		titleManual == nextTitleManual && teaserManual == nextTeaserManual {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `
		update content
		set title = $1, teaser = $2, title_manual = $3, teaser_manual = $4
		where campaign_id = $5 and number = $6`,
		nextTitle, nextTeaser, nextTitleManual, nextTeaserManual,
		campaignID, number,
	); err != nil {
		return false, err
	}
	return true, nil
}

func (a App) mountScheduleSlots(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/scheduler/campaigns/{id}/slots", a.createScheduleSlot)
	mux.HandleFunc("PATCH /api/scheduler/campaigns/{id}/slots/{slot}", a.patchScheduleSlot)
	mux.HandleFunc("POST /api/scheduler/campaigns/{id}/slots/{slot}/skip", a.skipScheduleSlot)
	mux.HandleFunc("POST /api/scheduler/campaigns/{id}/slots/{slot}/restore-preview", a.previewRestoreScheduleSlot)
	mux.HandleFunc("POST /api/scheduler/campaigns/{id}/slots/{slot}/restore", a.restoreScheduleSlot)
}

func (a App) createScheduleSlot(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	var in scheduleSlotInput
	if err := readJSON(w, r, &in); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	st, ok := a.beginScheduleTx(w, r, actor, scheduleModeWrite, true)
	if !ok {
		return
	}
	defer st.close()
	if st.campaign.Status == "ended" {
		failSchedule(w, scheduleConflict("invalid_transition"))
		return
	}
	contentPatch := in.contentPatch()
	if !scheduleContentMutationAllowed(actor, contentPatch) {
		failSchedule(w, scheduleForbidden())
		return
	}

	rules, err := listRules(st.ctx, st.tx, st.campaign.ID)
	if err != nil {
		failSchedule(w, err)
		return
	}
	timezone := strings.TrimSpace(in.Timezone)
	if timezone == "" {
		date := strings.TrimSpace(in.Date)
		fallback := ""
		for _, rule := range rules {
			fallback = rule.Rule.Timezone
			if date == "" || rule.Effective <= date {
				timezone = rule.Rule.Timezone
			}
		}
		if timezone == "" {
			timezone = fallback
		}
		if timezone == "" {
			timezone = "UTC"
		}
	}
	loc, err := loadZone(timezone)
	if err != nil {
		failSchedule(w, invalidInput())
		return
	}
	viewerTZ := scheduleViewerTimezone(r, in)
	if viewerTZ != "" {
		if _, err := loadZone(viewerTZ); err != nil {
			failSchedule(w, invalidInput())
			return
		}
	}

	date := strings.TrimSpace(in.Date)
	start, hasTime, err := scheduleInputTime(in, date, timezone)
	if err != nil || !hasTime {
		failSchedule(w, invalidInput())
		return
	}
	if date == "" {
		date = start.In(loc).Format(dateLayout)
	}
	if _, err := parseCalendarDate(date); err != nil {
		failSchedule(w, invalidInput())
		return
	}
	if start.In(loc).Format(dateLayout) != date {
		failSchedule(w, calendarConflict())
		return
	}
	if !isScheduleAdmin(actor) && !start.After(st.now) {
		failSchedule(w, scheduleForbidden())
		return
	}
	duration, hasDuration := scheduleInputDuration(in)
	if !hasDuration {
		for _, rule := range rules {
			duration = rule.Duration
		}
		if duration == 0 {
			failSchedule(w, invalidInput())
			return
		}
	}
	if duration < 1 || duration > 1440 {
		failSchedule(w, invalidInput())
		return
	}
	sessionZero := false
	if in.SessionZero != nil {
		sessionZero = *in.SessionZero
	}
	if in.Zero != nil && *in.Zero {
		sessionZero = true
	}
	extra := !sessionZero
	if in.Extra != nil {
		extra = *in.Extra
	}
	if in.OneOff != nil {
		extra = *in.OneOff
	}

	var dateTaken bool
	if err := st.tx.QueryRowContext(st.ctx, `
		select exists (
			select 1 from slot where campaign_id = $1 and date = $2
		)`, st.campaign.ID, date).Scan(&dateTaken); err != nil {
		failSchedule(w, err)
		return
	}
	if dateTaken {
		failSchedule(w, calendarConflict())
		return
	}

	slotID := id()
	if _, err := st.tx.ExecContext(st.ctx, `
		insert into slot (
			campaign_id, id, date, start_at, duration_minutes, timezone,
			extra, session_zero, m1_manual
		) values ($1, $2, $3, $4, $5, $6, $7, $8, false)`,
		st.campaign.ID, slotID, date, start, duration, timezone,
		extra, sessionZero,
	); err != nil {
		failSchedule(w, err)
		return
	}
	if err := renumberCalendar(st.ctx, st.tx, st.campaign.ID, st.campaign.StartNumber, st.now, ""); err != nil {
		failSchedule(w, err)
		return
	}
	slots, err := listCalendarSlots(st.ctx, st.tx, st.campaign.ID)
	if err != nil {
		failSchedule(w, err)
		return
	}
	_, slot := scheduleFindSlot(slots, slotID)
	if _, err := applyScheduleContent(st.ctx, st.tx, st.campaign.ID, slot, contentPatch); err != nil {
		failSchedule(w, err)
		return
	}
	updated, err := bumpScheduleCampaignRevision(st)
	if err != nil {
		failSchedule(w, err)
		return
	}
	if err := a.enforceHostedEditReadiness(st); err != nil {
		failSchedule(w, err)
		return
	}
	if err := recordScheduleAudit(st.ctx, st.tx, st.campaign.ID, actor, "slot.created"); err != nil {
		failSchedule(w, err)
		return
	}
	out, err := loadScheduleSlotResult(st, slotID, updated.Revision, nil)
	if err != nil {
		failSchedule(w, err)
		return
	}
	st.commit(w, http.StatusCreated, out)
}

func (a App) patchScheduleSlot(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	var in scheduleSlotInput
	if err := readJSON(w, r, &in); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	st, ok := a.beginScheduleTx(w, r, actor, scheduleModeWrite, true)
	if !ok {
		return
	}
	defer st.close()
	if st.campaign.Status == "ended" {
		failSchedule(w, scheduleConflict("invalid_transition"))
		return
	}
	contentPatch := in.contentPatch()
	if !scheduleContentMutationAllowed(actor, contentPatch) {
		failSchedule(w, scheduleForbidden())
		return
	}

	slots, err := listCalendarSlots(st.ctx, st.tx, st.campaign.ID)
	if err != nil {
		failSchedule(w, err)
		return
	}
	slotID := r.PathValue("slot")
	index, slot := scheduleFindSlot(slots, slotID)
	if index < 0 {
		failSchedule(w, scheduleSlotNotFound())
		return
	}
	if slot.Manual || slot.Locked || slot.Cancelled {
		failSchedule(w, calendarConflict())
		return
	}
	if !scheduleSlotMutationAllowed(actor, st.campaign, slot, st.now) {
		failSchedule(w, scheduleForbidden())
		return
	}
	if !slot.Start.After(st.now) {
		failSchedule(w, calendarConflict())
		return
	}

	newStart := slot.Start
	newTimezone := slot.Timezone
	newTimeOverride := slot.TimeOverride
	if in.Start != nil || in.StartAt != nil || in.LocalTime != nil || in.Time != nil {
		timezone := slot.Timezone
		if value := strings.TrimSpace(in.Timezone); value != "" {
			if _, err := loadZone(value); err != nil {
				failSchedule(w, invalidInput())
				return
			}
			timezone = value
		}
		start, hasTime, err := scheduleInputTime(in, slot.Date, timezone)
		if err != nil || !hasTime {
			failSchedule(w, invalidInput())
			return
		}
		oldLoc, err := loadZone(slot.Timezone)
		if err != nil {
			failSchedule(w, invalidInput())
			return
		}
		newLoc, err := loadZone(timezone)
		if err != nil {
			failSchedule(w, invalidInput())
			return
		}
		if start.In(oldLoc).Format(dateLayout) != slot.Date ||
			start.In(newLoc).Format(dateLayout) != slot.Date {
			failSchedule(w, calendarConflict())
			return
		}
		if viewerTZ := scheduleViewerTimezone(r, in); viewerTZ != "" {
			viewerLoc, err := loadZone(viewerTZ)
			if err != nil {
				failSchedule(w, invalidInput())
				return
			}
			if start.In(viewerLoc).Format(dateLayout) !=
				slot.Start.In(viewerLoc).Format(dateLayout) {
				failSchedule(w, calendarConflict())
				return
			}
		}
		marker := start.In(newLoc).Format("15:04")
		newStart = start
		newTimezone = timezone
		newTimeOverride = &marker
	}

	newDuration := slot.Duration
	newDurationOverride := slot.DurationOverrideMinutes
	if duration, hasDuration := scheduleInputDuration(in); hasDuration {
		if duration < 1 || duration > 1440 {
			failSchedule(w, invalidInput())
			return
		}
		newDuration = duration
		value := duration
		newDurationOverride = &value
	}

	slotChanged := !newStart.Equal(slot.Start) ||
		newTimezone != slot.Timezone ||
		!sameScheduleString(newTimeOverride, slot.TimeOverride) ||
		newDuration != slot.Duration ||
		!sameScheduleNumber(newDurationOverride, slot.DurationOverrideMinutes)
	if slotChanged {
		if _, err := st.tx.ExecContext(st.ctx, `
			update slot
			set start_at = $1, duration_minutes = $2, timezone = $3,
				time_override = $4, duration_override_minutes = $5
			where campaign_id = $6 and id = $7 and not m1_manual`,
			newStart, newDuration, newTimezone, newTimeOverride,
			newDurationOverride, st.campaign.ID, slotID,
		); err != nil {
			failSchedule(w, err)
			return
		}
	}
	contentChanged, err := applyScheduleContent(st.ctx, st.tx, st.campaign.ID, slot, contentPatch)
	if err != nil {
		failSchedule(w, err)
		return
	}
	if !slotChanged && !contentChanged {
		out, err := loadScheduleSlotResult(st, slotID, st.campaign.Revision, nil)
		if err != nil {
			failSchedule(w, err)
			return
		}
		st.commit(w, http.StatusOK, out)
		return
	}
	updated, err := bumpScheduleCampaignRevision(st)
	if err != nil {
		failSchedule(w, err)
		return
	}
	if err := a.enforceHostedEditReadiness(st); err != nil {
		failSchedule(w, err)
		return
	}
	if err := recordScheduleAudit(st.ctx, st.tx, st.campaign.ID, actor, "slot.updated"); err != nil {
		failSchedule(w, err)
		return
	}
	out, err := loadScheduleSlotResult(st, slotID, updated.Revision, nil)
	if err != nil {
		failSchedule(w, err)
		return
	}
	st.commit(w, http.StatusOK, out)
}

func sameScheduleString(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (a App) skipScheduleSlot(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	st, ok := a.beginScheduleTx(w, r, actor, scheduleModeWrite, true)
	if !ok {
		return
	}
	defer st.close()
	if st.campaign.Status == "ended" {
		failSchedule(w, scheduleConflict("invalid_transition"))
		return
	}
	slots, err := listCalendarSlots(st.ctx, st.tx, st.campaign.ID)
	if err != nil {
		failSchedule(w, err)
		return
	}
	slotID := r.PathValue("slot")
	index, slot := scheduleFindSlot(slots, slotID)
	if index < 0 {
		failSchedule(w, scheduleSlotNotFound())
		return
	}
	if slot.Manual || slot.Locked || slot.Cancelled {
		failSchedule(w, calendarConflict())
		return
	}
	if !scheduleSlotMutationAllowed(actor, st.campaign, slot, st.now) {
		failSchedule(w, scheduleForbidden())
		return
	}
	if slot.Skipped {
		out, err := loadScheduleSlotResult(st, slotID, st.campaign.Revision, nil)
		if err != nil {
			failSchedule(w, err)
			return
		}
		st.commit(w, http.StatusOK, out)
		return
	}
	if err := CheckSkippable(slots, slot, st.now); err != nil {
		failSchedule(w, calendarConflict())
		return
	}
	if _, err := st.tx.ExecContext(st.ctx, `
		update slot set skipped = true
		where campaign_id = $1 and id = $2 and not m1_manual`,
		st.campaign.ID, slotID,
	); err != nil {
		failSchedule(w, err)
		return
	}
	if err := renumberCalendar(st.ctx, st.tx, st.campaign.ID, st.campaign.StartNumber, st.now, ""); err != nil {
		failSchedule(w, err)
		return
	}
	updated, err := bumpScheduleCampaignRevision(st)
	if err != nil {
		failSchedule(w, err)
		return
	}
	if err := a.enforceHostedEditReadiness(st); err != nil {
		failSchedule(w, err)
		return
	}
	if err := recordScheduleAudit(st.ctx, st.tx, st.campaign.ID, actor, "slot.skipped"); err != nil {
		failSchedule(w, err)
		return
	}
	out, err := loadScheduleSlotResult(st, slotID, updated.Revision, nil)
	if err != nil {
		failSchedule(w, err)
		return
	}
	st.commit(w, http.StatusOK, out)
}

func scheduleRestoreMutableID(slots []CalendarSlot, target CalendarSlot, now time.Time) (string, error) {
	if target.Start.After(now) {
		return "", nil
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
		return "", calendarConflict()
	}
	return target.ID, nil
}

func scheduleRestorableMutableID(slots []CalendarSlot, slot CalendarSlot, now time.Time) (string, error) {
	if !slot.Skipped || slot.Manual || slot.Locked || slot.Cancelled {
		return "", calendarConflict()
	}
	return scheduleRestoreMutableID(slots, slot, now)
}

func scheduleRestoreMoves(slots []CalendarSlot, targetID string, startNumber int, now time.Time, mutableStartedID string) ([]scheduleNumberMove, error) {
	numbering := make([]CalendarSlot, len(slots))
	copy(numbering, slots)
	found := false
	for i := range numbering {
		if numbering[i].Manual {
			numbering[i].Locked = true
		}
		if numbering[i].ID == targetID {
			numbering[i].Skipped = false
			found = true
		}
	}
	if !found {
		return nil, scheduleSlotNotFound()
	}
	numbers, err := NumberSlots(numbering, startNumber, now, mutableStartedID)
	if err != nil {
		return nil, calendarConflict()
	}
	moves := make([]scheduleNumberMove, 0)
	for _, slot := range slots {
		if slot.Manual {
			continue
		}
		next, ok := numbers[slot.ID]
		if !ok {
			next = nil
		}
		if sameScheduleNumber(slot.Number, next) {
			continue
		}
		moves = append(moves, scheduleNumberMove{
			SlotID: slot.ID,
			From:   scheduleCloneNumber(slot.Number),
			To:     scheduleCloneNumber(next),
		})
	}
	sort.Slice(moves, func(i, j int) bool { return moves[i].SlotID < moves[j].SlotID })
	return moves, nil
}

func scheduleMovesMatch(expected, supplied []scheduleNumberMove) bool {
	if len(expected) != len(supplied) {
		return false
	}
	bySlot := make(map[string]scheduleNumberMove, len(expected))
	for _, move := range expected {
		bySlot[move.SlotID] = move
	}
	seen := make(map[string]struct{}, len(supplied))
	for _, move := range supplied {
		if move.SlotID == "" {
			return false
		}
		if _, duplicate := seen[move.SlotID]; duplicate {
			return false
		}
		seen[move.SlotID] = struct{}{}
		want, ok := bySlot[move.SlotID]
		if !ok || !sameScheduleNumber(move.To, want.To) {
			return false
		}
		if move.fromSet && !sameScheduleNumber(move.From, want.From) {
			return false
		}
	}
	return true
}

func (a App) previewRestoreScheduleSlot(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	st, ok := a.beginScheduleTx(w, r, actor, scheduleModeWrite, true)
	if !ok {
		return
	}
	defer st.close()
	if st.campaign.Status == "ended" {
		failSchedule(w, scheduleConflict("invalid_transition"))
		return
	}
	slots, err := listCalendarSlots(st.ctx, st.tx, st.campaign.ID)
	if err != nil {
		failSchedule(w, err)
		return
	}
	slotID := r.PathValue("slot")
	index, slot := scheduleFindSlot(slots, slotID)
	if index < 0 {
		failSchedule(w, scheduleSlotNotFound())
		return
	}
	if !scheduleSlotMutationAllowed(actor, st.campaign, slot, st.now) {
		failSchedule(w, scheduleForbidden())
		return
	}
	mutableStartedID, err := scheduleRestorableMutableID(slots, slot, st.now)
	if err != nil {
		failSchedule(w, err)
		return
	}
	moves, err := scheduleRestoreMoves(slots, slotID, st.campaign.StartNumber, st.now, mutableStartedID)
	if err != nil {
		failSchedule(w, err)
		return
	}
	st.commit(w, http.StatusOK, scheduleRestorePreview{
		Revision:    st.campaign.Revision,
		SlotID:      slotID,
		Moves:       moves,
		NumberMoves: moves,
	})
}

func (a App) restoreScheduleSlot(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	var in scheduleRestoreInput
	if err := readJSON(w, r, &in); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	st, ok := a.beginScheduleTx(w, r, actor, scheduleModeWrite, true)
	if !ok {
		return
	}
	defer st.close()
	if st.campaign.Status == "ended" {
		failSchedule(w, scheduleConflict("invalid_transition"))
		return
	}
	revision := in.Revision
	if revision == nil {
		revision = in.ExpectedRevision
	}
	moves := in.Moves
	if moves == nil {
		moves = in.NumberMoves
	}
	if in.Preview != nil {
		if revision == nil {
			revision = in.Preview.Revision
			if revision == nil {
				revision = in.Preview.ExpectedRevision
			}
		}
		if moves == nil {
			moves = in.Preview.Moves
			if moves == nil {
				moves = in.Preview.NumberMoves
			}
		}
	}
	if moves == nil {
		failSchedule(w, invalidInput())
		return
	}
	if revision != nil && *revision != st.campaign.Revision {
		failSchedule(w, scheduleConflict("stale_revision"))
		return
	}

	slots, err := listCalendarSlots(st.ctx, st.tx, st.campaign.ID)
	if err != nil {
		failSchedule(w, err)
		return
	}
	slotID := r.PathValue("slot")
	index, slot := scheduleFindSlot(slots, slotID)
	if index < 0 {
		failSchedule(w, scheduleSlotNotFound())
		return
	}
	if !scheduleSlotMutationAllowed(actor, st.campaign, slot, st.now) {
		failSchedule(w, scheduleForbidden())
		return
	}
	mutableStartedID, err := scheduleRestorableMutableID(slots, slot, st.now)
	if err != nil {
		failSchedule(w, err)
		return
	}
	expected, err := scheduleRestoreMoves(slots, slotID, st.campaign.StartNumber, st.now, mutableStartedID)
	if err != nil {
		failSchedule(w, err)
		return
	}
	if !scheduleMovesMatch(expected, moves) {
		failSchedule(w, scheduleConflict("stale_preview"))
		return
	}
	if _, err := st.tx.ExecContext(st.ctx, `
		update slot set skipped = false
		where campaign_id = $1 and id = $2 and not m1_manual`,
		st.campaign.ID, slotID,
	); err != nil {
		failSchedule(w, err)
		return
	}
	if err := renumberCalendar(st.ctx, st.tx, st.campaign.ID, st.campaign.StartNumber, st.now, mutableStartedID); err != nil {
		failSchedule(w, err)
		return
	}
	updated, err := bumpScheduleCampaignRevision(st)
	if err != nil {
		failSchedule(w, err)
		return
	}
	if err := a.enforceHostedEditReadiness(st); err != nil {
		failSchedule(w, err)
		return
	}
	if err := recordScheduleAudit(st.ctx, st.tx, st.campaign.ID, actor, "slot.restored"); err != nil {
		failSchedule(w, err)
		return
	}
	out, err := loadScheduleSlotResult(st, slotID, updated.Revision, expected)
	if err != nil {
		failSchedule(w, err)
		return
	}
	st.commit(w, http.StatusOK, out)
}
