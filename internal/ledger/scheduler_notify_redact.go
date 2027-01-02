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

type notificationRedactionClaimRow struct {
	Job             notificationJob
	TargetJobID     string
	TargetChannelID string
	TargetMessageID string
}

type claimedNotificationRedaction struct {
	Token           string
	RedactionJobID  string
	TargetJobID     string
	TargetChannelID string
	TargetMessageID string
	Outbound        NotificationOutbound
}

// materializeNotificationRedactionTargets pins only sent campaign-channel
// receipts for the same slot and route. It intentionally has no age cutoff.
func materializeNotificationRedactionTargets(ctx context.Context, tx *sql.Tx, jobID string) error {
	_, err := tx.ExecContext(ctx, `
		insert into notification_redaction_target (
			redaction_job_id, target_job_id, channel_id, message_id
		)
		select r.idempotency_id, j.idempotency_id, d.destination_id, d.message_id
		from notification_job r
		join campaign c on c.id = r.campaign_id
		join notification_job j
			on j.campaign_id = r.campaign_id
			and j.slot_id = r.slot_id
		join notification_delivery d
			on d.job_id = j.idempotency_id
			and d.destination_kind = 'channel'
			and d.state = 'sent'
			and d.message_id is not null
		where ($1::text = '' or r.idempotency_id = $1::text)
			and r.kind = $2
			and r.route_scope = $3
			and r.campaign_id is not null
			and r.slot_id is not null
			and r.state in ('pending', 'partial', 'failed', 'held')
			and btrim(coalesce(c.settings->>'guildId', '')) = btrim(r.guild_id)
			and btrim(coalesce(c.settings->>'schedulingChannelId', '')) = btrim(r.channel_id)
			and j.kind in ($4, $5, $6)
			and j.route_scope = $3
			and btrim(j.guild_id) = btrim(r.guild_id)
			and btrim(j.channel_id) = btrim(r.channel_id)
			and btrim(d.destination_id) = btrim(r.channel_id)
		on conflict (redaction_job_id, target_job_id) do nothing`,
		jobID, notificationKindAttendanceRedaction, notificationRouteCampaign,
		notificationKindAttendance, notificationKindUpcoming24h, notificationKindUpcoming1h)
	return err
}

func claimNotificationRedactions(ctx context.Context, tx *sql.Tx, now time.Time) ([]claimedNotificationRedaction, notificationDispatchResult, error) {
	result := notificationDispatchResult{}
	claimed := make([]claimedNotificationRedaction, 0)
	expired := make(map[string]struct{})

	rows, err := tx.QueryContext(ctx, `
		update notification_redaction_target
		set state = 'held', claim_token = null, error_code = 'interrupted', updated_at = $1
		where state = 'claimed' and (claimed_at is null or claimed_at <= $2)
		returning redaction_job_id`,
		now, now.Add(-notificationClaimExpiry))
	if err != nil {
		return nil, result, err
	}
	for rows.Next() {
		var jobID string
		if err := rows.Scan(&jobID); err != nil {
			_ = rows.Close()
			return nil, result, err
		}
		expired[jobID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, result, err
	}
	_ = rows.Close()
	for jobID := range expired {
		if err := refreshNotificationJobState(ctx, tx, jobID, now); err != nil {
			return nil, result, err
		}
	}

	if err := materializeNotificationRedactionTargets(ctx, tx, ""); err != nil {
		return nil, result, err
	}
	rows, err = tx.QueryContext(ctx, `
		select t.redaction_job_id, t.target_job_id, t.channel_id, t.message_id,
			coalesce(r.campaign_id, ''), r.kind, r.route_scope,
			r.guild_id, r.channel_id, r.gm_id,
			coalesce(r.slot_id, ''), coalesce(r.cast_member_id, ''),
			coalesce(r.attendance_status, '')
		from notification_redaction_target t
		join notification_job r on r.idempotency_id = t.redaction_job_id
		where t.state in ('pending', 'failed')
			and t.attempts < $1
			and r.kind = $2
			and r.state in ('pending', 'partial', 'failed', 'held')
		order by r.created_at, t.redaction_job_id, t.target_job_id
		limit $3
		for update of t, r skip locked`,
		notificationMaxAttempts, notificationKindAttendanceRedaction, notificationDispatchLimit)
	if err != nil {
		return nil, result, err
	}
	pending := make([]notificationRedactionClaimRow, 0)
	for rows.Next() {
		var row notificationRedactionClaimRow
		if err := rows.Scan(
			&row.Job.IdempotencyID, &row.TargetJobID, &row.TargetChannelID, &row.TargetMessageID,
			&row.Job.CampaignID, &row.Job.Kind, &row.Job.RouteScope,
			&row.Job.GuildID, &row.Job.ChannelID, &row.Job.GMID,
			&row.Job.SlotID, &row.Job.CastMemberID, &row.Job.AttendanceStatus,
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
		reason, err := notificationRedactionTargetStale(ctx, tx, row)
		if err != nil {
			return nil, result, err
		}
		if reason != "" {
			if _, err := tx.ExecContext(ctx, `
				update notification_redaction_target
				set state = 'skipped', claim_token = null, error_code = $3, updated_at = $4
				where redaction_job_id = $1 and target_job_id = $2
					and state in ('pending', 'failed')`,
				row.Job.IdempotencyID, row.TargetJobID, reason, now); err != nil {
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
			update notification_redaction_target
			set state = 'claimed', attempts = attempts + 1, claim_token = $3,
				claimed_at = $4, error_code = null, updated_at = $4
			where redaction_job_id = $1 and target_job_id = $2
				and state in ('pending', 'failed')`,
			row.Job.IdempotencyID, row.TargetJobID, token, now)
		if err != nil {
			return nil, result, err
		}
		if n, err := update.RowsAffected(); err != nil {
			return nil, result, err
		} else if n != 1 {
			return nil, result, errors.New("ledger: notification redaction claim lost")
		}
		if _, err := tx.ExecContext(ctx, `
			update notification_job
			set state = 'claimed', updated_at = $2
			where idempotency_id = $1`,
			row.Job.IdempotencyID, now); err != nil {
			return nil, result, err
		}
		claimed = append(claimed, claimedNotificationRedaction{
			Token:           token,
			RedactionJobID:  row.Job.IdempotencyID,
			TargetJobID:     row.TargetJobID,
			TargetChannelID: row.TargetChannelID,
			TargetMessageID: row.TargetMessageID,
			Outbound: NotificationOutbound{
				IdempotencyID:    row.Job.IdempotencyID,
				CampaignID:       row.Job.CampaignID,
				Kind:             row.Job.Kind,
				RouteScope:       row.Job.RouteScope,
				GuildID:          row.Job.GuildID,
				ChannelID:        row.TargetChannelID,
				GMID:             row.Job.GMID,
				SlotID:           row.Job.SlotID,
				CastMemberID:     row.Job.CastMemberID,
				AttendanceStatus: row.Job.AttendanceStatus,
				DestinationKind:  "channel",
				DestinationID:    row.TargetChannelID,
				Method:           http.MethodPatch,
				MessageID:        row.TargetMessageID,
				Payload:          json.RawMessage(`{}`),
			},
		})
		result.Claimed++
	}
	return claimed, result, nil
}

func notificationRedactionTargetStale(ctx context.Context, tx *sql.Tx, row notificationRedactionClaimRow) (string, error) {
	job := row.Job
	if job.Kind != notificationKindAttendanceRedaction || job.RouteScope != notificationRouteCampaign ||
		job.CampaignID == "" || job.SlotID == "" {
		return "stale_payload", nil
	}
	jobGuild := normalizeNotificationValue(job.GuildID)
	jobChannel := normalizeNotificationValue(job.ChannelID)
	targetChannel := normalizeNotificationValue(row.TargetChannelID)
	targetMessage := normalizeNotificationValue(row.TargetMessageID)
	if jobGuild == "" || jobChannel == "" || targetChannel != jobChannel || targetMessage == "" {
		return "stale_route", nil
	}
	found, _, guild, channel, err := loadNotificationCampaignRoute(ctx, tx, job.CampaignID)
	if err != nil {
		return "", err
	}
	if !found {
		return "stale_campaign", nil
	}
	if guild != jobGuild || channel != jobChannel {
		return "stale_route", nil
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, `
		select exists (
			select 1
			from notification_job j
			join notification_delivery d on d.job_id = j.idempotency_id
			where j.idempotency_id = $1
				and j.campaign_id = $2
				and j.slot_id = $3
				and j.kind in ($4, $5, $6)
				and j.route_scope = $7
				and btrim(j.guild_id) = $8
				and btrim(j.channel_id) = $9
				and d.destination_kind = 'channel'
				and btrim(d.destination_id) = $9
				and d.state = 'sent'
				and d.message_id = $10
		)`,
		row.TargetJobID, job.CampaignID, job.SlotID,
		notificationKindAttendance, notificationKindUpcoming24h, notificationKindUpcoming1h,
		notificationRouteCampaign, jobGuild, jobChannel, targetMessage,
	).Scan(&exists); err != nil {
		return "", err
	}
	if !exists {
		return "stale_target", nil
	}
	return "", nil
}

func (a App) notificationRedactionStale(ctx context.Context, item claimedNotificationRedaction, now time.Time) (string, error) {
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	out := item.Outbound
	row := notificationRedactionClaimRow{
		Job: notificationJob{
			IdempotencyID:    item.RedactionJobID,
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
		TargetJobID:     item.TargetJobID,
		TargetChannelID: item.TargetChannelID,
		TargetMessageID: item.TargetMessageID,
	}
	reason, err := notificationRedactionTargetStale(ctx, tx, row)
	if err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return reason, nil
}

func classifyNotificationRedactionSend(receipt, targetMessageID string, err error) (string, string) {
	if err == nil {
		receipt = strings.TrimSpace(receipt)
		if receipt == "" || len([]rune(receipt)) > 128 || hasScheduleControl(receipt) ||
			receipt != targetMessageID {
			return "held", "invalid_receipt"
		}
		return "sent", ""
	}
	var held interface{ HeldCode() string }
	if errors.As(err, &held) {
		return "held", notificationFailureCode(held.HeldCode())
	}
	var failure *NotificationFailure
	if errors.As(err, &failure) || errors.Is(err, ErrNotificationDefiniteFailure) {
		code := "rejected"
		if failure != nil {
			code = notificationFailureCode(failure.Code)
		}
		return "failed", code
	}
	return "held", "ambiguous"
}

func (a App) runNotificationRedactions(ctx context.Context, now time.Time, claimed []claimedNotificationRedaction, result notificationDispatchResult) (notificationDispatchResult, error) {
	for _, item := range claimed {
		reason, err := a.notificationRedactionStale(ctx, item, now)
		if err != nil {
			return result, err
		}
		if reason != "" {
			if err := a.recordNotificationRedaction(item, "skipped", reason, now); err != nil {
				return result, err
			}
			result.Skipped++
			continue
		}
		sendCtx, cancel := context.WithTimeout(ctx, notificationSendTimeout)
		receipt, sendErr := a.Notify(sendCtx, item.Outbound)
		cancel()
		state, errorCode := classifyNotificationRedactionSend(receipt, item.TargetMessageID, sendErr)
		if err := a.recordNotificationRedaction(item, state, errorCode, now); err != nil {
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
	return result, nil
}

func (a App) recordNotificationRedaction(item claimedNotificationRedaction, state, errorCode string, now time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	update, err := tx.ExecContext(ctx, `
		update notification_redaction_target
		set state = $5, claim_token = null, error_code = nullif($6, ''), updated_at = $7
		where redaction_job_id = $1 and target_job_id = $2
			and channel_id = $3 and message_id = $4 and claim_token = $8`,
		item.RedactionJobID, item.TargetJobID, item.TargetChannelID,
		item.TargetMessageID, state, errorCode, now, item.Token)
	if err != nil {
		return err
	}
	if n, err := update.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errors.New("ledger: notification redaction claim lost")
	}
	if err := refreshNotificationJobState(ctx, tx, item.RedactionJobID, now); err != nil {
		return err
	}
	return tx.Commit()
}
