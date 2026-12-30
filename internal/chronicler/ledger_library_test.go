// SPDX-License-Identifier: GPL-3.0-or-later
package chronicler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func ledgerLibraryFixtureFile(t *testing.T, root, name, body string) string {
	t.Helper()
	dir := filepath.Join(root, "library")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func ledgerLibraryFixture(t *testing.T, spec Spec) Spec {
	t.Helper()
	root := filepath.Dir(spec.StateDir)
	spec.Number = 3
	spec.Library = []LedgerLibrarySource{
		{Path: ledgerLibraryFixtureFile(t, root, "current.md", "# Lantern\n\nCURRENT_LANTERN_OK\n"), Role: "reference", Scope: "current", Number: 0},
		{Path: ledgerLibraryFixtureFile(t, root, "history.md", "# 1: Old\n\nOLD_HISTORY_OK\n\n# 3: Future\n\nFUTURE_HISTORY_SECRET\n"), Role: "history", Scope: "previous", Number: 1},
		{Path: ledgerLibraryFixtureFile(t, root, "corrections.md", "# Table Rules\n\nMANDATORY_CORRECTION_OK\n"), Role: "correction", Scope: "current", Number: 0},
		{Path: ledgerLibraryFixtureFile(t, root, "restricted.md", "# Open\n\nOPEN_REFERENCE_OK\n\n# Secret Section\n\nRESTRICTED_SECRET_TEXT\n"), Role: "reference", Scope: "current", Restricted: "Secret Section", Number: 0},
		{Path: ledgerLibraryFixtureFile(t, root, "future.md", "# Future\n\nFUTURE_REFERENCE_SECRET\n"), Role: "reference", Scope: "future", Number: 0},
		{Path: ledgerLibraryFixtureFile(t, root, "disabled.md", "# Disabled\n\nDISABLED_REFERENCE_SECRET\n"), Role: "reference", Scope: "disabled", Number: 0},
		{Path: ledgerLibraryFixtureFile(t, root, "current-transcript.md", "# 3: Current\n\nAT_TARGET_TRANSCRIPT_SECRET\n"), Role: "transcript", Scope: "previous", Number: 3},
		{Path: ledgerLibraryFixtureFile(t, root, "later-transcript.md", "# 4: Later\n\nLATER_TRANSCRIPT_SECRET\n"), Role: "transcript", Scope: "previous", Number: 4},
	}
	return spec
}

func TestLedgerLibraryIndexesEligibleSourcesAndFiltersHistory(t *testing.T) {
	spec := ledgerLibraryFixture(t, ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unexpected provider call", http.StatusInternalServerError)
	}))
	if err := validateSpec(spec); err != nil {
		t.Fatalf("validateSpec: %v", err)
	}
	app, err := openApp(adapterConfig(spec))
	if err != nil {
		t.Fatal(err)
	}
	defer app.close()
	app.setTestModeOverride(true)
	if err := indexLedgerLibrary(context.Background(), app, spec); err != nil {
		t.Fatalf("indexLedgerLibrary: %v", err)
	}
	for _, query := range []string{
		`SELECT COUNT(*) FROM library_parts WHERE text LIKE '%FUTURE_REFERENCE_SECRET%' OR text LIKE '%FUTURE_HISTORY_SECRET%' OR text LIKE '%DISABLED_REFERENCE_SECRET%' OR text LIKE '%AT_TARGET_TRANSCRIPT_SECRET%' OR text LIKE '%LATER_TRANSCRIPT_SECRET%'`,
		`SELECT COUNT(*) FROM library_content WHERE CAST(raw AS TEXT) LIKE '%FUTURE_REFERENCE_SECRET%' OR CAST(raw AS TEXT) LIKE '%FUTURE_HISTORY_SECRET%' OR CAST(raw AS TEXT) LIKE '%DISABLED_REFERENCE_SECRET%' OR CAST(raw AS TEXT) LIKE '%AT_TARGET_TRANSCRIPT_SECRET%' OR CAST(raw AS TEXT) LIKE '%LATER_TRANSCRIPT_SECRET%'`,
	} {
		var leaked int
		if err := app.db.QueryRow(query).Scan(&leaked); err != nil {
			t.Fatal(err)
		}
		if leaked != 0 {
			t.Fatalf("excluded library bytes were indexed: count=%d", leaked)
		}
	}
	run := Run{ID: spec.RunID, CampaignID: adapterCampaignID(spec.CampaignID), Campaign: spec.Campaign, Number: spec.Number, Private: true, Status: "ready"}
	data := adapterRunData(spec)
	data.CastContext = []ContextNote{{Path: "Cast.md", Text: "Local cast control"}}
	if err := app.freezeResearch(run, &data); err != nil {
		t.Fatalf("freezeResearch: %v", err)
	}
	var pin libraryPin
	if err := json.Unmarshal(data.Research, &pin); err != nil {
		t.Fatal(err)
	}
	if pin.Campaign != spec.CampaignID {
		t.Fatalf("pin campaign=%q, want %q", pin.Campaign, spec.CampaignID)
	}
	names := map[string]bool{}
	for _, source := range pin.Sources {
		names[source.Name] = true
	}
	for _, want := range []string{"current.md", "history.md", "corrections.md", "restricted.md"} {
		if !names[want] {
			t.Fatalf("eligible source %q missing from pin: %+v", want, pin.Sources)
		}
	}
	for _, excluded := range []string{"future.md", "disabled.md", "current-transcript.md", "later-transcript.md"} {
		if names[excluded] {
			t.Fatalf("excluded source %q present in pin", excluded)
		}
	}
	base, err := app.baseResearchNotes(pin)
	if err != nil {
		t.Fatal(err)
	}
	baseText, _ := json.Marshal(base)
	if !strings.Contains(string(baseText), "MANDATORY_CORRECTION_OK") {
		t.Fatalf("mandatory correction missing from base research: %s", baseText)
	}
	if !strings.Contains(string(baseText), "OLD_HISTORY_OK") {
		t.Fatalf("prior played history missing from base research: %s", baseText)
	}
	if strings.Contains(string(baseText), "FUTURE_HISTORY_SECRET") {
		t.Fatalf("future history leaked into base research: %s", baseText)
	}
	ranked, err := app.rankedResearchNotes(pin, []string{"lantern"})
	if err != nil {
		t.Fatal(err)
	}
	rankedText, _ := json.Marshal(ranked)
	if !strings.Contains(string(rankedText), "CURRENT_LANTERN_OK") {
		t.Fatalf("current reference not retrievable: %s", rankedText)
	}
	for _, source := range pin.Sources {
		if source.Name != "restricted.md" {
			continue
		}
		hits, err := app.libraryParts(source, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		text, _ := json.Marshal(hits)
		if !strings.Contains(string(text), "OPEN_REFERENCE_OK") || strings.Contains(string(text), "RESTRICTED_SECRET_TEXT") {
			t.Fatalf("restricted section handling failed: %s", text)
		}
	}
}

func TestLedgerLibraryRejectsBadPaths(t *testing.T) {
	spec := ledgerLibraryFixture(t, ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unexpected provider call", http.StatusInternalServerError)
	}))
	root := filepath.Dir(spec.StateDir)
	valid := ledgerLibraryFixtureFile(t, root, "valid.md", "# Safe\n\nSAFE\n")
	link := filepath.Join(root, "library", "link.md")
	if err := os.Symlink(valid, link); err != nil {
		t.Fatal(err)
	}
	hard := filepath.Join(root, "library", "hard.md")
	if err := os.Link(valid, hard); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "library", "directory.md")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	pdf := ledgerLibraryFixtureFile(t, root, "book.pdf", "%PDF-1.7\n")
	missing := filepath.Join(root, "library", "missing.md")
	stateFile := filepath.Join(spec.StateDir, "state.md")
	if err := os.WriteFile(stateFile, []byte("# State\n\nSTATE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ambiguous := filepath.Join(root, "library") + "/../library/valid.md"
	cases := map[string][]LedgerLibrarySource{
		"relative":  {{Path: "library/valid.md", Role: "reference", Scope: "current"}},
		"missing":   {{Path: missing, Role: "reference", Scope: "current"}},
		"symlink":   {{Path: link, Role: "reference", Scope: "current"}},
		"hardlink":  {{Path: hard, Role: "reference", Scope: "current"}},
		"directory": {{Path: dir, Role: "reference", Scope: "current"}},
		"pdf":       {{Path: pdf, Role: "reference", Scope: "current"}},
		"duplicate": {{Path: valid, Role: "reference", Scope: "current"}, {Path: valid, Role: "reference", Scope: "current"}},
		"ambiguous": {{Path: ambiguous, Role: "reference", Scope: "current"}},
		"state":     {{Path: stateFile, Role: "reference", Scope: "current"}},
	}
	for name, library := range cases {
		t.Run(name, func(t *testing.T) {
			candidate := spec
			candidate.Library = library
			if err := validateSpec(candidate); err == nil {
				t.Fatal("bad library path accepted")
			}
		})
	}
	t.Run("outside sandbox", func(t *testing.T) {
		t.Setenv("LEDGER_SANDBOX", filepath.Join(root, "other"))
		candidate := spec
		candidate.Library = []LedgerLibrarySource{{Path: valid, Role: "reference", Scope: "current"}}
		if err := validateSpec(candidate); err == nil {
			t.Fatal("library path outside LEDGER_SANDBOX accepted")
		}
	})
}

func TestLedgerGenerateSendsOnlyEligibleLibraryContext(t *testing.T) {
	var mu sync.Mutex
	var payload []byte
	calls := 0
	spec := ledgerLibraryFixture(t, ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls++
		if payload == nil {
			payload = append([]byte(nil), body...)
		}
		mu.Unlock()
		http.Error(w, "controlled failure", http.StatusServiceUnavailable)
	}))
	originals := map[string][]byte{}
	for _, source := range spec.Library {
		before, err := os.ReadFile(source.Path)
		if err != nil {
			t.Fatal(err)
		}
		originals[source.Path] = before
	}
	if _, err := Generate(context.Background(), spec); err == nil {
		t.Fatal("expected controlled model failure")
	}
	mu.Lock()
	gotCalls, request := calls, append([]byte(nil), payload...)
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("model calls=%d, want 1", gotCalls)
	}
	text := string(request)
	for _, want := range []string{"MANDATORY_CORRECTION_OK", "OLD_HISTORY_OK"} {
		if !strings.Contains(text, want) {
			t.Fatalf("eligible library text %q missing from model request", want)
		}
	}
	for _, secret := range []string{"FUTURE_HISTORY_SECRET", "FUTURE_REFERENCE_SECRET", "DISABLED_REFERENCE_SECRET", "AT_TARGET_TRANSCRIPT_SECRET", "LATER_TRANSCRIPT_SECRET", "RESTRICTED_SECRET_TEXT"} {
		if strings.Contains(text, secret) {
			t.Fatalf("excluded library text %q entered model request", secret)
		}
	}
	for path, before := range originals {
		after, err := os.ReadFile(path)
		if err != nil || string(after) != string(before) {
			t.Fatalf("library original %q was modified", path)
		}
	}
}
