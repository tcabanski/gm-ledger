// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"sort"
	"strings"
	"time"

	"gm-ledger/internal/chronicler"
)

const (
	hostedDeliveryTimeout   = 30 * time.Second
	hostedDeliveryJSONLimit = 4 << 20
	hostedCalendarOrigin    = "https://www.googleapis.com/calendar/v3"
	hostedCalendarMaxPages  = 32
	hostedCDNBodySuffix     = 1
)

func newHostedDeliveryHTTP() *http.Client {
	return &http.Client{
		Timeout: hostedDeliveryTimeout,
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
}

var hostedDeliveryHTTP = newHostedDeliveryHTTP()

func hostedDo(client *http.Client, req *http.Request) (*http.Response, error) {
	if client == nil {
		client = newHostedDeliveryHTTP()
	}
	cloned := *client
	cloned.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return cloned.Do(req)
}

func hostedReadBody(resp *http.Response, limit int64) ([]byte, error) {
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) == 0 || int64(len(raw)) > limit {
		return nil, &notificationHeldError{code: "invalid_response"}
	}
	return raw, nil
}

func hostedDiscardBody(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
}

func hostedStatusOK(status int) bool {
	return status >= 200 && status < 300
}

func hostedHTTPError(status int) error {
	if status >= 300 && status < 400 {
		return &notificationHeldError{code: "redirect"}
	}
	return fmt.Errorf("ledger: hosted delivery HTTP status %d", status)
}

func hostedValidToken(token string, max int) bool {
	if token == "" || len(token) > max {
		return false
	}
	for i := 0; i < len(token); i++ {
		if token[i] <= 0x20 || token[i] >= 0x7f {
			return false
		}
	}
	return true
}

func hostedValidOpaqueID(value string, max int) bool {
	if value == "" || len(value) > max || strings.TrimSpace(value) != value || hasScheduleControl(value) {
		return false
	}
	return !strings.ContainsAny(value, "/\\")
}

func hostedTargetText(value *string, max int, required bool) (string, bool) {
	if value == nil {
		if required {
			return "", false
		}
		return "", true
	}
	if !m4EffectValidText(*value, max, !required) {
		return "", false
	}
	return *value, true
}

func hostedValidateTarget(target M4NextContentTarget) (string, string, bool) {
	if !m4EffectSafeID(target.SlotID) || target.Number < 1 || target.Number > 100000 || target.Start.IsZero() {
		return "", "", false
	}
	title, ok := hostedTargetText(target.Title, 240, true)
	if !ok {
		return "", "", false
	}
	teaser, ok := hostedTargetText(target.Teaser, 4096, true)
	if !ok {
		return "", "", false
	}
	return title, teaser, true
}

func hostedDisplayTitle(prefix, campaign string, number int, title string) (string, bool) {
	prefix, ok := boundedScheduleText(prefix, scheduleTitlePrefixMax, false)
	if !ok || hasScheduleControl(prefix) || hasScheduleControl(campaign) {
		return "", false
	}
	base := fmt.Sprintf("#%d: %s", number, title)
	parts := make([]string, 0, 3)
	if prefix != "" {
		parts = append(parts, prefix)
	}
	if campaign != "" {
		parts = append(parts, campaign)
	}
	parts = append(parts, base)
	return strings.Join(parts, " "), true
}

type hostedDiscordPayloadAttachment struct {
	ID       int    `json:"id"`
	Filename string `json:"filename"`
}

type hostedDiscordPayload struct {
	Content         string                            `json:"content"`
	AllowedMentions discordNotificationAllowedMention `json:"allowed_mentions"`
	Nonce           string                            `json:"nonce"`
	EnforceNonce    bool                              `json:"enforce_nonce"`
	Attachments     []hostedDiscordPayloadAttachment  `json:"attachments"`
}

type hostedDiscordMessageAttachment struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
	URL      string `json:"url"`
}

type hostedDiscordMessage struct {
	ID          string                           `json:"id"`
	ChannelID   string                           `json:"channel_id"`
	Attachments []hostedDiscordMessageAttachment `json:"attachments"`
}

func hostedDiscordCDNURL(raw string) (*url.URL, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil ||
		parsed.Opaque != "" || parsed.Fragment != "" || parsed.Host == "" {
		return nil, false
	}
	if parsed.Port() != "" && parsed.Port() != "443" {
		return nil, false
	}
	host := strings.ToLower(parsed.Hostname())
	if host != "cdn.discordapp.com" && host != "media.discordapp.net" {
		return nil, false
	}
	return parsed, true
}

func deliverRecap(ctx context.Context, token string, settings scheduleSettings, key, title string, played time.Time, files map[string][]byte) (messageID string, err error) {
	if !settings.NotesDelivery {
		return "", fmt.Errorf("ledger: hosted recap delivery disabled")
	}
	if !validDiscordBotToken(token) || !validScheduleDiscordRoute(settings.GuildID) || settings.GuildID == "" ||
		!validScheduleDiscordRoute(settings.NotesChannelID) || settings.NotesChannelID == "" {
		return "", fmt.Errorf("ledger: invalid hosted recap route")
	}
	if !m4EffectValidText(key, 512, false) || !m4EffectValidText(title, 240, false) || played.IsZero() {
		return "", fmt.Errorf("ledger: invalid hosted recap request")
	}
	if len(files) != 5 {
		return "", fmt.Errorf("ledger: hosted recap requires five approved player PDFs")
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	attachments := make([]chronicler.SchedulerAttachment, 0, len(names))
	for _, name := range names {
		attachments = append(attachments, chronicler.SchedulerAttachment{Filename: name, Bytes: files[name]})
	}
	attachments, digests, err := m4EffectAttachmentDigests(attachments)
	if err != nil || len(attachments) != 5 {
		return "", fmt.Errorf("ledger: invalid hosted recap attachments")
	}
	digestByName := make(map[string]string, len(digests))
	for _, digest := range digests {
		digestByName[digest.Filename] = digest.SHA256
	}
	if err := verifyDiscordNotificationChannel(ctx, token, NotificationOutbound{
		GuildID:   settings.GuildID,
		ChannelID: settings.NotesChannelID,
	}); err != nil {
		return "", err
	}

	content := title + "\n" + played.UTC().Format(dateLayout)
	payload := hostedDiscordPayload{
		Content:         content,
		AllowedMentions: discordNotificationAllowedMention{Parse: make([]string, 0)},
		Nonce:           discordNotificationNonceValue(key, settings.NotesChannelID, content),
		EnforceNonce:    true,
		Attachments:     make([]hostedDiscordPayloadAttachment, 0, len(attachments)),
	}
	for i, attachment := range attachments {
		payload.Attachments = append(payload.Attachments, hostedDiscordPayloadAttachment{
			ID:       i,
			Filename: attachment.Filename,
		})
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("ledger: invalid hosted recap request")
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	payloadHeader := make(textproto.MIMEHeader)
	payloadHeader.Set("Content-Disposition", `form-data; name="payload_json"`)
	payloadHeader.Set("Content-Type", "application/json")
	part, err := writer.CreatePart(payloadHeader)
	if err != nil {
		return "", fmt.Errorf("ledger: invalid hosted recap request")
	}
	if _, err := part.Write(payloadJSON); err != nil {
		return "", fmt.Errorf("ledger: invalid hosted recap request")
	}
	for i, attachment := range attachments {
		fileHeader := make(textproto.MIMEHeader)
		fileHeader.Set("Content-Disposition",
			fmt.Sprintf(`form-data; name="files[%d]"; filename="%s"`, i, attachment.Filename))
		fileHeader.Set("Content-Type", "application/pdf")
		part, err := writer.CreatePart(fileHeader)
		if err != nil {
			return "", fmt.Errorf("ledger: invalid hosted recap request")
		}
		if _, err := part.Write(attachment.Bytes); err != nil {
			return "", fmt.Errorf("ledger: invalid hosted recap request")
		}
	}
	if err := writer.Close(); err != nil {
		return "", fmt.Errorf("ledger: invalid hosted recap request")
	}

	endpoint := discordNotifyAPIBase + "/channels/" + settings.NotesChannelID + "/messages"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body.Bytes()))
	if err != nil {
		return "", fmt.Errorf("ledger: invalid hosted recap request")
	}
	req.Header.Set("Authorization", "Bot "+token)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	resp, err := hostedDo(discordNotifyHTTP, req)
	if err != nil {
		return "", err
	}
	messageID, err = discordNotificationResponseID(resp)
	if err != nil {
		return "", err
	}

	messageURL := discordNotifyAPIBase + "/channels/" + settings.NotesChannelID + "/messages/" + messageID
	readReq, err := http.NewRequestWithContext(ctx, http.MethodGet, messageURL, nil)
	if err != nil {
		return "", fmt.Errorf("ledger: invalid hosted recap request")
	}
	readReq.Header.Set("Authorization", "Bot "+token)
	readReq.Header.Set("Accept", "application/json")
	readResp, err := hostedDo(discordNotifyHTTP, readReq)
	if err != nil {
		return "", err
	}
	if !hostedStatusOK(readResp.StatusCode) {
		hostedDiscardBody(readResp)
		return "", hostedHTTPError(readResp.StatusCode)
	}
	raw, err := hostedReadBody(readResp, hostedDeliveryJSONLimit)
	if err != nil {
		return "", err
	}
	var message hostedDiscordMessage
	if err := json.Unmarshal(raw, &message); err != nil || message.ID != messageID ||
		len(message.Attachments) != len(attachments) {
		return "", &notificationHeldError{code: "invalid_response"}
	}
	seen := make(map[string]bool, len(message.Attachments))
	for _, attachment := range message.Attachments {
		expectedHash, ok := digestByName[attachment.Filename]
		if !ok || seen[attachment.Filename] {
			return "", &notificationHeldError{code: "attachment_mismatch"}
		}
		seen[attachment.Filename] = true
		cdnURL, ok := hostedDiscordCDNURL(attachment.URL)
		if !ok {
			return "", &notificationHeldError{code: "attachment_mismatch"}
		}
		cdnReq, err := http.NewRequestWithContext(ctx, http.MethodGet, cdnURL.String(), nil)
		if err != nil {
			return "", &notificationHeldError{code: "invalid_request"}
		}
		cdnReq.Header.Set("Accept", "*/*")
		cdnResp, err := hostedDo(hostedDeliveryHTTP, cdnReq)
		if err != nil {
			return "", err
		}
		if !hostedStatusOK(cdnResp.StatusCode) {
			hostedDiscardBody(cdnResp)
			return "", hostedHTTPError(cdnResp.StatusCode)
		}
		expectedLen := int64(0)
		for _, original := range attachments {
			if original.Filename == attachment.Filename {
				expectedLen = int64(len(original.Bytes))
				break
			}
		}
		downloaded, err := hostedReadBody(cdnResp, expectedLen+hostedCDNBodySuffix)
		if err != nil || int64(len(downloaded)) != expectedLen || attachment.Size > 0 && attachment.Size != expectedLen {
			return "", &notificationHeldError{code: "attachment_mismatch"}
		}
		sum := sha256.Sum256(downloaded)
		if hex.EncodeToString(sum[:]) != expectedHash {
			return "", &notificationHeldError{code: "attachment_mismatch"}
		}
	}
	return messageID, nil
}

type hostedCalendarTime struct {
	Date     string `json:"date"`
	DateTime string `json:"dateTime"`
	TimeZone string `json:"timeZone"`
}

type hostedCalendarEvent struct {
	Kind             string             `json:"kind"`
	ID               string             `json:"id"`
	Status           string             `json:"status"`
	ETag             string             `json:"etag"`
	Summary          string             `json:"summary"`
	Description      string             `json:"description"`
	Location         string             `json:"location"`
	RecurringEventID string             `json:"recurringEventId"`
	Start            hostedCalendarTime `json:"start"`
	End              hostedCalendarTime `json:"end"`
}

type hostedCalendarEventList struct {
	Items         []hostedCalendarEvent `json:"items"`
	NextPageToken string                `json:"nextPageToken"`
}

type hostedCalendarPatch struct {
	Summary     string `json:"summary"`
	Description string `json:"description"`
}

func hostedCalendarRequest(ctx context.Context, token, method, endpoint string, body []byte, ifMatch string) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, fmt.Errorf("ledger: invalid hosted calendar request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	return hostedDo(hostedDeliveryHTTP, req)
}

func hostedCalendarEventMatches(event hostedCalendarEvent, seriesID string, target time.Time, zone string) bool {
	if event.ID == "" || event.Status == "cancelled" || event.RecurringEventID != seriesID ||
		event.Start.DateTime == "" || event.Start.TimeZone != zone {
		return false
	}
	start, err := time.Parse(time.RFC3339, event.Start.DateTime)
	return err == nil && start.Equal(target)
}

func postCalendar(ctx context.Context, token string, settings scheduleSettings, target M4NextContentTarget, duration int, zone, campaign string) error {
	if !settings.CalendarPosting {
		return fmt.Errorf("ledger: hosted calendar posting disabled")
	}
	if !hostedValidToken(token, 4096) || !hostedValidOpaqueID(settings.CalendarID, scheduleCalendarIDMax) ||
		!hostedValidOpaqueID(settings.CalendarSeriesID, scheduleCalendarIDMax) {
		return fmt.Errorf("ledger: invalid hosted calendar binding")
	}
	if duration < 1 || duration > 1440 || zone == "" || campaign == "" || hasScheduleControl(zone) || hasScheduleControl(campaign) {
		return fmt.Errorf("ledger: invalid hosted calendar request")
	}
	if _, err := loadZone(zone); err != nil {
		return fmt.Errorf("ledger: invalid hosted calendar zone")
	}
	title, teaser, ok := hostedValidateTarget(target)
	if !ok {
		return fmt.Errorf("ledger: invalid hosted calendar target")
	}
	summary, ok := hostedDisplayTitle(settings.TitlePrefix, campaign, target.Number, title)
	if !ok {
		return fmt.Errorf("ledger: invalid hosted calendar title")
	}

	calPath := hostedCalendarOrigin + "/calendars/" + url.PathEscape(settings.CalendarID) + "/events"
	pageToken := ""
	seenTokens := make(map[string]bool)
	var match *hostedCalendarEvent
	for page := 0; ; page++ {
		if page >= hostedCalendarMaxPages {
			return fmt.Errorf("ledger: hosted calendar pagination limit")
		}
		query := url.Values{}
		query.Set("singleEvents", "true")
		query.Set("showDeleted", "false")
		query.Set("orderBy", "startTime")
		query.Set("maxResults", "250")
		query.Set("timeMin", target.Start.Add(-time.Minute).UTC().Format(time.RFC3339))
		query.Set("timeMax", target.Start.Add(time.Minute).UTC().Format(time.RFC3339))
		if pageToken != "" {
			query.Set("pageToken", pageToken)
		}
		resp, err := hostedCalendarRequest(ctx, token, http.MethodGet, calPath+"?"+query.Encode(), nil, "")
		if err != nil {
			return err
		}
		if !hostedStatusOK(resp.StatusCode) {
			hostedDiscardBody(resp)
			return hostedHTTPError(resp.StatusCode)
		}
		raw, err := hostedReadBody(resp, hostedDeliveryJSONLimit)
		if err != nil {
			return err
		}
		var list hostedCalendarEventList
		if err := json.Unmarshal(raw, &list); err != nil {
			return &notificationHeldError{code: "invalid_response"}
		}
		for _, event := range list.Items {
			if !hostedCalendarEventMatches(event, settings.CalendarSeriesID, target.Start, zone) {
				continue
			}
			if match != nil {
				return fmt.Errorf("ledger: hosted calendar target ambiguous")
			}
			copied := event
			match = &copied
		}
		pageToken = list.NextPageToken
		if pageToken == "" {
			break
		}
		if seenTokens[pageToken] {
			return fmt.Errorf("ledger: hosted calendar pagination loop")
		}
		seenTokens[pageToken] = true
	}
	if match == nil {
		return fmt.Errorf("ledger: hosted calendar target not found")
	}
	if !hostedValidOpaqueID(match.ID, 512) || match.ETag == "" || hasScheduleControl(match.ETag) ||
		!hostedValidOpaqueID(match.Start.DateTime, 128) {
		return fmt.Errorf("ledger: invalid hosted calendar target event")
	}
	start, err := time.Parse(time.RFC3339, match.Start.DateTime)
	if err != nil {
		return fmt.Errorf("ledger: invalid hosted calendar target start")
	}
	end, err := time.Parse(time.RFC3339, match.End.DateTime)
	if err != nil || match.End.TimeZone != zone || end.Sub(start) != time.Duration(duration)*time.Minute {
		return fmt.Errorf("ledger: invalid hosted calendar target end")
	}

	patchBody, err := json.Marshal(hostedCalendarPatch{Summary: summary, Description: teaser})
	if err != nil {
		return fmt.Errorf("ledger: invalid hosted calendar request")
	}
	eventPath := calPath + "/" + url.PathEscape(match.ID)
	patchQuery := url.Values{}
	patchQuery.Set("sendUpdates", "none")
	resp, err := hostedCalendarRequest(ctx, token, http.MethodPatch, eventPath+"?"+patchQuery.Encode(), patchBody, match.ETag)
	if err != nil {
		return err
	}
	if !hostedStatusOK(resp.StatusCode) {
		hostedDiscardBody(resp)
		return hostedHTTPError(resp.StatusCode)
	}
	hostedDiscardBody(resp)

	readResp, err := hostedCalendarRequest(ctx, token, http.MethodGet, eventPath, nil, "")
	if err != nil {
		return err
	}
	if !hostedStatusOK(readResp.StatusCode) {
		hostedDiscardBody(readResp)
		return hostedHTTPError(readResp.StatusCode)
	}
	raw, err := hostedReadBody(readResp, hostedDeliveryJSONLimit)
	if err != nil {
		return err
	}
	var after hostedCalendarEvent
	if err := json.Unmarshal(raw, &after); err != nil || after.ID != match.ID ||
		!hostedValidOpaqueID(after.ID, 512) ||
		after.Start.TimeZone != zone || after.End.TimeZone != zone ||
		(after.RecurringEventID != "" && after.RecurringEventID != settings.CalendarSeriesID) ||
		after.Summary != summary || after.Description != teaser ||
		after.Location != match.Location || after.Start != match.Start || after.End != match.End {
		return &notificationHeldError{code: "calendar_readback_mismatch"}
	}
	return nil
}

type hostedFoundryUpdate struct {
	World  string `json:"world"`
	Title  string `json:"title"`
	Teaser string `json:"teaser"`
	Date   string `json:"date"`
	Time   string `json:"time"`
}

type hostedFoundryResult struct {
	Success   *bool  `json:"success"`
	OK        *bool  `json:"ok"`
	Queued    *bool  `json:"queued"`
	Applied   *bool  `json:"applied"`
	Status    string `json:"status"`
	Message   string `json:"message"`
	World     string `json:"world"`
	Timestamp string `json:"timestamp"`
}

func hostedFoundryBase(base string) (string, bool) {
	if base == "" || hasScheduleControl(base) || strings.TrimSpace(base) != base {
		return "", false
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil ||
		parsed.Opaque != "" || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", false
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", false
	}
	return "https://" + parsed.Host, true
}

func queueFoundry(ctx context.Context, base, token string, settings scheduleSettings, target M4NextContentTarget, zone string) error {
	if !settings.FoundryPosting {
		return fmt.Errorf("ledger: hosted foundry posting disabled")
	}
	origin, ok := hostedFoundryBase(base)
	if !ok || !hostedValidToken(token, 4096) {
		return fmt.Errorf("ledger: invalid hosted foundry binding")
	}
	world, ok := boundedScheduleText(settings.FoundryWorld, scheduleFoundryWorldMax, true)
	if !ok || hasScheduleControl(world) {
		return fmt.Errorf("ledger: invalid hosted foundry world")
	}
	if zone == "" || hasScheduleControl(zone) {
		return fmt.Errorf("ledger: invalid hosted foundry zone")
	}
	loc, err := loadZone(zone)
	if err != nil {
		return fmt.Errorf("ledger: invalid hosted foundry zone")
	}
	title, teaser, ok := hostedValidateTarget(target)
	if !ok {
		return fmt.Errorf("ledger: invalid hosted foundry target")
	}
	if strings.ContainsAny(title, "\r\n\x00") {
		return fmt.Errorf("ledger: invalid hosted foundry target")
	}
	local := target.Start.In(loc)
	update := hostedFoundryUpdate{
		World:  world,
		Title:  fmt.Sprintf("#%d: %s", target.Number, title),
		Teaser: teaser,
		Date:   local.Format(dateLayout),
		Time:   local.Format("15:04"),
	}
	body, err := json.Marshal(update)
	if err != nil {
		return fmt.Errorf("ledger: invalid hosted foundry request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/update-session", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("ledger: invalid hosted foundry request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := hostedDo(hostedDeliveryHTTP, req)
	if err != nil {
		return err
	}
	if !hostedStatusOK(resp.StatusCode) {
		hostedDiscardBody(resp)
		return hostedHTTPError(resp.StatusCode)
	}
	raw, err := hostedReadBody(resp, 64<<10)
	if err != nil {
		return err
	}
	var result hostedFoundryResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return &notificationHeldError{code: "invalid_response"}
	}
	status := strings.ToLower(strings.TrimSpace(result.Status))
	if result.Success == nil || !*result.Success ||
		result.OK != nil && !*result.OK ||
		result.Applied != nil && *result.Applied ||
		result.Queued != nil && !*result.Queued ||
		status == "applied" || status == "complete" || status == "completed" ||
		status == "error" || status == "failed" || status == "rejected" ||
		!strings.EqualFold(result.World, world) {
		return &notificationHeldError{code: "foundry_rejected"}
	}
	queued := result.Queued != nil && *result.Queued
	if result.Message != "Update queued for module pickup" && !queued {
		return &notificationHeldError{code: "not_queued"}
	}
	return nil
}
