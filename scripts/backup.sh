#!/usr/bin/env bash
# C-06: backup harian PostgreSQL FlowCBT ke direktori lokal, lalu (opsional) ke object storage.
# Usage: BACKUP_DIR=/var/backups/flowcbt DATABASE_URL='postgres://...' bash scripts/backup.sh
set -euo pipefail

BACKUP_DIR="${BACKUP_DIR:-/var/backups/flowcbt}"
RETENTION_DAYS="${RETENTION_DAYS:-14}"
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
FILE="flowcbt-${STAMP}.dump"

: "${DATABASE_URL:?DATABASE_URL wajib di-set}"
mkdir -p "$BACKUP_DIR"

echo "==> pg_dump (custom format, compressed)"
# Password tidak boleh muncul di argv (terlihat di `ps`): pecah DATABASE_URL ke
# variabel PG* lalu panggil pg_dump tanpa kredensial di argumen.
eval "$(python3 - "$DATABASE_URL" <<'PY'
import sys, urllib.parse as u
p = u.urlparse(sys.argv[1])
q = u.parse_qs(p.query)
print(f"export PGUSER={u.quote(p.username or 'postgres')}")
if p.password: print(f"export PGPASSWORD={u.quote(u.unquote(p.password))}")
print(f"export PGHOST={u.quote(p.hostname or '127.0.0.1')}")
print(f"export PGPORT={u.quote(str(p.port or 5432))}")
print(f"export PGDATABASE={u.quote(p.path.lstrip('/') or 'flowcbt')}")
ssl = (q.get('sslmode', ['disable'])[0])
if ssl != 'disable': print(f"export PGSSLMODE={u.quote(ssl)}")
PY
)"
pg_dump -Fc -Z6 -o "${BACKUP_DIR}/${FILE}" "$PGDATABASE"

echo "==> checksum"
sha256sum "${BACKUP_DIR}/${FILE}" > "${BACKUP_DIR}/${FILE}.sha256"

echo "==> retensi ${RETENTION_DAYS} hari"
find "$BACKUP_DIR" -name 'flowcbt-*.dump' -mtime "+${RETENTION_DAYS}" -delete
find "$BACKUP_DIR" -name 'flowcbt-*.dump.sha256' -mtime "+${RETENTION_DAYS}" -delete

# Opsional: unggah ke object storage di LUAR VPS (RPO ≤ 5 menit butuh WAL archiving / managed backup).
if [[ -n "${BACKUP_S3_URI:-}" ]]; then
  echo "==> unggah ke ${BACKUP_S3_URI}"
  aws s3 cp "${BACKUP_DIR}/${FILE}" "${BACKUP_S3_URI}/${FILE}"
  aws s3 cp "${BACKUP_DIR}/${FILE}.sha256" "${BACKUP_S3_URI}/${FILE}.sha256"
fi

echo "SELESAI: ${BACKUP_DIR}/${FILE}"
