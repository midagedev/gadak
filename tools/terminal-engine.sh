#!/usr/bin/env bash
# Takes yeoul, the terminal engine and its view, from a checkout of the engine's
# repository into web/src/lib/terminal/yeoul.
#
#   tools/terminal-engine.sh <checkout>            sources and a rebuilt module
#   tools/terminal-engine.sh <checkout> <module>   sources and a module built there already
#
# Rebuilding needs cargo with the target wasm32-unknown-unknown, and wasm-opt
# (Binaryen) for the size that is committed. The copies are not edited here:
# change them in the engine's repository and run this again.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SRC="$(cd "${1:?usage: tools/terminal-engine.sh <checkout> [module.wasm]}" && pwd)"
OUT="$ROOT/web/src/lib/terminal/yeoul"

if [ -n "$(git -C "$SRC" status --porcelain)" ]; then
  echo "terminal-engine.sh: $SRC has changes that no commit names; commit them first" >&2
  exit 1
fi
COMMIT="$(git -C "$SRC" rev-parse HEAD)"

mkdir -p "$OUT"
if [ -n "${2:-}" ]; then
  cp "$2" "$OUT/yeoul.wasm"
else
  bash "$SRC/web/tools/build-wasm.sh" "$OUT/yeoul.wasm"
fi
# Any compiler may have made the module, so its interface is what counts.
node "$SRC/web/tools/check-abi.mjs" "$OUT/yeoul.wasm"
rm -rf "$OUT/view"
cp -R "$SRC/web/view/src" "$OUT/view"
cat >"$OUT/SOURCE" <<EOF
The files in view/ and yeoul.wasm are copies from the repository of the yeoul engine.
Do not edit them here: tools/terminal-engine.sh <checkout> writes them.

commit: $COMMIT
EOF
echo "terminal-engine.sh: $COMMIT"
