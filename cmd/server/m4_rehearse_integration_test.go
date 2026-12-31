// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gm-ledger/internal/chronicler"
	"gm-ledger/internal/ledger"
)

type m4RehearseOutputBuffer struct {
	bytes.Buffer
	limit int
}

func (b *m4RehearseOutputBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.limit {
		return 0, io.ErrShortWrite
	}
	return b.Buffer.Write(p)
}

func TestM4ReleaseOperatorRehearsalIntegration(t *testing.T) {
	if os.Getenv("LEDGER_M4_REHEARSAL_TEST") != "1" {
		t.Skip("set LEDGER_M4_REHEARSAL_TEST=1 to run the joined synthetic PostgreSQL M4 operator rehearsal test")
	}
	const testEnvironment = "synthetic-m4-rehearsal-test"
	root, environment, role := os.Getenv("LEDGER_SANDBOX"), os.Getenv("LEDGER_ENV"), os.Getenv("LEDGER_DB_USER")
	if root == "" || environment == "" || role == "" {
		t.Fatal("LEDGER_M4_REHEARSAL_TEST=1 requires LEDGER_SANDBOX, LEDGER_ENV and LEDGER_DB_USER")
	}
	if environment != testEnvironment {
		t.Fatalf("LEDGER_ENV must be exactly %q, got %q", testEnvironment, environment)
	}
	if resolved, err := filepath.EvalSymlinks(root); err != nil || resolved != root {
		t.Fatalf("LEDGER_SANDBOX must be canonical: %v", err)
	}

	workerBin := os.Getenv("LEDGER_M4_WORKER_BIN")
	var repo, buildDir string
	buildBinary := func(name, pkg string) string {
		t.Helper()
		if buildDir == "" {
			var err error
			repo, err = filepath.Abs(filepath.Join("..", ".."))
			if err != nil {
				t.Fatal(err)
			}
			buildDir = t.TempDir()
			if resolved, err := filepath.EvalSymlinks(buildDir); err == nil {
				buildDir = resolved
			}
		}
		bin := filepath.Join(buildDir, name)
		cmd := exec.Command("go", "build", "-o", bin, pkg)
		cmd.Dir = repo
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		if err := cmd.Run(); err != nil {
			t.Fatalf("build actual %s CLI: %v", name, err)
		}
		return bin
	}
	if workerBin == "" {
		workerBin = buildBinary("worker", "./cmd/worker")
	}
	if resolved, err := filepath.EvalSymlinks(workerBin); err == nil {
		workerBin = resolved
	}
	t.Setenv("LEDGER_M4_WORKER_BIN", workerBin)
	serverBin := buildBinary("server", "./cmd/server")

	writeFile := func(path string, data []byte, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, data, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	removeDir := func(path string) {
		t.Cleanup(func() { _ = os.RemoveAll(path) })
	}
	rel := func(path string) string {
		t.Helper()
		value, err := filepath.Rel(root, path)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}

	ctx := context.Background()
	runServerRehearseRelease := func(manifestPath string) m4RehearseOutput {
		t.Helper()
		runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(runCtx, serverBin, "rehearse-release", manifestPath)
		cmd.Env = []string{
			"LEDGER_ENV=" + environment,
			"LEDGER_SANDBOX=" + root,
			"LEDGER_DB_USER=" + role,
			"LEDGER_M4_WORKER_BIN=" + workerBin,
		}
		var stdout m4RehearseOutputBuffer
		stdout.limit = m4RehearseOutputLimit
		cmd.Stdout = &stdout
		cmd.Stderr = io.Discard
		if err := cmd.Run(); err != nil {
			t.Fatalf("actual server rehearse-release: %v", err)
		}
		if stdout.Len() == 0 {
			t.Fatal("actual server rehearse-release output invalid")
		}
		var out m4RehearseOutput
		if err := m4StrictJSON(stdout.Bytes(), &out); err != nil {
			t.Fatalf("actual server rehearse-release output invalid: %v", err)
		}
		if out.EnvironmentID != environment || out.RunID == "" || out.Edition == "" || out.PreviewHash == "" ||
			out.CampaignDestination != "fake-fixture-only" || !out.Receipt.Verified ||
			out.Receipt.Delivery != "none" || out.Receipt.EnvironmentID != environment ||
			out.Receipt.RunID != out.RunID || out.Receipt.Edition != out.Edition ||
			out.Effects.EnvironmentID != environment || out.Effects.RunID != out.RunID ||
			out.Effects.Edition != out.Edition {
			t.Fatalf("actual server rehearse-release binding invalid: %+v", out)
		}
		return out
	}
	const (
		runID       = "run-join-1"
		edition     = "edition-join-1"
		campaignID  = "synthetic-m4-join-campaign"
		playedSlot  = "joined-played"
		nextSlot    = "joined-next"
		gmID        = "synthetic-m4-join-gm"
		approvedRev = int64(7)
	)
	fixture, err := os.MkdirTemp(root, "m4-join-fixture-")
	if err != nil {
		t.Fatal(err)
	}
	removeDir(fixture)
	outDir, err := os.MkdirTemp(root, "m4-join-out-")
	if err != nil {
		t.Fatal(err)
	}
	removeDir(outDir)
	manifestDir, err := os.MkdirTemp(root, "m4-join-manifests-")
	if err != nil {
		t.Fatal(err)
	}
	removeDir(manifestDir)
	workerState, err := os.MkdirTemp(root, "m4-join-worker-state-")
	if err != nil {
		t.Fatal(err)
	}
	removeDir(workerState)
	effectsState, err := os.MkdirTemp(root, "m4-join-effects-")
	if err != nil {
		t.Fatal(err)
	}
	removeDir(effectsState)

	campaignDir := filepath.Join(fixture, "Campaigns", "Test")
	if err := os.MkdirAll(campaignDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(campaignDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(filepath.Join(fixture, ".gm-ledger-m4-rehearsal"), []byte(environment+"\n"), 0o600)
	originalSource := []byte("Retain this synthetic original source.\n")
	sourcePath := filepath.Join(campaignDir, "Source.md")
	writeFile(sourcePath, originalSource, 0o644)
	originalAggregate := []byte("# #40: Earlier\n\nEarlier play.\n\n# #41: Scenes\n<!-- played-history -->\n\n## First Scene\n\nFirst scene text.\n<!-- /played-history -->\n")
	aggregatePath := filepath.Join(campaignDir, "Session Notes.md")
	writeFile(aggregatePath, originalAggregate, 0o644)
	existingChronicle := []byte("# #41: Scenes\n\nExisting chronicle prefix.\n")
	chroniclePath := filepath.Join(campaignDir, "Campaign Summary So Far.md")
	writeFile(chroniclePath, existingChronicle, 0o644)

	reviewedBody := "## Scene\n\nThe synthetic bell rang across the hall."
	dramaticBody := "## Dramatic\n\nThe synthetic bell rang in a darker key."
	snarkyBody := "## Snarky\n\nThe synthetic bell rang with a smirk."
	limerickBody := "There once was a bell in the hall,\nWhose ringing astonished us all.\nIt clanged and it chimed,\nWith rhythm well-timed,\nAnd answered the synthetic call."
	cumulativePassage := "## Campaign\n\nThe synthetic campaign continues."
	reviewedText := "# The Brass Bell\n\n" + reviewedBody
	result := struct {
		chronicler.Result
		Provenance string `json:"provenance,omitempty"`
	}{
		Result: chronicler.Result{
			Status: "review", RunID: runID, ModelRevision: "model-rev-join-1",
			Documents: []chronicler.Document{
				{Kind: "full", State: "accepted", Revision: 1, Text: reviewedText},
				{Kind: "dramatic", State: "accepted", Revision: 2, Text: "# The Brass Bell\n\n" + dramaticBody},
				{Kind: "snarky", State: "accepted", Revision: 3, Text: "# The Brass Bell\n\n" + snarkyBody},
				{Kind: "limerick", State: "accepted", Revision: 4, Text: "# The Brass Bell\n\n" + limerickBody},
				{Kind: "cumulative", State: "accepted", Revision: 5, Text: cumulativePassage},
			},
		},
	}
	resultData, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	resultPath := filepath.Join(outDir, "result.json")
	writeFile(resultPath, resultData, 0o600)

	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	info := "Recording ID: join-run-1\nGuild: Test Guild (100000000000000010)\nChannel: Table Channel (100000000000000011)\nRequester: GM (100000000000000001)\nStart Time: 2026-01-02T19:00:00Z\nTracks:\nGM (100000000000000001)\nPlayer (100000000000000002)\n"
	srt := "1\n00:10:00,000 --> 00:10:10,000\nGM: The bell rings.\n"
	for _, entry := range []struct{ name, body string }{
		{"session/info.txt", info},
		{"session/captions.srt", srt},
	} {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		header.SetMode(0o600)
		writer, err := zw.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(writer, entry.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	archiveBytes := archive.Bytes()
	archivePath := filepath.Join(outDir, runID+".zip")
	writeFile(archivePath, archiveBytes, 0o600)
	archiveSum := sha256.Sum256(archiveBytes)

	type workerReleaseManifestInput struct {
		EnvironmentID    string            `json:"environmentId"`
		FixtureRoot      string            `json:"fixtureRoot"`
		CampaignDir      string            `json:"campaignDir"`
		StateDir         string            `json:"stateDir"`
		RunID            string            `json:"runId"`
		Edition          string            `json:"edition"`
		CampaignRevision string            `json:"campaignRevision"`
		Number           int               `json:"number"`
		Title            string            `json:"title"`
		PlayedDate       string            `json:"playedDate"`
		ResultPath       string            `json:"resultPath"`
		ArchivePath      string            `json:"archivePath"`
		ArchiveSHA256    string            `json:"archiveSha256"`
		Speakers         map[string]string `json:"speakers"`
	}
	workerManifestPath := filepath.Join(manifestDir, "release.json")
	workerManifest := workerReleaseManifestInput{
		EnvironmentID: environment, FixtureRoot: rel(fixture), CampaignDir: "Campaigns/Test",
		StateDir: rel(workerState), RunID: runID, Edition: edition, CampaignRevision: "rev-join-1",
		Number: 42, Title: "The Brass Bell", PlayedDate: "Monday, 2 January 2006",
		ResultPath: rel(resultPath), ArchivePath: rel(archivePath),
		ArchiveSHA256: hex.EncodeToString(archiveSum[:]),
		Speakers:      map[string]string{"GM": "Game Master", "Player": "Mara Quill"},
	}
	workerManifestData, err := json.Marshal(workerManifest)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(workerManifestPath, workerManifestData, 0o600)

	preview, err := m4WorkerReleasePreview(ctx, workerBin, root, environment, workerManifestPath)
	if err != nil {
		t.Fatalf("actual worker release-preview: %v", err)
	}
	if preview.EnvironmentID != environment || preview.Edition != edition || preview.PreviewHash == "" {
		t.Fatalf("worker preview = %+v", preview)
	}

	now := time.Now().UTC()
	store, err := ledger.Open(ctx, root, environment, role, true)
	if err != nil {
		t.Fatalf("Open guarded synthetic store: %v", err)
	}
	t.Cleanup(func() { _ = store.DB.Close() })
	var existingCampaigns int
	if err := store.DB.QueryRowContext(ctx, `select count(*) from campaign`).Scan(&existingCampaigns); err != nil {
		t.Fatal(err)
	}
	if existingCampaigns != 0 {
		t.Fatalf("refusing test on non-fresh synthetic database with %d campaign(s)", existingCampaigns)
	}
	execSQL := func(query string, args ...any) {
		t.Helper()
		if _, err := store.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("exec %s: %v", query, err)
		}
	}
	execSQL(`insert into account (id, name) values ($1, 'Synthetic M4 Join GM')`, gmID)
	execSQL(`
		insert into campaign (id, owner_id, name, revision, status, gm_id, settings)
		values ($1, $2, 'Synthetic M4 Join', $3, 'active', $2,
			'{"mode":"full","updateNextTitle":true,"updateNextTeaser":true}'::jsonb)`,
		campaignID, gmID, approvedRev)
	playedStart := now.Add(-48 * time.Hour).UTC()
	nextStart := now.Add(48 * time.Hour).UTC()
	insertSlot := func(slotID string, number int, start time.Time) {
		t.Helper()
		execSQL(`
			insert into slot (campaign_id, id, number, date, start_at, duration_minutes, skipped)
			values ($1, $2, $3, $4::date, $5, 60, false)`,
			campaignID, slotID, number, start.Format("2006-01-02"), start)
	}
	insertSlot(playedSlot, 42, playedStart)
	insertSlot(nextSlot, 43, nextStart)
	execSQL(`
		insert into content (campaign_id, number, title, teaser, title_manual, teaser_manual)
		values ($1, 43, 'Old Next Title', 'Old Next Teaser', false, false)`, campaignID)

	manifestPath := filepath.Join(manifestDir, "joined.json")
	joinedManifest := m4RehearseManifest{
		EnvironmentID: environment, ReleaseManifest: rel(workerManifestPath),
		PreviewHash: preview.PreviewHash, Edition: edition,
		CampaignID: campaignID, PlayedSlotID: playedSlot, CampaignRevision: approvedRev,
		NextTitle: "The Next Bell", NextTeaser: "A synthetic next teaser.",
		EffectsStateDir: rel(effectsState),
		Discord:         m4RehearseDiscord{Enabled: true, GuildID: "100000000000000010", ChannelID: "100000000000000020"},
		Foundry:         m4RehearseFoundry{Enabled: true, World: "synthetic-foundry-world"},
	}
	writeJSON := func(path string, value any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(path, data, 0o600)
	}
	writeManifest := func(value m4RehearseManifest) { writeJSON(manifestPath, value) }
	writeManifest(joinedManifest)
	publishedPath := filepath.Join(campaignDir, "Session Notes", "0042 - The Brass Bell.md")
	publishedDramaticPath := filepath.Join(campaignDir, "Session Notes (dramatic)", "0042 - The Brass Bell - dramatic.md")
	var revision int64
	snapshot := func() map[string]string {
		files := map[string]string{}
		for _, dir := range []string{fixture, effectsState, workerState, outDir} {
			if err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
				if err != nil {
					return err
				}
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				if info.IsDir() {
					files[rel] = "dir:" + info.Mode().String()
					return nil
				}
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				files[rel] = info.Mode().String() + ":" + string(data)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		return files
	}
	baselineFiles := snapshot()
	assertNoChanges := func(label string) {
		t.Helper()
		got := snapshot()
		if len(got) != len(baselineFiles) {
			t.Fatalf("%s changed files: %v", label, got)
		}
		for path, value := range baselineFiles {
			if got[path] != value {
				t.Fatalf("%s changed file %s", label, path)
			}
		}
		var gotRevision int64
		if err := store.DB.QueryRowContext(ctx, `select revision from campaign where id = $1`, campaignID).Scan(&gotRevision); err != nil || gotRevision != approvedRev {
			t.Fatalf("%s changed campaign revision=%d err=%v", label, gotRevision, err)
		}
		var title, teaser sql.NullString
		if err := store.DB.QueryRowContext(ctx, `select title, teaser from content where campaign_id = $1 and number = 43`, campaignID).Scan(&title, &teaser); err != nil ||
			!title.Valid || title.String != "Old Next Title" || !teaser.Valid || teaser.String != "Old Next Teaser" {
			t.Fatalf("%s changed next content title=%q teaser=%q err=%v", label, title.String, teaser.String, err)
		}
	}
	setEnv := func(key, value string) func() {
		old, had := os.LookupEnv(key)
		if err := os.Setenv(key, value); err != nil {
			t.Fatal(err)
		}
		return func() {
			if had {
				if err := os.Setenv(key, old); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
		}
	}

	wrongApproval := joinedManifest
	wrongApproval.PreviewHash = strings.Repeat("0", 64)
	writeManifest(wrongApproval)
	if _, err := m4RunJoinedRehearsal(ctx, root, environment, role, manifestPath); err == nil {
		t.Fatal("joined rehearsal accepted a wrong preview hash")
	}
	if _, err := os.Stat(publishedPath); !os.IsNotExist(err) {
		t.Fatal("wrong preview approval wrote a release file")
	}
	staleApproval := joinedManifest
	staleApproval.CampaignRevision = approvedRev - 1
	writeManifest(staleApproval)
	if _, err := m4RunJoinedRehearsal(ctx, root, environment, role, manifestPath); err == nil {
		t.Fatal("joined rehearsal accepted a stale campaign revision")
	}
	if _, err := os.Stat(publishedPath); !os.IsNotExist(err) {
		t.Fatal("stale campaign revision wrote a release file")
	}
	if err := store.DB.QueryRowContext(ctx, `select revision from campaign where id = $1`, campaignID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if revision != approvedRev {
		t.Fatalf("rejected stale approval changed campaign revision to %d", revision)
	}
	writeManifest(joinedManifest)
	baselineFiles = snapshot()
	restoreFlag := setEnv(chronicler.M4RehearsalFlagEnv, "0")
	if _, err := m4RunJoinedRehearsal(ctx, root, environment, role, manifestPath); err == nil {
		restoreFlag()
		t.Fatal("joined rehearsal accepted explicit rehearsal flag revocation")
	}
	restoreFlag()
	assertNoChanges("explicit rehearsal flag revocation")
	restoreID := setEnv(chronicler.M4RehearsalIDEnv, "synthetic-other")
	if _, err := m4RunJoinedRehearsal(ctx, root, environment, role, manifestPath); err == nil {
		restoreID()
		t.Fatal("joined rehearsal accepted rehearsal environment mismatch")
	}
	restoreID()
	assertNoChanges("rehearsal environment mismatch")
	manifestData, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifestFields map[string]any
	if err := json.Unmarshal(manifestData, &manifestFields); err != nil {
		t.Fatal(err)
	}
	manifestFields["modelEndpoint"] = "https://live.example.test/v1/chat/completions"
	manifestData, err = json.Marshal(manifestFields)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(manifestPath, manifestData, 0o600)
	if _, err := m4RunJoinedRehearsal(ctx, root, environment, role, manifestPath); err == nil {
		t.Fatal("joined rehearsal accepted unknown live URL field")
	}
	assertNoChanges("unknown live URL field")
	writeManifest(joinedManifest)

	first := runServerRehearseRelease(manifestPath)
	if first.CampaignDestination != "fake-fixture-only" || first.EnvironmentID != environment ||
		first.RunID != runID || first.Edition != edition || first.PreviewHash != preview.PreviewHash ||
		!first.Receipt.Verified || first.Receipt.Delivery != "none" || len(first.Receipt.Files) != len(preview.Files) {
		t.Fatalf("joined first binding = %+v", first)
	}
	if first.NextContent.State != ledger.M4NextStateReady ||
		first.NextContent.Outcome != ledger.M4NextOutcomeApplied || !first.NextContent.Changed ||
		first.NextContent.Revision != approvedRev+1 || first.NextContent.Target == nil ||
		first.NextContent.Target.SlotID != nextSlot || first.NextContent.Target.Number != 43 ||
		first.NextContent.Target.Title == nil || *first.NextContent.Target.Title != "The Next Bell" ||
		first.NextContent.Target.Teaser == nil || *first.NextContent.Target.Teaser != "A synthetic next teaser." {
		t.Fatalf("joined next content = %+v", first.NextContent)
	}
	outcome := func(result ledger.M4EffectsResult, key string) ledger.M4EffectOutcome {
		t.Helper()
		for _, effect := range result.Effects {
			if effect.Key == key {
				return effect
			}
		}
		t.Fatalf("missing effect %q in %+v", key, result.Effects)
		return ledger.M4EffectOutcome{}
	}
	held := outcome(first.Effects, ledger.M4EffectDiscordNotes)
	if held.State != ledger.M4EffectStateHeld || held.Reason != ledger.M4EffectReasonUncertain || held.OperationID == "" {
		t.Fatalf("first fake Discord = %+v", held)
	}
	queued := outcome(first.Effects, ledger.M4EffectFoundryUpdate)
	if queued.State != ledger.M4EffectStateQueued || !queued.Queued || queued.OperationID == "" {
		t.Fatalf("first fake Foundry = %+v", queued)
	}
	cleanup := outcome(first.Effects, ledger.M4EffectCleanup)
	if cleanup.State != ledger.M4EffectStateSkipped || cleanup.Reason != ledger.M4EffectReasonDisabled {
		t.Fatalf("cleanup must be disabled in rehearsal = %+v", cleanup)
	}
	expectedPDF := func(title, kind, body, filename string) chronicler.SchedulerAttachmentDigest {
		t.Helper()
		pdf, err := chronicler.RenderM4PlayerPDF(title, chronicler.Document{
			Kind: kind, State: "accepted", Revision: 1, Text: body,
		})
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(pdf)
		return chronicler.SchedulerAttachmentDigest{Filename: filename, SHA256: hex.EncodeToString(sum[:])}
	}
	checkAttachments := func(got []chronicler.SchedulerAttachmentDigest, want ...chronicler.SchedulerAttachmentDigest) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("attachments = %+v, want %+v", got, want)
		}
		gotBy := make(map[string]string, len(got))
		for _, file := range got {
			gotBy[file.Filename] = file.SHA256
		}
		for _, file := range want {
			if gotBy[file.Filename] != file.SHA256 {
				t.Fatalf("attachment %q hash = %q, want %q (all=%+v)", file.Filename, gotBy[file.Filename], file.SHA256, got)
			}
		}
	}
	firstFullPDF := expectedPDF("The Brass Bell", "full", reviewedBody, "0042 - The Brass Bell.pdf")
	firstDramaticPDF := expectedPDF("The Brass Bell", "dramatic", dramaticBody, "0042 - The Brass Bell - dramatic.pdf")
	firstSnarkyPDF := expectedPDF("The Brass Bell", "snarky", snarkyBody, "0042 - The Brass Bell - snarky.pdf")
	firstLimerickPDF := expectedPDF("The Brass Bell", "limerick", limerickBody, "0042 - The Brass Bell - limerick.pdf")
	firstCumulativePDF := expectedPDF("The Brass Bell", "campaign so far", string(existingChronicle)+"\n"+cumulativePassage, "Campaign Summary So Far.pdf")

	if err := store.DB.QueryRowContext(ctx, `select revision from campaign where id = $1`, campaignID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if revision != approvedRev+1 {
		t.Fatalf("campaign revision = %d, want %d", revision, approvedRev+1)
	}
	var title, teaser sql.NullString
	if err := store.DB.QueryRowContext(ctx, `
		select title, teaser from content where campaign_id = $1 and number = 43`, campaignID).Scan(&title, &teaser); err != nil {
		t.Fatal(err)
	}
	if !title.Valid || title.String != "The Next Bell" || !teaser.Valid || teaser.String != "A synthetic next teaser." {
		t.Fatalf("next content readback title=%q teaser=%q", title.String, teaser.String)
	}
	published, err := os.ReadFile(publishedPath)
	if err != nil || !bytes.Contains(published, []byte("The synthetic bell rang across the hall.")) {
		t.Fatalf("actual worker release file missing or incomplete: %v", err)
	}
	if publishedDramatic, err := os.ReadFile(publishedDramaticPath); err != nil || !bytes.Contains(publishedDramatic, []byte(dramaticBody)) {
		t.Fatalf("actual worker dramatic release file missing or incomplete: %v", err)
	}
	aggregateAfterFirst, err := os.ReadFile(aggregatePath)
	if err != nil || !bytes.HasPrefix(aggregateAfterFirst, originalAggregate) || strings.Count(string(aggregateAfterFirst), "# #42: The Brass Bell") != 1 {
		t.Fatalf("aggregate append prefix/count invalid: %v", err)
	}
	if got, err := os.ReadFile(chroniclePath); err != nil || !bytes.HasPrefix(got, existingChronicle) || strings.Count(string(got), cumulativePassage) != 1 {
		t.Fatalf("chronicle append prefix/count invalid: %v", err)
	}
	for _, rel := range []string{
		"Transcripts/0042 - The Brass Bell.notes-transcript.md",
		"Transcripts/0042 - The Brass Bell.srt",
	} {
		if got, err := os.ReadFile(filepath.Join(campaignDir, rel)); err != nil || !strings.Contains(string(got), "Game Master: The bell rings.") {
			t.Fatalf("transcript %s missing exact cue/speaker: %v", rel, err)
		}
	}
	if got, err := os.ReadFile(sourcePath); err != nil || !bytes.Equal(got, originalSource) {
		t.Fatalf("original synthetic source changed: %v", err)
	}
	receiptFiles, err := filepath.Glob(filepath.Join(effectsState, "fake-receipts", "discord-*.json"))
	if err != nil || len(receiptFiles) != 1 {
		t.Fatalf("fake Discord persisted receipt count=%d err=%v", len(receiptFiles), err)
	}

	second := runServerRehearseRelease(manifestPath)
	if second.NextContent.Revision != approvedRev+1 || second.NextContent.Target == nil ||
		second.NextContent.Target.SlotID != nextSlot ||
		second.NextContent.Target.Title == nil || *second.NextContent.Target.Title != "The Next Bell" {
		t.Fatalf("restart next content readback = %+v", second.NextContent)
	}
	verified := outcome(second.Effects, ledger.M4EffectDiscordNotes)
	if verified.State != ledger.M4EffectStateVerified || verified.Reason != "" || verified.MessageID == "" ||
		verified.OperationID != held.OperationID {
		t.Fatalf("restart fake Discord readback = %+v", verified)
	}
	checkAttachments(verified.Attachments, firstCumulativePDF, firstDramaticPDF, firstFullPDF, firstLimerickPDF, firstSnarkyPDF)
	queuedAgain := outcome(second.Effects, ledger.M4EffectFoundryUpdate)
	if queuedAgain.State != ledger.M4EffectStateQueued || !queuedAgain.Queued ||
		queuedAgain.OperationID != queued.OperationID {
		t.Fatalf("restart fake Foundry = %+v", queuedAgain)
	}
	if err := store.DB.QueryRowContext(ctx, `select revision from campaign where id = $1`, campaignID).Scan(&revision); err != nil || revision != approvedRev+1 {
		t.Fatalf("restart changed campaign revision=%d err=%v", revision, err)
	}
	aggregateAfterSecond, err := os.ReadFile(aggregatePath)
	if err != nil || !bytes.Equal(aggregateAfterFirst, aggregateAfterSecond) {
		t.Fatalf("restart changed released aggregate: %v", err)
	}
	receiptFilesAfter, err := filepath.Glob(filepath.Join(effectsState, "fake-receipts", "discord-*.json"))
	if err != nil || len(receiptFilesAfter) != 1 {
		t.Fatalf("restart fake receipt count=%d err=%v", len(receiptFilesAfter), err)
	}

	const (
		waitRunID       = "run-wait-1"
		waitEdition     = "edition-wait-1"
		waitCampaignID  = "synthetic-m4-wait-campaign"
		waitPlayedSlot  = "wait-played"
		waitApprovedRev = int64(3)
	)
	waitBody := "## Scene\n\nNothing followed the quiet bell."
	waitResult := struct {
		chronicler.Result
		Provenance string `json:"provenance,omitempty"`
	}{
		Result: chronicler.Result{
			Status: "review", RunID: waitRunID, ModelRevision: "model-rev-wait-1",
			Documents: []chronicler.Document{{
				Kind: "full", State: "accepted", Revision: 1,
				Text: "# The Quiet Bell\n\n" + waitBody,
			}},
		},
	}
	waitResultData, err := json.Marshal(waitResult)
	if err != nil {
		t.Fatal(err)
	}
	waitResultPath := filepath.Join(outDir, "wait-result.json")
	writeFile(waitResultPath, waitResultData, 0o600)
	waitWorkerState, err := os.MkdirTemp(root, "m4-wait-worker-state-")
	if err != nil {
		t.Fatal(err)
	}
	removeDir(waitWorkerState)
	waitEffectsState, err := os.MkdirTemp(root, "m4-wait-effects-")
	if err != nil {
		t.Fatal(err)
	}
	removeDir(waitEffectsState)
	waitWorkerManifestPath := filepath.Join(manifestDir, "release-wait.json")
	waitWorkerManifest := workerReleaseManifestInput{
		EnvironmentID: environment, FixtureRoot: rel(fixture), CampaignDir: "Campaigns/Test",
		StateDir: rel(waitWorkerState), RunID: waitRunID, Edition: waitEdition, CampaignRevision: "rev-wait-1",
		Number: 44, Title: "The Quiet Bell", PlayedDate: "Monday, 9 January 2006",
		ResultPath: rel(waitResultPath), ArchivePath: rel(archivePath),
		ArchiveSHA256: hex.EncodeToString(archiveSum[:]),
		Speakers:      map[string]string{"GM": "Game Master", "Player": "Mara Quill"},
	}
	waitWorkerManifestData, err := json.Marshal(waitWorkerManifest)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(waitWorkerManifestPath, waitWorkerManifestData, 0o600)
	waitPreview, err := m4WorkerReleasePreview(ctx, workerBin, root, environment, waitWorkerManifestPath)
	if err != nil {
		t.Fatalf("waiting worker release-preview: %v", err)
	}
	execSQL(`
		insert into campaign (id, owner_id, name, revision, status, gm_id, settings)
		values ($1, $2, 'Synthetic M4 Wait', $3, 'active', $2,
			'{"mode":"full","updateNextTitle":true,"updateNextTeaser":true}'::jsonb)`,
		waitCampaignID, gmID, waitApprovedRev)
	execSQL(`
		insert into slot (campaign_id, id, number, date, start_at, duration_minutes, skipped)
		values ($1, $2, 44, $3::date, $4, 60, false)`,
		waitCampaignID, waitPlayedSlot, playedStart.Format("2006-01-02"), playedStart)
	waitJoinedManifestPath := filepath.Join(manifestDir, "joined-wait.json")
	waitJoinedManifest := m4RehearseManifest{
		EnvironmentID: environment, ReleaseManifest: rel(waitWorkerManifestPath),
		PreviewHash: waitPreview.PreviewHash, Edition: waitEdition,
		CampaignID: waitCampaignID, PlayedSlotID: waitPlayedSlot, CampaignRevision: waitApprovedRev,
		NextTitle: "Unused Next Title", NextTeaser: "Unused next teaser.",
		EffectsStateDir: rel(waitEffectsState),
		Discord:         joinedManifest.Discord,
		Foundry:         joinedManifest.Foundry,
	}
	writeJSON(waitJoinedManifestPath, waitJoinedManifest)

	waitFirst := runServerRehearseRelease(waitJoinedManifestPath)
	if !waitFirst.Receipt.Verified || waitFirst.Receipt.Delivery != "none" {
		t.Fatalf("waiting joined receipt = %+v", waitFirst.Receipt)
	}
	if waitFirst.NextContent.State != ledger.M4NextStateWaiting ||
		waitFirst.NextContent.Outcome != ledger.M4NextOutcomeWaiting ||
		waitFirst.NextContent.Changed || waitFirst.NextContent.Target != nil ||
		waitFirst.NextContent.Revision != waitApprovedRev ||
		waitFirst.NextContent.Reason != ledger.M4NextStateWaiting {
		t.Fatalf("waiting joined next content = %+v", waitFirst.NextContent)
	}
	waitDiscordHeld := outcome(waitFirst.Effects, ledger.M4EffectDiscordNotes)
	if waitDiscordHeld.State != ledger.M4EffectStateHeld || waitDiscordHeld.Reason != ledger.M4EffectReasonUncertain {
		t.Fatalf("waiting fake Discord = %+v", waitDiscordHeld)
	}
	waitFoundry := outcome(waitFirst.Effects, ledger.M4EffectFoundryUpdate)
	if waitFoundry.State != ledger.M4EffectStateSkipped || waitFoundry.Reason != ledger.M4EffectReasonDisabled || waitFoundry.Queued {
		t.Fatalf("waiting fake Foundry must be skipped disabled = %+v", waitFoundry)
	}
	if err := store.DB.QueryRowContext(ctx, `select revision from campaign where id = $1`, waitCampaignID).Scan(&revision); err != nil || revision != waitApprovedRev {
		t.Fatalf("waiting changed campaign revision=%d err=%v", revision, err)
	}
	waitPublishedPath := filepath.Join(campaignDir, "Session Notes", "0044 - The Quiet Bell.md")
	if got, err := os.ReadFile(waitPublishedPath); err != nil || !bytes.Contains(got, []byte(waitBody)) {
		t.Fatalf("waiting worker release file missing or incomplete: %v", err)
	}
	waitAggregate, err := os.ReadFile(aggregatePath)
	if err != nil || !bytes.Contains(waitAggregate, []byte("# #44: The Quiet Bell")) {
		t.Fatalf("waiting aggregate append missing: %v", err)
	}
	waitDiscordReceipts, err := filepath.Glob(filepath.Join(waitEffectsState, "fake-receipts", "discord-*.json"))
	if err != nil || len(waitDiscordReceipts) != 1 {
		t.Fatalf("waiting fake Discord receipts=%d err=%v", len(waitDiscordReceipts), err)
	}
	waitFoundryReceipts, err := filepath.Glob(filepath.Join(waitEffectsState, "fake-receipts", "foundry-*.json"))
	if err != nil || len(waitFoundryReceipts) != 0 {
		t.Fatalf("waiting fake Foundry must not receive a send, receipts=%d err=%v", len(waitFoundryReceipts), err)
	}

	waitSecond := runServerRehearseRelease(waitJoinedManifestPath)
	if waitSecond.NextContent.State != ledger.M4NextStateWaiting ||
		waitSecond.NextContent.Outcome != ledger.M4NextOutcomeWaiting ||
		waitSecond.NextContent.Target != nil || waitSecond.NextContent.Revision != waitApprovedRev {
		t.Fatalf("waiting restart next content = %+v", waitSecond.NextContent)
	}
	waitDiscordVerified := outcome(waitSecond.Effects, ledger.M4EffectDiscordNotes)
	if waitDiscordVerified.State != ledger.M4EffectStateVerified || waitDiscordVerified.Reason != "" ||
		waitDiscordVerified.OperationID != waitDiscordHeld.OperationID {
		t.Fatalf("waiting restart fake Discord = %+v", waitDiscordVerified)
	}
	waitPDF := expectedPDF("The Quiet Bell", "full", waitBody, "0044 - The Quiet Bell.pdf")
	checkAttachments(waitDiscordVerified.Attachments, waitPDF)
	waitFoundryAgain := outcome(waitSecond.Effects, ledger.M4EffectFoundryUpdate)
	if waitFoundryAgain.State != ledger.M4EffectStateSkipped || waitFoundryAgain.Reason != ledger.M4EffectReasonDisabled || waitFoundryAgain.Queued {
		t.Fatalf("waiting restart fake Foundry = %+v", waitFoundryAgain)
	}
	if err := store.DB.QueryRowContext(ctx, `select revision from campaign where id = $1`, waitCampaignID).Scan(&revision); err != nil || revision != waitApprovedRev {
		t.Fatalf("waiting restart changed campaign revision=%d err=%v", revision, err)
	}
	waitAggregateAfter, err := os.ReadFile(aggregatePath)
	if err != nil || !bytes.Equal(waitAggregate, waitAggregateAfter) {
		t.Fatalf("waiting restart changed released aggregate: %v", err)
	}
}

func TestM4RehearsePlayerAttachmentsAndFakeSend(t *testing.T) {
	const environment = "synthetic-unit"
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(root, "fixture")
	if err := os.Mkdir(fixture, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture, ".gm-ledger-m4-rehearsal"), []byte(environment+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	meta := m4ReleaseManifestPaths{FixtureRoot: "fixture"}
	if got, err := m4FixtureRoot(root, environment, meta); err != nil || got != fixture {
		t.Fatalf("fixture root = %q err=%v", got, err)
	}
	if _, err := m4FixtureRoot(root, "synthetic-other", meta); err == nil {
		t.Fatal("fixture marker environment mismatch accepted")
	}

	fullBody := "## Scene\n\nThe real bell rang."
	dramaticBody := "## Dramatic\n\nThe darker bell rang."
	fullRel := filepath.Join("Campaigns", "Test", "Session Notes", "0042 - The Brass Bell.md")
	dramaticRel := filepath.Join("Campaigns", "Test", "Session Notes (dramatic)", "0042 - The Brass Bell - dramatic.md")
	transcriptRel := filepath.Join("Campaigns", "Test", "Transcripts", "0042 - The Brass Bell.notes-transcript.md")
	aggregateRel := filepath.Join("Campaigns", "Test", "Session Notes.md")
	fullData := []byte("# #42: The Brass Bell\n<!-- played-history -->\n\nMonday, 2 January 2006\n\n" + fullBody + "\n<!-- /played-history -->\n")
	dramaticData := []byte("# #42: The Brass Bell\n<!-- played-history -->\n\nMonday, 2 January 2006\n\n" + dramaticBody + "\n<!-- /played-history -->\n")
	transcriptData := []byte("# The Brass Bell\n\nGM: secret transcript\n")
	aggregateData := []byte("# #42: The Brass Bell\n<!-- played-history -->\n\nMonday, 2 January 2006\n\n" + fullBody + "\n<!-- /played-history -->\n")
	write := func(rel string, data []byte) string {
		t.Helper()
		path := filepath.Join(fixture, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		return hex.EncodeToString(sum[:])
	}
	fullHash := write(fullRel, fullData)
	dramaticHash := write(dramaticRel, dramaticData)
	transcriptHash := write(transcriptRel, transcriptData)
	aggregateHash := write(aggregateRel, aggregateData)
	preview := m4WorkerPreview{
		EnvironmentID: environment, RunID: "run-1", Edition: "edition-1",
		RequestHash: strings.Repeat("1", 64), PreviewHash: strings.Repeat("2", 64),
		Files: []m4WorkerPreviewFile{
			{Path: transcriptRel, Kind: "transcript", Operation: "create", IntendedHash: transcriptHash, Mode: 0o644},
			{Path: fullRel, Kind: "full", Operation: "create", IntendedHash: fullHash, Mode: 0o644},
			{Path: dramaticRel, Kind: "dramatic", Operation: "create", IntendedHash: dramaticHash, Mode: 0o644, Revision: 2},
			{Path: aggregateRel, Kind: "aggregate", Operation: "append", IntendedHash: aggregateHash, Mode: 0o644},
		},
	}
	receipt := chronicler.M4ReleaseReceipt{
		EnvironmentID: environment, RunID: "run-1", Edition: "edition-1",
		CampaignDir: "Campaigns/Test", Number: 42, Title: "The Brass Bell",
		Verified: true, Delivery: "none",
		Files: []chronicler.M4ReceiptFile{
			{Path: transcriptRel, Operation: "create", IntendedHash: transcriptHash, State: "verified", Verified: true},
			{Path: fullRel, Operation: "create", IntendedHash: fullHash, State: "verified", Verified: true},
			{Path: dramaticRel, Operation: "create", IntendedHash: dramaticHash, State: "verified", Verified: true},
			{Path: aggregateRel, Operation: "append", IntendedHash: aggregateHash, State: "verified", Verified: true},
		},
	}
	attachments, expected, err := m4BuildDiscordAttachments(fixture, receipt, preview)
	if err != nil {
		t.Fatalf("build attachments: %v", err)
	}
	if len(attachments) != 2 || len(expected) != 2 {
		t.Fatalf("attachments=%d expected=%d, want full and dramatic only", len(attachments), len(expected))
	}
	renderDigest := func(kind, body, filename string) chronicler.SchedulerAttachmentDigest {
		t.Helper()
		pdf, err := chronicler.RenderM4PlayerPDF("The Brass Bell", chronicler.Document{Kind: kind, State: "accepted", Revision: 1, Text: body})
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(pdf)
		return chronicler.SchedulerAttachmentDigest{Filename: filename, SHA256: hex.EncodeToString(sum[:])}
	}
	want := []chronicler.SchedulerAttachmentDigest{
		renderDigest("full", fullBody, "0042 - The Brass Bell.pdf"),
		renderDigest("dramatic", dramaticBody, "0042 - The Brass Bell - dramatic.pdf"),
	}
	byName := map[string]string{}
	for _, file := range expected {
		byName[file.Filename] = file.SHA256
	}
	for _, file := range want {
		if byName[file.Filename] != file.SHA256 {
			t.Fatalf("expected PDF %q digest = %q, want %q", file.Filename, byName[file.Filename], file.SHA256)
		}
	}
	if _, ok := byName["0042 - The Brass Bell.notes-transcript.pdf"]; ok {
		t.Fatal("transcript leaked into Discord attachments")
	}

	operationID := "m4-" + strings.Repeat("a", 64)
	fakeDir := t.TempDir()
	if err := os.Chmod(fakeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fake := &m4FakeDiscord{Dir: fakeDir, Expected: expected}
	tampered := append([]chronicler.SchedulerAttachment(nil), attachments...)
	tampered[0].Bytes = append([]byte(nil), tampered[0].Bytes...)
	tampered[0].Bytes[0] = 'X'
	if _, err := fake.SendDiscordNotes(context.Background(), ledger.M4DiscordSend{OperationID: operationID, Attachments: tampered}); err == nil {
		t.Fatal("fake Discord accepted altered exact PDF bytes")
	}
	if _, err := fake.SendDiscordNotes(context.Background(), ledger.M4DiscordSend{OperationID: operationID, Attachments: attachments}); err != context.DeadlineExceeded {
		t.Fatalf("fake Discord lost reply error=%v, want %v", err, context.DeadlineExceeded)
	}
	receipts, err := filepath.Glob(filepath.Join(fakeDir, "discord-"+operationID+".json"))
	if err != nil || len(receipts) != 1 {
		t.Fatalf("fake Discord receipt count=%d err=%v", len(receipts), err)
	}

	if err := os.WriteFile(filepath.Join(fixture, fullRel), append(append([]byte(nil), fullData...), ' '), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m4BuildDiscordAttachments(fixture, receipt, preview); err == nil {
		t.Fatal("released player file digest mismatch accepted")
	}
}

func TestM4RehearseLockRejectsConcurrent(t *testing.T) {
	dir := t.TempDir()
	first, err := m4AcquireRehearseLock(dir, "joined-run-1.lock")
	if err != nil {
		t.Fatal(err)
	}
	defer first.release()
	if second, err := m4AcquireRehearseLock(dir, "joined-run-1.lock"); err == nil {
		second.release()
		t.Fatal("concurrent lock acquisition succeeded")
	}
	info, err := os.Lstat(filepath.Join(dir, "joined-run-1.lock"))
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("lock file mode=%v err=%v", info.Mode(), err)
	}
	first.release()
	second, err := m4AcquireRehearseLock(dir, "joined-run-1.lock")
	if err != nil {
		t.Fatalf("released lock could not be reacquired: %v", err)
	}
	second.release()
}

func TestM4JoinedStateAllowsWaitingNextContent(t *testing.T) {
	dir := t.TempDir()
	state := m4JoinedState{
		Version: m4RehearseStateVersion, ManifestDigest: strings.Repeat("a", 64),
		EnvironmentID: "synthetic-unit", RunID: "run-1", Edition: "edition-1",
		PreviewHash: strings.Repeat("b", 64),
		NextPreview: ledger.M4NextContentPreview{
			CampaignID: "camp-1", PlayedSlotID: "played-1",
			State: ledger.M4NextStateWaiting, Revision: 1,
		},
		NextApplication: &ledger.M4NextContentApplication{
			CampaignID: "camp-1", PlayedSlotID: "played-1",
			State: ledger.M4NextStateWaiting, Revision: 1, Outcome: ledger.M4NextOutcomeWaiting,
		},
	}
	path := filepath.Join(dir, "joined-run-1.json")
	write := func(value m4JoinedState) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(state)
	if loaded, exists, err := m4LoadJoinedState(path); err != nil || !exists || loaded.NextPreview.State != ledger.M4NextStateWaiting {
		t.Fatalf("waiting state load = %+v exists=%v err=%v", loaded, exists, err)
	}
	bad := state
	bad.NextPreview.Target = &ledger.M4NextContentTarget{SlotID: "next-1"}
	write(bad)
	if _, _, err := m4LoadJoinedState(path); err == nil {
		t.Fatal("waiting preview with target accepted")
	}
}
