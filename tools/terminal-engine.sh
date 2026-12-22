#!/usr/bin/env bash
# Takes yeoul, the terminal engine and its view, from a checkout of the engine's
# repository into web/src/lib/terminal/yeoul.
#
#   tools/terminal-engine.sh <checkout>            sources and a rebuilt module
#   tools/terminal-engine.sh <checkout> <module> [commit]
#                                                  sources and a module built already, from
#                                                  <commit> if not from the checkout's
#
# The committed module is compiled by Rattle: web/tools/build-rattle.sh in the
# engine's repository makes it, and it is the second argument here. Without one
# rustc makes the module, which needs cargo with the target
# wasm32-unknown-unknown and wasm-opt (Binaryen). The copies are not edited here:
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
BUILT_FROM="$(git -C "$SRC" rev-parse "${3:-HEAD}^{commit}")"

mkdir -p "$OUT"
if [ -n "${2:-}" ]; then
  [ "$2" -ef "$OUT/yeoul.wasm" ] || cp "$2" "$OUT/yeoul.wasm"
  COMPILER="Rattle (web/tools/build-rattle.sh with INLINE=1500)"
else
  bash "$SRC/web/tools/build-wasm.sh" "$OUT/yeoul.wasm"
  COMPILER="rustc (web/tools/build-wasm.sh)"
fi
# Any compiler may have made the module, so its interface is what counts.
node "$SRC/web/tools/check-abi.mjs" "$OUT/yeoul.wasm"
rm -rf "$OUT/view"
cp -R "$SRC/web/view/src" "$OUT/view"
cat >"$OUT/SOURCE" <<EOF
The files in view/ and yeoul.wasm are copies from the repository of the yeoul engine.
Do not edit them here: tools/terminal-engine.sh <checkout> writes them.

repository: https://github.com/midagedev/yeoul
view/: commit $COMMIT
yeoul.wasm: commit $BUILT_FROM
yeoul.wasm: sha256 $(shasum -a 256 "$OUT/yeoul.wasm" | cut -d' ' -f1)
compiled by: $COMPILER
EOF
echo "terminal-engine.sh: $COMMIT"
