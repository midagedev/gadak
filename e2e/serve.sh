#!/usr/bin/env bash
# Idempotent fixture + server for Playwright E2E.
# Builds the binary and UI, seeds e2e/.tmp/home-${PORT} from the committed fixture
# (examples/demo.db, or the Linear one when GADAK_SEED_DB points at it), injects
# the Jira fixture's seed rows, then serves on 127.0.0.1:${PORT}.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

# Single owner with e2e/helpers.ts e2eServePort(): GADAK_E2E_PORT, default 7877.
# The served-artifact stamp is keyed on this value so a port change moves the
# stamp with the process. Home is port-suffixed so two listeners do not share a db.
PORT="${GADAK_E2E_PORT:-7877}"
if ! [[ "$PORT" =~ ^[1-9][0-9]*$ ]] || [ "$PORT" -gt 65535 ]; then
  echo "[e2e] GADAK_E2E_PORT must be an integer 1-65535, got ${PORT}" >&2
  exit 1
fi
# Already consumed as PORT. gadak serve/status log unknown GADAK_* names.
unset GADAK_E2E_PORT

# GDK-1757: fail before the build, not after it. A port held by another
# worktree's serve (or any stray listener) used to surface only when
# `gadak serve` hit EADDRINUSE minutes later, naming nobody — after the go
# build, the UI build and the fixture seeding had all run. The healthy-reuse
# case never reaches this script: playwright's reuseExistingServer adopts a
# healthz-answering serve before running its command, and the stamp check in
# e2e/helpers.ts globalSetup is that path's honesty gate. This probe owns the
# other half — a listener reuseExistingServer refused — and names port, pid
# and stamped worktree before any build starts.
node "$ROOT/e2e/port-held.mjs" "$PORT"
# The other three e2e knobs are read below and then dropped for the same
# reason: the pane shells inherit the serve's env, and an unknown GADAK_*
# name is a warning line in the first frame of a recording.
E2E_SHELL="${GADAK_E2E_SHELL:-}"
E2E_ORIGIN="${GADAK_E2E_ORIGIN:-}"
E2E_TERMINAL="${GADAK_E2E_TERMINAL:-}"
unset GADAK_E2E_SHELL GADAK_E2E_ORIGIN GADAK_E2E_TERMINAL

TMP="$ROOT/e2e/.tmp"
HOME_DIR="$TMP/home-${PORT}"
# Port-keyed binary: one worktree runs two serves now (the suite's second
# port serves the Linear fixture, e2e/linear.spec.ts), and `go build -o`
# links in place — two linkers writing one name can hand a server a torn
# binary, and rebuilding over a name a running server was exec'd from
# truncates its text. The hardlink below keeps the classic e2e/.tmp/gadak
# name alive for the scripts that execute it directly (tools/tapes/
# prepare-promo.sh, e2e/demo/record-roundtrip.sh, record-hero-desk.sh);
# each rebuild lands on a fresh inode, so the swap never disturbs a
# running process.
BIN="$TMP/gadak-${PORT}"
DB="$HOME_DIR/gadak.db"
CFG="$HOME_DIR/config.json"
# Media recordings can scale the fixture up (e2e/demo/scale-demo.spec.ts
# records the 20k-issue flagship over a `gadak snapshot --scale` copy).
# The e2e suite never sets this, so its seed stays the committed fixture.
SEED_DB="${GADAK_SEED_DB:-$ROOT/examples/demo.db}"

mkdir -p "$TMP" "$HOME_DIR"

# GDK-1555: the serve's /healthz has to prove which sources built it, so the
# digest line is computed before the build and its hash stamped into the
# binary (-X main.buildDigest), together with the head itself
# (-X main.buildCommit — Go's buildvcs stamps nothing in a linked worktree,
# and this suite runs from worktrees). The same line feeds the port-keyed
# stamp below, so there is one git pass and one truth; the stamp keeps its
# shell=/origin=/seed= qualifiers, which are run facts the binary cannot know.
SERVED="$(bash "$ROOT/e2e/served-digest.sh")"
BUILD_COMMIT="$(printf '%s' "$SERVED" | awk '{print $1}')"
BUILD_DIGEST="$(printf '%s' "$SERVED" | awk '{print $2}')"
echo "[e2e] building gadak binary (commit ${BUILD_COMMIT} digest ${BUILD_DIGEST})…"
CGO_ENABLED=0 go build -ldflags "-X main.buildCommit=${BUILD_COMMIT} -X main.buildDigest=${BUILD_DIGEST}" -o "$BIN" ./cmd/gadak
ln -f "$BIN" "$TMP/gadak" 2>/dev/null || true

echo "[e2e] building web UI…"
npm run build

echo "[e2e] seeding home from ${SEED_DB}…"
cp -f "$SEED_DB" "$DB"
# Drop any leftover WAL/SHM from a previous run so sqlite opens cleanly.
rm -f "${DB}-wal" "${DB}-shm"
# GDK-105 moved personal state (saved views, visits, search history) out of the
# mirror into local.db, and this reseed did not follow it: a spec that saves a
# server-side view left it in place, so the next local run started with an extra
# saved view. Measured — palette.spec.ts saw three "Saved view" rows because a
# previous run's `Shot triage <ts>` (view-delete.spec.ts) was still there. CI
# never saw it: a fresh runner has no previous run. A fixture is fresh or it is
# not, so local.db is seeded here too — by deletion, since the app creates it.
# The reading history is written back in below, once the binary has made the
# file; it is derived from the mirror being served rather than committed, so a
# scaled or translated take gets a history that names its own keys.
rm -f "$HOME_DIR/local.db" "$HOME_DIR/local.db-wal" "$HOME_DIR/local.db-shm"

# Which origin the seeded mirror speaks decides the config below and gates
# the Jira-only seed rows further down (their keys, source ids and saved
# queries are the Jira mirror's; on a Linear home they would render as dead
# sidebar entries). The mirror's own sources row is the single owner of
# that fact — not the file name — so a translated or scaled copy of either
# fixture keeps behaving like its origin.
SEED_KIND="$(sqlite3 "$DB" "SELECT kind FROM sources WHERE kind = 'linear' LIMIT 1" 2>/dev/null || true)"

# Demo projects + deploy/teamGroups surfaces. The credential is fake — nothing
# in the suite talks to Jira — but its presence must unlock the write UI
# (me/ → email → identified), which is asserted in detail.spec.ts.
# GDK-1729: the config carried an email but no account id, and
# store.IsSelfActor matches on the account id (or a display name), so nothing
# in the served mirror was ever "mine" — the retro resume cell, one of four
# summary numbers, was a dash in every e2e run and every recording. The id is
# read out of the mirror being served rather than written down here, so it
# cannot drift from a regenerated fixture; `gadak demo` derives it the same way
# from the same email (cmd/gadak/demo.go demoUserEmail).
E2E_EMAIL="dana@example.com"
E2E_ACCOUNT_ID="$(sqlite3 "$DB" "SELECT assignee_id FROM issues_full WHERE assignee_email = '$E2E_EMAIL' AND assignee_id != '' LIMIT 1" 2>/dev/null || true)"
if [ -z "$E2E_ACCOUNT_ID" ]; then
  echo "[e2e] warning: the fixture has no account id for $E2E_EMAIL; the retro resume row will stay empty" >&2
fi

if [ "$SEED_KIND" = "linear" ]; then
  # Linear home (the suite's second port, e2e/linear.spec.ts). `kind` drives
  # OriginType and every tracker-naming surface; carrying a Jira site/token
  # here would sneak the Jira surfaces back in (the crossover GDK-1308
  # removed). The fake key plays the fake token's role above — a present
  # credential, never used against any network. Note it flips
  # HasCredential, not originWritable: that bool mirrors
  # HasAtlassianCredential (the Jira-family predicate) and stays false
  # here by design (internal/server/settings.go).
  cat >"$CFG" <<EOF
{
  "kind": "linear",
  "email": "$E2E_EMAIL",
  "account_id": "$E2E_ACCOUNT_ID",
  "linear": { "apiKey": "e2e-linear-key" },
  "projects": ["LNX", "LNM"],
  "staleThresholdHours": 72
}
EOF
else
cat >"$CFG" <<EOF
{
  "site": "https://nimbus.example.com",
  "email": "$E2E_EMAIL",
  "account_id": "$E2E_ACCOUNT_ID",
  "token": "e2e-fake-token",
  "projects": ["NMB", "NMA", "NMS"],
  "features": {
    "deploy": true,
    "teamGroups": true
  },
  "groupLabels": {
    "backend": "Backend"
  },
  "groupColors": {
    "backend": "#3b82f6"
  },
  "groupRules": [
    {
      "group": "backend",
      "labels": ["performance", "api"]
    }
  ],
  "staleThresholdHours": 72
}
EOF
fi

# GADAK_E2E_SHELL points every pane session at a chosen shell (settings block
# terminal.shell, GDK-896). The suite never sets it, so a normal run still gets
# $SHELL. `npm run test:e2e:wide-prompt` sets it to e2e/ci-shell.sh, which is
# how the Linux CI runner's 24-column prompt — and the line wrapping that comes
# with it — is reproduced on a developer's machine.
if [ -n "$E2E_SHELL" ]; then
  SHELL_ABS="$(cd "$(dirname "$E2E_SHELL")" && pwd)/$(basename "$E2E_SHELL")"
  if [ ! -x "$SHELL_ABS" ]; then
    echo "[e2e] GADAK_E2E_SHELL=${E2E_SHELL} is not an executable file" >&2
    exit 1
  fi
  echo "[e2e] terminal.shell = ${SHELL_ABS} (GADAK_E2E_SHELL)"
  CFG_PATH="$CFG" CFG_SHELL="$SHELL_ABS" node --input-type=module -e '
    import { readFileSync, writeFileSync } from "node:fs"
    const cfg = JSON.parse(readFileSync(process.env.CFG_PATH, "utf8"))
    cfg.terminal = { ...(cfg.terminal ?? {}), shell: process.env.CFG_SHELL }
    writeFileSync(process.env.CFG_PATH, JSON.stringify(cfg, null, 2) + "\n")
  '
fi

# GADAK_E2E_TERMINAL picks what draws the pane (terminal.renderer): the
# terminal specs hold for each renderer. `npm run test:e2e:canvas` sets it.
if [ -n "$E2E_TERMINAL" ]; then
  echo "[e2e] terminal.renderer = ${E2E_TERMINAL} (GADAK_E2E_TERMINAL)"
  CFG_PATH="$CFG" CFG_TERMINAL="$E2E_TERMINAL" node --input-type=module -e '
    import { readFileSync, writeFileSync } from "node:fs"
    const cfg = JSON.parse(readFileSync(process.env.CFG_PATH, "utf8"))
    cfg.terminal = { ...(cfg.terminal ?? {}), renderer: process.env.CFG_TERMINAL }
    writeFileSync(process.env.CFG_PATH, JSON.stringify(cfg, null, 2) + "\n")
  '
fi

# Recordings (not tests) freshen the sync clock: the committed snapshot ages, and
# a demo that opens with "Sync delayed" reads as a defect rather than as the
# freshness guard it is. Tests leave it unset so their timestamps stay fixed.
if [ -n "${GADAK_FRESHEN:-}" ]; then
  echo "[e2e] freshening sync clock (GADAK_FRESHEN)…"
  sqlite3 "$DB" "UPDATE sync_state SET watermark = strftime('%Y-%m-%dT%H:%M:%S.000Z','now'),
                                       last_full_sync_at = strftime('%Y-%m-%dT%H:%M:%S.000Z','now'),
                                       last_error = NULL;
                 UPDATE items SET synced_at = strftime('%Y-%m-%dT%H:%M:%S.000Z','now');
                 UPDATE sources SET synced_at = strftime('%Y-%m-%dT%H:%M:%S.000Z','now');"
fi

# Open the copy so repairItemsFTS rebuilds the portable snapshot's items_fts
# (Datasette Lite drops contentless_delete; the inject SQL below writes).
# Schema lag is a hard fail: Open on this copy used to hide a stale
# examples/demo.db and keep e2e green (GDK-671).
echo "[e2e] opening fixture copy (FTS repair for writable e2e home)…"
GADAK_HOME="$HOME_DIR" "$BIN" status >/dev/null
have="$(sqlite3 "$SEED_DB" "PRAGMA user_version")"
want="$(sqlite3 "$DB" "PRAGMA user_version")"
if [ "$have" != "$want" ]; then
  echo "[e2e] ${SEED_DB} PRAGMA user_version=${have}; this binary's mirror is ${want}." >&2
  echo "[e2e] Rebaseline the committed fixture (make demo-fixture, or make demo-linear-fixture for the Linear one). serve.sh does not migrate over a stale file." >&2
  exit 1
fi

# GDK-1720: `gadak retro` reads sessions, resume and seen-vs-touched off
# local.visits, and nothing in the pipeline ever wrote them — so the demo, every
# recording and every e2e run showed an empty history on the one surface built
# on it, and no spec could tell a working retro from a broken one. The seeder is
# deterministic and reads the mirror it is given, so every key it names exists
# and the reads sit inside that mirror's own window. Reading history only: saved
# views, searches and recents stay empty, which is what the reseed above buys.
echo "[e2e] seeding local.db browsing history…"
python3 "$ROOT/tools/seed-local/seed.py" "$DB" "$HOME_DIR/local.db"

# Everything from here to the end of the agent-bot block is the Jira
# fixture's own seed: the saved query and deploy/teamGroups config above,
# NMB-110/NMB-139 keys, jira:-prefixed ids. None of it exists in the Linear
# mirror. The guard body is deliberately left at column 0 — the SQL heredoc
# terminators must sit at line start, so re-indenting would change the SQL.
if [ "$SEED_KIND" = "linear" ]; then
  echo "[e2e] linear fixture: skipping the Jira-only seed rows (saved query, deploy enrichment, api_usage, agent bot)"
else
echo "[e2e] injecting deploy enrichment on NMB-110…"
sqlite3 "$DB" <<'SQL'
INSERT INTO source_queries
  (id, source_id, external_id, name, query_text, config, favourite, owner, applied, unsupported, updated_at)
VALUES (
  'jira:e2e-open-nma',
  'jira',
  'e2e-open-nma',
  'Open in NMA',
  'project = NMA AND statusCategory = "In Progress"',
  '{"filters":{"jira_project":["NMA"],"status_category":["inprogress"]},"display":{"group_by":"status_category"}}',
  1,
  'Dana',
  '["project","statusCategory"]',
  '[]',
  datetime('now')
)
ON CONFLICT(id) DO UPDATE SET
  name = excluded.name,
  query_text = excluded.query_text,
  config = excluded.config;

INSERT INTO enrichments (key, kind, payload, source, updated_at)
VALUES (
  'NMB-110',
  'deploy',
  '{"status":{"state":"qa","label":"QA verifiable"},"detail":{"state":"qa"}}',
  'e2e-fixture',
  datetime('now')
)
ON CONFLICT(key, kind) DO UPDATE SET
  payload = excluded.payload,
  source = excluded.source,
  updated_at = excluded.updated_at;

UPDATE sync_state SET version = version + 1;

SQL

# api_usage lives in local.db, not the mirror (GDK-1906): the counters are our
# own and the origin cannot regenerate them, so they must survive the `rm
# gadak.db` the docs teach. local.db already carries the table by here — the
# `$BIN status` above opened the mirror, and that is what creates and migrates
# local.db (store.EnsureLocal). Seeding the mirror's frozen leftover instead
# would leave the settings panel reading an empty local table, which is exactly
# how this seed failed once.
echo "[e2e] seeding local.db api_usage…"
sqlite3 "$HOME_DIR/local.db" <<'SQL'
-- One day of call volume so the settings panel's "Jira calls" row has something
-- to show. The row hides itself at zero, so without this the spec would pass
-- against a panel that lost the row entirely.
-- Two days, and that is the whole point (GDK-1592). The panel's "N today"
-- figure is computed at request time against the UTC day, while this seed runs
-- once at serve start: a shard that starts before 00:00 UTC and reaches the
-- settings spec after the rollover read a "today" row holding only the handful
-- of calls earlier tests had made, and "12 today" does not match the spec's
-- four digits. Seeding tomorrow as well means the row that becomes today after
-- a rollover already carries the four digits (measured both ways: the old seed
-- shifted a day back fails the spec, this pair passes in either position).
-- Throttling stays on one day only: the panel sums throttled across the
-- window, and the spec asserts "2".
INSERT INTO api_usage (day, requests, throttled, server_errors, retries, wait_ms, last_throttled_at)
VALUES
  (strftime('%Y-%m-%d','now'), 1204, 2, 0, 3, 4500, strftime('%Y-%m-%dT%H:%M:%S.000Z','now')),
  (strftime('%Y-%m-%d','now','+1 day'), 1204, 0, 0, 0, 0, NULL)
ON CONFLICT(day) DO UPDATE SET
  requests = excluded.requests,
  throttled = excluded.throttled,
  retries = excluded.retries,
  wait_ms = excluded.wait_ms,
  last_throttled_at = excluded.last_throttled_at;
SQL

# A ko/ja media take (GADAK_MEDIA_LOCALE, e2e/helpers.ts mediaLocale) records a
# translated mirror (GDK-1556); the seeded Jira filter is the one string above
# that lives in this script rather than in the fixture, so it follows the
# locale here. The e2e suite never sets the variable and keeps 'Open in NMA'.
case "${GADAK_MEDIA_LOCALE:-en}" in
  ko) sqlite3 "$DB" "UPDATE source_queries SET name = 'NMA 진행 중' WHERE id = 'jira:e2e-open-nma'" ;;
  ja) sqlite3 "$DB" "UPDATE source_queries SET name = 'NMA 進行中' WHERE id = 'jira:e2e-open-nma'" ;;
esac

# GDK-590: one agent worker with real touches. The demo snapshot predates the
# bot surface entirely (no users rows, no dev_links, every comment human), so
# the badge / actor filter / linked-by / duration chip specs have nothing to
# see without this. Touches land on NMB-112 and NMB-139 — keys no other spec
# references, and both already have in-progress history so NMB-139's duration
# chip has a deterministic wait (created -> first in-progress, both the
# fixture's own stamps; bots.spec.ts asserts the rendered value).
#
# The stamps below are derived from each issue's own columns rather than
# written as constants. They used to be literals from a 2026-07-20 regen, and
# a regen that re-times the fixture (GDK-1720 widened every issue's history
# from seconds to days) left them a month in front of the issues they belong
# to — a bot comment posted before its issue existed, on the one mirror the
# demo shows. Derived, they follow whatever `make demo-fixture` last produced.
echo "[e2e] injecting agent worker (acc-e2e-bot) touching NMB-112 / NMB-139…"
sqlite3 "$DB" <<'SQL'
INSERT INTO users (source_id, account_id, name, email, account_type)
VALUES ('jira', 'acc-e2e-bot', 'Claude (build 1)', '', 'agent')
ON CONFLICT(source_id, account_id) DO UPDATE SET
  name = excluded.name,
  account_type = excluded.account_type;

INSERT INTO comments (id, item_id, external_id, author, author_id, body_text, created_at)
VALUES
  ('jira:c-e2e-bot-1', 'jira:10317', 'c-e2e-bot-1', 'Claude (build 1)', 'acc-e2e-bot',
   'claimed from the triage queue; reproducing on staging now',
   (SELECT strftime('%Y-%m-%dT%H:%M:%S.000Z', julianday(replace(created_at,'Z','')) + 0.5)
      FROM issues_raw WHERE key = 'NMB-112')),
  ('jira:c-e2e-bot-2', 'jira:10344', 'c-e2e-bot-2', 'Claude (build 1)', 'acc-e2e-bot',
   'fix up — PR linked from the dev panel',
   (SELECT strftime('%Y-%m-%dT%H:%M:%S.000Z',
                    julianday(replace(COALESCE(started_at, created_at),'Z','')) + 0.25)
      FROM issues_raw WHERE key = 'NMB-139'))
-- comments is keyed (item_id, id) since schemaV39 (GDK-1179).
ON CONFLICT(item_id, id) DO UPDATE SET
  body_text = excluded.body_text;

-- comments rows ride the detail payload; the list column is stored, so the
-- row count and the badge it implies have to agree.
-- issues is a view since schemaV41 (GDK-1258); writes go to issues_raw.
UPDATE issues_raw SET comment_count = comment_count + 1 WHERE key IN ('NMB-112', 'NMB-139');

-- A dev-panel link the bot attached to a human's PR (GDK-589's two axes):
-- author is the PR author, actor is who linked it.
INSERT INTO dev_links (item_id, kind, external_id, url, title, status, author, actor, actor_name, branch, updated_at)
VALUES ('jira:10344', 'pullrequest', 'e2e-pr-9',
        'https://github.com/acme/api/pull/9', 'fix(NMB-139): retry budget for upload', 'open',
        'human-dev', 'acc-e2e-bot', 'Claude (build 1)', 'fix/nmb-139-retry',
        (SELECT strftime('%Y-%m-%dT%H:%M:%S.000Z',
                         julianday(replace(COALESCE(started_at, created_at),'Z','')) + 0.24)
           FROM issues_raw WHERE key = 'NMB-139'))
ON CONFLICT(item_id, url) DO UPDATE SET
  actor = excluded.actor,
  actor_name = excluded.actor_name;

UPDATE sync_state SET version = version + 1;
SQL
fi

export GADAK_HOME="$HOME_DIR"

# GDK-1975: pin the serve's request-path clock to the fixture's own latest
# write, so every computed answer — retro by-sprint, burn-up, flow, JQL
# now-clauses — matches the committed mirror whatever day the suite runs
# (Sprint 43 starts 2026-09-17; on the wall that date arrived, and the retro
# spec saw three columns where the fixture promises two). Computed from the
# seed db actually served (GADAK_SEED_DB may point at the Linear fixture),
# so the fixture and its clock move in one commit; the same MAX(updated_at)
# anchor the Go fixture tests use (internal/snapshot fixtureNow). Not one
# of the GADAK_E2E_* names unset above: GADAK_CLOCK is a real runtime name
# the serve reads (internal/server serverClock), so it must survive into
# the exec. sqlite3 is already load-bearing for the seed path above; if it
# is somehow missing, the literal below (the fixture's value at GDK-1975)
# keeps the serve pinned rather than silently on the wall.
FIXTURE_CLOCK="$(sqlite3 "$SEED_DB" "SELECT max(updated_at) FROM items" 2>/dev/null || true)"
export GADAK_CLOCK="${FIXTURE_CLOCK:-2026-09-10T00:00:00.143Z}"

WORKTREE="$(git rev-parse --show-toplevel)"
DIGEST="$SERVED"
# The shell the pane's sessions get is not a git fact, so served-digest.sh
# cannot see it — but it changes what the suite measures, and
# reuseExistingServer would otherwise hand a wide-prompt run the server a
# plain run left behind. Fold it in so the stamp mismatch says so out loud.
if [ -n "$E2E_SHELL" ]; then
  DIGEST="${DIGEST} shell=${E2E_SHELL}"
fi
if [ -n "$E2E_TERMINAL" ]; then
  DIGEST="${DIGEST} terminal=${E2E_TERMINAL}"
fi
if [ -n "$E2E_ORIGIN" ]; then
  DIGEST="${DIGEST} origin=${E2E_ORIGIN}"
fi
# The fixture being served is part of what the stamp promises: the port pins
# which KIND of server answers, this pins WHAT it serves, so a stale reuse
# across runs that served different fixtures fails assertServedArtifact
# instead of quietly handing the suite the previous mirror.
DIGEST="${DIGEST} seed=$(basename "$SEED_DB")"
STAMP="${TMPDIR:-/tmp}/gadak-e2e-served-${PORT}.json"
echo "[e2e] served worktree ${WORKTREE} digest ${DIGEST}"
STAMP_PATH="$STAMP" STAMP_WORKTREE="$WORKTREE" STAMP_DIGEST="$DIGEST" STAMP_PID="$$" node --input-type=module -e '
  import { writeFileSync } from "node:fs"
  // pid is the serve process: the exec below keeps the same PID, so $$
  // written before it stays the listener a later run must name and kill
  // (GDK-1757). Older stamps without it keep working — the field is
  // optional on the reading side (e2e/helpers.ts parseServedStamp).
  writeFileSync(process.env.STAMP_PATH, JSON.stringify({
    worktree: process.env.STAMP_WORKTREE,
    digest: process.env.STAMP_DIGEST,
    pid: Number(process.env.STAMP_PID),
  }) + "\n")
'
echo "[e2e] serving on 127.0.0.1:${PORT} (GADAK_HOME=$GADAK_HOME)…"
# The snapshot references attachments whose bytes cannot be proxied (the fixture
# credential is fake), so seed the cache from the committed images. Without this
# the browser logs 502s and the console-hygiene spec fails.
# --no-sync: the fixture credential is fake; starting the watch loop would
# hammer a non-existent Jira and fail every tick.
# GADAK_E2E_ORIGIN=builtin (recordings, GDK-1353): the take needs a write
# that lands — `gadak claim` on camera — and the fixture credential cannot
# reach any Jira. So the seeded mirror is migrated into a workspace on the
# built-in tracker (`nimbus`, sidebar header reads the name and no host)
# and the serve runs *that* workspace. GADAK_WORKSPACE is set on the exec,
# not exported above it: the seeding and the FTS repair are the root
# mirror's, and the pane shells inherit the serve's env (internal/term
# Create), so a `gadak` typed in the pane lands on the same workspace the
# window shows. The suite never sets this; its origin stays connected.
if [ "$E2E_ORIGIN" = "builtin" ]; then
  echo "[e2e] migrating the mirror into the built-in tracker (workspace nimbus)…"
  rm -rf "$HOME_DIR/profiles/nimbus"
  GADAK_HOME="$HOME_DIR" "$BIN" --workspace nimbus migrate --from default --skip-attachments >/dev/null
  # local.db sits beside the mirror (store.LocalPath), so the workspace the
  # take actually serves has its own — seed that one too or the recording's
  # retro is the empty one again.
  GADAK_HOME="$HOME_DIR" GADAK_WORKSPACE=nimbus "$BIN" status >/dev/null
  python3 "$ROOT/tools/seed-local/seed.py" \
    "$HOME_DIR/profiles/nimbus/gadak.db" "$HOME_DIR/profiles/nimbus/local.db"
  # The person at the keyboard is the origin's own user. A recording is
  # usually started from a Claude Code session, whose CLAUDECODE=1 the pane
  # would inherit and gadak's actor ladder would read as "this write is the
  # agent's" (internal/config/actor.go) — measured: the claim's avatar came
  # up "CC". Only the `claude` the take itself starts should carry that.
  for v in "${!CLAUDE@}"; do unset "$v"; done
  exec env GADAK_WORKSPACE=nimbus "$BIN" serve --addr 127.0.0.1:${PORT} --static dist/app --no-open --no-sync \
    --import-attachments "$ROOT/examples/attachments"
fi
exec "$BIN" serve --addr 127.0.0.1:${PORT} --static dist/app --no-open --no-sync \
  --import-attachments "$ROOT/examples/attachments"
