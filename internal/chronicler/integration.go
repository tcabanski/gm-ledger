// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path integration.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

const (
	integrationJSONLimit = 4 << 20
	integrationFileLimit = 32 << 20
	integrationPageLimit = 1000
)

// Integration HTTP errors intentionally omit request URLs, response bodies and underlying
// transport errors: all may contain credentials or private campaign data.
type IntegrationError struct {
	Service string
	Status  int
}

type integrationHTTP struct {
	service, base, auth string
	client              *http.Client
}

func integrationID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\\?#%\r\n\t ")
}

// SchedulerClient is read-only unless writes are explicitly enabled by the caller.
type SchedulerClient struct {
	http        *integrationHTTP
	allowWrites bool
}

type SchedulerCampaign struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

type SchedulerWorkflow struct {
	Status   string          `json:"status"`
	Settings json.RawMessage `json:"settings"`
	Cast     json.RawMessage `json:"cast"`
	Rules    json.RawMessage `json:"rules"`
}

type SchedulerContent struct {
	Title        string `json:"title"`
	Teaser       string `json:"teaser"`
	TitleManual  bool   `json:"titleManual"`
	TeaserManual bool   `json:"teaserManual"`
}

type SchedulerProcessing struct {
	Status    string `json:"status"`
	Attempts  int    `json:"attempts"`
	Reason    string `json:"reason"`
	LastError string `json:"lastError"`
}

type SchedulerSession struct {
	ID          string              `json:"id"`
	CampaignID  string              `json:"campaignId,omitempty"`
	Number      *int                `json:"number"`
	StartsAt    string              `json:"startsAt"`
	Duration    int                 `json:"duration"`
	Skipped     bool                `json:"skipped"`
	SessionZero bool                `json:"sessionZero"`
	Content     SchedulerContent    `json:"content"`
	Processing  SchedulerProcessing `json:"processing"`
}

type SchedulerStart struct {
	ID            string `json:"id"`
	CampaignID    string `json:"campaignId"`
	Number        *int   `json:"number"`
	ProcessStatus string `json:"processStatus"`
	Attempts      int    `json:"attempts"`
}

type SchedulerResult struct {
	Attempt   int    `json:"attempt"`
	Status    string `json:"status"`
	Reason    string `json:"reason,omitempty"`
	LastError string `json:"lastError,omitempty"`
}

type SchedulerProgress struct {
	Attempt  int    `json:"attempt"`
	Sequence int    `json:"sequence"`
	Stage    string `json:"stage"`
	State    string `json:"state"`
}

type SchedulerNextContent struct {
	SlotID string  `json:"slotId"`
	Number int     `json:"number"`
	Title  *string `json:"title,omitempty"`
	Teaser *string `json:"teaser,omitempty"`
}

type SchedulerAPI interface {
	Campaigns(context.Context) ([]SchedulerCampaign, error)
	Workflow(context.Context, string) (SchedulerWorkflow, error)
	Sessions(context.Context, string) ([]SchedulerSession, error)
	StartProcessing(context.Context, string, string) (SchedulerStart, error)
	SetResult(context.Context, string, string, SchedulerResult) error
	SetNextContent(context.Context, string, SchedulerNextContent) error
}

type SchedulerAttachment struct {
	Filename string
	Bytes    []byte
}

type SchedulerAttachmentDigest struct {
	Filename string `json:"filename"`
	SHA256   string `json:"sha256"`
}

type SchedulerNotesReceipt struct {
	Status      string                      `json:"status"`
	MessageID   string                      `json:"messageId"`
	Attachments []SchedulerAttachmentDigest `json:"attachments"`
}

var schedulerPDFName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,115}\.pdf$`)

type FoundryClient struct{ http *integrationHTTP }

type FoundryUpdate struct {
	World  string `json:"world"`
	Title  string `json:"title"`
	Teaser string `json:"teaser"`
	Date   string `json:"date"`
	Time   string `json:"time"`
}

type FoundryReceipt struct {
	Queued bool `json:"queued"`
}

type FoundryAPI interface {
	QueueUpdate(context.Context, FoundryUpdate) (FoundryReceipt, error)
}
