package sync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/cloudtest"
	"github.com/midagedev/gadak/internal/confluence"
	"github.com/midagedev/gadak/internal/store"
)

// quietFixture: AAA changed on 2026-08-02, BBB last on 2026-07-15. With the
// loop's clock at 2026-08-03, AAA is active and BBB has been still for more
// than a week.
func quietFixture(t *testing.T) (*confFixture, *confluence.Client, *mirror, *wikiMemo, *time.Time) {
	t.Helper()
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	if err := db.UpsertSource(ctx, store.Source{ID: ConfluenceSourceID, Kind: "confluence", BaseURL: client.BaseURL()}); err != nil {
		t.Fatal(err)
	}
	// A one-shot full pass fills the mirror the way a first sync does.
	if _, err := RunConfluence(ctx, confCfg([]string{"AAA", "BBB"}), db.DB, Options{ConfluenceClient: client, Full: true}); err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
	memo := &wikiMemo{now: func() time.Time { return clock }}
	f.searches = nil
	return f, client, db, memo, &clock
}

func mentions(searches []string, key string) (n int) {
	for _, cql := range searches {
		if strings.Contains(cql, `"`+key+`"`) {
			n++
		}
	}
	return n
}

func TestConfluenceQuietSpaceIsAskedAtItsInterval(t *testing.T) {
	f, client, db, memo, clock := quietFixture(t)
	ctx := context.Background()
	cfg := confCfg([]string{"AAA", "BBB"})
	tick := func() []string {
		t.Helper()
		f.searches = nil
		if _, err := RunConfluence(ctx, cfg, db.DB, Options{ConfluenceClient: client, wikiMemo: memo}); err != nil {
			t.Fatal(err)
		}
		return f.searches
	}

	// The loop's first pass asks everything, the quiet space in a chunk of
	// its own: its old watermark must not become the floor AAA is asked over.
	first := tick()
	if mentions(first, "AAA") != 2 || mentions(first, "BBB") != 2 {
		t.Fatalf("first pass: AAA in %d searches, BBB in %d, want 2 and 2: %v", mentions(first, "AAA"), mentions(first, "BBB"), first)
	}
	for _, cql := range first {
		if strings.Contains(cql, `"AAA"`) && strings.Contains(cql, `"BBB"`) {
			t.Fatalf("active and quiet space share a chunk: %q", cql)
		}
	}

	// The next 59 one-minute ticks leave the quiet space alone.
	for i := 1; i < 60; i++ {
		*clock = clock.Add(time.Minute)
		got := tick()
		if mentions(got, "BBB") != 0 {
			t.Fatalf("tick +%dm asked the quiet space: %v", i, got)
		}
		if len(got) != 2 {
			t.Fatalf("tick +%dm sent %d searches, want 2 (the active chunk: pages + comments): %v", i, len(got), got)
		}
	}

	// A page lands in the quiet space. Nothing sees it until the hour is up.
	f.pages["2002"] = &confPage{
		ID: "2002", Space: "BBB", Title: "Beta wakes", Version: 1,
		When: "2026-08-03T00:30:00.000Z", BodyADF: `{"type":"doc","version":1,"content":[]}`,
	}
	*clock = clock.Add(time.Minute) // +60m
	if got := tick(); mentions(got, "BBB") != 2 {
		t.Fatalf("at the interval the quiet space was in %d searches, want 2: %v", mentions(got, "BBB"), got)
	}
	var n int
	if err := db.DB.QueryRow(`SELECT COUNT(*) FROM pages WHERE space_key = 'BBB'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("BBB pages = %d after its interval ask, want 2 — the new page was not picked up", n)
	}
	// Having changed, it is active: asked on the very next tick.
	*clock = clock.Add(time.Minute)
	if got := tick(); mentions(got, "BBB") == 0 {
		t.Fatalf("a space that just changed is still treated as quiet: %v", got)
	}
}

func TestConfluenceQuietHoldNeedsALoopAndTheSetting(t *testing.T) {
	f, client, db, memo, clock := quietFixture(t)
	ctx := context.Background()
	run := func(opts Options, quietSec int) []string {
		t.Helper()
		cfg := confCfg([]string{"AAA", "BBB"})
		cfg.QuietSpaceIntervalSec = quietSec
		opts.ConfluenceClient = client
		f.searches = nil
		if _, err := RunConfluence(ctx, cfg, db.DB, opts); err != nil {
			t.Fatal(err)
		}
		return f.searches
	}
	// Spend the loop's first ask.
	run(Options{wikiMemo: memo}, 0)
	*clock = clock.Add(time.Minute)

	// A one-shot pass has no loop memory: `gadak sync` asks every space.
	if got := run(Options{}, 0); mentions(got, "BBB") == 0 {
		t.Fatalf("a one-shot pass skipped the quiet space: %v", got)
	}
	// At or under the sync interval the setting is off: every space, every
	// tick, in the chunks it always shared.
	got := run(Options{wikiMemo: memo}, 60)
	if mentions(got, "BBB") != 2 || len(got) != 2 {
		t.Fatalf("quietSpaceIntervalSec=60 (the sync interval): %d searches, BBB in %d, want 2 and 2 — one shared chunk: %v", len(got), mentions(got, "BBB"), got)
	}
	// Back on the default, the same loop holds it again.
	if got := run(Options{wikiMemo: memo}, 0); mentions(got, "BBB") != 0 {
		t.Fatalf("the default interval did not hold the quiet space: %v", got)
	}
}

func TestConfluenceQuietSpaceIsScannedDaily(t *testing.T) {
	f, client, db, memo, clock := quietFixture(t)
	ctx := context.Background()
	cfg := confCfg([]string{"AAA", "BBB"})
	reconcile := func() (scan []string) {
		t.Helper()
		f.searches = nil
		if _, err := RunConfluence(ctx, cfg, db.DB, Options{ConfluenceClient: client, wikiMemo: memo, Reconcile: true}); err != nil {
			t.Fatal(err)
		}
		for _, cql := range f.searches {
			// The scan's listing is the one CQL with no lastModified floor.
			if !strings.Contains(cql, "lastModified") && !strings.Contains(cql, "lastmodified >") && strings.Contains(cql, "type=page") {
				scan = append(scan, cql)
			}
		}
		return scan
	}
	if scan := reconcile(); mentions(scan, "AAA") == 0 || mentions(scan, "BBB") == 0 {
		t.Fatalf("the loop's first reconcile did not scan both spaces: %v", scan)
	}
	// Hourly reconciles for the rest of the day walk the active space only.
	for h := 1; h < 24; h++ {
		*clock = clock.Add(time.Hour)
		scan := reconcile()
		if mentions(scan, "AAA") == 0 {
			t.Fatalf("reconcile +%dh did not scan the active space: %v", h, scan)
		}
		if mentions(scan, "BBB") != 0 {
			t.Fatalf("reconcile +%dh scanned the quiet space: %v", h, scan)
		}
	}
	// A page deleted from the quiet space is pruned by the daily scan.
	delete(f.pages, "2001")
	*clock = clock.Add(time.Hour) // +24h
	if scan := reconcile(); mentions(scan, "BBB") == 0 {
		t.Fatalf("the quiet space was not scanned at 24h: %v", scan)
	}
	var n int
	if err := db.DB.QueryRow(`SELECT COUNT(*) FROM pages WHERE space_key = 'BBB'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("BBB pages = %d after the daily scan, want 0 — the deleted page stayed", n)
	}
}

// A pass that fails before it reaches the quiet spaces has not taken their
// turn. It used to: one failure on an active space put the quiet ones off by
// another hour, and their deletion scan by another day.
func TestConfluenceQuietTurnSurvivesAFailedPass(t *testing.T) {
	f, client, db, memo, clock := quietFixture(t)
	ctx := context.Background()
	cfg := confCfg([]string{"AAA", "BBB"})
	opts := Options{ConfluenceClient: client, wikiMemo: memo, Reconcile: true}

	f.failIfCQLContains = `"AAA"`
	if _, err := RunConfluence(ctx, cfg, db.DB, opts); err == nil {
		t.Fatal("the pass did not fail — the fixture no longer refuses the active space")
	}
	f.failIfCQLContains = ""
	delete(f.pages, "2001")
	*clock = clock.Add(time.Minute)
	f.searches = nil
	if _, err := RunConfluence(ctx, cfg, db.DB, opts); err != nil {
		t.Fatal(err)
	}
	// Two turns were at stake: the change ask, which carries a lastModified
	// floor, and the deletion scan, which does not.
	var asked, scanned int
	for _, cql := range f.searches {
		if !strings.Contains(cql, `"BBB"`) {
			continue
		}
		if strings.Contains(strings.ToLower(cql), "lastmodified >") {
			asked++
		} else {
			scanned++
		}
	}
	if asked == 0 || scanned == 0 {
		t.Fatalf("after a failed pass the quiet space got %d change asks and %d scans, want both: %v", asked, scanned, f.searches)
	}
	var n int
	if err := db.DB.QueryRow(`SELECT COUNT(*) FROM pages WHERE space_key = 'BBB'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("BBB pages = %d, want 0 — the deletion scan's turn was spent by the failed pass", n)
	}
}

// The reviewed failure: the origin is down while the hourly reconcile comes
// due, then comes back with ordinary passes fine and the deletion scan alone
// refused. The wiki must go on syncing.
func TestWatchRecoversWhenOnlyTheReconcileFails(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	cfg := confCfg([]string{"AAA", "BBB"})
	if _, err := RunConfluence(context.Background(), cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	refuse := func(cql string) { f.mu.Lock(); f.failIfCQLContains = cql; f.mu.Unlock() }
	r := newWatchRetry()
	failed, ok := 0, 0
	tick := func(reconcile bool) {
		r.owe("confluence", reconcile)
		if !r.due("confluence") {
			return
		}
		_, err := RunConfluence(context.Background(), cfg, db.DB, Options{ConfluenceClient: client, Reconcile: r.reconcile("confluence")})
		r.ran("confluence", err, time.Minute)
		if err != nil {
			failed++
		} else {
			ok++
		}
	}
	refuse(`"AAA"`)
	tick(false)
	tick(false)
	tick(true)
	if failed != 2 || ok != 0 {
		t.Fatalf("the outage: %d failed, %d ok, want 2 and 0", failed, ok)
	}
	refuse(`) AND type=page order by`)
	failed = 0
	for i := 0; i < 20; i++ {
		tick(false)
	}
	if failed != 1 || ok < 18 {
		t.Fatalf("after the outage: %d failed, %d ok over 20 ticks, want the one reconcile to fail and the rest to sync", failed, ok)
	}
}

// GDK-2259: a real site's search went on listing comments that its API answers
// 404 for. The mirror cannot hold them, so the page differed on every scan.
func TestConfluenceUnreadableCommentIsReadOnceADay(t *testing.T) {
	f, client, db, memo, clock := quietFixture(t)
	cfg := confCfg([]string{"AAA", "BBB"})
	f.pages["1001"].Ghosts = []string{"c-gone"}
	reconcile := func(m *wikiMemo) int {
		t.Helper()
		f.resetCounters()
		if _, err := RunConfluence(context.Background(), cfg, db.DB, Options{ConfluenceClient: client, wikiMemo: m, Reconcile: true}); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, id := range f.bodyFetches() {
			if id == "1001" {
				n++
			}
		}
		return n
	}
	reconcile(memo) // the first pass may read it for its own reasons
	*clock = clock.Add(time.Hour)
	reconcile(memo)
	*clock = clock.Add(time.Hour)
	if n := reconcile(memo); n != 0 {
		t.Errorf("the page was read %d times more for the same listing", n)
	}
	// Any other change in the listing is still seen.
	f.pages["1001"].Comments = append(f.pages["1001"].Comments, confComment{ID: "c-new", Text: "new", When: "2026-08-01T12:00:00.000Z"})
	*clock = clock.Add(time.Hour)
	if n := reconcile(memo); n != 1 {
		t.Errorf("a new comment beside the unreadable one: %d reads, want 1", n)
	}
	*clock = clock.Add(24 * time.Hour)
	if n := reconcile(memo); n != 1 {
		t.Errorf("a day later: %d reads, want 1", n)
	}
	// A page that could not be read is not settled.
	f.pages["1001"].Ghosts = []string{"c-gone", "c-gone-2"}
	f.bodyStatus = map[string]int{"1001": 403}
	*clock = clock.Add(time.Hour)
	reconcile(memo)
	f.bodyStatus = nil
	*clock = clock.Add(time.Hour)
	if n := reconcile(memo); n != 1 {
		t.Errorf("after a refused read: %d reads, want 1", n)
	}
	// A one-shot pass has no memory.
	if n := reconcile(nil); n != 1 {
		t.Errorf("one-shot reconcile: %d reads, want 1", n)
	}
}

// GDK-2098: the scan's listings run side by side. Each waits here until another
// one is under way too.
func TestConfluenceScanListsSpacesSideBySide(t *testing.T) {
	old := confluenceChunkSize
	confluenceChunkSize = 1
	t.Cleanup(func() { confluenceChunkSize = old })
	f, _, db, _, _ := quietFixture(t)
	both := make(chan struct{})
	var listing atomic.Int32
	var alone atomic.Bool
	fake := cloudtest.Wrap(f)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("expand"), "children.comment") {
			if listing.Add(1) == 2 {
				close(both)
			}
			select {
			case <-both:
			case <-time.After(5 * time.Second):
				alone.Store(true)
			}
		}
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	client := confluence.New(srv.URL, "user@example.invalid", "secret-token")
	client.Retries, client.PauseBetween = 1, 0
	if _, err := RunConfluence(context.Background(), confCfg([]string{"AAA", "BBB"}), db.DB, Options{ConfluenceClient: client, Reconcile: true}); err != nil {
		t.Fatal(err)
	}
	if alone.Load() || listing.Load() != 2 {
		t.Fatalf("%d listings, one waited alone: %v; want 2 at the same time", listing.Load(), alone.Load())
	}
}

func TestScanChunks(t *testing.T) {
	held := map[string]map[string]store.PageStamp{}
	size := func(key string, n int) string {
		held[key] = map[string]store.PageStamp{}
		for i := range n {
			held[key][strconv.Itoa(i)] = store.PageStamp{}
		}
		return key
	}
	keys := []string{size("S1", 10), size("BIG", scanChunkPages+500), size("MID", scanChunkPages-20), size("S2", 10), size("S3", 10), size("NONE", 0)}
	got := scanChunks(keys, held)
	want := [][]string{{"BIG"}, {"MID", "S1", "S2"}, {"S3", "NONE"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("chunks = %v, want %v", got, want)
	}
	if got := scanChunks(nil, held); len(got) != 0 {
		t.Errorf("no spaces: %v", got)
	}
}
