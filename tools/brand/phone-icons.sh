#!/usr/bin/env bash
# Regenerates the phone page's home-screen icons from the brand source.
#
# mobile/public/icons/ is what the page `gadak serve` hands out at /m/ links
# to (mobile/index.html, manifest.webmanifest, GDK-1970). Nothing resizes the
# mark at build time, so the PNGs are generated here and committed, the same
# way the MSIX logos are (tools/brand/msix-assets.sh). The stamp sits outside
# public/, which is copied whole into the binary.
#
# Usage: bash tools/brand/phone-icons.sh   (or: make brand)
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
src="$repo/docs/media/logo.png"
out="$repo/mobile/public/icons"

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d' ' -f1
	else
		shasum -a 256 "$1" | cut -d' ' -f1
	fi
}

[ -f "$src" ] || { echo "missing brand source: $src (run: node tools/brand/render.mjs)" >&2; exit 1; }

resize() { # resize <px> <dest>
	if command -v sips >/dev/null 2>&1; then
		sips -z "$1" "$1" "$src" --out "$2" >/dev/null
	elif command -v magick >/dev/null 2>&1; then
		magick "$src" -resize "${1}x${1}" "$2"
	else
		echo "phone-icons: need sips (macOS) or ImageMagick" >&2
		exit 69
	fi
}

mkdir -p "$out"
resize 256 "$out/icon-256.png"
resize 512 "$out/icon-512.png"
cp "$out/icon-256.png" "$out/apple-touch-icon.png"

cat > "$repo/mobile/icons-source.sha256" <<STAMP
# The brand source mobile/public/icons/ was generated from.
# Regenerate: make brand   (tools/brand/phone-icons.sh)
# Verify:     bash tools/check-brand-icons.sh
docs/media/logo.png  $(sha256 "$src")
STAMP

echo "phone icons: regenerated from docs/media/logo.png"
