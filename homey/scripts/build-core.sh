#!/usr/bin/env bash
# Builds FTW's core (go/cmd/ftw-homey) to js/wasm and stages what the Homey
# app loads at run time under homey/app/assets/ftw:
#
#   ftw-core.wasm   the core
#   wasm_exec.js    Go's JS glue, from the same toolchain as the wasm
#   drivers/*.lua   the bundled Lua drivers (run `make drivers` first)
#
# The build uses homey/go.work, which swaps modernc.org/sqlite, goburrow/serial
# and parquet-go for compile-only stand-ins (homey/gostub). Native builds do
# not read that file.
#
# LEAN=1 builds with the ftw_modbus_only tag: no HTTP, WebSocket or MQTT
# capability, so no net/http or crypto/tls (10 MB instead of 18 MB, about
# 13 MB less memory; homey/NOTES.md section 8). It stages only the drivers
# that use none of those.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
OUT="${OUT:-$ROOT/homey/app/assets/ftw}"
VERSION="${VERSION:-$(git -C "$ROOT" describe --always --dirty 2>/dev/null || echo dev)}"
TAGS=""
if [ "${LEAN:-}" = 1 ]; then
  TAGS=ftw_modbus_only
  VERSION="$VERSION-modbus"
fi

if ! ls "$ROOT"/drivers/*.lua >/dev/null 2>&1; then
  echo "drivers/ has no Lua drivers; run 'make drivers' at the repo root" >&2
  exit 1
fi

mkdir -p "$OUT/drivers"
cd "$ROOT/go"
GOWORK="$ROOT/homey/go.work" GOOS=js GOARCH=wasm \
  go build -p 2 -tags "$TAGS" -trimpath -ldflags "-s -w -X main.Version=$VERSION" \
  -o "$OUT/ftw-core.wasm" ./cmd/ftw-homey
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" "$OUT/wasm_exec.js"
rm -f "$OUT"/drivers/*.lua
if [ -n "$TAGS" ]; then
  grep -LE 'host\.(http|ws|mqtt)_' "$ROOT"/drivers/*.lua | xargs -I{} cp {} "$OUT/drivers/"
else
  cp "$ROOT"/drivers/*.lua "$OUT/drivers/"
fi

raw=$(wc -c <"$OUT/ftw-core.wasm")
gz=$(gzip -9 -c "$OUT/ftw-core.wasm" | wc -c)
echo "ftw-core.wasm $VERSION: $raw bytes, $gz gzipped; $(ls "$OUT"/drivers/*.lua | wc -l) drivers"
