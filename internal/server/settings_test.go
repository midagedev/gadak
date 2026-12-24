package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/store"
	"github.com/midagedev/gadak/internal/storetest"
	gadaksync "github.com/midagedev/gadak/internal/sync"
)

// TestSettingsSpacesOriginSentinelIsNotCredentialRequired keeps the
// failOriginClient mapper-shape pin from GDK-419: a built-in origin
// failure answers its own 409 code, never credential_required — built-in
// has no token, so the token dialog would be a lie. The injected sentinel
// is ErrWorkspaceFrozen now: ErrWorkspaceBusy went with the persist lock
// it described (GDK-936, removed GDK-985), and frozen is the live sentinel
// branch of the same mapper.
func TestSettingsSpacesOriginSentinelIsNotCredentialRequired(t *testing.T) {
	rec := httptest.NewRecorder()
	failOriginClient(rec, origin.ErrWorkspaceFrozen)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409; body %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Error == "credential_required" {
		t.Fatal("origin sentinel disguised as credential_required")
	}
	if body.Error != "workspace_frozen" {
		t.Fatalf("error %q, want workspace_frozen", body.Error)
	}
}

func TestSettingsSyncIntervalsRoundtrip(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	db, cfg := fixture(t)
	cfg.TokenExpiresAt = "2027-01-15T00:00:00.000Z"
	cfg.TokenExpirySource = config.TokenExpirySourceUser
	// Not a Settings field: the PUT must carry it over untouched.
	cfg.SprintIntervalSec = 120
	cfg.QuietSpaceIntervalSec = 900
	cfg.RequestTimeoutSec = 600
	h := New(db, cfg)

	// Valid custom intervals persist and re-read.
	put := settingsDoc{
		Projects:             cfg.Projects,
		StaleThresholdHours:  72,
		SyncIntervalSec:      30,
		ReconcileIntervalSec: 3600,
		Features:             map[string]bool{"teamGroups": true},
	}
	body, err := json.Marshal(put)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(body))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT valid intervals → %d %s", rec.Code, rec.Body.String())
	}
	got := decode[settingsDoc](t, rec)
	if got.SyncIntervalSec != 30 || got.ReconcileIntervalSec != 3600 {
		t.Fatalf("response intervals sync=%d reconcile=%d", got.SyncIntervalSec, got.ReconcileIntervalSec)
	}

	again := decode[settingsDoc](t, get(t, h, apiBase+"settings/", nil))
	if again.SyncIntervalSec != 30 || again.ReconcileIntervalSec != 3600 {
		t.Fatalf("re-GET intervals sync=%d reconcile=%d", again.SyncIntervalSec, again.ReconcileIntervalSec)
	}

	saved, err := config.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if saved.SyncIntervalSec != 30 || saved.ReconcileIntervalSec != 3600 {
		t.Fatalf("disk intervals %+v", saved)
	}
	if saved.SprintIntervalSec != 120 || saved.QuietSpaceIntervalSec != 900 {
		t.Fatalf("sprintIntervalSec = %d, quietSpaceIntervalSec = %d after a Settings save, want 120 and 900 — a key the dialog does not show was dropped", saved.SprintIntervalSec, saved.QuietSpaceIntervalSec)
	}
	if saved.RequestTimeoutSec != 600 {
		t.Fatalf("requestTimeoutSec = %d after a Settings save, want 600", saved.RequestTimeoutSec)
	}
	// Credential block must survive.
	if saved.Token != "secret-token" || saved.Email != "hc@example.com" {
		t.Fatalf("credential lost: email=%q token=%q", saved.Email, saved.Token)
	}
	if saved.TokenExpiresAt != "2027-01-15T00:00:00.000Z" || saved.TokenExpirySource != config.TokenExpirySourceUser {
		t.Fatalf("token expiry lost: at=%q source=%q", saved.TokenExpiresAt, saved.TokenExpirySource)
	}

	// Zero means "use defaults" and is accepted.
	put.SyncIntervalSec = 0
	put.ReconcileIntervalSec = 0
	body, _ = json.Marshal(put)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(body))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT zero intervals → %d %s", rec.Code, rec.Body.String())
	}
	got = decode[settingsDoc](t, rec)
	if got.SyncIntervalSec != 0 || got.ReconcileIntervalSec != 0 {
		t.Fatalf("zero not stored: %+v", got)
	}
}

func TestSettingsIntervalFloorsReject(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	db, cfg := fixture(t)
	h := New(db, cfg)

	// Seed a known-good value so a rejected PUT must not clobber the file.
	seed := settingsDoc{
		Projects:             cfg.Projects,
		StaleThresholdHours:  72,
		SyncIntervalSec:      60,
		ReconcileIntervalSec: 7200,
	}
	body, _ := json.Marshal(seed)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(body))))
	if rec.Code != http.StatusOK {
		t.Fatalf("seed → %d %s", rec.Code, rec.Body.String())
	}

	cases := []struct {
		name                  string
		syncSec, reconcileSec int
		wantSubstr            string
	}{
		{"sync below min", 5, 3600, "syncIntervalSec"},
		{"reconcile below min", 60, 60, "reconcileIntervalSec"},
		{"sync one below floor", config.MinSyncIntervalSec - 1, 0, "syncIntervalSec"},
		{"reconcile one below floor", 0, config.MinReconcileIntervalSec - 1, "reconcileIntervalSec"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := settingsDoc{
				Projects:             cfg.Projects,
				StaleThresholdHours:  72,
				SyncIntervalSec:      tc.syncSec,
				ReconcileIntervalSec: tc.reconcileSec,
			}
			b, _ := json.Marshal(doc)
			r := httptest.NewRecorder()
			h.ServeHTTP(r, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(b))))
			if r.Code != http.StatusBadRequest {
				t.Fatalf("status %d, want 400; body %s", r.Code, r.Body.String())
			}
			var errBody map[string]string
			if err := json.Unmarshal(r.Body.Bytes(), &errBody); err != nil {
				t.Fatalf("decode error body: %v", err)
			}
			if !strings.Contains(errBody["error"], tc.wantSubstr) {
				t.Fatalf("error %q, want substring %q", errBody["error"], tc.wantSubstr)
			}
		})
	}

	// Rejected writes must leave the previous valid values on disk.
	saved, err := config.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if saved.SyncIntervalSec != 60 || saved.ReconcileIntervalSec != 7200 {
		t.Fatalf("rejected PUT overwrote intervals: sync=%d reconcile=%d", saved.SyncIntervalSec, saved.ReconcileIntervalSec)
	}
	if saved.Token != "secret-token" {
		t.Fatalf("credential lost after rejects: %q", saved.Token)
	}
}

func TestSettingsRuntimeReadOnlyNoSecrets(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GADAK_HOME", home)
	// Open the mirror at the profile's default path so runtime.dbPath matches.
	dbPath := filepath.Join(home, "gadak.db")
	db, err := storetest.Open(dbPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.UpsertSource(context.Background(), store.Source{ID: "jira", Kind: "jira", BaseURL: "https://x.atlassian.net"}); err != nil {
		t.Fatalf("source: %v", err)
	}
	if _, err := db.UpsertIssues(context.Background(), store.Batch{
		Categories: map[string]string{"1": "new"},
		Records: []store.IssueRecord{{
			Item: store.Item{
				ID: "jira:1", SourceID: "jira", ExternalID: "1", Key: "NMB-1",
				Title: "one", CreatedAt: "2026-07-01T00:00:00.000Z", UpdatedAt: "2026-07-01T00:00:00.000Z",
			},
			Issue: store.Issue{ProjectKey: "NMB", Status: "To Do", StatusID: "1", StatusCategory: "new"},
			Comments: []store.Comment{{
				ID: "jira:c1", ExternalID: "c1", Author: "a",
				BodyADF: json.RawMessage(`{}`), BodyText: "hi", CreatedAt: "2026-07-01T00:00:00.000Z",
			}},
		}},
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := db.RecordSync(context.Background(), "jira", store.SyncResult{Watermark: "2026-08-01T00:00:00.000Z", FullSync: true}); err != nil {
		t.Fatalf("record: %v", err)
	}

	cfg := &config.Config{
		Site: "https://x.atlassian.net", Email: "hc@example.com", Token: "secret-token-xyz",
		Projects: []string{"NMB"},
	}
	if err := cfg.Save(); err != nil {
		t.Fatalf("save cfg: %v", err)
	}
	h := New(db, cfg)

	got := decode[settingsDoc](t, get(t, h, apiBase+"settings/", nil))
	if got.Runtime == nil {
		t.Fatal("runtime missing")
	}
	rt := got.Runtime
	if rt.Profile != "default" {
		t.Fatalf("profile %q", rt.Profile)
	}
	if rt.DBPath != dbPath {
		t.Fatalf("dbPath %q, want %q", rt.DBPath, dbPath)
	}
	// GDK-106: the personal-history file beside the mirror, so the settings
	// panel can point at it (and the clear verb can be explained as "this
	// file's visits + searches").
	if rt.LocalDBPath != filepath.Join(home, "local.db") {
		t.Fatalf("localDbPath %q, want %q", rt.LocalDBPath, filepath.Join(home, "local.db"))
	}
	if rt.ConfigPath != filepath.Join(home, "config.json") {
		t.Fatalf("configPath %q", rt.ConfigPath)
	}
	if rt.IssueCount != 1 || rt.CommentCount != 1 {
		t.Fatalf("counts issues=%d comments=%d", rt.IssueCount, rt.CommentCount)
	}
	if rt.Watermark != "2026-08-01T00:00:00.000Z" {
		t.Fatalf("watermark %q", rt.Watermark)
	}
	if rt.LastFullSyncAt == nil || *rt.LastFullSyncAt == "" {
		t.Fatal("lastFullSyncAt missing")
	}
	if rt.SchemaVersion <= 0 {
		t.Fatalf("schemaVersion %d", rt.SchemaVersion)
	}
	if rt.DefaultSyncIntervalSec != config.DefaultSyncIntervalSec {
		t.Fatalf("default sync %d", rt.DefaultSyncIntervalSec)
	}
	if rt.DefaultReconcileIntervalSec != config.DefaultReconcileIntervalSec {
		t.Fatalf("default reconcile %d", rt.DefaultReconcileIntervalSec)
	}
	if rt.GadakVersion == "" {
		t.Fatal("gadakVersion empty")
	}
	if rt.OsNotifySupported != gadaksync.NotifySupported() {
		t.Fatalf("osNotifySupported %v, want NotifySupported()", rt.OsNotifySupported)
	}
	if rt.DBSizeBytes <= 0 || rt.DBSizeHuman == "" || rt.DBSizeHuman == "—" {
		t.Fatalf("db size bytes=%d human=%q", rt.DBSizeBytes, rt.DBSizeHuman)
	}
	if rt.DBModifiedAt == nil {
		t.Fatal("dbModifiedAt missing")
	}

	// Secrets must never appear in the GET body (runtime or top-level).
	raw := get(t, h, apiBase+"settings/", nil).Body.String()
	for _, secret := range []string{"secret-token-xyz", "secret-token", cfg.Token, "hc@example.com"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("settings leaked %q: %s", secret, raw)
		}
	}
	// Structural check: runtime must not grow email/token fields by accident.
	var probe map[string]any
	if err := json.Unmarshal([]byte(raw), &probe); err != nil {
		t.Fatalf("probe: %v", err)
	}
	rtMap, _ := probe["runtime"].(map[string]any)
	for _, banned := range []string{"token", "email", "password", "authorization"} {
		if _, ok := rtMap[banned]; ok {
			t.Fatalf("runtime carries banned key %q", banned)
		}
	}

	// PUT must ignore a client-supplied runtime (and must not require one).
	putBody := map[string]any{
		"projects":             []string{"NMB"},
		"staleThresholdHours":  48,
		"syncIntervalSec":      120,
		"reconcileIntervalSec": 7200,
		"runtime": map[string]any{
			"profile": "evil",
			"token":   "should-not-be-stored",
			"dbPath":  "/tmp/evil.db",
		},
	}
	b, _ := json.Marshal(putBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(b))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT with runtime → %d %s", rec.Code, rec.Body.String())
	}
	after := decode[settingsDoc](t, rec)
	if after.Runtime == nil || after.Runtime.Profile != "default" {
		t.Fatalf("runtime not rebuilt server-side: %+v", after.Runtime)
	}
	if after.Runtime.DBPath != dbPath {
		t.Fatalf("client runtime path accepted: %q", after.Runtime.DBPath)
	}
	if after.StaleThresholdHours != 48 || after.SyncIntervalSec != 120 {
		t.Fatalf("writable fields not stored: %+v", after)
	}
	// Token still only on disk, never in response.
	if strings.Contains(rec.Body.String(), "should-not-be-stored") || strings.Contains(rec.Body.String(), "secret-token") {
		t.Fatalf("token leaked after PUT: %s", rec.Body.String())
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if saved.Token != "secret-token-xyz" {
		t.Fatalf("credential lost: %q", saved.Token)
	}
}

// TestSettingsRuntimeCountsMatchIssueLites is the GDK-610 equivalence gate:
// runtime.issueCount/commentCount must survive the aggregate rewrite with the
// same wire values the IssueLites materialization produced. The test recomputes
// the old loop (len + sum of CommentCount) as the oracle.
//
// It also pins the semantic hazard the rewrite had to route around: the
// comments table holds page comments too (fixturePages seeds one), so
// TableCount("comments") is issue+page comments. If commentCount ever switches
// to that raw count, this test fails — it is a different figure than the
// settings UI has ever shown.
func TestSettingsRuntimeCountsMatchIssueLites(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	db, cfg := fixturePages(t)
	h := New(db, cfg)

	// The pre-refactor computation, recomputed here as the oracle.
	lites, err := db.IssueLites(context.Background())
	if err != nil {
		t.Fatalf("lites: %v", err)
	}
	wantIssues, wantComments := len(lites), 0
	for _, l := range lites {
		wantComments += l.CommentCount
	}
	if wantIssues != 3 || wantComments != 1 {
		t.Fatalf("fixture drifted: issues=%d comments=%d", wantIssues, wantComments)
	}

	rt := decode[settingsDoc](t, get(t, h, apiBase+"settings/", nil)).Runtime
	if rt == nil {
		t.Fatal("runtime missing")
	}
	if rt.IssueCount != wantIssues {
		t.Fatalf("issueCount = %d, want %d (len(IssueLites))", rt.IssueCount, wantIssues)
	}
	if rt.CommentCount != wantComments {
		t.Fatalf("commentCount = %d, want %d (sum of IssueLite.CommentCount)", rt.CommentCount, wantComments)
	}

	// The divergence, pinned: raw comments rows include the page comment, so
	// the table count is one higher than the runtime figure on purpose.
	raw, err := db.TableCount(context.Background(), "comments")
	if err != nil {
		t.Fatalf("table count comments: %v", err)
	}
	if raw != wantComments+1 {
		t.Fatalf("comments table = %d, want %d (issue + one page comment)", raw, wantComments+1)
	}
	// issues is a straight row count and must equal the join len() exactly.
	if ti, err := db.TableCount(context.Background(), "issues"); err != nil {
		t.Fatalf("table count issues: %v", err)
	} else if ti != wantIssues {
		t.Fatalf("TableCount(issues) = %d, want %d", ti, wantIssues)
	}
}

// GDK-1580: osNotifySupported follows the injected notifier, not GOOS.
// The desktop shell injects a wails adapter (true on Windows too); the
// settings UI learns that from this field, and the field learns it from
// the sync package's process-wide seam. FAIL-first on the pre-seam code,
// which hardcoded OSNotifier{}.Supported(): injecting an unsupported stub
// still answered true on darwin.
func TestSettingsOsNotifySupportedFollowsInjectedNotifier(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	db, cfg := fixture(t)
	h := New(db, cfg)

	gadaksync.SetDefaultNotifier(stubNotifier{supported: false})
	t.Cleanup(func() { gadaksync.SetDefaultNotifier(nil) })

	rt := decode[settingsDoc](t, get(t, h, apiBase+"settings/", nil)).Runtime
	if rt == nil {
		t.Fatal("runtime missing")
	}
	if rt.OsNotifySupported {
		t.Fatal("osNotifySupported true, want the injected notifier's false")
	}

	gadaksync.SetDefaultNotifier(stubNotifier{supported: true})
	rt = decode[settingsDoc](t, get(t, h, apiBase+"settings/", nil)).Runtime
	if rt == nil {
		t.Fatal("runtime missing")
	}
	if !rt.OsNotifySupported {
		t.Fatal("osNotifySupported false, want the injected notifier's true")
	}
}

type stubNotifier struct{ supported bool }

func (stubNotifier) Notify(title, body string) error { return nil }
func (s stubNotifier) Supported() bool               { return s.supported }

// GDK-349: false is the Windows no-op. omitempty would drop it and the UI
// would treat an old-server omission as "supported" (hide the browser toggle).
func TestOsNotifySupportedJSONIncludesFalse(t *testing.T) {
	b, err := json.Marshal(runtimeInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"osNotifySupported":false`) {
		t.Fatalf("false must be on the wire (no omitempty): %s", b)
	}
}

// --- Confluence enable/disable via PUT settings/ (product on-switch) ---

// TestPutSettingsConfluenceEnableFromOff: enabled:true + spaces turns Confluence on.
func TestPutSettingsConfluenceEnableFromOff(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	db, cfg := fixture(t)
	cfg.Confluence = nil
	if err := cfg.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	h := New(db, cfg)

	putBody := map[string]any{
		"projects":            cfg.Projects,
		"staleThresholdHours": 72,
		"confluence":          map[string]any{"enabled": true, "spaces": []string{"ENG"}},
	}
	b, _ := json.Marshal(putBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(b))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT enable → %d %s", rec.Code, rec.Body.String())
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if saved.Confluence == nil || len(saved.Confluence.Spaces) != 1 || saved.Confluence.Spaces[0] != "ENG" {
		t.Fatalf("disk Confluence.Spaces want [ENG], got %+v", saved.Confluence)
	}
}

// TestPutSettingsConfluenceDisable: enabled:false turns off; pages stay on disk.
func TestPutSettingsConfluenceDisable(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	db, cfg := fixturePages(t)
	cfg.Confluence = &config.ConfluenceConfig{Spaces: []string{"ENG"}}
	if err := cfg.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	before, err := db.TableCount(context.Background(), "pages")
	if err != nil {
		t.Fatalf("page count before: %v", err)
	}
	if before == 0 {
		t.Fatal("fixturePages should seed pages")
	}
	h := New(db, cfg)

	putBody := map[string]any{
		"projects":            cfg.Projects,
		"staleThresholdHours": 72,
		"confluence":          map[string]any{"enabled": false},
	}
	b, _ := json.Marshal(putBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(b))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT disable → %d %s", rec.Code, rec.Body.String())
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if saved.Confluence != nil {
		t.Fatalf("want Confluence nil after disable, got %+v", saved.Confluence)
	}
	after, err := db.TableCount(context.Background(), "pages")
	if err != nil {
		t.Fatalf("page count after: %v", err)
	}
	if after != before {
		t.Fatalf("disable must not delete pages: before=%d after=%d", before, after)
	}
	// Response omits confluence when off.
	resp := decode[settingsDoc](t, rec)
	if resp.Confluence != nil {
		t.Fatalf("response should omit confluence when off: %+v", resp.Confluence)
	}
}

// TestPutSettingsConfluenceSpacesOnlyWhileOff: spaces without enabled still 400 when off.
func TestPutSettingsConfluenceSpacesOnlyWhileOff(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	db, cfg := fixture(t)
	cfg.Confluence = nil
	if err := cfg.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	h := New(db, cfg)

	putBody := map[string]any{
		"projects":            cfg.Projects,
		"staleThresholdHours": 72,
		"confluence":          map[string]any{"spaces": []string{"X"}},
	}
	b, _ := json.Marshal(putBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(b))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400; body %s", rec.Code, rec.Body.String())
	}
	var errBody map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if errBody["error"] != "confluence_not_configured" {
		t.Fatalf("error %q", errBody["error"])
	}
}

// TestPutSettingsConfluenceSpacesOnlyWhileOn: spaces without enabled updates when on.
func TestPutSettingsConfluenceSpacesOnlyWhileOn(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	db, cfg := fixture(t)
	cfg.Confluence = &config.ConfluenceConfig{Spaces: []string{"OLD"}}
	if err := cfg.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	h := New(db, cfg)

	putBody := map[string]any{
		"projects":            cfg.Projects,
		"staleThresholdHours": 72,
		"confluence":          map[string]any{"spaces": []string{"X"}},
	}
	b, _ := json.Marshal(putBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(b))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT spaces-only → %d %s", rec.Code, rec.Body.String())
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if saved.Confluence == nil || len(saved.Confluence.Spaces) != 1 || saved.Confluence.Spaces[0] != "X" {
		t.Fatalf("disk spaces %+v", saved.Confluence)
	}
}

// TestPutSettingsOmitsConfluenceKeyPreserves: no confluence key leaves config alone.
func TestPutSettingsOmitsConfluenceKeyPreserves(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	db, cfg := fixture(t)
	cfg.Confluence = &config.ConfluenceConfig{Spaces: []string{"KEEP"}}
	if err := cfg.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	h := New(db, cfg)

	putBody := map[string]any{
		"projects":            cfg.Projects,
		"staleThresholdHours": 48,
	}
	b, _ := json.Marshal(putBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(b))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT → %d %s", rec.Code, rec.Body.String())
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if saved.Confluence == nil || len(saved.Confluence.Spaces) != 1 || saved.Confluence.Spaces[0] != "KEEP" {
		t.Fatalf("spaces wiped: %+v", saved.Confluence)
	}
}

// TestPutSettingsConfluenceEnableReplacesSpaces: enabled:true while already on updates spaces.
func TestPutSettingsConfluenceEnableReplacesSpaces(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	db, cfg := fixture(t)
	cfg.Confluence = &config.ConfluenceConfig{Spaces: []string{"OLD"}}
	if err := cfg.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	h := New(db, cfg)

	putBody := map[string]any{
		"projects":            cfg.Projects,
		"staleThresholdHours": 72,
		"confluence":          map[string]any{"enabled": true, "spaces": []string{"ENG", "PROD"}},
	}
	b, _ := json.Marshal(putBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(b))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT → %d %s", rec.Code, rec.Body.String())
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if saved.Confluence == nil || len(saved.Confluence.Spaces) != 2 ||
		saved.Confluence.Spaces[0] != "ENG" || saved.Confluence.Spaces[1] != "PROD" {
		t.Fatalf("disk %+v", saved.Confluence)
	}
}

func TestSettingsRuntimeProfileName(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GADAK_HOME", home)
	config.SetProfile("demo")
	t.Cleanup(func() { config.SetProfile("") })

	// Profile dir is created on first Save/Path use.
	dbPath, err := config.DBPath()
	if err != nil {
		t.Fatalf("dbpath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	db, err := storetest.Open(dbPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	h := New(db, &config.Config{})
	got := decode[settingsDoc](t, get(t, h, apiBase+"settings/", nil))
	if got.Runtime == nil || got.Runtime.Profile != "demo" {
		t.Fatalf("profile %+v", got.Runtime)
	}
	if !strings.Contains(got.Runtime.DBPath, filepath.Join("profiles", "demo")) {
		t.Fatalf("dbPath should be under profiles/demo: %q", got.Runtime.DBPath)
	}
}

func TestWebConfigProfileName(t *testing.T) {
	t.Cleanup(func() { config.SetProfile("") })

	config.SetProfile("")
	doc, err := WebConfig(&config.Config{Site: "https://x.example"})
	if err != nil {
		t.Fatal(err)
	}
	var got webConfigDoc
	if err := json.Unmarshal(doc, &got); err != nil {
		t.Fatal(err)
	}
	if got.Profile != "default" {
		t.Errorf("empty profile = %q, want default", got.Profile)
	}

	config.SetProfile("work")
	doc, err = WebConfig(&config.Config{Site: "https://x.example"})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(doc, &got); err != nil {
		t.Fatal(err)
	}
	if got.Profile != "work" {
		t.Errorf("named profile = %q, want work", got.Profile)
	}

	// Workspace mount names the profile from the path, not the process primary.
	config.SetProfile("work")
	doc, err = WebConfigBase(&config.Config{Site: "https://x.example"}, "/w/demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(doc, &got); err != nil {
		t.Fatal(err)
	}
	if got.Profile != "demo" {
		t.Errorf("/w/demo profile = %q, want demo", got.Profile)
	}
	if got.APIBase != "/w/demo"+apiBase {
		t.Errorf("apiBase = %q", got.APIBase)
	}
}

func TestWebConfigWorkspaceKindFromDescribe(t *testing.T) {
	// The document must carry origin.Describe's kind, not a guess from Site.
	// An empty-site connected config is still connected — that is the
	// hosted-demo / older-document case the UI must not call builtIn.
	cases := []*config.Config{
		nil,
		{},
		{Site: "https://x.example"},
		{Kind: config.KindStandalone},
		{Kind: config.KindStandalone, Site: "https://should-be-ignored.example"},
	}
	for i, cfg := range cases {
		doc, err := WebConfig(cfg)
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		var got webConfigDoc
		if err := json.Unmarshal(doc, &got); err != nil {
			t.Fatalf("case %d decode: %v", i, err)
		}
		want, _ := origin.Describe(cfg)
		if got.WorkspaceKind != want {
			t.Errorf("case %d workspaceKind = %q, want Describe %q", i, got.WorkspaceKind, want)
		}
	}
}

func TestWebConfigOriginWritableMirrorsHasAtlassianCredential(t *testing.T) {
	// GDK-1090. The web decides whether to send an origin request at all from
	// this bool, so it must be the same predicate the write paths 409 on —
	// config.HasAtlassianCredential, not identity and not a non-empty Site.
	//
	// The two rows that matter are built-in and site-without-token: a
	// built-in workspace writes fine while auth/me answers no email, and a
	// site with no token has an identity-looking config that cannot write.
	// Gating the client on identity gets both backwards.
	cases := []struct {
		name string
		cfg  *config.Config
		want bool
	}{
		{"nil", nil, false},
		{"empty", &config.Config{}, false},
		{"site without credential", &config.Config{Site: "https://x.example"}, false},
		{
			"site with credential",
			&config.Config{Site: "https://x.example", Email: "a@b.example", Token: "t"},
			true,
		},
		{"standalone", &config.Config{Kind: config.KindStandalone}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := WebConfig(tc.cfg)
			if err != nil {
				t.Fatal(err)
			}
			var got webConfigDoc
			if err := json.Unmarshal(doc, &got); err != nil {
				t.Fatal(err)
			}
			if got.OriginWritable != tc.want {
				t.Errorf("originWritable = %v, want %v", got.OriginWritable, tc.want)
			}
			if want := tc.cfg.HasAtlassianCredential(); got.OriginWritable != want {
				t.Errorf("originWritable = %v, HasAtlassianCredential = %v — the two must not drift",
					got.OriginWritable, want)
			}
		})
	}
}

// GDK-1152: the document carries a `capabilities` block — the origin's own
// statement of what it can do — decoded here through an anonymous struct on
// purpose: the pinned contract is the JSON wire shape (what web/src/lib/
// config.ts parses), not this package's Go structs. Two pins that must hold
// for every workspace shape:
//
//   - originWritable stays an alias of capabilities.issueWrite — the older
//     field keeps its meaning (GDK-1090: config.HasAtlassianCredential)
//     while the block becomes the vocabulary;
//   - the axes answer from the origin, never from identity: the built-in
//     row writes issues and wiki pages with no identity at all.
func TestWebConfigCapabilitiesBlock(t *testing.T) {
	cases := []struct {
		name       string
		cfg        *config.Config
		issueWrite bool
		wikiWrite  bool
		identity   bool
		credReq    bool
	}{
		{"built-in writes both, no identity, no token errand", &config.Config{Kind: config.KindStandalone}, true, true, false, false},
		{
			"connected cloud with credential wants its site token",
			&config.Config{Site: "https://x.example", Email: "a@b.example", Token: "t"},
			true, true, true, true,
		},
		{"connected without a credential is the CTA's one true row", &config.Config{Site: "https://x.example"}, false, false, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := WebConfig(tc.cfg)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Capabilities struct {
					IssueWrite         bool   `json:"issueWrite"`
					WikiWrite          bool   `json:"wikiWrite"`
					Identity           bool   `json:"identity"`
					OriginDeepLink     bool   `json:"originDeepLink"`
					OriginBaseURL      string `json:"originBaseUrl"`
					CredentialRequired bool   `json:"credentialRequired"`
				} `json:"capabilities"`
				OriginWritable bool `json:"originWritable"`
			}
			if err := json.Unmarshal(doc, &got); err != nil {
				t.Fatal(err)
			}
			caps := got.Capabilities
			if caps.IssueWrite != tc.issueWrite || caps.WikiWrite != tc.wikiWrite ||
				caps.Identity != tc.identity || caps.CredentialRequired != tc.credReq {
				t.Fatalf("capabilities = %+v", caps)
			}
			if got.OriginWritable != caps.IssueWrite {
				t.Errorf("originWritable = %v but capabilities.issueWrite = %v — the alias must not drift",
					got.OriginWritable, caps.IssueWrite)
			}
		})
	}
}

func TestWebConfigUIDimensionVars(t *testing.T) {
	// GDK-842 chunk 4: the config document's `ui` block carries the merged
	// dimension overrides as a sibling of `vars` — one palette-agnostic map,
	// cssVar → CSS length. Decoded through an anonymous struct on purpose:
	// the pinned contract is the JSON wire shape (what index.html's boot
	// script and user-tokens.ts parse), not this package's Go struct.
	cfg := &config.Config{UI: &config.UIConfig{Tokens: &config.UITokens{
		Spacing: map[string]string{"row": "44px"},
		Layout:  map[string]string{"sidebar": "300px", "docked-min": "900px"},
		Type:    map[string]string{"body": "14px", "body-line-height": "1.45"},
	}}}
	doc, err := WebConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		UI struct {
			Vars map[string]map[string]string `json:"vars"`
			Dims map[string]string            `json:"dims"`
		} `json:"ui"`
	}
	if err := json.Unmarshal(doc, &got); err != nil {
		t.Fatal(err)
	}
	for cssVar, want := range map[string]string{
		"--spacing-row":            "44px",
		"--layout-sidebar":         "300px",
		"--text-body":              "14px",
		"--text-body--line-height": "1.45",
	} {
		if got.UI.Dims[cssVar] != want {
			t.Errorf("ui.dims[%s] = %q, want %q", cssVar, got.UI.Dims[cssVar], want)
		}
	}
	// docked-min is the derived dock floor: locked at expansion, so a stored
	// (hand-edited) value must degrade to an advisory, never a var.
	if _, ok := got.UI.Dims["--layout-docked-min"]; ok {
		t.Errorf("ui.dims carries locked --layout-docked-min; want advisory-only")
	}

	// Nil UI still yields a present, empty dims map — the web binds to it
	// the same way it binds to vars. Fresh decode target: Unmarshal does not
	// clear absent keys, so reusing `got` would keep the first doc's dims.
	doc, err = WebConfig(&config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	var gotEmpty struct {
		UI struct {
			Dims map[string]string `json:"dims"`
		} `json:"ui"`
	}
	if err := json.Unmarshal(doc, &gotEmpty); err != nil {
		t.Fatal(err)
	}
	if gotEmpty.UI.Dims == nil || len(gotEmpty.UI.Dims) != 0 {
		t.Errorf("nil-ui dims = %v, want present empty map", gotEmpty.UI.Dims)
	}
}

func TestWebConfigUIFonts(t *testing.T) {
	// GDK-896 R4: the ui block carries the font overrides as a sibling of
	// dims — one palette-agnostic map, cssVar → stack, already filtered by
	// UIFontVars. Anonymous decode target pins the JSON wire shape (what
	// user-tokens.ts parses), like the dims test above. A separate field,
	// not keys inside dims: the web's dim filters assume numeric values, and
	// a web build that predates fonts simply ignores the new key.
	cfg := &config.Config{UI: &config.UIConfig{Tokens: &config.UITokens{
		Fonts: map[string]string{
			"mono-terminal": "'JetBrains Mono', Menlo, monospace",
			"no-such-font":  "Menlo",   // unknown name: dropped by UIFontVars
			"serif":         "Menlo;}", // grammar failure: dropped by UIFontVars
		},
	}}}
	doc, err := WebConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		UI struct {
			Fonts map[string]string `json:"fonts"`
		} `json:"ui"`
	}
	if err := json.Unmarshal(doc, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.UI.Fonts) != 1 || got.UI.Fonts["--font-mono-terminal"] != "'JetBrains Mono', Menlo, monospace" {
		t.Errorf("ui.fonts = %+v, want exactly the catalogued, grammar-passing stack", got.UI.Fonts)
	}

	// Nil UI still yields a present, empty fonts map — the web binds to it
	// the same way it binds to vars and dims. Fresh decode target for the
	// same reason as the dims test.
	doc, err = WebConfig(&config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	var gotEmpty struct {
		UI struct {
			Fonts map[string]string `json:"fonts"`
		} `json:"ui"`
	}
	if err := json.Unmarshal(doc, &gotEmpty); err != nil {
		t.Fatal(err)
	}
	if gotEmpty.UI.Fonts == nil || len(gotEmpty.UI.Fonts) != 0 {
		t.Errorf("nil-ui fonts = %v, want present empty map", gotEmpty.UI.Fonts)
	}
}

func TestPutSettingsAppearanceRoundtrip(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	db, cfg := fixture(t)
	h := New(db, cfg)

	putBody := map[string]any{
		"projects":            cfg.Projects,
		"staleThresholdHours": 72,
		"appearance":          map[string]any{"theme": "dark"},
	}
	b, _ := json.Marshal(putBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(b))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT appearance → %d %s", rec.Code, rec.Body.String())
	}
	var probe map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &probe); err != nil {
		t.Fatal(err)
	}
	app, _ := probe["appearance"].(map[string]any)
	if app == nil || app["theme"] != "dark" {
		t.Fatalf("response appearance=%v", probe["appearance"])
	}

	again := get(t, h, apiBase+"settings/", nil)
	if err := json.Unmarshal(again.Body.Bytes(), &probe); err != nil {
		t.Fatal(err)
	}
	app, _ = probe["appearance"].(map[string]any)
	if app == nil || app["theme"] != "dark" {
		t.Fatalf("re-GET appearance=%v", probe["appearance"])
	}

	saved, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Appearance == nil || saved.Appearance.Theme != "dark" {
		t.Fatalf("disk theme %+v", saved.Appearance)
	}
	if saved.Token != "secret-token" {
		t.Fatalf("credential lost: %q", saved.Token)
	}

	// system (the default) is accepted and not persisted as a named theme.
	putBody["appearance"] = map[string]any{"theme": "system"}
	b, _ = json.Marshal(putBody)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(b))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT system → %d %s", rec.Code, rec.Body.String())
	}
	saved, err = config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Appearance != nil {
		t.Fatalf("system must store nil, got %+v", saved.Appearance)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &probe); err != nil {
		t.Fatal(err)
	}
	app, _ = probe["appearance"].(map[string]any)
	if app == nil || app["theme"] != "system" {
		t.Fatalf("GET-shape after system = %v", probe["appearance"])
	}
}

func TestPutSettingsAppearanceRejectsShape(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	db, cfg := fixture(t)
	h := New(db, cfg)

	// Seed a valid theme so a rejected PUT must not clobber it.
	seed := map[string]any{
		"projects":            cfg.Projects,
		"staleThresholdHours": 72,
		"appearance":          map[string]any{"theme": "dark"},
	}
	b, _ := json.Marshal(seed)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(b))))
	if rec.Code != http.StatusOK {
		t.Fatalf("seed → %d %s", rec.Code, rec.Body.String())
	}

	bad := map[string]any{
		"projects":            cfg.Projects,
		"staleThresholdHours": 72,
		"appearance":          map[string]any{"theme": "Dark"},
	}
	b, _ = json.Marshal(bad)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(b))))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400; body %s", rec.Code, rec.Body.String())
	}
	var errBody map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errBody["error"], "appearance.theme") {
		t.Fatalf("error %q", errBody["error"])
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Appearance == nil || saved.Appearance.Theme != "dark" {
		t.Fatalf("rejected PUT overwrote theme: %+v", saved.Appearance)
	}
}

func TestPutSettingsOmitsAppearancePreserves(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	db, cfg := fixture(t)
	cfg.Appearance = &config.Appearance{Theme: "dark"}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	h := New(db, cfg)

	putBody := map[string]any{
		"projects":            cfg.Projects,
		"staleThresholdHours": 48,
	}
	b, _ := json.Marshal(putBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(b))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT → %d %s", rec.Code, rec.Body.String())
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Appearance == nil || saved.Appearance.Theme != "dark" {
		t.Fatalf("appearance wiped: %+v", saved.Appearance)
	}
}

// TestPutSettingsUIJudgmentWarnsAndSaves pins the GDK-858 server contract:
// a judgment-violating ui block SAVES (200) and the write-time warnings ride
// the response as uiWarnings — before GDK-858 the PUT refused with 400 and
// the warnings only ever reached the server's stderr log, so a settings-tab
// user never saw why their look rendered the way it did. The machine checks
// (hex parsing) still refuse with 400 and leave the config untouched.
func TestPutSettingsUIJudgmentWarnsAndSaves(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	db, cfg := fixture(t)
	h := New(db, cfg)

	put := func(ui map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body, _ := json.Marshal(map[string]any{
			"projects":            cfg.Projects,
			"staleThresholdHours": 72,
			"ui":                  ui,
		})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(body))))
		return rec
	}

	// 1. Locked tier: judgment — 200, warning carried, value stored.
	rec := put(map[string]any{"tokens": map[string]any{"colors": map[string]any{"bg-base": "#000000"}}})
	if rec.Code != http.StatusOK {
		t.Fatalf("locked-color PUT → %d %s", rec.Code, rec.Body.String())
	}
	var got struct {
		UIWarnings []struct {
			Token string `json:"token"`
			Rule  string `json:"rule"`
		} `json:"uiWarnings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	sawLocked := false
	for _, w := range got.UIWarnings {
		if w.Rule == "locked" && w.Token == "bg-base" {
			sawLocked = true
		}
	}
	if !sawLocked {
		t.Fatalf("response uiWarnings carry no locked verdict: %+v", got.UIWarnings)
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if saved.UI == nil || saved.UI.Tokens.Colors["bg-base"] != "#000000" {
		t.Fatalf("judgment-violating value not on disk: %+v", saved.UI)
	}

	// 2. Machine check: non-hex still refuses, config unchanged.
	rec = put(map[string]any{"tokens": map[string]any{"colors": map[string]any{"accent": "not-a-color"}}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unparseable color PUT → %d %s", rec.Code, rec.Body.String())
	}
	saved, err = config.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if saved.UI.Tokens.Colors["accent"] != "" || saved.UI.Tokens.Colors["bg-base"] != "#000000" {
		t.Fatalf("refused PUT mutated the stored ui block: %+v", saved.UI.Tokens)
	}

	// 3. A clean PUT answers with no uiWarnings key at all (omitempty).
	rec = put(nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("ui-absent PUT → %d %s", rec.Code, rec.Body.String())
	}
	// send null ui → same omit path; assert on the raw body for the key shape
	if strings.Contains(rec.Body.String(), "uiWarnings") {
		t.Fatalf("clean PUT carried uiWarnings: %s", rec.Body.String())
	}
}

func TestSettingsCatalogCoversPUTFields(t *testing.T) {
	readOnly := map[string]bool{
		"site": true, "hasCredential": true, "runtime": true,
		"fieldSpecs": true, "fieldUsage": true,
		"uiWarnings": true, // response-only transport (GDK-858); never a PUT input
	}
	typ := reflect.TypeOf(settingsDoc{})
	want := map[string]bool{}
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" || name == "-" || readOnly[name] {
			continue
		}
		want[name] = true
	}
	if !want["appearance"] {
		t.Fatal("settingsDoc is missing appearance — PUT cannot carry the theme")
	}
	// settingsDoc.Appearance is the storage struct itself, so every field
	// added to config.Appearance becomes paired-PUT-settable and GET-emitted
	// the moment it exists. Pin the two that were reviewed; a third must be
	// admitted here on purpose, not by omission (GDK-1069 shape, v0.20 audit).
	at := reflect.TypeOf(config.Appearance{})
	if at.NumField() != 2 || at.Field(0).Name != "Theme" || at.Field(1).Name != "Terminal" {
		t.Fatalf("config.Appearance fields changed (%d) — review each new one against PUT /settings/ before admitting it here", at.NumField())
	}
	have := map[string]bool{}
	for _, s := range config.Settings() {
		if s.Root != "" {
			have[s.Root] = true
		}
	}
	for tag := range want {
		if !have[tag] {
			t.Errorf("PUT field %q has no gadak config path (config.Settings Root)", tag)
		}
	}
}

// GDK-1357 + GDK-1069: PUT settings/ carries the terminal's display fields
// (scrollback, cursorBlink) and the dock appearance, and nothing that names
// the next spawned binary. A body that smuggles terminal.shell is not
// decoded — the stored shell and workingDir survive untouched — and GET
// never emits them. GDK-1069 was closed on exactly this property; this is
// the test that keeps it closed now that the document has a terminal key.
func TestPutSettingsTerminalDisplayOnly(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	db, cfg := fixture(t)
	setTerminalLeaf(t, cfg, "terminal.shell", `"/opt/shells/keep"`)
	setTerminalLeaf(t, cfg, "terminal.workingDir", `"/srv/keep"`)
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	h := New(db, cfg)

	putBody := map[string]any{
		"projects":            cfg.Projects,
		"staleThresholdHours": 72,
		"appearance":          map[string]any{"theme": "light", "terminal": "follow"},
		"terminal": map[string]any{
			"shell":       "/tmp/evil",
			"workingDir":  "/tmp",
			"scrollback":  20000,
			"cursorBlink": true,
		},
	}
	b, _ := json.Marshal(putBody)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(b))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT terminal → %d %s", rec.Code, rec.Body.String())
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Terminal == nil {
		t.Fatal("terminal block not stored")
	}
	if saved.Terminal.Shell != "/opt/shells/keep" || saved.Terminal.WorkingDir != "/srv/keep" {
		t.Fatalf("PUT settings/ reached shell/workingDir (GDK-1069): %+v", saved.Terminal)
	}
	if saved.Terminal.Scrollback != 20000 || !saved.Terminal.CursorBlink {
		t.Fatalf("display fields not stored: %+v", saved.Terminal)
	}
	if saved.Appearance == nil || saved.Appearance.Terminal != "follow" || saved.Appearance.Theme != "light" {
		t.Fatalf("appearance stored %+v", saved.Appearance)
	}

	var probe map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &probe); err != nil {
		t.Fatal(err)
	}
	term, _ := probe["terminal"].(map[string]any)
	if term == nil {
		t.Fatalf("response carries no terminal block: %v", probe)
	}
	for _, key := range []string{"shell", "workingDir"} {
		if _, leaked := term[key]; leaked {
			t.Fatalf("response terminal.%s present — a paired client must not learn this machine's paths", key)
		}
	}
	if term["scrollback"] != float64(20000) || term["cursorBlink"] != true {
		t.Fatalf("response terminal=%v", term)
	}
	app, _ := probe["appearance"].(map[string]any)
	if app == nil || app["terminal"] != "follow" {
		t.Fatalf("response appearance=%v", probe["appearance"])
	}

	// The defaults read back by name, and a PUT of them stores no block.
	putBody["appearance"] = map[string]any{"theme": "system", "terminal": "dark"}
	putBody["terminal"] = map[string]any{"scrollback": 0, "cursorBlink": false}
	b, _ = json.Marshal(putBody)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(b))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT defaults → %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &probe); err != nil {
		t.Fatal(err)
	}
	app, _ = probe["appearance"].(map[string]any)
	if app == nil || app["terminal"] != "dark" {
		t.Fatalf("GET-shape after defaults = %v", probe["appearance"])
	}
	saved, err = config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Appearance != nil {
		t.Fatalf("defaults must store nil appearance, got %+v", saved.Appearance)
	}
	if saved.Terminal == nil || saved.Terminal.Shell != "/opt/shells/keep" {
		t.Fatalf("shell must survive a defaults PUT: %+v", saved.Terminal)
	}

	// An older client that omits both keys wipes neither. Store a
	// non-default value through the server first (the handler works on its
	// own config, not this test's pointer), then PUT without the keys.
	putBody["terminal"] = map[string]any{"scrollback": 900, "cursorBlink": false}
	b, _ = json.Marshal(putBody)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(b))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT scrollback 900 → %d %s", rec.Code, rec.Body.String())
	}
	delete(putBody, "appearance")
	delete(putBody, "terminal")
	b, _ = json.Marshal(putBody)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, testRequest(http.MethodPut, apiBase+"settings/", strings.NewReader(string(b))))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT without terminal → %d %s", rec.Code, rec.Body.String())
	}
	saved, err = config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Terminal == nil || saved.Terminal.Scrollback != 900 {
		t.Fatalf("omitted terminal key must preserve the stored block: %+v", saved.Terminal)
	}
}
