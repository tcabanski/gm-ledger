// SPDX-License-Identifier: GPL-3.0-or-later
package chronicler

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func m4SourceTestVault(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	vault := filepath.Join(base, "vault")
	if err := os.Mkdir(vault, 0o700); err != nil {
		t.Fatal(err)
	}
	return vault
}

func m4SourceTestWrite(t *testing.T, vault, rel string, data []byte) string {
	t.Helper()
	full := filepath.Join(vault, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return full
}

func m4SourceTestDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func m4SourceTestRef(dest string) M4SourceReference {
	return M4SourceReference{Kind: "wikilink", Raw: "[[" + dest + "]]", Destination: dest, Line: 1}
}

func TestM4SourcesResolveNoteLinks(t *testing.T) {
	vault := m4SourceTestVault(t)
	scope := M4SourceScope{VaultRoot: vault, Campaign: "RPG/Campaigns/Test", SharedRoots: []string{"RPG/Shared"}}
	book := []byte("%PDF-1.4 synthetic book bytes\n")
	sharedText := []byte("shared text\n")
	sharedBare := []byte("bare shared book\n")
	m4SourceTestWrite(t, vault, "RPG/Campaigns/Test/Books/Book One.pdf", book)
	m4SourceTestWrite(t, vault, "RPG/Shared/Shared Book.txt", sharedText)
	m4SourceTestWrite(t, vault, "RPG/Shared/Bare Shared.pdf", sharedBare)
	note := []byte("---\nlink: \"[[Ignored Frontmatter.md]]\"\n---\n# Sources\n" +
		"- [[Book One.pdf|Volume I]]\n" +
		"- [Shared](<RPG/Shared/Shared Book.txt#page=12> \"Title\")\n" +
		"- `[[Ignored Inline.md]]`\n" +
		"<!-- [[Ignored Comment.md]] -->\n" +
		"```\n[[Ignored Fence.md]]\n```\n" +
		"## Private notes\n[[Ignored Private.md]]\n" +
		"## Public\n[[Bare Shared.pdf]]\n")
	m4SourceTestWrite(t, vault, "RPG/Campaigns/Test/Sources.md", note)

	out, err := M4ResolveSourceNote(scope, "Sources.md")
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 {
		t.Fatalf("got %d resolved references, want 3: %#v", len(out), out)
	}
	if out[0].Reference.Raw != "[[Book One.pdf|Volume I]]" || out[0].Reference.Alias != "Volume I" ||
		out[0].Reference.Destination != "Book One.pdf" || out[0].Pin.Path != "RPG/Campaigns/Test/Books/Book One.pdf" ||
		out[0].Pin.Digest != m4SourceTestDigest(book) || out[0].Pin.ReaderRevision != M4SourceReaderRevision {
		t.Fatalf("unexpected first resolution: %#v", out[0])
	}
	if out[1].Reference.Kind != "markdown" || out[1].Reference.Page != 12 || out[1].Reference.Fragment != "page=12" ||
		out[1].Pin.Path != "RPG/Shared/Shared Book.txt" || out[1].Pin.Root != "RPG/Shared" ||
		out[1].Pin.Digest != m4SourceTestDigest(sharedText) {
		t.Fatalf("unexpected second resolution: %#v", out[1])
	}
	if out[2].Reference.Destination != "Bare Shared.pdf" || out[2].Pin.Path != "RPG/Shared/Bare Shared.pdf" ||
		out[2].Pin.Root != "RPG/Shared" || out[2].Pin.Digest != m4SourceTestDigest(sharedBare) {
		t.Fatalf("unexpected third resolution: %#v", out[2])
	}
	for _, item := range out {
		if err := M4VerifySourcePin(scope, item.Pin); err != nil {
			t.Fatalf("verify %s: %v", item.Pin.Path, err)
		}
	}
	again, err := M4ResolveSourceNote(scope, "Sources.md")
	if err != nil {
		t.Fatal(err)
	}
	for i := range out {
		if !reflect.DeepEqual(out[i].Pin, again[i].Pin) {
			t.Fatalf("resolution not idempotent: %#v != %#v", out[i].Pin, again[i].Pin)
		}
	}
	current, err := os.ReadFile(filepath.Join(vault, "RPG/Campaigns/Test/Sources.md"))
	if err != nil || !reflect.DeepEqual(current, note) {
		t.Fatalf("Sources.md was rewritten: %v %q", err, current)
	}
}

func TestM4SourcesErrorsAndPrivateChoice(t *testing.T) {
	vault := m4SourceTestVault(t)
	scope := M4SourceScope{VaultRoot: vault, Campaign: "RPG/Campaigns/Test", SharedRoots: []string{"RPG/Shared"}}
	m4SourceTestWrite(t, vault, "RPG/Campaigns/Test/Books/Dup.pdf", []byte("campaign dup\n"))
	m4SourceTestWrite(t, vault, "RPG/Shared/Shared/Dup.pdf", []byte("shared dup\n"))
	m4SourceTestWrite(t, vault, "RPG/Campaigns/Test/Same.txt", []byte("text\n"))
	m4SourceTestWrite(t, vault, "RPG/Campaigns/Test/Same.md", []byte("markdown\n"))
	m4SourceTestWrite(t, vault, "RPG/Campaigns/Test/Book.epub", []byte("unsupported\n"))
	m4SourceTestWrite(t, vault, "RPG/Campaigns/Test/Books/Unique.PDF", []byte("case unique\n"))

	_, err := M4ResolveSource(scope, m4SourceTestRef("Missing.pdf"))
	if !errors.Is(err, ErrM4SourceMissing) {
		t.Fatalf("missing error = %v", err)
	}
	var srcErr *M4SourceError
	if !errors.As(err, &srcErr) || len(srcErr.Candidates) != 0 {
		t.Fatalf("missing error lacks empty candidates: %#v", err)
	}

	_, err = M4ResolveSource(scope, m4SourceTestRef("Dup.pdf"))
	if !errors.Is(err, ErrM4SourceAmbiguous) || !errors.As(err, &srcErr) || len(srcErr.Candidates) != 2 ||
		srcErr.Candidates[0].Path != "RPG/Campaigns/Test/Books/Dup.pdf" ||
		srcErr.Candidates[1].Path != "RPG/Shared/Shared/Dup.pdf" {
		t.Fatalf("duplicate error = %#v", err)
	}
	chosen, err := M4ResolveSource(scope, m4SourceTestRef("RPG/Campaigns/Test/Books/Dup.pdf"))
	if err != nil || chosen.Root != scope.Campaign || chosen.Path != "RPG/Campaigns/Test/Books/Dup.pdf" {
		t.Fatalf("private explicit choice = %#v, %v", chosen, err)
	}

	_, err = M4ResolveSource(scope, m4SourceTestRef("Same"))
	if !errors.Is(err, ErrM4SourceAmbiguous) || !errors.As(err, &srcErr) || len(srcErr.Candidates) != 2 {
		t.Fatalf("omitted-extension duplicate error = %#v", err)
	}
	unique, err := M4ResolveSource(scope, m4SourceTestRef("unique.pdf"))
	if err != nil || unique.Path != "RPG/Campaigns/Test/Books/Unique.PDF" {
		t.Fatalf("case-insensitive unique match = %#v, %v", unique, err)
	}
	_, err = M4ResolveSource(scope, m4SourceTestRef("Book.epub"))
	if !errors.Is(err, ErrM4SourceUnsupported) {
		t.Fatalf("unsupported extension error = %v", err)
	}
	_, err = M4ResolveSource(scope, m4SourceTestRef("https://example.com/Book.pdf"))
	if !errors.Is(err, ErrM4SourceReference) {
		t.Fatalf("remote scheme error = %v", err)
	}
	_, err = M4ResolveSource(scope, m4SourceTestRef("../Shared/Dup.pdf"))
	if !errors.Is(err, ErrM4SourceUnsafe) {
		t.Fatalf("escaping path error = %v", err)
	}
	_, err = M4ResolveSource(scope, m4SourceTestRef("RPG/Campaigns/Other/Book.pdf"))
	if !errors.Is(err, ErrM4SourceForbiddenCampaign) {
		t.Fatalf("cross-campaign error = %v", err)
	}
	_, err = M4ResolveSource(scope, m4SourceTestRef("RPG/Campaigns/Test/Books/Missing.pdf"))
	if !errors.Is(err, ErrM4SourceMissing) {
		t.Fatalf("explicit missing error = %v", err)
	}

	if _, err := M4ExtractSourceReferences([]byte("[[Book.pdf#page=0]]\n")); !errors.Is(err, ErrM4SourceReference) {
		t.Fatalf("invalid page error = %v", err)
	}
	if _, err := M4ExtractSourceReferences([]byte("```\n[[Book.pdf]]\n")); !errors.Is(err, ErrM4SourceReference) {
		t.Fatalf("unterminated fence error = %v", err)
	}
}

func TestM4SourcesRejectsUnsafeRootsAndLinks(t *testing.T) {
	t.Run("symlink and hardlink", func(t *testing.T) {
		vault := m4SourceTestVault(t)
		scope := M4SourceScope{VaultRoot: vault, Campaign: "RPG/Campaigns/Test"}
		real := m4SourceTestWrite(t, vault, "RPG/Campaigns/Test/Real.pdf", []byte("real\n"))
		if err := os.Symlink("Real.pdf", filepath.Join(vault, "RPG/Campaigns/Test/Link.pdf")); err != nil {
			t.Fatal(err)
		}
		if _, err := M4ResolveSource(scope, m4SourceTestRef("Link.pdf")); !errors.Is(err, ErrM4SourceUnsafe) {
			t.Fatalf("symlink bare error = %v", err)
		}
		if _, err := M4ResolveSource(scope, m4SourceTestRef("RPG/Campaigns/Test/Link.pdf")); !errors.Is(err, ErrM4SourceUnsafe) {
			t.Fatalf("symlink explicit error = %v", err)
		}
		if err := os.Link(real, filepath.Join(vault, "RPG/Campaigns/Test/Hard.pdf")); err != nil {
			t.Fatal(err)
		}
		if _, err := M4ResolveSource(scope, m4SourceTestRef("Hard.pdf")); !errors.Is(err, ErrM4SourceUnsafe) {
			t.Fatalf("hardlink bare error = %v", err)
		}
		if _, err := M4ResolveSource(scope, m4SourceTestRef("RPG/Campaigns/Test/Hard.pdf")); !errors.Is(err, ErrM4SourceUnsafe) {
			t.Fatalf("hardlink explicit error = %v", err)
		}
	})

	t.Run("symlinked root", func(t *testing.T) {
		vault := m4SourceTestVault(t)
		m4SourceTestWrite(t, vault, "Real/Book.pdf", []byte("book\n"))
		if err := os.MkdirAll(filepath.Join(vault, "RPG/Campaigns"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(vault, "Real"), filepath.Join(vault, "RPG/Campaigns/Link")); err != nil {
			t.Fatal(err)
		}
		scope := M4SourceScope{VaultRoot: vault, Campaign: "RPG/Campaigns/Link"}
		if _, err := M4ResolveSource(scope, m4SourceTestRef("Book.pdf")); !errors.Is(err, ErrM4SourceUnsafe) {
			t.Fatalf("symlinked campaign root error = %v", err)
		}
	})

	t.Run("scope validation", func(t *testing.T) {
		vault := m4SourceTestVault(t)
		m4SourceTestWrite(t, vault, "RPG/Campaigns/Test/Book.pdf", []byte("book\n"))
		for _, campaign := range []string{"RPG/Campaigns/.Hidden", "RPG/Campaigns/Private", "/abs", "RPG/../Other"} {
			scope := M4SourceScope{VaultRoot: vault, Campaign: campaign}
			if _, err := M4ResolveSource(scope, m4SourceTestRef("Book.pdf")); !errors.Is(err, ErrM4SourceScope) {
				t.Fatalf("campaign %q error = %v", campaign, err)
			}
		}
		missing := M4SourceScope{VaultRoot: vault, Campaign: "RPG/Campaigns/Missing"}
		if _, err := M4ResolveSource(missing, m4SourceTestRef("Book.pdf")); !errors.Is(err, ErrM4SourceMissing) {
			t.Fatalf("missing campaign error = %v", err)
		}
		overlap := M4SourceScope{VaultRoot: vault, Campaign: "RPG/Campaigns/Test", SharedRoots: []string{"RPG/Campaigns/Test/Books"}}
		if _, err := M4ResolveSource(overlap, m4SourceTestRef("Book.pdf")); !errors.Is(err, ErrM4SourceScope) {
			t.Fatalf("overlapping root error = %v", err)
		}
		many := M4SourceScope{VaultRoot: vault, Campaign: "RPG/Campaigns/Test"}
		for i := 0; i < m4MaxSourceSharedRoots+1; i++ {
			many.SharedRoots = append(many.SharedRoots, fmt.Sprintf("Shared%d", i))
		}
		if _, err := M4ResolveSource(many, m4SourceTestRef("Book.pdf")); !errors.Is(err, ErrM4SourceLimit) {
			t.Fatalf("shared root cap error = %v", err)
		}
	})
}

func TestM4SourcesVerifyAndBounds(t *testing.T) {
	t.Run("verify changes", func(t *testing.T) {
		vault := m4SourceTestVault(t)
		scope := M4SourceScope{VaultRoot: vault, Campaign: "RPG/Campaigns/Test", SharedRoots: []string{"RPG/Shared"}}
		if err := os.MkdirAll(filepath.Join(vault, "RPG/Campaigns/Test"), 0o755); err != nil {
			t.Fatal(err)
		}
		original := []byte("shared original\n")
		full := m4SourceTestWrite(t, vault, "RPG/Shared/Book.pdf", original)
		pin, err := M4ResolveSource(scope, m4SourceTestRef("Book.pdf"))
		if err != nil {
			t.Fatal(err)
		}
		if err := M4VerifySourcePin(scope, pin); err != nil {
			t.Fatalf("initial verify: %v", err)
		}
		oldReader := pin
		oldReader.ReaderRevision = "r1"
		if err := M4VerifySourcePin(scope, oldReader); !errors.Is(err, ErrM4SourceReaderVersion) {
			t.Fatalf("reader revision error = %v", err)
		}
		m4SourceTestWrite(t, vault, "RPG/Shared/Book.pdf", []byte("shared modified"))
		if err := M4VerifySourcePin(scope, pin); !errors.Is(err, ErrM4SourceChanged) {
			t.Fatalf("digest change error = %v", err)
		}
		replacement := filepath.Join(filepath.Dir(full), "replacement.tmp")
		if err := os.WriteFile(replacement, original, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(full); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, full); err != nil {
			t.Fatal(err)
		}
		if err := M4VerifySourcePin(scope, pin); !errors.Is(err, ErrM4SourceChanged) {
			t.Fatalf("target identity change error = %v", err)
		}
		fresh, err := M4ResolveSource(scope, m4SourceTestRef("Book.pdf"))
		if err != nil {
			t.Fatal(err)
		}
		noShared := M4SourceScope{VaultRoot: vault, Campaign: "RPG/Campaigns/Test"}
		if err := M4VerifySourcePin(noShared, fresh); !errors.Is(err, ErrM4SourceChanged) {
			t.Fatalf("grant change error = %v", err)
		}
	})

	t.Run("depth cap", func(t *testing.T) {
		vault := m4SourceTestVault(t)
		scope := M4SourceScope{VaultRoot: vault, Campaign: "RPG/Campaigns/Test"}
		deep := "RPG/Campaigns/Test"
		for i := 0; i <= maxSourceDepth; i++ {
			deep += fmt.Sprintf("/d%d", i)
		}
		m4SourceTestWrite(t, vault, deep+"/Book.pdf", []byte("deep\n"))
		if _, err := M4ResolveSource(scope, m4SourceTestRef("Book.pdf")); !errors.Is(err, ErrM4SourceLimit) {
			t.Fatalf("depth cap error = %v", err)
		}
	})

	t.Run("candidate cap", func(t *testing.T) {
		vault := m4SourceTestVault(t)
		scope := M4SourceScope{VaultRoot: vault, Campaign: "RPG/Campaigns/Test"}
		total := m4MaxSourceCandidates + 2
		for i := 0; i < total; i++ {
			m4SourceTestWrite(t, vault, fmt.Sprintf("RPG/Campaigns/Test/d%02d/Dup.pdf", i), []byte("dup\n"))
		}
		_, err := M4ResolveSource(scope, m4SourceTestRef("Dup.pdf"))
		var srcErr *M4SourceError
		if !errors.Is(err, ErrM4SourceAmbiguous) || !errors.As(err, &srcErr) ||
			len(srcErr.Candidates) != m4MaxSourceCandidates || srcErr.Total != total {
			t.Fatalf("candidate cap error = %#v", err)
		}
	})
}
