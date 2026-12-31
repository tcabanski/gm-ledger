// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"bytes"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gm-ledger/internal/chronicler"
	"gm-ledger/internal/editorial"
)

func TestEditorialPDFDeniesAnonymousNoStoreNoBytes(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/campaigns/c/slots/s/editorial/pdf?kind=full", nil)
	rec := httptest.NewRecorder()
	App{}.downloadEditorialPDF(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous PDF status = %d", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("anonymous PDF cache-control = %q", rec.Header().Get("Cache-Control"))
	}
	if strings.Contains(rec.Body.String(), "%PDF-") {
		t.Fatal("anonymous PDF leaked bytes")
	}
}

func TestEditorialPDFSelectionDeniesUnacceptedAndLegacy(t *testing.T) {
	for _, kind := range []string{"full", "dramatic", "snarky", "limerick", "campaign so far"} {
		if !editorialPDFKind(kind) {
			t.Fatalf("kind %q rejected", kind)
		}
	}
	for _, kind := range []string{"", "teaser", "cumulative", "unknown"} {
		if editorialPDFKind(kind) {
			t.Fatalf("kind %q accepted", kind)
		}
	}

	accepted := editorial.PreviewDocument{Kind: "full", State: "accepted", Revision: 1, Draft: "Safe prose."}
	warned := editorial.PreviewDocument{Kind: "dramatic", State: "accepted with warnings", Revision: 2, Draft: "Safe prose."}
	held := editorial.PreviewDocument{Kind: "snarky", State: "held", Revision: 1, Draft: "Held prose."}
	teaser := editorial.PreviewDocument{Kind: "teaser", State: "accepted", Revision: 1, Draft: "Future spoiler."}
	edition := &editorial.Edition{Documents: []editorial.PreviewDocument{accepted, warned, held, teaser}}

	if doc, ok := editorialPDFDocument(edition, "full"); !ok || doc.Kind != "full" {
		t.Fatal("accepted document rejected")
	}
	if doc, ok := editorialPDFDocument(edition, "dramatic"); !ok || doc.Kind != "dramatic" {
		t.Fatal("accepted-with-warnings document rejected")
	}
	for _, kind := range []string{"snarky", "teaser", "missing", ""} {
		if _, ok := editorialPDFDocument(edition, kind); ok {
			t.Fatalf("kind %q accepted", kind)
		}
	}
	if _, ok := editorialPDFDocument(&editorial.Edition{Draft: "legacy"}, "full"); ok {
		t.Fatal("legacy document accepted")
	}
	if _, ok := editorialPDFDocument(nil, "full"); ok {
		t.Fatal("nil edition accepted")
	}

	meta := editorialPDFMeta{campaignName: "Lanterns", slotTitle: sql.NullString{String: "The Crossing", Valid: true}}
	for _, doc := range []editorial.PreviewDocument{held, teaser} {
		if out, _, err := renderEditorialPlayerPDF(doc, meta); err == nil || out != nil {
			t.Fatalf("unaccepted document %q rendered", doc.Kind)
		}
	}
}

func TestEditorialPDFRenderAcceptedMatchesRenderer(t *testing.T) {
	doc := editorial.PreviewDocument{
		Kind: "full", State: "accepted", Revision: 2,
		Draft: "Safe accepted recap prose.\n\nSecond paragraph.",
	}
	meta := editorialPDFMeta{
		campaignName: "Lanterns",
		slotNumber:   sql.NullInt64{Int64: 42, Valid: true},
		slotTitle:    sql.NullString{String: "The Crossing", Valid: true},
	}
	out, filename, err := renderEditorialPlayerPDF(doc, meta)
	if err != nil {
		t.Fatalf("render accepted PDF: %v", err)
	}
	if !bytes.HasPrefix(out, []byte("%PDF-")) {
		t.Fatalf("render returned non-PDF bytes")
	}
	if filename != "0042 - The Crossing.pdf" {
		t.Fatalf("filename = %q", filename)
	}
	want, err := chronicler.RenderM4PlayerPDF("The Crossing", chronicler.Document{
		Kind: "full", State: "accepted", Revision: 2, Text: doc.Draft,
	})
	if err != nil || !bytes.Equal(out, want) {
		t.Fatalf("rendered PDF did not match accepted preview renderer: err=%v equal=%v", err, bytes.Equal(out, want))
	}

	doc.Kind = "limerick"
	doc.State = "accepted with warnings"
	out, filename, err = renderEditorialPlayerPDF(doc, meta)
	if err != nil || !bytes.HasPrefix(out, []byte("%PDF-")) {
		t.Fatalf("render accepted-with-warnings PDF: %v", err)
	}
	if filename != "0042 - The Crossing - limerick.pdf" {
		t.Fatalf("variant filename = %q", filename)
	}
}

func TestEditorialPDFNamesAreSafe(t *testing.T) {
	unsafe := editorialPDFMeta{
		campaignName: "Campaign/One",
		slotNumber:   sql.NullInt64{Int64: 7, Valid: true},
		slotTitle:    sql.NullString{String: " Bad/Title:\r\nNew  ", Valid: true},
	}
	if got := editorialPDFFilename(unsafe, "full"); got != "0007 - Bad Title New.pdf" {
		t.Fatalf("sanitized filename = %q", got)
	}
	if got := editorialPDFTitle(unsafe); got != "Bad Title New" {
		t.Fatalf("sanitized title = %q", got)
	}
	fallback := editorialPDFMeta{
		campaignName: "Lanterns: Night",
		slotNumber:   sql.NullInt64{Int64: 3, Valid: true},
	}
	if got := editorialPDFFilename(fallback, "dramatic"); got != "Lanterns Night - Session 3 - dramatic.pdf" {
		t.Fatalf("fallback filename = %q", got)
	}
	if got := editorialPDFTitle(fallback); got != "Lanterns Night - Session 3" {
		t.Fatalf("fallback title = %q", got)
	}
	unicode := editorialPDFMeta{
		slotTitle: sql.NullString{String: "Éowyn’s Crossing", Valid: true},
	}
	if got := editorialPDFFilename(unicode, "campaign so far"); !strings.HasSuffix(got, "Éowyn’s Crossing - campaign so far.pdf") {
		t.Fatalf("unicode filename = %q", got)
	}
	disposition := editorialPDFContentDisposition(editorialPDFFilename(unsafe, "snarky"))
	if !strings.HasPrefix(disposition, "attachment;") || strings.ContainsAny(disposition, "\r\n") || !strings.Contains(disposition, ".pdf") {
		t.Fatalf("unsafe content disposition = %q", disposition)
	}
	hostile := editorialPDFContentDisposition("bad\r\nX-Test: injected.pdf")
	if !strings.HasPrefix(hostile, "attachment;") || strings.ContainsAny(hostile, "\r\n") || strings.Contains(hostile, "X-Test:") {
		t.Fatalf("hostile content disposition = %q", hostile)
	}
	long := editorialPDFMeta{
		slotTitle: sql.NullString{String: strings.Repeat("x", 400), Valid: true},
	}
	name := editorialPDFFilename(long, "full")
	if len(name) > 210 || !strings.HasSuffix(name, ".pdf") {
		t.Fatalf("long filename = %d bytes %q", len(name), name)
	}
}
