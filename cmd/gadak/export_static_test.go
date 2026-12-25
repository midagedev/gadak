package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/store"
)

// seedScrubMirror writes a one-issue mirror with every field the scrub walks:
// identity (assignee/reporter emails would seed members if the scrub regressed
// to passing them through), labels/components/fix versions for the bootstrap
// whitelist, and comments/attachments/changelog for the detail scrub. One row
// carries the same code path 534 demo rows did — the assertions read a field
// set, not a volume — so the default `go test ./...` no longer exports the
// whole committed fixture (GDK-724).
func seedScrubMirror(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "scrub.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.UpsertSource(context.Background(), store.Source{
		ID: "jira", Kind: "jira", BaseURL: "https://example.invalid",
	}); err != nil {
		t.Fatalf("source: %v", err)
	}
	emptyADF := json.RawMessage(`{"type":"doc","version":1,"content":[]}`)
	at := "2026-08-01T00:00:00.000Z"
	rec := store.IssueRecord{
		Item: store.Item{
			ID: "jira:10901", SourceID: "jira", Kind: "issue", ExternalID: "10901",
			Key: "NMB-901", Title: "scrub fixture with a private body",
			BodyText:  "a body that must not publish",
			URL:       "https://example.invalid/browse/NMB-901",
			CreatedAt: at, UpdatedAt: at,
		},
		Issue: store.Issue{
			ProjectKey: "NMB", IssueType: "Bug", IssueTypeID: "10004",
			Status: "To Do", StatusID: "1", StatusCategory: "new", Priority: "High",
			Assignee: "Dana", AssigneeEmail: "dana@example.com",
			Reporter: "Eve", ReporterEmail: "eve@example.com",
			Labels: []string{"public"}, Components: []string{"api"},
			FixVersions: []string{"0.9.0"}, DescriptionADF: emptyADF,
		},
		Comments: []store.Comment{{
			ID: "jira:c-10901", ExternalID: "c-10901",
			Author: "Dana", BodyADF: emptyADF, BodyText: "comment body", CreatedAt: at,
		}},
		Attachments: []store.Attachment{{
			ID: "jira:10901-a1", ExternalID: "10901-a1",
			Filename: "plan.pdf", MimeType: "application/pdf", Size: 1024, CreatedAt: at,
		}},
		Changelog: []store.ChangeEntry{{
			ID: "jira:h-10901", At: at, Field: "status", FromValue: "Backlog", ToValue: "To Do",
		}},
	}
	if _, err := db.UpsertIssues(context.Background(), store.Batch{
		Categories: map[string]string{"1": "new"},
		Priorities: []string{"Highest", "High", "Medium", "Low", "Lowest"},
		Records:    []store.IssueRecord{rec}, Force: true,
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	return path
}

// GDK-389: the public-backlog scrub is whitelist-rebuild — anything the live
// handlers add later must NOT leak into a published snapshot by default.
func TestExportStaticScrubProducesWhitelistOnly(t *testing.T) {
	out := t.TempDir()
	err := cmdExportStatic([]string{
		"--db", seedScrubMirror(t),
		// No attachments dir: importAttachmentsInto treats a missing
		// manifest as "no images" — exactly what a temp mirror wants.
		"--attachments", filepath.Join(t.TempDir(), "none"),
		"--scrub",
		"--projects", "NMB,NMA,NMS",
		out,
	})
	if err != nil {
		t.Fatal(err)
	}

	boot, err := os.ReadFile(filepath.Join(out, "bootstrap.json"))
	if err != nil {
		t.Fatal(err)
	}
	var b struct {
		Members []any                        `json:"members"`
		Issues  []map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(boot, &b); err != nil {
		t.Fatal(err)
	}
	if len(b.Members) != 0 {
		t.Fatalf("scrubbed bootstrap carries %d members", len(b.Members))
	}
	if len(b.Issues) == 0 {
		t.Fatal("scrubbed bootstrap has no issues")
	}
	allowed := map[string]bool{}
	for _, k := range issueWhitelist {
		allowed[k] = true
	}
	for _, is := range b.Issues {
		for k := range is {
			if !allowed[k] {
				t.Fatalf("non-whitelisted issue field %q survived the scrub", k)
			}
		}
		if _, ok := is["assignee"]; ok {
			t.Fatal("assignee leaked")
		}
		var issueKey, keyAlias string
		_ = json.Unmarshal(is["issue_key"], &issueKey)
		_ = json.Unmarshal(is["key"], &keyAlias)
		if issueKey == "" || keyAlias != issueKey {
			t.Errorf("scrubbed bootstrap key alias diverged: issue_key=%q key=%q", issueKey, keyAlias)
		}
	}

	// Every detail file must be content-empty.
	entries, err := os.ReadDir(filepath.Join(out, "detail"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("no detail files")
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(out, "detail", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var d struct {
			DescriptionADF json.RawMessage `json:"description_adf"`
			Attachments    []any           `json:"attachments"`
			Comments       []any           `json:"comments"`
			History        []any           `json:"history"`
		}
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		if string(d.DescriptionADF) != "null" ||
			len(d.Attachments) != 0 || len(d.Comments) != 0 || len(d.History) != 0 {
			t.Fatalf("%s: content survived the scrub", e.Name())
		}
	}

	var cfg map[string]any
	raw, err := os.ReadFile(filepath.Join(out, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["profile"] != "backlog" {
		t.Fatalf("scrubbed config profile = %v, want backlog (cache-scope partition)", cfg["profile"])
	}
}

// Everybody can read an exported site, so what only some people may read at the
// origin stays out, also without --scrub.
func TestExportStaticLeavesOutRestricted(t *testing.T) {
	src := filepath.Join(t.TempDir(), "gadak.db")
	if err := copyMirror(filepath.Join("..", "..", "examples", "demo.db"), src); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", src)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		DELETE FROM attachments;
		UPDATE issues_raw SET security_level_id = '10100', security_level = 'Staff' WHERE key = 'NMA-1';
		UPDATE comments SET body_text = 'open words', body_adf = NULL WHERE item_id = (SELECT item_id FROM issues_raw WHERE key = 'NMB-140');
		INSERT INTO comments (id, item_id, external_id, author, body_text, created_at, visibility_type, visibility_value)
			SELECT 'c-role', item_id, 'c-role', 'Dana', 'secret words', '2026-01-01T00:00:00.000Z', 'role', 'Administrators' FROM issues_raw WHERE key = 'NMB-140';
		INSERT INTO comments (id, item_id, external_id, author, body_text, created_at, jsd_public)
			SELECT 'c-jsm', item_id, 'c-jsm', 'Dana', 'secret words', '2026-01-01T00:00:00.000Z', 0 FROM issues_raw WHERE key = 'NMB-140';`)
	_ = db.Close()
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := cmdExportStatic([]string{"--db", src, "--attachments", filepath.Join(t.TempDir(), "none"), out}); err != nil {
		t.Fatal(err)
	}
	boot, err := os.ReadFile(filepath.Join(out, "bootstrap.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(boot), `"issue_key":"NMA-1"`) || !strings.Contains(string(boot), `"issue_key":"NMB-140"`) {
		t.Error("the restricted issue is in bootstrap.json, or an open one is not")
	}
	if _, err := os.Stat(filepath.Join(out, "detail", "NMA-1.json")); !os.IsNotExist(err) {
		t.Errorf("detail of the restricted issue: %v, want no file", err)
	}
	detail, err := os.ReadFile(filepath.Join(out, "detail", "NMB-140.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(detail), "secret words") || !strings.Contains(string(detail), "open words") {
		t.Errorf("comments in the export: %.400s, want the open ones only", detail)
	}
}

// GDK-430. The scrub bundled every content surface into one axis, and they are
// not one axis: comments and history carry other people's words, a description
// carries the reporter's. Publishing titles with no bodies made the backlog an
// index of headlines. The flag opens exactly one door and no other.
func TestKeepDescriptionOpensOnlyTheDescription(t *testing.T) {
	detail := []byte(`{
		"issue_key": "GDK-1",
		"description_adf": {"type":"doc","version":1,"content":[{"type":"paragraph"}]},
		"attachments": [{"id":"1"}],
		"comments": [{"id":"2","author":"someone else"}],
		"history": [{"id":"3","author":"someone else"}],
		"linked_issues": [{"key":"GDK-2"}],
		"bodies": {"GDK-2":"text"}
	}`)

	published := map[string]struct{}{"GDK-1": {}, "GDK-2": {}}
	closed, err := scrubDetail(detail, false, published)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		DescriptionADF json.RawMessage `json:"description_adf"`
		Attachments    []any           `json:"attachments"`
		Comments       []any           `json:"comments"`
		History        []any           `json:"history"`
		Linked         []any           `json:"linked_issues"`
		Bodies         map[string]any  `json:"bodies"`
	}
	if err := json.Unmarshal(closed, &got); err != nil {
		t.Fatal(err)
	}
	if string(got.DescriptionADF) != "null" {
		t.Errorf("default scrub kept a description (%s) — the whitelist must stay closed unless asked", got.DescriptionADF)
	}

	open, err := scrubDetail(detail, true, published)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(open, &got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(got.DescriptionADF, []byte(`"paragraph"`)) {
		t.Errorf("--keep-description dropped the description anyway: %s", got.DescriptionADF)
	}
	// The point of the test: nothing else moved.
	if len(got.Attachments) != 0 || len(got.Comments) != 0 || len(got.History) != 0 || len(got.Bodies) != 0 {
		t.Errorf("--keep-description also re-admitted other people's content: attachments=%d comments=%d history=%d bodies=%d",
			len(got.Attachments), len(got.Comments), len(got.History), len(got.Bodies))
	}
	if len(got.Linked) != 1 {
		t.Errorf("linked_issues = %d, want the public structure kept", len(got.Linked))
	}

	var closedMap map[string]json.RawMessage
	if err := json.Unmarshal(closed, &closedMap); err != nil {
		t.Fatal(err)
	}
	if string(closedMap["issue_key"]) != `"GDK-1"` || string(closedMap["key"]) != string(closedMap["issue_key"]) {
		t.Errorf("scrubDetail key alias diverged: issue_key=%s key=%s", closedMap["issue_key"], closedMap["key"])
	}
}

// GDK-1260. A code block became an allowed node type (GDK-1008), so a
// credential pasted into one rides the whitelist rebuild verbatim onto the
// public surface. The shell pipeline (scripts/scan-internal.sh) catches it
// only after files are written; the export itself refuses at the source, on
// the same regex family (internal/secretscan) the shell greps with. The
// refusal names the pattern — echoing the value into a test failure or an
// error would put the token in one more place than it already is.
func TestKeepDescriptionRefusesCredentialShapedCode(t *testing.T) {
	// Fixture token assembled at runtime, never a literal in this file: the
	// repo's own scanner greps tracked files, and this file is tracked.
	token := "ATATT" + strings.Repeat("A", 20)

	benign := `{
		"issue_key": "NMB-1",
		"description_adf": {"type":"doc","version":1,"content":[
			{"type":"paragraph","content":[{"type":"text","text":"run the tool"}]},
			{"type":"codeBlock","content":[{"type":"text","text":"gadak sync --projects NMB"}]}
		]}
	}`
	out, err := scrubDetail([]byte(benign), true, map[string]struct{}{"NMB-1": {}})
	if err != nil {
		t.Fatalf("benign code block refused: %v", err)
	}
	if !bytes.Contains(out, []byte("gadak sync")) {
		t.Errorf("benign code block was dropped: %s", out)
	}

	leaking := fmt.Sprintf(`{
		"issue_key": "NMB-1",
		"description_adf": {"type":"doc","version":1,"content":[
			{"type":"paragraph","content":[{"type":"text","text":"the token is below"}]},
			{"type":"codeBlock","content":[{"type":"text","text":"export TOKEN=%s"}]}
		]}
	}`, token)
	if out, err = scrubDetail([]byte(leaking), true, map[string]struct{}{"NMB-1": {}}); err == nil {
		t.Fatalf("credential-shaped code block published: %s", out)
	}
	if !strings.Contains(err.Error(), "atlassian_api_token") {
		t.Errorf("refusal does not name the pattern: %v", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Errorf("refusal echoes the token value back: %v", err)
	}
	// The scan guards only the opened door: without --keep-description the
	// description is dropped before any byte of it is re-admitted, and a
	// closed export must keep succeeding on the same body.
	if _, err = scrubDetail([]byte(leaking), false, map[string]struct{}{"NMB-1": {}}); err != nil {
		t.Errorf("closed-shape export refused a body it drops anyway: %v", err)
	}
}

// GDK-675: a link entry carries its target's key and summary, so a link from a
// published issue to an unpublished one is that issue's summary on the public
// surface. The list is rebuilt: only links to published targets survive, and
// only with the whitelisted fields.
func TestScrubDropsLinksToUnpublishedIssues(t *testing.T) {
	detail := []byte(`{
		"issue_key": "GDK-1",
		"linked_issues": [
			{"key":"GDK-2","type":"Relates","direction":"outward","summary":"published sibling","status_category":"new"},
			{"key":"GDK-9","type":"Relates","direction":"outward","summary":"private research plan","status_category":"new"},
			{"key":"GDK-2","type":"Blocks","direction":"inward","summary":"published sibling","status_category":"new","source_host":"leak.example"}
		]
	}`)
	out, err := scrubDetail(detail, false, map[string]struct{}{"GDK-1": {}, "GDK-2": {}})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Linked []map[string]json.RawMessage `json:"linked_issues"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Linked) != 2 {
		t.Fatalf("linked_issues = %d entries, want 2 (both GDK-2 links, GDK-9 dropped)", len(got.Linked))
	}
	if bytes.Contains(out, []byte("GDK-9")) || bytes.Contains(out, []byte("private research plan")) {
		t.Fatalf("unpublished link target survived the scrub: %s", out)
	}
	if bytes.Contains(out, []byte("source_host")) || bytes.Contains(out, []byte("leak.example")) {
		t.Fatalf("non-whitelisted link field survived the scrub: %s", out)
	}
	allowed := map[string]bool{}
	for _, k := range linkWhitelist {
		allowed[k] = true
	}
	for _, l := range got.Linked {
		for k := range l {
			if !allowed[k] {
				t.Errorf("link field %q is not in linkWhitelist", k)
			}
		}
	}
}

// GDK-389 review: the label filter is a whitelist, so the interesting cases
// are the ones a denylist gets wrong — an issue with no labels at all, and an
// issue whose label merely contains the required one as a substring.
func TestKeepLabelledPublishesOnlyTheMarked(t *testing.T) {
	boot := []byte(`{"members":[],"issues":[
		{"issue_key":"GDK-1","labels":["public","bug"]},
		{"issue_key":"GDK-2","labels":["launch"]},
		{"issue_key":"GDK-3"},
		{"issue_key":"GDK-4","labels":[]},
		{"issue_key":"GDK-5","labels":["publication"]},
		{"issue_key":"GDK-6","labels":["docs","public"]}
	]}`)
	out, err := keepLabelled(boot, "public")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Members []any `json:"members"`
		Issues  []struct {
			Key string `json:"issue_key"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, i := range got.Issues {
		keys = append(keys, i.Key)
	}
	want := []string{"GDK-1", "GDK-6"}
	if len(keys) != len(want) {
		t.Fatalf("kept %v, want %v", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("kept %v, want %v", keys, want)
		}
	}
	if got.Members == nil {
		t.Fatal("keepLabelled dropped a sibling bootstrap field; it must only filter issues")
	}
}

// An empty result is a filter that did not match anything — publishing it
// would replace the backlog with nothing, silently.
func TestKeepLabelledRefusesAnEmptyResult(t *testing.T) {
	boot := []byte(`{"issues":[{"issue_key":"GDK-1","labels":["launch"]}]}`)
	if _, err := keepLabelled(boot, "public"); err == nil {
		t.Fatal("expected a refusal when no issue carries the label")
	}
}

// GDK-429: the mirror runs in WAL mode, so a byte copy of the main file alone
// silently omits committed writes. FAIL-first: with the old
// os.ReadFile/os.WriteFile pair this test sees 1 row instead of 2, and the
// export reports success either way — which on the publishing path means a
// `public` label removed minutes ago stays published.
func TestCopyMirrorSeesUncheckpointedWAL(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "mirror.db")

	db, err := sql.Open("sqlite", "file:"+src+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`create table t (k text primary key)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`insert into t values ('early')`); err != nil {
		t.Fatal(err)
	}
	// Force the early row down into the main file, then write one that stays
	// in the WAL — the two halves the old copy could not tell apart.
	if _, err := db.Exec(`pragma wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`insert into t values ('in-wal')`); err != nil {
		t.Fatal(err)
	}
	var mode string
	if err := db.QueryRow(`pragma journal_mode`).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Skipf("journal_mode = %q, not wal — nothing to prove here", mode)
	}

	dst := filepath.Join(dir, "copy.db")
	if err := copyMirror(src, dst); err != nil {
		t.Fatalf("copyMirror: %v", err)
	}
	_ = db.Close()

	got, err := sql.Open("sqlite", "file:"+dst+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	var n int
	if err := got.QueryRow(`select count(*) from t`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("copy holds %d rows, want 2 — the WAL was dropped", n)
	}
}

// GDK-924: the hosted-demo features map is built from config.FeatureNames, so
// it can only ever name real features — every one off, since a static export
// has no server to back an optional surface. This closes the gap that let
// "push" and "presence" (GDK-822/GDK-714) sit in the frozen JSON unnoticed:
// nothing tested what keys the export planted.
func TestDemoFeaturesAreOnlyRealFeaturesAllOff(t *testing.T) {
	got := demoFeaturesAllOff()
	if len(got) != len(config.FeatureNames) {
		t.Fatalf("features has %d keys, config.FeatureNames has %d: %v", len(got), len(config.FeatureNames), got)
	}
	for _, name := range config.FeatureNames {
		on, ok := got[name]
		if !ok {
			t.Errorf("features missing %q", name)
		}
		if on {
			t.Errorf("feature %q is on in a static export; every optional surface must be off", name)
		}
	}
	for _, dead := range []string{"push", "presence"} {
		if _, ok := got[dead]; ok {
			t.Errorf("dead feature %q is back in the hosted-demo export", dead)
		}
	}
}
