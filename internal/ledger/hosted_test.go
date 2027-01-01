// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestValidateHostedRootMarker(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := validateRootFor(root, "hosted-test", true); err == nil {
		t.Fatal("missing hosted marker accepted")
	}
	marker := filepath.Join(root, hostedMarkerName)
	if err := os.WriteFile(marker, []byte("hosted-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := validateRootFor(root, "hosted-test", true); err != nil || got != root {
		t.Fatalf("valid hosted root = %q, %v", got, err)
	}
	if _, err := validateRootFor(root, "hosted-other", true); err == nil {
		t.Fatal("mismatched hosted marker accepted")
	}
	if err := os.Chmod(marker, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := validateRootFor(root, "hosted-test", true); err == nil {
		t.Fatal("non-owner-only hosted marker accepted")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, markerName), []byte("hosted-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := validateRootFor(root, "hosted-test", true); err == nil {
		t.Fatal("synthetic marker accepted for hosted root")
	}
	if err := os.Symlink(filepath.Join(root, markerName), marker); err != nil {
		t.Fatal(err)
	}
	if _, err := validateRootFor(root, "hosted-test", true); err == nil {
		t.Fatal("symlink hosted marker accepted")
	}
}

func TestHostedEnvironmentValidation(t *testing.T) {
	ctx := context.Background()
	if _, err := OpenHosted(ctx, "/nonexistent", "synthetic-test", "ledger", false); err == nil {
		t.Fatal("OpenHosted accepted synthetic environment")
	}
	if _, err := OpenHosted(ctx, "/nonexistent", "hosted-Bad", "ledger", false); err == nil {
		t.Fatal("OpenHosted accepted invalid hosted environment")
	}
	if _, err := Open(ctx, "/nonexistent", "hosted-test", "ledger", false); err == nil {
		t.Fatal("Open accepted hosted environment")
	}
	for _, valid := range []string{"hosted-a", "hosted-abc-123"} {
		if !hostedEnvironmentPattern.MatchString(valid) {
			t.Fatalf("hostedEnvironmentPattern rejected %q", valid)
		}
	}
	for _, invalid := range []string{"", "hosted-", "hosted-A", "hosted-a_b", "synthetic-a"} {
		if hostedEnvironmentPattern.MatchString(invalid) {
			t.Fatalf("hostedEnvironmentPattern accepted %q", invalid)
		}
	}
}

func TestGrantOperatorValidation(t *testing.T) {
	ctx := context.Background()
	if err := GrantOperator(ctx, nil, "123456789012345678"); err == nil {
		t.Fatal("GrantOperator accepted nil store")
	}
	synthetic := &Store{DB: &sql.DB{}, Hosted: false}
	if err := GrantOperator(ctx, synthetic, "123456789012345678"); err == nil {
		t.Fatal("GrantOperator accepted synthetic store")
	}
	hosted := &Store{DB: &sql.DB{}, Hosted: true}
	for _, bad := range []string{"", "0", "0123456789", "-1", "123abc", "+123"} {
		if err := GrantOperator(ctx, hosted, bad); err == nil {
			t.Fatalf("GrantOperator accepted Discord ID %q", bad)
		}
	}
	if !ValidDiscordID("123456789012345678") {
		t.Fatal("ValidDiscordID rejected canonical snowflake")
	}
	if ValidDiscordID("0123456789") {
		t.Fatal("ValidDiscordID accepted leading zero")
	}
}

func TestHostedStoreIntegration(t *testing.T) {
	if os.Getenv("LEDGER_HOSTED_TEST") != "1" {
		t.Skip("set LEDGER_HOSTED_TEST=1 to run hosted PostgreSQL integration test")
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
	var accounts, grants int
	if err := store.DB.QueryRowContext(ctx, `select count(*) from account where id = 'fixture-operator'`).Scan(&accounts); err != nil {
		t.Fatal(err)
	}
	if err := store.DB.QueryRowContext(ctx, `select count(*) from operator_grant where account_id = 'fixture-operator'`).Scan(&grants); err != nil {
		t.Fatal(err)
	}
	if accounts != 0 || grants != 0 {
		t.Fatalf("fresh hosted bootstrap retained fixture account=%d grant=%d", accounts, grants)
	}
	const discordID = "123456789012345678"
	for i := 0; i < 2; i++ {
		if err := GrantOperator(ctx, store, discordID); err != nil {
			t.Fatalf("GrantOperator run %d: %v", i+1, err)
		}
	}
	if err := store.DB.QueryRowContext(ctx, `select count(*) from account where id = $1`, discordID).Scan(&accounts); err != nil {
		t.Fatal(err)
	}
	if err := store.DB.QueryRowContext(ctx, `select count(*) from operator_grant where account_id = $1`, discordID).Scan(&grants); err != nil {
		t.Fatal(err)
	}
	if accounts != 1 || grants != 1 {
		t.Fatalf("GrantOperator idempotent account=%d grant=%d", accounts, grants)
	}
	hostedAcceptance(t, ctx, store, root, environment, role)
}

func hostedAcceptance(t *testing.T, ctx context.Context, store *Store, root, environment, role string) {
	t.Helper()
	const (
		origin           = "https://ledger.example.test"
		clientID         = "synthetic-client-id"
		clientSecret     = "synthetic-client-secret"
		operatorID       = "123456789012345678"
		outsiderID       = "234567890123456789"
		operatorCode     = "synthetic-operator-code"
		outsiderCode     = "synthetic-outsider-code"
		operatorToken    = "synthetic-operator-token"
		outsiderToken    = "synthetic-outsider-token"
		operatorUserJSON = `{"id":"123456789012345678","username":"synthetic_operator","discriminator":"0","global_name":"Synthetic Operator","avatar":"00000000000000000000000000000000","avatar_decoration_data":null,"bot":false,"system":false,"mfa_enabled":true,"banner":null,"accent_color":null,"locale":"en-US","verified":true,"email":null,"flags":0,"premium_type":0,"public_flags":0}`
		outsiderUserJSON = `{"id":"234567890123456789","username":"synthetic_outsider","discriminator":"0","global_name":null,"avatar":null,"avatar_decoration_data":null,"bot":false,"system":false,"mfa_enabled":false,"banner":null,"accent_color":null,"locale":"en-US","verified":false,"email":null,"flags":0,"premium_type":0,"public_flags":0}`
	)
	oldHTTP := oauthHTTP
	defer func() { oauthHTTP = oldHTTP }()
	tokens := map[string]string{operatorCode: operatorToken, outsiderCode: outsiderToken}
	var tokenCalls, userCalls int
	oauthHTTP = &http.Client{
		Transport: hostedOAuthRoundTrip(func(req *http.Request) (*http.Response, error) {
			if req.URL.Scheme != "https" || req.URL.Host != "discord.com" {
				return nil, errors.New("unexpected OAuth origin")
			}
			switch {
			case req.Method == http.MethodPost && req.URL.Path == "/api/oauth2/token":
				tokenCalls++
				raw, err := io.ReadAll(req.Body)
				if err != nil {
					return nil, err
				}
				form, err := url.ParseQuery(string(raw))
				if err != nil {
					return nil, err
				}
				token, ok := tokens[form.Get("code")]
				if !ok || form.Get("grant_type") != "authorization_code" ||
					form.Get("redirect_uri") != origin+"/auth/callback" ||
					form.Get("client_id") != clientID || form.Get("client_secret") != clientSecret {
					return nil, errors.New("invalid token request")
				}
				return hostedOAuthResponse(http.StatusOK,
					`{"access_token":"`+token+`","token_type":"Bearer","expires_in":604800,"scope":"identify"}`), nil
			case req.Method == http.MethodGet && req.URL.Path == "/api/users/@me":
				userCalls++
				switch req.Header.Get("Authorization") {
				case "Bearer " + operatorToken:
					return hostedOAuthResponse(http.StatusOK, operatorUserJSON), nil
				case "Bearer " + outsiderToken:
					return hostedOAuthResponse(http.StatusOK, outsiderUserJSON), nil
				default:
					return nil, errors.New("invalid user authorization")
				}
			default:
				return nil, errors.New("unexpected OAuth request")
			}
		}),
		CheckRedirect: oldHTTP.CheckRedirect,
	}

	app := &App{
		Store:        store,
		Origin:       origin,
		Assets:       fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}},
		DiscordOAuth: &DiscordOAuthConfig{ClientID: clientID, ClientSecret: clientSecret},
	}
	handler, err := app.Handler()
	if err != nil {
		t.Fatalf("hosted Handler: %v", err)
	}
	login := func(code string) *http.Cookie {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, origin+"/auth/login", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("login status = %d body=%s", rec.Code, rec.Body.String())
		}
		location, err := url.Parse(rec.Header().Get("Location"))
		if err != nil || location.Scheme != "https" || location.Host != "discord.com" || location.Path != "/oauth2/authorize" {
			t.Fatalf("login redirect = %q, %v", rec.Header().Get("Location"), err)
		}
		query := location.Query()
		state := query.Get("state")
		if state == "" || query.Get("response_type") != "code" || query.Get("client_id") != clientID ||
			query.Get("redirect_uri") != origin+"/auth/callback" || query.Get("scope") != "identify" {
			t.Fatalf("authorize query = %q", location.RawQuery)
		}
		var stateCookie *http.Cookie
		for _, c := range rec.Result().Cookies() {
			if c.Name == stateCookieName {
				stateCookie = c
			}
		}
		if stateCookie == nil || stateCookie.Value != state || !stateCookie.Secure || !stateCookie.HttpOnly {
			t.Fatalf("state cookie = %#v", stateCookie)
		}
		callbackURL := origin + "/auth/callback?" + url.Values{"state": {state}, "code": {code}}.Encode()
		callback := func() *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, callbackURL, nil)
			req.AddCookie(stateCookie)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			return rec
		}
		cbRec := callback()
		if cbRec.Code != http.StatusSeeOther || cbRec.Header().Get("Location") != origin+"/" {
			t.Fatalf("callback status=%d location=%q body=%s", cbRec.Code, cbRec.Header().Get("Location"), cbRec.Body.String())
		}
		var session *http.Cookie
		stateDeletedSecure := false
		for _, c := range cbRec.Result().Cookies() {
			switch c.Name {
			case sessionCookie:
				session = c
			case stateCookieName:
				if c.MaxAge < 0 {
					stateDeletedSecure = c.Secure
				}
			}
		}
		if session == nil || session.Value == "" || !session.Secure || !session.HttpOnly {
			t.Fatalf("session cookie = %#v", session)
		}
		if !stateDeletedSecure {
			t.Fatal("callback state cookie deletion not Secure")
		}
		beforeTokens, beforeUsers := tokenCalls, userCalls
		replay := callback()
		if replay.Code != http.StatusBadRequest {
			t.Fatalf("replayed callback status = %d body=%s", replay.Code, replay.Body.String())
		}
		if tokenCalls != beforeTokens || userCalls != beforeUsers {
			t.Fatal("replayed callback reached OAuth provider")
		}
		return session
	}
	type meResponse struct {
		Account struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Operator bool   `json:"operator"`
		} `json:"account"`
		Operator  bool   `json:"operator"`
		LiveGrant bool   `json:"liveGrant"`
		CSRF      string `json:"csrf"`
	}
	getMe := func(session *http.Cookie) meResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, origin+"/api/me", nil)
		req.AddCookie(session)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("me status = %d body=%s", rec.Code, rec.Body.String())
		}
		var me meResponse
		if err := json.NewDecoder(rec.Body).Decode(&me); err != nil {
			t.Fatal(err)
		}
		return me
	}
	request := func(method, path string, session *http.Cookie, csrf, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, origin+path, strings.NewReader(body))
		if session != nil {
			req.AddCookie(session)
		}
		req.Header.Set("Origin", origin)
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	operatorSession := login(operatorCode)
	operatorMe := getMe(operatorSession)
	if !operatorMe.Operator || !operatorMe.LiveGrant || operatorMe.Account.ID != operatorID ||
		operatorMe.Account.Name != "Synthetic Operator" || operatorMe.CSRF == "" {
		t.Fatalf("operator me = %#v", operatorMe)
	}
	outsiderSession := login(outsiderCode)
	outsiderMe := getMe(outsiderSession)
	if outsiderMe.Operator || outsiderMe.LiveGrant || outsiderMe.Account.ID != outsiderID || outsiderMe.CSRF == "" {
		t.Fatalf("outsider me = %#v", outsiderMe)
	}
	if tokenCalls != 2 || userCalls != 2 {
		t.Fatalf("OAuth calls token=%d user=%d", tokenCalls, userCalls)
	}

	campaignBody := `{"name":"Synthetic Schedule","shortName":"Synth","system":"Fixture System","description":"Synthetic fixture","startNumber":1}`
	if rec := request(http.MethodPost, "/api/scheduler/campaigns", operatorSession, "", campaignBody); rec.Code != http.StatusForbidden {
		t.Fatalf("create without CSRF status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := request(http.MethodPost, "/api/scheduler/campaigns", operatorSession, "wrong-csrf", campaignBody); rec.Code != http.StatusForbidden {
		t.Fatalf("create with wrong CSRF status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := request(http.MethodPost, "/api/scheduler/campaigns", outsiderSession, outsiderMe.CSRF, campaignBody); rec.Code != http.StatusForbidden {
		t.Fatalf("outsider schedule create status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := request(http.MethodGet, "/api/scheduler/campaigns", outsiderSession, "", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("outsider schedule list status = %d body=%s", rec.Code, rec.Body.String())
	}
	createdRec := request(http.MethodPost, "/api/scheduler/campaigns", operatorSession, operatorMe.CSRF, campaignBody)
	if createdRec.Code != http.StatusCreated {
		t.Fatalf("operator schedule create status = %d body=%s", createdRec.Code, createdRec.Body.String())
	}
	var created scheduleCampaign
	if err := json.NewDecoder(createdRec.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.Name != "Synthetic Schedule" || created.System != "Fixture System" ||
		created.GMID != operatorID || created.Status != "setup" || created.Revision != 1 {
		t.Fatalf("created schedule = %#v", created)
	}

	if err := store.DB.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenHosted(ctx, root, environment, role, false)
	if err != nil {
		t.Fatalf("OpenHosted serving reopen: %v", err)
	}
	app.Store = reopened
	handler, err = app.Handler()
	if err != nil {
		t.Fatalf("hosted Handler after reopen: %v", err)
	}
	readRec := request(http.MethodGet, "/api/scheduler/campaigns/"+created.ID, operatorSession, "", "")
	if readRec.Code != http.StatusOK {
		t.Fatalf("schedule read after reopen status = %d body=%s", readRec.Code, readRec.Body.String())
	}
	var restored scheduleCampaign
	if err := json.NewDecoder(readRec.Body).Decode(&restored); err != nil {
		t.Fatal(err)
	}
	if restored != created {
		t.Fatalf("schedule after reopen = %#v, want %#v", restored, created)
	}
	if err := reopened.DB.Close(); err != nil {
		t.Fatal(err)
	}
}
