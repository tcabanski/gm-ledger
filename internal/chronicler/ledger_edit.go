// SPDX-License-Identifier: GPL-3.0-or-later
// Bounded worker-local human edit of a settled private Ledger draft.

package chronicler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

// EditPrivateDraft replaces one settled private document with a new review
// revision. The replacement is independently reviewed with the run's pinned
// model revision and only becomes accepted through that review. It never
// writes the vault, creates release receipts, or approves the run.
func EditPrivateDraft(ctx context.Context, spec Spec, kind string, expectedRevision int, replacement string, browser ...bool) (Result, error) {
	return editPrivateDraft(ctx, spec, kind, expectedRevision, replacement, len(browser) > 0 && browser[0])
}

// EditPrivateDraftForBrowser keeps the prior current revision available when
// independent review is held or rejected, preserving only private findings.
func EditPrivateDraftForBrowser(ctx context.Context, spec Spec, kind string, expectedRevision int, replacement string) (Result, error) {
	return editPrivateDraft(ctx, spec, kind, expectedRevision, replacement, true)
}

func EditPrivateDraftBrowser(ctx context.Context, spec Spec, kind string, expectedRevision int, replacement string) (Result, error) {
	return EditPrivateDraftForBrowser(ctx, spec, kind, expectedRevision, replacement)
}

func editPrivateDraft(ctx context.Context, spec Spec, kind string, expectedRevision int, replacement string, browser bool) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := validateResumeSpec(spec); err != nil {
		return Result{}, errors.New("private edit unavailable")
	}
	app, err := openResumeApp(spec)
	if err != nil {
		return Result{}, errors.New("private edit unavailable")
	}
	app.runContext = ctx
	defer app.close()
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	run, body, err := loadEditRun(app, spec.RunID)
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, errors.New("private edit unavailable")
	}
	if err != nil {
		return Result{}, errors.New("private edit unavailable")
	}
	if err := validateResumeIdentity(app, run, spec); err != nil {
		return Result{}, errors.New("private edit unavailable")
	}
	if err := validateEditableRun(run); err != nil {
		return Result{}, err
	}
	if expectedRevision < 1 {
		return Result{}, errors.New("edit revision conflict")
	}
	d := findDoc(&run, kind)
	if d == nil {
		return Result{}, errors.New("unknown document kind")
	}
	if d.Revision != expectedRevision {
		return Result{}, errors.New("edit revision conflict")
	}
	if !editableDocument(*d) {
		return Result{}, errors.New("document is not editable")
	}
	if err := validateReplacement(replacement, *d); err != nil {
		return Result{}, err
	}
	m, err := app.pinnedModels(run)
	if err != nil {
		return Result{}, errors.New("private edit unavailable")
	}
	if int64(len(replacement)) > m.MaxResponseBytes {
		return Result{}, errors.New("replacement exceeds document size limit")
	}
	if !app.analysisSafe(m, replacement) {
		return Result{}, errors.New("replacement contains unsafe credential material")
	}

	cues, err := app.cues(run)
	if err != nil {
		return Result{}, errors.New("private source unavailable")
	}
	data, err := runData(run)
	if err != nil {
		return Result{}, errors.New("private run state unavailable")
	}
	evidence, covered, err := evidencePrefix(data, cues)
	if err != nil || covered != len(cues) || m.Verifier != nil && (data.Analysis == nil || !data.Analysis.Complete) {
		return Result{}, errors.New("frozen evidence unavailable")
	}

	original := cloneDocument(*d)
	originalStatus, originalReason := run.Status, run.Reason
	candidate := *d
	newCandidate(&candidate, replacement)
	candidate.State = "in review"
	*d = candidate
	if _, err := saveEditRunCAS(app, &run, body, "review", kind+": candidate saved, review reserved"); err != nil {
		return Result{}, errors.New("edit revision conflict")
	}

	reviewErr := app.reviewCandidate(&run, d, m, cues, evidence)
	if reviewErr != nil || savedReview(*d) == nil {
		if browser {
			blocked := editReviewUncertain(reviewErr)
			app.recordEditCandidateEvent(run.ID, *d, "candidate review rejected; prior revision retained", blocked)
			if err := app.rollbackBrowserEditRun(run.ID, kind, original, originalStatus, originalReason, blocked); err != nil {
				return Result{}, errors.New("invalid review; prior revision could not be restored")
			}
		} else if err := app.rollbackEditRun(run.ID, kind, original, originalStatus, originalReason); err != nil {
			return Result{}, errors.New("invalid review; prior revision could not be restored")
		}
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		if reviewErr != nil {
			return Result{}, reviewErr
		}
		return Result{}, errors.New("independent review invalid; prior revision retained")
	}
	if browser && d.State == "held" {
		if err := app.rollbackBrowserEditRun(run.ID, kind, original, "held", "Editorial review held; prior revision retained for correction", false); err != nil {
			return Result{}, errors.New("held review; prior revision could not be restored")
		}
		current, _, err := loadEditRun(app, run.ID)
		if err != nil {
			return Result{}, errors.New("private run state unavailable")
		}
		return adapterResult(app, current)
	}

	current, currentBody, err := loadEditRun(app, run.ID)
	if err != nil {
		return Result{}, errors.New("private run state unavailable")
	}
	currentDoc := findDoc(&current, kind)
	if currentDoc == nil || currentDoc.Revision != d.Revision || currentDoc.Text != replacement || savedReview(*currentDoc) == nil {
		return Result{}, errors.New("private run state changed")
	}
	refreshStatus(&current)
	if _, err := saveEditRunCAS(app, &current, currentBody, "edit", kind+": human revision reviewed"); err != nil {
		return Result{}, errors.New("edit result could not be saved")
	}
	return adapterResult(app, current)
}

func validateEditableRun(run Run) error {
	if !run.Private || run.Standalone || run.Approved || run.StopUncertain || run.ResumeBlocked ||
		(run.Status != "review" && run.Status != "held") ||
		unknownDocument(run) || unknownReceipt(run) || hasEffects(run) {
		return errors.New("edit requires a settled private run")
	}
	return nil
}

func editableDocument(d Document) bool {
	switch d.State {
	case "accepted", "accepted with warnings", "held":
		return true
	case "omitted":
		return optional(d.Kind)
	default:
		return false
	}
}

func validateReplacement(replacement string, d Document) error {
	if !utf8.ValidString(replacement) || strings.ContainsRune(replacement, 0) {
		return errors.New("invalid replacement text")
	}
	if strings.TrimSpace(replacement) == "" {
		return errors.New("replacement cannot be empty")
	}
	if replacement == d.Text {
		return errors.New("replacement is unchanged")
	}
	return nil
}

func loadEditRun(a *App, id string) (Run, []byte, error) {
	var body []byte
	if err := a.db.QueryRow(`SELECT body FROM runs WHERE id=?`, id).Scan(&body); err != nil {
		return Run{}, nil, err
	}
	var r Run
	if err := json.Unmarshal(body, &r); err != nil {
		return Run{}, nil, err
	}
	return r, body, nil
}

func saveEditRunCAS(a *App, r *Run, expectedBody []byte, stage, detail string) ([]byte, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	tx, err := a.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var currentBody []byte
	if err := tx.QueryRow(`SELECT body FROM runs WHERE id=?`, r.ID).Scan(&currentBody); err != nil {
		return nil, err
	}
	var current Run
	if err := json.Unmarshal(currentBody, &current); err != nil {
		return nil, err
	}
	if !bytes.Equal(currentBody, expectedBody) || current.Version != r.Version {
		return nil, errors.New("edit state changed")
	}
	if r.branch == nil {
		syncVariantProgress(r)
	}
	r.Version++
	r.Updated = stamp()
	persisted := *r
	persisted.ResumeBlocked = false
	encoded, err := json.Marshal(&persisted)
	if err != nil {
		return nil, err
	}
	result, err := tx.Exec(`UPDATE runs SET body=? WHERE id=? AND body=?`, encoded, r.ID, currentBody)
	if err != nil {
		return nil, err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 1 {
		return nil, errors.New("edit state changed")
	}
	if _, err := tx.Exec(`INSERT INTO events(run,at,stage,detail) VALUES(?,?,?,?)`, r.ID, r.Updated, stage, detail); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	a.queueProgress(*r, stage)
	return encoded, nil
}

func (a *App) rollbackEditRun(runID, kind string, original Document, status, reason string) error {
	current, body, err := loadEditRun(a, runID)
	if err != nil {
		return err
	}
	d := findDoc(&current, kind)
	if d == nil {
		return errors.New("edited document missing")
	}
	*d = original
	current.Status, current.Reason = status, reason
	current.Approved = false
	_, err = saveEditRunCAS(a, &current, body, "edit", kind+": invalid review; prior revision retained")
	return err
}

func editReviewUncertain(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	s := err.Error()
	return strings.HasPrefix(s, "Independent review did not complete:") ||
		strings.HasPrefix(s, "Review verdict could not be saved") ||
		strings.HasPrefix(s, "Corrective review reservation could not be saved")
}

type editCandidateEvent struct {
	Detail        string       `json:"detail"`
	Review        *EventReview `json:"review"`
	CandidateHash string       `json:"candidateHash,omitempty"`
	Blocked       bool         `json:"blocked,omitempty"`
}

func (a *App) recordEditCandidateEvent(runID string, candidate Document, detail string, blocked bool) {
	review := EventReview{
		Kind: candidate.Kind, Revision: candidate.Revision, State: candidate.State,
		Highest: "hold", Findings: []EventFinding{},
	}
	if v := savedReview(candidate); v != nil {
		review.Highest = v.Verdict
		for _, f := range v.Findings {
			review.Findings = append(review.Findings, EventFinding{
				Severity: f.Severity, Code: string(f.Code), Description: f.Description,
			})
		}
	} else {
		for _, finding := range candidate.Findings {
			review.Highest = "major"
			review.Findings = append(review.Findings, EventFinding{
				Severity: "major", Code: "editorial", Description: finding,
			})
		}
	}
	payload, err := json.Marshal(editCandidateEvent{
		Detail: detail, Review: &review,
		CandidateHash: hash([]byte(candidate.Text)), Blocked: blocked,
	})
	if err == nil {
		a.event(runID, "verdict", string(payload))
	}
}

func (a *App) rollbackBrowserEditRun(runID, kind string, original Document, status, reason string, blocked bool) error {
	current, body, err := loadEditRun(a, runID)
	if err != nil {
		return err
	}
	d := findDoc(&current, kind)
	if d == nil {
		return errors.New("edited document missing")
	}
	*d = original
	current.Status, current.Reason = status, reason
	current.Approved = false
	if blocked {
		current.Status = "held"
		current.Reason = stopUncertainReason
		current.StopUncertain = true
	}
	_, err = saveEditRunCAS(a, &current, body, "edit", kind+": invalid review; prior revision retained")
	return err
}
