// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	discordMaxBody         = 64 << 10
	discordTimestampSkew   = 5 * time.Minute
	discordTypePing        = 1
	discordTypeCommand     = 2
	discordTypeComponent   = 3
	discordResponsePong    = 1
	discordResponseMessage = 4
	discordFlagEphemeral   = 64

	discordContentUnsupported = "Unsupported interaction."
	discordContentRejected    = "Attendance update was not applied."
	discordContentIn          = "Attendance marked in."
	discordContentOut         = "Attendance marked out."
	discordContentInNone      = "No outstanding future absence found. Use the date or slot option to choose a session."
	discordContentInMultiple  = "Multiple outstanding future absences found. Use the date or slot option to choose a session."
)

type discordInteractionResponse struct {
	Type int                        `json:"type"`
	Data *discordInteractionMessage `json:"data,omitempty"`
}

type discordInteractionMessage struct {
	Content    string             `json:"content"`
	Flags      int                `json:"flags"`
	Components []discordActionRow `json:"components,omitempty"`
}

type discordActionRow struct {
	Type       int             `json:"type"`
	Components []discordButton `json:"components"`
}

type discordButton struct {
	Type     int    `json:"type"`
	Style    int    `json:"style"`
	Label    string `json:"label"`
	CustomID string `json:"custom_id"`
}

// Only the immutable signed user ID is decoded. Display names are never read.
type discordInteractionUser struct {
	ID string `json:"id"`
}

type discordInteractionMember struct {
	User *discordInteractionUser `json:"user"`
}

type discordInteractionOption struct {
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
}

type discordInteractionData struct {
	Name     string                     `json:"name"`
	CustomID string                     `json:"custom_id"`
	Options  []discordInteractionOption `json:"options"`
}

type discordInteraction struct {
	ID            string                    `json:"id"`
	ApplicationID string                    `json:"application_id"`
	Type          int                       `json:"type"`
	GuildID       string                    `json:"guild_id"`
	ChannelID     string                    `json:"channel_id"`
	Member        *discordInteractionMember `json:"member"`
	User          *discordInteractionUser   `json:"user"`
	Data          *discordInteractionData   `json:"data"`
}

func parseDiscordPublicKey(raw string) (ed25519.PublicKey, error) {
	if len(raw) != ed25519.PublicKeySize*2 {
		return nil, errors.New("ledger: invalid Discord public key")
	}
	decoded, err := hex.DecodeString(raw)
	if err != nil || len(decoded) != ed25519.PublicKeySize {
		return nil, errors.New("ledger: invalid Discord public key")
	}
	return ed25519.PublicKey(decoded), nil
}

func validDiscordAppID(raw string) bool {
	return raw != "" && len(raw) <= 128 &&
		strings.TrimSpace(raw) == raw && !hasScheduleControl(raw)
}

func validDiscordValue(raw string, max int) bool {
	return raw != "" && len(raw) <= max &&
		strings.TrimSpace(raw) == raw && !hasScheduleControl(raw)
}

func freshDiscordTimestamp(raw string, now time.Time) bool {
	if raw == "" || len(raw) > 20 {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return false
		}
	}
	seconds, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return false
	}
	delta := now.Unix() - seconds
	skew := int64(discordTimestampSkew / time.Second)
	return delta >= -skew && delta <= skew
}

func verifyDiscordRequest(publicKey ed25519.PublicKey, signatureHex, timestamp string, body []byte, now time.Time) bool {
	if len(publicKey) != ed25519.PublicKeySize || !freshDiscordTimestamp(timestamp, now) {
		return false
	}
	if len(signatureHex) != ed25519.SignatureSize*2 {
		return false
	}
	signature, err := hex.DecodeString(signatureHex)
	if err != nil || len(signature) != ed25519.SignatureSize {
		return false
	}
	message := make([]byte, 0, len(timestamp)+len(body))
	message = append(message, timestamp...)
	message = append(message, body...)
	return ed25519.Verify(publicKey, message, signature)
}

func discordPayloadDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func discordPongResponse() discordInteractionResponse {
	return discordInteractionResponse{Type: discordResponsePong}
}

func discordPrivateResponse(content string) discordInteractionResponse {
	return discordInteractionResponse{
		Type: discordResponseMessage,
		Data: &discordInteractionMessage{Content: content, Flags: discordFlagEphemeral},
	}
}

func discordInteractionUserID(in discordInteraction) (string, bool) {
	var id string
	consider := func(user *discordInteractionUser) bool {
		if user == nil {
			return true
		}
		if !validDiscordValue(user.ID, 64) {
			return false
		}
		if id != "" && id != user.ID {
			return false
		}
		id = user.ID
		return true
	}
	if in.Member != nil && !consider(in.Member.User) {
		return "", false
	}
	if !consider(in.User) || id == "" {
		return "", false
	}
	return id, true
}

func parseDiscordOptions(options []discordInteractionOption) (slot, date string, ok bool) {
	if len(options) > 2 {
		return "", "", false
	}
	var sawSlot, sawDate bool
	for _, option := range options {
		var value string
		if err := json.Unmarshal(option.Value, &value); err != nil {
			return "", "", false
		}
		value = strings.TrimSpace(value)
		if value == "" {
			return "", "", false
		}
		switch option.Name {
		case "slot":
			if sawSlot {
				return "", "", false
			}
			slot, sawSlot = value, true
		case "date":
			if sawDate {
				return "", "", false
			}
			if _, err := parseCalendarDate(value); err != nil {
				return "", "", false
			}
			date, sawDate = value, true
		default:
			return "", "", false
		}
	}
	return slot, date, true
}

type discordCommandOptions struct {
	slot, date, reason string
	private            bool
	privateSet         bool
}

func parseDiscordCommandOptions(command string, options []discordInteractionOption) (discordCommandOptions, bool) {
	var out discordCommandOptions
	if len(options) > 4 {
		return out, false
	}
	seen := make(map[string]bool, len(options))
	for _, option := range options {
		if seen[option.Name] {
			return out, false
		}
		seen[option.Name] = true
		switch option.Name {
		case "slot", "date", "reason":
			if option.Name == "reason" && command != "out" {
				return out, false
			}
			var value string
			if err := json.Unmarshal(option.Value, &value); err != nil {
				return out, false
			}
			value = strings.TrimSpace(value)
			if value == "" {
				return out, false
			}
			switch option.Name {
			case "slot":
				out.slot = value
			case "date":
				if _, err := parseCalendarDate(value); err != nil {
					return out, false
				}
				out.date = value
			case "reason":
				if len([]rune(value)) > attendanceReasonMax {
					return out, false
				}
				out.reason = value
			}
		case "private":
			if command != "out" {
				return out, false
			}
			raw := strings.TrimSpace(string(option.Value))
			if raw != "true" && raw != "false" {
				return out, false
			}
			out.private = raw == "true"
			out.privateSet = true
		default:
			return out, false
		}
	}
	return out, true
}

func discordAbsenceSlotIDs(ctx context.Context, tx *sql.Tx, campaignID, castMemberID string) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `
		select slot_id
		from attendance
		where campaign_id = $1 and cast_member_id = $2 and status = 'out'`,
		campaignID, castMemberID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var slotID string
		if err := rows.Scan(&slotID); err != nil {
			return nil, err
		}
		out[slotID] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func selectDiscordAbsence(slots []CalendarSlot, absent map[string]bool, now time.Time) (CalendarSlot, int) {
	var chosen CalendarSlot
	count := 0
	for _, slot := range slots {
		if slot.Cancelled || !slot.Start.After(now) || !absent[slot.ID] {
			continue
		}
		count++
		if count == 1 {
			chosen = slot
		}
	}
	return chosen, count
}

func selectDiscordSlot(slots []CalendarSlot, slotValue, dateValue string, now time.Time) (CalendarSlot, bool) {
	explicit := slotValue != "" || dateValue != ""
	candidates := make([]CalendarSlot, 0, len(slots))
	for _, slot := range slots {
		if slot.Cancelled || !slot.Start.After(now) {
			continue
		}
		if slot.Skipped && !explicit {
			continue
		}
		candidates = append(candidates, slot)
	}
	if explicit {
		var chosen CalendarSlot
		matches := 0
		for _, slot := range candidates {
			if slotValue != "" &&
				slot.ID != slotValue &&
				(slot.Number == nil || strconv.Itoa(*slot.Number) != slotValue) {
				continue
			}
			if dateValue != "" && slot.Date != dateValue {
				continue
			}
			chosen = slot
			matches++
		}
		if matches != 1 {
			return CalendarSlot{}, false
		}
		return chosen, true
	}
	best := -1
	for i, slot := range candidates {
		if best == -1 || slot.Start.Before(candidates[best].Start) ||
			(slot.Start.Equal(candidates[best].Start) && slot.Date < candidates[best].Date) ||
			(slot.Start.Equal(candidates[best].Start) && slot.Date == candidates[best].Date && slot.ID < candidates[best].ID) {
			best = i
		}
	}
	if best == -1 {
		return CalendarSlot{}, false
	}
	for i, slot := range candidates {
		if i != best && slot.Start.Equal(candidates[best].Start) {
			return CalendarSlot{}, false
		}
	}
	return candidates[best], true
}

func lockDiscordCampaign(ctx context.Context, tx *sql.Tx, guildID, channelID string) (scheduleCampaign, bool, error) {
	rows, err := tx.QueryContext(ctx, `
		select `+scheduleCampaignColumns+`
		from campaign
		where status = 'active'
			and settings->>'guildId' = $1
			and settings->>'schedulingChannelId' = $2
		order by id
		limit 2
		for update`, guildID, channelID)
	if err != nil {
		return scheduleCampaign{}, false, err
	}
	defer rows.Close()
	campaigns := make([]scheduleCampaign, 0, 2)
	for rows.Next() {
		campaign, err := scanScheduleCampaign(rows)
		if err != nil {
			return scheduleCampaign{}, false, err
		}
		campaigns = append(campaigns, campaign)
	}
	if err := rows.Err(); err != nil {
		return scheduleCampaign{}, false, err
	}
	if len(campaigns) != 1 {
		return scheduleCampaign{}, false, nil
	}
	return campaigns[0], true, nil
}

func (a App) handleDiscordInteraction(ctx context.Context, tx *sql.Tx, in discordInteraction, now time.Time) (discordInteractionResponse, error) {
	if in.Type == discordTypePing {
		return discordPongResponse(), nil
	}
	if in.Type == discordTypeComponent {
		return a.handleDiscordManageInteraction(ctx, tx, in, now)
	}
	if in.Type != discordTypeCommand || in.Data == nil {
		return discordPrivateResponse(discordContentUnsupported), nil
	}
	command := in.Data.Name
	if command != "in" && command != "out" {
		return discordPrivateResponse(discordContentUnsupported), nil
	}
	if !validDiscordValue(in.GuildID, 64) || !validDiscordValue(in.ChannelID, 64) {
		return discordPrivateResponse(discordContentUnsupported), nil
	}
	userID, ok := discordInteractionUserID(in)
	if !ok {
		return discordPrivateResponse(discordContentUnsupported), nil
	}
	options, ok := parseDiscordCommandOptions(command, in.Data.Options)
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
	var liveAccount bool
	if err := tx.QueryRowContext(ctx, `
		select exists (select 1 from account where id = $1)`, userID,
	).Scan(&liveAccount); err != nil {
		return discordInteractionResponse{}, err
	}
	if !liveAccount {
		return discordPrivateResponse(discordContentUnsupported), nil
	}
	if err := reconcileCalendar(ctx, tx, campaign.ID, campaign.StartNumber, now, false); err != nil {
		var apiErr *apiError
		if errors.As(err, &apiErr) {
			return discordPrivateResponse(discordContentRejected), nil
		}
		return discordInteractionResponse{}, err
	}
	slots, err := listCalendarSlots(ctx, tx, campaign.ID)
	if err != nil {
		return discordInteractionResponse{}, err
	}
	var slot CalendarSlot
	if command == "in" && options.slot == "" && options.date == "" {
		own, found, err := findAttendanceOwnCast(ctx, tx, campaign.ID, userID)
		if err != nil {
			return discordInteractionResponse{}, err
		}
		if !found {
			return discordPrivateResponse(discordContentRejected), nil
		}
		absent, err := discordAbsenceSlotIDs(ctx, tx, campaign.ID, own.ID)
		if err != nil {
			return discordInteractionResponse{}, err
		}
		var count int
		slot, count = selectDiscordAbsence(slots, absent, now)
		if count == 0 {
			return discordPrivateResponse(discordContentInNone), nil
		}
		if count > 1 {
			return discordPrivateResponse(discordContentInMultiple), nil
		}
	} else {
		slot, ok = selectDiscordSlot(slots, options.slot, options.date, now)
		if !ok {
			return discordPrivateResponse(discordContentRejected), nil
		}
	}
	actor := sessionInfo{real: userID, effective: userID, mode: "player"}
	status := command
	request := AttendanceRequest{Status: &status}
	if command == "out" {
		if options.reason != "" {
			reason := options.reason
			request.Reason = &reason
		}
		if options.privateSet {
			private := options.private
			request.Private = &private
		}
	}
	if _, err := ChangeAttendance(ctx, tx, campaign, slot, actor, request); err != nil {
		var apiErr *apiError
		if errors.As(err, &apiErr) {
			return discordPrivateResponse(discordContentRejected), nil
		}
		return discordInteractionResponse{}, err
	}
	if command == "in" {
		return discordPrivateResponse(discordContentIn), nil
	}
	return discordPrivateResponse(discordContentOut), nil
}

func readDiscordBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if r.ContentLength > discordMaxBody {
		fail(w, http.StatusRequestEntityTooLarge, "body_too_large")
		return nil, false
	}
	if r.Body == nil {
		return []byte{}, true
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, discordMaxBody))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			fail(w, http.StatusRequestEntityTooLarge, "body_too_large")
		} else {
			fail(w, http.StatusBadRequest, "invalid_request")
		}
		return nil, false
	}
	return body, true
}

func writeDiscordResponse(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (a App) discordInteraction(w http.ResponseWriter, r *http.Request) {
	publicKey, err := parseDiscordPublicKey(a.DiscordPublicKey)
	if err != nil || !validDiscordAppID(a.DiscordAppID) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	signatures := r.Header.Values("X-Signature-Ed25519")
	timestamps := r.Header.Values("X-Signature-Timestamp")
	if len(signatures) != 1 || len(timestamps) != 1 {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	body, ok := readDiscordBody(w, r)
	if !ok {
		return
	}
	now := time.Now().UTC()
	if !verifyDiscordRequest(publicKey, signatures[0], timestamps[0], body, now) {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var in discordInteraction
	if err := json.Unmarshal(body, &in); err != nil {
		fail(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if !validDiscordValue(in.ID, 128) {
		fail(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if in.ApplicationID != a.DiscordAppID {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if a.Store == nil || a.Store.DB == nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	payloadDigest := discordPayloadDigest(body)

	var recordedDigest string
	var recordedResponse []byte
	err = a.Store.DB.QueryRowContext(ctx, `
		select payload_digest, response::text
		from discord_interaction_receipt
		where interaction_id = $1`, in.ID,
	).Scan(&recordedDigest, &recordedResponse)
	if err == nil {
		if recordedDigest != payloadDigest {
			fail(w, http.StatusConflict, "receipt_conflict")
			return
		}
		writeDiscordResponse(w, recordedResponse)
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()
	response, err := a.handleDiscordInteraction(ctx, tx, in, now)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	responseJSON, err := json.Marshal(response)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	result, err := tx.ExecContext(ctx, `
		insert into discord_interaction_receipt (interaction_id, payload_digest, response)
		values ($1, $2, $3::jsonb)
		on conflict (interaction_id) do nothing`,
		in.ID, payloadDigest, string(responseJSON))
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	affected, err := result.RowsAffected()
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if affected == 0 {
		_ = tx.Rollback()
		err = a.Store.DB.QueryRowContext(ctx, `
			select payload_digest, response::text
			from discord_interaction_receipt
			where interaction_id = $1`, in.ID,
		).Scan(&recordedDigest, &recordedResponse)
		if err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if recordedDigest != payloadDigest {
			fail(w, http.StatusConflict, "receipt_conflict")
			return
		}
		writeDiscordResponse(w, recordedResponse)
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeDiscordResponse(w, responseJSON)
}
