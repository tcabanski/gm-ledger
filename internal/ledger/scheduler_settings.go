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
	"unicode"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	scheduleTitlePrefixMax    = 200
	scheduleFixedTeaserMax    = 10000
	scheduleDocumentFolderMax = 120
	scheduleFoundryWorldMax   = 200
	scheduleCalendarIDMax     = 256
	scheduleSettingsLockKey   = int64(0x676d5f7365747469)
)

type scheduleSettings struct {
	Mode                string `json:"mode"`
	UpdateNextTitle     bool   `json:"updateNextTitle"`
	UpdateNextTeaser    bool   `json:"updateNextTeaser"`
	GenerateTeaser      bool   `json:"generateTeaser"`
	CalendarPosting     bool   `json:"calendarPosting"`
	CalendarID          string `json:"calendarId"`
	CalendarSeriesID    string `json:"calendarSeriesId"`
	AutoPublish         bool   `json:"autoPublish"`
	FoundryPosting      bool   `json:"foundryPosting"`
	PrepDelivery        bool   `json:"prepDelivery"`
	NotesDelivery       bool   `json:"notesDelivery"`
	TitlePrefix         string `json:"titlePrefix"`
	FixedTeaser         string `json:"fixedTeaser"`
	DocumentFolder      string `json:"documentFolder"`
	FoundryWorld        string `json:"foundryWorld"`
	GuildID             string `json:"guildId"`
	SchedulingChannelID string `json:"schedulingChannelId"`
	NotesChannelID      string `json:"notesChannelId"`
	RecordingChannelID  string `json:"recordingChannelId"`
}

type scheduleSettingsView struct {
	scheduleSettings
	Revision int64 `json:"revision"`
}

type scheduleSettingValue[T any] struct {
	set   bool
	value T
}

func (v *scheduleSettingValue[T]) UnmarshalJSON(data []byte) error {
	if strings.TrimSpace(string(data)) == "null" {
		return errors.New("ledger: setting must not be null")
	}
	if err := json.Unmarshal(data, &v.value); err != nil {
		return err
	}
	v.set = true
	return nil
}

type scheduleSettingsPatch struct {
	Mode                scheduleSettingValue[string] `json:"mode"`
	UpdateNextTitle     scheduleSettingValue[bool]   `json:"updateNextTitle"`
	UpdateNextTeaser    scheduleSettingValue[bool]   `json:"updateNextTeaser"`
	GenerateTeaser      scheduleSettingValue[bool]   `json:"generateTeaser"`
	CalendarPosting     scheduleSettingValue[bool]   `json:"calendarPosting"`
	CalendarID          scheduleSettingValue[string] `json:"calendarId"`
	CalendarSeriesID    scheduleSettingValue[string] `json:"calendarSeriesId"`
	AutoPublish         scheduleSettingValue[bool]   `json:"autoPublish"`
	FoundryPosting      scheduleSettingValue[bool]   `json:"foundryPosting"`
	PrepDelivery        scheduleSettingValue[bool]   `json:"prepDelivery"`
	NotesDelivery       scheduleSettingValue[bool]   `json:"notesDelivery"`
	TitlePrefix         scheduleSettingValue[string] `json:"titlePrefix"`
	FixedTeaser         scheduleSettingValue[string] `json:"fixedTeaser"`
	DocumentFolder      scheduleSettingValue[string] `json:"documentFolder"`
	FoundryWorld        scheduleSettingValue[string] `json:"foundryWorld"`
	GuildID             scheduleSettingValue[string] `json:"guildId"`
	SchedulingChannelID scheduleSettingValue[string] `json:"schedulingChannelId"`
	NotesChannelID      scheduleSettingValue[string] `json:"notesChannelId"`
	RecordingChannelID  scheduleSettingValue[string] `json:"recordingChannelId"`
}

func applyScheduleSettingsPatch(next *scheduleSettings, in scheduleSettingsPatch) {
	if in.Mode.set {
		next.Mode = in.Mode.value
	}
	if in.UpdateNextTitle.set {
		next.UpdateNextTitle = in.UpdateNextTitle.value
	}
	if in.UpdateNextTeaser.set {
		next.UpdateNextTeaser = in.UpdateNextTeaser.value
	}
	if in.GenerateTeaser.set {
		next.GenerateTeaser = in.GenerateTeaser.value
	}
	if in.CalendarPosting.set {
		next.CalendarPosting = in.CalendarPosting.value
	}
	if in.CalendarID.set {
		next.CalendarID = in.CalendarID.value
	}
	if in.CalendarSeriesID.set {
		next.CalendarSeriesID = in.CalendarSeriesID.value
	}
	if in.AutoPublish.set {
		next.AutoPublish = in.AutoPublish.value
	}
	if in.FoundryPosting.set {
		next.FoundryPosting = in.FoundryPosting.value
	}
	if in.PrepDelivery.set {
		next.PrepDelivery = in.PrepDelivery.value
	}
	if in.NotesDelivery.set {
		next.NotesDelivery = in.NotesDelivery.value
	}
	if in.TitlePrefix.set {
		next.TitlePrefix = in.TitlePrefix.value
	}
	if in.FixedTeaser.set {
		next.FixedTeaser = in.FixedTeaser.value
	}
	if in.DocumentFolder.set {
		next.DocumentFolder = in.DocumentFolder.value
	}
	if in.FoundryWorld.set {
		next.FoundryWorld = in.FoundryWorld.value
	}
	if in.GuildID.set {
		next.GuildID = in.GuildID.value
	}
	if in.SchedulingChannelID.set {
		next.SchedulingChannelID = in.SchedulingChannelID.value
	}
	if in.NotesChannelID.set {
		next.NotesChannelID = in.NotesChannelID.value
	}
	if in.RecordingChannelID.set {
		next.RecordingChannelID = in.RecordingChannelID.value
	}
}

func loadScheduleSettingsDocument(ctx context.Context, tx *sql.Tx, campaignID string) (scheduleSettings, map[string]json.RawMessage, error) {
	var raw string
	err := tx.QueryRowContext(ctx, `
		select settings::text
		from campaign
		where id = $1`, campaignID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return scheduleSettings{}, nil, &apiError{status: http.StatusNotFound, code: "not_found"}
	}
	if err != nil {
		return scheduleSettings{}, nil, err
	}
	settings := scheduleSettings{Mode: "off"}
	document := map[string]json.RawMessage{}
	if trimmed := strings.TrimSpace(raw); trimmed != "" && trimmed != "null" {
		if err := json.Unmarshal([]byte(trimmed), &settings); err != nil {
			return scheduleSettings{}, nil, err
		}
		if err := json.Unmarshal([]byte(trimmed), &document); err != nil {
			return scheduleSettings{}, nil, err
		}
	}
	if settings.Mode == "" {
		settings.Mode = "off"
	}
	if _, ok := document["generateTeaser"]; !ok {
		settings.GenerateTeaser = true
	}
	return settings, document, nil
}

func loadScheduleSettings(ctx context.Context, tx *sql.Tx, campaignID string) (scheduleSettings, error) {
	settings, _, err := loadScheduleSettingsDocument(ctx, tx, campaignID)
	return settings, err
}

func hasScheduleControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func validScheduleDocumentFolder(value string) bool {
	if value == "" {
		return true
	}
	if len([]rune(value)) > scheduleDocumentFolderMax ||
		value != strings.TrimSpace(value) ||
		strings.HasPrefix(value, ".") ||
		strings.ContainsAny(value, "/\\") ||
		hasScheduleControl(value) {
		return false
	}
	return true
}

func validScheduleDiscordRoute(value string) bool {
	if value == "" {
		return true
	}
	if len(value) < 17 || len(value) > 20 {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

func validateScheduleSettings(settings *scheduleSettings) error {
	switch settings.Mode {
	case "off", "full", "recording-cleanup-only":
	default:
		return invalidInput()
	}

	titlePrefix, ok := boundedScheduleText(settings.TitlePrefix, scheduleTitlePrefixMax, false)
	if !ok {
		return invalidInput()
	}
	settings.TitlePrefix = titlePrefix

	fixedTeaser, ok := boundedScheduleText(settings.FixedTeaser, scheduleFixedTeaserMax, false)
	if !ok {
		return invalidInput()
	}
	settings.FixedTeaser = fixedTeaser

	if !validScheduleDocumentFolder(settings.DocumentFolder) {
		return invalidInput()
	}

	world := strings.TrimSpace(settings.FoundryWorld)
	if len([]rune(world)) > scheduleFoundryWorldMax || hasScheduleControl(world) {
		return invalidInput()
	}
	settings.FoundryWorld = world
	if settings.FoundryPosting && world == "" {
		return invalidInput()
	}

	if !validScheduleDiscordRoute(settings.GuildID) ||
		!validScheduleDiscordRoute(settings.SchedulingChannelID) ||
		!validScheduleDiscordRoute(settings.NotesChannelID) ||
		!validScheduleDiscordRoute(settings.RecordingChannelID) {
		return invalidInput()
	}

	calendarID, ok := boundedScheduleText(settings.CalendarID, scheduleCalendarIDMax, false)
	if !ok || hasScheduleControl(settings.CalendarID) {
		return invalidInput()
	}
	calendarSeriesID, ok := boundedScheduleText(settings.CalendarSeriesID, scheduleCalendarIDMax, false)
	if !ok || hasScheduleControl(settings.CalendarSeriesID) {
		return invalidInput()
	}
	settings.CalendarID = calendarID
	settings.CalendarSeriesID = calendarSeriesID
	if settings.CalendarPosting && (calendarID == "" || calendarSeriesID == "") {
		return &apiError{status: http.StatusUnprocessableEntity, code: "calendar_binding_required"}
	}
	return nil
}

func lockScheduleSettingsScope(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `select pg_advisory_xact_lock($1)`, scheduleSettingsLockKey)
	return err
}

func failSettings(w http.ResponseWriter, err error) {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		if pg.ConstraintName == "campaign_worker_id_folder_id_key" {
			fail(w, http.StatusConflict, "folder_conflict")
			return
		}
		fail(w, http.StatusConflict, "settings_conflict")
		return
	}
	failSchedule(w, err)
}

func (a App) mountScheduleSettings(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/scheduler/campaigns/{id}/settings", a.getScheduleSettings)
	mux.HandleFunc("PATCH /api/scheduler/campaigns/{id}/settings", a.patchScheduleSettings)
}

func (a App) getScheduleSettings(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, false)
	if !ok {
		return
	}
	if !isScheduleAdmin(actor) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	c, err := loadScheduleCampaign(ctx, tx, r.PathValue("id"), false)
	if err != nil {
		failSchedule(w, err)
		return
	}
	settings, err := loadScheduleSettings(ctx, tx, c.ID)
	if err != nil {
		failSchedule(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, scheduleSettingsView{
		scheduleSettings: settings,
		Revision:         c.Revision,
	})
}

func (a App) patchScheduleSettings(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if !isScheduleAdmin(actor) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	var in scheduleSettingsPatch
	if err := readJSON(w, r, &in); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	current, err := lockScheduleCampaign(ctx, tx, r.PathValue("id"), actor, scheduleModeMetadata)
	if err != nil {
		failSchedule(w, err)
		return
	}
	expected, ok := ifMatchRevision(r)
	if !ok {
		fail(w, http.StatusUnprocessableEntity, "invalid_if_match")
		return
	}
	if expected != current.Revision {
		fail(w, http.StatusConflict, "stale_revision")
		return
	}
	stored, storedDocument, err := loadScheduleSettingsDocument(ctx, tx, current.ID)
	if err != nil {
		failSchedule(w, err)
		return
	}
	next := stored
	applyScheduleSettingsPatch(&next, in)
	if err := validateScheduleSettings(&next); err != nil {
		failSchedule(w, err)
		return
	}
	if next == stored {
		if err := tx.Commit(); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		send(w, http.StatusOK, scheduleSettingsView{
			scheduleSettings: stored,
			Revision:         current.Revision,
		})
		return
	}

	var currentWorker, currentFolder sql.NullString
	if err := tx.QueryRowContext(ctx, `
		select worker_id, folder_id from campaign where id = $1`,
		current.ID).Scan(&currentWorker, &currentFolder); err != nil {
		failSchedule(w, err)
		return
	}
	bindingWorker, bindingFolder := currentWorker, currentFolder
	if a.hostedMode() {
		workerID, folderID, err := a.resolveHostedFolderBinding(ctx, tx, current.ID, next.DocumentFolder)
		if err != nil {
			failSchedule(w, err)
			return
		}
		bindingWorker = sql.NullString{String: workerID, Valid: workerID != ""}
		bindingFolder = sql.NullString{String: folderID, Valid: folderID != ""}
	}

	if current.Status == "active" {
		if err := lockScheduleSettingsScope(ctx, tx); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if err := campaignNotificationRouteCollision(ctx, tx, next.SchedulingChannelID); err != nil {
			failSchedule(w, err)
			return
		}
	}
	encoded, err := json.Marshal(next)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	var encodedFields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &encodedFields); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	for key, value := range storedDocument {
		if _, exists := encodedFields[key]; !exists {
			encodedFields[key] = value
		}
	}
	encoded, err = json.Marshal(encodedFields)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if _, err := tx.ExecContext(ctx, `
		update campaign
		set settings = $1::jsonb, worker_id = $2, folder_id = $3, revision = $4
		where id = $5`,
		string(encoded), bindingWorker, bindingFolder, current.Revision+1, current.ID,
	); err != nil {
		failSettings(w, err)
		return
	}
	if a.hostedMode() && (current.Status == "active" || current.Status == "paused") {
		if err := a.validateHostedReadiness(ctx, tx, current.ID, current.Status, time.Now().UTC(), false); err != nil {
			failSchedule(w, err)
			return
		}
	}
	if err := recordScheduleAudit(ctx, tx, current.ID, actor, "settings.updated"); err != nil {
		failSettings(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		failSettings(w, err)
		return
	}
	send(w, http.StatusOK, scheduleSettingsView{
		scheduleSettings: next,
		Revision:         current.Revision + 1,
	})
}
