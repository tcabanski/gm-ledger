// SPDX-License-Identifier: GPL-3.0-or-later
// M4 local synthetic document release core. This file is intentionally
// independent of HTTP, server delivery and live sync. It publishes already
// reviewed artifacts only into a disposable rehearsal root.

package chronicler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const (
	M4RehearsalFlagEnv = "LEDGER_M4_REHEARSAL"
	M4RehearsalIDEnv   = "LEDGER_M4_REHEARSAL_ENV"

	m4JournalVersion    = 1
	m4MaxDocumentBytes  = 4 << 20
	m4MaxReleaseBytes   = 24 << 20
	m4MaxJournalBytes   = 64 << 20
	m4MaxReleaseFiles   = 16
	m4MaxTitleRunes     = 120
	m4MaxDateLineBytes  = 200
	m4MaxControlEntries = 100
)

var (
	ErrM4RehearsalRequired = errors.New("M4 release requires an explicit synthetic rehearsal environment")
	ErrM4ReleaseHeld       = errors.New("M4 release held")
	ErrM4CrossDevice       = errors.New("M4 private staging and vault must be on the same filesystem")
	ErrM4Busy              = errors.New("M4 campaign release is already in progress")
)

var (
	m4SafeIDPattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	m4SpeakerLabel       = regexp.MustCompile(`^[\pL\pN][\pL\pM\pN\p{Zs}\t._'’()-]{0,127}$`)
	m4NumberedSibling    = regexp.MustCompile(`^([0-9]+) - `)
	m4UnsafeFilenameChar = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f\x7f]`)
)

// M4ReleaseRequest is the explicit, worker-local input to a synthetic
// rehearsal release. Documents must already have been reviewed; this core never
// drafts, approves or delivers anything.
type M4ReleaseRequest struct {
	Approved         bool              `json:"approved"`
	EnvironmentID    string            `json:"environmentId"`
	VaultRoot        string            `json:"vaultRoot"`
	CampaignDir      string            `json:"campaignDir"`
	StateDir         string            `json:"stateDir"`
	RunID            string            `json:"runId"`
	Edition          string            `json:"edition"`
	CampaignRevision string            `json:"campaignRevision"`
	ControlVersions  map[string]string `json:"controlVersions,omitempty"`
	Number           int               `json:"number"`
	Title            string            `json:"title"`
	PlayedAt         time.Time         `json:"playedAt"`
	Timezone         string            `json:"timezone,omitempty"`
	PlayedDate       string            `json:"playedDate,omitempty"`
	Documents        []Document        `json:"documents"`
	Cues             []Cue             `json:"cues,omitempty"`
	Speakers         map[string]string `json:"speakers,omitempty"`
	ChronicleName    string            `json:"chronicleName,omitempty"`
}

// M4ReleasePins are the private environmental and source pins bound to the
// journal. They are stored outside the synced documents.
type M4ReleasePins struct {
	EnvironmentID    string            `json:"environmentId"`
	RootPath         string            `json:"rootPath"`
	RootDevice       uint64            `json:"rootDevice"`
	RootInode        uint64            `json:"rootInode"`
	CampaignDir      string            `json:"campaignDir"`
	CampaignDevice   uint64            `json:"campaignDevice"`
	CampaignInode    uint64            `json:"campaignInode"`
	CampaignRevision string            `json:"campaignRevision"`
	ControlVersions  map[string]string `json:"controlVersions,omitempty"`
	Edition          string            `json:"edition"`
	RunID            string            `json:"runId"`
}

// M4DirPin freezes the identity (or absence) of a destination directory.
type M4DirPin struct {
	Path    string `json:"path"`
	Exists  bool   `json:"exists"`
	Created bool   `json:"created,omitempty"`
	Device  uint64 `json:"device,omitempty"`
	Inode   uint64 `json:"inode,omitempty"`
}

type m4DirEntry struct {
	Name    string `json:"name"`
	Dir     bool   `json:"dir"`
	Mode    uint32 `json:"mode"`
	Size    int64  `json:"size,omitempty"`
	ModTime int64  `json:"modTime,omitempty"`
}

type m4DirListing struct {
	Path    string       `json:"path"`
	Entries []m4DirEntry `json:"entries"`
}

// M4ReleaseFile is one planned file operation. Base/Data are private journal
// recovery material; receipts expose only hashes and verification state.
type M4ReleaseFile struct {
	Path         string `json:"path"`
	Kind         string `json:"kind,omitempty"`
	Operation    string `json:"operation"` // create, replace, append
	BaseHash     string `json:"baseHash"`
	IntendedHash string `json:"intendedHash"`
	Mode         uint32 `json:"mode"`
	Revision     int    `json:"revision,omitempty"`
	Base         []byte `json:"base,omitempty"`
	Data         []byte `json:"data"`
}

// M4Plan is the immutable write set and pin snapshot for one release.
type M4Plan struct {
	EnvironmentID string          `json:"environmentId"`
	RunID         string          `json:"runId"`
	Edition       string          `json:"edition"`
	CampaignDir   string          `json:"campaignDir"`
	Number        int             `json:"number"`
	Title         string          `json:"title"`
	PlayedDate    string          `json:"playedDate"`
	RequestHash   string          `json:"requestHash"`
	Pins          M4ReleasePins   `json:"pins"`
	Dirs          []M4DirPin      `json:"dirs"`
	Listings      []m4DirListing  `json:"listings,omitempty"`
	Files         []M4ReleaseFile `json:"files"`
}

type m4ReleaseEntry struct {
	Path  string `json:"path"`
	State string `json:"state"` // staged, writing, replacing, verified
}

type m4ReleaseJournal struct {
	Version int               `json:"version"`
	Plan    M4Plan            `json:"plan"`
	Entries []m4ReleaseEntry  `json:"entries"`
	Started bool              `json:"started,omitempty"`
	Held    string            `json:"held,omitempty"`
	Done    bool              `json:"done,omitempty"`
	Receipt *M4ReleaseReceipt `json:"receipt,omitempty"`
}

type M4ReceiptFile struct {
	Path         string `json:"path"`
	Operation    string `json:"operation"`
	BaseHash     string `json:"baseHash"`
	IntendedHash string `json:"intendedHash"`
	State        string `json:"state"`
	Verified     bool   `json:"verified"`
}

// M4ReleaseReceipt is a local file-verification receipt only. Delivery is
// always "none"; a successful local write is not proof of remote sync.
type M4ReleaseReceipt struct {
	EnvironmentID string          `json:"environmentId"`
	RunID         string          `json:"runId"`
	Edition       string          `json:"edition"`
	CampaignDir   string          `json:"campaignDir"`
	Number        int             `json:"number"`
	Title         string          `json:"title"`
	Files         []M4ReceiptFile `json:"files"`
	Verified      bool            `json:"verified"`
	Delivery      string          `json:"delivery"`
}

type m4NormalizedRequest struct {
	req           M4ReleaseRequest
	title         string
	dateLine      string
	fullText      string
	variants      map[string]Document
	campaignSoFar string
	campaignRev   int
	cues          []m4OutCue
	transcriptMD  []byte
	transcriptSRT []byte
	requestHash   string
	control       map[string]string
}

type m4OutCue struct {
	Number  string
	Start   time.Duration
	End     time.Duration
	Speaker string
	Text    string
}

// M4PrepareRehearsal validates and freezes a complete write set in a private
// journal/staging area without changing the vault. Calling it again with the
// same binding returns the frozen plan.
func M4PrepareRehearsal(req M4ReleaseRequest) (M4Plan, error) {
	norm, err := m4NormalizeRequest(req)
	if err != nil {
		return M4Plan{}, err
	}
	if err := m4EnsureStateDir(norm.req.StateDir); err != nil {
		return M4Plan{}, err
	}
	lock, err := m4LockCampaign(norm.req.StateDir, norm.req.VaultRoot, norm.req.CampaignDir)
	if err != nil {
		return M4Plan{}, err
	}
	defer lock.release()
	j, exists, err := m4LoadJournal(norm.req.StateDir, norm.req.RunID)
	if err != nil {
		return M4Plan{}, err
	}
	if exists {
		if err := m4CheckJournalBinding(norm, j); err != nil {
			return M4Plan{}, err
		}
		if j.Held != "" {
			return j.Plan, m4HeldError(j.Held)
		}
		return j.Plan, nil
	}
	plan, err := m4BuildPlan(norm)
	if err != nil {
		return M4Plan{}, err
	}
	if err := m4StagePlan(norm.req.StateDir, plan); err != nil {
		return M4Plan{}, err
	}
	j = &m4ReleaseJournal{
		Version: m4JournalVersion,
		Plan:    plan,
		Entries: make([]m4ReleaseEntry, len(plan.Files)),
	}
	for i, f := range plan.Files {
		j.Entries[i] = m4ReleaseEntry{Path: f.Path, State: "staged"}
	}
	if err := m4WriteJournal(norm.req.StateDir, j, true); err != nil {
		return M4Plan{}, err
	}
	return plan, nil
}

// M4PublishRehearsal prepares a release if needed, then executes or recovers
// it. It is idempotent for a completed journal binding and never appends twice.
func M4PublishRehearsal(req M4ReleaseRequest) (M4ReleaseReceipt, error) {
	norm, err := m4NormalizeRequest(req)
	if err != nil {
		return M4ReleaseReceipt{}, err
	}
	if err := m4EnsureStateDir(norm.req.StateDir); err != nil {
		return M4ReleaseReceipt{}, err
	}
	lock, err := m4LockCampaign(norm.req.StateDir, norm.req.VaultRoot, norm.req.CampaignDir)
	if err != nil {
		return M4ReleaseReceipt{}, err
	}
	defer lock.release()
	j, exists, err := m4LoadJournal(norm.req.StateDir, norm.req.RunID)
	if err != nil {
		return M4ReleaseReceipt{}, err
	}
	if !exists {
		plan, err := m4BuildPlan(norm)
		if err != nil {
			return M4ReleaseReceipt{}, err
		}
		if err := m4StagePlan(norm.req.StateDir, plan); err != nil {
			return M4ReleaseReceipt{}, err
		}
		j = &m4ReleaseJournal{
			Version: m4JournalVersion,
			Plan:    plan,
			Entries: make([]m4ReleaseEntry, len(plan.Files)),
		}
		for i, f := range plan.Files {
			j.Entries[i] = m4ReleaseEntry{Path: f.Path, State: "staged"}
		}
		if err := m4WriteJournal(norm.req.StateDir, j, true); err != nil {
			return M4ReleaseReceipt{}, err
		}
	}
	if err := m4CheckJournalBinding(norm, j); err != nil {
		return M4ReleaseReceipt{}, err
	}
	return m4ExecuteJournal(norm, j)
}

// M4RecoverRehearsal resumes an already prepared journal after a partial
// write or restart. It never creates a new journal.
func M4RecoverRehearsal(req M4ReleaseRequest) (M4ReleaseReceipt, error) {
	norm, err := m4NormalizeRequest(req)
	if err != nil {
		return M4ReleaseReceipt{}, err
	}
	if err := m4EnsureStateDir(norm.req.StateDir); err != nil {
		return M4ReleaseReceipt{}, err
	}
	lock, err := m4LockCampaign(norm.req.StateDir, norm.req.VaultRoot, norm.req.CampaignDir)
	if err != nil {
		return M4ReleaseReceipt{}, err
	}
	defer lock.release()
	j, exists, err := m4LoadJournal(norm.req.StateDir, norm.req.RunID)
	if err != nil {
		return M4ReleaseReceipt{}, err
	}
	if !exists {
		return M4ReleaseReceipt{}, errors.New("M4 release journal not found")
	}
	if err := m4CheckJournalBinding(norm, j); err != nil {
		return M4ReleaseReceipt{}, err
	}
	return m4ExecuteJournal(norm, j)
}

func m4HeldError(reason string) error {
	return fmt.Errorf("%w: %w: %s", ErrReleaseConflict, ErrM4ReleaseHeld, reason)
}

func m4CheckGate(req M4ReleaseRequest) error {
	if !req.Approved {
		return fmt.Errorf("%w: explicit synthetic release approval is required", ErrM4RehearsalRequired)
	}
	if os.Getenv(M4RehearsalFlagEnv) != "1" {
		return ErrM4RehearsalRequired
	}
	id := os.Getenv(M4RehearsalIDEnv)
	if id == "" || req.EnvironmentID == "" || id != req.EnvironmentID || !m4SafeIDPattern.MatchString(req.EnvironmentID) {
		return fmt.Errorf("%w: environment identifier mismatch", ErrM4RehearsalRequired)
	}
	return nil
}

func m4SafeRelPath(path string) bool {
	if path == "" || !filepath.IsLocal(path) || path == "." || filepath.Clean(path) != path || !releasePath(path) {
		return false
	}
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		if part == "" || part == "." || part == ".." || strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}

func m4SafeTitle(title string) (string, error) {
	if !utf8.ValidString(title) || strings.TrimSpace(title) != title || title == "" {
		return "", fmt.Errorf("%w: played title is missing or has edge whitespace", ErrM4RehearsalRequired)
	}
	if utf8.RuneCountInString(title) > m4MaxTitleRunes || len(title) > 240 || m4UnsafeFilenameChar.MatchString(title) {
		return "", fmt.Errorf("%w: unsafe or overlong played title", ErrM4RehearsalRequired)
	}
	if title == "." || title == ".." || strings.HasSuffix(title, ".") || strings.HasPrefix(title, ".") || strings.HasSuffix(title, " ") {
		return "", fmt.Errorf("%w: unsafe played title", ErrM4RehearsalRequired)
	}
	return title, nil
}

func m4SafeDateLine(req M4ReleaseRequest) (string, error) {
	line := req.PlayedDate
	if line != "" {
		if err := m4ValidateDateLine(line); err != nil {
			return "", err
		}
		return line, nil
	}
	if req.PlayedAt.IsZero() {
		return "", fmt.Errorf("%w: played date is required", ErrM4RehearsalRequired)
	}
	tz := req.Timezone
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return "", fmt.Errorf("%w: invalid timezone", ErrM4RehearsalRequired)
	}
	line = req.PlayedAt.In(loc).Format("Monday, 2 January 2006")
	if err := m4ValidateDateLine(line); err != nil {
		return "", err
	}
	return line, nil
}

func m4ValidateDateLine(line string) error {
	if !utf8.ValidString(line) || strings.TrimSpace(line) != line || line == "" || len(line) > m4MaxDateLineBytes ||
		strings.ContainsAny(line, "\r\n\x00") || strings.Contains(line, "<!--") || strings.Contains(line, "-->") ||
		strings.Contains(line, "%%") || strings.HasPrefix(line, "#") || materialATX.MatchString(line) {
		return fmt.Errorf("%w: invalid played date line", ErrM4RehearsalRequired)
	}
	return nil
}

func m4ValidateText(text string, max int, label string) (string, error) {
	if len(text) == 0 || len(text) > max {
		return "", fmt.Errorf("%w: %s size invalid", ErrM4RehearsalRequired, label)
	}
	normalized, err := sourceText([]byte(text))
	if err != nil || strings.TrimSpace(normalized) == "" {
		return "", fmt.Errorf("%w: %s is not valid UTF-8 text", ErrM4RehearsalRequired, label)
	}
	return normalized, nil
}

func m4CollectDocuments(docs []Document) (string, map[string]Document, string, int, error) {
	full := ""
	variants := map[string]Document{}
	campaign := ""
	campaignRev := 0
	seen := map[string]bool{}
	for _, d := range docs {
		kind := d.Kind
		if kind == "cumulative" {
			kind = "campaign so far"
		}
		switch kind {
		case "teaser", "variant":
			continue
		case "full", "dramatic", "snarky", "limerick", "campaign so far":
		default:
			return "", nil, "", 0, fmt.Errorf("%w: unknown reviewed document kind %q", ErrM4RehearsalRequired, d.Kind)
		}
		if seen[kind] {
			return "", nil, "", 0, fmt.Errorf("%w: duplicate reviewed document kind %q", ErrM4RehearsalRequired, kind)
		}
		seen[kind] = true
		if kind == "full" {
			if d.State != "accepted" && d.State != "accepted with warnings" {
				return "", nil, "", 0, fmt.Errorf("%w: full document is not accepted", ErrM4RehearsalRequired)
			}
			text, err := m4ValidateText(d.Text, m4MaxDocumentBytes, "full document")
			if err != nil {
				return "", nil, "", 0, err
			}
			full = text
			continue
		}
		if d.State == "omitted" {
			continue
		}
		if d.State != "accepted" && d.State != "accepted with warnings" {
			return "", nil, "", 0, fmt.Errorf("%w: %s document is not accepted", ErrM4RehearsalRequired, kind)
		}
		text, err := m4ValidateText(d.Text, m4MaxDocumentBytes, kind+" document")
		if err != nil {
			return "", nil, "", 0, err
		}
		if kind == "campaign so far" {
			campaign = text
			campaignRev = d.Revision
			continue
		}
		copy := d
		copy.Kind = kind
		copy.Text = text
		variants[kind] = copy
	}
	if full == "" {
		return "", nil, "", 0, fmt.Errorf("%w: accepted full account is required", ErrM4RehearsalRequired)
	}
	return full, variants, campaign, campaignRev, nil
}

func m4TranscriptCues(cues []Cue, speakers map[string]string) ([]m4OutCue, error) {
	if len(cues) == 0 {
		return nil, nil
	}
	if len(cues) > MaxCues {
		return nil, fmt.Errorf("%w: too many transcript cues", ErrM4RehearsalRequired)
	}
	for key, value := range speakers {
		if strings.TrimSpace(key) == "" || !m4SpeakerLabel.MatchString(value) {
			return nil, fmt.Errorf("%w: invalid speaker mapping", ErrM4RehearsalRequired)
		}
	}
	out := make([]m4OutCue, 0, len(cues))
	seenNumbers := map[uint64]bool{}
	var prevStart time.Duration
	for i, cue := range cues {
		number := strings.TrimSpace(cue.Number)
		if number == "" {
			number = strconv.Itoa(i + 1)
		}
		n, err := strconv.ParseUint(number, 10, 64)
		if err != nil || n == 0 || n > uint64(^uint(0)) || seenNumbers[n] {
			return nil, fmt.Errorf("%w: invalid or duplicate cue number", ErrM4RehearsalRequired)
		}
		seenNumbers[n] = true
		if cue.Start < 0 || cue.End < cue.Start || cue.Start%time.Millisecond != 0 || cue.End%time.Millisecond != 0 {
			return nil, fmt.Errorf("%w: invalid cue timing", ErrM4RehearsalRequired)
		}
		if cue.Start < prevStart {
			return nil, fmt.Errorf("%w: transcript cues are out of order", ErrM4RehearsalRequired)
		}
		if cue.Start/time.Hour > 999999 || cue.End/time.Hour > 999999 {
			return nil, fmt.Errorf("%w: cue timing out of range", ErrM4RehearsalRequired)
		}
		prevStart = cue.Start
		label := cue.Speaker
		if len(speakers) != 0 {
			mapped, ok := speakers[cue.Speaker]
			if !ok || mapped == "" {
				return nil, fmt.Errorf("%w: explicit speaker mapping missing", ErrM4RehearsalRequired)
			}
			label = mapped
		}
		if !m4SpeakerLabel.MatchString(label) {
			return nil, fmt.Errorf("%w: unsafe transcript speaker label", ErrM4RehearsalRequired)
		}
		if !utf8.ValidString(cue.Text) || strings.ContainsRune(cue.Text, 0) {
			return nil, fmt.Errorf("%w: invalid transcript cue text", ErrM4RehearsalRequired)
		}
		text := strings.ReplaceAll(strings.ReplaceAll(cue.Text, "\r\n", "\n"), "\r", "\n")
		text = strings.TrimSpace(text)
		if text == "" || len(text) > m4MaxDocumentBytes {
			return nil, fmt.Errorf("%w: empty or oversized transcript cue", ErrM4RehearsalRequired)
		}
		if strings.Contains(text, "\n\n") {
			return nil, fmt.Errorf("%w: cue contains a blank line", ErrM4RehearsalRequired)
		}
		out = append(out, m4OutCue{Number: number, Start: cue.Start, End: cue.End, Speaker: label, Text: text})
	}
	return out, nil
}

func m4SRTTime(d time.Duration) string {
	total := d.Milliseconds()
	ms := total % 1000
	total /= 1000
	s := total % 60
	total /= 60
	m := total % 60
	h := total / 60
	return fmt.Sprintf("%02d:%02d:%02d,%03d", h, m, s, ms)
}

func m4RenderTranscriptSRT(cues []m4OutCue) ([]byte, error) {
	if len(cues) == 0 {
		return nil, nil
	}
	var b strings.Builder
	for _, cue := range cues {
		fmt.Fprintf(&b, "%s\n%s --> %s\n%s: %s\n\n", cue.Number, m4SRTTime(cue.Start), m4SRTTime(cue.End), cue.Speaker, cue.Text)
	}
	raw := []byte(b.String())
	parsed, err := ParseSubtitles(raw, "srt")
	if err != nil || len(parsed) != len(cues) {
		return nil, errors.New("generated SRT failed reimport validation")
	}
	for i, want := range cues {
		got := parsed[i]
		if got.Number != want.Number || got.Start != want.Start || got.End != want.End || got.Speaker != want.Speaker || got.Text != want.Text {
			return nil, errors.New("generated SRT does not match verified cues")
		}
	}
	return raw, nil
}

func m4RenderTranscriptMarkdown(number int, title, dateLine string, cues []m4OutCue) ([]byte, error) {
	if len(cues) == 0 {
		return nil, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# #%d: %s\n\n%s\n", number, title, dateLine)
	for _, cue := range cues {
		fmt.Fprintf(&b, "\n%s: %s\n", cue.Speaker, strings.Join(strings.Fields(cue.Text), " "))
	}
	raw := []byte(b.String())
	parts, err := splitHistory("", raw, number)
	if err != nil || len(parts[number]) == 0 {
		return nil, errors.New("generated transcript markdown is not reader-compatible")
	}
	var joined strings.Builder
	for i, part := range parts[number] {
		if i > 0 {
			joined.WriteString("\n\n")
		}
		joined.WriteString(part.Text)
	}
	parsedText := strings.Join(strings.Fields(joined.String()), " ")
	for _, cue := range cues {
		line := cue.Speaker + ": " + strings.Join(strings.Fields(cue.Text), " ")
		if !strings.Contains(parsedText, line) {
			return nil, errors.New("generated transcript markdown lost speaker or cue order")
		}
	}
	return raw, nil
}

func m4StripLeadingTitle(text string) string {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(text, "\n")
	i := 0
	for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
		i++
	}
	if i < len(lines) {
		if m := materialATX.FindStringSubmatch(lines[i]); m != nil && len(m[1]) == 1 {
			i++
			for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
				i++
			}
		}
	}
	return strings.Join(lines[i:], "\n")
}

func m4AggregateBody(text string) (string, error) {
	body := strings.TrimRight(m4StripLeadingTitle(text), "\n")
	if strings.TrimSpace(body) == "" {
		return "", fmt.Errorf("%w: reviewed full account is empty", ErrM4RehearsalRequired)
	}
	if strings.Contains(body, "<!--") || strings.Contains(body, "%%") {
		return "", fmt.Errorf("%w: reviewed full account contains hidden marker syntax", ErrM4RehearsalRequired)
	}
	for _, line := range strings.Split(body, "\n") {
		if m := materialATX.FindStringSubmatch(line); m != nil && len(m[1]) == 1 {
			return "", fmt.Errorf("%w: reviewed full account contains a nested H1 heading", ErrM4RehearsalRequired)
		}
		if strings.HasPrefix(strings.TrimSpace(line), "=") && materialSetext.MatchString(line) {
			return "", fmt.Errorf("%w: reviewed full account contains a setext H1 heading", ErrM4RehearsalRequired)
		}
	}
	return body, nil
}

func m4AppendBlock(base []byte, block string) []byte {
	if len(base) == 0 {
		return []byte(block)
	}
	sep := "\n\n"
	s := string(base)
	switch {
	case strings.HasSuffix(s, "\n\n") || strings.HasSuffix(s, "\r\n\r\n"):
		sep = ""
	case strings.HasSuffix(s, "\n"):
		sep = "\n"
	}
	out := make([]byte, 0, len(base)+len(sep)+len(block))
	out = append(out, base...)
	out = append(out, sep...)
	out = append(out, block...)
	return out
}

func m4AggregateAppend(base []byte, number int, title, dateLine, fullText string) ([]byte, error) {
	body, err := m4AggregateBody(fullText)
	if err != nil {
		return nil, err
	}
	block := fmt.Sprintf("# #%d: %s\n%s\n\n%s\n\n%s\n%s\n", number, title, legacyPlayedStart, dateLine, body, legacyPlayedEnd)
	next := m4AppendBlock(base, block)
	if len(next) > m4MaxDocumentBytes+len(base) {
		return nil, fmt.Errorf("%w: aggregate output too large", ErrM4RehearsalRequired)
	}
	parts, err := splitHistory("", next, unspecifiedHistory)
	if err != nil || len(parts[number]) == 0 {
		return nil, fmt.Errorf("%w: aggregate append is not reader-compatible", ErrM4RehearsalRequired)
	}
	joinedHeading := ""
	for _, part := range parts[number] {
		joinedHeading += part.Heading + "\n"
	}
	for _, line := range strings.Split(body, "\n") {
		if m := materialATX.FindStringSubmatch(line); m != nil && len(m[1]) == 2 {
			heading := strings.TrimSpace(materialClosingHashes.ReplaceAllString(strings.TrimSpace(m[2]), ""))
			if heading == "" || !strings.Contains(joinedHeading, line) {
				return nil, fmt.Errorf("%w: aggregate scene heading did not round-trip", ErrM4RehearsalRequired)
			}
		}
	}
	return next, nil
}

func m4RenderSessionDoc(number int, title, dateLine, body string) []byte {
	body = m4StripLeadingTitle(body)
	body = strings.TrimRight(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n"), "\n")
	return []byte(fmt.Sprintf("# #%d: %s\n%s\n\n%s\n\n%s\n%s\n", number, title, legacyPlayedStart, dateLine, body, legacyPlayedEnd))
}

func m4RequestHash(norm *m4NormalizedRequest, req M4ReleaseRequest) (string, error) {
	type docBinding struct {
		Kind     string
		State    string
		Revision int
		Hash     string
	}
	docs := []docBinding{}
	keys := []string{"full", "dramatic", "snarky", "limerick", "campaign so far"}
	for _, kind := range keys {
		switch kind {
		case "full":
			docs = append(docs, docBinding{Kind: kind, State: "accepted", Hash: releaseHash([]byte(norm.fullText))})
		case "campaign so far":
			if norm.campaignSoFar != "" {
				docs = append(docs, docBinding{Kind: kind, State: "accepted", Revision: norm.campaignRev, Hash: releaseHash([]byte(norm.campaignSoFar))})
			}
		default:
			if d, ok := norm.variants[kind]; ok {
				docs = append(docs, docBinding{Kind: kind, State: d.State, Revision: d.Revision, Hash: releaseHash([]byte(d.Text))})
			}
		}
	}
	type binding struct {
		EnvironmentID    string
		VaultRoot        string
		CampaignDir      string
		StateDir         string
		RunID            string
		Edition          string
		CampaignRevision string
		ControlVersions  map[string]string
		Number           int
		Title            string
		PlayedDate       string
		Documents        []docBinding
		Cues             []m4OutCue
		ChronicleName    string
	}
	b := binding{
		EnvironmentID: req.EnvironmentID, VaultRoot: req.VaultRoot, CampaignDir: req.CampaignDir,
		StateDir: req.StateDir, RunID: req.RunID, Edition: req.Edition, CampaignRevision: req.CampaignRevision,
		ControlVersions: norm.control, Number: req.Number, Title: norm.title, PlayedDate: norm.dateLine,
		Documents: docs, Cues: norm.cues, ChronicleName: req.ChronicleName,
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	return releaseHash(raw), nil
}

func m4NormalizeRequest(req M4ReleaseRequest) (*m4NormalizedRequest, error) {
	if err := m4CheckGate(req); err != nil {
		return nil, err
	}
	if _, err := adapterPath(req.VaultRoot); err != nil {
		return nil, fmt.Errorf("%w: invalid vault root", ErrM4RehearsalRequired)
	}
	if _, err := adapterPath(req.StateDir); err != nil {
		return nil, fmt.Errorf("%w: invalid state directory", ErrM4RehearsalRequired)
	}
	if adapterPathsOverlap(req.VaultRoot, req.StateDir) {
		return nil, fmt.Errorf("%w: state directory must be outside the vault", ErrM4RehearsalRequired)
	}
	if !m4SafeRelPath(req.CampaignDir) {
		return nil, fmt.Errorf("%w: invalid campaign folder", ErrM4RehearsalRequired)
	}
	if !m4SafeIDPattern.MatchString(req.RunID) {
		return nil, fmt.Errorf("%w: invalid run id", ErrM4RehearsalRequired)
	}
	if strings.TrimSpace(req.Edition) == "" || len(req.Edition) > 256 || !utf8.ValidString(req.Edition) || strings.ContainsAny(req.Edition, "\r\n\x00") {
		return nil, fmt.Errorf("%w: invalid edition", ErrM4RehearsalRequired)
	}
	if strings.TrimSpace(req.CampaignRevision) == "" || len(req.CampaignRevision) > 256 || !utf8.ValidString(req.CampaignRevision) || strings.ContainsAny(req.CampaignRevision, "\r\n\x00") {
		return nil, fmt.Errorf("%w: invalid campaign revision", ErrM4RehearsalRequired)
	}
	if req.Number < 1 || req.Number > 100000 {
		return nil, fmt.Errorf("%w: invalid played session number", ErrM4RehearsalRequired)
	}
	title, err := m4SafeTitle(req.Title)
	if err != nil {
		return nil, err
	}
	dateLine, err := m4SafeDateLine(req)
	if err != nil {
		return nil, err
	}
	if req.ChronicleName != "" {
		if filepath.Base(req.ChronicleName) != req.ChronicleName || !m4SafeRelPath(req.ChronicleName) || !chronicleFilename(req.ChronicleName) {
			return nil, fmt.Errorf("%w: invalid explicit chronicle filename", ErrM4RehearsalRequired)
		}
	}
	control := map[string]string{}
	if len(req.ControlVersions) > m4MaxControlEntries {
		return nil, fmt.Errorf("%w: too many control versions", ErrM4RehearsalRequired)
	}
	for k, v := range req.ControlVersions {
		if k == "" || len(k) > 256 || len(v) > 256 || !utf8.ValidString(k) || !utf8.ValidString(v) || strings.ContainsAny(k+v, "\x00") {
			return nil, fmt.Errorf("%w: invalid control version pin", ErrM4RehearsalRequired)
		}
		control[k] = v
	}
	full, variants, campaign, campaignRev, err := m4CollectDocuments(req.Documents)
	if err != nil {
		return nil, err
	}
	outCues, err := m4TranscriptCues(req.Cues, req.Speakers)
	if err != nil {
		return nil, err
	}
	var transcriptMD, transcriptSRT []byte
	if len(outCues) > 0 {
		transcriptMD, err = m4RenderTranscriptMarkdown(req.Number, title, dateLine, outCues)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrM4RehearsalRequired, err)
		}
		transcriptSRT, err = m4RenderTranscriptSRT(outCues)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrM4RehearsalRequired, err)
		}
	}
	norm := &m4NormalizedRequest{
		req: req, title: title, dateLine: dateLine, fullText: full, variants: variants,
		campaignSoFar: campaign, campaignRev: campaignRev, cues: outCues,
		transcriptMD: transcriptMD, transcriptSRT: transcriptSRT, control: control,
	}
	norm.requestHash, err = m4RequestHash(norm, req)
	if err != nil {
		return nil, err
	}
	return norm, nil
}

func m4EnsureStateDir(dir string) error {
	if _, err := adapterPath(dir); err != nil {
		return err
	}
	if err := adapterDir(dir, false); err != nil {
		return err
	}
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
	}
	if err := adapterDir(dir, true); err != nil {
		return err
	}
	return nil
}

type m4CampaignLock struct {
	file *os.File
}

func (l *m4CampaignLock) release() {
	if l == nil || l.file == nil {
		return
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	_ = l.file.Close()
	l.file = nil
}

func m4LockCampaign(stateDir, vaultRoot, campaignDir string) (*m4CampaignLock, error) {
	key := hash([]byte(filepath.Clean(vaultRoot) + "\x00" + filepath.Clean(campaignDir)))
	path := filepath.Join(stateDir, "m4-campaign-"+key+".lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !adapterOwner(info) {
		_ = f.Close()
		return nil, errors.New("invalid M4 campaign lock")
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrM4Busy
		}
		return nil, err
	}
	return &m4CampaignLock{file: f}, nil
}

func m4StatIdentity(info os.FileInfo) (uint64, uint64, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, 0, false
	}
	return uint64(st.Dev), uint64(st.Ino), true
}

func m4OpenDirPin(root *os.Root, rel string) (M4DirPin, error) {
	if !m4SafeRelPath(rel) {
		return M4DirPin{}, errors.New("invalid directory path")
	}
	parent, _, err := releaseParent(root, filepath.Join(rel, "probe"), false)
	if errors.Is(err, os.ErrNotExist) {
		return M4DirPin{Path: rel, Exists: false}, nil
	}
	if err != nil {
		return M4DirPin{}, err
	}
	defer parent.Close()
	info, err := parent.Stat(".")
	if err != nil {
		return M4DirPin{}, err
	}
	dev, ino, ok := m4StatIdentity(info)
	if !ok || !info.IsDir() {
		return M4DirPin{}, errors.New("invalid destination directory identity")
	}
	return M4DirPin{Path: rel, Exists: true, Device: dev, Inode: ino}, nil
}

func m4ReadDirListing(root *os.Root, rel string) (m4DirListing, error) {
	parent, _, err := releaseParent(root, filepath.Join(rel, "probe"), false)
	if errors.Is(err, os.ErrNotExist) {
		return m4DirListing{Path: rel, Entries: []m4DirEntry{}}, nil
	}
	if err != nil {
		return m4DirListing{}, err
	}
	defer parent.Close()
	entries, err := fs.ReadDir(parent.FS(), ".")
	if err != nil {
		return m4DirListing{}, err
	}
	out := make([]m4DirEntry, 0, len(entries))
	for _, entry := range entries {
		info, err := parent.Lstat(entry.Name())
		if err != nil {
			return m4DirListing{}, err
		}
		item := m4DirEntry{Name: entry.Name(), Dir: info.IsDir(), Mode: uint32(info.Mode().Perm())}
		if info.Mode().IsRegular() {
			item.Size = info.Size()
			item.ModTime = info.ModTime().UnixNano()
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return m4DirListing{Path: rel, Entries: out}, nil
}

func m4SnapshotTarget(root *os.Root, path string) ([]byte, string, os.FileMode, error) {
	parent, name, err := releaseParent(root, path, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", 0o644, nil
	}
	if err != nil {
		return nil, "", 0, err
	}
	defer parent.Close()
	info, err := parent.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", 0o644, nil
	}
	if err != nil {
		return nil, "", 0, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, "", 0, ErrReleaseConflict
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Nlink != 1 {
		return nil, "", 0, ErrReleaseConflict
	}
	data, digest, mode, err := readReleaseFile(parent, name)
	if err != nil {
		return nil, "", 0, err
	}
	return data, digest, mode, nil
}

func m4PlanTargetPath(campaignDir, rel string) string {
	return filepath.Join(campaignDir, rel)
}

func m4BuildPlan(norm *m4NormalizedRequest) (M4Plan, error) {
	req := norm.req
	stateInfo, err := os.Stat(req.StateDir)
	if err != nil {
		return M4Plan{}, err
	}
	stateDev, _, ok := m4StatIdentity(stateInfo)
	if !ok {
		return M4Plan{}, errors.New("state directory identity unavailable")
	}
	root, err := openReleaseVault(req.VaultRoot)
	if err != nil {
		return M4Plan{}, fmt.Errorf("%w: vault root unavailable or symlinked", ErrReleaseConflict)
	}
	defer root.Close()
	rootInfo, err := root.Stat(".")
	if err != nil {
		return M4Plan{}, err
	}
	rootDev, rootIno, ok := m4StatIdentity(rootInfo)
	if !ok {
		return M4Plan{}, errors.New("vault root identity unavailable")
	}
	if rootDev != stateDev {
		return M4Plan{}, ErrM4CrossDevice
	}
	campaignPin, err := m4OpenDirPin(root, req.CampaignDir)
	if err != nil || !campaignPin.Exists {
		return M4Plan{}, fmt.Errorf("%w: selected campaign folder unavailable or unsafe", ErrReleaseConflict)
	}
	if campaignPin.Device != stateDev {
		return M4Plan{}, ErrM4CrossDevice
	}
	stem := fmt.Sprintf("%04d - %s", req.Number, norm.title)
	var targets []M4ReleaseFile
	addTarget := func(rel, kind, operation string, data, base []byte, baseHash string, mode os.FileMode, revision int) error {
		path := m4PlanTargetPath(req.CampaignDir, rel)
		if !m4SafeRelPath(path) {
			return errors.New("unsafe planned release path")
		}
		targets = append(targets, M4ReleaseFile{
			Path: path, Kind: kind, Operation: operation, BaseHash: baseHash,
			IntendedHash: releaseHash(data), Mode: uint32(mode.Perm()), Revision: revision,
			Base: base, Data: data,
		})
		return nil
	}
	if len(norm.cues) > 0 {
		if err := addTarget(filepath.Join("Transcripts", stem+".notes-transcript.md"), "transcript", "create", norm.transcriptMD, nil, "", 0o644, 0); err != nil {
			return M4Plan{}, err
		}
		if err := addTarget(filepath.Join("Transcripts", stem+".srt"), "transcript-srt", "create", norm.transcriptSRT, nil, "", 0o644, 0); err != nil {
			return M4Plan{}, err
		}
	}
	if err := addTarget(filepath.Join("Session Notes", stem+".md"), "full", "create", m4RenderSessionDoc(req.Number, norm.title, norm.dateLine, norm.fullText), nil, "", 0o644, 0); err != nil {
		return M4Plan{}, err
	}
	for _, kind := range []string{"dramatic", "snarky", "limerick"} {
		if d, ok := norm.variants[kind]; ok {
			rel := filepath.Join("Session Notes ("+kind+")", stem+" - "+kind+".md")
			if err := addTarget(rel, kind, "create", m4RenderSessionDoc(req.Number, norm.title, norm.dateLine, d.Text), nil, "", 0o644, d.Revision); err != nil {
				return M4Plan{}, err
			}
		}
	}
	// Existing aggregate base is preserved byte-for-byte; only the new block is appended.
	aggRel := "Session Notes.md"
	aggPath := m4PlanTargetPath(req.CampaignDir, aggRel)
	aggBase, aggHash, aggMode, err := m4SnapshotTarget(root, aggPath)
	if err != nil {
		return M4Plan{}, fmt.Errorf("%w: aggregate destination unavailable or unsafe", ErrReleaseConflict)
	}
	if aggHash != "" {
		oldText, err := sourceText(aggBase)
		if err != nil {
			return M4Plan{}, fmt.Errorf("%w: existing aggregate is not valid text", ErrReleaseConflict)
		}
		parts, err := splitHistory("", []byte(oldText), unspecifiedHistory)
		if err != nil {
			return M4Plan{}, fmt.Errorf("%w: existing aggregate history is ambiguous", ErrReleaseConflict)
		}
		for n := range parts {
			if n >= req.Number {
				return M4Plan{}, fmt.Errorf("%w: aggregate already declares session %d", ErrReleaseConflict, n)
			}
		}
	}
	aggData, err := m4AggregateAppend(aggBase, req.Number, norm.title, norm.dateLine, norm.fullText)
	if err != nil {
		return M4Plan{}, err
	}
	if err := addTarget(aggRel, "aggregate", "append", aggData, aggBase, aggHash, aggMode, 0); err != nil {
		return M4Plan{}, err
	}
	if norm.campaignSoFar != "" {
		chronicleRel, err := m4DiscoverChronicle(root, req.CampaignDir, req.ChronicleName)
		if err != nil {
			return M4Plan{}, err
		}
		chroniclePath := m4PlanTargetPath(req.CampaignDir, chronicleRel)
		base, baseHash, mode, err := m4SnapshotTarget(root, chroniclePath)
		if err != nil {
			return M4Plan{}, fmt.Errorf("%w: chronicle destination unavailable or unsafe", ErrReleaseConflict)
		}
		if baseHash == "" && req.ChronicleName == "" {
			return M4Plan{}, fmt.Errorf("%w: explicit chronicle filename required when absent", ErrReleaseConflict)
		}
		if baseHash != "" {
			if _, err := sourceText(base); err != nil {
				return M4Plan{}, fmt.Errorf("%w: existing chronicle is not valid text", ErrReleaseConflict)
			}
			passage := strings.TrimSpace(norm.campaignSoFar)
			if passage != "" && strings.Contains(string(base), passage) {
				return M4Plan{}, fmt.Errorf("%w: chronicle already contains this passage", ErrReleaseConflict)
			}
		}
		passage := strings.TrimRight(strings.ReplaceAll(strings.ReplaceAll(norm.campaignSoFar, "\r\n", "\n"), "\r", "\n"), "\n") + "\n"
		data := m4AppendBlock(base, passage)
		if baseHash == "" {
			data = []byte(passage)
		}
		if err := addTarget(chronicleRel, "campaign so far", "append", data, base, baseHash, mode, norm.campaignRev); err != nil {
			return M4Plan{}, err
		}
	}
	if len(targets) > m4MaxReleaseFiles {
		return M4Plan{}, fmt.Errorf("%w: release write set exceeds file limit", ErrM4RehearsalRequired)
	}
	total := 0
	planPaths := map[string]bool{}
	for i := range targets {
		if planPaths[targets[i].Path] {
			return M4Plan{}, errors.New("duplicate planned release path")
		}
		planPaths[targets[i].Path] = true
		if targets[i].Operation == "create" && targets[i].BaseHash != "" {
			return M4Plan{}, fmt.Errorf("%w: destination exists: %s", ErrReleaseConflict, targets[i].Path)
		}
		if targets[i].Operation == "create" {
			base, hash, _, err := m4SnapshotTarget(root, targets[i].Path)
			if err != nil {
				return M4Plan{}, fmt.Errorf("%w: destination unavailable or unsafe: %s", ErrReleaseConflict, targets[i].Path)
			}
			if base != nil || hash != "" {
				return M4Plan{}, fmt.Errorf("%w: destination exists: %s", ErrReleaseConflict, targets[i].Path)
			}
		}
		total += len(targets[i].Data) + len(targets[i].Base)
		if total > m4MaxReleaseBytes {
			return M4Plan{}, fmt.Errorf("%w: release write set exceeds size limit", ErrM4RehearsalRequired)
		}
	}
	dirSet := map[string]bool{req.CampaignDir: true}
	for _, f := range targets {
		dirSet[filepath.Dir(f.Path)] = true
	}
	dirPaths := make([]string, 0, len(dirSet))
	for path := range dirSet {
		dirPaths = append(dirPaths, path)
	}
	sort.Strings(dirPaths)
	dirs := make([]M4DirPin, 0, len(dirPaths))
	for _, path := range dirPaths {
		pin, err := m4OpenDirPin(root, path)
		if err != nil {
			return M4Plan{}, fmt.Errorf("%w: destination directory is unsafe: %s", ErrReleaseConflict, path)
		}
		dirs = append(dirs, pin)
	}
	listings := make([]m4DirListing, 0, len(dirs))
	for _, pin := range dirs {
		if !pin.Exists {
			continue
		}
		listing, err := m4ReadDirListing(root, pin.Path)
		if err != nil {
			return M4Plan{}, fmt.Errorf("%w: destination directory is unreadable", ErrReleaseConflict)
		}
		listings = append(listings, listing)
		for _, entry := range listing.Entries {
			m := m4NumberedSibling.FindStringSubmatch(entry.Name)
			if m == nil {
				continue
			}
			n, err := strconv.Atoi(m[1])
			if err != nil || n != req.Number {
				continue
			}
			fullPath := filepath.Join(pin.Path, entry.Name)
			if !planPaths[fullPath] {
				return M4Plan{}, fmt.Errorf("%w: conflicting file for session number %d: %s", ErrReleaseConflict, req.Number, fullPath)
			}
		}
	}
	plan := M4Plan{
		EnvironmentID: req.EnvironmentID, RunID: req.RunID, Edition: req.Edition,
		CampaignDir: req.CampaignDir, Number: req.Number, Title: norm.title, PlayedDate: norm.dateLine,
		RequestHash: norm.requestHash,
		Pins: M4ReleasePins{
			EnvironmentID: req.EnvironmentID, RootPath: req.VaultRoot,
			RootDevice: rootDev, RootInode: rootIno,
			CampaignDir: req.CampaignDir, CampaignDevice: campaignPin.Device, CampaignInode: campaignPin.Inode,
			CampaignRevision: req.CampaignRevision, ControlVersions: norm.control,
			Edition: req.Edition, RunID: req.RunID,
		},
		Dirs: dirs, Listings: listings, Files: targets,
	}
	return plan, nil
}

func m4DiscoverChronicle(root *os.Root, campaignDir, explicit string) (string, error) {
	discovered, err := chroniclePath(root, campaignDir)
	if err != nil {
		return "", fmt.Errorf("%w: ambiguous or unsafe campaign chronicle", ErrReleaseConflict)
	}
	discoveredRel, err := filepath.Rel(campaignDir, discovered)
	if err != nil || !m4SafeRelPath(discoveredRel) || filepath.Dir(discoveredRel) != "." {
		return "", fmt.Errorf("%w: unsafe campaign chronicle path", ErrReleaseConflict)
	}
	_, hash, _, err := m4SnapshotTarget(root, discovered)
	if err != nil {
		return "", fmt.Errorf("%w: campaign chronicle unavailable", ErrReleaseConflict)
	}
	if explicit == "" {
		if hash == "" {
			return "", fmt.Errorf("%w: explicit chronicle filename required when absent", ErrReleaseConflict)
		}
		return discoveredRel, nil
	}
	if hash != "" && filepath.Base(discovered) != explicit {
		return "", fmt.Errorf("%w: campaign chronicle filename conflict", ErrReleaseConflict)
	}
	return explicit, nil
}

func m4StagePath(stateDir, runID string, index int) string {
	return filepath.Join(stateDir, fmt.Sprintf("m4-release-%s-%d.stage", runID, index))
}

func m4PrivateRead(path string, max int64, exact0600 bool, allowNlink2 bool) ([]byte, os.FileMode, error) {
	linfo, err := os.Lstat(path)
	if err != nil {
		return nil, 0, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, 0, errors.New("private file must be regular")
	}
	if st, ok := linfo.Sys().(*syscall.Stat_t); ok {
		if st.Nlink != 1 && !(allowNlink2 && st.Nlink == 2) {
			return nil, 0, errors.New("private file has unsafe links")
		}
	} else {
		return nil, 0, errors.New("private file identity unavailable")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(linfo, info) {
		return nil, 0, errors.New("private file changed")
	}
	if !adapterOwner(info) {
		return nil, 0, errors.New("private file owner invalid")
	}
	perm := info.Mode().Perm()
	if exact0600 && perm != 0o600 || !exact0600 && perm&0o111 != 0 {
		return nil, 0, errors.New("private file permissions invalid")
	}
	if max > 0 && info.Size() > max {
		return nil, 0, errors.New("private file too large")
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || max > 0 && int64(len(data)) > max {
		return nil, 0, errors.New("private file unreadable")
	}
	return data, perm, nil
}

// m4WriteFileHook lets tests inject a staging or durable write failure.
var m4WriteFileHook func() error

func m4WriteFileData(f *os.File, data []byte) (int, error) {
	if m4WriteFileHook != nil {
		if err := m4WriteFileHook(); err != nil {
			return 0, err
		}
	}
	return f.Write(data)
}

func m4WritePrivateNew(path string, data []byte, mode os.FileMode) error {
	if linfo, err := os.Lstat(path); err == nil {
		if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() || !adapterOwner(linfo) {
			return errors.New("unsafe private staging path")
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		_ = f.Close()
		if !keep {
			_ = os.Remove(path)
		}
	}()
	if _, err := m4WriteFileData(f, data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(path, mode); err != nil {
		return err
	}
	readback, _, err := m4PrivateRead(path, int64(len(data))+1, mode == 0o600, false)
	if err != nil || !bytes.Equal(readback, data) {
		return errors.New("private staging readback mismatch")
	}
	keep = true
	return nil
}

func m4StagePlan(stateDir string, plan M4Plan) error {
	if len(plan.Files) > m4MaxReleaseFiles {
		return errors.New("too many staged files")
	}
	for i, f := range plan.Files {
		stage := m4StagePath(stateDir, plan.RunID, i)
		if _, err := os.Lstat(stage); err == nil {
			// A stale private stage without a journal is disposable only if it is ours.
			info, lerr := os.Lstat(stage)
			if lerr != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || !adapterOwner(info) {
				return errors.New("unsafe existing staging file")
			}
			if err := os.Remove(stage); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := m4WritePrivateNew(stage, f.Data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func m4JournalPath(stateDir, runID string) string {
	return filepath.Join(stateDir, "m4-release-"+runID+".json")
}

func m4ValidateJournal(j *m4ReleaseJournal) error {
	if j == nil || j.Version != m4JournalVersion || len(j.Plan.Files) == 0 || len(j.Plan.Files) > m4MaxReleaseFiles {
		return errors.New("invalid M4 journal")
	}
	if len(j.Entries) != len(j.Plan.Files) || !validAdapterHex(j.Plan.RequestHash) {
		return errors.New("invalid M4 journal entries")
	}
	total := 0
	paths := map[string]bool{}
	for i, f := range j.Plan.Files {
		if !m4SafeRelPath(f.Path) || paths[f.Path] || f.Operation != "create" && f.Operation != "replace" && f.Operation != "append" {
			return errors.New("invalid M4 journal file")
		}
		paths[f.Path] = true
		if len(f.Data) == 0 || !validAdapterHex(f.IntendedHash) || f.IntendedHash != releaseHash(f.Data) {
			return errors.New("invalid M4 journal intended bytes")
		}
		if f.BaseHash == "" && len(f.Base) != 0 || f.BaseHash != "" && (!validAdapterHex(f.BaseHash) || f.BaseHash != releaseHash(f.Base)) {
			return errors.New("invalid M4 journal base bytes")
		}
		if j.Entries[i].Path != f.Path {
			return errors.New("M4 journal entry mismatch")
		}
		switch j.Entries[i].State {
		case "staged", "writing", "replacing", "verified":
		default:
			return errors.New("invalid M4 journal state")
		}
		total += len(f.Data) + len(f.Base)
		if total > m4MaxReleaseBytes {
			return errors.New("M4 journal exceeds size bound")
		}
	}
	return nil
}

func m4LoadJournal(stateDir, runID string) (*m4ReleaseJournal, bool, error) {
	path := m4JournalPath(stateDir, runID)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	data, _, err := m4PrivateRead(path, m4MaxJournalBytes, true, false)
	if err != nil {
		return nil, false, err
	}
	var j m4ReleaseJournal
	if err := json.Unmarshal(data, &j); err != nil {
		return nil, false, errors.New("invalid M4 journal JSON")
	}
	if err := m4ValidateJournal(&j); err != nil {
		return nil, false, err
	}
	return &j, true, nil
}

func m4WriteJournal(stateDir string, j *m4ReleaseJournal, create bool) error {
	if err := m4ValidateJournal(j); err != nil {
		return err
	}
	data, err := json.Marshal(j)
	if err != nil {
		return err
	}
	if len(data) == 0 || len(data) > m4MaxJournalBytes {
		return errors.New("M4 journal exceeds size bound")
	}
	finalPath := m4JournalPath(stateDir, j.Plan.RunID)
	if create {
		if _, err := os.Lstat(finalPath); err == nil {
			return fmt.Errorf("%w: M4 journal already exists", ErrReleaseConflict)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	tmpPath := finalPath + ".tmp." + randomID()
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		_ = f.Close()
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := m4WriteFileData(f, data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	readback, _, err := m4PrivateRead(tmpPath, m4MaxJournalBytes, true, false)
	if err != nil || !bytes.Equal(readback, data) {
		return errors.New("M4 journal readback mismatch")
	}
	if create {
		if err := unix.Renameat2(unix.AT_FDCWD, tmpPath, unix.AT_FDCWD, finalPath, unix.RENAME_NOREPLACE); err != nil {
			if errors.Is(err, syscall.EEXIST) {
				return fmt.Errorf("%w: M4 journal already exists", ErrReleaseConflict)
			}
			return err
		}
	} else {
		if err := os.Rename(tmpPath, finalPath); err != nil {
			return err
		}
	}
	cleanup = false
	dir, err := os.Open(stateDir)
	if err == nil {
		err = dir.Sync()
		_ = dir.Close()
	}
	return err
}

func m4CheckJournalBinding(norm *m4NormalizedRequest, j *m4ReleaseJournal) error {
	if err := m4CheckGate(norm.req); err != nil {
		return err
	}
	if norm.requestHash != j.Plan.RequestHash ||
		norm.req.EnvironmentID != j.Plan.EnvironmentID ||
		norm.req.VaultRoot != j.Plan.Pins.RootPath ||
		norm.req.CampaignDir != j.Plan.Pins.CampaignDir ||
		norm.req.RunID != j.Plan.Pins.RunID ||
		norm.req.Edition != j.Plan.Pins.Edition ||
		norm.req.CampaignRevision != j.Plan.Pins.CampaignRevision ||
		!m4SameStringMap(norm.control, j.Plan.Pins.ControlVersions) {
		return fmt.Errorf("%w: M4 journal binding does not match request", ErrReleaseConflict)
	}
	return nil
}

func m4SameStringMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func m4MatchesBase(f M4ReleaseFile, exists bool, hash string, data []byte) bool {
	if f.BaseHash == "" {
		return !exists && hash == "" && len(data) == 0
	}
	return exists && hash == f.BaseHash && bytes.Equal(data, f.Base)
}

func m4MatchesIntended(f M4ReleaseFile, hash string, data []byte) bool {
	return hash == f.IntendedHash && bytes.Equal(data, f.Data)
}

func m4CheckDirs(root *os.Root, dirs []M4DirPin, allowCreated bool) error {
	for _, pin := range dirs {
		current, err := m4OpenDirPin(root, pin.Path)
		if err != nil {
			return fmt.Errorf("%w: destination directory changed: %s", ErrReleaseConflict, pin.Path)
		}
		if pin.Exists {
			if !current.Exists || current.Device != pin.Device || current.Inode != pin.Inode {
				return fmt.Errorf("%w: destination directory identity changed: %s", ErrReleaseConflict, pin.Path)
			}
		} else if current.Exists && !allowCreated {
			return fmt.Errorf("%w: destination directory appeared before release: %s", ErrReleaseConflict, pin.Path)
		}
	}
	return nil
}

func m4CheckRoot(root *os.Root, pins M4ReleasePins) error {
	info, err := root.Stat(".")
	if err != nil {
		return fmt.Errorf("%w: vault root changed", ErrReleaseConflict)
	}
	dev, ino, ok := m4StatIdentity(info)
	if !ok || dev != pins.RootDevice || ino != pins.RootInode {
		return fmt.Errorf("%w: vault root identity changed", ErrReleaseConflict)
	}
	return nil
}

func m4CheckListings(root *os.Root, plan M4Plan, final bool) error {
	planPaths := map[string]bool{}
	for _, f := range plan.Files {
		planPaths[f.Path] = true
	}
	allowedNew := map[string]bool{}
	if final {
		for _, f := range plan.Files {
			allowedNew[f.Path] = true
		}
		for _, pin := range plan.Dirs {
			if !pin.Exists || pin.Created {
				allowedNew[pin.Path] = true
			}
		}
	}
	for _, oldListing := range plan.Listings {
		current, err := m4ReadDirListing(root, oldListing.Path)
		if err != nil {
			return fmt.Errorf("%w: destination directory listing unavailable", ErrReleaseConflict)
		}
		oldMap := map[string]m4DirEntry{}
		for _, entry := range oldListing.Entries {
			oldMap[entry.Name] = entry
		}
		curMap := map[string]m4DirEntry{}
		for _, entry := range current.Entries {
			curMap[entry.Name] = entry
		}
		for name, old := range oldMap {
			full := filepath.Join(oldListing.Path, name)
			if planPaths[full] {
				continue
			}
			cur, ok := curMap[name]
			if !ok || cur.Dir != old.Dir || cur.Mode != old.Mode || !old.Dir && (cur.Size != old.Size || cur.ModTime != old.ModTime) {
				return fmt.Errorf("%w: unrelated path changed or disappeared: %s", ErrReleaseConflict, full)
			}
		}
		for name := range curMap {
			if _, ok := oldMap[name]; ok {
				continue
			}
			full := filepath.Join(oldListing.Path, name)
			if !allowedNew[full] {
				return fmt.Errorf("%w: unexpected new path appeared: %s", ErrReleaseConflict, full)
			}
		}
	}
	return nil
}

func m4AdoptCreatedDir(root *os.Root, stateDir string, j *m4ReleaseJournal, rel string) error {
	idx := -1
	for k := range j.Plan.Dirs {
		if j.Plan.Dirs[k].Path == rel {
			idx = k
			break
		}
	}
	if idx < 0 {
		return fmt.Errorf("%w: destination directory pin missing", ErrReleaseConflict)
	}
	if j.Plan.Dirs[idx].Exists {
		return nil
	}
	current, err := m4OpenDirPin(root, rel)
	if err != nil {
		return fmt.Errorf("%w: destination directory unsafe", ErrReleaseConflict)
	}
	if !current.Exists {
		return nil
	}
	listing, err := m4ReadDirListing(root, rel)
	if err != nil {
		return fmt.Errorf("%w: destination directory unreadable", ErrReleaseConflict)
	}
	allowed := map[string]bool{}
	for _, f := range j.Plan.Files {
		if filepath.Dir(f.Path) == rel {
			allowed[filepath.Join(rel, filepath.Base(f.Path))] = true
		}
	}
	for _, entry := range listing.Entries {
		if entry.Dir || !allowed[filepath.Join(rel, entry.Name)] {
			return fmt.Errorf("%w: unexpected path in new destination directory: %s", ErrReleaseConflict, filepath.Join(rel, entry.Name))
		}
	}
	j.Plan.Dirs[idx].Exists = true
	j.Plan.Dirs[idx].Created = true
	j.Plan.Dirs[idx].Device = current.Device
	j.Plan.Dirs[idx].Inode = current.Inode
	return m4WriteJournal(stateDir, j, false)
}

func m4EnsureStage(stateDir, runID string, index int, f *M4ReleaseFile) (string, error) {
	path := m4StagePath(stateDir, runID, index)
	if _, err := os.Lstat(path); err == nil {
		data, _, err := m4PrivateRead(path, m4MaxReleaseBytes, false, true)
		if err != nil {
			return "", err
		}
		if releaseHash(data) != f.IntendedHash || !bytes.Equal(data, f.Data) {
			return "", errors.New("staged bytes changed")
		}
		return path, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := m4WritePrivateNew(path, f.Data, 0o600); err != nil {
		return "", err
	}
	return path, nil
}

func m4SetStageMode(path string, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !adapterOwner(info) {
		return errors.New("invalid staging file")
	}
	if err := f.Chmod(mode); err != nil {
		return err
	}
	return f.Sync()
}

func m4SyncDirRoot(root *os.Root) error {
	return syncReleaseDir(root)
}

func m4ReadStageHash(path string) (string, bool, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	} else if err != nil {
		return "", false, err
	}
	data, _, err := m4PrivateRead(path, m4MaxReleaseBytes, false, true)
	if err != nil {
		return "", false, err
	}
	return releaseHash(data), true, nil
}

func m4RestoreSwapped(root *os.Root, stateDir, targetPath, stagePath string) error {
	parent, name, err := releaseParent(root, targetPath, false)
	if err != nil {
		return err
	}
	defer parent.Close()
	parentFile, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer parentFile.Close()
	stateRoot, err := os.OpenRoot(stateDir)
	if err != nil {
		return err
	}
	defer stateRoot.Close()
	stateFile, err := stateRoot.Open(".")
	if err != nil {
		return err
	}
	defer stateFile.Close()
	if err := unix.Renameat2(int(stateFile.Fd()), filepath.Base(stagePath), int(parentFile.Fd()), name, unix.RENAME_EXCHANGE); err != nil {
		return err
	}
	if err := syncReleaseDir(parent); err != nil {
		return err
	}
	_ = os.Remove(stagePath)
	return nil
}

func m4WriteJournalHeld(stateDir string, j *m4ReleaseJournal, reason string) {
	j.Held = reason
	_ = m4WriteJournal(stateDir, j, false)
}

func m4ExecuteJournal(norm *m4NormalizedRequest, j *m4ReleaseJournal) (M4ReleaseReceipt, error) {
	req := norm.req
	if err := m4CheckGate(req); err != nil {
		return M4ReleaseReceipt{}, err
	}
	if err := m4ValidateJournal(j); err != nil {
		return M4ReleaseReceipt{}, err
	}
	if j.Held != "" {
		return M4ReleaseReceipt{}, m4HeldError(j.Held)
	}
	stateInfo, err := os.Stat(req.StateDir)
	if err != nil {
		return M4ReleaseReceipt{}, err
	}
	stateDev, _, ok := m4StatIdentity(stateInfo)
	if !ok {
		return M4ReleaseReceipt{}, errors.New("state directory identity unavailable")
	}
	root, err := openReleaseVault(req.VaultRoot)
	if err != nil {
		return M4ReleaseReceipt{}, fmt.Errorf("%w: vault root unavailable or changed", ErrReleaseConflict)
	}
	defer root.Close()
	if err := m4CheckRoot(root, j.Plan.Pins); err != nil {
		return M4ReleaseReceipt{}, err
	}
	if j.Plan.Pins.RootDevice != stateDev {
		return M4ReleaseReceipt{}, ErrM4CrossDevice
	}
	campaign, err := m4OpenDirPin(root, req.CampaignDir)
	if err != nil || !campaign.Exists || campaign.Device != j.Plan.Pins.CampaignDevice || campaign.Inode != j.Plan.Pins.CampaignInode {
		return M4ReleaseReceipt{}, fmt.Errorf("%w: campaign folder identity changed", ErrReleaseConflict)
	}
	if j.Done {
		if j.Receipt == nil {
			return M4ReleaseReceipt{}, errors.New("M4 journal done without receipt")
		}
		if err := m4CheckDirs(root, j.Plan.Dirs, true); err != nil {
			return M4ReleaseReceipt{}, err
		}
		if err := m4CheckListings(root, j.Plan, true); err != nil {
			return M4ReleaseReceipt{}, err
		}
		for i, f := range j.Plan.Files {
			data, hash, _, err := m4SnapshotTarget(root, f.Path)
			if err != nil || !m4MatchesIntended(f, hash, data) {
				return M4ReleaseReceipt{}, fmt.Errorf("%w: completed destination changed", ErrReleaseConflict)
			}
			if _, err := os.Lstat(m4StagePath(req.StateDir, req.RunID, i)); !errors.Is(err, os.ErrNotExist) {
				return M4ReleaseReceipt{}, fmt.Errorf("%w: private staging residue remains", ErrReleaseConflict)
			}
		}
		return *j.Receipt, nil
	}
	if !j.Started {
		if err := m4CheckDirs(root, j.Plan.Dirs, false); err != nil {
			m4WriteJournalHeld(req.StateDir, j, err.Error())
			return M4ReleaseReceipt{}, m4HeldError(err.Error())
		}
		if err := m4CheckListings(root, j.Plan, false); err != nil {
			m4WriteJournalHeld(req.StateDir, j, err.Error())
			return M4ReleaseReceipt{}, m4HeldError(err.Error())
		}
		for _, f := range j.Plan.Files {
			data, hash, _, err := m4SnapshotTarget(root, f.Path)
			if err != nil {
				reason := "destination unavailable or unsafe: " + f.Path
				m4WriteJournalHeld(req.StateDir, j, reason)
				return M4ReleaseReceipt{}, m4HeldError(reason)
			}
			exists := hash != ""
			if !m4MatchesBase(f, exists, hash, data) {
				reason := "destination changed since preparation: " + f.Path
				m4WriteJournalHeld(req.StateDir, j, reason)
				return M4ReleaseReceipt{}, m4HeldError(reason)
			}
		}
		for i := range j.Plan.Files {
			if _, err := m4EnsureStage(req.StateDir, req.RunID, i, &j.Plan.Files[i]); err != nil {
				reason := "staging unavailable before release: " + j.Plan.Files[i].Path
				m4WriteJournalHeld(req.StateDir, j, reason)
				return M4ReleaseReceipt{}, m4HeldError(reason)
			}
		}
		j.Started = true
		if err := m4WriteJournal(req.StateDir, j, false); err != nil {
			return M4ReleaseReceipt{}, err
		}
	}
	if err := m4CheckDirs(root, j.Plan.Dirs, true); err != nil {
		m4WriteJournalHeld(req.StateDir, j, err.Error())
		return M4ReleaseReceipt{}, err
	}
	if err := m4CheckListings(root, j.Plan, true); err != nil {
		m4WriteJournalHeld(req.StateDir, j, err.Error())
		return M4ReleaseReceipt{}, err
	}
	for _, f := range j.Plan.Files {
		data, hash, _, err := m4SnapshotTarget(root, f.Path)
		if err != nil {
			reason := "unsafe destination before release: " + f.Path
			m4WriteJournalHeld(req.StateDir, j, reason)
			return M4ReleaseReceipt{}, m4HeldError(reason)
		}
		exists := hash != ""
		if !m4MatchesBase(f, exists, hash, data) && !m4MatchesIntended(f, hash, data) {
			reason := "destination conflict before release: " + f.Path
			m4WriteJournalHeld(req.StateDir, j, reason)
			return M4ReleaseReceipt{}, m4HeldError(reason)
		}
	}
	for i := range j.Plan.Files {
		f := &j.Plan.Files[i]
		entry := &j.Entries[i]
		if err := m4CheckGate(req); err != nil {
			return M4ReleaseReceipt{}, err
		}
		if err := m4CheckRoot(root, j.Plan.Pins); err != nil {
			m4WriteJournalHeld(req.StateDir, j, err.Error())
			return M4ReleaseReceipt{}, err
		}
		if err := m4CheckDirs(root, j.Plan.Dirs, true); err != nil {
			m4WriteJournalHeld(req.StateDir, j, err.Error())
			return M4ReleaseReceipt{}, err
		}
		if err := m4AdoptCreatedDir(root, req.StateDir, j, filepath.Dir(f.Path)); err != nil {
			m4WriteJournalHeld(req.StateDir, j, err.Error())
			return M4ReleaseReceipt{}, m4HeldError(err.Error())
		}
		data, hash, _, err := m4SnapshotTarget(root, f.Path)
		if err != nil {
			reason := fmt.Sprintf("unsafe destination during release: %s", f.Path)
			m4WriteJournalHeld(req.StateDir, j, reason)
			return M4ReleaseReceipt{}, m4HeldError(reason)
		}
		exists := hash != ""
		stagePath := m4StagePath(req.StateDir, req.RunID, i)
		if m4MatchesIntended(*f, hash, data) {
			stageHash, stageExists, err := m4ReadStageHash(stagePath)
			if err != nil {
				reason := "staging state invalid: " + f.Path
				m4WriteJournalHeld(req.StateDir, j, reason)
				return M4ReleaseReceipt{}, m4HeldError(reason)
			}
			if stageExists && stageHash != f.IntendedHash && stageHash != f.BaseHash {
				if err := m4RestoreSwapped(root, req.StateDir, f.Path, stagePath); err != nil {
					reason := "could not restore concurrent edit: " + f.Path
					m4WriteJournalHeld(req.StateDir, j, reason)
					return M4ReleaseReceipt{}, m4HeldError(reason)
				}
				reason := "concurrent edit detected during recovery: " + f.Path
				m4WriteJournalHeld(req.StateDir, j, reason)
				return M4ReleaseReceipt{}, m4HeldError(reason)
			}
			if stageExists {
				if err := os.Remove(stagePath); err != nil && !errors.Is(err, os.ErrNotExist) {
					reason := "could not remove private stage after recovery: " + f.Path
					m4WriteJournalHeld(req.StateDir, j, reason)
					return M4ReleaseReceipt{}, m4HeldError(reason)
				}
			}
			entry.State = "verified"
			if err := m4WriteJournal(req.StateDir, j, false); err != nil {
				return M4ReleaseReceipt{}, err
			}
			continue
		}
		if !m4MatchesBase(*f, exists, hash, data) || entry.State == "verified" {
			reason := "destination conflict: " + f.Path
			m4WriteJournalHeld(req.StateDir, j, reason)
			return M4ReleaseReceipt{}, m4HeldError(reason)
		}
		if _, err := m4EnsureStage(req.StateDir, req.RunID, i, f); err != nil {
			reason := "staging unavailable: " + f.Path
			m4WriteJournalHeld(req.StateDir, j, reason)
			return M4ReleaseReceipt{}, m4HeldError(reason)
		}
		mode := os.FileMode(f.Mode)
		if mode == 0 {
			mode = 0o644
		}
		if err := m4SetStageMode(stagePath, mode); err != nil {
			reason := "staging mode failed: " + f.Path
			m4WriteJournalHeld(req.StateDir, j, reason)
			return M4ReleaseReceipt{}, m4HeldError(reason)
		}
		createOp := f.BaseHash == "" && !exists
		if createOp {
			entry.State = "writing"
		} else {
			entry.State = "replacing"
		}
		if err := m4WriteJournal(req.StateDir, j, false); err != nil {
			return M4ReleaseReceipt{}, err
		}
		parentRel := filepath.Dir(f.Path)
		pinIndex := -1
		for k := range j.Plan.Dirs {
			if j.Plan.Dirs[k].Path == parentRel {
				pinIndex = k
				break
			}
		}
		if pinIndex < 0 {
			reason := "destination directory pin missing: " + f.Path
			m4WriteJournalHeld(req.StateDir, j, reason)
			return M4ReleaseReceipt{}, m4HeldError(reason)
		}
		if !j.Plan.Dirs[pinIndex].Exists {
			current, err := m4OpenDirPin(root, parentRel)
			if err != nil || current.Exists {
				reason := "destination directory appeared unexpectedly: " + parentRel
				m4WriteJournalHeld(req.StateDir, j, reason)
				return M4ReleaseReceipt{}, m4HeldError(reason)
			}
		}
		parent, name, err := releaseParent(root, f.Path, true)
		if err != nil {
			reason := "destination parent unavailable: " + f.Path
			m4WriteJournalHeld(req.StateDir, j, reason)
			return M4ReleaseReceipt{}, m4HeldError(reason)
		}
		parentInfo, statErr := parent.Stat(".")
		if statErr != nil {
			_ = parent.Close()
			reason := "destination parent identity unavailable: " + f.Path
			m4WriteJournalHeld(req.StateDir, j, reason)
			return M4ReleaseReceipt{}, m4HeldError(reason)
		}
		parentDev, parentIno, devOK := m4StatIdentity(parentInfo)
		if !devOK || parentDev != stateDev {
			_ = parent.Close()
			m4WriteJournalHeld(req.StateDir, j, "destination filesystem differs from private staging")
			return M4ReleaseReceipt{}, ErrM4CrossDevice
		}
		if !j.Plan.Dirs[pinIndex].Exists {
			if err := m4AdoptCreatedDir(root, req.StateDir, j, parentRel); err != nil {
				_ = parent.Close()
				m4WriteJournalHeld(req.StateDir, j, err.Error())
				return M4ReleaseReceipt{}, m4HeldError(err.Error())
			}
		}
		pin := j.Plan.Dirs[pinIndex]
		if !pin.Exists || pin.Device != parentDev || pin.Inode != parentIno {
			_ = parent.Close()
			reason := "destination directory identity changed: " + parentRel
			m4WriteJournalHeld(req.StateDir, j, reason)
			return M4ReleaseReceipt{}, m4HeldError(reason)
		}
		parentFile, err := parent.Open(".")
		if err != nil {
			_ = parent.Close()
			reason := "destination directory unreadable: " + f.Path
			m4WriteJournalHeld(req.StateDir, j, reason)
			return M4ReleaseReceipt{}, m4HeldError(reason)
		}
		stateRoot, err := os.OpenRoot(req.StateDir)
		if err != nil {
			_ = parentFile.Close()
			_ = parent.Close()
			return M4ReleaseReceipt{}, err
		}
		stateFile, err := stateRoot.Open(".")
		if err != nil {
			_ = stateRoot.Close()
			_ = parentFile.Close()
			_ = parent.Close()
			return M4ReleaseReceipt{}, err
		}
		stageBase := filepath.Base(stagePath)
		writeErr := error(nil)
		if createOp {
			err = unix.Renameat2(int(stateFile.Fd()), stageBase, int(parentFile.Fd()), name, unix.RENAME_NOREPLACE)
			if errors.Is(err, syscall.EEXIST) {
				writeErr = ErrReleaseConflict
			} else if err != nil {
				writeErr = err
			}
		} else {
			err = unix.Renameat2(int(stateFile.Fd()), stageBase, int(parentFile.Fd()), name, unix.RENAME_EXCHANGE)
			if err != nil {
				writeErr = err
			}
			if writeErr == nil {
				oldHash, oldExists, hashErr := m4ReadStageHash(stagePath)
				if hashErr != nil || !oldExists || oldHash != f.BaseHash {
					_ = unix.Renameat2(int(stateFile.Fd()), stageBase, int(parentFile.Fd()), name, unix.RENAME_EXCHANGE)
					_ = syncReleaseDir(parent)
					writeErr = ErrReleaseConflict
				}
			}
		}
		if writeErr == nil {
			if err := syncReleaseDir(parent); err != nil {
				writeErr = err
			}
		}
		if writeErr == nil {
			readback, readHash, _, readErr := readReleaseFile(parent, name)
			if readErr != nil || !m4MatchesIntended(*f, readHash, readback) {
				writeErr = errors.New("target readback mismatch")
				if createOp {
					_ = unix.Unlinkat(int(parentFile.Fd()), name, 0)
					_ = syncReleaseDir(parent)
				} else {
					stageHash, exists, _ := m4ReadStageHash(stagePath)
					if exists && stageHash == f.BaseHash {
						// The original base is still at the stage path; put it back.
						_ = unix.Renameat2(int(stateFile.Fd()), stageBase, int(parentFile.Fd()), name, unix.RENAME_EXCHANGE)
						_ = syncReleaseDir(parent)
						_ = os.Remove(stagePath)
					}
				}
			}
		}
		if writeErr == nil && !createOp {
			_ = os.Remove(stagePath)
		}
		_ = stateFile.Close()
		_ = stateRoot.Close()
		_ = parentFile.Close()
		_ = parent.Close()
		if writeErr != nil {
			reason := "write failed or conflicted: " + f.Path
			m4WriteJournalHeld(req.StateDir, j, reason)
			if errors.Is(writeErr, syscall.EXDEV) {
				return M4ReleaseReceipt{}, ErrM4CrossDevice
			}
			return M4ReleaseReceipt{}, m4HeldError(reason)
		}
		entry.State = "verified"
		if err := m4WriteJournal(req.StateDir, j, false); err != nil {
			return M4ReleaseReceipt{}, err
		}
	}
	for _, f := range j.Plan.Files {
		data, hash, _, err := m4SnapshotTarget(root, f.Path)
		if err != nil || !m4MatchesIntended(f, hash, data) {
			reason := "final destination verification failed: " + f.Path
			m4WriteJournalHeld(req.StateDir, j, reason)
			return M4ReleaseReceipt{}, m4HeldError(reason)
		}
	}
	if err := m4CheckRoot(root, j.Plan.Pins); err != nil {
		m4WriteJournalHeld(req.StateDir, j, err.Error())
		return M4ReleaseReceipt{}, err
	}
	if err := m4CheckDirs(root, j.Plan.Dirs, true); err != nil {
		m4WriteJournalHeld(req.StateDir, j, err.Error())
		return M4ReleaseReceipt{}, err
	}
	if err := m4CheckListings(root, j.Plan, true); err != nil {
		m4WriteJournalHeld(req.StateDir, j, err.Error())
		return M4ReleaseReceipt{}, err
	}
	for i := range j.Plan.Files {
		stagePath := m4StagePath(req.StateDir, req.RunID, i)
		if _, err := os.Lstat(stagePath); err == nil {
			if err := os.Remove(stagePath); err != nil {
				return M4ReleaseReceipt{}, errors.New("could not remove private staging residue")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return M4ReleaseReceipt{}, err
		}
	}
	receipt := M4ReleaseReceipt{
		EnvironmentID: req.EnvironmentID, RunID: req.RunID, Edition: req.Edition,
		CampaignDir: req.CampaignDir, Number: req.Number, Title: j.Plan.Title,
		Files: make([]M4ReceiptFile, 0, len(j.Plan.Files)), Verified: true, Delivery: "none",
	}
	for i, f := range j.Plan.Files {
		receipt.Files = append(receipt.Files, M4ReceiptFile{
			Path: f.Path, Operation: f.Operation, BaseHash: f.BaseHash,
			IntendedHash: f.IntendedHash, State: j.Entries[i].State, Verified: j.Entries[i].State == "verified",
		})
	}
	j.Done = true
	j.Receipt = &receipt
	if err := m4WriteJournal(req.StateDir, j, false); err != nil {
		return M4ReleaseReceipt{}, err
	}
	return receipt, nil
}
