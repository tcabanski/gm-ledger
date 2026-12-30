// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path release.go (modified by tools/import-chronicler.py)

package chronicler

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ReleasePlan is the immutable, serializable snapshot to persist before asking
// for approval. An empty BaseHash denotes a destination that did not exist.
type ReleasePlan struct {
	ID            string        `json:"id"`
	Vault         string        `json:"vault"`
	Files         []ReleaseFile `json:"files"`
	ChroniclePath string        `json:"chroniclePath,omitempty"`
}

type ReleaseFile struct {
	Path     string `json:"path"`
	BaseHash string `json:"baseHash"`
	Data     []byte `json:"data"`
}

type releaseJournal struct {
	Plan ReleasePlan `json:"plan"`
	Done bool        `json:"done"`
}

var ErrReleaseConflict = errors.New("release destination changed since preparation")

func releaseHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func releasePath(path string) bool {
	return filepath.IsLocal(path) && path != "." && filepath.Clean(path) == path && !strings.ContainsAny(path, "\\\x00") && !strings.HasPrefix(filepath.Base(path), ".chronicler-")
}

// Open each component without accepting symlinks. Rooted handles keep reads
// and writes bound to the opened directories, rather than re-resolving paths.
func releaseParent(root *os.Root, path string, create bool) (*os.Root, string, error) {
	if !releasePath(path) {
		return nil, "", fmt.Errorf("invalid release path %q", path)
	}
	parts := strings.Split(path, string(filepath.Separator))
	parent, err := root.OpenRoot(".")
	if err != nil {
		return nil, "", err
	}
	for _, part := range parts[:len(parts)-1] {
		info, err := parent.Lstat(part)
		if create && errors.Is(err, os.ErrNotExist) {
			err = parent.Mkdir(part, 0755)
			if err == nil || errors.Is(err, os.ErrExist) {
				info, err = parent.Lstat(part)
			}
		}
		if err != nil {
			parent.Close()
			return nil, "", err
		}
		if !info.IsDir() {
			parent.Close()
			return nil, "", fmt.Errorf("unsafe release directory %q", part)
		}
		if create {
			if err := syncReleaseDir(parent); err != nil {
				parent.Close()
				return nil, "", err
			}
		}
		next, err := parent.OpenRoot(part)
		parent.Close()
		if err != nil {
			return nil, "", err
		}
		opened, err := next.Stat(".")
		if err != nil || !os.SameFile(info, opened) {
			next.Close()
			return nil, "", ErrReleaseConflict
		}
		parent = next
	}
	return parent, parts[len(parts)-1], nil
}

func syncReleaseDir(root *os.Root) error {
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func readReleaseFile(root *os.Root, name string) ([]byte, string, os.FileMode, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", 0644, nil
	}
	if err != nil {
		return nil, "", 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, "", 0, fmt.Errorf("unsafe release file %q", name)
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, "", 0, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, "", 0, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, "", 0, ErrReleaseConflict
	}
	data, err := io.ReadAll(f)
	return data, releaseHash(data), info.Mode().Perm(), err
}

func snapshotReleaseFile(root *os.Root, path string) ([]byte, string, error) {
	parent, name, err := releaseParent(root, path, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	defer parent.Close()
	data, hash, _, err := readReleaseFile(parent, name)
	return data, hash, err
}

const (
	releaseMarkerOpen  = "<!-- gm-chronicler:"
	releaseMarkerClose = publishedHistoryEnd + "\n"
)

func openReleaseVault(vault string) (*os.Root, error) {
	resolved, err := filepath.EvalSymlinks(vault)
	if err != nil {
		return nil, err
	}
	if resolved != vault {
		return nil, errors.New("vault path now contains a symlink")
	}
	info, err := os.Lstat(vault)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(vault)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		root.Close()
		return nil, ErrReleaseConflict
	}
	return root, nil
}
