// Package sync fills the mirror from the configured sources (Jira, and
// Confluence when enabled). It only ever writes to the mirror, never to Jira
// or Confluence, and the rules it implements are in
// specs/000-product/contracts/sync.md.
package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/midagedev/gadak/internal/adf"
	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/confluence"
	"github.com/midagedev/gadak/internal/fields"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/jirafields"
	"github.com/midagedev/gadak/internal/linear"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/reflink"
	"github.com/midagedev/gadak/internal/statuscat"
	"github.com/midagedev/gadak/internal/store"
)

// SourceID is the slug the Jira connector owns in `sources` and `sync_state`.
const SourceID = "jira"

// Phase source names for Options.Phase. Callers report what the mirror is
// fetching; Progress carries how much. Keep these string values stable — the
// web client keys UI copy on them.
const (
	PhaseIssues    = "issues"
	PhaseDocuments = "documents"
	PhaseIdle      = ""
)

// overlap covers JQL's minute granularity on `updated`: an exact >= boundary
// drops issues updated in the same minute as the watermark.
const overlap = 2 * time.Minute

// baseFields is the explicit field list. `*all` is slow on a large site and
// pulls custom fields nobody mapped.
var baseFields = []string{
	"summary", "description", "environment", "issuetype", "status", "priority",
	"assignee", "reporter", "creator", "project", "parent", "labels", "components",
	"fixVersions", "versions", "duedate", "resolution", "created", "updated",
	"comment", "attachment", "issuelinks", "security",
}

// Options tunes one Run or Watch cycle. A nil Client or ConfluenceClient is
// built from cfg; a nil notifier uses OSNotifier and never aborts the loop; a
// Reload error keeps the previous config so a momentarily unreadable file
// cannot stop the mirror.
type Options struct {
	Full      bool
	Reconcile bool
	// Log, when set, receives one line per committed page and per pass.
	Log func(string)
	// Progress, when set, is called once per committed page with the running
	// totals. It exists so a caller can report progress without parsing Log.
	Progress func(fetched, changed int)
	// Phase, when set, is called with the connector a pass is about to run
	// ("issues", "documents") and with "" when the cycle has nothing in flight.
	// It exists so a caller can report *what* is being fetched; Progress carries
	// how much. Watch calls it around each source; one-shot callers set it too.
	Phase func(source string)
	// Client is for tests and for a server that wants to share one; nil builds
	// one from cfg.
	Client *jira.Client
	// ConfluenceClient is for tests; nil builds one from cfg when Confluence is configured.
	ConfluenceClient *confluence.Client
	// LinearClient is for tests; nil builds one from cfg when Linear is configured.
	LinearClient *linear.Client
	// notifier delivers OS desktop alerts for new personal-feed events after
	// each successful Watch cycle. Nil uses the package default: the shell's
	// injected Notifier when SetDefaultNotifier ran (desktop's wails adapter,
	// GDK-1580), else OSNotifier. Never aborts the loop.
	notifier Notifier
	// Reload re-reads the config at the top of each watch cycle. Nil keeps the
	// config Watch was called with. A reload error is logged and the previous
	// config stays in use: a momentarily unreadable file must not stop the mirror.
	Reload func() (*config.Config, error)
	// Tick, when > 0, is the Watch interval. The zero value derives from
	// cfg.EffectiveSyncIntervalSec() (an integer number of seconds), which is
	// the production path. Tests set a sub-second Tick so they do not sit on
	// that 1s floor.
	Tick time.Duration
	// sprintField caches the gh-sprint custom field id for one Watch (or one
	// Run). Nil means this call has no cache yet; runJiraPass allocates one.
	sprintField *sprintFieldCache
	// agileMemo is the loop's memory of boards that refuse a sprint listing
	// (agile.go). nil outside Watch: a one-shot pass asks every board.
	agileMemo *agileMemo
	// zone caches the zone Jira reads JQL times in (zone.go), under the same
	// rule as sprintField.
	zone *zoneMemo
	// wikiMemo is the Watch loop's memory of its quiet Confluence spaces
	// (confluence_quiet.go). Nil on a one-shot pass.
	wikiMemo *wikiMemo
}

// Result is the tally of one source pass (Run or RunConfluence).
// Fetched/Changed/Deleted count what this pass touched. Full is true when
// the pass had no watermark to increment from, or the caller asked for one.
// Watermark is the newest upstream timestamp recorded on success.
type Result struct {
	Full      bool
	Fetched   int
	Changed   int
	Deleted   int
	Watermark string
	// PageBodies and PageSkips are the Confluence pass's body-read tally: how
	// many page bodies this pass went to the source for (a hit that turned out
	// to be deleted still counts — the request was spent), and how many search
	// hits pageFetchGate answered from the mirror instead. They are the answer
	// to "how many bodies did that tick fetch?" — a quiet tick over an
	// unchanged corpus must report PageBodies 0. Jira leaves both at 0.
	PageBodies int
	PageSkips  int
	// Skips is the Jira pass's stamp-gate tally: incremental search hits the
	// mirror already held at exactly their `updated` stamp, answered without a
	// build or an upsert (GDK-1075). A quiet tick reports Fetched 0 and every
	// window hit here. Confluence leaves it at 0 (its gate reports PageSkips).
	Skips int
	// Backfilled names the projects a widened scope added and this pass read in
	// full history (GDK-2051); the projects already in scope were not re-read.
	Backfilled []string
}

func (o Options) logf(format string, args ...any) {
	if o.Log != nil {
		o.Log(fmt.Sprintf(format, args...))
	}
}

func (o Options) phasef(source string) {
	if o.Phase != nil {
		o.Phase(source)
	}
}

// ErrFrozen means this workspace refuses pulls from origin (config "frozen").
var ErrFrozen = errors.New("workspace is frozen: no sync into this mirror (config \"frozen\": true)")

// refuseIfFrozen is the gate every exported entry point calls first, so a new
// caller cannot reintroduce GDK-181 by forgetting a check of its own.
func refuseIfFrozen(cfg *config.Config) error {
	if cfg.SyncFrozen() {
		return ErrFrozen
	}
	return nil
}

// Run does one sync pass: full or incremental, plus a reconcile pass when asked
// for or after a full sync.
//
// A failure leaves the pages already committed in place and does not advance the
// watermark, so the next run re-reads from the last known-good point
// (contracts/sync.md invariants 2 and 3).
//
// An empty cfg.Projects means no project filter: the account's full visible
// issue set is the scope (one Search, not one per project).
func Run(ctx context.Context, cfg *config.Config, db *store.DB, opts Options) (Result, error) {
	if err := refuseIfFrozen(cfg); err != nil {
		return Result{}, err
	}
	var c *jira.Client
	return runSource(ctx, cfg, db, opts,
		sourceIdent{ID: SourceID, Kind: KindJira},
		true, // SupportsReconcile: full and opts.Reconcile both run reconcile
		"",
		func() (string, usageTaker, error) {
			c = opts.Client
			if c == nil {
				var err error
				c, err = origin.Client(cfg)
				if err != nil {
					return "", nil, err
				}
			}
			return c.BaseURL(), c, nil
		},
		func(state store.SyncState, res *Result) error {
			return runJiraPass(ctx, c, cfg, db, opts, state, res)
		},
	)
}

// runJiraPass is the Jira-specific body inside the shared runSource skeleton.
func runJiraPass(ctx context.Context, c *jira.Client, cfg *config.Config, db *store.DB, opts Options, state store.SyncState, res *Result) error {
	pre, err := fullPassReasons(ctx, cfg, db, opts, state, res)
	if err != nil {
		return err
	}

	// Status, priority and link-type catalogs load lazily, on the first page
	// that has an issue to process: a quiet incremental tick — every hit
	// answered by the stamp gate — spends no catalog requests (GDK-1075). A
	// load failure still fails the pass through the page callback's error
	// path. Link types ride the same lazy load: every batch of the run
	// attaches the same rows, one GET per run, not per page.
	var cats map[string]string
	var prios []string
	var linkTypes []store.LinkType
	loadCatalogs := func() error {
		if cats != nil {
			return nil
		}
		var err error
		if cats, err = c.Statuses(ctx); err != nil {
			return err
		}
		prios, err = c.Priorities(ctx)
		if err != nil {
			return err
		}
		jlts, err := c.IssueLinkTypes(ctx)
		if err != nil {
			return err
		}
		linkTypes = make([]store.LinkType, 0, len(jlts))
		for _, lt := range jlts {
			linkTypes = append(linkTypes, store.LinkType{ID: lt.ID, Name: lt.Name, Inward: lt.Inward, Outward: lt.Outward})
		}
		return nil
	}

	if opts.sprintField == nil {
		opts.sprintField = &sprintFieldCache{}
	}
	if opts.zone == nil {
		opts.zone = &zoneMemo{}
	}
	if opts.Reconcile {
		opts.sprintField.reset()
		opts.zone.refresh()
	}
	agile := opts.sprintField.resolve(ctx, c, opts)
	fieldIDs := appendSprintField(fieldList(cfg, res.Full), agile)
	var maxUTC, maxRaw string
	// pageBase / unitDenom drive per-Search progress lines. unitDenom < 0 means
	// the approximate count failed and the line has no denominator. The same
	// denominator rides the first-sync heartbeat (GDK-1677).
	heartbeat := &progressHeartbeat{db: db, sourceID: SourceID}
	pageBase := 0
	unitDenom := -1
	// fill watches a first fill — a full pass over a mirror that held no
	// issue of this scope — for the evidence that lets it skip the reconcile
	// key scan (see firstFill).
	fill := &firstFill{on: mirrorEmpty(ctx, db, cfg), countOK: true}
	// The Jira fetch pool's controller, one for the whole pass — a halving
	// earned on one page holds on the next (the Confluence pass's rule,
	// GDK-1673). Width is the shared --concurrency knob, clamped here; the
	// pool itself lives inside the page callback below. The throttle tally
	// covers the whole pass, catalogs included — the meter snapshot is taken
	// before any request this pass makes.
	thr := newThrottle(clampFetchWidth(FetchConcurrency))
	throttleBefore := c.Usage().Throttled
	// cue watches the fetched issues for one that points at a sprint the
	// mirror does not hold as the issue describes it (agile.go).
	cue := &sprintCue{}
	// catchingUp is set while a full pass lists what changed since it began:
	// those hits overlap what it already stored, so they go through the
	// stamp gate and stay out of the first-fill evidence.
	catchingUp := false
	// keyed is set while issues are fetched by key: each was named for a
	// reason its stamp may not show, so nothing is skipped.
	keyed := false
	refetch := loadRefetch(ctx, db, opts)
	page := func(issues []jira.Issue) error {
		if !catchingUp {
			fill.walked(issues)
		}
		// Stamp gate (GDK-1075, the pageFetchGate idea on the issue side): on
		// an incremental pass, a hit the mirror already holds at exactly this
		// `updated` stamp is the watermark's overlap window echoing, not a
		// change. It spends no build — none of build's per-issue comment /
		// changelog fetches — and no upsert; its stamp still advances the
		// watermark below. Jira's `updated` moves on comments and transitions
		// too, so equality really means unchanged. Full (and locale-rebuild,
		// which forces Full) re-reads everything: the repair path.
		if (!res.Full || catchingUp) && !keyed {
			kept, unchanged, err := changedIssues(ctx, db, issues)
			if err != nil {
				return err
			}
			res.Skips += len(unchanged)
			for _, iss := range unchanged {
				if u := jira.ISOTime(iss.Fields.Updated); u > maxUTC {
					maxUTC, maxRaw = u, iss.Fields.Updated
				}
			}
			issues = kept
		}
		if len(issues) == 0 {
			return nil
		}
		if err := loadCatalogs(); err != nil {
			return err
		}
		batch := newIssueBatch(cfg, cats, prios)
		batch.LinkTypes = linkTypes
		// A locale rewrite must go through the upsert's change detector: the
		// origin's `updated` did not move (nothing in the origin changed —
		// only our language did), but every display-name column did. Force is
		// the existing "the origin row is fresher than updated_at claims"
		// signal (single-issue write-through uses it for the same reason).
		//
		// A full pass forces for a second reason (GDK-1457): it is the pass
		// that promises the mirror is rebuilt from the payload, and a derived
		// column whose rule changed since the row's last edit is only
		// recomputed if the row is rewritten.
		if pre.localeRebuild || res.Full || keyed {
			batch.Force = true
		}
		// Catalog completion stays on the coordinator goroutine: cats is this
		// callback's map and pool workers must not write it.
		for i := range issues {
			// A status the site list did not cover is still known from the issue
			// itself, and a missing category can only lose a reopen.
			if id := issues[i].Fields.Status.ID; id != "" {
				if _, ok := cats[id]; !ok {
					cats[id] = statuscat.Category(issues[i].Fields.Status.StatusCategory.Key)
				}
			}
		}
		// The Jira fetch pool (GDK-1674): build's per-issue GETs — the comment
		// and changelog overflow reads the search response truncates, plus the
		// dev-status and remote-link reads build makes — fan out over the same
		// bounded worker set the Confluence pass uses (GDK-1673). The search
		// chain stays serial (each page token is minted by the previous page,
		// so it cannot fan out); fetchOrdered hands records to emit in listing
		// order, so the upsert below and the watermark advance are unchanged.
		// Width 1 is exactly the serial pass of pre-1674.
		fetchOne := func(pctx context.Context, iss jira.Issue) (builtIssue, error) {
			// A 429 was already waited out inside the transport (Retry-After);
			// the meter delta is how this fetch window tells the AIMD
			// controller, the same rule the Confluence workers follow.
			before := c.Usage().Throttled
			r, err := build(pctx, c, cfg, iss, agile)
			if c.Usage().Throttled > before {
				thr.NoteThrottle()
			} else {
				thr.NoteClean()
			}
			return r, err
		}
		if err := fetchOrdered(ctx, thr, issues, fetchOne, func(_ int, r builtIssue) error {
			batch.Records = append(batch.Records, r.IssueRecord)
			cue.note(ctx, db, r.IssueRecord)
			refetch.note(r)
			return nil
		}); err != nil {
			return err
		}
		changed, err := db.UpsertIssues(ctx, batch)
		if err != nil {
			return err
		}
		refetch.save(ctx)
		res.Fetched += len(issues)
		res.Changed += changed
		// The watermark moves only for a page that is committed, which is this
		// line being after the upsert rather than before it.
		for _, iss := range issues {
			if u := jira.ISOTime(iss.Fields.Updated); u > maxUTC {
				maxUTC, maxRaw = u, iss.Fields.Updated
			}
		}
		local := res.Fetched - pageBase
		if unitDenom >= 0 {
			pct := 0
			if unitDenom > 0 {
				pct = local * 100 / unitDenom
				if pct > 100 {
					pct = 100
				}
			}
			opts.logf("  %s / %s  (%d%%)", FormatCount(local), FormatCount(unitDenom), pct)
		} else {
			opts.logf("  %s issues", FormatCount(local))
		}
		if res.Full {
			heartbeat.touch(ctx, opts, res.Fetched, unitDenom)
		}
		if opts.Progress != nil {
			opts.Progress(res.Fetched, res.Changed)
		}
		return nil
	}

	// beginSearch resets per-page progress counters and optionally asks Jira for
	// a denominator. Count failures are silent (unitDenom stays -1). withAbout
	// puts " — about N issues" on the start line (full sync only; incremental
	// start lines carry the since-clock instead).
	beginSearch := func(startLine, countJQL string, withAbout bool) {
		pageBase = res.Fetched
		unitDenom = -1
		if opts.Log == nil && !res.Full {
			// The denominator exists for the log lines and the first-sync
			// heartbeat's total — Progress itself carries running totals, not
			// a total. Watch loops run with no Log; an incremental tick with
			// no Log still skips the count (one request every cycle saved,
			// GDK-1075), but a full pass asks even Logless, because the
			// sync_progress row it heartbeats is what serve's poll renders
			// (GDK-1677).
			return
		}
		if countJQL == "" {
			// Incremental passes a blank countJQL: the window is small, the
			// start line carries the since-clock, and the count would be one
			// extra request on every tick (GDK-1075).
			opts.logf("%s", startLine)
			return
		}
		n, ok := approxCount(ctx, c, countJQL)
		if ok {
			unitDenom = n
		}
		fill.counted(n, ok)
		if withAbout && ok {
			opts.logf("%s — about %s issues", startLine, FormatCount(n))
			return
		}
		opts.logf("%s", startLine)
	}

	// A first fill, and the back-fill of an added project, leave a mark after
	// every committed page and go on from it (resume.go, GDK-2140).
	listing := jiraListing{
		c: c, cfg: cfg, opts: opts, state: state, pre: pre, fieldIDs: fieldIDs, page: page, begin: beginSearch,
		newest: func() string { return maxRaw }, catchUp: func() { catchingUp = true },
		resume: loadFillResume(ctx, db, SourceID, state.Watermark == "" || len(pre.backfill) > 0, opts,
			fieldList(cfg, res.Full), cfg.FieldSpecs(), cfg.BodyFields, pre.syncedLocale, shouldFetchDevLinks(cfg, c), origin.SyncFetchesRemoteLinks(cfg, c)),
	}
	if maxRaw, err = listing.run(ctx, res); err != nil {
		return record(ctx, cfg, db, SourceID, err)
	}

	res.Watermark = maxRaw
	if skips := devStatusSkips.Swap(0); skips > 0 {
		opts.logf("dev-status: skipped on %d issues (the panel read is best-effort — Cloud marks the API internal)%s", skips, refetch.promise())
	}
	if skips := remoteLinkSkips.Swap(0); skips > 0 {
		opts.logf("remote links: skipped on %d issues (the read failed; their mirrored links are unchanged)%s", skips, refetch.promise())
	}
	// The fetch pool's one-line summary (GDK-1674), the Jira pass's own line
	// in the Confluence pass's shape (GDK-1673): configured width, the lowest
	// effective width AIMD sank to, and — only when the origin throttled —
	// the 429 count.
	sum := fmt.Sprintf("jira: concurrency=%d/%d", thr.Configured(), thr.MinEffective())
	if n := c.Usage().Throttled - throttleBefore; n > 0 {
		sum += fmt.Sprintf(" throttled=%d", n)
	}
	opts.logf("%s", sum)
	if err := db.RecordSync(ctx, SourceID, store.SyncResult{Watermark: maxRaw, FullSync: res.Full, Locale: pre.syncedLocale, Scope: pre.scope}); err != nil {
		return err
	}
	listing.resume.clear(ctx)

	// Divergence probe (GDK-1400). An incremental pass asks the origin
	// `updated >= watermark`, so a row that entered the origin carrying an
	// older stamp is invisible to it — forever, not until the next tick. The
	// hourly reconcile repairs that, but an hour of a silently short mirror is
	// an hour of wrong answers, and the field case ran for six days. One
	// request closes the gap: ask the origin how many issues the scope holds
	// and compare it with what the mirror holds. They agree on a level mirror,
	// and a disagreement is the one symptom this defect has.
	//
	// The cost is one approximate-count per tick — the same endpoint a full
	// pass already calls for its progress denominator — against the simplest
	// JQL there is (`project in (…)`). The escalation costs the key scan the
	// hourly reconcile would have paid anyway, brought forward. An origin whose
	// count is approximate enough to disagree with a level mirror would
	// reconcile every tick instead of hourly; that is the trade this makes, and
	// it is bounded by the reconcile's own cost, never by a full refetch.
	reconcileNow := opts.Reconcile || res.Full
	if !reconcileNow && diverged(ctx, c, db, cfg, opts) {
		reconcileNow = true
	}

	if reconcileNow {
		// Version catalog is a cache of GET /project/{key}/versions. Full and
		// reconcile refresh it; an incremental tick must not (GDK-532).
		syncVersionCatalog(ctx, c, db, cfg, opts)
		// The keyed fetch is the same page pipeline the search pass uses —
		// same field list, same build, same upsert — asked for an explicit
		// key set instead of a window. It deliberately runs after RecordSync:
		// these rows carry stamps behind the watermark and must never drag it
		// backwards, and max() would ignore them anyway.
		keyed = true
		fetchKeys := func(ctx context.Context, why string, keys []string) (int, error) {
			before := res.Fetched
			for _, batch := range keyBatches(keys) {
				beginSearch(fmt.Sprintf("reconcile: fetching %s %s", FormatCount(len(batch)), why), "", false)
				if err := c.Search(ctx, keyInJQL(batch), fieldIDs, true, page); err != nil {
					return res.Fetched - before, err
				}
			}
			return res.Fetched - before, nil
		}
		if err := reconcileUnlessLevel(ctx, c, db, cfg, opts, res, fill, refetch, fetchKeys); err != nil {
			return record(ctx, cfg, db, SourceID, err)
		}
	}

	// Custom-field discovery / field_usage refresh (before the done line).
	if pre.discoveryMode && res.Full {
		if err := runDiscovery(ctx, c, cfg, db, opts); err != nil {
			// cfg.Save failure propagates; other discovery errors are warnings.
			return err
		}
	} else if (res.Full || opts.Reconcile) && len(cfg.FieldSpecs()) > 0 {
		if err := refreshFieldUsage(ctx, db, cfg); err != nil {
			opts.logf("fields: usage refresh skipped: %v", err)
		}
	}

	// Owned + starred filters. Failure must not undo the issue pass.
	importFilters(ctx, c, cfg, db, opts)
	// Boards and sprints. A sprint state change is invisible to the issue
	// watermark — closing a sprint moves no `updated` on the done issues that
	// stay in it (GDK-1661) — so the agile listing is the only observation
	// path that change has, and a one-shot pass always reads it. A watch loop
	// reads it when the pass was full or a reconcile, when a fetched issue
	// pointed at a sprint, and otherwise once per sprintIntervalSec: on a
	// measured workspace the listing was 24 of a quiet tick's 31 requests
	// while sprints changed a few times a day. The bound on staleness is that
	// interval, and only for a change no issue carried.
	if opts.agileMemo.due(cue.cause(*res, opts.Reconcile, opts.agileMemo),
		time.Duration(cfg.EffectiveSprintIntervalSec())*time.Second,
		time.Duration(cfg.EffectiveSyncIntervalSec())*time.Second) {
		importAgile(ctx, c, cfg, db, opts)
	}
	// The pass that just refreshed the mirror is the one place the config↔
	// mirror rename signature (GDK-973) is observable in passing.
	warnProjectScopeMismatch(ctx, cfg, db, opts)
	return nil
}

// jiraPreflight is what runJiraPass's preflight decided: whether this pass
// runs in discovery mode, the locale and scope stamps the closing RecordSync
// must persist so the next pass can diff against them, and whether the full
// pass a locale change forced is still running.
type jiraPreflight struct {
	discoveryMode bool
	syncedLocale  string
	localeRebuild bool
	scope         string
	// backfill is the added projects of a widened scope (GDK-2051): the pass
	// stays incremental and reads only these in full history.
	backfill []string
}

// fullPassReasons is the preflight that can flip an incremental pass to a
// full one before any page is fetched, and collects the stamps that decision
// compared against. Three reasons exist, each forcing exactly one full pass:
// the built-in id-namespace purge (GDK-241 — the deleted rows sit behind the
// watermark), a scope change (GDK-1400 — one watermark per source means an
// incremental pass cannot see what a newly added project already had), and a
// locale change (GDK-597 — display names are cached in the mirror). A
// purge-origin failure is returned already recorded, like the inline code
// did.
func fullPassReasons(ctx context.Context, cfg *config.Config, db *store.DB, opts Options, state store.SyncState, res *Result) (jiraPreflight, error) {
	var pre jiraPreflight
	// Discovery mode: no configured custom fields yet — first full sync pulls
	// *all so raw carries every custom value for auto-configuration.
	pre.discoveryMode = len(cfg.Fields) == 0 && len(cfg.FieldMap) == 0

	// Upgrade path for GDK-241: built-in mirrors written before the id
	// namespace existed hold `jira:N` rows whose keys the pass is about to
	// re-insert as `standalone-jira:N` — same (source_id, key), different id,
	// which the UNIQUE(source_id, key) index rejects. The mirror is a
	// disposable cache: drop the legacy rows and let this pass re-mirror them
	// under the new namespace. No tombstones — the keys come right back.
	//
	// The purge deletes; an incremental pass then asks only for what changed
	// since the watermark, so every purged issue older than it would simply
	// be gone (GDK-1609). Deleting rows forces a full pass, exactly as a
	// locale change and a scope change below do.
	if cfg.HasBuiltInOrigin() {
		if n, err := db.PurgeIssueIDsOutsideNamespace(ctx, SourceID, itemNS(cfg)); err != nil {
			return pre, record(ctx, cfg, db, SourceID, err)
		} else if n > 0 {
			res.Full = true
			opts.logf("purged %d pre-namespace built-in rows: one full pass — the watermark hides what was just deleted (GDK-241, GDK-1609)", n)
		}
	}

	// Scope change (GDK-1400): the incremental floor is one watermark per
	// source_id, not per project. Adding a project to the scope therefore
	// leaves every issue that project already had behind a cursor that has
	// long passed them — invisible to every future incremental pass. The
	// store-side signature is the owner rather than `config set projects`
	// because it catches every path that widens scope: the command, a
	// hand-edited config.json, a workspace copied from another machine, a
	// team config pushed in. An unrecorded signature (a pre-v44 mirror)
	// forces nothing — this pass records it, and the two-way reconcile
	// covers that mirror in the meantime.
	pre.scope = scopeSignature(cfg.Projects)
	if added, ok := widenedProjects(state.ScopeHash, pre.scope, cfg.Projects); ok && !res.Full {
		// Only the added projects lack history behind the watermark; the
		// projects already in scope are covered by it (GDK-2051). The pass
		// stays incremental and back-fills just these, after it.
		pre.backfill = added
		opts.logf("scope widened: + %s — backfilling only the added project(s) (GDK-2051)", strings.Join(added, ", "))
	} else if !res.Full && state.ScopeHash != "" && state.ScopeHash != pre.scope {
		res.Full = true
		opts.logf("scope changed %s → %s: one full pass — an incremental one cannot see what the new scope already had (GDK-1400)",
			state.ScopeHash, pre.scope)
	}

	// Locale rebuild (GDK-597): the mirror caches origin display names and
	// this pass is watermark-incremental — a locale change with no origin
	// mutation would leave untouched rows in the old language (a mixed
	// mirror). The mirror is a disposable cache; the origin is the record,
	// so the fix is a full refetch, never a name rewrite on this side.
	// Built-in only: a connected workspace's language is the Atlassian
	// account's, not this setting. A NULL marker (pre-v35 mirror) reads as
	// "" — same effective value as "en", so upgrading does not rebuild.
	if cfg.HasBuiltInOrigin() {
		pre.syncedLocale = cfg.EffectiveLocale()
		stored := state.Locale
		if stored == "" {
			stored = "en"
		}
		if !res.Full && stored != pre.syncedLocale {
			res.Full = true
			pre.backfill = nil // the full pass covers the added projects too
			pre.localeRebuild = true
			opts.logf("locale changed %s → %s: rebuilding the mirror — display names follow the workspace language (GDK-597)",
				stored, pre.syncedLocale)
		}
	}
	return pre, nil
}

// ProjectScopeMismatch is the single owner of the project-key rename/typo
// signature (GDK-973): a configured key the Jira mirror holds no issues
// under, together with a Jira-mirrored key outside the config. Either side
// alone is not a defect — a freshly created configured project is
// legitimately empty, and an unconfigured mirrored key is just out of scope —
// so both lists are populated or both are nil. counts comes from
// store.ProjectIssueCounts(db, SourceID); the post-sync warning and doctor
// both read this one verdict.
func ProjectScopeMismatch(cfg *config.Config, counts map[string]int) (configuredEmpty, mirroredExtra []string) {
	configuredEmpty, mirroredExtra = ProjectScopeDiff(cfg, counts)
	if len(configuredEmpty) == 0 || len(mirroredExtra) == 0 {
		return nil, nil
	}
	return configuredEmpty, mirroredExtra
}

// ProjectScopeDiff is the raw config↔mirror set difference behind
// ProjectScopeMismatch, and the single owner `gadak status` / `gadak config`
// warnings read too (GDK-809 surfaced the sides independently; GDK-973 folded
// their computation here so the surfaces can never disagree). Either side may
// be non-empty on its own — only the combined signature is a rename verdict.
func ProjectScopeDiff(cfg *config.Config, counts map[string]int) (configuredEmpty, mirroredExtra []string) {
	if cfg == nil || len(cfg.Projects) == 0 {
		return nil, nil
	}
	for _, p := range cfg.Projects {
		if counts[p] == 0 {
			configuredEmpty = append(configuredEmpty, p)
		}
	}
	for k := range counts {
		if !cfg.ProjectMirrored(k) {
			mirroredExtra = append(mirroredExtra, k)
		}
	}
	sort.Strings(mirroredExtra)
	return configuredEmpty, mirroredExtra
}

// warnProjectScopeMismatch logs the GDK-973 signature after a successful Jira
// pass: Jira keeps answering a renamed project's old key, so reads work while
// writes are refused against a config that no longer names the real key. One
// line per run, diagnosis + fix. Best-effort: a count read failure stays
// silent rather than failing the pass that just succeeded.
func warnProjectScopeMismatch(ctx context.Context, cfg *config.Config, db *store.DB, opts Options) {
	counts, err := db.ProjectIssueCounts(ctx, SourceID)
	if err != nil {
		return
	}
	empty, extra := ProjectScopeMismatch(cfg, counts)
	if len(extra) == 0 {
		return
	}
	held := make([]string, 0, len(extra))
	for _, k := range extra {
		held = append(held, fmt.Sprintf("%s (%s issues)", k, FormatCount(counts[k])))
	}
	opts.logf("warning: the projects config lists %s but the mirror holds no %s issues; the mirror holds %s, which the config does not list — a renamed Jira project key? fix with: gadak config set projects '[\"%s\", ...]'",
		strings.Join(empty, ", "), strings.Join(empty, ", "), strings.Join(held, ", "), extra[0])
}

// runDiscovery configures custom fields from the site catalog + mirror raw
// after a discovery-mode full sync. Network failures log a warning and leave
// the sync successful; Save failures propagate.
func runDiscovery(ctx context.Context, c *jira.Client, cfg *config.Config, db *store.DB, opts Options) error {
	catalog, err := c.Fields(ctx)
	if err != nil {
		opts.logf("fields: discovery skipped: %v", err)
		return nil
	}
	fill, err := scanMirrorFill(ctx, db)
	if err != nil {
		opts.logf("fields: discovery skipped: %v", err)
		return nil
	}
	// cfg was read before the sync, which takes hours on a large site: only the
	// specs are this pass's to write, over the ones a person has set meanwhile.
	// The rest of the pass keeps the cfg it began with.
	var specs []config.FieldSpec
	stored := *cfg
	if err := stored.Update(func(c *config.Config) error {
		specs = jirafields.Discover(catalog, fill, c.Fields)
		c.Fields = specs
		return nil
	}); err != nil {
		return fmt.Errorf("fields: save discovered specs: %w", err)
	}
	cfg.Fields = specs
	n, err := reingestFromConfig(ctx, db, cfg)
	if err != nil {
		opts.logf("fields: discovery skipped: %v", err)
		return nil
	}
	if err := refreshFieldUsage(ctx, db, cfg); err != nil {
		opts.logf("fields: usage refresh skipped: %v", err)
	}
	if len(specs) == 0 {
		opts.logf("fields: no custom fields in use")
		return nil
	}
	opts.logf("fields: discovered %s custom fields in use — labels, filters, and editors configured", FormatCount(len(specs)))
	opts.logf("fields: backfilled %s issues from the mirror (version/synced_at bumped, no re-download)", FormatCount(n))
	return nil
}

// scanMirrorFill counts filled field ids across the mirror's stored raw JSON.
func scanMirrorFill(ctx context.Context, db *store.DB) (map[string]int, error) {
	fill := map[string]int{}
	err := db.ScanFieldFill(ctx, func(_ string, fieldVals map[string]json.RawMessage) error {
		for id, raw := range fieldVals {
			if fields.IsFilled(raw) {
				fill[id]++
			}
		}
		return nil
	})
	return fill, err
}

// reingestFromConfig rewrites issues.custom and FTS body from raw using specs.
func reingestFromConfig(ctx context.Context, db *store.DB, cfg *config.Config) (int, error) {
	specs := cfg.FieldSpecs()
	bodyIDs := fields.BodyFieldIDs(cfg.BodyFields, specs)
	return db.ReingestCustom(ctx, fields.SpecIDsFrom(specs), bodyIDs)
}

// refreshFieldUsage recomputes the field_usage table from issues.custom.
func refreshFieldUsage(ctx context.Context, db *store.DB, cfg *config.Config) error {
	specs := cfg.FieldSpecs()
	if len(specs) == 0 {
		return db.ReplaceFieldUsage(ctx, nil)
	}
	aliases := make([]string, 0, len(specs))
	for _, s := range specs {
		if s.Alias != "" {
			aliases = append(aliases, s.Alias)
		}
	}
	rows, err := db.ComputeFieldUsage(ctx, aliases)
	if err != nil {
		return err
	}
	return db.ReplaceFieldUsage(ctx, rows)
}

// approxCount asks Jira for a progress denominator. Any failure or timeout is
// reported as ok=false; the caller continues without a denominator.
func approxCount(ctx context.Context, c *jira.Client, jql string) (int, bool) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	n, err := c.Count(cctx, jql)
	if err != nil {
		return 0, false
	}
	return n, true
}

// countTolerance is the band inside which the origin's count and the
// mirror's are treated as agreeing (GDK-1490).
//
// The number the probe compares against is an estimate on Jira Cloud, not a
// tally: the endpoint is POST /rest/api/3/search/approximate-count
// (internal/jira/client.go:327) and Atlassian documents it as an
// *approximate* count of the issues matching a JQL — it is answered from the
// search index, which is what makes it one cheap request instead of a scan.
// On a large site whose estimate sits a few issues off the truth, an exact
// comparison never agrees with a level mirror, so every incremental tick
// escalated to a reconcile: a full key scan, per tick, on exactly the sites
// where the key scan costs the most.
//
// The band is one percent of the origin's own number, and nothing else. It is
// deliberately relative with no absolute floor, because the error being
// absorbed is relative: a site of a few dozen issues gets an exact answer in
// practice and keeps an exact comparison (band 0), while a site of twenty
// thousand — where a full key scan per tick is the real cost — gets two
// hundred. A fixed floor would have been the wrong shape: three issues out of
// four is not approximation, it is the GDK-1400 defect, and the band must
// never swallow it.
//
// Nothing goes permanently unseen either way. Escalating is only ever a
// decision to bring the hourly reconcile forward, so a disagreement inside the
// band is still repaired by the next hourly reconcile — the backstop that
// existed before the probe did.
//
// (Jira Server has no such route and answers the search total, and issuetap
// answers exactly; on those the band costs at most that hour, and only on a
// site big enough for one percent to be a whole issue.)
func countTolerance(upstream int) int {
	if upstream < 0 {
		return 0
	}
	return upstream / 100
}

// mirrorEmpty reports whether the mirror holds no issue of the configured
// scope. A count that cannot be read is "not empty": the caller then takes
// the path that assumes nothing.
func mirrorEmpty(ctx context.Context, db *store.DB, cfg *config.Config) bool {
	n, err := db.CountIssuesInScope(ctx, SourceID, cfg.Projects)
	return err == nil && n == 0
}

// firstFill gathers, during a full pass over a mirror that began empty, the
// evidence that the walk delivered every issue in scope exactly once.
//
// A full pass has always been followed by the reconcile key scan: every key
// in scope read a second time, to delete what the origin no longer has and
// fetch what the walk missed. On a mirror that was empty when the pass began
// there is nothing stale to delete, so the scan can only repair what the
// walk itself got wrong — and the walk pages by offset on Jira Server, where
// an issue deleted behind the cursor pulls the rest one place forward. That
// can leave a ghost and a hole and a count that agrees with the origin's, so
// the count after the walk is not enough.
// The scan is skipped only when all of these hold:
//
//   - the origin's count was read before the walk (the progress denominator,
//     already asked for) and again after it, and the two are equal — nothing
//     entered or left the scope while the walk ran;
//   - no key was delivered twice — nothing shifted backwards either;
//   - the mirror holds exactly that many issues.
//
// Anything else — a count that could not be read, a mirror that held rows, a
// reconcile tick — scans as before. Measured on an 8,000-issue first sync:
// 164 search requests, 80 of them the scan.
type firstFill struct {
	on      bool // the mirror was empty when the pass began
	before  int  // the origin's count, summed over the walk's searches
	countOK bool // every one of those counts was read
	seen    map[string]struct{}
	dup     bool
}

// counted takes one search's count from before its walk.
func (f *firstFill) counted(n int, ok bool) {
	if !f.on {
		return
	}
	f.before += n
	f.countOK = f.countOK && ok
}

// walked takes one delivered page.
func (f *firstFill) walked(issues []jira.Issue) {
	if !f.on || f.dup {
		return
	}
	if f.seen == nil {
		f.seen = map[string]struct{}{}
	}
	for _, iss := range issues {
		if _, again := f.seen[iss.Key]; again {
			f.dup = true
			return
		}
		f.seen[iss.Key] = struct{}{}
	}
}

// level reports the origin's count when the three conditions hold.
func (f *firstFill) level(ctx context.Context, c *jira.Client, db *store.DB, cfg *config.Config) (int, bool) {
	if !f.on || !f.countOK || f.dup {
		return 0, false
	}
	after, ok := approxCount(ctx, c, reconcileJQL(cfg.Projects))
	if !ok || after != f.before {
		return 0, false
	}
	have, err := db.CountIssuesInScope(ctx, SourceID, cfg.Projects)
	return after, err == nil && have == after
}

// reconcileUnlessLevel runs the reconcile key scan and stores its tally —
// except after a first fill that firstFill vouches for, where the tally
// records the count that was verified and nothing fetched or deleted.
func reconcileUnlessLevel(ctx context.Context, c *jira.Client, db *store.DB, cfg *config.Config, opts Options, res *Result, fill *firstFill, refetch *refetchSet, fetch keyedFetch) error {
	var stats store.ReconcileStats
	if n, ok := fill.level(ctx, c, db, cfg); ok && res.Full && !opts.Reconcile {
		opts.logf("reconcile: keys not scanned — the mirror was empty before this pass, the origin counted %s before and after it, and the mirror holds %s", FormatCount(n), FormatCount(n))
		stats.UpstreamKeys = n
	} else {
		var err error
		stats, err = reconcile(ctx, c, db, cfg.Projects, opts, refetch, fetch)
		res.Deleted = stats.GoneDeleted
		if err != nil {
			return err
		}
	}
	// Bookkeeping must never fail the sync that produced it.
	if rerr := db.RecordReconcile(ctx, SourceID, stats); rerr != nil {
		opts.logf("reconcile: tally not stored: %v", rerr)
	}
	return nil
}

// diverged asks whether the origin and the mirror disagree about how many
// issues the configured scope holds. It is the incremental pass's cheap
// standing question (GDK-1400): the counts match on a level mirror, and no
// other symptom of a row hidden behind the watermark is visible from this
// side. A count the origin will not answer is not a divergence — the probe
// stays silent and the hourly reconcile remains the backstop.
//
// The comparison is a band, not an equality (GDK-1490): the origin's number
// is an approximation and an approximation must be read as one. See
// countTolerance.
func diverged(ctx context.Context, c *jira.Client, db *store.DB, cfg *config.Config, opts Options) bool {
	upstream, ok := approxCount(ctx, c, reconcileJQL(cfg.Projects))
	if !ok {
		return false
	}
	have, err := db.CountIssuesInScope(ctx, SourceID, cfg.Projects)
	if err != nil {
		opts.logf("divergence probe: mirror count unavailable: %v", err)
		return false
	}
	gap := upstream - have
	if gap < 0 {
		gap = -gap
	}
	if gap <= countTolerance(upstream) {
		return false
	}
	opts.logf("divergence probe: the origin reports %s issues in scope, the mirror holds %s — reconciling now (GDK-1400)",
		FormatCount(upstream), FormatCount(have))
	return true
}

// Watch runs incremental sync on an interval and reconcile on a longer one. A
// transport failure is logged and retried on the next tick; a rejected
// credential (IsRejectedCredential — atlhttp.ErrAuth or any error implementing
// atlhttp.RejectedCredential) records last_error, logs
// once, and stops retrying that source, because every further request would
// only burn rate budget. Jira is fatal (the loop ends). Confluence is not:
// Jira mirroring keeps going when only the wiki side is rejected. `gadak
// doctor` (sync.<id>.last_error) and sync_health read that last_error.
// `gadak status --json` last_error is the Jira row only. A later one-shot
// Run / RunConfluence with a new token still clears it. After each successful
// Jira cycle, new personal-feed events may
// produce one OS desktop notification (see notifyAfterSync); notification
// failures never stop the loop.
//
// When opts.Reload is set, each cycle re-reads config so a settings edit
// (projects, Confluence, intervals) takes effect without restarting the process.
func Watch(ctx context.Context, cfg *config.Config, db *store.DB, opts Options) error {
	if cfg == nil {
		cfg = &config.Config{}
	}
	if err := refuseIfFrozen(cfg); err != nil {
		return err
	}
	every := time.Duration(cfg.EffectiveSyncIntervalSec()) * time.Second
	if opts.Tick > 0 {
		every = opts.Tick
	}
	reconcileEvery := time.Duration(cfg.EffectiveReconcileIntervalSec()) * time.Second
	scope := syncScope(cfg)

	tick := time.NewTicker(every)
	defer tick.Stop()
	rtick := time.NewTicker(reconcileEvery)
	defer rtick.Stop()

	o := opts
	if o.sprintField == nil {
		o.sprintField = &sprintFieldCache{}
	}
	if o.zone == nil {
		o.zone = &zoneMemo{}
	}
	if o.agileMemo == nil {
		o.agileMemo = &agileMemo{}
	}
	if o.wikiMemo == nil {
		o.wikiMemo = &wikiMemo{}
	}
	defer o.phasef(PhaseIdle)
	dead := map[string]bool{}
	retry := newWatchRetry()
	sources := defaultWatchSources()
	cred := watchCredential(cfg)
	for {
		skip := false
		if opts.Reload != nil {
			next, err := opts.Reload()
			if err != nil {
				opts.logf("sync loop: reload config: %v", err)
			} else if next != nil {
				cfg = next
				if err := refuseIfFrozen(cfg); err != nil {
					// GDK-541: a freeze must skip this tick, not end Watch.
					skip = true
				} else {
					if nextCred := watchCredential(cfg); nextCred != cred {
						// Skip is per-credential: a settings token rotation must
						// retry a previously-rejected source. Same credential
						// keeps the skip so we do not 401 every tick. Sprint
						// field ids are per-site, so a new credential must
						// rediscover.
						dead = map[string]bool{}
						retry.wake()
						cred = nextCred
						o.sprintField.reset()
						o.zone.reset()
						o.agileMemo.reset()
						o.wikiMemo.reset()
					}
					newEvery := time.Duration(cfg.EffectiveSyncIntervalSec()) * time.Second
					if opts.Tick > 0 {
						newEvery = opts.Tick
					}
					newReconcile := time.Duration(cfg.EffectiveReconcileIntervalSec()) * time.Second
					if newEvery != every {
						every = newEvery
						retry.wake()
						tick.Reset(every)
					}
					if newReconcile != reconcileEvery {
						reconcileEvery = newReconcile
						rtick.Reset(reconcileEvery)
					}
					if newScope := syncScope(cfg); newScope != scope {
						opts.logf("sync scope changed: %s -> %s", scope, newScope)
						scope = newScope
					}
				}
			}
		}
		if !skip {
			for _, src := range sources {
				if !src.enabled(cfg) || dead[src.id] {
					continue
				}
				retry.owe(src.id, o.Reconcile)
				if !retry.due(src.id) {
					continue
				}
				o.phasef(src.phase)
				so := o
				so.Reconcile = retry.reconcile(src.id)
				_, runErr := src.run(ctx, cfg, db, so)
				if wait := retry.ran(src.id, runErr, every); wait > 0 && ctx.Err() == nil {
					opts.logf("%s: %d failures in a row — next try in %s", src.id, retry.streak[src.id], wait)
				}
				if runErr == nil && src.notify {
					if nerr := notifyAfterSync(ctx, db, cfg, o.notifier); nerr != nil {
						// Desktop notify is best-effort: never abort the watch loop.
						opts.logf("notify: %v", nerr)
					}
				}
				if err := applyWatchErr(ctx, cfg, db, src, runErr, opts.logf, dead); err != nil {
					return err
				}
			}
			o.Full, o.Reconcile = false, false
		}
		o.phasef(PhaseIdle)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		case <-rtick.C:
			o.Reconcile = true
		}
	}
}

// watchCredential is the identity the Watch skip map is keyed on. Site,
// email, or token changing is a new credential; a previously-rejected
// source must be retried (TestWatchConfluenceResumesAfterCredentialReload).
func watchCredential(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	id := cfg.Site + "\x00" + cfg.Email + "\x00" + cfg.Token
	if cfg.Linear != nil {
		// The Linear key is its own credential: rotating it must clear a
		// previously-dead linear source, same as an Atlassian token swap.
		id += "\x00" + cfg.Linear.APIKey
	}
	return id
}

// syncScope is the part of the config that decides what gets mirrored. Watch
// logs a line when it changes so a settings edit is visible in the log the
// user is looking at. The string carries counts only — never project or space keys.
func syncScope(cfg *config.Config) string {
	if cfg == nil {
		cfg = &config.Config{}
	}
	var proj string
	if len(cfg.Projects) == 0 {
		proj = "all projects"
	} else {
		proj = fmt.Sprintf("%d projects", len(cfg.Projects))
	}
	if cfg.Linear != nil {
		// Empty TeamIDs is every team the key can see (see runLinearPass).
		if n := len(cfg.Linear.TeamIDs); n == 0 {
			proj += ", linear on (all teams)"
		} else {
			proj += fmt.Sprintf(", linear on (%d teams)", n)
		}
	}
	if cfg.Confluence == nil {
		return proj + ", confluence off"
	}
	switch n := len(cfg.Confluence.Spaces); {
	case n == 0:
		// Empty is not "nothing selected": it is every team space (personal excluded)
		// (see RunConfluence). Saying "0 spaces" would read as the opposite.
		return proj + ", confluence on (all global spaces)"
	case n == 1:
		return proj + ", confluence on (1 space)"
	default:
		return fmt.Sprintf("%s, confluence on (%d spaces)", proj, n)
	}
}

// errRefuseEmpty is the one author of the reconcile refusal. Every connector's
// reconcile calls it; none hand-writes the sentence, and it carries no function
// name — the caller's context, not the string, says which pass refused.
func errRefuseEmpty(gone int) error {
	return fmt.Errorf("upstream reported no issues in scope while the mirror holds %d; refusing to empty it", gone)
}

// reconcile proves absence, which a search over an `updated >=` window cannot.
// It is a separate pass because its cost scales with total issue count.
// Empty projects means the whole visible site is in scope: every mirrored key
// not returned upstream is a candidate for deletion.
//
// It is a two-way divergence probe (GDK-1400). The key scan already knows
// every key the origin holds in scope, so both directions are free of extra
// wire cost: mirror rows the origin no longer has are deleted, and origin keys
// the mirror never received are fetched. That second direction is what closes
// the class of defect where a row enters the origin carrying an `updated` stamp
// behind the mirror's watermark — a bulk import, a widened scope, a restored
// persist file. No incremental search over `updated >= watermark` can ever see
// such a row, and until this pass had the other direction the only repair was
// an operator running `gadak sync --full`. The watch loop reconciles hourly, so
// a follower now self-heals unattended.
//
// The scan reads each key's `updated` too, so a row both sides hold but not at
// the same stamp is fetched as well (GDK-2149): an origin restored from a
// backup keeps its keys and takes their stamps back, which the same search
// cannot see either. Last come the issues an earlier pass could not read whole
// (refetchSet).
//
// fetch returns how many rows actually landed, which is not always how many
// were asked for — a key the scan can see and the search cannot (a permission
// edge) would otherwise be reported as repaired every hour while the mirror
// stayed short.
func reconcile(ctx context.Context, c *jira.Client, db *store.DB, projects []string, opts Options, refetch *refetchSet, fetch keyedFetch) (store.ReconcileStats, error) {
	var stats store.ReconcileStats
	upstream := map[string]string{} // key → updated
	var upstreamOrder []string
	jql := reconcileJQL(projects)
	if err := c.Search(ctx, jql, []string{"updated"}, false, func(issues []jira.Issue) error {
		for _, iss := range issues {
			if iss.Key == "" {
				continue
			}
			if _, again := upstream[iss.Key]; !again {
				upstreamOrder = append(upstreamOrder, iss.Key)
			}
			upstream[iss.Key] = jira.ISOTime(iss.Fields.Updated)
		}
		return nil
	}); err != nil {
		return stats, err
	}
	stats.UpstreamKeys = len(upstream)

	lites, err := db.IssueLites(ctx)
	if err != nil {
		return stats, err
	}
	allProjects := len(projects) == 0
	inScope := map[string]bool{}
	for _, p := range projects {
		inScope[strings.ToUpper(p)] = true
	}
	gone := []string{}
	for _, l := range lites {
		if _, ok := upstream[l.IssueKey]; !ok && (allProjects || inScope[strings.ToUpper(l.ProjectKey)]) {
			gone = append(gone, l.IssueKey)
		}
	}

	// This connector's rows only — a key another connector mirrored is that
	// connector's row, and re-fetching it here would give one key two owners.
	have, err := db.KeyStamps(ctx, SourceID)
	if err != nil {
		return stats, err
	}
	var missing, changed []string
	for _, k := range upstreamOrder {
		at, ok := have[k]
		switch {
		case !ok:
			missing = append(missing, k)
		case upstream[k] != "" && upstream[k] != jira.ISOTime(at):
			changed = append(changed, k)
		}
	}
	if len(missing) > 0 {
		opts.logf("reconcile: %s upstream keys the mirror is missing — fetching", FormatCount(len(missing)))
		if stats.MissingFetched, err = fetch(ctx, "missing", missing); err != nil {
			return stats, err
		}
		if n := len(missing) - stats.MissingFetched; n > 0 {
			opts.logf("reconcile: %s of %s missing keys did not come back — the key scan can see them and the search cannot",
				FormatCount(n), FormatCount(len(missing)))
		}
	}
	if len(changed) > 0 {
		opts.logf("reconcile: %s issues stand at another time than the mirror holds — fetching", FormatCount(len(changed)))
		if stats.ChangedFetched, err = fetch(ctx, "changed", changed); err != nil {
			return stats, err
		}
	}
	again := refetch.among(upstream)
	defer refetch.save(ctx)
	if len(again) > 0 {
		opts.logf("reconcile: reading %s issues again — their links could not be read before", FormatCount(len(again)))
		if _, err := fetch(ctx, "again", again); err != nil {
			return stats, err
		}
	}

	if len(gone) > 0 {
		if len(upstream) == 0 {
			return stats, errRefuseEmpty(len(gone))
		}
		deleted, err := db.DeleteItems(ctx, SourceID, gone)
		if err != nil {
			return stats, err
		}
		stats.GoneDeleted = deleted
	}
	// One line, both directions, always — a quiet "0 missing · 0 gone" is the
	// answer to "is this mirror level with its origin?", and the field
	// diagnosis needed a second machine to get it.
	opts.logf("reconcile: %s upstream keys · %s fetched missing · %s fetched changed · %s deleted gone",
		FormatCount(stats.UpstreamKeys), FormatCount(stats.MissingFetched), FormatCount(stats.ChangedFetched), FormatCount(stats.GoneDeleted))
	return stats, nil
}

// keyedFetch reads named issues through the pass's own page pipeline and
// returns how many landed; why goes into the progress line.
type keyedFetch func(ctx context.Context, why string, keys []string) (int, error)

// changedIssues splits a search page by the stamp the mirror holds.
func changedIssues(ctx context.Context, db *store.DB, issues []jira.Issue) (changed, unchanged []jira.Issue, err error) {
	ids := make([]string, 0, len(issues))
	for _, iss := range issues {
		if iss.ID != "" {
			ids = append(ids, iss.ID)
		}
	}
	have, err := db.IssueStamps(ctx, SourceID, ids)
	if err != nil {
		return nil, nil, err
	}
	for _, iss := range issues {
		if at := jira.ISOTime(iss.Fields.Updated); iss.ID != "" && at != "" && have[iss.ID] == at {
			unchanged = append(unchanged, iss)
		} else {
			changed = append(changed, iss)
		}
	}
	return changed, unchanged, nil
}

// keyBatchSize is how many keys go into one `key in (...)` clause. Jira Cloud
// accepts far more, but JQL travels in a request body that both Cloud and
// issuetap parse in one piece, and a smaller clause means a failed batch
// re-reads less.
const keyBatchSize = 100

// keyInJQL is the Search clause for a keyed fetch: exactly these issues, in no
// particular order. It carries no project filter — the keys are the filter,
// and they were just proven in scope by the reconcile key scan.
func keyInJQL(keys []string) string {
	return fmt.Sprintf("key in (%s)", quoteList(keys))
}

// keyBatches splits keys into keyBatchSize-sized clauses.
func keyBatches(keys []string) [][]string {
	var out [][]string
	for i := 0; i < len(keys); i += keyBatchSize {
		end := i + keyBatchSize
		if end > len(keys) {
			end = len(keys)
		}
		out = append(out, keys[i:end])
	}
	return out
}

// sourceNS is the id-namespace prefix for one connector. Built-in
// (issuetap) numeric ids overlap the numbers a real Atlassian site uses, so
// mirrored rows get a distinct prefix; source_id stays the connector slug
// (ids are opaque, never parsed back).
func sourceNS(cfg *config.Config, sourceID string) string {
	if cfg != nil && cfg.HasBuiltInOrigin() {
		// "standalone-" is stored data, not vocabulary. GDK-1278's rename
		// swallowed it (26aaae84) and every test was renamed alongside, so
		// nothing went red — the mirror is a cache and re-namespaced itself
		// on the next sync. Pinned by TestSourceNSIsStandalone.
		return "standalone-" + sourceID
	}
	return sourceID
}

// itemNS is the id namespace for mirrored issue rows (GDK-241).
func itemNS(cfg *config.Config) string {
	return sourceNS(cfg, SourceID)
}

// pageNS is the id namespace for mirrored wiki rows — pages and their
// comments (GDK-344). issuetap issues page ids from 20000 and page-comment
// ids from 30000. A page's key stays the numeric external id, so a
// pre-namespace row must be purged before the namespaced id is inserted
// (UNIQUE(source_id, key)).
func pageNS(cfg *config.Config) string {
	return sourceNS(cfg, ConfluenceSourceID)
}

// devStatusSkips counts dev-status fetches that failed this pass (GDK-496):
// the panel read is best-effort — a failure skips the issue's dev links, and
// the pass reports one line instead of failing the sync. Reset per pass.
var devStatusSkips atomic.Int64

// remoteLinkSkips is the same count for remote links (GDK-2071).
var remoteLinkSkips atomic.Int64

// builtIssue is one record ready to store. refetch says a best-effort read
// behind it failed for a passing reason, so the row is current by its stamp
// and still not whole (refetch.go).
type builtIssue struct {
	store.IssueRecord
	refetch bool
}

// newIssueBatch is the batch every Jira write of issue rows starts from, the
// paged pass's and the single-issue refresh's alike.
func newIssueBatch(cfg *config.Config, cats map[string]string, prios []string) store.Batch {
	return store.Batch{Categories: cats, Priorities: prios,
		// Server states no hierarchyLevel (GDK-1658).
		EpicsFromChildren: cfg.OriginType() == config.OriginJiraServer}
}

// build maps one Jira issue onto the store's record, fetching the children the
// search response truncated.
func build(ctx context.Context, c *jira.Client, cfg *config.Config, iss jira.Issue, agile agileFields) (builtIssue, error) {
	f := iss.Fields

	comments := f.Comment.Comments
	if f.Comment.Total > len(comments) {
		full, err := c.Comments(ctx, iss.Key)
		if err != nil {
			return builtIssue{}, err
		}
		comments = full
	}

	var histories []jira.History
	if iss.Changelog != nil {
		histories = iss.Changelog.Histories
		if iss.Changelog.Total > len(histories) {
			full, err := c.Changelog(ctx, iss.Key)
			if err != nil {
				return builtIssue{}, err
			}
			histories = full
		}
	}

	body := []string{adf.PlainText(f.Description)}
	for _, id := range fields.BodyFieldIDs(cfg.BodyFields, cfg.FieldSpecs()) {
		if text := adf.PlainText(iss.Extra[id]); text != "" {
			body = append(body, text)
		}
	}

	author := f.Creator
	if author == nil {
		author = f.Reporter
	}
	item := store.Item{
		ID:         itemNS(cfg) + ":" + iss.ID,
		SourceID:   SourceID,
		Kind:       "issue",
		ExternalID: iss.ID,
		Key:        iss.Key,
		Title:      f.Summary,
		BodyText:   strings.TrimSpace(strings.Join(body, "\n\n")),
		URL:        c.BaseURL() + "/browse/" + iss.Key,
		CreatedAt:  jira.ISOTime(f.Created),
		UpdatedAt:  jira.ISOTime(f.Updated),
	}
	if author != nil {
		item.Author, item.AuthorID = author.DisplayName, author.ID()
	}

	projectKey := f.Project.Key
	if projectKey == "" {
		projectKey, _, _ = strings.Cut(iss.Key, "-")
	}
	issue := store.Issue{
		ProjectKey:      projectKey,
		IssueType:       f.IssueType.Name,
		IssueTypeID:     f.IssueType.ID,
		Status:          f.Status.Name,
		StatusID:        f.Status.ID,
		StatusCategory:  statuscat.Category(f.Status.StatusCategory.Key),
		Labels:          f.Labels,
		Components:      names(f.Components),
		FixVersions:     names(f.FixVersions),
		FixVersionIDs:   ids(f.FixVersions),
		AffectsVersions: names(f.Versions),
		EnvironmentText: adf.PlainText(f.Environment),
		Duedate:         f.Duedate,
		DescriptionADF:  f.Description,
		Custom:          custom(cfg.FieldSpecs(), iss.Extra),
		Raw:             iss.Raw,
	}
	if f.Priority != nil {
		issue.Priority = f.Priority.Name
		issue.PriorityID = f.Priority.ID
	}
	if f.Assignee != nil {
		issue.Assignee, issue.AssigneeID, issue.AssigneeEmail = f.Assignee.DisplayName, f.Assignee.ID(), f.Assignee.Email
	}
	if f.Reporter != nil {
		issue.Reporter, issue.ReporterID, issue.ReporterEmail = f.Reporter.DisplayName, f.Reporter.ID(), f.Reporter.Email
	}
	if f.Parent != nil {
		issue.ParentKey = f.Parent.Key
	}
	// hierarchyLevel lives on issuetype; NamedID does not carry it, so read from
	// the raw fields map (source-neutral once stored as HierarchyLevel).
	if raw, ok := iss.Extra["issuetype"]; ok {
		var it struct {
			HierarchyLevel int  `json:"hierarchyLevel"`
			Subtask        bool `json:"subtask"`
		}
		if err := json.Unmarshal(raw, &it); err == nil {
			issue.HierarchyLevel = it.HierarchyLevel
			// Server publishes no hierarchyLevel at all (GDK-1658), so every
			// issue would sit at 0 and epic_key could never be derived. The
			// subtask flag is there on both Jiras and is the only level it
			// states; the epic end is settled after the pass, in SQL, from
			// who is a non-subtask's parent.
			if it.Subtask && issue.HierarchyLevel == 0 {
				issue.HierarchyLevel = -1
			}
		}
	}
	if f.Resolution != nil {
		issue.Resolution = f.Resolution.Name
		issue.ResolutionID = f.Resolution.ID
	}
	if f.Security != nil {
		issue.SecurityLevelID = f.Security.ID
		issue.SecurityLevel = f.Security.Name
	}
	applySprint(&issue, iss.Extra, agile)

	rec := builtIssue{IssueRecord: store.IssueRecord{Item: item, Issue: issue}}
	if shouldFetchDevLinks(cfg, c) {
		var err error
		if rec.DevLinks, err = devLinksFor(ctx, c, iss.ID); err != nil {
			devStatusSkips.Add(1)
			rec.refetch = passing(err)
		}
	} else {
		// Cloud opt-out: a successful "we are not collecting these" drains.
		rec.DevLinks = &store.DevLinksUpdate{}
	}
	var err error
	if rec.RemoteLinks, err = remoteLinksFor(ctx, cfg, c, iss.Key); err != nil {
		remoteLinkSkips.Add(1)
		rec.refetch = rec.refetch || passing(err)
	}
	for _, cm := range comments {
		sc := store.Comment{
			ID:         itemNS(cfg) + ":" + cm.ID,
			ExternalID: cm.ID,
			Author:     cm.Author.DisplayName,
			AuthorID:   cm.Author.ID(),
			BodyADF:    cm.Body,
			BodyText:   adf.PlainText(cm.Body),
			CreatedAt:  jira.ISOTime(cm.Created),
			UpdatedAt:  jira.ISOTime(cm.Updated),
			JsdPublic:  cm.JsdPublic,
		}
		if cm.Visibility != nil {
			sc.VisibilityType = cm.Visibility.Type
			sc.VisibilityValue = cm.Visibility.Value
		}
		rec.Comments = append(rec.Comments, sc)
	}
	for _, at := range f.Attachment {
		rec.Attachments = append(rec.Attachments, store.Attachment{
			ID:         itemNS(cfg) + ":" + at.ID,
			ExternalID: at.ID,
			Filename:   at.Filename,
			MimeType:   at.MimeType,
			Size:       at.Size,
			Author:     at.Author.DisplayName,
			AuthorID:   at.Author.ID(),
			CreatedAt:  jira.ISOTime(at.Created),
			// Only where the origin has no /attachment/content route:
			// on Cloud and the built-in tracker the proxy builds that
			// path from the id, and storing a second address for the
			// same bytes would be two things to keep true (GDK-1639).
			URL: serverContentURL(cfg, at),
		})
	}
	for _, h := range histories {
		for i, it := range h.Items {
			field := changelogField(it, agile)
			rec.Changelog = append(rec.Changelog, store.ChangeEntry{
				ID:        fmt.Sprintf("%s:%s:%d", itemNS(cfg), h.ID, i),
				At:        jira.ISOTime(h.Created),
				Author:    h.Author.DisplayName,
				AuthorID:  h.Author.ID(),
				Field:     field,
				FromValue: it.FromString,
				FromID:    it.From,
				ToValue:   it.ToString,
				ToID:      it.To,
			})
		}
	}
	for _, l := range f.IssueLinks {
		switch {
		case l.OutwardIssue != nil:
			rec.Links = append(rec.Links, store.Link{Type: l.Type.Name, Direction: "outward", TargetKey: l.OutwardIssue.Key})
		case l.InwardIssue != nil:
			rec.Links = append(rec.Links, store.Link{Type: l.Type.Name, Direction: "inward", TargetKey: l.InwardIssue.Key})
		}
	}
	rec.Users = usersForRecord(f, comments, histories)
	return rec, nil
}

// usersForRecord collects every user payload the record's mapping already
// reads — creator, reporter, assignee, comment, attachment and changelog
// authors — into the account catalog feed (GDK-590). Dev-panel actors are
// deliberately not here: that payload carries no accountType, and an account
// that has only ever linked a PR is indistinguishable from a human until it
// acts somewhere richer; the catalog learns it then. Duplicate account ids
// keep the richest sighting (non-empty wins), mirroring cacheUserCatalog's
// merge across batches.
func usersForRecord(f jira.Fields, comments []jira.Comment, histories []jira.History) []store.UserAccount {
	var out []store.UserAccount
	seen := map[string]int{}
	add := func(u *jira.User) {
		if u == nil || u.ID() == "" {
			return
		}
		if i, ok := seen[u.ID()]; ok {
			cur := &out[i]
			if cur.Name == "" {
				cur.Name = u.DisplayName
			}
			if cur.Email == "" {
				cur.Email = u.Email
			}
			if cur.AccountType == "" {
				cur.AccountType = u.AccountType
			}
			return
		}
		seen[u.ID()] = len(out)
		out = append(out, store.UserAccount{
			AccountID:   u.ID(),
			Name:        u.DisplayName,
			Email:       u.Email,
			AccountType: u.AccountType,
		})
	}
	add(f.Creator)
	add(f.Reporter)
	add(f.Assignee)
	for i := range comments {
		u := comments[i].Author
		add(&u)
	}
	for i := range f.Attachment {
		u := f.Attachment[i].Author
		add(&u)
	}
	for i := range histories {
		u := histories[i].Author
		add(&u)
	}
	return out
}

// custom lands the configured aliases in issues.custom. Specs coalesce the
// first filled id; body-role values are included so the web can render them.
// Ids are configuration, never code (contracts/sync.md, "Field mapping").
func custom(specs []config.FieldSpec, extra map[string]json.RawMessage) map[string]any {
	return fields.CoalesceSpecs(specs, extra)
}

// fieldList is the Search fields= argument. Discovery-mode full sync uses
// *all so every custom value lands in raw; otherwise base fields plus every
// id from FieldSpecs and BodyFields (base first, de-duplicated).
func fieldList(cfg *config.Config, full bool) []string {
	if cfg != nil && full && len(cfg.Fields) == 0 && len(cfg.FieldMap) == 0 {
		return []string{"*all"}
	}
	seen := map[string]bool{}
	out := []string{}
	for _, f := range baseFields {
		if !seen[f] {
			seen[f], out = true, append(out, f)
		}
	}
	if cfg == nil {
		return out
	}
	for _, s := range cfg.FieldSpecs() {
		for _, id := range s.IDs {
			if id != "" && !seen[id] {
				seen[id], out = true, append(out, id)
			}
		}
	}
	for _, id := range cfg.BodyFields {
		if id != "" && !seen[id] {
			seen[id], out = true, append(out, id)
		}
	}
	return out
}

// changelogFieldNames maps localized (and English) changelog display names to
// Jira fieldIds. I searched for an existing axis (priority_rank, FieldIDSlug,
// Derive field switch) and found none that translates a missing fieldId.
var changelogFieldNames = map[string]string{
	"status":           "status",
	"assignee":         "assignee",
	"reporter":         "reporter",
	"priority":         "priority",
	"summary":          "summary",
	"description":      "description",
	"issuetype":        "issuetype",
	"issue type":       "issuetype",
	"resolution":       "resolution",
	"labels":           "labels",
	"components":       "components",
	"fix version":      "fixVersions",
	"fix versions":     "fixVersions",
	"affects version":  "versions",
	"affects versions": "versions",
	"due date":         "duedate",
	"sprint":           "sprint",
	"스프린트":             "sprint",
	"スプリント":            "sprint",
	"flagged":          "flagged",
	"environment":      "environment",
	"상태":               "status",
	"담당자":              "assignee",
	"보고자":              "reporter",
	"우선순위":             "priority",
	"우선 순위":            "priority",
	"요약":               "summary",
	"설명":               "description",
	"이슈 유형":            "issuetype",
	"이슈 타입":            "issuetype",
	"해결":               "resolution",
	"해결책":              "resolution",
	"레이블":              "labels",
	"구성 요소":            "components",
	"수정 버전":            "fixVersions",
	"ステータス":            "status",
	"担当者":              "assignee",
}

// changelogField is the locale-stable changelog field key Derive and the feed
// switch on. fieldId wins; without it a stable name map is used; last resort
// is lowercase (English system fields).
//
// Sprint is the one field whose id is not stable across sites: it is a custom
// field, so the same history reached the mirror as `customfield_10020` here
// and some other number there, and `where field = 'sprint'` answered nothing
// anywhere (GDK-1694 — measured: 23,076 rows on one site, unreachable). The
// site's own id is already discovered for the issue field (agileFields), so
// it is normalised to the stable name here too. This is the mirror image of
// the display-name hazard: for sprint there is no stable id, only a stable
// name, and gadak owns it. Flagged (GDK-1449) is the second field of exactly
// that shape and rides the same discovery.
func changelogField(it jira.HistoryItem, agile agileFields) string {
	if agile.sprint != "" && it.FieldID == agile.sprint {
		return "sprint"
	}
	// Flagged is sprint's mirror image (GDK-1449): per-site custom field id,
	// stable name, and Derive's `flagged` case reads the normalised rows.
	if agile.flagged != "" && it.FieldID == agile.flagged {
		return "flagged"
	}
	if it.FieldID != "" {
		return it.FieldID
	}
	if it.Field == "" {
		return ""
	}
	if id, ok := changelogFieldNames[it.Field]; ok {
		return id
	}
	lower := strings.ToLower(it.Field)
	if id, ok := changelogFieldNames[lower]; ok {
		return id
	}
	return lower
}

func names(list []jira.NamedID) []string {
	out := make([]string, 0, len(list))
	for _, n := range list {
		out = append(out, n.Name)
	}
	return out
}

func ids(list []jira.NamedID) []string {
	out := make([]string, 0, len(list))
	for _, n := range list {
		out = append(out, n.ID)
	}
	return out
}

// syncVersionCatalog refreshes the project version catalog for the sync
// scope. Failure is a warning: the issue pass already committed.
func syncVersionCatalog(ctx context.Context, c *jira.Client, db *store.DB, cfg *config.Config, opts Options) {
	keys, err := catalogProjects(ctx, db, cfg)
	if err != nil {
		opts.logf("versions: catalog skipped: %v", err)
		return
	}
	for _, pk := range keys {
		list, err := c.ProjectVersions(ctx, pk)
		if err != nil {
			opts.logf("versions: catalog for %s skipped: %v", pk, err)
			continue
		}
		rows := make([]store.VersionRow, 0, len(list))
		for _, v := range list {
			rows = append(rows, store.VersionRow{
				ID:          v.ID,
				ProjectKey:  pk,
				Name:        v.Name,
				Released:    v.Released,
				Archived:    v.Archived,
				ReleaseDate: v.ReleaseDate,
			})
		}
		if err := db.ReplaceProjectVersions(ctx, pk, rows); err != nil {
			opts.logf("versions: catalog for %s write skipped: %v", pk, err)
		}
	}
}

// catalogProjects is the version-catalog scope: configured projects when
// set, otherwise distinct project_key values already in the mirror (the
// same grain as fullJQL / reconcileJQL).
func catalogProjects(ctx context.Context, db *store.DB, cfg *config.Config) ([]string, error) {
	if cfg != nil && len(cfg.Projects) > 0 {
		out := make([]string, 0, len(cfg.Projects))
		seen := map[string]bool{}
		for _, pk := range cfg.Projects {
			pk = strings.TrimSpace(pk)
			if pk == "" || seen[pk] {
				continue
			}
			seen[pk] = true
			out = append(out, pk)
		}
		return out, nil
	}
	lites, err := db.IssueLites(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, l := range lites {
		pk := strings.TrimSpace(l.ProjectKey)
		if pk == "" || seen[pk] {
			continue
		}
		seen[pk] = true
		out = append(out, pk)
	}
	sort.Strings(out)
	return out, nil
}

func quoteList(keys []string) string {
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%q", k))
	}
	return strings.Join(parts, ", ")
}

// fullJQL is the Search clause for a full pass. project empty → no project
// filter (the account's full visible set). Never emits `project in ()`.
func fullJQL(project string) string {
	if project == "" {
		return "ORDER BY updated DESC"
	}
	return fmt.Sprintf("project = %q ORDER BY updated DESC", project)
}

// incrementalJQL is the Search clause for an incremental pass. Empty projects
// drops the project filter; never emits `project in ()`.
func incrementalJQL(projects []string, watermark string, loc *time.Location) string {
	floor := jqlTime(watermark, loc)
	if len(projects) == 0 {
		return fmt.Sprintf("updated >= %q ORDER BY updated ASC", floor)
	}
	return fmt.Sprintf("project in (%s) AND updated >= %q ORDER BY updated ASC",
		quoteList(projects), floor)
}

// widenedProjects reports whether the scope moved from the stored signature
// to the configured one by only adding explicit projects, and which ones. Any
// other move — narrowed, replaced, "*" on either side — is not a widen.
func widenedProjects(stored, current string, projects []string) ([]string, bool) {
	if stored == "*" || current == "*" || stored == "" || stored == current {
		return nil, false
	}
	old := map[string]bool{}
	for _, p := range strings.Split(stored, ",") {
		old[p] = true
	}
	now := map[string]bool{}
	for _, p := range strings.Split(current, ",") {
		now[p] = true
	}
	for p := range old {
		if !now[p] {
			return nil, false
		}
	}
	var added []string
	seen := map[string]bool{}
	for _, p := range projects {
		p = strings.TrimSpace(p)
		if p != "" && !old[p] && !seen[p] {
			seen[p] = true
			added = append(added, p)
		}
	}
	return added, len(added) > 0
}

// scopeSignature fingerprints a source's configured scope — Jira project keys,
// Linear team ids — so a later pass can tell whether the scope it is mirroring
// under is the one the stored watermark was earned under (GDK-1400). Order and
// spelling of the configured list must not matter, so the list is normalised
// and sorted; the signature is stored verbatim rather than hashed because a
// human reading sync_state during a divergence hunt is exactly who needs it.
//
// "*" is the unscoped scope (every project the credential can see). It is a
// real value, not the absence of one: an empty string means "never recorded",
// which is a pre-v44 mirror, and those two must not be confused — one is a
// scope that can change, the other is a fact we do not have.
func scopeSignature(scope []string) string {
	out := make([]string, 0, len(scope))
	seen := map[string]bool{}
	for _, v := range scope {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	if len(out) == 0 {
		return "*"
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// reconcileJQL is the Search clause for the reconcile key scan. Empty projects
// drops the project filter; never emits `project in ()`.
func reconcileJQL(projects []string) string {
	if len(projects) == 0 {
		return "ORDER BY created ASC"
	}
	return fmt.Sprintf("project in (%s) ORDER BY created ASC", quoteList(projects))
}

// scopeLabel is the human scope fragment on sync start lines.
// GDK-464: kind=built-in has no account — name the seeded project, never
// "this account". GDK-1793's audit: neither does a paired workspace, whose origin is
// another machine's serve; HasBuiltInOrigin answers the in-process question,
// so paired falls past it and needs its own sentence.
func scopeLabel(cfg *config.Config) string {
	if cfg != nil && cfg.HasBuiltInOrigin() {
		if len(cfg.Projects) > 0 {
			return strings.Join(cfg.Projects, ", ")
		}
		p := strings.TrimSpace(cfg.DefaultProject)
		if p == "" {
			p = origin.DefaultProjectKey
		}
		return p
	}
	if cfg != nil && len(cfg.Projects) == 0 && cfg.OriginType() == config.OriginGadak {
		// Paired (the in-process branch above already returned): the origin
		// is a gadak serve, so there is no account to name. GDK-1793's audit.
		return "every project the paired serve holds"
	}
	if cfg == nil || len(cfg.Projects) == 0 {
		return "every project this account can see"
	}
	return strings.Join(cfg.Projects, ", ")
}

// sinceLabel is the human "changes since …" clock for incremental start lines
// (same floor jqlTime uses, dash-separated for readability).
func sinceLabel(watermark string, loc *time.Location) string {
	return floorTime(watermark, loc).Format("2006-01-02 15:04")
}

// FormatCount renders n with ASCII thousands separators (6543 → "6,543").
// No external locale package — keep the binary dependency-free.
func FormatCount(n int) string {
	if n < 0 {
		return "-" + FormatCount(-n)
	}
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	// Leading group may be shorter than 3; then groups of three.
	rem := len(s) % 3
	if rem == 0 {
		rem = 3
	}
	b.WriteString(s[:rem])
	for i := rem; i < len(s); i += 3 {
		b.WriteByte(',')
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

// jqlTime renders the watermark minus the overlap in JQL's minute-granularity
// form, on the clock of the zone the origin reads it in (zoneMemo). A floor
// written for a zone further east than the profile's lies in the future, and
// everything that changed in between is lost. A nil loc is a zone nobody
// could tell: the offset Jira stamped on `updated` is then the best guess.
func jqlTime(watermark string, loc *time.Location) string {
	return floorTime(watermark, loc).Format(jqlMinute)
}

func floorTime(watermark string, loc *time.Location) time.Time {
	t, ok := stampTime(watermark)
	if !ok {
		// Unreadable cursor: a day back is cheap and re-processing is a no-op.
		t = time.Now().Add(-24 * time.Hour)
	}
	t = t.Add(-overlap)
	if loc == nil {
		return t
	}
	return clockFloor(t, loc)
}

// stampTime reads an origin stamp in the offset it was written in
// (config.ParseTimestamp answers in UTC).
func stampTime(s string) (time.Time, bool) {
	t, err := time.Parse(jira.Layout, s)
	if err != nil {
		t, err = time.Parse(time.RFC3339, s)
	}
	return t, err == nil
}

// shouldFetchDevLinks reports whether this pass should ask the origin for
// development-panel links. Cloud is opt-in (cfg.DevStatus). Built-in and
// paired-to-built-in (embedded / serve-passthrough issuetap) always fetch
// — the panel is local and the flag must not drain it (GDK-536).
func shouldFetchDevLinks(cfg *config.Config, c *jira.Client) bool {
	// The single owner of "does this workspace mirror dev links"
	// (GDK-1496) — the same answer doctor and status report, so an empty
	// dev_links table can be told apart from one that is never filled.
	if cfg.MirrorsDevLinks() {
		return true
	}
	if c != nil && c.HTTP != nil {
		rt := c.HTTP.Transport
		if origin.TransportIsEmbedded(rt) || origin.TransportIsServe(rt) {
			return true
		}
	}
	return false
}

// remoteLinksFor reads one issue's remote links (GDK-1032, GDK-2071).
// origin.SyncFetchesRemoteLinks owns whether this pass asks at all. nil leaves
// existing rows (the DevLinks contract): a paired workspace's rows belong to
// the write path, and a fetch error (returned for the tally) is never a failed
// pass. A connected Jira with the setting off drains, so turning it off does
// not leave stale rows.
func remoteLinksFor(ctx context.Context, cfg *config.Config, c *jira.Client, key string) (*store.RemoteLinksUpdate, error) {
	if !origin.SyncFetchesRemoteLinks(cfg, c) {
		if origin.WritesRemoteLinks(cfg, c) {
			return nil, nil
		}
		return &store.RemoteLinksUpdate{}, nil
	}
	links, err := c.RemoteLinks(ctx, key)
	if err != nil {
		return nil, err
	}
	u := &store.RemoteLinksUpdate{}
	for _, rl := range links {
		u.Links = append(u.Links, reflink.StoreLink(rl))
	}
	return u, nil
}

// devLinksFor reads the origin's development panel for one issue — summary
// first (one cheap call), detail only when it counts something. A fetch
// error comes with a nil update so the rewrite preserves existing rows; a
// successful empty answer (n==0 or no PRs) returns a non-nil update that
// drains.
func devLinksFor(ctx context.Context, c *jira.Client, issueID string) (*store.DevLinksUpdate, error) {
	n, err := c.DevStatusPRCount(ctx, issueID)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return &store.DevLinksUpdate{}, nil
	}
	prs, err := c.DevStatusPRs(ctx, issueID)
	if err != nil {
		return nil, err
	}
	u := DevLinksFromPRs(prs)
	return &u, nil
}

// DevLinksFromPRs maps dev-status pull requests onto a successful origin
// answer. Shared with `gadak dev link`'s post-write refresh so both paths
// store the same shape. A fetch error never produces this value. Author /
// actor / branch ride along when the origin serves them (GDK-589): Cloud's
// panel carries author{name} and source{branch}, issuetap adds the actor it
// stamped at write time; a payload without them stores empty strings.
func DevLinksFromPRs(prs []jira.DevPR) store.DevLinksUpdate {
	out := make([]store.DevLink, 0, len(prs))
	for _, pr := range prs {
		if pr.URL == "" {
			continue
		}
		out = append(out, store.DevLink{
			Kind:       "pullrequest",
			ExternalID: pr.ID,
			URL:        pr.URL,
			Title:      pr.Name,
			Status:     pr.Status.Stored(),
			Author:     pr.Author.Name,
			Actor:      pr.Actor.AccountID,
			ActorName:  pr.Actor.DisplayName,
			Branch:     pr.Source.Branch,
			UpdatedAt:  store.Now(),
		})
	}
	return store.DevLinksUpdate{Links: out}
}

// serverContentURL is the attachment's own content URL on a Jira Server
// origin, and empty everywhere else (GDK-1639). Server does not serve
// /attachment/content/{id}, so the address the origin stated is the only
// one there is; Cloud and the built-in tracker do serve it, and there the
// mirror deliberately holds no URL — store.Attachment.URL is documented as
// "when the source does not share Jira's shape".
func serverContentURL(cfg *config.Config, at jira.Attachment) string {
	if cfg.OriginType() != config.OriginJiraServer {
		return ""
	}
	return at.Content
}
