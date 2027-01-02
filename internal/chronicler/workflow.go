// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path workflow.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"encoding/json"
	"errors"
)

func findDoc(r *Run, kind string) *Document {
	for i := range r.Documents {
		if r.Documents[i].Kind == kind {
			return &r.Documents[i]
		}
	}
	return nil
}
func optional(k string) bool {
	return k == "snarky" || k == "limerick" || k == "dramatic" || k == "campaign so far"
}
func accepted(d Document) bool {
	return d.State == "accepted" || d.State == "accepted with warnings" || d.State == "omitted" && optional(d.Kind)
}
func allAccepted(r Run) bool {
	if len(r.Documents) == 0 || findDoc(&r, "full") == nil {
		return false
	}
	data, dataErr := runData(r)
	if dataErr == nil && !outlineReady(data) {
		return false
	}
	gated := dataErr == nil && teaserGated(data.Settings)
	if !gated && findDoc(&r, "teaser") == nil {
		return false
	}
	if editionTeaserError(r) != nil {
		return false
	}
	for _, d := range r.Documents {
		if !accepted(d) {
			return false
		}
	}
	return true
}
func unknownDocument(r Run) bool {
	for _, d := range r.Documents {
		if d.State == "drafting" || d.State == "revising" || d.State == "in review" {
			return true
		}
	}
	for _, p := range r.VariantProgress {
		if p.State == "uncertain" || p.State == "drafting" {
			return true
		}
	}
	data, err := runData(r)
	return err == nil && data.Outline != nil && (data.Outline.Pending != "" || data.Outline.InFlight)
}
func hasEffects(r Run) bool {
	for _, v := range r.Receipts {
		if v.Destination != "Scheduler claim" && (v.State == "verified" || v.State == "queued" || v.State == "uncertain" || v.State == "intent" || v.State == "local journal") {
			return true
		}
	}
	return false
}
func unknownReceipt(r Run) bool {
	for _, v := range r.Receipts {
		if v.State == "intent" || v.State == "uncertain" {
			return true
		}
	}
	return false
}
func newCandidate(d *Document, text string) {
	if d.Revision > 0 {
		d.History = append(d.History, Candidate{d.Revision, d.Text, d.State})
	}
	d.Revision++
	d.Text = text
	d.Findings = nil
	d.Review = nil
}
func refreshStatus(r *Run) {
	r.Approved = false
	if allAccepted(*r) {
		r.Status = "review"
		r.Reason = "Editorial checks complete; review release separately"
	} else {
		r.Status = "held"
		r.Reason = "Editorial work remains; review or continue generation"
		if data, err := runData(*r); err == nil && data.Outline != nil && data.Outline.Status == "held" {
			r.Reason = "Outline held"
		}
	}
}

var errRunStopped = errors.New("Run stopped by operator")

const (
	stopStoppingReason  = "Stop requested; finishing current model operation"
	stopStoppedReason   = "Stopped by operator; resume to continue saved work"
	stopUncertainReason = "Stopped after an uncertain model operation; reconciliation required before resume"
)

// Worker checkpoints preserve accepted stop state instead of overwriting it
// with a stale local snapshot.
func (a *App) checkpoint(r *Run, stage, detail string) error {
	return a.checkpointStop(r, stage, detail, false)
}

// Reservation checkpoints still save in-flight results, but stop before the
// next model call when a stop was accepted before that call was dispatched.
func (a *App) reserveCheckpoint(r *Run, stage, detail string) error {
	return a.checkpointStop(r, stage, detail, true)
}

func (a *App) checkpointStop(r *Run, stage, detail string, reserve bool) error {
	if r.branch != nil {
		return a.branchCheckpointStop(r, stage, detail, reserve)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	before, beforeErr := a.load(r.ID)
	stopped := false
	if beforeErr == nil && (before.Status == "stopping" || before.Status == "stopped") {
		r.Status, r.Reason = before.Status, before.Reason
		r.StopUncertain, r.StopResume = before.StopUncertain, before.StopResume
		stopped = true
	}
	if beforeErr == nil && before.Version > r.Version {
		r.Version = before.Version
	}
	if reserve && stopped {
		stoppedRun := *r
		stoppedRun.Status, stoppedRun.Reason = "stopped", stopStoppedReason
		if stoppedRun.StopUncertain {
			stoppedRun.Reason = stopUncertainReason
		}
		baseline := before
		baseline.Status, baseline.Reason = "stopped", stopStoppedReason
		if baseline.StopUncertain {
			baseline.Reason = stopUncertainReason
		}
		// A pre-dispatch reservation must not turn a safely resumable stop
		// into a spurious blocked one. Keep existing safety guards for
		// states that were already unsafe to resume.
		if a.resumable(baseline) && !a.resumable(stoppedRun) {
			*r = baseline
		} else {
			*r = stoppedRun
		}
	}
	if err := a.save(r, stage, detail); err != nil {
		return err
	}
	if reserve && !stopped && beforeErr == nil {
		if after, err := a.load(r.ID); err == nil && (after.Status == "stopping" || after.Status == "stopped") {
			stopped = true
			baseline := before
			baseline.Status, baseline.Reason = "stopped", stopStoppedReason
			if baseline.StopUncertain {
				baseline.Reason = stopUncertainReason
			}
			if a.resumable(baseline) && !a.resumable(*r) {
				*r = baseline
			}
			r.Version, r.Updated = after.Version, after.Updated
			r.Status, r.Reason = "stopped", stopStoppedReason
			r.StopUncertain, r.StopResume = after.StopUncertain, after.StopResume
			if r.StopUncertain {
				r.Reason = stopUncertainReason
			}
			persisted := *r
			persisted.ResumeBlocked = false
			b, err := json.Marshal(&persisted)
			if err != nil {
				return err
			}
			if _, err := a.db.Exec(`UPDATE runs SET body=? WHERE id=?`, b, r.ID); err != nil {
				return err
			}
		}
	}
	if reserve && stopped {
		return errRunStopped
	}
	return nil
}

func (a *App) stopRequested(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	current, err := a.load(id)
	return err == nil && (current.Status == "stopping" || current.Status == "stopped")
}

// Cooperative boundary checked under a.mu before starting the next model
// operation. It persists all accumulated checkpoint state, then unwinds work.
func (a *App) stopBoundary(r *Run) error {
	if r.branch != nil {
		return a.branchStopBoundary(r)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	current, err := a.load(r.ID)
	if err != nil {
		return err
	}
	if current.Status != "stopping" && current.Status != "stopped" {
		return nil
	}
	if current.Version > r.Version {
		r.Version = current.Version
	}
	r.Status, r.Reason = "stopped", stopStoppedReason
	r.StopUncertain, r.StopResume = current.StopUncertain, current.StopResume
	if r.StopUncertain {
		r.Reason = stopUncertainReason
	}
	if err := a.save(r, "stopped", r.Reason); err != nil {
		return err
	}
	return errRunStopped
}
