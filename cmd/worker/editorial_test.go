// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"gm-ledger/internal/editorial"
)

func newEditorialTestWorker(t *testing.T) (*worker, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	w := &worker{root: root, label: "Fixture", logger: log.New(io.Discard, "", 0)}
	if err := w.initEditorialState(); err != nil {
		t.Fatal(err)
	}
	return w, dir
}

func TestSyntheticEditorialFlag(t *testing.T) {
	t.Setenv(editorialFlagEnv, "")
	if enabled, err := syntheticEditorialEnabled(); err != nil || enabled {
		t.Fatalf("empty flag = %v, %v", enabled, err)
	}
	for _, value := range []string{"0", "true", "yes", " 1"} {
		t.Setenv(editorialFlagEnv, value)
		if _, err := syntheticEditorialEnabled(); err == nil {
			t.Fatalf("expected rejection for %q", value)
		}
	}
	t.Setenv(editorialFlagEnv, "1")
	if enabled, err := syntheticEditorialEnabled(); err != nil || !enabled {
		t.Fatalf("enabled flag = %v, %v", enabled, err)
	}
}

func TestEditorialJournalReservationAndReady(t *testing.T) {
	w, _ := newEditorialTestWorker(t)
	runID := strings.Repeat("a", 64)

	if _, err := w.loadEditorialEdition(runID); err == nil {
		t.Fatal("missing journal must not produce an edition")
	}
	if err := w.createEditorialReservation(runID, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := w.loadEditorialEdition(runID); err == nil {
		t.Fatal("reserved journal must fail closed")
	}
	if err := w.createEditorialReservation(runID, 1); !errors.Is(err, os.ErrExist) {
		t.Fatalf("second reservation error = %v", err)
	}

	edition := editorial.Edition{
		Draft:    "Session recap\n[1] Aria: Hello.\n",
		Review:   editorial.Review{Verdict: "clean", Findings: []editorial.ReviewFinding{}},
		Revision: 1,
	}
	settlement, err := w.commitEditorialReady(runID, 1, edition)
	if err != nil {
		t.Fatal(err)
	}
	if settlement.Attempt != 1 || settlement.Status != "ready" || settlement.Reason != "" {
		t.Fatalf("settlement = %+v", settlement)
	}
	loaded, err := w.loadEditorialEdition(runID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*loaded, edition) {
		t.Fatalf("loaded edition = %+v", *loaded)
	}
	record, err := w.readEditorialJournal(runID)
	if err != nil {
		t.Fatal(err)
	}
	if record.State != editorialReady || record.Settlement == nil || *record.Settlement != settlement {
		t.Fatalf("journal = %+v", record)
	}
}

func TestEditorialSourceRegularOnly(t *testing.T) {
	w, dir := newEditorialTestWorker(t)
	folder := filepath.Join(dir, "source", "Fixture")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(folder, editorialFixtureName)
	want := []byte("bounded synthetic archive")
	if err := os.WriteFile(fixture, want, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := w.readEditorialSource()
	if err != nil || string(got) != string(want) {
		t.Fatalf("source read = %q, %v", got, err)
	}

	target := filepath.Join(folder, "target.zip")
	if err := os.WriteFile(target, want, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(fixture); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target.zip", fixture); err != nil {
		t.Fatal(err)
	}
	if _, err := w.readEditorialSource(); err == nil {
		t.Fatal("symlink source must be rejected")
	}

	if err := os.Remove(fixture); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.readEditorialSource(); err == nil {
		t.Fatal("FIFO source must be rejected")
	}
}
