#!/usr/bin/env bash
# Fails when a committed icon set no longer derives from the brand source:
# docs/media/logo.png changed and nobody re-ran `make brand`. The desktop picks
# the new mark up on its next build (it resizes the logo at build time) while
# the phone page and the Store package would keep the old one.
#
# Usage: bash tools/check-brand-icons.sh
set -uo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
src="$repo/docs/media/logo.png"
icons="$repo/mobile/public/icons"

fail=0
note() { echo "brand-icons: $*" >&2; fail=1; }

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d' ' -f1
	else
		shasum -a 256 "$1" | cut -d' ' -f1
	fi
}

[ -f "$src" ] || note "missing brand source docs/media/logo.png"

stamped() { # <stamp file> <what it stamps>
	if [ ! -f "$1" ]; then
		note "missing $1 — the $2 record no source"
	elif [ -f "$src" ]; then
		local want got
		want=$(sha256 "$src")
		got=$(awk '$1 == "docs/media/logo.png" { print $2 }' "$1")
		if [ "$want" != "$got" ]; then
			note "the $2 were generated from a different logo.png"
			note "  logo.png now: $want"
			note "  stamped:      ${got:-<unreadable>}"
		fi
	fi
}
# The phone page's home-screen icons (GDK-1970) and the Store (MSIX) logos.
stamped "$repo/mobile/icons-source.sha256" "phone icons"
stamped "$repo/desktop/msix/Assets/SOURCE.sha256" "MSIX logos"

for f in icon-256.png icon-512.png apple-touch-icon.png; do
	[ -f "$icons/$f" ] || note "missing $icons/$f — the phone page ships no icon"
done
if ! cmp -s "$icons/icon-256.png" "$icons/apple-touch-icon.png"; then
	note "apple-touch-icon.png differs from icon-256.png"
fi

if [ "$fail" -ne 0 ]; then
	echo "brand-icons: fix with  make brand  (regenerates from docs/media/logo.png and restamps)" >&2
	exit 1
fi

echo "brand-icons: phone and MSIX icons match docs/media/logo.png"
