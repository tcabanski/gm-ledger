// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func resolveTestRoot(t *testing.T, root string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(resolved, 0o700); err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestValidateHostedRoot(t *testing.T) {
	root := resolveTestRoot(t, t.TempDir())
	if _, err := validateHostedRoot(root, "hosted-test"); err == nil {
		t.Fatal("missing hosted marker accepted")
	}
	marker := filepath.Join(root, hostedMarkerName)
	if err := os.WriteFile(marker, []byte("hosted-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := validateHostedRoot(root, "hosted-test"); err != nil {
		t.Fatalf("valid hosted root rejected: %v", err)
	}
	if _, err := validateHostedRoot(root, "hosted-other"); err == nil {
		t.Fatal("mismatched hosted marker accepted")
	}
	if err := os.Chmod(marker, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := validateHostedRoot(root, "hosted-test"); err == nil {
		t.Fatal("non-owner-only hosted marker accepted")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, markerName), []byte("hosted-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := validateHostedRoot(root, "hosted-test"); err == nil {
		t.Fatal("synthetic marker accepted for hosted root")
	}
	if err := os.WriteFile(marker, []byte("hosted-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, markerName), marker); err != nil {
		t.Fatal(err)
	}
	if _, err := validateHostedRoot(root, "hosted-test"); err == nil {
		t.Fatal("symlink hosted marker accepted")
	}
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := validateHostedRoot(root, "hosted-test"); err == nil {
		t.Fatal("non-owner-only hosted root accepted")
	}
}

func TestLoadHostedWorkerTokenFile(t *testing.T) {
	root := resolveTestRoot(t, t.TempDir())
	path := filepath.Join(root, "worker-token")
	valid := strings.Repeat("a", 64)
	write := func(mode os.FileMode, data string) {
		t.Helper()
		if err := os.Chmod(path, 0o600); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	write(0o600, valid+"\n")
	if got, err := loadHostedWorkerTokenFile(path); err != nil || got != valid {
		t.Fatalf("load valid token = %q, %v", got, err)
	}
	write(0o644, valid)
	if _, err := loadHostedWorkerTokenFile(path); err == nil {
		t.Fatal("token with group/other mode accepted")
	}
	write(0o400, valid)
	if _, err := loadHostedWorkerTokenFile(path); err == nil {
		t.Fatal("token with non-0600 mode accepted")
	}
	for _, bad := range []string{"", strings.Repeat("A", 64), strings.Repeat("g", 64), valid[:63], valid + "0", " " + valid, valid + " "} {
		write(0o600, bad)
		if _, err := loadHostedWorkerTokenFile(path); err == nil {
			t.Fatalf("invalid token %q accepted", bad)
		} else if strings.Contains(err.Error(), valid) {
			t.Fatal("token error leaked file content")
		}
	}
	write(0o600, strings.Repeat("a", maxWorkerTokenFileSize))
	if _, err := loadHostedWorkerTokenFile(path); err == nil {
		t.Fatal("oversized token file accepted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target")
	if err := os.WriteFile(target, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, err := loadHostedWorkerTokenFile(path); err == nil {
		t.Fatal("symlink token accepted")
	}
	if _, err := loadHostedWorkerTokenFile("relative"); err == nil {
		t.Fatal("relative token path accepted")
	}
	if _, err := loadHostedWorkerTokenFile(root); err == nil {
		t.Fatal("directory token path accepted")
	}
}

func TestHostedRejectsSyntheticFeatureFlags(t *testing.T) {
	for _, name := range []string{
		"LEDGER_SYNTHETIC_EDITORIAL",
		"LEDGER_EDITORIAL_MODEL_SETTINGS",
		"LEDGER_EDITORIAL_PREFLIGHT",
		"LEDGER_EDITORIAL_MODEL_ENDPOINT",
		"LEDGER_EDITORIAL_CREDENTIAL_ENV",
		"LEDGER_EDITORIAL_DRIVE_TEST_ORIGIN",
		"LEDGER_EDITORIAL_DRIVE_TEST_TOKEN_ORIGIN",
		"LEDGER_WORKER_TOKEN",
		"LEDGER_M4_REHEARSAL",
		"LEDGER_M4_REHEARSAL_ENV",
		hostedTranscribeEnv,
		"LEDGER_PROVIDER_ORIGIN",
		"LEDGER_DISCORD_SYNTHETIC_PUBLIC_KEY",
		"LEDGER_DISCORD_SYNTHETIC_APP_ID",
	} {
		t.Run(name, func(t *testing.T) {
			clearWorkerHostedEnv(t)
			t.Setenv(name, "1")
			if err := runHosted(context.Background()); err == nil {
				t.Fatalf("hosted worker accepted %s", name)
			} else if !strings.Contains(err.Error(), name) {
				t.Fatalf("hosted rejection for %s = %v", name, err)
			}
		})
	}
}

func TestHostedManagedEditorialOptInValidation(t *testing.T) {
	for _, tc := range []struct {
		name, model, managed string
		want                 bool
		wantErr              string
	}{
		{"absent", "", "", false, ""},
		{"explicit pair", "1", "1", true, ""},
		{"model only", "1", "", false, "LEDGER_MANAGED_EDITORIAL"},
		{"managed only", "", "1", false, "LEDGER_MODEL_EDITORIAL"},
		{"invalid model", "true", "1", false, "LEDGER_MODEL_EDITORIAL"},
		{"invalid managed", "1", "true", false, "LEDGER_MANAGED_EDITORIAL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearWorkerHostedEnv(t)
			t.Setenv(modelEditorialFlagEnv, tc.model)
			t.Setenv(managedEditorialFlagEnv, tc.managed)
			got, err := hostedManagedOptIn()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("opt-in error = %v, want %s", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("opt-in = %v, %v", got, err)
			}
			if err := rejectHostedSyntheticEnv(); err != nil {
				t.Fatalf("reject valid opt-in = %v", err)
			}
		})
	}
}

func TestHostedManagedEditorialPairStillRejectsSyntheticAndMockDrive(t *testing.T) {
	for _, name := range []string{
		"LEDGER_SYNTHETIC_EDITORIAL",
		"LEDGER_EDITORIAL_DRIVE_TEST_ORIGIN",
		"LEDGER_EDITORIAL_DRIVE_TEST_TOKEN_ORIGIN",
	} {
		t.Run(name, func(t *testing.T) {
			clearWorkerHostedEnv(t)
			t.Setenv(modelEditorialFlagEnv, "1")
			t.Setenv(managedEditorialFlagEnv, "1")
			t.Setenv(name, "1")
			if err := runHosted(context.Background()); err == nil {
				t.Fatalf("hosted pair accepted %s", name)
			} else if !strings.Contains(err.Error(), name) {
				t.Fatalf("hosted pair rejection for %s = %v", name, err)
			}
		})
	}
}

func TestHostedTranscribeOptInAndMarkerValidation(t *testing.T) {
	root := resolveTestRoot(t, t.TempDir())
	marker := filepath.Join(root, hostedMarkerName)
	if err := os.WriteFile(marker, []byte("hosted-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	clearWorkerHostedEnv(t)
	t.Setenv("LEDGER_RUNTIME", "hosted")
	t.Setenv("LEDGER_ENV", "hosted-test")
	t.Setenv("LEDGER_SANDBOX", root)
	t.Setenv(hostedTranscribeEnv, "1")
	if err := runHosted(context.Background(), "run"); err == nil {
		t.Fatal("hosted accepted non-transcribe subcommand")
	}
	t.Setenv(hostedTranscribeEnv, "")
	if err := runHosted(context.Background(), "transcribe", "--campaign", "Campaign", "--audio", "a", "--out", "o"); err == nil || !strings.Contains(err.Error(), hostedTranscribeEnv) {
		t.Fatalf("hosted transcribe without opt-in = %v", err)
	}
	t.Setenv(hostedTranscribeEnv, "1")
	t.Setenv("LEDGER_M4_REHEARSAL", "1")
	if err := runHosted(context.Background(), "transcribe", "--campaign", "Campaign", "--audio", "a", "--out", "o"); err == nil || !strings.Contains(err.Error(), "LEDGER_M4_REHEARSAL") {
		t.Fatalf("hosted transcribe accepted rehearsal flag = %v", err)
	}
	t.Setenv("LEDGER_M4_REHEARSAL", "")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, markerName), []byte("hosted-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runHosted(context.Background(), "transcribe", "--campaign", "Campaign", "--audio", "a", "--out", "o"); err == nil || !strings.Contains(err.Error(), "hosted marker") {
		t.Fatalf("hosted transcribe accepted synthetic marker = %v", err)
	}
}

func TestTranscribeRejectsHostedEnvironmentOutsideHostedOptIn(t *testing.T) {
	root := resolveTestRoot(t, t.TempDir())
	if err := os.WriteFile(filepath.Join(root, hostedMarkerName), []byte("hosted-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{
		"--campaign", "Campaign", "--input", "audio.zip", "--output", "out",
		"--guild", "100000000000000001", "--channel", "100000000000000002",
		"--recording", "rec-1", "--digest", strings.Repeat("a", 64),
		"--start", "2026-01-01T00:00:00Z",
	}
	for _, tc := range []struct {
		name, runtime, optIn, want string
	}{
		{"nonhosted runtime with opt-in", "synthetic", "1", "LEDGER_RUNTIME=hosted"},
		{"missing runtime with opt-in", "", "1", "LEDGER_RUNTIME=hosted"},
		{"hosted runtime without opt-in", "hosted", "", hostedTranscribeEnv},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearWorkerHostedEnv(t)
			t.Setenv("LEDGER_ENV", "hosted-test")
			t.Setenv("LEDGER_SANDBOX", root)
			t.Setenv("LEDGER_RUNTIME", tc.runtime)
			t.Setenv(hostedTranscribeEnv, tc.optIn)
			if err := runTranscribe(context.Background(), args); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("runTranscribe = %v, want rejection containing %q", err, tc.want)
			}
		})
	}
}

func TestHostedRuntimeGuardsAndNoWrites(t *testing.T) {
	clearWorkerHostedEnv(t)
	t.Setenv("LEDGER_RUNTIME", "other")
	if err := run(context.Background()); err == nil {
		t.Fatal("unknown runtime accepted")
	}
	t.Setenv("LEDGER_RUNTIME", "hosted")
	t.Setenv("LEDGER_ENV", "synthetic-test")
	if err := run(context.Background()); err == nil {
		t.Fatal("hosted runtime accepted synthetic environment")
	}

	root := resolveTestRoot(t, t.TempDir())
	tokenDir := resolveTestRoot(t, t.TempDir())
	tokenPath := filepath.Join(tokenDir, "worker-token")
	if err := os.WriteFile(tokenPath, []byte(strings.Repeat("b", 64)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, hostedMarkerName), []byte("hosted-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "source"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "source", "campaign"), 0o700); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	clearWorkerHostedEnv(t)
	for name, value := range map[string]string{
		"LEDGER_RUNTIME":      "hosted",
		"LEDGER_SANDBOX":      root,
		"LEDGER_ENV":          "hosted-test",
		"LEDGER_FOLDER_LABEL": "campaign",
		"LEDGER_ORIGIN":       "https://ledger.example.test",
		workerTokenFileEnv:    tokenPath,
	} {
		t.Setenv(name, value)
	}
	for _, origin := range []string{"http://ledger.example.test", "https://localhost", "https://ledger.example.test:443", "https://ledger.example.test/"} {
		t.Setenv("LEDGER_ORIGIN", origin)
		if err := runHosted(context.Background()); err == nil {
			t.Fatalf("hosted worker accepted origin %q", origin)
		}
	}
	t.Setenv("LEDGER_ORIGIN", "https://ledger.example.test:8443")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := run(ctx); err != nil {
		t.Fatalf("canceled hosted worker = %v", err)
	}
	after, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != len(after) {
		t.Fatalf("hosted worker wrote to sandbox: before=%v after=%v", before, after)
	}
	for i := range before {
		if before[i].Name() != after[i].Name() {
			t.Fatalf("hosted worker changed sandbox entries")
		}
	}
}

func TestHostedTransportRules(t *testing.T) {
	if got := hostedWorkerDialAddr("ledger.example.test"); got != "ledger.example.test:443" {
		t.Fatalf("default dial target = %q", got)
	}
	if got := hostedWorkerDialAddr("ledger.example.test:8443"); got != "ledger.example.test:8443" {
		t.Fatalf("custom dial target = %q", got)
	}
	client, closeIdle := newHostedWorkerClient("ledger.example.test")
	defer closeIdle()
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatal("hosted client transport type")
	}
	if transport.Proxy != nil {
		t.Fatal("hosted transport configured a proxy")
	}
	if transport.TLSClientConfig != nil {
		t.Fatal("hosted transport overrode standard TLS trust")
	}
	req, err := http.NewRequest(http.MethodGet, "https://ledger.example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.CheckRedirect(req, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("hosted redirect policy = %v", err)
	}

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	server.Listener.Close()
	server.Listener = listener
	server.Start()
	defer server.Close()
	addr := listener.Addr().String()
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("unexpected test listener address")
	}
	// The dial target is exact: a matching target succeeds and a mismatched one
	// is refused before opening a connection.
	matching, closeMatching := newHostedWorkerClient(addr)
	defer closeMatching()
	resp, err := matching.Get("http://" + addr + "/")
	if err != nil {
		t.Fatalf("matching dial target failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("matching dial status = %d", resp.StatusCode)
	}
	mismatched, closeMismatched := newHostedWorkerClient("127.0.0.1:1")
	defer closeMismatched()
	mismatched.Timeout = time.Second
	if _, err := mismatched.Get("http://" + addr + "/"); err == nil || !strings.Contains(err.Error(), "unexpected dial target") {
		t.Fatalf("mismatched dial target error = %v (port %s)", err, port)
	}
}

func clearWorkerHostedEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"LEDGER_RUNTIME",
		"LEDGER_SANDBOX",
		"LEDGER_ENV",
		"LEDGER_FOLDER_LABEL",
		"LEDGER_FOLDER_LABELS",
		"LEDGER_ORIGIN",
		workerTokenFileEnv,
		"LEDGER_WORKER_TOKEN",
		"LEDGER_SYNTHETIC_EDITORIAL",
		"LEDGER_MODEL_EDITORIAL",
		"LEDGER_MANAGED_EDITORIAL",
		"LEDGER_EDITORIAL_MODEL_SETTINGS",
		"LEDGER_EDITORIAL_PREFLIGHT",
		"LEDGER_EDITORIAL_MODEL_ENDPOINT",
		"LEDGER_EDITORIAL_CREDENTIAL_ENV",
		"LEDGER_EDITORIAL_DRIVE_TEST_ORIGIN",
		"LEDGER_EDITORIAL_DRIVE_TEST_TOKEN_ORIGIN",
		"LEDGER_M4_REHEARSAL",
		"LEDGER_M4_REHEARSAL_ENV",
		hostedTranscribeEnv,
		"LEDGER_PROVIDER_ORIGIN",
		"LEDGER_DISCORD_SYNTHETIC_PUBLIC_KEY",
		"LEDGER_DISCORD_SYNTHETIC_APP_ID",
	} {
		t.Setenv(name, "")
	}
}
