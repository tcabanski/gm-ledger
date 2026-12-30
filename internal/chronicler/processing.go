// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path processing.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type workflowLimits struct {
	TimeoutSeconds        int   `json:"timeoutSeconds"`
	MaxResponseBytes      int64 `json:"maxResponseBytes"`
	WholeInputBytes       int   `json:"wholeInputBytes"`
	DefaultMaxRewrites    int   `json:"defaultMaxRewrites"`
	ChronicleContextWords int   `json:"chronicleContextWords"`
}

type workflowRoute struct {
	Endpoint         string   `json:"endpoint,omitempty"`
	Model            string   `json:"model"`
	ReasoningEffort  string   `json:"reasoningEffort,omitempty"`
	Temperature      *float64 `json:"temperature,omitempty"`
	MaxTokens        int      `json:"maxTokens"`
	ContextTokens    *int     `json:"contextTokens"`
	PromptCustomized bool     `json:"promptCustomized,omitempty"`
}

type workflowStep struct {
	ID            string         `json:"id"`
	Name          string         `json:"name"`
	Role          string         `json:"role,omitempty"`
	Route         *workflowRoute `json:"route,omitempty"`
	PromptVersion string         `json:"promptVersion,omitempty"`
	Enabled       bool           `json:"enabled"`
	Conditional   bool           `json:"conditional,omitempty"`
	Condition     string         `json:"condition,omitempty"`
	Description   string         `json:"description,omitempty"`
}

type workflowEscalation struct {
	FromRewrite         int           `json:"fromRewrite"`
	Route               workflowRoute `json:"route"`
	WriterPromptVersion string        `json:"writerPromptVersion"`
}

type workflowDocument struct {
	Kind                  string               `json:"kind"`
	Label                 string               `json:"label"`
	Required              bool                 `json:"required"`
	Conditional           bool                 `json:"conditional,omitempty"`
	Condition             string               `json:"condition,omitempty"`
	Writer                workflowRoute        `json:"writer"`
	Reviewer              workflowRoute        `json:"reviewer"`
	WriterPromptVersion   string               `json:"writerPromptVersion"`
	ReviewerPromptVersion string               `json:"reviewerPromptVersion"`
	RewriteLimit          int                  `json:"rewriteLimit"`
	AcceptancePolicy      string               `json:"acceptancePolicy"`
	StylePreference       bool                 `json:"stylePreference,omitempty"`
	Escalations           []workflowEscalation `json:"writerEscalations,omitempty"`
}

type workflowStage struct {
	ID          string             `json:"id"`
	Label       string             `json:"label"`
	Order       int                `json:"order"`
	Description string             `json:"description,omitempty"`
	Enabled     bool               `json:"enabled"`
	Conditional bool               `json:"conditional,omitempty"`
	Condition   string             `json:"condition,omitempty"`
	Steps       []workflowStep     `json:"steps,omitempty"`
	Documents   []workflowDocument `json:"documents,omitempty"`
}

type workflowResponse struct {
	Scope                         string            `json:"scope"`
	Revision                      string            `json:"revision"`
	Format                        string            `json:"format"`
	Notice                        string            `json:"notice"`
	UsageNotice                   string            `json:"usageNotice"`
	Limits                        workflowLimits    `json:"limits"`
	Stages                        []workflowStage   `json:"stages"`
	FileOnlyOverrides             []ModelOverride   `json:"fileOnlyOverrides"`
	AdministratorStylePreferences map[string]string `json:"administratorStylePreferences,omitempty"`
	OmittedStylePreferences       []string          `json:"omittedStylePreferences,omitempty"`
}

type processingRun struct {
	ID            string               `json:"id"`
	Campaign      string               `json:"campaign"`
	Number        int                  `json:"number"`
	Date          string               `json:"date"`
	Status        string               `json:"status"`
	Reason        string               `json:"reason"`
	Approved      bool                 `json:"approved"`
	ModelRevision string               `json:"modelRevision"`
	Documents     []processingDocument `json:"documents"`
}

type processingDocument struct {
	Kind         string   `json:"kind"`
	State        string   `json:"state"`
	Revision     int      `json:"revision"`
	UsedRewrites int      `json:"usedRewrites"`
	MaxRewrites  int      `json:"maxRewrites"`
	Findings     []string `json:"findings,omitempty"`
}

type processingConfiguration struct {
	Scope              string            `json:"scope"`
	Revision           string            `json:"revision"`
	CurrentRevision    string            `json:"currentRevision,omitempty"`
	CurrentUnavailable bool              `json:"currentUnavailable,omitempty"`
	MatchesCurrent     bool              `json:"matchesCurrent"`
	Status             string            `json:"status"`
	UnavailableReason  string            `json:"unavailableReason,omitempty"`
	Workflow           *workflowResponse `json:"workflow,omitempty"`
}

type processingUsage struct {
	Role                  string   `json:"role"`
	Operation             string   `json:"operation,omitempty"`
	ConfiguredModel       string   `json:"configuredModel,omitempty"`
	ProviderReportedModel string   `json:"providerReportedModel,omitempty"`
	ReasoningEffort       string   `json:"reasoningEffort,omitempty"`
	Temperature           *float64 `json:"temperature,omitempty"`
	FinishReason          string   `json:"finishReason,omitempty"`
	MaxTokens             int      `json:"maxTokens,omitempty"`
	PromptVersion         string   `json:"promptVersion,omitempty"`
	PromptTokens          *int     `json:"promptTokens"`
	OutputTokens          *int     `json:"outputTokens"`
	TotalTokens           *int     `json:"totalTokens"`
	HTTPStatus            int      `json:"httpStatus,omitempty"`
	ElapsedMS             int64    `json:"elapsedMs"`
	DocumentKind          string   `json:"documentKind,omitempty"`
	DocumentRevision      *int     `json:"documentRevision,omitempty"`
	RewriteAttempt        *int     `json:"rewriteAttempt,omitempty"`
}

type processingEvent struct {
	Sequence         int64            `json:"sequence"`
	At               string           `json:"at"`
	Stage            string           `json:"stage"`
	Category         string           `json:"category"`
	Label            string           `json:"label"`
	Outcome          string           `json:"outcome,omitempty"`
	Detail           string           `json:"detail,omitempty"`
	Operation        string           `json:"operation,omitempty"`
	DocumentKind     string           `json:"documentKind,omitempty"`
	DocumentRevision *int             `json:"documentRevision,omitempty"`
	RewriteAttempt   *int             `json:"rewriteAttempt,omitempty"`
	PromptVersion    string           `json:"promptVersion,omitempty"`
	Usage            *processingUsage `json:"usage,omitempty"`
	Review           *EventReview     `json:"review,omitempty"`
	LegacyReceipt    bool             `json:"legacyReceipt,omitempty"`
	Unavailable      []string         `json:"unavailable,omitempty"`
}

type processingTimeline struct {
	Events    []processingEvent `json:"events"`
	After     int64             `json:"after"`
	Limit     int               `json:"limit"`
	NextAfter int64             `json:"nextAfter,omitempty"`
	HasMore   bool              `json:"hasMore"`
	Truncated bool              `json:"truncated"`
}

type processingResponse struct {
	Run           processingRun           `json:"run"`
	Configuration processingConfiguration `json:"configuration"`
	Timeline      processingTimeline      `json:"timeline"`
}

func safeDiagnostic(value string, secrets []string, max int) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > max || !utf8.ValidString(value) {
		return ""
	}
	for _, secret := range secrets {
		if secret != "" && strings.Contains(value, secret) {
			return ""
		}
	}
	for _, r := range value {
		if r == '\n' || r == '\r' || r == '\t' {
			return ""
		}
		if unicode.IsControl(r) {
			return ""
		}
	}
	return value
}

var (
	editRejectedPattern             = regexp.MustCompile(`^([A-Za-z ]{1,32}) revision ([0-9]{1,9}) attempt ([0-9]{1,9}): (.+); prior candidate retained$`)
	reviewFailedPattern             = regexp.MustCompile(`^([A-Za-z ]{1,32}) revision ([0-9]{1,9}) attempt ([0-9]{1,9}): (.+)$`)
	rewritePattern                  = regexp.MustCompile(`^([A-Za-z ]{1,32}): rewrite ([0-9]{1,9}) reserved(?:; prior candidate retained: (.+))?$`)
	retainedVerdictPattern          = regexp.MustCompile(`^(.+); (prior verdict retained|no valid prior verdict): (.+)$`)
	sceneCompressionPattern         = regexp.MustCompile(`^Full revision ([0-9]{1,9}), (passages|scenes): (.+); words before=([0-9]{1,9}) after=([0-9]{1,9}); sections [0-9 \[\]]*$`)
	limerickSelectionPattern        = regexp.MustCompile(`^(requested=([0-9]{1,9}) eligible=([0-9]{1,9}) rejected=([0-9]{1,9}))(?: winner=([0-9]{1,9}); review reserved)?$`)
	limerickAttemptPattern          = regexp.MustCompile(`^writer reserved; attempt ([0-9]{1,9})$`)
	responseDiagnosticPattern       = regexp.MustCompile(`^[A-Za-z ]{1,32}: (invalid_utf8|invalid_json_syntax|unicode_surrogate|schema_mismatch|patch_rejected|comparison_declined|comparison_rejected|selection_rejected)(?: at byte [0-9]{1,9}(?: of normalized JSON)?)?$`)
	evidenceCuesPattern             = regexp.MustCompile(`^Reading evidence cues ([0-9]{1,9})–([0-9]{1,9})$`)
	evidenceExcludedPattern         = regexp.MustCompile(`^(Analyst|Verifier|Reconciliation) excluded ([0-9]{1,9}) optional provisional leads$`)
	evidenceRequestPattern          = regexp.MustCompile(`^(analyst|verifier) request ([0-9]{1,9}) reserved$`)
	analysisCuesPattern             = regexp.MustCompile(`^(Analysis cues|Verified cues) ([0-9]{1,9})–([0-9]{1,9}) saved$`)
	evidenceFailurePattern          = regexp.MustCompile(`^Evidence cues ([0-9]{1,9})–([0-9]{1,9}) attempt ([0-9]{1,9}): (.+)$`)
	analysisFailurePattern          = regexp.MustCompile(`^(analyst|verifier): response rejected by local validation: (.+)$`)
	verdictDetailPattern            = regexp.MustCompile(`^([A-Za-z ]{1,32}): (accepted with warnings|accepted|held|revising|in review|drafting|omitted|reopened|draft)(?: \((accept_with_warnings|warn|advisory)\)| without stylistic rewrite \((accept_with_warnings|warn|advisory)\)| at rewrite cap \((accept_with_warnings|warn|advisory)\)| \(review validation failed (?:twice|three times)\))?(?: after compression comparison)?$`)
	compressionOutcomeSafe          = regexp.MustCompile(`^(writer reserved|unsafe input; prior copy locked|writer interrupted; prior copy locked|edits rejected; prior verdict retained|unsafe result; prior copy locked|no-op; prior verdict retained|independent comparison reserved|unsafe comparison input; prior copy locked|comparison interrupted; prior copy locked|verdict save failed; prior copy locked|original retained: (invalid comparison|prior hold or invalid acceptance|protected or format finding|mechanical check|[a-z_]+)|compressed adopted: (clean|suggestion|minor|major))$`)
	limerickCorrectionSafe          = regexp.MustCompile(`^(writer interrupted; original locked|unsafe comparison input; original locked|independent comparison reserved|comparison interrupted; original locked|correction adopted after independent comparison|retry feedback forwarded to writer)$`)
	limerickComparisonReasonPattern = regexp.MustCompile(`^comparison (declined|inconclusive|adopted): revision ([0-9]{1,9}) attempt ([0-9]{1,9}): (.+)$`)
	draftReservedPattern            = regexp.MustCompile(`^([A-Za-z ]{1,32}): (initial writer reserved|candidate saved, review reserved|corrective review reserved)$`)
	evidenceDiagnosticPattern       = regexp.MustCompile(`^(coverage: (missing cue [0-9]+; expected [0-9]+ entries, actual [0-9]+|expected [0-9]+ entries, actual [0-9]+|unknown or duplicate cue [0-9]+ at index [0-9]+|cue [0-9]+ at index [0-9]+ (must exclude opening recap|outside opening recap candidates)|unknown status for cue [0-9]+ at index [0-9]+)|citation: (fact index [0-9]+ expected at least 1 citation, actual 0|nonexistent cue [0-9]+ at fact index [0-9]+|cue [0-9]+ marked non-evidence at fact index [0-9]+|empty or non-verbatim quote for cue [0-9]+ at fact index [0-9]+|cue [0-9]+ expected at least 1 citation, actual 0)|malformed/schema: (missing facts array|invalid evidence JSON|empty fact at index [0-9]+|invalid model response envelope|invalid model token usage))$`)
	safeFailurePattern              = regexp.MustCompile(`^(timeout: model request failed|timeout: model response unreadable|transport: model request failed|transport: model response unreadable|model refusal|missing content|model response contains error|incomplete response: size limit exceeded|incomplete choice: tool/function call|model request exceeds input size limit|unsafe model output|invalid structured model output|empty evidence window|duplicate or oversized fact citation|invalid provisional lead|invalid provisional cue reference|invalid supplied quote|invalid analysis JSON|invalid research term|invalid verification JSON|invalid reconciliation JSON|missing full dialogue|missing analysis arrays or cues|facts out of cue order|invalid private research selection|invalid verifier correction)$|^model returned HTTP [0-9]{3}$|^incomplete choice: expected 1, actual [0-9]+$|^incomplete finish reason: (length|content_filter|tool_calls|function_call|missing|unknown)$|^fact index [0-9]+ citation [0-9]+ invalid (cue [0-9]+|exact quote at cue [0-9]+)$|^invalid recap range index [0-9]+ \([0-9]+–[0-9]+\)$|^invalid recap cue [0-9]+ in range index [0-9]+$|^invalid verifier (drop|replace) fact index [0-9]+$|^global replace fact index [0-9]+ cites unavailable excerpt at cue [0-9]+$`)
)

func parseLimerickComparisonHeader(value string) (string, int, int, bool) {
	match := limerickComparisonReasonPattern.FindStringSubmatch(value)
	if len(match) != 5 {
		return "", 0, 0, false
	}
	revision, revisionErr := strconv.Atoi(match[2])
	attempt, attemptErr := strconv.Atoi(match[3])
	if revisionErr != nil || attemptErr != nil || revision < 1 || attempt < 1 {
		return "", 0, 0, false
	}
	return match[1], revision, attempt, true
}

func limerickPositiveNumber(value string) bool {
	n, err := strconv.Atoi(value)
	return err == nil && n > 0 && n <= 1_000_000_000
}

func limerickComparisonItemSafe(item string) bool {
	category, reason, hasReason := strings.Cut(item, ": ")
	if hasReason && !limerickConcreteSafe(reason) {
		return false
	}
	switch category {
	case "all original issues mistaken (no actual fix)", "additional items omitted", "no usable assessment":
		return true
	}
	if rest, ok := strings.CutPrefix(category, "issue "); ok {
		fields := strings.Fields(rest)
		if len(fields) < 2 || !limerickPositiveNumber(fields[0]) {
			return false
		}
		switch fields[1] {
		case "fixed", "mistaken", "uncertain":
			return len(fields) == 2
		case "still":
			if len(fields) == 3 {
				return fields[2] == "present"
			}
			return len(fields) == 6 && fields[2] == "present" && fields[3] == "in" && fields[4] == "stanza" && limerickPositiveNumber(fields[5])
		}
		return false
	}
	if rest, ok := strings.CutPrefix(category, "regression in stanza "); ok {
		fields := strings.Fields(rest)
		if len(fields) != 2 || !limerickPositiveNumber(fields[0]) || !strings.HasPrefix(fields[1], "(") || !strings.HasSuffix(fields[1], ")") {
			return false
		}
		code := FindingCode(strings.TrimSuffix(strings.TrimPrefix(fields[1], "("), ")"))
		return limerickRegressionCodeAllowed(code) && !(protectedFinding(code) && hasReason)
	}
	return false
}

func parseLimerickComparisonReason(value string) (int, int, bool) {
	_, revision, attempt, ok := parseLimerickComparisonHeader(value)
	if !ok {
		return 0, 0, false
	}
	match := limerickComparisonReasonPattern.FindStringSubmatch(value)
	detail := match[4]
	if len(detail) > 177 || !limerickConcreteSafe(detail) {
		return 0, 0, false
	}
	for _, item := range strings.Split(detail, "; ") {
		if !limerickComparisonItemSafe(item) {
			return 0, 0, false
		}
	}
	return revision, attempt, true
}

func safeReviewReason(value string, secrets []string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 240 || safeDiagnostic(value, secrets, 240) == "" {
		return "", false
	}
	if _, _, ok := parseLimerickComparisonReason(value); ok {
		return value, true
	}
	// Reuse the runtime review correction allowlist so only safe, known
	// diagnostics from stored rejection events are projected.
	if reviewCorrection(value) == value {
		return value, true
	}
	// Edit rejection reasons are fixed local messages.
	switch value {
	case "unchanged candidate", "invalid writer edits JSON syntax or encoding", "invalid writer edits JSON contract", "invalid original draft encoding",
		"incomplete writer edit", "writer edit anchor unmatched", "writer edit anchor ambiguous", "writer edit splits line ending",
		"invalid compression passage", "limerick edits must replace one whole five-line stanza with one five-line stanza",
		"invalid limerick original format", "missing limerick stanza number", "limerick stanza number out of range",
		"duplicate limerick stanza edit", "limerick edits require exactly five nonempty plain lines per stanza", "invalid limerick edit line",
		"overlapping writer edits", "writer edits replace entire multi-paragraph draft", "writer edits exceed document size limit",
		"writer edits empty document", "compression must shorten prose without changing structure",
		"invalid scene replacements", "unauthorized or duplicate scene replacement", "scene replacement must be shorter, nonblank prose",
		"scene replacements exceed document size limit", "writer edit does not preserve limerick format",
		"invalid comparison", "comparison declined", "comparison did not clear correction", "invalid selection":
		return value, true
	}
	if safeFailurePattern.MatchString(value) {
		return value, true
	}
	// Evidence validation diagnostics are generated from fixed templates and indices only.
	if evidenceDiagnosticPattern.MatchString(value) {
		return value, true
	}
	return "", false
}
