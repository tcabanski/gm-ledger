// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import "testing"

func TestEditorialInputTimezone(t *testing.T) {
	for _, tc := range []struct {
		name, slot, campaign, want string
	}{
		{"slot wins", "America/Chicago", "UTC", "America/Chicago"},
		{"campaign fallback", "", "Europe/Berlin", "Europe/Berlin"},
		{"default utc", " ", "", "UTC"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := editorialInputTimezone(tc.slot, tc.campaign); got != tc.want {
				t.Fatalf("timezone = %q, want %q", got, tc.want)
			}
		})
	}
}
