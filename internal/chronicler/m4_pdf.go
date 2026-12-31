// SPDX-License-Identifier: GPL-3.0-or-later
package chronicler

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-pdf/fpdf"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/sfnt"
)

const (
	m4PDFFontSize   = 11.0
	m4PDFLineHeight = 6.0
	m4PDFMargin     = 18.0
	m4PDFMaxPages   = 1000
)

// RenderM4PlayerPDF renders one accepted player-facing recap as deterministic PDF bytes.
func RenderM4PlayerPDF(title string, doc Document) ([]byte, error) {
	switch doc.Kind {
	case "full", "dramatic", "snarky", "limerick", "campaign so far", "cumulative":
	default:
		return nil, fmt.Errorf("M4 player PDF: unsupported player recap kind %q", doc.Kind)
	}
	if doc.State != "accepted" && doc.State != "accepted with warnings" {
		return nil, errors.New("M4 player PDF: document is not accepted")
	}
	if !utf8.ValidString(title) || strings.TrimSpace(title) != title || title == "" ||
		strings.ContainsAny(title, "\r\n\x00") || utf8.RuneCountInString(title) > m4MaxTitleRunes || len(title) > 240 {
		return nil, errors.New("M4 player PDF: invalid title")
	}
	text, err := sourceText([]byte(doc.Text))
	if err != nil || strings.TrimSpace(text) == "" || len(text) > m4MaxDocumentBytes {
		return nil, errors.New("M4 player PDF: invalid document text")
	}
	face, err := sfnt.Parse(goregular.TTF)
	if err != nil {
		return nil, fmt.Errorf("M4 player PDF: font unavailable: %w", err)
	}
	if err := m4PDFSupported(face, title); err != nil {
		return nil, err
	}
	if err := m4PDFSupported(face, text); err != nil {
		return nil, err
	}

	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetMargins(m4PDFMargin, m4PDFMargin, m4PDFMargin)
	pdf.SetAutoPageBreak(true, m4PDFMargin)
	pdf.SetTitle(title, true)
	pdf.SetCreator("gm-ledger", false)
	pdf.SetProducer("gm-ledger", false)
	pdf.SetCreationDate(time.Unix(0, 0).UTC())
	pdf.SetModificationDate(time.Unix(0, 0).UTC())
	pdf.AddUTF8FontFromBytes("regular", "", goregular.TTF)
	if err := pdf.Error(); err != nil {
		return nil, err
	}
	pdf.AddPage()
	pdf.SetFont("regular", "", 14)
	pdf.MultiCell(0, 7, title, "", "L", false)
	pdf.Ln(4)
	pdf.SetFont("regular", "", m4PDFFontSize)
	pageWidth, pageHeight := pdf.GetPageSize()
	textWidth := pageWidth - 2*m4PDFMargin
	usableHeight := pageHeight - 2*m4PDFMargin
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); {
		if err := pdf.Error(); err != nil {
			return nil, err
		}
		if pdf.PageNo() > m4PDFMaxPages {
			return nil, fmt.Errorf("M4 player PDF: exceeds %d pages", m4PDFMaxPages)
		}
		if strings.TrimSpace(lines[i]) == "" {
			pdf.Ln(m4PDFLineHeight)
			i++
			continue
		}
		if doc.Kind == "limerick" {
			end := i
			for end < len(lines) && strings.TrimSpace(lines[end]) != "" {
				end++
			}
			if end-i == 5 {
				height := m4PDFStanzaHeight(pdf, lines[i:end], textWidth)
				if height > usableHeight {
					return nil, errors.New("M4 player PDF: verse stanza exceeds page height")
				}
				if pdf.GetY()+height > pageHeight-m4PDFMargin {
					pdf.AddPage()
					pdf.SetFont("regular", "", m4PDFFontSize)
					if err := pdf.Error(); err != nil {
						return nil, err
					}
					if pdf.PageNo() > m4PDFMaxPages {
						return nil, fmt.Errorf("M4 player PDF: exceeds %d pages", m4PDFMaxPages)
					}
				}
				for _, line := range lines[i:end] {
					pdf.MultiCell(0, m4PDFLineHeight, line, "", "L", false)
				}
				i = end
				continue
			}
		}
		pdf.MultiCell(0, m4PDFLineHeight, lines[i], "", "L", false)
		i++
	}
	var out bytes.Buffer
	if err := pdf.Output(&out); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func m4PDFStanzaHeight(pdf *fpdf.Fpdf, lines []string, width float64) float64 {
	visualLines := 0
	for _, line := range lines {
		count := len(pdf.SplitText(line, width))
		if count == 0 {
			count = 1
		}
		visualLines += count
	}
	return float64(visualLines) * m4PDFLineHeight
}

func m4PDFSupported(face *sfnt.Font, s string) error {
	var buf sfnt.Buffer
	for _, r := range s {
		if r == '\n' {
			continue
		}
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return fmt.Errorf("M4 player PDF: unsupported control character %U", r)
		}
		idx, err := face.GlyphIndex(&buf, r)
		if err != nil || idx == 0 {
			return fmt.Errorf("M4 player PDF: unsupported character %q", r)
		}
	}
	return nil
}
