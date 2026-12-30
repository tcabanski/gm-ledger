// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path evidence.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const legacyEvidenceInterruption = "Evidence request did not complete; reconcile before retrying"

var jsonEscape = regexp.MustCompile(`(?:\\(?:u[0-9a-fA-F]{4}|["\\/bfnrt]))+`)

// Check literal and JSON-escaped credentials, even inside malformed JSON.
func escapedSecret(text, secret string) bool {
	if secret == "" {
		return false
	}
	for i := 0; i < 8; i++ {
		if strings.Contains(text, secret) {
			return true
		}
		decoded := jsonEscape.ReplaceAllStringFunc(text, func(s string) string {
			var value string
			if json.Unmarshal([]byte(`"`+s+`"`), &value) != nil {
				return s
			}
			return value
		})
		if decoded == text {
			return false
		}
		text = decoded
	}
	return true // ambiguous nested escaping: fail closed
}

func evidencePrefix(data RunData, cues []SourceCue) ([]Evidence, int, error) {
	if data.Analysis != nil && data.Analysis.Complete {
		b, _ := json.Marshal(cues)
		if hash(b) != data.Analysis.CueHash {
			return nil, 0, errors.New("Frozen analysis does not match source cues")
		}
	}
	var evidence []Evidence
	if len(data.Evidence) > 0 && string(data.Evidence) != "null" && strictJSON(string(data.Evidence), &evidence) != nil {
		return nil, 0, errors.New("Frozen evidence invalid")
	}
	covered := 0
	for _, window := range evidence {
		end := covered + len(window.Coverage)
		if end > len(cues) || end == covered || ValidateEvidence(window, cues[covered:end]) != nil {
			return nil, 0, errors.New("Frozen evidence does not match source cues")
		}
		covered = end
	}
	return evidence, covered, nil
}

func evidenceWindowEnd(cues []SourceCue, start int) int {
	end, size := start, 0
	for end < len(cues) && size+len(cues[end].Text) < 48000 && end-start < 120 {
		size += len(cues[end].Text)
		end++
	}
	return end
}

// The attempt number is the durable reservation's run version, including on
// explicit retries and restarts. Never replace an existing rejected artifact.
func (a *App) retainEvidence(r Run, m *Models, u UsageReceipt, start, end int, content, detail string) {
	name := fmt.Sprintf("evidence-rejected-%s-%d-%d-%d-%s.txt", hash([]byte(r.ID)), start+1, end, r.Version, randomID())
	a.retainRejection(r, m, "evidence", "evidence", name, content, u, detail, "", "")
}

func (a *App) evidenceWindow(r *Run, m *Models, cues []SourceCue, data *RunData, evidence *[]Evidence, start, end int, recoverInvalid bool) error {
	correction := ""
	for {
		if err := a.stopBoundary(r); err != nil {
			return err
		}
		data.EvidenceRetryEnd = 0
		setData(r, *data)
		r.Reason = fmt.Sprintf("Reading evidence cues %d–%d", start+1, end)
		if err := a.reserveCheckpoint(r, "evidence", r.Reason); err != nil {
			if errors.Is(err, errRunStopped) {
				return err
			}
			r.Status = "interrupted"
			return errors.New("Evidence reservation could not be saved")
		}
		if err := a.stopBoundary(r); err != nil {
			return err
		}
		v, u, err := m.extract(context.Background(), cues[start:end], correction)
		a.usage(*r, u)
		if err == nil {
			previous := r.Internal
			*evidence = append(*evidence, v)
			data.Evidence, _ = json.Marshal(*evidence)
			setData(r, *data)
			if err := a.checkpoint(r, "evidence", "Evidence window saved"); err != nil {
				r.Internal = previous
				r.Status = "interrupted"
				return errors.New("Evidence checkpoint could not be saved; reconcile before continuing")
			}
			return nil
		}
		detail := fmt.Sprintf("Evidence cues %d–%d attempt %d: %s", start+1, end, r.Version, err.Error())
		a.event(r.ID, "evidence failure", detail)
		rejected, invalid := err.(*rejectedEvidence)
		if invalid {
			a.retainEvidence(*r, m, u, start, end, rejected.content, rejected.Error())
			if recoverInvalid && correction == "" {
				correction = rejected.Error()
				continue
			}
			if recoverInvalid && end-start > 1 {
				mid := start + (end-start)/2
				if err := a.evidenceWindow(r, m, cues, data, evidence, start, mid, false); err != nil {
					return err
				}
				return a.evidenceWindow(r, m, cues, data, evidence, mid, end, false)
			}
			data.EvidenceRetryEnd = end
			setData(r, *data)
		}
		r.Status = "interrupted"
		return errors.New(detail)
	}
}
