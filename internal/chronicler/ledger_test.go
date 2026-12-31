// SPDX-License-Identifier: GPL-3.0-or-later
package chronicler

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func ledgerTestSpec(t *testing.T, handler http.HandlerFunc) Spec {
	t.Helper()
	return ledgerTestSpecCaptions(t, handler, "1\n00:10:00,000 --> 00:10:10,000\nGM: The lantern burns blue.\n\n2\n00:29:00,000 --> 00:29:10,000\nPlayer: I open the iron door.\n")
}

func ledgerTestSpecCaptions(t *testing.T, handler http.HandlerFunc, srt string) Spec {
	t.Helper()
	const env = "LEDGER_LOOPBACK_KEY"
	t.Setenv(env, "synthetic-loopback-secret")
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	vault, state := filepath.Join(root, "vault"), filepath.Join(root, "state")
	if err := os.Mkdir(vault, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	endpoint := srv.URL + "/v1/chat/completions"
	models := filepath.Join(root, "models.toml")
	toml := `timeout_seconds = 5
max_response_bytes = 65536
whole_input_bytes = 400000

[models.writing]
connection = "` + endpoint + `"
model = "Sol"
reasoning_effort = "high"
max_tokens = 16000

[models.analysis_review]
connection = "` + endpoint + `"
model = "Astra"
reasoning_effort = "high"
max_tokens = 16000

[verifier]
`
	if err := os.WriteFile(models, []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	const gmID, playerID = "100000000000000001", "100000000000000002"
	const guildID, channelID = "100000000000000010", "100000000000000011"
	start := time.Date(2026, 1, 2, 19, 0, 0, 0, time.UTC)
	info := "Recording ID: ledger-recording\n" +
		"Guild: Test Guild (" + guildID + ")\n" +
		"Channel: Table Channel (" + channelID + ")\n" +
		"Requester: GM (" + gmID + ")\n" +
		"Start Time: " + start.Format(time.RFC3339) + "\n" +
		"Tracks:\nGM (" + gmID + ")\nPlayer (" + playerID + ")\n"
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	for _, entry := range []struct{ name, body string }{{"session/info.txt", info}, {"session/captions.srt", srt}} {
		h := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		h.SetMode(0o600)
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, entry.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(root, "session.zip")
	if err := os.WriteFile(archivePath, archive.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archive.Bytes())
	return Spec{
		RunID: strings.Repeat("a", 64), CampaignID: "campaign-one", Campaign: "Test Campaign",
		Folder: "Test Campaign", SlotID: "slot-one", Number: 1, Start: start, DurationMinutes: 30,
		GuildID: guildID, RecordingChannelID: channelID, Timezone: "UTC",
		ArchivePath: archivePath, ArchiveSHA256: hex.EncodeToString(sum[:]),
		StateDir: state, VaultDir: vault, ModelsPath: models,
		ModelEndpoint: endpoint, CredentialEnv: env,
		Cast:    []Seat{{Character: "GM", DiscordID: gmID, IsGM: true}, {Character: "Player", DiscordID: playerID}},
		Mapping: map[string]string{"GM": gmID, "Player": playerID},
	}
}

func TestLedgerGenerateReachesAnalystAndDoesNotReplay(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	var payload []byte
	spec := ledgerTestSpec(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls++
		if payload == nil {
			payload = append([]byte(nil), b...)
		}
		mu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	first, err := Generate(context.Background(), spec)
	if err == nil {
		t.Fatal("expected controlled failure")
	}
	if len(first.Receipts) != 0 || len(first.Documents) != 0 {
		t.Fatalf("unexpected publication state: %+v", first)
	}
	mu.Lock()
	gotCalls, got := calls, append([]byte(nil), payload...)
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("analyst calls=%d, want 1", gotCalls)
	}
	var req struct {
		Model       string          `json:"model"`
		Effort      string          `json:"reasoning_effort"`
		Temperature json.RawMessage `json:"temperature"`
		Messages    []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(got, &req); err != nil {
		t.Fatal(err)
	}
	if req.Model != "Astra" || req.Effort != "high" || len(req.Messages) != 2 ||
		!strings.Contains(req.Messages[1].Content, "The lantern burns blue.") ||
		!strings.Contains(req.Messages[1].Content, "I open the iron door.") {
		t.Fatalf("analyst payload mismatch: %s", got)
	}
	if req.Temperature != nil {
		t.Fatal("analyst payload included temperature")
	}
	again, err := Generate(context.Background(), spec)
	if err != nil || again.Status != "held" {
		t.Fatalf("repeat Generate: %+v %v", again, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("repeat Generate replayed analyst: calls=%d", calls)
	}
}
