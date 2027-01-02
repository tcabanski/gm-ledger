// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"

	"gm-ledger/internal/editorial"
)

const (
	managedEditorialFlagEnv = "LEDGER_MANAGED_EDITORIAL"
	editorialManagedHeader  = "X-Ledger-Editorial-Managed"
)

// The managed claim carries only X-Ledger-Editorial-Managed; the server
// rejects legacy mode/campaign/slot targeting headers on managed claims.

type workerManagedScanSettlement struct {
	Attempt int64                `json:"attempt"`
	Result  editorial.ScanResult `json:"result"`
}

func managedEditorialEnabled() (bool, error) {
	setting := os.Getenv(managedEditorialFlagEnv)
	if setting == "" {
		return false, nil
	}
	if setting != "1" {
		return false, fail("config", managedEditorialFlagEnv+" must be 1 when set")
	}
	return true, nil
}

func validManagedScanClaim(claim *editorial.ScanRequest) bool {
	if claim == nil || !validEditorialModelDigest(claim.ID) ||
		!validEditorialModelLabel(claim.CampaignID, 200) || !validEditorialModelLabel(claim.SlotID, 200) ||
		claim.Revision < 1 || claim.Attempt < 1 {
		return false
	}
	in := claim.Input
	return in.Mode == "model" && in.CampaignID == claim.CampaignID && in.SlotID == claim.SlotID &&
		in.Recording == nil && in.GuildID != "" && in.RecordingChannelID != "" &&
		!in.Start.IsZero() && in.DurationMinutes > 0
}

func (w *worker) claimManagedScanJob(ctx context.Context, setup *managedEditorialSetup) (*editorial.ScanRequest, error) {
	if setup == nil {
		return nil, errors.New("editorial setup invalid")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	status, body, err := w.doOnceWithHeaders(requestCtx, http.MethodPost, "/api/worker/v1/editorial/scans/claim", nil, nil)
	if err != nil || status == http.StatusNoContent {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, errors.New("editorial scan claim failed")
	}
	var claim editorial.ScanRequest
	if err := strictEditorialJSON(body, &claim); err != nil || !validManagedScanClaim(&claim) {
		return nil, errors.New("editorial scan claim invalid")
	}
	binding, ok := setup.bindings[claim.CampaignID]
	if !ok || binding.CampaignID != claim.CampaignID || !w.managedFolderMatches(binding, claim.Input) {
		return nil, errors.New("editorial scan claim invalid")
	}
	return &claim, nil
}

func (w *worker) postManagedScanSettlement(ctx context.Context, claim *editorial.ScanRequest, result editorial.ScanResult) error {
	if !validManagedScanClaim(claim) || !editorial.ValidScanResult(result) {
		return errors.New("invalid editorial scan settlement")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	payload, err := json.Marshal(workerManagedScanSettlement{Attempt: claim.Attempt, Result: result})
	if err != nil {
		return err
	}
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	status, _, err := w.do(requestCtx, http.MethodPost,
		"/api/worker/v1/editorial/scans/"+url.PathEscape(claim.ID)+"/settle", payload)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent {
		return errors.New("editorial scan settlement rejected")
	}
	return nil
}

func (w *worker) processManagedScanClaim(ctx context.Context, setup *managedEditorialSetup, claim *editorial.ScanRequest) {
	if setup == nil || !validManagedScanClaim(claim) {
		w.logger.Printf("editorial scan rejected")
		return
	}
	binding, ok := setup.bindings[claim.CampaignID]
	if !ok || binding.CampaignID != claim.CampaignID || !w.managedFolderMatches(binding, claim.Input) {
		w.logger.Printf("editorial scan rejected")
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	result := w.discoverManagedRecordings(ctx, setup, claim.Input)
	if ctx.Err() != nil {
		return
	}
	if err := w.postManagedScanSettlement(ctx, claim, result); err != nil && ctx.Err() == nil {
		w.logger.Printf("editorial scan settlement failed")
	}
}

func (w *worker) pollManagedScans(ctx context.Context, setup *managedEditorialSetup) {
	for {
		if ctx.Err() != nil {
			return
		}
		claim, err := w.claimManagedScanJob(ctx, setup)
		if err != nil {
			if ctx.Err() == nil {
				w.logger.Printf("editorial scan claim failed")
			}
		} else if claim != nil {
			w.processManagedScanClaim(ctx, setup, claim)
		}
		if !sleepContext(ctx, pollPeriod) {
			return
		}
	}
}

func (w *worker) claimManagedEditorialModelJob(ctx context.Context, setup *managedEditorialSetup) (*editorial.Claim, error) {
	if setup == nil {
		return nil, errors.New("editorial setup invalid")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	requestCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	status, body, err := w.doOnceWithHeaders(requestCtx, http.MethodPost, "/api/worker/v1/editorial/claim", nil,
		map[string]string{editorialManagedHeader: "1"})
	if err != nil || status == http.StatusNoContent {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, errors.New("editorial claim failed")
	}
	var claim editorial.Claim
	if err := strictEditorialJSON(body, &claim); err != nil {
		return nil, errors.New("editorial claim invalid")
	}
	in := claim.Input
	if !validEditorialModelDigest(claim.ID) || claim.Attempt < 1 || in.Mode != "model" ||
		in.Recording == nil || !editorial.ValidRecordingSelection(*in.Recording) ||
		!validEditorialModelLabel(in.CampaignID, 200) || !validEditorialModelLabel(in.SlotID, 200) {
		return nil, errors.New("editorial claim invalid")
	}
	binding, ok := setup.bindings[in.CampaignID]
	if !ok || binding.CampaignID != in.CampaignID || !w.managedFolderMatches(binding, in) ||
		(binding.InboxDir == "" && binding.Drive == nil) ||
		(binding.Drive != nil && !binding.Drive.validConfig()) {
		return nil, errors.New("editorial claim invalid")
	}
	return &claim, nil
}

func (w *worker) processManagedModelEditorialClaim(ctx context.Context, setup *managedEditorialSetup, claim *editorial.Claim) {
	if setup == nil || claim == nil || !validEditorialModelDigest(claim.ID) || claim.Attempt < 1 {
		w.logger.Printf("editorial claim rejected")
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	prepared, err := w.prepareManagedEditorialClaim(ctx, setup, claim)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		reason := "source_rejected"
		if claim.Resume {
			reason = "uncertain"
		}
		w.logger.Printf("editorial %s", reason)
		_ = w.postEditorialSettlement(ctx, claim.ID, editorial.Settlement{
			Attempt: claim.Attempt, Status: "held", Reason: reason,
		})
		return
	}
	w.processModelEditorialClaim(ctx, prepared, claim)
}
