// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gm-ledger/internal/editorial"
)

func TestHostedPublishConfigValidation(t *testing.T) {
	if err := (&HostedPublishConfig{}).Validate(); err == nil {
		t.Fatal("empty hosted publish config accepted")
	}
	if err := (&HostedPublishConfig{DiscordToken: "bot-token", CalendarToken: "bad token"}).Validate(); err == nil {
		t.Fatal("invalid calendar token accepted")
	}
	if err := (&HostedPublishConfig{DiscordToken: "bot-token", FoundryBase: "https://foundry.example.invalid"}).Validate(); err == nil {
		t.Fatal("partial foundry binding accepted")
	}
	if err := (&HostedPublishConfig{DiscordToken: "bot-token", FoundryBase: "http://foundry.example.invalid", FoundryToken: "foundry-token"}).Validate(); err == nil {
		t.Fatal("non-https foundry binding accepted")
	}
	if err := (&HostedPublishConfig{DiscordToken: "bot-token", CalendarToken: "calendar-token",
		FoundryBase: "https://foundry.example.invalid", FoundryToken: "foundry-token"}).Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestHostedPublishDisabledAndOperatorControl(t *testing.T) {
	operator := sessionInfo{mode: "normal", operator: true, liveGrant: true}
	rec := httptest.NewRecorder()
	App{}.requireHostedPublish(rec, operator)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "publish_disabled") ||
		!strings.Contains(rec.Body.String(), `"enabled":false`) {
		t.Fatalf("disabled response = %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	App{HostedPublish: &HostedPublishConfig{DiscordToken: "bot-token"}}.requireHostedPublish(rec, sessionInfo{mode: "normal"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-operator status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestMeCapabilitiesOperatorOnlyAndMatchHostedServices(t *testing.T) {
	op := sessionInfo{mode: "normal", operator: true, liveGrant: true}
	hosted := App{
		DiscordOAuth:  &DiscordOAuthConfig{ClientID: "id", ClientSecret: "secret"},
		Notify:        NotificationSender(func(context.Context, NotificationOutbound) (string, error) { return "", nil }),
		HostedPublish: &HostedPublishConfig{DiscordToken: "bot-token"},
	}
	view := meView(op)
	hosted.addMeView(view, op)
	if view["hosted"] != true || view["hostedNotifications"] != true || view["hostedPublishing"] != true {
		t.Fatalf("operator capabilities = %#v", view)
	}
	acting := sessionInfo{mode: "acting", liveGrant: true}
	actingView := meView(acting)
	hosted.addMeView(actingView, acting)
	if _, ok := actingView["hostedNotifications"]; ok {
		t.Fatalf("acting role received operator capability: %#v", actingView)
	}
	if _, ok := actingView["hostedPublishing"]; ok {
		t.Fatalf("acting role received operator capability: %#v", actingView)
	}
	off := App{DiscordOAuth: hosted.DiscordOAuth}
	offView := meView(op)
	off.addMeView(offView, op)
	if offView["hostedNotifications"] != false || offView["hostedPublishing"] != false {
		t.Fatalf("disabled capabilities = %#v", offView)
	}
	local := App{}
	localView := meView(op)
	local.addMeView(localView, op)
	if localView["hosted"] != false || localView["hostedNotifications"] != false || localView["hostedPublishing"] != false {
		t.Fatalf("local capabilities = %#v", localView)
	}
}

func TestHostedPublishProposalsRespectsGenerationAndLocks(t *testing.T) {
	edition := &editorial.Edition{Documents: []editorial.PreviewDocument{
		{Kind: "teaser", State: "accepted", Revision: 1, Draft: "  Next Title  \n\n  Next Teaser  "},
	}}
	settings := scheduleSettings{GenerateTeaser: true}
	title, teaser := hostedPublishProposals(settings, edition)
	if title == nil || *title != "Next Title" || teaser == nil || *teaser != "Next Teaser" {
		t.Fatalf("proposals = %v, %v", title, teaser)
	}
	settings.GenerateTeaser = false
	if title, teaser := hostedPublishProposals(settings, edition); title != nil || teaser != nil {
		t.Fatalf("gated generation proposed %v, %v", title, teaser)
	}
	held := &editorial.Edition{Documents: []editorial.PreviewDocument{
		{Kind: "teaser", State: "held", Revision: 1, Draft: "Next Title\n\nNext Teaser"},
	}}
	if title, teaser := hostedPublishProposals(settings, held); title != nil || teaser != nil {
		t.Fatalf("held teaser proposed %v, %v", title, teaser)
	}

	tt := time.Date(2026, 1, 15, 19, 0, 0, 0, time.UTC)
	number := 2
	slot := CalendarSlot{ID: "next", Date: "2026-01-15", Start: tt, Number: &number}
	row := m4NextContentRow{title: m4TestText("Manual title"), teaser: m4TestText("Old teaser"), titleManual: true}
	settings = scheduleSettings{UpdateNextTitle: true, UpdateNextTeaser: true, FixedTeaser: "Fixed teaser"}
	preview, err := m4ComposeNextPreview("campaign", 4, settings, "played", slot, true, row, title, teaser)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Title.Action != M4NextActionManual || preview.Teaser.Proposed == nil ||
		*preview.Teaser.Proposed != "Fixed teaser" {
		t.Fatalf("manual/fixed preview = %+v", preview)
	}
	settings.UpdateNextTeaser = false
	preview, err = m4ComposeNextPreview("campaign", 4, settings, "played", slot, true, row, title, teaser)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Teaser.Action != M4NextActionDisabled {
		t.Fatalf("disabled teaser action = %s", preview.Teaser.Action)
	}
}

func TestHostedPublishEffectActionsBoundAndStable(t *testing.T) {
	id, intentAction, receiptAction := hostedPublishEffectActions("campaign", "slot-1", "run-1", hostedPublishCalendar)
	if !ValidDigest(id) || len(intentAction) > 100 || len(receiptAction) > 100 ||
		!strings.HasPrefix(intentAction, "publish.intent.calendar.") ||
		!strings.HasPrefix(receiptAction, "publish.receipt.calendar.") {
		t.Fatalf("actions id=%q intent=%q receipt=%q", id, intentAction, receiptAction)
	}
	id2, intent2, receipt2 := hostedPublishEffectActions("campaign", "slot-1", "run-1", hostedPublishCalendar)
	if id != id2 || intentAction != intent2 || receiptAction != receipt2 {
		t.Fatal("effect actions not stable")
	}
	if other, _, _ := hostedPublishEffectActions("campaign", "slot-1", "run-1", hostedPublishFoundry); other == id {
		t.Fatal("effects share action digest")
	}
	if other, _, _ := hostedPublishEffectActions("campaign", "slot-1", "run-2", hostedPublishCalendar); other == id {
		t.Fatal("different runs share action digest")
	}
	if other, _, _ := hostedPublishEffectActions("campaign", "slot-2", "run-1", hostedPublishCalendar); other == id {
		t.Fatal("different played slots share action digest")
	}
	if other, _, _ := hostedPublishEffectActions("other", "slot-1", "run-1", hostedPublishCalendar); other == id {
		t.Fatal("different campaigns share action digest")
	}
	messageAction := hostedPublishMessageAction("123456789012345678")
	if len(messageAction) > 100 || messageAction != "publish.message.discord.123456789012345678" {
		t.Fatalf("message action = %q", messageAction)
	}
}

func TestHostedPublishExecuteUsesFakeFoundryTransportAndSkipsWaiting(t *testing.T) {
	foundryRequests := 0
	hostedDeliverySetHTTPClient(t, hostedDeliveryTestRoundTrip(func(req *http.Request) (*http.Response, error) {
		foundryRequests++
		if req.Method != http.MethodPost || req.URL.String() != "https://foundry.example.invalid/update-session" ||
			req.Header.Get("Authorization") != "Bearer foundry-token" {
			t.Fatalf("unexpected foundry request %s %s auth=%q", req.Method, req.URL, req.Header.Get("Authorization"))
		}
		return hostedDeliveryTestResponse(http.StatusOK, `{"success":true,"message":"Update queued for module pickup","world":"world"}`), nil
	}))
	settings := scheduleSettings{FoundryPosting: true, FoundryWorld: "world"}
	start := time.Date(2026, 1, 15, 19, 0, 0, 0, time.UTC)
	target := M4NextContentTarget{
		SlotID: "slot-2", Number: 2, Start: start,
		Title: stringPtrForHostedTest("Next"), Teaser: stringPtrForHostedTest("Teaser"),
	}
	summary := hostedPublishSummary{
		Enabled: true, CampaignID: "campaign", SlotID: "slot-1", RunID: "run-1", Revision: 3,
		IntentHash: strings.Repeat("a", 64),
		Destinations: []hostedPublishDestination{
			{Name: hostedPublishDiscord, Enabled: true},
			{Name: hostedPublishNext, Enabled: false, Reason: M4NextStateWaiting},
			{Name: hostedPublishCalendar, Enabled: false, Reason: "disabled"},
			{Name: hostedPublishFoundry, Enabled: true},
		},
	}
	var events []string
	effects := hostedPublishEffects{
		claim: func(_ context.Context, intentAction, _ string, _ int64) error {
			events = append(events, "claim:"+intentAction)
			return nil
		},
		receipt: func(_ context.Context, receiptAction, _ string) error {
			events = append(events, "receipt:"+receiptAction)
			return nil
		},
		discord: func(_ context.Context, key string) (string, error) {
			if !ValidDigest(key) {
				t.Fatalf("discord key = %q", key)
			}
			events = append(events, "discord")
			return "123456789012345678", nil
		},
		next: func(context.Context) (M4NextContentApplication, error) {
			t.Fatal("waiting next content effect executed")
			return M4NextContentApplication{}, nil
		},
		calendar: func(context.Context) error {
			t.Fatal("disabled calendar effect executed")
			return nil
		},
		foundry: func(ctx context.Context) error {
			events = append(events, "foundry")
			return queueFoundry(ctx, "https://foundry.example.invalid", "foundry-token", settings, target, "UTC")
		},
	}
	result, err := hostedPublishExecute(context.Background(), summary, false, effects)
	if err != nil {
		t.Fatal(err)
	}
	if foundryRequests != 1 || len(result.Effects) != 4 ||
		result.Effects[1].Status != "skipped" || result.Effects[1].Reason != M4NextStateWaiting ||
		result.Effects[3].Status != "queued" {
		t.Fatalf("requests=%d result=%+v", foundryRequests, result)
	}
	if len(events) < 4 || events[0] != "claim:"+mustPublishAction(t, summary, hostedPublishDiscord, "intent") ||
		events[1] != "discord" || events[2] != "receipt:"+mustPublishAction(t, summary, hostedPublishDiscord, "receipt") ||
		events[3] != "claim:"+mustPublishAction(t, summary, hostedPublishFoundry, "intent") {
		t.Fatalf("event order = %v", events)
	}
}

func TestHostedPublishBlocksNextAndExternalTeaserAfterNextStarted(t *testing.T) {
	playedStart := time.Date(2026, 1, 1, 19, 0, 0, 0, time.UTC)
	slot := func(id string, start time.Time, number int) CalendarSlot {
		return CalendarSlot{ID: id, Date: start.Format("2006-01-02"), Start: start, Number: &number}
	}
	nextStart := time.Date(2026, 1, 15, 19, 0, 0, 0, time.UTC)
	laterStart := nextStart.Add(7 * 24 * time.Hour)
	slots := []CalendarSlot{
		slot("played", playedStart, 1),
		slot("next", nextStart, 2),
		slot("later", laterStart, 3),
	}
	preview := M4NextContentPreview{
		CampaignID: "campaign", PlayedSlotID: "played", State: M4NextStateReady, Revision: 3,
		Target: &M4NextContentTarget{SlotID: "later", Number: 3, Start: laterStart},
		Title:  M4NextContentField{Action: M4NextActionUpdate, Proposed: m4TestText("Stale")},
		Teaser: M4NextContentField{Action: M4NextActionUpdate, Proposed: m4TestText("Stale teaser")},
	}
	blocked, err := hostedBlockStartedNextPreview(preview, slots, "played", playedStart, nextStart.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if blocked.State != M4NextStateWaiting || blocked.Target != nil ||
		blocked.Title.Action != M4NextActionWaiting || blocked.Teaser.Action != M4NextActionWaiting ||
		m4NextPreviewChanges(blocked) {
		t.Fatalf("started next preview not blocked = %+v", blocked)
	}
	future, err := hostedBlockStartedNextPreview(preview, slots, "played", playedStart, nextStart.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if future.State != M4NextStateReady || future.Target == nil || future.Target.SlotID != "later" {
		t.Fatalf("future next preview changed = %+v", future)
	}
}

func mustPublishAction(t *testing.T, summary hostedPublishSummary, effect, kind string) string {
	t.Helper()
	_, intent, receipt := hostedPublishEffectActions(summary.CampaignID, summary.SlotID, summary.RunID, effect)
	if kind == "intent" {
		return intent
	}
	return receipt
}

func TestHostedPublishExecuteCalendarFailureStopsFoundryButKeepsDiscord(t *testing.T) {
	summary := hostedPublishSummary{
		Enabled: true, CampaignID: "campaign", SlotID: "slot-1", RunID: "run-1", Revision: 4,
		IntentHash: strings.Repeat("c", 64),
		Destinations: []hostedPublishDestination{
			{Name: hostedPublishDiscord, Enabled: true},
			{Name: hostedPublishNext, Enabled: false, Reason: "unchanged"},
			{Name: hostedPublishCalendar, Enabled: true},
			{Name: hostedPublishFoundry, Enabled: true},
		},
	}
	discordDone, foundryCalled := false, false
	effects := hostedPublishEffects{
		claim:    func(context.Context, string, string, int64) error { return nil },
		receipt:  func(context.Context, string, string) error { return nil },
		discord:  func(context.Context, string) (string, error) { discordDone = true; return "123456789012345678", nil },
		calendar: func(context.Context) error { return errors.New("calendar failed") },
		foundry:  func(context.Context) error { foundryCalled = true; return nil },
	}
	_, err := hostedPublishExecute(context.Background(), summary, true, effects)
	var uncertain *hostedPublishUncertainError
	if !errors.As(err, &uncertain) || !discordDone || foundryCalled {
		t.Fatalf("err=%v discord=%v foundry=%v", err, discordDone, foundryCalled)
	}
}

func TestHostedPublishExecuteNoTransportAfterUncertainClaim(t *testing.T) {
	summary := hostedPublishSummary{
		Enabled: true, CampaignID: "campaign", SlotID: "slot-1", RunID: "run-1", Revision: 5,
		IntentHash:   strings.Repeat("d", 64),
		Destinations: []hostedPublishDestination{{Name: hostedPublishDiscord, Enabled: true}},
	}
	called := false
	effects := hostedPublishEffects{
		claim:   func(context.Context, string, string, int64) error { return scheduleConflict("publish_uncertain") },
		receipt: func(context.Context, string, string) error { t.Fatal("receipt after failed claim"); return nil },
		discord: func(context.Context, string) (string, error) { called = true; return "", nil },
	}
	_, err := hostedPublishExecute(context.Background(), summary, false, effects)
	var api *apiError
	if !errors.As(err, &api) || api.code != "publish_uncertain" || called {
		t.Fatalf("err=%v called=%v", err, called)
	}
}

func TestHostedPublishExecuteRecordsVerifiedDiscordMessageID(t *testing.T) {
	summary := hostedPublishSummary{
		Enabled: true, CampaignID: "campaign", SlotID: "slot-1", RunID: "run-1", Revision: 6,
		IntentHash:   strings.Repeat("e", 64),
		Destinations: []hostedPublishDestination{{Name: hostedPublishDiscord, Enabled: true}},
	}
	const messageID = "123456789012345678"
	var gotAction, gotMessageID string
	effects := hostedPublishEffects{
		claim: func(context.Context, string, string, int64) error { return nil },
		receipt: func(_ context.Context, receiptAction, messageID string) error {
			gotAction, gotMessageID = receiptAction, messageID
			return nil
		},
		discord: func(context.Context, string) (string, error) { return messageID, nil },
	}
	if _, err := hostedPublishExecute(context.Background(), summary, false, effects); err != nil {
		t.Fatal(err)
	}
	if gotMessageID != messageID || len(gotAction) > 100 || len(hostedPublishMessageAction(messageID)) > 100 {
		t.Fatalf("receipt action=%q messageID=%q", gotAction, gotMessageID)
	}
}

func TestHostedPublishExecuteAdvancesExpectedRevisionAfterNextContent(t *testing.T) {
	summary := hostedPublishSummary{
		Enabled: true, CampaignID: "campaign", SlotID: "slot-1", RunID: "run-1", Revision: 7,
		IntentHash: strings.Repeat("f", 64),
		Destinations: []hostedPublishDestination{
			{Name: hostedPublishNext, Enabled: true},
			{Name: hostedPublishCalendar, Enabled: true},
		},
	}
	var revisions []int64
	effects := hostedPublishEffects{
		claim: func(_ context.Context, _, _ string, revision int64) error {
			revisions = append(revisions, revision)
			return nil
		},
		receipt: func(context.Context, string, string) error { return nil },
		next: func(context.Context) (M4NextContentApplication, error) {
			return M4NextContentApplication{Outcome: "applied", Revision: 8}, nil
		},
		calendar: func(context.Context) error { return nil },
	}
	if _, err := hostedPublishExecute(context.Background(), summary, false, effects); err != nil {
		t.Fatal(err)
	}
	if len(revisions) != 2 || revisions[0] != 7 || revisions[1] != 8 {
		t.Fatalf("expected revisions = %v", revisions)
	}
}
