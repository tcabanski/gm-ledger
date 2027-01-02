// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"encoding/json"
	"testing"
)

func TestEditorialTeaserPolicy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		raw      string
		generate bool
		fixed    string
	}{
		{name: "legacy absent defaults enabled", raw: `{"mode":"full"}`, generate: true},
		{name: "explicit enabled", raw: `{"mode":"full","generateTeaser":true}`, generate: true},
		{name: "explicit disabled", raw: `{"mode":"full","generateTeaser":false}`, generate: false},
		{name: "fixed teaser", raw: `{"mode":"full","fixedTeaser":"  Prepared teaser  "}`, generate: true, fixed: "Prepared teaser"},
		{name: "disabled with fixed", raw: `{"mode":"full","generateTeaser":false,"fixedTeaser":"Prepared"}`, generate: false, fixed: "Prepared"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var settings scheduleSettings
			document := map[string]json.RawMessage{}
			if err := json.Unmarshal([]byte(tc.raw), &settings); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.raw), &document); err != nil {
				t.Fatal(err)
			}
			generate, fixed := editorialTeaserPolicy(settings, document)
			if generate != tc.generate || fixed != tc.fixed {
				t.Fatalf("policy = (%v, %q), want (%v, %q)", generate, fixed, tc.generate, tc.fixed)
			}
		})
	}
}
