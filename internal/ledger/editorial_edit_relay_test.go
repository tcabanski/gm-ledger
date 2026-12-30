// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"strings"
	"testing"
	"time"

	"gm-ledger/internal/editorial"
)

func TestEditorialEditRelayLifecycle(t *testing.T) {
	now := time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)
	relay := newEditorialEditRelay()
	actor := editorialEditActor{
		sessionHash: strings.Repeat("b", 64),
		real:        "account",
		effective:   "account",
		mode:        "normal",
	}
	first := editorial.EditAction{
		ID:          strings.Repeat("a", 64),
		Kind:        "teaser",
		Revision:    2,
		Replacement: "private replacement",
	}
	request, err := relay.add(first, "campaign", "slot", "run", actor, now)
	if err != nil || request == nil {
		t.Fatalf("add first action: %v", err)
	}
	if _, err := relay.add(first, "campaign", "slot", "run", actor, now); err == nil {
		t.Fatal("duplicate retained action was accepted")
	}
	pending, ok := relay.peek(now.Add(time.Second))
	if !ok || pending.Replacement != first.Replacement {
		t.Fatal("pending edit was not claimable")
	}
	if _, ok := relay.peek(now.Add(time.Second)); ok {
		t.Fatal("pending edit was claimable twice")
	}
	if !relay.commitClaim(first.ID, now.Add(time.Second)) {
		t.Fatal("claim did not commit")
	}
	if err := relay.outcome(first.ID, "accepted", now.Add(2*time.Second)); err != nil {
		t.Fatalf("record outcome: %v", err)
	}
	status, ok := relay.status(first.ID, "campaign", "slot", "run", now.Add(2*time.Second))
	if !ok || status != "accepted" {
		t.Fatalf("status = %q, %v", status, ok)
	}
	if _, err := relay.add(first, "campaign", "slot", "run", actor, now.Add(2*time.Second)); err == nil {
		t.Fatal("duplicate retained action was accepted after outcome")
	}

	second := first
	second.ID = strings.Repeat("c", 64)
	if _, err := relay.add(second, "campaign", "slot", "run", actor, now); err != nil {
		t.Fatalf("add second action: %v", err)
	}
	expired := now.Add(editorialEditPayloadTTL + time.Second)
	status, ok = relay.status(second.ID, "campaign", "slot", "run", expired)
	if !ok || status != editorialEditStatusUnavailable {
		t.Fatalf("expired status = %q, %v", status, ok)
	}
	if _, ok := relay.peek(expired); ok {
		t.Fatal("expired payload remained claimable")
	}
	relay.mu.Lock()
	if relay.requests[second.ID].replacement != "" {
		relay.mu.Unlock()
		t.Fatal("expired payload was retained")
	}
	relay.mu.Unlock()
	if _, err := relay.add(second, "campaign", "slot", "run", actor, expired); err == nil {
		t.Fatal("retained metadata was discarded before TTL")
	}
	if _, err := relay.add(second, "campaign", "slot", "run", actor, now.Add(editorialEditMetadataTTL+time.Second)); err != nil {
		t.Fatalf("expired metadata blocked new action: %v", err)
	}
}
