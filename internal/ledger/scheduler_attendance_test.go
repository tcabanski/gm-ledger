// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestAttendanceStateTransitions(t *testing.T) {
	row, changed, err := applyAttendanceChange(nil, "player-1", attendanceChange{})
	if err != nil || !changed || row.status != "in" {
		t.Fatalf("default attendance = %+v, %v, %v", row, changed, err)
	}

	sharedOut := attendanceChange{statusSet: true, status: "out", reasonSet: true, reason: "family", sharedSet: true, shared: true}
	row, changed, err = applyAttendanceChange(nil, "player-1", sharedOut)
	if err != nil || !changed || row.status != "out" ||
		!row.sharedReason.Valid || row.sharedReason.String != "family" ||
		row.privateReason.Valid || !row.reasonShared {
		t.Fatalf("shared out = %+v, %v, %v", row, changed, err)
	}

	existing := row
	_, changed, err = applyAttendanceChange(&existing, "player-1", sharedOut)
	if err != nil || changed {
		t.Fatalf("replayed attendance changed=%v err=%v", changed, err)
	}

	privateOut := attendanceChange{statusSet: true, status: "out", reasonSet: true, reason: "medical", sharedSet: true, shared: false}
	privateRow, _, err := applyAttendanceChange(nil, "player-1", privateOut)
	if err != nil || !privateRow.privateReason.Valid || privateRow.sharedReason.Valid {
		t.Fatalf("private out = %+v, %v", privateRow, err)
	}
	flagRow, changed, err := applyAttendanceChange(&privateRow, "player-1", attendanceChange{sharedSet: true, shared: true})
	if err != nil || !changed {
		t.Fatalf("privacy flag = %+v, %v, %v", flagRow, changed, err)
	}
	if flagRow.sharedReason.Valid || !flagRow.privateReason.Valid ||
		flagRow.privateReason.String != "medical" {
		t.Fatalf("privacy flag published private reason: %+v", flagRow)
	}

	campaign := scheduleCampaign{ID: "campaign-1", Status: "active", GMID: "gm-1"}
	slot := CalendarSlot{ID: "slot-1", Start: time.Now().UTC().Add(time.Hour)}
	playerID := "player-1"
	member := scheduleCastMember{ID: "member-1", Character: "Hero", DiscordID: &playerID}
	author := sessionInfo{effective: "player-1", mode: "normal"}
	rec := attendanceRecordFor(flagRow, member, campaign, slot, author)
	if rec.Reason == nil || *rec.Reason != "medical" || rec.PrivateReason == nil {
		t.Fatalf("author cannot see own private reason: %+v", rec)
	}

	observerID := "player-2"
	observerName := "player-1"
	member.DiscordName = &observerName
	flagRow.notes = sql.NullString{String: "gm secret", Valid: true}
	observer := sessionInfo{effective: observerID, name: observerName, mode: "player"}
	other := attendanceRecordFor(flagRow, member, campaign, slot, observer)
	if other.Reason != nil || other.PrivateReason != nil || other.Notes != nil {
		t.Fatalf("observer saw private fields: %+v", other)
	}
	encoded, err := json.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "medical") || strings.Contains(string(encoded), "gm secret") {
		t.Fatalf("observer response leaked private text: %s", encoded)
	}
}
