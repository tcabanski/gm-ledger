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

	"github.com/jackc/pgx/v5/pgconn"
)

const scheduleCastColumns = `
	id, character, discord_id, discord_name, real_name, is_gm,
	companions::text, retired_at`

type scheduleCastCompanion struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

type scheduleCastMember struct {
	ID          string                  `json:"id"`
	Character   string                  `json:"character"`
	DiscordID   *string                 `json:"discordId"`
	DiscordName *string                 `json:"discordName"`
	RealName    *string                 `json:"realName"`
	IsGM        bool                    `json:"is_gm"`
	Companions  []scheduleCastCompanion `json:"companions"`
	Retired     bool                    `json:"retired"`
	RetiredAt   *string                 `json:"retiredAt"`
}

type scheduleCastResult struct {
	scheduleCastMember
	Revision int64 `json:"revision"`
}

type scheduleCastText struct {
	set   bool
	value *string
}

func (o *scheduleCastText) UnmarshalJSON(data []byte) error {
	o.set = true
	if strings.TrimSpace(string(data)) == "null" {
		o.value = nil
		return nil
	}
	var value string
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	o.value = &value
	return nil
}

type scheduleCastCompanions struct {
	set   bool
	value []scheduleCastCompanion
}

func decodeScheduleCastCompanions(data []byte) ([]scheduleCastCompanion, error) {
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	out := make([]scheduleCastCompanion, 0, len(raw))
	for _, item := range raw {
		trimmed := strings.TrimSpace(string(item))
		if strings.HasPrefix(trimmed, `"`) {
			var name string
			if err := json.Unmarshal(item, &name); err != nil {
				return nil, err
			}
			out = append(out, scheduleCastCompanion{Type: "Other", Name: name})
			continue
		}
		if !strings.HasPrefix(trimmed, "{") {
			return nil, errors.New("ledger: invalid companion")
		}
		var companion scheduleCastCompanion
		if err := json.Unmarshal(item, &companion); err != nil {
			return nil, err
		}
		out = append(out, companion)
	}
	return out, nil
}

func (o *scheduleCastCompanions) UnmarshalJSON(data []byte) error {
	o.set = true
	raw := strings.TrimSpace(string(data))
	if !strings.HasPrefix(raw, "[") {
		return errors.New("ledger: companions must be a JSON array")
	}
	value, err := decodeScheduleCastCompanions(data)
	if err != nil {
		return err
	}
	o.value = value
	return nil
}

type scheduleCastInput struct {
	ID               *string                `json:"id"`
	Character        *string                `json:"character"`
	DiscordID        scheduleCastText       `json:"discordId"`
	DiscordName      scheduleCastText       `json:"discordName"`
	RealName         scheduleCastText       `json:"realName"`
	IsGM             *bool                  `json:"is_gm"`
	IsGMAlias        *bool                  `json:"isGm"`
	Companions       scheduleCastCompanions `json:"companions"`
	Retired          *bool                  `json:"retired"`
	Retire           *bool                  `json:"retire"`
	Active           *bool                  `json:"active"`
	RetiredAt        json.RawMessage        `json:"retiredAt"`
	Revision         *int64                 `json:"revision"`
	ExpectedRevision *int64                 `json:"expectedRevision"`
}

type scheduleCastPatch struct {
	idSet          bool
	id             string
	characterSet   bool
	character      string
	discordIDSet   bool
	discordID      *string
	discordNameSet bool
	discordName    *string
	realNameSet    bool
	realName       *string
	companionsSet  bool
	companions     []scheduleCastCompanion
	isGMSet        bool
	isGM           bool
	retireSet      bool
	retire         bool
	revision       *int64
}

func (p scheduleCastPatch) hasMutableFields() bool {
	return p.characterSet || p.discordIDSet || p.discordNameSet ||
		p.realNameSet || p.companionsSet
}

func normalizeCastOptionalText(in scheduleCastText, max int) (bool, *string, error) {
	if !in.set {
		return false, nil, nil
	}
	if in.value == nil {
		return true, nil, nil
	}
	value := strings.TrimSpace(*in.value)
	if value == "" {
		return true, nil, nil
	}
	if len([]rune(value)) > max {
		return false, nil, invalidInput()
	}
	return true, &value, nil
}

func normalizeCastCompanions(in scheduleCastCompanions) (bool, []scheduleCastCompanion, error) {
	if !in.set {
		return false, nil, nil
	}
	if len(in.value) > 30 {
		return false, nil, invalidInput()
	}
	out := make([]scheduleCastCompanion, 0, len(in.value))
	for _, raw := range in.value {
		name := strings.TrimSpace(raw.Name)
		typeName := strings.TrimSpace(raw.Type)
		switch typeName {
		case "Familiar", "Animal Companion", "Eidolon", "Other":
		default:
			return false, nil, invalidInput()
		}
		if name == "" || len([]rune(name)) > 120 {
			return false, nil, invalidInput()
		}
		out = append(out, scheduleCastCompanion{Type: typeName, Name: name})
	}
	return true, out, nil
}

func (in scheduleCastInput) inputRevision() (*int64, error) {
	if in.Revision != nil && in.ExpectedRevision != nil && *in.Revision != *in.ExpectedRevision {
		return nil, invalidInput()
	}
	if in.Revision != nil {
		return in.Revision, nil
	}
	return in.ExpectedRevision, nil
}

func (in scheduleCastInput) inputRetire() (bool, bool, error) {
	var flags []bool
	if in.Retired != nil {
		flags = append(flags, *in.Retired)
	}
	if in.Retire != nil {
		flags = append(flags, *in.Retire)
	}
	if in.Active != nil {
		flags = append(flags, !*in.Active)
	}
	if len(in.RetiredAt) > 0 {
		raw := strings.TrimSpace(string(in.RetiredAt))
		switch raw {
		case "null", "false":
			flags = append(flags, false)
		case "true":
			flags = append(flags, true)
		default:
			if !strings.HasPrefix(raw, "\"") {
				return false, false, invalidInput()
			}
			var value string
			if err := json.Unmarshal(in.RetiredAt, &value); err != nil {
				return false, false, invalidInput()
			}
			flags = append(flags, strings.TrimSpace(value) != "")
		}
	}
	if len(flags) == 0 {
		return false, false, nil
	}
	for _, flag := range flags[1:] {
		if flag != flags[0] {
			return false, false, invalidInput()
		}
	}
	return flags[0], true, nil
}

func parseScheduleCastInput(in scheduleCastInput, create bool) (scheduleCastPatch, error) {
	var patch scheduleCastPatch
	if in.ID != nil {
		value := strings.TrimSpace(*in.ID)
		if value == "" || len([]rune(value)) > 128 {
			return patch, invalidInput()
		}
		patch.idSet = true
		patch.id = value
	} else if !create {
		patch.idSet = false
	}
	if in.Character != nil {
		value := strings.TrimSpace(*in.Character)
		if value == "" || len([]rune(value)) > 120 {
			return patch, invalidInput()
		}
		patch.characterSet = true
		patch.character = value
	} else if create {
		return patch, invalidInput()
	}
	var err error
	if patch.discordIDSet, patch.discordID, err = normalizeCastOptionalText(in.DiscordID, 64); err != nil {
		return patch, err
	}
	if patch.discordNameSet, patch.discordName, err = normalizeCastOptionalText(in.DiscordName, 120); err != nil {
		return patch, err
	}
	if patch.realNameSet, patch.realName, err = normalizeCastOptionalText(in.RealName, 120); err != nil {
		return patch, err
	}
	if patch.companionsSet, patch.companions, err = normalizeCastCompanions(in.Companions); err != nil {
		return patch, err
	}
	if in.IsGM != nil {
		patch.isGMSet = true
		patch.isGM = *in.IsGM
	}
	if in.IsGMAlias != nil {
		if patch.isGMSet && patch.isGM != *in.IsGMAlias {
			return patch, invalidInput()
		}
		patch.isGMSet = true
		patch.isGM = *in.IsGMAlias
	}
	if patch.retireSet, patch.retire, err = in.inputRetire(); err != nil {
		return patch, err
	}
	if patch.revision, err = in.inputRevision(); err != nil {
		return patch, err
	}
	return patch, nil
}

func scanScheduleCastMember(s scheduleScanner) (scheduleCastMember, error) {
	var m scheduleCastMember
	var discordID, discordName, realName sql.NullString
	var companions string
	var retiredAt sql.NullTime
	if err := s.Scan(
		&m.ID, &m.Character, &discordID, &discordName, &realName,
		&m.IsGM, &companions, &retiredAt,
	); err != nil {
		return scheduleCastMember{}, err
	}
	if discordID.Valid {
		value := discordID.String
		m.DiscordID = &value
	}
	if discordName.Valid {
		value := discordName.String
		m.DiscordName = &value
	}
	if realName.Valid {
		value := realName.String
		m.RealName = &value
	}
	m.Companions = make([]scheduleCastCompanion, 0)
	if strings.TrimSpace(companions) != "" {
		decoded, err := decodeScheduleCastCompanions([]byte(companions))
		if err != nil {
			return scheduleCastMember{}, err
		}
		m.Companions = decoded
	}
	if m.Companions == nil {
		m.Companions = make([]scheduleCastCompanion, 0)
	}
	if retiredAt.Valid {
		m.Retired = true
		value := retiredAt.Time.UTC().Format(time.RFC3339Nano)
		m.RetiredAt = &value
	}
	return m, nil
}

func loadScheduleCastMember(ctx context.Context, tx *sql.Tx, campaignID, memberID string) (scheduleCastMember, error) {
	m, err := scanScheduleCastMember(tx.QueryRowContext(ctx, `
		select `+scheduleCastColumns+`
		from cast_member
		where campaign_id = $1 and id = $2`, campaignID, memberID))
	if errors.Is(err, sql.ErrNoRows) {
		return scheduleCastMember{}, &apiError{status: http.StatusNotFound, code: "not_found"}
	}
	return m, err
}

func listScheduleCast(ctx context.Context, tx *sql.Tx, campaignID string) ([]scheduleCastMember, error) {
	rows, err := tx.QueryContext(ctx, `
		select `+scheduleCastColumns+`
		from cast_member
		where campaign_id = $1
		order by (retired_at is not null), lower(character), id`, campaignID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]scheduleCastMember, 0)
	for rows.Next() {
		m, err := scanScheduleCastMember(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func ensureScheduleCastUnique(ctx context.Context, tx *sql.Tx, campaignID, memberID, character string, discordID, discordName *string) error {
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `
		select exists (
			select 1 from cast_member
			where campaign_id = $1 and retired_at is null
				and id <> $2 and lower(character) = lower($3)
		)`, campaignID, memberID, character).Scan(&duplicate); err != nil {
		return err
	}
	if duplicate {
		return scheduleConflict("cast_conflict")
	}
	if discordID != nil {
		if err := tx.QueryRowContext(ctx, `
			select exists (
				select 1 from cast_member
				where campaign_id = $1 and retired_at is null
					and id <> $2 and discord_id is not null
					and lower(discord_id) = lower($3)
			)`, campaignID, memberID, *discordID).Scan(&duplicate); err != nil {
			return err
		}
		if duplicate {
			return scheduleConflict("cast_conflict")
		}
	}
	if discordName != nil {
		if err := tx.QueryRowContext(ctx, `
			select exists (
				select 1 from cast_member
				where campaign_id = $1 and retired_at is null
					and id <> $2 and discord_name is not null
					and lower(discord_name) = lower($3)
			)`, campaignID, memberID, *discordName).Scan(&duplicate); err != nil {
			return err
		}
		if duplicate {
			return scheduleConflict("cast_conflict")
		}
	}
	return nil
}

func scheduleM1Campaign(ctx context.Context, tx *sql.Tx, campaignID string) (bool, error) {
	var m1 bool
	err := tx.QueryRowContext(ctx, `
		select exists (
			select 1 from slot where campaign_id = $1 and m1_manual
		) or exists (
			select 1 from campaign
			where id = $1 and (worker_id is not null or folder_id is not null)
		)`, campaignID).Scan(&m1)
	return m1, err
}

// syncScheduleGMCast keeps exactly one active managed GM seat aligned with the
// campaign gm_id. M1 campaigns keep their manual cast untouched.
func syncScheduleGMCast(ctx context.Context, tx *sql.Tx, campaignID, gmID string) error {
	m1, err := scheduleM1Campaign(ctx, tx, campaignID)
	if err != nil || m1 {
		return err
	}
	var accountName string
	if err := tx.QueryRowContext(ctx,
		`select name from account where id = $1`, gmID,
	).Scan(&accountName); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return invalidInput()
		}
		return err
	}
	accountName = strings.TrimSpace(accountName)
	if len([]rune(accountName)) > 120 {
		accountName = string([]rune(accountName)[:120])
	}
	if accountName == "" {
		accountName = "GM"
	}

	var seatID string
	err = tx.QueryRowContext(ctx, `
		select id from cast_member
		where campaign_id = $1 and is_gm and retired_at is null
		for update`, campaignID).Scan(&seatID)
	if errors.Is(err, sql.ErrNoRows) {
		var duplicate bool
		if err := tx.QueryRowContext(ctx, `
			select exists (
				select 1 from cast_member
				where campaign_id = $1 and retired_at is null
					and discord_id is not null and lower(discord_id) = lower($2)
			)`, campaignID, gmID).Scan(&duplicate); err != nil {
			return err
		}
		if duplicate {
			return scheduleConflict("cast_conflict")
		}
		_, err = tx.ExecContext(ctx, `
			insert into cast_member (
				campaign_id, id, character, discord_id, real_name, is_gm, companions
			) values ($1, $2, 'GM', $3, $4, true, '[]'::jsonb)`,
			campaignID, id(), gmID, accountName)
		return err
	}
	if err != nil {
		return err
	}
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `
		select exists (
			select 1 from cast_member
			where campaign_id = $1 and retired_at is null and id <> $2
				and discord_id is not null and lower(discord_id) = lower($3)
		)`, campaignID, seatID, gmID).Scan(&duplicate); err != nil {
		return err
	}
	if duplicate {
		return scheduleConflict("cast_conflict")
	}
	_, err = tx.ExecContext(ctx, `
		update cast_member
		set discord_id = $1, real_name = $2
		where campaign_id = $3 and id = $4`, gmID, accountName, campaignID, seatID)
	return err
}

func failCast(w http.ResponseWriter, err error) {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		fail(w, http.StatusConflict, "cast_conflict")
		return
	}
	failSchedule(w, err)
}

func castExpectedRevision(r *http.Request, bodyRevision *int64) (int64, bool) {
	if len(r.Header.Values("If-Match")) > 0 {
		expected, ok := ifMatchRevision(r)
		if !ok {
			return 0, false
		}
		if bodyRevision != nil && (*bodyRevision < 1 || *bodyRevision != expected) {
			return 0, false
		}
		return expected, true
	}
	if bodyRevision == nil || *bodyRevision < 1 {
		return 0, false
	}
	return *bodyRevision, true
}

func (a App) beginCastTx(w http.ResponseWriter, r *http.Request, actor sessionInfo, mode string, bodyRevision *int64, checkRevision bool) (*scheduleTx, bool) {
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		cancel()
		fail(w, http.StatusInternalServerError, "internal_error")
		return nil, false
	}
	c, err := lockScheduleCampaign(ctx, tx, r.PathValue("id"), actor, mode)
	if err != nil {
		_ = tx.Rollback()
		cancel()
		failSchedule(w, err)
		return nil, false
	}
	if checkRevision {
		expected, ok := castExpectedRevision(r, bodyRevision)
		if !ok {
			_ = tx.Rollback()
			cancel()
			fail(w, http.StatusUnprocessableEntity, "invalid_if_match")
			return nil, false
		}
		if expected != c.Revision {
			_ = tx.Rollback()
			cancel()
			fail(w, http.StatusConflict, "stale_revision")
			return nil, false
		}
	}
	return &scheduleTx{
		ctx:      ctx,
		cancel:   cancel,
		tx:       tx,
		campaign: c,
		now:      time.Now().UTC(),
	}, true
}

func (a App) mountScheduleCast(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/scheduler/campaigns/{id}/cast", a.getScheduleCast)
	mux.HandleFunc("POST /api/scheduler/campaigns/{id}/cast", a.createScheduleCast)
	mux.HandleFunc("PATCH /api/scheduler/campaigns/{id}/cast/{member}", a.patchScheduleCast)
}

func (a App) getScheduleCast(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, false)
	if !ok {
		return
	}
	st, ok := a.beginCastTx(w, r, actor, scheduleModeRead, nil, false)
	if !ok {
		return
	}
	defer st.close()
	cast, err := listScheduleCast(st.ctx, st.tx, st.campaign.ID)
	if err != nil {
		failCast(w, err)
		return
	}
	st.commit(w, http.StatusOK, cast)
}

func (a App) createScheduleCast(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	var in scheduleCastInput
	if err := readJSON(w, r, &in); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	patch, err := parseScheduleCastInput(in, true)
	if err != nil {
		failCast(w, err)
		return
	}
	st, ok := a.beginCastTx(w, r, actor, scheduleModeMetadata, patch.revision, true)
	if !ok {
		return
	}
	defer st.close()
	if patch.isGMSet && patch.isGM {
		failSchedule(w, scheduleConflict("gm_reserved"))
		return
	}
	m1, err := scheduleM1Campaign(st.ctx, st.tx, st.campaign.ID)
	if err != nil {
		failCast(w, err)
		return
	}
	if m1 || st.campaign.Status == "ended" {
		failSchedule(w, scheduleConflict("invalid_transition"))
		return
	}
	memberID := id()
	if patch.idSet {
		memberID = patch.id
		var exists bool
		if err := st.tx.QueryRowContext(st.ctx, `
			select exists (
				select 1 from cast_member
				where campaign_id = $1 and id = $2
			)`, st.campaign.ID, memberID).Scan(&exists); err != nil {
			failCast(w, err)
			return
		}
		if exists {
			failSchedule(w, scheduleConflict("cast_conflict"))
			return
		}
	}
	if err := ensureScheduleCastUnique(
		st.ctx, st.tx, st.campaign.ID, memberID,
		patch.character, patch.discordID, patch.discordName,
	); err != nil {
		failCast(w, err)
		return
	}
	companions := []scheduleCastCompanion{}
	if patch.companionsSet {
		companions = patch.companions
	}
	companionsJSON, err := json.Marshal(companions)
	if err != nil {
		failCast(w, err)
		return
	}
	if _, err := st.tx.ExecContext(st.ctx, `
		insert into cast_member (
			campaign_id, id, character, discord_id, discord_name,
			real_name, is_gm, companions
		) values ($1, $2, $3, $4, $5, $6, false, $7::jsonb)`,
		st.campaign.ID, memberID, patch.character,
		discordParam(patch.discordID), discordParam(patch.discordName),
		discordParam(patch.realName), string(companionsJSON),
	); err != nil {
		failCast(w, err)
		return
	}
	updated, err := bumpScheduleCampaignRevision(st)
	if err != nil {
		failCast(w, err)
		return
	}
	if err := a.enforceHostedEditReadiness(st); err != nil {
		failCast(w, err)
		return
	}
	if err := recordScheduleAudit(st.ctx, st.tx, st.campaign.ID, actor, "cast.created"); err != nil {
		failCast(w, err)
		return
	}
	member, err := loadScheduleCastMember(st.ctx, st.tx, st.campaign.ID, memberID)
	if err != nil {
		failCast(w, err)
		return
	}
	st.commit(w, http.StatusCreated, scheduleCastResult{
		scheduleCastMember: member,
		Revision:           updated.Revision,
	})
}

func sameCastOptional(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func sameCastCompanions(a, b []scheduleCastCompanion) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (a App) patchScheduleCast(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	var in scheduleCastInput
	if err := readJSON(w, r, &in); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	patch, err := parseScheduleCastInput(in, false)
	if err != nil {
		failCast(w, err)
		return
	}
	st, ok := a.beginCastTx(w, r, actor, scheduleModeMetadata, patch.revision, true)
	if !ok {
		return
	}
	defer st.close()
	if patch.isGMSet && patch.isGM {
		failSchedule(w, scheduleConflict("gm_reserved"))
		return
	}
	m1, err := scheduleM1Campaign(st.ctx, st.tx, st.campaign.ID)
	if err != nil {
		failCast(w, err)
		return
	}
	if m1 || st.campaign.Status == "ended" {
		failSchedule(w, scheduleConflict("invalid_transition"))
		return
	}
	memberID := r.PathValue("member")
	if patch.idSet && patch.id != memberID {
		failSchedule(w, invalidInput())
		return
	}
	current, err := loadScheduleCastMember(st.ctx, st.tx, st.campaign.ID, memberID)
	if err != nil {
		failCast(w, err)
		return
	}
	if current.IsGM {
		failSchedule(w, scheduleConflict("gm_reserved"))
		return
	}
	if current.Retired {
		if patch.hasMutableFields() || (patch.retireSet && !patch.retire) {
			failSchedule(w, scheduleConflict("invalid_transition"))
			return
		}
		st.commit(w, http.StatusOK, scheduleCastResult{
			scheduleCastMember: current,
			Revision:           st.campaign.Revision,
		})
		return
	}
	character := current.Character
	if patch.characterSet {
		character = patch.character
	}
	discordID := current.DiscordID
	if patch.discordIDSet {
		discordID = patch.discordID
	}
	discordName := current.DiscordName
	if patch.discordNameSet {
		discordName = patch.discordName
	}
	realName := current.RealName
	if patch.realNameSet {
		realName = patch.realName
	}
	companions := current.Companions
	if patch.companionsSet {
		companions = patch.companions
	}
	if companions == nil {
		companions = []scheduleCastCompanion{}
	}
	retire := patch.retireSet && patch.retire
	changed := character != current.Character ||
		!sameCastOptional(discordID, current.DiscordID) ||
		!sameCastOptional(discordName, current.DiscordName) ||
		!sameCastOptional(realName, current.RealName) ||
		!sameCastCompanions(companions, current.Companions) ||
		retire
	if !changed {
		st.commit(w, http.StatusOK, scheduleCastResult{
			scheduleCastMember: current,
			Revision:           st.campaign.Revision,
		})
		return
	}
	if !retire {
		if err := ensureScheduleCastUnique(
			st.ctx, st.tx, st.campaign.ID, memberID,
			character, discordID, discordName,
		); err != nil {
			failCast(w, err)
			return
		}
	}
	companionsJSON, err := json.Marshal(companions)
	if err != nil {
		failCast(w, err)
		return
	}
	if retire {
		_, err = st.tx.ExecContext(st.ctx, `
			update cast_member
			set character = $1, discord_id = $2, discord_name = $3,
				real_name = $4, companions = $5::jsonb, retired_at = $6
			where campaign_id = $7 and id = $8 and retired_at is null`,
			character, discordParam(discordID), discordParam(discordName),
			discordParam(realName), string(companionsJSON), st.now,
			st.campaign.ID, memberID)
	} else {
		_, err = st.tx.ExecContext(st.ctx, `
			update cast_member
			set character = $1, discord_id = $2, discord_name = $3,
				real_name = $4, companions = $5::jsonb
			where campaign_id = $6 and id = $7 and retired_at is null`,
			character, discordParam(discordID), discordParam(discordName),
			discordParam(realName), string(companionsJSON),
			st.campaign.ID, memberID)
	}
	if err != nil {
		failCast(w, err)
		return
	}
	updated, err := bumpScheduleCampaignRevision(st)
	if err != nil {
		failCast(w, err)
		return
	}
	if err := a.enforceHostedEditReadiness(st); err != nil {
		failCast(w, err)
		return
	}
	action := "cast.updated"
	if retire {
		action = "cast.retired"
	}
	if err := recordScheduleAudit(st.ctx, st.tx, st.campaign.ID, actor, action); err != nil {
		failCast(w, err)
		return
	}
	member, err := loadScheduleCastMember(st.ctx, st.tx, st.campaign.ID, memberID)
	if err != nil {
		failCast(w, err)
		return
	}
	st.commit(w, http.StatusOK, scheduleCastResult{
		scheduleCastMember: member,
		Revision:           updated.Revision,
	})
}
