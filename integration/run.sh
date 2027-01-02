#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-3.0-or-later
# Disposable review demo and acceptance runner for GM Ledger.
# Usage: bash integration/run.sh demo [loopback-port]
#        bash integration/run.sh check
#        LEDGER_CHECK_MULTIPART=1 bash integration/run.sh check
#        bash integration/run.sh db-check
#        LEDGER_SCHEMA_BASELINE_BIN=/abs/path/server bash integration/run.sh db-check
set -Eeuo pipefail
umask 077

usage() {
    echo "usage: bash integration/run.sh demo [port] | check | db-check" >&2
    exit 2
}

case "${1:-}" in
    demo)
        [ "$#" -le 2 ] || usage
        mode=demo
        server_port=${2:-18721}
        ;;
    check)
        [ "$#" -eq 1 ] || usage
        mode=check
        server_port=18721
        ;;
    db-check)
        [ "$#" -eq 1 ] || usage
        mode=db-check
        server_port=18721
        ;;
    *)
        usage
        ;;
esac

if ! [[ "$server_port" =~ ^[1-9][0-9]{0,4}$ ]] || [ "$server_port" -gt 65534 ]; then
    echo "integration/run.sh: demo port must be an integer from 1 to 65534" >&2
    exit 2
fi
provider_port=$((server_port + 1))

scratch=""
scratch_owned=0
tmp_base=""
pg_clusters=()
provider_pid=""
server_pid=""
worker_pid=""
check_pid=""

fatal() {
    echo "integration/run.sh: $*" >&2
    exit 1
}

if [ "${LEDGER_CHECK_M2:-}" = 1 ] && [ "${LEDGER_CHECK_M3:-}" = 1 ]; then
    fatal "LEDGER_CHECK_M2 and LEDGER_CHECK_M3 cannot be combined"
fi
if [ "${LEDGER_CHECK_MODEL:-}" = 1 ] && { [ "${LEDGER_CHECK_M2:-}" = 1 ] || [ "${LEDGER_CHECK_M3:-}" = 1 ]; }; then
    fatal "LEDGER_CHECK_MODEL cannot be combined with LEDGER_CHECK_M2 or LEDGER_CHECK_M3"
fi
if [ "${LEDGER_CHECK_MANAGED:-}" = 1 ] && { [ "${LEDGER_CHECK_M2:-}" = 1 ] || [ "${LEDGER_CHECK_M3:-}" = 1 ] || [ "${LEDGER_CHECK_MODEL:-}" = 1 ]; }; then
    fatal "LEDGER_CHECK_MANAGED cannot be combined with LEDGER_CHECK_M2, LEDGER_CHECK_M3, or LEDGER_CHECK_MODEL"
fi
if [ "${LEDGER_CHECK_MULTIPART:-}" = 1 ] && { [ "${LEDGER_CHECK_M2:-}" = 1 ] || [ "${LEDGER_CHECK_M3:-}" = 1 ] || [ "${LEDGER_CHECK_MODEL:-}" = 1 ]; }; then
    fatal "LEDGER_CHECK_MULTIPART cannot be combined with LEDGER_CHECK_M2, LEDGER_CHECK_M3, or LEDGER_CHECK_MODEL"
fi
if [ "$mode" = demo ] && [ "${LEDGER_CHECK_M3:-}" = 1 ]; then
    fatal "LEDGER_CHECK_M3 is only supported in check mode"
fi
if [ "$mode" = demo ] && [ "${LEDGER_CHECK_MODEL:-}" = 1 ]; then
    fatal "LEDGER_CHECK_MODEL is only supported in check mode"
fi
if [ "$mode" = demo ] && [ "${LEDGER_CHECK_MANAGED:-}" = 1 ]; then
    fatal "LEDGER_CHECK_MANAGED is only supported in check mode"
fi
if [ "$mode" = demo ] && [ "${LEDGER_CHECK_MULTIPART:-}" = 1 ]; then
    fatal "LEDGER_CHECK_MULTIPART is only supported in check mode"
fi
if [ "$mode" = db-check ] && { [ "${LEDGER_CHECK_M2:-}" = 1 ] || [ "${LEDGER_CHECK_M3:-}" = 1 ] || [ "${LEDGER_CHECK_MODEL:-}" = 1 ] || [ "${LEDGER_CHECK_MANAGED:-}" = 1 ] || [ "${LEDGER_CHECK_MULTIPART:-}" = 1 ]; }; then
    fatal "LEDGER_CHECK_* options are only supported in check mode"
fi

pid_running() {
    local pid=$1 state
    kill -0 "$pid" 2>/dev/null || return 1
    if [ -r "/proc/$pid/stat" ]; then
        read -r _ _ state _ <"/proc/$pid/stat" || return 1
        [ "$state" != "Z" ] || return 1
    fi
    return 0
}

stop_pid() {
    local pid=$1 i
    [ -n "$pid" ] || return 0
    if pid_running "$pid"; then
        kill -TERM "$pid" 2>/dev/null || true
        for ((i = 0; i < 50; i++)); do
            pid_running "$pid" || break
            sleep 0.1
        done
        if pid_running "$pid"; then
            kill -KILL "$pid" 2>/dev/null || true
        fi
    fi
    wait "$pid" 2>/dev/null || true
    return 0
}

cleanup() {
    local rc=$?
    trap - EXIT INT TERM
    set +e
    stop_pid "$worker_pid"
    worker_pid=""
    stop_pid "$server_pid"
    server_pid=""
    stop_pid "$check_pid"
    check_pid=""
    stop_pid "$provider_pid"
    provider_pid=""
    if [ "${#pg_clusters[@]}" -gt 0 ]; then
        local dir
        for dir in "${pg_clusters[@]}"; do
            pg_ctl -D "$dir" -m fast -w -t 10 stop >/dev/null 2>&1 ||
                pg_ctl -D "$dir" -m immediate -w -t 10 stop >/dev/null 2>&1
        done
        pg_clusters=()
    fi
    if [ "$scratch_owned" -eq 1 ] && [ -n "$scratch" ] && [ -n "$tmp_base" ]; then
        case "$scratch" in
            "$tmp_base"/gm-ledger.*)
                chmod -R u+rwX -- "$scratch" 2>/dev/null || true
                rm -rf -- "$scratch"
                ;;
        esac
    fi
    exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

run_logged() {
    local name=$1
    shift
    local log="$scratch/logs/${name}.log"
    local rc=0
    "$@" >"$log" 2>&1 || rc=$?
    if [ "$rc" -ne 0 ]; then
        cat "$log" >&2 || true
        fatal "$name failed (exit $rc)"
    fi
    echo "ok: $name"
}

expect_failure() {
    local name=$1 needle=$2
    shift 2
    local log="$scratch/logs/${name}.log"
    local rc=0
    "$@" >"$log" 2>&1 || rc=$?
    if [ "$rc" -eq 0 ]; then
        fatal "$name unexpectedly succeeded"
    fi
    if ! grep -q -- "$needle" "$log"; then
        cat "$log" >&2 || true
        fatal "$name failed without expected message: $needle"
    fi
    echo "ok: $name refused ($needle)"
}

wait_http() {
    local url=$1 name=$2 pid=$3 log=$4 i
    for ((i = 0; i < 150; i++)); do
        if pid_running "$pid" &&
            python3 -c 'import sys, urllib.request; urllib.request.urlopen(sys.argv[1], timeout=0.5).read(1)' "$url" >/dev/null 2>&1; then
            return 0
        fi
        if ! pid_running "$pid"; then
            [ -f "$log" ] && cat "$log" >&2 || true
            fatal "$name exited before becoming ready"
        fi
        sleep 0.1
    done
    [ -f "$log" ] && cat "$log" >&2 || true
    fatal "$name did not become ready at $url"
}

sha256_hex() {
    python3 -c 'import hashlib, sys; print(hashlib.sha256(sys.stdin.buffer.read()).hexdigest())'
}

init_socket_pg() {
    local root=$1 log_prefix=$2 target_db=${3:-$db_name}
    local data="$root/pgdata" sock="$root/pgsock"
    mkdir -p "$root" "$sock"
    chmod 0700 "$root" "$sock"
    local initdb_args=(-D "$data" -U "$db_user" --locale=C --encoding=UTF8 --auth-local=trust --auth-host=reject)
    if [ -n "${PG_SHARE:-}" ]; then
        initdb_args+=(-L "$PG_SHARE")
    fi
    run_logged "${log_prefix}initdb" initdb "${initdb_args[@]}"
    local escaped_sock=${sock//\'/\'\'}
    cat >>"$data/postgresql.conf" <<EOF

# gm-ledger disposable synthetic test database (socket only)
listen_addresses = ''
port = 5432
unix_socket_directories = '$escaped_sock'
unix_socket_permissions = 0700
ssl = off
EOF
    pg_clusters+=("$data")
    if ! pg_ctl -D "$data" -l "$scratch/logs/${log_prefix}postgres.log" -w -t 30 start >"$scratch/logs/${log_prefix}pg-ctl-start.log" 2>&1; then
        cat "$scratch/logs/${log_prefix}pg-ctl-start.log" >&2 || true
        [ -f "$scratch/logs/${log_prefix}postgres.log" ] && cat "$scratch/logs/${log_prefix}postgres.log" >&2 || true
        fatal "PostgreSQL failed to start"
    fi
    [ -S "$sock/.s.PGSQL.5432" ] || fatal "PostgreSQL socket was not created at $sock/.s.PGSQL.5432"
    run_logged "${log_prefix}createdb" createdb --no-password -h "$sock" -p 5432 -U "$db_user" "$target_db"
    local identity expected_identity
    if ! identity=$(psql -X -q -A -t -v ON_ERROR_STOP=1 -h "$sock" -p 5432 -U "$db_user" -d "$target_db" \
        -c "select current_database() || '|' || current_user || '|' || coalesce(inet_server_addr()::text, 'unix')" \
        2>"$scratch/logs/${log_prefix}identity.log"); then
        cat "$scratch/logs/${log_prefix}identity.log" >&2 || true
        fatal "could not verify PostgreSQL identity"
    fi
    expected_identity="$target_db|$db_user|unix"
    [ "$identity" = "$expected_identity" ] ||
        fatal "PostgreSQL identity mismatch: got '$identity', expected '$expected_identity'"
    echo "ok: PostgreSQL identity $identity (socket-only)"
}

run_db_check() {
    local dir=$1 environment=$2 opt_in=$3 test_name=$4 package=${5:-./internal/ledger}
    local sandbox="$scratch/$dir"
    init_socket_pg "$sandbox" "$dir-"
    printf '%s\n' "$environment" >"$sandbox/.gm-ledger-synthetic"
    chmod 0600 "$sandbox/.gm-ledger-synthetic"
    local log="$scratch/logs/${dir}-test.log" rc=0
    (
        unset LEDGER_NOTIFY_TEST LEDGER_EDITORIAL_SCAN_TEST LEDGER_M4_NEXT_TEST LEDGER_M4_REHEARSAL_TEST LEDGER_IMPORT_REHEARSAL_TEST LEDGER_IMPORT_BACKUP_TEST
        export LEDGER_SANDBOX="$sandbox" LEDGER_ENV="$environment" LEDGER_DB_USER="$db_user"
        export "$opt_in=1"
        go test "$package" -run "^${test_name}$" -count=1 -v
    ) >"$log" 2>&1 || rc=$?
    if [ "$rc" -ne 0 ]; then
        cat "$log" >&2 || true
        fatal "$test_name failed (exit $rc)"
    fi
    if grep -Eq -- "^--- SKIP: ${test_name}([[:space:]]|$)" "$log"; then
        cat "$log" >&2 || true
        fatal "$test_name was skipped"
    fi
    if ! grep -Eq -- "^--- PASS: ${test_name}([[:space:]]|$)" "$log"; then
        cat "$log" >&2 || true
        fatal "$test_name did not run and pass"
    fi
    echo "ok: $test_name"
}

run_hosted_check() {
    local dir=$1 environment=$2 test_name=$3 package=${4:-./internal/ledger}
    local sandbox="$scratch/$dir"
    init_socket_pg "$sandbox" "$dir-" gm_ledger
    printf '%s\n' "$environment" >"$sandbox/.gm-ledger-hosted"
    chmod 0600 "$sandbox/.gm-ledger-hosted"
    local log="$scratch/logs/${dir}-test.log" rc=0
    (
        unset LEDGER_NOTIFY_TEST LEDGER_EDITORIAL_SCAN_TEST LEDGER_M4_NEXT_TEST LEDGER_M4_REHEARSAL_TEST LEDGER_IMPORT_REHEARSAL_TEST LEDGER_IMPORT_BACKUP_TEST LEDGER_HOSTED_TEST
        export LEDGER_SANDBOX="$sandbox" LEDGER_ENV="$environment" LEDGER_DB_USER="$db_user"
        export LEDGER_HOSTED_TEST=1
        go test "$package" -run "^${test_name}$" -count=1 -v
    ) >"$log" 2>&1 || rc=$?
    if [ "$rc" -ne 0 ]; then
        cat "$log" >&2 || true
        fatal "$test_name failed (exit $rc)"
    fi
    if grep -Eq -- "^--- SKIP: ${test_name}([[:space:]]|$)" "$log"; then
        cat "$log" >&2 || true
        fatal "$test_name was skipped"
    fi
    if ! grep -Eq -- "^--- PASS: ${test_name}([[:space:]]|$)" "$log"; then
        cat "$log" >&2 || true
        fatal "$test_name did not run and pass"
    fi
    echo "ok: $test_name"
}

script_dir=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
repo=$(CDPATH= cd -- "$script_dir/.." && pwd -P)
cd "$repo"
db_name=gm_ledger_test
db_user=ledger_test

if [ "$mode" != db-check ]; then
    [ -s "$repo/web/dist/index.html" ] && [ -d "$repo/web/dist/assets" ] ||
        fatal "web/dist is not built; build the web client before running this script"
fi

command -v go >/dev/null 2>&1 || fatal "go is required"
if [ "$mode" != db-check ]; then
    command -v python3 >/dev/null 2>&1 || fatal "python3 is required for the loopback provider"
fi

if [ -n "${PGBIN:-}" ]; then
    [ -d "$PGBIN" ] || fatal "PGBIN is not a directory: $PGBIN"
    PATH="$PGBIN:$PATH"
    export PATH
fi
for cmd in initdb pg_ctl postgres createdb psql; do
    command -v "$cmd" >/dev/null 2>&1 || fatal "$cmd not found; set PGBIN"
done
if [ "$mode" = db-check ]; then
    for cmd in pg_dump pg_restore; do
        command -v "$cmd" >/dev/null 2>&1 || fatal "$cmd not found; set PGBIN"
    done
fi

if [ -n "${PG_SHARE:-}" ]; then
    [ -d "$PG_SHARE" ] || fatal "PG_SHARE is not a directory: $PG_SHARE"
fi

if [ "$mode" != db-check ] && [ -n "${CHROME_BIN:-}" ]; then
    [ -x "$CHROME_BIN" ] || fatal "CHROME_BIN is not executable: $CHROME_BIN"
    export CHROME_BIN
fi

if [ "$mode" = check ]; then
    command -v node >/dev/null 2>&1 || fatal "node is required for check mode"
    check_script=integration/check.mjs
    if [ "${LEDGER_CHECK_M2:-}" = 1 ]; then
        check_script=integration/check-m2.mjs
    elif [ "${LEDGER_CHECK_MODEL:-}" = 1 ] || [ "${LEDGER_CHECK_MANAGED:-}" = 1 ] || [ "${LEDGER_CHECK_MULTIPART:-}" = 1 ]; then
        check_script=integration/check-model.mjs
    fi
    [ -f "$repo/$check_script" ] || fatal "$check_script is missing"
fi

if [ "$(id -u)" -eq 0 ]; then
    fatal "PostgreSQL initdb cannot run as root"
fi

unset PGSERVICE PGHOST PGPORT PGUSER PGDATABASE PGPASSWORD PGPASSFILE PGHOSTADDR PGOPTIONS
unset http_proxy https_proxy HTTP_PROXY HTTPS_PROXY ALL_PROXY all_proxy
unset LEDGER_SYNTHETIC_EDITORIAL
unset LEDGER_MODEL_EDITORIAL
unset LEDGER_MANAGED_EDITORIAL
unset LEDGER_EDITORIAL_MODEL_ENDPOINT LEDGER_EDITORIAL_CREDENTIAL_ENV
if [ "$mode" = demo ] || [ "$mode" = db-check ]; then
    unset LEDGER_CHECK_M2 LEDGER_CHECK_M3 LEDGER_CHECK_MODEL LEDGER_CHECK_MANAGED LEDGER_CHECK_MULTIPART
fi
if [ "${LEDGER_CHECK_M3:-}" = 1 ]; then
    export LEDGER_CHECK_M3=1
    export LEDGER_SYNTHETIC_EDITORIAL=1
fi
if [ "${LEDGER_CHECK_MODEL:-}" = 1 ]; then
    export LEDGER_CHECK_MODEL=1
    export LEDGER_MODEL_EDITORIAL=1
fi
if [ "${LEDGER_CHECK_MANAGED:-}" = 1 ] || [ "${LEDGER_CHECK_MULTIPART:-}" = 1 ]; then
    export LEDGER_CHECK_MANAGED=1
    export LEDGER_MODEL_EDITORIAL=1
    export LEDGER_MANAGED_EDITORIAL=1
fi
if [ "${LEDGER_CHECK_MULTIPART:-}" = 1 ]; then
    export LEDGER_CHECK_MULTIPART=1
fi

tmp_base=${TMPDIR:-/tmp}
case "$tmp_base" in
    /*) ;;
    *) tmp_base="$PWD/$tmp_base" ;;
esac
[ -d "$tmp_base" ] || fatal "TMPDIR does not exist: $tmp_base"
tmp_base=$(CDPATH= cd -- "$tmp_base" && pwd -P)
scratch=$(mktemp -d "$tmp_base/gm-ledger.XXXXXX")
scratch_owned=1
chmod 0700 "$scratch"
mkdir -p "$scratch/logs"
if [ "$mode" = db-check ]; then
    unset LEDGER_NOTIFY_TEST LEDGER_EDITORIAL_SCAN_TEST LEDGER_M4_NEXT_TEST LEDGER_M4_REHEARSAL_TEST LEDGER_IMPORT_REHEARSAL_TEST LEDGER_IMPORT_BACKUP_TEST
    run_db_check s synthetic-editorial-scan-test LEDGER_EDITORIAL_SCAN_TEST TestManagedEditorialScanScheduleIntegration
    run_db_check n synthetic-notify-test LEDGER_NOTIFY_TEST TestSchedulerNotifyIntegration
    run_db_check m synthetic-m4-next-test LEDGER_M4_NEXT_TEST TestM4NextContentIntegration
    run_db_check r synthetic-m4-rehearsal-test LEDGER_M4_REHEARSAL_TEST TestM4ReleaseOperatorRehearsalIntegration ./cmd/server
    run_db_check i synthetic-importer LEDGER_IMPORT_REHEARSAL_TEST TestApplyRehearsalIntegration ./cmd/scheduler-import
    run_db_check f synthetic-m5-calendar-test LEDGER_IMPORT_BACKUP_TEST TestApplyBackupFutureCalendarIntegration ./cmd/scheduler-import
    run_hosted_check h hosted-store-test TestHostedStoreIntegration
    run_hosted_check hr hosted-readiness-test TestHostedSchedulerReadinessIntegration

    m4_sock="$scratch/m/pgsock"
    dump="$scratch/m4-next.dump"
    if ! pg_dump --no-password -h "$m4_sock" -p 5432 -U "$db_user" -d "$db_name" -Fc -f "$dump" \
        >"$scratch/logs/m4-pg-dump.log" 2>&1; then
        cat "$scratch/logs/m4-pg-dump.log" >&2 || true
        fatal "pg_dump failed"
    fi
    echo "ok: pg_dump produced disposable M4 database dump"

    restore_root="$scratch/restore"
    init_socket_pg "$restore_root" "restore-"
    restore_sock="$restore_root/pgsock"
    if ! pg_restore --no-password --exit-on-error -h "$restore_sock" -p 5432 -U "$db_user" -d "$db_name" "$dump" \
        >"$scratch/logs/m4-pg-restore.log" 2>&1; then
        cat "$scratch/logs/m4-pg-restore.log" >&2 || true
        fatal "pg_restore into fresh target failed"
    fi
    echo "ok: pg_restore loaded dump into fresh socket-only target"

    exact_query="select c.campaign_id, c.number, coalesce(c.title, ''), coalesce(c.teaser, ''), c.title_manual, c.teaser_manual, camp.revision
from content c
join campaign camp on camp.id = c.campaign_id
where c.campaign_id like 'synthetic-m4-next-%'
order by c.campaign_id, c.number"
    original_before=$(psql -X -q -A -t -v ON_ERROR_STOP=1 -h "$m4_sock" -p 5432 -U "$db_user" -d "$db_name" -c "$exact_query") ||
        fatal "exact query failed on original database"
    [ -n "$original_before" ] || fatal "exact query returned no rows from original database"
    restored=$(psql -X -q -A -t -v ON_ERROR_STOP=1 -h "$restore_sock" -p 5432 -U "$db_user" -d "$db_name" -c "$exact_query") ||
        fatal "exact query failed on restored target database"
    [ "$restored" = "$original_before" ] ||
        fatal "restored target exact query mismatch"
    original_after=$(psql -X -q -A -t -v ON_ERROR_STOP=1 -h "$m4_sock" -p 5432 -U "$db_user" -d "$db_name" -c "$exact_query") ||
        fatal "exact query failed on original database after restore proof"
    [ "$original_after" = "$original_before" ] ||
        fatal "restore proof modified original database query result"
    echo "ok: restored target matches original exact query; original unchanged"

    import_sock="$scratch/i/pgsock"
    import_query='select jsonb_build_array(
        (select coalesce(jsonb_agg(to_jsonb(t) order by t.id), jsonb_build_array())
            from (select id, owner_id, name, revision, worker_id, folder_id, gm_id, status, system, short_name, description, start_number, status_at, settings from public.campaign) t),
        (select coalesce(jsonb_agg(to_jsonb(t) order by t.campaign_id, t.id), jsonb_build_array())
            from (select campaign_id, id, character, discord_id, discord_name, real_name, is_gm, companions, retired_at from public.cast_member) t),
        (select coalesce(jsonb_agg(to_jsonb(t) order by t.campaign_id, t.effective_date), jsonb_build_array())
            from (select campaign_id, effective_date, first_date, local_time, timezone, honors_dst, duration_minutes, pattern, monthly_ordinal from public.recurrence_rule) t),
        (select coalesce(jsonb_agg(to_jsonb(t) order by t.campaign_id, t.start_at, t.date, t.id), jsonb_build_array())
            from (select campaign_id, id, number, date, start_at, duration_minutes, time_override, duration_override_minutes, timezone, skipped, cancelled, extra, session_zero, m1_manual from public.slot) t),
        (select coalesce(jsonb_agg(to_jsonb(t) order by t.campaign_id, t.number), jsonb_build_array())
            from (select campaign_id, number, title, teaser, title_manual, teaser_manual from public.content) t),
        (select coalesce(jsonb_agg(to_jsonb(t) order by t.campaign_id, t.slot_id, t.cast_member_id), jsonb_build_array())
            from (select campaign_id, slot_id, cast_member_id, status, shared_reason, private_reason, reason_author_id, reason_shared, notes, updated_by, updated_at from public.attendance) t),
        (select coalesce(jsonb_agg(to_jsonb(t) order by t.singleton), jsonb_build_array())
            from (select singleton, environment, source_schema_version, source_version, source_pin, converter_version, canonical_digest, target_fingerprint, exclusions_fingerprint, created_at from ledger_import.import_manifest) t),
        (select coalesce(jsonb_agg(to_jsonb(t) order by t.id), jsonb_build_array()) from (select * from public.account) t),
        (select coalesce(jsonb_agg(to_jsonb(t) order by t.account_id), jsonb_build_array()) from (select * from public.operator_grant) t),
        (select coalesce(jsonb_agg(to_jsonb(t) order by t.singleton), jsonb_build_array()) from (select * from public.gm_ledger_meta) t)
    )::text'
    import_original_before=$(PGTZ=UTC psql -X -q -A -t -v ON_ERROR_STOP=1 -h "$import_sock" -p 5432 -U "$db_user" -d "$db_name" -c "$import_query") ||
        fatal "import exact query failed on original database"
    [ -n "$import_original_before" ] || fatal "import exact query returned no rows from original database"
    import_dump="$scratch/import.dump"
    if ! pg_dump --no-password -h "$import_sock" -p 5432 -U "$db_user" -d "$db_name" -Fc -f "$import_dump" \
        >"$scratch/logs/import-pg-dump.log" 2>&1; then
        cat "$scratch/logs/import-pg-dump.log" >&2 || true
        fatal "import pg_dump failed"
    fi
    echo "ok: pg_dump produced disposable scheduler import database dump"

    import_restore_root="$scratch/import-restore"
    init_socket_pg "$import_restore_root" "import-restore-"
    import_restore_sock="$import_restore_root/pgsock"
    if ! pg_restore --no-password --exit-on-error -h "$import_restore_sock" -p 5432 -U "$db_user" -d "$db_name" "$import_dump" \
        >"$scratch/logs/import-pg-restore.log" 2>&1; then
        cat "$scratch/logs/import-pg-restore.log" >&2 || true
        fatal "import pg_restore into fresh target failed"
    fi
    echo "ok: pg_restore loaded scheduler import dump into fresh socket-only target"
    import_restored=$(PGTZ=UTC psql -X -q -A -t -v ON_ERROR_STOP=1 -h "$import_restore_sock" -p 5432 -U "$db_user" -d "$db_name" -c "$import_query") ||
        fatal "import exact query failed on restored target database"
    [ "$import_restored" = "$import_original_before" ] ||
        fatal "restored target complete public/import rows mismatch"
    import_original_after=$(PGTZ=UTC psql -X -q -A -t -v ON_ERROR_STOP=1 -h "$import_sock" -p 5432 -U "$db_user" -d "$db_name" -c "$import_query") ||
        fatal "import exact query failed on original database after restore proof"
    [ "$import_original_after" = "$import_original_before" ] ||
        fatal "import restore proof modified original database query result"
    echo "ok: restored import target matches original complete public/import rows; original unchanged"

    rollback_baseline=${LEDGER_SCHEMA_BASELINE_BIN:-}
    if [ -z "$rollback_baseline" ]; then
        echo "gap: throwaway operator rollback not exercised; set LEDGER_SCHEMA_BASELINE_BIN=/abs/path/to/matching-earlier/server (dump/restore alone is not rollback proof)"
    else
        case "$rollback_baseline" in /*) ;; *) fatal "LEDGER_SCHEMA_BASELINE_BIN must be absolute" ;; esac
        [ -f "$rollback_baseline" ] && [ -x "$rollback_baseline" ] ||
            fatal "LEDGER_SCHEMA_BASELINE_BIN is not executable: $rollback_baseline"
        command -v python3 >/dev/null 2>&1 || fatal "python3 is required for the operator rollback drill"

        rollback_env=synthetic-m4-rollback-test
        rollback_pre="$scratch/rollback-pre"
        init_socket_pg "$rollback_pre" "rollback-pre-"
        rollback_pre_sock="$rollback_pre/pgsock"
        printf '%s\n' "$rollback_env" >"$rollback_pre/.gm-ledger-synthetic"
        chmod 0600 "$rollback_pre/.gm-ledger-synthetic"
        if ! LEDGER_SANDBOX="$rollback_pre" LEDGER_ENV="$rollback_env" LEDGER_DB_USER="$db_user" \
            "$rollback_baseline" migrate >"$scratch/logs/rollback-baseline-migrate.log" 2>&1; then
            cat "$scratch/logs/rollback-baseline-migrate.log" >&2 || true
            fatal "earlier baseline server migrate failed on pre-upgrade throwaway database"
        fi
        echo "ok: matching previous server migrated fresh pre-upgrade throwaway database"

        rollback_row_id=synthetic-m4-rollback-row
        psql -X -q -A -t -v ON_ERROR_STOP=1 -h "$rollback_pre_sock" -p 5432 -U "$db_user" -d "$db_name" \
            -c "insert into account (id, name) values ('$rollback_row_id', 'Synthetic Rollback Row')" >/dev/null ||
            fatal "could not insert synthetic rollback row"
        rollback_row=$(psql -X -q -A -t -v ON_ERROR_STOP=1 -h "$rollback_pre_sock" -p 5432 -U "$db_user" -d "$db_name" \
            -c "select row_to_json(a)::text from (select id, name from account where id = '$rollback_row_id') a") ||
            fatal "could not read synthetic rollback row"
        [ -n "$rollback_row" ] || fatal "synthetic rollback row missing"
        rollback_dump="$scratch/m4-pre-upgrade.dump"
        if ! pg_dump --no-password -h "$rollback_pre_sock" -p 5432 -U "$db_user" -d "$db_name" -Fc -f "$rollback_dump" \
            >"$scratch/logs/m4-pre-upgrade-dump.log" 2>&1; then
            cat "$scratch/logs/m4-pre-upgrade-dump.log" >&2 || true
            fatal "pg_dump failed on pre-upgrade database"
        fi
        echo "ok: pg_dump captured pre-upgrade throwaway database"

        rollback_target="$scratch/rollback-target"
        init_socket_pg "$rollback_target" "rollback-target-"
        rollback_target_sock="$rollback_target/pgsock"
        printf '%s\n' "$rollback_env" >"$rollback_target/.gm-ledger-synthetic"
        chmod 0600 "$rollback_target/.gm-ledger-synthetic"
        if ! pg_restore --no-password --exit-on-error -h "$rollback_target_sock" -p 5432 -U "$db_user" \
            -d "$db_name" "$rollback_dump" >"$scratch/logs/m4-pre-upgrade-restore.log" 2>&1; then
            cat "$scratch/logs/m4-pre-upgrade-restore.log" >&2 || true
            fatal "pg_restore failed on pre-upgrade throwaway target"
        fi
        echo "ok: pg_restore loaded pre-upgrade dump into fresh socket-only target"

        rollback_ports=$(python3 - <<'PY'
import socket
sockets = []
ports = []
for _ in range(2):
    sock = socket.socket()
    sock.bind(("127.0.0.1", 0))
    sockets.append(sock)
    ports.append(sock.getsockname()[1])
print(ports[0], ports[1])
PY
)
        read -r rollback_origin_port rollback_provider_port <<<"$rollback_ports"
        [[ "$rollback_origin_port" =~ ^[1-9][0-9]{0,4}$ && "$rollback_provider_port" =~ ^[1-9][0-9]{0,4}$ &&
            "$rollback_origin_port" != "$rollback_provider_port" ]] || fatal "could not allocate loopback rollback ports"
        LEDGER_SANDBOX="$rollback_target" LEDGER_ENV="$rollback_env" LEDGER_DB_USER="$db_user" \
            LEDGER_WORKER_TOKEN_HASH=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef \
            LEDGER_ORIGIN="http://127.0.0.1:$rollback_origin_port" \
            LEDGER_PROVIDER_ORIGIN="http://127.0.0.1:$rollback_provider_port" \
            "$rollback_baseline" serve >"$scratch/logs/rollback-baseline-serve.log" 2>&1 &
        server_pid=$!
        wait_http "http://127.0.0.1:$rollback_origin_port/health" rollback-server "$server_pid" "$scratch/logs/rollback-baseline-serve.log"
        rollback_after=$(psql -X -q -A -t -v ON_ERROR_STOP=1 -h "$rollback_target_sock" -p 5432 -U "$db_user" -d "$db_name" \
            -c "select row_to_json(a)::text from (select id, name from account where id = '$rollback_row_id') a") ||
            fatal "could not read synthetic rollback row after baseline serve"
        [ "$rollback_after" = "$rollback_row" ] || fatal "baseline server changed restored rollback row"
        stop_pid "$server_pid"
        server_pid=""
        rollback_pre_after=$(psql -X -q -A -t -v ON_ERROR_STOP=1 -h "$rollback_pre_sock" -p 5432 -U "$db_user" -d "$db_name" \
            -c "select row_to_json(a)::text from (select id, name from account where id = '$rollback_row_id') a") ||
            fatal "could not read synthetic rollback row on original pre-upgrade database"
        [ "$rollback_pre_after" = "$rollback_row" ] || fatal "rollback drill modified original pre-upgrade database"
        echo "ok: matching previous server served restored pre-upgrade throwaway database; synthetic row preserved on both databases"
    fi
    exit 0
fi
mkdir -p "$scratch/bin"
pgsock="$scratch/pgsock"

server_bin="$scratch/bin/server"
worker_bin="$scratch/bin/worker"
run_logged build-server go build -buildvcs=false -o "$server_bin" ./cmd/server
run_logged build-worker go build -buildvcs=false -o "$worker_bin" ./cmd/worker

env_name="synthetic-lanterns"
label="Fictional Lanterns"
fixture="$scratch/source/$label"
mkdir -p "$fixture"
cat >"$fixture/Glossary.md" <<'EOF'
# Glossary — Synthetic Lanterns Fixture

- **The Tin Orchard**: a deliberately fictional meeting place.
- **Mara Quill**: a made-up lantern keeper.
- **Orrin Vale**: a made-up cartographer.

Everything in this folder is synthetic test material. None of it describes a
real person, game, recording, book, or event.
EOF
cat >"$fixture/Session Notes.md" <<'EOF'
# Session Notes — Synthetic Lanterns Fixture

## Session 1: The Paper Beacon

The fictional party met at the Tin Orchard. This note exists only to exercise
read-only fixture inspection in a disposable sandbox.
EOF
cat >"$fixture/Cast.md" <<'EOF'
# Cast — Deliberately Contradictory Synthetic Fixture

This file intentionally contradicts the authoritative roster. It is bait to
verify that Cast.md is never treated as an alternate authority.

- Mara Quill
- mara quill
- Orrin Vale (incorrectly claimed to be the GM)
- Unlisted Stranger
EOF

fixture_files=("$fixture/Glossary.md" "$fixture/Session Notes.md" "$fixture/Cast.md")
if [ "${LEDGER_CHECK_M3:-}" = 1 ]; then
    python3 "$repo/integration/editorial-fixture.py" "$fixture/Private Recap Fixture.zip"
    fixture_files+=("$fixture/Private Recap Fixture.zip")
fi

# chmod guards are enough for the disposable demo, though the owner can undo
# them. Independent verification should expose the fixture through a read-only
# OS bind mount in a private mount namespace:
#   mount --bind "$fixture" "$mount_point"
#   mount -o remount,bind,ro "$mount_point"
# That keeps the source read-only even if a process tries to chmod it back.
# An optional `bwrap --ro-bind "$fixture" "$mount_point"` wrapper is not
# required for this demo.
chmod 0400 "${fixture_files[@]}"
chmod 0500 "$fixture" "$scratch/source"

init_socket_pg "$scratch" ""

folder_id=$(printf '%s\n%s' "$env_name" "$label" | sha256_hex)
token=$(python3 -c 'import secrets; print(secrets.token_hex(32))')
token_hash=$(printf '%s' "$token" | sha256_hex)
[[ "$folder_id" =~ ^[0-9a-f]{64}$ ]] || fatal "invalid folder digest"
[[ "$token" =~ ^[0-9a-f]{64}$ ]] || fatal "invalid fake worker token"
[[ "$token_hash" =~ ^[0-9a-f]{64}$ ]] || fatal "invalid fake worker token hash"

export LEDGER_SANDBOX="$scratch"
export LEDGER_ENV="$env_name"
export LEDGER_DB_USER="$db_user"
export LEDGER_ORIGIN="http://127.0.0.1:$server_port"
export LEDGER_PROVIDER_ORIGIN="http://127.0.0.1:$provider_port"
export LEDGER_FOLDER_LABEL="$label"
export LEDGER_WORKER_FOLDER_ID="$folder_id"
export LEDGER_WORKER_TOKEN="$token"
export LEDGER_WORKER_TOKEN_HASH="$token_hash"

marker="$scratch/.gm-ledger-synthetic"
expect_failure migrate-missing-marker "inspect synthetic marker" "$server_bin" migrate
printf 'synthetic-wrong\n' >"$marker"
chmod 0600 "$marker"
expect_failure migrate-wrong-marker "does not match" "$server_bin" migrate
printf '%s\n' "$env_name" >"$marker"
chmod 0600 "$marker"

if command -v timeout >/dev/null 2>&1; then
    expect_failure serve-before-migrate "read migration metadata" timeout 15 "$server_bin" serve
else
    expect_failure serve-before-migrate "read migration metadata" "$server_bin" serve
fi

run_logged migrate-once "$server_bin" migrate
run_logged migrate-twice "$server_bin" migrate
run_logged register-worker-once "$server_bin" register-worker
run_logged register-worker-twice "$server_bin" register-worker

manifest="$scratch/source-manifest.json"
python3 - "$fixture" "$manifest" "$env_name" "$label" <<'PY'
import hashlib
import json
import os
import stat
import sys

fixture, out, env_name, label = sys.argv[1:5]
entries = []
for base, dirs, files in os.walk(fixture):
    dirs.sort()
    files.sort()
    rel_base = os.path.relpath(base, fixture)
    st = os.lstat(base)
    entries.append({
        "path": "." if rel_base == "." else rel_base.replace(os.sep, "/"),
        "type": "directory",
        "mode": stat.S_IMODE(st.st_mode),
    })
    for name in files:
        full = os.path.join(base, name)
        st = os.lstat(full)
        if not stat.S_ISREG(st.st_mode):
            raise SystemExit("fixture contains a non-regular file")
        with open(full, "rb") as handle:
            digest = hashlib.sha256(handle.read()).hexdigest()
        entries.append({
            "path": os.path.relpath(full, fixture).replace(os.sep, "/"),
            "type": "file",
            "mode": stat.S_IMODE(st.st_mode),
            "bytes": st.st_size,
            "sha256": digest,
        })
with open(out, "w", encoding="utf-8") as handle:
    json.dump({
        "label": label,
        "environment": env_name,
        "root": fixture,
        "entries": entries,
    }, handle, indent=2, sort_keys=True)
    handle.write("\n")
PY

python3 "$repo/integration/provider.py" "$LEDGER_ORIGIN" "$provider_port" \
    >"$scratch/logs/provider.log" 2>&1 &
provider_pid=$!
wait_http "http://127.0.0.1:$provider_port/health" provider "$provider_pid" "$scratch/logs/provider.log"
echo "ok: provider listening on $LEDGER_PROVIDER_ORIGIN"

if [ "$mode" = check ]; then
    test_case="$scratch/test-case.json"
    python3 - "$test_case" "$scratch" "$pgsock" "$db_name" "$db_user" \
        "$fixture" "$manifest" "$env_name" "$label" "$folder_id" \
        "$server_bin" "$worker_bin" "$LEDGER_ORIGIN" "$LEDGER_PROVIDER_ORIGIN" <<'PY'
import json
import sys

(
    out, scratch, pgsock, db_name, db_user, fixture, manifest,
    env_name, label, folder_id, server_bin, worker_bin, origin, provider_origin,
) = sys.argv[1:]
with open(out, "w", encoding="utf-8") as handle:
    json.dump({
        "database": {
            "host": pgsock,
            "port": 5432,
            "name": db_name,
            "user": db_user,
            "socket": pgsock + "/.s.PGSQL.5432",
            "socketOnly": True,
        },
        "source": {
            "sandbox": scratch,
            "root": fixture,
            "label": label,
            "environment": env_name,
            "folderId": folder_id,
            "manifest": manifest,
        },
        "binaries": {
            "server": server_bin,
            "worker": worker_bin,
        },
        "origins": {
            "server": origin,
            "provider": provider_origin,
        },
    }, handle, indent=2, sort_keys=True)
    handle.write("\n")
PY
    export LEDGER_TEST_CASE="$test_case"
    export LEDGER_TEST_DB_HOST="$pgsock"
    export LEDGER_TEST_DB_PORT=5432
    export LEDGER_TEST_DB_NAME="$db_name"
    export LEDGER_TEST_DB_USER="$db_user"
    export LEDGER_TEST_DB_SOCKET="$pgsock/.s.PGSQL.5432"
    export LEDGER_TEST_SOURCE="$fixture"
    export LEDGER_TEST_SOURCE_MANIFEST="$manifest"
    export LEDGER_TEST_SERVER_BIN="$server_bin"
    export LEDGER_TEST_WORKER_BIN="$worker_bin"

    node "$check_script" &
    check_pid=$!
    rc=0
    wait "$check_pid" || rc=$?
    check_pid=""
    exit "$rc"
fi

start_server() {
    "$server_bin" serve >>"$scratch/logs/server.log" 2>&1 &
    server_pid=$!
    wait_http "http://127.0.0.1:$server_port/health" server "$server_pid" "$scratch/logs/server.log"
}

start_worker() {
    "$worker_bin" >>"$scratch/logs/worker.log" 2>&1 &
    worker_pid=$!
    sleep 0.2
    if ! pid_running "$worker_pid"; then
        cat "$scratch/logs/worker.log" >&2 || true
        fatal "worker exited during startup"
    fi
}

start_server
start_worker

echo
echo "GM Ledger disposable demo"
echo "  Server:   $LEDGER_ORIGIN"
echo "  Provider: $LEDGER_PROVIDER_ORIGIN"
echo "  Sandbox:  $scratch"
echo "  Logs:     $scratch/logs"
echo "  Worker:   running (PID $worker_pid)"
echo "  Fixture:  read-only via chmod (independent checks should use an OS read-only bind mount)"
if [ -t 0 ]; then
    echo "Press Enter to pause/restart the worker; press Ctrl-C to stop the demo."
    while pid_running "$server_pid"; do
        if IFS= read -r _; then
            if [ -n "$worker_pid" ] && pid_running "$worker_pid"; then
                stop_pid "$worker_pid"
                worker_pid=""
                echo "Worker paused. Press Enter to restart it."
            else
                start_worker
                echo "Worker restarted (PID $worker_pid)."
            fi
        else
            wait "$server_pid"
            break
        fi
    done
else
    echo "Standard input is not a terminal; the worker stays online until Ctrl-C."
    wait "$server_pid"
fi
