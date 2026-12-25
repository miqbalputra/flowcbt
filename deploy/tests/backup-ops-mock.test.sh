#!/usr/bin/env bash
# Mock regression untuk backup/restore/watchdog. Tidak memakai DB/service host.
set -euo pipefail
umask 077

TEST_DIR=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(CDPATH='' cd -- "$TEST_DIR/../.." && pwd)
BACKUP_SCRIPT="$REPO_ROOT/deploy/backup-db.sh"
RESTORE_SCRIPT="$REPO_ROOT/deploy/restore-db.sh"
WATCHDOG_SCRIPT="$REPO_ROOT/deploy/watchdog.sh"
TMP_ROOT=$(mktemp -d "${TMPDIR:-/tmp}/flowcbt-ops-test.XXXXXX")
REAL_CP=$(command -v cp)
REAL_MV=$(command -v mv)
REAL_TAR=$(command -v tar)
export REAL_CP REAL_MV REAL_TAR
CASE_DIR=""

# Jangan biarkan libpq ambient milik pelari test mempengaruhi fixture.
mock_pg_names=()
mapfile -t mock_pg_names < <(compgen -v PG)
for mock_pg_name in "${mock_pg_names[@]}"; do
  unset "$mock_pg_name"
done
unset mock_pg_names mock_pg_name

cleanup() {
  rm -rf -- "$TMP_ROOT"
}
trap cleanup EXIT

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

pass() {
  echo "ok: $*"
}

make_case() {
  local name=$1
  CASE_DIR="$TMP_ROOT/$name"
  mkdir -p "$CASE_DIR/bin" "$CASE_DIR/backups" "$CASE_DIR/media" \
    "$CASE_DIR/remote" "$CASE_DIR/offsite" "$CASE_DIR/status" "$CASE_DIR/services" \
    "$CASE_DIR/active-media"
  printf 'media-v1\n' > "$CASE_DIR/media/a.txt"
  # Mock hanya memverifikasi kontrak path/readability; harness nyata memakai CA asli.
  printf 'mock-test-ca\n' > "$CASE_DIR/ca.crt"
  chmod 600 "$CASE_DIR/ca.crt"
  : > "$CASE_DIR/log"
  : > "$CASE_DIR/log.pgenv"

  cat > "$CASE_DIR/bin/pg-env" <<'EOF'
#!/usr/bin/env bash
if [[ -n "${EXPECT_PGPASSFILE:-}" && "${PGPASSFILE-}" != "$EXPECT_PGPASSFILE" ]]; then
  printf 'PGPASSFILE_MISMATCH\n' >> "${MOCK_LOG}.pgenv"
  exit 91
fi
{
  printf 'PGENV %s' "${1:-unknown}"
  for name in PGHOST PGHOSTADDR PGPORT PGDATABASE PGUSER PGPASSWORD PGPASSFILE \
    PGOPTIONS PGSERVICE PGSERVICEFILE PGREQUIRESSL PGTARGETSESSIONATTRS \
    PGAPPNAME PGSSLMODE PGCONNECT_TIMEOUT PGSSLROOTCERT PGROLE \
    PGLOADBALANCEHOSTS PGDIRECTSSL PGCHANNELBINDING PGCLIENTENCODING; do
    if [[ -v $name ]]; then
      case "$name" in
        PGPASSWORD|PGPASSFILE) value='<set>' ;;
        *) value=${!name} ;;
      esac
      printf ' %s=%q' "$name" "$value"
    else
      printf ' %s=<unset>' "$name"
    fi
  done
  printf '\n'
} >> "${MOCK_LOG}.pgenv"
EOF

  cat > "$CASE_DIR/bin/pg_dump" <<'EOF'
#!/usr/bin/env bash
"$CASE_DIR/bin/pg-env" pg_dump
printf 'PGDUMP %s SSL=%s\n' "$*" "${PGSSLMODE:-}" >> "$MOCK_LOG"
[[ "${FAIL_PGDUMP:-0}" != 1 ]] || exit 41
printf '%s\n' 'CREATE TABLE example(id integer);' 'INSERT INTO example VALUES (1);'
EOF

  cat > "$CASE_DIR/bin/quiesce" <<'EOF'
#!/usr/bin/env bash
printf 'QUIESCE %s\n' "$*" >> "$MOCK_LOG"
case "${1:-}" in
  --quiesce-stop)
    case "${FAIL_QUIESCE_STOP:-0}" in
      1) exit 42 ;;
      2) exit 2 ;;
    esac
    ;;
  --quiesce-start)
    [[ "${FAIL_QUIESCE_START:-0}" != 1 ]] || exit 43
    if [[ "${FAIL_QUIESCE_START_ONCE:-0}" == 1 && ! -e "$CASE_DIR/start-retried" ]]; then
      touch "$CASE_DIR/start-retried"
      exit 43
    fi
    ;;
esac
EOF

  cat > "$CASE_DIR/bin/offsite" <<'EOF'
#!/usr/bin/env bash
phase=${FLOWCBT_BACKUP_PHASE:-}
marker=${FLOWCBT_BACKUP_MARKER_NAME:-}
local_marker="$BACKUP_DIR/$marker"
if [[ -e "$local_marker" ]]; then local_state=yes; else local_state=no; fi
printf 'OFFSITE %s marker=%s local=%s\n' "$phase" "$marker" "$local_state" >> "$MOCK_LOG"
case "$phase" in
  artifacts)
    for file in "$@"; do
      "$REAL_CP" "$file" "$REMOTE_DIR/$(basename "$file")"
    done
    if [[ "${TAMPER_ARTIFACT:-0}" == 1 ]]; then
      printf 'tamper\n' >> "$1"
    fi
    [[ "${FAIL_OFFSITE_PHASE:-}" != artifacts ]] || exit 44
    ;;
  complete)
    # Marker lokal belum boleh ada ketika marker remote dikirim.
    [[ "$local_state" == no ]] || exit 98
    "$REAL_CP" "$1" "$REMOTE_DIR/$marker"
    [[ "${FAIL_OFFSITE_PHASE:-}" != complete ]] || exit 45
    ;;
  cleanup)
    rm -f -- "$REMOTE_DIR/$marker"
    ;;
  *) exit 46 ;;
esac
EOF

  cat > "$CASE_DIR/bin/rclone" <<'EOF'
#!/usr/bin/env bash
printf 'RCLONE %s\n' "$*" >> "$MOCK_LOG"
case "${1:-}" in
  copyto)
    src=$2
    dest=$3
    name=${dest##*/}
    "$REAL_CP" "$src" "$REMOTE_DIR/$name"
    if [[ "$name" == *.complete && "${FAIL_RCLONE_MARKER:-0}" == 1 ]]; then
      exit 47
    fi
    [[ "${FAIL_RCLONE:-0}" != 1 ]] || exit 48
    ;;
  deletefile)
    dest=$2
    rm -f -- "$REMOTE_DIR/${dest##*/}"
    ;;
  *) exit 49 ;;
esac
EOF

  cat > "$CASE_DIR/bin/cp" <<'EOF'
#!/usr/bin/env bash
if [[ "${FAIL_DIR:-0}" == 1 && "${@: -1}" == "$CASE_DIR/offsite/"* ]]; then
  printf 'CP_FAIL %s\n' "$*" >> "$MOCK_LOG"
  exit 50
fi
exec "$REAL_CP" "$@"
EOF

  cat > "$CASE_DIR/bin/mv" <<'EOF'
#!/usr/bin/env bash
printf 'MV %s\n' "$*" >> "$MOCK_LOG"
if [[ "${FAIL_MV:-0}" == 1 ]]; then
  echo 'injected mv failure' >&2
  exit 55
fi
exec "$REAL_MV" "$@"
EOF

  cat > "$CASE_DIR/bin/tar" <<'EOF'
#!/usr/bin/env bash
printf 'TAR %s\n' "$*" >> "$MOCK_LOG"
if [[ "${FAIL_TAR:-0}" == 1 && " $* " == *' -czf '* ]]; then
  exit 51
fi
exec "$REAL_TAR" "$@"
EOF

  cat > "$CASE_DIR/bin/psql" <<'EOF'
#!/usr/bin/env bash
"$CASE_DIR/bin/pg-env" psql
printf 'PSQL %s\n' "$*" >> "$MOCK_LOG"
args=" $* "
db=""
for arg in "$@"; do
  case "$arg" in --dbname=*) db=${arg#--dbname=} ;; esac
done
case "$args" in
  *'backup_role_attributes'*)
    printf '%s\n' "${MOCK_ROLE_ATTRIBUTES:-${MOCK_ROLE_RESULT:-ok}}"
    ;;
  *'backup_role_membership'*)
    [[ -z "${MOCK_ROLE_MEMBERSHIP:-}" ]] || printf '%s\n' "$MOCK_ROLE_MEMBERSHIP"
    ;;
  *'backup_reverse_membership'*)
    [[ -z "${MOCK_REVERSE_MEMBERSHIP:-}" ]] || printf '%s\n' "$MOCK_REVERSE_MEMBERSHIP"
    ;;
  *'backup_object_acl'*)
    if [[ -n "${MOCK_OBJECT_ACL:-}" ]]; then
      # Emulasi regresi lama: predicate schema public membuang temuan tenant_a.
      # Query baru tidak boleh mempunyai predicate tersebut.
      if [[ "$args" == *"c.nspname = 'public'"* ]]; then
        printf '%s\n' "$MOCK_OBJECT_ACL" | grep -v '|tenant_a\.' || true
      else
        printf '%s\n' "$MOCK_OBJECT_ACL"
      fi
    fi
    ;;
  *'backup_read_coverage'*)
    [[ -z "${MOCK_READ_COVERAGE:-}" ]] || printf '%s\n' "$MOCK_READ_COVERAGE"
    ;;
  *'pg_catalog.pg_roles'*) echo "${MOCK_ROLE_RESULT:-ok}" ;;
  *'SELECT COUNT(*) FROM pg_catalog.pg_database'*) echo "${MOCK_DB_EXISTS:-0}" ;;
  *'SELECT current_database()'*) echo "$db" ;;
  *'pg_stat_activity'*) echo "${MOCK_ACTIVE_COUNT:-0}" ;;
  *'pg_catalog.pg_class'*) echo "${MOCK_VERIFY_COUNT:-1}" ;;
  *'CREATE DATABASE'*)
    [[ "${FAIL_PSQL_CREATE:-0}" != 1 ]] || exit 52
    ;;
  *'--single-transaction'*)
    cat >/dev/null
    if [[ "${TAMPER_MEDIA_DURING_RESTORE:-0}" == 1 ]]; then
      media=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.media.tar.gz' -print -quit)
      [[ -z "$media" ]] || printf 'tamper-during-restore\n' >> "$media"
    fi
    [[ "${FAIL_PSQL_RESTORE:-0}" != 1 ]] || exit 53
    ;;
  *) echo 0 ;;
esac
EOF

  cat > "$CASE_DIR/bin/pg_isready" <<'EOF'
#!/usr/bin/env bash
"$CASE_DIR/bin/pg-env" pg_isready
printf 'PGISREADY %s SSL=%s\n' "$*" "${PGSSLMODE:-}" >> "$MOCK_LOG"
exit "${MOCK_PG_ISREADY_RC:-0}"
EOF

  cat > "$CASE_DIR/bin/curl" <<'EOF'
#!/usr/bin/env bash
printf 'CURL %s\n' "$*" >> "$MOCK_LOG"
[[ "${FAIL_CURL:-0}" != 1 ]] || exit 54
EOF

  cat > "$CASE_DIR/bin/systemctl" <<'EOF'
#!/usr/bin/env bash
printf 'SYSTEMCTL %s\n' "$*" >> "$MOCK_LOG"
exit "${MOCK_SYSTEMCTL_RC:-0}"
EOF

  chmod +x "$CASE_DIR/bin/"*
}

run_backup() {
  env PATH="$CASE_DIR/bin:$PATH" MOCK_LOG="$CASE_DIR/log" \
    REMOTE_DIR="$CASE_DIR/remote" CASE_DIR="$CASE_DIR" \
    REAL_CP="$REAL_CP" REAL_MV="$REAL_MV" REAL_TAR="$REAL_TAR" \
    BACKUP_DIR="$CASE_DIR/backups" BACKUP_MEDIA_DIR="$CASE_DIR/media" \
    BACKUP_LOCK_FILE="$CASE_DIR/backup.lock" \
    BACKUP_INCLUDE_MEDIA=true BACKUP_QUIESCE_COMMAND="$CASE_DIR/bin/quiesce" \
    DB_HOST=db.example DB_PORT=5433 DB_NAME=flowcbt \
    BACKUP_DB_USER=flowcbt_backup DB_SSLMODE=verify-full \
    DB_SSLROOTCERT="$CASE_DIR/ca.crt" \
    "$@" bash "$BACKUP_SCRIPT"
}

# Environment override dipisahkan dari argumen restore oleh --.
run_restore_env() {
  local -a overrides=()
  while (( $# > 0 )) && [[ "$1" != "--" ]]; do
    overrides+=("$1")
    shift
  done
  [[ "${1:-}" != "--" ]] || shift
  env PATH="$CASE_DIR/bin:$PATH" MOCK_LOG="$CASE_DIR/log" \
    REMOTE_DIR="$CASE_DIR/remote" CASE_DIR="$CASE_DIR" \
    REAL_CP="$REAL_CP" REAL_MV="$REAL_MV" REAL_TAR="$REAL_TAR" \
    DB_HOST=db.example DB_PORT=5433 DB_NAME=flowcbt DB_SSLMODE=verify-full \
    DB_SSLROOTCERT="$CASE_DIR/ca.crt" RESTORE_DB_USER=flowcbt_admin \
    RESTORE_ACTIVE_MEDIA_DIR="$CASE_DIR/active-media" UPLOAD_DIR= BACKUP_MEDIA_DIR= \
    RESTORE_ALLOW_NO_ACTIVE_MEDIA= \
    TAMPER_MEDIA_DURING_RESTORE="${TAMPER_MEDIA_DURING_RESTORE:-0}" \
    "${overrides[@]}" bash "$RESTORE_SCRIPT" "$@"
}

run_restore() {
  run_restore_env -- "$@"
}

run_watchdog() {
  env PATH="$CASE_DIR/bin:$PATH" MOCK_LOG="$CASE_DIR/log" \
    CASE_DIR="$CASE_DIR" REAL_CP="$REAL_CP" REAL_MV="$REAL_MV" REAL_TAR="$REAL_TAR" \
    WATCHDOG_STATUS_FILE="$CASE_DIR/status/status" \
    DB_HOST=db.example DB_PORT=5544 DB_NAME=tenant DB_USER=backup_role \
    DB_SSLMODE=verify-full DB_SSLROOTCERT="$CASE_DIR/ca.crt" \
    "$@" bash "$WATCHDOG_SCRIPT"
}

assert_no_markers() {
  if find "$CASE_DIR" -type f \( -name '*.complete' -o -name '.*.complete.*' \) -print -quit | \
    grep -q .; then
    fail "marker complete/temporary masih ada pada $CASE_DIR"
  fi
}

assert_log() {
  local pattern=$1
  grep -F -- "$pattern" "$CASE_DIR/log" >/dev/null || fail "log tidak mengandung: $pattern"
}

assert_no_log() {
  local pattern=$1
  if grep -F -- "$pattern" "$CASE_DIR/log" >/dev/null; then
    fail "log tidak boleh mengandung: $pattern"
  fi
}

assert_no_db_access() {
  assert_no_log 'PSQL'
  assert_no_log 'PGISREADY'
  assert_no_log 'PGDUMP'
  assert_no_log 'QUIESCE'
}

assert_first_pg_env() {
  local host=$1 port=$2 database=$3 user=$4 app=$5 line name sentinel
  line=$(grep -m1 -F 'PGENV ' "$CASE_DIR/log.pgenv" || true)
  [[ -n "$line" ]] || fail "command DB pertama tidak mempunyai PGENV"
  for sentinel in ambient-host ambient-hostaddr ambient_db ambient_user \
    ambient-password ambient_role ambient_service ambient-app ambient-ca ambient_encoding; do
    [[ "$line" != *"$sentinel"* ]] || fail "nilai ambient mencapai command DB pertama: $line"
  done
  for name in PGHOSTADDR PGOPTIONS PGSERVICE PGSERVICEFILE PGREQUIRESSL \
    PGTARGETSESSIONATTRS PGPASSWORD PGROLE PGLOADBALANCEHOSTS PGDIRECTSSL \
    PGCHANNELBINDING PGCLIENTENCODING; do
    [[ "$line" == *"$name=<unset>"* ]] || fail "$name ambient tidak dibersihkan: $line"
  done
  [[ "$line" == *"PGHOST=$host"* ]] || fail "PGHOST eksplisit salah: $line"
  [[ "$line" == *"PGPORT=$port"* ]] || fail "PGPORT eksplisit salah: $line"
  [[ "$line" == *"PGDATABASE=$database"* ]] || fail "PGDATABASE eksplisit salah: $line"
  [[ "$line" == *"PGUSER=$user"* ]] || fail "PGUSER eksplisit salah: $line"
  [[ "$line" == *"PGAPPNAME=$app"* ]] || fail "PGAPPNAME eksplisit salah: $line"
  [[ "$line" == *"PGSSLMODE=verify-full"* ]] || fail "PGSSLMODE ambient tidak diganti: $line"
}

assert_order() {
  local previous=0 line pattern
  for pattern in "$@"; do
    line=$(grep -n -F -- "$pattern" "$CASE_DIR/log" | head -n 1 || true)
    [[ -n "$line" ]] || fail "urutan tidak menemukan: $pattern"
    line=${line%%:*}
    (( line > previous )) || fail "urutan salah pada: $pattern"
    previous=$line
  done
}

make_valid_backup() {
  run_backup "$@" > "$CASE_DIR/out" 2> "$CASE_DIR/err" || {
    cat "$CASE_DIR/err" >&2
    fail "pembuatan backup mock gagal"
  }
}

assert_role_rejected() {
  local name=$1 expected=$2
  shift 2
  make_case "$name"
  if run_backup "$@" > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
    fail "role case $name tidak ditolak"
  fi
  assert_no_markers
  assert_no_log 'QUIESCE'
  assert_no_log 'PGDUMP'
  if ! grep -F -- "$expected" "$CASE_DIR/err" >/dev/null; then
    cat "$CASE_DIR/err" >&2
    fail "role case $name tidak mempunyai pesan: $expected"
  fi
  pass "$name ditolak sebelum quiesce"
}

# Semua implementasi yang disentuh harus bebas dari ketergantungan daemon lama.
if grep -nEi 'docker|SupplementaryGroups|BACKUP_CONTAINER|RESTORE_CONTAINER' \
  "$BACKUP_SCRIPT" "$RESTORE_SCRIPT" "$WATCHDOG_SCRIPT" \
  "$REPO_ROOT"/deploy/systemd/flowcbt-backup*.service \
  "$REPO_ROOT"/deploy/systemd/flowcbt-watchdog*.service; then
  fail "ketergantungan daemon/group lama masih ada"
fi
pass "static privilege scan"

grep -F 'WITH RECURSIVE' "$BACKUP_SCRIPT" >/dev/null || fail "recursive role check hilang"
grep -F 'pg_catalog.pg_auth_members' "$BACKUP_SCRIPT" >/dev/null || fail "pg_auth_members check hilang"
grep -F $'  UNION\n  SELECT m.roleid' "$BACKUP_SCRIPT" >/dev/null || \
  fail "recursive membership tidak memakai UNION distinct cycle-safe"
grep -F "WHEN NOT r.rolbypassrls THEN 'bypassrls_required'" "$BACKUP_SCRIPT" >/dev/null || \
  fail "BYPASSRLS tidak wajib pada target"
grep -F 'has_table_privilege' "$BACKUP_SCRIPT" >/dev/null || fail "ACL tabel tidak diperiksa"
grep -F 'has_column_privilege' "$BACKUP_SCRIPT" >/dev/null || fail "ACL kolom tidak diperiksa"
grep -F 'has_database_privilege' "$BACKUP_SCRIPT" >/dev/null || fail "ACL database tidak diperiksa"
grep -F 'has_schema_privilege' "$BACKUP_SCRIPT" >/dev/null || fail "ACL schema tidak diperiksa"
grep -F 'aclexplode' "$BACKUP_SCRIPT" >/dev/null || fail "ACL PUBLIC tidak memakai aclexplode"
grep -F 'a.grantee = 0::oid' "$BACKUP_SCRIPT" >/dev/null || fail "grantee PUBLIC (OID 0) tidak diperiksa"
grep -F 'user_columns' "$BACKUP_SCRIPT" >/dev/null || fail "pemeriksaan kolom tidak memakai seluruh user schema"
if grep -nF "c.nspname = 'public'" "$BACKUP_SCRIPT"; then
  fail "write ACL masih dibatasi pada schema public"
fi
if grep -nE "has_(database|schema|table|column|sequence)_privilege\\('PUBLIC'" "$BACKUP_SCRIPT"; then
  fail "PUBLIC tidak boleh dikirim sebagai nama role ke has_*_privilege"
fi
grep -F 'backup_reverse_membership' "$BACKUP_SCRIPT" >/dev/null || fail "reverse membership check hilang"
grep -F 'JOIN reverse_closure AS rc ON rc.oid = m.roleid' "$BACKUP_SCRIPT" >/dev/null || \
  fail "reverse closure tidak traverse dari parent ke member"
grep -F 'SELECT m.member' "$BACKUP_SCRIPT" >/dev/null || fail "reverse closure tidak membaca member"
pass "static full-read role SQL scan"

# Remote TLS negatif adalah regression tersendiri; harness loopback verify-full
# sebelumnya bukan negative proof untuk kebijakan ini.
for mode in disable require verify-ca; do
  make_case "tls-backup-reject-$mode"
  if run_backup DB_SSLMODE="$mode" > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
    fail "backup remote DB_SSLMODE=$mode tidak ditolak"
  fi
  grep -F 'DB non-loopback wajib DB_SSLMODE=verify-full' "$CASE_DIR/err" >/dev/null || \
    fail "pesan TLS remote backup tidak jelas untuk $mode"
  assert_no_db_access
  [[ ! -e "$CASE_DIR/backup.lock" ]] || fail "TLS invalid membuat lock backup"
done
pass "backup menolak disable/require/verify-ca remote sebelum side effect"

make_case tls-backup-rootcert-empty
if run_backup DB_SSLROOTCERT= > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "backup remote verify-full tanpa DB_SSLROOTCERT tidak ditolak"
fi
grep -F 'DB_SSLROOTCERT eksplisit dan readable' "$CASE_DIR/err" >/dev/null || \
  fail "DB_SSLROOTCERT kosong tidak mempunyai pesan yang jelas"
assert_no_db_access
[[ ! -e "$CASE_DIR/backup.lock" ]] || fail "root CA kosong membuat lock backup"

make_case tls-backup-rootcert-missing
if run_backup DB_SSLROOTCERT="$CASE_DIR/missing-ca.crt" > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "backup remote dengan root CA hilang tidak ditolak"
fi
grep -F 'regular file readable' "$CASE_DIR/err" >/dev/null || \
  fail "root CA hilang tidak mempunyai pesan yang jelas"
assert_no_db_access

make_case tls-backup-rootcert-not-regular
if run_backup DB_SSLROOTCERT="$CASE_DIR" > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "backup remote dengan root CA berupa direktori tidak ditolak"
fi
assert_no_db_access
pass "backup remote verify-full memerlukan root CA regular readable"

make_case tls-backup-loopback-development
run_backup DB_HOST=127.0.0.1 DB_SSLMODE=require DB_SSLROOTCERT= APP_ENV=development \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err" || { cat "$CASE_DIR/err" >&2; fail "loopback development require ditolak"; }
assert_log 'PGDUMP'
assert_log 'SSL=require'
pass "loopback development eksplisit mempertahankan require"

# Sukses dengan seluruh jenis offsite; command menolak marker lokal yang terlalu awal.
make_case success-all-offsite
make_valid_backup BACKUP_OFFSITE_DIR="$CASE_DIR/offsite" \
  BACKUP_OFFSITE_REMOTE=remote:backups BACKUP_OFFSITE_COMMAND="$CASE_DIR/bin/offsite"
assert_log 'backup_role_attributes'
assert_log 'backup_role_membership'
assert_log 'backup_object_acl'
assert_log 'backup_read_coverage'
assert_order 'backup_role_attributes' 'backup_role_membership' \
  'backup_object_acl' 'backup_read_coverage' 'QUIESCE --quiesce-stop'
assert_log 'OFFSITE artifacts'
assert_log 'OFFSITE complete'
assert_log 'RCLONE copyto'
assert_order 'QUIESCE --quiesce-stop' 'PGDUMP' 'OFFSITE artifacts' \
  'QUIESCE --quiesce-start' 'OFFSITE complete'
marker=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.complete' -print -quit)
[[ -n "$marker" && -f "$CASE_DIR/offsite/${marker##*/}" && -f "$CASE_DIR/remote/${marker##*/}" ]] || \
  fail "marker sukses tidak lengkap di lokal/offsite"
grep -F '"offsite": ["dir","rclone","command"]' "$marker" >/dev/null || \
  fail "daftar offsite marker salah"
last_mv=$(grep -F 'MV ' "$CASE_DIR/log" | tail -n 1)
[[ "$last_mv" == *"$CASE_DIR/backups/"* && "$last_mv" == *'.complete'* ]] || \
  fail "rename marker lokal bukan operasi MV terakhir: $last_mv"
pass "marker terakhir dan seluruh offsite sukses"

assert_role_rejected "role-no-bypassrls" \
  "dedicated FULL-READ role dengan BYPASSRLS" MOCK_ROLE_ATTRIBUTES=bypassrls_required
assert_role_rejected "role-application" \
  "flowcbt_app" MOCK_ROLE_ATTRIBUTES=application_role
assert_role_rejected "role-login-required" \
  "LOGIN" MOCK_ROLE_ATTRIBUTES=login_required
assert_role_rejected "role-missing" \
  "tidak ditemukan" MOCK_ROLE_ATTRIBUTES=missing_role
assert_role_rejected "role-privileged-attribute" \
  "privileged_attributes" MOCK_ROLE_ATTRIBUTES=privileged_attributes
assert_role_rejected "role-reserved-name" \
  "reserved_role" MOCK_ROLE_ATTRIBUTES=reserved_role

assert_role_rejected "role-privileged-parent" \
  "privileged_parent|pg_write_all_data" \
  MOCK_ROLE_MEMBERSHIP='privileged_parent|pg_write_all_data'
assert_role_rejected "role-recursive-cycle-parent" \
  "privileged_parent|cycle_admin" \
  MOCK_ROLE_MEMBERSHIP=$'application_membership|flowcbt_app\nprivileged_parent|cycle_admin'
assert_role_rejected "role-application-membership" \
  "application_membership|flowcbt_app" \
  MOCK_ROLE_MEMBERSHIP='application_membership|flowcbt_app'
assert_role_rejected "role-application-bypassrls" \
  "application_bypassrls|flowcbt_app" \
  MOCK_ROLE_MEMBERSHIP='application_bypassrls|flowcbt_app'
assert_role_rejected "role-reverse-direct" \
  "reverse_membership|flowcbt_app" \
  MOCK_REVERSE_MEMBERSHIP='reverse_membership|flowcbt_app'
assert_role_rejected "role-reverse-indirect" \
  "reverse_membership|flowcbt_app" \
  MOCK_REVERSE_MEMBERSHIP=$'reverse_membership|middle_nologin\nreverse_membership|flowcbt_app'
assert_role_rejected "role-reverse-noinherit-set" \
  "reverse_membership|flowcbt_app" \
  MOCK_REVERSE_MEMBERSHIP='reverse_membership|flowcbt_app'

assert_role_rejected "role-db-owner" \
  "db_owner|flowcbt" MOCK_OBJECT_ACL='db_owner|flowcbt'
assert_role_rejected "role-db-create" \
  "db_write|CREATE|flowcbt/flowcbt_backup" \
  MOCK_OBJECT_ACL='db_write|CREATE|flowcbt/flowcbt_backup'
assert_role_rejected "role-public-db-create" \
  "public_db_write|CREATE|flowcbt" \
  MOCK_OBJECT_ACL='public_db_write|CREATE|flowcbt'
assert_role_rejected "role-schema-owner" \
  "schema_owner|public" MOCK_OBJECT_ACL='schema_owner|public'
assert_role_rejected "role-schema-create" \
  "schema_write|CREATE|public/flowcbt_backup" \
  MOCK_OBJECT_ACL='schema_write|CREATE|public/flowcbt_backup'
assert_role_rejected "role-public-schema-create" \
  "public_schema_write|CREATE|public" \
  MOCK_OBJECT_ACL='public_schema_write|CREATE|public'
assert_role_rejected "role-table-owner" \
  "table_owner|public.attempt_answers" \
  MOCK_OBJECT_ACL=$'column_write|UPDATE|public.attempt_answers/flowcbt_backup\ntable_owner|public.attempt_answers\ntable_write|UPDATE|public.attempt_answers/flowcbt_backup'

for privilege in INSERT UPDATE DELETE TRUNCATE REFERENCES TRIGGER; do
  assert_role_rejected "role-table-write-$privilege" \
    "table_write|$privilege|public.attempt_answers/flowcbt_backup" \
    MOCK_OBJECT_ACL="table_write|$privilege|public.attempt_answers/flowcbt_backup"
done
assert_role_rejected "role-inherited-table-write" \
  "table_write|INSERT|public.attempt_answers/parent_write" \
  MOCK_OBJECT_ACL='table_write|INSERT|public.attempt_answers/parent_write'
assert_role_rejected "role-set-role-table-write" \
  "table_write|DELETE|public.attempt_answers/set_role_write" \
  MOCK_OBJECT_ACL='table_write|DELETE|public.attempt_answers/set_role_write'
assert_role_rejected "role-public-table-write" \
  "public_table_write|INSERT|public.attempt_answers" \
  MOCK_OBJECT_ACL=$'column_write|INSERT|public.attempt_answers/flowcbt_backup\npublic_table_write|INSERT|public.attempt_answers\ntable_write|INSERT|public.attempt_answers/flowcbt_backup'
assert_role_rejected "role-column-write" \
  "column_write|UPDATE|public.attempt_answers/flowcbt_backup" \
  MOCK_OBJECT_ACL='column_write|UPDATE|public.attempt_answers/flowcbt_backup'
assert_role_rejected "role-public-column-write" \
  "public_column_write|REFERENCES|public.attempt_answers" \
  MOCK_OBJECT_ACL='public_column_write|REFERENCES|public.attempt_answers'
assert_role_rejected "role-sequence-write" \
  "sequence_write|UPDATE|USAGE|public.attempt_seq/flowcbt_backup" \
  MOCK_OBJECT_ACL='sequence_write|UPDATE|USAGE|public.attempt_seq/flowcbt_backup'
assert_role_rejected "role-public-sequence-write" \
  "public_sequence_write|USAGE|public.attempt_seq" \
  MOCK_OBJECT_ACL='public_sequence_write|USAGE|public.attempt_seq'

# Schema non-public harus tetap diperiksa untuk direct, parent, dan PUBLIC grant.
assert_role_rejected "role-nonpublic-table-write" \
  "table_write|UPDATE|tenant_a.attempt_answers/flowcbt_backup" \
  MOCK_OBJECT_ACL='table_write|UPDATE|tenant_a.attempt_answers/flowcbt_backup'
assert_role_rejected "role-nonpublic-parent-table-write" \
  "table_write|INSERT|tenant_a.attempt_answers/parent_write" \
  MOCK_OBJECT_ACL='table_write|INSERT|tenant_a.attempt_answers/parent_write'
assert_role_rejected "role-nonpublic-public-table-write" \
  "public_table_write|INSERT|tenant_a.attempt_answers" \
  MOCK_OBJECT_ACL='public_table_write|INSERT|tenant_a.attempt_answers'
assert_role_rejected "role-nonpublic-column-write" \
  "column_write|UPDATE|tenant_a.attempt_answers/flowcbt_backup" \
  MOCK_OBJECT_ACL='column_write|UPDATE|tenant_a.attempt_answers/flowcbt_backup'
assert_role_rejected "role-nonpublic-parent-column-write" \
  "column_write|REFERENCES|tenant_a.attempt_answers/parent_write" \
  MOCK_OBJECT_ACL='column_write|REFERENCES|tenant_a.attempt_answers/parent_write'
assert_role_rejected "role-nonpublic-public-column-write" \
  "public_column_write|UPDATE|tenant_a.attempt_answers" \
  MOCK_OBJECT_ACL='public_column_write|UPDATE|tenant_a.attempt_answers'
assert_role_rejected "role-nonpublic-sequence-write" \
  "sequence_write|UPDATE|USAGE|tenant_a.attempt_seq/flowcbt_backup" \
  MOCK_OBJECT_ACL='sequence_write|UPDATE|USAGE|tenant_a.attempt_seq/flowcbt_backup'
assert_role_rejected "role-nonpublic-parent-sequence-write" \
  "sequence_write|UPDATE|USAGE|tenant_a.attempt_seq/parent_write" \
  MOCK_OBJECT_ACL='sequence_write|UPDATE|USAGE|tenant_a.attempt_seq/parent_write'
assert_role_rejected "role-nonpublic-public-sequence-write" \
  "public_sequence_write|USAGE|tenant_a.attempt_seq" \
  MOCK_OBJECT_ACL='public_sequence_write|USAGE|tenant_a.attempt_seq'

assert_role_rejected "role-db-connect-missing" \
  "db_connect|flowcbt" MOCK_READ_COVERAGE='db_connect|flowcbt'
assert_role_rejected "role-schema-read-missing" \
  "schema_read|public" MOCK_READ_COVERAGE='schema_read|public'
assert_role_rejected "role-table-read-missing" \
  "table_read|public.attempt_answers" \
  MOCK_READ_COVERAGE='table_read|public.attempt_answers'

# Kegagalan command pada artefak dan pada marker setelah copy harus membersihkan marker.
make_case command-artifact-failure
if run_backup BACKUP_OFFSITE_COMMAND="$CASE_DIR/bin/offsite" FAIL_OFFSITE_PHASE=artifacts \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "offsite artifact failure tidak gagal"
fi
assert_no_markers
assert_log 'QUIESCE --quiesce-start'
assert_log 'OFFSITE cleanup'
pass "command artifact failure membersihkan marker dan resume"

make_case command-marker-failure
if run_backup BACKUP_OFFSITE_COMMAND="$CASE_DIR/bin/offsite" FAIL_OFFSITE_PHASE=complete \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "offsite marker failure tidak gagal"
fi
assert_no_markers
assert_log 'OFFSITE cleanup'
pass "command marker failure menghapus marker remote/lokal"

make_case offsite-tamper
if run_backup BACKUP_OFFSITE_COMMAND="$CASE_DIR/bin/offsite" TAMPER_ARTIFACT=1 \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "artefak yang berubah selama offsite tidak ditolak"
fi
assert_no_markers
assert_log 'QUIESCE --quiesce-start'
pass "perubahan artefak selama offsite membatalkan marker"

# Kegagalan directory dan rclone juga tidak boleh meninggalkan marker.
make_case dir-failure
if run_backup BACKUP_OFFSITE_DIR="$CASE_DIR/offsite" FAIL_DIR=1 \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "offsite dir failure tidak gagal"
fi
assert_no_markers
assert_log 'QUIESCE --quiesce-start'
pass "directory offsite failure fail-closed"

make_case rclone-marker-failure
if run_backup BACKUP_OFFSITE_REMOTE=remote:backups FAIL_RCLONE_MARKER=1 \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "offsite rclone failure tidak gagal"
fi
assert_no_markers
assert_log 'RCLONE deletefile'
pass "rclone marker failure menghapus marker remote"

# Kegagalan dump/media/quiesce tetap memulihkan writer.
make_case dump-failure
if run_backup FAIL_PGDUMP=1 > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "pg_dump failure tidak gagal"
fi
assert_no_markers
assert_order 'QUIESCE --quiesce-stop' 'PGDUMP' 'QUIESCE --quiesce-start'
pass "dump failure resume writer"

make_case media-failure
if run_backup FAIL_TAR=1 > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "media failure tidak gagal"
fi
assert_no_markers
assert_order 'QUIESCE --quiesce-stop' 'TAR' 'QUIESCE --quiesce-start'
pass "media failure resume writer"

make_case quiesce-stop-failure
if run_backup FAIL_QUIESCE_STOP=1 > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "quiesce stop failure tidak gagal"
fi
assert_no_markers
assert_log 'QUIESCE --quiesce-start'
assert_no_log 'PGDUMP'
pass "quiesce stop failure tidak pernah dump"

make_case nested-quiesce
if run_backup FAIL_QUIESCE_STOP=2 > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "nested quiesce tidak gagal"
fi
assert_no_markers
assert_no_log 'QUIESCE --quiesce-start'
assert_no_log 'PGDUMP'
pass "non-owner tidak me-resume quiesce milik proses lain"

make_case resume-retry
if run_backup FAIL_QUIESCE_START_ONCE=1 > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "resume failure tidak boleh menghasilkan backup sukses"
fi
assert_no_markers
[[ -e "$CASE_DIR/start-retried" ]] || fail "resume pertama tidak diuji"
[[ $(grep -c -F 'QUIESCE --quiesce-start' "$CASE_DIR/log") -ge 2 ]] || \
  fail "trap tidak mencoba resume kedua"
pass "resume gagal tetap fail-closed dan diretry oleh trap"

# Helper root: service yang semula inactive tidak boleh dinyalakan.
make_case root-initial-state
cat > "$CASE_DIR/bin/id" <<'EOF'
#!/usr/bin/env bash
if [[ "${1:-}" == -u ]]; then echo 0; else /usr/bin/id "$@"; fi
EOF
cat > "$CASE_DIR/bin/systemctl" <<'EOF'
#!/usr/bin/env bash
printf 'SYSTEMCTL %s\n' "$*" >> "$MOCK_LOG"
cmd=${1:-}
service=${2:-}
case "$cmd" in
  is-active)
    if [[ -f "$SERVICE_DIR/$service.active" ]]; then echo active; exit 0; else echo inactive; exit 3; fi
    ;;
  stop)
    [[ "${FAIL_STOP:-}" != "$service" ]] || exit 55
    rm -f -- "$SERVICE_DIR/$service.active"
    ;;
  start)
    [[ "${FAIL_START:-}" != "$service" ]] || exit 56
    touch "$SERVICE_DIR/$service.active"
    ;;
  *) exit 57 ;;
esac
EOF
chmod +x "$CASE_DIR/bin/id" "$CASE_DIR/bin/systemctl"
touch "$CASE_DIR/services/flowcbt-api.service.active"
run_root_helper() {
  env PATH="$CASE_DIR/bin:$PATH" SYSTEMCTL_BIN="$CASE_DIR/bin/systemctl" \
    SERVICE_DIR="$CASE_DIR/services" MOCK_LOG="$CASE_DIR/log" \
    QUIESCE_STATE_DIR="$CASE_DIR/quiesce" REAL_MV="$REAL_MV" \
    bash "$BACKUP_SCRIPT" --quiesce-stop
}
run_root_helper > "$CASE_DIR/out" 2> "$CASE_DIR/err"
[[ ! -e "$CASE_DIR/services/flowcbt-api.service.active" && ! -e "$CASE_DIR/services/flowcbt-worker.service.active" ]] || \
  fail "stop helper tidak menghentikan writer"
grep -F 'flowcbt-api.service' "$CASE_DIR/quiesce/services.state" >/dev/null || fail "state active hilang"
if grep -F 'flowcbt-worker.service' "$CASE_DIR/quiesce/services.state" >/dev/null; then
  fail "service initially inactive tercatat sebagai active"
fi
env PATH="$CASE_DIR/bin:$PATH" SYSTEMCTL_BIN="$CASE_DIR/bin/systemctl" \
  SERVICE_DIR="$CASE_DIR/services" MOCK_LOG="$CASE_DIR/log" \
  QUIESCE_STATE_DIR="$CASE_DIR/quiesce" REAL_MV="$REAL_MV" \
  bash "$BACKUP_SCRIPT" --quiesce-start >> "$CASE_DIR/out" 2>> "$CASE_DIR/err"
[[ -e "$CASE_DIR/services/flowcbt-api.service.active" && ! -e "$CASE_DIR/services/flowcbt-worker.service.active" ]] || \
  fail "resume mengubah status awal service"
[[ ! -e "$CASE_DIR/quiesce/services.state" ]] || fail "state quiesce tidak dibersihkan"
assert_no_log 'stop flowcbt-worker.service'
assert_no_log 'start flowcbt-worker.service'
pass "quiesce memulihkan hanya service yang semula active"

# Rollback bila stop gagal; state tidak boleh tertinggal setelah writer pulih.
make_case root-stop-rollback
cp "$TMP_ROOT/root-initial-state/bin/id" "$CASE_DIR/bin/id"
cp "$TMP_ROOT/root-initial-state/bin/systemctl" "$CASE_DIR/bin/systemctl"
chmod +x "$CASE_DIR/bin/id" "$CASE_DIR/bin/systemctl"
touch "$CASE_DIR/services/flowcbt-api.service.active" "$CASE_DIR/services/flowcbt-worker.service.active"
if env PATH="$CASE_DIR/bin:$PATH" SYSTEMCTL_BIN="$CASE_DIR/bin/systemctl" \
  SERVICE_DIR="$CASE_DIR/services" MOCK_LOG="$CASE_DIR/log" \
  QUIESCE_STATE_DIR="$CASE_DIR/quiesce" REAL_MV="$REAL_MV" FAIL_STOP=flowcbt-worker.service \
  bash "$BACKUP_SCRIPT" --quiesce-stop > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "stop failure mock tidak gagal"
fi
[[ -e "$CASE_DIR/services/flowcbt-api.service.active" && -e "$CASE_DIR/services/flowcbt-worker.service.active" ]] || \
  fail "rollback tidak memulihkan writer"
[[ ! -e "$CASE_DIR/quiesce/services.state" ]] || fail "state rollback tertinggal"
pass "quiesce stop failure rollback"

# Restore stage sukses dan bukti bahwa cutover tidak dilakukan diam-diam.
make_case restore-success
make_valid_backup
dump=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.sql.gz' -print -quit)
: > "$CASE_DIR/log"
run_restore "$dump" --target-db flowcbt_stage --media-target-dir "$CASE_DIR/stage-media" --yes \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err" || { cat "$CASE_DIR/err" >&2; fail "restore stage gagal"; }
assert_log 'CREATE DATABASE'
assert_log '--single-transaction'
assert_log 'SELECT current_database()'
[[ -f "$CASE_DIR/stage-media/a.txt" ]] || fail "media stage tidak diekstrak"
receipt=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.restored.json' -print -quit)
[[ -n "$receipt" ]] || fail "receipt restore tidak dibuat"
grep -F 'CUTOVER BELUM DILAKUKAN' "$CASE_DIR/out" >/dev/null || fail "cutover tampak dilakukan otomatis"
pass "restore stage terverifikasi tanpa cutover implisit"

make_case restore-media-snapshot
make_valid_backup
dump=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.sql.gz' -print -quit)
media=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.media.tar.gz' -print -quit)
original_media_sha=$(sha256sum "$media")
original_media_sha=${original_media_sha%% *}
: > "$CASE_DIR/log"
TAMPER_MEDIA_DURING_RESTORE=1 run_restore "$dump" --target-db flowcbt_stage \
  --media-target-dir "$CASE_DIR/stage-media" --yes > "$CASE_DIR/out" 2> "$CASE_DIR/err" || {
    cat "$CASE_DIR/err" >&2
    fail "restore dari snapshot media gagal"
  }
grep -F 'media-v1' "$CASE_DIR/stage-media/a.txt" >/dev/null || fail "isi media stage berubah"
receipt=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.restored.json' -print -quit)
grep -F "\"media_sha256\": \"$original_media_sha\"" "$receipt" >/dev/null || \
  fail "receipt tidak memakai SHA snapshot yang diverifikasi"
pass "ekstraksi media memakai snapshot pra-DB saat sumber berubah"

# Media hilang dan hash salah harus gagal sebelum pg_isready maupun psql.
make_case restore-missing-media
make_valid_backup
dump=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.sql.gz' -print -quit)
media=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.media.tar.gz' -print -quit)
rm -f -- "$media"
: > "$CASE_DIR/log"
if run_restore "$dump" --target-db flowcbt_stage --media-target-dir "$CASE_DIR/stage-media" --yes \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "restore media hilang tidak gagal"
fi
assert_no_log 'PSQL'
assert_no_log 'PGISREADY'
pass "media hilang memblokir seluruh akses DB"

make_case restore-bad-media-sha
make_valid_backup
dump=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.sql.gz' -print -quit)
media=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.media.tar.gz' -print -quit)
printf 'tamper\n' >> "$media"
: > "$CASE_DIR/log"
if run_restore "$dump" --target-db flowcbt_stage --media-target-dir "$CASE_DIR/stage-media" --yes \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "restore hash media salah tidak gagal"
fi
assert_no_log 'PSQL'
assert_no_log 'PGISREADY'
pass "hash media salah memblokir seluruh akses DB"

make_case restore-missing-media-sha
make_valid_backup
dump=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.sql.gz' -print -quit)
manifest=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.manifest.json' -print -quit)
complete=${manifest%.manifest.json}.complete
sed -i '/"media_sha256"/d' "$manifest"
new_manifest_sha=$(sha256sum "$manifest")
new_manifest_sha=${new_manifest_sha%% *}
sed -i -E "s/\"manifest_sha256\": \"[0-9a-fA-F]{64}\"/\"manifest_sha256\": \"$new_manifest_sha\"/" "$complete"
: > "$CASE_DIR/log"
if run_restore "$dump" --target-db flowcbt_stage --media-target-dir "$CASE_DIR/stage-media" --yes \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "restore tanpa media_sha256 tidak gagal"
fi
assert_no_log 'PSQL'
assert_no_log 'PGISREADY'
grep -F 'media_sha256 hilang' "$CASE_DIR/err" >/dev/null || fail "kegagalan bukan pada media_sha256 yang hilang"
pass "media_sha256 hilang memblokir seluruh akses DB"

# Target aktif dan opsi in-place lama ditolak sebelum akses DB.
make_case restore-reject-active
make_valid_backup
dump=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.sql.gz' -print -quit)
: > "$CASE_DIR/log"
if run_restore "$dump" --target-db flowcbt --yes > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "restore ke DB aktif tidak ditolak"
fi
assert_no_log 'PSQL'
if run_restore "$dump" --target-db flowcbt_stage --force --yes > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "opsi in-place lama tidak ditolak"
fi
assert_no_log 'PSQL'
pass "restore in-place/aktif ditolak"

# Restore juga fail-closed untuk remote, sebelum manifest/DB digunakan.
make_case restore-tls-remote
make_valid_backup
dump=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.sql.gz' -print -quit)
for mode in disable require verify-ca; do
  : > "$CASE_DIR/log"
  if run_restore_env DB_SSLMODE="$mode" -- "$dump" --target-db flowcbt_stage \
    --media-target-dir "$CASE_DIR/stage-$mode" --yes > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
    fail "restore remote DB_SSLMODE=$mode tidak ditolak"
  fi
  grep -F 'DB non-loopback wajib DB_SSLMODE=verify-full' "$CASE_DIR/err" >/dev/null || \
    fail "pesan TLS remote restore tidak jelas untuk $mode"
  assert_no_db_access
done
pass "restore menolak disable/require/verify-ca remote"

for ca_case in empty missing; do
  : > "$CASE_DIR/log"
  if [[ "$ca_case" == empty ]]; then
    ca_value=""
  else
    ca_value="$CASE_DIR/missing-ca.crt"
  fi
  if run_restore_env DB_SSLROOTCERT="$ca_value" -- "$dump" --target-db flowcbt_stage \
    --media-target-dir "$CASE_DIR/stage-ca-$ca_case" --yes > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
    fail "restore remote dengan root CA $ca_case tidak ditolak"
  fi
  grep -F 'DB_SSLROOTCERT' "$CASE_DIR/err" >/dev/null || fail "pesan root CA restore tidak jelas"
  assert_no_db_access
done
pass "restore remote verify-full memerlukan root CA eksplisit/readable"

make_case restore-tls-loopback
make_valid_backup
dump=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.sql.gz' -print -quit)
: > "$CASE_DIR/log"
run_restore_env DB_HOST=127.0.0.1 DB_SSLMODE=require DB_SSLROOTCERT= APP_ENV=development -- \
  "$dump" --target-db flowcbt_stage --media-target-dir "$CASE_DIR/stage-media" --yes \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err" || { cat "$CASE_DIR/err" >&2; fail "restore loopback development require ditolak"; }
assert_log 'PSQL'
pass "restore loopback development eksplisit mempertahankan require"

assert_media_overlap_rejected() {
  local name=$1 active_rel=$2 target_rel=$3 dump
  make_case "$name"
  make_valid_backup
  dump=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.sql.gz' -print -quit)
  mkdir -p -- "$CASE_DIR/$active_rel"
  : > "$CASE_DIR/log"
  if run_restore_env RESTORE_ACTIVE_MEDIA_DIR="$CASE_DIR/$active_rel" -- \
    "$dump" --target-db flowcbt_stage --media-target-dir "$CASE_DIR/$target_rel" --yes \
    > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
    fail "overlap media $name tidak ditolak"
  fi
  grep -F 'overlap (parent/child)' "$CASE_DIR/err" >/dev/null || {
    cat "$CASE_DIR/err" >&2
    fail "kegagalan $name bukan overlap canonical"
  }
  assert_no_db_access
  pass "$name ditolak sebelum akses DB"
}

assert_media_overlap_rejected restore-media-child active-media active-media/child
assert_media_overlap_rejected restore-media-parent active-media/child active-media
assert_media_overlap_rejected restore-media-equal active-media active-media
assert_media_overlap_rejected restore-media-dotdot active-media active-media/../active-media/child

make_case restore-media-symlink
make_valid_backup
dump=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.sql.gz' -print -quit)
mkdir -p -- "$CASE_DIR/real-active"
ln -s -- "$CASE_DIR/real-active" "$CASE_DIR/active-link"
: > "$CASE_DIR/log"
if run_restore_env RESTORE_ACTIVE_MEDIA_DIR="$CASE_DIR/real-active" -- \
  "$dump" --target-db flowcbt_stage --media-target-dir "$CASE_DIR/active-link/child" --yes \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "overlap media melalui symlink tidak ditolak"
fi
grep -F 'overlap (parent/child)' "$CASE_DIR/err" >/dev/null || fail "symlink overlap tidak terdeteksi"
assert_no_db_access
pass "canonicalisasi symlink tidak melewati overlap media"

make_case restore-media-sibling
make_valid_backup
dump=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.sql.gz' -print -quit)
mkdir -p -- "$CASE_DIR/active-media"
printf 'aktif\n' > "$CASE_DIR/active-media/keep.txt"
: > "$CASE_DIR/log"
run_restore_env RESTORE_ACTIVE_MEDIA_DIR="$CASE_DIR/active-media" -- \
  "$dump" --target-db flowcbt_stage --media-target-dir "$CASE_DIR/active-media-stage" --yes \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err" || { cat "$CASE_DIR/err" >&2; fail "sibling stage media ditolak"; }
assert_log 'PSQL'
[[ -f "$CASE_DIR/active-media-stage/a.txt" ]] || fail "sibling stage media tidak diekstrak"
pass "sibling stage diterima sedangkan parent/child ditolak"

# Watchdog memakai identitas network yang sama dan HTTP health/ready.
make_case watchdog-network
run_watchdog > "$CASE_DIR/out" 2> "$CASE_DIR/err" || { cat "$CASE_DIR/err" >&2; fail "watchdog mock gagal"; }
assert_log 'CURL'
assert_log 'http://127.0.0.1:8080/readyz'
assert_log 'http://127.0.0.1:8080/healthz'
assert_log 'PGISREADY --host=db.example --port=5544 --username=backup_role --dbname=tenant SSL=verify-full'
assert_no_log 'docker'
grep -F 'watchdog status=ok' "$CASE_DIR/status/status" >/dev/null || fail "status watchdog tidak ok"
pass "watchdog HTTP dan pg_isready network"

for mode in disable require verify-ca; do
  make_case "watchdog-tls-reject-$mode"
  if run_watchdog DB_SSLMODE="$mode" > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
    fail "watchdog remote DB_SSLMODE=$mode tidak ditolak"
  fi
  grep -F 'DB non-loopback wajib DB_SSLMODE=verify-full' "$CASE_DIR/err" >/dev/null || \
    fail "pesan TLS remote watchdog tidak jelas untuk $mode"
  assert_no_log 'PGISREADY'
  grep -F 'watchdog status=down:' "$CASE_DIR/status/status" >/dev/null || \
    fail "watchdog TLS invalid tidak menulis status down"
done
pass "watchdog menolak disable/require/verify-ca remote tanpa pg_isready"

make_case watchdog-tls-rootcert-missing
if run_watchdog DB_SSLROOTCERT= > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "watchdog remote tanpa root CA tidak ditolak"
fi
grep -F 'DB_SSLROOTCERT eksplisit dan readable' "$CASE_DIR/err" >/dev/null || \
  fail "pesan root CA watchdog tidak jelas"
assert_no_log 'PGISREADY'

make_case watchdog-tls-loopback
run_watchdog DB_HOST=::1 DB_SSLMODE=verify-ca DB_SSLROOTCERT= APP_ENV=development \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err" || { cat "$CASE_DIR/err" >&2; fail "watchdog loopback verify-ca ditolak"; }
assert_log 'PGISREADY --host=::1'
assert_log 'SSL=verify-ca'
grep -F 'watchdog status=ok' "$CASE_DIR/status/status" >/dev/null || fail "watchdog loopback tidak ok"
pass "watchdog remote root CA wajib dan loopback eksplisit tetap didukung"

# PGPASSFILE memakai kebijakan owner-only yang sama pada ketiga script.
for mode in 0640 0604; do
  make_case "pgpass-backup-reject-$mode"
  printf '*:*:*:*:secret\n' > "$CASE_DIR/pgpass"
  chmod "$mode" "$CASE_DIR/pgpass"
  if run_backup PGPASSFILE="$CASE_DIR/pgpass" > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
    fail "backup PGPASSFILE mode $mode tidak ditolak"
  fi
  grep -F 'PGPASSFILE harus owner-only' "$CASE_DIR/err" >/dev/null || \
    fail "pesan mode PGPASSFILE backup tidak jelas"
  assert_no_db_access
done
pass "backup menolak seluruh group/world bits pada PGPASSFILE"

make_case pgpass-restore-reject-0640
make_valid_backup
dump=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.sql.gz' -print -quit)
printf '*:*:*:*:secret\n' > "$CASE_DIR/pgpass"
chmod 0640 "$CASE_DIR/pgpass"
: > "$CASE_DIR/log"
if run_restore_env PGPASSFILE="$CASE_DIR/pgpass" -- "$dump" --target-db flowcbt_stage \
  --media-target-dir "$CASE_DIR/stage-media" --yes > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "restore PGPASSFILE mode 0640 tidak ditolak"
fi
grep -F 'PGPASSFILE harus owner-only' "$CASE_DIR/err" >/dev/null || \
  fail "pesan mode PGPASSFILE restore tidak jelas"
assert_no_db_access
pass "restore menolak PGPASSFILE 0640 sebelum akses DB"

make_case pgpass-watchdog-reject-0640
printf '*:*:*:*:secret\n' > "$CASE_DIR/pgpass"
chmod 0640 "$CASE_DIR/pgpass"
if run_watchdog PGPASSFILE="$CASE_DIR/pgpass" > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "watchdog PGPASSFILE mode 0640 tidak ditolak"
fi
grep -F 'PGPASSFILE harus owner-only' "$CASE_DIR/err" >/dev/null || \
  fail "pesan mode PGPASSFILE watchdog tidak jelas"
assert_no_log 'PGISREADY'
pass "watchdog menolak PGPASSFILE 0640 sebelum pg_isready"

make_case pgpass-owner-only-success
printf '*:*:*:*:secret\n' > "$CASE_DIR/pgpass"
chmod 0600 "$CASE_DIR/pgpass"
make_valid_backup PGPASSFILE="$CASE_DIR/pgpass"
dump=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.sql.gz' -print -quit)
: > "$CASE_DIR/log"
run_restore_env PGPASSFILE="$CASE_DIR/pgpass" -- "$dump" --target-db flowcbt_stage \
  --media-target-dir "$CASE_DIR/stage-media" --yes > "$CASE_DIR/out" 2> "$CASE_DIR/err" || \
  { cat "$CASE_DIR/err" >&2; fail "restore PGPASSFILE 0600 gagal"; }
assert_log 'PSQL'
: > "$CASE_DIR/log"
run_watchdog PGPASSFILE="$CASE_DIR/pgpass" > "$CASE_DIR/out" 2> "$CASE_DIR/err" || \
  { cat "$CASE_DIR/err" >&2; fail "watchdog PGPASSFILE 0600 gagal"; }
assert_log 'PGISREADY'
pass "PGPASSFILE 0600 diterima konsisten oleh backup/restore/watchdog"

# Ambient libpq harus dibersihkan sebelum command DB pertama, sementara
# PGPASSFILE intentional tetap divalidasi dan dipasang persis.
ambient_overrides=(
  PGHOST=ambient-host PGHOSTADDR=ambient-hostaddr PGPORT=1
  PGDATABASE=ambient_db PGUSER=ambient_user PGPASSWORD=ambient-password
  'PGOPTIONS=-c role=ambient_role' PGSERVICE=ambient_service
  PGSERVICEFILE=ambient_service_file PGREQUIRESSL=1
  PGTARGETSESSIONATTRS=read-write PGAPPNAME=ambient-app PGSSLMODE=disable
  PGCONNECT_TIMEOUT=1 PGSSLROOTCERT=ambient-ca PGROLE=ambient_role
  PGLOADBALANCEHOSTS=ambient-host PGDIRECTSSL=1 PGCHANNELBINDING=require
  PGCLIENTENCODING=ambient_encoding
)

make_case ambient-backup
printf '*:*:*:*:secret\n' > "$CASE_DIR/pgpass"
chmod 0600 "$CASE_DIR/pgpass"
run_backup "${ambient_overrides[@]}" PGPASSFILE="$CASE_DIR/pgpass" \
  EXPECT_PGPASSFILE="$CASE_DIR/pgpass" DB_PASSWORD=explicit-password \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err" || { cat "$CASE_DIR/err" >&2; fail "ambient backup gagal"; }
assert_first_pg_env db.example 5433 flowcbt flowcbt_backup flowcbt-backup
pass "backup membersihkan ambient libpq dan memasang PGPASSFILE intentional"

make_case ambient-restore
make_valid_backup
dump=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.sql.gz' -print -quit)
printf '*:*:*:*:secret\n' > "$CASE_DIR/pgpass"
chmod 0600 "$CASE_DIR/pgpass"
: > "$CASE_DIR/log"
: > "$CASE_DIR/log.pgenv"
run_restore_env "${ambient_overrides[@]}" PGPASSFILE="$CASE_DIR/pgpass" \
  EXPECT_PGPASSFILE="$CASE_DIR/pgpass" RESTORE_DB_PASSWORD=explicit-password -- \
  "$dump" --target-db flowcbt_ambient_stage --media-target-dir "$CASE_DIR/stage-media" --yes \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err" || { cat "$CASE_DIR/err" >&2; fail "ambient restore gagal"; }
assert_first_pg_env db.example 5433 postgres flowcbt_admin flowcbt-restore
pass "restore membersihkan ambient libpq dan memasang PGPASSFILE intentional"

make_case ambient-watchdog
printf '*:*:*:*:secret\n' > "$CASE_DIR/pgpass"
chmod 0600 "$CASE_DIR/pgpass"
run_watchdog "${ambient_overrides[@]}" PGPASSFILE="$CASE_DIR/pgpass" \
  EXPECT_PGPASSFILE="$CASE_DIR/pgpass" WATCHDOG_DB_PASSWORD=explicit-password \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err" || { cat "$CASE_DIR/err" >&2; fail "ambient watchdog gagal"; }
assert_first_pg_env db.example 5544 tenant backup_role flowcbt-watchdog
pass "watchdog membersihkan ambient libpq dan memasang PGPASSFILE intentional"

# Manifest media tidak boleh fallback ke overlap-check yang dilewati.
make_case restore-media-required-active
make_valid_backup
dump=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.sql.gz' -print -quit)
: > "$CASE_DIR/log"
: > "$CASE_DIR/log.pgenv"
if run_restore_env RESTORE_ACTIVE_MEDIA_DIR= UPLOAD_DIR= BACKUP_MEDIA_DIR= \
  RESTORE_ALLOW_NO_ACTIVE_MEDIA= -- "$dump" --target-db flowcbt_no_active_stage \
  --media-target-dir "$CASE_DIR/stage-media" --yes > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "restore media tanpa path aktif tidak ditolak"
fi
grep -F 'wajib non-empty dan canonicalizable' "$CASE_DIR/err" >/dev/null || \
  fail "path aktif kosong tidak mempunyai pesan yang jelas"
assert_no_db_access
assert_no_log 'TAR'
[[ ! -e "$CASE_DIR/stage-media" ]] || fail "media diekstrak sebelum path aktif divalidasi"
pass "restore media menolak ketiga path aktif kosong sebelum DB/ekstraksi"

make_case restore-media-explicit-no-active
make_valid_backup
dump=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.sql.gz' -print -quit)
: > "$CASE_DIR/log"
: > "$CASE_DIR/log.pgenv"
run_restore_env RESTORE_ACTIVE_MEDIA_DIR= UPLOAD_DIR= BACKUP_MEDIA_DIR= \
  RESTORE_ALLOW_NO_ACTIVE_MEDIA=1 -- "$dump" --target-db flowcbt_optin_stage \
  --media-target-dir "$CASE_DIR/stage-media" --yes > "$CASE_DIR/out" 2> "$CASE_DIR/err" || \
  { cat "$CASE_DIR/err" >&2; fail "opt-in tanpa media aktif yang eksplisit gagal"; }
assert_log 'PSQL'
[[ -f "$CASE_DIR/stage-media/a.txt" ]] || fail "opt-in media tidak diekstrak"
pass "tanpa media aktif hanya berhasil melalui opt-in eksplisit"

# Invalid watchdog config: status down boleh ditulis, tetapi tidak ada probe/webhook.
make_case watchdog-invalid-no-probes
if run_watchdog DB_SSLMODE=require WATCH_WEBHOOK_URL=http://webhook.invalid \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "watchdog invalid config tidak gagal"
fi
assert_no_log 'CURL'
assert_no_log 'SYSTEMCTL'
assert_no_log 'PGISREADY'
grep -F 'watchdog status=down:' "$CASE_DIR/status/status" >/dev/null || \
  fail "watchdog invalid config tidak menulis status down"
[[ $(grep -c '^MV ' "$CASE_DIR/log") -eq 1 ]] || fail "invalid config mempunyai side effect selain status"
grep -F "$CASE_DIR/status/status" "$CASE_DIR/log" >/dev/null || fail "status file tidak ditulis atomic"
pass "watchdog invalid config hanya menulis status tanpa HTTP/systemctl/webhook"

# Valid config tetap menjalankan probe, lalu webhook dan status secara berurutan.
make_case watchdog-valid-probe-order
if run_watchdog MOCK_SYSTEMCTL_RC=1 WATCH_WEBHOOK_URL=http://webhook.invalid \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "watchdog fixture failure tidak menghasilkan status down"
fi
assert_order 'CURL' 'SYSTEMCTL' 'PGISREADY' 'http://webhook.invalid' 'MV '
grep -F 'watchdog status=down:' "$CASE_DIR/status/status" >/dev/null || \
  fail "watchdog valid probe order tidak menulis down"
pass "watchdog valid config mengurutkan probe/webhook/status"

assert_watchdog_status_failure() {
  local expected_error=$1
  grep -F -- "$expected_error" "$CASE_DIR/err" >/dev/null || {
    cat "$CASE_DIR/err" >&2
    fail "error penulisan status watchdog tidak terlihat: $expected_error"
  }
  if grep -F 'watchdog status=ok' "$CASE_DIR/out" "$CASE_DIR/err" >/dev/null; then
    fail "watchdog mengklaim status=ok setelah penulisan status gagal"
  fi
  if find "$CASE_DIR/status" -name '.watchdog-status.*' -print -quit | grep -q .; then
    fail "temporary status watchdog tidak dibersihkan"
  fi
}

assert_watchdog_old_status() {
  [[ -f "$CASE_DIR/status/status" ]] || fail "status lama watchdog hilang"
  [[ "$(cat "$CASE_DIR/status/status")" == 'watchdog status=old' ]] || \
    fail "status lama watchdog diganti seolah penulisan berhasil"
}

# Kegagalan printf tidak boleh dilanjutkan menjadi chmod/mv/status=ok.
make_case watchdog-status-printf-failure
printf 'watchdog status=old\n' > "$CASE_DIR/status/status"
if (
  # Fungsi dipanggil tidak langsung oleh child Bash melalui export -f. Delegasi
  # format ke builtin diperlukan agar hanya writer status yang diinjeksi gagal.
  # shellcheck disable=SC2317,SC2059
  printf() {
    if [[ "${1:-}" == watchdog\ status=* ]]; then
      echo 'injected printf failure' >&2
      return 75
    fi
    builtin printf "$@"
  }
  export -f printf
  run_watchdog > "$CASE_DIR/out" 2> "$CASE_DIR/err"
); then
  fail "watchdog mengabaikan kegagalan printf status"
fi
grep -F 'injected printf failure' "$CASE_DIR/err" >/dev/null || \
  fail "injeksi printf tidak mencapai writer status"
assert_watchdog_status_failure 'gagal menulis status temporary'
assert_watchdog_old_status
assert_no_log 'MV '
pass "watchdog memeriksa printf dan membersihkan temporary status"

# Kegagalan rename harus nonzero, mempertahankan status lama, dan tetap cleanup.
make_case watchdog-status-mv-failure
printf 'watchdog status=old\n' > "$CASE_DIR/status/status"
if run_watchdog FAIL_MV=1 > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "watchdog mengabaikan kegagalan mv status"
fi
grep -F 'injected mv failure' "$CASE_DIR/err" >/dev/null || \
  fail "injeksi mv tidak mencapai writer status"
assert_log 'MV -fT --'
assert_watchdog_status_failure 'gagal memublikasikan status atomik'
assert_watchdog_old_status
pass "watchdog memeriksa mv dan tidak mengosongkan temporary sebelum rename"

# mv tanpa -T dapat memindahkan temporary ke dalam destination directory dan
# kembali sukses. -T harus menolaknya tanpa mengubah isi destination.
make_case watchdog-status-destination-directory
mkdir -p "$CASE_DIR/status/destination"
printf 'watchdog status=old\n' > "$CASE_DIR/status/destination/old-status"
if run_watchdog WATCHDOG_STATUS_FILE="$CASE_DIR/status/destination" \
  > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
  fail "watchdog menerima destination status berupa direktori"
fi
assert_log 'MV -fT --'
assert_watchdog_status_failure 'gagal memublikasikan status atomik'
[[ -d "$CASE_DIR/status/destination" ]] || fail "destination directory status berubah"
[[ "$(cat "$CASE_DIR/status/destination/old-status")" == 'watchdog status=old' ]] || \
  fail "isi destination directory berubah setelah rename gagal"
[[ $(find "$CASE_DIR/status/destination" -mindepth 1 -maxdepth 1 | wc -l) -eq 1 ]] || \
  fail "temporary status masuk ke destination directory"
pass "watchdog menolak destination direktori dengan mv -fT dan cleanup"

# Matrix numeric-loopback versus DNS/noncanonical pada semua environment.
loopback_hosts=(
  127.0.0.1 127.0.0.2 ::1 localhost localhost. db.example
  127.1 2130706433 0x7f000001 127.000.0.1 0:0:0:0:0:0:0:1
)
loopback_local=(1 1 1 0 0 0 0 0 0 0 0)
MATRIX_ID=0

run_backup_loopback_matrix() {
  local i env host expected
  for i in "${!loopback_hosts[@]}"; do
    host=${loopback_hosts[$i]}
    expected=${loopback_local[$i]}
    for env in development production; do
      MATRIX_ID=$((MATRIX_ID + 1))
      make_case "matrix-backup-$MATRIX_ID"
      if (( expected == 1 )); then
        if ! run_backup DB_HOST="$host" DB_SSLMODE=require DB_SSLROOTCERT= APP_ENV="$env" \
          > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
          cat "$CASE_DIR/err" >&2
          fail "numeric loopback backup ditolak: $host/$env"
        fi
        assert_log 'PGISREADY'
      else
        if run_backup DB_HOST="$host" DB_SSLMODE=require DB_SSLROOTCERT= APP_ENV="$env" \
          > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
          fail "noncanonical/DNS backup diterima: $host/$env"
        fi
        assert_no_db_access
        [[ ! -e "$CASE_DIR/backup.lock" ]] || fail "backup matrix membuat lock sebelum validasi: $host/$env"
      fi
    done
  done
  pass "matrix loopback backup development/production sebelum side effect"
}

run_restore_loopback_matrix() {
  local i env host expected matrix_dump target
  make_case matrix-restore-fixture
  make_valid_backup
  matrix_dump=$(find "$CASE_DIR/backups" -maxdepth 1 -type f -name '*.sql.gz' -print -quit)
  for i in "${!loopback_hosts[@]}"; do
    host=${loopback_hosts[$i]}
    expected=${loopback_local[$i]}
    for env in development production; do
      MATRIX_ID=$((MATRIX_ID + 1))
      make_case "matrix-restore-$MATRIX_ID"
      target="flowcbt_matrix_$MATRIX_ID"
      if (( expected == 1 )); then
        if ! run_restore_env DB_HOST="$host" DB_SSLMODE=require DB_SSLROOTCERT= APP_ENV="$env" -- \
          "$matrix_dump" --target-db "$target" --media-target-dir "$CASE_DIR/stage-media" --yes \
          > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
          cat "$CASE_DIR/err" >&2
          fail "numeric loopback restore ditolak: $host/$env"
        fi
        assert_log 'PSQL'
      else
        if run_restore_env DB_HOST="$host" DB_SSLMODE=require DB_SSLROOTCERT= APP_ENV="$env" -- \
          "$matrix_dump" --target-db "$target" --media-target-dir "$CASE_DIR/stage-media" --yes \
          > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
          fail "noncanonical/DNS restore diterima: $host/$env"
        fi
        assert_no_db_access
        assert_no_log 'TAR'
        [[ ! -e "$CASE_DIR/stage-media" ]] || fail "restore matrix mengekstrak sebelum validasi: $host/$env"
      fi
    done
  done
  pass "matrix loopback restore development/production sebelum side effect"
}

run_watchdog_loopback_matrix() {
  local i env host expected
  for i in "${!loopback_hosts[@]}"; do
    host=${loopback_hosts[$i]}
    expected=${loopback_local[$i]}
    for env in development production; do
      MATRIX_ID=$((MATRIX_ID + 1))
      make_case "matrix-watchdog-$MATRIX_ID"
      if (( expected == 1 )); then
        if ! run_watchdog DB_HOST="$host" DB_SSLMODE=require DB_SSLROOTCERT= APP_ENV="$env" \
          WATCH_WEBHOOK_URL=http://webhook.invalid > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
          cat "$CASE_DIR/err" >&2
          fail "numeric loopback watchdog ditolak: $host/$env"
        fi
        assert_log 'PGISREADY'
        grep -F 'watchdog status=ok' "$CASE_DIR/status/status" >/dev/null || \
          fail "numeric loopback watchdog tidak ok: $host/$env"
      else
        if run_watchdog DB_HOST="$host" DB_SSLMODE=require DB_SSLROOTCERT= APP_ENV="$env" \
          WATCH_WEBHOOK_URL=http://webhook.invalid > "$CASE_DIR/out" 2> "$CASE_DIR/err"; then
          fail "noncanonical/DNS watchdog diterima: $host/$env"
        fi
        assert_no_log 'CURL'
        assert_no_log 'SYSTEMCTL'
        assert_no_log 'PGISREADY'
        grep -F 'watchdog status=down:' "$CASE_DIR/status/status" >/dev/null || \
          fail "watchdog matrix tidak menulis down: $host/$env"
        [[ $(grep -c '^MV ' "$CASE_DIR/log") -eq 1 ]] || \
          fail "watchdog matrix mempunyai probe sebelum validasi: $host/$env"
      fi
    done
  done
  pass "matrix loopback watchdog development/production sebelum probe"
}

run_backup_loopback_matrix
run_restore_loopback_matrix
run_watchdog_loopback_matrix

printf 'ALL BACKUP OPS MOCK TESTS PASSED\n'
