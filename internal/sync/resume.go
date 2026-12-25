package sync

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/store"
)

// fillMark is how far the first fill of one scope (a project, a team, a wiki
// space; "" for an unscoped listing) got. Stamps are the origin's own strings.
type fillMark struct {
	// Since is where changes made after the listing began are asked for: a
	// stamp no later than the moment the first page was read.
	Since string `json:"since,omitempty"`
	// Cursor is the stamp the listing had reached at the last committed page:
	// the oldest one read when it runs newest first, the newest when it runs
	// oldest first.
	Cursor string `json:"cursor,omitempty"`
	Done   bool   `json:"done,omitempty"`
}

// fillResume remembers the marks of a first fill in sync_state, so a fill cut
// off by a quit, a crash or a network failure goes on where it stopped
// (GDK-2140). The point is written down, never derived from the rows present:
// `gadak sync --issue` can bring in one old issue, and an oldest-row guess
// would then skip everything between it and the real cursor.
//
// A mark is only as good as what read the rows in front of it, so the stored
// document names those rules (fields asked for, schema level, locale) and a
// document with other rules is not used. Nor is any by a pass that was asked to
// be full: whoever types --full wants everything read again. Such a pass
// leaves marks of its own, for the next one that nobody asked to be full.
type fillResume struct {
	db       *store.DB
	sourceID string
	rules    string
	on       bool // marks are stored; off when this pass is no first fill
	stored   bool // sync_state holds a document
	resumed  bool // this pass went on from a stored mark
	marks    map[string]*fillMark
	warned   bool
	logf     func(string, ...any)
}

type fillDocument struct {
	Rules string               `json:"rules"`
	Marks map[string]*fillMark `json:"marks"`
}

func loadFillResume(ctx context.Context, db *store.DB, sourceID string, on bool, opts Options, rules ...any) *fillResume {
	r := &fillResume{db: db, sourceID: sourceID, on: on, marks: map[string]*fillMark{}, logf: opts.logf}
	b, _ := json.Marshal(append([]any{db.SchemaVersion()}, rules...))
	sum := sha256.Sum256(b)
	r.rules = hex.EncodeToString(sum[:8])
	raw, err := db.FillResume(ctx, sourceID)
	if err != nil || raw == "" {
		return r
	}
	r.stored = true
	var doc fillDocument
	if !on || opts.Full || json.Unmarshal([]byte(raw), &doc) != nil || doc.Rules != r.rules {
		return r
	}
	for scope, m := range doc.Marks {
		if m == nil || (!m.Done && !readableStamp(m.Cursor)) {
			continue
		}
		r.marks[scope] = m
	}
	return r
}

func readableStamp(s string) bool {
	_, ok := stampTime(s)
	return ok
}

func (r *fillResume) mark(scope string) fillMark {
	if m := r.marks[scope]; m != nil {
		return *m
	}
	return fillMark{}
}

func (r *fillResume) at(scope string) *fillMark {
	m := r.marks[scope]
	if m == nil {
		m = &fillMark{}
		r.marks[scope] = m
	}
	return m
}

// newestFirst notes one committed page of a listing ordered newest first.
func (r *fillResume) newestFirst(ctx context.Context, scope string, stamps []string) {
	oldest, newest := stampRange(stamps)
	if newest == "" {
		return
	}
	m := r.at(scope)
	if m.Since == "" {
		m.Since = newest
	}
	if m.Cursor == "" || jira.ISOTime(oldest) < jira.ISOTime(m.Cursor) {
		m.Cursor = oldest
	}
	r.save(ctx)
}

// oldestFirst notes one committed page of a listing ordered oldest first.
func (r *fillResume) oldestFirst(ctx context.Context, scope string, stamps []string) {
	_, newest := stampRange(stamps)
	if newest == "" {
		return
	}
	m := r.at(scope)
	if m.Cursor == "" || jira.ISOTime(newest) > jira.ISOTime(m.Cursor) {
		m.Cursor = newest
	}
	r.save(ctx)
}

func (r *fillResume) finish(ctx context.Context, scope string) {
	r.at(scope).Done = true
	r.save(ctx)
}

// forget drops one scope's mark; its own watermark has taken over.
func (r *fillResume) forget(ctx context.Context, scope string) {
	if r.marks[scope] == nil {
		return
	}
	delete(r.marks, scope)
	r.save(ctx)
}

// keepOnly forgets the scopes that are not configured any more.
func (r *fillResume) keepOnly(ctx context.Context, scopes []string) {
	for _, have := range slices.Sorted(maps.Keys(r.marks)) {
		if !slices.Contains(scopes, have) {
			r.forget(ctx, have)
		}
	}
}

// save writes the marks. Losing one costs re-reading a page, so a failure is
// logged once and never fails the pass.
func (r *fillResume) save(ctx context.Context) {
	if !r.on {
		return
	}
	doc := ""
	if len(r.marks) > 0 {
		b, err := json.Marshal(fillDocument{Rules: r.rules, Marks: r.marks})
		if err != nil {
			return
		}
		doc = string(b)
	}
	r.write(ctx, doc)
}

// clear drops the document after a pass that recorded its watermark.
func (r *fillResume) clear(ctx context.Context) {
	if r.stored {
		r.write(ctx, "")
	}
}

// write outlives a cancelled pass: the page in front of the mark is stored
// already, and quitting the app is the commonest way a first fill is cut off.
func (r *fillResume) write(ctx context.Context, doc string) {
	if err := r.db.SetFillResume(context.WithoutCancel(ctx), r.sourceID, doc); err != nil {
		if !r.warned {
			r.warned = true
			r.logf("sync: resume point not stored: %v", err)
		}
		return
	}
	r.stored = doc != ""
}

// stampRange is the oldest and newest readable stamp, in the origin's form.
func stampRange(stamps []string) (oldest, newest string) {
	for _, s := range stamps {
		if !readableStamp(s) {
			continue
		}
		if oldest == "" || jira.ISOTime(s) < jira.ISOTime(oldest) {
			oldest = s
		}
		if newest == "" || jira.ISOTime(s) > jira.ISOTime(newest) {
			newest = s
		}
	}
	return oldest, newest
}

// fillWalk is a full issue pass: every scope listed newest first, so the
// mirror is usable from the first page on, then what changed meanwhile.
type fillWalk struct {
	resume *fillResume
	// history lists a scope newest first, from upTo down when that is set,
	// and hands committed the stamps of each page after its rows are stored.
	history func(scope, upTo string, committed func(stamps []string)) error
	// changes lists what a scope saw at or after since.
	changes func(scope, since string) error
	// complete is set when this walk alone decides what the origin holds:
	// Linear's full pass deletes by it, and nothing later in the pass fetches
	// what it missed. Jira's key reconcile does both.
	complete bool
}

// run returns the watermark the pass may record, or "" when the newest stamp
// it read is right.
//
// The second listing exists because one watermark covers every scope. While
// project B is read, an issue of project A may change; the watermark is then
// B's newest stamp, past A's change, and no incremental pass asks for it
// again. The same goes for everything that changed between a cut-off and the
// pass that went on from it. One request per scope closes both. The watermark
// is the newest Since, not anything the second listing found: a change made
// while that ran must stay ahead of it.
//
// A complete walk runs it for a single scope too: an issue edited before its
// page was read jumps to the front of a newest-first listing and is not seen.
func (w fillWalk) run(ctx context.Context, scopes []string) (string, error) {
	r := w.resume
	for _, s := range scopes {
		m := r.mark(s)
		r.resumed = r.resumed || m.Done || m.Cursor != ""
		if m.Done {
			continue
		}
		if err := w.history(s, m.Cursor, func(stamps []string) { r.newestFirst(ctx, s, stamps) }); err != nil {
			return "", err
		}
		r.finish(ctx, s)
	}
	if !r.resumed && len(scopes) < 2 && !w.complete {
		return "", nil
	}
	floors := make([]string, 0, len(scopes))
	for _, s := range scopes {
		since := r.mark(s).Since
		if since == "" && !w.complete {
			continue // an empty scope; the key reconcile finds what is new in it
		}
		if since != "" {
			floors = append(floors, since)
		}
		if err := w.changes(s, since); err != nil {
			return "", err
		}
	}
	_, newest := stampRange(floors)
	return newest, nil
}

// scopesOrAll is the listing scopes of a configured project or team list; an
// empty list is one unscoped listing.
func scopesOrAll(configured []string) []string {
	if len(configured) == 0 {
		return []string{""}
	}
	return configured
}

func scopeList(scope string) []string {
	if scope == "" {
		return nil
	}
	return []string{scope}
}

// olderJQL is fullJQL from a cursor down. The cursor is rounded up by the
// overlap: JQL reads a time to the minute, and `<=` that minute would drop
// the issues later in it. It is written on the same clock as jqlTime. Without
// one, a stamp spelled with Z says nothing about the account's offset either
// (the built-in tracker keeps some), so the bound then leaves room for the
// easternmost one: reading a few issues again is a no-op, skipping them is
// not.
func olderJQL(project, cursor string, loc *time.Location) string {
	t, _ := stampTime(cursor) // checked when the mark was loaded
	t = t.Add(overlap)
	switch {
	case loc != nil:
		t = clockCeil(t, loc)
	case strings.HasSuffix(cursor, "Z"):
		t = t.Add(14 * time.Hour)
	}
	clause := fmt.Sprintf("updated <= %q", t.Format(jqlMinute))
	if project != "" {
		clause = fmt.Sprintf("project = %q AND %s", project, clause)
	}
	return clause + " ORDER BY updated DESC"
}

// jiraListing runs one Jira pass's issue listings. page stores a page, begin
// opens a listing's progress lines, newest is the newest stamp stored so far,
// and catchUp tells page that what follows overlaps this pass's own rows.
type jiraListing struct {
	c        *jira.Client
	cfg      *config.Config
	opts     Options
	state    store.SyncState
	pre      jiraPreflight
	fieldIDs []string
	page     func([]jira.Issue) error
	begin    func(startLine, countJQL string, withAbout bool)
	newest   func() string
	catchUp  func()
	resume   *fillResume
}

// run lists what this pass is for and returns the watermark it may record.
func (l jiraListing) run(ctx context.Context, res *Result) (string, error) {
	if res.Full {
		floor, err := fillWalk{resume: l.resume, history: l.history(ctx, "full sync: "), changes: func(p, since string) error {
			l.catchUp()
			loc := l.zone(ctx)
			l.begin("full sync: "+l.label(p)+" — changes since "+sinceLabel(since, loc), "", false)
			return l.c.Search(ctx, incrementalJQL(scopeList(p), since, loc), l.fieldIDs, true, l.page)
		}}.run(ctx, scopesOrAll(l.cfg.Projects))
		return cmp.Or(floor, l.newest()), err
	}
	if err := l.incremental(ctx); err != nil {
		return "", err
	}
	// The added projects' history is read after the incremental listing, so
	// its stamps say nothing about what changed elsewhere meanwhile: the
	// watermark stays at what that listing saw.
	floor := l.newest()
	return floor, l.backfill(ctx, res)
}

// zone is asked for only by a listing with a time bound; a first fill has none.
func (l jiraListing) zone(ctx context.Context) *time.Location {
	return l.opts.zone.resolve(ctx, l.c, l.opts)
}

func (l jiraListing) label(project string) string {
	if project == "" {
		return scopeLabel(l.cfg)
	}
	return project
}

// history lists one project newest activity first: the mirror is usable the
// moment the first page lands, instead of after every historical issue.
func (l jiraListing) history(ctx context.Context, what string) func(p, upTo string, committed func([]string)) error {
	return func(p, upTo string, committed func([]string)) error {
		jql, start := fullJQL(p), what+l.label(p)
		if t, ok := stampTime(upTo); ok {
			jql = olderJQL(p, upTo, l.zone(ctx))
			start += " — going on from " + t.Format("2006-01-02 15:04")
		}
		l.begin(start, jql, true)
		return l.c.Search(ctx, jql, l.fieldIDs, true, func(issues []jira.Issue) error {
			if err := l.page(issues); err != nil {
				return err
			}
			stamps := make([]string, len(issues))
			for i := range issues {
				stamps[i] = issues[i].Fields.Updated
			}
			committed(stamps)
			return nil
		})
	}
}

// incremental asks for what changed since the watermark.
func (l jiraListing) incremental(ctx context.Context) error {
	loc := l.zone(ctx)
	l.begin("incremental: "+scopeLabel(l.cfg)+" — changes since "+sinceLabel(l.state.Watermark, loc), "", false)
	if l.pre.discoveryMode && !l.cfg.HasBuiltInOrigin() {
		l.opts.logf("tip: run `gadak sync --full` once to auto-configure custom fields")
	}
	return l.c.Search(ctx, incrementalJQL(l.cfg.Projects, l.state.Watermark, loc), l.fieldIDs, true, l.page)
}

// backfill reads the history of a widened scope's added projects (GDK-2051).
// A failure returns before RecordSync, so the old scope signature stays and
// the next pass takes up the widen again, from the stored marks. It needs no
// second listing: the incremental leg of every attempt starts at the watermark
// the widen began with and covers the added projects too.
func (l jiraListing) backfill(ctx context.Context, res *Result) error {
	history := l.history(ctx, "backfill: ")
	for _, p := range l.pre.backfill {
		if m := l.resume.mark(p); !m.Done {
			if err := history(p, m.Cursor, func(stamps []string) { l.resume.newestFirst(ctx, p, stamps) }); err != nil {
				return err
			}
			l.resume.finish(ctx, p)
		}
		res.Backfilled = append(res.Backfilled, p)
	}
	return nil
}
