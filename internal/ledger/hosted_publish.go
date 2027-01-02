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

	"gm-ledger/internal/editorial"
)

const (
	hostedPublishDiscord  = "discord"
	hostedPublishNext     = "next"
	hostedPublishCalendar = "calendar"
	hostedPublishFoundry  = "foundry"
)

// HostedPublishConfig is installation-only credentials for explicit hosted
// publication. Tokens are never returned or persisted.
type HostedPublishConfig struct {
	DiscordToken  string
	CalendarToken string
	FoundryBase   string
	FoundryToken  string
}

func (c *HostedPublishConfig) Validate() error {
	if c == nil || !validDiscordBotToken(c.DiscordToken) {
		return errors.New("ledger: hosted publish Discord token is invalid")
	}
	if c.CalendarToken != "" && !hostedValidToken(c.CalendarToken, 4096) {
		return errors.New("ledger: hosted publish Calendar token is invalid")
	}
	if (c.FoundryBase == "") != (c.FoundryToken == "") {
		return errors.New("ledger: hosted publish Foundry base and token must be configured together")
	}
	if c.FoundryToken != "" {
		if _, ok := hostedFoundryBase(c.FoundryBase); !ok || !hostedValidToken(c.FoundryToken, 4096) {
			return errors.New("ledger: hosted publish Foundry binding is invalid")
		}
	}
	return nil
}

func (c *HostedPublishConfig) calendarReady() bool {
	return c != nil && c.CalendarToken != "" && hostedValidToken(c.CalendarToken, 4096)
}

func (c *HostedPublishConfig) foundryReady() bool {
	return c != nil && c.FoundryToken != "" && hostedValidToken(c.FoundryToken, 4096)
}

type hostedPublishFile struct {
	Kind        string `json:"kind"`
	Filename    string `json:"filename"`
	Destination string `json:"destination"`
}

type hostedPublishNextTarget struct {
	State           string  `json:"state"`
	SlotID          string  `json:"slotId,omitempty"`
	Number          int     `json:"number,omitempty"`
	Start           string  `json:"start,omitempty"`
	Timezone        string  `json:"timezone,omitempty"`
	DurationMinutes int     `json:"durationMinutes,omitempty"`
	Title           *string `json:"title"`
	Teaser          *string `json:"teaser"`
	TitleAction     string  `json:"titleAction"`
	TeaserAction    string  `json:"teaserAction"`
}

type hostedPublishDestination struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Reason  string `json:"reason,omitempty"`
}

type hostedPublishSummary struct {
	Enabled        bool                       `json:"enabled"`
	CampaignID     string                     `json:"campaignId"`
	SlotID         string                     `json:"slotId"`
	RunID          string                     `json:"runId"`
	Revision       int64                      `json:"revision"`
	NotesChannelID string                     `json:"notesChannelId"`
	FoundryWorld   string                     `json:"foundryWorld"`
	CalendarID     string                     `json:"calendarId"`
	Files          []hostedPublishFile        `json:"files"`
	NextTarget     hostedPublishNextTarget    `json:"nextTarget"`
	Destinations   []hostedPublishDestination `json:"destinations"`
	IntentHash     string                     `json:"intentHash"`
}

type hostedPublishPlan struct {
	Summary      hostedPublishSummary
	PDFs         map[string][]byte
	Next         M4NextContentPreview
	NextTarget   *M4NextContentTarget
	NextSlot     CalendarSlot
	Settings     scheduleSettings
	CampaignName string
	PlayedStart  time.Time
	DiscordTitle string
}

type hostedPublishEffectResult struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

type hostedPublishResult struct {
	Enabled    bool                        `json:"enabled"`
	IntentHash string                      `json:"intentHash"`
	Effects    []hostedPublishEffectResult `json:"effects"`
}

type hostedPublishUncertainError struct{ cause error }

func (e *hostedPublishUncertainError) Error() string { return "ledger: hosted publish uncertain" }
func (e *hostedPublishUncertainError) Unwrap() error { return e.cause }

func hostedPublishDestinationReason(enabled bool, reason string) string {
	if enabled {
		return ""
	}
	return reason
}

func editorialTeaserDocument(edition *editorial.Edition) (editorial.PreviewDocument, bool) {
	if edition == nil {
		return editorial.PreviewDocument{}, false
	}
	for _, doc := range edition.Documents {
		if doc.Kind == "teaser" && (doc.State == "accepted" || doc.State == "accepted with warnings") {
			return doc, true
		}
	}
	return editorial.PreviewDocument{}, false
}

func hostedPublishProposals(settings scheduleSettings, edition *editorial.Edition) (*string, *string) {
	if !settings.GenerateTeaser {
		return nil, nil
	}
	doc, ok := editorialTeaserDocument(edition)
	if !ok {
		return nil, nil
	}
	title, teaser, ok := strings.Cut(strings.TrimSpace(doc.Draft), "\n\n")
	title, teaser = strings.TrimSpace(title), strings.TrimSpace(teaser)
	if !ok || title == "" || teaser == "" || strings.ContainsAny(title, "\r\n\x00") {
		return nil, nil
	}
	return &title, &teaser
}

func (a App) buildHostedPublishPlan(requestCtx context.Context, campaignID, slotID string, edition *editorial.Edition, actor sessionInfo, cfg *HostedPublishConfig) (*hostedPublishPlan, error) {
	if edition == nil || a.Store == nil || a.Store.DB == nil || len(a.workerFolderIDs()) == 0 {
		return nil, previewUnavailable()
	}
	ctx, cancel := context.WithTimeout(requestCtx, operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	campaign, err := loadScheduleCampaign(ctx, tx, campaignID, false)
	if err != nil {
		return nil, err
	}
	if campaign.Status != "active" {
		return nil, editorialUnavailable()
	}
	runID, mode, err := loadEditorialPreviewRun(ctx, tx, campaignID, slotID, actor, a.Store.Environment, a.workerFolderIDs(), "")
	if err != nil {
		return nil, err
	}
	if mode != "model" {
		return nil, previewUnavailable()
	}
	var managed bool
	if err := tx.QueryRowContext(ctx, `
		select coalesce(input ? 'recording', false)
		from editorial_run where campaign_id = $1 and slot_id = $2`,
		campaignID, slotID).Scan(&managed); err != nil {
		return nil, err
	}
	if !managed {
		return nil, previewUnavailable()
	}
	var number, duration int
	var playedStart time.Time
	var zone string
	err = tx.QueryRowContext(ctx, `
		select number, start_at, duration_minutes, timezone
		from slot
		where campaign_id = $1 and id = $2
			and number is not null and not skipped and not cancelled
			and start_at + duration_minutes * interval '1 minute' < clock_timestamp()`,
		campaignID, slotID).Scan(&number, &playedStart, &duration, &zone)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, editorialUnavailable()
	}
	if err != nil {
		return nil, err
	}
	var slotTitle sql.NullString
	err = tx.QueryRowContext(ctx, `select title from content where campaign_id = $1 and number = $2`, campaignID, number).Scan(&slotTitle)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	meta := editorialPDFMeta{
		campaignName: campaign.Name,
		slotNumber:   sql.NullInt64{Int64: int64(number), Valid: true},
		slotTitle:    slotTitle,
	}
	settings, err := loadScheduleSettings(ctx, tx, campaignID)
	if err != nil {
		return nil, err
	}
	kinds := []string{"full", "dramatic", "snarky", "limerick", "campaign so far"}
	pdfs := make(map[string][]byte, len(kinds))
	files := make([]hostedPublishFile, 0, len(kinds))
	pdfDigests := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		doc, ok := editorialPDFDocument(edition, kind)
		if !ok {
			return nil, editorialUnavailable()
		}
		data, filename, err := renderEditorialPlayerPDF(doc, meta)
		if err != nil {
			return nil, err
		}
		if _, duplicate := pdfs[filename]; duplicate {
			return nil, editorialUnavailable()
		}
		pdfs[filename] = data
		files = append(files, hostedPublishFile{Kind: kind, Filename: filename, Destination: hostedPublishDiscord})
		pdfDigests = append(pdfDigests, digest(string(data)))
	}
	titleProposal, teaserProposal := hostedPublishProposals(settings, edition)
	now := time.Now().UTC()
	next, err := M4PreviewNextContent(ctx, tx, M4NextContentRequest{
		CampaignID: campaignID, PlayedSlotID: slotID,
		Title: titleProposal, Teaser: teaserProposal, Now: now,
	})
	if err != nil {
		return nil, err
	}
	if next.Revision != campaign.Revision {
		return nil, scheduleConflict("stale_revision")
	}
	slots, err := listCalendarSlots(ctx, tx, campaignID)
	if err != nil {
		return nil, err
	}
	next, err = hostedBlockStartedNextPreview(next, slots, slotID, playedStart, now)
	if err != nil {
		return nil, err
	}
	nextSlot := CalendarSlot{}
	var target *M4NextContentTarget
	if next.State == M4NextStateReady && next.Target != nil {
		nextSlot.ID = next.Target.SlotID
		nextSlot.Start = next.Target.Start
		nextSlot.Number = &next.Target.Number
		if err := tx.QueryRowContext(ctx, `
			select timezone, duration_minutes from slot
			where campaign_id = $1 and id = $2`,
			campaignID, nextSlot.ID).Scan(&nextSlot.Timezone, &nextSlot.Duration); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, editorialUnavailable()
			}
			return nil, err
		}
		target = m4NextExpectedAfter(next)
	}
	nextTarget := m4CloneTarget(target)
	if target != nil && (settings.CalendarPosting || settings.FoundryPosting) {
		if next.Title.Action == M4NextActionDisabled && !next.Title.Manual && next.Title.Proposed != nil {
			target.Title = m4CloneText(next.Title.Proposed)
		}
		if next.Teaser.Action == M4NextActionDisabled && !next.Teaser.Manual && next.Teaser.Proposed != nil {
			target.Teaser = m4CloneText(next.Teaser.Proposed)
		}
	}

	discordEnabled := settings.NotesDelivery
	if discordEnabled {
		if !validDiscordBotToken(cfg.DiscordToken) || settings.GuildID == "" ||
			!validScheduleDiscordRoute(settings.GuildID) || settings.NotesChannelID == "" ||
			!validScheduleDiscordRoute(settings.NotesChannelID) {
			return nil, previewUnavailable()
		}
	}
	discordTitle := ""
	if discordEnabled {
		var ok bool
		discordTitle, ok = hostedDisplayTitle("", "", number, editorialPDFTitle(meta))
		if !ok || !m4EffectValidText(discordTitle, 240, false) {
			return nil, previewUnavailable()
		}
	}
	nextEnabled := m4NextPreviewChanges(next)
	nextReason := ""
	if next.State == M4NextStateWaiting {
		nextReason = M4NextStateWaiting
	} else if !nextEnabled {
		nextReason = m4NextSkipReason(next)
	}
	targetOK := false
	if target != nil && nextSlot.ID != "" && nextSlot.Timezone != "" && nextSlot.Duration > 0 {
		if _, _, ok := hostedValidateTarget(*target); ok {
			if _, err := loadZone(nextSlot.Timezone); err == nil {
				targetOK = true
			}
		}
	}
	calendarConfigured := cfg.calendarReady() &&
		hostedValidOpaqueID(settings.CalendarID, scheduleCalendarIDMax) &&
		hostedValidOpaqueID(settings.CalendarSeriesID, scheduleCalendarIDMax)
	calendarEnabled := false
	calendarReason := ""
	switch {
	case !settings.CalendarPosting:
		calendarReason = "disabled"
	case !calendarConfigured:
		calendarReason = "not_configured"
	case next.State != M4NextStateReady:
		calendarReason = M4NextStateWaiting
	case !targetOK:
		calendarReason = "unavailable"
	default:
		calendarEnabled = true
	}
	foundryWorld, worldOK := boundedScheduleText(settings.FoundryWorld, scheduleFoundryWorldMax, true)
	foundryConfigured := cfg.foundryReady() && worldOK && !hasScheduleControl(foundryWorld) && cfg.Validate() == nil
	foundryEnabled := false
	foundryReason := ""
	switch {
	case !settings.FoundryPosting:
		foundryReason = "disabled"
	case !foundryConfigured:
		foundryReason = "not_configured"
	case next.State != M4NextStateReady:
		foundryReason = M4NextStateWaiting
	case !targetOK:
		foundryReason = "unavailable"
	case settings.CalendarPosting && !calendarEnabled:
		foundryReason = "calendar_required"
	default:
		foundryEnabled = true
	}
	destinations := []hostedPublishDestination{
		{Name: hostedPublishDiscord, Enabled: discordEnabled, Reason: hostedPublishDestinationReason(discordEnabled, "disabled")},
		{Name: hostedPublishNext, Enabled: nextEnabled, Reason: nextReason},
		{Name: hostedPublishCalendar, Enabled: calendarEnabled, Reason: calendarReason},
		{Name: hostedPublishFoundry, Enabled: foundryEnabled, Reason: foundryReason},
	}
	if !calendarEnabled && !foundryEnabled {
		target = nextTarget
	}
	nextSummary := hostedPublishNextTarget{
		State: next.State, TitleAction: next.Title.Action, TeaserAction: next.Teaser.Action,
	}
	if target != nil {
		nextSummary.Title = m4CloneText(target.Title)
		nextSummary.Teaser = m4CloneText(target.Teaser)
	}
	if next.Target != nil {
		nextSummary.SlotID = next.Target.SlotID
		nextSummary.Number = next.Target.Number
		nextSummary.Start = next.Target.Start.UTC().Format(time.RFC3339)
		nextSummary.Timezone = nextSlot.Timezone
		nextSummary.DurationMinutes = nextSlot.Duration
	}
	summary := hostedPublishSummary{
		Enabled: true, CampaignID: campaignID, SlotID: slotID, RunID: runID,
		Revision: campaign.Revision, NotesChannelID: settings.NotesChannelID,
		FoundryWorld: foundryWorld, CalendarID: settings.CalendarID,
		Files: files, NextTarget: nextSummary, Destinations: destinations,
	}
	editionJSON, err := json.Marshal(edition)
	if err != nil {
		return nil, editorialUnavailable()
	}
	manifest := struct {
		CampaignID    string                     `json:"campaignId"`
		SlotID        string                     `json:"slotId"`
		RunID         string                     `json:"runId"`
		Revision      int64                      `json:"revision"`
		EditionHash   string                     `json:"editionHash"`
		Files         []hostedPublishFile        `json:"files"`
		PDFDigests    []string                   `json:"pdfDigests"`
		Next          M4NextContentPreview       `json:"next"`
		NextTarget    hostedPublishNextTarget    `json:"nextTarget"`
		Destinations  []hostedPublishDestination `json:"destinations"`
		Settings      scheduleSettings           `json:"settings"`
		CalendarToken bool                       `json:"calendarToken"`
		FoundryToken  bool                       `json:"foundryToken"`
	}{
		CampaignID: campaignID, SlotID: slotID, RunID: runID, Revision: campaign.Revision,
		EditionHash: digest(string(editionJSON)), Files: files, PDFDigests: pdfDigests,
		Next: next, NextTarget: nextSummary, Destinations: destinations, Settings: settings,
		CalendarToken: cfg.calendarReady(), FoundryToken: cfg.foundryReady(),
	}
	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return nil, editorialUnavailable()
	}
	summary.IntentHash = digest(string(manifestJSON))
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &hostedPublishPlan{
		Summary: summary, PDFs: pdfs, Next: next, NextTarget: target, NextSlot: nextSlot,
		Settings: settings, CampaignName: campaign.Name, PlayedStart: playedStart.UTC(),
		DiscordTitle: discordTitle,
	}, nil
}

func hostedBlockStartedNextPreview(next M4NextContentPreview, slots []CalendarSlot, playedSlotID string, playedStart, now time.Time) (M4NextContentPreview, error) {
	immediate, found, err := m4SelectNextContentSlot(slots, playedSlotID, playedStart)
	if err != nil {
		return M4NextContentPreview{}, err
	}
	if !found || immediate.Start.After(now) {
		return next, nil
	}
	return M4NextContentPreview{
		CampaignID:   next.CampaignID,
		PlayedSlotID: next.PlayedSlotID,
		State:        M4NextStateWaiting,
		Revision:     next.Revision,
		Title:        M4NextContentField{Action: M4NextActionWaiting, Proposed: m4CloneText(next.Title.Proposed)},
		Teaser:       M4NextContentField{Action: M4NextActionWaiting, Proposed: m4CloneText(next.Teaser.Proposed)},
	}, nil
}

func hostedPublishEffectActions(campaignID, slotID, runID, effect string) (string, string, string) {
	effectDigest := digest("publish\n" + campaignID + "\n" + slotID + "\n" + runID + "\n" + effect)
	return effectDigest, "publish.intent." + effect + "." + effectDigest,
		"publish.receipt." + effect + "." + effectDigest
}

func hostedPublishMessageAction(messageID string) string {
	return "publish.message.discord." + messageID
}

func hostedPublishCheckEffect(ctx context.Context, tx *sql.Tx, campaignID, intentAction, receiptAction string) error {
	var intent, receipt bool
	if err := tx.QueryRowContext(ctx, `
		select
			exists (select 1 from audit where campaign_id = $1 and action = $2),
			exists (select 1 from audit where campaign_id = $1 and action = $3)`,
		campaignID, intentAction, receiptAction).Scan(&intent, &receipt); err != nil {
		return err
	}
	if receipt {
		return scheduleConflict("publish_replay")
	}
	if intent {
		return scheduleConflict("publish_uncertain")
	}
	return nil
}

func (a App) claimPublishEffect(ctx context.Context, campaignID string, actor sessionInfo, intentAction, receiptAction string, expectedRevision int64) error {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	current, err := lockScheduleCampaign(ctx, tx, campaignID, actor, scheduleModeWrite)
	if err != nil {
		return err
	}
	if !editorialOperator(actor) {
		return scheduleForbidden()
	}
	var liveGrant bool
	if err := tx.QueryRowContext(ctx, `
		select exists (select 1 from operator_grant where account_id = $1)`,
		actor.real).Scan(&liveGrant); err != nil {
		return err
	}
	if !liveGrant {
		return scheduleForbidden()
	}
	if current.Status != "active" {
		return editorialUnavailable()
	}
	if current.Revision != expectedRevision {
		return scheduleConflict("stale_revision")
	}
	if err := hostedPublishCheckEffect(ctx, tx, campaignID, intentAction, receiptAction); err != nil {
		return err
	}
	if err := recordScheduleAudit(ctx, tx, campaignID, actor, intentAction); err != nil {
		return err
	}
	return tx.Commit()
}

func (a App) recordPublishReceipt(ctx context.Context, campaignID string, actor sessionInfo, receiptAction, messageID string) error {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := lockScheduleCampaign(ctx, tx, campaignID, actor, scheduleModeWrite); err != nil {
		return err
	}
	if err := recordScheduleAudit(ctx, tx, campaignID, actor, receiptAction); err != nil {
		return err
	}
	if messageID != "" {
		messageAction := hostedPublishMessageAction(messageID)
		if !m4EffectValidText(messageAction, 100, false) {
			return errors.New("ledger: hosted publish message audit invalid")
		}
		if err := recordScheduleAudit(ctx, tx, campaignID, actor, messageAction); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (a App) applyHostedNextContent(ctx context.Context, plan *hostedPublishPlan, actor sessionInfo) (M4NextContentApplication, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return M4NextContentApplication{}, err
	}
	defer func() { _ = tx.Rollback() }()
	current, err := lockScheduleCampaign(ctx, tx, plan.Summary.CampaignID, actor, scheduleModeWrite)
	if err != nil {
		return M4NextContentApplication{}, err
	}
	if !editorialOperator(actor) {
		return M4NextContentApplication{}, scheduleForbidden()
	}
	var liveGrant bool
	if err := tx.QueryRowContext(ctx, `
		select exists (select 1 from operator_grant where account_id = $1)`,
		actor.real).Scan(&liveGrant); err != nil {
		return M4NextContentApplication{}, err
	}
	if !liveGrant {
		return M4NextContentApplication{}, scheduleForbidden()
	}
	if current.Status != "active" {
		return M4NextContentApplication{}, editorialUnavailable()
	}
	if current.Revision != plan.Summary.Revision {
		return M4NextContentApplication{}, scheduleConflict("stale_revision")
	}
	application, err := M4ApplyNextContent(ctx, tx, plan.Next, time.Now().UTC())
	if err != nil {
		return M4NextContentApplication{}, err
	}
	if err := tx.Commit(); err != nil {
		return M4NextContentApplication{}, err
	}
	return application, nil
}

type hostedPublishEffects struct {
	claim    func(context.Context, string, string, int64) error
	receipt  func(context.Context, string, string) error
	discord  func(context.Context, string) (string, error)
	next     func(context.Context) (M4NextContentApplication, error)
	calendar func(context.Context) error
	foundry  func(context.Context) error
}

func hostedPublishExecute(ctx context.Context, summary hostedPublishSummary, calendarPosting bool, effects hostedPublishEffects) (hostedPublishResult, error) {
	result := hostedPublishResult{
		Enabled: true, IntentHash: summary.IntentHash,
		Effects: make([]hostedPublishEffectResult, 0, len(summary.Destinations)),
	}
	destinations := make(map[string]hostedPublishDestination, len(summary.Destinations))
	for _, destination := range summary.Destinations {
		destinations[destination.Name] = destination
	}
	expectedRevision := summary.Revision
	runExternal := func(name string, call func(string) (string, error)) error {
		effectID, intentAction, receiptAction := hostedPublishEffectActions(summary.CampaignID, summary.SlotID, summary.RunID, name)
		if err := effects.claim(ctx, intentAction, receiptAction, expectedRevision); err != nil {
			return err
		}
		detail, err := call(effectID)
		if err != nil {
			return &hostedPublishUncertainError{cause: err}
		}
		if err := effects.receipt(ctx, receiptAction, detail); err != nil {
			return &hostedPublishUncertainError{cause: err}
		}
		return nil
	}
	calendarVerified := false
	for _, name := range []string{hostedPublishDiscord, hostedPublishNext, hostedPublishCalendar, hostedPublishFoundry} {
		destination, ok := destinations[name]
		if !ok || !destination.Enabled {
			result.Effects = append(result.Effects, hostedPublishEffectResult{Name: name, Status: "skipped", Reason: destination.Reason})
			continue
		}
		if name == hostedPublishFoundry && calendarPosting && !calendarVerified {
			result.Effects = append(result.Effects, hostedPublishEffectResult{Name: name, Status: "skipped", Reason: "calendar_required"})
			continue
		}
		if name == hostedPublishNext {
			_, intentAction, receiptAction := hostedPublishEffectActions(summary.CampaignID, summary.SlotID, summary.RunID, name)
			if err := effects.claim(ctx, intentAction, receiptAction, expectedRevision); err != nil {
				return result, err
			}
			application, err := effects.next(ctx)
			if err != nil {
				return result, err
			}
			expectedRevision = application.Revision
			if err := effects.receipt(ctx, receiptAction, ""); err != nil {
				return result, &hostedPublishUncertainError{cause: err}
			}
			status := application.Outcome
			if status == "" {
				status = "applied"
			}
			result.Effects = append(result.Effects, hostedPublishEffectResult{Name: name, Status: status, Reason: application.Reason})
			continue
		}
		var err error
		switch name {
		case hostedPublishDiscord:
			err = runExternal(name, func(effectID string) (string, error) { return effects.discord(ctx, effectID) })
		case hostedPublishCalendar:
			err = runExternal(name, func(string) (string, error) { return "", effects.calendar(ctx) })
			if err == nil {
				calendarVerified = true
			}
		case hostedPublishFoundry:
			err = runExternal(name, func(string) (string, error) { return "", effects.foundry(ctx) })
		}
		if err != nil {
			return result, err
		}
		status := "delivered"
		if name == hostedPublishFoundry {
			status = "queued"
		}
		result.Effects = append(result.Effects, hostedPublishEffectResult{Name: name, Status: status})
	}
	return result, nil
}

func (a App) executeHostedPublish(ctx context.Context, plan *hostedPublishPlan, actor sessionInfo, cfg *HostedPublishConfig) (hostedPublishResult, error) {
	target := plan.NextTarget
	return hostedPublishExecute(ctx, plan.Summary, plan.Settings.CalendarPosting, hostedPublishEffects{
		claim: func(ctx context.Context, intentAction, receiptAction string, expectedRevision int64) error {
			return a.claimPublishEffect(ctx, plan.Summary.CampaignID, actor, intentAction, receiptAction, expectedRevision)
		},
		receipt: func(ctx context.Context, receiptAction, messageID string) error {
			return a.recordPublishReceipt(ctx, plan.Summary.CampaignID, actor, receiptAction, messageID)
		},
		discord: func(ctx context.Context, effectID string) (string, error) {
			return deliverRecap(ctx, cfg.DiscordToken, plan.Settings, effectID, plan.DiscordTitle, plan.PlayedStart, plan.PDFs)
		},
		next: func(ctx context.Context) (M4NextContentApplication, error) {
			return a.applyHostedNextContent(ctx, plan, actor)
		},
		calendar: func(ctx context.Context) error {
			if target == nil {
				return errors.New("ledger: hosted calendar target missing")
			}
			return postCalendar(ctx, cfg.CalendarToken, plan.Settings, *target, plan.NextSlot.Duration, plan.NextSlot.Timezone, plan.CampaignName)
		},
		foundry: func(ctx context.Context) error {
			if target == nil {
				return errors.New("ledger: hosted foundry target missing")
			}
			return queueFoundry(ctx, cfg.FoundryBase, cfg.FoundryToken, plan.Settings, *target, plan.NextSlot.Timezone)
		},
	})
}

func (a App) mountHostedPublish(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/campaigns/{id}/slots/{slot}/publish/preview", a.previewHostedPublish)
	mux.HandleFunc("POST /api/campaigns/{id}/slots/{slot}/publish/confirm", a.confirmHostedPublish)
}

func (a App) requireHostedPublish(w http.ResponseWriter, actor sessionInfo) (*HostedPublishConfig, bool) {
	if a.HostedPublish == nil {
		send(w, http.StatusServiceUnavailable, map[string]any{"error": "publish_disabled", "enabled": false})
		return nil, false
	}
	if !editorialOperator(actor) {
		failSchedule(w, scheduleForbidden())
		return nil, false
	}
	return a.HostedPublish, true
}

func (a App) previewHostedPublish(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	cfg, ok := a.requireHostedPublish(w, actor)
	if !ok {
		return
	}
	if !requireEmptyBody(w, r) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	edition, ok := a.fetchEditorialPreview(w, r, r.PathValue("id"), r.PathValue("slot"), actor)
	if !ok {
		return
	}
	plan, err := a.buildHostedPublishPlan(r.Context(), r.PathValue("id"), r.PathValue("slot"), edition, actor, cfg)
	if err != nil {
		failSchedule(w, err)
		return
	}
	send(w, http.StatusOK, plan.Summary)
}

func (a App) confirmHostedPublish(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	cfg, ok := a.requireHostedPublish(w, actor)
	if !ok {
		return
	}
	var in struct {
		IntentHash string `json:"intentHash"`
	}
	if err := readJSON(w, r, &in); err != nil || !ValidDigest(in.IntentHash) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	edition, ok := a.fetchEditorialPreview(w, r, r.PathValue("id"), r.PathValue("slot"), actor)
	if !ok {
		return
	}
	plan, err := a.buildHostedPublishPlan(r.Context(), r.PathValue("id"), r.PathValue("slot"), edition, actor, cfg)
	if err != nil {
		failSchedule(w, err)
		return
	}
	if plan.Summary.IntentHash != in.IntentHash {
		fail(w, http.StatusConflict, "stale_preview")
		return
	}
	result, err := a.executeHostedPublish(r.Context(), plan, actor, cfg)
	if err != nil {
		var uncertain *hostedPublishUncertainError
		if errors.As(err, &uncertain) {
			fail(w, http.StatusBadGateway, "publish_uncertain")
			return
		}
		failSchedule(w, err)
		return
	}
	send(w, http.StatusOK, result)
}
