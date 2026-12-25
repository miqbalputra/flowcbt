#!/usr/bin/env bash
# Watchdog FlowCBT — dipanggil systemd tiap 5 menit.
# Pemeriksaan memakai HTTP health/ready, pg_isready melalui network, dan status
# unit worker sebagai fallback karena worker tidak mempunyai endpoint HTTP.
# Tidak ada pemeriksaan daemon/container; restart tetap dikendalikan systemd.
# DB non-loopback selalu wajib verify-full + DB_SSLROOTCERT regular readable;
# disable/require/verify-ca remote ditolak. Hanya numeric loopback kanonik
# (127/8 dotted-decimal tanpa leading-zero dan ::1) yang mendapat exception pada
# SEMUA environment; localhost/DNS/nonkanonik tidak, dan APP_ENV tidak dibaca.
# Seluruh PG* ambient dibersihkan sebelum validasi; secret legacy ditangkap
# non-exported lalu dipasang eksplisit setelah validasi. PGPASSFILE eksternal
# harus owner-only; group/world bits ditolak konsisten dengan backup/restore.
# Validasi DB/TLS/secret/timeout mendahului HTTP/systemctl/pg_isready/webhook.
# Jika invalid, hanya status file down yang ditulis; tidak ada probe/webhook.
set -uo pipefail
umask 077

# Sanitasi sebelum load/validasi/HTTP/systemctl/webhook/DB. Secret legacy dan
# executable override ditangkap non-exported; env-file tidak boleh menghidupkan
# kembali parameter libpq ambient yang sudah dibersihkan.
FLOWCBT_PGPASSFILE_INPUT=${PGPASSFILE-}
FLOWCBT_PGPASSFILE_SET=${PGPASSFILE+x}
FLOWCBT_PGPASSWORD_INPUT=${PGPASSWORD-}
FLOWCBT_PGPASSWORD_SET=${PGPASSWORD+x}
FLOWCBT_PG_ISREADY_BIN_INPUT=${PG_ISREADY_BIN-}
export -n FLOWCBT_PGPASSFILE_INPUT FLOWCBT_PGPASSFILE_SET \
  FLOWCBT_PGPASSWORD_INPUT FLOWCBT_PGPASSWORD_SET FLOWCBT_PG_ISREADY_BIN_INPUT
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

FAILS=0
LOGS=()
STATUS_TMP=""
PGPASS_TMP=""
ENV_FILE=${FLOWCBT_ENV_FILE:-/opt/flowcbt/flowcbt.env}
CURL_BIN=${CURL_BIN:-curl}
SYSTEMCTL_BIN=${SYSTEMCTL_BIN:-systemctl}

cleanup() {
  if [[ -n "$STATUS_TMP" ]]; then
    rm -f -- "$STATUS_TMP"
  fi
  if [[ -n "$PGPASS_TMP" ]]; then
    rm -f -- "$PGPASS_TMP"
  fi
}
trap cleanup EXIT

# EnvironmentFile tidak pernah di-source. Hanya kunci allowlist yang dibaca;
# nilai environment yang sudah ada menang atas file untuk pemakaian manual.
load_env_file() {
  local line key value
  [[ -r "$ENV_FILE" ]] || return 0
  while IFS= read -r line || [[ -n "$line" ]]; do
    line=${line%$'\r'}
    [[ "$line" == *=* ]] || continue
    key=${line%%=*}
    value=${line#*=}
    case "$key" in
      PGPASSFILE)
        # Proses environment menang atas file; nilai file hanya masuk capture
        # internal dan tidak pernah menjadi PG* ambient setelah sanitasi.
        if [[ -z "$FLOWCBT_PGPASSFILE_SET" ]]; then
          case "$value" in
            \"*\") value=${value:1:${#value}-2} ;;
            \'*\') value=${value:1:${#value}-2} ;;
          esac
          FLOWCBT_PGPASSFILE_INPUT=$value
          FLOWCBT_PGPASSFILE_SET=1
        fi
        ;;
      PGPASSWORD)
        if [[ -z "$FLOWCBT_PGPASSWORD_SET" ]]; then
          case "$value" in
            \"*\") value=${value:1:${#value}-2} ;;
            \'*\') value=${value:1:${#value}-2} ;;
          esac
          FLOWCBT_PGPASSWORD_INPUT=$value
          FLOWCBT_PGPASSWORD_SET=1
        fi
        ;;
      DB_HOST|DB_PORT|DB_NAME|DB_USER|BACKUP_DB_NAME|BACKUP_DB_USER|WATCHDOG_DB_USER|\
      DB_SSLMODE|DB_SSLROOTCERT|DB_SSLCERT|DB_SSLKEY|DB_CONNECT_TIMEOUT|\
      DB_PASSWORD|DB_PASSWORD_FILE|BACKUP_DB_PASSWORD|BACKUP_DB_PASSWORD_FILE|\
      WATCHDOG_DB_PASSWORD|WATCHDOG_DB_PASSWORD_FILE|\
      WATCHDOG_STATUS_FILE|WATCH_WEBHOOK_URL|WATCHDOG_API_READY_URL|\
      WATCHDOG_API_HEALTH_URL|WATCHDOG_WEB_HEALTH_URL|WATCHDOG_WORKER_READY_URL|\
      WATCHDOG_CONNECT_TIMEOUT|WATCHDOG_MAX_TIME)
        if [[ ! -v $key ]]; then
          case "$value" in
            \"*\") value=${value:1:${#value}-2} ;;
            \'*\') value=${value:1:${#value}-2} ;;
          esac
          printf -v "$key" '%s' "$value"
        fi
        ;;
    esac
  done < "$ENV_FILE"
}

load_env_file

STATUS_FILE=${WATCHDOG_STATUS_FILE:-/opt/flowcbt/data/status.txt}
DB_HOST=${DB_HOST:-127.0.0.1}
DB_PORT=${DB_PORT:-5433}
DB_NAME=${DB_NAME:-${BACKUP_DB_NAME:-flowcbt}}
DB_USER=${DB_USER:-flowcbt_backup}
WATCHDOG_DB_USER=${WATCHDOG_DB_USER:-${BACKUP_DB_USER:-$DB_USER}}
DB_SSLMODE=${DB_SSLMODE:-require}
DB_SSLROOTCERT=${DB_SSLROOTCERT:-}
DB_SSLCERT=${DB_SSLCERT:-}
DB_SSLKEY=${DB_SSLKEY:-}
DB_CONNECT_TIMEOUT=${DB_CONNECT_TIMEOUT:-10}
API_READY_URL=${WATCHDOG_API_READY_URL:-http://127.0.0.1:8080/readyz}
API_HEALTH_URL=${WATCHDOG_API_HEALTH_URL-http://127.0.0.1:8080/healthz}
WEB_HEALTH_URL=${WATCHDOG_WEB_HEALTH_URL-http://127.0.0.1:5173/healthz}
WORKER_READY_URL=${WATCHDOG_WORKER_READY_URL:-}
CONNECT_TIMEOUT=${WATCHDOG_CONNECT_TIMEOUT:-2}
MAX_TIME=${WATCHDOG_MAX_TIME:-5}
HOOK=${WATCH_WEBHOOK_URL:-}

check() { # nama, perintah dan argumen (tanpa eval)
  local name=$1
  shift
  if ! "$@" >/dev/null 2>&1; then
    FAILS=$((FAILS + 1))
    LOGS+=("$name")
  fi
}

check_url() {
  local name=$1 url=$2
  case "$url" in
    http://*|https://*)
      check "$name" "$CURL_BIN" -fsS --connect-timeout "$CONNECT_TIMEOUT" \
        --max-time "$MAX_TIME" -o /dev/null "$url"
      ;;
    *)
      FAILS=$((FAILS + 1))
      LOGS+=("$name URL tidak valid")
      ;;
  esac
}

pgpass_escape() {
  local value=$1
  value=${value//\\/\\\\}
  value=${value//:/\\:}
  printf '%s' "$value"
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
    *)
      echo "WATCHDOG: DB_SSLMODE tidak valid; gunakan verify-full untuk DB non-loopback" >&2
      return 1
      ;;
  esac
  if ! db_host_is_loopback "$DB_HOST"; then
    if [[ "$DB_SSLMODE" != verify-full ]]; then
      echo "WATCHDOG: DB non-loopback wajib DB_SSLMODE=verify-full; disable/require/verify-ca ditolak" >&2
      return 1
    fi
    if [[ -z "$DB_SSLROOTCERT" ]]; then
      echo "WATCHDOG: DB non-loopback verify-full wajib DB_SSLROOTCERT eksplisit dan readable" >&2
      return 1
    fi
    if [[ ! -f "$DB_SSLROOTCERT" || ! -r "$DB_SSLROOTCERT" ]]; then
      echo "WATCHDOG: DB_SSLROOTCERT untuk DB non-loopback harus regular file readable: $DB_SSLROOTCERT" >&2
      return 1
    fi
  elif [[ "$DB_SSLMODE" == disable ]]; then
    echo "WATCHDOG: DB_SSLMODE=disable tidak didukung" >&2
    return 1
  fi
}

# Mengembalikan nonzero daripada exit agar status/watchdog tetap ditulis.
setup_db_env() {
  local password_file password mode
  # Secret ambient sudah ditangkap non-exported; hanya hasil validasi yang
  # boleh di-export sebelum pg_isready.
  unset PGPASSFILE PGPASSWORD
  validate_db_ssl || return 1
  if [[ ! "$DB_PORT" =~ ^[0-9]+$ ]] || (( 10#$DB_PORT < 1 || 10#$DB_PORT > 65535 )); then
    echo "WATCHDOG: DB_PORT tidak valid" >&2
    return 1
  fi
  DB_PORT=$((10#$DB_PORT))
  if [[ ! "$DB_HOST" =~ ^[A-Za-z0-9._:-]+$ ]]; then
    echo "WATCHDOG: DB_HOST tidak valid" >&2
    return 1
  fi
  if [[ ! "$DB_CONNECT_TIMEOUT" =~ ^[0-9]+$ ]] || (( 10#$DB_CONNECT_TIMEOUT < 1 )); then
    echo "WATCHDOG: DB_CONNECT_TIMEOUT tidak valid" >&2
    return 1
  fi
  DB_CONNECT_TIMEOUT=$((10#$DB_CONNECT_TIMEOUT))
  if [[ ! "$DB_NAME" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ || \
        ! "$WATCHDOG_DB_USER" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ || \
        ${#DB_NAME} -gt 63 || ${#WATCHDOG_DB_USER} -gt 63 ]]; then
    echo "WATCHDOG: identitas DB tidak valid" >&2
    return 1
  fi
  if [[ ! "$CONNECT_TIMEOUT" =~ ^[0-9]+$ || ! "$MAX_TIME" =~ ^[0-9]+$ ]] || \
     (( 10#$CONNECT_TIMEOUT < 1 || 10#$MAX_TIME < 1 )); then
    echo "WATCHDOG: timeout HTTP tidak valid" >&2
    return 1
  fi

  unset PGHOSTADDR PGOPTIONS PGSERVICE PGSERVICEFILE PGREQUIRESSL PGTARGETSESSIONATTRS
  export PGHOST="$DB_HOST" PGPORT="$DB_PORT" PGDATABASE="$DB_NAME" \
    PGUSER="$WATCHDOG_DB_USER" PGAPPNAME="flowcbt-watchdog"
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
    # Input disengaja diverifikasi dahulu, baru dipasang eksplisit untuk libpq.
    PGPASSFILE=$FLOWCBT_PGPASSFILE_INPUT
    if [[ ! -f "$PGPASSFILE" || ! -r "$PGPASSFILE" || -L "$PGPASSFILE" ]]; then
      echo "WATCHDOG: PGPASSFILE tidak aman/tidak readable" >&2
      return 1
    fi
    mode=$(stat -c '%a' "$PGPASSFILE" 2>/dev/null) || return 1
    if [[ ! "$mode" =~ ^[0-7]+$ ]] || (( (8#$mode & 8#077) != 0 )); then
      echo "WATCHDOG: PGPASSFILE harus owner-only (0600 atau lebih restriktif); group/world bits ditolak karena libpq mengabaikannya" >&2
      return 1
    fi
    export PGPASSFILE
    return 0
  fi

  password_file=${WATCHDOG_DB_PASSWORD_FILE:-${BACKUP_DB_PASSWORD_FILE:-${DB_PASSWORD_FILE:-}}}
  password=${WATCHDOG_DB_PASSWORD:-${BACKUP_DB_PASSWORD:-${DB_PASSWORD:-${FLOWCBT_PGPASSWORD_INPUT:-}}}}
  if [[ -n "$password_file" ]]; then
    if [[ ! -f "$password_file" || ! -r "$password_file" || -L "$password_file" ]]; then
      echo "WATCHDOG: DB_PASSWORD_FILE tidak aman/tidak readable" >&2
      return 1
    fi
    mode=$(stat -c '%a' "$password_file" 2>/dev/null) || return 1
    if [[ ! "$mode" =~ ^[0-7]+$ ]] || (( (8#$mode & 4) != 0 )); then
      echo "WATCHDOG: DB_PASSWORD_FILE tidak boleh world-readable" >&2
      return 1
    fi
    password=""
    IFS= read -r password < "$password_file" || [[ -n "$password" ]] || {
      echo "WATCHDOG: DB_PASSWORD_FILE kosong" >&2
      return 1
    }
  fi
  if [[ -n "$password" ]]; then
    PGPASS_TMP=$(mktemp "${TMPDIR:-/tmp}/flowcbt-watchdog-pgpass.XXXXXX") || return 1
    chmod 600 "$PGPASS_TMP"
    printf '%s:%s:%s:%s:%s\n' \
      "$(pgpass_escape "$DB_HOST")" "$(pgpass_escape "$DB_PORT")" \
      "$(pgpass_escape "$DB_NAME")" "$(pgpass_escape "$WATCHDOG_DB_USER")" \
      "$(pgpass_escape "$password")" > "$PGPASS_TMP"
    export PGPASSFILE="$PGPASS_TMP"
    unset PGPASSWORD
  fi
}

# Validasi DB/TLS/secret/timeout harus selesai sebelum seluruh probe.
DB_CONFIG_OK=0
if setup_db_env; then
  DB_CONFIG_OK=1
else
  FAILS=$((FAILS + 1))
  LOGS+=("konfigurasi DB tidak valid")
fi

# Pada konfigurasi invalid, satu-satunya side effect yang disengaja adalah
# status file down di bawah: tidak ada HTTP, systemctl, pg_isready, atau webhook.
if (( DB_CONFIG_OK == 1 )); then
  # HTTP adalah pemeriksaan utama API/web; unit active saja tidak cukup.
  check_url "api /readyz" "$API_READY_URL"
  if [[ -n "$API_HEALTH_URL" ]]; then
    check_url "api /healthz" "$API_HEALTH_URL"
  fi
  if [[ -n "$WEB_HEALTH_URL" ]]; then
    check_url "web /healthz" "$WEB_HEALTH_URL"
  fi
  if [[ -n "$WORKER_READY_URL" ]]; then
    check_url "worker /readyz" "$WORKER_READY_URL"
  else
    check "unit flowcbt-worker" "$SYSTEMCTL_BIN" is-active --quiet flowcbt-worker.service
  fi
  check "db pg_isready $DB_HOST:$DB_PORT/$DB_NAME" \
    "$PG_ISREADY_BIN" --host="$DB_HOST" --port="$DB_PORT" \
    --username="$WATCHDOG_DB_USER" --dbname="$DB_NAME"
fi

STATUS="ok"
if (( FAILS > 0 )); then
  STATUS="down:$(IFS=,; echo "${LOGS[*]}")"
  echo "WATCHDOG WARNING — $FAILS layanan bermasalah: $STATUS" >&2

  if (( DB_CONFIG_OK == 1 )); then
    case "$HOOK" in
    https://*|http://*)
      JSON_STATUS=${STATUS//\\/\\\\}
      JSON_STATUS=${JSON_STATUS//\"/\\\"}
      JSON_STATUS=${JSON_STATUS//$'\n'/\\n}
      "$CURL_BIN" -fsS --connect-timeout "$CONNECT_TIMEOUT" --max-time "$MAX_TIME" \
        -X POST -H 'Content-Type: application/json' \
        --data-binary "{\"text\":\"FlowCBT WATCHDOG: $JSON_STATUS\"}" \
        "$HOOK" >/dev/null 2>&1 || echo "WATCHDOG: webhook gagal" >&2
      ;;
    "") ;;
    *)
      echo "WATCHDOG: WATCH_WEBHOOK_URL harus http(s)://; webhook diabaikan" >&2
      ;;
    esac
  fi
fi

STATUS_DIR=$(dirname -- "$STATUS_FILE")
if [[ ! -d "$STATUS_DIR" || ! -w "$STATUS_DIR" ]]; then
  echo "WATCHDOG: direktori status tidak writable: $STATUS_DIR" >&2
  exit 1
fi
STATUS_TMP=$(mktemp "$STATUS_DIR/.watchdog-status.XXXXXX") || exit 1
if ! printf 'watchdog status=%s\n' "$STATUS" > "$STATUS_TMP"; then
  echo "WATCHDOG: gagal menulis status temporary: $STATUS_TMP" >&2
  exit 1
fi
if ! chmod 600 -- "$STATUS_TMP"; then
  echo "WATCHDOG: gagal mengatur mode status temporary: $STATUS_TMP" >&2
  exit 1
fi
# STATUS_TMP hanya boleh dikosongkan setelah rename berhasil agar trap EXIT
# membersihkannya pada setiap kegagalan. -T mencegah masuk ke destination directory.
if ! mv -fT -- "$STATUS_TMP" "$STATUS_FILE"; then
  echo "WATCHDOG: gagal memublikasikan status atomik: $STATUS_FILE" >&2
  exit 1
fi
STATUS_TMP=""
echo "watchdog status=$STATUS"
(( FAILS == 0 ))
