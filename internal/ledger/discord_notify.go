// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	discordNotifyAPIBase       = "https://discord.com/api/v10"
	discordNotifyBodyLimit     = 64 << 10
	discordNotifyContentLimit  = 1900
	discordNotificationNonce   = 25
	maxDiscordBotTokenBytes    = 1024
	discordMessageContentLimit = 2000
	discordChannelTypeText     = 0
)

var discordNotifyHTTP = &http.Client{
	Timeout: notificationSendTimeout,
	Transport: &http.Transport{
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: providerTimeout, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: providerTimeout,
		IdleConnTimeout:     30 * time.Second,
		MaxIdleConns:        2,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

type notificationHeldError struct {
	code string
}

func (e *notificationHeldError) Error() string {
	return "ledger: notification held"
}

func (e *notificationHeldError) HeldCode() string {
	return e.code
}

type discordNotificationMessage struct {
	Content         string                            `json:"content"`
	AllowedMentions discordNotificationAllowedMention `json:"allowed_mentions"`
	Nonce           string                            `json:"nonce"`
	EnforceNonce    bool                              `json:"enforce_nonce"`
}

type discordNotificationAllowedMention struct {
	Parse []string `json:"parse"`
}

type discordNotificationResponse struct {
	ID string `json:"id"`
}

type discordNotificationChannel struct {
	ID      string `json:"id"`
	GuildID string `json:"guild_id"`
	Type    *int   `json:"type"`
}

func validDiscordBotToken(token string) bool {
	if token == "" || len(token) > maxDiscordBotTokenBytes {
		return false
	}
	for i := 0; i < len(token); i++ {
		if token[i] <= 0x20 || token[i] >= 0x7f {
			return false
		}
	}
	return true
}

// NewDiscordNotificationSender builds a bounded notification sender for the
// opted-in hosted Discord channel delivery path. It never logs the token.
func NewDiscordNotificationSender(token string) (NotificationSender, error) {
	if !validDiscordBotToken(token) {
		return nil, errors.New("ledger: invalid Discord bot credential")
	}
	return func(ctx context.Context, out NotificationOutbound) (string, error) {
		return sendDiscordNotification(ctx, token, out)
	}, nil
}

func sendDiscordNotification(ctx context.Context, token string, out NotificationOutbound) (string, error) {
	content, err := discordNotificationContent(out)
	if err != nil {
		return "", err
	}
	if err := verifyDiscordNotificationChannel(ctx, token, out); err != nil {
		return "", err
	}
	body, err := json.Marshal(discordNotificationMessage{
		Content:         content,
		AllowedMentions: discordNotificationAllowedMention{Parse: make([]string, 0)},
		Nonce:           discordNotificationNonceValue(out.IdempotencyID, out.ChannelID, content),
		EnforceNonce:    true,
	})
	if err != nil {
		return "", &notificationHeldError{code: "invalid_request"}
	}
	endpoint := discordNotifyAPIBase + "/channels/" + out.ChannelID + "/messages"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", &notificationHeldError{code: "invalid_request"}
	}
	req.Header.Set("Authorization", "Bot "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := discordNotifyHTTP.Do(req)
	if err != nil {
		return "", err
	}
	return discordNotificationResponseID(resp)
}

func discordNotificationNonceValue(idempotencyID, channelID, content string) string {
	h := sha256.New()
	for _, part := range []string{idempotencyID, channelID, content} {
		_, _ = h.Write([]byte(strconv.Itoa(len(part)) + ":" + part))
	}
	return hex.EncodeToString(h.Sum(nil))[:discordNotificationNonce]
}

func verifyDiscordNotificationChannel(ctx context.Context, token string, out NotificationOutbound) error {
	endpoint := discordNotifyAPIBase + "/channels/" + out.ChannelID
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return &notificationHeldError{code: "invalid_request"}
	}
	req.Header.Set("Authorization", "Bot "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := discordNotifyHTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return discordNotificationHTTPError(resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, discordNotifyBodyLimit+1))
	if err != nil || len(raw) == 0 || len(raw) > discordNotifyBodyLimit {
		return &notificationHeldError{code: "invalid_response"}
	}
	var channel discordNotificationChannel
	if err := json.Unmarshal(raw, &channel); err != nil {
		return &notificationHeldError{code: "invalid_response"}
	}
	if channel.ID != out.ChannelID || channel.GuildID != out.GuildID ||
		channel.Type == nil || *channel.Type != discordChannelTypeText {
		return &notificationHeldError{code: "invalid_route"}
	}
	return nil
}

func discordNotificationHTTPError(status int) error {
	switch {
	case status >= 300 && status < 400:
		return &NotificationFailure{Code: "redirect"}
	case status == http.StatusTooManyRequests:
		return &NotificationFailure{Code: "rate_limited"}
	case status >= 400 && status < 500:
		return &NotificationFailure{Code: fmt.Sprintf("http_%d", status)}
	case status >= 500 && status < 600:
		return errors.New("ledger: Discord notification response uncertain")
	default:
		return &notificationHeldError{code: "unexpected_status"}
	}
}

func discordNotificationResponseID(resp *http.Response) (string, error) {
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return "", discordNotificationHTTPError(resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, discordNotifyBodyLimit+1))
	if err != nil || len(raw) == 0 || len(raw) > discordNotifyBodyLimit {
		return "", &notificationHeldError{code: "invalid_response"}
	}
	var message discordNotificationResponse
	if err := json.Unmarshal(raw, &message); err != nil {
		return "", &notificationHeldError{code: "invalid_response"}
	}
	if !validDiscordSnowflake(message.ID) {
		return "", &notificationHeldError{code: "invalid_response"}
	}
	return message.ID, nil
}

func discordNotificationContent(out NotificationOutbound) (string, error) {
	switch out.Kind {
	case notificationKindUpcoming24h, notificationKindUpcoming1h, notificationKindWeeklyDigest:
	default:
		return "", &notificationHeldError{code: "unsupported_kind"}
	}
	if out.Method != http.MethodPost {
		return "", &notificationHeldError{code: "unsupported_method"}
	}
	if out.DestinationKind != "channel" {
		return "", &notificationHeldError{code: "unsupported_destination"}
	}
	if out.GuildID == "" || !validScheduleDiscordRoute(out.GuildID) ||
		out.ChannelID == "" || !validScheduleDiscordRoute(out.ChannelID) ||
		out.DestinationID != out.ChannelID {
		return "", &notificationHeldError{code: "invalid_route"}
	}
	if out.RouteScope != notificationRouteCampaign && out.RouteScope != notificationRouteGlobal {
		return "", &notificationHeldError{code: "invalid_route"}
	}
	if out.Kind == notificationKindWeeklyDigest {
		if out.RouteScope != notificationRouteGlobal {
			return "", &notificationHeldError{code: "invalid_route"}
		}
		return weeklyDigestContent(out)
	}
	if out.CampaignID == "" {
		return "", &notificationHeldError{code: "invalid_route"}
	}
	return upcomingDiscordContent(out)
}

func upcomingDiscordContent(out NotificationOutbound) (string, error) {
	var payload upcomingNotification
	if err := json.Unmarshal(out.Payload, &payload); err != nil {
		return "", &notificationHeldError{code: "invalid_payload"}
	}
	if payload.Kind != out.Kind || payload.RouteScope != out.RouteScope ||
		payload.CampaignID != out.CampaignID ||
		(payload.IdempotencyID != "" && payload.IdempotencyID != out.IdempotencyID) ||
		payload.SlotID == "" || payload.Start.IsZero() ||
		normalizeNotificationValue(payload.GuildID) != out.GuildID ||
		normalizeNotificationValue(payload.ChannelID) != out.ChannelID {
		return "", &notificationHeldError{code: "invalid_payload"}
	}
	label := notificationSessionLabel(payload.CampaignName, 120, payload.Number)
	when := fmt.Sprintf("<t:%d:f>", payload.Start.UTC().Unix())
	prefix := "Reminder"
	if out.Kind == notificationKindUpcoming1h {
		prefix = "Starting soon"
	}
	return fmt.Sprintf("%s: %s starts %s.", prefix, label, when), nil
}

func weeklyDigestContent(out NotificationOutbound) (string, error) {
	var payload weeklyDigestNotification
	if err := json.Unmarshal(out.Payload, &payload); err != nil {
		return "", &notificationHeldError{code: "invalid_payload"}
	}
	if payload.Kind != notificationKindWeeklyDigest ||
		payload.RouteScope != notificationRouteGlobal ||
		normalizeNotificationValue(payload.GuildID) != out.GuildID ||
		normalizeNotificationValue(payload.ChannelID) != out.ChannelID ||
		(payload.IdempotencyID != "" && payload.IdempotencyID != out.IdempotencyID) ||
		len(payload.Sets) == 0 {
		return "", &notificationHeldError{code: "invalid_payload"}
	}
	if payload.Timezone == "" || len([]rune(payload.Timezone)) > 64 || hasScheduleControl(payload.Timezone) {
		return "", &notificationHeldError{code: "invalid_payload"}
	}
	if _, err := time.LoadLocation(payload.Timezone); err != nil {
		return "", &notificationHeldError{code: "invalid_payload"}
	}
	for _, item := range payload.Sets {
		if item.Start.IsZero() {
			return "", &notificationHeldError{code: "invalid_payload"}
		}
	}
	header := "Weekly schedule"
	if start := notificationDisplayText(payload.WindowStart, 32); start != "" {
		if end := notificationDisplayText(payload.WindowEnd, 32); end != "" {
			header = fmt.Sprintf("Weekly schedule %s – %s (%s)",
				start, end, notificationDisplayText(payload.Timezone, 64))
		}
	}
	lines := []string{header + ":"}
	used := utf8.RuneCountInString(lines[0])
	omitted := 0
	for _, item := range payload.Sets {
		label := notificationSessionLabel(item.CampaignName, 100, item.Number)
		when := fmt.Sprintf("<t:%d:f>", item.Start.UTC().Unix())
		line := fmt.Sprintf("- %s — %s", label, when)
		if date := notificationDisplayText(item.Date, 32); date != "" {
			line = fmt.Sprintf("- %s — %s — %s", date, label, when)
		}
		lineRunes := utf8.RuneCountInString(line)
		if used+1+lineRunes > discordNotifyContentLimit {
			omitted++
			continue
		}
		lines = append(lines, line)
		used += 1 + lineRunes
	}
	if omitted > 0 {
		note := fmt.Sprintf("… and %d more", omitted)
		if used+1+utf8.RuneCountInString(note) <= discordNotifyContentLimit {
			lines = append(lines, note)
		}
	}
	content := strings.Join(lines, "\n")
	if utf8.RuneCountInString(content) > discordMessageContentLimit {
		return "", &notificationHeldError{code: "invalid_payload"}
	}
	return content, nil
}

func notificationSessionLabel(raw string, maxRunes int, number *int) string {
	name := notificationDisplayText(raw, maxRunes)
	if name == "" {
		if number != nil {
			return fmt.Sprintf("Session %d", *number)
		}
		return "Session"
	}
	if number != nil {
		return fmt.Sprintf("%s — session %d", name, *number)
	}
	return name
}

func notificationDisplayText(raw string, maxRunes int) string {
	raw = strings.TrimSpace(raw)
	var b strings.Builder
	space := false
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !space && b.Len() > 0 {
				b.WriteByte(' ')
				space = true
			}
			continue
		}
		b.WriteRune(r)
		space = false
	}
	out := strings.TrimSpace(b.String())
	if maxRunes <= 0 {
		return out
	}
	runes := []rune(out)
	if len(runes) <= maxRunes {
		return out
	}
	if maxRunes == 1 {
		return string(runes[:1])
	}
	return string(runes[:maxRunes-1]) + "…"
}
