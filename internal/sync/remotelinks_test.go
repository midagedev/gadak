package sync

import (
	"context"
	"testing"

	"github.com/midagedev/gadak/internal/store"
)

// What a public Jira 10.3 Server answered for CALCITE-7377 on 2026-12-17: the
// link the ASF GitHub bot leaves on an issue (GitHub #114).
const asfPRLink = `[{"id":417208,"self":"https://issues.apache.org/jira/rest/api/2/issue/CALCITE-7377/remotelink/417208",
 "globalId":"github=https://github.com/apache/calcite/pull/4746","application":{},
 "object":{"url":"https://github.com/apache/calcite/pull/4746","title":"GitHub Pull Request #4746",
 "icon":{"url16x16":"https://github.com/favicon.ico"},"status":{"icon":{}}}}]`

func remoteLinksOf(t *testing.T, db *mirror, key string) []store.RemoteLink {
	t.Helper()
	links, err := db.DB.RemoteLinks(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return links
}

// TestConnectedJiraRemoteLinksAreOptIn walks the setting through its whole
// life on one mirror: off asks nothing, on mirrors, a failed read keeps what
// is there, and off again drains.
func TestConnectedJiraRemoteLinksAreOptIn(t *testing.T) {
	ctx := context.Background()
	site := newSite(t, "en")
	site.remoteLinks = map[string]string{"NMB-1": asfPRLink}
	client := site.start()
	db := newMirror(t)
	cfg := testConfig()
	pass := func() {
		t.Helper()
		if _, err := Run(ctx, cfg, db.DB, Options{Full: true, Client: client}); err != nil {
			t.Fatal(err)
		}
	}

	pass()
	if site.remoteLinkHits != 0 {
		t.Fatalf("setting off: %d remotelink requests, want 0", site.remoteLinkHits)
	}
	if got := remoteLinksOf(t, db, "NMB-1"); len(got) != 0 {
		t.Fatalf("setting off: remote_links = %+v, want none", got)
	}

	cfg.RemoteLinks = true
	pass()
	got := remoteLinksOf(t, db, "NMB-1")
	if len(got) != 1 || got[0].URL != "https://github.com/apache/calcite/pull/4746" ||
		got[0].Title != "GitHub Pull Request #4746" || got[0].ID != "417208" ||
		got[0].GlobalID != "github=https://github.com/apache/calcite/pull/4746" {
		t.Fatalf("setting on: remote_links = %+v, want the bot's one link", got)
	}

	site.remoteLinkFail = true
	pass()
	if got := remoteLinksOf(t, db, "NMB-1"); len(got) != 1 {
		t.Fatalf("a failed read dropped the mirrored link: %+v", got)
	}

	site.remoteLinkFail = false
	cfg.RemoteLinks = false
	pass()
	if got := remoteLinksOf(t, db, "NMB-1"); len(got) != 0 {
		t.Fatalf("setting off again: remote_links = %+v, want drained", got)
	}
}

// TestRemoteLinksIncrementalAsksOnlyForFetchedIssues pins the cost the
// setting documents: one request per issue the pass fetched, not per issue in
// the mirror.
func TestRemoteLinksIncrementalAsksOnlyForFetchedIssues(t *testing.T) {
	ctx := context.Background()
	site := newSite(t, "en")
	client := site.start()
	db := newMirror(t)
	cfg := testConfig()
	cfg.RemoteLinks = true

	full, err := Run(ctx, cfg, db.DB, Options{Full: true, Client: client})
	if err != nil {
		t.Fatal(err)
	}
	if site.remoteLinkHits != full.Fetched || full.Fetched == 0 {
		t.Fatalf("full pass: %d remotelink requests for %d fetched issues", site.remoteLinkHits, full.Fetched)
	}
	site.remoteLinkHits = 0
	inc, err := Run(ctx, cfg, db.DB, Options{Client: client})
	if err != nil {
		t.Fatal(err)
	}
	if site.remoteLinkHits != inc.Fetched {
		t.Fatalf("incremental pass: %d remotelink requests for %d fetched issues", site.remoteLinkHits, inc.Fetched)
	}
}
