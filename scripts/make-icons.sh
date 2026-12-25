#!/bin/sh
# Regenerasi ikon PNG dari scripts/icons.b64.txt tanpa jaringan dan tanpa
# mengubah index Git. Format manifest: ==FILE:<path> diikuti base64 (satu atau
# beberapa baris); header berikutnya, baris kosong, atau EOF menutup entri.
#
# Pemakaian:
#   sh scripts/make-icons.sh          # tulis ikon (atomic rename per file)
#   sh scripts/make-icons.sh --check  # verifikasi byte tanpa mengubah working tree
set -eu
umask 022

ROOT=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
MANIFEST="$ROOT/scripts/icons.b64.txt"
MODE=${1:-}
if [ "$#" -gt 1 ] || { [ -n "$MODE" ] && [ "$MODE" != "--check" ]; }; then
  echo "usage: sh scripts/make-icons.sh [--check]" >&2
  exit 2
fi
if [ ! -f "$MANIFEST" ]; then
  echo "manifest ikon tidak ditemukan: $MANIFEST" >&2
  exit 1
fi

# Tempdir berada di filesystem repo agar rename ke tujuan bersifat atomic.
TMP_DIR=$(mktemp -d "$ROOT/.make-icons.XXXXXX")
trap 'rm -rf "$TMP_DIR"' EXIT HUP INT TERM
ENCODED="$TMP_DIR/encoded.b64"
DECODED="$TMP_DIR/icon.png"
SEEN="$TMP_DIR/seen.txt"
: > "$ENCODED"
: > "$SEEN"
CURRENT=""
COUNT=0

flush_entry() {
  [ -n "$CURRENT" ] || return 0
  case "$CURRENT" in
    /*|*..*)
      echo "path ikon tidak aman: $CURRENT" >&2
      exit 1
      ;;
    backend/public/pwa-*.png|frontend/public/pwa-*.png)
      ;;
    *)
      echo "path ikon tidak diizinkan: $CURRENT" >&2
      exit 1
      ;;
  esac
  if grep -F -x -q -- "$CURRENT" "$SEEN"; then
    echo "path ikon duplikat: $CURRENT" >&2
    exit 1
  fi
  printf '%s\n' "$CURRENT" >> "$SEEN"
  if [ ! -s "$ENCODED" ]; then
    echo "base64 kosong untuk $CURRENT" >&2
    exit 1
  fi
  base64 -d "$ENCODED" > "$DECODED"
  SIGNATURE=$(od -An -tx1 -N8 "$DECODED" | tr -d ' \n')
  if [ "$SIGNATURE" != "89504e470d0a1a0a" ]; then
    echo "hasil decode bukan PNG: $CURRENT" >&2
    exit 1
  fi

  TARGET="$ROOT/$CURRENT"
  if [ "$MODE" = "--check" ]; then
    if [ ! -f "$TARGET" ] || ! cmp -s "$DECODED" "$TARGET"; then
      echo "ikon tidak reproducible atau belum digenerate: $CURRENT" >&2
      exit 1
    fi
  else
    mkdir -p "$(dirname -- "$TARGET")"
    chmod 0644 "$DECODED"
    mv -f "$DECODED" "$TARGET"
    echo "OK $CURRENT"
  fi
  COUNT=$((COUNT + 1))
  CURRENT=""
  : > "$ENCODED"
}

while IFS= read -r line || [ -n "$line" ]; do
  case "$line" in
    "==FILE:"*)
      flush_entry
      CURRENT=${line#==FILE:}
      : > "$ENCODED"
      ;;
    "")
      flush_entry
      ;;
    *)
      if [ -z "$CURRENT" ]; then
        echo "base64 muncul sebelum header ==FILE:" >&2
        exit 1
      fi
      printf '%s\n' "$line" >> "$ENCODED"
      ;;
  esac
done < "$MANIFEST"
flush_entry

if [ "$COUNT" -eq 0 ]; then
  echo "manifest ikon tidak berisi file" >&2
  exit 1
fi
if [ "$MODE" = "--check" ]; then
  echo "OK: $COUNT ikon sesuai manifest"
else
  echo "Generated $COUNT ikon PWA"
fi
