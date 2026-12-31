// SPDX-License-Identifier: GPL-3.0-or-later
// M4.1 worker-private scoped source resolver. Read-only metadata and pins; it
// never writes documents, rewrites Sources.md or imports library content.

package chronicler

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

const (
	m4MaxSourceSharedRoots = 32
	m4MaxSourceReferences  = maxSourceEntries
	m4MaxSourceCandidates  = 64
	m4MaxSourceNoteBytes   = int64(maxMaterialText)
	m4MaxSourcePathBytes   = 4096
)

var M4SourceReaderRevision = initialLibraryReaderRevision

var (
	ErrM4SourceScope             = errors.New("M4 source scope invalid")
	ErrM4SourceUnsafe            = errors.New("M4 source path unsafe")
	ErrM4SourceForbiddenCampaign = errors.New("M4 source campaign forbidden")
	ErrM4SourceMissing           = errors.New("M4 source missing")
	ErrM4SourceAmbiguous         = errors.New("M4 source ambiguous")
	ErrM4SourceChanged           = errors.New("M4 source changed")
	ErrM4SourceReaderVersion     = errors.New("M4 source reader version changed")
	ErrM4SourceLimit             = errors.New("M4 source limit exceeded")
	ErrM4SourceReference         = errors.New("M4 source reference invalid")
	ErrM4SourceUnsupported       = errors.New("M4 source format unsupported")
	ErrM4SourceInvalid           = errors.New("M4 source invalid")
)

// M4SourceScope binds one exact vault-relative campaign folder and optional
// approved shared read-only subtrees. Absolute host paths are never returned.
type M4SourceScope struct {
	VaultRoot   string   `json:"vaultRoot"`
	Campaign    string   `json:"campaign"`
	SharedRoots []string `json:"sharedRoots,omitempty"`
}

// M4SourceReference preserves link provenance. Destination excludes alias and
// fragment; Page is non-zero only for a valid #page=<positive integer> part.
type M4SourceReference struct {
	Raw         string `json:"raw"`
	Destination string `json:"destination"`
	Alias       string `json:"alias,omitempty"`
	Fragment    string `json:"fragment,omitempty"`
	Page        int    `json:"page,omitempty"`
	Kind        string `json:"kind"`
	Line        int    `json:"line"`
}

// M4SourceCandidate is one permitted vault-relative path for a private choice.
type M4SourceCandidate struct {
	Path string `json:"path"`
	Root string `json:"root"`
	Name string `json:"name"`
}

// M4SourceError reports missing or ambiguous metadata references without
// exposing absolute host paths. Candidates are bounded and sorted by Path.
type M4SourceError struct {
	Kind       error
	Reference  string
	Candidates []M4SourceCandidate
	Total      int
	Detail     string
}

func (e *M4SourceError) Error() string {
	msg := e.Kind.Error()
	if e.Reference != "" {
		msg += ": " + e.Reference
	}
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	if len(e.Candidates) > 0 {
		paths := make([]string, len(e.Candidates))
		for i, c := range e.Candidates {
			paths[i] = c.Path
		}
		msg += " (candidates: " + strings.Join(paths, ", ") + ")"
		if e.Total > len(e.Candidates) {
			msg += fmt.Sprintf(" and %d more", e.Total-len(e.Candidates))
		}
	}
	return msg
}

func (e *M4SourceError) Unwrap() error { return e.Kind }

// M4SourcePin freezes target path, file identity, SHA-256 and reader revision.
// M4VerifySourcePin rechecks path, grant, identity and digest before reuse.
type M4SourcePin struct {
	Path           string `json:"path"`
	Root           string `json:"root"`
	Name           string `json:"name"`
	Digest         string `json:"digest"`
	ReaderRevision string `json:"readerRevision"`
	Size           int64  `json:"size"`
	Device         uint64 `json:"device"`
	Inode          uint64 `json:"inode"`
}

type M4ResolvedSource struct {
	Reference M4SourceReference `json:"reference"`
	Pin       M4SourcePin       `json:"pin"`
}

var m4SourceScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)

func m4SourceControl(s string) bool {
	return !utf8.ValidString(s) || strings.ContainsAny(s, "\\\x00") || strings.ContainsFunc(s, unicode.IsControl)
}

func m4SourceRemote(dest string) bool {
	return strings.HasPrefix(dest, "//") || m4SourceScheme.MatchString(dest)
}

// m4ValidateSourceRel accepts only clean slash-separated relative paths with
// no hidden/private/backup components.
func m4ValidateSourceRel(raw string) (string, error) {
	if raw == "" || len(raw) > m4MaxSourcePathBytes || m4SourceControl(raw) || strings.TrimSpace(raw) != raw ||
		strings.HasPrefix(raw, "/") || strings.HasSuffix(raw, "/") {
		return "", errors.New("invalid relative source path")
	}
	parts := strings.Split(raw, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.HasPrefix(part, ".") || len(part) > 255 {
			return "", errors.New("invalid source path component")
		}
		if privateHistoryTitle(part) || backupFileTrailer(part) {
			return "", errors.New("private or backup source path component")
		}
	}
	return raw, nil
}

func m4ValidateSourceName(name string) error {
	if name == "" || name == "." || name == ".." || len(name) > 255 || m4SourceControl(name) ||
		strings.ContainsAny(name, "/") || strings.HasPrefix(name, ".") || strings.TrimSpace(name) != name {
		return errors.New("invalid source name")
	}
	if privateHistoryTitle(name) || excludedSourceTitle(name) {
		return errors.New("private, planning or backup source name")
	}
	return nil
}

func m4SourceExcludedSection(label string) bool {
	return excludedSourceTitle(label) || historyStatusTitle(label)
}

func m4SourceMarkdownTarget(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "<") {
		if end := strings.IndexByte(raw, '>'); end > 0 {
			return raw[1:end]
		}
		return ""
	}
	// Strip an optional Markdown link title: path "title" or path 'title'.
	for i := 0; i < len(raw); i++ {
		if raw[i] != ' ' && raw[i] != '\t' {
			continue
		}
		rest := strings.TrimSpace(raw[i:])
		if len(rest) >= 2 && (rest[0] == '"' && rest[len(rest)-1] == '"' || rest[0] == '\'' && rest[len(rest)-1] == '\'') {
			return strings.TrimSpace(raw[:i])
		}
	}
	return raw
}

func m4ParseSourceReference(kind, raw, target, alias string, line int) (M4SourceReference, error) {
	target = strings.TrimSpace(target)
	if kind == "wikilink" {
		target = strings.ReplaceAll(target, `\|`, "|")
		if i := strings.IndexByte(target, '|'); i >= 0 {
			alias = target[i+1:]
			target = target[:i]
		}
	} else {
		target = m4SourceMarkdownTarget(target)
		alias = strings.TrimSpace(alias)
	}
	ref := M4SourceReference{Raw: raw, Alias: alias, Kind: kind, Line: line}
	before, fragment, _ := strings.Cut(target, "#")
	ref.Fragment = fragment
	decoded, err := url.PathUnescape(strings.TrimSpace(before))
	if err != nil || decoded == "" || m4SourceControl(decoded) || strings.Contains(decoded, "#") {
		return M4SourceReference{}, errors.New("invalid or empty destination")
	}
	if m4SourceRemote(decoded) {
		// Keep remote references visible to the resolver so it can reject them.
		ref.Destination = decoded
		return ref, nil
	}
	ref.Destination = decoded
	if fragment != "" && strings.Contains(strings.ToLower(fragment), "page=") {
		lower := strings.ToLower(fragment)
		if !strings.HasPrefix(lower, "page=") {
			return M4SourceReference{}, errors.New("page fragment must begin with page=")
		}
		value := fragment[len("page="):]
		page, err := strconv.Atoi(value)
		if err != nil || page < 1 || page > maxSourcePages {
			return M4SourceReference{}, errors.New("invalid page fragment")
		}
		ref.Page = page
	}
	return ref, nil
}

// m4SourceStripInlineCode removes backtick code spans before scanning links.
func m4SourceStripInlineCode(line string) string {
	var out strings.Builder
	for i := 0; i < len(line); {
		if line[i] != '`' {
			out.WriteByte(line[i])
			i++
			continue
		}
		j := i
		for j < len(line) && line[j] == '`' {
			j++
		}
		run := line[i:j]
		if end := strings.Index(line[j:], run); end >= 0 {
			out.WriteString(strings.Repeat(" ", end+j+len(run)-i))
			i = j + end + len(run)
			continue
		}
		out.WriteString(run)
		i = j
	}
	return out.String()
}

// M4ExtractSourceReferences parses Markdown and WikiLinks from one note while
// excluding frontmatter, comments, code and planning/private sections.
func M4ExtractSourceReferences(raw []byte) ([]M4SourceReference, error) {
	if int64(len(raw)) > m4MaxSourceNoteBytes {
		return nil, ErrM4SourceLimit
	}
	text, err := sourceText(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrM4SourceReference, err)
	}
	lines := strings.Split(text, "\n")
	comment, fence := "", ""
	front, first := false, true
	excludedLevel := 0
	var refs []M4SourceReference
	for i, rawLine := range lines {
		trim := strings.TrimSpace(rawLine)
		if first && trim != "" {
			first, front = false, trim == "---"
			if front {
				continue
			}
		}
		if front {
			if trim == "---" || trim == "..." {
				front = false
			}
			continue
		}
		if fence != "" {
			if strings.HasPrefix(trim, fence) && strings.Trim(trim, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		if comment == "" && (strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~")) {
			fence = trim[:len(trim)-len(strings.TrimLeft(trim, trim[:1]))]
			continue
		}
		line := rawLine
		if comment != "" || materialCommentMarker.MatchString(line) {
			line = materialVisibleLine(line, &comment)
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		if m := historyHeading.FindStringSubmatch(line); m != nil {
			label := strings.TrimSpace(materialClosingHashes.ReplaceAllString(m[2], ""))
			level := len(m[1])
			if excludedLevel > 0 && level <= excludedLevel {
				excludedLevel = 0
			}
			if excludedLevel == 0 && m4SourceExcludedSection(label) {
				excludedLevel = level
			}
			if excludedLevel > 0 {
				continue
			}
		} else if excludedLevel > 0 {
			continue
		}
		line = m4SourceStripInlineCode(line)
		for _, m := range sourceLinks.FindAllStringSubmatch(line, -1) {
			if len(refs) >= m4MaxSourceReferences {
				return nil, ErrM4SourceLimit
			}
			kind, target, alias := "markdown", m[3], m[2]
			if len(m[1]) > 0 {
				kind, target, alias = "wikilink", m[1], ""
			}
			ref, err := m4ParseSourceReference(kind, m[0], target, alias, i+1)
			if err != nil {
				return nil, fmt.Errorf("%w: line %d: %v", ErrM4SourceReference, i+1, err)
			}
			refs = append(refs, ref)
		}
	}
	if front {
		return nil, fmt.Errorf("%w: unterminated frontmatter", ErrM4SourceReference)
	}
	if comment != "" || fence != "" {
		return nil, fmt.Errorf("%w: unterminated comment or code fence", ErrM4SourceReference)
	}
	return refs, nil
}

func m4SourceMaxBytes(name string) int64 {
	if strings.EqualFold(filepath.Ext(name), ".pdf") {
		return maxPDFBytes
	}
	return maxMaterialBytes
}

// m4OpenSourceFile safely opens one regular, singly-linked file inside a
// rooted vault. Parent handles are closed; the returned file stays open.
func m4OpenSourceFile(root *os.Root, vaultRel string) (*os.File, os.FileInfo, int64, error) {
	parent, name, err := releaseParent(root, filepath.FromSlash(vaultRel), false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, 0, fmt.Errorf("%w: %s", ErrM4SourceMissing, vaultRel)
		}
		return nil, nil, 0, fmt.Errorf("%w: %v", ErrM4SourceUnsafe, err)
	}
	defer parent.Close()
	info, err := parent.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, 0, fmt.Errorf("%w: %s", ErrM4SourceMissing, vaultRel)
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || !m4SourceSingleLink(info) {
		return nil, nil, 0, fmt.Errorf("%w: %s", ErrM4SourceUnsafe, vaultRel)
	}
	f, err := parent.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, 0, fmt.Errorf("%w: %s", ErrM4SourceMissing, vaultRel)
		}
		return nil, nil, 0, fmt.Errorf("%w: %v", ErrM4SourceUnsafe, err)
	}
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) || !m4SourceSingleLink(opened) {
		f.Close()
		return nil, nil, 0, fmt.Errorf("%w: %s changed", ErrM4SourceUnsafe, vaultRel)
	}
	if opened.Size() < 1 {
		f.Close()
		return nil, nil, 0, fmt.Errorf("%w: empty source %s", ErrM4SourceInvalid, vaultRel)
	}
	limit := m4SourceMaxBytes(name)
	if opened.Size() > limit {
		f.Close()
		return nil, nil, 0, fmt.Errorf("%w: %s", ErrM4SourceLimit, vaultRel)
	}
	return f, opened, limit, nil
}
