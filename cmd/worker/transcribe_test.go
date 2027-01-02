// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gm-ledger/internal/editorial"
)

const transcribeTestInfo = "Recording ID: rec-1\n" +
	"Guild: Guild Name (100000000000000010)\n" +
	"Channel: Voice (100000000000000011)\n" +
	"Requester: GM (100000000000000012)\n" +
	"Start Time: 2026-01-02T19:00:00Z\n" +
	"Tracks:\nAlice (100000000000000013)\n"

const transcribeTestSRT = "1\n00:00:00,000 --> 00:00:01,000\nAlice: Hello there.\n\n"

const transcribeGoodStub = `#!/bin/sh
set -eu
umask 077
out=
config=
prev=
for arg in "$@"; do
  if [ "$prev" = "--out-srt" ]; then out="$arg"; fi
  if [ "$prev" = "--config" ]; then config="$arg"; fi
  prev="$arg"
done
dir=${out%/*}
cfgdir=${config%/*}
printf '%s\n' "$@" >> "$cfgdir/args.log"
printf '%s\n' "${LEDGER_WORKER_TOKEN-unset}" > "$cfgdir/token.log"
printf '%s\n' "${WHISPERCPP_BASE_URL-unset}" > "$cfgdir/env.log"
printf '1\n00:00:00,000 --> 00:00:01,000\nAlice: Hello there.\n\n' > "$dir/session.srt"
printf '# Session notes transcript\n' > "$dir/session.notes-transcript.md"
`

const transcribeFailStub = `#!/bin/sh
set -eu
config=
prev=
for arg in "$@"; do
  if [ "$prev" = "--config" ]; then config="$arg"; fi
  prev="$arg"
done
cfgdir=${config%/*}
printf '%s\n' "$@" >> "$cfgdir/args.log"
exit 1
`

func transcribeCanonical(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func makeTranscribeAudioZip(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	order := []string{"info.txt", "track1.flac"}
	seen := map[string]bool{}
	for _, name := range order {
		body, ok := entries[name]
		if !ok {
			continue
		}
		seen[name] = true
		header := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)}
		header.SetMode(0o600)
		part, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range entries {
		if seen[name] {
			continue
		}
		part, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type transcribeFixture struct {
	root       string
	dir        string
	binPath    string
	configPath string
	inputPath  string
	inputData  []byte
	digest     string
	args       []string
}

func newTranscribeFixture(t *testing.T, stub string, configData string) transcribeFixture {
	t.Helper()
	root := transcribeCanonical(t, t.TempDir())
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, markerName), []byte("synthetic-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := transcribeCanonical(t, t.TempDir())
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(dir, "rpg-notes-stub")
	if err := os.WriteFile(binPath, []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(binPath, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "rpg-notes.env")
	if err := os.WriteFile(configPath, []byte(configData), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(configPath, 0o600); err != nil {
		t.Fatal(err)
	}
	inputData := makeTranscribeAudioZip(t, map[string][]byte{
		"info.txt":    []byte(transcribeTestInfo),
		"track1.flac": []byte("fLaC\x00\x01synthetic"),
	})
	sum := sha256.Sum256(inputData)
	digest := hex.EncodeToString(sum[:])
	inputPath := filepath.Join(root, "audio.zip")
	if err := os.WriteFile(inputPath, inputData, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(inputPath, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LEDGER_ENV", "synthetic-test")
	t.Setenv("LEDGER_SANDBOX", root)
	t.Setenv("LEDGER_FOLDER_LABEL", "Fixture")
	t.Setenv("LEDGER_FOLDER_LABELS", "")
	t.Setenv(transcribeBinEnv, binPath)
	t.Setenv(transcribeConfigEnv, configPath)
	t.Setenv(transcribeOriginEnv, "")
	t.Setenv("LEDGER_WORKER_TOKEN", "worker-secret-token")
	args := []string{
		"--campaign", "Fixture",
		"--input", inputPath,
		"--output", "out",
		"--guild", "100000000000000010",
		"--channel", "100000000000000011",
		"--recording", "rec-1",
		"--start", "2026-01-02T19:00:00Z",
		"--digest", digest,
	}
	return transcribeFixture{
		root: root, dir: dir, binPath: binPath, configPath: configPath,
		inputPath: inputPath, inputData: inputData, digest: digest, args: args,
	}
}

func TestTranscribePackagesVerifiedAudioAndNeverReruns(t *testing.T) {
	goodConfig := "WHISPERCPP_BASE_URL=http://127.0.0.1:8080\nTRANSCRIPTION_CONCURRENCY=2\n"
	f := newTranscribeFixture(t, transcribeGoodStub, goodConfig)
	if err := runTranscribe(context.Background(), f.args); err != nil {
		t.Fatalf("runTranscribe: %v", err)
	}
	outAbs := filepath.Join(f.root, "out")
	srtData, err := os.ReadFile(filepath.Join(outAbs, "session.srt"))
	if err != nil || string(srtData) != transcribeTestSRT {
		t.Fatalf("session.srt = %q, %v", string(srtData), err)
	}
	if notes, err := os.ReadFile(filepath.Join(outAbs, "session.notes-transcript.md")); err != nil || string(notes) != "# Session notes transcript\n" {
		t.Fatalf("notes transcript = %q, %v", string(notes), err)
	}
	if _, err := os.Lstat(filepath.Join(outAbs, transcribeSnapshotName)); !os.IsNotExist(err) {
		t.Fatalf("snapshot leftover: %v", err)
	}
	if got, err := os.ReadFile(f.inputPath); err != nil || !bytes.Equal(got, f.inputData) {
		t.Fatal("input audio changed")
	}
	if info, err := os.Lstat(outAbs); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("output directory invalid: %v %v", info, err)
	}
	archiveData, err := os.ReadFile(filepath.Join(outAbs, transcribeArchiveName))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := editorial.ParseCaptionArchive(bytes.NewReader(archiveData), int64(len(archiveData)))
	if err != nil {
		t.Fatalf("ParseCaptionArchive: %v", err)
	}
	info, err := editorial.ParseCraigInfo([]byte(transcribeTestInfo))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Format != "srt" || parsed.Info.RecordingID != info.RecordingID ||
		parsed.Info.Guild.ID != info.Guild.ID || parsed.Info.Channel.ID != info.Channel.ID ||
		!parsed.Info.StartTime.Equal(info.StartTime) || len(parsed.Cues) != 1 {
		t.Fatalf("unexpected packaged transcript: %+v", parsed)
	}
	reader, err := zip.NewReader(bytes.NewReader(archiveData), int64(len(archiveData)))
	if err != nil {
		t.Fatal(err)
	}
	foundInfo, foundSRT := false, false
	for _, entry := range reader.File {
		part, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(part); err != nil {
			_ = part.Close()
			t.Fatal(err)
		}
		_ = part.Close()
		if entry.Name == "info.txt" && bytes.Equal(buf.Bytes(), []byte(transcribeTestInfo)) {
			foundInfo = true
		}
		if entry.Name == "captions.srt" && bytes.Equal(buf.Bytes(), []byte(transcribeTestSRT)) {
			foundSRT = true
		}
	}
	if !foundInfo || !foundSRT {
		t.Fatal("packaged archive did not preserve original info.txt and SRT")
	}
	logged, err := os.ReadFile(filepath.Join(f.dir, "args.log"))
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{
		"generate",
		"--config", f.configPath,
		"--campaign", "Fixture",
		"--audio-zip", filepath.Join(outAbs, transcribeSnapshotName),
		"--out-srt", filepath.Join(outAbs, "session.srt"),
	}
	if string(logged) != strings.Join(wantArgs, "\n")+"\n" {
		t.Fatalf("stub args = %q", string(logged))
	}
	if token, err := os.ReadFile(filepath.Join(f.dir, "token.log")); err != nil || strings.TrimSpace(string(token)) != "unset" {
		t.Fatalf("stub inherited environment token: %q %v", string(token), err)
	}
	if err := runTranscribe(context.Background(), f.args); err == nil {
		t.Fatal("existing output directory was rerun")
	}
	loggedAfter, err := os.ReadFile(filepath.Join(f.dir, "args.log"))
	if err != nil || !bytes.Equal(loggedAfter, logged) {
		t.Fatal("stub reran after output directory existed")
	}
}

func TestTranscribeRejectsCloudConfigAndBadInput(t *testing.T) {
	goodConfig := "WHISPERCPP_BASE_URL=http://127.0.0.1:8080\nTRANSCRIPTION_CONCURRENCY=2\n"
	f := newTranscribeFixture(t, transcribeGoodStub, goodConfig)
	badConfigs := []string{
		"WHISPERCPP_BASE_URL=https://api.openai.com/v1\nTRANSCRIPTION_CONCURRENCY=2\n",
		"WHISPERCPP_BASE_URL=http://127.0.0.1:8080\nTRANSCRIPTION_CONCURRENCY=4\n",
		"WHISPERCPP_BASE_URL=http://127.0.0.1:8080\nTRANSCRIPTION_CONCURRENCY=2\nOPENAI_API_KEY=sk-secret\n",
	}
	for i, content := range badConfigs {
		path := filepath.Join(f.dir, "bad-"+string(rune('a'+i))+".env")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(transcribeConfigEnv, path)
		if err := runTranscribe(context.Background(), f.args); err == nil {
			t.Fatalf("cloud/invalid config accepted: %q", content)
		}
	}
	if _, err := os.Lstat(filepath.Join(f.root, "out")); !os.IsNotExist(err) {
		t.Fatal("rejected config created output")
	}
	t.Setenv(transcribeConfigEnv, f.configPath)

	const pinned = "https://whisper.lan.example:8443"
	t.Setenv(transcribeOriginEnv, pinned)
	if err := validateTranscribeConfig([]byte("WHISPERCPP_BASE_URL=" + pinned + "\nTRANSCRIPTION_CONCURRENCY=2\n")); err != nil {
		t.Fatalf("pinned local origin rejected: %v", err)
	}
	if err := validateTranscribeConfig([]byte("WHISPERCPP_BASE_URL=https://other.lan.example:8443\nTRANSCRIPTION_CONCURRENCY=2\n")); err == nil {
		t.Fatal("unpinned HTTPS origin accepted")
	}
	t.Setenv(transcribeOriginEnv, "")

	badDigestArgs := append([]string{}, f.args...)
	for i := range badDigestArgs {
		if badDigestArgs[i] == "--digest" {
			badDigestArgs[i+1] = strings.Repeat("0", 64)
		}
	}
	if err := runTranscribe(context.Background(), badDigestArgs); err == nil {
		t.Fatal("digest mismatch accepted")
	}
	if _, err := os.Lstat(filepath.Join(f.root, "out")); !os.IsNotExist(err) {
		t.Fatal("digest mismatch created output")
	}
	if _, err := os.Stat(filepath.Join(f.dir, "args.log")); !os.IsNotExist(err) {
		t.Fatal("stub ran for rejected input")
	}
}

func TestTranscribeValidatesAudioArchiveEntries(t *testing.T) {
	f := newTranscribeFixture(t, transcribeGoodStub, "WHISPERCPP_BASE_URL=http://127.0.0.1:8080\nTRANSCRIPTION_CONCURRENCY=1\n")
	_ = f
	unsafe := makeTranscribeAudioZip(t, map[string][]byte{
		"../evil.flac": []byte("x"),
		"info.txt":     []byte(transcribeTestInfo),
	})
	if _, err := parseTranscribeAudioArchive(bytes.NewReader(unsafe), int64(len(unsafe))); err == nil {
		t.Fatal("unsafe archive path accepted")
	}
	noFLAC := makeTranscribeAudioZip(t, map[string][]byte{"info.txt": []byte(transcribeTestInfo)})
	if _, err := parseTranscribeAudioArchive(bytes.NewReader(noFLAC), int64(len(noFLAC))); err == nil {
		t.Fatal("archive without FLAC accepted")
	}
}

func TestTranscribeFailureDoesNotRetryAndLeavesOutputMarker(t *testing.T) {
	goodConfig := "WHISPERCPP_BASE_URL=http://127.0.0.1:8080\nTRANSCRIPTION_CONCURRENCY=2\n"
	f := newTranscribeFixture(t, transcribeFailStub, goodConfig)
	if err := runTranscribe(context.Background(), f.args); err == nil {
		t.Fatal("failing stub accepted")
	}
	logged, err := os.ReadFile(filepath.Join(f.dir, "args.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(logged), "\n") != 9 {
		t.Fatalf("stub ran unexpected number of times: %q", string(logged))
	}
	if _, err := os.Lstat(filepath.Join(f.root, "out")); err != nil {
		t.Fatal("failed run did not leave output marker")
	}
	if err := runTranscribe(context.Background(), f.args); err == nil {
		t.Fatal("rerun after failure accepted")
	}
	loggedAfter, err := os.ReadFile(filepath.Join(f.dir, "args.log"))
	if err != nil || !bytes.Equal(loggedAfter, logged) {
		t.Fatal("failed transcription was retried")
	}
}
