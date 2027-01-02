// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

type hostedDeliveryTestRoundTrip func(*http.Request) (*http.Response, error)

func (f hostedDeliveryTestRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func hostedDeliveryTestResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func hostedDeliverySetDiscordClient(t *testing.T, transport http.RoundTripper) {
	t.Helper()
	previous := discordNotifyHTTP
	discordNotifyHTTP = &http.Client{Transport: transport}
	t.Cleanup(func() { discordNotifyHTTP = previous })
}

func hostedDeliverySetHTTPClient(t *testing.T, transport http.RoundTripper) {
	t.Helper()
	previous := hostedDeliveryHTTP.Transport
	hostedDeliveryHTTP.Transport = transport
	t.Cleanup(func() { hostedDeliveryHTTP.Transport = previous })
}

func hostedDeliveryRecapSettings() scheduleSettings {
	return scheduleSettings{
		Mode:           "full",
		NotesDelivery:  true,
		GuildID:        "111111111111111111",
		NotesChannelID: "222222222222222222",
	}
}

func hostedDeliveryRecapFiles() map[string][]byte {
	return map[string][]byte{
		"0001 - Bell.pdf":                   []byte("%PDF-1.4 full"),
		"0001 - Bell - dramatic.pdf":        []byte("%PDF-1.4 dramatic"),
		"0001 - Bell - snarky.pdf":          []byte("%PDF-1.4 snarky"),
		"0001 - Bell - limerick.pdf":        []byte("%PDF-1.4 limerick"),
		"0001 - Bell - campaign so far.pdf": []byte("%PDF-1.4 so far"),
	}
}

func TestHostedDeliveryDisabledSettingsSendNothing(t *testing.T) {
	requests := 0
	transport := hostedDeliveryTestRoundTrip(func(*http.Request) (*http.Response, error) {
		requests++
		return hostedDeliveryTestResponse(http.StatusInternalServerError, ""), nil
	})
	hostedDeliverySetDiscordClient(t, transport)
	hostedDeliverySetHTTPClient(t, transport)
	target := M4NextContentTarget{
		SlotID: "slot-1", Number: 2, Start: time.Date(2026, 1, 15, 19, 0, 0, 0, time.UTC),
		Title: stringPtrForHostedTest("Bell"), Teaser: stringPtrForHostedTest("Teaser"),
	}
	if _, err := deliverRecap(context.Background(), "bot-token", scheduleSettings{}, "key", "Title", target.Start, hostedDeliveryRecapFiles()); err == nil {
		t.Fatal("disabled recap delivery accepted")
	}
	if err := postCalendar(context.Background(), "calendar-token", scheduleSettings{}, target, 60, "UTC", "Campaign"); err == nil {
		t.Fatal("disabled calendar posting accepted")
	}
	if err := queueFoundry(context.Background(), "https://foundry.example.invalid", "foundry-token", scheduleSettings{}, target, "UTC"); err == nil {
		t.Fatal("disabled foundry posting accepted")
	}
	if requests != 0 {
		t.Fatalf("disabled adapters made %d requests", requests)
	}
}

func stringPtrForHostedTest(value string) *string { return &value }

func TestDeliverRecapMultipartNonceAndCDNReadback(t *testing.T) {
	settings := hostedDeliveryRecapSettings()
	files := hostedDeliveryRecapFiles()
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	const messageID = "123456789012345678"
	posted := false
	cdnRequests := 0

	transport := hostedDeliveryTestRoundTrip(func(req *http.Request) (*http.Response, error) {
		switch {
		case req.Method == http.MethodGet && req.URL.String() == discordNotifyAPIBase+"/channels/"+settings.NotesChannelID:
			if req.Header.Get("Authorization") != "Bot bot-token" {
				t.Fatalf("verify authorization = %q", req.Header.Get("Authorization"))
			}
			return hostedDeliveryTestResponse(http.StatusOK,
				`{"id":"`+settings.NotesChannelID+`","guild_id":"`+settings.GuildID+`","type":0}`), nil
		case req.Method == http.MethodPost && req.URL.String() == discordNotifyAPIBase+"/channels/"+settings.NotesChannelID+"/messages":
			posted = true
			if req.Header.Get("Authorization") != "Bot bot-token" || !strings.HasPrefix(req.Header.Get("Content-Type"), "multipart/form-data;") {
				t.Fatalf("send headers auth=%q content-type=%q", req.Header.Get("Authorization"), req.Header.Get("Content-Type"))
			}
			reader, err := req.MultipartReader()
			if err != nil {
				t.Fatal(err)
			}
			var payload hostedDiscordPayload
			var gotFiles []string
			for {
				part, err := reader.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(part)
				if err != nil {
					t.Fatal(err)
				}
				switch {
				case part.FormName() == "payload_json":
					if err := json.Unmarshal(data, &payload); err != nil {
						t.Fatal(err)
					}
				case strings.HasPrefix(part.FormName(), "files["):
					gotFiles = append(gotFiles, part.FileName())
					if !bytes.Equal(data, files[part.FileName()]) {
						t.Fatalf("uploaded bytes changed for %q", part.FileName())
					}
				}
			}
			if !reflect.DeepEqual(gotFiles, names) {
				t.Fatalf("multipart files = %v, want %v", gotFiles, names)
			}
			if payload.Nonce == "" || !payload.EnforceNonce || len(payload.AllowedMentions.Parse) != 0 ||
				len(payload.Attachments) != 5 || payload.Content == "" {
				t.Fatalf("payload = %+v", payload)
			}
			return hostedDeliveryTestResponse(http.StatusOK, `{"id":"`+messageID+`"}`), nil
		case req.Method == http.MethodGet && req.URL.String() == discordNotifyAPIBase+"/channels/"+settings.NotesChannelID+"/messages/"+messageID:
			var attachments []string
			for _, name := range names {
				attachments = append(attachments, `{"id":"1","filename":"`+name+`","size":`+
					`0,"url":"https://cdn.discordapp.com/attachments/1/2/`+strings.ReplaceAll(name, " ", "%20")+`?sig=abc"}`)
			}
			return hostedDeliveryTestResponse(http.StatusOK,
				`{"id":"`+messageID+`","channel_id":"`+settings.NotesChannelID+`","attachments":[`+
					strings.Join(attachments, ",")+`]}`), nil
		case req.Method == http.MethodGet && req.URL.Host == "cdn.discordapp.com":
			cdnRequests++
			if req.Header.Get("Authorization") != "" {
				t.Fatalf("CDN request carried bot auth")
			}
			name := strings.TrimPrefix(req.URL.EscapedPath(), "/attachments/1/2/")
			decoded, err := urlPathUnescape(name)
			if err != nil {
				t.Fatal(err)
			}
			return hostedDeliveryTestResponse(http.StatusOK, string(files[decoded])), nil
		default:
			t.Fatalf("unexpected request %s %s", req.Method, req.URL.String())
			return nil, nil
		}
	})
	hostedDeliverySetDiscordClient(t, transport)
	hostedDeliverySetHTTPClient(t, transport)
	id, err := deliverRecap(context.Background(), "bot-token", settings, "recap-key", "#1: Bell",
		time.Date(2026, 1, 7, 19, 0, 0, 0, time.UTC), files)
	if err != nil {
		t.Fatal(err)
	}
	if id != messageID || !posted || cdnRequests != 5 {
		t.Fatalf("id=%q posted=%v cdn=%d", id, posted, cdnRequests)
	}
}

func urlPathUnescape(value string) (string, error) {
	value = strings.ReplaceAll(value, "%20", " ")
	return value, nil
}

func TestDeliverRecapRejectsWrongAttachmentCountAndBadCDN(t *testing.T) {
	settings := hostedDeliveryRecapSettings()
	files := hostedDeliveryRecapFiles()
	delete(files, "0001 - Bell.pdf")
	hostedDeliverySetDiscordClient(t, hostedDeliveryTestRoundTrip(func(req *http.Request) (*http.Response, error) {
		return nil, &hostedTestFatalError{message: "request made for invalid attachment set"}
	}))
	if _, err := deliverRecap(context.Background(), "bot-token", settings, "key", "Title", time.Now(), files); err == nil {
		t.Fatal("four attachments accepted")
	}
}

type hostedTestFatalError struct{ message string }

func (e *hostedTestFatalError) Error() string { return e.message }

func TestPostCalendarFindsPaginatedSeriesAndVerifiesReadback(t *testing.T) {
	const (
		calendarID = "calendar-1"
		seriesID   = "series-1"
		zone       = "America/Chicago"
		eventID    = "event-child"
		token      = "calendar-token"
	)
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 16, 1, 0, 0, 0, time.UTC)
	end := start.Add(90 * time.Minute)
	original := hostedCalendarEvent{
		ID: eventID, Status: "confirmed", ETag: `"etag-1"`,
		Summary: "Old", Description: "Old description", Location: "Room A",
		RecurringEventID: seriesID,
		Start:            hostedCalendarTime{DateTime: start.In(loc).Format(time.RFC3339), TimeZone: zone},
		End:              hostedCalendarTime{DateTime: end.In(loc).Format(time.RFC3339), TimeZone: zone},
	}
	updated := original
	updated.Summary = "Prefix Campaign #7: The Bell"
	updated.Description = "Bring lanterns."
	patched := false
	readbacks := 0
	transport := hostedDeliveryTestRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "Bearer "+token {
			t.Fatalf("calendar auth = %q", req.Header.Get("Authorization"))
		}
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/calendar/v3/calendars/"+calendarID+"/events":
			if req.URL.Query().Get("singleEvents") != "true" {
				t.Fatalf("singleEvents = %q", req.URL.Query().Get("singleEvents"))
			}
			if req.URL.Query().Get("pageToken") == "" {
				other := original
				other.ID = "other"
				other.Start.DateTime = start.Add(24 * time.Hour).In(loc).Format(time.RFC3339)
				other.End.DateTime = end.Add(24 * time.Hour).In(loc).Format(time.RFC3339)
				body, _ := json.Marshal(hostedCalendarEventList{Items: []hostedCalendarEvent{other}, NextPageToken: "page-2"})
				return hostedDeliveryTestResponse(http.StatusOK, string(body)), nil
			}
			if req.URL.Query().Get("pageToken") != "page-2" {
				t.Fatalf("pageToken = %q", req.URL.Query().Get("pageToken"))
			}
			body, _ := json.Marshal(hostedCalendarEventList{Items: []hostedCalendarEvent{original}})
			return hostedDeliveryTestResponse(http.StatusOK, string(body)), nil
		case req.Method == http.MethodPatch && req.URL.Path == "/calendar/v3/calendars/"+calendarID+"/events/"+eventID:
			patched = true
			if req.Header.Get("If-Match") != original.ETag || req.URL.Query().Get("sendUpdates") != "none" {
				t.Fatalf("patch headers if-match=%q sendUpdates=%q", req.Header.Get("If-Match"), req.URL.Query().Get("sendUpdates"))
			}
			raw, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatal(err)
			}
			if len(body) != 2 || body["summary"] != updated.Summary || body["description"] != updated.Description {
				t.Fatalf("patch body = %v", body)
			}
			encoded, _ := json.Marshal(updated)
			return hostedDeliveryTestResponse(http.StatusOK, string(encoded)), nil
		case req.Method == http.MethodGet && req.URL.Path == "/calendar/v3/calendars/"+calendarID+"/events/"+eventID:
			readbacks++
			encoded, _ := json.Marshal(updated)
			return hostedDeliveryTestResponse(http.StatusOK, string(encoded)), nil
		default:
			t.Fatalf("unexpected calendar request %s %s", req.Method, req.URL.String())
			return nil, nil
		}
	})
	hostedDeliverySetHTTPClient(t, transport)
	settings := scheduleSettings{CalendarPosting: true, CalendarID: calendarID, CalendarSeriesID: seriesID, TitlePrefix: "Prefix"}
	target := M4NextContentTarget{
		SlotID: "slot-7", Number: 7, Start: start, Title: stringPtrForHostedTest("The Bell"),
		Teaser: stringPtrForHostedTest("Bring lanterns."),
	}
	if err := postCalendar(context.Background(), token, settings, target, 90, zone, "Campaign"); err != nil {
		t.Fatal(err)
	}
	if !patched || readbacks != 1 {
		t.Fatalf("patched=%v readbacks=%d", patched, readbacks)
	}
}

func TestPostCalendarRejectsAmbiguousInstanceWithoutPatch(t *testing.T) {
	const (
		calendarID = "calendar-1"
		seriesID   = "series-1"
		zone       = "UTC"
	)
	start := time.Date(2026, 1, 15, 19, 0, 0, 0, time.UTC)
	event := hostedCalendarEvent{
		ID: "one", Status: "confirmed", ETag: `"e"`, RecurringEventID: seriesID,
		Start: hostedCalendarTime{DateTime: start.Format(time.RFC3339), TimeZone: zone},
		End:   hostedCalendarTime{DateTime: start.Add(time.Hour).Format(time.RFC3339), TimeZone: zone},
	}
	second := event
	second.ID = "two"
	hostedDeliverySetHTTPClient(t, hostedDeliveryTestRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet {
			t.Fatalf("ambiguous target triggered %s", req.Method)
		}
		body, _ := json.Marshal(hostedCalendarEventList{Items: []hostedCalendarEvent{event, second}})
		return hostedDeliveryTestResponse(http.StatusOK, string(body)), nil
	}))
	settings := scheduleSettings{CalendarPosting: true, CalendarID: calendarID, CalendarSeriesID: seriesID}
	target := M4NextContentTarget{
		SlotID: "slot-1", Number: 1, Start: start,
		Title: stringPtrForHostedTest("Bell"), Teaser: stringPtrForHostedTest("Teaser"),
	}
	if err := postCalendar(context.Background(), "token", settings, target, 60, zone, "Campaign"); err == nil {
		t.Fatal("ambiguous calendar instance accepted")
	}
}

func TestQueueFoundryPostsUnprefixedLocalUpdateAndRequiresQueued(t *testing.T) {
	const token = "foundry-token"
	start := time.Date(2026, 1, 16, 1, 0, 0, 0, time.UTC)
	target := M4NextContentTarget{
		SlotID: "slot-7", Number: 7, Start: start,
		Title: stringPtrForHostedTest("The Bell"), Teaser: stringPtrForHostedTest("Bring lanterns."),
	}
	settings := scheduleSettings{
		FoundryPosting: true, FoundryWorld: "lantern-world", TitlePrefix: "Campaign",
	}
	var got map[string]string
	hostedDeliverySetHTTPClient(t, hostedDeliveryTestRoundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.String() != "https://foundry.example.invalid/update-session" ||
			req.Header.Get("Authorization") != "Bearer "+token {
			t.Fatalf("foundry request %s %s auth=%q", req.Method, req.URL.String(), req.Header.Get("Authorization"))
		}
		if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		return hostedDeliveryTestResponse(http.StatusOK, `{"success":true,"message":"Update queued for module pickup","world":"lantern-world","timestamp":"2026-01-15T19:00:00Z"}`), nil
	}))
	if err := queueFoundry(context.Background(), "https://foundry.example.invalid", token, settings, target, "America/Chicago"); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"world": "lantern-world", "title": "#7: The Bell", "teaser": "Bring lanterns.",
		"date": "2026-01-15", "time": "19:00",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("foundry body = %v, want %v", got, want)
	}

	hostedDeliverySetHTTPClient(t, hostedDeliveryTestRoundTrip(func(req *http.Request) (*http.Response, error) {
		return hostedDeliveryTestResponse(http.StatusOK, `{"success":true,"message":"Update queued for module pickup","world":"other-world","timestamp":"2026-01-15T19:00:00Z"}`), nil
	}))
	if err := queueFoundry(context.Background(), "https://foundry.example.invalid", token, settings, target, "America/Chicago"); err == nil {
		t.Fatal("mismatched foundry world accepted")
	}

	settings.FoundryWorld = "Lantern-World"
	hostedDeliverySetHTTPClient(t, hostedDeliveryTestRoundTrip(func(req *http.Request) (*http.Response, error) {
		return hostedDeliveryTestResponse(http.StatusOK, `{"success":true,"message":"Update queued for module pickup","world":"lantern-world","timestamp":"2026-01-15T19:00:00Z"}`), nil
	}))
	if err := queueFoundry(context.Background(), "https://foundry.example.invalid", token, settings, target, "America/Chicago"); err != nil {
		t.Fatalf("case-insensitive foundry world rejected: %v", err)
	}

	hostedDeliverySetHTTPClient(t, hostedDeliveryTestRoundTrip(func(req *http.Request) (*http.Response, error) {
		return hostedDeliveryTestResponse(http.StatusOK, `{"success":true,"queued":true,"applied":true,"world":"lantern-world"}`), nil
	}))
	if err := queueFoundry(context.Background(), "https://foundry.example.invalid", token, settings, target, "America/Chicago"); err == nil {
		t.Fatal("applied foundry response accepted")
	}

	hostedDeliverySetHTTPClient(t, hostedDeliveryTestRoundTrip(func(req *http.Request) (*http.Response, error) {
		return hostedDeliveryTestResponse(http.StatusOK, `{"success":true,"status":"queued","world":"lantern-world"}`), nil
	}))
	if err := queueFoundry(context.Background(), "https://foundry.example.invalid", token, settings, target, "America/Chicago"); err == nil {
		t.Fatal("unconfirmed foundry response accepted")
	}
}

func TestHostedDeliveryRejectsUnsafeBasesAndMissingTargets(t *testing.T) {
	settings := scheduleSettings{FoundryPosting: true, FoundryWorld: "world"}
	target := M4NextContentTarget{}
	if err := queueFoundry(context.Background(), "https://foundry.example.invalid", "token", settings, target, "UTC"); err == nil {
		t.Fatal("missing target accepted")
	}
	for _, base := range []string{
		"http://foundry.example.invalid",
		"https://user:pass@foundry.example.invalid",
		"https://foundry.example.invalid/browser",
		"https://foundry.example.invalid?x=1",
	} {
		if _, ok := hostedFoundryBase(base); ok {
			t.Fatalf("unsafe foundry base accepted: %q", base)
		}
	}
	calendarSettings := scheduleSettings{CalendarPosting: true, CalendarID: "cal", CalendarSeriesID: "series"}
	if err := postCalendar(context.Background(), "token", calendarSettings, target, 60, "UTC", "Campaign"); err == nil {
		t.Fatal("missing calendar target accepted")
	}
}
