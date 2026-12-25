package server

// First-run onboarding: the three calls that let a browser finish setup without
// the CLI — connect a verified credential (including the site, which `PUT
// credential/` expects to already exist), list the site's projects to pick from,
// and run the first full sync while watching it progress.
//
// Same trust model as the rest of this package: a loopback-only local tool with
// no authentication. The token arrives once on connect and never appears in a
// response, a log line or the progress document.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/originbind"
	"github.com/midagedev/gadak/internal/store"
	"github.com/midagedev/gadak/internal/sync"
)

// maxProjects caps the picker list. A site with more projects than this is one
// where typing keys in settings beats scrolling a checkbox list.
const maxProjects = 500

/* ── step 1: connect ── */

type connectDoc struct {
	Site           string `json:"site"`
	JiraEmail      string `json:"jira_email"`
	APIToken       string `json:"api_token"`
	TokenExpiresAt string `json:"token_expires_at"`
	ReplaceBuiltIn bool   `json:"replace_standalone"`
	// Server is a self-hosted Jira (Server / Data Center): a base URL and a
	// personal access token, no email (GDK-1828).
	Server bool `json:"server"`
}

// handleConnect verifies the credential against Jira /myself before storing it,
// and is the only endpoint that writes cfg.Site: onboarding is where the site is
// first known, and `PUT credential/` refuses to run without it.
func (s *server) handleConnect(w http.ResponseWriter, r *http.Request) {
	var in connectDoc
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		fail(w, http.StatusBadRequest, "invalid_body")
		return
	}
	site := normalizeSite(in.Site)
	email, token := strings.TrimSpace(in.JiraEmail), strings.TrimSpace(in.APIToken)
	if in.Server {
		site, email = originbind.ServerBase(in.Site), ""
	}
	if site == "" {
		fail(w, http.StatusBadRequest, "site_required")
		return
	}
	if in.Server && token == "" {
		fail(w, http.StatusBadRequest, "token_required")
		return
	}
	if !in.Server && (email == "" || token == "") {
		fail(w, http.StatusBadRequest, "email_and_token_required")
		return
	}
	// Refuse before /myself: a built-in workspace that holds local issues
	// must not send the pasted token anywhere, and must not write it to disk.
	if err := originbind.RefuseReplace(s.config(), in.ReplaceBuiltIn); err != nil {
		var refused *originbind.ReplaceRefusedError
		if errors.As(err, &refused) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":   originbind.ErrCodeReplaceRefused,
				"issues":  refused.Issues,
				"persist": refused.Persist,
			})
			return
		}
		serverError(w, r, err)
		return
	}
	if in.Server {
		site = originbind.SettleServerBase(r.Context(), site)
	}
	if err := originbind.RefuseSiteRebind(s.config(), site); err != nil {
		var bound *originbind.SiteBoundError
		if errors.As(err, &bound) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": bound.Error()})
			return
		}
		serverError(w, r, err)
		return
	}
	client, want := origin.Connected(site, email, token), config.OriginJira
	if in.Server {
		client, want = origin.ConnectedServer(site, token), config.OriginJiraServer
	}
	me, err := client.Myself(r.Context())
	// The wrong kind of Jira answers a good token with a 401, so ask which one
	// it is before blaming the credential. Same check as `gadak init`.
	if err == nil || errors.Is(err, jira.ErrAuth) {
		if got, derr := origin.ProbeDeployment(r.Context(), site, email, token); derr == nil && got != want {
			fail(w, http.StatusConflict, deploymentMismatchCode(got))
			return
		}
	}
	if err != nil {
		if errors.Is(err, jira.ErrAuth) {
			if in.Server {
				fail(w, http.StatusUnauthorized, "credential_rejected_server")
				return
			}
			fail(w, http.StatusUnauthorized, rejectedCredentialCode(token))
			return
		}
		failJira(w, r, s.config(), err)
		return
	}
	verifiedAt := store.Now()
	// Asked before the old origin's rows go: nothing may be dropped for a
	// request that is going to be refused.
	if err := (&config.Config{}).ApplyTokenExpiry(in.TokenExpiresAt, verifiedAt); err != nil {
		fail(w, http.StatusBadRequest, "invalid_token_expires")
		return
	}
	wasBuiltIn := s.config().HasBuiltInOrigin()
	if wasBuiltIn {
		reset, err := originbind.DropBuiltInProjection(nil, s.db)
		if err != nil {
			serverError(w, r, err)
			return
		}
		// The response is the credential document, so this is the only place
		// the count can be said. Worth saying: "my feed emptied after
		// connecting" is otherwise unanswerable after the fact.
		if line := reset.String(); line != "" {
			log.Printf("onboarding: %s", line)
		}
	}
	next, err := s.cfg.Update(func(next *config.Config) error {
		next.Site, next.Email, next.Token = site, email, token
		next.TokenOwner, next.TokenVerifiedAt = me.DisplayName, verifiedAt
		next.AccountID = me.ID()
		originbind.ClearBuiltIn(next)
		if in.Server {
			next.Kind = config.OriginJiraServer
		}
		if wasBuiltIn {
			next.Confluence = nil
		}
		return next.ApplyTokenExpiry(in.TokenExpiresAt, verifiedAt)
	})
	if err != nil {
		serverError(w, r, err)
		return
	}
	// Same credential document the settings UI reads — never the token itself.
	writeJSON(w, http.StatusOK, credential(next))
}

// deploymentMismatchCode names the door the person should have used.
func deploymentMismatchCode(got string) string {
	if got == config.OriginJiraServer {
		return "site_is_server"
	}
	return "site_is_cloud"
}

// orgKeyPrefix is the organization API key Atlassian issues from
// admin.atlassian.com. Those keys authenticate against organization admin APIs
// only and 401 against every product endpoint (docs/project/STATE_OF_PLAY.md,
// "hard-won knowledge" #1); the same prefix is what internal/secretscan keys on.
const orgKeyPrefix = "ATCTT"

// rejectedCredentialCode names the token trap behind a 401 when the pasted
// token gives it away, so the client can say which mistake this is instead of
// listing every one of them.
//
// Only the organization key is recognisable here. The other trap at this
// moment is a *scoped* token ("Create API token with scopes"), which is issued
// for api.atlassian.com/ex/{product}/{cloudId} and cannot Basic-auth against a
// site URL — but nothing in this repository documents a prefix that separates a
// scoped token from a classic one, and the 401 body that might is dropped at
// the internal/atlhttp boundary (atlhttp.Do turns 401/403 into a bodyless
// AuthError). So a scoped token and a mistyped one share the generic code and
// the copy behind it names both, rather than a prefix rule being invented here.
//
// Classification happens only after Jira has already rejected the credential:
// a prefix is a hint about a live service, not a right to refuse a token this
// build has never sent. The token is read, never returned, logged, or embedded
// in the code — the result is one of two constants.
func rejectedCredentialCode(token string) string {
	if strings.HasPrefix(token, orgKeyPrefix) {
		return "credential_rejected_org_key"
	}
	return "credential_rejected"
}

// normalizeSite accepts what people paste: with or without a scheme, with or
// without a trailing slash. Anything that is not a plain host URL is rejected by
// returning "", which the caller answers as site_required.
func normalizeSite(raw string) string {
	return originbind.CanonicalSite(raw)
}

/* ── step 1, the other front door: no tracker ── */

// builtInInitDoc is the POST onboarding/standalone body. `{}` seeds the
// default STD project; "projects" narrows the mirror to the given keys,
// parsed by the same function the CLI flag uses (originbind.ParseProjectKeys).
type builtInInitDoc struct {
	Projects string `json:"projects"`
}

// handleBuiltInInit is the GUI equivalent of `gadak init --standalone`:
// one click on an empty home seeds the STD project, the default issue type
// and the LOC wiki space, then serves the result — the seeding core is
// shared (originbind.SeedBuiltIn), so the CLI and this verb cannot
// diverge. The response is minimal on purpose: the client refetches
// config.json, which already carries workspace_kind and projects.
//
// A credentialed workspace is refused (409): a workspace is bound to one
// origin, and switching origin is a new workspace, not a settings edit. The
// CLI verb stays the explicit conversion path. A workspace that is already
// built-in is idempotent (CLI precedent: "already built-in"), so a
// retried click after a lost response is safe.
func (s *server) handleBuiltInInit(w http.ResponseWriter, r *http.Request) {
	var in builtInInitDoc
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		fail(w, http.StatusBadRequest, "invalid_body")
		return
	}
	cur := s.config()
	if !cur.HasBuiltInOrigin() && cur.HasCredential() {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "workspace_connected",
			"site":  cur.Site,
		})
		return
	}
	// The mirror session hands the seed this server's already-open store.
	// The release is a no-op: the handle is process-owned and must outlive
	// the fill (the CLI opens and closes its own — see init.go).
	sess := func() (*store.DB, func() error, error) {
		return s.db, func() error { return nil }, nil
	}
	var fillErr error
	next, err := s.cfg.Do(func(next *config.Config) error {
		var err error
		fillErr, err = originbind.SeedBuiltIn(next, in.Projects, nil, sess)
		if err != nil {
			return err
		}
		// The default body {} leaves Projects empty (CLI parity). That is no
		// longer a write blocker: the REST create gate and the CLI pre-check
		// share one owner, Config.ProjectMirrored, which reads an empty list as
		// "no explicit scope" (GDK-467 semantics; REST's deny-all reading of the
		// same empty list was the GDK-1034 defect). Scope this workspace to the
		// project the seed just created anyway — cfg.Projects is the createmeta
		// scope (write.go) and the sole-project default, so the GUI door starts
		// narrowed to its own project.
		if len(next.Projects) > 0 || next.DefaultProject == "" {
			return nil
		}
		return next.Update(func(c *config.Config) error {
			c.Projects = []string{c.DefaultProject}
			return nil
		})
	})
	if err != nil {
		serverError(w, r, err)
		return
	}
	if fillErr != nil {
		// Warning-class, the contract that moved with the core: the
		// workspace exists and writes already work; the next sync fills
		// what this pass could not. No token can appear in fillErr —
		// built-in origin errors never carry one.
		log.Printf("onboarding built-in: could not fill the mirror yet: %v", fillErr)
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"workspace_kind":  config.KindStandalone,
		"default_project": next.DefaultProject,
	})
}

/* ── step 2: project picker ── */

func (s *server) handleAvailableProjects(w http.ResponseWriter, r *http.Request) {
	c, _, ok := s.client(w)
	if !ok {
		return
	}
	list, truncated, err := c.Projects(r.Context(), maxProjects)
	if err != nil {
		failJira(w, r, s.config(), err)
		return
	}
	if list == nil {
		list = []jira.Project{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": list, "truncated": truncated})
}

/* ── step 3: first sync ── */

// progressDoc is the polled document. It carries counters only: no site, no
// email, nothing derived from the token.
type progressDoc struct {
	Running bool   `json:"running"`
	Phase   string `json:"phase"` // idle | syncing | done | error
	Fetched int    `json:"fetched"`
	Changed int    `json:"changed"`
	Deleted int    `json:"deleted"`
	Done    bool   `json:"done"`
	// Error is the failure text for the user. Jira's own message is safe here —
	// the client never sends the token in a URL or a body Jira echoes back.
	Error string `json:"error"`
	// ErrorCode is the machine-readable classification of Error, present only
	// when the failure means the stored credential was rejected:
	// "credential_rejected", the same code the write path answers 409 with.
	// Every other failure — transport (500, timeout, DNS), or a wiki-only
	// failure after the Jira pass succeeded — leaves it absent, so clients key
	// recovery affordances on this field and never on the Error prose.
	ErrorCode  string `json:"error_code,omitempty"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at"`
}

// mirrorActivity is any sync pass in this process — the one-shot job and the
// background watch loop both report here. progressDoc stays what it always
// was: the one-shot job's own lifecycle, which the client's start/poll flow
// depends on. A caller asking "is the mirror moving right now" needs this one.
type mirrorActivity struct {
	Running   bool   `json:"running"`
	Source    string `json:"source"`  // issues | documents | "" when idle
	Fetched   int    `json:"fetched"` // running total for the CURRENT source's pass
	Changed   int    `json:"changed"`
	StartedAt string `json:"started_at"`
}

// progressResponse is GET/POST sync progress: the one-shot job fields plus the
// activity slot for this server instance. Existing field meanings are unchanged.
// first_sync is the mirror-owned fact (GDK-1677) — unlike activity it survives
// the process that started the sync, so a CLI-started first sync shows here.
type progressResponse struct {
	progressDoc
	Activity  mirrorActivity     `json:"activity"`
	FirstSync *sync.FirstSyncDoc `json:"first_sync,omitempty"`
}

// startSyncBody is optional. Empty body keeps the historical full-sync default
// (onboarding first run). Daily "Sync now" sends {"mode":"incremental"}.
type startSyncBody struct {
	Mode string `json:"mode"` // "full" | "incremental"; default "full"
}

func (s *server) handleStartSync(w http.ResponseWriter, r *http.Request) {
	// Empty projects is a valid scope now: every project the account can see.
	cfg := s.config()
	if !cfg.HasCredential() {
		fail(w, http.StatusBadRequest, "credential_required")
		return
	}

	full := true
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<10))
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid_body")
		return
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		var in startSyncBody
		if err := json.Unmarshal(raw, &in); err != nil {
			fail(w, http.StatusBadRequest, "invalid_body")
			return
		}
		switch strings.ToLower(strings.TrimSpace(in.Mode)) {
		case "", "full":
			full = true
		case "incremental":
			full = false
		default:
			fail(w, http.StatusBadRequest, "invalid_mode")
			return
		}
	}

	if cfg.SyncFrozen() {
		fail(w, http.StatusConflict, "workspace_frozen")
		return
	}
	if !s.startSyncJob(cfg, full) {
		fail(w, http.StatusConflict, "sync_in_progress")
		return
	}
	writeJSON(w, http.StatusAccepted, s.syncProgressResponse())
}

// startSyncJob begins a background sync unless one is already running or
// the workspace is frozen (GDK-181). Returns false when a run was already
// in progress or the workspace refuses pulls.
func (s *server) startSyncJob(cfg *config.Config, full bool) bool {
	if cfg != nil && cfg.SyncFrozen() {
		return false
	}
	if s.syncKick != nil {
		return s.syncKick(cfg, full)
	}
	s.syncMu.Lock()
	if s.jobsCtx != nil && s.jobsCtx.Err() != nil {
		s.syncMu.Unlock()
		return false
	}
	if s.syncJob.Running || s.activity.Running {
		s.syncMu.Unlock()
		return false
	}
	s.syncJob = progressDoc{Running: true, Phase: "syncing", StartedAt: store.Now()}
	s.jobsWG.Add(1)
	s.syncMu.Unlock()

	// The request is answered immediately, so the run cannot hang off r.Context().
	// Lifetime is the server's jobsCtx: Shutdown cancels it and waits (GDK-270).
	ctx := s.jobsCtx
	if ctx == nil {
		ctx = context.Background()
	}
	// Its own copy: a full sync writes the fields it discovers into the Config
	// it was given, and this one is shared with every request.
	own := *cfg
	go func() {
		defer s.jobsWG.Done()
		s.runSyncJob(ctx, &own, full)
	}()
	return true
}

// wantFull is full, except for a source whose first fill was cut off: the
// onboarding's retry button asks for a full sync, and reading everything again
// would throw away what the first try already stored (GDK-2140).
func (s *server) wantFull(ctx context.Context, sourceID string, full bool) bool {
	st, err := s.db.SyncState(ctx, sourceID)
	if err != nil || st.LastFullSyncAt != nil {
		return full
	}
	begun, err := s.db.FillResume(ctx, sourceID)
	return full && (err != nil || begun == "")
}

func (s *server) runSyncJob(ctx context.Context, cfg *config.Config, full bool) {
	// Always close activity when the job finishes (success, Jira fail, panic).
	defer s.reportActivityPhase(sync.PhaseIdle)

	s.reportActivityPhase(sync.PhaseIssues)
	res, err := sync.Run(ctx, cfg, s.db, sync.Options{
		Full: s.wantFull(ctx, sync.SourceID, full),
		Progress: func(fetched, changed int) {
			s.syncMu.Lock()
			s.syncJob.Fetched, s.syncJob.Changed = fetched, changed
			if s.activity.Running {
				s.activity.Fetched, s.activity.Changed = fetched, changed
			}
			s.syncMu.Unlock()
		},
	})
	fetched, changed, deleted := res.Fetched, res.Changed, res.Deleted
	jobErr := err
	jiraOK := err == nil
	// Linear is best-effort like Watch (fatal: false). Only after Jira
	// succeeds: a Jira auth failure ends Watch before Linear runs too.
	if jiraOK && cfg != nil && cfg.Linear != nil {
		jiraFetched, jiraChanged := fetched, changed
		lres, lerr := sync.RunLinear(ctx, cfg, s.db, sync.Options{
			Full:         s.wantFull(ctx, sync.LinearSourceID, full),
			LinearClient: s.syncLinear,
			Progress: func(f, c int) {
				s.syncMu.Lock()
				s.syncJob.Fetched = jiraFetched + f
				s.syncJob.Changed = jiraChanged + c
				if s.activity.Running {
					s.activity.Fetched, s.activity.Changed = f, c
				}
				s.syncMu.Unlock()
			},
		})
		fetched += lres.Fetched
		changed += lres.Changed
		deleted += lres.Deleted
		if lerr != nil {
			jobErr = lerr
		}
	}
	// Confluence is best-effort: a failure must not block Jira (same policy as
	// sync.Watch). Only run after Jira succeeds; leave its error on the job so
	// the UI can surface a partial failure without treating the whole job as a
	// hard fail when Jira completed.
	if jiraOK && cfg != nil && cfg.Confluence != nil {
		// Job counters stay the sum of both sources; activity is per-source.
		jiraFetched, jiraChanged := fetched, changed
		s.reportActivityPhase(sync.PhaseDocuments)
		cres, cerr := sync.RunConfluence(ctx, cfg, s.db, sync.Options{
			Full: s.wantFull(ctx, sync.ConfluenceSourceID, full),
			Progress: func(f, c int) {
				s.syncMu.Lock()
				s.syncJob.Fetched = jiraFetched + f
				s.syncJob.Changed = jiraChanged + c
				if s.activity.Running {
					s.activity.Fetched, s.activity.Changed = f, c
				}
				s.syncMu.Unlock()
			},
		})
		fetched += cres.Fetched
		changed += cres.Changed
		deleted += cres.Deleted
		if cerr != nil {
			jobErr = cerr
		}
	}

	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	s.syncJob.Running = false
	s.syncJob.FinishedAt = store.Now()
	s.syncJob.Fetched, s.syncJob.Changed, s.syncJob.Deleted = fetched, changed, deleted
	if err != nil {
		// Jira failed: hard error. sync.Run keeps the token out of its errors.
		s.syncJob.Phase, s.syncJob.Error = "error", err.Error()
		// One owner decides "this failure means the credential is dead" —
		// sync.IsRejectedCredential — and this is the only place its answer
		// reaches the wire, as a code the client can act on.
		if sync.IsRejectedCredential(err) {
			s.syncJob.ErrorCode = "credential_rejected"
		}
		return
	}
	// Jira succeeded. Confluence failure is recorded on Error but the job is
	// still done — counters include both sources. Deliberately no ErrorCode
	// here, even for a wiki 401: the Jira pass authenticated with the same
	// token moments earlier, so a wiki-only rejection is a product permission
	// gap, not a dead credential (the same split Watch makes — Jira rejection
	// fatal, wiki rejection not). Telling the user to replace a working token
	// is the failure mode ErrorCode exists to avoid.
	s.syncJob.Phase, s.syncJob.Done = "done", true
	if jobErr != nil {
		s.syncJob.Error = jobErr.Error()
	}
}

func (s *server) handleSyncProgress(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.syncProgressResponse())
}

// SyncActivityHooks returns the Phase and Progress callbacks a background
// watch loop should report through, so the UI can say what the mirror is
// fetching and how far along. Safe for concurrent use; nil Handler returns
// nil funcs (callers pass them straight into sync.Options).
func (h *Handler) SyncActivityHooks() (phase func(string), progress func(fetched, changed int)) {
	if h == nil {
		return nil, nil
	}
	return h.s.reportActivityPhase, h.s.reportActivityProgress
}

// reportActivityPhase opens or closes this server's activity slot.
// source "" ends the activity; any other value starts a new pass (counters reset).
func (s *server) reportActivityPhase(source string) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	if source == sync.PhaseIdle {
		s.activity = mirrorActivity{}
		return
	}
	s.activity = mirrorActivity{
		Running:   true,
		Source:    source,
		StartedAt: store.Now(),
	}
}

// reportActivityProgress updates counters for the current activity pass.
// Ignored when nothing is in flight.
func (s *server) reportActivityProgress(fetched, changed int) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	if !s.activity.Running {
		return
	}
	s.activity.Fetched, s.activity.Changed = fetched, changed
}

// handleSyncRuns lists recent meaningful sync runs, newest first. Backs the
// history popover. last_checked_at is sources.synced_at for this source — the
// same origin sync_health reads — so a no-op tick that never writes a run
// still has a timestamp the popover can show (GDK-486). It is omitted when
// the source has never been checked.
//
// ?source= selects which connector's history to return: "jira", "linear" or
// "confluence" (the wiki). Absent is the workspace's main issue source; anything
// else is 400 invalid_source. The response echoes source so clients can tell rows
// apart without reading store.SyncRun (which has no source field).
func (s *server) handleSyncRuns(w http.ResponseWriter, r *http.Request) {
	src := strings.TrimSpace(r.URL.Query().Get("source"))
	switch src {
	case "":
		src = s.issueSources(r.Context())[0]
	case sync.SourceID, sync.LinearSourceID, sync.ConfluenceSourceID:
	default:
		fail(w, http.StatusBadRequest, "invalid_source")
		return
	}
	runs, err := s.db.SyncRuns(r.Context(), src, 20)
	if err != nil {
		serverError(w, r, err)
		return
	}
	if runs == nil {
		runs = []store.SyncRun{}
	}
	out := map[string]any{"runs": runs, "source": src}
	st, err := s.db.SyncState(r.Context(), src)
	if err != nil {
		serverError(w, r, err)
		return
	}
	if at := s.sourceHealth(src, sourceLabel(src), st).SyncedAt; at != nil {
		out["last_checked_at"] = *at
	}
	writeJSON(w, http.StatusOK, out)
}

// syncProgressResponse is the polled document: one-shot job fields plus
// activity. first_sync is read from the store before the lock is taken — the
// db read must not serialize against the job fields it does not share.
func (s *server) syncProgressResponse() progressResponse {
	first := sync.FirstSync(context.Background(), s.db, s.config())
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	doc := s.syncJob
	if doc.Phase == "" {
		doc.Phase = "idle"
	}
	return progressResponse{progressDoc: doc, Activity: s.activity, FirstSync: first}
}
