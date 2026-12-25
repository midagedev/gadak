// Package cloudtest dresses a Confluence or Jira fake as Atlassian Cloud.
// Test-only.
//
// The Confluence fakes in this repository keep their pages in the v1 shape. A fake
// that also serves v1 the way the client asks for it stays green when Cloud
// stops doing so, which is how the removal of those routes went unseen
// (GDK-2129). Behind Wrap the removed routes answer Cloud's 410 and the REST v2
// routes answer from the same fake. jira.go does the same for Jira.
package cloudtest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

const (
	v1 = "/wiki/rest/api"
	v2 = "/wiki/api/v2"
)

// removed are the v1 routes Cloud answers 410, as measured on 2026-12-23
// (reads) and as absent from its published v1 specification (writes).
var removed = []struct {
	methods string
	path    *regexp.Regexp
}{
	{"GET", regexp.MustCompile(`^/wiki/rest/api/space(/[^/]+)?$`)},
	{"GET PUT DELETE", regexp.MustCompile(`^/wiki/rest/api/content/\d[^/]*$`)},
	{"GET POST", regexp.MustCompile(`^/wiki/rest/api/content$`)},
	{"GET", regexp.MustCompile(`^/wiki/rest/api/content/[^/]+/(version|label|child/comment|child/attachment)$`)},
}

type obj = map[string]any

type cloud struct {
	fake   http.Handler
	mu     sync.Mutex
	spaces map[string]obj    // v2 space id → v1 space row
	users  map[string]string // account id → display name
}

// Wrap serves fake as Atlassian Cloud.
// Requests outside the translated routes reach fake untouched.
func Wrap(fake http.Handler) http.Handler {
	return &cloud{fake: fake, spaces: map[string]obj{}, users: map[string]string{}}
}

func (c *cloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if c.serveJira(w, r) {
		return
	}
	path := r.URL.Path
	if rest, ok := strings.CutPrefix(path, v2+"/"); ok {
		c.serveV2(w, r, strings.Split(rest, "/"))
		return
	}
	if path == v1+"/user/bulk" {
		c.serveUsers(w, r)
		return
	}
	for _, rt := range removed {
		if strings.Contains(rt.methods, r.Method) && rt.path.MatchString(path) {
			reply(w, http.StatusGone, obj{"statusCode": 410, "message": "GoneException: This deprecated endpoint has been removed."})
			return
		}
	}
	c.fake.ServeHTTP(w, r)
}

func (c *cloud) serveV2(w http.ResponseWriter, r *http.Request, seg []string) {
	route := r.Method + " " + seg[0]
	if len(seg) == 3 {
		route += " " + seg[2]
	}
	id := ""
	if len(seg) > 1 {
		id = seg[1]
	}
	switch {
	case route == "GET spaces" && id != "":
		c.mu.Lock()
		sp, ok := c.spaces[id]
		c.mu.Unlock()
		if !ok {
			reply(w, http.StatusNotFound, obj{"errors": []obj{{"status": 404, "code": "NOT_FOUND"}}})
			return
		}
		reply(w, http.StatusOK, c.space(sp))
	case route == "GET spaces" && r.URL.Query().Has("keys"):
		var sp obj
		res := c.ask(r, http.MethodGet, "/space/"+url.PathEscape(r.URL.Query().Get("keys"))+"?expand=homepage", nil)
		if res.Code == http.StatusNotFound {
			reply(w, http.StatusOK, obj{"results": []obj{}})
		} else if decode(w, res, &sp) {
			reply(w, http.StatusOK, obj{"results": []obj{c.space(sp)}})
		}
	case route == "GET spaces":
		c.list(w, r, "/space?limit=100&expand=homepage", c.space)
	case route == "GET pages versions":
		c.list(w, r, "/content/"+id+"/version?limit=100", c.version)
	case route == "GET pages attachments":
		c.list(w, r, "/content/"+id+"/child/attachment?limit=100", c.attachment)
	case route == "GET pages footer-comments", route == "GET footer-comments children":
		c.list(w, r, "/content/"+id+"/child/comment?expand=body.atlas_doc_format,version&limit=100", c.comment)
	case route == "GET pages inline-comments", route == "GET inline-comments children":
		reply(w, http.StatusOK, obj{"results": []obj{}})
	case route == "GET pages" && id != "":
		var p obj
		if decode(w, c.ask(r, http.MethodGet, "/content/"+id+"?expand=body.atlas_doc_format,version,space,ancestors,metadata.labels", nil), &p) {
			reply(w, http.StatusOK, c.page(p))
		}
	case route == "GET pages" && r.URL.Query().Has("id"):
		rows := []obj{}
		for _, id := range strings.Split(r.URL.Query().Get("id"), ",") {
			var p obj
			// A page that cannot be read is left out of the answer.
			if res := c.ask(r, http.MethodGet, "/content/"+id+"?expand=ancestors", nil); res.Code < 300 && json.Unmarshal(res.Body.Bytes(), &p) == nil {
				rows = append(rows, c.page(p))
			}
		}
		reply(w, http.StatusOK, obj{"results": rows})
	case route == "GET footer-comments" && id != "":
		var cm obj
		if decode(w, c.ask(r, http.MethodGet, "/content/"+id+"?expand=ancestors", nil), &cm) {
			out := c.comment(cm)
			if anc, _ := cm["ancestors"].([]any); len(anc) > 0 {
				out["pageId"] = anc[0].(obj)["id"]
			}
			reply(w, http.StatusOK, out)
		}
	case route == "POST pages", route == "PUT pages", route == "POST footer-comments":
		c.write(w, r, route, id)
	default:
		reply(w, http.StatusNotFound, obj{"message": "no such v2 route: " + r.Method + " " + r.URL.Path})
	}
}

// write checks the fields v2 requires, then hands the fake its v1 body.
func (c *cloud) write(w http.ResponseWriter, r *http.Request, route, id string) {
	var in obj
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		reply(w, http.StatusBadRequest, obj{"message": err.Error()})
		return
	}
	need := map[string][]string{
		"POST pages":           {"spaceId", "title", "body"},
		"PUT pages":            {"id", "status", "title", "body", "version"},
		"POST footer-comments": {"pageId", "body"},
	}[route]
	for _, k := range need {
		if in[k] == nil {
			reply(w, http.StatusBadRequest, obj{"message": "missing " + k})
			return
		}
	}
	body, _ := in["body"].(obj)
	out := obj{"body": obj{"atlas_doc_format": body}}
	method, path, shape := http.MethodPost, "/content", c.page
	if route == "POST footer-comments" {
		out["type"], out["container"], shape = "comment", obj{"id": in["pageId"], "type": "page"}, c.comment
	} else {
		out["type"], out["title"] = "page", in["title"]
	}
	if route == "POST pages" {
		c.mu.Lock()
		out["space"] = c.spaces[fmt.Sprint(in["spaceId"])]
		c.mu.Unlock()
		if in["parentId"] != nil {
			out["ancestors"] = []obj{{"id": in["parentId"]}}
		}
	}
	if route == "PUT pages" {
		method, path, out["version"] = http.MethodPut, "/content/"+id, in["version"]
	}
	var written obj
	if decode(w, c.ask(r, method, path, out), &written) {
		reply(w, http.StatusOK, shape(written))
	}
}

func (c *cloud) serveUsers(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	rows := []obj{}
	for _, id := range r.URL.Query()["accountId"] {
		if name, ok := c.users[id]; ok {
			rows = append(rows, obj{"accountId": id, "displayName": name})
		}
	}
	reply(w, http.StatusOK, obj{"results": rows})
}

// ask puts one Confluence v1 request to the fake.
func (c *cloud) ask(r *http.Request, method, path string, body obj) *httptest.ResponseRecorder {
	return c.askAt(r, method, v1+path, body)
}

// askAt puts one request to the fake with the caller's credential.
func (c *cloud) askAt(r *http.Request, method, path string, body obj) *httptest.ResponseRecorder {
	var rd io.Reader = http.NoBody
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequestWithContext(r.Context(), method, path, rd)
	req.Header = r.Header.Clone()
	rec := httptest.NewRecorder()
	c.fake.ServeHTTP(rec, req)
	return rec
}

// list serves one page of the fake's listing, passing its paging on: _links.next
// where the fake gives one, start/limit where it answers a full page.
func (c *cloud) list(w http.ResponseWriter, r *http.Request, path string, shape func(obj) obj) {
	start := 0
	if cur := r.URL.Query().Get("cursor"); strings.HasPrefix(cur, "/") {
		path = cur
	} else {
		start, _ = strconv.Atoi(cur)
		path += "&start=" + strconv.Itoa(start)
	}
	var page struct {
		Results []obj `json:"results"`
		Links   struct {
			Next string `json:"next"`
		} `json:"_links"`
	}
	if !decode(w, c.ask(r, http.MethodGet, path, nil), &page) {
		return
	}
	rows := make([]obj, 0, len(page.Results))
	for _, row := range page.Results {
		rows = append(rows, shape(row))
	}
	links := obj{}
	cursor := ""
	if _, next, ok := strings.Cut(page.Links.Next, "/rest/api"); ok {
		cursor = next
	} else if len(rows) >= 100 {
		cursor = strconv.Itoa(start + len(rows))
	}
	if cursor != "" {
		links["next"] = r.URL.Path + "?cursor=" + url.QueryEscape(cursor)
	}
	reply(w, http.StatusOK, obj{"results": rows, "_links": links})
}

func (c *cloud) space(sp obj) obj {
	id := c.noteSpace(sp)
	out := obj{"id": id, "key": sp["key"], "name": sp["name"], "type": sp["type"]}
	if home, _ := sp["homepage"].(obj); home != nil {
		out["homepageId"] = home["id"]
	}
	return out
}

func (c *cloud) noteSpace(sp obj) string {
	id := fmt.Sprintf("space-%v", sp["key"])
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.spaces[id]; !ok || sp["type"] != nil {
		c.spaces[id] = sp
	}
	return id
}

func (c *cloud) version(v obj) obj {
	out := obj{"number": v["number"], "createdAt": v["when"], "message": v["message"], "minorEdit": v["minorEdit"]}
	if by, _ := v["by"].(obj); by != nil {
		id, _ := by["accountId"].(string)
		name, _ := by["displayName"].(string)
		out["authorId"] = id
		c.mu.Lock()
		c.users[id] = name
		c.mu.Unlock()
	}
	return out
}

func (c *cloud) row(v obj) obj {
	ver, _ := v["version"].(obj)
	out := obj{"id": v["id"], "status": v["status"], "title": v["title"], "version": c.version(ver)}
	if v["body"] != nil {
		out["body"] = v["body"]
	}
	return out
}

func (c *cloud) comment(cm obj) obj { return c.row(cm) }

func (c *cloud) page(p obj) obj {
	out := c.row(p)
	if sp, _ := p["space"].(obj); sp != nil {
		out["spaceId"] = c.noteSpace(sp)
	}
	if anc, _ := p["ancestors"].([]any); len(anc) > 0 {
		out["parentId"] = anc[len(anc)-1].(obj)["id"]
	}
	if md, _ := p["metadata"].(obj); md != nil {
		out["labels"] = md["labels"]
	}
	return out
}

func (c *cloud) attachment(a obj) obj {
	out := c.row(a)
	if ext, _ := a["extensions"].(obj); ext != nil {
		out["fileSize"] = ext["fileSize"]
		if out["mediaType"] = ext["mediaType"]; out["mediaType"] == nil {
			out["mediaType"] = ext["mimeType"]
		}
	}
	return out
}

// decode reads the fake's 2xx answer into out. Any other answer, or one that is
// not JSON, goes to the client as the fake gave it.
func decode(w http.ResponseWriter, res *httptest.ResponseRecorder, out any) bool {
	if res.Code < 300 && json.Unmarshal(res.Body.Bytes(), out) == nil {
		return true
	}
	for k, vs := range res.Header() {
		w.Header()[k] = vs
	}
	w.WriteHeader(res.Code)
	_, _ = w.Write(res.Body.Bytes())
	return false
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
