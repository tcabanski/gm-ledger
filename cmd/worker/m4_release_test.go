// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gm-ledger/internal/chronicler"
)

const (
	m4CLITestEnv      = "synthetic-m4-cli"
	m4CLITestSentinel = "PRIVATE_REHEARSAL_SENTINEL"
)

const m4CLITestAggregate = "# #40: Earlier\n\nEarlier play.\n\n# #41: Scenes\n<!-- played-history -->\n\n## First Scene\n\nFirst scene text.\n\n## Second Scene\n\nSecond scene text.\n<!-- /played-history -->\n"

const m4CLITestSRT = "1\n00:10:00,000 --> 00:10:10,000\nGM: The lantern burns blue. " + m4CLITestSentinel + "\n\n" +
	"2\n00:29:00,000 --> 00:29:10,000\nPlayer: I open the iron door.\n"

type m4CLITestFixture struct {
	sandbox    string
	fixture    string
	campaign   string
	manifest   string
	resultPath string
	archive    string
	result     m4EngineOutput
	manifestV  m4ReleaseManifest
}

func m4CLITestInfo(recordingID string) string {
	return "Recording ID: " + recordingID + "\n" +
		"Guild: Test Guild (100000000000000010)\n" +
		"Channel: Table Channel (100000000000000011)\n" +
		"Requester: GM (100000000000000001)\n" +
		"Start Time: 2026-01-02T19:00:00Z\n" +
		"Tracks:\nGM (100000000000000001)\nPlayer (100000000000000002)\n"
}

func m4CLITestArchive(t *testing.T, info string) []byte {
	t.Helper()
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	for _, entry := range []struct{ name, body string }{
		{"session/info.txt", info},
		{"session/captions.srt", m4CLITestSRT},
	} {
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

func m4CLITestWriteFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func m4CLITestSetup(t *testing.T) *m4CLITestFixture {
	t.Helper()
	sandbox := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(sandbox); err == nil {
		sandbox = resolved
	}
	if err := os.Chmod(sandbox, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LEDGER_ENV", m4CLITestEnv)
	t.Setenv("LEDGER_SANDBOX", sandbox)
	t.Setenv(chronicler.M4RehearsalFlagEnv, "1")
	t.Setenv(chronicler.M4RehearsalIDEnv, m4CLITestEnv)
	m4CLITestWriteFile(t, filepath.Join(sandbox, markerName), []byte(m4CLITestEnv+"\n"), 0o600)

	fixture := filepath.Join(sandbox, "fixture")
	if err := os.Mkdir(fixture, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(fixture, 0o700); err != nil {
		t.Fatal(err)
	}
	m4CLITestWriteFile(t, filepath.Join(fixture, m4FixtureMarkerName), []byte(m4CLITestEnv+"\n"), 0o600)
	campaign := filepath.Join(fixture, "Campaigns", "Test")
	if err := os.MkdirAll(campaign, 0o755); err != nil {
		t.Fatal(err)
	}
	m4CLITestWriteFile(t, filepath.Join(campaign, "Session Notes.md"), []byte(m4CLITestAggregate), 0o644)

	outDir := filepath.Join(sandbox, "out")
	if err := os.Mkdir(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	resultPath := filepath.Join(outDir, "result.json")
	result := m4EngineOutput{Result: chronicler.Result{
		Status:        "review",
		RunID:         "run-cli-1",
		ModelRevision: "model-rev-1",
		Documents: []chronicler.Document{
			{Kind: "full", State: "accepted", Revision: 3, Text: "# The Crossing\n\n## Opening\n\nThe crossing began.\n\n" + m4CLITestSentinel + "\n\n## Closing\n\nThey crossed.\n"},
			{Kind: "dramatic", State: "accepted", Revision: 2, Text: "# Dramatic\n\n## Overture\n\nA dramatic opener.\n"},
			{Kind: "snarky", State: "omitted"},
			{Kind: "limerick", State: "accepted with warnings", Revision: 1, Text: "There once was a crossing at night."},
		},
	}}
	resultData, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	m4CLITestWriteFile(t, resultPath, resultData, 0o600)

	archiveData := m4CLITestArchive(t, m4CLITestInfo("ledger-recording"))
	archivePath := filepath.Join(outDir, "session.zip")
	m4CLITestWriteFile(t, archivePath, archiveData, 0o600)
	sum := sha256.Sum256(archiveData)

	manifestV := m4ReleaseManifest{
		EnvironmentID:    m4CLITestEnv,
		FixtureRoot:      "fixture",
		CampaignDir:      "Campaigns/Test",
		StateDir:         "m4-rehearsal-state",
		RunID:            "run-cli-1",
		Edition:          "edition-cli-1",
		CampaignRevision: "rev-1",
		ControlVersions:  map[string]string{"prompt": "v1", "review": "v2"},
		Number:           42,
		Title:            "The Crossing",
		PlayedDate:       "Monday, 2 January 2006",
		ResultPath:       "out/result.json",
		ArchivePath:      "out/session.zip",
		ArchiveSHA256:    hex.EncodeToString(sum[:]),
		Speakers:         map[string]string{"GM": "Game Master", "Player": "Mira"},
	}
	f := &m4CLITestFixture{
		sandbox:    sandbox,
		fixture:    fixture,
		campaign:   campaign,
		manifest:   filepath.Join(sandbox, "release.json"),
		resultPath: resultPath,
		archive:    archivePath,
		result:     result,
		manifestV:  manifestV,
	}
	f.writeManifest(t, nil, 0o600)
	return f
}

func (f *m4CLITestFixture) writeManifest(t *testing.T, mutate func(*m4ReleaseManifest), mode os.FileMode) string {
	t.Helper()
	manifest := f.manifestV
	if mutate != nil {
		mutate(&manifest)
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	m4CLITestWriteFile(t, f.manifest, data, mode)
	return f.manifest
}

func (f *m4CLITestFixture) writeResult(t *testing.T, mutate func(*m4EngineOutput)) {
	t.Helper()
	result := f.result
	if mutate != nil {
		mutate(&result)
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	m4CLITestWriteFile(t, f.resultPath, data, 0o600)
}

func TestM4ReleasePreviewAndApply(t *testing.T) {
	f := m4CLITestSetup(t)
	preview, err := m4BuildPreview(f.manifest)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if preview.EnvironmentID != m4CLITestEnv || preview.Edition != "edition-cli-1" ||
		!validLowerHexID(preview.PreviewHash) || len(preview.Files) == 0 {
		t.Fatalf("preview = %+v", preview)
	}
	rawPreview, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawPreview, []byte(m4CLITestSentinel)) {
		t.Fatal("preview leaked private payload or document bytes")
	}
	for _, file := range preview.Files {
		if !m4SafeRelativePath(file.Path) || !validLowerHexID(file.IntendedHash) {
			t.Fatalf("unsafe preview file = %+v", file)
		}
	}

	aggregatePath := filepath.Join(f.campaign, "Session Notes.md")
	before, err := os.ReadFile(aggregatePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m4BuildApply(f.manifest, strings.Repeat("0", 64), preview.Edition); err == nil {
		t.Fatal("wrong preview hash must be rejected")
	}
	if _, err := m4BuildApply(f.manifest, preview.PreviewHash, "other-edition"); err == nil {
		t.Fatal("wrong edition must be rejected")
	}
	unchanged, err := os.ReadFile(aggregatePath)
	if err != nil || !bytes.Equal(before, unchanged) {
		t.Fatal("rejected apply changed the fixture")
	}

	out, err := m4BuildApply(f.manifest, preview.PreviewHash, preview.Edition)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !out.Verified || out.Delivery != "none" || out.PreviewHash != preview.PreviewHash ||
		out.Edition != preview.Edition || out.RunID != preview.RunID || len(out.Files) != len(preview.Files) {
		t.Fatalf("apply output = %+v", out)
	}
	rawOut, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawOut, []byte(m4CLITestSentinel)) {
		t.Fatal("receipt leaked private payload or document bytes")
	}
	for _, file := range out.Files {
		if !file.Verified || file.State != "verified" || !m4SafeRelativePath(file.Path) ||
			!validLowerHexID(file.IntendedHash) {
			t.Fatalf("unsafe receipt file = %+v", file)
		}
	}
	after, err := os.ReadFile(aggregatePath)
	if err != nil || bytes.Equal(before, after) || !bytes.Contains(after, []byte(m4CLITestSentinel)) {
		t.Fatal("apply did not append the exact reviewed payload")
	}

	replay, err := m4BuildApply(f.manifest, preview.PreviewHash, "")
	if err != nil || replay.PreviewHash != out.PreviewHash || len(replay.Files) != len(out.Files) {
		t.Fatalf("replay apply: %+v %v", replay, err)
	}
	afterReplay, err := os.ReadFile(aggregatePath)
	if err != nil || !bytes.Equal(after, afterReplay) {
		t.Fatal("replay apply appended twice")
	}
}

func TestM4ReleaseApplyRejectsStaleBase(t *testing.T) {
	f := m4CLITestSetup(t)
	preview, err := m4BuildPreview(f.manifest)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	aggregatePath := filepath.Join(f.campaign, "Session Notes.md")
	before, err := os.ReadFile(aggregatePath)
	if err != nil {
		t.Fatal(err)
	}
	changed := append(append([]byte(nil), before...), []byte("\nPersonal note added after preview.\n")...)
	m4CLITestWriteFile(t, aggregatePath, changed, 0o644)
	if _, err := m4BuildApply(f.manifest, preview.PreviewHash, preview.Edition); err == nil {
		t.Fatal("stale base must be rejected")
	}
	after, err := os.ReadFile(aggregatePath)
	if err != nil || !bytes.Equal(changed, after) {
		t.Fatal("stale base overwrite happened")
	}
}

func TestM4ReleaseRejectsUnsafeInputs(t *testing.T) {
	run := func(t *testing.T, name string, setup func(*testing.T) *m4CLITestFixture, mutate func(*testing.T, *m4CLITestFixture) string) {
		t.Helper()
		f := setup(t)
		manifest := f.manifest
		if mutate != nil {
			manifest = mutate(t, f)
		}
		if _, err := m4BuildPreview(manifest); err == nil {
			t.Fatalf("%s: expected rejection", name)
		}
	}

	t.Run("group readable manifest", func(t *testing.T) {
		run(t, "manifest mode", m4CLITestSetup, func(t *testing.T, f *m4CLITestFixture) string {
			return f.writeManifest(t, nil, 0o644)
		})
	})
	t.Run("missing fixture marker", func(t *testing.T) {
		run(t, "marker", m4CLITestSetup, func(t *testing.T, f *m4CLITestFixture) string {
			if err := os.Remove(filepath.Join(f.fixture, m4FixtureMarkerName)); err != nil {
				t.Fatal(err)
			}
			return f.manifest
		})
	})
	t.Run("wrong fixture marker", func(t *testing.T) {
		run(t, "marker value", m4CLITestSetup, func(t *testing.T, f *m4CLITestFixture) string {
			m4CLITestWriteFile(t, filepath.Join(f.fixture, m4FixtureMarkerName), []byte("synthetic-other\n"), 0o600)
			return f.manifest
		})
	})
	t.Run("state overlaps fixture", func(t *testing.T) {
		run(t, "overlap", m4CLITestSetup, func(t *testing.T, f *m4CLITestFixture) string {
			return f.writeManifest(t, func(m *m4ReleaseManifest) { m.StateDir = "fixture/state" }, 0o600)
		})
	})
	t.Run("result inside fixture", func(t *testing.T) {
		run(t, "result overlap", m4CLITestSetup, func(t *testing.T, f *m4CLITestFixture) string {
			return f.writeManifest(t, func(m *m4ReleaseManifest) { m.ResultPath = "fixture/out/result.json" }, 0o600)
		})
	})
	t.Run("unknown live URL field", func(t *testing.T) {
		run(t, "url", m4CLITestSetup, func(t *testing.T, f *m4CLITestFixture) string {
			data, err := os.ReadFile(f.manifest)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			fields["modelEndpoint"] = "https://live.example.test/v1/chat/completions"
			data, err = json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			m4CLITestWriteFile(t, f.manifest, data, 0o600)
			return f.manifest
		})
	})
	t.Run("ambiguous result path", func(t *testing.T) {
		run(t, "ambiguous result", m4CLITestSetup, func(t *testing.T, f *m4CLITestFixture) string {
			return f.writeManifest(t, func(m *m4ReleaseManifest) { m.Output = "out/result.json" }, 0o600)
		})
	})
	t.Run("private result provenance", func(t *testing.T) {
		run(t, "provenance", m4CLITestSetup, func(t *testing.T, f *m4CLITestFixture) string {
			f.writeResult(t, func(r *m4EngineOutput) { r.Provenance = editorialCaptionsProvenance })
			return f.manifest
		})
	})
	t.Run("held result", func(t *testing.T) {
		run(t, "held", m4CLITestSetup, func(t *testing.T, f *m4CLITestFixture) string {
			f.writeResult(t, func(r *m4EngineOutput) { r.Status = "held" })
			return f.manifest
		})
	})
	t.Run("existing result effects", func(t *testing.T) {
		run(t, "effects", m4CLITestSetup, func(t *testing.T, f *m4CLITestFixture) string {
			f.writeResult(t, func(r *m4EngineOutput) {
				r.Receipts = []chronicler.Receipt{{Destination: "Vault", State: "verified"}}
			})
			return f.manifest
		})
	})
	t.Run("private caption archive", func(t *testing.T) {
		run(t, "private source", m4CLITestSetup, func(t *testing.T, f *m4CLITestFixture) string {
			archive := m4CLITestArchive(t, m4CLITestInfo("private-captions-unverified-venue-identity-run-cli-1"))
			m4CLITestWriteFile(t, f.archive, archive, 0o600)
			f.manifestV.ArchiveSHA256 = ""
			return f.writeManifest(t, nil, 0o600)
		})
	})
	t.Run("gate environment mismatch", func(t *testing.T) {
		run(t, "gate", m4CLITestSetup, func(t *testing.T, f *m4CLITestFixture) string {
			t.Setenv(chronicler.M4RehearsalIDEnv, "synthetic-other")
			return f.manifest
		})
	})
}
