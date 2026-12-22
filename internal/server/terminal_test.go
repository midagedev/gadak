package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/pairing"
	"github.com/midagedev/gadak/internal/storetest"
	"github.com/midagedev/gadak/internal/term"
)

// The terminal gate (GDK-862/GDK-863). Three surfaces now take a Bearer,
// and the third one hands out a shell — so every wrong pairing of scope
// and door is pinned here, in both directions.
//
// These tests run against a real httptest listener rather than a
// ResponseRecorder: a WebSocket needs a hijackable connection, and a
// terminal that only works against a recorder is not a terminal.

// remoteIPHost is what an `--allow-remote` bind looks like from the
// client's side: an IP literal that is not loopback. TEST-NET-1, so
// nothing is ever dialed even if a test regresses into trying.
const remoteIPHost = "192.0.2.7:7777"

// hostRewrite makes a request to the test listener carry a different Host
// header than the address it dials — which is exactly what `tailscale
// serve` does upstream, and the only way to exercise the guard's DNS-name
// branch against a real socket.
type hostRewrite struct {
	host string
	base http.RoundTripper
}

func (h hostRewrite) RoundTrip(r *http.Request) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	r2.Host = h.host
	return h.base.RoundTrip(r2)
}

func termClient(host string) *http.Client {
	if host == "" {
		return &http.Client{Timeout: 10 * time.Second}
	}
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: hostRewrite{host: host, base: http.DefaultTransport},
	}
}

// termServer is the API behind a real listener.
func termServer(t *testing.T) (*httptest.Server, *Handler, string) {
	t.Helper()
	h, cfg := builtInServer(t)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, h, cfg.Directory()
}

// termWorkspaceServer is termServer's built-in dance bound to a named
// profile: the handler is NewWorkspace, so s.profile is the name a
// /w/<name>/ window would show (GDK-995). The config/store steps copy
// builtInServer (origin_rest_test.go) because that helper hardcodes the
// root constructor New; the guards (SetProfile reset, origin.Close) come
// along with them.
func termWorkspaceServer(t *testing.T, profile string) *httptest.Server {
	t.Helper()
	home := t.TempDir()
	t.Setenv("GADAK_HOME", home)
	config.SetProfile("")
	t.Cleanup(func() {
		_ = origin.Close()
		config.SetProfile("")
	})
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Kind = config.KindStandalone
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.Load()
	if err != nil {
		t.Fatal(err)
	}
	db, err := storetest.Open(filepath.Join(t.TempDir(), "mirror.db"))
	if err != nil {
		t.Fatal(err)
	}
	h := NewWorkspace(db, cfg, nil, profile)
	t.Cleanup(func() {
		_ = h.Close()
		_ = db.Close()
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// termRequest sends one REST call with an optional Host override and
// Bearer.
func termRequest(t *testing.T, srv *httptest.Server, method, path, body, host, token string) (int, string) {
	t.Helper()
	var rdr *strings.Reader
	if body == "" {
		rdr = strings.NewReader("")
	} else {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, srv.URL+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := termClient(host).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 4096)
	n, _ := resp.Body.Read(buf)
	return resp.StatusCode, string(buf[:n])
}

// createSession is POST sessions/, returning the new id.
func createSession(t *testing.T, srv *httptest.Server, host, token string) string {
	t.Helper()
	code, body := termRequest(t, srv, http.MethodPost, termBase+"sessions/", `{"cols":90,"rows":30}`, host, token)
	if code != http.StatusOK {
		t.Fatalf("create session: %d %s", code, body)
	}
	var doc terminalSessionDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("create body %s: %v", body, err)
	}
	if doc.ID == "" || doc.Cols != 90 || doc.Rows != 30 {
		t.Fatalf("create doc %+v", doc)
	}
	return doc.ID
}

func dialTerminal(t *testing.T, srv *httptest.Server, id, host, token string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	u := "ws" + strings.TrimPrefix(srv.URL, "http") + termBase + "sessions/" + id + "/ws/"
	opts := &websocket.DialOptions{HTTPHeader: http.Header{}, HTTPClient: termClient(host)}
	if token != "" {
		opts.HTTPHeader.Set("Authorization", "Bearer "+token)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return websocket.Dial(ctx, u, opts)
}

// readUntilMarker collects binary frames until want appears, and fails on
// a control frame arriving first (that means the session died).
func readUntilMarker(t *testing.T, c *websocket.Conn, want string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var got strings.Builder
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for %q: %v (got %q)", want, err, got.String())
		}
		if typ == websocket.MessageText {
			t.Fatalf("waiting for %q, got control frame %s (output so far %q)", want, data, got.String())
		}
		got.Write(data)
		if strings.Contains(got.String(), want) {
			return got.String()
		}
	}
}

// readControl skips output frames and returns the first JSON control frame.
func readControl(t *testing.T, c *websocket.Conn, within time.Duration) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for a control frame: %v", err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal(data, &msg); err != nil {
			t.Fatalf("control frame %s: %v", data, err)
		}
		return msg
	}
}

// ① Loopback opens a shell with no Bearer and echoes both ways — decision
// 0003, the local web UI is the same person as the CLI user. Text frames
// carry control; binary frames carry PTY bytes.
func TestTerminalLoopbackOpensAndEchoes(t *testing.T) {
	srv, _, _ := termServer(t)
	id := createSession(t, srv, "", "")
	c, _, err := dialTerminal(t, srv, id, "", "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Write(ctx, websocket.MessageBinary, []byte("echo gadak-ws-ok\n")); err != nil {
		t.Fatal(err)
	}
	readUntilMarker(t, c, "gadak-ws-ok")

	// Resize is a text control frame, and it must reach the child.
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"t":"resize","cols":120,"rows":40}`)); err != nil {
		t.Fatal(err)
	}
	if err := c.Write(ctx, websocket.MessageBinary, []byte("stty size\n")); err != nil {
		t.Fatal(err)
	}
	readUntilMarker(t, c, "40 120")

	// And an exiting shell reports its status as a control frame.
	if err := c.Write(ctx, websocket.MessageBinary, []byte("exit 5\n")); err != nil {
		t.Fatal(err)
	}
	msg := readControl(t, c, 15*time.Second)
	if msg["t"] != "exit" || msg["code"] != float64(5) {
		t.Fatalf("exit frame %+v; want {t:exit code:5}", msg)
	}
}

// ② The session list is metadata, never output — and it is what a future
// `gadak terminal list` reads.
func TestTerminalListIsMetadataOnly(t *testing.T) {
	srv, _, _ := termServer(t)
	id := createSession(t, srv, "", "")
	code, body := termRequest(t, srv, http.MethodGet, termBase+"sessions/", "", "", "")
	if code != http.StatusOK {
		t.Fatalf("list: %d %s", code, body)
	}
	var doc struct {
		Sessions []term.Info `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Sessions) != 1 || doc.Sessions[0].ID != id {
		t.Fatalf("list %s", body)
	}
	if doc.Sessions[0].PID <= 0 || doc.Sessions[0].Cols != 90 {
		t.Fatalf("list row %+v", doc.Sessions[0])
	}
	// DELETE reaps it.
	code, body = termRequest(t, srv, http.MethodDelete, termBase+"sessions/"+id+"/", "", "", "")
	if code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", code, body)
	}
	code, body = termRequest(t, srv, http.MethodGet, termBase+"sessions/", "", "", "")
	if code != http.StatusOK || !strings.Contains(body, `"sessions":[]`) {
		t.Fatalf("list after delete: %d %s", code, body)
	}
	// A session id that never existed is a 404, not a 500.
	code, _ = termRequest(t, srv, http.MethodDelete, termBase+"sessions/deadbeef/", "", "", "")
	if code != http.StatusNotFound {
		t.Fatalf("delete unknown id: %d; want 404", code)
	}
}

// ③ A DNS-named Host with no Bearer is told to pair — not silently passed,
// and not answered as if the surface did not exist.
func TestTerminalDNSHostDemandsBearer(t *testing.T) {
	srv, _, dir := termServer(t)
	seedStore(t, dir, seedToken{"pane", pairing.ScopeTerminal})
	code, body := termRequest(t, srv, http.MethodGet, termBase+"sessions/", "", mirrorHost, "")
	if code != http.StatusUnauthorized || !strings.Contains(body, "pairing_rejected") {
		t.Fatalf("no bearer on a DNS host: %d %s; want 401 pairing_rejected", code, body)
	}
	// An unknown bearer is the same answer — missing and wrong must not be
	// distinguishable.
	code, body = termRequest(t, srv, http.MethodGet, termBase+"sessions/", "", mirrorHost, "guessed-token")
	if code != http.StatusUnauthorized || !strings.Contains(body, "pairing_rejected") {
		t.Fatalf("unknown bearer: %d %s; want 401 pairing_rejected", code, body)
	}
}

// ④ The one-way doors, all four wrong pairings.
//
// A serve or origin token on a DNS Host does not even reach the gate: the
// terminal exemption declines a bearer minted for another surface, so the
// rebinding guard answers forbidden_host and a leaked phone token is not
// told where the shell is. The named scope_rejected answer exists for the
// hosts the guard already admits — an `--allow-remote` IP literal, ⑦.
func TestTerminalScopeIsAOneWayDoor(t *testing.T) {
	srv, _, dir := termServer(t)
	toks := seedStore(t, dir,
		seedToken{"pane", pairing.ScopeTerminal},
		seedToken{"phone", pairing.ScopeServe},
		seedToken{"laptop", pairing.ScopeOrigin})
	termTok, serveTok, originTok := toks[0], toks[1], toks[2]

	// serve → terminal route: forbidden_host, from the guard.
	code, body := termRequest(t, srv, http.MethodGet, termBase+"sessions/", "", mirrorHost, serveTok)
	if code != http.StatusForbidden || !strings.Contains(body, "forbidden_host") {
		t.Fatalf("serve token on the terminal route: %d %s; want 403 forbidden_host", code, body)
	}
	// origin → terminal route: same.
	code, body = termRequest(t, srv, http.MethodGet, termBase+"sessions/", "", mirrorHost, originTok)
	if code != http.StatusForbidden || !strings.Contains(body, "forbidden_host") {
		t.Fatalf("origin token on the terminal route: %d %s; want 403 forbidden_host", code, body)
	}
	// terminal → mirror REST: authenticated, not authorized.
	code, body = termRequest(t, srv, http.MethodGet, "/api/v1/issues/bootstrap/", "", mirrorHost, termTok)
	if code != http.StatusForbidden || !strings.Contains(body, "scope_rejected") {
		t.Fatalf("terminal token on the mirror REST: %d %s; want 403 scope_rejected", code, body)
	}
	// terminal → origin passthrough (loopback; that gate has never had a
	// loopback bypass).
	code, body = termRequest(t, srv, http.MethodGet, origin.RESTPrefix+"/rest/api/3/myself", "", "", termTok)
	if code != http.StatusForbidden || !strings.Contains(body, "scope_rejected") {
		t.Fatalf("terminal token on the origin passthrough: %d %s; want 403 scope_rejected", code, body)
	}
}

// ⑤ A terminal-scope Bearer on a DNS Host opens a shell and speaks to it —
// the paired phone's whole reason for existing.
func TestTerminalTokenOpensShellOverDNSHost(t *testing.T) {
	srv, _, dir := termServer(t)
	tok := seedStore(t, dir, seedToken{"pane", pairing.ScopeTerminal})[0]
	id := createSession(t, srv, mirrorHost, tok)
	c, _, err := dialTerminal(t, srv, id, mirrorHost, tok)
	if err != nil {
		t.Fatalf("dial with a terminal token: %v", err)
	}
	defer c.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Write(ctx, websocket.MessageBinary, []byte("echo gadak-paired-shell\n")); err != nil {
		t.Fatal(err)
	}
	readUntilMarker(t, c, "gadak-paired-shell")
}

// ⑥ A paired caller reaches only what its own token opened; a local caller
// is this machine's user and reaches everything, which is how a phone's
// shell gets killed from the keyboard in front of it.
func TestTerminalSessionsAreScopedToTheirToken(t *testing.T) {
	srv, _, dir := termServer(t)
	toks := seedStore(t, dir,
		seedToken{"pane-a", pairing.ScopeTerminal},
		seedToken{"pane-b", pairing.ScopeTerminal})
	a, b := toks[0], toks[1]
	idA := createSession(t, srv, mirrorHost, a)

	if code, _ := termRequest(t, srv, http.MethodDelete, termBase+"sessions/"+idA+"/", "", mirrorHost, b); code != http.StatusNotFound {
		t.Fatalf("another token's session was reachable: %d; want 404", code)
	}
	if _, _, err := dialTerminal(t, srv, idA, mirrorHost, b); err == nil {
		t.Fatal("another token attached to a session it did not open")
	}
	code, body := termRequest(t, srv, http.MethodGet, termBase+"sessions/", "", mirrorHost, b)
	if code != http.StatusOK || !strings.Contains(body, `"sessions":[]`) {
		t.Fatalf("list for another token: %d %s; want an empty list", code, body)
	}
	// Loopback sees and can reap it.
	if code, body := termRequest(t, srv, http.MethodGet, termBase+"sessions/", "", "", ""); code != http.StatusOK || !strings.Contains(body, idA) {
		t.Fatalf("loopback list: %d %s", code, body)
	}
	if code, _ := termRequest(t, srv, http.MethodDelete, termBase+"sessions/"+idA+"/", "", "", ""); code != http.StatusNoContent {
		t.Fatalf("loopback could not reap a paired session: %d", code)
	}
}

// ⑦ `--allow-remote` does not hand out a shell.
//
// 2026-08-25 — GDK-862, implementer's narrowing of the spec's "IP-literal
// Host needs no Bearer": binding a non-loopback address (LAN or tailnet IP)
// makes every IP-literal Host reachable by other machines, and the mirror's
// rule would make that an unauthenticated shell for anyone who can reach
// the port. Publishing the mirror's *data* that way is a documented choice
// (SECURITY.md); publishing the machine is not one anybody made. Only
// loopback is local here.
func TestTerminalAllowRemoteAddressNeedsAToken(t *testing.T) {
	srv, _, dir := termServer(t)
	// Unpaired: a non-loopback address gets nothing at all.
	code, body := termRequest(t, srv, http.MethodPost, termBase+"sessions/", "", remoteIPHost, "")
	if code != http.StatusForbidden || !strings.Contains(body, "forbidden_host") {
		t.Fatalf("unpaired --allow-remote address: %d %s; want 403 forbidden_host", code, body)
	}
	toks := seedStore(t, dir,
		seedToken{"pane", pairing.ScopeTerminal},
		seedToken{"phone", pairing.ScopeServe})
	termTok, serveTok := toks[0], toks[1]

	// Paired, no bearer: pair this device.
	code, body = termRequest(t, srv, http.MethodPost, termBase+"sessions/", "", remoteIPHost, "")
	if code != http.StatusUnauthorized || !strings.Contains(body, "pairing_rejected") {
		t.Fatalf("--allow-remote address, no bearer: %d %s; want 401 pairing_rejected", code, body)
	}
	// Paired, wrong scope: the named answer, because the guard admits IP
	// literals and the gate is what speaks here.
	code, body = termRequest(t, srv, http.MethodPost, termBase+"sessions/", "", remoteIPHost, serveTok)
	if code != http.StatusForbidden || !strings.Contains(body, "scope_rejected") {
		t.Fatalf("serve token on an --allow-remote address: %d %s; want 403 scope_rejected", code, body)
	}
	// Right scope: through.
	if code, body := termRequest(t, srv, http.MethodPost, termBase+"sessions/", "", remoteIPHost, termTok); code != http.StatusOK {
		t.Fatalf("terminal token on an --allow-remote address: %d %s; want 200", code, body)
	}
	// Loopback is still unauthenticated (decision 0003), tokens or not.
	if code, body := termRequest(t, srv, http.MethodGet, termBase+"sessions/", "", "", ""); code != http.StatusOK {
		t.Fatalf("loopback with tokens minted: %d %s; want 200", code, body)
	}
}

// ⑧ Revoking the token cuts the shell it opened, without waiting for the
// next request. The socket is told why, the process group is killed, and
// the session leaves the manager.
//
// The poll interval is shortened here; the production value is 2s and the
// contract is "gone within 3s".
func TestTerminalRevokeCutsLiveSession(t *testing.T) {
	prev := terminalPollInterval
	terminalPollInterval = 50 * time.Millisecond
	t.Cleanup(func() { terminalPollInterval = prev })

	srv, _, dir := termServer(t)
	// A real mint, not a seeded file: revoke has to find the same row the
	// gate authenticated against, and `pairing revoke` selects by label.
	tok, meta, err := pairing.MintScoped(dir, "pane-live", pairing.ScopeTerminal, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if meta.Scope != pairing.ScopeTerminal {
		t.Fatalf("minted scope %q", meta.Scope)
	}
	id := createSession(t, srv, mirrorHost, tok)
	c, _, err := dialTerminal(t, srv, id, mirrorHost, tok)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Write(ctx, websocket.MessageBinary, []byte("echo gadak-live-before-revoke\n")); err != nil {
		t.Fatal(err)
	}
	readUntilMarker(t, c, "gadak-live-before-revoke")

	if _, err := pairing.Revoke(dir, "pane-live", time.Now()); err != nil {
		t.Fatal(err)
	}
	msg := readControl(t, c, 3*time.Second)
	if msg["t"] != "dropped" || msg["reason"] != term.ReasonRevoked {
		t.Fatalf("control frame %+v; want {t:dropped reason:%s}", msg, term.ReasonRevoked)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		code, body := termRequest(t, srv, http.MethodGet, termBase+"sessions/", "", "", "")
		if code == http.StatusOK && strings.Contains(body, `"sessions":[]`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("session survived its token's revoke: %d %s", code, body)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// ⑨ Shutdown reaps the shells. A serve that exits leaving a shell behind
// is the orphan class one level up from term.Session.Close.
func TestTerminalShutdownReapsSessions(t *testing.T) {
	srv, h, _ := termServer(t)
	id := createSession(t, srv, "", "")
	if _, err := h.s.terminalManager().Get(id); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if n := len(h.s.terminalManager().Snapshot()); n != 0 {
		t.Fatalf("%d session(s) survived shutdown", n)
	}
}

// ⑩ The terminal path is outside the mirror REST by construction, so the
// mirror's own allowlist can never grow a shell (mirror_gate.go says so in
// a comment; this says it in a test).
func TestTerminalPathIsNotMirrorREST(t *testing.T) {
	for _, path := range []string{
		termBase,
		termBase + "sessions/",
		termBase + "sessions/abc/ws/",
	} {
		if serveScopeAdmits(http.MethodGet, path) {
			t.Errorf("serveScopeAdmits(%q) is true — a serve token would reach a shell", path)
		}
		if !terminalPathAdmits(path) {
			t.Errorf("terminalPathAdmits(%q) is false", path)
		}
	}
	for _, path := range []string{"/api/v1/issues/bootstrap/", "/api/v1/auth/me/", "/", "/api/v1/terminals/"} {
		if terminalPathAdmits(path) {
			t.Errorf("terminalPathAdmits(%q) is true — the exemption is wider than the surface", path)
		}
	}
}

// ⑪ terminalLocalHost is the loopback rule itself, in one table.
func TestTerminalLocalHostIsLoopbackOnly(t *testing.T) {
	for host, want := range map[string]bool{
		"":                              true,
		"localhost:7777":                true,
		"gadak.localhost:7777":          true,
		"127.0.0.1:7777":                true,
		"[::1]:7777":                    true,
		"::1":                           true,
		"192.0.2.7:7777":                false,
		"198.51.100.1:7777":             false,
		"home.tailnet.example.com:8443": false,
	} {
		if got := terminalLocalHost(host); got != want {
			t.Errorf("terminalLocalHost(%q) = %v, want %v", host, got, want)
		}
	}
}

// ⑫ The loopback rule reads the connection, not just the header. Host is
// whatever the client typed: with `--allow-remote`, a remote peer sending
// `Host: localhost` must not become this machine's user.
//
// 2026-08-25 — GDK-863 (lead, post-round hardening): FAIL-first — before
// terminalLocal checked RemoteAddr, this table's remote-peer rows passed.
func TestTerminalLocalNeedsLoopbackPeer(t *testing.T) {
	for _, tc := range []struct {
		host, peer string
		want       bool
	}{
		{"localhost:7877", "127.0.0.1:50000", true},
		{"127.0.0.1:7877", "[::1]:50000", true},
		{"localhost:7877", "", true}, // in-process, no network peer
		{"localhost:7877", "192.0.2.9:50000", false},
		{"127.0.0.1:7877", "198.51.100.1:50000", false},
		{"192.0.2.7:7877", "127.0.0.1:50000", false},
	} {
		r := httptest.NewRequest(http.MethodGet, termBase+"sessions/", nil)
		r.Host = tc.host
		r.RemoteAddr = tc.peer
		if got := terminalLocal(r); got != tc.want {
			t.Errorf("terminalLocal(host=%q peer=%q) = %v, want %v", tc.host, tc.peer, got, tc.want)
		}
	}
}

// ⑬ The gate is a value, not a convention (GDK-912). The terminal surface
// registers as one sub-mux mounted behind a single gate wrap, so there is
// no second registration surface a future route could use to skip the
// gate. Two halves, both pinned here: (a) every existing route answers a
// non-local tokenless caller with the gate's verdict, and (b) an unknown
// termBase path is answered by the gate before any 404 — with the old
// per-route wraps an unknown path fell through to the outer mux's
// catch-all, and a non-local caller was told "not_found" the gate had
// never seen. That pre-gate 404 is the hole a future unwrapped route
// would have reopened; closing it is what makes the sub-mux mount a
// guarantee rather than a habit.
func TestTerminalGateCoversTheWholeSubtree(t *testing.T) {
	srv, _, dir := termServer(t)
	termTok := seedStore(t, dir, seedToken{"pane", pairing.ScopeTerminal})[0]

	// (a) the four routes, plus (b) two paths no route claims — one
	// shallow, one deeper than any existing route, which is exactly where
	// a future route lands.
	routes := []struct{ method, path string }{
		{http.MethodPost, termBase + "sessions/"},
		{http.MethodGet, termBase + "sessions/"},
		{http.MethodDelete, termBase + "sessions/abc123/"},
		{http.MethodGet, termBase + "sessions/abc123/ws/"},
		{http.MethodPost, termBase + "sessions/abc123/issue/"},
		{http.MethodPost, termBase + "sessions/abc123/input/"},
		{http.MethodPost, termBase + "nosuch/"},
		{http.MethodGet, termBase + "sessions/abc123/nosuch/"},
	}
	for _, rt := range routes {
		// Non-loopback Host, no Bearer, tokens minted: the guard admits
		// IP literals, so 401 pairing_rejected is the gate speaking — not
		// a route answer (200/204/404), and not the guard's 403.
		code, body := termRequest(t, srv, rt.method, rt.path, "", remoteIPHost, "")
		if code != http.StatusUnauthorized || !strings.Contains(body, "pairing_rejected") {
			t.Errorf("%s %s, non-local without bearer: %d %s; want 401 pairing_rejected (the gate, before any route)",
				rt.method, rt.path, code, body)
		}
	}

	// The unknown paths with the right scope: the gate admits, and the 404
	// comes from behind it, in the shape the UI parses.
	for _, path := range []string{termBase + "nosuch/", termBase + "sessions/abc123/nosuch/"} {
		code, body := termRequest(t, srv, http.MethodPost, path, "", remoteIPHost, termTok)
		if code != http.StatusNotFound || !strings.Contains(body, "not_found") {
			t.Errorf("%s with a terminal token: %d %s; want 404 not_found from behind the gate", path, code, body)
		}
	}
	// A local caller sees the same behind-the-gate 404 body.
	if code, body := termRequest(t, srv, http.MethodGet, termBase+"nosuch/", "", "", ""); code != http.StatusNotFound || !strings.Contains(body, "not_found") {
		t.Errorf("loopback, unknown terminal path: %d %s; want 404 not_found", code, body)
	}
}

// ⑨ An app webview may not open this socket by its scheme alone — the door
// it gets is a proven pairing credential.
//
// The mobile companion (GDK-865) runs inside a WKWebView whose origin is a
// custom scheme. Its webview-JS half still has no way in: a webview
// WebSocket can neither omit that Origin nor set an Authorization header,
// so the identity alone dies at the guard and no bearer dies at the gate.
// The phone dials natively — a real Authorization header — which is ⑤
// above, and since GDK-1120 that native dial may also carry the
// plugin-stamped `Origin: tauri://localhost` (tauri-plugin-http adds it to
// every native request with no way to omit it, which had made the packaged
// phone read-only against every serve).
//
// The original pin (2026-0.18) was "never teach allowedOrigin about custom
// schemes — that hands anyone's webview a shell". That clause survives
// intact: allowedOrigin still rejects every non-http(s) scheme, and the
// exemption that admits the app (PairedAppOriginExempt) validates the
// request's own Bearer, which a hostile page in a webview cannot present.
// Revised 2026-08-29 (GDK-1120): rows below prove the surviving rejections —
// identity without a credential, wrong-scope credential (GDK-863), lookalike
// identities with a good credential — and the last block proves the one
// admitted shape. FAIL-first: on the pre-fix source the admitted shape was
// 403 (measured live in GDK-1116's round: `forbidden origin
// "tauri://localhost"` in the serve log, and this test's own prior form).
func TestTerminalWebviewOriginCannotOpenTheSocket(t *testing.T) {
	srv, _, dir := termServer(t)
	toks := seedStore(t, dir,
		seedToken{"phone", pairing.ScopeTerminal},
		seedToken{"laptop", pairing.ScopeServe})
	tok, serveTok := toks[0], toks[1]
	id := createSession(t, srv, mirrorHost, tok)

	u := "ws" + strings.TrimPrefix(srv.URL, "http") + termBase + "sessions/" + id + "/ws/"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dial := func(origin, bearer string) (*websocket.Conn, *http.Response, error) {
		hdr := http.Header{}
		if bearer != "" {
			hdr.Set("Authorization", "Bearer "+bearer)
		}
		hdr.Set("Origin", origin)
		return websocket.Dial(ctx, u, &websocket.DialOptions{
			HTTPHeader: hdr,
			HTTPClient: termClient(mirrorHost),
		})
	}

	// Still refused: the webview identity with no credential (what hostile
	// webview JS can produce), the app identity on a wrong-scope token (a
	// serve token never learns where the shell is — GDK-863), and every
	// lookalike even with a good token.
	for _, c := range []struct{ origin, bearer string }{
		{"tauri://localhost", ""},
		{"tauri://localhost", serveTok},
		{"capacitor://localhost", tok},
		{"null", tok},
		{"tauri://" + mirrorHost, tok},
	} {
		conn, resp, err := dial(c.origin, c.bearer)
		if err == nil {
			conn.CloseNow()
			t.Fatalf("Origin %q bearer %q opened the terminal socket; want it refused", c.origin, c.bearer)
		}
		if resp == nil || resp.StatusCode != http.StatusForbidden {
			code := 0
			if resp != nil {
				code = resp.StatusCode
			}
			t.Fatalf("Origin %q bearer %q: status %d (%v); want 403", c.origin, c.bearer, code, err)
		}
	}

	// The one admitted shape: the app identity carrying its own
	// terminal-scope pairing Bearer (the packaged phone, GDK-1120).
	conn, resp, err := dial("tauri://localhost", tok)
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("app origin with terminal bearer refused: status %d (%v); want the socket open", code, err)
	}
	conn.CloseNow()
}

// ⑭ GDK-995: the window that hosts a terminal names its workspace to the
// shell it starts. The server already knows which board the window shows
// (s.profile); the session must carry that as GADAK_WORKSPACE so a bare
// `gadak` typed in the pane resolves to the pane's own workspace — even when
// the serve process inherited some other GADAK_WORKSPACE, which workspace
// mode makes real (one server per profile in one process). Root serializes
// as "default", which canonProfile maps back to root when the child reads
// it. The same create also starts an unconfigured session in the user's
// home, not the serve process's cwd (the profile state dir).
//
// The markers only match after the shell expands the variable: the typed
// command echoes back with the literal $GADAK_WORKSPACE / $PWD, which does
// not contain either expected value.
func TestTerminalSessionNamesItsWorkspace(t *testing.T) {
	home, homeErr := os.UserHomeDir()
	for _, tc := range []struct {
		name    string
		profile string
		want    string
	}{
		{"named profile", "work", "work"},
		{"root server", "", "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var srv *httptest.Server
			if tc.profile == "" {
				srv, _, _ = termServer(t)
			} else {
				srv = termWorkspaceServer(t, tc.profile)
			}
			id := createSession(t, srv, "", "")
			c, _, err := dialTerminal(t, srv, id, "", "")
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer c.CloseNow()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := c.Write(ctx, websocket.MessageBinary, []byte("echo \"gk995env=$GADAK_WORKSPACE\"\n")); err != nil {
				t.Fatal(err)
			}
			readUntilMarker(t, c, "gk995env="+tc.want)
			if homeErr != nil {
				t.Logf("os.UserHomeDir: %v — cwd default unpinned in this environment", homeErr)
				return
			}
			if err := c.Write(ctx, websocket.MessageBinary, []byte("echo \"gk995pwd=$PWD\"\n")); err != nil {
				t.Fatal(err)
			}
			readUntilMarker(t, c, "gk995pwd="+home)
		})
	}
}

// ⑮ GDK-915: a live terminal socket's goroutines are in the cancel tree that
// Shutdown fires. The hard case is a stalled client — attached but no longer
// draining: the shell's death makes the server want to write the end frame
// and that write, plus the client→server Read, park. Rooted at
// context.Background() they outlived Shutdown; parented on jobsCtx, jobsCancel
// frees them. The client here deliberately stops reading after the first
// frame to reproduce it.
//
// The deadline discriminates rather than just bounds: measured, the fix drains
// the frames ~55ms after h.Close() returns, while context.Background() lets
// them linger ~5s (a write/read that only a socket timeout eventually frees).
// 2s sits with wide margin on both sides, so this fails on a regression to
// Background and does not flake on the fix.
func TestTerminalSocketGoroutinesStopOnShutdown(t *testing.T) {
	srv, h, _ := termServer(t)
	id := createSession(t, srv, "", "")

	c, _, err := dialTerminal(t, srv, id, "", "")
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.CloseNow()
	// One read so the server side is fully in its select loop, then stall:
	// this client never reads again, so the server's end-frame write has
	// nobody draining it.
	rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, _, _ = c.Read(rctx)
	rcancel()

	liveSocketFrames := func() int {
		buf := make([]byte, 1<<20)
		dump := string(buf[:runtime.Stack(buf, true)])
		return strings.Count(dump, "terminalReadLoop") + strings.Count(dump, "handleTerminalWS")
	}
	if liveSocketFrames() == 0 {
		t.Fatal("no socket goroutines while attached — the test is not exercising the path")
	}

	if err := h.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	// Close returned; the socket goroutines must now drain promptly.
	deadline := time.Now().Add(2 * time.Second)
	for {
		n := liveSocketFrames()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d terminal socket goroutine frame(s) survived Shutdown (GDK-915 leak)", n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ⑯ GDK-1158: the issue-binding route. A claim that lands in a pane's shell
// is reflected into the session it ran in — the pane's own `gadak claim`
// POSTs here over loopback. The route is plumbing: it never validates the
// key against the mirror or the origin (the truth of a key is origin's), it
// sits behind the same sub-mux gate and the same ownership rule as DELETE,
// and it answers with the refreshed Info row the list surface already
// serves.
// GDK-1195: the rename route is the issue binding's sibling — same body
// shape, same ownership rule, the Info row back — and it leaves issue_key
// alone, because the card-to-shell join reads the key, not the label.
func TestTerminalRename(t *testing.T) {
	srv, _, _ := termServer(t)
	id := createSession(t, srv, "", "")
	if code, body := termRequest(t, srv, http.MethodPost, termBase+"sessions/"+id+"/issue/", `{"issue_key":"GDK-1195"}`, "", ""); code != http.StatusOK {
		t.Fatalf("bind: %d %s", code, body)
	}
	code, body := termRequest(t, srv, http.MethodPost, termBase+"sessions/"+id+"/name/", `{"name":" fix-tax "}`, "", "")
	if code != http.StatusOK {
		t.Fatalf("rename: %d %s", code, body)
	}
	var info term.Info
	if err := json.Unmarshal([]byte(body), &info); err != nil {
		t.Fatalf("rename body %s: %v", body, err)
	}
	if info.Name != "fix-tax" || info.IssueKey != "GDK-1195" || info.Seq < 1 {
		t.Fatalf("rename answered name=%q issue_key=%q seq=%d", info.Name, info.IssueKey, info.Seq)
	}
	code, body = termRequest(t, srv, http.MethodPost, termBase+"sessions/"+id+"/name/", `{"name":""}`, "", "")
	if code != http.StatusOK || strings.Contains(body, `"name"`) {
		t.Fatalf("clear: %d %s", code, body)
	}
	if code, _ := termRequest(t, srv, http.MethodPost, termBase+"sessions/nope/name/", `{"name":"x"}`, "", ""); code != http.StatusNotFound {
		t.Fatalf("unknown session: %d, want 404", code)
	}
}

// GDK-1388: a shell opened from an issue is that issue's shell from its
// first prompt — the create body carries the key (and optionally a name),
// and the list row shows both without any claim having run.
func TestTerminalCreateBindsIssueAndName(t *testing.T) {
	srv, _, _ := termServer(t)
	code, body := termRequest(t, srv, http.MethodPost, termBase+"sessions/", `{"cols":80,"rows":24,"issue_key":" GDK-1388 ","name":"from the card"}`, "", "")
	if code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create: %d %s", code, body)
	}
	var doc struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil || doc.ID == "" {
		t.Fatalf("create body %s: %v", body, err)
	}
	t.Cleanup(func() { termRequest(t, srv, http.MethodDelete, termBase+"sessions/"+doc.ID+"/", "", "", "") })
	code, body = termRequest(t, srv, http.MethodGet, termBase+"sessions/", "", "", "")
	if code != http.StatusOK {
		t.Fatalf("list: %d %s", code, body)
	}
	var list struct {
		Sessions []term.Info `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatal(err)
	}
	for _, row := range list.Sessions {
		if row.ID == doc.ID {
			if row.IssueKey != "GDK-1388" || row.Name != "from the card" {
				t.Fatalf("row issue_key=%q name=%q", row.IssueKey, row.Name)
			}
			return
		}
	}
	t.Fatalf("no row for %s: %s", doc.ID, body)
}

func TestTerminalIssueBinding(t *testing.T) {
	srv, _, _ := termServer(t)
	id := createSession(t, srv, "", "")

	// Bind: the answer is the updated Info row, issue_key included.
	code, body := termRequest(t, srv, http.MethodPost, termBase+"sessions/"+id+"/issue/", `{"issue_key":"GDK-1153"}`, "", "")
	if code != http.StatusOK {
		t.Fatalf("bind: %d %s", code, body)
	}
	var info term.Info
	if err := json.Unmarshal([]byte(body), &info); err != nil {
		t.Fatalf("bind body %s: %v", body, err)
	}
	if info.ID != id || info.IssueKey != "GDK-1153" {
		t.Fatalf("bind answered id=%q issue_key=%q", info.ID, info.IssueKey)
	}

	// The list row carries it — that is the whole point of the binding.
	code, body = termRequest(t, srv, http.MethodGet, termBase+"sessions/", "", "", "")
	if code != http.StatusOK {
		t.Fatalf("list: %d %s", code, body)
	}
	var doc struct {
		Sessions []term.Info `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("list body %s: %v", body, err)
	}
	found := false
	for _, row := range doc.Sessions {
		if row.ID == id {
			found = true
			if row.IssueKey != "GDK-1153" {
				t.Fatalf("list row issue_key=%q; want GDK-1153", row.IssueKey)
			}
		}
	}
	if !found {
		t.Fatalf("list after bind has no row for %s: %s", id, body)
	}

	// An empty key clears; omitempty drops the field from the answer.
	code, body = termRequest(t, srv, http.MethodPost, termBase+"sessions/"+id+"/issue/", `{"issue_key":""}`, "", "")
	if code != http.StatusOK {
		t.Fatalf("clear: %d %s", code, body)
	}
	if strings.Contains(body, "issue_key") {
		t.Fatalf("clear answer still carries issue_key: %s", body)
	}

	// An unknown session id is the same 404 shape DELETE answers.
	code, body = termRequest(t, srv, http.MethodPost, termBase+"sessions/deadbeef/issue/", `{"issue_key":"GDK-1"}`, "", "")
	if code != http.StatusNotFound || !strings.Contains(body, "not_found") {
		t.Fatalf("bind unknown id: %d %s; want 404 not_found", code, body)
	}

	// A malformed body is a 400 before the session is consulted.
	code, body = termRequest(t, srv, http.MethodPost, termBase+"sessions/"+id+"/issue/", `not json`, "", "")
	if code != http.StatusBadRequest || !strings.Contains(body, "invalid_body") {
		t.Fatalf("bind bad body: %d %s; want 400 invalid_body", code, body)
	}

	// Gate and ownership parity with the neighbor routes: a non-local
	// tokenless caller is answered by the gate (⑬'s rule), and another
	// token's session is a 404, never a 403 that names it (⑥'s rule).
	srv2, _, dir := termServer(t)
	seedStore(t, dir, seedToken{"pane", pairing.ScopeTerminal})
	code, body = termRequest(t, srv2, http.MethodPost, termBase+"sessions/abc123/issue/", `{"issue_key":"GDK-1"}`, remoteIPHost, "")
	if code != http.StatusUnauthorized || !strings.Contains(body, "pairing_rejected") {
		t.Fatalf("bind, non-local without bearer: %d %s; want 401 pairing_rejected (the gate)", code, body)
	}
	toks := seedStore(t, dir,
		seedToken{"pane-a", pairing.ScopeTerminal},
		seedToken{"pane-b", pairing.ScopeTerminal})
	idA := createSession(t, srv2, mirrorHost, toks[0])
	code, _ = termRequest(t, srv2, http.MethodPost, termBase+"sessions/"+idA+"/issue/", `{"issue_key":"GDK-1"}`, mirrorHost, toks[1])
	if code != http.StatusNotFound {
		t.Fatalf("another token bound a session it did not open: %d; want 404", code)
	}
	code, body = termRequest(t, srv2, http.MethodPost, termBase+"sessions/"+idA+"/issue/", `{"issue_key":"GDK-1153"}`, mirrorHost, toks[0])
	if code != http.StatusOK {
		t.Fatalf("own token bind: %d %s; want 200", code, body)
	}
}

// ── the tailnet owner (GDK-1972) ────────────────────────────────────────────

// ownerHost is a policy-admitted DNS name: the shape `tailscale serve`
// forwards, admitted by the probe-sourced MagicDNS entry the way the runbook
// sets up. ownerLogin is the account that owns the node, as Self.UserID's
// User-map entry reports it (host_policy.go).
const (
	ownerHost  = "vps.example.ts.net:7777"
	ownerLogin = "owner@example.com"
)

// ownerPolicy is the fixture all GDK-1972 tests share: the probe's DNS name
// on the policy plus the probe's owner login, exactly what serve installs.
func ownerPolicy(owner string) *HostPolicy {
	return NewHostPolicy(nil, nil, "vps.example.ts.net").WithTailscaleOwner(owner)
}

// viewerTermRequest is termRequest plus the Tailscale-User-Login header a
// `tailscale serve` proxy stamps (viewer.go). The test listener's peers are
// loopback, so viewerFrom reads the attestation the way it does in
// production behind the proxy; an optional Bearer rides along so a test can
// state the precedence rule (the Bearer path wins when one is present).
func viewerTermRequest(t *testing.T, srv *httptest.Server, method, path, body, host, login, token string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Tailscale-User-Login", login)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := termClient(host).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 4096)
	n, _ := resp.Body.Read(buf)
	return resp.StatusCode, string(buf[:n])
}

// ⑰ GDK-1972, rule A: a viewer the tailscale daemon verified whose login is
// this node's owner's login opens the shell with no Bearer — same Tailscale
// account, same person as the CLI user (decision 0003, one node out). The
// credential is a token id of its own ("tailnet:<login>"), so the ownership
// rules (terminalOwns/terminalVisible compare ids) keep each viewer's
// sessions apart the way they keep tokens apart.
func TestTerminalOwnerViewerOpensShellWithoutBearer(t *testing.T) {
	srv, h, _ := termServer(t)
	h.SetHostPolicy(ownerPolicy(ownerLogin))

	code, body := viewerTermRequest(t, srv, http.MethodPost, termBase+"sessions/", `{"cols":90,"rows":30}`, ownerHost, ownerLogin, "")
	if code != http.StatusOK {
		t.Fatalf("owner viewer create, no Bearer: %d %s; want 200", code, body)
	}
	var doc terminalSessionDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("create body %s: %v", body, err)
	}
	sess, err := h.s.terminalManager().Get(doc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := sess.TokenID(); got != "tailnet:"+ownerLogin {
		t.Fatalf("session TokenID = %q, want tailnet:%s", got, ownerLogin)
	}

	// The login arrives in whatever case the proxy stamped; one spelling of
	// the owner must not fork identities (the comparison folds, the id is
	// the lower-cased login).
	code, body = viewerTermRequest(t, srv, http.MethodGet, termBase+"sessions/", "", ownerHost, "Owner@Example.com", "")
	if code != http.StatusOK || !strings.Contains(body, doc.ID) {
		t.Fatalf("owner viewer list, other case: %d %s; want the session listed", code, body)
	}

	// And the owner may reap what it opened, like any credential holder.
	code, body = viewerTermRequest(t, srv, http.MethodDelete, termBase+"sessions/"+doc.ID+"/", "", ownerHost, ownerLogin, "")
	if code != http.StatusNoContent {
		t.Fatalf("owner viewer delete: %d %s; want 204", code, body)
	}
}

// ⑰b A verified viewer that is NOT the owner is refused by name — one row
// in the gate's table with its own wire code, so the phone can say which
// account to sign in as instead of a generic refusal.
func TestTerminalOtherViewerIsRefusedByName(t *testing.T) {
	srv, h, dir := termServer(t)
	h.SetHostPolicy(ownerPolicy(ownerLogin))
	seedStore(t, dir, seedToken{"pane", pairing.ScopeTerminal})

	code, body := viewerTermRequest(t, srv, http.MethodPost, termBase+"sessions/", `{"cols":90,"rows":30}`, ownerHost, "stranger@example.com", "")
	if code != http.StatusForbidden || !strings.Contains(body, "viewer_rejected") {
		t.Fatalf("non-owner viewer: %d %s; want 403 viewer_rejected", code, body)
	}

	// A Bearer, when present, takes the token path unchanged: a paired
	// non-owner still opens its shell under the token's hash — the viewer
	// mismatch must not poison a valid credential.
	tok, meta, err := pairing.MintScoped(dir, "pane-stranger", pairing.ScopeTerminal, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	code, body = viewerTermRequest(t, srv, http.MethodPost, termBase+"sessions/", `{"cols":90,"rows":30}`, ownerHost, "stranger@example.com", tok)
	if code != http.StatusOK {
		t.Fatalf("non-owner viewer with terminal Bearer: %d %s; want 200", code, body)
	}
	var doc terminalSessionDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	sess, err := h.s.terminalManager().Get(doc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := sess.TokenID(); got != meta.Hash {
		t.Fatalf("session TokenID = %q, want the token's hash %s", got, meta.Hash)
	}
}

// ⑰c The header only counts when the peer is this machine — viewerFrom's
// rule, restated at the gate. A direct connection that stamps the owner's
// login itself gets the old answers, not rule A.
func TestTerminalViewerHeaderFromUntrustedPeerIsIgnored(t *testing.T) {
	_, h, dir := termServer(t)
	h.SetHostPolicy(ownerPolicy(ownerLogin))
	seedStore(t, dir, seedToken{"pane", pairing.ScopeTerminal})

	r := httptest.NewRequest(http.MethodPost, termBase+"sessions/", nil)
	r.Host = ownerHost
	r.RemoteAddr = "192.0.2.9:50000" // TEST-NET: not this machine
	r.Header.Set("Tailscale-User-Login", ownerLogin)
	rec := httptest.NewRecorder()
	if _, ok := h.s.terminalGate(rec, r); ok {
		t.Fatal("untrusted peer stamped the owner's login and passed the gate")
	}
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "pairing_rejected") {
		t.Fatalf("untrusted peer: %d %s; want 401 pairing_rejected (the old rule, header ignored)", rec.Code, rec.Body.String())
	}
}

// ⑰d A node with no owner login (tagged, or the probe learned nothing)
// keeps the old table entire: a verified viewer is not a door there.
func TestTerminalTaggedNodeKeepsBearerRules(t *testing.T) {
	srv, h, dir := termServer(t)
	h.SetHostPolicy(ownerPolicy("")) // tagged node: probe answered "" for the owner
	seedStore(t, dir, seedToken{"pane", pairing.ScopeTerminal})

	code, body := viewerTermRequest(t, srv, http.MethodPost, termBase+"sessions/", `{"cols":90,"rows":30}`, ownerHost, ownerLogin, "")
	if code != http.StatusUnauthorized || !strings.Contains(body, "pairing_rejected") {
		t.Fatalf("owner login, empty policy owner: %d %s; want 401 pairing_rejected (the old rule)", code, body)
	}
}

// ⑰e Two viewers' sessions stay apart: the token id is per-login, so the
// session one owner opened is invisible to another — ⑥'s rule carried to
// the tailnet credential. The policy is re-pointed mid-test because one
// node has one owner; two owners is two nodes looking at the same shape.
func TestTerminalTailnetSessionsAreScopedToTheirLogin(t *testing.T) {
	srv, h, _ := termServer(t)
	h.SetHostPolicy(ownerPolicy("a@example.com"))
	code, body := viewerTermRequest(t, srv, http.MethodPost, termBase+"sessions/", `{"cols":90,"rows":30}`, ownerHost, "a@example.com", "")
	if code != http.StatusOK {
		t.Fatalf("a@example.com create: %d %s", code, body)
	}
	var doc terminalSessionDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}

	// b is not this node's owner: refused before any session is consulted.
	if code, body := viewerTermRequest(t, srv, http.MethodGet, termBase+"sessions/", "", ownerHost, "b@example.com", ""); code != http.StatusForbidden || !strings.Contains(body, "viewer_rejected") {
		t.Fatalf("b@example.com list under a's policy: %d %s; want 403 viewer_rejected", code, body)
	}
	// b's own node: b is the owner there, and a's session is still not b's.
	h.SetHostPolicy(ownerPolicy("b@example.com"))
	code, body = viewerTermRequest(t, srv, http.MethodGet, termBase+"sessions/", "", ownerHost, "b@example.com", "")
	if code != http.StatusOK || !strings.Contains(body, `"sessions":[]`) {
		t.Fatalf("b@example.com list under b's policy: %d %s; want an empty list", code, body)
	}
	// The machine's own user still sees everything (decision 0003).
	code, body = termRequest(t, srv, http.MethodGet, termBase+"sessions/", "", "", "")
	if code != http.StatusOK || !strings.Contains(body, doc.ID) {
		t.Fatalf("loopback list: %d %s; want a's session visible", code, body)
	}
}

// ⑰g GDK-1973: the declared name is attribution, never authority. A
// request carrying X-Gadak-Actor-Name equal to the owner's login — the
// most flattering possible declaration — still gets the gate's old answer:
// the gate reads attested viewers and pairing tokens, and terminal.go never
// references the header.
func TestTerminalGateIgnoresDeclaredActorName(t *testing.T) {
	srv, h, dir := termServer(t)
	h.SetHostPolicy(ownerPolicy(ownerLogin))
	seedStore(t, dir, seedToken{"pane", pairing.ScopeTerminal})

	req, err := http.NewRequest(http.MethodPost, srv.URL+termBase+"sessions/", strings.NewReader(`{"cols":90,"rows":30}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = ownerHost
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gadak-Actor-Name", ownerLogin)
	resp, err := termClient(ownerHost).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 4096)
	n, _ := resp.Body.Read(buf)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(buf[:n]), "pairing_rejected") {
		t.Fatalf("declared owner login: %d %s; want 401 pairing_rejected (the header is not a credential)", resp.StatusCode, string(buf[:n]))
	}
}

// ⑰f The revoke poll must leave the owner's shell alone. The watch closes
// sessions whose token id the pairing store no longer answers for — and a
// tailnet id is not a token, so without the prefix skip the poll would cut
// the owner's shell one tick (2s) after it opened. Same shape as ⑧: the
// interval is shortened, the contract is "alive past three ticks".
func TestTerminalRevokeWatchLeavesOwnerSessionsAlone(t *testing.T) {
	prev := terminalPollInterval
	terminalPollInterval = 50 * time.Millisecond
	t.Cleanup(func() { terminalPollInterval = prev })

	srv, h, _ := termServer(t)
	h.SetHostPolicy(ownerPolicy(ownerLogin))
	code, body := viewerTermRequest(t, srv, http.MethodPost, termBase+"sessions/", `{"cols":90,"rows":30}`, ownerHost, ownerLogin, "")
	if code != http.StatusOK {
		t.Fatalf("owner viewer create: %d %s", code, body)
	}
	var doc terminalSessionDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	// Three ticks of the shortened interval, then the session must still
	// be listed for the same owner — a paired token's session would be
	// gone inside the first tick (⑧).
	time.Sleep(3 * terminalPollInterval)
	code, body = viewerTermRequest(t, srv, http.MethodGet, termBase+"sessions/", "", ownerHost, ownerLogin, "")
	if code != http.StatusOK || !strings.Contains(body, doc.ID) {
		t.Fatalf("owner session after three revoke ticks: %d %s; want it still listed", code, body)
	}
	if _, err := h.s.terminalManager().Get(doc.ID); err != nil {
		t.Fatalf("owner session left the manager: %v", err)
	}
}
