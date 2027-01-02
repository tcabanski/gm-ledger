// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
)

const (
	scheduleModeRead     = "read"
	scheduleModeWrite    = "write"
	scheduleModeMetadata = "metadata"
)

// scheduleCampaign is the public campaign control view. Private settings are
// intentionally absent.
type scheduleCampaign struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ShortName   string `json:"shortName"`
	System      string `json:"system"`
	Description string `json:"description"`
	Status      string `json:"status"`
	StatusAt    string `json:"statusAt"`
	StartNumber int    `json:"startNumber"`
	GMID        string `json:"gmId"`
	Revision    int64  `json:"revision"`
}

const scheduleCampaignColumns = `
	id, name, short_name, system, description, status, status_at,
	start_number, gm_id, revision`

type scheduleScanner interface {
	Scan(...any) error
}

func scanScheduleCampaign(s scheduleScanner) (scheduleCampaign, error) {
	var c scheduleCampaign
	var statusAt time.Time
	var gmID sql.NullString
	if err := s.Scan(
		&c.ID, &c.Name, &c.ShortName, &c.System, &c.Description,
		&c.Status, &statusAt, &c.StartNumber, &gmID, &c.Revision,
	); err != nil {
		return scheduleCampaign{}, err
	}
	c.StatusAt = statusAt.UTC().Format(time.RFC3339Nano)
	c.GMID = gmID.String
	return c, nil
}

func loadScheduleCampaign(ctx context.Context, tx *sql.Tx, campaignID string, lock bool) (scheduleCampaign, error) {
	query := `select ` + scheduleCampaignColumns + ` from campaign where id = $1`
	if lock {
		query += ` for update`
	}
	c, err := scanScheduleCampaign(tx.QueryRowContext(ctx, query, campaignID))
	if errors.Is(err, sql.ErrNoRows) {
		return scheduleCampaign{}, &apiError{status: http.StatusNotFound, code: "not_found"}
	}
	return c, err
}

func scheduleModeKind(mode string) string {
	switch mode {
	case "read", "view":
		return scheduleModeRead
	case "write", "edit", "gm", "schedule":
		return scheduleModeWrite
	case "metadata", "admin", "private", "settings":
		return scheduleModeMetadata
	default:
		return ""
	}
}

func scheduleActorID(actor sessionInfo) string {
	if actor.effective != "" {
		return actor.effective
	}
	return actor.real
}

func isScheduleAdmin(actor sessionInfo) bool {
	return editorialOperator(actor)
}

func scheduleIsGM(actor sessionInfo, c scheduleCampaign) bool {
	if actor.mode == "player" {
		return false
	}
	actorID := scheduleActorID(actor)
	return actorID != "" && c.GMID == actorID
}

func scheduleSlotMutationAllowed(actor sessionInfo, c scheduleCampaign, slot CalendarSlot, now time.Time) bool {
	if isScheduleAdmin(actor) {
		return true
	}
	return scheduleIsGM(actor, c) && slot.Start.After(now)
}

func scheduleContentMutationAllowed(actor sessionInfo, patch scheduleContentInput) bool {
	return patch.empty() || isScheduleAdmin(actor)
}

func scheduleForbidden() error {
	return &apiError{status: http.StatusForbidden, code: "forbidden"}
}

func scheduleConflict(code string) error {
	return &apiError{status: http.StatusConflict, code: code}
}

// lockScheduleCampaign authorizes actor for the campaign and locks its row for
// the enclosing mutation transaction. Browser schedule access is limited to a
// live normal super admin or the direct assigned GM (including acting); player
// mode never grants GM rights. Metadata/private mode is admin-only.
func lockScheduleCampaign(ctx context.Context, tx *sql.Tx, campaignID string, actor sessionInfo, mode string) (scheduleCampaign, error) {
	kind := scheduleModeKind(mode)
	if kind == "" {
		return scheduleCampaign{}, invalidInput()
	}
	c, err := loadScheduleCampaign(ctx, tx, campaignID, true)
	if err != nil {
		return scheduleCampaign{}, err
	}

	admin := isScheduleAdmin(actor)
	gm := scheduleIsGM(actor, c)
	switch kind {
	case scheduleModeMetadata:
		if !admin {
			return scheduleCampaign{}, scheduleForbidden()
		}
	case scheduleModeWrite:
		if !admin && !gm {
			return scheduleCampaign{}, scheduleForbidden()
		}
	case scheduleModeRead:
		if !admin && !gm {
			return scheduleCampaign{}, scheduleForbidden()
		}
	}
	return c, nil
}

func failSchedule(w http.ResponseWriter, err error) {
	var ae *apiError
	if errors.As(err, &ae) {
		fail(w, ae.status, ae.code)
		return
	}
	fail(w, http.StatusInternalServerError, "internal_error")
}

func boundedScheduleText(raw string, max int, required bool) (string, bool) {
	value := strings.TrimSpace(raw)
	if (required && value == "") || len([]rune(value)) > max {
		return "", false
	}
	return value, true
}

func requireScheduleGM(ctx context.Context, tx *sql.Tx, gmID string) error {
	if gmID == "" || len([]rune(gmID)) > 128 {
		return invalidInput()
	}
	var exists bool
	if err := tx.QueryRowContext(ctx,
		`select exists (select 1 from account where id = $1)`, gmID,
	).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return invalidInput()
	}
	return nil
}

func scheduleHasSlot(ctx context.Context, tx *sql.Tx, campaignID string) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx,
		`select exists (select 1 from slot where campaign_id = $1)`, campaignID,
	).Scan(&exists)
	return exists, err
}

func scheduleHasRule(ctx context.Context, tx *sql.Tx, campaignID string) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx,
		`select exists (select 1 from recurrence_rule where campaign_id = $1)`, campaignID,
	).Scan(&exists)
	return exists, err
}

func recordScheduleAudit(ctx context.Context, tx *sql.Tx, campaignID string, actor sessionInfo, action string) error {
	realID := actor.real
	if realID == "" {
		realID = actor.effective
	}
	if _, err := tx.ExecContext(ctx, `
		insert into audit (campaign_id, actor, action)
		values ($1, $2, $3)`, campaignID, realID, action); err != nil {
		return err
	}
	if actor.mode == "acting" && realID != "" && actor.effective != "" && actor.effective != realID {
		if _, err := tx.ExecContext(ctx, `
			insert into acting_audit (real_account_id, effective_account_id, action)
			values ($1, $2, $3)`, realID, actor.effective, action); err != nil {
			return err
		}
	}
	return nil
}

func (a App) mountScheduleCampaigns(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/scheduler/campaigns", a.listScheduleCampaigns)
	mux.HandleFunc("POST /api/scheduler/campaigns", a.createScheduleCampaign)
	mux.HandleFunc("GET /api/scheduler/campaigns/{id}", a.getScheduleCampaign)
	mux.HandleFunc("PATCH /api/scheduler/campaigns/{id}", a.patchScheduleCampaign)
	mux.HandleFunc("POST /api/scheduler/campaigns/{id}/status", a.setScheduleCampaignStatus)
}

func (a App) listScheduleCampaigns(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, false)
	if !ok {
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

	if actor.mode == "player" {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	admin := isScheduleAdmin(actor)
	actorID := scheduleActorID(actor)
	rows, err := tx.QueryContext(ctx, `
		select `+scheduleCampaignColumns+`
		from campaign c
		where $1 or c.gm_id = $2
		order by lower(c.name), c.id`,
		admin, actorID)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	out := make([]scheduleCampaign, 0)
	for rows.Next() {
		c, err := scanScheduleCampaign(rows)
		if err != nil {
			_ = rows.Close()
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	_ = rows.Close()

	if len(out) == 0 && !admin {
		var known bool
		err = tx.QueryRowContext(ctx, `
			select exists (select 1 from campaign where gm_id = $1)`, actorID).Scan(&known)
		if err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if !known {
			fail(w, http.StatusForbidden, "forbidden")
			return
		}
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, out)
}

func (a App) getScheduleCampaign(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, false)
	if !ok {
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

	c, err := lockScheduleCampaign(ctx, tx, r.PathValue("id"), actor, scheduleModeRead)
	if err != nil {
		failSchedule(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, c)
}

func (a App) createScheduleCampaign(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if !isScheduleAdmin(actor) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	var in struct {
		Name        string `json:"name"`
		ShortName   string `json:"shortName"`
		System      string `json:"system"`
		Description string `json:"description"`
		StartNumber *int   `json:"startNumber"`
		GMID        string `json:"gmId"`
	}
	if err := readJSON(w, r, &in); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	name, ok := boundedScheduleText(in.Name, 200, true)
	if !ok {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	shortName, ok := boundedScheduleText(in.ShortName, 200, false)
	if !ok {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	system, ok := boundedScheduleText(in.System, 200, false)
	if !ok {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	description, ok := boundedScheduleText(in.Description, 10000, false)
	if !ok {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	startNumber := 1
	if in.StartNumber != nil {
		startNumber = *in.StartNumber
	}
	if startNumber < 1 || startNumber > 100000 {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	gmID := in.GMID
	if gmID == "" {
		gmID = scheduleActorID(actor)
	}

	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()
	if err := requireScheduleGM(ctx, tx, gmID); err != nil {
		failSchedule(w, err)
		return
	}

	campaignID := id()
	now := time.Now().UTC()
	out, err := scanScheduleCampaign(tx.QueryRowContext(ctx, `
		insert into campaign (
			id, owner_id, name, revision, worker_id, folder_id, gm_id,
			status, system, short_name, description, start_number, status_at, settings
		) values ($1, $2, $3, 1, null, null, $4, 'setup', $5, $6, $7, $8, $9, '{"generateTeaser":false}'::jsonb)
		returning `+scheduleCampaignColumns,
		campaignID, scheduleActorID(actor), name, gmID,
		system, shortName, description, startNumber, now))
	if err != nil {
		failSchedule(w, err)
		return
	}
	if err := syncScheduleGMCast(ctx, tx, campaignID, gmID); err != nil {
		failSchedule(w, err)
		return
	}
	if err := recordScheduleAudit(ctx, tx, campaignID, actor, "campaign.created"); err != nil {
		failSchedule(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		failSchedule(w, err)
		return
	}
	send(w, http.StatusCreated, out)
}

func (a App) patchScheduleCampaign(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if !isScheduleAdmin(actor) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	var in struct {
		Name        *string `json:"name"`
		ShortName   *string `json:"shortName"`
		System      *string `json:"system"`
		Description *string `json:"description"`
		StartNumber *int    `json:"startNumber"`
		GMID        *string `json:"gmId"`
	}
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

	next := current
	if in.Name != nil {
		value, ok := boundedScheduleText(*in.Name, 200, true)
		if !ok {
			fail(w, http.StatusUnprocessableEntity, "invalid_request")
			return
		}
		next.Name = value
	}
	if in.ShortName != nil {
		value, ok := boundedScheduleText(*in.ShortName, 200, false)
		if !ok {
			fail(w, http.StatusUnprocessableEntity, "invalid_request")
			return
		}
		next.ShortName = value
	}
	if in.System != nil {
		value, ok := boundedScheduleText(*in.System, 200, false)
		if !ok {
			fail(w, http.StatusUnprocessableEntity, "invalid_request")
			return
		}
		next.System = value
	}
	if in.Description != nil {
		value, ok := boundedScheduleText(*in.Description, 10000, false)
		if !ok {
			fail(w, http.StatusUnprocessableEntity, "invalid_request")
			return
		}
		next.Description = value
	}
	if in.GMID != nil {
		if err := requireScheduleGM(ctx, tx, *in.GMID); err != nil {
			failSchedule(w, err)
			return
		}
		next.GMID = *in.GMID
	}
	if in.StartNumber != nil {
		if *in.StartNumber < 1 || *in.StartNumber > 100000 {
			fail(w, http.StatusUnprocessableEntity, "invalid_request")
			return
		}
		if *in.StartNumber != current.StartNumber {
			hasSlot, err := scheduleHasSlot(ctx, tx, current.ID)
			if err != nil {
				failSchedule(w, err)
				return
			}
			if hasSlot {
				failSchedule(w, scheduleConflict("start_number_locked"))
				return
			}
			next.StartNumber = *in.StartNumber
		}
	}

	changed := next.Name != current.Name ||
		next.ShortName != current.ShortName ||
		next.System != current.System ||
		next.Description != current.Description ||
		next.StartNumber != current.StartNumber ||
		next.GMID != current.GMID
	if !changed {
		if err := tx.Commit(); err != nil {
			failSchedule(w, err)
			return
		}
		send(w, http.StatusOK, current)
		return
	}

	out, err := scanScheduleCampaign(tx.QueryRowContext(ctx, `
		update campaign
		set name = $1, short_name = $2, system = $3, description = $4,
			start_number = $5, gm_id = nullif($6, ''), revision = $7
		where id = $8
		returning `+scheduleCampaignColumns,
		next.Name, next.ShortName, next.System, next.Description,
		next.StartNumber, next.GMID, current.Revision+1, current.ID))
	if err != nil {
		failSchedule(w, err)
		return
	}
	if next.GMID != current.GMID {
		if err := syncScheduleGMCast(ctx, tx, current.ID, next.GMID); err != nil {
			failSchedule(w, err)
			return
		}
	}
	if a.hostedMode() && (current.Status == "active" || current.Status == "paused") &&
		(next.GMID != current.GMID || next.StartNumber != current.StartNumber) {
		if err := a.validateHostedReadiness(ctx, tx, current.ID, current.Status, time.Now().UTC(), false); err != nil {
			failSchedule(w, err)
			return
		}
	}
	if err := recordScheduleAudit(ctx, tx, current.ID, actor, "campaign.updated"); err != nil {
		failSchedule(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		failSchedule(w, err)
		return
	}
	send(w, http.StatusOK, out)
}

func validScheduleAction(action string) bool {
	switch action {
	case "launch", "pause", "activate", "end":
		return true
	default:
		return false
	}
}

func scheduleNextStatus(action, current string) (string, string, error) {
	if current == "ended" {
		return "", "", scheduleConflict("invalid_transition")
	}
	switch action {
	case "launch":
		if current == "setup" {
			return "active", "campaign.launched", nil
		}
	case "pause":
		if current == "active" {
			return "paused", "campaign.paused", nil
		}
	case "activate":
		if current == "paused" {
			return "active", "campaign.activated", nil
		}
	case "end":
		if current == "setup" || current == "active" || current == "paused" {
			return "ended", "campaign.ended", nil
		}
	}
	return "", "", scheduleConflict("invalid_transition")
}

func (a App) setScheduleCampaignStatus(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	var in struct {
		Action string `json:"action"`
	}
	if err := readJSON(w, r, &in); err != nil || !validScheduleAction(in.Action) {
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
	nextStatus, action, err := scheduleNextStatus(in.Action, current.Status)
	if err != nil {
		failSchedule(w, err)
		return
	}
	if in.Action == "launch" {
		hasRule, err := scheduleHasRule(ctx, tx, current.ID)
		if err != nil {
			failSchedule(w, err)
			return
		}
		if !hasRule {
			failSchedule(w, scheduleConflict("rule_required"))
			return
		}
	}
	now := time.Now().UTC()
	if current.Status != "active" && nextStatus == "active" {
		settings, err := loadScheduleSettings(ctx, tx, current.ID)
		if err != nil {
			failSchedule(w, err)
			return
		}
		if err := validateScheduleSettings(&settings); err != nil {
			failSchedule(w, err)
			return
		}
		if err := lockScheduleSettingsScope(ctx, tx); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if err := campaignNotificationRouteCollision(ctx, tx, settings.SchedulingChannelID); err != nil {
			failSchedule(w, err)
			return
		}
		if a.hostedMode() {
			if err := a.validateHostedReadiness(ctx, tx, current.ID, current.Status, now, true); err != nil {
				failSchedule(w, err)
				return
			}
		}
	}
	out, err := scanScheduleCampaign(tx.QueryRowContext(ctx, `
		update campaign
		set status = $1, status_at = $2, revision = $3
		where id = $4
		returning `+scheduleCampaignColumns,
		nextStatus, now, current.Revision+1, current.ID))
	if err != nil {
		failSettings(w, err)
		return
	}
	if in.Action == "launch" {
		if err := reconcileCalendarWith(ctx, tx, current.ID, current.StartNumber, now, false, true); err != nil {
			failSchedule(w, err)
			return
		}
	}
	if err := recordScheduleAudit(ctx, tx, current.ID, actor, action); err != nil {
		failSettings(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		failSettings(w, err)
		return
	}
	send(w, http.StatusOK, out)
}

func (a App) hostedMode() bool {
	return a.DiscordOAuth != nil || (a.Store != nil && a.Store.Hosted)
}

func invalidScheduleFolder() error {
	return &apiError{status: http.StatusUnprocessableEntity, code: "invalid_folder"}
}

func (a App) resolveHostedFolderBinding(ctx context.Context, tx *sql.Tx, campaignID, label string) (string, string, error) {
	if err := lockScheduleSettingsScope(ctx, tx); err != nil {
		return "", "", err
	}
	if label == "" {
		return "", "", nil
	}
	allowed := a.workerFolderIDs()
	if len(allowed) == 0 {
		return "", "", invalidScheduleFolder()
	}
	var folderID string
	rows, err := tx.QueryContext(ctx, `
		select f.id
		from worker_folder f
		join worker w on w.id = f.worker_id
		where f.worker_id = $1 and w.environment = $2 and f.label = $3
			and f.id = ANY($4::text[])
		order by f.id`, campaignWorkerID, a.Store.Environment, label, allowed)
	if err != nil {
		return "", "", err
	}
	var matches []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return "", "", err
		}
		if a.workerFolderAllowed(id) && workerFolderMatchesDigest(a.Store.Environment, id, label) {
			matches = append(matches, id)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return "", "", err
	}
	_ = rows.Close()
	if len(matches) != 1 {
		return "", "", invalidScheduleFolder()
	}
	folderID = matches[0]
	var conflict bool
	if err := tx.QueryRowContext(ctx, `
		select exists (
			select 1 from campaign
			where worker_id = $1 and folder_id = $2 and id <> $3
		)`, campaignWorkerID, folderID, campaignID).Scan(&conflict); err != nil {
		return "", "", err
	}
	if conflict {
		return "", "", scheduleConflict("folder_conflict")
	}
	return campaignWorkerID, folderID, nil
}

func validateHostedWorkflowSettings(settings scheduleSettings) error {
	if settings.Mode != "full" {
		return scheduleConflict("workflow_required")
	}
	if !settings.NotesDelivery {
		return scheduleConflict("notes_delivery_required")
	}
	if settings.GuildID == "" {
		return scheduleConflict("guild_required")
	}
	if settings.RecordingChannelID == "" {
		return scheduleConflict("voice_route_required")
	}
	if settings.SchedulingChannelID == "" {
		return scheduleConflict("text_route_required")
	}
	if settings.NotesChannelID == "" {
		return scheduleConflict("notes_route_required")
	}
	if settings.RecordingChannelID == settings.SchedulingChannelID ||
		settings.RecordingChannelID == settings.NotesChannelID {
		return scheduleConflict("route_conflict")
	}
	return nil
}

func calendarHasPlayableSchedule(stored []CalendarSlot, desired map[string]CalendarSlot, now time.Time) bool {
	byDate := make(map[string]CalendarSlot, len(stored))
	for _, slot := range stored {
		byDate[slot.Date] = slot
		if !slot.Cancelled && !slot.Skipped && slot.Start.After(now) {
			return true
		}
	}
	for date, slot := range desired {
		if !slot.Start.After(now) {
			continue
		}
		if _, exists := byDate[date]; !exists {
			return true
		}
	}
	return false
}

func scheduleHasPlayableSchedule(ctx context.Context, tx *sql.Tx, campaignID string, now time.Time) (bool, error) {
	slots, err := listCalendarSlots(ctx, tx, campaignID)
	if err != nil {
		return false, err
	}
	if calendarHasPlayableSchedule(slots, nil, now) {
		return true, nil
	}
	rules, err := listRules(ctx, tx, campaignID)
	if err != nil {
		return false, err
	}
	if len(rules) == 0 {
		return false, nil
	}
	desired, err := DesiredSlots(rules, now)
	if err != nil {
		return false, invalidInput()
	}
	return calendarHasPlayableSchedule(slots, desired, now), nil
}

func hostedCastRosterReady(active, gmSeats, players, invalidDiscordIDs int, gmAligned bool) bool {
	return active >= 1 && gmSeats == 1 && players >= 1 && invalidDiscordIDs == 0 && gmAligned
}

func (a App) validateHostedReadiness(ctx context.Context, tx *sql.Tx, campaignID, campaignStatus string, now time.Time, requireFreshWorker bool) error {
	settings, err := loadScheduleSettings(ctx, tx, campaignID)
	if err != nil {
		return err
	}
	if err := validateScheduleSettings(&settings); err != nil {
		return err
	}
	if err := validateHostedWorkflowSettings(settings); err != nil {
		return err
	}

	var gmID, status string
	var workerID, folderID sql.NullString
	if err := tx.QueryRowContext(ctx, `
		select coalesce(gm_id, ''), worker_id, folder_id, status
		from campaign where id = $1`, campaignID).Scan(&gmID, &workerID, &folderID, &status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return &apiError{status: http.StatusNotFound, code: "not_found"}
		}
		return err
	}
	if campaignStatus == "" {
		campaignStatus = status
	}

	if gmID == "" {
		return scheduleConflict("gm_required")
	}
	var gmExists bool
	if err := tx.QueryRowContext(ctx,
		`select exists (select 1 from account where id = $1)`, gmID).Scan(&gmExists); err != nil {
		return err
	}
	if !gmExists {
		return scheduleConflict("gm_required")
	}

	var active, gmSeats, players, invalidDiscordIDs int
	var gmAligned bool
	if err := tx.QueryRowContext(ctx, `
		select
			count(*) filter (where retired_at is null),
			count(*) filter (where retired_at is null and is_gm),
			count(*) filter (where retired_at is null and not is_gm),
			count(*) filter (where retired_at is null and coalesce(discord_id, '') !~ '^[0-9]+$'),
			coalesce(bool_or(retired_at is null and is_gm and lower(coalesce(discord_id, '')) = lower($2)), false)
		from cast_member
		where campaign_id = $1`, campaignID, gmID).Scan(
		&active, &gmSeats, &players, &invalidDiscordIDs, &gmAligned); err != nil {
		return err
	}
	if !hostedCastRosterReady(active, gmSeats, players, invalidDiscordIDs, gmAligned) {
		return scheduleConflict("cast_required")
	}

	if campaignStatus != "active" {
		playable, err := scheduleHasPlayableSchedule(ctx, tx, campaignID, now)
		if err != nil {
			return err
		}
		if !playable {
			return scheduleConflict("schedule_required")
		}
	}

	if settings.DocumentFolder == "" {
		return scheduleConflict("folder_required")
	}
	if !workerID.Valid || workerID.String != campaignWorkerID ||
		!folderID.Valid || folderID.String == "" {
		return scheduleConflict("folder_required")
	}
	if !a.workerFolderAllowed(folderID.String) ||
		!workerFolderMatchesDigest(a.Store.Environment, folderID.String, settings.DocumentFolder) {
		return scheduleConflict("folder_unavailable")
	}
	var exact, fresh bool
	if err := tx.QueryRowContext(ctx, `
		select
			exists (
				select 1
				from worker_folder f
				join worker w on w.id = f.worker_id
				where f.worker_id = $1 and f.id = $2
					and w.environment = $3 and f.label = $4
			),
			exists (
				select 1
				from worker_folder f
				join worker w on w.id = f.worker_id
				where f.worker_id = $1 and f.id = $2
					and w.environment = $3 and f.label = $4
					and w.last_seen > now() - interval '8 seconds'
					and f.seen_at > now() - interval '8 seconds'
			)`,
		campaignWorkerID, folderID.String, a.Store.Environment, settings.DocumentFolder).Scan(&exact, &fresh); err != nil {
		return err
	}
	if !exact {
		return scheduleConflict("folder_unavailable")
	}
	if requireFreshWorker && !fresh {
		return scheduleConflict("worker_offline")
	}
	return nil
}

func (a App) enforceHostedEditReadiness(st *scheduleTx) error {
	if !a.hostedMode() || (st.campaign.Status != "active" && st.campaign.Status != "paused") {
		return nil
	}
	return a.validateHostedReadiness(st.ctx, st.tx, st.campaign.ID, st.campaign.Status, st.now, false)
}
