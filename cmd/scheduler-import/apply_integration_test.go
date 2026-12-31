// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gm-ledger/internal/ledger"
)

func TestApplyRehearsalIntegration(t *testing.T) {
	if os.Getenv("LEDGER_IMPORT_REHEARSAL_TEST") != "1" {
		t.Skip("set LEDGER_IMPORT_REHEARSAL_TEST=1 for joined synthetic PostgreSQL import rehearsal")
	}
	environment, sourceData, digest := applyTestInput(t)
	root, role := os.Getenv("LEDGER_SANDBOX"), os.Getenv("LEDGER_DB_USER")
	if root == "" || role == "" {
		t.Fatal("LEDGER_IMPORT_REHEARSAL_TEST=1 requires LEDGER_SANDBOX and LEDGER_DB_USER")
	}
	if got := os.Getenv("LEDGER_ENV"); got != environment {
		t.Fatalf("LEDGER_ENV must be exactly %q, got %q", environment, got)
	}
	if err := validateApplySandbox(root); err != nil {
		t.Fatalf("designated rehearsal sandbox: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, importRehearsalMarkerName), []byte(environment+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateImportRehearsalMarker(root, environment); err != nil {
		t.Fatalf("rehearsal marker: %v", err)
	}

	ctx := context.Background()
	store, err := ledger.Open(ctx, root, environment, role, true)
	if err != nil {
		t.Fatalf("migrate verified synthetic root: %v", err)
	}
	defer func() { _ = store.DB.Close() }()
	var listenAddresses string
	if err := store.DB.QueryRowContext(ctx, `select current_setting('listen_addresses')`).Scan(&listenAddresses); err != nil || listenAddresses != "" {
		t.Fatalf("target PostgreSQL listen_addresses = %q, want empty (err=%v)", listenAddresses, err)
	}

	writeFile := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	sourcePath := writeFile("export.json", sourceData)
	fixture := func() map[string]any {
		m := validFixture()
		entity(m, "campaigns", 0)["settings"].(map[string]any)["prepDelivery"] = false
		return m
	}
	wrongPin := fixture()
	wrongPin["source"].(map[string]any)["pin"] = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	wrongPinPath := writeFile("wrong-pin.json", mustMarshal(t, wrongPin))
	dangling := fixture()
	entity(dangling, "absences", 1)["castMemberId"] = "missing-seat"
	danglingPath := writeFile("dangling-seat.json", mustMarshal(t, dangling))
	changed := fixture()
	entity(changed, "campaigns", 0)["name"] = "Lanterns Drifted"
	changedData := mustMarshal(t, changed)
	changedReport, err := normalizeExport(changedData, environment)
	if err != nil || len(changedReport.Holds) != 0 {
		t.Fatalf("changed fixture: report=%+v err=%v", changedReport, err)
	}
	changedPath := writeFile("changed.json", changedData)

	unrelated := map[string][]byte{
		"unrelated.lock": []byte("synthetic legacy lock sentinel\n"),
		"unrelated.pdf":  []byte("%PDF-1.4 synthetic unrelated pdf\n"),
	}
	for name, data := range unrelated {
		writeFile(name, data)
	}

	baseSnapshot := func() string {
		t.Helper()
		var out string
		if err := store.DB.QueryRowContext(ctx, `select jsonb_build_array(
			(select coalesce(jsonb_agg(to_jsonb(t) order by t.id collate "C"), jsonb_build_array()) from (select * from public.account) t),
			(select coalesce(jsonb_agg(to_jsonb(t) order by t.account_id collate "C"), jsonb_build_array()) from (select * from public.operator_grant) t),
			(select coalesce(jsonb_agg(to_jsonb(t) order by t.singleton), jsonb_build_array()) from (select * from public.gm_ledger_meta) t)
		)::text`).Scan(&out); err != nil {
			t.Fatalf("base row snapshot: %v", err)
		}
		return out
	}
	assertFresh := func(label string) {
		t.Helper()
		var schemaExists bool
		if err := store.DB.QueryRowContext(ctx, `select exists (
			select 1 from pg_catalog.pg_namespace where nspname = $1
		)`, importSchemaName).Scan(&schemaExists); err != nil {
			t.Fatalf("%s: check import schema: %v", label, err)
		}
		if schemaExists {
			t.Fatalf("%s: ledger_import schema remains", label)
		}
		for _, table := range importEvidenceTables {
			var exists bool
			if err := store.DB.QueryRowContext(ctx, `select exists (
				select 1 from public.`+table+` limit 1
			)`).Scan(&exists); err != nil {
				t.Fatalf("%s: check %s: %v", label, table, err)
			}
			if exists {
				t.Fatalf("%s: public.%s is not empty", label, table)
			}
		}
	}
	manifestSnapshot := func() string {
		t.Helper()
		var out string
		if err := store.DB.QueryRowContext(ctx, `select coalesce(
			jsonb_agg(to_jsonb(t) order by t.singleton), jsonb_build_array()
		)::text from (select * from ledger_import.import_manifest) t`).Scan(&out); err != nil {
			t.Fatalf("manifest snapshot: %v", err)
		}
		return out
	}
	projection := func() projectedTarget {
		t.Helper()
		tx, err := store.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		actual, err := readProjection(ctx, tx)
		if err != nil {
			t.Fatalf("read projection: %v", err)
		}
		return actual
	}

	baseBefore := baseSnapshot()
	baseEnv := map[string]string{
		"LEDGER_IMPORT_REHEARSAL": "1",
		"LEDGER_ENV":              environment,
		"LEDGER_SANDBOX":          root,
		"LEDGER_DB_USER":          role,
	}
	runCLI := func(source, digest string) (int, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run([]string{"--apply-rehearsal", source, digest}, applyTestGetenv(baseEnv), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	var dryRunOutputs [2]string
	for i := range dryRunOutputs {
		var stdout, stderr bytes.Buffer
		code := run([]string{"--dry-run", sourcePath}, applyTestGetenv(baseEnv), &stdout, &stderr)
		if code != 0 || stderr.Len() != 0 {
			t.Fatalf("dry-run %d: code=%d stderr=%q", i+1, code, stderr.String())
		}
		var dry map[string]any
		if err := json.Unmarshal(stdout.Bytes(), &dry); err != nil {
			t.Fatalf("dry-run %d JSON: %v", i+1, err)
		}
		if dry["dryRun"] != true || dry["databaseConnected"] != false || dry["imported"] != false {
			t.Fatalf("dry-run %d flags: %+v", i+1, dry)
		}
		dryRunOutputs[i] = stdout.String()
	}
	if dryRunOutputs[0] != dryRunOutputs[1] {
		t.Fatal("dry-run output changed between runs")
	}
	assertFresh("dry-run")
	if got := baseSnapshot(); got != baseBefore {
		t.Fatal("dry-run changed base rows")
	}

	for _, tc := range []struct {
		name, source, digest, wantErr string
	}{
		{"wrong pin", wrongPinPath, digest, "export rejected"},
		{"wrong digest", sourcePath, strings.Repeat("0", 64), "canonical digest mismatch"},
		{"dangling seat", danglingPath, digest, "export rejected"},
	} {
		code, stdout, stderr := runCLI(tc.source, tc.digest)
		if code != 1 || stdout != "" || !strings.Contains(stderr, tc.wantErr) {
			t.Fatalf("%s: code=%d stdout=%q stderr=%q", tc.name, code, stdout, stderr)
		}
		assertFresh(tc.name)
		if got := baseSnapshot(); got != baseBefore {
			t.Fatalf("%s: base rows changed", tc.name)
		}
	}

	if _, err := store.DB.ExecContext(ctx, `insert into public.campaign (id, owner_id, name)
		values ('pre-existing-target', 'fixture-operator', 'Pre-existing Target')`); err != nil {
		t.Fatalf("seed nonempty initial target: %v", err)
	}
	code, stdout, stderr := runCLI(sourcePath, digest)
	if code != 1 || stdout != "" || !strings.Contains(stderr, errApplyConflict.Error()) {
		t.Fatalf("nonempty initial target: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var schemaExists bool
	if err := store.DB.QueryRowContext(ctx, `select exists (
		select 1 from pg_catalog.pg_namespace where nspname = $1
	)`, importSchemaName).Scan(&schemaExists); err != nil || schemaExists {
		t.Fatalf("nonempty initial target created import schema: exists=%v err=%v", schemaExists, err)
	}
	if _, err := store.DB.ExecContext(ctx, `delete from public.campaign where id = 'pre-existing-target'`); err != nil {
		t.Fatalf("remove initial target fixture: %v", err)
	}
	assertFresh("after removing nonempty initial target")

	if _, err := store.DB.ExecContext(ctx, `alter table public.cast_member
		add constraint apply_expected_projection_failure check (id <> 'cast-player')`); err != nil {
		t.Fatalf("add expected-projection failure constraint: %v", err)
	}
	t.Cleanup(func() {
		_, _ = store.DB.ExecContext(ctx, `alter table public.cast_member
			drop constraint if exists apply_expected_projection_failure`)
	})
	code, stdout, stderr = runCLI(sourcePath, digest)
	if code != 1 || stdout != "" || !strings.Contains(stderr, errApplyDB.Error()) {
		t.Fatalf("forced projection failure: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	assertFresh("forced projection failure after first insert")
	if got := baseSnapshot(); got != baseBefore {
		t.Fatal("forced projection failure changed base rows")
	}
	if _, err := store.DB.ExecContext(ctx, `alter table public.cast_member
		drop constraint apply_expected_projection_failure`); err != nil {
		t.Fatalf("drop expected-projection failure constraint: %v", err)
	}

	normalized, err := normalizeExport(sourceData, environment)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := buildApplyExpected(normalized)
	if err != nil {
		t.Fatal(err)
	}

	type cliResult struct {
		code           int
		stdout, stderr string
	}
	results := make(chan cliResult, 2)
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			var stdout, stderr bytes.Buffer
			code := run([]string{"--apply-rehearsal", sourcePath, digest}, applyTestGetenv(baseEnv), &stdout, &stderr)
			results <- cliResult{code: code, stdout: stdout.String(), stderr: stderr.String()}
		}()
	}
	close(start)
	var applied applyReport
	appliedCount, noopCount := 0, 0
	for i := 0; i < 2; i++ {
		result := <-results
		if result.code != 0 || result.stderr != "" || result.stdout == "" {
			t.Fatalf("overlapping apply %d: code=%d stdout=%q stderr=%q", i, result.code, result.stdout, result.stderr)
		}
		var report applyReport
		if err := json.Unmarshal([]byte(result.stdout), &report); err != nil {
			t.Fatalf("overlapping apply %d report JSON: %v", i, err)
		}
		if report.DryRun || report.Mode != "apply-rehearsal" ||
			!report.DatabaseConnected || !report.Verified ||
			report.Environment != environment || report.SourcePin != expectedPin ||
			report.SourceVersion != expectedPin || report.CanonicalDigest != digest ||
			report.TargetFingerprint != expected.TargetFingerprint ||
			report.ExclusionsFingerprint != expected.ExclusionsFingerprint ||
			report.Counts != (applyCounts{Campaigns: 1, CastMembers: 3, Rules: 1, Slots: 5, Contents: 2, Absences: 2}) {
			t.Fatalf("unexpected overlapping apply report: %+v", report)
		}
		switch report.Outcome {
		case "applied":
			if !report.Imported {
				t.Fatalf("applied report not imported: %+v", report)
			}
			appliedCount++
			applied = report
		case "noop":
			if report.Imported {
				t.Fatalf("noop report imported: %+v", report)
			}
			noopCount++
		default:
			t.Fatalf("unexpected overlapping apply outcome: %+v", report)
		}
		if strings.Contains(result.stdout, "Busy") || strings.Contains(result.stderr, "Busy") {
			t.Fatalf("apply output leaked exact private reason: stdout=%q stderr=%q", result.stdout, result.stderr)
		}
	}
	if appliedCount != 1 || noopCount != 1 {
		t.Fatalf("overlapping first apply outcomes: applied=%d noop=%d", appliedCount, noopCount)
	}
	wantExclusions := map[string]int{
		"disabled_routing_excluded":      7,
		"folder_binding_excluded":        1,
		"historical_delivery_excluded":   4,
		"historical_processing_excluded": 2,
		"historical_send_excluded":       1,
		"legacy_gm_assignment_excluded":  1,
		"legacy_gm_status_excluded":      1,
		"legacy_slot_lock_unrepresented": 3,
	}
	gotExclusions := make(map[string]int, len(applied.Exclusions))
	for _, exclusion := range applied.Exclusions {
		gotExclusions[exclusion.Code] = exclusion.Count
	}
	if !reflect.DeepEqual(gotExclusions, wantExclusions) {
		t.Fatalf("exclusions = %+v, want %+v", gotExclusions, wantExclusions)
	}
	if actual := projection(); !reflect.DeepEqual(actual, expected.Projection) {
		t.Fatalf("stored projection mismatch:\nactual=%+v\nexpected=%+v", actual, expected.Projection)
	}

	var campaignIDs, castIDs, ruleDates, slotIDs, contentNumbers, attendanceKeys string
	if err := store.DB.QueryRowContext(ctx, `select
		(select string_agg(id, ',' order by id collate "C") from public.campaign),
		(select string_agg(id, ',' order by id collate "C") from public.cast_member),
		(select string_agg(effective_date::text, ',' order by effective_date) from public.recurrence_rule),
		(select string_agg(id, ',' order by id collate "C") from public.slot),
		(select string_agg(number::text, ',' order by number) from public.content),
		(select string_agg(slot_id || ':' || cast_member_id, ',' order by slot_id collate "C", cast_member_id collate "C") from public.attendance)`).Scan(
		&campaignIDs, &castIDs, &ruleDates, &slotIDs, &contentNumbers, &attendanceKeys); err != nil {
		t.Fatalf("read exact IDs: %v", err)
	}
	if campaignIDs != "camp-1" || castIDs != "cast-gm,cast-player,cast-retired" ||
		ruleDates != "2026-01-01" || slotIDs != "slot-0,slot-1,slot-2,slot-cancel,slot-skip" ||
		contentNumbers != "0,1" || attendanceKeys != "slot-1:cast-player,slot-2:cast-player" {
		t.Fatalf("exact IDs: campaigns=%q cast=%q rules=%q slots=%q contents=%q attendance=%q",
			campaignIDs, castIDs, ruleDates, slotIDs, contentNumbers, attendanceKeys)
	}

	var foundryPosting, prepDelivery, notesDelivery, routeFields bool
	if err := store.DB.QueryRowContext(ctx, `select
		(settings->>'foundryPosting')::boolean,
		(settings->>'prepDelivery')::boolean,
		(settings->>'notesDelivery')::boolean,
		settings ?| array['foundryWorld', 'guildId', 'schedulingChannelId', 'notesChannelId', 'recordingChannelId', 'obsidianFolder']
		from public.campaign where id = 'camp-1'`).Scan(
		&foundryPosting, &prepDelivery, &notesDelivery, &routeFields); err != nil {
		t.Fatalf("read projected routes: %v", err)
	}
	if foundryPosting || prepDelivery || notesDelivery || routeFields {
		t.Fatalf("routes not disabled: flags=%v/%v/%v fields=%v", foundryPosting, prepDelivery, notesDelivery, routeFields)
	}

	var privateReason, sharedReason string
	if err := store.DB.QueryRowContext(ctx, `select coalesce(private_reason, ''), coalesce(shared_reason, '')
		from public.attendance where campaign_id = 'camp-1' and slot_id = 'slot-2' and cast_member_id = 'cast-player'`).Scan(
		&privateReason, &sharedReason); err != nil {
		t.Fatalf("read private attendance: %v", err)
	}
	if privateReason != "Busy" || sharedReason != "" {
		t.Fatalf("private attendance = %q/%q", privateReason, sharedReason)
	}
	if err := store.DB.QueryRowContext(ctx, `select coalesce(private_reason, ''), coalesce(shared_reason, '')
		from public.attendance where campaign_id = 'camp-1' and slot_id = 'slot-1' and cast_member_id = 'cast-player'`).Scan(
		&privateReason, &sharedReason); err != nil {
		t.Fatalf("read shared attendance: %v", err)
	}
	if sharedReason != "Ill" || privateReason != "" {
		t.Fatalf("shared attendance = %q/%q", privateReason, sharedReason)
	}

	for _, table := range importForbiddenTables {
		var exists bool
		if err := store.DB.QueryRowContext(ctx, `select exists (
			select 1 from public.`+table+` limit 1
		)`).Scan(&exists); err != nil || exists {
			t.Fatalf("forbidden public.%s after apply: exists=%v err=%v", table, exists, err)
		}
	}
	var manifestRows, manifestSchema int
	var manifestEnvironment, manifestVersion, manifestPin, manifestConverter, manifestDigest, manifestTarget, manifestExclusions string
	if err := store.DB.QueryRowContext(ctx, `select count(*) from ledger_import.import_manifest`).Scan(&manifestRows); err != nil || manifestRows != 1 {
		t.Fatalf("manifest rows = %d, err=%v", manifestRows, err)
	}
	if err := store.DB.QueryRowContext(ctx, `select environment, source_schema_version, source_version, source_pin,
		converter_version, canonical_digest, target_fingerprint, exclusions_fingerprint
		from ledger_import.import_manifest where singleton`).Scan(
		&manifestEnvironment, &manifestSchema, &manifestVersion, &manifestPin,
		&manifestConverter, &manifestDigest, &manifestTarget, &manifestExclusions); err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if manifestEnvironment != environment || manifestSchema != 1 || manifestVersion != expectedPin ||
		manifestPin != expectedPin || manifestConverter != expected.ConverterVersion ||
		manifestDigest != digest || manifestTarget != expected.TargetFingerprint ||
		manifestExclusions != expected.ExclusionsFingerprint {
		t.Fatal("manifest fields mismatch")
	}
	if got := baseSnapshot(); got != baseBefore {
		t.Fatal("successful apply changed unrelated base rows")
	}
	for name, want := range unrelated {
		path := filepath.Join(root, name)
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("unrelated file %s changed: err=%v got=%q", name, err, got)
		}
		info, err := os.Lstat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("unrelated file %s mode changed: info=%v err=%v", name, info, err)
		}
	}

	manifestBefore := manifestSnapshot()
	code, stdout, stderr = runCLI(sourcePath, digest)
	if code != 0 || stderr != "" || stdout == "" {
		t.Fatalf("replay: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var replay applyReport
	if err := json.Unmarshal([]byte(stdout), &replay); err != nil {
		t.Fatalf("replay report JSON: %v", err)
	}
	if replay.Outcome != "noop" || replay.Imported || !replay.Verified || replay.DryRun ||
		replay.CanonicalDigest != digest || replay.TargetFingerprint != expected.TargetFingerprint ||
		replay.Counts != applied.Counts {
		t.Fatalf("unexpected replay report: %+v", replay)
	}
	if strings.Contains(stdout, "Busy") {
		t.Fatalf("replay output leaked private reason: %q", stdout)
	}
	if manifestSnapshot() != manifestBefore {
		t.Fatal("replay changed import manifest")
	}
	if actual := projection(); !reflect.DeepEqual(actual, expected.Projection) {
		t.Fatal("replay changed projection")
	}

	code, stdout, stderr = runCLI(changedPath, changedReport.Manifest.CanonicalDigest)
	if code != 1 || stdout != "" || !strings.Contains(stderr, errApplyConflict.Error()) {
		t.Fatalf("manifest drift: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if manifestSnapshot() != manifestBefore {
		t.Fatal("manifest drift rejection changed import manifest")
	}
	if actual := projection(); !reflect.DeepEqual(actual, expected.Projection) {
		t.Fatal("manifest drift rejection changed projection")
	}

	if _, err := store.DB.ExecContext(ctx, `update public.campaign set name = 'Drifted' where id = 'camp-1'`); err != nil {
		t.Fatalf("drift target row: %v", err)
	}
	code, stdout, stderr = runCLI(sourcePath, digest)
	if code != 1 || stdout != "" || !strings.Contains(stderr, errApplyVerify.Error()) {
		t.Fatalf("target drift: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var driftedName string
	if err := store.DB.QueryRowContext(ctx, `select name from public.campaign where id = 'camp-1'`).Scan(&driftedName); err != nil || driftedName != "Drifted" {
		t.Fatalf("target drift was overwritten: name=%q err=%v", driftedName, err)
	}
	if _, err := store.DB.ExecContext(ctx, `update public.campaign set name = 'Lanterns' where id = 'camp-1'`); err != nil {
		t.Fatalf("restore drifted target row: %v", err)
	}
	code, stdout, stderr = runCLI(sourcePath, digest)
	if code != 0 || stderr != "" {
		t.Fatalf("final replay after drift restore: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if err := json.Unmarshal([]byte(stdout), &replay); err != nil || replay.Outcome != "noop" {
		t.Fatalf("final replay outcome: report=%+v err=%v", replay, err)
	}
	if actual := projection(); !reflect.DeepEqual(actual, expected.Projection) {
		t.Fatal("final replay projection mismatch")
	}
	if manifestSnapshot() != manifestBefore {
		t.Fatal("final replay changed import manifest")
	}

	info, err := os.Lstat(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	sourceAfter, err := os.ReadFile(sourcePath)
	if err != nil || !bytes.Equal(sourceAfter, sourceData) || info.Mode().Perm() != 0o600 {
		t.Fatalf("source copy changed: err=%v mode=%v bytes=%d", err, info.Mode().Perm(), len(sourceAfter))
	}
}

func TestApplyBackupFutureCalendarIntegration(t *testing.T) {
	if os.Getenv("LEDGER_IMPORT_BACKUP_TEST") != "1" {
		t.Skip("set LEDGER_IMPORT_BACKUP_TEST=1 for joined synthetic PostgreSQL backup future-calendar regression")
	}
	const (
		environment = "synthetic-m5-calendar-test"
		campaignID  = "camp-1"
		asOf        = "2026-02-20T18:00:00Z"
	)
	root, role := os.Getenv("LEDGER_SANDBOX"), os.Getenv("LEDGER_DB_USER")
	if root == "" || role == "" {
		t.Fatal("LEDGER_IMPORT_BACKUP_TEST=1 requires LEDGER_SANDBOX and LEDGER_DB_USER")
	}
	if got := os.Getenv("LEDGER_ENV"); got != environment {
		t.Fatalf("LEDGER_ENV must be exactly %q, got %q", environment, got)
	}
	if err := validateApplySandbox(root); err != nil {
		t.Fatalf("designated backup sandbox: %v", err)
	}
	for _, marker := range []string{importRehearsalMarkerName, importBackupRehearsalMarkerName} {
		if err := os.WriteFile(filepath.Join(root, marker), []byte(environment+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	store, err := ledger.Open(ctx, root, environment, role, true)
	if err != nil {
		t.Fatalf("migrate verified synthetic root: %v", err)
	}
	defer func() { _ = store.DB.Close() }()
	fixture := validFixture()
	fixture["environment"] = environment
	campaign := entity(fixture, "campaigns", 0)
	campaign["name"], campaign["statusAt"], campaign["startNumber"] = "The Copper Meridian", asOf, 11
	settings := campaign["settings"].(map[string]any)
	settings["prepDelivery"], settings["notesDelivery"] = false, false
	for _, key := range []string{"discordReceipts", "notesPublications", "discordJobs", "processingFacts"} {
		delete(fixture, key)
	}
	fixture["rules"] = []any{map[string]any{"id": "rule-m5-weekly", "campaignId": campaignID, "effective": "2026-02-01", "firstDate": "2026-02-22", "localTime": "13:00", "timezone": "America/Chicago", "honorsDst": true, "duration": 210, "pattern": "weekly", "ordinal": nil}}
	slot := func(id, date, start string, number any, skipped bool) any {
		return map[string]any{"id": id, "campaignId": campaignID, "date": date, "timezone": "America/Chicago", "startAt": start, "duration": 210, "durationOverride": nil, "timeOverride": nil, "extra": false, "sessionZero": false, "cancelled": false, "skipped": skipped, "number": number}
	}
	fixture["slots"] = []any{
		slot("m5-slot-1", "2026-02-22", "2026-02-22T19:00:00Z", 11, false),
		slot("m5-slot-2", "2026-03-01", "2026-03-01T19:00:00Z", nil, true),
		slot("m5-slot-3", "2026-03-08", "2026-03-08T18:00:00Z", 12, false),
		slot("m5-slot-4", "2026-03-15", "2026-03-15T18:00:00Z", 13, false),
		slot("m5-slot-5", "2026-03-22", "2026-03-22T18:00:00Z", 14, false),
	}
	fixture["contents"], fixture["absences"] = []any{}, []any{}
	sourceData := mustMarshal(t, fixture)
	sourcePath := filepath.Join(root, "backup-future-calendar.json")
	if err := os.WriteFile(sourcePath, sourceData, 0o600); err != nil {
		t.Fatal(err)
	}
	normalized, err := normalizeExportMode(sourceData, environment, importModeBackup)
	if err != nil || len(normalized.Holds) != 0 || normalized.Source.Pin != expectedPin || normalized.Source.Version != expectedPin {
		t.Fatalf("backup fixture normalization: report=%+v err=%v", normalized, err)
	}
	digest := normalized.Manifest.CanonicalDigest
	baseEnv := map[string]string{"LEDGER_IMPORT_REHEARSAL": "1", "LEDGER_IMPORT_BACKUP_REHEARSAL": "1", "LEDGER_ENV": environment, "LEDGER_SANDBOX": root, "LEDGER_DB_USER": role}
	runApply := func(source, digest string) (int, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run([]string{"--apply-backup-rehearsal", source, digest}, applyTestGetenv(baseEnv), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	baseEnv["LEDGER_IMPORT_BACKUP_REHEARSAL"] = ""
	code, stdout, stderr := runApply(sourcePath, digest)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "LEDGER_IMPORT_BACKUP_REHEARSAL=1") {
		t.Fatalf("backup opt-in guard: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	baseEnv["LEDGER_IMPORT_BACKUP_REHEARSAL"] = "1"
	var before int
	if err := store.DB.QueryRowContext(ctx, `select (select count(*) from public.campaign) + (select count(*) from public.cast_member) + (select count(*) from public.recurrence_rule) + (select count(*) from public.slot) + (select count(*) from public.content) + (select count(*) from public.attendance)`).Scan(&before); err != nil || before != 0 {
		t.Fatalf("projection not empty before apply: rows=%d err=%v", before, err)
	}
	code, stdout, stderr = runApply(sourcePath, digest)
	if code != 0 || stderr != "" || stdout == "" {
		t.Fatalf("backup apply: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var applied applyReport
	if err := json.Unmarshal([]byte(stdout), &applied); err != nil || applied.DryRun || applied.Mode != "apply-backup-rehearsal" ||
		applied.Outcome != "applied" || !applied.DatabaseConnected || !applied.Imported || !applied.Verified ||
		applied.Environment != environment || applied.SourcePin != expectedPin || applied.SourceVersion != expectedPin ||
		applied.Counts != (applyCounts{Campaigns: 1, CastMembers: 3, Rules: 1, Slots: 5}) {
		t.Fatalf("unexpected backup apply: report=%+v err=%v", applied, err)
	}
	type slotTuple struct {
		ID, Date, Start, Timezone string
		Number                    *int
		Skipped                   bool
		Duration                  int
	}
	num := func(n int) *int { return &n }
	wantSlots := []slotTuple{
		{"m5-slot-1", "2026-02-22", "2026-02-22T19:00:00Z", "America/Chicago", num(11), false, 210},
		{"m5-slot-2", "2026-03-01", "2026-03-01T19:00:00Z", "America/Chicago", nil, true, 210},
		{"m5-slot-3", "2026-03-08", "2026-03-08T18:00:00Z", "America/Chicago", num(12), false, 210},
		{"m5-slot-4", "2026-03-15", "2026-03-15T18:00:00Z", "America/Chicago", num(13), false, 210},
		{"m5-slot-5", "2026-03-22", "2026-03-22T18:00:00Z", "America/Chicago", num(14), false, 210},
	}
	rows, err := store.DB.QueryContext(ctx, `select id, date::text, to_char(start_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), number, skipped, duration_minutes, timezone from public.slot where campaign_id = $1 order by start_at, id`, campaignID)
	if err != nil {
		t.Fatalf("read slots: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var gotSlots []slotTuple
	for rows.Next() {
		var row slotTuple
		if err := rows.Scan(&row.ID, &row.Date, &row.Start, &row.Number, &row.Skipped, &row.Duration, &row.Timezone); err != nil {
			t.Fatalf("scan slot: %v", err)
		}
		gotSlots = append(gotSlots, row)
	}
	if err := rows.Err(); err != nil || !reflect.DeepEqual(gotSlots, wantSlots) {
		t.Fatalf("slots = %+v, want %+v (err=%v)", gotSlots, wantSlots, err)
	}
	var firstFour, rule, campaignRow, noEffect, grants string
	if err := store.DB.QueryRowContext(ctx, `select string_agg(id || ':' || number, ',' order by start_at, id) from (select id, number, start_at from public.slot where campaign_id = $1 and start_at > $2::timestamptz and not skipped and not cancelled order by start_at, id limit 4) s`, campaignID, asOf).Scan(&firstFour); err != nil || firstFour != "m5-slot-1:11,m5-slot-3:12,m5-slot-4:13,m5-slot-5:14" {
		t.Fatalf("first four playable slots = %q err=%v", firstFour, err)
	}
	if err := store.DB.QueryRowContext(ctx, `select concat_ws('|', effective_date::text, first_date::text, local_time, timezone, honors_dst, duration_minutes, pattern, coalesce(monthly_ordinal::text, '')) from public.recurrence_rule where campaign_id = $1`, campaignID).Scan(&rule); err != nil || rule != "2026-02-01|2026-02-22|13:00|America/Chicago|t|210|weekly|" {
		t.Fatalf("weekly rule = %q err=%v", rule, err)
	}
	if err := store.DB.QueryRowContext(ctx, `select concat_ws('|', id, owner_id, name, status, coalesce(worker_id, ''), coalesce(folder_id, ''), coalesce(gm_id, ''), start_number, to_char(status_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'), (settings->>'foundryPosting')::boolean, (settings->>'prepDelivery')::boolean, (settings->>'notesDelivery')::boolean, settings ?| array['documentFolder', 'obsidianFolder', 'foundryWorld', 'guildId', 'schedulingChannelId', 'notesChannelId', 'recordingChannelId']) from public.campaign where id = $1`, campaignID).Scan(&campaignRow); err != nil || campaignRow != campaignID+"|fixture-operator|The Copper Meridian|setup||||11|"+asOf+"|f|f|f|f" {
		t.Fatalf("campaign = %q err=%v", campaignRow, err)
	}
	if err := store.DB.QueryRowContext(ctx, `select (select count(*) from public.attendance where campaign_id = $1)::text || '/' || (select count(*) from public.content where campaign_id = $1)::text, (select string_agg(account_id, ',' order by account_id collate "C") from public.operator_grant)`, campaignID).Scan(&noEffect, &grants); err != nil || noEffect != "0/0" || grants != "fixture-operator" {
		t.Fatalf("no-effect/grant rows: attendance/content=%q grants=%q err=%v", noEffect, grants, err)
	}
	for _, table := range importForbiddenTables {
		var exists bool
		if err := store.DB.QueryRowContext(ctx, `select exists (select 1 from public.`+table+` limit 1)`).Scan(&exists); err != nil || exists {
			t.Fatalf("forbidden public.%s resurrected: exists=%v err=%v", table, exists, err)
		}
	}
	code, stdout, stderr = runApply(sourcePath, digest)
	if code != 0 || stderr != "" || stdout == "" {
		t.Fatalf("backup replay: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var replay applyReport
	if err := json.Unmarshal([]byte(stdout), &replay); err != nil || replay.DryRun || replay.Mode != applied.Mode ||
		replay.Outcome != "noop" || !replay.DatabaseConnected || replay.Imported || !replay.Verified ||
		replay.SourcePin != expectedPin || replay.SourceVersion != expectedPin || replay.Counts != applied.Counts {
		t.Fatalf("unexpected backup replay: report=%+v err=%v", replay, err)
	}
}
