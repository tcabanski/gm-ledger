// SPDX-License-Identifier: GPL-3.0-or-later
// Bounded, worker-local approved reference library for managed Ledger runs.

package chronicler

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	adapterMaxLibrarySources       = 16
	adapterMaxLibrarySourceBytes   = int64(256 << 10)
	adapterMaxLibraryTotalBytes    = int64(1 << 20)
	adapterMaxLibraryPDFBytes      = int64(maxPDFBytes)
	adapterMaxLibraryPDFTotalBytes = int64(maxPDFBytes)
	adapterMaxLibraryParts         = 512
	adapterMaxLibraryTotalParts    = 1024
	adapterPDFExtractTimeout       = 30 * time.Second
)

func adapterLibraryMaxBytes(path string) int64 {
	if strings.EqualFold(filepath.Ext(path), ".pdf") {
		return adapterMaxLibraryPDFBytes
	}
	return adapterMaxLibrarySourceBytes
}

func adapterPDFSignature(path string) error {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return errors.New("library PDF invalid")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !adapterOwner(info) ||
		info.Mode().Perm()&0o077 != 0 || info.Size() < 8 {
		return errors.New("library PDF invalid")
	}
	head := make([]byte, 5)
	if _, err := io.ReadFull(file, head); err != nil || string(head) != "%PDF-" {
		return errors.New("library PDF invalid")
	}
	tailSize := min(info.Size(), int64(1024))
	tail := make([]byte, tailSize)
	if _, err := file.ReadAt(tail, info.Size()-tailSize); err != nil ||
		!bytes.HasSuffix(bytes.TrimSpace(tail), []byte("%%EOF")) {
		return errors.New("library PDF invalid")
	}
	return nil
}

// LedgerLibrarySource is one explicit, launcher-approved local reference.
type LedgerLibrarySource struct {
	Path       string       `json:"path"`
	Role       string       `json:"role"`
	Scope      string       `json:"scope"`
	Restricted string       `json:"restricted,omitempty"`
	Number     int          `json:"number"`
	Pin        *M4SourcePin `json:"-"`
}

func verifyLedgerLibraryPin(spec Spec, entry LedgerLibrarySource, raw []byte, info os.FileInfo) error {
	pin := entry.Pin
	if pin == nil {
		return nil
	}
	if pin.Path == "" || pin.Root == "" || pin.Name == "" || pin.ReaderRevision == "" || pin.Digest == "" ||
		m4SourceControl(pin.Path) || m4SourceRemote(pin.Path) || !m4SourceHasPrefix(pin.Path, pin.Root) ||
		pin.Path == pin.Root || filepath.Base(pin.Path) != pin.Name {
		return errors.New("library source pin invalid")
	}
	expected := filepath.Join(filepath.Clean(spec.VaultDir), filepath.FromSlash(pin.Path))
	if filepath.Clean(entry.Path) != expected {
		return errors.New("library source pin mismatch")
	}
	if info == nil || info.Size() != pin.Size {
		return errors.New("library source changed")
	}
	dev, ino, ok := m4StatIdentity(info)
	if !ok || dev != pin.Device || ino != pin.Inode {
		return errors.New("library source changed")
	}
	if raw != nil && (int64(len(raw)) != pin.Size || hash(raw) != pin.Digest) {
		return errors.New("library source changed")
	}
	return nil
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

func readAdapterLibraryFile(path string, maxBytes int64) ([]byte, os.FileInfo, error) {
	info, err := adapterLibraryFileInfo(path, maxBytes)
	if err != nil {
		return nil, nil, err
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, errors.New("library source unavailable")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) ||
		!adapterOwner(opened) || opened.Mode().Perm()&0o077 != 0 ||
		opened.Size() < 1 || opened.Size() > maxBytes {
		return nil, nil, errors.New("library source changed")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || int64(len(data)) != opened.Size() || int64(len(data)) > maxBytes {
		return nil, nil, errors.New("library source unreadable or oversized")
	}
	after, err := file.Stat()
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(opened, after) ||
		!os.SameFile(info, after) || after.Size() != opened.Size() ||
		!after.ModTime().Equal(opened.ModTime()) {
		return nil, nil, errors.New("library source changed")
	}
	return data, after, nil
}

func adapterLibrarySource(path string, src LedgerLibrarySource) (librarySource, error) {
	base := librarySource{
		ID:             hash([]byte("ledger-library:" + path)),
		Name:           filepath.Base(path),
		Revision:       1,
		Role:           src.Role,
		Scope:          src.Scope,
		Number:         src.Number,
		Path:           path,
		Restricted:     src.Restricted,
		ReaderRevision: currentLibraryReaderRevision(),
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
	var total, pdfTotal int64
	for _, entry := range spec.Library {
		path, err := adapterLibraryPath(entry.Path)
		if err != nil {
			return errors.New("library source path invalid")
		}
		ext := strings.ToLower(filepath.Ext(path))
		switch ext {
		case ".md", ".markdown", ".txt", ".pdf":
		default:
			return errors.New("library source must be markdown, text or PDF")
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
		info, err := adapterLibraryFileInfo(path, adapterLibraryMaxBytes(path))
		if err != nil {
			return err
		}
		if err := verifyLedgerLibraryPin(spec, entry, nil, info); err != nil {
			return err
		}
		if ext == ".pdf" {
			if err := adapterPDFSignature(path); err != nil {
				return err
			}
			pdfTotal += info.Size()
			if pdfTotal > adapterMaxLibraryPDFTotalBytes {
				return errors.New("library PDF sources exceed total size limit")
			}
			continue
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

func adapterLibraryProjection(parts []SourcePart) string {
	var projection strings.Builder
	write := func(value string) {
		projection.WriteString(strconv.Itoa(len(value)))
		projection.WriteByte(':')
		projection.WriteString(value)
	}
	for _, part := range parts {
		write(part.Locator)
		write(part.Heading)
		write(part.Text)
		write(strconv.Itoa(part.Page))
		write(strconv.Itoa(part.Start))
		write(strconv.Itoa(part.End))
	}
	return hash([]byte(projection.String()))
}

type adapterPDFBuffer struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func (b *adapterPDFBuffer) Write(p []byte) (int, error) {
	if b.overflow {
		return len(p), nil
	}
	if b.buf.Len()+len(p) > b.limit {
		b.overflow = true
		b.buf.Reset()
		return len(p), nil
	}
	return b.buf.Write(p)
}

// extractAdapterPDFText runs the local poppler reader with explicit bounds on
// input pages, runtime and output. Original bytes are staged privately so the
// extractor reads the exact bytes that were pinned.
func extractAdapterPDFText(ctx context.Context, stateDir string, raw []byte) (string, error) {
	if !bytes.HasPrefix(raw, []byte("%PDF-")) {
		return "", errors.New("library PDF invalid")
	}
	bin, err := exec.LookPath("pdftotext")
	if err != nil {
		return "", errors.New("library PDF reader unavailable")
	}
	file, err := os.CreateTemp(stateDir, ".library-pdf-*")
	if err != nil && stateDir != "" {
		file, err = os.CreateTemp("", ".library-pdf-*")
	}
	if err != nil {
		return "", errors.New("library PDF staging unavailable")
	}
	path := file.Name()
	defer os.Remove(path)
	_, writeErr := file.Write(raw)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		return "", errors.New("library PDF staging failed")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, adapterPDFExtractTimeout)
	defer cancel()
	var out, stderr adapterPDFBuffer
	out.limit = maxPDFText
	stderr.limit = 4096
	cmd := exec.CommandContext(runCtx, bin, "-q", "-layout", "-enc", "UTF-8",
		"-f", "1", "-l", strconv.Itoa(maxSourcePages+1), path, "-")
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", errors.New("library PDF extraction failed")
	}
	if out.overflow {
		return "", errors.New("library PDF text exceeds size limit")
	}
	text, err := sourceText(out.buf.Bytes())
	if err != nil || len(text) > maxPDFText {
		return "", errors.New("library PDF text invalid")
	}
	return text, nil
}

func adapterPDFParts(text string) ([]SourcePart, error) {
	pages := strings.Split(text, "\f")
	if len(pages) > 0 && pages[len(pages)-1] == "" {
		pages = pages[:len(pages)-1]
	}
	if len(pages) > maxSourcePages {
		return nil, errors.New("library PDF exceeds page limit")
	}
	var blocks materialBlocks
	linesTotal := 0
	for pageIndex, page := range pages {
		if strings.TrimSpace(page) == "" {
			continue
		}
		if err := blocks.flush(); err != nil {
			return nil, errors.New("library PDF exceeds section limit")
		}
		blocks.page = pageIndex + 1
		for lineIndex, rawLine := range strings.Split(page, "\n") {
			linesTotal++
			if linesTotal > maxPDFLines {
				return nil, errors.New("library PDF exceeds line limit")
			}
			line := strings.TrimRight(rawLine, " \t")
			if heading := historyHeading.FindStringSubmatch(strings.TrimLeft(line, " \t")); heading != nil {
				title := strings.TrimSpace(materialClosingHashes.ReplaceAllString(heading[2], ""))
				if title != "" {
					if err := blocks.line("", lineIndex+1, len(heading[1]), title); err != nil {
						return nil, errors.New("library PDF heading invalid")
					}
					continue
				}
			}
			if err := blocks.line(line, lineIndex+1, 0, ""); err != nil {
				return nil, errors.New("library PDF section invalid")
			}
		}
	}
	if err := blocks.flush(); err != nil {
		return nil, errors.New("library PDF exceeds section limit")
	}
	if len(blocks.parts) == 0 {
		return nil, errors.New("library PDF has no usable text")
	}
	return blocks.parts, nil
}

func indexLedgerLibrary(ctx context.Context, a *App, spec Spec) error {
	if len(spec.Library) == 0 {
		return nil
	}
	if err := validateLedgerLibrarySpec(spec); err != nil {
		return err
	}
	type preparedSource struct {
		source        librarySource
		content       []byte
		digest        string
		contentDigest string
		material      string
		parts         []SourcePart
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
		raw, info, err := readAdapterLibraryFile(path, adapterLibraryMaxBytes(path))
		if err != nil {
			return err
		}
		if err := verifyLedgerLibraryPin(spec, entry, raw, info); err != nil {
			return err
		}
		base.Size = info.Size()
		if device, inode, ok := m4StatIdentity(info); ok {
			base.Device, base.Inode = device, inode
		}
		var parts []SourcePart
		var content []byte
		if strings.EqualFold(filepath.Ext(path), ".pdf") {
			text, err := extractAdapterPDFText(ctx, spec.StateDir, raw)
			if err != nil {
				return err
			}
			if playedRole(base.Role) {
				parts, err = adapterHistoryParts(base, []byte(text), spec.Number)
				content = adapterLibraryContent(parts)
			} else {
				parts, err = adapterPDFParts(text)
				content = raw
			}
			if err != nil {
				return err
			}
		} else {
			parts, err = adapterLibraryParts(base, raw, spec.Number)
			if err != nil {
				return err
			}
			content = adapterLibraryContent(parts)
		}
		if len(parts) == 0 {
			continue
		}
		if len(parts) > adapterMaxLibraryParts || totalParts+len(parts) > adapterMaxLibraryTotalParts {
			return errors.New("library source exceeds section limit")
		}
		totalParts += len(parts)
		digest := hash(raw)
		contentDigest := hash(content)
		material := digest + ":ledger:" + currentLibraryReaderRevision()
		if playedRole(base.Role) {
			material = digest + ":ledger:" + adapterLibraryProjection(parts) + ":" + currentLibraryReaderRevision()
		}
		prepared = append(prepared, preparedSource{
			source:        base,
			content:       content,
			digest:        digest,
			contentDigest: contentDigest,
			material:      material,
			parts:         parts,
		})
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
		item.source.Revision = 1
		actual, err := libraryRevision(tx, spec.CampaignID, item.source.ID, 0)
		if err == nil {
			candidate := item.source
			candidate.Revision = actual.Revision
			candidate.Parts = len(item.parts)
			if actual.Digest == item.digest && actual.Material == item.material &&
				actual.librarySource == candidate {
				continue
			}
			item.source.Revision = actual.Revision + 1
		} else if !errors.Is(err, sql.ErrNoRows) {
			return errors.New("library assignment revision unavailable")
		}
		item.source.Parts = len(item.parts)
		if err := libraryIndex(tx, item.contentDigest, item.material, item.content, item.parts); err != nil {
			return errors.New("library source indexing failed")
		}
		if err := libraryInsert(tx, spec.CampaignID, libraryEntry{librarySource: item.source, Digest: item.digest, Material: item.material}); err != nil {
			return errors.New("library source assignment failed")
		}
	}
	if err := tx.Commit(); err != nil {
		return errors.New("library index commit failed")
	}
	return nil
}
