package migrate

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/midagedev/gadak/internal/adf"
	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/statuscat"
)

// ToJira is the third destination of `gadak migrate` (GDK-378) and the one
// that closes the built-in tracker's exit: a workspace that grew up here
// leaves for a real Jira project instead of being deleted by
// `init --replace-local`. It is the Linear sibling's shape
// (internal/migrate/linear.go) aimed at the Jira write verbs, and it maps
// by contract axis rather than display name — status_category picks the
// transition, priority_rank indexes the target catalog, the issue type is
// matched by the name createmeta itself reports.
//
// Idempotency is the sibling's: every created description ends with a
// `gadak-migrate: <KEY>` footer, and a run first asks the target project
// for issues carrying one. A matched issue is not created again, but it
// counts as done only when what is under it is there too: its status, parent,
// comments, attachments and links are read from the target, and what is
// missing is sent (complete.go, GDK-2154).
//
// What Jira cannot receive on this path (change history, wiki pages, real
// authorship, dev links, custom fields, sprints) is reported, never dropped
// in silence.

// --- helpers shared with the Linear destination -------------------------
//
// These live here rather than in linear.go because linear.go is the older
// path and this one is written against it; if a third destination arrives
// they want a file of their own.

// scopeIssues leaves out what only some people may see at the source, unless
// restricted asks for it, applies opt.Limit, and re-cuts parents and links to
// the kept set. held is the keys left out for the first reason. The returned
// slice is a copy: the caller's Doc is not edited.
func scopeIssues(all []Issue, limit int, restricted bool) (issues []Issue, keyset map[string]bool, droppedParents, droppedLinks int, held []string) {
	for _, is := range all {
		if is.SecurityLevel != "" && !restricted {
			held = append(held, is.Key)
			continue
		}
		issues = append(issues, is)
	}
	if limit > 0 && limit < len(issues) {
		issues = issues[:limit]
	}
	keyset = map[string]bool{}
	for _, is := range issues {
		keyset[is.Key] = true
	}
	for i := range issues {
		is := &issues[i]
		if is.Parent != "" && !keyset[is.Parent] {
			droppedParents++
			is.Parent = ""
		}
		kept := is.Links[:0:0]
		for _, l := range is.Links {
			if keyset[l.Inward+l.Outward] {
				kept = append(kept, l)
			} else {
				droppedLinks++
			}
		}
		is.Links = kept
	}
	return issues, keyset, droppedParents, droppedLinks, held
}

// levelReport is the line about issues with a security level: neither
// destination has the source's levels, so there everyone who sees the project
// or team would read them.
func levelReport(issues []Issue, held []string) []string {
	if len(held) > 0 {
		return []string{fmt.Sprintf("issues with a security level %d (%s): not sent, because everyone at the target could read them; --include-restricted sends them", len(held), strings.Join(held, ", "))}
	}
	n := 0
	for _, is := range issues {
		if is.SecurityLevel != "" {
			n++
		}
	}
	if n > 0 {
		return []string{fmt.Sprintf("security levels of %d issues (--include-restricted): everyone at the target can read them", n)}
	}
	return nil
}

// sourceTally is the network-free half of both destinations' count table.
type sourceTally struct {
	comments    int
	restricted  int // comments not everybody may read
	parents     int
	attachments int
	assigned    int
	history     int
}

func tallyIssues(issues []Issue) sourceTally {
	var t sourceTally
	for _, is := range issues {
		t.comments += len(is.Comments)
		for _, c := range is.Comments {
			if c.restricted() {
				t.restricted++
			}
		}
		t.attachments += len(is.Attachments)
		t.history += len(is.History)
		if is.Parent != "" {
			t.parents++
		}
		if is.Assignee != "" {
			t.assigned++
		}
	}
	return t
}

// foldRelations folds each issue's link rows into one relation per pair:
// outward on A = A→target, inward = target→A. normalize maps the source
// link-type name onto the destination's vocabulary; symmetric names the
// types whose two ends are interchangeable, so a pair stored on both ends
// with opposite directions still emits once.
func foldRelations(issues []Issue, normalize func(string) string, symmetric func(string) bool) []relation {
	seen := map[relation]bool{}
	var out []relation
	for _, is := range issues {
		for _, l := range is.Links {
			r := relation{typ: normalize(l.Type)}
			if l.Outward != "" {
				r.from, r.to = is.Key, l.Outward
			} else {
				r.from, r.to = l.Inward, is.Key
			}
			if symmetric(r.typ) && r.from > r.to {
				r.from, r.to = r.to, r.from
			}
			if !seen[r] {
				seen[r] = true
				out = append(out, r)
			}
		}
	}
	return out
}

// --- Jira destination ---------------------------------------------------

// JiraOptions scopes ToJira.
type JiraOptions struct {
	// ProjectKey is the target project in the Jira workspace this command
	// runs in. Required — Jira has no "default project".
	ProjectKey string
	// Limit keeps the first N issues by key (0 = all); references to the
	// cut-off rest are dropped and counted like out-of-set ones.
	Limit int
	// DryRun computes the mapping and counts without one network call.
	DryRun bool
	// SkipAttachments keeps attachment metadata in the count table but
	// uploads no bytes.
	SkipAttachments bool
	// IncludeRestricted also sends issues that have a security level.
	IncludeRestricted bool
	// Progress receives one line per created issue ("NMS-1 → ABC-42").
	Progress io.Writer
	// Target is the workspace the run writes to. It decides what a body is
	// there: a document, or the plain string a Jira Server takes
	// (origin.BodyValue). nil means a document.
	Target *config.Config
	// Fetch opens one attachment's bytes at the source — the origin's
	// stream folded with the source workspace's cache by AttachSource
	// (GDK-1960); bytes are streamed straight into the upload, never held
	// (GDK-1618 shape). nil falls back to bytes already carried in the
	// export (DataBase64 / Text — fixtures and tests), and an attachment
	// with neither is skipped.
	Fetch StreamFetch
}

// JiraReport is the run's honest half, in the Linear report's shape:
// counts, the mapping applied, and what did not travel (reportCore).
type JiraReport struct {
	Project string `json:"project"`
	DryRun  bool   `json:"dry_run"`
	reportCore
}

// jiraLinkName normalizes a source link-type name for matching against the
// target site's catalog. Jira's link types are named, not categorized, so
// the name is the only axis there is on either end (the display-name ban is
// about status/priority/type filters, which do have ids).
func jiraLinkName(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// jiraSymmetricLink names the link families whose two ends are
// interchangeable, so the same pair declared from both sides emits once.
func jiraSymmetricLink(name string) bool {
	switch name {
	case "relates", "related", "duplicate", "duplicates":
		return true
	}
	return false
}

// jiraPriorityIndex maps a source priority_rank (1 = most urgent, 0 =
// unset) onto a 0-based index into the target site's priority catalog,
// which is also ordered most urgent first (jira.PriorityCatalog). -1 means
// "leave unset, land on the project default".
//
// Same-size catalogs are position-for-position. Different sizes are
// proportional over the closed interval, so the two ends stay pinned: the
// most urgent rank lands on the most urgent priority and the least urgent
// on the least urgent, whichever catalog is longer.
func jiraPriorityIndex(rank, srcN, dstN int) int {
	if rank <= 0 || dstN <= 0 {
		return -1
	}
	if srcN <= 1 {
		if rank-1 < dstN {
			return rank - 1
		}
		return dstN - 1
	}
	if srcN == dstN {
		if rank-1 < dstN {
			return rank - 1
		}
		return dstN - 1
	}
	idx := int(math.Round(float64(rank-1) * float64(dstN-1) / float64(srcN-1)))
	if idx < 0 {
		idx = 0
	}
	if idx >= dstN {
		idx = dstN - 1
	}
	return idx
}

// adfNodes returns a document's top-level content array, or nil when raw is
// not an ADF document (empty, a bare string, unparsable).
func adfNodes(raw string) []any {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var doc struct {
		Type    string `json:"type"`
		Content []any  `json:"content"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil || doc.Type != "doc" {
		return nil
	}
	return doc.Content
}

// adfDoc wraps top-level nodes as an ADF document.
func adfDoc(nodes []any) json.RawMessage {
	b, err := json.Marshal(map[string]any{"type": "doc", "version": 1, "content": nodes})
	if err != nil {
		return jira.Doc("", nil)
	}
	return b
}

// jiraBodyNodes is migrate.go's body rule on the write side: the origin's
// ADF when it is a document, otherwise the text wrapped as paragraphs (what
// jira.Doc builds).
func jiraBodyNodes(text, bodyADF string) []any {
	if nodes := adfNodes(bodyADF); nodes != nil {
		return nodes
	}
	return adfNodes(string(jira.Doc(text, nil)))
}

// jiraDescriptionText is the description for an origin whose body field is a
// string (GDK-2160): the source's text and the footer under a wiki rule.
func jiraDescriptionText(is Issue) string {
	return is.Description + "\n\n----\ngadak-migrate: " + is.Key
}

// jiraDescription is the body plus the idempotency footer, as its own
// paragraph after a rule so a reader can see where the migration's mark
// starts. The footer's plain text is what parseMigrateFooter reads back off
// the scan, so it must be a line of its own — a paragraph is (adf.PlainText
// ends every block node with a newline).
func jiraDescription(is Issue) json.RawMessage {
	nodes := jiraBodyNodes(is.Description, is.DescriptionADF)
	nodes = append(append([]any{}, nodes...),
		map[string]any{"type": "rule"},
		map[string]any{"type": "paragraph", "content": []any{
			map[string]any{"type": "text", "text": "gadak-migrate: " + is.Key},
		}})
	return adfDoc(nodes)
}

// jiraCommentBody carries the source author and time as a bold first line —
// the Linear sibling's `**author · time**` header, built as an ADF strong
// mark because Jira stores a document, not markdown, and the asterisks
// would otherwise arrive as literal text.
func jiraCommentBody(header string, c Comment) json.RawMessage {
	nodes := []any{map[string]any{"type": "paragraph", "content": []any{
		map[string]any{"type": "text", "text": header,
			"marks": []any{map[string]any{"type": "strong"}}},
	}}}
	return adfDoc(append(nodes, jiraBodyNodes(c.Body, c.BodyADF)...))
}

// jiraCommentText is jiraCommentBody for a string body.
func jiraCommentText(header string, c Comment) string {
	return "*" + header + "*\n\n" + c.Body
}

// jiraMigrateJQL is the idempotency scan: everything in the target project
// whose description mentions the footer marker. `~` is Jira's text match,
// so it over-selects (a body that merely says the word) — parseMigrateFooter
// is what decides, and an over-selecting query is the safe direction.
func jiraMigrateJQL(project string) string {
	return fmt.Sprintf("project = %q AND description ~ %q ORDER BY created ASC", project, migrateLabel)
}

// ToJira emits doc into project opt.ProjectKey through client. st is the
// Build stats (for the not-migrated rows). Only doc.Issues travel; wiki
// pages would need a Confluence space and are reported instead.
//
// The run is a seven-stage pipeline on jiraRun: loadSource and sourceReport
// are the network-free dry-run product, and past the dry-run gate
// preflightTarget, scanExisting, createIssues, completeIssues and createLinks
// run in that order. counts closes the report either way. The stage methods
// carry the per-step rationale.
//
// A write the target refuses is listed in the report and the run goes on, so
// an error can come with a report: from createIssues on both are returned.
func ToJira(ctx context.Context, client *jira.Client, doc *Doc, st *Stats, opt JiraOptions) (*JiraReport, error) {
	if opt.ProjectKey == "" {
		return nil, fmt.Errorf("migrate: --project <KEY> is required for --to jira")
	}
	rep := &JiraReport{Project: opt.ProjectKey, DryRun: opt.DryRun}
	progress := opt.Progress
	if progress == nil {
		progress = io.Discard
	}
	r := &jiraRun{ctx: ctx, client: client, doc: doc, st: st, opt: opt, rep: rep, progress: progress,
		out:     sender{ctx: ctx, rep: &rep.reportCore},
		created: map[string]int{}, there: map[string]int{},
		target: map[string]string{}, held: map[string]*jiraHeld{}, linked: map[jiraLink]bool{}}
	r.loadSource()
	r.sourceReport()
	if opt.DryRun {
		r.counts(nil, nil)
		return rep, nil
	}

	// --- network from here on ---
	if err := r.preflightTarget(); err != nil {
		return nil, err
	}
	if err := r.scanExisting(); err != nil {
		return nil, err
	}
	stop := r.createIssues()
	if stop == nil {
		stop = r.completeIssues()
	}
	if stop == nil {
		stop = r.createLinks()
	}
	r.countLabels()
	r.counts(r.created, r.there)
	return rep, rep.result(stop)
}

// jiraRun is one ToJira execution: the inputs it started from, the report it
// fills, and the state one pipeline stage hands the next. See ToJira for the
// stage order.
type jiraRun struct {
	ctx      context.Context
	client   *jira.Client
	doc      *Doc
	st       *Stats
	opt      JiraOptions
	rep      *JiraReport
	progress io.Writer

	// loadSource: the migrated set and the source-side numbers.
	issues         []Issue
	keyset         map[string]bool
	withheld       []string // issues with a security level, not sent
	droppedParents int
	droppedLinks   int
	tally          sourceTally
	relations      []relation
	names          map[string]string
	typeName       map[string]string
	cats           map[string]bool
	labelSet       map[string]bool
	rankList       []int
	statuses       int // issues whose category is not the one a create lands in

	// preflightTarget: the target's catalogs and what was mapped onto them.
	types         []jira.CreateMetaIssueType
	defaultType   jira.CreateMetaIssueType
	priorities    []jira.NamedID
	srcPriorities int
	linkTypeID    map[string]string
	relatesID     string

	// the write stages: what this run sent (created) and what the target
	// already held (there), per row of the count table.
	out      sender
	created  map[string]int
	there    map[string]int
	existing map[string]string    // source key → target key, from the scan
	target   map[string]string    // existing plus this run's creates
	held     map[string]*jiraHeld // target key → what it held before this run
	linked   map[jiraLink]bool    // links seen at the target or made by this run
}

// jiraHeld is what an issue an earlier run made holds at the target.
type jiraHeld struct {
	fields   jira.Fields
	comments []string
	// moved: its status was changed after it was created, or that cannot be
	// ruled out. Then a status that differs from the source is somebody's
	// decision, not a transition that never ran.
	moved bool
}

// jiraLink is one link at the target: from <type> to, in target keys.
type jiraLink struct{ typeID, from, to string }

// loadSource is stage 1: cut the doc to the migrated set and tally every
// source-side number the report and the count table need. No network.
func (r *jiraRun) loadSource() {
	r.issues, r.keyset, r.droppedParents, r.droppedLinks, r.withheld = scopeIssues(r.doc.Issues, r.opt.Limit, r.opt.IncludeRestricted)
	r.tally = tallyIssues(r.issues)
	r.relations = foldRelations(r.issues, jiraLinkName, jiraSymmetricLink)

	r.names = map[string]string{}
	for _, u := range r.doc.Users {
		r.names[u.AccountID] = u.DisplayName
	}
	r.typeName = map[string]string{}
	for _, t := range r.doc.IssueTypes {
		r.typeName[t.ID] = t.Name
	}
	r.cats = map[string]bool{}
	ranks := map[int]bool{}
	r.labelSet = map[string]bool{}
	for _, is := range r.issues {
		r.cats[is.StatusCategory] = true
		if statuscat.Category(is.StatusCategory) != "new" {
			r.statuses++
		}
		ranks[is.PriorityRank] = true
		for _, l := range is.Labels {
			r.labelSet[l] = true
		}
	}
	r.rankList = make([]int, 0, len(ranks))
	for rk := range ranks {
		r.rankList = append(r.rankList, rk)
	}
	sort.Ints(r.rankList)
}

// sourceReport is stage 2: the network-free half of the report — the
// mapping lines that need no target catalog, and everything that did not
// travel.
func (r *jiraRun) sourceReport() {
	for _, c := range slices.Sorted(maps.Keys(r.cats)) {
		r.rep.Mapping = append(r.rep.Mapping, fmt.Sprintf("status_category %-10s → one transition into a target status of the same category (names are never matched)", c))
	}
	r.rep.Mapping = append(r.rep.Mapping,
		"priority_rank   → the same position in the target site's priority catalog (proportional when the two catalogs differ in length)",
		"issue type      → the target project's type of the same name; otherwise the project's default type",
		"link types      → the target site's link type of the same name; otherwise Relates",
		"comments        → body prefixed with a bold `author · time` line (Jira posts as the credential's user)",
		"description     → the origin's ADF plus a `gadak-migrate: <KEY>` footer (the idempotency key)",
		fmt.Sprintf("labels          → carried as-is (%d distinct)", len(r.labelSet)))

	r.rep.NotMigrated = append(r.rep.NotMigrated,
		fmt.Sprintf("history %d (Jira has no changelog write API — reopen counts and time-in-status start over at the target)", r.tally.history),
		fmt.Sprintf("authorship: the reporter and the authors of %d comments are text in the body; the credential's own user is the creator, and created/updated are the migration's own", r.tally.comments),
		fmt.Sprintf("assignees %d (the source's account ids do not exist on the target site; assign after the move)", r.tally.assigned))
	r.rep.NotMigrated = append(r.rep.NotMigrated, levelReport(r.issues, r.withheld)...)
	if origin.BodyDialect(r.opt.Target) == adf.DialectWiki {
		r.rep.NotMigrated = append(r.rep.NotMigrated, "formatting: a Jira Server keeps bodies as wiki markup, so descriptions and comments arrive as the source's text")
	}
	if r.opt.SkipAttachments && r.tally.attachments > 0 {
		r.rep.NotMigrated = append(r.rep.NotMigrated, fmt.Sprintf("attachment bytes %d (--skip-attachments: the count table shows them as not uploaded)", r.tally.attachments))
	}
	if r.st != nil {
		if r.st.Pages > 0 {
			r.rep.NotMigrated = append(r.rep.NotMigrated, fmt.Sprintf("wiki pages %d (this verb writes issues; a Confluence space is not a migrate destination)", r.st.Pages))
		}
		if r.st.DevLinks+r.st.CustomIssues+r.st.SprintIssues > 0 {
			r.rep.NotMigrated = append(r.rep.NotMigrated, fmt.Sprintf("dev links %d, issues with custom fields %d, issues with sprints %d", r.st.DevLinks, r.st.CustomIssues, r.st.SprintIssues))
		}
	}
	if r.droppedParents+r.droppedLinks > 0 {
		r.rep.NotMigrated = append(r.rep.NotMigrated, fmt.Sprintf("parents %d and links %d pointing outside the migrated set", r.droppedParents, r.droppedLinks))
	}
}

// counts appends the count table, the report's last rows in a dry run and
// in a real one (nil maps in the dry run: nothing was created or skipped).
func (r *jiraRun) counts(created, skipped map[string]int) {
	r.rep.addCountRow("issues", len(r.issues), created, skipped)
	r.rep.addCountRow("statuses", r.statuses, created, skipped)
	r.rep.addCountRow("comments", r.tally.comments, created, skipped)
	r.rep.addCountRow("parents", r.tally.parents, created, skipped)
	r.rep.addCountRow("links", len(r.relations), created, skipped)
	r.rep.addCountRow("labels", len(r.labelSet), created, skipped)
	r.rep.addCountRow("attachments", r.tally.attachments, created, skipped)
}

// preflightTarget is stage 3: read the target's catalogs before the first
// write — creatable issue types, the priority catalog, link types — and
// append the mapping lines that could only be written once those were read.
func (r *jiraRun) preflightTarget() error {
	metas, err := r.client.CreateMeta(r.ctx, []string{r.opt.ProjectKey})
	if err != nil {
		return fmt.Errorf("createmeta for project %s: %w", r.opt.ProjectKey, err)
	}
	for _, m := range metas {
		if strings.EqualFold(m.Key, r.opt.ProjectKey) {
			r.types = m.IssueTypes
		}
	}
	if len(r.types) == 0 {
		return fmt.Errorf("migrate: project %s has no creatable issue type for this credential", r.opt.ProjectKey)
	}
	// The default is the first non-subtask type: a sub-task cannot be
	// created without a parent, so it can never be the fallback.
	r.defaultType = r.types[0]
	for _, t := range r.types {
		if !t.Subtask {
			r.defaultType = t
			break
		}
	}
	typeMapped := map[string]string{}
	for _, is := range r.issues {
		if _, seen := typeMapped[is.Type]; seen {
			continue
		}
		_, to := r.typeIDFor(is.Type)
		from := r.typeName[is.Type]
		if from == "" {
			from = "(none)"
		}
		typeMapped[is.Type] = to
		r.rep.Mapping = append(r.rep.Mapping, fmt.Sprintf("issue type %-14s → %q", from, to))
	}

	priorities, err := r.client.PriorityCatalog(r.ctx)
	if err != nil {
		return fmt.Errorf("priority catalog: %w", err)
	}
	r.priorities = priorities
	r.srcPriorities = len(r.doc.Priorities)
	if r.srcPriorities == 0 {
		for _, rk := range r.rankList {
			if rk > r.srcPriorities {
				r.srcPriorities = rk
			}
		}
	}
	for _, rk := range r.rankList {
		_, name := r.priorityIDFor(rk)
		if name == "" {
			r.rep.Mapping = append(r.rep.Mapping, fmt.Sprintf("priority_rank %d → (unset — the project's default)", rk))
			continue
		}
		r.rep.Mapping = append(r.rep.Mapping, fmt.Sprintf("priority_rank %d → %q", rk, name))
	}

	linkTypes, err := r.client.IssueLinkTypes(r.ctx)
	if err != nil {
		return fmt.Errorf("issue link types: %w", err)
	}
	r.linkTypeID = map[string]string{}
	for _, lt := range linkTypes {
		r.linkTypeID[jiraLinkName(lt.Name)] = lt.ID
	}
	r.relatesID = r.linkTypeID["relates"]
	return nil
}

// typeIDFor maps a source issue type onto a creatable target type: the
// project's type of the same name (createmeta's own spelling, translated or
// untranslated), otherwise the project's default type.
func (r *jiraRun) typeIDFor(sourceType string) (string, string) {
	want := r.typeName[sourceType]
	if want != "" {
		for _, t := range r.types {
			if strings.EqualFold(t.Name, want) || strings.EqualFold(t.UntranslatedName, want) {
				return t.ID, t.Name
			}
		}
	}
	return r.defaultType.ID, r.defaultType.Name
}

// priorityIDFor maps a source priority_rank onto the target site's priority
// catalog (jiraPriorityIndex); "" means leave unset and land on the default.
func (r *jiraRun) priorityIDFor(rank int) (string, string) {
	i := jiraPriorityIndex(rank, r.srcPriorities, len(r.priorities))
	if i < 0 {
		return "", ""
	}
	return r.priorities[i].ID, r.priorities[i].Name
}

// searchLag is how long an issue may exist before Jira Cloud's search lists it.
const searchLag = 30 * time.Second

// pause waits, or ends early with the context. A variable for the tests.
var pause = func(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// scanExisting is stage 4: the idempotency scan — every issue in the target
// project whose description carries the migrate footer, keyed by source key.
//
// When the newest of them is seconds old, another run has only just ended, and
// the search may not list its last issues yet: they would be created a second
// time (GDK-2247). The scan then waits the lag out and looks once more.
func (r *jiraRun) scanExisting() error {
	newest, err := r.scanFooters()
	if err != nil {
		return err
	}
	if wait := searchLag - time.Since(newest); wait > 0 {
		wait = min(wait, searchLag) // a clock behind the site's
		fmt.Fprintf(r.progress, "%s was written to seconds ago: waiting %s for Jira's search to list everything\n",
			r.opt.ProjectKey, wait.Round(time.Second))
		pause(r.ctx, wait)
		_, err = r.scanFooters()
	}
	return err
}

// scanFooters fills existing and returns when the newest migrated issue was
// created, the zero time without one.
func (r *jiraRun) scanFooters() (newest time.Time, err error) {
	r.existing = map[string]string{} // source key → target key
	err = r.client.Search(r.ctx, jiraMigrateJQL(r.opt.ProjectKey), []string{"description", "created"}, false, func(page []jira.Issue) error {
		for _, ji := range page {
			// The oldest wins: a clone made at the target carries the footer
			// of the issue it was cloned from.
			k := parseMigrateFooter(adf.PlainText(ji.Fields.Description))
			if k == "" {
				continue
			}
			if r.existing[k] == "" {
				r.existing[k] = ji.Key
			}
			if at, ok := config.ParseTimestamp(ji.Fields.Created); ok && at.After(newest) {
				newest = at
			}
		}
		return nil
	})
	if err != nil {
		return newest, fmt.Errorf("scan %s for already-migrated issues: %w", r.opt.ProjectKey, err)
	}
	return newest, nil
}

// createIssues is stage 5: create the not-yet-migrated issues parent-first
// (the parent field rides the create call).
func (r *jiraRun) createIssues() error {
	for k, tk := range r.existing {
		if r.keyset[k] {
			r.target[k] = tk
		}
	}
	var pending []*Issue
	for i := range r.issues {
		if r.existing[r.issues[i].Key] != "" {
			r.there["issues"]++
			continue
		}
		pending = append(pending, &r.issues[i])
	}

	waiting := map[string]bool{} // not tried yet
	for _, is := range pending {
		waiting[is.Key] = true
	}
	for len(pending) > 0 {
		var rest []*Issue
		for _, is := range pending {
			if waiting[is.Parent] {
				rest = append(rest, is)
				continue
			}
			delete(waiting, is.Key)
			if err := r.createIssue(is); err != nil {
				return err
			}
		}
		if len(rest) == len(pending) {
			for _, is := range rest {
				r.droppedParents++
				is.Parent = ""
			}
			r.rep.Warnings = append(r.rep.Warnings, fmt.Sprintf("%d parents could not be ordered and were dropped", len(rest)))
		}
		pending = rest
	}
	return nil
}

func (r *jiraRun) createIssue(is *Issue) error {
	typeID, _ := r.typeIDFor(is.Type)
	fields := map[string]any{
		"project":     map[string]any{"key": r.opt.ProjectKey},
		"summary":     is.Summary,
		"description": origin.BodyValue(r.opt.Target, jiraDescriptionText(*is), jiraDescription(*is)),
		"issuetype":   map[string]any{"id": typeID},
	}
	if id, _ := r.priorityIDFor(is.PriorityRank); id != "" {
		fields["priority"] = map[string]any{"id": id}
	}
	if len(is.Labels) > 0 {
		fields["labels"] = is.Labels
	}
	if is.Duedate != "" {
		fields["duedate"] = is.Duedate
	}
	parent := r.target[is.Parent]
	if parent != "" {
		fields["parent"] = map[string]any{"key": parent}
	}
	var key string
	done, stop := r.out.send("create "+is.Key, func() (err error) {
		key, err = r.client.CreateIssue(r.ctx, fields)
		return err
	})
	if !done {
		return stop
	}
	r.target[is.Key] = key
	r.created["issues"]++
	switch {
	case parent != "":
		r.created["parents"]++
	case is.Parent != "":
		r.out.miss(r.name(is)+", parent "+is.Parent, "the parent is not at the target")
	}
	fmt.Fprintf(r.progress, "%s → %s\n", is.Key, key)
	return nil
}

// name is how the failed list names an issue: by both keys.
func (r *jiraRun) name(is *Issue) string { return is.Key + " → " + r.target[is.Key] }

// countLabels accounts the labels. They are a field on the create call, so a
// label is new when it rode an issue this run made, and already there when an
// earlier run's issue holds it at the target.
func (r *jiraRun) countLabels() {
	made, held := map[string]bool{}, map[string]bool{}
	for i := range r.issues {
		is := &r.issues[i]
		for _, l := range is.Labels {
			if r.isNew(is.Key) {
				made[l] = true
			} else if h := r.held[r.target[is.Key]]; h != nil && slices.Contains(h.fields.Labels, l) {
				held[l] = true
			}
		}
	}
	r.created["labels"] = len(made)
	for l := range held {
		if !made[l] {
			r.there["labels"]++
		}
	}
}

// isNew says an issue was created by this run: not there at the scan, and
// holding a target key now.
func (r *jiraRun) isNew(k string) bool { return r.existing[k] == "" && r.target[k] != "" }

// completeIssues is stage 6: the per-issue writes that need the issue to
// exist — the status transition, the parent, the comments, the attachments.
// For an issue an earlier run made, each is sent only when the target does not
// have it.
func (r *jiraRun) completeIssues() error {
	for i := range r.issues {
		is := &r.issues[i]
		if r.target[is.Key] == "" {
			continue // its create is on the failed list
		}
		held := &jiraHeld{}
		if !r.isNew(is.Key) {
			var stop error
			if held, stop = r.readHeld(is); stop != nil {
				return stop
			}
			if held == nil {
				continue
			}
		}
		for _, step := range []func(*Issue, *jiraHeld) error{
			r.completeStatus, r.completeParent, r.completeComments, r.completeAttachments,
		} {
			if stop := step(is, held); stop != nil {
				return stop
			}
		}
	}
	return nil
}

// readHeld reads what an issue of an earlier run holds now. nil without an
// error means it could not be read: nothing is sent to it then, because
// nothing says what would arrive twice.
func (r *jiraRun) readHeld(is *Issue) (*jiraHeld, error) {
	key := r.target[is.Key]
	h := &jiraHeld{}
	done, stop := r.out.send(r.name(is)+", reading what is already there", func() error {
		ji, err := r.client.Issue(r.ctx, key, []string{"status", "parent", "labels", "attachment", "issuelinks"})
		if err != nil {
			return err
		}
		h.fields = ji.Fields
		h.moved = jiraStatusChanged(ji.Changelog)
		if len(is.Comments) == 0 {
			return nil
		}
		cs, err := r.client.Comments(r.ctx, key)
		for _, c := range cs {
			h.comments = append(h.comments, adf.PlainText(c.Body))
		}
		return err
	})
	if !done {
		return nil, stop
	}
	r.held[key] = h
	for _, l := range h.fields.IssueLinks {
		// An issue names its counterpart under the end the counterpart is on;
		// outwardIssue there means this issue <type> the counterpart
		// (origin.ResolveLinkType has the measurement).
		switch {
		case l.OutwardIssue != nil:
			r.linked[jiraLink{l.Type.ID, key, l.OutwardIssue.Key}] = true
		case l.InwardIssue != nil:
			r.linked[jiraLink{l.Type.ID, l.InwardIssue.Key, key}] = true
		}
	}
	return h, nil
}

// jiraStatusChanged reports whether an inline changelog records a status
// change, or cannot rule one out: cut short, or from a Jira old enough to send
// field names only, which are localized.
func jiraStatusChanged(log *jira.Changelog) bool {
	if log == nil || log.Total > len(log.Histories) {
		return true
	}
	for _, h := range log.Histories {
		for _, it := range h.Items {
			if it.FieldID == "status" || it.FieldID == "" {
				return true
			}
		}
	}
	return false
}

// completeStatus sends one transition into a status of the source's category.
// The name is never compared — it is localized per account, and this is
// exactly the trap data-model.md names.
func (r *jiraRun) completeStatus(is *Issue, held *jiraHeld) error {
	cat := statuscat.Category(is.StatusCategory)
	if cat == "new" {
		return nil
	}
	if now := statuscat.Category(held.fields.Status.StatusCategory.Key); !r.isNew(is.Key) && now == cat {
		r.there["statuses"]++
		return nil
	} else if held.moved {
		r.rep.Warnings = append(r.rep.Warnings,
			fmt.Sprintf("%s is in status_category %q and the source says %q — its status was changed at the target, so it was left alone", r.name(is), now, cat))
		return nil
	}
	key := r.target[is.Key]
	moved := false
	done, stop := r.out.send(r.name(is)+", status "+cat, func() error {
		trs, err := r.client.Transitions(r.ctx, key)
		if err != nil {
			return err
		}
		for _, tr := range trs {
			if statuscat.Category(tr.To.StatusCategory.Key) == cat {
				moved = true
				return r.client.Transition(r.ctx, key, tr.ID, nil, nil)
			}
		}
		return nil
	})
	switch {
	case done && moved:
		r.created["statuses"]++
	case done:
		r.rep.Warnings = append(r.rep.Warnings,
			fmt.Sprintf("%s (%s) has no transition into status_category %q from the project's initial status — it stays where it landed", key, is.Key, cat))
	}
	return stop
}

// completeParent gives an issue of an earlier run the parent it was created
// without. A Jira Server keeps an epic outside the parent field, so there an
// epic is set again; that changes nothing.
func (r *jiraRun) completeParent(is *Issue, held *jiraHeld) error {
	if is.Parent == "" || r.isNew(is.Key) {
		return nil
	}
	want := r.target[is.Parent]
	switch have := held.fields.Parent; {
	case want == "":
		r.out.miss(r.name(is)+", parent "+is.Parent, "the parent is not at the target")
		return nil
	case have != nil && have.Key == want:
		r.there["parents"]++
		return nil
	case have != nil:
		r.rep.Warnings = append(r.rep.Warnings,
			fmt.Sprintf("%s is under %s at the target and the source says %s (%s) — it was left alone", r.name(is), have.Key, is.Parent, want))
		return nil
	}
	done, stop := r.out.send(r.name(is)+", parent "+is.Parent, func() error {
		return r.client.UpdateFields(r.ctx, r.target[is.Key], map[string]any{"parent": map[string]any{"key": want}})
	})
	if done {
		r.created["parents"]++
	}
	return stop
}

func (r *jiraRun) commentBody(c Comment) json.RawMessage {
	header := strings.TrimSpace(cmp.Or(r.names[c.Author], c.Author) + " · " + c.Created)
	return origin.BodyValue(r.opt.Target, jiraCommentText(header, c), jiraCommentBody(header, c))
}

func (r *jiraRun) completeComments(is *Issue, held *jiraHeld) error {
	what := func(c Comment) string { return r.name(is) + ", comment of " + c.Created }
	absent, unclear := missingComments(is.Comments, held.comments, func(c Comment) string { return adf.PlainText(r.commentBody(c)) })
	r.there["comments"] += len(is.Comments) - len(absent) - len(unclear)
	for _, c := range unclear {
		r.out.miss(what(c), "the target has comments with the same time and another text, so it was not sent; compare them there")
	}
	for _, c := range absent {
		done, stop := r.out.send(what(c), func() error {
			_, err := r.client.AddComment(r.ctx, r.target[is.Key], r.commentBody(c), c.Visibility, c.Internal)
			return err
		})
		if done {
			r.created["comments"]++
		}
		if stop != nil {
			return stop
		}
	}
	return nil
}

func (r *jiraRun) completeAttachments(is *Issue, held *jiraHeld) error {
	what := func(a Attachment) string { return fmt.Sprintf("%s, attachment %q", r.name(is), a.Filename) }
	absent, unclear := missingFiles(is.Attachments, held.fields.Attachment)
	r.there["attachments"] += len(is.Attachments) - len(absent) - len(unclear)
	if r.opt.SkipAttachments {
		return nil
	}
	for _, a := range unclear {
		r.out.miss(what(a), "the target has a file with the same name or the same size but not both, so it was not sent; compare them there")
	}
	for _, a := range absent {
		src, warn, err := jiraAttachmentSource(r.ctx, r.opt.Fetch, is.Key, a)
		if err != nil {
			r.out.miss(what(a), "reading it at the source: "+err.Error())
			continue
		}
		if warn != "" {
			r.rep.Warnings = append(r.rep.Warnings, fmt.Sprintf("attachment %q on %s: %s", a.Filename, is.Key, warn))
		}
		if src == nil {
			continue
		}
		done, stop := r.out.send(what(a), func() error {
			defer src.Close()
			_, err := r.client.Upload(r.ctx, r.target[is.Key], a.Filename, src)
			return err
		})
		if done {
			r.created["attachments"]++
		}
		if stop != nil {
			return stop
		}
	}
	return nil
}

// createLinks is stage 7: the relations, typed against the target site's
// link catalog with Relates as the fallback.
func (r *jiraRun) createLinks() error {
	unlinkable := map[string]bool{}
	fellBack := map[string]bool{}
	for _, rel := range r.relations {
		what := fmt.Sprintf("link %s %s %s", rel.from, rel.typ, rel.to)
		id := r.linkTypeID[rel.typ]
		note := ""
		if id == "" {
			id, note = r.relatesID, rel.typ
		}
		if id == "" {
			unlinkable[rel.typ] = true
			continue
		}
		l := jiraLink{id, r.target[rel.from], r.target[rel.to]}
		if l.from == "" || l.to == "" {
			r.out.miss(what, "one of the two issues is not at the target")
			continue
		}
		symmetric := note != "" || jiraSymmetricLink(rel.typ)
		reversed := r.linked[jiraLink{id, l.to, l.from}]
		if r.linked[l] || (symmetric && reversed) {
			r.there["links"]++
			continue
		}
		if reversed && !slices.Contains(r.relations, relation{typ: rel.typ, from: rel.to, to: rel.from}) {
			r.out.miss(what, "the target has it the other way round, which is how gadak up to 0.25 sent it; delete that link there and run this again")
			continue
		}
		if !r.knowsLinks(rel.from) && !r.knowsLinks(rel.to) {
			r.out.miss(what, "neither issue could be read at the target, so it was not sent")
			continue
		}
		done, stop := r.out.send(what, func() error {
			// from <type> to: LinkIssues takes the end that displays the
			// inward phrase first.
			return r.client.LinkIssues(r.ctx, id, l.to, l.from)
		})
		if stop != nil {
			return stop
		}
		if !done {
			continue
		}
		r.linked[l] = true
		r.created["links"]++
		if note != "" && !fellBack[note] {
			fellBack[note] = true
			r.rep.Warnings = append(r.rep.Warnings, fmt.Sprintf("link type %q has no counterpart on the target site — linked as Relates", note))
		}
	}
	if len(unlinkable) > 0 {
		r.rep.NotMigrated = append(r.rep.NotMigrated,
			fmt.Sprintf("links of %d type(s) absent from the target site, which also has no Relates type: %s",
				len(unlinkable), strings.Join(slices.Sorted(maps.Keys(unlinkable)), ", ")))
	}
	return nil
}

// knowsLinks: a new issue has no links but this run's, and one that was read
// has the ones it named.
func (r *jiraRun) knowsLinks(sourceKey string) bool {
	return r.isNew(sourceKey) || r.held[r.target[sourceKey]] != nil
}

// jiraAttachmentSource opens the bytes one attachment uploads: the source
// when fetch is set (origin folded with the cache by AttachSource,
// streamed, not held), else what the export carries. nil src with an empty
// warning is a plain skip (metadata-only row); a warning names why bytes
// that should exist could not be read.
func jiraAttachmentSource(ctx context.Context, fetch StreamFetch, issueKey string, a Attachment) (src io.ReadCloser, warn string, err error) {
	switch {
	case fetch != nil && a.SourceURL == "" && a.ContentID != "":
		status, _, body, ferr := fetch(ctx, issueKey, a.ContentID)
		switch {
		case ferr != nil:
			return nil, "", ferr
		case status == 404:
			return nil, "missing at the source (404)", nil
		case status != 200 || body == nil:
			return nil, fmt.Sprintf("source answered status %d", status), nil
		}
		return body, "", nil
	case a.DataBase64 != "":
		raw, derr := base64.StdEncoding.DecodeString(a.DataBase64)
		if derr != nil {
			return nil, "unreadable bytes in the export", nil
		}
		return io.NopCloser(bytes.NewReader(raw)), "", nil
	case a.Text != "":
		return io.NopCloser(strings.NewReader(a.Text)), "", nil
	}
	return nil, "", nil
}
