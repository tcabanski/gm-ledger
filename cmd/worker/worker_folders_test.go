// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkerFolderLabelsAndRouting(t *testing.T) {
	labels, err := workerFolderLabels("Campaign", `["Second","Campaign Two"]`)
	if err != nil || strings.Join(labels, "|") != "Campaign|Second|Campaign Two" {
		t.Fatalf("labels = %v, %v", labels, err)
	}
	if labels, err := workerFolderLabels("Campaign", "[]"); err != nil || len(labels) != 1 || labels[0] != "Campaign" {
		t.Fatalf("empty extra labels = %v, %v", labels, err)
	}
	for _, tc := range []struct{ primary, extra string }{
		{"", ""},
		{"../escape", ""},
		{"Campaign", `"Second"`},
		{"Campaign", `null`},
		{"Campaign", `{}`},
		{"Campaign", `["Campaign"]`},
		{"Campaign", `["Second","Second"]`},
		{"Campaign", `["../escape"]`},
		{"Campaign", `["bad/label"]`},
	} {
		if _, err := workerFolderLabels(tc.primary, tc.extra); err == nil {
			t.Fatalf("workerFolderLabels(%q, %q) accepted", tc.primary, tc.extra)
		}
	}

	rootPath := resolveTestRoot(t, t.TempDir())
	if err := os.Mkdir(filepath.Join(rootPath, "source"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"Campaign", "Second"} {
		if err := os.Mkdir(filepath.Join(rootPath, "source", label), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	folders, err := buildWorkerFolders("synthetic-test", []string{"Campaign", "Second"}, root)
	if err != nil || len(folders) != 2 {
		t.Fatalf("folders = %v, %v", folders, err)
	}
	w := &worker{env: "synthetic-test", folders: folders}
	first, ok := w.claimedFolder(folders[0].folderID, "Campaign")
	if !ok || first.label != "Campaign" {
		t.Fatalf("claimed first = %v, %v", first, ok)
	}
	if second, ok := w.claimedFolder(folders[1].folderID, ""); !ok || second.label != "Second" {
		t.Fatalf("claimed second = %v, %v", second, ok)
	}
	if _, ok := w.claimedFolder(folders[0].folderID, "Second"); ok {
		t.Fatal("mismatched label accepted for folder ID")
	}
	if _, ok := w.claimedFolder("", "Campaign"); ok {
		t.Fatal("multi-folder worker accepted claim without folder ID")
	}
	if _, ok := w.claimedFolder(digest("synthetic-test\nOther"), ""); ok {
		t.Fatal("disallowed folder ID accepted")
	}
	w.env = "synthetic-other"
	if _, ok := w.folderForID(folders[0].folderID); ok {
		t.Fatal("stale folder digest accepted")
	}
	legacy := &worker{env: "synthetic-test", label: "Campaign"}
	if folder, ok := legacy.claimedFolder("", "Campaign"); !ok || folder.folderID != digest("synthetic-test\nCampaign") {
		t.Fatalf("legacy claim = %v, %v", folder, ok)
	}
}
