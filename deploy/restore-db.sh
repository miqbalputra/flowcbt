#!/bin/bash
# Restore backup FlowCBT — UJI HATI-HATI, ini menimpa seluruh isi database target.
#
# Pemakaian:
#   deploy/restore-db.sh <file-backup.sql.gz> --target-db <nama_db> [--force]
#
# Aturan keselamatan:
#   - Default target TIDAK boleh 'flowcbt' (database produksi) — wajib --force
#     bila Anda benar-benar ingin restore ke produksi (mis. recovery total).
#   - Sebelum restore, otomatis membuat backup baru produksi agar bisa rollback.
#   - Contoh uji aman ke database lain:
#       docker exec flowcbt-pg psql -U flowcbt -c 'CREATE DATABASE flowcbt_restore_test'
#       deploy/restore-db.sh /opt/flowcbt/backups/flowcbt-XXXX.sql.gz --target-db flowcbt_restore_test
set -euo pipefail

FILE="${1:-}"
TARGET=""
FORCE=0
while [ $# -gt 0 ]; do
  case "$1" in
    --target-db) TARGET="${2:?--target-db butuh nama database}"; shift 2 ;;
    --force) FORCE=1; shift ;;
    *) if [ -z "$FILE" ]; then FILE="$1"; fi; shift ;;
  esac
done

CONTAINER=flowcbt-pg
PROD_DB=flowcbt

if [ -z "$FILE" ] || [ -z "$TARGET" ]; then
  echo "usage: $0 <file.sql.gz> --target-db <nama_db> [--force]" >&2
  exit 2
fi
if [ ! -f "$FILE" ]; then
  echo "berkas backup tidak ditemukan: $FILE" >&2
  exit 2
fi
if [ "$TARGET" = "$PROD_DB" ] && [ "$FORCE" -ne 1 ]; then
  echo "MENOLAK restore ke database produksi '$PROD_DB' tanpa --force." >&2
  exit 2
fi

# rollback cepat: backup produksi saat ini sebelum menyentuh apa pun
if [ "$TARGET" = "$PROD_DB" ]; then
  STAMP=$(date +%Y%m%d-%H%M%S)
  docker exec "$CONTAINER" pg_dump -U flowcbt -d "$PROD_DB" | gzip -9 > "/opt/flowcbt/backups/pre-restore-$STAMP.sql.gz"
  echo "backup pra-restore dibuat: /opt/flowcbt/backups/pre-restore-$STAMP.sql.gz"
fi

echo "restore $FILE -> database '$TARGET' (container $CONTAINER)…"
gunzip -c "$FILE" | docker exec -i "$CONTAINER" psql -U flowcbt -d "$TARGET" -v ON_ERROR_STOP=1 -q
echo "restore selesai ke '$TARGET'."
echo "verifikasi: docker exec $CONTAINER psql -U flowcbt -d $TARGET -c 'SELECT count(*) FROM tenants;'"
