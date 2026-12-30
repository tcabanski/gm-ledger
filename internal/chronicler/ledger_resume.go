// SPDX-License-Identifier: GPL-3.0-or-later
// Safe resume of a stopped private Ledger run from its durable engine state.

package chronicler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// ErrResumeUnavailable reports that a private run is missing, not safely
// resumable, or no longer matches the managed identity supplied by the caller.
var ErrResumeUnavailable = errors.New("private run cannot be safely resumed")

func validateResumeSpec(spec Spec) error {
	if !validAdapterHex(spec.RunID) || !validAdapterHex(spec.ArchiveSHA256) {
		return errors.New("invalid run or archive identity")
	}
	if !validAdapterLabel(spec.CampaignID, 200) || !validAdapterLabel(spec.SlotID, 200) ||
		!validAdapterLabel(spec.Campaign, 200) || !validAdapterLabel(spec.Folder, 240) {
		return errors.New("invalid campaign identity")
	}
	if _, err := campaignPath(spec.Folder); err != nil {
		return errors.New("invalid campaign folder")
	}
	if !snowflake(spec.GuildID) || !snowflake(spec.RecordingChannelID) {
		return errors.New("invalid recording venue")
	}
	if spec.Timezone != "" {
		if !validAdapterLabel(spec.Timezone, 64) || spec.Timezone == "Local" {
			return errors.New("invalid timezone")
		}
		if _, err := time.LoadLocation(spec.Timezone); err != nil {
			return errors.New("invalid timezone")
		}
	}
	if spec.Number < 0 || spec.Number > 100000000 || spec.Start.IsZero() || spec.DurationMinutes < 1 || spec.DurationMinutes > 24*60 {
		return errors.New("invalid session timing")
	}
	if _, err := adapterPath(spec.ArchivePath); err != nil {
		return errors.New("invalid source archive path")
	}
	if _, err := adapterPath(spec.StateDir); err != nil {
		return errors.New("invalid state directory")
	}
	if _, err := adapterPath(spec.VaultDir); err != nil {
		return errors.New("invalid vault directory")
	}
	if _, err := adapterPath(spec.ModelsPath); err != nil {
		return errors.New("invalid model configuration path")
	}
	if spec.StateDir == spec.VaultDir ||
		strings.HasPrefix(spec.StateDir, spec.VaultDir+string(filepath.Separator)) ||
		strings.HasPrefix(spec.VaultDir, spec.StateDir+string(filepath.Separator)) {
		return errors.New("state and vault directories must be separate")
	}
	if !validEndpoint(spec.ModelEndpoint) || !credentialName.MatchString(spec.CredentialEnv) {
		return errors.New("invalid model policy")
	}
	if len(spec.Cast) == 0 || len(spec.Cast) > adapterMaxCast {
		return errors.New("invalid cast")
	}
	gmCount := 0
	seenID := map[string]bool{}
	for _, seat := range spec.Cast {
		if !validAdapterLabel(seat.Character, 200) || !snowflake(seat.DiscordID) || seenID[seat.DiscordID] {
			return errors.New("invalid cast")
		}
		seenID[seat.DiscordID] = true
		if seat.IsGM {
			gmCount++
		}
	}
	if gmCount != 1 {
		return errors.New("cast requires exactly one GM")
	}
	if len(spec.Mapping) == 0 {
		return errors.New("speaker mapping required")
	}
	for voice, id := range spec.Mapping {
		if !validAdapterLabel(voice, 200) || !validAdapterLabel(id, 64) {
			return errors.New("invalid speaker mapping")
		}
	}
	return nil
}

// openResumeApp opens only the durable private state and its writer lock. It
// deliberately does not read current model configuration, vault notes, or
// library files for inference.
func openResumeApp(spec Spec) (*App, error) {
	if err := adapterDir(spec.StateDir, true); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(spec.StateDir, "chronicler.sqlite")
	info, err := os.Lstat(dbPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || !adapterOwner(info) {
		return nil, errors.New("private run database unavailable")
	}
	cfg := adapterConfig(spec)
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(cfg.State, "instance.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			lock.Close()
		}
	}()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA busy_timeout=5000;`); err != nil {
		db.Close()
		return nil, err
	}
	app := &App{cfg: cfg, db: db, loc: loc, active: map[string]bool{}, lock: lock}
	app.setTestModeOverride(true)
	ok = true
	return app, nil
}

func resumeRawEmpty(raw json.RawMessage) bool {
	value := strings.TrimSpace(string(raw))
	return value == "" || value == "null" || value == "[]"
}

func resumeCastEqual(want, got []CastMember) bool {
	if len(want) != len(got) {
		return false
	}
	for i := range want {
		a, b := want[i], got[i]
		if a.ID != b.ID || a.DiscordID != b.DiscordID || a.DiscordName != b.DiscordName ||
			a.CharacterName != b.CharacterName || a.IsGM != b.IsGM || a.Retired != b.Retired ||
			!resumeRawEmpty(a.Companions) || !resumeRawEmpty(b.Companions) {
			return false
		}
	}
	return true
}

func resumeMappingEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if other, ok := b[k]; !ok || other != v {
			return false
		}
	}
	return true
}

func validateResumeIdentity(a *App, run Run, spec Spec) error {
	if run.ID != spec.RunID || !run.Private || run.Standalone ||
		(run.CampaignID != adapterCampaignID(spec.CampaignID) && run.CampaignID != spec.CampaignID) ||
		run.Campaign != spec.Campaign || run.Slot != spec.SlotID || run.Number != spec.Number ||
		run.Date != spec.Start.UTC().Format("2006-01-02") {
		return errors.New("run identity conflict")
	}
	data, err := runData(run)
	if err != nil {
		return err
	}
	if data.LinkedCampaignID != spec.CampaignID || data.SourceHash != spec.ArchiveSHA256 ||
		data.StartsAt != spec.Start.UTC().Format(time.RFC3339) || data.Duration != spec.DurationMinutes ||
		data.Settings.ObsidianFolder != spec.Folder || data.Settings.GuildID != spec.GuildID ||
		data.Settings.RecordingChannelID != spec.RecordingChannelID {
		return errors.New("run identity conflict")
	}
	if !resumeCastEqual(adapterCast(spec.Cast), data.Cast) || !resumeMappingEqual(run.Mapping, spec.Mapping) {
		return errors.New("run cast conflict")
	}
	staged := filepath.Join(spec.StateDir, spec.RunID+".zip")
	if a.archivePath(run) != staged {
		return errors.New("run source conflict")
	}
	if err := verifyArchiveDigest(staged, data.SourceHash); err != nil {
		return err
	}
	source, err := loadAdapterSource(staged, data.SourceHash)
	if err != nil {
		return err
	}
	if err := validateAdapterRecording(source, spec, run.Mapping); err != nil {
		return err
	}
	if run.ModelRevision == "" {
		return errors.New("pinned model revision unavailable")
	}
	if _, err := a.pinnedModels(run); err != nil {
		return err
	}
	return nil
}

// claimResume commits the stopped -> running transition with a persisted
// version CAS before any provider dispatch is possible.
func (a *App) claimResume(expected Run) (Run, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	tx, err := a.db.Begin()
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback()
	var body []byte
	if err := tx.QueryRow(`SELECT body FROM runs WHERE id=?`, expected.ID).Scan(&body); err != nil {
		return Run{}, err
	}
	var current Run
	if err := json.Unmarshal(body, &current); err != nil {
		return Run{}, err
	}
	if current.Version != expected.Version || current.Status != "stopped" || !current.Private ||
		current.Approved || current.StopUncertain || current.ResumeBlocked || !a.resumable(current) ||
		unknownDocument(current) {
		return Run{}, errors.New("resume state changed")
	}
	if current.branch == nil {
		syncVariantProgress(&current)
	}
	current.Status, current.Reason = "running", "Working on resume"
	current.ResumeBlocked = false
	current.Version++
	current.Updated = stamp()
	persisted := current
	persisted.ResumeBlocked = false
	encoded, err := json.Marshal(&persisted)
	if err != nil {
		return Run{}, err
	}
	result, err := tx.Exec(`UPDATE runs SET body=? WHERE id=? AND body=?`,
		encoded, current.ID, body)
	if err != nil {
		return Run{}, err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		return Run{}, errors.New("resume state changed")
	}
	if _, err := tx.Exec(`INSERT INTO events(run,at,stage,detail) VALUES(?,?,?,?)`,
		current.ID, current.Updated, "generate", current.Reason); err != nil {
		return Run{}, err
	}
	if err := tx.Commit(); err != nil {
		return Run{}, err
	}
	return current, nil
}

// Resume continues only a provably stopped, resumable private run using its
// original SQLite state, staged archive, and pinned model revision.
func Resume(ctx context.Context, spec Spec) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := validateResumeSpec(spec); err != nil {
		return Result{}, ErrResumeUnavailable
	}
	app, err := openResumeApp(spec)
	if err != nil {
		return Result{}, ErrResumeUnavailable
	}
	app.runContext = ctx
	defer app.close()
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	run, err := app.load(spec.RunID)
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, ErrResumeUnavailable
	}
	if err != nil {
		return Result{}, ErrResumeUnavailable
	}
	if err := validateResumeIdentity(app, run, spec); err != nil {
		return Result{}, ErrResumeUnavailable
	}
	if !run.Private || !app.resumable(run) || unknownDocument(run) {
		return Result{}, ErrResumeUnavailable
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	run, err = app.claimResume(run)
	if err != nil {
		return Result{}, ErrResumeUnavailable
	}
	if err := ctx.Err(); err != nil {
		run.Status, run.Reason = "stopped", stopStoppedReason
		_ = app.save(&run, "stopped", run.Reason)
		return Result{}, err
	}
	watch := startStopWatch(app, run.ID, spec.StopRequested)
	defer watch.finish()
	genErr := app.generate(&run)
	stopRequested := watch.finish()
	if err := ctx.Err(); err != nil {
		if persisted, loadErr := app.load(run.ID); loadErr == nil {
			run = persisted
		}
		if unknownDocument(run) || unknownReceipt(run) {
			run.Status = "interrupted"
			run.Reason = "Editorial work requires reconciliation after an uncertain operation"
		} else if run.Status != "interrupted" && run.Status != "stopping" && run.Status != "stopped" {
			run.Status = "held"
			run.Reason = "Editorial generation cancelled; review private checkpoint"
		}
		_ = app.save(&run, "attention", run.Reason)
		result, resultErr := adapterResult(app, run)
		if resultErr != nil {
			return Result{}, errors.New("editorial generation cancelled")
		}
		return result, err
	}
	if result, stopped, err := finishStoppedRun(app, &run, stopRequested, genErr); stopped {
		return result, err
	}
	if genErr != nil {
		if run.Status != "interrupted" {
			run.Status = "held"
		}
		run.Reason = "Editorial generation did not complete; review private checkpoint"
		if unknownDocument(run) || unknownReceipt(run) {
			run.Status = "interrupted"
			run.Reason = "Editorial work requires reconciliation after an uncertain operation"
		}
		_ = app.save(&run, "attention", run.Reason)
		result, resultErr := adapterResult(app, run)
		if resultErr != nil {
			return Result{}, errors.New("editorial generation did not complete")
		}
		return result, genErr
	}
	refreshStatus(&run)
	if err := app.save(&run, "checkpoint", run.Reason); err != nil {
		return Result{}, errors.New("editorial checkpoint could not be saved")
	}
	return adapterResult(app, run)
}
