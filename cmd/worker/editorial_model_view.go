// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/pelletier/go-toml/v2"

	"gm-ledger/internal/chronicler"
	"gm-ledger/internal/editorial"
)

const (
	editorialModelViewClaimPath   = "/api/worker/v1/editorial/model-view/claim"
	editorialModelViewPath        = "/api/worker/v1/editorial/model-view/"
	editorialModelViewDefaultTemp = 0.8
	editorialModelSettingsFlagEnv = "LEDGER_EDITORIAL_MODEL_SETTINGS"
)

var editorialModelSettingsMu sync.Mutex

type editorialModelViewSource struct {
	rootPath      string
	modelsPath    string
	endpoint      string
	credentialEnv string
}

func editorialModelViewSourceFor(w *worker, managed *managedEditorialSetup, model *editorialModelSetup) (editorialModelViewSource, bool) {
	if managed != nil {
		rootPath := managedRootPath(w, managed)
		if rootPath == "" || managed.ModelsPath == "" || managed.ModelEndpoint == "" || managed.CredentialEnv == "" {
			return editorialModelViewSource{}, false
		}
		return editorialModelViewSource{
			rootPath: rootPath, modelsPath: managed.ModelsPath,
			endpoint: managed.ModelEndpoint, credentialEnv: managed.CredentialEnv,
		}, true
	}
	if model != nil {
		rootPath := w.sandboxRoot()
		if rootPath == "" || model.ModelsPath == "" || model.ModelEndpoint == "" || model.CredentialEnv == "" {
			return editorialModelViewSource{}, false
		}
		return editorialModelViewSource{
			rootPath: rootPath, modelsPath: model.ModelsPath,
			endpoint: model.ModelEndpoint, credentialEnv: model.CredentialEnv,
		}, true
	}
	return editorialModelViewSource{}, false
}

func editorialModelSettingsEnabled() bool {
	return os.Getenv(editorialModelSettingsFlagEnv) == "1"
}

func effectiveModelViewRole(base chronicler.RoleBinding, override *chronicler.RouteOverride) editorial.ModelViewRole {
	role := editorial.ModelViewRole{Model: base.Model, ReasoningEffort: base.ReasoningEffort}
	if override != nil {
		if override.Model != nil {
			role.Model = *override.Model
		}
		if override.ReasoningEffort != nil {
			role.ReasoningEffort = *override.ReasoningEffort
		}
	}
	return role
}

func decodeEditorialModelViewRoleConfig(data []byte) (*chronicler.RoleConfig, error) {
	var roleConfig chronicler.RoleConfig
	decoder := toml.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&roleConfig); err != nil {
		return nil, errors.New("model configuration unavailable")
	}
	return &roleConfig, nil
}

func setEditorialModelViewEffort(base *chronicler.RoleBinding, override *chronicler.RouteOverride, effort string) {
	if override != nil && override.ReasoningEffort != nil {
		*override.ReasoningEffort = effort
		return
	}
	base.ReasoningEffort = effort
}

func modelViewOverrideModelCompatible(override *chronicler.RouteOverride, model string) bool {
	return override == nil || override.Model == nil || *override.Model == model
}

func modelViewWritingOverridesCompatible(roleConfig *chronicler.RoleConfig, model string) bool {
	if !modelViewOverrideModelCompatible(roleConfig.Writer, model) ||
		!modelViewOverrideModelCompatible(roleConfig.Verifier, model) {
		return false
	}
	for _, doc := range roleConfig.Documents {
		if !modelViewOverrideModelCompatible(doc.Writer, model) {
			return false
		}
		for _, step := range doc.WriterEscalation {
			if !modelViewOverrideModelCompatible(&step.Route, model) {
				return false
			}
		}
	}
	return true
}

func modelViewAnalysisOverridesCompatible(roleConfig *chronicler.RoleConfig, model string) bool {
	if !modelViewOverrideModelCompatible(roleConfig.Reviewer, model) ||
		!modelViewOverrideModelCompatible(roleConfig.Evidence, model) {
		return false
	}
	for _, doc := range roleConfig.Documents {
		if !modelViewOverrideModelCompatible(doc.Reviewer, model) {
			return false
		}
	}
	return true
}

func editorialModelViewRevision(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func buildEditorialModelView(source editorialModelViewSource) (editorial.ModelView, error) {
	if source.rootPath == "" || source.modelsPath == "" || source.endpoint == "" || source.credentialEnv == "" {
		return editorial.ModelView{}, errors.New("model view unavailable")
	}
	if err := editorialInputFile(source.rootPath, source.modelsPath, editorialModelsLimit); err != nil {
		return editorial.ModelView{}, err
	}
	policy := chronicler.ModelPolicy{Endpoint: source.endpoint, CredentialEnv: source.credentialEnv}
	if err := policy.Validate(chronicler.Spec{
		ModelsPath: source.modelsPath, ModelEndpoint: source.endpoint, CredentialEnv: source.credentialEnv,
	}); err != nil {
		return editorial.ModelView{}, err
	}
	data, err := os.ReadFile(source.modelsPath)
	if err != nil || len(data) == 0 || int64(len(data)) > editorialModelsLimit {
		return editorial.ModelView{}, errors.New("model configuration unavailable")
	}
	roleConfig, err := decodeEditorialModelViewRoleConfig(data)
	if err != nil {
		return editorial.ModelView{}, err
	}
	temperature := editorialModelViewDefaultTemp
	creativeEffort := ""
	if roleConfig.CreativeDrafting != nil {
		creativeEffort = roleConfig.CreativeDrafting.ReasoningEffort
		if roleConfig.CreativeDrafting.Temperature != nil {
			temperature = *roleConfig.CreativeDrafting.Temperature
		}
	}
	view := editorial.ModelView{
		Revision:       editorialModelViewRevision(data),
		Writing:        effectiveModelViewRole(roleConfig.Models.Writing, roleConfig.Writer),
		AnalysisReview: effectiveModelViewRole(roleConfig.Models.AnalysisReview, roleConfig.Reviewer),
		CreativeDrafting: editorial.ModelViewCreativeDrafting{
			ReasoningEffort: creativeEffort,
			Temperature:     &temperature,
		},
	}
	if !editorial.ValidModelView(&view) {
		return editorial.ModelView{}, errors.New("model view invalid")
	}
	return view, nil
}

func editorialModelViewRel(rootPath, abs string) (string, error) {
	if rootPath == "" || !filepath.IsAbs(rootPath) || filepath.Clean(rootPath) != rootPath ||
		abs == "" || !filepath.IsAbs(abs) || filepath.Clean(abs) != abs || strings.ContainsRune(abs, 0) {
		return "", errors.New("path invalid")
	}
	rel, err := filepath.Rel(rootPath, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) ||
		!filepath.IsLocal(rel) {
		return "", errors.New("path outside sandbox")
	}
	return rel, nil
}

func readEditorialModelViewFile(w *worker, rootPath, abs string) ([]byte, error) {
	if w == nil || w.root == nil {
		return nil, errors.New("model configuration unavailable")
	}
	rel, err := editorialModelViewRel(rootPath, abs)
	if err != nil {
		return nil, errors.New("model configuration unavailable")
	}
	info, err := w.root.Lstat(rel)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() ||
		!editorialOwner(info) || info.Mode().Perm()&0o077 != 0 || !managedSingleLink(info) ||
		info.Size() < 1 || info.Size() > editorialModelsLimit {
		return nil, errors.New("model configuration unavailable")
	}
	file, err := w.root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("model configuration unavailable")
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) ||
		!editorialOwner(opened) || opened.Mode().Perm()&0o077 != 0 || !managedSingleLink(opened) ||
		opened.Size() != info.Size() || opened.Size() < 1 || opened.Size() > editorialModelsLimit {
		return nil, errors.New("model configuration unavailable")
	}
	data, err := io.ReadAll(io.LimitReader(file, editorialModelsLimit+1))
	if err != nil || len(data) == 0 || int64(len(data)) > editorialModelsLimit || int64(len(data)) != info.Size() {
		return nil, errors.New("model configuration unavailable")
	}
	return data, nil
}

func validateEditorialModelSettingsTarget(w *worker, managed *managedEditorialSetup, source editorialModelViewSource) (string, string, os.FileInfo, error) {
	if w == nil || w.root == nil || managed == nil || source.rootPath == "" || source.modelsPath == "" ||
		(managed.RootPath != "" && managed.RootPath != source.rootPath) {
		return "", "", nil, errors.New("model settings unavailable")
	}
	rel, err := editorialModelViewRel(source.rootPath, source.modelsPath)
	if err != nil {
		return "", "", nil, errors.New("model settings unavailable")
	}
	rootInfo, err := os.Lstat(source.rootPath)
	if err != nil || rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() ||
		!editorialOwner(rootInfo) || rootInfo.Mode().Perm()&0o077 != 0 {
		return "", "", nil, errors.New("model settings unavailable")
	}
	resolved, err := filepath.EvalSymlinks(source.rootPath)
	if err != nil || resolved != source.rootPath {
		return "", "", nil, errors.New("model settings unavailable")
	}
	dirAbs := filepath.Dir(source.modelsPath)
	if dirAbs != source.rootPath {
		if err := editorialPrivateDir(source.rootPath, dirAbs, true); err != nil {
			return "", "", nil, errors.New("model settings unavailable")
		}
	}
	dirInfo, err := os.Lstat(dirAbs)
	if err != nil || dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() ||
		!editorialOwner(dirInfo) || dirInfo.Mode().Perm()&0o077 != 0 {
		return "", "", nil, errors.New("model settings unavailable")
	}
	if err := checkEditorialChain(source.rootPath, source.modelsPath, true); err != nil {
		return "", "", nil, errors.New("model settings unavailable")
	}
	fileInfo, err := w.root.Lstat(rel)
	if err != nil || fileInfo.Mode()&os.ModeSymlink != 0 || !fileInfo.Mode().IsRegular() ||
		!editorialOwner(fileInfo) || fileInfo.Mode().Perm()&0o077 != 0 || !managedSingleLink(fileInfo) ||
		fileInfo.Size() < 1 || fileInfo.Size() > editorialModelsLimit {
		return "", "", nil, errors.New("model settings unavailable")
	}
	spool := managed.SpoolDir
	if spool == "" {
		spool = filepath.Join(source.rootPath, managedSpoolDir)
	}
	protected := []string{
		managed.VaultDir,
		filepath.Join(source.rootPath, "source"),
		filepath.Join(source.rootPath, editorialStateDir),
		filepath.Join(source.rootPath, modelStateDir),
		spool,
		filepath.Join(source.rootPath, modelEditorialConfigName),
		filepath.Join(source.rootPath, managedEditorialConfigName),
		filepath.Join(source.rootPath, markerName),
	}
	for _, binding := range managed.bindings {
		if binding.InboxDir != "" {
			protected = append(protected, binding.InboxDir)
		}
	}
	for _, path := range protected {
		if path == "" || editorialPathsOverlap(source.modelsPath, path) {
			return "", "", nil, errors.New("model settings unavailable")
		}
	}
	return filepath.Dir(rel), dirAbs, dirInfo, nil
}

func editorialModelSettingsEditable(w *worker, managed *managedEditorialSetup, source editorialModelViewSource) bool {
	if !editorialModelSettingsEnabled() || managed == nil {
		return false
	}
	_, _, _, err := validateEditorialModelSettingsTarget(w, managed, source)
	return err == nil
}

func openEditorialModelSettingsDir(w *worker, dirRel string, dirInfo os.FileInfo) (*os.Root, bool, error) {
	var dir *os.Root
	var closeDir bool
	if dirRel == "." {
		dir = w.root
	} else {
		var err error
		dir, err = w.root.OpenRoot(dirRel)
		if err != nil {
			return nil, false, err
		}
		closeDir = true
	}
	opened, err := dir.Stat(".")
	if err != nil || !opened.IsDir() || !editorialOwner(opened) || opened.Mode().Perm()&0o077 != 0 ||
		!os.SameFile(dirInfo, opened) {
		if closeDir {
			_ = dir.Close()
		}
		return nil, false, errors.New("model settings unavailable")
	}
	return dir, closeDir, nil
}

func (w *worker) editorialModelViewFor(managed *managedEditorialSetup, model *editorialModelSetup) (editorial.ModelView, error) {
	source, ok := editorialModelViewSourceFor(w, managed, model)
	if !ok {
		return editorial.ModelView{}, errors.New("model view unavailable")
	}
	view, err := buildEditorialModelView(source)
	if err != nil {
		return editorial.ModelView{}, err
	}
	if editorialModelSettingsEditable(w, managed, source) {
		editable := true
		view.Editable = &editable
	}
	return view, nil
}

func (w *worker) updateEditorialModelSettings(managed *managedEditorialSetup, change *editorial.ModelViewChange) (*editorial.ModelView, string) {
	if managed == nil || !editorialModelSettingsEnabled() || !editorial.ValidModelViewChange(change) {
		return nil, editorial.ModelViewStatusUnavailable
	}
	editorialModelSettingsMu.Lock()
	defer editorialModelSettingsMu.Unlock()

	source, ok := editorialModelViewSourceFor(w, managed, nil)
	if !ok || source.rootPath == "" || source.modelsPath == "" {
		return nil, editorial.ModelViewStatusUnavailable
	}
	dirRel, dirAbs, dirInfo, err := validateEditorialModelSettingsTarget(w, managed, source)
	if err != nil {
		return nil, editorial.ModelViewStatusUnavailable
	}
	current, err := readEditorialModelViewFile(w, source.rootPath, source.modelsPath)
	if err != nil {
		return nil, editorial.ModelViewStatusUnavailable
	}
	if editorialModelViewRevision(current) != change.Revision {
		return nil, editorial.ModelViewStatusConflict
	}
	roleConfig, err := decodeEditorialModelViewRoleConfig(current)
	if err != nil {
		return nil, editorial.ModelViewStatusUnavailable
	}
	currentWriting := effectiveModelViewRole(roleConfig.Models.Writing, roleConfig.Writer)
	currentAnalysis := effectiveModelViewRole(roleConfig.Models.AnalysisReview, roleConfig.Reviewer)
	writingModel := currentWriting.Model
	analysisModel := currentAnalysis.Model
	writingModelChanged := change.WritingModel != "" && change.WritingModel != writingModel
	analysisModelChanged := change.AnalysisReviewModel != "" && change.AnalysisReviewModel != analysisModel
	creativeEffort := ""
	if roleConfig.CreativeDrafting != nil {
		creativeEffort = roleConfig.CreativeDrafting.ReasoningEffort
	}
	if !writingModelChanged && !analysisModelChanged &&
		currentWriting.ReasoningEffort == change.WritingEffort &&
		currentAnalysis.ReasoningEffort == change.AnalysisReviewEffort &&
		creativeEffort == change.CreativeEffort {
		view, err := w.editorialModelViewFor(managed, nil)
		if err != nil {
			return nil, editorial.ModelViewStatusUnavailable
		}
		return &view, ""
	}
	if writingModelChanged {
		if !modelViewWritingOverridesCompatible(roleConfig, change.WritingModel) {
			return nil, editorial.ModelViewStatusUnavailable
		}
		roleConfig.Models.Writing.Model = change.WritingModel
		writingModel = change.WritingModel
	}
	if analysisModelChanged {
		if !modelViewAnalysisOverridesCompatible(roleConfig, change.AnalysisReviewModel) {
			return nil, editorial.ModelViewStatusUnavailable
		}
		roleConfig.Models.AnalysisReview.Model = change.AnalysisReviewModel
		analysisModel = change.AnalysisReviewModel
	}
	setEditorialModelViewEffort(&roleConfig.Models.Writing, roleConfig.Writer, change.WritingEffort)
	setEditorialModelViewEffort(&roleConfig.Models.AnalysisReview, roleConfig.Reviewer, change.AnalysisReviewEffort)
	if roleConfig.CreativeDrafting == nil {
		if change.CreativeEffort != "" {
			roleConfig.CreativeDrafting = &chronicler.CreativeDraftingConfig{ReasoningEffort: change.CreativeEffort}
		}
	} else {
		roleConfig.CreativeDrafting.ReasoningEffort = change.CreativeEffort
	}
	encoded, err := toml.Marshal(&roleConfig)
	if err != nil || len(encoded) == 0 || int64(len(encoded)) > editorialModelsLimit {
		return nil, editorial.ModelViewStatusUnavailable
	}
	if _, err := decodeEditorialModelViewRoleConfig(encoded); err != nil {
		return nil, editorial.ModelViewStatusUnavailable
	}
	if bytes.Equal(encoded, current) {
		view, err := w.editorialModelViewFor(managed, nil)
		if err != nil {
			return nil, editorial.ModelViewStatusUnavailable
		}
		return &view, ""
	}

	dir, closeDir, err := openEditorialModelSettingsDir(w, dirRel, dirInfo)
	if err != nil {
		return nil, editorial.ModelViewStatusUnavailable
	}
	if closeDir {
		defer func() { _ = dir.Close() }()
	}
	tempID, err := newRequestID()
	if err != nil {
		return nil, editorial.ModelViewStatusUnavailable
	}
	tempName := ".models-settings-" + tempID
	tempFile, err := dir.OpenFile(tempName, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, editorial.ModelViewStatusUnavailable
	}
	removeTemp := true
	defer func() {
		if removeTemp {
			_ = dir.Remove(tempName)
		}
	}()
	if _, err := tempFile.Write(encoded); err != nil {
		_ = tempFile.Close()
		return nil, editorial.ModelViewStatusUnavailable
	}
	if err := tempFile.Sync(); err != nil {
		_ = tempFile.Close()
		return nil, editorial.ModelViewStatusUnavailable
	}
	if err := tempFile.Close(); err != nil {
		return nil, editorial.ModelViewStatusUnavailable
	}
	tempInfo, err := dir.Lstat(tempName)
	if err != nil || tempInfo.Mode()&os.ModeSymlink != 0 || !tempInfo.Mode().IsRegular() ||
		!editorialOwner(tempInfo) || tempInfo.Mode().Perm()&0o077 != 0 || !managedSingleLink(tempInfo) ||
		tempInfo.Size() != int64(len(encoded)) {
		return nil, editorial.ModelViewStatusUnavailable
	}
	tempAbs := filepath.Join(dirAbs, tempName)
	policy := chronicler.ModelPolicy{Endpoint: source.endpoint, CredentialEnv: source.credentialEnv}
	if err := policy.Validate(chronicler.Spec{
		ModelsPath: tempAbs, ModelEndpoint: source.endpoint, CredentialEnv: source.credentialEnv,
	}); err != nil {
		return nil, editorial.ModelViewStatusUnavailable
	}
	recheck, err := readEditorialModelViewFile(w, source.rootPath, source.modelsPath)
	if err != nil {
		return nil, editorial.ModelViewStatusUnavailable
	}
	if editorialModelViewRevision(recheck) != change.Revision {
		return nil, editorial.ModelViewStatusConflict
	}
	if err := dir.Rename(tempName, filepath.Base(source.modelsPath)); err != nil {
		return nil, editorial.ModelViewStatusUnavailable
	}
	removeTemp = false
	if err := syncWorkerDir(w.root, dirRel); err != nil {
		return nil, editorial.ModelViewStatusUnavailable
	}
	view, err := w.editorialModelViewFor(managed, nil)
	if err != nil || view.Editable == nil || !*view.Editable || view.Revision == change.Revision {
		return nil, editorial.ModelViewStatusUnavailable
	}
	written, err := readEditorialModelViewFile(w, source.rootPath, source.modelsPath)
	if err != nil || editorialModelViewRevision(written) != view.Revision {
		return nil, editorial.ModelViewStatusUnavailable
	}
	writtenRole, err := decodeEditorialModelViewRoleConfig(written)
	if err != nil {
		return nil, editorial.ModelViewStatusUnavailable
	}
	writtenCreative := ""
	if writtenRole.CreativeDrafting != nil {
		writtenCreative = writtenRole.CreativeDrafting.ReasoningEffort
	}
	writtenWriting := effectiveModelViewRole(writtenRole.Models.Writing, writtenRole.Writer)
	writtenAnalysis := effectiveModelViewRole(writtenRole.Models.AnalysisReview, writtenRole.Reviewer)
	if writtenWriting.Model != writingModel || writtenWriting.ReasoningEffort != change.WritingEffort ||
		writtenAnalysis.Model != analysisModel || writtenAnalysis.ReasoningEffort != change.AnalysisReviewEffort ||
		writtenCreative != change.CreativeEffort {
		return nil, editorial.ModelViewStatusUnavailable
	}
	return &view, ""
}

func (w *worker) claimEditorialModelView(ctx context.Context) (*editorial.ModelViewClaim, error) {
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	status, body, err := w.doOnce(requestCtx, http.MethodPost, editorialModelViewClaimPath, nil)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNoContent {
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, errors.New("model view claim failed")
	}
	var claim editorial.ModelViewClaim
	if err := strictEditorialJSON(body, &claim); err != nil {
		return nil, err
	}
	if !validLowerHexID(claim.ID) {
		return nil, errors.New("invalid model view claim")
	}
	return &claim, nil
}

func (w *worker) processEditorialModelView(ctx context.Context, managed *managedEditorialSetup, model *editorialModelSetup, claim *editorial.ModelViewClaim) {
	if claim == nil || !validLowerHexID(claim.ID) {
		w.logger.Printf("editorial model view rejected")
		return
	}
	var result editorial.ModelViewResult
	if claim.Change != nil {
		view, status := w.updateEditorialModelSettings(managed, claim.Change)
		if view != nil && status == "" {
			result.View = view
		} else {
			if status == "" {
				status = editorial.ModelViewStatusUnavailable
			}
			result.Status = status
		}
	} else if view, err := w.editorialModelViewFor(managed, model); err != nil {
		w.logger.Printf("editorial model view rejected")
	} else {
		result.View = &view
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return
	}
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	status, _, err := w.doOnce(requestCtx, http.MethodPost, editorialModelViewPath+claim.ID, payload)
	if err != nil {
		if ctx.Err() == nil {
			w.logger.Printf("editorial model view result failed")
		}
		return
	}
	if status != http.StatusNoContent {
		w.logger.Printf("editorial model view result rejected")
	}
}

func (w *worker) pollEditorialModelView(ctx context.Context, managed *managedEditorialSetup, model *editorialModelSetup) {
	claim, err := w.claimEditorialModelView(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.logger.Printf("editorial model view claim failed")
		}
	} else if claim != nil {
		w.processEditorialModelView(ctx, managed, model, claim)
	}
}
