// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"gm-ledger/internal/chronicler"
	"gm-ledger/internal/editorial"
)

const (
	managedTestEndpoint    = "https://model.example.test/v1/chat/completions"
	managedTestCredential  = "LEDGER_TEST_MANAGED_MODEL_KEY"
	managedTestGMID        = "100000000000000001"
	managedTestPlayerID    = "100000000000000002"
	managedTestGuildID     = "100000000000000010"
	managedTestChannelID   = "100000000000000011"
	managedTestRecordingID = "managed-recording"
)

var managedTestStart = time.Date(2026, 1, 2, 19, 0, 0, 0, time.UTC)

func newManagedTestWorker(t *testing.T) (*worker, string) {
	t.Helper()
	w, dir := newEditorialTestWorker(t)
	w.rootPath = dir
	return w, dir
}

func writeManagedTestModels(t *testing.T, path, endpoint string) {
	t.Helper()
	toml := `timeout_seconds = 5
max_response_bytes = 65536
whole_input_bytes = 400000

[models.writing]
connection = "` + endpoint + `"
model = "Sol"
reasoning_effort = "high"
max_tokens = 16000

[models.analysis_review]
connection = "` + endpoint + `"
model = "Astra"
reasoning_effort = "high"
max_tokens = 16000

[verifier]
`
	if err := os.WriteFile(path, []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
}

func managedTestConfig() managedEditorialConfig {
	return managedEditorialConfig{
		VaultDir:   "vault",
		ModelsPath: "models.toml",
		Campaigns: []managedEditorialCampaign{{
			CampaignID: "campaign-one",
			Folder:     "Fixture",
			InboxDir:   "inbox",
		}},
	}
}

func writeManagedTestConfig(t *testing.T, path string, cfg managedEditorialConfig) {
	t.Helper()
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func setupManagedConfigFixture(t *testing.T) (*worker, string, string, string, string) {
	t.Helper()
	w, dir := newManagedTestWorker(t)
	t.Setenv(modelEditorialEndpointEnv, managedTestEndpoint)
	t.Setenv(modelEditorialCredentialEnv, managedTestCredential)
	t.Setenv(managedTestCredential, "fixture-secret")
	vault := filepath.Join(dir, "vault")
	if err := os.Mkdir(vault, 0o700); err != nil {
		t.Fatal(err)
	}
	models := filepath.Join(dir, "models.toml")
	writeManagedTestModels(t, models, managedTestEndpoint)
	inbox := filepath.Join(dir, "inbox")
	if err := os.Mkdir(inbox, 0o700); err != nil {
		t.Fatal(err)
	}
	return w, dir, vault, models, inbox
}

func TestManagedEditorialSetupLoadsStrictConfig(t *testing.T) {
	w, dir, vault, models, inbox := setupManagedConfigFixture(t)
	writeManagedTestConfig(t, filepath.Join(dir, managedEditorialConfigName), managedTestConfig())

	setup, err := w.loadManagedEditorialSetup()
	if err != nil {
		t.Fatalf("loadManagedEditorialSetup: %v", err)
	}
	binding, ok := setup.bindings["campaign-one"]
	if !ok || binding.CampaignID != "campaign-one" || binding.Folder != "Fixture" ||
		binding.InboxDir != inbox || setup.VaultDir != vault || setup.ModelsPath != models ||
		setup.SpoolDir != filepath.Join(dir, managedSpoolDir) ||
		setup.ModelEndpoint != managedTestEndpoint || setup.CredentialEnv != managedTestCredential {
		t.Fatalf("unexpected setup: %+v", setup)
	}
}

func TestManagedEditorialSetupRejectsUnsafeConfig(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, dir string)
	}{
		{"unknown field", func(t *testing.T, dir string) {
			raw := `{"vaultDir":"vault","modelsPath":"models.toml","campaigns":[{"campaignId":"campaign-one","folder":"Fixture","inboxDir":"inbox"}],"extra":true}`
			if err := os.WriteFile(filepath.Join(dir, managedEditorialConfigName), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"world readable", func(t *testing.T, dir string) {
			path := filepath.Join(dir, managedEditorialConfigName)
			writeManagedTestConfig(t, path, managedTestConfig())
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink config", func(t *testing.T, dir string) {
			base := filepath.Join(dir, "base.json")
			data, err := json.Marshal(managedTestConfig())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(base, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("base.json", filepath.Join(dir, managedEditorialConfigName)); err != nil {
				t.Fatal(err)
			}
		}},
		{"hardlinked config", func(t *testing.T, dir string) {
			base := filepath.Join(dir, "base.json")
			data, err := json.Marshal(managedTestConfig())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(base, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(base, filepath.Join(dir, managedEditorialConfigName)); err != nil {
				t.Fatal(err)
			}
		}},
		{"duplicate campaign", func(t *testing.T, dir string) {
			cfg := managedTestConfig()
			second := cfg.Campaigns[0]
			second.Folder = "Other"
			cfg.Campaigns = append(cfg.Campaigns, second)
			writeManagedTestConfig(t, filepath.Join(dir, managedEditorialConfigName), cfg)
		}},
		{"escaping inbox", func(t *testing.T, dir string) {
			cfg := managedTestConfig()
			cfg.Campaigns[0].InboxDir = "../inbox"
			writeManagedTestConfig(t, filepath.Join(dir, managedEditorialConfigName), cfg)
		}},
		{"overlapping state", func(t *testing.T, dir string) {
			inbox := filepath.Join(dir, editorialStateDir, "inbox")
			if err := os.MkdirAll(inbox, 0o700); err != nil {
				t.Fatal(err)
			}
			cfg := managedTestConfig()
			cfg.Campaigns[0].InboxDir = filepath.ToSlash(filepath.Join(editorialStateDir, "inbox"))
			writeManagedTestConfig(t, filepath.Join(dir, managedEditorialConfigName), cfg)
		}},
		{"too many campaigns", func(t *testing.T, dir string) {
			cfg := managedTestConfig()
			cfg.Campaigns = nil
			for i := 0; i < managedEditorialMaxBindings+1; i++ {
				cfg.Campaigns = append(cfg.Campaigns, managedEditorialCampaign{
					CampaignID: fmt.Sprintf("campaign-%d", i+1),
					Folder:     fmt.Sprintf("Folder-%d", i+1),
					InboxDir:   "inbox",
				})
			}
			writeManagedTestConfig(t, filepath.Join(dir, managedEditorialConfigName), cfg)
		}},
		{"unapproved origin", func(t *testing.T, dir string) {
			t.Setenv(modelEditorialEndpointEnv, "http://model.example.test/v1/chat/completions")
			writeManagedTestConfig(t, filepath.Join(dir, managedEditorialConfigName), managedTestConfig())
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, dir, _, _, _ := setupManagedConfigFixture(t)
			tc.setup(t, dir)
			if _, err := w.loadManagedEditorialSetup(); err == nil {
				t.Fatal("expected managed configuration rejection")
			}
		})
	}
}

func managedLibraryTestFile(t *testing.T, vault, name string) (string, string) {
	t.Helper()
	dir := filepath.Join(vault, "library")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	abs := filepath.Join(dir, name)
	if err := os.WriteFile(abs, []byte("# Reference\n\nSAFE_LIBRARY_TEXT\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(filepath.Dir(vault), abs)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(rel), abs
}

func TestManagedLibraryConfigResolvesInsideVault(t *testing.T) {
	w, dir, vault, _, _ := setupManagedConfigFixture(t)
	rel, abs := managedLibraryTestFile(t, vault, "rules.md")
	cfg := managedTestConfig()
	cfg.Campaigns[0].Library = []chronicler.LedgerLibrarySource{{
		Path: rel, Role: "reference", Scope: "current", Number: 0, Restricted: "Section",
	}}
	writeManagedTestConfig(t, filepath.Join(dir, managedEditorialConfigName), cfg)
	setup, err := w.loadManagedEditorialSetup()
	if err != nil {
		t.Fatalf("loadManagedEditorialSetup: %v", err)
	}
	binding := setup.bindings["campaign-one"]
	if len(binding.Library) != 1 || binding.Library[0].Path != abs ||
		binding.Library[0].Role != "reference" || binding.Library[0].Scope != "current" ||
		binding.Library[0].Number != 0 || binding.Library[0].Restricted != "Section" {
		t.Fatalf("binding library = %+v", binding.Library)
	}
}

func TestManagedLibraryConfigRejectsUnsafeSources(t *testing.T) {
	entry := func(rel string) chronicler.LedgerLibrarySource {
		return chronicler.LedgerLibrarySource{Path: rel, Role: "reference", Scope: "current"}
	}
	cases := []struct {
		name    string
		entries func(t *testing.T, dir, vault string) []chronicler.LedgerLibrarySource
	}{
		{"outside vault", func(t *testing.T, dir, vault string) []chronicler.LedgerLibrarySource {
			path := filepath.Join(dir, "outside.md")
			if err := os.WriteFile(path, []byte("# Outside\n\nSAFE\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return []chronicler.LedgerLibrarySource{entry("outside.md")}
		}},
		{"absolute path", func(t *testing.T, dir, vault string) []chronicler.LedgerLibrarySource {
			_, abs := managedLibraryTestFile(t, vault, "absolute.md")
			return []chronicler.LedgerLibrarySource{entry(abs)}
		}},
		{"symlink", func(t *testing.T, dir, vault string) []chronicler.LedgerLibrarySource {
			_, abs := managedLibraryTestFile(t, vault, "real.md")
			link := filepath.Join(vault, "library", "link.md")
			if err := os.Symlink(abs, link); err != nil {
				t.Fatal(err)
			}
			rel, err := filepath.Rel(filepath.Dir(vault), link)
			if err != nil {
				t.Fatal(err)
			}
			return []chronicler.LedgerLibrarySource{entry(filepath.ToSlash(rel))}
		}},
		{"hardlink", func(t *testing.T, dir, vault string) []chronicler.LedgerLibrarySource {
			_, abs := managedLibraryTestFile(t, vault, "hard-real.md")
			link := filepath.Join(vault, "library", "hard.md")
			if err := os.Link(abs, link); err != nil {
				t.Fatal(err)
			}
			rel, err := filepath.Rel(filepath.Dir(vault), link)
			if err != nil {
				t.Fatal(err)
			}
			return []chronicler.LedgerLibrarySource{entry(filepath.ToSlash(rel))}
		}},
		{"directory", func(t *testing.T, dir, vault string) []chronicler.LedgerLibrarySource {
			path := filepath.Join(vault, "library", "directory.md")
			if err := os.MkdirAll(path, 0o700); err != nil {
				t.Fatal(err)
			}
			rel, err := filepath.Rel(filepath.Dir(vault), path)
			if err != nil {
				t.Fatal(err)
			}
			return []chronicler.LedgerLibrarySource{entry(filepath.ToSlash(rel))}
		}},
		{"bad extension", func(t *testing.T, dir, vault string) []chronicler.LedgerLibrarySource {
			rel, _ := managedLibraryTestFile(t, vault, "book.pdf")
			return []chronicler.LedgerLibrarySource{entry(rel)}
		}},
		{"bad role", func(t *testing.T, dir, vault string) []chronicler.LedgerLibrarySource {
			rel, _ := managedLibraryTestFile(t, vault, "role.md")
			bad := entry(rel)
			bad.Role = "unknown"
			return []chronicler.LedgerLibrarySource{bad}
		}},
		{"bad scope", func(t *testing.T, dir, vault string) []chronicler.LedgerLibrarySource {
			rel, _ := managedLibraryTestFile(t, vault, "scope.md")
			bad := entry(rel)
			bad.Scope = "today"
			return []chronicler.LedgerLibrarySource{bad}
		}},
		{"bad number", func(t *testing.T, dir, vault string) []chronicler.LedgerLibrarySource {
			rel, _ := managedLibraryTestFile(t, vault, "number.md")
			bad := entry(rel)
			bad.Number = 1
			return []chronicler.LedgerLibrarySource{bad}
		}},
		{"restricted too long", func(t *testing.T, dir, vault string) []chronicler.LedgerLibrarySource {
			rel, _ := managedLibraryTestFile(t, vault, "restricted.md")
			bad := entry(rel)
			bad.Restricted = strings.Repeat("x", 16385)
			return []chronicler.LedgerLibrarySource{bad}
		}},
		{"duplicate", func(t *testing.T, dir, vault string) []chronicler.LedgerLibrarySource {
			rel, _ := managedLibraryTestFile(t, vault, "duplicate.md")
			return []chronicler.LedgerLibrarySource{entry(rel), entry(rel)}
		}},
		{"too many", func(t *testing.T, dir, vault string) []chronicler.LedgerLibrarySource {
			entries := make([]chronicler.LedgerLibrarySource, managedLibraryMaxSources+1)
			for i := range entries {
				entries[i] = entry("vault/library/missing.md")
			}
			return entries
		}},
		{"too large", func(t *testing.T, dir, vault string) []chronicler.LedgerLibrarySource {
			rel, abs := managedLibraryTestFile(t, vault, "large.md")
			if err := os.WriteFile(abs, bytes.Repeat([]byte("a"), int(managedLibraryMaxSourceBytes)+1), 0o600); err != nil {
				t.Fatal(err)
			}
			return []chronicler.LedgerLibrarySource{entry(rel)}
		}},
		{"total too large", func(t *testing.T, dir, vault string) []chronicler.LedgerLibrarySource {
			entries := make([]chronicler.LedgerLibrarySource, 5)
			for i := range entries {
				name := fmt.Sprintf("part-%d.md", i)
				rel, abs := managedLibraryTestFile(t, vault, name)
				if err := os.WriteFile(abs, bytes.Repeat([]byte("a"), 240<<10), 0o600); err != nil {
					t.Fatal(err)
				}
				entries[i] = entry(rel)
			}
			return entries
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, dir, vault, _, _ := setupManagedConfigFixture(t)
			cfg := managedTestConfig()
			cfg.Campaigns[0].Library = tc.entries(t, dir, vault)
			writeManagedTestConfig(t, filepath.Join(dir, managedEditorialConfigName), cfg)
			if _, err := w.loadManagedEditorialSetup(); err == nil {
				t.Fatal("expected managed library rejection")
			}
		})
	}
}

func TestM4ManagedLibrarySourcesResolutionAndPin(t *testing.T) {
	setup := func(t *testing.T) (*worker, string, string, *managedEditorialConfig, string) {
		t.Helper()
		w, dir, vault, _, _ := setupManagedConfigFixture(t)
		campaign := filepath.Join(vault, "RPG", "Campaigns", "Fixture")
		shared := filepath.Join(vault, "RPG", "Shared")
		if err := os.MkdirAll(campaign, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(shared, 0o700); err != nil {
			t.Fatal(err)
		}
		pdf := []byte("%PDF-1.4\nsynthetic shared-only book\n%%EOF\n")
		for name, body := range map[string][]byte{
			"Shared Only.pdf": pdf,
			"Extra Link.pdf":  []byte("%PDF-1.4\nextra link must not auto-import\n%%EOF\n"),
		} {
			if err := os.WriteFile(filepath.Join(shared, name), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		note := []byte("- [[Shared Only.pdf|Shared Book]]\n- [[Extra Link.pdf]]\n")
		if err := os.WriteFile(filepath.Join(campaign, "Sources.md"), note, 0o600); err != nil {
			t.Fatal(err)
		}
		cfg := managedTestConfig()
		cfg.Campaigns[0].SharedRoots = []string{"RPG/Shared"}
		cfg.Campaigns[0].Library = []chronicler.LedgerLibrarySource{{
			Path: "[[Shared Only.pdf|Shared Book]]", Role: "reference", Scope: "current",
		}}
		return w, dir, vault, &cfg, filepath.Join(shared, "Shared Only.pdf")
	}
	write := func(t *testing.T, dir string, cfg *managedEditorialConfig) {
		t.Helper()
		writeManagedTestConfig(t, filepath.Join(dir, managedEditorialConfigName), *cfg)
	}

	t.Run("shared-only unique PDF pinned", func(t *testing.T) {
		w, dir, _, cfg, pdfPath := setup(t)
		write(t, dir, cfg)
		set, err := w.loadManagedEditorialSetup()
		if err != nil {
			t.Fatalf("loadManagedEditorialSetup: %v", err)
		}
		library := set.bindings["campaign-one"].Library
		if len(library) != 1 || library[0].Path != pdfPath || library[0].Pin == nil {
			t.Fatalf("library = %+v", library)
		}
		pin := library[0].Pin
		data, err := os.ReadFile(pdfPath)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		if pin.Path != "RPG/Shared/Shared Only.pdf" || pin.Root != "RPG/Shared" ||
			pin.Digest != hex.EncodeToString(sum[:]) || pin.Size != int64(len(data)) ||
			pin.ReaderRevision != chronicler.M4SourceReaderRevision {
			t.Fatalf("pin = %+v", pin)
		}
	})

	t.Run("ambiguous shared and campaign name rejected", func(t *testing.T) {
		w, dir, vault, cfg, _ := setup(t)
		write(t, dir, cfg)
		campaign := filepath.Join(vault, "RPG", "Campaigns", "Fixture")
		if err := os.WriteFile(filepath.Join(campaign, "Shared Only.pdf"), []byte("%PDF-1.4\ncampaign duplicate\n%%EOF\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := w.loadManagedEditorialSetup(); err == nil {
			t.Fatal("ambiguous Sources reference accepted")
		}
	})

	t.Run("escaping reference rejected", func(t *testing.T) {
		w, dir, _, cfg, _ := setup(t)
		cfg.Campaigns[0].Library[0].Path = "../Shared/Shared Only.pdf"
		write(t, dir, cfg)
		if _, err := w.loadManagedEditorialSetup(); err == nil {
			t.Fatal("escaping library reference accepted")
		}
	})

	t.Run("mismatched pin or substitution rejected", func(t *testing.T) {
		w, dir, vault, cfg, pdfPath := setup(t)
		write(t, dir, cfg)
		set, err := w.loadManagedEditorialSetup()
		if err != nil {
			t.Fatal(err)
		}
		binding := set.bindings["campaign-one"]
		scope := managedLibraryScope(vault, binding.Folder, binding.SharedRoots)
		mismatched := append([]chronicler.LedgerLibrarySource(nil), binding.Library...)
		pin := *mismatched[0].Pin
		pin.Digest = strings.Repeat("0", 64)
		mismatched[0].Pin = &pin
		if _, err := checkManagedLibrarySources(dir, vault, scope, mismatched, false); err == nil {
			t.Fatal("mismatched pin accepted")
		}
		if err := os.WriteFile(pdfPath, []byte("%PDF-1.4\nsubstituted bytes\n%%EOF\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := checkManagedLibrarySources(dir, vault, scope, binding.Library, false); err == nil {
			t.Fatal("substituted library source accepted")
		}
	})
}

func managedTestZip(t *testing.T, recordingID, guildID, channelID string, start time.Time, gmLine string) []byte {
	t.Helper()
	srt := "1\n00:10:00,000 --> 00:10:10,000\nGM: " + gmLine +
		"\n\n2\n00:29:00,000 --> 00:29:10,000\nPlayer: The door stays open.\n"
	return managedTestZipCaptions(t, recordingID, guildID, channelID, start, srt)
}

func managedTestZipCaptions(t *testing.T, recordingID, guildID, channelID string, start time.Time, srt string) []byte {
	t.Helper()
	info := "Recording ID: " + recordingID + "\n" +
		"Guild: Test Guild (" + guildID + ")\n" +
		"Channel: Table Channel (" + channelID + ")\n" +
		"Requester: GM (" + managedTestGMID + ")\n" +
		"Start Time: " + start.Format(time.RFC3339) + "\n" +
		"Tracks:\nGM (" + managedTestGMID + ")\nPlayer (" + managedTestPlayerID + ")\n"
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	for _, entry := range []struct{ name, body string }{{"session/info.txt", info}, {"session/captions.srt", srt}} {
		h := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		h.SetMode(0o600)
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, entry.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}

func managedTestZipInfoOnly(t *testing.T, recordingID, guildID, channelID string, start time.Time) []byte {
	t.Helper()
	info := "Recording ID: " + recordingID + "\n" +
		"Guild: Test Guild (" + guildID + ")\n" +
		"Channel: Table Channel (" + channelID + ")\n" +
		"Requester: GM (" + managedTestGMID + ")\n" +
		"Start Time: " + start.Format(time.RFC3339) + "\n" +
		"Tracks:\nGM (" + managedTestGMID + ")\nPlayer (" + managedTestPlayerID + ")\n"
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	h := &zip.FileHeader{Name: "session/info.txt", Method: zip.Deflate}
	h.SetMode(0o600)
	w, err := zw.CreateHeader(h)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, info); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}

func managedTestInput() editorial.Input {
	return editorial.Input{
		GuildID:            managedTestGuildID,
		RecordingChannelID: managedTestChannelID,
		Start:              managedTestStart,
		DurationMinutes:    30,
		CampaignID:         "campaign-one",
	}
}

func managedDiscoverySetup(t *testing.T, w *worker, dir string) (*managedEditorialSetup, string, string) {
	t.Helper()
	vault := filepath.Join(dir, "vault")
	if err := os.Mkdir(vault, 0o700); err != nil {
		t.Fatal(err)
	}
	inbox := filepath.Join(dir, "inbox")
	if err := os.Mkdir(inbox, 0o700); err != nil {
		t.Fatal(err)
	}
	models := filepath.Join(dir, "models.toml")
	writeManagedTestModels(t, models, managedTestEndpoint)
	cfg := &managedEditorialSetup{
		bindings: map[string]managedEditorialBinding{"campaign-one": {
			CampaignID: "campaign-one", Folder: "Fixture", InboxDir: inbox,
		}},
		RootPath:      dir,
		VaultDir:      vault,
		ModelsPath:    models,
		SpoolDir:      filepath.Join(dir, managedSpoolDir),
		ModelEndpoint: managedTestEndpoint,
		CredentialEnv: managedTestCredential,
	}
	return cfg, inbox, models
}

func TestManagedInboxDiscoveryPublishesDedupedSnapshot(t *testing.T) {
	w, dir := newManagedTestWorker(t)
	cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
	data := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "The lantern burns blue.")
	if err := os.WriteFile(filepath.Join(inbox, "session.zip"), data, 0o600); err != nil {
		t.Fatal(err)
	}

	result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
	if !editorial.ValidScanResult(result) || len(result.Candidates) != 1 {
		t.Fatalf("scan result = %+v", result)
	}
	candidate := result.Candidates[0]
	sum := sha256.Sum256(data)
	digestHex := hex.EncodeToString(sum[:])
	if candidate.Digest != digestHex || candidate.Identity != digest(managedTestRecordingID) ||
		len(candidate.Speakers) != 2 ||
		candidate.Speakers[0] != (editorial.RecordingSpeaker{Label: "GM", SuggestedID: managedTestGMID}) ||
		candidate.Speakers[1] != (editorial.RecordingSpeaker{Label: "Player", SuggestedID: managedTestPlayerID}) {
		t.Fatalf("candidate = %+v", candidate)
	}
	spool := filepath.Join(dir, managedSpoolDir, digestHex+".zip")
	spoolData, err := os.ReadFile(spool)
	if err != nil || !bytes.Equal(spoolData, data) {
		t.Fatalf("spool snapshot = %d bytes, %v", len(spoolData), err)
	}
	info, err := os.Lstat(spool)
	if err != nil || requirePrivateEditorialFile(info) != nil {
		t.Fatalf("spool file is not owner-only: %v", err)
	}
	if original, err := os.ReadFile(filepath.Join(inbox, "session.zip")); err != nil || !bytes.Equal(original, data) {
		t.Fatalf("inbox original changed: %v", err)
	}

	if err := os.WriteFile(filepath.Join(inbox, "copy.zip"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	result = w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
	if !editorial.ValidScanResult(result) || len(result.Candidates) != 1 || result.Candidates[0].Digest != digestHex {
		t.Fatalf("deduplicated result = %+v", result)
	}
	entries, err := os.ReadDir(filepath.Join(dir, managedSpoolDir))
	if err != nil || len(entries) != 1 || entries[0].Name() != digestHex+".zip" {
		t.Fatalf("spool entries = %v, %v", entries, err)
	}
}

func TestManagedInboxDiscoveryReasons(t *testing.T) {
	t.Run("identity conflict ambiguous", func(t *testing.T) {
		w, dir := newManagedTestWorker(t)
		cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
		first := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "First take.")
		second := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "Second take.")
		if err := os.WriteFile(filepath.Join(inbox, "a.zip"), first, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(inbox, "b.zip"), second, 0o600); err != nil {
			t.Fatal(err)
		}
		result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
		if !editorial.ValidScanResult(result) || result.Reason != "ambiguous" || len(result.Candidates) != 0 {
			t.Fatalf("scan result = %+v", result)
		}
	})

	t.Run("venue mismatch filtered", func(t *testing.T) {
		w, dir := newManagedTestWorker(t)
		cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
		data := managedTestZip(t, managedTestRecordingID, "100000000000000099", managedTestChannelID, managedTestStart, "Other table.")
		if err := os.WriteFile(filepath.Join(inbox, "other.zip"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
		if !editorial.ValidScanResult(result) || result.Reason != "no_recording" || len(result.Candidates) != 0 {
			t.Fatalf("scan result = %+v", result)
		}
		entries, err := os.ReadDir(filepath.Join(dir, managedSpoolDir))
		if err != nil || len(entries) != 0 {
			t.Fatalf("mismatched recording was spooled: %v, %v", entries, err)
		}
	})

	t.Run("wrong channel filtered", func(t *testing.T) {
		w, dir := newManagedTestWorker(t)
		cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
		data := managedTestZip(t, managedTestRecordingID, managedTestGuildID, "100000000000000099", managedTestStart, "Other channel.")
		if err := os.WriteFile(filepath.Join(inbox, "other-channel.zip"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
		if !editorial.ValidScanResult(result) || result.Reason != "no_recording" || len(result.Candidates) != 0 {
			t.Fatalf("scan result = %+v", result)
		}
		entries, err := os.ReadDir(filepath.Join(dir, managedSpoolDir))
		if err != nil || len(entries) != 0 {
			t.Fatalf("wrong-channel recording was spooled: %v, %v", entries, err)
		}
	})

	t.Run("equal timing candidates deterministic", func(t *testing.T) {
		w, dir := newManagedTestWorker(t)
		cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
		first := managedTestZip(t, "managed-recording-a", managedTestGuildID, managedTestChannelID, managedTestStart, "Alpha.")
		second := managedTestZip(t, "managed-recording-b", managedTestGuildID, managedTestChannelID, managedTestStart, "Beta.")
		if err := os.WriteFile(filepath.Join(inbox, "b.zip"), second, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(inbox, "a.zip"), first, 0o600); err != nil {
			t.Fatal(err)
		}
		sumA := sha256.Sum256(first)
		sumB := sha256.Sum256(second)
		check := func(t *testing.T, result editorial.ScanResult) {
			t.Helper()
			if !editorial.ValidScanResult(result) || result.Reason != "" || len(result.Candidates) != 2 {
				t.Fatalf("scan result = %+v", result)
			}
			if result.Candidates[0].Digest != hex.EncodeToString(sumA[:]) ||
				result.Candidates[0].Identity != digest("managed-recording-a") ||
				result.Candidates[1].Digest != hex.EncodeToString(sumB[:]) ||
				result.Candidates[1].Identity != digest("managed-recording-b") {
				t.Fatalf("candidate order = %+v", result.Candidates)
			}
		}
		check(t, w.discoverManagedRecordings(context.Background(), cfg, managedTestInput()))
		check(t, w.discoverManagedRecordings(context.Background(), cfg, managedTestInput()))
	})

	t.Run("corrupt source rejected", func(t *testing.T) {
		w, dir := newManagedTestWorker(t)
		cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
		if err := os.WriteFile(filepath.Join(inbox, "bad.zip"), []byte("not a zip"), 0o600); err != nil {
			t.Fatal(err)
		}
		result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
		if !editorial.ValidScanResult(result) || result.Reason != "source_rejected" || len(result.Candidates) != 0 {
			t.Fatalf("scan result = %+v", result)
		}
	})
}

func TestManagedInboxDiscoveryHoldsRejectedMultipartCandidate(t *testing.T) {
	t.Run("same venue in-window missing caption holds early part", func(t *testing.T) {
		w, dir := newManagedTestWorker(t)
		cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
		valid := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "Early valid part.")
		if err := os.WriteFile(filepath.Join(inbox, "a-valid.zip"), valid, 0o600); err != nil {
			t.Fatal(err)
		}
		rejected := managedTestZipInfoOnly(t, "managed-rejected", managedTestGuildID, managedTestChannelID, managedTestStart.Add(15*time.Minute))
		if err := os.WriteFile(filepath.Join(inbox, "z-rejected.zip"), rejected, 0o600); err != nil {
			t.Fatal(err)
		}
		result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
		if !editorial.ValidScanResult(result) || result.Reason != "source_rejected" || len(result.Candidates) != 0 {
			t.Fatalf("scan result = %+v", result)
		}
		assertManagedSpoolEmpty(t, dir)
	})

	t.Run("unrelated rejected files do not poison valid part", func(t *testing.T) {
		cases := []struct {
			name     string
			rejected []byte
		}{
			{"corrupt unknown", []byte("not a zip")},
			{"wrong venue", managedTestZipInfoOnly(t, "managed-wrong-venue", "100000000000000099", managedTestChannelID, managedTestStart.Add(15*time.Minute))},
			{"out of window", managedTestZipInfoOnly(t, "managed-old", managedTestGuildID, managedTestChannelID, managedTestStart.Add(5*time.Hour))},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				w, dir := newManagedTestWorker(t)
				cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
				valid := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "Early valid part.")
				if err := os.WriteFile(filepath.Join(inbox, "a-valid.zip"), valid, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(inbox, "z-rejected.zip"), tc.rejected, 0o600); err != nil {
					t.Fatal(err)
				}
				result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
				if !editorial.ValidScanResult(result) || result.Reason != "" || len(result.Candidates) != 1 {
					t.Fatalf("scan result = %+v", result)
				}
			})
		}
	})
}

func TestManagedInboxDiscoveryRejectsUnsafeState(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, dir, inbox string) context.Context
	}{
		{"symlink", func(t *testing.T, dir, inbox string) context.Context {
			data := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "Symlink target.")
			if err := os.WriteFile(filepath.Join(dir, "target.zip"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(dir, "target.zip"), filepath.Join(inbox, "link.zip")); err != nil {
				t.Fatal(err)
			}
			return context.Background()
		}},
		{"hardlink", func(t *testing.T, dir, inbox string) context.Context {
			data := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "Hardlink target.")
			path := filepath.Join(inbox, "linked.zip")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(path, filepath.Join(dir, "alias.zip")); err != nil {
				t.Fatal(err)
			}
			return context.Background()
		}},
		{"nonregular", func(t *testing.T, dir, inbox string) context.Context {
			if err := syscall.Mkfifo(filepath.Join(inbox, "pipe.zip"), 0o600); err != nil {
				t.Fatal(err)
			}
			return context.Background()
		}},
		{"cancelled", func(t *testing.T, dir, inbox string) context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx
		}},
		{"spool full", func(t *testing.T, dir, inbox string) context.Context {
			spool := filepath.Join(dir, managedSpoolDir)
			if err := os.Mkdir(spool, 0o700); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < managedSpoolMaxFiles; i++ {
				name := fmt.Sprintf("%064x.zip", i+1)
				if err := os.WriteFile(filepath.Join(spool, name), []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			data := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "Spool full.")
			if err := os.WriteFile(filepath.Join(inbox, "session.zip"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			return context.Background()
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, dir := newManagedTestWorker(t)
			cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
			ctx := tc.setup(t, dir, inbox)
			result := w.discoverManagedRecordings(ctx, cfg, managedTestInput())
			if !editorial.ValidScanResult(result) || result.Reason != "state_unavailable" || len(result.Candidates) != 0 {
				t.Fatalf("scan result = %+v", result)
			}
		})
	}
}

func TestManagedInboxDiscoverySkipsSafeBenignFiles(t *testing.T) {
	w, dir := newManagedTestWorker(t)
	cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
	data := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "Real recording.")
	if err := os.WriteFile(filepath.Join(inbox, "session.zip"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"README.txt", ".DS_Store", "upload.zip.part"} {
		if err := os.WriteFile(filepath.Join(inbox, name), []byte("benign sidecar"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
	if !editorial.ValidScanResult(result) || len(result.Candidates) != 1 {
		t.Fatalf("scan result = %+v", result)
	}
	entries, err := os.ReadDir(filepath.Join(dir, managedSpoolDir))
	if err != nil || len(entries) != 1 || entries[0].Name() != result.Candidates[0].Digest+".zip" {
		t.Fatalf("spool entries = %v, %v", entries, err)
	}

	unsafe := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(unsafe, []byte("target"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(unsafe, filepath.Join(inbox, "notes.txt")); err != nil {
		t.Fatal(err)
	}
	result = w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
	if !editorial.ValidScanResult(result) || result.Reason != "state_unavailable" {
		t.Fatalf("unsafe benign-looking symlink scan result = %+v", result)
	}
}

func TestManagedInboxDiscoveryRollsBackFailedScanSpool(t *testing.T) {
	t.Run("ambiguous", func(t *testing.T) {
		w, dir := newManagedTestWorker(t)
		cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
		first := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "First take.")
		second := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "Second take.")
		if err := os.WriteFile(filepath.Join(inbox, "a.zip"), first, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(inbox, "b.zip"), second, 0o600); err != nil {
			t.Fatal(err)
		}
		result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
		if result.Reason != "ambiguous" {
			t.Fatalf("scan result = %+v", result)
		}
		assertManagedSpoolEmpty(t, dir)
	})
	t.Run("state unavailable", func(t *testing.T) {
		w, dir := newManagedTestWorker(t)
		cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
		data := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "First take.")
		if err := os.WriteFile(filepath.Join(inbox, "a.zip"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(dir, "missing.zip"), filepath.Join(inbox, "z.zip")); err != nil {
			t.Fatal(err)
		}
		result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
		if result.Reason != "state_unavailable" {
			t.Fatalf("scan result = %+v", result)
		}
		assertManagedSpoolEmpty(t, dir)
	})
}

func assertManagedSpoolEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, managedSpoolDir))
	if err != nil || len(entries) != 0 {
		t.Fatalf("failed scan retained spool entries: %v, %v", entries, err)
	}
}

func TestManagedInboxDiscoveryReadsBackStoredDigestWhenSpoolFull(t *testing.T) {
	w, dir := newManagedTestWorker(t)
	cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
	data := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "Already spooled.")
	sum := sha256.Sum256(data)
	digestHex := hex.EncodeToString(sum[:])
	spool := filepath.Join(dir, managedSpoolDir)
	if err := os.Mkdir(spool, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(spool, digestHex+".zip"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < managedSpoolMaxFiles; i++ {
		name := fmt.Sprintf("%064x.zip", i)
		if name == digestHex+".zip" {
			name = fmt.Sprintf("%064x.zip", i+managedSpoolMaxFiles)
		}
		if err := os.WriteFile(filepath.Join(spool, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(inbox, "session.zip"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
	if !editorial.ValidScanResult(result) || len(result.Candidates) != 1 || result.Candidates[0].Digest != digestHex {
		t.Fatalf("scan result = %+v", result)
	}
	entries, err := os.ReadDir(spool)
	if err != nil || len(entries) != managedSpoolMaxFiles {
		t.Fatalf("spool entries = %d, %v", len(entries), err)
	}
}

func TestManagedClaimPreparationRequiresRecordedTrackMapping(t *testing.T) {
	w, dir := newManagedTestWorker(t)
	cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
	info := "Recording ID: managed-recording\n" +
		"Guild: Test Guild (" + managedTestGuildID + ")\n" +
		"Channel: Table Channel (" + managedTestChannelID + ")\n" +
		"Requester: GM (" + managedTestGMID + ")\n" +
		"Start Time: " + managedTestStart.Format(time.RFC3339) + "\n" +
		"Tracks:\n" +
		"Voice One (" + managedTestGMID + ")\n" +
		"Voice Two (100000000000000099)\n"
	srt := "1\n00:10:00,000 --> 00:10:10,000\nGM: The lantern burns blue.\n\n" +
		"2\n00:29:00,000 --> 00:29:10,000\nPlayer: The door stays open.\n"
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	for _, entry := range []struct{ name, body string }{{"session/info.txt", info}, {"session/captions.srt", srt}} {
		h := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		h.SetMode(0o600)
		fw, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(fw, entry.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inbox, "session.zip"), archive.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
	if len(result.Candidates) != 1 {
		t.Fatalf("scan result = %+v", result)
	}
	candidate := result.Candidates[0]
	if len(candidate.Speakers) != 2 || candidate.Speakers[0].SuggestedID != "" || candidate.Speakers[1].SuggestedID != "" {
		t.Fatalf("ambiguous track labels should not suggest IDs: %+v", candidate.Speakers)
	}
	buildClaim := func(playerID string) *editorial.Claim {
		in := managedTestInput()
		in.Mode = "model"
		in.Campaign = "Test Campaign"
		in.SlotID = "slot-one"
		in.Timezone = "UTC"
		in.Number = 1
		in.GMID = managedTestGMID
		in.Cast = []editorial.CastMember{
			{Character: "GM", DiscordID: managedTestGMID, IsGM: true},
			{Character: "Player", DiscordID: playerID},
		}
		in.Recording = &editorial.RecordingSelection{
			Digest: candidate.Digest, Identity: candidate.Identity,
			Mapping: map[string]string{"GM": managedTestGMID, "Player": playerID},
		}
		return &editorial.Claim{ID: strings.Repeat("b", 64), Attempt: 1, Input: in}
	}
	if _, err := w.prepareManagedEditorialClaim(context.Background(), cfg, buildClaim(managedTestPlayerID)); err == nil {
		t.Fatal("explicit mapping to unrecorded track must be rejected")
	}
	setup, err := w.prepareManagedEditorialClaim(context.Background(), cfg, buildClaim("100000000000000099"))
	if err != nil || setup == nil || setup.Mapping["Player"] != "100000000000000099" {
		t.Fatalf("recorded track mapping rejected: %+v, %v", setup, err)
	}
}

func TestManagedClaimPreparationRejectsUnsafeBoundaries(t *testing.T) {
	discover := func(t *testing.T, data []byte) (*worker, *managedEditorialSetup, editorial.RecordingCandidate) {
		t.Helper()
		w, dir := newManagedTestWorker(t)
		cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
		if err := os.WriteFile(filepath.Join(inbox, "session.zip"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
		if !editorial.ValidScanResult(result) || len(result.Candidates) != 1 {
			t.Fatalf("scan result = %+v", result)
		}
		return w, cfg, result.Candidates[0]
	}
	buildClaim := func(candidate editorial.RecordingCandidate) *editorial.Claim {
		in := managedTestInput()
		in.Mode = "model"
		in.Campaign = "Test Campaign"
		in.SlotID = "slot-one"
		in.Timezone = "UTC"
		in.Number = 1
		in.GMID = managedTestGMID
		in.Cast = []editorial.CastMember{
			{Character: "GM", DiscordID: managedTestGMID, IsGM: true},
			{Character: "Player", DiscordID: managedTestPlayerID},
		}
		in.Recording = &editorial.RecordingSelection{
			Digest: candidate.Digest, Identity: candidate.Identity,
			Mapping: map[string]string{"GM": managedTestGMID, "Player": managedTestPlayerID},
		}
		return &editorial.Claim{ID: strings.Repeat("d", 64), Attempt: 1, Input: in}
	}
	w, cfg, candidate := discover(t,
		managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "Boundary check."))
	if _, err := w.prepareManagedEditorialClaim(context.Background(), cfg, buildClaim(candidate)); err != nil {
		t.Fatalf("baseline claim rejected: %v", err)
	}

	t.Run("wrong venue rejected", func(t *testing.T) {
		claim := buildClaim(candidate)
		claim.Input.RecordingChannelID = "100000000000000099"
		if _, err := w.prepareManagedEditorialClaim(context.Background(), cfg, claim); err == nil {
			t.Fatal("claim for wrong venue was accepted")
		}
	})
	t.Run("missing GM rejected", func(t *testing.T) {
		claim := buildClaim(candidate)
		claim.Input.Cast[0].IsGM = false
		if _, err := w.prepareManagedEditorialClaim(context.Background(), cfg, claim); err == nil {
			t.Fatal("claim without GM was accepted")
		}
	})
	t.Run("retired cast rejected", func(t *testing.T) {
		claim := buildClaim(candidate)
		claim.Input.Cast[1].DiscordID = "100000000000000099"
		if _, err := w.prepareManagedEditorialClaim(context.Background(), cfg, claim); err == nil {
			t.Fatal("claim mapping a retired account was accepted")
		}
	})
	t.Run("stale cast conflicting mapping rejected", func(t *testing.T) {
		claim := buildClaim(candidate)
		claim.Input.Cast[1].DiscordID = "100000000000000099"
		claim.Input.Recording.Mapping["Player"] = "100000000000000099"
		if _, err := w.prepareManagedEditorialClaim(context.Background(), cfg, claim); err == nil {
			t.Fatal("claim remapping a recorded track to a new active cast member was accepted")
		}
	})
	t.Run("silent GM rejected", func(t *testing.T) {
		silent := managedTestZipCaptions(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart,
			"1\n00:29:00,000 --> 00:29:10,000\nPlayer: The door stays open.\n")
		sw, scfg, scandidate := discover(t, silent)
		claim := buildClaim(scandidate)
		claim.Input.Recording.Mapping = map[string]string{"Player": managedTestPlayerID}
		if _, err := sw.prepareManagedEditorialClaim(context.Background(), scfg, claim); err == nil {
			t.Fatal("claim with silent GM was accepted")
		}
	})
}

func TestManagedClaimPreparationReusesModelSetup(t *testing.T) {
	w, dir := newManagedTestWorker(t)
	cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
	libraryDir := filepath.Join(cfg.VaultDir, "library")
	if err := os.MkdirAll(libraryDir, 0o700); err != nil {
		t.Fatal(err)
	}
	libraryPath := filepath.Join(libraryDir, "rules.md")
	if err := os.WriteFile(libraryPath, []byte("# Rules\n\nUse the lantern.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	binding := cfg.bindings["campaign-one"]
	binding.Library = []chronicler.LedgerLibrarySource{{
		Path: libraryPath, Role: "reference", Scope: "current",
	}}
	cfg.bindings["campaign-one"] = binding
	data := managedTestZip(t, managedTestRecordingID, managedTestGuildID, managedTestChannelID, managedTestStart, "Prepare claim.")
	if err := os.WriteFile(filepath.Join(inbox, "session.zip"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
	if len(result.Candidates) != 1 {
		t.Fatalf("scan result = %+v", result)
	}
	candidate := result.Candidates[0]
	mapping := make(map[string]string, len(candidate.Speakers))
	for _, speaker := range candidate.Speakers {
		mapping[speaker.Label] = speaker.SuggestedID
	}
	selection := editorial.RecordingSelection{Digest: candidate.Digest, Identity: candidate.Identity, Mapping: mapping}
	in := managedTestInput()
	in.Mode = "model"
	in.Campaign = "Test Campaign"
	in.SlotID = "slot-one"
	in.Timezone = "UTC"
	in.Number = 1
	in.GMID = managedTestGMID
	in.Cast = []editorial.CastMember{
		{Character: "GM", DiscordID: managedTestGMID, IsGM: true},
		{Character: "Player", DiscordID: managedTestPlayerID},
	}
	in.Recording = &selection
	claim := &editorial.Claim{ID: strings.Repeat("a", 64), Attempt: 1, Input: in}
	setup, err := w.prepareManagedEditorialClaim(context.Background(), cfg, claim)
	if err != nil {
		t.Fatalf("prepareManagedEditorialClaim: %v", err)
	}
	spool := filepath.Join(dir, managedSpoolDir, candidate.Digest+".zip")
	if setup == nil || setup.CampaignID != "campaign-one" || setup.SlotID != "slot-one" ||
		setup.Folder != "Fixture" || setup.ArchivePath != spool || setup.ArchiveSHA256 != candidate.Digest ||
		setup.VaultDir != cfg.VaultDir || setup.ModelsPath != cfg.ModelsPath ||
		setup.ModelEndpoint != cfg.ModelEndpoint || setup.CredentialEnv != cfg.CredentialEnv ||
		len(setup.Library) != 1 || setup.Library[0].Path != libraryPath ||
		setup.Library[0].Role != "reference" || setup.Library[0].Scope != "current" ||
		len(setup.Mapping) != len(mapping) || !modelClaimAgrees(setup, claim.Input) {
		t.Fatalf("model setup = %+v", setup)
	}
	spec, err := buildModelEditorialSpec(dir, setup, claim, filepath.Join(dir, modelStateDir, claim.ID))
	if err != nil {
		t.Fatalf("buildModelEditorialSpec: %v", err)
	}
	if len(spec.Library) != 1 || spec.Library[0].Path != libraryPath ||
		spec.Library[0].Role != "reference" || spec.Library[0].Scope != "current" {
		t.Fatalf("spec library = %+v", spec.Library)
	}
	for label, id := range mapping {
		if setup.Mapping[label] != id {
			t.Fatalf("mapping = %+v", setup.Mapping)
		}
	}

	badSelection := selection
	badSelection.Identity = strings.Repeat("f", 64)
	badClaim := *claim
	badClaim.Input.Recording = &badSelection
	if _, err := w.prepareManagedEditorialClaim(context.Background(), cfg, &badClaim); err == nil {
		t.Fatal("changed source identity must be rejected")
	}

	badMapping := make(map[string]string, len(mapping))
	for label, id := range mapping {
		badMapping[label] = id
	}
	badMapping["GM"] = "100000000000000099"
	badSelection = selection
	badSelection.Mapping = badMapping
	badClaim = *claim
	badClaim.Input.Recording = &badSelection
	if _, err := w.prepareManagedEditorialClaim(context.Background(), cfg, &badClaim); err == nil {
		t.Fatal("mismatched cast mapping must be rejected")
	}

	if err := os.WriteFile(spool, []byte("tampered staged bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.prepareManagedEditorialClaim(context.Background(), cfg, claim); err == nil {
		t.Fatal("changed staged spool must be rejected")
	}
	if err := os.WriteFile(spool, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
