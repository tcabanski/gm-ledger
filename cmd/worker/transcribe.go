// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"gm-ledger/internal/editorial"
)

const (
	transcribeBinEnv            = "LEDGER_RPG_NOTES_BIN"
	transcribeConfigEnv         = "LEDGER_RPG_NOTES_CONFIG"
	transcribeOriginEnv         = "LEDGER_LOCAL_WHISPER_ORIGIN"
	transcribeMaxConfigBytes    = int64(64 << 10)
	transcribeMaxArchiveEntries = 1024
	transcribeMaxUncompressed   = int64(2 << 30)
	transcribeMaxNotesBytes     = int64(64 << 20)
	transcribeSRTName           = "session.srt"
	transcribeNotesName         = "session.notes-transcript.md"
	transcribeArchiveName       = "session.zip"
	transcribeSnapshotName      = ".input.zip"
)

type transcribeOptions struct {
	campaign  string
	input     string
	output    string
	guildID   string
	channelID string
	recording string
	digest    string
	start     string
}

func parseTranscribeOptions(args []string) (transcribeOptions, error) {
	var opts transcribeOptions
	fs := flag.NewFlagSet("transcribe", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.campaign, "campaign", "", "")
	fs.StringVar(&opts.input, "input", "", "")
	fs.StringVar(&opts.output, "output", "", "")
	fs.StringVar(&opts.guildID, "guild", "", "")
	fs.StringVar(&opts.channelID, "channel", "", "")
	fs.StringVar(&opts.recording, "recording", "", "")
	fs.StringVar(&opts.digest, "digest", "", "")
	fs.StringVar(&opts.start, "start", "", "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return opts, errors.New("transcribe flags rejected")
	}
	if opts.campaign == "" || opts.input == "" || opts.output == "" ||
		opts.guildID == "" || opts.channelID == "" || opts.recording == "" ||
		opts.digest == "" || opts.start == "" {
		return opts, errors.New("transcribe flags rejected")
	}
	return opts, nil
}

func transcribeTrustedPath(envName string, executable bool) (string, error) {
	raw := os.Getenv(envName)
	if raw == "" || !filepath.IsAbs(raw) || raw == string(filepath.Separator) || filepath.Clean(raw) != raw ||
		strings.ContainsRune(raw, 0) {
		return "", fail("config", envName+" must be an absolute canonical trusted file")
	}
	resolved, err := filepath.EvalSymlinks(raw)
	if err != nil || resolved != raw {
		return "", fail("config", envName+" must not contain symlinks")
	}
	info, err := os.Lstat(raw)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() ||
		!editorialOwner(info) || !managedSingleLink(info) {
		return "", fail("config", envName+" must be an owner trusted regular file")
	}
	if executable {
		if info.Mode().Perm()&0o022 != 0 || info.Mode().Perm()&0o100 == 0 {
			return "", fail("config", envName+" must be an owner-executable binary")
		}
	} else if info.Mode().Perm()&0o077 != 0 || info.Size() < 1 || info.Size() > transcribeMaxConfigBytes {
		return "", fail("config", envName+" must be an owner-only bounded file")
	}
	return raw, nil
}

func readTranscribeConfig(configPath string) ([]byte, error) {
	info, err := os.Lstat(configPath)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() ||
		!editorialOwner(info) || info.Mode().Perm()&0o077 != 0 || !managedSingleLink(info) ||
		info.Size() < 1 || info.Size() > transcribeMaxConfigBytes {
		return nil, fail("config", "rpg-notes config rejected")
	}
	file, err := os.OpenFile(configPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fail("config", "rpg-notes config unavailable")
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) ||
		!editorialOwner(opened) || opened.Mode().Perm()&0o077 != 0 || !managedSingleLink(opened) ||
		opened.Size() != info.Size() {
		return nil, fail("config", "rpg-notes config changed")
	}
	data, err := io.ReadAll(io.LimitReader(file, transcribeMaxConfigBytes+1))
	if err != nil || len(data) < 1 || int64(len(data)) > transcribeMaxConfigBytes {
		return nil, fail("config", "rpg-notes config rejected")
	}
	return data, nil
}

func parseTranscribeConfigValues(data []byte) map[string]string {
	values := map[string]string{}
	for _, raw := range strings.Split(strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.ToUpper(strings.Trim(strings.TrimSpace(key), "\"'"))
		value = strings.TrimSpace(value)
		if cut := strings.Index(value, " #"); cut >= 0 {
			value = strings.TrimSpace(value[:cut])
		}
		if len(value) >= 2 && ((value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'')) {
			value = value[1 : len(value)-1]
		}
		if key != "" {
			values[key] = value
		}
	}
	return values
}

func transcribeLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return false
	}
	host := u.Hostname()
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func transcribePinnedHTTPSOrigin(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil &&
		u.RawQuery == "" && u.Fragment == ""
}

func validateTranscribeConfig(data []byte) error {
	values := parseTranscribeConfigValues(data)
	baseURL := strings.TrimSpace(values["WHISPERCPP_BASE_URL"])
	pinned := strings.TrimSpace(os.Getenv(transcribeOriginEnv))
	if baseURL == "" || (!transcribeLoopbackURL(baseURL) &&
		(pinned == "" || baseURL != pinned || !transcribePinnedHTTPSOrigin(pinned))) {
		return fail("config", "rpg-notes must use a local WHISPERCPP_BASE_URL")
	}
	concurrency, ok := values["TRANSCRIPTION_CONCURRENCY"]
	if !ok {
		return fail("config", "rpg-notes TRANSCRIPTION_CONCURRENCY must be 1-3")
	}
	n, err := strconv.Atoi(strings.TrimSpace(concurrency))
	if err != nil || n < 1 || n > 3 {
		return fail("config", "rpg-notes TRANSCRIPTION_CONCURRENCY must be 1-3")
	}
	cloudKeys := []string{
		"OPENAI", "DEEPGRAM", "ASSEMBLY", "REVAI", "REV_AI", "AZURE", "GOOGLE",
		"GEMINI", "AMAZON", "AWS_", "ELEVENLABS", "SPEECHMATICS", "SONIX",
		"HAPPYSCRIBE", "GROQ", "FIREWORKS", "ANTHROPIC", "CLOUD", "REMOTE",
		"API_KEY", "ACCESS_KEY", "SECRET_KEY", "AUTH_TOKEN", "BEARER_TOKEN",
		"HUGGINGFACE", "HF_TOKEN",
	}
	cloudValues := []string{
		"api.openai.com", "openai.com", "deepgram", "assemblyai", "rev.ai",
		"azure", "googleapis.com", "amazonaws", "elevenlabs", "speechmatics",
		"groq.com", "fireworks.ai", "anthropic",
	}
	localProviders := map[string]bool{
		"local": true, "whispercpp": true, "whisper.cpp": true, "whisper_cpp": true,
		"whisper-cpp": true, "whisper": true, "cpp": true,
	}
	for rawKey, value := range values {
		key := strings.ToUpper(strings.TrimSpace(rawKey))
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		for _, fragment := range cloudKeys {
			if strings.Contains(key, fragment) {
				return fail("config", "rpg-notes cloud setting rejected")
			}
		}
		lowerValue := strings.ToLower(value)
		for _, fragment := range cloudValues {
			if strings.Contains(lowerValue, fragment) {
				return fail("config", "rpg-notes cloud setting rejected")
			}
		}
		if key != "WHISPERCPP_BASE_URL" &&
			(strings.Contains(key, "BASE_URL") || strings.Contains(key, "ENDPOINT") || strings.Contains(key, "API_URL")) {
			return fail("config", "rpg-notes cloud setting rejected")
		}
		if strings.Contains(key, "PROVIDER") || strings.Contains(key, "BACKEND") || strings.Contains(key, "ENGINE") {
			if !localProviders[strings.ToLower(value)] {
				return fail("config", "rpg-notes cloud setting rejected")
			}
		}
	}
	return nil
}

func transcribeSafeArchivePath(name string) (string, bool) {
	if name == "" || !utf8.ValidString(name) || strings.ContainsRune(name, 0) ||
		strings.Contains(name, "\\") || strings.HasPrefix(name, "/") || path.IsAbs(name) {
		return "", false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	if len(name) >= 2 && name[1] == ':' {
		c := name[0]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			return "", false
		}
	}
	trimmed := strings.TrimSuffix(name, "/")
	if trimmed == "" || strings.HasSuffix(trimmed, "/") {
		return "", false
	}
	if path.Clean(trimmed) != trimmed || strings.Contains(trimmed, ":") {
		return "", false
	}
	for _, part := range strings.Split(trimmed, "/") {
		if part == "" || part == "." || part == ".." {
			return "", false
		}
	}
	return trimmed, true
}

type transcribeArchive struct {
	info      editorial.CraigInfo
	infoBytes []byte
	flacCount int
}

func parseTranscribeAudioArchive(reader io.ReaderAt, size int64) (transcribeArchive, error) {
	var result transcribeArchive
	if size < 1 || size > editorialArchiveLimit {
		return result, errors.New("audio archive size invalid")
	}
	archive, err := zip.NewReader(reader, size)
	if err != nil {
		return result, errors.New("invalid audio archive")
	}
	if len(archive.File) < 1 || len(archive.File) > transcribeMaxArchiveEntries {
		return result, errors.New("audio archive entry limit exceeded")
	}
	seen := make(map[string]bool, len(archive.File))
	var infoEntry *zip.File
	var total int64
	for _, entry := range archive.File {
		name, ok := transcribeSafeArchivePath(entry.Name)
		if !ok {
			return result, errors.New("unsafe audio archive path")
		}
		mode := entry.Mode()
		if mode&os.ModeSymlink != 0 {
			return result, errors.New("audio archive symlink rejected")
		}
		isDir := mode.IsDir() || strings.HasSuffix(entry.Name, "/")
		if !isDir && !mode.IsRegular() {
			return result, errors.New("audio archive entry must be regular")
		}
		key := strings.ToLower(name)
		if seen[key] {
			return result, errors.New("duplicate audio archive path")
		}
		seen[key] = true
		if isDir {
			continue
		}
		if entry.Method != zip.Store && entry.Method != zip.Deflate {
			return result, errors.New("audio archive compression rejected")
		}
		if entry.UncompressedSize64 > uint64(editorialArchiveLimit) ||
			entry.UncompressedSize64 > uint64(transcribeMaxUncompressed) {
			return result, errors.New("audio archive entry size limit exceeded")
		}
		if entry.UncompressedSize64 > uint64(transcribeMaxUncompressed-total) {
			return result, errors.New("audio archive expands beyond limit")
		}
		total += int64(entry.UncompressedSize64)
		base := strings.ToLower(path.Base(name))
		switch {
		case base == "info.txt":
			if infoEntry != nil {
				return result, errors.New("audio archive must contain exactly one info.txt")
			}
			infoEntry = entry
		case strings.HasSuffix(base, ".flac"):
			if entry.UncompressedSize64 == 0 {
				return result, errors.New("audio archive FLAC track empty")
			}
			part, err := entry.Open()
			if err != nil {
				return result, errors.New("audio archive FLAC track unavailable")
			}
			n, copyErr := io.Copy(io.Discard, io.LimitReader(part, int64(entry.UncompressedSize64)+1))
			closeErr := part.Close()
			if copyErr != nil || closeErr != nil || n != int64(entry.UncompressedSize64) {
				return result, errors.New("audio archive FLAC track invalid")
			}
			result.flacCount++
		default:
			return result, errors.New("audio archive contains unexpected entry")
		}
	}
	if infoEntry == nil || result.flacCount < 1 {
		return result, errors.New("audio archive requires info.txt and FLAC tracks")
	}
	if infoEntry.UncompressedSize64 > uint64(editorial.MaxInfoBytes) {
		return result, errors.New("audio archive info.txt exceeds limit")
	}
	part, err := infoEntry.Open()
	if err != nil {
		return result, errors.New("audio archive info.txt unavailable")
	}
	data, readErr := io.ReadAll(io.LimitReader(part, int64(editorial.MaxInfoBytes)+1))
	closeErr := part.Close()
	if readErr != nil || closeErr != nil || len(data) < 1 || len(data) > editorial.MaxInfoBytes {
		return result, errors.New("audio archive info.txt invalid")
	}
	info, err := editorial.ParseCraigInfo(data)
	if err != nil {
		return result, errors.New("audio archive Craig identity invalid")
	}
	result.info = info
	result.infoBytes = data
	return result, nil
}

func resolveTranscribeInput(rootPath, raw string) (string, error) {
	if raw == "" || strings.ContainsRune(raw, 0) || strings.Contains(raw, "\\") {
		return "", errors.New("input path invalid")
	}
	var abs string
	if filepath.IsAbs(raw) {
		if filepath.Clean(raw) != raw {
			return "", errors.New("input path invalid")
		}
		abs = raw
	} else {
		if raw == "." || filepath.Clean(raw) != raw || !filepath.IsLocal(raw) {
			return "", errors.New("input path invalid")
		}
		abs = filepath.Join(rootPath, raw)
		if err := checkEditorialChain(rootPath, abs, true); err != nil {
			return "", errors.New("input path invalid")
		}
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil || resolved != abs {
		return "", errors.New("input path must not contain symlinks")
	}
	info, err := os.Lstat(abs)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() ||
		!editorialOwner(info) || info.Mode().Perm()&0o077 != 0 || !managedSingleLink(info) ||
		info.Size() < 1 || info.Size() > editorialArchiveLimit {
		return "", errors.New("input must be an owner-only immutable regular ZIP")
	}
	return abs, nil
}

func transcribeInputDigest(file *os.File, size int64) (string, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", errors.New("input unavailable")
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(file, size+1))
	if err != nil || n != size {
		return "", errors.New("input changed")
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func transcribeInputUnchanged(abs string, original os.FileInfo) bool {
	after, err := os.Lstat(abs)
	return err == nil && after.Mode()&os.ModeSymlink == 0 && after.Mode().IsRegular() &&
		os.SameFile(original, after) && after.Size() == original.Size() &&
		after.ModTime().Equal(original.ModTime()) && managedSingleLink(after)
}

func transcribeSnapshotInput(root *os.Root, rootPath, snapshotRel string, inputFile *os.File, inputInfo os.FileInfo, inputAbs, wantDigest string) error {
	out, err := root.OpenFile(snapshotRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return errors.New("snapshot unavailable")
	}
	closed, success := false, false
	defer func() {
		if !closed {
			_ = out.Close()
		}
		if !success {
			_ = root.Remove(snapshotRel)
		}
	}()
	if _, err := inputFile.Seek(0, io.SeekStart); err != nil {
		return errors.New("input unavailable")
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, hash), io.LimitReader(inputFile, inputInfo.Size()+1))
	if err != nil || n != inputInfo.Size() {
		return errors.New("input changed during snapshot")
	}
	if err := out.Sync(); err != nil {
		return errors.New("snapshot sync failed")
	}
	if err := out.Close(); err != nil {
		return errors.New("snapshot close failed")
	}
	closed = true
	if hex.EncodeToString(hash.Sum(nil)) != wantDigest {
		return errors.New("input changed during snapshot")
	}
	if !transcribeInputUnchanged(inputAbs, inputInfo) {
		return errors.New("input changed during snapshot")
	}
	snapInfo, err := root.Lstat(snapshotRel)
	if err != nil || snapInfo.Mode()&os.ModeSymlink != 0 || !snapInfo.Mode().IsRegular() ||
		!editorialOwner(snapInfo) || snapInfo.Mode().Perm()&0o077 != 0 || !managedSingleLink(snapInfo) ||
		snapInfo.Size() != inputInfo.Size() {
		return errors.New("snapshot invalid")
	}
	snapAbs := filepath.Join(rootPath, filepath.FromSlash(snapshotRel))
	snap, err := os.OpenFile(snapAbs, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return errors.New("snapshot unavailable")
	}
	defer func() { _ = snap.Close() }()
	opened, err := snap.Stat()
	if err != nil || !os.SameFile(snapInfo, opened) || !opened.Mode().IsRegular() {
		return errors.New("snapshot changed")
	}
	if _, err := parseTranscribeAudioArchive(snap, opened.Size()); err != nil {
		return errors.New("snapshot archive invalid")
	}
	// The caller owns the verified snapshot after this point.
	success = true
	return nil
}

func readTranscribeOutput(root *os.Root, outputRel, name string, max int64) ([]byte, error) {
	rel := path.Join(outputRel, name)
	before, err := root.Lstat(rel)
	if err != nil || before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() ||
		!editorialOwner(before) || before.Mode().Perm()&0o022 != 0 || !managedSingleLink(before) ||
		before.Size() < 1 || before.Size() > max {
		return nil, errors.New("transcription output invalid")
	}
	file, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("transcription output unavailable")
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) ||
		!editorialOwner(opened) || opened.Mode().Perm()&0o022 != 0 || !managedSingleLink(opened) ||
		opened.Size() != before.Size() {
		return nil, errors.New("transcription output changed")
	}
	data, err := io.ReadAll(io.LimitReader(file, max+1))
	if err != nil || len(data) < 1 || int64(len(data)) > max {
		return nil, errors.New("transcription output invalid")
	}
	after, err := root.Lstat(rel)
	if err != nil || after.Mode()&os.ModeSymlink != 0 || !os.SameFile(before, after) ||
		after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) || !managedSingleLink(after) {
		return nil, errors.New("transcription output changed")
	}
	return data, nil
}

func transcribeOutputRel(rootPath, abs string) (string, error) {
	rel, err := filepath.Rel(rootPath, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || !filepath.IsLocal(rel) {
		return "", errors.New("output outside sandbox")
	}
	return filepath.ToSlash(rel), nil
}

func runTranscribe(ctx context.Context, args []string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	opts, err := parseTranscribeOptions(args)
	if err != nil {
		return fail("config", "worker transcribe flags rejected")
	}
	environment := os.Getenv("LEDGER_ENV")
	if environment == "" || (!environmentPattern.MatchString(environment) && !hostedEnvironmentPattern.MatchString(environment)) {
		return fail("config", "LEDGER_ENV must be a synthetic or hosted environment")
	}
	if hostedEnvironmentPattern.MatchString(environment) &&
		(os.Getenv("LEDGER_RUNTIME") != "hosted" || os.Getenv(hostedTranscribeEnv) != "1") {
		return fail("config", "hosted transcribe requires LEDGER_RUNTIME=hosted and "+hostedTranscribeEnv+"=1")
	}
	var rootPath string
	if hostedEnvironmentPattern.MatchString(environment) {
		rootPath, err = validateHostedRoot(os.Getenv("LEDGER_SANDBOX"), environment)
	} else {
		rootPath, err = validateRoot(os.Getenv("LEDGER_SANDBOX"), environment)
	}
	if err != nil {
		return fail("config", "sandbox verification failed")
	}
	labels, err := workerFolderLabels(os.Getenv("LEDGER_FOLDER_LABEL"), os.Getenv("LEDGER_FOLDER_LABELS"))
	if err != nil {
		return err
	}
	allowlisted := false
	for _, label := range labels {
		if opts.campaign == label {
			allowlisted = true
			break
		}
	}
	if !allowlisted {
		return fail("config", "campaign is not allowlisted")
	}
	var expectedStart time.Time
	if opts.guildID != "" && !transcribeDigits(opts.guildID) {
		return fail("config", "expected guild ID invalid")
	}
	if opts.channelID != "" && !transcribeDigits(opts.channelID) {
		return fail("config", "expected channel ID invalid")
	}
	if opts.recording != "" {
		if len(opts.recording) > 128 || strings.ContainsAny(opts.recording, "/\\\x00") {
			return fail("config", "expected recording ID invalid")
		}
	}
	if opts.digest != "" && !validLowerHexID(opts.digest) {
		return fail("config", "expected input digest invalid")
	}
	if opts.start != "" {
		expectedStart, err = time.Parse(time.RFC3339, opts.start)
		if err != nil {
			return fail("config", "expected start time invalid")
		}
	}
	binPath, err := transcribeTrustedPath(transcribeBinEnv, true)
	if err != nil {
		return err
	}
	configPath, err := transcribeTrustedPath(transcribeConfigEnv, false)
	if err != nil {
		return err
	}
	configData, err := readTranscribeConfig(configPath)
	if err != nil {
		return err
	}
	if err := validateTranscribeConfig(configData); err != nil {
		return err
	}
	inputAbs, err := resolveTranscribeInput(rootPath, opts.input)
	if err != nil {
		return fail("input", err.Error())
	}
	outputAbs, err := resolveEditorialPath(rootPath, opts.output)
	if err != nil || outputAbs == rootPath {
		return fail("path", "output path rejected")
	}
	for _, protected := range []string{
		filepath.Join(rootPath, "source"),
		filepath.Join(rootPath, "vault"),
		filepath.Join(rootPath, editorialStateDir),
		filepath.Join(rootPath, modelStateDir),
		filepath.Join(rootPath, managedSpoolDir),
		filepath.Join(rootPath, managedDerivedDir),
	} {
		if editorialPathsOverlap(outputAbs, protected) {
			return fail("path", "output overlaps protected sandbox path")
		}
	}
	if editorialPathsOverlap(outputAbs, configPath) || editorialPathsOverlap(outputAbs, binPath) {
		return fail("path", "output overlaps trusted files")
	}
	if err := checkEditorialChain(rootPath, outputAbs, false); err != nil {
		return fail("path", "output path rejected")
	}
	if parent := filepath.Dir(outputAbs); parent != rootPath {
		if err := editorialPrivateDir(rootPath, parent, true); err != nil {
			return fail("path", "output parent must be an existing private directory")
		}
	}
	if info, err := os.Lstat(outputAbs); err == nil {
		_ = info
		return fail("output", "output directory already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return fail("output", "output path invalid")
	}
	outputRel, err := transcribeOutputRel(rootPath, outputAbs)
	if err != nil {
		return fail("path", "output path rejected")
	}
	inputInfo, err := os.Lstat(inputAbs)
	if err != nil {
		return fail("input", "input unavailable")
	}
	inputFile, err := os.OpenFile(inputAbs, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fail("input", "input unavailable")
	}
	defer func() { _ = inputFile.Close() }()
	opened, err := inputFile.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(inputInfo, opened) ||
		!editorialOwner(opened) || opened.Mode().Perm()&0o077 != 0 || !managedSingleLink(opened) ||
		opened.Size() != inputInfo.Size() {
		return fail("input", "input changed or invalid")
	}
	archiveInfo, err := parseTranscribeAudioArchive(inputFile, opened.Size())
	if err != nil {
		return fail("input", err.Error())
	}
	if opts.guildID != "" && archiveInfo.info.Guild.ID != opts.guildID {
		return fail("input", "audio archive guild identity mismatch")
	}
	if opts.channelID != "" && archiveInfo.info.Channel.ID != opts.channelID {
		return fail("input", "audio archive channel identity mismatch")
	}
	if opts.recording != "" && archiveInfo.info.RecordingID != opts.recording {
		return fail("input", "audio archive recording identity mismatch")
	}
	if !expectedStart.IsZero() && !archiveInfo.info.StartTime.Equal(expectedStart) {
		return fail("input", "audio archive start time mismatch")
	}
	inputDigest, err := transcribeInputDigest(inputFile, opened.Size())
	if err != nil {
		return fail("input", err.Error())
	}
	if !transcribeInputUnchanged(inputAbs, opened) {
		return fail("input", "input changed during validation")
	}
	if opts.digest != "" && inputDigest != opts.digest {
		return fail("input", "audio archive digest mismatch")
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return fail("config", "cannot open sandbox root")
	}
	defer func() { _ = root.Close() }()
	if err := root.Mkdir(outputRel, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fail("output", "output directory already exists")
		}
		return fail("output", "output directory unavailable")
	}
	if err := syncWorkerDir(root, path.Dir(outputRel)); err != nil {
		return fail("output", "output directory sync failed")
	}
	outInfo, err := root.Lstat(outputRel)
	if err != nil || outInfo.Mode()&os.ModeSymlink != 0 || !outInfo.IsDir() ||
		!editorialOwner(outInfo) || outInfo.Mode().Perm()&0o077 != 0 {
		return fail("output", "output directory invalid")
	}
	snapshotRel := path.Join(outputRel, transcribeSnapshotName)
	snapshotPresent := false
	cleanupSnapshot := func() error {
		if !snapshotPresent {
			return nil
		}
		if err := root.Remove(snapshotRel); err != nil {
			return err
		}
		snapshotPresent = false
		return syncWorkerDir(root, outputRel)
	}
	defer func() {
		if snapshotPresent {
			_ = cleanupSnapshot()
		}
	}()
	if err := transcribeSnapshotInput(root, rootPath, snapshotRel, inputFile, opened, inputAbs, inputDigest); err != nil {
		return fail("input", err.Error())
	}
	snapshotPresent = true
	snapshotAbs := filepath.Join(outputAbs, transcribeSnapshotName)
	srtAbs := filepath.Join(outputAbs, transcribeSRTName)
	cmd := exec.CommandContext(ctx, binPath, "generate", "--config", configPath, "--campaign", opts.campaign, "--audio-zip", snapshotAbs, "--out-srt", srtAbs)
	cmd.Dir = outputAbs
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "LANG=C"}
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return fail("cancelled", "transcription cancelled")
		}
		return fail("engine", "transcription failed")
	}
	if err := cleanupSnapshot(); err != nil {
		return fail("output", "snapshot cleanup failed")
	}
	srtBytes, err := readTranscribeOutput(root, outputRel, transcribeSRTName, editorial.MaxCaptionSubtitleBytes)
	if err != nil {
		return fail("output", err.Error())
	}
	if _, err := readTranscribeOutput(root, outputRel, transcribeNotesName, transcribeMaxNotesBytes); err != nil {
		return fail("output", err.Error())
	}
	packaged, err := buildManagedCaptionZip([]managedCaptionArchiveEntry{
		{name: "info.txt", body: archiveInfo.infoBytes},
		{name: "captions.srt", body: srtBytes},
	})
	if err != nil {
		return fail("output", "caption archive failed")
	}
	parsed, err := editorial.ParseCaptionArchive(bytes.NewReader(packaged), int64(len(packaged)))
	if err != nil || parsed.Format != "srt" || len(parsed.Cues) == 0 ||
		parsed.Info.RecordingID != archiveInfo.info.RecordingID ||
		parsed.Info.Guild.ID != archiveInfo.info.Guild.ID ||
		parsed.Info.Channel.ID != archiveInfo.info.Channel.ID ||
		!parsed.Info.StartTime.Equal(archiveInfo.info.StartTime) {
		return fail("output", "caption archive invalid")
	}
	tempID, err := newRequestID()
	if err != nil {
		return fail("output", "caption archive publish failed")
	}
	tempRel := path.Join(outputRel, ".session.zip.tmp-"+tempID)
	tempAbs := filepath.Join(outputAbs, ".session.zip.tmp-"+tempID)
	finalAbs := filepath.Join(outputAbs, transcribeArchiveName)
	out, err := root.OpenFile(tempRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fail("output", "caption archive publish failed")
	}
	removedTemp := false
	defer func() {
		if !removedTemp {
			_ = root.Remove(tempRel)
		}
	}()
	if _, err := out.Write(packaged); err != nil {
		_ = out.Close()
		return fail("output", "caption archive write failed")
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return fail("output", "caption archive sync failed")
	}
	if err := out.Close(); err != nil {
		return fail("output", "caption archive close failed")
	}
	verify, err := root.OpenFile(tempRel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fail("output", "caption archive invalid")
	}
	written, readErr := io.ReadAll(io.LimitReader(verify, int64(len(packaged))+1))
	_ = verify.Close()
	if readErr != nil || !bytes.Equal(written, packaged) {
		return fail("output", "caption archive invalid")
	}
	if _, err := editorial.ParseCaptionArchive(bytes.NewReader(written), int64(len(written))); err != nil {
		return fail("output", "caption archive invalid")
	}
	if err := os.Link(tempAbs, finalAbs); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fail("output", "caption archive already exists")
		}
		return fail("output", "caption archive publish failed")
	}
	if err := root.Remove(tempRel); err != nil {
		_ = os.Remove(finalAbs)
		_ = syncWorkerDir(root, outputRel)
		return fail("output", "caption archive cleanup failed")
	}
	removedTemp = true
	if err := syncWorkerDir(root, outputRel); err != nil {
		_ = os.Remove(finalAbs)
		_ = syncWorkerDir(root, outputRel)
		return fail("output", "caption archive sync failed")
	}
	return nil
}

func transcribeDigits(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}
