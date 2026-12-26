#!/usr/bin/env bash
# Salin APK Android yang sudah dibangun ke dist frontend agar dapat diunduh
# dari /download/android -> /downloads/nilayku-android.apk.
# Salinan nama lama (flowcbt-android.apk) dipertahankan sementara agar tautan
# unduhan lama tetap bekerja selama masa transisi brand.
set -euo pipefail
ROOT=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
APK="${1:-$ROOT/android/app/build/outputs/apk/release/app-release.apk}"
DEST_DIR="$ROOT/frontend/dist/downloads"
DEST="$DEST_DIR/nilayku-android.apk"
LEGACY="$DEST_DIR/flowcbt-android.apk"
if [ ! -f "$APK" ]; then
  echo "APK tidak ditemukan: $APK" >&2
  exit 1
fi
mkdir -p "$DEST_DIR"
cp -f "$APK" "$DEST"
cp -f "$APK" "$LEGACY"
sha256sum "$DEST" | tee "$DEST.sha256"
cp -f "$DEST.sha256" "$LEGACY.sha256"
ls -lh "$DEST"
