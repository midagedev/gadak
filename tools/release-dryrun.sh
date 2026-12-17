#!/usr/bin/env bash
# Walk the GoReleaser path without publishing anything (GDK-1980).
#
# The release workflow is the only other place that runs it, so a dirty tree
# or a broken hook used to surface after the tag was already public (v0.23.0,
# run 35182112534). Run this on the commit you are about to tag.
#
#   bash tools/release-dryrun.sh
#
# Same order as .github/workflows/release.yml: web bundle, phone bundle, clean
# tree, GoReleaser. Output lands in .release/ (gitignored).
set -euo pipefail
cd "$(dirname "$0")/.."

command -v goreleaser >/dev/null || {
  echo "release-dryrun: goreleaser is not installed (brew install goreleaser)" >&2
  exit 2
}

require_clean() {
  local dirty
  dirty="$(git status --porcelain)"
  if [[ -n "$dirty" ]]; then
    echo "release-dryrun: $1" >&2
    echo "$dirty" >&2
    exit 1
  fi
}

require_clean "commit or stash first — GoReleaser refuses a dirty tree:"
npm run build
test -d dist/app
make phone
test -f dist/phone/index.html
require_clean "the bundle builds left tracked files changed:"

# The tap's deploy key is a release-workflow secret. The formula's template
# reads it before --skip=publish has a say, so stand in a value that is
# never sent anywhere.
TAP_DEPLOY_KEY="${TAP_DEPLOY_KEY:-dry-run-not-sent}" \
  goreleaser release --snapshot --clean --skip=publish
require_clean "GoReleaser's own hooks left tracked files changed:"
echo "release-dryrun: ok — $(git describe --tags --always)"
