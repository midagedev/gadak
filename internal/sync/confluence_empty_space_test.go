package sync

import (
	"context"
	"strings"
	"testing"

	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/store"
)

// A space with no pages has no stamp to take a watermark from, so it never
// got one — and a space without a watermark is backfilled: listed from its
// beginning. It stayed that way on every tick for as long as it stayed
// empty. Measured on a real workspace's log: four empty spaces, four of the
// fourteen listing requests each minute, 748 times each in a day.
func TestConfluenceEmptySpaceIsBackfilledOnce(t *testing.T) {
	f := newConfFixture(t)
	f.spaces = append(f.spaces, map[string]any{"key": "EEE", "name": "Empty", "type": "global"})
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	if err := db.UpsertSource(ctx, store.Source{ID: ConfluenceSourceID, Kind: "confluence", BaseURL: client.BaseURL()}); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordSync(ctx, ConfluenceSourceID, store.SyncResult{Watermark: "2026-08-01T00:00:00.000Z"}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertSpaces(ctx, ConfluenceSourceID, []store.SpaceRow{
		{Key: "AAA", Name: "Alpha", Kind: "global"},
		{Key: "EEE", Name: "Empty", Kind: "global"},
	}); err != nil {
		t.Fatal(err)
	}
	const aaaFloor = "2026-07-25T00:00:00.000Z"
	if err := db.SetSpaceWatermark(ctx, ConfluenceSourceID, "AAA", aaaFloor); err != nil {
		t.Fatal(err)
	}
	cfg := confCfg([]string{"AAA", "EEE"})

	backfills := func(searches []string) (n int) {
		for _, cql := range searches {
			if strings.Contains(cql, "EEE") && !strings.Contains(cql, "lastModified") && !strings.Contains(cql, "type=comment") {
				n++
			}
		}
		return n
	}

	if _, err := RunConfluence(ctx, cfg, db.DB, Options{ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	if n := backfills(f.searches); n != 1 {
		t.Fatalf("first tick backfilled the empty space %d times, want 1: %v", n, f.searches)
	}
	wms, err := db.ConfluenceSpaceWatermarks(ctx, ConfluenceSourceID)
	if err != nil {
		t.Fatal(err)
	}
	if wms["EEE"] == "" {
		t.Fatal("the empty space still has no watermark after a complete, empty listing")
	}
	if wms["EEE"] != wms["AAA"] {
		t.Fatalf("empty space watermark = %q, want the newest one held (AAA's %q) — an older one would become its chunk's floor", wms["EEE"], wms["AAA"])
	}
	aaaAfterFirst := wms["AAA"]

	// Three quiet ticks: no backfill, and the chunk the empty space joined is
	// not asked over a wider window than AAA alone would be.
	for tick := 0; tick < 3; tick++ {
		f.searches = nil
		if _, err := RunConfluence(ctx, cfg, db.DB, Options{ConfluenceClient: client}); err != nil {
			t.Fatal(err)
		}
		if n := backfills(f.searches); n != 0 {
			t.Fatalf("quiet tick %d backfilled the empty space again (%d listings): %v", tick+1, n, f.searches)
		}
		if len(f.searches) != 2 {
			t.Fatalf("quiet tick %d sent %d searches, want 2 (one chunk: pages + comments): %v", tick+1, len(f.searches), f.searches)
		}
		floor := cqlTime(aaaAfterFirst)
		for _, cql := range f.searches {
			if !strings.Contains(cql, `"`+floor+`"`) {
				t.Fatalf("quiet tick %d: CQL %q is not floored at AAA's own watermark %q — the empty space widened the window", tick+1, cql, floor)
			}
		}
	}

	// A page written into the space later is at or past the watermark it was
	// given, so the chunk finds it.
	f.pages["9001"] = &confPage{
		ID: "9001", Space: "EEE", Title: "First page", Version: 1,
		When: "2026-09-01T09:00:00.000Z", BodyADF: `{"type":"doc","version":1,"content":[]}`,
	}
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.DB.QueryRow(`SELECT COUNT(*) FROM pages WHERE space_key = 'EEE'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("pages in the formerly empty space = %d, want 1 — the watermark hid the first page", n)
	}
	if jira.ISOTime(wms["EEE"]) > jira.ISOTime("2026-09-01T09:00:00.000Z") {
		t.Fatalf("test premise: the new page must be newer than the borrowed watermark %q", wms["EEE"])
	}
}

// Nothing to borrow: the only space is the empty one. It keeps being listed
// — a wrong watermark is worse than a repeated empty listing.
func TestConfluenceLoneEmptySpaceKeepsBackfilling(t *testing.T) {
	f := newConfFixture(t)
	f.spaces = []map[string]any{{"key": "EEE", "name": "Empty", "type": "global"}}
	f.pages = map[string]*confPage{}
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	if err := db.UpsertSource(ctx, store.Source{ID: ConfluenceSourceID, Kind: "confluence", BaseURL: client.BaseURL()}); err != nil {
		t.Fatal(err)
	}
	cfg := confCfg([]string{"EEE"})
	for tick := 0; tick < 2; tick++ {
		if _, err := RunConfluence(ctx, cfg, db.DB, Options{ConfluenceClient: client}); err != nil {
			t.Fatal(err)
		}
	}
	wms, err := db.ConfluenceSpaceWatermarks(ctx, ConfluenceSourceID)
	if err != nil {
		t.Fatal(err)
	}
	if wms["EEE"] != "" {
		t.Fatalf("lone empty space got watermark %q with nothing to borrow it from", wms["EEE"])
	}
}
