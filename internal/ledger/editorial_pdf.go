// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gm-ledger/internal/chronicler"
	"gm-ledger/internal/editorial"
)

type editorialPDFMeta struct {
	campaignName string
	slotNumber   sql.NullInt64
	slotTitle    sql.NullString
}

func editorialPDFKind(kind string) bool {
	switch kind {
	case "full", "dramatic", "snarky", "limerick", "campaign so far":
		return true
	}
	return false
}

func editorialPDFDocument(edition *editorial.Edition, kind string) (editorial.PreviewDocument, bool) {
	if edition == nil || !editorialPDFKind(kind) {
		return editorial.PreviewDocument{}, false
	}
	for _, doc := range edition.Documents {
		if doc.Kind != kind {
			continue
		}
		if doc.State != "accepted" && doc.State != "accepted with warnings" {
			return editorial.PreviewDocument{}, false
		}
		return doc, true
	}
	return editorial.PreviewDocument{}, false
}

func editorialPDFClean(value string) string {
	value = strings.ToValidUTF8(value, " ")
	value = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.In(r, unicode.Cf) ||
			strings.ContainsRune(`<>:"/\|?*`, r) {
			return ' '
		}
		return r
	}, value)
	value = strings.Join(strings.Fields(value), " ")
	return strings.Trim(value, ". ")
}

func editorialPDFTruncate(value string, maxRunes, maxBytes int) string {
	var out strings.Builder
	count := 0
	for _, r := range value {
		if count == maxRunes || out.Len()+utf8.RuneLen(r) > maxBytes {
			break
		}
		out.WriteRune(r)
		count++
	}
	return strings.Trim(out.String(), ". ")
}

func editorialPDFTitle(meta editorialPDFMeta) string {
	if meta.slotTitle.Valid {
		if title := editorialPDFTruncate(editorialPDFClean(meta.slotTitle.String), 120, 240); title != "" {
			return title
		}
	}
	fallback := editorialPDFClean(meta.campaignName)
	if meta.slotNumber.Valid {
		session := "Session " + strconv.FormatInt(meta.slotNumber.Int64, 10)
		if fallback != "" {
			fallback += " - " + session
		} else {
			fallback = session
		}
	}
	if fallback = editorialPDFTruncate(fallback, 120, 240); fallback == "" {
		return "Private recap"
	}
	return fallback
}

func editorialPDFFilename(meta editorialPDFMeta, kind string) string {
	playedTitle := ""
	if meta.slotTitle.Valid {
		playedTitle = editorialPDFClean(meta.slotTitle.String)
	}
	var stem string
	if playedTitle != "" {
		if meta.slotNumber.Valid {
			stem = fmt.Sprintf("%04d - %s", meta.slotNumber.Int64, playedTitle)
		} else {
			stem = playedTitle
		}
	} else {
		campaign := editorialPDFClean(meta.campaignName)
		if meta.slotNumber.Valid {
			session := "Session " + strconv.FormatInt(meta.slotNumber.Int64, 10)
			if campaign != "" {
				stem = campaign + " - " + session
			} else {
				stem = session
			}
		} else {
			stem = campaign
		}
	}
	stem = editorialPDFTruncate(stem, 100, 200)
	if stem == "" {
		stem = "Private recap"
	}
	if kind != "full" {
		if suffix := editorialPDFClean(kind); suffix != "" {
			stem = editorialPDFTruncate(stem+" - "+suffix, 120, 220)
		}
	}
	if stem == "" {
		stem = "Private recap"
	}
	return stem + ".pdf"
}

func editorialPDFContentDisposition(filename string) string {
	stem := editorialPDFTruncate(editorialPDFClean(strings.TrimSuffix(filename, ".pdf")), 120, 220)
	if stem == "" {
		stem = "recap"
	}
	if value := mime.FormatMediaType("attachment", map[string]string{"filename": stem + ".pdf"}); value != "" {
		return value
	}
	return `attachment; filename="recap.pdf"`
}

func renderEditorialPlayerPDF(doc editorial.PreviewDocument, meta editorialPDFMeta) ([]byte, string, error) {
	if !editorialPDFKind(doc.Kind) || (doc.State != "accepted" && doc.State != "accepted with warnings") {
		return nil, "", editorialUnavailable()
	}
	title := editorialPDFTitle(meta)
	text := chronicler.Document{
		Kind:     doc.Kind,
		Text:     doc.Draft,
		State:    doc.State,
		Revision: doc.Revision,
	}
	data, err := chronicler.RenderM4PlayerPDF(title, text)
	if err != nil && title != "Private recap" {
		data, err = chronicler.RenderM4PlayerPDF("Private recap", text)
	}
	if err != nil {
		return nil, "", invalidInput()
	}
	return data, editorialPDFFilename(meta, doc.Kind), nil
}

func (a App) loadEditorialPDFMeta(r *http.Request, campaignID, slotID string, actor sessionInfo) (editorialPDFMeta, error) {
	ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
	defer cancel()
	tx, err := a.Store.DB.BeginTx(ctx, nil)
	if err != nil {
		return editorialPDFMeta{}, err
	}
	defer func() { _ = tx.Rollback() }()
	campaign, err := loadScheduleCampaign(ctx, tx, campaignID, false)
	if err != nil {
		return editorialPDFMeta{}, err
	}
	if !editorialPreviewAccess(actor, campaign) {
		return editorialPDFMeta{}, scheduleForbidden()
	}
	meta := editorialPDFMeta{campaignName: campaign.Name}
	err = tx.QueryRowContext(ctx, `
		select s.number, ct.title
		from slot s
		left join content ct on ct.campaign_id = s.campaign_id and ct.number = s.number
		where s.campaign_id = $1 and s.id = $2`, campaignID, slotID,
	).Scan(&meta.slotNumber, &meta.slotTitle)
	if errors.Is(err, sql.ErrNoRows) {
		return editorialPDFMeta{}, editorialUnavailable()
	}
	if err != nil {
		return editorialPDFMeta{}, err
	}
	if err := tx.Commit(); err != nil {
		return editorialPDFMeta{}, err
	}
	return meta, nil
}

func (a App) downloadEditorialPDF(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	actor, ok := a.liveRole(w, r, false)
	if !ok {
		return
	}
	if !requireEditorialOperator(w, actor) {
		return
	}
	kind := r.URL.Query().Get("kind")
	if !editorialPDFKind(kind) {
		fail(w, http.StatusUnprocessableEntity, "invalid_request")
		return
	}
	campaignID := r.PathValue("id")
	slotID := r.PathValue("slot")
	edition, ok := a.fetchEditorialPreview(w, r, campaignID, slotID, actor)
	if !ok {
		return
	}
	doc, ok := editorialPDFDocument(edition, kind)
	if !ok {
		failSchedule(w, editorialUnavailable())
		return
	}
	meta, err := a.loadEditorialPDFMeta(r, campaignID, slotID, actor)
	if err != nil {
		failSchedule(w, err)
		return
	}
	data, filename, err := renderEditorialPlayerPDF(doc, meta)
	if err != nil {
		failSchedule(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", editorialPDFContentDisposition(filename))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
