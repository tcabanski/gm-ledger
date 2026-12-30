// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"reflect"
	"testing"
	"time"
)

func occurrenceLines(occurrences []Occurrence) []string {
	out := make([]string, len(occurrences))
	for i, o := range occurrences {
		out[i] = o.Date + "|" + o.Start.UTC().Format(time.RFC3339)
	}
	return out
}

func TestOccurrencesChicagoDSTVectors(t *testing.T) {
	tests := []struct {
		name      string
		honorsDST bool
		want      []string
	}{
		{
			name:      "wall clock",
			honorsDST: true,
			want: []string{
				"2026-03-01|2026-03-02T01:30:00Z",
				"2026-03-08|2026-03-09T00:30:00Z",
				"2026-03-15|2026-03-16T00:30:00Z",
			},
		},
		{
			name:      "fixed UTC",
			honorsDST: false,
			want: []string{
				"2026-03-01|2026-03-02T01:30:00Z",
				"2026-03-08|2026-03-09T01:30:00Z",
				"2026-03-15|2026-03-16T01:30:00Z",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rule := Rule{
				FirstDate: "2026-03-01",
				LocalTime: "19:30",
				Timezone:  "America/Chicago",
				HonorsDST: tt.honorsDST,
				Pattern:   "weekly",
			}
			got, err := Occurrences(rule, "", "2026-03-16")
			if err != nil {
				t.Fatalf("Occurrences() error = %v", err)
			}
			if lines := occurrenceLines(got); !reflect.DeepEqual(lines, tt.want) {
				t.Fatalf("Occurrences() = %#v, want %#v", lines, tt.want)
			}
		})
	}
}

func TestLocalInstantDisambiguation(t *testing.T) {
	tests := []struct {
		name  string
		date  string
		clock string
		zone  string
		want  string
	}{
		{
			name:  "Chicago gap",
			date:  "2026-03-08",
			clock: "02:30",
			zone:  "America/Chicago",
			want:  "2026-03-08T08:30:00Z",
		},
		{
			name:  "Chicago fold chooses earlier UTC",
			date:  "2026-11-01",
			clock: "01:30",
			zone:  "America/Chicago",
			want:  "2026-11-01T06:30:00Z",
		},
		{
			name:  "Lord Howe half-hour gap",
			date:  "2026-10-04",
			clock: "02:15",
			zone:  "Australia/Lord_Howe",
			want:  "2026-10-03T15:45:00Z",
		},
		{
			name:  "Lord Howe fold chooses earlier UTC",
			date:  "2026-04-05",
			clock: "01:45",
			zone:  "Australia/Lord_Howe",
			want:  "2026-04-04T14:45:00Z",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := LocalInstant(tt.date, tt.clock, tt.zone)
			if err != nil {
				t.Fatalf("LocalInstant() error = %v", err)
			}
			if got := got.UTC().Format(time.RFC3339); got != tt.want {
				t.Fatalf("LocalInstant() = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestOccurrencesPatternsAndBounds(t *testing.T) {
	tests := []struct {
		name    string
		rule    Rule
		from    string
		through string
		want    []string
	}{
		{
			name: "missing fifth weekday is skipped",
			rule: Rule{
				FirstDate:      "2026-01-30",
				LocalTime:      "19:30",
				Timezone:       "UTC",
				Pattern:        "monthly",
				MonthlyOrdinal: 5,
			},
			through: "2026-04-30",
			want:    []string{"2026-01-30|2026-01-30T19:30:00Z"},
		},
		{
			name: "last weekday of first date",
			rule: Rule{
				FirstDate:      "2026-01-30",
				LocalTime:      "19:30",
				Timezone:       "UTC",
				Pattern:        "monthly",
				MonthlyOrdinal: MonthlyLast,
			},
			through: "2026-04-30",
			want: []string{
				"2026-01-30|2026-01-30T19:30:00Z",
				"2026-02-27|2026-02-27T19:30:00Z",
				"2026-03-27|2026-03-27T19:30:00Z",
				"2026-04-24|2026-04-24T19:30:00Z",
			},
		},
		{
			name: "manual anchor",
			rule: Rule{
				FirstDate: "2026-01-30",
				LocalTime: "19:30",
				Timezone:  "UTC",
				Pattern:   "manual",
			},
			through: "2026-04-30",
			want:    []string{"2026-01-30|2026-01-30T19:30:00Z"},
		},
		{
			name: "biweekly step",
			rule: Rule{
				FirstDate: "2026-01-30",
				LocalTime: "19:30",
				Timezone:  "UTC",
				Pattern:   "biweekly",
			},
			through: "2026-03-01",
			want: []string{
				"2026-01-30|2026-01-30T19:30:00Z",
				"2026-02-13|2026-02-13T19:30:00Z",
				"2026-02-27|2026-02-27T19:30:00Z",
			},
		},
		{
			name: "anchor excluded by from bound",
			rule: Rule{
				FirstDate: "2026-01-30",
				LocalTime: "19:30",
				Timezone:  "UTC",
				Pattern:   "manual",
			},
			from:    "2026-01-31",
			through: "2026-04-30",
			want:    []string{},
		},
		{
			name: "anchor included at both bounds",
			rule: Rule{
				FirstDate: "2026-01-30",
				LocalTime: "19:30",
				Timezone:  "UTC",
				Pattern:   "manual",
			},
			from:    "2026-01-30",
			through: "2026-01-30",
			want:    []string{"2026-01-30|2026-01-30T19:30:00Z"},
		},
		{
			name: "through before first date",
			rule: Rule{
				FirstDate: "2026-01-30",
				LocalTime: "19:30",
				Timezone:  "UTC",
				Pattern:   "weekly",
			},
			through: "2026-01-29",
			want:    []string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Occurrences(tt.rule, tt.from, tt.through)
			if err != nil {
				t.Fatalf("Occurrences() error = %v", err)
			}
			if lines := occurrenceLines(got); !reflect.DeepEqual(lines, tt.want) {
				t.Fatalf("Occurrences() = %#v, want %#v", lines, tt.want)
			}
		})
	}
}

func TestOccurrencesUTCAroundMidnight(t *testing.T) {
	tests := []struct {
		name    string
		rule    Rule
		through string
		want    []string
	}{
		{
			name: "Tokyo local date is previous UTC date",
			rule: Rule{
				FirstDate: "2026-03-01",
				LocalTime: "00:30",
				Timezone:  "Asia/Tokyo",
				Pattern:   "weekly",
			},
			through: "2026-03-15",
			want: []string{
				"2026-03-01|2026-02-28T15:30:00Z",
				"2026-03-08|2026-03-07T15:30:00Z",
				"2026-03-15|2026-03-14T15:30:00Z",
			},
		},
		{
			name: "Los Angeles fixed UTC crosses local midnight after DST",
			rule: Rule{
				FirstDate: "2026-03-01",
				LocalTime: "23:30",
				Timezone:  "America/Los_Angeles",
				HonorsDST: false,
				Pattern:   "weekly",
			},
			through: "2026-03-15",
			want: []string{
				"2026-03-01|2026-03-02T07:30:00Z",
				"2026-03-08|2026-03-09T07:30:00Z",
				"2026-03-15|2026-03-16T07:30:00Z",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Occurrences(tt.rule, "", tt.through)
			if err != nil {
				t.Fatalf("Occurrences() error = %v", err)
			}
			if lines := occurrenceLines(got); !reflect.DeepEqual(lines, tt.want) {
				t.Fatalf("Occurrences() = %#v, want %#v", lines, tt.want)
			}
		})
	}
}

func TestOccurrencesLordHoweGap(t *testing.T) {
	rule := Rule{
		FirstDate: "2026-10-04",
		LocalTime: "02:15",
		Timezone:  "Australia/Lord_Howe",
		HonorsDST: true,
		Pattern:   "manual",
	}
	got, err := Occurrences(rule, "", "2026-10-04")
	if err != nil {
		t.Fatalf("Occurrences() error = %v", err)
	}
	want := []string{"2026-10-04|2026-10-03T15:45:00Z"}
	if lines := occurrenceLines(got); !reflect.DeepEqual(lines, want) {
		t.Fatalf("Occurrences() = %#v, want %#v", lines, want)
	}
}

func TestHorizonClampAndCap(t *testing.T) {
	tests := []struct {
		from string
		want string
	}{
		{from: "2024-02-29", want: "2025-02-28"},
		{from: "2026-01-15", want: "2027-01-15"},
		{from: "2098-12-31", want: "2099-12-31"},
		{from: "2099-01-01", want: "2099-12-31"},
		{from: "1900-01-01", want: "1901-01-01"},
	}
	for _, tt := range tests {
		t.Run(tt.from, func(t *testing.T) {
			got, err := Horizon(tt.from)
			if err != nil {
				t.Fatalf("Horizon() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("Horizon() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestOccurrencesCapAt2099(t *testing.T) {
	rule := Rule{
		FirstDate: "2099-12-25",
		LocalTime: "19:30",
		Timezone:  "UTC",
		HonorsDST: true,
		Pattern:   "weekly",
	}
	got, err := Occurrences(rule, "", "")
	if err != nil {
		t.Fatalf("Occurrences() error = %v", err)
	}
	want := []string{"2099-12-25|2099-12-25T19:30:00Z"}
	if lines := occurrenceLines(got); !reflect.DeepEqual(lines, want) {
		t.Fatalf("Occurrences() = %#v, want %#v", lines, want)
	}
}

func TestOccurrencesRejectsInvalidInputs(t *testing.T) {
	base := Rule{
		FirstDate: "2026-01-30",
		LocalTime: "19:30",
		Timezone:  "UTC",
		Pattern:   "weekly",
	}
	ruleCases := []struct {
		name   string
		change func(*Rule)
	}{
		{"short date", func(r *Rule) { r.FirstDate = "2026-1-30" }},
		{"nonexistent date", func(r *Rule) { r.FirstDate = "2026-02-30" }},
		{"date before 1900", func(r *Rule) { r.FirstDate = "1899-12-31" }},
		{"date after 2099", func(r *Rule) { r.FirstDate = "2100-01-01" }},
		{"short clock", func(r *Rule) { r.LocalTime = "9:30" }},
		{"clock hour overflow", func(r *Rule) { r.LocalTime = "24:00" }},
		{"clock minute overflow", func(r *Rule) { r.LocalTime = "19:60" }},
		{"clock seconds rejected", func(r *Rule) { r.LocalTime = "19:30:00" }},
		{"empty timezone", func(r *Rule) { r.Timezone = "" }},
		{"local timezone rejected", func(r *Rule) { r.Timezone = "Local" }},
		{"unknown timezone", func(r *Rule) { r.Timezone = "Mars/Olympus" }},
		{"unknown pattern", func(r *Rule) { r.Pattern = "daily" }},
		{"monthly ordinal zero", func(r *Rule) {
			r.Pattern = "monthly"
			r.MonthlyOrdinal = 0
		}},
		{"monthly ordinal six", func(r *Rule) {
			r.Pattern = "monthly"
			r.MonthlyOrdinal = 6
		}},
		{"monthly ordinal invalid negative", func(r *Rule) {
			r.Pattern = "monthly"
			r.MonthlyOrdinal = -2
		}},
	}
	for _, tt := range ruleCases {
		t.Run(tt.name, func(t *testing.T) {
			rule := base
			tt.change(&rule)
			if _, err := Occurrences(rule, "", "2026-04-30"); err == nil {
				t.Fatal("Occurrences() error = nil, want rejection")
			}
		})
	}

	boundCases := []struct {
		name    string
		from    string
		through string
	}{
		{"invalid from", "2026-1-1", "2026-04-30"},
		{"invalid through", "", "2100-01-01"},
	}
	for _, tt := range boundCases {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Occurrences(base, tt.from, tt.through); err == nil {
				t.Fatal("Occurrences() error = nil, want rejection")
			}
		})
	}

	localCases := []struct {
		name  string
		date  string
		clock string
		zone  string
	}{
		{"bad date", "2026-1-1", "19:30", "UTC"},
		{"bad clock", "2026-01-01", "9:30", "UTC"},
		{"bad zone", "2026-01-01", "19:30", "Not/AZone"},
		{"out of range", "2100-01-01", "19:30", "UTC"},
	}
	for _, tt := range localCases {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := LocalInstant(tt.date, tt.clock, tt.zone); err == nil {
				t.Fatal("LocalInstant() error = nil, want rejection")
			}
		})
	}

	if _, err := Horizon("2026-02-30"); err == nil {
		t.Fatal("Horizon() error = nil, want rejection")
	}
}
