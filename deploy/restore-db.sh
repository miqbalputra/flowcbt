#!/usr/bin/env bash
# Restore FlowCBT ke stage DB/media baru melalui libpq langsung.
#
# Pemakaian:
#   deploy/restore-db.sh <file-backup.sql.gz> --target-db <db_baru> --yes
#   deploy/restore-db.sh <file-backup.sql.gz> --target-db <db_baru> \
#     --media-target-dir <dir_baru> --yes
# Input boleh juga berupa <base>.manifest.json. Manifest dan .complete versi 2
# wajib; backup legacy tanpa keduanya ditolak agar artefak parsial tidak dipakai.
#
# Default TIDAK mengubah DB aktif dan TIDAK menimpa media aktif. Target harus
# baru/kosong, berbeda dari DB sumber/aktif, dan tidak mempunyai koneksi lain.
# Opsi in-place/break-glass lama tidak diterima. Setelah dump dan media stage
# terverifikasi, script membuat receipt dan BERHENTI sebelum cutover.
#
# Controlled cutover adalah operasi terpisah yang wajib diaudit karena topologi
# DB/media eksternal berbeda-beda. Urutan minimumnya: quiesce API/worker dan
# seluruh writer media; buat backup pra-cutover yang complete; rename atau
# drop-recreate DB aktif secara eksplisit; swap direktori media secara atomic
# pada filesystem yang sama; simpan versi lama untuk rollback; baru start writer
# dan verifikasi HTTP/data. Jangan lakukan cutover dari receipt bila stage gagal.
# Downtime/RPO cutover ditentukan oleh prosedur tersebut, bukan oleh restore stage.
# Dump dibuat dengan --no-owner --no-privileges; ownership, grants, dan RLS aplikasi
# wajib diverifikasi sebelum cutover. Receipt bukan bukti kompatibilitas privilege.
#
# Konfigurasi network sama dengan backup/watchdog: DB_HOST, DB_PORT, DB_NAME,
# DB_SSLMODE=require|verify-ca|verify-full, DB_SSLROOTCERT/DB_SSLCERT/DB_SSLKEY,
# DB_CONNECT_TIMEOUT. Non-loopback selalu wajib verify-full dengan DB_SSLROOTCERT
# eksplisit berupa regular file readable; disable/require/verify-ca remote ditolak.
# Hanya numeric loopback kanonik (127/8 dotted-decimal tanpa leading-zero dan ::1)
# yang mendapat exception pada SEMUA environment; localhost/DNS/nonkanonik tidak.
# APP_ENV tidak mengubah keputusan dan disable tetap ditolak. Seluruh PG* ambient
# dibersihkan sebelum validasi; secret legacy ditangkap non-exported lalu dipasang
# eksplisit setelah validasi. RESTORE_DB_USER default flowcbt_admin adalah role admin
# terpisah dari role backup terbatas. RESTORE_DB_PASSWORD_FILE/RESTORE_DB_PASSWORD
# atau DB_PASSWORD_FILE/DB_PASSWORD/PGPASSFILE menyediakan credential. PGPASSFILE
# eksternal harus owner-only (0600/lebih restriktif); semua group/world bits ditolak
# karena libpq mengabaikan file tersebut. PGPASSFILE untuk restore harus mencakup
# maintenance DB dan target (database field '*' dapat dipakai).
# RESTORE_MAINTENANCE_DB default postgres. RESTORE_SOURCE_DB dan RESTORE_ACTIVE_DB
# default DB_NAME; RESTORE_DB_OWNER default RESTORE_DB_USER. Untuk manifest media,
# RESTORE_ACTIVE_MEDIA_DIR/UPLOAD_DIR/BACKUP_MEDIA_DIR wajib non-empty dan
# canonicalizable. Tanpa media aktif hanya RESTORE_ALLOW_NO_ACTIVE_MEDIA=1/true/yes
# yang mengizinkan path kosong; ini opt-in eksplisit, bukan fallback diam-diam.
set -euo pipefail
umask 077

# Bersihkan seluruh PG* ambient sebelum argument/TLS/artefak/DB diproses.
# Secret legacy dan executable override yang disengaja ditangkap non-exported;
# hanya nilai yang divalidasi kemudian boleh dipasang untuk libpq.
FLOWCBT_PGPASSFILE_INPUT=${PGPASSFILE-}
FLOWCBT_PGPASSWORD_INPUT=${PGPASSWORD-}
FLOWCBT_PG_ISREADY_BIN_INPUT=${PG_ISREADY_BIN-}
export -n FLOWCBT_PGPASSFILE_INPUT FLOWCBT_PGPASSWORD_INPUT \
  FLOWCBT_PG_ISREADY_BIN_INPUT
sanitize_libpq_ambient() {
  local name
  local -a pg_names=()
  mapfile -t pg_names < <(compgen -v PG)
  for name in "${pg_names[@]}"; do
    unset "$name"
  done
}
sanitize_libpq_ambient
PG_ISREADY_BIN=${FLOWCBT_PG_ISREADY_BIN_INPUT:-pg_isready}
unset FLOWCBT_PG_ISREADY_BIN_INPUT

FILE=""
TARGET=""
MEDIA_TARGET=""
YES=0
SQL_TMP=""
PGPASS_TMP=""
RECEIPT_TMP=""
TAR_LIST=""
WORK_DIR=""
DUMP_ARCHIVE=""
MEDIA_SNAPSHOT=""
MEDIA_ARCHIVE=""
PSQL_BIN=${PSQL_BIN:-psql}

fail() {
  echo "restore: $*" >&2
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
    [[ "$DB_SSLMODE" != disable ]] || fail "DB_SSLMODE=disable tidak didukung"
  fi
}

# Perbandingan dilakukan pada komponen path sesudah readlink -m, bukan pada
# prefix mentah. Fungsi ini juga menangani root dan sibling dengan benar.
path_is_same_or_within() {
  local path=$1 directory=$2
  if [[ "$directory" == / ]]; then
    [[ "$path" == /* ]]
  else
    [[ "$path" == "$directory" || "$path" == "$directory"/* ]]
  fi
}

media_paths_overlap() {
  path_is_same_or_within "$1" "$2" || path_is_same_or_within "$2" "$1"
}

cleanup() {
  local rc=$?
  trap - EXIT
  set +e
  for artifact in "$SQL_TMP" "$PGPASS_TMP" "$RECEIPT_TMP" "$TAR_LIST"; do
    if [[ -n "$artifact" ]]; then
      rm -f -- "$artifact"
    fi
  done
  if [[ -n "$WORK_DIR" && -d "$WORK_DIR" ]]; then
    rm -rf -- "$WORK_DIR"
  fi
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

usage() {
  cat <<'EOF'
usage: restore-db.sh <file.sql.gz|base.manifest.json> --target-db <db_baru> [--media-target-dir <dir_baru>] [--yes]
  --target-db N       DB stage baru/kosong; wajib dan tidak boleh DB aktif/sumber
  --media-target-dir D stage media baru/kosong; wajib bila manifest menyertakan media
  --yes|-y            konfirmasi non-interaktif untuk automation yang disengaja
  --help|-h           tampilkan bantuan
Restore hanya membuat stage terverifikasi; cutover aktif tidak dilakukan otomatis.
EOF
}

while (( $# > 0 )); do
  case "$1" in
    --target-db)
      (( $# >= 2 )) || fail "--target-db membutuhkan nama database"
      TARGET=$2
      shift 2
      ;;
    --media-target-dir)
      (( $# >= 2 )) || fail "--media-target-dir membutuhkan path"
      MEDIA_TARGET=$2
      shift 2
      ;;
    --yes|-y)
      YES=1
      shift
      ;;
    --help|-h)
      usage
      exit 0
      ;;
    --)
      shift
      while (( $# > 0 )); do
        [[ -z "$FILE" ]] || fail "terlalu banyak file backup"
        FILE=$1
        shift
      done
      ;;
    -*)
      fail "opsi ditolak: $1; restore in-place/non-empty tidak didukung"
      ;;
    *)
      [[ -z "$FILE" ]] || fail "terlalu banyak file backup"
      FILE=$1
      shift
      ;;
  esac
done

[[ -n "$FILE" && -n "$TARGET" ]] || { usage >&2; exit 2; }
[[ "$TARGET" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ && ${#TARGET} -le 63 ]] || \
  fail "nama database target tidak valid atau melebihi 63 byte"
[[ -f "$FILE" && -r "$FILE" && ! -L "$FILE" ]] || \
  fail "input harus regular file readable dan bukan symlink: $FILE"
FILE=$(readlink -f -- "$FILE")

DB_HOST=${DB_HOST:-127.0.0.1}
DB_PORT=${DB_PORT:-5433}
DB_NAME=${DB_NAME:-${BACKUP_DB_NAME:-flowcbt}}
DB_SSLMODE=${DB_SSLMODE:-require}
DB_SSLROOTCERT=${DB_SSLROOTCERT:-}
DB_SSLCERT=${DB_SSLCERT:-}
DB_SSLKEY=${DB_SSLKEY:-}
DB_CONNECT_TIMEOUT=${DB_CONNECT_TIMEOUT:-10}
RESTORE_DB_USER=${RESTORE_DB_USER:-flowcbt_admin}
RESTORE_DB_OWNER=${RESTORE_DB_OWNER:-$RESTORE_DB_USER}
RESTORE_MAINTENANCE_DB=${RESTORE_MAINTENANCE_DB:-postgres}
SOURCE_DB=${RESTORE_SOURCE_DB:-$DB_NAME}
ACTIVE_DB=${RESTORE_ACTIVE_DB:-${PROD_DB:-$DB_NAME}}
ACTIVE_MEDIA_DIR=${RESTORE_ACTIVE_MEDIA_DIR:-${UPLOAD_DIR:-${BACKUP_MEDIA_DIR:-}}}
ACTIVE_MEDIA_CANON=""
RESTORE_ALLOW_NO_ACTIVE=0
for identifier in "$DB_NAME" "$RESTORE_DB_USER" "$RESTORE_DB_OWNER" \
  "$RESTORE_MAINTENANCE_DB" "$SOURCE_DB" "$ACTIVE_DB"; do
  [[ "$identifier" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ && ${#identifier} -le 63 ]] || \
    fail "identitas DB tidak valid atau melebihi 63 byte"
done
[[ "$TARGET" != "$SOURCE_DB" && "$TARGET" != "$ACTIVE_DB" ]] || \
  fail "target tidak boleh sama dengan DB sumber/aktif; buat stage baru"

validate_db_ssl
[[ "$DB_PORT" =~ ^[0-9]+$ ]] || fail "DB_PORT harus angka"
(( 10#$DB_PORT >= 1 && 10#$DB_PORT <= 65535 )) || fail "DB_PORT di luar rentang"
DB_PORT=$((10#$DB_PORT))
[[ "$DB_HOST" =~ ^[A-Za-z0-9._:-]+$ ]] || fail "DB_HOST tidak valid"
[[ "$DB_CONNECT_TIMEOUT" =~ ^[0-9]+$ ]] || fail "DB_CONNECT_TIMEOUT harus angka"
(( 10#$DB_CONNECT_TIMEOUT > 0 )) || fail "DB_CONNECT_TIMEOUT harus positif"
DB_CONNECT_TIMEOUT=$((10#$DB_CONNECT_TIMEOUT))

for command_name in sed grep head readlink sha256sum gzip mktemp tar find stat tr date dirname basename mkdir chmod mv rm cp; do
  command -v "$command_name" >/dev/null 2>&1 || fail "perintah wajib tidak ditemukan: $command_name"
done
command -v "$PSQL_BIN" >/dev/null 2>&1 || fail "psql tidak ditemukan"
command -v "$PG_ISREADY_BIN" >/dev/null 2>&1 || fail "pg_isready tidak ditemukan"

# Parser khusus untuk flat JSON yang dihasilkan backup-db.sh. Nilai string yang
# dihasilkan skrip tidak mengandung escape; field lain diperlakukan sebagai raw.
json_raw() {
  local file=$1 key=$2 line
  local -a matches=()
  mapfile -t matches < <(sed -n -E "s/^[[:space:]]*\"$key\"[[:space:]]*:[[:space:]]*(.*)$/\1/p" "$file")
  (( ${#matches[@]} == 0 )) && return 0
  (( ${#matches[@]} == 1 )) || return 1
  line=${matches[0]}
  line=$(printf '%s' "$line" | sed -E 's/[[:space:]]*,[[:space:]]*$//')
  printf '%s' "$line"
}

json_string() {
  local file=$1 key=$2 raw
  raw=$(json_raw "$file" "$key") || return 1
  [[ ${#raw} -ge 2 && ${raw:0:1} == '"' && ${raw: -1} == '"' ]] || return 1
  raw=${raw#\"}
  raw=${raw%\"}
  printf '%s' "$raw"
}

json_escape() {
  local value=$1
  value=${value//\\/\\\\}
  value=${value//\"/\\\"}
  value=${value//$'\n'/\\n}
  value=${value//$'\r'/\\r}
  printf '%s' "$value"
}

pgpass_escape() {
  local value=$1
  value=${value//\\/\\\\}
  value=${value//:/\\:}
  printf '%s' "$value"
}

setup_db_env() {
  local password_file password mode
  # Jangan biarkan secret ambient mentah mencapai libpq; hanya hasil validasi
  # dari capture non-exported yang boleh dipasang di bawah.
  unset PGPASSFILE PGPASSWORD
  validate_db_ssl
  unset PGHOSTADDR PGOPTIONS PGSERVICE PGSERVICEFILE PGREQUIRESSL PGTARGETSESSIONATTRS
  export PGHOST="$DB_HOST" PGPORT="$DB_PORT" \
    PGDATABASE="$RESTORE_MAINTENANCE_DB" PGUSER="$RESTORE_DB_USER" \
    PGAPPNAME="flowcbt-restore"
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
    [[ "$mode" =~ ^[0-7]+$ ]] || fail "mode PGPASSFILE tidak valid"
    (( (8#$mode & 8#077) == 0 )) || \
      fail "PGPASSFILE harus owner-only (0600 atau lebih restriktif); group/world bits ditolak karena libpq mengabaikannya"
    export PGPASSFILE
    return 0
  fi
  password_file=${RESTORE_DB_PASSWORD_FILE:-${DB_PASSWORD_FILE:-}}
  password=${RESTORE_DB_PASSWORD:-${DB_PASSWORD:-${FLOWCBT_PGPASSWORD_INPUT:-}}}
  if [[ -n "$password_file" ]]; then
    [[ -f "$password_file" && -r "$password_file" && ! -L "$password_file" ]] || \
      fail "RESTORE_DB_PASSWORD_FILE harus regular file readable dan bukan symlink"
    mode=$(stat -c '%a' "$password_file")
    [[ "$mode" =~ ^[0-7]+$ ]] || fail "mode file password tidak valid"
    (( (8#$mode & 4) == 0 )) || fail "file password tidak boleh world-readable"
    password=""
    IFS= read -r password < "$password_file" || [[ -n "$password" ]] || \
      fail "file password kosong"
  fi
  if [[ -n "$password" ]]; then
    PGPASS_TMP=$(mktemp "${TMPDIR:-/tmp}/flowcbt-restore-pgpass.XXXXXX")
    chmod 600 "$PGPASS_TMP"
    # Database '*' diperlukan karena restore memakai maintenance DB dan target.
    # Format: host:port:database:user:password; user tetap eksplisit.
    printf '%s:%s:*:%s:%s\n' \
      "$(pgpass_escape "$DB_HOST")" "$(pgpass_escape "$DB_PORT")" \
      "$(pgpass_escape "$RESTORE_DB_USER")" "$(pgpass_escape "$password")" > "$PGPASS_TMP"
    export PGPASSFILE="$PGPASS_TMP"
    unset PGPASSWORD
  fi
}

# Semua pemeriksaan artefak di bawah selesai sebelum setup_db_env/pg_isready/psql.
INPUT_IS_DUMP=0
case "$FILE" in
  *.sql.gz)
    INPUT_IS_DUMP=1
    BASE=${FILE%.sql.gz}
    MANIFEST="$BASE.manifest.json"
    ;;
  *.manifest.json)
    MANIFEST=$FILE
    BASE=${FILE%.manifest.json}
    ;;
  *)
    fail "input harus .sql.gz atau .manifest.json"
    ;;
esac
[[ -f "$MANIFEST" && -r "$MANIFEST" && ! -L "$MANIFEST" ]] || \
  fail "manifest versi 2 wajib dan harus regular file: $MANIFEST"
MANIFEST=$(readlink -f -- "$MANIFEST")
BASE=${MANIFEST%.manifest.json}
BASE_DIR=$(dirname -- "$MANIFEST")
BASE_NAME=$(basename -- "$BASE")
COMPLETE="$BASE.complete"
[[ -f "$COMPLETE" && -r "$COMPLETE" && ! -L "$COMPLETE" ]] || \
  fail "marker .complete wajib; artefak parsial ditolak"

MARKER_VERSION=$(json_raw "$COMPLETE" marker_version)
MANIFEST_VERSION=$(json_raw "$MANIFEST" manifest_version)
[[ "$MARKER_VERSION" == "2" && "$MANIFEST_VERSION" == "2" ]] || \
  fail "manifest/marker versi 2 wajib"
MANIFEST_UNKNOWN_KEYS=$(sed -n -E 's/^[[:space:]]*"([^"]+)"[[:space:]]*:.*/\1/p' "$MANIFEST" | \
  grep -v -E '^(manifest_version|created_at|database|db_host|db_port|db_user|role_validated|sslmode|consistency|quiesce_mode|quiesce_started_at|dump_file|dump_sha256|media_included|media_file|media_sha256)$' || true)
[[ -z "$MANIFEST_UNKNOWN_KEYS" ]] || fail "field manifest tidak didukung: $MANIFEST_UNKNOWN_KEYS"
MARKER_UNKNOWN_KEYS=$(sed -n -E 's/^[[:space:]]*"([^"]+)"[[:space:]]*:.*/\1/p' "$COMPLETE" | \
  grep -v -E '^(marker_version|manifest_file|manifest_sha256|writers_resumed_at|offsite|completed_at)$' || true)
[[ -z "$MARKER_UNKNOWN_KEYS" ]] || fail "field marker tidak didukung: $MARKER_UNKNOWN_KEYS"
MARKER_MANIFEST=$(json_string "$COMPLETE" manifest_file) || fail "marker tidak memiliki manifest_file"
[[ "$MARKER_MANIFEST" == "${MANIFEST##*/}" ]] || fail "marker menunjuk manifest yang berbeda"
MARKER_MANIFEST_SHA=$(json_string "$COMPLETE" manifest_sha256) || fail "marker tidak memiliki manifest_sha256"
[[ "$MARKER_MANIFEST_SHA" =~ ^[0-9a-fA-F]{64}$ ]] || fail "manifest_sha256 marker tidak valid"
ACTUAL_MANIFEST_SHA=$(sha256sum "$MANIFEST")
ACTUAL_MANIFEST_SHA=${ACTUAL_MANIFEST_SHA%% *}
[[ "${ACTUAL_MANIFEST_SHA,,}" == "${MARKER_MANIFEST_SHA,,}" ]] || \
  fail "SHA-256 manifest tidak cocok dengan marker"
MARKER_RESUMED_RAW=$(json_raw "$COMPLETE" writers_resumed_at)
MARKER_OFFSITE=$(json_raw "$COMPLETE" offsite)
MARKER_COMPLETED=$(json_string "$COMPLETE" completed_at) || fail "marker tidak memiliki completed_at"
[[ -n "$MARKER_RESUMED_RAW" && -n "$MARKER_COMPLETED" ]] || fail "marker tidak lengkap"
[[ "${MARKER_OFFSITE:0:1}" == "[" && "${MARKER_OFFSITE: -1}" == "]" ]] || fail "daftar offsite marker tidak valid"

MANIFEST_DB=$(json_string "$MANIFEST" database) || fail "manifest tidak memiliki database"
[[ "$MANIFEST_DB" == "$SOURCE_DB" ]] || \
  fail "identitas DB sumber manifest '$MANIFEST_DB' tidak cocok dengan '$SOURCE_DB'"
MANIFEST_HOST=$(json_string "$MANIFEST" db_host) || fail "manifest tidak memiliki db_host"
MANIFEST_PORT=$(json_raw "$MANIFEST" db_port)
MANIFEST_USER=$(json_string "$MANIFEST" db_user) || fail "manifest tidak memiliki db_user"
ROLE_VALIDATED=$(json_raw "$MANIFEST" role_validated)
[[ -z "$ROLE_VALIDATED" || "$ROLE_VALIDATED" == "true" ]] || \
  fail "manifest menyatakan validasi role backup gagal"
MANIFEST_SSLMODE=$(json_string "$MANIFEST" sslmode) || fail "manifest tidak memiliki sslmode"
[[ "$MANIFEST_HOST" =~ ^[A-Za-z0-9._:-]+$ ]] || fail "db_host manifest tidak valid"
[[ "$MANIFEST_PORT" =~ ^[0-9]+$ ]] || fail "db_port manifest tidak valid"
(( 10#$MANIFEST_PORT >= 1 && 10#$MANIFEST_PORT <= 65535 )) || fail "db_port manifest di luar rentang"
[[ "$MANIFEST_USER" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ && ${#MANIFEST_USER} -le 63 ]] || \
  fail "db_user manifest tidak valid"
case "$MANIFEST_SSLMODE" in require|verify-ca|verify-full) ;; *) fail "sslmode manifest tidak aman" ;; esac
CONSISTENCY=$(json_string "$MANIFEST" consistency) || fail "manifest tidak memiliki consistency"
QUIESCE_MODE=$(json_string "$MANIFEST" quiesce_mode) || fail "manifest tidak memiliki quiesce_mode"
QUIESCE_STARTED_RAW=$(json_raw "$MANIFEST" quiesce_started_at)
[[ -n "$QUIESCE_STARTED_RAW" ]] || fail "quiesce_started_at manifest hilang"

DUMP_NAME=$(json_string "$MANIFEST" dump_file) || fail "manifest tidak memiliki dump_file"
DUMP_SHA=$(json_string "$MANIFEST" dump_sha256) || fail "manifest tidak memiliki dump_sha256"
[[ "$DUMP_NAME" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]*$ ]] || fail "dump_file tidak aman"
[[ "$DUMP_SHA" =~ ^[0-9a-fA-F]{64}$ ]] || fail "dump_sha256 tidak valid"
MEDIA_INCLUDED=$(json_raw "$MANIFEST" media_included)
[[ "$MEDIA_INCLUDED" == "true" || "$MEDIA_INCLUDED" == "false" ]] || \
  fail "media_included manifest tidak valid"
MEDIA_NAME_RAW=$(json_raw "$MANIFEST" media_file)
MEDIA_SHA_RAW=$(json_raw "$MANIFEST" media_sha256)
MEDIA_NAME=""
MEDIA_SHA=""
if [[ "$MEDIA_INCLUDED" == "true" ]]; then
  MEDIA_NAME=$(json_string "$MANIFEST" media_file) || fail "media_included=true tetapi media_file hilang"
  MEDIA_SHA=$(json_string "$MANIFEST" media_sha256) || fail "media_included=true tetapi media_sha256 hilang"
  [[ "$MEDIA_NAME" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]*$ ]] || fail "media_file tidak aman"
  [[ "$MEDIA_SHA" =~ ^[0-9a-fA-F]{64}$ ]] || fail "media_sha256 tidak valid"
  [[ "$CONSISTENCY" == "db+media-quiesced" && "$QUIESCE_MODE" == "internal-fixed-services" ]] || \
    fail "backup DB+media tidak mempunyai bukti quiesce yang valid"
  [[ "$QUIESCE_STARTED_RAW" == \"*\" && "$MARKER_RESUMED_RAW" == \"*\" ]] || \
    fail "bukti quiesce/resume tidak lengkap"
else
  [[ "$MEDIA_NAME_RAW" == "null" && "$MEDIA_SHA_RAW" == "null" ]] || \
    fail "media_file/media_sha256 harus null bila media tidak disertakan"
  case "$CONSISTENCY" in
    database-only)
      [[ "$QUIESCE_MODE" == "not-required" ]] || fail "mode quiesce DB-only tidak konsisten"
      ;;
    database-quiesced)
      [[ "$QUIESCE_MODE" == "internal-fixed-services" && "$QUIESCE_STARTED_RAW" == \"*\" && \
         "$MARKER_RESUMED_RAW" == \"*\" ]] || fail "bukti quiesce DB tidak lengkap"
      ;;
    *) fail "consistency manifest tidak dikenal" ;;
  esac
fi

# Jangan abaikan field artefak baru yang belum diverifikasi oleh versi ini.
UNKNOWN_ARTIFACTS=$(sed -n -E 's/^[[:space:]]*"([^"]*file)"[[:space:]]*:.*/\1/p' "$MANIFEST" | \
  grep -v -E '^(dump_file|media_file)$' || true)
[[ -z "$UNKNOWN_ARTIFACTS" ]] || fail "artefak manifest tidak didukung: $UNKNOWN_ARTIFACTS"

if (( INPUT_IS_DUMP == 1 )); then
  [[ "${FILE##*/}" == "$DUMP_NAME" ]] || fail "file input tidak sesuai dump_file manifest"
  [[ "$(dirname -- "$FILE")" == "$BASE_DIR" ]] || fail "dump dan manifest harus satu keluarga/direktori"
  DUMP_FILE=$FILE
else
  DUMP_FILE="$BASE_DIR/$DUMP_NAME"
fi
[[ -f "$DUMP_FILE" && -r "$DUMP_FILE" && ! -L "$DUMP_FILE" ]] || \
  fail "dump yang dinyatakan manifest hilang/tidak aman: $DUMP_FILE"
WORK_DIR=$(mktemp -d "${TMPDIR:-/tmp}/flowcbt-restore.XXXXXX")
chmod 700 "$WORK_DIR"
DUMP_ARCHIVE="$WORK_DIR/dump.sql.gz"
cp -- "$DUMP_FILE" "$DUMP_ARCHIVE" || fail "dump tidak dapat disnapshot"
chmod 600 "$DUMP_ARCHIVE"
ACTUAL_DUMP_SHA=$(sha256sum "$DUMP_ARCHIVE")
ACTUAL_DUMP_SHA=${ACTUAL_DUMP_SHA%% *}
[[ "${ACTUAL_DUMP_SHA,,}" == "${DUMP_SHA,,}" ]] || fail "SHA-256 snapshot dump tidak cocok dengan manifest"
gzip -t -- "$DUMP_ARCHIVE" || fail "uji gzip snapshot dump gagal"
SQL_TMP="$WORK_DIR/dump.sql"
gzip -dc -- "$DUMP_ARCHIVE" > "$SQL_TMP"
[[ -s "$SQL_TMP" ]] || fail "dump terdekompresi kosong"

MEDIA_FILE=""
if [[ "$MEDIA_INCLUDED" == "true" ]]; then
  [[ -n "$MEDIA_TARGET" ]] || fail "--media-target-dir wajib untuk backup yang menyertakan media"
  MEDIA_FILE="$BASE_DIR/$MEDIA_NAME"
  [[ -f "$MEDIA_FILE" && -r "$MEDIA_FILE" && ! -L "$MEDIA_FILE" ]] || \
    fail "media yang dinyatakan manifest hilang/tidak aman: $MEDIA_FILE"
  # Bekukan byte sebelum akses DB. Hash/gzip dan ekstraksi hanya memakai
  # snapshot privat, bukan path yang dapat diganti saat restore berlangsung.
  MEDIA_SNAPSHOT="$WORK_DIR/media.tar.gz"
  cp -- "$MEDIA_FILE" "$MEDIA_SNAPSHOT" || fail "media tidak dapat disnapshot"
  chmod 600 "$MEDIA_SNAPSHOT"
  MEDIA_ARCHIVE=$MEDIA_SNAPSHOT
  ACTUAL_MEDIA_SHA=$(sha256sum "$MEDIA_ARCHIVE")
  ACTUAL_MEDIA_SHA=${ACTUAL_MEDIA_SHA%% *}
  [[ "${ACTUAL_MEDIA_SHA,,}" == "${MEDIA_SHA,,}" ]] || fail "SHA-256 snapshot media tidak cocok dengan manifest"
  gzip -t -- "$MEDIA_ARCHIVE" || fail "uji gzip snapshot media gagal"

  # Manifest media tidak boleh diam-diam kehilangan identitas media aktif.
  # Satu-satunya pengecualian adalah opt-in eksplisit untuk operasi yang memang
  # tidak mempunyai media aktif; path yang diberikan tetap wajib canonicalizable.
  restore_opt_in=${RESTORE_ALLOW_NO_ACTIVE_MEDIA:-}
  restore_opt_in=${restore_opt_in,,}
  case "$restore_opt_in" in
    ""|0|false|no) ;;
    1|true|yes) RESTORE_ALLOW_NO_ACTIVE=1 ;;
    *) fail "RESTORE_ALLOW_NO_ACTIVE_MEDIA harus 1/true/yes untuk opt-in tanpa media aktif" ;;
  esac
  if [[ -n "$ACTIVE_MEDIA_DIR" ]]; then
    ACTIVE_MEDIA_CANON=$(readlink -m -- "$ACTIVE_MEDIA_DIR") || \
      fail "direktori media aktif tidak dapat dikanonikasi"
    [[ -n "$ACTIVE_MEDIA_CANON" ]] || fail "direktori media aktif kosong setelah canonicalisasi"
  elif (( RESTORE_ALLOW_NO_ACTIVE == 0 )); then
    fail "RESTORE_ACTIVE_MEDIA_DIR/UPLOAD_DIR/BACKUP_MEDIA_DIR wajib non-empty dan canonicalizable untuk manifest media; gunakan RESTORE_ALLOW_NO_ACTIVE_MEDIA=1 hanya bila memang tidak ada media aktif"
  fi

  [[ "$MEDIA_TARGET" != "/" && ! -L "$MEDIA_TARGET" ]] || fail "media target tidak aman"
  # Canonicalkan keduanya sebelum memeriksa overlap. readlink -m juga aman untuk
  # target/active yang belum ada, selama komponen yang ada tetap diresolve.
  MEDIA_TARGET=$(readlink -m -- "$MEDIA_TARGET") || fail "media target tidak dapat dikanonikasi"
  [[ "$MEDIA_TARGET" != "/" && ! -L "$MEDIA_TARGET" ]] || fail "media target tidak aman setelah canonicalisasi"
  # ACTIVE_MEDIA_CANON kosong hanya boleh terjadi melalui opt-in eksplisit di atas.
  if [[ -n "$ACTIVE_MEDIA_CANON" ]]; then
    if media_paths_overlap "$MEDIA_TARGET" "$ACTIVE_MEDIA_CANON"; then
      fail "media target tidak boleh direktori media aktif atau overlap (parent/child): $MEDIA_TARGET vs $ACTIVE_MEDIA_CANON"
    fi
  fi
  # Pemeriksaan overlap harus mendahului pemeriksaan empty/non-empty agar parent
  # aktif yang berisi child tidak lolos dengan pesan yang menyesatkan.
  if [[ -e "$MEDIA_TARGET" ]]; then
    [[ -d "$MEDIA_TARGET" && ! -L "$MEDIA_TARGET" ]] || fail "media target harus direktori"
    [[ -z "$(find "$MEDIA_TARGET" -mindepth 1 -maxdepth 1 -print -quit)" ]] || \
      fail "media target harus baru/kosong"
  else
    [[ -d "$(dirname -- "$MEDIA_TARGET")" && -w "$(dirname -- "$MEDIA_TARGET")" ]] || \
      fail "parent media target tidak writable"
  fi
  # Preflight isi arsip sebelum DB: tolak traversal, link, dan special file.
  TAR_LIST="$WORK_DIR/media.list"
  tar -tzf "$MEDIA_ARCHIVE" > "$TAR_LIST" || fail "daftar arsip media gagal"
  while IFS= read -r entry || [[ -n "$entry" ]]; do
    [[ -n "$entry" ]] || continue
    case "$entry" in
      /*|..|../*|*/..|*/../*) fail "path traversal dalam arsip media" ;;
    esac
  done < "$TAR_LIST"
  tar -tvzf "$MEDIA_ARCHIVE" > "$TAR_LIST" || fail "verifikasi tipe arsip media gagal"
  while IFS= read -r entry || [[ -n "$entry" ]]; do
    [[ -n "$entry" ]] || continue
    case "${entry:0:1}" in
      -|d) ;;
      *) fail "link/special file dalam arsip media ditolak" ;;
    esac
  done < "$TAR_LIST"
  rm -f -- "$TAR_LIST"
  TAR_LIST=""
else
  [[ -z "$MEDIA_TARGET" ]] || fail "--media-target-dir hanya untuk manifest media_included=true"
fi

RECEIPT="$BASE.$TARGET.restored.json"
[[ ! -e "$RECEIPT" && ! -L "$RECEIPT" ]] || fail "receipt restore sudah ada: $RECEIPT"

# Titik pertama yang boleh mengakses DB: seluruh artefak dan SHA sudah lulus.
setup_db_env
PSQL_COMMON=(--host="$DB_HOST" --port="$DB_PORT" --username="$RESTORE_DB_USER" --no-password)
psql_maintenance() {
  "$PSQL_BIN" "${PSQL_COMMON[@]}" --dbname="$RESTORE_MAINTENANCE_DB" \
    --tuples-only --no-align --quiet --set=ON_ERROR_STOP=1 "$@"
}
psql_target() {
  "$PSQL_BIN" "${PSQL_COMMON[@]}" --dbname="$TARGET" \
    --tuples-only --no-align --quiet --set=ON_ERROR_STOP=1 "$@"
}

"$PG_ISREADY_BIN" --host="$DB_HOST" --port="$DB_PORT" \
  --username="$RESTORE_DB_USER" --dbname="$RESTORE_MAINTENANCE_DB" >/dev/null 2>&1 || \
  fail "DB maintenance tidak ready"
DB_EXISTS=$(psql_maintenance --command="SELECT COUNT(*) FROM pg_catalog.pg_database WHERE datname = '$TARGET';") || \
  fail "tidak dapat memeriksa keberadaan target"
DB_EXISTS=$(printf '%s' "$DB_EXISTS" | tr -d '[:space:]')
[[ "$DB_EXISTS" == "0" || "$DB_EXISTS" == "1" ]] || fail "hasil pemeriksaan target tidak valid"
OBJECT_COUNT=0
ACTIVE_COUNT=0
CLEAN_SQL="SELECT (SELECT COUNT(*) FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname !~ '^pg_') + (SELECT COUNT(*) FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname !~ '^pg_') + (SELECT COUNT(*) FROM pg_catalog.pg_type t JOIN pg_catalog.pg_namespace n ON n.oid=t.typnamespace WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname !~ '^pg_') + (SELECT COUNT(*) FROM pg_catalog.pg_namespace WHERE nspname NOT IN ('pg_catalog','information_schema','public') AND nspname !~ '^pg_') + (SELECT COUNT(*) FROM pg_catalog.pg_extension WHERE extname <> 'plpgsql');"
if [[ "$DB_EXISTS" == "1" ]]; then
  OBJECT_COUNT=$(psql_target --command="$CLEAN_SQL") || fail "tidak dapat memeriksa kebersihan target"
  OBJECT_COUNT=$(printf '%s' "$OBJECT_COUNT" | tr -d '[:space:]')
  [[ "$OBJECT_COUNT" =~ ^[0-9]+$ ]] || fail "hasil pemeriksaan objek tidak valid"
  (( OBJECT_COUNT == 0 )) || fail "target tidak kosong ($OBJECT_COUNT objek); restore in-place ditolak"
  ACTIVE_COUNT=$(psql_target --command="SELECT COUNT(*) FROM pg_stat_activity WHERE datname = '$TARGET' AND pid <> pg_backend_pid();") || \
    fail "tidak dapat memeriksa koneksi target"
  ACTIVE_COUNT=$(printf '%s' "$ACTIVE_COUNT" | tr -d '[:space:]')
  [[ "$ACTIVE_COUNT" =~ ^[0-9]+$ ]] || fail "hasil pemeriksaan koneksi tidak valid"
  (( ACTIVE_COUNT == 0 )) || fail "target masih mempunyai koneksi aktif"
fi

if (( YES == 0 )); then
  [[ -t 0 ]] || fail "konfirmasi interaktif dibutuhkan; gunakan --yes hanya untuk automation yang disengaja"
  printf 'Ketik RESTORE %s untuk membuat stage (bukan cutover): ' "$TARGET" >&2
  IFS= read -r CONFIRMATION || fail "konfirmasi tidak terbaca"
  [[ "$CONFIRMATION" == "RESTORE $TARGET" ]] || fail "frase konfirmasi tidak cocok"
fi

if [[ "$DB_EXISTS" == "0" ]]; then
  CREATE_SQL=$(printf 'CREATE DATABASE "%s" OWNER "%s" TEMPLATE template0;' "$TARGET" "$RESTORE_DB_OWNER")
  psql_maintenance --command="$CREATE_SQL" >/dev/null || fail "CREATE DATABASE target gagal"
fi

echo "restore: memulihkan dump ke stage '$TARGET' melalui $DB_HOST:$DB_PORT"
psql_target --single-transaction < "$SQL_TMP" >/dev/null || \
  fail "psql restore gagal; stage tidak diverifikasi dan jangan dilakukan cutover"
ACTUAL_DB=$(psql_target --command='SELECT current_database();') || fail "verifikasi identitas DB gagal"
ACTUAL_DB=$(printf '%s' "$ACTUAL_DB" | tr -d '[:space:]')
[[ "$ACTUAL_DB" == "$TARGET" ]] || fail "koneksi restore tidak menunjuk target yang diminta"
VERIFY_COUNT=$(psql_target --command="$CLEAN_SQL") || fail "verifikasi objek stage gagal"
VERIFY_COUNT=$(printf '%s' "$VERIFY_COUNT" | tr -d '[:space:]')
[[ "$VERIFY_COUNT" =~ ^[0-9]+$ ]] || fail "hasil verifikasi stage tidak valid"
(( VERIFY_COUNT > 0 )) || fail "stage tidak mempunyai objek user; verifikasi restore gagal"

if [[ "$MEDIA_INCLUDED" == "true" ]]; then
  if [[ ! -d "$MEDIA_TARGET" ]]; then
    mkdir -p -- "$MEDIA_TARGET"
  fi
  chmod 700 "$MEDIA_TARGET"
  tar --no-same-owner --no-same-permissions -xzf "$MEDIA_ARCHIVE" -C "$MEDIA_TARGET" || \
    fail "ekstraksi media stage gagal; jangan dilakukan cutover"
  if [[ -n "$(find "$MEDIA_TARGET" \( -type l -o -type b -o -type c -o -type p -o -type s \) -print -quit)" ]]; then
    fail "media stage mengandung symlink/special file; jangan dilakukan cutover"
  fi
fi

RECEIPT_TMP=$(mktemp "$BASE_DIR/.$BASE_NAME.$TARGET.restored.XXXXXX")
{
  printf '{\n'
  printf '  "receipt_version": 1,\n'
  printf '  "target_db": "%s",\n' "$(json_escape "$TARGET")"
  printf '  "manifest_file": "%s",\n' "$(json_escape "${MANIFEST##*/}")"
  printf '  "manifest_sha256": "%s",\n' "$ACTUAL_MANIFEST_SHA"
  printf '  "dump_sha256": "%s",\n' "$ACTUAL_DUMP_SHA"
  printf '  "media_sha256": '
  if [[ "$MEDIA_INCLUDED" == "true" ]]; then
    printf '"%s",\n' "$ACTUAL_MEDIA_SHA"
  else
    printf 'null,\n'
  fi
  printf '  "media_target": '
  if [[ "$MEDIA_INCLUDED" == "true" ]]; then
    printf '"%s",\n' "$(json_escape "$MEDIA_TARGET")"
  else
    printf 'null,\n'
  fi
  printf '  "verified_at": "%s"\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  printf '}\n'
} > "$RECEIPT_TMP"
chmod 600 "$RECEIPT_TMP"
mv -f -- "$RECEIPT_TMP" "$RECEIPT"
RECEIPT_TMP=""
MEDIA_SUMMARY=""
if [[ "$MEDIA_INCLUDED" == "true" ]]; then
  MEDIA_SUMMARY="; media '$MEDIA_TARGET'"
fi

cat <<EOF
restore stage terverifikasi: DB '$TARGET'$MEDIA_SUMMARY.
receipt: $RECEIPT
CUTOVER BELUM DILAKUKAN. Lakukan controlled cutover terpisah dengan downtime:
  1) quiesce API/worker dan semua writer media memakai helper fixed;
  2) buat backup pra-cutover yang complete dan simpan rollback;
  3) rename/drop-recreate DB aktif secara eksplisit dan atomic-swap media
     pada filesystem yang sama, lalu perbarui DB_NAME/UPLOAD_DIR;
  4) start writer dan verifikasi HTTP health/ready serta data sebelum membuka trafik.
Jangan gunakan stage ini bila salah satu langkah verifikasi di atas gagal.
EOF
