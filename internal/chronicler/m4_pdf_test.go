// SPDX-License-Identifier: GPL-3.0-or-later
package chronicler

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestM4PlayerPDFProductionBytes(t *testing.T) {
	base := Document{
		Kind: "limerick", State: "accepted", Revision: 2, Used: 1, Max: 3,
		Findings: []string{"private feedback sentinel"},
		Review:   []byte(`{"secret":"review sentinel"}`),
		Text:     "There once was Éowyn at night\nWho wandered by blue lantern light\nShe opened the door\nTo find something more\nAnd returned with the dawn still in sight",
	}
	first, err := RenderM4PlayerPDF("The Crossing", base)
	if err != nil {
		t.Fatalf("render limerick: %v", err)
	}
	if !bytes.HasPrefix(first, []byte("%PDF-")) || len(first) < 1000 {
		t.Fatalf("not a PDF: %d bytes", len(first))
	}
	second, err := RenderM4PlayerPDF("The Crossing", base)
	if err != nil || !bytes.Equal(first, second) {
		t.Fatalf("render is not deterministic: err=%v equal=%v", err, bytes.Equal(first, second))
	}
	for _, leak := range []string{"private feedback sentinel", "review sentinel", "accepted with warnings"} {
		if bytes.Contains(first, []byte(leak)) {
			t.Fatalf("PDF leaked private value %q", leak)
		}
	}

	for _, kind := range []string{"full", "dramatic", "snarky", "limerick", "campaign so far"} {
		doc := base
		doc.Kind = kind
		if kind == "limerick" {
			doc.State = "accepted with warnings"
		}
		if out, err := RenderM4PlayerPDF("The Crossing", doc); err != nil || !bytes.HasPrefix(out, []byte("%PDF-")) {
			t.Fatalf("kind %q rejected or invalid: err=%v", kind, err)
		}
	}

	broken := base
	broken.Text = "There once was a crossing at night.\n\nA new paragraph begins."
	flat := base
	flat.Text = "There once was a crossing at night. A new paragraph begins."
	brokenPDF, err := RenderM4PlayerPDF("The Crossing", broken)
	if err != nil {
		t.Fatalf("render breaks: %v", err)
	}
	flatPDF, err := RenderM4PlayerPDF("The Crossing", flat)
	if err != nil {
		t.Fatalf("render flat: %v", err)
	}
	if bytes.Equal(brokenPDF, flatPDF) {
		t.Fatal("paragraph and verse line breaks were flattened")
	}

	long := base
	long.Text = strings.Repeat(strings.Repeat("word ", 40)+"\n", 120)
	if out, err := RenderM4PlayerPDF("The Crossing", long); err != nil || len(out) <= len(first) {
		t.Fatalf("wrapped paginated document failed: err=%v", err)
	}
}

func TestM4PlayerPDFRejectsUnsafeDocuments(t *testing.T) {
	good := Document{Kind: "full", State: "accepted", Text: "Safe prose."}
	cases := []struct {
		name  string
		title string
		doc   Document
	}{
		{"empty title", " ", good},
		{"title newline", "Bad\nTitle", good},
		{"held", "Title", Document{Kind: "full", State: "held", Text: "Held prose."}},
		{"unreviewed", "Title", Document{Kind: "full", State: "in review", Text: "Draft prose."}},
		{"omitted", "Title", Document{Kind: "full", State: "omitted", Text: "Omitted."}},
		{"teaser", "Title", Document{Kind: "teaser", State: "accepted", Text: "Future spoiler."}},
		{"variant", "Title", Document{Kind: "variant", State: "accepted", Text: "Variant."}},
		{"unknown kind", "Title", Document{Kind: "other", State: "accepted", Text: "Other."}},
		{"empty text", "Title", Document{Kind: "full", State: "accepted", Text: " \n\t"}},
		{"invalid utf8", "Title", Document{Kind: "full", State: "accepted", Text: string([]byte{0xff})}},
		{"unsupported glyph", "Title", Document{Kind: "full", State: "accepted", Text: "A 😀 appears."}},
	}
	for _, tc := range cases {
		if out, err := RenderM4PlayerPDF(tc.title, tc.doc); err == nil || out != nil {
			t.Fatalf("%s: expected rejection, got %d bytes", tc.name, len(out))
		}
	}
}

func TestM4PlayerPDFKeepsLimerickStanzasTogether(t *testing.T) {
	pdftotext, err := exec.LookPath("pdftotext")
	if err != nil {
		t.Skipf("pdftotext unavailable: %v", err)
	}
	var stanzas, expected []string
	for stanza := 1; stanza <= 15; stanza++ {
		lines := make([]string, 5)
		for line := range lines {
			lines[line] = fmt.Sprintf("Stanza %02d line %d", stanza, line+1)
			expected = append(expected, lines[line])
		}
		stanzas = append(stanzas, strings.Join(lines, "\n"))
	}
	out, err := RenderM4PlayerPDF("The Crossing", Document{
		Kind: "limerick", State: "accepted", Text: strings.Join(stanzas, "\n\n"),
	})
	if err != nil {
		t.Fatalf("render limerick stanzas: %v", err)
	}
	path := filepath.Join(t.TempDir(), "stanzas.pdf")
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatalf("write rendered PDF: %v", err)
	}
	extracted, err := exec.Command(pdftotext, "-layout", path, "-").Output()
	if err != nil {
		t.Fatalf("extract rendered PDF with pdftotext: %v", err)
	}
	pages := strings.Split(string(extracted), "\f")
	for len(pages) > 0 && strings.TrimSpace(pages[len(pages)-1]) == "" {
		pages = pages[:len(pages)-1]
	}
	if len(pages) < 2 {
		t.Fatalf("expected multiple pages, got %d", len(pages))
	}
	normalize := func(line string) string { return strings.Join(strings.Fields(line), " ") }
	seen := make(map[string]bool)
	next := 0
	for pageIndex, page := range pages {
		var body []string
		for _, raw := range strings.Split(page, "\n") {
			line := normalize(raw)
			if line == "" {
				continue
			}
			if pageIndex == 0 && line == "The Crossing" {
				continue
			}
			body = append(body, line)
		}
		if len(body) == 0 || len(body)%5 != 0 {
			t.Fatalf("page %d has %d body text lines, want a positive multiple of 5", pageIndex+1, len(body))
		}
		for _, line := range body {
			if seen[line] {
				t.Fatalf("page %d repeats line %q", pageIndex+1, line)
			}
			if next >= len(expected) || line != expected[next] {
				t.Fatalf("page %d has unexpected line %q, want %q", pageIndex+1, line, expected[min(next, len(expected)-1)])
			}
			seen[line] = true
			next++
		}
	}
	if next != len(expected) {
		t.Fatalf("rendered %d body text lines, want %d", next, len(expected))
	}
}

func TestM4PlayerPDFRejectsOversizeLimerickStanza(t *testing.T) {
	doc := Document{
		Kind: "limerick", State: "accepted",
		Text: strings.Join([]string{
			strings.Repeat("word ", 2000), "Line two", "Line three", "Line four", "Line five",
		}, "\n"),
	}
	if out, err := RenderM4PlayerPDF("The Crossing", doc); err == nil || out != nil {
		t.Fatalf("expected oversize stanza rejection, got %d bytes err=%v", len(out), err)
	}
}
