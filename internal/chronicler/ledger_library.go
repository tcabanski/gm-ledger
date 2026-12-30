// SPDX-License-Identifier: GPL-3.0-or-later
// Bounded, worker-local approved reference library for managed Ledger runs.

package chronicler

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

const (
	adapterMaxLibrarySources     = 16
	adapterMaxLibrarySourceBytes = int64(256 << 10)
	adapterMaxLibraryTotalBytes  = int64(1 << 20)
	adapterMaxLibraryParts       = 512
	adapterMaxLibraryTotalParts  = 1024
)

// LedgerLibrarySource is one explicit, launcher-approved local reference.
type LedgerLibrarySource struct {
	Path       string `json:"path"`
	Role       string `json:"role"`
	Scope      string `json:"scope"`
	Restricted string `json:"restricted,omitempty"`
	Number     int    `json:"number"`
}

func adapterLibraryPath(raw string) (string, error) {
	if raw == "" || !filepath.IsAbs(raw) || filepath.Clean(raw) != raw ||
		!utf8.ValidString(raw) || strings.ContainsRune(raw, 0) ||
		strings.Contains(raw, "\\") || strings.ContainsFunc(raw, unicode.IsControl) {
		return "", errors.New("invalid library path")
	}
	if root := os.Getenv("LEDGER_SANDBOX"); root != "" {
		if !filepath.IsAbs(root) || filepath.Clean(root) != root {
			return "", errors.New("invalid library sandbox")
		}
		rel, err := filepath.Rel(root, raw)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || !filepath.IsLocal(rel) {
			return "", errors.New("library path outside sandbox")
		}
	}
	parts := strings.Split(strings.TrimPrefix(raw, string(filepath.Separator)), string(filepath.Separator))
	if len(parts) == 0 {
		return "", errors.New("invalid library path")
	}
	cur := string(filepath.Separator)
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", errors.New("invalid library path")
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("library path unavailable or linked")
		}
		if i < len(parts)-1 {
			if !info.IsDir() {
				return "", errors.New("library parent invalid")
			}
		} else if !info.Mode().IsRegular() {
			return "", errors.New("library source must be a regular file")
		}
	}
	resolved, err := filepath.EvalSymlinks(raw)
	if err != nil || resolved != raw {
		return "", errors.New("library path contains a link")
	}
	return raw, nil
}

func adapterLibraryFileInfo(path string, maxBytes int64) (os.FileInfo, error) {
	info, err := adapterRegular(path, maxBytes, false)
	if err != nil {
		return nil, errors.New("library source invalid")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		return nil, errors.New("linked library source rejected")
	}
	return info, nil
}

func readAdapterLibraryFile(path string, maxBytes int64) ([]byte, error) {
	info, err := adapterLibraryFileInfo(path, maxBytes)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("library source unavailable")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) ||
		!adapterOwner(opened) || opened.Mode().Perm()&0o077 != 0 ||
		opened.Size() < 1 || opened.Size() > maxBytes {
		return nil, errors.New("library source changed")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || int64(len(data)) != opened.Size() || int64(len(data)) > maxBytes {
		return nil, errors.New("library source unreadable or oversized")
	}
	return data, nil
}

func adapterLibrarySource(path string, src LedgerLibrarySource) (librarySource, error) {
	base := librarySource{
		ID:         hash([]byte("ledger-library:" + path)),
		Name:       filepath.Base(path),
		Revision:   1,
		Role:       src.Role,
		Scope:      src.Scope,
		Number:     src.Number,
		Path:       path,
		Restricted: src.Restricted,
	}
	if err := validateLibrarySource(base); err != nil {
		return librarySource{}, errors.New("invalid library source assignment")
	}
	return base, nil
}

func adapterPathsOverlap(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	return a == b ||
		strings.HasPrefix(a, b+string(filepath.Separator)) ||
		strings.HasPrefix(b, a+string(filepath.Separator))
}

func validateLedgerLibrarySpec(spec Spec) error {
	if len(spec.Library) > adapterMaxLibrarySources {
		return errors.New("too many library sources")
	}
	seen := map[string]bool{}
	var total int64
	for _, entry := range spec.Library {
		path, err := adapterLibraryPath(entry.Path)
		if err != nil {
			return errors.New("library source path invalid")
		}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".md", ".markdown", ".txt":
		default:
			return errors.New("library source must be markdown or text")
		}
		if seen[path] {
			return errors.New("duplicate library source path")
		}
		seen[path] = true
		if adapterPathsOverlap(path, spec.StateDir) || path == spec.ModelsPath || path == spec.ArchivePath {
			return errors.New("library source overlaps private inputs")
		}
		if _, err := adapterLibrarySource(path, entry); err != nil {
			return err
		}
		info, err := adapterLibraryFileInfo(path, adapterMaxLibrarySourceBytes)
		if err != nil {
			return err
		}
		total += info.Size()
		if total > adapterMaxLibraryTotalBytes {
			return errors.New("library sources exceed total size limit")
		}
	}
	return nil
}

func adapterReferenceParts(raw []byte) ([]SourcePart, error) {
	text, err := sourceText(raw)
	if err != nil {
		return nil, errors.New("library source is not valid UTF-8 text")
	}
	var b materialBlocks
	lines := strings.Split(text, "\n")
	comment, fence := "", ""
	for i, rawLine := range lines {
		line, trim := rawLine, strings.TrimSpace(rawLine)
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
		hasComment := comment != "" || materialCommentMarker.MatchString(line)
		if hasComment {
			line = materialVisibleLine(line, &comment)
			trim = strings.TrimSpace(line)
		}
		if m := historyHeading.FindStringSubmatch(line); m != nil {
			title := lines[i]
			if hasComment {
				title = line
			}
			if err := b.line("", i+1, len(m[1]), title); err != nil {
				return nil, err
			}
			continue
		}
		if trim == "" {
			if err := b.line("", i+1, 0, ""); err != nil {
				return nil, err
			}
			continue
		}
		if err := b.line(line, i+1, 0, ""); err != nil {
			return nil, err
		}
	}
	if comment != "" || fence != "" {
		return nil, errors.New("unterminated library markdown")
	}
	if err := b.flush(); err != nil {
		return nil, err
	}
	if len(b.parts) == 0 {
		return nil, errors.New("library source has no usable text")
	}
	return b.parts, nil
}

func adapterHistoryParts(base librarySource, raw []byte, target int) ([]SourcePart, error) {
	partsByNumber, err := splitHistory(base.Name, raw, unspecifiedHistory)
	if strings.HasSuffix(strings.ToLower(base.Name), transcriptSuffix) {
		partsByNumber, err = splitHistory(base.Name, raw, base.Number)
	} else if (err != nil || len(partsByNumber) == 0) && base.Number >= 0 {
		if single, singleErr := splitHistory(base.Name, raw, base.Number); singleErr == nil && len(single) > 0 {
			partsByNumber, err = single, nil
		}
	}
	if err != nil {
		return nil, errors.New("library history rejected")
	}
	if len(partsByNumber) == 0 {
		return nil, errors.New("library history has no played sections")
	}
	var numbers []int
	for n := range partsByNumber {
		if n < target {
			numbers = append(numbers, n)
		}
	}
	sort.Ints(numbers)
	var parts []SourcePart
	for _, n := range numbers {
		parts = append(parts, partsByNumber[n]...)
	}
	return parts, nil
}

func adapterLibraryParts(base librarySource, raw []byte, target int) ([]SourcePart, error) {
	if playedRole(base.Role) {
		return adapterHistoryParts(base, raw, target)
	}
	return adapterReferenceParts(raw)
}

func adapterLibraryContent(parts []SourcePart) []byte {
	var content strings.Builder
	for i, part := range parts {
		if i > 0 {
			content.WriteString("\n\n")
		}
		content.WriteString(part.Text)
	}
	return []byte(content.String())
}

func indexLedgerLibrary(ctx context.Context, a *App, spec Spec) error {
	if len(spec.Library) == 0 {
		return nil
	}
	if err := validateLedgerLibrarySpec(spec); err != nil {
		return err
	}
	type preparedSource struct {
		source librarySource
		raw    []byte
		parts  []SourcePart
	}
	var prepared []preparedSource
	totalParts := 0
	for _, entry := range spec.Library {
		if err := ctx.Err(); err != nil {
			return err
		}
		path := entry.Path
		base, err := adapterLibrarySource(path, entry)
		if err != nil {
			return err
		}
		// Future/disabled/at-or-after played sources never enter the index or model context.
		if !libraryEligible(base, spec.Number) {
			continue
		}
		raw, err := readAdapterLibraryFile(path, adapterMaxLibrarySourceBytes)
		if err != nil {
			return err
		}
		parts, err := adapterLibraryParts(base, raw, spec.Number)
		if err != nil {
			return err
		}
		if len(parts) == 0 {
			continue
		}
		if len(parts) > adapterMaxLibraryParts || totalParts+len(parts) > adapterMaxLibraryTotalParts {
			return errors.New("library source exceeds section limit")
		}
		totalParts += len(parts)
		prepared = append(prepared, preparedSource{source: base, raw: adapterLibraryContent(parts), parts: parts})
	}
	if len(prepared) == 0 {
		return nil
	}
	tx, err := a.db.Begin()
	if err != nil {
		return errors.New("library index unavailable")
	}
	defer tx.Rollback()
	for _, item := range prepared {
		var revision int
		if err := tx.QueryRow(`SELECT COALESCE(MAX(revision),0) FROM library_assignments WHERE campaign=? AND id=?`,
			spec.CampaignID, item.source.ID).Scan(&revision); err != nil {
			return errors.New("library assignment revision unavailable")
		}
		item.source.Revision = revision + 1
		item.source.Parts = len(item.parts)
		digest := hash(item.raw)
		material := digest + ":ledger"
		if err := libraryIndex(tx, digest, material, item.raw, item.parts); err != nil {
			return errors.New("library source indexing failed")
		}
		if err := libraryInsert(tx, spec.CampaignID, libraryEntry{librarySource: item.source, Digest: digest, Material: material}); err != nil {
			return errors.New("library source assignment failed")
		}
	}
	if err := tx.Commit(); err != nil {
		return errors.New("library index commit failed")
	}
	return nil
}
