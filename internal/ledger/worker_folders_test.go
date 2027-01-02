// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestWorkerFolderAllowlistAndDigest(t *testing.T) {
	first := digest("hosted-test\nCampaignOne")
	second := digest("hosted-test\nCampaignTwo")
	other := digest("hosted-test\nOther")
	app := App{WorkerFolderID: first, WorkerFolderIDs: []string{first, second, ""}}
	ids := app.workerFolderIDs()
	if len(ids) != 2 || ids[0] != first || ids[1] != second {
		t.Fatalf("folder IDs = %v", ids)
	}
	if !app.hasWorkerFolder() || !app.workerFolderAllowed(first) || !app.workerFolderAllowed(second) {
		t.Fatal("approved folder ID rejected")
	}
	if app.workerFolderAllowed(other) || app.workerFolderAllowed("") {
		t.Fatal("disallowed folder ID accepted")
	}
	if !workerFolderMatchesDigest("hosted-test", first, "CampaignOne") {
		t.Fatal("valid folder digest rejected")
	}
	for _, tc := range []struct{ env, id, label string }{
		{"hosted-test", first, "Other"},
		{"hosted-other", first, "CampaignOne"},
		{"hosted-test", strings.ToUpper(first), "CampaignOne"},
		{"hosted-test", "short", "CampaignOne"},
		{"hosted-test", "", "CampaignOne"},
	} {
		if workerFolderMatchesDigest(tc.env, tc.id, tc.label) {
			t.Fatalf("invalid folder digest accepted: %+v", tc)
		}
	}
	if !workerFolderIn([]string{first, second}, second) || workerFolderIn([]string{first}, other) || workerFolderIn(nil, "") {
		t.Fatal("workerFolderIn mismatch")
	}

	assets := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}}
	handlerApp := App{
		Store:           &Store{},
		Origin:          "https://ledger.example.test",
		Assets:          assets,
		DiscordOAuth:    &DiscordOAuthConfig{ClientID: "client-id", ClientSecret: "client-secret"},
		WorkerFolderID:  first,
		WorkerFolderIDs: []string{second},
	}
	if _, err := handlerApp.Handler(); err != nil {
		t.Fatalf("valid extra folder ID rejected: %v", err)
	}
	handlerApp.WorkerFolderIDs = []string{"not-a-digest"}
	if _, err := handlerApp.Handler(); err == nil {
		t.Fatal("invalid extra folder ID accepted")
	}
}
