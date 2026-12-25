package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/cloudtest"
	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/linear"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/store"
	gadakSync "github.com/midagedev/gadak/internal/sync"
)

// onboardJira is the slice of Jira the onboarding endpoints touch: /myself for
// step 1, /project/search for step 2, and the search/metadata calls a full sync
// makes for step 3. The first search can be held open, which is how the
// single-flight test keeps a run in progress deterministically.
type onboardJira struct {
	*httptest.Server
	authStatus int // non-zero: /myself answers with it
	// syncStatus, when non-zero, is what the sync trio (/status, /priority,
	// /search/jql) answers with — how a token that verified at connect time is
	// made dead (401) or the site flaky (5xx) before a sync runs.
	syncStatus int
	hold       chan struct{} // non-nil: first /search/jql waits on it
	held       chan struct{} // closed once that search is waiting
	projects   string        // /project/search body
}

// failSync answers the request with f.syncStatus when one is armed. A 5xx gets
// Retry-After: 1 so the transport's five attempts cost ~4s of fixed waits
// instead of 1+2+4+8s of exponential backoff — the error class is unchanged,
// only the wait between retries is pinned.
func (f *onboardJira) failSync(w http.ResponseWriter) bool {
	if f.syncStatus == 0 {
		return false
	}
	if f.syncStatus >= 500 {
		w.Header().Set("Retry-After", "1")
	}
	w.WriteHeader(f.syncStatus)
	return true
}

func newOnboardJira(t *testing.T) *onboardJira {
	t.Helper()
	f := &onboardJira{projects: `{"values":[
		{"key":"NMB","name":"Numbers","projectTypeKey":"software"},
		{"key":"OPS","name":"Operations","projectTypeKey":"service_desk"}
	],"isLast":true,"total":2}`}
	searches := 0
	f.Server = httptest.NewServer(cloudtest.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/rest/api/3")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case path == "/myself":
			if f.authStatus != 0 {
				w.WriteHeader(f.authStatus)
				return
			}
			_, _ = w.Write([]byte(`{"accountId":"acc-hc","displayName":"김현철","emailAddress":"hc@example.com"}`))
		case strings.HasPrefix(path, "/project/search"):
			_, _ = w.Write([]byte(f.projects))
		case path == "/status":
			if f.failSync(w) {
				return
			}
			_, _ = w.Write([]byte(`[{"id":"3","name":"진행 중","statusCategory":{"key":"indeterminate"}}]`))
		case path == "/priority":
			if f.failSync(w) {
				return
			}
			_, _ = w.Write([]byte(`[{"id":"2","name":"High"}]`))
		case path == "/search/jql":
			if f.failSync(w) {
				return
			}
			searches++
			if searches == 1 && f.hold != nil {
				close(f.held)
				<-f.hold
			}
			_, _ = w.Write([]byte(`{"issues":[{"id":"1001","key":"NMB-1","fields":{
				"summary":"batch worker drops the last page",
				"status":{"id":"3","name":"진행 중","statusCategory":{"key":"indeterminate"}},
				"project":{"key":"NMB"},"issuetype":{"id":"10004","name":"Bug"},
				"created":"2026-07-01T00:00:00.000+0900","updated":"2026-08-04T12:00:00.000+0900"
			}}],"isLast":true}`))
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})))
	t.Cleanup(f.Close)
	return f
}

// onboarding hands back a server whose configuration is saveable (GADAK_HOME in a
// temp dir). Each New() gets a fresh per-instance sync job/activity slot.
func onboarding(t *testing.T) (*onboardJira, http.Handler, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("GADAK_HOME", home)
	f := newOnboardJira(t)
	db, cfg := fixture(t)
	cfg.Site, cfg.Email, cfg.Token = "", "", ""
	cfg.Projects = nil

	return f, New(db, cfg), home
}

func savedConfig(t *testing.T, home string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(home, "config.json"))
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	return out
}

func TestConnectVerifiesStoresSiteAndHidesTheToken(t *testing.T) {
	f, h, home := onboarding(t)

	// A trailing slash is what a pasted browser URL carries.
	rec := send(t, h, http.MethodPut, apiBase+"onboarding/connect/",
		`{"site":"`+f.URL+`/","jira_email":"hc@example.com","api_token":"tok-secret"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); strings.Contains(body, "tok-secret") {
		t.Fatalf("token leaked into the response: %s", body)
	}
	var doc credentialDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !doc.Configured || doc.DisplayName != "김현철" || doc.JiraEmail != "hc@example.com" {
		t.Fatalf("credential doc %+v", doc)
	}

	saved := savedConfig(t, home)
	if got, want := saved["site"], f.URL; got != want {
		t.Fatalf("stored site %v, want %v", got, want)
	}
	if saved["token"] != "tok-secret" {
		t.Fatalf("token not stored in the config file")
	}
	if saved["tokenExpirySource"] != "assumed" {
		t.Fatalf("skipped date should assume: %v", saved["tokenExpirySource"])
	}
	if saved["tokenExpiresAt"] == nil || saved["tokenExpiresAt"] == "" {
		t.Fatal("assumed tokenExpiresAt missing")
	}
}

func TestConnectStoresUserExpiry(t *testing.T) {
	f, h, home := onboarding(t)
	rec := send(t, h, http.MethodPut, apiBase+"onboarding/connect/",
		`{"site":"`+f.URL+`","jira_email":"hc@example.com","api_token":"tok-secret","token_expires_at":"2027-03-01"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	saved := savedConfig(t, home)
	if saved["tokenExpirySource"] != "user" {
		t.Fatalf("source %v, want user", saved["tokenExpirySource"])
	}
	if saved["tokenExpiresAt"] != "2027-03-01T00:00:00.000Z" {
		t.Fatalf("expires %v", saved["tokenExpiresAt"])
	}
}

func TestConnectRejectsInvalidExpiry(t *testing.T) {
	f, h, home := onboarding(t)
	rec := send(t, h, http.MethodPut, apiBase+"onboarding/connect/",
		`{"site":"`+f.URL+`","jira_email":"hc@example.com","api_token":"tok-secret","token_expires_at":"soon"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_token_expires") {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(home, "config.json")); !os.IsNotExist(err) {
		t.Fatalf("invalid expiry must not write config: %v", err)
	}
}

func TestNormalizeSiteAcceptsWhatPeoplePaste(t *testing.T) {
	for in, want := range map[string]string{
		"example.atlassian.net":          "https://example.atlassian.net",
		"https://example.atlassian.net/": "https://example.atlassian.net",
		" http://localhost:8080/x ":      "http://localhost:8080",
		"::nope":                         "",
		"ftp://example.atlassian.net":    "",
		"":                               "",
	} {
		if got := normalizeSite(in); got != want {
			t.Errorf("normalizeSite(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestConnectReportsARejectedCredential(t *testing.T) {
	f, h, _ := onboarding(t)
	f.authStatus = http.StatusUnauthorized

	rec := send(t, h, http.MethodPut, apiBase+"onboarding/connect/",
		`{"site":"`+f.URL+`","jira_email":"hc@example.com","api_token":"nope"}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "credential_rejected") {
		t.Fatalf("body %s", rec.Body.String())
	}
}

// TestConnectNamesTheTokenTrapItCanRecognise pins which of the three
// connect-time token traps the 401 tells apart. Jira answers all three
// identically, so the only evidence is what was pasted: an organization key
// gives itself away by its ATCTT prefix (STATE_OF_PLAY.md "hard-won knowledge"
// #1), while a scoped token carries no prefix of its own and therefore has to
// share the generic code with a plain wrong password — the copy behind that
// code is what names the scoped case. Equality, not Contains: the org-key code
// has the generic one as a substring, so Contains would pass without
// distinguishing anything.
func TestConnectNamesTheTokenTrapItCanRecognise(t *testing.T) {
	for _, tc := range []struct{ name, token, code string }{
		{"organization key", "ATCTT" + strings.Repeat("x", 30), "credential_rejected_org_key"},
		{"scoped token", "ATATT" + strings.Repeat("y", 30), "credential_rejected"},
		{"plain wrong token", "nope", "credential_rejected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, h, _ := onboarding(t)
			f.authStatus = http.StatusUnauthorized

			rec := send(t, h, http.MethodPut, apiBase+"onboarding/connect/",
				`{"site":"`+f.URL+`","jira_email":"hc@example.com","api_token":"`+tc.token+`"}`)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			if got := decode[map[string]string](t, rec)["error"]; got != tc.code {
				t.Fatalf("error code %q, want %q", got, tc.code)
			}
			if strings.Contains(rec.Body.String(), tc.token) {
				t.Fatal("the rejected token was echoed back to the client")
			}
		})
	}
}

func TestConnectRequiresSiteAndCredential(t *testing.T) {
	f, h, _ := onboarding(t)
	for _, tc := range []struct{ name, body, code string }{
		{"no site", `{"jira_email":"a@b.c","api_token":"t"}`, "site_required"},
		{"unparseable site", `{"site":"::nope","jira_email":"a@b.c","api_token":"t"}`, "site_required"},
		{"no token", `{"site":"` + f.URL + `","jira_email":"a@b.c"}`, "email_and_token_required"},
	} {
		rec := send(t, h, http.MethodPut, apiBase+"onboarding/connect/", tc.body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.code) {
			t.Errorf("%s: status %d body %s", tc.name, rec.Code, rec.Body.String())
		}
	}
}

func TestAvailableProjectsNeedsACredential(t *testing.T) {
	_, h, _ := onboarding(t)
	rec := get(t, h, apiBase+"projects/available/", nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "credential_required") {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestAvailableProjectsListsTheSite(t *testing.T) {
	f, h, _ := onboarding(t)
	connect(t, h, f)

	rec := get(t, h, apiBase+"projects/available/", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Projects []struct {
			Key     string `json:"key"`
			Name    string `json:"name"`
			TypeKey string `json:"projectTypeKey"`
		} `json:"projects"`
		Truncated bool `json:"truncated"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Projects) != 2 || body.Projects[0].Key != "NMB" ||
		body.Projects[1].Name != "Operations" || body.Projects[0].TypeKey != "software" {
		t.Fatalf("projects %+v", body.Projects)
	}
	if body.Truncated {
		t.Errorf("a two-project site reported as truncated")
	}
}

func TestStartSyncRefusesAnIncompleteSetup(t *testing.T) {
	f, h, _ := onboarding(t)

	rec := send(t, h, http.MethodPost, apiBase+"sync/", "")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "credential_required") {
		t.Fatalf("no credential: status %d body %s", rec.Code, rec.Body.String())
	}

	// A credential alone is a complete setup now: empty projects means "every
	// project this account can see", so the sync must start, not 400.
	connect(t, h, f)
	rec = send(t, h, http.MethodPost, apiBase+"sync/", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("no projects should still sync: status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestFirstSyncIsSingleFlightAndReportsProgress(t *testing.T) {
	f, h, _ := onboarding(t)
	f.hold, f.held = make(chan struct{}), make(chan struct{})
	connect(t, h, f)
	// Scope change with a credential starts a full sync automatically — that is
	// the first flight. POST /sync/ while it runs must still 409.
	if rec := send(t, h, http.MethodPut, apiBase+"settings/", `{"projects":["NMB"]}`); rec.Code != http.StatusOK {
		t.Fatalf("settings: %d %s", rec.Code, rec.Body.String())
	}
	<-f.held // the auto-started run is inside its first search

	if p := progress(t, h); !p.Running || p.Phase != "syncing" || p.StartedAt == "" {
		t.Fatalf("progress while running: %+v", p)
	}
	rec := send(t, h, http.MethodPost, apiBase+"sync/", "")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "sync_in_progress") {
		t.Fatalf("second start: %d %s", rec.Code, rec.Body.String())
	}

	close(f.hold)
	p := waitDone(t, h)
	if !p.Done || p.Phase != "done" || p.Running || p.Error != "" {
		t.Fatalf("final progress: %+v", p)
	}
	if p.Fetched != 1 || p.FinishedAt == "" {
		t.Fatalf("counters: %+v", p)
	}
}

// The retry button asks for a full sync, which would begin a cut-off first
// fill from the start.
func TestRetryGoesOnWithACutOffFirstFill(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "gadak.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, ctx := &server{db: db}, context.Background()
	if err := db.UpsertSource(ctx, store.Source{ID: "jira", Kind: "jira"}); err != nil {
		t.Fatal(err)
	}
	want := func(when string, full bool) {
		t.Helper()
		if got := s.wantFull(ctx, "jira", true); got != full {
			t.Errorf("%s: full = %v, want %v", when, got, full)
		}
		if s.wantFull(ctx, "jira", false) {
			t.Errorf("%s: an incremental request became a full one", when)
		}
	}
	want("nothing read yet", true)
	if err := db.SetFillResume(ctx, "jira", `{"marks":{}}`); err != nil {
		t.Fatal(err)
	}
	want("cut off", false)
	if err := db.RecordSync(ctx, "jira", store.SyncResult{FullSync: true}); err != nil {
		t.Fatal(err)
	}
	want("filled once", true)
}

func TestSyncProgressStartsIdle(t *testing.T) {
	_, h, _ := onboarding(t)
	if p := progress(t, h); p.Running || p.Phase != "idle" || p.Done || p.Fetched != 0 {
		t.Fatalf("progress %+v", p)
	}
}

func TestStartSyncAcceptsIncrementalMode(t *testing.T) {
	f, h, _ := onboarding(t)
	connect(t, h, f)
	if rec := send(t, h, http.MethodPut, apiBase+"settings/", `{"projects":["NMB"]}`); rec.Code != http.StatusOK {
		t.Fatalf("settings: %d %s", rec.Code, rec.Body.String())
	}
	// Scope change auto-kicks a full sync (seeds the watermark); wait before
	// probing incremental mode so we do not 409 against that job.
	_ = waitDone(t, h)

	if rec := send(t, h, http.MethodPost, apiBase+"sync/", `{"mode":"incremental"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("incremental start: %d %s", rec.Code, rec.Body.String())
	}
	p := waitDone(t, h)
	if p.Phase == "error" {
		t.Fatalf("incremental failed: %+v", p)
	}

	if rec := send(t, h, http.MethodPost, apiBase+"sync/", `{"mode":"bogus"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bogus mode: %d %s", rec.Code, rec.Body.String())
	}
}

// The polled progress document must classify a dead credential as a code, not
// leave it as prose. The two tests below decode the raw JSON with their own
// struct (not progressDoc) so the same assertion compiles — and fails — against
// a server that does not classify yet.
func TestSyncProgressClassifiesARejectedCredential(t *testing.T) {
	f, h, _ := onboarding(t)
	connect(t, h, f)
	// The token verified at connect, then died — the read-only user's situation.
	f.syncStatus = http.StatusUnauthorized

	if rec := send(t, h, http.MethodPost, apiBase+"sync/", ""); rec.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
	}
	phase, errText, errCode := waitCodes(t, h)
	if phase != "error" || errText == "" {
		t.Fatalf("job should fail hard: phase %q error %q", phase, errText)
	}
	if errCode != "credential_rejected" {
		t.Fatalf("error_code %q, want credential_rejected — a dead token must be a code the client can act on", errCode)
	}
}

// A transport-class failure (here: the source answering 500) must NOT carry the
// credential code: the mirror must not tell the user to replace a working token.
func TestSyncProgressLeavesATransportFailureUnclassified(t *testing.T) {
	f, h, _ := onboarding(t)
	connect(t, h, f)
	f.syncStatus = http.StatusInternalServerError
	// Production jira.New is Retries=5, Backoff=1s; failSync pins Retry-After
	// at 1s so those five attempts still cost ~4s. Same-package syncKick
	// injects the watch_auth_test idiom (Retries/Backoff = 1, 0) so the
	// classification contract is unchanged and the wait is not.
	hh := h.(*Handler)
	hh.s.syncKick = func(cfg *config.Config, full bool) bool {
		return kickSyncFastTransport(hh.s, cfg, full)
	}

	if rec := send(t, h, http.MethodPost, apiBase+"sync/", ""); rec.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
	}
	phase, errText, errCode := waitCodes(t, h)
	if phase != "error" || errText == "" {
		t.Fatalf("job should fail hard: phase %q error %q", phase, errText)
	}
	if errCode != "" {
		t.Fatalf("error_code %q on a transport failure — a 500 is not a rejected credential", errCode)
	}
}

/* ── step 1, the other front door: POST onboarding/standalone ── */

// builtInEmptyEnv is what `gadak serve` on a fresh GADAK_HOME looks like
// to the API: a server with no credential and no projects. The mirror is the
// fixture store the handler was built on — the seed fills it through that
// same handle, which is the assertion surface for "the fill ran here".
func builtInEmptyEnv(t *testing.T) (*store.DB, http.Handler, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("GADAK_HOME", home)
	db, cfg := fixture(t)
	cfg.Site, cfg.Email, cfg.Token = "", "", ""
	cfg.Projects = nil
	return db, New(db, cfg), home
}

func TestBuiltInInitSeedsWorkspaceAndServesItImmediately(t *testing.T) {
	db, h, home := builtInEmptyEnv(t)

	rec := send(t, h, http.MethodPost, apiBase+"onboarding/standalone/", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var doc struct {
		WorkspaceKind  string `json:"workspace_kind"`
		DefaultProject string `json:"default_project"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.WorkspaceKind != "standalone" || doc.DefaultProject != "STD" {
		t.Fatalf("doc = %+v, want built-in/STD", doc)
	}

	// The saved config is the CLI verb's contract: kind builtIn, no site
	// trace, default project and the default issue type the origin offered.
	saved := savedConfig(t, home)
	if saved["kind"] != "standalone" {
		t.Fatalf("kind = %v", saved["kind"])
	}
	if _, ok := saved["site"]; ok {
		t.Fatalf("site survived the seed: %v", saved["site"])
	}
	if saved["defaultProject"] != "STD" {
		t.Fatalf("defaultProject = %v", saved["defaultProject"])
	}
	if typ, _ := saved["defaultIssueType"].(string); typ == "" {
		t.Fatalf("defaultIssueType empty: %v", saved["defaultIssueType"])
	}
	// The CLI verb leaves projects empty; this door scopes the workspace to
	// the project it just seeded, because the REST create gate reads an
	// empty list as deny-all (see the handler comment).
	if projects, _ := saved["projects"].([]any); len(projects) != 1 || projects[0] != "STD" {
		t.Fatalf("projects = %v, want [STD]", saved["projects"])
	}

	// The fill ran through the server's own store: the LOC wiki space the
	// seed scopes is the one space row an empty mirror gains.
	spaces, err := db.TableCount(context.Background(), "spaces")
	if err != nil {
		t.Fatalf("count spaces: %v", err)
	}
	if spaces != 1 {
		t.Fatalf("spaces = %d, want 1 (the seeded LOC space)", spaces)
	}

	// Same process, no restart: the swapped config already answers as a
	// built-in workspace — the write gate is open and the lazy origin
	// serves the seeded project to the composer.
	cred := get(t, h, apiBase+"credential/", nil)
	if cred.Code != http.StatusOK {
		t.Fatalf("credential: %d", cred.Code)
	}
	var credDoc credentialDoc
	if err := json.Unmarshal(cred.Body.Bytes(), &credDoc); err != nil {
		t.Fatalf("decode credential: %v", err)
	}
	if !credDoc.Configured {
		t.Fatal("credential not configured after the built-in seed")
	}
	meta := get(t, h, apiBase+"create-meta/", nil)
	if meta.Code != http.StatusOK {
		t.Fatalf("create-meta: %d %s", meta.Code, meta.Body.String())
	}
	var metaDoc struct {
		Projects []struct {
			Key        string `json:"key"`
			IssueTypes []struct {
				Name string `json:"name"`
			} `json:"issue_types"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(meta.Body.Bytes(), &metaDoc); err != nil {
		t.Fatalf("decode create-meta: %v", err)
	}
	if len(metaDoc.Projects) != 1 || metaDoc.Projects[0].Key != "STD" {
		t.Fatalf("create-meta projects = %+v, want the seeded STD project", metaDoc.Projects)
	}
	if len(metaDoc.Projects[0].IssueTypes) == 0 {
		t.Fatal("seeded STD project offers no issue types — the composer cannot default")
	}
}

func TestBuiltInInitRefusesConnectedWorkspace(t *testing.T) {
	f, h, _ := onboarding(t)
	connect(t, h, f)

	rec := send(t, h, http.MethodPost, apiBase+"onboarding/standalone/", `{}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var doc struct {
		Error string `json:"error"`
		Site  string `json:"site"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.Error != "workspace_connected" {
		t.Fatalf("error = %q", doc.Error)
	}
	if doc.Site != f.URL {
		t.Fatalf("site = %q, want the bound site", doc.Site)
	}
}

func TestBuiltInInitIsIdempotentOnBuiltInWorkspace(t *testing.T) {
	_, h, _ := builtInConnectEnv(t, 0)

	for i := 0; i < 2; i++ {
		rec := send(t, h, http.MethodPost, apiBase+"onboarding/standalone/", `{}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %d: status %d: %s", i+1, rec.Code, rec.Body.String())
		}
		var doc struct {
			WorkspaceKind  string `json:"workspace_kind"`
			DefaultProject string `json:"default_project"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatalf("POST %d decode: %v", i+1, err)
		}
		if doc.WorkspaceKind != "standalone" || doc.DefaultProject != "STD" {
			t.Fatalf("POST %d doc = %+v, want built-in/STD", i+1, doc)
		}
	}
}

// kickSyncFastTransport is startSyncJob + runSyncJob with a jira.Client that
// does not ride production backoff. Same error classification as runSyncJob
// (IsRejectedCredential → credential_rejected; a 500 stays unclassified).
// Copied idiom: watch_auth_test.go startConfAuth / clientOnStub
// (Retries, Backoff = 1, 0). Confluence is omitted: this test's config has none.
func kickSyncFastTransport(s *server, cfg *config.Config, full bool) bool {
	s.syncMu.Lock()
	if s.syncJob.Running {
		s.syncMu.Unlock()
		return false
	}
	s.syncJob = progressDoc{Running: true, Phase: "syncing", StartedAt: store.Now()}
	s.syncMu.Unlock()

	c := jira.New(cfg.Site, cfg.Email, cfg.Token)
	c.Retries, c.Backoff = 1, 0
	go func() {
		defer s.reportActivityPhase(gadakSync.PhaseIdle)
		s.reportActivityPhase(gadakSync.PhaseIssues)
		res, err := gadakSync.Run(context.Background(), cfg, s.db, gadakSync.Options{
			Full:   full,
			Client: c,
			Progress: func(fetched, changed int) {
				s.syncMu.Lock()
				s.syncJob.Fetched, s.syncJob.Changed = fetched, changed
				if s.activity.Running {
					s.activity.Fetched, s.activity.Changed = fetched, changed
				}
				s.syncMu.Unlock()
			},
		})
		s.syncMu.Lock()
		defer s.syncMu.Unlock()
		s.syncJob.Running = false
		s.syncJob.FinishedAt = store.Now()
		s.syncJob.Fetched, s.syncJob.Changed, s.syncJob.Deleted = res.Fetched, res.Changed, res.Deleted
		if err != nil {
			s.syncJob.Phase, s.syncJob.Error = "error", err.Error()
			if gadakSync.IsRejectedCredential(err) {
				s.syncJob.ErrorCode = "credential_rejected"
			}
			return
		}
		s.syncJob.Phase, s.syncJob.Done = "done", true
	}()
	return true
}

// builtInConnectEnv is a built-in workspace whose in-process server is
// ready for PUT onboarding/connect/. issueCount seeds gadak.db under
// GADAK_HOME (the path LocalData counts) — the fixture DB used by the
// handler is a different file and is not what the replace guard reads.
func builtInConnectEnv(t *testing.T, issueCount int) (*onboardJira, http.Handler, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("GADAK_HOME", home)
	f := newOnboardJira(t)
	db, cfg := fixture(t)
	cfg.Site, cfg.Email, cfg.Token = "", "", ""
	cfg.Projects = nil
	cfg.Kind = config.KindStandalone
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if issueCount > 0 {
		seedLocalMirrorIssues(t, issueCount)
	}
	return f, New(db, cfg), home
}

func seedLocalMirrorIssues(t *testing.T, n int) {
	t.Helper()
	path, err := config.DBPath()
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.UpsertSource(context.Background(), store.Source{ID: "jira", Kind: "jira", BaseURL: ""}); err != nil {
		t.Fatal(err)
	}
	recs := make([]store.IssueRecord, n)
	for i := 0; i < n; i++ {
		key := fmt.Sprintf("STD-%d", i+1)
		recs[i] = store.IssueRecord{
			Item: store.Item{
				ID: "jira:" + key, SourceID: "jira", ExternalID: key, Key: key,
				Title: "local " + key, CreatedAt: "2026-07-01T00:00:00.000Z", UpdatedAt: "2026-07-01T00:00:00.000Z",
			},
			Issue: store.Issue{ProjectKey: "STD", Status: "To Do", StatusID: "1", StatusCategory: "new"},
		}
	}
	if _, err := db.UpsertIssues(context.Background(), store.Batch{
		Categories: map[string]string{"1": "new"},
		Records:    recs,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestConnectRefusesBuiltInWithLocalData(t *testing.T) {
	const secret = "tok-must-not-land-on-disk"
	f, h, home := builtInConnectEnv(t, 2)

	rec := send(t, h, http.MethodPut, apiBase+"onboarding/connect/",
		`{"site":"`+f.URL+`","jira_email":"hc@example.com","api_token":"`+secret+`"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Error   string `json:"error"`
		Issues  int    `json:"issues"`
		Persist string `json:"persist"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v body %s", err, rec.Body.String())
	}
	if body.Error != "standalone_data_present" {
		t.Fatalf("error %q, want standalone_data_present", body.Error)
	}
	if body.Issues < 1 {
		t.Fatalf("issues = %d, want >= 1", body.Issues)
	}
	wantPersist := origin.PersistPath(home)
	if body.Persist != wantPersist {
		t.Fatalf("persist %q, want %q", body.Persist, wantPersist)
	}

	raw, err := os.ReadFile(filepath.Join(home, "config.json"))
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("refused connect wrote the token to disk:\n%s", raw)
	}
	saved := savedConfig(t, home)
	if tok, ok := saved["token"]; ok && tok != "" && tok != nil {
		t.Fatalf("token present on disk after 409: %v", tok)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.HasBuiltInOrigin() {
		t.Fatal("refused connect must leave the workspace built-in")
	}
	if cfg.Token != "" {
		t.Fatal("refused connect must not store a token")
	}
}

func TestConnectReplaceBuiltInClearsKind(t *testing.T) {
	f, h, home := builtInConnectEnv(t, 2)

	rec := send(t, h, http.MethodPut, apiBase+"onboarding/connect/",
		`{"site":"`+f.URL+`","jira_email":"hc@example.com","api_token":"tok","replace_standalone":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Kind != "" {
		t.Fatalf("Kind = %q, want empty", cfg.Kind)
	}
	if cfg.HasBuiltInOrigin() {
		t.Fatal("replace_standalone must leave HasBuiltInOrigin false")
	}
	saved := savedConfig(t, home)
	if saved["token"] != "tok" {
		t.Fatalf("token after replace: %v", saved["token"])
	}
}

func TestConnectEmptyBuiltInClearsKind(t *testing.T) {
	f, h, _ := builtInConnectEnv(t, 0)

	rec := send(t, h, http.MethodPut, apiBase+"onboarding/connect/",
		`{"site":"`+f.URL+`","jira_email":"hc@example.com","api_token":"tok"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty built-in should connect: %d %s", rec.Code, rec.Body.String())
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Kind != "" {
		t.Fatalf("Kind = %q, want empty", cfg.Kind)
	}
	if cfg.HasBuiltInOrigin() {
		t.Fatal("empty built-in connect must leave HasBuiltInOrigin false")
	}
}

// TestConnectReplaceBuiltInDropsWatchesFavoritesAndLOC is GDK-416/418:
// HTTP conversion must run the same cleanup as CLI init (mirror drop,
// which takes watches/favorites, and the seeded LOC space).
//
// FAIL-first: handleConnect only ClearBuiltIn + Save.
func TestConnectReplaceBuiltInDropsWatchesFavoritesAndLOC(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GADAK_HOME", home)
	f := newOnboardJira(t)
	db, cfg := fixture(t)
	cfg.Site, cfg.Email, cfg.Token = "", "", ""
	cfg.Projects = nil
	cfg.Kind = config.KindStandalone
	cfg.Confluence = origin.DefaultConfluenceConfig()
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := db.SetWatch(ctx, "NMB-1", true); err != nil {
		t.Fatal(err)
	}
	if err := db.SetFavorite(ctx, "NMB-1", true); err != nil {
		t.Fatal(err)
	}
	h := New(db, cfg)

	rec := send(t, h, http.MethodPut, apiBase+"onboarding/connect/",
		`{"site":"`+f.URL+`","jira_email":"hc@example.com","api_token":"tok","replace_standalone":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}

	watches, err := db.Watches(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(watches) != 0 {
		t.Fatalf("watches survived HTTP convert: %v", watches)
	}
	favorites, err := db.Favorites(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(favorites) != 0 {
		t.Fatalf("favorites survived HTTP convert: %v", favorites)
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Confluence != nil {
		t.Fatalf("seeded LOC survived HTTP convert: %+v", saved.Confluence)
	}
	if saved.HasBuiltInOrigin() {
		t.Fatal("replace_standalone must leave HasBuiltInOrigin false")
	}
}

func TestRunSyncJobPullsLinear(t *testing.T) {
	// GDK-563: POST sync/ must call RunLinear the way Watch does.
	f, h, _ := onboarding(t)
	connect(t, h, f)

	var hits int
	lin := httptest.NewServer(cloudtest.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"issues":{"nodes":[],"pageInfo":{"hasNextPage":false}}}}`))
	})))
	t.Cleanup(lin.Close)
	lc := linear.New("test-key")
	lc.Endpoint = lin.URL
	lc.HTTP = lin.Client()
	lc.Retries, lc.Backoff = 1, 0

	hh := h.(*Handler)
	cfg := *hh.s.config()
	cfg.Linear = &config.LinearConfig{APIKey: "test-key"}
	hh.s.cfg.Store(&cfg)
	hh.s.syncLinear = lc

	if rec := send(t, h, http.MethodPost, apiBase+"sync/", ""); rec.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
	}
	p := waitDone(t, h)
	if p.Phase == "error" && hits == 0 {
		t.Fatalf("job error without Linear: %+v", p)
	}
	if hits == 0 {
		t.Fatal("RunLinear was not called — POST sync/ never pulled Linear")
	}
}

func TestOverlappingSyncKicksRunOnce(t *testing.T) {
	// GDK-574: two overlapping kicks → one run.
	f, h, _ := onboarding(t)
	f.hold, f.held = make(chan struct{}), make(chan struct{})
	connect(t, h, f)

	rec1 := send(t, h, http.MethodPost, apiBase+"sync/", "")
	if rec1.Code != http.StatusAccepted {
		t.Fatalf("first kick: %d %s", rec1.Code, rec1.Body.String())
	}
	<-f.held
	rec2 := send(t, h, http.MethodPost, apiBase+"sync/", "")
	if rec2.Code != http.StatusConflict || !strings.Contains(rec2.Body.String(), "sync_in_progress") {
		t.Fatalf("second kick: %d %s", rec2.Code, rec2.Body.String())
	}
	close(f.hold)
	_ = waitDone(t, h)
}

func TestStartSyncJobNoopsWhenWatchActivityRunning(t *testing.T) {
	// GDK-574: a kicked job is a no-op while Watch is mid-cycle.
	_, h, _ := onboarding(t)
	hh := h.(*Handler)
	hh.s.reportActivityPhase(gadakSync.PhaseIssues)
	cfg := &config.Config{Site: "http://example.invalid", Email: "a@b.c", Token: "t"}
	if hh.s.startSyncJob(cfg, true) {
		t.Fatal("startSyncJob ran while Watch activity is in flight")
	}
}

func TestConnectRefusesDifferentSite(t *testing.T) {
	// GDK-561: a connected workspace is bound to one origin. Re-pointing
	// PUT onboarding/connect/ at a second site must refuse; same-site
	// token rotation must still work.
	f, h, home := onboarding(t)
	connect(t, h, f)

	other := newOnboardJira(t)
	rec := send(t, h, http.MethodPut, apiBase+"onboarding/connect/",
		`{"site":"`+other.URL+`","jira_email":"hc@example.com","api_token":"tok"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("rebind status %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, f.URL) {
		t.Fatalf("refusal must name the bound site %s: %s", f.URL, body)
	}
	if !strings.Contains(body, "gadak --workspace") {
		t.Fatalf("refusal must say to create a new workspace: %s", body)
	}
	saved := savedConfig(t, home)
	if got, _ := saved["site"].(string); got != f.URL {
		t.Fatalf("bound site mutated to %q, want %q", got, f.URL)
	}

	// Same-site re-entry (token rotation) still works.
	rec = send(t, h, http.MethodPut, apiBase+"onboarding/connect/",
		`{"site":"`+f.URL+`","jira_email":"hc@example.com","api_token":"tok-rotated"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("same-site rotate: %d %s", rec.Code, rec.Body.String())
	}
}

func connect(t *testing.T, h http.Handler, f *onboardJira) {
	t.Helper()
	rec := send(t, h, http.MethodPut, apiBase+"onboarding/connect/",
		`{"site":"`+f.URL+`","jira_email":"hc@example.com","api_token":"tok"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("connect: %d %s", rec.Code, rec.Body.String())
	}
}

func progress(t *testing.T, h http.Handler) progressDoc {
	t.Helper()
	rec := get(t, h, apiBase+"sync/progress/", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("progress: %d %s", rec.Code, rec.Body.String())
	}
	var p progressDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("decode progress: %v", err)
	}
	return p
}

func waitDone(t *testing.T, h http.Handler) progressDoc {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		p := progress(t, h)
		if !p.Running && p.Phase != "syncing" {
			return p
		}
		if time.Now().After(deadline) {
			t.Fatalf("sync did not finish: %+v", p)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitCodes is waitDone for the classification fields, decoded from raw JSON so
// the assertion does not depend on progressDoc growing the field first.
func waitCodes(t *testing.T, h http.Handler) (phase, errText, errCode string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		rec := get(t, h, apiBase+"sync/progress/", nil)
		var doc struct {
			Running   bool   `json:"running"`
			Phase     string `json:"phase"`
			Error     string `json:"error"`
			ErrorCode string `json:"error_code"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatalf("decode progress: %v", err)
		}
		if !doc.Running && doc.Phase != "syncing" {
			return doc.Phase, doc.Error, doc.ErrorCode
		}
		if time.Now().After(deadline) {
			t.Fatalf("sync did not finish: %+v", doc)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
