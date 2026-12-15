#!/usr/bin/env bash
# Builds internal/sitelogic with TinyGo, as the ESP32 would use it, and
# checks it: the sitelogic tests under TinyGo, the wasm module
# (go/cmd/ftw-logic, wasm-unknown) against testdata/smoke.mjs in Node, and
# native builds for the M5Stack Core2 (Xtensa ESP32) and an ESP32-P4 board.
# Prints the sizes. See homey/NOTES.md section 7.
#
#   scripts/tinygo-check.sh            # TinyGo on PATH, or TINYGO=/path/to/tinygo
#
# Needs TinyGo 0.45 or newer (Go 1.26). Outputs go to OUT (default: a new
# temporary folder).
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
TINYGO="${TINYGO:-$(command -v tinygo || true)}"
if [ -z "$TINYGO" ]; then
  echo "tinygo not found; install TinyGo 0.45+ or set TINYGO" >&2
  exit 2
fi
OUT="${OUT:-$(mktemp -d)}"
mkdir -p "$OUT"
cd "$ROOT/go"

"$TINYGO" version
echo "== sitelogic tests under TinyGo"
"$TINYGO" test ./internal/sitelogic

echo "== wasm-unknown"
"$TINYGO" build -target=wasm-unknown -opt=z -no-debug -o "$OUT/ftw-logic.wasm" ./cmd/ftw-logic
raw=$(wc -c <"$OUT/ftw-logic.wasm")
gz=$(gzip -9 -c "$OUT/ftw-logic.wasm" | wc -c)
echo "ftw-logic.wasm: $raw bytes, $gz gzipped"
if command -v node >/dev/null; then
  node cmd/ftw-logic/testdata/smoke.mjs "$OUT/ftw-logic.wasm"
else
  echo "node not found; skipping the wasm smoke test" >&2
fi

for target in m5stack-core2 esp32p4-module-devkit; do
  echo "== $target"
  "$TINYGO" build -target="$target" -opt=z -no-debug -size short -o "$OUT/ftw-logic-$target.elf" ./cmd/ftw-logic
done
echo "outputs in $OUT"
