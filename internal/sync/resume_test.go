package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/cloudtest"
	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
)

// fillSite is a Jira that honours the JQL it is asked (project, the updated
// bounds, the order) over a set of plain issues, two to a page. It speaks
// Server's dialect when server is set.
type fillSite struct {
	server bool
	// zone is the profile's time zone, which JQL times are read in. Empty: the
	// profile names none, and they are read in the offset of the stamps.
	zone     string
	zoneHits int
	// fields adds to or replaces the plain fields of one issue.
	fields map[string]map[string]any
	// histories is the changelog of one issue; none by default.
	histories map[string][]any
	// remoteStatus, when set, is the answer to every remote link read.
	remoteStatus int
	remoteHits   int
	// issueStatus, when set, is the answer to a direct read of one issue.
	issueStatus int
	// uncounted names a project whose own count answers 500.
	uncounted string
	// keyScans counts the searches that ask for keys only.
	keyScans int
	// agile answers paths under /rest/agile/1.0/.
	agile map[string]string

	t  *testing.T
	mu sync.Mutex
	at map[string]string // key → updated
	id map[string]int

	// served is every issue key delivered by a content search, in order.
	served []string
	jqls   []string
	// failAt makes the content search with this number (from 0) answer 500.
	failAt   int
	searches int
	// onSearch runs before each content search, with its number.
	onSearch func(n int)
}

func newFillSite(t *testing.T, at map[string]string) *fillSite {
	s := &fillSite{t: t, at: at, id: map[string]int{}, failAt: -1}
	for i, k := range sortedMapKeys(at) {
		s.id[k] = 20000 + i
	}
	return s
}

func sortedMapKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (s *fillSite) client() *jira.Client {
	var h http.Handler = s
	if !s.server {
		h = cloudtest.Wrap(s)
	}
	srv := httptest.NewServer(h)
	s.t.Cleanup(srv.Close)
	c := jira.New(srv.URL, "someone@example.com", "secret-token")
	if s.server {
		c = jira.NewServer(srv.URL, "pat")
	}
	c.Retries, c.Backoff = 1, 0
	return c
}

var (
	jqlProject = regexp.MustCompile(`project (?:= |in \()"?([A-Z", ]+)`)
	jqlBound   = regexp.MustCompile(`updated (<=|>=) "([^"]+)"`)
	jqlKeys    = regexp.MustCompile(`key (?:in \(|= )([A-Z0-9", -]+)`)
)

func (s *fillSite) match(jql string) []string {
	var keys []string
	for k, at := range s.at {
		if m := jqlProject.FindStringSubmatch(jql); m != nil && !strings.Contains(m[1], strings.Split(k, "-")[0]) {
			continue
		}
		if m := jqlKeys.FindStringSubmatch(jql); m != nil && !strings.Contains(m[1], `"`+k+`"`) {
			continue
		}
		// Jira reads the literal to the minute, in the account's timezone.
		when, _ := time.Parse(jira.Layout, at)
		reads := when.Location()
		if s.zone != "" {
			var err error
			if reads, err = time.LoadLocation(s.zone); err != nil {
				s.t.Fatal(err)
			}
		}
		ok := true
		for _, m := range jqlBound.FindAllStringSubmatch(jql, -1) {
			b, err := time.ParseInLocation("2006/01/02 15:04", m[2], reads)
			if err != nil {
				s.t.Errorf("bad JQL time %q in %q", m[2], jql)
			}
			ok = ok && (m[1] == "<=" && !when.After(b) || m[1] == ">=" && !when.Before(b))
		}
		if ok {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if strings.Contains(jql, "updated DESC") {
			return s.at[keys[i]] > s.at[keys[j]]
		}
		return s.at[keys[i]] < s.at[keys[j]]
	})
	return keys
}

func (s *fillSite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := strings.Replace(r.URL.Path, "/rest/api/2/", "/rest/api/3/", 1)
	if route, ok := strings.CutPrefix(path, "/rest/agile/1.0/"); ok {
		if s.agile[route] == "" {
			http.Error(w, `{"errorMessages":["no agile"]}`, http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(s.agile[route]))
		return
	}
	if strings.HasSuffix(path, "/remotelink") {
		s.remoteHits++
		if s.remoteStatus != 0 {
			http.Error(w, `{"errorMessages":["remote links"]}`, s.remoteStatus)
			return
		}
		_, _ = w.Write([]byte(`[{"id":1,"object":{"url":"https://example.com/x","title":"x"}}]`))
		return
	}
	if strings.HasPrefix(path, "/rest/api/3/issue/") && s.issueStatus != 0 {
		http.Error(w, `{"errorMessages":["one issue"]}`, s.issueStatus)
		return
	}
	switch path {
	case "/rest/api/3/myself":
		s.zoneHits++
		_ = json.NewEncoder(w).Encode(map[string]string{"accountId": "me", "timeZone": s.zone})
	case "/rest/api/3/status":
		_, _ = w.Write(statusesJSON("en"))
	case "/rest/api/3/priority":
		_, _ = w.Write(prioritiesJSON("en"))
	case "/rest/api/3/issueLinkType":
		_, _ = w.Write([]byte(`{"issueLinkTypes":[]}`))
	case "/rest/api/3/search/approximate-count":
		var body struct{ JQL string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if s.uncounted != "" && strings.Contains(body.JQL, `project = "`+s.uncounted+`"`) {
			http.Error(w, `{"errorMessages":["no count"]}`, http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]int{"count": len(s.match(body.JQL))})
	case "/rest/api/3/search/jql", "/rest/api/3/search":
		var body struct {
			JQL, NextPageToken  string
			Expand              any
			StartAt, MaxResults int
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		content := body.Expand != nil
		if !content {
			s.keyScans++
		} else {
			n := s.searches
			s.searches++
			if s.onSearch != nil {
				s.onSearch(n)
			}
			if n == s.failAt {
				http.Error(w, `{"errorMessages":["cut off"]}`, http.StatusInternalServerError)
				return
			}
			if body.NextPageToken == "" && body.StartAt == 0 {
				s.jqls = append(s.jqls, body.JQL)
			}
		}
		keys := s.match(body.JQL)
		off, _ := strconv.Atoi(body.NextPageToken)
		off += body.StartAt
		end := min(off+min(2, body.MaxResults), len(keys))
		out := []any{}
		for _, k := range keys[min(off, len(keys)):end] {
			if content {
				s.served = append(s.served, k)
			}
			fields := map[string]any{
				"summary": k + " at " + s.at[k], "project": map[string]any{"key": strings.Split(k, "-")[0]},
				"issuetype": issueTypeObj("10002", "en"), "status": statusObj("1", "en"),
				"created": "2026-01-01T10:00:00.000+0900", "updated": s.at[k],
			}
			maps.Copy(fields, s.fields[k])
			out = append(out, map[string]any{"id": strconv.Itoa(s.id[k]), "key": k, "fields": fields,
				"changelog": map[string]any{"total": len(s.histories[k]), "histories": append([]any{}, s.histories[k]...)}})
		}
		page := map[string]any{"issues": out, "isLast": end >= len(keys), "total": len(keys)}
		if end < len(keys) {
			page["nextPageToken"] = strconv.Itoa(end)
		}
		_ = json.NewEncoder(w).Encode(page)
	default:
		_, _ = w.Write([]byte(`[]`))
	}
}

func day(n int) string { return fmt.Sprintf("2026-08-%02dT10:00:30.000+0900", n) }

func fillConfig(projects ...string) *config.Config {
	cfg := testConfig()
	cfg.Projects = projects
	return cfg
}

func (s *fillSite) config(projects ...string) *config.Config {
	cfg := fillConfig(projects...)
	if s.server {
		cfg.Kind = config.OriginJiraServer
	}
	return cfg
}

func mirroredSummaries(t *testing.T, db *mirror) map[string]string {
	t.Helper()
	rows, err := db.DB.Query(`SELECT key, summary FROM issues`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			t.Fatal(err)
		}
		out[k] = v
	}
	return out
}

func (s *fillSite) sameAsMirror(t *testing.T, db *mirror) {
	t.Helper()
	have := mirroredSummaries(t, db)
	if len(have) != len(s.at) {
		t.Errorf("mirror holds %d issues, the origin %d", len(have), len(s.at))
	}
	for k, at := range s.at {
		if want := k + " at " + at; have[k] != want {
			t.Errorf("%s: mirror %q, origin %q", k, have[k], want)
		}
	}
}

// A first sync cut off on a later page goes on from there: what was stored is
// not asked for again, and what changed meanwhile still arrives (GDK-2140).
func TestFirstFillGoesOnWhereItWasCutOff(t *testing.T) {
	at := map[string]string{}
	for i := 1; i <= 9; i++ {
		at[fmt.Sprintf("NMB-%d", i)] = day(i)
	}
	site := newFillSite(t, at)
	client := site.client()
	db := newMirror(t)
	ctx := context.Background()
	cfg := fillConfig("NMB")

	site.failAt = 3 // NMB-9..4 are stored, the fourth page dies
	if _, err := Run(ctx, cfg, db.DB, Options{Client: client}); err == nil {
		t.Fatal("the injected 500 did not fail the run")
	}
	if got := strings.Join(site.served, " "); got != "NMB-9 NMB-8 NMB-7 NMB-6 NMB-5 NMB-4" {
		t.Fatalf("premise: first run read %q", got)
	}
	// `gadak sync --issue` in between: the oldest issue is in the mirror now,
	// and says nothing about what lies between it and the cut.
	if err := SyncIssue(ctx, cfg, db.DB, "NMB-1", Options{Client: client}); err != nil {
		t.Fatal(err)
	}
	site.at["NMB-8"] = day(20) // changed after its page was stored
	site.served, site.jqls, site.failAt = nil, nil, -1

	res, err := Run(ctx, cfg, db.DB, Options{Client: client})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Full {
		t.Error("the pass that finishes a first fill must count as the full one")
	}
	// 7, 6 and 5 were stored and did not change.
	for _, k := range []string{"NMB-7", "NMB-6", "NMB-5"} {
		if strings.Contains(strings.Join(site.served, " ")+" ", k+" ") {
			t.Errorf("%s was downloaded again: %v", k, site.served)
		}
	}
	site.sameAsMirror(t, db)

	st, err := db.SyncState(ctx, SourceID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Watermark != day(9) {
		t.Errorf("watermark = %q, want %q: the newest stamp from when the fill began", st.Watermark, day(9))
	}
	if raw, _ := db.FillResume(ctx, SourceID); raw != "" {
		t.Errorf("resume point left behind after a finished fill: %s", raw)
	}
	if res, err = Run(ctx, cfg, db.DB, Options{Client: client}); err != nil || res.Full {
		t.Errorf("next pass: full=%v err=%v, want incremental", res.Full, err)
	}
}

// Quitting the app cancels the pass. A session that stored one page must still
// have moved the mark by one page, or short sessions never finish a fill.
func TestFirstFillAdvancesWhenEverySessionIsCancelled(t *testing.T) {
	at := map[string]string{}
	for i := 1; i <= 6; i++ {
		at[fmt.Sprintf("NMB-%d", i)] = day(i)
	}
	site := newFillSite(t, at)
	client := site.client()
	db := newMirror(t)
	for session := 1; session <= 5; session++ { // each reads the boundary issue again and one more
		ctx, cancel := context.WithCancel(context.Background())
		if _, err := Run(ctx, fillConfig("NMB"), db.DB, Options{Client: client, Progress: func(int, int) { cancel() }}); err == nil {
			t.Fatalf("premise: session %d must be cut off after one page", session)
		}
		cancel()
	}
	if have := mirroredSummaries(t, db); len(have) != 6 {
		t.Errorf("five one-page sessions stored %d of 6 issues", len(have))
	}
}

// The cursor is a minute in JQL and a millisecond in the stamp: issues of the
// same minute on both sides of the cut must all arrive.
func TestFirstFillCutInsideOneMinute(t *testing.T) {
	at := map[string]string{}
	for i := 1; i <= 6; i++ {
		at[fmt.Sprintf("NMB-%d", i)] = fmt.Sprintf("2026-08-01T10:00:%02d.000+0900", i*9)
	}
	site := newFillSite(t, at)
	client := site.client()
	db := newMirror(t)
	site.failAt = 1
	if _, err := Run(context.Background(), fillConfig("NMB"), db.DB, Options{Client: client}); err == nil {
		t.Fatal("premise: the run must fail")
	}
	site.failAt = -1
	if _, err := Run(context.Background(), fillConfig("NMB"), db.DB, Options{Client: client}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(site.jqls[1], "<=") {
		t.Fatalf("premise: the second run did not go on from the mark: %v", site.jqls)
	}
	site.sameAsMirror(t, db)
	st, err := db.SyncState(context.Background(), SourceID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Reconcile.MissingFetched != 0 {
		t.Errorf("%d issues were only found by the reconcile; the listing itself must deliver all", st.Reconcile.MissingFetched)
	}
}

// A stamp spelled with Z does not say which zone the origin reads JQL in.
func TestOlderJQLNeverStopsShortOfTheCursor(t *testing.T) {
	for _, c := range []struct{ cursor, zone string }{
		{"2026-08-01T10:00:30.000+0900", "+0900"},
		{"2026-08-01T10:00:30.000-0800", "-0800"},
		{"2026-08-01T10:00:30.000Z", "-0800"},
		{"2026-08-01T10:00:30.000Z", "+0000"},
		{"2026-08-01T10:00:30.000Z", "+0900"},
	} {
		m := jqlBound.FindStringSubmatch(olderJQL("NMB", c.cursor, nil))
		bound, err := time.Parse("2006/01/02 15:04-0700", m[2]+c.zone)
		if err != nil {
			t.Fatal(err)
		}
		if at, _ := stampTime(c.cursor); bound.Before(at) {
			t.Errorf("%s read in %s: bound %s is before the cursor", c.cursor, c.zone, bound)
		}
	}
}

// A mark is no use when the rows in front of it were read by other rules.
func TestFirstFillStartsOverWhenTheFieldsChanged(t *testing.T) {
	site := newFillSite(t, map[string]string{"NMB-1": day(1), "NMB-2": day(2), "NMB-3": day(3), "NMB-4": day(4)})
	client := site.client()
	db := newMirror(t)
	site.failAt = 1
	if _, err := Run(context.Background(), fillConfig("NMB"), db.DB, Options{Client: client}); err == nil {
		t.Fatal("premise: the run must fail")
	}
	site.failAt, site.served = -1, nil
	cfg := fillConfig("NMB")
	cfg.FieldMap["team"] = "customfield_10999"
	if _, err := Run(context.Background(), cfg, db.DB, Options{Client: client}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(site.served, " "); !strings.HasPrefix(got, "NMB-4 NMB-3 NMB-2 NMB-1") {
		t.Errorf("read %q, want everything again: the first rows lack the new field", got)
	}
}

// A finished project is not read again when a later one was cut off.
func TestFirstFillSkipsFinishedProjects(t *testing.T) {
	site := newFillSite(t, map[string]string{
		"AAA-1": day(1), "AAA-2": day(2), "BBB-1": day(3), "BBB-2": day(4), "BBB-3": day(5),
	})
	client := site.client()
	db := newMirror(t)
	cfg := fillConfig("AAA", "BBB")
	site.failAt = 2 // AAA, then BBB's first page, then the cut
	if _, err := Run(context.Background(), cfg, db.DB, Options{Client: client}); err == nil {
		t.Fatal("premise: the run must fail")
	}
	site.failAt, site.jqls = -1, nil
	if _, err := Run(context.Background(), cfg, db.DB, Options{Client: client}); err != nil {
		t.Fatal(err)
	}
	for _, q := range site.jqls {
		if strings.Contains(q, `"AAA"`) && strings.Contains(q, "DESC") {
			t.Errorf("AAA's history was listed again: %s", q)
		}
	}
	site.sameAsMirror(t, db)
}

// One watermark covers every project, so a change in the first one while the
// second is being read used to end up behind it, and never arrived.
func TestFullPassKeepsAChangeMadeWhileALaterProjectWasRead(t *testing.T) {
	site := newFillSite(t, map[string]string{"AAA-1": day(1), "AAA-2": day(2), "BBB-1": day(1)})
	site.onSearch = func(n int) {
		if n == 1 { // AAA is stored, BBB is asked for
			site.at["AAA-1"], site.at["BBB-1"] = day(10), day(20)
		}
	}
	client := site.client()
	db := newMirror(t)
	cfg := fillConfig("AAA", "BBB")
	for range 2 {
		if _, err := Run(context.Background(), cfg, db.DB, Options{Client: client}); err != nil {
			t.Fatal(err)
		}
		// Both listings are in, so the next pass need not ask from day 2 on.
		if st, err := db.SyncState(context.Background(), SourceID); err != nil || st.Watermark != day(20) {
			t.Errorf("watermark = %q (%v), want %q", st.Watermark, err, day(20))
		}
	}
	site.sameAsMirror(t, db)
}

// The same for an added project's back-fill: it is read after the incremental
// listing, and its stamps must not move the watermark past other changes.
func TestBackfillDoesNotMoveTheWatermarkPastOtherChanges(t *testing.T) {
	site := newFillSite(t, map[string]string{"AAA-1": day(1), "AAA-2": day(2), "BBB-1": day(1), "BBB-2": day(2)})
	client := site.client()
	db := newMirror(t)
	if _, err := Run(context.Background(), fillConfig("AAA"), db.DB, Options{Client: client}); err != nil {
		t.Fatal(err)
	}
	cfg := fillConfig("AAA", "BBB")
	first := site.searches
	backfills := 0
	site.onSearch = func(n int) {
		if n == first+1 {
			// After the incremental listing, before the back-fill's.
			site.at["AAA-1"], site.at["BBB-1"] = day(10), day(20)
		}
	}
	if _, err := Run(context.Background(), cfg, db.DB, Options{Client: client}); err != nil {
		t.Fatal(err)
	}
	for _, q := range site.jqls {
		if strings.Contains(q, `"BBB"`) && strings.Contains(q, "DESC") {
			backfills++
		}
	}
	if backfills != 1 {
		t.Fatalf("premise: %d back-fill listings, want 1: %v", backfills, site.jqls)
	}
	if _, err := Run(context.Background(), cfg, db.DB, Options{Client: client}); err != nil {
		t.Fatal(err)
	}
	site.sameAsMirror(t, db)
}

// fillLinear answers queryIssues over plain issues, newest first as Linear
// does, two to a page, and honours the updatedAt bounds.
func fillLinear(t *testing.T, at map[string]string, failAt *int, served *[]string) *httptest.Server {
	n := 0
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Query     string
			Variables struct {
				After  string
				Filter struct {
					UpdatedAt struct{ Gte, Lte string }
					Team      struct {
						ID struct {
							Eq string
							In []string
						}
					}
				}
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if !strings.Contains(req.Query, "query Issues(") {
			_, _ = w.Write([]byte(`{"data":{"teams":{"nodes":[],"pageInfo":{"hasNextPage":false}}}}`))
			return
		}
		if n++; n-1 == *failAt {
			http.Error(w, "cut off", http.StatusInternalServerError)
			return
		}
		// FIX is team t1, any other prefix XYZ team tXYZ.
		teamOf := func(k string) (id, key string) {
			key, _, _ = strings.Cut(k, "-")
			if key == "FIX" {
				return "t1", key
			}
			return "t" + key, key
		}
		asked := req.Variables.Filter.Team.ID
		b := req.Variables.Filter.UpdatedAt
		var keys []string
		for k, u := range at {
			team, _ := teamOf(k)
			if (asked.Eq != "" && asked.Eq != team) || (asked.In != nil && !slices.Contains(asked.In, team)) {
				continue
			}
			if (b.Gte == "" || u >= b.Gte) && (b.Lte == "" || u <= b.Lte) {
				keys = append(keys, k)
			}
		}
		sort.Slice(keys, func(i, j int) bool { return at[keys[i]] > at[keys[j]] })
		off, _ := strconv.Atoi(req.Variables.After)
		end := min(off+2, len(keys))
		nodes := []any{}
		for _, k := range keys[min(off, len(keys)):end] {
			*served = append(*served, k)
			id, key := teamOf(k)
			nodes = append(nodes, map[string]any{"id": "uuid-" + k, "identifier": k, "title": k + " at " + at[k],
				"createdAt": "2026-01-01T00:00:00.000Z", "updatedAt": at[k],
				"state": map[string]any{"id": "s1", "name": "Todo", "type": "unstarted"},
				"team":  map[string]any{"id": id, "key": key, "name": key}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"issues": map[string]any{
			"pageInfo": map[string]any{"hasNextPage": end < len(keys), "endCursor": strconv.Itoa(end)}, "nodes": nodes}}})
	}))
}

// Linear, the same cut. The part stored by the first run must also survive the
// full pass's delete, which used to take the pass's own listing as everything
// the origin holds.
func TestLinearFirstFillGoesOnWhereItWasCutOff(t *testing.T) {
	at := map[string]string{}
	for i := 1; i <= 7; i++ {
		at[fmt.Sprintf("FIX-%d", i)] = fmt.Sprintf("2026-08-%02dT10:00:00.000Z", i)
	}
	failAt, served := 2, []string{}
	srv := fillLinear(t, at, &failAt, &served)
	t.Cleanup(srv.Close)
	db := newMirror(t)
	ctx := context.Background()
	opts := Options{LinearClient: testLinearClient(t, srv)}
	if _, err := RunLinear(ctx, linearTestConfig(), db.DB, opts); err == nil {
		t.Fatal("premise: the run must fail")
	}
	at["FIX-6"] = "2026-08-20T10:00:00.000Z"
	failAt, served = -1, nil
	var bodies int
	opts.Progress = func(fetched, _ int) { bodies = fetched }
	res, err := RunLinear(ctx, linearTestConfig(), db.DB, opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 0 {
		t.Errorf("%d issues of the first part were deleted as gone", res.Deleted)
	}
	// 4 (the boundary), 3, 2, 1, then the changes: 6 and 7 (the floor itself).
	if bodies != 6 {
		t.Errorf("stored %d issues on the second run, want 6 of the 7+: %v", bodies, served)
	}
	have := mirroredSummaries(t, db)
	if len(have) != 7 {
		t.Errorf("mirror holds %d issues, want 7", len(have))
	}
	if got := have["FIX-6"]; got != "FIX-6 at 2026-08-20T10:00:00.000Z" {
		t.Errorf("FIX-6 = %q, want the change made between the runs", got)
	}
}

// A wiki space cut off in the middle goes on from the last stored listing
// page, and a comment written meanwhile on a page of the first part arrives.
func TestConfluenceSpaceBackfillGoesOnWhereItWasCutOff(t *testing.T) {
	f := newConfFixture(t)
	f.searchPageSize = 2
	f.pages = map[string]*confPage{}
	for i := 1; i <= 7; i++ {
		id := fmt.Sprintf("80%02d", i)
		f.pages[id] = &confPage{ID: id, Space: "AAA", Title: id, Version: 1,
			When: fmt.Sprintf("2026-08-%02dT10:00:00.000Z", i), BodyADF: `{"type":"doc","version":1,"content":[]}`}
	}
	f.pages["8001"].Comments = []confComment{{ID: "c80", Text: "early", When: "2026-08-01T11:00:00.000Z"}}
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	cfg := confCfg([]string{"AAA"})
	f.failSearchStart = 4 // pages 1–4 are stored, the third listing page dies
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{ConfluenceClient: client}); err == nil {
		t.Fatal("premise: the run must fail")
	}
	if len(f.bodyGETs) != 4 {
		t.Fatalf("premise: %d bodies read before the cut, want 4", len(f.bodyGETs))
	}
	f.failSearchStart, f.bodyGETs = 0, nil
	// A reply: the id comparison at the end of the second run lists top-level
	// comments only, so just the comment query can bring it.
	f.pages["8001"].Comments[0].Replies = []confComment{{ID: "c81", Text: "written between the runs", When: "2026-08-08T12:00:00.000Z"}}
	for tick := range 2 { // the second run finishes the space, the third asks for comments
		if _, err := RunConfluence(ctx, cfg, db.DB, Options{ConfluenceClient: client}); err != nil {
			t.Fatal(err)
		}
		if tick == 0 {
			slices.Sort(f.bodyGETs) // the fetch pool asks in any order
			if got := strings.Join(f.bodyGETs, " "); got != "8004 8005 8006 8007" {
				t.Errorf("second run read bodies %q, want the rest from the last stored page", got)
			}
			f.bodyGETs = nil
		}
	}
	if got := strings.Join(f.bodyGETs, " "); got != "8001" {
		t.Errorf("third run read bodies %q, want only the page that got a comment", got)
	}
	var pages, comments int
	if err := db.DB.QueryRow(`SELECT (SELECT COUNT(*) FROM pages), (SELECT COUNT(*) FROM comments)`).Scan(&pages, &comments); err != nil {
		t.Fatal(err)
	}
	if pages != 7 || comments != 2 {
		t.Errorf("mirror holds %d pages and %d comments, want 7 and 2", pages, comments)
	}
	if raw, _ := db.FillResume(ctx, ConfluenceSourceID); raw != "" {
		t.Errorf("resume point left behind: %s", raw)
	}
}

// A space that leaves the scope loses its rows, so its mark must go too.
func TestConfluenceMarkGoesWithItsSpace(t *testing.T) {
	db := newMirror(t)
	ctx := context.Background()
	r := loadFillResume(ctx, db.DB, ConfluenceSourceID, true, Options{})
	r.oldestFirst(ctx, "OLD", []string{"2026-08-01T10:00:00.000Z"})
	r.oldestFirst(ctx, "NEW", []string{"2026-08-02T10:00:00.000Z"})
	r = loadFillResume(ctx, db.DB, ConfluenceSourceID, true, Options{})
	r.keepOnly(ctx, []string{"NEW"})
	r = loadFillResume(ctx, db.DB, ConfluenceSourceID, true, Options{})
	if r.mark("OLD").Cursor != "" || r.mark("NEW").Cursor == "" {
		t.Errorf("marks after the scope change: %+v", r.marks)
	}
}

// wikiFill is a space AAA of seven pages, 8001 the oldest, listed two at a time.
func wikiFill(t *testing.T) (*confFixture, *mirror, func(Options) (Result, error)) {
	t.Helper()
	f := newConfFixture(t)
	f.searchPageSize, f.bodyStatus = 2, map[string]int{}
	f.pages = map[string]*confPage{}
	for i := 1; i <= 7; i++ {
		id := fmt.Sprintf("80%02d", i)
		f.pages[id] = &confPage{ID: id, Space: "AAA", Title: id, Version: 1,
			When: fmt.Sprintf("2026-08-%02dT10:00:00.000Z", i), BodyADF: `{"type":"doc","version":1,"content":[]}`}
	}
	client, db := f.start(), newMirror(t)
	return f, db, func(o Options) (Result, error) {
		o.ConfluenceClient = client
		return RunConfluence(context.Background(), confCfg([]string{"AAA"}), db.DB, o)
	}
}

func countRows(t *testing.T, db *mirror, table string) (n int) {
	t.Helper()
	if err := db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The mark used to pass pages that were listed and refused, and the next pass
// went on behind them: once the credential was right, they stayed missing.
func TestWikiPagesRefusedDuringTheFirstFillAreReadLater(t *testing.T) {
	for name, c := range map[string]struct{ status, refused, cutAt int }{
		"every page 403":          {403, 7, 0},
		"every page 404":          {404, 7, 0},
		"two of them, then a cut": {403, 2, 4},
		"a whole page, a cut":     {404, 4, 6},
	} {
		t.Run(name, func(t *testing.T) {
			f, db, run := wikiFill(t)
			for i := 1; i <= c.refused; i++ {
				f.bodyStatus[fmt.Sprintf("80%02d", i)] = c.status
			}
			f.failSearchStart = c.cutAt
			_, _ = run(Options{})
			f.bodyStatus, f.failSearchStart = nil, 0
			if _, err := run(Options{}); err != nil {
				t.Fatal(err)
			}
			if got := countRows(t, db, "pages"); got != 7 {
				t.Errorf("%d of 7 pages after a pass that could read them all", got)
			}
		})
	}
}

func TestWikiPageDeletedBetweenTheTwoPartsOfAFillGoes(t *testing.T) {
	f, db, run := wikiFill(t)
	f.failSearchStart = 4
	if _, err := run(Options{}); err == nil {
		t.Fatal("premise: the run must fail")
	}
	f.failSearchStart = 0
	delete(f.pages, "8001")
	f.bodyGETs = nil
	res, err := run(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, db, "pages"); got != 6 || res.Deleted != 1 {
		t.Errorf("%d pages, %d deleted; want 6 and 1", got, res.Deleted)
	}
	// 8004 is the boundary; 8001 is confirmed gone before it is deleted.
	slices.Sort(f.bodyGETs)
	if got := strings.Join(f.bodyGETs, " "); got != "8001 8004 8005 8006 8007" {
		t.Errorf("read %q, want no page of the first part again", got)
	}
}

// A comment moves no page stamp. Written while the space was being read, on a
// page already read, it was behind a watermark taken from a later edit.
func TestWikiCommentWrittenDuringTheFirstFillArrives(t *testing.T) {
	f, db, run := wikiFill(t)
	stored := 0
	opts := Options{Progress: func(int, int) {
		if stored++; stored > 1 {
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.pages["8001"].Comments = []confComment{{ID: "c1", Text: "during", When: "2026-08-20T10:00:00.000Z"}}
		f.pages["8007"].When, f.pages["8007"].Version = "2026-08-20T11:00:00.000Z", 2
	}}
	for range 2 {
		if _, err := run(opts); err != nil {
			t.Fatal(err)
		}
	}
	if got := countRows(t, db, "comments"); got != 1 {
		t.Errorf("%d comments in the cache, want the one written during the fill", got)
	}
	if f.newestAsked != 1 {
		t.Errorf("asked for the newest stamp %d times, want once per filled space", f.newestAsked)
	}
}

// A Linear full pass deletes by its own listing, which runs newest first: an
// issue edited before its page is read jumps ahead of the walk. So does the
// hourly key listing.
func TestLinearKeepsAnIssueEditedWhileItIsListed(t *testing.T) {
	for name, opts := range map[string]Options{"full": {Full: true}, "reconcile": {Reconcile: true}} {
		t.Run(name, func(t *testing.T) {
			at := map[string]string{}
			for i := 1; i <= 7; i++ {
				at[fmt.Sprintf("FIX-%d", i)] = fmt.Sprintf("2026-08-%02dT10:00:00.000Z", i)
			}
			failAt, served := -1, []string{}
			srv := fillLinear(t, at, &failAt, &served)
			t.Cleanup(srv.Close)
			db := newMirror(t)
			ctx := context.Background()
			client := testLinearClient(t, srv)
			if _, err := RunLinear(ctx, linearTestConfig(), db.DB, Options{LinearClient: client}); err != nil {
				t.Fatal(err)
			}
			// Both listings store a changed newest issue from their first page.
			at["FIX-7"] = "2026-08-19T10:00:00.000Z"
			moved := false
			opts.LinearClient = client
			skip := 0
			if opts.Reconcile {
				skip = 1                                 // the incremental listing stores FIX-7 first
				at["FIX-6"] = "2026-08-05T12:00:00.000Z" // back in time: the key listing's to find
			}
			opts.Progress = func(int, int) {
				if skip > 0 || moved {
					skip--
					return
				}
				moved = true
				at["FIX-2"] = "2026-08-20T10:00:00.000Z"
			}
			res, err := RunLinear(ctx, linearTestConfig(), db.DB, opts)
			if err != nil {
				t.Fatal(err)
			}
			if !moved {
				t.Fatal("premise: nothing was edited during the listing")
			}
			if got := mirroredSummaries(t, db)["FIX-2"]; res.Deleted != 0 || got != "FIX-2 at 2026-08-20T10:00:00.000Z" {
				t.Errorf("deleted %d, FIX-2 = %q; want it kept and current", res.Deleted, got)
			}
		})
	}
}

// A team with no issue yet leaves no stamp to ask for changes from. Its first
// issue, created while the next team was read, was behind the watermark.
func TestFirstIssueOfAnEmptyLinearTeamArrives(t *testing.T) {
	at := map[string]string{"BBB-1": day(1), "BBB-2": day(2), "BBB-3": day(3)}
	for k, v := range at {
		at[k] = jira.ISOTime(v)
	}
	failAt, served := -1, []string{}
	srv := fillLinear(t, at, &failAt, &served)
	t.Cleanup(srv.Close)
	db := newMirror(t)
	cfg := &config.Config{Linear: &config.LinearConfig{APIKey: "k", TeamIDs: []string{"tAAA", "tBBB"}}}
	answer, asked := srv.Config.Handler, 0
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer.ServeHTTP(w, r)
		if asked++; asked == 1 { // AAA has just answered "none"
			at["AAA-1"], at["BBB-1"] = "2026-08-20T10:00:00.000Z", "2026-08-20T10:10:00.000Z"
		}
	})
	opts := Options{LinearClient: testLinearClient(t, srv)}
	for range 2 {
		if _, err := RunLinear(context.Background(), cfg, db.DB, opts); err != nil {
			t.Fatal(err)
		}
	}
	if have := mirroredSummaries(t, db); len(have) != 4 || have["AAA-1"] == "" {
		t.Errorf("cache holds %v, want AAA-1 too", have)
	}
}
