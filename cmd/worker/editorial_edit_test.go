// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gm-ledger/internal/editorial"
)

func TestPrivateEditManifestFieldExactOptional(t *testing.T) {
	runID := strings.Repeat("a", 64)
	base := `"RunID":"` + runID + `","output":"/tmp/out"`
	object := `{"kind":"full","expectedRevision":2,"replacement":"Replacement text."}`
	spec, output, options, err := decodeEditorialManifestOptions([]byte(`{` + base + `,"PrivateEdit":` + object + `}`))
	if err != nil || options.privateEdit == nil || options.privateCaptions ||
		spec.RunID != runID || output != "/tmp/out" {
		t.Fatalf("decode PrivateEdit = %+v %q %+v %v", spec, output, options, err)
	}
	if options.privateEdit.Kind != "full" || options.privateEdit.ExpectedRevision != 2 ||
		options.privateEdit.Replacement != "Replacement text." {
		t.Fatalf("PrivateEdit = %+v", *options.privateEdit)
	}
	if spec, output, options, err := decodeEditorialManifestOptions([]byte(`{` + base + `}`)); err != nil ||
		options.privateEdit != nil || spec.RunID != runID || output != "/tmp/out" {
		t.Fatalf("decode without PrivateEdit = %+v %q %+v %v", spec, output, options, err)
	}
	for _, raw := range []string{
		`{` + base + `,"privateEdit":` + object + `}`,
		`{` + base + `,"PrivateEdit":` + object + `,"PrivateEdit":` + object + `}`,
		`{` + base + `,"PrivateEdit":"{}"}`,
		`{` + base + `,"PrivateEdit":{}}`,
		`{` + base + `,"PrivateEdit":{"kind":"full","expectedRevision":2}}`,
		`{` + base + `,"PrivateEdit":{"kind":"full","expectedRevision":"2","replacement":"x"}}`,
		`{` + base + `,"PrivateEdit":{"kind":"full","expectedRevision":2,"replacement":null}}`,
		`{` + base + `,"PrivateEdit":{"kind":"full","expectedRevision":2,"replacement":"x","extra":true}}`,
		`{` + base + `,"PrivateEdit":{"kind":"full","kind":"teaser","expectedRevision":2,"replacement":"x"}}`,
	} {
		if _, _, _, err := decodeEditorialManifestOptions([]byte(raw)); err == nil {
			t.Fatalf("expected rejection for %s", raw)
		}
	}
}

func TestEditorialWebEditRecordsCapWithoutEviction(t *testing.T) {
	w, dir := newEditorialTestWorker(t)
	w.rootPath = dir
	if err := w.initModelState(); err != nil {
		t.Fatal(err)
	}
	runID := strings.Repeat("b", 64)
	if _, err := w.ensureModelRunState(runID); err != nil {
		t.Fatal(err)
	}
	var firstID string
	for i := 1; i <= editorialWebEditMaxRetained; i++ {
		id := fmt.Sprintf("%064x", i)
		if i == 1 {
			firstID = id
		}
		existed, err := w.createEditorialWebEditReservation(runID, id)
		if err != nil || existed {
			t.Fatalf("reservation %d: existed=%v err=%v", i, existed, err)
		}
	}
	if err := w.updateEditorialWebEditStatus(runID, firstID, "accepted"); err != nil {
		t.Fatal(err)
	}
	nextID := fmt.Sprintf("%064x", editorialWebEditMaxRetained+1)
	if existed, err := w.createEditorialWebEditReservation(runID, nextID); !errors.Is(err, errEditorialWebEditCapacity) || existed {
		t.Fatalf("over-cap reservation existed=%v err=%v", existed, err)
	}
	if existed, err := w.createEditorialWebEditReservation(runID, firstID); err != nil || !existed {
		t.Fatalf("readback reservation existed=%v err=%v", existed, err)
	}
	if got := w.readEditorialWebEditStatus(runID, firstID); got != "accepted" {
		t.Fatalf("old action status=%q", got)
	}
	w.pruneEditorialWebEditRecords(runID, firstID)
	count, err := w.countEditorialWebEditRecords(runID)
	if err != nil || count != editorialWebEditMaxRetained {
		t.Fatalf("retained records=%d err=%v", count, err)
	}
}

func TestEditorialWebEditStatusRecordDistinguishesMissingAndCorrupt(t *testing.T) {
	w, dir := newEditorialTestWorker(t)
	w.rootPath = dir
	if err := w.initModelState(); err != nil {
		t.Fatal(err)
	}
	runID := strings.Repeat("d", 64)
	if _, err := w.ensureModelRunState(runID); err != nil {
		t.Fatal(err)
	}
	actionID := strings.Repeat("e", 64)
	if status, err := w.readEditorialWebEditStatusRecord(runID, actionID); !errors.Is(err, errEditorialWebEditMissing) || status != "" {
		t.Fatalf("missing record status=%q err=%v", status, err)
	}
	if got := w.readEditorialWebEditStatus(runID, actionID); got != "uncertain" {
		t.Fatalf("missing replay status=%q", got)
	}
	recordPath := filepath.Join(dir, modelStateDir, runID, editorialWebEditPrefix+actionID+editorialWebEditSuffix)
	if _, err := os.Lstat(recordPath); !os.IsNotExist(err) {
		t.Fatalf("missing read created record: %v", err)
	}
	if existed, err := w.createEditorialWebEditReservation(runID, actionID); err != nil || existed {
		t.Fatalf("reservation existed=%v err=%v", existed, err)
	}
	if err := w.updateEditorialWebEditStatus(runID, actionID, "accepted"); err != nil {
		t.Fatal(err)
	}
	if status, err := w.readEditorialWebEditStatusRecord(runID, actionID); err != nil || status != "accepted" {
		t.Fatalf("accepted record status=%q err=%v", status, err)
	}
	if err := os.Chmod(recordPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordPath, []byte(`{"id":"`+actionID+`","status":"accepted","extra":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if status, err := w.readEditorialWebEditStatusRecord(runID, actionID); err == nil || errors.Is(err, errEditorialWebEditMissing) || status != "" {
		t.Fatalf("corrupt record status=%q err=%v", status, err)
	}
	if got := w.readEditorialWebEditStatus(runID, actionID); got != "uncertain" {
		t.Fatalf("corrupt replay status=%q", got)
	}
}

func TestEditorialEditStatusProcessPostsStrictResult(t *testing.T) {
	w, dir := newEditorialTestWorker(t)
	w.rootPath = dir
	if err := w.initModelState(); err != nil {
		t.Fatal(err)
	}
	runID := strings.Repeat("f", 64)
	if _, err := w.ensureModelRunState(runID); err != nil {
		t.Fatal(err)
	}
	actionID := strings.Repeat("1", 64)
	if existed, err := w.createEditorialWebEditReservation(runID, actionID); err != nil || existed {
		t.Fatalf("reservation existed=%v err=%v", existed, err)
	}
	if err := w.updateEditorialWebEditStatus(runID, actionID, "held"); err != nil {
		t.Fatal(err)
	}
	type observed struct {
		path string
		body []byte
	}
	got := make(chan observed, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- observed{path: r.URL.Path, body: body}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	w.base, w.token, w.env, w.client = server.URL, "token", "environment", server.Client()
	claimID := strings.Repeat("2", 64)
	w.processEditorialEditStatus(context.Background(), &editorial.EditStatusClaim{
		ID: claimID, RunID: runID, ActionID: actionID,
	})
	observedReq := <-got
	if observedReq.path != editorialEditStatusPath+claimID {
		t.Fatalf("result path=%q", observedReq.path)
	}
	var result editorial.EditStatusResult
	if err := strictEditorialJSON(observedReq.body, &result); err != nil ||
		!editorial.ValidEditStatusResult(result) || result.Status != "held" {
		t.Fatalf("result body=%s status=%+v err=%v", observedReq.body, result, err)
	}
	missingID := strings.Repeat("3", 64)
	w.processEditorialEditStatus(context.Background(), &editorial.EditStatusClaim{
		ID: missingID, RunID: runID, ActionID: strings.Repeat("4", 64),
	})
	observedReq = <-got
	if err := strictEditorialJSON(observedReq.body, &result); err != nil ||
		result.Status != editorial.EditStatusMissing {
		t.Fatalf("missing result body=%s err=%v", observedReq.body, err)
	}
}

func TestPrivateEditRejectsCaptionsAndPreflight(t *testing.T) {
	for _, tc := range []struct {
		name      string
		captions  bool
		preflight string
	}{
		{"PrivateCaptions", true, ""},
		{"preflight", false, "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Chmod(root, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, markerName), []byte("synthetic-edit\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(root, "out.json")
			manifest := map[string]any{
				"output": output,
				"PrivateEdit": map[string]any{
					"kind": "full", "expectedRevision": 1, "replacement": "Replacement.",
				},
			}
			if tc.captions {
				manifest["PrivateCaptions"] = true
			}
			data, err := json.Marshal(manifest)
			if err != nil {
				t.Fatal(err)
			}
			manifestPath := filepath.Join(root, "manifest.json")
			if err := os.WriteFile(manifestPath, data, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("LEDGER_ENV", "synthetic-edit")
			t.Setenv("LEDGER_SANDBOX", root)
			t.Setenv(editorialPreflightEnv, tc.preflight)
			if err := runEditorial(context.Background(), manifestPath); err == nil {
				t.Fatal("expected PrivateEdit combination rejection")
			}
			if _, err := os.Lstat(output); !os.IsNotExist(err) {
				t.Fatalf("rejected PrivateEdit wrote output: %v", err)
			}
		})
	}
}
