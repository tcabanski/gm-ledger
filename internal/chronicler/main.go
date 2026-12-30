// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path main.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

type Config struct {
	Listen                  string                    `toml:"listen"`
	State                   string                    `toml:"state"`
	Vault                   string                    `toml:"vault"`
	Models                  string                    `toml:"models"`
	AppOrigin               string                    `toml:"app_origin"`
	DiscordClientID         string                    `toml:"discord_client_id"`
	DiscordClientSecretFile string                    `toml:"discord_client_secret_file"`
	AdminsFile              string                    `toml:"admins_file"`
	Timezone                string                    `toml:"timezone"`
	Nightly                 string                    `toml:"nightly"`
	Automation              bool                      `toml:"automation"`
	AutoPublish             bool                      `toml:"auto_publish"`
	AutoCampaigns           []string                  `toml:"auto_campaigns"`
	FirstManagedDate        string                    `toml:"first_managed_date"`
	TestMode                bool                      `toml:"test_mode"`
	SchedulerURL            string                    `toml:"scheduler_url"`
	SchedulerTokenFile      string                    `toml:"scheduler_token_file"`
	DiscordTokenFile        string                    `toml:"discord_token_file"`
	DriveFolder             string                    `toml:"drive_folder"`
	DriveClientFile         string                    `toml:"drive_client_file"`
	DriveTokenFile          string                    `toml:"drive_token_file"`
	LocalInbox              string                    `toml:"local_inbox"`
	LocalCampaigns          []string                  `toml:"local_campaigns"`
	TrashAfterDelivery      bool                      `toml:"trash_after_delivery"`
	FoundryURL              string                    `toml:"foundry_url"`
	FoundryTimezone         string                    `toml:"foundry_timezone"`
	ModelEndpoints          []string                  `toml:"model_endpoints"`
	ModelCredentials        map[string]string         `toml:"model_credentials"`
	ModelTokenizers         map[string]ModelTokenizer `toml:"model_tokenizers"`
}

type SourceView struct {
	Format    string      `json:"format"`
	Recording string      `json:"recording"`
	Voices    []string    `json:"voices"`
	Tracks    []TrackView `json:"tracks"`
	CueCount  int         `json:"cueCount"`
}
type TrackView struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}
type Document struct {
	Kind         string          `json:"kind"`
	Text         string          `json:"text"`
	Revision     int             `json:"revision"`
	State        string          `json:"state"`
	Used         int             `json:"used"`
	Max          int             `json:"max"`
	Findings     []string        `json:"findings"`
	Review       json.RawMessage `json:"review,omitempty"`
	History      []Candidate     `json:"history,omitempty"`
	Continuation bool            `json:"continuation,omitempty"`
}
type Candidate struct {
	Revision int    `json:"revision"`
	Text     string `json:"text"`
	State    string `json:"state"`
}
type Receipt struct {
	Destination string `json:"destination"`
	State       string `json:"state"`
	Detail      string `json:"detail"`
}
type Run struct {
	ID               string            `json:"id"`
	Campaign         string            `json:"campaign"`
	CampaignID       string            `json:"campaignId"`
	Slot             string            `json:"slot"`
	Date             string            `json:"date"`
	Number           int               `json:"number"`
	Status           string            `json:"status"`
	Reason           string            `json:"reason"`
	Version          int               `json:"version"`
	Source           SourceView        `json:"source"`
	Mapping          map[string]string `json:"mapping"`
	Documents        []Document        `json:"documents"`
	Receipts         []Receipt         `json:"receipts"`
	ModelRevision    string            `json:"modelRevision"`
	Approved         bool              `json:"approved"`
	Private          bool              `json:"private"`
	Standalone       bool              `json:"standalone"`
	Destination      string            `json:"destination"`
	Attempt          int               `json:"attempt"`
	Updated          string            `json:"updated"`
	OperatorAssisted bool              `json:"operatorAssisted"`
	CanRetryEvidence bool              `json:"canRetryEvidence"`
	CanStop          bool              `json:"canStop"`
	CanResume        bool              `json:"canResume"`
	ResumeBlocked    bool              `json:"resumeBlocked,omitempty"`
	StopResume       string            `json:"stopResume,omitempty"`
	StopUncertain    bool              `json:"stopUncertain,omitempty"`
	VariantProgress  []VariantProgress `json:"variantProgress,omitempty"`
	Internal         json.RawMessage   `json:"internal,omitempty"`
	branch           *variantBranch
}

type Event struct {
	Sequence int64        `json:"sequence"`
	Run      string       `json:"run"`
	At       string       `json:"at"`
	Stage    string       `json:"stage"`
	Detail   string       `json:"detail"`
	Review   *EventReview `json:"review,omitempty"`
}
type EventReview struct {
	Kind     string         `json:"kind"`
	Revision int            `json:"revision"`
	State    string         `json:"state"`
	Highest  string         `json:"highest"`
	Findings []EventFinding `json:"findings"`
}
type EventFinding struct {
	Severity    string `json:"severity"`
	Code        string `json:"code"`
	Description string `json:"description"`
}
type verdictDetail struct {
	Detail string       `json:"detail"`
	Review *EventReview `json:"review"`
}
type Action struct {
	Action    string            `json:"action"`
	Version   int               `json:"version"`
	ActionID  string            `json:"actionId"`
	Kind      string            `json:"kind"`
	Revision  int               `json:"revision"`
	Text      string            `json:"text"`
	Reason    string            `json:"reason"`
	Mapping   map[string]string `json:"mapping"`
	NextToken string            `json:"nextToken,omitempty"`
}
type App struct {
	cfg              Config
	db               *sql.DB
	clientSecret     string
	loc              *time.Location
	mu               sync.Mutex // serializes state transitions and admission, never remote calls
	scanning         bool
	active           map[string]bool
	liveActive       map[string]bool
	lock             *os.File
	progressMu       sync.Mutex
	progressPending  map[string]SchedulerProgress
	testModeOverride atomic.Pointer[bool]
	runContext       context.Context
}

const (
	testModeSettingKey   = "test_mode"
	testModeScanBusy     = "Wait for the current scan to finish before changing Test mode."
	testModeWorkBusy     = "Wait for in-progress session work or publication to finish before changing Test mode."
	testModeProgressBusy = "Wait for in-progress Scheduler progress updates to finish before changing Test mode."
)

// TOML supplies the bootstrap default. A saved runtime override takes precedence.
func (a *App) testModeEnabled() bool {
	if v := a.testModeOverride.Load(); v != nil {
		return *v
	}
	return a.cfg.TestMode
}

func (a *App) setTestModeOverride(v bool) {
	a.testModeOverride.Store(&v)
}

func (a *App) loadTestMode() error {
	var raw string
	err := a.db.QueryRow(`SELECT value FROM settings WHERE key=?`, testModeSettingKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	switch raw {
	case "true":
		a.setTestModeOverride(true)
	case "false":
		a.setTestModeOverride(false)
	default:
		log.Print("invalid stored test mode; failing closed with test mode enabled")
		a.setTestModeOverride(true)
	}
	return nil
}

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
func hash(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }
func stamp() string        { return time.Now().UTC().Format(time.RFC3339Nano) }
func openApp(c Config) (*App, error) {
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8080"
	}
	if c.Nightly == "" {
		c.Nightly = "03:00"
	}
	if c.Timezone == "" {
		c.Timezone = "UTC"
	}
	loc, e := time.LoadLocation(c.Timezone)
	if e != nil {
		return nil, errors.New("invalid timezone")
	}
	if _, e = time.Parse("15:04", c.Nightly); e != nil {
		return nil, errors.New("invalid nightly time")
	}
	if e = validateLocalConfig(c); e != nil {
		return nil, e
	}
	if e = validateModelTokenizers(c); e != nil {
		return nil, e
	}
	if c.Automation {
		if _, e = time.Parse("2006-01-02", c.FirstManagedDate); e != nil {
			return nil, errors.New("automation requires first_managed_date")
		}
	}
	if c.State == "" || c.Vault == "" || c.Models == "" {
		return nil, errors.New("state, vault and models paths required")
	}
	state, e := filepath.Abs(c.State)
	if e != nil {
		return nil, e
	}
	vault, e := filepath.Abs(c.Vault)
	if e != nil {
		return nil, e
	}
	if state == vault || strings.HasPrefix(state, vault+string(filepath.Separator)) || strings.HasPrefix(vault, state+string(filepath.Separator)) {
		return nil, errors.New("state and vault must be separate")
	}
	if e = os.MkdirAll(c.State, 0700); e != nil {
		return nil, e
	}
	if e = os.Chmod(c.State, 0700); e != nil {
		return nil, e
	}
	lock, e := os.OpenFile(filepath.Join(c.State, "instance.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if e = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		lock.Close()
		return nil, errors.New("Another Chronicler instance owns this state")
	}
	success := false
	defer func() {
		if !success {
			lock.Close()
		}
	}()
	db, e := sql.Open("sqlite", filepath.Join(c.State, "chronicler.sqlite"))
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	_, e = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA busy_timeout=5000;
 CREATE TABLE IF NOT EXISTS runs(id TEXT PRIMARY KEY, campaign TEXT NOT NULL, slot TEXT NOT NULL, body BLOB NOT NULL, UNIQUE(campaign,slot));
 CREATE TABLE IF NOT EXISTS events(sequence INTEGER PRIMARY KEY AUTOINCREMENT,run TEXT NOT NULL,at TEXT NOT NULL,stage TEXT NOT NULL,detail TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS actions(id TEXT PRIMARY KEY,run TEXT NOT NULL,body_hash TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS settings(key TEXT PRIMARY KEY,value TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS local_campaigns(id TEXT PRIMARY KEY,name TEXT NOT NULL COLLATE NOCASE UNIQUE,folder TEXT NOT NULL COLLATE NOCASE UNIQUE,body BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS model_versions(revision TEXT PRIMARY KEY,body BLOB NOT NULL,created TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS model_bindings(revision TEXT NOT NULL,endpoint TEXT NOT NULL,ref_hash TEXT NOT NULL,PRIMARY KEY(revision,endpoint,ref_hash));` + librarySchema)
	if e != nil {
		db.Close()
		return nil, e
	}
	a := &App{cfg: c, db: db, loc: loc, active: map[string]bool{}, lock: lock}
	if e = a.loadTestMode(); e != nil {
		db.Close()
		return nil, e
	}
	if _, _, e = a.currentModels(); e != nil {
		db.Close()
		return nil, e
	}
	runs, e := a.runs()
	if e != nil {
		db.Close()
		return nil, e
	}
	for i := range runs {
		r := &runs[i]
		if r.Status == "stopping" {
			r.Status, r.Reason = "stopped", stopUncertainReason
			r.StopUncertain, r.StopResume = true, ""
			if e = a.save(r, "stopped", r.Reason); e != nil {
				db.Close()
				return nil, e
			}
			continue
		}
		if r.Status == "running" || r.Status == "releasing" {
			// Research boundaries and the final verified ledger have no in-flight request.
			if r.Status == "running" && len(r.Documents) == 0 && !unknownReceipt(*r) && !hasEffects(*r) && !r.Approved {
				data, err := runData(*r)
				if err == nil && data.Analysis != nil && (data.Analysis.Complete || data.Analysis.ResearchResume) {
					if data.Outline != nil && data.Outline.Status == "held" && data.Outline.Accepted == nil {
						r.Status, r.Reason = "held", "Outline held"
						if e = a.save(r, "outline held", r.Reason); e != nil {
							db.Close()
							return nil, e
						}
						continue
					}
					if outlineReady(data) {
						models, modelErr := a.pinnedModelSettings(*r)
						if modelErr == nil {
							models = a.withRunContext(models)
						}
						if cues, err := a.cues(*r); err == nil && modelErr == nil && models.Verifier != nil && (finishedAnalysis(data, cues) || data.Analysis.canResumeResearch(cues)) {
							r.Status, r.Reason = "ready", "Verified analysis saved; explicitly generate to continue with drafting"
							if data.Analysis.ResearchResume {
								r.Reason = "Private research checkpoint saved; explicitly generate to continue"
							}
							if e = a.save(r, "checkpoint", r.Reason); e != nil {
								db.Close()
								return nil, e
							}
							continue
						}
					}
				}
			}
			r.Status = "interrupted"
			r.Reason = "Service stopped during work. Review checkpoint before continuing; uncertain requests are not repeated."
			if e = a.save(r, "interrupted", r.Reason); e != nil {
				db.Close()
				return nil, e
			}
		}
	}
	success = true
	return a, nil
}
func (a *App) close() { a.db.Close(); a.lock.Close() }
func (a *App) load(id string) (Run, error) {
	var b []byte
	e := a.db.QueryRow(`SELECT body FROM runs WHERE id=?`, id).Scan(&b)
	var r Run
	if e == nil {
		e = json.Unmarshal(b, &r)
	}
	return r, e
}
func (a *App) runs() ([]Run, error) {
	rows, e := a.db.Query(`SELECT body FROM runs ORDER BY rowid DESC`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		var b []byte
		var r Run
		if e = rows.Scan(&b); e != nil {
			return nil, e
		}
		if e = json.Unmarshal(b, &r); e != nil {
			return nil, e
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
func (a *App) saveTx(tx *sql.Tx, r *Run, stage, detail string) error {
	if r.branch == nil {
		syncVariantProgress(r)
	}
	r.Version++
	r.Updated = stamp()
	persisted := *r
	persisted.ResumeBlocked = false
	b, e := json.Marshal(&persisted)
	if e != nil {
		return e
	}
	if _, e = tx.Exec(`INSERT INTO runs(id,campaign,slot,body) VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET body=excluded.body`, r.ID, r.CampaignID, r.Slot, b); e != nil {
		return e
	}
	_, e = tx.Exec(`INSERT INTO events(run,at,stage,detail) VALUES(?,?,?,?)`, r.ID, r.Updated, stage, detail)
	return e
}
func (a *App) save(r *Run, stage, detail string) error {
	tx, e := a.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = a.saveTx(tx, r, stage, detail); e != nil {
		return e
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	a.queueProgress(*r, stage)
	return nil
}
func (a *App) event(run, stage, detail string) {
	if _, e := a.db.Exec(`INSERT INTO events(run,at,stage,detail) VALUES(?,?,?,?)`, run, stamp(), stage, detail); e != nil {
		log.Print("failed to store event")
	}
}
func (a *App) currentModels() ([]byte, string, error) {
	b, e := os.ReadFile(a.cfg.Models)
	if e != nil {
		return nil, "", errors.New("model file unavailable")
	}
	if len(b) > 64<<10 {
		return nil, "", errors.New("model file too large")
	}
	if validateModelText(b, a.cfg) != nil {
		return nil, "", errors.New("Model configuration or installation allowlist invalid")
	}
	rev := hash(b)
	tier, _ := hasTierConfig(b)
	role, _ := hasRoleConfig(b)
	structured := tier || role
	var bindings []modelBinding
	var tierDoc *modelDocument
	if structured {
		doc, err := decodeModelTextForConfig(b, a.cfg)
		if err != nil {
			return nil, "", err
		}
		tierDoc = doc
		bindings = modelBindings(doc)
	}
	tx, e := a.db.Begin()
	if e != nil {
		return b, rev, e
	}
	defer tx.Rollback()
	res, e := tx.Exec(`INSERT OR IGNORE INTO model_versions VALUES(?,?,?)`, rev, b, stamp())
	if e != nil {
		return b, rev, e
	}
	inserted, e := res.RowsAffected()
	if e != nil {
		return b, rev, e
	}
	if inserted > 0 {
		for _, binding := range bindings {
			if _, e = tx.Exec(`INSERT INTO model_bindings VALUES(?,?,?)`, rev, binding.endpoint, binding.refHash); e != nil {
				return b, rev, e
			}
		}
	} else if structured {
		rows, e := tx.Query(`SELECT endpoint,ref_hash FROM model_bindings WHERE revision=?`, rev)
		if e != nil {
			return nil, "", e
		}
		actual := map[modelBinding]bool{}
		for rows.Next() {
			var v modelBinding
			if e = rows.Scan(&v.endpoint, &v.refHash); e != nil {
				rows.Close()
				return nil, "", e
			}
			actual[v] = true
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return nil, "", e
		}
		matched := bindingsMatch(actual, bindings)
		if !matched && tier && !tierHasExplicitConnections(tierDoc.Tier) {
			matched = bindingsMatch(actual, routeOnlyModelBindings(tierDoc))
		}
		if !matched {
			return nil, "", errors.New("Model revision credential bindings differ from installed selection")
		}
	}
	if e = tx.Commit(); e != nil {
		return b, rev, e
	}
	return b, rev, nil
}
func (a *App) resumable(r Run) bool {
	if r.Status != "stopped" || r.Approved || r.StopUncertain || r.ResumeBlocked || hasEffects(r) || unknownReceipt(r) {
		return false
	}
	if a.testModeEnabled() && !r.Private {
		return false
	}
	data, err := runData(r)
	if err != nil {
		return false
	}
	if data.Outline != nil && data.Outline.InFlight {
		return false
	}
	if s := data.Analysis; s != nil && !s.Complete {
		if !s.ResearchResume || len(s.Batches) == 0 || len(s.VerifiedRanges) != 0 || s.ResearchReady != (len(s.ResearchFollowUp) != 0) {
			return false
		}
		cues, err := a.cues(r)
		if err != nil || !s.canResumeResearch(cues) {
			return false
		}
	}
	for _, d := range r.Documents {
		if d.State == "drafting" {
			return false
		}
	}
	for _, p := range r.VariantProgress {
		if p.State == "uncertain" || p.State == "drafting" {
			return false
		}
	}
	return true
}
