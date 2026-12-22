#!/usr/bin/env bash
# Live-Claude terminal-pane hero → docs/media/terminal-hero.mp4 (README
# and landing since 0.20; GADAK_TERMINAL_OUT redirects a scratch take).
#
# Unlike record-claude-drive.sh this is NOT a composite: there is no VHS half.
# Claude Code runs inside gadak's own terminal pane, so one Playwright
# recording of the app window holds both the agent and the board it moves.
#
# What this script owns, and why Playwright's webServer block cannot:
#   HOME       — the throwaway agent login built by prepare-claude-drive.sh.
#                The PTY inherits it, so `claude` in the pane runs as that
#                login and not as the operator (whose shell history, projects
#                and real paths would otherwise be one keystroke from frame).
#   GADAK_HOME — the frozen demo workspace the serve tab is watching. The
#                agent and the tab must be looking at the same mirror or the
#                clip is two unrelated halves.
#   cwd        — /private/tmp/…/workspace. Claude prints its cwd on boot; the
#                operator's home directory is exactly what MEDIA.md's privacy
#                rule keeps out of a public frame.
#   CLAUDE_*   — unset. This repo's own session exports them, and an inherited
#                CLAUDE_CODE_CHILD_SESSION opens the TUI with a banner.
#
# Live model. Requires ffmpeg, Playwright chromium, and a Claude Code login.
# Not part of `make media` — same reason as media-mcp and claude-drive.
#
# One take per language (GDK-1501 / GDK-1556). GADAK_MEDIA_LOCALE picks it,
# and it drives all three halves at once: the spec pins the UI from it
# (e2e/helpers.ts mediaLocale → forceLocale), this script applies that
# locale's fixture translation to the drive's mirror copy so the board under
# the localized chrome is in the same language, and export-terminal.sh reads
# it to name what it writes. Unset is `en` — the committed English fixture,
# untranslated.
#
# Usage:
#   bash e2e/demo/record-terminal-claude.sh                # prepare + record (en)
#   GADAK_MEDIA_LOCALE=ko bash e2e/demo/record-terminal-claude.sh
#   bash e2e/demo/record-terminal-claude.sh --skip-prepare # reuse the home
#
# Run `bash tools/tapes/prepare-claude-drive.sh --clean` afterwards — the
# isolated HOME holds a 0600 copy of this machine's credentials.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$ROOT"

SKIP_PREPARE=""
# --check: the same take as a test. It holds the same contract and exports no
# clip, so the committed media stays as it is; the video is left in the results.
CHECK=""
SCRIPTED=""
for arg in "$@"; do
  case "$arg" in
    --skip-prepare) SKIP_PREPARE=1 ;;
    --check) CHECK=1 ;;
    # Real Claude Code on a model of your own instead of a login:
    #   CLAUDE_DRIVE_MODEL_URL=http://127.0.0.1:8080 … --check
    # and with --scripted, written answers (scripted-model.mjs). Never a clip.
    --scripted) CHECK=1; SCRIPTED=1 ;;
    *) echo "record-terminal-claude: unknown argument '$arg'" >&2; exit 2 ;;
  esac
done
# What draws the pane (terminal.renderer), the same knob as the e2e suite's.
RENDERER="${GADAK_E2E_TERMINAL:-xterm}"
export GADAK_E2E_TERMINAL="$RENDERER"

# Inside serveProbePorts()' 7777-7797 sweep (cmd/gadak/views.go) on purpose,
# and off the e2e suite's 7877 on purpose. `views open` hands its hash through
# a one-shot file that the first poller to ask consumes, so a desktop window
# or a stray tab on the same serve silently eats it and the list never moves
# (measured 2026-08-26: written and gone in 240ms, three failed takes).
PORT="${GADAK_E2E_PORT:-7794}"
export GADAK_E2E_PORT="$PORT"

DRIVE_ROOT="/private/tmp/gadak-claude-drive"
AGENT_HOME="$DRIVE_ROOT/agent"
WORKSPACE="$AGENT_HOME/workspace"
GADAK_HOME_DIR="$DRIVE_ROOT/gadak-home"
BIN="$DRIVE_ROOT/bin/gadak"
# The take's workspace is the seeded mirror migrated onto the built-in
# tracker: the claim beat is a write, and the fixture's Jira credential
# cannot land one. Rebuilt per take (see the loop), served by name, and
# inherited by the pane shells through GADAK_WORKSPACE on the serve's env.
WS="nimbus"
ENV_SH="$ROOT/tools/tapes/.tmp/env-claude-drive.sh"
OUT="$ROOT/e2e/.tmp/terminal-claude"
RESULTS="$ROOT/e2e/.tmp/test-results-terminal-claude"
MAX_TAKES="${TERMINAL_CLAUDE_MAX_TAKES:-3}"

# The language of this take. Validated here rather than left to the spec's
# own throw, because the two halves that follow (the translation applied to
# the mirror, and the export's filenames) both key on it and a typo would
# otherwise reach them as "en".
LOCALE="${GADAK_MEDIA_LOCALE:-en}"
case "$LOCALE" in
  en|ko|ja) ;;
  *) echo "record-terminal-claude: GADAK_MEDIA_LOCALE must be en|ko|ja, got '$LOCALE'" >&2; exit 2 ;;
esac
export GADAK_MEDIA_LOCALE="$LOCALE"
STRINGS="${GADAK_DEMO_I18N_STRINGS:-$ROOT/examples/demo-i18n/$LOCALE.json}"
# Which language the drive's mirror is currently in. prepare-claude-drive.sh
# re-seeds it from examples/demo.db (English) and this file is dropped then;
# a translated seed writes it. --skip-prepare over a mirror already translated
# into *another* language is the one unrecoverable case — apply.py keys the
# display names by their English values, so a ja pass over a ko mirror would
# translate the prose and leave the priorities Korean. Refuse instead.
SEED_STAMP="$DRIVE_ROOT/.gadak-media-locale"

command -v ffmpeg >/dev/null || { echo "record-terminal-claude: ffmpeg required" >&2; exit 1; }
command -v ffprobe >/dev/null || { echo "record-terminal-claude: ffprobe required" >&2; exit 1; }
command -v claude >/dev/null || { echo "record-terminal-claude: claude CLI required" >&2; exit 1; }
[[ -x node_modules/.bin/playwright ]] || { echo "record-terminal-claude: playwright missing (npm ci)" >&2; exit 1; }

mkdir -p "$OUT"

if [[ -n "$SCRIPTED" ]]; then
  export CLAUDE_DRIVE_SCRIPTED=$((PORT + 1000))
  export CLAUDE_DRIVE_MODEL_URL="http://127.0.0.1:$CLAUDE_DRIVE_SCRIPTED"
fi

if [[ -z "$SKIP_PREPARE" ]]; then
  echo "record-terminal-claude: preparing isolated HOME + frozen GADAK_HOME…"
  bash tools/tapes/prepare-claude-drive.sh
  # The mirror is a fresh copy of examples/demo.db again, so whatever the
  # last run translated it into is gone.
  rm -f "$SEED_STAMP"
fi
[[ -f "$ENV_SH" ]] || { echo "record-terminal-claude: $ENV_SH missing — run without --skip-prepare" >&2; exit 1; }
[[ -x "$BIN" ]] || { echo "record-terminal-claude: $BIN missing — run without --skip-prepare" >&2; exit 1; }

# ── The mirror speaks the take's language (GDK-1556) ─────────────────────
# prepare-claude-drive.sh seeds $GADAK_HOME_DIR/gadak.db from
# examples/demo.db, which is English and must stay English — the whole e2e
# suite keys on its strings, and apply.py refuses to edit it in place for
# exactly that reason. The copy on the drive is not the fixture, so the
# translation goes there, once, before the per-take `migrate --from default`
# below rebuilds the nimbus workspace from it. Every take therefore sees a
# translated origin, not just a translated shell.
#
# The saved-filter string e2e/serve.sh localises ('Open in NMA') has no
# counterpart here: prepare-claude-drive.sh inserts nothing of its own into
# the mirror — its only writes are the sync_state / items / sources
# timestamps (tools/tapes/prepare-claude-drive.sh:110) — so the fixture is
# the whole of what the frame reads.
SEEDED="en"
[[ -f "$SEED_STAMP" ]] && SEEDED="$(tr -d '[:space:]' <"$SEED_STAMP")"
if [[ "$SEEDED" != "en" && "$SEEDED" != "$LOCALE" ]]; then
  echo "record-terminal-claude: the drive mirror at $GADAK_HOME_DIR is already translated to '$SEEDED', not '$LOCALE'." >&2
  echo "  re-run without --skip-prepare to re-seed it from examples/demo.db first." >&2
  exit 3
fi
if [[ "$LOCALE" == "en" ]]; then
  echo "record-terminal-claude: locale en — recording over the committed English fixture, no translation applied"
else
  [[ -f "$STRINGS" ]] || {
    echo "record-terminal-claude: locale $LOCALE has no translation file at $STRINGS" >&2
    echo "  write it (tools/demo-i18n/extract.py documents the ids) or point GADAK_DEMO_I18N_STRINGS at a partial one." >&2
    exit 2
  }
  echo "record-terminal-claude: locale $LOCALE — applying $STRINGS to $GADAK_HOME_DIR/gadak.db"
  python3 tools/demo-i18n/apply.py "$GADAK_HOME_DIR/gadak.db" "$LOCALE" --strings "$STRINGS"
  printf '%s\n' "$LOCALE" >"$SEED_STAMP"
fi

# prepare-claude-drive.sh trusts the *tape's* cwd (its agent workspace), but
# the pane does not open there. Where it opens has moved once already —
# GADAK_HOME first, then the PTY's $HOME (the agent home; GDK-1159's
# claude-pane-env.sh already says "the fixture repo lives at $HOME (the PTY
# cwd)") — and each move cost three takes to "Is this a project you
# trust?" (measured 2026-09-02: 3/3 rejected, 90s each, the dialog in
# every frame). So trust both candidates rather than guess which one this
# build starts in. Additive — the workspace entry the tapes rely on is left
# exactly as prepare wrote it.
python3 - "$AGENT_HOME/.claude.json" "$GADAK_HOME_DIR" "$GADAK_HOME_DIR/profiles/$WS" "$AGENT_HOME" <<'PY'
import json, sys

path, cwds = sys.argv[1], sys.argv[2:]
cfg = json.load(open(path))
projects = cfg.setdefault("projects", {})
for cwd in cwds:
    projects.setdefault(cwd, {}).update({
        "hasTrustDialogAccepted": True,
        "hasCompletedProjectOnboarding": True,
        "projectOnboardingSeenCount": 3,
        "allowedTools": ["Bash", "Write", "Read", "Edit", "Glob", "Grep"],
        "history": [],
        "mcpServers": {},
    })
json.dump(cfg, open(path, "w"), indent=2)
PY

echo "record-terminal-claude: building web UI…"
npm run build >"$OUT/build.log" 2>&1 || { tail -40 "$OUT/build.log" >&2; exit 1; }

# Nothing else may be on this port — not a listener, and not a *client*
# either. Any other gadak UI watching this serve would eat the one-shot focus
# the agent writes and the list would never move. Name what is there rather
# than killing it: which windows the operator has open is not this script's
# call. (awk counts, so an lsof with no matches is not a pipefail exit.)
busy="$(lsof -nP -iTCP:"$PORT" 2>/dev/null | awk 'NR > 1' || true)"
if [[ -n "$busy" ]]; then
  echo "record-terminal-claude: :${PORT} is in use — close these, or set GADAK_E2E_PORT" >&2
  printf '%s\n' "$busy" >&2
  exit 1
fi

start_serve() {
  echo "record-terminal-claude: serving $GADAK_HOME_DIR on 127.0.0.1:${PORT}"
  # The PTY the pane opens is a child of this process, so everything the
  # agent sees is set here — by sourcing the same env the tapes use, plus
  # the lines claude-pane-env.sh learned for the hero (GDK-1159): the tape
  # env sets HOME but not the shell, and the pane runs $SHELL — the
  # operator's zsh, whose ZDOTDIR rc files then print their own paths into
  # the first frame (measured 2026-09-02: "/Users/…/.zshenv: no such file"
  # above a starship prompt). /bin/sh with the e2e prompt fixture is a bare
  # `$`; NODE_EXTRA_CA_CERTS is the pair of mkcert warnings at claude boot.
  bash -c "set -a; . '$ENV_SH'; set +a; \
      export SHELL=/bin/sh ENV='$ROOT/e2e/demo/prompt.sh' GADAK_WORKSPACE='$WS'; unset ZDOTDIR NODE_EXTRA_CA_CERTS; \
      exec '$BIN' serve \
      --addr '127.0.0.1:${PORT}' --static '$ROOT/dist/app' --no-open --no-sync" \
    >"$OUT/serve.log" 2>&1 &
  echo $! >"$OUT/serve.pid"
  local i
  for i in $(seq 1 60); do
    if curl -sf "http://127.0.0.1:${PORT}/healthz" >/dev/null; then
      echo "record-terminal-claude: healthz ok"
      return 0
    fi
    sleep 0.25
  done
  echo "record-terminal-claude: serve did not become healthy" >&2
  cat "$OUT/serve.log" >&2 || true
  return 1
}

stop_model() {
  if [[ -f "$OUT/model.pid" ]]; then
    kill "$(cat "$OUT/model.pid")" 2>/dev/null || true
    rm -f "$OUT/model.pid"
  fi
}

start_model() {
  [[ -n "$SCRIPTED" ]] || return 0
  node e2e/demo/scripted-model.mjs "$CLAUDE_DRIVE_SCRIPTED" "$WORKSPACE" \
    examples/dashboards/label-ratio.html >"$OUT/model.log" 2>&1 &
  echo $! >"$OUT/model.pid"
}

stop_serve() {
  if [[ -f "$OUT/serve.pid" ]]; then
    kill "$(cat "$OUT/serve.pid")" 2>/dev/null || true
    rm -f "$OUT/serve.pid"
  fi
  local pids
  pids="$(lsof -tiTCP:"$PORT" -sTCP:LISTEN 2>/dev/null || true)"
  # shellcheck disable=SC2086
  [[ -n "$pids" ]] && kill $pids 2>/dev/null || true
}
trap "stop_serve; stop_model" EXIT
start_model

# The result contract, checked against the workspace rather than the video: a
# take that only *looks* right is the failure mode a live model produces. The
# dashboard is the durable half — the focus hash is consumed on delivery, so
# the spec's own assertion (the list stopped saying what it said at rest) is
# what proves beat 4, and this proves beat 5.
validate_take() {
  local dash
  dash="$(GADAK_HOME="$GADAK_HOME_DIR" "$BIN" --workspace "$WS" dashboards list --json 2>/dev/null || true)"
  if [[ -z "$dash" || "$dash" == "[]" ]]; then
    echo "record-terminal-claude: no dashboard saved in this take" >&2
    return 1
  fi
  return 0
}

take=1
while (( take <= MAX_TAKES )); do
  echo "record-terminal-claude: === take ${take}/${MAX_TAKES} (locale ${LOCALE}) ==="
  rm -rf "$RESULTS"
  # Each take starts clean: a dashboard left by take 1 would pass take 2's
  # contract without the agent doing anything. Dashboards, visits and search
  # history all live in local.db, which the app recreates — deleting it is the
  # whole reset, and it needs no parsing of anything.
  rm -f "$GADAK_HOME_DIR"/local.db "$GADAK_HOME_DIR"/local.db-wal "$GADAK_HOME_DIR"/local.db-shm
  # …and the workspace itself: the claim beat writes to the origin, so a
  # second take would find NMA-140 already taken. A fresh migrate is the
  # reset (about ten seconds), and it leaves the root mirror untouched.
  rm -rf "$GADAK_HOME_DIR/profiles/$WS"
  echo "record-terminal-claude: migrating the mirror onto the built-in tracker (workspace $WS)…"
  GADAK_HOME="$GADAK_HOME_DIR" "$BIN" --workspace "$WS" migrate --from default --skip-attachments >"$OUT/migrate-${take}.log" 2>&1

  # The fixture translation covers the mirror's *prose* — titles,
  # descriptions, comments, pages. The catalog display names (status, issue
  # type) do not survive the hop onto the built-in tracker: issuetap stores
  # ids and overlays the names in the origin's own language, so a migrated
  # workspace serves English ones whatever the source said. Measured
  # 2026-09-08 on a ko drive: 진행 중 titles under `In Progress` / `Epic`
  # chips. The knob is the workspace's own (GDK-597), and `sync` notices the
  # change and rebuilds ("locale changed en → ko: rebuilding the mirror").
  #
  # Priority names follow the locale as well since GDK-1596 (the ko take's
  # `우선순위 Medium` was the measured miss; issuetap's embedded role had
  # pinned them to English). The two board statuses issuetap leaves
  # untranslated in every locale (`Backlog`, `Selected for Development`)
  # still stay English — that is the origin modelling Jira, not the take
  # leaking its recorder's language.
  if [[ "$LOCALE" != "en" ]]; then
    echo "record-terminal-claude: workspace $WS locale → $LOCALE (display names follow it)"
    GADAK_HOME="$GADAK_HOME_DIR" "$BIN" --workspace "$WS" config set locale "$LOCALE" >>"$OUT/migrate-${take}.log" 2>&1
    GADAK_HOME="$GADAK_HOME_DIR" "$BIN" --workspace "$WS" sync >>"$OUT/migrate-${take}.log" 2>&1
  fi

  echo "record-terminal-claude: terminal.renderer = ${RENDERER}"
  GADAK_HOME="$GADAK_HOME_DIR" "$BIN" --workspace "$WS" config set terminal.renderer "$RENDERER" >>"$OUT/migrate-${take}.log" 2>&1

  stop_serve
  start_serve

  if GADAK_MEDIA=1 ./node_modules/.bin/playwright test \
      --config e2e/demo/terminal-claude.config.ts 2>&1 | tee "$OUT/take-${take}.log"; then
    if validate_take; then
      echo "record-terminal-claude: take ${take} holds the contract"
      break
    fi
  fi
  echo "record-terminal-claude: take ${take} rejected"
  take=$(( take + 1 ))
done

if (( take > MAX_TAKES )); then
  echo "record-terminal-claude: no take held the contract in ${MAX_TAKES} tries" >&2
  exit 1
fi

stop_serve
if [[ -n "$CHECK" ]]; then
  echo "record-terminal-claude: check passed with ${RENDERER} (locale ${LOCALE}); video under $RESULTS"
  echo "record-terminal-claude: remember — bash tools/tapes/prepare-claude-drive.sh --clean"
  exit 0
fi
GADAK_TERMINAL_RESULTS="$RESULTS" bash e2e/demo/export-terminal.sh
echo "record-terminal-claude: remember — bash tools/tapes/prepare-claude-drive.sh --clean"
