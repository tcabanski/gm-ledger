// SPDX-License-Identifier: GPL-3.0-or-later
// M4.1 bounded scoped resolver: exact approved roots, filename index, pins.

package chronicler

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

type m4SourceResolver struct {
	root     *os.Root
	campaign string
	shared   []string
	index    []m4SourceEntry
	indexed  bool
}

type m4SourceEntry struct {
	path string
	root string
	name string
}

func m4SourceSingleLink(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st != nil && st.Nlink == 1
}

func m4OpenApprovedDir(root *os.Root, rel string) (*os.Root, error) {
	handle, _, err := releaseParent(root, filepath.Join(filepath.FromSlash(rel), "probe"), false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrM4SourceMissing, rel)
		}
		return nil, fmt.Errorf("%w: %s: %v", ErrM4SourceUnsafe, rel, err)
	}
	info, err := handle.Stat(".")
	if err != nil || !info.IsDir() {
		handle.Close()
		return nil, fmt.Errorf("%w: %s", ErrM4SourceUnsafe, rel)
	}
	return handle, nil
}

func m4SourceRootsOverlap(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func m4OpenSourceResolver(scope M4SourceScope) (*m4SourceResolver, error) {
	if scope.VaultRoot == "" || !filepath.IsAbs(scope.VaultRoot) || filepath.Clean(scope.VaultRoot) != scope.VaultRoot ||
		scope.VaultRoot == string(filepath.Separator) || m4SourceControl(scope.VaultRoot) {
		return nil, fmt.Errorf("%w: vault root", ErrM4SourceScope)
	}
	campaign, err := m4ValidateSourceRel(scope.Campaign)
	if err != nil {
		return nil, fmt.Errorf("%w: campaign: %v", ErrM4SourceScope, err)
	}
	if len(scope.SharedRoots) > m4MaxSourceSharedRoots {
		return nil, ErrM4SourceLimit
	}
	shared := make([]string, 0, len(scope.SharedRoots))
	for _, raw := range scope.SharedRoots {
		rel, err := m4ValidateSourceRel(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: shared root: %v", ErrM4SourceScope, err)
		}
		for _, existing := range append([]string{campaign}, shared...) {
			if m4SourceRootsOverlap(rel, existing) {
				return nil, fmt.Errorf("%w: overlapping approved roots", ErrM4SourceScope)
			}
		}
		shared = append(shared, rel)
	}
	root, err := openReleaseVault(scope.VaultRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: vault root", ErrM4SourceMissing)
		}
		return nil, fmt.Errorf("%w: vault root: %v", ErrM4SourceUnsafe, err)
	}
	for _, rel := range append([]string{campaign}, shared...) {
		handle, err := m4OpenApprovedDir(root, rel)
		if err != nil {
			root.Close()
			return nil, err
		}
		handle.Close()
	}
	return &m4SourceResolver{root: root, campaign: campaign, shared: shared}, nil
}

func (r *m4SourceResolver) close() {
	if r != nil && r.root != nil {
		r.root.Close()
	}
}

func (r *m4SourceResolver) walk(dir *os.Root, relDir, rootRel string, depth int, count *int, entries *[]m4SourceEntry) error {
	df, err := dir.Open(".")
	if err != nil {
		return fmt.Errorf("%w: %s", ErrM4SourceUnsafe, relDir)
	}
	names, err := df.Readdirnames(-1)
	df.Close()
	if err != nil {
		return fmt.Errorf("%w: %s", ErrM4SourceUnsafe, relDir)
	}
	sort.Strings(names)
	for _, name := range names {
		if *count >= maxSourceEntries {
			return fmt.Errorf("%w: source index entry cap", ErrM4SourceLimit)
		}
		(*count)++
		if strings.HasPrefix(name, ".") {
			continue
		}
		if depth+1 > maxSourceDepth {
			return fmt.Errorf("%w: source index depth cap", ErrM4SourceLimit)
		}
		if m4SourceControl(name) || strings.ContainsAny(name, "/") {
			return fmt.Errorf("%w: %s", ErrM4SourceUnsafe, name)
		}
		info, err := dir.Lstat(name)
		if err != nil {
			return fmt.Errorf("%w: %s", ErrM4SourceUnsafe, path.Join(relDir, name))
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: symlink %s", ErrM4SourceUnsafe, path.Join(relDir, name))
		}
		if info.IsDir() {
			child, err := dir.OpenRoot(name)
			if err != nil {
				return fmt.Errorf("%w: %s", ErrM4SourceUnsafe, path.Join(relDir, name))
			}
			opened, err := child.Stat(".")
			if err != nil || !os.SameFile(info, opened) {
				child.Close()
				return fmt.Errorf("%w: %s changed", ErrM4SourceUnsafe, path.Join(relDir, name))
			}
			err = r.walk(child, path.Join(relDir, name), rootRel, depth+1, count, entries)
			child.Close()
			if err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%w: non-regular %s", ErrM4SourceUnsafe, path.Join(relDir, name))
		}
		if !supportedMaterial(name) || excludedSourceTitle(name) {
			continue
		}
		if !m4SourceSingleLink(info) {
			return fmt.Errorf("%w: hard link %s", ErrM4SourceUnsafe, path.Join(relDir, name))
		}
		*entries = append(*entries, m4SourceEntry{path: path.Join(relDir, name), root: rootRel, name: name})
	}
	return nil
}

func (r *m4SourceResolver) buildIndex() error {
	if r.indexed {
		return nil
	}
	var entries []m4SourceEntry
	count := 0
	for _, base := range append([]string{r.campaign}, r.shared...) {
		handle, err := m4OpenApprovedDir(r.root, base)
		if err != nil {
			return err
		}
		err = r.walk(handle, base, base, 0, &count, &entries)
		handle.Close()
		if err != nil {
			return err
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].path < entries[j].path })
	r.index, r.indexed = entries, true
	return nil
}

func m4SourceHasPrefix(p, prefix string) bool {
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}

// m4SourceOtherCampaign detects an explicit sibling campaign path under the
// same parent as the selected campaign.
func m4SourceOtherCampaign(campaign, dest string) bool {
	parent := path.Dir(campaign)
	if parent == "." || parent == "/" || !strings.HasPrefix(dest, parent+"/") {
		return false
	}
	rest := strings.TrimPrefix(dest, parent+"/")
	first, _, _ := strings.Cut(rest, "/")
	return first != path.Base(campaign)
}

func (r *m4SourceResolver) locatePath(dest string, note bool) (vaultRel, rootRel string, err error) {
	if dest == "" || m4SourceControl(dest) || m4SourceRemote(dest) {
		return "", "", fmt.Errorf("%w: remote or unsafe destination", ErrM4SourceReference)
	}
	leading := strings.HasPrefix(dest, "/")
	if leading {
		dest = strings.TrimPrefix(dest, "/")
		if dest == "" || strings.HasPrefix(dest, "/") {
			return "", "", fmt.Errorf("%w: invalid vault-relative path", ErrM4SourceReference)
		}
	}
	if _, err := m4ValidateSourceRel(dest); err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrM4SourceUnsafe, err)
	}
	if strings.Count(dest, "/")+1 > maxSourceDepth {
		return "", "", fmt.Errorf("%w: source path depth", ErrM4SourceLimit)
	}
	hasSlash := strings.Contains(dest, "/")
	if !hasSlash {
		if !note {
			return "", "", fmt.Errorf("%w: not an explicit path", ErrM4SourceReference)
		}
		return r.campaign + "/" + dest, r.campaign, nil
	}
	if m4SourceHasPrefix(dest, r.campaign) && dest != r.campaign {
		return dest, r.campaign, nil
	}
	for _, shared := range r.shared {
		if m4SourceHasPrefix(dest, shared) && dest != shared {
			return dest, shared, nil
		}
	}
	if m4SourceOtherCampaign(r.campaign, dest) {
		return "", "", fmt.Errorf("%w: %s", ErrM4SourceForbiddenCampaign, dest)
	}
	if leading {
		return "", "", fmt.Errorf("%w: path outside approved roots", ErrM4SourceScope)
	}
	return r.campaign + "/" + dest, r.campaign, nil
}

func m4ReadSourcePin(root *os.Root, vaultRel, rootRel string) (M4SourcePin, error) {
	f, opened, limit, err := m4OpenSourceFile(root, vaultRel)
	if err != nil {
		return M4SourcePin{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, limit+1))
	if err != nil {
		return M4SourcePin{}, fmt.Errorf("%w: read %s", ErrM4SourceInvalid, vaultRel)
	}
	if n > limit {
		return M4SourcePin{}, fmt.Errorf("%w: %s", ErrM4SourceLimit, vaultRel)
	}
	after, err := f.Stat()
	if err != nil || n != opened.Size() || after.Size() != opened.Size() || !after.ModTime().Equal(opened.ModTime()) {
		return M4SourcePin{}, fmt.Errorf("%w: %s", ErrM4SourceChanged, vaultRel)
	}
	dev, ino, ok := m4StatIdentity(opened)
	if !ok {
		return M4SourcePin{}, fmt.Errorf("%w: identity %s", ErrM4SourceInvalid, vaultRel)
	}
	return M4SourcePin{
		Path:           vaultRel,
		Root:           rootRel,
		Name:           path.Base(vaultRel),
		Digest:         hex.EncodeToString(h.Sum(nil)),
		ReaderRevision: currentLibraryReaderRevision(),
		Size:           n,
		Device:         dev,
		Inode:          ino,
	}, nil
}

func m4BoundsCandidates(entries []m4SourceEntry) ([]M4SourceCandidate, int) {
	total := len(entries)
	if total > m4MaxSourceCandidates {
		entries = entries[:m4MaxSourceCandidates]
	}
	out := make([]M4SourceCandidate, len(entries))
	for i, e := range entries {
		out[i] = M4SourceCandidate{Path: e.path, Root: e.root, Name: e.name}
	}
	return out, total
}

func (r *m4SourceResolver) resolveBare(ref M4SourceReference) (M4SourcePin, error) {
	dest := ref.Destination
	if err := m4ValidateSourceName(dest); err != nil {
		return M4SourcePin{}, fmt.Errorf("%w: %v", ErrM4SourceUnsafe, err)
	}
	if err := r.buildIndex(); err != nil {
		return M4SourcePin{}, err
	}
	supported := supportedMaterial(dest)
	var matches []m4SourceEntry
	for _, e := range r.index {
		if supported {
			if strings.EqualFold(e.name, dest) {
				matches = append(matches, e)
			}
		} else if strings.EqualFold(sourceFileStem(e.name), dest) {
			matches = append(matches, e)
		}
	}
	if len(matches) == 1 {
		return m4ReadSourcePin(r.root, matches[0].path, matches[0].root)
	}
	if len(matches) == 0 {
		if !supported {
			ext := filepath.Ext(dest)
			if len(ext) > 1 && !strings.ContainsAny(ext, " \t") {
				return M4SourcePin{}, &M4SourceError{Kind: ErrM4SourceUnsupported, Reference: ref.Raw}
			}
		}
		return M4SourcePin{}, &M4SourceError{Kind: ErrM4SourceMissing, Reference: ref.Raw}
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].path < matches[j].path })
	candidates, total := m4BoundsCandidates(matches)
	return M4SourcePin{}, &M4SourceError{Kind: ErrM4SourceAmbiguous, Reference: ref.Raw, Candidates: candidates, Total: total}
}

func (r *m4SourceResolver) resolve(ref M4SourceReference) (M4SourcePin, error) {
	if ref.Destination == "" || m4SourceControl(ref.Destination) || m4SourceRemote(ref.Destination) {
		return M4SourcePin{}, fmt.Errorf("%w: %s", ErrM4SourceReference, ref.Raw)
	}
	if ref.Page < 0 || ref.Page > maxSourcePages {
		return M4SourcePin{}, fmt.Errorf("%w: invalid page", ErrM4SourceReference)
	}
	if strings.Contains(ref.Destination, "/") || strings.HasPrefix(ref.Destination, "/") {
		vaultRel, rootRel, err := r.locatePath(ref.Destination, false)
		if err != nil {
			return M4SourcePin{}, err
		}
		name := path.Base(vaultRel)
		if !supportedMaterial(name) {
			return M4SourcePin{}, fmt.Errorf("%w: %s", ErrM4SourceUnsupported, ref.Raw)
		}
		if err := m4ValidateSourceName(name); err != nil {
			return M4SourcePin{}, fmt.Errorf("%w: %v", ErrM4SourceUnsafe, err)
		}
		return m4ReadSourcePin(r.root, vaultRel, rootRel)
	}
	return r.resolveBare(ref)
}

func m4ResolveWith(r *m4SourceResolver, refs []M4SourceReference) ([]M4ResolvedSource, error) {
	if len(refs) > m4MaxSourceReferences {
		return nil, ErrM4SourceLimit
	}
	out := make([]M4ResolvedSource, 0, len(refs))
	for _, ref := range refs {
		pin, err := r.resolve(ref)
		if err != nil {
			return nil, err
		}
		out = append(out, M4ResolvedSource{Reference: ref, Pin: pin})
	}
	return out, nil
}

// M4ResolveSource resolves one parsed reference against the approved scope.
func M4ResolveSource(scope M4SourceScope, ref M4SourceReference) (M4SourcePin, error) {
	r, err := m4OpenSourceResolver(scope)
	if err != nil {
		return M4SourcePin{}, err
	}
	defer r.close()
	return r.resolve(ref)
}

// M4ResolveSourceReferences resolves references with one bounded scope/index.
func M4ResolveSourceReferences(scope M4SourceScope, refs []M4SourceReference) ([]M4ResolvedSource, error) {
	r, err := m4OpenSourceResolver(scope)
	if err != nil {
		return nil, err
	}
	defer r.close()
	return m4ResolveWith(r, refs)
}

// M4ResolveSourceNote reads one approved Markdown note without following links
// inside linked books, extracts visible references and resolves all of them.
func M4ResolveSourceNote(scope M4SourceScope, notePath string) ([]M4ResolvedSource, error) {
	r, err := m4OpenSourceResolver(scope)
	if err != nil {
		return nil, err
	}
	defer r.close()
	vaultRel, _, err := r.locatePath(notePath, true)
	if err != nil {
		return nil, err
	}
	ext := strings.ToLower(filepath.Ext(vaultRel))
	if ext != ".md" && ext != ".markdown" {
		return nil, fmt.Errorf("%w: note must be Markdown", ErrM4SourceUnsupported)
	}
	if err := m4ValidateSourceName(path.Base(vaultRel)); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrM4SourceUnsafe, err)
	}
	f, opened, _, err := m4OpenSourceFile(r.root, vaultRel)
	if err != nil {
		return nil, err
	}
	if opened.Size() > m4MaxSourceNoteBytes {
		f.Close()
		return nil, ErrM4SourceLimit
	}
	data, err := io.ReadAll(io.LimitReader(f, m4MaxSourceNoteBytes+1))
	f.Close()
	if err != nil || int64(len(data)) > m4MaxSourceNoteBytes || int64(len(data)) != opened.Size() {
		return nil, fmt.Errorf("%w: note unreadable or changed", ErrM4SourceChanged)
	}
	refs, err := M4ExtractSourceReferences(data)
	if err != nil {
		return nil, err
	}
	return m4ResolveWith(r, refs)
}

// M4VerifySourcePin rechecks grant, reader revision, path identity and digest.
// It fails on a removed/changed approved root, changed target or changed bytes.
func M4VerifySourcePin(scope M4SourceScope, pin M4SourcePin) error {
	if revision := currentLibraryReaderRevision(); pin.ReaderRevision != revision {
		return fmt.Errorf("%w: got %q want %q", ErrM4SourceReaderVersion, pin.ReaderRevision, revision)
	}
	return M4VerifySourcePinTarget(scope, pin)
}

// M4VerifySourcePinTarget rechecks grant, path identity and digest without
// rejecting an older reader revision so unchanged bytes can be reindexed.
func M4VerifySourcePinTarget(scope M4SourceScope, pin M4SourcePin) error {
	r, err := m4OpenSourceResolver(scope)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrM4SourceChanged, err)
	}
	defer r.close()
	if pin.Path == "" || !strings.Contains(pin.Path, "/") || m4SourceControl(pin.Path) || m4SourceRemote(pin.Path) {
		return fmt.Errorf("%w: invalid pinned path", ErrM4SourceInvalid)
	}
	vaultRel, rootRel, err := r.locatePath(pin.Path, false)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrM4SourceChanged, err)
	}
	current, err := m4ReadSourcePin(r.root, vaultRel, rootRel)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrM4SourceChanged, err)
	}
	if current.Path != pin.Path || current.Root != pin.Root || current.Name != pin.Name ||
		current.Digest != pin.Digest || current.Size != pin.Size ||
		current.Device != pin.Device || current.Inode != pin.Inode {
		return fmt.Errorf("%w: %s", ErrM4SourceChanged, pin.Path)
	}
	return nil
}
