// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const (
	M4NextStateReady   = "ready"
	M4NextStateWaiting = "waiting"

	M4NextActionUpdate    = "update"
	M4NextActionUnchanged = "unchanged"
	M4NextActionManual    = "manual"
	M4NextActionDisabled  = "disabled"
	M4NextActionNone      = "none"
	M4NextActionWaiting   = "waiting"

	M4NextOutcomeApplied = "applied"
	M4NextOutcomeSkipped = "skipped"
	M4NextOutcomeWaiting = "waiting"

	m4NextTitleMax = 200
)

// M4NextContentRequest is the server-side input for previewing the next
// numbered session's title/teaser changes. The caller owns the transaction.
type M4NextContentRequest struct {
	CampaignID   string    `json:"campaignId"`
	PlayedSlotID string    `json:"playedSlotId"`
	Title        *string   `json:"title,omitempty"`
	Teaser       *string   `json:"teaser,omitempty"`
	Now          time.Time `json:"-"`
}

type M4NextContentField struct {
	Action   string  `json:"action"`
	Current  *string `json:"current"`
	Proposed *string `json:"proposed"`
	Manual   bool    `json:"manual"`
}

// M4NextContentTarget pins the selected next slot and its current content.
type M4NextContentTarget struct {
	SlotID       string    `json:"slotId"`
	Number       int       `json:"number"`
	Start        time.Time `json:"start"`
	Title        *string   `json:"title"`
	Teaser       *string   `json:"teaser"`
	TitleManual  bool      `json:"titleManual"`
	TeaserManual bool      `json:"teaserManual"`
}

// M4NextContentPreview is a revision-bound preview. Apply requires every pin
// in Target and Revision to still match, except for the exact already-applied
// post-state after a lost acknowledgement.
type M4NextContentPreview struct {
	CampaignID   string               `json:"campaignId"`
	PlayedSlotID string               `json:"playedSlotId"`
	State        string               `json:"state"`
	Revision     int64                `json:"revision"`
	Target       *M4NextContentTarget `json:"target,omitempty"`
	Title        M4NextContentField   `json:"title"`
	Teaser       M4NextContentField   `json:"teaser"`
}

// M4NextContentApplication is the exact readback after apply or a no-op.
type M4NextContentApplication struct {
	CampaignID   string               `json:"campaignId"`
	PlayedSlotID string               `json:"playedSlotId"`
	State        string               `json:"state"`
	Revision     int64                `json:"revision"`
	Target       *M4NextContentTarget `json:"target,omitempty"`
	Changed      bool                 `json:"changed"`
	Outcome      string               `json:"outcome"`
	Reason       string               `json:"reason,omitempty"`
}

type m4NextContentRow struct {
	title        *string
	teaser       *string
	titleManual  bool
	teaserManual bool
}

type m4NextApplyMode int

const (
	m4NextApplyBefore m4NextApplyMode = iota
	m4NextApplyAfter
)

func m4CloneText(value *string) *string {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func m4CloneTarget(value *M4NextContentTarget) *M4NextContentTarget {
	if value == nil {
		return nil
	}
	copied := *value
	copied.Title = m4CloneText(value.Title)
	copied.Teaser = m4CloneText(value.Teaser)
	return &copied
}

func m4NextTextEqual(a, b *string) bool {
	left, right := "", ""
	if a != nil {
		left = *a
	}
	if b != nil {
		right = *b
	}
	return left == right
}

func m4NextTargetEqual(a, b *M4NextContentTarget) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.SlotID == b.SlotID &&
		a.Number == b.Number &&
		a.Start.Equal(b.Start) &&
		m4NextTextEqual(a.Title, b.Title) &&
		m4NextTextEqual(a.Teaser, b.Teaser) &&
		a.TitleManual == b.TitleManual &&
		a.TeaserManual == b.TeaserManual
}

func m4NextFieldEqual(a, b M4NextContentField) bool {
	return a.Action == b.Action &&
		m4NextTextEqual(a.Current, b.Current) &&
		m4NextTextEqual(a.Proposed, b.Proposed) &&
		a.Manual == b.Manual
}

func m4NextPreviewEqual(a, b M4NextContentPreview) bool {
	return a.CampaignID == b.CampaignID &&
		a.PlayedSlotID == b.PlayedSlotID &&
		a.State == b.State &&
		a.Revision == b.Revision &&
		m4NextTargetEqual(a.Target, b.Target) &&
		m4NextFieldEqual(a.Title, b.Title) &&
		m4NextFieldEqual(a.Teaser, b.Teaser)
}

func m4NextPreviewChanges(preview M4NextContentPreview) bool {
	return preview.State == M4NextStateReady &&
		(preview.Title.Action == M4NextActionUpdate || preview.Teaser.Action == M4NextActionUpdate)
}

func m4NextExpectedAfter(preview M4NextContentPreview) *M4NextContentTarget {
	target := m4CloneTarget(preview.Target)
	if target == nil {
		return nil
	}
	if preview.Title.Action == M4NextActionUpdate {
		target.Title = m4CloneText(preview.Title.Proposed)
	}
	if preview.Teaser.Action == M4NextActionUpdate {
		target.Teaser = m4CloneText(preview.Teaser.Proposed)
	}
	return target
}

func m4NextAfterFieldEqual(before, after M4NextContentField) bool {
	if before.Action != M4NextActionUpdate {
		return m4NextFieldEqual(before, after)
	}
	return after.Action == M4NextActionUnchanged &&
		m4NextTextEqual(after.Current, before.Proposed) &&
		m4NextTextEqual(after.Proposed, before.Proposed) &&
		after.Manual == before.Manual
}

func m4NextApplyDecision(preview, fresh M4NextContentPreview) (m4NextApplyMode, error) {
	stale := func() (m4NextApplyMode, error) {
		return 0, scheduleConflict("stale_preview")
	}
	if preview.CampaignID != fresh.CampaignID || preview.PlayedSlotID != fresh.PlayedSlotID {
		return stale()
	}
	if preview.State == M4NextStateWaiting {
		if !m4NextPreviewEqual(preview, fresh) {
			return stale()
		}
		return m4NextApplyBefore, nil
	}
	if preview.State != M4NextStateReady || preview.Target == nil ||
		fresh.State != M4NextStateReady || fresh.Target == nil {
		return stale()
	}
	if m4NextPreviewEqual(preview, fresh) {
		return m4NextApplyBefore, nil
	}
	if m4NextPreviewChanges(preview) && fresh.Revision == preview.Revision+1 &&
		m4NextTargetEqual(fresh.Target, m4NextExpectedAfter(preview)) &&
		m4NextAfterFieldEqual(preview.Title, fresh.Title) &&
		m4NextAfterFieldEqual(preview.Teaser, fresh.Teaser) {
		return m4NextApplyAfter, nil
	}
	return stale()
}

func m4SelectNextContentSlot(slots []CalendarSlot, playedSlotID string, now time.Time) (CalendarSlot, bool, error) {
	playedIndex := -1
	for i := range slots {
		if slots[i].ID == playedSlotID {
			playedIndex = i
			break
		}
	}
	if playedIndex < 0 {
		return CalendarSlot{}, false, scheduleSlotNotFound()
	}
	played := slots[playedIndex]
	var selected CalendarSlot
	found := false
	for _, slot := range slots {
		if slot.ID == played.ID || slot.Cancelled || slot.Skipped || slot.SessionZero ||
			slot.Number == nil || !slot.Start.After(played.Start) || !slot.Start.After(now) {
			continue
		}
		if !found || slot.Start.Before(selected.Start) ||
			(slot.Start.Equal(selected.Start) && (slot.Date < selected.Date ||
				(slot.Date == selected.Date && slot.ID < selected.ID))) {
			selected = slot
			found = true
		}
	}
	return selected, found, nil
}

func m4NextProposals(settings scheduleSettings, titleInput, teaserInput *string) (*string, *string, error) {
	var title *string
	if titleInput != nil {
		value, ok := boundedScheduleText(*titleInput, m4NextTitleMax, false)
		if !ok {
			return nil, nil, invalidInput()
		}
		title = &value
	}
	fixedTeaser, ok := boundedScheduleText(settings.FixedTeaser, scheduleFixedTeaserMax, false)
	if !ok {
		return nil, nil, invalidInput()
	}
	var teaser *string
	if fixedTeaser != "" {
		teaser = &fixedTeaser
	} else if teaserInput != nil {
		value, ok := boundedScheduleText(*teaserInput, scheduleFixedTeaserMax, false)
		if !ok {
			return nil, nil, invalidInput()
		}
		teaser = &value
	}
	return title, teaser, nil
}

func m4NextField(disabled, manual bool, current, proposed *string) M4NextContentField {
	field := M4NextContentField{
		Current:  m4CloneText(current),
		Proposed: m4CloneText(proposed),
		Manual:   manual,
	}
	switch {
	case disabled:
		field.Action = M4NextActionDisabled
	case manual:
		field.Action = M4NextActionManual
	case proposed == nil:
		field.Action = M4NextActionNone
	case m4NextTextEqual(current, proposed):
		field.Action = M4NextActionUnchanged
	default:
		field.Action = M4NextActionUpdate
	}
	return field
}

func m4NextTargetFrom(slot CalendarSlot, row m4NextContentRow) *M4NextContentTarget {
	if slot.Number == nil {
		return nil
	}
	return &M4NextContentTarget{
		SlotID:       slot.ID,
		Number:       *slot.Number,
		Start:        slot.Start.UTC(),
		Title:        m4CloneText(row.title),
		Teaser:       m4CloneText(row.teaser),
		TitleManual:  row.titleManual,
		TeaserManual: row.teaserManual,
	}
}

func m4ComposeNextPreview(campaignID string, revision int64, settings scheduleSettings,
	playedSlotID string, slot CalendarSlot, found bool, row m4NextContentRow,
	titleInput, teaserInput *string) (M4NextContentPreview, error) {
	titleProposal, teaserProposal, err := m4NextProposals(settings, titleInput, teaserInput)
	if err != nil {
		return M4NextContentPreview{}, err
	}
	preview := M4NextContentPreview{
		CampaignID:   campaignID,
		PlayedSlotID: playedSlotID,
		Revision:     revision,
	}
	if !found {
		preview.State = M4NextStateWaiting
		preview.Title = M4NextContentField{
			Action:   M4NextActionWaiting,
			Proposed: m4CloneText(titleProposal),
		}
		preview.Teaser = M4NextContentField{
			Action:   M4NextActionWaiting,
			Proposed: m4CloneText(teaserProposal),
		}
		return preview, nil
	}
	target := m4NextTargetFrom(slot, row)
	if target == nil {
		return M4NextContentPreview{}, fmt.Errorf("ledger: next content target has no number")
	}
	preview.State = M4NextStateReady
	preview.Target = target
	preview.Title = m4NextField(!settings.UpdateNextTitle, row.titleManual, row.title, titleProposal)
	preview.Teaser = m4NextField(!settings.UpdateNextTeaser, row.teaserManual, row.teaser, teaserProposal)
	return preview, nil
}

func m4NullNextText(value sql.NullString) *string {
	if !value.Valid {
		return nil
	}
	text := value.String
	return &text
}

func m4LoadNextContentRow(ctx context.Context, tx *sql.Tx, campaignID string, number int) (m4NextContentRow, error) {
	var title, teaser sql.NullString
	var row m4NextContentRow
	err := tx.QueryRowContext(ctx, `
		select title, teaser, title_manual, teaser_manual
		from content
		where campaign_id = $1 and number = $2`,
		campaignID, number,
	).Scan(&title, &teaser, &row.titleManual, &row.teaserManual)
	if errors.Is(err, sql.ErrNoRows) {
		return row, nil
	}
	if err != nil {
		return m4NextContentRow{}, err
	}
	row.title = m4NullNextText(title)
	row.teaser = m4NullNextText(teaser)
	return row, nil
}

func m4ReadNextContentTarget(ctx context.Context, tx *sql.Tx, campaignID, slotID string) (M4NextContentTarget, error) {
	var target M4NextContentTarget
	var number sql.NullInt64
	var title, teaser sql.NullString
	err := tx.QueryRowContext(ctx, `
		select s.id, s.number, s.start_at, c.title, c.teaser,
			coalesce(c.title_manual, false), coalesce(c.teaser_manual, false)
		from slot s
		left join content c
			on c.campaign_id = s.campaign_id and c.number = s.number
		where s.campaign_id = $1 and s.id = $2`,
		campaignID, slotID,
	).Scan(&target.SlotID, &number, &target.Start, &title, &teaser,
		&target.TitleManual, &target.TeaserManual)
	if errors.Is(err, sql.ErrNoRows) {
		return M4NextContentTarget{}, scheduleSlotNotFound()
	}
	if err != nil {
		return M4NextContentTarget{}, err
	}
	if !number.Valid {
		return M4NextContentTarget{}, fmt.Errorf("ledger: next content readback has no number")
	}
	target.Number = int(number.Int64)
	target.Start = target.Start.UTC()
	target.Title = m4NullNextText(title)
	target.Teaser = m4NullNextText(teaser)
	return target, nil
}

func m4NextSQLText(value *string) any {
	if value == nil || *value == "" {
		return nil
	}
	return *value
}

func m4NextSkipReason(preview M4NextContentPreview) string {
	if preview.Title.Action == M4NextActionManual || preview.Teaser.Action == M4NextActionManual {
		return M4NextActionManual
	}
	if preview.Title.Action == M4NextActionDisabled || preview.Teaser.Action == M4NextActionDisabled {
		return M4NextActionDisabled
	}
	return M4NextActionUnchanged
}

// M4PreviewNextContent reads all campaign slots, selects the earliest eligible
// future numbered session after the played session, and returns a pinned
// preview. It performs no writes and does not commit.
func M4PreviewNextContent(ctx context.Context, tx *sql.Tx, in M4NextContentRequest) (M4NextContentPreview, error) {
	if in.CampaignID == "" || in.PlayedSlotID == "" {
		return M4NextContentPreview{}, invalidInput()
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	campaign, err := loadScheduleCampaign(ctx, tx, in.CampaignID, false)
	if err != nil {
		return M4NextContentPreview{}, err
	}
	settings, err := loadScheduleSettings(ctx, tx, campaign.ID)
	if err != nil {
		return M4NextContentPreview{}, err
	}
	slots, err := listCalendarSlots(ctx, tx, campaign.ID)
	if err != nil {
		return M4NextContentPreview{}, err
	}
	slot, found, err := m4SelectNextContentSlot(slots, in.PlayedSlotID, now)
	if err != nil {
		return M4NextContentPreview{}, err
	}
	var row m4NextContentRow
	if found {
		row, err = m4LoadNextContentRow(ctx, tx, campaign.ID, *slot.Number)
		if err != nil {
			return M4NextContentPreview{}, err
		}
	}
	return m4ComposeNextPreview(campaign.ID, campaign.Revision, settings,
		in.PlayedSlotID, slot, found, row, in.Title, in.Teaser)
}

// M4ApplyNextContent applies only changed, unlocked fields from a preview. It
// locks the campaign row, rejects drifted previews, bumps revision once, and
// returns an exact readback. It does not commit or retry.
func M4ApplyNextContent(ctx context.Context, tx *sql.Tx, preview M4NextContentPreview, now time.Time) (M4NextContentApplication, error) {
	if preview.CampaignID == "" || preview.PlayedSlotID == "" {
		return M4NextContentApplication{}, invalidInput()
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	campaign, err := loadScheduleCampaign(ctx, tx, preview.CampaignID, true)
	if err != nil {
		return M4NextContentApplication{}, err
	}
	settings, err := loadScheduleSettings(ctx, tx, campaign.ID)
	if err != nil {
		return M4NextContentApplication{}, err
	}
	slots, err := listCalendarSlots(ctx, tx, campaign.ID)
	if err != nil {
		return M4NextContentApplication{}, err
	}
	slot, found, err := m4SelectNextContentSlot(slots, preview.PlayedSlotID, now)
	if err != nil {
		return M4NextContentApplication{}, err
	}
	var row m4NextContentRow
	if found {
		row, err = m4LoadNextContentRow(ctx, tx, campaign.ID, *slot.Number)
		if err != nil {
			return M4NextContentApplication{}, err
		}
	}
	fresh, err := m4ComposeNextPreview(campaign.ID, campaign.Revision, settings,
		preview.PlayedSlotID, slot, found, row, preview.Title.Proposed, preview.Teaser.Proposed)
	if err != nil {
		return M4NextContentApplication{}, err
	}
	mode, err := m4NextApplyDecision(preview, fresh)
	if err != nil {
		return M4NextContentApplication{}, err
	}
	if mode == m4NextApplyAfter {
		readback, err := m4ReadNextContentTarget(ctx, tx, campaign.ID, fresh.Target.SlotID)
		if err != nil {
			return M4NextContentApplication{}, err
		}
		if !m4NextTargetEqual(fresh.Target, &readback) {
			return M4NextContentApplication{}, fmt.Errorf("ledger: next content readback mismatch")
		}
		return M4NextContentApplication{
			CampaignID:   fresh.CampaignID,
			PlayedSlotID: fresh.PlayedSlotID,
			State:        M4NextStateReady,
			Revision:     fresh.Revision,
			Target:       &readback,
			Changed:      true,
			Outcome:      M4NextOutcomeApplied,
		}, nil
	}
	if fresh.State == M4NextStateWaiting {
		return M4NextContentApplication{
			CampaignID:   fresh.CampaignID,
			PlayedSlotID: fresh.PlayedSlotID,
			State:        M4NextStateWaiting,
			Revision:     fresh.Revision,
			Outcome:      M4NextOutcomeWaiting,
			Reason:       M4NextStateWaiting,
		}, nil
	}

	titleChange := fresh.Title.Action == M4NextActionUpdate
	teaserChange := fresh.Teaser.Action == M4NextActionUpdate
	changed := titleChange || teaserChange
	revision := campaign.Revision
	if changed {
		number := fresh.Target.Number
		if _, err := tx.ExecContext(ctx, `
			insert into content (campaign_id, number)
			values ($1, $2)
			on conflict (campaign_id, number) do nothing`,
			campaign.ID, number,
		); err != nil {
			return M4NextContentApplication{}, err
		}
		switch {
		case titleChange && teaserChange:
			_, err = tx.ExecContext(ctx, `
				update content
				set title = $1, teaser = $2
				where campaign_id = $3 and number = $4`,
				m4NextSQLText(fresh.Title.Proposed), m4NextSQLText(fresh.Teaser.Proposed),
				campaign.ID, number,
			)
		case titleChange:
			_, err = tx.ExecContext(ctx, `
				update content
				set title = $1
				where campaign_id = $2 and number = $3`,
				m4NextSQLText(fresh.Title.Proposed), campaign.ID, number,
			)
		case teaserChange:
			_, err = tx.ExecContext(ctx, `
				update content
				set teaser = $1
				where campaign_id = $2 and number = $3`,
				m4NextSQLText(fresh.Teaser.Proposed), campaign.ID, number,
			)
		}
		if err != nil {
			return M4NextContentApplication{}, err
		}
		updated, err := bumpScheduleCampaignRevision(&scheduleTx{
			ctx:      ctx,
			tx:       tx,
			campaign: campaign,
			now:      now,
		})
		if err != nil {
			return M4NextContentApplication{}, err
		}
		revision = updated.Revision
	}

	readback, err := m4ReadNextContentTarget(ctx, tx, campaign.ID, fresh.Target.SlotID)
	if err != nil {
		return M4NextContentApplication{}, err
	}
	if !m4NextTargetEqual(m4NextExpectedAfter(fresh), &readback) {
		return M4NextContentApplication{}, fmt.Errorf("ledger: next content readback mismatch")
	}
	application := M4NextContentApplication{
		CampaignID:   fresh.CampaignID,
		PlayedSlotID: fresh.PlayedSlotID,
		State:        M4NextStateReady,
		Revision:     revision,
		Target:       &readback,
		Changed:      changed,
		Outcome:      M4NextOutcomeApplied,
	}
	if !changed {
		application.Outcome = M4NextOutcomeSkipped
		application.Reason = m4NextSkipReason(fresh)
	}
	return application, nil
}
