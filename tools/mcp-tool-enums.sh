#!/usr/bin/env bash
# Print every enum the MCP tool schemas publish, tool by tool, straight from a
# live `gadak mcp` tools/list — and, for each value, whether the Go source
# emits it.
#
# Why this exists: internal/mcp/tools.go descriptions and schemas are a surface
# nothing verifies (CLAUDE.md). A description that teaches a value the server
# does not emit passes go build, go vet, sourcelint, doc-checks and every e2e —
# and the only reader is a shell-less agent, who has no way to discover it was
# lied to. A value found nowhere in the Go source outside internal/mcp, whose
# schemas are the claim being checked, is exit 1 (GDK-1820); CI runs this
# beside the Go tests.
#
# It prints, per tool, the argument names (required ones starred) and whether
# the schema refuses extras, then every enum value with the Go file that emits
# it — the whole published vocabulary of the surface in one command.
#
# Usage: bash tools/mcp-tool-enums.sh
# Exit 1 when a published value has no emitter, or when no tool was listed.

set -euo pipefail
cd "$(dirname "$0")/.."

home=$(mktemp -d)
trap 'rm -rf "$home"' EXIT

req='{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
# The reply goes to a file, not a pipe: the python below owns stdin (heredoc).
printf '%s\n' "$req" | GADAK_HOME="$home" go run ./cmd/gadak mcp 2>/dev/null >"$home/list.json"

python3 - "$PWD" "$home/list.json" <<'PY'
import json, subprocess, sys

root, listfile = sys.argv[1], sys.argv[2]
with open(listfile) as fh:
    doc = json.load(fh)
tools = doc.get("result", {}).get("tools", [])
print(f"{len(tools)} tools on the MCP surface\n")
missing = []

def emitted(value):
    """Does the Go source contain this literal outside the test files?"""
    r = subprocess.run(
        ["grep", "-rl", "--include=*.go", f'"{value}"', f"{root}/internal", f"{root}/cmd"],
        capture_output=True, text=True)
    files = [f for f in r.stdout.split()
             if not f.endswith("_test.go") and "/internal/mcp/" not in f]
    return files

for t in tools:
    print(f"── {t['name']}")
    schema = t.get("inputSchema") or {}
    props = schema.get("properties") or {}
    required = set(schema.get("required") or [])
    extra = schema.get("additionalProperties")
    args = ", ".join(f"{a}*" if a in required else a for a in sorted(props)) or "(none)"
    print(f"   args     {args}   additionalProperties={extra!r}   (* = required)")
    found = False
    for arg, spec in sorted(props.items()):
        enum = spec.get("enum")
        if not enum:
            continue
        found = True
        for v in enum:
            files = emitted(v)
            if not files:
                missing.append(f"{t['name']} {arg}={v!r}")
            where = files[0].replace(root + "/", "") if files else "NOT FOUND IN GO SOURCE"
            extra = f" (+{len(files)-1} more)" if len(files) > 1 else ""
            print(f"   {arg}.enum {v!r:<14} ← {where}{extra}")
    if not found:
        print("   (no enums in this tool's schema)")
    print()

if not tools:
    sys.exit("mcp-tool-enums: tools/list returned no tools")
if missing:
    sys.exit("mcp-tool-enums: no Go source emits: " + "; ".join(missing))
PY
