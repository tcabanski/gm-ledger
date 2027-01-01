// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestValidateHostedOrigin(t *testing.T) {
	valid := map[string]string{
		"https://ledger.example.test":      "ledger.example.test",
		"https://ledger.example.test:8443": "ledger.example.test:8443",
	}
	for raw, want := range valid {
		host, err := ValidateHostedOrigin(raw)
		if err != nil || host != want {
			t.Fatalf("ValidateHostedOrigin(%q) = %q, %v; want %q", raw, host, err, want)
		}
	}
	invalid := []string{
		"",
		"http://ledger.example.test",
		"HTTPS://ledger.example.test",
		"https://Ledger.example.test",
		"https://localhost",
		"https://127.0.0.1",
		"https://[::1]",
		"https://user@ledger.example.test",
		"https://user:pass@ledger.example.test",
		"https://ledger.example.test/",
		"https://ledger.example.test/path",
		"https://ledger.example.test?x=1",
		"https://ledger.example.test#frag",
		"https://ledger.example.test:443",
		"https://ledger.example.test:0443",
		"https://ledger.example.test:0",
		"https://ledger.example.test:65536",
		"https://ledger.example.test:abc",
		"https://ledger.example.test.",
		"https://ledger..example.test",
		"https://-ledger.example.test",
		"https://ledger_.example.test",
	}
	for _, raw := range invalid {
		if host, err := ValidateHostedOrigin(raw); err == nil {
			t.Fatalf("ValidateHostedOrigin(%q) = %q, want error", raw, host)
		}
	}
}

func TestHostedHandlerConfigAndGuard(t *testing.T) {
	assets := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}}
	loopback := &App{
		Store:    &Store{},
		Origin:   "http://127.0.0.1:4100",
		Provider: "http://127.0.0.1:4101",
		Assets:   assets,
	}
	if _, err := loopback.Handler(); err != nil {
		t.Fatalf("loopback Handler: %v", err)
	}

	hostedApp := func() *App {
		return &App{
			Store:        &Store{},
			Origin:       "https://ledger.example.test",
			Assets:       assets,
			DiscordOAuth: &DiscordOAuthConfig{ClientID: "client-id", ClientSecret: "client-secret"},
		}
	}
	h, err := hostedApp().Handler()
	if err != nil {
		t.Fatalf("hosted Handler: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "https://ledger.example.test/health", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("hosted health status = %d", rec.Code)
	}
	if hsts := rec.Header().Get("Strict-Transport-Security"); !strings.Contains(hsts, "max-age=") {
		t.Fatalf("hosted HSTS = %q", hsts)
	}
	req = httptest.NewRequest(http.MethodGet, "https://evil.example.test/health", nil)
	req.Header.Set("X-Forwarded-Host", "ledger.example.test")
	req.Header.Set("X-Forwarded-Proto", "http")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("wrong host status = %d", rec.Code)
	}

	ported := hostedApp()
	ported.Origin = "https://ledger.example.test:8443"
	hp, err := ported.Handler()
	if err != nil {
		t.Fatalf("ported hosted Handler: %v", err)
	}
	req = httptest.NewRequest(http.MethodGet, "https://ledger.example.test:8443/health", nil)
	rec = httptest.NewRecorder()
	hp.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ported hosted health status = %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "https://ledger.example.test/health", nil)
	rec = httptest.NewRecorder()
	hp.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing port host status = %d", rec.Code)
	}

	bad := []func(*App){
		func(a *App) { a.Origin = "http://127.0.0.1:4100" },
		func(a *App) { a.Origin = "https://ledger.example.test/" },
		func(a *App) { a.Provider = "http://127.0.0.1:4101" },
		func(a *App) { a.Provider = "https://provider.example.test" },
		func(a *App) { a.DiscordPublicKey = "not-a-key" },
		func(a *App) { a.DiscordAppID = "123456789012345678" },
		func(a *App) { a.DiscordOAuth.ClientID = "" },
		func(a *App) { a.DiscordOAuth.ClientSecret = "" },
	}
	for i, mutate := range bad {
		a := hostedApp()
		mutate(a)
		if _, err := a.Handler(); err == nil {
			t.Fatalf("hosted bad config %d accepted", i)
		}
	}
	mixed := loopback
	mixed.DiscordOAuth = &DiscordOAuthConfig{ClientID: "client-id", ClientSecret: "client-secret"}
	if _, err := mixed.Handler(); err == nil {
		t.Fatal("mixed loopback and hosted config accepted")
	}
}

func TestHostedCookiesSecure(t *testing.T) {
	for _, secure := range []bool{false, true} {
		c := expiredCookie(stateCookieName, "/auth/callback", secure)
		if c.Secure != secure {
			t.Fatalf("expiredCookie secure = %v, want %v", c.Secure, secure)
		}
		rec := httptest.NewRecorder()
		http.SetCookie(rec, c)
		got := rec.Header().Get("Set-Cookie")
		if strings.Contains(got, "Secure") != secure {
			t.Fatalf("Set-Cookie %q secure=%v", got, secure)
		}
	}
	expires := time.Now().Add(time.Hour)
	for _, secure := range []bool{false, true} {
		rec := httptest.NewRecorder()
		setRotatedSessionCookie(rec, "token", expires, secure)
		got := rec.Header().Get("Set-Cookie")
		if strings.Contains(got, "Secure") != secure {
			t.Fatalf("rotated Set-Cookie %q secure=%v", got, secure)
		}
	}

	app := App{
		Store:        &Store{DB: &sql.DB{}},
		Origin:       "https://ledger.example.test",
		DiscordOAuth: &DiscordOAuthConfig{ClientID: "client-id", ClientSecret: "client-secret"},
	}
	req := httptest.NewRequest(http.MethodGet, "https://ledger.example.test/auth/callback?state=x&code=y", nil)
	rec := httptest.NewRecorder()
	app.callback(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("callback without cookie status = %d", rec.Code)
	}
	got := rec.Header().Get("Set-Cookie")
	if !strings.Contains(got, "ledger_oauth_state=") || !strings.Contains(got, "Secure") {
		t.Fatalf("callback delete cookie = %q", got)
	}

	req = httptest.NewRequest(http.MethodGet,
		"https://ledger.example.test/auth/callback?state=x&code="+strings.Repeat("c", maxOAuthCodeField+1), nil)
	rec = httptest.NewRecorder()
	app.callback(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized callback status = %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet,
		"https://ledger.example.test/auth/callback?state=x&code=y&pad="+strings.Repeat("z", maxOAuthCallbackQuery), nil)
	rec = httptest.NewRecorder()
	app.callback(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized callback query status = %d", rec.Code)
	}
}

type hostedOAuthRoundTrip func(*http.Request) (*http.Response, error)

func (f hostedOAuthRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func hostedOAuthResponse(code int, body string) *http.Response {
	return &http.Response{
		StatusCode: code,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestHostedDiscordOAuthFakeTransport(t *testing.T) {
	oldHTTP := oauthHTTP
	defer func() { oauthHTTP = oldHTTP }()
	if oldHTTP.CheckRedirect == nil {
		t.Fatal("oauthHTTP redirect policy missing")
	}
	if err := oldHTTP.CheckRedirect(&http.Request{}, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("oauthHTTP redirect error = %v", err)
	}

	cfg := &DiscordOAuthConfig{ClientID: "client-id", ClientSecret: "client-secret"}
	userBody := `{"id":"123456789012345678","username":"Fallback User","global_name":"Global User"}`
	oauthHTTP = &http.Client{
		Transport: hostedOAuthRoundTrip(func(req *http.Request) (*http.Response, error) {
			if req.URL.Scheme != "https" || req.URL.Host != "discord.com" {
				return nil, errors.New("unexpected OAuth origin")
			}
			switch {
			case req.Method == http.MethodPost && req.URL.Path == "/api/oauth2/token":
				raw, err := io.ReadAll(req.Body)
				if err != nil {
					t.Fatal(err)
				}
				form, err := url.ParseQuery(string(raw))
				if err != nil {
					t.Fatal(err)
				}
				if form.Get("grant_type") != "authorization_code" ||
					form.Get("code") != "auth-code" ||
					form.Get("redirect_uri") != "https://ledger.example.test/auth/callback" ||
					form.Get("client_id") != cfg.ClientID ||
					form.Get("client_secret") != cfg.ClientSecret {
					t.Fatalf("token form = %q", form.Encode())
				}
				return hostedOAuthResponse(http.StatusOK, `{"access_token":"discord-token"}`), nil
			case req.Method == http.MethodGet && req.URL.Path == "/api/users/@me":
				if req.Header.Get("Authorization") != "Bearer discord-token" {
					t.Fatalf("user authorization = %q", req.Header.Get("Authorization"))
				}
				return hostedOAuthResponse(http.StatusOK, userBody), nil
			default:
				return nil, errors.New("unexpected OAuth request")
			}
		}),
		CheckRedirect: oldHTTP.CheckRedirect,
	}
	token, err := exchangeDiscordCode(context.Background(), cfg, "auth-code",
		"https://ledger.example.test/auth/callback")
	if err != nil || token != "discord-token" {
		t.Fatalf("exchangeDiscordCode = %q, %v", token, err)
	}
	id, name, err := fetchDiscordUser(context.Background(), token)
	if err != nil || id != "123456789012345678" || name != "Global User" {
		t.Fatalf("fetchDiscordUser = %q, %q, %v", id, name, err)
	}

	userBody = `{"id":"123456789012345678","username":"Fallback User","global_name":null}`
	id, name, err = fetchDiscordUser(context.Background(), token)
	if err != nil || id != "123456789012345678" || name != "Fallback User" {
		t.Fatalf("fetchDiscordUser fallback = %q, %q, %v", id, name, err)
	}
	for _, badID := range []string{"", "0", "0123", "not-a-snowflake", "-1"} {
		userBody = `{"id":"` + badID + `","username":"Fallback User"}`
		if _, _, err := fetchDiscordUser(context.Background(), token); err == nil {
			t.Fatalf("fetchDiscordUser accepted snowflake %q", badID)
		}
	}
	userBody = `{"id":"123456789012345678","username":""}`
	if _, _, err := fetchDiscordUser(context.Background(), token); err == nil {
		t.Fatal("fetchDiscordUser accepted empty display name")
	}

	oauthHTTP.Transport = hostedOAuthRoundTrip(func(req *http.Request) (*http.Response, error) {
		return hostedOAuthResponse(http.StatusInternalServerError, `{"error":"bad"}`), nil
	})
	if _, err := exchangeDiscordCode(context.Background(), cfg, "auth-code",
		"https://ledger.example.test/auth/callback"); err == nil || strings.Contains(err.Error(), cfg.ClientSecret) {
		t.Fatalf("exchange error = %v", err)
	}
}
