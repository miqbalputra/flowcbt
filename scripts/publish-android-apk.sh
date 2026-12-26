#!/usr/bin/env bash
# Salin APK Android yang sudah dibangun ke dist frontend agar dapat diunduh
# dari /download/android -> /downloads/flowcbt-android.apk.
set -euo pipefail
ROOT=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
APK="${1:-$ROOT/android/app/build/outputs/apk/release/app-release.apk}"
DEST_DIR="$ROOT/frontend/dist/downloads"
DEST="$DEST_DIR/flowcbt-android.apk"
if [ ! -f "$APK" ]; then
  echo "APK tidak ditemukan: $APK" >&2
  exit 1
fi
mkdir -p "$DEST_DIR"
cp -f "$APK" "$DEST"
sha256sum "$DEST" | tee "$DEST.sha256"
ls -lh "$DEST"
