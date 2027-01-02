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
	"strconv"
	"syscall"
	"unicode/utf8"

	"gm-ledger/internal/editorial"
)

const (
	editorialFlagEnv     = "LEDGER_SYNTHETIC_EDITORIAL"
	editorialStateDir    = "editorial-state"
	editorialFixtureName = "Private Recap Fixture.zip"
	editorialJournalMax  = 1 << 20
	editorialReserved    = "reserved"
	editorialReady       = "ready"
)

type editorialJournal struct {
	RunID      string                `json:"runId"`
	Attempt    int64                 `json:"attempt"`
	State      string                `json:"state"`
	Settlement *editorial.Settlement `json:"settlement,omitempty"`
	Edition    *editorial.Edition    `json:"edition,omitempty"`
}

func syntheticEditorialEnabled() (bool, error) {
	value := os.Getenv(editorialFlagEnv)
	if value == "" {
		return false, nil
	}
	if value != "1" {
		return false, fail("config", editorialFlagEnv+" must be 1 when set")
	}
	return true, nil
}

func validLowerHexID(value string) bool {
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

func editorialJournalPath(runID string) (string, bool) {
	if !validLowerHexID(runID) {
		return "", false
	}
	return path.Join(editorialStateDir, runID+".json"), true
}

func editorialAttemptJournalPath(runID string, attempt int64) (string, bool) {
	rel, ok := editorialJournalPath(runID)
	if !ok || attempt < 1 {
		return "", false
	}
	if attempt == 1 {
		return rel, true
	}
	return path.Join(editorialStateDir, runID+"-"+strconv.FormatInt(attempt, 10)+".json"), true
}

func requirePrivateEditorialFile(info os.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errors.New("editorial state entry must be a regular file")
	}
	if info.Mode().Perm() != 0o600 {
		return errors.New("editorial state file must be owner-only")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return errors.New("editorial state file must be owned by the current user")
	}
	return nil
}

func (w *worker) initEditorialState() error {
	info, err := w.root.Lstat(editorialStateDir)
	if errors.Is(err, os.ErrNotExist) {
		if err := w.root.Mkdir(editorialStateDir, 0o700); err != nil {
			return err
		}
		if dir, openErr := w.root.Open("."); openErr == nil {
			_ = dir.Sync()
			_ = dir.Close()
		}
		info, err = w.root.Lstat(editorialStateDir)
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("editorial state must be a directory, not a symlink")
	}
	if err := requireOwnerOnly(info, "editorial state"); err != nil {
		return err
	}
	dir, err := w.root.Open(editorialStateDir)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		entryInfo, err := w.root.Lstat(path.Join(editorialStateDir, entry.Name()))
		if err != nil {
			return err
		}
		if err := requirePrivateEditorialFile(entryInfo); err != nil {
			return err
		}
	}
	return nil
}

func syncEditorialStateDir(root *os.Root) error {
	dir, err := root.Open(editorialStateDir)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Sync()
}

func writeEditorialFile(file *os.File, data []byte) error {
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func (w *worker) createEditorialReservation(runID string, attempt int64) error {
	rel, ok := editorialAttemptJournalPath(runID, attempt)
	if !ok {
		return errors.New("invalid editorial reservation")
	}
	record := editorialJournal{RunID: runID, Attempt: attempt, State: editorialReserved}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	file, err := w.root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if err := writeEditorialFile(file, data); err != nil {
		_ = w.root.Remove(rel)
		return err
	}
	return syncEditorialStateDir(w.root)
}

func (w *worker) commitEditorialReady(runID string, attempt int64, edition editorial.Edition) (editorial.Settlement, error) {
	rel, ok := editorialJournalPath(runID)
	if !ok || attempt < 1 {
		return editorial.Settlement{}, errors.New("invalid editorial journal")
	}
	settlement := editorial.Settlement{Attempt: attempt, Status: "ready"}
	record := editorialJournal{
		RunID:      runID,
		Attempt:    attempt,
		State:      editorialReady,
		Settlement: &settlement,
		Edition:    &edition,
	}
	data, err := json.Marshal(record)
	if err != nil {
		return editorial.Settlement{}, err
	}
	if len(data) > editorialJournalMax {
		return editorial.Settlement{}, errors.New("editorial journal exceeds size limit")
	}
	tempID, err := newRequestID()
	if err != nil {
		return editorial.Settlement{}, err
	}
	tempRel := path.Join(editorialStateDir, ".tmp-"+tempID)
	file, err := w.root.OpenFile(tempRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return editorial.Settlement{}, err
	}
	if err := writeEditorialFile(file, data); err != nil {
		_ = w.root.Remove(tempRel)
		return editorial.Settlement{}, err
	}
	if err := w.root.Rename(tempRel, rel); err != nil {
		_ = w.root.Remove(tempRel)
		return editorial.Settlement{}, err
	}
	if err := syncEditorialStateDir(w.root); err != nil {
		return editorial.Settlement{}, err
	}
	return settlement, nil
}

func scanEditorialJSON(decoder *json.Decoder, depth int) error {
	if depth > 64 {
		return errors.New("invalid JSON")
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]bool)
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok || seen[key] {
				return errors.New("invalid JSON")
			}
			seen[key] = true
			if err := scanEditorialJSON(decoder, depth+1); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim('}') {
			return errors.New("invalid JSON")
		}
	case '[':
		for decoder.More() {
			if err := scanEditorialJSON(decoder, depth+1); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim(']') {
			return errors.New("invalid JSON")
		}
	default:
		return errors.New("invalid JSON")
	}
	return nil
}

func strictEditorialJSON(data []byte, target any) error {
	if !utf8.Valid(data) {
		return errors.New("invalid JSON")
	}
	if err := scanEditorialJSON(json.NewDecoder(bytes.NewReader(data)), 0); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return errors.New("invalid JSON")
	}
	return nil
}

func validEditorialEdition(edition *editorial.Edition) bool {
	if edition == nil {
		return false
	}
	return edition.Revision == 1 &&
		len(edition.Draft) <= editorial.MaxDraftBytes &&
		edition.Review.Verdict == "clean" &&
		edition.Review.Findings != nil &&
		len(edition.Review.Findings) == 0
}

func validEditorialStoredEdition(edition *editorial.Edition) bool {
	if edition == nil {
		return false
	}
	if len(edition.Documents) == 0 {
		return validEditorialEdition(edition)
	}
	return editorial.ValidPreviewEdition(edition)
}

func validateEditorialJournal(record *editorialJournal, runID string) error {
	if record.RunID != runID || record.Attempt < 1 {
		return errors.New("invalid editorial journal")
	}
	switch record.State {
	case editorialReserved:
		if record.Settlement != nil || record.Edition != nil {
			return errors.New("invalid editorial journal")
		}
	case editorialReady:
		if record.Settlement == nil || record.Edition == nil ||
			record.Settlement.Attempt != record.Attempt ||
			record.Settlement.Status != "ready" ||
			record.Settlement.Reason != "" ||
			!validEditorialStoredEdition(record.Edition) {
			return errors.New("invalid editorial journal")
		}
	default:
		return errors.New("invalid editorial journal")
	}
	return nil
}

func (w *worker) readEditorialJournal(runID string) (*editorialJournal, error) {
	rel, ok := editorialJournalPath(runID)
	if !ok {
		return nil, errors.New("invalid run id")
	}
	info, err := w.root.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if err := requirePrivateEditorialFile(info); err != nil {
		return nil, err
	}
	file, err := w.root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if err := requirePrivateEditorialFile(opened); err != nil {
		return nil, err
	}
	if !os.SameFile(info, opened) || opened.Size() > editorialJournalMax {
		return nil, errors.New("invalid editorial journal")
	}
	data, err := io.ReadAll(io.LimitReader(file, editorialJournalMax+1))
	if err != nil || len(data) > editorialJournalMax {
		return nil, errors.New("invalid editorial journal")
	}
	var record editorialJournal
	if err := strictEditorialJSON(data, &record); err != nil {
		return nil, err
	}
	if err := validateEditorialJournal(&record, runID); err != nil {
		return nil, err
	}
	return &record, nil
}

func (w *worker) loadEditorialEdition(runID string) (*editorial.Edition, error) {
	record, err := w.readEditorialJournal(runID)
	if err != nil {
		return nil, err
	}
	if record.State != editorialReady || record.Edition == nil || !validEditorialStoredEdition(record.Edition) {
		return nil, errors.New("editorial edition unavailable")
	}
	return record.Edition, nil
}

func (w *worker) readEditorialSource() ([]byte, error) {
	return w.readEditorialSourceForLabel(w.label)
}

func (w *worker) readEditorialSourceForLabel(label string) ([]byte, error) {
	if !validLabel(label) {
		return nil, errors.New("invalid folder label")
	}
	if err := validateFolder(w.root, label); err != nil {
		return nil, err
	}
	rel := path.Join("source", label, editorialFixtureName)
	info, err := w.root.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, errors.New("source must be a regular file")
	}
	file, err := w.root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if opened.Mode()&os.ModeSymlink != 0 || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, errors.New("source must be a regular file")
	}
	if opened.Size() > editorial.MaxArchiveBytes {
		return nil, errors.New("source exceeds size limit")
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(editorial.MaxArchiveBytes)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > editorial.MaxArchiveBytes {
		return nil, errors.New("source exceeds size limit")
	}
	return data, nil
}

func (w *worker) claimEditorialPreview(ctx context.Context) (*editorial.PreviewClaim, error) {
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	status, body, err := w.doOnce(requestCtx, http.MethodPost, "/api/worker/v1/editorial/preview/claim", nil)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNoContent {
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, errors.New("preview claim failed")
	}
	var claim editorial.PreviewClaim
	if err := strictEditorialJSON(body, &claim); err != nil {
		return nil, err
	}
	if !validLowerHexID(claim.ID) || !validLowerHexID(claim.RunID) {
		return nil, errors.New("invalid preview claim")
	}
	return &claim, nil
}

func (w *worker) claimEditorialJob(ctx context.Context) (*editorial.Claim, error) {
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	status, body, err := w.doOnce(requestCtx, http.MethodPost, "/api/worker/v1/editorial/claim", nil)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNoContent {
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, errors.New("editorial claim failed")
	}
	var claim editorial.Claim
	if err := strictEditorialJSON(body, &claim); err != nil {
		return nil, err
	}
	if !validLowerHexID(claim.ID) || claim.Attempt < 1 {
		return nil, errors.New("invalid editorial claim")
	}
	return &claim, nil
}

func (w *worker) postEditorialSettlement(ctx context.Context, runID string, settlement editorial.Settlement) error {
	if !validLowerHexID(runID) || settlement.Attempt < 1 {
		return errors.New("invalid editorial settlement")
	}
	payload, err := json.Marshal(settlement)
	if err != nil {
		return err
	}
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	status, _, err := w.do(requestCtx, http.MethodPost, "/api/worker/v1/editorial/"+runID+"/settle", payload)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent {
		return errors.New("editorial settlement rejected")
	}
	return nil
}

func (w *worker) processEditorialPreview(ctx context.Context, claim *editorial.PreviewClaim) {
	if claim == nil || !validLowerHexID(claim.ID) || !validLowerHexID(claim.RunID) {
		w.logger.Printf("editorial preview rejected")
		return
	}
	var result editorial.PreviewResult
	if edition, err := w.loadEditorialEdition(claim.RunID); err == nil {
		result.Edition = edition
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return
	}
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	status, _, err := w.do(requestCtx, http.MethodPost, "/api/worker/v1/editorial/preview/"+claim.ID, payload)
	if err != nil {
		if ctx.Err() == nil {
			w.logger.Printf("editorial preview result failed")
		}
		return
	}
	if status != http.StatusNoContent {
		w.logger.Printf("editorial preview result rejected")
	}
}

func (w *worker) processEditorialClaim(ctx context.Context, claim *editorial.Claim) {
	if claim == nil || !validLowerHexID(claim.ID) || claim.Attempt < 1 {
		w.logger.Printf("editorial claim rejected")
		return
	}
	if err := w.createEditorialReservation(claim.ID, claim.Attempt); err != nil {
		if errors.Is(err, os.ErrExist) {
			record, readErr := w.readEditorialJournal(claim.ID)
			if readErr == nil && record.State == editorialReady && record.Attempt == claim.Attempt &&
				record.Settlement != nil && record.Settlement.Attempt == claim.Attempt &&
				record.Settlement.Status == "ready" && record.Settlement.Reason == "" &&
				record.Edition != nil && validEditorialEdition(record.Edition) {
				if err := w.postEditorialSettlement(ctx, claim.ID, *record.Settlement); err != nil {
					w.logger.Printf("editorial replay settlement failed")
				}
				return
			}
			w.logger.Printf("editorial replay rejected")
			_ = w.postEditorialSettlement(ctx, claim.ID, editorial.Settlement{Attempt: claim.Attempt, Status: "held", Reason: "uncertain"})
			return
		}
		w.logger.Printf("editorial reservation failed")
		_ = w.postEditorialSettlement(ctx, claim.ID, editorial.Settlement{Attempt: claim.Attempt, Status: "held", Reason: "state_unavailable"})
		return
	}
	folder, ok := w.claimedFolder(claim.Input.FolderID, "")
	if !ok {
		w.logger.Printf("editorial source rejected")
		_ = w.postEditorialSettlement(ctx, claim.ID, editorial.Settlement{Attempt: claim.Attempt, Status: "held", Reason: "source_rejected"})
		return
	}
	data, err := w.readEditorialSourceForLabel(folder.label)
	if err != nil {
		w.logger.Printf("editorial source rejected")
		_ = w.postEditorialSettlement(ctx, claim.ID, editorial.Settlement{Attempt: claim.Attempt, Status: "held", Reason: "source_rejected"})
		return
	}
	edition, err := editorial.Run(data, claim.Input)
	if err != nil {
		w.logger.Printf("editorial source rejected")
		_ = w.postEditorialSettlement(ctx, claim.ID, editorial.Settlement{Attempt: claim.Attempt, Status: "held", Reason: "source_rejected"})
		return
	}
	settlement, err := w.commitEditorialReady(claim.ID, claim.Attempt, edition)
	if err != nil {
		w.logger.Printf("editorial state save failed")
		_ = w.postEditorialSettlement(ctx, claim.ID, editorial.Settlement{Attempt: claim.Attempt, Status: "held", Reason: "uncertain"})
		return
	}
	if err := w.postEditorialSettlement(ctx, claim.ID, settlement); err != nil {
		w.logger.Printf("editorial settlement failed")
	}
}

func (w *worker) pollEditorialPreview(ctx context.Context) {
	preview, err := w.claimEditorialPreview(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.logger.Printf("editorial preview claim failed")
		}
	} else if preview != nil {
		w.processEditorialPreview(ctx, preview)
	}
}

func (w *worker) pollEditorial(ctx context.Context) {
	w.pollEditorialPreview(ctx)
	claim, err := w.claimEditorialJob(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.logger.Printf("editorial claim failed")
		}
	} else if claim != nil {
		w.processEditorialClaim(ctx, claim)
	}
}
