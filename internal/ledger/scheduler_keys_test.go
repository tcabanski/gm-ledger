// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"strings"
	"testing"
	"time"
)

func TestSchedulerKeyHelpers(t *testing.T) {
	scopes, ok := normalizeLegacyKeyScopes("schedule:read", nil)
	if !ok || len(scopes) != 1 || scopes[0] != "schedule:read" {
		t.Fatalf("single scope = %v, %v", scopes, ok)
	}
	scopes, ok = normalizeLegacyKeyScopes("", []string{"workflow:read", "processing:write"})
	if !ok || len(scopes) != 2 {
		t.Fatalf("scope list = %v, %v", scopes, ok)
	}
	for _, bad := range []struct {
		scope  string
		scopes []string
	}{
		{"", []string{}},
		{"admin", nil},
		{"", []string{"schedule:read", "schedule:read"}},
		{"notes:write", []string{"content:write"}},
	} {
		if _, ok := normalizeLegacyKeyScopes(bad.scope, bad.scopes); ok {
			t.Fatalf("invalid scopes accepted: %+v", bad)
		}
	}
	token := newLegacyKeyToken()
	if !strings.HasPrefix(token, legacyKeyPrefix) || token == newLegacyKeyToken() {
		t.Fatalf("bad token: %q", token)
	}
	if digest(token) == token {
		t.Fatal("token stored raw")
	}
	now := time.Now().UTC()
	if _, _, _, ok := normalizeSchedulerKeyInput(schedulerKeyInput{
		Name:      "reader",
		Scope:     "schedule:read",
		ExpiresAt: ptrString(now.Add(-time.Minute).Format(time.RFC3339)),
	}, now); ok {
		t.Fatal("past expiry accepted")
	}
	if _, _, _, ok := normalizeSchedulerKeyInput(schedulerKeyInput{
		Scope:     "schedule:read",
		ExpiresAt: ptrString(now.Add(time.Hour).Format(time.RFC3339)),
	}, now); !ok {
		t.Fatal("valid key input rejected")
	}
}

func ptrString(v string) *string { return &v }
