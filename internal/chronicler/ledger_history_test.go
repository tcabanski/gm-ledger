// SPDX-License-Identifier: GPL-3.0-or-later
package chronicler

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestStrictHistoryKeepsOnlyExactPriorPrefixAndSanitizesContext(t *testing.T) {
	raw := "# 1: Earlier\n\nEARLIER PLAY\n\n# 2: Current\n\nCURRENT SECRET\n\n# 3: Later\n\nLATER SECRET\n"
	cases := []struct {
		name   string
		target int
		prefix string
		prior  string
	}{
		{"earlier target", 2, "# 1: Earlier\n\nEARLIER PLAY\n\n", "EARLIER PLAY"},
		{"later target", 3, "# 1: Earlier\n\nEARLIER PLAY\n\n# 2: Current\n\nCURRENT SECRET\n\n", "EARLIER PLAY"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := RunData{
				Aggregate:     raw,
				AggregateHash: hash([]byte(raw)),
				Context:       "--- Cast.md ---\nSAFE CAST\n\n--- Session Notes.md ---\n" + raw,
				Chronicle:     &ChronicleBase{Text: "# 1: Earlier\n\nPRIOR CHRONICLE\n"},
			}
			if err := applyStrictHistory(&data, tc.target); err != nil {
				t.Fatalf("applyStrictHistory: %v", err)
			}
			if data.Aggregate != tc.prefix {
				t.Fatalf("aggregate=%q, want exact prior prefix %q", data.Aggregate, tc.prefix)
			}
			if data.AggregateHash != hash([]byte(tc.prefix)) {
				t.Fatal("aggregate digest does not match filtered aggregate")
			}
			if data.Context != "--- Cast.md ---\nSAFE CAST\n" {
				t.Fatalf("context retained session notes bytes: %q", data.Context)
			}
			prior, err := priorHistoryInput(data, tc.target, false)
			if err != nil || !strings.Contains(prior, tc.prior) {
				t.Fatalf("prior=%q err=%v, want %q", prior, err, tc.prior)
			}
			if tc.target == 2 && strings.Contains(prior, "CURRENT SECRET") {
				t.Fatalf("current/future text leaked into prior: %q", prior)
			}
			if raw != "# 1: Earlier\n\nEARLIER PLAY\n\n# 2: Current\n\nCURRENT SECRET\n\n# 3: Later\n\nLATER SECRET\n" {
				t.Fatal("source bytes were changed")
			}
		})
	}
}

func TestStrictHistoryHoldsAmbiguousOrUnknownHistory(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		target    int
		chronicle string
	}{
		{"duplicate numbering", "# 1: One\n\nA\n\n# 1: Again\n\nB\n", 2, ""},
		{"unparseable nonblank", "Unnumbered future secret notes\n", 2, ""},
		{"unknown preamble", "Unknown preamble secret\n\n# 1: Earlier\n\nA\n", 2, ""},
		{"chronicle at current", "# 1: Earlier\n\nA\n", 2, "# 2: Current\n\nsummary\n"},
		{"chronicle unknown cutoff", "# 1: Earlier\n\nA\n", 2, "# Campaign Summary\n\nsummary\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := RunData{
				Aggregate:     tc.raw,
				AggregateHash: hash([]byte(tc.raw)),
				Context:       "--- Session Notes.md ---\n" + tc.raw,
			}
			if tc.chronicle != "" {
				data.Chronicle = &ChronicleBase{Text: tc.chronicle}
			}
			if err := applyStrictHistory(&data, tc.target); err == nil {
				t.Fatal("ambiguous or unknown history was accepted")
			}
		})
	}
}

func TestStrictHistoryFlagHoldsBeforeInference(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	spec := ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		http.Error(w, "unexpected provider call", http.StatusInternalServerError)
	})
	spec.StrictHistory = true
	campaign := filepath.Join(spec.VaultDir, "RPG", "Campaigns", spec.Folder)
	if err := os.MkdirAll(campaign, 0o700); err != nil {
		t.Fatal(err)
	}
	notesPath := filepath.Join(campaign, "Session Notes.md")
	if err := os.WriteFile(notesPath, []byte("Unnumbered future secret notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Generate(context.Background(), spec); err == nil {
		t.Fatal("strict history accepted ambiguous aggregate")
	}
	mu.Lock()
	got := calls
	mu.Unlock()
	if got != 0 {
		t.Fatalf("strict hold made %d provider calls", got)
	}
}

func TestStrictHistoryFlagLeavesLegacyRouteUnchanged(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	spec := ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		http.Error(w, "controlled failure", http.StatusServiceUnavailable)
	})
	campaign := filepath.Join(spec.VaultDir, "RPG", "Campaigns", spec.Folder)
	if err := os.MkdirAll(campaign, 0o700); err != nil {
		t.Fatal(err)
	}
	notesPath := filepath.Join(campaign, "Session Notes.md")
	legacy := "Unnumbered legacy notes with future wording.\n"
	if err := os.WriteFile(notesPath, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Generate(context.Background(), spec); err == nil {
		t.Fatal("expected controlled model failure")
	}
	mu.Lock()
	got := calls
	mu.Unlock()
	if got != 1 {
		t.Fatalf("legacy route model calls=%d, want 1", got)
	}
	after, err := os.ReadFile(notesPath)
	if err != nil || string(after) != legacy {
		t.Fatalf("legacy source changed: %q err=%v", after, err)
	}
}
