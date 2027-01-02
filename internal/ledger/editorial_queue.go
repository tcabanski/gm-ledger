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
	editorialLeaseSeconds   = 30
	editorialMaxCast        = 64
	editorialModeHeader     = "X-Ledger-Editorial-Mode"
	editorialCampaignHeader = "X-Ledger-Editorial-Campaign"
	editorialSlotHeader     = "X-Ledger-Editorial-Slot"
)

type editorialStatusView struct {
	ID               string `json:"id,omitempty"`
	Status           string `json:"status"`
	Mode             string `json:"mode,omitempty"`
	Managed          bool   `json:"managed,omitempty"`
	Reason           string `json:"reason,omitempty"`
	StopRequested    bool   `json:"stopRequested,omitempty"`
	ResumeRequested  bool   `json:"resumeRequested"`
	ResumeCheckpoint bool   `json:"resumeCheckpoint"`
	Attempt          int64  `json:"attempt"`
}

func (v editorialStatusView) MarshalJSON() ([]byte, error) {
	if v.Managed {
		type managedView editorialStatusView
		return json.Marshal(managedView(v))
	}
	return json.Marshal(struct {
		ID            string `json:"id,omitempty"`
		Status        string `json:"status"`
		Mode          string `json:"mode,omitempty"`
		Reason        string `json:"reason,omitempty"`
		StopRequested bool   `json:"stopRequested,omitempty"`
	}{v.ID, v.Status, v.Mode, v.Reason, v.StopRequested})
}

func (a App) mountEditorialQueue(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/campaigns/{id}/slots/{slot}/editorial", a.getEditorial)
	mux.HandleFunc("POST /api/campaigns/{id}/slots/{slot}/editorial", a.enqueueEditorial)
	a.mountEditorialStop(mux)
	mux.HandleFunc("POST /api/worker/v1/editorial/claim", a.claimEditorial)
	mux.HandleFunc("POST /api/worker/v1/editorial/", a.dispatchEditorialWorker)
}

func (a App) dispatchEditorialWorker(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/worker/v1/editorial/")
	parts := strings.Split(rest, "/")
	if len(parts) == 2 && parts[0] != "" {
		r.SetPathValue("run", parts[0])
		switch parts[1] {
		case "settle":
			a.settleEditorialRun(w, r)
			return
		case "renew":
			a.renewEditorialRun(w, r)
			return
		}
	}
	fail(w, http.StatusNotFound, "not_found")
}

func (a App) editorialClaimModeAllowed(r *http.Request) bool {
	values := r.Header.Values(editorialModeHeader)
	if a.editorialModelMode() {
		return len(values) == 1 && values[0] == "model"
	}
	return len(values) == 0 || (len(values) == 1 && values[0] == "")
}

func editorialModelHeaders(r *http.Request) (string, string, bool) {
	campaigns := r.Header.Values(editorialCampaignHeader)
	slots := r.Header.Values(editorialSlotHeader)
	if len(campaigns) != 1 || len(slots) != 1 {
		return "", "", false
	}
	campaignID, slotID := campaigns[0], slots[0]
	if !validDiscordValue(campaignID, 128) || !validDiscordValue(slotID, 128) {
		return "", "", false
	}
	return campaignID, slotID, true
}

func (a App) editorialModeName() string {
	if a.editorialModelMode() {
		return "model"
	}
	return ""
}

func editorialUnavailable() error {
	return &apiError{status: http.StatusConflict, code: "state_unavailable"}
}

func editorialOperator(actor sessionInfo) bool {
	return actor.mode == "normal" && actor.operator && actor.liveGrant
}

func requireEditorialOperator(w http.ResponseWriter, actor sessionInfo) bool {
	if editorialOperator(actor) {
		return true
	}
	failSchedule(w, scheduleForbidden())
	return false
}

func editorialInvalidFolder() error {
	return &apiError{status: http.StatusUnprocessableEntity, code: "invalid_folder"}
}

func loadEditorialView(ctx context.Context, tx *sql.Tx, campaignID, slotID, currentMode string, managedMode bool) (editorialStatusView, error) {
	var view editorialStatusView
	var reason sql.NullString
	var rowManaged, expiredRunning, staleQueued, checkpoint, revisionCurrent bool
	err := tx.QueryRowContext(ctx, `
		select r.id, r.status, r.reason, r.attempt,
			case when r.input->>'mode' = 'model' then 'model' else '' end,
			(r.input ? 'recording'),
			(r.status = 'running' and (r.deadline is null or r.deadline <= clock_timestamp())),
			(r.status = 'queued' and r.revision <> c.revision),
			coalesce(r.stop_requested, false),
			coalesce(r.resume_requested, false),
			coalesce(r.input->>'resumeCheckpoint' = 'true', false),
			r.revision = c.revision
		from editorial_run r
		join campaign c on c.id = r.campaign_id
		where r.campaign_id = $1 and r.slot_id = $2`,
		campaignID, slotID,
	).Scan(&view.ID, &view.Status, &reason, &view.Attempt, &view.Mode, &rowManaged, &expiredRunning, &staleQueued, &view.StopRequested, &view.ResumeRequested, &checkpoint, &revisionCurrent)
	if errors.Is(err, sql.ErrNoRows) {
		return editorialStatusView{Status: "none", Mode: currentMode, Managed: managedMode}, nil
	}
	if err != nil {
		return editorialStatusView{}, err
	}
	view.Managed = managedMode || rowManaged
	if reason.Valid {
		view.Reason = reason.String
	}
	if view.Status == "running" && expiredRunning {
		view.Status = "held"
		view.Reason = "uncertain"
	} else if view.Status == "queued" && staleQueued {
		view.Status = "held"
		view.Reason = "state_unavailable"
	}
	view.ResumeCheckpoint = managedMode && rowManaged && view.Mode == currentMode &&
		revisionCurrent && view.StopRequested &&
		editorialResumeAllowed(view.Status, view.Reason, checkpoint)
	return view, nil
}

func (a App) getEditorial(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, false)
	if !ok {
		return
	}
	if !requireEditorialOperator(w, actor) {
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

	campaignID := r.PathValue("id")
	if _, err := lockScheduleCampaign(ctx, tx, campaignID, actor, scheduleModeWrite); err != nil {
		failSchedule(w, err)
		return
	}
	view, err := loadEditorialView(ctx, tx, campaignID, r.PathValue("slot"), a.editorialModeName(), a.ManagedEditorial)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, view)
}

func editorialFolderGranted(ctx context.Context, tx *sql.Tx, workerID, folderID, environment string) (bool, error) {
	if workerID == "" || folderID == "" {
		return false, nil
	}
	var label string
	err := tx.QueryRowContext(ctx, `
		select f.label
		from worker_folder f
		join worker w on w.id = f.worker_id
		where f.worker_id = $1 and f.id = $2 and w.environment = $3`,
		workerID, folderID, environment).Scan(&label)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return workerFolderMatchesDigest(environment, folderID, label), nil
}

func editorialCastNumericID(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

func editorialInputTimezone(slotTimezone, campaignTimezone string) string {
	if timezone := strings.TrimSpace(slotTimezone); timezone != "" {
		return timezone
	}
	if timezone := strings.TrimSpace(campaignTimezone); timezone != "" {
		return timezone
	}
	return "UTC"
}

func editorialTeaserPolicy(settings scheduleSettings, document map[string]json.RawMessage) (bool, string) {
	generate := true
	if _, ok := document["generateTeaser"]; ok {
		generate = settings.GenerateTeaser
	}
	return generate, strings.TrimSpace(settings.FixedTeaser)
}

func loadEditorialInput(ctx context.Context, tx *sql.Tx, campaignID, slotID string, workerFolderIDs []string, environment string, modelMode ...bool) (editorial.Input, error) {
	var workerID, folderID, gmID, mode, rawGuildID, rawRecordingChannelID string
	var actualCampaignID, campaignName, campaignTimezone, status string
	err := tx.QueryRowContext(ctx, `
		select id, name, status, coalesce(worker_id, ''), coalesce(folder_id, ''),
			coalesce(gm_id, ''), coalesce(settings->>'mode', ''),
			coalesce(settings->>'guildId', ''),
			coalesce(settings->>'recordingChannelId', ''),
			coalesce(settings->>'timezone', '')
		from campaign
		where id = $1`, campaignID,
	).Scan(&actualCampaignID, &campaignName, &status, &workerID, &folderID, &gmID, &mode, &rawGuildID, &rawRecordingChannelID, &campaignTimezone)
	if err != nil {
		return editorial.Input{}, err
	}
	if status != "active" {
		return editorial.Input{}, editorialUnavailable()
	}

	if workerID != campaignWorkerID || !workerFolderIn(workerFolderIDs, folderID) {
		return editorial.Input{}, editorialInvalidFolder()
	}
	granted, err := editorialFolderGranted(ctx, tx, campaignWorkerID, folderID, environment)
	if err != nil {
		return editorial.Input{}, err
	}
	if !granted {
		return editorial.Input{}, editorialInvalidFolder()
	}

	guildID := strings.TrimSpace(rawGuildID)
	recordingChannelID := strings.TrimSpace(rawRecordingChannelID)
	if mode != "full" ||
		guildID == "" || !validScheduleDiscordRoute(guildID) ||
		recordingChannelID == "" || !validScheduleDiscordRoute(recordingChannelID) {
		return editorial.Input{}, editorialUnavailable()
	}
	if gmID == "" {
		return editorial.Input{}, editorialUnavailable()
	}

	var start time.Time
	var duration int
	var actualSlotID, slotTimezone string
	var number int
	err = tx.QueryRowContext(ctx, `
		select id, start_at, duration_minutes, number, coalesce(timezone, '')
		from slot
		where campaign_id = $1 and id = $2
			and number is not null
			and not skipped
			and not cancelled
			and start_at + duration_minutes * interval '1 minute' < clock_timestamp()`,
		campaignID, slotID,
	).Scan(&actualSlotID, &start, &duration, &number, &slotTimezone)
	if errors.Is(err, sql.ErrNoRows) {
		return editorial.Input{}, calendarConflict()
	}
	if err != nil {
		return editorial.Input{}, err
	}

	rows, err := tx.QueryContext(ctx, `
		select character, discord_id, is_gm
		from cast_member
		where campaign_id = $1 and retired_at is null
		order by lower(character), id`, campaignID,
	)
	if err != nil {
		return editorial.Input{}, err
	}
	defer rows.Close()

	var gmRows, gmMatches int
	var gmMember editorial.CastMember
	players := make([]editorial.CastMember, 0)
	for rows.Next() {
		var character string
		var discordID sql.NullString
		var isGM bool
		if err := rows.Scan(&character, &discordID, &isGM); err != nil {
			return editorial.Input{}, err
		}
		if !discordID.Valid || !editorialCastNumericID(discordID.String) {
			return editorial.Input{}, editorialUnavailable()
		}
		if isGM {
			gmRows++
			if discordID.String == gmID {
				gmMatches++
				gmMember = editorial.CastMember{
					Character: character,
					DiscordID: discordID.String,
					IsGM:      true,
				}
			}
			continue
		}
		players = append(players, editorial.CastMember{
			Character: character,
			DiscordID: discordID.String,
			IsGM:      false,
		})
	}
	if err := rows.Err(); err != nil {
		return editorial.Input{}, err
	}
	if gmRows != 1 || gmMatches != 1 || len(players) == 0 || len(players)+1 > editorialMaxCast {
		return editorial.Input{}, editorialUnavailable()
	}

	settings, document, err := loadScheduleSettingsDocument(ctx, tx, campaignID)
	if err != nil {
		return editorial.Input{}, err
	}
	generateTeaser, fixedTeaser := editorialTeaserPolicy(settings, document)
	cast := make([]editorial.CastMember, 0, 1+len(players))
	cast = append(cast, gmMember)
	cast = append(cast, players...)
	input := editorial.Input{
		GMID:               gmID,
		GuildID:            guildID,
		RecordingChannelID: recordingChannelID,
		FolderID:           folderID,
		Start:              start.UTC(),
		DurationMinutes:    duration,
		Cast:               cast,
		GenerateTeaser:     &generateTeaser,
		FixedTeaser:        fixedTeaser,
	}
	if len(modelMode) > 0 && modelMode[0] {
		input.Mode = "model"
		input.CampaignID = actualCampaignID
		input.Campaign = campaignName
		input.SlotID = actualSlotID
		input.Timezone = editorialInputTimezone(slotTimezone, campaignTimezone)
		input.Number = number
	}
	return input, nil
}

func (a App) enqueueEditorial(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if !requireEditorialOperator(w, actor) {
		return
	}
	if !a.editorialClaimModeAllowed(r) {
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

	campaignID := r.PathValue("id")
	slotID := r.PathValue("slot")
	current, err := lockScheduleCampaign(ctx, tx, campaignID, actor, scheduleModeWrite)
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
	managed := a.ManagedEditorial
	var selection editorial.RecordingSelection
	if managed {
		if err := readManagedScanJSON(w, r, &selection); err != nil ||
			!editorial.ValidRecordingSelection(selection) {
			fail(w, http.StatusUnprocessableEntity, "invalid_request")
			return
		}
	} else if !requireEmptyBody(w, r) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}

	var existingID, existingMode, existingRecording string
	var existingRevision int64
	var existingManaged bool
	err = tx.QueryRowContext(ctx, `
		select id, revision,
			case when input->>'mode' = 'model' then 'model' else '' end,
			(input ? 'recording'),
			coalesce((input->'recording')::text, '')
		from editorial_run
		where campaign_id = $1 and slot_id = $2
		for update`, campaignID, slotID,
	).Scan(&existingID, &existingRevision, &existingMode, &existingManaged, &existingRecording)
	if err == nil {
		if existingRevision != current.Revision {
			fail(w, http.StatusConflict, "stale_revision")
			return
		}
		if existingMode != a.editorialModeName() {
			fail(w, http.StatusConflict, "conflict")
			return
		}
		if existingManaged != managed {
			fail(w, http.StatusConflict, "conflict")
			return
		}
		if managed {
			var stored editorial.RecordingSelection
			if err := json.Unmarshal([]byte(existingRecording), &stored); err != nil ||
				!sameRecordingSelection(stored, selection) {
				fail(w, http.StatusConflict, "conflict")
				return
			}
		}
		view, err := loadEditorialView(ctx, tx, campaignID, slotID, a.editorialModeName(), managed)
		if err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if err := tx.Commit(); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		send(w, http.StatusOK, view)
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	input, err := loadEditorialInput(ctx, tx, campaignID, slotID, a.workerFolderIDs(), a.Store.Environment, a.editorialModelMode())
	if err != nil {
		failSchedule(w, err)
		return
	}
	if managed {
		input, err = admitManagedEditorialSelection(ctx, tx, input, campaignID, slotID, current.Revision, selection)
		if err != nil {
			failSchedule(w, err)
			return
		}
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	runID := id()
	if _, err := tx.ExecContext(ctx, `
		insert into editorial_run (id, campaign_id, slot_id, revision, worker_id, input)
		values ($1, $2, $3, $4, $5, $6::jsonb)`,
		runID, campaignID, slotID, current.Revision, campaignWorkerID, string(encoded),
	); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if managed {
		if err := insertManagedRecording(ctx, tx, runID, campaignID, slotID, selection); err != nil {
			failSchedule(w, err)
			return
		}
	}
	if err := recordScheduleAudit(ctx, tx, campaignID, actor, "editorial.requested"); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	view, err := loadEditorialView(ctx, tx, campaignID, slotID, a.editorialModeName(), managed)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusCreated, view)
}

func lockEditorialCampaign(ctx context.Context, tx *sql.Tx, campaignID string) (int64, string, string, error) {
	var revision int64
	var workerID, folderID sql.NullString
	err := tx.QueryRowContext(ctx, `
		select revision, worker_id, folder_id
		from campaign
		where id = $1
		for update`, campaignID,
	).Scan(&revision, &workerID, &folderID)
	return revision, workerID.String, folderID.String, err
}

func editorialExpireRuns(ctx context.Context, tx *sql.Tx) error {
	for {
		var runID, campaignID string
		err := tx.QueryRowContext(ctx, `
			select id, campaign_id
			from editorial_run
			where worker_id = $1 and status = 'running'
				and (deadline is null or deadline <= clock_timestamp())
			order by created_at, id
			limit 1`, campaignWorkerID,
		).Scan(&runID, &campaignID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, _, _, err := lockEditorialCampaign(ctx, tx, campaignID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return err
		}
		var status, workerID string
		var expired bool
		err = tx.QueryRowContext(ctx, `
			select status, worker_id,
				(deadline is null or deadline <= clock_timestamp())
			from editorial_run
			where id = $1 and campaign_id = $2
			for update`, runID, campaignID,
		).Scan(&status, &workerID, &expired)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if status == "running" && workerID == campaignWorkerID && expired {
			if _, err := tx.ExecContext(ctx, `
				update editorial_run
				set status = 'held', deadline = null, reason = 'uncertain'
				where id = $1 and worker_id = $2 and status = 'running'
					and (deadline is null or deadline <= clock_timestamp())`,
				runID, campaignWorkerID,
			); err != nil {
				return err
			}
		}
	}
}

func editorialHoldStaleQueued(ctx context.Context, tx *sql.Tx) error {
	for {
		var runID, campaignID string
		err := tx.QueryRowContext(ctx, `
			select r.id, r.campaign_id
			from editorial_run r
			join campaign c on c.id = r.campaign_id
			where r.worker_id = $1 and r.status = 'queued'
				and r.revision <> c.revision
			order by r.created_at, r.id
			limit 1`, campaignWorkerID,
		).Scan(&runID, &campaignID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		revision, _, _, err := lockEditorialCampaign(ctx, tx, campaignID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		var status, workerID string
		var runRevision int64
		err = tx.QueryRowContext(ctx, `
			select status, worker_id, revision
			from editorial_run
			where id = $1 and campaign_id = $2
			for update`, runID, campaignID,
		).Scan(&status, &workerID, &runRevision)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if status == "queued" && workerID == campaignWorkerID && runRevision != revision {
			if _, err := tx.ExecContext(ctx, `
				update editorial_run
				set status = 'held', attempt = attempt + 1,
					deadline = null, reason = 'state_unavailable'
				where id = $1 and status = 'queued' and revision <> $2`,
				runID, revision,
			); err != nil {
				return err
			}
		}
	}
}

func editorialClaimQueued(ctx context.Context, tx *sql.Tx, environment string, folderIDs []string, mode, targetCampaignID, targetSlotID string, managedFlag ...bool) (*editorial.Claim, error) {
	managed := len(managedFlag) > 0 && managedFlag[0]
	folderIDs, err := validWorkerFolders(ctx, tx, environment, folderIDs)
	if err != nil {
		return nil, err
	}
	if len(folderIDs) == 0 {
		return nil, nil
	}
	if managed && targetCampaignID != "" {
		return nil, editorialUnavailable()
	}
	for {
		var runID, campaignID string
		err := tx.QueryRowContext(ctx, `
			select r.id, r.campaign_id
			from editorial_run r
			join campaign c on c.id = r.campaign_id
			join worker w on w.id = c.worker_id
			where r.worker_id = $1 and r.status = 'queued'
				and not coalesce(r.stop_requested, false)
				and c.worker_id = $1 and c.folder_id = ANY($2::text[])
				and w.environment = $3 and r.revision = c.revision
				and coalesce(r.input->>'mode', '') = $4
				and (r.input ? 'recording') = $7
				and ($5::text = '' or (
					r.campaign_id = $5 and r.slot_id = $6
					and r.input->>'campaignID' = $5 and r.input->>'slotID' = $6
				))
				and exists (
					select 1 from worker_folder f
					where f.worker_id = c.worker_id and f.id = c.folder_id
				)
			order by r.created_at, r.id
			limit 1`, campaignWorkerID, folderIDs, environment, mode, targetCampaignID, targetSlotID, managed,
		).Scan(&runID, &campaignID)
		if errors.Is(err, sql.ErrNoRows) {
			if managed {
				return editorialClaimResumed(ctx, tx, environment, folderIDs, mode)
			}
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		revision, campaignWorker, campaignFolder, err := lockEditorialCampaign(ctx, tx, campaignID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var status, workerID, input string
		var runRevision int64
		err = tx.QueryRowContext(ctx, `
			select status, worker_id, revision, input::text
			from editorial_run
			where id = $1 and campaign_id = $2
			for update`, runID, campaignID,
		).Scan(&status, &workerID, &runRevision, &input)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if status != "queued" || workerID != campaignWorkerID {
			continue
		}
		if runRevision != revision {
			if _, err := tx.ExecContext(ctx, `
				update editorial_run
				set status = 'held', attempt = attempt + 1,
					deadline = null, reason = 'state_unavailable'
				where id = $1 and status = 'queued' and revision <> $2`,
				runID, revision,
			); err != nil {
				return nil, err
			}
			continue
		}
		if campaignWorker != campaignWorkerID || !workerFolderIn(folderIDs, campaignFolder) {
			continue
		}
		granted, err := editorialFolderGranted(ctx, tx, campaignWorker, campaignFolder, environment)
		if err != nil {
			return nil, err
		}
		if !granted {
			continue
		}
		var attempt int64
		err = tx.QueryRowContext(ctx, `
			update editorial_run
			set status = 'running', attempt = attempt + 1,
				deadline = clock_timestamp() + ($2::int * interval '1 second')
			where id = $1 and worker_id = $4 and status = 'queued'
				and not coalesce(stop_requested, false)
				and revision = $3 and coalesce(input->>'mode', '') = $5
				and (input ? 'recording') = $6
			returning attempt`,
			runID, editorialLeaseSeconds, revision, campaignWorkerID, mode, managed,
		).Scan(&attempt)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		claim := &editorial.Claim{ID: runID, Attempt: attempt}
		if err := json.Unmarshal([]byte(input), &claim.Input); err != nil {
			return nil, err
		}
		claim.Input.FolderID = campaignFolder
		return claim, nil
	}
}

func editorialClaimResumed(ctx context.Context, tx *sql.Tx, environment string, folderIDs []string, mode string) (*editorial.Claim, error) {
	folderIDs, err := validWorkerFolders(ctx, tx, environment, folderIDs)
	if err != nil {
		return nil, err
	}
	if len(folderIDs) == 0 {
		return nil, nil
	}
	for {
		var runID, campaignID string
		err := tx.QueryRowContext(ctx, `
			select r.id, r.campaign_id
			from editorial_run r
			join campaign c on c.id = r.campaign_id
			join worker w on w.id = c.worker_id
			where r.worker_id = $1 and r.status = 'held'
				and r.reason = 'stopped'
				and r.resume_requested
				and coalesce(r.stop_requested, false)
				and r.input->>'resumeCheckpoint' = 'true'
				and coalesce(r.input->>'mode', '') = $4
				and (r.input ? 'recording')
				and c.worker_id = $1 and c.folder_id = ANY($2::text[])
				and w.environment = $3 and r.revision = c.revision
				and exists (
					select 1 from worker_folder f
					where f.worker_id = c.worker_id and f.id = c.folder_id
				)
			order by r.created_at, r.id
			limit 1`, campaignWorkerID, folderIDs, environment, mode,
		).Scan(&runID, &campaignID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		revision, campaignWorker, campaignFolder, err := lockEditorialCampaign(ctx, tx, campaignID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var status, workerID, reason string
		var runRevision int64
		var resumeRequested, stopRequested bool
		err = tx.QueryRowContext(ctx, `
			select status, worker_id, revision, coalesce(reason, ''),
				coalesce(resume_requested, false), coalesce(stop_requested, false)
			from editorial_run
			where id = $1 and campaign_id = $2
			for update`, runID, campaignID,
		).Scan(&status, &workerID, &runRevision, &reason, &resumeRequested, &stopRequested)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if status != "held" || workerID != campaignWorkerID || reason != "stopped" ||
			!resumeRequested || !stopRequested || runRevision != revision ||
			campaignWorker != campaignWorkerID || !workerFolderIn(folderIDs, campaignFolder) {
			continue
		}
		granted, err := editorialFolderGranted(ctx, tx, campaignWorker, campaignFolder, environment)
		if err != nil {
			return nil, err
		}
		if !granted {
			continue
		}
		var attempt int64
		var input string
		err = tx.QueryRowContext(ctx, `
			update editorial_run
			set status = 'running', attempt = attempt + 1,
				deadline = clock_timestamp() + ($2::int * interval '1 second'),
				reason = null, resume_requested = false, stop_requested = false,
				input = input - 'resumeCheckpoint'
			where id = $1 and worker_id = $3 and status = 'held'
				and reason = 'stopped' and resume_requested
				and coalesce(stop_requested, false)
				and revision = $4 and coalesce(input->>'mode', '') = $5
				and (input ? 'recording')
				and input->>'resumeCheckpoint' = 'true'
			returning attempt, input::text`,
			runID, editorialLeaseSeconds, campaignWorkerID, revision, mode,
		).Scan(&attempt, &input)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		claim := &editorial.Claim{ID: runID, Attempt: attempt, Resume: true}
		if err := json.Unmarshal([]byte(input), &claim.Input); err != nil {
			return nil, err
		}
		claim.Input.FolderID = campaignFolder
		return claim, nil
	}
}

func (a App) claimEditorial(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	if !a.authorizeWorker(w, r, ctx, tx) {
		return
	}
	if !requireEmptyBody(w, r) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	managed, validManaged := a.editorialManagedClaim(r)
	if !validManaged {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	if !managed && !a.editorialClaimModeAllowed(r) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	claimMode := a.editorialModeName()
	targetCampaignID, targetSlotID := "", ""
	if !managed && a.editorialModelMode() {
		var ok bool
		targetCampaignID, targetSlotID, ok = editorialModelHeaders(r)
		if !ok {
			fail(w, http.StatusUnprocessableEntity, "invalid_request")
			return
		}
	}
	if err := editorialExpireRuns(ctx, tx); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := editorialHoldStaleQueued(ctx, tx); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	claim, err := editorialClaimQueued(ctx, tx, a.Store.Environment, a.workerFolderIDs(), claimMode, targetCampaignID, targetSlotID, managed)
	if err != nil {
		failSchedule(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if claim == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	send(w, http.StatusOK, claim)
}

func validEditorialSettlement(in editorial.Settlement) bool {
	if in.Attempt < 1 {
		return false
	}
	switch in.Status {
	case "ready":
		return in.Reason == ""
	case "held":
		return in.Reason == "model_rejected" ||
			in.Reason == "source_rejected" ||
			in.Reason == "stopped" ||
			in.Reason == "uncertain" ||
			in.Reason == "state_unavailable"
	default:
		return false
	}
}

func (a App) settleEditorialRun(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	if !a.authorizeWorker(w, r, ctx, tx) {
		return
	}
	var in editorial.Settlement
	if err := readJSON(w, r, &in); err != nil || !validEditorialSettlement(in) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}

	runID := r.PathValue("run")
	var campaignID string
	err = tx.QueryRowContext(ctx, `
		select campaign_id from editorial_run where id = $1`, runID,
	).Scan(&campaignID)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	campaignRevision, campaignWorker, campaignFolder, err := lockEditorialCampaign(ctx, tx, campaignID)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	var workerID, status, storedMode string
	var runRevision, attempt int64
	var reason sql.NullString
	var expired, unexpired bool
	err = tx.QueryRowContext(ctx, `
		select worker_id, revision, status, attempt, reason,
			case when input->>'mode' = 'model' then 'model' else '' end,
			(status = 'running' and (deadline is null or deadline <= clock_timestamp())),
			(status = 'running' and deadline is not null and deadline > clock_timestamp())
		from editorial_run
		where id = $1 and campaign_id = $2
		for update`, runID, campaignID,
	).Scan(&workerID, &runRevision, &status, &attempt, &reason, &storedMode, &expired, &unexpired)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if workerID != campaignWorkerID || campaignWorker != campaignWorkerID {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	if storedMode != a.editorialModeName() {
		fail(w, http.StatusConflict, "conflict")
		return
	}
	if status == "running" && expired {
		if _, err := tx.ExecContext(ctx, `
			update editorial_run
			set status = 'held', deadline = null, reason = 'uncertain'
			where id = $1 and status = 'running'
				and (deadline is null or deadline <= clock_timestamp())`,
			runID,
		); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if err := tx.Commit(); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		fail(w, http.StatusConflict, "stale_generation")
		return
	}
	if runRevision != campaignRevision {
		fail(w, http.StatusConflict, "stale_revision")
		return
	}
	if !a.workerFolderAllowed(campaignFolder) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	granted, err := editorialFolderGranted(ctx, tx, campaignWorker, campaignFolder, a.Store.Environment)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if !granted {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	if status == "ready" || status == "held" {
		identical := attempt == in.Attempt && status == in.Status
		if identical && status == "ready" {
			identical = in.Reason == "" && (!reason.Valid || reason.String == "")
		} else if identical && status == "held" {
			identical = reason.Valid && reason.String == in.Reason
		}
		if !identical {
			if attempt != in.Attempt {
				fail(w, http.StatusConflict, "stale_generation")
				return
			}
			fail(w, http.StatusConflict, "conflict")
			return
		}
		if err := tx.Commit(); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if status != "running" || attempt != in.Attempt || !unexpired {
		fail(w, http.StatusConflict, "stale_generation")
		return
	}

	var settleReason any
	if in.Status == "held" {
		settleReason = in.Reason
	}
	result, err := tx.ExecContext(ctx, `
		update editorial_run
		set status = $2, deadline = null, reason = $3,
			input = case when $2::text = 'held' and $3::text = 'stopped'
				then input || '{"resumeCheckpoint":true}'::jsonb else input end
		where id = $1 and worker_id = $4 and status = 'running'
			and attempt = $5 and revision = $6
			and deadline is not null and deadline > clock_timestamp()`,
		runID, in.Status, settleReason, campaignWorkerID, in.Attempt, campaignRevision,
	)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	affected, err := result.RowsAffected()
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if affected != 1 {
		if _, err := tx.ExecContext(ctx, `
			update editorial_run
			set status = 'held', deadline = null, reason = 'uncertain'
			where id = $1 and status = 'running'
				and (deadline is null or deadline <= clock_timestamp())`,
			runID,
		); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if err := tx.Commit(); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		fail(w, http.StatusConflict, "stale_generation")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a App) renewEditorialRun(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	if !a.authorizeWorker(w, r, ctx, tx) {
		return
	}
	var in editorial.LeaseRenewal
	if err := readJSON(w, r, &in); err != nil || in.Attempt < 1 {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}

	runID := r.PathValue("run")
	var campaignID string
	err = tx.QueryRowContext(ctx, `
		select campaign_id from editorial_run where id = $1`, runID,
	).Scan(&campaignID)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	campaignRevision, campaignWorker, campaignFolder, err := lockEditorialCampaign(ctx, tx, campaignID)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}

	var workerID, status, storedMode string
	var runRevision, attempt int64
	var expired, unexpired, stopRequested, rowManaged bool
	err = tx.QueryRowContext(ctx, `
		select worker_id, revision, status, attempt,
			case when input->>'mode' = 'model' then 'model' else '' end,
			(status = 'running' and (deadline is null or deadline <= clock_timestamp())),
			(status = 'running' and deadline is not null and deadline > clock_timestamp()),
			coalesce(stop_requested, false), (input ? 'recording')
		from editorial_run
		where id = $1 and campaign_id = $2
		for update`, runID, campaignID,
	).Scan(&workerID, &runRevision, &status, &attempt, &storedMode, &expired, &unexpired, &stopRequested, &rowManaged)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if workerID != campaignWorkerID || campaignWorker != campaignWorkerID {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	if storedMode != a.editorialModeName() {
		fail(w, http.StatusConflict, "conflict")
		return
	}
	if status == "running" && expired {
		if _, err := tx.ExecContext(ctx, `
			update editorial_run
			set status = 'held', deadline = null, reason = 'uncertain'
			where id = $1 and status = 'running'
				and (deadline is null or deadline <= clock_timestamp())`,
			runID,
		); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if err := tx.Commit(); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		fail(w, http.StatusConflict, "stale_generation")
		return
	}
	if runRevision != campaignRevision {
		fail(w, http.StatusConflict, "stale_revision")
		return
	}
	if !a.workerFolderAllowed(campaignFolder) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	granted, err := editorialFolderGranted(ctx, tx, campaignWorker, campaignFolder, a.Store.Environment)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if !granted {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	if status != "running" || attempt != in.Attempt || !unexpired {
		fail(w, http.StatusConflict, "stale_generation")
		return
	}

	result, err := tx.ExecContext(ctx, `
		update editorial_run
		set deadline = clock_timestamp() + ($2::int * interval '1 second')
		where id = $1 and worker_id = $3 and status = 'running'
			and attempt = $4 and revision = $5
			and deadline is not null and deadline > clock_timestamp()`,
		runID, editorialLeaseSeconds, campaignWorkerID, in.Attempt, campaignRevision,
	)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	affected, err := result.RowsAffected()
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if affected != 1 {
		if _, err := tx.ExecContext(ctx, `
			update editorial_run
			set status = 'held', deadline = null, reason = 'uncertain'
			where id = $1 and status = 'running'
				and (deadline is null or deadline <= clock_timestamp())`,
			runID,
		); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if err := tx.Commit(); err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		fail(w, http.StatusConflict, "stale_generation")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if stopRequested && rowManaged {
		w.Header().Set(editorial.StopHeader, editorial.StopHeaderValue)
	}
	w.WriteHeader(http.StatusNoContent)
}
