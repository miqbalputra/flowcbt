#!/usr/bin/env bash
# Backup FlowCBT melalui libpq langsung (bukan daemon/container).
#
# Pemakaian manual yang direkomendasikan (setelah unit dan polkit rule dipasang):
#   systemctl start flowcbt-backup.service
# Jangan menjalankan seluruh script dengan sudo. Untuk uji DB-only tanpa writer
# media, BACKUP_INCLUDE_MEDIA=false BACKUP_QUIESCE=disabled deploy/backup-db.sh
# dapat dipakai dengan credential dan SSL yang valid.
#
# Konfigurasi DB yang dipakai bersama backup/watchdog:
#   DB_HOST (default 127.0.0.1), DB_PORT (default 5433),
#   DB_NAME (default flowcbt), DB_USER/BACKUP_DB_USER
#   (default flowcbt_backup), DB_SSLMODE=require|verify-ca|verify-full,
#   DB_SSLROOTCERT, DB_SSLCERT, DB_SSLKEY, DB_CONNECT_TIMEOUT.
# Non-loopback selalu fail-closed: hanya verify-full dengan DB_SSLROOTCERT
# eksplisit berupa regular file readable yang diterima. Hanya numeric loopback
# kanonik (127/8 dotted-decimal tanpa leading-zero dan ::1) yang mempertahankan
# require/verify-ca/verify-full pada SEMUA environment; localhost/DNS/bentuk
# nonkanonik tidak mendapat exception dan disable tetap ditolak. APP_ENV tidak
# mengubah keputusan ini. Seluruh PG* ambient dibersihkan sebelum validasi;
# PGPASSFILE/PGPASSWORD ditangkap non-exported lalu divalidasi/dipasang eksplisit.
# BACKUP_LOCK_FILE default /opt/flowcbt/data/.backup.lock adalah lock bersama
# untuk semua BACKUP_DIR; jangan buat lock berbeda untuk backup yang berbagi writer.
# KONTRAK ROLE BACKUP (sangat sensitif): BACKUP_DB_USER harus role dedicated
# FULL-READ dengan LOGIN dan BYPASSRLS langsung. pg_read_all_data saja tetap
# tunduk pada RLS dan tidak cukup untuk full backup lintas tenant. Jangan memakai
# flowcbt_app (NOBYPASSRLS), superuser aplikasi, --enable-row-security, atau tenant
# kosong. Role wajib non-superuser/CREATEDB/CREATEROLE/replication, non-owner
# DB/schema/tabel, dan tanpa persistent write langsung, inherited, PUBLIC, atau
# SET ROLE (CREATE DB/schema serta hak tabel/kolom/sequence), serta tanpa reverse
# membership yang memungkinkan role lain SET ROLE backup. Validasi memakai parent
# dan reverse recursive pg_auth_members dengan UNION distinct (cycle-safe),
# pemeriksaan ownership/ACL aktual, dan read coverage sebelum quiesce. Default privileges,
# TEMP, dan SECURITY DEFINER tetap diaudit terpisah saat staging.
#
# Kredensial full-read harus terpisah dari aplikasi/restore dan idealnya watchdog,
# disimpan mode 0600 atau secret manager, dirotasi, dan diaudit. Jangan reuse
# password aplikasi. Offsite wajib storage terenkripsi dan access-controlled;
# dir/rclone/command dan credentialnya harus mempunyai kebijakan akses serta audit.
# Kredensial dibaca dari PGPASSFILE, DB_PASSWORD_FILE/BACKUP_DB_PASSWORD_FILE
# (file berisi satu baris password), atau DB_PASSWORD/BACKUP_DB_PASSWORD/PGPASSWORD
# dari EnvironmentFile. PGPASSFILE eksternal wajib owner-only (0600/lebih restriktif);
# group/world bits ditolak karena libpq mengabaikannya. DB_PASSWORD_FILE dibaca script
# lalu disalin ke temporary pgpass mode 0600. Password tidak pernah ditaruh di argv/log.
#
# BACKUP_QUIESCE=auto (default) menghentikan writer bila media disertakan;
# required selalu menghentikan writer; disabled hanya boleh untuk DB-only.
# Writer yang dihentikan adalah flowcbt-worker.service lalu flowcbt-api.service.
# Helper root hanya menerima --quiesce-stop/--quiesce-start dan hanya boleh
# mengelola dua service tersebut. Status active sebelum stop disimpan root-only;
# service yang memang sudah berhenti tidak dinyalakan saat resume.
# QUIESCE_STATE_DIR default /var/lib/flowcbt-backup-quiesce; unit memakai
# StateDirectory root:root mode 0700 dengan path yang sama.
#
# RPO adalah backup dengan marker .complete terakhir yang seluruh offsite-nya
# berhasil. Downtime adalah jendela stop sampai dump+media+manifest dan transfer
# artefak offsite selesai; resume dilakukan sebelum marker dikirim. Jika resume
# gagal backup gagal dan tidak ada marker. Operasi manual harus memastikan tidak
# ada writer media lain di luar API/worker. Unit systemd mempunyai ExecStopPost
# fixed sebagai pemulihan bila proses utama terputus.
#
# Offsite command dipanggil tanpa eval dengan env FLOWCBT_BACKUP_PHASE=artifacts,
# complete, atau cleanup, FLOWCBT_BACKUP_BASE, dan FLOWCBT_BACKUP_MARKER_NAME.
# Fase artifacts/complete menerima path file sebagai argumen. Command wajib
# atomic dan pada fase cleanup menghapus marker remote bernama marker_name;
# kegagalan command membuat backup gagal. Dir/rclone memakai temp+rename/delete.
# Tidak ada transaksi atomik lintas host: trap membersihkan kegagalan normal,
# tetapi SIGKILL/power loss antara marker remote dan rename lokal dapat meninggalkan marker
# remote yatim. Rekonsiliasi BASE/marker dari log dan jalankan fase cleanup
# sebelum retry; jangan menganggap marker remote yatim sebagai bukti commit lokal.
set -euo pipefail
umask 077

# Sanitasi dilakukan sebelum validasi, mkdir, lock, HTTP, atau akses DB.
# PGPASSFILE/PGPASSWORD adalah input secret legacy yang disengaja: simpan
# non-exported, lalu validasi/pasang eksplisit di setup_db_env. Executable
# override juga dikembalikan sebagai konfigurasi script, bukan parameter libpq.
FLOWCBT_PGPASSFILE_INPUT=${PGPASSFILE-}
FLOWCBT_PGPASSWORD_INPUT=${PGPASSWORD-}
FLOWCBT_PG_DUMP_BIN_INPUT=${PG_DUMP_BIN-}
FLOWCBT_PG_ISREADY_BIN_INPUT=${PG_ISREADY_BIN-}
export -n FLOWCBT_PGPASSFILE_INPUT FLOWCBT_PGPASSWORD_INPUT \
  FLOWCBT_PG_DUMP_BIN_INPUT FLOWCBT_PG_ISREADY_BIN_INPUT
sanitize_libpq_ambient() {
  local name
  local -a pg_names=()
  mapfile -t pg_names < <(compgen -v PG)
  for name in "${pg_names[@]}"; do
    unset "$name"
  done
}
sanitize_libpq_ambient
PG_DUMP_BIN=${FLOWCBT_PG_DUMP_BIN_INPUT:-pg_dump}
PG_ISREADY_BIN=${FLOWCBT_PG_ISREADY_BIN_INPUT:-pg_isready}
unset FLOWCBT_PG_DUMP_BIN_INPUT FLOWCBT_PG_ISREADY_BIN_INPUT

QUIESCE_STOP_SERVICES=(flowcbt-worker.service flowcbt-api.service)
QUIESCE_START_SERVICES=(flowcbt-api.service flowcbt-worker.service)
SYSTEMCTL_BIN=${SYSTEMCTL_BIN:-systemctl}
SCRIPT_PATH=$(readlink -f -- "${BASH_SOURCE[0]}")

# Return 0=active, 1=inactive/failed, 2=systemctl error/tidak dapat dipastikan.
quiesce_active_state() {
  local service=$1 output rc=0
  output=$("$SYSTEMCTL_BIN" is-active "$service" 2>/dev/null) || rc=$?
  case "$output" in
    active)
      (( rc == 0 )) && return 0
      ;;
    inactive|failed)
      (( rc != 0 )) && return 1
      ;;
  esac
  return 2
}

quiesce_state_has() {
  local state=$1 service=$2
  grep -F -x -q -- "$service" "$state"
}

# Dipanggil dengan lock helper sudah dipegang. State hanya dihapus setelah
# semua service yang semula active benar-benar active kembali.
quiesce_resume_locked() {
  local state=$1 service rc failed=0
  [[ ! -L "$state" ]] || return 1
  [[ -e "$state" ]] || return 0
  [[ -f "$state" ]] || return 1
  for service in "${QUIESCE_START_SERVICES[@]}"; do
    if quiesce_state_has "$state" "$service"; then
      if ! "$SYSTEMCTL_BIN" start "$service"; then
        echo "quiesce: gagal start $service" >&2
        failed=1
      fi
    fi
  done
  for service in "${QUIESCE_START_SERVICES[@]}"; do
    if quiesce_state_has "$state" "$service"; then
      if quiesce_active_state "$service"; then
        :
      else
        rc=$?
        echo "quiesce: $service belum active setelah start (status $rc)" >&2
        failed=1
      fi
    fi
  done
  if (( failed != 0 )); then
    return 1
  fi
  rm -f -- "$state"
}

quiesce_stop_locked() {
  local state_dir=$1 state=$2 service tmp rc
  if [[ -e "$state" || -L "$state" ]]; then
    echo "quiesce: quiesce lain masih aktif; stop ditolak" >&2
    return 2
  fi
  tmp=$(mktemp "$state_dir/.state.XXXXXX") || return 1
  : > "$tmp"
  for service in "${QUIESCE_STOP_SERVICES[@]}"; do
    if quiesce_active_state "$service"; then
      printf '%s\n' "$service" >> "$tmp"
    else
      rc=$?
      if (( rc != 1 )); then
        echo "quiesce: status $service tidak dapat dipastikan" >&2
        rm -f -- "$tmp"
        return 1
      fi
    fi
  done
  chmod 600 "$tmp"
  if ! mv -f -- "$tmp" "$state"; then
    rm -f -- "$tmp"
    return 1
  fi

  for service in "${QUIESCE_STOP_SERVICES[@]}"; do
    if quiesce_state_has "$state" "$service"; then
      if ! "$SYSTEMCTL_BIN" stop "$service"; then
        echo "quiesce: gagal stop $service; rollback writer" >&2
        quiesce_resume_locked "$state" || echo "quiesce: rollback belum selesai; state dipertahankan" >&2
        return 1
      fi
      if quiesce_active_state "$service"; then
        echo "quiesce: $service masih active; rollback writer" >&2
        quiesce_resume_locked "$state" || echo "quiesce: rollback belum selesai; state dipertahankan" >&2
        return 1
      else
        rc=$?
        if (( rc != 1 )); then
          echo "quiesce: status stop $service tidak dapat dipastikan; rollback" >&2
          quiesce_resume_locked "$state" || echo "quiesce: rollback belum selesai; state dipertahankan" >&2
          return 1
        fi
      fi
    fi
  done
}

quiesce_helper() {
  local action=${1:-} state_dir state rc
  [[ $# -eq 1 ]] || {
    echo "quiesce: hanya satu action fixed yang diterima" >&2
    return 2
  }
  case "$action" in
    --quiesce-stop|--quiesce-start) ;;
    *)
      echo "quiesce: action tidak dikenal" >&2
      return 2
      ;;
  esac
  [[ "$(id -u)" == "0" ]] || {
    echo "quiesce: helper wajib dijalankan sebagai root melalui unit fixed" >&2
    return 1
  }
  for command_name in flock grep mktemp chmod mv rm; do
    command -v "$command_name" >/dev/null 2>&1 || {
      echo "quiesce: perintah tidak ditemukan: $command_name" >&2
      return 1
    }
  done
  command -v "$SYSTEMCTL_BIN" >/dev/null 2>&1 || {
    echo "quiesce: systemctl tidak ditemukan" >&2
    return 1
  }
  state_dir=${QUIESCE_STATE_DIR:-/var/lib/flowcbt-backup-quiesce}
  [[ ! -L "$state_dir" ]] || {
    echo "quiesce: state directory tidak boleh symlink" >&2
    return 1
  }
  mkdir -p -- "$state_dir"
  chmod 700 "$state_dir"
  state="$state_dir/services.state"
  [[ ! -L "$state" ]] || {
    echo "quiesce: state file tidak boleh symlink" >&2
    return 1
  }
  exec 8>>"$state_dir/.lock"
  flock -w 55 -x 8 || {
    echo "quiesce: timeout menunggu lock helper" >&2
    return 1
  }
  case "$action" in
    --quiesce-stop)
      quiesce_stop_locked "$state_dir" "$state"
      rc=$?
      ;;
    --quiesce-start)
      quiesce_resume_locked "$state"
      rc=$?
      ;;
  esac
  return "$rc"
}

fail() {
  echo "backup: $*" >&2
  exit 1
}

# Hanya numeric loopback kanonik yang mendapat exception, pada SEMUA environment;
# APP_ENV tidak dibaca. localhost/DNS/127.1/integer/hex/leading-zero/expanded
# IPv6 diperlakukan remote dan tidak pernah di-resolve untuk mencari pengecualian.
db_host_is_loopback() {
  local host=$1 o1 o2 o3 o4
  local ipv4_re='^127\.([0-9]|[1-9][0-9]{1,2})\.([0-9]|[1-9][0-9]{1,2})\.([0-9]|[1-9][0-9]{1,2})$'
  [[ "$host" == "::1" ]] && return 0
  [[ "$host" =~ $ipv4_re ]] || return 1
  IFS=. read -r o1 o2 o3 o4 <<< "$host"
  (( 10#$o1 == 127 && 10#$o2 <= 255 && 10#$o3 <= 255 && 10#$o4 <= 255 ))
}

validate_db_ssl() {
  case "$DB_SSLMODE" in
    require|verify-ca|verify-full|disable) ;;
    *) fail "DB_SSLMODE tidak valid; gunakan verify-full untuk DB non-loopback" ;;
  esac
  if ! db_host_is_loopback "$DB_HOST"; then
    [[ "$DB_SSLMODE" == verify-full ]] || \
      fail "DB non-loopback wajib DB_SSLMODE=verify-full; disable/require/verify-ca ditolak"
    [[ -n "$DB_SSLROOTCERT" ]] || \
      fail "DB non-loopback verify-full wajib DB_SSLROOTCERT eksplisit dan readable"
    [[ -f "$DB_SSLROOTCERT" && -r "$DB_SSLROOTCERT" ]] || \
      fail "DB_SSLROOTCERT untuk DB non-loopback harus regular file readable: $DB_SSLROOTCERT"
  else
    # Numeric loopback berlaku semua environment; disable tetap ditolak agar
    # konfigurasi tidak pernah diam-diam tanpa TLS.
    [[ "$DB_SSLMODE" != disable ]] || fail "DB_SSLMODE=disable tidak didukung"
  fi
}

validate_identifier() {
  local value=$1 label=$2
  [[ "$value" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ && ${#value} -le 63 ]] || fail "$label tidak valid atau melebihi 63 byte"
}

pgpass_escape() {
  local value=$1
  value=${value//\\/\\\\}
  value=${value//:/\\:}
  printf '%s' "$value"
}

role_psql() {
  psql --host="$DB_HOST" --port="$DB_PORT" \
    --username="$BACKUP_DB_USER" --dbname="$DB_NAME" --no-password \
    --tuples-only --no-align --quiet --set=ON_ERROR_STOP=1 \
    --command="$1"
}

fail_role_violations() {
  local area=$1 result=$2 first="" line rank best_rank=99
  # Owner dan PUBLIC juga muncul pada pemeriksaan hak efektif turunannya.
  # Prioritaskan akar pelanggaran agar pesan tidak hanya menyebut column_write
  # ketika table_owner/public_table_write adalah penyebab sebenarnya.
  while IFS= read -r line; do
    [[ -n "$line" ]] || continue
    case "$line" in
      reverse_membership\|flowcbt_app) rank=0 ;;
      reverse_membership\|*) rank=1 ;;
      db_owner\|*|schema_owner\|*|table_owner\|*) rank=0 ;;
      privileged_parent\|*|application_bypassrls\|*) rank=1 ;;
      public_*) rank=2 ;;
      application_*|privileged_attributes\|*) rank=3 ;;
      *) rank=4 ;;
    esac
    if (( rank < best_rank )); then
      first=$line
      best_rank=$rank
    fi
  done <<< "$result"
  if [[ -n "$first" ]]; then
    fail "$area role backup melanggar kontrak dedicated FULL-READ: $first"
  fi
}

validate_backup_role() {
  local attributes_sql membership_sql reverse_sql object_sql read_sql
  local attributes_result membership_result reverse_result object_result read_result

  # Atribut BYPASSRLS harus dimiliki langsung oleh target, bukan diwarisi.
  attributes_sql=$(cat <<SQL
/* backup_role_attributes */
SELECT COALESCE((
  SELECT CASE
    WHEN r.rolname = 'flowcbt_app' THEN 'application_role'
    WHEN NOT r.rolcanlogin THEN 'login_required'
    WHEN NOT r.rolbypassrls THEN 'bypassrls_required'
    WHEN r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication
      THEN 'privileged_attributes'
    WHEN left(r.rolname, 3) = 'pg_' THEN 'reserved_role'
    ELSE 'ok'
  END
  FROM pg_catalog.pg_roles AS r
  WHERE r.rolname = '$BACKUP_DB_USER'
), 'missing_role');
SQL
)
  attributes_result=$(role_psql "$attributes_sql") || \
    fail "tidak dapat memvalidasi atribut role backup"
  attributes_result=$(printf '%s' "$attributes_result" | tr -d '[:space:]')
  case "$attributes_result" in
    ok) ;;
    bypassrls_required)
      fail "bypassrls_required: BACKUP_DB_USER tanpa BYPASSRLS ditolak: full backup lintas tenant memerlukan dedicated FULL-READ role dengan BYPASSRLS; pg_read_all_data saja tidak cukup"
      ;;
    application_role)
      fail "application_role: flowcbt_app adalah role aplikasi NOBYPASSRLS dan tidak boleh dipakai sebagai backup role"
      ;;
    login_required)
      fail "login_required: BACKUP_DB_USER harus mempunyai LOGIN untuk dedicated FULL-READ backup"
      ;;
    privileged_attributes)
      fail "privileged_attributes: BACKUP_DB_USER tidak boleh SUPERUSER/CREATEDB/CREATEROLE/replication"
      ;;
    reserved_role)
      fail "reserved_role: BACKUP_DB_USER tidak boleh memakai namespace role pg_ yang dicadangkan"
      ;;
    missing_role)
      fail "missing_role: BACKUP_DB_USER tidak ditemukan; buat dedicated FULL-READ role dengan BYPASSRLS"
      ;;
    *)
      fail "respons validasi atribut role backup tidak valid: $attributes_result"
      ;;
  esac

  # Semua edge membership diperlakukan sebagai potensial inheritance/SET ROLE.
  # UNION distinct pada recursive term menghilangkan duplikat dan memutus cycle.
  membership_sql=$(cat <<SQL
/* backup_role_membership */
WITH RECURSIVE
target(oid) AS (
  SELECT r.oid FROM pg_catalog.pg_roles AS r
  WHERE r.rolname = '$BACKUP_DB_USER'
),
role_closure(oid) AS (
  SELECT oid FROM target
  UNION
  SELECT m.roleid
  FROM pg_catalog.pg_auth_members AS m
  JOIN role_closure AS rc ON rc.oid = m.member
),
violations(code, detail) AS (
  SELECT 'privileged_parent', r.rolname
  FROM pg_catalog.pg_roles AS r
  WHERE r.oid IN (SELECT oid FROM role_closure)
    AND r.oid NOT IN (SELECT oid FROM target)
    AND (
      r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication
      OR r.rolbypassrls
      OR (left(r.rolname, 3) = 'pg_' AND r.rolname <> 'pg_read_all_data')
    )
  UNION ALL
  SELECT 'application_membership', r.rolname
  FROM pg_catalog.pg_roles AS r
  WHERE r.oid IN (SELECT oid FROM role_closure)
    AND r.rolname = 'flowcbt_app'
  UNION ALL
  SELECT 'application_bypassrls', r.rolname
  FROM pg_catalog.pg_roles AS r
  WHERE r.rolname = 'flowcbt_app' AND r.rolbypassrls
)
SELECT code, detail FROM violations
ORDER BY code, detail;
SQL
)
  membership_result=$(role_psql "$membership_sql") || \
    fail "tidak dapat memvalidasi membership rekursif role backup"
  fail_role_violations "membership" "$membership_result"

  # Reverse closure: backup -> member -> member ... (m.roleid = parent).
  # Semua reverse member ditolak, termasuk NOINHERIT/NOSET; role BYPASSRLS
  # dedicated tidak boleh dibagikan melalui jalur direct, indirect, atau SET.
  # UNION distinct memutus cycle sama seperti parent closure di atas.
  reverse_sql=$(cat <<SQL
/* backup_reverse_membership */
WITH RECURSIVE
target(oid) AS (
  SELECT r.oid FROM pg_catalog.pg_roles AS r
  WHERE r.rolname = '$BACKUP_DB_USER'
),
reverse_closure(oid) AS (
  SELECT oid FROM target
  UNION
  SELECT m.member
  FROM pg_catalog.pg_auth_members AS m
  JOIN reverse_closure AS rc ON rc.oid = m.roleid
)
SELECT 'reverse_membership', r.rolname
FROM reverse_closure AS rc
JOIN pg_catalog.pg_roles AS r ON r.oid = rc.oid
WHERE rc.oid NOT IN (SELECT oid FROM target)
ORDER BY r.rolname;
SQL
)
  reverse_result=$(role_psql "$reverse_sql") || \
    fail "tidak dapat memvalidasi reverse membership role backup"
  fail_role_violations "reverse membership" "$reverse_result"

  # Ownership dan ACL dievaluasi untuk target serta seluruh parent yang dapat
  # diwarisi/di-SET ROLE. PUBLIC bukan baris pg_roles: periksa ACL aktual dengan
  # aclexplode dan grantee=0::oid (jangan kirim string 'PUBLIC' ke has_*_privilege,
  # yang pada libpq/PostgreSQL dapat dianggap sebagai role yang tidak ada).
  # COALESCE dengan acldefault turut memeriksa ACL bawaan objek yang belum
  # mempunyai ACL eksplisit. Seluruh schema pengguna diperiksa, bukan hanya
  # schema public; kode public_* di bawah berarti grantee PUBLIC, bukan schema.
  object_sql=$(cat <<SQL
/* backup_object_acl */
WITH RECURSIVE
target(oid) AS (
  SELECT r.oid FROM pg_catalog.pg_roles AS r
  WHERE r.rolname = '$BACKUP_DB_USER'
),
role_closure(oid) AS (
  SELECT oid FROM target
  UNION
  SELECT m.roleid
  FROM pg_catalog.pg_auth_members AS m
  JOIN role_closure AS rc ON rc.oid = m.member
),
user_schemas AS (
  SELECT n.oid, n.nspname, n.nspowner, n.nspacl
  FROM pg_catalog.pg_namespace AS n
  WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
    AND n.nspname !~ '^pg_'
),
user_relations AS (
  SELECT c.oid, c.relname, c.relowner, c.relkind, c.relacl, n.nspname
  FROM pg_catalog.pg_class AS c
  JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
  WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
    AND n.nspname !~ '^pg_'
),
user_columns AS (
  SELECT c.oid AS reloid, c.nspname, c.relname, c.relowner,
    a.attnum, a.attacl
  FROM user_relations AS c
  JOIN pg_catalog.pg_attribute AS a ON a.attrelid = c.oid
  WHERE c.relkind IN ('r', 'p', 'f', 'v')
    AND a.attnum > 0 AND NOT a.attisdropped
),
violations(code, detail) AS (
  SELECT 'db_owner', d.datname
  FROM pg_catalog.pg_database AS d
  WHERE d.datdba IN (SELECT oid FROM role_closure)

  UNION ALL
  SELECT 'db_write', 'CREATE|' || d.datname || '/' || r.rolname
  FROM pg_catalog.pg_database AS d
  CROSS JOIN role_closure AS rc
  JOIN pg_catalog.pg_roles AS r ON r.oid = rc.oid
  WHERE d.datname = current_database()
    AND has_database_privilege(rc.oid, d.oid, 'CREATE')

  UNION ALL
  SELECT 'public_db_write', 'CREATE|' || d.datname
  FROM pg_catalog.pg_database AS d
  CROSS JOIN LATERAL aclexplode(
    COALESCE(d.datacl, acldefault('d', d.datdba))
  ) AS a
  WHERE d.datname = current_database()
    AND a.grantee = 0::oid AND a.privilege_type = 'CREATE'

  UNION ALL
  SELECT 'schema_owner', s.nspname
  FROM user_schemas AS s
  WHERE s.nspowner IN (SELECT oid FROM role_closure)

  UNION ALL
  SELECT 'schema_write', 'CREATE|' || s.nspname || '/' || r.rolname
  FROM user_schemas AS s
  CROSS JOIN role_closure AS rc
  JOIN pg_catalog.pg_roles AS r ON r.oid = rc.oid
  WHERE has_schema_privilege(rc.oid, s.oid, 'CREATE')

  UNION ALL
  SELECT 'public_schema_write', 'CREATE|' || s.nspname
  FROM user_schemas AS s
  CROSS JOIN LATERAL aclexplode(
    COALESCE(s.nspacl, acldefault('n', s.nspowner))
  ) AS a
  WHERE a.grantee = 0::oid AND a.privilege_type = 'CREATE'

  UNION ALL
  SELECT 'table_owner', c.nspname || '.' || c.relname
  FROM user_relations AS c
  WHERE c.relowner IN (SELECT oid FROM role_closure)

  UNION ALL
  SELECT 'table_write', p.privilege || '|' || c.nspname || '.' || c.relname || '/' || r.rolname
  FROM user_relations AS c
  CROSS JOIN role_closure AS rc
  JOIN pg_catalog.pg_roles AS r ON r.oid = rc.oid
  CROSS JOIN (VALUES
    ('INSERT'), ('UPDATE'), ('DELETE'),
    ('TRUNCATE'), ('REFERENCES'), ('TRIGGER')
  ) AS p(privilege)
  WHERE c.relkind IN ('r', 'p', 'f', 'v')
    AND has_table_privilege(rc.oid, c.oid, p.privilege)

  UNION ALL
  SELECT 'public_table_write', a.privilege_type || '|' || c.nspname || '.' || c.relname
  FROM user_relations AS c
  CROSS JOIN LATERAL aclexplode(
    COALESCE(c.relacl, acldefault('r', c.relowner))
  ) AS a
  WHERE c.relkind IN ('r', 'p', 'f', 'v')
    AND a.grantee = 0::oid
    AND a.privilege_type IN (
      'INSERT', 'UPDATE', 'DELETE', 'TRUNCATE', 'REFERENCES', 'TRIGGER'
    )

  UNION ALL
  SELECT 'column_write', p.privilege || '|' || c.nspname || '.' || c.relname || '/' || r.rolname
  FROM user_columns AS c
  CROSS JOIN role_closure AS rc
  JOIN pg_catalog.pg_roles AS r ON r.oid = rc.oid
  CROSS JOIN (VALUES ('INSERT'), ('UPDATE'), ('REFERENCES')) AS p(privilege)
  WHERE has_column_privilege(rc.oid, c.reloid, c.attnum, p.privilege)

  UNION ALL
  SELECT 'public_column_write', a.privilege_type || '|' || c.nspname || '.' || c.relname
  FROM user_columns AS c
  CROSS JOIN LATERAL aclexplode(
    COALESCE(c.attacl, acldefault('c', c.relowner))
  ) AS a
  WHERE a.grantee = 0::oid
    AND a.privilege_type IN ('INSERT', 'UPDATE', 'REFERENCES')

  UNION ALL
  SELECT 'sequence_write', 'UPDATE|USAGE|' || c.nspname || '.' || c.relname || '/' || r.rolname
  FROM user_relations AS c
  CROSS JOIN role_closure AS rc
  JOIN pg_catalog.pg_roles AS r ON r.oid = rc.oid
  WHERE c.relkind = 'S'
    AND (
      has_sequence_privilege(rc.oid, c.oid, 'UPDATE')
      OR has_sequence_privilege(rc.oid, c.oid, 'USAGE')
    )

  UNION ALL
  SELECT 'public_sequence_write', a.privilege_type || '|' || c.nspname || '.' || c.relname
  FROM user_relations AS c
  CROSS JOIN LATERAL aclexplode(
    COALESCE(c.relacl, acldefault('s', c.relowner))
  ) AS a
  WHERE c.relkind = 'S'
    AND a.grantee = 0::oid AND a.privilege_type IN ('UPDATE', 'USAGE')
)
SELECT code, detail FROM violations
ORDER BY code, detail;
SQL
)
  object_result=$(role_psql "$object_sql") || \
    fail "tidak dapat memvalidasi ownership dan ACL role backup"
  fail_role_violations "ownership/ACL" "$object_result"

  # BYPASSRLS tidak boleh menutupi role yang tidak mempunyai read coverage.
  # pg_read_all_data dengan USAGE (bukan sekadar SET ROLE) diterima sebagai
  # full-read predefined role; selain itu SELECT/USAGE aktual wajib lengkap.
  read_sql=$(cat <<SQL
/* backup_read_coverage */
WITH
target(oid, all_read) AS (
  SELECT r.oid, pg_has_role(r.oid, 'pg_read_all_data'::name, 'USAGE')
  FROM pg_catalog.pg_roles AS r
  WHERE r.rolname = '$BACKUP_DB_USER'
),
user_schemas AS (
  SELECT n.oid, n.nspname
  FROM pg_catalog.pg_namespace AS n
  WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
    AND n.nspname !~ '^pg_'
),
user_relations AS (
  SELECT c.oid, c.relname, c.relkind, n.nspname
  FROM pg_catalog.pg_class AS c
  JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
  WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
    AND n.nspname !~ '^pg_'
    AND c.relkind IN ('r', 'p', 'f', 'v', 'm', 'S')
),
violations(code, detail) AS (
  SELECT 'db_connect', d.datname
  FROM pg_catalog.pg_database AS d
  CROSS JOIN target AS t
  WHERE d.datname = current_database()
    AND NOT has_database_privilege(t.oid, d.oid, 'CONNECT')

  UNION ALL
  SELECT 'schema_read', s.nspname
  FROM user_schemas AS s
  CROSS JOIN target AS t
  WHERE NOT t.all_read
    AND NOT has_schema_privilege(t.oid, s.oid, 'USAGE')

  UNION ALL
  SELECT 'table_read', c.nspname || '.' || c.relname
  FROM user_relations AS c
  CROSS JOIN target AS t
  WHERE NOT t.all_read
    AND (
      (c.relkind = 'S' AND NOT has_sequence_privilege(t.oid, c.oid, 'SELECT'))
      OR
      (c.relkind <> 'S' AND NOT has_table_privilege(t.oid, c.oid, 'SELECT'))
    )
)
SELECT code, detail FROM violations
ORDER BY code, detail;
SQL
)
  read_result=$(role_psql "$read_sql") || \
    fail "tidak dapat memvalidasi read coverage role backup"
  fail_role_violations "read coverage" "$read_result"
}

# Variabel global yang dibersihkan oleh trap main.
PGPASS_TMP=""
setup_db_env() {
  local password_file password mode
  # Secret ambient sudah ditangkap non-exported di awal; jangan biarkan nilai
  # mentahnya mencapai libpq. Hanya hasil validasi di bawah yang di-export.
  unset PGPASSFILE PGPASSWORD
  validate_db_ssl
  [[ "$DB_PORT" =~ ^[0-9]+$ ]] || fail "DB_PORT harus angka"
  (( 10#$DB_PORT >= 1 && 10#$DB_PORT <= 65535 )) || fail "DB_PORT di luar rentang"
  DB_PORT=$((10#$DB_PORT))
  [[ "$DB_HOST" =~ ^[A-Za-z0-9._:-]+$ ]] || fail "DB_HOST tidak valid (IPv6 tanpa kurung siku)"
  [[ "$DB_CONNECT_TIMEOUT" =~ ^[0-9]+$ ]] || fail "DB_CONNECT_TIMEOUT harus angka"
  (( 10#$DB_CONNECT_TIMEOUT > 0 )) || fail "DB_CONNECT_TIMEOUT harus positif"
  DB_CONNECT_TIMEOUT=$((10#$DB_CONNECT_TIMEOUT))
  validate_identifier "$DB_NAME" "DB_NAME"
  validate_identifier "$BACKUP_DB_USER" "BACKUP_DB_USER"

  # Identitas dan perilaku koneksi hanya berasal dari konfigurasi eksplisit.
  # PGHOSTADDR/PGOPTIONS dan service ambient tidak boleh mengalihkan preflight.
  unset PGHOSTADDR PGOPTIONS PGSERVICE PGSERVICEFILE PGREQUIRESSL PGTARGETSESSIONATTRS
  export PGHOST="$DB_HOST" PGPORT="$DB_PORT" PGDATABASE="$DB_NAME" \
    PGUSER="$BACKUP_DB_USER" PGAPPNAME="flowcbt-backup"
  export PGSSLMODE="$DB_SSLMODE"
  export PGCONNECT_TIMEOUT="$DB_CONNECT_TIMEOUT"
  if [[ -n "$DB_SSLROOTCERT" ]]; then
    export PGSSLROOTCERT="$DB_SSLROOTCERT"
  else
    unset PGSSLROOTCERT
  fi
  if [[ -n "$DB_SSLCERT" ]]; then
    export PGSSLCERT="$DB_SSLCERT"
  else
    unset PGSSLCERT
  fi
  if [[ -n "$DB_SSLKEY" ]]; then
    export PGSSLKEY="$DB_SSLKEY"
  else
    unset PGSSLKEY
  fi

  if [[ -n "$FLOWCBT_PGPASSFILE_INPUT" ]]; then
    # Input disengaja diverifikasi terlebih dahulu, baru dipasang eksplisit.
    PGPASSFILE=$FLOWCBT_PGPASSFILE_INPUT
    [[ -f "$PGPASSFILE" && -r "$PGPASSFILE" && ! -L "$PGPASSFILE" ]] || \
      fail "PGPASSFILE harus regular file readable dan bukan symlink"
    mode=$(stat -c '%a' "$PGPASSFILE")
    [[ "$mode" =~ ^[0-7]+$ ]] || fail "mode PGPASSFILE tidak dapat dibaca"
    (( (8#$mode & 8#077) == 0 )) || \
      fail "PGPASSFILE harus owner-only (0600 atau lebih restriktif); group/world bits ditolak karena libpq mengabaikannya"
    export PGPASSFILE
    return 0
  fi

  password_file=${BACKUP_DB_PASSWORD_FILE:-${DB_PASSWORD_FILE:-}}
  password=${BACKUP_DB_PASSWORD:-${DB_PASSWORD:-${FLOWCBT_PGPASSWORD_INPUT:-}}}
  if [[ -n "$password_file" ]]; then
    [[ -f "$password_file" && -r "$password_file" && ! -L "$password_file" ]] || \
      fail "DB_PASSWORD_FILE harus regular file readable dan bukan symlink"
    mode=$(stat -c '%a' "$password_file")
    [[ "$mode" =~ ^[0-7]+$ ]] || fail "mode DB_PASSWORD_FILE tidak dapat dibaca"
    (( (8#$mode & 4) == 0 )) || fail "DB_PASSWORD_FILE tidak boleh world-readable"
    password=""
    IFS= read -r password < "$password_file" || [[ -n "$password" ]] || \
      fail "DB_PASSWORD_FILE kosong; gunakan PGPASSFILE untuk format pgpass"
  fi
  if [[ -n "$password" ]]; then
    PGPASS_TMP=$(mktemp "${TMPDIR:-/tmp}/flowcbt-backup-pgpass.XXXXXX")
    chmod 600 "$PGPASS_TMP"
    printf '%s:%s:%s:%s:%s\n' \
      "$(pgpass_escape "$DB_HOST")" "$(pgpass_escape "$DB_PORT")" \
      "$(pgpass_escape "$DB_NAME")" "$(pgpass_escape "$BACKUP_DB_USER")" \
      "$(pgpass_escape "$password")" > "$PGPASS_TMP"
    export PGPASSFILE="$PGPASS_TMP"
    unset PGPASSWORD
  fi
}

quiesce_command=()
quiesce_stop() {
  if (( ${#quiesce_command[@]} > 0 )); then
    "${quiesce_command[@]}" --quiesce-stop
  elif [[ "$(id -u)" == "0" ]]; then
    "$SCRIPT_PATH" --quiesce-stop
  else
    # Hanya dua unit fixed ini boleh diizinkan oleh polkit untuk user flowcbt.
    "$SYSTEMCTL_BIN" start flowcbt-backup-quiesce-stop.service
  fi
}

quiesce_start() {
  if (( ${#quiesce_command[@]} > 0 )); then
    "${quiesce_command[@]}" --quiesce-start
  elif [[ "$(id -u)" == "0" ]]; then
    "$SCRIPT_PATH" --quiesce-start
  else
    "$SYSTEMCTL_BIN" start flowcbt-backup-quiesce-start.service
  fi
}

backup_main() {
  # State sengaja global: EXIT trap dapat berjalan setelah fungsi unwind.
  backup_dir=${BACKUP_DIR:-/opt/flowcbt/data/backups}
  backup_lock=${BACKUP_LOCK_FILE:-/opt/flowcbt/data/.backup.lock}
  db_host=${DB_HOST:-127.0.0.1}
  db_port=${DB_PORT:-5433}
  db_name=${DB_NAME:-${BACKUP_DB_NAME:-flowcbt}}
  db_user=${DB_USER:-flowcbt_backup}
  retention=${BACKUP_RETENTION:-14}
  media_dir=${BACKUP_MEDIA_DIR:-${UPLOAD_DIR:-./data/uploads}}
  include_media=${BACKUP_INCLUDE_MEDIA:-auto}
  quiesce_mode=${BACKUP_QUIESCE:-auto}
  offsite_dir=${BACKUP_OFFSITE_DIR:-${OFFSITE_DIR:-}}
  offsite_remote=${BACKUP_OFFSITE_REMOTE:-${OFFSITE_REMOTE:-}}
  offsite_command=${BACKUP_OFFSITE_COMMAND:-${OFFSITE_COMMAND:-}}
  command_name="" stamp="" base="" artifact="" name="" rc=0
  dump_file="" manifest_file="" media_file="" complete_file=""
  dump_tmp="" manifest_tmp="" media_tmp="" complete_tmp="" offsite_tmp=""
  media_included=0 quiesce_active=0 committed=0 offsite_started=0
  quiesce_started_at="" writers_resumed_at=""
  dump_sha="" media_sha="" manifest_sha="" current_sha="" media_special="" created_at="" size="" old_base=""
  offsite_json=""
  artifacts=() offsite_arguments=() old_complete=()
  quiesce_command=()

  # Export hanya variabel konfigurasi; nilai password tidak pernah dicetak.
  DB_HOST=$db_host
  DB_PORT=$db_port
  DB_NAME=$db_name
  DB_USER=$db_user
  BACKUP_DB_USER=${BACKUP_DB_USER:-$db_user}
  DB_SSLMODE=${DB_SSLMODE:-require}
  DB_SSLROOTCERT=${DB_SSLROOTCERT:-}
  DB_SSLCERT=${DB_SSLCERT:-}
  DB_SSLKEY=${DB_SSLKEY:-}
  DB_CONNECT_TIMEOUT=${DB_CONNECT_TIMEOUT:-10}
  export DB_HOST DB_PORT DB_NAME DB_USER BACKUP_DB_USER DB_SSLMODE
  export DB_SSLROOTCERT DB_SSLCERT DB_SSLKEY DB_CONNECT_TIMEOUT

  validate_identifier "$BACKUP_DB_USER" "BACKUP_DB_USER"
  validate_identifier "$DB_NAME" "DB_NAME"
  # Tolak TLS remote yang lemah sebelum mkdir, lock, dump, atau quiesce.
  validate_db_ssl
  [[ "$retention" =~ ^[0-9]+$ ]] || fail "BACKUP_RETENTION harus bilangan bulat"
  retention=$((10#$retention))
  (( retention > 0 )) || fail "BACKUP_RETENTION harus lebih besar dari nol"
  case "$include_media" in
    auto|true|false|1|0|yes|no) ;;
    *) fail "BACKUP_INCLUDE_MEDIA harus auto,true,false (atau 1/0,yes/no)" ;;
  esac
  case "$quiesce_mode" in
    auto|required|disabled) ;;
    *) fail "BACKUP_QUIESCE harus auto, required, atau disabled" ;;
  esac
  if [[ -n "$offsite_command" ]]; then
    read -r -a offsite_arguments <<< "$offsite_command"
    (( ${#offsite_arguments[@]} > 0 )) || fail "BACKUP_OFFSITE_COMMAND kosong"
    command -v "${offsite_arguments[0]}" >/dev/null 2>&1 || \
      fail "offsite command tidak ditemukan: ${offsite_arguments[0]}"
  fi
  if [[ -n "${BACKUP_QUIESCE_COMMAND:-}" ]]; then
    read -r -a quiesce_command <<< "$BACKUP_QUIESCE_COMMAND"
    (( ${#quiesce_command[@]} > 0 )) || fail "BACKUP_QUIESCE_COMMAND kosong"
    command -v "${quiesce_command[0]}" >/dev/null 2>&1 || \
      fail "quiesce command tidak ditemukan: ${quiesce_command[0]}"
  fi

  for command_name in psql gzip sha256sum mktemp flock stat cp mv rm date find sort readlink wc dirname tr cat; do
    command -v "$command_name" >/dev/null 2>&1 || fail "perintah wajib tidak ditemukan: $command_name"
  done
  command -v "$PG_DUMP_BIN" >/dev/null 2>&1 || fail "pg_dump tidak ditemukan: $PG_DUMP_BIN"
  command -v "$PG_ISREADY_BIN" >/dev/null 2>&1 || fail "pg_isready tidak ditemukan: $PG_ISREADY_BIN"
  [[ ! -L "$backup_dir" ]] || fail "BACKUP_DIR tidak boleh symlink"
  mkdir -p -- "$backup_dir"
  chmod 700 "$backup_dir"
  # Lock bersama mencegah manual backup dengan BACKUP_DIR berbeda saling
  # me-resume quiesce milik proses lain. Parent direktori disiapkan operator.
  [[ ! -L "$backup_lock" ]] || fail "BACKUP_LOCK_FILE tidak boleh symlink"
  [[ -d "$(dirname -- "$backup_lock")" && -w "$(dirname -- "$backup_lock")" ]] || \
    fail "parent BACKUP_LOCK_FILE tidak writable"
  exec 9>>"$backup_lock"
  flock -n 9 || fail "backup lain sedang berjalan"

  case "$include_media" in
    true|1|yes)
      [[ -d "$media_dir" ]] || fail "media wajib ada: $media_dir"
      media_included=1
      ;;
    auto)
      if [[ -d "$media_dir" ]]; then
        media_included=1
      else
        echo "backup: media tidak ditemukan; membuat backup DB-only: $media_dir"
      fi
      ;;
    false|0|no) ;;
  esac
  if (( media_included == 1 )); then
    command -v tar >/dev/null 2>&1 || fail "tar dibutuhkan untuk media"
  fi
  if [[ "$quiesce_mode" == "disabled" && "$media_included" == 1 ]]; then
    fail "BACKUP_QUIESCE=disabled tidak aman untuk backup DB+media"
  fi

  if [[ -n "$offsite_dir" ]]; then
    [[ ! -L "$offsite_dir" ]] || fail "BACKUP_OFFSITE_DIR tidak boleh symlink"
    mkdir -p -- "$offsite_dir"
    chmod 700 "$offsite_dir"
    [[ "$(readlink -f "$offsite_dir")" != "$(readlink -f "$backup_dir")" ]] || \
      fail "BACKUP_OFFSITE_DIR tidak boleh sama dengan BACKUP_DIR"
  fi
  if [[ -n "$offsite_remote" ]]; then
    command -v rclone >/dev/null 2>&1 || fail "rclone dibutuhkan untuk offsite remote"
  fi

  stamp=$(date -u +%Y%m%d-%H%M%S)
  base="flowcbt-$stamp"
  if [[ -e "$backup_dir/$base.sql.gz" || -e "$backup_dir/$base.manifest.json" || \
        -e "$backup_dir/$base.media.tar.gz" || -e "$backup_dir/$base.complete" ]]; then
    base="$base-$$"
  fi
  dump_file="$backup_dir/$base.sql.gz"
  manifest_file="$backup_dir/$base.manifest.json"
  media_file="$backup_dir/$base.media.tar.gz"
  complete_file="$backup_dir/$base.complete"
  for artifact in "$dump_file" "$manifest_file" "$media_file" "$complete_file"; do
    [[ ! -e "$artifact" && ! -L "$artifact" ]] || fail "artefak sudah ada: $artifact"
  done

  # State sengaja global agar EXIT trap tetap dapat membersihkan setelah unwind.
  cleanup_markers() {
    local marker_name=${complete_file##*/}
    if ! rm -f -- "$complete_file" "$complete_tmp"; then
      echo "backup: cleanup marker lokal gagal" >&2
      rc=1
    fi
    if (( offsite_started == 1 )); then
      if [[ -n "$offsite_dir" ]]; then
        if ! rm -f -- "$offsite_dir/$marker_name"; then
          echo "backup: cleanup marker directory gagal" >&2
          rc=1
        fi
      fi
      if [[ -n "$offsite_remote" ]]; then
        if ! rclone deletefile "${offsite_remote%/}/$marker_name" >/dev/null 2>&1; then
          echo "backup: cleanup marker rclone GAGAL; marker remote mungkin tertinggal" >&2
          rc=1
        fi
      fi
      if (( ${#offsite_arguments[@]} > 0 )); then
        if ! FLOWCBT_BACKUP_PHASE=cleanup FLOWCBT_BACKUP_BASE="$base" \
          FLOWCBT_BACKUP_MARKER_NAME="$marker_name" \
          "${offsite_arguments[@]}" "$complete_file" >/dev/null 2>&1; then
          echo "backup: cleanup marker command GAGAL; marker remote mungkin tertinggal" >&2
          rc=1
        fi
      fi
    fi
  }

  cleanup() {
    rc=$?
    trap - EXIT
    set +e
    if (( quiesce_active == 1 )); then
      echo "backup: memulihkan writer setelah keluar dari quiesce" >&2
      if quiesce_start; then
        quiesce_active=0
      else
        echo "backup: WRITER BELUM TERPULIH; jalankan unit quiesce-start" >&2
        rc=1
        committed=0
      fi
    fi
    if (( committed == 0 )); then
      cleanup_markers
    fi
    for artifact in "$dump_tmp" "$manifest_tmp" "$media_tmp" "$complete_tmp" "$offsite_tmp" "$PGPASS_TMP"; do
      if [[ -n "$artifact" ]]; then
        rm -f -- "$artifact"
      fi
    done
    exit "$rc"
  }
  trap cleanup EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM

  setup_db_env
  "$PG_ISREADY_BIN" --host="$DB_HOST" --port="$DB_PORT" \
    --username="$BACKUP_DB_USER" --dbname="$DB_NAME" >/dev/null 2>&1 || \
    fail "DB backup tidak ready melalui network"
  validate_backup_role

  if [[ "$quiesce_mode" == "required" || \
        ( "$quiesce_mode" == "auto" && "$media_included" == 1 ) ]]; then
    quiesce_started_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
    quiesce_active=0
    rc=0
    # Tutup race antara helper yang sudah stop dan penetapan status owner.
    trap '' INT TERM
    if quiesce_stop; then
      quiesce_active=1
    else
      rc=$?
      # Status 2 berarti state sudah dimiliki quiesce lain. Jangan pernah
      # me-resume state tersebut dari trap backup yang bukan pemiliknya.
      if [[ "$rc" != 2 ]]; then
        quiesce_active=1
      fi
    fi
    trap 'exit 130' INT
    trap 'exit 143' TERM
    (( rc == 0 )) || fail "quiesce stop gagal; backup dibatalkan"
  fi

  dump_tmp=$(mktemp "$backup_dir/.$base.dump.XXXXXX")
  echo "backup: pg_dump $DB_NAME dari $DB_HOST:$DB_PORT sebagai $BACKUP_DB_USER"
  if ! "$PG_DUMP_BIN" --host="$DB_HOST" --port="$DB_PORT" \
    --username="$BACKUP_DB_USER" --dbname="$DB_NAME" --format=plain \
    --no-owner --no-privileges --no-password | gzip -9 > "$dump_tmp"; then
    fail "pg_dump/gzip gagal; tidak ada marker yang dipublish"
  fi
  chmod 600 "$dump_tmp"
  [[ -s "$dump_tmp" ]] || fail "dump kosong"
  gzip -t "$dump_tmp" || fail "uji gzip dump gagal"

  if (( media_included == 1 )); then
    media_special=$(find "$media_dir" \( -type l -o -type b -o -type c -o -type p -o -type s \) -print -quit) || \
      fail "media tidak dapat diperiksa"
    [[ -z "$media_special" ]] || fail "media mengandung symlink/special file: $media_special"
    media_tmp=$(mktemp "$backup_dir/.$base.media.XXXXXX")
    # API dan worker masih berhenti selama pg_dump DAN tar media.
    tar -C "$media_dir" -czf "$media_tmp" .
    chmod 600 "$media_tmp"
    gzip -t "$media_tmp" || fail "uji gzip media gagal"
  fi

  dump_sha=$(sha256sum "$dump_tmp")
  dump_sha=${dump_sha%% *}
  media_sha=""
  if (( media_included == 1 )); then
    media_sha=$(sha256sum "$media_tmp")
    media_sha=${media_sha%% *}
  fi
  created_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  manifest_tmp=$(mktemp "$backup_dir/.$base.manifest.XXXXXX")
  {
    printf '{\n'
    printf '  "manifest_version": 2,\n'
    printf '  "created_at": "%s",\n' "$created_at"
    printf '  "database": "%s",\n' "$DB_NAME"
    printf '  "db_host": "%s",\n' "$DB_HOST"
    printf '  "db_port": %s,\n' "$DB_PORT"
    printf '  "db_user": "%s",\n' "$BACKUP_DB_USER"
    printf '  "role_validated": true,\n'
    printf '  "sslmode": "%s",\n' "$DB_SSLMODE"
    if (( quiesce_active == 1 )); then
      if (( media_included == 1 )); then
        printf '  "consistency": "db+media-quiesced",\n'
      else
        printf '  "consistency": "database-quiesced",\n'
      fi
      printf '  "quiesce_mode": "internal-fixed-services",\n'
      printf '  "quiesce_started_at": "%s",\n' "$quiesce_started_at"
    else
      printf '  "consistency": "database-only",\n'
      printf '  "quiesce_mode": "not-required",\n'
      printf '  "quiesce_started_at": null,\n'
    fi
    printf '  "dump_file": "%s",\n' "${dump_file##*/}"
    printf '  "dump_sha256": "%s",\n' "$dump_sha"
    if (( media_included == 1 )); then
      printf '  "media_included": true,\n'
      printf '  "media_file": "%s",\n' "${media_file##*/}"
      printf '  "media_sha256": "%s"\n' "$media_sha"
    else
      printf '  "media_included": false,\n'
      printf '  "media_file": null,\n'
      printf '  "media_sha256": null\n'
    fi
    printf '}\n'
  } > "$manifest_tmp"
  chmod 600 "$manifest_tmp"

  # Artefak boleh terlihat untuk forensik, tetapi belum ada .complete.
  mv -f -- "$dump_tmp" "$dump_file"
  dump_tmp=""
  if (( media_included == 1 )); then
    mv -f -- "$media_tmp" "$media_file"
    media_tmp=""
  fi
  mv -f -- "$manifest_tmp" "$manifest_file"
  manifest_tmp=""
  manifest_sha=$(sha256sum "$manifest_file")
  manifest_sha=${manifest_sha%% *}
  artifacts=("$dump_file" "$manifest_file")
  if (( media_included == 1 )); then
    artifacts+=("$media_file")
  fi

  offsite_started=1
  if [[ -n "$offsite_dir" ]]; then
    for artifact in "${artifacts[@]}"; do
      name=${artifact##*/}
      offsite_tmp=$(mktemp "$offsite_dir/.$name.XXXXXX")
      cp -- "$artifact" "$offsite_tmp"
      chmod 600 "$offsite_tmp"
      mv -f -- "$offsite_tmp" "$offsite_dir/$name"
      offsite_tmp=""
    done
  fi
  if [[ -n "$offsite_remote" ]]; then
    for artifact in "${artifacts[@]}"; do
      name=${artifact##*/}
      rclone copyto "$artifact" "${offsite_remote%/}/$name"
    done
  fi
  if (( ${#offsite_arguments[@]} > 0 )); then
    FLOWCBT_BACKUP_PHASE=artifacts FLOWCBT_BACKUP_BASE="$base" \
      FLOWCBT_BACKUP_MARKER_NAME="${complete_file##*/}" \
      "${offsite_arguments[@]}" "${artifacts[@]}"
  fi

  # Offsite command adalah kode eksternal; pastikan ia tidak mengubah artefak
  # lokal setelah upload sebelum kita memberi marker complete.
  current_sha=$(sha256sum "$dump_file")
  current_sha=${current_sha%% *}
  [[ "$current_sha" == "$dump_sha" ]] || fail "dump berubah selama offsite; marker dibatalkan"
  current_sha=$(sha256sum "$manifest_file")
  current_sha=${current_sha%% *}
  [[ "$current_sha" == "$manifest_sha" ]] || fail "manifest berubah selama offsite; marker dibatalkan"
  if (( media_included == 1 )); then
    current_sha=$(sha256sum "$media_file")
    current_sha=${current_sha%% *}
    [[ "$current_sha" == "$media_sha" ]] || fail "media berubah selama offsite; marker dibatalkan"
  fi

  # Semua artefak offsite sudah sukses. Writer dipulihkan sebelum marker;
  # kegagalan resume membatalkan commit dan trap mencoba sekali lagi.
  if (( quiesce_active == 1 )); then
    quiesce_start || fail "resume writer gagal; marker tidak dipublish"
    quiesce_active=0
    writers_resumed_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  fi

  if [[ -n "$offsite_dir" ]]; then
    offsite_json='"dir"'
  fi
  if [[ -n "$offsite_remote" ]]; then
    [[ -z "$offsite_json" ]] || offsite_json+=','
    offsite_json+='"rclone"'
  fi
  if (( ${#offsite_arguments[@]} > 0 )); then
    [[ -z "$offsite_json" ]] || offsite_json+=','
    offsite_json+='"command"'
  fi
  offsite_json="[$offsite_json]"

  complete_tmp=$(mktemp "$backup_dir/.$base.complete.XXXXXX")
  {
    printf '{\n'
    printf '  "marker_version": 2,\n'
    printf '  "manifest_file": "%s",\n' "${manifest_file##*/}"
    printf '  "manifest_sha256": "%s",\n' "$manifest_sha"
    printf '  "writers_resumed_at": '
    if [[ -n "$writers_resumed_at" ]]; then
      printf '"%s",\n' "$writers_resumed_at"
    else
      printf 'null,\n'
    fi
    printf '  "offsite": %s,\n' "$offsite_json"
    printf '  "completed_at": "%s"\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    printf '}\n'
  } > "$complete_tmp"
  chmod 600 "$complete_tmp"

  # Marker remote adalah fase terakhir offsite. Bila salah satu gagal, trap
  # menghapus marker yang sudah terlanjur ada di semua target dan marker lokal.
  if [[ -n "$offsite_dir" ]]; then
    name=${complete_file##*/}
    offsite_tmp=$(mktemp "$offsite_dir/.$name.XXXXXX")
    cp -- "$complete_tmp" "$offsite_tmp"
    chmod 600 "$offsite_tmp"
    mv -f -- "$offsite_tmp" "$offsite_dir/$name"
    offsite_tmp=""
  fi
  if [[ -n "$offsite_remote" ]]; then
    rclone copyto "$complete_tmp" "${offsite_remote%/}/${complete_file##*/}"
  fi
  if (( ${#offsite_arguments[@]} > 0 )); then
    FLOWCBT_BACKUP_PHASE=complete FLOWCBT_BACKUP_BASE="$base" \
      FLOWCBT_BACKUP_MARKER_NAME="${complete_file##*/}" \
      "${offsite_arguments[@]}" "$complete_tmp"
  fi

  # COMMIT LOCAL TERAKHIR: publikasi artefak/offsite selesai sebelum rename ini.
  mv -f -- "$complete_tmp" "$complete_file"
  complete_tmp=""
  committed=1

  # Retensi berjalan setelah commit agar kegagalan commit tidak menghapus RPO
  # lama. Hanya keluarga complete yang disentuh; artefak forensik tanpa marker
  # dibiarkan. Kegagalan retensi tidak membatalkan backup yang sudah valid.
  mapfile -d '' -t old_complete < <(find "$backup_dir" -maxdepth 1 -type f \
    -name 'flowcbt-*.complete' -print0 | sort -z -r)
  for ((rc=retention; rc<${#old_complete[@]}; rc++)); do
    old_base=${old_complete[$rc]%.complete}
    rm -f -- "$old_base.sql.gz" "$old_base.manifest.json" \
      "$old_base.media.tar.gz" "$old_base.complete" || \
      echo "backup: retensi gagal untuk $old_base; artefak lama dipertahankan" >&2
  done

  size=$(wc -c < "$dump_file")
  size=${size//[[:space:]]/}
  echo "backup ok: $dump_file ($size bytes)"
  echo "manifest: $manifest_file"
  if (( media_included == 1 )); then
    echo "media: $media_file"
  fi
  echo "complete: $complete_file"
}

main() {
  case "${1:-}" in
    --quiesce-stop|--quiesce-start)
      quiesce_helper "$@"
      ;;
    "")
      backup_main
      ;;
    --help|-h)
      sed -n '2,45p' "${BASH_SOURCE[0]}"
      ;;
    *)
      echo "usage: backup-db.sh [--quiesce-stop|--quiesce-start]" >&2
      return 2
      ;;
  esac
}

main "$@"
