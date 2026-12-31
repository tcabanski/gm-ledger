// SPDX-License-Identifier: GPL-3.0-or-later
package chronicler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const m4TestEnvironment = "rehearsal-test"

const m4ExistingAggregate = "# #40: Earlier\n\nEarlier play.\n\n# #41: Scenes\n<!-- played-history -->\n\n## First Scene\n\nFirst scene text.\n\n## Second Scene\n\nSecond scene text.\n<!-- /played-history -->\n"

func m4TestFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func m4TestRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func m4TestSetup(t *testing.T, withChronicle bool) (M4ReleaseRequest, string) {
	t.Helper()
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	vault := filepath.Join(base, "vault")
	state := filepath.Join(base, "state")
	if err := os.Mkdir(vault, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	campaignRel := filepath.Join("Campaigns", "Test")
	campaign := filepath.Join(vault, campaignRel)
	if err := os.MkdirAll(campaign, 0o755); err != nil {
		t.Fatal(err)
	}
	m4TestFile(t, filepath.Join(campaign, "Session Notes.md"), []byte(m4ExistingAggregate), 0o644)
	if withChronicle {
		m4TestFile(t, filepath.Join(campaign, "Test Campaign Summary So Far.md"), []byte("# #41: Scenes\n\nExisting summary prefix.\n"), 0o644)
	}
	t.Setenv(M4RehearsalFlagEnv, "1")
	t.Setenv(M4RehearsalIDEnv, m4TestEnvironment)
	req := M4ReleaseRequest{
		Approved:         true,
		EnvironmentID:    m4TestEnvironment,
		VaultRoot:        vault,
		CampaignDir:      campaignRel,
		StateDir:         state,
		RunID:            "run-0042",
		Edition:          "edition-1",
		CampaignRevision: "rev-1",
		ControlVersions:  map[string]string{"prompt": "v1", "review": "v2"},
		Number:           42,
		Title:            "The Crossing",
		PlayedDate:       "Monday, 2 January 2006",
		Documents: []Document{
			{Kind: "full", State: "accepted", Revision: 3, Text: "# The Crossing\n\n## Opening\n\nThe crossing began.\n\n## Closing\n\nThey crossed.\n"},
			{Kind: "dramatic", State: "accepted", Revision: 2, Text: "# Dramatic\n\n## Overture\n\nA dramatic opener.\n"},
			{Kind: "snarky", State: "omitted"},
			{Kind: "limerick", State: "accepted with warnings", Revision: 1, Text: "There once was a crossing at night."},
		},
		Cues: []Cue{
			{Number: "1", Start: 0, End: 1200 * time.Millisecond, Speaker: "GM", Text: "Welcome to the crossing."},
			{Number: "2", Start: 1200 * time.Millisecond, End: 1200 * time.Millisecond, Speaker: "GM", Text: "The gate opens."},
			{Number: "3", Start: 1500 * time.Millisecond, End: 2700 * time.Millisecond, Speaker: "PLAYER", Text: "We step through."},
		},
		Speakers: map[string]string{"GM": "Game Master", "PLAYER": "Mira"},
	}
	if withChronicle {
		req.Documents = append(req.Documents, Document{Kind: "campaign so far", State: "accepted", Revision: 4, Text: "Campaign continued."})
	}
	return req, campaign
}

func m4TestCampaignPath(req M4ReleaseRequest, rel string) string {
	return filepath.Join(req.VaultRoot, filepath.FromSlash(req.CampaignDir), filepath.FromSlash(rel))
}

func m4TestVaultFiles(t *testing.T, root string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			out[filepath.ToSlash(rel)] = data
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func m4TestParts(parts []SourcePart) (string, string) {
	var headings, text strings.Builder
	for _, part := range parts {
		headings.WriteString(part.Heading)
		headings.WriteByte('\n')
		text.WriteString(part.Text)
		text.WriteByte('\n')
	}
	return headings.String(), text.String()
}

func m4TestRemoveStage(t *testing.T, req M4ReleaseRequest, index int) {
	t.Helper()
	path := m4StagePath(req.StateDir, req.RunID, index)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func m4TestAdoptDir(t *testing.T, req M4ReleaseRequest, journal *m4ReleaseJournal, rel string) {
	t.Helper()
	index := -1
	for i := range journal.Plan.Dirs {
		if journal.Plan.Dirs[i].Path == rel {
			index = i
			break
		}
	}
	if index < 0 {
		t.Fatalf("missing directory pin for %s", rel)
	}
	if journal.Plan.Dirs[index].Exists {
		return
	}
	path := filepath.Join(req.VaultRoot, filepath.FromSlash(rel))
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	dev, ino, ok := m4StatIdentity(info)
	if !ok {
		t.Fatalf("directory identity unavailable for %s", rel)
	}
	journal.Plan.Dirs[index].Exists = true
	journal.Plan.Dirs[index].Created = true
	journal.Plan.Dirs[index].Device = dev
	journal.Plan.Dirs[index].Inode = ino
}

// m4TestSimulateCrash advances a prepared journal and vault to the durable
// state of the real release loop at one file and phase. "pinned" is after the
// new directory is created and its pin persisted; "committed" is after the
// target rename but before the verified journal entry is persisted.
func m4TestSimulateCrash(t *testing.T, req M4ReleaseRequest, index int, phase string) {
	t.Helper()
	journal, exists, err := m4LoadJournal(req.StateDir, req.RunID)
	if err != nil || !exists {
		t.Fatalf("journal exists=%v err=%v", exists, err)
	}
	for i := 0; i < index; i++ {
		f := journal.Plan.Files[i]
		mode := os.FileMode(f.Mode)
		if mode == 0 {
			mode = 0o644
		}
		m4TestAdoptDir(t, req, journal, filepath.Dir(f.Path))
		m4TestFile(t, filepath.Join(req.VaultRoot, f.Path), f.Data, mode)
		m4TestRemoveStage(t, req, i)
		journal.Entries[i].State = "verified"
	}
	f := journal.Plan.Files[index]
	mode := os.FileMode(f.Mode)
	if mode == 0 {
		mode = 0o644
	}
	stagePath := m4StagePath(req.StateDir, req.RunID, index)
	if err := m4SetStageMode(stagePath, mode); err != nil {
		t.Fatal(err)
	}
	createOp := f.BaseHash == ""
	if createOp {
		journal.Entries[index].State = "writing"
	} else {
		journal.Entries[index].State = "replacing"
	}
	journal.Started = true
	target := filepath.Join(req.VaultRoot, f.Path)
	parentRel := filepath.Dir(f.Path)
	switch phase {
	case "intent":
		// Durable intent only; no directory creation or target write yet.
	case "pinned":
		m4TestAdoptDir(t, req, journal, parentRel)
	case "committed":
		m4TestAdoptDir(t, req, journal, parentRel)
		if err := m4WriteJournal(req.StateDir, journal, false); err != nil {
			t.Fatal(err)
		}
		m4TestFile(t, target, f.Data, mode)
		if createOp {
			m4TestRemoveStage(t, req, index)
		} else {
			m4TestFile(t, stagePath, f.Base, mode)
		}
		return
	case "verified":
		m4TestAdoptDir(t, req, journal, parentRel)
		m4TestFile(t, target, f.Data, mode)
		m4TestRemoveStage(t, req, index)
		journal.Entries[index].State = "verified"
	default:
		t.Fatalf("unknown crash phase %q", phase)
	}
	if err := m4WriteJournal(req.StateDir, journal, false); err != nil {
		t.Fatal(err)
	}
}

func m4TestAssertRecovered(t *testing.T, req M4ReleaseRequest, plan M4Plan, receipt M4ReleaseReceipt, err error) {
	t.Helper()
	if err != nil || !receipt.Verified || receipt.Delivery != "none" || len(receipt.Files) != len(plan.Files) {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	for i, f := range plan.Files {
		got := m4TestRead(t, filepath.Join(req.VaultRoot, f.Path))
		if !bytes.Equal(got, f.Data) {
			t.Fatalf("target %s bytes differ from intended", f.Path)
		}
		rf := receipt.Files[i]
		if rf.Path != f.Path || rf.IntendedHash != f.IntendedHash || rf.State != "verified" || !rf.Verified {
			t.Fatalf("receipt file %d=%+v want path=%s hash=%s verified", i, rf, f.Path, f.IntendedHash)
		}
	}
	files := m4TestVaultFiles(t, req.VaultRoot)
	if len(files) != len(plan.Files) {
		t.Fatalf("vault regular files=%d, want %d: %v", len(files), len(plan.Files), files)
	}
	journal, exists, err := m4LoadJournal(req.StateDir, req.RunID)
	if err != nil || !exists {
		t.Fatalf("final journal exists=%v err=%v", exists, err)
	}
	if !journal.Done || journal.Held != "" || journal.Receipt == nil || !journal.Receipt.Verified {
		t.Fatalf("final journal done=%v held=%q receipt=%+v", journal.Done, journal.Held, journal.Receipt)
	}
	if stages, err := filepath.Glob(filepath.Join(req.StateDir, "m4-release-"+req.RunID+"-*.stage")); err != nil || len(stages) != 0 {
		t.Fatalf("staging residue=%v err=%v", stages, err)
	}
}

func TestM4PublishRehearsalManifestAggregateAndReplay(t *testing.T) {
	req, campaign := m4TestSetup(t, true)
	oldAggregate := m4TestRead(t, filepath.Join(campaign, "Session Notes.md"))
	oldChronicle := m4TestRead(t, filepath.Join(campaign, "Test Campaign Summary So Far.md"))

	plan, err := M4PrepareRehearsal(req)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Files) != 7 {
		t.Fatalf("planned files=%d, want 7", len(plan.Files))
	}
	if got := m4TestRead(t, filepath.Join(campaign, "Session Notes.md")); !bytes.Equal(got, oldAggregate) {
		t.Fatal("prepare changed aggregate before release")
	}
	if _, err := os.Lstat(filepath.Join(campaign, "Transcripts")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("prepare created Transcripts: %v", err)
	}

	receipt, err := M4PublishRehearsal(req)
	if err != nil {
		t.Fatal(err)
	}
	if !receipt.Verified || receipt.Delivery != "none" || len(receipt.Files) != 7 {
		t.Fatalf("receipt=%+v", receipt)
	}

	expectedPaths := []string{
		"Transcripts/0042 - The Crossing.notes-transcript.md",
		"Transcripts/0042 - The Crossing.srt",
		"Session Notes/0042 - The Crossing.md",
		"Session Notes (dramatic)/0042 - The Crossing - dramatic.md",
		"Session Notes (limerick)/0042 - The Crossing - limerick.md",
		"Session Notes.md",
		"Test Campaign Summary So Far.md",
	}
	for _, rel := range expectedPaths {
		path := m4TestCampaignPath(req, rel)
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("missing published file %s: %v", rel, err)
		}
	}
	if _, err := os.Lstat(m4TestCampaignPath(req, "Session Notes (snarky)")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("omitted snarky document created a path: %v", err)
	}

	files := m4TestVaultFiles(t, req.VaultRoot)
	if len(files) != 7 {
		t.Fatalf("vault regular files=%d, want 7: %v", len(files), files)
	}
	for rel := range files {
		if strings.Contains(rel, "Session 42") || strings.HasPrefix(filepath.Base(rel), ".chronicler-") {
			t.Fatalf("unexpected residue path %s", rel)
		}
	}

	afterAggregate := m4TestRead(t, filepath.Join(campaign, "Session Notes.md"))
	if !bytes.HasPrefix(afterAggregate, oldAggregate) {
		t.Fatal("aggregate prefix bytes changed")
	}
	if got := bytes.Count(afterAggregate, []byte("# #42: The Crossing")); got != 1 {
		t.Fatalf("aggregate appended heading count=%d, want 1", got)
	}
	parts, err := splitHistory("", afterAggregate, unspecifiedHistory)
	if err != nil {
		t.Fatalf("published aggregate does not reimport: %v", err)
	}
	oldScenesHeading, oldScenesText := m4TestParts(parts[41])
	for _, want := range []string{"## First Scene", "## Second Scene"} {
		if !strings.Contains(oldScenesHeading, want) {
			t.Fatalf("existing scene heading %q lost: %q", want, oldScenesHeading)
		}
	}
	for _, want := range []string{"First scene text.", "Second scene text."} {
		if !strings.Contains(oldScenesText, want) {
			t.Fatalf("existing scene text %q lost: %q", want, oldScenesText)
		}
	}
	newHeading, newText := m4TestParts(parts[42])
	for _, want := range []string{"# #42: The Crossing", "## Opening", "## Closing"} {
		if !strings.Contains(newHeading, want) {
			t.Fatalf("new scene heading %q lost: %q", want, newHeading)
		}
	}
	for _, want := range []string{"Monday, 2 January 2006", "The crossing began.", "They crossed."} {
		if !strings.Contains(newText, want) {
			t.Fatalf("new played text %q lost: %q", want, newText)
		}
	}

	fullDoc := m4TestRead(t, m4TestCampaignPath(req, "Session Notes/0042 - The Crossing.md"))
	if !bytes.Contains(fullDoc, []byte("## Opening")) || !bytes.Contains(fullDoc, []byte("## Closing")) {
		t.Fatalf("standalone session note lost scene headings: %s", fullDoc)
	}
	fullParts, err := splitHistory("", fullDoc, 42)
	if err != nil || len(fullParts[42]) == 0 {
		t.Fatalf("standalone session note does not reimport: %v", err)
	}
	fullHeading, fullText := m4TestParts(fullParts[42])
	if !strings.Contains(fullHeading, "## Opening") || !strings.Contains(fullHeading, "## Closing") ||
		!strings.Contains(fullText, "The crossing began.") || !strings.Contains(fullText, "They crossed.") {
		t.Fatalf("standalone session note round trip incomplete: heading=%q text=%q", fullHeading, fullText)
	}

	afterChronicle := m4TestRead(t, filepath.Join(campaign, "Test Campaign Summary So Far.md"))
	if !bytes.HasPrefix(afterChronicle, oldChronicle) || bytes.Count(afterChronicle, []byte("Campaign continued.")) != 1 {
		t.Fatalf("chronicle not appended once: %q", afterChronicle)
	}

	srtCues, err := ParseSubtitles(m4TestRead(t, m4TestCampaignPath(req, "Transcripts/0042 - The Crossing.srt")), "srt")
	if err != nil {
		t.Fatalf("generated SRT failed reimport: %v", err)
	}
	if len(srtCues) != 3 {
		t.Fatalf("SRT cues=%d, want 3", len(srtCues))
	}
	wantSpeakers := []string{"Game Master", "Game Master", "Mira"}
	wantTexts := []string{"Welcome to the crossing.", "The gate opens.", "We step through."}
	for i, cue := range srtCues {
		if cue.Number != fmt.Sprintf("%d", i+1) || cue.Speaker != wantSpeakers[i] || cue.Text != wantTexts[i] {
			t.Fatalf("SRT cue %d=%+v", i, cue)
		}
	}
	if srtCues[1].Start != srtCues[1].End {
		t.Fatalf("zero-duration cue timing changed: %v -> %v", srtCues[1].Start, srtCues[1].End)
	}
	transcriptMD := m4TestRead(t, m4TestCampaignPath(req, "Transcripts/0042 - The Crossing.notes-transcript.md"))
	transcriptParts, err := splitHistory("", transcriptMD, 42)
	if err != nil || len(transcriptParts[42]) == 0 {
		t.Fatalf("transcript markdown does not reimport: %v", err)
	}
	_, transcriptText := m4TestParts(transcriptParts[42])
	for _, want := range []string{"Game Master: Welcome to the crossing.", "Game Master: The gate opens.", "Mira: We step through."} {
		if !strings.Contains(transcriptText, want) {
			t.Fatalf("transcript order/label missing %q: %q", want, transcriptText)
		}
	}

	journalPath := m4JournalPath(req.StateDir, req.RunID)
	info, err := os.Stat(journalPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("journal mode=%v err=%v", info, err)
	}
	journal, exists, err := m4LoadJournal(req.StateDir, req.RunID)
	if err != nil || !exists || !journal.Done || journal.Receipt == nil {
		t.Fatalf("journal=%+v exists=%v err=%v", journal, exists, err)
	}
	foundAggregateBase := false
	for _, f := range journal.Plan.Files {
		if f.Kind == "aggregate" {
			foundAggregateBase = true
			if !bytes.Equal(f.Base, oldAggregate) || f.BaseHash != releaseHash(oldAggregate) {
				t.Fatal("journal did not preserve prior aggregate bytes privately")
			}
		}
	}
	if !foundAggregateBase {
		t.Fatal("journal missing aggregate base")
	}

	replay, err := M4PublishRehearsal(req)
	if err != nil {
		t.Fatal(err)
	}
	if replay.Delivery != "none" || !replay.Verified {
		t.Fatalf("replay receipt=%+v", replay)
	}
	if got := m4TestRead(t, filepath.Join(campaign, "Session Notes.md")); !bytes.Equal(got, afterAggregate) {
		t.Fatal("replay appended a second account")
	}
	if got := m4TestRead(t, filepath.Join(campaign, "Test Campaign Summary So Far.md")); !bytes.Equal(got, afterChronicle) {
		t.Fatal("replay appended a second chronicle passage")
	}
	if stages, err := filepath.Glob(filepath.Join(req.StateDir, "m4-release-"+req.RunID+"-*.stage")); err != nil || len(stages) != 0 {
		t.Fatalf("staging residue=%v err=%v", stages, err)
	}

	t.Run("next session uses released history without replay", func(t *testing.T) {
		var mu sync.Mutex
		var requests []ledgerObservedRequest
		next := ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			observed, ok := ledgerObserveRequest(t, body)
			if !ok {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			mu.Lock()
			requests = append(requests, observed)
			mu.Unlock()
			switch {
			case strings.HasPrefix(observed.version, analysisVersion):
				ledgerModelResponse(w, ledgerAnalysis)
			case strings.HasPrefix(observed.version, verifierVersion):
				ledgerModelResponse(w, ledgerCleanVerification)
			case strings.HasPrefix(observed.version, outlineVersion):
				ledgerOutlineResponse(t, w, observed.user)
			case strings.HasPrefix(observed.version, outlineReviewVersion):
				ledgerModelResponse(w, ledgerCleanReview)
			case strings.HasPrefix(observed.version, limerickCandidateVersion):
				poem := ledgerLimerickWinner
				if !strings.Contains(observed.system, "reversal") {
					if strings.Contains(observed.system, "escalation") {
						poem = ledgerLimerickOtherOne
					} else {
						poem = ledgerLimerickOtherTwo
					}
				}
				ledgerModelResponse(w, poem)
			case strings.HasPrefix(observed.version, limerickSelectionVersion):
				ledgerModelResponse(w, `{"winner":1}`)
			case strings.HasPrefix(observed.version, compressorVersion):
				ledgerModelResponse(w, `{"edits":[]}`)
			case strings.HasPrefix(observed.version, WriterPromptVersion):
				ledgerWriterResponse(t, w, observed.user)
			case strings.HasPrefix(observed.version, ReviewPromptVersion):
				ledgerReviewResponse(t, w, observed.user)
			default:
				t.Errorf("unexpected model request version %q", observed.version)
				http.Error(w, "unexpected request", http.StatusInternalServerError)
			}
		})
		next.Number = 43
		next.StrictHistory = true
		nextCampaign := filepath.Join(next.VaultDir, "RPG", "Campaigns", next.Folder)
		if err := os.MkdirAll(nextCampaign, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"Session Notes.md", "Test Campaign Summary So Far.md"} {
			data, err := os.ReadFile(filepath.Join(campaign, name))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(nextCampaign, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}

		result, err := Generate(context.Background(), next)
		if err != nil {
			t.Fatalf("next Generate: %v", err)
		}
		if result.Status != "review" || len(result.Documents) != 6 || len(result.Receipts) != 0 {
			t.Fatalf("next result status=%q documents=%d receipts=%d reason=%q", result.Status, len(result.Documents), len(result.Receipts), result.Reason)
		}
		mu.Lock()
		recorded := append([]ledgerObservedRequest(nil), requests...)
		mu.Unlock()
		analyses, chronicleWriters := 0, 0
		for _, request := range recorded {
			switch request.operation {
			case "analysis":
				analyses++
				for _, want := range []string{"The crossing began.", "They crossed."} {
					if !strings.Contains(request.user, want) {
						t.Fatalf("next analysis missing released scene text %q: %s", want, request.user)
					}
				}
			case "draft", "rewrite":
				if strings.Contains(request.user, `"kind":"cumulative"`) {
					chronicleWriters++
					if !strings.Contains(request.user, "Campaign continued.") {
						t.Fatalf("next continuation missing released summary: %s", request.user)
					}
				}
			}
		}
		if analyses != 1 || chronicleWriters == 0 {
			t.Fatalf("next model calls analysis=%d chronicle writers=%d", analyses, chronicleWriters)
		}
		if got := m4TestRead(t, filepath.Join(campaign, "Session Notes.md")); !bytes.Equal(got, afterAggregate) {
			t.Fatal("next Generate changed released aggregate")
		}
		if got := m4TestRead(t, filepath.Join(campaign, "Test Campaign Summary So Far.md")); !bytes.Equal(got, afterChronicle) {
			t.Fatal("next Generate changed released summary")
		}

		beforeReplay := len(recorded)
		again, err := Generate(context.Background(), next)
		if err != nil || again.Status != "review" || len(again.Documents) != 6 || len(again.Receipts) != 0 {
			t.Fatalf("repeat next Generate: %+v %v", again, err)
		}
		mu.Lock()
		afterReplay := len(requests)
		mu.Unlock()
		if afterReplay != beforeReplay {
			t.Fatalf("repeat next Generate replayed %d model calls", afterReplay-beforeReplay)
		}
	})
}

func TestM4RehearsalRejectsUnsafeAndConflictingRelease(t *testing.T) {
	t.Run("missing approval", func(t *testing.T) {
		req, campaign := m4TestSetup(t, true)
		req.Approved = false
		before := m4TestRead(t, filepath.Join(campaign, "Session Notes.md"))
		if _, err := M4PublishRehearsal(req); !errors.Is(err, ErrM4RehearsalRequired) {
			t.Fatalf("err=%v", err)
		}
		if !bytes.Equal(before, m4TestRead(t, filepath.Join(campaign, "Session Notes.md"))) {
			t.Fatal("invalid release changed aggregate")
		}
	})
	t.Run("rehearsal flag and environment mismatch", func(t *testing.T) {
		req, _ := m4TestSetup(t, true)
		t.Setenv(M4RehearsalFlagEnv, "0")
		if _, err := M4PublishRehearsal(req); !errors.Is(err, ErrM4RehearsalRequired) {
			t.Fatalf("flag err=%v", err)
		}
		t.Setenv(M4RehearsalFlagEnv, "1")
		t.Setenv(M4RehearsalIDEnv, "other-environment")
		if _, err := M4PublishRehearsal(req); !errors.Is(err, ErrM4RehearsalRequired) {
			t.Fatalf("environment err=%v", err)
		}
	})
	t.Run("root swap after preparation holds", func(t *testing.T) {
		req, _ := m4TestSetup(t, true)
		if _, err := M4PrepareRehearsal(req); err != nil {
			t.Fatal(err)
		}
		moved := req.VaultRoot + "-old"
		if err := os.Rename(req.VaultRoot, moved); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(req.VaultRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := M4RecoverRehearsal(req); !errors.Is(err, ErrReleaseConflict) {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("unsafe titles and paths", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(*M4ReleaseRequest)
		}{
			{"missing title", func(r *M4ReleaseRequest) { r.Title = "" }},
			{"path title", func(r *M4ReleaseRequest) { r.Title = "../escape" }},
			{"colon title", func(r *M4ReleaseRequest) { r.Title = "Bad:Name" }},
			{"overlong title", func(r *M4ReleaseRequest) { r.Title = strings.Repeat("x", m4MaxTitleRunes+1) }},
			{"escaping campaign", func(r *M4ReleaseRequest) { r.CampaignDir = "../Campaigns/Test" }},
			{"hidden campaign", func(r *M4ReleaseRequest) { r.CampaignDir = "Campaigns/.private" }},
			{"invalid cue timing", func(r *M4ReleaseRequest) { r.Cues[1].End = -time.Millisecond }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req, campaign := m4TestSetup(t, true)
				before := m4TestRead(t, filepath.Join(campaign, "Session Notes.md"))
				tc.mutate(&req)
				if _, err := M4PublishRehearsal(req); !errors.Is(err, ErrM4RehearsalRequired) {
					t.Fatalf("err=%v", err)
				}
				if !bytes.Equal(before, m4TestRead(t, filepath.Join(campaign, "Session Notes.md"))) {
					t.Fatal("invalid release changed aggregate")
				}
			})
		}
	})
	t.Run("existing numbered sibling", func(t *testing.T) {
		req, campaign := m4TestSetup(t, true)
		before := m4TestRead(t, filepath.Join(campaign, "Session Notes.md"))
		m4TestFile(t, filepath.Join(campaign, "Session Notes", "0042 - Another Title.md"), []byte("personal note"), 0o644)
		if _, err := M4PublishRehearsal(req); !errors.Is(err, ErrReleaseConflict) {
			t.Fatalf("err=%v", err)
		}
		if !bytes.Equal(before, m4TestRead(t, filepath.Join(campaign, "Session Notes.md"))) {
			t.Fatal("conflicting release changed aggregate")
		}
	})
	t.Run("duplicate aggregate number", func(t *testing.T) {
		req, campaign := m4TestSetup(t, true)
		duplicate := append([]byte(m4ExistingAggregate), []byte("# #42: Already Here\n\nOld account.\n")...)
		m4TestFile(t, filepath.Join(campaign, "Session Notes.md"), duplicate, 0o644)
		if _, err := M4PublishRehearsal(req); !errors.Is(err, ErrReleaseConflict) {
			t.Fatalf("err=%v", err)
		}
		if got := m4TestRead(t, filepath.Join(campaign, "Session Notes.md")); !bytes.Equal(got, duplicate) {
			t.Fatal("duplicate aggregate release changed existing bytes")
		}
	})
	t.Run("symlinked directory", func(t *testing.T) {
		req, campaign := m4TestSetup(t, true)
		outside := filepath.Join(filepath.Dir(req.StateDir), "outside")
		if err := os.Mkdir(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(campaign, "Transcripts")); err != nil {
			t.Fatal(err)
		}
		if _, err := M4PublishRehearsal(req); !errors.Is(err, ErrReleaseConflict) {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("symlinked aggregate", func(t *testing.T) {
		req, campaign := m4TestSetup(t, true)
		outside := filepath.Join(filepath.Dir(req.StateDir), "outside-notes.md")
		m4TestFile(t, outside, []byte(m4ExistingAggregate), 0o644)
		aggregate := filepath.Join(campaign, "Session Notes.md")
		if err := os.Remove(aggregate); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, aggregate); err != nil {
			t.Fatal(err)
		}
		if _, err := M4PublishRehearsal(req); !errors.Is(err, ErrReleaseConflict) {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("hard linked aggregate", func(t *testing.T) {
		req, campaign := m4TestSetup(t, true)
		aggregate := filepath.Join(campaign, "Session Notes.md")
		if err := os.Link(aggregate, filepath.Join(req.VaultRoot, "alias.md")); err != nil {
			t.Fatal(err)
		}
		if _, err := M4PublishRehearsal(req); !errors.Is(err, ErrReleaseConflict) {
			t.Fatalf("err=%v", err)
		}
	})
}

func TestM4RecoveryAfterPartialWritesAndConflicts(t *testing.T) {
	t.Run("original unchanged resumes", func(t *testing.T) {
		req, campaign := m4TestSetup(t, true)
		plan, err := M4PrepareRehearsal(req)
		if err != nil {
			t.Fatal(err)
		}
		receipt, err := M4RecoverRehearsal(req)
		if err != nil || !receipt.Verified {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
		aggregate := m4TestRead(t, filepath.Join(campaign, "Session Notes.md"))
		if !bytes.HasPrefix(aggregate, []byte(m4ExistingAggregate)) || bytes.Count(aggregate, []byte("# #42: The Crossing")) != 1 {
			t.Fatalf("aggregate not appended exactly once: %q", aggregate)
		}
		for _, f := range plan.Files {
			if got := m4TestRead(t, filepath.Join(req.VaultRoot, f.Path)); !bytes.Equal(got, f.Data) {
				t.Fatalf("planned target %s does not match", f.Path)
			}
		}
	})

	t.Run("every real crash phase recovers exact intended bytes", func(t *testing.T) {
		req0, _ := m4TestSetup(t, true)
		countPlan, err := M4PrepareRehearsal(req0)
		if err != nil {
			t.Fatal(err)
		}
		for _, phase := range []string{"intent", "pinned", "committed", "verified"} {
			for index := range countPlan.Files {
				phase, index := phase, index
				t.Run(fmt.Sprintf("%s-file-%d", phase, index), func(t *testing.T) {
					req, _ := m4TestSetup(t, true)
					plan, err := M4PrepareRehearsal(req)
					if err != nil {
						t.Fatal(err)
					}
					m4TestSimulateCrash(t, req, index, phase)
					receipt, err := M4RecoverRehearsal(req)
					m4TestAssertRecovered(t, req, plan, receipt, err)
				})
			}
		}
	})

	t.Run("third digest holds without overwrite", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			phase string
		}{
			{"prepared", ""},
			{"after durable intent", "intent"},
			{"after committed write", "committed"},
		} {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				req, campaign := m4TestSetup(t, true)
				plan, err := M4PrepareRehearsal(req)
				if err != nil {
					t.Fatal(err)
				}
				aggregateIndex := -1
				for i, f := range plan.Files {
					if f.Kind == "aggregate" {
						aggregateIndex = i
					}
				}
				if aggregateIndex < 0 {
					t.Fatal("plan missing aggregate")
				}
				summary := filepath.Join(campaign, "Test Campaign Summary So Far.md")
				summaryBase := m4TestRead(t, summary)
				if tc.phase != "" {
					m4TestSimulateCrash(t, req, aggregateIndex, tc.phase)
				}
				personal := []byte("# Personal Edit\n\nDo not overwrite.\n")
				aggregatePath := filepath.Join(campaign, "Session Notes.md")
				m4TestFile(t, aggregatePath, personal, 0o644)
				receipt, err := M4RecoverRehearsal(req)
				if !errors.Is(err, ErrReleaseConflict) || !errors.Is(err, ErrM4ReleaseHeld) || errors.Is(err, ErrM4RehearsalRequired) {
					t.Fatalf("receipt=%+v err=%v", receipt, err)
				}
				if got := m4TestRead(t, aggregatePath); !bytes.Equal(got, personal) {
					t.Fatal("third digest was overwritten")
				}
				if tc.phase == "" {
					if _, err := os.Lstat(filepath.Join(campaign, "Transcripts")); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("held recovery wrote other files: %v", err)
					}
				} else {
					if got := m4TestRead(t, summary); !bytes.Equal(got, summaryBase) {
						t.Fatalf("later file overwritten: %q", got)
					}
				}
				journal, exists, err := m4LoadJournal(req.StateDir, req.RunID)
				held, done := "", false
				if journal != nil {
					held, done = journal.Held, journal.Done
				}
				if err != nil || !exists || held == "" || done {
					t.Fatalf("journal held=%q done=%v exists=%v err=%v", held, done, exists, err)
				}
				if _, err := M4RecoverRehearsal(req); !errors.Is(err, ErrReleaseConflict) || !errors.Is(err, ErrM4ReleaseHeld) {
					t.Fatalf("held retry err=%v", err)
				}
				if got := m4TestRead(t, aggregatePath); !bytes.Equal(got, personal) {
					t.Fatal("held retry overwrote personal edit")
				}
			})
		}
	})

	t.Run("recovery requires rehearsal gate", func(t *testing.T) {
		req, campaign := m4TestSetup(t, true)
		plan, err := M4PrepareRehearsal(req)
		if err != nil {
			t.Fatal(err)
		}
		aggregatePath := filepath.Join(campaign, "Session Notes.md")
		original := m4TestRead(t, aggregatePath)
		t.Setenv(M4RehearsalFlagEnv, "0")
		if _, err := M4RecoverRehearsal(req); !errors.Is(err, ErrM4RehearsalRequired) {
			t.Fatalf("flag off err=%v", err)
		}
		t.Setenv(M4RehearsalFlagEnv, "1")
		t.Setenv(M4RehearsalIDEnv, "wrong-environment")
		if _, err := M4RecoverRehearsal(req); !errors.Is(err, ErrM4RehearsalRequired) {
			t.Fatalf("environment mismatch err=%v", err)
		}
		t.Setenv(M4RehearsalIDEnv, req.EnvironmentID)
		unapproved := req
		unapproved.Approved = false
		if _, err := M4RecoverRehearsal(unapproved); !errors.Is(err, ErrM4RehearsalRequired) {
			t.Fatalf("unapproved err=%v", err)
		}
		if got := m4TestRead(t, aggregatePath); !bytes.Equal(got, original) {
			t.Fatalf("gate rejection wrote aggregate: %q", got)
		}
		receipt, err := M4RecoverRehearsal(req)
		m4TestAssertRecovered(t, req, plan, receipt, err)
	})

	t.Run("swapped replacement keeps prior bytes privately", func(t *testing.T) {
		req, campaign := m4TestSetup(t, true)
		plan, err := M4PrepareRehearsal(req)
		if err != nil {
			t.Fatal(err)
		}
		aggregateIndex := -1
		for i, f := range plan.Files {
			if f.Kind == "aggregate" {
				aggregateIndex = i
			}
		}
		if aggregateIndex < 0 {
			t.Fatal("plan missing aggregate")
		}
		f := plan.Files[aggregateIndex]
		m4TestSimulateCrash(t, req, aggregateIndex, "committed")
		aggregatePath := filepath.Join(campaign, "Session Notes.md")
		stagePath := m4StagePath(req.StateDir, req.RunID, aggregateIndex)
		if got := m4TestRead(t, stagePath); !bytes.Equal(got, f.Base) {
			t.Fatal("committed swap did not leave prior bytes at stage")
		}
		receipt, err := M4RecoverRehearsal(req)
		m4TestAssertRecovered(t, req, plan, receipt, err)
		if _, err := os.Lstat(stagePath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stage residue after swap recovery: %v", err)
		}
		if got := m4TestRead(t, aggregatePath); !bytes.Equal(got, f.Data) {
			t.Fatal("swapped aggregate was not verified intended")
		}
		journal, exists, err := m4LoadJournal(req.StateDir, req.RunID)
		if err != nil || !exists || !journal.Done {
			t.Fatalf("final journal done=%v exists=%v err=%v", journal != nil && journal.Done, exists, err)
		}
		for _, file := range journal.Plan.Files {
			if file.Kind == "aggregate" && !bytes.Equal(file.Base, f.Base) {
				t.Fatal("prior aggregate bytes not retained privately")
			}
		}
	})
}

func TestM4FailureRecoveryAfterDurableIntent(t *testing.T) {
	t.Run("vanished write grant preserves prior bytes", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses directory write permission")
		}
		req, campaign := m4TestSetup(t, true)
		plan, err := M4PrepareRehearsal(req)
		if err != nil {
			t.Fatal(err)
		}
		aggregateIndex := -1
		for i, f := range plan.Files {
			if f.Kind == "aggregate" {
				aggregateIndex = i
			}
		}
		if aggregateIndex < 0 {
			t.Fatal("plan missing aggregate")
		}
		aggregatePath := filepath.Join(campaign, "Session Notes.md")
		prior := m4TestRead(t, aggregatePath)
		m4TestSimulateCrash(t, req, aggregateIndex, "intent")
		if err := os.Chmod(campaign, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(campaign, 0o755) })
		receipt, err := M4RecoverRehearsal(req)
		if !errors.Is(err, ErrReleaseConflict) || !errors.Is(err, ErrM4ReleaseHeld) {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
		if got := m4TestRead(t, aggregatePath); !bytes.Equal(got, prior) {
			t.Fatalf("prior aggregate bytes changed: %q", got)
		}
		journal, exists, err := m4LoadJournal(req.StateDir, req.RunID)
		if err != nil || !exists || journal == nil || journal.Held == "" || journal.Done {
			t.Fatalf("journal=%+v exists=%v err=%v", journal, exists, err)
		}
		if !bytes.Equal(journal.Plan.Files[aggregateIndex].Base, prior) {
			t.Fatal("journal lost exact prior aggregate bytes")
		}
		if err := os.Chmod(campaign, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := M4RecoverRehearsal(req); !errors.Is(err, ErrReleaseConflict) || !errors.Is(err, ErrM4ReleaseHeld) {
			t.Fatalf("held retry err=%v", err)
		}
		if got := m4TestRead(t, aggregatePath); !bytes.Equal(got, prior) {
			t.Fatalf("held retry changed prior aggregate: %q", got)
		}
	})

	t.Run("sync replacement after durable intent preserves third bytes", func(t *testing.T) {
		req, campaign := m4TestSetup(t, true)
		plan, err := M4PrepareRehearsal(req)
		if err != nil {
			t.Fatal(err)
		}
		aggregateIndex := -1
		for i, f := range plan.Files {
			if f.Kind == "aggregate" {
				aggregateIndex = i
			}
		}
		if aggregateIndex < 0 {
			t.Fatal("plan missing aggregate")
		}
		aggregatePath := filepath.Join(campaign, "Session Notes.md")
		prior := m4TestRead(t, aggregatePath)
		m4TestSimulateCrash(t, req, aggregateIndex, "intent")
		third := []byte("# Synced Edit\n\nKeep third bytes.\n")
		tmp := aggregatePath + ".sync"
		m4TestFile(t, tmp, third, 0o644)
		if err := os.Rename(tmp, aggregatePath); err != nil {
			t.Fatal(err)
		}
		receipt, err := M4RecoverRehearsal(req)
		if !errors.Is(err, ErrReleaseConflict) || !errors.Is(err, ErrM4ReleaseHeld) {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
		if got := m4TestRead(t, aggregatePath); !bytes.Equal(got, third) {
			t.Fatalf("third bytes changed: %q", got)
		}
		journal, exists, err := m4LoadJournal(req.StateDir, req.RunID)
		if err != nil || !exists || journal == nil || journal.Held == "" || journal.Done {
			t.Fatalf("journal=%+v exists=%v err=%v", journal, exists, err)
		}
		if !bytes.Equal(journal.Plan.Files[aggregateIndex].Base, prior) {
			t.Fatal("journal lost exact prior aggregate bytes")
		}
	})
}

func TestM4ReleaseENOSPCRecovery(t *testing.T) {
	for _, tc := range []struct {
		name  string
		third bool
	}{
		{"retry resumes after space returned", false},
		{"third bytes preserved while held", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, campaign := m4TestSetup(t, true)
			plan, err := M4PrepareRehearsal(req)
			if err != nil {
				t.Fatal(err)
			}
			aggregateIndex := -1
			for i, f := range plan.Files {
				if f.Kind == "aggregate" {
					aggregateIndex = i
				}
			}
			if aggregateIndex < 0 {
				t.Fatal("plan missing aggregate")
			}
			aggregatePath := filepath.Join(campaign, "Session Notes.md")
			prior := m4TestRead(t, aggregatePath)
			injected := 0
			m4WriteFileHook = func() error {
				if injected == 0 {
					injected++
					return syscall.ENOSPC
				}
				return nil
			}
			t.Cleanup(func() { m4WriteFileHook = nil })
			receipt, err := M4RecoverRehearsal(req)
			if !errors.Is(err, syscall.ENOSPC) || receipt.Verified || len(receipt.Files) != 0 {
				t.Fatalf("receipt=%+v err=%v", receipt, err)
			}
			if injected != 1 {
				t.Fatalf("injected writes=%d, want 1", injected)
			}
			if got := m4TestRead(t, aggregatePath); !bytes.Equal(got, prior) {
				t.Fatalf("ENOSPC changed prior bytes: %q", got)
			}
			journal, exists, err := m4LoadJournal(req.StateDir, req.RunID)
			if err != nil || !exists || journal == nil || journal.Started || journal.Done || journal.Held != "" {
				t.Fatalf("journal=%+v exists=%v err=%v", journal, exists, err)
			}
			if !bytes.Equal(journal.Plan.Files[aggregateIndex].Base, prior) {
				t.Fatal("journal lost exact prior aggregate bytes")
			}
			m4WriteFileHook = nil
			if tc.third {
				third := []byte("# Synced Edit\n\nKeep third bytes.\n")
				tmp := aggregatePath + ".sync"
				m4TestFile(t, tmp, third, 0o644)
				if err := os.Rename(tmp, aggregatePath); err != nil {
					t.Fatal(err)
				}
				receipt, err := M4RecoverRehearsal(req)
				if receipt.Verified || !errors.Is(err, ErrReleaseConflict) || !errors.Is(err, ErrM4ReleaseHeld) {
					t.Fatalf("receipt=%+v err=%v", receipt, err)
				}
				if got := m4TestRead(t, aggregatePath); !bytes.Equal(got, third) {
					t.Fatalf("third bytes changed: %q", got)
				}
				return
			}
			receipt, err = M4RecoverRehearsal(req)
			m4TestAssertRecovered(t, req, plan, receipt, err)
			got := m4TestRead(t, aggregatePath)
			if !bytes.HasPrefix(got, prior) || bytes.Count(got, []byte("# #42: The Crossing")) != 1 {
				t.Fatalf("retry aggregate not appended exactly once: %q", got)
			}
		})
	}
}

func TestM4ReleaseRealENOSPC(t *testing.T) {
	if os.Getenv("LEDGER_M4_ENOSPC_TEST") != "1" {
		t.Skip("set LEDGER_M4_ENOSPC_TEST=1 inside an isolated small tmpfs")
	}
	tmp := t.TempDir()
	var st unix.Statfs_t
	if err := unix.Statfs(tmp, &st); err != nil {
		t.Fatalf("statfs %s: %v", tmp, err)
	}
	if st.Type != unix.TMPFS_MAGIC || st.Bsize <= 0 {
		t.Fatalf("refusing real ENOSPC fill: %s is not a Linux tmpfs (type=%#x)", tmp, st.Type)
	}
	const minFree, maxFree = 1 << 20, 16 << 20
	free := uint64(st.Bavail) * uint64(st.Bsize)
	total := uint64(st.Blocks) * uint64(st.Bsize)
	if free < minFree || free > maxFree || total > maxFree {
		t.Fatalf("refusing real ENOSPC fill: %s free=%d total=%d, need fresh tmpfs with 1-16 MiB", tmp, free, total)
	}

	req, campaign := m4TestSetup(t, true)
	plan, err := M4PrepareRehearsal(req)
	if err != nil {
		t.Fatal(err)
	}
	priorFiles := m4TestVaultFiles(t, req.VaultRoot)
	aggregatePath := filepath.Join(campaign, "Session Notes.md")
	prior := m4TestRead(t, aggregatePath)

	filler, err := os.CreateTemp(t.TempDir(), "m4-enospc-fill-*")
	if err != nil {
		t.Fatal(err)
	}
	fillerPath := filler.Name()
	t.Cleanup(func() {
		_ = filler.Close()
		_ = os.Remove(fillerPath)
	})
	chunk := make([]byte, 64<<10)
	for {
		_, err := filler.Write(chunk)
		if errors.Is(err, syscall.ENOSPC) {
			break
		}
		if err != nil {
			t.Fatalf("owned filler write before ENOSPC: %v", err)
		}
	}

	receipt, err := M4RecoverRehearsal(req)
	if !errors.Is(err, syscall.ENOSPC) || receipt.Verified || len(receipt.Files) != 0 {
		t.Fatalf("real ENOSPC release receipt=%+v err=%v", receipt, err)
	}
	if !maps.EqualFunc(priorFiles, m4TestVaultFiles(t, req.VaultRoot), bytes.Equal) {
		t.Fatal("failed real ENOSPC release changed vault bytes")
	}
	if got := m4TestRead(t, aggregatePath); !bytes.Equal(got, prior) {
		t.Fatalf("readback changed prior bytes: %q", got)
	}

	if err := filler.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(fillerPath); err != nil {
		t.Fatal(err)
	}
	receipt, err = M4RecoverRehearsal(req)
	m4TestAssertRecovered(t, req, plan, receipt, err)
	got := m4TestRead(t, aggregatePath)
	if !bytes.HasPrefix(got, prior) || bytes.Count(got, []byte("# #42: The Crossing")) != 1 {
		t.Fatalf("recovered aggregate not appended exactly once: %q", got)
	}
}
