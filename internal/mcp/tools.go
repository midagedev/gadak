package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/fields"
	"github.com/midagedev/gadak/internal/jql"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/store"
	syncer "github.com/midagedev/gadak/internal/sync"
	"github.com/midagedev/gadak/internal/uifocus"
	"github.com/midagedev/gadak/internal/views"
)

// Tool names match contracts/agent.md. Do not add tools without updating that
// contract: every extra tool is context the agent must read before acting.
const (
	toolQuery  = "gadak_query"
	toolSearch = "gadak_search"
	toolIssue  = "gadak_issue"
	toolStatus = "gadak_status"
	toolShow   = "gadak_show"
)

// toolQueryDescription is long on purpose: agents without AGENTS.md only see
// this text, so the schema summary, the localization trap, and two working
// examples have to live here.
const toolQueryDescription = `Default tool for anything countable, grouped, joined, historical, or derived (reopen_count, status_changed_at, epic_key).
Run a read-only SQL query against the local gadak mirror (SQLite): Jira issues and Confluence wiki pages in one file.

Schema essentials:
- items: source-neutral spine — id, key, title, body_text, created_at, updated_at
- issues: Jira projection joined on issues.item_id = items.id — key, project_key,
  status, status_id, status_category (new|inprogress|done), priority, priority_rank,
  assignee, assignee_email, assignee_id, reporter, labels/components/fix_versions
  (JSON arrays; use json_each), fix_version_ids (same-order ids; join versions.id),
  sprint_id (join sprints.id) / sprint_name / sprint_state (filter on id or state,
  never the name),
  parent_key (direct parent), epic_key (nearest epic
  ancestor — group/aggregate on this), hierarchy_level (1=epic, 0=standard,
  -1=sub-task), reopen_count (times an issue left done and came back; 0 is normal,
  >0 is the signal), reopened_at, status_changed_at, resolved_at, comment_count,
  carryover_count (times an issue was carried into another sprint after the
  first; NULL — not 0 — when the origin supplies no changelog), first_sprint_id
  and first_sprint_at (which sprint it first entered and when: compare that
  stamp to sprints.start_at to see what was added mid-sprint),
  blocked_hours and blocked_since (how long the issue was flagged as blocked,
  and since when — NULL when the origin cannot say), resolution (the display
  name; resolution_id is the stable key), reopen_reason,
  open_blockers (recorded open blockers — an inward blocking link whose target
  is not done; 0 is what "gadak ready" means by ready),
  custom (mapped custom fields by alias, via json_extract; empty until
  "gadak fields --apply" has run — gadak_status's custom_fields.mapped says
  whether it has),
  security_level_id and security_level. Check security_level_id before quoting
  an issue anywhere public (a commit message, a summary, a chat): NULL means
  unrestricted, or a row the next sync has not rewritten. Key on the id, never
  on security_level — the names localize.
- my_open / handed_off: views with every issues_full column. my_open is assigned
  to me and not done; handed_off is reported by me and held by somebody else or
  by nobody. Use them for "my work"; both are empty when the workspace knows no
  identity.
- remote_links: web links on an issue (item_id, url, title, relationship). A
  pull request that a bot recorded as a link is here, not in dev_links.
- sprints / boards: rows of their own — sprints has id, board_id, name, goal,
  state (lowercase active|future|closed), start_at, end_at, complete_at,
  activated_at, external_id (the origin's own id). A sprint with no issues is
  here and nowhere else; the issues columns cannot answer "when does this
  sprint end". A sprint's daily burn-up is not a column either — it is computed
  from the changelog, and on a host with a shell "gadak sprint show <sprint-id>"
  prints it (scope, started, done per day). Filled on Jira with Jira Software (Cloud or Server), on the
  built-in tracker, and on Linear (a cycle is a sprint, a team is a board);
  empty on a Jira site without Jira Software.
- issues_full: VIEW of issues plus summary (the item title) and description_text
  (items.body_text, flattened plain text) — prefer it whenever the answer needs
  a human-readable title or the description as text, no join required.
- pages_full: VIEW of pages plus id (the numeric origin page id), title, url,
  author, created_at, updated_at and body_text — prefer it for wiki pages, no
  join required.
- pages: Confluence projection joined on pages.item_id = items.id — space_key,
  parent_id (page tree), version, labels (JSON array), body_adf, excerpt
  (≤200-rune body preview). Page title and body_text live on items
  (items.kind = 'page'; issues are kind 'issue'), and items.key on a page row
  is the numeric origin page id — the identifier page reads and writes key on
  (pages.item_id is an internal join id, not that).
- comments, attachments, changelog, links, dev_links: hang off items.id
  A comment with visibility_type != '' or jsd_public = 0 is restricted at the
  origin: do not quote it where people outside that group read.
- versions: project catalog (id, project_key, name, released, archived, release_date);
  join issues on fix_version_ids, never on the name array.
- item_refs: text-derived cross-refs — item_id (source), target_kind
  ('issue'|'page'), target_key (issue key or page id string), via ('url'|'text').
  Page bodies → issue keys; issue bodies/comments → page ids. Target need not
  exist; join items on key+kind to filter live rows. Index on (target_kind, target_key).
- items_fts: FTS5 over titles, labels, bodies, and comment text of BOTH kinds
  (WHERE items_fts MATCH 'term'; join items, then issues or pages by kind).
  CJK mid-compound matches: '결제' hits '간편결제' (cjk_bigram column). English
  stem variants match ('payments' hits 'payment'); middles still miss
  ('ency' ≠ 'idempotency'). Latin runs glued straight to CJK ('NMB-110'
  inside 追跡issueはNMB-110で) still match (script_runs column).
- sync_state: watermark, version, last_error, last_full_sync_at, schema_version

CRITICAL: filter on status_category / status_id / issue_type_id, never on display
names. Jira localizes status.name and issuetype.name per account, so
  WHERE status = 'In Progress'   -- WRONG: empty on a Korean account
  WHERE status_category = 'inprogress'  -- RIGHT: stable everywhere

Only SELECT or WITH is allowed. Results are capped (default 200 rows, hard max
1000; response also byte-capped). When truncated, the result says so — raise the
limit argument, or narrow the rows or columns, and retry. Never write to this database; writes go through the origin (Jira, another machine's serve, or gadak's own built-in tracker).

Examples:
1) Open work for someone, most urgent first:
  SELECT key, status, priority, summary FROM issues_full
  WHERE assignee_id = 'account-id-from-the-mirror' AND status_category != 'done'
  ORDER BY priority_rank = 0, priority_rank, updated_at DESC LIMIT 20;
  (priority_rank is 1 for the most urgent and 0 for no priority)

2) Issues stuck in progress the longest:
  SELECT key, status, ROUND(julianday('now') - julianday(status_changed_at), 1) AS days
  FROM issues WHERE status_category = 'inprogress' ORDER BY days DESC LIMIT 20;

3) Which epic carries the most reopened work:
  SELECT epic_key, COUNT(*) AS reopened FROM issues
  WHERE reopen_count > 0 AND epic_key IS NOT NULL
  GROUP BY epic_key ORDER BY reopened DESC LIMIT 5;

4) Wiki pages about an area (join pages through items; it.key is the numeric
  origin page id — the id gadak page edit takes):
  SELECT it.key, it.title, p.space_key FROM items_fts f
  JOIN items it ON it.rowid = f.rowid
  JOIN pages p ON p.item_id = it.id
  WHERE items_fts MATCH 'billing' LIMIT 10;`

const toolSearchDescription = `Find issues and wiki pages by a recalled phrase (FTS5 over titles, labels, bodies, comments of both).

Use ONLY when the user does not have keys yet and is remembering wording
("the ticket about webhook retry"). Argument: {query: string, limit?: number}.
Aliases: text, q.

CJK mid-compound matches: '결제' hits '간편결제' (cjk_bigram column). English
middles still miss ('ency' ≠ 'idempotency'). Latin runs glued straight to CJK
('NMB-110' inside 追跡issueはNMB-110で) still match (script_runs column).

Do NOT use this for counts, grouping, "who is loaded", "what is stuck",
"what was reopened", time windows, or epic rollups. Those are gadak_query.

Returns {total, issues:[{key,summary,status}], pages, matches}. total counts
every match; when limit cut the list, truncated is true. matches maps a
hit's key to {field, snippet}: the field that matched and the text around it.
Hydrate an issue key with gadak_issue, or present issue keys with gadak_show.
A pages[].key is a numeric wiki page id, not an issue key: gadak_issue and
gadak_show reject it and gadak sync will not help — read the page back with
gadak_query (SELECT it.title, it.body_text FROM items WHERE kind = 'page' AND key = '<id>').`

const toolIssueDescription = `Fetch one or more issues by key with full detail: list fields plus
description_text (plain text), description ADF, comments, attachments,
changelog history, linked issues, linked_prs (every pull request the issue
points at, whichever way it was recorded), refs (web links and pointers to
other workspaces), ref_pages, backlink_pages, and dev_links.
Pass {key: "NMB-140"} for one issue, or {keys: ["NMB-140", "NMB-141"]} for
several (same document shape, wrapped as {"issues":[…], "missing"?:[…]}).
Use when you need the whole conversation around a key.`

const toolStatusDescription = `Return which mirror answered and how fresh it is.

workspace is the mirror you are reading ("default" for the root) and
workspace_source is what selected it — "flag", "stored" (a default somebody set
with gadak workspace use), "default", or the name of the environment variable
that supplied it. Quote workspace whenever the answer could differ per site;
say workspace_source too when nobody in this conversation chose it.
actor is the identity writes from this session record (actor.slug, with the
source that resolved it); absent means no identity resolved and a write would
land as the origin's default user.

Freshness: watermark, version, last_error, last_full_sync_at (all of the issue
source; sources.jira, sources.linear and sources.confluence have the same for
each, so a failed wiki sync is sources.confluence.last_error), schema_version, row counts (issues, issue_comments, page_comments), origin_type (jira|jira-server|linear|gadak)
and transport (local|remote), the older workspace kind (connected|standalone)
with its origin, and frozen (sync is paused when true). A paired workspace is
origin_type gadak over transport remote — kind still calls it connected — plus
a pairing object (endpoint, label).
custom_fields.mapped is the number of configured field aliases; 0 means
issues.custom is unmapped (empty json_extract results may mean gadak fields
--apply has not run).
During a first full sync the payload carries first_sync {phase, fetched,
total, wiki_pending} — results are partial; work with what has landed;
do not start a second sync.
Check this before acting on answers that matter — a stalled watermark can
mean a quiet project or a broken sync.`

// toolShowDescription is the presentation tool: it writes ui-focus and returns
// no issue rows. Numbers are from the running UI (500 ms poll) and uifocus.MaxAge.
const toolShowDescription = `Focus the running gadak app or serve tab on a view. This tool only presents — it does not return issue data or answers. The running gadak window picks the request up within 500 ms while visible (2 minute TTL); gadak_show does not open a window itself.

Pass exactly one of: jql (documented JQL subset or navigator URL), keys (issue keys, given order, cap 500), issue (one key's detail), or name (stored or synced view; same lookup as gadak views open <name>). SQL answers; show presents.

Writes a local ui-focus file for this process workspace and returns {hash, applied, unsupported, file}. Does not write to the mirror or to Jira.`

// Tool is one entry in tools/list.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func toolDefinitions() []Tool {
	out := []Tool{
		{
			Name:        toolQuery,
			Description: toolQueryDescription,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"sql": map[string]any{
						"type":        "string",
						"description": "A single SELECT or WITH statement. Multi-statement and non-SELECT SQL are rejected.",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Max rows to return (default 200, hard max 1000).",
						"minimum":     1,
						"maximum":     hardRowLimit,
					},
				},
				"required":             []string{"sql"},
				"additionalProperties": false,
			},
		},
		{
			Name:        toolSearch,
			Description: toolSearchDescription,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{
						"type":        "string",
						"description": "Free-text search query (FTS5 syntax; plain phrases work).",
					},
					"text": map[string]any{
						"type":        "string",
						"description": "Alias of query.",
					},
					"q": map[string]any{
						"type":        "string",
						"description": "Alias of query.",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "Maximum matches (default 20, hard max 1000).",
						"minimum":     1,
						"maximum":     hardRowLimit,
					},
				},
				"required":             []string{},
				"additionalProperties": false,
			},
		},
		{
			Name:        toolIssue,
			Description: toolIssueDescription,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"key": map[string]any{
						"type":        "string",
						"description": "Issue key, e.g. NMB-140 (case-insensitive). Exactly one of key or keys.",
					},
					"keys": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Issue keys in given order. Same document per key as {key}. Exactly one of key or keys.",
					},
				},
				"required":             []string{},
				"additionalProperties": false,
			},
		},
		{
			Name:        toolStatus,
			Description: toolStatusDescription,
			InputSchema: map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"additionalProperties": false,
			},
		},
		{
			Name:        toolShow,
			Description: toolShowDescription,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"jql": map[string]any{
						"type":        "string",
						"description": "JQL subset or navigator URL. Unsupported clauses are listed and not applied.",
					},
					"keys": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"maxItems":    jql.MaxKeys,
						"description": "Issue keys in given order (cap 500). Writes ks= comma-joined.",
					},
					"issue": map[string]any{
						"type":        "string",
						"description": "Issue key to focus in detail (e.g. NMB-140). Writes issue=KEY.",
					},
					"name": map[string]any{
						"type":        "string",
						"description": "Saved view or synced Jira filter name (same lookup as gadak views open <name>).",
					},
				},
				"additionalProperties": false,
			},
		},
	}
	// gadak_retro is built next door from internal/retro, and the ui.tokens
	// surface (GDK-769) next to it from the settings catalog: both have
	// generated enums and generated prose, so a description here cannot teach
	// a value the server does not accept.
	out = append(out, retroToolDefinition())
	// gadak_sprint is the third caller of store.SprintBurnup, beside the CLI
	// verb and the burnup endpoint — the series is computed, so gadak_query
	// cannot stand in for it (GDK-1826).
	out = append(out, sprintToolDefinition())
	// gadak_recents reads back the trail visits.go writes; its one argument is
	// the CLI flag and its kind vocabulary is generated from the store
	// constants RecordVisit validates against.
	out = append(out, recentsToolDefinition())
	out = append(out, uiToolDefinitions()...)
	// The GDK-599 staleness notice rides six of these results as a second
	// content item. Driven from carriesFreshnessNotice — the single owner of
	// which tools emit it — rather than hand-copied into six descriptions,
	// where the seventh tool to start emitting it would be the one nobody
	// documented (GDK-1813).
	for i := range out {
		if carriesFreshnessNotice(out[i].Name) {
			out[i].Description += freshnessNoticeSentence
		}
	}
	return out
}

// callTool dispatches a tools/call. Failures that the agent can fix (bad SQL,
// unknown key) return isError content, not JSON-RPC errors. This is the only
// place that turns a Go error into isError text; withErrorPrefix owns the
// ERROR: token so models cannot mistake a failure for an empty result.
func (s *Server) callTool(name string, args map[string]any) (content []contentItem, isError bool) {
	// GDK-1812: one validator for every tool, before anything else runs.
	//
	// The behaviour used to split at the delta boundary — gadak_retro and
	// gadak_recents refused an argument they did not have, the seven older
	// tools read the keys they knew and ignored the rest. A host that sent
	// `weeks` instead of `since` got a refusal; a host that sent `weeks` to
	// gadak_query got a confident answer to a question it had not asked.
	//
	// The allowlist is the tool's own InputSchema (additionalProperties is
	// already false there), so the contract tools/list publishes is the
	// contract the server enforces — there is no second list to keep.
	def, listed := lookupTool(name)
	if !listed {
		// Unknown tool is a protocol-level invalid params (caller should list first).
		return textResult(withErrorPrefix(fmt.Sprintf("unknown tool %q — use tools/list", name))), true
	}
	if bad := unknownArgs(args, toolArgNames(def)); len(bad) > 0 {
		return textResult(withErrorPrefix(refuseUnknownArgs(def, bad))), true
	}
	// gadak_show keys/issue/jql do not read the mirror (same as views open --keys / KEY / --jql).
	// Name lookup opens it inside toolShow. The ui.tokens pair reads and writes
	// config.json and never opens the mirror at all. Other tools still require
	// the file.
	if name != toolShow && name != toolUITokens && name != toolUISet {
		if err := s.ensureDB(); err != nil {
			return textResult(withErrorPrefix(err.Error())), true
		}
	}
	var (
		out []contentItem
		err error
	)
	switch name {
	case toolQuery:
		out, err = s.toolQuery(args)
	case toolSearch:
		out, err = s.toolSearch(args)
	case toolIssue:
		out, err = s.toolIssue(args)
	case toolStatus:
		out, err = s.toolStatus(args)
	case toolShow:
		out, err = s.toolShow(args)
	case toolRetro:
		out, err = s.toolRetro(args)
	case toolSprint:
		out, err = s.toolSprint(args)
	case toolRecents:
		out, err = s.toolRecents(args)
	case toolUITokens:
		out, err = s.toolUITokens(args)
	case toolUISet:
		out, err = s.toolUISet(args)
	default:
		// Listed above and not dispatched here: a tool that exists in the
		// roster and nowhere else. TestEveryListedToolIsCallable is the
		// standing assertion that this branch is unreachable.
		return textResult(withErrorPrefix(fmt.Sprintf("tool %q is listed but has no handler — this is a gadak bug", name))), true
	}
	if err != nil {
		return textResult(withErrorPrefix(err.Error())), true
	}
	// The staleness notice rides only successful results, appended as its
	// own content item so the payload above stays byte-identical (GDK-599).
	// Error results say one thing — the failure and its fix; a staleness
	// line after ERROR: would dilute the retry teaching.
	if carriesFreshnessNotice(name) {
		if line := s.mirrorFreshnessLine(); line != "" {
			out = append(out, contentItem{Type: "text", Text: line})
		}
	}
	return out, false
}

func (s *Server) toolQuery(args map[string]any) ([]contentItem, error) {
	sqlText, ok := stringArg(args, "sql")
	if !ok || strings.TrimSpace(sqlText) == "" {
		return nil, errors.New("gadak_query requires {sql: string}")
	}
	limit := intArg(args, "limit", 0)
	res, err := runQuery(s.DBPath, s.whoAmI(), sqlText, limit)
	if err != nil {
		return nil, err
	}
	return s.marshalResult(res)
}

func (s *Server) toolSearch(args map[string]any) ([]contentItem, error) {
	text, via, ok := searchQueryArg(args)
	if !ok {
		return nil, fmt.Errorf("ERROR: gadak_search missing query string. You sent argument keys: [%s].\nRetry with {query: string, limit?: number}. Aliases accepted: text, q.\nThis is not an empty search result.", receivedArgKeys(args))
	}
	if via == "query" {
		Logf("search arg via %q", via)
	} else {
		Logf("search arg via alias %q", via)
	}
	limit := intArg(args, "limit", 20)
	if limit <= 0 {
		limit = 20
	}
	if limit > hardRowLimit {
		limit = hardRowLimit
	}
	res, err := s.runSearch(context.Background(), text, limit)
	if err != nil {
		return nil, err
	}
	// Best match first: IssueLitesByKeys returns rows in the ranked key order.
	// Missing keys (FTS hit without an issues row) still emit {key} below.
	lites, err := s.db.IssueLitesByKeys(context.Background(), res.Keys)
	if err != nil {
		return nil, err
	}
	byKey := make(map[string]store.IssueLite, len(lites))
	for _, l := range lites {
		byKey[l.IssueKey] = l
	}
	type hit struct {
		Key     string `json:"key"`
		Summary string `json:"summary"`
		Status  string `json:"status"`
	}
	hits := make([]hit, 0, len(res.Keys))
	for _, k := range res.Keys {
		if l, ok := byKey[k]; ok {
			hits = append(hits, hit{Key: l.IssueKey, Summary: l.Summary, Status: l.Status})
		} else {
			hits = append(hits, hit{Key: k})
		}
	}
	pages := res.Pages
	if pages == nil {
		pages = []store.PageLite{}
	}
	matches := res.Matches
	if matches == nil {
		matches = map[string]store.SearchMatch{}
	}
	body := map[string]any{"total": res.Total, "issues": hits, "pages": pages, "matches": matches}
	if res.Truncated {
		body["truncated"] = true
	}
	return s.marshalResult(body)
}

func (s *Server) toolIssue(args map[string]any) ([]contentItem, error) {
	keys, err := issueKeysArg(args)
	if err != nil {
		return nil, err
	}
	var (
		docs    []map[string]any
		missing []string
	)
	for _, key := range keys {
		body, err := s.issuePayload(key)
		if errors.Is(err, store.ErrNotFound) {
			missing = append(missing, key)
			continue
		}
		if err != nil {
			return nil, err
		}
		docs = append(docs, body)
	}
	if len(docs) == 0 {
		// A page id pasted as an issue key is the search-surface write-gap:
		// neither checking the key nor syncing can fix it, so say what it is.
		hint := ""
		for _, k := range missing {
			if h := pageIDHint(k); h != "" {
				hint = h
				break
			}
		}
		if len(missing) == 1 {
			return nil, fmt.Errorf("%s is not in the mirror — check the key, or run `gadak sync`%s", missing[0], hint)
		}
		return nil, fmt.Errorf("none of the keys are in the mirror: %s — check the keys, or run `gadak sync`%s", strings.Join(missing, ", "), hint)
	}
	if len(keys) == 1 {
		return s.marshalIssueResult(docs[0])
	}
	// Shrink each document's comments under the byte cap before wrapping.
	for _, body := range docs {
		if err := shrinkIssueComments(body, s.resultCap()); err != nil {
			return nil, err
		}
	}
	out := map[string]any{"issues": docs}
	if len(missing) > 0 {
		out["missing"] = missing
	}
	return s.marshalResult(out)
}

// issuePayload is one `gadak issue --json` document: list row plus Detail
// fields, including description_text / dev_links / wiki cross-refs.
func (s *Server) issuePayload(key string) (map[string]any, error) {
	d, err := s.loadDetail(context.Background(), key)
	if err != nil {
		return nil, err
	}
	lites, err := s.db.IssueLitesByKeys(context.Background(), []string{key})
	if err != nil {
		return nil, err
	}
	var lite *store.IssueLite
	if len(lites) > 0 {
		lite = &lites[0]
	}
	prs := store.ListLinkedPRs(d.DevLinks, d.Attachments, d.Refs)
	if prs == nil {
		prs = []store.LinkedPR{}
	}
	body := map[string]any{
		"issue_key":        d.IssueKey,
		"description_adf":  d.DescriptionADF,
		"description_text": d.DescriptionText,
		"comments":         d.Comments,
		"attachments":      d.Attachments,
		"history":          d.History,
		"linked_issues":    d.LinkedIssues,
		"dev_links":        d.DevLinks,
		"refs":             d.Refs,
		"linked_prs":       prs,
		"ref_pages":        d.RefPages,
		"backlink_pages":   d.BacklinkPages,
	}
	if lite != nil {
		body["issue"] = *lite
	}
	store.AliasIssueKey(body)
	return body, nil
}

func (s *Server) toolStatus(args map[string]any) ([]contentItem, error) {
	_ = args
	// GDK-1813: which mirror answered, and what chose it.
	//
	// SKILL.md tells every agent to "say which mirror you read", and until now
	// this tool could only answer `profile` — the empty string on the root
	// workspace, which cannot distinguish "the default" from "a stored default
	// somebody set last week" from "GADAK_WORKSPACE in an environment I did not
	// configure". `gadak status --json` has carried workspace /
	// workspace_source for exactly that since GDK-619; a shell-less host had
	// no way to ask.
	//
	// Shape owner is the CLI: cmd/gadak/workspace_cmd.go (workspaceJSONName /
	// workspaceJSONSource) — package main, so it cannot be imported and the
	// three lines below are a deliberate second implementation of it, the same
	// arrangement visits.go states for the visit recorders. What is NOT
	// duplicated is the policy: config.NormalizeProfile owns the display-name
	// mapping (GDK-619) and config.WorkspaceSource owns the verdict; only the
	// JSON key names are restated here.
	st := map[string]any{
		"profile":          s.Profile,
		"workspace":        config.NormalizeProfile(s.Profile),
		"workspace_source": workspaceSourceValue(),
	}
	// A shell-less host must be able to tell one origin from another
	// (GDK-420); origin.Describe is the single owner of the kind verdict,
	// and the two axes ride beside it (GDK-1280). cfg outlives the block:
	// FirstSync below reads the wiki configuration from it.
	var cfg *config.Config
	if c, err := config.LoadFor(s.Profile); err == nil {
		cfg = c
		kind, originDesc := origin.Describe(cfg)
		st["kind"] = kind
		st["origin_type"] = cfg.OriginType()
		st["transport"] = cfg.Transport()
		st["origin"] = originDesc
		st["frozen"] = cfg.SyncFrozen()
		st["custom_fields"] = cfg.CustomFieldsStatus()
		// The resolved actor (GDK-586, GDK-1813): the identity this session's
		// writes record. `gadak status --json` has carried it since GDK-586 and
		// SKILL.md points agents at actor.slug; the shell-less surface could
		// not answer it. Absent when the ladder resolves nothing, exactly like
		// the CLI — writes then use the origin's default user.
		if actor, ok := config.ResolveActor(cfg); ok {
			st["actor"] = actor
		}
		// Same pairing object as `gadak status --json` (origin.PairedStatus).
		if rem, err := origin.PairedStatus(cfg); err != nil {
			st["pairing_error"] = err.Error()
		} else if rem != nil {
			st["pairing"] = map[string]string{
				"endpoint": rem.Endpoint,
				"label":    rem.Label,
			}
		}
	} else {
		st["custom_fields"] = (*config.Config)(nil).CustomFieldsStatus()
	}
	ctx := context.Background()
	ss, err := s.db.IssueSyncState(ctx)
	if err != nil {
		return nil, err
	}
	st["watermark"] = ss.Watermark
	st["version"] = ss.Version
	st["schema_version"] = ss.SchemaVersion // live PRAGMA; SyncState is the owner (GDK-526)
	st["sync_count"] = ss.SyncCount
	if ss.FirstSyncAt != nil {
		st["first_sync_at"] = *ss.FirstSyncAt
	}
	if ss.LastFullSyncAt != nil {
		st["last_full_sync_at"] = *ss.LastFullSyncAt
	} else {
		st["last_full_sync_at"] = ""
	}
	if ss.LastError != nil && *ss.LastError != "" {
		st["last_error"] = *ss.LastError
	}
	if ss.SyncedAt != nil {
		st["synced_at"] = *ss.SyncedAt
	}
	if sources, err := s.db.SyncSources(ctx); err == nil {
		st["sources"] = sources
	}
	// GDK-1700: the mirror-owned first-sync fact (GDK-1677) — the same
	// sync.FirstSync doc `gadak status --json` prints, read from the live
	// sync_progress row so a sync another process started shows here too.
	// nil (no live first pass) emits no key, exactly like the CLI.
	if doc := syncer.FirstSync(ctx, s.db, cfg); doc != nil {
		st["first_sync"] = doc
	}
	// Counts match `gadak status --json`: issues raw, and the comments
	// table split by meaning — the shared table mixes issue and wiki
	// comments, and one "comments" figure would disagree with the settings
	// runtime on every mirror with wiki comments (GDK-628, GDK-1113).
	var issues int
	if err := countQuery(s.DBPath, "SELECT COUNT(*) FROM issues", &issues); err == nil {
		st["issues"] = issues
	}
	if n, err := s.db.IssueCommentCount(ctx); err == nil {
		st["issue_comments"] = n
	}
	if n, err := s.db.PageCommentCount(ctx); err == nil {
		st["page_comments"] = n
	}
	return s.marshalResult(st)
}

func (s *Server) toolShow(args map[string]any) ([]contentItem, error) {
	which, err := showInputs(args)
	if err != nil {
		return nil, err
	}
	var (
		hash        string
		applied     []string
		unsupported []string
	)
	switch which {
	case "jql":
		text, _ := stringArg(args, "jql")
		hash, applied, unsupported, err = s.hashFromJQL(strings.TrimSpace(text))
		if err != nil {
			return nil, err
		}
	case "keys":
		raw, _, kerr := stringSliceArg(args, "keys")
		if kerr != nil {
			return nil, kerr
		}
		keys := jql.SplitKeys(strings.Join(raw, ","))
		if err := jql.CheckKeyLimit(len(keys)); err != nil {
			return nil, err
		}
		if len(keys) == 0 {
			return nil, errors.New("gadak_show keys is empty")
		}
		f := jql.EmptyFilter()
		f.Keys = keys
		hash = jql.Hash(f, jql.Display{})
		applied = []string{"keys"}
	case "issue":
		raw, _ := stringArg(args, "issue")
		k := strings.ToUpper(strings.TrimSpace(raw))
		if !fields.IssueKeyLiteral(k) {
			return nil, fmt.Errorf("gadak_show issue %q is not a Jira key (want ABC-123)", raw)
		}
		hash = "issue=" + k
		applied = []string{"issue"}
	case "name":
		name, _ := stringArg(args, "name")
		name = strings.TrimSpace(name)
		if err := s.ensureDB(); err != nil {
			return nil, err
		}
		v, err := views.FindView(s.db, name)
		if err != nil {
			return nil, err
		}
		if hash, err = v.OpenHash(); err != nil {
			return nil, err
		}
		applied, unsupported = v.Applied, v.Unsupported
	default:
		return nil, errors.New("gadak_show requires exactly one of jql, keys, issue, or name")
	}
	if applied == nil {
		applied = []string{}
	}
	if unsupported == nil {
		unsupported = []string{}
	}
	if err := uifocus.WriteFor(s.Profile, hash); err != nil {
		return nil, err
	}
	path, err := uifocus.PathFor(s.Profile)
	if err != nil {
		return nil, err
	}
	return s.marshalResult(map[string]any{
		"hash":        hash,
		"applied":     applied,
		"unsupported": unsupported,
		"file":        path,
	})
}

// showInputs returns the single provided axis, or an error when zero or several
// of jql/keys/issue/name are set. Empty strings do not count; a present keys
// array does (even if empty — that fails later as "keys is empty").
func showInputs(args map[string]any) (string, error) {
	var fields []string
	if s, ok := stringArg(args, "jql"); ok && strings.TrimSpace(s) != "" {
		fields = append(fields, "jql")
	}
	if _, present, err := stringSliceArg(args, "keys"); err != nil {
		return "", err
	} else if present {
		fields = append(fields, "keys")
	}
	if s, ok := stringArg(args, "issue"); ok && strings.TrimSpace(s) != "" {
		fields = append(fields, "issue")
	}
	if s, ok := stringArg(args, "name"); ok && strings.TrimSpace(s) != "" {
		fields = append(fields, "name")
	}
	if len(fields) != 1 {
		if len(fields) == 0 {
			return "", errors.New("gadak_show requires exactly one of jql, keys, issue, or name")
		}
		return "", fmt.Errorf("gadak_show requires exactly one of jql, keys, issue, or name (got %s)", strings.Join(fields, ", "))
	}
	return fields[0], nil
}

// hashFromJQL is cmd/gadak/views.go's: resolve names against the mirror, and
// refuse a query none of which can be applied. What was applied and what was
// not is returned instead of printed.
func (s *Server) hashFromJQL(text string) (hash string, applied, unsupported []string, err error) {
	if err := s.ensureDB(); err != nil {
		return "", nil, nil, err
	}
	me := jql.Identity{}
	if cfg, err := config.LoadFor(s.Profile); err == nil {
		me = syncer.IdentityFromConfig(cfg)
	}
	parsed := jql.Parse(text, jql.Opts{Email: me.Email, AccountID: me.AccountID})
	if parsed.Error != "" {
		return "", nil, nil, fmt.Errorf("jql: %s", parsed.Message)
	}
	if err := s.db.ResolveJQL(context.Background(), &parsed, me); err != nil {
		return "", nil, nil, err
	}
	if parsed.NothingApplied() {
		return "", nil, nil, fmt.Errorf("nothing in this JQL can be applied — unsupported: %s", strings.Join(parsed.Unsupported, "; "))
	}
	return jql.Hash(parsed.Filters, parsed.Display), parsed.Applied, parsed.Unsupported, nil
}

func countQuery(dbPath, q string, n *int) error {
	db, err := store.OpenReadOnly(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.QueryRow(q).Scan(n)
}

func stringSliceArg(args map[string]any, key string) (vals []string, present bool, err error) {
	if args == nil {
		return nil, false, nil
	}
	v, ok := args[key]
	if !ok || v == nil {
		return nil, false, nil
	}
	switch t := v.(type) {
	case []string:
		return t, true, nil
	case []any:
		out := make([]string, 0, len(t))
		for i, item := range t {
			s, ok := item.(string)
			if !ok {
				return nil, true, fmt.Errorf("%s[%d] must be a string", key, i)
			}
			out = append(out, s)
		}
		return out, true, nil
	default:
		return nil, true, fmt.Errorf("%s must be an array of strings", key)
	}
}

// issueKeysArg accepts {key} or {keys}, not both. Order is preserved.
func issueKeysArg(args map[string]any) ([]string, error) {
	key, hasKey := stringArg(args, "key")
	key = strings.ToUpper(strings.TrimSpace(key))
	raw, hasKeys, err := stringSliceArg(args, "keys")
	if err != nil {
		return nil, err
	}
	if hasKey && key != "" && hasKeys {
		return nil, errors.New("gadak_issue requires exactly one of key or keys")
	}
	if hasKeys {
		var keys []string
		for _, k := range raw {
			k = strings.ToUpper(strings.TrimSpace(k))
			if k != "" {
				keys = append(keys, k)
			}
		}
		if len(keys) == 0 {
			return nil, errors.New("gadak_issue keys is empty")
		}
		return keys, nil
	}
	if key == "" {
		return nil, errors.New("gadak_issue requires {key: string} or {keys: string[]}")
	}
	return []string{key}, nil
}

// pageIDHint teaches the other identifier a read surface can hand out: a
// purely numeric key is a wiki page id (items.key where kind='page'), never
// an issue key, so the sync advice cannot make gadak_issue find it. Keys
// arrive uppercased from issueKeysArg; issue-key shapes and any other
// non-numeric text get no hint.
func pageIDHint(key string) string {
	if key == "" || fields.IssueKeyLiteral(key) {
		return ""
	}
	for i := 0; i < len(key); i++ {
		if key[i] < '0' || key[i] > '9' {
			return ""
		}
	}
	return " — a numeric id is a wiki page id, not an issue key; read it with gadak_query (items.kind = 'page' AND items.key = the id)"
}

// workspaceSourceValue is the workspace_source value, byte-for-byte the one
// `gadak status --json` prints: flag | stored | default, or the name of the
// environment variable that supplied the workspace. Restated from
// cmd/gadak/workspace_cmd.go's workspaceJSONSource because that lives in
// package main; config.WorkspaceSource is the verdict's owner, and the branch
// below is only the naming convention for the JSON (GDK-1813).
func workspaceSourceValue() string {
	kind, envName := config.WorkspaceSource()
	if kind == config.SourceEnv {
		return envName
	}
	if kind == "" {
		return config.SourceDefault
	}
	return kind
}

// toolArgNames are the argument names a tool publishes: the property names of
// its own InputSchema, sorted. The single owner of "what this tool takes" —
// tools/list hands the client this map, and callTool validates against the
// same one, so the two cannot drift (GDK-1812).
func toolArgNames(t Tool) []string {
	props, _ := t.InputSchema["properties"].(map[string]any)
	names := make([]string, 0, len(props))
	for k := range props {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// unknownArgs names the keys of args that names does not allow, sorted. One
// function for the whole package: gadak_retro and gadak_recents each carried a
// copy of it differing only in the list they closed over (GDK-1812).
func unknownArgs(args map[string]any, names []string) []string {
	var bad []string
	for k := range args {
		if !slices.Contains(names, k) {
			bad = append(bad, k)
		}
	}
	sort.Strings(bad)
	return bad
}

// refuseUnknownArgs is the sentence a refused call reads. It names what was
// rejected and what the tool does take, because an argument that is silently
// dropped is a wrong answer the reader cannot see — a window nobody asked for,
// a limit nobody set.
func refuseUnknownArgs(def Tool, bad []string) string {
	accepted := toolArgNames(def)
	if len(accepted) == 0 {
		return fmt.Sprintf("%s does not take %s — it takes no arguments", def.Name, strings.Join(bad, ", "))
	}
	return fmt.Sprintf("%s does not take %s — it takes %s (the arguments tools/list publishes for it)",
		def.Name, strings.Join(bad, ", "), strings.Join(accepted, ", "))
}

func stringArg(args map[string]any, key string) (string, bool) {
	if args == nil {
		return "", false
	}
	v, ok := args[key]
	if !ok || v == nil {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

// searchQueryArg picks the first non-empty string among query, text, q.
func searchQueryArg(args map[string]any) (text, via string, ok bool) {
	for _, key := range []string{"query", "text", "q"} {
		s, present := stringArg(args, key)
		if present && strings.TrimSpace(s) != "" {
			return s, key, true
		}
	}
	return "", "", false
}

func receivedArgKeys(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

func intArg(args map[string]any, key string, def int) int {
	if args == nil {
		return def
	}
	v, ok := args[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return def
		}
		return int(i)
	default:
		return def
	}
}

func textResult(msg string) []contentItem {
	return []contentItem{{Type: "text", Text: msg}}
}

// withErrorPrefix is the single owner of the isError body prefix so a model
// cannot mistake a tool failure for an empty result.
func withErrorPrefix(msg string) string {
	if strings.HasPrefix(msg, "ERROR:") {
		return msg
	}
	return "ERROR: " + msg
}

func (s *Server) resultCap() int {
	if s != nil && s.resultByteCap > 0 {
		return s.resultByteCap
	}
	return maxResultBytes
}

// marshalResult encodes v as JSON text content, enforcing the byte budget by
// dropping trailing rows when the payload is a queryResult.
func (s *Server) marshalResult(v any) ([]contentItem, error) {
	capn := s.resultCap()
	if qr, ok := v.(*queryResult); ok {
		return marshalQueryResult(qr, capn)
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	if len(b) > capn {
		// Non-query payloads (detail/search/status) are still capped: return a
		// short note rather than blowing the agent context.
		return nil, fmt.Errorf("result exceeds %d bytes (%d); narrow the request (e.g. lower limit, or use gadak_query for specific columns)", capn, len(b))
	}
	return []contentItem{{Type: "text", Text: string(b)}}, nil
}

// marshalIssueResult shrinks comments (newest kept) when the payload exceeds
// the byte cap. Search stays on marshalResult (its payload is already limited).
func (s *Server) marshalIssueResult(body map[string]any) ([]contentItem, error) {
	capn := s.resultCap()
	if err := shrinkIssueComments(body, capn); err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(body, "", "  ")
	if err != nil {
		return nil, err
	}
	return []contentItem{{Type: "text", Text: string(b)}}, nil
}

// shrinkIssueComments drops oldest comments until body fits capn. Mutates body.
func shrinkIssueComments(body map[string]any, capn int) error {
	comments := issueComments(body)
	original := len(comments)
	for {
		b, err := json.MarshalIndent(body, "", "  ")
		if err != nil {
			return err
		}
		if len(b) <= capn {
			return nil
		}
		if len(comments) == 0 {
			return fmt.Errorf("result exceeds %d bytes (%d); narrow the request (e.g. lower limit, or use gadak_query for specific columns)", capn, len(b))
		}
		// Detail comments are oldest-first (created_at, id). Drop the oldest half.
		cut := len(comments) / 2
		if cut < 1 {
			cut = 1
		}
		comments = comments[cut:]
		body["comments"] = comments
		body["truncated"] = true
		body["comments_omitted"] = original - len(comments)
	}
}

func issueComments(body map[string]any) []store.DetailComment {
	if body == nil {
		return nil
	}
	c, ok := body["comments"].([]store.DetailComment)
	if !ok {
		return nil
	}
	return c
}

func marshalQueryResult(qr *queryResult, capn int) ([]contentItem, error) {
	for {
		b, err := json.MarshalIndent(qr, "", "  ")
		if err != nil {
			return nil, err
		}
		if len(b) <= capn {
			return []contentItem{{Type: "text", Text: string(b)}}, nil
		}
		if len(qr.Rows) == 0 {
			return nil, fmt.Errorf("a single row exceeds the %d-byte response cap; select fewer columns", capn)
		}
		// Drop the last half of remaining rows until it fits.
		cut := len(qr.Rows) / 2
		if cut < 1 {
			cut = 1
		}
		qr.Rows = qr.Rows[:len(qr.Rows)-cut]
		qr.Count = len(qr.Rows)
		qr.Truncated = true
		qr.TruncationReason = fmt.Sprintf("response exceeded %d bytes; rows dropped — select fewer columns or lower limit", capn)
	}
}

// dbMissingMessage is the human guidance when the mirror file is absent.
func dbMissingMessage(path string) string {
	if _, err := os.Stat(path); err != nil {
		return fmt.Sprintf("no mirror at %s — run `gadak init && gadak sync` first", path)
	}
	return ""
}
