// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"

	"github.com/pelletier/go-toml/v2"

	"gm-ledger/internal/chronicler"
	"gm-ledger/internal/editorial"
)

const (
	editorialModelViewClaimPath   = "/api/worker/v1/editorial/model-view/claim"
	editorialModelViewPath        = "/api/worker/v1/editorial/model-view/"
	editorialModelViewDefaultTemp = 0.8
)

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
	var roleConfig chronicler.RoleConfig
	decoder := toml.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&roleConfig); err != nil {
		return editorial.ModelView{}, errors.New("model configuration unavailable")
	}
	temperature := editorialModelViewDefaultTemp
	creativeEffort := ""
	if roleConfig.CreativeDrafting != nil {
		creativeEffort = roleConfig.CreativeDrafting.ReasoningEffort
		if roleConfig.CreativeDrafting.Temperature != nil {
			temperature = *roleConfig.CreativeDrafting.Temperature
		}
	}
	sum := sha256.Sum256(data)
	view := editorial.ModelView{
		Revision:       hex.EncodeToString(sum[:]),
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

func (w *worker) editorialModelViewFor(managed *managedEditorialSetup, model *editorialModelSetup) (editorial.ModelView, error) {
	source, ok := editorialModelViewSourceFor(w, managed, model)
	if !ok {
		return editorial.ModelView{}, errors.New("model view unavailable")
	}
	return buildEditorialModelView(source)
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
	if view, err := w.editorialModelViewFor(managed, model); err != nil {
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
