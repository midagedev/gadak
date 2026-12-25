package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/midagedev/gadak/internal/adf"
	"github.com/midagedev/gadak/internal/cloudtest"
	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/store"
)

// fakeJira is the smallest Jira Cloud that drives the CLI's write paths, and it
// records what was sent so a test can assert on the request rather than only on
// the printed line. The issue it hands back on the re-read is deliberately
// *different* from the seeded row (status 완료), which is how a test proves the
// write refreshed the mirror instead of reprinting what was already there.
type createdIssue struct {
	key, id, project, summary, typeID, typeName string
	labels                                      []string
}

type fakeJira struct {
	*httptest.Server
	mu     sync.Mutex // a re-read sends several requests at once
	t      *testing.T
	calls  []string
	bodies map[string]string

	// create support (additive; existing write tests never hit these paths)
	created          map[string]createdIssue
	createBodies     []string // every POST /issue body, in order (bodies map keeps only the last)
	lastCreatedKey   string
	nextCreateN      int
	failNthCreate    int  // 1-based; 0 = never fail
	skipCreateReread bool // POST /issue succeeds but /search/jql ignores the new key
	rereadStatus     int  // when non-zero, POST /search/jql fails with this status

	// attach support (additive; existing write tests never hit these paths)
	uploads       []recordedUpload
	failNthAttach int // 1-based; 0 = never fail
	// attachmentBytes is what GET /attachment/content/<id> answers (GDK-1610).
	attachmentBytes map[string]string

	// lang selects localized catalog names the way internal/sync/sync_test.go
	// statusesJSON does. Priority ids stay stable; names follow the account
	// language. The sync fake's /priority list is still English-only — this
	// CLI fake does not inherit that gap.
	lang string

	// transitionsJSON overrides GET /transitions. Empty keeps the default
	// Korean-named Start work / Close pair the existing write tests rely on.
	transitionsJSON string

	// searchUsers, when set, answers GET /user/search for the query string.
	// Default (nil) is the Marco Reyes hit TestAssignResolvesEmailAndUnassigns
	// uses. searchQueries records every query, including cache-miss origin calls.
	searchUsers   func(query string) string
	searchQueries []string

	// editMeta is the fields object GET /issue/{key}/editmeta answers inside
	// {"fields": …}. Empty is {}. Matches the server fake's shape so CLI
	// --editmeta tests drive the same Jira document web handleEditMeta parses.
	editMeta string

	// versionsJSON overrides GET /project/{key}/versions. Empty keeps the
	// default catalog TestEditFixVersion* relies on (id 10012 = v2.5).
	versionsJSON string

	// linkTypesJSON overrides GET /issueLinkType. Empty keeps the Blocks
	// catalog TestLink* relies on (id 10000, outward "blocks").
	linkTypesJSON string

	// deletedLinks records every DELETE /issueLink/{id}, in order (GDK-1205).
	deletedLinks []string

	// refreshComments, when set, is a raw JSON array of jira.Comment objects
	// the /search/jql re-read returns inline as fields.comment — the shape a
	// real Jira hands back — so a write-through test can assert which
	// comments the mirror holds after the refresh (GDK-1647).
	refreshComments string

	// deletedComments records every DELETE /issue/{key}/comment/{id}, in
	// order (GDK-1647).
	deletedComments []string

	// claim support (additive; GDK-591 — existing write tests never hit
	// these paths). Atlassian Cloud has no claim route, so the default is
	// the 404 that flips the CLI onto its two-call fallback.
	claimStatus int // 0 = 404, "no route on this origin", like Cloud
	// edits are the scalar fields of the last PUT /issue/NMB-1 (recordEdit).
	edits map[string]json.RawMessage
	// issueStatusJSON overrides GET /issue/{key}?fields=status,assignee —
	// the fallback's read. Empty keeps NMB-1 in progress, held by Dana
	// (acc-hc), matching the mirror fixture.
	issueStatusJSON string
	// createMetaJSON overrides GET /issue/createmeta (the write-gap round's
	// sole-catalog and duplicate-type-name tests). Empty keeps the default
	// NMB + GDK payload below.
	createMetaJSON string
	// intercept answers a request itself when it returns true; the call and
	// its body are recorded either way.
	intercept func(w http.ResponseWriter, tag string) bool

	// description is NMB-1's body, on search and on GET
	// /issue/NMB-1?fields=description; a PUT replaces it. descriptionStatus,
	// when non-zero, fails that GET.
	description       string
	descriptionStatus int
}

// nmb1DescriptionADF is the body mirror() caches and the fake starts with.
const nmb1DescriptionADF = `{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"retry drops the key"}]}]}`

// recordEdit keeps the scalar fields of a PUT /issue/NMB-1 so the re-read
// shows them: the fake honours writes the way Jira does, because the CLI
// now compares the refreshed row against what it asked (GDK-1645) and a
// fixture that never moves reads as an origin that dropped the write.
// Summary, priority, parent and duedate — the fields verifyEditLanded reads.
func (f *fakeJira) recordEdit(body []byte) {
	var put struct {
		Fields map[string]json.RawMessage `json:"fields"`
	}
	if json.Unmarshal(body, &put) != nil {
		return
	}
	if f.edits == nil {
		f.edits = map[string]json.RawMessage{}
	}
	if d, ok := put.Fields["description"]; ok {
		f.description = string(d)
	}
	for _, k := range []string{"summary", "priority", "parent", "duedate"} {
		if v, ok := put.Fields[k]; ok {
			f.edits[k] = v
		}
	}
}

// nmb1Summary is NMB-1's summary on re-read: the last PUT's when there was
// one, the fixture's otherwise.
func (f *fakeJira) nmb1Summary() string {
	if v, ok := f.edits["summary"]; ok {
		return string(v)
	}
	return `"batch worker drops the last page"`
}

// nmb1Edits renders the other recorded edits as leading JSON members of
// NMB-1's fields object; the fixture after them never restates these keys.
func (f *fakeJira) nmb1Edits() string {
	var sb strings.Builder
	for k, v := range f.edits {
		if k == "summary" {
			continue
		}
		if k == "priority" {
			// The PUT carries {"id":N}; the re-read names it from the catalog.
			var p struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(v, &p)
			var cat []struct{ ID, Name string }
			_ = json.Unmarshal(f.prioritiesJSON(), &cat)
			name := p.ID
			for _, c := range cat {
				if c.ID == p.ID {
					name = c.Name
				}
			}
			v, _ = json.Marshal(map[string]string{"id": p.ID, "name": name})
		}
		sb.WriteString(fmt.Sprintf("%q:%s,", k, v))
	}
	return sb.String()
}

// recordedUpload is one multipart POST /issue/{key}/attachments the fake saw.
type recordedUpload struct {
	Key      string
	Filename string
	Content  string
	Token    string
}

func newFakeJira(t *testing.T) *fakeJira {
	f := &fakeJira{t: t, bodies: map[string]string{}, created: map[string]createdIssue{},
		attachmentBytes: map[string]string{}, nextCreateN: 42, description: nmb1DescriptionADF}
	f.Server = httptest.NewServer(cloudtest.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.route(w, r)
	})))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeJira) route(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/rest/api/3")
	tag := r.Method + " " + path
	f.calls = append(f.calls, tag)
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if len(body) > 0 {
		f.bodies[tag] = string(body)
	}
	if r.Method == http.MethodPut && path == "/issue/NMB-1" {
		f.recordEdit(body)
	}
	if r.Header.Get("Authorization") == "" {
		f.t.Errorf("%s: no Authorization header", tag)
	}
	w.Header().Set("Content-Type", "application/json")
	if f.intercept != nil && f.intercept(w, tag) {
		return
	}
	switch {
	case path == "/status":
		_, _ = w.Write([]byte(`[{"id":"3","name":"진행 중","statusCategory":{"key":"indeterminate"}},
			{"id":"10001","name":"완료","statusCategory":{"key":"done"}}]`))
	case path == "/priority":
		_, _ = w.Write(f.prioritiesJSON())
	case path == "/resolution":
		_, _ = w.Write([]byte(`[{"id":"10000","name":"Done"},{"id":"10002","name":"Won't Do"}]`))
	case path == "/search/jql":
		if f.rereadStatus != 0 {
			w.WriteHeader(f.rereadStatus)
			return
		}
		jql := ""
		if raw := f.bodies[tag]; raw != "" {
			var body struct {
				JQL string `json:"jql"`
			}
			_ = json.Unmarshal([]byte(raw), &body)
			jql = body.JQL
		}
		for key, ci := range f.created {
			if strings.Contains(jql, `"`+key+`"`) {
				f.writeCreatedSearch(w, ci)
				return
			}
		}
		_, _ = w.Write([]byte(`{"issues":[{"id":"1001","key":"NMB-1","fields":{` + f.nmb1Edits() + `
			"summary":` + f.nmb1Summary() + `,"description":` + f.description + `,
			"status":{"id":"10001","name":"완료","statusCategory":{"key":"done"}},
			"project":{"key":"NMB"},"issuetype":{"id":"10004","name":"Bug"},
			"assignee":{"accountId":"acc-hc","displayName":"Dana Whitfield"},
			"created":"2026-07-01T00:00:00.000+0900","updated":"2026-08-04T12:00:00.000+0900"` + f.commentField() + `
		}}],"isLast":true}`))
	case strings.HasSuffix(path, "/transitions") && r.Method == http.MethodGet:
		if f.transitionsJSON != "" {
			_, _ = w.Write([]byte(f.transitionsJSON))
			return
		}
		_, _ = w.Write([]byte(`{"transitions":[
			{"id":"21","name":"Start work","to":{"id":"3","name":"진행 중","statusCategory":{"key":"indeterminate"}}},
			{"id":"31","name":"Close","to":{"id":"10001","name":"완료","statusCategory":{"key":"done"}}}]}`))
	case strings.HasSuffix(path, "/comment") && r.Method == http.MethodPost:
		_, _ = w.Write([]byte(`{"id":"c-99","author":{"displayName":"Dana Whitfield"},
			"body":{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"checked"}]}]},
			"created":"2026-08-04T12:00:00.000+0900"}`))
	case commentPathID(path) != "" && r.Method == http.MethodPut:
		// Comment edit (GDK-1647): echo the comment back the way Jira does,
		// same id and the body as sent.
		id := commentPathID(path)
		body := json.RawMessage(`{"type":"doc","version":1,"content":[]}`)
		if raw, ok := f.bodies[tag]; ok {
			var req struct {
				Body json.RawMessage `json:"body"`
			}
			if err := json.Unmarshal([]byte(raw), &req); err == nil && len(req.Body) > 0 {
				body = req.Body
			}
		}
		_, _ = w.Write([]byte(`{"id":"` + id + `","author":{"displayName":"Dana Whitfield"},
			"body":` + string(body) + `,"updated":"2026-08-05T09:00:00.000+0900"}`))
	case commentPathID(path) != "" && r.Method == http.MethodDelete:
		f.deletedComments = append(f.deletedComments, commentPathID(path))
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(path, "/attachment/content/") && r.Method == http.MethodGet:
		// GDK-1610: `attach get` reads bytes over this path on every
		// Jira-shaped origin. The id is the tail; unknown ids 404.
		id := strings.TrimPrefix(path, "/attachment/content/")
		blob, ok := f.attachmentBytes[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte(blob))
	case path == "/myself" && r.Method == http.MethodGet:
		_, _ = w.Write([]byte(`{"accountId":"acc-me","displayName":"Agent Me","emailAddress":"agent@example.com"}`))
	case strings.HasSuffix(path, "/claim") && r.Method == http.MethodPost:
		status := f.claimStatus
		if status == 0 {
			status = http.StatusNotFound // Cloud: the route does not exist
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"errorMessages":["no claim route on this origin"]}`))
	case path == "/user/search":
		q := r.URL.Query().Get("query")
		f.searchQueries = append(f.searchQueries, q)
		if f.searchUsers != nil {
			body := f.searchUsers(q)
			if body == "" {
				body = "[]"
			}
			_, _ = w.Write([]byte(body))
			return
		}
		_, _ = w.Write([]byte(`[{"accountId":"acc-mr","displayName":"Marco Reyes","emailAddress":"marco@example.com","active":true}]`))
	case path == "/issue" && r.Method == http.MethodPost:
		f.handleCreateIssue(w)
	case strings.HasSuffix(path, "/attachments") && r.Method == http.MethodPost:
		f.handleAttach(w, r, path, body)
	case path == "/issue/createmeta":
		raw := f.createMetaJSON
		if raw == "" {
			raw = `{"projects":[
				{"key":"NMB","name":"Numbers","issuetypes":[
					{"id":"10001","name":"Task"},
					{"id":"10002","name":"작업"},
					{"id":"10004","name":"Bug"}]},
				{"key":"GDK","name":"Gadak","issuetypes":[
					{"id":"10001","name":"Task"}]}
			]}`
		}
		_, _ = w.Write([]byte(raw))
	case strings.HasSuffix(path, "/editmeta"):
		raw := f.editMeta
		if raw == "" {
			raw = "{}"
		}
		_, _ = w.Write([]byte(`{"fields":` + raw + `}`))
	case strings.HasPrefix(path, "/project/") && strings.HasSuffix(path, "/versions") && r.Method == http.MethodGet:
		raw := f.versionsJSON
		if raw == "" {
			raw = `[{"id":"10012","name":"v2.5","released":true,"archived":false},{"id":"10013","name":"v2.6","released":false,"archived":false}]`
		}
		_, _ = w.Write([]byte(raw))
	case path == "/issueLinkType" && r.Method == http.MethodGet:
		raw := f.linkTypesJSON
		if raw == "" {
			raw = `{"issueLinkTypes":[{"id":"10000","name":"Blocks","outward":"blocks","inward":"is blocked by"}]}`
		}
		_, _ = w.Write([]byte(raw))
	case path == "/issueLink" && r.Method == http.MethodPost:
		w.WriteHeader(http.StatusCreated)
	case strings.HasPrefix(path, "/issueLink/") && r.Method == http.MethodDelete:
		f.deletedLinks = append(f.deletedLinks, strings.TrimPrefix(path, "/issueLink/"))
		w.WriteHeader(http.StatusNoContent)
	// Last on purpose: a bare GET /issue/{key} must not shadow createmeta,
	// editmeta or any other /issue/…/… subroute above.
	case strings.HasPrefix(path, "/issue/") && r.Method == http.MethodGet && !strings.Contains(strings.TrimPrefix(path, "/issue/"), "/"):
		raw := f.issueStatusJSON
		if r.URL.Query().Get("fields") == "description" {
			if f.descriptionStatus != 0 {
				w.WriteHeader(f.descriptionStatus)
				return
			}
			raw = `{"id":"1001","key":"NMB-1","fields":{"description":` + f.description + `}}`
		}
		if raw == "" {
			raw = `{"fields":{"status":{"id":"3","name":"진행 중","statusCategory":{"key":"indeterminate"}},
				"assignee":{"accountId":"acc-hc","displayName":"Dana Whitfield"}}}`
		}
		_, _ = w.Write([]byte(raw))
	default:
		// transitions POST and assignee PUT answer 204, like Jira.
		w.WriteHeader(http.StatusNoContent)
	}
}

// commentPathID returns the comment id of /issue/{key}/comment/{id}, or ""
// for anything else — the guard the comment edit/delete routes switch on.
func commentPathID(path string) string {
	rest, ok := strings.CutPrefix(path, "/issue/")
	if !ok {
		return ""
	}
	_, id, ok := strings.Cut(rest, "/comment/")
	if !ok || id == "" || strings.Contains(id, "/") {
		return ""
	}
	return id
}

// commentField is the inline fields.comment block the /search/jql re-read
// carries when refreshComments is set: the comments verbatim plus the totals
// a real Jira states, so the sync path never falls back to a follow-up fetch.
func (f *fakeJira) commentField() string {
	if f.refreshComments == "" {
		return ""
	}
	var cs []jira.Comment
	if err := json.Unmarshal([]byte(f.refreshComments), &cs); err != nil {
		f.t.Fatalf("refreshComments fixture: %v", err)
	}
	return fmt.Sprintf(`,"comment":{"comments":%s,"total":%d,"maxResults":%d,"startAt":0}`,
		f.refreshComments, len(cs), len(cs))
}

func (f *fakeJira) handleCreateIssue(w http.ResponseWriter) {
	body := f.bodies["POST /issue"]
	f.createBodies = append(f.createBodies, body)
	if f.failNthCreate > 0 && len(f.createBodies) == f.failNthCreate {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"errorMessages":["forced create failure"]}`))
		return
	}
	var req struct {
		Fields struct {
			Project struct {
				Key string `json:"key"`
			} `json:"project"`
			IssueType struct {
				ID string `json:"id"`
			} `json:"issuetype"`
			Summary string   `json:"summary"`
			Labels  []string `json:"labels"`
		} `json:"fields"`
	}
	_ = json.Unmarshal([]byte(body), &req)
	project := req.Fields.Project.Key
	if project == "" {
		project = "NMB"
	}
	n := f.nextCreateN
	if n == 0 {
		n = 42
	}
	f.nextCreateN = n + 1
	key := project + "-" + strconv.Itoa(n)
	id := "90" + strconv.Itoa(n)
	typeName := fakeTypeName(req.Fields.IssueType.ID)
	f.lastCreatedKey = key
	if !f.skipCreateReread {
		f.created[key] = createdIssue{
			key: key, id: id, project: project, summary: req.Fields.Summary,
			typeID: req.Fields.IssueType.ID, typeName: typeName, labels: req.Fields.Labels,
		}
	}
	_, _ = w.Write([]byte(`{"id":"` + id + `","key":"` + key + `"}`))
}

func (f *fakeJira) handleAttach(w http.ResponseWriter, r *http.Request, path string, body []byte) {
	key := strings.TrimPrefix(strings.TrimSuffix(path, "/attachments"), "/issue/")
	rec := recordedUpload{Key: key, Token: r.Header.Get("X-Atlassian-Token")}
	if _, params, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err == nil {
		mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		if part, err := mr.NextPart(); err == nil {
			rec.Filename = part.FileName()
			b, _ := io.ReadAll(part)
			rec.Content = string(b)
			_ = part.Close()
		}
	}
	f.uploads = append(f.uploads, rec)
	if f.failNthAttach > 0 && len(f.uploads) == f.failNthAttach {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"errorMessages":["forced attach failure"]}`))
		return
	}
	id := strconv.Itoa(20000 + len(f.uploads))
	filename := rec.Filename
	if filename == "" {
		filename = "file"
	}
	_ = json.NewEncoder(w).Encode([]map[string]any{
		{"id": id, "filename": filename, "mimeType": "application/octet-stream", "size": len(rec.Content)},
	})
}

func fakeTypeName(id string) string {
	switch id {
	case "10002":
		return "작업"
	case "10004":
		return "Bug"
	default:
		return "Task"
	}
}

// prioritiesJSON is GET /priority. Same three ids as the English catalog;
// lang=="ko" uses Jira Cloud's Korean default names so create/edit resolve
// by the name the account actually sees.
func (f *fakeJira) prioritiesJSON() []byte {
	if f != nil && f.lang == "ko" {
		return []byte(`[{"id":"1","name":"가장 높음"},{"id":"2","name":"높음"},{"id":"3","name":"보통"}]`)
	}
	return []byte(`[{"id":"1","name":"Highest"},{"id":"2","name":"High"},{"id":"3","name":"Medium"}]`)
}

func (f *fakeJira) writeCreatedSearch(w http.ResponseWriter, ci createdIssue) {
	hit := map[string]any{
		"id":  ci.id,
		"key": ci.key,
		"fields": map[string]any{
			"summary": ci.summary,
			"status": map[string]any{
				"id": "10001", "name": "완료",
				"statusCategory": map[string]string{"key": "done"},
			},
			"project":   map[string]string{"key": ci.project},
			"issuetype": map[string]string{"id": ci.typeID, "name": ci.typeName},
			"assignee":  map[string]string{"accountId": "acc-hc", "displayName": "Dana Whitfield"},
			"created":   "2026-07-01T00:00:00.000+0900",
			"updated":   "2026-08-04T12:00:00.000+0900",
		},
	}
	if len(ci.labels) > 0 {
		hit["fields"].(map[string]any)["labels"] = ci.labels
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"issues": []any{hit}, "isLast": true})
}

func (f *fakeJira) called(tag string) bool {
	for _, c := range f.calls {
		if c == tag {
			return true
		}
	}
	return false
}

// mirror puts a one-issue mirror and a config in a throwaway GADAK_HOME, so the
// commands run exactly as they do from a shell: they find everything through
// config.Dir().
func mirror(t *testing.T, site string) *config.Config {
	t.Helper()
	home := t.TempDir()
	t.Setenv("GADAK_HOME", home)
	config.SetProfile("")
	// Pin the actor ladder's ambient rungs: a test run under Claude Code
	// inherits CLAUDECODE=1, and since the actor trailer round (2026-09-07)
	// an auto-detected actor stamps every comment body these tests assert
	// on. CI has neither marker, so this pin only makes local runs agree
	// with it — trailer tests set their own GADAK_ACTOR on top.
	t.Setenv("CLAUDECODE", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("GADAK_ACTOR", "")

	db, err := store.Open(filepath.Join(home, "gadak.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := db.UpsertSource(context.Background(), store.Source{ID: "jira", Kind: "jira", BaseURL: "https://nimbus.example.com"}); err != nil {
		t.Fatalf("source: %v", err)
	}
	if _, err := db.UpsertIssues(context.Background(), store.Batch{
		Categories: map[string]string{"3": "inprogress", "10001": "done"},
		Priorities: []string{"Highest", "High", "Medium"},
		Records: []store.IssueRecord{{
			Item: store.Item{
				ID: "jira:1001", SourceID: "jira", Kind: "issue", ExternalID: "1001", Key: "NMB-1",
				Title: "batch worker drops the last page", BodyText: "the idempotency key is dropped on retry",
				CreatedAt: "2026-07-01T00:00:00.000Z", UpdatedAt: "2026-08-01T00:00:00.000Z",
			},
			Issue: store.Issue{
				ProjectKey: "NMB", IssueType: "Bug", IssueTypeID: "10004",
				Status: "진행 중", StatusID: "3", StatusCategory: "inprogress",
				Priority: "High", Assignee: "Dana Whitfield", AssigneeID: "acc-hc",
				Labels:         []string{"batch"},
				DescriptionADF: json.RawMessage(nmb1DescriptionADF),
			},
			Comments: []store.Comment{{
				ID: "jira:c-1", ExternalID: "c-1", Author: "Marco Reyes",
				BodyText: "reproduced against the sandbox gateway", CreatedAt: "2026-07-02T00:00:00.000Z",
			}},
			Attachments: []store.Attachment{{
				ID: "jira:a-1", ExternalID: "10021", Filename: "trace.har",
				MimeType: "application/json", Size: 4096, CreatedAt: "2026-07-02T00:00:00.000Z",
			}},
			Changelog: []store.ChangeEntry{{
				ID: "jira:h-1", At: "2026-07-03T00:00:00.000Z", Author: "Dana Whitfield",
				Field: "status", FromValue: "Backlog", FromID: "1", ToValue: "진행 중", ToID: "3",
			}},
			Links: []store.Link{{Type: "Blocks", Direction: "outward", TargetKey: "NMB-2"}},
		}},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	cfg := &config.Config{Site: site, Email: "agent@example.com", Token: "token", Projects: []string{"NMB"}}
	if err := cfg.Save(); err != nil {
		t.Fatalf("config: %v", err)
	}
	return cfg
}

// builtInMirror is mirror("") plus KindStandalone. The no-site open
// tests are about an already-inited local workspace, not an empty
// connected config (GDK-454: HasCredential is true here, so open does
// not print ErrNotConfigured).
func builtInMirror(t *testing.T) *config.Config {
	t.Helper()
	cfg := mirror(t, "")
	cfg.Kind = config.KindStandalone
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// capture runs a command with stdout redirected, which is the only way to assert
// on what a CLI actually printed.
//
// The reader runs concurrently with the command, which is not a style choice:
// a pipe holds one buffer (64 KiB on this platform), and a command that
// prints more than that blocks in write() forever while the only reader waits
// for it to return. Draining after the fact worked until a document outgrew
// the buffer — `gadak retro --json` on the demo fixture did, and the test hit
// the ten-minute panic instead of an assertion (2026-09-09). Every caller of
// this helper had the same latent deadlock, so it is closed here rather than
// at the one call site that happened to trip it.
func capture(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan []byte, 1)
	go func() {
		out, _ := io.ReadAll(r)
		done <- out
	}()
	saved := os.Stdout
	os.Stdout = w
	cmdErr := fn()
	os.Stdout = saved
	_ = w.Close()
	out := <-done
	_ = r.Close()
	return string(out), cmdErr
}

func TestIssuePrintsBodyTextWhenADFEmpty(t *testing.T) {
	mirror(t, "https://unused.example.com")
	db, err := store.Open(filepath.Join(os.Getenv("GADAK_HOME"), "gadak.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertSource(context.Background(), store.Source{ID: "linear", Kind: "linear", BaseURL: "https://linear.app"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertIssues(context.Background(), store.Batch{
		Records: []store.IssueRecord{{
			Item: store.Item{
				ID: "linear:lin-desc", SourceID: "linear", Kind: "issue", ExternalID: "lin-desc",
				Key: "FIX-DESC", Title: "linear body", BodyText: "## Overview\n\nmarkdown body",
				CreatedAt: "2026-08-01T00:00:00.000Z", UpdatedAt: "2026-08-01T00:00:00.000Z",
			},
			Issue: store.Issue{ProjectKey: "FIX", StatusCategory: "new", Status: "Todo"},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := capture(t, func() error { return cmdIssue([]string{"FIX-DESC"}) })
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if !strings.Contains(out, "markdown body") {
		t.Fatalf("issue output missing linear markdown:\n%s", out)
	}
	if strings.Contains(out, `"type":"doc"`) {
		t.Fatal("must not stuff markdown into ADF")
	}
}

// GDK-1020: an issue with no description and no comments says so, one line
// per section, instead of omitting the sections — a live round read the
// missing sections as an incomplete command and dropped a finished task.
// The present form (NMB-1 in the same fixture) must stay as it was.
func TestIssuePrintsEmptyStateMarkers(t *testing.T) {
	mirror(t, "https://unused.example.com")
	db, err := store.Open(filepath.Join(os.Getenv("GADAK_HOME"), "gadak.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertIssues(context.Background(), store.Batch{
		Records: []store.IssueRecord{{
			Item: store.Item{
				ID: "jira:1002", SourceID: "jira", Kind: "issue", ExternalID: "1002", Key: "NMB-2",
				Title:     "bare issue, nothing attached",
				CreatedAt: "2026-08-01T00:00:00.000Z", UpdatedAt: "2026-08-01T00:00:00.000Z",
			},
			Issue: store.Issue{ProjectKey: "NMB", StatusCategory: "new", Status: "To Do"},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	out, err := capture(t, func() error { return cmdIssue([]string{"NMB-2"}) })
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if !strings.Contains(out, "\ndescription (none)\n") {
		t.Fatalf("empty description must state itself:\n%s", out)
	}
	if !strings.Contains(out, "\ncomments (0)\n") {
		t.Fatalf("zero comments must state themselves:\n%s", out)
	}

	// The present form is unchanged: same fixture, issue with both sections.
	out, err = capture(t, func() error { return cmdIssue([]string{"NMB-1"}) })
	if err != nil {
		t.Fatalf("issue NMB-1: %v", err)
	}
	if !strings.Contains(out, "\ndescription\n    retry drops the key\n") {
		t.Fatalf("present description form changed:\n%s", out)
	}
	if !strings.Contains(out, "\ncomments (1)\n") {
		t.Fatalf("present comments form changed:\n%s", out)
	}
	if strings.Contains(out, "(none)") || strings.Contains(out, "comments (0)") {
		t.Fatalf("a described, commented issue must not carry empty markers:\n%s", out)
	}
}

// linearMirror is mirror("") as a Linear workspace: no site, a Linear key,
// Kind linear. `open` must branch on that, never on what a row stores.
func linearMirror(t *testing.T) *config.Config {
	t.Helper()
	cfg := mirror(t, "")
	cfg.Kind = config.OriginLinear
	cfg.Linear = &config.LinearConfig{APIKey: "lin_api_test"}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestOpenJiraBuildsBrowseURLFromSite(t *testing.T) {
	// A Jira workspace opens Jira's page, built from the site — the row's
	// stored url is not consulted (GDK-1308: one branch per origin type).
	mirror(t, "https://jira.example.com")
	var got string
	saved := startIssueOpen
	startIssueOpen = func(u string) error { got = u; return nil }
	t.Cleanup(func() { startIssueOpen = saved })
	out, err := capture(t, func() error { return cmdOpen([]string{"NMB-1"}) })
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	want := "https://jira.example.com/browse/NMB-1"
	if got != want {
		t.Fatalf("opened %q, want Jira browse URL %q", got, want)
	}
	if !strings.Contains(out, want) {
		t.Fatalf("stdout %q, want the URL", out)
	}
}

// GDK-1332: a Jira-origin workspace with no site configured must refuse
// with the views-open hint, never build a /browse/ URL from an empty site
// and never open a browser for it. Reachability note: a siteless Cloud
// config fails HasCredential and answers NotConfigured earlier, so the one
// shape that reaches this branch is an explicit jira Kind with a Linear
// key — the fixture mirrors exactly that.
func TestOpenJiraOriginWithoutSiteRefuses(t *testing.T) {
	cfg := mirror(t, "")
	cfg.Kind = config.OriginJira
	cfg.Linear = &config.LinearConfig{APIKey: "lin-test-key"}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if cfg.OriginType() != config.OriginJira {
		t.Fatalf("fixture must resolve to the Jira origin, got %q", cfg.OriginType())
	}
	opened := stubIssueOpen(t)
	out, err := capture(t, func() error { return cmdOpen([]string{"NMB-1"}) })
	if err == nil {
		t.Fatal("open on a siteless Jira origin must refuse")
	}
	for _, want := range []string{"no Jira site to browse", "gadak views open NMB-1"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err.Error(), want)
		}
	}
	if out != "" {
		t.Errorf("a refusal must print nothing, got %q", out)
	}
	if *opened != "" {
		t.Errorf("a refusal must not open a browser, opened %q", *opened)
	}
}

func TestOpenLinearOpensStoredItemURL(t *testing.T) {
	linearMirror(t)
	db, err := store.Open(filepath.Join(os.Getenv("GADAK_HOME"), "gadak.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertSource(context.Background(), store.Source{ID: "linear", Kind: "linear", BaseURL: "https://linear.app"}); err != nil {
		t.Fatal(err)
	}
	linURL := "https://linear.app/example/issue/FIX-OPEN/x"
	if _, err := db.UpsertIssues(context.Background(), store.Batch{
		Records: []store.IssueRecord{{
			Item: store.Item{
				ID: "linear:lin-open", SourceID: "linear", Kind: "issue", ExternalID: "lin-open",
				Key: "FIX-OPEN", Title: "open me", URL: linURL,
				CreatedAt: "2026-08-01T00:00:00.000Z", UpdatedAt: "2026-08-01T00:00:00.000Z",
			},
			Issue: store.Issue{ProjectKey: "FIX", StatusCategory: "new"},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	var got string
	saved := startIssueOpen
	startIssueOpen = func(u string) error { got = u; return nil }
	t.Cleanup(func() { startIssueOpen = saved })
	out, err := capture(t, func() error { return cmdOpen([]string{"FIX-OPEN"}) })
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if got != linURL {
		t.Fatalf("opened %q, want stored items.url %q", got, linURL)
	}
	if !strings.Contains(out, linURL) {
		t.Fatalf("stdout %q", out)
	}
}

// stubIssueOpen captures `gadak open`'s browser seam and isolates serve
// discovery so a live listener on this machine cannot flip the built-in
// cases (the no-site path now asks serveFocusURL).
func stubIssueOpen(t *testing.T) *string {
	t.Helper()
	var got string
	savedOpen, savedDiscover := startIssueOpen, discoverServes
	startIssueOpen = func(u string) error { got = u; return nil }
	discoverServes = func() []serveHit { return nil }
	t.Cleanup(func() {
		startIssueOpen = savedOpen
		discoverServes = savedDiscover
	})
	return &got
}

func seedIssueURL(t *testing.T, key, itemURL string) {
	t.Helper()
	db, err := store.Open(filepath.Join(os.Getenv("GADAK_HOME"), "gadak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.UpsertIssues(context.Background(), store.Batch{
		Records: []store.IssueRecord{{
			Item: store.Item{
				ID: "jira:" + key, SourceID: "jira", Kind: "issue", ExternalID: key,
				Key: key, Title: key, URL: itemURL,
				CreatedAt: "2026-08-01T00:00:00.000Z", UpdatedAt: "2026-08-01T00:00:00.000Z",
			},
			Issue: store.Issue{ProjectKey: strings.Split(key, "-")[0], StatusCategory: "new"},
		}},
	}); err != nil {
		t.Fatal(err)
	}
}

func seedNamedIssue(t *testing.T, key, title string) {
	t.Helper()
	db, err := store.Open(filepath.Join(os.Getenv("GADAK_HOME"), "gadak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.UpsertIssues(context.Background(), store.Batch{
		Records: []store.IssueRecord{{
			Item: store.Item{
				ID: "jira:" + key, SourceID: "jira", Kind: "issue", ExternalID: key,
				Key: key, Title: title,
				CreatedAt: "2026-08-01T00:00:00.000Z", UpdatedAt: "2026-08-01T00:00:00.000Z",
			},
			Issue: store.Issue{ProjectKey: strings.Split(key, "-")[0], StatusCategory: "new", Status: "Todo"},
		}},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOpenLinearRowWithoutURLIsNotAJiraPage(t *testing.T) {
	// GDK-1308: a Linear row with no stored url (a cache from before the
	// column, a lagging mirror) is a missing link — not a /browse/KEY built
	// from a site this workspace does not have. The seeded NMB-1 row has no
	// url.
	linearMirror(t)
	got := stubIssueOpen(t)

	_, err := capture(t, func() error { return cmdOpen([]string{"NMB-1"}) })
	if err == nil {
		t.Fatalf("open succeeded (opened %q), want a refusal", *got)
	}
	if *got != "" {
		t.Fatalf("a browser was opened on %q", *got)
	}
	if !strings.Contains(err.Error(), "gadak sync") {
		t.Fatalf("want sync advice, got %q", err.Error())
	}
	if strings.Contains(err.Error(), "/browse/") {
		t.Fatalf("a Jira page leaked into a Linear refusal: %q", err.Error())
	}

	_, err = capture(t, func() error { return cmdOpen([]string{"NOPE-1"}) })
	if err == nil || !strings.Contains(err.Error(), "not in the mirror") {
		t.Fatalf("missing key on Linear: got %v, want not-in-mirror", err)
	}
}

func TestOpenBuiltInRelativeURLDoesNotSucceed(t *testing.T) {
	builtInMirror(t)
	seedIssueURL(t, "STD-1", "/browse/STD-1")
	got := stubIssueOpen(t)

	_, err := capture(t, func() error { return cmdOpen([]string{"STD-1"}) })
	if err == nil {
		t.Fatalf("open of relative items.url succeeded (opened %q)", *got)
	}
	msg := err.Error()
	if strings.Contains(msg, "gadak init") {
		t.Fatalf("prescribed re-init on an already-inited workspace: %s", msg)
	}
	if !strings.Contains(msg, "no origin site to browse") || !strings.Contains(msg, "gadak views open") {
		t.Fatalf("want no-site browse advice, got %q", msg)
	}
	if *got != "" {
		t.Fatalf("opened %q; relative /browse/KEY must not go to the OS opener", *got)
	}
}

func TestOpenBuiltInMissingKeyIsNotInitAdvice(t *testing.T) {
	builtInMirror(t)
	got := stubIssueOpen(t)

	_, err := capture(t, func() error { return cmdOpen([]string{"NOPE-1"}) })
	if err == nil {
		t.Fatalf("missing key succeeded (opened %q)", *got)
	}
	msg := err.Error()
	if !strings.Contains(msg, "NOPE-1 is not in the mirror — check the key, or run `gadak sync --issue NOPE-1`") {
		t.Fatalf("want the issue-verb missing-key wording, got %q", msg)
	}
	if strings.Contains(msg, "gadak init") {
		t.Fatalf("prescribed re-init for a typo: %s", msg)
	}
}

func TestOpenBuiltInKnownKeyWithoutSite(t *testing.T) {
	builtInMirror(t)
	got := stubIssueOpen(t)

	_, err := capture(t, func() error { return cmdOpen([]string{"NMB-1"}) })
	if err == nil {
		t.Fatalf("no-site open succeeded (opened %q)", *got)
	}
	msg := err.Error()
	if strings.Contains(msg, "gadak init") {
		t.Fatalf("prescribed re-init: %s", msg)
	}
	if !strings.Contains(msg, "no origin site to browse") {
		t.Fatalf("want no-site browse advice, got %q", msg)
	}
}

func TestOpenMissingKeyWithSiteStillBrowses(t *testing.T) {
	// `open` is the escape hatch to Jira: the mirror may lag a key that
	// exists on the site, so a configured site still gets the browse URL.
	// Only the no-site workspaces (builtIn/paired) refuse a missing key.
	mirror(t, "https://jira.example.com")
	got := stubIssueOpen(t)

	if _, err := capture(t, func() error { return cmdOpen([]string{"NOPE-1"}) }); err != nil {
		t.Fatalf("missing key with a site must fall back to browse: %v", err)
	}
	if *got != "https://jira.example.com/browse/NOPE-1" {
		t.Fatalf("opened %q, want the site browse URL", *got)
	}
}

func TestOpenBuiltInUsesLiveServe(t *testing.T) {
	builtInMirror(t)
	got := stubIssueOpen(t)
	discoverServes = func() []serveHit {
		return []serveHit{{base: "http://127.0.0.1:7777", profile: "", port: "7777"}}
	}

	out, err := capture(t, func() error { return cmdOpen([]string{"NMB-1"}) })
	if err != nil {
		t.Fatalf("open with live serve: %v", err)
	}
	want := "http://127.0.0.1:7777/#/?issue=NMB-1"
	if *got != want {
		t.Fatalf("opened %q, want serve issue URL %q", *got, want)
	}
	if !strings.Contains(out, want) {
		t.Fatalf("stdout %q, want the URL", out)
	}
}

func TestIssueAndSearchReadTheMirror(t *testing.T) {
	mirror(t, "https://unused.example.com")

	out, err := capture(t, func() error { return cmdIssue([]string{"nmb-1"}) })
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	// The key is normalized, and the detail sections come from the mirror.
	for _, want := range []string{"NMB-1", "batch worker drops the last page", "진행 중 (inprogress)",
		"retry drops the key", "reproduced against the sandbox gateway", "trace.har",
		"Blocks outward", "history (1)"} {
		if !strings.Contains(out, want) {
			t.Errorf("issue output missing %q:\n%s", want, out)
		}
	}
	if _, err := capture(t, func() error { return cmdIssue([]string{"NMB-404"}) }); err == nil {
		t.Error("an unknown key should be an error, not empty output")
	}

	// FTS reaches comment text, not just the summary.
	out, err = capture(t, func() error { return cmdSearch([]string{"sandbox"}) })
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if fields := strings.Split(strings.TrimSpace(out), "\t"); len(fields) != 4 || fields[0] != "NMB-1" {
		t.Fatalf("search line %q", out)
	}

	out, err = capture(t, func() error { return cmdSearch([]string{"--json", "idempotency"}) })
	if err != nil {
		t.Fatalf("search --json: %v", err)
	}
	var body struct {
		Total  int               `json:"total"`
		Issues []store.IssueLite `json:"issues"`
	}
	if err := json.Unmarshal([]byte(out), &body); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if body.Total != 1 || body.Issues[0].IssueKey != "NMB-1" {
		t.Fatalf("search --json %+v", body)
	}
	if !strings.Contains(out, `"issue_key":"NMB-1"`) || !strings.Contains(out, `"key":"NMB-1"`) {
		t.Fatalf("search --json missing issue_key/key alias pair:\n%s", out)
	}

	out, err = capture(t, func() error {
		return cmdSearch([]string{"--jql", `project = NMB AND statusCategory = "In Progress"`})
	})
	if err != nil {
		t.Fatalf("search --jql: %v", err)
	}
	if fields := strings.Split(strings.TrimSpace(out), "\t"); len(fields) != 4 || fields[0] != "NMB-1" {
		t.Fatalf("jql search line %q", out)
	}

	out, err = capture(t, func() error {
		return cmdSearch([]string{"--jql", "--emit", `project = NMB AND statusCategory = "In Progress"`})
	})
	if err != nil {
		t.Fatalf("search --emit: %v", err)
	}
	if !strings.Contains(out, "project = NMB") || !strings.Contains(out, `statusCategory = "In Progress"`) {
		t.Fatalf("emit %q", out)
	}

	out, err = capture(t, func() error {
		return cmdSearch([]string{
			"--jql", `project = NMB AND statusCategory = "In Progress"`, "--json", "--limit", "3",
		})
	})
	if err != nil {
		t.Fatalf("search --jql … --json: %v\n%s", err, out)
	}
	if !strings.Contains(out, `"issue_key":"NMB-1"`) && !strings.Contains(out, `"NMB-1"`) {
		t.Fatalf("trailing --json swallowed into JQL: %s", out)
	}

	out, err = capture(t, func() error {
		return cmdSearch([]string{"https://example.atlassian.net/issues/?jql=project%20%3D%20NMB"})
	})
	if err != nil {
		t.Fatalf("search URL: %v", err)
	}
	if !strings.Contains(out, "NMB-1") {
		t.Fatalf("url search %q", out)
	}
}

// seedIssueEditMeta writes Fields (Kind set) so EditableAliases matches the
// web allowlist, and a fake editmeta that includes an option field with
// allowedValues, a required flag, a version field whose label is `name`,
// and an id that is NOT on the allowlist (must not appear in CLI output).
func seedIssueEditMeta(t *testing.T, f *fakeJira) {
	t.Helper()
	f.editMeta = `{
		"customfield_10092": {"required":true,"schema":{"type":"option"},"operations":["set"],
			"allowedValues":[{"id":"10160","value":"Fixed"},{"id":"10161","value":"Won't Fix"}]},
		"fixVersions": {"schema":{"type":"array","items":"version"},"operations":["set"],
			"allowedValues":[{"id":"v1","name":"1.2.0"}]},
		"customfield_secret": {"schema":{"type":"option"},"operations":["set"],
			"allowedValues":[{"id":"9","value":"hidden"}]}
	}`
	cfg := mirror(t, f.URL)
	cfg.Fields = []config.FieldSpec{
		{Alias: "solution", Label: "Solution", IDs: []string{"customfield_10092"}, Role: "facet", Kind: "option"},
		{Alias: "fix_versions", Label: "Fix Version/s", IDs: []string{"fixVersions"}, Role: "facet", Kind: "version_array"},
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
}

func findEditMetaField(t *testing.T, fields []map[string]any, alias string) map[string]any {
	t.Helper()
	for _, f := range fields {
		if f["alias"] == alias {
			return f
		}
	}
	t.Fatalf("missing alias %q in %#v", alias, fields)
	return nil
}

// TestIssueEditMetaJSONIntersectsAllowlist is the GDK-514 producer: origin
// GET editmeta ∩ EditableAliases, options from allowedValues, required
// forwarded, allowlist-outside ids omitted.
func TestIssueEditMetaJSONIntersectsAllowlist(t *testing.T) {
	f := newFakeJira(t)
	seedIssueEditMeta(t, f)

	out, err := capture(t, func() error {
		return cmdIssue([]string{"NMB-1", "--editmeta", "--json"})
	})
	if err != nil {
		t.Fatalf("issue --editmeta --json: %v\n%s", err, out)
	}
	if !f.called("GET /issue/NMB-1/editmeta") {
		t.Fatalf("did not GET editmeta: %v", f.calls)
	}
	var doc struct {
		Key    string           `json:"key"`
		Fields []map[string]any `json:"fields"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode %s: %v", out, err)
	}
	if doc.Key != "NMB-1" {
		t.Fatalf("key %q", doc.Key)
	}
	if len(doc.Fields) != 2 {
		t.Fatalf("fields %#v, want 2 (secret is outside the allowlist)", doc.Fields)
	}
	sol := findEditMetaField(t, doc.Fields, "solution")
	if sol["id"] != "customfield_10092" || sol["kind"] != "option" {
		t.Fatalf("solution %#v", sol)
	}
	if sol["required"] != true {
		t.Fatalf("solution.required %#v, want true", sol["required"])
	}
	opts, _ := sol["options"].([]any)
	if len(opts) != 2 {
		t.Fatalf("solution.options %#v", sol["options"])
	}
	first, _ := opts[0].(map[string]any)
	if first["id"] != "10160" || first["name"] != "Fixed" {
		t.Fatalf("first option %#v", first)
	}
	fv := findEditMetaField(t, doc.Fields, "fix_versions")
	if fv["kind"] != "version_array" {
		t.Fatalf("fix_versions %#v", fv)
	}
	vopts, _ := fv["options"].([]any)
	if len(vopts) != 1 {
		t.Fatalf("fix_versions.options %#v", fv["options"])
	}
	v0, _ := vopts[0].(map[string]any)
	if v0["name"] != "1.2.0" {
		t.Fatalf("version label %#v (name, not value — versions have no value)", v0)
	}
	for _, field := range doc.Fields {
		if field["alias"] == "secret" || field["id"] == "customfield_secret" {
			t.Fatalf("allowlist-outside id leaked: %#v", field)
		}
	}

	human, err := capture(t, func() error { return cmdIssue([]string{"NMB-1", "--editmeta"}) })
	if err != nil {
		t.Fatalf("issue --editmeta: %v\n%s", err, human)
	}
	if !strings.Contains(human, "solution (option, required)") {
		t.Fatalf("human missing required field:\n%s", human)
	}
	if !strings.Contains(human, "options: Fixed, Won't Fix") {
		t.Fatalf("human missing option names:\n%s", human)
	}
	if strings.Contains(human, "hidden") || strings.Contains(human, "secret") {
		t.Fatalf("human leaked allowlist-outside field:\n%s", human)
	}
}

func TestIssueEditMetaRefusesWithoutCredential(t *testing.T) {
	f := newFakeJira(t)
	cfg := mirror(t, f.URL)
	cfg.Token = ""
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	_, err := capture(t, func() error { return cmdIssue([]string{"NMB-1", "--editmeta"}) })
	if err == nil || !strings.Contains(err.Error(), config.ErrNotConfigured.Error()) {
		t.Fatalf("no credential: %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("called origin anyway: %v", f.calls)
	}
}

func TestIssueEditMetaRefusesUndefinedFlagCombos(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	for _, args := range [][]string{
		{"NMB-1", "--derive", "--editmeta"},
		{"NMB-1", "--editmeta", "--link"},
	} {
		_, err := capture(t, func() error { return cmdIssue(args) })
		if err == nil {
			t.Fatalf("%v: want usage error", args)
		}
		if !strings.Contains(err.Error(), "cannot be combined") || !strings.Contains(err.Error(), "--editmeta") {
			t.Errorf("%v: error %q, want a cannot-be-combined usage refusal that names --editmeta", args, err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("combination reached origin: %v", f.calls)
	}
}

func TestIssueWithoutFlagsDoesNotHitOrigin(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	out, err := capture(t, func() error { return cmdIssue([]string{"NMB-1"}) })
	if err != nil {
		t.Fatalf("issue: %v\n%s", err, out)
	}
	for _, want := range []string{"NMB-1", "batch worker drops the last page", "진행 중 (inprogress)",
		"retry drops the key", "reproduced against the sandbox gateway", "trace.har",
		"Blocks outward", "history (1)"} {
		if !strings.Contains(out, want) {
			t.Errorf("issue output missing %q:\n%s", want, out)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("flagless issue hit origin: %v", f.calls)
	}
}

const bulkSecondTitle = "bulk second issue"

func issueJSONKey(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var doc struct {
		Issue struct {
			Key string `json:"issue_key"`
		} `json:"issue"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode issue document: %v\n%s", err, raw)
	}
	if doc.Issue.Key == "" {
		t.Fatalf("issue.issue_key empty in %s", raw)
	}
	return doc.Issue.Key
}

// TestIssueMultipleKeysPrintsInOrder is the GDK-425 producer: extra positionals
// used to be dropped with no error, so a bulk read silently returned the first
// key only.
func TestIssueMultipleKeysPrintsInOrder(t *testing.T) {
	mirror(t, "https://unused.example.com")
	seedNamedIssue(t, "NMB-99", bulkSecondTitle)

	one, err := capture(t, func() error { return cmdIssue([]string{"NMB-1"}) })
	if err != nil {
		t.Fatalf("single issue: %v", err)
	}

	out, err := capture(t, func() error { return cmdIssue([]string{"NMB-1", "NMB-99"}) })
	if err != nil {
		t.Fatalf("issue two keys: %v\n%s", err, out)
	}
	sep := "--- NMB-99 ---\n"
	i := strings.Index(out, sep)
	if i < 0 {
		t.Fatalf("missing separator %q (second key was likely ignored):\n%s", strings.TrimSpace(sep), out)
	}
	if got := out[:i]; got != one {
		t.Fatalf("first document drifted from single-key output\n--- single ---\n%s--- multi prefix ---\n%s", one, got)
	}
	rest := out[i+len(sep):]
	if !strings.Contains(rest, bulkSecondTitle) {
		t.Fatalf("second document missing %q:\n%s", bulkSecondTitle, rest)
	}
	if strings.Contains(out[:i], bulkSecondTitle) {
		t.Fatalf("second title leaked into the first document:\n%s", out[:i])
	}
}

func TestIssueMultipleKeysJSONArray(t *testing.T) {
	mirror(t, "https://unused.example.com")
	seedNamedIssue(t, "NMB-99", bulkSecondTitle)

	out, err := capture(t, func() error { return cmdIssue([]string{"NMB-1", "NMB-99", "--json"}) })
	if err != nil {
		t.Fatalf("issue two keys --json: %v\n%s", err, out)
	}
	var docs []json.RawMessage
	if err := json.Unmarshal([]byte(out), &docs); err != nil {
		t.Fatalf("want a JSON array, got: %v\n%s", err, out)
	}
	if len(docs) != 2 {
		t.Fatalf("array length %d, want 2\n%s", len(docs), out)
	}
	if k := issueJSONKey(t, docs[0]); k != "NMB-1" {
		t.Fatalf("docs[0] issue.issue_key = %q, want NMB-1", k)
	}
	if k := issueJSONKey(t, docs[1]); k != "NMB-99" {
		t.Fatalf("docs[1] issue.issue_key = %q, want NMB-99", k)
	}

	viaKeys, err := capture(t, func() error { return cmdIssue([]string{"--keys", "NMB-1,NMB-99", "--json"}) })
	if err != nil {
		t.Fatalf("issue --keys --json: %v\n%s", err, viaKeys)
	}
	if viaKeys != out {
		t.Fatalf("--keys JSON differed from positional JSON\n--- positional ---\n%s--- --keys ---\n%s", out, viaKeys)
	}
}

func TestIssueJSONIncludesLinkedPRs(t *testing.T) {
	mirror(t, "https://unused.example.com")
	db, err := store.Open(filepath.Join(os.Getenv("GADAK_HOME"), "gadak.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceDevLinks(context.Background(), "NMB-1", store.DevLinksUpdate{Links: []store.DevLink{{
		Kind: "pullrequest", URL: "https://github.com/midagedev/gadak/pull/50",
		Title: "from panel", Status: "merged", UpdatedAt: "2026-08-21T00:00:00Z",
	}}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	out, err := capture(t, func() error { return cmdIssue([]string{"NMB-1", "--json"}) })
	if err != nil {
		t.Fatalf("issue --json: %v\n%s", err, out)
	}
	if !strings.Contains(out, `"linked_prs"`) {
		t.Fatalf("CLI JSON missing linked_prs:\n%s", out)
	}
	if !strings.Contains(out, "https://github.com/midagedev/gadak/pull/50") {
		t.Fatalf("linked_prs missing the PR URL:\n%s", out)
	}

	human, err := capture(t, func() error { return cmdIssue([]string{"NMB-1"}) })
	if err != nil {
		t.Fatalf("issue: %v\n%s", err, human)
	}
	if !strings.Contains(human, "Linked PRs") {
		t.Fatalf("human output missing Linked PRs block:\n%s", human)
	}
}

func TestIssueJSONSecurityLevel(t *testing.T) {
	mirror(t, "https://unused.example.com")
	db, err := store.Open(filepath.Join(os.Getenv("GADAK_HOME"), "gadak.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertIssues(context.Background(), store.Batch{
		Records: []store.IssueRecord{
			{
				Item: store.Item{
					ID: "jira:sec-1", SourceID: "jira", Kind: "issue", ExternalID: "sec-1",
					Key: "NMB-10", Title: "restricted",
					CreatedAt: "2026-08-01T00:00:00.000Z", UpdatedAt: "2026-08-01T00:00:00.000Z",
				},
				Issue: store.Issue{
					ProjectKey: "NMB", Status: "Todo", StatusCategory: "new",
					SecurityLevelID: "10000", SecurityLevel: "내부",
				},
			},
			{
				Item: store.Item{
					ID: "jira:sec-2", SourceID: "jira", Kind: "issue", ExternalID: "sec-2",
					Key: "NMB-11", Title: "unrestricted",
					CreatedAt: "2026-08-01T00:00:00.000Z", UpdatedAt: "2026-08-01T00:00:00.000Z",
				},
				Issue: store.Issue{ProjectKey: "NMB", Status: "Todo", StatusCategory: "new"},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	out, err := capture(t, func() error { return cmdIssue([]string{"NMB-10", "--json"}) })
	if err != nil {
		t.Fatalf("issue --json restricted: %v\n%s", err, out)
	}
	var doc struct {
		Issue struct {
			SecurityLevelID *string `json:"security_level_id"`
			SecurityLevel   *string `json:"security_level"`
		} `json:"issue"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode: %v\n%s", err, out)
	}
	if doc.Issue.SecurityLevelID == nil || *doc.Issue.SecurityLevelID != "10000" {
		t.Fatalf("security_level_id = %v, want 10000\n%s", doc.Issue.SecurityLevelID, out)
	}
	if doc.Issue.SecurityLevel == nil || *doc.Issue.SecurityLevel != "내부" {
		t.Fatalf("security_level = %v, want 내부\n%s", doc.Issue.SecurityLevel, out)
	}

	human, err := capture(t, func() error { return cmdIssue([]string{"NMB-10"}) })
	if err != nil {
		t.Fatalf("issue restricted: %v\n%s", err, human)
	}
	if !strings.Contains(human, "security") || !strings.Contains(human, "내부") {
		t.Fatalf("human output missing security line:\n%s", human)
	}

	openJSON, err := capture(t, func() error { return cmdIssue([]string{"NMB-11", "--json"}) })
	if err != nil {
		t.Fatalf("issue --json unrestricted: %v\n%s", err, openJSON)
	}
	if err := json.Unmarshal([]byte(openJSON), &doc); err != nil {
		t.Fatalf("decode unrestricted: %v\n%s", err, openJSON)
	}
	if doc.Issue.SecurityLevelID != nil || doc.Issue.SecurityLevel != nil {
		t.Fatalf("unrestricted security = %v/%v, want null\n%s", doc.Issue.SecurityLevelID, doc.Issue.SecurityLevel, openJSON)
	}

	openHuman, err := capture(t, func() error { return cmdIssue([]string{"NMB-11"}) })
	if err != nil {
		t.Fatalf("issue unrestricted: %v\n%s", err, openHuman)
	}
	if strings.Contains(openHuman, "security") {
		t.Fatalf("unrestricted human output grew a security line:\n%s", openHuman)
	}
}

func TestIssueSingleKeyJSONIsObject(t *testing.T) {
	mirror(t, "https://unused.example.com")

	text, err := capture(t, func() error { return cmdIssue([]string{"NMB-1"}) })
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if strings.Contains(text, "--- NMB-1 ---") {
		t.Fatalf("single-key text grew a separator:\n%s", text)
	}

	out, err := capture(t, func() error { return cmdIssue([]string{"NMB-1", "--json"}) })
	if err != nil {
		t.Fatalf("issue --json: %v\n%s", err, out)
	}
	var arr []json.RawMessage
	if err := json.Unmarshal([]byte(out), &arr); err == nil {
		t.Fatalf("single-key --json became an array (%d elems):\n%s", len(arr), out)
	}
	if issueJSONKey(t, json.RawMessage([]byte(out))) != "NMB-1" {
		t.Fatalf("single-key --json issue.issue_key:\n%s", out)
	}
	var docMap map[string]any
	if err := json.Unmarshal([]byte(out), &docMap); err != nil {
		t.Fatalf("issue --json: %v\n%s", err, out)
	}
	if docMap["issue_key"] != "NMB-1" || docMap["key"] != docMap["issue_key"] {
		t.Fatalf("issue --json top-level key alias diverged: issue_key=%v key=%v", docMap["issue_key"], docMap["key"])
	}
	issue, _ := docMap["issue"].(map[string]any)
	if issue["issue_key"] != "NMB-1" || issue["key"] != issue["issue_key"] {
		t.Fatalf("issue --json nested IssueLite key alias diverged: %v", issue)
	}
}

func TestIssueMissingKeyContinues(t *testing.T) {
	mirror(t, "https://unused.example.com")
	seedNamedIssue(t, "NMB-99", bulkSecondTitle)

	out, stderr, err := captureErr(t, func() error {
		return cmdIssue([]string{"NMB-1", "NOPE-1", "NMB-99"})
	})
	if err == nil {
		t.Fatal("mixed missing key: want non-nil error (exit non-0)")
	}
	if !strings.Contains(stderr, "NOPE-1") {
		t.Fatalf("stderr missing the unknown key, got %q", stderr)
	}
	if !strings.Contains(out, "batch worker drops the last page") {
		t.Fatalf("found key NMB-1 was not printed:\n%s", out)
	}
	if !strings.Contains(out, bulkSecondTitle) {
		t.Fatalf("found key NMB-99 was not printed:\n%s", out)
	}
	if strings.Contains(out, "--- NOPE-1 ---") {
		t.Fatalf("missing key was treated as a document:\n%s", out)
	}
}

func TestIssueDeriveRefusesMultipleKeys(t *testing.T) {
	mirror(t, "https://unused.example.com")
	seedNamedIssue(t, "NMB-99", bulkSecondTitle)

	_, err := capture(t, func() error { return cmdIssue([]string{"NMB-1", "NMB-99", "--derive"}) })
	if err == nil {
		t.Fatal("--derive with two keys: want usage refusal")
	}
	if !strings.Contains(err.Error(), "cannot be combined") || !strings.Contains(err.Error(), "--derive") {
		t.Fatalf("error %q, want a cannot-be-combined usage refusal that names --derive", err)
	}
}

func TestIssueKeysRejectsPositionals(t *testing.T) {
	mirror(t, "https://unused.example.com")
	err := cmdIssue([]string{"NMB-1", "--keys", "NMB-99"})
	if err == nil {
		t.Fatal("positional + --keys: want usage refusal")
	}
	if !strings.Contains(err.Error(), "--keys") || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("error %q, want --keys/positional usage refusal", err)
	}
}

func TestIssueKeysStdin(t *testing.T) {
	mirror(t, "https://unused.example.com")
	seedNamedIssue(t, "NMB-99", bulkSecondTitle)

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = w.WriteString("NMB-1\nNMB-99\n")
		_ = w.Close()
	}()
	saved := os.Stdin
	os.Stdin = r
	out, err := capture(t, func() error { return cmdIssue([]string{"--keys", "-"}) })
	os.Stdin = saved
	if err != nil {
		t.Fatalf("issue --keys -: %v\n%s", err, out)
	}
	if !strings.Contains(out, "--- NMB-99 ---") || !strings.Contains(out, bulkSecondTitle) {
		t.Fatalf("--keys - missing second document:\n%s", out)
	}
}

// TestIssueLink is the GDK-163 producer: gadak issue KEY --link prints the
// same gadak:// form views open composes (deeplink.Compose + workspace.Prefix),
// and --json names the fields deeplink / web so the two commands agree.
func TestIssueLink(t *testing.T) {
	mirror(t, "https://unused.example.com")
	// A live serve on this machine must not flip the web field.
	stubViewsLaunchSeams(t, nil)

	const want = "gadak://view?issue=NMB-1"

	out, err := capture(t, func() error { return cmdIssue([]string{"nmb-1", "--link"}) })
	if err != nil {
		t.Fatalf("issue --link: %v\n%s", err, out)
	}
	if !strings.Contains(out, "deeplink\t"+want+"\n") {
		t.Fatalf("issue --link missing exact deeplink line:\n%s", out)
	}
	if strings.Contains(out, "\nweb\t") || strings.HasPrefix(out, "web\t") {
		t.Fatalf("empty discovery must omit the web line, got:\n%s", out)
	}

	out, err = capture(t, func() error { return cmdIssue([]string{"NMB-1", "--link", "--json"}) })
	if err != nil {
		t.Fatalf("issue --link --json: %v\n%s", err, out)
	}
	var body struct {
		DeepLink string `json:"deeplink"`
		Web      string `json:"web"`
	}
	if err := json.Unmarshal([]byte(out), &body); err != nil {
		t.Fatalf("decode %s: %v", out, err)
	}
	if body.DeepLink != want {
		t.Fatalf("deeplink %q, want %q", body.DeepLink, want)
	}
	if body.Web != "" {
		t.Fatalf("web %q, want empty under empty discovery", body.Web)
	}

	// Named profile: same composer, same /w/<name> rule as views open.
	if got := deepLinkURL("oss", "issue=NMB-1"); got != "gadak://view/w/oss?issue=NMB-1" {
		t.Fatalf("named-profile link %q, want gadak://view/w/oss?issue=NMB-1", got)
	}

	if _, err := capture(t, func() error { return cmdIssue([]string{"NMB-404", "--link"}) }); err == nil {
		t.Error("issue --link on an unknown key should be an error, not a dead link")
	}
}

func TestIssueLinkPrintsWebWhenServeFound(t *testing.T) {
	mirror(t, "https://unused.example.com")
	stubViewsLaunchSeams(t, []serveHit{{
		base: "http://127.0.0.1:7777", profile: "", port: "7777",
	}})

	out, err := capture(t, func() error { return cmdIssue([]string{"NMB-1", "--link", "--json"}) })
	if err != nil {
		t.Fatalf("issue --link --json: %v\n%s", err, out)
	}
	var body struct {
		DeepLink string `json:"deeplink"`
		Web      string `json:"web"`
	}
	if err := json.Unmarshal([]byte(out), &body); err != nil {
		t.Fatalf("decode %s: %v", out, err)
	}
	if body.DeepLink != "gadak://view?issue=NMB-1" {
		t.Fatalf("deeplink %q", body.DeepLink)
	}
	const wantWeb = "http://127.0.0.1:7777/#/?issue=NMB-1"
	if body.Web != wantWeb {
		t.Fatalf("web %q, want %q", body.Web, wantWeb)
	}
}

// A query that starts with a `--` comment is what an agent pastes out of
// docs/MIRROR.md, and flag.Parse would read that leading `--` as an undefined flag.
func TestSQLTakesACommentedQueryAndEmitsCSV(t *testing.T) {
	mirror(t, "https://unused.example.com")

	out, err := capture(t, func() error {
		return cmdSQL([]string{"--csv", "-- what is open?\nselect key, resolution from issues"})
	})
	if err != nil {
		t.Fatalf("sql --csv: %v", err)
	}
	// Header row, then the row itself with NULL as empty rather than Go's "<nil>".
	if out != "key,resolution\nNMB-1,\n" {
		t.Fatalf("csv %q", out)
	}
	// The flag is recognized after the query too.
	if out, err = capture(t, func() error {
		return cmdSQL([]string{"-- count\nselect count(*) as n from issues", "--json"})
	}); err != nil || strings.TrimSpace(out) != `{"n":1}` {
		t.Fatalf("sql --json → %q, %v", out, err)
	}
}

func TestTransitionMatchesByNameAndReportsAlternatives(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)

	// Matched on the *target status* name, which is what a caller knows; this
	// workflow calls the transition "Close".
	out, err := capture(t, func() error { return cmdTransition([]string{"NMB-1", "완료"}) })
	if err != nil {
		t.Fatalf("transition: %v", err)
	}
	if !f.called("POST /issue/NMB-1/transitions") {
		t.Fatalf("calls %v", f.calls)
	}
	if body := f.bodies["POST /issue/NMB-1/transitions"]; !strings.Contains(body, `"id":"31"`) {
		t.Fatalf("sent %s", body)
	}
	// The printed line is the re-read row, not the row the mirror held before.
	if !strings.Contains(out, "NMB-1\t완료\t") {
		t.Fatalf("stale line %q", out)
	}

	_, err = capture(t, func() error { return cmdTransition([]string{"NMB-1", "Ship it"}) })
	if err == nil {
		t.Fatal("an unmatched transition must fail")
	}
	// The error has to carry the way out: what this issue can actually do.
	for _, want := range []string{"Ship it", "Start work", "id 31"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
}

// searchUsersStub is a Writer that only implements SearchUsers. GDK-406
// pins that Linear assign must go through this instead of cfg.Members.
type searchUsersStub struct {
	query string
	users []jira.User
}

func (s *searchUsersStub) SearchUsers(_ context.Context, q string) ([]jira.User, error) {
	s.query = q
	return s.users, nil
}
func (s *searchUsersStub) CreateMeta(context.Context, []string) ([]jira.CreateMetaProject, error) {
	return nil, errStub
}
func (s *searchUsersStub) CreateIssue(context.Context, map[string]any) (string, error) {
	return "", errStub
}
func (s *searchUsersStub) EditMeta(context.Context, string) (map[string]jira.FieldMeta, error) {
	return nil, errStub
}
func (s *searchUsersStub) UpdateFields(context.Context, string, map[string]any) error { return errStub }
func (s *searchUsersStub) EditIssue(context.Context, string, map[string]any, map[string]any) error {
	return errStub
}
func (s *searchUsersStub) Transitions(context.Context, string) ([]jira.Transition, error) {
	return nil, errStub
}
func (s *searchUsersStub) Transition(context.Context, string, string, map[string]any, json.RawMessage) error {
	return errStub
}
func (s *searchUsersStub) AddComment(context.Context, string, json.RawMessage, *jira.CommentVisibility, bool) (jira.Comment, error) {
	return jira.Comment{}, errStub
}
func (s *searchUsersStub) SetAssignee(context.Context, string, string) error { return errStub }
func (s *searchUsersStub) PriorityCatalog(context.Context) ([]jira.NamedID, error) {
	return nil, errStub
}
func (s *searchUsersStub) Upload(context.Context, string, string, io.Reader) ([]jira.Attachment, error) {
	return nil, errStub
}

var errStub = errStubSentinel("searchUsersStub: unused method")

type errStubSentinel string

func (e errStubSentinel) Error() string { return string(e) }

var _ origin.Writer = (*searchUsersStub)(nil)

func TestResolveAccountLinearSkipsJiraMemberDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GADAK_HOME", home)
	config.SetProfile("")
	cfg := &config.Config{
		Site: "https://example.invalid", Email: "a@b.c", Token: "tok",
		Members: []config.Member{{Email: "dana@example.com", JiraAccountID: "jira-acc-1"}},
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	stub := &searchUsersStub{users: []jira.User{{AccountID: "lin-u1", DisplayName: "Dana", Email: "dana@example.com"}}}
	id, err := resolveAccount(context.Background(), stub, "dana@example.com", "linear")
	if err != nil {
		t.Fatal(err)
	}
	if id == "jira-acc-1" {
		t.Fatal("linear assign used the Jira member-directory shortcut")
	}
	if id != "lin-u1" {
		t.Fatalf("id = %q, want lin-u1 from SearchUsers", id)
	}
	if stub.query != "dana@example.com" {
		t.Fatalf("SearchUsers query = %q", stub.query)
	}

	id, err = resolveAccount(context.Background(), stub, "dana@example.com", "jira")
	if err != nil {
		t.Fatal(err)
	}
	if id != "jira-acc-1" {
		t.Fatalf("jira assign id = %q, want the member-directory shortcut", id)
	}
}

func saveResolveAccountConfig(t *testing.T, members []config.Member) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("GADAK_HOME", home)
	config.SetProfile("")
	cfg := &config.Config{
		Site: "https://example.invalid", Email: "a@b.c", Token: "tok",
		Members: members,
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
}

// GDK-515: a site that hides emails still resolves a unique display-name hit.
func TestResolveAccountNameSingleHitNoEmail(t *testing.T) {
	saveResolveAccountConfig(t, nil)
	stub := &searchUsersStub{users: []jira.User{
		{AccountID: "712020:abc", DisplayName: "Dana", Email: ""},
	}}
	id, err := resolveAccount(context.Background(), stub, "Dana", "jira")
	if err != nil {
		t.Fatal(err)
	}
	if id != "712020:abc" {
		t.Fatalf("id = %q, want 712020:abc", id)
	}
	if stub.query != "Dana" {
		t.Fatalf("SearchUsers query = %q", stub.query)
	}
}

// GDK-515: accountId exact match must win among multiple SearchUsers hits.
// Two hits so the single-hit fallback cannot paper over a missing AccountID
// comparison — current source refuses this as ambiguous (FAIL-first).
func TestResolveAccountIDExactMatchAmongMultiple(t *testing.T) {
	saveResolveAccountConfig(t, nil)
	stub := &searchUsersStub{users: []jira.User{
		{AccountID: "712020:abc", DisplayName: "Dana", Email: ""},
		{AccountID: "712020:def", DisplayName: "Dana Kim", Email: ""},
	}}
	id, err := resolveAccount(context.Background(), stub, "712020:abc", "jira")
	if err != nil {
		t.Fatal(err)
	}
	if id != "712020:abc" {
		t.Fatalf("id = %q, want 712020:abc", id)
	}
	if stub.query != "712020:abc" {
		t.Fatalf("SearchUsers query = %q", stub.query)
	}

	_, err = resolveAccount(context.Background(), stub, "712020:ABC", "jira")
	if err == nil {
		t.Fatal("accountId match is case-sensitive; 712020:ABC must not accept 712020:abc")
	}
	if !strings.Contains(err.Error(), "matches 2 users") {
		t.Fatalf("wrong-cased accountId: %v", err)
	}
}

func TestResolveAccountAmbiguousNameStillRefused(t *testing.T) {
	saveResolveAccountConfig(t, nil)
	// 2026-11-03 GDK-2063: the fixture used to include a user whose display
	// name IS the query ("Dana" among "Dana", "Dana Kim"), which the exact-
	// display-name-wins rule now resolves — the assign-stale incident's
	// second defect was exactly that refusal. Re-staged as substring-only
	// ambiguity (no user is named plain "Dana"), the case this test guards:
	// a substring hit with no exact winner still refuses.
	stub := &searchUsersStub{users: []jira.User{
		{AccountID: "712020:abc", DisplayName: "Dana Kim", Email: ""},
		{AccountID: "712020:def", DisplayName: "Dana Whitfield", Email: ""},
	}}
	_, err := resolveAccount(context.Background(), stub, "Dana", "jira")
	if err == nil {
		t.Fatal("ambiguous name must be refused")
	}
	msg := err.Error()
	if !strings.Contains(msg, "matches 2 users") {
		t.Fatalf("want candidate-list refusal, got %v", err)
	}
	for _, want := range []string{"Dana Kim", "Dana Whitfield"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q missing %q", msg, want)
		}
	}
}

func TestResolveAccountEmailWinsOverAccountID(t *testing.T) {
	saveResolveAccountConfig(t, nil)
	who := "overlap@example.com"
	stub := &searchUsersStub{users: []jira.User{
		{AccountID: who, DisplayName: "ID Hit", Email: ""},
		{AccountID: "acc-email-hit", DisplayName: "Email Hit", Email: who},
	}}
	id, err := resolveAccount(context.Background(), stub, who, "jira")
	if err != nil {
		t.Fatal(err)
	}
	if id != "acc-email-hit" {
		t.Fatalf("id = %q, want acc-email-hit (email match wins)", id)
	}
}

func TestResolveAccountMemberDirectoryByAccountID(t *testing.T) {
	saveResolveAccountConfig(t, []config.Member{
		{Email: "dana@example.com", JiraAccountID: "jira-acc-1"},
	})
	stub := &searchUsersStub{}
	id, err := resolveAccount(context.Background(), stub, "jira-acc-1", "jira")
	if err != nil {
		t.Fatal(err)
	}
	if id != "jira-acc-1" {
		t.Fatalf("id = %q, want jira-acc-1 from the member directory", id)
	}
	if stub.query != "" {
		t.Fatalf("SearchUsers query = %q, want none (member-directory shortcut)", stub.query)
	}

	id, err = resolveAccount(context.Background(), stub, "jira-acc-1", "linear")
	if err == nil {
		t.Fatal("linear assign must not use the Jira member-directory accountId shortcut")
	}
	if id != "" {
		t.Fatalf("linear id = %q, want empty on refuse", id)
	}
	if stub.query != "jira-acc-1" {
		t.Fatalf("linear SearchUsers query = %q", stub.query)
	}
}

// GDK-656 FAIL-first: Linear SearchUsers is name/email contains, so a
// UUID assignee_id from the mirror used to miss and the hint ("look up
// issues.assignee_id") told the user to do the thing that just failed.
func TestResolveAccountLinearUUIDWhenSearchMisses(t *testing.T) {
	saveResolveAccountConfig(t, nil)
	const id = "e4c5cfbb-f493-44a4-b3a4-dc17459bb541"
	stub := &searchUsersStub{}
	got, err := resolveAccount(context.Background(), stub, id, "linear")
	if err != nil {
		t.Fatalf("Linear UUID must resolve as an assignee id (hint named issues.assignee_id): %v", err)
	}
	if got != id {
		t.Fatalf("id = %q, want the UUID as-is", got)
	}
	if stub.query != id {
		t.Fatalf("SearchUsers query = %q, want the UUID", stub.query)
	}

	_, err = resolveAccount(context.Background(), stub, id, "jira")
	if err == nil {
		t.Fatal("Jira path must not accept a Linear UUID when SearchUsers is empty")
	}
}

// GDK-1638: a Jira Server origin keys users by name — search hits carry no
// accountId, name is the username — and gadak assign must resolve to that
// name on all three readings (email, exact id, single hit), with the
// ambiguous-name refusal unchanged.
func TestResolveAccountServerUserKeysByName(t *testing.T) {
	saveResolveAccountConfig(t, nil)
	serverRow := func(name, display string) jira.User {
		return jira.User{Key: name, Name: name, DisplayName: display,
			Email: name + "@server.example", Active: true}
	}
	stub := &searchUsersStub{users: []jira.User{serverRow("dkim", "Dana Kim")}}
	id, err := resolveAccount(context.Background(), stub, "dkim@server.example", "jira")
	if err != nil {
		t.Fatal(err)
	}
	if id != "dkim" {
		t.Fatalf("email hit id = %q, want the username dkim", id)
	}

	// The exact username among several hits, mirroring the accountId
	// exact-match rule on Cloud.
	stub = &searchUsersStub{users: []jira.User{serverRow("dkim", "Dana Kim"), serverRow("skim", "Sam Kim")}}
	id, err = resolveAccount(context.Background(), stub, "skim", "jira")
	if err != nil {
		t.Fatal(err)
	}
	if id != "skim" {
		t.Fatalf("username exact-match id = %q, want skim", id)
	}

	// A single hit still resolves even when nothing else matches, and two
	// hits under one display name still refuse naming both.
	stub = &searchUsersStub{users: []jira.User{serverRow("dkim", "Dana Kim")}}
	if id, err = resolveAccount(context.Background(), stub, "Dana Kim", "jira"); err != nil || id != "dkim" {
		t.Fatalf("single hit = %q, %v; want dkim", id, err)
	}
	stub = &searchUsersStub{users: []jira.User{serverRow("dkim", "Dana Kim"), serverRow("skim", "Dana Kim")}}
	_, err = resolveAccount(context.Background(), stub, "Dana Kim", "jira")
	if err == nil || !strings.Contains(err.Error(), "matches 2 users") {
		t.Fatalf("ambiguous Server names must refuse with the candidates named, got %v", err)
	}
}

func TestAssignJoinsTrailingWords(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	// 2026-11-03 GDK-2063: the resolved user used to be the very account the
	// fake origin already reports as the holder (acc-hc), which the
	// already-assigned rule now correctly makes a no-op instead of a write.
	// Re-keyed to acc-dw so the joined name still resolves to a *different*
	// user than the holder and the PUT the test asserts on really fires.
	f.searchUsers = func(query string) string {
		if query == "Dana Whitfield" {
			return `[{"accountId":"acc-dw","displayName":"Dana Whitfield","emailAddress":"dana@example.com","active":true}]`
		}
		return "[]"
	}
	if _, err := capture(t, func() error {
		return cmdAssign([]string{"NMB-1", "Dana", "Whitfield"})
	}); err != nil {
		t.Fatalf("assign Dana Whitfield: %v", err)
	}
	if body := f.bodies["PUT /issue/NMB-1/assignee"]; !strings.Contains(body, `"accountId":"acc-dw"`) {
		t.Fatalf("joined name did not resolve: %s (queries %v)", body, f.searchQueries)
	}
	if len(f.searchQueries) == 0 || f.searchQueries[len(f.searchQueries)-1] != "Dana Whitfield" {
		t.Fatalf("SearchUsers query = %v, want Dana Whitfield", f.searchQueries)
	}
}

func TestAssignResolvesEmailAndUnassigns(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)

	if _, err := capture(t, func() error { return cmdAssign([]string{"NMB-1", "marco@example.com"}) }); err != nil {
		t.Fatalf("assign: %v", err)
	}
	if body := f.bodies["PUT /issue/NMB-1/assignee"]; !strings.Contains(body, `"accountId":"acc-mr"`) {
		t.Fatalf("sent %s (calls %v)", body, f.calls)
	}
	if _, err := capture(t, func() error { return cmdAssign([]string{"NMB-1", "-"}) }); err != nil {
		t.Fatalf("unassign: %v", err)
	}
	if body := f.bodies["PUT /issue/NMB-1/assignee"]; !strings.Contains(body, `"accountId":null`) {
		t.Fatalf("unassign sent %s", body)
	}
	// `-` never asks Jira who that is.
	if f.called("GET /user/search") && len(f.calls) < 2 {
		t.Errorf("calls %v", f.calls)
	}
}

// GDK-2080: `me` is the credential's own account, asked of the origin and
// never put to the substring user search (nine people matched it on a real
// site).
func TestAssignMeIsTheCredentialsAccount(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	f.searchUsers = func(string) string {
		return `[{"accountId":"acc-1","displayName":"Mermaid diagrams viewer"},{"accountId":"acc-2","displayName":"Zoom Meetings"}]`
	}

	if _, err := capture(t, func() error { return cmdAssign([]string{"NMB-1", "me", "--force"}) }); err != nil {
		t.Fatalf("assign me: %v", err)
	}
	if f.called("GET /user/search") {
		t.Errorf("`me` went to the user search: %v", f.calls)
	}
	if !f.called("GET /myself") {
		t.Errorf("`me` never asked who the credential is: %v", f.calls)
	}
	if body := f.bodies["PUT /issue/NMB-1/assignee"]; !strings.Contains(body, `"accountId":"acc-me"`) {
		t.Fatalf("sent %s", body)
	}
}

func TestCommentSendsADFAndRefusesAnEmptyBody(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)

	out, err := capture(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "checked on staging", "--json"})
	})
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	body := f.bodies["POST /issue/NMB-1/comment"]
	if !strings.Contains(body, `"type":"doc"`) || !strings.Contains(body, "checked on staging") {
		t.Fatalf("sent %s", body)
	}
	var res struct {
		Issue   store.IssueLite `json:"issue"`
		Comment struct {
			CommentID string `json:"comment_id"`
			Body      string `json:"body"`
		} `json:"comment"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if res.Issue.IssueKey != "NMB-1" || res.Issue.Status != "완료" || res.Comment.CommentID != "c-99" {
		t.Fatalf("response %+v", res)
	}

	if _, err := capture(t, func() error { return cmdComment([]string{"NMB-1", "-m", "   "}) }); err == nil {
		t.Error("an empty comment must not reach Jira")
	}

	// `-m -` reads the body from stdin, which is how anything multi-line gets in.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = w.WriteString("line one\nline two\n")
		_ = w.Close()
	}()
	saved := os.Stdin
	os.Stdin = r
	_, err = capture(t, func() error { return cmdComment([]string{"NMB-1", "-m", "-"}) })
	os.Stdin = saved
	if err != nil {
		t.Fatalf("comment -m -: %v", err)
	}
	if body := f.bodies["POST /issue/NMB-1/comment"]; !strings.Contains(body, "line two") {
		t.Fatalf("stdin body not sent: %s", body)
	}
}

// GDK-315: trailing positional words are the body, like create's positional
// SUMMARY. Both positional text and -m is ambiguous and refused.
func TestCommentTakesPositionalBody(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)

	if _, err := capture(t, func() error {
		return cmdComment([]string{"NMB-1", "landed", "on", "main,", "CI", "green"})
	}); err != nil {
		t.Fatalf("positional comment: %v", err)
	}
	if body := f.bodies["POST /issue/NMB-1/comment"]; !strings.Contains(body, "landed on main, CI green") {
		t.Fatalf("sent %s", body)
	}

	if _, err := capture(t, func() error {
		return cmdComment([]string{"NMB-1", "positional", "-m", "flagged"})
	}); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Fatalf("ambiguous body not refused: %v", err)
	}
}

func commentADF(f *fakeJira) string {
	return f.bodies["POST /issue/NMB-1/comment"]
}

// GDK-1019: the comment write's text success output names what it wrote.
// The refreshed TSV row cannot carry a comment, so the row is replaced by
// the one-line shape `gadak page comment` already prints, with the origin's
// echoed body excerpted so a caller with no session can tell which text
// landed without a re-read round trip.
func TestCommentPrintsItsConfirmationLine(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)

	out, err := capture(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "checked on staging"})
	})
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	// The fake origin echoes body "checked" under id c-99; the line reports
	// that echo, not the text that was sent.
	if got, want := strings.TrimSpace(out), "NMB-1\tcomment c-99 added: \"checked\""; got != want {
		t.Fatalf("stdout %q, want %q", got, want)
	}
}

// The mirror-stale tail (write landed, re-read failed) is the branch where
// the confirmation matters most: exit 0, the warning on stderr, and the
// comment line still on stdout — the page comment verb behaves the same way.
func TestCommentConfirmationSurvivesMirrorStale(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	f.rereadStatus = 422

	stdout, stderr, err := captureBoth(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "landed anyway"})
	})
	if err != nil {
		t.Fatalf("comment must exit 0 after a landed write: %v", err)
	}
	if !f.called("POST /issue/NMB-1/comment") {
		t.Fatal("write must have reached Jira before the refresh warning")
	}
	if !strings.Contains(stderr, "write applied to NMB-1, but the mirror did not refresh") {
		t.Fatalf("stderr missing write-applied warning: %q", stderr)
	}
	if !strings.HasPrefix(stdout, "NMB-1\tcomment c-99 added: ") {
		t.Fatalf("stdout missing the confirmation line: %q", stdout)
	}
}

// `comment edit` sends the body the post path builds — the same ADF reader,
// the same empty-body refusal — over PUT, and prints the edited line with the
// origin's echo (GDK-1647). FAIL-first: pre-change, `edit` parsed as the key
// positional and the PUT route did not exist.
func TestCommentEditSendsADFAndPrintsConfirmation(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)

	out, err := capture(t, func() error {
		return cmdComment([]string{"edit", "NMB-1", "jira:c-1", "-m", "corrected repro"})
	})
	if err != nil {
		t.Fatalf("comment edit: %v", err)
	}
	body := f.bodies["PUT /issue/NMB-1/comment/c-1"]
	if !strings.Contains(body, `"type":"doc"`) || !strings.Contains(body, "corrected repro") {
		t.Fatalf("sent %s", body)
	}
	if got, want := strings.TrimSpace(out), "NMB-1\tcomment c-1 edited: \"corrected repro\""; got != want {
		t.Fatalf("stdout %q, want %q", got, want)
	}

	// The bare id a `gadak issue` read hands out reaches the same route —
	// the namespace prefix is stripped, not required.
	if _, err := capture(t, func() error {
		return cmdComment([]string{"edit", "NMB-1", "91653", "-m", "second edit"})
	}); err != nil {
		t.Fatalf("bare id edit: %v", err)
	}
	if body := f.bodies["PUT /issue/NMB-1/comment/91653"]; !strings.Contains(body, "second edit") {
		t.Fatalf("bare id not accepted — sent %s", body)
	}

	// Empty body: the post's own refusal, before any request.
	before := len(f.calls)
	if _, err := capture(t, func() error { return cmdComment([]string{"edit", "NMB-1", "c-1", "-m", "  "}) }); err == nil {
		t.Error("an empty edit must not reach Jira")
	}
	for _, c := range f.calls[before:] {
		if strings.HasPrefix(c, "PUT /issue/NMB-1/comment/") {
			t.Errorf("empty edit reached the origin: %s", c)
		}
	}

	// --json carries the edit marker beside the echoed body.
	js, err := capture(t, func() error {
		return cmdComment([]string{"edit", "NMB-1", "c-1", "-m", "json edit", "--json"})
	})
	if err != nil {
		t.Fatalf("comment edit --json: %v", err)
	}
	var res struct {
		Comment struct {
			CommentID string `json:"comment_id"`
			Edited    bool   `json:"edited"`
			Body      string `json:"body"`
		} `json:"comment"`
	}
	if err := json.Unmarshal([]byte(js), &res); err != nil {
		t.Fatalf("decode %s: %v", js, err)
	}
	if res.Comment.CommentID != "c-1" || !res.Comment.Edited || res.Comment.Body != "json edit" {
		t.Fatalf("response %+v", res)
	}
}

// `comment rm` refuses without --yes, says why (a delete is not recoverable;
// on the built-in tracker it leaves the persist file), and never calls the
// origin (GDK-1647).
func TestCommentRmWithoutYesRefuses(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)

	_, err := capture(t, func() error { return cmdComment([]string{"rm", "NMB-1", "jira:c-1"}) })
	if err == nil || !strings.Contains(err.Error(), "not recoverable") || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("rm without --yes: err = %v", err)
	}
	if len(f.deletedComments) != 0 {
		t.Fatalf("refusal must stay local; deleted %v", f.deletedComments)
	}
}

// The delete lands at the origin AND leaves the mirror (GDK-1647): the
// write-through tail re-reads the issue, and a comment the origin no longer
// lists is gone from the mirror — not merely absent from the printed line.
func TestCommentRmDeletesFromOriginAndMirror(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	// The re-read lists c-2 only: c-1 is gone at the origin.
	f.refreshComments = `[{"id":"c-2","author":{"displayName":"Marco Reyes"},
		"body":{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"still here"}]}]},
		"created":"2026-07-02T00:00:00.000+0900","updated":"2026-07-02T00:00:00.000+0900"}]`

	out, err := capture(t, func() error {
		return cmdComment([]string{"rm", "NMB-1", "jira:c-1", "--yes"})
	})
	if err != nil {
		t.Fatalf("comment rm: %v", err)
	}
	if got, want := strings.TrimSpace(out), "NMB-1\tcomment c-1 deleted"; got != want {
		t.Fatalf("stdout %q, want %q", got, want)
	}
	if len(f.deletedComments) != 1 || f.deletedComments[0] != "c-1" {
		t.Fatalf("deleted %v, want [c-1]", f.deletedComments)
	}
	issue, err := capture(t, func() error { return cmdIssue([]string{"NMB-1"}) })
	if err != nil {
		t.Fatalf("issue after rm: %v", err)
	}
	if strings.Contains(issue, "reproduced against the sandbox") {
		t.Fatalf("deleted comment still in the mirror:\n%s", issue)
	}
	if !strings.Contains(issue, "still here") {
		t.Fatalf("surviving comment missing from the mirror:\n%s", issue)
	}
}

// An origin without the CommentEditor face surfaces ErrNoCommentEdit's own
// sentence from both verbs — the same surfacing `gadak link` gives
// ErrNoIssueLinks (GDK-1647).
func TestCommentEditRmUnsupportedOriginSentence(t *testing.T) {
	stub := &searchUsersStub{}
	ctx := context.Background()
	if _, err := editCommentDoc(ctx, stub, "NMB-1", "c-1", adf.FromMarkdown("x")); err == nil ||
		!strings.Contains(err.Error(), origin.ErrNoCommentEdit.Error()) {
		t.Fatalf("edit: err = %v, want ErrNoCommentEdit's sentence", err)
	}
	if _, err := origin.AsCommentEditor(stub); err == nil ||
		!strings.Contains(err.Error(), origin.ErrNoCommentEdit.Error()) {
		t.Fatalf("rm path's assertion: err = %v, want ErrNoCommentEdit's sentence", err)
	}
}

func TestCommentMentionSingleHitBecomesNode(t *testing.T) {
	f := newFakeJira(t)
	f.searchUsers = func(q string) string {
		if q == "Dana" {
			return `[{"accountId":"acc-dana","displayName":"Dana Whitfield","emailAddress":"dana@example.com","active":true}]`
		}
		return `[]`
	}
	mirror(t, f.URL)

	_, err := capture(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "hi @Dana"})
	})
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	body := commentADF(f)
	if !strings.Contains(body, `"type":"mention"`) {
		t.Fatalf("ADF missing mention node: %s", body)
	}
	if !strings.Contains(body, `"id":"acc-dana"`) {
		t.Fatalf("mention attrs.id: %s", body)
	}
}

// GDK-21, measured and pinned: `comment edit`/`rm` are GDK-1647's subverbs,
// and the deferred @email provision landed with GDK-510's resolver — an
// @email glued in prose goes through the same users search the web UI's
// autocomplete uses (the email containment in plausibleMentionHits) and
// jira.Doc turns the typed token into a real mention node, the only shape
// that notifies the person. This is the pin for that third provision.
func TestCommentEmailMentionBecomesNode(t *testing.T) {
	f := newFakeJira(t)
	f.searchUsers = func(q string) string {
		if q == "dana@example.com" {
			return `[{"accountId":"acc-dana","displayName":"Dana Whitfield","emailAddress":"dana@example.com","active":true}]`
		}
		return `[]`
	}
	mirror(t, f.URL)

	stdout, stderr, err := captureBoth(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "cc @dana@example.com on the fix"})
	})
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	body := commentADF(f)
	if !strings.Contains(body, `"type":"mention"`) || !strings.Contains(body, `"id":"acc-dana"`) {
		t.Fatalf("email mention did not become a node: %s", body)
	}
	if !strings.Contains(body, `"text":"@dana@example.com"`) {
		t.Fatalf("mention node does not carry the typed token: %s", body)
	}
	if !strings.Contains(stderr, "@dana@example.com -> Dana Whitfield") {
		t.Fatalf("stderr missing the resolution notice: %q", stderr)
	}
	if strings.Contains(stdout, "mention:") {
		t.Fatalf("notice leaked to stdout: %q", stdout)
	}
}

func TestCommentMentionAmbiguousRefusesWrite(t *testing.T) {
	f := newFakeJira(t)
	f.searchUsers = func(q string) string {
		if q == "Dana" {
			return `[{"accountId":"acc-dw","displayName":"Dana Whitfield","active":true},{"accountId":"acc-dk","displayName":"Dana Kim","active":true}]`
		}
		return `[]`
	}
	mirror(t, f.URL)

	stdout, stderr, err := captureBoth(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "hi @Dana"})
	})
	if err == nil {
		t.Fatal("ambiguous mention must fail")
	}
	if f.called("POST /issue/NMB-1/comment") {
		t.Fatalf("comment was sent: calls %v body %s", f.calls, commentADF(f))
	}
	msg := err.Error() + stderr
	for _, want := range []string{"Dana Whitfield", "Dana Kim"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error/stderr %q missing %q", msg, want)
		}
	}
	// Two hits is over-specification, not absence: a refusal that says "no
	// user matching" sends the reader looking for a name that was found twice.
	if strings.Contains(msg, "no user matching") {
		t.Errorf("ambiguous refusal claims the name matched nobody: %q", msg)
	}
	if !strings.Contains(msg, "matches 2 users") {
		t.Errorf("ambiguous refusal does not say how many matched: %q", msg)
	}
	if strings.Contains(stdout, "Dana Whitfield") && strings.Contains(stdout, "matches") {
		t.Errorf("ambiguous warning leaked to stdout: %q", stdout)
	}
}

func TestCommentMentionZeroHitsStaysPlainAndWarns(t *testing.T) {
	f := newFakeJira(t)
	f.searchUsers = func(string) string { return `[]` }
	mirror(t, f.URL)

	stdout, stderr, err := captureBoth(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "hi @Dana"})
	})
	if err != nil {
		t.Fatalf("zero-hit mention must still post: %v", err)
	}
	if !f.called("POST /issue/NMB-1/comment") {
		t.Fatalf("comment not sent; calls %v", f.calls)
	}
	body := commentADF(f)
	if strings.Contains(body, `"type":"mention"`) {
		t.Fatalf("zero-hit must stay plain text: %s", body)
	}
	if !strings.Contains(stderr, "Dana") {
		t.Fatalf("stderr must name the unresolved token: %q", stderr)
	}
	// GDK-1544: the warning must say on the same line that the write itself
	// landed — "did not resolve" alone reads as failure to an agent, which
	// retried or rewrote a body that had posted fine.
	if !strings.Contains(stderr, "the comment was saved as typed") {
		t.Fatalf("warning must say the comment was saved as typed: %q", stderr)
	}
	if strings.Contains(stdout, "plain text") || strings.Contains(stdout, "did not resolve") {
		t.Fatalf("warning leaked to stdout: %q", stdout)
	}
}

func TestCommentEmailDoesNotSearchUsers(t *testing.T) {
	f := newFakeJira(t)
	f.searchUsers = func(string) string {
		t.Fatal("SearchUsers must not run for a@b.com")
		return `[]`
	}
	mirror(t, f.URL)

	_, err := capture(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "mail me at a@b.com"})
	})
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	t.Logf("SearchUsers queries=%v count=%d", f.searchQueries, len(f.searchQueries))
	if len(f.searchQueries) != 0 {
		t.Fatalf("SearchUsers queries %v, want none", f.searchQueries)
	}
	if !f.called("POST /issue/NMB-1/comment") {
		t.Fatalf("comment not sent; calls %v", f.calls)
	}
}

// A real Jira user search is fuzzy: it returns the person for any query that
// contains their name, extra words included. Live measurement 2026-08-21:
// `-m "@김현철 GDK-510 멘션 해석이 …"` posted a comment whose body had lost
// "GDK-510 멘션" — the three-word candidate matched and the mention node ate
// it. Resolution must never consume words the shorter name already resolved.
func TestCommentMentionDoesNotSwallowFollowingWords(t *testing.T) {
	f := newFakeJira(t)
	f.searchUsers = func(q string) string {
		if strings.Contains(q, "Dana") {
			return `[{"accountId":"acc-dw","displayName":"Dana Whitfield","active":true}]`
		}
		return `[]`
	}
	mirror(t, f.URL)

	_, err := capture(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "@Dana please review GDK-510"})
	})
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	body := commentADF(f)
	if !strings.Contains(body, `"id":"acc-dw"`) {
		t.Fatalf("mention not resolved: %s", body)
	}
	if !strings.Contains(body, `"text":"@Dana"`) {
		t.Fatalf("mention consumed more than the name: %s", body)
	}
	for _, word := range []string{"please", "review", "GDK-510"} {
		if !strings.Contains(body, word) {
			t.Fatalf("body lost %q: %s", word, body)
		}
	}
	// One hit on the first (shortest) query is the whole answer — the longer
	// candidates must not even be asked.
	t.Logf("SearchUsers queries=%v", f.searchQueries)
	if len(f.searchQueries) != 1 || f.searchQueries[0] != "Dana" {
		t.Fatalf("queries %v, want exactly [Dana]", f.searchQueries)
	}
}

// A shorter name that names two people is the only reason to reach for a
// longer one. The fake matches the two-word name exactly, as a site whose
// search is stricter would.
func TestCommentTwoWordMentionExtendsOnlyWhenNeeded(t *testing.T) {
	f := newFakeJira(t)
	f.searchUsers = func(q string) string {
		if q == "Dana Whitfield" {
			return `[{"accountId":"acc-dw","displayName":"Dana Whitfield","active":true}]`
		}
		return `[]`
	}
	mirror(t, f.URL)

	_, err := capture(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "@Dana Whitfield please look"})
	})
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	body := commentADF(f)
	if !strings.Contains(body, `"type":"mention"`) || !strings.Contains(body, `"id":"acc-dw"`) {
		t.Fatalf("two-word mention not adopted: %s", body)
	}
	t.Logf("SearchUsers queries=%v count=%d", f.searchQueries, len(f.searchQueries))
	if len(f.searchQueries) > 3 {
		t.Fatalf("SearchUsers calls %d (%v), want ≤ 3", len(f.searchQueries), f.searchQueries)
	}
	// Shortest first, and the search stops as soon as one name resolves — the
	// original assertion here pinned longest-first, which is the order that
	// swallowed body text against a live site (see
	// TestCommentMentionDoesNotSwallowFollowingWords).
	if len(f.searchQueries) == 0 || f.searchQueries[0] != "Dana" {
		t.Fatalf("first query %v, want the 1-word candidate first", f.searchQueries)
	}
	if last := f.searchQueries[len(f.searchQueries)-1]; last != "Dana Whitfield" {
		t.Fatalf("stopped at %q, want to stop at the resolving 2-word name", last)
	}
	foundTwo := false
	for _, q := range f.searchQueries {
		if q == "Dana Whitfield" {
			foundTwo = true
		}
	}
	if !foundTwo {
		t.Fatalf("2-word candidate never queried: %v", f.searchQueries)
	}
}

func TestCommentRepeatedMentionUsesSearchCache(t *testing.T) {
	f := newFakeJira(t)
	f.searchUsers = func(q string) string {
		if q == "Dana" {
			return `[{"accountId":"acc-dana","displayName":"Dana Whitfield","active":true}]`
		}
		return `[]`
	}
	mirror(t, f.URL)

	_, err := capture(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "hi @Dana and again @Dana"})
	})
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	body := commentADF(f)
	if !strings.Contains(body, `"type":"mention"`) || !strings.Contains(body, `"id":"acc-dana"`) {
		t.Fatalf("mention not sent: %s", body)
	}
	t.Logf("SearchUsers queries=%v count=%d", f.searchQueries, len(f.searchQueries))
	nDana := 0
	for _, q := range f.searchQueries {
		if q == "Dana" {
			nDana++
		}
	}
	if nDana != 1 {
		t.Fatalf("SearchUsers(%q) = %d (%v), want 1 (cache)", "Dana", nDana, f.searchQueries)
	}
}

// GDK-894: an `@` inside markdown code is data about code, not a person.
// The site must die at extraction, before the origin is ever asked — a fuzzy
// user search will happily answer `@Dana` quoted in a log line with a human.
func TestCommentMentionInCodeSpanIsNotSearched(t *testing.T) {
	f := newFakeJira(t)
	f.searchUsers = func(string) string {
		return `[{"accountId":"acc-dana","displayName":"Dana Whitfield","active":true}]`
	}
	mirror(t, f.URL)

	_, err := capture(t, func() error {
		// Space before the @: the glued form `@Dana` is already excluded by
		// the whitespace-start rule — this shape is the one that leaks.
		return cmdComment([]string{"NMB-1", "-m", "fallback: `pin @Dana now` in the log"})
	})
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	if len(f.searchQueries) != 0 {
		t.Fatalf("SearchUsers ran for a code-span token: %v", f.searchQueries)
	}
	body := commentADF(f)
	if strings.Contains(body, `"type":"mention"`) {
		t.Fatalf("code-span token became a mention node: %s", body)
	}
	if !strings.Contains(body, "@Dana") {
		t.Fatalf("code-span token lost from the body: %s", body)
	}
}

// Same contract for fenced blocks: the whole fence is code, @ included.
func TestCommentMentionInFenceIsNotSearched(t *testing.T) {
	f := newFakeJira(t)
	f.searchUsers = func(string) string {
		return `[{"accountId":"acc-dana","displayName":"Dana Whitfield","active":true}]`
	}
	mirror(t, f.URL)

	_, err := capture(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "before\n```\n@dana debug flag\n```\nafter"})
	})
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	if len(f.searchQueries) != 0 {
		t.Fatalf("SearchUsers ran for a fenced token: %v", f.searchQueries)
	}
	if body := commentADF(f); strings.Contains(body, `"type":"mention"`) {
		t.Fatalf("fenced token became a mention node: %s", body)
	}
}

// GDK-894: `@scope/name` is a package path or handle, not a person (an npm
// scoped package in a comment nearly summoned a user). The site is dropped
// whole — a display name containing `/` is vanishingly rare, and the failure
// mode of dropping is the safe one: plain text, nobody summoned.
func TestCommentScopedPathIsNotAMention(t *testing.T) {
	f := newFakeJira(t)
	f.searchUsers = func(string) string {
		return `[{"accountId":"acc-dana","displayName":"Dana Whitfield","active":true}]`
	}
	mirror(t, f.URL)

	_, err := capture(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "pin @xterm/xterm 6.0.0 as the fallback"})
	})
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	if len(f.searchQueries) != 0 {
		t.Fatalf("SearchUsers ran for a path token: %v", f.searchQueries)
	}
	body := commentADF(f)
	if strings.Contains(body, `"type":"mention"`) {
		t.Fatalf("path token became a mention node: %s", body)
	}
	if !strings.Contains(body, "xterm/xterm") {
		t.Fatalf("path token lost from the body: %s", body)
	}
}

// GDK-1125/GDK-1544, one defect recorded twice: a CSS at-rule quoted in a
// comment — @media in a media query, @theme loose in prose — went to the
// origin's user search and came back as "did not resolve to a user", which an
// agent reads as a failed write. At-rules join code spans and paths as tokens
// that die at extraction: SearchUsers never runs, nothing warns, and the body
// lands exactly as typed. The third body pins that the code-span half of the
// class has held since GDK-894.
func TestCommentAtRuleIsNotSearched(t *testing.T) {
	f := newFakeJira(t)
	f.searchUsers = func(string) string {
		return `[{"accountId":"acc-dana","displayName":"Dana Whitfield","emailAddress":"dana@example.com","active":true}]`
	}
	mirror(t, f.URL)

	cases := []struct{ body, token string }{
		{"@theme 밖이라 token-catalog 드리프트 없음", "@theme"},
		{"repro needs @media (prefers-color-scheme: dark)", "@media"},
		{"wrap it in `@media (prefers-color-scheme: dark)`", "@media"},
	}
	for _, tc := range cases {
		stdout, stderr, err := captureBoth(t, func() error {
			return cmdComment([]string{"NMB-1", "-m", tc.body})
		})
		if err != nil {
			t.Fatalf("%q: %v", tc.body, err)
		}
		if len(f.searchQueries) != 0 {
			t.Errorf("%q: SearchUsers ran for an at-rule: %v", tc.body, f.searchQueries)
		}
		if strings.Contains(stdout+stderr, "did not resolve") {
			t.Errorf("%q: at-rule produced an unresolved-mention warning: stdout %q stderr %q", tc.body, stdout, stderr)
		}
		if !f.called("POST /issue/NMB-1/comment") {
			t.Fatalf("%q: comment not sent; calls %v", tc.body, f.calls)
		}
		got := commentADF(f)
		if strings.Contains(got, `"type":"mention"`) {
			t.Errorf("%q: at-rule became a mention node: %s", tc.body, got)
		}
		if !strings.Contains(got, tc.token) {
			t.Errorf("%q: token %q lost from the body: %s", tc.body, tc.token, got)
		}
	}
}

// GDK-894: a live origin's user search answered a plain table-cell word with
// every user on the site (18/18) — nobody's name contained the token — and
// the comment was refused as "ambiguous". All-match is no-match: a hit whose
// display name and email do not contain the typed token (case-folded) is not
// a hit, and the comment posts with the token left as text.
func TestCommentMentionEveryUserMatchIsNoMatch(t *testing.T) {
	f := newFakeJira(t)
	f.searchUsers = func(string) string {
		return `[{"accountId":"acc-1","displayName":"Alice Park","active":true},
			{"accountId":"acc-2","displayName":"Bob Kim","active":true},
			{"accountId":"acc-3","displayName":"Carrol Lee","active":true}]`
	}
	mirror(t, f.URL)

	stdout, stderr, err := captureBoth(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "| @gamma | keep |"})
	})
	if err != nil {
		t.Fatalf("all-match must not refuse the write: %v", err)
	}
	if !f.called("POST /issue/NMB-1/comment") {
		t.Fatalf("comment not sent; calls %v", f.calls)
	}
	body := commentADF(f)
	if strings.Contains(body, `"type":"mention"`) {
		t.Fatalf("all-match must stay plain text: %s", body)
	}
	if !strings.Contains(body, "@gamma") {
		t.Fatalf("token lost from the body: %s", body)
	}
	if !strings.Contains(stderr, "@gamma") {
		t.Fatalf("stderr must name the unresolved token: %q", stderr)
	}
	if strings.Contains(stdout, "matches") {
		t.Fatalf("refusal text leaked to stdout: %q", stdout)
	}
}

// GDK-894: a body that will change on the origin must not change silently —
// resolution success gets the same one-line stderr the unresolved warning
// has, so the author sees who each token became.
func TestCommentMentionResolvedNotifiesStderr(t *testing.T) {
	f := newFakeJira(t)
	f.searchUsers = func(q string) string {
		switch q {
		case "Dana":
			return `[{"accountId":"acc-dana","displayName":"Dana Whitfield","active":true}]`
		case "Marco":
			return `[{"accountId":"acc-marco","displayName":"Marco Reyes","active":true}]`
		}
		return `[]`
	}
	mirror(t, f.URL)

	stdout, stderr, err := captureBoth(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "hi @Dana, cc @Marco"})
	})
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	if !strings.Contains(stderr, "gadak: mention: @Dana -> Dana Whitfield, @Marco -> Marco Reyes") {
		t.Fatalf("stderr missing the resolution notice: %q", stderr)
	}
	if strings.Contains(stdout, "mention:") {
		t.Fatalf("notice leaked to stdout: %q", stdout)
	}
}

// Site extraction is where non-people die (GDK-894, GDK-1125, GDK-1544). The
// email row pins the pre-existing rule — only a string-start/whitespace-
// preceded `@` is a site — which is what keeps a@b.com from ever being
// searched.
func TestMentionSitesSkipsNonPeople(t *testing.T) {
	cases := []struct {
		name string
		body string
		want [][]string
	}{
		{"inline code span, space-led", "see `pin @Dana now` in the log", nil},
		// Pre-existing rule, pinned: an @ glued to the opening backtick never
		// started a site (backtick is not whitespace) — it stays excluded.
		{"inline code span, glued", "see `@Dana` in the log", nil},
		{"fenced block", "before\n```\n@dana x\n```\nafter", nil},
		{"scoped path", "pin @xterm/xterm 6.0.0", nil},
		{"email mid-token", "mail a@b.com now", nil},
		// A CSS at-rule quoted in prose is data about a stylesheet, not a
		// person — the class GDK-1125 (@media) and GDK-1544 (@theme) both
		// recorded. Dropped whole like a path token: nobody named "Media" is
		// reachable this way, and the safe direction is plain text.
		{"CSS at-rule, prose", "@theme 밖이라 token-catalog 드리프트 없음", nil},
		{"CSS at-rule, space-led query", "fixed @media (prefers-color-scheme: dark)", nil},
		{"CSS at-rule, glued paren", "wrap @media(max-width: 600px) in a span", nil},
		{"CSS at-rule, hyphenated", "@font-face {", nil},
		{"CSS at-rule, case-folded", "@MEDIA screen and (min-width: 30em)", nil},
		{"CSS at-rule inside a code span", "see `@media (prefers-color-scheme: dark)` in the log", nil},
		// The at-rule test is on the @-glued identifier only: a plain mention
		// whose sentence later says "media" stays a live site.
		{"name next to an at-rule word", "@Dana reviews the media query", [][]string{{"Dana", "Dana reviews", "Dana reviews the"}}},
		// GDK-976: a pixel-density notation glued after an @ is technical
		// data, never an account name — the runes after it (× and the closing
		// paren) are not in any name alphabet. Same trade as the classes
		// above: dropping the site leaves plain text, which is what it was.
		{"pixel density, observed", "... 1206×2622 PNG(402×874 @3×) looks crisp", nil},
		{"pixel density, mid-sentence", "cap the shot at @3× density", nil},
		// The name alphabet carries @ and + so the email provision (GDK-510)
		// still has a site to resolve — pinned here beside the density rows
		// because the filter is exactly where the two could collide.
		{"email stays a site", "cc @dana@example.com on the fix", [][]string{{"dana@example.com", "dana@example.com on", "dana@example.com on the"}}},
		// ASCII @2x is letters-and-digits all the way, so it stays a live
		// site — pinned here as the known residual. The issue's own out: the
		// warning is accurate and the mention is left as typed, so keeping
		// the search for a handle that could be real is the safe direction.
		{"pixel density, ascii survives", "render at @2x scale", [][]string{{"2x", "2x scale"}}},
		// Names outside ASCII are why the filter is a rune class, not a
		// letters-of-the-English-alphabet check: a Korean display name is a
		// first-class mention here.
		{"Korean display name", "이번 화면은 @김철수 담당 입니다", [][]string{{"김철수", "김철수 담당", "김철수 담당 입니다"}}},
		{"digits in a name", "@J2 가 결제 확인했습니다", [][]string{{"J2", "J2 가", "J2 가 결제"}}},
		// Third candidate keeps the code span because wordEndOffsets only
		// breaks at whitespace or a word-initial `@` — fine: the search for
		// "Dana and `@Dana`" can't contain-match anyone (GDK-894 filter).
		{"plain mention survives next to code", "hi @Dana and `@Dana` again", [][]string{{"Dana", "Dana and", "Dana and `@Dana`"}}},
	}
	for _, tc := range cases {
		got := mentionSites(tc.body)
		if len(got) != len(tc.want) {
			t.Errorf("%s: sites %v, want %v", tc.name, got, tc.want)
			continue
		}
		for i := range got {
			if strings.Join(got[i], "|") != strings.Join(tc.want[i], "|") {
				t.Errorf("%s: site %d = %q, want %q", tc.name, i, got[i], tc.want[i])
			}
		}
	}
}

func commentPOSTBody(t *testing.T, f *fakeJira) map[string]json.RawMessage {
	t.Helper()
	raw := f.bodies["POST /issue/NMB-1/comment"]
	if raw == "" {
		t.Fatalf("no comment POST (calls %v)", f.calls)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("comment POST %s: %v", raw, err)
	}
	return body
}

// TestCommentWithoutFlagsOmitsVisibilityAndProperties is the GDK-511
// regression: a flagless comment POST is still {"body":…} only.
func TestCommentWithoutFlagsOmitsVisibilityAndProperties(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	if _, err := capture(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "checked on staging"})
	}); err != nil {
		t.Fatalf("comment: %v", err)
	}
	body := commentPOSTBody(t, f)
	if _, ok := body["visibility"]; ok {
		t.Errorf("flagless POST must omit visibility: %s", f.bodies["POST /issue/NMB-1/comment"])
	}
	if _, ok := body["properties"]; ok {
		t.Errorf("flagless POST must omit properties: %s", f.bodies["POST /issue/NMB-1/comment"])
	}
	if _, ok := body["body"]; !ok {
		t.Errorf("flagless POST missing body: %s", f.bodies["POST /issue/NMB-1/comment"])
	}
	want, err := json.Marshal(map[string]any{"body": jira.Doc("checked on staging", nil)})
	if err != nil {
		t.Fatal(err)
	}
	if f.bodies["POST /issue/NMB-1/comment"] != string(want) {
		t.Errorf("flagless POST body not byte-identical\n got: %s\nwant: %s", f.bodies["POST /issue/NMB-1/comment"], want)
	}
}

func TestCommentInternalPostsJSMProperty(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	if _, err := capture(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "x", "--internal"})
	}); err != nil {
		t.Fatalf("comment --internal: %v", err)
	}
	body := commentPOSTBody(t, f)
	raw, ok := body["properties"]
	if !ok {
		t.Fatalf("missing properties: %s", f.bodies["POST /issue/NMB-1/comment"])
	}
	var props []struct {
		Key   string `json:"key"`
		Value struct {
			Internal bool `json:"internal"`
		} `json:"value"`
	}
	if err := json.Unmarshal(raw, &props); err != nil {
		t.Fatalf("properties %s: %v", raw, err)
	}
	if len(props) == 0 || props[0].Key != "sd.public.comment" || !props[0].Value.Internal {
		t.Errorf("properties = %s, want [{key:sd.public.comment, value:{internal:true}}]", raw)
	}
}

func TestCommentVisibilityPostsRole(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	if _, err := capture(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "x", "--visibility", "role=Administrators"})
	}); err != nil {
		t.Fatalf("comment --visibility: %v", err)
	}
	body := commentPOSTBody(t, f)
	raw, ok := body["visibility"]
	if !ok {
		t.Fatalf("missing visibility: %s", f.bodies["POST /issue/NMB-1/comment"])
	}
	var vis struct {
		Type  string `json:"type"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(raw, &vis); err != nil {
		t.Fatalf("visibility %s: %v", raw, err)
	}
	if vis.Type != "role" || vis.Value != "Administrators" {
		t.Errorf("visibility = %+v, want role/Administrators", vis)
	}
}

func TestIssueMarksRestrictedAndInternalComments(t *testing.T) {
	mirror(t, "https://unused.example.com")
	db, err := store.Open(filepath.Join(os.Getenv("GADAK_HOME"), "gadak.db"))
	if err != nil {
		t.Fatal(err)
	}
	jsdFalse := false
	if _, err := db.UpsertIssues(context.Background(), store.Batch{
		Records: []store.IssueRecord{{
			Item: store.Item{
				ID: "jira:vis-1", SourceID: "jira", Kind: "issue", ExternalID: "vis-1",
				Key: "VIS-1", Title: "visibility fixture",
				CreatedAt: "2026-07-01T00:00:00.000Z", UpdatedAt: "2026-08-01T00:00:00.000Z",
			},
			Issue: store.Issue{ProjectKey: "NMB", StatusCategory: "new", Status: "To Do", StatusID: "1"},
			Comments: []store.Comment{
				{
					ID: "jira:c-vis", ExternalID: "c-vis", Author: "Dana",
					BodyText: "admins only", CreatedAt: "2026-07-02T00:00:00.000Z",
					VisibilityType: "role", VisibilityValue: "Administrators",
				},
				{
					ID: "jira:c-int", ExternalID: "c-int", Author: "Dana",
					BodyText: "jsm note", CreatedAt: "2026-07-03T00:00:00.000Z",
					JsdPublic: &jsdFalse,
				},
				{
					ID: "jira:c-pub", ExternalID: "c-pub", Author: "Dana",
					BodyText: "everyone", CreatedAt: "2026-07-04T00:00:00.000Z",
				},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	out, err := capture(t, func() error { return cmdIssue([]string{"VIS-1"}) })
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	if !strings.Contains(out, "[restricted: role Administrators]") {
		t.Errorf("human output missing restricted mark:\n%s", out)
	}
	if !strings.Contains(out, "[internal]") {
		t.Errorf("human output missing internal mark:\n%s", out)
	}
	if !strings.Contains(out, "everyone") {
		t.Errorf("human output missing unrestricted body:\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "everyone") && (strings.Contains(line, "[restricted") || strings.Contains(line, "[internal]")) {
			t.Errorf("unrestricted comment was marked: %s", line)
		}
	}

	js, err := capture(t, func() error { return cmdIssue([]string{"VIS-1", "--json"}) })
	if err != nil {
		t.Fatalf("issue --json: %v", err)
	}
	var doc struct {
		Comments []store.DetailComment `json:"comments"`
	}
	if err := json.Unmarshal([]byte(js), &doc); err != nil {
		t.Fatalf("decode %s: %v", js, err)
	}
	if len(doc.Comments) != 3 {
		t.Fatalf("comments = %d, want 3", len(doc.Comments))
	}
	byID := map[string]store.DetailComment{}
	for _, c := range doc.Comments {
		byID[c.ExternalID] = c
	}
	vis := byID["c-vis"]
	if vis.VisibilityType != "role" || vis.VisibilityValue != "Administrators" {
		t.Errorf("c-vis visibility = %q/%q", vis.VisibilityType, vis.VisibilityValue)
	}
	if vis.JsdPublic != nil {
		t.Errorf("c-vis jsd_public = %v, want null", vis.JsdPublic)
	}
	in := byID["c-int"]
	if in.JsdPublic == nil || *in.JsdPublic {
		t.Errorf("c-int jsd_public = %v, want false", in.JsdPublic)
	}
	if in.VisibilityType != "" || in.VisibilityValue != "" {
		t.Errorf("c-int visibility = %q/%q, want empty", in.VisibilityType, in.VisibilityValue)
	}
	pub := byID["c-pub"]
	if pub.VisibilityType != "" || pub.VisibilityValue != "" || pub.JsdPublic != nil {
		t.Errorf("c-pub visibility=%q/%q jsd=%v, want empty/null", pub.VisibilityType, pub.VisibilityValue, pub.JsdPublic)
	}
	if !strings.Contains(js, `"jsd_public": null`) && !strings.Contains(js, `"jsd_public":null`) {
		t.Errorf("JSON missing null jsd_public:\n%s", js)
	}
}

func TestCommentVisibilityDuplicateIsUsageError(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	_, err := capture(t, func() error {
		return cmdComment([]string{"NMB-1", "-m", "x",
			"--visibility", "role=Administrators", "--visibility", "group=jira-software-users"})
	})
	if err == nil {
		t.Fatal("duplicate --visibility must be refused")
	}
	if !strings.Contains(err.Error(), "visibility") {
		t.Errorf("error %q, want it to name visibility", err)
	}
	if f.called("POST /issue/NMB-1/comment") {
		t.Fatalf("duplicate flag reached Jira: %v", f.calls)
	}
}

func TestWritesRefuseToRunWithoutACredential(t *testing.T) {
	f := newFakeJira(t)
	cfg := mirror(t, f.URL)
	cfg.Token = ""
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}

	tmp := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(tmp, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func() error{
		"comment":    func() error { return cmdComment([]string{"NMB-1", "-m", "hello"}) },
		"transition": func() error { return cmdTransition([]string{"NMB-1", "완료"}) },
		"close":      func() error { return cmdClose([]string{"NMB-1"}) },
		"assign":     func() error { return cmdAssign([]string{"NMB-1", "marco@example.com"}) },
		"create":     func() error { return cmdCreate([]string{"a summary", "--project", "NMB", "--type", "Task"}) },
		"attach":     func() error { return cmdAttach([]string{"NMB-1", tmp}) },
		"edit":       func() error { return cmdEdit([]string{"NMB-1", "--summary", "renamed"}) },
		"link":       func() error { return cmdLink([]string{"NMB-1", "NMB-2", "--type", "blocks"}) },
	} {
		_, err := capture(t, run)
		// GDK-454: writes share config.ErrNotConfigured (plus the
		// writes-go-to-Jira addendum). The old "no Jira credential" copy
		// was one of five sentences for the same empty workspace.
		if err == nil || !strings.Contains(err.Error(), config.ErrNotConfigured.Error()) {
			t.Errorf("%s without a credential: %v", name, err)
		}
	}
	// Nothing was attempted against Jira, so no partial write can be in flight.
	if len(f.calls) != 0 {
		t.Errorf("called Jira anyway: %v", f.calls)
	}
}

/* ── issue --derive (GDK-111) ── */

// seedDerivable adds a second issue to the mirror mirror() already created, with
// a changelog that exercises every rule store.Derive implements: a resolution
// that is later undone, two reopens (one of them into a status the site's
// category list does not cover), an assignee change, and a comment that follows
// the last reopen. It goes in through db.UpsertIssues — the same path the
// connector uses — so the stored derived columns are store.Derive's own output
// and never a hand-written expectation.
//
// Status display names are Korean while the ids stay the site's: a rule that
// branched on a name instead of a category would score this issue differently
// from the English site, which is the defect data-model.md's "Derived field
// rules" and the repo CLAUDE.md both call out.
//
// It also parks one issue in each of the workflow's other statuses. The site's
// status list is fetched from Jira at sync time and never mirrored, so an
// offline reader can only recover a status id's category from an issue that
// currently sits in it — the same shape a real mirror has, where every status
// the workflow uses is occupied by something.
func seedDerivable(t *testing.T) {
	t.Helper()
	db, err := store.Open(filepath.Join(os.Getenv("GADAK_HOME"), "gadak.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	ko := map[string]string{"1": "해야 할 일", "3": "진행 중", "5": "완료", "9": "릴리즈 대기"}
	at := func(day int) string { return "2026-07-0" + strconv.Itoa(day) + "T00:00:00.000Z" }
	status := func(day int, from, to string) store.ChangeEntry {
		return store.ChangeEntry{
			ID: "jira:h7-" + strconv.Itoa(day), At: at(day), Author: "Dana Whitfield",
			Field: "status", FromValue: ko[from], FromID: from, ToValue: ko[to], ToID: to,
		}
	}
	if _, err := db.UpsertIssues(context.Background(), store.Batch{
		// "9" is deliberately absent: an id the site's status list does not cover
		// counts as not-done, which can only ever miss a reopen (data-model.md).
		Categories: map[string]string{"1": "new", "3": "inprogress", "5": "done"},
		Priorities: []string{"Highest", "High", "Medium"},
		Records: []store.IssueRecord{{
			Item: store.Item{
				ID: "jira:1007", SourceID: "jira", Kind: "issue", ExternalID: "1007", Key: "NMB-7",
				Title:     "the retry fix keeps coming back",
				CreatedAt: "2026-07-01T00:00:00.000Z", UpdatedAt: "2026-07-08T00:00:00.000Z",
			},
			Issue: store.Issue{
				ProjectKey: "NMB", IssueType: "Bug", IssueTypeID: "10004",
				Status: ko["3"], StatusID: "3", StatusCategory: "inprogress",
				Priority: "Medium", Assignee: "Grace Okafor", AssigneeID: "acc-go",
			},
			Comments: []store.Comment{
				{ID: "jira:c-7a", ExternalID: "c-7a", Author: "Marco Reyes",
					BodyText: "before the last reopen", CreatedAt: at(2)},
				{ID: "jira:c-7b", ExternalID: "c-7b", Author: "Grace Okafor",
					BodyText: "the retry fix regressed on the sandbox gateway", CreatedAt: "2026-07-06T01:00:00.000Z"},
				{ID: "jira:c-7c", ExternalID: "c-7c", Author: "Dana Whitfield",
					BodyText: "a later comment", CreatedAt: at(8)},
			},
			Changelog: []store.ChangeEntry{
				status(1, "1", "3"),
				status(2, "3", "5"), // into done
				status(3, "5", "1"), // reopen #1
				{ID: "jira:h7-4", At: at(4), Author: "Dana Whitfield",
					Field: "assignee", FromValue: "Dana Whitfield", ToValue: "Grace Okafor"},
				status(5, "1", "5"), // into done again
				status(6, "5", "9"), // reopen #2: 9 is unmapped, so not done
				status(7, "9", "3"), // unmapped -> inprogress is not a reopen
			},
			Links: []store.Link{{Type: "Cloners", Direction: "outward", TargetKey: "NMS-42"}}, // the clone displays "clones NMS-42" (GDK-1214)
		}, anchor("1008", "NMB-8", "1", "new", ko), anchor("1009", "NMB-9", "5", "done", ko)},
	}); err != nil {
		t.Fatalf("seed NMB-7: %v", err)
	}
}

// anchor is an issue parked in one status, so the mirror carries that status
// id's category. No changelog: its only job is to be somewhere.
func anchor(id, key, statusID, category string, names map[string]string) store.IssueRecord {
	return store.IssueRecord{
		Item: store.Item{
			ID: "jira:" + id, SourceID: "jira", Kind: "issue", ExternalID: id, Key: key,
			Title: "parked in " + names[statusID], CreatedAt: "2026-07-01T00:00:00.000Z",
			UpdatedAt: "2026-07-01T00:00:00.000Z",
		},
		Issue: store.Issue{
			ProjectKey: "NMB", IssueType: "Task", IssueTypeID: "10001",
			Status: names[statusID], StatusID: statusID, StatusCategory: category,
		},
	}
}

// issuesColumns is the set contract 2 is checked against: the real column names
// of the issues table, read from the mirror rather than typed out here.
func issuesColumns(t *testing.T) map[string]bool {
	t.Helper()
	db, err := openReadOnly()
	if err != nil {
		t.Fatalf("open read-only: %v", err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT name FROM pragma_table_info('issues')`)
	if err != nil {
		t.Fatalf("pragma: %v", err)
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		cols[n] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !cols["reopen_count"] {
		t.Fatalf("pragma returned no issues columns: %v", cols)
	}
	return cols
}

// derivedFieldNames pulls every `name = value` head off the rendered derivation.
// The command prints a derived field name in column 0 and nothing else there,
// which is what makes contract 2 checkable instead of eyeballed.
func derivedFieldNames(out string) []string {
	var names []string
	for _, line := range strings.Split(out, "\n") {
		if line == "" || line[0] == ' ' || line[0] == '\t' {
			continue
		}
		name, _, ok := strings.Cut(line, " = ")
		if !ok || strings.ContainsAny(name, " \t") {
			continue
		}
		names = append(names, name)
	}
	return names
}

// TestIssueDeriveShowsTheDerivation is the recurrence gate for GDK-111. It pins
// the rendered derivation against the very values internal/store/derive_test.go
// asserts (TestDerive's "multiple reopens keep the newest" and "an unmapped
// status counts as not done", and TestDeriveReopenReason), by reading them back
// off the row store.Derive itself wrote.
func TestIssueDeriveShowsTheDerivation(t *testing.T) {
	mirror(t, "https://unused.example.com")
	seedDerivable(t)

	out, err := capture(t, func() error { return cmdIssue([]string{"nmb-7", "--derive"}) })
	if err != nil {
		t.Fatalf("issue --derive: %v\n%s", err, out)
	}

	// The stored row is store.Derive's output at sync time; the command must
	// print the same numbers by calling the same function, not by recomputing.
	db, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	lites, err := lookup(db, []string{"NMB-7"})
	if err != nil || len(lites) != 1 {
		t.Fatalf("lookup: %v %d", err, len(lites))
	}
	_ = db.Close()
	l := lites[0]
	if l.ReopenCount != 2 {
		t.Fatalf("fixture stored reopen_count = %d, want 2 — the seed no longer matches derive_test.go", l.ReopenCount)
	}
	if l.ResolvedAt != nil {
		t.Fatalf("fixture stored resolved_at = %q, want NULL (the issue is not done now)", *l.ResolvedAt)
	}

	for _, want := range []string{
		// reopen_count, and the two rows that produced it, by category.
		"reopen_count = 2",
		"2026-07-03T00:00:00.000Z",
		"2026-07-06T00:00:00.000Z",
		"reopened_at = 2026-07-06T00:00:00.000Z",
		// resolved_at is NULL and the output says which rule cleared it.
		"resolved_at = (null)",
		// Categories, never display names, are what the rules key on.
		"done → new",
		"inprogress → done",
		// An id the site's category list does not cover is named as such.
		"(unmapped)",
		// The comment reopen_reason came from, identified.
		"the retry fix regressed on the sandbox gateway",
		// Fields the same one pass computes.
		"assignee_changed_at = 2026-07-04T00:00:00.000Z",
		"status_changed_at = 2026-07-07T00:00:00.000Z",
		"cloned_from = NMS-42",
		"priority_rank = 3",
		"comment_count = 3",
		// Calling the same function must reproduce what the sync wrote.
		"every value above matches what the last sync wrote",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("--derive output missing %q:\n%s", want, out)
		}
	}
	// Korean display names must be shown (they are the operator's vocabulary)
	// without any rule keying on them.
	if !strings.Contains(out, "진행 중") {
		t.Errorf("--derive dropped the site's own status names:\n%s", out)
	}

	// Contract 2: every field name the derivation prints is a real issues column.
	cols := issuesColumns(t)
	names := derivedFieldNames(out)
	if len(names) < 8 {
		t.Fatalf("only %d derived field names found — the output shape changed: %v", len(names), names)
	}
	unknown := []string{}
	for _, n := range names {
		if !cols[n] {
			unknown = append(unknown, n)
		}
	}
	if len(unknown) != 0 {
		t.Errorf("--derive invented %d field names that are not issues columns: %v", len(unknown), unknown)
	}

	// An issue with no reopen must still explain itself rather than print nothing.
	out, err = capture(t, func() error { return cmdIssue([]string{"NMB-1", "--derive"}) })
	if err != nil {
		t.Fatalf("issue --derive (no reopen): %v", err)
	}
	for _, want := range []string{"reopen_count = 0", "reopen_reason = (empty)"} {
		if !strings.Contains(out, want) {
			t.Errorf("--derive on a never-reopened issue missing %q:\n%s", want, out)
		}
	}

	// --json is an agent-facing contract; --derive must not reshape it.
	out, err = capture(t, func() error { return cmdIssue([]string{"NMB-7", "--json"}) })
	if err != nil {
		t.Fatalf("issue --json: %v", err)
	}
	if strings.Contains(out, "derivation") || !strings.Contains(out, `"reopen_count": 2`) {
		t.Errorf("--json changed shape:\n%s", out)
	}
}

// TestIssueDeriveReportsAnIncompleteCategoryMap pins the honest-failure half of
// the command. The site's status list is fetched from Jira during sync and is
// not mirrored, so an offline recomputation can lose a status id no issue sits
// in any more. When that happens --derive must say so and show the divergence
// from the stored column — never print the smaller number as if it were fact.
func TestIssueDeriveReportsAnIncompleteCategoryMap(t *testing.T) {
	mirror(t, "https://unused.example.com")
	seedDerivable(t)

	// NMB-9 was the only issue sitting in status 5, so removing it takes the
	// "done" category for that id out of everything an offline reader can see.
	db, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DeleteItems(context.Background(), "jira", []string{"NMB-9"}); err != nil {
		t.Fatalf("delete NMB-9: %v", err)
	}
	_ = db.Close()

	out, err := capture(t, func() error { return cmdIssue([]string{"NMB-7", "--derive"}) })
	if err != nil {
		t.Fatalf("issue --derive: %v", err)
	}
	for _, want := range []string{
		"NOT covered",
		"reopen_count: stored 2, recomputed 0",
		"re-run `gadak sync`",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("--derive hid an incomplete category map, missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "every value above matches what the last sync wrote") {
		t.Errorf("--derive claimed agreement while the category map was short:\n%s", out)
	}
}

// GDK-1394: the text form prints the markdown source, so what an agent reads
// is what `edit -m -` takes back. A heading must come out as `##`, bold as
// `**`, and FromMarkdown of the printed text must be the stored document —
// PlainText pressed all of that flat and made the CLI round trip lossy while
// the web editor (same adf.Present) kept it.
func TestIssuePrintsMarkdownSource(t *testing.T) {
	mirror(t, "https://unused.example.com")
	db, err := store.Open(filepath.Join(os.Getenv("GADAK_HOME"), "gadak.db"))
	if err != nil {
		t.Fatal(err)
	}
	rich := json.RawMessage(`{"type":"doc","version":1,"content":[` +
		`{"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"Repro"}]},` +
		`{"type":"paragraph","content":[{"type":"text","text":"run "},{"type":"text","text":"bd ready","marks":[{"type":"code"}]},{"type":"text","text":" twice"}]},` +
		`{"type":"bulletList","content":[{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"second call "},{"type":"text","text":"drops","marks":[{"type":"strong"}]},{"type":"text","text":" the key"}]}]}]}]}`)
	commentADF := json.RawMessage(`{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"seen on "},{"type":"text","text":"staging","marks":[{"type":"em"}]}]}]}`)
	if _, err := db.UpsertIssues(context.Background(), store.Batch{
		Records: []store.IssueRecord{{
			Item: store.Item{
				ID: "jira:1003", SourceID: "jira", Kind: "issue", ExternalID: "1003", Key: "NMB-3",
				Title: "formatted body", BodyText: "Repro\nrun bd ready twice\nsecond call drops the key",
				CreatedAt: "2026-08-01T00:00:00.000Z", UpdatedAt: "2026-08-01T00:00:00.000Z",
			},
			Issue: store.Issue{ProjectKey: "NMB", StatusCategory: "new", Status: "To Do", DescriptionADF: rich},
			Comments: []store.Comment{{
				ID: "jira:c-3", ExternalID: "c-3", Author: "Marco Reyes",
				BodyADF: commentADF, BodyText: "seen on staging", CreatedAt: "2026-08-02T00:00:00.000Z",
			}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	out, err := capture(t, func() error { return cmdIssue([]string{"NMB-3"}) })
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	wantDesc := "## Repro\n\nrun `bd ready` twice\n\n- second call **drops** the key"
	if !strings.Contains(out, "\ndescription\n"+indent(wantDesc)+"\n") {
		t.Fatalf("description must print as markdown source:\n%s", out)
	}
	if !strings.Contains(out, indent("seen on _staging_")) {
		t.Fatalf("comment must print as markdown source:\n%s", out)
	}
	// The round trip: the printed source parses back to the stored document.
	if got := string(adf.FromMarkdown(wantDesc)); got != string(rich) {
		var a, b any
		_ = json.Unmarshal([]byte(got), &a)
		_ = json.Unmarshal(rich, &b)
		if fmt.Sprint(a) != fmt.Sprint(b) {
			t.Fatalf("printed source does not round-trip:\n got %s\nwant %s", got, rich)
		}
	}

	out, err = capture(t, func() error { return cmdIssue([]string{"NMB-3", "--json"}) })
	if err != nil {
		t.Fatalf("issue --json: %v", err)
	}
	var doc struct {
		DescriptionMD string `json:"description_md"`
		Comments      []struct {
			BodyMD string `json:"body_md"`
		} `json:"comments"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if doc.DescriptionMD != wantDesc || len(doc.Comments) != 1 || doc.Comments[0].BodyMD != "seen on _staging_" {
		t.Fatalf("--json must carry description_md/body_md: %+v", doc)
	}
}

// TestSearchZeroMatchScopeHint — GDK-1612 on the search surface: an agent
// pasting a key from a workspace this profile does not mirror gets "0
// matches" (nothing at all on a pipe) and reads a defect. The same scope
// verdict `gadak sql` prints, on stderr; the TSV stdout contract is untouched.
func TestSearchZeroMatchScopeHint(t *testing.T) {
	mirror(t, "https://unused.example.com")

	out, stderr, err := captureBoth(t, func() error { return cmdSearch([]string{"D1-8228"}) })
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if !strings.Contains(stderr, "D1-8228") || !strings.Contains(stderr, "NMB") {
		t.Fatalf("0-match foreign-key search must name the key and the workspace's scope, got %q", stderr)
	}
	if strings.TrimSpace(out) != "" {
		t.Fatalf("stdout must stay empty on 0 matches (TSV contract), got %q", out)
	}

	_, ctl, err := captureBoth(t, func() error { return cmdSearch([]string{"sandbox"}) })
	if err != nil {
		t.Fatalf("search control: %v", err)
	}
	if strings.Contains(ctl, "outside this workspace") {
		t.Fatalf("matching search must not claim a scope miss, got %q", ctl)
	}
}

// TestIssueNotFoundNamesScope — GDK-1612 on the issue surface: for a key whose
// project this workspace does not mirror, "not in the mirror — check the key,
// or run `gadak sync`" is the wrong advice (sync pulls the configured scope,
// never a foreign project); the error now names the workspace that was read
// and what it holds. A key from a mirrored project keeps the old advice.
func TestIssueNotFoundNamesScope(t *testing.T) {
	mirror(t, "https://unused.example.com")

	_, _, err := captureBoth(t, func() error { return cmdIssue([]string{"D1-8228"}) })
	if err == nil {
		t.Fatal("foreign key must stay an error")
	}
	msg := err.Error()
	for _, want := range []string{"D1-8228", "NMB", "outside this workspace", "`gadak sync --issue D1-8228`"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error missing %q: %v", want, msg)
		}
	}

	_, _, ctlErr := captureBoth(t, func() error { return cmdIssue([]string{"NMB-404"}) })
	if ctlErr == nil {
		t.Fatal("unknown key in a mirrored project must stay an error")
	}
	if strings.Contains(ctlErr.Error(), "outside this workspace") {
		t.Fatalf("mirrored-project key must keep the check-the-key advice, got %v", ctlErr)
	}
}

// TestSearchJSONCarriesOriginURL — GDK-174. External surfaces (the Raycast
// extension that filed it) need an "Open in Jira" action from search --json
// alone. IssueLite.URL is items.url — the origin's own page for the row,
// exactly as sync stored it, the same single deep-link source `gadak open`
// uses (GDK-1149): no consumer-side URL assembly and no second assembler
// here. No FAIL-first: the field already ships (premise closed); this pin
// keeps it on the wire.
func TestSearchJSONCarriesOriginURL(t *testing.T) {
	mirror(t, "https://jira.example.com")
	db, err := store.Open(filepath.Join(os.Getenv("GADAK_HOME"), "gadak.db"))
	if err != nil {
		t.Fatal(err)
	}
	// Seeded the way a Jira Cloud sync stores it: <site>/browse/KEY —
	// byte-for-byte the URL `gadak open` opens for this key.
	if _, err := db.UpsertIssues(context.Background(), store.Batch{
		Categories: map[string]string{"3": "inprogress"},
		Records: []store.IssueRecord{{
			Item: store.Item{
				ID: "jira:1007", SourceID: "jira", Kind: "issue", ExternalID: "1007", Key: "NMB-7",
				Title: "url pin row", URL: "https://jira.example.com/browse/NMB-7",
				CreatedAt: "2026-07-01T00:00:00.000Z", UpdatedAt: "2026-08-01T00:00:00.000Z",
			},
			Issue: store.Issue{ProjectKey: "NMB", Status: "Open", StatusID: "1", StatusCategory: "new"},
		}},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	out, err := capture(t, func() error { return cmdSearch([]string{"--json", "NMB-7"}) })
	if err != nil {
		t.Fatalf("search --json: %v\n%s", err, out)
	}
	var body struct {
		Issues []struct {
			Key string `json:"key"`
			URL string `json:"url"`
		} `json:"issues"`
	}
	if err := json.Unmarshal([]byte(out), &body); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	if len(body.Issues) != 1 {
		t.Fatalf("issues = %d, want the NMB-7 row:\n%s", len(body.Issues), out)
	}
	if got := body.Issues[0].URL; got != "https://jira.example.com/browse/NMB-7" {
		t.Fatalf("url = %q, want the origin's own page for the row", got)
	}
}

// GDK-2075: an empty assignee (a script's unset variable) must be refused
// before any user search. It used to reach SearchUsers(""), whose answer
// includes accounts with no email — and strings.EqualFold("", "") picked the
// first of them, so `gadak assign KEY ""` assigned an app account.
// FAIL-first (2026-11-03): resolveAccount returned "qm:app-1" for "".
func TestResolveAccountRefusesEmptyAssignee(t *testing.T) {
	saveResolveAccountConfig(t, []config.Member{{Email: "", JiraAccountID: "712020:member"}})
	for _, who := range []string{"", "   "} {
		stub := &searchUsersStub{query: "<not called>", users: []jira.User{
			{AccountID: "qm:app-1", DisplayName: "Some Integration", Email: ""},
			{AccountID: "712020:abc", DisplayName: "Dana", Email: "dana@example.com"},
		}}
		id, err := resolveAccount(context.Background(), stub, who, "jira")
		if err == nil || !strings.Contains(err.Error(), "empty") {
			t.Fatalf("who=%q: got id %q, err %v; want an empty-assignee refusal", who, id, err)
		}
		if stub.query != "<not called>" {
			t.Fatalf("who=%q: SearchUsers was called with %q; the refusal must come first", who, stub.query)
		}
	}
}
