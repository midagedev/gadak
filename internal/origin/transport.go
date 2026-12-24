package origin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/confluence"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/pairing"
)

// handlerTransport sends the Jira client's HTTP requests to an in-process
// http.Handler. Nothing leaves the process: there is no dial, no TLS, and
// no site origin.
//
// internal/jira/write.go MediaRef copies c.HTTP.Transport onto its
// no-follow client, so this injection reaches that path too.
type handlerTransport struct {
	h http.Handler
	// actor/actorName stamp X-Issuetap-Actor/-Name on requests bound for
	// the embedded issuetap origin (GDK-586). Empty keeps the identity the
	// origin already infers from the in-process Basic credential.
	actor     string
	actorName string
	// actorKind stamps X-Issuetap-Actor-Type: person when the acting
	// identity is a person (GDK-1973 — issuetap then provisions the account
	// as a human). agent/"" sends nothing: the header's absence is the
	// agent default, so pre-person requests are byte-identical.
	actorKind string
}

// viewerActorKey is the context key for the per-request viewer actor
// (GDK-1966). The value is a viewerActorPair because contexts carry one
// value per key and the name rides with the slug.
type viewerActorCtxKey struct{}

type viewerActorPair struct {
	slug string
	name string
	kind string
}

// WithViewerActor carries a per-request acting identity as this context's
// own: the server package derives it from headers it trusts (viewer.go) and
// handlerTransport stamps it over the session actor for the requests riding
// this context — one person's write attributed to that person, not to
// whatever agent the process was started as. kind is config.ActorKindPerson
// or Agent, and rides with the slug so X-Issuetap-Actor-Type follows the
// override (GDK-1973). Only the embedded transport honors it: a paired
// serve forwards requests this process did not witness the peer of, and its
// own session actor is the truth there.
func WithViewerActor(ctx context.Context, slug, name, kind string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, viewerActorCtxKey{}, viewerActorPair{slug: slug, name: name, kind: kind})
}

// viewerActorFrom reads the override, reporting false when the context
// carries none (or carries an empty slug — no identity, no stamp).
func viewerActorFrom(ctx context.Context) (slug, name, kind string, ok bool) {
	if ctx == nil {
		return "", "", "", false
	}
	if v, ok := ctx.Value(viewerActorCtxKey{}).(viewerActorPair); ok && v.slug != "" {
		return v.slug, v.name, v.kind, true
	}
	return "", "", "", false
}

// ViewerActorFrom is viewerActorFrom exported for the server package's
// tests — the one way to read back what withViewerActor attached without
// driving a full origin write. Same shape as TransportIsEmbedded: a test
// seam, not a second production reader.
func ViewerActorFrom(ctx context.Context) (slug, name, kind string, ok bool) {
	return viewerActorFrom(ctx)
}

func (t *handlerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t == nil || t.h == nil {
		return nil, errors.New("origin: nil handler transport")
	}
	if req == nil {
		return nil, errors.New("origin: nil request")
	}
	actor, actorName, actorKind := t.actor, t.actorName, t.actorKind
	// The viewer override (GDK-1966) wins for this one request; an empty
	// override is no override, and falls back to the session actor.
	if slug, name, kind, ok := viewerActorFrom(req.Context()); ok {
		actor, actorName, actorKind = slug, name, kind
	}
	if actor != "" {
		// The request never leaves the process, and the jira client builds
		// one request per call, so stamping in place cannot race a reuse.
		req.Header.Set("X-Issuetap-Actor", actor)
		if actorName != "" {
			req.Header.Set("X-Issuetap-Actor-Name", actorName)
		}
		if actorKind == config.ActorKindPerson {
			req.Header.Set("X-Issuetap-Actor-Type", config.ActorKindPerson)
		}
	}
	return serveStreaming(t.h, req), nil
}

// serveStreaming runs an in-process handler and hands back the response
// while its body is still being written. httptest.NewRecorder buffers the
// whole response first, which is fine for a JSON document and wrong for
// attachment bytes: a built-in origin holds files a real workspace's size
// (measured: largest 884 MiB), and buffering one whole is exactly the
// ceiling GDK-1617 removed on the origin side.
//
// The handler runs on its own goroutine writing into a pipe, so the caller
// reads at its own pace and the handler blocks until it does. The caller
// MUST close the body — that is what unblocks a handler mid-write — which
// every path through http.Client already does.
func serveStreaming(h http.Handler, req *http.Request) *http.Response {
	pr, pw := io.Pipe()
	rw := &pipeResponseWriter{hdr: http.Header{}, pw: pw, ready: make(chan struct{})}
	go func() {
		defer func() {
			rw.start(http.StatusOK) // a handler that wrote nothing still has a status
			// CloseWithError so a reader mid-body sees the panic rather
			// than a clean EOF that looks like a short file — and then
			// stop. Re-panicking here kills the process: this goroutine
			// has nothing above it, where the recorder this replaced ran
			// the handler on the caller's stack, inside net/http's own
			// recover. A store panic used to cost one dropped request.
			if p := recover(); p != nil {
				log.Printf("origin: handler panic: %v\n%s", p, debug.Stack())
				pw.CloseWithError(fmt.Errorf("origin: handler panic: %v", p))
				return
			}
			pw.Close()
		}()
		h.ServeHTTP(rw, req)
	}()
	<-rw.ready
	res := &http.Response{
		StatusCode:    rw.code,
		Status:        fmt.Sprintf("%d %s", rw.code, http.StatusText(rw.code)),
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        rw.hdr,
		Body:          pr,
		Request:       req,
		ContentLength: -1,
	}
	if n, err := strconv.ParseInt(rw.hdr.Get("Content-Length"), 10, 64); err == nil {
		res.ContentLength = n
	}
	return res
}

// pipeResponseWriter is the handler's side of that pipe. Headers and status
// are frozen at the first Write or WriteHeader, which is when ready closes
// and the caller gets its *http.Response.
type pipeResponseWriter struct {
	hdr   http.Header
	pw    *io.PipeWriter
	code  int
	once  sync.Once
	ready chan struct{}
}

func (w *pipeResponseWriter) Header() http.Header { return w.hdr }

func (w *pipeResponseWriter) WriteHeader(code int) { w.start(code) }

func (w *pipeResponseWriter) Write(b []byte) (int, error) {
	w.start(http.StatusOK)
	return w.pw.Write(b)
}

func (w *pipeResponseWriter) Flush() {}

func (w *pipeResponseWriter) start(code int) {
	w.once.Do(func() {
		w.code = code
		close(w.ready)
	})
}

// serveOriginTransport rewrites a site-relative Jira/Confluence request
// onto a gadak serve's origin passthrough. Inner rt is DefaultTransport
// so this RoundTrip cannot recurse into the same Client.
//
// bearer carries a pairing device token when the target serve has the
// pairing gate on (GDK-433); scheme extends the historical loopback http
// dial to an https endpoint (tailscale serve). Both empty is the
// pre-pairing shape: byte-identical behavior on the disabled path.
type serveOriginTransport struct {
	host   string
	scheme string
	bearer string
	// actor/actorName stamp X-Issuetap-Actor/-Name on the rewritten request
	// (GDK-586). The serve passthrough forwards them, so a CLI routing
	// through its live serve attributes to its own agent, not the serve's
	// identity. Empty sends nothing. actorKind rides the same way (GDK-1973):
	// person stamps X-Issuetap-Actor-Type, so the home origin provisions the
	// account as a human; agent/"" sends nothing.
	actor     string
	actorName string
	actorKind string
	rt        http.RoundTripper
}

// newRemoteOriginTransport builds the passthrough transport for a paired
// remote serve: endpoint is the advertised serve URL (http or https) and
// bearer the device token from the pairing offer. This is the DC-PAT
// shape — Authorization: Bearer — not the Cloud Basic email:token, and it
// replaces whatever Authorization the client set, which never leaves this
// transport anyway.
func newRemoteOriginTransport(endpoint, bearer string) (*serveOriginTransport, error) {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return nil, fmt.Errorf("origin: pairing endpoint: %w", err)
	}
	if u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("origin: pairing endpoint %q must be an http(s) URL", endpoint)
	}
	if strings.TrimPrefix(u.Path, "/") != "" {
		return nil, fmt.Errorf("origin: pairing endpoint %q must not carry a path", endpoint)
	}
	if bearer == "" {
		return nil, errors.New("origin: pairing transport needs a token")
	}
	return &serveOriginTransport{host: u.Host, scheme: u.Scheme, bearer: bearer, rt: http.DefaultTransport}, nil
}

// TransportIsEmbedded reports whether c talks to an in-process issuetap
// handler. Tests use this instead of naming the unexported type.
func TransportIsEmbedded(rt http.RoundTripper) bool {
	_, ok := rt.(*handlerTransport)
	return ok
}

// TransportIsServe reports whether c talks to a live serve passthrough.
func TransportIsServe(rt http.RoundTripper) bool {
	_, ok := rt.(*serveOriginTransport)
	return ok
}

func (t *serveOriginTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t == nil || t.rt == nil {
		return nil, errors.New("origin: nil serve transport")
	}
	if req == nil {
		return nil, errors.New("origin: nil request")
	}
	path := req.URL.Path
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := *req.URL
	u.Scheme = "http"
	if t.scheme != "" {
		u.Scheme = t.scheme
	}
	u.Host = t.host
	u.Path = RESTPrefix + path
	u.RawPath = ""
	if req.URL.RawPath != "" {
		raw := req.URL.RawPath
		if !strings.HasPrefix(raw, "/") {
			raw = "/" + raw
		}
		u.RawPath = RESTPrefix + raw
	}
	u.User = nil
	req2 := req.Clone(req.Context())
	req2.URL = &u
	req2.Host = t.host
	req2.RequestURI = ""
	if req2.Header == nil {
		req2.Header = make(http.Header)
	}
	if t.bearer != "" {
		req2.Header.Set("Authorization", "Bearer "+t.bearer)
	}
	if t.actor != "" {
		req2.Header.Set("X-Issuetap-Actor", t.actor)
		if t.actorName != "" {
			req2.Header.Set("X-Issuetap-Actor-Name", t.actorName)
		}
		if t.actorKind == config.ActorKindPerson {
			req2.Header.Set("X-Issuetap-Actor-Type", config.ActorKindPerson)
		}
	}
	resp, err := t.rt.RoundTrip(req2)
	// Local serve routing (scheme empty) stays the pre-pairing shape —
	// folding is only for a remote paired endpoint (GDK-453).
	if t.scheme == "" {
		return resp, err
	}
	return foldPairedRoundTrip(t, resp, err)
}

// PairingError is the remote-device first line for a failed home-serve
// round trip: cause and next action, no REST method/path. err, when set,
// is the typed client error the folded response would have produced —
// wrapped, not swallowed, so callers that classify on it (the sync pass's
// 501 degrades, ref's upgrade hint) keep seeing what they classify on.
//
// answer is set only by folds of a response (the 501 route-not-implemented
// sentence): it marks the error as the origin's answer so the client's Do
// loops skip the retry ladder (httppolicy.IsAnswer, GDK-1762) — the
// measured defect was every new verb on a paired workspace waiting out
// 1+2+4+8 s of backoff before the upgrade hint. Dial failures folded into
// a PairingError leave answer false and keep their retries: a transport
// error may heal; an answer will not change.
type PairingError struct {
	msg    string
	err    error
	answer bool
}

func (e *PairingError) Error() string {
	if e == nil {
		return ""
	}
	return e.msg
}

func (e *PairingError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

// Answer implements httppolicy's folded-answer marker; see the struct
// comment for which constructors set it.
func (e *PairingError) Answer() bool { return e != nil && e.answer }

func unreachableError(endpoint string) *PairingError {
	return &PairingError{
		msg: fmt.Sprintf("pairing: cannot reach the home serve at %s — is 'gadak serve' running on the home machine?", endpoint),
	}
}

func refusedError(reason string) *PairingError {
	switch reason {
	case string(pairing.ReasonRevoked):
		return &PairingError{
			msg: "pairing: this device's token was revoked on the home machine — pair again with a fresh offer (home: gadak pairing mint --label <new-device>)",
		}
	case string(pairing.ReasonExpired):
		return &PairingError{
			msg: "pairing: this device's token expired — ask the home machine for a fresh offer (gadak pairing mint), then run gadak init --pairing-code-stdin in this workspace",
		}
	default:
		return &PairingError{
			msg: "pairing: the home serve refused this device's token — mint a fresh offer on the home machine",
		}
	}
}

type pairedReject struct {
	endpoint string
	reason   string
}

var lastPairedReject atomic.Pointer[pairedReject]

func rememberPairedReject(endpoint, reason string) {
	lastPairedReject.Store(&pairedReject{endpoint: strings.TrimRight(endpoint, "/"), reason: reason})
}

func (t *serveOriginTransport) endpointURL() string {
	scheme := t.scheme
	if scheme == "" {
		scheme = "http"
	}
	return scheme + "://" + t.host
}

// pairedVersions remembers the gadak version each remote serve last
// reported in X-Gadak-Version (GDK-1273). Keyed by endpoint — a process
// can hold several paired workspaces, and one serve's version must not
// answer for another's.
var (
	pairedVersionsMu sync.Mutex
	pairedVersions   = map[string]string{}
)

func rememberPairedVersion(endpoint, version string) {
	pairedVersionsMu.Lock()
	pairedVersions[endpoint] = version
	pairedVersionsMu.Unlock()
}

// PairedServerVersion is the gadak version the serve at endpoint last
// reported on a response header, or "" when it never did. The pair-time
// record reads this right after VerifyPaired — the one round trip every
// pairing already makes — so the credential stores what the serve itself
// said, not a guess.
func PairedServerVersion(endpoint string) string {
	pairedVersionsMu.Lock()
	defer pairedVersionsMu.Unlock()
	return pairedVersions[strings.TrimRight(strings.TrimSpace(endpoint), "/")]
}

func foldPairedRoundTrip(t *serveOriginTransport, resp *http.Response, err error) (*http.Response, error) {
	ep := t.endpointURL()
	if err != nil {
		// A connection closed before any response is a bare EOF, never a
		// *net.OpError: a serve quitting or restarting answers that way, and
		// create then blamed a missing --project (GDK-1829). It is decided
		// here and not in isUnreachable, because past this point an EOF can
		// also be a JSON decoder reading an empty body.
		if isUnreachable(err) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, unreachableError(ep)
		}
		return nil, err
	}
	if resp == nil {
		return resp, err
	}
	// GDK-1273: every paired response can carry the home serve's version;
	// remember it so the pair-time record and the skew line read what the
	// serve itself last said.
	if v := strings.TrimSpace(resp.Header.Get("X-Gadak-Version")); v != "" {
		rememberPairedVersion(ep, v)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		rememberPairedReject(ep, peekPairingReason(resp))
	}
	// GDK-1273's common 501 point, once for every verb: a client newer
	// than its home serve dies on routes the serve predates with a bare
	// "does not implement" (measured 2026-09-01 on a paired workspace) —
	// true, and useless. The sentence names the serve and its version;
	// the typed client error rides inside so the callers that classify on
	// a 501 (the sync pass's degrade paths) are untouched. Local routing
	// (scheme "") keeps the raw response: same machine, same binary.
	if resp.StatusCode == http.StatusNotImplemented {
		return nil, unimplementedPairedRoute(ep, resp)
	}
	return resp, nil
}

// unimplementedPairedRoute turns a paired 501 into the sentence that names
// the fix, wrapping the typed error the response would have produced so
// errors.As classifiers still find it.
func unimplementedPairedRoute(endpoint string, resp *http.Response) *PairingError {
	v := strings.TrimSpace(resp.Header.Get("X-Gadak-Version"))
	if v == "" {
		if vv := PairedServerVersion(endpoint); vv != "" {
			v = vv
		}
	}
	body := peekBody(resp)
	msg := &PairingError{
		msg:    fmt.Sprintf("pairing: the home serve at %s does not implement this route — it may be older than this client (its gadak does not report a version); upgrade gadak on the home machine", endpoint),
		answer: true,
	}
	if v != "" {
		msg.msg = fmt.Sprintf("pairing: the home serve at %s (gadak %s) does not implement this route — it may be older than this client; upgrade gadak on the home machine", endpoint, v)
	}
	// The wiki and Jira clients each parse their own typed error out of a
	// response; the transport cannot return one, so it synthesizes the
	// right shape by the path the request carried.
	path := ""
	if resp.Request != nil && resp.Request.URL != nil {
		path = resp.Request.URL.Path
	}
	var doc struct {
		ErrorMessages []string `json:"errorMessages"`
	}
	_ = json.Unmarshal(body, &doc)
	if strings.Contains(path, "/wiki/") {
		msg.err = &confluence.APIError{Status: http.StatusNotImplemented, Body: strings.Join(doc.ErrorMessages, "; ")}
		if msg.err.(*confluence.APIError).Body == "" {
			msg.err.(*confluence.APIError).Body = string(body)
		}
		return msg
	}
	msg.err = &jira.APIError{Status: http.StatusNotImplemented, Messages: doc.ErrorMessages, Body: string(body)}
	return msg
}

// peekBody drains and closes a response body the caller is replacing,
// bounded, and hands the bytes back for one last look.
func peekBody(resp *http.Response) []byte {
	if resp.Body == nil {
		return nil
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	return data
}

func peekPairingReason(resp *http.Response) string {
	if resp == nil {
		return string(pairing.ReasonUnknown)
	}
	if h := strings.TrimSpace(resp.Header.Get("X-Gadak-Pairing")); h != "" {
		return h
	}
	if resp.Body == nil {
		return string(pairing.ReasonUnknown)
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(data))
	if readErr != nil {
		return string(pairing.ReasonUnknown)
	}
	var doc struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return string(pairing.ReasonUnknown)
	}
	if strings.TrimSpace(doc.Reason) != "" {
		return doc.Reason
	}
	return string(pairing.ReasonUnknown)
}

func isUnreachable(err error) bool {
	if err == nil {
		return false
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return true
	}
	var op *net.OpError
	if errors.As(err, &op) {
		return true
	}
	s := strings.ToLower(err.Error())
	// String sniffing is the fallback only where the error rides inside a
	// %v, not a %w. Go 1.26 wraps the HTTP/1 break as *net.OpError
	// (net/http transport.go: "connection broken: %w"), so errors.As above
	// catches dial-time failures (refused, no such host, unreachable,
	// server misbehaving) before this loop. What survives to here is
	// http2's retry error (h2_bundle.go "cannot retry err [%v]") — a %v
	// embed from writing a body onto an established connection, where the
	// reachable failures are a reset or a write timeout.
	for _, n := range []string{
		"connection reset",
		"i/o timeout",
	} {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

func isAuth(err error) bool {
	return errors.Is(err, jira.ErrAuth)
}

// IsPairingFailure reports a pairing/dial/auth failure that create must
// not relabel as a missing --project flag.
func IsPairingFailure(err error) bool {
	if err == nil {
		return false
	}
	var p *PairingError
	if errors.As(err, &p) {
		return true
	}
	return isAuth(err) || isUnreachable(err)
}

// FoldPairedError is the single owner of the remote-device pairing
// sentence. On a paired workspace, 401 and dial failures become a
// PairingError whose Error() is the first line a person should see.
// Other workspaces pass err through.
func FoldPairedError(cfg *config.Config, err error) error {
	if err == nil {
		return nil
	}
	rem, rerr := pairedRemote(cfg)
	if rerr != nil || rem == nil {
		return err
	}
	// A write that went out unanswered is not "cannot reach the home serve":
	// that sentence invites a second one (GDK-2134).
	if Unanswered(err) {
		return err
	}
	var p *PairingError
	if errors.As(err, &p) {
		return p
	}
	if isAuth(err) {
		reason := string(pairing.ReasonUnknown)
		if got := lastPairedReject.Load(); got != nil && strings.TrimRight(got.endpoint, "/") == strings.TrimRight(rem.Endpoint, "/") {
			reason = got.reason
		}
		return refusedError(reason)
	}
	if isUnreachable(err) {
		return unreachableError(strings.TrimRight(rem.Endpoint, "/"))
	}
	return err
}
