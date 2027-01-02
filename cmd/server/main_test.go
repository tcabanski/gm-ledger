// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostedListenAddr(t *testing.T) {
	for _, valid := range []string{"127.0.0.1:1", "127.0.0.1:443", "127.0.0.1:18721", "127.0.0.1:65535"} {
		if got, ok := hostedListenAddr(valid); !ok || got != valid {
			t.Fatalf("hostedListenAddr(%q) = %q, %v", valid, got, ok)
		}
	}
	for _, invalid := range []string{
		"", "127.0.0.1", "127.0.0.1:0", "127.0.0.1:080", "127.0.0.1:65536",
		"localhost:443", "0.0.0.0:443", "http://127.0.0.1:443", "[::1]:443", "127.0.0.1:abc",
	} {
		if got, ok := hostedListenAddr(invalid); ok {
			t.Fatalf("hostedListenAddr(%q) = %q accepted", invalid, got)
		}
	}
}

func TestLoadOwnerOnlyCredentialFile(t *testing.T) {
	root := t.TempDir()
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	root = resolved
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "discord-secret")
	const secret = "top-secret-value"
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
	write(0o600, secret+"\n")
	got, err := loadOwnerOnlyCredentialFile(path, "test credential")
	if err != nil || got != secret {
		t.Fatalf("load valid credential = %q, %v", got, err)
	}
	write(0o644, secret)
	if _, err := loadOwnerOnlyCredentialFile(path, "test credential"); err == nil {
		t.Fatal("credential with group/other mode accepted")
	}
	write(0o400, secret)
	if _, err := loadOwnerOnlyCredentialFile(path, "test credential"); err == nil {
		t.Fatal("credential with non-0600 mode accepted")
	}
	write(0o600, "\n \t\n")
	if _, err := loadOwnerOnlyCredentialFile(path, "test credential"); err == nil {
		t.Fatal("blank credential accepted")
	}
	write(0o600, strings.Repeat("x", maxOAuthCredentialFileBytes+1))
	if _, err := loadOwnerOnlyCredentialFile(path, "test credential"); err == nil {
		t.Fatal("oversized credential accepted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target")
	if err := os.WriteFile(target, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, err := loadOwnerOnlyCredentialFile(path, "test credential"); err == nil {
		t.Fatal("symlink credential accepted")
	} else if strings.Contains(err.Error(), secret) {
		t.Fatal("credential error leaked file content")
	}
	if _, err := loadOwnerOnlyCredentialFile("relative", "test credential"); err == nil {
		t.Fatal("relative credential path accepted")
	}
	if _, err := loadOwnerOnlyCredentialFile(root, "test credential"); err == nil {
		t.Fatal("directory credential path accepted")
	}
}

func TestHostedRejectsFakeFlagsAndModes(t *testing.T) {
	for _, name := range []string{
		"LEDGER_SYNTHETIC_EDITORIAL",
		"LEDGER_PROVIDER_ORIGIN",
		"LEDGER_DISCORD_SYNTHETIC_PUBLIC_KEY",
		"LEDGER_DISCORD_SYNTHETIC_APP_ID",
		"LEDGER_EDITORIAL_DRIVE_TEST_ORIGIN",
		"LEDGER_EDITORIAL_DRIVE_TEST_TOKEN_ORIGIN",
	} {
		t.Run(name, func(t *testing.T) {
			clearHostedConfigEnv(t)
			t.Setenv("LEDGER_ENV", "hosted-test")
			t.Setenv("LEDGER_DB_USER", "ledger_hosted")
			t.Setenv("LEDGER_SANDBOX", "/nonexistent")
			t.Setenv(name, "1")
			if err := runHosted(context.Background(), "migrate"); err == nil {
				t.Fatalf("hosted accepted %s", name)
			} else if !strings.Contains(err.Error(), name) {
				t.Fatalf("hosted rejection for %s = %v", name, err)
			}
		})
	}
}

func TestHostedEditorialOptInValidation(t *testing.T) {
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
			clearHostedConfigEnv(t)
			t.Setenv("LEDGER_MODEL_EDITORIAL", tc.model)
			t.Setenv("LEDGER_MANAGED_EDITORIAL", tc.managed)
			got, err := hostedEditorialOptIn()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("opt-in error = %v, want %s", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("opt-in = %v, %v", got, err)
			}
		})
	}
	clearHostedConfigEnv(t)
	t.Setenv("LEDGER_MODEL_EDITORIAL", "1")
	t.Setenv("LEDGER_MANAGED_EDITORIAL", "1")
	t.Setenv("LEDGER_SYNTHETIC_EDITORIAL", "1")
	if _, err := hostedEditorialOptIn(); err == nil {
		t.Fatal("hosted pair accepted synthetic editorial")
	}
}

func TestHostedNotificationConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		name, enabled, tokenPath string
		wantPath                 string
		wantErr                  string
	}{
		{"absent", "", "", "", ""},
		{"enabled", "1", "/run/secrets/gm-ledger-discord-bot-token", "/run/secrets/gm-ledger-discord-bot-token", ""},
		{"invalid flag", "true", "/run/secrets/gm-ledger-discord-bot-token", "", "LEDGER_HOSTED_NOTIFICATIONS"},
		{"missing token file", "1", "", "", "LEDGER_DISCORD_BOT_TOKEN_FILE"},
		{"token without opt-in", "", "/run/secrets/gm-ledger-discord-bot-token", "", "LEDGER_HOSTED_NOTIFICATIONS"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearHostedConfigEnv(t)
			t.Setenv("LEDGER_HOSTED_NOTIFICATIONS", tc.enabled)
			t.Setenv("LEDGER_DISCORD_BOT_TOKEN_FILE", tc.tokenPath)
			got, err := hostedNotificationConfig()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("notification config error = %v, want %s", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.wantPath {
				t.Fatalf("notification config = %q, %v", got, err)
			}
		})
	}
}

func TestHostedPublishConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		name, enabled, managed, tokenPath string
		wantErr                           string
	}{
		{"absent", "", "1", "", ""},
		{"invalid flag", "true", "1", "", "LEDGER_HOSTED_PUBLISH"},
		{"requires managed", "1", "0", "/run/secrets/token", "managed editorial"},
		{"missing token", "1", "1", "", "LEDGER_DISCORD_BOT_TOKEN_FILE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearHostedConfigEnv(t)
			t.Setenv("LEDGER_HOSTED_PUBLISH", tc.enabled)
			t.Setenv("LEDGER_DISCORD_BOT_TOKEN_FILE", tc.tokenPath)
			got, err := hostedPublishConfig(tc.managed == "1")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("publish config error = %v, want %s", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != nil {
				t.Fatalf("publish config = %v, %v", got, err)
			}
		})
	}
	clearHostedConfigEnv(t)
	t.Setenv("LEDGER_HOSTED_PUBLISH", "1")
	t.Setenv("LEDGER_FOUNDRY_TOKEN_FILE", "/run/secrets/foundry")
	if _, err := hostedPublishConfig(true); err == nil || !strings.Contains(err.Error(), "LEDGER_DISCORD_BOT_TOKEN_FILE") {
		t.Fatalf("foundry without discord token error = %v", err)
	}
}

func TestHostedManagedEditorialRequiresFolderID(t *testing.T) {
	clearHostedConfigEnv(t)
	t.Setenv("LEDGER_ENV", "hosted-test")
	t.Setenv("LEDGER_DB_USER", "ledger_hosted")
	t.Setenv("LEDGER_SANDBOX", "/nonexistent")
	t.Setenv("LEDGER_MODEL_EDITORIAL", "1")
	t.Setenv("LEDGER_MANAGED_EDITORIAL", "1")
	if err := runHosted(context.Background(), "migrate"); err == nil || !strings.Contains(err.Error(), "LEDGER_WORKER_FOLDER_ID") {
		t.Fatalf("missing folder ID error = %v", err)
	}
	t.Setenv("LEDGER_WORKER_FOLDER_ID", strings.Repeat("a", 64))
	if err := runHosted(context.Background(), "migrate"); err == nil || strings.Contains(err.Error(), "LEDGER_MODEL_EDITORIAL") {
		t.Fatalf("valid pair rejected at config validation: %v", err)
	}
}

func TestHostedCommandGuards(t *testing.T) {
	clearHostedConfigEnv(t)
	t.Setenv("LEDGER_RUNTIME", "")
	if err := run(context.Background(), "grant-operator", "123456789012345678"); err == nil {
		t.Fatal("synthetic runtime accepted grant-operator")
	}
	t.Setenv("LEDGER_RUNTIME", "other")
	if err := run(context.Background(), "migrate"); err == nil {
		t.Fatal("unknown runtime accepted")
	}
	t.Setenv("LEDGER_RUNTIME", "hosted")
	t.Setenv("LEDGER_ENV", "hosted-test")
	t.Setenv("LEDGER_DB_USER", "ledger_hosted")
	t.Setenv("LEDGER_SANDBOX", "/nonexistent")
	if err := runHosted(context.Background(), "grant-operator", "012345"); err == nil {
		t.Fatal("hosted accepted invalid Discord ID")
	}
	if err := runHosted(context.Background(), "grant-operator"); err == nil {
		t.Fatal("hosted accepted missing Discord ID")
	}
	if err := runHosted(context.Background(), "rehearse-release", "manifest.json"); err == nil {
		t.Fatal("hosted accepted rehearse-release")
	}
}

func TestEditorialScanZoneConfig(t *testing.T) {
	for _, tc := range []struct {
		name, value, want, wantErr string
	}{
		{"default", "", "UTC", ""},
		{"explicit", "America/New_York", "America/New_York", ""},
		{"local rejected", "Local", "", "LEDGER_EDITORIAL_SCAN_TZ"},
		{"invalid rejected", "Not/AZone", "", "LEDGER_EDITORIAL_SCAN_TZ"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("LEDGER_EDITORIAL_SCAN_TZ", tc.value)
			got, err := editorialScanZone()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("scan zone error = %v, want %s", err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("scan zone = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

func clearHostedConfigEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"LEDGER_RUNTIME",
		"LEDGER_SANDBOX",
		"LEDGER_ENV",
		"LEDGER_DB_USER",
		"LEDGER_ORIGIN",
		"LEDGER_LISTEN",
		"LEDGER_PROVIDER_ORIGIN",
		"LEDGER_SYNTHETIC_EDITORIAL",
		"LEDGER_MODEL_EDITORIAL",
		"LEDGER_MANAGED_EDITORIAL",
		"LEDGER_EDITORIAL_SCAN_TZ",
		"LEDGER_DISCORD_SYNTHETIC_PUBLIC_KEY",
		"LEDGER_DISCORD_SYNTHETIC_APP_ID",
		"LEDGER_EDITORIAL_DRIVE_TEST_ORIGIN",
		"LEDGER_EDITORIAL_DRIVE_TEST_TOKEN_ORIGIN",
		"LEDGER_WORKER_FOLDER_ID",
		"LEDGER_WORKER_FOLDER_IDS",
		"LEDGER_DISCORD_CLIENT_ID_FILE",
		"LEDGER_DISCORD_CLIENT_SECRET_FILE",
		"LEDGER_DISCORD_BOT_TOKEN_FILE",
		"LEDGER_HOSTED_NOTIFICATIONS",
		"LEDGER_HOSTED_PUBLISH",
		"LEDGER_CALENDAR_TOKEN_FILE",
		"LEDGER_FOUNDRY_TOKEN_FILE",
		"LEDGER_FOUNDRY_BASE",
	} {
		t.Setenv(name, "")
	}
}
