// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"gm-ledger/internal/chronicler"
)

func TestM4ReleaseEffectsRehearsalIntegration(t *testing.T) {
	const (
		environment = "synthetic-m45"
		runID       = "run-m4-e2e"
	)
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	vault := filepath.Join(base, "vault")
	campaign := filepath.Join(vault, "Campaign One")
	if err := os.MkdirAll(campaign, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(vault, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vault, ".gm-ledger-m4-rehearsal"), []byte(environment+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sourcePath := filepath.Join(campaign, "Source.md")
	source := []byte("Retain this original source.\n")
	if err := os.WriteFile(sourcePath, source, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(chronicler.M4RehearsalFlagEnv, "1")
	t.Setenv(chronicler.M4RehearsalIDEnv, environment)

	reviewed := chronicler.Document{
		Kind: "full", State: "accepted", Revision: 1,
		Text: "The crossing began under blue lanterns.\n\nThey returned at dawn.",
	}
	releaseReq := chronicler.M4ReleaseRequest{
		Approved: true, EnvironmentID: environment, VaultRoot: vault,
		CampaignDir: "Campaign One", StateDir: filepath.Join(base, "state"),
		RunID: runID, Edition: "edition-1", CampaignRevision: "rev-1",
		Number: 1, Title: "Crossing", PlayedDate: "Monday, 2 January 2006",
		Documents: []chronicler.Document{reviewed},
	}
	plan, err := chronicler.M4PrepareRehearsal(releaseReq)
	if err != nil {
		t.Fatal(err)
	}
	pdf, err := chronicler.RenderM4PlayerPDF(releaseReq.Title, reviewed)
	if err != nil || !bytes.HasPrefix(pdf, []byte("%PDF-")) {
		t.Fatalf("render reviewed PDF: err=%v bytes=%d", err, len(pdf))
	}

	effectsReq := m4EffectsTestRequest(runID)
	effectsReq.Receipt = chronicler.M4ReleaseReceipt{}
	effectsReq.Discord.Attachments[0].Bytes = pdf
	effectsReq.Cleanup = true
	discord := &m4EffectsFakeDiscord{sendErr: context.DeadlineExceeded}
	var accepted chronicler.SchedulerNotesReceipt
	discord.onSend = func(in M4DiscordSend) chronicler.SchedulerNotesReceipt {
		accepted = m4EffectsTestDiscordReceipt(in)
		return accepted
	}
	foundry := &m4EffectsFakeFoundry{receipt: chronicler.FoundryReceipt{Queued: true}}
	effectsState := filepath.Join(base, "effects")
	runner := M4EffectsRehearsal{StateDir: effectsState, Discord: discord, Foundry: foundry}
	if _, err := runner.Run(context.Background(), effectsReq); !errors.Is(err, ErrM4EffectsInvalid) || discord.sends != 0 || foundry.queues != 0 {
		t.Fatalf("effects without local receipt err=%v sends=%d queues=%d", err, discord.sends, foundry.queues)
	}

	receipt, err := chronicler.M4RecoverRehearsal(releaseReq)
	if err != nil || !receipt.Verified || receipt.Delivery != "none" || len(receipt.Files) != len(plan.Files) {
		t.Fatalf("recover receipt=%+v err=%v", receipt, err)
	}
	replay, err := chronicler.M4PublishRehearsal(releaseReq)
	if err != nil || !reflect.DeepEqual(replay, receipt) {
		t.Fatalf("publish replay err=%v equal=%v", err, reflect.DeepEqual(replay, receipt))
	}
	effectsReq.Receipt = receipt

	result, err := runner.Run(context.Background(), effectsReq)
	if err != nil {
		t.Fatal(err)
	}
	held := m4EffectsOutcome(t, result, M4EffectDiscordNotes)
	queued := m4EffectsOutcome(t, result, M4EffectFoundryUpdate)
	if held.State != M4EffectStateHeld || held.Reason != M4EffectReasonUncertain ||
		discord.sends != 1 || discord.reads != 1 || len(discord.sendIDs) != 1 {
		t.Fatalf("accepted-then-timeout outcome=%+v sends=%d reads=%d", held, discord.sends, discord.reads)
	}
	if queued.State != M4EffectStateQueued || !queued.Queued || foundry.queues != 1 || foundry.reads != 0 {
		t.Fatalf("foundry outcome=%+v queues=%d reads=%d", queued, foundry.queues, foundry.reads)
	}
	if cleanup := m4EffectsOutcome(t, result, M4EffectCleanup); cleanup.State != M4EffectStateSkipped || cleanup.Reason != M4EffectReasonCleanup {
		t.Fatalf("cleanup outcome=%+v", cleanup)
	}

	discord.readReceipt, discord.readFound = accepted, true
	result, err = (M4EffectsRehearsal{StateDir: effectsState, Discord: discord, Foundry: foundry}).Run(context.Background(), effectsReq)
	if err != nil {
		t.Fatal(err)
	}
	verified := m4EffectsOutcome(t, result, M4EffectDiscordNotes)
	if verified.State != M4EffectStateVerified || verified.Reason != "" ||
		verified.OperationID != held.OperationID || verified.MessageID != accepted.MessageID ||
		len(verified.Attachments) != 1 || discord.sends != 1 || discord.reads != 2 {
		t.Fatalf("restart readback outcome=%+v sends=%d reads=%d", verified, discord.sends, discord.reads)
	}
	queuedAgain := m4EffectsOutcome(t, result, M4EffectFoundryUpdate)
	if queuedAgain.State != M4EffectStateQueued || !queuedAgain.Queued ||
		!reflect.DeepEqual(queuedAgain, queued) || foundry.queues != 1 || foundry.reads != 0 {
		t.Fatalf("queued foundry changed after restart outcome=%+v queues=%d reads=%d", queuedAgain, foundry.queues, foundry.reads)
	}
	if got, err := os.ReadFile(sourcePath); err != nil || !bytes.Equal(got, source) {
		t.Fatalf("original source not retained: err=%v equal=%v", err, bytes.Equal(got, source))
	}
	if got, err := os.ReadFile(filepath.Join(campaign, "Session Notes", "0001 - Crossing.md")); err != nil || !bytes.Contains(got, []byte(reviewed.Text)) {
		t.Fatalf("published reviewed source not retained: err=%v", err)
	}
}
