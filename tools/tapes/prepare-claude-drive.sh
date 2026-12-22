#!/usr/bin/env bash
# Isolated HOME + frozen GADAK_HOME for tools/tapes/claude-drive.tape.
#
# Sibling of prepare-agent.sh (credential copy, onboarding skip, CLAUDE_*
# unset) and prepare.sh (demo.db seed, fake credential, env.sh). The take
# runs a live Claude Code session that must drive the SAME GADAK_HOME the
# serve tab is watching — so unlike pin-demo.sh we do NOT copy the mirror
# into $HOME/.gadak.
#
# Usage:
#   bash tools/tapes/prepare-claude-drive.sh           # seed + skill install
#   bash tools/tapes/prepare-claude-drive.sh --clean   # drop the throwaway dir
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
MAIN_SKILL="$ROOT/skills/gadak/SKILL.md"
DRIVE_ROOT="/private/tmp/gadak-claude-drive"
AGENT_HOME="$DRIVE_ROOT/agent"
WORKSPACE="$AGENT_HOME/workspace"
GADAK_HOME_DIR="$DRIVE_ROOT/gadak-home"
BIN_DIR="$DRIVE_ROOT/bin"
BIN="$BIN_DIR/gadak"
TMP="$ROOT/tools/tapes/.tmp"
ENV_SH="$TMP/env-claude-drive.sh"
REAL_HOME="${REAL_HOME:-$HOME}"
PORT="${GADAK_E2E_PORT:-7796}"   # matches record-claude-drive.sh's landscape default

if [[ "${1:-}" == "--clean" ]]; then
  rm -rf "$DRIVE_ROOT"
  echo "[claude-drive] removed $DRIVE_ROOT (credential copy included)"
  exit 0
fi

# Claude Code 2.1+ stores oauth in the macOS keychain (service
# "Claude Code-credentials") and no longer writes ~/.claude/.credentials.json.
# Isolated HOME cannot see the operator keychain under a different HOME, so
# export the same JSON the old file held. Never write back into ~/.claude.
#
# The copy must outlive the take. The oauth blob carries an access token
# with an expiry and a refresh token that rotates: when the operator's own
# Claude Code refreshes, the refresh token in the copy is revoked with it,
# and the pane's Claude answers every prompt with "401 OAuth access token
# has been revoked". Measured 2026-09-10: copy taken 05:39, the operator's
# credentials rewritten 05:40, three ko takes lost to a list that never
# moved — `claude auth status` still said loggedIn, so that check alone
# cannot catch it. So: read the expiry first, and when less than
# CLAUDE_DRIVE_MIN_TOKEN_S remains (default 90 min — three takes plus
# margin), make the operator's client refresh now with one trivial
# `claude -p` under the real HOME, then copy the fresh blob. Aborts rather
# than records when the refresh does not push the expiry out.
CLAUDE_DRIVE_MIN_TOKEN_S="${CLAUDE_DRIVE_MIN_TOKEN_S:-5400}"

# Prints the seconds until the operator's access token expires (file first,
# keychain second), or -1 when it cannot tell. Reads the expiry field only.
operator_token_ttl() {
  python3 - "$REAL_HOME/.claude/.credentials.json" <<'PY'
import json, os, subprocess, sys, time
path = sys.argv[1]
raw = None
if os.path.isfile(path):
    raw = open(path).read()
else:
    try:
        raw = subprocess.check_output(
            ["security", "find-generic-password", "-s", "Claude Code-credentials", "-w"],
            text=True,
        )
    except subprocess.CalledProcessError:
        pass
try:
    exp = json.loads(raw or "{}").get("claudeAiOauth", {}).get("expiresAt")
    print(int(exp / 1000 - time.time()))
except Exception:
    print(-1)
PY
}

ensure_operator_token_fresh() {
  local ttl
  ttl="$(operator_token_ttl)"
  if (( ttl >= CLAUDE_DRIVE_MIN_TOKEN_S )); then
    echo "[claude-drive] operator token has ${ttl}s left (≥ ${CLAUDE_DRIVE_MIN_TOKEN_S}s) — copying as is"
    return 0
  fi
  echo "[claude-drive] operator token has ${ttl}s left (< ${CLAUDE_DRIVE_MIN_TOKEN_S}s) — refreshing it before the copy"
  # One cheap, non-interactive turn under the real HOME: the client refreshes
  # an expiring token on its own before the request. Output discarded.
  env -u CLAUDE_CODE_CHILD_SESSION -u CLAUDECODE claude -p "reply with the single word ok" --model haiku >/dev/null 2>&1 || true
  ttl="$(operator_token_ttl)"
  if (( ttl < CLAUDE_DRIVE_MIN_TOKEN_S )); then
    echo "prepare-claude-drive: operator token still expires in ${ttl}s after a refresh attempt" >&2
    echo "  a take would outlive the copy and die on 401 — run \`claude\` once interactively, then retry" >&2
    exit 1
  fi
  echo "[claude-drive] operator token refreshed — ${ttl}s left"
}

copy_claude_credentials() {
  local dest="$1"
  local src="$REAL_HOME/.claude/.credentials.json"
  mkdir -p "$(dirname "$dest")"
  ensure_operator_token_fresh
  if [[ -f "$src" ]]; then
    echo "[claude-drive] copying $src → isolated HOME"
    install -m 600 "$src" "$dest"
    return 0
  fi
  echo "[claude-drive] no $src — exporting Keychain 'Claude Code-credentials'"
  python3 - "$dest" <<'PY'
import json, os, subprocess, sys
dest = sys.argv[1]
try:
    raw = subprocess.check_output(
        ["security", "find-generic-password", "-s", "Claude Code-credentials", "-w"],
        text=True,
    )
except subprocess.CalledProcessError as e:
    sys.stderr.write("prepare-claude-drive: Keychain 'Claude Code-credentials' missing\n")
    sys.exit(1)
data = json.loads(raw)
if not isinstance(data, dict) or "claudeAiOauth" not in data:
    sys.stderr.write("prepare-claude-drive: keychain item is not a Claude oauth blob\n")
    sys.exit(1)
fd = os.open(dest, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
with os.fdopen(fd, "w") as f:
    json.dump(data, f)
PY
}

# CLAUDE_DRIVE_MODEL_URL: a model server of the take's own, on the loopback
# (record-terminal-claude.sh --scripted, or one you run). No login is read or
# copied then.
MODEL_URL="${CLAUDE_DRIVE_MODEL_URL:-}"
if [[ -z "$MODEL_URL" ]] && ! { [[ -f "$REAL_HOME/.claude/.credentials.json" ]] || security find-generic-password -s "Claude Code-credentials" >/dev/null 2>&1; }; then
  echo "prepare-claude-drive: not logged in (no ~/.claude/.credentials.json and no Keychain item)" >&2
  echo "  log in with \`claude\` first — this take cannot run without it." >&2
  exit 1
fi

if [[ ! -f "$MAIN_SKILL" ]]; then
  echo "prepare-claude-drive: main-tree skill missing at $MAIN_SKILL" >&2
  exit 1
fi

# Originally this ran from a capture worktree whose SKILL.md was a stale
# copy without Dashboards, so the main tree's file was copied in first.
# From the main tree itself src and dst are the same file — cp errors on the
# self-copy (and set -e killed the whole prepare, 2026-08-25) — so only copy
# when they differ. The Dashboards grep below is the actual contract.
if [[ "$(cd "$(dirname "$MAIN_SKILL")" && pwd)/SKILL.md" != "$(cd "$ROOT/skills/gadak" && pwd)/SKILL.md" ]]; then
  echo "[claude-drive] copying $MAIN_SKILL → $ROOT/skills/gadak/SKILL.md"
  cp -f "$MAIN_SKILL" "$ROOT/skills/gadak/SKILL.md"
fi
if ! grep -q '## Dashboards (agent-authored walls)' "$ROOT/skills/gadak/SKILL.md"; then
  echo "prepare-claude-drive: copied skill has no Dashboards section" >&2
  exit 1
fi

rm -rf "$WORKSPACE"
mkdir -p "$TMP" "$BIN_DIR" "$GADAK_HOME_DIR" "$AGENT_HOME/.claude" "$WORKSPACE"
chmod 700 "$AGENT_HOME"

echo "[claude-drive] building gadak → $BIN"
CGO_ENABLED=0 go build -trimpath -o "$BIN" "$ROOT/cmd/gadak"
# Playwright freezePromoHome looks for e2e/.tmp/gadak; keep a copy there too
# so a leftover helper call does not pick up a stale binary.
mkdir -p "$ROOT/e2e/.tmp"
cp -f "$BIN" "$ROOT/e2e/.tmp/gadak"
chmod 755 "$ROOT/e2e/.tmp/gadak"

echo "[claude-drive] seeding GADAK_HOME from examples/demo.db"
cp -f "$ROOT/examples/demo.db" "$GADAK_HOME_DIR/gadak.db"
rm -f "$GADAK_HOME_DIR/gadak.db-wal" "$GADAK_HOME_DIR/gadak.db-shm"
rm -f "$GADAK_HOME_DIR/local.db" "$GADAK_HOME_DIR/local.db-wal" "$GADAK_HOME_DIR/local.db-shm"
sqlite3 "$GADAK_HOME_DIR/gadak.db" "UPDATE sync_state SET watermark = strftime('%Y-%m-%dT%H:%M:%S.000Z','now'),
                                     last_full_sync_at = strftime('%Y-%m-%dT%H:%M:%S.000Z','now'),
                                     last_error = NULL;
               UPDATE items SET synced_at = strftime('%Y-%m-%dT%H:%M:%S.000Z','now');
               UPDATE sources SET synced_at = strftime('%Y-%m-%dT%H:%M:%S.000Z','now');"

cat >"$GADAK_HOME_DIR/config.json" <<'EOF'
{
  "site": "https://nimbus.example.com",
  "email": "dana@example.com",
  "token": "demo-fake-token",
  "projects": ["NMB", "NMA", "NMS"],
  "frozen": true
}
EOF

echo "[claude-drive] gadak config set frozen true"
GADAK_HOME="$GADAK_HOME_DIR" "$BIN" config set frozen true >/dev/null
status_out="$(GADAK_HOME="$GADAK_HOME_DIR" "$BIN" status || true)"
if ! printf '%s\n' "$status_out" | grep -Ei '^frozen[[:space:]]+true\b' >/dev/null; then
  echo "prepare-claude-drive: freeze did not stick; status said:" >&2
  printf '%s\n' "$status_out" >&2
  exit 1
fi
echo "[claude-drive] frozen confirmed"

auth_json='"loggedIn": true'
if [[ -z "$MODEL_URL" ]]; then
  copy_claude_credentials "$AGENT_HOME/.claude/.credentials.json"
  auth_json="$(HOME="$AGENT_HOME" claude auth status 2>/dev/null || true)"
fi
if ! printf '%s' "$auth_json" | grep -q '"loggedIn": true'; then
  echo "prepare-claude-drive: isolated HOME is not logged in after credential copy" >&2
  echo "  claude login/plan failure — aborting (no workaround)" >&2
  exit 1
fi
echo "[claude-drive] isolated HOME ${MODEL_URL:+has its own model server instead of being }logged in"

python3 - "$REAL_HOME" "$AGENT_HOME" "$WORKSPACE" "$MODEL_URL" <<'PY'
import json, sys, os

real_home, agent_home, workspace, model_url = sys.argv[1:5]
src = {} if model_url else json.load(open(os.path.join(real_home, ".claude.json")))
KEEP = ("accountUuid", "organizationUuid", "billingType", "seatTier")
account = {k: v for k, v in src.get("oauthAccount", {}).items() if k in KEEP}
cfg = {"oauthAccount": account}
if "userID" in src:
    cfg["userID"] = src["userID"]
if model_url:
    # Claude Code asks once about a key from the environment, by its end.
    cfg = {"customApiKeyResponses": {"approved": ["local-model-no-key"[-20:]], "rejected": []}}
cfg.update({
    "hasCompletedOnboarding": True,
    "hasAvailableSubscription": src.get("hasAvailableSubscription", True),
    "installMethod": "native",
    "autoUpdates": False,
    "numStartups": 20,
    "theme": "dark",
    "projects": {
        workspace: {
            "hasTrustDialogAccepted": True,
            "hasCompletedProjectOnboarding": True,
            "projectOnboardingSeenCount": 3,
            "hasClaudeMdExternalIncludesApproved": True,
            "allowedTools": ["Bash", "Write", "Read", "Edit", "Glob", "Grep"],
            "history": [],
            "mcpServers": {},
        }
    },
})
json.dump(cfg, open(os.path.join(agent_home, ".claude.json"), "w"), indent=2)
PY

# Bash/Write are required: the scene is CLI config set + authoring HTML.
# Task/Web* denied so a take cannot spawn an Explore subagent or leave the
# machine (the mcp.tape deny list, minus the tools this clip actually needs).
# defaultMode is "default", not bypassPermissions: take 1 of this clip showed
# a "Bypass Permissions mode / Yes, I accept" dialog that swallowed the user
# prompt into the shell. mcp.tape auto-approves by listing tools under allow.
cat >"$AGENT_HOME/.claude/settings.json" <<EOF
{
  "model": "claude-sonnet-5",
  "permissions": {
    "allow": ["Bash", "Write", "Read", "Edit", "Glob", "Grep", "Skill"],
    "deny": ["Task", "WebFetch", "WebSearch", "Artifact", "ArtifactComments", "ArtifactData", "ArtifactCheck", "Agent", "ToolSearch", "Workflow", "Monitor", "SendMessage", "ScheduleWakeup"],
    "defaultMode": "default"
  },
  "includeCoAuthoredBy": false,
  "disableClaudeAiConnectors": true,
  "env": {
    "DISABLE_AUTOUPDATER": "1",
    "DISABLE_TELEMETRY": "1",
    "MAX_THINKING_TOKENS": "0",
    "GADAK_HOME": "$GADAK_HOME_DIR",
    "GADAK_NO_OPEN": "1"
  }
}
EOF

echo "[claude-drive] gadak skill install (HOME=$AGENT_HOME)"
# User-scope: $HOME/.claude/skills/gadak/SKILL.md (isolated HOME, not ~/.claude).
HOME="$AGENT_HOME" GADAK_HOME="$GADAK_HOME_DIR" "$BIN" skill install
# Project-scope under the recording cwd only — never --project from the
# repo root (that would write worktree .claude/skills/, outside the whitelist).
(
  cd "$WORKSPACE"
  HOME="$AGENT_HOME" GADAK_HOME="$GADAK_HOME_DIR" "$BIN" skill install --project
)

skill_user="$AGENT_HOME/.claude/skills/gadak/SKILL.md"
skill_proj="$WORKSPACE/.claude/skills/gadak/SKILL.md"
for p in "$skill_user" "$skill_proj"; do
  if [[ ! -f "$p" ]]; then
    echo "prepare-claude-drive: skill not installed at $p" >&2
    exit 1
  fi
  if ! grep -q '## Dashboards (agent-authored walls)' "$p"; then
    echo "prepare-claude-drive: $p missing Dashboards section (stale embed?)" >&2
    exit 1
  fi
  echo "[claude-drive] skill ok: $p"
done

# CLAUDE on PATH: capture the operator's claude before HOME changes.
CLAUDE_BIN="$(command -v claude || true)"
if [[ -z "$CLAUDE_BIN" ]]; then
  echo "prepare-claude-drive: claude not on PATH" >&2
  exit 1
fi
CLAUDE_DIR="$(cd "$(dirname "$CLAUDE_BIN")" && pwd)"

cat >"$ENV_SH" <<EOF
# Generated by tools/tapes/prepare-claude-drive.sh — do not edit.
export GADAK_HOME='$GADAK_HOME_DIR'
export GADAK_NO_OPEN=1
export PATH='$BIN_DIR':'$CLAUDE_DIR':"\$PATH"
export HOME='$AGENT_HOME'
export PS1='\$ '
export PROMPT_COMMAND=
export DISABLE_AUTOUPDATER=1
unset HISTFILE
unset FORCE_COLOR
unset NO_COLOR
# Recorders export GADAK_* variables for their own serve and Playwright
# halves; gadak does not read most of them, and every command the agent runs
# then prints "ignoring unrecognised …" into the frame. This was a list of
# the two names that had bitten us (E2E_PORT, PROMO_LAYOUT), which is a list
# that goes stale the next time a rig invents a variable — measured
# 2026-08-29: GADAK_HERO_MAX_TAKES landed in the middle of a hero frame,
# above the take's own output. An allowlist cannot go stale that way: keep
# what gadak actually reads, drop the rest whatever it is called. The four
# below are set above, or are the ones gadak names in that very warning.
for v in \$(env | sed -n 's/^\(GADAK_[A-Z0-9_]*\)=.*/\1/p'); do
  case "\$v" in
    GADAK_HOME|GADAK_WORKSPACE|GADAK_PROFILE|GADAK_NO_OPEN|GADAK_ACTOR) ;;
    *) unset "\$v" ;;
  esac
done
for v in \$(env | sed -n 's/^\(CLAUDE[A-Z_]*\)=.*/\1/p'); do unset "\$v"; done
for v in \$(env | sed -n 's/^\(ANTHROPIC[A-Z_]*\)=.*/\1/p'); do unset "\$v"; done
${MODEL_URL:+export ANTHROPIC_BASE_URL='$MODEL_URL' ANTHROPIC_API_KEY=local-model-no-key}
cd '$WORKSPACE'
EOF

cat >"$DRIVE_ROOT/strip-oauth.py" <<'PY'
import json, os
p = os.path.expanduser("~/.claude.json")
d = json.load(open(p))
acc = d.get("oauthAccount") or {}
keep = ("accountUuid", "organizationUuid", "billingType", "seatTier")
d["oauthAccount"] = {k: acc[k] for k in keep if k in acc}
d["hasAvailableSubscription"] = True
json.dump(d, open(p, "w"), indent=2)
PY

cat >"$DRIVE_ROOT/mark-epoch.py" <<'PY'
import time, os
path = os.environ.get("CLAUDE_DRIVE_EPOCH", "/private/tmp/gadak-claude-drive/vhs-show-epoch")
os.makedirs(os.path.dirname(path), exist_ok=True)
with open(path, "w") as f:
    f.write("%.6f\n" % time.time())
PY

cat >"$DRIVE_ROOT/port" <<EOF
$PORT
EOF

echo "[claude-drive] ready"
echo "[claude-drive] GADAK_HOME=$GADAK_HOME_DIR"
echo "[claude-drive] HOME(agent)=$AGENT_HOME"
echo "[claude-drive] workspace=$WORKSPACE"
echo "[claude-drive] bin=$BIN"
echo "[claude-drive] source $ENV_SH before the tape"
echo "[claude-drive] port=$PORT"
echo "[claude-drive] remember: bash tools/tapes/prepare-claude-drive.sh --clean when recording is done"
