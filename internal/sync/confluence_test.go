package sync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/atlhttp"
	"github.com/midagedev/gadak/internal/cloudtest"
	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/confluence"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/store"

	_ "modernc.org/sqlite"
)

// confFixture is an in-memory Confluence Cloud stand-in. Identifiers are
// generic (AAA/BBB, user@example.invalid) — never a real site.
type confFixture struct {
	t *testing.T

	mu     sync.Mutex
	spaces []map[string]any
	// pages keyed by id; each has title, space, version, when, bodyADF, comments.
	pages map[string]*confPage

	// rateLimitOnce makes the next Spaces call return 429 then succeed.
	rateLimitOnce atomic.Bool

	// searches records every CQL body SearchPages sent; newestAsked counts the
	// one-row searches for a space's newest stamp.
	searches    []string
	newestAsked int
	// bodyGETs records, in order, every GET /content/{id} the fixture served —
	// i.e. every page-body fetch. It is the cost the incremental pass is
	// supposed to avoid on an unchanged corpus (GDK-113).
	bodyGETs []string
	// failIfCQLContains, when non-empty, makes serveSearch return 400 for a
	// matching CQL (not 500: atlhttp would retry).
	failIfCQLContains string
	// bodyStatus, when it holds a page id, makes that id's body GET answer
	// the given HTTP status instead of the page — the confirm path's failure
	// injection (GDK-1887). Checked before the page lookup, so a status can
	// be injected whether or not the fixture still serves the page.
	bodyStatus map[string]int
	// omitSearchIDs simulates a successful but malformed page listing. A
	// reconcile must never treat those rows as proof that all pages vanished.
	omitSearchIDs bool
	// emptySearchEnvelope simulates a 200 response that carries no results list.
	emptySearchEnvelope bool
	// omitListedPageID models a search pagination hole while direct GET works.
	omitListedPageID string
	// afterSearch runs after a page result set is fixed, before it reaches the
	// client. It models a concurrent write through another sync process.
	afterSearch func()
	// refuseAttachments makes every child/attachment listing answer 501 the
	// issuetap way (no endpoint) — the degrade GDK-1541 has to survive.
	refuseAttachments atomic.Bool
	// attachmentGETs counts child/attachment listings served (refusals
	// included), for the learn-once assertion.
	attachmentGETs atomic.Int64
	// searchAttachLimit is the children.attachment expansion's page size when
	// a search asks for it (GDK-1888). Zero means the measured Cloud default
	// (25). The fixture truncates the expansion's results at it, so
	// size == limit marks a possibly-incomplete listing — the shape the fetch
	// gate must refuse to compare.
	searchAttachLimit int
	// searchPageSize pages the page listing; zero serves it whole.
	// failSearchStart makes the listing page at that offset answer 400.
	searchPageSize  int
	failSearchStart int
	// omitSearchChildren strips the children expansion even when the search
	// asked for it — the issuetap shape (its wiki carries no children).
	omitSearchChildren bool
}

type confPage struct {
	ID      string
	Space   string
	Title   string
	Version int
	When    string
	BodyADF string
	// Parent is the direct parent's id. HideParent leaves it out of the search
	// answer only: a folder, or a page the account cannot see.
	Parent     string
	HideParent bool
	// Labels are label names as returned under metadata.labels.results[].name.
	// Order here is API order; sync sorts alphabetically into Page.Labels.
	Labels []string
	// comments: each has id, text, when; replies nested one level
	Comments []confComment
	// Ghosts are comment ids that only the search answer still lists (GDK-2259).
	Ghosts []string
	// Attachments are served under child/attachment (GDK-1541), 100 per page
	// like the real endpoint.
	Attachments []confAttachment
}

type confAttachment struct {
	ID    string
	Title string
	// MimeType fills extensions.mimeType; the fixture leaves mediaType empty
	// so the two-name fallback is exercised by the client's MIMEType().
	MimeType string
	FileSize string
	When     string
	Number   int // version number, 1 when zero
}

type confComment struct {
	ID      string
	Text    string
	When    string
	Replies []confComment
}

func newConfFixture(t *testing.T) *confFixture {
	t.Helper()
	adf := func(text string) string {
		b, _ := json.Marshal(map[string]any{
			"type": "doc", "version": 1,
			"content": []any{
				map[string]any{"type": "paragraph", "content": []any{
					map[string]any{"type": "text", "text": text},
				}},
			},
		})
		return string(b)
	}
	f := &confFixture{
		t: t,
		spaces: []map[string]any{
			{"key": "AAA", "name": "Alpha", "type": "global"},
			{"key": "BBB", "name": "Beta", "type": "global"},
		},
		pages: map[string]*confPage{
			"1001": {
				ID: "1001", Space: "AAA", Title: "Login runbook",
				Version: 2, When: "2026-08-01T10:00:00.000Z",
				BodyADF: adf("로그인이 실패했다 — check the auth gateway"),
				// Unsorted API order — sync must alphabetize.
				Labels: []string{"runbook", "ops"},
				Comments: []confComment{
					{ID: "c1001", Text: "still broken on staging", When: "2026-08-01T11:00:00.000Z"},
				},
			},
			"1002": {
				ID: "1002", Space: "AAA", Title: "Release notes",
				Version: 1, When: "2026-08-02T09:00:00.000Z",
				BodyADF: adf("shipped the retry budget cut"),
			},
			"2001": {
				ID: "2001", Space: "BBB", Title: "Beta intro",
				Version: 1, When: "2026-07-15T08:00:00.000Z",
				BodyADF: adf("welcome to beta"),
			},
		},
	}
	return f
}

func (f *confFixture) start() *confluence.Client {
	srv := httptest.NewServer(cloudtest.Wrap(f))
	f.t.Cleanup(srv.Close)
	c := confluence.New(srv.URL, "user@example.invalid", "secret-token")
	c.Retries, c.Backoff, c.PauseBetween = 4, time.Millisecond, 0
	return c
}

func (f *confFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	path := r.URL.Path
	switch {
	case path == "/wiki/rest/api/space":
		if f.rateLimitOnce.CompareAndSwap(true, false) {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": f.spaces, "size": len(f.spaces), "limit": 100, "start": 0,
		})
	case strings.HasPrefix(path, "/wiki/rest/api/space/"):
		// Single-space GET (path ②): /wiki/rest/api/space/{key}?expand=homepage
		key := strings.TrimPrefix(path, "/wiki/rest/api/space/")
		if key == "" || strings.Contains(key, "/") {
			http.NotFound(w, r)
			return
		}
		for _, s := range f.spaces {
			if sk, _ := s["key"].(string); sk == key {
				_ = json.NewEncoder(w).Encode(s)
				return
			}
		}
		http.NotFound(w, r)
	case path == "/wiki/rest/api/content/search":
		f.serveSearch(w, r)
	case strings.HasSuffix(path, "/child/comment"):
		f.serveComments(w, path)
	case strings.HasSuffix(path, "/child/attachment"):
		f.serveAttachments(w, r)
	case strings.HasPrefix(path, "/wiki/rest/api/content/"):
		id := strings.TrimPrefix(path, "/wiki/rest/api/content/")
		if strings.Contains(id, "/") {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("expand") != "ancestors" { // the bulk parent read has no body
			f.bodyGETs = append(f.bodyGETs, id)
		}
		if code := f.bodyStatus[id]; code != 0 {
			w.WriteHeader(code)
			_, _ = w.Write([]byte("injected body failure"))
			return
		}
		p := f.pages[id]
		if p == nil {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(f.fullPage(p))
	default:
		f.t.Errorf("unexpected %s %s", r.Method, path)
		http.NotFound(w, r)
	}
}

func (f *confFixture) serveSearch(w http.ResponseWriter, r *http.Request) {
	cql := r.URL.Query().Get("cql")
	if r.URL.Query().Get("limit") == "1" {
		f.newestAsked++
	} else {
		f.searches = append(f.searches, cql)
	}
	if f.emptySearchEnvelope {
		_, _ = w.Write([]byte(`{}`))
		return
	}
	if f.failIfCQLContains != "" && strings.Contains(cql, f.failIfCQLContains) {
		http.Error(w, "injected search failure", http.StatusBadRequest)
		return
	}
	if strings.Contains(cql, "type=comment") {
		f.serveCommentSearch(w, cql)
		return
	}
	results := make([]map[string]any, 0)
	// Collect and sort by When ascending.
	ids := make([]string, 0, len(f.pages))
	for id := range f.pages {
		ids = append(ids, id)
	}
	// stable-ish: sort by when then id
	for i := 0; i < len(ids); i++ {
		for j := i + 1; j < len(ids); j++ {
			if f.pages[ids[j]].When < f.pages[ids[i]].When ||
				(f.pages[ids[j]].When == f.pages[ids[i]].When && ids[j] < ids[i]) {
				ids[i], ids[j] = ids[j], ids[i]
			}
		}
	}
	if strings.Contains(cql, "lastmodified desc") {
		slices.Reverse(ids)
	}
	for _, id := range ids {
		p := f.pages[id]
		if id == f.omitListedPageID {
			continue
		}
		if !cqlMatch(cql, p) {
			continue
		}
		id := p.ID
		if f.omitSearchIDs {
			id = ""
		}
		hit := map[string]any{
			"id": id, "type": "page", "status": "current", "title": p.Title,
			"space": map[string]any{"key": p.Space, "name": f.spaceName(p.Space)},
			"version": map[string]any{
				"number": p.Version, "when": p.When,
				"by": map[string]any{"accountId": "acc-1", "displayName": "Ada Example"},
			},
		}
		children := map[string]any{}
		if ca := f.searchChildrenAttachment(r, p); ca != nil {
			children["attachment"] = ca
		}
		if cc := f.searchChildrenComment(r, p); cc != nil {
			children["comment"] = cc
		}
		if len(children) > 0 {
			hit["children"] = children
		}
		if !f.omitSearchChildren && strings.Contains(r.URL.Query().Get("expand"), "ancestors") {
			hit["ancestors"] = ancestorsJSON(p, p.HideParent)
			hit["metadata"] = f.fullPage(p)["metadata"]
		}
		results = append(results, hit)
	}
	if f.afterSearch != nil {
		hook := f.afterSearch
		f.afterSearch = nil
		hook()
	}
	links := map[string]string{}
	if f.searchPageSize > 0 {
		start, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		if start > 0 && start == f.failSearchStart {
			http.Error(w, "injected listing failure", http.StatusBadRequest)
			return
		}
		end := min(start+f.searchPageSize, len(results))
		if end < len(results) {
			q := r.URL.Query()
			q.Set("cursor", strconv.Itoa(end))
			links["next"] = r.URL.Path + "?" + q.Encode()
		}
		results = results[min(start, end):end]
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"results": results,
		"_links":  links,
	})
}

func (f *confFixture) serveCommentSearch(w http.ResponseWriter, cql string) {
	type hit struct {
		page *confPage
		cm   confComment
	}
	var hits []hit
	for _, p := range f.pages {
		if !commentSpaceMatch(cql, p.Space) {
			continue
		}
		var walk func(confComment)
		walk = func(cm confComment) {
			if commentWhenMatch(cql, cm.When) {
				hits = append(hits, hit{page: p, cm: cm})
			}
			for _, r := range cm.Replies {
				walk(r)
			}
		}
		for _, cm := range p.Comments {
			walk(cm)
		}
	}
	for i := 0; i < len(hits); i++ {
		for j := i + 1; j < len(hits); j++ {
			if hits[j].cm.When < hits[i].cm.When ||
				(hits[j].cm.When == hits[i].cm.When && hits[j].cm.ID < hits[i].cm.ID) {
				hits[i], hits[j] = hits[j], hits[i]
			}
		}
	}
	results := make([]map[string]any, 0, len(hits))
	for _, h := range hits {
		results = append(results, map[string]any{
			"id": h.cm.ID, "type": "comment", "status": "current",
			"title": "Re: " + h.page.Title,
			"space": map[string]any{"key": h.page.Space, "name": f.spaceName(h.page.Space)},
			"version": map[string]any{
				"number": 1, "when": h.cm.When,
				"by": map[string]any{"accountId": "acc-2", "displayName": "Bob Example"},
			},
			"_links": map[string]string{
				"webui": fmt.Sprintf("/spaces/%s/pages/%s?focusedCommentId=%s",
					h.page.Space, h.page.ID, h.cm.ID),
			},
		})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"results": results,
		"_links":  map[string]string{},
	})
}

func commentSpaceMatch(cql, space string) bool {
	if i := strings.Index(cql, `space="`); i >= 0 {
		rest := cql[i+len(`space="`):]
		end := strings.Index(rest, `"`)
		if end >= 0 && space != rest[:end] {
			return false
		}
	}
	if keys, ok := cqlSpaceInList(cql); ok && !containsString(keys, space) {
		return false
	}
	return true
}

// cqlSpaceInList parses the chunked `space IN ("A","B")` filter.
func cqlSpaceInList(cql string) ([]string, bool) {
	low := strings.ToLower(cql)
	i := strings.Index(low, "space in (")
	if i < 0 {
		return nil, false
	}
	rest := cql[i+len("space in ("):]
	end := strings.Index(rest, ")")
	if end < 0 {
		return nil, false
	}
	var keys []string
	for _, item := range strings.Split(rest[:end], ",") {
		keys = append(keys, strings.Trim(strings.TrimSpace(item), `"`))
	}
	return keys, true
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func commentWhenMatch(cql, when string) bool {
	i := strings.Index(cql, `lastModified >= "`)
	if i < 0 {
		return true
	}
	rest := cql[i+len(`lastModified >= "`):]
	end := strings.Index(rest, `"`)
	if end <= 0 {
		return true
	}
	return !pageWhenBeforeFloor(when, rest[:end])
}

func cqlMatch(cql string, p *confPage) bool {
	// Very small CQL interpreter for tests. Space keys arrive quoted
	// (space="AAA") since the always-quote fix for digit-leading keys.
	if i := strings.Index(cql, `space="`); i >= 0 {
		rest := cql[i+len(`space="`):]
		end := strings.Index(rest, `"`)
		if end >= 0 && p.Space != rest[:end] {
			return false
		}
	}
	if keys, ok := cqlSpaceInList(cql); ok && !containsString(keys, p.Space) {
		return false
	}
	if i := strings.Index(cql, `lastModified >= "`); i >= 0 {
		rest := cql[i+len(`lastModified >= "`):]
		end := strings.Index(rest, `"`)
		if end > 0 {
			floor := rest[:end] // "2006-01-02 15:04"
			// Compare page when (ISO) as date-time roughly: parse both loosely.
			if pageWhenBeforeFloor(p.When, floor) {
				return false
			}
		}
	}
	return true
}

func pageWhenBeforeFloor(when, floor string) bool {
	// floor: 2006-01-02 15:04  when: 2006-01-02T15:04:05.000Z
	wt, err1 := time.Parse(config.ISOMilli, when)
	if err1 != nil {
		wt, err1 = time.Parse(time.RFC3339, when)
	}
	ft, err2 := time.Parse("2006-01-02 15:04", floor)
	if err1 != nil || err2 != nil {
		return when < floor // string fallback
	}
	return wt.Before(ft)
}

func (f *confFixture) serveComments(w http.ResponseWriter, path string) {
	// /wiki/rest/api/content/{id}/child/comment
	trim := strings.TrimPrefix(path, "/wiki/rest/api/content/")
	id := strings.TrimSuffix(trim, "/child/comment")
	// Page-level comments
	if p := f.pages[id]; p != nil {
		var results []map[string]any
		for _, c := range p.Comments {
			results = append(results, confCommentJSON(c))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results, "size": len(results), "limit": 100})
		return
	}
	// Reply level: find comment by id
	for _, p := range f.pages {
		for _, c := range p.Comments {
			if c.ID == id {
				var results []map[string]any
				for _, r := range c.Replies {
					results = append(results, confCommentJSON(r))
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"results": results, "size": len(results), "limit": 100})
				return
			}
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}, "size": 0, "limit": 100})
}

// serveAttachments answers child/attachment for a page: 100 rows per page,
// the cursor in ?start= — the real endpoint's shape. With refuseAttachments
// set it answers 501 the way an origin with no such route does (issuetap).
func (f *confFixture) serveAttachments(w http.ResponseWriter, r *http.Request) {
	f.attachmentGETs.Add(1)
	if f.refuseAttachments.Load() {
		w.WriteHeader(http.StatusNotImplemented)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"errorCode": "unsupported_endpoint",
		})
		return
	}
	trim := strings.TrimPrefix(r.URL.Path, "/wiki/rest/api/content/")
	id := strings.TrimSuffix(trim, "/child/attachment")
	p := f.pages[id]
	start, _ := strconv.Atoi(r.URL.Query().Get("start"))
	var results []map[string]any
	if p != nil {
		for _, a := range p.Attachments {
			results = append(results, map[string]any{
				"id": a.ID, "title": a.Title,
				"version": map[string]any{
					"number": 1, "when": a.When,
					"by": map[string]any{"accountId": "acc-att", "displayName": "Grace Attach"},
				},
				"extensions": map[string]any{
					"mimeType": a.MimeType, "fileSize": a.FileSize,
				},
			})
		}
	}
	if start > 0 && start <= len(results) {
		results = results[start:]
	} else if start > len(results) {
		results = nil
	}
	if len(results) > 100 {
		results = results[:100]
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"results": results, "size": len(results), "limit": 100, "start": start,
	})
}

// searchChildrenAttachment renders the expand=children.attachment payload for
// one page hit from the fixture's own attachment data, truncated at
// searchAttachLimit (default 25, the measured Cloud shape) so a test can pin
// the truncated listing: size == limit. Nil when the request did not ask for
// the expansion or omitSearchChildren is set (issuetap). Called under the
// fixture lock.
func (f *confFixture) searchChildrenAttachment(r *http.Request, p *confPage) map[string]any {
	if f.omitSearchChildren || !strings.Contains(r.URL.Query().Get("expand"), "children.attachment") {
		return nil
	}
	limit := f.searchAttachLimit
	if limit <= 0 {
		limit = 25
	}
	atts := p.Attachments
	if len(atts) > limit {
		atts = atts[:limit]
	}
	results := make([]map[string]any, 0, len(atts))
	for _, a := range atts {
		results = append(results, map[string]any{"id": a.ID, "version": map[string]any{"number": max(a.Number, 1), "when": a.When}})
	}
	return map[string]any{"results": results, "start": 0, "limit": limit, "size": len(results)}
}

// searchChildrenComment renders the expand=children.comment payload for one
// page hit — top-level comment ids only, the shape the search returns (a
// reply lives under its parent's own child listing, not here). It honours
// the same searchAttachLimit knob as the attachment expansion, so one knob
// pins the truncated listing: size == limit. Nil when the request did not
// ask for the expansion or omitSearchChildren is set (issuetap). Called
// under the fixture lock.
func (f *confFixture) searchChildrenComment(r *http.Request, p *confPage) map[string]any {
	if f.omitSearchChildren || !strings.Contains(r.URL.Query().Get("expand"), "children.comment") {
		return nil
	}
	limit := f.searchAttachLimit
	if limit <= 0 {
		limit = 25
	}
	tops := p.Comments
	if len(tops) > limit {
		tops = tops[:limit]
	}
	results := make([]map[string]any, 0, len(tops))
	for _, c := range tops {
		results = append(results, map[string]any{"id": c.ID})
	}
	for _, id := range p.Ghosts {
		results = append(results, map[string]any{"id": id})
	}
	return map[string]any{"results": results, "start": 0, "limit": limit, "size": len(results)}
}

func confCommentJSON(c confComment) map[string]any {
	adf, _ := json.Marshal(map[string]any{
		"type": "doc", "version": 1,
		"content": []any{
			map[string]any{"type": "paragraph", "content": []any{
				map[string]any{"type": "text", "text": c.Text},
			}},
		},
	})
	return map[string]any{
		"id": c.ID, "type": "comment", "title": "Re:",
		"body": map[string]any{
			"atlas_doc_format": map[string]any{"value": string(adf), "representation": "atlas_doc_format"},
		},
		"version": map[string]any{
			"number": 1, "when": c.When,
			"by": map[string]any{"accountId": "acc-2", "displayName": "Bob Example"},
		},
	}
}

// bodyFetches returns the page ids whose bodies the fixture has served since
// the last resetCounters, in order. One entry = one GET /content/{id} = one
// full body+comments read of a page.
func (f *confFixture) bodyFetches() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.bodyGETs...)
}

// resetCounters clears the per-tick recorders so a test can measure exactly
// one sync tick.
func (f *confFixture) resetCounters() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bodyGETs = nil
	f.searches = nil
}

func (f *confFixture) spaceName(key string) string {
	for _, s := range f.spaces {
		if s["key"] == key {
			if n, ok := s["name"].(string); ok {
				return n
			}
		}
	}
	return key
}

func (f *confFixture) fullPage(p *confPage) map[string]any {
	results := make([]map[string]any, 0, len(p.Labels))
	for i, name := range p.Labels {
		results = append(results, map[string]any{
			"name": name, "prefix": "global", "id": fmt.Sprintf("%d", i+1),
		})
	}
	return map[string]any{
		"id": p.ID, "type": "page", "status": "current", "title": p.Title,
		"space": map[string]any{"key": p.Space, "name": f.spaceName(p.Space)},
		"version": map[string]any{
			"number": p.Version, "when": p.When,
			"by": map[string]any{"accountId": "acc-1", "displayName": "Ada Example"},
		},
		"body": map[string]any{
			"atlas_doc_format": map[string]any{"value": p.BodyADF, "representation": "atlas_doc_format"},
		},
		"ancestors": ancestorsJSON(p, false),
		"metadata": map[string]any{
			"labels": map[string]any{
				"results": results,
				"size":    len(results),
				"limit":   25,
				"start":   0,
			},
		},
	}
}

func confCfg(spaces []string) *config.Config {
	return &config.Config{
		Site:  "https://example.invalid",
		Email: "user@example.invalid",
		Token: "secret-token",
		Confluence: &config.ConfluenceConfig{
			Spaces: spaces,
		},
	}
}

func (m *mirror) raw(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite", "file:"+m.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestConfluenceFullSyncMapsPagesAndFTS(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	// Only AAA so we get 2 pages + 1 comment.
	cfg := confCfg([]string{"AAA"})

	res, err := RunConfluence(context.Background(), cfg, db.DB, Options{
		Full: true, ConfluenceClient: client,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched != 2 {
		t.Fatalf("fetched = %d, want 2", res.Fetched)
	}
	if !res.Full {
		t.Error("expected full sync")
	}

	raw := db.raw(t)
	var items, pages, comments int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM items WHERE kind = 'page'`).Scan(&items); err != nil {
		t.Fatal(err)
	}
	if err := raw.QueryRow(`SELECT COUNT(*) FROM pages`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if err := raw.QueryRow(`SELECT COUNT(*) FROM comments`).Scan(&comments); err != nil {
		t.Fatal(err)
	}
	if items != 2 || pages != 2 {
		t.Fatalf("items=%d pages=%d, want 2/2", items, pages)
	}
	if comments != 1 {
		t.Fatalf("comments = %d, want 1", comments)
	}

	// Korean prefix FTS over body.
	var hits int
	if err := raw.QueryRow(`
		SELECT COUNT(*) FROM items_fts f
		JOIN items it ON it.rowid = f.rowid
		WHERE items_fts MATCH '"로그인"*' AND it.kind = 'page'`).Scan(&hits); err != nil {
		t.Fatal(err)
	}
	if hits < 1 {
		t.Fatalf("FTS prefix 로그인* hits = %d, want >= 1", hits)
	}

	st, err := db.SyncState(context.Background(), ConfluenceSourceID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Watermark == "" {
		t.Error("watermark not set after full sync")
	}

	// Labels: API order was runbook,ops → stored alphabetically as ops,runbook.
	var labelsJSON string
	if err := raw.QueryRow(`SELECT labels FROM pages WHERE item_id = 'confluence:1001'`).Scan(&labelsJSON); err != nil {
		t.Fatal(err)
	}
	var labels []string
	if err := json.Unmarshal([]byte(labelsJSON), &labels); err != nil {
		t.Fatalf("labels JSON: %v (%s)", err, labelsJSON)
	}
	if len(labels) != 2 || labels[0] != "ops" || labels[1] != "runbook" {
		t.Errorf("page 1001 labels = %v, want [ops runbook] (sorted)", labels)
	}
	// Page without labels → empty JSON array.
	if err := raw.QueryRow(`SELECT labels FROM pages WHERE item_id = 'confluence:1002'`).Scan(&labelsJSON); err != nil {
		t.Fatal(err)
	}
	if labelsJSON != "[]" {
		t.Errorf("page 1002 labels = %q, want []", labelsJSON)
	}

	// Path ②: config listed spaces → names collected from page hits at batch commit.
	var spaceName string
	if err := raw.QueryRow(`SELECT name FROM spaces WHERE source_id = 'confluence' AND key = 'AAA'`).Scan(&spaceName); err != nil {
		t.Fatalf("spaces row for AAA: %v", err)
	}
	if spaceName != "Alpha" {
		t.Errorf("space AAA name = %q, want Alpha (from page hit Space.Name)", spaceName)
	}
	lites, err := db.PageLites(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range lites {
		if p.SpaceKey == "AAA" && p.SpaceName != "Alpha" {
			t.Errorf("PageLite %s SpaceName = %q, want Alpha", p.Key, p.SpaceName)
		}
		// GDK-25: the page's own version.by is the author. PageLite.AuthorID
		// (items.author_id) is what account-keyed reads filter on; a
		// producer regression that drops it leaves every page authorless on
		// those surfaces while the display-name Author still looks fine —
		// exactly the shape this line exists to catch.
		if p.AuthorID != "acc-1" {
			t.Errorf("PageLite %s AuthorID = %q, want acc-1 (version.by.accountId)", p.Key, p.AuthorID)
		}
	}
}

// TestConfluencePageAttachmentsListedAndPaged is the GDK-1541 listing test:
// a full pass lists every fetched page's attachments, follows the start
// cursor when the origin pages, and maps the REST v1 row onto the shared
// attachments table under the page's item id.
func TestConfluencePageAttachmentsListedAndPaged(t *testing.T) {
	f := newConfFixture(t)
	// Page 1001 carries 150 attachments — one full listing page plus a
	// remainder, so the cursor has to advance for all rows to arrive.
	atts := make([]confAttachment, 150)
	for i := range atts {
		atts[i] = confAttachment{
			ID: fmt.Sprintf("a%03d", i+1), Title: fmt.Sprintf("shot-%03d.png", i+1),
			MimeType: "image/png", FileSize: fmt.Sprintf("%d", 1000+i),
			When: "2026-08-01T12:00:00.000Z",
		}
	}
	// Keep one distinguishable row for the field mapping assertions.
	atts[0] = confAttachment{
		ID: "a001", Title: "login-trace.png", MimeType: "image/png",
		FileSize: "4242", When: "2026-08-01T12:00:00.000Z",
	}
	f.pages["1001"].Attachments = atts

	client := f.start()
	db := newMirror(t)
	if _, err := RunConfluence(context.Background(), confCfg([]string{"AAA"}), db.DB, Options{
		Full: true, ConfluenceClient: client,
	}); err != nil {
		t.Fatal(err)
	}

	raw := db.raw(t)
	var n int
	if err := raw.QueryRow(`
		SELECT COUNT(*) FROM attachments a
		JOIN items it ON it.id = a.item_id AND it.kind = 'page'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 150 {
		t.Fatalf("page attachment rows = %d, want 150 (the cursor did not advance)", n)
	}
	// Field mapping: the REST v1 row → the shared table's columns, under the
	// page's item id (the same table issue attachments ride, keyed apart by
	// item — the whole design).
	var ext, filename, mime string
	var size int64
	var author, createdAt, url string
	if err := raw.QueryRow(`
		SELECT a.external_id, a.filename, a.mime_type, a.size, a.author,
		       a.created_at, COALESCE(a.url, '')
		FROM attachments a WHERE a.id = 'confluence:a001'`).Scan(
		&ext, &filename, &mime, &size, &author, &createdAt, &url); err != nil {
		t.Fatal(err)
	}
	if ext != "a001" || filename != "login-trace.png" || mime != "image/png" || size != 4242 {
		t.Errorf("row = %q %q %q %d, want a001 login-trace.png image/png 4242", ext, filename, mime, size)
	}
	if author != "Grace Attach" {
		t.Errorf("author = %q, want the version.by display name", author)
	}
	if createdAt != "2026-08-01T12:00:00.000Z" {
		t.Errorf("created_at = %q, want version.when", createdAt)
	}
	if url != "" {
		t.Errorf("url = %q, want empty — the proxy builds the route from the id (GDK-1639)", url)
	}
	// A second pass with no changes keeps the rows (idempotent upsert, and
	// the unchanged-compare sees attachments).
	if _, err := RunConfluence(context.Background(), confCfg([]string{"AAA"}), db.DB, Options{
		ConfluenceClient: client,
	}); err != nil {
		t.Fatal(err)
	}
	if err := raw.QueryRow(`
		SELECT COUNT(*) FROM attachments a
		JOIN items it ON it.id = a.item_id AND it.kind = 'page'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 150 {
		t.Fatalf("page attachment rows after re-sync = %d, want 150", n)
	}
}

// TestConfluencePageAttachmentRefusal501IsLearnedOnce pins the issuetap
// degrade: an origin with no child/attachment route answers 501, the pass
// survives with pages intact, and one refusal stands for the whole pass —
// later pages skip the request (measured here at pool width 1, where the
// order is deterministic).
func TestConfluencePageAttachmentRefusal501IsLearnedOnce(t *testing.T) {
	f := newConfFixture(t)
	f.refuseAttachments.Store(true)
	client := f.start()
	db := newMirror(t)

	saved := FetchConcurrency
	FetchConcurrency = 1
	t.Cleanup(func() { FetchConcurrency = saved })

	var lines []string
	res, err := RunConfluence(context.Background(), confCfg([]string{"AAA"}), db.DB, Options{
		Full: true, ConfluenceClient: client,
		Log: func(line string) { lines = append(lines, line) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched != 2 {
		t.Fatalf("fetched = %d, want 2 — a missing attachment route must not fail the pass", res.Fetched)
	}

	var n int
	if err := db.raw(t).QueryRow(`SELECT COUNT(*) FROM attachments`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("attachment rows = %d, want 0", n)
	}
	// Learned once: the first page measured the refusal, the second skipped.
	if got := f.attachmentGETs.Load(); got != 1 {
		t.Fatalf("child/attachment requests = %d, want 1 (later pages skip)", got)
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "refused the page-attachment listing (501)") {
		t.Fatalf("no degrade summary line in:\n%s", joined)
	}
	if !strings.Contains(joined, "1 measured, 1 later pages skipped") {
		t.Fatalf("summary line does not report the measurement and the skip:\n%s", joined)
	}
}

// TestConfluenceSpacesFromListing is FAIL-first for path ①: empty config.spaces
// calls Spaces() and UpsertSpaces with key/name/kind/homepage from the listing.
func TestConfluenceSpacesFromListing(t *testing.T) {
	f := newConfFixture(t)
	// Opaque Cloud-style key with a human name — the point of the feature.
	f.spaces = []map[string]any{
		{"key": "3dvBrsa61dIo", "name": "Engineering", "type": "global",
			"homepage": map[string]any{"id": "9001"}},
		{"key": "~personal", "name": "Ada personal", "type": "personal"},
		// GDK-1302: Cloud added space types after global/personal. A team
		// space of type collaboration (or knowledge_base) is the team's wiki
		// too — only personal is out of the empty-config scope.
		{"key": "CT1", "name": "Collab team", "type": "collaboration",
			"homepage": map[string]any{"id": "9002"}},
	}
	f.pages = map[string]*confPage{
		"9001": {
			ID: "9001", Space: "3dvBrsa61dIo", Title: "Root",
			Version: 1, When: "2026-08-01T10:00:00.000Z",
			BodyADF: `{"type":"doc","version":1,"content":[]}`,
		},
		"9002": {
			ID: "9002", Space: "CT1", Title: "Collab root",
			Version: 1, When: "2026-08-01T10:00:00.000Z",
			BodyADF: `{"type":"doc","version":1,"content":[]}`,
		},
	}
	// CQL matcher only knows AAA/BBB — extend match for this key via space in / exact.
	client := f.start()
	db := newMirror(t)
	cfg := confCfg(nil) // empty → Spaces()

	res, err := RunConfluence(context.Background(), cfg, db.DB, Options{
		Full: true, ConfluenceClient: client,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched != 2 {
		t.Fatalf("fetched = %d, want 2 (global + collaboration space pages)", res.Fetched)
	}
	var collabKind string
	if err := db.raw(t).QueryRow(`SELECT kind FROM spaces WHERE source_id = 'confluence' AND key = 'CT1'`).Scan(&collabKind); err != nil {
		t.Fatalf("collaboration space row (GDK-1302): %v", err)
	}
	if collabKind != "collaboration" {
		t.Errorf("CT1 kind = %q, want collaboration", collabKind)
	}
	raw := db.raw(t)
	var name, kind, homepageID string
	if err := raw.QueryRow(`SELECT name, kind, homepage_id FROM spaces WHERE source_id = 'confluence' AND key = '3dvBrsa61dIo'`).Scan(&name, &kind, &homepageID); err != nil {
		t.Fatalf("spaces row: %v", err)
	}
	if name != "Engineering" || kind != "global" {
		t.Errorf("space = name=%q kind=%q, want Engineering/global", name, kind)
	}
	if homepageID != "9001" {
		t.Errorf("homepage_id = %q, want 9001", homepageID)
	}
	// Empty config = global page scope; personal space rows are pruned unless
	// the key is named in config.spaces (same rule as page fetch).
	var personalRows int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM spaces WHERE source_id = 'confluence' AND key = '~personal'`).Scan(&personalRows); err != nil {
		t.Fatal(err)
	}
	if personalRows != 0 {
		t.Errorf("personal space rows after empty-config prune = %d, want 0", personalRows)
	}
	pages, err := db.PageLites(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, p := range pages {
		names[p.SpaceName] = p.SpaceHomepageID
	}
	if len(pages) != 2 || names["Engineering"] != "9001" || names["Collab team"] != "9002" {
		t.Errorf("PageLites = %+v, want Engineering/9001 and Collab team/9002", pages)
	}
}

// TestConfluenceEmptyConfigSecondPassDoesNotBumpVersion is FAIL-first for the
// path-① insert/prune thrash: listing still contains a personal space, but a
// quiet second pass must not bump sync_state.version (that invalidates the
// client ETag every Watch cycle). The space watermark is walked past the only
// page so this assertion is not the C4 overlap rewrite.
func TestConfluenceEmptyConfigSecondPassDoesNotBumpVersion(t *testing.T) {
	f := newConfFixture(t)
	f.spaces = []map[string]any{
		{"key": "3dvBrsa61dIo", "name": "Engineering", "type": "global",
			"homepage": map[string]any{"id": "9001"}},
		{"key": "~personal", "name": "Ada personal", "type": "personal"},
	}
	f.pages = map[string]*confPage{
		"9001": {
			ID: "9001", Space: "3dvBrsa61dIo", Title: "Root",
			Version: 1, When: "2026-08-01T10:00:00.000Z",
			BodyADF: `{"type":"doc","version":1,"content":[]}`,
		},
	}
	client := f.start()
	db := newMirror(t)
	cfg := confCfg(nil)
	ctx := context.Background()

	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSpaceWatermark(ctx, ConfluenceSourceID, "3dvBrsa61dIo", "2026-08-01T12:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	st1, err := db.SyncState(ctx, ConfluenceSourceID)
	if err != nil {
		t.Fatal(err)
	}
	if st1.Version == 0 {
		t.Fatal("precondition: first pass must have moved version")
	}

	if _, err := RunConfluence(ctx, cfg, db.DB, Options{ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	st2, err := db.SyncState(ctx, ConfluenceSourceID)
	if err != nil {
		t.Fatal(err)
	}
	if st2.Version != st1.Version {
		t.Fatalf("second empty-config pass bumped version %d -> %d", st1.Version, st2.Version)
	}
}

// TestConfluenceSpacesFromConfigGET is FAIL-first for path ②: config lists
// spaces → per-space GET with expand=homepage stores homepage_id.
func TestConfluenceSpacesFromConfigGET(t *testing.T) {
	f := newConfFixture(t)
	f.spaces = []map[string]any{
		{"key": "AAA", "name": "Alpha", "type": "global",
			"homepage": map[string]any{"id": "1000"}},
		{"key": "BBB", "name": "Beta", "type": "global",
			"homepage": map[string]any{"id": "2000"}},
	}
	client := f.start()
	db := newMirror(t)
	cfg := confCfg([]string{"AAA", "BBB"})

	if _, err := RunConfluence(context.Background(), cfg, db.DB, Options{
		Full: true, ConfluenceClient: client,
	}); err != nil {
		t.Fatal(err)
	}
	raw := db.raw(t)
	for _, want := range []struct{ key, hp string }{
		{"AAA", "1000"},
		{"BBB", "2000"},
	} {
		var hp string
		if err := raw.QueryRow(`SELECT homepage_id FROM spaces WHERE source_id = 'confluence' AND key = ?`, want.key).Scan(&hp); err != nil {
			t.Fatalf("space %s: %v", want.key, err)
		}
		if hp != want.hp {
			t.Errorf("space %s homepage_id = %q, want %q", want.key, hp, want.hp)
		}
	}
}

// TestConfluenceSpaceGET404DoesNotFailSync: a missing/restricted space key
// is logged and skipped; the rest of the run still succeeds.
func TestConfluenceSpaceGET404DoesNotFailSync(t *testing.T) {
	f := newConfFixture(t)
	// Only AAA is in the mock listing; NOPE will 404 on single-space GET.
	f.spaces = []map[string]any{
		{"key": "AAA", "name": "Alpha", "type": "global",
			"homepage": map[string]any{"id": "1000"}},
	}
	// Restrict pages to AAA so BBB is not required.
	f.pages = map[string]*confPage{
		"1001": f.pages["1001"],
		"1002": f.pages["1002"],
	}
	client := f.start()
	db := newMirror(t)
	cfg := confCfg([]string{"AAA", "NOPE"})
	var logs []string
	res, err := RunConfluence(context.Background(), cfg, db.DB, Options{
		Full: true, ConfluenceClient: client,
		Log: func(line string) {
			logs = append(logs, line)
		},
	})
	if err != nil {
		t.Fatalf("sync failed on space 404: %v", err)
	}
	if res.Fetched < 1 {
		t.Fatalf("fetched = %d, want ≥ 1 (AAA pages still synced)", res.Fetched)
	}
	raw := db.raw(t)
	var hp string
	if err := raw.QueryRow(`SELECT homepage_id FROM spaces WHERE source_id = 'confluence' AND key = 'AAA'`).Scan(&hp); err != nil {
		t.Fatal(err)
	}
	if hp != "1000" {
		t.Errorf("AAA homepage_id = %q, want 1000", hp)
	}
	// NOPE must not have a spaces row from the failed GET.
	var n int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM spaces WHERE source_id = 'confluence' AND key = 'NOPE'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("NOPE spaces rows = %d, want 0", n)
	}
	logged := false
	for _, line := range logs {
		if strings.Contains(line, "NOPE") {
			logged = true
			break
		}
	}
	if !logged {
		t.Errorf("expected log mentioning NOPE, got %v", logs)
	}
}

func TestConfluenceIncrementalAdvancesWatermark(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	cfg := confCfg([]string{"AAA"})

	// First full.
	if _, err := RunConfluence(context.Background(), cfg, db.DB, Options{
		Full: true, ConfluenceClient: client,
	}); err != nil {
		t.Fatal(err)
	}
	st1, err := db.SyncState(context.Background(), ConfluenceSourceID)
	if err != nil {
		t.Fatal(err)
	}

	// Bump one page after the watermark.
	f.mu.Lock()
	f.pages["1001"].Version = 3
	f.pages["1001"].When = "2026-08-03T12:00:00.000Z"
	f.pages["1001"].BodyADF = `{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"updated body"}]}]}`
	f.mu.Unlock()

	res, err := RunConfluence(context.Background(), cfg, db.DB, Options{
		ConfluenceClient: client,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Full {
		t.Error("second run must be incremental")
	}
	if res.Fetched < 1 {
		t.Fatalf("incremental fetched = %d, want >= 1", res.Fetched)
	}
	st2, err := db.SyncState(context.Background(), ConfluenceSourceID)
	if err != nil {
		t.Fatal(err)
	}
	if st2.Watermark <= st1.Watermark {
		t.Fatalf("watermark did not advance: %q -> %q", st1.Watermark, st2.Watermark)
	}

	raw := db.raw(t)
	var body string
	if err := raw.QueryRow(`SELECT body_text FROM items WHERE key = '1001'`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "updated body") {
		t.Errorf("body not updated: %q", body)
	}
}

// TestConfluenceCommentsOnlyPassWithoutPageTouch is FAIL-first for C2: a new
// comment whose page lastModified did not move must still land in the mirror.
// Decision 0006's comments-only pass; cost cap is one type=comment CQL per
// incremental space (not a full-space refetch).
func TestConfluenceCommentsOnlyPassWithoutPageTouch(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	cfg := confCfg([]string{"AAA"})

	if _, err := RunConfluence(context.Background(), cfg, db.DB, Options{
		Full: true, ConfluenceClient: client,
	}); err != nil {
		t.Fatal(err)
	}
	raw := db.raw(t)
	var before int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM comments WHERE item_id = 'confluence:1001'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if before != 1 {
		t.Fatalf("comments before = %d, want 1", before)
	}

	// Page version/when stay put. Only a new comment appears.
	f.mu.Lock()
	f.pages["1001"].Comments = append(f.pages["1001"].Comments, confComment{
		ID: "c1001c", Text: "comment without page edit", When: "2026-08-10T09:00:00.000Z",
	})
	f.mu.Unlock()

	var logs []string
	if _, err := RunConfluence(context.Background(), cfg, db.DB, Options{
		ConfluenceClient: client,
		Log:              func(line string) { logs = append(logs, line) },
	}); err != nil {
		t.Fatal(err)
	}

	var after int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM comments WHERE item_id = 'confluence:1001'`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != 2 {
		t.Fatalf("C2: comments after = %d, want 2 (comment-only pass missed)", after)
	}
	var body string
	if err := raw.QueryRow(`SELECT body_text FROM comments WHERE id = 'confluence:c1001c'`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "comment without page edit") {
		t.Errorf("new comment body = %q", body)
	}

	// Cost cap: incremental AAA must issue a type=comment CQL (one extra
	// search, not one GET per page in the space).
	var commentCQL int
	for _, cql := range f.searches {
		if strings.Contains(cql, `space="AAA"`) && strings.Contains(cql, "type=comment") {
			commentCQL++
		}
	}
	if commentCQL != 1 {
		t.Errorf("C2: type=comment CQL count = %d, want 1; searches=%v", commentCQL, f.searches)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "comments-only") {
		t.Errorf("C2: missing comments-only count log, got %v", logs)
	}
}

func TestConfluenceCommentOnlyChange(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	cfg := confCfg([]string{"AAA"})

	if _, err := RunConfluence(context.Background(), cfg, db.DB, Options{
		Full: true, ConfluenceClient: client,
	}); err != nil {
		t.Fatal(err)
	}
	raw := db.raw(t)
	var before int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM comments WHERE item_id = 'confluence:1001'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if before != 1 {
		t.Fatalf("comments before = %d, want 1", before)
	}

	// Same version on the page, one more comment. Nudge lastModified so the
	// incremental CQL hit includes the page; sync re-fetches comments even
	// when version is unchanged (comments do not bump page version).
	f.mu.Lock()
	f.pages["1001"].When = "2026-08-04T08:00:00.000Z"
	f.pages["1001"].Comments = append(f.pages["1001"].Comments, confComment{
		ID: "c1001b", Text: "new comment only", When: "2026-08-04T08:01:00.000Z",
	})
	f.mu.Unlock()

	res, err := RunConfluence(context.Background(), cfg, db.DB, Options{
		ConfluenceClient: client,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fetched < 1 {
		t.Fatalf("fetched = %d", res.Fetched)
	}

	var after int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM comments WHERE item_id = 'confluence:1001'`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != 2 {
		t.Fatalf("comments after = %d, want 2", after)
	}
	var body string
	if err := raw.QueryRow(`SELECT body_text FROM comments WHERE id = 'confluence:c1001b'`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "new comment only") {
		t.Errorf("new comment body = %q", body)
	}
}

func TestConfluence429ThenSucceeds(t *testing.T) {
	f := newConfFixture(t)
	f.rateLimitOnce.Store(true)
	client := f.start()
	db := newMirror(t)
	// Empty spaces → Spaces() which hits 429 once.
	cfg := confCfg(nil)

	res, err := RunConfluence(context.Background(), cfg, db.DB, Options{
		Full: true, ConfluenceClient: client,
	})
	if err != nil {
		t.Fatal(err)
	}
	// All three pages across AAA+BBB.
	if res.Fetched != 3 {
		t.Fatalf("fetched = %d, want 3 after 429 retry", res.Fetched)
	}
}

// TestConfluenceRunFlushesAPIUsage: RunConfluence drains the client's TakeUsage
// into store.api_usage the same way Run does for Jira (shared FlushAPIUsage).
func TestConfluenceRunFlushesAPIUsage(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	cfg := confCfg([]string{"AAA"})

	if _, err := RunConfluence(context.Background(), cfg, db.DB, Options{
		Full: true, ConfluenceClient: client,
	}); err != nil {
		t.Fatal(err)
	}
	days, err := db.APIUsage(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 1 {
		t.Fatalf("api_usage rows = %d, want 1", len(days))
	}
	if days[0].Requests < 1 {
		t.Errorf("requests = %d, want at least the search/page calls", days[0].Requests)
	}
	if u := client.Usage(); u.Requests != 0 {
		t.Errorf("client still holds %d requests after flush", u.Requests)
	}
}

// TestConfluenceSyncRunKindReconcileSuffix: a full pass compares page IDs as
// well as pruning out-of-scope spaces, so it records "full+reconcile".
func TestConfluenceSyncRunKindReconcileSuffix(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	cfg := confCfg([]string{"AAA"})

	if _, err := RunConfluence(context.Background(), cfg, db.DB, Options{
		Full: true, ConfluenceClient: client,
	}); err != nil {
		t.Fatal(err)
	}
	runs, err := db.SyncRuns(context.Background(), ConfluenceSourceID, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) < 1 {
		t.Fatal("expected a SyncRun after confluence full")
	}
	if runs[0].Kind != "full+reconcile" {
		t.Fatalf("confluence full kind = %q, want full+reconcile", runs[0].Kind)
	}
}

// TestConfluenceIncrementalPerSpaceCQL: AAA has a watermark → lastModified
// floor; BBB has none → full-backfill CQL (no lastModified). No space-in chunks.
// TestConfluenceIncrementalChunksSpaces is the GDK-1074 cost contract: many
// incremental spaces share ONE type=page and ONE type=comment CQL round trip
// (per-space CQL made a quiet 80-space tick 160 sequential round trips, 105 s
// measured). Quiet members advance to the chunk max so their old floors never
// drag the window wider. FAIL-first: the per-space code issued 4 searches here
// and left BBB's watermark at its old floor.
func TestConfluenceIncrementalChunksSpaces(t *testing.T) {
	f := newConfFixture(t)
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
		{Key: "BBB", Name: "Beta", Kind: "global"},
	}); err != nil {
		t.Fatal(err)
	}
	// Both incremental. BBB's floor (the chunk's oldest → the CQL floor)
	// already covers its one page (2001 @ 2026-07-15), so BBB sees no hits of
	// its own — the quiet member.
	if err := db.SetSpaceWatermark(ctx, ConfluenceSourceID, "AAA", "2026-07-25T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSpaceWatermark(ctx, ConfluenceSourceID, "BBB", "2026-07-20T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}

	if _, err := RunConfluence(ctx, confCfg([]string{"AAA", "BBB"}), db.DB, Options{
		ConfluenceClient: client,
	}); err != nil {
		t.Fatal(err)
	}

	var pageCQL, commentCQL string
	pageCalls, commentCalls := 0, 0
	for _, cql := range f.searches {
		if strings.Contains(cql, "type=comment") {
			commentCalls++
			commentCQL = cql
		} else {
			pageCalls++
			pageCQL = cql
		}
	}
	if pageCalls != 1 || commentCalls != 1 {
		t.Fatalf("searches = %d page + %d comment, want 1 + 1 (one chunk): %v",
			pageCalls, commentCalls, f.searches)
	}
	for _, cql := range []string{pageCQL, commentCQL} {
		if !strings.Contains(cql, `space IN ("AAA","BBB")`) && !strings.Contains(cql, `space IN ("BBB","AAA")`) {
			t.Errorf("CQL %q lacks the chunked space IN filter", cql)
		}
	}
	// Chunk floor = oldest member floor (BBB's).
	wantFloor := cqlTime("2026-07-20T00:00:00.000Z")
	if !strings.Contains(pageCQL, `lastModified >= "`+wantFloor+`"`) {
		t.Errorf("page CQL = %q, want chunk floor %q", pageCQL, wantFloor)
	}

	// Quiet-member advance: BBB saw no hits of its own, but the chunk observed
	// AAA's newest stamp — both members must land there, or BBB's old floor
	// drags every future window back to July.
	wms, err := db.ConfluenceSpaceWatermarks(ctx, ConfluenceSourceID)
	if err != nil {
		t.Fatal(err)
	}
	if wms["AAA"] != wms["BBB"] {
		t.Errorf("watermarks diverge: AAA=%q BBB=%q, want both at the chunk max", wms["AAA"], wms["BBB"])
	}
	if jira.ISOTime(wms["BBB"]) <= jira.ISOTime("2026-07-20T00:00:00.000Z") {
		t.Errorf("BBB watermark = %q, want advanced past its old floor", wms["BBB"])
	}
}

// TestConfluenceCommentInOverlapWindowReadsNoBody: a comment whose stamp IS
// the watermark re-enters the CQL window on every tick (cqlTime's 5-minute
// overlap; the watermark can never advance past it). The mirror already holds
// it at that exact stamp, so a quiet tick must read zero container bodies.
// FAIL-first: before the comment-stamp gate the container page body was
// re-read on every such tick, forever (measured live: the oss workspace
// re-read 1 body per tick; GDK-1074's site re-read 14).
func TestConfluenceCommentInOverlapWindowReadsNoBody(t *testing.T) {
	f := newConfFixture(t)
	// Make the comment the newest stamp in AAA so it pins the window.
	f.pages["1001"].Comments[0].When = "2026-08-02T09:30:00.000Z"
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	if err := db.UpsertSource(ctx, store.Source{ID: ConfluenceSourceID, Kind: "confluence", BaseURL: client.BaseURL()}); err != nil {
		t.Fatal(err)
	}

	cfg := confCfg([]string{"AAA"})
	// First pass: full backfill mirrors the page and its comment.
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	// Second pass: incremental. The comment hits (inside the overlap window)
	// but the mirror holds it at this stamp — no container body read.
	f.resetCounters()
	res, err := RunConfluence(ctx, cfg, db.DB, Options{ConfluenceClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if res.PageBodies != 0 {
		t.Errorf("quiet tick read %d page bodies (fetches: %v), want 0", res.PageBodies, f.bodyFetches())
	}
	if got := f.bodyFetches(); len(got) != 0 {
		t.Errorf("quiet tick fetched %v, want none", got)
	}

	// An actually-new comment still reaches the mirror through the container.
	f.pages["1001"].Comments = append(f.pages["1001"].Comments, confComment{
		ID: "c1002", Text: "new voice", When: "2026-08-02T10:00:00.000Z",
	})
	f.resetCounters()
	res, err = RunConfluence(ctx, cfg, db.DB, Options{ConfluenceClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if res.PageBodies != 1 {
		t.Errorf("new comment tick read %d bodies, want 1 (its container)", res.PageBodies)
	}
	var n int
	if err := db.raw(t).QueryRow(`SELECT count(*) FROM comments WHERE external_id = 'c1002'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("new comment not mirrored (rows=%d)", n)
	}
}

// TestConfluenceChunkBoundarySplits: more spaces than the chunk size split
// into several chunks, and a later chunk's failure leaves the earlier chunk's
// watermarks advanced (chunk-level isolation).
func TestConfluenceChunkBoundarySplits(t *testing.T) {
	old := confluenceChunkSize
	confluenceChunkSize = 1
	t.Cleanup(func() { confluenceChunkSize = old })

	f := newConfFixture(t)
	// Chunks run newest floor first: AAA (newer floor) then BBB. Fail BBB's.
	f.failIfCQLContains = `space="BBB"`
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
		{Key: "BBB", Name: "Beta", Kind: "global"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSpaceWatermark(ctx, ConfluenceSourceID, "AAA", "2026-06-01T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSpaceWatermark(ctx, ConfluenceSourceID, "BBB", "2026-05-01T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}

	_, err := RunConfluence(ctx, confCfg([]string{"AAA", "BBB"}), db.DB, Options{
		ConfluenceClient: client,
	})
	if err == nil {
		t.Fatal("expected BBB chunk to fail the pass")
	}
	wms, err := db.ConfluenceSpaceWatermarks(ctx, ConfluenceSourceID)
	if err != nil {
		t.Fatal(err)
	}
	if wms["AAA"] == "" || wms["AAA"] == "2026-06-01T00:00:00.000Z" {
		t.Errorf("AAA watermark not advanced by its own successful chunk: %q", wms["AAA"])
	}
	if wms["BBB"] != "2026-05-01T00:00:00.000Z" {
		t.Errorf("BBB watermark = %q, want its old floor (failed chunk must not move members)", wms["BBB"])
	}
}

// TestConfluenceIncrementalSingleSpaceCQL: a single-member chunk keeps the
// legacy space="KEY" form (older issuetap servers — built-in wikis in
// released binaries, paired home serves — parse only that form), and a
// backfill space still gets its own floor-less full pass with no
// comments-only CQL.
func TestConfluenceIncrementalSingleSpaceCQL(t *testing.T) {
	f := newConfFixture(t)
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
		{Key: "BBB", Name: "Beta", Kind: "global"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSpaceWatermark(ctx, ConfluenceSourceID, "AAA", "2026-01-01T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}

	var logs []string
	if _, err := RunConfluence(ctx, confCfg([]string{"AAA", "BBB"}), db.DB, Options{
		ConfluenceClient: client,
		Log:              func(line string) { logs = append(logs, line) },
	}); err != nil {
		t.Fatal(err)
	}

	var aaaPage, bbbPage, aaaComment, bbbComment string
	pageCalls, commentCalls := 0, 0
	for _, cql := range f.searches {
		if strings.Contains(strings.ToLower(cql), "space in (") {
			t.Errorf("single-member chunk must keep the legacy space= form, got: %s", cql)
		}
		switch {
		case strings.Contains(cql, "type=comment"):
			commentCalls++
			if strings.Contains(cql, `space="AAA"`) {
				aaaComment = cql
			}
			if strings.Contains(cql, `space="BBB"`) {
				bbbComment = cql
			}
		case strings.Contains(cql, "type=page"):
			pageCalls++
			if strings.Contains(cql, `space="AAA"`) {
				aaaPage = cql
			}
			if strings.Contains(cql, `space="BBB"`) {
				bbbPage = cql
			}
		}
	}
	if pageCalls != 2 {
		t.Errorf("type=page SearchPages = %d, want 2 (one per space); searches=%v", pageCalls, f.searches)
	}
	if aaaPage == "" || bbbPage == "" {
		t.Fatalf("missing per-space page CQL: searches=%v", f.searches)
	}
	wantFloor := cqlTime("2026-01-01T00:00:00.000Z")
	if !strings.Contains(aaaPage, `lastModified >= "`+wantFloor+`"`) {
		t.Errorf("AAA page CQL = %q, want lastModified >= %q", aaaPage, wantFloor)
	}
	if strings.Contains(bbbPage, "lastModified") {
		t.Errorf("BBB page CQL = %q, want full-backfill (no lastModified)", bbbPage)
	}
	// Incremental AAA also runs one comments-only CQL; backfill BBB must not.
	if commentCalls != 1 || aaaComment == "" {
		t.Errorf("comments-only CQL: count=%d aaa=%q searches=%v", commentCalls, aaaComment, f.searches)
	}
	if bbbComment != "" {
		t.Errorf("BBB backfill must not issue type=comment CQL: %s", bbbComment)
	}
	if aaaComment != "" && !strings.Contains(aaaComment, `lastModified >= "`+wantFloor+`"`) {
		t.Errorf("AAA comment CQL = %q, want same floor %q", aaaComment, wantFloor)
	}

	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "confluence: 1 spaces floor=") {
		t.Errorf("missing chunk floor log, got %v", logs)
	}
	if !strings.Contains(joined, "confluence: space BBB floor=full-backfill") {
		t.Errorf("missing BBB full-backfill log, got %v", logs)
	}
}

// TestConfluenceSpaceWatermarkIsolation: A succeeds, B's SearchPages fails.
// A's per-space watermark advances; B stays empty; the next run still
// full-backfills B (global watermark must not become B's floor).
func TestConfluenceSpaceWatermarkIsolation(t *testing.T) {
	f := newConfFixture(t)
	f.failIfCQLContains = `space="BBB"`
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
		{Key: "BBB", Name: "Beta", Kind: "global"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSpaceWatermark(ctx, ConfluenceSourceID, "AAA", "2026-01-01T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}

	_, err := RunConfluence(ctx, confCfg([]string{"AAA", "BBB"}), db.DB, Options{
		ConfluenceClient: client,
	})
	if err == nil {
		t.Fatal("expected BBB search to fail the pass")
	}

	wms, err := db.ConfluenceSpaceWatermarks(ctx, ConfluenceSourceID)
	if err != nil {
		t.Fatal(err)
	}
	if wms["AAA"] == "" || wms["AAA"] == "2026-01-01T00:00:00.000Z" {
		t.Errorf("AAA watermark not advanced after success: %q", wms["AAA"])
	}
	if wms["BBB"] != "" {
		t.Errorf("BBB watermark = %q, want empty (failed space must stay unset)", wms["BBB"])
	}

	f.failIfCQLContains = ""
	f.searches = nil
	if _, err := RunConfluence(ctx, confCfg([]string{"AAA", "BBB"}), db.DB, Options{
		ConfluenceClient: client,
	}); err != nil {
		t.Fatal(err)
	}
	var bbb string
	for _, cql := range f.searches {
		if strings.Contains(cql, `space="BBB"`) {
			bbb = cql
		}
	}
	if bbb == "" {
		t.Fatalf("second run issued no BBB CQL: %v", f.searches)
	}
	if strings.Contains(bbb, "lastModified") {
		t.Errorf("second-run BBB CQL = %q; global/A watermark leaked into B's floor", bbb)
	}
}

// TestConfluenceSyncPrunesOutOfScopeSpaces: config AAA only, mirror already
// holds AAA+BBB+CCC pages → after a pass only AAA remains.
func TestConfluenceSyncPrunesOutOfScopeSpaces(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	adf := json.RawMessage(`{"type":"doc","version":1,"content":[]}`)
	if err := db.UpsertSource(ctx, store.Source{ID: ConfluenceSourceID, Kind: "confluence", BaseURL: client.BaseURL()}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertPages(ctx, []store.PageRecord{
		{
			Item: store.Item{
				ID: "confluence:a1", SourceID: ConfluenceSourceID, Kind: "page",
				ExternalID: "a1", Key: "a1", Title: "A page", BodyText: "a",
				CreatedAt: "2026-01-01T00:00:00.000Z", UpdatedAt: "2026-01-01T00:00:00.000Z",
			},
			Page: store.Page{SpaceKey: "AAA", Version: 1, Status: "current", BodyADF: adf},
		},
		{
			Item: store.Item{
				ID: "confluence:b1", SourceID: ConfluenceSourceID, Kind: "page",
				ExternalID: "b1", Key: "b1", Title: "B page", BodyText: "b",
				CreatedAt: "2026-01-01T00:00:00.000Z", UpdatedAt: "2026-01-01T00:00:00.000Z",
			},
			Page: store.Page{SpaceKey: "BBB", Version: 1, Status: "current", BodyADF: adf},
		},
		{
			Item: store.Item{
				ID: "confluence:c1", SourceID: ConfluenceSourceID, Kind: "page",
				ExternalID: "c1", Key: "c1", Title: "C page", BodyText: "c",
				CreatedAt: "2026-01-01T00:00:00.000Z", UpdatedAt: "2026-01-01T00:00:00.000Z",
			},
			Page: store.Page{SpaceKey: "CCC", Version: 1, Status: "current", BodyADF: adf},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertSpaces(ctx, ConfluenceSourceID, []store.SpaceRow{
		{Key: "AAA", Name: "Alpha", Kind: "global"},
		{Key: "BBB", Name: "Beta", Kind: "global"},
		{Key: "CCC", Name: "Gamma", Kind: "global"},
	}); err != nil {
		t.Fatal(err)
	}

	var logs []string
	res, err := RunConfluence(ctx, confCfg([]string{"AAA"}), db.DB, Options{
		Full: true, ConfluenceClient: client,
		Log: func(line string) { logs = append(logs, line) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted < 2 {
		t.Fatalf("Deleted = %d, want ≥ 2 (BBB+CCC)", res.Deleted)
	}

	raw := db.raw(t)
	rows, err := raw.Query(`SELECT space_key, COUNT(*) FROM pages GROUP BY space_key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			t.Fatal(err)
		}
		got[k] = n
	}
	if len(got) != 1 || got["AAA"] < 1 {
		t.Errorf("pages by space = %v, want only AAA", got)
	}

	wrows, err := raw.Query(`SELECT key, watermark FROM spaces WHERE source_id = 'confluence' ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	defer wrows.Close()
	var keys []string
	for wrows.Next() {
		var k string
		var wm sql.NullString
		if err := wrows.Scan(&k, &wm); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k)
		if k == "AAA" && (!wm.Valid || wm.String == "") {
			t.Error("AAA watermark empty after full pass")
		}
	}
	if len(keys) != 1 || keys[0] != "AAA" {
		t.Errorf("spaces keys = %v, want [AAA]", keys)
	}

	prunedLog := false
	for _, line := range logs {
		if strings.Contains(line, "confluence: pruned") && strings.Contains(line, "AAA") {
			prunedLog = true
		}
	}
	if !prunedLog {
		t.Errorf("missing prune log, got %v", logs)
	}
}

func TestConfluenceFullSyncDeletesPageGoneFromSameSpace(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	cfg := confCfg([]string{"AAA"})
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	delete(f.pages, "1002")
	f.mu.Unlock()
	res, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 {
		t.Fatalf("deleted = %d, want 1", res.Deleted)
	}
	pages, err := db.PageLites(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 1 || pages[0].Key != "1001" {
		t.Fatalf("pages after deletion = %+v, want only 1001", pages)
	}
	gone, err := db.DeletedKeysSince(ctx, "", store.TombstoneWiki)
	if err != nil {
		t.Fatal(err)
	}
	if len(gone) != 1 || gone[0] != "1002" {
		t.Fatalf("deletion tombstones = %v, want [1002]", gone)
	}
}

func TestConfluenceScheduledReconcileConfirmsOnlyMissingPage(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	cfg := confCfg([]string{"AAA"})
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	delete(f.pages, "1002")
	f.mu.Unlock()
	f.resetCounters()
	if res, err := RunConfluence(ctx, cfg, db.DB, Options{ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	} else if res.Deleted != 0 {
		t.Fatalf("ordinary incremental deleted %d pages, want 0", res.Deleted)
	}
	res, err := RunConfluence(ctx, cfg, db.DB, Options{Reconcile: true, ConfluenceClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 {
		t.Fatalf("reconcile deleted %d pages, want 1", res.Deleted)
	}
	if got := f.bodyFetches(); len(got) != 1 || got[0] != "1002" {
		t.Fatalf("reconcile should confirm only the missing candidate, got body requests %v", got)
	}
}

// TestConfluenceReconcileConfirmVerdicts pins how the reconcile confirm GET
// sorts a failed candidate (classifyReconcileConfirm, GDK-1887): one bad
// candidate must cost only itself. An undecidable 4xx keeps the row and lets
// the pass continue; a dead credential, a throttle or a server error still
// fails the pass loudly, and so does a 410, a removed route (GDK-2129).
// A wire 403 keeps only its candidate while other deletions still complete.
func TestConfluenceReconcileConfirmVerdicts(t *testing.T) {
	ctx := context.Background()
	// prepare mirrors AAA once — 1001, 1002 and, when extra is set, one more
	// page — then removes 1002 (and extra) from the fixture so the next
	// reconcile pass has to confirm them by direct GET.
	prepare := func(t *testing.T, extra string) (*confFixture, *confluence.Client, *mirror, *config.Config) {
		t.Helper()
		f := newConfFixture(t)
		if extra != "" {
			f.pages[extra] = &confPage{ID: extra, Space: "AAA", Title: "Extra AAA page", Version: 1,
				When: "2026-08-10T09:00:00.000Z", BodyADF: confADF("extra aaa")}
		}
		client := f.start()
		db := newMirror(t)
		cfg := confCfg([]string{"AAA"})
		if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		delete(f.pages, "1002")
		if extra != "" {
			delete(f.pages, extra)
		}
		f.mu.Unlock()
		return f, client, db, cfg
	}
	// injectStatus points the fixture's body-status override at the given
	// ids before the reconcile pass runs.
	injectStatus := func(f *confFixture, ids map[string]int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.bodyStatus == nil {
			f.bodyStatus = map[string]int{}
		}
		for id, code := range ids {
			f.bodyStatus[id] = code
		}
	}
	// mirrored reports whether the mirror still holds a page key.
	mirrored := func(t *testing.T, db *mirror, key string) bool {
		t.Helper()
		pages, err := db.PageLites(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pages {
			if p.Key == key {
				return true
			}
		}
		return false
	}
	tombstoned := func(t *testing.T, db *mirror, key string) bool {
		t.Helper()
		gone, err := db.DeletedKeysSince(ctx, "", store.TombstoneWiki)
		if err != nil {
			t.Fatal(err)
		}
		return containsString(gone, key)
	}

	t.Run("undecidable 400 keeps the candidate and the pass", func(t *testing.T) {
		f, client, db, cfg := prepare(t, "")
		injectStatus(f, map[string]int{"1002": http.StatusBadRequest})
		var logs []string
		res, err := RunConfluence(ctx, cfg, db.DB, Options{Reconcile: true, ConfluenceClient: client,
			Log: func(line string) { logs = append(logs, line) }})
		if err != nil {
			t.Fatalf("one 400 candidate must not fail the pass: %v", err)
		}
		if res.Deleted != 0 {
			t.Fatalf("deleted = %d, want 0 (undecidable is not gone)", res.Deleted)
		}
		if !mirrored(t, db, "1002") {
			t.Fatal("undecidable candidate must keep its mirror row")
		}
		if tombstoned(t, db, "1002") {
			t.Fatal("undecidable candidate must not leave a tombstone")
		}
		// The debugging layer: the pass names what it could not confirm, the
		// same way the scan names its refetch reasons.
		want := "confluence: reconcile kept 1 candidate(s) it could not confirm: 1002=400"
		if !containsString(logs, want) {
			t.Errorf("log lines have no %q:\n%s", want, strings.Join(logs, "\n"))
		}
	})

	t.Run("400 candidate does not cost the 404 one", func(t *testing.T) {
		// The defect's heart: two candidates go missing, one answers 400 and
		// one 404 — the pass must still delete the 404 one.
		f, client, db, cfg := prepare(t, "1003")
		injectStatus(f, map[string]int{"1002": http.StatusBadRequest})
		res, err := RunConfluence(ctx, cfg, db.DB, Options{Reconcile: true, ConfluenceClient: client})
		if err != nil {
			t.Fatalf("one 400 candidate must not fail the pass: %v", err)
		}
		if res.Deleted != 1 {
			t.Fatalf("deleted = %d, want 1 (the 404 candidate is gone)", res.Deleted)
		}
		if !tombstoned(t, db, "1003") {
			t.Fatal("the 404 candidate must leave a tombstone")
		}
		if !mirrored(t, db, "1002") {
			t.Fatal("the 400 candidate must keep its mirror row")
		}
		if tombstoned(t, db, "1002") {
			t.Fatal("the 400 candidate must not leave a tombstone")
		}
	})

	// 2026-12-23 GDK-2129: this row used to read "gone like 404". Measured on
	// Cloud, a missing page is a 404 and 410 is what a removed API route
	// answers for every id, so the old reading deleted live pages.
	t.Run("410 is a removed route, not a deleted page", func(t *testing.T) {
		f, client, db, cfg := prepare(t, "")
		injectStatus(f, map[string]int{"1002": http.StatusGone})
		res, err := RunConfluence(ctx, cfg, db.DB, Options{Reconcile: true, ConfluenceClient: client})
		if err == nil {
			t.Fatalf("a removed route must fail the pass; it deleted %d pages", res.Deleted)
		}
		if !mirrored(t, db, "1002") || tombstoned(t, db, "1002") {
			t.Fatal("the 410 candidate must keep its mirror row")
		}
	})

	t.Run("500 fails the pass and keeps the mirror", func(t *testing.T) {
		f, client, db, cfg := prepare(t, "")
		injectStatus(f, map[string]int{"1002": http.StatusInternalServerError})
		if _, err := RunConfluence(ctx, cfg, db.DB, Options{Reconcile: true, ConfluenceClient: client}); err == nil {
			t.Fatal("server error on the confirm GET must fail the pass")
		}
		if !mirrored(t, db, "1002") || tombstoned(t, db, "1002") {
			t.Fatal("failed pass must leave the mirror unchanged")
		}
	})

	t.Run("401 fails the pass as a rejected credential", func(t *testing.T) {
		f, client, db, cfg := prepare(t, "")
		injectStatus(f, map[string]int{"1002": http.StatusUnauthorized})
		_, err := RunConfluence(ctx, cfg, db.DB, Options{Reconcile: true, ConfluenceClient: client})
		if err == nil {
			t.Fatal("401 on the confirm GET must fail the pass")
		}
		if !IsRejectedCredential(err) {
			t.Fatalf("401 must surface as a rejected credential, got %v", err)
		}
		if !mirrored(t, db, "1002") || tombstoned(t, db, "1002") {
			t.Fatal("failed pass must leave the mirror unchanged")
		}
	})

	t.Run("403 keeps the candidate without blocking a 404 deletion", func(t *testing.T) {
		f, client, db, cfg := prepare(t, "1003")
		injectStatus(f, map[string]int{"1002": http.StatusForbidden})
		previous, err := db.SyncState(ctx, ConfluenceSourceID)
		if err != nil {
			t.Fatal(err)
		}
		var logs []string
		res, err := RunConfluence(ctx, cfg, db.DB, Options{Reconcile: true, ConfluenceClient: client,
			Log: func(line string) { logs = append(logs, line) }})
		if err != nil {
			t.Fatalf("403 on one confirm GET must not fail the pass: %v", err)
		}
		if res.Deleted != 1 || !tombstoned(t, db, "1003") || mirrored(t, db, "1003") {
			t.Fatalf("403 blocked the other candidate's 404 deletion: deleted = %d", res.Deleted)
		}
		if !mirrored(t, db, "1002") || tombstoned(t, db, "1002") {
			t.Fatal("403 candidate must keep its mirror row without a tombstone")
		}
		if !containsString(logs, "confluence: reconcile kept 1 candidate(s) it could not confirm: 1002=403") {
			t.Fatalf("skipped 403 must be logged with its status: %v", logs)
		}
		state, err := db.SyncState(ctx, ConfluenceSourceID)
		if err != nil {
			t.Fatal(err)
		}
		if state.LastError != nil || state.SyncCount <= previous.SyncCount || state.SyncedAt == nil {
			t.Fatalf("reconcile must finish successfully: %+v", state)
		}
	})
}

// TestClassifyReconcileConfirm pins every rule of the confirm classifier,
// including wrapping: the wire shape is fmt.Errorf-wrapped (confluence
// client call), so errors.As must see through it. A wire 403 carries both
// its HTTP status and the auth identity; only the status makes it skippable.
func TestClassifyReconcileConfirm(t *testing.T) {
	wrapAPI := func(status int) error {
		return fmt.Errorf("GET /rest/api/content/1002?expand=…: %w",
			&confluence.APIError{Status: status, Body: "injected"})
	}
	cases := []struct {
		name string
		err  error
		want confirmVerdict
	}{
		{"nil", nil, confirmCheckPage},
		{"canceled", context.Canceled, confirmAbort},
		{"deadline wrapped", fmt.Errorf("confirm: %w", context.DeadlineExceeded), confirmAbort},
		{"rejected credential without an HTTP status",
			fmt.Errorf("GET /rest/api/content/1002: %w (401 Unauthorized)", confluence.ErrAuth), confirmAbort},
		{"wire 401", fmt.Errorf("outer: %w", &atlhttp.StatusError{
			Status: http.StatusUnauthorized, Err: confluence.ErrAuth}), confirmAbort},
		{"wire 403", fmt.Errorf("outer: %w", &atlhttp.StatusError{
			Status: http.StatusForbidden, Err: confluence.ErrAuth}), confirmKeep},
		{"cancellation takes precedence over 403", errors.Join(context.Canceled,
			&atlhttp.StatusError{Status: http.StatusForbidden, Err: confluence.ErrAuth}), confirmAbort},
		{"not found (wire 404)",
			fmt.Errorf("GET /rest/api/content/1002: %w: page gone", confluence.ErrNotFound), confirmGone},
		{"removed route 410", wrapAPI(http.StatusGone), confirmAbort},
		{"removed route 410 wrapped deeper", fmt.Errorf("outer: %w", wrapAPI(http.StatusGone)), confirmAbort},
		{"throttle 429", wrapAPI(http.StatusTooManyRequests), confirmAbort},
		{"server 500", wrapAPI(http.StatusInternalServerError), confirmAbort},
		{"server 503", wrapAPI(http.StatusServiceUnavailable), confirmAbort},
		{"other 4xx 400", wrapAPI(http.StatusBadRequest), confirmKeep},
		{"other 4xx 409", wrapAPI(http.StatusConflict), confirmKeep},
		{"403 APIError keeps the candidate",
			fmt.Errorf("…: %w", &confluence.APIError{Status: http.StatusForbidden}), confirmKeep},
		{"network error", fmt.Errorf("GET /rest/api/content/1002: %w", errors.New("connection reset by peer")), confirmAbort},
	}
	for _, tc := range cases {
		if got := classifyReconcileConfirm(tc.err); got != tc.want {
			t.Errorf("%s: classifyReconcileConfirm(%v) = %d, want %d", tc.name, tc.err, got, tc.want)
		}
	}
}

func TestConfluenceFullSyncDeletesLastPageInSpace(t *testing.T) {
	f := newConfFixture(t)
	f.pages = map[string]*confPage{"1001": f.pages["1001"]}
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	cfg := confCfg([]string{"AAA"})
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	delete(f.pages, "1001")
	f.mu.Unlock()
	res, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 {
		t.Fatalf("deleted = %d, want 1 last page", res.Deleted)
	}
	pages, err := db.PageLites(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 0 {
		t.Fatalf("empty upstream space left mirrored pages: %+v", pages)
	}
}

func TestConfluenceReconcileKeepsPagesInUnresolvedConfiguredSpace(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	cfg := confCfg([]string{"AAA", "LOC"})
	if _, err := RunConfluence(ctx, confCfg([]string{"AAA"}), db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertPages(ctx, []store.PageRecord{{
		Item: store.Item{ID: "confluence:3001", SourceID: ConfluenceSourceID, Kind: "page", ExternalID: "3001", Key: "3001", Title: "Previously visible", CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z"},
		Page: store.Page{SpaceKey: "LOC", Version: 1, Status: "current", BodyADF: json.RawMessage(`{"type":"doc","version":1,"content":[]}`)},
	}}); err != nil {
		t.Fatal(err)
	}
	res, err := RunConfluence(ctx, cfg, db.DB, Options{Reconcile: true, ConfluenceClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 0 {
		t.Fatalf("unresolved LOC space caused %d deletions", res.Deleted)
	}
	pages, err := db.PageLites(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range pages {
		found = found || p.Key == "3001"
	}
	if !found {
		t.Fatal("previously visible LOC page was deleted although the configured space did not resolve")
	}
}

func TestConfluenceMalformedListingCannotDeleteMirroredPages(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	cfg := confCfg([]string{"AAA"})
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.omitSearchIDs = true
	f.mu.Unlock()
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err == nil {
		t.Fatal("expected malformed listing to fail instead of deleting pages")
	}
	pages, err := db.PageLites(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 2 {
		t.Fatalf("malformed listing left %d pages, want both existing pages", len(pages))
	}
}

func TestConfluenceMissingResultsEnvelopeCannotDeleteMirroredPages(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	cfg := confCfg([]string{"AAA"})
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.emptySearchEnvelope = true
	f.mu.Unlock()
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err == nil {
		t.Fatal("expected response without results to fail instead of deleting pages")
	}
	pages, err := db.PageLites(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 2 {
		t.Fatalf("malformed envelope left %d pages, want both existing pages", len(pages))
	}
}

func TestConfluenceReconcileKeepsPageWrittenAfterListing(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	cfg := confCfg([]string{"AAA"})
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.afterSearch = func() {
		f.pages["3001"] = &confPage{ID: "3001", Space: "AAA", Title: "New page", Version: 1,
			When: "2026-08-03T10:00:00.000Z", BodyADF: confADF("new body")}
		if _, err := db.UpsertPages(ctx, []store.PageRecord{{
			Item: store.Item{ID: "confluence:3001", SourceID: ConfluenceSourceID, Kind: "page", ExternalID: "3001", Key: "3001", Title: "New page", CreatedAt: "2026-08-03T10:00:00.000Z", UpdatedAt: "2026-08-03T10:00:00.000Z"},
			Page: store.Page{SpaceKey: "AAA", Version: 1, Status: "current", BodyADF: json.RawMessage(`{"type":"doc","version":1,"content":[]}`)},
		}}); err != nil {
			t.Error(err)
		}
	}
	f.mu.Unlock()
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	pages, err := db.PageLites(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 3 {
		t.Fatalf("concurrent new page was deleted after listing: %+v", pages)
	}
}

func TestConfluenceFullSyncDeletesPageGoneBetweenListingAndFetch(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	cfg := confCfg([]string{"AAA"})
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.afterSearch = func() { delete(f.pages, "1002") }
	f.mu.Unlock()
	res, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 {
		t.Fatalf("page gone between listing and body fetch: deleted=%d, want 1", res.Deleted)
	}
}

func TestConfluenceReconcileDeletesPageMovedOutsideScope(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	cfg := confCfg([]string{"AAA"})
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.pages["1002"].Space = "CCC"
	f.mu.Unlock()
	res, err := RunConfluence(ctx, cfg, db.DB, Options{Reconcile: true, ConfluenceClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 {
		t.Fatalf("page moved out of AAA: deleted=%d, want 1", res.Deleted)
	}
}

// TestConfluenceMovedPageBetweenScopedSpacesFollows closes GDK-1886: a page
// moved between two in-scope spaces without a version bump must follow the
// move in the cache. The two late pages push every space watermark past
// 1002's stamp, so the incremental CQL floor excludes the moved page — the
// reconcile scan's complete listing is the only pass that still sees it, and
// before GDK-1886 that scan recorded the hit without ever consulting the
// fetch gate.
func TestConfluenceMovedPageBetweenScopedSpacesFollows(t *testing.T) {
	run := func(t *testing.T, second Options) []string {
		f := newConfFixture(t)
		client := f.start()
		db := newMirror(t)
		ctx := context.Background()
		cfg := confCfg([]string{"AAA", "BBB"})
		// Watermark setters: newer than 1002 in both spaces, so the chunk
		// floor of any later incremental pass lists only them.
		f.mu.Lock()
		f.pages["1003"] = &confPage{ID: "1003", Space: "AAA", Title: "Late AAA page", Version: 1,
			When: "2026-08-20T09:00:00.000Z", BodyADF: confADF("late aaa")}
		f.pages["2002"] = &confPage{ID: "2002", Space: "BBB", Title: "Late BBB page", Version: 1,
			When: "2026-08-21T09:00:00.000Z", BodyADF: confADF("late bbb")}
		f.mu.Unlock()
		if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
			t.Fatal(err)
		}
		// The move: same version, same lastModified — only the space changes.
		f.mu.Lock()
		f.pages["1002"].Space = "BBB"
		f.mu.Unlock()
		var logs []string
		second.ConfluenceClient = client
		second.Log = func(line string) { logs = append(logs, line) }
		res, err := RunConfluence(ctx, cfg, db.DB, second)
		if err != nil {
			t.Fatal(err)
		}
		pages, err := db.PageLites(ctx)
		if err != nil {
			t.Fatal(err)
		}
		space := "(absent)"
		for _, p := range pages {
			if p.Key == "1002" {
				space = p.SpaceKey
			}
		}
		if space != "BBB" {
			t.Errorf("moved page 1002 filed under %q, want BBB (bodies=%d skips=%d deleted=%d)\n%s",
				space, res.PageBodies, res.PageSkips, res.Deleted, strings.Join(logs, "\n"))
		}
		if res.Deleted != 0 {
			t.Errorf("Deleted = %d, want 0 (the page moved inside scope; the confirm GET must keep it)", res.Deleted)
		}
		return logs
	}
	t.Run("Full", func(t *testing.T) { run(t, Options{Full: true}) })
	t.Run("Reconcile", func(t *testing.T) {
		logs := run(t, Options{Reconcile: true})
		// The debugging layer: the scan must name its own reason, so the next
		// "why did the reconcile read a body" report is answered by the log.
		want := "confluence: reconcile scan refetch reasons space=1"
		if !containsString(logs, want) {
			t.Errorf("log lines have no %q:\n%s", want, strings.Join(logs, "\n"))
		}
	})
}

// TestConfluenceReconcileAttachmentChangesReachCache is the GDK-1888
// recurrence gate. Adding or deleting an attachment bumps no page version, so
// the incremental CQL floor never lists the page and every stamp the gate
// checks matches; before GDK-1888 the reconcile scan agreed and the cache
// kept a deleted attachment (and missed a new one) indefinitely. The scan's
// children.attachment expansion is what closes it — and the two shapes that
// must NOT close it are pinned here too, tally and all: a listing truncated
// at the search limit (no comparison possible, counted as
// attachments-unchecked) and an origin that carries no children at all
// (issuetap — nothing changes).
func TestConfluenceReconcileAttachmentChangesReachCache(t *testing.T) {
	atts := func(ids ...string) []confAttachment {
		out := make([]confAttachment, len(ids))
		for i, id := range ids {
			out[i] = confAttachment{
				ID: id, Title: id + ".png", MimeType: "image/png",
				FileSize: "1000", When: "2026-08-01T12:00:00.000Z",
			}
		}
		return out
	}
	// prepare mirrors space AAA once with page 1001 carrying the given
	// attachments, then resets the cost recorders so the test measures one
	// reconcile run.
	prepare := func(t *testing.T, ids ...string) (*confFixture, *confluence.Client, *mirror, *config.Config) {
		t.Helper()
		f := newConfFixture(t)
		f.pages["1001"].Attachments = atts(ids...)
		client := f.start()
		db := newMirror(t)
		cfg := confCfg([]string{"AAA"})
		if _, err := RunConfluence(context.Background(), cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
			t.Fatal(err)
		}
		f.resetCounters()
		return f, client, db, cfg
	}
	attRows := func(t *testing.T, db *mirror, attID string) int {
		t.Helper()
		var n int
		if err := db.raw(t).QueryRow(`SELECT COUNT(*) FROM attachments WHERE id = ?`, "confluence:"+attID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	reconcile := func(t *testing.T, f *confFixture, client *confluence.Client, db *mirror, cfg *config.Config) (logs, bodies []string) {
		t.Helper()
		var lines []string
		if _, err := RunConfluence(context.Background(), cfg, db.DB, Options{Reconcile: true, ConfluenceClient: client,
			Log: func(line string) { lines = append(lines, line) }}); err != nil {
			t.Fatal(err)
		}
		return lines, f.bodyFetches()
	}

	t.Run("attachment deleted, version unchanged", func(t *testing.T) {
		f, client, db, cfg := prepare(t, "a1", "a2")
		f.mu.Lock()
		f.pages["1001"].Attachments = atts("a1")
		f.mu.Unlock()
		logs, bodies := reconcile(t, f, client, db, cfg)
		if got := attRows(t, db, "a2"); got != 0 {
			t.Fatalf("deleted attachment row survived the reconcile: %d rows for a2", got)
		}
		if got := attRows(t, db, "a1"); got != 1 {
			t.Fatalf("kept attachment row = %d, want 1", got)
		}
		if !containsString(bodies, "1001") {
			t.Errorf("reconcile fetched no body for 1001: %v", bodies)
		}
		if !containsString(logs, "confluence: reconcile scan refetch reasons attachments=1") {
			t.Errorf("log lines have no attachments=1 reason:\n%s", strings.Join(logs, "\n"))
		}
	})

	t.Run("attachment added, version unchanged", func(t *testing.T) {
		f, client, db, cfg := prepare(t, "a1")
		f.mu.Lock()
		f.pages["1001"].Attachments = atts("a1", "a2")
		f.mu.Unlock()
		logs, _ := reconcile(t, f, client, db, cfg)
		if got := attRows(t, db, "a2"); got != 1 {
			t.Fatalf("new attachment row missing after the reconcile: %d rows for a2", got)
		}
		if !containsString(logs, "confluence: reconcile scan refetch reasons attachments=1") {
			t.Errorf("log lines have no attachments=1 reason:\n%s", strings.Join(logs, "\n"))
		}
	})

	t.Run("nothing changed fetches no body", func(t *testing.T) {
		f, client, db, cfg := prepare(t, "a1", "a2")
		logs, bodies := reconcile(t, f, client, db, cfg)
		if containsString(bodies, "1001") {
			t.Errorf("unchanged attachments still fetched 1001's body: %v", bodies)
		}
		if containsString(logs, "reconcile scan refetch reasons") {
			t.Errorf("unexpected refetch reasons on an unchanged corpus:\n%s", strings.Join(logs, "\n"))
		}
	})

	// GDK-2260: the caches of v0.25 hold no stamp for a wiki file.
	t.Run("a file without a stamp is read only when it was replaced", func(t *testing.T) {
		f, client, db, cfg := prepare(t, "a1", "a2")
		if _, err := db.raw(t).Exec(`UPDATE attachments SET created_at = NULL`); err != nil {
			t.Fatal(err)
		}
		if _, bodies := reconcile(t, f, client, db, cfg); containsString(bodies, "1001") {
			t.Errorf("read 1001 for files that were never replaced: %v", bodies)
		}
		f.mu.Lock()
		f.pages["1001"].Attachments[1].Number = 2
		f.mu.Unlock()
		if _, bodies := reconcile(t, f, client, db, cfg); !containsString(bodies, "1001") {
			t.Errorf("a2 is at version 2 and 1001 was not read: %v", bodies)
		}
		f.resetCounters()
		if _, bodies := reconcile(t, f, client, db, cfg); containsString(bodies, "1001") {
			t.Errorf("1001 was read again: %v", bodies)
		}
	})

	// GDK-2258: 28 pages of a real site stayed without their files.
	t.Run("a truncated listing with a file the mirror lacks is read once", func(t *testing.T) {
		f, client, db, cfg := prepare(t)
		f.mu.Lock()
		f.pages["1001"].Attachments = atts("a1", "a2", "a3")
		f.searchAttachLimit = 2
		f.mu.Unlock()
		reconcile(t, f, client, db, cfg)
		if got := attRows(t, db, "a1") + attRows(t, db, "a2") + attRows(t, db, "a3"); got != 3 {
			t.Fatalf("%d of 3 files are in the mirror after the scan", got)
		}
		f.resetCounters()
		if _, bodies := reconcile(t, f, client, db, cfg); containsString(bodies, "1001") {
			t.Errorf("the next scan read 1001 again: %v", bodies)
		}
	})

	t.Run("a truncated listing the mirror holds is not read, and says so", func(t *testing.T) {
		f, client, db, cfg := prepare(t, "a1", "a2", "a3")
		f.mu.Lock()
		f.searchAttachLimit = 3 // size == limit: the expansion may be truncated.
		f.mu.Unlock()
		logs, bodies := reconcile(t, f, client, db, cfg)
		if containsString(bodies, "1001") {
			t.Errorf("a truncated listing must not fetch 1001's body: %v", bodies)
		}
		if !containsString(logs, "confluence: reconcile scan refetch reasons attachments-unchecked=1") {
			t.Errorf("log lines have no attachments-unchecked=1 tally:\n%s", strings.Join(logs, "\n"))
		}
	})

	t.Run("origin without the expansion changes nothing", func(t *testing.T) {
		f, client, db, cfg := prepare(t, "a1", "a2")
		f.mu.Lock()
		f.pages["1001"].Attachments = atts("a1")
		f.omitSearchChildren = true
		f.mu.Unlock()
		logs, bodies := reconcile(t, f, client, db, cfg)
		if containsString(bodies, "1001") {
			t.Errorf("an origin without children must not fetch 1001's body: %v", bodies)
		}
		if containsString(logs, "reconcile scan refetch reasons") {
			t.Errorf("no tally on an origin without the expansion:\n%s", strings.Join(logs, "\n"))
		}
		// The documented gap: with nothing to compare, the stale row stays
		// until a Full pass. Assert it so a silent "fix" of the degrade (say,
		// fetching every page regardless) cannot pass this test unnoticed.
		if got := attRows(t, db, "a2"); got != 1 {
			t.Fatalf("a2 rows = %d, want the stale row kept (no expansion → no comparison)", got)
		}
	})
}

// TestConfluenceReconcileCommentChangesReachCache is the GDK-1888 comment
// half — the attachment test's exact mirror on the comment axis. Deleting a
// comment leaves no search hit and bumps no page version, so before this
// every stamp the gate checked matched and the cache kept the deleted
// comment indefinitely. The scan's children.comment expansion (top-level
// ids only) is what closes it. The shapes that must NOT close it are pinned
// here too, tally and all: a listing truncated at the search limit
// (comments-unchecked), an origin that carries no children at all (issuetap
// — nothing changes, the stale row stays), and pre-v52 rows whose parent_id
// is NULL, which the scan answers with one comments-backfill fetch that
// also heals the column (the migration deliberately does not).
func TestConfluenceReconcileCommentChangesReachCache(t *testing.T) {
	// Static-old stamps: every comment sits outside any incremental CQL
	// window, so only the scan's expansion can see these move — the same
	// discipline the attachment test keeps.
	when := "2026-08-01T11:00:00.000Z"
	cms := func(ids ...string) []confComment {
		out := make([]confComment, len(ids))
		for i, id := range ids {
			out[i] = confComment{ID: id, Text: id + " text", When: when}
		}
		return out
	}
	atts := func(ids ...string) []confAttachment {
		out := make([]confAttachment, len(ids))
		for i, id := range ids {
			out[i] = confAttachment{
				ID: id, Title: id + ".png", MimeType: "image/png",
				FileSize: "1000", When: "2026-08-01T12:00:00.000Z",
			}
		}
		return out
	}
	// prepare mirrors space AAA once with page 1001 carrying the given
	// comments, then resets the cost recorders so the test measures one
	// reconcile run.
	prepare := func(t *testing.T, comments []confComment) (*confFixture, *confluence.Client, *mirror, *config.Config) {
		t.Helper()
		f := newConfFixture(t)
		f.pages["1001"].Comments = comments
		client := f.start()
		db := newMirror(t)
		cfg := confCfg([]string{"AAA"})
		if _, err := RunConfluence(context.Background(), cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
			t.Fatal(err)
		}
		f.resetCounters()
		return f, client, db, cfg
	}
	commentRows := func(t *testing.T, db *mirror, extID string) int {
		t.Helper()
		var n int
		if err := db.raw(t).QueryRow(`SELECT COUNT(*) FROM comments WHERE external_id = ?`, extID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	parentOf := func(t *testing.T, db *mirror, extID string) sql.NullString {
		t.Helper()
		var p sql.NullString
		if err := db.raw(t).QueryRow(`SELECT parent_id FROM comments WHERE external_id = ?`, extID).Scan(&p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	reconcile := func(t *testing.T, f *confFixture, client *confluence.Client, db *mirror, cfg *config.Config) (logs, bodies []string) {
		t.Helper()
		var lines []string
		if _, err := RunConfluence(context.Background(), cfg, db.DB, Options{Reconcile: true, ConfluenceClient: client,
			Log: func(line string) { lines = append(lines, line) }}); err != nil {
			t.Fatal(err)
		}
		return lines, f.bodyFetches()
	}

	t.Run("comment deleted, version unchanged", func(t *testing.T) {
		f, client, db, cfg := prepare(t, cms("c1", "c2"))
		f.mu.Lock()
		f.pages["1001"].Comments = cms("c1")
		f.mu.Unlock()
		logs, bodies := reconcile(t, f, client, db, cfg)
		if got := commentRows(t, db, "c2"); got != 0 {
			t.Fatalf("deleted comment row survived the reconcile: %d rows for c2", got)
		}
		if got := commentRows(t, db, "c1"); got != 1 {
			t.Fatalf("kept comment row = %d, want 1", got)
		}
		if !containsString(bodies, "1001") {
			t.Errorf("reconcile fetched no body for 1001: %v", bodies)
		}
		if !containsString(logs, "confluence: reconcile scan refetch reasons comments=1") {
			t.Errorf("log lines have no comments=1 reason:\n%s", strings.Join(logs, "\n"))
		}
	})

	t.Run("comment added, version unchanged", func(t *testing.T) {
		f, client, db, cfg := prepare(t, cms("c1"))
		f.mu.Lock()
		f.pages["1001"].Comments = cms("c1", "c2")
		f.mu.Unlock()
		logs, _ := reconcile(t, f, client, db, cfg)
		if got := commentRows(t, db, "c2"); got != 1 {
			t.Fatalf("new comment row missing after the reconcile: %d rows for c2", got)
		}
		if !containsString(logs, "confluence: reconcile scan refetch reasons comments=1") {
			t.Errorf("log lines have no comments=1 reason:\n%s", strings.Join(logs, "\n"))
		}
	})

	t.Run("top comment with reply unchanged fetches no body", func(t *testing.T) {
		f, client, db, cfg := prepare(t, []confComment{
			{ID: "c1", Text: "top", When: when, Replies: []confComment{{ID: "c1r", Text: "reply", When: when}}},
		})
		logs, bodies := reconcile(t, f, client, db, cfg)
		if containsString(bodies, "1001") {
			t.Errorf("unchanged comments still fetched 1001's body: %v", bodies)
		}
		if containsString(logs, "reconcile scan refetch reasons") {
			t.Errorf("unexpected refetch reasons on an unchanged corpus:\n%s", strings.Join(logs, "\n"))
		}
		if got := commentRows(t, db, "c1"); got != 1 {
			t.Errorf("top comment row = %d, want 1", got)
		}
		if got := commentRows(t, db, "c1r"); got != 1 {
			t.Errorf("reply row = %d, want 1", got)
		}
	})

	t.Run("pre-v52 NULL parent rows backfill in one fetch", func(t *testing.T) {
		f, client, db, cfg := prepare(t, []confComment{
			{ID: "c1", Text: "top", When: when, Replies: []confComment{{ID: "c1r", Text: "reply", When: when}}},
		})
		// Age the page's rows to the pre-v52 shape: parent unknown.
		if _, err := db.raw(t).Exec(`UPDATE comments SET parent_id = NULL WHERE item_id = 'confluence:1001'`); err != nil {
			t.Fatal(err)
		}
		logs, bodies := reconcile(t, f, client, db, cfg)
		if !containsString(bodies, "1001") {
			t.Fatalf("NULL parent rows fetched no body: %v", bodies)
		}
		if !containsString(logs, "confluence: reconcile scan refetch reasons comments-backfill=1") {
			t.Errorf("log lines have no comments-backfill=1 tally:\n%s", strings.Join(logs, "\n"))
		}
		// The fetch healed the column: top-level reads '' (a known no-parent),
		// the reply reads its parent's external id.
		if p := parentOf(t, db, "c1"); !p.Valid || p.String != "" {
			t.Errorf("top-level parent_id = %v, want '' (known top-level)", p)
		}
		if p := parentOf(t, db, "c1r"); !p.Valid || p.String != "c1" {
			t.Errorf("reply parent_id = %v, want the parent's external id c1", p)
		}
		// And the repair is one-shot: with the column healed, the next scan
		// has nothing to backfill.
		f.resetCounters()
		logs, bodies = reconcile(t, f, client, db, cfg)
		if containsString(bodies, "1001") {
			t.Fatalf("second reconcile refetched 1001 after the backfill: %v", bodies)
		}
		if containsString(logs, "reconcile scan refetch reasons") {
			t.Errorf("second reconcile still reports reasons:\n%s", strings.Join(logs, "\n"))
		}
	})

	t.Run("truncated comment listing is not compared and says so", func(t *testing.T) {
		f, client, db, cfg := prepare(t, cms("c1", "c2"))
		f.mu.Lock()
		f.searchAttachLimit = 1 // size == limit on the comment expansion
		f.mu.Unlock()
		logs, bodies := reconcile(t, f, client, db, cfg)
		if containsString(bodies, "1001") {
			t.Errorf("a truncated listing must not fetch 1001's body: %v", bodies)
		}
		if !containsString(logs, "confluence: reconcile scan refetch reasons comments-unchecked=1") {
			t.Errorf("log lines have no comments-unchecked=1 tally:\n%s", strings.Join(logs, "\n"))
		}
	})

	t.Run("a truncated listing with a comment the mirror lacks is read once", func(t *testing.T) {
		f, client, db, cfg := prepare(t, nil)
		f.mu.Lock()
		f.pages["1001"].Comments = cms("c1", "c2")
		f.searchAttachLimit = 1
		f.mu.Unlock()
		if _, bodies := reconcile(t, f, client, db, cfg); !containsString(bodies, "1001") {
			t.Errorf("a listed comment is missing and 1001 was not read: %v", bodies)
		}
		f.resetCounters()
		if _, bodies := reconcile(t, f, client, db, cfg); containsString(bodies, "1001") {
			t.Errorf("the next scan read 1001 again: %v", bodies)
		}
	})

	t.Run("both listings truncated name both", func(t *testing.T) {
		f, client, db, cfg := prepare(t, cms("c1", "c2"))
		f.mu.Lock()
		f.pages["1001"].Attachments = atts("a1", "a2")
		f.mu.Unlock()
		reconcile(t, f, client, db, cfg) // the mirror has them before the listings are cut
		f.resetCounters()
		f.mu.Lock()
		f.searchAttachLimit = 1
		f.mu.Unlock()
		logs, bodies := reconcile(t, f, client, db, cfg)
		if containsString(bodies, "1001") {
			t.Errorf("truncated listings must not fetch 1001's body: %v", bodies)
		}
		if !containsString(logs, "confluence: reconcile scan refetch reasons attachments-unchecked+comments-unchecked=1") {
			t.Errorf("log lines have no attachments-unchecked+comments-unchecked=1 tally:\n%s", strings.Join(logs, "\n"))
		}
	})

	t.Run("origin without the expansion changes nothing", func(t *testing.T) {
		f, client, db, cfg := prepare(t, cms("c1", "c2"))
		f.mu.Lock()
		f.pages["1001"].Comments = cms("c1")
		f.omitSearchChildren = true
		f.mu.Unlock()
		logs, bodies := reconcile(t, f, client, db, cfg)
		if containsString(bodies, "1001") {
			t.Errorf("an origin without children must not fetch 1001's body: %v", bodies)
		}
		if containsString(logs, "reconcile scan refetch reasons") {
			t.Errorf("no tally on an origin without the expansion:\n%s", strings.Join(logs, "\n"))
		}
		// The documented gap, asserted so a silent "fix" of the degrade cannot
		// pass this test unnoticed: with nothing to compare, the stale row
		// stays until a Full pass.
		if got := commentRows(t, db, "c2"); got != 1 {
			t.Fatalf("c2 rows = %d, want the stale row kept (no expansion → no comparison)", got)
		}
	})
}

// TestConfluenceReconcileKeepsPageOmittedBySearchPagination: search pagination
// holes are not deletions. The reconcile scan confirms a candidate by direct
// GET before deleting, so a page the listing omitted only because the cursor
// clipped it survives.
func TestConfluenceReconcileKeepsPageOmittedBySearchPagination(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	cfg := confCfg([]string{"AAA"})
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.omitListedPageID = "1002"
	f.mu.Unlock()
	res, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 0 {
		t.Fatalf("search omitted a still-current page: deleted=%d, want 0", res.Deleted)
	}
	pages, err := db.PageLites(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 2 {
		t.Fatalf("pagination omission removed a live page: %+v", pages)
	}
}

func TestConfluenceReconcileFailureKeepsPages(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	cfg := confCfg([]string{"AAA"})
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	delete(f.pages, "1002")
	f.failIfCQLContains = "type=page order by lastmodified asc"
	f.mu.Unlock()
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Reconcile: true, ConfluenceClient: client}); err == nil {
		t.Fatal("expected unfiltered reconcile search to fail")
	}
	pages, err := db.PageLites(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 2 {
		t.Fatalf("failed reconcile left %d pages, want unchanged mirror", len(pages))
	}
}

func TestConfluenceReconcileDeletesFromCorrectSpaceInChunk(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	ctx := context.Background()
	cfg := confCfg([]string{"AAA", "BBB"})
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	delete(f.pages, "2001")
	f.mu.Unlock()
	res, err := RunConfluence(ctx, cfg, db.DB, Options{Reconcile: true, ConfluenceClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 {
		t.Fatalf("deleted = %d, want BBB's page only", res.Deleted)
	}
	pages, err := db.PageLites(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 2 {
		t.Fatalf("pages = %+v, want both AAA pages", pages)
	}
	for _, p := range pages {
		if p.SpaceKey != "AAA" {
			t.Fatalf("wrong space survived reconcile: %+v", pages)
		}
	}
}

// confADF wraps text in a one-paragraph ADF document, the same shape
// newConfFixture builds for its own pages.
func confADF(text string) string {
	b, _ := json.Marshal(map[string]any{
		"type": "doc", "version": 1,
		"content": []any{
			map[string]any{"type": "paragraph", "content": []any{
				map[string]any{"type": "text", "text": text},
			}},
		},
	})
	return string(b)
}

// bunchedPages builds n pages in one space whose lastModified stamps all land
// inside the same minute. That is the real corpus shape behind GDK-113 (a
// seeded/imported wiki, and the demo profile): every page sits inside
// cqlTime's overlap window of the newest one, so every incremental CQL
// returns all of them forever.
func bunchedPages(space string, n int) map[string]*confPage {
	out := make(map[string]*confPage, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%d", 5000+i)
		out[id] = &confPage{
			ID: id, Space: space, Title: "Page " + id,
			Version: 1,
			When:    fmt.Sprintf("2026-08-02T09:00:%02d.000Z", i),
			BodyADF: confADF("body of " + id),
		}
	}
	return out
}

// TestConfluenceQuietIncrementalFetchesNoPageBodies is FAIL-first for GDK-113.
// Every page of the corpus sits inside cqlTime's overlap window, so the
// incremental CQL keeps returning all of them; before the fetch gate the pass
// then pulled every body again on every tick (the measured 19.4 s of a 21.4 s
// tick). Contract: a tick over an unchanged corpus fetches zero page bodies —
// and keeps fetching zero on the tick after that, because the symptom was that
// it never stopped repeating.
func TestConfluenceQuietIncrementalFetchesNoPageBodies(t *testing.T) {
	f := newConfFixture(t)
	const pages = 6
	f.pages = bunchedPages("AAA", pages)
	client := f.start()
	db := newMirror(t)
	cfg := confCfg([]string{"AAA"})
	ctx := context.Background()

	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	if got := len(f.bodyFetches()); got != pages {
		t.Fatalf("precondition: full sync body fetches = %d, want %d", got, pages)
	}

	// Tick 2 and 3: nothing changed upstream.
	for tick := 2; tick <= 3; tick++ {
		f.resetCounters()
		res, err := RunConfluence(ctx, cfg, db.DB, Options{ConfluenceClient: client})
		if err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		if res.Full {
			t.Fatalf("tick %d must be incremental", tick)
		}
		if got := f.bodyFetches(); len(got) != 0 {
			t.Errorf("tick %d fetched %d page bodies over an unchanged corpus, want 0: %v",
				tick, len(got), got)
		}
		if res.PageBodies != 0 || res.PageSkips != pages {
			t.Errorf("tick %d: PageBodies=%d PageSkips=%d, want 0/%d",
				tick, res.PageBodies, res.PageSkips, pages)
		}
		if res.Fetched != 0 || res.Changed != 0 {
			t.Errorf("tick %d: Fetched=%d Changed=%d, want 0/0", tick, res.Fetched, res.Changed)
		}
		// The search itself still runs — one CQL per space plus the
		// comments-only CQL. Only the per-page GETs are gone.
		if len(f.searches) == 0 {
			t.Errorf("tick %d issued no CQL at all; the pass must still look", tick)
		}
	}

	// The mirror is intact: the skip did not delete or blank anything.
	var stored int
	if err := db.raw(t).QueryRow(`SELECT COUNT(*) FROM pages`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != pages {
		t.Errorf("pages in mirror after quiet ticks = %d, want %d", stored, pages)
	}
}

// TestConfluenceOverlapWindowChangeIsStillFetched guards the other direction:
// the fetch gate must not turn cqlTime's overlap window into a blind spot. The
// overlap exists because CQL's lastModified is minute-granular, so a real edit
// can carry a stamp *below* the stored watermark. That page must still be
// pulled, and it must be the only one pulled.
func TestConfluenceOverlapWindowChangeIsStillFetched(t *testing.T) {
	f := newConfFixture(t)
	f.pages = map[string]*confPage{
		"7001": {ID: "7001", Space: "AAA", Title: "A", Version: 1,
			When: "2026-08-02T09:00:00.000Z", BodyADF: confADF("a body")},
		"7002": {ID: "7002", Space: "AAA", Title: "B", Version: 1,
			When: "2026-08-02T09:02:00.000Z", BodyADF: confADF("b body")},
		"7003": {ID: "7003", Space: "AAA", Title: "C", Version: 1,
			When: "2026-08-02T09:05:00.000Z", BodyADF: confADF("c body")},
	}
	client := f.start()
	db := newMirror(t)
	cfg := confCfg([]string{"AAA"})
	ctx := context.Background()

	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	// Watermark is now 09:05 (page C). Edit A with a stamp below it — exactly
	// what confluenceOverlap is for.
	f.mu.Lock()
	f.pages["7001"].Version = 2
	f.pages["7001"].When = "2026-08-02T09:04:00.000Z"
	f.pages["7001"].BodyADF = confADF("a body, edited inside the overlap")
	f.mu.Unlock()

	f.resetCounters()
	res, err := RunConfluence(ctx, cfg, db.DB, Options{ConfluenceClient: client})
	if err != nil {
		t.Fatal(err)
	}
	got := f.bodyFetches()
	if len(got) != 1 || got[0] != "7001" {
		t.Fatalf("body fetches = %v, want exactly [7001]", got)
	}
	if res.Changed != 1 {
		t.Errorf("Changed = %d, want 1", res.Changed)
	}
	var body string
	if err := db.raw(t).QueryRow(`SELECT body_text FROM items WHERE key = '7001'`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "edited inside the overlap") {
		t.Errorf("body_text = %q, want the edited body", body)
	}
}

// TestConfluenceBackfillIgnoresFetchGate: a space with no watermark backfills
// every body even when the mirror already holds those rows. Full/backfill is
// the mirror's repair path — it may not trust local rows, or `--full` would
// stop being able to fix a mangled page.
func TestConfluenceBackfillIgnoresFetchGate(t *testing.T) {
	f := newConfFixture(t)
	const pages = 4
	f.pages = bunchedPages("AAA", pages)
	client := f.start()
	db := newMirror(t)
	cfg := confCfg([]string{"AAA"})
	ctx := context.Background()

	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	// Space watermark lost (never-synced space, or a restore): the pass must
	// backfill it, not trust the rows it already has.
	if err := db.SetSpaceWatermark(ctx, ConfluenceSourceID, "AAA", ""); err != nil {
		t.Fatal(err)
	}
	f.resetCounters()
	res, err := RunConfluence(ctx, cfg, db.DB, Options{ConfluenceClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if got := len(f.bodyFetches()); got != pages {
		t.Fatalf("backfill body fetches = %d, want %d (a backfill must re-read every body)", got, pages)
	}
	if res.PageSkips != 0 {
		t.Errorf("PageSkips = %d during backfill, want 0", res.PageSkips)
	}

	// And an explicit full pass keeps re-reading too.
	f.resetCounters()
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	if got := len(f.bodyFetches()); got != pages {
		t.Errorf("--full body fetches = %d, want %d", got, pages)
	}
}

// TestConfluenceSkippedPageStillReachableByCommentsOnly: a page the gate skips
// must stay OUT of the pass's already-fetched set. Comments do not bump a page's
// version, so the comments-only pass is the only path left for a comment added
// to an otherwise-unchanged page — if a skipped page counted as "already
// fetched", that comment would never land.
func TestConfluenceSkippedPageStillReachableByCommentsOnly(t *testing.T) {
	f := newConfFixture(t)
	f.pages = map[string]*confPage{
		"8001": {ID: "8001", Space: "AAA", Title: "A", Version: 1,
			When: "2026-08-02T09:00:00.000Z", BodyADF: confADF("a body")},
		"8002": {ID: "8002", Space: "AAA", Title: "B", Version: 1,
			When: "2026-08-02T09:00:30.000Z", BodyADF: confADF("b body")},
	}
	client := f.start()
	db := newMirror(t)
	cfg := confCfg([]string{"AAA"})
	ctx := context.Background()

	if _, err := RunConfluence(ctx, cfg, db.DB, Options{Full: true, ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	// Page 8001 keeps its version and its stamp; only a comment appears. Both
	// pages are still inside the overlap window, so both come back as hits.
	f.mu.Lock()
	f.pages["8001"].Comments = append(f.pages["8001"].Comments, confComment{
		ID: "c8001", Text: "landed via comments-only", When: "2026-08-02T09:06:00.000Z",
	})
	f.mu.Unlock()

	f.resetCounters()
	if _, err := RunConfluence(ctx, cfg, db.DB, Options{ConfluenceClient: client}); err != nil {
		t.Fatal(err)
	}
	got := f.bodyFetches()
	if len(got) != 1 || got[0] != "8001" {
		t.Fatalf("body fetches = %v, want exactly [8001] (comments-only must reach a gate-skipped page)", got)
	}
	var body string
	if err := db.raw(t).QueryRow(`SELECT body_text FROM comments WHERE id = 'confluence:c8001'`).Scan(&body); err != nil {
		t.Fatalf("new comment on a gate-skipped page never landed: %v", err)
	}
	if !strings.Contains(body, "landed via comments-only") {
		t.Errorf("comment body = %q", body)
	}
}

// TestConfluenceNamedPersonalSpaceIsKept: a personal key named in config
// survives prune (empty-config would drop it).
func TestConfluenceNamedPersonalSpaceIsKept(t *testing.T) {
	f := newConfFixture(t)
	f.spaces = []map[string]any{
		{"key": "AAA", "name": "Alpha", "type": "global"},
		{"key": "~personal", "name": "Ada personal", "type": "personal"},
	}
	f.pages["9001"] = &confPage{
		ID: "9001", Space: "~personal", Title: "My notes",
		Version: 1, When: "2026-08-01T10:00:00.000Z",
		BodyADF: `{"type":"doc","version":1,"content":[]}`,
	}
	client := f.start()
	db := newMirror(t)
	if _, err := RunConfluence(context.Background(), confCfg([]string{"AAA", "~personal"}), db.DB, Options{
		Full: true, ConfluenceClient: client,
	}); err != nil {
		t.Fatal(err)
	}
	raw := db.raw(t)
	var n int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM spaces WHERE source_id = 'confluence' AND key = '~personal'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("named personal space rows = %d, want 1", n)
	}
	if err := raw.QueryRow(`SELECT COUNT(*) FROM pages WHERE space_key = '~personal'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("named personal pages = %d, want 1", n)
	}
}

// confCfgMem is confCfg with memory.space set — the GDK-1079 shape: a
// connected workspace whose agent-memory space sits outside confluence.spaces.
func confCfgMem(spaces []string, mem string) *config.Config {
	cfg := confCfg(spaces)
	cfg.Memory = &config.MemoryConfig{Space: mem}
	return cfg
}

// seedMirrorPage writes one page row the way `memory add` leaves it behind:
// the page is created through origin and mirrored by RefreshPage/SyncPage,
// which has no say in the sync scope — so the row exists in a space the next
// full pass would prune unless the scope covers it.
func seedMirrorPage(t *testing.T, db *mirror, key, space string) {
	t.Helper()
	if err := db.UpsertSource(context.Background(), store.Source{
		ID: ConfluenceSourceID, Kind: "confluence", BaseURL: "https://example.invalid",
	}); err != nil {
		t.Fatal(err)
	}
	adf := json.RawMessage(`{"type":"doc","version":1,"content":[]}`)
	if _, err := db.UpsertPages(context.Background(), []store.PageRecord{{
		Item: store.Item{
			ID: "confluence:" + key, SourceID: ConfluenceSourceID, Kind: "page",
			ExternalID: key, Key: key, Title: "seed " + key, BodyText: "seed",
			CreatedAt: "2026-01-01T00:00:00.000Z", UpdatedAt: "2026-01-01T00:00:00.000Z",
		},
		Page: store.Page{SpaceKey: space, Version: 1, Status: "current", BodyADF: adf},
	}}); err != nil {
		t.Fatal(err)
	}
}

// pagesInSpace counts mirror page rows per space_key, straight SQL — the
// prune assertion surface (data-model.md promises SQL access).
func (m *mirror) pagesInSpace(t *testing.T, space string) int {
	t.Helper()
	var n int
	if err := m.raw(t).QueryRow(`SELECT COUNT(*) FROM pages WHERE space_key = ?`, space).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// seededPageSurvives reports whether the row seedMirrorPage wrote for key is
// still in the mirror under space — the exact row a prune takes.
func (m *mirror) seededPageSurvives(t *testing.T, key, space string) bool {
	t.Helper()
	var n int
	if err := m.raw(t).QueryRow(`SELECT COUNT(*) FROM items i JOIN pages p ON p.item_id = i.id
		WHERE i.source_id = 'confluence' AND i.key = ? AND p.space_key = ?`, key, space).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// TestConfluenceMemorySpaceJoinsScopeAndKeepsPages closes GDK-1079: memory
// add mirrors its page via RefreshPage with no scope say, and the next full
// pass used to prune exactly that page because memory.space sat outside
// confluence.spaces. The pass must join memory.space into its scope: the
// seeded page survives, the space gets its row, and the join leaves one log
// line — the debugging layer, so the next "my memory vanished" report is
// answered by the log instead of by re-deriving the interplay.
func TestConfluenceMemorySpaceJoinsScopeAndKeepsPages(t *testing.T) {
	f := newConfFixture(t)
	f.spaces = []map[string]any{
		{"key": "AAA", "name": "Alpha", "type": "global"},
		{"key": "MEM", "name": "Memory", "type": "global"},
	}
	f.pages["9001"] = &confPage{
		ID: "9001", Space: "MEM", Title: "note from a session",
		Version: 1, When: "2026-08-20T10:00:00.000Z",
		BodyADF: confADF("remember the deploy window"),
	}
	// The row seeded below represents a page already created in the origin.
	// A full reconcile must retain it because the origin still lists it.
	f.pages["m1"] = &confPage{
		ID: "m1", Space: "MEM", Title: "seed m1",
		Version: 1, When: "2026-01-01T00:00:00.000Z",
		BodyADF: confADF("seed"),
	}
	client := f.start()
	db := newMirror(t)
	seedMirrorPage(t, db, "m1", "MEM")

	var logs []string
	res, err := RunConfluence(context.Background(), confCfgMem([]string{"AAA"}, "MEM"), db.DB, Options{
		Full: true, ConfluenceClient: client,
		Log: func(line string) { logs = append(logs, line) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 0 {
		t.Errorf("Deleted = %d, want 0 (nothing leaves scope; the memory page must survive)", res.Deleted)
	}
	if !db.seededPageSurvives(t, "m1", "MEM") {
		t.Error("seeded memory page was pruned (GDK-1079)")
	}
	// The joined space is a first-class scope member: backfilled and rowed.
	if got := db.pagesInSpace(t, "MEM"); got != 2 {
		t.Errorf("MEM pages = %d, want 2 (seeded m1 + backfilled 9001)", got)
	}
	var n int
	if err := db.raw(t).QueryRow(`SELECT COUNT(*) FROM spaces WHERE source_id = 'confluence' AND key = 'MEM'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("MEM spaces rows = %d, want 1", n)
	}
	joined := false
	for _, line := range logs {
		if strings.Contains(line, "memory.space MEM joined the sync scope") {
			joined = true
		}
	}
	if !joined {
		t.Errorf("missing join log, got %v", logs)
	}
}

// TestConfluenceMemorySpaceJoinFetchFailureKeepsKey pins the join's failure
// attitude (path ②'s per-key GET): a bad or restricted memory.space key logs
// and skips its row while the pass continues — and the key stays in scope,
// because dropping it would hand the pass's prune exactly the regression the
// join exists to close.
func TestConfluenceMemorySpaceJoinFetchFailureKeepsKey(t *testing.T) {
	f := newConfFixture(t) // GHOST is in no catalog: GET /space/GHOST 404s.
	client := f.start()
	db := newMirror(t)
	seedMirrorPage(t, db, "g1", "GHOST")

	var logs []string
	if _, err := RunConfluence(context.Background(), confCfgMem([]string{"AAA"}, "GHOST"), db.DB, Options{
		Full: true, ConfluenceClient: client,
		Log: func(line string) { logs = append(logs, line) },
	}); err != nil {
		t.Fatalf("a failed memory-space GET must not fail the pass: %v", err)
	}
	if !db.seededPageSurvives(t, "g1", "GHOST") {
		t.Error("GHOST page was pruned although its key joined scope")
	}
	var n int
	if err := db.raw(t).QueryRow(`SELECT COUNT(*) FROM spaces WHERE source_id = 'confluence' AND key = 'GHOST'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("GHOST spaces rows = %d, want 0 (row fetch failed)", n)
	}
	var haveJoin, haveFail bool
	for _, line := range logs {
		if strings.Contains(line, "memory.space GHOST joined the sync scope") {
			haveJoin = true
		}
		if strings.Contains(line, "confluence: space GHOST:") {
			haveFail = true
		}
	}
	if !haveJoin || !haveFail {
		t.Errorf("logs = %v, want the join line and the space GET failure line", logs)
	}
}

// TestConfluenceMemorySpaceEmptyKeepsPrune is the boundary: memory.space
// unset joins nothing, and the pass still prunes pages that left the config
// scope — the GDK-1079 fix must not widen the scope for everyone else.
func TestConfluenceMemorySpaceEmptyKeepsPrune(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)
	seedMirrorPage(t, db, "b1", "BBB")

	var logs []string
	res, err := RunConfluence(context.Background(), confCfg([]string{"AAA"}), db.DB, Options{
		Full: true, ConfluenceClient: client,
		Log: func(line string) { logs = append(logs, line) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted < 1 {
		t.Errorf("Deleted = %d, want ≥ 1 (BBB left the config scope; prune must still run)", res.Deleted)
	}
	if db.seededPageSurvives(t, "b1", "BBB") {
		t.Error("out-of-scope page survived a prune it should not have")
	}
	for _, line := range logs {
		if strings.Contains(line, "joined the sync scope") {
			t.Errorf("join log without memory.space: %v", logs)
		}
	}
}

// TestConfluenceMemorySpaceAlreadyInScopeIsNoOp: a memory.space inside
// confluence.spaces joins nothing — no log line, and exactly one backfill
// for the space, not one per list membership.
func TestConfluenceMemorySpaceAlreadyInScopeIsNoOp(t *testing.T) {
	f := newConfFixture(t)
	client := f.start()
	db := newMirror(t)

	var logs []string
	if _, err := RunConfluence(context.Background(), confCfgMem([]string{"AAA", "BBB"}, "BBB"), db.DB, Options{
		Full: true, ConfluenceClient: client,
		Log: func(line string) { logs = append(logs, line) },
	}); err != nil {
		t.Fatal(err)
	}
	for _, line := range logs {
		if strings.Contains(line, "joined the sync scope") {
			t.Errorf("join log for an in-scope memory space: %v", logs)
		}
	}
	f.mu.Lock()
	memSearches := 0
	for _, cql := range f.searches {
		if strings.Contains(cql, `"BBB"`) {
			memSearches++
		}
	}
	f.mu.Unlock()
	if memSearches != 1 {
		t.Errorf(`space="BBB" searches = %d, want 1 (no duplicate join)`, memSearches)
	}
	if got := db.pagesInSpace(t, "BBB"); got != 1 {
		t.Errorf("BBB pages = %d, want 1", got)
	}
}

// TestConfluenceMemorySpaceJoinsFromListing is the path ① case: an empty
// confluence.spaces listing filters personal spaces out of the scope, and
// memory.space is exactly allowed to be one — the join sits behind that
// filter and re-adds it.
func TestConfluenceMemorySpaceJoinsFromListing(t *testing.T) {
	f := newConfFixture(t)
	f.spaces = []map[string]any{
		{"key": "AAA", "name": "Alpha", "type": "global"},
		{"key": "~mem", "name": "Ada personal", "type": "personal"},
	}
	f.pages["9002"] = &confPage{
		ID: "9002", Space: "~mem", Title: "personal note",
		Version: 1, When: "2026-08-21T10:00:00.000Z",
		BodyADF: confADF("kept by the join"),
	}
	client := f.start()
	db := newMirror(t)

	var logs []string
	if _, err := RunConfluence(context.Background(), confCfgMem(nil, "~mem"), db.DB, Options{
		Full: true, ConfluenceClient: client,
		Log: func(line string) { logs = append(logs, line) },
	}); err != nil {
		t.Fatal(err)
	}
	if got := db.pagesInSpace(t, "~mem"); got != 1 {
		t.Errorf("~mem pages = %d, want 1 (the join must survive the global filter)", got)
	}
	var n int
	if err := db.raw(t).QueryRow(`SELECT COUNT(*) FROM spaces WHERE source_id = 'confluence' AND key = '~mem'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("~mem spaces rows = %d, want 1", n)
	}
	joined := false
	for _, line := range logs {
		if strings.Contains(line, "memory.space ~mem joined the sync scope") {
			joined = true
		}
	}
	if !joined {
		t.Errorf("missing join log, got %v", logs)
	}
}

// TestConfluenceEveryConfiguredSpaceMissingIsNotSilentSuccess is the GDK-1484
// regression: a workspace whose confluence.spaces still names a space the
// origin does not have (the built-in default LOC surviving a `gadak
// migrate` or a pairing) mirrored zero pages and reported success — 81 syncs
// in a row on the measured host. Every configured key failing its lookup is a
// configuration fault no further sync can repair, so the pass must fail, name
// the missing keys, and leave the repair command in sync_state.last_error
// where `gadak status` and `gadak doctor` already read it.
func TestConfluenceEveryConfiguredSpaceMissingIsNotSilentSuccess(t *testing.T) {
	f := newConfFixture(t)
	f.spaces = []map[string]any{
		{"key": "AAA", "name": "Alpha", "type": "global"},
	}
	client := f.start()
	db := newMirror(t)
	cfg := confCfg([]string{"LOC"})
	var logs []string
	res, err := RunConfluence(context.Background(), cfg, db.DB, Options{
		Full: true, ConfluenceClient: client,
		Log: func(line string) { logs = append(logs, line) },
	})
	if err == nil {
		t.Fatalf("pass reported success with %d pages while every configured space is missing", res.Fetched)
	}
	for _, want := range []string{"0 of 1", "LOC", `confluence.spaces "[]"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not carry %q", err.Error(), want)
		}
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "0 of 1 configured spaces exist upstream") {
		t.Errorf("no operator log line about the missing scope; got:\n%s", joined)
	}
	st, serr := db.SyncState(context.Background(), ConfluenceSourceID)
	if serr != nil {
		t.Fatal(serr)
	}
	if st.LastError == nil || !strings.Contains(*st.LastError, "LOC") {
		t.Fatalf("last_error = %v, want the missing-scope sentence", st.LastError)
	}
}

// TestConfluenceSomeConfiguredSpacesMissingStillSyncs keeps the partial case
// on the pre-GDK-1484 contract: one bad key among good ones is logged and
// skipped, and the pass still succeeds — the good spaces are mirrored.
func TestConfluenceSomeConfiguredSpacesMissingStillSyncs(t *testing.T) {
	f := newConfFixture(t)
	f.spaces = []map[string]any{
		{"key": "AAA", "name": "Alpha", "type": "global"},
	}
	f.pages = map[string]*confPage{"1001": f.pages["1001"], "1002": f.pages["1002"]}
	client := f.start()
	db := newMirror(t)
	cfg := confCfg([]string{"AAA", "LOC"})
	var logs []string
	res, err := RunConfluence(context.Background(), cfg, db.DB, Options{
		Full: true, ConfluenceClient: client,
		Log: func(line string) { logs = append(logs, line) },
	})
	if err != nil {
		t.Fatalf("partial miss must not fail the pass: %v", err)
	}
	if res.Fetched < 1 {
		t.Fatalf("fetched = %d, want ≥ 1", res.Fetched)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "1 of 2 configured spaces exist upstream") {
		t.Errorf("no partial-scope log line; got:\n%s", strings.Join(logs, "\n"))
	}
}

// TestCommentContainerFromWebUICasePolicy (GDK-1104): the webui's pageId=
// parameter folds case through store.PageIDFromQuery — the same policy refs
// extraction uses — and the /pages/<id> path form stays the fallback it
// always was. Before the fold this scan carried its own (?i) copy; the test
// pins that folding the owner in did not narrow either side.
func TestCommentContainerFromWebUICasePolicy(t *testing.T) {
	for _, tc := range []struct{ webui, want string }{
		{"/spaces/ENG/pages/987117?focusedCommentId=1", "987117"},
		{"pageId=123", "123"},
		{"pageid=123", "123"},
		{"?PageId=456", "456"},
		{"", ""},
		{"no page id here", ""},
	} {
		if got := commentContainerFromWebUI(tc.webui); got != tc.want {
			t.Errorf("commentContainerFromWebUI(%q) = %q, want %q", tc.webui, got, tc.want)
		}
	}
}

func ancestorsJSON(p *confPage, hidden bool) []any {
	if p.Parent == "" || hidden {
		return []any{}
	}
	return []any{map[string]any{"id": p.Parent}}
}

// Moving a page, relabelling it or replacing one of its files bumps no page
// version (GDK-2150): the hourly scan compares them too. Each run after the
// repair must read no body, or the scan pays for it every hour.
func TestConfluenceReconcileSeesMovesLabelsAndReplacedFiles(t *testing.T) {
	f := newConfFixture(t)
	p := f.pages["1001"]
	p.Parent = "1002"
	p.Attachments = []confAttachment{{ID: "a1", Title: "plan.png", MimeType: "image/png", FileSize: "100", When: "2026-07-01T00:00:00.000Z"}}
	client := f.start()
	db := newMirror(t)
	run := func(o Options) []string {
		t.Helper()
		f.resetCounters()
		var logs []string
		o.ConfluenceClient, o.Log = client, func(l string) { logs = append(logs, l) }
		if _, err := RunConfluence(context.Background(), confCfg([]string{"AAA"}), db.DB, o); err != nil {
			t.Fatal(err)
		}
		return logs
	}
	run(Options{Full: true})
	for _, step := range []struct {
		why    string
		change func()
		want   string // parent, labels, file size; "" = nothing read
	}{
		{"nothing changed", func() {}, ""},
		{"parent", func() { p.Parent = "" }, `|["alpha"]|100`},
		{"labels", func() { p.Labels = []string{"zeta", "<b>"} }, `|["\u003cb\u003e","zeta"]|100`},
		{"attachments", func() { p.Attachments[0].FileSize, p.Attachments[0].When = "999", "2026-09-01T00:00:00.000Z" }, `|["\u003cb\u003e","zeta"]|999`},
		{"parent", func() { p.Parent = "1002" }, `1002|["\u003cb\u003e","zeta"]|999`},
		{"parent", func() { p.Parent, p.HideParent = "folder-1", true }, `folder-1|["\u003cb\u003e","zeta"]|999`},
		// Out of a folder, into another one, and to the top (GDK-2244): the
		// ancestors of the last two are the same as those of the first.
		{"parent", func() { p.Parent, p.HideParent = "1002", false }, `1002|["\u003cb\u003e","zeta"]|999`},
		{"parent", func() { p.Parent, p.HideParent = "folder-1", true }, `folder-1|["\u003cb\u003e","zeta"]|999`},
		{"parent", func() { p.Parent = "folder-2" }, `folder-2|["\u003cb\u003e","zeta"]|999`},
		{"parent", func() { p.Parent, p.HideParent = "", false }, `|["\u003cb\u003e","zeta"]|999`},
	} {
		if step.why == "nothing changed" {
			p.Labels = []string{"alpha"}
			run(Options{Full: true})
		}
		f.mu.Lock()
		step.change()
		f.mu.Unlock()
		logs := run(Options{Reconcile: true})
		if step.want == "" {
			if got := f.bodyFetches(); len(got) != 0 {
				t.Errorf("%s: read %v", step.why, got)
			}
			continue
		}
		if !containsString(logs, "confluence: reconcile scan refetch reasons "+step.why+"=1") {
			t.Errorf("%s: no such reason in the log:\n%s", step.why, strings.Join(logs, "\n"))
		}
		var got string
		if err := db.raw(t).QueryRow(`
			SELECT COALESCE(p.parent_id, '') || '|' || p.labels || '|' || a.size
			FROM pages p JOIN attachments a ON a.item_id = p.item_id WHERE p.item_id = 'confluence:1001'`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != step.want {
			t.Errorf("%s: stored %s, want %s", step.why, got, step.want)
		}
		run(Options{Reconcile: true})
		if again := f.bodyFetches(); len(again) != 0 {
			t.Errorf("%s: the next scan read %v again", step.why, again)
		}
	}
}
