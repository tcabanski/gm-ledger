// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"gm-ledger/internal/chronicler"
)

const (
	editorialManifestLimit   = 64 << 10
	editorialArchiveLimit    = int64(512 << 20)
	editorialModelsLimit     = int64(64 << 10)
	editorialSnapshotEntries = 256
	editorialSnapshotBytes   = int64(32 << 20)
	editorialPreflightEnv    = "LEDGER_EDITORIAL_PREFLIGHT"
)

// editorialManifest is the worker manifest: Spec plus the explicit result output path.
type editorialManifest struct {
	chronicler.Spec
	Output *string `json:"output"`
}

type editorialPrivateEdit struct {
	Kind             string `json:"kind"`
	ExpectedRevision int    `json:"expectedRevision"`
	Replacement      string `json:"replacement"`
}

type editorialManifestOptions struct {
	privateCaptions bool
	privateEdit     *editorialPrivateEdit
}

type editorialOutput struct {
	chronicler.Result
	Provenance string `json:"provenance,omitempty"`
}

func readEditorialManifest(path string, sandbox ...string) ([]byte, error) {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsRune(path, 0) {
		return nil, errors.New("manifest path invalid")
	}
	if len(sandbox) > 0 {
		if len(sandbox) != 1 {
			return nil, errors.New("manifest path invalid")
		}
		if err := checkEditorialChain(sandbox[0], path, true); err != nil {
			return nil, errors.New("manifest path invalid")
		}
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return nil, errors.New("manifest path invalid")
	}
	linfo, err := os.Lstat(path)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() ||
		!editorialOwner(linfo) || linfo.Mode().Perm()&0o077 != 0 ||
		linfo.Size() < 1 || linfo.Size() > editorialManifestLimit {
		return nil, errors.New("manifest invalid")
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("manifest unavailable")
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(linfo, info) ||
		!editorialOwner(info) || info.Mode().Perm()&0o077 != 0 ||
		info.Size() < 1 || info.Size() > editorialManifestLimit {
		return nil, errors.New("manifest invalid")
	}
	data, err := io.ReadAll(io.LimitReader(file, editorialManifestLimit+1))
	if err != nil || len(data) == 0 || len(data) > editorialManifestLimit {
		return nil, errors.New("manifest invalid")
	}
	return data, nil
}

func decodeEditorialManifestOptions(data []byte) (chronicler.Spec, string, editorialManifestOptions, error) {
	var fields map[string]json.RawMessage
	if err := strictEditorialJSON(data, &fields); err != nil {
		return chronicler.Spec{}, "", editorialManifestOptions{}, err
	}
	var options editorialManifestOptions
	if raw, ok := fields["PrivateCaptions"]; ok {
		if err := strictEditorialJSON(raw, &options.privateCaptions); err != nil {
			return chronicler.Spec{}, "", editorialManifestOptions{}, err
		}
		delete(fields, "PrivateCaptions")
	}
	if raw, ok := fields["PrivateEdit"]; ok {
		var editFields map[string]json.RawMessage
		if err := strictEditorialJSON(raw, &editFields); err != nil {
			return chronicler.Spec{}, "", editorialManifestOptions{}, err
		}
		if len(editFields) != 3 {
			return chronicler.Spec{}, "", editorialManifestOptions{}, errors.New("PrivateEdit invalid")
		}
		for _, key := range []string{"kind", "expectedRevision", "replacement"} {
			value, ok := editFields[key]
			if !ok || strings.TrimSpace(string(value)) == "null" {
				return chronicler.Spec{}, "", editorialManifestOptions{}, errors.New("PrivateEdit invalid")
			}
		}
		var edit editorialPrivateEdit
		if err := strictEditorialJSON(raw, &edit); err != nil {
			return chronicler.Spec{}, "", editorialManifestOptions{}, err
		}
		options.privateEdit = &edit
		delete(fields, "PrivateEdit")
	}
	remaining, err := json.Marshal(fields)
	if err != nil {
		return chronicler.Spec{}, "", editorialManifestOptions{}, err
	}
	var manifest editorialManifest
	if err := strictEditorialJSON(remaining, &manifest); err != nil {
		return chronicler.Spec{}, "", editorialManifestOptions{}, err
	}
	if manifest.Output == nil || *manifest.Output == "" {
		return chronicler.Spec{}, "", editorialManifestOptions{}, errors.New("output path required")
	}
	return manifest.Spec, *manifest.Output, options, nil
}

func decodeEditorialManifestMode(data []byte) (chronicler.Spec, string, bool, error) {
	spec, output, options, err := decodeEditorialManifestOptions(data)
	return spec, output, options.privateCaptions, err
}

func decodeEditorialManifest(data []byte) (chronicler.Spec, string, error) {
	spec, output, _, err := decodeEditorialManifestMode(data)
	return spec, output, err
}

func editorialOwner(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

func resolveEditorialPath(rootPath, raw string) (string, error) {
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
		abs = filepath.Join(rootPath, raw)
	}
	rel, err := filepath.Rel(rootPath, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || !filepath.IsLocal(rel) {
		return "", errors.New("path outside sandbox")
	}
	return abs, nil
}

func checkEditorialChain(rootPath, abs string, requireExists bool) error {
	rel, err := filepath.Rel(rootPath, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || !filepath.IsLocal(rel) {
		return errors.New("path outside sandbox")
	}
	parts := strings.Split(rel, string(filepath.Separator))
	cur := rootPath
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

func editorialInputFile(rootPath, abs string, maxBytes int64) error {
	if err := checkEditorialChain(rootPath, abs, true); err != nil {
		return err
	}
	info, err := os.Lstat(abs)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() ||
		!editorialOwner(info) || info.Mode().Perm()&0o077 != 0 ||
		info.Size() < 1 || info.Size() > maxBytes {
		return errors.New("input file invalid")
	}
	return nil
}

func editorialPrivateDir(rootPath, abs string, mustExist bool) error {
	if err := checkEditorialChain(rootPath, abs, mustExist); err != nil {
		return err
	}
	info, err := os.Lstat(abs)
	if errors.Is(err, os.ErrNotExist) && !mustExist {
		return nil
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() ||
		!editorialOwner(info) || info.Mode().Perm()&0o077 != 0 {
		return errors.New("private directory invalid")
	}
	return nil
}

type editorialSnapshotState struct {
	entries int
	bytes   int64
}

func walkEditorialSnapshot(dir string, state *editorialSnapshotState) error {
	linfo, err := os.Lstat(dir)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.IsDir() ||
		!editorialOwner(linfo) || linfo.Mode().Perm()&0o077 != 0 {
		return errors.New("snapshot entry invalid")
	}
	file, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return errors.New("snapshot entry invalid")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.IsDir() || !os.SameFile(linfo, opened) ||
		!editorialOwner(opened) || opened.Mode().Perm()&0o077 != 0 {
		return errors.New("snapshot entry invalid")
	}
	remaining := editorialSnapshotEntries - state.entries
	entries, err := file.ReadDir(remaining + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return errors.New("snapshot unreadable")
	}
	if len(entries) > remaining {
		return errors.New("snapshot entry limit exceeded")
	}
	for _, entry := range entries {
		state.entries++
		child := filepath.Join(dir, entry.Name())
		info, err := os.Lstat(child)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("snapshot symlink rejected")
		}
		if !editorialOwner(info) || info.Mode().Perm()&0o077 != 0 {
			return errors.New("snapshot entry permissions invalid")
		}
		if info.IsDir() {
			if err := walkEditorialSnapshot(child, state); err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() {
			return errors.New("snapshot input must be regular")
		}
		if info.Size() < 0 || info.Size() > editorialSnapshotBytes-state.bytes {
			return errors.New("snapshot size limit exceeded")
		}
		state.bytes += info.Size()
	}
	return nil
}

func editorialCampaignFolder(folder string) bool {
	return folder != "" && folder != "." && !strings.Contains(folder, "\\") &&
		filepath.Clean(folder) == folder && filepath.IsLocal(folder)
}

func validateEditorialSnapshot(rootPath, vault, folder string) error {
	if err := editorialPrivateDir(rootPath, vault, true); err != nil {
		return err
	}
	if !editorialCampaignFolder(folder) {
		return errors.New("campaign folder invalid")
	}
	state := editorialSnapshotState{}
	if err := walkEditorialSnapshot(vault, &state); err != nil {
		return err
	}
	notes := filepath.Join(vault, "RPG", "Campaigns", filepath.FromSlash(folder), "Session Notes.md")
	info, err := os.Lstat(notes)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errors.New("aggregate notes invalid")
	}
	return nil
}

func editorialPathsOverlap(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	return a == b ||
		strings.HasPrefix(a, b+string(filepath.Separator)) ||
		strings.HasPrefix(b, a+string(filepath.Separator))
}

func prepareEditorialSpec(rootPath string, spec chronicler.Spec, outputRaw, manifestAbs string) (chronicler.Spec, string, error) {
	if strings.TrimSpace(spec.ModelEndpoint) == "" || spec.ModelEndpoint != strings.TrimSpace(spec.ModelEndpoint) ||
		strings.TrimSpace(spec.CredentialEnv) == "" || spec.CredentialEnv != strings.TrimSpace(spec.CredentialEnv) {
		return chronicler.Spec{}, "", errors.New("model endpoint and credential reference required")
	}
	archive, err := resolveEditorialPath(rootPath, spec.ArchivePath)
	if err != nil {
		return chronicler.Spec{}, "", err
	}
	state, err := resolveEditorialPath(rootPath, spec.StateDir)
	if err != nil {
		return chronicler.Spec{}, "", err
	}
	vault, err := resolveEditorialPath(rootPath, spec.VaultDir)
	if err != nil {
		return chronicler.Spec{}, "", err
	}
	models, err := resolveEditorialPath(rootPath, spec.ModelsPath)
	if err != nil {
		return chronicler.Spec{}, "", err
	}
	output, err := resolveEditorialPath(rootPath, outputRaw)
	if err != nil {
		return chronicler.Spec{}, "", err
	}
	if err := editorialInputFile(rootPath, archive, editorialArchiveLimit); err != nil {
		return chronicler.Spec{}, "", err
	}
	if err := editorialInputFile(rootPath, models, editorialModelsLimit); err != nil {
		return chronicler.Spec{}, "", err
	}
	if err := validateEditorialSnapshot(rootPath, vault, spec.Folder); err != nil {
		return chronicler.Spec{}, "", err
	}
	if err := editorialPrivateDir(rootPath, state, false); err != nil {
		return chronicler.Spec{}, "", err
	}
	if _, err := os.Lstat(output); err == nil {
		return chronicler.Spec{}, "", errors.New("output already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return chronicler.Spec{}, "", errors.New("output invalid")
	}
	outputDir := filepath.Dir(output)
	if err := editorialPrivateDir(rootPath, outputDir, false); err != nil {
		return chronicler.Spec{}, "", err
	}
	if editorialPathsOverlap(state, vault) || editorialPathsOverlap(state, archive) ||
		editorialPathsOverlap(state, models) || editorialPathsOverlap(state, output) ||
		editorialPathsOverlap(state, outputDir) {
		return chronicler.Spec{}, "", errors.New("state directory overlaps inputs or output")
	}
	if editorialPathsOverlap(outputDir, vault) || editorialPathsOverlap(outputDir, archive) ||
		editorialPathsOverlap(outputDir, models) ||
		editorialPathsOverlap(output, vault) || editorialPathsOverlap(output, archive) ||
		editorialPathsOverlap(output, models) || output == manifestAbs {
		return chronicler.Spec{}, "", errors.New("output overlaps inputs")
	}
	spec.ArchivePath = archive
	spec.StateDir = state
	spec.VaultDir = vault
	spec.ModelsPath = models
	return spec, output, nil
}

func editorialResultPresent(result chronicler.Result) bool {
	return result.Status != "" || result.Reason != "" || result.RunID != "" || result.ModelRevision != "" ||
		len(result.Documents) > 0 || len(result.Events) > 0 || len(result.Receipts) > 0 ||
		len(result.ModelReceipts) > 0 || len(result.Evidence) > 0
}

func writeEditorialOutput(output string, result chronicler.Result) error {
	return writeEditorialResult(output, result, "")
}

func writeEditorialResult(output string, result chronicler.Result, provenance string) error {
	data, err := json.Marshal(editorialOutput{Result: result, Provenance: provenance})
	if err != nil {
		return err
	}
	dir := filepath.Dir(output)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil || dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() ||
		!editorialOwner(dirInfo) || dirInfo.Mode().Perm()&0o077 != 0 {
		return errors.New("output directory invalid")
	}
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil || resolvedDir != dir {
		return errors.New("output directory contains symlink")
	}
	tempID, err := newRequestID()
	if err != nil {
		return err
	}
	temp := filepath.Join(dir, ".editorial-result-"+tempID)
	file, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(temp) }()
	if err := writeEditorialFile(file, data); err != nil {
		return err
	}
	if err := os.Link(temp, output); err != nil {
		return err
	}
	if err := os.Remove(temp); err != nil {
		return err
	}
	dirFile, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = dirFile.Close() }()
	return dirFile.Sync()
}

func runEditorial(ctx context.Context, manifestPath string) error {
	environment := os.Getenv("LEDGER_ENV")
	if environment == "" || !environmentPattern.MatchString(environment) {
		return fail("config", "LEDGER_ENV must be synthetic-<lowercase>")
	}
	preflight := os.Getenv(editorialPreflightEnv)
	if preflight != "" && preflight != "1" {
		return fail("config", editorialPreflightEnv+" must be 1 when set")
	}
	rootPath := os.Getenv("LEDGER_SANDBOX")
	if rootPath == "" {
		return fail("config", "LEDGER_SANDBOX is required")
	}
	validatedRoot, err := validateRoot(rootPath, environment)
	if err != nil {
		return fail("config", "sandbox verification failed")
	}
	rootPath = validatedRoot
	data, err := readEditorialManifest(manifestPath, rootPath)
	if err != nil {
		return fail("manifest", "manifest rejected")
	}
	spec, outputRaw, options, err := decodeEditorialManifestOptions(data)
	if err != nil {
		return fail("manifest", "manifest rejected")
	}
	if options.privateEdit != nil && options.privateCaptions {
		return fail("manifest", "PrivateEdit cannot combine with PrivateCaptions")
	}
	if options.privateEdit != nil && preflight == "1" {
		return fail("config", "PrivateEdit cannot combine with preflight")
	}
	spec, output, err := prepareEditorialSpec(rootPath, spec, outputRaw, manifestPath)
	if err != nil {
		return fail("path", "manifest paths rejected")
	}
	provenance := ""
	if options.privateCaptions {
		prepared, cleanup, prepareErr := prepareEditorialCaptions(rootPath, spec)
		if prepareErr != nil {
			return fail("input", "private captions rejected")
		}
		spec = prepared
		defer cleanup()
		provenance = editorialCaptionsProvenance
	}
	// Preflight validates paths, archive, recording, and mapping without model calls or writes.
	if preflight == "1" {
		if err := chronicler.CheckInput(spec); err != nil {
			return fail("input", "editorial input rejected")
		}
		return nil
	}
	if os.Getenv("LEDGER_EDITORIAL_MODEL_ENDPOINT") != spec.ModelEndpoint ||
		os.Getenv("LEDGER_EDITORIAL_CREDENTIAL_ENV") != spec.CredentialEnv {
		return fail("config", "model endpoint and credential reference must be approved by launcher")
	}
	if options.privateEdit != nil {
		result, editErr := chronicler.EditPrivateDraft(ctx, spec, options.privateEdit.Kind, options.privateEdit.ExpectedRevision, options.privateEdit.Replacement)
		if editErr != nil {
			if ctx.Err() != nil {
				return fail("cancelled", "editorial run cancelled")
			}
			return fail("engine", "private edit failed")
		}
		if err := writeEditorialResult(output, result, provenance); err != nil {
			return fail("output", "result output failed")
		}
		return nil
	}
	result, genErr := chronicler.Generate(ctx, spec)
	if genErr != nil {
		if editorialResultPresent(result) {
			if result.Status == "" || result.Status == "running" {
				result.Status = "held"
			}
			if result.Reason == "" {
				result.Reason = "Editorial generation did not complete"
			}
			if err := writeEditorialResult(output, result, provenance); err != nil {
				return fail("output", "result output failed")
			}
		}
		if ctx.Err() != nil {
			return fail("cancelled", "editorial run cancelled")
		}
		return fail("engine", "editorial generation failed")
	}
	if err := writeEditorialResult(output, result, provenance); err != nil {
		return fail("output", "result output failed")
	}
	return nil
}
