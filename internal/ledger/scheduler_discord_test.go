// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDiscordSignatureVerification(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parseDiscordPublicKey(hex.EncodeToString(public))
	if err != nil || !bytes.Equal(parsed, public) {
		t.Fatalf("parse public key = %x, %v", parsed, err)
	}
	if _, err := parseDiscordPublicKey("not-a-key"); err == nil {
		t.Fatal("invalid public key accepted")
	}
	body := []byte(`{"type":1}`)
	now := time.Unix(1700000000, 0).UTC()
	timestamp := strconv.FormatInt(now.Unix(), 10)
	message := append([]byte(timestamp), body...)
	signature := hex.EncodeToString(ed25519.Sign(private, message))
	if !verifyDiscordRequest(public, signature, timestamp, body, now) {
		t.Fatal("valid signature rejected")
	}
	if verifyDiscordRequest(public, signature, timestamp, append(body, ' '), now) {
		t.Fatal("altered body accepted")
	}
	if !verifyDiscordRequest(public, signature, timestamp, body, now.Add(discordTimestampSkew)) {
		t.Fatal("timestamp at skew boundary rejected")
	}
	if verifyDiscordRequest(public, signature, timestamp, body, now.Add(discordTimestampSkew+time.Second)) {
		t.Fatal("stale timestamp accepted")
	}
	if verifyDiscordRequest(public, signature, timestamp, body, now.Add(-discordTimestampSkew-time.Second)) {
		t.Fatal("future timestamp accepted")
	}
	if freshDiscordTimestamp("+1700000000", now) || freshDiscordTimestamp("", now) {
		t.Fatal("invalid timestamp accepted")
	}
}

func TestDiscordBodyLimit(t *testing.T) {
	for _, test := range []struct {
		name   string
		size   int
		chunk  bool
		wantOK bool
	}{
		{"exact", discordMaxBody, false, true},
		{"over", discordMaxBody + 1, false, false},
		{"over chunked", discordMaxBody + 1, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(make([]byte, test.size)))
			if test.chunk {
				req.ContentLength = -1
			}
			rec := httptest.NewRecorder()
			body, ok := readDiscordBody(rec, req)
			if ok != test.wantOK || (ok && len(body) != test.size) {
				t.Fatalf("readDiscordBody ok=%v len=%d want=%v size=%d", ok, len(body), test.wantOK, test.size)
			}
			if !ok && rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("status = %d", rec.Code)
			}
		})
	}
}

func TestDiscordInteractionUserID(t *testing.T) {
	var in discordInteraction
	raw := `{"member":{"user":{"id":"111111111111111111","username":"Operator","global_name":"GM"}},"user":{"id":"111111111111111111","username":"Other"}}`
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}
	if id, ok := discordInteractionUserID(in); !ok || id != "111111111111111111" {
		t.Fatalf("user id = %q, %v", id, ok)
	}
	if err := json.Unmarshal([]byte(`{"member":{"user":{"id":"111111111111111111"}},"user":{"id":"222222222222222222"}}`), &in); err != nil {
		t.Fatal(err)
	}
	if _, ok := discordInteractionUserID(in); ok {
		t.Fatal("conflicting signed user ids accepted")
	}
	if err := json.Unmarshal([]byte(`{"member":{"user":{"username":"GM"}}}`), &in); err != nil {
		t.Fatal(err)
	}
	if _, ok := discordInteractionUserID(in); ok {
		t.Fatal("display name accepted as identity")
	}
}

func TestDiscordCommandOptions(t *testing.T) {
	option := func(name, value string) discordInteractionOption {
		return discordInteractionOption{Name: name, Value: json.RawMessage(strconv.Quote(value))}
	}
	slot, date, ok := parseDiscordOptions(nil)
	if !ok || slot != "" || date != "" {
		t.Fatalf("empty options = %q, %q, %v", slot, date, ok)
	}
	slot, date, ok = parseDiscordOptions([]discordInteractionOption{
		option("slot", " 42 "),
		option("date", "2026-01-09"),
	})
	if !ok || slot != "42" || date != "2026-01-09" {
		t.Fatalf("slot/date options = %q, %q, %v", slot, date, ok)
	}
	for _, options := range [][]discordInteractionOption{
		{option("slot", "1"), option("slot", "2")},
		{option("date", "2026-01-09"), option("date", "2026-01-10")},
		{option("reason", "private")},
		{option("date", "2026-02-30")},
		{option("slot", "")},
		{{Name: "slot", Value: json.RawMessage(`42`)}},
		{option("slot", "1"), option("date", "2026-01-09"), option("other", "x")},
	} {
		if _, _, ok := parseDiscordOptions(options); ok {
			t.Fatalf("invalid options accepted: %+v", options)
		}
	}
}

func TestDiscordCommandOptionsOut(t *testing.T) {
	option := func(name, value string) discordInteractionOption {
		return discordInteractionOption{Name: name, Value: json.RawMessage(strconv.Quote(value))}
	}
	got, ok := parseDiscordCommandOptions("out", []discordInteractionOption{
		option("slot", " 42 "),
		option("date", "2026-01-09"),
		option("reason", " family "),
		{Name: "private", Value: json.RawMessage(`true`)},
	})
	if !ok || got.slot != "42" || got.date != "2026-01-09" || got.reason != "family" || !got.private || !got.privateSet {
		t.Fatalf("out options = %+v, %v", got, ok)
	}
	if _, ok := parseDiscordCommandOptions("in", []discordInteractionOption{option("reason", "x")}); ok {
		t.Fatal("in accepted reason")
	}
	if _, ok := parseDiscordCommandOptions("in", []discordInteractionOption{{Name: "private", Value: json.RawMessage(`false`)}}); ok {
		t.Fatal("in accepted private")
	}
	for _, options := range [][]discordInteractionOption{
		{option("reason", "")},
		{option("reason", strings.Repeat("x", attendanceReasonMax+1))},
		{option("reason", "a"), option("reason", "b")},
		{option("game", "other")},
		{option("slot", "1"), option("date", "2026-01-09"), option("reason", "x"), {Name: "private", Value: json.RawMessage(`true`)}, option("other", "y")},
		{{Name: "private", Value: json.RawMessage(`"true"`)}},
		{{Name: "private", Value: json.RawMessage(`null`)}},
		{{Name: "reason", Value: json.RawMessage(`42`)}},
		{option("date", "2026-02-30")},
	} {
		if _, ok := parseDiscordCommandOptions("out", options); ok {
			t.Fatalf("invalid out options accepted: %+v", options)
		}
	}
	if got, ok := parseDiscordCommandOptions("out", []discordInteractionOption{
		option("reason", strings.Repeat("x", attendanceReasonMax)),
	}); !ok || len([]rune(got.reason)) != attendanceReasonMax {
		t.Fatal("bounded reason rejected")
	}
}

func TestSelectDiscordSlot(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	one, two := 1, 2
	slots := []CalendarSlot{
		{ID: "past", Date: "2025-12-26", Start: now.Add(-24 * time.Hour)},
		{ID: "slot-1", Date: "2026-01-02", Start: now.Add(24 * time.Hour), Number: &one},
		{ID: "slot-2", Date: "2026-01-09", Start: now.Add(8 * 24 * time.Hour), Number: &two},
		{ID: "skipped", Date: "2026-01-16", Start: now.Add(15 * 24 * time.Hour), Skipped: true},
		{ID: "cancelled", Date: "2026-01-23", Start: now.Add(22 * 24 * time.Hour), Cancelled: true},
	}
	got, ok := selectDiscordSlot(slots, "", "", now)
	if !ok || got.ID != "slot-1" {
		t.Fatalf("default slot = %+v, %v", got, ok)
	}
	for _, test := range []struct {
		slot, date, want string
	}{
		{"slot-2", "", "slot-2"},
		{"2", "", "slot-2"},
		{"", "2026-01-09", "slot-2"},
		{"skipped", "", "skipped"},
		{"", "2026-01-16", "skipped"},
	} {
		got, ok := selectDiscordSlot(slots, test.slot, test.date, now)
		if !ok || got.ID != test.want {
			t.Fatalf("select(%q, %q) = %+v, %v", test.slot, test.date, got, ok)
		}
	}
	for _, test := range []struct{ slot, date string }{
		{"1", "2026-01-09"},
		{"missing", ""},
		{"", "2026-01-23"},
		{"", "2027-01-01"},
	} {
		if _, ok := selectDiscordSlot(slots, test.slot, test.date, now); ok {
			t.Fatalf("ambiguous/unmatched select(%q, %q) succeeded", test.slot, test.date)
		}
	}
	ambiguous := []CalendarSlot{
		{ID: "a", Date: "2026-01-02", Start: now.Add(24 * time.Hour)},
		{ID: "b", Date: "2026-01-03", Start: now.Add(24 * time.Hour)},
	}
	if _, ok := selectDiscordSlot(ambiguous, "", "", now); ok {
		t.Fatal("ambiguous next slot accepted")
	}
}

func TestSelectDiscordAbsence(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	slots := []CalendarSlot{
		{ID: "past", Start: now.Add(-time.Hour)},
		{ID: "regular", Start: now.Add(24 * time.Hour)},
		{ID: "skipped", Start: now.Add(48 * time.Hour), Skipped: true},
		{ID: "cancelled", Start: now.Add(72 * time.Hour), Cancelled: true},
	}
	if _, count := selectDiscordAbsence(slots, map[string]bool{"regular": true}, now); count != 1 {
		t.Fatalf("one absence count = %d", count)
	}
	got, count := selectDiscordAbsence(slots, map[string]bool{"skipped": true}, now)
	if count != 1 || got.ID != "skipped" {
		t.Fatalf("skipped absence = %+v, %d", got, count)
	}
	if _, count := selectDiscordAbsence(slots, map[string]bool{"past": true, "cancelled": true}, now); count != 0 {
		t.Fatalf("past/cancelled absence count = %d", count)
	}
	if _, count := selectDiscordAbsence(slots, map[string]bool{"regular": true, "skipped": true}, now); count != 2 {
		t.Fatalf("multiple absence count = %d", count)
	}
}

func TestDiscordNormalizedResponses(t *testing.T) {
	pong, err := json.Marshal(discordPongResponse())
	if err != nil || string(pong) != `{"type":1}` {
		t.Fatalf("pong = %s, %v", pong, err)
	}
	for _, content := range []string{discordContentUnsupported, discordContentRejected, discordContentIn, discordContentOut, discordContentInNone, discordContentInMultiple} {
		response := discordPrivateResponse(content)
		if response.Type != discordResponseMessage || response.Data == nil ||
			response.Data.Flags != discordFlagEphemeral || response.Data.Content != content {
			t.Fatalf("private response = %+v", response)
		}
		encoded, err := json.Marshal(response)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(encoded, []byte("token")) || bytes.Contains(encoded, []byte("private reason")) {
			t.Fatalf("unsafe response: %s", encoded)
		}
	}
}

func TestDiscordManageTokens(t *testing.T) {
	slot := strings.Repeat("a", 64)
	for _, test := range []struct {
		raw    string
		action discordManageAction
		slotID string
		rev    int64
	}{
		{"manage:" + slot, discordManagePanel, slot, 0},
		{"skip:" + slot, discordManagePreviewSkip, slot, 0},
		{"restore:" + slot, discordManagePreviewRestore, slot, 0},
		{"confirm-skip:" + slot + ":7", discordManageConfirmSkip, slot, 7},
		{"confirm-restore:" + slot + ":9223372036854775807", discordManageConfirmRestore, slot, 9223372036854775807},
		{"cancel", discordManageCancel, "", 0},
	} {
		got, ok := parseDiscordManageToken(test.raw)
		if !ok || got.action != test.action || got.slotID != test.slotID || got.revision != test.rev {
			t.Fatalf("parse(%q) = %+v, %v", test.raw, got, ok)
		}
	}
	for _, raw := range []string{
		"",
		"manage:",
		"manage:a:b",
		"skip:bad id",
		"confirm-skip:" + slot,
		"confirm-skip:" + slot + ":0",
		"confirm-skip:" + slot + ":07",
		"confirm-skip:" + slot + ":-1",
		"confirm-skip:" + slot + ":x",
		"manage:" + strings.Repeat("a", 94),
		"unknown:" + slot,
	} {
		if got, ok := parseDiscordManageToken(raw); ok {
			t.Fatalf("invalid token accepted: %q -> %+v", raw, got)
		}
	}
	maxSlot := strings.Repeat("a", 64)
	confirm, ok := discordConfirmCustomID(discordManageConfirmRestore, maxSlot, 9223372036854775807)
	if !ok || len(confirm) != discordCustomIDMax {
		t.Fatalf("bounded confirm id = %q (%d), %v", confirm, len(confirm), ok)
	}
	if _, ok := discordConfirmCustomID(discordManageConfirmRestore, maxSlot+"a", 1); ok {
		t.Fatal("overlong confirm id accepted")
	}
	manageID, ok := discordManageCustomID(discordManagePanel, strings.Repeat("a", 93))
	if !ok || len(manageID) != discordCustomIDMax {
		t.Fatalf("bounded manage id = %q (%d), %v", manageID, len(manageID), ok)
	}
	if _, ok := discordManageCustomID(discordManagePreviewRestore, strings.Repeat("a", 93)); ok {
		t.Fatal("overlong restore id accepted")
	}
}

func TestDiscordManagePreviewAndPanel(t *testing.T) {
	from, to := 2, 3
	moves := []scheduleNumberMove{
		{SlotID: "slot-a", From: &from, To: &to},
		{SlotID: "slot-b", From: &to, To: nil},
	}
	preview := formatDiscordMovePreview("Skip preview for slot slot-a, revision 4.", moves)
	for _, want := range []string{"Number moves: 2", "- slot-a: 2 -> 3", "- slot-b: 3 -> none"} {
		if !strings.Contains(preview, want) {
			t.Fatalf("preview missing %q: %s", want, preview)
		}
	}
	many := make([]scheduleNumberMove, 300)
	for i := range many {
		n := i + 1
		many[i] = scheduleNumberMove{SlotID: "slot-" + strconv.Itoa(i), From: &n}
	}
	bounded := formatDiscordMovePreview("Restore preview.", many)
	if len([]rune(bounded)) > discordContentMax || !strings.Contains(bounded, "Number moves: 300") {
		t.Fatalf("bounded preview len=%d: %s", len([]rune(bounded)), bounded)
	}

	secret := "synthetic-private-reason"
	record := AttendanceRecord{
		Character: "Hero\nName", Status: "out", Reason: &secret,
		PrivateReason: &secret, Notes: &secret,
	}
	panel := formatDiscordManagePanel(
		scheduleCampaign{Revision: 5},
		CalendarSlot{ID: "slot-a", Date: "2026-01-09", Start: time.Unix(1700000000, 0).UTC()},
		[]AttendanceRecord{record},
		true,
		discordManageControls{Skip: true},
	)
	if strings.Contains(panel, secret) || strings.Contains(panel, "\nName") {
		t.Fatalf("unsafe panel: %s", panel)
	}
	for _, want := range []string{"Attendance", "revision 5", "Hero Name: out", "preview skip"} {
		if !strings.Contains(panel, want) {
			t.Fatalf("panel missing %q: %s", want, panel)
		}
	}

	response := discordPrivateControlsResponse(preview, makeDiscordActionRow(
		discordButton{Type: discordButtonType, Style: discordButtonStyleDanger, Label: "Confirm", CustomID: "confirm-skip:slot-a:4"},
		discordButton{Type: discordButtonType, Style: discordButtonStyleSecondary, Label: "Cancel", CustomID: "cancel"},
	))
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Type int `json:"type"`
		Data struct {
			Flags      int    `json:"flags"`
			Content    string `json:"content"`
			Components []struct {
				Type       int `json:"type"`
				Components []struct {
					Type     int    `json:"type"`
					Style    int    `json:"style"`
					Label    string `json:"label"`
					CustomID string `json:"custom_id"`
				} `json:"components"`
			} `json:"components"`
		} `json:"data"`
	}
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Type != discordResponseMessage || decoded.Data.Flags&discordFlagEphemeral == 0 ||
		len(decoded.Data.Components) != 1 || decoded.Data.Components[0].Type != discordActionRowType ||
		len(decoded.Data.Components[0].Components) != 2 ||
		decoded.Data.Components[0].Components[0].Type != discordButtonType ||
		len(decoded.Data.Components[0].Components[0].CustomID) > discordCustomIDMax {
		t.Fatalf("invalid component response: %s", encoded)
	}
}

func TestDiscordSkipPreview(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	n1, n2, n3 := 1, 2, 3
	slots := []CalendarSlot{
		{ID: "one", Date: "2026-01-02", Start: now.Add(24 * time.Hour), Number: &n1},
		{ID: "two", Date: "2026-01-09", Start: now.Add(8 * 24 * time.Hour), Number: &n2},
		{ID: "three", Date: "2026-01-16", Start: now.Add(15 * 24 * time.Hour), Number: &n3},
	}
	moves, err := discordSkipPreview(slots, slots[1], 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(moves) != 2 {
		t.Fatalf("skip moves = %+v", moves)
	}
	byID := make(map[string]scheduleNumberMove, len(moves))
	for _, move := range moves {
		byID[move.SlotID] = move
	}
	if byID["two"].To != nil || byID["three"].To == nil || *byID["three"].To != 2 {
		t.Fatalf("skip moves = %+v", moves)
	}
	for _, mutate := range []func(*CalendarSlot){
		func(slot *CalendarSlot) { slot.Manual = true },
		func(slot *CalendarSlot) { slot.Locked = true },
		func(slot *CalendarSlot) { slot.Cancelled = true },
		func(slot *CalendarSlot) { slot.Skipped = true },
	} {
		target := slots[1]
		mutate(&target)
		if _, err := discordSkipPreview(slots, target, 1, now); err == nil {
			t.Fatalf("ineligible skip accepted: %+v", target)
		}
	}
	pastOne := CalendarSlot{ID: "past-one", Date: "2025-12-26", Start: now.Add(-8 * 24 * time.Hour), Number: &n1}
	pastTwo := CalendarSlot{ID: "past-two", Date: "2025-12-29", Start: now.Add(-3 * 24 * time.Hour), Number: &n2}
	if _, err := discordSkipPreview([]CalendarSlot{pastOne, pastTwo}, pastOne, 1, now); err == nil {
		t.Fatal("non-latest started skip accepted")
	}
}
