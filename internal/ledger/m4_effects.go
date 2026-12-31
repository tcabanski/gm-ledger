// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"gm-ledger/internal/chronicler"
)

const (
	M4EffectDiscordNotes  = "discord_notes"
	M4EffectFoundryUpdate = "foundry_update"
	M4EffectCleanup       = "cleanup"

	M4EffectsSourceManaged = "managed"
	M4EffectsSourceManual  = "manual"
	M4EffectsSourcePrivate = "private"

	M4EffectStateIntent   = "intent"
	M4EffectStateSkipped  = "skipped"
	M4EffectStateVerified = "verified"
	M4EffectStateQueued   = "queued"
	M4EffectStateHeld     = "held"

	M4EffectReasonDisabled           = "disabled"
	M4EffectReasonPrivate            = "private_source"
	M4EffectReasonManual             = "manual_source"
	M4EffectReasonCleanup            = "cleanup_disabled"
	M4EffectReasonUncertain          = "send_uncertain"
	M4EffectReasonReceiptMissing     = "receipt_missing"
	M4EffectReasonReceiptUnavailable = "receipt_unavailable"
	M4EffectReasonReceiptStatus      = "receipt_status_mismatch"
	M4EffectReasonMessageID          = "message_id_mismatch"
	M4EffectReasonAttachmentMismatch = "attachment_mismatch"
	M4EffectReasonNotQueued          = "not_queued"

	m4EffectsJournalVersion = 1
	m4EffectsJournalLimit   = 1 << 20
	m4EffectsMaxAttachments = 16
	m4EffectsMaxAttachment  = 32 << 20
)

var (
	ErrM4EffectsInvalid   = errors.New("ledger: invalid M4 effects rehearsal request")
	ErrM4EffectsConflict  = errors.New("ledger: M4 effects rehearsal binding conflict")
	ErrM4EffectsTransport = errors.New("ledger: M4 effects fake transport required")

	m4EffectPDFName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,115}\.pdf$`)
)

// M4DiscordEffect supplies only synthetic PDF inputs and route identifiers.
// No endpoint or client configuration exists; transports are injected fakes.
type M4DiscordEffect struct {
	Enabled     bool
	GuildID     string
	ChannelID   string
	Attachments []chronicler.SchedulerAttachment
}

type M4FoundryEffect struct {
	Enabled bool
	Update  chronicler.FoundryUpdate
}

// M4EffectsRequest binds a verified local release receipt to one edition and
// stable effect operation IDs. Source "manual" or "private" skips dispatch;
// cleanup is always skipped in rehearsal.
type M4EffectsRequest struct {
	EnvironmentID string
	RunID         string
	Edition       string
	CampaignID    string
	SlotID        string
	Source        string
	Receipt       chronicler.M4ReleaseReceipt
	Discord       M4DiscordEffect
	Foundry       M4FoundryEffect
	Cleanup       bool
}

type M4DiscordSend struct {
	OperationID   string
	EnvironmentID string
	RunID         string
	Edition       string
	CampaignID    string
	SlotID        string
	GuildID       string
	ChannelID     string
	Attachments   []chronicler.SchedulerAttachment
}

type M4FoundryQueue struct {
	OperationID   string
	EnvironmentID string
	RunID         string
	Edition       string
	CampaignID    string
	SlotID        string
	Update        chronicler.FoundryUpdate
}

type M4DiscordTransport interface {
	SendDiscordNotes(context.Context, M4DiscordSend) (chronicler.SchedulerNotesReceipt, error)
	ReadDiscordNotesReceipt(context.Context, string) (chronicler.SchedulerNotesReceipt, bool, error)
}

type M4FoundryTransport interface {
	QueueFoundryUpdate(context.Context, M4FoundryQueue) (chronicler.FoundryReceipt, error)
	ReadFoundryUpdateReceipt(context.Context, string) (chronicler.FoundryReceipt, bool, error)
}

// M4EffectsRehearsal runs narrow synthetic effects with durable local intent
// and read-only receipt recovery. Callers must inject fake transports.
type M4EffectsRehearsal struct {
	StateDir string
	Discord  M4DiscordTransport
	Foundry  M4FoundryTransport
}

type M4EffectOutcome struct {
	Key         string                                 `json:"key"`
	OperationID string                                 `json:"operationId"`
	State       string                                 `json:"state"`
	Reason      string                                 `json:"reason,omitempty"`
	MessageID   string                                 `json:"messageId,omitempty"`
	Attachments []chronicler.SchedulerAttachmentDigest `json:"attachments,omitempty"`
	Queued      bool                                   `json:"queued,omitempty"`
}

type M4EffectsResult struct {
	EnvironmentID string            `json:"environmentId"`
	RunID         string            `json:"runId"`
	Edition       string            `json:"edition"`
	Effects       []M4EffectOutcome `json:"effects"`
}

type m4EffectsBinding struct {
	EnvironmentID string `json:"environmentId"`
	RunID         string `json:"runId"`
	Edition       string `json:"edition"`
	CampaignID    string `json:"campaignId"`
	SlotID        string `json:"slotId"`
	ReceiptDigest string `json:"receiptDigest"`
}

type m4EffectsRecord struct {
	Key         string                                 `json:"key"`
	OperationID string                                 `json:"operationId"`
	EffectHash  string                                 `json:"effectHash"`
	State       string                                 `json:"state"`
	Reason      string                                 `json:"reason,omitempty"`
	MessageID   string                                 `json:"messageId,omitempty"`
	Attachments []chronicler.SchedulerAttachmentDigest `json:"attachments,omitempty"`
	Queued      bool                                   `json:"queued,omitempty"`
}

type m4EffectsJournal struct {
	Version int                        `json:"version"`
	Binding m4EffectsBinding           `json:"binding"`
	Effects map[string]m4EffectsRecord `json:"effects"`
}

type m4EffectsPlan struct {
	req         M4EffectsRequest
	binding     m4EffectsBinding
	source      string
	attachments []chronicler.SchedulerAttachment
	digests     []chronicler.SchedulerAttachmentDigest
	discordHash string
	foundryHash string
	cleanupHash string
	skipDiscord string
	skipFoundry string
	skipCleanup string
}

func m4EffectSafeID(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		alnum := c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
		if i == 0 && !alnum {
			return false
		}
		if !alnum && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func m4EffectValidDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func m4EffectSafeRelPath(value string) bool {
	if value == "" || !filepath.IsLocal(value) || value == "." ||
		filepath.Clean(value) != value || strings.ContainsAny(value, "\\\x00") {
		return false
	}
	for _, part := range strings.Split(value, string(filepath.Separator)) {
		if part == "" || part == "." || part == ".." || strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}

func m4EffectValidText(value string, max int, allowEmpty bool) bool {
	if !utf8.ValidString(value) || len(value) > max || strings.ContainsAny(value, "\r\n\x00") {
		return false
	}
	if strings.TrimSpace(value) != value {
		return false
	}
	return allowEmpty || value != ""
}

func m4EffectMessageID(value string) bool {
	n, err := strconv.ParseUint(value, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == value
}

func m4EffectValidateReceipt(req M4EffectsRequest) (string, error) {
	receipt := req.Receipt
	if !receipt.Verified || receipt.Delivery != "none" ||
		receipt.EnvironmentID != req.EnvironmentID ||
		receipt.RunID != req.RunID || receipt.Edition != req.Edition ||
		len(receipt.Files) == 0 || len(receipt.Files) > 64 {
		return "", fmt.Errorf("%w: unverified local file receipt", ErrM4EffectsInvalid)
	}
	seen := make(map[string]bool, len(receipt.Files))
	for _, file := range receipt.Files {
		if !m4EffectSafeRelPath(file.Path) || seen[file.Path] ||
			!m4EffectValidDigest(file.IntendedHash) ||
			file.BaseHash != "" && !m4EffectValidDigest(file.BaseHash) ||
			file.State != "verified" || !file.Verified {
			return "", fmt.Errorf("%w: unverified local file receipt", ErrM4EffectsInvalid)
		}
		switch file.Operation {
		case "create", "replace", "append":
		default:
			return "", fmt.Errorf("%w: unverified local file receipt", ErrM4EffectsInvalid)
		}
		seen[file.Path] = true
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func m4EffectAttachmentDigests(files []chronicler.SchedulerAttachment) ([]chronicler.SchedulerAttachment, []chronicler.SchedulerAttachmentDigest, error) {
	if len(files) > m4EffectsMaxAttachments {
		return nil, nil, fmt.Errorf("%w: too many attachments", ErrM4EffectsInvalid)
	}
	out := make([]chronicler.SchedulerAttachment, 0, len(files))
	digests := make([]chronicler.SchedulerAttachmentDigest, 0, len(files))
	seen := map[string]bool{}
	total := 0
	for _, file := range files {
		if !m4EffectPDFName.MatchString(file.Filename) || seen[file.Filename] ||
			len(file.Bytes) == 0 || len(file.Bytes) > m4EffectsMaxAttachment {
			return nil, nil, fmt.Errorf("%w: invalid attachment", ErrM4EffectsInvalid)
		}
		total += len(file.Bytes)
		if total > m4EffectsMaxAttachment {
			return nil, nil, fmt.Errorf("%w: attachments too large", ErrM4EffectsInvalid)
		}
		seen[file.Filename] = true
		copied := append([]byte(nil), file.Bytes...)
		out = append(out, chronicler.SchedulerAttachment{Filename: file.Filename, Bytes: copied})
		sum := sha256.Sum256(copied)
		digests = append(digests, chronicler.SchedulerAttachmentDigest{
			Filename: file.Filename,
			SHA256:   hex.EncodeToString(sum[:]),
		})
	}
	sort.Slice(digests, func(i, j int) bool { return digests[i].Filename < digests[j].Filename })
	return out, digests, nil
}

func m4EffectHash(value any) string {
	raw, _ := json.Marshal(value)
	return digest(string(raw))
}

func m4EffectOperationID(binding m4EffectsBinding, key string) string {
	return "m4-" + m4EffectHash(struct {
		Binding m4EffectsBinding `json:"binding"`
		Key     string           `json:"key"`
	}{binding, key})
}

func m4EffectPreparePlan(req M4EffectsRequest) (m4EffectsPlan, error) {
	for _, id := range []string{req.EnvironmentID, req.RunID, req.Edition, req.CampaignID, req.SlotID} {
		if !m4EffectSafeID(id) {
			return m4EffectsPlan{}, fmt.Errorf("%w: invalid identifiers", ErrM4EffectsInvalid)
		}
	}
	source := req.Source
	if source == "" {
		source = M4EffectsSourceManaged
	}
	switch source {
	case M4EffectsSourceManaged, M4EffectsSourceManual, M4EffectsSourcePrivate:
	default:
		return m4EffectsPlan{}, fmt.Errorf("%w: invalid source", ErrM4EffectsInvalid)
	}
	receiptDigest, err := m4EffectValidateReceipt(req)
	if err != nil {
		return m4EffectsPlan{}, err
	}
	plan := m4EffectsPlan{
		req:    req,
		source: source,
		binding: m4EffectsBinding{
			EnvironmentID: req.EnvironmentID,
			RunID:         req.RunID,
			Edition:       req.Edition,
			CampaignID:    req.CampaignID,
			SlotID:        req.SlotID,
			ReceiptDigest: receiptDigest,
		},
	}
	if len(req.Discord.Attachments) > 0 || req.Discord.Enabled {
		if !m4EffectSafeID(req.Discord.GuildID) || !m4EffectSafeID(req.Discord.ChannelID) {
			return m4EffectsPlan{}, fmt.Errorf("%w: invalid Discord route", ErrM4EffectsInvalid)
		}
		plan.attachments, plan.digests, err = m4EffectAttachmentDigests(req.Discord.Attachments)
		if err != nil {
			return m4EffectsPlan{}, err
		}
	}
	if req.Discord.Enabled && len(plan.attachments) == 0 {
		return m4EffectsPlan{}, fmt.Errorf("%w: Discord PDFs required", ErrM4EffectsInvalid)
	}
	if req.Foundry.Enabled {
		update := req.Foundry.Update
		if !m4EffectValidText(update.World, 200, false) ||
			!m4EffectValidText(update.Title, 240, false) ||
			!m4EffectValidText(update.Teaser, 4096, true) ||
			!m4EffectValidText(update.Date, 200, false) ||
			!m4EffectValidText(update.Time, 200, false) {
			return m4EffectsPlan{}, fmt.Errorf("%w: invalid Foundry update", ErrM4EffectsInvalid)
		}
	}
	plan.discordHash = m4EffectHash(struct {
		Source      string                                 `json:"source"`
		Enabled     bool                                   `json:"enabled"`
		GuildID     string                                 `json:"guildId"`
		ChannelID   string                                 `json:"channelId"`
		Attachments []chronicler.SchedulerAttachmentDigest `json:"attachments"`
	}{source, req.Discord.Enabled, req.Discord.GuildID, req.Discord.ChannelID, plan.digests})
	plan.foundryHash = m4EffectHash(struct {
		Source  string                   `json:"source"`
		Enabled bool                     `json:"enabled"`
		Update  chronicler.FoundryUpdate `json:"update"`
	}{source, req.Foundry.Enabled, req.Foundry.Update})
	plan.cleanupHash = m4EffectHash(struct {
		Source  string `json:"source"`
		Cleanup bool   `json:"cleanup"`
	}{source, req.Cleanup})
	skipExternal := func(enabled bool) string {
		switch {
		case source == M4EffectsSourcePrivate:
			return M4EffectReasonPrivate
		case source == M4EffectsSourceManual:
			return M4EffectReasonManual
		case !enabled:
			return M4EffectReasonDisabled
		}
		return ""
	}
	plan.skipDiscord = skipExternal(req.Discord.Enabled)
	plan.skipFoundry = skipExternal(req.Foundry.Enabled)
	if req.Cleanup {
		plan.skipCleanup = M4EffectReasonCleanup
	} else {
		plan.skipCleanup = M4EffectReasonDisabled
	}
	return plan, nil
}

func (p m4EffectsPlan) keys() []string {
	return []string{M4EffectDiscordNotes, M4EffectFoundryUpdate, M4EffectCleanup}
}

func (p m4EffectsPlan) skipReason(key string) string {
	switch key {
	case M4EffectDiscordNotes:
		return p.skipDiscord
	case M4EffectFoundryUpdate:
		return p.skipFoundry
	case M4EffectCleanup:
		return p.skipCleanup
	}
	return ""
}

func (p m4EffectsPlan) effectHash(key string) string {
	switch key {
	case M4EffectDiscordNotes:
		return p.discordHash
	case M4EffectFoundryUpdate:
		return p.foundryHash
	case M4EffectCleanup:
		return p.cleanupHash
	}
	return ""
}

func m4EnsureEffectsStateDir(dir string) error {
	if dir == "" {
		return fmt.Errorf("%w: state directory required", ErrM4EffectsInvalid)
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		info, err = os.Lstat(dir)
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%w: invalid state directory", ErrM4EffectsInvalid)
	}
	return nil
}

func m4EffectsJournalPath(stateDir, runID string) string {
	return filepath.Join(stateDir, "m4-effects-"+runID+".json")
}

func m4LoadEffectsJournal(stateDir, runID string, want m4EffectsBinding) (*m4EffectsJournal, error) {
	path := m4EffectsJournalPath(stateDir, runID)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return &m4EffectsJournal{
			Version: m4EffectsJournalVersion,
			Binding: want,
			Effects: make(map[string]m4EffectsRecord),
		}, nil
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() ||
		info.Mode().Perm()&0o077 != 0 || info.Size() > m4EffectsJournalLimit {
		return nil, fmt.Errorf("%w: invalid effects journal", ErrM4EffectsConflict)
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 || len(data) > m4EffectsJournalLimit {
		return nil, fmt.Errorf("%w: invalid effects journal", ErrM4EffectsConflict)
	}
	var journal m4EffectsJournal
	if err := json.Unmarshal(data, &journal); err != nil ||
		journal.Version != m4EffectsJournalVersion || journal.Binding != want || journal.Effects == nil {
		return nil, fmt.Errorf("%w: effects journal binding mismatch", ErrM4EffectsConflict)
	}
	for key, rec := range journal.Effects {
		switch key {
		case M4EffectDiscordNotes, M4EffectFoundryUpdate, M4EffectCleanup:
		default:
			return nil, fmt.Errorf("%w: unknown effects journal entry", ErrM4EffectsConflict)
		}
		if rec.Key != key || rec.OperationID != m4EffectOperationID(want, key) ||
			!m4EffectValidDigest(rec.EffectHash) {
			return nil, fmt.Errorf("%w: effects journal binding mismatch", ErrM4EffectsConflict)
		}
		switch rec.State {
		case M4EffectStateIntent, M4EffectStateHeld, M4EffectStateSkipped, M4EffectStateVerified, M4EffectStateQueued:
		default:
			return nil, fmt.Errorf("%w: invalid effects journal state", ErrM4EffectsConflict)
		}
		if rec.State == M4EffectStateVerified && key != M4EffectDiscordNotes ||
			rec.State == M4EffectStateQueued && (key != M4EffectFoundryUpdate || !rec.Queued) {
			return nil, fmt.Errorf("%w: invalid effects journal receipt", ErrM4EffectsConflict)
		}
	}
	return &journal, nil
}

func m4WriteEffectsJournal(stateDir, runID string, journal *m4EffectsJournal) error {
	data, err := json.Marshal(journal)
	if err != nil || len(data) == 0 || len(data) > m4EffectsJournalLimit {
		return fmt.Errorf("%w: effects journal too large", ErrM4EffectsConflict)
	}
	tmp, err := os.CreateTemp(stateDir, ".m4-effects-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, m4EffectsJournalPath(stateDir, runID)); err != nil {
		return err
	}
	renamed = true
	dir, err := os.Open(stateDir)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Sync()
}

func m4ValidateDiscordReceipt(receipt chronicler.SchedulerNotesReceipt, expected []chronicler.SchedulerAttachmentDigest) string {
	if receipt.Status != "sent" {
		return M4EffectReasonReceiptStatus
	}
	if !m4EffectMessageID(receipt.MessageID) {
		return M4EffectReasonMessageID
	}
	if len(receipt.Attachments) != len(expected) {
		return M4EffectReasonAttachmentMismatch
	}
	got := make(map[string]string, len(receipt.Attachments))
	for _, attachment := range receipt.Attachments {
		if !m4EffectPDFName.MatchString(attachment.Filename) ||
			!m4EffectValidDigest(attachment.SHA256) {
			return M4EffectReasonAttachmentMismatch
		}
		if _, duplicate := got[attachment.Filename]; duplicate {
			return M4EffectReasonAttachmentMismatch
		}
		got[attachment.Filename] = attachment.SHA256
	}
	for _, attachment := range expected {
		if got[attachment.Filename] != attachment.SHA256 {
			return M4EffectReasonAttachmentMismatch
		}
	}
	return ""
}

func m4HeldEffect(rec m4EffectsRecord, reason string) m4EffectsRecord {
	rec.State = M4EffectStateHeld
	rec.Reason = reason
	rec.MessageID = ""
	rec.Attachments = nil
	rec.Queued = false
	return rec
}

func m4EffectHeldIsTerminal(reason string) bool {
	switch reason {
	case M4EffectReasonReceiptStatus, M4EffectReasonMessageID, M4EffectReasonAttachmentMismatch, M4EffectReasonNotQueued:
		return true
	}
	return false
}

func m4ApplyDiscordReceipt(rec m4EffectsRecord, receipt chronicler.SchedulerNotesReceipt, expected []chronicler.SchedulerAttachmentDigest) m4EffectsRecord {
	if reason := m4ValidateDiscordReceipt(receipt, expected); reason != "" {
		return m4HeldEffect(rec, reason)
	}
	attachments := append([]chronicler.SchedulerAttachmentDigest(nil), receipt.Attachments...)
	sort.Slice(attachments, func(i, j int) bool { return attachments[i].Filename < attachments[j].Filename })
	rec.State = M4EffectStateVerified
	rec.Reason = ""
	rec.MessageID = receipt.MessageID
	rec.Attachments = attachments
	rec.Queued = false
	return rec
}

func m4ApplyFoundryReceipt(rec m4EffectsRecord, receipt chronicler.FoundryReceipt) m4EffectsRecord {
	if !receipt.Queued {
		return m4HeldEffect(rec, M4EffectReasonNotQueued)
	}
	rec.State = M4EffectStateQueued
	rec.Reason = ""
	rec.MessageID = ""
	rec.Attachments = nil
	rec.Queued = true
	return rec
}

func m4ReadContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), operationTimeout)
}

func (r M4EffectsRehearsal) reconcileEffect(ctx context.Context, plan m4EffectsPlan, rec m4EffectsRecord) m4EffectsRecord {
	readCtx, cancel := m4ReadContext(ctx)
	defer cancel()
	switch rec.Key {
	case M4EffectDiscordNotes:
		receipt, found, err := r.Discord.ReadDiscordNotesReceipt(readCtx, rec.OperationID)
		if err != nil {
			return m4HeldEffect(rec, M4EffectReasonReceiptUnavailable)
		}
		if !found {
			return m4HeldEffect(rec, M4EffectReasonReceiptMissing)
		}
		return m4ApplyDiscordReceipt(rec, receipt, plan.digests)
	case M4EffectFoundryUpdate:
		receipt, found, err := r.Foundry.ReadFoundryUpdateReceipt(readCtx, rec.OperationID)
		if err != nil {
			return m4HeldEffect(rec, M4EffectReasonReceiptUnavailable)
		}
		if !found {
			return m4HeldEffect(rec, M4EffectReasonReceiptMissing)
		}
		return m4ApplyFoundryReceipt(rec, receipt)
	}
	return m4HeldEffect(rec, M4EffectReasonUncertain)
}

func (r M4EffectsRehearsal) dispatchEffect(ctx context.Context, plan m4EffectsPlan, rec m4EffectsRecord) m4EffectsRecord {
	switch rec.Key {
	case M4EffectDiscordNotes:
		send := M4DiscordSend{
			OperationID:   rec.OperationID,
			EnvironmentID: plan.req.EnvironmentID,
			RunID:         plan.req.RunID,
			Edition:       plan.req.Edition,
			CampaignID:    plan.req.CampaignID,
			SlotID:        plan.req.SlotID,
			GuildID:       plan.req.Discord.GuildID,
			ChannelID:     plan.req.Discord.ChannelID,
			Attachments:   plan.attachments,
		}
		receipt, err := r.Discord.SendDiscordNotes(ctx, send)
		if err != nil {
			readCtx, cancel := m4ReadContext(ctx)
			readReceipt, found, readErr := r.Discord.ReadDiscordNotesReceipt(readCtx, rec.OperationID)
			cancel()
			if readErr == nil && found {
				return m4ApplyDiscordReceipt(rec, readReceipt, plan.digests)
			}
			return m4HeldEffect(rec, M4EffectReasonUncertain)
		}
		return m4ApplyDiscordReceipt(rec, receipt, plan.digests)
	case M4EffectFoundryUpdate:
		queue := M4FoundryQueue{
			OperationID:   rec.OperationID,
			EnvironmentID: plan.req.EnvironmentID,
			RunID:         plan.req.RunID,
			Edition:       plan.req.Edition,
			CampaignID:    plan.req.CampaignID,
			SlotID:        plan.req.SlotID,
			Update:        plan.req.Foundry.Update,
		}
		receipt, err := r.Foundry.QueueFoundryUpdate(ctx, queue)
		if err != nil {
			readCtx, cancel := m4ReadContext(ctx)
			readReceipt, found, readErr := r.Foundry.ReadFoundryUpdateReceipt(readCtx, rec.OperationID)
			cancel()
			if readErr == nil && found {
				return m4ApplyFoundryReceipt(rec, readReceipt)
			}
			return m4HeldEffect(rec, M4EffectReasonUncertain)
		}
		return m4ApplyFoundryReceipt(rec, receipt)
	}
	return m4HeldEffect(rec, M4EffectReasonUncertain)
}

func m4EffectOutcome(rec m4EffectsRecord) M4EffectOutcome {
	out := M4EffectOutcome{
		Key:         rec.Key,
		OperationID: rec.OperationID,
		State:       rec.State,
		Reason:      rec.Reason,
		MessageID:   rec.MessageID,
		Queued:      rec.Queued,
	}
	if len(rec.Attachments) > 0 {
		out.Attachments = append([]chronicler.SchedulerAttachmentDigest(nil), rec.Attachments...)
	}
	return out
}

// Run dispatches missing effects, persists intent before any fake send, and
// reconciles existing intent/held records by read-only receipt retrieval only.
// It never resends an uncertain effect and never applies Foundry or cleanup.
func (r M4EffectsRehearsal) Run(ctx context.Context, req M4EffectsRequest) (M4EffectsResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	plan, err := m4EffectPreparePlan(req)
	if err != nil {
		return M4EffectsResult{}, err
	}
	if err := m4EnsureEffectsStateDir(r.StateDir); err != nil {
		return M4EffectsResult{}, err
	}
	journal, err := m4LoadEffectsJournal(r.StateDir, req.RunID, plan.binding)
	if err != nil {
		return M4EffectsResult{}, err
	}
	result := M4EffectsResult{
		EnvironmentID: req.EnvironmentID,
		RunID:         req.RunID,
		Edition:       req.Edition,
		Effects:       make([]M4EffectOutcome, 0, len(plan.keys())),
	}
	for _, key := range plan.keys() {
		opID := m4EffectOperationID(plan.binding, key)
		effectHash := plan.effectHash(key)
		rec, exists := journal.Effects[key]
		if exists {
			if rec.Key != key || rec.OperationID != opID || rec.EffectHash != effectHash {
				return M4EffectsResult{}, fmt.Errorf("%w: effect payload changed", ErrM4EffectsConflict)
			}
			switch rec.State {
			case M4EffectStateSkipped:
				if rec.Reason == "" || rec.Reason != plan.skipReason(key) {
					return M4EffectsResult{}, fmt.Errorf("%w: skipped effect mismatch", ErrM4EffectsConflict)
				}
			case M4EffectStateVerified:
				if rec.Reason != "" || m4ValidateDiscordReceipt(chronicler.SchedulerNotesReceipt{
					Status:      "sent",
					MessageID:   rec.MessageID,
					Attachments: rec.Attachments,
				}, plan.digests) != "" {
					return M4EffectsResult{}, fmt.Errorf("%w: verified receipt mismatch", ErrM4EffectsConflict)
				}
			case M4EffectStateQueued:
				if rec.Reason != "" || !rec.Queued {
					return M4EffectsResult{}, fmt.Errorf("%w: queued receipt mismatch", ErrM4EffectsConflict)
				}
			case M4EffectStateIntent, M4EffectStateHeld:
				if key == M4EffectCleanup ||
					key == M4EffectDiscordNotes && r.Discord == nil ||
					key == M4EffectFoundryUpdate && r.Foundry == nil {
					if key == M4EffectCleanup {
						return M4EffectsResult{}, fmt.Errorf("%w: invalid cleanup journal state", ErrM4EffectsConflict)
					}
					return M4EffectsResult{}, ErrM4EffectsTransport
				}
				if rec.State == M4EffectStateHeld && m4EffectHeldIsTerminal(rec.Reason) {
					break
				}
				rec = r.reconcileEffect(ctx, plan, rec)
				journal.Effects[key] = rec
				if err := m4WriteEffectsJournal(r.StateDir, req.RunID, journal); err != nil {
					return M4EffectsResult{}, err
				}
			default:
				return M4EffectsResult{}, fmt.Errorf("%w: invalid effect state", ErrM4EffectsConflict)
			}
		} else if reason := plan.skipReason(key); reason != "" {
			rec = m4EffectsRecord{
				Key:         key,
				OperationID: opID,
				EffectHash:  effectHash,
				State:       M4EffectStateSkipped,
				Reason:      reason,
			}
			journal.Effects[key] = rec
			if err := m4WriteEffectsJournal(r.StateDir, req.RunID, journal); err != nil {
				return M4EffectsResult{}, err
			}
		} else {
			if key == M4EffectDiscordNotes && r.Discord == nil ||
				key == M4EffectFoundryUpdate && r.Foundry == nil ||
				key == M4EffectCleanup {
				return M4EffectsResult{}, ErrM4EffectsTransport
			}
			rec = m4EffectsRecord{
				Key:         key,
				OperationID: opID,
				EffectHash:  effectHash,
				State:       M4EffectStateIntent,
			}
			journal.Effects[key] = rec
			if err := m4WriteEffectsJournal(r.StateDir, req.RunID, journal); err != nil {
				return M4EffectsResult{}, err
			}
			rec = r.dispatchEffect(ctx, plan, rec)
			journal.Effects[key] = rec
			if err := m4WriteEffectsJournal(r.StateDir, req.RunID, journal); err != nil {
				return M4EffectsResult{}, err
			}
		}
		result.Effects = append(result.Effects, m4EffectOutcome(rec))
	}
	return result, nil
}
