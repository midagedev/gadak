// export-static freezes the demo mirror into static JSON + attachment bytes
// for the zero-install hosted demo (GitHub Pages). Reuses the same HTTP
// handlers the live server uses so the snapshot cannot drift from the API.
package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"

	"github.com/midagedev/gadak/internal/attachcache"
	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/secretscan"
	"github.com/midagedev/gadak/internal/server"
	"github.com/midagedev/gadak/internal/store"
)

// copyMirror makes a consistent single-file copy of a live mirror.
//
// `os.ReadFile` cannot do this and used to: the mirror runs in WAL mode, so a
// byte copy of `gadak.db` alone omits everything still in `gadak.db-wal`.
// Measured 2026-08-20 while publishing the backlog: a 4.7 MB WAL held the
// four newest issues and three label writes, so the export dropped them and
// reported success. On a publishing path that is not staleness — a `public`
// label *removed* minutes ago would also be invisible, and the issue would
// keep being published.
//
// VACUUM INTO takes a read transaction, so it sees the WAL and writes one
// consistent file with no side effects on the source (unlike a checkpoint).
func copyMirror(src, dst string) error {
	// busy_timeout: a WAL reader can still meet SQLITE_BUSY during a
	// concurrent checkpoint or WAL-index recovery; on the `gadak backup`
	// cron path a bare BUSY is a silently skipped night (GDK-1277).
	db, err := sql.Open("sqlite", "file:"+src+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer db.Close()
	// VACUUM INTO takes a path literal, not a bound parameter.
	if _, err := db.Exec("VACUUM INTO '" + strings.ReplaceAll(dst, "'", "''") + "'"); err != nil {
		return err
	}
	return nil
}

// serverAPIBase is the path prefix the live server hardcodes into attachment
// content_url fields. Hosted demos rewrite it to the configured --api-base.
const serverAPIBase = "/api/v1/issues/"

// demoFeaturesAllOff is the hosted demo's features map: every optional surface
// off, and only real features named. Building it from config.FeatureNames keeps
// this the single owner (GDK-924) — the export can never carry a key that is not
// a feature (an unknown key is dropped on read anyway), and a feature added
// later ships here off by default without a second edit, because a static
// export has no server to back any optional surface.
func demoFeaturesAllOff() map[string]bool {
	m := make(map[string]bool, len(config.FeatureNames))
	for _, name := range config.FeatureNames {
		m[name] = false
	}
	return m
}

// dropRestricted removes from the working copy what only some people may read at
// the origin: anybody can read the exported site.
func dropRestricted(path string) (issues, comments int64, err error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		return 0, 0, err
	}
	defer db.Close()
	for _, d := range []struct {
		n     *int64
		query string
	}{
		{&issues, `DELETE FROM items WHERE id IN (SELECT item_id FROM issues_raw
			WHERE COALESCE(security_level_id, '') != '' OR COALESCE(security_level, '') != '')`},
		{&comments, `DELETE FROM comments WHERE COALESCE(visibility_type, '') != '' OR jsd_public = 0`},
	} {
		res, err := db.Exec(d.query)
		if err != nil {
			return 0, 0, err
		}
		if *d.n, err = res.RowsAffected(); err != nil {
			return 0, 0, err
		}
	}
	return issues, comments, nil
}

func cmdExportStatic(args []string) error {
	fs := newFlagSet("export-static")
	dbPath := fs.String("db", "examples/demo.db", "snapshot database to freeze")
	attachments := fs.String("attachments", "examples/attachments",
		"directory holding manifest.json + attachment files")
	apiBase := fs.String("api-base", "/gadak/api/v1/issues/",
		"apiBase written into config.json and rewritten into attachment content_url fields")
	authBase := fs.String("auth-base", "/gadak/api/v1/auth/",
		"authBase written into config.json")
	projects := fs.String("projects", "NMB,NMA,NMS",
		"comma-separated project keys baked into the snapshot config")
	scrub := fs.Bool("scrub", false,
		"whitelist-rebuild the snapshot for public backlog publishing: "+
			"issues keep only list fields; descriptions, comments, attachments, "+
			"history, people and custom fields are dropped")
	keepDescription := fs.Bool("keep-description", false,
		"with --scrub, let each published issue keep its own description. "+
			"Comments, attachments and history stay dropped: those carry other "+
			"people's words and actions, a description carries only the "+
			"reporter's. Off by default — the whitelist must stay closed unless "+
			"the caller says otherwise")
	requireLabel := fs.String("require-label", "",
		"publish only issues carrying this label; everything else is dropped "+
			"from bootstrap and gets no detail file. A whitelist, so an issue "+
			"filed after this snapshot is private until it is labelled")
	// Flags must come before the positional outdir (Go flag stops at the first
	// non-flag). build.mjs and the usage line keep that order.
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return usageError("export-static", "usage: gadak export-static [flags] <outdir>\n  --db --attachments --api-base --auth-base")
	}
	outDir := fs.Arg(0)
	if !strings.HasSuffix(*apiBase, "/") {
		*apiBase += "/"
	}
	if !strings.HasSuffix(*authBase, "/") {
		*authBase += "/"
	}

	if _, err := os.Stat(*dbPath); err != nil {
		return fmt.Errorf("demo snapshot %q: %w", *dbPath, err)
	}

	// Work on a throwaway copy so freshening the sync clock never mutates the
	// committed fixture, and so attachment cache files land in a temp tree.
	tmp, err := os.MkdirTemp("", "gadak-export-static-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	workDB := filepath.Join(tmp, "gadak.db")
	if err := copyMirror(*dbPath, workDB); err != nil {
		return fmt.Errorf("copy mirror: %w", err)
	}
	if err := freshenDemoClock(workDB); err != nil {
		return fmt.Errorf("freshen sync clock: %w", err)
	}

	cacheDir := filepath.Join(tmp, "attachments")
	// Site is empty: NewWithCache below builds the same empty-site config, so
	// Key collapses to the legacy id-only form (same as gadak demo).
	stats, err := importAttachmentsInto(*attachments, cacheDir, "", config.Profile(), workDB)
	if err != nil {
		return fmt.Errorf("import attachments: %w", err)
	}
	logAttachmentImport("export-static: attachment import", stats)
	cache, err := attachcache.New(cacheDir, 0, 0)
	if err != nil {
		return err
	}

	// workDB is the throwaway copy made above, never the --db file itself,
	// so the dev-lockout policy does not apply: an explicit MigrateForward migrates
	// the copy freely (a snapshot fixture older than this build is the normal case).
	db, err := store.OpenWith(workDB, store.OpenOptions{ForwardMigration: store.MigrateForward})
	if err != nil {
		return err
	}
	defer db.Close()
	issues, comments, err := dropRestricted(workDB)
	if err != nil {
		return fmt.Errorf("leave out restricted content: %w", err)
	}
	if issues+comments > 0 {
		fmt.Fprintf(os.Stderr, "export-static: left out %d issues with a security level and %d restricted comments\n", issues, comments)
	}

	projectList := strings.Split(*projects, ",")
	for i := range projectList {
		projectList[i] = strings.TrimSpace(projectList[i])
	}

	// Snapshot projects only — no credential, every optional surface off.
	cfg := &config.Config{
		Projects: projectList,
		Features: demoFeaturesAllOff(),
	}
	handler := server.NewWithCache(db, cfg, cache)

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	detailDir := filepath.Join(outDir, "detail")
	attachOut := filepath.Join(outDir, "attachments")
	if err := os.MkdirAll(detailDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(attachOut, 0o755); err != nil {
		return err
	}

	// bootstrap.json
	bootBody, err := getJSON(handler, "GET", serverAPIBase+"bootstrap/")
	if err != nil {
		return fmt.Errorf("bootstrap: %w", err)
	}
	// Label filter before scrub: the detail loop re-reads this same body, so an
	// issue dropped here never gets a detail file either — one decision, two
	// surfaces. Independent of --scrub so the filter can be verified alone.
	if *requireLabel != "" {
		bootBody, err = keepLabelled(bootBody, *requireLabel)
		if err != nil {
			return fmt.Errorf("require-label %s: %w", *requireLabel, err)
		}
	}
	if *scrub {
		bootBody, err = scrubBootstrap(bootBody)
		if err != nil {
			return fmt.Errorf("scrub bootstrap: %w", err)
		}
	}
	if err := os.WriteFile(filepath.Join(outDir, "bootstrap.json"), bootBody, 0o644); err != nil {
		return err
	}

	var boot struct {
		Issues []struct {
			Key string `json:"issue_key"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(bootBody, &boot); err != nil {
		return fmt.Errorf("parse bootstrap: %w", err)
	}
	if len(boot.Issues) == 0 {
		return fmt.Errorf("bootstrap returned 0 issues — is %q a valid mirror?", *dbPath)
	}
	// The published key set. A link's target must itself be published: a link
	// entry carries the target's key and summary, so a link to an unpublished
	// issue is that issue's summary on a public surface (GDK-675).
	publishedKeys := make(map[string]struct{}, len(boot.Issues))
	for _, issue := range boot.Issues {
		publishedKeys[issue.Key] = struct{}{}
	}

	// detail/<KEY>.json + collect attachment ids
	seenAttach := map[string]struct{}{}
	for i, issue := range boot.Issues {
		key := issue.Key
		if key == "" {
			return fmt.Errorf("bootstrap issue %d missing issue_key", i)
		}
		body, err := getJSON(handler, "GET", serverAPIBase+key+"/detail/")
		if err != nil {
			return fmt.Errorf("detail %s: %w", key, err)
		}
		if *scrub {
			body, err = scrubDetail(body, *keepDescription, publishedKeys)
			if err != nil {
				return fmt.Errorf("scrub detail %s: %w", key, err)
			}
		}
		// Rewrite absolute content_url paths so the hosted client (apiBase under
		// the Pages subpath) and the service worker agree.
		if *apiBase != serverAPIBase {
			body = bytes.ReplaceAll(body, []byte(serverAPIBase), []byte(*apiBase))
		}
		if err := os.WriteFile(filepath.Join(detailDir, key+".json"), body, 0o644); err != nil {
			return err
		}
		var det struct {
			Attachments []struct {
				ID string `json:"id"`
			} `json:"attachments"`
		}
		if err := json.Unmarshal(body, &det); err != nil {
			return fmt.Errorf("parse detail %s: %w", key, err)
		}
		for _, a := range det.Attachments {
			if a.ID != "" {
				seenAttach[a.ID] = struct{}{}
			}
		}
	}

	// attachments/<id> — bytes only; SW serves image/png (demo fixture is PNG).
	// Prefer the manifest files when present so we do not require the cache path.
	if err := copyAttachmentsFromManifest(*attachments, attachOut, seenAttach); err != nil {
		return err
	}
	// Fall back to the live cache for any id the manifest did not cover.
	for id := range seenAttach {
		dest := filepath.Join(attachOut, id)
		if _, err := os.Stat(dest); err == nil {
			continue
		}
		body, err := getBytes(handler, "GET", serverAPIBase+"NMB-1/attachments/"+id+"/content/")
		// The key in the URL is ignored by the handler (id is the lookup).
		if err != nil {
			// Try via any issue key pattern — handler only uses {id}.
			return fmt.Errorf("attachment %s: %w", id, err)
		}
		if err := os.WriteFile(dest, body, 0o644); err != nil {
			return err
		}
	}

	// config.json — features all off, api under the Pages base path.
	cfgDoc := map[string]any{
		"apiBase":             *apiBase,
		"authBase":            *authBase,
		"jiraBaseUrl":         "",
		"qaDashboardUrl":      "",
		"projects":            projectList,
		"groupLabels":         map[string]string{},
		"groupColors":         map[string]string{},
		"productByGroup":      map[string]any{},
		"staleThresholdHours": 72,
		"features":            demoFeaturesAllOff(),
		// Hosted-demo marker for operators; the client ignores unknown keys.
		"hostedDemo": true,
	}
	if *scrub {
		// A named profile gives the backlog page its own IndexedDB cache scope
		// (composeCacheScope) so it never mixes rows with the demo on the same
		// origin.
		cfgDoc["profile"] = "backlog"
	}
	cfgBytes, err := json.MarshalIndent(cfgDoc, "", "  ")
	if err != nil {
		return err
	}
	cfgBytes = append(cfgBytes, '\n')
	if err := os.WriteFile(filepath.Join(outDir, "config.json"), cfgBytes, 0o644); err != nil {
		return err
	}

	fmt.Printf("export-static: %d issues, %d attachments → %s\n",
		len(boot.Issues), len(seenAttach), outDir)
	return nil
}

/* ── backlog scrub (GDK-389) ──
 * Whitelist-REBUILD, never blacklist-strip: a field added to the live
 * handlers later must stay private by default. Only the keys listed here
 * survive into a published snapshot.
 */

// issueWhitelist is every issue-list key a public backlog snapshot may carry.
// People (assignee/reporter/emails), custom fields and clone provenance are
// deliberately absent.
var issueWhitelist = []string{
	"issue_key", "key", "summary", "project_key",
	"issue_type", "issue_type_id",
	"status", "status_id", "status_category",
	"priority", "priority_id", "priority_rank",
	"epic_key", "parent_key",
	"labels", "components", "fix_versions",
	"duedate", "resolution",
	"created_at", "updated_at", "status_changed_at", "resolved_at",
	"comment_count", "source",
}

// keepLabelled drops every bootstrap issue that does not carry label. The
// direction matters: this is a whitelist, so the failure mode of forgetting to
// classify an issue is "missing from the public snapshot", never "published by
// accident" (GDK-389 review — a denylist publishes whatever nobody remembered
// to mark).
func keepLabelled(body []byte, label string) ([]byte, error) {
	var boot map[string]json.RawMessage
	if err := json.Unmarshal(body, &boot); err != nil {
		return nil, err
	}
	var issues []map[string]json.RawMessage
	if err := json.Unmarshal(boot["issues"], &issues); err != nil {
		return nil, err
	}
	kept := make([]map[string]json.RawMessage, 0, len(issues))
	for _, is := range issues {
		var labels []string
		if raw, ok := is["labels"]; ok {
			if err := json.Unmarshal(raw, &labels); err != nil {
				return nil, fmt.Errorf("labels: %w", err)
			}
		}
		for _, l := range labels {
			if l == label {
				kept = append(kept, is)
				break
			}
		}
	}
	if len(kept) == 0 {
		return nil, fmt.Errorf("no issue carries %q — refusing to publish an empty backlog", label)
	}
	keptRaw, err := json.Marshal(kept)
	if err != nil {
		return nil, err
	}
	boot["issues"] = keptRaw
	return json.Marshal(boot)
}

func scrubBootstrap(body []byte) ([]byte, error) {
	var boot map[string]json.RawMessage
	if err := json.Unmarshal(body, &boot); err != nil {
		return nil, err
	}
	var issues []map[string]json.RawMessage
	if err := json.Unmarshal(boot["issues"], &issues); err != nil {
		return nil, err
	}
	outIssues := make([]map[string]json.RawMessage, 0, len(issues))
	for _, is := range issues {
		kept := map[string]json.RawMessage{}
		for _, k := range issueWhitelist {
			if v, ok := is[k]; ok {
				kept[k] = v
			}
		}
		if _, ok := kept["key"]; !ok {
			if v, ok := kept["issue_key"]; ok {
				kept["key"] = v
			}
		}
		outIssues = append(outIssues, kept)
	}
	issuesRaw, err := json.Marshal(outIssues)
	if err != nil {
		return nil, err
	}
	out := map[string]json.RawMessage{
		"server_time":     boot["server_time"],
		"sync_version":    boot["sync_version"],
		"members":         json.RawMessage("[]"),
		"members_version": boot["members_version"],
		"issues":          issuesRaw,
		"sync_health":     boot["sync_health"],
		"field_specs":     json.RawMessage("[]"),
		"field_usage":     json.RawMessage("{}"),
	}
	return json.Marshal(out)
}

// scrubDetail keeps the key and the linked-issue graph between published
// issues, and forces every content surface — description, comments,
// attachments, history, bodies, enrichments — to its empty shape.
//
// keepDescription re-admits one of them. The axes are not equivalent: comments
// and history carry other people's words and actions, attachments carry
// arbitrary files, but a description is written by the issue's own reporter. A
// public backlog whose issues are titles with no body is a list of headlines —
// the file:line, the failure scenario and the fix all live in the description,
// so dropping it published the index and withheld the content (reported
// 2026-08-20, GDK-430). The flag is opt-in so the rebuild stays a whitelist:
// a caller that says nothing still gets the closed shape. The re-admitted
// description passes the credential scan (GDK-1260) — a code block is an
// allowed node type, so a pasted token would otherwise publish verbatim.
func scrubDetail(body []byte, keepDescription bool, publishedKeys map[string]struct{}) ([]byte, error) {
	var det map[string]json.RawMessage
	if err := json.Unmarshal(body, &det); err != nil {
		return nil, err
	}
	linked, err := scrubLinkedIssues(det["linked_issues"], publishedKeys)
	if err != nil {
		return nil, fmt.Errorf("linked_issues: %w", err)
	}
	description := json.RawMessage("null")
	if keepDescription {
		if adf := det["description_adf"]; len(adf) > 0 {
			// The one re-admitted surface gets the credential scan the shell
			// pipeline runs on the written files (GDK-1260): a code block is
			// an allowed node since GDK-1008, and a token pasted into one
			// rides the whitelist rebuild verbatim. internal/secretscan is
			// the Go owner of the same regex family the shell greps with, so
			// the two cannot disagree about what a token looks like — but
			// refusing here names the issue before a file exists. The error
			// names the pattern, never the value; the key arrives from the
			// caller's "scrub detail %s" wrap.
			if name := secretscan.Match(string(adf)); name != "" {
				return nil, fmt.Errorf("description carries a credential-shaped string (pattern %s) — remove it before publishing", name)
			}
			description = adf
		}
	}
	keyRaw := det["key"]
	if len(keyRaw) == 0 {
		keyRaw = det["issue_key"]
	}
	out := map[string]json.RawMessage{
		"issue_key":           det["issue_key"],
		"key":                 keyRaw,
		"description_adf":     description,
		"attachments":         json.RawMessage("[]"),
		"comments":            json.RawMessage("[]"),
		"history":             json.RawMessage("[]"),
		"linked_issues":       linked,
		"development_opinion": json.RawMessage("null"),
		"qa_context":          json.RawMessage("null"),
		"deploy":              json.RawMessage("null"),
		"linked_prs":          json.RawMessage("[]"),
		"bodies":              json.RawMessage("{}"),
	}
	return json.Marshal(out)
}

// linkWhitelist is every key a published link entry may carry — same
// whitelist-rebuild direction as issueWhitelist, so a field added to the live
// handler's link shape stays private until it is listed here.
var linkWhitelist = []string{"key", "type", "direction", "summary", "status_category"}

// scrubLinkedIssues rebuilds the linked-issue list for publishing. Before
// GDK-675 the list passed through verbatim, and a link entry carries its
// target's key and summary — so one link from a published issue to an
// unpublished one put that issue's summary on the public surface. A link
// survives only when its target is itself published, and only with the
// whitelisted fields.
func scrubLinkedIssues(raw json.RawMessage, publishedKeys map[string]struct{}) (json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return json.RawMessage("[]"), nil
	}
	var links []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &links); err != nil {
		return nil, err
	}
	kept := make([]map[string]json.RawMessage, 0, len(links))
	for _, l := range links {
		var key string
		if err := json.Unmarshal(l["key"], &key); err != nil || key == "" {
			continue
		}
		if _, ok := publishedKeys[key]; !ok {
			continue
		}
		entry := map[string]json.RawMessage{}
		for _, k := range linkWhitelist {
			if v, ok := l[k]; ok {
				entry[k] = v
			}
		}
		kept = append(kept, entry)
	}
	out, err := json.Marshal(kept)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// copyAttachmentsFromManifest writes attachments/<id> from the fixture dir for
// every id listed in both the manifest and seen. Missing files are skipped so
// the cache fallback can fill them.
func copyAttachmentsFromManifest(dir, outDir string, seen map[string]struct{}) error {
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var manifest struct {
		Attachments []struct {
			ID   string `json:"id"`
			File string `json:"file"`
		} `json:"attachments"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return err
	}
	for _, a := range manifest.Attachments {
		if _, ok := seen[a.ID]; !ok {
			continue
		}
		src := filepath.Join(dir, a.File)
		data, err := os.ReadFile(src)
		if err != nil {
			return fmt.Errorf("read %s: %w", src, err)
		}
		if err := os.WriteFile(filepath.Join(outDir, a.ID), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func getJSON(h http.Handler, method, path string) ([]byte, error) {
	body, code, err := doReq(h, method, path)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("%s %s → %d: %s", method, path, code, truncate(body, 200))
	}
	return body, nil
}

func getBytes(h http.Handler, method, path string) ([]byte, error) {
	return getJSON(h, method, path)
}

func doReq(h http.Handler, method, path string) ([]byte, int, error) {
	req := httptest.NewRequest(method, path, nil)
	// httptest defaults Host to example.com, which the server's browser guard
	// rejects; these are in-process requests, so present as loopback.
	req.Host = "127.0.0.1"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	res := rec.Result()
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, 0, err
	}
	return body, res.StatusCode, nil
}

func truncate(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[:n]) + "…"
}
