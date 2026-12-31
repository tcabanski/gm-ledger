// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

type notificationJob struct {
	IdempotencyID    string
	CampaignID       string
	Kind             string
	RouteScope       string
	GuildID          string
	ChannelID        string
	GMID             string
	SlotID           string
	CastMemberID     string
	AttendanceStatus string
}

type notificationPersistResult struct {
	Upcoming int `json:"upcoming"`
	Digests  int `json:"digests"`
}

type notificationRouteView struct {
	GuildID   string `json:"guildId"`
	ChannelID string `json:"channelId"`
	Timezone  string `json:"timezone"`
	Hour      int    `json:"hour"`
}

type notificationPreferenceView struct {
	AccountID string `json:"accountId"`
	DMOptIn   bool   `json:"dmOptIn"`
}

func notificationAccountID(actor sessionInfo) string {
	if actor.real != "" {
		return actor.real
	}
	return actor.effective
}

func validateNotificationRoute(route *notificationRoute) error {
	route.GuildID = normalizeNotificationValue(route.GuildID)
	route.ChannelID = normalizeNotificationValue(route.ChannelID)
	route.Timezone = normalizeNotificationValue(route.Timezone)
	if route.GuildID == "" || !validScheduleDiscordRoute(route.GuildID) ||
		route.ChannelID == "" || !validScheduleDiscordRoute(route.ChannelID) {
		return invalidInput()
	}
	if route.Timezone == "" || len([]rune(route.Timezone)) > 64 || hasScheduleControl(route.Timezone) {
		return invalidInput()
	}
	if _, err := time.LoadLocation(route.Timezone); err != nil {
		return invalidInput()
	}
	if route.Hour < 0 || route.Hour > 23 {
		return invalidInput()
	}
	route.Zone = ""
	route.DigestTimezone = ""
	route.DigestHour = 0
	return nil
}

func loadNotificationGlobalRoutes(ctx context.Context, tx *sql.Tx) ([]notificationRoute, error) {
	rows, err := tx.QueryContext(ctx, `
		select guild_id, channel_id, timezone, digest_hour
		from discord_guild
		order by guild_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	routes := make([]notificationRoute, 0)
	for rows.Next() {
		var route notificationRoute
		if err := rows.Scan(&route.GuildID, &route.ChannelID, &route.Timezone, &route.Hour); err != nil {
			return nil, err
		}
		routes = append(routes, route)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return routes, nil
}

func notificationGlobalRouteCollision(ctx context.Context, tx *sql.Tx, guildID, channelID string) error {
	var collision bool
	err := tx.QueryRowContext(ctx, `
		select exists (
			select 1 from campaign
			where status = 'active'
				and btrim(coalesce(settings->>'schedulingChannelId', '')) = $2
		) or exists (
			select 1 from discord_guild
			where channel_id = $2 and guild_id <> $1
		)`, guildID, channelID).Scan(&collision)
	if err != nil {
		return err
	}
	if collision {
		return scheduleConflict("route_conflict")
	}
	return nil
}

func campaignNotificationRouteCollision(ctx context.Context, tx *sql.Tx, channelID string) error {
	channelID = normalizeNotificationValue(channelID)
	if channelID == "" {
		return nil
	}
	var collision bool
	if err := tx.QueryRowContext(ctx, `
		select exists (
			select 1 from discord_guild where channel_id = $1
		)`, channelID).Scan(&collision); err != nil {
		return err
	}
	if collision {
		return scheduleConflict("route_conflict")
	}
	return nil
}

func enqueueNotificationJob(ctx context.Context, tx *sql.Tx, job notificationJob, payload any) error {
	raw := []byte(`{}`)
	if payload != nil {
		var err error
		raw, err = json.Marshal(payload)
		if err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		insert into notification_job (
			idempotency_id, campaign_id, kind, route_scope, guild_id, channel_id,
			gm_id, slot_id, cast_member_id, attendance_status, payload, state
		) values (
			$1, nullif($2, ''), $3, $4, $5, $6,
			$7, nullif($8, ''), nullif($9, ''), nullif($10, ''), $11::jsonb, 'pending'
		)
		on conflict (idempotency_id) do nothing`,
		job.IdempotencyID, job.CampaignID, job.Kind, job.RouteScope,
		job.GuildID, job.ChannelID, job.GMID, job.SlotID, job.CastMemberID,
		job.AttendanceStatus, string(raw),
	); err != nil {
		return err
	}
	if job.Kind != notificationKindAttendanceRedaction {
		if _, err := tx.ExecContext(ctx, `
			insert into notification_delivery (job_id, destination_kind, destination_id)
			select idempotency_id, 'channel', channel_id
			from notification_job
			where idempotency_id = $1 and kind <> $2
			on conflict (job_id, destination_kind, destination_id) do nothing`,
			job.IdempotencyID, notificationKindAttendanceRedaction); err != nil {
			return err
		}
	}
	if job.Kind == notificationKindAttendance && job.RouteScope == notificationRouteCampaign {
		if _, err := tx.ExecContext(ctx, `
			insert into notification_delivery (job_id, destination_kind, destination_id)
			select j.idempotency_id, 'dm', btrim(c.gm_id)
			from notification_job j
			join campaign c on c.id = j.campaign_id
			join discord_preference p on p.account_id = c.gm_id and p.dm_opt_in
			where j.idempotency_id = $1
				and j.kind = $2
				and j.route_scope = $3
				and btrim(j.gm_id) <> ''
				and btrim(c.gm_id) = btrim(j.gm_id)
			on conflict (job_id, destination_kind, destination_id) do nothing`,
			job.IdempotencyID, notificationKindAttendance, notificationRouteCampaign); err != nil {
			return err
		}
	}
	if job.Kind == notificationKindAttendanceRedaction {
		return materializeNotificationRedactionTargets(ctx, tx, job.IdempotencyID)
	}
	return nil
}

// persistNotificationPlan materializes clock-driven upcoming/digest jobs and
// mirrors any existing attendance intents without storing private attendance text.
func persistNotificationPlan(ctx context.Context, tx *sql.Tx, now time.Time) (notificationPersistResult, error) {
	result := notificationPersistResult{}
	routes, err := loadNotificationGlobalRoutes(ctx, tx)
	if err != nil {
		return result, err
	}

	rows, err := tx.QueryContext(ctx, `
		select id, name, short_name, status, coalesce(gm_id, ''),
			btrim(coalesce(settings->>'guildId', '')),
			btrim(coalesce(settings->>'schedulingChannelId', ''))
		from campaign
		order by id`)
	if err != nil {
		return result, err
	}
	campaigns := make([]notificationPlanCampaign, 0)
	for rows.Next() {
		var campaign notificationPlanCampaign
		if err := rows.Scan(
			&campaign.ID, &campaign.Name, &campaign.ShortName, &campaign.Status,
			&campaign.GMID, &campaign.GuildID, &campaign.SchedulingChannelID,
		); err != nil {
			_ = rows.Close()
			return result, err
		}
		campaigns = append(campaigns, campaign)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return result, err
	}
	_ = rows.Close()

	for i := range campaigns {
		if campaigns[i].Status != "active" {
			continue
		}
		slots, err := listCalendarSlots(ctx, tx, campaigns[i].ID)
		if err != nil {
			return result, err
		}
		campaigns[i].Slots = slots
	}

	plan, err := PlanNotifications(now, notificationPlanInput{
		Campaigns:    campaigns,
		GlobalRoutes: routes,
	})
	if err != nil {
		return result, err
	}
	for _, item := range plan.Upcoming {
		job := notificationJob{
			IdempotencyID: item.IdempotencyID,
			CampaignID:    item.CampaignID,
			Kind:          item.Kind,
			RouteScope:    item.RouteScope,
			GuildID:       item.GuildID,
			ChannelID:     item.ChannelID,
			GMID:          item.GMID,
			SlotID:        item.SlotID,
		}
		if err := enqueueNotificationJob(ctx, tx, job, item); err != nil {
			return result, err
		}
		result.Upcoming++
	}
	for _, item := range plan.Digests {
		job := notificationJob{
			IdempotencyID: item.IdempotencyID,
			CampaignID:    item.CampaignID,
			Kind:          item.Kind,
			RouteScope:    item.RouteScope,
			GuildID:       item.GuildID,
			ChannelID:     item.ChannelID,
			GMID:          item.GMID,
		}
		if err := enqueueNotificationJob(ctx, tx, job, item); err != nil {
			return result, err
		}
		result.Digests++
	}

	if _, err := tx.ExecContext(ctx, `
		insert into notification_job (
			idempotency_id, campaign_id, kind, route_scope, guild_id, channel_id,
			gm_id, slot_id, cast_member_id, attendance_status, payload, state
		)
		select idempotency_id, campaign_id, kind, route_scope, guild_id, channel_id,
			gm_id, slot_id, cast_member_id, status, '{}'::jsonb, 'pending'
		from notification_intent
		on conflict (idempotency_id) do nothing`); err != nil {
		return result, err
	}
	if _, err := tx.ExecContext(ctx, `
		insert into notification_delivery (job_id, destination_kind, destination_id)
		select idempotency_id, 'channel', channel_id
		from notification_job
		where kind <> $1
		on conflict (job_id, destination_kind, destination_id) do nothing`,
		notificationKindAttendanceRedaction); err != nil {
		return result, err
	}
	if _, err := tx.ExecContext(ctx, `
		insert into notification_delivery (job_id, destination_kind, destination_id)
		select j.idempotency_id, 'dm', btrim(c.gm_id)
		from notification_job j
		join campaign c on c.id = j.campaign_id
		join discord_preference p on p.account_id = c.gm_id and p.dm_opt_in
		where j.kind = $1
			and j.route_scope = $2
			and btrim(j.gm_id) <> ''
			and btrim(c.gm_id) = btrim(j.gm_id)
		on conflict (job_id, destination_kind, destination_id) do nothing`,
		notificationKindAttendance, notificationRouteCampaign); err != nil {
		return result, err
	}
	if err := materializeNotificationRedactionTargets(ctx, tx, ""); err != nil {
		return result, err
	}
	return result, nil
}

func (a App) mountScheduleNotify(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/scheduler/notifications/routes", a.listNotificationRoutes)
	mux.HandleFunc("PUT /api/scheduler/notifications/routes/{guild}", a.putNotificationRoute)
	mux.HandleFunc("DELETE /api/scheduler/notifications/routes/{guild}", a.deleteNotificationRoute)
	mux.HandleFunc("GET /api/scheduler/notifications/preferences", a.getNotificationPreference)
	mux.HandleFunc("PATCH /api/scheduler/notifications/preferences", a.patchNotificationPreference)
	mux.HandleFunc("POST /api/scheduler/notifications/plan", a.planSchedulerNotifications)
}

func (a App) listNotificationRoutes(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, false)
	if !ok {
		return
	}
	if !isScheduleAdmin(actor) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()
	routes, err := loadNotificationGlobalRoutes(ctx, tx)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	out := make([]notificationRouteView, 0, len(routes))
	for _, route := range routes {
		out = append(out, notificationRouteView{
			GuildID: route.GuildID, ChannelID: route.ChannelID,
			Timezone: route.Timezone, Hour: route.Hour,
		})
	}
	send(w, http.StatusOK, out)
}

func optionalNotificationString(a, b *string) (string, bool) {
	if a != nil && b != nil && strings.TrimSpace(*a) != strings.TrimSpace(*b) {
		return "", false
	}
	if a != nil {
		return *a, true
	}
	if b != nil {
		return *b, true
	}
	return "", false
}

func optionalNotificationInt(a, b *int) (int, bool) {
	if a != nil && b != nil && *a != *b {
		return 0, false
	}
	if a != nil {
		return *a, true
	}
	if b != nil {
		return *b, true
	}
	return 0, false
}

func (a App) putNotificationRoute(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if !isScheduleAdmin(actor) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	var in struct {
		ChannelID  string  `json:"channelId"`
		Timezone   *string `json:"timezone"`
		Zone       *string `json:"zone"`
		Hour       *int    `json:"hour"`
		MondayHour *int    `json:"mondayHour"`
	}
	if err := readJSON(w, r, &in); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	timezone, ok := optionalNotificationString(in.Timezone, in.Zone)
	if !ok {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	hour, ok := optionalNotificationInt(in.Hour, in.MondayHour)
	if !ok {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	route := notificationRoute{
		GuildID:   r.PathValue("guild"),
		ChannelID: in.ChannelID,
		Timezone:  timezone,
		Hour:      hour,
	}
	if err := validateNotificationRoute(&route); err != nil {
		failSchedule(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockScheduleSettingsScope(ctx, tx); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := notificationGlobalRouteCollision(ctx, tx, route.GuildID, route.ChannelID); err != nil {
		failSchedule(w, err)
		return
	}
	if _, err := tx.ExecContext(ctx, `
		insert into discord_guild (
			guild_id, channel_id, timezone, digest_hour, updated_by, updated_at
		) values ($1, $2, $3, $4, $5, now())
		on conflict (guild_id) do update
		set channel_id = excluded.channel_id,
			timezone = excluded.timezone,
			digest_hour = excluded.digest_hour,
			updated_by = excluded.updated_by,
			updated_at = now()`,
		route.GuildID, route.ChannelID, route.Timezone, route.Hour,
		notificationAccountID(actor),
	); err != nil {
		failSettings(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		failSettings(w, err)
		return
	}
	send(w, http.StatusOK, notificationRouteView{
		GuildID: route.GuildID, ChannelID: route.ChannelID,
		Timezone: route.Timezone, Hour: route.Hour,
	})
}

func (a App) deleteNotificationRoute(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if !isScheduleAdmin(actor) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	guildID := normalizeNotificationValue(r.PathValue("guild"))
	if guildID == "" {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockScheduleSettingsScope(ctx, tx); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	result, err := tx.ExecContext(ctx, `delete from discord_guild where guild_id = $1`, guildID)
	if err != nil {
		failSettings(w, err)
		return
	}
	if n, err := result.RowsAffected(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	} else if n == 0 {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err := tx.Commit(); err != nil {
		failSettings(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a App) getNotificationPreference(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, false)
	if !ok {
		return
	}
	if !isScheduleAdmin(actor) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	accountID := notificationAccountID(actor)
	if accountID == "" {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()
	optIn := false
	err = tx.QueryRowContext(ctx, `
		select dm_opt_in from discord_preference where account_id = $1`, accountID,
	).Scan(&optIn)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, notificationPreferenceView{
		AccountID: accountID,
		DMOptIn:   optIn,
	})
}

func (a App) patchNotificationPreference(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if !isScheduleAdmin(actor) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	accountID := notificationAccountID(actor)
	if accountID == "" {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var in struct {
		DMOptIn *bool `json:"dmOptIn"`
	}
	if err := readJSON(w, r, &in); err != nil || in.DMOptIn == nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		insert into discord_preference (account_id, dm_opt_in, updated_at)
		values ($1, $2, now())
		on conflict (account_id) do update
		set dm_opt_in = excluded.dm_opt_in, updated_at = now()`,
		accountID, *in.DMOptIn,
	); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, notificationPreferenceView{
		AccountID: accountID,
		DMOptIn:   *in.DMOptIn,
	})
}

func (a App) planSchedulerNotifications(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if !isScheduleAdmin(actor) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()
	result, err := persistNotificationPlan(ctx, tx, time.Now().UTC())
	if err != nil {
		failSchedule(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, result)
}
