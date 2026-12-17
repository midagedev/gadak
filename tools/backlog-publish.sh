#!/usr/bin/env bash
# Put the `public` label on GDK issues, after checking what that publishes.
#
#   tools/backlog-publish.sh GDK-1 [GDK-2 …]
#
# The label is a promotion to a public page, but nothing read the issue at that
# moment: a home path or a host name in the body surfaced two steps later, in
# backlog-snapshot.sh, and doc-checks then named a different key (GDK-1834).
# The rules are not repeated here. Each issue is staged as a one-issue snapshot
# and handed to the same two checks the real snapshot passes.
set -euo pipefail
cd "$(dirname "$0")/.."
[ $# -gt 0 ] || { echo "usage: tools/backlog-publish.sh GDK-1 [GDK-2 …]" >&2; exit 64; }

GADAK="${GADAK:-gadak}"
export BACKLOG_NAME_DENYLIST="${BACKLOG_NAME_DENYLIST:-$HOME/.gadak/backlog-name-denylist.txt}"
work="$(mktemp -d "${TMPDIR:-/tmp}/gadak-publish-XXXXXX")"
trap 'rm -rf "$work"' EXIT

bad=0
for key in "$@"; do
  dir="$work/$key"
  mkdir -p "$dir/detail"
  doc="$work/$key.json"
  "$GADAK" --workspace gdk issue "$key" --json >"$doc"
  # Links are left out: the snapshot already drops a link to an unpublished issue.
  jq '{members: [], issues: [{issue_key: .key,
      summary: (.issue.summary // error("no summary in gadak issue --json")),
      labels: ((.issue.labels // []) + ["public"] | unique)}]}' \
    "$doc" >"$dir/bootstrap.json"
  jq '{attachments: [], comments: [], history: [], bodies: {}, linked_issues: [], description_adf}' \
    "$doc" >"$dir/detail/$key.json"
  if out="$(tools/backlog-scrub-check.sh "$dir" 2>&1 && bash scripts/scan-internal.sh --dir "$dir" 2>&1)"; then
    "$GADAK" --workspace gdk edit "$key" --label +public >/dev/null
    echo "$key: public"
  else
    echo "$key: NOT labelled" >&2
    printf '%s\n' "$out" | sed "s|$dir/||g; s/^/  /" >&2
    bad=1
  fi
done
exit "$bad"
