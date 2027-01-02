// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const campaignWorkerID = "fixture-worker"

type Campaign struct {
	ID       string       `json:"id"`
	Revision int64        `json:"revision"`
	Name     string       `json:"name"`
	FolderID string       `json:"folderId"`
	Cast     []CastMember `json:"cast"`
	Slot     Slot         `json:"slot"`
}

type CastMember struct {
	ID        string  `json:"id"`
	Character string  `json:"character"`
	DiscordID *string `json:"discordId"`
}

type Slot struct {
	ID              string `json:"id"`
	Number          int    `json:"number"`
	Date            string `json:"date"`
	Start           string `json:"start"`
	DurationMinutes int    `json:"durationMinutes"`
}

type apiError struct {
	status int
	code   string
}

func (e *apiError) Error() string { return e.code }

func invalidInput() error {
	return &apiError{status: http.StatusUnprocessableEntity, code: "invalid_request"}
}

func failSave(w http.ResponseWriter, err error) {
	var ae *apiError
	if errors.As(err, &ae) {
		fail(w, ae.status, ae.code)
		return
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		switch pg.ConstraintName {
		case "campaign_worker_id_folder_id_key":
			fail(w, http.StatusConflict, "folder_conflict")
		case "slot_id_key", "slot_pkey":
			fail(w, http.StatusConflict, "slot_conflict")
		default:
			fail(w, http.StatusUnprocessableEntity, "invalid_request")
		}
		return
	}
	fail(w, http.StatusInternalServerError, "internal_error")
}

func normalizeCampaign(c *Campaign, now time.Time) error {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" || len([]rune(c.Name)) > 200 {
		return invalidInput()
	}
	if c.FolderID == "" || len([]rune(c.FolderID)) > 128 {
		return invalidInput()
	}
	if len(c.Cast) < 1 || len(c.Cast) > 12 {
		return invalidInput()
	}
	castIDs := make(map[string]bool, len(c.Cast))
	characters := make(map[string]bool, len(c.Cast))
	discords := make(map[string]bool, len(c.Cast))
	for i := range c.Cast {
		m := &c.Cast[i]
		if m.ID != "" {
			if len([]rune(m.ID)) > 128 || castIDs[m.ID] {
				return invalidInput()
			}
			castIDs[m.ID] = true
		}
		m.Character = strings.TrimSpace(m.Character)
		if m.Character == "" || len([]rune(m.Character)) > 120 {
			return invalidInput()
		}
		key := strings.ToLower(m.Character)
		if characters[key] {
			return invalidInput()
		}
		characters[key] = true
		if m.DiscordID != nil {
			d := *m.DiscordID
			if len(d) < 17 || len(d) > 20 {
				return invalidInput()
			}
			for _, r := range d {
				if r < '0' || r > '9' {
					return invalidInput()
				}
			}
			if discords[d] {
				return invalidInput()
			}
			discords[d] = true
		}
	}
	if c.Slot.ID != "" && len([]rune(c.Slot.ID)) > 128 {
		return invalidInput()
	}
	if c.Slot.Number < 1 || c.Slot.Number > 100000 ||
		c.Slot.DurationMinutes < 1 || c.Slot.DurationMinutes > 1440 {
		return invalidInput()
	}
	date, err := time.Parse("2006-01-02", c.Slot.Date)
	if err != nil || date.Format("2006-01-02") != c.Slot.Date {
		return invalidInput()
	}
	start, err := time.Parse(time.RFC3339Nano, c.Slot.Start)
	if err != nil {
		return invalidInput()
	}
	start = start.UTC()
	if start.Format("2006-01-02") != c.Slot.Date {
		return invalidInput()
	}
	if start.Add(time.Duration(c.Slot.DurationMinutes) * time.Minute).After(now) {
		return invalidInput()
	}
	c.Slot.Date = date.Format("2006-01-02")
	c.Slot.Start = start.Format(time.RFC3339Nano)
	return nil
}

func checkFolder(ctx context.Context, tx *sql.Tx, environment, folderID, campaignID string, allowed []string) error {
	var label string
	err := tx.QueryRowContext(ctx, `
		select f.label
		from worker_folder f
		join worker w on w.id = f.worker_id
		where f.worker_id = $1 and f.id = $2 and w.environment = $3
			and f.id = ANY($4::text[])
		for update of f`,
		campaignWorkerID, folderID, environment, allowed,
	).Scan(&label)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !workerFolderMatchesDigest(environment, folderID, label)) {
		return &apiError{status: http.StatusUnprocessableEntity, code: "invalid_folder"}
	}
	if err != nil {
		return err
	}
	var existing string
	err = tx.QueryRowContext(ctx, `
		select id from campaign
		where worker_id = $1 and folder_id = $2 and id <> $3
		for update`,
		campaignWorkerID, folderID, campaignID,
	).Scan(&existing)
	if err == nil {
		return &apiError{status: http.StatusConflict, code: "folder_conflict"}
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return nil
}

func loadCampaign(ctx context.Context, tx *sql.Tx, campaignID, ownerID string) (Campaign, error) {
	var c Campaign
	var start time.Time
	err := tx.QueryRowContext(ctx, `
		select c.id, c.revision, c.name, c.folder_id,
		       s.id, s.number, s.date::text, s.start_at, s.duration_minutes
		from campaign c
		join slot s on s.campaign_id = c.id and s.m1_manual
		where c.id = $1 and c.owner_id = $2`,
		campaignID, ownerID,
	).Scan(&c.ID, &c.Revision, &c.Name, &c.FolderID,
		&c.Slot.ID, &c.Slot.Number, &c.Slot.Date, &start, &c.Slot.DurationMinutes)
	if err != nil {
		return Campaign{}, err
	}
	c.Slot.Start = start.UTC().Format(time.RFC3339Nano)

	rows, err := tx.QueryContext(ctx, `
		select id, character, discord_id
		from cast_member
		where campaign_id = $1
		order by lower(character), id`, campaignID)
	if err != nil {
		return Campaign{}, err
	}
	defer rows.Close()
	c.Cast = make([]CastMember, 0)
	for rows.Next() {
		var m CastMember
		var discord sql.NullString
		if err := rows.Scan(&m.ID, &m.Character, &discord); err != nil {
			return Campaign{}, err
		}
		if discord.Valid {
			v := discord.String
			m.DiscordID = &v
		}
		c.Cast = append(c.Cast, m)
	}
	if err := rows.Err(); err != nil {
		return Campaign{}, err
	}
	return c, nil
}

func sameDiscord(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func sameCast(a, b []CastMember) bool {
	if len(a) != len(b) {
		return false
	}
	byID := make(map[string]CastMember, len(a))
	for _, m := range a {
		byID[m.ID] = m
	}
	for _, m := range b {
		other, ok := byID[m.ID]
		if !ok || other.Character != m.Character || !sameDiscord(other.DiscordID, m.DiscordID) {
			return false
		}
	}
	return true
}

func sameSlot(a, b Slot) bool {
	return a.ID == b.ID &&
		a.Number == b.Number &&
		a.Date == b.Date &&
		a.Start == b.Start &&
		a.DurationMinutes == b.DurationMinutes
}

func discordParam(d *string) any {
	if d == nil {
		return nil
	}
	return *d
}

func ifMatchRevision(r *http.Request) (int64, bool) {
	values := r.Header.Values("If-Match")
	if len(values) != 1 {
		return 0, false
	}
	v := values[0]
	if len(v) < 3 || v[0] != '"' || v[len(v)-1] != '"' {
		return 0, false
	}
	inner := v[1 : len(v)-1]
	if inner == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(inner, 10, 64)
	if err != nil || n < 1 || strconv.FormatInt(n, 10) != inner {
		return 0, false
	}
	return n, true
}

func (a App) listCampaigns(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.authorize(w, r, true, false)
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

	rows, err := tx.QueryContext(ctx, `
		select c.id
		from campaign c
		where c.owner_id = $1
			and exists (
				select 1 from slot s
				where s.campaign_id = c.id and s.m1_manual
			)
		order by lower(c.name), c.id`, actor)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	var ids []string
	for rows.Next() {
		var campaignID string
		if err := rows.Scan(&campaignID); err != nil {
			_ = rows.Close()
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		ids = append(ids, campaignID)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	_ = rows.Close()

	out := make([]Campaign, 0, len(ids))
	for _, campaignID := range ids {
		c, err := loadCampaign(ctx, tx, campaignID, actor)
		if err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		out = append(out, c)
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, out)
}

func (a App) getCampaign(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.authorize(w, r, true, false)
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
	c, err := loadCampaign(ctx, tx, r.PathValue("id"), actor)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, c)
}

func (a App) createCampaign(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.authorize(w, r, true, true)
	if !ok {
		return
	}
	if a.hostedMode() {
		fail(w, http.StatusForbidden, "manual_campaign_disabled")
		return
	}
	var in Campaign
	if err := readJSON(w, r, &in); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	if err := normalizeCampaign(&in, time.Now().UTC()); err != nil {
		failSave(w, err)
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

	campaignID := id()
	if err := checkFolder(ctx, tx, a.Store.Environment, in.FolderID, campaignID, a.workerFolderIDs()); err != nil {
		failSave(w, err)
		return
	}
	if in.Slot.ID == "" {
		in.Slot.ID = id()
	}
	for i := range in.Cast {
		if in.Cast[i].ID == "" {
			in.Cast[i].ID = id()
		}
	}
	if _, err := tx.ExecContext(ctx, `
		insert into campaign (id, owner_id, name, revision, worker_id, folder_id, gm_id)
		values ($1, $2, $3, 1, $4, $5, $2)`,
		campaignID, actor, in.Name, campaignWorkerID, in.FolderID,
	); err != nil {
		failSave(w, err)
		return
	}
	for _, m := range in.Cast {
		if _, err := tx.ExecContext(ctx, `
			insert into cast_member (campaign_id, id, character, discord_id)
			values ($1, $2, $3, $4)`,
			campaignID, m.ID, m.Character, discordParam(m.DiscordID),
		); err != nil {
			failSave(w, err)
			return
		}
	}
	start, _ := time.Parse(time.RFC3339Nano, in.Slot.Start)
	if _, err := tx.ExecContext(ctx, `
		insert into slot (campaign_id, id, number, date, start_at, duration_minutes, m1_manual)
		values ($1, $2, $3, $4, $5, $6, true)`,
		campaignID, in.Slot.ID, in.Slot.Number, in.Slot.Date, start, in.Slot.DurationMinutes,
	); err != nil {
		failSave(w, err)
		return
	}
	if _, err := tx.ExecContext(ctx, `
		insert into audit (campaign_id, actor, action)
		values ($1, $2, 'campaign.created')`, campaignID, actor,
	); err != nil {
		failSave(w, err)
		return
	}
	out, err := loadCampaign(ctx, tx, campaignID, actor)
	if err != nil {
		failSave(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		failSave(w, err)
		return
	}
	send(w, http.StatusCreated, out)
}

func (a App) updateCampaign(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.authorize(w, r, true, true)
	if !ok {
		return
	}
	if a.hostedMode() {
		fail(w, http.StatusForbidden, "manual_campaign_disabled")
		return
	}
	var in Campaign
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

	campaignID := r.PathValue("id")
	var lockedRevision int64
	err = tx.QueryRowContext(ctx, `
		select revision from campaign
		where id = $1 and owner_id = $2
		for update`, campaignID, actor,
	).Scan(&lockedRevision)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		failSave(w, err)
		return
	}
	expected, ok := ifMatchRevision(r)
	if !ok {
		fail(w, http.StatusUnprocessableEntity, "invalid_if_match")
		return
	}
	if expected != lockedRevision {
		fail(w, http.StatusConflict, "stale_revision")
		return
	}
	if err := normalizeCampaign(&in, time.Now().UTC()); err != nil {
		failSave(w, err)
		return
	}
	current, err := loadCampaign(ctx, tx, campaignID, actor)
	if err != nil {
		failSave(w, err)
		return
	}
	if err := checkFolder(ctx, tx, a.Store.Environment, in.FolderID, campaignID, a.workerFolderIDs()); err != nil {
		failSave(w, err)
		return
	}

	existing := make(map[string]CastMember, len(current.Cast))
	for _, m := range current.Cast {
		existing[m.ID] = m
	}
	inputIDs := make(map[string]bool, len(in.Cast))
	for i := range in.Cast {
		if in.Cast[i].ID == "" {
			in.Cast[i].ID = id()
		} else if _, exists := existing[in.Cast[i].ID]; !exists {
			failSave(w, invalidInput())
			return
		}
		if inputIDs[in.Cast[i].ID] {
			failSave(w, invalidInput())
			return
		}
		inputIDs[in.Cast[i].ID] = true
	}
	if current.Slot.ID != "" {
		if in.Slot.ID == "" {
			in.Slot.ID = current.Slot.ID
		} else if in.Slot.ID != current.Slot.ID {
			failSave(w, invalidInput())
			return
		}
	} else if in.Slot.ID == "" {
		in.Slot.ID = id()
	}

	changed := current.Name != in.Name ||
		current.FolderID != in.FolderID ||
		!sameCast(current.Cast, in.Cast) ||
		!sameSlot(current.Slot, in.Slot)
	if !changed {
		if err := tx.Commit(); err != nil {
			failSave(w, err)
			return
		}
		send(w, http.StatusOK, current)
		return
	}

	newRevision := lockedRevision + 1
	if _, err := tx.ExecContext(ctx, `
		update campaign set name = $1, folder_id = $2, revision = $3
		where id = $4 and owner_id = $5`,
		in.Name, in.FolderID, newRevision, campaignID, actor,
	); err != nil {
		failSave(w, err)
		return
	}
	for oldID := range existing {
		if !inputIDs[oldID] {
			if _, err := tx.ExecContext(ctx, `
				delete from cast_member where campaign_id = $1 and id = $2`,
				campaignID, oldID,
			); err != nil {
				failSave(w, err)
				return
			}
		}
	}
	for _, m := range in.Cast {
		if _, exists := existing[m.ID]; exists {
			_, err = tx.ExecContext(ctx, `
				update cast_member set character = $1, discord_id = $2
				where campaign_id = $3 and id = $4`,
				m.Character, discordParam(m.DiscordID), campaignID, m.ID,
			)
		} else {
			_, err = tx.ExecContext(ctx, `
				insert into cast_member (campaign_id, id, character, discord_id)
				values ($1, $2, $3, $4)`,
				campaignID, m.ID, m.Character, discordParam(m.DiscordID),
			)
		}
		if err != nil {
			failSave(w, err)
			return
		}
	}
	start, _ := time.Parse(time.RFC3339Nano, in.Slot.Start)
	res, err := tx.ExecContext(ctx, `
		update slot set number = $1, date = $2, start_at = $3, duration_minutes = $4
		where campaign_id = $5 and id = $6 and m1_manual`,
		in.Slot.Number, in.Slot.Date, start, in.Slot.DurationMinutes,
		campaignID, in.Slot.ID,
	)
	if err != nil {
		failSave(w, err)
		return
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		failSave(w, err)
		return
	}
	if _, err := tx.ExecContext(ctx, `
		insert into audit (campaign_id, actor, action)
		values ($1, $2, 'campaign.updated')`, campaignID, actor,
	); err != nil {
		failSave(w, err)
		return
	}
	out, err := loadCampaign(ctx, tx, campaignID, actor)
	if err != nil {
		failSave(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		failSave(w, err)
		return
	}
	send(w, http.StatusOK, out)
}

func (a App) listFolders(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.authorize(w, r, true, false); !ok {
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

	type folderView struct {
		ID    string `json:"id"`
		Label string `json:"label"`
	}
	type workerView struct {
		ID       string `json:"id"`
		Online   bool   `json:"online"`
		LastSeen string `json:"lastSeen"`
	}
	out := struct {
		Worker  *workerView  `json:"worker"`
		Folders []folderView `json:"folders"`
	}{Folders: []folderView{}}

	var worker workerView
	var lastSeen sql.NullTime
	err = tx.QueryRowContext(ctx, `
		select w.id,
			w.last_seen > now() - interval '8 seconds'
				and exists (
					select 1
					from worker_folder f
					where f.worker_id = w.id
				),
			nullif(w.last_seen, '-infinity'::timestamptz)
		from worker w
		where w.id = $1 and w.environment = $2`,
		campaignWorkerID, a.Store.Environment,
	).Scan(&worker.ID, &worker.Online, &lastSeen)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if err == nil {
		if lastSeen.Valid {
			worker.LastSeen = lastSeen.Time.UTC().Format(time.RFC3339Nano)
		}
		out.Worker = &worker
		rows, err := tx.QueryContext(ctx, `
			select f.id, f.label
			from worker_folder f
			join worker w on w.id = f.worker_id
			where f.worker_id = $1 and w.environment = $2
				and f.id = ANY($3::text[])
			order by f.label, f.id`,
			campaignWorkerID, a.Store.Environment, a.workerFolderIDs(),
		)
		if err != nil {
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		for rows.Next() {
			var f folderView
			if err := rows.Scan(&f.ID, &f.Label); err != nil {
				_ = rows.Close()
				fail(w, http.StatusInternalServerError, "internal_error")
				return
			}
			if !a.workerFolderAllowed(f.ID) || !workerFolderMatchesDigest(a.Store.Environment, f.ID, f.Label) {
				continue
			}
			out.Folders = append(out.Folders, f)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			fail(w, http.StatusInternalServerError, "internal_error")
			return
		}
		_ = rows.Close()
		if len(out.Folders) == 0 {
			worker.Online = false
		}
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "internal_error")
		return
	}
	send(w, http.StatusOK, out)
}
