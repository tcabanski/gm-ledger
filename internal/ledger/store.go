// SPDX-License-Identifier: GPL-3.0-or-later

package ledger

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

//go:embed 001.sql
var migration001SQL string

//go:embed 002.sql
var migration002SQL string

//go:embed 003.sql
var migration003SQL string

//go:embed 004.sql
var migration004SQL string

//go:embed 005.sql
var migration005SQL string

//go:embed 006.sql
var migration006SQL string

//go:embed 007.sql
var migration007SQL string

const (
	databaseName       = "gm_ledger_test"
	hostedDatabaseName = "gm_ledger"
	markerName         = ".gm-ledger-synthetic"
	hostedMarkerName   = ".gm-ledger-hosted"
	maxMarkerFileBytes = 1024
	metadataTable      = "gm_ledger_meta"
	migrationLockKey   = int64(0x676d5f6c65646772)
	connectTimeout     = 5 * time.Second
	operationTimeout   = 10 * time.Second
	pgPort             = uint16(5432)
	pgSocketName       = ".s.PGSQL.5432"

	metadataOldColumns   = "singleton,environment,migration_checksum"
	metadataMidColumns   = "singleton,environment,migration_checksum,migration_002_checksum"
	metadataV3Columns    = "singleton,environment,migration_checksum,migration_002_checksum,migration_003_checksum"
	metadataV4Columns    = "singleton,environment,migration_checksum,migration_002_checksum,migration_003_checksum,migration_004_checksum"
	metadataFinalColumns = "singleton,environment,migration_checksum,migration_002_checksum,migration_003_checksum,migration_004_checksum,migration_005_checksum"
	metadataV6Columns    = "singleton,environment,migration_checksum,migration_002_checksum,migration_003_checksum,migration_004_checksum,migration_005_checksum,migration_006_checksum"
	metadataV7Columns    = "singleton,environment,migration_checksum,migration_002_checksum,migration_003_checksum,migration_004_checksum,migration_005_checksum,migration_006_checksum,migration_007_checksum"
	baseTables           = "account,audit,campaign,cast_member,claim_receipt,gm_ledger_meta,job,job_event,login_session,oauth_state,operator_grant,slot,worker,worker_folder"
	midTables            = "account,acting_audit,audit,campaign,cast_member,claim_receipt,gm_ledger_meta,job,job_event,login_session,oauth_state,operator_grant,slot,worker,worker_folder"
	v3Tables             = "account,acting_audit,api_key,attendance,audit,campaign,cast_member,claim_receipt,content,discord_guild,discord_interaction_receipt,discord_preference,gm_ledger_meta,job,job_event,login_session,notification_delivery,notification_intent,notification_job,notification_redaction_target,oauth_state,operator_grant,recurrence_rule,slot,worker,worker_folder"
	finalTables          = "account,acting_audit,api_key,attendance,audit,campaign,cast_member,claim_receipt,content,discord_guild,discord_interaction_receipt,discord_preference,editorial_run,gm_ledger_meta,job,job_event,login_session,notification_delivery,notification_intent,notification_job,notification_redaction_target,oauth_state,operator_grant,recurrence_rule,slot,worker,worker_folder"
	v6Tables             = "account,acting_audit,api_key,attendance,audit,campaign,cast_member,claim_receipt,content,discord_guild,discord_interaction_receipt,discord_preference,editorial_recording,editorial_run,editorial_scan,editorial_scan_day,editorial_scan_policy,gm_ledger_meta,job,job_event,login_session,notification_delivery,notification_intent,notification_job,notification_redaction_target,oauth_state,operator_grant,recurrence_rule,slot,worker,worker_folder"
)

var (
	environmentPattern       = regexp.MustCompile(`^synthetic-[a-z0-9-]{1,40}$`)
	hostedEnvironmentPattern = regexp.MustCompile(`^hosted-[a-z0-9-]{1,40}$`)
	rolePattern              = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)
)

// Store is the synthetic or hosted PostgreSQL ledger store.
type Store struct {
	DB          *sql.DB
	Environment string
	Hosted      bool
}

// Open validates the synthetic scratch root and opens the fixed PostgreSQL
// test database. With migrate true it bootstraps or upgrades the staged schema;
// with migrate false it verifies exact final migration metadata and schema.
func Open(ctx context.Context, root, environment, role string, migrate bool) (*Store, error) {
	return openStore(ctx, root, environment, role, migrate, false)
}

// OpenHosted validates the dedicated hosted root/marker and opens the separate
// fixed hosted database. It never accepts synthetic environments or fixture
// grants; bootstrap removes the synthetic fixture account from the fresh DB.
func OpenHosted(ctx context.Context, root, environment, role string, migrate bool) (*Store, error) {
	return openStore(ctx, root, environment, role, migrate, true)
}

func openStore(ctx context.Context, root, environment, role string, migrate, hosted bool) (*Store, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if hosted {
		if !hostedEnvironmentPattern.MatchString(environment) {
			return nil, errors.New("ledger: invalid hosted environment")
		}
	} else if !environmentPattern.MatchString(environment) {
		return nil, errors.New("ledger: invalid synthetic environment")
	}
	if !rolePattern.MatchString(role) {
		return nil, errors.New("ledger: invalid database role")
	}

	root, err := validateRootFor(root, environment, hosted)
	if err != nil {
		return nil, err
	}
	socketPath, err := validateSocketDir(root)
	if err != nil {
		return nil, err
	}

	dbName := databaseName
	if hosted {
		dbName = hostedDatabaseName
	}
	cfg, err := buildPGXConfigForDatabase(socketPath, role, dbName)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()

	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(5 * time.Minute)
	db.SetConnMaxIdleTime(time.Minute)

	if err := verifyIdentityForDatabase(ctx, db, role, dbName); err != nil {
		_ = db.Close()
		return nil, err
	}

	checksum001 := sqlChecksum(migration001SQL)
	checksum002 := sqlChecksum(migration002SQL)
	checksum003 := sqlChecksum(migration003SQL)
	checksum004 := sqlChecksum(migration004SQL)
	checksum005 := sqlChecksum(migration005SQL)
	checksum006 := sqlChecksum(migration006SQL)
	checksum007 := sqlChecksum(migration007SQL)
	if migrate {
		if err := runMigrationFor(ctx, db, environment, hosted, checksum001, checksum002, checksum003, checksum004, checksum005, checksum006, checksum007); err != nil {
			_ = db.Close()
			return nil, err
		}
	} else if err := checkMetadata(ctx, db, environment, checksum001, checksum002, checksum003, checksum004, checksum005, checksum006, checksum007); err != nil {
		_ = db.Close()
		return nil, err
	}

	return &Store{DB: db, Environment: environment, Hosted: hosted}, nil
}

func validateRoot(root, environment string) (string, error) {
	return validateRootFor(root, environment, false)
}

func validateRootFor(root, environment string, hosted bool) (string, error) {
	if root == "" || !filepath.IsAbs(root) || root == string(filepath.Separator) || filepath.Clean(root) != root {
		return "", errors.New("ledger: scratch root must be absolute and canonical")
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("ledger: resolve scratch root: %w", err)
	}
	if resolved != root {
		return "", errors.New("ledger: scratch root must not contain symlinks")
	}

	info, err := os.Lstat(root)
	if err != nil {
		return "", fmt.Errorf("ledger: inspect scratch root: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", errors.New("ledger: scratch root must be a directory, not a symlink")
	}
	if err := requireOwnerOnly(info, "scratch root"); err != nil {
		return "", err
	}

	markerFile := markerName
	markerLabel := "synthetic marker"
	if hosted {
		markerFile = hostedMarkerName
		markerLabel = "hosted marker"
	}
	markerPath := filepath.Join(root, markerFile)
	markerInfo, err := os.Lstat(markerPath)
	if err != nil {
		return "", fmt.Errorf("ledger: inspect %s: %w", markerLabel, err)
	}
	if markerInfo.Mode()&os.ModeSymlink != 0 || !markerInfo.Mode().IsRegular() {
		return "", fmt.Errorf("ledger: %s must be a regular file", markerLabel)
	}
	if hosted {
		if err := requireOwnerOnlyFile(markerInfo, markerLabel); err != nil {
			return "", err
		}
		if markerInfo.Size() <= 0 || markerInfo.Size() > maxMarkerFileBytes {
			return "", fmt.Errorf("ledger: %s has invalid size", markerLabel)
		}
	}
	marker, err := os.ReadFile(markerPath)
	if err != nil {
		return "", fmt.Errorf("ledger: read %s: %w", markerLabel, err)
	}
	if hosted && (len(marker) == 0 || len(marker) > maxMarkerFileBytes) {
		return "", fmt.Errorf("ledger: %s has invalid size", markerLabel)
	}
	if strings.TrimRight(string(marker), "\r\n") != environment {
		return "", fmt.Errorf("ledger: %s does not match environment", markerLabel)
	}
	return root, nil
}

func validateSocketDir(root string) (string, error) {
	dir := filepath.Join(root, "pgsock")
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("ledger: resolve PostgreSQL socket directory: %w", err)
	}
	if resolved != dir {
		return "", errors.New("ledger: PostgreSQL socket directory must not contain symlinks")
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", fmt.Errorf("ledger: inspect PostgreSQL socket directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", errors.New("ledger: PostgreSQL socket directory must be a directory, not a symlink")
	}
	if err := requireOwnerOnly(info, "PostgreSQL socket directory"); err != nil {
		return "", err
	}

	socket := filepath.Join(dir, pgSocketName)
	if socketInfo, err := os.Lstat(socket); err == nil {
		if socketInfo.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("ledger: PostgreSQL socket must not be a symlink")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("ledger: inspect PostgreSQL socket: %w", err)
	}
	return socket, nil
}

func requireOwnerOnly(info os.FileInfo, label string) error {
	if info.Mode().Perm() != 0o700 {
		return fmt.Errorf("ledger: %s must be owner-only (0700)", label)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return fmt.Errorf("ledger: %s must be owned by the current user", label)
	}
	return nil
}

func requireOwnerOnlyFile(info os.FileInfo, label string) error {
	if info.Mode().Perm() != 0o600 {
		return fmt.Errorf("ledger: %s must be owner-only (0600)", label)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return fmt.Errorf("ledger: %s must be owned by the current user", label)
	}
	return nil
}

func buildPGXConfig(socket, role string) (*pgx.ConnConfig, error) {
	return buildPGXConfigForDatabase(socket, role, databaseName)
}

func buildPGXConfigForDatabase(socket, role, database string) (*pgx.ConnConfig, error) {
	if os.Getenv("PGSERVICE") != "" {
		return nil, errors.New("ledger: PGSERVICE is not allowed")
	}
	socketDir := filepath.Dir(socket)
	u := &url.URL{
		Scheme: "postgres",
		Host:   "localhost",
		User:   url.User(role),
		Path:   "/" + database,
	}
	q := url.Values{}
	q.Set("host", socketDir)
	q.Set("port", fmt.Sprintf("%d", pgPort))
	q.Set("sslmode", "disable")
	q.Set("connect_timeout", "5")
	q.Set("target_session_attrs", "any")
	q.Set("passfile", "/dev/null")
	q.Set("password", "")
	u.RawQuery = q.Encode()

	cfg, err := pgx.ParseConfig(u.String())
	if err != nil {
		return nil, fmt.Errorf("ledger: parse explicit PostgreSQL DSN: %w", err)
	}

	cfg.Host = socketDir
	cfg.Port = pgPort
	cfg.Database = database
	cfg.User = role
	cfg.Password = ""
	cfg.TLSConfig = nil
	cfg.Fallbacks = nil
	cfg.RuntimeParams = map[string]string{"search_path": "public"}
	cfg.ConnectTimeout = connectTimeout
	cfg.ValidateConnect = nil
	cfg.KerberosSrvName = ""
	cfg.KerberosSpn = ""
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "unix" || addr != socket {
			return nil, fmt.Errorf("ledger: unexpected PostgreSQL dial target %s %s", network, addr)
		}
		dialer := net.Dialer{Timeout: connectTimeout}
		return dialer.DialContext(ctx, "unix", socket)
	}
	return cfg, nil
}

func sqlChecksum(script string) string {
	sum := sha256.Sum256([]byte(script))
	return hex.EncodeToString(sum[:])
}

func verifyIdentity(ctx context.Context, db *sql.DB, role string) error {
	return verifyIdentityForDatabase(ctx, db, role, databaseName)
}

func verifyIdentityForDatabase(ctx context.Context, db *sql.DB, role, expectedDatabase string) error {
	var database, currentUser string
	var socketOnly bool
	err := db.QueryRowContext(ctx,
		`select cast(current_database() as text), cast(current_user as text), inet_server_addr() is null`,
	).Scan(&database, &currentUser, &socketOnly)
	if err != nil {
		return fmt.Errorf("ledger: verify PostgreSQL connection: %w", err)
	}
	if database != expectedDatabase || currentUser != role || !socketOnly {
		if expectedDatabase == hostedDatabaseName {
			return errors.New("ledger: PostgreSQL connection identity does not match hosted database")
		}
		return errors.New("ledger: PostgreSQL connection identity does not match synthetic test database")
	}
	return nil
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type tableColumnExpectation struct {
	table   string
	columns string
}

func catalogColumns(ctx context.Context, q rowQuerier, table string) (string, error) {
	var columns string
	err := q.QueryRowContext(ctx, `
		select coalesce(string_agg(a.attname::text, ',' order by a.attnum), '')
		from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		join pg_catalog.pg_attribute a on a.attrelid = c.oid
		where n.nspname = 'public' and c.relname = $1
			and a.attnum > 0 and not a.attisdropped`,
		table,
	).Scan(&columns)
	return columns, err
}

func publicTables(ctx context.Context, q rowQuerier) (string, error) {
	var tables string
	err := q.QueryRowContext(ctx, `
		select coalesce(string_agg(c.relname::text, ',' order by c.relname::text collate "C"), '')
		from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p')`,
	).Scan(&tables)
	return tables, err
}

func readMetadata(ctx context.Context, q rowQuerier) (environment, checksum001, checksum002, checksum003, checksum004, checksum005, checksum006, checksum007 string, version int, err error) {
	columns, err := catalogColumns(ctx, q, metadataTable)
	if err != nil {
		return "", "", "", "", "", "", "", "", 0, fmt.Errorf("ledger: read migration metadata: %w", err)
	}
	switch columns {
	case metadataOldColumns:
		err = q.QueryRowContext(ctx,
			`select environment, migration_checksum from public.`+metadataTable+` where singleton`,
		).Scan(&environment, &checksum001)
		version = 1
	case metadataMidColumns:
		err = q.QueryRowContext(ctx,
			`select environment, migration_checksum, migration_002_checksum from public.`+metadataTable+` where singleton`,
		).Scan(&environment, &checksum001, &checksum002)
		version = 2
	case metadataV3Columns:
		err = q.QueryRowContext(ctx,
			`select environment, migration_checksum, migration_002_checksum, migration_003_checksum from public.`+metadataTable+` where singleton`,
		).Scan(&environment, &checksum001, &checksum002, &checksum003)
		version = 3
	case metadataV4Columns:
		err = q.QueryRowContext(ctx,
			`select environment, migration_checksum, migration_002_checksum, migration_003_checksum, migration_004_checksum from public.`+metadataTable+` where singleton`,
		).Scan(&environment, &checksum001, &checksum002, &checksum003, &checksum004)
		version = 4
	case metadataFinalColumns:
		err = q.QueryRowContext(ctx,
			`select environment, migration_checksum, migration_002_checksum, migration_003_checksum, migration_004_checksum, migration_005_checksum from public.`+metadataTable+` where singleton`,
		).Scan(&environment, &checksum001, &checksum002, &checksum003, &checksum004, &checksum005)
		version = 5
	case metadataV6Columns:
		err = q.QueryRowContext(ctx,
			`select environment, migration_checksum, migration_002_checksum, migration_003_checksum, migration_004_checksum, migration_005_checksum, migration_006_checksum from public.`+metadataTable+` where singleton`,
		).Scan(&environment, &checksum001, &checksum002, &checksum003, &checksum004, &checksum005, &checksum006)
		version = 6
	case metadataV7Columns:
		err = q.QueryRowContext(ctx,
			`select environment, migration_checksum, migration_002_checksum, migration_003_checksum, migration_004_checksum, migration_005_checksum, migration_006_checksum, migration_007_checksum from public.`+metadataTable+` where singleton`,
		).Scan(&environment, &checksum001, &checksum002, &checksum003, &checksum004, &checksum005, &checksum006, &checksum007)
		version = 7
	default:
		return "", "", "", "", "", "", "", "", 0, fmt.Errorf("ledger: read migration metadata: unknown metadata schema %q", columns)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", "", "", "", "", "", 0, errors.New("ledger: migration metadata is missing")
	}
	if err != nil {
		return "", "", "", "", "", "", "", "", 0, fmt.Errorf("ledger: read migration metadata: %w", err)
	}
	return environment, checksum001, checksum002, checksum003, checksum004, checksum005, checksum006, checksum007, version, nil
}

func checkSchema(ctx context.Context, q rowQuerier, version int) error {
	wantTables := baseTables
	expectations := []tableColumnExpectation{
		{"login_session", "token_hash,account_id,csrf,expires_at"},
		{"oauth_state", "state_hash,expires_at"},
		{"campaign", "id,owner_id,name,revision,worker_id,folder_id"},
	}
	if version >= 2 {
		wantTables = midTables
		expectations[0].columns += ",mode,acting_account_id"
		expectations[1].columns += ",player_mode"
		expectations[2].columns += ",gm_id"
		expectations = append(expectations, tableColumnExpectation{
			"acting_audit",
			"id,real_account_id,effective_account_id,action,recorded_at",
		})
	}
	if version >= 3 {
		wantTables = v3Tables
		expectations[2].columns += ",status,system,short_name,description,start_number,status_at,settings"
		expectations = append(expectations,
			tableColumnExpectation{"cast_member", "campaign_id,id,character,discord_id,retired_at,discord_name,real_name,is_gm,companions"},
			tableColumnExpectation{"slot", "campaign_id,id,number,date,start_at,duration_minutes,time_override,duration_override_minutes,timezone,skipped,cancelled,extra,session_zero,m1_manual"},
			tableColumnExpectation{"recurrence_rule", "campaign_id,effective_date,first_date,local_time,timezone,honors_dst,duration_minutes,pattern,monthly_ordinal"},
			tableColumnExpectation{"content", "campaign_id,number,title,teaser,title_manual,teaser_manual"},
			tableColumnExpectation{"attendance", "campaign_id,slot_id,cast_member_id,status,shared_reason,private_reason,reason_author_id,reason_shared,notes,updated_by,updated_at"},
			tableColumnExpectation{"api_key", "id,name,token_hash,scopes,created_at,expires_at,revoked_at,rotated_at"},
			tableColumnExpectation{"discord_interaction_receipt", "interaction_id,payload_digest,response,created_at"},
			tableColumnExpectation{"notification_intent", "idempotency_id,campaign_id,kind,route_scope,guild_id,channel_id,gm_id,slot_id,cast_member_id,status,created_at"},
			tableColumnExpectation{"discord_guild", "guild_id,channel_id,timezone,digest_hour,updated_by,updated_at"},
			tableColumnExpectation{"discord_preference", "account_id,dm_opt_in,updated_at"},
			tableColumnExpectation{"notification_job", "idempotency_id,campaign_id,kind,route_scope,guild_id,channel_id,gm_id,slot_id,cast_member_id,attendance_status,payload,state,created_at,updated_at"},
			tableColumnExpectation{"notification_delivery", "job_id,destination_kind,destination_id,state,attempts,claim_token,claimed_at,message_id,error_code,updated_at"},
			tableColumnExpectation{"notification_redaction_target", "redaction_job_id,target_job_id,channel_id,message_id,state,attempts,claim_token,claimed_at,error_code,updated_at"},
		)
	}
	if version >= 4 {
		wantTables = finalTables
		expectations = append(expectations, tableColumnExpectation{
			"editorial_run",
			"id,campaign_id,slot_id,revision,worker_id,input,status,attempt,deadline,reason,created_at",
		})
	}
	if version >= 6 {
		wantTables = v6Tables
		for i := range expectations {
			if expectations[i].table == "editorial_run" {
				expectations[i].columns += ",stop_requested,resume_requested"
			}
		}
		expectations = append(expectations,
			tableColumnExpectation{"editorial_scan", "id,campaign_id,slot_id,revision,worker_id,day,state,attempt,deadline,results,created_at"},
			tableColumnExpectation{"editorial_recording", "run_id,campaign_id,slot_id,digest,identity"},
			tableColumnExpectation{"editorial_scan_policy", "campaign_id,cutoff,enabled,updated_at"},
			tableColumnExpectation{"editorial_scan_day", "campaign_id,day"},
		)
	}
	if version >= 7 {
		for i := range expectations {
			if expectations[i].table == "editorial_recording" {
				expectations[i].columns += ",part_index"
			}
		}
	}
	tables, err := publicTables(ctx, q)
	if err != nil {
		return fmt.Errorf("ledger: inspect public schema: %w", err)
	}
	if tables != wantTables {
		return errors.New("ledger: public schema does not match expected migration schema")
	}
	for _, expected := range expectations {
		columns, err := catalogColumns(ctx, q, expected.table)
		if err != nil {
			return fmt.Errorf("ledger: inspect table schema: %w", err)
		}
		if columns != expected.columns {
			return fmt.Errorf("ledger: table %s does not match expected migration schema", expected.table)
		}
	}
	return nil
}

func checkMetadata(ctx context.Context, q rowQuerier, environment, checksum001, checksum002, checksum003, checksum004, checksum005, checksum006, checksum007 string) error {
	gotEnvironment, gotChecksum001, gotChecksum002, gotChecksum003, gotChecksum004, gotChecksum005, gotChecksum006, gotChecksum007, version, err := readMetadata(ctx, q)
	if err != nil {
		return err
	}
	if version != 7 {
		return errors.New("ledger: migration metadata is from an old schema; run migrate")
	}
	if gotEnvironment != environment || gotChecksum001 != checksum001 || gotChecksum002 != checksum002 || gotChecksum003 != checksum003 || gotChecksum004 != checksum004 || gotChecksum005 != checksum005 || gotChecksum006 != checksum006 || gotChecksum007 != checksum007 {
		return errors.New("ledger: migration metadata does not match embedded migrations")
	}
	return checkSchema(ctx, q, 7)
}

func addAndApplyMigration002(ctx context.Context, tx *sql.Tx, checksum002 string) error {
	if _, err := tx.ExecContext(ctx, `
		alter table public.`+metadataTable+`
			add column migration_002_checksum text
			check (migration_002_checksum ~ '^[0-9a-f]{64}$')`); err != nil {
		return fmt.Errorf("ledger: extend migration metadata: %w", err)
	}
	if _, err := tx.ExecContext(ctx, migration002SQL); err != nil {
		return fmt.Errorf("ledger: apply migration 002: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`update public.`+metadataTable+` set migration_002_checksum = $1 where singleton`,
		checksum002,
	); err != nil {
		return fmt.Errorf("ledger: record migration 002 checksum: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`alter table public.`+metadataTable+` alter column migration_002_checksum set not null`,
	); err != nil {
		return fmt.Errorf("ledger: pin migration 002 checksum: %w", err)
	}
	return checkSchema(ctx, tx, 2)
}

func addAndApplyMigration003(ctx context.Context, tx *sql.Tx, checksum003 string) error {
	if _, err := tx.ExecContext(ctx, `
		alter table public.`+metadataTable+`
			add column migration_003_checksum text
			check (migration_003_checksum ~ '^[0-9a-f]{64}$')`); err != nil {
		return fmt.Errorf("ledger: extend migration metadata for 003: %w", err)
	}
	if _, err := tx.ExecContext(ctx, migration003SQL); err != nil {
		return fmt.Errorf("ledger: apply migration 003: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`update public.`+metadataTable+` set migration_003_checksum = $1 where singleton`,
		checksum003,
	); err != nil {
		return fmt.Errorf("ledger: record migration 003 checksum: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`alter table public.`+metadataTable+` alter column migration_003_checksum set not null`,
	); err != nil {
		return fmt.Errorf("ledger: pin migration 003 checksum: %w", err)
	}
	return checkSchema(ctx, tx, 3)
}

func addAndApplyMigration004(ctx context.Context, tx *sql.Tx, checksum004 string) error {
	if _, err := tx.ExecContext(ctx, `
		alter table public.`+metadataTable+`
			add column migration_004_checksum text
			check (migration_004_checksum ~ '^[0-9a-f]{64}$')`); err != nil {
		return fmt.Errorf("ledger: extend migration metadata for 004: %w", err)
	}
	if _, err := tx.ExecContext(ctx, migration004SQL); err != nil {
		return fmt.Errorf("ledger: apply migration 004: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`update public.`+metadataTable+` set migration_004_checksum = $1 where singleton`,
		checksum004,
	); err != nil {
		return fmt.Errorf("ledger: record migration 004 checksum: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`alter table public.`+metadataTable+` alter column migration_004_checksum set not null`,
	); err != nil {
		return fmt.Errorf("ledger: pin migration 004 checksum: %w", err)
	}
	return checkSchema(ctx, tx, 4)
}

func addAndApplyMigration005(ctx context.Context, tx *sql.Tx, checksum005 string) error {
	if _, err := tx.ExecContext(ctx, `
		alter table public.`+metadataTable+`
			add column migration_005_checksum text
			check (migration_005_checksum ~ '^[0-9a-f]{64}$')`); err != nil {
		return fmt.Errorf("ledger: extend migration metadata for 005: %w", err)
	}
	if _, err := tx.ExecContext(ctx, migration005SQL); err != nil {
		return fmt.Errorf("ledger: apply migration 005: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`update public.`+metadataTable+` set migration_005_checksum = $1 where singleton`,
		checksum005,
	); err != nil {
		return fmt.Errorf("ledger: record migration 005 checksum: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`alter table public.`+metadataTable+` alter column migration_005_checksum set not null`,
	); err != nil {
		return fmt.Errorf("ledger: pin migration 005 checksum: %w", err)
	}
	return checkSchema(ctx, tx, 5)
}

func addAndApplyMigration006(ctx context.Context, tx *sql.Tx, checksum006 string) error {
	if _, err := tx.ExecContext(ctx, `
		alter table public.`+metadataTable+`
			add column migration_006_checksum text
			check (migration_006_checksum ~ '^[0-9a-f]{64}$')`); err != nil {
		return fmt.Errorf("ledger: extend migration metadata for 006: %w", err)
	}
	if _, err := tx.ExecContext(ctx, migration006SQL); err != nil {
		return fmt.Errorf("ledger: apply migration 006: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`update public.`+metadataTable+` set migration_006_checksum = $1 where singleton`,
		checksum006,
	); err != nil {
		return fmt.Errorf("ledger: record migration 006 checksum: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`alter table public.`+metadataTable+` alter column migration_006_checksum set not null`,
	); err != nil {
		return fmt.Errorf("ledger: pin migration 006 checksum: %w", err)
	}
	return checkSchema(ctx, tx, 6)
}

func addAndApplyMigration007(ctx context.Context, tx *sql.Tx, checksum007 string) error {
	if _, err := tx.ExecContext(ctx, `
		alter table public.`+metadataTable+`
			add column migration_007_checksum text
			check (migration_007_checksum ~ '^[0-9a-f]{64}$')`); err != nil {
		return fmt.Errorf("ledger: extend migration metadata for 007: %w", err)
	}
	if _, err := tx.ExecContext(ctx, migration007SQL); err != nil {
		return fmt.Errorf("ledger: apply migration 007: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`update public.`+metadataTable+` set migration_007_checksum = $1 where singleton`,
		checksum007,
	); err != nil {
		return fmt.Errorf("ledger: record migration 007 checksum: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`alter table public.`+metadataTable+` alter column migration_007_checksum set not null`,
	); err != nil {
		return fmt.Errorf("ledger: pin migration 007 checksum: %w", err)
	}
	return checkSchema(ctx, tx, 7)
}

func runMigration(ctx context.Context, db *sql.DB, environment, checksum001, checksum002, checksum003, checksum004, checksum005, checksum006, checksum007 string) error {
	return runMigrationFor(ctx, db, environment, false, checksum001, checksum002, checksum003, checksum004, checksum005, checksum006, checksum007)
}

func runMigrationFor(ctx context.Context, db *sql.DB, environment string, hosted bool, checksum001, checksum002, checksum003, checksum004, checksum005, checksum006, checksum007 string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("ledger: begin migration transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `select pg_advisory_xact_lock($1)`, migrationLockKey); err != nil {
		return fmt.Errorf("ledger: acquire migration lock: %w", err)
	}

	var exists bool
	err = tx.QueryRowContext(ctx, `
		select exists (
			select 1
			from pg_catalog.pg_class c
			join pg_catalog.pg_namespace n on n.oid = c.relnamespace
			where n.nspname = 'public' and c.relname = '`+metadataTable+`'
		)`).Scan(&exists)
	if err != nil {
		return fmt.Errorf("ledger: check migration metadata: %w", err)
	}
	if exists {
		gotEnvironment, gotChecksum001, gotChecksum002, gotChecksum003, gotChecksum004, gotChecksum005, gotChecksum006, gotChecksum007, version, err := readMetadata(ctx, tx)
		if err != nil {
			return err
		}
		if gotEnvironment != environment {
			return errors.New("ledger: migration metadata environment does not match")
		}
		switch version {
		case 7:
			if gotChecksum001 != checksum001 || gotChecksum002 != checksum002 || gotChecksum003 != checksum003 || gotChecksum004 != checksum004 || gotChecksum005 != checksum005 || gotChecksum006 != checksum006 || gotChecksum007 != checksum007 {
				return errors.New("ledger: migration metadata does not match embedded migrations")
			}
			if err := checkSchema(ctx, tx, 7); err != nil {
				return err
			}
			if err := tx.Commit(); err != nil {
				return fmt.Errorf("ledger: commit migration verification: %w", err)
			}
			return nil
		case 6:
			if gotChecksum001 != checksum001 || gotChecksum002 != checksum002 || gotChecksum003 != checksum003 || gotChecksum004 != checksum004 || gotChecksum005 != checksum005 || gotChecksum006 != checksum006 {
				return errors.New("ledger: migration metadata does not match embedded migrations")
			}
			if err := checkSchema(ctx, tx, 6); err != nil {
				return err
			}
			if err := addAndApplyMigration007(ctx, tx, checksum007); err != nil {
				return err
			}
			if err := tx.Commit(); err != nil {
				return fmt.Errorf("ledger: commit migration 007: %w", err)
			}
			return nil
		case 5:
			if gotChecksum001 != checksum001 || gotChecksum002 != checksum002 || gotChecksum003 != checksum003 || gotChecksum004 != checksum004 || gotChecksum005 != checksum005 {
				return errors.New("ledger: migration metadata does not match embedded migrations")
			}
			if err := checkSchema(ctx, tx, 5); err != nil {
				return err
			}
			if err := addAndApplyMigration006(ctx, tx, checksum006); err != nil {
				return err
			}
			if err := addAndApplyMigration007(ctx, tx, checksum007); err != nil {
				return err
			}
			if err := tx.Commit(); err != nil {
				return fmt.Errorf("ledger: commit migrations 006-007: %w", err)
			}
			return nil
		case 4:
			if gotChecksum001 != checksum001 || gotChecksum002 != checksum002 || gotChecksum003 != checksum003 || gotChecksum004 != checksum004 {
				return errors.New("ledger: migration metadata does not match embedded migrations")
			}
			if err := checkSchema(ctx, tx, 4); err != nil {
				return err
			}
			if err := addAndApplyMigration005(ctx, tx, checksum005); err != nil {
				return err
			}
			if err := addAndApplyMigration006(ctx, tx, checksum006); err != nil {
				return err
			}
			if err := addAndApplyMigration007(ctx, tx, checksum007); err != nil {
				return err
			}
			if err := tx.Commit(); err != nil {
				return fmt.Errorf("ledger: commit migrations 005-007: %w", err)
			}
			return nil
		case 3:
			if gotChecksum001 != checksum001 || gotChecksum002 != checksum002 || gotChecksum003 != checksum003 {
				return errors.New("ledger: migration metadata does not match embedded migrations")
			}
			if err := checkSchema(ctx, tx, 3); err != nil {
				return err
			}
			if err := addAndApplyMigration004(ctx, tx, checksum004); err != nil {
				return err
			}
			if err := addAndApplyMigration005(ctx, tx, checksum005); err != nil {
				return err
			}
			if err := addAndApplyMigration006(ctx, tx, checksum006); err != nil {
				return err
			}
			if err := addAndApplyMigration007(ctx, tx, checksum007); err != nil {
				return err
			}
			if err := tx.Commit(); err != nil {
				return fmt.Errorf("ledger: commit migrations 004-007: %w", err)
			}
			return nil
		case 2:
			if gotChecksum001 != checksum001 || gotChecksum002 != checksum002 {
				return errors.New("ledger: migration metadata does not match embedded migration 001/002")
			}
			if err := checkSchema(ctx, tx, 2); err != nil {
				return err
			}
			if err := addAndApplyMigration003(ctx, tx, checksum003); err != nil {
				return err
			}
			if err := addAndApplyMigration004(ctx, tx, checksum004); err != nil {
				return err
			}
			if err := addAndApplyMigration005(ctx, tx, checksum005); err != nil {
				return err
			}
			if err := addAndApplyMigration006(ctx, tx, checksum006); err != nil {
				return err
			}
			if err := addAndApplyMigration007(ctx, tx, checksum007); err != nil {
				return err
			}
			if err := tx.Commit(); err != nil {
				return fmt.Errorf("ledger: commit migrations 003-007: %w", err)
			}
			return nil
		case 1:
			if gotChecksum001 != checksum001 {
				return errors.New("ledger: migration metadata does not match embedded migration 001")
			}
			if err := checkSchema(ctx, tx, 1); err != nil {
				return err
			}
			if err := addAndApplyMigration002(ctx, tx, checksum002); err != nil {
				return err
			}
			if err := addAndApplyMigration003(ctx, tx, checksum003); err != nil {
				return err
			}
			if err := addAndApplyMigration004(ctx, tx, checksum004); err != nil {
				return err
			}
			if err := addAndApplyMigration005(ctx, tx, checksum005); err != nil {
				return err
			}
			if err := addAndApplyMigration006(ctx, tx, checksum006); err != nil {
				return err
			}
			if err := addAndApplyMigration007(ctx, tx, checksum007); err != nil {
				return err
			}
			if err := tx.Commit(); err != nil {
				return fmt.Errorf("ledger: commit migrations 002-007: %w", err)
			}
			return nil
		default:
			return fmt.Errorf("ledger: unsupported migration metadata version %d", version)
		}
	}

	var empty bool
	err = tx.QueryRowContext(ctx, `
		select
			not exists (
				select 1
				from pg_catalog.pg_class c
				join pg_catalog.pg_namespace n on n.oid = c.relnamespace
				where n.nspname = 'public'
			)
			and not exists (
				select 1
				from pg_catalog.pg_proc p
				join pg_catalog.pg_namespace n on n.oid = p.pronamespace
				where n.nspname = 'public'
			)
			and not exists (
				select 1
				from pg_catalog.pg_type t
				join pg_catalog.pg_namespace n on n.oid = t.typnamespace
				where n.nspname = 'public'
			)`).Scan(&empty)
	if err != nil {
		return fmt.Errorf("ledger: check public schema: %w", err)
	}
	if !empty {
		return errors.New("ledger: public schema is not empty")
	}

	environmentConstraint := `environment ~ '^synthetic-[a-z0-9-]{1,40}$'`
	if hosted {
		environmentConstraint = `environment ~ '^hosted-[a-z0-9-]{1,40}$'`
	}
	if _, err := tx.ExecContext(ctx, `
		create table public.`+metadataTable+` (
			singleton boolean primary key default true check (singleton),
			environment text not null check (`+environmentConstraint+`),
			migration_checksum text not null check (migration_checksum ~ '^[0-9a-f]{64}$')
		)`); err != nil {
		return fmt.Errorf("ledger: create migration metadata: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`insert into public.`+metadataTable+` (environment, migration_checksum) values ($1, $2)`,
		environment, checksum001,
	); err != nil {
		return fmt.Errorf("ledger: record migration metadata: %w", err)
	}
	if _, err := tx.ExecContext(ctx, migration001SQL); err != nil {
		return fmt.Errorf("ledger: apply migration 001: %w", err)
	}
	if hosted {
		if _, err := tx.ExecContext(ctx, `delete from public.operator_grant where account_id = 'fixture-operator'`); err != nil {
			return fmt.Errorf("ledger: remove synthetic fixture grant: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `delete from public.account where id = 'fixture-operator'`); err != nil {
			return fmt.Errorf("ledger: remove synthetic fixture account: %w", err)
		}
	}
	if err := checkSchema(ctx, tx, 1); err != nil {
		return err
	}
	if err := addAndApplyMigration002(ctx, tx, checksum002); err != nil {
		return err
	}
	if err := addAndApplyMigration003(ctx, tx, checksum003); err != nil {
		return err
	}
	if err := addAndApplyMigration004(ctx, tx, checksum004); err != nil {
		return err
	}
	if err := addAndApplyMigration005(ctx, tx, checksum005); err != nil {
		return err
	}
	if err := addAndApplyMigration006(ctx, tx, checksum006); err != nil {
		return err
	}
	if err := addAndApplyMigration007(ctx, tx, checksum007); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("ledger: commit migrations: %w", err)
	}
	return nil
}
