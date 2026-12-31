// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path library.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

const librarySchema = `
CREATE TABLE IF NOT EXISTS library_content(digest TEXT PRIMARY KEY, raw BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS library_material(key TEXT PRIMARY KEY, parts INTEGER NOT NULL);
CREATE VIRTUAL TABLE IF NOT EXISTS library_parts USING fts5(material UNINDEXED, locator UNINDEXED, heading, text, page UNINDEXED, start UNINDEXED, end UNINDEXED);
CREATE TABLE IF NOT EXISTS library_assignments(campaign TEXT NOT NULL,id TEXT NOT NULL,revision INTEGER NOT NULL,body BLOB NOT NULL,digest TEXT NOT NULL,material TEXT NOT NULL,PRIMARY KEY(campaign,id,revision));
CREATE TABLE IF NOT EXISTS library_memory(run TEXT PRIMARY KEY,campaign TEXT NOT NULL,number INTEGER NOT NULL,corrections TEXT NOT NULL,body BLOB NOT NULL);
`

const libraryMaxFile = maxPDFBytes
const libraryMaxIndexed = 256 << 20 // Includes existing generated cue indexes.

// Assignment metadata is versioned along with the immutable original and index.
type librarySource struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Revision       int    `json:"revision"`
	Role           string `json:"role"`
	Scope          string `json:"scope"`
	Description    string `json:"description"`
	Number         int    `json:"number"`
	Relation       string `json:"relation"`
	Target         string `json:"target"`
	Parts          int    `json:"parts"`
	Path           string `json:"path"`
	Restricted     string `json:"restricted,omitempty"`
	Retired        bool   `json:"retired,omitempty"`
	ReaderRevision string `json:"readerRevision,omitempty"`
	Size           int64  `json:"size,omitempty"`
	Device         uint64 `json:"device,omitempty"`
	Inode          uint64 `json:"inode,omitempty"`
}

type libraryEntry struct {
	librarySource
	Digest   string `json:"digest"`
	Material string `json:"material"`
}

type libraryHit struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Revision int    `json:"revision"`
	Locator  string `json:"locator"`
	Heading  string `json:"heading"`
	Text     string `json:"text"`
	Page     int    `json:"page"`
}

var libraryRoles = strings.Fields("adventure guide setting supplement adaptation ruling homebrew character hooks rules handout map method planning history transcript correction reference")

func playedRole(role string) bool { return role == "history" || role == "transcript" }

const libraryUnbounded = -1 // Catalog only; a run at session zero has no played predecessors.

func libraryEligible(s librarySource, before int) bool {
	if s.Retired || !slices.Contains([]string{"current", "previous", "reference"}, s.Scope) {
		return false
	}
	if slices.Contains([]string{"planning", "character", "hooks", "method"}, s.Role) {
		return false
	}
	if playedRole(s.Role) {
		return s.Number >= 0 && (before == libraryUnbounded || s.Number < before)
	}
	return s.Number == 0
}

func libraryName(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name && !strings.ContainsAny(name, "\\/") && len(name) <= 255 && !strings.ContainsFunc(name, unicode.IsControl)
}

func validateLibrarySource(s librarySource) error {
	if !libraryName(s.Name) || !slices.Contains(libraryRoles, s.Role) || !slices.Contains([]string{"current", "previous", "future", "reference", "disabled"}, s.Scope) || s.Number < 0 || s.Number > 100000 || (!playedRole(s.Role) && s.Number != 0) || (s.Role == "transcript" && s.Number == 0 && !legacyZeroTranscript(s.Name)) || len(s.Description) > 16384 || len(s.Restricted) > 16384 {
		return errors.New("Invalid source assignment")
	}
	if strings.EqualFold(s.Name, "Session Notes.md") && s.Role != "history" || strings.HasSuffix(strings.ToLower(s.Name), ".notes-transcript.md") && s.Role != "transcript" {
		return errors.New("History filename requires its played role")
	}
	if n, numbered := sourceSessionNumber(s.Name, s.Role); numbered && n != s.Number {
		return errPlayedNumberMismatch
	}
	if !slices.Contains([]string{"", "modifies", "supplements", "supersedes", "converts", "continues", "references"}, s.Relation) || (s.Relation == "") != (s.Target == "") || (s.Target != "" && s.Target == s.ID) {
		return errors.New("Invalid source relation")
	}
	return nil
}

type libraryQueryer interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

func libraryEntries(q libraryQueryer, campaign string) ([]libraryEntry, error) {
	rows, e := q.Query(`SELECT body,digest,material FROM library_assignments a WHERE campaign=? AND revision=(SELECT MAX(revision) FROM library_assignments b WHERE b.campaign=a.campaign AND b.id=a.id) ORDER BY id`, campaign)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []libraryEntry{}
	for rows.Next() {
		var s libraryEntry
		var body []byte
		if e = rows.Scan(&body, &s.Digest, &s.Material); e != nil {
			return nil, e
		}
		if e = json.Unmarshal(body, &s.librarySource); e != nil {
			return nil, e
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func libraryRevision(q libraryQueryer, campaign, id string, revision int) (libraryEntry, error) {
	var s libraryEntry
	var body []byte
	e := q.QueryRow(`SELECT body,digest,material FROM library_assignments WHERE campaign=? AND id=? AND (revision=? OR ?=0) ORDER BY revision DESC LIMIT 1`, campaign, id, revision, revision).Scan(&body, &s.Digest, &s.Material)
	if e == nil {
		e = json.Unmarshal(body, &s.librarySource)
	}
	return s, e
}

func libraryInsert(tx *sql.Tx, campaign string, s libraryEntry) error {
	if e := validateLibrarySource(s.librarySource); e != nil {
		return e
	}
	if s.Target != "" {
		seen := map[string]bool{s.ID: true}
		for id := s.Target; id != ""; {
			if seen[id] {
				return errors.New("Circular source relation")
			}
			seen[id] = true
			target, e := libraryRevision(tx, campaign, id, 0)
			if e != nil {
				return errors.New("Relation target is not assigned to this campaign")
			}
			id = target.Target
		}
	}
	b, e := json.Marshal(s.librarySource)
	if e != nil {
		return e
	}
	_, e = tx.Exec(`INSERT INTO library_assignments VALUES(?,?,?,?,?,?)`, campaign, s.ID, s.Revision, b, s.Digest, s.Material)
	return e
}

func libraryIndex(tx *sql.Tx, digest, material string, raw []byte, parts []SourcePart) error {
	pdf := bytes.HasPrefix(raw, []byte("%PDF-"))
	partLimit, indexLimit := 100000, libraryMaxIndexed
	if pdf {
		partLimit, indexLimit = maxPDFParts, maxPDFIndexed
	}
	if len(parts) == 0 || len(parts) > partLimit {
		return errors.New("No usable material or too many sections")
	}
	size := 0
	for _, p := range parts {
		size += len(p.Text) + len(p.Heading) + len(p.Locator)
		blankPDF := p.Text == "" && p.Page > 0 && p.Page <= maxSourcePages && p.Locator == fmt.Sprintf("page %d", p.Page) && pdf
		if size > indexLimit || p.Page < 0 || p.Page > maxSourcePages || p.Start < 0 || p.End < p.Start || (strings.TrimSpace(p.Text) == "" && !blankPDF) || strings.TrimSpace(p.Locator) == "" {
			return errors.New("Invalid or oversized indexed sections")
		}
	}
	if _, e := tx.Exec(`INSERT OR IGNORE INTO library_content VALUES(?,?)`, digest, raw); e != nil {
		return e
	}
	result, e := tx.Exec(`INSERT OR IGNORE INTO library_material VALUES(?,?)`, material, len(parts))
	if e != nil {
		return e
	}
	n, e := result.RowsAffected()
	if e != nil || n == 0 {
		return e
	}
	stmt, e := tx.Prepare(`INSERT INTO library_parts(material,locator,heading,text,page,start,end) VALUES(?,?,?,?,?,?,?)`)
	if e != nil {
		return e
	}
	defer stmt.Close()
	for _, p := range parts {
		if _, e = stmt.Exec(material, p.Locator, p.Heading, p.Text, p.Page, p.Start, p.End); e != nil {
			return e
		}
	}
	return nil
}

var errNoPlayedHistory = errors.New("No played sessions found; use a numbered played heading or recap file, with a Summary section for mixed notes")

// Bump when import readers change. Raw digests and frozen cue indexes are independent.
const initialLibraryReaderRevision = "r2"

var libraryReaderRevision = initialLibraryReaderRevision

// currentLibraryReaderRevision allows tests to simulate a reader upgrade through
// either exported resolver or library revision variable.
func currentLibraryReaderRevision() string {
	if M4SourceReaderRevision != initialLibraryReaderRevision && M4SourceReaderRevision != libraryReaderRevision {
		return M4SourceReaderRevision
	}
	if libraryReaderRevision != initialLibraryReaderRevision {
		return libraryReaderRevision
	}
	return libraryReaderRevision
}

func librarySuperseded(entries []libraryEntry, before int) map[string]bool {
	out := map[string]bool{}
	for _, s := range entries {
		if libraryEligible(s.librarySource, before) && s.Relation == "supersedes" {
			out[s.Target] = true
		}
	}
	return out
}
