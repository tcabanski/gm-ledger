// SPDX-License-Identifier: GPL-3.0-or-later
// Review decision and cue resolution adapted from gm-chronicler models.go,
// commit 715edf30b9118df47958f99628a29ee92d3ecf08.

package editorial

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxDraftBytes               = 8 << 10
	maxPreviewDraftBytes        = 48 << 10
	maxPreviewFindingBytes      = 8 << 10
	MaxPreviewEvidenceFacts     = 12
	MaxPreviewEvidenceTextBytes = 512
	MaxPreviewEvidenceCues      = 16
	MaxPreviewEvidenceCueID     = 1_000_000_000
	MaxPreviewEvidenceCoverage  = 1_000_000
	MaxPreviewEvidenceOmitted   = 1_000_000
)

type CastMember struct {
	Character string `json:"character"`
	DiscordID string `json:"discordID"`
	IsGM      bool   `json:"isGM"`
}

type Input struct {
	GMID               string              `json:"gmID"`
	GuildID            string              `json:"guildID"`
	RecordingChannelID string              `json:"recordingChannelID"`
	FolderID           string              `json:"folderID,omitempty"`
	Start              time.Time           `json:"start"`
	DurationMinutes    int                 `json:"durationMinutes"`
	Cast               []CastMember        `json:"cast"`
	Mode               string              `json:"mode,omitempty"`
	CampaignID         string              `json:"campaignID,omitempty"`
	Campaign           string              `json:"campaign,omitempty"`
	SlotID             string              `json:"slotID,omitempty"`
	Timezone           string              `json:"timezone,omitempty"`
	Number             int                 `json:"number,omitempty"`
	Recording          *RecordingSelection `json:"recording,omitempty"`
	GenerateTeaser     *bool               `json:"generateTeaser,omitempty"`
	FixedTeaser        string              `json:"fixedTeaser,omitempty"`
}

func (in *Input) UnmarshalJSON(data []byte) error {
	type plain Input
	var value plain
	if err := strictJSON(string(data), &value); err != nil {
		return err
	}
	if value.Number < 0 || (value.Mode != "" && value.Mode != "model") {
		return errors.New("invalid input")
	}
	*in = Input(value)
	return nil
}

type Citation struct {
	Cue   int    `json:"cue"`
	Quote string `json:"quote"`
}

type FindingCode string

type ReviewFinding struct {
	Severity    string      `json:"severity"`
	Code        FindingCode `json:"code"`
	Description string      `json:"description"`
	Verified    bool        `json:"verified"`
	Citations   []Citation  `json:"citations"`
}

type Review struct {
	Verdict  string          `json:"verdict"`
	Findings []ReviewFinding `json:"findings"`
}

type PreviewDocument struct {
	Kind     string `json:"kind"`
	Draft    string `json:"draft"`
	State    string `json:"state"`
	Revision int    `json:"revision"`
	Review   Review `json:"review"`
}

type PreviewEvidenceFact struct {
	Text string `json:"text"`
	Cues []int  `json:"cues"`
}

type PreviewEvidenceCoverage struct {
	Total    int `json:"total"`
	Evidence int `json:"evidence"`
	NoEvent  int `json:"noEvent"`
	Recap    int `json:"recap"`
}

type PreviewEvidence struct {
	Facts     []PreviewEvidenceFact   `json:"facts"`
	Coverage  PreviewEvidenceCoverage `json:"coverage"`
	Omitted   int                     `json:"omitted"`
	Truncated bool                    `json:"truncated"`
}

func (fact *PreviewEvidenceFact) UnmarshalJSON(data []byte) error {
	type plain PreviewEvidenceFact
	var value plain
	if err := strictJSON(string(data), &value); err != nil {
		return err
	}
	*fact = PreviewEvidenceFact(value)
	return nil
}

func (coverage *PreviewEvidenceCoverage) UnmarshalJSON(data []byte) error {
	type plain PreviewEvidenceCoverage
	var value plain
	if err := strictJSON(string(data), &value); err != nil {
		return err
	}
	*coverage = PreviewEvidenceCoverage(value)
	return nil
}

func (evidence *PreviewEvidence) UnmarshalJSON(data []byte) error {
	type plain PreviewEvidence
	var value plain
	if err := strictJSON(string(data), &value); err != nil {
		return err
	}
	*evidence = PreviewEvidence(value)
	return nil
}

type Edition struct {
	Draft     string            `json:"draft"`
	Review    Review            `json:"review"`
	Revision  int               `json:"revision"`
	Documents []PreviewDocument `json:"documents,omitempty"`
	Evidence  *PreviewEvidence  `json:"evidence,omitempty"`
}

func (edition *Edition) UnmarshalJSON(data []byte) error {
	type plain Edition
	var value plain
	if err := strictJSON(string(data), &value); err != nil {
		return err
	}
	if value.Evidence != nil && len(value.Documents) == 0 {
		return errors.New("invalid edition")
	}
	*edition = Edition(value)
	return nil
}

func ValidPreviewEvidence(evidence *PreviewEvidence) bool {
	if evidence == nil || evidence.Facts == nil || len(evidence.Facts) > MaxPreviewEvidenceFacts {
		return false
	}
	if evidence.Omitted < 0 || evidence.Omitted > MaxPreviewEvidenceOmitted ||
		evidence.Omitted > 0 && !evidence.Truncated {
		return false
	}
	coverage := evidence.Coverage
	if coverage.Total < 0 || coverage.Total > MaxPreviewEvidenceCoverage ||
		coverage.Evidence < 0 || coverage.NoEvent < 0 || coverage.Recap < 0 ||
		coverage.Evidence > MaxPreviewEvidenceCoverage ||
		coverage.NoEvent > MaxPreviewEvidenceCoverage ||
		coverage.Recap > MaxPreviewEvidenceCoverage ||
		coverage.Evidence+coverage.NoEvent+coverage.Recap != coverage.Total {
		return false
	}
	for _, fact := range evidence.Facts {
		if fact.Text == "" || strings.TrimSpace(fact.Text) != fact.Text ||
			!utf8.ValidString(fact.Text) || len(fact.Text) > MaxPreviewEvidenceTextBytes ||
			strings.IndexFunc(fact.Text, func(r rune) bool { return r < 0x20 || (r >= 0x7f && r <= 0x9f) }) >= 0 {
			return false
		}
		if fact.Cues == nil || len(fact.Cues) == 0 || len(fact.Cues) > MaxPreviewEvidenceCues {
			return false
		}
		seen := make(map[int]bool, len(fact.Cues))
		for _, cue := range fact.Cues {
			if cue <= 0 || cue > MaxPreviewEvidenceCueID || seen[cue] {
				return false
			}
			seen[cue] = true
		}
	}
	return true
}

func ValidPreviewEdition(edition *Edition) bool {
	if edition == nil {
		return false
	}
	if len(edition.Documents) == 0 {
		return edition.Evidence == nil &&
			edition.Revision == 1 &&
			strings.TrimSpace(edition.Draft) != "" &&
			utf8.ValidString(edition.Draft) &&
			len(edition.Draft) <= MaxDraftBytes &&
			edition.Review.Verdict == "clean" &&
			edition.Review.Findings != nil &&
			len(edition.Review.Findings) == 0
	}
	if edition.Draft != "" || edition.Revision != 0 ||
		edition.Review.Verdict != "" || len(edition.Review.Findings) != 0 {
		return false
	}
	if edition.Evidence != nil && !ValidPreviewEvidence(edition.Evidence) {
		return false
	}
	if len(edition.Documents) != 6 && len(edition.Documents) != 5 {
		return false
	}
	seen := make(map[string]bool, len(edition.Documents))
	for _, doc := range edition.Documents {
		if !supportedPreviewKind(doc.Kind) || seen[doc.Kind] {
			return false
		}
		seen[doc.Kind] = true
		if doc.Revision <= 0 ||
			strings.TrimSpace(doc.Draft) == "" ||
			!utf8.ValidString(doc.Draft) ||
			len(doc.Draft) > maxPreviewDraftBytes {
			return false
		}
		switch doc.State {
		case "accepted", "accepted with warnings":
		case "held":
			if doc.Kind == "full" {
				return false
			}
		default:
			return false
		}
		if !validPreviewReview(doc.Review) {
			return false
		}
	}
	if len(edition.Documents) == 6 {
		return true
	}
	return !seen["teaser"]
}

func supportedPreviewKind(kind string) bool {
	switch kind {
	case "full", "dramatic", "snarky", "limerick", "campaign so far", "teaser":
		return true
	}
	return false
}

func validPreviewReview(review Review) bool {
	switch review.Verdict {
	case "clean", "suggestion", "minor", "major", "critical", "hold":
	default:
		return false
	}
	if review.Findings == nil {
		return false
	}
	highest := "clean"
	rank := map[string]int{"clean": 0, "suggestion": 1, "minor": 2, "major": 3, "critical": 4}
	for _, finding := range review.Findings {
		if strings.TrimSpace(finding.Description) == "" ||
			!utf8.ValidString(finding.Description) ||
			len(finding.Description) > maxPreviewFindingBytes ||
			len(finding.Citations) != 0 {
			return false
		}
		protected, ok := previewFindingCode(finding.Code)
		if !ok {
			return false
		}
		switch finding.Severity {
		case "suggestion", "minor", "major", "critical":
		default:
			return false
		}
		if protected && finding.Severity != "major" {
			return false
		}
		if rank[finding.Severity] > rank[highest] {
			highest = finding.Severity
		}
	}
	if review.Verdict == "suggestion" && highest != "suggestion" {
		return false
	}
	if len(review.Findings) != 0 && review.Verdict != "hold" && rank[review.Verdict] != rank[highest] {
		return false
	}
	return true
}

func previewFindingCode(code FindingCode) (bool, bool) {
	switch code {
	case "fact", "omission", "writing", "voice", "format",
		"spelling", "punctuation", "grammar", "formatting", "style":
		return false, true
	case "privacy", "spoiler", "boundary", "safety", "personal_info", "secret", "mechanical":
		return true, true
	}
	return false, false
}

type dialogueTurn struct {
	Cue     int    `json:"cue"`
	Speaker string `json:"speaker"`
	Text    string `json:"text"`
}

func Run(data []byte, in Input) (Edition, error) {
	if in.Number < 0 || (in.Mode != "" && in.Mode != "model") {
		return Edition{}, errors.New("invalid input")
	}
	source, err := ParseSource(data, "zip")
	if err != nil {
		return Edition{}, err
	}
	dialogue, err := admit(source, in)
	if err != nil {
		return Edition{}, err
	}
	draft, err := writerFunc(dialogue)
	if err != nil {
		return Edition{}, err
	}
	if strings.TrimSpace(draft) == "" {
		return Edition{}, errors.New("empty draft")
	}
	if len(draft) > MaxDraftBytes {
		return Edition{}, errors.New("draft exceeds size limit")
	}
	wire := reviewerFunc(dialogue, draft)
	encoded, err := json.Marshal(wire)
	if err != nil {
		return Edition{}, errors.New("cannot encode review")
	}
	known := make(map[int][]string, len(dialogue))
	full := make(map[int]bool, len(dialogue))
	for _, turn := range dialogue {
		if known[turn.Cue] != nil {
			return Edition{}, errors.New("duplicate dialogue cue")
		}
		known[turn.Cue] = []string{turn.Text}
		full[turn.Cue] = true
	}
	review, err := parseReview(string(encoded), known, full)
	if err != nil {
		return Edition{}, err
	}
	decision, err := EvaluateReview(review)
	if err != nil {
		return Edition{}, err
	}
	if decision != ReviewAccept || review.Verdict != "clean" || len(review.Findings) != 0 {
		return Edition{}, errors.New("review not ready")
	}
	return Edition{Draft: draft, Review: review, Revision: 1}, nil
}

type captionLabel = string
type numericDiscordID = string

func admit(source Source, in Input) ([]dialogueTurn, error) {
	return admitWithConfirmedMapping(source, in, nil)
}

func admitWithConfirmedMapping(source Source, in Input, confirmed map[captionLabel]numericDiscordID) ([]dialogueTurn, error) {
	if len(in.Cast) == 0 {
		return nil, errors.New("active cast is required")
	}
	if in.DurationMinutes < 1 || in.DurationMinutes > 1440 {
		return nil, errors.New("invalid session duration")
	}
	if in.Start.IsZero() {
		return nil, errors.New("invalid session start")
	}
	if !numericID(in.GMID) {
		return nil, errors.New("invalid GM ID")
	}
	if !numericID(in.GuildID) {
		return nil, errors.New("invalid guild ID")
	}
	if !numericID(in.RecordingChannelID) {
		return nil, errors.New("invalid recording channel ID")
	}
	if source.Info.Guild.ID != in.GuildID {
		return nil, errors.New("recording guild mismatch")
	}
	if source.Info.Channel.ID != in.RecordingChannelID {
		return nil, errors.New("recording channel mismatch")
	}
	castByID := make(map[string]CastMember, len(in.Cast))
	gmCount := 0
	for _, member := range in.Cast {
		if strings.TrimSpace(member.Character) == "" {
			return nil, errors.New("invalid cast character name")
		}
		if !numericID(member.DiscordID) {
			return nil, errors.New("invalid cast Discord ID")
		}
		if _, duplicate := castByID[member.DiscordID]; duplicate {
			return nil, errors.New("duplicate cast Discord ID")
		}
		if member.IsGM {
			gmCount++
			if member.DiscordID != in.GMID {
				return nil, errors.New("GM ID does not match GM cast member")
			}
		}
		castByID[member.DiscordID] = member
	}
	if gmCount != 1 {
		return nil, errors.New("expected exactly one active GM")
	}
	trackIDs := make(map[string]bool, len(source.Info.Tracks))
	for _, track := range source.Info.Tracks {
		if !numericID(track.ID) {
			return nil, errors.New("invalid track ID")
		}
		if trackIDs[track.ID] {
			return nil, errors.New("duplicate track ID")
		}
		if _, ok := castByID[track.ID]; !ok {
			return nil, errors.New("track does not match active cast")
		}
		trackIDs[track.ID] = true
	}
	if len(source.Cues) == 0 {
		return nil, errors.New("no transcript cues")
	}
	labels := SpeakerLabels(source.Cues)
	if len(labels) == 0 {
		return nil, errors.New("no speakers found")
	}
	if len(confirmed) != 0 {
		natural, err := ResolveSpeakers(source, nil)
		if err != nil {
			return nil, err
		}
		for _, label := range labels {
			id, ok := confirmed[label]
			if !ok {
				return nil, errors.New("speaker mapping missing label")
			}
			if match, ok := natural[label]; ok && match.ID != id {
				return nil, errors.New("speaker mapping conflicts with track match")
			}
		}
	}
	resolved, err := ResolveSpeakers(source, confirmed)
	if err != nil {
		return nil, err
	}
	labelID := make(map[string]string, len(labels))
	labelByID := make(map[string]string, len(labels))
	for _, label := range labels {
		track, ok := resolved[label]
		if !ok || !trackIDs[track.ID] {
			return nil, errors.New("unknown speaker label")
		}
		if _, duplicate := labelByID[track.ID]; duplicate {
			return nil, errors.New("duplicate speaker mapping")
		}
		labelByID[track.ID] = label
		labelID[label] = track.ID
	}
	spoke := make(map[string]bool)
	seenCues := make(map[int]bool)
	dialogue := make([]dialogueTurn, 0, len(source.Cues))
	for i, cue := range source.Cues {
		if cue.Speaker == "" {
			return nil, fmt.Errorf("cue %d has unknown speaker", i+1)
		}
		id, ok := labelID[cue.Speaker]
		if !ok {
			return nil, fmt.Errorf("cue %d has unknown speaker", i+1)
		}
		if strings.TrimSpace(cue.Text) == "" {
			return nil, fmt.Errorf("cue %d has empty text", i+1)
		}
		member := castByID[id]
		number, err := strconv.Atoi(cue.Number)
		if err != nil || number <= 0 || seenCues[number] {
			return nil, fmt.Errorf("invalid source cue number at cue %d", i+1)
		}
		seenCues[number] = true
		spoke[id] = true
		dialogue = append(dialogue, dialogueTurn{Cue: number, Speaker: member.Character, Text: cue.Text})
	}
	if !spoke[in.GMID] {
		return nil, errors.New("GM did not speak")
	}
	players, speakingPlayers := 0, 0
	for _, member := range in.Cast {
		if member.IsGM {
			continue
		}
		players++
		if spoke[member.DiscordID] {
			speakingPlayers++
		}
	}
	if players == 0 || speakingPlayers*2 <= players {
		return nil, errors.New("strict majority of players must speak")
	}
	startDelta := source.Info.StartTime.Sub(in.Start)
	if startDelta < -30*time.Minute || startDelta > 30*time.Minute {
		return nil, errors.New("recording start outside allowed window")
	}
	var maxEnd time.Duration
	for _, cue := range source.Cues {
		if cue.End > maxEnd {
			maxEnd = cue.End
		}
	}
	duration := time.Duration(in.DurationMinutes) * time.Minute
	if maxEnd < duration-startDelta-90*time.Minute || maxEnd > duration-startDelta+120*time.Minute {
		return nil, errors.New("last cue end outside allowed window")
	}
	return dialogue, nil
}

func numericID(id string) bool {
	if id == "" {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}

func fakeWriter(dialogue []dialogueTurn) (string, error) {
	var b strings.Builder
	b.WriteString("Session recap\n")
	for _, turn := range dialogue {
		fmt.Fprintf(&b, "[%d] %s: %s\n", turn.Cue, turn.Speaker, turn.Text)
		if b.Len() > MaxDraftBytes {
			return "", errors.New("draft exceeds size limit")
		}
	}
	return b.String(), nil
}

func wireFinding(severity string, code FindingCode, description string, cues ...int) reviewWireFinding {
	verified := true
	finding := reviewWireFinding{
		Severity:    severity,
		Code:        code,
		Description: description,
		Verified:    &verified,
		Citations:   []reviewWireCitation{},
	}
	for _, cue := range cues {
		finding.Citations = append(finding.Citations, reviewWireCitation{Cue: cue})
	}
	return finding
}

func fakeReviewer(dialogue []dialogueTurn, draft string) reviewWire {
	if strings.TrimSpace(draft) == "" {
		return reviewWire{
			Verdict:  "major",
			Findings: []reviewWireFinding{wireFinding("major", "safety", "draft is empty")},
		}
	}
	for _, turn := range dialogue {
		expected := fmt.Sprintf("[%d] %s: %s", turn.Cue, turn.Speaker, turn.Text)
		if !strings.Contains(draft, expected) {
			return reviewWire{
				Verdict: "major",
				Findings: []reviewWireFinding{
					wireFinding("major", "fact", fmt.Sprintf("mapped dialogue cue %d is missing from the draft", turn.Cue), turn.Cue),
				},
			}
		}
	}
	return reviewWire{Verdict: "clean", Findings: []reviewWireFinding{}}
}

var (
	writerFunc   = fakeWriter
	reviewerFunc = fakeReviewer
)

type reviewWireCitation struct {
	Cue int `json:"cue"`
}

type reviewWireFinding struct {
	Severity    string               `json:"severity"`
	Code        FindingCode          `json:"code"`
	Description string               `json:"description"`
	Verified    *bool                `json:"verified"`
	Citations   []reviewWireCitation `json:"citations"`
}

type reviewWire struct {
	Verdict  string              `json:"verdict"`
	Findings []reviewWireFinding `json:"findings"`
}

type ReviewDecision string

const (
	ReviewAccept  ReviewDecision = "accept"
	ReviewRewrite ReviewDecision = "rewrite"
)

type findingClass uint8

const (
	ordinaryFinding findingClass = iota
	protectedReviewFinding
)

const (
	findingFact   FindingCode = "fact"
	findingSafety FindingCode = "safety"
)

func (code FindingCode) classification() (findingClass, bool) {
	switch code {
	case findingFact:
		return ordinaryFinding, true
	case findingSafety:
		return protectedReviewFinding, true
	}
	return 0, false
}

var errFindingCode = errors.New("invalid finding code")

func EvaluateReview(review Review) (ReviewDecision, error) {
	if review.Findings == nil {
		return ReviewRewrite, errors.New("review findings missing")
	}
	verdict := "clean"
	decision := ReviewAccept
	for _, finding := range review.Findings {
		class, allowed := finding.Code.classification()
		if !allowed {
			return ReviewRewrite, errFindingCode
		}
		if class == protectedReviewFinding && finding.Severity != "major" {
			return ReviewRewrite, errFindingCode
		}
		if strings.TrimSpace(finding.Description) == "" || finding.Citations == nil {
			return ReviewRewrite, errors.New("incomplete review finding")
		}
		switch finding.Severity {
		case "major":
			verdict = "major"
			decision = ReviewRewrite
		case "suggestion":
			return ReviewRewrite, errors.New("invalid suggestion finding")
		case "minor":
			if verdict != "major" {
				verdict = "minor"
			}
			decision = ReviewRewrite
		default:
			return ReviewRewrite, errors.New("unknown finding severity")
		}
	}
	if verdict != review.Verdict {
		return ReviewRewrite, errors.New("inconsistent review verdict")
	}
	if len(review.Findings) != 0 {
		decision = ReviewRewrite
	}
	return decision, nil
}

func resolveReviewCitation(cue int, known map[int][]string, full map[int]bool) (string, string) {
	if len(full) != 0 {
		if !full[cue] {
			return "", "unknown"
		}
		sources := known[cue]
		if len(sources) == 0 || strings.TrimSpace(sources[0]) == "" {
			return "", "invalid"
		}
		return sources[0], ""
	}
	sources, exists := known[cue]
	if !exists {
		return "", "unknown"
	}
	for _, quote := range sources {
		if strings.TrimSpace(quote) != "" {
			return quote, ""
		}
	}
	return "", "invalid"
}

func parseReview(text string, known map[int][]string, full map[int]bool) (Review, error) {
	body := text
	if line, rest, ok := strings.Cut(text, "\n"); ok && (strings.EqualFold(strings.TrimSpace(line), "```json") || strings.TrimSpace(line) == "```") {
		if end := strings.LastIndex(rest, "\n"); end >= 0 && strings.TrimSpace(rest[end+1:]) == "```" {
			body = strings.TrimSpace(rest[:end])
		}
	}
	var wire reviewWire
	if err := strictJSON(body, &wire); err != nil {
		return Review{}, errors.New("malformed/schema: invalid review JSON")
	}
	for _, finding := range wire.Findings {
		if finding.Verified == nil {
			return Review{}, errors.New("review finding missing verification")
		}
	}
	review := Review{Verdict: strings.ToLower(strings.TrimSpace(wire.Verdict))}
	if wire.Findings != nil {
		review.Findings = make([]ReviewFinding, len(wire.Findings))
	}
	for i, finding := range wire.Findings {
		item := ReviewFinding{
			Severity:    strings.ToLower(strings.TrimSpace(finding.Severity)),
			Code:        finding.Code,
			Description: finding.Description,
			Verified:    *finding.Verified,
		}
		if finding.Citations != nil {
			item.Citations = make([]Citation, len(finding.Citations))
			for j, citation := range finding.Citations {
				item.Citations[j].Cue = citation.Cue
			}
		}
		review.Findings[i] = item
	}
	if _, err := EvaluateReview(review); err != nil {
		if errors.Is(err, errFindingCode) {
			return Review{}, errors.New("malformed/schema: invalid finding code")
		}
		if err.Error() == "inconsistent review verdict" {
			return Review{}, errors.New("inconsistent review verdict")
		}
		return Review{}, errors.New("malformed/schema: " + err.Error())
	}
	for findingIndex := range review.Findings {
		finding := &review.Findings[findingIndex]
		seen := make(map[int]bool)
		for i := range finding.Citations {
			cue := finding.Citations[i].Cue
			if cue <= 0 {
				return Review{}, fmt.Errorf("unsupported citation: invalid cue %d at finding index %d", cue, findingIndex)
			}
			if seen[cue] {
				return Review{}, fmt.Errorf("unsupported citation: duplicate cue %d at finding index %d", cue, findingIndex)
			}
			quote, reason := resolveReviewCitation(cue, known, full)
			if reason != "" {
				return Review{}, fmt.Errorf("unsupported citation: %s cue %d at finding index %d", reason, cue, findingIndex)
			}
			seen[cue] = true
			finding.Citations[i] = Citation{Cue: cue, Quote: quote}
		}
	}
	return review, nil
}

func strictJSON(text string, target any) error {
	if !utf8.ValidString(text) {
		return errors.New("invalid JSON")
	}
	if err := scanJSON(json.NewDecoder(strings.NewReader(text)), 0); err != nil {
		return err
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid JSON")
	}
	return nil
}

func scanJSON(decoder *json.Decoder, depth int) error {
	if depth > 64 {
		return errors.New("too deeply nested")
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]bool)
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok || seen[key] {
				return errors.New("invalid JSON")
			}
			seen[key] = true
			if err := scanJSON(decoder, depth+1); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim('}') {
			return errors.New("invalid JSON")
		}
	case '[':
		for decoder.More() {
			if err := scanJSON(decoder, depth+1); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim(']') {
			return errors.New("invalid JSON")
		}
	default:
		return errors.New("invalid JSON")
	}
	return nil
}
