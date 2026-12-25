package sync

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/linear"
	"github.com/midagedev/gadak/internal/store"
)

func mustRun(t *testing.T, s *fillSite, db *mirror, opts Options) Result {
	t.Helper()
	res, err := Run(context.Background(), s.config("NMB"), db.DB, opts)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func jiraState(t *testing.T, db *mirror) store.SyncState {
	t.Helper()
	st, err := db.SyncState(context.Background(), SourceID)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func childOf(parent string) map[string]any {
	return map[string]any{"parent": map[string]any{"key": parent}}
}

// Jira Server states no hierarchy level, so an epic is known by its children.
// That used to be worked out at the end of a full pass only: editing an epic
// took it away from its children, and a new epic never got any (GDK-2143).
func TestServerEpicsHoldBetweenFullPasses(t *testing.T) {
	site := newFillSite(t, map[string]string{"NMB-1": day(1), "NMB-2": day(2), "NMB-3": day(3), "NMB-4": day(4), "NMB-5": day(5)})
	site.server = true
	site.fields = map[string]map[string]any{"NMB-2": childOf("NMB-1")}
	client := site.client()
	db := newMirror(t)
	epicOf := func(step string, want map[string]string) {
		t.Helper()
		for child, epic := range want {
			got := ""
			if e := lite(t, db, child).EpicKey; e != nil {
				got = *e
			}
			if got != epic {
				t.Errorf("%s: %s belongs to %q, want %q", step, child, got, epic)
			}
		}
	}
	mustRun(t, site, db, Options{Client: client})
	epicOf("full pass", map[string]string{"NMB-2": "NMB-1"})

	site.at["NMB-1"] = day(6)
	mustRun(t, site, db, Options{Client: client})
	epicOf("the epic was edited", map[string]string{"NMB-2": "NMB-1"})

	site.at["NMB-1"] = day(7)
	if err := SyncIssue(context.Background(), site.config("NMB"), db.DB, "NMB-1", Options{Client: client}); err != nil {
		t.Fatal(err)
	}
	epicOf("the epic was re-read alone", map[string]string{"NMB-2": "NMB-1"})

	site.fields["NMB-4"], site.at["NMB-4"] = childOf("NMB-3"), day(8)
	mustRun(t, site, db, Options{Client: client})
	epicOf("an issue got its first child", map[string]string{"NMB-4": "NMB-3"})

	// A subtask makes no epic; it belongs to one once its parent has become one.
	site.fields["NMB-6"], site.at["NMB-6"], site.id["NMB-6"] = childOf("NMB-5"), day(9), 30000
	site.fields["NMB-6"]["issuetype"] = map[string]any{"id": "10003", "name": "Sub-task", "subtask": true}
	mustRun(t, site, db, Options{Client: client})
	epicOf("a subtask alone", map[string]string{"NMB-6": ""})
	site.at["NMB-1"] = day(10) // the next window opens after the subtask
	mustRun(t, site, db, Options{Client: client})
	site.fields["NMB-7"], site.at["NMB-7"], site.id["NMB-7"] = childOf("NMB-5"), day(11), 30001
	mustRun(t, site, db, Options{Client: client})
	epicOf("its parent got a first child", map[string]string{"NMB-7": "NMB-5", "NMB-6": "NMB-5"})
}

// JQL times are read in the profile's zone, whatever offset the stamps carry:
// an account moved west keeps its old stamps, and Server stamps in its own
// zone (GDK-2145, GDK-2146). A window opened hours too late loses what
// changed in between, because the watermark then passes it.
func TestIncrementalWindowOpensInTheProfileZone(t *testing.T) {
	for name, c := range map[string]struct {
		server bool
		zone   string
	}{
		"cloud, account moved west":          {false, "America/Los_Angeles"},
		"server in Seoul, profile in Denver": {true, "America/Denver"},
		"server in Seoul, profile in Tonga":  {true, "Pacific/Tongatapu"},
		"the profile names no zone":          {false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			site := newFillSite(t, map[string]string{"NMB-1": day(1), "NMB-2": day(2)})
			site.server, site.zone = c.server, c.zone
			client := site.client()
			db := newMirror(t)
			mustRun(t, site, db, Options{Client: client})
			site.at["NMB-1"] = "2026-08-02T10:05:00.000+0900"
			mustRun(t, site, db, Options{Client: client})
			site.sameAsMirror(t, db)
		})
	}
}

func TestWatchReadsTheProfileZoneOncePerReconcile(t *testing.T) {
	site := newSite(t, "en")
	site.zone = "America/Los_Angeles"
	client := site.start()
	db := newMirror(t)
	memo := &zoneMemo{} // what Watch carries from tick to tick
	run := func(o Options) {
		t.Helper()
		o.Client, o.zone = client, memo
		if _, err := Run(context.Background(), testConfig(), db.DB, o); err != nil {
			t.Fatal(err)
		}
	}
	run(Options{})
	for range 3 {
		run(Options{})
	}
	if site.zoneHits != 1 {
		t.Errorf("%d profile reads over four ticks, want 1", site.zoneHits)
	}
	run(Options{Reconcile: true})
	if site.zoneHits != 2 {
		t.Errorf("%d profile reads after a reconcile, want 2", site.zoneHits)
	}
}

// When summer time ends one hour comes twice, and a clock time in it has two
// readings. Neither may put a window's floor after the stamp or a cursor's
// bound before it.
func TestClockBoundsHoldForEveryReading(t *testing.T) {
	for _, z := range []struct{ zone, change string }{
		{"America/New_York", "2026-11-01T06:00:00Z"},
		{"America/New_York", "2026-03-08T07:00:00Z"},
		{"Australia/Lord_Howe", "2026-04-04T15:00:00Z"},
		{"Asia/Seoul", "2026-11-01T06:00:00Z"},
	} {
		loc, err := time.LoadLocation(z.zone)
		if err != nil {
			t.Fatal(err)
		}
		change, _ := time.Parse(time.RFC3339, z.change)
		// Every minute the zone's clock shows, and the instants it shows it at.
		shown := map[string][]time.Time{}
		for at := change.Add(-6 * time.Hour); at.Before(change.Add(6 * time.Hour)); at = at.Add(time.Minute) {
			shown[at.In(loc).Format(jqlMinute)] = append(shown[at.In(loc).Format(jqlMinute)], at)
		}
		for at := change.Add(-3 * time.Hour); at.Before(change.Add(3 * time.Hour)); at = at.Add(time.Minute) {
			floor, ceil := clockFloor(at, loc), clockCeil(at, loc)
			for _, r := range shown[floor.Format(jqlMinute)] {
				if r.After(at) || at.Sub(r) > 2*time.Hour {
					t.Errorf("%s: floor of %s can be read as %s", z.zone, at, r)
				}
			}
			for _, r := range shown[ceil.Format(jqlMinute)] {
				if r.Before(at) || r.Sub(at) > 2*time.Hour {
					t.Errorf("%s: bound of %s can be read as %s", z.zone, at, r)
				}
			}
		}
	}
}

// An issue whose remote links could not be read is stored with its current
// stamp, so nothing would ask for it again (GDK-2148). A passing failure is
// remembered, across processes, until a reconcile has read it whole; the
// origin's refusal is not.
func TestUnreadLinksAreReadAgainAtTheNextReconcile(t *testing.T) {
	links := func(db *mirror) (n int) {
		t.Helper()
		if err := db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM remote_links`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, c := range []struct {
		status int
		again  bool
		// written: the read that failed was the one after a write.
		written bool
	}{
		{http.StatusInternalServerError, true, false}, {http.StatusTooManyRequests, true, false},
		{http.StatusInternalServerError, true, true}, {http.StatusNotFound, false, true},
		{http.StatusNotFound, false, false}, {http.StatusForbidden, false, false}, {http.StatusNotImplemented, false, false},
	} {
		t.Run(fmt.Sprintf("%d written=%v", c.status, c.written), func(t *testing.T) {
			site := newFillSite(t, map[string]string{"NMB-1": day(1), "NMB-2": day(2)})
			client := site.client()
			db := newMirror(t)
			cfg := site.config("NMB")
			cfg.RemoteLinks = true
			run := func(o Options) {
				t.Helper()
				o.Client = client
				if _, err := Run(context.Background(), cfg, db.DB, o); err != nil {
					t.Fatal(err)
				}
			}
			run(Options{})
			site.remoteStatus, site.at["NMB-1"] = c.status, day(3)
			if c.written {
				if err := SyncIssue(context.Background(), cfg, db.DB, "NMB-1", Options{Client: client}); err != nil {
					t.Fatal(err)
				}
			}
			run(Options{})
			site.remoteStatus = 0
			run(Options{})
			read := site.remoteHits
			run(Options{Reconcile: true})
			if got := site.remoteHits - read; (got == 1) != c.again {
				t.Errorf("%d issues were read again, want again=%v", got, c.again)
			}
			read = site.remoteHits
			run(Options{Reconcile: true})
			if site.remoteHits != read {
				t.Error("a list that was worked off is worked off again")
			}
			if c.again && links(db) != 2 {
				t.Errorf("%d remote links, want one each for both issues", links(db))
			}
		})
	}
}

// Every issue whose reads failed is on the list, up to a bound.
func TestRefetchListIsBounded(t *testing.T) {
	db := newMirror(t)
	if err := db.UpsertSource(context.Background(), store.Source{ID: SourceID, Kind: KindJira}); err != nil {
		t.Fatal(err)
	}
	r := loadRefetch(context.Background(), db.DB, Options{})
	for i := range refetchMax + 5 {
		r.note(builtIssue{IssueRecord: store.IssueRecord{Item: store.Item{Key: fmt.Sprintf("NMB-%d", i)}}, refetch: true})
	}
	before := jiraState(t, db).Version
	r.save(context.Background())
	if got := len(loadRefetch(context.Background(), db.DB, Options{}).keys); got != refetchMax {
		t.Errorf("%d keys stored, want %d", got, refetchMax)
	}
	if jiraState(t, db).Version != before {
		t.Error("bookkeeping moved the version")
	}
}

// A route that fails for good is not asked for ever (GDK-2245): the count
// survives the process, a good read starts it over, and the last try lets go.
func TestRefetchLetsGo(t *testing.T) {
	db := newMirror(t)
	if err := db.UpsertSource(context.Background(), store.Source{ID: SourceID, Kind: KindJira}); err != nil {
		t.Fatal(err)
	}
	pass := func(failed bool) int {
		r := loadRefetch(context.Background(), db.DB, Options{})
		r.note(builtIssue{IssueRecord: store.IssueRecord{Item: store.Item{Key: "NMB-1"}}, refetch: failed})
		r.save(context.Background())
		return len(loadRefetch(context.Background(), db.DB, Options{}).keys)
	}
	for range refetchTries {
		if pass(true) != 1 {
			t.Fatal("the issue left the list too early")
		}
	}
	if pass(false) != 0 {
		t.Fatal("a whole read left the issue on the list")
	}
	for i := range refetchTries {
		if pass(true) != 1 {
			t.Fatalf("after a whole read the count did not start over: gone after %d", i)
		}
	}
	if pass(true) != 0 {
		t.Errorf("still on the list after %d tries", refetchTries)
	}
}

// An origin restored from a backup takes stamps back, and no `updated >=`
// window can see that. The key scan compares them (GDK-2149).
func TestReconcileReadsIssuesTheOriginRolledBack(t *testing.T) {
	site := newFillSite(t, map[string]string{"NMB-1": day(1), "NMB-2": day(2), "NMB-3": day(9)})
	client := site.client()
	db := newMirror(t)
	mustRun(t, site, db, Options{Client: client})

	site.at["NMB-3"], site.at["NMB-4"] = day(3), day(1)
	site.id["NMB-4"] = 29999
	// The same instant written in another offset is no change.
	site.at["NMB-2"] = "2026-08-02T01:00:30.000+0000"
	site.fields = map[string]map[string]any{"NMB-2": {"summary": "NMB-2 at " + day(2)}}
	mustRun(t, site, db, Options{Client: client, Reconcile: true})
	site.at["NMB-2"] = day(2)
	site.sameAsMirror(t, db)
	if r := jiraState(t, db).Reconcile; r.ChangedFetched != 1 || r.MissingFetched != 1 || r.GoneDeleted != 0 {
		t.Errorf("tally %+v, want 1 changed, 1 missing, 0 gone", r)
	}
	before := jiraState(t, db)
	mustRun(t, site, db, Options{Client: client, Reconcile: true})
	if after := jiraState(t, db); after.Version != before.Version || after.Reconcile.ChangedFetched != 0 {
		t.Errorf("a level reconcile fetched %d and moved the version %d -> %d", after.Reconcile.ChangedFetched, before.Version, after.Version)
	}
}

func TestLinearReconcileReadsIssuesTheOriginRolledBack(t *testing.T) {
	ctx := context.Background()
	site := &honestLinearSite{t: t}
	db := newMirror(t)
	site.put("FIX-1", "1", "2026-08-20T00:00:00.000Z")
	site.put("FIX-2", "2", "2026-09-01T00:00:00.000Z")
	client := site.start()
	if _, err := RunLinear(ctx, linearTestConfig(), db.DB, Options{Full: true, LinearClient: client}); err != nil {
		t.Fatal(err)
	}
	site.nodes[1]["updatedAt"], site.nodes[1]["title"] = "2026-08-21T00:00:00.000Z", "as it was"
	site.updated["FIX-2"] = "2026-08-21T00:00:00.000Z"
	if _, err := RunLinear(ctx, linearTestConfig(), db.DB, Options{Reconcile: true, LinearClient: client}); err != nil {
		t.Fatal(err)
	}
	if got := lite(t, db, "FIX-2").Summary; got != "as it was" {
		t.Errorf("summary = %q, want the origin's", got)
	}
	st, err := db.SyncState(ctx, LinearSourceID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Reconcile.ChangedFetched != 1 || st.Reconcile.MissingFetched != 0 {
		t.Errorf("tally %+v, want 1 changed and 0 missing", st.Reconcile)
	}
}

// One team whose cycles could not be read used to lose them (GDK-2153).
func TestOneFailedCycleListingKeepsThatTeamsCycles(t *testing.T) {
	now := time.Now().UTC()
	const cycleUUID = "00000000-0000-4000-8000-0000000000d1"
	issues := linearIssuesResponse(t, nil)
	cycles := cyclesBody(t, cycleNode(cycleUUID, 21, "Cycle 21", "", linearStamp(now.Add(-time.Hour)), linearStamp(now.Add(time.Hour)), ""))
	broken := `{"errors":[{"message":"cycles are down"}]}`
	teams := teamsBody(t)
	bodies := map[string]*string{"issues": &issues, "teams": &teams, "cycles": &cycles}
	srv := cyclesStub(t, bodies)
	t.Cleanup(srv.Close)
	db := newMirror(t)
	for _, body := range []*string{&cycles, &broken} {
		bodies["cycles"] = body
		if _, err := RunLinear(context.Background(), linearTestConfig(), db.DB, Options{LinearClient: testLinearClient(t, srv)}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := db.SprintRows(context.Background(), LinearSourceID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ExternalID != cycleUUID || rows[0].BoardID != linear.SprintID(cycleTeamUUID) {
		t.Errorf("cycles after the failed listing = %+v, want the one the mirror held", rows)
	}
}

// Server writes sprint dates with an offset SQLite's date functions do not
// read (GDK-2171), and a loop's second look at the same listing is no change.
func TestSprintDatesAreStoredInTheMirrorsForm(t *testing.T) {
	site := newFillSite(t, map[string]string{"NMB-1": day(1)})
	site.server = true
	site.agile = map[string]string{
		"board": agileValues(agileBoard(1, "NMB board", "scrum", "NMB")),
		"board/1/sprint": agileValues(`{"id":7,"name":"Sprint 7","state":"closed","originBoardId":1,
			"startDate":"2026-08-01T09:00:00.000+0900","endDate":"2026-08-14T09:00:00.000+0900",
			"completeDate":"2026-08-14T10:00:00.000+0900","activatedDate":"2026-08-01T09:30:00.000+0900"}`),
	}
	client := site.client()
	db := newMirror(t)
	mustRun(t, site, db, Options{Client: client})
	var unread int
	var start string
	if err := db.QueryRowContext(context.Background(), `
		SELECT (julianday(start_at) IS NULL) + (julianday(end_at) IS NULL) + (julianday(complete_at) IS NULL)
		     + (julianday(activated_at) IS NULL), start_at FROM sprints`).Scan(&unread, &start); err != nil {
		t.Fatal(err)
	}
	if unread != 0 || start != "2026-08-01T00:00:00.000Z" {
		t.Errorf("%d of 4 sprint dates cannot be read, start = %q", unread, start)
	}
	before := jiraState(t, db).Version
	mustRun(t, site, db, Options{Client: client})
	if after := jiraState(t, db).Version; after != before {
		t.Errorf("an idle tick moved the version %d -> %d", before, after)
	}
}

func TestPassingFailures(t *testing.T) {
	if !passing(context.DeadlineExceeded) || !passing(errors.New("connection reset")) {
		t.Error("no answer at all may pass")
	}
	if strings.TrimSpace((&refetchSet{}).promise()) != "" {
		t.Error("an empty list promises nothing")
	}
}
