// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSchedulerNotifyIntegration(t *testing.T) {
	if os.Getenv("LEDGER_NOTIFY_TEST") != "1" {
		t.Skip("set LEDGER_NOTIFY_TEST=1 to run synthetic PostgreSQL notification integration test")
	}
	const notifyTestEnvironment = "synthetic-notify-test"
	root, environment, role := os.Getenv("LEDGER_SANDBOX"), os.Getenv("LEDGER_ENV"), os.Getenv("LEDGER_DB_USER")
	if root == "" || environment == "" || role == "" {
		t.Fatal("LEDGER_NOTIFY_TEST=1 requires LEDGER_SANDBOX, LEDGER_ENV and LEDGER_DB_USER")
	}
	if environment != notifyTestEnvironment {
		t.Fatalf("LEDGER_ENV must be exactly %q, got %q", notifyTestEnvironment, environment)
	}
	ctx := context.Background()
	store, err := Open(ctx, root, environment, role, true)
	if err != nil {
		t.Fatalf("Open guarded synthetic store: %v", err)
	}
	t.Cleanup(func() { _ = store.DB.Close() })
	requireEmptyNotifyTestDB(t, store.DB)

	const (
		guildID          = "111111111111111111"
		campaignChannel  = "222222222222222222"
		globalChannel    = "333333333333333333"
		separateChannel  = "444444444444444444"
		formerChannel    = "555555555555555555"
		mainCampaign     = "synthetic-campaign-main"
		separateCampaign = "synthetic-campaign-separate"
		mainSlot         = "synthetic-slot-main"
		separateSlot     = "synthetic-slot-separate"
		mainCast         = "synthetic-cast-main"
		separateCast     = "synthetic-cast-separate"
		mainGM           = "synthetic-gm-main"
		otherGM          = "synthetic-gm-other"
		privateReason    = "synthetic-private-reason-7f3a"
	)

	t.Run("Dispatch", func(t *testing.T) {
		insertNotifyCampaign(t, store.DB, mainCampaign, mainGM, guildID, campaignChannel)
		insertNotifyCampaign(t, store.DB, separateCampaign, otherGM, guildID, separateChannel)
		notifyExec(t, store.DB, `insert into discord_guild (guild_id, channel_id, timezone, digest_hour, updated_by) values ($1, $2, 'UTC', 9, $3)`, guildID, globalChannel, mainGM)
		notifyExec(t, store.DB, `insert into discord_preference (account_id, dm_opt_in) values ($1, true)`, mainGM)

		now := time.Now().UTC().Truncate(time.Second)
		start := now.Add(23 * time.Hour)
		insertNotifySlot(t, store.DB, mainCampaign, mainSlot, 1, start)
		insertNotifySlot(t, store.DB, separateCampaign, separateSlot, 1, now.Add(48*time.Hour))
		insertNotifyCast(t, store.DB, mainCampaign, mainCast, "Synthetic Main Hero")
		insertNotifyCast(t, store.DB, separateCampaign, separateCast, "Synthetic Separate Hero")

		const (
			successID   = "synthetic-notify-success"
			failID      = "synthetic-notify-definite-fail"
			ambiguousID = "synthetic-notify-ambiguous"
			revokedID   = "synthetic-notify-revoked-dm"
			globalID    = "synthetic-notify-global"
			separateID  = "synthetic-notify-separate"
		)
		attendanceJob := notificationJob{
			CampaignID: mainCampaign, Kind: notificationKindAttendance, RouteScope: notificationRouteCampaign,
			GuildID: guildID, ChannelID: campaignChannel, GMID: mainGM,
			SlotID: mainSlot, CastMemberID: mainCast, AttendanceStatus: "out",
		}
		for _, jobID := range []string{successID, failID, ambiguousID} {
			job := attendanceJob
			job.IdempotencyID = jobID
			enqueueTestNotification(t, store, job, nil)
		}
		globalPayload := upcomingNotification{
			IdempotencyID: globalID, Kind: notificationKindUpcoming24h, RouteScope: notificationRouteGlobal,
			CampaignID: mainCampaign, SlotID: mainSlot, GuildID: guildID, ChannelID: globalChannel,
			GMID: mainGM, Date: start.Format("2006-01-02"), Start: start,
		}
		enqueueTestNotification(t, store, notificationJob{
			IdempotencyID: globalID, CampaignID: mainCampaign, Kind: notificationKindUpcoming24h,
			RouteScope: notificationRouteGlobal, GuildID: guildID, ChannelID: globalChannel,
			GMID: mainGM, SlotID: mainSlot,
		}, globalPayload)
		separateJob := notificationJob{
			IdempotencyID: separateID, CampaignID: separateCampaign, Kind: notificationKindAttendance,
			RouteScope: notificationRouteCampaign, GuildID: guildID, ChannelID: separateChannel,
			GMID: otherGM, SlotID: separateSlot, CastMemberID: separateCast, AttendanceStatus: "out",
		}
		enqueueTestNotification(t, store, separateJob, nil)

		var calls []NotificationOutbound
		failAttempts := 0
		app := App{Store: store, Notify: func(_ context.Context, out NotificationOutbound) (string, error) {
			captured := out
			captured.Payload = append(json.RawMessage(nil), out.Payload...)
			calls = append(calls, captured)
			if out.IdempotencyID == ambiguousID {
				return "", errors.New("synthetic ambiguous transport")
			}
			if out.IdempotencyID == failID && out.DestinationKind == "channel" {
				failAttempts++
				if failAttempts == 1 {
					return "", &NotificationFailure{Code: "missing access"}
				}
			}
			return fmt.Sprintf("msg-%s-%s", out.IdempotencyID, out.DestinationKind), nil
		}}

		result, err := app.dispatchNotificationBatch(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		if result != (notificationDispatchResult{Claimed: 8, Sent: 5, Failed: 1, Held: 2}) {
			t.Fatalf("first dispatch result = %+v", result)
		}
		for _, jobID := range []string{successID, failID, ambiguousID, globalID, separateID} {
			if got := notifyCallCount(calls, jobID); got != map[string]int{
				successID: 2, failID: 2, ambiguousID: 2, globalID: 1, separateID: 1,
			}[jobID] {
				t.Fatalf("first dispatch calls for %s = %d", jobID, got)
			}
		}
		for _, out := range calls {
			if out.Method != http.MethodPost {
				t.Fatalf("dispatch method = %s for %s", out.Method, out.IdempotencyID)
			}
			encoded, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encoded), privateReason) {
				t.Fatalf("dispatch leaked private reason: %s", encoded)
			}
			switch out.IdempotencyID {
			case successID, failID, ambiguousID:
				if out.Kind != notificationKindAttendance || out.RouteScope != notificationRouteCampaign ||
					out.CampaignID != mainCampaign || out.GuildID != guildID || out.ChannelID != campaignChannel ||
					out.GMID != mainGM || out.SlotID != mainSlot || out.CastMemberID != mainCast ||
					out.AttendanceStatus != "out" || string(out.Payload) != "{}" {
					t.Fatalf("attendance outbound = %+v", out)
				}
				if out.DestinationKind == "channel" && out.DestinationID != campaignChannel {
					t.Fatalf("attendance channel destination = %+v", out)
				}
				if out.DestinationKind == "dm" && out.DestinationID != mainGM {
					t.Fatalf("attendance DM destination = %+v", out)
				}
			case globalID:
				if out.Kind != notificationKindUpcoming24h || out.RouteScope != notificationRouteGlobal ||
					out.CampaignID != mainCampaign || out.SlotID != mainSlot || out.GuildID != guildID ||
					out.ChannelID != globalChannel || out.DestinationKind != "channel" || out.DestinationID != globalChannel {
					t.Fatalf("global outbound = %+v", out)
				}
				var payload upcomingNotification
				if err := json.Unmarshal(out.Payload, &payload); err != nil {
					t.Fatal(err)
				}
				if payload.IdempotencyID != globalID || payload.CampaignID != mainCampaign || payload.SlotID != mainSlot ||
					payload.Kind != notificationKindUpcoming24h || payload.RouteScope != notificationRouteGlobal ||
					payload.GuildID != guildID || payload.ChannelID != globalChannel || !payload.Start.Equal(start) {
					t.Fatalf("global payload = %+v", payload)
				}
			case separateID:
				if out.Kind != notificationKindAttendance || out.RouteScope != notificationRouteCampaign ||
					out.CampaignID != separateCampaign || out.GuildID != guildID || out.ChannelID != separateChannel ||
					out.GMID != otherGM || out.SlotID != separateSlot || out.CastMemberID != separateCast ||
					out.AttendanceStatus != "out" || out.DestinationKind != "channel" || out.DestinationID != separateChannel ||
					string(out.Payload) != "{}" {
					t.Fatalf("separate campaign outbound = %+v", out)
				}
			default:
				t.Fatalf("unexpected dispatch outbound = %+v", out)
			}
		}

		requireNotifyJobState(t, store.DB, successID, "sent")
		requireNotifyDelivery(t, store.DB, successID, "channel", campaignChannel, "sent", 1, "msg-"+successID+"-channel", "")
		requireNotifyDelivery(t, store.DB, successID, "dm", mainGM, "sent", 1, "msg-"+successID+"-dm", "")
		requireNotifyJobState(t, store.DB, failID, "partial")
		requireNotifyDelivery(t, store.DB, failID, "channel", campaignChannel, "failed", 1, "", "missing access")
		requireNotifyDelivery(t, store.DB, failID, "dm", mainGM, "sent", 1, "msg-"+failID+"-dm", "")
		requireNotifyJobState(t, store.DB, ambiguousID, "held")
		requireNotifyDelivery(t, store.DB, ambiguousID, "channel", campaignChannel, "held", 1, "", "ambiguous")
		requireNotifyDelivery(t, store.DB, ambiguousID, "dm", mainGM, "held", 1, "", "ambiguous")
		requireNotifyJobState(t, store.DB, globalID, "sent")
		requireNotifyDelivery(t, store.DB, globalID, "channel", globalChannel, "sent", 1, "msg-"+globalID+"-channel", "")
		requireNotifyJobState(t, store.DB, separateID, "sent")
		requireNotifyDelivery(t, store.DB, separateID, "channel", separateChannel, "sent", 1, "msg-"+separateID+"-channel", "")

		notifyExec(t, store.DB, `update discord_preference set dm_opt_in = false where account_id = $1`, mainGM)
		revokedJob := attendanceJob
		revokedJob.IdempotencyID = revokedID
		insertNotifyJob(t, store.DB, revokedJob, "{}", "pending")
		insertNotifyDelivery(t, store.DB, revokedID, "channel", campaignChannel, "pending", 0, "")
		insertNotifyDelivery(t, store.DB, revokedID, "dm", mainGM, "pending", 0, "")

		before := make(map[string]int)
		for _, jobID := range []string{successID, failID, ambiguousID, revokedID, globalID, separateID} {
			before[jobID] = notifyCallCount(calls, jobID)
		}
		result, err = app.dispatchNotificationBatch(ctx, now.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if result != (notificationDispatchResult{Claimed: 2, Sent: 2, Skipped: 1}) {
			t.Fatalf("second dispatch result = %+v", result)
		}
		for jobID, delta := range map[string]int{
			successID: 0, failID: 1, ambiguousID: 0, revokedID: 1, globalID: 0, separateID: 0,
		} {
			if got := notifyCallCount(calls, jobID) - before[jobID]; got != delta {
				t.Fatalf("second dispatch call delta for %s = %d, want %d", jobID, got, delta)
			}
		}
		revokedChannelCalls := 0
		for _, out := range calls {
			if out.IdempotencyID == revokedID {
				if out.DestinationKind != "channel" || out.DestinationID != campaignChannel || out.Method != http.MethodPost {
					t.Fatalf("revoked DM attempt = %+v", out)
				}
				revokedChannelCalls++
			}
		}
		if revokedChannelCalls != 1 {
			t.Fatalf("revoked job calls = %d", revokedChannelCalls)
		}
		requireNotifyJobState(t, store.DB, successID, "sent")
		requireNotifyDelivery(t, store.DB, successID, "channel", campaignChannel, "sent", 1, "msg-"+successID+"-channel", "")
		requireNotifyDelivery(t, store.DB, successID, "dm", mainGM, "sent", 1, "msg-"+successID+"-dm", "")
		requireNotifyJobState(t, store.DB, failID, "sent")
		requireNotifyDelivery(t, store.DB, failID, "channel", campaignChannel, "sent", 2, "msg-"+failID+"-channel", "")
		requireNotifyDelivery(t, store.DB, failID, "dm", mainGM, "sent", 1, "msg-"+failID+"-dm", "")
		requireNotifyJobState(t, store.DB, ambiguousID, "held")
		requireNotifyDelivery(t, store.DB, ambiguousID, "channel", campaignChannel, "held", 1, "", "ambiguous")
		requireNotifyDelivery(t, store.DB, ambiguousID, "dm", mainGM, "held", 1, "", "ambiguous")
		requireNotifyJobState(t, store.DB, revokedID, "partial")
		requireNotifyDelivery(t, store.DB, revokedID, "channel", campaignChannel, "sent", 1, "msg-"+revokedID+"-channel", "")
		requireNotifyDelivery(t, store.DB, revokedID, "dm", mainGM, "skipped", 0, "", "stale_preference")
		requireNotifyDelivery(t, store.DB, globalID, "channel", globalChannel, "sent", 1, "msg-"+globalID+"-channel", "")
		requireNotifyDelivery(t, store.DB, separateID, "channel", separateChannel, "sent", 1, "msg-"+separateID+"-channel", "")
	})

	t.Run("Redaction", func(t *testing.T) {
		mainCampaign := "synthetic-redaction-campaign-main"
		separateCampaign := "synthetic-redaction-campaign-separate"
		mainSlot := "synthetic-redaction-slot-main"
		separateSlot := "synthetic-redaction-slot-separate"
		mainCast := "synthetic-redaction-cast-main"
		separateCast := "synthetic-redaction-cast-separate"
		mainGM := "synthetic-redaction-gm-main"
		otherGM := "synthetic-redaction-gm-other"
		campaignChannel := "666666666666666666"
		separateChannel := "777777777777777777"
		insertNotifyCampaign(t, store.DB, mainCampaign, mainGM, guildID, campaignChannel)
		insertNotifyCampaign(t, store.DB, separateCampaign, otherGM, guildID, separateChannel)
		now := time.Now().UTC().Truncate(time.Second)
		insertNotifySlot(t, store.DB, mainCampaign, mainSlot, 1, now.Add(-2*time.Hour))
		insertNotifySlot(t, store.DB, separateCampaign, separateSlot, 1, now.Add(24*time.Hour))
		insertNotifyCast(t, store.DB, mainCampaign, mainCast, "Synthetic Main Hero")
		insertNotifyCast(t, store.DB, separateCampaign, separateCast, "Synthetic Separate Hero")
		notifyExec(t, store.DB, `insert into attendance (campaign_id, slot_id, cast_member_id, status, private_reason, reason_author_id, reason_shared, updated_by) values ($1, $2, $3, 'out', $4, 'synthetic-player', false, 'synthetic-player')`, mainCampaign, mainSlot, mainCast, privateReason)

		const (
			histAttendance = "synthetic-history-attendance"
			histUpcoming   = "synthetic-history-upcoming"
			histFormer     = "synthetic-history-former-route"
			histGlobal     = "synthetic-history-global-route"
			histSeparate   = "synthetic-history-separate-campaign"
			redactID       = "synthetic-history-redaction"
			msgAttendance  = "synthetic-message-attendance-1"
			msgUpcoming    = "synthetic-message-upcoming-2"
			msgFormer      = "synthetic-message-former-route"
			msgGlobal      = "synthetic-message-global-route"
			msgSeparate    = "synthetic-message-separate-campaign"
			msgDM          = "synthetic-message-dm-ignored"
		)
		seedSentNotification(t, store.DB, notificationJob{
			IdempotencyID: histAttendance, CampaignID: mainCampaign, Kind: notificationKindAttendance,
			RouteScope: notificationRouteCampaign, GuildID: guildID, ChannelID: campaignChannel,
			GMID: mainGM, SlotID: mainSlot, CastMemberID: mainCast, AttendanceStatus: "out",
		}, "channel", campaignChannel, msgAttendance)
		insertNotifyDelivery(t, store.DB, histAttendance, "dm", mainGM, "sent", 1, msgDM)
		seedSentNotification(t, store.DB, notificationJob{
			IdempotencyID: histUpcoming, CampaignID: mainCampaign, Kind: notificationKindUpcoming24h,
			RouteScope: notificationRouteCampaign, GuildID: guildID, ChannelID: campaignChannel,
			GMID: mainGM, SlotID: mainSlot,
		}, "channel", campaignChannel, msgUpcoming)
		seedSentNotification(t, store.DB, notificationJob{
			IdempotencyID: histFormer, CampaignID: mainCampaign, Kind: notificationKindAttendance,
			RouteScope: notificationRouteCampaign, GuildID: guildID, ChannelID: formerChannel,
			GMID: mainGM, SlotID: mainSlot, CastMemberID: mainCast, AttendanceStatus: "out",
		}, "channel", formerChannel, msgFormer)
		seedSentNotification(t, store.DB, notificationJob{
			IdempotencyID: histGlobal, CampaignID: mainCampaign, Kind: notificationKindUpcoming24h,
			RouteScope: notificationRouteGlobal, GuildID: guildID, ChannelID: globalChannel,
			GMID: mainGM, SlotID: mainSlot,
		}, "channel", globalChannel, msgGlobal)
		seedSentNotification(t, store.DB, notificationJob{
			IdempotencyID: histSeparate, CampaignID: separateCampaign, Kind: notificationKindAttendance,
			RouteScope: notificationRouteCampaign, GuildID: guildID, ChannelID: separateChannel,
			GMID: otherGM, SlotID: separateSlot, CastMemberID: separateCast, AttendanceStatus: "out",
		}, "channel", separateChannel, msgSeparate)

		enqueueTestNotification(t, store, notificationJob{
			IdempotencyID: redactID, CampaignID: mainCampaign, Kind: notificationKindAttendanceRedaction,
			RouteScope: notificationRouteCampaign, GuildID: guildID, ChannelID: campaignChannel,
			GMID: mainGM, SlotID: mainSlot, CastMemberID: mainCast, AttendanceStatus: "out",
		}, nil)

		var calls []NotificationOutbound
		app := App{Store: store, Notify: func(_ context.Context, out NotificationOutbound) (string, error) {
			captured := out
			captured.Payload = append(json.RawMessage(nil), out.Payload...)
			calls = append(calls, captured)
			if out.Method != http.MethodPatch {
				return "", errors.New("synthetic redaction peer rejected non-PATCH")
			}
			return out.MessageID, nil
		}}
		result, err := app.dispatchNotificationBatch(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		if result != (notificationDispatchResult{Claimed: 2, Sent: 2}) {
			t.Fatalf("redaction dispatch result = %+v", result)
		}
		if len(calls) != 2 {
			t.Fatalf("redaction calls = %d: %+v", len(calls), calls)
		}
		seenMessages := make(map[string]bool)
		for _, out := range calls {
			if out.Method != http.MethodPatch {
				t.Fatalf("redaction method = %s", out.Method)
			}
			if out.IdempotencyID != redactID || out.Kind != notificationKindAttendanceRedaction ||
				out.RouteScope != notificationRouteCampaign || out.CampaignID != mainCampaign ||
				out.GuildID != guildID || out.ChannelID != campaignChannel || out.GMID != mainGM ||
				out.SlotID != mainSlot || out.CastMemberID != mainCast || out.AttendanceStatus != "out" ||
				out.DestinationKind != "channel" || out.DestinationID != campaignChannel ||
				string(out.Payload) != "{}" {
				t.Fatalf("redaction outbound = %+v", out)
			}
			if out.MessageID != msgAttendance && out.MessageID != msgUpcoming {
				t.Fatalf("redaction message id = %q", out.MessageID)
			}
			if seenMessages[out.MessageID] {
				t.Fatalf("duplicate redaction target %q", out.MessageID)
			}
			seenMessages[out.MessageID] = true
			encoded, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encoded), privateReason) {
				t.Fatalf("redaction leaked private reason: %s", encoded)
			}
		}
		if len(seenMessages) != 2 {
			t.Fatalf("redaction messages = %v", seenMessages)
		}

		rows, err := store.DB.QueryContext(ctx, `
			select target_job_id, channel_id, message_id, state, attempts, coalesce(error_code, '')
			from notification_redaction_target
			where redaction_job_id = $1
			order by target_job_id`, redactID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		wantTargets := []struct{ jobID, channel, message string }{
			{histAttendance, campaignChannel, msgAttendance},
			{histUpcoming, campaignChannel, msgUpcoming},
		}
		targetCount := 0
		for rows.Next() {
			if targetCount >= len(wantTargets) {
				t.Fatal("unexpected extra redaction target")
			}
			var jobID, channel, message, state, code string
			var attempts int
			if err := rows.Scan(&jobID, &channel, &message, &state, &attempts, &code); err != nil {
				t.Fatal(err)
			}
			want := wantTargets[targetCount]
			if jobID != want.jobID || channel != want.channel || message != want.message ||
				state != "sent" || attempts != 1 || code != "" {
				t.Fatalf("redaction target %d = %q %q %q %q %d %q", targetCount, jobID, channel, message, state, attempts, code)
			}
			targetCount++
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if targetCount != len(wantTargets) {
			t.Fatalf("redaction targets = %d", targetCount)
		}
		var totalTargets int
		if err := store.DB.QueryRowContext(ctx, `select count(*) from notification_redaction_target`).Scan(&totalTargets); err != nil {
			t.Fatal(err)
		}
		if totalTargets != len(wantTargets) {
			t.Fatalf("total redaction targets = %d", totalTargets)
		}

		requireNotifyJobState(t, store.DB, redactID, "sent")
		for _, jobID := range []string{histAttendance, histUpcoming, histFormer, histGlobal, histSeparate} {
			requireNotifyJobState(t, store.DB, jobID, "sent")
		}
		requireNotifyDelivery(t, store.DB, histAttendance, "channel", campaignChannel, "sent", 1, msgAttendance, "")
		requireNotifyDelivery(t, store.DB, histAttendance, "dm", mainGM, "sent", 1, msgDM, "")
		requireNotifyDelivery(t, store.DB, histUpcoming, "channel", campaignChannel, "sent", 1, msgUpcoming, "")
		requireNotifyDelivery(t, store.DB, histFormer, "channel", formerChannel, "sent", 1, msgFormer, "")
		requireNotifyDelivery(t, store.DB, histGlobal, "channel", globalChannel, "sent", 1, msgGlobal, "")
		requireNotifyDelivery(t, store.DB, histSeparate, "channel", separateChannel, "sent", 1, msgSeparate, "")

		var shared, private string
		if err := store.DB.QueryRowContext(ctx, `
			select coalesce(shared_reason, ''), coalesce(private_reason, '')
			from attendance where campaign_id = $1 and slot_id = $2 and cast_member_id = $3`,
			mainCampaign, mainSlot, mainCast).Scan(&shared, &private); err != nil {
			t.Fatal(err)
		}
		if shared != "" || private != privateReason {
			t.Fatalf("attendance reason shared=%q private=%q", shared, private)
		}
		var leaked int
		if err := store.DB.QueryRowContext(ctx, `
			select count(*) from notification_job where payload::text like '%' || $1 || '%'`, privateReason,
		).Scan(&leaked); err != nil {
			t.Fatal(err)
		}
		if leaked != 0 {
			t.Fatalf("notification_job payload leaked private reason in %d rows", leaked)
		}
	})

	t.Run("PlannerEndToEnd", func(t *testing.T) {
		const (
			campaignID = "synthetic-planner-campaign"
			slotID     = "synthetic-planner-slot"
			gmID       = "synthetic-planner-gm"
			channelID  = "888888888888888888"
		)
		insertNotifyCampaign(t, store.DB, campaignID, gmID, guildID, channelID)
		now := time.Now().UTC().Truncate(time.Second)
		start := now.Add(50 * time.Minute)
		insertNotifySlot(t, store.DB, campaignID, slotID, 3, start)

		tx, err := store.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		persisted, err := persistNotificationPlan(ctx, tx, now)
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if persisted.Upcoming < 1 {
			t.Fatalf("planner persisted = %+v", persisted)
		}

		var calls []NotificationOutbound
		app := App{Store: store, Notify: func(_ context.Context, out NotificationOutbound) (string, error) {
			captured := out
			captured.Payload = append(json.RawMessage(nil), out.Payload...)
			calls = append(calls, captured)
			return "msg-" + out.IdempotencyID, nil
		}}
		result, err := app.dispatchNotificationBatch(ctx, now.Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if result.Sent < 1 {
			t.Fatalf("planner dispatch = %+v", result)
		}
		found := false
		for _, out := range calls {
			if out.CampaignID != campaignID || out.ChannelID != channelID {
				continue
			}
			found = true
			if out.Method != http.MethodPost || out.Kind != notificationKindUpcoming1h ||
				out.RouteScope != notificationRouteCampaign || out.GuildID != guildID ||
				out.ChannelID != channelID || out.GMID != gmID || out.SlotID != slotID ||
				out.DestinationKind != "channel" || out.DestinationID != channelID {
				t.Fatalf("planner outbound = %+v", out)
			}
			var payload upcomingNotification
			if err := json.Unmarshal(out.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			expectedID := upcomingNotificationID(payload)
			if out.IdempotencyID != expectedID || payload.IdempotencyID != expectedID ||
				payload.Kind != notificationKindUpcoming1h || payload.RouteScope != notificationRouteCampaign ||
				payload.CampaignID != campaignID || payload.CampaignName != "Synthetic "+campaignID ||
				payload.SlotID != slotID || payload.GuildID != guildID || payload.ChannelID != channelID ||
				payload.GMID != gmID || payload.Number == nil || *payload.Number != 3 ||
				!payload.Start.Equal(start) || payload.Date != start.UTC().Format("2006-01-02") {
				t.Fatalf("planner payload = %+v (outbound id %q, expected %q)", payload, out.IdempotencyID, expectedID)
			}
		}
		if !found {
			t.Fatalf("planner did not dispatch campaign %s: %+v", campaignID, calls)
		}
	})

	t.Run("PublicReasonMasking", func(t *testing.T) {
		const (
			sharedText = "synthetic-shared-reason"
			notesText  = "synthetic-gm-notes"
			playerID   = "synthetic-player"
			campaignID = "synthetic-masking-campaign"
			slotID     = "synthetic-masking-slot"
			castID     = "synthetic-masking-cast"
			gmID       = "synthetic-masking-gm"
		)
		campaign := scheduleCampaign{ID: campaignID, GMID: gmID}
		slot := CalendarSlot{ID: slotID}
		member := scheduleCastMember{ID: castID, Character: "Synthetic Hero", DiscordID: func() *string {
			value := playerID
			return &value
		}()}
		sharedRow, _, err := applyAttendanceChange(nil, playerID, attendanceChange{
			statusSet: true, status: "out", reasonSet: true, reason: sharedText, sharedSet: true, shared: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		sharedRow.notes = sql.NullString{String: notesText, Valid: true}
		publicActor := sessionInfo{effective: "synthetic-other-player", mode: "player"}
		publicShared := attendanceRecordFor(sharedRow, member, campaign, slot, publicActor)
		if publicShared.Reason == nil || *publicShared.Reason != sharedText || publicShared.PrivateReason != nil ||
			publicShared.Notes != nil || !publicShared.Shared || publicShared.Private {
			t.Fatalf("public shared record = %+v", publicShared)
		}
		privateRow, _, err := applyAttendanceChange(&sharedRow, playerID, attendanceChange{
			reasonSet: true, reason: privateReason, sharedSet: true, shared: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !privateRow.privateReason.Valid || privateRow.privateReason.String != privateReason ||
			privateRow.sharedReason.Valid || privateRow.reasonShared {
			t.Fatalf("shared to private row = %+v", privateRow)
		}
		publicPrivate := attendanceRecordFor(privateRow, member, campaign, slot, publicActor)
		if publicPrivate.Reason != nil || publicPrivate.PrivateReason != nil || publicPrivate.Private || publicPrivate.Notes != nil {
			t.Fatalf("public private record = %+v", publicPrivate)
		}
		encoded, err := json.Marshal(publicPrivate)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), privateReason) || strings.Contains(string(encoded), notesText) {
			t.Fatalf("public record leaked private fields: %s", encoded)
		}
		author := sessionInfo{effective: playerID, mode: "normal"}
		authorRecord := attendanceRecordFor(privateRow, member, campaign, slot, author)
		if authorRecord.Reason == nil || *authorRecord.Reason != privateReason || authorRecord.PrivateReason == nil ||
			*authorRecord.PrivateReason != privateReason || !authorRecord.Private || authorRecord.Notes != nil {
			t.Fatalf("author record = %+v", authorRecord)
		}
		gmRecord := attendanceRecordFor(privateRow, member, campaign, slot, sessionInfo{effective: gmID, mode: "normal"})
		if gmRecord.Reason == nil || *gmRecord.Reason != privateReason || gmRecord.PrivateReason == nil ||
			gmRecord.Notes == nil || *gmRecord.Notes != notesText {
			t.Fatalf("GM record = %+v", gmRecord)
		}
	})
}

func requireEmptyNotifyTestDB(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	checks := []struct {
		table string
		query string
	}{
		{"account", `select count(*) from account where id <> 'fixture-operator'`},
		{"acting_audit", `select count(*) from acting_audit`},
		{"api_key", `select count(*) from api_key`},
		{"attendance", `select count(*) from attendance`},
		{"audit", `select count(*) from audit`},
		{"campaign", `select count(*) from campaign`},
		{"cast_member", `select count(*) from cast_member`},
		{"claim_receipt", `select count(*) from claim_receipt`},
		{"content", `select count(*) from content`},
		{"discord_guild", `select count(*) from discord_guild`},
		{"discord_interaction_receipt", `select count(*) from discord_interaction_receipt`},
		{"discord_preference", `select count(*) from discord_preference`},
		{"job", `select count(*) from job`},
		{"job_event", `select count(*) from job_event`},
		{"login_session", `select count(*) from login_session`},
		{"notification_delivery", `select count(*) from notification_delivery`},
		{"notification_intent", `select count(*) from notification_intent`},
		{"notification_job", `select count(*) from notification_job`},
		{"notification_redaction_target", `select count(*) from notification_redaction_target`},
		{"oauth_state", `select count(*) from oauth_state`},
		{"operator_grant", `select count(*) from operator_grant where account_id <> 'fixture-operator'`},
		{"recurrence_rule", `select count(*) from recurrence_rule`},
		{"slot", `select count(*) from slot`},
		{"worker", `select count(*) from worker`},
		{"worker_folder", `select count(*) from worker_folder`},
	}
	for _, check := range checks {
		var count int
		if err := db.QueryRowContext(ctx, check.query).Scan(&count); err != nil {
			t.Fatalf("inspect %s before notification integration test: %v", check.table, err)
		}
		if count != 0 {
			t.Fatalf("refusing notification integration test: %s contains %d unexpected data row(s); use a fresh %s database",
				check.table, count, "synthetic-notify-test")
		}
	}
}

func notifyExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("exec %s: %v", query, err)
	}
}

func insertNotifyCampaign(t *testing.T, db *sql.DB, campaignID, gmID, guildID, channelID string) {
	t.Helper()
	notifyExec(t, db, `insert into account (id, name) values ($1, $1) on conflict (id) do nothing`, gmID)
	settings := fmt.Sprintf(`{"guildId":%q,"schedulingChannelId":%q}`, guildID, channelID)
	notifyExec(t, db, `
		insert into campaign (id, owner_id, name, revision, status, gm_id, settings)
		values ($1, $2, $3, 1, 'active', $2, $4::jsonb)`,
		campaignID, gmID, "Synthetic "+campaignID, settings)
}

func insertNotifySlot(t *testing.T, db *sql.DB, campaignID, slotID string, number int, start time.Time) {
	t.Helper()
	notifyExec(t, db, `
		insert into slot (campaign_id, id, number, date, start_at, duration_minutes)
		values ($1, $2, $3, $4::date, $5, 120)`,
		campaignID, slotID, number, start.UTC().Format("2006-01-02"), start.UTC())
}

func insertNotifyCast(t *testing.T, db *sql.DB, campaignID, castID, character string) {
	t.Helper()
	notifyExec(t, db, `insert into cast_member (campaign_id, id, character) values ($1, $2, $3)`,
		campaignID, castID, character)
}

func enqueueTestNotification(t *testing.T, store *Store, job notificationJob, payload any) {
	t.Helper()
	ctx := context.Background()
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := enqueueNotificationJob(ctx, tx, job, payload); err != nil {
		_ = tx.Rollback()
		t.Fatalf("enqueue notification %s: %v", job.IdempotencyID, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit notification %s: %v", job.IdempotencyID, err)
	}
}

func insertNotifyJob(t *testing.T, db *sql.DB, job notificationJob, payload, state string) {
	t.Helper()
	notifyExec(t, db, `
		insert into notification_job (
			idempotency_id, campaign_id, kind, route_scope, guild_id, channel_id,
			gm_id, slot_id, cast_member_id, attendance_status, payload, state
		) values (
			$1, nullif($2, ''), $3, $4, $5, $6, $7, nullif($8, ''), nullif($9, ''), nullif($10, ''), $11::jsonb, $12
		)`,
		job.IdempotencyID, job.CampaignID, job.Kind, job.RouteScope, job.GuildID, job.ChannelID,
		job.GMID, job.SlotID, job.CastMemberID, job.AttendanceStatus, payload, state)
}

func insertNotifyDelivery(t *testing.T, db *sql.DB, jobID, kind, destination, state string, attempts int, messageID string) {
	t.Helper()
	notifyExec(t, db, `
		insert into notification_delivery (job_id, destination_kind, destination_id, state, attempts, message_id)
		values ($1, $2, $3, $4, $5, nullif($6, ''))`,
		jobID, kind, destination, state, attempts, messageID)
}

func seedSentNotification(t *testing.T, db *sql.DB, job notificationJob, kind, destination, messageID string) {
	t.Helper()
	insertNotifyJob(t, db, job, "{}", "sent")
	insertNotifyDelivery(t, db, job.IdempotencyID, kind, destination, "sent", 1, messageID)
}

func notifyCallCount(calls []NotificationOutbound, jobID string) int {
	count := 0
	for _, out := range calls {
		if out.IdempotencyID == jobID {
			count++
		}
	}
	return count
}

func requireNotifyJobState(t *testing.T, db *sql.DB, jobID, want string) {
	t.Helper()
	var state string
	if err := db.QueryRowContext(context.Background(),
		`select state from notification_job where idempotency_id = $1`, jobID).Scan(&state); err != nil {
		t.Fatalf("job %s state: %v", jobID, err)
	}
	if state != want {
		t.Fatalf("job %s state = %q, want %q", jobID, state, want)
	}
}

func requireNotifyDelivery(t *testing.T, db *sql.DB, jobID, kind, destination, wantState string, wantAttempts int, wantMessage, wantCode string) {
	t.Helper()
	var state string
	var attempts int
	var message, code sql.NullString
	if err := db.QueryRowContext(context.Background(), `
		select state, attempts, message_id, error_code
		from notification_delivery
		where job_id = $1 and destination_kind = $2 and destination_id = $3`,
		jobID, kind, destination).Scan(&state, &attempts, &message, &code); err != nil {
		t.Fatalf("delivery %s/%s/%s: %v", jobID, kind, destination, err)
	}
	if state != wantState || attempts != wantAttempts || message.String != wantMessage || code.String != wantCode {
		t.Fatalf("delivery %s/%s/%s = state=%q attempts=%d message=%q code=%q, want state=%q attempts=%d message=%q code=%q",
			jobID, kind, destination, state, attempts, message.String, code.String,
			wantState, wantAttempts, wantMessage, wantCode)
	}
}
