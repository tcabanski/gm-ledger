// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gm-ledger/internal/editorial"
)

func writeExtendedManagedTestModels(t *testing.T, path, endpoint string) {
	t.Helper()
	content := `timeout_seconds = 7
max_response_bytes = 65536
whole_input_bytes = 400000
max_rewrites = 2

[models.writing]
connection = "` + endpoint + `"
model = "Sol"
reasoning_effort = "high"
max_tokens = 16000
prompt = "writer prompt"

[models.analysis_review]
connection = "` + endpoint + `"
model = "Astra"
reasoning_effort = "high"
max_tokens = 16000

[verifier]
model = "Sol"

[writer]
model = "Sol"

[creative_drafting]
reasoning_effort = "low"
temperature = 0.4

[documents.full.writer]
model = "Sol"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertNoModelSettingsTemp(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".models-settings-") {
			t.Fatalf("leftover temporary model settings file: %s", entry.Name())
		}
	}
}

func TestEditorialModelViewCapability(t *testing.T) {
	w, dir, _, models, _ := setupManagedConfigFixture(t)
	writeManagedTestConfig(t, filepath.Join(dir, managedEditorialConfigName), managedTestConfig())
	setup, err := w.loadManagedEditorialSetup()
	if err != nil {
		t.Fatalf("loadManagedEditorialSetup: %v", err)
	}

	t.Setenv(editorialModelSettingsFlagEnv, "")
	view, err := w.editorialModelViewFor(setup, nil)
	if err != nil {
		t.Fatal(err)
	}
	if view.Editable != nil {
		t.Fatalf("disabled worker exposed editable: %+v", view.Editable)
	}

	t.Setenv(editorialModelSettingsFlagEnv, "1")
	view, err = w.editorialModelViewFor(setup, nil)
	if err != nil {
		t.Fatal(err)
	}
	if view.Editable == nil || !*view.Editable {
		t.Fatalf("enabled worker missing editable capability: %+v", view.Editable)
	}

	legacy := &editorialModelSetup{
		ModelsPath: models, ModelEndpoint: managedTestEndpoint, CredentialEnv: managedTestCredential,
	}
	legacyView, err := w.editorialModelViewFor(nil, legacy)
	if err != nil {
		t.Fatal(err)
	}
	if legacyView.Editable != nil {
		t.Fatalf("legacy read path exposed editable: %+v", legacyView.Editable)
	}

	t.Setenv(editorialModelSettingsFlagEnv, "true")
	view, err = w.editorialModelViewFor(setup, nil)
	if err != nil {
		t.Fatal(err)
	}
	if view.Editable != nil {
		t.Fatalf("invalid flag value exposed editable: %+v", view.Editable)
	}
}

func TestEditorialModelSettingsWritePreservesConfigAndCAS(t *testing.T) {
	w, dir, vault, models, _ := setupManagedConfigFixture(t)
	writeExtendedManagedTestModels(t, models, managedTestEndpoint)
	writeManagedTestConfig(t, filepath.Join(dir, managedEditorialConfigName), managedTestConfig())
	setup, err := w.loadManagedEditorialSetup()
	if err != nil {
		t.Fatalf("loadManagedEditorialSetup: %v", err)
	}
	t.Setenv(editorialModelSettingsFlagEnv, "1")

	before, err := w.editorialModelViewFor(setup, nil)
	if err != nil {
		t.Fatal(err)
	}
	beforeData, err := os.ReadFile(models)
	if err != nil {
		t.Fatal(err)
	}
	change := &editorial.ModelViewChange{
		Revision: before.Revision, WritingEffort: "low",
		AnalysisReviewEffort: "medium", CreativeEffort: "high",
	}
	updated, status := w.updateEditorialModelSettings(setup, change)
	if status != "" || updated == nil {
		t.Fatalf("update status = %q, view = %+v", status, updated)
	}
	if updated.Editable == nil || !*updated.Editable || updated.Revision == before.Revision ||
		updated.Writing.ReasoningEffort != "low" || updated.AnalysisReview.ReasoningEffort != "medium" ||
		updated.CreativeDrafting.ReasoningEffort != "high" ||
		updated.CreativeDrafting.Temperature == nil || *updated.CreativeDrafting.Temperature != 0.4 {
		t.Fatalf("updated view = %+v", updated)
	}
	afterData, err := os.ReadFile(models)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterData) == string(beforeData) {
		t.Fatal("update did not rewrite model configuration")
	}
	roleConfig, err := decodeEditorialModelViewRoleConfig(afterData)
	if err != nil {
		t.Fatal(err)
	}
	if roleConfig.Models.Writing.Connection != managedTestEndpoint || roleConfig.Models.Writing.Model != "Sol" ||
		roleConfig.Models.Writing.MaxTokens != 16000 || roleConfig.Models.Writing.Prompt != "writer prompt" ||
		roleConfig.Models.Writing.ReasoningEffort != "low" ||
		roleConfig.Models.AnalysisReview.Model != "Astra" ||
		roleConfig.Models.AnalysisReview.ReasoningEffort != "medium" ||
		roleConfig.CreativeDrafting == nil || roleConfig.CreativeDrafting.Temperature == nil ||
		*roleConfig.CreativeDrafting.Temperature != 0.4 ||
		roleConfig.CreativeDrafting.ReasoningEffort != "high" ||
		roleConfig.Verifier == nil || roleConfig.Writer == nil ||
		roleConfig.Writer.Model == nil || *roleConfig.Writer.Model != "Sol" {
		t.Fatalf("unrelated fields changed: %+v", roleConfig)
	}
	if doc, ok := roleConfig.Documents["full"]; !ok || doc.Writer == nil || doc.Writer.Model == nil ||
		*doc.Writer.Model != "Sol" {
		t.Fatalf("per-kind override changed: %+v", roleConfig.Documents)
	}
	if roleConfig.TimeoutSeconds != 7 || roleConfig.MaxResponseBytes != 65536 ||
		roleConfig.WholeInputBytes != 400000 || roleConfig.MaxRewrites == nil || *roleConfig.MaxRewrites != 2 {
		t.Fatalf("top-level fields changed: %+v", roleConfig)
	}
	assertNoModelSettingsTemp(t, dir)
	if filepath.Dir(models) == vault {
		t.Fatal("test config unexpectedly in vault")
	}

	noop, status := w.updateEditorialModelSettings(setup, &editorial.ModelViewChange{
		Revision: updated.Revision, WritingEffort: "low",
		AnalysisReviewEffort: "medium", CreativeEffort: "high",
	})
	if status != "" || noop == nil || noop.Revision != updated.Revision {
		t.Fatalf("no-op status = %q, view = %+v", status, noop)
	}
	noopData, err := os.ReadFile(models)
	if err != nil {
		t.Fatal(err)
	}
	if string(noopData) != string(afterData) {
		t.Fatal("no-op changed model configuration")
	}
	assertNoModelSettingsTemp(t, dir)

	if view, status := w.updateEditorialModelSettings(setup, &editorial.ModelViewChange{
		Revision: before.Revision, WritingEffort: "medium",
		AnalysisReviewEffort: "medium", CreativeEffort: "high",
	}); status != editorial.ModelViewStatusConflict || view != nil {
		t.Fatalf("stale update = %+v, %q", view, status)
	}
	conflictData, err := os.ReadFile(models)
	if err != nil {
		t.Fatal(err)
	}
	if string(conflictData) != string(afterData) {
		t.Fatal("conflicting update changed model configuration")
	}
	assertNoModelSettingsTemp(t, dir)

	if view, status := w.updateEditorialModelSettings(setup, &editorial.ModelViewChange{
		Revision: updated.Revision, WritingEffort: "max",
		AnalysisReviewEffort: "medium", CreativeEffort: "high",
	}); status != editorial.ModelViewStatusUnavailable || view != nil {
		t.Fatalf("invalid effort update = %+v, %q", view, status)
	}
	t.Setenv(editorialModelSettingsFlagEnv, "")
	if view, status := w.updateEditorialModelSettings(setup, &editorial.ModelViewChange{
		Revision: updated.Revision, WritingEffort: "medium",
		AnalysisReviewEffort: "medium", CreativeEffort: "high",
	}); status != editorial.ModelViewStatusUnavailable || view != nil {
		t.Fatalf("disabled update = %+v, %q", view, status)
	}
	if view, status := w.updateEditorialModelSettings(nil, change); status != editorial.ModelViewStatusUnavailable || view != nil {
		t.Fatalf("unmanaged update = %+v, %q", view, status)
	}
}

func TestEditorialModelSettingsUpdatesEffectiveRoleOverrides(t *testing.T) {
	w, dir, _, models, _ := setupManagedConfigFixture(t)
	content := `timeout_seconds = 7
max_response_bytes = 65536
whole_input_bytes = 400000
max_rewrites = 2

[models.writing]
connection = "` + managedTestEndpoint + `"
model = "Sol"
reasoning_effort = "low"
max_tokens = 16000

[models.analysis_review]
connection = "` + managedTestEndpoint + `"
model = "Astra"
reasoning_effort = "low"
max_tokens = 16000

[verifier]
model = "Sol"

[writer]
reasoning_effort = "high"

[reviewer]
reasoning_effort = "high"

[creative_drafting]
reasoning_effort = "medium"
temperature = 0.4

[documents.full.writer]
model = "Sol"
reasoning_effort = "high"

[documents.full.reviewer]
reasoning_effort = "high"
`
	if err := os.WriteFile(models, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	writeManagedTestConfig(t, filepath.Join(dir, managedEditorialConfigName), managedTestConfig())
	setup, err := w.loadManagedEditorialSetup()
	if err != nil {
		t.Fatalf("loadManagedEditorialSetup: %v", err)
	}
	t.Setenv(editorialModelSettingsFlagEnv, "1")

	before, err := w.editorialModelViewFor(setup, nil)
	if err != nil {
		t.Fatal(err)
	}
	if before.Writing.ReasoningEffort != "high" || before.AnalysisReview.ReasoningEffort != "high" {
		t.Fatalf("initial effective view = %+v", before)
	}
	checkConfig := func(writing, analysis string) []byte {
		t.Helper()
		raw, err := os.ReadFile(models)
		if err != nil {
			t.Fatal(err)
		}
		roleConfig, err := decodeEditorialModelViewRoleConfig(raw)
		if err != nil {
			t.Fatal(err)
		}
		if roleConfig.Models.Writing.ReasoningEffort != "low" ||
			roleConfig.Models.AnalysisReview.ReasoningEffort != "low" {
			t.Fatalf("base efforts changed: %+v", roleConfig.Models)
		}
		if roleConfig.Writer == nil || roleConfig.Writer.ReasoningEffort == nil ||
			*roleConfig.Writer.ReasoningEffort != writing || roleConfig.Writer.Model != nil ||
			roleConfig.Writer.Prompt != nil || roleConfig.Writer.MaxTokens != nil {
			t.Fatalf("writer override = %+v", roleConfig.Writer)
		}
		if roleConfig.Reviewer == nil || roleConfig.Reviewer.ReasoningEffort == nil ||
			*roleConfig.Reviewer.ReasoningEffort != analysis || roleConfig.Reviewer.Model != nil ||
			roleConfig.Reviewer.MaxTokens != nil {
			t.Fatalf("reviewer override = %+v", roleConfig.Reviewer)
		}
		if roleConfig.CreativeDrafting == nil || roleConfig.CreativeDrafting.ReasoningEffort != "medium" ||
			roleConfig.CreativeDrafting.Temperature == nil || *roleConfig.CreativeDrafting.Temperature != 0.4 {
			t.Fatalf("creative drafting = %+v", roleConfig.CreativeDrafting)
		}
		doc := roleConfig.Documents["full"]
		if doc.Writer == nil || doc.Writer.ReasoningEffort == nil || *doc.Writer.ReasoningEffort != "high" ||
			doc.Writer.Model == nil || *doc.Writer.Model != "Sol" ||
			doc.Reviewer == nil || doc.Reviewer.ReasoningEffort == nil || *doc.Reviewer.ReasoningEffort != "high" {
			t.Fatalf("per-kind overrides = %+v", roleConfig.Documents)
		}
		return raw
	}

	first, status := w.updateEditorialModelSettings(setup, &editorial.ModelViewChange{
		Revision: before.Revision, WritingEffort: "low",
		AnalysisReviewEffort: "low", CreativeEffort: "medium",
	})
	if status != "" || first == nil || first.Writing.ReasoningEffort != "low" ||
		first.AnalysisReview.ReasoningEffort != "low" || first.CreativeDrafting.ReasoningEffort != "medium" {
		t.Fatalf("first update status = %q, view = %+v", status, first)
	}
	checkConfig("low", "low")

	second, status := w.updateEditorialModelSettings(setup, &editorial.ModelViewChange{
		Revision: first.Revision, WritingEffort: "medium",
		AnalysisReviewEffort: "high", CreativeEffort: "medium",
	})
	if status != "" || second == nil || second.Writing.ReasoningEffort != "medium" ||
		second.AnalysisReview.ReasoningEffort != "high" || second.CreativeDrafting.ReasoningEffort != "medium" {
		t.Fatalf("second update status = %q, view = %+v", status, second)
	}
	secondRaw := checkConfig("medium", "high")

	noop, status := w.updateEditorialModelSettings(setup, &editorial.ModelViewChange{
		Revision: second.Revision, WritingEffort: "medium",
		AnalysisReviewEffort: "high", CreativeEffort: "medium",
	})
	if status != "" || noop == nil || noop.Revision != second.Revision {
		t.Fatalf("no-op status = %q, view = %+v", status, noop)
	}
	noopRaw, err := os.ReadFile(models)
	if err != nil {
		t.Fatal(err)
	}
	if string(noopRaw) != string(secondRaw) {
		t.Fatal("no-op changed model configuration")
	}
	assertNoModelSettingsTemp(t, dir)
}

func TestEditorialModelSettingsCustomModelNamesAndStaleCAS(t *testing.T) {
	w, dir, _, models, _ := setupManagedConfigFixture(t)
	writeManagedTestConfig(t, filepath.Join(dir, managedEditorialConfigName), managedTestConfig())
	setup, err := w.loadManagedEditorialSetup()
	if err != nil {
		t.Fatalf("loadManagedEditorialSetup: %v", err)
	}
	t.Setenv(editorialModelSettingsFlagEnv, "1")
	before, err := w.editorialModelViewFor(setup, nil)
	if err != nil {
		t.Fatal(err)
	}
	updated, status := w.updateEditorialModelSettings(setup, &editorial.ModelViewChange{
		Revision: before.Revision, WritingModel: "custom/writer-v2", AnalysisReviewModel: "provider:review-2",
		WritingEffort: "low", AnalysisReviewEffort: "medium", CreativeEffort: "high",
	})
	if status != "" || updated == nil {
		t.Fatalf("custom update status = %q, view = %+v", status, updated)
	}
	if updated.Writing.Model != "custom/writer-v2" || updated.AnalysisReview.Model != "provider:review-2" ||
		updated.Writing.ReasoningEffort != "low" || updated.AnalysisReview.ReasoningEffort != "medium" ||
		updated.Revision == before.Revision || updated.Editable == nil || !*updated.Editable {
		t.Fatalf("custom updated view = %+v", updated)
	}
	afterData, err := os.ReadFile(models)
	if err != nil {
		t.Fatal(err)
	}
	roleConfig, err := decodeEditorialModelViewRoleConfig(afterData)
	if err != nil {
		t.Fatal(err)
	}
	if roleConfig.Models.Writing.Connection != managedTestEndpoint || roleConfig.Models.Writing.Model != "custom/writer-v2" ||
		roleConfig.Models.Writing.ReasoningEffort != "low" || roleConfig.Models.Writing.MaxTokens != 16000 ||
		roleConfig.Models.AnalysisReview.Connection != managedTestEndpoint ||
		roleConfig.Models.AnalysisReview.Model != "provider:review-2" ||
		roleConfig.Models.AnalysisReview.ReasoningEffort != "medium" ||
		roleConfig.CreativeDrafting == nil || roleConfig.CreativeDrafting.ReasoningEffort != "high" {
		t.Fatalf("custom model config = %+v", roleConfig)
	}
	if stale, status := w.updateEditorialModelSettings(setup, &editorial.ModelViewChange{
		Revision: before.Revision, WritingModel: "stale/writer", AnalysisReviewModel: "stale/review",
		WritingEffort: "high", AnalysisReviewEffort: "high", CreativeEffort: "high",
	}); status != editorial.ModelViewStatusConflict || stale != nil {
		t.Fatalf("stale custom update = %+v, %q", stale, status)
	}
	staleData, err := os.ReadFile(models)
	if err != nil {
		t.Fatal(err)
	}
	if string(staleData) != string(afterData) {
		t.Fatal("stale custom update changed model configuration")
	}
	assertNoModelSettingsTemp(t, dir)
}

func TestEditorialModelSettingsRejectsIncompatibleCustomModelOverrides(t *testing.T) {
	w, dir, _, models, _ := setupManagedConfigFixture(t)
	content := `timeout_seconds = 7
max_response_bytes = 65536
whole_input_bytes = 400000

[models.writing]
connection = "` + managedTestEndpoint + `"
model = "Sol"
reasoning_effort = "high"
max_tokens = 16000

[models.analysis_review]
connection = "` + managedTestEndpoint + `"
model = "Astra"
reasoning_effort = "high"
max_tokens = 16000

[verifier]

[documents.full.writer]
model = "Sol"
`
	if err := os.WriteFile(models, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	writeManagedTestConfig(t, filepath.Join(dir, managedEditorialConfigName), managedTestConfig())
	setup, err := w.loadManagedEditorialSetup()
	if err != nil {
		t.Fatalf("loadManagedEditorialSetup: %v", err)
	}
	t.Setenv(editorialModelSettingsFlagEnv, "1")
	before, err := w.editorialModelViewFor(setup, nil)
	if err != nil {
		t.Fatal(err)
	}
	beforeData, err := os.ReadFile(models)
	if err != nil {
		t.Fatal(err)
	}
	if view, status := w.updateEditorialModelSettings(setup, &editorial.ModelViewChange{
		Revision: before.Revision, WritingModel: "different/writer", AnalysisReviewModel: "Astra",
		WritingEffort: "high", AnalysisReviewEffort: "high", CreativeEffort: "",
	}); status != editorial.ModelViewStatusUnavailable || view != nil {
		t.Fatalf("incompatible custom override update = %+v, %q", view, status)
	}
	afterData, err := os.ReadFile(models)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterData) != string(beforeData) {
		t.Fatal("incompatible custom override update changed model configuration")
	}
	assertNoModelSettingsTemp(t, dir)
}

func TestEditorialModelSettingsRejectsUnsafeTargets(t *testing.T) {
	validChange := &editorial.ModelViewChange{
		Revision: strings.Repeat("a", 64), WritingEffort: "low",
		AnalysisReviewEffort: "high", CreativeEffort: "",
	}
	manualSetup := func(w *worker, dir, models, vault string, bindings map[string]managedEditorialBinding) *managedEditorialSetup {
		return &managedEditorialSetup{
			bindings: bindings, RootPath: dir, VaultDir: vault, ModelsPath: models,
			SpoolDir:      filepath.Join(dir, managedSpoolDir),
			ModelEndpoint: managedTestEndpoint, CredentialEnv: managedTestCredential,
		}
	}
	cases := []struct {
		name  string
		setup func(t *testing.T, w *worker, dir string) *managedEditorialSetup
	}{
		{"world readable config directory", func(t *testing.T, w *worker, dir string) *managedEditorialSetup {
			configDir := filepath.Join(dir, "config")
			if err := os.Mkdir(configDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(configDir, 0o755); err != nil {
				t.Fatal(err)
			}
			models := filepath.Join(configDir, "models.toml")
			writeManagedTestModels(t, models, managedTestEndpoint)
			return manualSetup(w, dir, models, filepath.Join(dir, "vault"), nil)
		}},
		{"symlinked config directory", func(t *testing.T, w *worker, dir string) *managedEditorialSetup {
			realDir := filepath.Join(dir, "real-config")
			if err := os.Mkdir(realDir, 0o700); err != nil {
				t.Fatal(err)
			}
			writeManagedTestModels(t, filepath.Join(realDir, "models.toml"), managedTestEndpoint)
			link := filepath.Join(dir, "config")
			if err := os.Symlink(realDir, link); err != nil {
				t.Fatal(err)
			}
			return manualSetup(w, dir, filepath.Join(link, "models.toml"), filepath.Join(dir, "vault"), nil)
		}},
		{"hardlinked models file", func(t *testing.T, w *worker, dir string) *managedEditorialSetup {
			base := filepath.Join(dir, "base.toml")
			writeManagedTestModels(t, base, managedTestEndpoint)
			models := filepath.Join(dir, "models.toml")
			if err := os.Link(base, models); err != nil {
				t.Fatal(err)
			}
			return manualSetup(w, dir, models, filepath.Join(dir, "vault"), nil)
		}},
		{"models inside vault", func(t *testing.T, w *worker, dir string) *managedEditorialSetup {
			vault := filepath.Join(dir, "vault")
			if err := os.Mkdir(vault, 0o700); err != nil {
				t.Fatal(err)
			}
			models := filepath.Join(vault, "models.toml")
			writeManagedTestModels(t, models, managedTestEndpoint)
			return manualSetup(w, dir, models, vault, nil)
		}},
		{"models inside inbox", func(t *testing.T, w *worker, dir string) *managedEditorialSetup {
			inbox := filepath.Join(dir, "inbox")
			if err := os.Mkdir(inbox, 0o700); err != nil {
				t.Fatal(err)
			}
			models := filepath.Join(inbox, "models.toml")
			writeManagedTestModels(t, models, managedTestEndpoint)
			bindings := map[string]managedEditorialBinding{
				"campaign-one": {CampaignID: "campaign-one", Folder: "Fixture", InboxDir: inbox},
			}
			return manualSetup(w, dir, models, filepath.Join(dir, "vault"), bindings)
		}},
		{"models inside editorial state", func(t *testing.T, w *worker, dir string) *managedEditorialSetup {
			state := filepath.Join(dir, editorialStateDir)
			models := filepath.Join(state, "models.toml")
			writeManagedTestModels(t, models, managedTestEndpoint)
			return manualSetup(w, dir, models, filepath.Join(dir, "vault"), nil)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, dir := newManagedTestWorker(t)
			t.Setenv(modelEditorialEndpointEnv, managedTestEndpoint)
			t.Setenv(modelEditorialCredentialEnv, managedTestCredential)
			t.Setenv(managedTestCredential, "fixture-secret")
			t.Setenv(editorialModelSettingsFlagEnv, "1")
			setup := tc.setup(t, w, dir)
			if view, status := w.updateEditorialModelSettings(setup, validChange); status != editorial.ModelViewStatusUnavailable || view != nil {
				t.Fatalf("unsafe update = %+v, %q", view, status)
			}
			assertNoModelSettingsTemp(t, dir)
		})
	}
}
