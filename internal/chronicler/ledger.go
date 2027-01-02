// SPDX-License-Identifier: GPL-3.0-or-later
// Bounded, worker-only adapter from Ledger snapshots to the pinned Chronicler engine.

package chronicler

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gm-ledger/internal/editorial"
)

const (
	adapterMaxArchiveBytes = int64(512 << 20)
	adapterMaxModelsBytes  = int64(64 << 10)
	adapterMaxCast         = 64
)

// ModelPolicy is the single installation-approved model endpoint and credential
// reference used for one run. The reference is an environment variable name,
// never the secret value.
type ModelPolicy struct {
	Endpoint      string `json:"endpoint"`
	CredentialEnv string `json:"credentialEnv"`
}

type Seat struct {
	Character string `json:"character"`
	DiscordID string `json:"discordId"`
	IsGM      bool   `json:"isGm"`
}

type Spec struct {
	RunID              string
	CampaignID         string
	Campaign           string
	Folder             string
	SlotID             string
	Number             int
	Start              time.Time
	DurationMinutes    int
	GuildID            string
	RecordingChannelID string
	Timezone           string
	ArchivePath        string
	ArchiveSHA256      string
	StateDir           string
	VaultDir           string
	ModelsPath         string
	ModelEndpoint      string
	CredentialEnv      string
	Cast               []Seat
	Mapping            map[string]string
	StrictHistory      bool
	GenerateTeaser     *bool
	FixedTeaser        string
	Library            []LedgerLibrarySource
	StopRequested      <-chan struct{} `json:"-"`
}

type Result struct {
	Status          string          `json:"status"`
	Reason          string          `json:"reason,omitempty"`
	RunID           string          `json:"runId"`
	ModelRevision   string          `json:"modelRevision"`
	Documents       []Document      `json:"documents"`
	Events          []Event         `json:"events"`
	Receipts        []Receipt       `json:"receipts"`
	ModelReceipts   []UsageReceipt  `json:"modelReceipts"`
	Evidence        json.RawMessage `json:"evidence,omitempty"`
	StopUncertain   bool            `json:"stopUncertain,omitempty"`
	ResumeAvailable bool            `json:"resumeAvailable,omitempty"`
}

func validAdapterHex(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func validAdapterLabel(value string, limit int) bool {
	if value == "" || len(value) > limit || strings.TrimSpace(value) != value {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func adapterPath(raw string) (string, error) {
	if raw == "" || !filepath.IsAbs(raw) || filepath.Clean(raw) != raw || strings.ContainsRune(raw, 0) {
		return "", errors.New("invalid private path")
	}
	return raw, nil
}

func adapterOwner(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

func adapterRegular(path string, maxBytes int64, exact0600 bool) (os.FileInfo, error) {
	linfo, err := os.Lstat(path)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, errors.New("private file must be a regular file")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(linfo, info) {
		return nil, errors.New("private file changed")
	}
	if info.Size() < 1 || maxBytes > 0 && info.Size() > maxBytes {
		return nil, errors.New("private file size invalid")
	}
	if !adapterOwner(info) {
		return nil, errors.New("private file owner invalid")
	}
	perm := info.Mode().Perm()
	if exact0600 && perm != 0o600 || !exact0600 && perm&0o077 != 0 {
		return nil, errors.New("private file permissions invalid")
	}
	return info, nil
}

func adapterDir(path string, mustExist bool) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && !mustExist {
		return nil
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("private directory invalid")
	}
	if !adapterOwner(info) || info.Mode().Perm()&0o077 != 0 {
		return errors.New("private directory permissions invalid")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return errors.New("private directory contains a symlink")
	}
	return nil
}

func (p ModelPolicy) Validate(spec Spec) error {
	if p.Endpoint == "" || p.Endpoint != spec.ModelEndpoint || strings.TrimSpace(p.Endpoint) != p.Endpoint || !validEndpoint(p.Endpoint) {
		return errors.New("model endpoint is not approved")
	}
	if p.CredentialEnv == "" || p.CredentialEnv != spec.CredentialEnv || !credentialName.MatchString(p.CredentialEnv) {
		return errors.New("model credential reference invalid")
	}
	if _, err := credential(ModelRoute{Endpoint: p.Endpoint, CredentialEnv: p.CredentialEnv}); err != nil {
		return errors.New("model credential reference unavailable")
	}
	info, err := adapterRegular(spec.ModelsPath, adapterMaxModelsBytes, false)
	if err != nil {
		return errors.New("model configuration unavailable")
	}
	if info.Size() > adapterMaxModelsBytes {
		return errors.New("model configuration too large")
	}
	data, err := os.ReadFile(spec.ModelsPath)
	if err != nil || int64(len(data)) > adapterMaxModelsBytes {
		return errors.New("model configuration unavailable")
	}
	cfg := Config{
		ModelEndpoints:   []string{p.Endpoint},
		ModelCredentials: map[string]string{p.CredentialEnv: p.Endpoint},
	}
	doc, err := decodeModelTextForConfig(data, cfg)
	if err != nil {
		return errors.New("model configuration or installation policy invalid")
	}
	if doc.Role == nil {
		return errors.New("model configuration must use canonical writing and analysis_review roles")
	}
	if doc.Models == nil || doc.Models.Verifier == nil {
		return errors.New("model configuration must enable verifier")
	}
	for _, route := range doc.Models.Routes() {
		if route.Endpoint != p.Endpoint || routeCredentialRef(route) != p.CredentialEnv {
			return errors.New("model configuration route is not approved")
		}
	}
	return nil
}

func validateSpec(spec Spec) error {
	if !validAdapterHex(spec.RunID) || !validAdapterHex(spec.ArchiveSHA256) {
		return errors.New("invalid run or archive identity")
	}
	if !validAdapterLabel(spec.CampaignID, 200) || !validAdapterLabel(spec.SlotID, 200) {
		return errors.New("invalid campaign or slot identity")
	}
	if !validAdapterLabel(spec.Campaign, 200) {
		return errors.New("invalid campaign")
	}
	if !validAdapterLabel(spec.Folder, 240) {
		return errors.New("invalid campaign folder")
	}
	if _, err := campaignPath(spec.Folder); err != nil {
		return errors.New("invalid campaign folder")
	}
	if !snowflake(spec.GuildID) || !snowflake(spec.RecordingChannelID) {
		return errors.New("invalid recording venue")
	}
	if spec.Timezone != "" {
		if !validAdapterLabel(spec.Timezone, 64) || spec.Timezone == "Local" {
			return errors.New("invalid timezone")
		}
		if _, err := time.LoadLocation(spec.Timezone); err != nil {
			return errors.New("invalid timezone")
		}
	}
	if spec.Number < 0 || spec.Number > 100000000 || spec.Start.IsZero() || spec.DurationMinutes < 1 || spec.DurationMinutes > 24*60 {
		return errors.New("invalid session timing")
	}
	if _, err := adapterPath(spec.ArchivePath); err != nil {
		return err
	}
	if _, err := adapterPath(spec.StateDir); err != nil {
		return errors.New("invalid state directory")
	}
	if _, err := adapterPath(spec.VaultDir); err != nil {
		return errors.New("invalid vault directory")
	}
	if _, err := adapterPath(spec.ModelsPath); err != nil {
		return errors.New("invalid model configuration path")
	}
	if spec.StateDir == spec.VaultDir ||
		strings.HasPrefix(spec.StateDir, spec.VaultDir+string(filepath.Separator)) ||
		strings.HasPrefix(spec.VaultDir, spec.StateDir+string(filepath.Separator)) {
		return errors.New("state and vault directories must be separate")
	}
	if err := adapterDir(spec.StateDir, false); err != nil {
		return errors.New("state directory invalid")
	}
	if err := adapterDir(spec.VaultDir, true); err != nil {
		return errors.New("vault directory invalid")
	}
	if _, err := adapterRegular(spec.ModelsPath, adapterMaxModelsBytes, false); err != nil {
		return errors.New("model configuration invalid")
	}
	if _, err := os.Lstat(spec.ArchivePath); err == nil {
		if _, err := adapterRegular(spec.ArchivePath, adapterMaxArchiveBytes, false); err != nil {
			return errors.New("source archive invalid")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("source archive invalid")
	}
	if len(spec.Cast) == 0 || len(spec.Cast) > adapterMaxCast {
		return errors.New("invalid cast")
	}
	gmCount := 0
	seenID := map[string]bool{}
	for _, seat := range spec.Cast {
		if !validAdapterLabel(seat.Character, 200) || !snowflake(seat.DiscordID) || seenID[seat.DiscordID] {
			return errors.New("invalid cast")
		}
		seenID[seat.DiscordID] = true
		if seat.IsGM {
			gmCount++
		}
	}
	if gmCount != 1 {
		return errors.New("cast requires exactly one GM")
	}
	if len(spec.Mapping) == 0 {
		return errors.New("speaker mapping required")
	}
	for voice, id := range spec.Mapping {
		if !validAdapterLabel(voice, 200) || !validAdapterLabel(id, 64) {
			return errors.New("invalid speaker mapping")
		}
	}
	if err := validateLedgerLibrarySpec(spec); err != nil {
		return err
	}
	return nil
}

func adapterConfig(spec Spec) Config {
	timezone := spec.Timezone
	if timezone == "" {
		timezone = "UTC"
	}
	return Config{
		State:            spec.StateDir,
		Vault:            spec.VaultDir,
		Models:           spec.ModelsPath,
		Timezone:         timezone,
		TestMode:         true,
		ModelEndpoints:   []string{spec.ModelEndpoint},
		ModelCredentials: map[string]string{spec.CredentialEnv: spec.ModelEndpoint},
	}
}

func loadAdapterSource(path, digest string) (Source, error) {
	info, err := adapterRegular(path, adapterMaxArchiveBytes, false)
	if err != nil {
		return Source{}, errors.New("source rejected")
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return Source{}, errors.New("source unavailable")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return Source{}, errors.New("source changed")
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil || hex.EncodeToString(hash.Sum(nil)) != digest {
		return Source{}, errors.New("source digest mismatch")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return Source{}, errors.New("source unavailable")
	}
	parsed, err := editorial.ParseCaptionArchive(file, opened.Size())
	if err != nil || parsed.Format != "vtt" && parsed.Format != "srt" {
		return Source{}, errors.New("source rejected")
	}
	source := Source{Format: parsed.Format}
	source.Info.RecordingID = parsed.Info.RecordingID
	source.Info.Guild = Identity{Name: parsed.Info.Guild.Name, ID: parsed.Info.Guild.ID}
	source.Info.Channel = Identity{Name: parsed.Info.Channel.Name, ID: parsed.Info.Channel.ID}
	source.Info.Requester = Identity{Name: parsed.Info.Requester.Name, ID: parsed.Info.Requester.ID}
	source.Info.StartTime = parsed.Info.StartTime
	source.Info.Tracks = make([]Identity, len(parsed.Info.Tracks))
	for i, track := range parsed.Info.Tracks {
		source.Info.Tracks[i] = Identity{Name: track.Name, ID: track.ID}
	}
	source.Cues = make([]Cue, len(parsed.Cues))
	for i, cue := range parsed.Cues {
		source.Cues[i] = Cue{Number: cue.Number, Start: cue.Start, End: cue.End, Speaker: cue.Speaker, Text: cue.Text, Raw: cue.Raw}
	}
	return source, nil
}

func adapterStagedArchive(stateDir, runID string) (string, error) {
	path := filepath.Join(stateDir, runID+".zip")
	if _, err := os.Lstat(path); err == nil {
		return path, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("staged archive unavailable")
	}
	return "", nil
}

func verifyArchiveDigest(path, digest string) error {
	if _, err := adapterRegular(path, adapterMaxArchiveBytes, false); err != nil {
		return errors.New("archive invalid")
	}
	actual, err := fileDigest(path)
	if err != nil || actual != digest {
		return errors.New("archive digest mismatch")
	}
	return nil
}

func stageArchive(ctx context.Context, spec Spec, dest string) error {
	if _, err := os.Lstat(dest); err == nil {
		return verifyArchiveDigest(dest, spec.ArchiveSHA256)
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.New("staged archive unavailable")
	}
	srcInfo, err := adapterRegular(spec.ArchivePath, adapterMaxArchiveBytes, false)
	if err != nil {
		return errors.New("source archive invalid")
	}
	src, err := os.OpenFile(spec.ArchivePath, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return errors.New("source archive unavailable")
	}
	defer src.Close()
	opened, err := src.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(srcInfo, opened) {
		return errors.New("source archive changed")
	}
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return errors.New("staged archive could not be created")
	}
	keep := false
	defer func() {
		_ = out.Close()
		if !keep {
			_ = os.Remove(dest)
		}
	}()
	hash := sha256.New()
	buf := make([]byte, 32<<10)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := src.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > adapterMaxArchiveBytes {
				return errors.New("source archive too large")
			}
			if _, err := out.Write(buf[:n]); err != nil {
				return errors.New("staged archive write failed")
			}
			_, _ = hash.Write(buf[:n])
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return errors.New("source archive read failed")
		}
	}
	if total != srcInfo.Size() {
		return errors.New("source archive changed while staging")
	}
	if hex.EncodeToString(hash.Sum(nil)) != spec.ArchiveSHA256 {
		return errors.New("source archive digest mismatch")
	}
	if err := out.Sync(); err != nil {
		return errors.New("staged archive sync failed")
	}
	if err := out.Close(); err != nil {
		return errors.New("staged archive close failed")
	}
	readback, err := fileDigest(dest)
	if err != nil || readback != spec.ArchiveSHA256 {
		return errors.New("staged archive digest readback failed")
	}
	dir, err := os.Open(spec.StateDir)
	if err != nil {
		return errors.New("state directory unavailable")
	}
	err = dir.Sync()
	_ = dir.Close()
	if err != nil {
		return errors.New("state directory sync failed")
	}
	keep = true
	return nil
}

func adapterCast(seats []Seat) []CastMember {
	cast := make([]CastMember, len(seats))
	for i, seat := range seats {
		cast[i] = CastMember{
			ID:            seat.DiscordID,
			DiscordID:     seat.DiscordID,
			CharacterName: seat.Character,
			IsGM:          seat.IsGM,
		}
	}
	return cast
}

func cloneMapping(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneDocuments(in []Document) []Document {
	out := make([]Document, len(in))
	for i, d := range in {
		out[i] = d
		out[i].Findings = append([]string(nil), d.Findings...)
		out[i].Review = append(json.RawMessage(nil), d.Review...)
		out[i].History = append([]Candidate(nil), d.History...)
	}
	return out
}

func adapterEvents(a *App, runID string) ([]Event, error) {
	out := []Event{}
	var after int64
	for {
		rows, err := a.db.Query(`SELECT sequence,run,at,stage,detail FROM events WHERE run=? AND sequence>? ORDER BY sequence LIMIT 1000`, runID, after)
		if err != nil {
			return nil, errors.New("run events unavailable")
		}
		count := 0
		for rows.Next() {
			var v Event
			if err := rows.Scan(&v.Sequence, &v.Run, &v.At, &v.Stage, &v.Detail); err != nil {
				rows.Close()
				return nil, errors.New("run events unavailable")
			}
			if v.Stage == "verdict" {
				var detail verdictDetail
				if json.Unmarshal([]byte(v.Detail), &detail) == nil && detail.Review != nil {
					v.Detail, v.Review = detail.Detail, detail.Review
				}
			}
			out = append(out, v)
			after = v.Sequence
			count++
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, errors.New("run events unavailable")
		}
		if count < 1000 {
			return out, nil
		}
	}
}

func adapterResult(a *App, run Run) (Result, error) {
	events, err := adapterEvents(a, run.ID)
	if err != nil {
		return Result{}, err
	}
	receipts := []UsageReceipt{}
	for _, event := range events {
		if event.Stage != "model usage" {
			continue
		}
		var receipt UsageReceipt
		if json.Unmarshal([]byte(event.Detail), &receipt) == nil {
			receipts = append(receipts, receipt)
		}
	}
	result := Result{
		Status:        run.Status,
		Reason:        run.Reason,
		RunID:         run.ID,
		ModelRevision: run.ModelRevision,
		Documents:     cloneDocuments(run.Documents),
		Events:        events,
		Receipts:      append([]Receipt{}, run.Receipts...),
		ModelReceipts: receipts,
		StopUncertain: run.StopUncertain,
	}
	if run.Status == "stopped" && run.Private && !unknownDocument(run) && a.resumable(run) {
		result.ResumeAvailable = true
	}
	if run.Private {
		if data, err := runData(run); err == nil && len(data.Evidence) > 0 {
			result.Evidence = append(json.RawMessage(nil), data.Evidence...)
		}
	}
	return result, nil
}

func adapterCampaignID(campaignID string) string {
	return "private-linked-" + hash([]byte(campaignID))
}

func existingResult(a *App, run Run, spec Spec) (Result, error) {
	if run.ID != spec.RunID || run.CampaignID != adapterCampaignID(spec.CampaignID) && run.CampaignID != spec.CampaignID || run.Campaign != spec.Campaign ||
		run.Slot != spec.SlotID || run.Number != spec.Number || !run.Private {
		return Result{}, errors.New("run identity conflict")
	}
	status, reason := run.Status, run.Reason
	hold := run.StopUncertain || unknownDocument(run) || unknownReceipt(run) || run.Approved || hasEffects(run)
	data, dataErr := runData(run)
	if dataErr != nil {
		hold = true
	} else if data.SourceHash != spec.ArchiveSHA256 {
		return Result{}, errors.New("run source conflict")
	} else if data.Settings.ObsidianFolder != spec.Folder || data.Settings.GuildID != spec.GuildID || data.Settings.RecordingChannelID != spec.RecordingChannelID {
		return Result{}, errors.New("run identity conflict")
	}
	switch status {
	case "ready", "held", "review", "completed":
	default:
		hold = true
	}
	if hold {
		status = "held"
		reason = "Existing editorial work requires review before continuing"
	}
	if dataErr == nil {
		if err := verifyArchiveDigest(a.archivePath(run), data.SourceHash); err != nil {
			status, reason = "held", "Frozen source changed or unavailable"
		}
	}
	run.Status, run.Reason = status, reason
	return adapterResult(a, run)
}

func validateAdapterVenue(source Source, guild, channel string) error {
	if source.Info.Guild.ID != guild {
		return errors.New("recording guild mismatch")
	}
	if source.Info.Channel.ID != channel {
		return errors.New("recording channel mismatch")
	}
	return nil
}

func validateAdapterCueStructure(source Source) error {
	if len(source.Cues) == 0 {
		return errors.New("no transcript cues")
	}
	if len(SpeakerLabels(source.Cues)) == 0 {
		return errors.New("no speakers found")
	}
	seenCues := make(map[int]bool, len(source.Cues))
	for i, cue := range source.Cues {
		if cue.Speaker == "" {
			return fmt.Errorf("cue %d has unknown speaker", i+1)
		}
		if strings.TrimSpace(cue.Text) == "" {
			return fmt.Errorf("cue %d has empty text", i+1)
		}
		number, err := strconv.Atoi(cue.Number)
		if err != nil || number <= 0 || seenCues[number] {
			return fmt.Errorf("invalid source cue number at cue %d", i+1)
		}
		seenCues[number] = true
	}
	return nil
}

func validateAdapterTiming(source Source, start time.Time, durationMinutes int) error {
	startDelta := source.Info.StartTime.Sub(start)
	if startDelta < -30*time.Minute || startDelta > 30*time.Minute {
		return errors.New("recording start outside allowed window")
	}
	var maxEnd time.Duration
	for _, cue := range source.Cues {
		if cue.End > maxEnd {
			maxEnd = cue.End
		}
	}
	duration := time.Duration(durationMinutes) * time.Minute
	if maxEnd < duration-startDelta-90*time.Minute || maxEnd > duration-startDelta+120*time.Minute {
		return errors.New("last cue end outside allowed window")
	}
	return nil
}

func validateAdapterRecording(source Source, spec Spec, mapping map[string]string) error {
	if len(source.Cues) == 0 {
		return errors.New("no transcript cues")
	}
	if err := validateAdapterVenue(source, spec.GuildID, spec.RecordingChannelID); err != nil {
		return err
	}
	labels := SpeakerLabels(source.Cues)
	if len(labels) == 0 {
		return errors.New("no speakers found")
	}
	natural, err := ResolveSpeakers(source, nil)
	if err != nil {
		return err
	}
	for _, label := range labels {
		id, ok := mapping[label]
		if !ok || id == "" {
			return errors.New("speaker mapping missing label")
		}
		if match, ok := natural[label]; ok && match.ID != id {
			return errors.New("speaker mapping conflicts with track match")
		}
	}
	if err := validateAdapterCueStructure(source); err != nil {
		return err
	}
	return validateAdapterTiming(source, spec.Start, spec.DurationMinutes)
}

func adapterRun(spec Spec, source Source) Run {
	return Run{
		ID:         spec.RunID,
		Campaign:   spec.Campaign,
		CampaignID: adapterCampaignID(spec.CampaignID),
		Slot:       spec.SlotID,
		Date:       spec.Start.UTC().Format("2006-01-02"),
		Number:     spec.Number,
		Status:     "ready",
		Reason:     "Speaker mapping confirmed; ready for private drafting",
		Source:     sourceView(source),
		Mapping:    cloneMapping(spec.Mapping),
		Documents:  []Document{},
		Receipts:   []Receipt{},
		Private:    true,
	}
}

func adapterRunData(spec Spec) RunData {
	return RunData{
		LinkedCampaignID: spec.CampaignID,
		Format:           ".zip",
		Dramatic:         true,
		Settings: CampaignSettings{
			Mode:               "full",
			ObsidianFolder:     spec.Folder,
			GuildID:            spec.GuildID,
			RecordingChannelID: spec.RecordingChannelID,
			GenerateTeaser:     spec.GenerateTeaser,
			FixedTeaser:        spec.FixedTeaser,
		},
		Cast:       adapterCast(spec.Cast),
		StartsAt:   spec.Start.UTC().Format(time.RFC3339),
		Duration:   spec.DurationMinutes,
		SourceHash: spec.ArchiveSHA256,
		AutoDraft:  true,
	}
}

func validateAdapterInput(source Source, spec Spec, run Run, data RunData) error {
	if err := validateAdapterRecording(source, spec, run.Mapping); err != nil {
		return err
	}
	checkRun, checkData := run, data
	setData(&checkRun, checkData)
	_, err := validateSourceMapping(checkRun, source, run.Mapping)
	return err
}

func CheckInput(spec Spec) error {
	if err := validateSpec(spec); err != nil {
		return err
	}
	if err := verifyArchiveDigest(spec.ArchivePath, spec.ArchiveSHA256); err != nil {
		return err
	}
	source, err := loadAdapterSource(spec.ArchivePath, spec.ArchiveSHA256)
	if err != nil {
		return err
	}
	run := adapterRun(spec, source)
	return validateAdapterInput(source, spec, run, adapterRunData(spec))
}

func Generate(ctx context.Context, spec Spec) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := validateSpec(spec); err != nil {
		return Result{}, err
	}
	policy := ModelPolicy{Endpoint: spec.ModelEndpoint, CredentialEnv: spec.CredentialEnv}
	if err := policy.Validate(spec); err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	app, err := openApp(adapterConfig(spec))
	if err != nil {
		return Result{}, errors.New("chronicler engine unavailable")
	}
	app.runContext = ctx
	defer app.close()
	app.setTestModeOverride(true)
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if existing, loadErr := app.load(spec.RunID); loadErr == nil {
		return existingResult(app, existing, spec)
	} else if !errors.Is(loadErr, sql.ErrNoRows) {
		return Result{}, errors.New("private run state unavailable")
	}

	staged, err := adapterStagedArchive(spec.StateDir, spec.RunID)
	if err != nil {
		return Result{}, err
	}
	newStaged := false
	if staged == "" {
		staged = filepath.Join(spec.StateDir, spec.RunID+".zip")
		if err := stageArchive(ctx, spec, staged); err != nil {
			return Result{}, err
		}
		newStaged = true
	}
	if err := ctx.Err(); err != nil {
		if newStaged {
			_ = os.Remove(staged)
		}
		return Result{}, err
	}
	source, err := loadAdapterSource(staged, spec.ArchiveSHA256)
	if err != nil {
		if newStaged {
			_ = os.Remove(staged)
		}
		return Result{}, err
	}
	run := adapterRun(spec, source)
	data := adapterRunData(spec)
	if err := validateAdapterInput(source, spec, run, data); err != nil {
		return Result{}, err
	}
	if err := app.vaultContext(&data); err != nil {
		return Result{}, errors.New("vault context unavailable")
	}
	if spec.StrictHistory {
		if err := applyStrictHistory(&data, spec.Number); err != nil {
			return Result{}, err
		}
	}
	setData(&run, data)
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	archive := app.archivePath(run)
	if archive != staged {
		return Result{}, errors.New("staged archive path mismatch")
	}
	if err := app.verifySource(run); err != nil {
		return Result{}, errors.New("frozen source verification failed")
	}
	_, revision, err := app.currentModels()
	if err != nil {
		return Result{}, errors.New("model revision unavailable")
	}
	run.ModelRevision = revision
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := indexLedgerLibrary(ctx, app, spec); err != nil {
		return Result{}, err
	}
	if err := app.save(&run, "import", "Private source staged; speaker mapping confirmed"); err != nil {
		return Result{}, errors.New("private run could not be saved")
	}
	if err := ctx.Err(); err != nil {
		run.Status, run.Reason = "held", "Cancelled before editorial generation"
		_ = app.save(&run, "attention", run.Reason)
		return Result{}, err
	}
	run.Status, run.Reason = "running", "Working on generate"
	if err := app.save(&run, "generate", run.Reason); err != nil {
		return Result{}, errors.New("private run could not be started")
	}
	if err := ctx.Err(); err != nil {
		run.Status, run.Reason = "held", "Cancelled before editorial generation"
		_ = app.save(&run, "attention", run.Reason)
		return Result{}, err
	}
	watch := startStopWatch(app, run.ID, spec.StopRequested)
	defer watch.finish()
	genErr := app.generate(&run)
	stopRequested := watch.finish()
	if err := ctx.Err(); err != nil {
		if persisted, loadErr := app.load(run.ID); loadErr == nil {
			run = persisted
		}
		if unknownDocument(run) || unknownReceipt(run) {
			run.Status = "interrupted"
			run.Reason = "Editorial work requires reconciliation after an uncertain operation"
		} else if run.Status != "interrupted" && run.Status != "stopping" && run.Status != "stopped" {
			run.Status = "held"
			run.Reason = "Editorial generation cancelled; review private checkpoint"
		}
		_ = app.save(&run, "attention", run.Reason)
		result, resultErr := adapterResult(app, run)
		if resultErr != nil {
			return Result{}, errors.New("editorial generation cancelled")
		}
		return result, errors.New("editorial generation cancelled")
	}
	if result, stopped, err := finishStoppedRun(app, &run, stopRequested, genErr); stopped {
		return result, err
	}
	if genErr != nil {
		if run.Status != "interrupted" {
			run.Status = "held"
		}
		run.Reason = "Editorial generation did not complete; review private checkpoint"
		if unknownDocument(run) || unknownReceipt(run) {
			run.Status = "interrupted"
			run.Reason = "Editorial work requires reconciliation after an uncertain operation"
		}
		_ = app.save(&run, "attention", run.Reason)
		result, resultErr := adapterResult(app, run)
		if resultErr != nil {
			return Result{}, errors.New("editorial generation did not complete")
		}
		return result, errors.New("editorial generation did not complete")
	}
	refreshStatus(&run)
	if err := app.save(&run, "checkpoint", run.Reason); err != nil {
		return Result{}, errors.New("editorial checkpoint could not be saved")
	}
	return adapterResult(app, run)
}
