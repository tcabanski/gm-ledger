// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path ingest.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type CampaignSettings struct {
	Mode                string `json:"mode"`
	ObsidianFolder      string `json:"obsidianFolder"`
	GuildID             string `json:"guildId"`
	SchedulingChannelID string `json:"schedulingChannelId"`
	RecordingChannelID  string `json:"recordingChannelId"`
	NotesChannelID      string `json:"notesChannelId"`
	FoundryWorld        string `json:"foundryWorld"`
	FoundryPosting      bool   `json:"foundryPosting"`
	UpdateNextTitle     bool   `json:"updateNextTitle"`
	UpdateNextTeaser    bool   `json:"updateNextTeaser"`
	GenerateTeaser      *bool  `json:"generateTeaser,omitempty"`
	FixedTeaser         string `json:"fixedTeaser"`
	NotesDelivery       bool   `json:"notesDelivery"`
	PrepDelivery        bool   `json:"prepDelivery"`
	TitlePrefix         string `json:"titlePrefix"`
}
type CastMember struct {
	ID            string          `json:"id"`
	DiscordID     string          `json:"discordId"`
	DiscordName   string          `json:"discordName"`
	CharacterName string          `json:"characterName"`
	Companions    json.RawMessage `json:"companions"`
	IsGM          bool            `json:"isGm"`
	Retired       bool            `json:"retired"`
}
type RunData struct {
	LinkedCampaignID string           `json:"linkedCampaignId,omitempty"`
	LocalNext        string           `json:"localNext"`
	LocalRevision    int              `json:"localRevision"`
	Format           string           `json:"format,omitempty"`
	Dramatic         bool             `json:"dramatic,omitempty"`
	Settings         CampaignSettings `json:"settings"`
	WorkflowSettings json.RawMessage  `json:"workflowSettings,omitempty"`
	Rules            json.RawMessage  `json:"rules,omitempty"`
	Cast             []CastMember     `json:"cast"`
	StartsAt         string           `json:"startsAt"`
	Duration         int              `json:"duration"`
	DriveID          string           `json:"driveId"`
	DriveParent      string           `json:"driveParent"`
	DriveRevision    string           `json:"driveRevision"`
	LocalInbox       bool             `json:"localInbox"`
	ManualUpload     bool             `json:"manualUpload,omitempty"`
	AutoDraft        bool             `json:"autoDraft,omitempty"`
	SourceHash       string           `json:"sourceHash"`
	Context          string           `json:"context"`
	CastContext      []ContextNote    `json:"castContext,omitempty"`
	Aggregate        string           `json:"aggregate"`
	AggregateHash    string           `json:"aggregateHash"`
	Chronicle        *ChronicleBase   `json:"chronicle,omitempty"`
	Evidence         json.RawMessage  `json:"evidence"`
	Research         json.RawMessage  `json:"research,omitempty"`
	Memory           json.RawMessage  `json:"memory,omitempty"`
	Consulted        []ContextNote    `json:"consulted,omitempty"`
	Analysis         *wholeAnalysis   `json:"analysis,omitempty"`
	Outline          *outlineState    `json:"outline,omitempty"`
	EvidenceRetryEnd int              `json:"evidenceRetryEnd,omitempty"`
	Plan             json.RawMessage  `json:"plan"`
	Next             json.RawMessage  `json:"next"`
}

func runData(r Run) (RunData, error) {
	var d RunData
	if len(r.Internal) == 0 {
		return d, nil
	}
	e := json.Unmarshal(r.Internal, &d)
	return d, e
}
func setData(r *Run, d RunData) { r.Internal, _ = json.Marshal(d) }
func (a *App) archivePath(r Run) string {
	d, _ := runData(r)
	ext := d.Format
	if ext != ".srt" && ext != ".vtt" {
		ext = ".zip"
	}
	return filepath.Join(a.cfg.State, r.ID+ext)
}
func sourceView(s Source) SourceView {
	v := SourceView{Format: s.Format, Recording: s.Info.RecordingID, Voices: SpeakerLabels(s.Cues), Tracks: []TrackView{}, CueCount: len(s.Cues)}
	for _, t := range s.Info.Tracks {
		v.Tracks = append(v.Tracks, TrackView{t.Name, t.ID})
	}
	return v
}

func fileDigest(path string) (string, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return "", e
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func (a *App) verifySource(r Run) error {
	data, e := runData(r)
	if e != nil {
		return e
	}
	if data.SourceHash == "" {
		return nil
	}
	digest, e := fileDigest(a.archivePath(r))
	if e != nil || digest != data.SourceHash {
		return errors.New("Frozen source changed or unavailable")
	}
	return nil
}

func validateSourceMapping(r Run, s Source, mapping map[string]string) (map[string]Identity, error) {
	if len(mapping) == 0 || len(mapping) != len(SpeakerLabels(s.Cues)) {
		return nil, errors.New("Confirm every voice explicitly")
	}
	for _, cue := range s.Cues {
		if cue.Speaker == "" || mapping[cue.Speaker] == "" {
			return nil, errors.New("Every cue needs an explicitly mapped voice")
		}
	}
	tracks := map[string]bool{}
	for _, t := range s.Info.Tracks {
		if t.ID == "" || tracks[t.ID] {
			return nil, errors.New("Recorded track identity collision")
		}
		tracks[t.ID] = true
	}
	resolved, e := ResolveSpeakers(s, mapping)
	if e != nil || len(resolved) != len(mapping) {
		return nil, errors.New("Each voice must resolve to a recorded track")
	}
	used := map[string]bool{}
	for _, v := range resolved {
		if used[v.ID] {
			return nil, errors.New("Two voices map to the same account; resolve ambiguity first")
		}
		used[v.ID] = true
	}
	data, e := runData(r)
	if e != nil {
		return nil, e
	}
	if r.Standalone || (r.Private && data.LinkedCampaignID == "" && data.WorkflowSettings == nil) {
		return resolved, nil
	}
	roster := map[string]CastMember{}
	count := 0
	gm := false
	for _, m := range data.Cast {
		if m.Retired {
			continue
		}
		count++
		if !snowflake(m.DiscordID) {
			return nil, errors.New("Scheduler roster has an account without Discord ID")
		}
		if _, ok := roster[m.DiscordID]; ok {
			return nil, errors.New("Duplicate account in Scheduler roster")
		}
		roster[m.DiscordID] = m
	}
	for i, t := range s.Info.Tracks {
		if !snowflake(t.ID) || t.Name == "" {
			return nil, errors.New("Missing or invalid recorded track identity")
		}
		for _, prior := range s.Info.Tracks[:i] {
			if strings.EqualFold(strings.TrimSuffix(t.Name, "#0"), strings.TrimSuffix(prior.Name, "#0")) {
				return nil, errors.New("Recorded track identity collision; confirm recorded speakers")
			}
		}
		m, ok := roster[t.ID]
		if !ok {
			return nil, errors.New("Recorded track not in Scheduler roster")
		}
		gm = gm || (used[t.ID] && m.IsGM)
	}
	if !gm || len(used)*2 <= count {
		return nil, errors.New("GM and strict roster majority required")
	}
	return resolved, nil
}
func campaignPath(folder string) (string, error) {
	if folder == "" || !filepath.IsLocal(folder) || strings.Contains(folder, "\\") || filepath.Clean(folder) != folder || folder == "." {
		return "", errors.New("Invalid Scheduler vault folder")
	}
	return filepath.Join("RPG", "Campaigns", folder), nil
}
func (a *App) vaultContext(data *RunData) error {
	base, e := campaignPath(data.Settings.ObsidianFolder)
	if e != nil {
		return e
	}
	vault, e := filepath.Abs(a.cfg.Vault)
	if e != nil {
		return e
	}
	root, e := openReleaseVault(vault)
	if e != nil {
		return errors.New("Vault unavailable or contains a symlink")
	}
	defer root.Close()
	data.Chronicle, e = freezeChronicle(root, base)
	if e != nil {
		return e
	}
	var names []string
	for _, n := range []string{"Cast.md", "Glossary.md", "Corrections.md", "Campaign Corrections.md", "Boundaries.md", "Player Boundaries.md", "Campaign Corrections and Player Boundaries.md", "Session Notes.md"} {
		p := filepath.Join(base, n)
		if _, err := root.Stat(p); err == nil {
			names = append(names, p)
		} else if !os.IsNotExist(err) {
			return errors.New("Vault context inaccessible")
		}
	}
	notes, e := ReadVaultContext(a.cfg.Vault, names)
	if e != nil {
		return e
	}
	var b strings.Builder
	data.CastContext = nil
	for _, n := range notes {
		// All notes except history came from the explicit control allowlist above.
		if filepath.Base(n.Path) != "Session Notes.md" {
			data.CastContext = append(data.CastContext, n)
		}
		if filepath.Base(n.Path) == "Session Notes.md" {
			// Preserve the exact aggregate base, including CRLF and BOM, for release.
			raw, digest, err := snapshotReleaseFile(root, n.Path)
			normalized, textErr := sourceText(raw)
			if err != nil || digest == "" || textErr != nil || normalized != n.Text || len(raw) > MaxContextBytes {
				return errors.New("Session Notes.md changed while freezing context")
			}
			data.Aggregate, data.AggregateHash = string(raw), digest
			n.Text = data.Aggregate
		}
		b.WriteString("\n--- " + filepath.Base(n.Path) + " ---\n")
		b.WriteString(n.Text)
	}
	data.Context = b.String()
	return nil
}
