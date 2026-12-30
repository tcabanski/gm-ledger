// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestSchedulerParityVectors(t *testing.T) {
	path := os.Getenv("LEDGER_PARITY_VECTORS")
	if path == "" {
		t.Skip("LEDGER_PARITY_VECTORS is not set; generate vectors with integration/reference-m2.mjs against a disposable Scheduler export")
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("LEDGER_PARITY_VECTORS must be an absolute path: %q", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read parity vectors: %v", err)
	}
	var fixture struct {
		Recurrence []struct {
			Name    string       `json:"name"`
			Rule    Rule         `json:"rule"`
			From    string       `json:"from"`
			Through string       `json:"through"`
			Want    []Occurrence `json:"want"`
		} `json:"recurrence"`
		Numbering []struct {
			Name     string          `json:"name"`
			Slots    []CalendarSlot  `json:"slots"`
			Start    int             `json:"start"`
			Now      time.Time       `json:"now"`
			Mutable  string          `json:"mutable"`
			Want     map[string]*int `json:"want"`
			Conflict bool            `json:"conflict"`
		} `json:"numbering"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("decode parity vectors: %v", err)
	}
	if len(fixture.Recurrence) == 0 || len(fixture.Numbering) == 0 {
		t.Fatalf("parity vectors must contain recurrence and numbering cases: recurrence=%d numbering=%d", len(fixture.Recurrence), len(fixture.Numbering))
	}
	for _, c := range fixture.Recurrence {
		got, err := Occurrences(c.Rule, c.From, c.Through)
		if err != nil {
			t.Fatalf("%s: Occurrences() error: %v", c.Name, err)
		}
		for i := range c.Want {
			c.Want[i].Start = c.Want[i].Start.UTC()
		}
		if !reflect.DeepEqual(got, c.Want) {
			t.Fatalf("%s: Occurrences() = %#v, want %#v", c.Name, got, c.Want)
		}
	}
	for _, c := range fixture.Numbering {
		got, err := NumberSlots(c.Slots, c.Start, c.Now, c.Mutable)
		if c.Conflict {
			if err == nil {
				t.Fatalf("%s: NumberSlots() succeeded, want conflict error", c.Name)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: NumberSlots() error: %v", c.Name, err)
		}
		if !reflect.DeepEqual(got, c.Want) {
			t.Fatalf("%s: NumberSlots() = %#v, want %#v", c.Name, got, c.Want)
		}
	}
}
