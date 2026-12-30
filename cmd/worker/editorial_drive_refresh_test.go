// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	driveRefreshTestClientIDEnv     = "LEDGER_TEST_EDITORIAL_DRIVE_CLIENT_ID"
	driveRefreshTestClientSecretEnv = "LEDGER_TEST_EDITORIAL_DRIVE_CLIENT_SECRET"
	driveRefreshTestTokenEnv        = "LEDGER_TEST_EDITORIAL_DRIVE_REFRESH_TOKEN"
	driveRefreshTestClientID        = "test-client-id"
	driveRefreshTestClientSecret    = "test-client-secret"
	driveRefreshTestRefreshToken    = "test-refresh-token"
	driveRefreshTestReadOnlyScope   = "https://www.googleapis.com/auth/drive.readonly"
)

func driveRefreshTestClock(t *testing.T) *time.Time {
	t.Helper()
	managedDriveTokenMu.Lock()
	managedDriveTokenCache = managedDriveTokenCacheEntry{}
	managedDriveTokenMu.Unlock()
	oldNow := managedDriveNow
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	managedDriveNow = func() time.Time { return now }
	t.Cleanup(func() {
		managedDriveNow = oldNow
		managedDriveTokenMu.Lock()
		managedDriveTokenCache = managedDriveTokenCacheEntry{}
		managedDriveTokenMu.Unlock()
	})
	return &now
}

func driveRefreshTestConfig() *managedDriveConfig {
	return &managedDriveConfig{
		FolderID: driveTestFolderID,
		Refresh: &managedDriveRefreshConfig{
			ClientIDEnv:     driveRefreshTestClientIDEnv,
			ClientSecretEnv: driveRefreshTestClientSecretEnv,
			RefreshTokenEnv: driveRefreshTestTokenEnv,
		},
	}
}

func driveRefreshTestSetEnv(t *testing.T) {
	t.Helper()
	t.Setenv(driveRefreshTestClientIDEnv, driveRefreshTestClientID)
	t.Setenv(driveRefreshTestClientSecretEnv, driveRefreshTestClientSecret)
	t.Setenv(driveRefreshTestTokenEnv, driveRefreshTestRefreshToken)
}

func driveRefreshTestTokenBody(token string, expiresIn int, scope string) string {
	body := `{"access_token":` + strconv.Quote(token) + `,"expires_in":` + strconv.Itoa(expiresIn) + `,"token_type":"Bearer"`
	if scope != "" {
		body += `,"scope":` + strconv.Quote(scope)
	}
	return body + `}`
}

func driveRefreshTestCheckTokenRequest(t *testing.T, r *http.Request) bool {
	t.Helper()
	ok := true
	if r.Method != http.MethodPost {
		t.Errorf("token method = %q, want POST", r.Method)
		ok = false
	}
	if r.URL.Path != "/token" {
		t.Errorf("token path = %q, want /token", r.URL.Path)
		ok = false
	}
	if got := r.Header.Get("Content-Type"); got != "application/x-www-form-urlencoded" {
		t.Errorf("token content type = %q", got)
		ok = false
	}
	if got := r.Header.Get("Accept"); got != "application/json" {
		t.Errorf("token accept = %q", got)
		ok = false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 4097))
	if err != nil || len(body) > 4096 {
		t.Errorf("token body unreadable or oversized")
		return false
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		t.Errorf("token form invalid: %v", err)
		return false
	}
	want := map[string]string{
		"grant_type":    "refresh_token",
		"client_id":     driveRefreshTestClientID,
		"client_secret": driveRefreshTestClientSecret,
		"refresh_token": driveRefreshTestRefreshToken,
	}
	if len(form) != len(want) {
		t.Errorf("token form fields = %v", form)
		ok = false
	}
	for key, value := range want {
		if got := form.Get(key); got != value {
			t.Errorf("token form %s = %q", key, got)
			ok = false
		}
	}
	return ok
}

func TestManagedDriveRefreshConfigValidation(t *testing.T) {
	var cfg managedDriveConfig
	raw := `{"folderId":"folder_1","refresh":{"clientIdEnv":"` + driveRefreshTestClientIDEnv +
		`","clientSecretEnv":"` + driveRefreshTestClientSecretEnv +
		`","refreshTokenEnv":"` + driveRefreshTestTokenEnv + `"}}`
	if err := strictEditorialJSON([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.validConfig() || cfg.TokenEnv != "" || cfg.Refresh == nil ||
		cfg.Refresh.ClientIDEnv != driveRefreshTestClientIDEnv ||
		cfg.Refresh.ClientSecretEnv != driveRefreshTestClientSecretEnv ||
		cfg.Refresh.RefreshTokenEnv != driveRefreshTestTokenEnv {
		t.Fatalf("config = %+v", cfg)
	}

	invalidJSON := []string{
		`{"folderId":"folder_1","tokenEnv":"TOKEN","refresh":{"clientIdEnv":"A","clientSecretEnv":"B","refreshTokenEnv":"C"}}`,
		`{"folderId":"folder_1","refresh":{"clientIdEnv":"A","clientSecretEnv":"A","refreshTokenEnv":"C"}}`,
		`{"folderId":"folder_1","refresh":{"clientIdEnv":"A","clientSecretEnv":"B","refreshTokenEnv":"B"}}`,
		`{"folderId":"folder_1","refresh":{"clientIdEnv":"BAD-NAME","clientSecretEnv":"B","refreshTokenEnv":"C"}}`,
		`{"folderId":"folder_1","refresh":{"clientIdEnv":"A","clientSecretEnv":"B"}}`,
	}
	for _, raw := range invalidJSON {
		var invalid managedDriveConfig
		if err := strictEditorialJSON([]byte(raw), &invalid); err != nil {
			t.Fatalf("expected JSON parse for %s: %v", raw, err)
		}
		if invalid.validConfig() {
			t.Fatalf("invalid refresh config accepted: %+v", invalid)
		}
	}
	if err := strictEditorialJSON([]byte(`{"folderId":"folder_1","refresh":{"clientIdEnv":"A","clientSecretEnv":"B","refreshTokenEnv":"C","extra":true}}`), &cfg); err == nil {
		t.Fatal("unknown refresh field must be rejected")
	}
}

func TestManagedDriveRefreshTokenGrantReuseAndExpiry(t *testing.T) {
	clock := driveRefreshTestClock(t)
	driveRefreshTestSetEnv(t)
	data := driveTestArchive()
	sum := driveTestSHA256(data)
	file := driveTestFileJSON(t, driveTestFileID, driveTestRevisionID, driveTestFolderID, managedDriveZipMIME, strconv.Itoa(len(data)), sum)
	var tokenCalls, listCalls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			if !driveRefreshTestCheckTokenRequest(t, r) {
				http.Error(w, "bad token request", http.StatusBadRequest)
				return
			}
			call := tokenCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(driveRefreshTestTokenBody("fresh-token-"+strconv.FormatInt(call, 10), 120, driveRefreshTestReadOnlyScope)))
		case "/files":
			if r.Method != http.MethodGet {
				t.Errorf("list method = %q", r.Method)
				http.Error(w, "bad list", http.StatusBadRequest)
				return
			}
			wantToken := "fresh-token-" + strconv.FormatInt(tokenCalls.Load(), 10)
			if got := r.Header.Get("Authorization"); got != "Bearer "+wantToken {
				t.Errorf("authorization = %q, want Bearer %s", got, wantToken)
				http.Error(w, "bad auth", http.StatusUnauthorized)
				return
			}
			listCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(driveTestListBody(t, "", file)))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv(managedDriveTestOriginEnv, server.URL)
	t.Setenv(managedDriveTokenOriginEnv, server.URL)

	cfg := driveRefreshTestConfig()
	// Config validation may obtain a token; every subsequent valid copy reuses it.
	if token, err := cfg.validate(); err != nil || token != "fresh-token-1" {
		t.Fatalf("validate token = %q, err = %v", token, err)
	}
	copyCfg := *cfg
	files, err := copyCfg.list(nil)
	if err != nil || len(files) != 1 || files[0].SHA256 != sum {
		t.Fatalf("first list files = %+v, err = %v", files, err)
	}
	if tokenCalls.Load() != 1 || listCalls.Load() != 1 {
		t.Fatalf("after first use token calls = %d, list calls = %d", tokenCalls.Load(), listCalls.Load())
	}

	// Still valid one second before the expiry-skew boundary.
	*clock = clock.Add(59 * time.Second)
	if _, err := cfg.list(nil); err != nil {
		t.Fatalf("reused list: %v", err)
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("valid cached token refetched: %d", tokenCalls.Load())
	}

	// Within one minute of expiry the token must be refreshed.
	*clock = clock.Add(2 * time.Second)
	if token, err := cfg.validate(); err != nil || token != "fresh-token-2" {
		t.Fatalf("refreshed token = %q, err = %v", token, err)
	}
	if _, err := cfg.list(nil); err != nil {
		t.Fatalf("second list: %v", err)
	}
	if tokenCalls.Load() != 2 || listCalls.Load() != 3 {
		t.Fatalf("after expiry token calls = %d, list calls = %d", tokenCalls.Load(), listCalls.Load())
	}
}

func TestManagedDriveRefreshRejectsRedirectAndWriteScope(t *testing.T) {
	clock := driveRefreshTestClock(t)
	driveRefreshTestSetEnv(t)
	var targetHits atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		_, _ = w.Write([]byte(driveRefreshTestTokenBody("redirected-token", 120, driveRefreshTestReadOnlyScope)))
	}))
	t.Cleanup(target.Close)
	t.Run("redirect", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL+"/token", http.StatusFound)
		}))
		t.Cleanup(server.Close)
		t.Setenv(managedDriveTokenOriginEnv, server.URL)
		if token, err := driveRefreshTestConfig().validate(); err == nil || token != "" {
			t.Fatalf("redirect token = %q, err = %v", token, err)
		}
		if targetHits.Load() != 0 {
			t.Fatal("redirect target reached")
		}
		*clock = clock.Add(time.Second)
	})
	t.Run("write scope", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(driveRefreshTestTokenBody("write-scope-token", 120, driveRefreshTestReadOnlyScope+" https://www.googleapis.com/auth/drive")))
		}))
		t.Cleanup(server.Close)
		t.Setenv(managedDriveTokenOriginEnv, server.URL)
		if token, err := driveRefreshTestConfig().validate(); err == nil || token != "" {
			t.Fatalf("write scope token = %q, err = %v", token, err)
		}
		*clock = clock.Add(time.Second)
	})
	t.Run("invalid test origin", func(t *testing.T) {
		t.Setenv(managedDriveTokenOriginEnv, "https://oauth2.googleapis.com")
		if token, err := driveRefreshTestConfig().validate(); err == nil || token != "" {
			t.Fatalf("invalid origin token = %q, err = %v", token, err)
		}
	})
}

func TestManagedDriveRefreshResponseLimitsAndRedactedErrors(t *testing.T) {
	driveRefreshTestClock(t)
	driveRefreshTestSetEnv(t)
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"non-200", http.StatusUnauthorized, driveRefreshTestTokenBody("token", 120, driveRefreshTestReadOnlyScope)},
		{"missing token", http.StatusOK, `{"expires_in":120,"token_type":"Bearer"}`},
		{"wrong token type", http.StatusOK, `{"access_token":"token","expires_in":120,"token_type":"mac"}`},
		{"zero expires", http.StatusOK, `{"access_token":"token","expires_in":0,"token_type":"Bearer"}`},
		{"oversized expires", http.StatusOK, `{"access_token":"token","expires_in":86401,"token_type":"Bearer"}`},
		{"unknown field", http.StatusOK, `{"access_token":"token","expires_in":120,"token_type":"Bearer","extra":true}`},
		{"oversized body", http.StatusOK, `{"access_token":"` + strings.Repeat("a", managedDriveTokenResponseLimit) + `"}`},
		{"whitespace token", http.StatusOK, driveRefreshTestTokenBody("bad token", 120, driveRefreshTestReadOnlyScope)},
		{"write scope", http.StatusOK, driveRefreshTestTokenBody("token", 120, "https://www.googleapis.com/auth/drive.file")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(server.Close)
			t.Setenv(managedDriveTokenOriginEnv, server.URL)
			token, err := driveRefreshTestConfig().validate()
			if err == nil || token != "" {
				t.Fatalf("token = %q, err = %v", token, err)
			}
			for _, secret := range []string{driveRefreshTestClientSecret, driveRefreshTestRefreshToken, "private-token"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked secret %q: %v", secret, err)
				}
			}
		})
	}
	t.Run("missing credentials", func(t *testing.T) {
		t.Setenv(driveRefreshTestClientIDEnv, "")
		t.Setenv(driveRefreshTestClientSecretEnv, "")
		t.Setenv(driveRefreshTestTokenEnv, "")
		if token, err := driveRefreshTestConfig().validate(); err == nil || token != "" {
			t.Fatalf("missing creds token = %q, err = %v", token, err)
		}
	})
}

func TestManagedDriveRefreshNoStdout(t *testing.T) {
	driveRefreshTestClock(t)
	driveRefreshTestSetEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			if !driveRefreshTestCheckTokenRequest(t, r) {
				http.Error(w, "bad token request", http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(driveRefreshTestTokenBody("quiet-token", 120, driveRefreshTestReadOnlyScope)))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(driveTestListBody(t, "")))
	}))
	t.Cleanup(server.Close)
	t.Setenv(managedDriveTestOriginEnv, server.URL)
	t.Setenv(managedDriveTokenOriginEnv, server.URL)

	oldStdout := os.Stdout
	readEnd, writeEnd, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writeEnd
	restored := false
	restoreStdout := func() {
		if !restored {
			os.Stdout = oldStdout
			restored = true
		}
	}
	defer func() {
		restoreStdout()
		_ = writeEnd.Close()
		_ = readEnd.Close()
	}()

	cfg := driveRefreshTestConfig()
	_, listErr := cfg.list(nil)
	restoreStdout()
	_ = writeEnd.Close()
	output, readErr := io.ReadAll(readEnd)
	if listErr != nil || readErr != nil || len(output) != 0 {
		t.Fatalf("list: %v, read: %v, stdout = %q", listErr, readErr, output)
	}
}
