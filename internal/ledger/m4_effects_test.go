// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"reflect"
	"strings"
	"testing"

	"gm-ledger/internal/chronicler"
)

type m4EffectsFakeDiscord struct {
	sends       int
	reads       int
	sendIDs     []string
	readIDs     []string
	receipt     chronicler.SchedulerNotesReceipt
	readFound   bool
	readReceipt chronicler.SchedulerNotesReceipt
	sendErr     error
	readErr     error
	onSend      func(M4DiscordSend) chronicler.SchedulerNotesReceipt
}

func (f *m4EffectsFakeDiscord) SendDiscordNotes(_ context.Context, in M4DiscordSend) (chronicler.SchedulerNotesReceipt, error) {
	f.sends++
	f.sendIDs = append(f.sendIDs, in.OperationID)
	if f.onSend != nil {
		f.receipt = f.onSend(in)
	}
	if f.sendErr != nil {
		return chronicler.SchedulerNotesReceipt{}, f.sendErr
	}
	return f.receipt, nil
}

func (f *m4EffectsFakeDiscord) ReadDiscordNotesReceipt(_ context.Context, opID string) (chronicler.SchedulerNotesReceipt, bool, error) {
	f.reads++
	f.readIDs = append(f.readIDs, opID)
	if f.readErr != nil {
		return chronicler.SchedulerNotesReceipt{}, false, f.readErr
	}
	return f.readReceipt, f.readFound, nil
}

type m4EffectsFakeFoundry struct {
	queues      int
	reads       int
	queueIDs    []string
	readIDs     []string
	receipt     chronicler.FoundryReceipt
	readFound   bool
	readReceipt chronicler.FoundryReceipt
	queueErr    error
	readErr     error
	onQueue     func(M4FoundryQueue) chronicler.FoundryReceipt
}

func (f *m4EffectsFakeFoundry) QueueFoundryUpdate(_ context.Context, in M4FoundryQueue) (chronicler.FoundryReceipt, error) {
	f.queues++
	f.queueIDs = append(f.queueIDs, in.OperationID)
	if f.onQueue != nil {
		f.receipt = f.onQueue(in)
	}
	if f.queueErr != nil {
		return chronicler.FoundryReceipt{}, f.queueErr
	}
	return f.receipt, nil
}

func (f *m4EffectsFakeFoundry) ReadFoundryUpdateReceipt(_ context.Context, opID string) (chronicler.FoundryReceipt, bool, error) {
	f.reads++
	f.readIDs = append(f.readIDs, opID)
	if f.readErr != nil {
		return chronicler.FoundryReceipt{}, false, f.readErr
	}
	return f.readReceipt, f.readFound, nil
}

func m4EffectsTestDiscordReceipt(in M4DiscordSend) chronicler.SchedulerNotesReceipt {
	attachments := make([]chronicler.SchedulerAttachmentDigest, 0, len(in.Attachments))
	for _, file := range in.Attachments {
		sum := sha256.Sum256(file.Bytes)
		attachments = append(attachments, chronicler.SchedulerAttachmentDigest{
			Filename: file.Filename,
			SHA256:   hex.EncodeToString(sum[:]),
		})
	}
	return chronicler.SchedulerNotesReceipt{
		Status:      "sent",
		MessageID:   "100000000000000001",
		Attachments: attachments,
	}
}

func m4EffectsTestRequest(runID string) M4EffectsRequest {
	return M4EffectsRequest{
		EnvironmentID: "synthetic-m45",
		RunID:         runID,
		Edition:       "edition-1",
		CampaignID:    "campaign-1",
		SlotID:        "slot-1",
		Source:        M4EffectsSourceManaged,
		Receipt: chronicler.M4ReleaseReceipt{
			EnvironmentID: "synthetic-m45",
			RunID:         runID,
			Edition:       "edition-1",
			CampaignDir:   "Campaign One",
			Number:        1,
			Title:         "Crossing",
			Files: []chronicler.M4ReceiptFile{{
				Path:         "Session Notes/0001 - Crossing.md",
				Operation:    "create",
				IntendedHash: strings.Repeat("a", 64),
				State:        "verified",
				Verified:     true,
			}},
			Verified: true,
			Delivery: "none",
		},
		Discord: M4DiscordEffect{
			Enabled:   true,
			GuildID:   "100000000000000010",
			ChannelID: "100000000000000020",
			Attachments: []chronicler.SchedulerAttachment{{
				Filename: "0001 - Crossing.pdf",
				Bytes:    []byte("synthetic player pdf"),
			}},
		},
		Foundry: M4FoundryEffect{
			Enabled: true,
			Update: chronicler.FoundryUpdate{
				World:  "foundry-world",
				Title:  "Crossing",
				Teaser: "Next time.",
				Date:   "2026-01-15",
				Time:   "19:00",
			},
		},
	}
}

func m4EffectsOutcome(t *testing.T, result M4EffectsResult, key string) M4EffectOutcome {
	t.Helper()
	for _, effect := range result.Effects {
		if effect.Key == key {
			return effect
		}
	}
	t.Fatalf("missing effect %q in %+v", key, result.Effects)
	return M4EffectOutcome{}
}

func TestM4EffectsAcceptedThenTimeoutNoRepeatSend(t *testing.T) {
	t.Run("immediate readback", func(t *testing.T) {
		req := m4EffectsTestRequest("run-timeout-immediate")
		req.Foundry.Enabled = false
		discord := &m4EffectsFakeDiscord{sendErr: context.DeadlineExceeded}
		discord.onSend = func(in M4DiscordSend) chronicler.SchedulerNotesReceipt {
			receipt := m4EffectsTestDiscordReceipt(in)
			discord.readReceipt = receipt
			discord.readFound = true
			return receipt
		}
		runner := M4EffectsRehearsal{StateDir: t.TempDir(), Discord: discord}
		result, err := runner.Run(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		effect := m4EffectsOutcome(t, result, M4EffectDiscordNotes)
		if effect.State != M4EffectStateVerified || effect.MessageID != "100000000000000001" ||
			len(effect.Attachments) != 1 || effect.Reason != "" {
			t.Fatalf("discord outcome = %+v", effect)
		}
		if discord.sends != 1 || discord.reads != 1 || len(discord.sendIDs) != 1 ||
			discord.sendIDs[0] != effect.OperationID || discord.readIDs[0] != effect.OperationID {
			t.Fatalf("discord calls sends=%d reads=%d sendIDs=%v readIDs=%v outcome=%+v",
				discord.sends, discord.reads, discord.sendIDs, discord.readIDs, effect)
		}
		again := M4EffectsRehearsal{StateDir: runner.StateDir, Discord: discord}
		result, err = again.Run(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if got := m4EffectsOutcome(t, result, M4EffectDiscordNotes); !reflect.DeepEqual(got, effect) {
			t.Fatalf("restart outcome = %+v want %+v", got, effect)
		}
		if discord.sends != 1 || discord.reads != 1 {
			t.Fatalf("restart repeated transport calls sends=%d reads=%d", discord.sends, discord.reads)
		}
	})

	t.Run("readback on restart", func(t *testing.T) {
		req := m4EffectsTestRequest("run-timeout-restart")
		req.Foundry.Enabled = false
		discord := &m4EffectsFakeDiscord{sendErr: context.DeadlineExceeded}
		var accepted chronicler.SchedulerNotesReceipt
		discord.onSend = func(in M4DiscordSend) chronicler.SchedulerNotesReceipt {
			accepted = m4EffectsTestDiscordReceipt(in)
			return accepted
		}
		runner := M4EffectsRehearsal{StateDir: t.TempDir(), Discord: discord}
		result, err := runner.Run(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		held := m4EffectsOutcome(t, result, M4EffectDiscordNotes)
		if held.State != M4EffectStateHeld || held.Reason != M4EffectReasonUncertain || discord.sends != 1 || discord.reads != 1 {
			t.Fatalf("first timeout outcome=%+v sends=%d reads=%d", held, discord.sends, discord.reads)
		}
		discord.readReceipt = accepted
		discord.readFound = true
		restarted := M4EffectsRehearsal{StateDir: runner.StateDir, Discord: discord}
		result, err = restarted.Run(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		verified := m4EffectsOutcome(t, result, M4EffectDiscordNotes)
		if verified.State != M4EffectStateVerified || verified.OperationID != held.OperationID ||
			verified.MessageID != accepted.MessageID || discord.sends != 1 || discord.reads != 2 {
			t.Fatalf("restart outcome=%+v sends=%d reads=%d", verified, discord.sends, discord.reads)
		}
	})
}

func TestM4EffectsDiscordMismatchHeldNoRepeatSend(t *testing.T) {
	req := m4EffectsTestRequest("run-mismatch")
	req.Foundry.Enabled = false
	discord := &m4EffectsFakeDiscord{}
	discord.onSend = func(in M4DiscordSend) chronicler.SchedulerNotesReceipt {
		receipt := m4EffectsTestDiscordReceipt(in)
		receipt.Attachments[0].SHA256 = strings.Repeat("0", 64)
		discord.readReceipt = receipt
		discord.readFound = true
		return receipt
	}
	runner := M4EffectsRehearsal{StateDir: t.TempDir(), Discord: discord}
	result, err := runner.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	held := m4EffectsOutcome(t, result, M4EffectDiscordNotes)
	if held.State != M4EffectStateHeld || held.Reason != M4EffectReasonAttachmentMismatch ||
		held.MessageID != "" || len(held.Attachments) != 0 || discord.sends != 1 {
		t.Fatalf("mismatch outcome=%+v sends=%d", held, discord.sends)
	}
	again := M4EffectsRehearsal{StateDir: runner.StateDir, Discord: discord}
	result, err = again.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if got := m4EffectsOutcome(t, result, M4EffectDiscordNotes); got.State != M4EffectStateHeld ||
		got.Reason != M4EffectReasonAttachmentMismatch || got.OperationID != held.OperationID {
		t.Fatalf("mismatch restart outcome=%+v", got)
	}
	if discord.sends != 1 || discord.reads != 0 {
		t.Fatalf("mismatch restart calls sends=%d reads=%d", discord.sends, discord.reads)
	}
}

func TestM4EffectsDiscordMessageIDVerified(t *testing.T) {
	req := m4EffectsTestRequest("run-message-id")
	req.Foundry.Enabled = false
	discord := &m4EffectsFakeDiscord{}
	discord.onSend = func(in M4DiscordSend) chronicler.SchedulerNotesReceipt {
		receipt := m4EffectsTestDiscordReceipt(in)
		receipt.MessageID = "not-a-snowflake"
		discord.readReceipt = receipt
		discord.readFound = true
		return receipt
	}
	runner := M4EffectsRehearsal{StateDir: t.TempDir(), Discord: discord}
	result, err := runner.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	effect := m4EffectsOutcome(t, result, M4EffectDiscordNotes)
	if effect.State != M4EffectStateHeld || effect.Reason != M4EffectReasonMessageID || discord.sends != 1 {
		t.Fatalf("message ID outcome=%+v sends=%d", effect, discord.sends)
	}
}

func TestM4EffectsFoundryQueuedIsNotApplied(t *testing.T) {
	req := m4EffectsTestRequest("run-foundry")
	req.Discord.Enabled = false
	foundry := &m4EffectsFakeFoundry{receipt: chronicler.FoundryReceipt{Queued: true}}
	runner := M4EffectsRehearsal{StateDir: t.TempDir(), Foundry: foundry}
	result, err := runner.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	effect := m4EffectsOutcome(t, result, M4EffectFoundryUpdate)
	if effect.State != M4EffectStateQueued || !effect.Queued || effect.Reason != "" ||
		effect.State == M4EffectStateVerified || foundry.queues != 1 || foundry.reads != 0 {
		t.Fatalf("foundry outcome=%+v queues=%d reads=%d", effect, foundry.queues, foundry.reads)
	}
	if foundry.queueIDs[0] != effect.OperationID {
		t.Fatalf("foundry operation ID = %q want %q", foundry.queueIDs[0], effect.OperationID)
	}
	again := M4EffectsRehearsal{StateDir: runner.StateDir, Foundry: foundry}
	result, err = again.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if got := m4EffectsOutcome(t, result, M4EffectFoundryUpdate); !reflect.DeepEqual(got, effect) || foundry.queues != 1 {
		t.Fatalf("queued restart outcome=%+v queues=%d", got, foundry.queues)
	}
}

func TestM4EffectsManualPrivateAndCleanupSkipped(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source string
		reason string
	}{
		{name: "manual", source: M4EffectsSourceManual, reason: M4EffectReasonManual},
		{name: "private", source: M4EffectsSourcePrivate, reason: M4EffectReasonPrivate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := m4EffectsTestRequest("run-" + tc.name)
			req.Source = tc.source
			req.Cleanup = true
			discord := &m4EffectsFakeDiscord{}
			foundry := &m4EffectsFakeFoundry{}
			runner := M4EffectsRehearsal{StateDir: t.TempDir(), Discord: discord, Foundry: foundry}
			result, err := runner.Run(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{M4EffectDiscordNotes, M4EffectFoundryUpdate} {
				effect := m4EffectsOutcome(t, result, key)
				if effect.State != M4EffectStateSkipped || effect.Reason != tc.reason || effect.OperationID == "" {
					t.Fatalf("%s outcome=%+v", key, effect)
				}
			}
			cleanup := m4EffectsOutcome(t, result, M4EffectCleanup)
			if cleanup.State != M4EffectStateSkipped || cleanup.Reason != M4EffectReasonCleanup {
				t.Fatalf("cleanup outcome=%+v", cleanup)
			}
			if discord.sends != 0 || discord.reads != 0 || foundry.queues != 0 || foundry.reads != 0 {
				t.Fatalf("skipped source contacted transport discord=%+v foundry=%+v", discord, foundry)
			}
		})
	}

	t.Run("managed cleanup disabled", func(t *testing.T) {
		req := m4EffectsTestRequest("run-cleanup")
		req.Discord.Enabled = false
		req.Foundry.Enabled = false
		req.Cleanup = true
		runner := M4EffectsRehearsal{StateDir: t.TempDir()}
		result, err := runner.Run(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{M4EffectDiscordNotes, M4EffectFoundryUpdate} {
			if effect := m4EffectsOutcome(t, result, key); effect.State != M4EffectStateSkipped ||
				effect.Reason != M4EffectReasonDisabled {
				t.Fatalf("%s outcome=%+v", key, effect)
			}
		}
		if effect := m4EffectsOutcome(t, result, M4EffectCleanup); effect.State != M4EffectStateSkipped ||
			effect.Reason != M4EffectReasonCleanup {
			t.Fatalf("cleanup outcome=%+v", effect)
		}
	})
}

func TestM4EffectsRejectUnverifiedReceiptAndTransport(t *testing.T) {
	req := m4EffectsTestRequest("run-invalid-receipt")
	req.Receipt.Verified = false
	discord := &m4EffectsFakeDiscord{}
	runner := M4EffectsRehearsal{StateDir: t.TempDir(), Discord: discord}
	if _, err := runner.Run(context.Background(), req); !errors.Is(err, ErrM4EffectsInvalid) || discord.sends != 0 {
		t.Fatalf("unverified receipt err=%v sends=%d", err, discord.sends)
	}
	req = m4EffectsTestRequest("run-nil-transport")
	req.Foundry.Enabled = false
	runner = M4EffectsRehearsal{StateDir: t.TempDir()}
	if _, err := runner.Run(context.Background(), req); !errors.Is(err, ErrM4EffectsTransport) {
		t.Fatalf("nil transport err=%v", err)
	}
}
