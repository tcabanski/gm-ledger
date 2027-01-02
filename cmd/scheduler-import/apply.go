// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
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
	"reflect"
	"sort"
	"strings"
	"syscall"
	"time"

	"gm-ledger/internal/ledger"
)

// importRehearsalMarkerName is the separate opt-in marker required in the
// synthetic sandbox in addition to .gm-ledger-synthetic. Its format is the
// exact synthetic LEDGER_ENV value, optionally followed by one trailing
// newline (CRLF accepted): an owner-only (no group/other permission bits),
// regular, single-link file owned by the current user, at most 1 KiB.
const (
	importRehearsalMarkerName       = ".gm-ledger-import-rehearsal"
	importBackupRehearsalMarkerName = ".gm-ledger-import-backup-rehearsal"
	importMarkerLimit               = 1 << 10
	importSchemaName                = "ledger_import"
	importManifestTableName         = "import_manifest"
	importLockKey                   = int64(0x676d5f696d706c)
)

var (
	errApplyDBOpen   = errors.New("database open failed")
	errApplyDB       = errors.New("database operation failed")
	errApplyConflict = errors.New("target database is not a fresh matching rehearsal target")
	errApplyVerify   = errors.New("target database verification failed")
)

var importEvidenceTables = []string{"campaign", "cast_member", "recurrence_rule", "slot", "content", "attendance"}

var importForbiddenTables = []string{
	"acting_audit", "api_key", "audit", "claim_receipt",
	"discord_guild", "discord_interaction_receipt", "discord_preference",
	"editorial_recording", "editorial_run", "editorial_scan", "editorial_scan_day", "editorial_scan_policy",
	"job", "job_event", "login_session",
	"notification_delivery", "notification_intent", "notification_job", "notification_redaction_target",
	"oauth_state", "worker", "worker_folder",
}

type applyReport struct {
	DryRun                bool             `json:"dryRun"`
	Mode                  string           `json:"mode"`
	Outcome               string           `json:"outcome"`
	DatabaseConnected     bool             `json:"databaseConnected"`
	Imported              bool             `json:"imported"`
	Verified              bool             `json:"verified"`
	ConverterVersion      string           `json:"converterVersion"`
	Environment           string           `json:"environment"`
	SourcePin             string           `json:"sourcePin"`
	SourceVersion         string           `json:"sourceVersion"`
	CanonicalDigest       string           `json:"canonicalDigest"`
	TargetFingerprint     string           `json:"targetFingerprint"`
	ExclusionsFingerprint string           `json:"exclusionsFingerprint"`
	Counts                applyCounts      `json:"counts"`
	Exclusions            []applyExclusion `json:"exclusions"`
}

type applyCounts struct {
	Campaigns   int `json:"campaigns"`
	CastMembers int `json:"castMembers"`
	Rules       int `json:"rules"`
	Slots       int `json:"slots"`
	Contents    int `json:"contents"`
	Absences    int `json:"absences"`
}

type applyExclusion struct {
	Code  string `json:"code"`
	Count int    `json:"count"`
}

type applyExpected struct {
	Mode                  string
	Source                reportSource
	ConverterVersion      string
	CanonicalDigest       string
	Projection            projectedTarget
	TargetFingerprint     string
	Exclusions            []applyExclusion
	ExclusionsFingerprint string
	Counts                applyCounts
}

type projectedTarget struct {
	Campaigns   []pgCampaign `json:"campaigns"`
	CastMembers []pgCast     `json:"castMembers"`
	Rules       []pgRule     `json:"rules"`
	Slots       []pgSlot     `json:"slots"`
	Contents    []pgContent  `json:"contents"`
	Absences    []pgAbsence  `json:"absences"`
}

type projSettings struct {
	Mode             string `json:"mode"`
	UpdateNextTitle  bool   `json:"updateNextTitle"`
	UpdateNextTeaser bool   `json:"updateNextTeaser"`
	GenerateTeaser   *bool  `json:"generateTeaser,omitempty"`
	FoundryPosting   bool   `json:"foundryPosting"`
	PrepDelivery     bool   `json:"prepDelivery"`
	NotesDelivery    bool   `json:"notesDelivery"`
	TitlePrefix      string `json:"titlePrefix"`
	FixedTeaser      string `json:"fixedTeaser"`
}

// Typed database rows double as the explicit allowlisted projection: their
// snake_case JSON tags match the selected PostgreSQL columns and the exact
// JSON shape fed to jsonb_populate_recordset and read back with to_jsonb.
type pgCampaign struct {
	ID          string          `json:"id"`
	OwnerID     string          `json:"owner_id"`
	Name        string          `json:"name"`
	Revision    int64           `json:"revision"`
	WorkerID    *string         `json:"worker_id"`
	FolderID    *string         `json:"folder_id"`
	GMID        *string         `json:"gm_id"`
	Status      string          `json:"status"`
	System      string          `json:"system"`
	ShortName   string          `json:"short_name"`
	Description string          `json:"description"`
	StartNumber int             `json:"start_number"`
	StatusAt    string          `json:"status_at"`
	Settings    json.RawMessage `json:"settings"`
}

type pgCast struct {
	CampaignID  string          `json:"campaign_id"`
	ID          string          `json:"id"`
	Character   string          `json:"character"`
	DiscordID   *string         `json:"discord_id"`
	DiscordName *string         `json:"discord_name"`
	RealName    *string         `json:"real_name"`
	IsGM        bool            `json:"is_gm"`
	Companions  json.RawMessage `json:"companions"`
	RetiredAt   *string         `json:"retired_at"`
}

type pgRule struct {
	CampaignID      string `json:"campaign_id"`
	EffectiveDate   string `json:"effective_date"`
	FirstDate       string `json:"first_date"`
	LocalTime       string `json:"local_time"`
	Timezone        string `json:"timezone"`
	HonorsDST       bool   `json:"honors_dst"`
	DurationMinutes int    `json:"duration_minutes"`
	Pattern         string `json:"pattern"`
	MonthlyOrdinal  *int   `json:"monthly_ordinal"`
}

type pgSlot struct {
	CampaignID              string  `json:"campaign_id"`
	ID                      string  `json:"id"`
	Number                  *int    `json:"number"`
	Date                    string  `json:"date"`
	StartAt                 string  `json:"start_at"`
	DurationMinutes         int     `json:"duration_minutes"`
	TimeOverride            *string `json:"time_override"`
	DurationOverrideMinutes *int    `json:"duration_override_minutes"`
	Timezone                string  `json:"timezone"`
	Skipped                 bool    `json:"skipped"`
	Cancelled               bool    `json:"cancelled"`
	Extra                   bool    `json:"extra"`
	SessionZero             bool    `json:"session_zero"`
	M1Manual                bool    `json:"m1_manual"`
}

type pgContent struct {
	CampaignID   string  `json:"campaign_id"`
	Number       int     `json:"number"`
	Title        *string `json:"title"`
	Teaser       *string `json:"teaser"`
	TitleManual  bool    `json:"title_manual"`
	TeaserManual bool    `json:"teaser_manual"`
}

type pgAbsence struct {
	CampaignID     string  `json:"campaign_id"`
	SlotID         string  `json:"slot_id"`
	CastMemberID   string  `json:"cast_member_id"`
	Status         string  `json:"status"`
	SharedReason   *string `json:"shared_reason"`
	PrivateReason  *string `json:"private_reason"`
	ReasonAuthorID *string `json:"reason_author_id"`
	ReasonShared   bool    `json:"reason_shared"`
	Notes          *string `json:"notes"`
	UpdatedBy      *string `json:"updated_by"`
	UpdatedAt      string  `json:"updated_at"`
}

const (
	campaignColumns = "id, owner_id, name, revision, worker_id, folder_id, gm_id, status, system, short_name, description, start_number, status_at, settings"
	castColumns     = "campaign_id, id, character, discord_id, discord_name, real_name, is_gm, companions, retired_at"
	ruleColumns     = "campaign_id, effective_date, first_date, local_time, timezone, honors_dst, duration_minutes, pattern, monthly_ordinal"
	slotColumns     = "campaign_id, id, number, date, start_at, duration_minutes, time_override, duration_override_minutes, timezone, skipped, cancelled, extra, session_zero, m1_manual"
	contentColumns  = "campaign_id, number, title, teaser, title_manual, teaser_manual"
	absenceColumns  = "campaign_id, slot_id, cast_member_id, status, shared_reason, private_reason, reason_author_id, reason_shared, notes, updated_by, updated_at"

	insertCampaignSQL = `insert into public.campaign (` + campaignColumns + `) select ` + campaignColumns + ` from jsonb_populate_recordset(null::public.campaign, $1::jsonb)`
	insertCastSQL     = `insert into public.cast_member (` + castColumns + `) select ` + castColumns + ` from jsonb_populate_recordset(null::public.cast_member, $1::jsonb)`
	insertRuleSQL     = `insert into public.recurrence_rule (` + ruleColumns + `) select ` + ruleColumns + ` from jsonb_populate_recordset(null::public.recurrence_rule, $1::jsonb)`
	insertSlotSQL     = `insert into public.slot (` + slotColumns + `) select ` + slotColumns + ` from jsonb_populate_recordset(null::public.slot, $1::jsonb)`
	insertContentSQL  = `insert into public.content (` + contentColumns + `) select ` + contentColumns + ` from jsonb_populate_recordset(null::public.content, $1::jsonb)`
	insertAbsenceSQL  = `insert into public.attendance (` + absenceColumns + `) select ` + absenceColumns + ` from jsonb_populate_recordset(null::public.attendance, $1::jsonb)`

	readCampaignSQL = `select coalesce(jsonb_agg(to_jsonb(t) order by t.id collate "C"), '[]'::jsonb)::text from (select ` + campaignColumns + ` from public.campaign) t`
	readCastSQL     = `select coalesce(jsonb_agg(to_jsonb(t) order by t.campaign_id collate "C", t.id collate "C"), '[]'::jsonb)::text from (select ` + castColumns + ` from public.cast_member) t`
	readRuleSQL     = `select coalesce(jsonb_agg(to_jsonb(t) order by t.campaign_id collate "C", t.effective_date), '[]'::jsonb)::text from (select ` + ruleColumns + ` from public.recurrence_rule) t`
	readSlotSQL     = `select coalesce(jsonb_agg(to_jsonb(t) order by t.campaign_id collate "C", t.start_at, t.date, t.id collate "C"), '[]'::jsonb)::text from (select ` + slotColumns + ` from public.slot) t`
	readContentSQL  = `select coalesce(jsonb_agg(to_jsonb(t) order by t.campaign_id collate "C", t.number), '[]'::jsonb)::text from (select ` + contentColumns + ` from public.content) t`
	readAbsenceSQL  = `select coalesce(jsonb_agg(to_jsonb(t) order by t.campaign_id collate "C", t.slot_id collate "C", t.cast_member_id collate "C"), '[]'::jsonb)::text from (select ` + absenceColumns + ` from public.attendance) t`
)

type importManifestRow struct {
	Environment           string
	SourceSchemaVersion   int
	SourceVersion         string
	SourcePin             string
	ConverterVersion      string
	CanonicalDigest       string
	TargetFingerprint     string
	ExclusionsFingerprint string
}

func runApplyRehearsal(path, digest string, getenv func(string) string, stdout, stderr io.Writer) int {
	return runApplyReport(func() (*applyReport, error) {
		return applyRehearsal(path, digest, getenv)
	}, stdout, stderr)
}

func runApplyBackupRehearsal(path, digest string, getenv func(string) string, stdout, stderr io.Writer) int {
	return runApplyReport(func() (*applyReport, error) {
		return applyRehearsalMode(path, digest, getenv, importModeBackup)
	}, stdout, stderr)
}

func runApplyReport(apply func() (*applyReport, error), stdout, stderr io.Writer) int {
	report, err := apply()
	if err != nil {
		fmt.Fprintf(stderr, "scheduler-import: %v\n", err)
		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		fmt.Fprintf(stderr, "scheduler-import: write report: %v\n", err)
		return 1
	}
	return 0
}

func applyRehearsal(path, digest string, getenv func(string) string) (*applyReport, error) {
	return applyRehearsalMode(path, digest, getenv, importModeSynthetic)
}

func applyRehearsalMode(path, digest string, getenv func(string) string, mode importMode) (*applyReport, error) {
	if getenv("LEDGER_IMPORT_REHEARSAL") != "1" {
		return nil, errors.New("LEDGER_IMPORT_REHEARSAL=1 is required")
	}
	if mode == importModeBackup && getenv("LEDGER_IMPORT_BACKUP_REHEARSAL") != "1" {
		return nil, errors.New("LEDGER_IMPORT_BACKUP_REHEARSAL=1 is required")
	}
	environment := getenv("LEDGER_ENV")
	if !environmentPattern.MatchString(environment) {
		return nil, errors.New("LEDGER_ENV must be synthetic-<lowercase>")
	}
	sandbox := getenv("LEDGER_SANDBOX")
	if err := validateApplySandbox(sandbox); err != nil {
		return nil, err
	}
	if err := validateImportRehearsalMarker(sandbox, environment); err != nil {
		return nil, err
	}
	if mode == importModeBackup {
		if err := validateImportBackupRehearsalMarker(sandbox, environment); err != nil {
			return nil, err
		}
	}
	sourcePath, err := validateSourceCopyPath(sandbox, path)
	if err != nil {
		return nil, err
	}
	data, err := readOwnerOnlyRegular(sourcePath, maxInputBytes, "source copy")
	if err != nil {
		return nil, err
	}
	report, err := normalizeExportMode(data, environment, mode)
	if err != nil {
		// Normalization errors can quote source values; do not echo them.
		return nil, errors.New("export rejected")
	}
	if !applyValidDigest(digest) {
		return nil, errors.New("canonical digest must be 64 lowercase hex")
	}
	if report.Manifest.CanonicalDigest != digest {
		return nil, errors.New("canonical digest mismatch")
	}
	if len(report.Holds) != 0 {
		return nil, errors.New("export contains holds; apply refused")
	}
	expected, err := buildApplyExpected(report)
	if err != nil {
		if mode == importModeBackup {
			return nil, errors.New("export rejected")
		}
		return nil, err
	}
	if mode == importModeBackup {
		expected.Mode = "apply-backup-rehearsal"
	} else {
		expected.Mode = "apply-rehearsal"
	}
	role := getenv("LEDGER_DB_USER")
	if role == "" {
		return nil, errors.New("LEDGER_DB_USER is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := ledger.Open(ctx, sandbox, environment, role, false)
	if err != nil {
		return nil, errApplyDBOpen
	}
	defer func() { _ = store.DB.Close() }()
	if err := verifyTargetPostgres(ctx, store.DB); err != nil {
		return nil, err
	}
	return applyExpectedToStore(ctx, store, expected)
}

type backupDryRunReport struct {
	DryRun            bool             `json:"dryRun"`
	Mode              string           `json:"mode"`
	DatabaseConnected bool             `json:"databaseConnected"`
	Imported          bool             `json:"imported"`
	ConverterVersion  string           `json:"converterVersion"`
	Source            reportSource     `json:"source"`
	CanonicalDigest   string           `json:"canonicalDigest"`
	Counts            reportCounts     `json:"counts"`
	HoldCodes         []string         `json:"holdCodes"`
	Exclusions        []applyExclusion `json:"exclusions"`
}

func runBackupDryRun(path string, getenv func(string) string, stdout, stderr io.Writer) int {
	report, err := backupDryRun(path, getenv)
	if err != nil {
		fmt.Fprintf(stderr, "scheduler-import: %v\n", err)
		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		fmt.Fprintf(stderr, "scheduler-import: write report: %v\n", err)
		return 1
	}
	return 0
}

func backupDryRun(path string, getenv func(string) string) (*backupDryRunReport, error) {
	environment := getenv("LEDGER_ENV")
	if !environmentPattern.MatchString(environment) {
		return nil, errors.New("LEDGER_ENV must be synthetic-<lowercase>")
	}
	sandbox := getenv("LEDGER_SANDBOX")
	if err := validateApplySandbox(sandbox); err != nil {
		return nil, err
	}
	if err := validateImportRehearsalMarker(sandbox, environment); err != nil {
		return nil, err
	}
	if err := validateImportBackupRehearsalMarker(sandbox, environment); err != nil {
		return nil, err
	}
	if err := validateSandboxMarker(sandbox, environment, ".gm-ledger-synthetic", "base rehearsal marker"); err != nil {
		return nil, err
	}
	sourcePath, err := validateSourceCopyPath(sandbox, path)
	if err != nil {
		return nil, err
	}
	data, err := readOwnerOnlyRegular(sourcePath, maxInputBytes, "source copy")
	if err != nil {
		return nil, err
	}
	report, err := normalizeExportMode(data, environment, importModeBackup)
	if err != nil {
		// Normalization errors can quote private source values; do not echo them.
		return nil, errors.New("backup export rejected")
	}
	expected, err := buildApplyExpected(report)
	if err != nil {
		return nil, errors.New("backup export rejected")
	}
	seen := make(map[string]bool, len(report.Holds))
	holdCodes := make([]string, 0, len(report.Holds))
	for _, hold := range report.Holds {
		if !seen[hold.Code] {
			seen[hold.Code] = true
			holdCodes = append(holdCodes, hold.Code)
		}
	}
	sort.Strings(holdCodes)
	exclusions := make([]applyExclusion, len(expected.Exclusions))
	copy(exclusions, expected.Exclusions)
	return &backupDryRunReport{
		DryRun: true, Mode: "dry-run-backup", DatabaseConnected: false, Imported: false,
		ConverterVersion: report.ConverterVersion, Source: report.Source,
		CanonicalDigest: report.Manifest.CanonicalDigest, Counts: report.Counts,
		HoldCodes: holdCodes, Exclusions: exclusions,
	}, nil
}

func applyOwner(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

func validateApplySandbox(root string) error {
	if root == "" || !filepath.IsAbs(root) || root == string(filepath.Separator) || filepath.Clean(root) != root {
		return errors.New("sandbox must be an absolute canonical directory")
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || resolved != root {
		return errors.New("sandbox must not contain symlinks")
	}
	info, err := os.Lstat(root)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() ||
		!applyOwner(info) || info.Mode().Perm() != 0o700 {
		return errors.New("sandbox must be an owner-only 0700 directory")
	}
	return nil
}

func readOwnerOnlyRegular(path string, max int64, label string) ([]byte, error) {
	linfo, err := os.Lstat(path)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() ||
		!applyOwner(linfo) || linfo.Mode().Perm()&0o077 != 0 || linfo.Size() < 1 || linfo.Size() > max {
		return nil, fmt.Errorf("%s must be an owner-only regular single-link file", label)
	}
	stat, ok := linfo.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		return nil, fmt.Errorf("%s must be an owner-only regular single-link file", label)
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("%s unavailable", label)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(linfo, info) ||
		!applyOwner(info) || info.Mode().Perm()&0o077 != 0 || info.Size() < 1 || info.Size() > max {
		return nil, fmt.Errorf("%s changed or invalid", label)
	}
	openedStat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || openedStat.Nlink != 1 {
		return nil, fmt.Errorf("%s changed or invalid", label)
	}
	data, err := io.ReadAll(io.LimitReader(file, max+1))
	if err != nil {
		return nil, fmt.Errorf("%s unreadable", label)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("%s is empty", label)
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s exceeds size limit", label)
	}
	return data, nil
}

func validateImportRehearsalMarker(root, environment string) error {
	return validateSandboxMarker(root, environment, importRehearsalMarkerName, "rehearsal marker")
}

func validateImportBackupRehearsalMarker(root, environment string) error {
	return validateSandboxMarker(root, environment, importBackupRehearsalMarkerName, "backup rehearsal marker")
}

func validateSandboxMarker(root, environment, name, label string) error {
	data, err := readOwnerOnlyRegular(filepath.Join(root, name), importMarkerLimit, label)
	if err != nil {
		return errors.New(label + " invalid")
	}
	value := string(data)
	if strings.HasSuffix(value, "\n") {
		value = strings.TrimSuffix(value, "\n")
		value = strings.TrimSuffix(value, "\r")
	}
	if value != environment {
		return errors.New(label + " does not match LEDGER_ENV")
	}
	return nil
}

func validateSourceCopyPath(root, raw string) (string, error) {
	if raw == "" || strings.ContainsRune(raw, 0) || !filepath.IsAbs(raw) || filepath.Clean(raw) != raw {
		return "", errors.New("source copy must be an absolute canonical .json file directly beneath the sandbox")
	}
	resolved, err := filepath.EvalSymlinks(raw)
	if err != nil || resolved != raw {
		return "", errors.New("source copy must be an absolute canonical .json file directly beneath the sandbox")
	}
	rel, err := filepath.Rel(root, raw)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return "", errors.New("source copy must be an absolute canonical .json file directly beneath the sandbox")
	}
	if strings.ContainsRune(rel, filepath.Separator) || rel == ".json" || !strings.HasSuffix(rel, ".json") {
		return "", errors.New("source copy must be a direct .json child of the sandbox")
	}
	info, err := os.Lstat(raw)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", errors.New("source copy path invalid")
	}
	return raw, nil
}

func applyValidDigest(value string) bool {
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

func canonicalJSONBytes(data []byte) (json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("trailing JSON")
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(encoded), nil
}

func canonicalJSONValue(value any) (json.RawMessage, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return canonicalJSONBytes(encoded)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func pgTimestamp(raw string) string {
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return raw
	}
	return parsed.UTC().Round(time.Microsecond).Format(time.RFC3339Nano)
}

func pgTimestampPtr(raw *string) *string {
	if raw == nil {
		return nil
	}
	value := pgTimestamp(*raw)
	return &value
}

func stringPtrCopy(raw *string) *string {
	if raw == nil {
		return nil
	}
	value := *raw
	return &value
}

func intPtrCopy(raw *int) *int {
	if raw == nil {
		return nil
	}
	value := *raw
	return &value
}

func buildApplyExpected(report *report) (applyExpected, error) {
	if report == nil || len(report.Target.Campaigns) == 0 {
		return applyExpected{}, errors.New("export target is empty")
	}
	target := projectedTarget{
		Campaigns:   make([]pgCampaign, 0, len(report.Target.Campaigns)),
		CastMembers: make([]pgCast, 0, len(report.Target.CastMembers)),
		Rules:       make([]pgRule, 0, len(report.Target.Rules)),
		Slots:       make([]pgSlot, 0, len(report.Target.Slots)),
		Contents:    make([]pgContent, 0, len(report.Target.Contents)),
		Absences:    make([]pgAbsence, 0, len(report.Target.Absences)),
	}
	campaignStatusAt := make(map[string]string, len(report.Target.Campaigns))
	disabledRouting, folderBindings := 0, 0
	legacyGMAssignments, legacyGMStatuses := 0, 0
	for _, campaign := range report.Target.Campaigns {
		settings, err := canonicalJSONValue(projSettings{
			Mode:             campaign.Settings.Mode,
			UpdateNextTitle:  campaign.Settings.UpdateNextTitle,
			UpdateNextTeaser: campaign.Settings.UpdateNextTeaser,
			GenerateTeaser:   campaign.Settings.GenerateTeaser,
			FoundryPosting:   false,
			PrepDelivery:     false,
			NotesDelivery:    false,
			TitlePrefix:      campaign.Settings.TitlePrefix,
			FixedTeaser:      campaign.Settings.FixedTeaser,
		})
		if err != nil {
			return applyExpected{}, errors.New("export projection invalid")
		}
		for _, enabled := range []bool{campaign.Settings.FoundryPosting, campaign.Settings.PrepDelivery, campaign.Settings.NotesDelivery} {
			if enabled {
				disabledRouting++
			}
		}
		for _, route := range []string{campaign.Settings.FoundryWorld, campaign.Settings.GuildID,
			campaign.Settings.SchedulingChannelID, campaign.Settings.NotesChannelID, campaign.Settings.RecordingChannelID} {
			if route != "" {
				disabledRouting++
			}
		}
		if campaign.Settings.DocumentFolder != "" {
			folderBindings++
		}
		if campaign.GMID != "" {
			legacyGMAssignments++
		}
		if campaign.Status != "setup" {
			legacyGMStatuses++
		}
		statusAt := pgTimestamp(campaign.StatusAt)
		campaignStatusAt[campaign.ID] = statusAt
		target.Campaigns = append(target.Campaigns, pgCampaign{
			ID: campaign.ID, OwnerID: "fixture-operator", Name: campaign.Name,
			Revision: campaign.Revision, WorkerID: nil, FolderID: nil, GMID: nil,
			Status: "setup", System: campaign.System, ShortName: campaign.ShortName,
			Description: campaign.Description, StartNumber: campaign.StartNumber,
			StatusAt: statusAt, Settings: settings,
		})
	}
	for _, cast := range report.Target.CastMembers {
		if len(cast.Companions) > 8 {
			return applyExpected{}, errors.New("cast companions exceed target limit")
		}
		companions, err := canonicalJSONValue(cast.Companions)
		if err != nil {
			return applyExpected{}, errors.New("export projection invalid")
		}
		target.CastMembers = append(target.CastMembers, pgCast{
			CampaignID: cast.CampaignID, ID: cast.ID, Character: cast.Character,
			DiscordID: stringPtrCopy(cast.DiscordID), DiscordName: stringPtrCopy(cast.DiscordName),
			RealName: stringPtrCopy(cast.RealName), IsGM: cast.IsGM,
			Companions: companions, RetiredAt: pgTimestampPtr(cast.RetiredAt),
		})
	}
	for _, rule := range report.Target.Rules {
		var ordinal *int
		if rule.Pattern == "monthly" {
			value := rule.MonthlyOrdinal
			ordinal = &value
		}
		target.Rules = append(target.Rules, pgRule{
			CampaignID: rule.CampaignID, EffectiveDate: rule.Effective,
			FirstDate: rule.FirstDate, LocalTime: rule.LocalTime, Timezone: rule.Timezone,
			HonorsDST: rule.HonorsDST, DurationMinutes: rule.Duration,
			Pattern: rule.Pattern, MonthlyOrdinal: ordinal,
		})
	}
	lockExclusions := 0
	for _, slot := range report.Target.Slots {
		if slot.Locked {
			lockExclusions++
		}
		target.Slots = append(target.Slots, pgSlot{
			CampaignID: slot.CampaignID, ID: slot.ID, Number: intPtrCopy(slot.Number),
			Date: slot.Date, StartAt: pgTimestamp(slot.Start), DurationMinutes: slot.Duration,
			TimeOverride:            stringPtrCopy(slot.TimeOverride),
			DurationOverrideMinutes: intPtrCopy(slot.DurationOverrideMinutes),
			Timezone:                slot.Timezone, Skipped: slot.Skipped, Cancelled: slot.Cancelled,
			Extra: slot.Extra, SessionZero: slot.SessionZero, M1Manual: slot.Manual,
		})
	}
	for _, content := range report.Target.Contents {
		target.Contents = append(target.Contents, pgContent{
			CampaignID: content.CampaignID, Number: content.Number,
			Title: stringPtrCopy(content.Title), Teaser: stringPtrCopy(content.Teaser),
			TitleManual: content.TitleManual, TeaserManual: content.TeaserManual,
		})
	}
	for _, absence := range report.Target.Absences {
		updatedAt := absence.UpdatedAt
		if updatedAt == nil {
			// attendance.updated_at NOT NULL; campaign status_at deterministic source fallback.
			fallback := campaignStatusAt[absence.CampaignID]
			updatedAt = &fallback
		}
		target.Absences = append(target.Absences, pgAbsence{
			CampaignID: absence.CampaignID, SlotID: absence.SlotID,
			CastMemberID: absence.CastMemberID, Status: absence.Status,
			SharedReason:   stringPtrCopy(absence.SharedReason),
			PrivateReason:  stringPtrCopy(absence.PrivateReason),
			ReasonAuthorID: stringPtrCopy(absence.ReasonAuthorID),
			ReasonShared:   absence.ReasonShared, Notes: stringPtrCopy(absence.Notes),
			UpdatedBy: stringPtrCopy(absence.UpdatedBy), UpdatedAt: pgTimestamp(*updatedAt),
		})
	}
	exclusions := make([]applyExclusion, 0)
	addExclusion := func(code string, count int) {
		if count > 0 {
			exclusions = append(exclusions, applyExclusion{Code: code, Count: count})
		}
	}
	addExclusion("disabled_routing_excluded", disabledRouting)
	addExclusion("folder_binding_excluded", folderBindings)
	addExclusion("historical_delivery_excluded", report.Counts.DeliveryFacts)
	addExclusion("historical_processing_excluded", report.Counts.ProcessingFacts)
	addExclusion("historical_send_excluded", report.Counts.NeverReplayedSends)
	addExclusion("legacy_gm_assignment_excluded", legacyGMAssignments)
	addExclusion("legacy_gm_status_excluded", legacyGMStatuses)
	addExclusion("legacy_slot_lock_unrepresented", lockExclusions)
	targetJSON, err := json.Marshal(target)
	if err != nil {
		return applyExpected{}, errors.New("export projection invalid")
	}
	exclusionsJSON, err := json.Marshal(exclusions)
	if err != nil {
		return applyExpected{}, errors.New("export projection invalid")
	}
	return applyExpected{
		Mode:   report.Mode,
		Source: report.Source, ConverterVersion: report.ConverterVersion,
		CanonicalDigest: report.Manifest.CanonicalDigest, Projection: target,
		TargetFingerprint: sha256Hex(targetJSON), Exclusions: exclusions,
		ExclusionsFingerprint: sha256Hex(exclusionsJSON),
		Counts: applyCounts{
			Campaigns: len(report.Target.Campaigns), CastMembers: len(report.Target.CastMembers),
			Rules: len(report.Target.Rules), Slots: len(report.Target.Slots),
			Contents: len(report.Target.Contents), Absences: len(report.Target.Absences),
		},
	}, nil
}

func buildApplyOutput(outcome string, imported bool, expected applyExpected) *applyReport {
	exclusions := make([]applyExclusion, len(expected.Exclusions))
	copy(exclusions, expected.Exclusions)
	return &applyReport{
		DryRun: false, Mode: expected.Mode, Outcome: outcome,
		DatabaseConnected: true, Imported: imported, Verified: true,
		ConverterVersion: expected.ConverterVersion, Environment: expected.Source.Environment,
		SourcePin: expected.Source.Pin, SourceVersion: expected.Source.Version,
		CanonicalDigest: expected.CanonicalDigest, TargetFingerprint: expected.TargetFingerprint,
		ExclusionsFingerprint: expected.ExclusionsFingerprint, Counts: expected.Counts,
		Exclusions: exclusions,
	}
}

func verifyTargetPostgres(ctx context.Context, db *sql.DB) error {
	var listenAddresses string
	if err := db.QueryRowContext(ctx, `select current_setting('listen_addresses')`).Scan(&listenAddresses); err != nil {
		return errApplyDB
	}
	if listenAddresses != "" {
		return errApplyVerify
	}
	return nil
}

func applyExpectedToStore(ctx context.Context, store *ledger.Store, expected applyExpected) (*applyReport, error) {
	tx, err := store.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, errApplyDB
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `select pg_advisory_xact_lock($1)`, importLockKey); err != nil {
		return nil, errApplyDB
	}
	if _, err := tx.ExecContext(ctx, `lock table public.account, public.acting_audit, public.api_key,
		public.attendance, public.audit, public.campaign, public.cast_member, public.claim_receipt,
		public.content, public.discord_guild, public.discord_interaction_receipt, public.discord_preference,
		public.editorial_recording, public.editorial_run, public.editorial_scan, public.editorial_scan_day,
		public.editorial_scan_policy, public.gm_ledger_meta, public.job, public.job_event, public.login_session,
		public.notification_delivery, public.notification_intent, public.notification_job,
		public.notification_redaction_target, public.oauth_state, public.operator_grant, public.recurrence_rule,
		public.slot, public.worker, public.worker_folder in exclusive mode`); err != nil {
		return nil, errApplyDB
	}
	manifestExists, err := importManifestExists(ctx, tx)
	if err != nil {
		return nil, err
	}
	if !manifestExists {
		schemaExists, err := importSchemaExists(ctx, tx)
		if err != nil {
			return nil, err
		}
		if schemaExists {
			return nil, errApplyConflict
		}
		if err := verifyFreshTargetFootprint(ctx, tx, expected.Source.Environment); err != nil {
			return nil, err
		}
		if err := createImportManifestTable(ctx, tx); err != nil {
			return nil, errApplyDB
		}
		if err := insertProjection(ctx, tx, expected.Projection); err != nil {
			return nil, errApplyDB
		}
		if err := verifyAppliedTarget(ctx, tx, expected); err != nil {
			return nil, err
		}
		if err := insertImportManifest(ctx, tx, expected); err != nil {
			return nil, errApplyDB
		}
		manifest, err := readImportManifest(ctx, tx)
		if err != nil {
			return nil, err
		}
		if !manifestMatches(manifest, expected) {
			return nil, errApplyVerify
		}
		if err := tx.Commit(); err != nil {
			return nil, errApplyDB
		}
		return buildApplyOutput("applied", true, expected), nil
	}

	if _, err := tx.ExecContext(ctx, `lock table ledger_import.import_manifest in exclusive mode`); err != nil {
		return nil, errApplyDB
	}
	if err := verifySingleImportManifestTable(ctx, tx); err != nil {
		return nil, err
	}
	manifest, err := readImportManifest(ctx, tx)
	if err != nil {
		return nil, err
	}
	if !manifestMatches(manifest, expected) {
		return nil, errApplyConflict
	}
	if err := verifyAppliedTarget(ctx, tx, expected); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, errApplyDB
	}
	return buildApplyOutput("noop", false, expected), nil
}

func importSchemaExists(ctx context.Context, tx *sql.Tx) (bool, error) {
	var exists bool
	if err := tx.QueryRowContext(ctx, `select exists (
		select 1 from pg_catalog.pg_namespace where nspname = $1
	)`, importSchemaName).Scan(&exists); err != nil {
		return false, errApplyDB
	}
	return exists, nil
}

func importManifestExists(ctx context.Context, tx *sql.Tx) (bool, error) {
	var exists bool
	if err := tx.QueryRowContext(ctx, `select exists (
		select 1
		from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = $1 and c.relname = $2 and c.relkind in ('r', 'p')
	)`, importSchemaName, importManifestTableName).Scan(&exists); err != nil {
		return false, errApplyDB
	}
	return exists, nil
}

func verifySingleImportManifestTable(ctx context.Context, tx *sql.Tx) error {
	var relations, matching int
	if err := tx.QueryRowContext(ctx, `select count(*),
		count(*) filter (where c.relname = $2 and c.relkind in ('r', 'p'))
		from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = $1 and c.relkind in ('r', 'p', 'v', 'm', 'f', 'S', 'c')`,
		importSchemaName, importManifestTableName).Scan(&relations, &matching); err != nil {
		return errApplyDB
	}
	if relations != 1 || matching != 1 {
		return errApplyConflict
	}
	var columns string
	if err := tx.QueryRowContext(ctx, `select coalesce(string_agg(a.attname::text, ',' order by a.attnum), '')
		from pg_catalog.pg_attribute a
		join pg_catalog.pg_class c on c.oid = a.attrelid
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = $1 and c.relname = $2 and a.attnum > 0 and not a.attisdropped`,
		importSchemaName, importManifestTableName).Scan(&columns); err != nil {
		return errApplyDB
	}
	if columns != "singleton,environment,source_schema_version,source_version,source_pin,converter_version,canonical_digest,target_fingerprint,exclusions_fingerprint,created_at" {
		return errApplyConflict
	}
	return nil
}

func createImportManifestTable(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `create schema ledger_import`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `create table ledger_import.import_manifest (
		singleton boolean primary key default true check (singleton),
		environment text not null,
		source_schema_version integer not null,
		source_version text not null,
		source_pin text not null,
		converter_version text not null,
		canonical_digest text not null check (canonical_digest ~ '^[0-9a-f]{64}$'),
		target_fingerprint text not null check (target_fingerprint ~ '^[0-9a-f]{64}$'),
		exclusions_fingerprint text not null check (exclusions_fingerprint ~ '^[0-9a-f]{64}$'),
		created_at timestamptz not null default now()
	)`)
	return err
}

func verifyBaseFootprint(ctx context.Context, tx *sql.Tx, environment string) error {
	var total, matching int
	if err := tx.QueryRowContext(ctx, `select count(*),
		count(*) filter (where singleton and environment = $1)
		from public.gm_ledger_meta`, environment).Scan(&total, &matching); err != nil {
		return errApplyDB
	}
	if total != 1 || matching != 1 {
		return errApplyConflict
	}
	if err := tx.QueryRowContext(ctx, `select count(*),
		count(*) filter (where id = 'fixture-operator' and name = 'Fixture Operator')
		from public.account`).Scan(&total, &matching); err != nil {
		return errApplyDB
	}
	if total != 1 || matching != 1 {
		return errApplyConflict
	}
	if err := tx.QueryRowContext(ctx, `select count(*),
		count(*) filter (where account_id = 'fixture-operator')
		from public.operator_grant`).Scan(&total, &matching); err != nil {
		return errApplyDB
	}
	if total != 1 || matching != 1 {
		return errApplyConflict
	}
	for _, table := range importForbiddenTables {
		var exists bool
		if err := tx.QueryRowContext(ctx, `select exists (
			select 1 from public.`+table+` limit 1
		)`).Scan(&exists); err != nil {
			return errApplyDB
		}
		if exists {
			return errApplyConflict
		}
	}
	return nil
}

func verifyFreshTargetFootprint(ctx context.Context, tx *sql.Tx, environment string) error {
	if err := verifyBaseFootprint(ctx, tx, environment); err != nil {
		return err
	}
	for _, table := range importEvidenceTables {
		var exists bool
		if err := tx.QueryRowContext(ctx, `select exists (
			select 1 from public.`+table+` limit 1
		)`).Scan(&exists); err != nil {
			return errApplyDB
		}
		if exists {
			return errApplyConflict
		}
	}
	return nil
}

func insertProjectionRow(ctx context.Context, tx *sql.Tx, query string, rows any) error {
	data, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, query, string(data))
	return err
}

func insertProjection(ctx context.Context, tx *sql.Tx, target projectedTarget) error {
	if err := insertProjectionRow(ctx, tx, insertCampaignSQL, target.Campaigns); err != nil {
		return err
	}
	if err := insertProjectionRow(ctx, tx, insertCastSQL, target.CastMembers); err != nil {
		return err
	}
	if err := insertProjectionRow(ctx, tx, insertRuleSQL, target.Rules); err != nil {
		return err
	}
	if err := insertProjectionRow(ctx, tx, insertSlotSQL, target.Slots); err != nil {
		return err
	}
	if err := insertProjectionRow(ctx, tx, insertContentSQL, target.Contents); err != nil {
		return err
	}
	return insertProjectionRow(ctx, tx, insertAbsenceSQL, target.Absences)
}

func readProjectionRows(ctx context.Context, tx *sql.Tx, query string, out any) error {
	var data string
	if err := tx.QueryRowContext(ctx, query).Scan(&data); err != nil {
		return errApplyDB
	}
	if err := json.Unmarshal([]byte(data), out); err != nil {
		return errApplyVerify
	}
	return nil
}

func readProjection(ctx context.Context, tx *sql.Tx) (projectedTarget, error) {
	target := projectedTarget{
		Campaigns:   make([]pgCampaign, 0),
		CastMembers: make([]pgCast, 0),
		Rules:       make([]pgRule, 0),
		Slots:       make([]pgSlot, 0),
		Contents:    make([]pgContent, 0),
		Absences:    make([]pgAbsence, 0),
	}
	if err := readProjectionRows(ctx, tx, readCampaignSQL, &target.Campaigns); err != nil {
		return target, err
	}
	for i := range target.Campaigns {
		c := &target.Campaigns[i]
		c.StatusAt = pgTimestamp(c.StatusAt)
		settings, err := canonicalJSONBytes(c.Settings)
		if err != nil {
			return target, errApplyVerify
		}
		c.Settings = settings
	}
	if err := readProjectionRows(ctx, tx, readCastSQL, &target.CastMembers); err != nil {
		return target, err
	}
	for i := range target.CastMembers {
		c := &target.CastMembers[i]
		c.RetiredAt = pgTimestampPtr(c.RetiredAt)
		companions, err := canonicalJSONBytes(c.Companions)
		if err != nil {
			return target, errApplyVerify
		}
		c.Companions = companions
	}
	if err := readProjectionRows(ctx, tx, readRuleSQL, &target.Rules); err != nil {
		return target, err
	}
	if err := readProjectionRows(ctx, tx, readSlotSQL, &target.Slots); err != nil {
		return target, err
	}
	for i := range target.Slots {
		target.Slots[i].StartAt = pgTimestamp(target.Slots[i].StartAt)
	}
	if err := readProjectionRows(ctx, tx, readContentSQL, &target.Contents); err != nil {
		return target, err
	}
	if err := readProjectionRows(ctx, tx, readAbsenceSQL, &target.Absences); err != nil {
		return target, err
	}
	for i := range target.Absences {
		target.Absences[i].UpdatedAt = pgTimestamp(target.Absences[i].UpdatedAt)
	}
	return target, nil
}

func verifyAppliedTarget(ctx context.Context, tx *sql.Tx, expected applyExpected) error {
	if err := verifyBaseFootprint(ctx, tx, expected.Source.Environment); err != nil {
		return err
	}
	actual, err := readProjection(ctx, tx)
	if err != nil {
		return err
	}
	for _, campaign := range actual.Campaigns {
		if campaign.OwnerID != "fixture-operator" || campaign.Status != "setup" ||
			campaign.GMID != nil || campaign.WorkerID != nil || campaign.FolderID != nil {
			return errApplyVerify
		}
	}
	if !reflect.DeepEqual(actual, expected.Projection) {
		return errApplyVerify
	}
	targetJSON, err := json.Marshal(actual)
	if err != nil {
		return errApplyVerify
	}
	if sha256Hex(targetJSON) != expected.TargetFingerprint {
		return errApplyVerify
	}
	return nil
}

func insertImportManifest(ctx context.Context, tx *sql.Tx, expected applyExpected) error {
	_, err := tx.ExecContext(ctx, `insert into ledger_import.import_manifest
		(singleton, environment, source_schema_version, source_version, source_pin,
		converter_version, canonical_digest, target_fingerprint, exclusions_fingerprint)
		values (true, $1, $2, $3, $4, $5, $6, $7, $8)`,
		expected.Source.Environment, expected.Source.SchemaVersion, expected.Source.Version,
		expected.Source.Pin, expected.ConverterVersion, expected.CanonicalDigest,
		expected.TargetFingerprint, expected.ExclusionsFingerprint)
	return err
}

func readImportManifest(ctx context.Context, tx *sql.Tx) (importManifestRow, error) {
	rows, err := tx.QueryContext(ctx, `select environment, source_schema_version,
		source_version, source_pin, converter_version, canonical_digest,
		target_fingerprint, exclusions_fingerprint
		from ledger_import.import_manifest`)
	if err != nil {
		return importManifestRow{}, errApplyDB
	}
	defer func() { _ = rows.Close() }()
	found := make([]importManifestRow, 0, 1)
	for rows.Next() {
		var row importManifestRow
		if err := rows.Scan(&row.Environment, &row.SourceSchemaVersion, &row.SourceVersion,
			&row.SourcePin, &row.ConverterVersion, &row.CanonicalDigest,
			&row.TargetFingerprint, &row.ExclusionsFingerprint); err != nil {
			return importManifestRow{}, errApplyDB
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		return importManifestRow{}, errApplyDB
	}
	if len(found) != 1 {
		return importManifestRow{}, errApplyConflict
	}
	return found[0], nil
}

func manifestMatches(row importManifestRow, expected applyExpected) bool {
	return row.Environment == expected.Source.Environment &&
		row.SourceSchemaVersion == expected.Source.SchemaVersion &&
		row.SourceVersion == expected.Source.Version &&
		row.SourcePin == expected.Source.Pin &&
		row.ConverterVersion == expected.ConverterVersion &&
		row.CanonicalDigest == expected.CanonicalDigest &&
		row.TargetFingerprint == expected.TargetFingerprint &&
		row.ExclusionsFingerprint == expected.ExclusionsFingerprint
}
