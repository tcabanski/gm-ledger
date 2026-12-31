// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"gm-ledger/internal/chronicler"
	"gm-ledger/internal/ledger"
)

const (
	m4RehearseManifestLimit = 64 << 10
	m4RehearseStateLimit    = 1 << 20
	m4RehearseOutputLimit   = 4 << 20
	m4RehearseArtifactLimit = 24 << 20
	m4RehearseStateVersion  = 1
)

var (
	m4RehearseEnvPattern = regexp.MustCompile(`^synthetic-[a-z0-9-]{1,40}$`)
	m4RehearseSafeID     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	m4RehearseOperation  = regexp.MustCompile(`^m4-[0-9a-f]{64}$`)
)

type m4RehearseManifest struct {
	EnvironmentID    string            `json:"environmentId"`
	ReleaseManifest  string            `json:"releaseManifest"`
	PreviewHash      string            `json:"previewHash"`
	Edition          string            `json:"edition"`
	CampaignID       string            `json:"campaignId"`
	PlayedSlotID     string            `json:"playedSlotId"`
	CampaignRevision int64             `json:"campaignRevision"`
	NextTitle        string            `json:"nextTitle"`
	NextTeaser       string            `json:"nextTeaser"`
	EffectsStateDir  string            `json:"effectsStateDir"`
	Discord          m4RehearseDiscord `json:"discord"`
	Foundry          m4RehearseFoundry `json:"foundry"`
}

type m4RehearseDiscord struct {
	Enabled   bool   `json:"enabled"`
	GuildID   string `json:"guildId"`
	ChannelID string `json:"channelId"`
}

type m4RehearseFoundry struct {
	Enabled bool   `json:"enabled"`
	World   string `json:"world"`
}

type m4WorkerPreview struct {
	EnvironmentID string                `json:"environmentId"`
	RunID         string                `json:"runId"`
	Edition       string                `json:"edition"`
	RequestHash   string                `json:"requestHash"`
	PreviewHash   string                `json:"previewHash"`
	Files         []m4WorkerPreviewFile `json:"files"`
}

type m4WorkerPreviewFile struct {
	Path         string `json:"path"`
	Kind         string `json:"kind,omitempty"`
	Operation    string `json:"operation"`
	BaseHash     string `json:"baseHash"`
	IntendedHash string `json:"intendedHash"`
	Mode         uint32 `json:"mode"`
	Revision     int    `json:"revision,omitempty"`
}

type m4WorkerApply struct {
	EnvironmentID string                     `json:"environmentId"`
	RunID         string                     `json:"runId"`
	Edition       string                     `json:"edition"`
	PreviewHash   string                     `json:"previewHash"`
	Files         []chronicler.M4ReceiptFile `json:"files"`
	Verified      bool                       `json:"verified"`
	Delivery      string                     `json:"delivery"`
}

type m4ReleaseManifestPaths struct {
	EnvironmentID string `json:"environmentId"`
	FixtureDir    string `json:"fixtureDir"`
	FixtureRoot   string `json:"fixtureRoot"`
	VaultDir      string `json:"vaultDir"`
	VaultRoot     string `json:"vaultRoot"`
	CampaignDir   string `json:"campaignDir"`
	StateDir      string `json:"stateDir"`
	RunID         string `json:"runId"`
	Edition       string `json:"edition"`
	Number        int    `json:"number"`
	Title         string `json:"title"`
	ResultPath    string `json:"resultPath"`
	Output        string `json:"output"`
	ArchivePath   string `json:"archivePath"`
}

type m4JoinedState struct {
	Version         int                              `json:"version"`
	ManifestDigest  string                           `json:"manifestDigest"`
	EnvironmentID   string                           `json:"environmentId"`
	RunID           string                           `json:"runId"`
	Edition         string                           `json:"edition"`
	PreviewHash     string                           `json:"previewHash"`
	ReceiptDigest   string                           `json:"receiptDigest"`
	NextPreview     ledger.M4NextContentPreview      `json:"nextPreview"`
	NextApplication *ledger.M4NextContentApplication `json:"nextApplication,omitempty"`
}

type m4RehearseOutput struct {
	EnvironmentID       string                          `json:"environmentId"`
	RunID               string                          `json:"runId"`
	Edition             string                          `json:"edition"`
	PreviewHash         string                          `json:"previewHash"`
	CampaignDestination string                          `json:"campaignDestination"`
	Receipt             chronicler.M4ReleaseReceipt     `json:"receipt"`
	NextContent         ledger.M4NextContentApplication `json:"nextContent"`
	Effects             ledger.M4EffectsResult          `json:"effects"`
}

func m4Owner(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

func m4ScanNoDuplicates(decoder *json.Decoder, depth int) error {
	if depth > 64 {
		return errors.New("invalid JSON")
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]bool)
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok || seen[key] {
				return errors.New("invalid JSON")
			}
			seen[key] = true
			if err := m4ScanNoDuplicates(decoder, depth+1); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim('}') {
			return errors.New("invalid JSON")
		}
	case '[':
		for decoder.More() {
			if err := m4ScanNoDuplicates(decoder, depth+1); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim(']') {
			return errors.New("invalid JSON")
		}
	default:
		return errors.New("invalid JSON")
	}
	return nil
}

func m4CheckJSONNoDuplicates(data []byte) error {
	if !utf8.Valid(data) {
		return errors.New("invalid JSON")
	}
	return m4ScanNoDuplicates(json.NewDecoder(bytes.NewReader(data)), 0)
}

func m4StrictJSON(data []byte, target any) error {
	if err := m4CheckJSONNoDuplicates(data); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return errors.New("invalid JSON")
	}
	return nil
}

func m4ReadPrivateRegular(path string, max int64, exact0600 bool) ([]byte, error) {
	linfo, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() || !m4Owner(linfo) {
		return nil, errors.New("private file invalid")
	}
	stat, ok := linfo.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		return nil, errors.New("private file invalid")
	}
	perm := linfo.Mode().Perm()
	if exact0600 && perm != 0o600 || !exact0600 && perm&0o077 != 0 {
		return nil, errors.New("private file invalid")
	}
	if linfo.Size() < 1 || linfo.Size() > max {
		return nil, errors.New("private file invalid")
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("private file unavailable")
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(linfo, info) || !m4Owner(info) ||
		info.Size() < 1 || info.Size() > max {
		return nil, errors.New("private file changed")
	}
	data, err := io.ReadAll(io.LimitReader(file, max+1))
	if err != nil || len(data) < 1 || int64(len(data)) > max {
		return nil, errors.New("private file unreadable")
	}
	return data, nil
}

func m4ResolveInside(root, raw string) (string, error) {
	if raw == "" || strings.ContainsRune(raw, 0) || strings.Contains(raw, "\\") {
		return "", errors.New("path invalid")
	}
	var abs string
	if filepath.IsAbs(raw) {
		if filepath.Clean(raw) != raw {
			return "", errors.New("path invalid")
		}
		abs = raw
	} else {
		if raw == "." || filepath.Clean(raw) != raw || !filepath.IsLocal(raw) {
			return "", errors.New("path invalid")
		}
		abs = filepath.Join(root, raw)
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || !filepath.IsLocal(rel) {
		return "", errors.New("path outside sandbox")
	}
	return abs, nil
}

func m4CheckChain(root, abs string, requireExists bool) error {
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || !filepath.IsLocal(rel) {
		return errors.New("path outside sandbox")
	}
	parts := strings.Split(rel, string(filepath.Separator))
	cur := root
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return errors.New("path invalid")
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			if requireExists {
				return err
			}
			return nil
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("path symlink or unavailable")
		}
		if i < len(parts)-1 && !info.IsDir() {
			return errors.New("path parent invalid")
		}
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil || resolved != abs {
		return errors.New("path contains symlink")
	}
	return nil
}

func m4ValidateSandbox(root, environment string) error {
	if !m4RehearseEnvPattern.MatchString(environment) {
		return errors.New("LEDGER_ENV must be synthetic-<lowercase>")
	}
	if root == "" || !filepath.IsAbs(root) || root == string(filepath.Separator) || filepath.Clean(root) != root {
		return errors.New("LEDGER_SANDBOX must be absolute and canonical")
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || resolved != root {
		return errors.New("LEDGER_SANDBOX must not contain symlinks")
	}
	info, err := os.Lstat(root)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || !m4Owner(info) || info.Mode().Perm() != 0o700 {
		return errors.New("LEDGER_SANDBOX must be an owner-only 0700 directory")
	}
	return nil
}

func m4ValidLowerHex(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func m4ValidText(value string, max int) bool {
	return utf8.ValidString(value) && value != "" && len(value) <= max &&
		strings.TrimSpace(value) == value && !strings.ContainsAny(value, "\r\n\x00")
}

func m4ValidateRehearseManifest(manifest *m4RehearseManifest, environment string) error {
	if manifest.EnvironmentID != environment {
		return errors.New("manifest environment mismatch")
	}
	if manifest.ReleaseManifest == "" || !m4SafeRelativePath(manifest.ReleaseManifest) {
		return errors.New("release manifest path invalid")
	}
	if !m4ValidLowerHex(manifest.PreviewHash) {
		return errors.New("previewHash must be the exact 64-hex worker preview hash")
	}
	if !m4ValidText(manifest.Edition, 256) {
		return errors.New("edition invalid")
	}
	if !m4RehearseSafeID.MatchString(manifest.CampaignID) || !m4RehearseSafeID.MatchString(manifest.PlayedSlotID) {
		return errors.New("campaign or played slot id invalid")
	}
	if manifest.CampaignRevision < 1 {
		return errors.New("campaignRevision must be the exact approved revision")
	}
	if !m4ValidText(manifest.NextTitle, 200) || !m4ValidText(manifest.NextTeaser, 4096) {
		return errors.New("next content invalid")
	}
	if manifest.EffectsStateDir == "" || !m4SafeRelativePath(manifest.EffectsStateDir) {
		return errors.New("effectsStateDir invalid")
	}
	if manifest.Discord.Enabled {
		if !m4RehearseSafeID.MatchString(manifest.Discord.GuildID) || !m4RehearseSafeID.MatchString(manifest.Discord.ChannelID) {
			return errors.New("discord fake route invalid")
		}
	}
	if manifest.Foundry.Enabled && !m4ValidText(manifest.Foundry.World, 200) {
		return errors.New("foundry fake world invalid")
	}
	return nil
}

func m4SafeRelativePath(value string) bool {
	if value == "" || !filepath.IsLocal(value) || value == "." || filepath.Clean(value) != value ||
		strings.ContainsAny(value, "\\\x00") {
		return false
	}
	for _, part := range strings.Split(value, string(filepath.Separator)) {
		if part == "" || part == "." || part == ".." || strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}

func m4PathsOverlap(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if a == b {
		return true
	}
	return strings.HasPrefix(a, b+string(filepath.Separator)) || strings.HasPrefix(b, a+string(filepath.Separator))
}

func m4WorkerReleasePaths(root, manifestAbs string) ([]string, m4ReleaseManifestPaths, error) {
	data, err := m4ReadPrivateRegular(manifestAbs, m4RehearseManifestLimit, false)
	if err != nil {
		return nil, m4ReleaseManifestPaths{}, err
	}
	if err := m4CheckJSONNoDuplicates(data); err != nil {
		return nil, m4ReleaseManifestPaths{}, err
	}
	var paths m4ReleaseManifestPaths
	if err := json.Unmarshal(data, &paths); err != nil {
		return nil, m4ReleaseManifestPaths{}, errors.New("release manifest invalid")
	}
	raws := []string{}
	for _, value := range []string{paths.FixtureDir, paths.FixtureRoot, paths.VaultDir, paths.VaultRoot, paths.StateDir} {
		if value != "" {
			raws = append(raws, value)
		}
	}
	if paths.StateDir == "" {
		raws = append(raws, "m4-rehearsal-state")
	}
	resultRaw := paths.ResultPath
	if resultRaw == "" {
		resultRaw = paths.Output
	}
	if resultRaw == "" && paths.RunID != "" {
		resultRaw = filepath.Join("model-state", paths.RunID, "result.json")
	}
	if resultRaw != "" {
		raws = append(raws, resultRaw)
	}
	archiveRaw := paths.ArchivePath
	if archiveRaw == "" && paths.RunID != "" && resultRaw != "" {
		resultAbs, resolveErr := m4ResolveInside(root, resultRaw)
		if resolveErr == nil {
			archiveRaw = filepath.Join(filepath.Dir(resultAbs), paths.RunID+".zip")
		}
	}
	if archiveRaw != "" {
		raws = append(raws, archiveRaw)
	}
	out := []string{manifestAbs}
	for _, raw := range raws {
		abs, err := m4ResolveInside(root, raw)
		if err != nil {
			return nil, m4ReleaseManifestPaths{}, err
		}
		out = append(out, abs)
	}
	return out, paths, nil
}

const m4FixtureMarkerLimit = 1 << 10

func m4ReadFixtureMarker(path string) ([]byte, error) {
	linfo, err := os.Lstat(path)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() ||
		!m4Owner(linfo) || linfo.Size() < 1 || linfo.Size() > m4FixtureMarkerLimit {
		return nil, errors.New("fixture marker invalid")
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("fixture marker unavailable")
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(linfo, info) ||
		!m4Owner(info) || info.Size() < 1 || info.Size() > m4FixtureMarkerLimit {
		return nil, errors.New("fixture marker changed or invalid")
	}
	data, err := io.ReadAll(io.LimitReader(file, m4FixtureMarkerLimit+1))
	if err != nil || len(data) < 1 || len(data) > m4FixtureMarkerLimit {
		return nil, errors.New("fixture marker unreadable or oversized")
	}
	return data, nil
}

func m4ReadFixtureRegular(path string, max int64) ([]byte, error) {
	linfo, err := os.Lstat(path)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() || !m4Owner(linfo) ||
		linfo.Size() < 1 || linfo.Size() > max {
		return nil, errors.New("released fixture file invalid")
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("released fixture file unavailable")
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(linfo, info) || !m4Owner(info) ||
		info.Size() < 1 || info.Size() > max {
		return nil, errors.New("released fixture file changed")
	}
	data, err := io.ReadAll(io.LimitReader(file, max+1))
	if err != nil || len(data) < 1 || int64(len(data)) > max {
		return nil, errors.New("released fixture file unreadable")
	}
	return data, nil
}

func m4ValidateFixtureDir(abs, environment string) error {
	if !filepath.IsAbs(abs) || filepath.Clean(abs) != abs {
		return errors.New("fixture root path invalid")
	}
	info, err := os.Lstat(abs)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() ||
		!m4Owner(info) || info.Mode().Perm() != 0o700 {
		return errors.New("fixture root must be an owner-only 0700 directory")
	}
	found := false
	for _, name := range []string{".gm-ledger-m4-rehearsal", ".gm-ledger-synthetic"} {
		marker := filepath.Join(abs, name)
		if _, err := os.Lstat(marker); errors.Is(err, os.ErrNotExist) {
			continue
		}
		data, err := m4ReadFixtureMarker(marker)
		if err != nil {
			return err
		}
		if strings.TrimRight(string(data), "\r\n") != environment {
			return errors.New("fixture marker does not match LEDGER_ENV")
		}
		found = true
	}
	if !found {
		return errors.New("fixture marker is missing")
	}
	return nil
}

func m4FixtureRoot(root, environment string, meta m4ReleaseManifestPaths) (string, error) {
	raw := ""
	for _, value := range []string{meta.FixtureDir, meta.FixtureRoot, meta.VaultDir, meta.VaultRoot} {
		if value == "" {
			continue
		}
		if raw != "" {
			return "", errors.New("ambiguous fixture root path")
		}
		raw = value
	}
	if raw == "" {
		return "", errors.New("fixture root is missing")
	}
	abs, err := m4ResolveInside(root, raw)
	if err != nil || abs == root || !strings.HasPrefix(abs, root+string(filepath.Separator)) {
		return "", errors.New("fixture root must be a child of the sandbox")
	}
	if err := m4CheckChain(root, abs, true); err != nil {
		return "", errors.New("fixture root path invalid")
	}
	top := strings.Split(filepath.ToSlash(strings.TrimPrefix(abs, root+string(filepath.Separator))), "/")[0]
	switch top {
	case "source", "editorial-state", "model-state":
		return "", errors.New("fixture root overlaps private worker paths")
	}
	if err := m4ValidateFixtureDir(abs, environment); err != nil {
		return "", err
	}
	return abs, nil
}

func m4PrepareEffectsStateDir(root, raw string, forbidden []string) (string, error) {
	abs, err := m4ResolveInside(root, raw)
	if err != nil || abs == root {
		return "", errors.New("effects state path invalid")
	}
	top := strings.Split(filepath.ToSlash(strings.TrimPrefix(abs, root+string(filepath.Separator))), "/")[0]
	switch top {
	case "source", "editorial-state", "model-state", "managed-spool":
		return "", errors.New("effects state overlaps private worker paths")
	}
	for _, path := range forbidden {
		if m4PathsOverlap(abs, path) {
			return "", errors.New("effects state overlaps release fixture or manifest")
		}
	}
	if err := m4CheckChain(root, abs, false); err != nil {
		return "", errors.New("effects state path invalid")
	}
	info, err := os.Lstat(abs)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(abs, 0o700); err != nil {
			return "", errors.New("effects state unavailable")
		}
		info, err = os.Lstat(abs)
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || !m4Owner(info) || info.Mode().Perm() != 0o700 {
		return "", errors.New("effects state must be an owner-only 0700 directory")
	}
	return abs, nil
}

func m4EnsurePrivateDir(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(path, 0o700); err != nil {
			return errors.New("private directory unavailable")
		}
		info, err = os.Lstat(path)
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || !m4Owner(info) || info.Mode().Perm() != 0o700 {
		return errors.New("private directory must be owner-only 0700")
	}
	return nil
}

type m4RehearseLock struct {
	file *os.File
}

func (l *m4RehearseLock) release() {
	if l == nil || l.file == nil {
		return
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	_ = l.file.Close()
	l.file = nil
}

func m4AcquireRehearseLock(dir, name string) (*m4RehearseLock, error) {
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name ||
		strings.ContainsAny(name, "/\\\x00") || len(name) > 200 {
		return nil, errors.New("rehearsal lock name invalid")
	}
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, errors.New("rehearsal lock unavailable")
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !m4Owner(info) || info.Mode().Perm() != 0o600 {
		_ = f.Close()
		return nil, errors.New("invalid rehearsal lock")
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, errors.New("rehearsal already in progress")
	}
	return &m4RehearseLock{file: f}, nil
}

func m4RehearseWorkerBinary() (string, error) {
	raw := os.Getenv("LEDGER_M4_WORKER_BIN")
	if raw == "" || !filepath.IsAbs(raw) || filepath.Clean(raw) != raw {
		return "", errors.New("LEDGER_M4_WORKER_BIN must be an absolute worker binary path")
	}
	resolved, err := filepath.EvalSymlinks(raw)
	if err != nil || resolved != raw {
		return "", errors.New("LEDGER_M4_WORKER_BIN must not contain symlinks")
	}
	info, err := os.Lstat(raw)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || !m4Owner(info) ||
		info.Mode().Perm()&0o022 != 0 || info.Mode().Perm()&0o100 == 0 {
		return "", errors.New("LEDGER_M4_WORKER_BIN must be an owner-executable regular binary")
	}
	return raw, nil
}

func m4RunWorker(ctx context.Context, binary, root, environment string, args ...string) ([]byte, error) {
	if len(args) == 0 {
		return nil, errors.New("worker command required")
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = []string{
		"LEDGER_ENV=" + environment,
		"LEDGER_SANDBOX=" + root,
		chronicler.M4RehearsalFlagEnv + "=1",
		chronicler.M4RehearsalIDEnv + "=" + environment,
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("worker %s failed", args[0])
	}
	if stdout.Len() == 0 || stdout.Len() > m4RehearseOutputLimit {
		return nil, fmt.Errorf("worker %s output invalid", args[0])
	}
	return stdout.Bytes(), nil
}

func m4WorkerReleasePreview(ctx context.Context, binary, root, environment, manifestPath string) (m4WorkerPreview, error) {
	data, err := m4RunWorker(ctx, binary, root, environment, "release-preview", manifestPath)
	if err != nil {
		return m4WorkerPreview{}, err
	}
	var preview m4WorkerPreview
	if err := m4StrictJSON(data, &preview); err != nil {
		return m4WorkerPreview{}, errors.New("worker preview invalid")
	}
	if preview.EnvironmentID != environment || !m4RehearseSafeID.MatchString(preview.RunID) ||
		!m4ValidText(preview.Edition, 256) || !m4ValidLowerHex(preview.RequestHash) ||
		!m4ValidLowerHex(preview.PreviewHash) || len(preview.Files) == 0 || len(preview.Files) > 64 {
		return m4WorkerPreview{}, errors.New("worker preview binding invalid")
	}
	seen := make(map[string]bool, len(preview.Files))
	for _, file := range preview.Files {
		if !m4SafeRelativePath(file.Path) || seen[file.Path] || !m4ValidLowerHex(file.IntendedHash) ||
			file.BaseHash != "" && !m4ValidLowerHex(file.BaseHash) {
			return m4WorkerPreview{}, errors.New("worker preview file invalid")
		}
		switch file.Operation {
		case "create", "replace", "append":
		default:
			return m4WorkerPreview{}, errors.New("worker preview operation invalid")
		}
		seen[file.Path] = true
	}
	return preview, nil
}

func m4WorkerReleaseApply(ctx context.Context, binary, root, environment, manifestPath string,
	meta m4ReleaseManifestPaths, preview m4WorkerPreview, previewHash, edition string) (chronicler.M4ReleaseReceipt, error) {
	if preview.EnvironmentID != environment || preview.PreviewHash != previewHash || preview.Edition != edition {
		return chronicler.M4ReleaseReceipt{}, errors.New("approval does not match exact preview hash and edition")
	}
	data, err := m4RunWorker(ctx, binary, root, environment, "release-apply", manifestPath, previewHash, edition)
	if err != nil {
		return chronicler.M4ReleaseReceipt{}, err
	}
	var out m4WorkerApply
	if err := m4StrictJSON(data, &out); err != nil {
		return chronicler.M4ReleaseReceipt{}, errors.New("worker apply receipt invalid")
	}
	if out.EnvironmentID != environment || out.RunID != preview.RunID || out.Edition != edition ||
		out.PreviewHash != previewHash || !out.Verified || out.Delivery != "none" ||
		len(out.Files) != len(preview.Files) {
		return chronicler.M4ReleaseReceipt{}, errors.New("worker apply receipt binding invalid")
	}
	planned := make(map[string]m4WorkerPreviewFile, len(preview.Files))
	for _, file := range preview.Files {
		planned[file.Path] = file
	}
	seen := make(map[string]bool, len(out.Files))
	for _, file := range out.Files {
		want, ok := planned[file.Path]
		if !m4SafeRelativePath(file.Path) || seen[file.Path] || !ok ||
			file.Operation != want.Operation || file.BaseHash != want.BaseHash ||
			file.IntendedHash != want.IntendedHash || file.State != "verified" || !file.Verified {
			return chronicler.M4ReleaseReceipt{}, errors.New("worker apply receipt does not match exact plan")
		}
		seen[file.Path] = true
	}
	if len(seen) != len(planned) {
		return chronicler.M4ReleaseReceipt{}, errors.New("worker apply receipt does not match exact plan")
	}
	return chronicler.M4ReleaseReceipt{
		EnvironmentID: out.EnvironmentID,
		RunID:         out.RunID,
		Edition:       out.Edition,
		CampaignDir:   meta.CampaignDir,
		Number:        meta.Number,
		Title:         meta.Title,
		Files:         append([]chronicler.M4ReceiptFile(nil), out.Files...),
		Verified:      out.Verified,
		Delivery:      out.Delivery,
	}, nil
}

func m4PlayerDocumentKind(kind string) bool {
	switch kind {
	case "full", "dramatic", "snarky", "limerick", "campaign so far":
		return true
	}
	return false
}

func m4ReleasedSessionBody(data []byte, number int, title string) (string, error) {
	text := strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) < 8 || lines[0] != fmt.Sprintf("# #%d: %s", number, title) ||
		lines[1] != "<!-- played-history -->" || lines[2] != "" || lines[3] == "" || lines[4] != "" ||
		lines[len(lines)-2] != "<!-- /played-history -->" || lines[len(lines)-1] != "" {
		return "", errors.New("released player document format invalid")
	}
	body := strings.Join(lines[5:len(lines)-2], "\n")
	if strings.TrimSpace(body) == "" {
		return "", errors.New("released player document empty")
	}
	return body, nil
}

func m4BuildDiscordAttachments(fixtureRoot string, receipt chronicler.M4ReleaseReceipt, preview m4WorkerPreview) ([]chronicler.SchedulerAttachment, []chronicler.SchedulerAttachmentDigest, error) {
	if !receipt.Verified || receipt.Delivery != "none" ||
		receipt.EnvironmentID == "" || receipt.EnvironmentID != preview.EnvironmentID ||
		receipt.RunID == "" || receipt.RunID != preview.RunID ||
		receipt.Edition == "" || receipt.Edition != preview.Edition {
		return nil, nil, errors.New("release receipt binding invalid")
	}
	if err := m4ValidateFixtureDir(fixtureRoot, receipt.EnvironmentID); err != nil {
		return nil, nil, err
	}
	planned := make(map[string]m4WorkerPreviewFile, len(preview.Files))
	for _, file := range preview.Files {
		planned[file.Path] = file
	}
	if len(planned) != len(preview.Files) || len(receipt.Files) != len(planned) {
		return nil, nil, errors.New("release receipt does not match exact preview")
	}
	var attachments []chronicler.SchedulerAttachment
	var expected []chronicler.SchedulerAttachmentDigest
	seenPaths := make(map[string]bool, len(receipt.Files))
	seenNames := make(map[string]bool)
	seenFull := false
	for _, file := range receipt.Files {
		want, ok := planned[file.Path]
		if !ok || seenPaths[file.Path] || file.Operation != want.Operation || file.BaseHash != want.BaseHash ||
			file.IntendedHash != want.IntendedHash || file.State != "verified" || !file.Verified ||
			!m4ValidLowerHex(file.IntendedHash) || !m4SafeRelativePath(file.Path) {
			return nil, nil, errors.New("release receipt does not match exact preview")
		}
		seenPaths[file.Path] = true
		if !m4PlayerDocumentKind(want.Kind) {
			continue
		}
		if want.Kind == "full" {
			seenFull = true
		}
		abs, err := m4ResolveInside(fixtureRoot, file.Path)
		if err != nil {
			return nil, nil, errors.New("released player file path invalid")
		}
		if err := m4CheckChain(fixtureRoot, abs, true); err != nil {
			return nil, nil, errors.New("released player file path invalid")
		}
		data, err := m4ReadFixtureRegular(abs, m4RehearseArtifactLimit)
		if err != nil {
			return nil, nil, errors.New("released player file unavailable")
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != file.IntendedHash {
			return nil, nil, errors.New("released player file digest mismatch")
		}
		doc := chronicler.Document{Kind: want.Kind, State: "accepted", Revision: want.Revision}
		if want.Kind == "campaign so far" {
			text := strings.ReplaceAll(strings.ReplaceAll(string(data), "\r\n", "\n"), "\r", "\n")
			doc.Text = strings.TrimRight(text, "\n")
		} else {
			body, err := m4ReleasedSessionBody(data, receipt.Number, receipt.Title)
			if err != nil {
				return nil, nil, err
			}
			doc.Text = body
		}
		pdf, err := chronicler.RenderM4PlayerPDF(receipt.Title, doc)
		if err != nil || len(pdf) == 0 || len(pdf) > m4RehearseArtifactLimit {
			return nil, nil, errors.New("released player PDF render failed")
		}
		base := filepath.Base(file.Path)
		if filepath.Ext(base) != ".md" {
			return nil, nil, errors.New("released player filename invalid")
		}
		name := strings.TrimSuffix(base, ".md") + ".pdf"
		if seenNames[name] {
			return nil, nil, errors.New("duplicate released player PDF filename")
		}
		seenNames[name] = true
		pdfSum := sha256.Sum256(pdf)
		attachments = append(attachments, chronicler.SchedulerAttachment{Filename: name, Bytes: pdf})
		expected = append(expected, chronicler.SchedulerAttachmentDigest{
			Filename: name, SHA256: hex.EncodeToString(pdfSum[:]),
		})
	}
	if len(seenPaths) != len(planned) || len(attachments) == 0 || !seenFull {
		return nil, nil, errors.New("release contains no accepted player document")
	}
	sort.Slice(attachments, func(i, j int) bool { return attachments[i].Filename < attachments[j].Filename })
	sort.Slice(expected, func(i, j int) bool { return expected[i].Filename < expected[j].Filename })
	return attachments, expected, nil
}

func m4CheckFakeDiscordAttachments(files []chronicler.SchedulerAttachment, expected []chronicler.SchedulerAttachmentDigest) error {
	if len(files) == 0 || len(files) != len(expected) {
		return errors.New("fake Discord attachment set mismatch")
	}
	got := make(map[string]string, len(files))
	for _, file := range files {
		if file.Filename == "" || filepath.Base(file.Filename) != file.Filename ||
			strings.ContainsAny(file.Filename, "/\\\x00") || filepath.Ext(file.Filename) != ".pdf" || len(file.Bytes) == 0 {
			return errors.New("fake Discord attachment invalid")
		}
		if _, duplicate := got[file.Filename]; duplicate {
			return errors.New("fake Discord attachment duplicate")
		}
		sum := sha256.Sum256(file.Bytes)
		got[file.Filename] = hex.EncodeToString(sum[:])
	}
	want := make(map[string]string, len(expected))
	for _, file := range expected {
		if file.Filename == "" || filepath.Base(file.Filename) != file.Filename ||
			strings.ContainsAny(file.Filename, "/\\\x00") || filepath.Ext(file.Filename) != ".pdf" ||
			!m4ValidLowerHex(file.SHA256) || want[file.Filename] != "" {
			return errors.New("fake Discord expected attachment invalid")
		}
		want[file.Filename] = file.SHA256
	}
	for name, hash := range want {
		if got[name] != hash {
			return errors.New("fake Discord attachment hash mismatch")
		}
	}
	return nil
}

func m4DigestJSON(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func m4JoinedStatePath(stateDir, runID string) (string, error) {
	if !m4RehearseSafeID.MatchString(runID) {
		return "", errors.New("joined run id invalid")
	}
	return filepath.Join(stateDir, "joined-"+runID+".json"), nil
}

func m4ValidateJoinedPreview(preview ledger.M4NextContentPreview) error {
	if !m4RehearseSafeID.MatchString(preview.CampaignID) || !m4RehearseSafeID.MatchString(preview.PlayedSlotID) ||
		preview.Revision < 1 {
		return errors.New("joined next preview invalid")
	}
	switch preview.State {
	case ledger.M4NextStateWaiting:
		if preview.Target != nil {
			return errors.New("joined next preview invalid")
		}
	case ledger.M4NextStateReady:
		if preview.Target == nil || !m4RehearseSafeID.MatchString(preview.Target.SlotID) ||
			preview.Target.SlotID == preview.PlayedSlotID {
			return errors.New("joined next preview invalid")
		}
	default:
		return errors.New("joined next preview invalid")
	}
	return nil
}

func m4JoinedNextApplicationValid(preview ledger.M4NextContentPreview, application ledger.M4NextContentApplication) bool {
	if application.CampaignID != preview.CampaignID || application.PlayedSlotID != preview.PlayedSlotID ||
		application.Revision < 1 {
		return false
	}
	switch preview.State {
	case ledger.M4NextStateReady:
		return application.State == ledger.M4NextStateReady && application.Target != nil &&
			preview.Target != nil && application.Target.SlotID == preview.Target.SlotID
	case ledger.M4NextStateWaiting:
		return application.State == ledger.M4NextStateWaiting && application.Target == nil
	}
	return false
}

func m4LoadJoinedState(path string) (*m4JoinedState, bool, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	data, err := m4ReadPrivateRegular(path, m4RehearseStateLimit, true)
	if err != nil {
		return nil, false, errors.New("joined state invalid")
	}
	var state m4JoinedState
	if err := m4StrictJSON(data, &state); err != nil {
		return nil, false, errors.New("joined state invalid")
	}
	if state.Version != m4RehearseStateVersion || !m4ValidLowerHex(state.ManifestDigest) ||
		state.EnvironmentID == "" || !m4RehearseSafeID.MatchString(state.RunID) ||
		state.Edition == "" || !m4ValidLowerHex(state.PreviewHash) ||
		state.ReceiptDigest != "" && !m4ValidLowerHex(state.ReceiptDigest) ||
		m4ValidateJoinedPreview(state.NextPreview) != nil {
		return nil, false, errors.New("joined state invalid")
	}
	if state.NextApplication != nil && !m4JoinedNextApplicationValid(state.NextPreview, *state.NextApplication) {
		return nil, false, errors.New("joined next content state invalid")
	}
	return &state, true, nil
}

func m4SaveJoinedState(stateDir, path string, state *m4JoinedState) error {
	if _, err := os.Lstat(path); err == nil {
		info, statErr := os.Lstat(path)
		if statErr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || !m4Owner(info) {
			return errors.New("joined state path invalid")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("joined state path invalid")
	}
	data, err := json.Marshal(state)
	if err != nil || len(data) == 0 || len(data) > m4RehearseStateLimit {
		return errors.New("joined state invalid")
	}
	tmp, err := os.CreateTemp(stateDir, ".m4-joined-*.tmp")
	if err != nil {
		return errors.New("joined state unavailable")
	}
	tmpName := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return errors.New("joined state unavailable")
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return errors.New("joined state unavailable")
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return errors.New("joined state unavailable")
	}
	if err := tmp.Close(); err != nil {
		return errors.New("joined state unavailable")
	}
	if err := os.Rename(tmpName, path); err != nil {
		return errors.New("joined state unavailable")
	}
	renamed = true
	dir, err := os.Open(stateDir)
	if err != nil {
		return errors.New("joined state unavailable")
	}
	defer func() { _ = dir.Close() }()
	if err := dir.Sync(); err != nil {
		return errors.New("joined state unavailable")
	}
	return nil
}

func m4PreflightNextContent(ctx context.Context, store *ledger.Store, manifest *m4RehearseManifest, workerNumber int, now time.Time) (ledger.M4NextContentPreview, error) {
	tx, err := store.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ledger.M4NextContentPreview{}, err
	}
	defer func() { _ = tx.Rollback() }()
	var revision int64
	if err := tx.QueryRowContext(ctx, `select revision from campaign where id = $1`, manifest.CampaignID).Scan(&revision); err != nil {
		return ledger.M4NextContentPreview{}, errors.New("authoritative campaign not found")
	}
	if revision != manifest.CampaignRevision {
		return ledger.M4NextContentPreview{}, errors.New("campaign revision does not match exact approved revision")
	}
	var number sql.NullInt64
	var start time.Time
	var duration int
	var skipped, cancelled, sessionZero bool
	err = tx.QueryRowContext(ctx, `
		select number, start_at, coalesce(duration_override_minutes, duration_minutes),
			skipped, cancelled, session_zero
		from slot
		where campaign_id = $1 and id = $2`,
		manifest.CampaignID, manifest.PlayedSlotID,
	).Scan(&number, &start, &duration, &skipped, &cancelled, &sessionZero)
	if err != nil {
		return ledger.M4NextContentPreview{}, errors.New("authoritative played slot not found")
	}
	if !number.Valid || number.Int64 < 1 || skipped || cancelled || sessionZero ||
		!start.Add(time.Duration(duration)*time.Minute).Before(now) {
		return ledger.M4NextContentPreview{}, errors.New("played slot is not a completed numbered slot")
	}
	if number.Int64 != int64(workerNumber) {
		return ledger.M4NextContentPreview{}, errors.New("played slot number does not match worker release session number")
	}
	title, teaser := manifest.NextTitle, manifest.NextTeaser
	preview, err := ledger.M4PreviewNextContent(ctx, tx, ledger.M4NextContentRequest{
		CampaignID: manifest.CampaignID, PlayedSlotID: manifest.PlayedSlotID,
		Title: &title, Teaser: &teaser, Now: now,
	})
	if err != nil {
		return ledger.M4NextContentPreview{}, err
	}
	if preview.CampaignID != manifest.CampaignID || preview.PlayedSlotID != manifest.PlayedSlotID ||
		preview.Revision != manifest.CampaignRevision || m4ValidateJoinedPreview(preview) != nil {
		return ledger.M4NextContentPreview{}, errors.New("next content preview does not match exact approved revision and slot")
	}
	if err := tx.Commit(); err != nil {
		return ledger.M4NextContentPreview{}, err
	}
	return preview, nil
}

func m4ApplyNextContentAndPersist(ctx context.Context, store *ledger.Store, stateDir, statePath string,
	state *m4JoinedState, now time.Time) (ledger.M4NextContentApplication, error) {
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		return ledger.M4NextContentApplication{}, err
	}
	defer func() { _ = tx.Rollback() }()
	application, err := ledger.M4ApplyNextContent(ctx, tx, state.NextPreview, now)
	if err != nil {
		return ledger.M4NextContentApplication{}, err
	}
	if err := tx.Commit(); err != nil {
		return ledger.M4NextContentApplication{}, err
	}
	if !m4JoinedNextApplicationValid(state.NextPreview, application) {
		return ledger.M4NextContentApplication{}, errors.New("next content exact readback mismatch")
	}
	copied := application
	state.NextApplication = &copied
	if err := m4SaveJoinedState(stateDir, statePath, state); err != nil {
		return ledger.M4NextContentApplication{}, err
	}
	return application, nil
}

func m4FakeReceiptPath(dir, kind, operationID string) (string, error) {
	if !m4RehearseOperation.MatchString(operationID) {
		return "", errors.New("fake effect operation id invalid")
	}
	if kind != "discord" && kind != "foundry" {
		return "", errors.New("fake effect kind invalid")
	}
	return filepath.Join(dir, kind+"-"+operationID+".json"), nil
}

func m4ReadFakeReceipt(path string, target any) (bool, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	data, err := m4ReadPrivateRegular(path, m4RehearseOutputLimit, true)
	if err != nil {
		return false, err
	}
	if err := m4StrictJSON(data, target); err != nil {
		return false, err
	}
	return true, nil
}

func m4WriteFakeReceipt(dir, path string, value any) error {
	if err := m4EnsurePrivateDir(dir); err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		return errors.New("fake receipt already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("fake receipt path invalid")
	}
	data, err := json.Marshal(value)
	if err != nil || len(data) == 0 || len(data) > m4RehearseStateLimit {
		return errors.New("fake receipt invalid")
	}
	tmp, err := os.CreateTemp(dir, ".fake-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	renamed = true
	entry, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = entry.Close() }()
	return entry.Sync()
}

type m4FakeDiscord struct {
	Dir      string
	Expected []chronicler.SchedulerAttachmentDigest
	sent     bool
}

func (f *m4FakeDiscord) SendDiscordNotes(_ context.Context, in ledger.M4DiscordSend) (chronicler.SchedulerNotesReceipt, error) {
	if err := m4CheckFakeDiscordAttachments(in.Attachments, f.Expected); err != nil {
		return chronicler.SchedulerNotesReceipt{}, err
	}
	path, err := m4FakeReceiptPath(f.Dir, "discord", in.OperationID)
	if err != nil {
		return chronicler.SchedulerNotesReceipt{}, err
	}
	var receipt chronicler.SchedulerNotesReceipt
	found, err := m4ReadFakeReceipt(path, &receipt)
	if err != nil {
		return chronicler.SchedulerNotesReceipt{}, err
	}
	if !found {
		digests := make([]chronicler.SchedulerAttachmentDigest, 0, len(in.Attachments))
		for _, attachment := range in.Attachments {
			sum := sha256.Sum256(attachment.Bytes)
			digests = append(digests, chronicler.SchedulerAttachmentDigest{
				Filename: attachment.Filename, SHA256: hex.EncodeToString(sum[:]),
			})
		}
		sort.Slice(digests, func(i, j int) bool { return digests[i].Filename < digests[j].Filename })
		sum := sha256.Sum256([]byte("m4-fake-discord:" + in.OperationID))
		id := binary.BigEndian.Uint64(sum[:8]) & (uint64(1<<63) - 1)
		if id == 0 {
			id = 1
		}
		receipt = chronicler.SchedulerNotesReceipt{
			Status: "sent", MessageID: strconv.FormatUint(id, 10), Attachments: digests,
		}
		if err := m4WriteFakeReceipt(f.Dir, path, receipt); err != nil {
			return chronicler.SchedulerNotesReceipt{}, err
		}
	}
	f.sent = true
	// The fake accepted and persisted the receipt, but loses the reply once.
	return chronicler.SchedulerNotesReceipt{}, context.DeadlineExceeded
}

func (f *m4FakeDiscord) ReadDiscordNotesReceipt(_ context.Context, operationID string) (chronicler.SchedulerNotesReceipt, bool, error) {
	if f.sent {
		return chronicler.SchedulerNotesReceipt{}, false, nil
	}
	path, err := m4FakeReceiptPath(f.Dir, "discord", operationID)
	if err != nil {
		return chronicler.SchedulerNotesReceipt{}, false, err
	}
	var receipt chronicler.SchedulerNotesReceipt
	found, err := m4ReadFakeReceipt(path, &receipt)
	return receipt, found, err
}

type m4FakeFoundry struct {
	Dir string
}

func (f *m4FakeFoundry) QueueFoundryUpdate(_ context.Context, in ledger.M4FoundryQueue) (chronicler.FoundryReceipt, error) {
	path, err := m4FakeReceiptPath(f.Dir, "foundry", in.OperationID)
	if err != nil {
		return chronicler.FoundryReceipt{}, err
	}
	var receipt chronicler.FoundryReceipt
	found, err := m4ReadFakeReceipt(path, &receipt)
	if err != nil {
		return chronicler.FoundryReceipt{}, err
	}
	if found {
		return receipt, nil
	}
	receipt = chronicler.FoundryReceipt{Queued: true}
	if err := m4WriteFakeReceipt(f.Dir, path, receipt); err != nil {
		return chronicler.FoundryReceipt{}, err
	}
	return receipt, nil
}

func (f *m4FakeFoundry) ReadFoundryUpdateReceipt(_ context.Context, operationID string) (chronicler.FoundryReceipt, bool, error) {
	path, err := m4FakeReceiptPath(f.Dir, "foundry", operationID)
	if err != nil {
		return chronicler.FoundryReceipt{}, false, err
	}
	var receipt chronicler.FoundryReceipt
	found, err := m4ReadFakeReceipt(path, &receipt)
	return receipt, found, err
}

func m4RunJoinedRehearsal(ctx context.Context, root, environment, role, manifestPath string) (m4RehearseOutput, error) {
	if value := os.Getenv(chronicler.M4RehearsalFlagEnv); value != "" && value != "1" {
		return m4RehearseOutput{}, errors.New("M4 rehearsal flag must 1 when set")
	}
	if value := os.Getenv(chronicler.M4RehearsalIDEnv); value != "" && value != environment {
		return m4RehearseOutput{}, errors.New("M4 rehearsal environment mismatch")
	}
	if err := m4ValidateSandbox(root, environment); err != nil {
		return m4RehearseOutput{}, err
	}
	if manifestPath == "" || !filepath.IsAbs(manifestPath) || filepath.Clean(manifestPath) != manifestPath {
		return m4RehearseOutput{}, errors.New("rehearsal manifest path must be absolute and canonical")
	}
	if err := m4CheckChain(root, manifestPath, true); err != nil {
		return m4RehearseOutput{}, errors.New("rehearsal manifest path invalid")
	}
	manifestData, err := m4ReadPrivateRegular(manifestPath, m4RehearseManifestLimit, false)
	if err != nil {
		return m4RehearseOutput{}, errors.New("rehearsal manifest rejected")
	}
	var manifest m4RehearseManifest
	if err := m4StrictJSON(manifestData, &manifest); err != nil {
		return m4RehearseOutput{}, errors.New("rehearsal manifest rejected")
	}
	if err := m4ValidateRehearseManifest(&manifest, environment); err != nil {
		return m4RehearseOutput{}, err
	}
	workerManifest, err := m4ResolveInside(root, manifest.ReleaseManifest)
	if err != nil {
		return m4RehearseOutput{}, errors.New("release manifest path invalid")
	}
	if err := m4CheckChain(root, workerManifest, true); err != nil {
		return m4RehearseOutput{}, errors.New("release manifest path invalid")
	}
	workerPaths, workerMeta, err := m4WorkerReleasePaths(root, workerManifest)
	if err != nil {
		return m4RehearseOutput{}, err
	}
	fixtureRoot, err := m4FixtureRoot(root, environment, workerMeta)
	if err != nil {
		return m4RehearseOutput{}, err
	}
	if !m4RehearseSafeID.MatchString(workerMeta.RunID) {
		return m4RehearseOutput{}, errors.New("release manifest run id invalid")
	}
	if workerMeta.Number < 1 {
		return m4RehearseOutput{}, errors.New("release manifest session number invalid")
	}
	forbidden := append(workerPaths, manifestPath)
	effectsState, err := m4PrepareEffectsStateDir(root, manifest.EffectsStateDir, forbidden)
	if err != nil {
		return m4RehearseOutput{}, err
	}
	joinedLock, err := m4AcquireRehearseLock(effectsState, "joined-"+workerMeta.RunID+".lock")
	if err != nil {
		return m4RehearseOutput{}, err
	}
	defer joinedLock.release()
	workerBinary, err := m4RehearseWorkerBinary()
	if err != nil {
		return m4RehearseOutput{}, err
	}
	store, err := ledger.Open(ctx, root, environment, role, false)
	if err != nil {
		return m4RehearseOutput{}, errors.New("database open failed")
	}
	defer func() { _ = store.DB.Close() }()

	preview, err := m4WorkerReleasePreview(ctx, workerBinary, root, environment, workerManifest)
	if err != nil {
		return m4RehearseOutput{}, err
	}
	if preview.EnvironmentID != manifest.EnvironmentID || preview.RunID != workerMeta.RunID ||
		preview.Edition != workerMeta.Edition || preview.Edition != manifest.Edition ||
		preview.PreviewHash != manifest.PreviewHash {
		return m4RehearseOutput{}, errors.New("explicit approval does not match exact worker preview hash and edition")
	}
	manifestDigest, err := m4DigestJSON(manifest)
	if err != nil {
		return m4RehearseOutput{}, errors.New("manifest binding unavailable")
	}
	statePath, err := m4JoinedStatePath(effectsState, preview.RunID)
	if err != nil {
		return m4RehearseOutput{}, err
	}
	state, exists, err := m4LoadJoinedState(statePath)
	if err != nil {
		return m4RehearseOutput{}, err
	}
	if exists && (state.ManifestDigest != manifestDigest || state.EnvironmentID != environment ||
		state.RunID != preview.RunID || state.Edition != manifest.Edition ||
		state.PreviewHash != manifest.PreviewHash ||
		state.NextPreview.CampaignID != manifest.CampaignID ||
		state.NextPreview.PlayedSlotID != manifest.PlayedSlotID ||
		state.NextPreview.Revision != manifest.CampaignRevision) {
		return m4RehearseOutput{}, errors.New("joined rehearsal manifest conflicts with existing exact plan")
	}

	var nextPreview ledger.M4NextContentPreview
	if exists {
		nextPreview = state.NextPreview
	} else {
		nextPreview, err = m4PreflightNextContent(ctx, store, &manifest, workerMeta.Number, time.Now().UTC())
		if err != nil {
			return m4RehearseOutput{}, err
		}
		state = &m4JoinedState{
			Version: m4RehearseStateVersion, ManifestDigest: manifestDigest,
			EnvironmentID: environment, RunID: preview.RunID, Edition: manifest.Edition,
			PreviewHash: manifest.PreviewHash, ReceiptDigest: "", NextPreview: nextPreview,
		}
		if err := m4SaveJoinedState(effectsState, statePath, state); err != nil {
			return m4RehearseOutput{}, err
		}
	}

	receipt, err := m4WorkerReleaseApply(ctx, workerBinary, root, environment, workerManifest,
		workerMeta, preview, manifest.PreviewHash, manifest.Edition)
	if err != nil {
		return m4RehearseOutput{}, err
	}
	receiptDigest, err := m4DigestJSON(receipt)
	if err != nil {
		return m4RehearseOutput{}, errors.New("worker receipt binding unavailable")
	}
	if state.ReceiptDigest != "" {
		if state.ReceiptDigest != receiptDigest {
			return m4RehearseOutput{}, errors.New("worker receipt changed for existing exact plan")
		}
	} else {
		state.ReceiptDigest = receiptDigest
		if err := m4SaveJoinedState(effectsState, statePath, state); err != nil {
			return m4RehearseOutput{}, err
		}
	}

	var application ledger.M4NextContentApplication
	if state.NextApplication != nil {
		application = *state.NextApplication
		if !m4JoinedNextApplicationValid(state.NextPreview, application) {
			return m4RehearseOutput{}, errors.New("joined next content readback invalid")
		}
	} else {
		application, err = m4ApplyNextContentAndPersist(ctx, store, effectsState, statePath, state, time.Now().UTC())
		if err != nil {
			return m4RehearseOutput{}, err
		}
	}

	effectsReq := ledger.M4EffectsRequest{
		EnvironmentID: manifest.EnvironmentID,
		RunID:         preview.RunID,
		Edition:       manifest.Edition,
		CampaignID:    manifest.CampaignID,
		SlotID:        manifest.PlayedSlotID,
		Source:        ledger.M4EffectsSourceManaged,
		Receipt:       receipt,
		Cleanup:       false,
	}
	effectsLock, err := m4AcquireRehearseLock(effectsState, "effects-"+preview.RunID+".lock")
	if err != nil {
		return m4RehearseOutput{}, err
	}
	defer effectsLock.release()
	fakeDir := filepath.Join(effectsState, "fake-receipts")
	if err := m4EnsurePrivateDir(fakeDir); err != nil {
		return m4RehearseOutput{}, err
	}
	fakeDiscord := &m4FakeDiscord{Dir: fakeDir}
	if manifest.Discord.Enabled {
		attachments, expected, err := m4BuildDiscordAttachments(fixtureRoot, receipt, preview)
		if err != nil {
			return m4RehearseOutput{}, err
		}
		fakeDiscord.Expected = expected
		effectsReq.Discord = ledger.M4DiscordEffect{
			Enabled: true, GuildID: manifest.Discord.GuildID, ChannelID: manifest.Discord.ChannelID,
			Attachments: attachments,
		}
	}
	if manifest.Foundry.Enabled && application.State == ledger.M4NextStateReady && application.Target != nil {
		title, teaser := "", ""
		if application.Target.Title != nil {
			title = *application.Target.Title
		}
		if application.Target.Teaser != nil {
			teaser = *application.Target.Teaser
		}
		effectsReq.Foundry = ledger.M4FoundryEffect{
			Enabled: true,
			Update: chronicler.FoundryUpdate{
				World: manifest.Foundry.World, Title: title, Teaser: teaser,
				Date: application.Target.Start.UTC().Format("2006-01-02"),
				Time: application.Target.Start.UTC().Format("15:04"),
			},
		}
	}
	runner := ledger.M4EffectsRehearsal{
		StateDir: effectsState,
		Discord:  fakeDiscord,
		Foundry:  &m4FakeFoundry{Dir: fakeDir},
	}
	result, err := runner.Run(ctx, effectsReq)
	if err != nil {
		return m4RehearseOutput{}, errors.New("fake effects rehearsal failed")
	}
	return m4RehearseOutput{
		EnvironmentID: manifest.EnvironmentID, RunID: preview.RunID,
		Edition: manifest.Edition, PreviewHash: manifest.PreviewHash,
		CampaignDestination: "fake-fixture-only",
		Receipt:             receipt, NextContent: application, Effects: result,
	}, nil
}

func runRehearseRelease(ctx context.Context, root, environment, role, manifestPath string) error {
	out, err := m4RunJoinedRehearsal(ctx, root, environment, role, manifestPath)
	if err != nil {
		return fail("rehearsal", err.Error())
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}
