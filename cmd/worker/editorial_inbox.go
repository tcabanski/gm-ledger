// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"gm-ledger/internal/chronicler"
	"gm-ledger/internal/editorial"
)

const (
	managedEditorialConfigName  = "editorial-managed.json"
	managedEditorialConfigLimit = 64 << 10
	managedEditorialMaxBindings = 64
	managedInboxMaxEntries      = 64
	managedInboxScanTimeout     = 30 * time.Second
	managedDriveScanTimeout     = 75 * time.Second
	managedSpoolDir             = "managed-spool"
	managedSpoolMaxFiles        = 128
	managedSpoolMaxBytes        = 2 * editorialArchiveLimit
	managedScanMaxCandidates    = 8
)

const (
	managedLibraryMaxSources       = 16
	managedLibraryMaxSourceBytes   = int64(256 << 10)
	managedLibraryMaxTotalBytes    = int64(1 << 20)
	managedLibraryMaxPDFBytes      = int64(512 << 20)
	managedLibraryMaxPDFTotalBytes = int64(512 << 20)
)

func managedLibraryMaxBytes(path string) int64 {
	if strings.EqualFold(filepath.Ext(path), ".pdf") {
		return managedLibraryMaxPDFBytes
	}
	return managedLibraryMaxSourceBytes
}

func validateManagedPDFSignature(abs string) error {
	file, err := os.OpenFile(abs, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return errors.New("library PDF invalid")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !editorialOwner(info) ||
		info.Mode().Perm()&0o077 != 0 || info.Size() < 8 {
		return errors.New("library PDF invalid")
	}
	head := make([]byte, 5)
	if _, err := io.ReadFull(file, head); err != nil || string(head) != "%PDF-" {
		return errors.New("library PDF invalid")
	}
	tailSize := min(info.Size(), int64(1024))
	tail := make([]byte, tailSize)
	if _, err := file.ReadAt(tail, info.Size()-tailSize); err != nil ||
		!bytes.HasSuffix(bytes.TrimSpace(tail), []byte("%%EOF")) {
		return errors.New("library PDF invalid")
	}
	return nil
}

type managedEditorialConfig struct {
	VaultDir    string                     `json:"vaultDir"`
	ModelsPath  string                     `json:"modelsPath"`
	SharedRoots []string                   `json:"sharedRoots,omitempty"`
	Campaigns   []managedEditorialCampaign `json:"campaigns"`
}

type managedEditorialCampaign struct {
	CampaignID  string                           `json:"campaignId"`
	Folder      string                           `json:"folder"`
	InboxDir    string                           `json:"inboxDir"`
	Drive       *managedDriveConfig              `json:"drive,omitempty"`
	SharedRoots []string                         `json:"sharedRoots,omitempty"`
	Library     []chronicler.LedgerLibrarySource `json:"library,omitempty"`
}

type managedEditorialBinding struct {
	CampaignID  string
	Folder      string
	InboxDir    string
	Drive       *managedDriveConfig
	SharedRoots []string
	Library     []chronicler.LedgerLibrarySource
}

type managedEditorialSetup struct {
	bindings      map[string]managedEditorialBinding
	RootPath      string
	VaultDir      string
	ModelsPath    string
	SpoolDir      string
	ModelEndpoint string
	CredentialEnv string
}

type managedSpoolUsage struct {
	files int
	bytes int64
}

func managedSingleLink(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1
}

func validManagedLibraryPathText(value string) bool {
	return value != "" && utf8.ValidString(value) && !strings.ContainsRune(value, 0) &&
		!strings.Contains(value, "\\") && !strings.ContainsFunc(value, unicode.IsControl)
}

func managedLibraryPathInVault(vault, abs string) bool {
	rel, err := filepath.Rel(vault, abs)
	return err == nil && rel != "." && rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && filepath.IsLocal(rel)
}

func resolveManagedLibraryPath(rootPath, vault, raw string, config bool) (string, error) {
	if !validManagedLibraryPathText(raw) {
		return "", errors.New("library path invalid")
	}
	if filepath.IsAbs(raw) {
		if config || filepath.Clean(raw) != raw {
			return "", errors.New("library path invalid")
		}
		if !managedLibraryPathInVault(vault, raw) {
			return "", errors.New("library path outside vault")
		}
		if err := checkEditorialChain(rootPath, raw, true); err != nil {
			return "", err
		}
		return raw, nil
	}
	if raw == "." || filepath.Clean(raw) != raw || !filepath.IsLocal(raw) {
		return "", errors.New("library path invalid")
	}
	if abs, err := resolveEditorialModelConfigPath(rootPath, raw); err == nil && managedLibraryPathInVault(vault, abs) {
		return abs, nil
	}
	abs := filepath.Join(vault, raw)
	if !managedLibraryPathInVault(vault, abs) {
		return "", errors.New("library path outside vault")
	}
	if err := checkEditorialChain(rootPath, abs, true); err != nil {
		return "", err
	}
	return abs, nil
}

func managedLibraryScope(vault, folder string, shared []string) chronicler.M4SourceScope {
	return chronicler.M4SourceScope{
		VaultRoot:   vault,
		Campaign:    filepath.ToSlash(filepath.Join("RPG", "Campaigns", folder)),
		SharedRoots: append([]string(nil), shared...),
	}
}

func resolveManagedLibrarySourceReference(vault string, scope chronicler.M4SourceScope, raw string) (string, *chronicler.M4SourcePin, error) {
	ref := chronicler.M4SourceReference{Raw: raw, Destination: raw, Kind: "bare", Line: 1}
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "[[") || strings.HasPrefix(trimmed, "[") {
		refs, err := chronicler.M4ExtractSourceReferences([]byte(raw))
		if err != nil || len(refs) != 1 {
			return "", nil, errors.New("library source reference invalid")
		}
		ref = refs[0]
	}
	pin, err := chronicler.M4ResolveSource(scope, ref)
	if err != nil {
		return "", nil, err
	}
	abs := filepath.Join(vault, filepath.FromSlash(pin.Path))
	if !managedLibraryPathInVault(vault, abs) {
		return "", nil, errors.New("library path outside vault")
	}
	return abs, &pin, nil
}

func managedLibraryNumber(name, role string) (int, bool) {
	if (role != "history" && role != "transcript") || !strings.HasSuffix(name, ".md") {
		return 0, false
	}
	stem := strings.TrimSuffix(strings.TrimSuffix(name, ".md"), ".notes-transcript")
	if len(stem) < 7 || stem[4:7] != " - " || strings.TrimSpace(stem[7:]) == "" {
		return 0, false
	}
	for i := 0; i < 4; i++ {
		if stem[i] < '0' || stem[i] > '9' {
			return 0, false
		}
	}
	n := 0
	for i := 0; i < 4; i++ {
		n = n*10 + int(stem[i]-'0')
	}
	return n, true
}

func validateManagedLibraryMetadata(entry chronicler.LedgerLibrarySource, path string) error {
	name := filepath.Base(path)
	if name == "" || name == "." || name == ".." || len(name) > 255 || strings.ContainsAny(name, "\\/") ||
		strings.ContainsFunc(name, unicode.IsControl) || len(entry.Restricted) > 16384 {
		return errors.New("library source invalid")
	}
	played := false
	switch entry.Role {
	case "adventure", "guide", "setting", "supplement", "adaptation", "ruling", "homebrew",
		"character", "hooks", "rules", "handout", "map", "method", "planning",
		"history", "transcript", "correction", "reference":
		played = entry.Role == "history" || entry.Role == "transcript"
	default:
		return errors.New("library source invalid")
	}
	switch entry.Scope {
	case "current", "previous", "future", "reference", "disabled":
	default:
		return errors.New("library source invalid")
	}
	if entry.Number < 0 || entry.Number > 100000 || (!played && entry.Number != 0) {
		return errors.New("library source invalid")
	}
	lower := strings.ToLower(name)
	if lower == "session notes.md" && entry.Role != "history" {
		return errors.New("library source invalid")
	}
	if strings.HasSuffix(lower, ".notes-transcript.md") && entry.Role != "transcript" {
		return errors.New("library source invalid")
	}
	if n, numbered := managedLibraryNumber(name, entry.Role); numbered && n != entry.Number {
		return errors.New("library source invalid")
	}
	if entry.Role == "transcript" && entry.Number == 0 {
		n, numbered := managedLibraryNumber(name, "transcript")
		if !numbered || n != 0 || !strings.HasSuffix(name, ".notes-transcript.md") {
			return errors.New("library source invalid")
		}
	}
	return nil
}

func validateManagedLibraryFile(rootPath, abs string) error {
	maxBytes := managedLibraryMaxBytes(abs)
	if err := editorialInputFile(rootPath, abs, maxBytes); err != nil {
		return err
	}
	ext := strings.ToLower(filepath.Ext(abs))
	switch ext {
	case ".md", ".markdown", ".txt", ".pdf":
	default:
		return errors.New("library source must be markdown, text or PDF")
	}
	info, err := os.Lstat(abs)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() ||
		!editorialOwner(info) || info.Mode().Perm()&0o077 != 0 || !managedSingleLink(info) ||
		info.Size() < 1 || info.Size() > maxBytes {
		return errors.New("library source invalid")
	}
	if ext == ".pdf" {
		return validateManagedPDFSignature(abs)
	}
	return nil
}

func checkManagedLibrarySources(rootPath, vault string, scope chronicler.M4SourceScope, entries []chronicler.LedgerLibrarySource, resolve bool) ([]chronicler.LedgerLibrarySource, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	if len(entries) > managedLibraryMaxSources {
		return nil, errors.New("too many library sources")
	}
	resolved := make([]chronicler.LedgerLibrarySource, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	var total, pdfTotal int64
	for _, entry := range entries {
		if resolve {
			entry.Pin = nil
		}
		if !resolve && entry.Pin != nil {
			if err := chronicler.M4VerifySourcePinTarget(scope, *entry.Pin); err != nil {
				return nil, errors.New("library source pin mismatch")
			}
		}
		path, err := resolveManagedLibraryPath(rootPath, vault, entry.Path, resolve)
		if resolve && err != nil && !filepath.IsAbs(entry.Path) {
			var pin *chronicler.M4SourcePin
			path, pin, err = resolveManagedLibrarySourceReference(vault, scope, entry.Path)
			if err == nil {
				entry.Pin = pin
			}
		}
		if err != nil {
			return nil, err
		}
		if err := validateManagedLibraryFile(rootPath, path); err != nil {
			return nil, err
		}
		if seen[path] {
			return nil, errors.New("duplicate library source")
		}
		seen[path] = true
		if err := validateManagedLibraryMetadata(entry, path); err != nil {
			return nil, err
		}
		info, err := os.Lstat(path)
		maxBytes := managedLibraryMaxBytes(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 ||
			!editorialOwner(info) || info.Mode().Perm()&0o077 != 0 || !managedSingleLink(info) ||
			info.Size() < 1 || info.Size() > maxBytes {
			return nil, errors.New("library source invalid")
		}
		if strings.EqualFold(filepath.Ext(path), ".pdf") {
			pdfTotal += info.Size()
			if pdfTotal > managedLibraryMaxPDFTotalBytes {
				return nil, errors.New("library PDF sources exceed total size limit")
			}
		} else {
			total += info.Size()
			if total > managedLibraryMaxTotalBytes {
				return nil, errors.New("library sources exceed total size limit")
			}
		}
		entry.Path = path
		resolved = append(resolved, entry)
	}
	return resolved, nil
}

func readManagedEditorialConfig(root *os.Root) ([]byte, error) {
	info, err := root.Lstat(managedEditorialConfigName)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() ||
		!editorialOwner(info) || info.Mode().Perm()&0o077 != 0 || !managedSingleLink(info) ||
		info.Size() < 1 || info.Size() > managedEditorialConfigLimit {
		return nil, errors.New("config invalid")
	}
	file, err := root.OpenFile(managedEditorialConfigName, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("config unavailable")
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) ||
		!editorialOwner(opened) || opened.Mode().Perm()&0o077 != 0 || !managedSingleLink(opened) ||
		opened.Size() < 1 || opened.Size() > managedEditorialConfigLimit {
		return nil, errors.New("config invalid")
	}
	data, err := io.ReadAll(io.LimitReader(file, managedEditorialConfigLimit+1))
	if err != nil || len(data) == 0 || len(data) > managedEditorialConfigLimit {
		return nil, errors.New("config invalid")
	}
	return data, nil
}

func managedInboxPath(rootPath, raw string) (string, error) {
	abs, err := resolveEditorialModelConfigPath(rootPath, raw)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(abs)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", errors.New("inbox directory invalid")
	}
	return abs, nil
}

func managedInboxInputsOutsideState(rootPath, vault, models string, bindings map[string]managedEditorialBinding) error {
	states := []string{
		filepath.Join(rootPath, editorialStateDir),
		filepath.Join(rootPath, modelStateDir),
		filepath.Join(rootPath, managedSpoolDir),
		filepath.Join(rootPath, managedDerivedDir),
	}
	inputs := []string{vault, models}
	for _, binding := range bindings {
		if binding.InboxDir != "" {
			inputs = append(inputs, binding.InboxDir)
		}
	}
	for _, input := range inputs {
		for _, state := range states {
			if editorialPathsOverlap(input, state) {
				return errors.New("input overlaps state")
			}
		}
	}
	if editorialPathsOverlap(vault, models) {
		return errors.New("inputs overlap")
	}
	inboxes := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		if binding.InboxDir == "" {
			continue
		}
		for _, input := range []string{vault, models} {
			if editorialPathsOverlap(binding.InboxDir, input) {
				return errors.New("inputs overlap")
			}
		}
		for _, other := range inboxes {
			if editorialPathsOverlap(binding.InboxDir, other) {
				return errors.New("inputs overlap")
			}
		}
		inboxes = append(inboxes, binding.InboxDir)
	}
	return nil
}

func (w *worker) loadManagedEditorialSetup() (*managedEditorialSetup, error) {
	data, err := readManagedEditorialConfig(w.root)
	if err != nil {
		return nil, fail("config", "editorial managed configuration rejected")
	}
	var cfg managedEditorialConfig
	if err := strictEditorialJSON(data, &cfg); err != nil {
		return nil, fail("config", "editorial managed configuration rejected")
	}
	if len(cfg.Campaigns) == 0 || len(cfg.Campaigns) > managedEditorialMaxBindings {
		return nil, fail("config", "editorial managed configuration rejected")
	}
	rootPath := w.sandboxRoot()
	if rootPath == "" {
		return nil, fail("config", "editorial managed configuration rejected")
	}
	vault, err := resolveEditorialModelConfigPath(rootPath, cfg.VaultDir)
	if err != nil {
		return nil, fail("config", "editorial managed configuration rejected")
	}
	models, err := resolveEditorialModelConfigPath(rootPath, cfg.ModelsPath)
	if err != nil {
		return nil, fail("config", "editorial managed configuration rejected")
	}
	if err := editorialPrivateDir(rootPath, vault, true); err != nil {
		return nil, fail("config", "editorial managed configuration rejected")
	}
	if err := editorialInputFile(rootPath, models, editorialModelsLimit); err != nil {
		return nil, fail("config", "editorial managed configuration rejected")
	}
	bindings := make(map[string]managedEditorialBinding, len(cfg.Campaigns))
	folders := make(map[string]bool, len(cfg.Campaigns))
	for _, campaign := range cfg.Campaigns {
		if !validEditorialModelLabel(campaign.CampaignID, 200) ||
			!validEditorialModelLabel(campaign.Folder, 240) || !editorialCampaignFolder(campaign.Folder) {
			return nil, fail("config", "editorial managed configuration rejected")
		}
		if _, ok := w.folderForLabel(campaign.Folder); !ok {
			return nil, fail("config", "editorial managed configuration rejected")
		}
		if _, duplicate := bindings[campaign.CampaignID]; duplicate || folders[campaign.Folder] {
			return nil, fail("config", "editorial managed configuration rejected")
		}
		folders[campaign.Folder] = true
		var inbox string
		if campaign.InboxDir != "" {
			inbox, err = managedInboxPath(rootPath, campaign.InboxDir)
			if err != nil {
				return nil, fail("config", "editorial managed configuration rejected")
			}
		}
		var drive *managedDriveConfig
		if campaign.Drive != nil {
			if _, err := campaign.Drive.validate(); err != nil {
				return nil, fail("config", "editorial managed configuration rejected")
			}
			copied := *campaign.Drive
			drive = &copied
		}
		if inbox == "" && drive == nil {
			return nil, fail("config", "editorial managed configuration rejected")
		}
		shared := append([]string(nil), cfg.SharedRoots...)
		shared = append(shared, campaign.SharedRoots...)
		library, err := checkManagedLibrarySources(rootPath, vault,
			managedLibraryScope(vault, campaign.Folder, shared), campaign.Library, true)
		if err != nil {
			return nil, fail("config", "editorial managed configuration rejected")
		}
		if err := validateEditorialSnapshot(rootPath, vault, campaign.Folder); err != nil {
			return nil, fail("config", "editorial managed configuration rejected")
		}
		bindings[campaign.CampaignID] = managedEditorialBinding{
			CampaignID:  campaign.CampaignID,
			Folder:      campaign.Folder,
			InboxDir:    inbox,
			Drive:       drive,
			SharedRoots: shared,
			Library:     library,
		}
	}
	if err := managedInboxInputsOutsideState(rootPath, vault, models, bindings); err != nil {
		return nil, fail("config", "editorial managed configuration rejected")
	}
	endpoint := os.Getenv(modelEditorialEndpointEnv)
	credentialEnv := os.Getenv(modelEditorialCredentialEnv)
	if strings.TrimSpace(endpoint) == "" || endpoint != strings.TrimSpace(endpoint) ||
		strings.TrimSpace(credentialEnv) == "" || credentialEnv != strings.TrimSpace(credentialEnv) {
		return nil, fail("config", "model endpoint and credential reference required")
	}
	policy := chronicler.ModelPolicy{Endpoint: endpoint, CredentialEnv: credentialEnv}
	if err := policy.Validate(chronicler.Spec{ModelsPath: models, ModelEndpoint: endpoint, CredentialEnv: credentialEnv}); err != nil {
		return nil, fail("config", "model policy rejected")
	}
	return &managedEditorialSetup{
		bindings:      bindings,
		RootPath:      rootPath,
		VaultDir:      vault,
		ModelsPath:    models,
		SpoolDir:      filepath.Join(rootPath, managedSpoolDir),
		ModelEndpoint: endpoint,
		CredentialEnv: credentialEnv,
	}, nil
}

func managedRootPath(w *worker, cfg *managedEditorialSetup) string {
	if cfg != nil && cfg.RootPath != "" {
		return cfg.RootPath
	}
	return w.sandboxRoot()
}

func (w *worker) ensureManagedSpool(rootPath string) (managedSpoolUsage, error) {
	var usage managedSpoolUsage
	spoolAbs := filepath.Join(rootPath, managedSpoolDir)
	info, err := w.root.Lstat(managedSpoolDir)
	if errors.Is(err, os.ErrNotExist) {
		if err := w.root.Mkdir(managedSpoolDir, 0o700); err != nil {
			return usage, errors.New("managed spool unavailable")
		}
		if err := syncWorkerDir(w.root, "."); err != nil {
			return usage, errors.New("managed spool unavailable")
		}
		info, err = w.root.Lstat(managedSpoolDir)
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return usage, errors.New("managed spool invalid")
	}
	if err := requireOwnerOnly(info, "managed spool"); err != nil {
		return usage, errors.New("managed spool invalid")
	}
	if err := editorialPrivateDir(rootPath, spoolAbs, true); err != nil {
		return usage, errors.New("managed spool invalid")
	}
	dir, err := w.root.Open(managedSpoolDir)
	if err != nil {
		return usage, errors.New("managed spool unavailable")
	}
	defer func() { _ = dir.Close() }()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return usage, errors.New("managed spool unreadable")
	}
	for _, entry := range entries {
		name := entry.Name()
		if len(name) != 68 || !strings.HasSuffix(name, ".zip") || !validEditorialModelDigest(strings.TrimSuffix(name, ".zip")) {
			return usage, errors.New("managed spool entry invalid")
		}
		rel := path.Join(managedSpoolDir, name)
		child, err := w.root.Lstat(rel)
		if err != nil || child.Mode()&os.ModeSymlink != 0 || !child.Mode().IsRegular() ||
			!editorialOwner(child) || child.Mode().Perm()&0o077 != 0 || !managedSingleLink(child) ||
			child.Size() < 1 || child.Size() > editorialArchiveLimit {
			return usage, errors.New("managed spool entry invalid")
		}
		usage.files++
		usage.bytes += child.Size()
		if usage.files > managedSpoolMaxFiles || usage.bytes > managedSpoolMaxBytes {
			return usage, errors.New("managed spool limit exceeded")
		}
	}
	return usage, nil
}

func openManagedInbox(dir string) (*os.Root, error) {
	if dir == "" || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || strings.ContainsRune(dir, 0) {
		return nil, errors.New("inbox directory invalid")
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir {
		return nil, errors.New("inbox directory invalid")
	}
	info, err := os.Lstat(dir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errors.New("inbox directory invalid")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errors.New("inbox directory unavailable")
	}
	opened, err := root.Stat(".")
	if err != nil || !opened.IsDir() || !os.SameFile(info, opened) {
		_ = root.Close()
		return nil, errors.New("inbox directory unavailable")
	}
	return root, nil
}

func removeManagedTemp(w *worker, tempRel string) error {
	if err := w.root.Remove(tempRel); err != nil {
		return errors.New("managed spool temp unavailable")
	}
	if err := syncWorkerDir(w.root, managedSpoolDir); err != nil {
		return errors.New("managed spool unavailable")
	}
	return nil
}

func readManagedInboxFile(ctx context.Context, inbox *os.Root, name string, file *os.File, before os.FileInfo, write func([]byte) error) (string, int64, error) {
	hash := sha256.New()
	buf := make([]byte, 32<<10)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return "", 0, err
		}
		n, readErr := file.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > before.Size() || total > editorialArchiveLimit {
				return "", 0, errors.New("inbox file changed")
			}
			if write != nil {
				if err := write(buf[:n]); err != nil {
					return "", 0, err
				}
			}
			_, _ = hash.Write(buf[:n])
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return "", 0, errors.New("inbox file unavailable")
		}
	}
	if total != before.Size() {
		return "", 0, errors.New("inbox file changed")
	}
	afterOpened, err := file.Stat()
	if err != nil || !afterOpened.Mode().IsRegular() || !os.SameFile(before, afterOpened) ||
		afterOpened.Size() != before.Size() || !afterOpened.ModTime().Equal(before.ModTime()) ||
		!managedSingleLink(afterOpened) {
		return "", 0, errors.New("inbox file changed")
	}
	afterPath, err := inbox.Lstat(name)
	if err != nil || afterPath.Mode()&os.ModeSymlink != 0 || !afterPath.Mode().IsRegular() ||
		!os.SameFile(before, afterPath) || afterPath.Size() != before.Size() ||
		!afterPath.ModTime().Equal(before.ModTime()) || !managedSingleLink(afterPath) {
		return "", 0, errors.New("inbox file changed")
	}
	return hex.EncodeToString(hash.Sum(nil)), total, nil
}

func (w *worker) snapshotManagedInboxFile(ctx context.Context, inbox *os.Root, name string, file *os.File, before os.FileInfo, rootPath string, usage *managedSpoolUsage) (string, string, string, error) {
	tempID, err := newRequestID()
	if err != nil {
		return "", "", "", err
	}
	tempRel := path.Join(managedSpoolDir, ".tmp-"+tempID)
	out, err := w.root.OpenFile(tempRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", "", "", errors.New("managed spool unavailable")
	}
	kept := false
	defer func() {
		if !kept {
			_ = out.Close()
			_ = removeManagedTemp(w, tempRel)
		}
	}()
	sum, _, err := readManagedInboxFile(ctx, inbox, name, file, before, func(chunk []byte) error {
		if _, err := out.Write(chunk); err != nil {
			return errors.New("managed spool write failed")
		}
		return nil
	})
	if err != nil {
		return "", "", "", err
	}
	if err := out.Sync(); err != nil {
		return "", "", "", errors.New("managed spool sync failed")
	}
	if err := out.Close(); err != nil {
		return "", "", "", errors.New("managed spool close failed")
	}
	if usage.bytes+before.Size() > managedSpoolMaxBytes || usage.files >= managedSpoolMaxFiles {
		return "", "", "", errors.New("managed spool limit exceeded")
	}
	kept = true
	finalAbs := filepath.Join(rootPath, managedSpoolDir, sum+".zip")
	return sum, tempRel, finalAbs, nil
}

func (w *worker) snapshotManagedDriveFile(ctx context.Context, drive *managedDriveConfig, file managedDriveFile, rootPath string) (string, string, string, error) {
	if drive == nil || drive.validateFile(file) != nil {
		return "", "", "", errors.New("drive file invalid")
	}
	tempID, err := newRequestID()
	if err != nil {
		return "", "", "", err
	}
	tempRel := path.Join(managedSpoolDir, ".tmp-"+tempID)
	out, err := w.root.OpenFile(tempRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", "", "", errors.New("managed spool unavailable")
	}
	kept := false
	defer func() {
		if !kept {
			_ = out.Close()
			_ = removeManagedTemp(w, tempRel)
		}
	}()
	sum, total, err := drive.writeRevision(ctx, file, out)
	if err != nil {
		return "", "", "", err
	}
	if total != file.Size || sum != file.SHA256 {
		return "", "", "", errors.New("drive content mismatch")
	}
	if err := out.Sync(); err != nil {
		return "", "", "", errors.New("managed spool sync failed")
	}
	if err := out.Close(); err != nil {
		return "", "", "", errors.New("managed spool close failed")
	}
	info, err := w.root.Lstat(tempRel)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() ||
		!editorialOwner(info) || info.Mode().Perm()&0o077 != 0 || !managedSingleLink(info) ||
		info.Size() != total || info.Size() < 1 || info.Size() > editorialArchiveLimit {
		return "", "", "", errors.New("managed spool invalid")
	}
	kept = true
	finalAbs := filepath.Join(rootPath, managedSpoolDir, sum+".zip")
	return sum, tempRel, finalAbs, nil
}

func (w *worker) verifyManagedSpool(ctx context.Context, rootPath, digestHex string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !validEditorialModelDigest(digestHex) || rootPath == "" {
		return "", errors.New("spool invalid")
	}
	spoolAbs := filepath.Join(rootPath, managedSpoolDir)
	if err := editorialPrivateDir(rootPath, spoolAbs, true); err != nil {
		return "", errors.New("spool invalid")
	}
	rel := path.Join(managedSpoolDir, digestHex+".zip")
	abs := filepath.Join(rootPath, filepath.FromSlash(rel))
	if err := editorialInputFile(rootPath, abs, editorialArchiveLimit); err != nil {
		return "", errors.New("spool invalid")
	}
	linfo, err := w.root.Lstat(rel)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() ||
		!editorialOwner(linfo) || linfo.Mode().Perm()&0o077 != 0 || !managedSingleLink(linfo) ||
		linfo.Size() < 1 || linfo.Size() > editorialArchiveLimit {
		return "", errors.New("spool invalid")
	}
	file, err := w.root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", errors.New("spool unavailable")
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(linfo, opened) ||
		!editorialOwner(opened) || opened.Mode().Perm()&0o077 != 0 || !managedSingleLink(opened) ||
		opened.Size() != linfo.Size() {
		return "", errors.New("spool invalid")
	}
	hash := sha256.New()
	buf := make([]byte, 32<<10)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, readErr := file.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > opened.Size() || total > editorialArchiveLimit {
				return "", errors.New("spool invalid")
			}
			_, _ = hash.Write(buf[:n])
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return "", errors.New("spool unavailable")
		}
	}
	if total != opened.Size() || hex.EncodeToString(hash.Sum(nil)) != digestHex {
		return "", errors.New("spool digest mismatch")
	}
	afterPath, err := w.root.Lstat(rel)
	if err != nil || !afterPath.Mode().IsRegular() || !os.SameFile(linfo, afterPath) ||
		afterPath.Size() != linfo.Size() || !afterPath.ModTime().Equal(linfo.ModTime()) ||
		!managedSingleLink(afterPath) {
		return "", errors.New("spool changed")
	}
	return abs, nil
}

func (w *worker) publishManagedSpool(ctx context.Context, rootPath, tempRel, finalAbs, digestHex string, size int64, usage *managedSpoolUsage) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !validEditorialModelDigest(digestHex) || filepath.Clean(finalAbs) != filepath.Join(rootPath, managedSpoolDir, digestHex+".zip") {
		return false, errors.New("spool path invalid")
	}
	finalRel := path.Join(managedSpoolDir, digestHex+".zip")
	if info, err := w.root.Lstat(finalRel); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return false, errors.New("spool conflict")
		}
		if _, err := w.verifyManagedSpool(ctx, rootPath, digestHex); err != nil {
			return false, err
		}
		if err := removeManagedTemp(w, tempRel); err != nil {
			return false, err
		}
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, errors.New("spool unavailable")
	}
	if usage.bytes+size > managedSpoolMaxBytes || usage.files >= managedSpoolMaxFiles {
		return false, errors.New("managed spool limit exceeded")
	}
	tempAbs := filepath.Join(rootPath, filepath.FromSlash(tempRel))
	if err := os.Link(tempAbs, finalAbs); err != nil {
		if errors.Is(err, os.ErrExist) {
			if _, verifyErr := w.verifyManagedSpool(ctx, rootPath, digestHex); verifyErr != nil {
				return false, verifyErr
			}
			if err := removeManagedTemp(w, tempRel); err != nil {
				return false, err
			}
			return false, nil
		}
		return false, errors.New("spool publish failed")
	}
	if err := w.root.Remove(tempRel); err != nil {
		_ = w.root.Remove(finalRel)
		_ = syncWorkerDir(w.root, managedSpoolDir)
		return false, errors.New("spool publish cleanup failed")
	}
	if err := syncWorkerDir(w.root, managedSpoolDir); err != nil {
		_ = w.root.Remove(finalRel)
		_ = syncWorkerDir(w.root, managedSpoolDir)
		return false, errors.New("spool sync failed")
	}
	usage.files++
	usage.bytes += size
	return true, nil
}

func (w *worker) managedFolderMatches(binding managedEditorialBinding, in editorial.Input) bool {
	if !validEditorialModelLabel(binding.Folder, 240) || !editorialCampaignFolder(binding.Folder) {
		return false
	}
	folder, ok := w.claimedFolder(in.FolderID, binding.Folder)
	return ok && folder.label == binding.Folder
}

func (w *worker) discoverManagedRecordings(ctx context.Context, cfg *managedEditorialSetup, in editorial.Input) editorial.ScanResult {
	stateUnavailable := editorial.ScanResult{Reason: "state_unavailable"}
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg == nil || !validEditorialModelLabel(in.CampaignID, 200) {
		return stateUnavailable
	}
	binding, ok := cfg.bindings[in.CampaignID]
	if !ok || binding.CampaignID != in.CampaignID || !w.managedFolderMatches(binding, in) ||
		(binding.InboxDir == "" && binding.Drive == nil) ||
		(binding.Drive != nil && !binding.Drive.validConfig()) ||
		cfg.VaultDir == "" || cfg.ModelsPath == "" {
		return stateUnavailable
	}
	scanTimeout := managedInboxScanTimeout
	if binding.Drive != nil {
		scanTimeout = managedDriveScanTimeout
	}
	scanCtx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	rootPath := managedRootPath(w, cfg)
	if rootPath == "" {
		return stateUnavailable
	}
	spoolAbs := filepath.Join(rootPath, managedSpoolDir)
	inputs := []string{cfg.VaultDir, cfg.ModelsPath}
	if binding.InboxDir != "" {
		inputs = append(inputs, binding.InboxDir)
	}
	for _, input := range inputs {
		if editorialPathsOverlap(spoolAbs, input) {
			return stateUnavailable
		}
	}
	if err := scanCtx.Err(); err != nil {
		return stateUnavailable
	}
	if binding.Drive != nil {
		if _, err := binding.Drive.validate(); err != nil {
			return stateUnavailable
		}
	}
	var entries []os.DirEntry
	var inbox *os.Root
	if binding.InboxDir != "" {
		var err error
		inbox, err = openManagedInbox(binding.InboxDir)
		if err != nil {
			return stateUnavailable
		}
		defer func() { _ = inbox.Close() }()
		dir, err := inbox.Open(".")
		if err != nil {
			return stateUnavailable
		}
		var readErr error
		entries, readErr = dir.ReadDir(managedInboxMaxEntries + 1)
		_ = dir.Close()
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return stateUnavailable
		}
		if len(entries) > managedInboxMaxEntries {
			return stateUnavailable
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	}
	usage, err := w.ensureManagedSpool(rootPath)
	if err != nil {
		return stateUnavailable
	}
	seenDigests := make(map[string]bool)
	identities := make(map[string]string)
	parts := make([]managedScanPart, 0)
	rejected := false
	rejectedCandidate := false
	var pendingTemp string
	var created []string
	keepCreated := false
	defer func() {
		if pendingTemp != "" {
			_ = removeManagedTemp(w, pendingTemp)
		}
		if !keepCreated && len(created) > 0 {
			for _, rel := range created {
				_ = w.root.Remove(rel)
			}
			_ = syncWorkerDir(w.root, managedSpoolDir)
		}
	}()
	discardTemp := func() error {
		if pendingTemp == "" {
			return nil
		}
		if err := removeManagedTemp(w, pendingTemp); err != nil {
			return err
		}
		pendingTemp = ""
		return nil
	}
	acceptPart := func(digestHex, inspectPath, finalAbs, tempRel string, size int64, stored bool) *editorial.ScanResult {
		part, status := inspectManagedSRTPart(inspectPath, digestHex, in)
		if scanCtx.Err() != nil {
			return &stateUnavailable
		}
		switch status {
		case managedSRTSkip:
			if err := discardTemp(); err != nil {
				return &stateUnavailable
			}
			return nil
		case managedSRTReject, managedSRTRejectCandidate:
			if err := discardTemp(); err != nil {
				return &stateUnavailable
			}
			rejected = true
			if status == managedSRTRejectCandidate {
				rejectedCandidate = true
			}
			return nil
		}
		if previous, ok := identities[part.identity]; ok && previous != part.digestHex {
			return &editorial.ScanResult{Reason: "ambiguous"}
		}
		if len(parts) >= 64 {
			return &editorial.ScanResult{Reason: "ambiguous"}
		}
		part.order = len(parts)
		if !stored {
			createdNew, err := w.publishManagedSpool(scanCtx, rootPath, tempRel, finalAbs, digestHex, size, &usage)
			if err != nil {
				return &stateUnavailable
			}
			pendingTemp = ""
			if createdNew {
				created = append(created, path.Join(managedSpoolDir, digestHex+".zip"))
			}
		}
		identities[part.identity] = part.digestHex
		parts = append(parts, part)
		return nil
	}
	for _, entry := range entries {
		if scanCtx.Err() != nil {
			return stateUnavailable
		}
		name := entry.Name()
		if name == "" || strings.ContainsRune(name, 0) || strings.Contains(name, "/") || strings.Contains(name, "\\") {
			return stateUnavailable
		}
		before, err := inbox.Lstat(name)
		if err != nil || before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() || !managedSingleLink(before) {
			return stateUnavailable
		}
		if !strings.HasSuffix(strings.ToLower(name), ".zip") {
			continue
		}
		if before.Size() < 1 || before.Size() > editorialArchiveLimit {
			return stateUnavailable
		}
		file, err := inbox.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return stateUnavailable
		}
		opened, err := file.Stat()
		if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) ||
			opened.Size() != before.Size() || !opened.ModTime().Equal(before.ModTime()) || !managedSingleLink(opened) {
			_ = file.Close()
			return stateUnavailable
		}
		digestHex, inspectPath, finalAbs := "", "", ""
		stored := false
		tempRel := ""
		if usage.bytes+before.Size() > managedSpoolMaxBytes || usage.files >= managedSpoolMaxFiles {
			digestHex, _, err = readManagedInboxFile(scanCtx, inbox, name, file, before, nil)
			_ = file.Close()
			if err != nil {
				return stateUnavailable
			}
			if seenDigests[digestHex] {
				continue
			}
			if _, err := w.verifyManagedSpool(scanCtx, rootPath, digestHex); err != nil {
				return stateUnavailable
			}
			seenDigests[digestHex] = true
			stored = true
			inspectPath = filepath.Join(spoolAbs, digestHex+".zip")
		} else {
			digestHex, tempRel, finalAbs, err = w.snapshotManagedInboxFile(scanCtx, inbox, name, file, before, rootPath, &usage)
			_ = file.Close()
			if err != nil {
				return stateUnavailable
			}
			pendingTemp = tempRel
			if seenDigests[digestHex] {
				if err := discardTemp(); err != nil {
					return stateUnavailable
				}
				continue
			}
			seenDigests[digestHex] = true
			inspectPath = filepath.Join(rootPath, filepath.FromSlash(tempRel))
		}
		if terminal := acceptPart(digestHex, inspectPath, finalAbs, tempRel, before.Size(), stored); terminal != nil {
			return *terminal
		}
	}
	if binding.Drive != nil {
		if scanCtx.Err() != nil {
			return stateUnavailable
		}
		files, err := binding.Drive.list(scanCtx)
		if err != nil || scanCtx.Err() != nil {
			return stateUnavailable
		}
		for _, driveFile := range files {
			if scanCtx.Err() != nil {
				return stateUnavailable
			}
			digestHex, tempRel, finalAbs, err := w.snapshotManagedDriveFile(scanCtx, binding.Drive, driveFile, rootPath)
			if err != nil {
				return stateUnavailable
			}
			pendingTemp = tempRel
			if seenDigests[digestHex] {
				if err := discardTemp(); err != nil {
					return stateUnavailable
				}
				continue
			}
			seenDigests[digestHex] = true
			inspectPath := filepath.Join(rootPath, filepath.FromSlash(tempRel))
			if terminal := acceptPart(digestHex, inspectPath, finalAbs, tempRel, driveFile.Size, false); terminal != nil {
				return *terminal
			}
		}
	}
	if len(parts) == 0 {
		if rejected {
			return editorial.ScanResult{Reason: "source_rejected"}
		}
		return editorial.ScanResult{Reason: "no_recording"}
	}
	if rejectedCandidate {
		return editorial.ScanResult{Reason: "source_rejected"}
	}
	if len(parts) > 16 {
		return editorial.ScanResult{Reason: "ambiguous"}
	}
	sort.SliceStable(parts, func(i, j int) bool {
		if parts[i].start.Equal(parts[j].start) {
			return parts[i].order < parts[j].order
		}
		return parts[i].start.Before(parts[j].start)
	})
	candidates, ok := buildManagedScanCandidates(parts, in)
	if !ok {
		return editorial.ScanResult{Reason: "ambiguous"}
	}
	keepCreated = true
	return editorial.ScanResult{Candidates: candidates}
}

func (w *worker) prepareManagedEditorialClaim(ctx context.Context, cfg *managedEditorialSetup, claim *editorial.Claim) (*editorialModelSetup, error) {
	stateUnavailable := errors.New("state unavailable")
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, stateUnavailable
	}
	if cfg == nil || claim == nil || !validEditorialModelDigest(claim.ID) || claim.Attempt < 1 {
		return nil, stateUnavailable
	}
	in := claim.Input
	if in.Mode != "model" || in.Recording == nil || !editorial.ValidRecordingSelection(*in.Recording) ||
		!validEditorialModelLabel(in.CampaignID, 200) || !validEditorialModelLabel(in.SlotID, 200) {
		return nil, stateUnavailable
	}
	binding, ok := cfg.bindings[in.CampaignID]
	if !ok || binding.CampaignID != in.CampaignID || !w.managedFolderMatches(binding, in) ||
		(binding.InboxDir == "" && binding.Drive == nil && !claim.Resume) ||
		(binding.Drive != nil && !binding.Drive.validConfig()) ||
		cfg.VaultDir == "" || cfg.ModelsPath == "" || cfg.ModelEndpoint == "" || cfg.CredentialEnv == "" {
		return nil, stateUnavailable
	}
	rootPath := managedRootPath(w, cfg)
	if rootPath == "" {
		return nil, stateUnavailable
	}
	var library []chronicler.LedgerLibrarySource
	if !claim.Resume {
		var err error
		library, err = checkManagedLibrarySources(rootPath, cfg.VaultDir,
			managedLibraryScope(cfg.VaultDir, binding.Folder, binding.SharedRoots), binding.Library, false)
		if err != nil {
			return nil, stateUnavailable
		}
	}
	spoolAbs := filepath.Join(rootPath, managedSpoolDir)
	inputs := []string{cfg.VaultDir, cfg.ModelsPath}
	if binding.InboxDir != "" {
		inputs = append(inputs, binding.InboxDir)
	}
	for _, input := range inputs {
		if editorialPathsOverlap(spoolAbs, input) {
			return nil, stateUnavailable
		}
	}
	selection := *in.Recording
	gmMatches := 0
	for _, member := range in.Cast {
		if member.IsGM {
			gmMatches++
			if member.DiscordID != in.GMID {
				return nil, stateUnavailable
			}
		}
	}
	if gmMatches != 1 {
		return nil, stateUnavailable
	}
	mapping := make(map[string]string, len(selection.Mapping))
	for label, id := range selection.Mapping {
		mapping[label] = id
	}
	archivePath, archiveDigest := "", ""
	if len(selection.Parts) > 0 {
		var err error
		archivePath, archiveDigest, err = w.prepareManagedMultipartClaim(ctx, rootPath, claim, selection, mapping, in)
		if err != nil {
			return nil, stateUnavailable
		}
	} else {
		archivePath, archiveDigest = filepath.Join(spoolAbs, selection.Digest+".zip"), selection.Digest
		if !claim.Resume {
			verified, err := w.verifyManagedSpool(ctx, rootPath, selection.Digest)
			if err != nil || verified != archivePath {
				return nil, stateUnavailable
			}
			inspection, err := chronicler.InspectRecording(archivePath, selection.Digest, in.GuildID, in.RecordingChannelID, in.Start, in.DurationMinutes)
			if err != nil || digest(inspection.RecordingID) != selection.Identity {
				return nil, stateUnavailable
			}
			speakers := make([]editorial.RecordingSpeaker, len(inspection.Speakers))
			for i, speaker := range inspection.Speakers {
				speakers[i] = editorial.RecordingSpeaker{Label: speaker.Label, SuggestedID: speaker.SuggestedID}
			}
			candidate := editorial.RecordingCandidate{
				Digest: selection.Digest, Identity: selection.Identity, Speakers: speakers,
			}
			if !editorial.MatchesCandidate(selection, candidate, in.Cast) {
				return nil, stateUnavailable
			}
			recordedTracks := make(map[string]bool, len(inspection.TrackIDs))
			for _, id := range inspection.TrackIDs {
				recordedTracks[id] = true
			}
			for _, id := range selection.Mapping {
				if !recordedTracks[id] {
					return nil, stateUnavailable
				}
			}
		}
	}
	return &editorialModelSetup{
		CampaignID:    in.CampaignID,
		SlotID:        in.SlotID,
		Folder:        binding.Folder,
		ArchivePath:   archivePath,
		ArchiveSHA256: archiveDigest,
		VaultDir:      cfg.VaultDir,
		ModelsPath:    cfg.ModelsPath,
		Mapping:       mapping,
		ModelEndpoint: cfg.ModelEndpoint,
		CredentialEnv: cfg.CredentialEnv,
		SharedRoots:   binding.SharedRoots,
		Library:       library,
	}, nil
}
