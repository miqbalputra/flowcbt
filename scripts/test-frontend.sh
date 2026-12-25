#!/usr/bin/env bash
# Test frontend tanpa mengubah package manifest. Node's built-in runner dipakai
# untuk test .mjs yang memang dapat berjalan tanpa dependency test tambahan.
set -euo pipefail
ROOT=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT/frontend"

npm run typecheck
npm run --if-present test

mapfile -d '' -t NODE_TESTS < <(find src -type f -name '*.test.mjs' -print0 | sort -z)
if (( ${#NODE_TESTS[@]} > 0 )); then
  node --test "${NODE_TESTS[@]}"
else
  echo "Tidak ada test Node .mjs; typecheck dan script test paket tetap dijalankan."
fi
