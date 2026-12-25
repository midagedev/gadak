package sync

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/cloudtest"
	"github.com/midagedev/gadak/internal/store"
)

// Rules of a pass that could each be broken without a red test: what may
// delete a row, what counts as evidence, what a watch loop repeats.

func holds(t *testing.T, db *mirror, key string) bool {
	t.Helper()
	_, ok := mirroredSummaries(t, db)[key]
	return ok
}

func TestOnlyANotFoundRemovesTheIssueBeingReRead(t *testing.T) {
	for _, c := range []struct {
		status int
		kept   bool
	}{{http.StatusInternalServerError, true}, {http.StatusTooManyRequests, true}, {http.StatusForbidden, true}, {http.StatusNotFound, false}} {
		site := newFillSite(t, map[string]string{"NMB-1": day(1), "NMB-2": day(2)})
		client := site.client()
		db := newMirror(t)
		mustRun(t, site, db, Options{Client: client})
		delete(site.at, "NMB-1") // the search index does not see it
		site.issueStatus = c.status
		if err := SyncIssue(context.Background(), site.config("NMB"), db.DB, "NMB-1", Options{Client: client}); err == nil {
			t.Errorf("%d: the re-read reported no error", c.status)
		}
		if holds(t, db, "NMB-1") != c.kept {
			t.Errorf("%d on the direct read: issue kept = %v, want %v", c.status, !c.kept, c.kept)
		}
	}
}

func TestReconcileLeavesOtherProjectsAlone(t *testing.T) {
	site := newFillSite(t, map[string]string{"NMB-1": day(1), "NMB-2": day(2), "OTH-1": day(3)})
	client := site.client()
	db := newMirror(t)
	run := func(o Options, projects ...string) {
		t.Helper()
		o.Client = client
		if _, err := Run(context.Background(), site.config(projects...), db.DB, o); err != nil {
			t.Fatal(err)
		}
	}
	run(Options{}, "NMB", "OTH")
	delete(site.at, "NMB-1")
	run(Options{Reconcile: true}, "NMB")
	if holds(t, db, "NMB-1") || !holds(t, db, "OTH-1") {
		t.Errorf("mirror = %v, want NMB-1 gone and OTH-1 kept", mirroredSummaries(t, db))
	}
}

// Two ways the counts can agree by chance with nothing proven: the origin
// held one more issue when the walk began, and a project whose count failed.
func TestFirstFillIsScannedWhenTheCountsAgreeByChance(t *testing.T) {
	t.Run("one more before the walk", func(t *testing.T) {
		site := newSite(t, "en")
		site.countSkew, site.countDrift = 1, -1
		db := newMirror(t)
		if _, err := Run(context.Background(), testConfig(), db.DB, Options{Client: site.start()}); err != nil {
			t.Fatal(err)
		}
		if site.keyOnlyRun == 0 {
			t.Error("the key scan was skipped although the origin's count moved")
		}
	})
	t.Run("one count failed", func(t *testing.T) {
		site := newFillSite(t, map[string]string{"NMB-1": day(1), "NMB-2": day(2)})
		site.uncounted = "OTH"
		db := newMirror(t)
		if _, err := Run(context.Background(), site.config("NMB", "OTH"), db.DB, Options{Client: site.client()}); err != nil {
			t.Fatal(err)
		}
		if site.keyScans == 0 {
			t.Error("the key scan was skipped although one project was never counted")
		}
	})
}

// The last request of a fill asks for what changed since it began, and its
// first hit is an issue the fill itself just stored: that is neither a second
// read nor a sign that the listing moved.
func TestFillDoesNotCountItsOwnRowsTwice(t *testing.T) {
	site := newFillSite(t, map[string]string{"NMB-1": day(1), "OTH-1": day(1), "OTH-2": day(2)})
	db := newMirror(t)
	res, err := Run(context.Background(), site.config("NMB", "OTH"), db.DB, Options{Client: site.client()})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched != 3 || site.keyScans != 0 {
		t.Errorf("%d issues read and %d key scans, want 3 and none", res.Fetched, site.keyScans)
	}
}

func TestReconcileFetchesMissingIssuesWithTheirHistory(t *testing.T) {
	site := newFillSite(t, map[string]string{"NMB-1": day(5)})
	client := site.client()
	db := newMirror(t)
	mustRun(t, site, db, Options{Client: client})
	site.at["NMB-2"], site.id["NMB-2"] = day(1), 30000
	site.at["NMB-3"], site.id["NMB-3"] = day(1), 30001
	scans := site.keyScans
	site.onSearch = func(int) {
		if site.keyScans > scans {
			delete(site.at, "NMB-3") // the scan listed it, the search has not got it
		}
	}
	var log strings.Builder
	mustRun(t, site, db, Options{Client: client, Reconcile: true, Log: func(l string) { log.WriteString(l + "\n") }})
	if !holds(t, db, "NMB-2") {
		t.Fatal("premise: the missing issue was not fetched")
	}
	if !strings.Contains(log.String(), "1 of 2 missing keys did not come back") || jiraState(t, db).Reconcile.MissingFetched != 1 {
		t.Errorf("the key that did not come back is not reported:\n%s", log.String())
	}
	// The site records a listing only when it asks for the changelog.
	if !slices.ContainsFunc(site.jqls, func(q string) bool { return strings.Contains(q, "key in") }) {
		t.Errorf("no keyed search asked for the changelog: %q", site.jqls)
	}
}

// The site's status list can lack a project's own status. The issue names its
// category, and without it leaving that status is no reopen.
func TestStatusOutsideTheCatalogStillCountsAReopen(t *testing.T) {
	site := newFillSite(t, map[string]string{"NMB-1": day(3)})
	site.fields = map[string]map[string]any{"NMB-1": {"status": map[string]any{
		"id": "77", "name": "Shipped", "statusCategory": map[string]any{"key": "done"}}}}
	move := func(id, at, from, to string) any {
		return map[string]any{"id": id, "created": at, "items": []any{
			map[string]any{"field": "status", "fieldId": "status", "from": from, "to": to}}}
	}
	site.histories = map[string][]any{"NMB-1": {move("1", day(1), "77", "1"), move("2", day(2), "1", "77")}}
	db := newMirror(t)
	mustRun(t, site, db, Options{Client: site.client()})
	var category string
	var reopens int
	if err := db.raw(t).QueryRow(`SELECT status_category, reopen_count FROM issues WHERE key = 'NMB-1'`).Scan(&category, &reopens); err != nil {
		t.Fatal(err)
	}
	if category != "done" || reopens != 1 {
		t.Errorf("category %q, %d reopens; want done and 1", category, reopens)
	}
}

// A row a write already brought in is skipped by the next tick, but it was
// seen: the window must not stay open behind it.
func TestSkippedRowsMoveTheWatermark(t *testing.T) {
	site := newFillSite(t, map[string]string{"NMB-1": day(1)})
	client := site.client()
	db := newMirror(t)
	mustRun(t, site, db, Options{Client: client})
	site.at["NMB-1"] = day(9)
	if err := SyncIssue(context.Background(), site.config("NMB"), db.DB, "NMB-1", Options{Client: client}); err != nil {
		t.Fatal(err)
	}
	if res := mustRun(t, site, db, Options{Client: client}); res.Skips != 1 {
		t.Fatalf("premise: %d rows skipped, want 1", res.Skips)
	}
	if got := jiraState(t, db).Watermark; got != day(9) {
		t.Errorf("watermark = %s, want %s", got, day(9))
	}
}

func TestSkippedPagesMoveTheSpaceWatermark(t *testing.T) {
	f := newConfFixture(t)
	f.pages = numberedPages("AAA", 2)
	o := Options{ConfluenceClient: f.start()}
	db := newMirror(t)
	watermark := func() (wm string) {
		t.Helper()
		if err := db.raw(t).QueryRow(`SELECT watermark FROM spaces WHERE key = 'AAA'`).Scan(&wm); err != nil {
			t.Fatal(err)
		}
		return wm
	}
	if _, err := runWiki(t, f, o, db.DB, "AAA"); err != nil {
		t.Fatal(err)
	}
	want := watermark()
	if _, err := db.raw(t).Exec(`UPDATE spaces SET watermark = ? WHERE key = 'AAA'`, f.pages["8001"].When); err != nil {
		t.Fatal(err)
	}
	if got, err := runWiki(t, f, o, db.DB, "AAA"); err != nil || got != "" {
		t.Fatalf("premise: the tick read %q (%v), want every page skipped", got, err)
	}
	if got := watermark(); got != want {
		t.Errorf("watermark = %s, want %s", got, want)
	}
}

// A sub-task's parent is no epic, and on Server only the issue type says so.
func TestServerSubtaskDoesNotMakeAnEpic(t *testing.T) {
	site := newFillSite(t, map[string]string{"NMB-1": day(1), "NMB-2": day(2), "NMB-3": day(3)})
	site.server = true
	site.fields = map[string]map[string]any{"NMB-2": childOf("NMB-1"), "NMB-3": childOf("NMB-2")}
	site.fields["NMB-3"]["issuetype"] = map[string]any{"id": "10003", "name": "Sub-task", "subtask": true}
	db := newMirror(t)
	mustRun(t, site, db, Options{Client: site.client()})
	for _, k := range []string{"NMB-2", "NMB-3"} {
		if e := lite(t, db, k).EpicKey; e == nil || *e != "NMB-1" {
			t.Errorf("%s belongs to %v, want NMB-1", k, e)
		}
	}
}

// A full pass settles the derived columns of the whole table, not only of the
// pages it read: OTH left the scope and is not listed again.
func TestFullPassSettlesDerivedColumns(t *testing.T) {
	site := newFillSite(t, map[string]string{"NMB-1": day(1), "OTH-1": day(1), "OTH-2": day(2)})
	site.server = true
	site.fields = map[string]map[string]any{"OTH-2": childOf("OTH-1")}
	client := site.client()
	db := newMirror(t)
	if _, err := Run(context.Background(), site.config("NMB", "OTH"), db.DB, Options{Client: client}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.raw(t).Exec(`UPDATE issues_raw SET epic_key = 'NMB-9', open_blockers = 3, hierarchy_level = 0`); err != nil {
		t.Fatal(err)
	}
	mustRun(t, site, db, Options{Client: client, Full: true})
	var level, blockers int
	var epic string
	if err := db.raw(t).QueryRow(`SELECT (SELECT hierarchy_level FROM issues_raw WHERE key = 'OTH-1'),
		(SELECT SUM(open_blockers) FROM issues_raw), (SELECT COALESCE(epic_key, '') FROM issues_raw WHERE key = 'OTH-2')`).Scan(&level, &blockers, &epic); err != nil {
		t.Fatal(err)
	}
	if level != 1 || blockers != 0 || epic != "OTH-1" {
		t.Errorf("after a full pass: epic level %d, blockers %d, epic %q; want 1, 0, OTH-1", level, blockers, epic)
	}
}

func TestWatchReadsEverythingOnceAndReconcilesOnItsTimer(t *testing.T) {
	site := newSite(t, "en")
	client := site.start()
	db := newMirror(t)
	cfg := testConfig()
	cfg.SyncIntervalSec, cfg.ReconcileIntervalSec = 1, 1
	var full, done, scans atomic.Int64
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = Watch(ctx, cfg, db.DB, Options{Full: true, Client: client, Tick: testTick, Log: func(line string) {
		switch {
		case strings.HasPrefix(line, "full sync:"):
			full.Add(1)
		case strings.HasPrefix(line, "reconcile: ") && strings.Contains(line, "upstream keys ·"):
			scans.Add(1)
		case strings.HasPrefix(line, "done:"):
			done.Add(1)
		}
		if done.Load() >= 3 && scans.Load() >= 1 {
			cancel()
		}
	}})
	if done.Load() < 3 {
		t.Fatalf("premise: %d passes, want at least 3", done.Load())
	}
	if full.Load() != 1 {
		t.Errorf("%d full listings over %d ticks, want 1", full.Load(), done.Load())
	}
	if scans.Load() == 0 {
		t.Error("the reconcile timer passed and no key scan ran")
	}
}

func TestANewLinearKeyIsANewCredential(t *testing.T) {
	a, b := linearTestConfig(), linearTestConfig()
	b.Linear.APIKey = "another-key"
	if watchCredential(a) == watchCredential(b) {
		t.Error("a refused Linear source would stay off after its key was replaced")
	}
}

func TestLinearTickStaysInItsTeams(t *testing.T) {
	at := map[string]string{"FIX-1": "2026-08-01T10:00:00.000Z"}
	never, served := -1, []string{}
	srv := fillLinear(t, at, &never, &served)
	t.Cleanup(srv.Close)
	db := newMirror(t)
	cfg := linearTestConfig()
	cfg.Linear.TeamIDs = []string{"t1"}
	for range 2 {
		if _, err := RunLinear(context.Background(), cfg, db.DB, Options{LinearClient: testLinearClient(t, srv)}); err != nil {
			t.Fatal(err)
		}
		at["FIX-1"], at["OTH-1"] = "2026-08-02T10:00:00.000Z", "2026-08-02T10:00:00.000Z"
	}
	if holds(t, db, "OTH-1") {
		t.Error("an ordinary tick brought in an issue of a team that is not configured")
	}
}

// The first team changes while the last listing of the second runs, which
// itself finds something newer.
func TestLinearFullPassKeepsAChangeMadeWhileALaterTeamWasRead(t *testing.T) {
	at := map[string]string{"FIX-1": "2026-08-01T10:00:00.000Z", "OTH-1": "2026-08-01T10:00:00.000Z"}
	never, served, asked := -1, []string{}, 0
	inner := fillLinear(t, at, &never, &served)
	t.Cleanup(inner.Close)
	srv := httptest.NewServer(cloudtest.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inner.Config.Handler.ServeHTTP(w, r)
		if len(served) > asked {
			asked = len(served)
			if asked == 3 { // both histories and the first team's changes are read
				at["FIX-1"], at["OTH-1"] = "2026-08-10T10:00:00.000Z", "2026-08-20T10:00:00.000Z"
			}
		}
	})))
	t.Cleanup(srv.Close)
	db := newMirror(t)
	cfg := linearTestConfig()
	cfg.Linear.TeamIDs = []string{"t1", "tOTH"}
	for range 2 {
		if _, err := RunLinear(context.Background(), cfg, db.DB, Options{LinearClient: testLinearClient(t, srv)}); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := mirroredSummaries(t, db)["FIX-1"], "FIX-1 at "+at["FIX-1"]; got != want {
		t.Errorf("mirror %q, origin %q", got, want)
	}
}

func TestLinearCutShortRelationsKeepTheFarEnd(t *testing.T) {
	relations := func(more bool, nodes ...map[string]any) map[string]any {
		if nodes == nil {
			nodes = []map[string]any{}
		}
		return map[string]any{"pageInfo": map[string]any{"hasNextPage": more, "endCursor": nil}, "nodes": nodes}
	}
	blocks := map[string]any{"id": "r1", "type": "blocks",
		"issue": map[string]any{"id": "i1", "identifier": "FIX-1"}, "relatedIssue": map[string]any{"id": "i2", "identifier": "FIX-2"}}
	db := newMirror(t)
	run := func(nodes ...map[string]any) {
		t.Helper()
		srv := linearGraphQL(t, map[string]string{"": linearIssuesResponse(t, nodes)})
		defer srv.Close()
		if _, err := RunLinear(context.Background(), linearTestConfig(), db.DB, Options{LinearClient: testLinearClient(t, srv)}); err != nil {
			t.Fatal(err)
		}
	}
	run(linearNode("FIX-1", "1", "unstarted", "Todo", 0, "", map[string]any{"relations": relations(false, blocks), "inverseRelations": relations(false)}),
		linearNode("FIX-2", "2", "unstarted", "Todo", 0, "", map[string]any{"relations": relations(false), "inverseRelations": relations(false, blocks)}))
	run(linearNode("FIX-1", "1", "unstarted", "Todo", 0, "", map[string]any{"updatedAt": "2026-08-19T00:00:00.000Z",
		"relations": relations(true), "inverseRelations": relations(false)}))
	var n int
	if err := db.raw(t).QueryRow(`SELECT COUNT(*) FROM links WHERE direction = 'inward' AND target_key = 'FIX-1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("FIX-2 has %d inward links, want the one a cut-short answer cannot disprove", n)
	}
}

func TestSprintlessBoardIsAskedAgainAfterAnHour(t *testing.T) {
	now := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)
	m := &agileMemo{now: func() time.Time { return now }}
	m.believes(7)
	m.believes(7)
	now = now.Add(59 * time.Minute)
	if !m.sprintless(7) {
		t.Error("asked again before the hour was over")
	}
	now = now.Add(time.Minute)
	if m.sprintless(7) {
		t.Error("the refusal is still believed after an hour")
	}
}

func numberedPages(space string, n int) map[string]*confPage {
	out := map[string]*confPage{}
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("80%02d", i)
		out[id] = &confPage{ID: id, Space: space, Title: id, Version: 1,
			When: fmt.Sprintf("2026-08-%02dT10:00:00.000Z", i), BodyADF: `{"type":"doc","version":1,"content":[]}`}
	}
	return out
}

func runWiki(t *testing.T, f *confFixture, client Options, db *store.DB, spaces ...string) (string, error) {
	t.Helper()
	f.bodyGETs = nil
	_, err := RunConfluence(context.Background(), confCfg(spaces), db, client)
	slices.Sort(f.bodyGETs)
	return strings.Join(f.bodyGETs, " "), err
}

// A page nobody may read holds the mark in front of it, and the space is
// still finished. Asking for a full sync starts from the beginning.
func TestWikiMarkStopsAtARefusedPage(t *testing.T) {
	f := newConfFixture(t)
	f.searchPageSize, f.pages = 2, numberedPages("AAA", 7)
	f.bodyStatus = map[string]int{"8003": http.StatusForbidden}
	o := Options{ConfluenceClient: f.start()}
	db := newMirror(t)
	const all = "8001 8002 8003 8004 8005 8006 8007"

	f.failSearchStart = 6
	if _, err := runWiki(t, f, o, db.DB, "AAA"); err == nil {
		t.Fatal("premise: the first run must be cut off")
	}
	full := o
	full.Full = true
	if got, err := runWiki(t, f, full, db.DB, "AAA"); err == nil || got != "8001 8002 8003 8004 8005 8006" {
		t.Errorf("a full run after the cut read %q (%v), want everything up to its own cut", got, err)
	}
	f.failSearchStart = 0
	if got, err := runWiki(t, f, o, db.DB, "AAA"); err != nil || !strings.HasPrefix(got, "8002 8003 ") || !strings.HasSuffix(got, "8007") {
		t.Errorf("the resumed run read %q (%v), want the pages from the refused one on", got, err)
	}
	if n := countRows(t, db, "pages"); n != 6 {
		t.Errorf("%d pages stored, want all but the refused one", n)
	}
	if got, err := runWiki(t, f, o, db.DB, "AAA"); err != nil || got == all || strings.Contains(got, "8001") {
		t.Errorf("the next tick read %q (%v): the space was not finished", got, err)
	}
}

// Taking a space out of the scope deletes its pages, so its mark goes too.
func TestWikiSpaceAddedBackIsReadFromTheStart(t *testing.T) {
	f := newConfFixture(t)
	f.searchPageSize, f.pages = 2, numberedPages("AAA", 7)
	o := Options{ConfluenceClient: f.start()}
	db := newMirror(t)
	f.failSearchStart = 4
	if _, err := runWiki(t, f, o, db.DB, "AAA"); err == nil {
		t.Fatal("premise: the first run must be cut off")
	}
	f.failSearchStart = 0
	if _, err := runWiki(t, f, o, db.DB, "BBB"); err != nil {
		t.Fatal(err)
	}
	if raw, _ := db.FillResume(context.Background(), ConfluenceSourceID); strings.Contains(raw, "AAA") {
		t.Errorf("the mark of the removed space is still there: %s", raw)
	}
	if _, err := runWiki(t, f, o, db.DB, "AAA", "BBB"); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, db, "pages"); n != 7 {
		t.Errorf("%d pages stored, want 7", n)
	}
}
