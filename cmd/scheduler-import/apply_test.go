// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func applyTestSandbox(t *testing.T, environment string) string {
	t.Helper()
	dir := t.TempDir()
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	dir = resolved
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gm-ledger-synthetic"), []byte(environment+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, importRehearsalMarkerName), []byte(environment+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func applyTestGetenv(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func applyTestInput(t *testing.T) (string, []byte, string) {
	t.Helper()
	environment := "synthetic-importer"
	m := validFixture()
	settings := entity(m, "campaigns", 0)["settings"].(map[string]any)
	settings["prepDelivery"] = false
	data := mustMarshal(t, m)
	report, err := normalizeExport(data, environment)
	if err != nil {
		t.Fatalf("normalizeExport: %v", err)
	}
	if len(report.Holds) != 0 {
		t.Fatalf("unexpected holds: %+v", report.Holds)
	}
	return environment, data, report.Manifest.CanonicalDigest
}

func TestBackupRehearsalModeAndPinGuards(t *testing.T) {
	backupFixture := func(pin string) map[string]any {
		m := validFixture()
		source := m["source"].(map[string]any)
		source["version"] = pin
		source["pin"] = pin
		return m
	}
	if _, err := normalizeExport(mustMarshal(t, backupFixture(backupPin)), "synthetic-importer"); err == nil {
		t.Fatal("synthetic mode accepted historical backup pin")
	}
	if _, err := normalizeExportMode(mustMarshal(t, validFixture()), "synthetic-importer", importMode("unknown")); err == nil {
		t.Fatal("unknown mode accepted")
	}
	badEnvelope := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"flat aliases", func(m map[string]any) {
			delete(m, "source")
			m["version"] = expectedPin
			m["sourcePin"] = expectedPin
		}},
		{"missing source name", func(m map[string]any) {
			delete(m["source"].(map[string]any), "name")
		}},
		{"wrong source name", func(m map[string]any) {
			m["source"].(map[string]any)["name"] = "other"
		}},
		{"historical version current pin", func(m map[string]any) {
			source := m["source"].(map[string]any)
			source["version"] = backupPin
			source["pin"] = expectedPin
		}},
		{"current version historical pin", func(m map[string]any) {
			source := m["source"].(map[string]any)
			source["version"] = expectedPin
			source["pin"] = backupPin
		}},
		{"unknown pin pair", func(m map[string]any) {
			source := m["source"].(map[string]any)
			source["version"] = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
			source["pin"] = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
		}},
		{"source commit alias", func(m map[string]any) {
			m["source"].(map[string]any)["commit"] = backupPin
		}},
	}
	for _, tc := range badEnvelope {
		for _, pin := range []string{backupPin, expectedPin} {
			m := backupFixture(pin)
			tc.mutate(m)
			if _, err := normalizeExportMode(mustMarshal(t, m), "synthetic-importer", importModeBackup); err == nil {
				t.Fatalf("backup envelope %q for pin %s accepted", tc.name, pin)
			}
		}
	}
	historicalReport, err := normalizeExportMode(mustMarshal(t, backupFixture(backupPin)), "synthetic-importer", importModeBackup)
	if err != nil {
		t.Fatalf("normalizeExportMode historical backup: %v", err)
	}
	currentReport, err := normalizeExportMode(mustMarshal(t, backupFixture(expectedPin)), "synthetic-importer", importModeBackup)
	if err != nil {
		t.Fatalf("normalizeExportMode current backup: %v", err)
	}
	if historicalReport.Source.Version != backupPin || historicalReport.Source.Pin != backupPin {
		t.Fatalf("historical backup pin not retained: %+v", historicalReport.Source)
	}
	if currentReport.Source.Version != expectedPin || currentReport.Source.Pin != expectedPin {
		t.Fatalf("current backup pin not retained: %+v", currentReport.Source)
	}
	if historicalReport.Manifest.CanonicalDigest == currentReport.Manifest.CanonicalDigest {
		t.Fatal("backup digest did not bind source pin metadata")
	}
	syntheticReport, err := normalizeExport(mustMarshal(t, validFixture()), "synthetic-importer")
	if err != nil {
		t.Fatal(err)
	}
	if historicalReport.Manifest.CanonicalDigest == syntheticReport.Manifest.CanonicalDigest {
		t.Fatal("historical backup digest matched synthetic digest")
	}

	environment := "synthetic-importer"
	sandbox := applyTestSandbox(t, environment)
	data := mustMarshal(t, backupFixture(backupPin))
	path := filepath.Join(sandbox, "backup.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	base := map[string]string{
		"LEDGER_IMPORT_REHEARSAL": "1",
		"LEDGER_ENV":              environment,
		"LEDGER_SANDBOX":          sandbox,
		"LEDGER_DB_USER":          "ledger_test",
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"--dry-run-backup", path}, applyTestGetenv(base), &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "backup rehearsal marker invalid") {
		t.Fatalf("backup dry-run without marker: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if err := os.WriteFile(filepath.Join(sandbox, importBackupRehearsalMarkerName), []byte(environment+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	baseMarker := filepath.Join(sandbox, ".gm-ledger-synthetic")
	if err := os.Remove(baseMarker); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"--dry-run-backup", path}, applyTestGetenv(base), &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "rehearsal marker invalid") {
		t.Fatalf("backup dry-run without base marker: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if err := os.WriteFile(baseMarker, []byte(environment+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"--dry-run-backup", path}, applyTestGetenv(base), &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("backup dry-run: code=%d stderr=%q", code, stderr.String())
	}
	var dry backupDryRunReport
	if err := json.Unmarshal(stdout.Bytes(), &dry); err != nil {
		t.Fatalf("backup dry-run JSON: %v", err)
	}
	if !dry.DryRun || dry.Mode != "dry-run-backup" || dry.DatabaseConnected || dry.Imported ||
		dry.Source.Pin != backupPin || dry.Source.Version != backupPin ||
		len(dry.CanonicalDigest) != 64 || len(dry.Exclusions) == 0 || len(dry.HoldCodes) == 0 {
		t.Fatalf("unexpected backup dry-run report: %+v", dry)
	}
	for _, secret := range []string{"camp-1", "Lanterns", "Busy", "80000000000000001"} {
		if strings.Contains(stdout.String(), secret) {
			t.Fatalf("backup dry-run leaked %q: %s", secret, stdout.String())
		}
	}

	runBackupApply := func(values map[string]string) (int, string, string) {
		var out, errBuf bytes.Buffer
		code := run([]string{"--apply-backup-rehearsal", path, historicalReport.Manifest.CanonicalDigest}, applyTestGetenv(values), &out, &errBuf)
		return code, out.String(), errBuf.String()
	}
	code, stdoutText, stderrText := runBackupApply(base)
	if code != 1 || stdoutText != "" || !strings.Contains(stderrText, "LEDGER_IMPORT_BACKUP_REHEARSAL=1") ||
		strings.Contains(stderrText, "camp-1") {
		t.Fatalf("missing backup opt-in: code=%d stdout=%q stderr=%q", code, stdoutText, stderrText)
	}
	base["LEDGER_IMPORT_BACKUP_REHEARSAL"] = "1"
	if err := os.Remove(filepath.Join(sandbox, importBackupRehearsalMarkerName)); err != nil {
		t.Fatal(err)
	}
	code, stdoutText, stderrText = runBackupApply(base)
	if code != 1 || stdoutText != "" || !strings.Contains(stderrText, "backup rehearsal marker invalid") ||
		strings.Contains(stderrText, "camp-1") {
		t.Fatalf("missing backup marker: code=%d stdout=%q stderr=%q", code, stdoutText, stderrText)
	}
}

func TestApplyRehearsalRejectsGatesAndBadInputs(t *testing.T) {
	environment, data, digest := applyTestInput(t)
	sandbox := applyTestSandbox(t, environment)
	path := filepath.Join(sandbox, "export.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	runApply := func(values map[string]string, source, digest string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := run([]string{"--apply-rehearsal", source, digest}, applyTestGetenv(values), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	base := func() map[string]string {
		return map[string]string{
			"LEDGER_IMPORT_REHEARSAL": "1",
			"LEDGER_ENV":              environment,
			"LEDGER_SANDBOX":          sandbox,
			"LEDGER_DB_USER":          "ledger_test",
		}
	}

	t.Run("flag", func(t *testing.T) {
		values := base()
		delete(values, "LEDGER_IMPORT_REHEARSAL")
		code, stdout, stderr := runApply(values, path, digest)
		if code != 1 || stdout != "" || !strings.Contains(stderr, "LEDGER_IMPORT_REHEARSAL=1") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("marker", func(t *testing.T) {
		missing := applyTestSandbox(t, environment)
		if err := os.Remove(filepath.Join(missing, importRehearsalMarkerName)); err != nil {
			t.Fatal(err)
		}
		values := base()
		values["LEDGER_SANDBOX"] = missing
		code, stdout, stderr := runApply(values, filepath.Join(missing, "export.json"), digest)
		if code != 1 || stdout != "" || !strings.Contains(stderr, "rehearsal marker invalid") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("digest mismatch", func(t *testing.T) {
		code, stdout, stderr := runApply(base(), path, strings.Repeat("0", 64))
		if code != 1 || stdout != "" || !strings.Contains(stderr, "canonical digest mismatch") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("holds", func(t *testing.T) {
		m := validFixture()
		holdData := mustMarshal(t, m)
		holdReport, err := normalizeExport(holdData, environment)
		if err != nil || len(holdReport.Holds) == 0 {
			t.Fatalf("hold fixture: report=%+v err=%v", holdReport, err)
		}
		holdPath := filepath.Join(sandbox, "hold.json")
		if err := os.WriteFile(holdPath, holdData, 0o600); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runApply(base(), holdPath, holdReport.Manifest.CanonicalDigest)
		if code != 1 || stdout != "" || !strings.Contains(stderr, "holds") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("source permissions", func(t *testing.T) {
		openPath := filepath.Join(sandbox, "open.json")
		if err := os.WriteFile(openPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(openPath, 0o620); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runApply(base(), openPath, digest)
		if code != 1 || stdout != "" || !strings.Contains(stderr, "owner-only") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("source hardlink", func(t *testing.T) {
		hardPath := filepath.Join(sandbox, "hard.json")
		if err := os.Link(path, hardPath); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runApply(base(), hardPath, digest)
		if code != 1 || stdout != "" || !strings.Contains(stderr, "single-link") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("source outside sandbox", func(t *testing.T) {
		outsideDir := t.TempDir()
		outsidePath := filepath.Join(outsideDir, "export.json")
		if err := os.WriteFile(outsidePath, data, 0o600); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runApply(base(), outsidePath, digest)
		if code != 1 || stdout != "" || !strings.Contains(stderr, "beneath the sandbox") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("source postgres path", func(t *testing.T) {
		if err := os.Mkdir(filepath.Join(sandbox, "pgsock"), 0o700); err != nil {
			t.Fatal(err)
		}
		sockPath := filepath.Join(sandbox, "pgsock", "export.json")
		if err := os.WriteFile(sockPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runApply(base(), sockPath, digest)
		if code != 1 || stdout != "" || !strings.Contains(stderr, "direct .json child") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("source symlink", func(t *testing.T) {
		linkPath := filepath.Join(sandbox, "link.json")
		if err := os.Symlink(path, linkPath); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runApply(base(), linkPath, digest)
		if code != 1 || stdout != "" || !strings.Contains(stderr, "canonical") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("source nested", func(t *testing.T) {
		nested := filepath.Join(sandbox, "nested")
		if err := os.Mkdir(nested, 0o700); err != nil {
			t.Fatal(err)
		}
		nestedPath := filepath.Join(nested, "export.json")
		if err := os.WriteFile(nestedPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runApply(base(), nestedPath, digest)
		if code != 1 || stdout != "" || !strings.Contains(stderr, "direct .json child") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("source extension", func(t *testing.T) {
		wrongPath := filepath.Join(sandbox, "export.txt")
		if err := os.WriteFile(wrongPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runApply(base(), wrongPath, digest)
		if code != 1 || stdout != "" || !strings.Contains(stderr, "direct .json child") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})

	t.Run("unsafe input generic", func(t *testing.T) {
		m := validFixture()
		casts := m["castMembers"].([]any)
		first := casts[1].(map[string]any)
		clone := make(map[string]any, len(first))
		for key, value := range first {
			clone[key] = value
		}
		first["id"] = "secret-value-1"
		clone["id"] = "secret-value-1"
		m["castMembers"] = append(casts, clone)
		unsafePath := filepath.Join(sandbox, "unsafe.json")
		if err := os.WriteFile(unsafePath, mustMarshal(t, m), 0o600); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := runApply(base(), unsafePath, digest)
		if code != 1 || stdout != "" || !strings.Contains(stderr, "export rejected") || strings.Contains(stderr, "secret-value-1") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	})
}

func TestApplyProjectionIsSafeAndDeterministic(t *testing.T) {
	environment, _, _ := applyTestInput(t)
	m := validFixture()
	settings := entity(m, "campaigns", 0)["settings"].(map[string]any)
	settings["prepDelivery"] = false
	data := mustMarshal(t, m)
	normalized, err := normalizeExport(data, environment)
	if err != nil {
		t.Fatalf("normalizeExport: %v", err)
	}
	expected, err := buildApplyExpected(normalized)
	if err != nil {
		t.Fatalf("buildApplyExpected: %v", err)
	}
	if len(expected.Projection.Campaigns) != 1 {
		t.Fatalf("campaigns = %d", len(expected.Projection.Campaigns))
	}
	campaign := expected.Projection.Campaigns[0]
	if campaign.ID != "camp-1" || campaign.OwnerID != "fixture-operator" || campaign.Status != "setup" ||
		campaign.GMID != nil || campaign.WorkerID != nil || campaign.FolderID != nil {
		t.Fatalf("unsafe campaign projection: %+v", campaign)
	}
	var campaignSettings map[string]any
	if err := json.Unmarshal(campaign.Settings, &campaignSettings); err != nil {
		t.Fatalf("settings JSON: %v", err)
	}
	for _, key := range []string{
		"documentFolder", "obsidianFolder", "foundryWorld", "guildId",
		"schedulingChannelId", "notesChannelId", "recordingChannelId",
	} {
		if _, ok := campaignSettings[key]; ok {
			t.Fatalf("unsafe settings key %q retained: %s", key, campaign.Settings)
		}
	}
	if campaignSettings["foundryPosting"] != false || campaignSettings["prepDelivery"] != false ||
		campaignSettings["notesDelivery"] != false || campaignSettings["mode"] != "full" ||
		campaignSettings["titlePrefix"] != "[L]" || campaignSettings["fixedTeaser"] != "Fixed teaser" {
		t.Fatalf("unexpected safe settings: %s", campaign.Settings)
	}
	campaignJSON, err := json.Marshal(campaign)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"LanternsFolder", "lantern-world", "10000000000000001", "20000000000000001", "30000000000000001", "40000000000000001"} {
		if strings.Contains(string(campaignJSON), secret) {
			t.Fatalf("campaign projection retained %q: %s", secret, campaignJSON)
		}
	}

	if expected.Counts.Campaigns != normalized.Counts.Campaigns ||
		expected.Counts.CastMembers != normalized.Counts.CastMembers ||
		expected.Counts.Rules != normalized.Counts.Rules ||
		expected.Counts.Slots != normalized.Counts.Slots ||
		expected.Counts.Contents != normalized.Counts.Contents ||
		expected.Counts.Absences != normalized.Counts.Absences {
		t.Fatalf("count mismatch: expected=%+v report=%+v", expected.Counts, normalized.Counts)
	}
	exclusions := make(map[string]int, len(expected.Exclusions))
	for _, exclusion := range expected.Exclusions {
		exclusions[exclusion.Code] = exclusion.Count
	}
	locked := 0
	for _, slot := range normalized.Target.Slots {
		if slot.Locked {
			locked++
		}
	}
	if locked == 0 || exclusions["legacy_slot_lock_unrepresented"] != locked {
		t.Fatalf("slot lock exclusion = %d, want %d (%+v)", exclusions["legacy_slot_lock_unrepresented"], locked, expected.Exclusions)
	}
	if exclusions["historical_delivery_excluded"] != normalized.Counts.DeliveryFacts ||
		exclusions["historical_processing_excluded"] != normalized.Counts.ProcessingFacts ||
		exclusions["historical_send_excluded"] != normalized.Counts.NeverReplayedSends {
		t.Fatalf("historical exclusions mismatch: %+v", expected.Exclusions)
	}
	if exclusions["disabled_routing_excluded"] != 7 || exclusions["folder_binding_excluded"] != 1 ||
		exclusions["legacy_gm_assignment_excluded"] != 1 || exclusions["legacy_gm_status_excluded"] != 1 {
		t.Fatalf("legacy binding exclusions mismatch: %+v", expected.Exclusions)
	}
	if len(expected.TargetFingerprint) != 64 || len(expected.ExclusionsFingerprint) != 64 {
		t.Fatalf("invalid fingerprints: %+v", expected)
	}
	again, err := buildApplyExpected(normalized)
	if err != nil {
		t.Fatal(err)
	}
	if again.TargetFingerprint != expected.TargetFingerprint ||
		again.ExclusionsFingerprint != expected.ExclusionsFingerprint {
		t.Fatal("projection fingerprints are not deterministic")
	}

	var shared, private *pgAbsence
	for i := range expected.Projection.Absences {
		absence := &expected.Projection.Absences[i]
		switch absence.SlotID {
		case "slot-1":
			shared = absence
		case "slot-2":
			private = absence
		}
	}
	if shared == nil || private == nil || shared.Status != "out" || shared.SharedReason == nil ||
		*shared.SharedReason != "Ill" || shared.PrivateReason != nil || !shared.ReasonShared ||
		shared.Notes == nil || !strings.Contains(*shared.Notes, "\n") {
		t.Fatalf("shared attendance projection invalid: %+v", shared)
	}
	if private.PrivateReason == nil || *private.PrivateReason != "Busy" ||
		private.SharedReason != nil || private.ReasonShared {
		t.Fatalf("private attendance projection invalid: %+v", private)
	}

	if _, err := buildApplyExpected(&report{}); err == nil {
		t.Fatal("empty target accepted")
	}
	tooMany := validFixture()
	companions := make([]any, 9)
	for i := range companions {
		companions[i] = "Fox"
	}
	entity(tooMany, "castMembers", 1)["companions"] = companions
	tooManyReport, err := normalizeExport(mustMarshal(t, tooMany), environment)
	if err != nil {
		t.Fatalf("normalize companions fixture: %v", err)
	}
	if _, err := buildApplyExpected(tooManyReport); err == nil || !strings.Contains(err.Error(), "companions") {
		t.Fatalf("oversize companions error = %v", err)
	}
}

func TestApplyTimestampAndBytewiseOrderNormalization(t *testing.T) {
	for _, tc := range [][2]string{
		{"2026-01-10T12:00:00+00:00", "2026-01-10T12:00:00Z"},
		{"2024-02-29T23:30:00.123456+05:30", "2024-02-29T18:00:00.123456Z"},
		{"2026-01-10T12:00:00.123456789Z", "2026-01-10T12:00:00.123457Z"},
		{"2026-01-10T14:00:00.500000+02:00", "2026-01-10T12:00:00.5Z"},
	} {
		if got := pgTimestamp(tc[0]); got != tc[1] {
			t.Fatalf("pgTimestamp(%q) = %q, want %q", tc[0], got, tc[1])
		}
	}
	if pgTimestampPtr(nil) != nil {
		t.Fatal("nil timestamp pointer normalized")
	}
	for _, tc := range [][2]string{
		{"campaign", readCampaignSQL},
		{"cast", readCastSQL},
		{"rule", readRuleSQL},
		{"slot", readSlotSQL},
		{"content", readContentSQL},
		{"absence", readAbsenceSQL},
	} {
		if strings.Count(tc[1], `collate "C"`) == 0 {
			t.Fatalf("%s read query lacks bytewise collation: %s", tc[0], tc[1])
		}
	}
}
