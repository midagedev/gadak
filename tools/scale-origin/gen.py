#!/usr/bin/env python3
"""Generate an issuetap fixture shaped like a large Jira Server site.

The site is bigger than the workspace: a few heavy projects that a workspace
would name in `projects`, plus many small ones it would not. That shape is the
point — the inbound reports this harness exists for (#112, #115) were costs
that scale with the site or with rows that point outside the mirror, and a
fixture that is exactly the synced set cannot show either.

Deterministic for a given --seed: no wall clock, no unseeded randomness.

    python3 tools/scale-origin/gen.py --issues 8000 --out /tmp/site.json
"""
import argparse
import json
import random
from datetime import datetime, timedelta, timezone

WORDS = (
    "sync retry token page board sprint editor upload export import cache "
    "filter search index queue worker webhook login session report chart "
    "timeout pagination locale field status comment attachment link epic "
    "permission schema migration backup deploy release build pipeline alert"
).split()

STATUSES = [
    {"id": "10000", "name": "To Do", "category": "new"},
    {"id": "3", "name": "In Progress", "category": "indeterminate"},
    {"id": "10002", "name": "In Review", "category": "indeterminate"},
    {"id": "10003", "name": "Done", "category": "done"},
]
PRIORITIES = [
    {"id": "1", "name": "Highest"},
    {"id": "2", "name": "High"},
    {"id": "3", "name": "Medium"},
    {"id": "4", "name": "Low"},
    {"id": "5", "name": "Lowest"},
]
TYPES = [
    {"id": "10003", "name": "Task", "hierarchyLevel": 0},
    {"id": "10007", "name": "Bug", "hierarchyLevel": 0},
    {"id": "10000", "name": "Epic", "hierarchyLevel": 1},
    {"id": "10004", "name": "Story", "hierarchyLevel": 0},
]
BASE = datetime(2026, 1, 5, 9, 0, 0, tzinfo=timezone.utc)
SPAN_DAYS = 330


def stamp(t):
    return t.strftime("%Y-%m-%dT%H:%M:%S.000+0000")


def sentence(rng, lo, hi):
    return " ".join(rng.choice(WORDS) for _ in range(rng.randint(lo, hi)))


def body(rng, target):
    """A description of one to five sentences, grown to about `target` bytes."""
    text = ". ".join(sentence(rng, 8, 16).capitalize() for _ in range(rng.randint(1, 5))) + "."
    while len(text) < target:
        text += "\n\n" + ". ".join(sentence(rng, 8, 16).capitalize() for _ in range(6)) + "."
    return text


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--issues", type=int, default=8000, help="issues in the heavy (synced) projects")
    ap.add_argument("--heavy", type=int, default=4, help="heavy projects, named SCA..SCD")
    ap.add_argument("--small", type=int, default=200, help="small projects the workspace does not sync")
    ap.add_argument("--small-issues", type=int, default=10)
    ap.add_argument("--pages", type=int, default=0, help="Confluence pages, spread over --wiki-spaces")
    ap.add_argument("--wiki-spaces", type=int, default=12)
    ap.add_argument("--users", type=int, default=120)
    ap.add_argument("--body-bytes", type=int, default=0,
                    help="pad each heavy issue's description to about this many bytes. "
                         "A real Jira issue's stored JSON averages tens of kilobytes; the default "
                         "bodies are a few hundred bytes, which hides every cost that scales with row size")
    ap.add_argument("--seed", type=int, default=1)
    ap.add_argument("--out", required=True)
    a = ap.parse_args()
    rng = random.Random(a.seed)

    users = []
    for i in range(a.users):
        # Every 20th pair shares a display name: #117 was two users with one name.
        name = f"User {i // 2:03d}" if i % 20 in (0, 1) else f"User {i:03d}x"
        users.append({
            "accountId": f"u{i:05d}", "name": f"user{i:05d}", "key": f"JIRAUSER{10000 + i}",
            "displayName": name, "email": f"user{i:05d}@example.com",
        })
    uid = [u["accountId"] for u in users]

    heavy = [f"SC{chr(ord('A') + i)}" for i in range(a.heavy)]
    small = [f"Z{i:03d}" for i in range(a.small)]
    projects = [
        {"id": str(10000 + n), "key": k, "name": f"Project {k}", "type": "software"}
        for n, k in enumerate(heavy + small)
    ]

    issues = []
    per = a.issues // a.heavy

    def make(project, n, epics, outside):
        created = BASE + timedelta(minutes=rng.randint(0, SPAN_DAYS * 24 * 60))
        is_epic = n <= max(1, per // 60) if project in heavy else False
        kind = "10000" if is_epic else rng.choice(["10003", "10003", "10007", "10004"])
        it = {
            "key": f"{project}-{n}", "project": project, "type": kind,
            "summary": sentence(rng, 4, 9).capitalize(),
            "description": body(rng, a.body_bytes if outside is not None else 0),
            "priority": rng.choice(["1", "2", "3", "3", "3", "4", "5"]),
            "reporter": rng.choice(uid), "created": stamp(created),
            "labels": rng.sample(WORDS, rng.randint(0, 3)),
        }
        if rng.random() < 0.8:
            it["assignee"] = rng.choice(uid)
        if epics and not is_epic and rng.random() < 0.7:
            it["parent"] = rng.choice(epics)
        # A status walk, recorded as history; the last step is the current status.
        walk = ["10000"]
        for nxt in ("3", "10002", "10003"):
            if rng.random() < 0.72:
                walk.append(nxt)
            else:
                break
        if walk[-1] == "10003" and rng.random() < 0.08:
            walk += ["3", "10003"]  # a reopen
        t = created
        history = []
        names = {s["id"]: s["name"] for s in STATUSES}
        for prev, cur in zip(walk, walk[1:]):
            t += timedelta(minutes=rng.randint(30, 60 * 24 * 12))
            history.append({"at": stamp(t), "author": rng.choice(uid), "items": [{
                "field": "status", "fieldId": "status",
                "from": prev, "fromString": names[prev], "to": cur, "toString": names[cur],
            }]})
        it["status"] = walk[-1]
        if walk[-1] == "10003":
            it["resolution"] = "10000"
        if history:
            it["history"] = history
        comments = []
        for _ in range(rng.choice([0, 0, 1, 1, 2, 3, 5, 8])):
            t += timedelta(minutes=rng.randint(5, 60 * 24 * 3))
            comments.append({"author": rng.choice(uid), "body": sentence(rng, 6, 40).capitalize() + ".",
                             "created": stamp(t), "updated": stamp(t)})
        if comments:
            it["comments"] = comments
        it["updated"] = stamp(t)
        # Links: mostly inside the project, some into a project the workspace
        # does not sync — the one-sided rows doctor counts (#115).
        if rng.random() < 0.18 and n > 3:
            if outside and rng.random() < 0.35:
                target = rng.choice(outside)
            else:
                target = f"{project}-{rng.randint(1, n - 1)}"
            it["links"] = [{"type": rng.choice(["Blocks", "Relates"]), "outward": target}]
        return it

    outside = [f"{k}-{n}" for k in small for n in range(1, a.small_issues + 1)]
    for k in small:
        for n in range(1, a.small_issues + 1):
            issues.append(make(k, n, None, None))
    for k in heavy:
        n_epics = max(1, per // 60)
        epics = [f"{k}-{n}" for n in range(1, n_epics + 1)]
        for n in range(1, per + 1):
            issues.append(make(k, n, epics, outside))

    # Confluence: a few big spaces and a long tail, pages in a tree, a third
    # of them commented, most of them edited more than once. The scan the wiki
    # pass runs every tick is over these, whether or not anything moved.
    spaces, pages = [], []
    if a.pages:
        keys = [f"WK{i:02d}" for i in range(a.wiki_spaces)]
        weights = [1.0 / (i + 1) for i in range(a.wiki_spaces)]
        by_space = {k: [] for k in keys}
        for n in range(a.pages):
            k = rng.choices(keys, weights)[0]
            pid = str(200000 + n)
            when = BASE + timedelta(minutes=rng.randint(0, SPAN_DAYS * 24 * 60))
            versions = rng.choice([1, 1, 2, 3, 5, 9])
            pg = {
                "id": pid, "title": f"{sentence(rng, 2, 6).capitalize()} {n}", "space": k,
                "body": "\n\n".join(sentence(rng, 20, 60).capitalize() + "." for _ in range(rng.randint(2, 12))),
                "when": stamp(when), "author": rng.choice(uid), "version": versions,
                "labels": rng.sample(WORDS, rng.randint(0, 2)),
            }
            if by_space[k] and rng.random() < 0.85:
                pg["parent"] = rng.choice(by_space[k][-200:])
            if versions > 1:
                pg["versions"] = [
                    {"number": v, "when": stamp(when - timedelta(days=(versions - v) * 3)), "author": rng.choice(uid)}
                    for v in range(1, versions + 1)
                ]
            if rng.random() < 0.3:
                pg["comments"] = [
                    {"id": f"{pid}c{c}", "author": rng.choice(uid), "body": sentence(rng, 6, 30).capitalize() + ".",
                     "when": stamp(when + timedelta(hours=c + 1))}
                    for c in range(rng.randint(1, 5))
                ]
            by_space[k].append(pid)
            pages.append(pg)
        spaces = [{"key": k, "name": f"Space {k}", "type": "global", "homepage": by_space[k][0]}
                  for k in keys if by_space[k]]

    doc = {
        "seed": a.seed, "locale": "en", "timezone": "+0000",
        "users": users, "projects": projects, "statuses": STATUSES,
        "priorities": PRIORITIES, "issueTypes": TYPES, "issues": issues,
    }
    if pages:
        doc["spaces"], doc["pages"] = spaces, pages
    with open(a.out, "w") as f:
        json.dump(doc, f, separators=(",", ":"))
    print(f"{len(issues)} issues ({per * a.heavy} in {','.join(heavy)}), "
          f"{len(projects)} projects, {len(users)} users, {len(pages)} pages -> {a.out}")


if __name__ == "__main__":
    main()
