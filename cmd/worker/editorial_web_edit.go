// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"syscall"

	"gm-ledger/internal/chronicler"
	"gm-ledger/internal/editorial"
)

const (
	editorialWebEditClaimPath    = "/api/worker/v1/editorial/edits/claim"
	editorialWebEditPath         = "/api/worker/v1/editorial/edits/"
	editorialEditStatusClaimPath = "/api/worker/v1/editorial/edit-status/claim"
	editorialEditStatusPath      = "/api/worker/v1/editorial/edit-status/"
	editorialWebEditRecordMax    = 8 << 10
	editorialWebEditMaxRetained  = 64
	editorialWebEditPrefix       = "edit-"
	editorialWebEditSuffix       = ".json"
	editorialWebEditTempPrefix   = ".edit-tmp-"
)

type editorialWebEditRecord struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

var (
	errEditorialWebEditCapacity = errors.New("editorial edit record capacity reached")
	errEditorialWebEditMissing  = errors.New("editorial edit record missing")
)

func (w *worker) countEditorialWebEditRecords(runID string) (int, error) {
	dir, err := w.root.Open(path.Join(modelStateDir, runID))
	if err != nil {
		return 0, err
	}
	entries, err := dir.ReadDir(-1)
	_ = dir.Close()
	if err != nil {
		return 0, err
	}
	count := 0
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, editorialWebEditPrefix) || !strings.HasSuffix(name, editorialWebEditSuffix) {
			continue
		}
		id := strings.TrimSuffix(strings.TrimPrefix(name, editorialWebEditPrefix), editorialWebEditSuffix)
		if validLowerHexID(id) {
			count++
		}
	}
	return count, nil
}

func validEditorialWebEditStatus(status string) bool {
	return editorial.ValidEditOutcome(editorial.EditOutcome{Status: status})
}

func editorialWebEditRecordPath(runID, actionID string) (string, bool) {
	if !validLowerHexID(runID) || !validLowerHexID(actionID) {
		return "", false
	}
	return path.Join(modelStateDir, runID, editorialWebEditPrefix+actionID+editorialWebEditSuffix), true
}

func validEditorialWebEditClaim(claim *editorial.EditClaim, setup *managedEditorialSetup) bool {
	if claim == nil || setup == nil || !validLowerHexID(claim.ID) || !validLowerHexID(claim.RunID) {
		return false
	}
	action := editorial.EditAction{
		ID: claim.ID, Kind: claim.Kind, Revision: claim.Revision, Replacement: claim.Replacement,
	}
	if !editorial.ValidEditAction(action) {
		return false
	}
	in := claim.Input
	if in.Mode != "model" || in.Recording == nil || !editorial.ValidRecordingSelection(*in.Recording) ||
		!validEditorialModelLabel(in.CampaignID, 200) || !validEditorialModelLabel(in.SlotID, 200) ||
		!validEditorialModelLabel(in.Campaign, 200) {
		return false
	}
	binding, ok := setup.bindings[in.CampaignID]
	return ok && binding.CampaignID == in.CampaignID
}

func (w *worker) claimEditorialWebEdit(ctx context.Context, setup *managedEditorialSetup) (*editorial.EditClaim, error) {
	if setup == nil {
		return nil, errors.New("editorial setup invalid")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	status, body, err := w.doOnce(requestCtx, http.MethodPost, editorialWebEditClaimPath, nil)
	if err != nil || status == http.StatusNoContent {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, errors.New("editorial edit claim failed")
	}
	var claim editorial.EditClaim
	if err := strictEditorialJSON(body, &claim); err != nil || !validEditorialWebEditClaim(&claim, setup) {
		return nil, errors.New("editorial edit claim invalid")
	}
	return &claim, nil
}

func (w *worker) postEditorialWebEditOutcome(ctx context.Context, actionID, status string) error {
	if !validLowerHexID(actionID) || !validEditorialWebEditStatus(status) {
		return errors.New("invalid editorial edit outcome")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	payload, err := json.Marshal(editorial.EditOutcome{Status: status})
	if err != nil {
		return err
	}
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	code, _, err := w.do(requestCtx, http.MethodPost, editorialWebEditPath+url.PathEscape(actionID), payload)
	if err != nil {
		return err
	}
	if code != http.StatusNoContent {
		return errors.New("editorial edit outcome rejected")
	}
	return nil
}

// createEditorialWebEditReservation establishes the no-replay boundary before
// any provider dispatch. It returns existed=true when the action ID was already
// reserved, including across a worker restart.
func (w *worker) createEditorialWebEditReservation(runID, actionID string) (bool, error) {
	rel, ok := editorialWebEditRecordPath(runID, actionID)
	if !ok {
		return false, errors.New("invalid editorial edit")
	}
	info, err := w.root.Lstat(rel)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return false, errors.New("invalid editorial edit record")
		}
		return true, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	count, err := w.countEditorialWebEditRecords(runID)
	if err != nil {
		return false, err
	}
	if count >= editorialWebEditMaxRetained {
		return false, errEditorialWebEditCapacity
	}
	data, err := json.Marshal(editorialWebEditRecord{ID: actionID, Status: "uncertain"})
	if err != nil {
		return false, err
	}
	file, err := w.root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return true, nil
		}
		return false, err
	}
	if err := writeEditorialFile(file, data); err != nil {
		_ = w.root.Remove(rel)
		return false, err
	}
	if err := syncWorkerDir(w.root, path.Join(modelStateDir, runID)); err != nil {
		_ = w.root.Remove(rel)
		return false, err
	}
	return false, nil
}

func (w *worker) readEditorialWebEditStatusRecord(runID, actionID string) (string, error) {
	rel, ok := editorialWebEditRecordPath(runID, actionID)
	if !ok {
		return "", errors.New("invalid editorial edit record path")
	}
	info, err := w.root.Lstat(rel)
	if errors.Is(err, os.ErrNotExist) {
		return "", errEditorialWebEditMissing
	}
	if err != nil || requirePrivateEditorialFile(info) != nil {
		return "", errors.New("invalid editorial edit record")
	}
	file, err := w.root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", errors.New("invalid editorial edit record")
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || requirePrivateEditorialFile(opened) != nil || !os.SameFile(info, opened) ||
		opened.Size() > editorialWebEditRecordMax {
		return "", errors.New("invalid editorial edit record")
	}
	data, err := io.ReadAll(io.LimitReader(file, editorialWebEditRecordMax+1))
	if err != nil || len(data) > editorialWebEditRecordMax {
		return "", errors.New("invalid editorial edit record")
	}
	var record editorialWebEditRecord
	if err := strictEditorialJSON(data, &record); err != nil {
		return "", errors.New("invalid editorial edit record")
	}
	if record.ID != "" && record.ID != actionID {
		return "", errors.New("invalid editorial edit record")
	}
	if !validEditorialWebEditStatus(record.Status) {
		return "", errors.New("invalid editorial edit record")
	}
	return record.Status, nil
}

func (w *worker) readEditorialWebEditStatus(runID, actionID string) string {
	status, err := w.readEditorialWebEditStatusRecord(runID, actionID)
	if err != nil {
		return "uncertain"
	}
	return status
}

func (w *worker) updateEditorialWebEditStatus(runID, actionID, status string) error {
	if !validLowerHexID(runID) || !validLowerHexID(actionID) || !validEditorialWebEditStatus(status) {
		return errors.New("invalid editorial edit state")
	}
	rel, ok := editorialWebEditRecordPath(runID, actionID)
	if !ok {
		return errors.New("invalid editorial edit state")
	}
	data, err := json.Marshal(editorialWebEditRecord{ID: actionID, Status: status})
	if err != nil {
		return err
	}
	tempID, err := newRequestID()
	if err != nil {
		return err
	}
	tempRel := path.Join(modelStateDir, runID, editorialWebEditTempPrefix+tempID)
	file, err := w.root.OpenFile(tempRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if err := writeEditorialFile(file, data); err != nil {
		_ = w.root.Remove(tempRel)
		return err
	}
	if err := w.root.Rename(tempRel, rel); err != nil {
		_ = w.root.Remove(tempRel)
		return err
	}
	return syncWorkerDir(w.root, path.Join(modelStateDir, runID))
}

func (w *worker) pruneEditorialWebEditRecords(runID, keepID string) {
	dirRel := path.Join(modelStateDir, runID)
	dir, err := w.root.Open(dirRel)
	if err != nil {
		return
	}
	entries, err := dir.ReadDir(-1)
	_ = dir.Close()
	if err != nil {
		return
	}
	removed := false
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, editorialWebEditTempPrefix) {
			continue
		}
		if w.root.Remove(path.Join(dirRel, name)) == nil {
			removed = true
		}
	}
	if removed {
		_ = syncWorkerDir(w.root, dirRel)
	}
}

func editorialWebEditErrorStatus(err error) string {
	if err == nil {
		return "uncertain"
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "uncertain"
	}
	switch err.Error() {
	case "edit revision conflict", "unknown document kind", "document is not editable",
		"invalid replacement text", "replacement cannot be empty", "replacement is unchanged",
		"replacement exceeds document size limit", "replacement contains unsafe credential material",
		"edit requires a settled private run", "invalid review; prior revision retained",
		"independent review invalid; prior revision retained":
		return "rejected"
	case "private edit unavailable", "private source unavailable", "frozen evidence unavailable",
		"private run state unavailable":
		return "held"
	}
	return "uncertain"
}

func editorialWebEditTarget(action editorial.EditAction, result chronicler.Result) (chronicler.Document, bool) {
	for _, doc := range result.Documents {
		if doc.Kind == action.Kind {
			return doc, true
		}
	}
	return chronicler.Document{}, false
}

func classifyEditorialWebEditResult(runID string, action editorial.EditAction, result chronicler.Result, err error) (string, *editorial.Edition) {
	if err != nil {
		return editorialWebEditErrorStatus(err), nil
	}
	if result.RunID != runID {
		return "uncertain", nil
	}
	if result.Status != "review" && result.Status != "held" {
		return "uncertain", nil
	}
	doc, ok := editorialWebEditTarget(action, result)
	if !ok {
		return "uncertain", nil
	}
	if doc.State == "held" {
		return "held", nil
	}
	if result.Status == "held" && doc.Revision == action.Revision {
		return "held", nil
	}
	if doc.Revision != action.Revision+1 || doc.Text != action.Replacement {
		return "uncertain", nil
	}
	if doc.State != "accepted" && doc.State != "accepted with warnings" {
		return "uncertain", nil
	}
	edition, ok := projectModelEditorialEdition(runID, result, true)
	if !ok || !validModelEditorialEdition(&edition) {
		return "uncertain", nil
	}
	return "accepted", &edition
}

func (w *worker) completeEditorialWebEdit(ctx context.Context, runID, actionID, status string) {
	if err := w.updateEditorialWebEditStatus(runID, actionID, status); err != nil {
		w.logger.Printf("editorial edit state update failed")
		status = "uncertain"
	}
	w.pruneEditorialWebEditRecords(runID, actionID)
	if err := w.postEditorialWebEditOutcome(ctx, actionID, status); err != nil && (ctx == nil || ctx.Err() == nil) {
		w.logger.Printf("editorial edit outcome failed")
	}
}

func (w *worker) processEditorialWebEdit(ctx context.Context, setup *managedEditorialSetup, claim *editorial.EditClaim) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !validEditorialWebEditClaim(claim, setup) {
		w.logger.Printf("editorial edit rejected")
		if claim != nil && validLowerHexID(claim.ID) {
			_ = w.postEditorialWebEditOutcome(ctx, claim.ID, "rejected")
		}
		return
	}
	if binding, ok := setup.bindings[claim.Input.CampaignID]; !ok || !w.managedFolderMatches(binding, claim.Input) {
		w.logger.Printf("editorial edit rejected")
		_ = w.postEditorialWebEditOutcome(ctx, claim.ID, "rejected")
		return
	}
	if ctx.Err() != nil {
		return
	}
	if err := w.initModelState(); err != nil {
		w.logger.Printf("editorial edit state unavailable")
		_ = w.postEditorialWebEditOutcome(ctx, claim.ID, "held")
		return
	}
	stateDir, err := w.ensureModelRunState(claim.RunID)
	if err != nil {
		w.logger.Printf("editorial edit state unavailable")
		_ = w.postEditorialWebEditOutcome(ctx, claim.ID, "held")
		return
	}
	existed, err := w.createEditorialWebEditReservation(claim.RunID, claim.ID)
	if err != nil {
		if errors.Is(err, errEditorialWebEditCapacity) {
			w.logger.Printf("editorial edit rejected: record capacity reached")
			_ = w.postEditorialWebEditOutcome(ctx, claim.ID, "rejected")
			return
		}
		w.logger.Printf("editorial edit state unavailable")
		_ = w.postEditorialWebEditOutcome(ctx, claim.ID, "held")
		return
	}
	w.pruneEditorialWebEditRecords(claim.RunID, claim.ID)
	if existed {
		status := w.readEditorialWebEditStatus(claim.RunID, claim.ID)
		w.logger.Printf("editorial edit replay %s", status)
		if err := w.postEditorialWebEditOutcome(ctx, claim.ID, status); err != nil && ctx.Err() == nil {
			w.logger.Printf("editorial edit outcome failed")
		}
		return
	}
	modelClaim := &editorial.Claim{ID: claim.RunID, Attempt: 1, Resume: true, Input: claim.Input}
	modelSetup, err := w.prepareManagedEditorialClaim(ctx, setup, modelClaim)
	if err != nil {
		status := "held"
		if ctx.Err() != nil {
			status = "uncertain"
		}
		w.logger.Printf("editorial edit %s", status)
		w.completeEditorialWebEdit(ctx, claim.RunID, claim.ID, status)
		return
	}
	spec, err := buildModelEditorialSpec(w.sandboxRoot(), modelSetup, modelClaim, stateDir)
	if err != nil {
		status := "held"
		if ctx.Err() != nil {
			status = "uncertain"
		}
		w.logger.Printf("editorial edit %s", status)
		w.completeEditorialWebEdit(ctx, claim.RunID, claim.ID, status)
		return
	}
	prior, err := w.readEditorialJournal(claim.RunID)
	if err != nil || prior.State != editorialReady || prior.Settlement == nil ||
		prior.Settlement.Status != "ready" || prior.Settlement.Reason != "" ||
		prior.Edition == nil || !validModelEditorialEdition(prior.Edition) {
		w.logger.Printf("editorial edit preview unavailable")
		w.completeEditorialWebEdit(ctx, claim.RunID, claim.ID, "held")
		return
	}
	action := editorial.EditAction{
		ID: claim.ID, Kind: claim.Kind, Revision: claim.Revision, Replacement: claim.Replacement,
	}
	if priorDoc, ok := editorialWebEditEditionDocument(prior.Edition, action.Kind); !ok || priorDoc.Revision != action.Revision {
		w.logger.Printf("editorial edit preview revision conflict")
		w.completeEditorialWebEdit(ctx, claim.RunID, claim.ID, "rejected")
		return
	}
	result, editErr := chronicler.EditPrivateDraftForBrowser(ctx, spec, claim.Kind, claim.Revision, claim.Replacement)
	status, edition := classifyEditorialWebEditResult(claim.RunID, action, result, editErr)
	if status == "accepted" && edition != nil {
		priorDoc, priorOK := editorialWebEditEditionDocument(prior.Edition, action.Kind)
		newDoc, newOK := editorialWebEditEditionDocument(edition, action.Kind)
		if !priorOK || !newOK || priorDoc.Revision != action.Revision ||
			newDoc.Revision != action.Revision+1 || newDoc.Draft != action.Replacement {
			w.logger.Printf("editorial edit preview revision mismatch")
			status = "uncertain"
		} else if _, err := w.commitEditorialReady(claim.RunID, prior.Attempt, *edition); err != nil {
			_, _ = w.commitEditorialReady(claim.RunID, prior.Attempt, *prior.Edition)
			w.logger.Printf("editorial edit preview save failed")
			status = "uncertain"
		} else if err := w.updateEditorialWebEditStatus(claim.RunID, claim.ID, status); err != nil {
			_, _ = w.commitEditorialReady(claim.RunID, prior.Attempt, *prior.Edition)
			w.logger.Printf("editorial edit state update failed")
			status = "uncertain"
		} else {
			w.pruneEditorialWebEditRecords(claim.RunID, claim.ID)
			if err := w.postEditorialWebEditOutcome(ctx, claim.ID, status); err != nil && ctx.Err() == nil {
				w.logger.Printf("editorial edit outcome failed")
			}
			return
		}
	}
	w.completeEditorialWebEdit(ctx, claim.RunID, claim.ID, status)
}

func editorialWebEditEditionDocument(edition *editorial.Edition, kind string) (editorial.PreviewDocument, bool) {
	if edition == nil {
		return editorial.PreviewDocument{}, false
	}
	for _, doc := range edition.Documents {
		if doc.Kind == kind {
			return doc, true
		}
	}
	return editorial.PreviewDocument{}, false
}

func (w *worker) pollEditorialWebEdits(ctx context.Context, setup *managedEditorialSetup, claims chan<- *editorial.EditClaim) {
	for {
		if ctx.Err() != nil {
			return
		}
		claim, err := w.claimEditorialWebEdit(ctx, setup)
		if err != nil {
			if ctx.Err() == nil {
				w.logger.Printf("editorial edit claim failed")
			}
		} else if claim != nil {
			select {
			case claims <- claim:
			case <-ctx.Done():
				return
			}
		}
		if !sleepContext(ctx, pollPeriod) {
			return
		}
	}
}

func (w *worker) claimEditorialEditStatus(ctx context.Context) (*editorial.EditStatusClaim, error) {
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	status, body, err := w.doOnce(requestCtx, http.MethodPost, editorialEditStatusClaimPath, nil)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNoContent {
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, errors.New("edit status claim failed")
	}
	var claim editorial.EditStatusClaim
	if err := strictEditorialJSON(body, &claim); err != nil || !editorial.ValidEditStatusClaim(claim) {
		return nil, errors.New("invalid edit status claim")
	}
	return &claim, nil
}

func (w *worker) processEditorialEditStatus(ctx context.Context, claim *editorial.EditStatusClaim) {
	if claim == nil || !editorial.ValidEditStatusClaim(*claim) {
		w.logger.Printf("editorial edit status rejected")
		return
	}
	result := editorial.EditStatusResult{Status: "uncertain"}
	recordStatus, err := w.readEditorialWebEditStatusRecord(claim.RunID, claim.ActionID)
	if err == nil {
		result.Status = recordStatus
	} else if errors.Is(err, errEditorialWebEditMissing) {
		result.Status = editorial.EditStatusMissing
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return
	}
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	status, _, err := w.do(requestCtx, http.MethodPost, editorialEditStatusPath+claim.ID, payload)
	if err != nil {
		if ctx.Err() == nil {
			w.logger.Printf("editorial edit status result failed")
		}
		return
	}
	if status != http.StatusNoContent {
		w.logger.Printf("editorial edit status result rejected")
	}
}

func (w *worker) pollEditorialEditStatus(ctx context.Context) {
	claim, err := w.claimEditorialEditStatus(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.logger.Printf("editorial edit status claim failed")
		}
	} else if claim != nil {
		w.processEditorialEditStatus(ctx, claim)
	}
}
