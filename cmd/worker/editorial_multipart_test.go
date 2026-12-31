// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gm-ledger/internal/editorial"
)

func TestManagedMultipartGrouping(t *testing.T) {
	const srt = "1\n00:01:00,000 --> 00:01:05,000\nGM: One.\n\n2\n00:08:00,000 --> 00:08:05,000\nPlayer: Two.\n"
	type partInput struct {
		name, id string
		start    time.Time
	}
	cases := []struct {
		name        string
		parts       []partInput
		wantReason  string
		wantSingles int
		wantChain   bool
	}{
		{
			name: "clean staggered chain",
			parts: []partInput{
				{"a.zip", "multi-a", managedTestStart},
				{"b.zip", "multi-b", managedTestStart.Add(15 * time.Minute)},
			},
			wantChain: true,
		},
		{
			name: "mixed overlap held",
			parts: []partInput{
				{"a.zip", "multi-a", managedTestStart},
				{"b.zip", "multi-b", managedTestStart.Add(5 * time.Minute)},
				{"c.zip", "multi-c", managedTestStart.Add(20 * time.Minute)},
			},
			wantReason: "ambiguous",
		},
		{
			name: "competing same-start singles",
			parts: []partInput{
				{"a.zip", "multi-a", managedTestStart},
				{"b.zip", "multi-b", managedTestStart},
			},
			wantSingles: 2,
		},
		{
			name: "competing overlapping singles",
			parts: []partInput{
				{"a.zip", "multi-a", managedTestStart},
				{"b.zip", "multi-b", managedTestStart.Add(5 * time.Minute)},
			},
			wantSingles: 2,
		},
		{
			name: "late lone fragment held",
			parts: []partInput{
				{"a.zip", "multi-a", managedTestStart.Add(45 * time.Minute)},
			},
			wantReason: "ambiguous",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, dir := newManagedTestWorker(t)
			cfg, inbox, _ := managedDiscoverySetup(t, w, dir)
			digests := make([]string, len(tc.parts))
			for i, part := range tc.parts {
				data := managedTestZipCaptions(t, part.id, managedTestGuildID, managedTestChannelID, part.start, srt)
				sum := sha256.Sum256(data)
				digests[i] = hex.EncodeToString(sum[:])
				if err := os.WriteFile(filepath.Join(inbox, part.name), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			result := w.discoverManagedRecordings(context.Background(), cfg, managedTestInput())
			if !editorial.ValidScanResult(result) || result.Reason != tc.wantReason {
				t.Fatalf("scan result = %+v", result)
			}
			if tc.wantChain {
				if len(result.Candidates) != 1 || len(result.Candidates[0].Parts) != len(digests) {
					t.Fatalf("chain candidates = %+v", result.Candidates)
				}
				for i, part := range result.Candidates[0].Parts {
					if part.Digest != digests[i] {
						t.Fatalf("chain order = %+v", result.Candidates[0].Parts)
					}
				}
				return
			}
			if tc.wantSingles > 0 {
				if len(result.Candidates) != tc.wantSingles {
					t.Fatalf("single candidates = %+v", result.Candidates)
				}
				for i, candidate := range result.Candidates {
					if candidate.Digest != digests[i] || len(candidate.Parts) != 0 {
						t.Fatalf("single candidate %d = %+v", i, candidate)
					}
				}
				return
			}
			if len(result.Candidates) != 0 {
				t.Fatalf("held result exposed candidates: %+v", result.Candidates)
			}
		})
	}
}
