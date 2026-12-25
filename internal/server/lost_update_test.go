package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/store"
	"github.com/midagedev/gadak/internal/storetest"
)

// Writes built from the cache's copy must not undo what somebody else did
// since: labels and multi-value fields go out as what the person changed
// (GDK-2158), a description is compared with the origin's first (GDK-2159).

// richADF has every shape the presentation treats differently: a table, a
// panel, a mention, code and Korean.
const richADF = `{"type":"doc","version":1,"content":[
	{"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"재현 절차"}]},
	{"type":"panel","attrs":{"panelType":"info"},"content":[{"type":"paragraph","content":[{"type":"text","text":"note"}]}]},
	{"type":"paragraph","content":[{"type":"text","text":"담당 "},{"type":"mention","attrs":{"id":"acc","text":"@Dana","accessLevel":""}},{"type":"text","text":" 확인","marks":[{"type":"strong"}]}]},
	{"type":"table","attrs":{"isNumberColumnEnabled":false,"layout":"default"},"content":[{"type":"tableRow","content":[
		{"type":"tableHeader","attrs":{},"content":[{"type":"paragraph","content":[{"type":"text","text":"항목"}]}]},
		{"type":"tableHeader","attrs":{},"content":[{"type":"paragraph","content":[{"type":"text","text":"a|b"}]}]}]}]},
	{"type":"codeBlock","attrs":{"language":"go"},"content":[{"type":"text","text":"if a < b {\n\t*x*\n}"}]}]}`

type descriptionAnswer struct {
	Error   string  `json:"error"`
	Message string  `json:"message"`
	Current *string `json:"current"`
	MD      *string `json:"description_md"`
	Noop    bool    `json:"noop"`
}

func detailMD(t *testing.T, h http.Handler, key string) string {
	t.Helper()
	return decode[struct {
		MD string `json:"description_md"`
	}](t, get(t, h, apiBase+key+"/detail/", nil)).MD
}

func putDescription(t *testing.T, h http.Handler, key string, body map[string]any) (*httptest.ResponseRecorder, descriptionAnswer) {
	t.Helper()
	b, _ := json.Marshal(body)
	rec := send(t, h, http.MethodPut, apiBase+key+"/description/", string(b))
	return rec, decode[descriptionAnswer](t, rec)
}

// respelled is raw with its object keys in another order.
func respelled(t *testing.T, raw string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(v)
	if string(b) == raw {
		t.Fatal("fixture: respelling changed nothing")
	}
	return string(b)
}

func puts(f *fakeJira) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == "PUT /issue/NMB-1" {
			n++
		}
	}
	return n
}

// fillCache makes the search the source of NMB-1's row, as a sync does.
func fillCache(t *testing.T, h http.Handler) {
	t.Helper()
	if rec := send(t, h, http.MethodPut, apiBase+"NMB-1/summary/", `{"summary":"x"}`); rec.Code != http.StatusOK {
		t.Fatalf("fill the cache → %d: %s", rec.Code, rec.Body.String())
	}
}

func TestDescriptionChangedElsewhereIsRefused(t *testing.T) {
	cloud := func(t *testing.T) (*fakeJira, http.Handler) {
		f, h, _ := writable(t)
		return f, h
	}
	wiki, _ := json.Marshal(serverWikiBody)
	wikiNew, _ := json.Marshal(serverWikiBody + "\n* somebody's line\n")
	for _, tc := range []struct {
		name        string
		open        func(*testing.T) (*fakeJira, http.Handler)
		body, newer string
	}{
		{"cloud", cloud, richADF, strings.Replace(richADF, "재현 절차", "재현 절차 (갱신)", 1)},
		{"jira server", wikiWorkspace, string(wiki), string(wikiNew)},
	} {
		for _, withBase := range []bool{true, false} {
			name := tc.name + " without base"
			if withBase {
				name = tc.name + " with base"
			}
			t.Run(name, func(t *testing.T) {
				f, h := tc.open(t)
				f.description = tc.body
				fillCache(t, h)
				opened := detailMD(t, h, "NMB-1")
				mine := opened + "\n\nmine"
				req := map[string]any{"description": mine}
				if withBase {
					req["base"] = opened
				}

				f.description = tc.newer
				n := puts(f)
				rec, got := putDescription(t, h, "NMB-1", req)
				if rec.Code != http.StatusConflict || got.Error != "description_changed" || got.Message == "" {
					t.Fatalf("→ %d %s, want 409 description_changed", rec.Code, rec.Body.String())
				}
				if puts(f) != n {
					t.Fatal("the refused save reached the origin")
				}
				// `current` is what the detail now shows: the row was refreshed.
				md := detailMD(t, h, "NMB-1")
				if got.Current == nil || strings.TrimSpace(*got.Current) != md || md == opened {
					t.Fatalf("current %v, detail %q", got.Current, md)
				}
				// Looked at, and saved over: the second attempt goes through.
				rec, _ = putDescription(t, h, "NMB-1", map[string]any{"description": *got.Current + "\n\nmine", "base": *got.Current})
				if rec.Code != http.StatusOK || puts(f) != n+1 {
					t.Fatalf("save on the current body → %d %s", rec.Code, rec.Body.String())
				}
			})
		}
	}
}

// The comparison must not refuse a body nobody touched, however the two reads
// spell it, nor the second save of the same person.
func TestDescriptionUnchangedSavesInARow(t *testing.T) {
	for _, tc := range []struct {
		name string
		open func(*testing.T) (*fakeJira, http.Handler)
		body string
		then string
	}{
		{"cloud", func(t *testing.T) (*fakeJira, http.Handler) {
			f, h, _ := writable(t)
			return f, h
		}, richADF, respelled(t, richADF)},
		{"jira server", wikiWorkspace, `"h2. A\r\n\r\n* 하나\r\n"`, `"h2. A\n\n* 하나"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, h := tc.open(t)
			f.description = tc.body
			fillCache(t, h)
			base := detailMD(t, h, "NMB-1")
			f.description = tc.then
			text := base
			for _, add := range []string{"\n\n* star list", "\n\n둘째  ", "\n\n1) third"} {
				text += add
				rec, got := putDescription(t, h, "NMB-1", map[string]any{"description": text, "base": base})
				if rec.Code != http.StatusOK || got.MD == nil {
					t.Fatalf("save %q → %d %s", add, rec.Code, rec.Body.String())
				}
				if md := detailMD(t, h, "NMB-1"); strings.TrimSpace(md) != strings.TrimSpace(*got.MD) {
					t.Fatalf("description_md %q, the detail has %q", *got.MD, md)
				}
				base = *got.MD
				text = base
			}
		})
	}
}

func TestDescriptionForceAndSame(t *testing.T) {
	f, h, _ := writable(t)
	f.description = `{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"theirs"}]}]}`

	// The text is already there: success, nothing written, the row caught up.
	rec, got := putDescription(t, h, "NMB-1", map[string]any{"description": "theirs", "base": "older"})
	if rec.Code != http.StatusOK || !got.Noop || puts(f) != 0 || detailMD(t, h, "NMB-1") != "theirs" {
		t.Fatalf("same text → %d %s (%d writes)", rec.Code, rec.Body.String(), puts(f))
	}
	// Clearing is a save like any other.
	if rec, got := putDescription(t, h, "NMB-1", map[string]any{"description": nil, "base": "older"}); rec.Code != http.StatusConflict || got.Error != "description_changed" {
		t.Fatalf("clear over a newer body → %d %s", rec.Code, rec.Body.String())
	}
	if rec, _ := putDescription(t, h, "NMB-1", map[string]any{"description": "mine", "base": "older", "force": true}); rec.Code != http.StatusOK || puts(f) != 1 {
		t.Fatalf("force → %d %s", rec.Code, rec.Body.String())
	}
	// Spaces before the first line are part of the text.
	if rec, got := putDescription(t, h, "NMB-1", map[string]any{"description": "    mine", "base": "mine"}); rec.Code != http.StatusOK || got.Noop || puts(f) != 2 {
		t.Fatalf("an indent → %d %s (%d writes)", rec.Code, rec.Body.String(), puts(f))
	}
	// Nothing is written over a text that could not be read.
	f.descriptionStatus = http.StatusBadGateway
	if rec, _ := putDescription(t, h, "NMB-1", map[string]any{"description": "late", "base": "mine"}); rec.Code < 400 || puts(f) != 2 {
		t.Fatalf("unread description → %d %s (%d writes)", rec.Code, rec.Body.String(), puts(f))
	}
}

// The detail falls back to body_text, which also holds body-role custom
// fields, when the description is empty. That text as the base is not
// somebody else's edit.
func TestDescriptionBaseFromBodyRoleFields(t *testing.T) {
	f, h, db := assigneeFixture(t)
	if _, err := db.UpsertIssues(context.Background(), store.Batch{Force: true, Records: []store.IssueRecord{{
		Item: store.Item{
			ID: "jira:1001", SourceID: "jira", Kind: "issue", ExternalID: "1001", Key: "NMB-1", Title: "t",
			BodyText: "steps from a custom field", CreatedAt: "2026-07-01T00:00:00.000Z", UpdatedAt: "2026-08-01T00:00:00.000Z",
		},
		Issue: store.Issue{ProjectKey: "NMB", IssueType: "Bug", IssueTypeID: "10004", StatusID: "3", StatusCategory: "inprogress"},
	}}}); err != nil {
		t.Fatal(err)
	}
	base := detailMD(t, h, "NMB-1")
	if base == "" {
		t.Fatal("fixture: the detail shows no body")
	}
	if rec, _ := putDescription(t, h, "NMB-1", map[string]any{"description": "first body", "base": base}); rec.Code != http.StatusOK || puts(f) != 1 {
		t.Fatalf("→ %d %s", rec.Code, rec.Body.String())
	}
}

func TestDescriptionChangedOnLinear(t *testing.T) {
	isolateHome(t)
	issue := linearIssueFromPage(t)
	lin := startLinearFake(t, issue)
	db, cfg := fixture(t)
	cfg.Site, cfg.Email, cfg.Token = "", "", ""
	cfg.Linear = &config.LinearConfig{APIKey: "linear-test-key-not-a-real-secret"}
	seedLinearIssueFromJSON(t, db, issue) // a row without the body Linear has
	h := New(db, cfg)

	rec, got := putDescription(t, h, "FIX-1", map[string]any{"description": "mine", "base": ""})
	if rec.Code != http.StatusConflict || got.Error != "description_changed" || lin.updates != 0 {
		t.Fatalf("→ %d %s (%d updates)", rec.Code, rec.Body.String(), lin.updates)
	}
	if got.Current == nil || *got.Current != detailMD(t, h, "FIX-1") {
		t.Fatalf("current %v is not what the detail shows", got.Current)
	}
	if rec, _ := putDescription(t, h, "FIX-1", map[string]any{"description": *got.Current + "\nmine", "base": *got.Current}); rec.Code != http.StatusOK || lin.updates != 1 {
		t.Fatalf("save on the current body → %d %s", rec.Code, rec.Body.String())
	}
}

// The same three writes against gadak's own tracker, which answers for real.
func TestLostUpdatesOnBuiltInTracker(t *testing.T) {
	h, cfg, _ := builtInServerDB(t)
	ctx := context.Background()
	c, err := origin.Client(cfg)
	if err != nil {
		t.Fatal(err)
	}
	key, err := c.CreateIssue(ctx, map[string]any{
		"project": map[string]any{"key": origin.DefaultProjectKey}, "summary": "s",
		"issuetype": map[string]any{"name": "Task"}, "labels": []string{"old"},
		"description": json.RawMessage(richADF),
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := send(t, h, http.MethodPut, apiBase+key+"/summary/", `{"summary":"x"}`); rec.Code != http.StatusOK {
		t.Fatalf("fill the cache → %d: %s", rec.Code, rec.Body.String())
	}

	base := detailMD(t, h, key)
	rec, got := putDescription(t, h, key, map[string]any{"description": base + "\n\n둘째", "base": base})
	if rec.Code != http.StatusOK || got.MD == nil || *got.MD != detailMD(t, h, key) {
		t.Fatalf("save → %d %s", rec.Code, rec.Body.String())
	}
	if err := c.UpdateFields(ctx, key, map[string]any{"description": jira.Doc("theirs", nil), "labels": []string{"old", "security"}}); err != nil {
		t.Fatal(err)
	}
	rec, refused := putDescription(t, h, key, map[string]any{"description": "mine", "base": *got.MD})
	if rec.Code != http.StatusConflict || refused.Current == nil || *refused.Current != "theirs" {
		t.Fatalf("save over theirs → %d %s", rec.Code, rec.Body.String())
	}

	rec = send(t, h, http.MethodPut, apiBase+key+"/labels/", `{"add":["ui"],"remove":["old"]}`)
	if labels := answeredLabels(t, rec); !slices.Equal(labels, []string{"security", "ui"}) {
		t.Fatalf("labels %v", labels)
	}
}

func answeredLabels(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("labels → %d: %s", rec.Code, rec.Body.String())
	}
	labels := decode[struct {
		Issue struct {
			Labels []string `json:"labels"`
		} `json:"issue"`
	}](t, rec).Issue.Labels
	slices.Sort(labels)
	return labels
}

func TestLabelsSendOnlyTheChange(t *testing.T) {
	for _, tc := range []struct{ body, sent string }{
		{`{"add":[" ui ","ui"],"remove":["old"]}`, `[{"add":"ui"},{"remove":"old"}]`},
		{`{"add":["ui"]}`, `[{"add":"ui"}]`},
		{`{"remove":["batch"],"add":[]}`, `[{"remove":"batch"}]`},
		// The older form, against a cache row that holds "batch".
		{`{"labels":["batch","ui"]}`, `[{"add":"ui"}]`},
		{`{"labels":["ui"]}`, `[{"add":"ui"},{"remove":"batch"}]`},
	} {
		f, h, _ := writable(t)
		if rec := send(t, h, http.MethodPut, apiBase+"NMB-1/labels/", tc.body); rec.Code != http.StatusOK {
			t.Fatalf("%s → %d: %s", tc.body, rec.Code, rec.Body.String())
		}
		if got := string(f.bodies["PUT /issue/NMB-1"]); got != `{"update":{"labels":`+tc.sent+`}}` {
			t.Errorf("%s sent %s", tc.body, got)
		}
	}
	f, h, _ := writable(t)
	for _, body := range []string{`{}`, `{"add":[],"remove":[" "]}`, `{"add":["a"],"remove":["a "]}`, `{"labels":["a"],"add":["b"]}`} {
		rec := send(t, h, http.MethodPut, apiBase+"NMB-1/labels/", body)
		if rec.Code != http.StatusBadRequest || decode[map[string]string](t, rec)["error"] != "invalid_body" {
			t.Errorf("%s → %d %s", body, rec.Code, rec.Body.String())
		}
	}
	// The set the cache already holds: nothing to send.
	if rec := send(t, h, http.MethodPut, apiBase+"NMB-1/labels/", `{"labels":["batch"]}`); rec.Code != http.StatusOK || puts(f) != 0 {
		t.Errorf("unchanged set → %d, %d writes", rec.Code, puts(f))
	}
}

// Components, fix versions and multi-select fields have the labels' defect:
// the web sends the set it shows. Where editmeta takes add and remove, only
// the change goes out.
func TestMultiValueFieldSendsOnlyTheChange(t *testing.T) {
	f, h, _ := writable(t)
	const edit = `{"field":"fix_versions","value":["v2"],"add":["v2"],"remove":["v1"]}`
	patch := func() string {
		t.Helper()
		if rec := send(t, h, http.MethodPatch, apiBase+"NMB-1/fields/", edit); rec.Code != http.StatusOK {
			t.Fatalf("→ %d: %s", rec.Code, rec.Body.String())
		}
		return string(f.bodies["PUT /issue/NMB-1"])
	}
	f.editMeta = `{"fixVersions":{"schema":{"type":"array","items":"version"},"operations":["set","add","remove"]}}`
	if got := patch(); got != `{"update":{"fixVersions":[{"add":{"id":"v2"}},{"remove":{"id":"v1"}}]}}` {
		t.Fatalf("sent %s", got)
	}
	f.editMeta = `{"fixVersions":{"schema":{"type":"array","items":"version"},"operations":["set"]}}`
	if got := patch(); got != `{"fields":{"fixVersions":[{"id":"v2"}]}}` {
		t.Fatalf("an origin that only sets got %s", got)
	}
}

// The same for a custom multi-select on gadak's own tracker, which refused the
// operations it offers (GDK-2246).
func TestMultiSelectOnBuiltInTrackerKeepsTheirs(t *testing.T) {
	const field = "customfield_10060"
	home := t.TempDir()
	t.Setenv("GADAK_HOME", home)
	seed := filepath.Join(home, filepath.FromSlash(origin.LegacyYAMLRel))
	if err := os.MkdirAll(filepath.Dir(seed), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seed, []byte(`projects: [{key: STD, name: Std}]
issues: [{key: STD-1, project: STD, summary: s, custom: {customfield_10060: [{id: "1"}]}}]
fields:
  - {id: customfield_10060, name: Platforms, custom: true, type: option-array, options: [{id: "1", value: mac}, {id: "2", value: linux}, {id: "3", value: windows}]}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Kind: config.KindStandalone,
		Fields: []config.FieldSpec{{Alias: "platforms", IDs: []string{field}, Kind: "multi_option"}}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = origin.Close() })
	db, err := storetest.Open(filepath.Join(t.TempDir(), "mirror.db"))
	if err != nil {
		t.Fatal(err)
	}
	h := New(db, cfg)
	t.Cleanup(func() { _ = h.Close(); _ = db.Close() })
	c, err := origin.Client(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rec := send(t, h, http.MethodPut, apiBase+"STD-1/summary/", `{"summary":"x"}`); rec.Code != http.StatusOK {
		t.Fatalf("fill the cache → %d: %s", rec.Code, rec.Body.String())
	}
	opts := func(ids ...string) (out []map[string]string) {
		for _, id := range ids {
			out = append(out, map[string]string{"id": id})
		}
		return out
	}
	if err := c.UpdateFields(context.Background(), "STD-1", map[string]any{field: opts("1", "2")}); err != nil {
		t.Fatal(err)
	}
	rec := send(t, h, http.MethodPatch, apiBase+"STD-1/fields/", `{"field":"platforms","value":["1","3"],"add":["3"],"remove":[]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("→ %d: %s", rec.Code, rec.Body.String())
	}
	iss, err := c.Issue(context.Background(), "STD-1", []string{field})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(iss.Extra[field]), `[{"id":"1"},{"id":"2"},{"id":"3"}]`; got != want {
		t.Errorf("the tracker holds %s, want %s", got, want)
	}
}
