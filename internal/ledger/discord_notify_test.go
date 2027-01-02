// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type discordNotifyTestTransport func(*http.Request) (*http.Response, error)

func (f discordNotifyTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func discordNotifyTestResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func setDiscordNotifyTestClient(t *testing.T, transport http.RoundTripper) {
	t.Helper()
	old := discordNotifyHTTP
	discordNotifyHTTP = &http.Client{
		Transport:     transport,
		Timeout:       old.Timeout,
		CheckRedirect: old.CheckRedirect,
	}
	t.Cleanup(func() { discordNotifyHTTP = old })
}

func discordNotifyChannelOK(req *http.Request, guildID, channelID string) (*http.Response, bool) {
	if req.Method != http.MethodGet || req.URL.Scheme != "https" || req.URL.Host != "discord.com" ||
		req.URL.Path != "/api/v10/channels/"+channelID ||
		req.Header.Get("Authorization") != "Bot synthetic-bot-token" ||
		req.Header.Get("Accept") != "application/json" {
		return nil, false
	}
	return discordNotifyTestResponse(http.StatusOK,
		`{"id":"`+channelID+`","guild_id":"`+guildID+`","type":0}`), true
}

func validDiscordNotifyOutbound(t *testing.T) NotificationOutbound {
	t.Helper()
	number := 4
	payload, err := json.Marshal(upcomingNotification{
		IdempotencyID: "notification-1",
		Kind:          notificationKindUpcoming24h,
		RouteScope:    notificationRouteCampaign,
		CampaignID:    "campaign-private-id",
		CampaignName:  "Synthetic Campaign",
		SlotID:        "slot-private-id",
		GuildID:       "111111111111111111",
		ChannelID:     "222222222222222222",
		GMID:          "gm-private-id",
		Date:          "2026-01-11",
		Start:         time.Date(2026, 1, 11, 12, 0, 0, 0, time.UTC),
		Number:        &number,
	})
	if err != nil {
		t.Fatal(err)
	}
	return NotificationOutbound{
		IdempotencyID:   "notification-1",
		CampaignID:      "campaign-private-id",
		Kind:            notificationKindUpcoming24h,
		RouteScope:      notificationRouteCampaign,
		GuildID:         "111111111111111111",
		ChannelID:       "222222222222222222",
		GMID:            "gm-private-id",
		SlotID:          "slot-private-id",
		DestinationKind: "channel",
		DestinationID:   "222222222222222222",
		Method:          http.MethodPost,
		Payload:         payload,
	}
}

func TestDiscordNotifyClientBounds(t *testing.T) {
	if discordNotifyHTTP.Timeout != notificationSendTimeout {
		t.Fatalf("discord notify timeout = %v", discordNotifyHTTP.Timeout)
	}
	if discordNotifyHTTP.CheckRedirect == nil {
		t.Fatal("discord notify redirect policy missing")
	}
	if err := discordNotifyHTTP.CheckRedirect(&http.Request{}, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("discord notify redirect error = %v", err)
	}
}

func TestNewDiscordNotificationSenderTokenValidation(t *testing.T) {
	for _, bad := range []string{
		"", " token", "token ", "token\nvalue", "token\x00",
		strings.Repeat("x", maxDiscordBotTokenBytes+1),
	} {
		if _, err := NewDiscordNotificationSender(bad); err == nil {
			t.Fatalf("accepted invalid Discord bot token %q", bad)
		}
	}
	if _, err := NewDiscordNotificationSender("synthetic-bot-token"); err != nil {
		t.Fatalf("valid Discord bot token rejected: %v", err)
	}
}

func TestDiscordNotificationSenderUpcoming(t *testing.T) {
	var capturedContent, capturedNonce string
	calls := 0
	setDiscordNotifyTestClient(t, discordNotifyTestTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet {
			if resp, ok := discordNotifyChannelOK(req, "111111111111111111", "222222222222222222"); ok {
				return resp, nil
			}
			return nil, fmt.Errorf("unexpected Discord GET %s", req.URL.String())
		}
		if req.Method != http.MethodPost || req.URL.Scheme != "https" || req.URL.Host != "discord.com" ||
			req.URL.Path != "/api/v10/channels/222222222222222222/messages" {
			return nil, fmt.Errorf("unexpected Discord request %s %s", req.Method, req.URL.String())
		}
		if req.Header.Get("Authorization") != "Bot synthetic-bot-token" ||
			req.Header.Get("Content-Type") != "application/json" {
			return nil, errors.New("unexpected Discord headers")
		}
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		if !strings.Contains(string(raw), `"parse":[]`) {
			return nil, errors.New("Discord mentions not suppressed")
		}
		var message discordNotificationMessage
		if err := json.Unmarshal(raw, &message); err != nil {
			return nil, err
		}
		if message.AllowedMentions.Parse == nil || len(message.AllowedMentions.Parse) != 0 {
			return nil, errors.New("Discord allowed mentions parse not empty")
		}
		if !message.EnforceNonce || len(message.Nonce) == 0 || len(message.Nonce) > 25 {
			return nil, fmt.Errorf("Discord nonce enforcement = %q, %v", message.Nonce, message.EnforceNonce)
		}
		capturedContent = message.Content
		capturedNonce = message.Nonce
		calls++
		return discordNotifyTestResponse(http.StatusOK, `{"id":"999999999999999999"}`), nil
	}))
	sender, err := NewDiscordNotificationSender("synthetic-bot-token")
	if err != nil {
		t.Fatal(err)
	}
	out := validDiscordNotifyOutbound(t)
	var payload upcomingNotification
	if err := json.Unmarshal(out.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	receipt, err := sender(context.Background(), out)
	if err != nil || receipt != "999999999999999999" {
		t.Fatalf("upcoming send = %q, %v", receipt, err)
	}
	want := fmt.Sprintf("Reminder: Synthetic Campaign — session 4 starts <t:%d:f>.", payload.Start.Unix())
	if capturedContent != want {
		t.Fatalf("upcoming content = %q, want %q", capturedContent, want)
	}
	wantNonce := discordNotificationNonceValue("notification-1", "222222222222222222", want)
	if capturedNonce != wantNonce {
		t.Fatalf("upcoming nonce = %q, want %q", capturedNonce, wantNonce)
	}
	for _, leaked := range []string{"campaign-private-id", "slot-private-id", "gm-private-id"} {
		if strings.Contains(capturedContent, leaked) {
			t.Fatalf("upcoming content leaked %q: %q", leaked, capturedContent)
		}
	}
	if calls != 1 {
		t.Fatalf("upcoming HTTP POST calls = %d", calls)
	}

	payload.Kind = notificationKindUpcoming1h
	payload.IdempotencyID = "notification-2"
	out = validDiscordNotifyOutbound(t)
	out.IdempotencyID = "notification-2"
	out.Kind = notificationKindUpcoming1h
	out.Payload, err = json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	capturedContent = ""
	calls = 0
	receipt, err = sender(context.Background(), out)
	if err != nil || receipt != "999999999999999999" {
		t.Fatalf("upcoming 1h send = %q, %v", receipt, err)
	}
	want = fmt.Sprintf("Starting soon: Synthetic Campaign — session 4 starts <t:%d:f>.", payload.Start.Unix())
	if capturedContent != want {
		t.Fatalf("upcoming 1h content = %q, want %q", capturedContent, want)
	}
	if calls != 1 {
		t.Fatalf("upcoming 1h HTTP POST calls = %d", calls)
	}
}

func TestDiscordNotificationNonceChangesWithMessage(t *testing.T) {
	var nonces []string
	setDiscordNotifyTestClient(t, discordNotifyTestTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet {
			if resp, ok := discordNotifyChannelOK(req, "111111111111111111", "222222222222222222"); ok {
				return resp, nil
			}
			return nil, errors.New("unexpected Discord channel request")
		}
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		var message discordNotificationMessage
		if err := json.Unmarshal(raw, &message); err != nil {
			return nil, err
		}
		nonces = append(nonces, message.Nonce)
		return discordNotifyTestResponse(http.StatusOK, `{"id":"999999999999999999"}`), nil
	}))
	sender, err := NewDiscordNotificationSender("synthetic-bot-token")
	if err != nil {
		t.Fatal(err)
	}
	out := validDiscordNotifyOutbound(t)
	for i := 0; i < 2; i++ {
		if _, err := sender(context.Background(), out); err != nil {
			t.Fatal(err)
		}
	}
	if nonces[0] == "" || nonces[0] != nonces[1] {
		t.Fatalf("nonce not deterministic for unchanged message: %q", nonces)
	}
	var payload upcomingNotification
	if err := json.Unmarshal(out.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	payload.CampaignName = "Changed Campaign"
	out.Payload, err = json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sender(context.Background(), out); err != nil {
		t.Fatal(err)
	}
	if nonces[2] == nonces[0] {
		t.Fatalf("changed message reused nonce %q", nonces[2])
	}
}

func TestDiscordNotificationChannelVerification(t *testing.T) {
	for _, tc := range []struct {
		name   string
		get    func(*http.Request) (*http.Response, error)
		code   string
		state  string
		status int
	}{
		{
			name: "wrong guild",
			get: func(*http.Request) (*http.Response, error) {
				return discordNotifyTestResponse(http.StatusOK,
					`{"id":"222222222222222222","guild_id":"333333333333333333","type":0}`), nil
			},
			code: "invalid_route", state: "held",
		},
		{
			name: "wrong type",
			get: func(*http.Request) (*http.Response, error) {
				return discordNotifyTestResponse(http.StatusOK,
					`{"id":"222222222222222222","guild_id":"111111111111111111","type":2}`), nil
			},
			code: "invalid_route", state: "held",
		},
		{
			name: "wrong channel",
			get: func(*http.Request) (*http.Response, error) {
				return discordNotifyTestResponse(http.StatusOK,
					`{"id":"333333333333333333","guild_id":"111111111111111111","type":0}`), nil
			},
			code: "invalid_route", state: "held",
		},
		{
			name: "missing type",
			get: func(*http.Request) (*http.Response, error) {
				return discordNotifyTestResponse(http.StatusOK,
					`{"id":"222222222222222222","guild_id":"111111111111111111"}`), nil
			},
			code: "invalid_route", state: "held",
		},
		{
			name: "malformed",
			get: func(*http.Request) (*http.Response, error) {
				return discordNotifyTestResponse(http.StatusOK, `{`), nil
			},
			code: "invalid_response", state: "held",
		},
		{
			name: "forbidden",
			get: func(*http.Request) (*http.Response, error) {
				return discordNotifyTestResponse(http.StatusForbidden, `{}`), nil
			},
			code: "http_403", state: "failed",
		},
		{
			name: "rate limited",
			get: func(*http.Request) (*http.Response, error) {
				return discordNotifyTestResponse(http.StatusTooManyRequests, `{}`), nil
			},
			code: "rate_limited", state: "failed",
		},
		{
			name: "server error",
			get: func(*http.Request) (*http.Response, error) {
				return discordNotifyTestResponse(http.StatusInternalServerError, `{}`), nil
			},
			code: "ambiguous", state: "held",
		},
		{
			name: "network error",
			get: func(*http.Request) (*http.Response, error) {
				return nil, errors.New("timeout")
			},
			code: "ambiguous", state: "held",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gets, posts := 0, 0
			setDiscordNotifyTestClient(t, discordNotifyTestTransport(func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodGet {
					if req.URL.Scheme != "https" || req.URL.Host != "discord.com" ||
						req.URL.Path != "/api/v10/channels/222222222222222222" ||
						req.Header.Get("Authorization") != "Bot synthetic-bot-token" {
						return nil, fmt.Errorf("unexpected verification request %s %s", req.Method, req.URL.String())
					}
					gets++
					return tc.get(req)
				}
				posts++
				return discordNotifyTestResponse(http.StatusOK, `{"id":"999999999999999999"}`), nil
			}))
			sender, err := NewDiscordNotificationSender("synthetic-bot-token")
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := sender(context.Background(), validDiscordNotifyOutbound(t))
			state, messageID, code := classifyNotificationSend(receipt, err)
			if state != tc.state || messageID != "" || code != tc.code {
				t.Fatalf("classification = %q, %q, %q; err=%v", state, messageID, code, err)
			}
			if gets != 1 || posts != 0 {
				t.Fatalf("HTTP GET=%d POST=%d, wrong guild/type must not POST", gets, posts)
			}
		})
	}
}

func TestDiscordNotificationSenderWeeklyDigest(t *testing.T) {
	var capturedContent string
	setDiscordNotifyTestClient(t, discordNotifyTestTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet {
			if resp, ok := discordNotifyChannelOK(req, "111111111111111111", "222222222222222222"); ok {
				return resp, nil
			}
			return nil, errors.New("unexpected Discord digest GET")
		}
		if req.Method != http.MethodPost || req.URL.Scheme != "https" || req.URL.Host != "discord.com" ||
			req.URL.Path != "/api/v10/channels/222222222222222222/messages" ||
			req.Header.Get("Authorization") != "Bot synthetic-bot-token" {
			return nil, errors.New("unexpected Discord digest request")
		}
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		if !strings.Contains(string(raw), `"parse":[]`) {
			return nil, errors.New("Discord digest mentions not suppressed")
		}
		var message discordNotificationMessage
		if err := json.Unmarshal(raw, &message); err != nil {
			return nil, err
		}
		if message.AllowedMentions.Parse == nil || len(message.AllowedMentions.Parse) != 0 {
			return nil, errors.New("Discord digest allowed mentions parse not empty")
		}
		capturedContent = message.Content
		return discordNotifyTestResponse(http.StatusOK, `{"id":"999999999999999999"}`), nil
	}))
	one, two := 2, 7
	first := time.Date(2026, 1, 6, 19, 0, 0, 0, time.UTC)
	second := time.Date(2026, 1, 8, 19, 0, 0, 0, time.UTC)
	payload, err := json.Marshal(weeklyDigestNotification{
		IdempotencyID: "digest-1",
		Kind:          notificationKindWeeklyDigest,
		RouteScope:    notificationRouteGlobal,
		GuildID:       "111111111111111111",
		ChannelID:     "222222222222222222",
		GMID:          "gm-private-id",
		Timezone:      "America/Chicago",
		WindowStart:   "2026-01-05",
		WindowEnd:     "2026-01-12",
		Sets: []digestSlot{
			{
				SlotID: "slot-private-a", CampaignName: "Synthetic Campaign\n@everyone",
				Date: "2026-01-06", Start: first, Number: &one,
			},
			{
				SlotID: "slot-private-b", CampaignName: "",
				Date: "2026-01-08", Start: second, Number: &two,
			},
		},
		Skips: make([]digestSlot, 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	out := NotificationOutbound{
		IdempotencyID:   "digest-1",
		Kind:            notificationKindWeeklyDigest,
		RouteScope:      notificationRouteGlobal,
		GuildID:         "111111111111111111",
		ChannelID:       "222222222222222222",
		DestinationKind: "channel",
		DestinationID:   "222222222222222222",
		Method:          http.MethodPost,
		Payload:         payload,
	}
	sender, err := NewDiscordNotificationSender("synthetic-bot-token")
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := sender(context.Background(), out)
	if err != nil || receipt != "999999999999999999" {
		t.Fatalf("digest send = %q, %v", receipt, err)
	}
	for _, want := range []string{
		"Weekly schedule 2026-01-05 – 2026-01-12 (America/Chicago):",
		fmt.Sprintf("- 2026-01-06 — Synthetic Campaign @everyone — session 2 — <t:%d:f>", first.Unix()),
		fmt.Sprintf("- 2026-01-08 — Session 7 — <t:%d:f>", second.Unix()),
	} {
		if !strings.Contains(capturedContent, want) {
			t.Fatalf("digest content missing %q: %q", want, capturedContent)
		}
	}
	if strings.Contains(capturedContent, "Synthetic Campaign\n@everyone") {
		t.Fatalf("digest kept control separator in campaign name: %q", capturedContent)
	}
	for _, leaked := range []string{"slot-private-a", "slot-private-b", "gm-private-id", "private reason"} {
		if strings.Contains(capturedContent, leaked) {
			t.Fatalf("digest content leaked %q: %q", leaked, capturedContent)
		}
	}
}

func TestDiscordNotificationDigestContentBounded(t *testing.T) {
	var capturedContent string
	setDiscordNotifyTestClient(t, discordNotifyTestTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet {
			if resp, ok := discordNotifyChannelOK(req, "111111111111111111", "222222222222222222"); ok {
				return resp, nil
			}
			return nil, errors.New("unexpected Discord digest GET")
		}
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		var message discordNotificationMessage
		if err := json.Unmarshal(raw, &message); err != nil {
			return nil, err
		}
		capturedContent = message.Content
		return discordNotifyTestResponse(http.StatusOK, `{"id":"999999999999999999"}`), nil
	}))
	sets := make([]digestSlot, 0, 80)
	start := time.Date(2026, 1, 6, 19, 0, 0, 0, time.UTC)
	for i := 0; i < 80; i++ {
		number := i + 1
		sets = append(sets, digestSlot{
			SlotID:       fmt.Sprintf("slot-%d", i),
			CampaignName: strings.Repeat("Long Campaign Name ", 8),
			Date:         "2026-01-06",
			Start:        start,
			Number:       &number,
		})
	}
	payload, err := json.Marshal(weeklyDigestNotification{
		IdempotencyID: "digest-many",
		Kind:          notificationKindWeeklyDigest,
		RouteScope:    notificationRouteGlobal,
		GuildID:       "111111111111111111",
		ChannelID:     "222222222222222222",
		Timezone:      "UTC",
		WindowStart:   "2026-01-05",
		WindowEnd:     "2026-01-12",
		Sets:          sets,
		Skips:         make([]digestSlot, 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	out := NotificationOutbound{
		IdempotencyID:   "digest-many",
		Kind:            notificationKindWeeklyDigest,
		RouteScope:      notificationRouteGlobal,
		GuildID:         "111111111111111111",
		ChannelID:       "222222222222222222",
		DestinationKind: "channel",
		DestinationID:   "222222222222222222",
		Method:          http.MethodPost,
		Payload:         payload,
	}
	sender, err := NewDiscordNotificationSender("synthetic-bot-token")
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := sender(context.Background(), out)
	if err != nil || receipt != "999999999999999999" {
		t.Fatalf("bounded digest send = %q, %v", receipt, err)
	}
	if utf8.RuneCountInString(capturedContent) > discordNotifyContentLimit ||
		utf8.RuneCountInString(capturedContent) > discordMessageContentLimit {
		t.Fatalf("digest content runes = %d", utf8.RuneCountInString(capturedContent))
	}
	if !strings.Contains(capturedContent, "… and ") {
		t.Fatalf("digest truncation note missing: %q", capturedContent)
	}
}

func TestDiscordNotificationSenderHoldsUnsupportedAndInvalid(t *testing.T) {
	old := discordNotifyHTTP
	defer func() { discordNotifyHTTP = old }()
	calls := 0
	discordNotifyHTTP = &http.Client{
		Transport: discordNotifyTestTransport(func(*http.Request) (*http.Response, error) {
			calls++
			return nil, errors.New("unexpected outbound send")
		}),
		Timeout:       old.Timeout,
		CheckRedirect: old.CheckRedirect,
	}
	sender, err := NewDiscordNotificationSender("synthetic-bot-token")
	if err != nil {
		t.Fatal(err)
	}
	base := validDiscordNotifyOutbound(t)
	for _, tc := range []struct {
		name   string
		mutate func(*NotificationOutbound)
		code   string
	}{
		{"attendance", func(out *NotificationOutbound) {
			out.Kind = notificationKindAttendance
			out.Payload = json.RawMessage(`{}`)
		}, "unsupported_kind"},
		{"attendance redaction", func(out *NotificationOutbound) {
			out.Kind = notificationKindAttendanceRedaction
			out.Method = http.MethodPatch
			out.Payload = json.RawMessage(`{}`)
		}, "unsupported_kind"},
		{"upcoming patch method", func(out *NotificationOutbound) {
			out.Method = http.MethodPatch
		}, "unsupported_method"},
		{"dm destination", func(out *NotificationOutbound) {
			out.DestinationKind = "dm"
			out.DestinationID = "333333333333333333"
		}, "unsupported_destination"},
		{"destination mismatch", func(out *NotificationOutbound) {
			out.DestinationID = "333333333333333333"
		}, "invalid_route"},
		{"invalid guild", func(out *NotificationOutbound) {
			out.GuildID = "not-a-guild"
		}, "invalid_route"},
		{"invalid payload json", func(out *NotificationOutbound) {
			out.Payload = json.RawMessage(`{`)
		}, "invalid_payload"},
		{"payload guild mismatch", func(out *NotificationOutbound) {
			var payload upcomingNotification
			if err := json.Unmarshal(out.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			payload.GuildID = "333333333333333333"
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			out.Payload = raw
		}, "invalid_payload"},
		{"payload scope mismatch", func(out *NotificationOutbound) {
			var payload upcomingNotification
			if err := json.Unmarshal(out.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			payload.RouteScope = notificationRouteGlobal
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			out.Payload = raw
		}, "invalid_payload"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := base
			tc.mutate(&out)
			receipt, err := sender(context.Background(), out)
			state, messageID, code := classifyNotificationSend(receipt, err)
			if state != "held" || messageID != "" || code != tc.code {
				t.Fatalf("held classification = %q, %q, %q; err=%v", state, messageID, code, err)
			}
			if err != nil && strings.Contains(err.Error(), "synthetic-bot-token") {
				t.Fatalf("error leaked token: %v", err)
			}
		})
	}
	if calls != 0 {
		t.Fatalf("held notifications made %d HTTP calls", calls)
	}
}

func TestDiscordNotificationSenderHTTPClassification(t *testing.T) {
	old := discordNotifyHTTP
	defer func() { discordNotifyHTTP = old }()
	status := http.StatusOK
	body := `{"id":"999999999999999999"}`
	var transportErr error
	gets, posts := 0, 0
	discordNotifyHTTP = &http.Client{
		Transport: discordNotifyTestTransport(func(req *http.Request) (*http.Response, error) {
			if req.Method == http.MethodGet {
				gets++
				if resp, ok := discordNotifyChannelOK(req, "111111111111111111", "222222222222222222"); ok {
					return resp, nil
				}
				return nil, errors.New("unexpected Discord verification request")
			}
			posts++
			if transportErr != nil {
				return nil, transportErr
			}
			resp := discordNotifyTestResponse(status, body)
			if status >= 300 && status < 400 {
				resp.Header.Set("Location", "https://evil.example/steal")
			}
			return resp, nil
		}),
		Timeout:       old.Timeout,
		CheckRedirect: old.CheckRedirect,
	}
	sender, err := NewDiscordNotificationSender("synthetic-bot-token")
	if err != nil {
		t.Fatal(err)
	}
	out := validDiscordNotifyOutbound(t)
	for _, tc := range []struct {
		name         string
		status       int
		body         string
		transportErr error
		state        string
		code         string
		messageID    string
	}{
		{"redirect", http.StatusFound, ``, nil, "failed", "redirect", ""},
		{"forbidden", http.StatusForbidden, `{"message":"private reason"}`, nil, "failed", "http_403", ""},
		{"rate limited", http.StatusTooManyRequests, `{}`, nil, "failed", "rate_limited", ""},
		{"server error", http.StatusInternalServerError, `{"message":"private reason"}`, nil, "held", "ambiguous", ""},
		{"network error", 0, "", errors.New("timeout"), "held", "ambiguous", ""},
		{"invalid response", http.StatusOK, `{`, nil, "held", "invalid_response", ""},
		{"missing id", http.StatusOK, `{}`, nil, "held", "invalid_response", ""},
		{"invalid id", http.StatusOK, `{"id":"not-a-snowflake"}`, nil, "held", "invalid_response", ""},
		{"success", http.StatusOK, `{"id":"999999999999999999"}`, nil, "sent", "", "999999999999999999"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, body, transportErr, gets, posts = tc.status, tc.body, tc.transportErr, 0, 0
			receipt, err := sender(context.Background(), out)
			state, messageID, code := classifyNotificationSend(receipt, err)
			if state != tc.state || messageID != tc.messageID || code != tc.code {
				t.Fatalf("classification = %q, %q, %q; err=%v", state, messageID, code, err)
			}
			if gets != 1 || posts != 1 {
				t.Fatalf("HTTP GET=%d POST=%d", gets, posts)
			}
			if err != nil && (strings.Contains(err.Error(), "private reason") ||
				strings.Contains(err.Error(), "synthetic-bot-token")) {
				t.Fatalf("error leaked private data: %v", err)
			}
		})
	}
}

func TestPlanNotificationsIncludesSafeCampaignNames(t *testing.T) {
	now := time.Date(2026, 1, 5, 16, 0, 0, 0, time.UTC)
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	windowStart := time.Date(2026, 1, 5, 9, 0, 0, 0, loc)
	number := 1
	input := notificationPlanInput{
		Campaigns: []notificationPlanCampaign{{
			ID:                  "campaign-1",
			Name:                "Synthetic Campaign",
			ShortName:           "Syn",
			Status:              "active",
			GMID:                "gm-1",
			GuildID:             "111111111111111111",
			SchedulingChannelID: "222222222222222222",
			Slots: []CalendarSlot{
				{ID: "slot-1", Date: "2026-01-05", Start: windowStart, Number: &number},
				{ID: "slot-2", Date: "2026-01-06", Start: now.Add(24 * time.Hour)},
			},
		}},
		GlobalRoutes: []notificationRoute{{
			GuildID: "111111111111111111", ChannelID: "333333333333333333",
			Timezone: "America/Chicago", Hour: 9,
		}},
	}
	plan, err := PlanNotifications(now, input)
	if err != nil {
		t.Fatal(err)
	}
	foundDigest := false
	for _, digest := range plan.Digests {
		if digest.GuildID != "111111111111111111" || digest.ChannelID != "333333333333333333" {
			continue
		}
		foundDigest = true
		if len(digest.Sets) != 2 || digest.Sets[0].CampaignName != "Synthetic Campaign" ||
			digest.Sets[1].CampaignName != "Synthetic Campaign" {
			t.Fatalf("digest sets campaign names = %+v", digest.Sets)
		}
	}
	if !foundDigest {
		t.Fatalf("digest missing: %+v", plan.Digests)
	}
	foundUpcoming := false
	for _, upcoming := range plan.Upcoming {
		if upcoming.Kind != notificationKindUpcoming24h || upcoming.SlotID != "slot-2" {
			continue
		}
		foundUpcoming = true
		if upcoming.CampaignName != "Synthetic Campaign" {
			t.Fatalf("upcoming campaign name = %q", upcoming.CampaignName)
		}
	}
	if !foundUpcoming {
		t.Fatalf("upcoming 24h missing: %+v", plan.Upcoming)
	}
}
