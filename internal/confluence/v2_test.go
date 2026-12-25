package confluence

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// cloudSite answers the routes it is given and 410 for everything else, which
// is what Cloud does for the v1 routes it removed (GDK-2129). Keys are
// "METHOD path"; a key ending in the query it needs is matched first.
type cloudSite struct {
	routes map[string]string
	seen   []string
	bodies map[string]map[string]any
}

func (s *cloudSite) client(t *testing.T) *Client {
	t.Helper()
	s.bodies = map[string]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/wiki")
		s.seen = append(s.seen, key)
		if r.Method != http.MethodGet {
			var m map[string]any
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &m)
			s.bodies[key] = m
		}
		body, ok := s.routes[key+"?"+r.URL.RawQuery]
		if !ok {
			body, ok = s.routes[key]
		}
		switch {
		case !ok:
			w.WriteHeader(http.StatusGone)
			_, _ = io.WriteString(w, `{"statusCode":410,"message":"This deprecated endpoint has been removed."}`)
		case strings.HasPrefix(body, "404"), strings.HasPrefix(body, "409"):
			w.WriteHeader(map[string]int{"404": 404, "409": 409}[body[:3]])
			_, _ = io.WriteString(w, `{"errors":[]}`)
		default:
			_, _ = io.WriteString(w, body)
		}
	}))
	t.Cleanup(srv.Close)
	c := New(srv.URL, "user@example.invalid", "secret-token")
	c.Retries, c.Backoff, c.PauseBetween = 1, time.Millisecond, 0
	return c
}

func (s *cloudSite) count(key string) int {
	n := 0
	for _, k := range s.seen {
		if k == key {
			n++
		}
	}
	return n
}

const cloudPageJSON = `{"id":"77","status":"current","title":"Runbook","spaceId":"5","parentId":"12","parentType":"folder",
	"version":{"number":3,"createdAt":"2026-08-18T00:00:00.123Z","authorId":"acc-1"},
	"body":{"atlas_doc_format":{"representation":"atlas_doc_format","value":"{\"type\":\"doc\",\"version\":1,\"content\":[]}"}},
	"labels":{"results":[{"id":"1","name":"ops","prefix":"global"}],"meta":{"hasMore":false}}}`

func cloudRoutes() map[string]string {
	return map[string]string{
		"GET /api/v2/pages/77":    cloudPageJSON,
		"GET /api/v2/spaces/5":    `{"id":"5","key":"ENG","name":"Engineering","type":"global","homepageId":"1"}`,
		"GET /api/v2/spaces":      `{"results":[{"id":"5","key":"ENG","name":"Engineering","type":"global","homepageId":"1"}],"_links":{}}`,
		"GET /rest/api/user/bulk": `{"results":[{"accountId":"acc-1","displayName":"Ada Example"},{"accountId":"acc-2","displayName":"Bob Example"}]}`,
	}
}

func TestCloudPage(t *testing.T) {
	s := &cloudSite{routes: cloudRoutes()}
	c := s.client(t)
	for range 2 {
		p, err := c.Page(context.Background(), "77")
		if err != nil {
			t.Fatal(err)
		}
		if p.Title != "Runbook" || p.Space != (SpaceRef{Key: "ENG", Name: "Engineering"}) ||
			p.Version.Number != 3 || p.Version.When != "2026-08-18T00:00:00.123Z" ||
			p.Version.By != (User{AccountID: "acc-1", DisplayName: "Ada Example"}) {
			t.Fatalf("page = %+v", p)
		}
		if len(p.Ancestors) != 1 || p.Ancestors[0].ID != "12" || len(p.LabelNames()) != 1 || p.Body.ADFRaw() == nil {
			t.Fatalf("parent, labels or body missing: %+v", p)
		}
	}
	if n, m := s.count("GET /api/v2/spaces/5"), s.count("GET /rest/api/user/bulk"); n != 1 || m != 1 {
		t.Errorf("space asked %d times and users %d; each must be asked once", n, m)
	}
}

// A trashed page is a 404 only when the request names the status it wants.
func TestCloudPageAsksForCurrent(t *testing.T) {
	const q = "GET /api/v2/pages/77?body-format=atlas_doc_format&include-labels=true&include-version=true&status=current"
	s := &cloudSite{routes: map[string]string{q: "404", "GET /api/v2/pages/77": cloudPageJSON}}
	if _, err := s.client(t).Page(context.Background(), "77"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestCloudPageParents(t *testing.T) {
	r := cloudRoutes()
	r["GET /api/v2/pages"] = `{"results":[{"id":"77","parentId":"12","parentType":"folder"},{"id":"78","parentId":null}],"_links":{}}`
	s := &cloudSite{routes: r}
	c := s.client(t)
	ids := []string{"77", "78", "79"}
	for i := range v2PageSize {
		ids = append(ids, strconv.Itoa(1000+i))
	}
	got, err := c.PageParents(context.Background(), ids)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"77": "12", "78": ""}; !maps.Equal(got, want) {
		t.Errorf("parents = %v, want %v: a page the answer leaves out is not one at the top", got, want)
	}
	if n := s.count("GET /api/v2/pages"); n != 2 {
		t.Errorf("%d requests for %d pages, want 2", n, len(ids))
	}
	if got, err := c.PageParents(context.Background(), nil); err != nil || len(got) != 0 || s.count("GET /api/v2/pages") != 2 {
		t.Errorf("no pages: %v, %v, and a request was sent", got, err)
	}
}

func TestCloudSpaces(t *testing.T) {
	r := cloudRoutes()
	r["GET /api/v2/spaces?limit=250"] = `{"results":[{"id":"5","key":"ENG","name":"Engineering","type":"global","homepageId":"1"}],"_links":{"next":"/wiki/api/v2/spaces?limit=250&cursor=x"}}`
	r["GET /api/v2/spaces?limit=250&cursor=x"] = `{"results":[{"id":"6","key":"~me","name":"Me","type":"personal"}],"_links":{}}`
	r["GET /api/v2/spaces?keys=NOPE"] = `{"results":[],"_links":{}}`
	c := (&cloudSite{routes: r}).client(t)
	all, err := c.Spaces(context.Background())
	if err != nil || len(all) != 2 || all[0].Homepage == nil || all[0].Homepage.ID != "1" || all[1].Homepage != nil {
		t.Fatalf("spaces = %+v, %v", all, err)
	}
	if sp, err := c.Space(context.Background(), "ENG"); err != nil || sp.Name != "Engineering" {
		t.Fatalf("space = %+v, %v", sp, err)
	}
	if _, err := c.Space(context.Background(), "NOPE"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown key: %v, want ErrNotFound", err)
	}
}

func TestCloudCommentsMergeFooterAndInline(t *testing.T) {
	row := func(id, by string) string {
		return `{"id":"` + id + `","version":{"number":1,"createdAt":"2026-08-18T00:00:00.000Z","authorId":"` + by + `"}}`
	}
	list := func(rows ...string) string { return `{"results":[` + strings.Join(rows, ",") + `],"_links":{}}` }
	r := cloudRoutes()
	r["GET /api/v2/pages/77/footer-comments"] = list(row("f1", "acc-1"))
	r["GET /api/v2/footer-comments/f1/children"] = list(row("f2", "acc-2"))
	r["GET /api/v2/pages/77/inline-comments"] = list(row("i1", "acc-2"))
	r["GET /api/v2/inline-comments/i1/children"] = list(row("i2", "acc-1"))
	r["GET /api/v2/footer-comments/i1"] = "404"
	r["GET /api/v2/inline-comments/i1"] = `{"id":"i1","pageId":"77"}`
	c := (&cloudSite{routes: r}).client(t)
	cms, err := c.Comments(context.Background(), "77")
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, cm := range cms {
		got += cm.ID + "<" + cm.ParentID + " " + cm.Version.By.DisplayName + ";"
	}
	if want := "f1< Ada Example;f2<f1 Bob Example;i1< Bob Example;i2<i1 Ada Example;"; got != want {
		t.Fatalf("comments = %s\nwant       %s", got, want)
	}
	if id, err := c.CommentPage(context.Background(), "i1"); err != nil || id != "77" {
		t.Fatalf("comment page = %q, %v", id, err)
	}
}

func TestCloudVersionsAndAttachments(t *testing.T) {
	r := cloudRoutes()
	r["GET /api/v2/pages/77/versions"] = `{"results":[{"number":2,"createdAt":"b","authorId":"acc-2","minorEdit":true},{"number":1,"createdAt":"a","authorId":"acc-1","message":"first"}],"_links":{}}`
	r["GET /api/v2/pages/77/attachments"] = `{"results":[{"id":"att9","title":"a.png","mediaType":"image/png","fileSize":42,"version":{"number":1,"createdAt":"a","authorId":"acc-1"}}],"_links":{}}`
	r["GET /rest/api/content/77/child/attachment/att9/download"] = "bytes"
	c := (&cloudSite{routes: r}).client(t)
	vs, err := c.PageVersions(context.Background(), "77")
	if err != nil || len(vs) != 2 || vs[0].Number != 1 || vs[0].Message != "first" || vs[1].By.DisplayName != "Bob Example" || !vs[1].MinorEdit {
		t.Fatalf("versions = %+v, %v", vs, err)
	}
	as, err := c.Attachments(context.Background(), "77")
	if err != nil || len(as) != 1 || as[0].MIMEType() != "image/png" || as[0].Size() != 42 || as[0].Version.By.DisplayName != "Ada Example" {
		t.Fatalf("attachments = %+v, %v", as, err)
	}
	res, err := c.AttachmentStream(context.Background(), "77", "att9", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if b, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusOK || string(b) != "bytes" {
		t.Fatalf("download = %d %q", res.StatusCode, b)
	}
}

func TestCloudWrites(t *testing.T) {
	r := cloudRoutes()
	r["POST /api/v2/pages"] = `{"id":"77"}`
	r["PUT /api/v2/pages/77"] = `{"id":"77"}`
	r["POST /api/v2/footer-comments"] = `{"id":"f9","version":{"number":1}}`
	s := &cloudSite{routes: r}
	c := s.client(t)
	const adf = `{"type":"doc","version":1,"content":[]}`
	if p, err := c.CreatePage(context.Background(), "ENG", "New", adf, "12"); err != nil || p.Title != "Runbook" {
		t.Fatalf("create = %+v, %v (the result must be the origin's read)", p, err)
	}
	if _, err := c.UpdatePage(context.Background(), "77", "Next", adf, 4); err != nil {
		t.Fatal(err)
	}
	if cm, err := c.AddPageComment(context.Background(), "77", adf); err != nil || cm.ID != "f9" {
		t.Fatalf("comment = %+v, %v", cm, err)
	}
	for key, want := range map[string]string{
		"POST /api/v2/pages":           `{"body":{"representation":"atlas_doc_format","value":"{\"type\":\"doc\",\"version\":1,\"content\":[]}"},"parentId":"12","spaceId":"5","status":"current","title":"New"}`,
		"PUT /api/v2/pages/77":         `{"body":{"representation":"atlas_doc_format","value":"{\"type\":\"doc\",\"version\":1,\"content\":[]}"},"id":"77","status":"current","title":"Next","version":{"number":4}}`,
		"POST /api/v2/footer-comments": `{"body":{"representation":"atlas_doc_format","value":"{\"type\":\"doc\",\"version\":1,\"content\":[]}"},"pageId":"77"}`,
	} {
		if b, _ := json.Marshal(s.bodies[key]); string(b) != want {
			t.Errorf("%s sent %s\nwant %s", key, b, want)
		}
	}
	r["PUT /api/v2/pages/77"] = "409"
	if _, err := c.UpdatePage(context.Background(), "77", "Next", adf, 4); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale version: %v, want ErrConflict", err)
	}
}

// The tracker's wiki implements v1 only: no request of its client may leave it.
func TestTrackerClientStaysOnV1(t *testing.T) {
	var v2 []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/api/v2/") || strings.HasSuffix(r.URL.Path, "/user/bulk") {
			v2 = append(v2, r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"id":"1","results":[]}`)
	}))
	defer srv.Close()
	c := NewTracker(srv.URL, "u", "t")
	c.PauseBetween = 0
	ctx := context.Background()
	_, _ = c.Spaces(ctx)
	_, _ = c.Space(ctx, "LOC")
	_, _ = c.Page(ctx, "1")
	_, _ = c.PageVersions(ctx, "1")
	_, _ = c.Comments(ctx, "1")
	_, _ = c.CommentPage(ctx, "1")
	_, _ = c.Attachments(ctx, "1")
	_, _ = c.CreatePage(ctx, "LOC", "t", "{}", "")
	_, _ = c.UpdatePage(ctx, "1", "t", "{}", 2)
	_, _ = c.AddPageComment(ctx, "1", "{}")
	if res, err := c.AttachmentStream(ctx, "1", "2", nil); err == nil {
		res.Body.Close()
	}
	if len(v2) > 0 {
		t.Fatalf("tracker client asked for %v", v2)
	}
}
