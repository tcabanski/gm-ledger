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
	if actor.mode == "player" || actor.mode == "acting" {
		return false
	}
	return actor.operator || actor.liveGrant
}

func scheduleIsGM(actor sessionInfo, c scheduleCampaign) bool {
	if actor.mode == "player" {
		return false
	}
	actorID := scheduleActorID(actor)
	return actorID != "" && c.GMID == actorID
}

func scheduleForbidden() error {
	return &apiError{status: http.StatusForbidden, code: "forbidden"}
}

func scheduleConflict(code string) error {
	return &apiError{status: http.StatusConflict, code: code}
}

func scheduleActiveCastLinked(ctx context.Context, tx *sql.Tx, campaignID, actorID string) (bool, error) {
	if actorID == "" {
		return false, nil
	}
	var linked bool
	err := tx.QueryRowContext(ctx, `
		select exists (
			select 1
			from cast_member
			where campaign_id = $1
				and retired_at is null
				and discord_id = $2
		)`, campaignID, actorID).Scan(&linked)
	return linked, err
}

// lockScheduleCampaign authorizes actor for the campaign and locks its row for
// the enclosing mutation transaction. Baseline reads are scoped to operators,
// the direct assigned GM (including acting) and active linked cast members.
// Metadata/private mode is operator-only; player mode never grants GM rights.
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
			if c.Status != "active" {
				return scheduleCampaign{}, scheduleForbidden()
			}
			linked, err := scheduleActiveCastLinked(ctx, tx, c.ID, scheduleActorID(actor))
			if err != nil {
				return scheduleCampaign{}, err
			}
			if !linked {
				return scheduleCampaign{}, scheduleForbidden()
			}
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

	admin := isScheduleAdmin(actor)
	actorID := scheduleActorID(actor)
	playerMode := actor.mode == "player"
	rows, err := tx.QueryContext(ctx, `
		select `+scheduleCampaignColumns+`
		from campaign c
		where ($1)
			or (not $2 and c.gm_id = $3)
			or (c.status = 'active' and exists (
				select 1 from cast_member cm
				where cm.campaign_id = c.id
					and cm.retired_at is null
					and cm.discord_id = $4
			))
		order by lower(c.name), c.id`,
		admin, playerMode, actorID, actorID)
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
			select exists (select 1 from campaign where gm_id = $1 and $2)
				or exists (
					select 1
					from cast_member cm
					join campaign c on c.id = cm.campaign_id
					where cm.retired_at is null
						and cm.discord_id = $1
						and c.status = 'active'
				)`, actorID, !playerMode).Scan(&known)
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
			status, system, short_name, description, start_number, status_at
		) values ($1, $2, $3, 1, null, null, $4, 'setup', $5, $6, $7, $8, $9)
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

	current, err := lockScheduleCampaign(ctx, tx, r.PathValue("id"), actor, scheduleModeWrite)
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
	}

	now := time.Now().UTC()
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
