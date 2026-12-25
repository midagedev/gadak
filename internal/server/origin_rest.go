package server

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/pairing"
)

// PairedOriginHostExempt lets GuardBrowser pass a DNS-named Host — which the
// rebinding check otherwise rejects — for origin-passthrough requests while
// active pairing tokens exist. Measured on a real tailnet (GDK-443): tailscale
// serve forwards the original `<machine>.<tailnet>.ts.net` Host upstream, so
// without this every paired request died as forbidden_host before the Bearer
// gate could speak. Authorize with an empty bearer answers "do tokens exist"
// without accepting anything: VerdictOff (or an error, which fails closed)
// keeps today's rejection, VerdictReject means pairingGate will demand the
// Bearer right after this. dir is resolved per request — pairing.json can
// appear while a serve is running.
func PairedOriginHostExempt(dir func() string) func(*http.Request) bool {
	return func(r *http.Request) bool {
		if !strings.HasPrefix(r.URL.Path, origin.RESTPrefix) {
			return false
		}
		d := dir()
		if d == "" {
			return false
		}
		v, err := pairing.Authorize(d, "", time.Now())
		return err == nil && v == pairing.VerdictReject
	}
}

// PairedAppOriginExempt lets browserGuard's Origin check step aside for the
// packaged app's webview identity. tauri-plugin-http stamps
// `Origin: tauri://localhost` on every native fetch (nothing short of the
// plugin's unsafe-headers feature can omit it), and allowedOrigin rightly
// rejects non-http(s) schemes — so the packaged phone app was read-only
// against every serve: each of its POSTs died as forbidden_origin while its
// GETs sailed through (GDK-1120, measured against a live serve).
//
// Unlike the Host exempts, this one validates the credential itself:
// AuthorizeMeta must return VerdictAccept for the request's own Bearer. A
// hostile page in someone else's webview shares the tauri://localhost
// identity but cannot present a pairing token (a page cannot set
// Authorization on a WebSocket at all, and a cross-origin fetch with one
// dies on a preflight this server never answers) — and on a serve with no
// tokens at all there is no later gate, so "a gate will check it" is not
// good enough here (see TestTerminalWebviewOriginCannotOpenTheSocket).
// Terminal paths additionally require a scope that admits the terminal:
// GDK-863's ruling — a serve token never learns where the shell is — applies
// to this door too.
func PairedAppOriginExempt(dir func() string) func(*http.Request) bool {
	return func(r *http.Request) bool {
		if r.Header.Get("Origin") != "tauri://localhost" {
			return false
		}
		d := dir()
		if d == "" {
			return false
		}
		verdict, meta, err := pairing.AuthorizeMeta(d, bearerToken(r), time.Now())
		if err != nil || verdict != pairing.VerdictAccept {
			return false
		}
		if terminalPathAdmits(r.URL.Path) {
			return pairing.AdmitsTerminal(meta.Scope)
		}
		return true
	}
}

// handleOriginREST forwards method, path, query, headers, and body to this
// process's embedded issuetap handler. It is not a mirror-write API: the
// SQLite mirror is never the target. Writes go through the workspace origin
// (issuetap here, Jira on a connected workspace — which 404s below). Loopback
// single-user model: no extra auth (decision 0003) — except the pairing gate
// (GDK-433), which applies while at least one active pairing token exists.
func (s *server) handleOriginREST(w http.ResponseWriter, r *http.Request) {
	cfg := s.config()
	if cfg == nil || !cfg.HasBuiltInOrigin() {
		handleNotFound(w, r)
		return
	}
	if !s.pairingGate(w, r, cfg) {
		return
	}
	h := s.builtInOrigin()
	if h == nil {
		log.Printf("server: origin passthrough unavailable")
		fail(w, http.StatusBadGateway, "origin_unavailable")
		return
	}
	// Attachment bytes come back here with the type their uploader stated, on
	// the app's own origin (GDK-2192). REST clients ignore the policy.
	w.Header().Set("Content-Security-Policy", foreignBytesCSP)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.StripPrefix(origin.RESTPrefix, h).ServeHTTP(w, r)
}

// handleOriginExport serves the built-in origin's seed YAML (GDK-768) — the
// same bytes `gadak workspace export` writes, from the same owner
// (origin.EmbeddedSnapshot), so the two halves cannot disagree about who may
// export or what the document is. A refusal is a client error
// (400 export_refused): this serve has no built-in origin to export, which
// is the caller asking the wrong host, not the server failing. The pairing
// gate does not apply here — the route is under apiBase (mirror-REST
// territory), not RESTPrefix.
func (s *server) handleOriginExport(w http.ResponseWriter, r *http.Request) {
	raw, err := origin.EmbeddedSnapshot(s.config())
	if err != nil {
		if errors.Is(err, origin.ErrExportRefused) {
			fail(w, http.StatusBadRequest, "export_refused")
			return
		}
		serverError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(raw); err != nil {
		log.Printf("server: origin export: write: %v", err)
	}
}

// pairingGate is the GDK-433 authorization point for everything under
// origin.RESTPrefix — this handler is the single choke point both `gadak
// serve` and the desktop app's origin-only listener forward to.
//
// The serve binds loopback and the exposure is done by a proxy (tailscale
// serve), so remote requests arrive as loopback too: network origin cannot
// distinguish trust, and the token is the only identity. While any active
// pairing token exists, a request must carry a valid Bearer; there is no
// loopback bypass, so the home machine's own routed CLI writes need a
// paired token as well. With no active token the gate is off and the
// passthrough behaves exactly as before (implicit loopback trust).
//
// On accept, the Bearer is rewritten into the in-process Basic credential
// so the embedded issuetap graph sees the Authorization shape it has always
// seen — the gate authenticates the caller, then speaks to the origin as
// the in-process user. The token itself never reaches the origin process.
//
// Since GDK-797 the accept is scope-checked: a token must carry a scope
// that admits the passthrough (origin, local-routing, or the empty scope
// of tokens minted before scopes mattered). A serve token — minted for the
// mirror allowlist — is refused with scope_rejected, so a leaked phone
// token cannot reach raw REST even though it authenticates.
func (s *server) pairingGate(w http.ResponseWriter, r *http.Request, cfg *config.Config) bool {
	verdict, meta, err := pairing.AuthorizeMeta(cfg.Directory(), bearerToken(r), time.Now())
	if err != nil {
		// Unreadable/corrupt store fails closed: tokens may exist.
		log.Printf("server: pairing gate: %s %s: %v", r.Method, r.URL.Path, err)
		fail(w, http.StatusInternalServerError, "internal_error")
		return false
	}
	switch verdict {
	case pairing.VerdictReject:
		_, reason := pairing.Explain(cfg.Directory(), bearerToken(r), time.Now())
		failPairing(w, reason)
		return false
	case pairing.VerdictAccept:
		if !pairing.AdmitsOrigin(meta.Scope) {
			log.Printf("server: pairing gate: label %q scope %q denied on %s %s",
				meta.Label, meta.Scope, r.Method, r.URL.Path)
			fail(w, http.StatusForbidden, "scope_rejected")
			return false
		}
		r.Header.Set("Authorization", "Basic "+origin.InProcessAuthB64())
	}
	return true
}

// failPairing is the 401 body the remote FoldPairedError reads: a stable
// error code plus a reason that is detailed only for tokens the store has
// seen (GDK-453).
func failPairing(w http.ResponseWriter, reason pairing.Reason) {
	if reason == "" {
		reason = pairing.ReasonUnknown
	}
	w.Header().Set("X-Gadak-Pairing", string(reason))
	writeJSON(w, http.StatusUnauthorized, struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}{Error: "pairing_rejected", Reason: string(reason)})
}

// bearerToken extracts the Bearer credential from an Authorization header.
// Any other scheme (including the in-process Basic a local CLI sends) is
// "no token": indistinguishable from a missing header at the gate.
func bearerToken(r *http.Request) string {
	scheme, rest, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(strings.TrimSpace(scheme), "Bearer") {
		return ""
	}
	return strings.TrimSpace(rest)
}

func (s *server) builtInOrigin() http.Handler {
	s.originMu.Lock()
	defer s.originMu.Unlock()
	if s.originH != nil {
		return s.originH
	}
	h, err := origin.BuiltInHandler(s.config())
	if err != nil {
		// Not cached: a construction that failed for a transient reason
		// must be retryable on the next request.
		log.Printf("server: origin passthrough: %v", err)
		return nil
	}
	s.originH = h
	return s.originH
}

// BindOriginHandler pins the passthrough target, replacing whatever was
// there. nil unbinds, which is how a caller whose session went away puts
// the slot back to lazy — leaving a handler pinned to a session the caller
// has since closed is how one persist file ends up with two stores.
//
// Serialised with builtInOrigin so a bind cannot race lazy construction.
func (h *Handler) BindOriginHandler(next http.Handler) {
	if h == nil || h.s == nil {
		return
	}
	h.s.originMu.Lock()
	h.s.originH = next
	h.s.originMu.Unlock()
}
