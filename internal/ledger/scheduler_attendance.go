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
	attendanceReasonMax = 2000
	attendanceNotesMax  = 10000
)

type AttendanceRequest struct {
	CampaignID       *string `json:"campaignId"`
	SlotID           *string `json:"slotId"`
	CastMemberID     string  `json:"castMemberId"`
	MemberID         string  `json:"memberId"`
	CastID           string  `json:"castId"`
	Character        *string `json:"character"`
	Status           *string `json:"status"`
	Out              *bool   `json:"out"`
	In               *bool   `json:"in"`
	Attending        *bool   `json:"attending"`
	Present          *bool   `json:"present"`
	Reason           *string `json:"reason"`
	PrivateReason    *string `json:"privateReason"`
	Shared           *bool   `json:"shared"`
	Share            *bool   `json:"share"`
	ShareReason      *bool   `json:"shareReason"`
	ReasonShared     *bool   `json:"reasonShared"`
	Private          *bool   `json:"private"`
	ReasonPrivate    *bool   `json:"reasonPrivate"`
	Notes            *string `json:"notes"`
	GMNotes          *string `json:"gmNotes"`
	PrivateNotes     *string `json:"privateNotes"`
	Revision         *int64  `json:"revision"`
	ExpectedRevision *int64  `json:"expectedRevision"`
	UpdatedAt        *string `json:"updatedAt"`
}

type AttendanceRecord struct {
	CampaignID    string  `json:"campaignId"`
	SlotID        string  `json:"slotId"`
	CastMemberID  string  `json:"castMemberId"`
	Character     string  `json:"character"`
	Status        string  `json:"status"`
	In            bool    `json:"in"`
	Out           bool    `json:"out"`
	Attending     bool    `json:"attending"`
	Reason        *string `json:"reason"`
	PrivateReason *string `json:"privateReason,omitempty"`
	Shared        bool    `json:"shared"`
	Private       bool    `json:"private"`
	Notes         *string `json:"notes,omitempty"`
	UpdatedAt     *string `json:"updatedAt,omitempty"`
}

type AttendanceResult struct {
	AttendanceRecord
	Revision int64 `json:"revision"`
}

type attendanceRow struct {
	status         string
	sharedReason   sql.NullString
	privateReason  sql.NullString
	reasonAuthorID sql.NullString
	reasonShared   bool
	notes          sql.NullString
	updatedBy      sql.NullString
	updatedAt      time.Time
}

type attendanceChange struct {
	statusSet bool
	status    string
	reasonSet bool
	reason    string
	sharedSet bool
	shared    bool
	notesSet  bool
	notes     string
}

func attendanceNullString(value string) sql.NullString {
	if value == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: value, Valid: true}
}

func sameAttendanceNull(a, b sql.NullString) bool {
	if a.Valid != b.Valid {
		return false
	}
	return !a.Valid || a.String == b.String
}

func parseAttendanceChange(in AttendanceRequest) (attendanceChange, error) {
	var out attendanceChange
	var statuses []string
	addStatusString := func(raw *string) error {
		if raw == nil {
			return nil
		}
		value := strings.ToLower(strings.TrimSpace(*raw))
		if value != "in" && value != "out" {
			return invalidInput()
		}
		statuses = append(statuses, value)
		return nil
	}
	addStatusBool := func(raw *bool, trueMeansIn bool) {
		if raw == nil {
			return
		}
		value := "out"
		if *raw == trueMeansIn {
			value = "in"
		}
		statuses = append(statuses, value)
	}
	if err := addStatusString(in.Status); err != nil {
		return out, err
	}
	addStatusBool(in.Out, false)
	addStatusBool(in.In, true)
	addStatusBool(in.Attending, true)
	addStatusBool(in.Present, true)
	if len(statuses) > 0 {
		for _, value := range statuses[1:] {
			if value != statuses[0] {
				return out, invalidInput()
			}
		}
		out.statusSet = true
		out.status = statuses[0]
	}

	var sharedValues []bool
	addShared := func(raw *bool, invert bool) {
		if raw == nil {
			return
		}
		value := *raw
		if invert {
			value = !value
		}
		sharedValues = append(sharedValues, value)
	}
	addShared(in.Shared, false)
	addShared(in.Share, false)
	addShared(in.ShareReason, false)
	addShared(in.ReasonShared, false)
	addShared(in.Private, true)
	addShared(in.ReasonPrivate, true)

	if in.Reason != nil {
		out.reasonSet = true
		out.reason = *in.Reason
	}
	if in.PrivateReason != nil {
		if out.reasonSet && *in.PrivateReason != out.reason {
			return out, invalidInput()
		}
		out.reasonSet = true
		out.reason = *in.PrivateReason
		if len(sharedValues) == 0 {
			sharedValues = append(sharedValues, false)
		}
	}
	if len(sharedValues) > 0 {
		for _, value := range sharedValues[1:] {
			if value != sharedValues[0] {
				return out, invalidInput()
			}
		}
		out.sharedSet = true
		out.shared = sharedValues[0]
	}

	var notesSeen bool
	setNotes := func(raw *string) error {
		if raw == nil {
			return nil
		}
		if notesSeen && *raw != out.notes {
			return invalidInput()
		}
		notesSeen = true
		out.notesSet = true
		out.notes = *raw
		return nil
	}
	if err := setNotes(in.Notes); err != nil {
		return out, err
	}
	if err := setNotes(in.GMNotes); err != nil {
		return out, err
	}
	if err := setNotes(in.PrivateNotes); err != nil {
		return out, err
	}
	return out, nil
}

func attendanceRequestCastID(in AttendanceRequest) (string, error) {
	var chosen string
	add := func(raw string) error {
		value := strings.TrimSpace(raw)
		if value == "" {
			return nil
		}
		if len([]rune(value)) > 128 {
			return invalidInput()
		}
		if chosen != "" && chosen != value {
			return invalidInput()
		}
		chosen = value
		return nil
	}
	if err := add(in.CastMemberID); err != nil {
		return "", err
	}
	if err := add(in.MemberID); err != nil {
		return "", err
	}
	if err := add(in.CastID); err != nil {
		return "", err
	}
	return chosen, nil
}

func applyAttendanceChange(existing *attendanceRow, actorID string, change attendanceChange) (attendanceRow, bool, error) {
	row := attendanceRow{status: "in"}
	if existing != nil {
		row = *existing
	}
	if row.status == "" {
		row.status = "in"
	}
	if change.statusSet {
		row.status = change.status
	}
	shared := row.reasonShared
	if change.reasonSet {
		value := strings.TrimSpace(change.reason)
		if len([]rune(value)) > attendanceReasonMax {
			return attendanceRow{}, false, invalidInput()
		}
		if change.sharedSet {
			shared = change.shared
		}
		if value == "" {
			row.sharedReason = sql.NullString{}
			row.privateReason = sql.NullString{}
			row.reasonAuthorID = sql.NullString{}
			row.reasonShared = shared
		} else if shared {
			row.sharedReason = sql.NullString{String: value, Valid: true}
			row.privateReason = sql.NullString{}
			row.reasonAuthorID = attendanceNullString(actorID)
			row.reasonShared = true
		} else {
			row.privateReason = sql.NullString{String: value, Valid: true}
			row.sharedReason = sql.NullString{}
			row.reasonAuthorID = attendanceNullString(actorID)
			row.reasonShared = false
		}
	} else if change.sharedSet && change.shared != row.reasonShared {
		if change.shared {
			// A visibility flag alone never promotes previously private text.
			row.reasonShared = true
		} else {
			if row.sharedReason.Valid {
				if !row.privateReason.Valid {
					row.privateReason = row.sharedReason
				}
				row.sharedReason = sql.NullString{}
			}
			row.reasonShared = false
		}
	}
	if change.notesSet {
		value := strings.TrimSpace(change.notes)
		if len([]rune(value)) > attendanceNotesMax {
			return attendanceRow{}, false, invalidInput()
		}
		if value == "" {
			row.notes = sql.NullString{}
		} else {
			row.notes = sql.NullString{String: value, Valid: true}
		}
	}
	changed := existing == nil ||
		existing.status != row.status ||
		!sameAttendanceNull(existing.sharedReason, row.sharedReason) ||
		!sameAttendanceNull(existing.privateReason, row.privateReason) ||
		!sameAttendanceNull(existing.reasonAuthorID, row.reasonAuthorID) ||
		existing.reasonShared != row.reasonShared ||
		!sameAttendanceNull(existing.notes, row.notes)
	return row, changed, nil
}

func findAttendanceOwnCast(ctx context.Context, tx *sql.Tx, campaignID, actorID string) (scheduleCastMember, bool, error) {
	if actorID == "" {
		return scheduleCastMember{}, false, nil
	}
	member, err := scanScheduleCastMember(tx.QueryRowContext(ctx, `
		select `+scheduleCastColumns+`
		from cast_member
		where campaign_id = $1
			and retired_at is null
			and discord_id = $2`, campaignID, actorID))
	if errors.Is(err, sql.ErrNoRows) {
		return scheduleCastMember{}, false, nil
	}
	if err != nil {
		return scheduleCastMember{}, false, err
	}
	return member, true, nil
}

func loadAttendanceRow(ctx context.Context, tx *sql.Tx, campaignID, slotID, memberID string, lock bool) (*attendanceRow, error) {
	query := `
		select status, shared_reason, private_reason, reason_author_id,
			reason_shared, notes, updated_by, updated_at
		from attendance
		where campaign_id = $1 and slot_id = $2 and cast_member_id = $3`
	if lock {
		query += ` for update`
	}
	var row attendanceRow
	err := tx.QueryRowContext(ctx, query, campaignID, slotID, memberID).Scan(
		&row.status, &row.sharedReason, &row.privateReason, &row.reasonAuthorID,
		&row.reasonShared, &row.notes, &row.updatedBy, &row.updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func attendanceRecordFor(row attendanceRow, member scheduleCastMember, campaign scheduleCampaign, slot CalendarSlot, actor sessionInfo) AttendanceRecord {
	actorID := scheduleActorID(actor)
	admin := isScheduleAdmin(actor)
	gm := scheduleIsGM(actor, campaign)
	status := row.status
	if status == "" {
		status = "in"
	}
	rec := AttendanceRecord{
		CampaignID:   campaign.ID,
		SlotID:       slot.ID,
		CastMemberID: member.ID,
		Character:    member.Character,
		Status:       status,
		In:           status == "in",
		Out:          status == "out",
		Attending:    status == "in",
		Shared:       row.reasonShared,
	}
	subject := actorID != "" && member.DiscordID != nil && *member.DiscordID == actorID
	author := actorID != "" && row.reasonAuthorID.Valid && row.reasonAuthorID.String == actorID
	seePrivate := admin || gm || subject || author
	if row.reasonShared && row.sharedReason.Valid {
		value := row.sharedReason.String
		rec.Reason = &value
	}
	if seePrivate && row.privateReason.Valid {
		value := row.privateReason.String
		if rec.Reason == nil {
			rec.Reason = &value
		}
		rec.PrivateReason = &value
		rec.Private = true
	}
	if (admin || gm) && row.notes.Valid {
		value := row.notes.String
		rec.Notes = &value
	}
	if !row.updatedAt.IsZero() {
		value := row.updatedAt.UTC().Format(time.RFC3339Nano)
		rec.UpdatedAt = &value
	}
	return rec
}

// ChangeAttendance performs one durable, authorized attendance mutation inside
// the caller's transaction. It is shared by the browser API and future signed
// Discord interactions; caller and subject checks use exact current IDs.
func ChangeAttendance(ctx context.Context, tx *sql.Tx, campaign scheduleCampaign, slot CalendarSlot, actor sessionInfo, request AttendanceRequest) (AttendanceResult, error) {
	var result AttendanceResult
	if campaign.ID == "" || slot.ID == "" {
		return result, invalidInput()
	}
	if request.CampaignID != nil && strings.TrimSpace(*request.CampaignID) != "" &&
		strings.TrimSpace(*request.CampaignID) != campaign.ID {
		return result, invalidInput()
	}
	if request.SlotID != nil && strings.TrimSpace(*request.SlotID) != "" &&
		strings.TrimSpace(*request.SlotID) != slot.ID {
		return result, invalidInput()
	}
	requestedID, err := attendanceRequestCastID(request)
	if err != nil {
		return result, err
	}
	change, err := parseAttendanceChange(request)
	if err != nil {
		return result, err
	}
	actorID := scheduleActorID(actor)
	admin := isScheduleAdmin(actor)
	var target scheduleCastMember
	if !admin {
		own, ok, err := findAttendanceOwnCast(ctx, tx, campaign.ID, actorID)
		if err != nil {
			return result, err
		}
		if !ok {
			return result, scheduleForbidden()
		}
		if requestedID != "" && requestedID != own.ID {
			return result, scheduleForbidden()
		}
		target = own
	} else if requestedID != "" {
		target, err = loadScheduleCastMember(ctx, tx, campaign.ID, requestedID)
		if err != nil {
			return result, err
		}
	} else {
		own, ok, err := findAttendanceOwnCast(ctx, tx, campaign.ID, actorID)
		if err != nil {
			return result, err
		}
		if !ok {
			return result, invalidInput()
		}
		target = own
	}
	if change.notesSet && !admin {
		return result, scheduleForbidden()
	}
	if campaign.Status != "active" {
		return result, scheduleConflict("invalid_transition")
	}
	if slot.Cancelled || !slot.Start.After(time.Now().UTC()) {
		return result, scheduleConflict("invalid_transition")
	}

	existing, err := loadAttendanceRow(ctx, tx, campaign.ID, slot.ID, target.ID, true)
	if err != nil {
		return result, err
	}
	next, changed, err := applyAttendanceChange(existing, actorID, change)
	if err != nil {
		return result, err
	}
	if changed {
		now := time.Now().UTC()
		next.updatedBy = attendanceNullString(actorID)
		next.updatedAt = now
		if existing == nil {
			if _, err := tx.ExecContext(ctx, `
				insert into attendance (
					campaign_id, slot_id, cast_member_id, status,
					shared_reason, private_reason, reason_author_id, reason_shared,
					notes, updated_by, updated_at
				) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
				campaign.ID, slot.ID, target.ID, next.status,
				next.sharedReason, next.privateReason, next.reasonAuthorID, next.reasonShared,
				next.notes, next.updatedBy, next.updatedAt,
			); err != nil {
				return result, err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `
				update attendance
				set status = $4, shared_reason = $5, private_reason = $6,
					reason_author_id = $7, reason_shared = $8, notes = $9,
					updated_by = $10, updated_at = $11
				where campaign_id = $1 and slot_id = $2 and cast_member_id = $3`,
				campaign.ID, slot.ID, target.ID, next.status,
				next.sharedReason, next.privateReason, next.reasonAuthorID, next.reasonShared,
				next.notes, next.updatedBy, next.updatedAt,
			); err != nil {
				return result, err
			}
		}
		if err := recordScheduleAudit(ctx, tx, campaign.ID, actor, "attendance.updated"); err != nil {
			return result, err
		}
		if err := tx.QueryRowContext(ctx, `
			update campaign
			set revision = revision + 1
			where id = $1
			returning revision`, campaign.ID).Scan(&result.Revision); err != nil {
			return result, err
		}
		if err := enqueueAttendanceNotification(ctx, tx, campaign, slot, target, existing, next, result.Revision); err != nil {
			return result, err
		}
	} else if err := tx.QueryRowContext(ctx,
		`select revision from campaign where id = $1`, campaign.ID,
	).Scan(&result.Revision); err != nil {
		return result, err
	}
	result.AttendanceRecord = attendanceRecordFor(next, target, campaign, slot, actor)
	return result, nil
}

func listAttendance(ctx context.Context, tx *sql.Tx, campaign scheduleCampaign, slot CalendarSlot, viewer sessionInfo) ([]AttendanceRecord, error) {
	rows, err := tx.QueryContext(ctx, `
		select cm.id, cm.character, cm.discord_id, cm.retired_at,
			a.cast_member_id is not null, a.status, a.shared_reason,
			a.private_reason, a.reason_author_id, a.reason_shared,
			a.notes, a.updated_by, a.updated_at
		from cast_member cm
		left join attendance a
			on a.campaign_id = cm.campaign_id
			and a.slot_id = $2
			and a.cast_member_id = cm.id
		where cm.campaign_id = $1
			and (cm.retired_at is null or a.cast_member_id is not null)
		order by (cm.retired_at is not null), lower(cm.character), cm.id`,
		campaign.ID, slot.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]AttendanceRecord, 0)
	for rows.Next() {
		var member scheduleCastMember
		var discordID sql.NullString
		var retiredAt sql.NullTime
		var hasRow bool
		var status sql.NullString
		var sharedReason, privateReason, reasonAuthorID sql.NullString
		var reasonShared sql.NullBool
		var notes, updatedBy sql.NullString
		var updatedAt sql.NullTime
		if err := rows.Scan(
			&member.ID, &member.Character, &discordID, &retiredAt,
			&hasRow, &status, &sharedReason, &privateReason,
			&reasonAuthorID, &reasonShared, &notes, &updatedBy, &updatedAt,
		); err != nil {
			return nil, err
		}
		if discordID.Valid {
			value := discordID.String
			member.DiscordID = &value
		}
		member.Retired = retiredAt.Valid
		row := attendanceRow{status: "in"}
		if hasRow {
			row.status = status.String
			row.sharedReason = sharedReason
			row.privateReason = privateReason
			row.reasonAuthorID = reasonAuthorID
			row.reasonShared = reasonShared.Bool
			row.notes = notes
			row.updatedBy = updatedBy
			if updatedAt.Valid {
				row.updatedAt = updatedAt.Time
			}
		}
		out = append(out, attendanceRecordFor(row, member, campaign, slot, viewer))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (a App) mountScheduleAttendance(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/scheduler/campaigns/{id}/slots/{slot}/attendance", a.getScheduleAttendance)
	mux.HandleFunc("PUT /api/scheduler/campaigns/{id}/slots/{slot}/attendance", a.putScheduleAttendance)
}

func (a App) getScheduleAttendance(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, false)
	if !ok {
		return
	}
	st, ok := a.beginScheduleTx(w, r, actor, scheduleModeRead, false)
	if !ok {
		return
	}
	defer st.close()
	c := st.campaign
	if c.Status != "ended" {
		if err := reconcileCalendar(st.ctx, st.tx, c.ID, c.StartNumber, st.now, false); err != nil {
			failSchedule(w, err)
			return
		}
	}
	slots, err := listCalendarSlots(st.ctx, st.tx, c.ID)
	if err != nil {
		failSchedule(w, err)
		return
	}
	_, slot := scheduleFindSlot(slots, r.PathValue("slot"))
	if slot.ID == "" {
		failSchedule(w, scheduleSlotNotFound())
		return
	}
	privileged := isScheduleAdmin(actor) || scheduleIsGM(actor, c)
	if !privileged && !slot.Start.After(st.now) {
		failSchedule(w, scheduleSlotNotFound())
		return
	}
	out, err := listAttendance(st.ctx, st.tx, c, slot, actor)
	if err != nil {
		failSchedule(w, err)
		return
	}
	st.commit(w, http.StatusOK, out)
}

func (a App) putScheduleAttendance(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.liveRole(w, r, true)
	if !ok {
		return
	}
	if !isScheduleAdmin(actor) {
		fail(w, http.StatusForbidden, "forbidden")
		return
	}
	var in AttendanceRequest
	if err := readJSON(w, r, &in); err != nil {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	st, ok := a.beginScheduleTx(w, r, actor, scheduleModeMetadata, false)
	if !ok {
		return
	}
	defer st.close()
	c := st.campaign
	if c.Status != "ended" {
		if err := reconcileCalendar(st.ctx, st.tx, c.ID, c.StartNumber, st.now, false); err != nil {
			failSchedule(w, err)
			return
		}
	}
	slots, err := listCalendarSlots(st.ctx, st.tx, c.ID)
	if err != nil {
		failSchedule(w, err)
		return
	}
	_, slot := scheduleFindSlot(slots, r.PathValue("slot"))
	if slot.ID == "" {
		failSchedule(w, scheduleSlotNotFound())
		return
	}
	out, err := ChangeAttendance(st.ctx, st.tx, c, slot, actor, in)
	if err != nil {
		failSchedule(w, err)
		return
	}
	st.commit(w, http.StatusOK, out)
}
