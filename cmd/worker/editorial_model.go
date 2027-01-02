// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"gm-ledger/internal/chronicler"
	"gm-ledger/internal/editorial"
)

const (
	modelEditorialFlagEnv        = "LEDGER_MODEL_EDITORIAL"
	modelEditorialConfigName     = "editorial-model.json"
	modelEditorialConfigLimit    = 64 << 10
	modelEditorialEndpointEnv    = "LEDGER_EDITORIAL_MODEL_ENDPOINT"
	modelEditorialCredentialEnv  = "LEDGER_EDITORIAL_CREDENTIAL_ENV"
	modelEditorialModeHeader     = "X-Ledger-Editorial-Mode"
	modelEditorialCampaignHeader = "X-Ledger-Editorial-Campaign"
	modelEditorialSlotHeader     = "X-Ledger-Editorial-Slot"
	modelStateDir                = "model-state"
	modelResultName              = "result.json"
	modelRenewInterval           = 5 * time.Second
)

type editorialModelConfig struct {
	CampaignID    string            `json:"campaignId"`
	SlotID        string            `json:"slotId"`
	Folder        string            `json:"folder"`
	ArchivePath   string            `json:"archivePath"`
	ArchiveSHA256 string            `json:"archiveSha256"`
	VaultDir      string            `json:"vaultDir"`
	ModelsPath    string            `json:"modelsPath"`
	Mapping       map[string]string `json:"mapping"`
}

type editorialModelSetup struct {
	CampaignID    string
	SlotID        string
	Folder        string
	ArchivePath   string
	ArchiveSHA256 string
	VaultDir      string
	ModelsPath    string
	Mapping       map[string]string
	ModelEndpoint string
	CredentialEnv string
	SharedRoots   []string
	Library       []chronicler.LedgerLibrarySource
}

func modelEditorialEnabled() (bool, error) {
	setting := os.Getenv(modelEditorialFlagEnv)
	if setting == "" {
		return false, nil
	}
	if setting != "1" {
		return false, fail("config", modelEditorialFlagEnv+" must be 1 when set")
	}
	return true, nil
}

func (w *worker) sandboxRoot() string {
	if w.rootPath != "" {
		return w.rootPath
	}
	return os.Getenv("LEDGER_SANDBOX")
}

func validEditorialModelLabel(value string, limit int) bool {
	if value == "" || len(value) > limit || strings.TrimSpace(value) != value || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validEditorialModelDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func resolveEditorialModelConfigPath(rootPath, raw string) (string, error) {
	if rootPath == "" || raw == "" || strings.ContainsRune(raw, 0) || strings.Contains(raw, "\\") ||
		filepath.IsAbs(raw) || raw == "." || filepath.Clean(raw) != raw || !filepath.IsLocal(raw) {
		return "", errors.New("path invalid")
	}
	abs, err := resolveEditorialPath(rootPath, raw)
	if err != nil {
		return "", err
	}
	if err := checkEditorialChain(rootPath, abs, true); err != nil {
		return "", err
	}
	return abs, nil
}

func (w *worker) readEditorialModelConfig() ([]byte, error) {
	info, err := w.root.Lstat(modelEditorialConfigName)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() ||
		!editorialOwner(info) || info.Mode().Perm()&0o077 != 0 ||
		info.Size() < 1 || info.Size() > modelEditorialConfigLimit {
		return nil, errors.New("config invalid")
	}
	file, err := w.root.OpenFile(modelEditorialConfigName, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("config unavailable")
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) ||
		!editorialOwner(opened) || opened.Mode().Perm()&0o077 != 0 ||
		opened.Size() < 1 || opened.Size() > modelEditorialConfigLimit {
		return nil, errors.New("config invalid")
	}
	data, err := io.ReadAll(io.LimitReader(file, modelEditorialConfigLimit+1))
	if err != nil || len(data) == 0 || len(data) > modelEditorialConfigLimit {
		return nil, errors.New("config invalid")
	}
	return data, nil
}

func (w *worker) loadEditorialModelSetup() (*editorialModelSetup, error) {
	data, err := w.readEditorialModelConfig()
	if err != nil {
		return nil, fail("config", "editorial model configuration rejected")
	}
	var cfg editorialModelConfig
	if err := strictEditorialJSON(data, &cfg); err != nil {
		return nil, fail("config", "editorial model configuration rejected")
	}
	if !validEditorialModelLabel(cfg.CampaignID, 200) || !validEditorialModelLabel(cfg.SlotID, 200) ||
		!validEditorialModelLabel(cfg.Folder, 240) || !editorialCampaignFolder(cfg.Folder) ||
		!validEditorialModelDigest(cfg.ArchiveSHA256) || len(cfg.Mapping) == 0 {
		return nil, fail("config", "editorial model configuration rejected")
	}
	if _, ok := w.folderForLabel(cfg.Folder); !ok {
		return nil, fail("config", "editorial model configuration rejected")
	}
	for voice, id := range cfg.Mapping {
		if !validEditorialModelLabel(voice, 200) || !validEditorialModelLabel(id, 64) {
			return nil, fail("config", "editorial model configuration rejected")
		}
	}
	rootPath := w.sandboxRoot()
	if rootPath == "" {
		return nil, fail("config", "editorial model configuration rejected")
	}
	archive, err := resolveEditorialModelConfigPath(rootPath, cfg.ArchivePath)
	if err != nil {
		return nil, fail("config", "editorial model configuration rejected")
	}
	vault, err := resolveEditorialModelConfigPath(rootPath, cfg.VaultDir)
	if err != nil {
		return nil, fail("config", "editorial model configuration rejected")
	}
	models, err := resolveEditorialModelConfigPath(rootPath, cfg.ModelsPath)
	if err != nil {
		return nil, fail("config", "editorial model configuration rejected")
	}
	if err := editorialInputFile(rootPath, archive, editorialArchiveLimit); err != nil {
		return nil, fail("config", "editorial model configuration rejected")
	}
	if err := editorialInputFile(rootPath, models, editorialModelsLimit); err != nil {
		return nil, fail("config", "editorial model configuration rejected")
	}
	if err := validateEditorialSnapshot(rootPath, vault, cfg.Folder); err != nil {
		return nil, fail("config", "editorial model configuration rejected")
	}
	stateRoot := filepath.Join(rootPath, modelStateDir)
	journalRoot := filepath.Join(rootPath, editorialStateDir)
	for _, pair := range [][2]string{
		{stateRoot, vault}, {stateRoot, archive}, {stateRoot, models}, {stateRoot, journalRoot},
		{journalRoot, vault}, {journalRoot, archive}, {journalRoot, models},
		{vault, archive}, {vault, models}, {archive, models},
	} {
		if editorialPathsOverlap(pair[0], pair[1]) {
			return nil, fail("config", "editorial model configuration rejected")
		}
	}
	endpoint := os.Getenv(modelEditorialEndpointEnv)
	credentialEnv := os.Getenv(modelEditorialCredentialEnv)
	if strings.TrimSpace(endpoint) == "" || endpoint != strings.TrimSpace(endpoint) ||
		strings.TrimSpace(credentialEnv) == "" || credentialEnv != strings.TrimSpace(credentialEnv) {
		return nil, fail("config", "model endpoint and credential reference required")
	}
	policy := chronicler.ModelPolicy{Endpoint: endpoint, CredentialEnv: credentialEnv}
	if err := policy.Validate(chronicler.Spec{ModelsPath: models, ModelEndpoint: endpoint, CredentialEnv: credentialEnv}); err != nil {
		return nil, fail("config", "model policy rejected")
	}
	mapping := make(map[string]string, len(cfg.Mapping))
	for voice, id := range cfg.Mapping {
		mapping[voice] = id
	}
	return &editorialModelSetup{
		CampaignID: cfg.CampaignID, SlotID: cfg.SlotID, Folder: cfg.Folder,
		ArchivePath: archive, ArchiveSHA256: cfg.ArchiveSHA256,
		VaultDir: vault, ModelsPath: models, Mapping: mapping,
		ModelEndpoint: endpoint, CredentialEnv: credentialEnv,
	}, nil
}

func (w *worker) initModelState() error {
	info, err := w.root.Lstat(modelStateDir)
	if errors.Is(err, os.ErrNotExist) {
		if err := w.root.Mkdir(modelStateDir, 0o700); err != nil {
			return err
		}
		if dir, openErr := w.root.Open("."); openErr == nil {
			_ = dir.Sync()
			_ = dir.Close()
		}
		info, err = w.root.Lstat(modelStateDir)
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("model state invalid")
	}
	if err := requireOwnerOnly(info, "model state"); err != nil {
		return err
	}
	dir, err := w.root.Open(modelStateDir)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		child := path.Join(modelStateDir, entry.Name())
		childInfo, err := w.root.Lstat(child)
		if err != nil || childInfo.Mode()&os.ModeSymlink != 0 || !childInfo.IsDir() {
			return errors.New("model state invalid")
		}
		if err := requireOwnerOnly(childInfo, "model state"); err != nil {
			return err
		}
	}
	return nil
}

func syncWorkerDir(root *os.Root, rel string) error {
	dir, err := root.Open(rel)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Sync()
}

func (w *worker) ensureModelRunState(runID string) (string, error) {
	if !validEditorialModelDigest(runID) {
		return "", errors.New("invalid run")
	}
	rootPath := w.sandboxRoot()
	if rootPath == "" {
		return "", errors.New("state unavailable")
	}
	rel := path.Join(modelStateDir, runID)
	info, err := w.root.Lstat(rel)
	if errors.Is(err, os.ErrNotExist) {
		if err := w.root.Mkdir(rel, 0o700); err != nil {
			return "", errors.New("state unavailable")
		}
		if err := syncWorkerDir(w.root, modelStateDir); err != nil {
			return "", errors.New("state unavailable")
		}
		info, err = w.root.Lstat(rel)
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", errors.New("state invalid")
	}
	if err := requireOwnerOnly(info, "model state"); err != nil {
		return "", err
	}
	abs := filepath.Join(rootPath, filepath.FromSlash(rel))
	if err := editorialPrivateDir(rootPath, abs, true); err != nil {
		return "", errors.New("state invalid")
	}
	return abs, nil
}

func modelClaimAgrees(setup *editorialModelSetup, in editorial.Input) bool {
	return setup != nil && in.Mode == "model" &&
		in.CampaignID == setup.CampaignID && in.SlotID == setup.SlotID
}

func buildModelEditorialSpec(rootPath string, setup *editorialModelSetup, claim *editorial.Claim, stateDir string) (chronicler.Spec, error) {
	if setup == nil || claim == nil || !modelClaimAgrees(setup, claim.Input) {
		return chronicler.Spec{}, errors.New("claim rejected")
	}
	if !validEditorialModelLabel(claim.Input.Campaign, 200) {
		return chronicler.Spec{}, errors.New("claim rejected")
	}
	gmMatches := 0
	for _, member := range claim.Input.Cast {
		if member.IsGM {
			gmMatches++
			if member.DiscordID != claim.Input.GMID {
				return chronicler.Spec{}, errors.New("claim rejected")
			}
		}
	}
	if gmMatches != 1 {
		return chronicler.Spec{}, errors.New("claim rejected")
	}
	var library []chronicler.LedgerLibrarySource
	if claim.Resume {
		library = setup.Library
	} else {
		if err := validateEditorialSnapshot(rootPath, setup.VaultDir, setup.Folder); err != nil {
			return chronicler.Spec{}, err
		}
		if err := editorialInputFile(rootPath, setup.ArchivePath, editorialArchiveLimit); err != nil {
			return chronicler.Spec{}, err
		}
		if err := editorialInputFile(rootPath, setup.ModelsPath, editorialModelsLimit); err != nil {
			return chronicler.Spec{}, err
		}
		var err error
		if library, err = checkManagedLibrarySources(rootPath, setup.VaultDir,
			managedLibraryScope(setup.VaultDir, setup.Folder, setup.SharedRoots), setup.Library, false); err != nil {
			return chronicler.Spec{}, err
		}
	}
	archiveOverlaps := editorialPathsOverlap(stateDir, setup.ArchivePath)
	if claim.Resume && filepath.Clean(setup.ArchivePath) == filepath.Join(stateDir, claim.ID+".zip") {
		archiveOverlaps = false
	}
	if editorialPathsOverlap(stateDir, setup.VaultDir) || archiveOverlaps ||
		editorialPathsOverlap(stateDir, setup.ModelsPath) ||
		editorialPathsOverlap(stateDir, filepath.Join(rootPath, editorialStateDir)) {
		return chronicler.Spec{}, errors.New("state overlaps inputs")
	}
	seats := make([]chronicler.Seat, len(claim.Input.Cast))
	for i, member := range claim.Input.Cast {
		seats[i] = chronicler.Seat{Character: member.Character, DiscordID: member.DiscordID, IsGM: member.IsGM}
	}
	mapping := make(map[string]string, len(setup.Mapping))
	for voice, id := range setup.Mapping {
		mapping[voice] = id
	}
	return chronicler.Spec{
		RunID: claim.ID, CampaignID: claim.Input.CampaignID, Campaign: claim.Input.Campaign,
		Folder: setup.Folder, SlotID: claim.Input.SlotID, Number: claim.Input.Number,
		Start: claim.Input.Start, DurationMinutes: claim.Input.DurationMinutes,
		GuildID: claim.Input.GuildID, RecordingChannelID: claim.Input.RecordingChannelID,
		Timezone: claim.Input.Timezone, ArchivePath: setup.ArchivePath, ArchiveSHA256: setup.ArchiveSHA256,
		StateDir: stateDir, VaultDir: setup.VaultDir, ModelsPath: setup.ModelsPath,
		ModelEndpoint: setup.ModelEndpoint, CredentialEnv: setup.CredentialEnv,
		Cast: seats, Mapping: mapping, StrictHistory: claim.Input.Recording != nil,
		GenerateTeaser: claim.Input.GenerateTeaser, FixedTeaser: claim.Input.FixedTeaser, Library: library,
	}, nil
}

func (w *worker) claimEditorialModelJob(ctx context.Context, setup *editorialModelSetup) (*editorial.Claim, error) {
	if setup == nil || !validEditorialModelLabel(setup.CampaignID, 200) || !validEditorialModelLabel(setup.SlotID, 200) {
		return nil, errors.New("editorial setup invalid")
	}
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	status, body, err := w.doOnceWithHeaders(requestCtx, http.MethodPost, "/api/worker/v1/editorial/claim", nil,
		map[string]string{
			modelEditorialModeHeader:     "model",
			modelEditorialCampaignHeader: setup.CampaignID,
			modelEditorialSlotHeader:     setup.SlotID,
		})
	if err != nil || status == http.StatusNoContent {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, errors.New("editorial claim failed")
	}
	var claim editorial.Claim
	if err := strictEditorialJSON(body, &claim); err != nil || !validEditorialModelDigest(claim.ID) ||
		claim.Attempt < 1 || !modelClaimAgrees(setup, claim.Input) {
		return nil, errors.New("editorial claim invalid")
	}
	return &claim, nil
}

func (w *worker) renewModelEditorialLease(ctx context.Context, runID string, attempt int64) bool {
	valid, _ := w.renewModelEditorialLeaseState(ctx, runID, attempt)
	return valid
}

func (w *worker) renewModelEditorialLeaseState(ctx context.Context, runID string, attempt int64) (bool, bool) {
	if !validEditorialModelDigest(runID) || attempt < 1 {
		return false, false
	}
	payload, err := json.Marshal(editorial.LeaseRenewal{Attempt: attempt})
	if err != nil {
		return false, false
	}
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(
		requestCtx, http.MethodPost, w.base+"/api/worker/v1/editorial/"+runID+"/renew", bytes.NewReader(payload),
	)
	if err != nil {
		return false, false
	}
	req.Header.Set("Authorization", "Bearer "+w.token)
	req.Header.Set("X-Ledger-Environment", w.env)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		return false, false
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBody+1))
	if err != nil || len(data) > maxJSONBody || resp.StatusCode != http.StatusNoContent {
		return false, false
	}
	values := resp.Header.Values(editorial.StopHeader)
	stopRequested := len(values) == 1 && values[0] == editorial.StopHeaderValue
	return true, stopRequested
}

func (w *worker) startModelLeaseRenewal(ctx context.Context, runID string, attempt int64, cancelEngine context.CancelFunc, requestStop ...func()) func() bool {
	var onStop func()
	if len(requestStop) > 0 {
		onStop = requestStop[0]
	}
	stopCh := make(chan struct{})
	done := make(chan struct{})
	var stopping atomic.Bool
	var lost atomic.Bool
	go func() {
		defer close(done)
		timer := time.NewTimer(modelRenewInterval)
		defer timer.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ctx.Done():
				return
			case <-timer.C:
				valid, stopRequested := w.renewModelEditorialLeaseState(ctx, runID, attempt)
				if !valid {
					if !stopping.Load() && ctx.Err() == nil {
						lost.Store(true)
						cancelEngine()
					}
					return
				}
				if stopRequested && onStop != nil {
					onStop()
				}
				timer.Reset(modelRenewInterval)
			}
		}
	}()
	return func() bool {
		stopping.Store(true)
		close(stopCh)
		<-done
		return lost.Load()
	}
}

func modelResultNameForAttempt(attempt int64) string {
	if attempt <= 1 {
		return modelResultName
	}
	return "result-" + strconv.FormatInt(attempt, 10) + ".json"
}

func (w *worker) reserveModelEditorialAttempt(runID string, attempt int64, resume bool) error {
	if resume && attempt < 2 {
		return errors.New("invalid editorial reservation")
	}
	return w.createEditorialReservation(runID, attempt)
}

func (w *worker) writeModelEditorialResult(runID string, result chronicler.Result) error {
	return w.writeModelEditorialResultAttempt(runID, 1, result)
}

func (w *worker) writeModelEditorialResultAttempt(runID string, attempt int64, result chronicler.Result) error {
	if !validEditorialModelDigest(runID) || attempt < 1 {
		return errors.New("invalid run")
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	rel := path.Join(modelStateDir, runID, modelResultNameForAttempt(attempt))
	file, err := w.root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return errors.New("result unavailable")
	}
	if err := writeEditorialFile(file, data); err != nil {
		_ = w.root.Remove(rel)
		return errors.New("result unavailable")
	}
	if err := syncWorkerDir(w.root, path.Join(modelStateDir, runID)); err != nil {
		return errors.New("result unavailable")
	}
	return nil
}

func (w *worker) replayModelEditorial(ctx context.Context, runID string, attempt int64) {
	record, err := w.readEditorialJournal(runID)
	if err == nil && record.State == editorialReady && record.Attempt == attempt &&
		record.Settlement != nil && record.Settlement.Attempt == attempt &&
		record.Settlement.Status == "ready" && record.Settlement.Reason == "" &&
		validModelEditorialEdition(record.Edition) {
		if err := w.postEditorialSettlement(ctx, runID, *record.Settlement); err != nil {
			if ctx.Err() == nil {
				w.logger.Printf("editorial settlement replay failed")
			}
		}
		return
	}
	w.logger.Printf("editorial replay rejected")
	_ = w.postEditorialSettlement(ctx, runID, editorial.Settlement{Attempt: attempt, Status: "held", Reason: "uncertain"})
}

func (w *worker) processModelEditorialClaim(ctx context.Context, setup *editorialModelSetup, claim *editorial.Claim) {
	if setup == nil || claim == nil || !validEditorialModelDigest(claim.ID) || claim.Attempt < 1 {
		return
	}
	if ctx.Err() != nil {
		return
	}
	if !modelClaimAgrees(setup, claim.Input) || claim.Resume && claim.Attempt < 2 {
		w.logger.Printf("editorial claim rejected")
		return
	}
	valid, stop := w.renewModelEditorialLeaseState(ctx, claim.ID, claim.Attempt)
	if !valid {
		w.logger.Printf("editorial lease unavailable")
		return
	}
	stopCh := make(chan struct{})
	var stopOnce sync.Once
	var stopRequested atomic.Bool
	requestStop := func() {
		stopOnce.Do(func() {
			stopRequested.Store(true)
			close(stopCh)
		})
	}
	if stop {
		requestStop()
	}
	if err := w.reserveModelEditorialAttempt(claim.ID, claim.Attempt, claim.Resume); err != nil {
		if errors.Is(err, os.ErrExist) {
			w.replayModelEditorial(ctx, claim.ID, claim.Attempt)
			return
		}
		w.logger.Printf("editorial state unavailable")
		_ = w.postEditorialSettlement(ctx, claim.ID, editorial.Settlement{Attempt: claim.Attempt, Status: "held", Reason: "state_unavailable"})
		return
	}
	stateDir, err := w.ensureModelRunState(claim.ID)
	if err != nil {
		w.logger.Printf("editorial state unavailable")
		_ = w.postEditorialSettlement(ctx, claim.ID, editorial.Settlement{Attempt: claim.Attempt, Status: "held", Reason: "uncertain"})
		return
	}
	rootPath := w.sandboxRoot()
	spec, err := buildModelEditorialSpec(rootPath, setup, claim, stateDir)
	if err != nil {
		reason := "source_rejected"
		if claim.Resume {
			reason = "uncertain"
		}
		w.logger.Printf("editorial %s", reason)
		_ = w.postEditorialSettlement(ctx, claim.ID, editorial.Settlement{Attempt: claim.Attempt, Status: "held", Reason: reason})
		return
	}
	spec.StopRequested = stopCh
	engineCtx, cancelEngine := context.WithCancel(ctx)
	defer cancelEngine()
	stopRenewal := w.startModelLeaseRenewal(ctx, claim.ID, claim.Attempt, cancelEngine, requestStop)
	leaseLost := false
	settle := func(reason string, ready bool, edition *editorial.Edition) {
		if leaseLost || ctx.Err() != nil {
			return
		}
		if ready {
			settlement, err := w.commitEditorialReady(claim.ID, claim.Attempt, *edition)
			if err != nil {
				w.logger.Printf("editorial state unavailable")
				_ = w.postEditorialSettlement(ctx, claim.ID, editorial.Settlement{Attempt: claim.Attempt, Status: "held", Reason: "uncertain"})
				return
			}
			if err := w.postEditorialSettlement(ctx, claim.ID, settlement); err != nil && ctx.Err() == nil {
				w.logger.Printf("editorial settlement failed")
			}
			return
		}
		if err := w.postEditorialSettlement(ctx, claim.ID, editorial.Settlement{Attempt: claim.Attempt, Status: "held", Reason: reason}); err != nil && ctx.Err() == nil {
			w.logger.Printf("editorial settlement failed")
		}
	}
	if !claim.Resume {
		if err := chronicler.CheckInput(spec); err != nil {
			leaseLost = stopRenewal()
			if leaseLost || ctx.Err() != nil {
				return
			}
			if stopRequested.Load() {
				w.logger.Printf("editorial stop without checkpoint")
				settle("uncertain", false, nil)
				return
			}
			w.logger.Printf("editorial source rejected")
			settle("source_rejected", false, nil)
			return
		}
	}
	var result chronicler.Result
	var genErr error
	if claim.Resume {
		result, genErr = chronicler.Resume(engineCtx, spec)
	} else {
		result, genErr = chronicler.Generate(engineCtx, spec)
	}
	leaseLost = stopRenewal()
	if leaseLost || ctx.Err() != nil {
		return
	}
	stopped := errors.Is(genErr, chronicler.ErrRunStopped)
	if !stopped && !stopRequested.Load() {
		valid, stop := w.renewModelEditorialLeaseState(ctx, claim.ID, claim.Attempt)
		if !valid {
			w.logger.Printf("editorial lease unavailable")
			return
		}
		if stop {
			requestStop()
		}
	}
	stopped = stopped || genErr == nil && stopRequested.Load()
	wroteResult := false
	if editorialResultPresent(result) {
		if err := w.writeModelEditorialResultAttempt(claim.ID, claim.Attempt, result); err != nil {
			w.logger.Printf("editorial result state unavailable")
			settle("uncertain", false, nil)
			return
		}
		wroteResult = true
	}
	if stopped || result.Status == "stopped" {
		reason := "uncertain"
		if result.Status == "stopped" && !result.StopUncertain && result.ResumeAvailable &&
			wroteResult && errors.Is(genErr, chronicler.ErrRunStopped) {
			reason = "stopped"
		}
		w.logger.Printf("editorial %s", reason)
		settle(reason, false, nil)
		return
	}
	if genErr != nil {
		if result.StopUncertain || claim.Resume && errors.Is(genErr, chronicler.ErrResumeUnavailable) {
			w.logger.Printf("editorial uncertain")
			settle("uncertain", false, nil)
			return
		}
		w.logger.Printf("editorial generation rejected")
		settle("model_rejected", false, nil)
		return
	}
	edition, ok := projectModelEditorialEdition(claim.ID, result, claim.Input.Recording != nil)
	if !ok {
		w.logger.Printf("editorial result rejected")
		settle("model_rejected", false, nil)
		return
	}
	settle("", true, &edition)
}

func validModelEditorialEdition(edition *editorial.Edition) bool {
	if edition == nil || (len(edition.Documents) != 5 && len(edition.Documents) != 6) ||
		!editorial.ValidPreviewEdition(edition) {
		return false
	}
	data, err := json.Marshal(editorial.PreviewResult{Edition: edition})
	return err == nil && len(data) <= editorial.PreviewJSONBytes
}

func projectModelFinding(finding chronicler.ReviewFinding) editorial.ReviewFinding {
	return editorial.ReviewFinding{
		Severity:    finding.Severity,
		Code:        editorial.FindingCode(finding.Code),
		Description: finding.Description,
		Verified:    finding.Verified,
		Citations:   []editorial.Citation{},
	}
}

func projectModelReview(doc chronicler.Document) (editorial.Review, bool) {
	if len(doc.Review) == 0 {
		return editorial.Review{}, false
	}
	var source chronicler.Review
	if err := strictEditorialJSON(doc.Review, &source); err != nil {
		return editorial.Review{}, false
	}
	review := editorial.Review{Verdict: source.Verdict}
	if source.Findings != nil {
		review.Findings = make([]editorial.ReviewFinding, len(source.Findings))
		for i, finding := range source.Findings {
			review.Findings[i] = projectModelFinding(finding)
		}
	}
	return review, true
}

func boundPreviewEvidenceText(text string, limit int) (string, bool) {
	if len(text) <= limit {
		return text, false
	}
	text = text[:limit]
	for !utf8.ValidString(text) {
		text = text[:len(text)-1]
	}
	return strings.TrimRight(text, " "), true
}

func projectModelEvidence(raw json.RawMessage) (*editorial.PreviewEvidence, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, true
	}
	if len(raw) > editorial.PreviewJSONBytes {
		return nil, false
	}
	var windows []chronicler.Evidence
	if err := strictEditorialJSON(raw, &windows); err != nil {
		return nil, false
	}
	if len(windows) == 0 {
		return nil, true
	}
	summary := &editorial.PreviewEvidence{Facts: []editorial.PreviewEvidenceFact{}}
	for _, window := range windows {
		if window.Facts == nil || window.Coverage == nil {
			return nil, false
		}
		for _, row := range window.Coverage {
			if row.Cue <= 0 || row.Cue > editorial.MaxPreviewEvidenceCueID {
				return nil, false
			}
			switch row.Status {
			case "evidence":
				summary.Coverage.Evidence++
			case "no_event":
				summary.Coverage.NoEvent++
			case "recap":
				summary.Coverage.Recap++
			default:
				return nil, false
			}
			summary.Coverage.Total++
			if summary.Coverage.Total > editorial.MaxPreviewEvidenceCoverage {
				return nil, false
			}
		}
		for _, fact := range window.Facts {
			text := strings.Join(strings.Fields(fact.Fact), " ")
			if text == "" || strings.IndexFunc(text, func(r rune) bool { return r < 0x20 || (r >= 0x7f && r <= 0x9f) }) >= 0 ||
				len(fact.Citations) == 0 {
				return nil, false
			}
			cues := make([]int, 0, len(fact.Citations))
			seen := make(map[int]bool, len(fact.Citations))
			truncated := false
			for _, citation := range fact.Citations {
				if citation.Cue <= 0 || citation.Cue > editorial.MaxPreviewEvidenceCueID {
					return nil, false
				}
				if seen[citation.Cue] {
					continue
				}
				seen[citation.Cue] = true
				if len(cues) >= editorial.MaxPreviewEvidenceCues {
					truncated = true
					continue
				}
				cues = append(cues, citation.Cue)
			}
			if len(summary.Facts) >= editorial.MaxPreviewEvidenceFacts {
				summary.Omitted++
				if summary.Omitted > editorial.MaxPreviewEvidenceOmitted {
					return nil, false
				}
				summary.Truncated = true
				continue
			}
			text, textTruncated := boundPreviewEvidenceText(text, editorial.MaxPreviewEvidenceTextBytes)
			if text == "" {
				return nil, false
			}
			if textTruncated || truncated {
				summary.Truncated = true
			}
			summary.Facts = append(summary.Facts, editorial.PreviewEvidenceFact{Text: text, Cues: cues})
		}
	}
	if !editorial.ValidPreviewEvidence(summary) {
		return nil, false
	}
	return summary, true
}

func projectModelEditorialEdition(runID string, result chronicler.Result, includeEvidence bool) (editorial.Edition, bool) {
	if result.RunID != runID || result.ModelRevision == "" ||
		(len(result.Documents) != 5 && len(result.Documents) != 6) ||
		(result.Status != "review" && result.Status != "held") {
		return editorial.Edition{}, false
	}
	documents := make([]editorial.PreviewDocument, 0, 6)
	for _, doc := range result.Documents {
		review, ok := projectModelReview(doc)
		if !ok {
			return editorial.Edition{}, false
		}
		documents = append(documents, editorial.PreviewDocument{
			Kind: doc.Kind, Draft: doc.Text, State: doc.State, Revision: doc.Revision, Review: review,
		})
	}
	edition := editorial.Edition{Documents: documents}
	if !validModelEditorialEdition(&edition) {
		return editorial.Edition{}, false
	}
	if includeEvidence {
		evidence, ok := projectModelEvidence(result.Evidence)
		if !ok {
			return editorial.Edition{}, false
		}
		if evidence != nil {
			candidate := edition
			candidate.Evidence = evidence
			if validModelEditorialEdition(&candidate) {
				edition = candidate
			}
		}
	}
	return edition, true
}
