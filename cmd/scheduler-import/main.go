// SPDX-License-Identifier: GPL-3.0-or-later

// Command scheduler-import imports a synthetic Scheduler export copy. It
// defaults to a bounded, read-only dry-run report that never connects to a
// database and writes only to stdout. Opt-in --apply-rehearsal imports into a
// fresh synthetic PostgreSQL target; it never writes to the source, never turns
// historical sends into live work, and is not a real-data copy converter.
//
// Canonical input envelope:
//
//	{
//	  "schemaVersion": 1,
//	  "source": {
//	    "name": "gm-scheduler",
//	    "version": "efbba72d07c04d04c9081a1f47b106ef73111da8",
//	    "pin": "efbba72d07c04d04c9081a1f47b106ef73111da8"
//	  },
//	  "environment": "synthetic-...",
//	  "campaigns": [ ... ],
//	  "castMembers": [ ... ],
//	  "rules": [ ... ],
//	  "slots": [ ... ],
//	  "contents": [ ... ],
//	  "absences": [ ... ],
//	  "discordReceipts": [ ... ],     // optional historical facts
//	  "notesPublications": [ ... ],   // optional historical facts
//	  "discordJobs": [ ... ],         // optional never-replayed sends
//	  "processingFacts": [ ... ]      // optional restricted history
//	}
//
// Legacy Prisma-style camelCase fields are normalized to the M2 target shapes.
// Unknown schemas, fields, settings, duplicate JSON keys and trailing JSON are
// rejected. The flat source.version/sourcePin form is accepted for synthetic
// exports only; backup exports require an explicit gm-scheduler source object.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	expectedPin       = "efbba72d07c04d04c9081a1f47b106ef73111da8"
	backupPin         = "90a4ed8047d89ede3b0a17e0453b516b96aaea41"
	expectedSchema    = 1
	converterVersion  = "scheduler-import/1"
	maxInputBytes     = 4 << 20
	maxJSONDepth      = 32
	dateLayout        = "2006-01-02"
	maxDiscordRouteLn = 20
)

type importMode string

const (
	importModeSynthetic importMode = "synthetic"
	importModeBackup    importMode = "backup"
)

var (
	environmentPattern = regexp.MustCompile(`^synthetic-[a-z0-9-]{1,40}$`)
	clockPattern       = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
)

var contractLimits = []string{
	"dry-run path: no database connection, no writes to the source or target, no actual import",
	"single synthetic export JSON copy; no live data, credentials, secrets or private worker state",
	"maximum input size is 4 MiB; duplicate JSON keys, invalid UTF-8 and trailing input are rejected",
	"unknown schemas, fields, settings and drift are rejected rather than ignored",
	"historical delivery and processing facts are preservation-only; unsent legacy sends are never replayed",
	"prepDelivery, recording-cleanup-only execution and installation-specific account/role mapping are held for review",
	"output contains restricted attendance history and must not be published or used as a public manifest",
}

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	var path string
	switch {
	case len(args) == 1 && !strings.HasPrefix(args[0], "-"):
		path = args[0]
	case len(args) == 2 && (args[0] == "--dry-run" || args[0] == "-dry-run") && !strings.HasPrefix(args[1], "-"):
		path = args[1]
	case len(args) == 3 && args[0] == "--apply-rehearsal":
		return runApplyRehearsal(args[1], args[2], getenv, stdout, stderr)
	case len(args) == 2 && args[0] == "--dry-run-backup" && !strings.HasPrefix(args[1], "-"):
		return runBackupDryRun(args[1], getenv, stdout, stderr)
	case len(args) == 3 && args[0] == "--apply-backup-rehearsal":
		return runApplyBackupRehearsal(args[1], args[2], getenv, stdout, stderr)
	default:
		fmt.Fprintln(stderr, "usage: scheduler-import [--dry-run] <synthetic-export.json>")
		fmt.Fprintln(stderr, "       scheduler-import --apply-rehearsal <absolute-copy.json> <canonical-digest>")
		fmt.Fprintln(stderr, "       scheduler-import --dry-run-backup <absolute-copy.json>")
		fmt.Fprintln(stderr, "       scheduler-import --apply-backup-rehearsal <absolute-copy.json> <canonical-digest>")
		return 2
	}
	data, err := readInput(path)
	if err != nil {
		fmt.Fprintf(stderr, "scheduler-import: %v\n", err)
		return 1
	}
	report, err := normalizeExport(data, getenv("LEDGER_ENV"))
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

func readInput(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("input: %v", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, errors.New("input: must be a regular file, not a symlink or directory")
	}
	if info.Size() > maxInputBytes {
		return nil, fmt.Errorf("input: exceeds %d byte limit", maxInputBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("input: %v", err)
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || st.Size() > maxInputBytes {
		return nil, errors.New("input: file changed or is not a regular bounded file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxInputBytes+1))
	if err != nil {
		return nil, fmt.Errorf("input: %v", err)
	}
	if len(data) == 0 {
		return nil, errors.New("input: empty export")
	}
	if len(data) > maxInputBytes {
		return nil, fmt.Errorf("input: exceeds %d byte limit", maxInputBytes)
	}
	return data, nil
}

type obj = map[string]any

func parseStrictJSON(data []byte) (any, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("json: invalid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	value, err := decodeJSONValue(dec, "$", 0)
	if err != nil {
		return nil, err
	}
	if tok, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, fmt.Errorf("json: trailing input: %v", err)
		}
		return nil, fmt.Errorf("json: trailing token %v", tok)
	}
	return value, nil
}

func decodeJSONValue(dec *json.Decoder, path string, depth int) (any, error) {
	if depth > maxJSONDepth {
		return nil, fmt.Errorf("%s: JSON nesting exceeds %d", path, maxJSONDepth)
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("%s: invalid JSON: %v", path, err)
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch delim {
	case '{':
		out := obj{}
		for dec.More() {
			keyToken, err := dec.Token()
			if err != nil {
				return nil, fmt.Errorf("%s: invalid object key: %v", path, err)
			}
			key, ok := keyToken.(string)
			if !ok {
				return nil, fmt.Errorf("%s: object key must be a string", path)
			}
			if _, duplicate := out[key]; duplicate {
				return nil, fmt.Errorf("%s.%s: duplicate JSON key", path, key)
			}
			value, err := decodeJSONValue(dec, path+"."+key, depth+1)
			if err != nil {
				return nil, err
			}
			out[key] = value
		}
		closing, err := dec.Token()
		if err != nil || closing != json.Delim('}') {
			return nil, fmt.Errorf("%s: unterminated object", path)
		}
		return out, nil
	case '[':
		out := make([]any, 0)
		index := 0
		for dec.More() {
			value, err := decodeJSONValue(dec, fmt.Sprintf("%s[%d]", path, index), depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, value)
			index++
		}
		closing, err := dec.Token()
		if err != nil || closing != json.Delim(']') {
			return nil, fmt.Errorf("%s: unterminated array", path)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%s: unexpected delimiter %q", path, delim)
	}
}

func asObject(v any, path string) (obj, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: expected object", path)
	}
	return m, nil
}

func asArray(v any, path string) ([]any, error) {
	a, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: expected array", path)
	}
	return a, nil
}

func allowKeys(o obj, path string, allowed ...string) error {
	set := make(map[string]struct{}, len(allowed))
	for _, key := range allowed {
		set[key] = struct{}{}
	}
	unknown := make([]string, 0)
	for key := range o {
		if _, ok := set[key]; !ok {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return fmt.Errorf("%s: unknown field(s): %s", path, strings.Join(unknown, ", "))
	}
	return nil
}

// field selects one key from an alias group and rejects ambiguous double spelling.
func field(o obj, path string, names ...string) (any, string, bool, error) {
	var value any
	var chosen string
	for _, name := range names {
		v, ok := o[name]
		if !ok {
			continue
		}
		if chosen != "" {
			if !reflect.DeepEqual(value, v) {
				return nil, "", false, fmt.Errorf("%s: conflicting alias fields %q and %q", path, chosen, name)
			}
			continue
		}
		chosen, value = name, v
	}
	return value, chosen, chosen != "", nil
}

func reqString(o obj, path string, names ...string) (string, error) {
	v, key, ok, err := field(o, path, names...)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("%s: missing required field %s", path, names[0])
	}
	if v == nil {
		return "", fmt.Errorf("%s.%s: must be a string", path, key)
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s.%s: must be a string", path, key)
	}
	return s, nil
}

func optString(o obj, path, def string, names ...string) (string, error) {
	v, key, ok, err := field(o, path, names...)
	if err != nil {
		return "", err
	}
	if !ok {
		return def, nil
	}
	if v == nil {
		return "", fmt.Errorf("%s.%s: must be a string", path, key)
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s.%s: must be a string", path, key)
	}
	return s, nil
}

func nullableString(o obj, path string, names ...string) (*string, bool, error) {
	v, key, ok, err := field(o, path, names...)
	if err != nil || !ok {
		return nil, ok, err
	}
	if v == nil {
		return nil, true, nil
	}
	s, ok := v.(string)
	if !ok {
		return nil, true, fmt.Errorf("%s.%s: must be a string or null", path, key)
	}
	return &s, true, nil
}

func getBool(o obj, path string, names ...string) (bool, bool, error) {
	v, key, ok, err := field(o, path, names...)
	if err != nil || !ok {
		return false, ok, err
	}
	if v == nil {
		return false, true, fmt.Errorf("%s.%s: must be a boolean", path, key)
	}
	b, ok := v.(bool)
	if !ok {
		return false, true, fmt.Errorf("%s.%s: must be a boolean", path, key)
	}
	return b, true, nil
}

func optBool(o obj, path string, names ...string) (bool, error) {
	b, _, err := getBool(o, path, names...)
	return b, err
}

func intValue(v any, path, key string) (int, error) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, fmt.Errorf("%s.%s: must be an integer", path, key)
	}
	i, err := strconv.ParseInt(string(n), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s.%s: must be an integer", path, key)
	}
	if int64(int(i)) != i {
		return 0, fmt.Errorf("%s.%s: integer out of range", path, key)
	}
	return int(i), nil
}

func int64Value(v any, path, key string) (int64, error) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, fmt.Errorf("%s.%s: must be an integer", path, key)
	}
	i, err := strconv.ParseInt(string(n), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s.%s: must be an integer", path, key)
	}
	return i, nil
}

func reqInt(o obj, path string, names ...string) (int, error) {
	v, key, ok, err := field(o, path, names...)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("%s: missing required field %s", path, names[0])
	}
	if v == nil {
		return 0, fmt.Errorf("%s.%s: must be an integer", path, key)
	}
	return intValue(v, path, key)
}

func optInt(o obj, path string, def int, names ...string) (int, error) {
	v, key, ok, err := field(o, path, names...)
	if err != nil || !ok {
		return def, err
	}
	if v == nil {
		return 0, fmt.Errorf("%s.%s: must be an integer", path, key)
	}
	return intValue(v, path, key)
}

func reqInt64(o obj, path string, names ...string) (int64, error) {
	v, key, ok, err := field(o, path, names...)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("%s: missing required field %s", path, names[0])
	}
	if v == nil {
		return 0, fmt.Errorf("%s.%s: must be an integer", path, key)
	}
	return int64Value(v, path, key)
}

func nullableInt(o obj, path string, names ...string) (*int, bool, error) {
	v, key, ok, err := field(o, path, names...)
	if err != nil || !ok {
		return nil, ok, err
	}
	if v == nil {
		return nil, true, nil
	}
	i, err := intValue(v, path, key)
	if err != nil {
		return nil, true, err
	}
	return &i, true, nil
}

func reqArray(o obj, path string, names ...string) ([]any, error) {
	v, key, ok, err := field(o, path, names...)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%s: missing required field %s", path, names[0])
	}
	if v == nil {
		return nil, fmt.Errorf("%s.%s: must be an array", path, key)
	}
	return asArray(v, path+"."+key)
}

func optArray(o obj, path string, names ...string) ([]any, error) {
	v, key, ok, err := field(o, path, names...)
	if err != nil || !ok {
		return []any{}, err
	}
	if v == nil {
		return nil, fmt.Errorf("%s.%s: must be an array", path, key)
	}
	return asArray(v, path+"."+key)
}

func hasControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func validID(s string) bool {
	return s != "" && len([]rune(s)) <= 128 && strings.TrimSpace(s) == s && !hasControl(s)
}

func requireID(raw, path string) (string, error) {
	if !validID(raw) {
		return "", fmt.Errorf("%s: invalid identifier", path)
	}
	return raw, nil
}

func normalizeDate(raw, path string) (string, error) {
	if len(raw) != 10 || raw[4] != '-' || raw[7] != '-' {
		return "", fmt.Errorf("%s: invalid date", path)
	}
	for i, r := range raw {
		if i == 4 || i == 7 {
			continue
		}
		if r < '0' || r > '9' {
			return "", fmt.Errorf("%s: invalid date", path)
		}
	}
	parsed, err := time.Parse(dateLayout, raw)
	if err != nil || parsed.Format(dateLayout) != raw || parsed.Year() < 1900 || parsed.Year() > 2099 {
		return "", fmt.Errorf("%s: invalid date", path)
	}
	return raw, nil
}

func normalizeClock(raw, path string) (string, error) {
	if !clockPattern.MatchString(raw) {
		return "", fmt.Errorf("%s: invalid local time", path)
	}
	return raw, nil
}

func normalizeTimestamp(raw, path string) (string, error) {
	if raw == "" || raw != strings.TrimSpace(raw) {
		return "", fmt.Errorf("%s: invalid timestamp", path)
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return "", fmt.Errorf("%s: invalid timestamp", path)
	}
	return parsed.UTC().Format(time.RFC3339Nano), nil
}

func validateTimezone(raw, path string) error {
	if raw == "" || raw != strings.TrimSpace(raw) || len(raw) > 64 || raw == "Local" || hasControl(raw) {
		return fmt.Errorf("%s: invalid IANA timezone", path)
	}
	if _, err := time.LoadLocation(raw); err != nil {
		return fmt.Errorf("%s: invalid IANA timezone", path)
	}
	return nil
}

type report struct {
	DryRun            bool           `json:"dryRun"`
	Mode              string         `json:"mode"`
	ConverterVersion  string         `json:"converterVersion"`
	DatabaseConnected bool           `json:"databaseConnected"`
	Imported          bool           `json:"imported"`
	Source            reportSource   `json:"source"`
	Counts            reportCounts   `json:"counts"`
	Target            outTarget      `json:"target"`
	Historical        outHistorical  `json:"historical"`
	Holds             []outHold      `json:"holds"`
	Manifest          reportManifest `json:"manifest"`
	Limits            []string       `json:"limits"`
}

type reportSource struct {
	SchemaVersion int    `json:"schemaVersion"`
	Version       string `json:"version"`
	Pin           string `json:"pin"`
	Environment   string `json:"environment"`
}

type reportCounts struct {
	Campaigns              int `json:"campaigns"`
	CastMembers            int `json:"castMembers"`
	Rules                  int `json:"rules"`
	Slots                  int `json:"slots"`
	Contents               int `json:"contents"`
	Absences               int `json:"absences"`
	DeliveryFacts          int `json:"deliveryFacts"`
	VerifiedDeliveryFacts  int `json:"verifiedDeliveryFacts"`
	SendingDeliveryFacts   int `json:"sendingDeliveryFacts"`
	UncertainDeliveryFacts int `json:"uncertainDeliveryFacts"`
	ProcessingFacts        int `json:"processingFacts"`
	NeverReplayedSends     int `json:"neverReplayedSends"`
	Holds                  int `json:"holds"`
}

type reportManifest struct {
	CanonicalDigest string       `json:"canonicalDigest"`
	RowCounts       reportCounts `json:"rowCounts"`
}

type outTarget struct {
	Campaigns   []outCampaign `json:"campaigns"`
	CastMembers []outCast     `json:"castMembers"`
	Rules       []outRule     `json:"rules"`
	Slots       []outSlot     `json:"slots"`
	Contents    []outContent  `json:"contents"`
	Absences    []outAbsence  `json:"absences"`
}

type outCampaign struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	ShortName   string      `json:"shortName"`
	System      string      `json:"system"`
	Description string      `json:"description"`
	Status      string      `json:"status"`
	StatusAt    string      `json:"statusAt"`
	StartNumber int         `json:"startNumber"`
	GMID        string      `json:"gmId"`
	Revision    int64       `json:"revision"`
	Settings    outSettings `json:"settings"`
}

type outSettings struct {
	Mode                string `json:"mode"`
	UpdateNextTitle     bool   `json:"updateNextTitle"`
	UpdateNextTeaser    bool   `json:"updateNextTeaser"`
	GenerateTeaser      *bool  `json:"generateTeaser,omitempty"`
	FoundryPosting      bool   `json:"foundryPosting"`
	PrepDelivery        bool   `json:"prepDelivery"`
	NotesDelivery       bool   `json:"notesDelivery"`
	TitlePrefix         string `json:"titlePrefix"`
	FixedTeaser         string `json:"fixedTeaser"`
	DocumentFolder      string `json:"documentFolder"`
	FoundryWorld        string `json:"foundryWorld"`
	GuildID             string `json:"guildId"`
	SchedulingChannelID string `json:"schedulingChannelId"`
	NotesChannelID      string `json:"notesChannelId"`
	RecordingChannelID  string `json:"recordingChannelId"`
}

type outCast struct {
	CampaignID  string         `json:"campaignId"`
	ID          string         `json:"id"`
	Character   string         `json:"character"`
	DiscordID   *string        `json:"discordId"`
	DiscordName *string        `json:"discordName"`
	RealName    *string        `json:"realName"`
	IsGM        bool           `json:"is_gm"`
	Companions  []outCompanion `json:"companions"`
	Retired     bool           `json:"retired"`
	RetiredAt   *string        `json:"retiredAt"`
}

type outCompanion struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

type outRule struct {
	CampaignID     string `json:"campaignId"`
	Effective      string `json:"effective"`
	FirstDate      string `json:"firstDate"`
	LocalTime      string `json:"localTime"`
	Timezone       string `json:"timezone"`
	HonorsDST      bool   `json:"honorsDst"`
	Duration       int    `json:"duration"`
	Pattern        string `json:"pattern"`
	MonthlyOrdinal int    `json:"monthlyOrdinal,omitempty"`
}

type outSlot struct {
	CampaignID              string  `json:"campaignId"`
	ID                      string  `json:"id"`
	Date                    string  `json:"date"`
	Start                   string  `json:"start"`
	Duration                int     `json:"duration"`
	Timezone                string  `json:"timezone"`
	Number                  *int    `json:"number"`
	Skipped                 bool    `json:"skipped"`
	Cancelled               bool    `json:"cancelled"`
	Extra                   bool    `json:"extra"`
	SessionZero             bool    `json:"sessionZero"`
	Locked                  bool    `json:"locked"`
	Manual                  bool    `json:"manual"`
	TimeOverride            *string `json:"timeOverride"`
	DurationOverrideMinutes *int    `json:"durationOverrideMinutes"`
}

type outContent struct {
	CampaignID   string  `json:"campaignId"`
	Number       int     `json:"number"`
	Title        *string `json:"title"`
	Teaser       *string `json:"teaser"`
	TitleManual  bool    `json:"titleManual"`
	TeaserManual bool    `json:"teaserManual"`
}

type outAbsence struct {
	CampaignID     string  `json:"campaignId"`
	SlotID         string  `json:"slotId"`
	CastMemberID   string  `json:"castMemberId"`
	Status         string  `json:"status"`
	SharedReason   *string `json:"sharedReason"`
	PrivateReason  *string `json:"privateReason"`
	ReasonAuthorID *string `json:"reasonAuthorId"`
	ReasonShared   bool    `json:"reasonShared"`
	Notes          *string `json:"notes"`
	UpdatedBy      *string `json:"updatedBy"`
	UpdatedAt      *string `json:"updatedAt"`
}

type outHold struct {
	Code       string `json:"code"`
	CampaignID string `json:"campaignId"`
}

type outHistorical struct {
	Delivery struct {
		Verified  []outDeliveryFact `json:"verified"`
		Sending   []outDeliveryFact `json:"sending"`
		Uncertain []outDeliveryFact `json:"uncertain"`
	} `json:"delivery"`
	Processing         []outProcessingFact    `json:"processing"`
	NeverReplayedSends []outNeverReplayedSend `json:"neverReplayedSends"`
}

type outDeliveryFact struct {
	Source         string  `json:"source"`
	ID             string  `json:"id"`
	CampaignID     string  `json:"campaignId"`
	SlotID         *string `json:"slotId"`
	Kind           string  `json:"kind"`
	State          string  `json:"state"`
	ChannelID      string  `json:"channelId"`
	MessageID      string  `json:"messageId"`
	IdempotencyKey string  `json:"idempotencyKey"`
	Digest         string  `json:"digest"`
	Edition        any     `json:"edition"`
	CreatedAt      *string `json:"createdAt"`
	UpdatedAt      *string `json:"updatedAt"`
	ConfirmedAt    *string `json:"confirmedAt"`
	PublishedAt    *string `json:"publishedAt"`
	Replay         bool    `json:"replay"`
}

type outNeverReplayedSend struct {
	ID             string  `json:"id"`
	CampaignID     string  `json:"campaignId"`
	SlotID         *string `json:"slotId"`
	Kind           string  `json:"kind"`
	Status         string  `json:"status"`
	Attempts       int     `json:"attempts"`
	IdempotencyKey string  `json:"idempotencyKey"`
	Payload        any     `json:"payload"`
	CreatedAt      *string `json:"createdAt"`
	UpdatedAt      *string `json:"updatedAt"`
	NextAttemptAt  *string `json:"nextAttemptAt"`
	SentAt         *string `json:"sentAt"`
	CompletedAt    *string `json:"completedAt"`
	Replay         bool    `json:"replay"`
	Reason         string  `json:"reason"`
}

type outProcessingFact struct {
	ID               *string  `json:"id"`
	CampaignID       string   `json:"campaignId"`
	SlotID           string   `json:"slotId"`
	Attempt          int      `json:"attempt"`
	Status           string   `json:"status"`
	Result           any      `json:"result"`
	Progress         any      `json:"progress"`
	Error            *string  `json:"error"`
	Errors           []string `json:"errors"`
	StartedAt        *string  `json:"startedAt"`
	CompletedAt      *string  `json:"completedAt"`
	UpdatedAt        *string  `json:"updatedAt"`
	LastProgressAt   *string  `json:"lastProgressAt"`
	RetryRequested   bool     `json:"retryRequested"`
	RetryRequests    any      `json:"retryRequests"`
	RetryRequestedAt *string  `json:"retryRequestedAt"`
	RetryRequestedBy *string  `json:"retryRequestedBy"`
	Restricted       bool     `json:"restricted"`
	NewRetryGrant    bool     `json:"newRetryGrant"`
}

func decodeSettings(v any, path string) (outSettings, error) {
	o, err := asObject(v, path)
	if err != nil {
		return outSettings{}, err
	}
	if err := allowKeys(o, path,
		"mode", "updateNextTitle", "updateNextTeaser", "generateTeaser", "foundryPosting",
		"prepDelivery", "notesDelivery", "titlePrefix", "fixedTeaser",
		"obsidianFolder", "documentFolder", "foundryWorld", "guildId",
		"schedulingChannelId", "notesChannelId", "recordingChannelId",
	); err != nil {
		return outSettings{}, err
	}
	var out outSettings
	out.Mode, err = optString(o, path, "off", "mode")
	if err != nil {
		return outSettings{}, err
	}
	if out.Mode != "off" && out.Mode != "full" && out.Mode != "recording-cleanup-only" {
		return outSettings{}, fmt.Errorf("%s.mode: unsupported mode", path)
	}
	if out.UpdateNextTitle, err = optBool(o, path, "updateNextTitle"); err != nil {
		return outSettings{}, err
	}
	if out.UpdateNextTeaser, err = optBool(o, path, "updateNextTeaser"); err != nil {
		return outSettings{}, err
	}
	if value, present := o["generateTeaser"]; present {
		enabled, ok := value.(bool)
		if !ok {
			return outSettings{}, fmt.Errorf("%s.generateTeaser: must be a boolean", path)
		}
		out.GenerateTeaser = &enabled
	}
	if out.FoundryPosting, err = optBool(o, path, "foundryPosting"); err != nil {
		return outSettings{}, err
	}
	if out.PrepDelivery, err = optBool(o, path, "prepDelivery"); err != nil {
		return outSettings{}, err
	}
	if out.NotesDelivery, err = optBool(o, path, "notesDelivery"); err != nil {
		return outSettings{}, err
	}
	out.TitlePrefix, err = optString(o, path, "", "titlePrefix")
	if err != nil {
		return outSettings{}, err
	}
	out.TitlePrefix = strings.TrimSpace(out.TitlePrefix)
	if len([]rune(out.TitlePrefix)) > 200 {
		return outSettings{}, fmt.Errorf("%s.titlePrefix: too long", path)
	}
	out.FixedTeaser, err = optString(o, path, "", "fixedTeaser")
	if err != nil {
		return outSettings{}, err
	}
	out.FixedTeaser = strings.TrimSpace(out.FixedTeaser)
	if len([]rune(out.FixedTeaser)) > 10000 {
		return outSettings{}, fmt.Errorf("%s.fixedTeaser: too long", path)
	}
	folderValue, folderKey, folderPresent, err := field(o, path, "documentFolder", "obsidianFolder")
	if err != nil {
		return outSettings{}, err
	}
	if folderPresent {
		if folderValue == nil {
			return outSettings{}, fmt.Errorf("%s.%s: must be a string", path, folderKey)
		}
		folder, ok := folderValue.(string)
		if !ok {
			return outSettings{}, fmt.Errorf("%s.%s: must be a string", path, folderKey)
		}
		out.DocumentFolder = folder
	}
	if out.DocumentFolder != "" {
		if len([]rune(out.DocumentFolder)) > 120 || out.DocumentFolder != strings.TrimSpace(out.DocumentFolder) ||
			strings.HasPrefix(out.DocumentFolder, ".") || strings.ContainsAny(out.DocumentFolder, "/\\") ||
			hasControl(out.DocumentFolder) {
			return outSettings{}, fmt.Errorf("%s.documentFolder: invalid relative folder", path)
		}
	}
	out.FoundryWorld, err = optString(o, path, "", "foundryWorld")
	if err != nil {
		return outSettings{}, err
	}
	out.FoundryWorld = strings.TrimSpace(out.FoundryWorld)
	if len([]rune(out.FoundryWorld)) > 200 || hasControl(out.FoundryWorld) {
		return outSettings{}, fmt.Errorf("%s.foundryWorld: invalid world", path)
	}
	if out.FoundryPosting && out.FoundryWorld == "" {
		return outSettings{}, fmt.Errorf("%s.foundryPosting: requires foundryWorld", path)
	}
	out.GuildID, err = optString(o, path, "", "guildId")
	if err != nil {
		return outSettings{}, err
	}
	out.SchedulingChannelID, err = optString(o, path, "", "schedulingChannelId")
	if err != nil {
		return outSettings{}, err
	}
	out.NotesChannelID, err = optString(o, path, "", "notesChannelId")
	if err != nil {
		return outSettings{}, err
	}
	out.RecordingChannelID, err = optString(o, path, "", "recordingChannelId")
	if err != nil {
		return outSettings{}, err
	}
	for key, value := range map[string]string{
		"guildId": out.GuildID, "schedulingChannelId": out.SchedulingChannelID,
		"notesChannelId": out.NotesChannelID, "recordingChannelId": out.RecordingChannelID,
	} {
		if value != "" && !validDiscordRoute(value) {
			return outSettings{}, fmt.Errorf("%s.%s: invalid Discord snowflake", path, key)
		}
	}
	return out, nil
}

func validDiscordRoute(value string) bool {
	if len(value) < 17 || len(value) > maxDiscordRouteLn {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

func decodeCampaign(v any, path string) (outCampaign, error) {
	o, err := asObject(v, path)
	if err != nil {
		return outCampaign{}, err
	}
	if err := allowKeys(o, path,
		"id", "name", "shortName", "system", "description", "status",
		"statusAt", "startNumber", "gmId", "revision", "settings",
	); err != nil {
		return outCampaign{}, err
	}
	var out outCampaign
	rawID, err := reqString(o, path, "id")
	if err != nil {
		return outCampaign{}, err
	}
	if out.ID, err = requireID(rawID, path+".id"); err != nil {
		return outCampaign{}, err
	}
	out.Name, err = optString(o, path, "", "name")
	if err != nil {
		return outCampaign{}, err
	}
	out.Name = strings.TrimSpace(out.Name)
	if out.Name == "" || len([]rune(out.Name)) > 200 {
		return outCampaign{}, fmt.Errorf("%s.name: invalid campaign name", path)
	}
	if out.ShortName, err = optString(o, path, "", "shortName"); err != nil {
		return outCampaign{}, err
	}
	out.ShortName = strings.TrimSpace(out.ShortName)
	if len([]rune(out.ShortName)) > 200 {
		return outCampaign{}, fmt.Errorf("%s.shortName: too long", path)
	}
	if out.System, err = optString(o, path, "", "system"); err != nil {
		return outCampaign{}, err
	}
	out.System = strings.TrimSpace(out.System)
	if len([]rune(out.System)) > 200 {
		return outCampaign{}, fmt.Errorf("%s.system: too long", path)
	}
	if out.Description, err = optString(o, path, "", "description"); err != nil {
		return outCampaign{}, err
	}
	out.Description = strings.TrimSpace(out.Description)
	if len([]rune(out.Description)) > 10000 {
		return outCampaign{}, fmt.Errorf("%s.description: too long", path)
	}
	out.Status, err = reqString(o, path, "status")
	if err != nil {
		return outCampaign{}, err
	}
	switch out.Status {
	case "setup", "active", "paused", "ended":
	default:
		return outCampaign{}, fmt.Errorf("%s.status: invalid status", path)
	}
	statusAt, err := reqString(o, path, "statusAt")
	if err != nil {
		return outCampaign{}, err
	}
	if out.StatusAt, err = normalizeTimestamp(statusAt, path+".statusAt"); err != nil {
		return outCampaign{}, err
	}
	if out.StartNumber, err = optInt(o, path, 1, "startNumber"); err != nil {
		return outCampaign{}, err
	}
	if out.StartNumber < 1 || out.StartNumber > 100000 {
		return outCampaign{}, fmt.Errorf("%s.startNumber: out of range", path)
	}
	rawGM, err := reqString(o, path, "gmId")
	if err != nil {
		return outCampaign{}, err
	}
	if out.GMID, err = requireID(rawGM, path+".gmId"); err != nil {
		return outCampaign{}, err
	}
	if revision, _, present, err := field(o, path, "revision"); err != nil {
		return outCampaign{}, err
	} else if present {
		if revision == nil {
			return outCampaign{}, fmt.Errorf("%s.revision: must be an integer", path)
		}
		if out.Revision, err = int64Value(revision, path, "revision"); err != nil {
			return outCampaign{}, err
		}
	} else {
		out.Revision = 1
	}
	if out.Revision < 1 {
		return outCampaign{}, fmt.Errorf("%s.revision: must be positive", path)
	}
	settingsValue, _, present, err := field(o, path, "settings")
	if err != nil {
		return outCampaign{}, err
	}
	if !present {
		return outCampaign{}, fmt.Errorf("%s: missing required field settings", path)
	}
	if out.Settings, err = decodeSettings(settingsValue, path+".settings"); err != nil {
		return outCampaign{}, err
	}
	return out, nil
}

func normalizeOptionalCastText(raw *string, path string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	value := strings.TrimSpace(*raw)
	if value == "" {
		return nil, nil
	}
	if len([]rune(value)) > 120 {
		return nil, fmt.Errorf("%s: too long", path)
	}
	return &value, nil
}

func decodeCast(v any, path string) (outCast, error) {
	o, err := asObject(v, path)
	if err != nil {
		return outCast{}, err
	}
	if err := allowKeys(o, path,
		"id", "campaignId", "character", "characterName", "discordId", "discordName", "realName",
		"is_gm", "isGm", "isGM", "companions", "retired", "retiredAt",
	); err != nil {
		return outCast{}, err
	}
	var out outCast
	rawID, err := reqString(o, path, "id")
	if err != nil {
		return outCast{}, err
	}
	if out.ID, err = requireID(rawID, path+".id"); err != nil {
		return outCast{}, err
	}
	rawCampaign, err := reqString(o, path, "campaignId")
	if err != nil {
		return outCast{}, err
	}
	if out.CampaignID, err = requireID(rawCampaign, path+".campaignId"); err != nil {
		return outCast{}, err
	}
	character, err := reqString(o, path, "character", "characterName")
	if err != nil {
		return outCast{}, err
	}
	out.Character = strings.TrimSpace(character)
	if out.Character == "" || len([]rune(out.Character)) > 120 {
		return outCast{}, fmt.Errorf("%s.character: invalid character name", path)
	}
	discordID, _, err := nullableString(o, path, "discordId")
	if err != nil {
		return outCast{}, err
	}
	if discordID != nil {
		value := strings.TrimSpace(*discordID)
		if value == "" {
			discordID = nil
		} else if len([]rune(value)) > 64 {
			return outCast{}, fmt.Errorf("%s.discordId: too long", path)
		} else {
			discordID = &value
		}
	}
	out.DiscordID = discordID
	discordName, _, err := nullableString(o, path, "discordName")
	if err != nil {
		return outCast{}, err
	}
	if out.DiscordName, err = normalizeOptionalCastText(discordName, path+".discordName"); err != nil {
		return outCast{}, err
	}
	realName, _, err := nullableString(o, path, "realName")
	if err != nil {
		return outCast{}, err
	}
	if out.RealName, err = normalizeOptionalCastText(realName, path+".realName"); err != nil {
		return outCast{}, err
	}
	if out.IsGM, err = optBool(o, path, "is_gm", "isGm", "isGM"); err != nil {
		return outCast{}, err
	}
	companions, err := optArray(o, path, "companions")
	if err != nil {
		return outCast{}, err
	}
	if len(companions) > 30 {
		return outCast{}, fmt.Errorf("%s.companions: too many entries", path)
	}
	out.Companions = make([]outCompanion, 0, len(companions))
	for i, item := range companions {
		itemPath := fmt.Sprintf("%s.companions[%d]", path, i)
		var companion outCompanion
		if text, ok := item.(string); ok {
			companion = outCompanion{Type: "Other", Name: strings.TrimSpace(text)}
		} else {
			o, err := asObject(item, itemPath)
			if err != nil {
				return outCast{}, fmt.Errorf("%s: must be a string or object", itemPath)
			}
			if err := allowKeys(o, itemPath, "type", "name"); err != nil {
				return outCast{}, err
			}
			if companion.Type, err = reqString(o, itemPath, "type"); err != nil {
				return outCast{}, err
			}
			if companion.Name, err = reqString(o, itemPath, "name"); err != nil {
				return outCast{}, err
			}
			companion.Type = strings.TrimSpace(companion.Type)
			companion.Name = strings.TrimSpace(companion.Name)
		}
		switch companion.Type {
		case "Familiar", "Animal Companion", "Eidolon", "Other":
		default:
			return outCast{}, fmt.Errorf("%s.type: invalid companion type", itemPath)
		}
		if companion.Name == "" || len([]rune(companion.Name)) > 120 {
			return outCast{}, fmt.Errorf("%s.name: invalid text", itemPath)
		}
		out.Companions = append(out.Companions, companion)
	}
	retiredFlag, retiredPresent, err := getBool(o, path, "retired")
	if err != nil {
		return outCast{}, err
	}
	retiredAt, retiredAtPresent, err := nullableString(o, path, "retiredAt")
	if err != nil {
		return outCast{}, err
	}
	if retiredAtPresent && retiredAt != nil {
		normalized, err := normalizeTimestamp(*retiredAt, path+".retiredAt")
		if err != nil {
			return outCast{}, err
		}
		retiredAt = &normalized
		if retiredPresent && !retiredFlag {
			return outCast{}, fmt.Errorf("%s.retired: conflicts with retiredAt", path)
		}
		out.Retired = true
	} else {
		if retiredPresent && retiredFlag {
			return outCast{}, fmt.Errorf("%s.retiredAt: required when retired is true", path)
		}
		out.Retired = false
		if retiredAtPresent && retiredAt == nil && retiredPresent && retiredFlag {
			return outCast{}, fmt.Errorf("%s.retiredAt: required when retired is true", path)
		}
	}
	out.RetiredAt = retiredAt
	return out, nil
}

func optionalID(o obj, path string, names ...string) (string, error) {
	v, key, ok, err := field(o, path, names...)
	if err != nil {
		return "", err
	}
	if !ok || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s.%s: must be a string or null", path, key)
	}
	if !validID(s) {
		return "", fmt.Errorf("%s.%s: invalid identifier", path, key)
	}
	return s, nil
}

func decodeRule(v any, path string) (outRule, string, error) {
	o, err := asObject(v, path)
	if err != nil {
		return outRule{}, "", err
	}
	if err := allowKeys(o, path,
		"id", "campaignId", "effectiveDate", "effective", "firstDate",
		"localTime", "timezone", "honorsDst", "durationMinutes", "duration",
		"pattern", "ordinal", "monthlyOrdinal",
	); err != nil {
		return outRule{}, "", err
	}
	var out outRule
	sourceID, err := optionalID(o, path, "id")
	if err != nil {
		return outRule{}, "", err
	}
	rawCampaign, err := reqString(o, path, "campaignId")
	if err != nil {
		return outRule{}, "", err
	}
	if out.CampaignID, err = requireID(rawCampaign, path+".campaignId"); err != nil {
		return outRule{}, "", err
	}
	rawEffective, err := reqString(o, path, "effectiveDate", "effective")
	if err != nil {
		return outRule{}, "", err
	}
	if out.Effective, err = normalizeDate(rawEffective, path+".effectiveDate"); err != nil {
		return outRule{}, "", err
	}
	rawFirst, err := reqString(o, path, "firstDate")
	if err != nil {
		return outRule{}, "", err
	}
	if out.FirstDate, err = normalizeDate(rawFirst, path+".firstDate"); err != nil {
		return outRule{}, "", err
	}
	rawLocalTime, err := reqString(o, path, "localTime")
	if err != nil {
		return outRule{}, "", err
	}
	if out.LocalTime, err = normalizeClock(rawLocalTime, path+".localTime"); err != nil {
		return outRule{}, "", err
	}
	if out.Timezone, err = reqString(o, path, "timezone"); err != nil {
		return outRule{}, "", err
	}
	if err := validateTimezone(out.Timezone, path+".timezone"); err != nil {
		return outRule{}, "", err
	}
	if out.HonorsDST, _, err = getBool(o, path, "honorsDst"); err != nil {
		return outRule{}, "", err
	} else if _, present := o["honorsDst"]; !present {
		out.HonorsDST = true
	}
	if out.Duration, err = reqInt(o, path, "durationMinutes", "duration"); err != nil {
		return outRule{}, "", err
	}
	if out.Duration < 1 || out.Duration > 1440 {
		return outRule{}, "", fmt.Errorf("%s.durationMinutes: out of range", path)
	}
	if out.Pattern, err = reqString(o, path, "pattern"); err != nil {
		return outRule{}, "", err
	}
	switch out.Pattern {
	case "weekly", "biweekly", "monthly", "manual":
	default:
		return outRule{}, "", fmt.Errorf("%s.pattern: invalid pattern", path)
	}
	ordinal, _, err := nullableInt(o, path, "ordinal", "monthlyOrdinal")
	if err != nil {
		return outRule{}, "", err
	}
	if out.Pattern == "monthly" {
		if ordinal == nil || (*ordinal != -1 && (*ordinal < 1 || *ordinal > 5)) {
			return outRule{}, "", fmt.Errorf("%s.ordinal: monthly pattern requires ordinal -1 or 1..5", path)
		}
		out.MonthlyOrdinal = *ordinal
	} else if ordinal != nil && *ordinal != 0 {
		return outRule{}, "", fmt.Errorf("%s.ordinal: must be empty for non-monthly pattern", path)
	}
	return out, sourceID, nil
}

func decodeSlot(v any, path string) (outSlot, any, bool, error) {
	o, err := asObject(v, path)
	if err != nil {
		return outSlot{}, nil, false, err
	}
	if err := allowKeys(o, path,
		"id", "campaignId", "date", "startAt", "start", "durationMinutes", "duration",
		"timezone", "number", "skipped", "cancelled", "extra", "oneOff",
		"sessionZero", "session_zero", "zero", "locked", "manual", "timeOverride",
		"durationOverrideMinutes", "durationOverride", "processing",
	); err != nil {
		return outSlot{}, nil, false, err
	}
	var out outSlot
	rawID, err := reqString(o, path, "id")
	if err != nil {
		return outSlot{}, nil, false, err
	}
	if out.ID, err = requireID(rawID, path+".id"); err != nil {
		return outSlot{}, nil, false, err
	}
	rawCampaign, err := reqString(o, path, "campaignId")
	if err != nil {
		return outSlot{}, nil, false, err
	}
	if out.CampaignID, err = requireID(rawCampaign, path+".campaignId"); err != nil {
		return outSlot{}, nil, false, err
	}
	rawDate, err := reqString(o, path, "date")
	if err != nil {
		return outSlot{}, nil, false, err
	}
	if out.Date, err = normalizeDate(rawDate, path+".date"); err != nil {
		return outSlot{}, nil, false, err
	}
	rawStart, err := reqString(o, path, "startAt", "start")
	if err != nil {
		return outSlot{}, nil, false, err
	}
	if out.Start, err = normalizeTimestamp(rawStart, path+".startAt"); err != nil {
		return outSlot{}, nil, false, err
	}
	if out.Duration, err = reqInt(o, path, "durationMinutes", "duration"); err != nil {
		return outSlot{}, nil, false, err
	}
	if out.Duration < 1 || out.Duration > 1440 {
		return outSlot{}, nil, false, fmt.Errorf("%s.durationMinutes: out of range", path)
	}
	if out.Timezone, err = reqString(o, path, "timezone"); err != nil {
		return outSlot{}, nil, false, err
	}
	if err := validateTimezone(out.Timezone, path+".timezone"); err != nil {
		return outSlot{}, nil, false, err
	}
	startTime, _ := time.Parse(time.RFC3339Nano, out.Start)
	loc, _ := time.LoadLocation(out.Timezone)
	if startTime.In(loc).Format(dateLayout) != out.Date {
		return outSlot{}, nil, false, fmt.Errorf("%s.date: does not match start in timezone", path)
	}
	number, _, err := nullableInt(o, path, "number")
	if err != nil {
		return outSlot{}, nil, false, err
	}
	if number != nil && (*number < 0 || *number > 100000) {
		return outSlot{}, nil, false, fmt.Errorf("%s.number: out of range", path)
	}
	out.Number = number
	if out.Skipped, err = optBool(o, path, "skipped"); err != nil {
		return outSlot{}, nil, false, err
	}
	if out.Cancelled, err = optBool(o, path, "cancelled"); err != nil {
		return outSlot{}, nil, false, err
	}
	if out.Extra, err = optBool(o, path, "extra", "oneOff"); err != nil {
		return outSlot{}, nil, false, err
	}
	if out.SessionZero, err = optBool(o, path, "sessionZero", "session_zero", "zero"); err != nil {
		return outSlot{}, nil, false, err
	}
	if out.Locked, err = optBool(o, path, "locked"); err != nil {
		return outSlot{}, nil, false, err
	}
	if out.Manual, err = optBool(o, path, "manual"); err != nil {
		return outSlot{}, nil, false, err
	}
	timeOverride, _, err := nullableString(o, path, "timeOverride")
	if err != nil {
		return outSlot{}, nil, false, err
	}
	if timeOverride != nil {
		value := strings.TrimSpace(*timeOverride)
		if value == "" {
			timeOverride = nil
		} else {
			if _, err := normalizeClock(value, path+".timeOverride"); err != nil {
				return outSlot{}, nil, false, err
			}
			if value != startTime.In(loc).Format("15:04") {
				return outSlot{}, nil, false, fmt.Errorf("%s.timeOverride: does not match start", path)
			}
			timeOverride = &value
		}
	}
	out.TimeOverride = timeOverride
	durationOverride, _, err := nullableInt(o, path, "durationOverrideMinutes", "durationOverride")
	if err != nil {
		return outSlot{}, nil, false, err
	}
	if durationOverride != nil {
		if *durationOverride < 1 || *durationOverride > 1440 || *durationOverride != out.Duration {
			return outSlot{}, nil, false, fmt.Errorf("%s.durationOverrideMinutes: invalid or conflicts with duration", path)
		}
	}
	out.DurationOverrideMinutes = durationOverride
	processing, _, hasProcessing, err := field(o, path, "processing")
	if err != nil {
		return outSlot{}, nil, false, err
	}
	if !hasProcessing {
		return out, nil, false, nil
	}
	return out, processing, true, nil
}

func decodeContent(v any, path string) (outContent, string, error) {
	o, err := asObject(v, path)
	if err != nil {
		return outContent{}, "", err
	}
	if err := allowKeys(o, path,
		"id", "campaignId", "number", "title", "teaser", "titleManual", "teaserManual",
	); err != nil {
		return outContent{}, "", err
	}
	var out outContent
	sourceID, err := optionalID(o, path, "id")
	if err != nil {
		return outContent{}, "", err
	}
	rawCampaign, err := reqString(o, path, "campaignId")
	if err != nil {
		return outContent{}, "", err
	}
	if out.CampaignID, err = requireID(rawCampaign, path+".campaignId"); err != nil {
		return outContent{}, "", err
	}
	if out.Number, err = reqInt(o, path, "number"); err != nil {
		return outContent{}, "", err
	}
	if out.Number < 0 || out.Number > 100000 {
		return outContent{}, "", fmt.Errorf("%s.number: out of range", path)
	}
	title, _, err := nullableString(o, path, "title")
	if err != nil {
		return outContent{}, "", err
	}
	if title != nil {
		value := strings.TrimSpace(*title)
		if value == "" {
			title = nil
		} else if len([]rune(value)) > 200 {
			return outContent{}, "", fmt.Errorf("%s.title: too long", path)
		} else {
			title = &value
		}
	}
	out.Title = title
	teaser, _, err := nullableString(o, path, "teaser")
	if err != nil {
		return outContent{}, "", err
	}
	if teaser != nil {
		value := strings.TrimSpace(*teaser)
		if value == "" {
			teaser = nil
		} else if len([]rune(value)) > 10000 {
			return outContent{}, "", fmt.Errorf("%s.teaser: too long", path)
		} else {
			teaser = &value
		}
	}
	out.Teaser = teaser
	if out.TitleManual, err = optBool(o, path, "titleManual"); err != nil {
		return outContent{}, "", err
	}
	if out.TeaserManual, err = optBool(o, path, "teaserManual"); err != nil {
		return outContent{}, "", err
	}
	return out, sourceID, nil
}

func normalizeOptionalText(raw *string, max int, path string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	value := strings.TrimSpace(*raw)
	if value == "" {
		return nil, nil
	}
	if len([]rune(value)) > max {
		return nil, fmt.Errorf("%s: invalid text", path)
	}
	return &value, nil
}

func decodeAbsence(v any, path string) (outAbsence, string, error) {
	o, err := asObject(v, path)
	if err != nil {
		return outAbsence{}, "", err
	}
	if err := allowKeys(o, path,
		"id", "campaignId", "slotId", "castMemberId", "memberId", "castId",
		"status", "in", "out",
		"attending", "present", "reason", "shared", "share", "shareReason", "reasonShared",
		"private", "reasonPrivate", "sharedReason", "privateReason", "notes",
		"gmNotes", "privateNotes", "reasonAuthorId", "updatedBy", "updatedAt",
	); err != nil {
		return outAbsence{}, "", err
	}
	var out outAbsence
	sourceID, err := optionalID(o, path, "id")
	if err != nil {
		return outAbsence{}, "", err
	}
	rawCampaign, err := reqString(o, path, "campaignId")
	if err != nil {
		return outAbsence{}, "", err
	}
	if out.CampaignID, err = requireID(rawCampaign, path+".campaignId"); err != nil {
		return outAbsence{}, "", err
	}
	rawSlot, err := reqString(o, path, "slotId")
	if err != nil {
		return outAbsence{}, "", err
	}
	if out.SlotID, err = requireID(rawSlot, path+".slotId"); err != nil {
		return outAbsence{}, "", err
	}
	rawCast, err := reqString(o, path, "castMemberId", "memberId", "castId")
	if err != nil {
		return outAbsence{}, "", err
	}
	if out.CastMemberID, err = requireID(rawCast, path+".castMemberId"); err != nil {
		return outAbsence{}, "", err
	}
	var statuses []string
	if statusValue, _, present, err := field(o, path, "status"); err != nil {
		return outAbsence{}, "", err
	} else if present {
		if statusValue == nil {
			return outAbsence{}, "", fmt.Errorf("%s.status: must be a string", path)
		}
		raw, ok := statusValue.(string)
		if !ok {
			return outAbsence{}, "", fmt.Errorf("%s.status: must be a string", path)
		}
		statuses = append(statuses, strings.ToLower(strings.TrimSpace(raw)))
	}
	addBoolStatus := func(names []string, trueMeansIn bool) error {
		v, _, present, err := field(o, path, names...)
		if err != nil || !present {
			return err
		}
		b, ok := v.(bool)
		if !ok {
			return fmt.Errorf("%s.%s: must be a boolean", path, names[0])
		}
		value := "out"
		if b == trueMeansIn {
			value = "in"
		}
		statuses = append(statuses, value)
		return nil
	}
	if err := addBoolStatus([]string{"in"}, true); err != nil {
		return outAbsence{}, "", err
	}
	if err := addBoolStatus([]string{"out"}, false); err != nil {
		return outAbsence{}, "", err
	}
	if err := addBoolStatus([]string{"attending"}, true); err != nil {
		return outAbsence{}, "", err
	}
	if err := addBoolStatus([]string{"present"}, true); err != nil {
		return outAbsence{}, "", err
	}
	out.Status = "out"
	if len(statuses) > 0 {
		for _, value := range statuses[1:] {
			if value != statuses[0] {
				return outAbsence{}, "", fmt.Errorf("%s.status: conflicting attendance status", path)
			}
		}
		if statuses[0] != "in" && statuses[0] != "out" {
			return outAbsence{}, "", fmt.Errorf("%s.status: invalid attendance status", path)
		}
		out.Status = statuses[0]
	}
	sharedValues := make([]bool, 0, 4)
	addShared := func(names []string, invert bool) error {
		v, _, present, err := field(o, path, names...)
		if err != nil || !present {
			return err
		}
		b, ok := v.(bool)
		if !ok {
			return fmt.Errorf("%s.%s: must be a boolean", path, names[0])
		}
		if invert {
			b = !b
		}
		sharedValues = append(sharedValues, b)
		return nil
	}
	if err := addShared([]string{"shared"}, false); err != nil {
		return outAbsence{}, "", err
	}
	if err := addShared([]string{"share"}, false); err != nil {
		return outAbsence{}, "", err
	}
	if err := addShared([]string{"shareReason"}, false); err != nil {
		return outAbsence{}, "", err
	}
	if err := addShared([]string{"reasonShared"}, false); err != nil {
		return outAbsence{}, "", err
	}
	if err := addShared([]string{"private"}, true); err != nil {
		return outAbsence{}, "", err
	}
	if err := addShared([]string{"reasonPrivate"}, true); err != nil {
		return outAbsence{}, "", err
	}
	reasonSharedSet := len(sharedValues) > 0
	reasonShared := false
	if reasonSharedSet {
		reasonShared = sharedValues[0]
		for _, value := range sharedValues[1:] {
			if value != reasonShared {
				return outAbsence{}, "", fmt.Errorf("%s.shared: conflicting visibility flags", path)
			}
		}
	}
	reasonRaw, _, err := nullableString(o, path, "reason")
	if err != nil {
		return outAbsence{}, "", err
	}
	genericReason, err := normalizeOptionalText(reasonRaw, 2000, path+".reason")
	if err != nil {
		return outAbsence{}, "", err
	}
	sharedRaw, _, err := nullableString(o, path, "sharedReason")
	if err != nil {
		return outAbsence{}, "", err
	}
	sharedReason, err := normalizeOptionalText(sharedRaw, 2000, path+".sharedReason")
	if err != nil {
		return outAbsence{}, "", err
	}
	privateRaw, _, err := nullableString(o, path, "privateReason")
	if err != nil {
		return outAbsence{}, "", err
	}
	privateReason, err := normalizeOptionalText(privateRaw, 2000, path+".privateReason")
	if err != nil {
		return outAbsence{}, "", err
	}
	if sharedReason != nil && privateReason != nil {
		return outAbsence{}, "", fmt.Errorf("%s: reason cannot be both shared and private", path)
	}
	sameReason := func(a, b *string) bool {
		return a == nil || b == nil || *a == *b
	}
	if reasonSharedSet {
		if reasonShared {
			if privateReason != nil {
				return outAbsence{}, "", fmt.Errorf("%s.shared: private reason cannot be marked shared", path)
			}
			if sharedReason == nil {
				sharedReason = genericReason
			} else if !sameReason(sharedReason, genericReason) {
				return outAbsence{}, "", fmt.Errorf("%s.sharedReason: conflicts with reason", path)
			}
		} else {
			if sharedReason != nil {
				return outAbsence{}, "", fmt.Errorf("%s.shared: shared reason cannot be marked private", path)
			}
			if privateReason == nil {
				privateReason = genericReason
			} else if !sameReason(privateReason, genericReason) {
				return outAbsence{}, "", fmt.Errorf("%s.privateReason: conflicts with reason", path)
			}
		}
	} else if sharedReason != nil {
		if !sameReason(sharedReason, genericReason) {
			return outAbsence{}, "", fmt.Errorf("%s.sharedReason: conflicts with reason", path)
		}
		reasonSharedSet = true
		reasonShared = true
	} else if privateReason != nil {
		if !sameReason(privateReason, genericReason) {
			return outAbsence{}, "", fmt.Errorf("%s.privateReason: conflicts with reason", path)
		}
	} else {
		privateReason = genericReason
	}
	out.SharedReason = sharedReason
	out.PrivateReason = privateReason
	if out.SharedReason != nil {
		out.ReasonShared = true
	} else if reasonSharedSet {
		out.ReasonShared = reasonShared
	}
	notes, _, err := nullableString(o, path, "notes", "gmNotes", "privateNotes")
	if err != nil {
		return outAbsence{}, "", err
	}
	if out.Notes, err = normalizeOptionalText(notes, 10000, path+".notes"); err != nil {
		return outAbsence{}, "", err
	}
	reasonAuthor, _, err := nullableString(o, path, "reasonAuthorId")
	if err != nil {
		return outAbsence{}, "", err
	}
	if reasonAuthor != nil {
		value := strings.TrimSpace(*reasonAuthor)
		if value == "" {
			reasonAuthor = nil
		} else if !validID(value) {
			return outAbsence{}, "", fmt.Errorf("%s.reasonAuthorId: invalid identifier", path)
		} else {
			reasonAuthor = &value
		}
	}
	out.ReasonAuthorID = reasonAuthor
	updatedBy, _, err := nullableString(o, path, "updatedBy")
	if err != nil {
		return outAbsence{}, "", err
	}
	if updatedBy != nil {
		value := strings.TrimSpace(*updatedBy)
		if value == "" {
			updatedBy = nil
		} else if !validID(value) {
			return outAbsence{}, "", fmt.Errorf("%s.updatedBy: invalid identifier", path)
		} else {
			updatedBy = &value
		}
	}
	out.UpdatedBy = updatedBy
	updatedAt, _, err := nullableString(o, path, "updatedAt")
	if err != nil {
		return outAbsence{}, "", err
	}
	if updatedAt != nil {
		value := strings.TrimSpace(*updatedAt)
		if value == "" {
			updatedAt = nil
		} else {
			normalized, err := normalizeTimestamp(value, path+".updatedAt")
			if err != nil {
				return outAbsence{}, "", err
			}
			updatedAt = &normalized
		}
	}
	out.UpdatedAt = updatedAt
	return out, sourceID, nil
}

func optionalTimestamp(o obj, path string, names ...string) (*string, error) {
	raw, _, err := nullableString(o, path, names...)
	if err != nil || raw == nil {
		return nil, err
	}
	value := strings.TrimSpace(*raw)
	if value == "" {
		return nil, nil
	}
	normalized, err := normalizeTimestamp(value, path+"."+names[0])
	if err != nil {
		return nil, err
	}
	return &normalized, nil
}

func decodeProcessingFact(v any, path, campaignID, slotID string, nested bool) (outProcessingFact, string, error) {
	o, err := asObject(v, path)
	if err != nil {
		return outProcessingFact{}, "", err
	}
	if err := allowKeys(o, path,
		"id", "campaignId", "slotId", "attempt", "status", "result", "progress",
		"lastProgress", "error", "errors", "startedAt", "completedAt", "updatedAt",
		"lastProgressAt", "retryRequested", "retryRequests", "retryRequestedAt",
		"retryRequestedBy",
	); err != nil {
		return outProcessingFact{}, "", err
	}
	var out outProcessingFact
	sourceID, err := optionalID(o, path, "id")
	if err != nil {
		return outProcessingFact{}, "", err
	}
	if nested {
		out.CampaignID = campaignID
		out.SlotID = slotID
		if raw, _, present, err := field(o, path, "campaignId"); err != nil {
			return outProcessingFact{}, "", err
		} else if present && raw != campaignID {
			return outProcessingFact{}, "", fmt.Errorf("%s.campaignId: must match parent slot", path)
		}
		if raw, _, present, err := field(o, path, "slotId"); err != nil {
			return outProcessingFact{}, "", err
		} else if present && raw != slotID {
			return outProcessingFact{}, "", fmt.Errorf("%s.slotId: must match parent slot", path)
		}
	} else {
		rawCampaign, err := reqString(o, path, "campaignId")
		if err != nil {
			return outProcessingFact{}, "", err
		}
		if out.CampaignID, err = requireID(rawCampaign, path+".campaignId"); err != nil {
			return outProcessingFact{}, "", err
		}
		rawSlot, err := reqString(o, path, "slotId")
		if err != nil {
			return outProcessingFact{}, "", err
		}
		if out.SlotID, err = requireID(rawSlot, path+".slotId"); err != nil {
			return outProcessingFact{}, "", err
		}
	}
	if out.Attempt, err = optInt(o, path, 0, "attempt"); err != nil {
		return outProcessingFact{}, "", err
	}
	if out.Attempt < 0 || out.Attempt > 100000 {
		return outProcessingFact{}, "", fmt.Errorf("%s.attempt: out of range", path)
	}
	if out.Status, err = optString(o, path, "", "status"); err != nil {
		return outProcessingFact{}, "", err
	}
	out.Status = strings.TrimSpace(out.Status)
	if len([]rune(out.Status)) > 100 {
		return outProcessingFact{}, "", fmt.Errorf("%s.status: too long", path)
	}
	if result, _, present, err := field(o, path, "result"); err != nil {
		return outProcessingFact{}, "", err
	} else if present {
		out.Result = result
	}
	progress, _, present, err := field(o, path, "progress", "lastProgress")
	if err != nil {
		return outProcessingFact{}, "", err
	}
	if present {
		out.Progress = progress
	}
	errorText, _, err := nullableString(o, path, "error")
	if err != nil {
		return outProcessingFact{}, "", err
	}
	if out.Error, err = normalizeOptionalText(errorText, 10000, path+".error"); err != nil {
		return outProcessingFact{}, "", err
	}
	errorsRaw, err := optArray(o, path, "errors")
	if err != nil {
		return outProcessingFact{}, "", err
	}
	out.Errors = make([]string, 0, len(errorsRaw))
	for i, item := range errorsRaw {
		text, ok := item.(string)
		if !ok || strings.TrimSpace(text) == "" || len([]rune(text)) > 2000 {
			return outProcessingFact{}, "", fmt.Errorf("%s.errors[%d]: invalid error text", path, i)
		}
		out.Errors = append(out.Errors, strings.TrimSpace(text))
	}
	if out.StartedAt, err = optionalTimestamp(o, path, "startedAt"); err != nil {
		return outProcessingFact{}, "", err
	}
	if out.CompletedAt, err = optionalTimestamp(o, path, "completedAt"); err != nil {
		return outProcessingFact{}, "", err
	}
	if out.UpdatedAt, err = optionalTimestamp(o, path, "updatedAt"); err != nil {
		return outProcessingFact{}, "", err
	}
	if out.LastProgressAt, err = optionalTimestamp(o, path, "lastProgressAt"); err != nil {
		return outProcessingFact{}, "", err
	}
	if out.RetryRequested, err = optBool(o, path, "retryRequested"); err != nil {
		return outProcessingFact{}, "", err
	}
	if retryRequests, _, present, err := field(o, path, "retryRequests"); err != nil {
		return outProcessingFact{}, "", err
	} else if present {
		if _, ok := retryRequests.([]any); !ok && retryRequests != nil {
			return outProcessingFact{}, "", fmt.Errorf("%s.retryRequests: must be an array or null", path)
		}
		out.RetryRequests = retryRequests
	}
	if out.RetryRequestedAt, err = optionalTimestamp(o, path, "retryRequestedAt"); err != nil {
		return outProcessingFact{}, "", err
	}
	retryBy, _, err := nullableString(o, path, "retryRequestedBy")
	if err != nil {
		return outProcessingFact{}, "", err
	}
	if retryBy != nil {
		value := strings.TrimSpace(*retryBy)
		if value == "" {
			retryBy = nil
		} else if !validID(value) {
			return outProcessingFact{}, "", fmt.Errorf("%s.retryRequestedBy: invalid identifier", path)
		} else {
			retryBy = &value
		}
	}
	out.RetryRequestedBy = retryBy
	if sourceID != "" {
		id := sourceID
		out.ID = &id
	}
	out.Restricted = true
	out.NewRetryGrant = false
	return out, sourceID, nil
}

func decodeDeliveryFact(v any, path, source string) (outDeliveryFact, error) {
	o, err := asObject(v, path)
	if err != nil {
		return outDeliveryFact{}, err
	}
	if err := allowKeys(o, path,
		"id", "receiptId", "publicationId", "campaignId", "slotId", "kind",
		"state", "status", "channelId", "messageId", "idempotencyKey", "dedupeKey",
		"digest", "payloadDigest", "edition", "createdAt", "updatedAt",
		"confirmedAt", "publishedAt",
	); err != nil {
		return outDeliveryFact{}, err
	}
	var out outDeliveryFact
	out.Source = source
	out.Replay = false
	var id string
	switch source {
	case "discordReceipt":
		id, err = reqString(o, path, "id", "receiptId")
	case "notesPublication":
		id, err = reqString(o, path, "id", "publicationId")
	default:
		return outDeliveryFact{}, fmt.Errorf("%s: unknown historical source", path)
	}
	if err != nil {
		return outDeliveryFact{}, err
	}
	if out.ID, err = requireID(id, path+".id"); err != nil {
		return outDeliveryFact{}, err
	}
	rawCampaign, err := reqString(o, path, "campaignId")
	if err != nil {
		return outDeliveryFact{}, err
	}
	if out.CampaignID, err = requireID(rawCampaign, path+".campaignId"); err != nil {
		return outDeliveryFact{}, err
	}
	slot, _, err := nullableString(o, path, "slotId")
	if err != nil {
		return outDeliveryFact{}, err
	}
	if slot != nil {
		value := strings.TrimSpace(*slot)
		if value == "" {
			return outDeliveryFact{}, fmt.Errorf("%s.slotId: invalid identifier", path)
		}
		if _, err := requireID(value, path+".slotId"); err != nil {
			return outDeliveryFact{}, err
		}
		out.SlotID = &value
	}
	if source == "notesPublication" && out.SlotID == nil {
		return outDeliveryFact{}, fmt.Errorf("%s.slotId: required for notes publication", path)
	}
	stateRaw, err := reqString(o, path, "state", "status")
	if err != nil {
		return outDeliveryFact{}, err
	}
	out.State = strings.ToLower(strings.TrimSpace(stateRaw))
	switch out.State {
	case "verified", "sending", "uncertain":
	default:
		return outDeliveryFact{}, fmt.Errorf("%s.state: must be verified, sending or uncertain", path)
	}
	if out.Kind, err = optString(o, path, "", "kind"); err != nil {
		return outDeliveryFact{}, err
	}
	out.Kind = strings.TrimSpace(out.Kind)
	if out.Kind == "" {
		if source == "notesPublication" {
			out.Kind = "notes"
		} else {
			out.Kind = "discord"
		}
	}
	if len([]rune(out.Kind)) > 100 {
		return outDeliveryFact{}, fmt.Errorf("%s.kind: too long", path)
	}
	optionalFactString := func(names ...string) (string, error) {
		value, _, err := nullableString(o, path, names...)
		if err != nil || value == nil {
			return "", err
		}
		trimmed := strings.TrimSpace(*value)
		if trimmed == "" || len([]rune(trimmed)) > 256 || hasControl(trimmed) {
			return "", fmt.Errorf("%s.%s: invalid text", path, names[0])
		}
		return trimmed, nil
	}
	if out.ChannelID, err = optionalFactString("channelId"); err != nil {
		return outDeliveryFact{}, err
	}
	if out.MessageID, err = optionalFactString("messageId"); err != nil {
		return outDeliveryFact{}, err
	}
	if out.IdempotencyKey, err = optionalFactString("idempotencyKey", "dedupeKey"); err != nil {
		return outDeliveryFact{}, err
	}
	if out.Digest, err = optionalFactString("digest", "payloadDigest"); err != nil {
		return outDeliveryFact{}, err
	}
	if edition, _, present, err := field(o, path, "edition"); err != nil {
		return outDeliveryFact{}, err
	} else if present {
		switch edition.(type) {
		case nil, string, json.Number:
			out.Edition = edition
		default:
			return outDeliveryFact{}, fmt.Errorf("%s.edition: must be a string, number or null", path)
		}
	}
	if out.CreatedAt, err = optionalTimestamp(o, path, "createdAt"); err != nil {
		return outDeliveryFact{}, err
	}
	if out.UpdatedAt, err = optionalTimestamp(o, path, "updatedAt"); err != nil {
		return outDeliveryFact{}, err
	}
	if out.ConfirmedAt, err = optionalTimestamp(o, path, "confirmedAt"); err != nil {
		return outDeliveryFact{}, err
	}
	if out.PublishedAt, err = optionalTimestamp(o, path, "publishedAt"); err != nil {
		return outDeliveryFact{}, err
	}
	return out, nil
}

func decodeNeverReplayedSend(v any, path string) (outNeverReplayedSend, error) {
	o, err := asObject(v, path)
	if err != nil {
		return outNeverReplayedSend{}, err
	}
	if err := allowKeys(o, path,
		"id", "campaignId", "slotId", "kind", "status", "attempts", "attempt",
		"idempotencyKey", "dedupeKey", "payload", "createdAt", "updatedAt",
		"nextAttemptAt", "sentAt", "completedAt",
	); err != nil {
		return outNeverReplayedSend{}, err
	}
	var out outNeverReplayedSend
	rawID, err := reqString(o, path, "id")
	if err != nil {
		return outNeverReplayedSend{}, err
	}
	if out.ID, err = requireID(rawID, path+".id"); err != nil {
		return outNeverReplayedSend{}, err
	}
	rawCampaign, err := reqString(o, path, "campaignId")
	if err != nil {
		return outNeverReplayedSend{}, err
	}
	if out.CampaignID, err = requireID(rawCampaign, path+".campaignId"); err != nil {
		return outNeverReplayedSend{}, err
	}
	slot, _, err := nullableString(o, path, "slotId")
	if err != nil {
		return outNeverReplayedSend{}, err
	}
	if slot != nil {
		value := strings.TrimSpace(*slot)
		if value == "" {
			return outNeverReplayedSend{}, fmt.Errorf("%s.slotId: invalid identifier", path)
		}
		if _, err := requireID(value, path+".slotId"); err != nil {
			return outNeverReplayedSend{}, err
		}
		out.SlotID = &value
	}
	if out.Kind, err = optString(o, path, "", "kind"); err != nil {
		return outNeverReplayedSend{}, err
	}
	out.Kind = strings.TrimSpace(out.Kind)
	if out.Kind == "" {
		out.Kind = "discord"
	}
	if len([]rune(out.Kind)) > 100 {
		return outNeverReplayedSend{}, fmt.Errorf("%s.kind: too long", path)
	}
	if out.Status, err = optString(o, path, "", "status"); err != nil {
		return outNeverReplayedSend{}, err
	}
	out.Status = strings.TrimSpace(out.Status)
	if len([]rune(out.Status)) > 100 {
		return outNeverReplayedSend{}, fmt.Errorf("%s.status: too long", path)
	}
	if out.Attempts, err = optInt(o, path, 0, "attempts", "attempt"); err != nil {
		return outNeverReplayedSend{}, err
	}
	if out.Attempts < 0 || out.Attempts > 100000 {
		return outNeverReplayedSend{}, fmt.Errorf("%s.attempts: out of range", path)
	}
	if key, _, err := nullableString(o, path, "idempotencyKey", "dedupeKey"); err != nil {
		return outNeverReplayedSend{}, err
	} else if key != nil {
		out.IdempotencyKey = strings.TrimSpace(*key)
		if out.IdempotencyKey == "" || len([]rune(out.IdempotencyKey)) > 256 || hasControl(out.IdempotencyKey) {
			return outNeverReplayedSend{}, fmt.Errorf("%s.idempotencyKey: invalid text", path)
		}
	}
	if payload, _, present, err := field(o, path, "payload"); err != nil {
		return outNeverReplayedSend{}, err
	} else if present {
		out.Payload = payload
	}
	if out.CreatedAt, err = optionalTimestamp(o, path, "createdAt"); err != nil {
		return outNeverReplayedSend{}, err
	}
	if out.UpdatedAt, err = optionalTimestamp(o, path, "updatedAt"); err != nil {
		return outNeverReplayedSend{}, err
	}
	if out.NextAttemptAt, err = optionalTimestamp(o, path, "nextAttemptAt"); err != nil {
		return outNeverReplayedSend{}, err
	}
	if out.SentAt, err = optionalTimestamp(o, path, "sentAt"); err != nil {
		return outNeverReplayedSend{}, err
	}
	if out.CompletedAt, err = optionalTimestamp(o, path, "completedAt"); err != nil {
		return outNeverReplayedSend{}, err
	}
	out.Replay = false
	out.Reason = "historical_send_not_replayed"
	return out, nil
}

func decodeMetadata(root obj, ledgerEnv string, mode importMode) (reportSource, error) {
	if err := allowKeys(root, "$",
		"schemaVersion", "source", "version", "sourcePin", "sourceVersion",
		"environment", "campaigns", "castMembers", "rules", "slots",
		"contents", "absences", "discordReceipts", "notesPublications",
		"discordJobs", "processingFacts", "processing",
	); err != nil {
		return reportSource{}, err
	}
	backup := mode == importModeBackup
	acceptedPin := expectedPin
	var sourceVersion, sourcePin string
	schema, err := reqInt(root, "$", "schemaVersion")
	if err != nil {
		return reportSource{}, err
	}
	if schema != expectedSchema {
		return reportSource{}, fmt.Errorf("$.schemaVersion: unsupported schema version %d", schema)
	}
	if backup {
		for _, name := range []string{"version", "sourcePin", "sourceVersion"} {
			if _, present := root[name]; present {
				return reportSource{}, fmt.Errorf("$.%s: flat source aliases are not accepted for backup", name)
			}
		}
	}
	checkFlat := func(names ...string) error {
		for _, name := range names {
			value, _, present, err := field(root, "$", name)
			if err != nil {
				return err
			}
			if !present {
				continue
			}
			text, ok := value.(string)
			if !ok || text != acceptedPin {
				return fmt.Errorf("$.%s: does not match pinned source version", name)
			}
		}
		return nil
	}
	if sourceValue, _, present, err := field(root, "$", "source"); err != nil {
		return reportSource{}, err
	} else if !present && backup {
		return reportSource{}, fmt.Errorf("$.source: required for backup")
	} else if present {
		source, err := asObject(sourceValue, "$.source")
		if err != nil {
			return reportSource{}, err
		}
		if backup {
			if err := allowKeys(source, "$.source", "name", "version", "pin", "schemaVersion"); err != nil {
				return reportSource{}, err
			}
			name, err := reqString(source, "$.source", "name")
			if err != nil {
				return reportSource{}, err
			}
			if name != "gm-scheduler" {
				return reportSource{}, fmt.Errorf("$.source.name: unexpected source")
			}
		} else if err := allowKeys(source, "$.source", "name", "version", "pin", "commit", "schemaVersion"); err != nil {
			return reportSource{}, err
		}
		if !backup {
			if name, _, err := nullableString(source, "$.source", "name"); err != nil {
				return reportSource{}, err
			} else if name != nil && *name != "gm-scheduler" {
				return reportSource{}, fmt.Errorf("$.source.name: unexpected source")
			}
		}
		version, err := reqString(source, "$.source", "version")
		if err != nil {
			return reportSource{}, err
		}
		var pin string
		if backup {
			pin, err = reqString(source, "$.source", "pin")
		} else {
			pin, err = reqString(source, "$.source", "pin", "commit")
		}
		if err != nil {
			return reportSource{}, err
		}
		if backup {
			if version != backupPin && version != expectedPin {
				return reportSource{}, fmt.Errorf("$.source.version: does not match pinned source revision")
			}
			if pin != version {
				return reportSource{}, fmt.Errorf("$.source.pin: does not match pinned source revision")
			}
		} else {
			if version != acceptedPin {
				return reportSource{}, fmt.Errorf("$.source.version: does not match pinned source revision")
			}
			if pin != acceptedPin {
				return reportSource{}, fmt.Errorf("$.source.pin: does not match pinned source revision")
			}
		}
		sourceVersion, sourcePin = version, pin
		if sv, _, present, err := field(source, "$.source", "schemaVersion"); err != nil {
			return reportSource{}, err
		} else if present {
			versionNumber, ok := sv.(json.Number)
			if !ok {
				return reportSource{}, fmt.Errorf("$.source.schemaVersion: must be an integer")
			}
			value, err := strconv.ParseInt(string(versionNumber), 10, 64)
			if err != nil || value != expectedSchema {
				return reportSource{}, fmt.Errorf("$.source.schemaVersion: unsupported schema version")
			}
		}
		if !backup {
			if err := checkFlat("version", "sourcePin", "sourceVersion"); err != nil {
				return reportSource{}, err
			}
		}
	} else {
		version, err := reqString(root, "$", "version")
		if err != nil {
			return reportSource{}, err
		}
		pin, err := reqString(root, "$", "sourcePin", "sourceVersion")
		if err != nil {
			return reportSource{}, err
		}
		if version != acceptedPin {
			return reportSource{}, fmt.Errorf("$.version: does not match pinned source revision")
		}
		if pin != acceptedPin {
			return reportSource{}, fmt.Errorf("$.sourcePin: does not match pinned source revision")
		}
		sourceVersion, sourcePin = version, pin
	}
	environment, err := reqString(root, "$", "environment")
	if err != nil {
		return reportSource{}, err
	}
	if !environmentPattern.MatchString(environment) {
		return reportSource{}, fmt.Errorf("$.environment: must match synthetic-<lowercase>")
	}
	if ledgerEnv == "" || !environmentPattern.MatchString(ledgerEnv) {
		return reportSource{}, fmt.Errorf("LEDGER_ENV: must be synthetic-<lowercase>")
	}
	if ledgerEnv != environment {
		return reportSource{}, fmt.Errorf("environment: export and LEDGER_ENV do not match synthetic environment")
	}
	return reportSource{
		SchemaVersion: expectedSchema,
		Version:       sourceVersion,
		Pin:           sourcePin,
		Environment:   environment,
	}, nil
}

func validateCampaignBindings(campaigns []outCampaign) error {
	folders := make(map[string]string)
	scheduling := make(map[string]string)
	recording := make(map[string]string)
	worlds := make(map[string]string)
	notes := make(map[string]string)
	for _, c := range campaigns {
		if c.Settings.DocumentFolder != "" {
			key := strings.ToLower(c.Settings.DocumentFolder)
			if other, exists := folders[key]; exists && other != c.ID {
				return fmt.Errorf("campaign %q: folder binding collides with campaign %q", c.ID, other)
			}
			folders[key] = c.ID
		}
		if c.Status != "active" {
			continue
		}
		checkActive := func(table map[string]string, value, fieldName string) error {
			if value == "" {
				return nil
			}
			if other, exists := table[value]; exists && other != c.ID {
				return fmt.Errorf("campaign %q: route collision on %s with campaign %q", c.ID, fieldName, other)
			}
			table[value] = c.ID
			return nil
		}
		if err := checkActive(scheduling, c.Settings.SchedulingChannelID, "schedulingChannelId"); err != nil {
			return err
		}
		if err := checkActive(recording, c.Settings.RecordingChannelID, "recordingChannelId"); err != nil {
			return err
		}
		if err := checkActive(worlds, strings.ToLower(c.Settings.FoundryWorld), "foundryWorld"); err != nil {
			return err
		}
		if c.Settings.NotesDelivery {
			if err := checkActive(notes, c.Settings.NotesChannelID, "notesChannelId"); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateCastBindings(campaigns []outCampaign, casts []outCast) error {
	type castState struct {
		activeChars   map[string]string
		activeDiscord map[string]string
		activeNames   map[string]string
		activeGM      []outCast
	}
	byCampaign := make(map[string]*castState, len(campaigns))
	for _, c := range campaigns {
		byCampaign[c.ID] = &castState{
			activeChars:   make(map[string]string),
			activeDiscord: make(map[string]string),
			activeNames:   make(map[string]string),
		}
	}
	for _, member := range casts {
		state := byCampaign[member.CampaignID]
		if state == nil {
			return fmt.Errorf("cast %q: unknown campaign %q", member.ID, member.CampaignID)
		}
		if member.Retired {
			continue
		}
		charKey := strings.ToLower(member.Character)
		if other, exists := state.activeChars[charKey]; exists {
			return fmt.Errorf("cast %q: duplicate active character with %q", member.ID, other)
		}
		state.activeChars[charKey] = member.ID
		if member.DiscordID != nil {
			key := strings.ToLower(*member.DiscordID)
			if other, exists := state.activeDiscord[key]; exists {
				return fmt.Errorf("cast %q: duplicate active Discord identity with %q", member.ID, other)
			}
			state.activeDiscord[key] = member.ID
		}
		if member.DiscordName != nil {
			key := strings.ToLower(*member.DiscordName)
			if other, exists := state.activeNames[key]; exists {
				return fmt.Errorf("cast %q: duplicate active Discord name with %q", member.ID, other)
			}
			state.activeNames[key] = member.ID
		}
		if member.IsGM {
			state.activeGM = append(state.activeGM, member)
		}
	}
	for _, c := range campaigns {
		state := byCampaign[c.ID]
		if len(state.activeGM) != 1 {
			return fmt.Errorf("campaign %q: exactly one active GM cast seat is required", c.ID)
		}
		gm := state.activeGM[0]
		if gm.DiscordID == nil || !strings.EqualFold(*gm.DiscordID, c.GMID) {
			return fmt.Errorf("campaign %q: GM cast seat must link discordId %q", c.ID, c.GMID)
		}
	}
	return nil
}

func normalizeExport(data []byte, ledgerEnv string) (*report, error) {
	return normalizeExportMode(data, ledgerEnv, importModeSynthetic)
}

func normalizeExportMode(data []byte, ledgerEnv string, mode importMode) (*report, error) {
	switch mode {
	case importModeSynthetic, importModeBackup:
	default:
		return nil, errors.New("unsupported import mode")
	}
	value, err := parseStrictJSON(data)
	if err != nil {
		return nil, err
	}
	root, err := asObject(value, "$")
	if err != nil {
		return nil, err
	}
	source, err := decodeMetadata(root, ledgerEnv, mode)
	if err != nil {
		return nil, err
	}
	campaigns, campaignByID, err := buildCampaigns(root)
	if err != nil {
		return nil, err
	}
	casts, castByKey, err := buildCasts(root, campaignByID)
	if err != nil {
		return nil, err
	}
	if err := validateCastBindings(campaigns, casts); err != nil {
		return nil, err
	}
	rules, err := buildRules(root, campaignByID)
	if err != nil {
		return nil, err
	}
	slots, slotCampaignByID, processing, err := buildSlots(root, campaignByID)
	if err != nil {
		return nil, err
	}
	contents, err := buildContents(root, campaignByID)
	if err != nil {
		return nil, err
	}
	absences, err := buildAbsences(root, campaignByID, slotCampaignByID, castByKey)
	if err != nil {
		return nil, err
	}
	historical, err := buildHistorical(root, campaignByID, slotCampaignByID)
	if err != nil {
		return nil, err
	}
	historical.Processing = processing
	for i := range historical.Processing {
		fact := historical.Processing[i]
		if fact.Attempt > 0 {
			for j := range slots {
				if slots[j].ID == fact.SlotID && slots[j].CampaignID == fact.CampaignID {
					slots[j].Locked = true
				}
			}
		}
	}
	sort.Slice(historical.Processing, func(i, j int) bool {
		a, b := historical.Processing[i], historical.Processing[j]
		if a.CampaignID != b.CampaignID {
			return a.CampaignID < b.CampaignID
		}
		if a.SlotID != b.SlotID {
			return a.SlotID < b.SlotID
		}
		return a.Attempt < b.Attempt
	})
	if err := validateSlotNumbers(campaigns, slots); err != nil {
		return nil, err
	}
	holds := make([]outHold, 0)
	for _, c := range campaigns {
		if c.Settings.PrepDelivery {
			holds = append(holds, outHold{Code: "prepDelivery_unsupported", CampaignID: c.ID})
		}
		if c.Settings.Mode == "recording-cleanup-only" {
			holds = append(holds, outHold{Code: "recording_cleanup_only_disabled", CampaignID: c.ID})
		}
	}
	sort.Slice(holds, func(i, j int) bool {
		if holds[i].CampaignID != holds[j].CampaignID {
			return holds[i].CampaignID < holds[j].CampaignID
		}
		return holds[i].Code < holds[j].Code
	})
	target := outTarget{
		Campaigns:   campaigns,
		CastMembers: casts,
		Rules:       rules,
		Slots:       slots,
		Contents:    contents,
		Absences:    absences,
	}
	counts := reportCounts{
		Campaigns:              len(campaigns),
		CastMembers:            len(casts),
		Rules:                  len(rules),
		Slots:                  len(slots),
		Contents:               len(contents),
		Absences:               len(absences),
		VerifiedDeliveryFacts:  len(historical.Delivery.Verified),
		SendingDeliveryFacts:   len(historical.Delivery.Sending),
		UncertainDeliveryFacts: len(historical.Delivery.Uncertain),
		ProcessingFacts:        len(historical.Processing),
		NeverReplayedSends:     len(historical.NeverReplayedSends),
		Holds:                  len(holds),
	}
	counts.DeliveryFacts = counts.VerifiedDeliveryFacts + counts.SendingDeliveryFacts + counts.UncertainDeliveryFacts
	digestInput := struct {
		Target     outTarget     `json:"target"`
		Historical outHistorical `json:"historical"`
		Holds      []outHold     `json:"holds"`
		Source     *reportSource `json:"source,omitempty"`
	}{Target: target, Historical: historical, Holds: holds}
	if mode == importModeBackup {
		digestInput.Source = &source
	}
	canonical, err := json.Marshal(digestInput)
	if err != nil {
		return nil, fmt.Errorf("manifest: %v", err)
	}
	sum := sha256.Sum256(canonical)
	reportMode := "dry-run"
	if mode == importModeBackup {
		reportMode = "backup-dry-run"
	}
	return &report{
		DryRun:            true,
		Mode:              reportMode,
		ConverterVersion:  converterVersion,
		DatabaseConnected: false,
		Imported:          false,
		Source:            source,
		Counts:            counts,
		Target:            target,
		Historical:        historical,
		Holds:             holds,
		Manifest: reportManifest{
			CanonicalDigest: hex.EncodeToString(sum[:]),
			RowCounts:       counts,
		},
		Limits: append([]string(nil), contractLimits...),
	}, nil
}

func buildCampaigns(root obj) ([]outCampaign, map[string]outCampaign, error) {
	items, err := reqArray(root, "$", "campaigns")
	if err != nil {
		return nil, nil, err
	}
	campaigns := make([]outCampaign, 0, len(items))
	byID := make(map[string]outCampaign, len(items))
	for i, item := range items {
		path := fmt.Sprintf("$.campaigns[%d]", i)
		campaign, err := decodeCampaign(item, path)
		if err != nil {
			return nil, nil, err
		}
		if _, duplicate := byID[campaign.ID]; duplicate {
			return nil, nil, fmt.Errorf("%s.id: duplicate campaign id %q", path, campaign.ID)
		}
		campaigns = append(campaigns, campaign)
		byID[campaign.ID] = campaign
	}
	sort.Slice(campaigns, func(i, j int) bool { return campaigns[i].ID < campaigns[j].ID })
	if err := validateCampaignBindings(campaigns); err != nil {
		return nil, nil, err
	}
	return campaigns, byID, nil
}

func buildCasts(root obj, campaigns map[string]outCampaign) ([]outCast, map[string]outCast, error) {
	items, err := reqArray(root, "$", "castMembers")
	if err != nil {
		return nil, nil, err
	}
	casts := make([]outCast, 0, len(items))
	byKey := make(map[string]outCast, len(items))
	for i, item := range items {
		path := fmt.Sprintf("$.castMembers[%d]", i)
		member, err := decodeCast(item, path)
		if err != nil {
			return nil, nil, err
		}
		if _, ok := campaigns[member.CampaignID]; !ok {
			return nil, nil, fmt.Errorf("%s.campaignId: orphan cast member references unknown campaign %q", path, member.CampaignID)
		}
		key := member.CampaignID + "\x00" + member.ID
		if _, duplicate := byKey[key]; duplicate {
			return nil, nil, fmt.Errorf("%s.id: duplicate cast id %q in campaign", path, member.ID)
		}
		casts = append(casts, member)
		byKey[key] = member
	}
	sort.Slice(casts, func(i, j int) bool {
		if casts[i].CampaignID != casts[j].CampaignID {
			return casts[i].CampaignID < casts[j].CampaignID
		}
		return casts[i].ID < casts[j].ID
	})
	return casts, byKey, nil
}

func buildRules(root obj, campaigns map[string]outCampaign) ([]outRule, error) {
	items, err := reqArray(root, "$", "rules")
	if err != nil {
		return nil, err
	}
	rules := make([]outRule, 0, len(items))
	effectiveSeen := make(map[string]bool, len(items))
	sourceIDs := make(map[string]bool)
	for i, item := range items {
		path := fmt.Sprintf("$.rules[%d]", i)
		rule, sourceID, err := decodeRule(item, path)
		if err != nil {
			return nil, err
		}
		if _, ok := campaigns[rule.CampaignID]; !ok {
			return nil, fmt.Errorf("%s.campaignId: orphan rule references unknown campaign %q", path, rule.CampaignID)
		}
		if sourceID != "" {
			if sourceIDs[sourceID] {
				return nil, fmt.Errorf("%s.id: duplicate rule id %q", path, sourceID)
			}
			sourceIDs[sourceID] = true
		}
		key := rule.CampaignID + "\x00" + rule.Effective
		if effectiveSeen[key] {
			return nil, fmt.Errorf("%s.effectiveDate: duplicate rule effective date for campaign", path)
		}
		effectiveSeen[key] = true
		rules = append(rules, rule)
	}
	sort.Slice(rules, func(i, j int) bool {
		if rules[i].CampaignID != rules[j].CampaignID {
			return rules[i].CampaignID < rules[j].CampaignID
		}
		return rules[i].Effective < rules[j].Effective
	})
	return rules, nil
}

func buildSlots(root obj, campaigns map[string]outCampaign) ([]outSlot, map[string]string, []outProcessingFact, error) {
	items, err := reqArray(root, "$", "slots")
	if err != nil {
		return nil, nil, nil, err
	}
	slots := make([]outSlot, 0, len(items))
	slotCampaign := make(map[string]string, len(items))
	dateSeen := make(map[string]bool)
	startSeen := make(map[string]bool)
	processing := make([]outProcessingFact, 0)
	processingSeen := make(map[string]bool)
	addProcessing := func(fact outProcessingFact, path string) error {
		key := fmt.Sprintf("%s\x00%s\x00%d", fact.CampaignID, fact.SlotID, fact.Attempt)
		if processingSeen[key] {
			return fmt.Errorf("%s: duplicate processing fact for slot attempt", path)
		}
		processingSeen[key] = true
		if fact.ID != nil {
			for _, existing := range processing {
				if existing.ID != nil && *existing.ID == *fact.ID {
					return fmt.Errorf("%s.id: duplicate processing fact id %q", path, *fact.ID)
				}
			}
		}
		processing = append(processing, fact)
		return nil
	}
	for i, item := range items {
		path := fmt.Sprintf("$.slots[%d]", i)
		slot, nestedProcessing, hasNested, err := decodeSlot(item, path)
		if err != nil {
			return nil, nil, nil, err
		}
		if _, ok := campaigns[slot.CampaignID]; !ok {
			return nil, nil, nil, fmt.Errorf("%s.campaignId: orphan slot references unknown campaign %q", path, slot.CampaignID)
		}
		if previousCampaign, duplicate := slotCampaign[slot.ID]; duplicate {
			return nil, nil, nil, fmt.Errorf("%s.id: duplicate slot id %q (already in campaign %q)", path, slot.ID, previousCampaign)
		}
		slotCampaign[slot.ID] = slot.CampaignID
		dateKey := slot.CampaignID + "\x00" + slot.Date
		if dateSeen[dateKey] {
			return nil, nil, nil, fmt.Errorf("%s.date: duplicate slot date in campaign", path)
		}
		dateSeen[dateKey] = true
		startKey := slot.CampaignID + "\x00" + slot.Start
		if startSeen[startKey] {
			return nil, nil, nil, fmt.Errorf("%s.startAt: duplicate slot start in campaign", path)
		}
		startSeen[startKey] = true
		slots = append(slots, slot)
		if hasNested {
			fact, _, err := decodeProcessingFact(nestedProcessing, path+".processing", slot.CampaignID, slot.ID, true)
			if err != nil {
				return nil, nil, nil, err
			}
			if err := addProcessing(fact, path+".processing"); err != nil {
				return nil, nil, nil, err
			}
		}
	}
	topProcessing, err := optArray(root, "$", "processingFacts", "processing")
	if err != nil {
		return nil, nil, nil, err
	}
	for i, item := range topProcessing {
		path := fmt.Sprintf("$.processingFacts[%d]", i)
		fact, _, err := decodeProcessingFact(item, path, "", "", false)
		if err != nil {
			return nil, nil, nil, err
		}
		if _, ok := campaigns[fact.CampaignID]; !ok {
			return nil, nil, nil, fmt.Errorf("%s.campaignId: orphan processing fact references unknown campaign %q", path, fact.CampaignID)
		}
		campaignID, exists := slotCampaign[fact.SlotID]
		if !exists {
			return nil, nil, nil, fmt.Errorf("%s.slotId: orphan processing fact references unknown slot %q", path, fact.SlotID)
		}
		if campaignID != fact.CampaignID {
			return nil, nil, nil, fmt.Errorf("%s.slotId: processing fact slot belongs to another campaign", path)
		}
		if err := addProcessing(fact, path); err != nil {
			return nil, nil, nil, err
		}
	}
	sort.Slice(slots, func(i, j int) bool {
		if slots[i].CampaignID != slots[j].CampaignID {
			return slots[i].CampaignID < slots[j].CampaignID
		}
		lt, _ := time.Parse(time.RFC3339Nano, slots[i].Start)
		rt, _ := time.Parse(time.RFC3339Nano, slots[j].Start)
		if !lt.Equal(rt) {
			return lt.Before(rt)
		}
		if slots[i].Date != slots[j].Date {
			return slots[i].Date < slots[j].Date
		}
		return slots[i].ID < slots[j].ID
	})
	return slots, slotCampaign, processing, nil
}

func buildContents(root obj, campaigns map[string]outCampaign) ([]outContent, error) {
	items, err := reqArray(root, "$", "contents")
	if err != nil {
		return nil, err
	}
	contents := make([]outContent, 0, len(items))
	seen := make(map[string]bool, len(items))
	sourceIDs := make(map[string]bool)
	for i, item := range items {
		path := fmt.Sprintf("$.contents[%d]", i)
		content, sourceID, err := decodeContent(item, path)
		if err != nil {
			return nil, err
		}
		if _, ok := campaigns[content.CampaignID]; !ok {
			return nil, fmt.Errorf("%s.campaignId: orphan content references unknown campaign %q", path, content.CampaignID)
		}
		if sourceID != "" {
			if sourceIDs[sourceID] {
				return nil, fmt.Errorf("%s.id: duplicate content id %q", path, sourceID)
			}
			sourceIDs[sourceID] = true
		}
		key := fmt.Sprintf("%s\x00%d", content.CampaignID, content.Number)
		if seen[key] {
			return nil, fmt.Errorf("%s.number: duplicate content number for campaign", path)
		}
		seen[key] = true
		contents = append(contents, content)
	}
	sort.Slice(contents, func(i, j int) bool {
		if contents[i].CampaignID != contents[j].CampaignID {
			return contents[i].CampaignID < contents[j].CampaignID
		}
		return contents[i].Number < contents[j].Number
	})
	return contents, nil
}

func buildAbsences(root obj, campaigns map[string]outCampaign, slotCampaign map[string]string, casts map[string]outCast) ([]outAbsence, error) {
	items, err := reqArray(root, "$", "absences")
	if err != nil {
		return nil, err
	}
	absences := make([]outAbsence, 0, len(items))
	seen := make(map[string]bool, len(items))
	sourceIDs := make(map[string]bool)
	for i, item := range items {
		path := fmt.Sprintf("$.absences[%d]", i)
		absence, sourceID, err := decodeAbsence(item, path)
		if err != nil {
			return nil, err
		}
		if _, ok := campaigns[absence.CampaignID]; !ok {
			return nil, fmt.Errorf("%s.campaignId: orphan attendance references unknown campaign %q", path, absence.CampaignID)
		}
		campaignID, ok := slotCampaign[absence.SlotID]
		if !ok {
			return nil, fmt.Errorf("%s.slotId: orphan attendance references unknown slot %q", path, absence.SlotID)
		}
		if campaignID != absence.CampaignID {
			return nil, fmt.Errorf("%s.slotId: attendance slot belongs to another campaign", path)
		}
		if _, ok := casts[absence.CampaignID+"\x00"+absence.CastMemberID]; !ok {
			return nil, fmt.Errorf("%s.castMemberId: orphan attendance references unknown cast seat %q", path, absence.CastMemberID)
		}
		if sourceID != "" {
			if sourceIDs[sourceID] {
				return nil, fmt.Errorf("%s.id: duplicate absence id %q", path, sourceID)
			}
			sourceIDs[sourceID] = true
		}
		key := absence.CampaignID + "\x00" + absence.SlotID + "\x00" + absence.CastMemberID
		if seen[key] {
			return nil, fmt.Errorf("%s: duplicate attendance key", path)
		}
		seen[key] = true
		absences = append(absences, absence)
	}
	sort.Slice(absences, func(i, j int) bool {
		a, b := absences[i], absences[j]
		if a.CampaignID != b.CampaignID {
			return a.CampaignID < b.CampaignID
		}
		if a.SlotID != b.SlotID {
			return a.SlotID < b.SlotID
		}
		return a.CastMemberID < b.CastMemberID
	})
	return absences, nil
}

func buildHistorical(root obj, campaigns map[string]outCampaign, slotCampaign map[string]string) (outHistorical, error) {
	var historical outHistorical
	historical.Delivery.Verified = make([]outDeliveryFact, 0)
	historical.Delivery.Sending = make([]outDeliveryFact, 0)
	historical.Delivery.Uncertain = make([]outDeliveryFact, 0)
	historical.Processing = make([]outProcessingFact, 0)
	historical.NeverReplayedSends = make([]outNeverReplayedSend, 0)
	appendFact := func(fact outDeliveryFact, path string) error {
		if _, ok := campaigns[fact.CampaignID]; !ok {
			return fmt.Errorf("%s.campaignId: orphan delivery fact references unknown campaign %q", path, fact.CampaignID)
		}
		if fact.SlotID != nil {
			campaignID, ok := slotCampaign[*fact.SlotID]
			if !ok {
				return fmt.Errorf("%s.slotId: orphan delivery fact references unknown slot %q", path, *fact.SlotID)
			}
			if campaignID != fact.CampaignID {
				return fmt.Errorf("%s.slotId: delivery fact slot belongs to another campaign", path)
			}
		}
		switch fact.State {
		case "verified":
			historical.Delivery.Verified = append(historical.Delivery.Verified, fact)
		case "sending":
			historical.Delivery.Sending = append(historical.Delivery.Sending, fact)
		case "uncertain":
			historical.Delivery.Uncertain = append(historical.Delivery.Uncertain, fact)
		default:
			return fmt.Errorf("%s.state: invalid delivery state", path)
		}
		return nil
	}
	receiptItems, err := optArray(root, "$", "discordReceipts")
	if err != nil {
		return historical, err
	}
	receiptIDs := make(map[string]bool)
	for i, item := range receiptItems {
		path := fmt.Sprintf("$.discordReceipts[%d]", i)
		fact, err := decodeDeliveryFact(item, path, "discordReceipt")
		if err != nil {
			return historical, err
		}
		if receiptIDs[fact.ID] {
			return historical, fmt.Errorf("%s.id: duplicate receipt id %q", path, fact.ID)
		}
		receiptIDs[fact.ID] = true
		if err := appendFact(fact, path); err != nil {
			return historical, err
		}
	}
	publicationItems, err := optArray(root, "$", "notesPublications")
	if err != nil {
		return historical, err
	}
	publicationIDs := make(map[string]bool)
	for i, item := range publicationItems {
		path := fmt.Sprintf("$.notesPublications[%d]", i)
		fact, err := decodeDeliveryFact(item, path, "notesPublication")
		if err != nil {
			return historical, err
		}
		if publicationIDs[fact.ID] {
			return historical, fmt.Errorf("%s.id: duplicate publication id %q", path, fact.ID)
		}
		publicationIDs[fact.ID] = true
		if err := appendFact(fact, path); err != nil {
			return historical, err
		}
	}
	sortFacts := func(items []outDeliveryFact) {
		sort.Slice(items, func(i, j int) bool {
			if items[i].Source != items[j].Source {
				return items[i].Source < items[j].Source
			}
			return items[i].ID < items[j].ID
		})
	}
	sortFacts(historical.Delivery.Verified)
	sortFacts(historical.Delivery.Sending)
	sortFacts(historical.Delivery.Uncertain)
	jobItems, err := optArray(root, "$", "discordJobs")
	if err != nil {
		return historical, err
	}
	jobIDs := make(map[string]bool)
	for i, item := range jobItems {
		path := fmt.Sprintf("$.discordJobs[%d]", i)
		send, err := decodeNeverReplayedSend(item, path)
		if err != nil {
			return historical, err
		}
		if _, ok := campaigns[send.CampaignID]; !ok {
			return historical, fmt.Errorf("%s.campaignId: orphan legacy send references unknown campaign %q", path, send.CampaignID)
		}
		if send.SlotID != nil {
			campaignID, ok := slotCampaign[*send.SlotID]
			if !ok {
				return historical, fmt.Errorf("%s.slotId: orphan legacy send references unknown slot %q", path, *send.SlotID)
			}
			if campaignID != send.CampaignID {
				return historical, fmt.Errorf("%s.slotId: legacy send slot belongs to another campaign", path)
			}
		}
		if jobIDs[send.ID] {
			return historical, fmt.Errorf("%s.id: duplicate legacy send id %q", path, send.ID)
		}
		jobIDs[send.ID] = true
		historical.NeverReplayedSends = append(historical.NeverReplayedSends, send)
	}
	sort.Slice(historical.NeverReplayedSends, func(i, j int) bool {
		return historical.NeverReplayedSends[i].ID < historical.NeverReplayedSends[j].ID
	})
	return historical, nil
}

func validateSlotNumbers(campaigns []outCampaign, slots []outSlot) error {
	for _, c := range campaigns {
		indices := make([]int, 0)
		for i := range slots {
			if slots[i].CampaignID == c.ID {
				indices = append(indices, i)
			}
		}
		sort.Slice(indices, func(a, b int) bool {
			left, right := slots[indices[a]], slots[indices[b]]
			lt, _ := time.Parse(time.RFC3339Nano, left.Start)
			rt, _ := time.Parse(time.RFC3339Nano, right.Start)
			if !lt.Equal(rt) {
				return lt.Before(rt)
			}
			if left.Date != right.Date {
				return left.Date < right.Date
			}
			return left.ID < right.ID
		})
		seenNumbers := make(map[int]string)
		for _, idx := range indices {
			if slots[idx].Number != nil {
				number := *slots[idx].Number
				if other, exists := seenNumbers[number]; exists {
					return fmt.Errorf("campaign %q: duplicate slot number %d (%s and %s)", c.ID, number, other, slots[idx].ID)
				}
				seenNumbers[number] = slots[idx].ID
			}
		}
		zeroCount := 0
		activeOrder := make([]int, 0, len(indices))
		for _, idx := range indices {
			slot := slots[idx]
			if slot.Cancelled {
				continue
			}
			if slot.SessionZero {
				zeroCount++
				if slot.Skipped {
					return fmt.Errorf("slot %q: session zero cannot be skipped", slot.ID)
				}
			}
			activeOrder = append(activeOrder, idx)
		}
		if zeroCount > 1 {
			return fmt.Errorf("campaign %q: multiple session zero slots", c.ID)
		}
		if zeroCount == 1 {
			zero := slots[activeOrder[0]]
			if !zero.SessionZero {
				return fmt.Errorf("campaign %q: session zero must precede regular sessions", c.ID)
			}
			zeroStart, _ := time.Parse(time.RFC3339Nano, zero.Start)
			for _, idx := range activeOrder[1:] {
				otherStart, _ := time.Parse(time.RFC3339Nano, slots[idx].Start)
				if !otherStart.After(zeroStart) {
					return fmt.Errorf("campaign %q: session zero must start before regular sessions", c.ID)
				}
			}
		}
		previous := c.StartNumber - 1
		for _, idx := range activeOrder {
			slot := slots[idx]
			if slot.Skipped {
				if slot.Number != nil {
					return fmt.Errorf("slot %q: skipped slot must not have a number", slot.ID)
				}
				continue
			}
			if slot.Number == nil {
				return fmt.Errorf("slot %q: numbered slot is missing a number", slot.ID)
			}
			number := *slot.Number
			if slot.SessionZero {
				if number != 0 {
					return fmt.Errorf("slot %q: session zero must have number 0", slot.ID)
				}
				continue
			}
			if number < 1 || number < c.StartNumber {
				return fmt.Errorf("slot %q: number %d is below campaign startNumber %d", slot.ID, number, c.StartNumber)
			}
			if slot.Locked || slot.Manual {
				if number <= previous {
					return fmt.Errorf("slot %q: slot numbers are not strictly ordered by date/start", slot.ID)
				}
			} else if number != previous+1 {
				return fmt.Errorf("slot %q: unlocked slot number %d is not sequential after %d", slot.ID, number, previous)
			}
			previous = number
		}
	}
	return nil
}
