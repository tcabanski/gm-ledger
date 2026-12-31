// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"errors"
	"testing"
	"time"
)

func m4TestText(value string) *string { return &value }

func m4TestInt(value int) *int { return &value }

func m4TestAt(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parse %q: %v", value, err)
	}
	return parsed
}

func m4TestCode(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		t.Fatal("expected error")
	}
	var api *apiError
	if !errors.As(err, &api) {
		t.Fatalf("error = %v, want apiError", err)
	}
	return api.code
}

func TestM4NextContentSelectSkipsNextSlot(t *testing.T) {
	now := m4TestAt(t, "2026-01-10T12:00:00Z")
	slots := []CalendarSlot{
		{ID: "played", Date: "2026-01-01", Start: m4TestAt(t, "2026-01-01T19:00:00Z"), Number: m4TestInt(1)},
		{ID: "skipped", Date: "2026-01-08", Start: m4TestAt(t, "2026-01-08T19:00:00Z"), Number: m4TestInt(2), Skipped: true},
		{ID: "zero", Date: "2026-01-11", Start: m4TestAt(t, "2026-01-11T19:00:00Z"), Number: m4TestInt(0), SessionZero: true},
		{ID: "cancelled", Date: "2026-01-12", Start: m4TestAt(t, "2026-01-12T19:00:00Z"), Number: m4TestInt(3), Cancelled: true},
		{ID: "after", Date: "2026-01-15", Start: m4TestAt(t, "2026-01-15T19:00:00Z"), Number: m4TestInt(4)},
		{ID: "later", Date: "2026-01-22", Start: m4TestAt(t, "2026-01-22T19:00:00Z"), Number: m4TestInt(5)},
	}
	slot, found, err := m4SelectNextContentSlot(slots, "played", now)
	if err != nil {
		t.Fatalf("select: %v", err)
	}
	if !found || slot.ID != "after" || slot.Number == nil || *slot.Number != 4 {
		t.Fatalf("selected slot = %+v, found %v", slot, found)
	}

	onlySkipped := slots[:2]
	if _, found, err := m4SelectNextContentSlot(onlySkipped, "played", now); err != nil || found {
		t.Fatalf("skipped-only selection = found %v, err %v", found, err)
	}
	if _, _, err := m4SelectNextContentSlot(onlySkipped, "missing", now); m4TestCode(t, err) != "not_found" {
		t.Fatalf("missing played slot error = %v", err)
	}
}

func TestM4NextContentNoNextSlotWaits(t *testing.T) {
	settings := scheduleSettings{UpdateNextTitle: true, UpdateNextTeaser: true}
	preview, err := m4ComposeNextPreview("campaign", 9, settings, "played",
		CalendarSlot{}, false, m4NextContentRow{}, m4TestText(" New title "), m4TestText("New teaser"))
	if err != nil {
		t.Fatalf("compose waiting: %v", err)
	}
	if preview.State != M4NextStateWaiting || preview.Target != nil ||
		preview.Title.Action != M4NextActionWaiting ||
		preview.Teaser.Action != M4NextActionWaiting ||
		preview.Title.Proposed == nil || *preview.Title.Proposed != "New title" {
		t.Fatalf("waiting preview = %+v", preview)
	}

	mode, err := m4NextApplyDecision(preview, preview)
	if err != nil || mode != m4NextApplyBefore {
		t.Fatalf("waiting apply decision = %v, %v", mode, err)
	}
	stale := preview
	stale.Revision++
	if _, err := m4NextApplyDecision(preview, stale); m4TestCode(t, err) != "stale_preview" {
		t.Fatalf("stale waiting apply error = %v", err)
	}
}

func TestM4NextContentManualTitleLock(t *testing.T) {
	settings := scheduleSettings{UpdateNextTitle: true, UpdateNextTeaser: true}
	slot := CalendarSlot{
		ID: "next", Date: "2026-01-15",
		Start: m4TestAt(t, "2026-01-15T19:00:00Z"), Number: m4TestInt(2),
	}
	row := m4NextContentRow{
		title: m4TestText("Manual title"), teaser: m4TestText("Old teaser"),
		titleManual: true,
	}
	preview, err := m4ComposeNextPreview("campaign", 4, settings, "played", slot, true, row,
		m4TestText("Generated title"), m4TestText("Generated teaser"))
	if err != nil {
		t.Fatalf("compose manual title: %v", err)
	}
	if preview.Title.Action != M4NextActionManual || !preview.Title.Manual ||
		preview.Teaser.Action != M4NextActionUpdate {
		t.Fatalf("manual title preview = %+v", preview)
	}
	expected := m4NextExpectedAfter(preview)
	if expected == nil || expected.Title == nil || *expected.Title != "Manual title" ||
		expected.Teaser == nil || *expected.Teaser != "Generated teaser" ||
		!expected.TitleManual {
		t.Fatalf("expected after = %+v", expected)
	}

	after := m4NextContentRow{
		title: m4TestText("Manual title"), teaser: m4TestText("Generated teaser"),
		titleManual: true,
	}
	fresh, err := m4ComposeNextPreview("campaign", 5, settings, "played", slot, true, after,
		preview.Title.Proposed, preview.Teaser.Proposed)
	if err != nil {
		t.Fatalf("compose lost ack: %v", err)
	}
	mode, err := m4NextApplyDecision(preview, fresh)
	if err != nil || mode != m4NextApplyAfter {
		t.Fatalf("lost-ack decision = %v, %v", mode, err)
	}
}

func TestM4NextContentFixedTeaser(t *testing.T) {
	settings := scheduleSettings{
		UpdateNextTitle: true, UpdateNextTeaser: true, FixedTeaser: "  Fixed teaser  ",
	}
	slot := CalendarSlot{
		ID: "next", Date: "2026-01-15",
		Start: m4TestAt(t, "2026-01-15T19:00:00Z"), Number: m4TestInt(2),
	}
	row := m4NextContentRow{title: m4TestText("Old title"), teaser: m4TestText("Old teaser")}
	preview, err := m4ComposeNextPreview("campaign", 2, settings, "played", slot, true, row,
		m4TestText("New title"), m4TestText("Generated teaser"))
	if err != nil {
		t.Fatalf("compose fixed teaser: %v", err)
	}
	if preview.Teaser.Action != M4NextActionUpdate ||
		preview.Teaser.Proposed == nil || *preview.Teaser.Proposed != "Fixed teaser" {
		t.Fatalf("fixed teaser preview = %+v", preview)
	}

	disabled := settings
	disabled.UpdateNextTeaser = false
	preview, err = m4ComposeNextPreview("campaign", 2, disabled, "played", slot, true, row,
		m4TestText("New title"), m4TestText("Generated teaser"))
	if err != nil {
		t.Fatalf("compose disabled fixed teaser: %v", err)
	}
	if preview.Teaser.Action != M4NextActionDisabled {
		t.Fatalf("disabled teaser action = %+v", preview.Teaser)
	}

	lockedRow := row
	lockedRow.teaserManual = true
	preview, err = m4ComposeNextPreview("campaign", 2, settings, "played", slot, true, lockedRow,
		m4TestText("New title"), m4TestText("Generated teaser"))
	if err != nil {
		t.Fatalf("compose locked fixed teaser: %v", err)
	}
	if preview.Teaser.Action != M4NextActionManual || preview.Title.Action != M4NextActionUpdate {
		t.Fatalf("independent locks preview = %+v", preview)
	}

	disabledTitle := settings
	disabledTitle.UpdateNextTitle = false
	preview, err = m4ComposeNextPreview("campaign", 2, disabledTitle, "played", slot, true, row,
		m4TestText("New title"), m4TestText("Generated teaser"))
	if err != nil {
		t.Fatalf("compose disabled title: %v", err)
	}
	if preview.Title.Action != M4NextActionDisabled {
		t.Fatalf("disabled title action = %+v", preview.Title)
	}
}

func TestM4NextContentStalePreviewAndLostAck(t *testing.T) {
	settings := scheduleSettings{UpdateNextTitle: true, UpdateNextTeaser: true}
	slot := CalendarSlot{
		ID: "next", Date: "2026-01-15",
		Start: m4TestAt(t, "2026-01-15T19:00:00Z"), Number: m4TestInt(2),
	}
	row := m4NextContentRow{title: m4TestText("Old title"), teaser: m4TestText("Old teaser")}
	preview, err := m4ComposeNextPreview("campaign", 7, settings, "played", slot, true, row,
		m4TestText("New title"), m4TestText("New teaser"))
	if err != nil {
		t.Fatalf("compose preview: %v", err)
	}
	if preview.Title.Action != M4NextActionUpdate || preview.Teaser.Action != M4NextActionUpdate {
		t.Fatalf("preview actions = %+v", preview)
	}

	revisionDrift, err := m4ComposeNextPreview("campaign", 8, settings, "played", slot, true, row,
		preview.Title.Proposed, preview.Teaser.Proposed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m4NextApplyDecision(preview, revisionDrift); m4TestCode(t, err) != "stale_preview" {
		t.Fatalf("revision drift error = %v", err)
	}

	contentDriftRow := m4NextContentRow{
		title: m4TestText("Someone else"), teaser: m4TestText("Old teaser"),
	}
	contentDrift, err := m4ComposeNextPreview("campaign", 7, settings, "played", slot, true, contentDriftRow,
		preview.Title.Proposed, preview.Teaser.Proposed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m4NextApplyDecision(preview, contentDrift); m4TestCode(t, err) != "stale_preview" {
		t.Fatalf("content drift error = %v", err)
	}

	afterRow := m4NextContentRow{
		title: m4TestText("New title"), teaser: m4TestText("New teaser"),
	}
	after, err := m4ComposeNextPreview("campaign", 8, settings, "played", slot, true, afterRow,
		preview.Title.Proposed, preview.Teaser.Proposed)
	if err != nil {
		t.Fatal(err)
	}
	mode, err := m4NextApplyDecision(preview, after)
	if err != nil || mode != m4NextApplyAfter {
		t.Fatalf("lost-ack decision = %v, %v", mode, err)
	}

	wrongAfterRow := afterRow
	wrongAfterRow.teaser = m4TestText("Unexpected teaser")
	wrongAfter, err := m4ComposeNextPreview("campaign", 8, settings, "played", slot, true, wrongAfterRow,
		preview.Title.Proposed, preview.Teaser.Proposed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m4NextApplyDecision(preview, wrongAfter); m4TestCode(t, err) != "stale_preview" {
		t.Fatalf("divergent lost-ack error = %v", err)
	}
}
