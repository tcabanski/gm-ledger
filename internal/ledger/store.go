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

const (
	databaseName     = "gm_ledger_test"
	markerName       = ".gm-ledger-synthetic"
	metadataTable    = "gm_ledger_meta"
	migrationLockKey = int64(0x676d5f6c65646772)
	connectTimeout   = 5 * time.Second
	operationTimeout = 10 * time.Second
	pgPort           = uint16(5432)
	pgSocketName     = ".s.PGSQL.5432"
)

var (
	environmentPattern = regexp.MustCompile(`^synthetic-[a-z0-9-]{1,40}$`)
	rolePattern        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)
)

// Store is the synthetic PostgreSQL ledger store.
type Store struct {
	DB          *sql.DB
	Environment string
}

// Open validates the synthetic scratch root and opens the fixed PostgreSQL
// test database. With migrate true it bootstraps or verifies migration 001;
// with migrate false it only verifies existing migration metadata.
func Open(ctx context.Context, root, environment, role string, migrate bool) (*Store, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !environmentPattern.MatchString(environment) {
		return nil, errors.New("ledger: invalid synthetic environment")
	}
	if !rolePattern.MatchString(role) {
		return nil, errors.New("ledger: invalid database role")
	}

	root, err := validateRoot(root, environment)
	if err != nil {
		return nil, err
	}
	socketPath, err := validateSocketDir(root)
	if err != nil {
		return nil, err
	}

	cfg, err := buildPGXConfig(socketPath, role)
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

	if err := verifyIdentity(ctx, db, role); err != nil {
		_ = db.Close()
		return nil, err
	}

	checksum := migrationChecksum()
	if migrate {
		if err := runMigration(ctx, db, environment, checksum); err != nil {
			_ = db.Close()
			return nil, err
		}
	} else if err := checkMetadata(ctx, db, environment, checksum); err != nil {
		_ = db.Close()
		return nil, err
	}

	return &Store{DB: db, Environment: environment}, nil
}

func validateRoot(root, environment string) (string, error) {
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

	markerPath := filepath.Join(root, markerName)
	markerInfo, err := os.Lstat(markerPath)
	if err != nil {
		return "", fmt.Errorf("ledger: inspect synthetic marker: %w", err)
	}
	if markerInfo.Mode()&os.ModeSymlink != 0 || !markerInfo.Mode().IsRegular() {
		return "", errors.New("ledger: synthetic marker must be a regular file")
	}
	marker, err := os.ReadFile(markerPath)
	if err != nil {
		return "", fmt.Errorf("ledger: read synthetic marker: %w", err)
	}
	if strings.TrimRight(string(marker), "\r\n") != environment {
		return "", errors.New("ledger: synthetic marker does not match environment")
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

func buildPGXConfig(socket, role string) (*pgx.ConnConfig, error) {
	if os.Getenv("PGSERVICE") != "" {
		return nil, errors.New("ledger: PGSERVICE is not allowed")
	}
	socketDir := filepath.Dir(socket)
	u := &url.URL{
		Scheme: "postgres",
		Host:   "localhost",
		User:   url.User(role),
		Path:   "/" + databaseName,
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
	cfg.Database = databaseName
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

func migrationChecksum() string {
	sum := sha256.Sum256([]byte(migration001SQL))
	return hex.EncodeToString(sum[:])
}

func verifyIdentity(ctx context.Context, db *sql.DB, role string) error {
	var database, currentUser string
	var socketOnly bool
	err := db.QueryRowContext(ctx,
		`select cast(current_database() as text), cast(current_user as text), inet_server_addr() is null`,
	).Scan(&database, &currentUser, &socketOnly)
	if err != nil {
		return fmt.Errorf("ledger: verify PostgreSQL connection: %w", err)
	}
	if database != databaseName || currentUser != role || !socketOnly {
		return errors.New("ledger: PostgreSQL connection identity does not match synthetic test database")
	}
	return nil
}

type rowQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func checkMetadata(ctx context.Context, q rowQuerier, environment, checksum string) error {
	var gotEnvironment, gotChecksum string
	err := q.QueryRowContext(ctx,
		`select environment, migration_checksum from public.`+metadataTable+` where singleton`,
	).Scan(&gotEnvironment, &gotChecksum)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("ledger: migration metadata is missing")
	}
	if err != nil {
		return fmt.Errorf("ledger: read migration metadata: %w", err)
	}
	if gotEnvironment != environment || gotChecksum != checksum {
		return errors.New("ledger: migration metadata does not match embedded migration")
	}
	return nil
}

func runMigration(ctx context.Context, db *sql.DB, environment, checksum string) error {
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
		if err := checkMetadata(ctx, tx, environment, checksum); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("ledger: commit migration verification: %w", err)
		}
		return nil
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

	if _, err := tx.ExecContext(ctx, `
		create table public.`+metadataTable+` (
			singleton boolean primary key default true check (singleton),
			environment text not null check (environment ~ '^synthetic-[a-z0-9-]{1,40}$'),
			migration_checksum text not null check (migration_checksum ~ '^[0-9a-f]{64}$')
		)`); err != nil {
		return fmt.Errorf("ledger: create migration metadata: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`insert into public.`+metadataTable+` (environment, migration_checksum) values ($1, $2)`,
		environment, checksum,
	); err != nil {
		return fmt.Errorf("ledger: record migration metadata: %w", err)
	}
	if _, err := tx.ExecContext(ctx, migration001SQL); err != nil {
		return fmt.Errorf("ledger: apply migration 001: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("ledger: commit migration 001: %w", err)
	}
	return nil
}
