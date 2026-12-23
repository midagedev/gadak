#!/usr/bin/env python3
"""Compare every remote call gadak makes with what the vendors publish (GDK-2132).

    python3 tools/api-deprecations.py [--specs DIR]

Red when a route or field gadak uses is marked deprecated, or is gone from the
specification. Confluence's v1 routes were both long before they answered 410
(GDK-2129), and nothing here looked. Response headers would not have told:
Jira's deprecated /priority sends none.

ROUTES is kept by hand; a path segment that appears in the Go sources and not
here is red too. Linear's queries are read from internal/linear/queries.go.
--specs reads the files from DIR (names in SPECS) instead of the network.
"""
import json
import pathlib
import re
import sys
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parent.parent
DAC = "https://dac-static.atlassian.com/cloud/"
SPECS = {
    "jira.json": DAC + "jira/platform/swagger-v3.v3.json",
    "agile.json": DAC + "jira/software/swagger.v3.json",
    "v1.json": DAC + "confluence/swagger.v3.json",
    "v2.json": DAC + "confluence/openapi-v2.v3.json",
    "linear.graphql": "https://raw.githubusercontent.com/linear/linear/master/packages/sdk/src/schema.graphql",
}

# What gadak and tools/seed-demo ask Atlassian Cloud for. Calls that only Jira
# Server or the built-in tracker get are not here: see ELSEWHERE.
ROUTES = {
    "/rest/api/3": """
        GET /myself
        GET /status
        GET /field
        GET /issuetype
        GET /issuetype/{}
        GET /priority/search
        GET /resolution/search
        GET /project/search
        GET /project/{}/versions
        GET /filter/my
        GET /filter/favourite
        GET /user/search
        GET /issueLinkType
        POST /issueLink
        GET /issueLink/{}
        DELETE /issueLink/{}
        POST /search/jql
        POST /search/approximate-count
        POST /issue
        GET /issue/{}
        PUT /issue/{}
        GET /issue/{}/editmeta
        GET /issue/createmeta/{}/issuetypes/{}
        PUT /issue/{}/assignee
        GET /issue/{}/transitions
        POST /issue/{}/transitions
        GET /issue/{}/changelog
        GET /issue/{}/comment
        POST /issue/{}/comment
        PUT /issue/{}/comment/{}
        DELETE /issue/{}/comment/{}
        GET /issue/{}/remotelink
        POST /issue/{}/remotelink
        DELETE /issue/{}/remotelink/{}
        POST /issue/{}/attachments
        GET /attachment/{}
        GET /attachment/content/{}
        GET /project/{}
        GET /project/{}/statuses
        GET /search/jql
        POST /issue/bulk
        POST /component
        POST /version
    """,
    "/rest/agile/1.0": """
        GET /board
        GET /board/{}/project
        GET /board/{}/sprint
        POST /sprint
        POST /sprint/{}
        POST /sprint/{}/issue
        POST /backlog/issue
    """,
    "/wiki/rest/api": """
        GET /content/search
        GET /user/bulk
        POST /content/{}/child/attachment
        GET /content/{}/child/attachment/{}/download
        POST /content/{}/label
        POST /space
    """,
    "/wiki/api/v2": """
        GET /spaces
        GET /spaces/{}
        GET /pages
        POST /pages
        GET /pages/{}
        PUT /pages/{}
        GET /pages/{}/labels
        GET /pages/{}/versions
        GET /pages/{}/attachments
        GET /pages/{}/footer-comments
        GET /pages/{}/inline-comments
        POST /footer-comments
        GET /footer-comments/{}
        GET /footer-comments/{}/children
        GET /inline-comments/{}
        GET /inline-comments/{}/children
    """,
}

# Segments of calls that no Cloud specification can vouch for.
ELSEWHERE = {
    "claim",  # the built-in tracker's own
    "dev-status", "latest", "summary", "detail", "link",  # undocumented; off by default on Cloud
    "serverInfo", "2",  # the version 2 route, which the version 3 file leaves out
}

# Linear fields used although deprecated, with the reason.
KNOWN = {
    "Mutation.cycleCreate": "always refused; linearwriter.go turns that into a sentence (GDK-1678)",
}


def load(specs):
    out = {}
    for name, url in SPECS.items():
        if specs:
            text = (pathlib.Path(specs) / name).read_text()
        else:
            with urllib.request.urlopen(url, timeout=60) as res:
                text = res.read().decode()
        out[name] = text
    return out


def atlassian(texts):
    published = {}
    for name in ("jira.json", "agile.json", "v1.json", "v2.json"):
        prefix = "/wiki/api/v2" if name == "v2.json" else ""
        for path, methods in json.loads(texts[name])["paths"].items():
            for method, op in methods.items():
                if isinstance(op, dict):
                    route = method.upper() + " " + re.sub(r"\{[^}]+\}", "{}", prefix + path)
                    published[route] = bool(op.get("deprecated"))
    asked = []
    for prefix, lines in ROUTES.items():
        for line in lines.split("\n"):
            if line.strip():
                method, path = line.split()
                asked.append(f"{method} {prefix}{path}")
    bad = []
    for route in asked:
        if route not in published:
            bad.append(f"{route}: gone from the published specification")
        elif published[route]:
            bad.append(f"{route}: marked deprecated")
    return bad, len(asked)


def unlisted():
    """Path segments in the clients' string literals that ROUTES does not have."""
    known = set(ELSEWHERE)
    for prefix, lines in ROUTES.items():
        known.update(re.findall(r"[\w.-]+", prefix + " " + lines))
    files = [p for p in (ROOT / "internal/jira").glob("*.go") if not p.name.endswith("_test.go")]
    files += [ROOT / "internal/confluence/v2.go", ROOT / "tools/seed-demo/docs_seed.go"]
    bad = []
    for path in files:
        for n, line in enumerate(path.read_text().split("\n"), 1):
            for lit in re.findall(r'"((?:%s)?/[^"\s]*)"', line):
                for seg in lit.split("?")[0].split("/"):
                    if re.fullmatch(r"[A-Za-z][\w.-]*", seg) and seg not in known:
                        bad.append(f"{path.relative_to(ROOT)}:{n}: {lit}: '{seg}' is not in ROUTES")
    return bad


def linear_schema(text):
    """type -> field -> (result type, deprecated)."""
    text = re.sub(r'"""[\s\S]*?"""', "", text)
    types = {}
    for _, name, body in re.findall(r"^(type|interface) (\w+)[^{]*\{([\s\S]*?)^\}", text, re.M):
        fields = types.setdefault(name, {})
        # A field's arguments may span lines, and may be deprecated themselves.
        body = re.sub(r"^(  \w+)\([\s\S]*?^  \)", r"\1", body, flags=re.M)
        body = re.sub(r"^(  \w+)\([^\n]*?\)(?=:)", r"\1", body, flags=re.M)
        for field, result, rest in re.findall(r"^  (\w+):\s*\[?(\w+)([^\n]*)", body, re.M):
            fields[field] = (result, "@deprecated" in rest)
    return types


def linear_queries():
    src = (ROOT / "internal/linear/queries.go").read_text()
    decls = dict(re.findall(r"^(?:const|var) (\w+) = (`[^`]*`(?:\s*\+\s*(?:`[^`]*`|[\w.]+(?:\(\w+\))?))*)", src, re.M))

    def expand(name):
        out = ""
        for raw, ref in re.findall(r"`([^`]*)`|([\w.]+(?:\(\w+\))?)", decls[name]):
            out += (expand(ref) if ref in decls else "1") if ref else raw
        return out

    return {n: expand(n) for n in decls if re.match(r"`(query|mutation)\b", decls[n])}


def linear(text):
    types, bad, used = linear_schema(text), [], set()
    queries = linear_queries()
    for name, query in queries.items():
        query = re.sub(r'"[^"]*"', "", query)
        n = 1
        while n:  # arguments, innermost first
            query, n = re.subn(r"\([^()]*\)", " ", query)
        stack = ["Query" if query.startswith("query") else "Mutation"]
        last = stack[0]
        for tok in re.findall(r"[{}]|\w+", query.split("{", 1)[1]):
            if tok == "{":
                stack.append(last)
            elif tok == "}":
                stack.pop()
            else:
                where = f"{stack[-1]}.{tok}"
                field = types.get(stack[-1], {}).get(tok)
                if field is None:
                    bad.append(f"{name}: {where}: not in Linear's schema")
                    last = "?"
                    continue
                used.add(where)
                last = field[0]
                if field[1] and where not in KNOWN:
                    bad.append(f"{name}: {where}: marked deprecated")
        if stack:
            bad.append(f"{name}: unbalanced selection; this script cannot read it")
    return bad, len(queries), len(used)


def main():
    specs = sys.argv[2] if len(sys.argv) == 3 and sys.argv[1] == "--specs" else None
    texts = load(specs)
    bad, routes = atlassian(texts)
    lbad, queries, fields = linear(texts["linear.graphql"])
    bad += unlisted() + sorted(set(lbad))
    if routes < 50 or queries < 15 or fields < 60:
        bad.append(f"only {routes} routes, {queries} queries, {fields} fields read; the check is not seeing the sources")
    for line in bad:
        print("FAIL " + line)
    print(f"api-deprecations: {routes} Atlassian routes, {queries} Linear queries ({fields} fields), {len(bad)} problem(s)")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
