// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"gm-ledger/internal/chronicler"
)

const (
	m4FixtureMarkerName    = ".gm-ledger-m4-rehearsal"
	m4ReleaseResultLimit   = int64(64 << 20)
	m4ReleaseDefaultState  = "m4-rehearsal-state"
	m4ReleaseManifestLimit = editorialManifestLimit
)

// m4ReleaseManifest binds a disposable fixture root, worker-local private
// state and an already reviewed local engine result/staged archive. It never
// accepts document text, model URLs or arbitrary destination paths.
type m4ReleaseManifest struct {
	EnvironmentID    string            `json:"environmentId,omitempty"`
	FixtureDir       string            `json:"fixtureDir,omitempty"`
	FixtureRoot      string            `json:"fixtureRoot,omitempty"`
	VaultDir         string            `json:"vaultDir,omitempty"`
	VaultRoot        string            `json:"vaultRoot,omitempty"`
	CampaignDir      string            `json:"campaignDir"`
	StateDir         string            `json:"stateDir,omitempty"`
	RunID            string            `json:"runId"`
	Edition          string            `json:"edition"`
	CampaignRevision string            `json:"campaignRevision"`
	ControlVersions  map[string]string `json:"controlVersions,omitempty"`
	Number           int               `json:"number"`
	Title            string            `json:"title"`
	PlayedAt         time.Time         `json:"playedAt,omitempty"`
	Start            time.Time         `json:"start,omitempty"`
	PlayedDate       string            `json:"playedDate,omitempty"`
	Timezone         string            `json:"timezone,omitempty"`
	ChronicleName    string            `json:"chronicleName,omitempty"`
	ResultPath       string            `json:"resultPath,omitempty"`
	Output           string            `json:"output,omitempty"`
	ArchivePath      string            `json:"archivePath,omitempty"`
	ArchiveSHA256    string            `json:"archiveSha256,omitempty"`
	Speakers         map[string]string `json:"speakers,omitempty"`
}

type m4EngineOutput struct {
	chronicler.Result
	Provenance string `json:"provenance,omitempty"`
}

type m4PreviewFile struct {
	Path         string `json:"path"`
	Kind         string `json:"kind,omitempty"`
	Operation    string `json:"operation"`
	BaseHash     string `json:"baseHash"`
	IntendedHash string `json:"intendedHash"`
	Mode         uint32 `json:"mode"`
	Revision     int    `json:"revision,omitempty"`
}

type m4Preview struct {
	EnvironmentID string          `json:"environmentId"`
	RunID         string          `json:"runId"`
	Edition       string          `json:"edition"`
	RequestHash   string          `json:"requestHash"`
	PreviewHash   string          `json:"previewHash,omitempty"`
	Files         []m4PreviewFile `json:"files"`
}

type m4ApplyOutput struct {
	EnvironmentID string                     `json:"environmentId"`
	RunID         string                     `json:"runId"`
	Edition       string                     `json:"edition"`
	PreviewHash   string                     `json:"previewHash"`
	Files         []chronicler.M4ReceiptFile `json:"files"`
	Verified      bool                       `json:"verified"`
	Delivery      string                     `json:"delivery"`
}

func m4ReleaseRunIDValid(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		alnum := c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
		if i == 0 {
			if !alnum {
				return false
			}
			continue
		}
		if !alnum && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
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

func m4TopName(rootPath, abs string) string {
	rel, err := filepath.Rel(rootPath, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return strings.Split(rel, string(filepath.Separator))[0]
}

func m4PrivateWorkerPath(rootPath, abs string) bool {
	switch m4TopName(rootPath, abs) {
	case "source", "editorial-state", "model-state":
		return true
	}
	return false
}

func m4SinglePath(label string, values ...string) (string, error) {
	out := ""
	for _, value := range values {
		if value == "" {
			continue
		}
		if out != "" {
			return "", fmt.Errorf("ambiguous %s path", label)
		}
		out = value
	}
	if out == "" {
		return "", fmt.Errorf("missing %s path", label)
	}
	return out, nil
}

func m4ReadPrivateRegular(abs string, max int64) ([]byte, error) {
	info, err := m4PrivateRegularInfo(abs, max)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(abs, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("private file unavailable")
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) ||
		!editorialOwner(opened) || opened.Mode().Perm()&0o077 != 0 || opened.Size() < 1 || opened.Size() > max {
		return nil, errors.New("private file changed or invalid")
	}
	data, err := io.ReadAll(io.LimitReader(file, max+1))
	if err != nil || int64(len(data)) < 1 || int64(len(data)) > max {
		return nil, errors.New("private file unreadable or oversized")
	}
	return data, nil
}

func m4PrivateRegularInfo(abs string, max int64) (os.FileInfo, error) {
	info, err := os.Lstat(abs)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() ||
		!editorialOwner(info) || info.Mode().Perm()&0o077 != 0 || info.Size() < 1 || info.Size() > max {
		return nil, errors.New("private file invalid")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		return nil, errors.New("private file links invalid")
	}
	return info, nil
}

func m4VerifyPrivateDigest(abs, want string) error {
	if !validEditorialModelDigest(want) {
		return errors.New("invalid archive digest")
	}
	linfo, err := m4PrivateRegularInfo(abs, editorialArchiveLimit)
	if err != nil {
		return errors.New("archive invalid")
	}
	file, err := os.OpenFile(abs, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return errors.New("archive unavailable")
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(linfo, info) ||
		!editorialOwner(info) || info.Mode().Perm()&0o077 != 0 {
		return errors.New("archive changed or invalid")
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return errors.New("archive unreadable")
	}
	if hex.EncodeToString(hash.Sum(nil)) != want {
		return errors.New("archive digest mismatch")
	}
	return nil
}

func m4ReadFixtureMarker(abs string) ([]byte, error) {
	info, err := os.Lstat(abs)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() ||
		!editorialOwner(info) || info.Size() < 1 || info.Size() > maxMarkerBytes {
		return nil, errors.New("fixture marker invalid")
	}
	file, err := os.OpenFile(abs, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("fixture marker unavailable")
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) ||
		!editorialOwner(opened) || opened.Size() < 1 || opened.Size() > maxMarkerBytes {
		return nil, errors.New("fixture marker changed or invalid")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxMarkerBytes+1))
	if err != nil || len(data) < 1 || int64(len(data)) > maxMarkerBytes {
		return nil, errors.New("fixture marker unreadable or oversized")
	}
	return data, nil
}

func m4ValidateFixtureMarker(fixtureRoot, environment string) error {
	found := false
	for _, name := range []string{m4FixtureMarkerName, markerName} {
		markerPath := filepath.Join(fixtureRoot, name)
		if _, err := os.Lstat(markerPath); errors.Is(err, os.ErrNotExist) {
			continue
		}
		data, err := m4ReadFixtureMarker(markerPath)
		if err != nil {
			return errors.New("fixture marker invalid")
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

func m4LoadReleaseRequest(manifestPath string) (string, chronicler.M4ReleaseRequest, error) {
	environment := os.Getenv("LEDGER_ENV")
	if !environmentPattern.MatchString(environment) {
		return "", chronicler.M4ReleaseRequest{}, fail("config", "LEDGER_ENV must be synthetic-<lowercase>")
	}
	rootPath := os.Getenv("LEDGER_SANDBOX")
	if rootPath == "" {
		return "", chronicler.M4ReleaseRequest{}, fail("config", "LEDGER_SANDBOX is required")
	}
	rootPath, err := validateRoot(rootPath, environment)
	if err != nil {
		return "", chronicler.M4ReleaseRequest{}, err
	}
	data, err := readEditorialManifest(manifestPath, rootPath)
	if err != nil || len(data) > m4ReleaseManifestLimit {
		return "", chronicler.M4ReleaseRequest{}, errors.New("release manifest rejected")
	}
	var manifest m4ReleaseManifest
	if err := strictEditorialJSON(data, &manifest); err != nil {
		return "", chronicler.M4ReleaseRequest{}, errors.New("release manifest rejected")
	}
	if manifest.EnvironmentID != "" && manifest.EnvironmentID != environment {
		return "", chronicler.M4ReleaseRequest{}, errors.New("release manifest environment mismatch")
	}
	if !m4ReleaseRunIDValid(manifest.RunID) {
		return "", chronicler.M4ReleaseRequest{}, errors.New("release manifest run id invalid")
	}
	manifestAbs := filepath.Clean(manifestPath)

	fixtureRaw, err := m4SinglePath("fixture",
		manifest.FixtureDir, manifest.FixtureRoot, manifest.VaultDir, manifest.VaultRoot)
	if err != nil {
		return "", chronicler.M4ReleaseRequest{}, err
	}
	fixtureRoot, err := resolveEditorialPath(rootPath, fixtureRaw)
	if err != nil || fixtureRoot == rootPath ||
		!strings.HasPrefix(fixtureRoot, rootPath+string(filepath.Separator)) {
		return "", chronicler.M4ReleaseRequest{}, errors.New("fixture root must be a child of the sandbox")
	}
	if err := checkEditorialChain(rootPath, fixtureRoot, true); err != nil {
		return "", chronicler.M4ReleaseRequest{}, errors.New("fixture root path invalid")
	}
	info, err := os.Lstat(fixtureRoot)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", chronicler.M4ReleaseRequest{}, errors.New("fixture root invalid")
	}
	if err := requireOwnerOnly(info, "fixture root"); err != nil {
		return "", chronicler.M4ReleaseRequest{}, errors.New(err.Error())
	}
	if m4PrivateWorkerPath(rootPath, fixtureRoot) {
		return "", chronicler.M4ReleaseRequest{}, errors.New("fixture root overlaps private worker paths")
	}
	if err := m4ValidateFixtureMarker(fixtureRoot, environment); err != nil {
		return "", chronicler.M4ReleaseRequest{}, err
	}

	stateRaw := manifest.StateDir
	if stateRaw == "" {
		stateRaw = m4ReleaseDefaultState
	}
	stateDir, err := resolveEditorialPath(rootPath, stateRaw)
	if err != nil || stateDir == rootPath || editorialPathsOverlap(stateDir, fixtureRoot) ||
		m4PrivateWorkerPath(rootPath, stateDir) {
		return "", chronicler.M4ReleaseRequest{}, errors.New("release state path invalid or overlaps fixture")
	}
	if err := checkEditorialChain(rootPath, stateDir, false); err != nil {
		return "", chronicler.M4ReleaseRequest{}, errors.New("release state path invalid")
	}
	if stateInfo, statErr := os.Lstat(stateDir); statErr == nil {
		if stateInfo.Mode()&os.ModeSymlink != 0 || !stateInfo.IsDir() {
			return "", chronicler.M4ReleaseRequest{}, errors.New("release state invalid")
		}
		if err := requireOwnerOnly(stateInfo, "release state"); err != nil {
			return "", chronicler.M4ReleaseRequest{}, errors.New(err.Error())
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", chronicler.M4ReleaseRequest{}, errors.New("release state invalid")
	}
	if editorialPathsOverlap(manifestAbs, fixtureRoot) || editorialPathsOverlap(manifestAbs, stateDir) {
		return "", chronicler.M4ReleaseRequest{}, errors.New("release manifest overlaps fixture or state")
	}

	if manifest.ResultPath != "" && manifest.Output != "" {
		return "", chronicler.M4ReleaseRequest{}, errors.New("ambiguous result path")
	}
	resultRaw := manifest.ResultPath
	if resultRaw == "" {
		resultRaw = manifest.Output
	}
	if resultRaw == "" {
		// Worker-managed model runs keep the authoritative reviewed result here.
		resultRaw = path.Join(modelStateDir, manifest.RunID, modelResultName)
	}
	resultPath, err := resolveEditorialPath(rootPath, resultRaw)
	if err != nil {
		return "", chronicler.M4ReleaseRequest{}, errors.New("release result path invalid")
	}
	if editorialPathsOverlap(resultPath, fixtureRoot) || editorialPathsOverlap(resultPath, stateDir) ||
		resultPath == manifestAbs ||
		(m4PrivateWorkerPath(rootPath, resultPath) && m4TopName(rootPath, resultPath) != modelStateDir) {
		return "", chronicler.M4ReleaseRequest{}, errors.New("release result path overlaps fixture or state")
	}
	if err := checkEditorialChain(rootPath, resultPath, true); err != nil {
		return "", chronicler.M4ReleaseRequest{}, errors.New("release result path invalid")
	}
	resultData, err := m4ReadPrivateRegular(resultPath, m4ReleaseResultLimit)
	if err != nil {
		return "", chronicler.M4ReleaseRequest{}, errors.New("release result rejected")
	}
	var output m4EngineOutput
	if err := strictEditorialJSON(resultData, &output); err != nil {
		return "", chronicler.M4ReleaseRequest{}, errors.New("release result rejected")
	}
	if output.Provenance != "" {
		return "", chronicler.M4ReleaseRequest{}, errors.New("private or unverified result cannot be promoted")
	}
	if output.RunID != manifest.RunID {
		return "", chronicler.M4ReleaseRequest{}, errors.New("release result run mismatch")
	}
	switch output.Status {
	case "review", "ready", "completed":
	default:
		return "", chronicler.M4ReleaseRequest{}, errors.New("release result is not ready and reviewed")
	}
	if output.StopUncertain || output.ResumeAvailable {
		return "", chronicler.M4ReleaseRequest{}, errors.New("release result has unresolved work")
	}
	for _, receipt := range output.Receipts {
		if receipt.Destination == "Scheduler claim" {
			continue
		}
		switch receipt.State {
		case "verified", "queued", "uncertain", "intent", "local journal":
			return "", chronicler.M4ReleaseRequest{}, errors.New("release result has existing effects")
		}
	}

	archiveRaw := manifest.ArchivePath
	if archiveRaw == "" {
		archiveRaw = filepath.Join(filepath.Dir(resultPath), manifest.RunID+".zip")
	}
	archivePath, err := resolveEditorialPath(rootPath, archiveRaw)
	if err != nil || archivePath == resultPath || archivePath == manifestAbs ||
		editorialPathsOverlap(archivePath, fixtureRoot) || editorialPathsOverlap(archivePath, stateDir) ||
		(m4PrivateWorkerPath(rootPath, archivePath) && m4TopName(rootPath, archivePath) != modelStateDir) {
		return "", chronicler.M4ReleaseRequest{}, errors.New("staged archive path invalid or overlaps")
	}
	if err := checkEditorialChain(rootPath, archivePath, true); err != nil {
		return "", chronicler.M4ReleaseRequest{}, errors.New("staged archive path invalid")
	}
	if _, err := m4PrivateRegularInfo(archivePath, editorialArchiveLimit); err != nil {
		return "", chronicler.M4ReleaseRequest{}, errors.New("staged archive invalid")
	}
	if manifest.ArchiveSHA256 != "" {
		if err := m4VerifyPrivateDigest(archivePath, manifest.ArchiveSHA256); err != nil {
			return "", chronicler.M4ReleaseRequest{}, err
		}
	}
	source, err := chronicler.LoadSource(archivePath)
	if err != nil {
		return "", chronicler.M4ReleaseRequest{}, errors.New("staged archive rejected")
	}
	if strings.HasPrefix(source.Info.RecordingID, "private-captions-") {
		return "", chronicler.M4ReleaseRequest{}, errors.New("private source cannot be promoted")
	}

	playedAt := manifest.PlayedAt
	if !manifest.Start.IsZero() {
		if !manifest.PlayedAt.IsZero() && !manifest.PlayedAt.Equal(manifest.Start) {
			return "", chronicler.M4ReleaseRequest{}, errors.New("ambiguous played time")
		}
		playedAt = manifest.Start
	}
	req := chronicler.M4ReleaseRequest{
		Approved:         true,
		EnvironmentID:    environment,
		VaultRoot:        fixtureRoot,
		CampaignDir:      manifest.CampaignDir,
		StateDir:         stateDir,
		RunID:            manifest.RunID,
		Edition:          manifest.Edition,
		CampaignRevision: manifest.CampaignRevision,
		ControlVersions:  manifest.ControlVersions,
		Number:           manifest.Number,
		Title:            manifest.Title,
		PlayedAt:         playedAt,
		PlayedDate:       manifest.PlayedDate,
		Timezone:         manifest.Timezone,
		Documents:        output.Documents,
		Cues:             append([]chronicler.Cue(nil), source.Cues...),
		Speakers:         manifest.Speakers,
		ChronicleName:    manifest.ChronicleName,
	}
	return environment, req, nil
}

func m4SetGate(environment string) (func(), error) {
	if value := os.Getenv(chronicler.M4RehearsalFlagEnv); value != "" && value != "1" {
		return nil, errors.New("M4 rehearsal flag must be 1 when set")
	}
	if value := os.Getenv(chronicler.M4RehearsalIDEnv); value != "" && value != environment {
		return nil, errors.New("M4 rehearsal environment mismatch")
	}
	oldFlag, hadFlag := os.LookupEnv(chronicler.M4RehearsalFlagEnv)
	oldID, hadID := os.LookupEnv(chronicler.M4RehearsalIDEnv)
	restore := func() {
		if hadFlag {
			_ = os.Setenv(chronicler.M4RehearsalFlagEnv, oldFlag)
		} else {
			_ = os.Unsetenv(chronicler.M4RehearsalFlagEnv)
		}
		if hadID {
			_ = os.Setenv(chronicler.M4RehearsalIDEnv, oldID)
		} else {
			_ = os.Unsetenv(chronicler.M4RehearsalIDEnv)
		}
	}
	if err := os.Setenv(chronicler.M4RehearsalFlagEnv, "1"); err != nil {
		return nil, err
	}
	if err := os.Setenv(chronicler.M4RehearsalIDEnv, environment); err != nil {
		restore()
		return nil, err
	}
	return restore, nil
}

func m4PreviewFromPlan(plan chronicler.M4Plan) (m4Preview, error) {
	if plan.EnvironmentID == "" || plan.RunID == "" || plan.Edition == "" ||
		!validLowerHexID(plan.RequestHash) || len(plan.Files) == 0 {
		return m4Preview{}, errors.New("invalid release plan")
	}
	preview := m4Preview{
		EnvironmentID: plan.EnvironmentID,
		RunID:         plan.RunID,
		Edition:       plan.Edition,
		RequestHash:   plan.RequestHash,
		Files:         make([]m4PreviewFile, 0, len(plan.Files)),
	}
	seen := make(map[string]bool, len(plan.Files))
	for _, file := range plan.Files {
		if !m4SafeRelativePath(file.Path) || seen[file.Path] || !validLowerHexID(file.IntendedHash) ||
			file.BaseHash != "" && !validLowerHexID(file.BaseHash) {
			return m4Preview{}, errors.New("unsafe release plan path or digest")
		}
		switch file.Operation {
		case "create", "replace", "append":
		default:
			return m4Preview{}, errors.New("unsafe release plan operation")
		}
		seen[file.Path] = true
		preview.Files = append(preview.Files, m4PreviewFile{
			Path: file.Path, Kind: file.Kind, Operation: file.Operation,
			BaseHash: file.BaseHash, IntendedHash: file.IntendedHash,
			Mode: file.Mode, Revision: file.Revision,
		})
	}
	raw, err := json.Marshal(preview)
	if err != nil {
		return m4Preview{}, err
	}
	preview.PreviewHash = digest(string(raw))
	return preview, nil
}

func m4BuildPreview(manifestPath string) (m4Preview, error) {
	environment, req, err := m4LoadReleaseRequest(manifestPath)
	if err != nil {
		return m4Preview{}, err
	}
	restore, err := m4SetGate(environment)
	if err != nil {
		return m4Preview{}, err
	}
	defer restore()
	plan, err := chronicler.M4PrepareRehearsal(req)
	if err != nil {
		return m4Preview{}, fmt.Errorf("release preview rejected: %w", err)
	}
	if plan.EnvironmentID != req.EnvironmentID || plan.RunID != req.RunID || plan.Edition != req.Edition {
		return m4Preview{}, errors.New("release plan binding mismatch")
	}
	preview, err := m4PreviewFromPlan(plan)
	if err != nil {
		return m4Preview{}, err
	}
	return preview, nil
}

func runReleasePreview(manifestPath string) error {
	preview, err := m4BuildPreview(manifestPath)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(preview)
}

func m4RequirePreparedJournal(stateDir, runID string) error {
	if !m4ReleaseRunIDValid(runID) {
		return errors.New("release preview required")
	}
	journal := filepath.Join(stateDir, "m4-release-"+runID+".json")
	info, err := os.Lstat(journal)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() ||
		!editorialOwner(info) || info.Mode().Perm() != 0o600 {
		return errors.New("release preview required")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		return errors.New("release preview required")
	}
	return nil
}

func m4BuildApply(manifestPath, previewHash, edition string) (m4ApplyOutput, error) {
	if !validLowerHexID(previewHash) {
		return m4ApplyOutput{}, errors.New("explicit approval must be the exact preview hash")
	}
	environment, req, err := m4LoadReleaseRequest(manifestPath)
	if err != nil {
		return m4ApplyOutput{}, err
	}
	if err := m4RequirePreparedJournal(req.StateDir, req.RunID); err != nil {
		return m4ApplyOutput{}, err
	}
	restore, err := m4SetGate(environment)
	if err != nil {
		return m4ApplyOutput{}, err
	}
	defer restore()
	plan, err := chronicler.M4PrepareRehearsal(req)
	if err != nil {
		return m4ApplyOutput{}, fmt.Errorf("release approval binding rejected: %w", err)
	}
	if plan.EnvironmentID != req.EnvironmentID || plan.RunID != req.RunID || plan.Edition != req.Edition {
		return m4ApplyOutput{}, errors.New("release plan binding mismatch")
	}
	preview, err := m4PreviewFromPlan(plan)
	if err != nil {
		return m4ApplyOutput{}, err
	}
	if preview.Edition != req.Edition || edition != "" && edition != preview.Edition ||
		preview.PreviewHash != previewHash {
		return m4ApplyOutput{}, errors.New("approval does not match exact preview hash and edition")
	}
	receipt, err := chronicler.M4RecoverRehearsal(req)
	if err != nil {
		return m4ApplyOutput{}, fmt.Errorf("release apply failed: %w", err)
	}
	if !receipt.Verified || receipt.Delivery != "none" ||
		receipt.EnvironmentID != req.EnvironmentID || receipt.RunID != req.RunID ||
		receipt.Edition != req.Edition || len(receipt.Files) != len(plan.Files) {
		return m4ApplyOutput{}, errors.New("release receipt invalid")
	}
	planFiles := make(map[string]chronicler.M4ReleaseFile, len(plan.Files))
	for _, file := range plan.Files {
		planFiles[file.Path] = file
	}
	seen := make(map[string]bool, len(receipt.Files))
	out := m4ApplyOutput{
		EnvironmentID: receipt.EnvironmentID,
		RunID:         receipt.RunID,
		Edition:       receipt.Edition,
		PreviewHash:   preview.PreviewHash,
		Files:         make([]chronicler.M4ReceiptFile, 0, len(receipt.Files)),
		Verified:      receipt.Verified,
		Delivery:      receipt.Delivery,
	}
	for _, file := range receipt.Files {
		if !m4SafeRelativePath(file.Path) || seen[file.Path] || !validLowerHexID(file.IntendedHash) ||
			file.BaseHash != "" && !validLowerHexID(file.BaseHash) {
			return m4ApplyOutput{}, errors.New("unsafe release receipt path or digest")
		}
		planned, ok := planFiles[file.Path]
		if !ok || file.Operation != planned.Operation || file.BaseHash != planned.BaseHash ||
			file.IntendedHash != planned.IntendedHash || file.State != "verified" || !file.Verified {
			return m4ApplyOutput{}, errors.New("release receipt does not match plan")
		}
		seen[file.Path] = true
		out.Files = append(out.Files, file)
	}
	if len(seen) != len(plan.Files) {
		return m4ApplyOutput{}, errors.New("release receipt does not match plan")
	}
	return out, nil
}

func runReleaseApply(manifestPath, previewHash, edition string) error {
	out, err := m4BuildApply(manifestPath, previewHash, edition)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}
