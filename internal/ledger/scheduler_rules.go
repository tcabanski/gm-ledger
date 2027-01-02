// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"net/http"
	"time"
)

type scheduleTx struct {
	ctx      context.Context
	cancel   context.CancelFunc
	tx       *sql.Tx
	campaign scheduleCampaign
	now      time.Time
}

func (s *scheduleTx) close() {
	_ = s.tx.Rollback()
	s.cancel()
}

func (s *scheduleTx) commit(w http.ResponseWriter, status int, v any) bool {
	if err := s.tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		s.cancel()
		return false
	}
	s.cancel()
	send(w, status, v)
	return true
}

func (a App) beginScheduleTx(w http.ResponseWriter, r *http.Request, actor sessionInfo, mode string, checkIfMatch bool) (*scheduleTx, bool) {
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		cancel()
		fail(w, http.StatusInternalServerError, "internal_error")
		return nil, false
	}
	c, err := lockScheduleCampaign(ctx, tx, r.PathValue("id"), actor, mode)
	if err != nil {
		_ = tx.Rollback()
		cancel()
		failSchedule(w, err)
		return nil, false
	}
	if checkIfMatch {
		expected, ok := ifMatchRevision(r)
		if !ok {
			_ = tx.Rollback()
			cancel()
			fail(w, http.StatusUnprocessableEntity, "invalid_if_match")
			return nil, false
		}
		if expected != c.Revision {
			_ = tx.Rollback()
			cancel()
			fail(w, http.StatusConflict, "stale_revision")
			return nil, false
		}
	}
	return &scheduleTx{
		ctx:      ctx,
		cancel:   cancel,
		tx:       tx,
		campaign: c,
		now:      time.Now().UTC(),
	}, true
}

type scheduleRuleResult struct {
	scheduleCampaign
	RuleVersion
}

type scheduleSlotView struct {
	CalendarSlot
	Title  *string `json:"title"`
	Teaser *string `json:"teaser"`
}

type scheduleContent struct {
	title  *string
	teaser *string
}

func validScheduleRule(rule RuleVersion) bool {
	if _, err := parseCalendarDate(rule.Effective); err != nil {
		return false
	}
	if rule.Duration < 1 || rule.Duration > 1440 {
		return false
	}
	if len(rule.Timezone) < 1 || len(rule.Timezone) > 64 {
		return false
	}
	if rule.Pattern != "monthly" && rule.MonthlyOrdinal != 0 {
		return false
	}
	_, err := parseRule(rule.Rule)
	return err == nil
}

func loadScheduleContent(ctx context.Context, tx *sql.Tx, campaignID string) (map[int]scheduleContent, error) {
	rows, err := tx.QueryContext(ctx, `
		select number, title, teaser
		from content
		where campaign_id = $1`, campaignID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[int]scheduleContent)
	for rows.Next() {
		var number int
		var title, teaser sql.NullString
		if err := rows.Scan(&number, &title, &teaser); err != nil {
			return nil, err
		}
		var content scheduleContent
		if title.Valid {
			v := title.String
			content.title = &v
		}
		if teaser.Valid {
			v := teaser.String
			content.teaser = &v
		}
		out[number] = content
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (a App) mountScheduleRules(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/scheduler/campaigns/{id}/rules", a.getScheduleRules)
	mux.HandleFunc("PUT /api/scheduler/campaigns/{id}/rules", a.putScheduleRule)
	mux.HandleFunc("GET /api/scheduler/campaigns/{id}/slots", a.getScheduleSlots)
}

func (a App) getScheduleRules(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, false)
	if !ok {
		return
	}
	st, ok := a.beginScheduleTx(w, r, actor, scheduleModeRead, false)
	if !ok {
		return
	}
	defer st.close()

	rules, err := listRules(st.ctx, st.tx, st.campaign.ID)
	if err != nil {
		failSchedule(w, err)
		return
	}
	st.commit(w, http.StatusOK, rules)
}

func (a App) putScheduleRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	var in RuleVersion
	if err := readJSON(w, r, &in); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	st, ok := a.beginScheduleTx(w, r, actor, scheduleModeWrite, true)
	if !ok {
		return
	}
	defer st.close()

	if !validScheduleRule(in) {
		failSchedule(w, invalidInput())
		return
	}
	if st.campaign.Status == "ended" {
		failSchedule(w, scheduleConflict("invalid_transition"))
		return
	}

	rules, err := listRules(st.ctx, st.tx, st.campaign.ID)
	if err != nil {
		failSchedule(w, err)
		return
	}
	var existing *RuleVersion
	for i := range rules {
		if rules[i].Effective == in.Effective {
			existing = &rules[i]
			break
		}
	}
	if existing != nil && *existing == in {
		st.commit(w, http.StatusOK, scheduleRuleResult{
			scheduleCampaign: st.campaign,
			RuleVersion:      *existing,
		})
		return
	}

	var ordinal any
	if in.Pattern == "monthly" {
		ordinal = in.MonthlyOrdinal
	}
	if _, err := st.tx.ExecContext(st.ctx, `
		insert into recurrence_rule (
			campaign_id, effective_date, first_date, local_time, timezone,
			honors_dst, duration_minutes, pattern, monthly_ordinal
		) values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		on conflict (campaign_id, effective_date) do update set
			first_date = excluded.first_date,
			local_time = excluded.local_time,
			timezone = excluded.timezone,
			honors_dst = excluded.honors_dst,
			duration_minutes = excluded.duration_minutes,
			pattern = excluded.pattern,
			monthly_ordinal = excluded.monthly_ordinal`,
		st.campaign.ID, in.Effective, in.FirstDate, in.LocalTime, in.Timezone,
		in.HonorsDST, in.Duration, in.Pattern, ordinal,
	); err != nil {
		failSchedule(w, err)
		return
	}

	switch st.campaign.Status {
	case "setup":
	case "active", "paused":
		if err := reconcileCalendar(st.ctx, st.tx, st.campaign.ID, st.campaign.StartNumber, st.now, true); err != nil {
			failSchedule(w, err)
			return
		}
	default:
		failSchedule(w, scheduleConflict("invalid_transition"))
		return
	}
	if err := a.enforceHostedEditReadiness(st); err != nil {
		failSchedule(w, err)
		return
	}

	updated, err := scanScheduleCampaign(st.tx.QueryRowContext(st.ctx, `
		update campaign
		set revision = $1
		where id = $2
		returning `+scheduleCampaignColumns,
		st.campaign.Revision+1, st.campaign.ID))
	if err != nil {
		failSchedule(w, err)
		return
	}
	if err := recordScheduleAudit(st.ctx, st.tx, st.campaign.ID, actor, "rule.updated"); err != nil {
		failSchedule(w, err)
		return
	}
	st.commit(w, http.StatusOK, scheduleRuleResult{
		scheduleCampaign: updated,
		RuleVersion:      in,
	})
}

func (a App) getScheduleSlots(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, false)
	if !ok {
		return
	}
	st, ok := a.beginScheduleTx(w, r, actor, scheduleModeRead, false)
	if !ok {
		return
	}
	defer st.close()

	c := st.campaign
	if c.Status != "ended" {
		if err := reconcileCalendar(st.ctx, st.tx, c.ID, c.StartNumber, st.now, false); err != nil {
			failSchedule(w, err)
			return
		}
	}
	slots, err := listCalendarSlots(st.ctx, st.tx, c.ID)
	if err != nil {
		failSchedule(w, err)
		return
	}
	contents, err := loadScheduleContent(st.ctx, st.tx, c.ID)
	if err != nil {
		failSchedule(w, err)
		return
	}
	var endedAt time.Time
	if c.Status == "ended" {
		endedAt, err = time.Parse(time.RFC3339Nano, c.StatusAt)
		if err != nil {
			failSchedule(w, err)
			return
		}
	}

	privileged := isScheduleAdmin(actor) || scheduleIsGM(actor, c)
	out := make([]scheduleSlotView, 0, len(slots))
	for _, slot := range slots {
		if !privileged && !slot.Start.After(st.now) {
			continue
		}
		if c.Status == "ended" && slot.Start.After(endedAt) {
			continue
		}
		view := scheduleSlotView{CalendarSlot: slot}
		if slot.Number != nil {
			if content, ok := contents[*slot.Number]; ok {
				view.Title = content.title
				view.Teaser = content.teaser
			}
		}
		out = append(out, view)
	}
	st.commit(w, http.StatusOK, out)
}
