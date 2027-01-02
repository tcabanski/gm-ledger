// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	notificationDispatchLimit = 20
	notificationMaxAttempts   = 3
	notificationSendTimeout   = 5 * time.Second
	notificationClaimExpiry   = 30 * time.Second
)

var (
	notificationDispatchMu sync.Mutex
	// ErrNotificationDefiniteFailure marks a peer rejection that is safe to
	// record as failed. Other transport errors stay held as ambiguous.
	ErrNotificationDefiniteFailure = errors.New("ledger: notification rejected")
)

type NotificationFailure struct {
	Code string
}

func (e *NotificationFailure) Error() string {
	return "ledger: notification rejected"
}

func (e *NotificationFailure) Unwrap() error {
	return ErrNotificationDefiniteFailure
}

type NotificationOutbound struct {
	IdempotencyID    string          `json:"idempotencyId"`
	CampaignID       string          `json:"campaignId,omitempty"`
	Kind             string          `json:"kind"`
	RouteScope       string          `json:"routeScope"`
	GuildID          string          `json:"guildId"`
	ChannelID        string          `json:"channelId"`
	GMID             string          `json:"gmId,omitempty"`
	SlotID           string          `json:"slotId,omitempty"`
	CastMemberID     string          `json:"castMemberId,omitempty"`
	AttendanceStatus string          `json:"attendanceStatus,omitempty"`
	DestinationKind  string          `json:"destinationKind"`
	DestinationID    string          `json:"destinationId"`
	Method           string          `json:"method,omitempty"`
	MessageID        string          `json:"messageId,omitempty"`
	Payload          json.RawMessage `json:"payload,omitempty"`
}

type NotificationSender func(context.Context, NotificationOutbound) (string, error)

type notificationDispatchResult struct {
	Claimed int `json:"claimed"`
	Sent    int `json:"sent"`
	Failed  int `json:"failed"`
	Held    int `json:"held"`
	Skipped int `json:"skipped"`
}

type notificationClaimRow struct {
	Job             notificationJob
	DestinationKind string
	DestinationID   string
	Payload         string
}

type claimedNotification struct {
	Token    string
	JobID    string
	Kind     string
	DestKind string
	DestID   string
	Outbound NotificationOutbound
}

func (a App) mountScheduleNotifySend(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/scheduler/notifications/dispatch", a.dispatchSchedulerNotifications)
}

func (a App) dispatchSchedulerNotifications(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if !isScheduleAdmin(actor) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	if a.Notify == nil {
		fail(w, http.StatusServiceUnavailable, "notification_dispatch_disabled")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	result, err := a.dispatchNotificationBatch(ctx, time.Now().UTC())
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, result)
}

func (a App) dispatchNotificationBatch(ctx context.Context, now time.Time) (notificationDispatchResult, error) {
	notificationDispatchMu.Lock()
	defer notificationDispatchMu.Unlock()

	result := notificationDispatchResult{}
	if a.Notify == nil {
		return result, errors.New("ledger: notification dispatch disabled")
	}
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback() }()

	claimed, result, err := claimNotificationDeliveries(ctx, tx, now)
	if err != nil {
		return notificationDispatchResult{}, err
	}
	claimedRedactions, redactionResult, err := claimNotificationRedactions(ctx, tx, now)
	if err != nil {
		return notificationDispatchResult{}, err
	}
	result.Claimed += redactionResult.Claimed
	result.Skipped += redactionResult.Skipped
	if err := tx.Commit(); err != nil {
		return notificationDispatchResult{}, err
	}

	for _, item := range claimed {
		reason, err := a.notificationSendStale(ctx, item, now)
		if err != nil {
			return result, err
		}
		if reason != "" {
			if err := a.recordNotificationSend(item, "skipped", "", reason, now); err != nil {
				return result, err
			}
			result.Skipped++
			continue
		}
		sendCtx, cancel := context.WithTimeout(ctx, notificationSendTimeout)
		receipt, sendErr := a.Notify(sendCtx, item.Outbound)
		cancel()
		state, messageID, errorCode := classifyNotificationSend(receipt, sendErr)
		if err := a.recordNotificationSend(item, state, messageID, errorCode, now); err != nil {
			return result, err
		}
		switch state {
		case "sent":
			result.Sent++
		case "failed":
			result.Failed++
		default:
			result.Held++
		}
	}
	return a.runNotificationRedactions(ctx, now, claimedRedactions, result)
}

func claimNotificationDeliveries(ctx context.Context, tx *sql.Tx, now time.Time) ([]claimedNotification, notificationDispatchResult, error) {
	result := notificationDispatchResult{}
	claimed := make([]claimedNotification, 0)

	recovered, err := tx.QueryContext(ctx, `
		update notification_delivery
		set state = 'held', claim_token = null, error_code = 'interrupted', updated_at = $1
		where state = 'claimed'
			and (claimed_at is null or claimed_at <= $2)
		returning job_id`, now, now.Add(-notificationClaimExpiry))
	if err != nil {
		return nil, result, err
	}
	recoveredJobs := make([]string, 0)
	seenJobs := make(map[string]bool)
	for recovered.Next() {
		var jobID string
		if err := recovered.Scan(&jobID); err != nil {
			_ = recovered.Close()
			return nil, result, err
		}
		if !seenJobs[jobID] {
			seenJobs[jobID] = true
			recoveredJobs = append(recoveredJobs, jobID)
		}
	}
	if err := recovered.Err(); err != nil {
		_ = recovered.Close()
		return nil, result, err
	}
	_ = recovered.Close()
	for _, jobID := range recoveredJobs {
		if err := refreshNotificationJobState(ctx, tx, jobID, now); err != nil {
			return nil, result, err
		}
	}

	rows, err := tx.QueryContext(ctx, `
		select d.job_id, d.destination_kind, d.destination_id,
			coalesce(j.campaign_id, ''), j.kind, j.route_scope,
			j.guild_id, j.channel_id, j.gm_id,
			coalesce(j.slot_id, ''), coalesce(j.cast_member_id, ''),
			coalesce(j.attendance_status, ''), j.payload::text
		from notification_delivery d
		join notification_job j on j.idempotency_id = d.job_id
		where d.state in ('pending', 'failed')
			and d.destination_kind in ('channel', 'dm')
			and d.attempts < $3
			and j.kind <> $1
			and j.state in ('pending', 'partial', 'failed', 'held')
		order by j.created_at, d.job_id, d.destination_kind, d.destination_id
		limit $2
		for update of d, j skip locked`,
		notificationKindAttendanceRedaction, notificationDispatchLimit, notificationMaxAttempts)
	if err != nil {
		return nil, result, err
	}
	pending := make([]notificationClaimRow, 0)
	for rows.Next() {
		var row notificationClaimRow
		if err := rows.Scan(
			&row.Job.IdempotencyID, &row.DestinationKind, &row.DestinationID,
			&row.Job.CampaignID, &row.Job.Kind, &row.Job.RouteScope,
			&row.Job.GuildID, &row.Job.ChannelID, &row.Job.GMID,
			&row.Job.SlotID, &row.Job.CastMemberID,
			&row.Job.AttendanceStatus, &row.Payload,
		); err != nil {
			_ = rows.Close()
			return nil, result, err
		}
		pending = append(pending, row)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, result, err
	}
	_ = rows.Close()

	for _, row := range pending {
		reason, err := notificationDeliveryStale(ctx, tx, row, now)
		if err != nil {
			return nil, result, err
		}
		if reason != "" {
			if _, err := tx.ExecContext(ctx, `
				update notification_delivery
				set state = 'skipped', claim_token = null, error_code = $4, updated_at = $5
				where job_id = $1 and destination_kind = $2 and destination_id = $3
					and state in ('pending', 'failed')`,
				row.Job.IdempotencyID, row.DestinationKind, row.DestinationID,
				reason, now,
			); err != nil {
				return nil, result, err
			}
			if err := refreshNotificationJobState(ctx, tx, row.Job.IdempotencyID, now); err != nil {
				return nil, result, err
			}
			result.Skipped++
			continue
		}

		token := id()
		update, err := tx.ExecContext(ctx, `
			update notification_delivery
			set state = 'claimed', attempts = attempts + 1, claim_token = $4,
				claimed_at = $5, message_id = null, error_code = null, updated_at = $5
			where job_id = $1 and destination_kind = $2 and destination_id = $3
				and state in ('pending', 'failed')`,
			row.Job.IdempotencyID, row.DestinationKind, row.DestinationID, token, now)
		if err != nil {
			return nil, result, err
		}
		if n, err := update.RowsAffected(); err != nil {
			return nil, result, err
		} else if n != 1 {
			return nil, result, errors.New("ledger: notification claim lost")
		}
		if _, err := tx.ExecContext(ctx, `
			update notification_job
			set state = 'claimed', updated_at = $2
			where idempotency_id = $1`,
			row.Job.IdempotencyID, now); err != nil {
			return nil, result, err
		}
		payload := json.RawMessage(append([]byte(nil), row.Payload...))
		if row.Job.Kind == notificationKindAttendance || row.Job.Kind == notificationKindAttendanceRedaction {
			payload = json.RawMessage(`{}`)
		}
		claimed = append(claimed, claimedNotification{
			Token:    token,
			JobID:    row.Job.IdempotencyID,
			Kind:     row.Job.Kind,
			DestKind: row.DestinationKind,
			DestID:   row.DestinationID,
			Outbound: NotificationOutbound{
				IdempotencyID:    row.Job.IdempotencyID,
				CampaignID:       row.Job.CampaignID,
				Kind:             row.Job.Kind,
				RouteScope:       row.Job.RouteScope,
				GuildID:          row.Job.GuildID,
				ChannelID:        row.Job.ChannelID,
				GMID:             row.Job.GMID,
				SlotID:           row.Job.SlotID,
				CastMemberID:     row.Job.CastMemberID,
				AttendanceStatus: row.Job.AttendanceStatus,
				DestinationKind:  row.DestinationKind,
				DestinationID:    row.DestinationID,
				Method:           http.MethodPost,
				Payload:          payload,
			},
		})
		result.Claimed++
	}
	return claimed, result, nil
}

func (a App) notificationSendStale(ctx context.Context, item claimedNotification, now time.Time) (string, error) {
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	out := item.Outbound
	row := notificationClaimRow{
		Job: notificationJob{
			IdempotencyID:    item.JobID,
			CampaignID:       out.CampaignID,
			Kind:             out.Kind,
			RouteScope:       out.RouteScope,
			GuildID:          out.GuildID,
			ChannelID:        out.ChannelID,
			GMID:             out.GMID,
			SlotID:           out.SlotID,
			CastMemberID:     out.CastMemberID,
			AttendanceStatus: out.AttendanceStatus,
		},
		DestinationKind: item.DestKind,
		DestinationID:   item.DestID,
		Payload:         string(out.Payload),
	}
	reason, err := notificationDeliveryStale(ctx, tx, row, now)
	if err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return reason, nil
}

func notificationDeliveryStale(ctx context.Context, tx *sql.Tx, row notificationClaimRow, now time.Time) (string, error) {
	job := row.Job
	jobGuild := normalizeNotificationValue(job.GuildID)
	jobChannel := normalizeNotificationValue(job.ChannelID)
	destinationID := normalizeNotificationValue(row.DestinationID)
	if jobGuild == "" || jobChannel == "" || destinationID == "" {
		return "stale_route", nil
	}
	switch row.DestinationKind {
	case "channel":
		if destinationID != jobChannel {
			return "stale_route", nil
		}
	case "dm":
		if job.Kind != notificationKindAttendance || job.RouteScope != notificationRouteCampaign {
			return "stale_route", nil
		}
		if normalizeNotificationValue(job.GMID) == "" || destinationID != normalizeNotificationValue(job.GMID) {
			return "stale_recipient", nil
		}
	default:
		return "stale_route", nil
	}

	switch job.Kind {
	case notificationKindAttendance:
		if job.RouteScope != notificationRouteCampaign || job.CampaignID == "" ||
			job.SlotID == "" || job.CastMemberID == "" {
			return "stale_payload", nil
		}
		found, status, guild, channel, err := loadNotificationCampaignRoute(ctx, tx, job.CampaignID)
		if err != nil {
			return "", err
		}
		if !found || status != "active" {
			return "stale_campaign", nil
		}
		if guild != jobGuild || channel != jobChannel {
			return "stale_route", nil
		}
		if row.DestinationKind == "dm" {
			var gmID string
			var optIn bool
			if err := tx.QueryRowContext(ctx, `
				select btrim(coalesce(c.gm_id, '')), coalesce(p.dm_opt_in, false)
				from campaign c
				left join discord_preference p on p.account_id = c.gm_id
				where c.id = $1`, job.CampaignID).Scan(&gmID, &optIn); err != nil {
				return "", err
			}
			if gmID != normalizeNotificationValue(job.GMID) || gmID != destinationID {
				return "stale_recipient", nil
			}
			if !optIn {
				return "stale_preference", nil
			}
		}
		return "", nil

	case notificationKindUpcoming24h, notificationKindUpcoming1h:
		if job.CampaignID == "" || job.SlotID == "" {
			return "stale_payload", nil
		}
		found, status, guild, channel, err := loadNotificationCampaignRoute(ctx, tx, job.CampaignID)
		if err != nil {
			return "", err
		}
		if !found || status != "active" {
			return "stale_campaign", nil
		}
		switch job.RouteScope {
		case notificationRouteCampaign:
			if guild != jobGuild || channel != jobChannel {
				return "stale_route", nil
			}
		case notificationRouteGlobal:
			if guild != jobGuild || channel == jobChannel {
				return "stale_route", nil
			}
			foundRoute, _, _, err := loadNotificationGlobalRoute(ctx, tx, jobGuild, jobChannel)
			if err != nil {
				return "", err
			}
			if !foundRoute {
				return "stale_route", nil
			}
		default:
			return "stale_route", nil
		}
		var payload upcomingNotification
		if err := json.Unmarshal([]byte(row.Payload), &payload); err != nil {
			return "stale_payload", nil
		}
		if payload.SlotID != "" &&
			(payload.SlotID != job.SlotID || payload.CampaignID != job.CampaignID ||
				payload.Kind != job.Kind ||
				normalizeNotificationValue(payload.GuildID) != jobGuild ||
				normalizeNotificationValue(payload.ChannelID) != jobChannel) {
			return "stale_payload", nil
		}
		if strings.HasPrefix(job.IdempotencyID, job.Kind+":") &&
			job.IdempotencyID != upcomingNotificationID(payload) {
			return "stale_payload", nil
		}
		foundSlot, start, skipped, cancelled, err := loadNotificationSlotState(ctx, tx, job.CampaignID, job.SlotID)
		if err != nil {
			return "", err
		}
		if !foundSlot {
			return "stale_slot", nil
		}
		start = start.UTC()
		if skipped || cancelled || !start.After(now) {
			return "stale_slot", nil
		}
		if !payload.Start.IsZero() && !start.Equal(payload.Start.UTC()) {
			return "stale_slot", nil
		}
		if !payload.Start.IsZero() {
			due := false
			for _, kind := range notificationKindsDue(start, now) {
				if kind == job.Kind {
					due = true
					break
				}
			}
			if !due {
				return "stale_slot", nil
			}
		}
		return "", nil

	case notificationKindWeeklyDigest:
		if job.RouteScope != notificationRouteGlobal {
			return "stale_route", nil
		}
		var payload weeklyDigestNotification
		if err := json.Unmarshal([]byte(row.Payload), &payload); err != nil {
			return "stale_payload", nil
		}
		if payload.IdempotencyID != "" && payload.IdempotencyID != job.IdempotencyID {
			return "stale_payload", nil
		}
		if payload.GuildID != "" &&
			(payload.RouteScope != "" && payload.RouteScope != notificationRouteGlobal ||
				normalizeNotificationValue(payload.GuildID) != jobGuild ||
				normalizeNotificationValue(payload.ChannelID) != jobChannel) {
			return "stale_payload", nil
		}
		foundRoute, routeTimezone, routeHour, err := loadNotificationGlobalRoute(ctx, tx, jobGuild, jobChannel)
		if err != nil {
			return "", err
		}
		if !foundRoute {
			return "stale_route", nil
		}
		if payload.Timezone != "" && payload.Timezone != routeTimezone {
			return "stale_route", nil
		}
		loc, err := time.LoadLocation(routeTimezone)
		if err != nil {
			return "stale_route", nil
		}
		if payload.WindowStart != "" || payload.WindowEnd != "" {
			windowStart, windowEnd := weeklyDigestWindow(now, loc, routeHour)
			if now.Before(windowStart) || !now.Before(windowStart.Add(2*time.Hour)) {
				return "stale_route", nil
			}
			if payload.WindowStart != windowStart.In(loc).Format(dateLayout) ||
				payload.WindowEnd != windowEnd.In(loc).Format(dateLayout) {
				return "stale_route", nil
			}
			if strings.HasPrefix(job.IdempotencyID, notificationKindWeeklyDigest+":") {
				expected := weeklyDigestNotificationID(notificationRoute{
					GuildID:   jobGuild,
					ChannelID: jobChannel,
					Timezone:  routeTimezone,
					Hour:      routeHour,
				}, windowStart, windowEnd)
				if job.IdempotencyID != expected {
					return "stale_payload", nil
				}
			}
		}
		if job.CampaignID != "" {
			found, status, guild, channel, err := loadNotificationCampaignRoute(ctx, tx, job.CampaignID)
			if err != nil {
				return "", err
			}
			if !found || status != "active" {
				return "stale_campaign", nil
			}
			if guild != jobGuild || channel == jobChannel {
				return "stale_route", nil
			}
		} else {
			var exists bool
			if err := tx.QueryRowContext(ctx, `
				select exists (
					select 1 from campaign
					where status = 'active'
						and btrim(coalesce(settings->>'guildId', '')) = $1
						and btrim(coalesce(settings->>'schedulingChannelId', '')) <> $2
				)`, jobGuild, jobChannel).Scan(&exists); err != nil {
				return "", err
			}
			if !exists {
				return "stale_campaign", nil
			}
		}
		return "", nil
	default:
		return "stale_route", nil
	}
}

func loadNotificationCampaignRoute(ctx context.Context, tx *sql.Tx, campaignID string) (bool, string, string, string, error) {
	var status, guildID, channelID string
	err := tx.QueryRowContext(ctx, `
		select status,
			btrim(coalesce(settings->>'guildId', '')),
			btrim(coalesce(settings->>'schedulingChannelId', ''))
		from campaign where id = $1`, campaignID).Scan(&status, &guildID, &channelID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", "", "", nil
	}
	if err != nil {
		return false, "", "", "", err
	}
	return true, status, guildID, channelID, nil
}

func loadNotificationGlobalRoute(ctx context.Context, tx *sql.Tx, guildID, channelID string) (bool, string, int, error) {
	var timezone string
	var hour int
	err := tx.QueryRowContext(ctx, `
		select timezone, digest_hour
		from discord_guild
		where guild_id = $1 and channel_id = $2`, guildID, channelID).Scan(&timezone, &hour)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", 0, nil
	}
	if err != nil {
		return false, "", 0, err
	}
	return true, timezone, hour, nil
}

func loadNotificationSlotState(ctx context.Context, tx *sql.Tx, campaignID, slotID string) (bool, time.Time, bool, bool, error) {
	var start time.Time
	var skipped, cancelled bool
	err := tx.QueryRowContext(ctx, `
		select start_at, skipped, cancelled
		from slot
		where campaign_id = $1 and id = $2`, campaignID, slotID).Scan(&start, &skipped, &cancelled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, time.Time{}, false, false, nil
	}
	if err != nil {
		return false, time.Time{}, false, false, err
	}
	return true, start, skipped, cancelled, nil
}

func classifyNotificationSend(receipt string, err error) (string, string, string) {
	if err == nil {
		if receipt == "" || len([]rune(receipt)) > 128 || hasScheduleControl(receipt) {
			return "held", "", "invalid_receipt"
		}
		return "sent", receipt, ""
	}
	var held interface{ HeldCode() string }
	if errors.As(err, &held) {
		return "held", "", notificationFailureCode(held.HeldCode())
	}
	var failure *NotificationFailure
	if errors.As(err, &failure) || errors.Is(err, ErrNotificationDefiniteFailure) {
		code := "rejected"
		if failure != nil {
			code = notificationFailureCode(failure.Code)
		}
		return "failed", "", code
	}
	return "held", "", "ambiguous"
}

func notificationFailureCode(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || hasScheduleControl(raw) {
		return "rejected"
	}
	runes := []rune(raw)
	if len(runes) > 100 {
		raw = string(runes[:100])
	}
	return raw
}

func (a App) recordNotificationSend(item claimedNotification, state, messageID, errorCode string, now time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	update, err := tx.ExecContext(ctx, `
		update notification_delivery
		set state = $4, claim_token = null,
			message_id = nullif($5, ''), error_code = nullif($6, ''), updated_at = $7
		where job_id = $1 and destination_kind = $2 and destination_id = $3
			and claim_token = $8`,
		item.JobID, item.DestKind, item.DestID, state, messageID, errorCode, now, item.Token)
	if err != nil {
		return err
	}
	if n, err := update.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errors.New("ledger: notification claim not found")
	}
	if err := refreshNotificationJobState(ctx, tx, item.JobID, now); err != nil {
		return err
	}
	return tx.Commit()
}

func refreshNotificationJobState(ctx context.Context, tx *sql.Tx, jobID string, now time.Time) error {
	var kind string
	if err := tx.QueryRowContext(ctx, `
		select kind from notification_job where idempotency_id = $1`, jobID).Scan(&kind); err != nil {
		return err
	}
	var sent, failed, held, claimed, pending, skipped int
	query := `
		select
			count(*) filter (where state = 'sent'),
			count(*) filter (where state = 'failed'),
			count(*) filter (where state = 'held'),
			count(*) filter (where state = 'claimed'),
			count(*) filter (where state = 'pending'),
			count(*) filter (where state = 'skipped')
		from notification_delivery
		where job_id = $1`
	if kind == notificationKindAttendanceRedaction {
		query = `
			select
				count(*) filter (where state = 'sent'),
				count(*) filter (where state = 'failed'),
				count(*) filter (where state = 'held'),
				count(*) filter (where state = 'claimed'),
				count(*) filter (where state = 'pending'),
				count(*) filter (where state = 'skipped')
			from notification_redaction_target
			where redaction_job_id = $1`
	}
	if err := tx.QueryRowContext(ctx, query, jobID).Scan(&sent, &failed, &held, &claimed, &pending, &skipped); err != nil {
		return err
	}
	state := "cancelled"
	switch {
	case held > 0:
		state = "held"
	case failed > 0 && sent > 0:
		state = "partial"
	case failed > 0:
		state = "failed"
	case claimed > 0:
		state = "claimed"
	case pending > 0 && sent > 0:
		state = "partial"
	case pending > 0:
		state = "pending"
	case sent > 0 && skipped > 0:
		state = "partial"
	case sent > 0:
		state = "sent"
	}
	_, err := tx.ExecContext(ctx, `
		update notification_job
		set state = $2, updated_at = $3
		where idempotency_id = $1`, jobID, state, now)
	return err
}
