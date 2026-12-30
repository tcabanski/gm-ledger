// SPDX-License-Identifier: GPL-3.0-or-later
// Source: gm-chronicler@715edf30b9118df47958f99628a29ee92d3ecf08 tree 7b2728c5dd95c71a7721fd1b1623280cb4ed64ed path local_inbox.go (modified by tools/import-chronicler.py)
package chronicler

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

func openLocalInboxRoot(dir string) (*os.Root, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("local_inbox must be an absolute directory")
	}
	clean := filepath.Clean(dir)
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil || resolved != clean {
		return nil, errors.New("local_inbox must be an existing non-symlink directory")
	}
	info, err := os.Lstat(clean)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("local_inbox must be an existing non-symlink directory")
	}
	root, err := os.OpenRoot(clean)
	if err != nil {
		return nil, errors.New("local_inbox is unavailable")
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		root.Close()
		return nil, errors.New("local_inbox is unavailable")
	}
	return root, nil
}

func validateLocalConfig(c Config) error {
	if c.LocalInbox == "" {
		if len(c.LocalCampaigns) > 0 {
			return errors.New("local_campaigns requires local_inbox")
		}
		return nil
	}
	root, err := openLocalInboxRoot(c.LocalInbox)
	if err != nil {
		return err
	}
	defer root.Close()
	if len(c.LocalCampaigns) == 0 {
		return errors.New("local_inbox requires explicit local_campaigns Scheduler IDs")
	}
	seen := make(map[string]bool, len(c.LocalCampaigns))
	for _, id := range c.LocalCampaigns {
		if !linkedID(id) || seen[id] {
			return errors.New("local_campaigns requires unique explicit Scheduler campaign IDs")
		}
		seen[id] = true
	}
	if strings.TrimSpace(c.DriveFolder) != "" {
		return errors.New("local_inbox and drive_folder are mutually exclusive")
	}
	if c.TrashAfterDelivery {
		return errors.New("trash_after_delivery cannot be used with local_inbox")
	}
	return nil
}

type localScanBackend struct {
	root *os.Root
}
