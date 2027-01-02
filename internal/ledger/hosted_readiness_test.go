// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestHostedSchedulerReadinessIntegration(t *testing.T) {
	if os.Getenv("LEDGER_HOSTED_TEST") != "1" {
		t.Skip("set LEDGER_HOSTED_TEST=1 to run hosted PostgreSQL readiness test")
	}
	root, environment, role := os.Getenv("LEDGER_SANDBOX"), os.Getenv("LEDGER_ENV"), os.Getenv("LEDGER_DB_USER")
	if root == "" || environment == "" || role == "" {
		t.Fatal("LEDGER_HOSTED_TEST=1 requires LEDGER_SANDBOX, LEDGER_ENV and LEDGER_DB_USER")
	}
	if !strings.HasPrefix(environment, "hosted-") {
		t.Fatalf("LEDGER_ENV must be hosted-<slug>, got %q", environment)
	}
	ctx := context.Background()
	store, err := OpenHosted(ctx, root, environment, role, true)
	if err != nil {
		t.Fatalf("OpenHosted fresh: %v", err)
	}
	t.Cleanup(func() { _ = store.DB.Close() })

	const (
		origin       = "https://ledger.example.test"
		clientID     = "synthetic-client-id"
		clientSecret = "synthetic-client-secret"
		operatorID   = "123456789012345678"
		playerID     = "234567890123456789"
		workerToken  = "hosted-readiness-worker-token"
	)
	if err := GrantOperator(ctx, store, operatorID); err != nil {
		t.Fatalf("GrantOperator: %v", err)
	}
	if err := RegisterWorker(ctx, store, digest(workerToken)); err != nil {
		t.Fatalf("RegisterWorker: %v", err)
	}
	operatorToken, csrf := strings.Repeat("1", 64), strings.Repeat("2", 64)
	if _, err := store.DB.ExecContext(ctx, `
		insert into login_session (token_hash, account_id, csrf, expires_at, mode)
		values ($1, $2, $3, $4, 'normal')`,
		digest(operatorToken), operatorID, csrf, time.Now().UTC().Add(time.Hour)); err != nil {
		t.Fatalf("insert session: %v", err)
	}

	folderALabel, folderBLabel := "CampaignOne", "CampaignTwo"
	folderAID := digest(environment + "\n" + folderALabel)
	folderBID := digest(environment + "\n" + folderBLabel)
	app := &App{
		Store:           store,
		Origin:          origin,
		Assets:          fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}},
		DiscordOAuth:    &DiscordOAuthConfig{ClientID: clientID, ClientSecret: clientSecret},
		WorkerFolderID:  folderAID,
		WorkerFolderIDs: []string{folderBID},
	}
	handler, err := app.Handler()
	if err != nil {
		t.Fatalf("hosted Handler: %v", err)
	}
	operator := &http.Cookie{Name: sessionCookie, Value: operatorToken, Path: "/"}
	request := func(method, path, ifMatch, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, origin+path, strings.NewReader(body))
		req.AddCookie(operator)
		req.Header.Set("Origin", origin)
		req.Header.Set("X-CSRF-Token", csrf)
		if ifMatch != "" {
			req.Header.Set("If-Match", `"`+ifMatch+`"`)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	heartbeat := func(folderID, label string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(workerHeartbeat{FolderID: folderID, Label: label})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, origin+"/api/worker/v1/heartbeat", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+workerToken)
		req.Header.Set("X-Ledger-Environment", environment)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	expectConflict := func(rec *httptest.ResponseRecorder, code string) {
		t.Helper()
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), code) {
			t.Fatalf("want %d %s, got %d body=%s", http.StatusConflict, code, rec.Code, rec.Body.String())
		}
	}
	createCampaign := func(name string) scheduleCampaign {
		t.Helper()
		rec := request(http.MethodPost, "/api/scheduler/campaigns", "", `{"name":"`+name+`","startNumber":1}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create campaign status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out scheduleCampaign
		if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	settingsBody := func(folder string) string {
		return `{"mode":"full","notesDelivery":true,"guildId":"100000000000000010",` +
			`"schedulingChannelId":"100000000000000011","notesChannelId":"100000000000000011",` +
			`"recordingChannelId":"100000000000000012","documentFolder":"` + folder + `"}`
	}
	patchSettings := func(campaignID, revision, folder string) *httptest.ResponseRecorder {
		t.Helper()
		return request(http.MethodPatch, "/api/scheduler/campaigns/"+campaignID+"/settings", revision, settingsBody(folder))
	}
	patchRevision := func(rec *httptest.ResponseRecorder) int64 {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("settings status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			Revision int64 `json:"revision"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out.Revision
	}

	badLabelID := digest(environment + "\nOther")
	if rec := heartbeat(badLabelID, "Other"); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("disallowed heartbeat status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := heartbeat(folderAID, "Wrong"); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("digest-mismatched heartbeat status=%d body=%s", rec.Code, rec.Body.String())
	}
	for _, hb := range []struct{ id, label string }{
		{folderAID, folderALabel}, {folderBID, folderBLabel},
	} {
		if rec := heartbeat(hb.id, hb.label); rec.Code != http.StatusNoContent {
			t.Fatalf("heartbeat %s status=%d body=%s", hb.label, rec.Code, rec.Body.String())
		}
	}

	campaignA := createCampaign("Hosted Readiness A")
	if campaignA.Status != "setup" || campaignA.GMID != operatorID || campaignA.Revision != 1 {
		t.Fatalf("created setup campaign = %#v", campaignA)
	}
	castRec := request(http.MethodGet, "/api/scheduler/campaigns/"+campaignA.ID+"/cast", "", "")
	if castRec.Code != http.StatusOK {
		t.Fatalf("cast read status=%d body=%s", castRec.Code, castRec.Body.String())
	}
	var cast []scheduleCastMember
	if err := json.NewDecoder(castRec.Body).Decode(&cast); err != nil {
		t.Fatal(err)
	}
	if len(cast) != 1 || !cast[0].IsGM || cast[0].DiscordID == nil || *cast[0].DiscordID != operatorID {
		t.Fatalf("GM cast not aligned = %#v", cast)
	}
	playerRec := request(http.MethodPost, "/api/scheduler/campaigns/"+campaignA.ID+"/cast", "1",
		`{"character":"Player","discordId":"`+playerID+`","revision":1}`)
	if playerRec.Code != http.StatusCreated {
		t.Fatalf("player cast status=%d body=%s", playerRec.Code, playerRec.Body.String())
	}
	var playerCast scheduleCastResult
	if err := json.NewDecoder(playerRec.Body).Decode(&playerCast); err != nil {
		t.Fatal(err)
	}
	revision := playerCast.Revision
	if revision != 2 {
		t.Fatalf("cast revision = %d", revision)
	}

	// Same text channels are allowed while the voice route stays distinct.
	revision = patchRevision(patchSettings(campaignA.ID, "2", folderALabel))
	if revision != 3 {
		t.Fatalf("settings revision = %d", revision)
	}
	var workerID, folderID string
	if err := store.DB.QueryRowContext(ctx,
		`select worker_id, folder_id from campaign where id = $1`, campaignA.ID,
	).Scan(&workerID, &folderID); err != nil {
		t.Fatal(err)
	}
	if workerID != campaignWorkerID || folderID != folderAID {
		t.Fatalf("campaign binding = %s/%s", workerID, folderID)
	}

	campaignB := createCampaign("Hosted Readiness B")
	expectConflict(patchSettings(campaignB.ID, "1", folderALabel), "folder_conflict")
	if rec := patchSettings(campaignB.ID, "1", "Other"); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unapproved folder binding status=%d body=%s", rec.Code, rec.Body.String())
	}
	revisionB := patchRevision(patchSettings(campaignB.ID, "1", folderBLabel))
	if revisionB != 2 {
		t.Fatalf("campaign B revision = %d", revisionB)
	}

	tomorrow := time.Now().UTC().AddDate(0, 0, 1).Format("2006-01-02")
	ruleBody := `{"effective":"` + tomorrow + `","firstDate":"` + tomorrow + `",` +
		`"localTime":"19:00","timezone":"UTC","honorsDst":false,"duration":60,"pattern":"weekly"}`
	ruleRec := request(http.MethodPut, "/api/scheduler/campaigns/"+campaignA.ID+"/rules", "3", ruleBody)
	if ruleRec.Code != http.StatusOK {
		t.Fatalf("rule status=%d body=%s", ruleRec.Code, ruleRec.Body.String())
	}
	var ruleResult struct {
		Revision int64 `json:"revision"`
	}
	if err := json.NewDecoder(ruleRec.Body).Decode(&ruleResult); err != nil {
		t.Fatal(err)
	}
	revision = ruleResult.Revision
	if revision != 4 {
		t.Fatalf("rule revision = %d", revision)
	}
	if rec := heartbeat(folderAID, folderALabel); rec.Code != http.StatusNoContent {
		t.Fatalf("pre-launch heartbeat status=%d body=%s", rec.Code, rec.Body.String())
	}
	launch := request(http.MethodPost, "/api/scheduler/campaigns/"+campaignA.ID+"/status", "4", `{"action":"launch"}`)
	if launch.Code != http.StatusOK {
		t.Fatalf("launch status=%d body=%s", launch.Code, launch.Body.String())
	}
	var active scheduleCampaign
	if err := json.NewDecoder(launch.Body).Decode(&active); err != nil {
		t.Fatal(err)
	}
	if active.Status != "active" || active.Revision != 5 {
		t.Fatalf("launched campaign = %#v", active)
	}

	pause := request(http.MethodPost, "/api/scheduler/campaigns/"+campaignA.ID+"/status", "5", `{"action":"pause"}`)
	if pause.Code != http.StatusOK {
		t.Fatalf("pause status=%d body=%s", pause.Code, pause.Body.String())
	}
	var paused scheduleCampaign
	if err := json.NewDecoder(pause.Body).Decode(&paused); err != nil {
		t.Fatal(err)
	}
	if paused.Status != "paused" || paused.Revision != 6 {
		t.Fatalf("paused campaign = %#v", paused)
	}

	if _, err := store.DB.ExecContext(ctx,
		`update worker set last_seen = now() - interval '1 minute' where id = $1`,
		campaignWorkerID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB.ExecContext(ctx,
		`update worker_folder set seen_at = now() - interval '1 minute'
		where worker_id = $1 and id = $2`,
		campaignWorkerID, folderAID); err != nil {
		t.Fatal(err)
	}
	expectConflict(request(http.MethodPost, "/api/scheduler/campaigns/"+campaignA.ID+"/status", "6", `{"action":"activate"}`), "worker_offline")
	if rec := heartbeat(folderAID, folderALabel); rec.Code != http.StatusNoContent {
		t.Fatalf("recovery heartbeat status=%d body=%s", rec.Code, rec.Body.String())
	}
	activate := request(http.MethodPost, "/api/scheduler/campaigns/"+campaignA.ID+"/status", "6", `{"action":"activate"}`)
	if activate.Code != http.StatusOK {
		t.Fatalf("activate status=%d body=%s", activate.Code, activate.Body.String())
	}
	var reactivated scheduleCampaign
	if err := json.NewDecoder(activate.Body).Decode(&reactivated); err != nil {
		t.Fatal(err)
	}
	if reactivated.Status != "active" || reactivated.Revision != 7 {
		t.Fatalf("reactivated campaign = %#v", reactivated)
	}
}
