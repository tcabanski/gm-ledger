#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Optional guarded migration 006/007 upgrade probe on a fresh disposable socket DB.
# Usage: LEDGER_CHECK_SCHEMA_UPGRADE=1 LEDGER_SCHEMA_BASELINE_BIN=/abs/path/server \
#        bash integration/check-schema-upgrade.sh
set -Eeuo pipefail
umask 077

if [ "${LEDGER_CHECK_SCHEMA_UPGRADE:-}" != 1 ]; then
    echo "skip: set LEDGER_CHECK_SCHEMA_UPGRADE=1 and LEDGER_SCHEMA_BASELINE_BIN=/abs/path/to/earlier/server"
    exit 0
fi

fatal() {
    echo "integration/check-schema-upgrade.sh: $*" >&2
    exit 1
}

baseline=${LEDGER_SCHEMA_BASELINE_BIN:-}
[ -n "$baseline" ] || fatal "LEDGER_SCHEMA_BASELINE_BIN is required"
[ -f "$baseline" ] && [ -x "$baseline" ] || fatal "LEDGER_SCHEMA_BASELINE_BIN is not executable: $baseline"
case "$baseline" in /*) ;; *) fatal "LEDGER_SCHEMA_BASELINE_BIN must be absolute" ;; esac

script_dir=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
repo=$(CDPATH= cd -- "$script_dir/.." && pwd -P)
cd "$repo"

[ -s "$repo/web/dist/index.html" ] && [ -d "$repo/web/dist/assets" ] ||
    fatal "web/dist is not built; build web client before running script"
command -v go >/dev/null 2>&1 || fatal "go is required"
if [ -n "${PGBIN:-}" ]; then
    [ -d "$PGBIN" ] || fatal "PGBIN is not a directory: $PGBIN"
    PATH="$PGBIN:$PATH"
    export PATH
fi
for cmd in initdb pg_ctl postgres createdb psql; do
    command -v "$cmd" >/dev/null 2>&1 || fatal "$cmd not found; set PGBIN"
done
if [ "$(id -u)" -eq 0 ]; then
    fatal "PostgreSQL initdb cannot run as root"
fi
unset PGSERVICE PGHOST PGPORT PGUSER PGDATABASE PGPASSWORD PGPASSFILE
unset LEDGER_SYNTHETIC_EDITORIAL LEDGER_MODEL_EDITORIAL LEDGER_MANAGED_EDITORIAL
unset LEDGER_EDITORIAL_MODEL_ENDPOINT LEDGER_EDITORIAL_CREDENTIAL_ENV

tmp_base=${TMPDIR:-/tmp}
case "$tmp_base" in
    /*) ;;
    *) tmp_base="$PWD/$tmp_base" ;;
esac
[ -d "$tmp_base" ] || fatal "TMPDIR does not exist: $tmp_base"
tmp_base=$(CDPATH= cd -- "$tmp_base" && pwd -P)
scratch=$(mktemp -d "$tmp_base/gm-ledger-schema.XXXXXX")
scratch=$(CDPATH= cd -- "$scratch" && pwd -P)
pg_started=0

cleanup() {
    local rc=$?
    trap - EXIT INT TERM
    set +e
    if [ "$pg_started" -eq 1 ] && [ -n "$scratch" ]; then
        pg_ctl -D "$scratch/pgdata" -m fast -w -t 10 stop >/dev/null 2>&1 ||
            pg_ctl -D "$scratch/pgdata" -m immediate -w -t 10 stop >/dev/null 2>&1
    fi
    if [ -n "$scratch" ] && [ -d "$scratch" ]; then
        case "$scratch" in
            "$tmp_base"/gm-ledger-schema.*)
                chmod -R u+rwX -- "$scratch" 2>/dev/null || true
                rm -rf -- "$scratch"
                ;;
        esac
    fi
    exit "$rc"
}
trap cleanup EXIT INT TERM

chmod 0700 "$scratch"
mkdir -p "$scratch/bin" "$scratch/logs" "$scratch/pgsock"
chmod 0700 "$scratch/pgsock"
server_bin="$scratch/bin/server"
go build -buildvcs=false -o "$server_bin" ./cmd/server

db_name=gm_ledger_test
db_user=ledger_test
env_name=synthetic-schema-upgrade
pgdata="$scratch/pgdata"
pgsock="$scratch/pgsock"
initdb_args=(-D "$pgdata" -U "$db_user" --locale=C --encoding=UTF8 --auth-local=trust --auth-host=reject)
if [ -n "${PG_SHARE:-}" ]; then
    [ -d "$PG_SHARE" ] || fatal "PG_SHARE is not a directory: $PG_SHARE"
    initdb_args+=(-L "$PG_SHARE")
fi
initdb "${initdb_args[@]}" >"$scratch/logs/initdb.log" 2>&1 || {
    cat "$scratch/logs/initdb.log" >&2
    fatal "initdb failed"
}
cat >>"$pgdata/postgresql.conf" <<EOF

# gm-ledger disposable synthetic schema check database (socket only)
listen_addresses = ''
port = 5432
unix_socket_directories = '$pgsock'
unix_socket_permissions = 0700
ssl = off
EOF
pg_started=1
if ! pg_ctl -D "$pgdata" -l "$scratch/logs/postgres.log" -w -t 30 start >"$scratch/logs/pg-ctl-start.log" 2>&1; then
    cat "$scratch/logs/pg-ctl-start.log" >&2 || true
    [ -f "$scratch/logs/postgres.log" ] && cat "$scratch/logs/postgres.log" >&2 || true
    fatal "PostgreSQL failed to start"
fi
[ -S "$pgsock/.s.PGSQL.5432" ] || fatal "PostgreSQL socket was not created at $pgsock/.s.PGSQL.5432"
createdb --no-password -h "$pgsock" -p 5432 -U "$db_user" "$db_name"

psql_value() {
    psql -X -q -A -t -v ON_ERROR_STOP=1 -h "$pgsock" -p 5432 -U "$db_user" -d "$db_name" -c "$1"
}

identity=$(psql_value "select current_database() || '|' || current_user || '|' || coalesce(inet_server_addr()::text, 'unix')")
[ "$identity" = "$db_name|$db_user|unix" ] ||
    fatal "PostgreSQL identity mismatch: got '$identity'"
echo "ok: fresh disposable PostgreSQL $identity (socket-only)"

export LEDGER_SANDBOX="$scratch"
export LEDGER_ENV="$env_name"
export LEDGER_DB_USER="$db_user"
export LEDGER_WORKER_TOKEN_HASH=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
marker="$scratch/.gm-ledger-synthetic"
printf '%s\n' "$env_name" >"$marker"
chmod 0600 "$marker"

"$baseline" migrate || fatal "baseline binary migrate failed on fresh database"
echo "ok: earlier baseline binary migrated fresh database"

row_id=synthetic-schema-upgrade-row
psql_value "insert into account (id, name) values ('$row_id', 'Synthetic Schema Upgrade Row')" >/dev/null
row_before=$(psql_value "select row_to_json(a)::text from (select id, name from account where id = '$row_id') a")
[ -n "$row_before" ] || fatal "synthetic row was not inserted"
echo "ok: inserted explicit synthetic row $row_before"

"$server_bin" migrate
"$server_bin" migrate
row_after=$(psql_value "select row_to_json(a)::text from (select id, name from account where id = '$row_id') a")
[ "$row_after" = "$row_before" ] || fatal "synthetic row changed across migrations: '$row_before' -> '$row_after'"
checksum006=$(psql_value "select migration_006_checksum from gm_ledger_meta where singleton")
[[ "$checksum006" =~ ^[0-9a-f]{64}$ ]] || fatal "migration 006 checksum missing after migrate"
checksum007=$(psql_value "select migration_007_checksum from gm_ledger_meta where singleton")
[[ "$checksum007" =~ ^[0-9a-f]{64}$ ]] || fatal "migration 007 checksum missing after migrate"
echo "ok: current migrate applied 006 and 007 twice; synthetic row unchanged and 006/007 checksums recorded"

if "$baseline" register-worker >"$scratch/logs/baseline-refuse.log" 2>&1; then
    fatal "earlier baseline binary accepted migration 006 schema"
fi
if ! grep -Eq 'migration metadata|unknown metadata schema|old schema' "$scratch/logs/baseline-refuse.log"; then
    cat "$scratch/logs/baseline-refuse.log" >&2
    fatal "earlier baseline binary failed for an unexpected reason"
fi
row_refused=$(psql_value "select row_to_json(a)::text from (select id, name from account where id = '$row_id') a")
[ "$row_refused" = "$row_before" ] || fatal "baseline refusal changed synthetic row"
echo "ok: earlier baseline binary refused migration 006 schema; synthetic row unchanged"
