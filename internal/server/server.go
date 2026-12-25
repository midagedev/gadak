// Package server is the loopback HTTP mux for the web UI and the API
// (specs/000-product/contracts/api.md). Reads are assembled from the SQLite
// mirror. Write-through endpoints call Jira and re-read the issue into the
// mirror. Credentials are needed for those writes and for fetching attachment
// bytes that are not already on disk.
//
// Authentication is by Host, not by session. A loopback (or *.localhost)
// request is the CLI user and passes unauthenticated by construction
// (decision 0003) — that surface stays byte-identical. A DNS-named or
// otherwise non-loopback Host is the shape `tailscale serve` and
// `--allow-remote` forward, and it meets a pairing token at one of three
// gates, each answering 401 pairing_rejected / 403 scope_rejected |
// forbidden_host on its own inputs and scope door:
//
//   - mirrorGate (mirror_gate.go)      — the mirror REST, serve scope
//   - the origin passthrough (origin_rest.go) — origin scope
//   - the terminal gate (terminal.go)  — terminal scope; a serve token can
//     never reach a shell (GDK-863)
//
// So a remote Host without a valid scoped token DOES get 401/403 here; only
// the loopback surface has nothing to authenticate. A new remote-reachable
// route inherits no gate for free — it is closed until it names its scope
// (serveScopeAdmits is default-closed; TestServeScopeIsDefaultClosed).
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/midagedev/gadak/internal/attachcache"
	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/linear"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/store"
	"github.com/midagedev/gadak/internal/term"
)

// Base paths, mirrored in the config document the UI boots from. They are part
// of the contract: the client validates attachment URLs against apiBase.
const (
	apiBase  = "/api/v1/issues/"
	authBase = "/api/v1/auth/"
	dashBase = "/api/v1/dashboards/"
	// viewerBase is the viewer-identity read (GDK-1966): who the loopback
	// proxy attests is asking. Deliberately outside apiBase/authBase/
	// dashBase so the mirror gate's serve-scope ladder does not apply — the
	// route answers identity, not authority, and says "none" rather than
	// demanding anything.
	viewerBase = "/api/v1/viewer/"
)

type server struct {
	db  *store.DB
	cfg config.Live
	// identityAsked: backfillServerIdentity has run (or is running) once.
	identityAsked atomic.Bool
	// gen moves when PUT settings/ replaces cfg, which invalidates everything
	// derived from it.
	gen atomic.Int64

	// profile is the config profile this handler serves ("" = default/root).
	// Used by runtimeInfo so workspace handlers report their own paths.
	profile string

	mu     sync.Mutex
	cached *derivedView

	// clock is the request path's single owner of "now" (GDK-1975): every
	// computed answer that depends on the current instant — retro buckets,
	// sprint burn-up, JQL now-clauses, flow p85, the session strip, detail
	// lifecycle spans — reads s.now(), so GADAK_CLOCK can pin a static
	// fixture at one instant instead of letting the wall move it past its
	// own dates. Wall (time.Now) unless pinned; tests may pin directly.
	// Auth and lifetimes stay on the wall: wallClockAllowlist in
	// clock_gate_test.go enumerates the exceptions and their reasons.
	clock func() time.Time

	// flowMu guards the flowFields memo (GDK-1429): bootstrap and every delta
	// each walked the done issues' cycle-percentile SQL, so a warm tab polling
	// deltas re-ran the same aggregate on an unchanged mirror once per poll.
	// The memo is keyed by sync version — that is the single owner of "the
	// answer can have moved" — and a nil answer is memoized too (below-minimum
	// samples is an answer, not a miss). flowMemoSet distinguishes "no memo
	// yet" from a memoized nil. The config gate in flowFields stays outside
	// the memo: staleThresholdHours is live and a settings PUT must not be
	// masked by a remembered answer.
	flowMu      sync.Mutex
	flowVersion int64
	flowMemo    *flowOut
	flowMemoSet bool

	// cycleP85 computes the percentile flowFields memoizes. Nil means the
	// store's. Tests pin a counter to prove the memo holds on unchanged
	// mirrors (same seat as syncKick's test override).
	cycleP85 func(ctx context.Context, since time.Time) (float64, int, error)

	// cache holds attachment bytes on disk. nil disables caching and every view
	// proxies, which is the pre-cache behavior.
	cache *attachcache.Cache

	// syncStarter starts the background sync loop after a first-run credential
	// is saved via PUT onboarding/connect/. Set once by cmdServe when serve
	// starts without a credential; fired at most once via syncStarterOnce.
	syncStarter     atomic.Pointer[func()]
	syncStarterOnce sync.Once

	// syncKick starts a background sync. Nil means the real one. Tests replace it
	// to assert that a settings write asks for a resync without doing one.
	syncKick func(cfg *config.Config, full bool) bool

	// syncLinear is an optional Linear client for runSyncJob. Tests pin an
	// httptest client here; production leaves it nil so RunLinear uses origin.Linear.
	syncLinear *linear.Client

	// Per-instance sync job and activity (not package-global): workspace mode
	// runs one server per profile in the same process, so each must track its own.
	syncMu   sync.Mutex
	syncJob  progressDoc
	activity mirrorActivity

	// jobsCtx is cancelled by Shutdown so a startSyncJob goroutine cannot
	// outlive the server. jobsWG counts those goroutines; Close waits on it.
	// Nothing else owned this lifetime, so a settings PUT in a test (or a
	// serve process exiting) left the writer holding a WAL connection
	// (GDK-270).
	jobsCtx    context.Context
	jobsCancel context.CancelFunc
	jobsWG     sync.WaitGroup

	// originH is the built-in issuetap handler this process already
	// holds. Lazy: first /api/v1/origin/ request constructs it via
	// origin.BuiltInHandler. Tests pin it to keep a session alive
	// after origin.live is evicted (cross-process simulation).
	//
	// A mutex, not a sync.Once. The slot has to be *replaceable*: the
	// workspace mount binds a handler, and a failed bind releases that
	// persist session so the rescan loop retries with a fresh one. Under
	// a Once the retry's bind was a silent no-op. originMu serialises
	// lazy construction with binds.
	originMu sync.Mutex
	originH  http.Handler

	// termMgr owns the PTY sessions of the terminal surface (GDK-862).
	// Built on first use — a serve that never opens a terminal never
	// constructs one — and reaped by Shutdown. termWatchOnce starts the
	// pairing-revoke watchdog, from the first token-bound session.
	termMu        sync.Mutex
	termMgr       *term.Manager
	termWatchOnce sync.Once

	// hostPolicy is the DNS-name allowlist this serve answers by (GDK-1966).
	// A getter, because the list can grow while the serve runs (HostNames).
	// Installed by cmd/gadak at serve start (Handler.SetHostPolicyFn), on the
	// primary handler and on every mounted workspace; nil until then, which
	// every guard reads as "refuse every DNS name". Read per request through
	// hostPolicyFn by both guard layers and the mirror gate.
	hostPolicy atomic.Pointer[func() *HostPolicy]
}

// hostPolicyFn is the live policy getter the guards consult. A closure over
// the server (not a method value on Handler) so the top-level mux's outer
// guard and this Handler's inner one share one owner.
func (s *server) hostPolicyFn() func() *HostPolicy {
	return func() *HostPolicy {
		if hosts := s.hostPolicy.Load(); hosts != nil && *hosts != nil {
			return (*hosts)()
		}
		return nil
	}
}

// Handler is the HTTP API. It implements
// http.Handler; mount it at "/api/".
type Handler struct {
	mux     *http.ServeMux
	guarded http.Handler
	s       *server
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Identity markers for a second `gadak serve` that finds this port busy
	// (cmd/gadak port fallback). Fixed marker + profile — no version injection
	// into constructors. Set before the guard so every response carries them.
	w.Header().Set("X-Gadak", "1")
	w.Header().Set("X-Gadak-Profile", h.s.profile)
	// The serve's gadak version (GDK-1273): a paired client reads it off
	// any round trip — the pair-time verify records it, and a 501 from a
	// route this serve predates names it. Same spot as the markers above
	// so gate rejections carry it too.
	w.Header().Set("X-Gadak-Version", Version)
	// A trusted viewer becomes this request's acting identity (GDK-1966):
	// loopback-proxied headers attest the person, the origin transport's
	// context override carries the slug. Unchanged request when nobody is
	// attested — the loopback surface stays byte-identical (decision 0003).
	r = h.s.withViewerActor(r)
	h.guarded.ServeHTTP(w, r)
}

// SetHostPolicyFn installs the DNS-name allowlist (GDK-1966), as a getter read
// per request. Until that call every DNS Host keeps the pre-policy
// forbidden_host. No effect on any other rule — loopback, *.localhost, and IP
// literals never needed a policy.
func (h *Handler) SetHostPolicyFn(hosts func() *HostPolicy) { h.s.hostPolicy.Store(&hosts) }

// SetHostPolicy is SetHostPolicyFn for a list that does not change.
func (h *Handler) SetHostPolicy(p *HostPolicy) {
	h.SetHostPolicyFn(func() *HostPolicy { return p })
}

// Config is the configuration in force: what is on disk now, for a handler
// that was opened over a stored workspace.
func (h *Handler) Config() *config.Config { return h.s.config() }

// HostPolicyFn is the guard's live view of this handler's policy, for the
// top-level serve mux's outer GuardBrowser (GDK-443: both layers must admit
// the same hosts, or the stricter one wins silently).
func (h *Handler) HostPolicyFn() func() *HostPolicy { return h.s.hostPolicyFn() }

// New returns the API handler. Mount it at "/api/" — the patterns below carry
// their full paths, so nothing strips a prefix.
func New(db *store.DB, cfg *config.Config) *Handler {
	return NewWithCache(db, cfg, nil)
}

// NewWithCache is New plus an attachment byte cache. `gadak serve` passes one
// rooted under GADAK_HOME; tests pass nil when they do not exercise attachments.
func NewWithCache(db *store.DB, cfg *config.Config, cache *attachcache.Cache) *Handler {
	return newServer(db, cfg, cache, config.Profile())
}

// NewWorkspace is NewWithCache bound to a named profile (for /w/<name>/ mounts).
// profile is used for runtime paths and display; it does not re-read global config.
func NewWorkspace(db *store.DB, cfg *config.Config, cache *attachcache.Cache, profile string) *Handler {
	return newServer(db, cfg, cache, profile)
}

func newServer(db *store.DB, cfg *config.Config, cache *attachcache.Cache, profile string) *Handler {
	if cfg == nil {
		cfg = &config.Config{}
	}
	s := &server{db: db, cache: cache, profile: profile, clock: serverClock()}
	s.cfg.Store(cfg)
	s.cfg.OnChange = s.configChanged
	s.jobsCtx, s.jobsCancel = context.WithCancel(context.Background())

	// Every pattern is anchored with {$}: a trailing slash alone would make each
	// literal endpoint a subtree that overlaps `{key}/detail/`, which ServeMux
	// rejects as ambiguous.
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+apiBase+"bootstrap/{$}", s.handleBootstrap)
	// Weekly retro document (same compute as `gadak retro`), read-only.
	mux.HandleFunc("GET "+apiBase+"retro/{$}", s.handleRetro)
	mux.HandleFunc("GET "+apiBase+"delta/{$}", s.handleDelta)
	// Update snapshot + user-initiated force check. Literals beat {key}/{action}/.
	mux.HandleFunc("GET "+apiBase+"search/{$}", s.handleSearch)
	mux.HandleFunc("POST "+apiBase+"preview/{$}", s.handlePreview)
	mux.HandleFunc("GET "+apiBase+"ui-focus/{$}", s.handleUIFocus)
	mux.HandleFunc("GET "+apiBase+"jql/{$}", s.handleJql)
	mux.HandleFunc("POST "+apiBase+"jql/{$}", s.handleJql)
	mux.HandleFunc("POST "+apiBase+"jql/emit/{$}", s.handleJqlEmit)
	// Confluence pages list (R2). Detail shares GET {key}/{action}/ below —
	// ServeMux rejects pages/{key}/ vs {key}/detail/ (both match pages/detail/).
	// ETag on the list is confluence sync_state.version only; jira bootstrap/
	// delta ETags are unchanged.
	mux.HandleFunc("GET "+apiBase+"pages/{$}", s.handlePages)
	mux.HandleFunc("GET "+apiBase+"settings/{$}", s.handleGetSettings)
	mux.HandleFunc("PUT "+apiBase+"settings/{$}", s.handlePutSettings)
	// Live Confluence space picker for Settings (scope written via PUT settings/).
	mux.HandleFunc("GET "+apiBase+"settings/spaces/{$}", s.handleSettingsSpaces)
	mux.HandleFunc("GET "+apiBase+"views/{$}", s.handleGetViews)
	mux.HandleFunc("POST "+apiBase+"views/{$}", s.handlePostView)
	// One-shot localStorage→server absorb (GDK-437). Literal beats views/{id}/.
	mux.HandleFunc("POST "+apiBase+"views/absorb/{$}", s.handleAbsorbViews)
	mux.HandleFunc("DELETE "+apiBase+"views/{id}/{$}", s.handleDeleteView)
	// Agent dashboards (GDK-781): saved like views (local.db), rendered as
	// CSP-sandboxed HTML with datasource results. Literals beat {id}/.
	mux.HandleFunc("GET "+dashBase+"{$}", s.dashboardList)
	mux.HandleFunc("POST "+dashBase+"{$}", s.handleSaveDashboard)
	mux.HandleFunc("POST "+dashBase+"absorb/{$}", s.handleAbsorbDashboards)
	mux.HandleFunc("DELETE "+dashBase+"{id}/{$}", s.handleDeleteDashboard)
	mux.HandleFunc("GET "+dashBase+"{id}/{$}", s.handleGetDashboard)
	mux.HandleFunc("GET "+dashBase+"{id}/render/{$}", s.handleRenderDashboard)
	mux.HandleFunc("GET "+dashBase+"{id}/data/{name}/{$}", s.handleDashboardData)
	// Vendor assets (GDK-792): the "vendor" literal beats {id}/ patterns.
	// Only the exact no-slash form — a trailing-slash variant would be
	// ambiguous with {id}/render/{$} (ServeMux panics), and documents embed
	// the exact URL anyway.
	mux.HandleFunc("GET "+dashBase+"vendor/{file}", handleDashboardVendor)
	// Lib cache (GDK-808): `lib add`-ed libraries served locally, hash-checked
	// at serve time. Same no-slash-single-segment shape as the vendor route
	// directly above — a trailing-slash "libs/{id}/{$}" variant would be
	// ambiguous with {id}/render/{$} and panic the mux (measured; that is
	// why vendor/{file} has no {$} either). The CSP path scope
	// dashLibsPath keeps its trailing slash: CSP directory sources are
	// prefixes, and this route lives under it.
	mux.HandleFunc("GET "+dashBase+"libs/{file}", s.handleDashboardLib)
	mux.HandleFunc("GET "+apiBase+"watches/{$}", s.handleGetWatches)
	mux.HandleFunc("DELETE "+apiBase+"watches/{key}/{$}", s.handleDeleteWatch)
	mux.HandleFunc("GET "+apiBase+"favorites/{$}", s.handleGetFavorites)
	mux.HandleFunc("DELETE "+apiBase+"favorites/{key}/{$}", s.handleDeleteFavorite)
	// Personal feed (computed from the mirror; read receipts in feed_reads).
	// Literal patterns beat `{key}/{action}/` and `{key}/detail/`.
	mux.HandleFunc("GET "+apiBase+"feed/{$}", s.handleGetFeed)
	mux.HandleFunc("POST "+apiBase+"feed/read/{$}", s.handleMarkFeedRead)
	// Local history (local.db). Literals beat `{key}/{action}/`.
	mux.HandleFunc("GET "+apiBase+"history/{$}", s.handleGetHistory)
	// The clear verb (GDK-106): same resource, DELETE method.
	mux.HandleFunc("DELETE "+apiBase+"history/{$}", s.handleDeleteHistory)
	mux.HandleFunc("GET "+apiBase+"history/visited/{$}", s.handleGetVisited)
	mux.HandleFunc("POST "+apiBase+"history/visits/{$}", s.handlePostVisit)
	mux.HandleFunc("POST "+apiBase+"history/searches/{$}", s.handlePostSearch)
	mux.HandleFunc("PATCH "+apiBase+"history/searches/{id}/{$}", s.handlePatchSearch)
	// Recent-use history (local.db). Literals beat `{key}/{action}/`.
	s.registerRecency(mux)
	// People axis: comments by author (exact author_id). Three-segment path so it
	// does not collide with `{key}/{action}/`.
	mux.HandleFunc("GET "+apiBase+"people/{author_id}/comments/{$}", s.handlePeopleComments)
	// The client's two PUT shapes — `watches/{key}/` and `{key}/assignee/` — are
	// mirror images that overlap on `watches/assignee/`, and ServeMux rejects an
	// ambiguous pair with no way to break the tie (there is no third-pattern
	// exception). So they share one pattern and are told apart here.
	// favorites/{key}/ is the same shape; add a case, do not register a second PUT.
	mux.HandleFunc("PUT "+apiBase+"{key}/{action}/{$}", func(w http.ResponseWriter, r *http.Request) {
		switch key, action := r.PathValue("key"), r.PathValue("action"); {
		case key == "watches":
			s.setWatch(w, r, action, true)
		case key == "favorites":
			s.setFavorite(w, r, action, true)
		case action == "assignee":
			s.handleAssignee(w, r)
		default:
			handleNotFound(w, r)
		}
	})
	// GET two-segment fan-out: issue detail, page detail (pages/{id}), and the
	// write-meta GETs that share the same shape. Literal routes above and
	// three-segment attachment content below beat this pattern where they apply.
	mux.HandleFunc("GET "+apiBase+"{key}/{action}/{$}", func(w http.ResponseWriter, r *http.Request) {
		key, action := r.PathValue("key"), r.PathValue("action")
		switch {
		case key == "pages":
			// GET pages/{pageKey}/ — page detail (R2).
			s.handlePageDetailKey(w, r, action)
		case action == "detail":
			s.handleDetail(w, r)
		case action == "transitions":
			s.handleTransitions(w, r)
		case action == "editmeta":
			s.handleEditMeta(w, r)
		case action == "priorities":
			s.handleKeyPriorities(w, r)
		case action == "users":
			s.handleKeyUsers(w, r)
		case action == "linktypes":
			s.handleLinkTypes(w, r)
		default:
			handleNotFound(w, r)
		}
	})
	mux.HandleFunc("GET "+apiBase+"{key}/attachments/{id}/content/{$}", s.handleAttachment)
	// Artifact bytes: same serving core, artifact response policy
	// — an HTML attachment rendered inline, opaque-origin wherever it opens.
	mux.HandleFunc("GET "+apiBase+"{key}/attachments/{id}/artifact/{$}", s.handleArtifact)
	// Page attachment bytes (GDK-1541): the literal pages/ prefix beats the
	// {key}/ pattern above, and the handler is the same serving core — only
	// membership/origin/fetch are kind-aware (attachment.go).
	mux.HandleFunc("GET "+apiBase+"pages/{key}/attachments/{id}/content/{$}", s.handlePageAttachment)
	mux.HandleFunc("GET "+apiBase+"pages/{key}/attachments/{id}/artifact/{$}", s.handlePageArtifact)
	mux.HandleFunc("GET "+authBase+"me/{$}", s.handleMe)
	// Viewer identity (GDK-1966): the loopback proxy's attested person.
	// Read-only, says "none" when nothing is attested.
	mux.HandleFunc("GET "+viewerBase+"{$}", s.handleViewer)

	// Write-through (T4). Everything below calls Jira and then re-reads the issue.
	mux.HandleFunc("GET "+apiBase+"credential/{$}", s.handleGetCredential)
	mux.HandleFunc("PUT "+apiBase+"credential/{$}", s.handlePutCredential)
	mux.HandleFunc("DELETE "+apiBase+"credential/{$}", s.handleDeleteCredential)
	mux.HandleFunc("GET "+apiBase+"meta/write/{$}", s.handleWriteMeta)
	// First-run onboarding (onboarding.go). These literal patterns are more
	// specific than the `{key}/{action}/` pair above, so ServeMux prefers them.
	mux.HandleFunc("PUT "+apiBase+"onboarding/connect/{$}", s.handleConnect)
	mux.HandleFunc("POST "+apiBase+"onboarding/standalone/{$}", s.handleBuiltInInit)
	mux.HandleFunc("GET "+apiBase+"projects/available/{$}", s.handleAvailableProjects)
	mux.HandleFunc("POST "+apiBase+"sync/{$}", s.handleStartSync)
	mux.HandleFunc("GET "+apiBase+"sync/progress/{$}", s.handleSyncProgress)
	mux.HandleFunc("GET "+apiBase+"sync/runs/{$}", s.handleSyncRuns)
	mux.HandleFunc("GET "+apiBase+"create-meta/fields/{$}", s.handleCreateFields)
	mux.HandleFunc("GET "+apiBase+"create-meta/{$}", s.handleCreateMeta)
	mux.HandleFunc("POST "+apiBase+"create/{$}", s.handleCreate)
	mux.HandleFunc("GET "+apiBase+"users/{$}", s.handleUsers)
	mux.HandleFunc("GET "+apiBase+"priorities/{$}", s.handlePriorities)
	// Sprints as rows (GDK-1656): the board's sprint scope and the filter
	// bar's Sprint axis read them; mirror only, no origin call.
	mux.HandleFunc("GET "+apiBase+"sprints/{$}", s.handleSprints)
	// One sprint's daily burn-up (GDK-1710). The two-segment literal prefix
	// beats {key}/ by specificity, the same way views/{id}/ keeps its place.
	mux.HandleFunc("GET "+apiBase+"sprints/{id}/burnup/{$}", s.handleSprintBurnup)
	mux.HandleFunc("GET "+apiBase+"boards/{$}", s.handleBoards)
	mux.HandleFunc("POST "+apiBase+"{key}/transition/{$}", s.handleTransition)
	mux.HandleFunc("POST "+apiBase+"{key}/comment/{$}", s.handleComment)
	mux.HandleFunc("POST "+apiBase+"{key}/link/{$}", s.handleLink)
	mux.HandleFunc("POST "+apiBase+"{key}/attachments/{$}", s.handleUpload)
	mux.HandleFunc("PUT "+apiBase+"{key}/assignee/{$}", s.handleAssignee)
	mux.HandleFunc("PUT "+apiBase+"{key}/labels/{$}", s.handleLabels)
	mux.HandleFunc("PUT "+apiBase+"{key}/priority/{$}", s.handlePriority)
	mux.HandleFunc("PUT "+apiBase+"{key}/summary/{$}", s.handleSummary)
	mux.HandleFunc("PUT "+apiBase+"{key}/description/{$}", s.handleDescription)
	mux.HandleFunc("PUT "+apiBase+"{key}/duedate/{$}", s.handleDuedate)
	mux.HandleFunc("PUT "+apiBase+"{key}/parent/{$}", s.handleParent)
	mux.HandleFunc("PATCH "+apiBase+"{key}/fields/{$}", s.handleFields)
	// Single-item re-read after in-app browser edit (no upstream write).
	// Three-segment pages/{id}/resync/ is a literal; {key}/resync/ is two-segment.
	mux.HandleFunc("POST "+apiBase+"{key}/resync/{$}", s.handleResync)
	mux.HandleFunc("POST "+apiBase+"pages/{id}/resync/{$}", s.handlePageResync)
	mux.HandleFunc("PUT "+apiBase+"pages/{id}/edit/{$}", s.handlePageEdit)
	mux.HandleFunc("POST "+apiBase+"pages/{id}/comment/{$}", s.handlePageComment)
	mux.HandleFunc("POST "+apiBase+"pages/{$}", s.handlePageCreate)
	// Origin passthrough: CLI writes on a built-in workspace go through
	// the live serve's issuetap so persist has one owner (GDK-333).
	mux.Handle(origin.RESTPrefix+"/", http.HandlerFunc(s.handleOriginREST))
	// Seed-YAML export of the built-in origin (GDK-768): the REST twin of
	// `gadak workspace export`. Literal beats `{key}/{action}/`, the same
	// rule history/visited/ and views/absorb/ follow two lines up.
	mux.HandleFunc("GET "+apiBase+"origin/export/{$}", s.handleOriginExport)
	// The terminal (GDK-862): PTY sessions and their WebSocket. Outside
	// apiBase/authBase/dashBase on purpose — see termBase in terminal.go.
	s.registerTerminal(mux)
	// Deferred and cut endpoints (notifications, presence, mentions,
	// data-quality, login/logout) fall through to here. The UI hides a surface on
	// a clean 404 and only breaks on a 500.
	mux.HandleFunc("/", handleNotFound)
	h := &Handler{mux: mux, s: s}
	dirFn := func() string {
		if cfg := s.config(); cfg != nil {
			return cfg.Directory()
		}
		return ""
	}
	// The mirror gate sits inside the guard: the guard vouches for the Host
	// (exemptions only where a later gate authenticates; policy names where
	// the allowlist vouches, GDK-1966), the gate vouches for the token
	// (GDK-797).
	h.guarded = GuardBrowser(s.mirrorGate(mux), PairedExempts(dirFn), s.hostPolicyFn())
	if testRegisterHandler != nil {
		testRegisterHandler(h)
	}
	return h
}

// testRegisterHandler is set from tests so fixture cleanup can Shutdown every
// Handler that opened a given DB before closing it. Production is nil.
var testRegisterHandler func(*Handler)

// clockOnce resolves GADAK_CLOCK once per process: one serve, one clock,
// and /healthz can report which without re-parsing.
var (
	clockOnce sync.Once
	clockFn   func() time.Time
	clockAt   *time.Time // the pinned instant; nil while on the wall
)

// serverClock is the clock every server in this process answers with. The
// default is the wall. GADAK_CLOCK (RFC3339) pins and freezes it at that
// instant — what a static fixture wants: e2e/serve.sh pins it to the seed
// mirror's MAX(items.updated_at), so the fixture and its "today" move in
// one commit and a suite run weeks later computes the same report
// (GDK-1975; the Go-test shape of the same rule is internal/snapshot's
// fixtureNow). Resolution happens once per process (one serve, one clock,
// and /healthz reports which without re-parsing); the parse itself is
// parseClock, kept callable so the fallbacks are testable.
func serverClock() func() time.Time {
	clockOnce.Do(func() {
		clockFn, clockAt = parseClock(os.Getenv("GADAK_CLOCK"))
	})
	return clockFn
}

// parseClock resolves GADAK_CLOCK's value: empty is the wall; a valid
// RFC3339 instant is a clock frozen at that instant; anything else is one
// stderr line and the wall — the fall-back-and-say-so rule warnUnknownGADAK
// follows. at is non-nil only in the frozen case (HealthzClock's "pinned").
func parseClock(raw string) (fn func() time.Time, at *time.Time) {
	if raw == "" {
		return time.Now, nil
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "gadak: GADAK_CLOCK %q is not RFC3339; serving on the wall clock\n", raw)
		return time.Now, nil
	}
	return func() time.Time { return parsed }, &parsed
}

// closeWait is how long Close waits for in-flight startSyncJob goroutines.
// Same bound as the HTTP server's shutdown window in cmd/gadak/serve.go
// (the 3-second context.WithTimeout around srv.Shutdown). Past this, Close
// returns and the caller may close the database anyway; a still-running job
// then fails the pool assertion (tests) or races WAL files (production).
const closeWait = 3 * time.Second

// Shutdown cancels background startSyncJob work and waits for those
// goroutines to return, or until ctx is done. A timed-out wait returns
// ctx.Err(); the job may still be running and still hold a database
// connection. Idempotent.
//
// Returning from the job goroutine is not enough: database/sql rolls a
// cancelled Tx back from a helper goroutine (Tx.awaitDone), and that
// helper can still hold the pool connection after runSyncJob has
// returned. Waiting for InUse==0 is waiting for that writer, which is
// the WAL leak GDK-270 actually is.
func (h *Handler) Shutdown(ctx context.Context) error {
	if h == nil || h.s == nil {
		return nil
	}
	// Shells first: they are the only thing here that outlives the
	// process if nobody signals it (internal/term reaps the process
	// group), and reaping them lets the watchdog goroutine below finish.
	h.s.closeTerminals()
	if h.s.jobsCancel != nil {
		h.s.jobsCancel()
	}
	done := make(chan struct{})
	go func() {
		h.s.jobsWG.Wait()
		close(done)
	}()
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-done:
	case <-ctx.Done():
		return fmt.Errorf("background sync still running after shutdown bound: %w", ctx.Err())
	}
	return waitPoolIdle(ctx, h.s.db)
}

// waitPoolIdle waits until no connection is checked out, or ctx is done.
func waitPoolIdle(ctx context.Context, db *store.DB) error {
	if db == nil {
		return nil
	}
	if db.PoolStats().InUse == 0 {
		return nil
	}
	t := time.NewTicker(5 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("background sync returned but %d connection(s) still checked out: %w", db.PoolStats().InUse, ctx.Err())
		case <-t.C:
			if db.PoolStats().InUse == 0 {
				return nil
			}
		}
	}
}

// Close is Shutdown with a 3s bound — the same window cmd/gadak/serve.go
// uses for http.Server.Shutdown.
func (h *Handler) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), closeWait)
	defer cancel()
	return h.Shutdown(ctx)
}

// snapshotSync is the debug document for "what background work is running
// right now": the same one-shot job + activity picture that
// GET /api/v1/issues/sync/progress/ already returns. No new endpoint — that
// GET already carries it; this is the in-process form.
func (h *Handler) snapshotSync() progressResponse {
	if h == nil || h.s == nil {
		return progressResponse{}
	}
	return h.s.syncProgressResponse()
}

// WebConfig renders the config document the UI fetches before mount
// (`GadakConfig` in web/src/lib/config.ts). Credentials never appear in it.
func WebConfig(cfg *config.Config) ([]byte, error) {
	return webConfigJSON(cfg, "", nil)
}

// WebConfigBase is WebConfig with APIBase/AuthBase prefixed (e.g. "/w/work" for
// a workspace mount). prefix has no trailing slash; empty means root bases.
func WebConfigBase(cfg *config.Config, prefix string) ([]byte, error) {
	return webConfigJSON(cfg, prefix, nil)
}

// WebConfigPhone is WebConfig with the phone bundle's addresses (GDK-1966):
// the /m/ URLs a phone can open, built by PhoneURLs at serve start. The
// serve's own /config.json uses this; a workspace mount has no phone bundle
// and keeps WebConfigBase.
func WebConfigPhone(cfg *config.Config, phoneURLs []string) ([]byte, error) {
	return webConfigJSON(cfg, "", phoneURLs)
}

// webConfigJSON is the one marshal path for the config document: prefix for
// a workspace mount's bases, phoneURLs for the phone address list ([] when
// none, so the key is always present and never null).
func webConfigJSON(cfg *config.Config, prefix string, phoneURLs []string) ([]byte, error) {
	doc := webConfig(cfg)
	doc.PhoneURLs = strs(phoneURLs)
	if prefix != "" {
		doc.APIBase = prefix + apiBase
		doc.AuthBase = prefix + authBase
	}
	// /w/<name>/config.json is that profile's document, not the process primary.
	if name, ok := strings.CutPrefix(prefix, "/w/"); ok && name != "" {
		doc.Profile = profileDisplay(name)
	}
	return json.Marshal(doc)
}

func (s *server) config() *config.Config { return s.cfg.Load() }

// configChanged carries a replaced configuration, whoever replaced it, to the
// things this server built from the old one. Clients are not among them: each
// request builds its own from config().
func (s *server) configChanged(prev, next *config.Config) {
	s.gen.Add(1)
	if s.cache != nil {
		s.cache.SetLimits(int64(next.AttachmentCacheMB)<<20, int64(next.AttachmentMaxMB)<<20)
	}
	if !prev.HasCredential() && next.HasCredential() {
		s.fireSyncStarter()
	}
}

// now is the request path's clock (GDK-1975): computed answers read this,
// never time.Now, so a pinned fixture (GADAK_CLOCK) serves the same
// document every day it is opened. Auth and lifetime code must not call it
// — token expiry and pairing are real time (clock_gate_test.go).
func (s *server) now() time.Time {
	if s.clock == nil {
		return time.Now()
	}
	return s.clock()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("server: write response: %v", err)
	}
}

// fail sends the error body shape the client parses: `{"error": "<code>"}`.
func fail(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

func handleNotFound(w http.ResponseWriter, r *http.Request) {
	fail(w, http.StatusNotFound, "not_found")
}

func serverError(w http.ResponseWriter, r *http.Request, err error) {
	log.Printf("server: %s %s: %v", r.Method, r.URL.Path, err)
	fail(w, http.StatusInternalServerError, "internal_error")
}

// handleMe answers from the stored credential. Verifying it against Jira's
// /myself belongs to the credential endpoint (T4), not to every page load.
func (s *server) handleMe(w http.ResponseWriter, r *http.Request) {
	cfg := s.config()
	if cfg.OriginType() == config.OriginJiraServer && cfg.AccountID == "" && cfg.Token != "" {
		cfg = s.backfillServerIdentity(r.Context(), cfg)
	}
	if !cfg.HasCredential() {
		// Not an auth failure — a local tool with no credential simply has no
		// identity yet. 200 keeps the boot-time probe out of the browser console.
		writeJSON(w, http.StatusOK, map[string]any{"email": nil})
		return
	}
	name, dept, accountID := cfg.Email, "", cfg.AccountID
	// A self-hosted Jira signs in with a token alone: no email, so the account
	// id is who you are and the verified display name is what you are called.
	if name == "" {
		name = cfg.TokenOwner
	}
	for _, m := range cfg.Members {
		if cfg.Email == "" || m.Email != cfg.Email {
			continue
		}
		if m.DisplayName != "" {
			name = m.DisplayName
		} else if m.Name != "" {
			name = m.Name
		}
		dept = m.Department
		if accountID == "" {
			accountID = m.JiraAccountID
		}
		break
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"email":      nilIfEmpty(cfg.Email),
		"account_id": nilIfEmpty(accountID),
		"name":       name,
		"department": nilIfEmpty(dept),
	})
}

// backfillServerIdentity asks /myself once per serve for a self-hosted Jira
// workspace connected before its user id was stored. Server keys a user by
// name, and the stored id was the Cloud accountId field, always empty there,
// so my_open, the feed and My Issues had nobody to match.
func (s *server) backfillServerIdentity(ctx context.Context, cfg *config.Config) *config.Config {
	if !s.identityAsked.CompareAndSwap(false, true) {
		return cfg
	}
	me, err := origin.ConnectedServer(cfg.Site, cfg.Token).Myself(ctx)
	if err != nil || me.ID() == "" {
		log.Printf("server: who the token belongs to is unknown: %v", err)
		return cfg
	}
	next, err := s.cfg.Update(func(next *config.Config) error {
		if next.Site != cfg.Site || next.Token != cfg.Token {
			return errors.New("the credential was replaced meanwhile")
		}
		next.ApplyVerifiedIdentity(me.ID(), me.DisplayName, store.Now())
		return nil
	})
	if err != nil {
		log.Printf("server: save identity: %v", err)
		return cfg
	}
	return next
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func etag(version int64) string { return fmt.Sprintf("%q", fmt.Sprintf("sv-%d", version)) }
