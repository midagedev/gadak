#!/usr/bin/env python3
"""Scrub a demo-profile mirror into a committable examples/demo.db.

The live demo profile syncs from a real Atlassian site, so its database holds
the real account email, display name, and site host — including inside raw
API payloads kept for field re-discovery. The committed snapshot must carry
fictional values only (tasks T6.5/T6.8). This script re-applies that scrub to
a fresh copy, so regenerating the snapshot is one command instead of a
remembered ritual:

    python3 scripts/scrub-demo-db.py ~/.gadak/profiles/demo/gadak.db examples/demo.db
    ./scripts/scan-internal.sh   # must pass before committing

Replacements (matching the original T6.5 scrub of the committed snapshot):
  - real account emails            -> demo@example.com
  - the owner's real display name  -> Alex Kim
  - the real site host             -> nimbus.example.com
Gravatar URLs are left as-is, same as the original scrub (opaque hashes,
already in the committed snapshot).

The snapshot keeps the mirror's own canonical items_fts DDL —
`contentless_delete=1` included — because a stripped copy makes every
store.Open of the fixture rebuild the whole index before doing anything
(GDK-1756). The Datasette Lite portability strip (pyodide's SQLite predates
the option, GDK-101) now happens where that file is actually published:
tools/hosted-demo strips the option on its own output copy, never on the
committed one.
"""

import json
import re
import shutil
import sqlite3
import sys
import unicodedata

REPLACEMENTS = [
    (re.compile(r"midagedev[+A-Za-z0-9._-]*@gmail\.com"), "demo@example.com"),
    (re.compile(r"김현철"), "Alex Kim"),
    (re.compile(r"midagedev\.atlassian\.net"), "nimbus.example.com"),
    # Invited teammate accounts whose display name is still the email local
    # part; the committed snapshot maps them to the T6.8 personas.
    (re.compile(r"midagedev\+dana"), "Dana Whitfield"),
    (re.compile(r"midagedev\+marco"), "Marco Reyes"),
    (re.compile(r"midagedev\+priya"), "Priya Sharma"),
]


def scrub_text(value: str) -> str:
    for pat, repl in REPLACEMENTS:
        value = pat.sub(repl, value)
    return value


# CJK rune ranges for the cjk_bigram column — must stay in lockstep with
# internal/store/cjk.go (cjkRanges): if the two disagree, the portable
# snapshot's cjk_bigram silently diverges from what a local mirror writes.
CJK_RANGES = [
    (0x1100, 0x11FF),   # Hangul Jamo
    (0x3041, 0x30FF),   # Hiragana + Katakana
    (0x3130, 0x318F),   # Hangul Compatibility Jamo
    (0x31F0, 0x31FF),   # Katakana Phonetic Extensions
    (0x3400, 0x4DBF),   # CJK Extension A
    (0x4E00, 0x9FFF),   # CJK Unified Ideographs
    (0xA960, 0xA97F),   # Hangul Jamo Extended-A
    (0xAC00, 0xD7A3),   # Hangul Syllables
    (0xD7B0, 0xD7FF),   # Hangul Jamo Extended-B
    (0xF900, 0xFAFF),   # CJK Compatibility Ideographs
    (0x20000, 0x2FFFD),  # CJK Extensions (Plane 2)
    (0x30000, 0x3FFFD),  # CJK Extension G+ (Plane 3)
]


def cjk_bigrams(text: str) -> list[str]:
    """Overlapping 2-grams of CJK runs; 1-rune runs emit nothing (0009)."""
    grams: list[str] = []
    run = ""
    for ch in text:
        if any(lo <= ord(ch) <= hi for lo, hi in CJK_RANGES):
            run += ch
            continue
        grams.extend(run[i : i + 2] for i in range(len(run) - 1))
        run = ""
    grams.extend(run[i : i + 2] for i in range(len(run) - 1))
    return grams


def cjk_bigram_column(title: str, labels: str, body: str, comments: str) -> str:
    """Mirror of store.FTSCJKBigramColumn — the items_fts.cjk_bigram value."""
    parts = []
    for text in (title, labels, body, comments):
        grams = cjk_bigrams(text)
        if grams:
            parts.append(" ".join(grams))
    return " ".join(parts)


def fts_labels_text(labels_json: str) -> str:
    """Mirror of store.FTSLabelsText — the items_fts.labels value."""
    try:
        labels = json.loads(labels_json) if labels_json else []
    except ValueError:
        return ""
    return " ".join(l for l in labels if isinstance(l, str))


def _is_cjk(ch: str) -> bool:
    return any(lo <= ord(ch) <= hi for lo, hi in CJK_RANGES)


def _is_token_char(ch: str) -> bool:
    """Letter or digit (unicode61's token set), not CJK — mirrors
    store.isTokenRune via the category test (L*/N*) Go's unicode.IsLetter /
    unicode.IsNumber are defined on."""
    if _is_cjk(ch):
        return False
    return unicodedata.category(ch)[0] in ("L", "N")


def script_runs(text: str) -> list[str]:
    """Latin/digit runs immediately adjacent to a CJK rune, in scan order —
    mirror of store.scriptRuns (GDK-1978). Only those runs are swallowed by
    unicode61 into the neighboring CJK token, so only those need rescuing."""
    runs: list[str] = []
    start = None
    for i in range(len(text) + 1):
        if i < len(text) and _is_token_char(text[i]):
            if start is None:
                start = i
            continue
        if start is not None:
            left = start > 0 and _is_cjk(text[start - 1])
            right = i < len(text) and _is_cjk(text[i])
            if left or right:
                runs.append(text[start:i])
            start = None
    return runs


def script_runs_column(title: str, labels: str, body: str, comments: str) -> str:
    """Mirror of store.FTSScriptRunsColumn — the items_fts.script_runs value."""
    parts = []
    for text in (title, labels, body, comments):
        runs = script_runs(text)
        if runs:
            parts.append(" ".join(runs))
    return " ".join(parts)


# "tech-debt" is quoted as a phrase on purpose: bare `tech-debt` is not a
# valid FTS5 query — the hyphen makes the parser read `tech` as a column
# filter list and fail with "no such column: debt". The phrase form is what
# the label probe must be to exercise the labels column (GDK-1021).
FTS_PROBES = ["upload", "retri*", "webhook AND retry", "로그인", '"tech-debt"']


def fts_probe_counts(con: sqlite3.Connection) -> dict:
    """Row count plus MATCH hits per probe — the parity fingerprint."""
    out = {"rows": con.execute("SELECT count(*) FROM items_fts").fetchone()[0]}
    out.update(
        {p: con.execute(
            "SELECT count(*) FROM items_fts WHERE items_fts MATCH ?", (p,)
        ).fetchone()[0] for p in FTS_PROBES}
    )
    return out


def rebuild_fts(con: sqlite3.Connection, ddl: str) -> None:
    """Drop items_fts, recreate it with `ddl`, reload every row, prove parity.

    Contentless tables return no stored text, so parity is checked with MATCH
    counts over the probe set (plus total row count) before and after.
    Comment text is re-concatenated in insertion order, matching writeFTS in
    internal/store/write.go. The cjk_bigram column is computed here in
    Python (SQL cannot emit overlapping 2-grams) and must match
    store.FTSCJKBigramColumn, or the snapshot silently loses CJK mid-compound
    search (GDK-259 / docs/decisions/0009). The script_runs column (GDK-1978)
    is the CJK-adjacent Latin/digit runs and must match
    store.FTSScriptRunsColumn for the same byte-identical reason. The labels
    column (GDK-1021) is
    the space-joined label list from whichever projection the item has,
    mirroring store.FTSLabelsText — without it the snapshot loses label-only
    hits while a local mirror keeps them. Shared with the publish-side strip
    in tools/hosted-demo/portable-db.py, which passes the DDL without
    contentless_delete.
    """
    before = fts_probe_counts(con)

    con.execute("DROP TABLE items_fts")
    con.execute(ddl)
    rows = con.execute(
        """
        SELECT i.rowid, i.title, COALESCE(i.body_text, ''),
               COALESCE((SELECT group_concat(body_text, char(10))
                         FROM (SELECT body_text FROM comments
                               WHERE item_id = i.id AND body_text <> ''
                               ORDER BY rowid)), ''),
               COALESCE(ir.labels, p.labels, '[]')
        FROM items i
        LEFT JOIN issues_raw ir ON ir.item_id = i.id
        LEFT JOIN pages p ON p.item_id = i.id
        """
    ).fetchall()
    # Indexed in NFC, as store.FTSRow does.
    nfc = lambda s: unicodedata.normalize("NFC", s or "")
    rows = [(r, nfc(t), nfc(b), nfc(c), nfc(l)) for r, t, b, c, l in rows]
    con.executemany(
        "INSERT INTO items_fts (rowid, title, labels, body_text, comments_text, cjk_bigram, script_runs) "
        "VALUES (?, ?, ?, ?, ?, ?, ?)",
        [
            (rowid, title, fts_labels_text(labels), body, comments,
             cjk_bigram_column(title, fts_labels_text(labels), body, comments),
             script_runs_column(title, fts_labels_text(labels), body, comments))
            for rowid, title, body, comments, labels in rows
        ],
    )

    after = fts_probe_counts(con)
    if before != after:
        raise SystemExit(
            f"FTS rebuild changed search behavior: {before} -> {after}"
        )
    con.commit()


def rebuild_scrubbed_fts(con: sqlite3.Connection) -> None:
    """Re-index after the text scrub, keeping the source's own canonical DDL.

    The scrub rewrote text the index still tokenizes (emails, names), so the
    index must be reloaded from the tables — and it must come back with the
    same DDL the store wrote, re-used verbatim from sqlite_master rather than
    retyped here. A second copy of itemsFTSCreate in Python is exactly the
    trap schemaV1's splice closed (GDK-444): it would drift, and every
    store.Open of the fixture would pay a full rebuild (GDK-1756).
    """
    fts_sql = con.execute(
        "SELECT sql FROM sqlite_master WHERE name = 'items_fts'"
    ).fetchone()
    if not fts_sql:
        return
    ddl = fts_sql[0] or ""
    if "contentless_delete" not in ddl:
        raise SystemExit(
            "source items_fts lacks contentless_delete — the store writes the "
            "canonical DDL (internal/store/schema.go itemsFTSCreate); build "
            "the source with this tree's gadak, or strip only at publish time "
            "(tools/hosted-demo)"
        )
    rebuild_fts(con, ddl)
    print(f"rebuilt items_fts with the canonical DDL ({fts_probe_counts(con)['rows']} rows)")


def main() -> int:
    if len(sys.argv) != 3:
        print(__doc__.strip().splitlines()[0])
        print("usage: scrub-demo-db.py <source.db> <target.db>")
        return 2
    src, dst = sys.argv[1], sys.argv[2]

    # Checkpoint the source so the copy is self-contained, then copy bytes.
    con = sqlite3.connect(src)
    con.execute("PRAGMA wal_checkpoint(TRUNCATE)")
    con.close()
    shutil.copyfile(src, dst)

    con = sqlite3.connect(dst)
    con.row_factory = sqlite3.Row
    tables = [
        r[0]
        for r in con.execute(
            "SELECT name FROM sqlite_master WHERE type='table'"
            " AND name NOT LIKE 'sqlite_%' AND name NOT LIKE 'items_fts%'"
        )
    ]
    total = 0
    for table in tables:
        cols = con.execute(f"PRAGMA table_info({table})").fetchall()
        text_cols = [c["name"] for c in cols if (c["type"] or "").upper().startswith("TEXT")]
        if not text_cols:
            continue
        pks = [c["name"] for c in cols if c["pk"]] or ["rowid"]
        pk_expr = ", ".join(pks)
        rows = con.execute(f"SELECT {pk_expr}, {', '.join(text_cols)} FROM {table}").fetchall()
        for row in rows:
            updates = {}
            for col in text_cols:
                v = row[col]
                if isinstance(v, str):
                    s = scrub_text(v)
                    if s != v:
                        updates[col] = s
            if updates:
                set_expr = ", ".join(f"{c} = ?" for c in updates)
                where = " AND ".join(f"{k} = ?" for k in pks)
                con.execute(
                    f"UPDATE {table} SET {set_expr} WHERE {where}",
                    [*updates.values(), *[row[k] for k in pks]],
                )
                total += 1
    con.commit()

    rebuild_scrubbed_fts(con)

    con.execute("VACUUM")
    # The snapshot is served as bare bytes (raw.githubusercontent) and opened
    # by tools that may not be able to create -shm/-wal siblings; leave it as
    # a plain rollback-journal file.
    mode = con.execute("PRAGMA journal_mode=DELETE").fetchone()[0]
    if mode.lower() != "delete":
        print(f"could not leave the snapshot in rollback-journal mode (got {mode})",
              file=sys.stderr)
        return 1

    # The committed fixture must carry the store's canonical DDL: a stripped
    # copy makes every Open rebuild the index (GDK-1756). The Datasette Lite
    # strip belongs to the publish step (tools/hosted-demo), not this file.
    fts_sql = con.execute(
        "SELECT sql FROM sqlite_master WHERE name = 'items_fts'"
    ).fetchone()
    if fts_sql and "contentless_delete" not in (fts_sql[0] or ""):
        print("items_fts lost contentless_delete in the scrub rebuild — the "
              "committed fixture must stay canonical (GDK-1756); the Datasette "
              "strip is publish-side (tools/hosted-demo)", file=sys.stderr)
        return 1
    if fts_sql and "cjk_bigram" not in (fts_sql[0] or ""):
        print("items_fts lost the cjk_bigram column in the portable rebuild", file=sys.stderr)
        return 1
    if fts_sql and "script_runs" not in (fts_sql[0] or ""):
        print("items_fts lost the script_runs column in the portable rebuild", file=sys.stderr)
        return 1
    if fts_sql and "labels" not in (fts_sql[0] or ""):
        print("items_fts lost the labels column in the portable rebuild", file=sys.stderr)
        return 1

    # e2e/person.spec.ts opens both kinds of comment from one person's panel,
    # and the panel loads the newest 50 (CommentsByAuthorDefaultLimit). The
    # snapshot re-dates comments, so whether a page comment survives inside
    # that window is regen luck — one regen pushed Alex Kim's first page
    # comment from rank 46 to 88 and only CI noticed. Pin the premise instead:
    # his newest page comment gets re-dated next to his newest comment.
    newest = con.execute(
        "SELECT MAX(c.created_at) FROM comments c WHERE c.author = 'Alex Kim'"
    ).fetchone()[0]
    if newest:
        con.execute(
            """
            UPDATE comments SET created_at = datetime(?, '-1 minute')
            WHERE rowid = (
              SELECT c.rowid FROM comments c
              JOIN items it ON it.id = c.item_id
              WHERE c.author = 'Alex Kim' AND it.kind = 'page'
              ORDER BY c.created_at DESC LIMIT 1
            )
            """,
            (newest,),
        )
        con.commit()

    leftovers = 0
    for table in tables:
        cols = con.execute(f"PRAGMA table_info({table})").fetchall()
        for c in cols:
            if not (c["type"] or "").upper().startswith("TEXT"):
                continue
            name = c["name"]
            n = con.execute(
                f"SELECT count(*) FROM {table} WHERE {name} LIKE '%midagedev%'"
                f" OR {name} LIKE '%김현철%'"
            ).fetchone()[0]
            leftovers += n
    con.close()

    print(f"scrubbed {total} rows across {len(tables)} tables; leftovers: {leftovers}")
    return 0 if leftovers == 0 else 1


if __name__ == "__main__":
    sys.exit(main())
