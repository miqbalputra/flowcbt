#!/bin/sh
# Regenerasi ikon PNG PWA dari base64 (PNG tidak disimpan di git —
# sama seperti pola scripts/make-icons.sh untuk frontend/).
# Usage: sh web/scripts/make-icons.sh   (dijalankan dari root repo)
set -eu
cd "$(dirname "$0")/.."
while read -r path b64; do
  [ -z "$path" ] && continue
  printf '%s' "$b64" | base64 -d > "$path"
  echo "generated $path"
done < scripts/icons.b64.txt
