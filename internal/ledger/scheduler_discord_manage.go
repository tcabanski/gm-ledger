// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	discordCustomIDMax          = 100
	discordConfirmSlotIDMax     = 64
	discordContentMax           = 2000
	discordActionRowType        = 1
	discordButtonType           = 2
	discordButtonStylePrimary   = 1
	discordButtonStyleSecondary = 2
	discordButtonStyleSuccess   = 3
	discordButtonStyleDanger    = 4
	discordContentManageReject  = "Moderation action was not applied."
	discordContentManageCancel  = "Moderation action cancelled."
)

type discordManageAction int

const (
	discordManageNone discordManageAction = iota
	discordManagePanel
	discordManagePreviewSkip
	discordManagePreviewRestore
	discordManageConfirmSkip
	discordManageConfirmRestore
	discordManageCancel
)

type discordManageToken struct {
	action   discordManageAction
	slotID   string
	revision int64
}

type discordManageControls struct {
	Skip    bool
	Restore bool
}

func validDiscordManageSlotID(value string) bool {
	if !validDiscordValue(value, discordCustomIDMax) {
		return false
	}
	for _, r := range value {
		if unicode.IsSpace(r) || r == ':' {
			return false
		}
	}
	return true
}

func validDiscordConfirmSlotID(value string) bool {
	return len(value) <= discordConfirmSlotIDMax && validDiscordManageSlotID(value)
}

func parseDiscordManageRevision(raw string) (int64, bool) {
	if raw == "" {
		return 0, false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, false
		}
	}
	revision, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || revision <= 0 || strconv.FormatInt(revision, 10) != raw {
		return 0, false
	}
	return revision, true
}

func parseDiscordManageToken(raw string) (discordManageToken, bool) {
	if raw == "" || len(raw) > discordCustomIDMax || strings.TrimSpace(raw) != raw ||
		hasScheduleControl(raw) {
		return discordManageToken{}, false
	}
	if raw == "cancel" {
		return discordManageToken{action: discordManageCancel}, true
	}
	for _, item := range []struct {
		prefix string
		action discordManageAction
	}{
		{"manage:", discordManagePanel},
		{"skip:", discordManagePreviewSkip},
		{"restore:", discordManagePreviewRestore},
	} {
		if !strings.HasPrefix(raw, item.prefix) {
			continue
		}
		slotID := strings.TrimPrefix(raw, item.prefix)
		if !validDiscordManageSlotID(slotID) {
			return discordManageToken{}, false
		}
		return discordManageToken{action: item.action, slotID: slotID}, true
	}
	for _, item := range []struct {
		prefix string
		action discordManageAction
	}{
		{"confirm-skip:", discordManageConfirmSkip},
		{"confirm-restore:", discordManageConfirmRestore},
	} {
		if !strings.HasPrefix(raw, item.prefix) {
			continue
		}
		rest := strings.TrimPrefix(raw, item.prefix)
		index := strings.LastIndexByte(rest, ':')
		if index <= 0 || index == len(rest)-1 {
			return discordManageToken{}, false
		}
		slotID := rest[:index]
		if !validDiscordConfirmSlotID(slotID) {
			return discordManageToken{}, false
		}
		revision, ok := parseDiscordManageRevision(rest[index+1:])
		if !ok {
			return discordManageToken{}, false
		}
		return discordManageToken{
			action: item.action, slotID: slotID, revision: revision,
		}, true
	}
	return discordManageToken{}, false
}

func discordManageCustomID(action discordManageAction, slotID string) (string, bool) {
	var prefix string
	switch action {
	case discordManagePanel:
		prefix = "manage:"
	case discordManagePreviewSkip:
		prefix = "skip:"
	case discordManagePreviewRestore:
		prefix = "restore:"
	default:
		return "", false
	}
	if !validDiscordManageSlotID(slotID) {
		return "", false
	}
	raw := prefix + slotID
	if len(raw) > discordCustomIDMax || hasScheduleControl(raw) {
		return "", false
	}
	return raw, true
}

func discordConfirmCustomID(action discordManageAction, slotID string, revision int64) (string, bool) {
	var prefix string
	switch action {
	case discordManageConfirmSkip:
		prefix = "confirm-skip:"
	case discordManageConfirmRestore:
		prefix = "confirm-restore:"
	default:
		return "", false
	}
	if !validDiscordConfirmSlotID(slotID) || revision <= 0 {
		return "", false
	}
	raw := prefix + slotID + ":" + strconv.FormatInt(revision, 10)
	if len(raw) > discordCustomIDMax || hasScheduleControl(raw) {
		return "", false
	}
	return raw, true
}

func discordManageActor(ctx context.Context, tx *sql.Tx, campaign scheduleCampaign, userID string) (sessionInfo, bool, error) {
	var live bool
	if err := tx.QueryRowContext(ctx, `
		select exists (select 1 from account where id = $1)`, userID,
	).Scan(&live); err != nil {
		return sessionInfo{}, false, err
	}
	if !live {
		return sessionInfo{}, false, nil
	}
	var grant bool
	if err := tx.QueryRowContext(ctx, `
		select exists (select 1 from operator_grant where account_id = $1)`, userID,
	).Scan(&grant); err != nil {
		return sessionInfo{}, false, err
	}
	actor := sessionInfo{
		real:      userID,
		effective: userID,
		mode:      "normal",
		operator:  grant,
		liveGrant: grant,
	}
	return actor, true, nil
}

func discordManageIsModerator(actor sessionInfo, campaign scheduleCampaign) bool {
	return isScheduleAdmin(actor) || scheduleIsGM(actor, campaign)
}

func (a App) handleDiscordManageInteraction(ctx context.Context, tx *sql.Tx, in discordInteraction, now time.Time) (discordInteractionResponse, error) {
	if in.Data == nil {
		return discordPrivateResponse(discordContentUnsupported), nil
	}
	customID := in.Data.CustomID
	if customID == "" {
		customID = in.Data.Name
	}
	token, ok := parseDiscordManageToken(customID)
	if !ok {
		return discordPrivateResponse(discordContentUnsupported), nil
	}
	if !validDiscordValue(in.GuildID, 64) || !validDiscordValue(in.ChannelID, 64) {
		return discordPrivateResponse(discordContentUnsupported), nil
	}
	userID, ok := discordInteractionUserID(in)
	if !ok {
		return discordPrivateResponse(discordContentUnsupported), nil
	}
	campaign, found, err := lockDiscordCampaign(ctx, tx, in.GuildID, in.ChannelID)
	if err != nil {
		return discordInteractionResponse{}, err
	}
	if !found {
		return discordPrivateResponse(discordContentUnsupported), nil
	}
	actor, live, err := discordManageActor(ctx, tx, campaign, userID)
	if err != nil {
		return discordInteractionResponse{}, err
	}
	if !live {
		return discordPrivateResponse(discordContentUnsupported), nil
	}
	if token.action == discordManageCancel {
		return discordPrivateResponse(discordContentManageCancel), nil
	}
	moderator := discordManageIsModerator(actor, campaign)
	if !moderator {
		if token.action == discordManagePanel {
			return discordPrivateResponse(discordContentUnsupported), nil
		}
		return discordPrivateResponse(discordContentManageReject), nil
	}

	slots, err := listCalendarSlots(ctx, tx, campaign.ID)
	if err != nil {
		return discordInteractionResponse{}, err
	}
	index, slot := scheduleFindSlot(slots, token.slotID)
	if index < 0 {
		return discordPrivateResponse(discordContentManageReject), nil
	}
	if token.action != discordManagePanel &&
		!discordManageSlotActionAllowed(actor, campaign, slot, token.action, now) {
		return discordPrivateResponse(discordContentManageReject), nil
	}
	switch token.action {
	case discordManagePanel:
		return a.discordManagePanel(ctx, tx, campaign, slots, slot, actor, moderator, now)
	case discordManagePreviewSkip:
		moves, err := discordSkipPreview(slots, slot, campaign.StartNumber, now)
		if err != nil {
			return discordPrivateResponse(discordContentManageReject), nil
		}
		confirmID, ok := discordConfirmCustomID(discordManageConfirmSkip, slot.ID, campaign.Revision)
		if !ok {
			return discordPrivateResponse(discordContentManageReject), nil
		}
		content := formatDiscordMovePreview(
			formatDiscordSlotHeader("Skip preview", slot, campaign.Revision), moves,
		)
		row := makeDiscordActionRow(
			discordButton{
				Type: discordButtonType, Style: discordButtonStyleDanger,
				Label: "Confirm skip", CustomID: confirmID,
			},
			discordButton{
				Type: discordButtonType, Style: discordButtonStyleSecondary,
				Label: "Cancel", CustomID: "cancel",
			},
		)
		return discordPrivateControlsResponse(content, row), nil
	case discordManagePreviewRestore:
		_, moves, err := discordRestorePreview(slots, slot, campaign.StartNumber, now)
		if err != nil {
			return discordPrivateResponse(discordContentManageReject), nil
		}
		confirmID, ok := discordConfirmCustomID(discordManageConfirmRestore, slot.ID, campaign.Revision)
		if !ok {
			return discordPrivateResponse(discordContentManageReject), nil
		}
		content := formatDiscordMovePreview(
			formatDiscordSlotHeader("Restore preview", slot, campaign.Revision), moves,
		)
		row := makeDiscordActionRow(
			discordButton{
				Type: discordButtonType, Style: discordButtonStyleSuccess,
				Label: "Confirm restore", CustomID: confirmID,
			},
			discordButton{
				Type: discordButtonType, Style: discordButtonStyleSecondary,
				Label: "Cancel", CustomID: "cancel",
			},
		)
		return discordPrivateControlsResponse(content, row), nil
	case discordManageConfirmSkip:
		if token.revision != campaign.Revision {
			return discordPrivateResponse(discordContentManageReject), nil
		}
		moves, err := discordSkipPreview(slots, slot, campaign.StartNumber, now)
		if err != nil {
			return discordPrivateResponse(discordContentManageReject), nil
		}
		result, err := tx.ExecContext(ctx, `
			update slot set skipped = true
			where campaign_id = $1 and id = $2 and not m1_manual`,
			campaign.ID, slot.ID)
		if err != nil {
			return discordInteractionResponse{}, err
		}
		if n, err := result.RowsAffected(); err != nil {
			return discordInteractionResponse{}, err
		} else if n != 1 {
			return discordPrivateResponse(discordContentManageReject), nil
		}
		if err := renumberCalendar(ctx, tx, campaign.ID, campaign.StartNumber, now, ""); err != nil {
			return discordInteractionResponse{}, err
		}
		updated, err := bumpDiscordManageRevision(ctx, tx, campaign, now)
		if err != nil {
			return discordInteractionResponse{}, err
		}
		if err := recordScheduleAudit(ctx, tx, campaign.ID, actor, "slot.skipped"); err != nil {
			return discordInteractionResponse{}, err
		}
		content := formatDiscordMovePreview(
			formatDiscordSlotHeader("Session skipped", slot, updated.Revision), moves,
		)
		return discordPrivateControlsResponse(content, discordManageRefreshRow(slot.ID)), nil
	case discordManageConfirmRestore:
		if token.revision != campaign.Revision {
			return discordPrivateResponse(discordContentManageReject), nil
		}
		mutableStartedID, moves, err := discordRestorePreview(slots, slot, campaign.StartNumber, now)
		if err != nil {
			return discordPrivateResponse(discordContentManageReject), nil
		}
		result, err := tx.ExecContext(ctx, `
			update slot set skipped = false
			where campaign_id = $1 and id = $2 and not m1_manual`,
			campaign.ID, slot.ID)
		if err != nil {
			return discordInteractionResponse{}, err
		}
		if n, err := result.RowsAffected(); err != nil {
			return discordInteractionResponse{}, err
		} else if n != 1 {
			return discordPrivateResponse(discordContentManageReject), nil
		}
		if err := renumberCalendar(ctx, tx, campaign.ID, campaign.StartNumber, now, mutableStartedID); err != nil {
			return discordInteractionResponse{}, err
		}
		updated, err := bumpDiscordManageRevision(ctx, tx, campaign, now)
		if err != nil {
			return discordInteractionResponse{}, err
		}
		if err := recordScheduleAudit(ctx, tx, campaign.ID, actor, "slot.restored"); err != nil {
			return discordInteractionResponse{}, err
		}
		content := formatDiscordMovePreview(
			formatDiscordSlotHeader("Session restored", slot, updated.Revision), moves,
		)
		return discordPrivateControlsResponse(content, discordManageRefreshRow(slot.ID)), nil
	}
	return discordPrivateResponse(discordContentUnsupported), nil
}

func discordManageSlotActionAllowed(actor sessionInfo, campaign scheduleCampaign, slot CalendarSlot, action discordManageAction, now time.Time) bool {
	switch action {
	case discordManagePanel:
		return discordManageIsModerator(actor, campaign)
	case discordManagePreviewSkip, discordManageConfirmSkip:
		return slot.Start.After(now) &&
			(isScheduleAdmin(actor) || scheduleIsGM(actor, campaign))
	case discordManagePreviewRestore, discordManageConfirmRestore:
		return scheduleSlotMutationAllowed(actor, campaign, slot, now)
	default:
		return false
	}
}

func bumpDiscordManageRevision(ctx context.Context, tx *sql.Tx, campaign scheduleCampaign, now time.Time) (scheduleCampaign, error) {
	st := &scheduleTx{ctx: ctx, tx: tx, campaign: campaign, now: now}
	return bumpScheduleCampaignRevision(st)
}

func (a App) discordManagePanel(ctx context.Context, tx *sql.Tx, campaign scheduleCampaign, slots []CalendarSlot, slot CalendarSlot, actor sessionInfo, moderator bool, now time.Time) (discordInteractionResponse, error) {
	records, err := listAttendance(ctx, tx, campaign, slot, actor)
	if err != nil {
		return discordInteractionResponse{}, err
	}
	controls := discordManageControls{}
	if moderator {
		if _, err := discordSkipPreview(slots, slot, campaign.StartNumber, now); err == nil &&
			scheduleSlotMutationAllowed(actor, campaign, slot, now) {
			controls.Skip = true
		}
		if _, _, err := discordRestorePreview(slots, slot, campaign.StartNumber, now); err == nil &&
			scheduleSlotMutationAllowed(actor, campaign, slot, now) {
			controls.Restore = true
		}
	}
	content := formatDiscordManagePanel(campaign, slot, records, moderator, controls)
	buttons := make([]discordButton, 0, 3)
	if controls.Skip {
		if customID, ok := discordManageCustomID(discordManagePreviewSkip, slot.ID); ok {
			buttons = append(buttons, discordButton{
				Type: discordButtonType, Style: discordButtonStyleDanger,
				Label: "Preview skip", CustomID: customID,
			})
		}
	}
	if controls.Restore {
		if customID, ok := discordManageCustomID(discordManagePreviewRestore, slot.ID); ok {
			buttons = append(buttons, discordButton{
				Type: discordButtonType, Style: discordButtonStyleSuccess,
				Label: "Preview restore", CustomID: customID,
			})
		}
	}
	buttons = append(buttons, discordButton{
		Type: discordButtonType, Style: discordButtonStyleSecondary,
		Label: "Cancel", CustomID: "cancel",
	})
	return discordPrivateControlsResponse(content, makeDiscordActionRow(buttons...)), nil
}

func discordManageRefreshRow(slotID string) discordActionRow {
	buttons := make([]discordButton, 0, 2)
	if customID, ok := discordManageCustomID(discordManagePanel, slotID); ok {
		buttons = append(buttons, discordButton{
			Type: discordButtonType, Style: discordButtonStylePrimary,
			Label: "Manage", CustomID: customID,
		})
	}
	buttons = append(buttons, discordButton{
		Type: discordButtonType, Style: discordButtonStyleSecondary,
		Label: "Cancel", CustomID: "cancel",
	})
	return makeDiscordActionRow(buttons...)
}

func discordSkipPreview(slots []CalendarSlot, slot CalendarSlot, startNumber int, now time.Time) ([]scheduleNumberMove, error) {
	if slot.Manual || slot.Locked || slot.Cancelled || slot.Skipped {
		return nil, calendarConflict()
	}
	if err := CheckSkippable(slots, slot, now); err != nil {
		return nil, calendarConflict()
	}
	numbering := make([]CalendarSlot, len(slots))
	copy(numbering, slots)
	found := false
	for i := range numbering {
		if numbering[i].Manual {
			numbering[i].Locked = true
		}
		if numbering[i].ID == slot.ID {
			numbering[i].Skipped = true
			found = true
		}
	}
	if !found {
		return nil, scheduleSlotNotFound()
	}
	numbers, err := NumberSlots(numbering, startNumber, now, "")
	if err != nil {
		return nil, calendarConflict()
	}
	moves := make([]scheduleNumberMove, 0)
	for _, existing := range slots {
		if existing.Manual {
			continue
		}
		next, ok := numbers[existing.ID]
		if !ok {
			next = nil
		}
		if sameScheduleNumber(existing.Number, next) {
			continue
		}
		moves = append(moves, scheduleNumberMove{
			SlotID: existing.ID,
			From:   scheduleCloneNumber(existing.Number),
			To:     scheduleCloneNumber(next),
		})
	}
	sort.Slice(moves, func(i, j int) bool { return moves[i].SlotID < moves[j].SlotID })
	return moves, nil
}

func discordRestorePreview(slots []CalendarSlot, slot CalendarSlot, startNumber int, now time.Time) (string, []scheduleNumberMove, error) {
	mutableStartedID, err := scheduleRestorableMutableID(slots, slot, now)
	if err != nil {
		return "", nil, err
	}
	moves, err := scheduleRestoreMoves(slots, slot.ID, startNumber, now, mutableStartedID)
	if err != nil {
		return "", nil, err
	}
	return mutableStartedID, moves, nil
}

func makeDiscordActionRow(buttons ...discordButton) discordActionRow {
	return discordActionRow{Type: discordActionRowType, Components: buttons}
}

func discordPrivateControlsResponse(content string, rows ...discordActionRow) discordInteractionResponse {
	message := &discordInteractionMessage{
		Content: truncateDiscordText(content, discordContentMax),
		Flags:   discordFlagEphemeral,
	}
	for _, row := range rows {
		if len(row.Components) > 0 {
			message.Components = append(message.Components, row)
		}
	}
	return discordInteractionResponse{Type: discordResponseMessage, Data: message}
}

func discordSafeText(raw string, max int) string {
	value := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	value = strings.TrimSpace(value)
	if max > 0 && utf8.RuneCountInString(value) > max {
		value = string([]rune(value)[:max])
	}
	if value == "" {
		return "Unknown"
	}
	return value
}

func formatDiscordSlotHeader(prefix string, slot CalendarSlot, revision int64) string {
	number := "unnumbered"
	if slot.Number != nil {
		number = "session " + strconv.Itoa(*slot.Number)
	}
	start := ""
	if !slot.Start.IsZero() {
		start = ", start " + slot.Start.UTC().Format(time.RFC3339)
	}
	status := ""
	if slot.Skipped {
		status += ", skipped"
	}
	if slot.Cancelled {
		status += ", cancelled"
	}
	if slot.Manual {
		status += ", manual"
	}
	if slot.Locked {
		status += ", attempted"
	}
	return fmt.Sprintf("%s for slot %s (%s, %s%s%s), revision %d.",
		prefix, slot.ID, number, slot.Date, start, status, revision)
}

func discordMoveLine(move scheduleNumberMove) string {
	from := "none"
	if move.From != nil {
		from = strconv.Itoa(*move.From)
	}
	to := "none"
	if move.To != nil {
		to = strconv.Itoa(*move.To)
	}
	return fmt.Sprintf("- %s: %s -> %s", move.SlotID, from, to)
}

func formatDiscordMovePreview(header string, moves []scheduleNumberMove) string {
	lines := make([]string, 0, len(moves)+3)
	lines = append(lines, header)
	lines = append(lines, "Number moves: "+strconv.Itoa(len(moves)))
	if len(moves) == 0 {
		lines = append(lines, "- no number moves")
	} else {
		for _, move := range moves {
			lines = append(lines, discordMoveLine(move))
		}
	}
	return boundDiscordLines(lines, discordContentMax)
}

func formatDiscordManagePanel(campaign scheduleCampaign, slot CalendarSlot, records []AttendanceRecord, moderator bool, controls discordManageControls) string {
	lines := make([]string, 0, len(records)+4)
	lines = append(lines, formatDiscordSlotHeader("Attendance", slot, campaign.Revision))
	if len(records) == 0 {
		lines = append(lines, "- no players")
	} else {
		for _, record := range records {
			status := "out"
			if record.In || record.Status == "in" {
				status = "in"
			}
			lines = append(lines, fmt.Sprintf("- %s: %s",
				discordSafeText(record.Character, 120), status))
		}
	}
	available := make([]string, 0, 3)
	if moderator && controls.Skip {
		available = append(available, "preview skip")
	}
	if moderator && controls.Restore {
		available = append(available, "preview restore")
	}
	available = append(available, "cancel")
	lines = append(lines, "Available controls: "+strings.Join(available, ", "))
	return boundDiscordLines(lines, discordContentMax)
}

func truncateDiscordText(value string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	if max == 1 {
		return string(runes[:1])
	}
	return string(runes[:max-1]) + "…"
}

func boundDiscordLines(lines []string, max int) string {
	if max <= 0 {
		max = discordContentMax
	}
	if len(lines) == 0 {
		return ""
	}
	var builder strings.Builder
	count := 0
	for i, line := range lines {
		addition := line
		if i > 0 {
			addition = "\n" + line
		}
		addCount := utf8.RuneCountInString(addition)
		if count+addCount <= max {
			builder.WriteString(addition)
			count += addCount
			continue
		}
		suffix := "\n…"
		suffixCount := utf8.RuneCountInString(suffix)
		remaining := max - count
		if remaining > suffixCount {
			builder.WriteString(truncateDiscordText(addition, remaining-suffixCount))
			builder.WriteString(suffix)
		}
		break
	}
	if builder.Len() == 0 {
		return truncateDiscordText(strings.Join(lines, "\n"), max)
	}
	return builder.String()
}
