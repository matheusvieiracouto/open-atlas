#!/usr/bin/env bash
set -euo pipefail
cd "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

GO_BIN="${GO_BIN:-go}"
PGB_BIN="${PGB_BIN:-pgbouncer}"
OUT_FILE="$(pwd)/../outputs/poc07_08_postgres.txt"
: > "$OUT_FILE"

run_pg_suite() {
  local LABEL="$1"
  local BIN_DIR="$2"
  local LIB_PATH="$3"
  local SHARE_DIR="$4"
  local PORT="$5"
  local WITH_PGB="$6"
  local WORK_DIR="/tmp/stratum_poc_${LABEL}"

  rm -rf "$WORK_DIR"
  mkdir -p "$WORK_DIR/data" "$WORK_DIR/sock"

  export LD_LIBRARY_PATH="$LIB_PATH"
  if [ -n "$SHARE_DIR" ]; then
    "$BIN_DIR/initdb" -D "$WORK_DIR/data" -L "$SHARE_DIR" -U postgres --auth=trust --no-locale --encoding=UTF8 >/dev/null 2>&1
  else
    "$BIN_DIR/initdb" -D "$WORK_DIR/data" -U postgres --auth=trust --no-locale --encoding=UTF8 >/dev/null 2>&1
  fi

  cat >> "$WORK_DIR/data/postgresql.conf" <<EOF
listen_addresses = '127.0.0.1'
port = ${PORT}
unix_socket_directories = '${WORK_DIR}/sock'
logging_collector = off
EOF
  if ! "$BIN_DIR/pg_ctl" -D "$WORK_DIR/data" -l "$WORK_DIR/pg.log" start >/dev/null; then
    echo "FAILED TO START ${LABEL}:" >&2
    cat "$WORK_DIR/pg.log" >&2 || true
    return 1
  fi

  cleanup_suite() {
    LD_LIBRARY_PATH="$LIB_PATH" "$BIN_DIR/pg_ctl" -D "$WORK_DIR/data" -m fast stop >/dev/null 2>&1 || true
    if [ -f "$WORK_DIR/pgbouncer.pid" ]; then
      kill "$(cat "$WORK_DIR/pgbouncer.pid")" 2>/dev/null || true
    fi
    rm -rf "$WORK_DIR"
  }
  trap cleanup_suite RETURN

  "$BIN_DIR/psql" -h 127.0.0.1 -p "$PORT" -U postgres -d postgres -v ON_ERROR_STOP=1 >/dev/null <<'SQL'
CREATE DATABASE prod_db;
CREATE DATABASE dev_db;
CREATE ROLE restricted_role LOGIN;
SQL
  "$BIN_DIR/psql" -h 127.0.0.1 -p "$PORT" -U postgres -d prod_db -v ON_ERROR_STOP=1 >/dev/null <<'SQL'
CREATE SCHEMA alt;
GRANT USAGE ON SCHEMA alt TO restricted_role;
ALTER ROLE restricted_role IN DATABASE prod_db SET search_path = alt;
REVOKE EXECUTE ON FUNCTION pg_catalog.pg_control_system() FROM PUBLIC;
SQL

  local PGB_TX_URL=""
  local PGB_SESS_URL=""
  if [ "$WITH_PGB" = "yes" ]; then
    local PGB_PORT=$((PORT + 100))
    cat > "$WORK_DIR/userlist.txt" <<'EOF'
"postgres" ""
EOF
    cat > "$WORK_DIR/pgbouncer.ini" <<EOF
[databases]
prod_tx = host=127.0.0.1 port=${PORT} dbname=prod_db pool_mode=transaction
prod_sess = host=127.0.0.1 port=${PORT} dbname=prod_db pool_mode=session

[pgbouncer]
listen_addr = 127.0.0.1
listen_port = ${PGB_PORT}
auth_type = trust
auth_file = ${WORK_DIR}/userlist.txt
logfile = ${WORK_DIR}/pgbouncer.log
pidfile = ${WORK_DIR}/pgbouncer.pid
unix_socket_dir = ${WORK_DIR}/sock
EOF
    "$PGB_BIN" -d "$WORK_DIR/pgbouncer.ini"
    sleep 0.5
    PGB_TX_URL="postgres://postgres@127.0.0.1:${PGB_PORT}/prod_tx"
    PGB_SESS_URL="postgres://postgres@127.0.0.1:${PGB_PORT}/prod_sess"
  fi

  {
    echo "================================================================"
    echo "# Suite: ${LABEL} (port=${PORT}, pgbouncer=${WITH_PGB})"
    echo "# Go: $("$GO_BIN" version)"
    echo "# Postgres: $("$BIN_DIR/postgres" --version)"
    if [ "$WITH_PGB" = "yes" ]; then
      echo "# PgBouncer: $("$PGB_BIN" --version | head -n 1)"
    fi
    echo "# Date: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
    echo "================================================================"
    POC_PG_TARGET_TCP="postgres://postgres@127.0.0.1:${PORT}/prod_db" \
    POC_PG_TARGET_ALIAS="postgres://restricted_role@localhost:${PORT}/prod_db?search_path=alt" \
    POC_PG_TARGET_SOCK="postgres://postgres@/prod_db?host=${WORK_DIR}/sock&port=${PORT}" \
    POC_PG_SAME_CLUSTER_DEV="postgres://postgres@127.0.0.1:${PORT}/dev_db" \
    POC_PGBOUNCER_TX="${PGB_TX_URL}" \
    POC_PGBOUNCER_SESS="${PGB_SESS_URL}" \
    "$GO_BIN" test -v -count=1 -timeout 60s ./...
  } 2>&1 | tee -a "$OUT_FILE"
}

run_pg_suite "pg15" "/usr/lib/postgresql/15/bin" "" "" 15432 "yes"
if [ -n "${PG19_BIN:-}" ]; then
  run_pg_suite "pg19" "${PG19_BIN}" "${PG19_LIB:-}" "${PG19_SHARE:-}" 19432 "no"
fi
