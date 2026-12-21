#!/usr/bin/env python3
"""Time the CLI journeys against one GADAK_HOME.

Each row is a whole process invocation — CLI startup included — run N times;
the median and the worst are printed. Not a gate: numbers move with the
machine. Run on a quiet one.

    GADAK_HOME=/tmp/home python3 tools/scale-origin/journeys.py --gadak ./gadak
"""
import argparse
import os
import statistics
import subprocess
import time

ROWS = [
    ("status", ["status", "--json"]),
    ("one issue", ["issue", "{key}", "--json"]),
    ("list (open, top 30)", ["list"]),
    ("search, two words", ["search", "webhook retry"]),
    ("search --jql", ["search", "--jql", "project = SCA AND statusCategory != Done ORDER BY updated DESC"]),
    ("sql: count by status", ["sql", "select status_category, count(*) from issues_full group by 1"]),
    ("sql: reopened", ["sql", "select key, reopen_count from issues_full where reopen_count > 0 order by 2 desc limit 20"]),
    ("retro", ["retro"]),
    ("doctor", ["doctor"]),
]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--gadak", required=True)
    ap.add_argument("--runs", type=int, default=7)
    ap.add_argument("--key", default="SCA-100")
    ap.add_argument("--only", default="")
    a = ap.parse_args()
    if not os.environ.get("GADAK_HOME"):
        raise SystemExit("set GADAK_HOME to a scratch home — never the real one")
    print(f"{'journey':<26}{'median':>10}{'worst':>10}   exit")
    for name, argv in ROWS:
        if a.only and a.only not in name:
            continue
        argv = [x.replace("{key}", a.key) for x in argv]
        ts, code = [], 0
        for _ in range(a.runs):
            t = time.perf_counter()
            p = subprocess.run([a.gadak] + argv, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            ts.append((time.perf_counter() - t) * 1000)
            code = p.returncode
        print(f"{name:<26}{statistics.median(ts):>8.0f}ms{max(ts):>8.0f}ms   {code}")


if __name__ == "__main__":
    main()
