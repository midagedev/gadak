package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/midagedev/gadak/internal/attachcache"
	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/linear"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/store"
)

/* ── attachment bytes: local cache first, Jira only on a miss ── */

// Timeout limits silence, not the size of the file: the client is only used
// through origin.Stream (GDK-2135). No resumption.
// CheckRedirect refuses hops off uploads.linear.app (GDK-558): Go's default
// policy keeps Authorization on a subdomain redirect, which would send the
// Linear API key to *.uploads.linear.app. Jira fetches start on the site
// host, so their media redirects are unchanged.
var proxyClient = &http.Client{
	Timeout:       2 * time.Minute,
	CheckRedirect: proxyCheckRedirect,
}

// handleAttachment serves issue attachment bytes; handlePageAttachment serves
// a page's. Both are the same handler over the same cache and the same origin
// fallback — only the membership, origin and fetch lookups are kind-aware
// (GDK-1541) — so a second copy of the route body is what serveAttachment
// exists to prevent. handleArtifact/handlePageArtifact are the artifact
// siblings: same bytes, same cache, different response policy.
func (s *server) handleAttachment(w http.ResponseWriter, r *http.Request) {
	s.serveAttachment(w, r, r.PathValue("key"), r.PathValue("id"), false, false)
}

// handlePageAttachment is the pages/{key}/attachments/{id}/content/ route.
func (s *server) handlePageAttachment(w http.ResponseWriter, r *http.Request) {
	s.serveAttachment(w, r, r.PathValue("key"), r.PathValue("id"), true, false)
}

// handleArtifact is the {key}/attachments/{id}/artifact/ route:
// an HTML attachment served as a document, under the policy that makes it
// opaque-origin wherever it is opened.
func (s *server) handleArtifact(w http.ResponseWriter, r *http.Request) {
	s.serveAttachment(w, r, r.PathValue("key"), r.PathValue("id"), false, true)
}

// handlePageArtifact is the pages/{key}/attachments/{id}/artifact/ route.
func (s *server) handlePageArtifact(w http.ResponseWriter, r *http.Request) {
	s.serveAttachment(w, r, r.PathValue("key"), r.PathValue("id"), true, true)
}

// serveAttachment serves attachment bytes from the on-disk cache, falling back
// to the origin on a miss and caching what it fetches. key is the issue key,
// or the page key when page is set. An issue attachment's bytes are immutable
// upstream, so a hit is served with a long-lived validator; a wiki file's are
// not, so its hit is keyed by version and revalidated. Either way a cached
// attachment keeps working with no credential at all — which is how the bundled
// demo snapshot shows real images offline.
//
// artifact selects the response policy, never the byte path: the
// same cache, the same origin fetch, Range included — only the headers
// differ, and the route is gated on the mirror's mime row before any byte
// moves.
func (s *server) serveAttachment(w http.ResponseWriter, r *http.Request, key, id string, page, artifact bool) {
	// Membership first: a cached id must not be readable under another item's
	// key, and a site switch cannot serve leftover bytes for an item the new
	// mirror does not own. The artifact route's mime read runs the same join,
	// so it answers membership too — one query where the byte route needs
	// only the boolean.
	if artifact {
		if !s.attachmentIsHTML(r.Context(), key, id, page) {
			fail(w, http.StatusNotFound, "not_found")
			return
		}
	} else if !s.attachmentBelongsTo(r.Context(), key, id, page) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	owner := key
	if page {
		owner = pageOwner(key)
	}
	ck, err := s.attachmentKeyOf(r.Context(), key, id, page)
	if err != nil {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if s.cache != nil {
		if served := s.serveCached(w, r, ck, page, artifact); served {
			return
		}
	}

	cfg := s.config()
	// Pages are never Linear: their source is the wiki connector, so the
	// linear exemption from the credential gate cannot apply.
	linear := false
	if !page {
		sourceID, _, originErr := s.db.AttachmentOrigin(r.Context(), key, id)
		linear = originErr == nil && sourceID == "linear"
	}
	if !linear && !cfg.HasCredential() {
		fail(w, http.StatusConflict, "credential_required")
		return
	}

	// One request, one fetch (GDK-1616). The counter is the structure, not a
	// comment: every path below goes through this closure, so a second call
	// in the same request cannot reach the origin at all — it errors. The
	// double fetch it closes was real: the cache filled, refused the entry
	// for its size, and the handler fell through and fetched the same large
	// video again to stream it. In-process that is waste; on a paired serve
	// it is the file crossing the tailnet twice for one <video>.
	fetches := 0
	fetchOnce := func(hdr http.Header) (*http.Response, error) {
		fetches++
		if fetches > 1 {
			return nil, errDoubleFetch
		}
		return s.fetchAttachmentFor(r.Context(), cfg, key, id, hdr, page)
	}

	// A partial or conditional request still fills the cache when the object
	// could fit it, and only streams past the cache when it could not.
	//
	// Skipping the cache for every ranged request was the shape this round
	// first took, and it was wrong in the common case: a <video> opens with
	// `Range: bytes=0-` on Safari, so the first play of a cacheable file
	// would never cache — and if the warm pass (warmAttachments, detached and
	// capped at eight per open) was still filling that same file, the request
	// fetched it a second time in parallel. On a paired serve that is the
	// file crossing the network twice for one play. Filling first costs the
	// whole object once, and http.ServeContent then answers this range, and
	// every later seek, off the local file.
	//
	// The size is the origin's claim from the mirror, and the only thing it
	// is trusted for is this either/or: a file the cache could never keep is
	// streamed with the browser's Range passed through, which is the one
	// shape that cannot be served locally at all.
	pass := rangeHeaders(r)
	oversize := false
	if s.cache != nil && pass != nil {
		if cap := s.cache.MaxEntry(); cap > 0 {
			if size, err := s.attachmentSizeOf(r.Context(), key, id, page); err == nil && size > cap {
				oversize = true
			}
		}
	}
	if s.cache != nil && !(pass != nil && oversize) {
		log.Printf("server: attachment cache miss id=%s item=%s: %s", id, owner, s.cache.MissReason(ck, id))
		var upstream http.Header
		body, meta, err := s.cache.FillOrStream(ck, func() (io.ReadCloser, attachcache.Meta, error) {
			res, err := fetchOnce(nil)
			if err != nil {
				return nil, attachcache.Meta{}, err
			}
			upstream = res.Header
			return res.Body, attachcache.Meta{
				ContentType: contentTypeOf(res),
				Size:        res.ContentLength,
			}, nil
		})
		switch {
		case err == nil && body == nil:
			// On disk now: every later view is local, and a Range — this
			// request's included — is answered by http.ServeContent off the
			// file rather than by the origin.
			if s.serveCached(w, r, ck, page, artifact) {
				return
			}
			// The bytes were written and then could not be read back. This
			// request has spent its one fetch, and inventing a second is
			// the bug this round closed — say so instead.
			log.Printf("server: attachment cached but unreadable id=%s item=%s", id, owner)
			fail(w, http.StatusBadGateway, "attachment_unavailable")
			return
		case err == nil:
			// Too large to keep, and the bytes came back with the verdict.
			// Logged with the size: this is the one request shape that
			// re-reads the origin on every view, so it should be visible
			// when someone asks why a large video is slow twice.
			// A ranged request that got here asked for part of a file the
			// mirror said would fit and the origin then overran. The whole
			// object is in hand and the fetch is spent, so it is answered
			// whole: ignoring Range is a 200, which is allowed, and the next
			// request takes the pass-through path above once the size is
			// recorded.
			log.Printf("server: attachment too large to cache, streamed once id=%s item=%s bytes=%d ranged=%v", id, owner, meta.Size, pass != nil)
			defer body.Close()
			ct := meta.ContentType
			if ct == "" {
				ct = "application/octet-stream"
			}
			applyContentPolicy(w, r, artifact, ct)
			// The origin's own validator and range advertisement, so the
			// browser's next request can seek and revalidate.
			copyUpstreamHeaders(w, upstream, "Accept-Ranges", "ETag")
			if meta.Size > 0 {
				w.Header().Set("Content-Length", strconv.FormatInt(meta.Size, 10))
			}
			if _, err := io.Copy(w, body); err != nil {
				log.Printf("server: attachment stream: %v", err)
			}
			return
		default:
			failAttachmentFetch(w, err, "cache fill")
			return
		}
	}

	// No cache at all, or a ranged request for a file too large to cache:
	// stream from the origin and pass the browser's Range through so seeking
	// in a video works here too (GDK-1617).
	res, err := fetchOnce(pass)
	if err != nil {
		failAttachmentFetch(w, err, "proxy")
		return
	}
	defer res.Body.Close()

	streamOriginResponse(w, r, res, artifact)
}

// streamOriginResponse answers a pass-through origin response byte for byte:
// a 304 keeps its empty body and its validator (the artifact-vs-cache-control
// pair is deliberately NOT applyContentPolicy — a 304 must not grow
// Content-Type or the attachment guards), anything else takes the content
// policy, the origin's own length/range/validator headers, and the origin's
// status when it is not a plain 200. The no-cache and oversize-range paths
// stream different header sets, so they keep their own calls and only share
// the byte-writing shape.
func streamOriginResponse(w http.ResponseWriter, r *http.Request, res *http.Response, artifact bool) {
	if res.StatusCode == http.StatusNotModified {
		// 304 carries no body, and RFC 9110 says not to send
		// Content-Length or Content-Type with one.
		if et := res.Header.Get("ETag"); et != "" {
			w.Header().Set("ETag", et)
		}
		if artifact {
			artifactPolicy(w, r)
		} else {
			w.Header().Set("Cache-Control", "private, max-age=300")
		}
		w.WriteHeader(http.StatusNotModified)
		return
	}
	ct := contentTypeOf(res)
	applyContentPolicy(w, r, artifact, ct)
	copyUpstreamHeaders(w, res.Header, "Content-Length", "Content-Range", "Accept-Ranges", "ETag")
	if res.StatusCode != http.StatusOK {
		w.WriteHeader(res.StatusCode)
	}
	if _, err := io.Copy(w, res.Body); err != nil {
		log.Printf("server: attachment stream: %v", err)
	}
}

// copyUpstreamHeaders forwards the named headers from an origin response
// when the origin sent them. Both streaming paths spelled this loop inline
// with only the name list differing.
func copyUpstreamHeaders(w http.ResponseWriter, src http.Header, names ...string) {
	for _, name := range names {
		if v := src.Get(name); v != "" {
			w.Header().Set(name, v)
		}
	}
}

// failAttachmentFetch is the one verdict for an origin fetch that came back
// without bytes, shared by the cache-fill and the streaming pass-through:
// credential_rejected, not_found, an origin-denied status passed through
// untouched, otherwise 502. what names the calling path in the 502 log line
// ("cache fill" / "proxy") so the two copies this replaced could not drift
// apart verdict by verdict (GDK-1921).
func failAttachmentFetch(w http.ResponseWriter, err error, what string) {
	switch {
	case errors.Is(err, errAttachmentAuth):
		fail(w, http.StatusConflict, "credential_rejected")
	case errors.Is(err, errAttachmentMissing):
		fail(w, http.StatusNotFound, "not_found")
	default:
		var denied *originDeniedError
		if errors.As(err, &denied) {
			writeOriginDenied(w, denied)
			return
		}
		log.Printf("server: attachment %s: %v", what, err)
		fail(w, http.StatusBadGateway, "attachment_unavailable")
	}
}

// applyContentPolicy sets the artifact/plain response headers for bytes that
// are about to stream: the artifact route's opaque-document guards, or the
// content type with short private caching and the inline-safety guards
// (GDK-1921 — both streaming exits used to spell this pair by hand).
//
// no-transform keeps Gzip off these bytes. They carry the origin's length, and
// that is how a browser sees that the origin broke off halfway; compressed,
// the cut-off file would end as a complete one.
func applyContentPolicy(w http.ResponseWriter, r *http.Request, artifact bool, contentType string) {
	if artifact {
		setArtifactGuards(w, r)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "private, max-age=300, no-transform")
	setAttachmentGuards(w, contentType)
}

// rangeHeaders is the subset of a client's request the upstream may act on.
// Nothing else is forwarded: this is a proxy for bytes, not for the request.
func rangeHeaders(r *http.Request) http.Header {
	var out http.Header
	for _, h := range []string{"Range", "If-Range", "If-None-Match"} {
		if v := r.Header.Get(h); v != "" {
			if out == nil {
				out = http.Header{}
			}
			out.Set(h, v)
		}
	}
	return out
}

// serveCached answers from disk. Reports whether it wrote a response. In
// artifact mode the response policy is setArtifactGuards's, and the long-lived
// validator has no place there: the route is no-store by contract, so an ETag
// would be an instruction the same headers forbid following.
func (s *server) serveCached(w http.ResponseWriter, r *http.Request, cacheKey string, page, artifact bool) bool {
	f, meta, err := s.cache.Get(cacheKey)
	if err != nil {
		return false
	}
	defer f.Close()
	if artifact {
		// Content-Type is forced; meta's claim about the bytes is not
		// consulted — the mirror's mime row is what gated the route.
		setArtifactGuards(w, r)
		http.ServeContent(w, r, "", time.Time{}, f)
		return true
	}
	w.Header().Set("Content-Type", meta.ContentType)
	// The bytes behind an issue attachment's id never change, so the browser may
	// keep them for as long as it likes. This is what makes a second view
	// instant. A wiki file can be replaced under the same URL (GDK-2150): the
	// browser asks each time and a 304 answers it.
	policy := "private, max-age=31536000, immutable"
	if page {
		policy = "private, no-cache"
	}
	w.Header().Set("Cache-Control", policy)
	// The cache key, not the tag, used to be the ETag — so every response
	// carried the site hostname and the workspace name (GDK-1621). An
	// ETag is an opaque identity; it does not need to say what it is made
	// of.
	w.Header().Set("ETag", fmt.Sprintf("%q", "att-"+attachcache.Tag(cacheKey)))
	setAttachmentGuards(w, meta.ContentType)
	http.ServeContent(w, r, "", time.Time{}, f)
	return true
}

// cacheStatus is what the client shows next to an attachment: "ready" once the
// bytes are local, "pending" while they still have to come from the origin.
func (s *server) cacheStatus(cacheKey string) string {
	if s.cache == nil || !s.cache.Has(cacheKey) {
		return "pending"
	}
	return "ready"
}

// attachmentCacheKey is the on-disk identity: site + profile + owner + id.
// The owner is an issue key or attachcache.PageOwner — one namespace per item
// kind, so an issue and a page can never collide on the same id. stamp and size
// are the mirror row's, and count for a wiki file only.
func (s *server) attachmentCacheKey(key string, page bool, id, stamp string, size int64) string {
	owner := key
	if page {
		owner = attachcache.PageOwner(key, stamp, size)
	}
	return attachcache.Key(s.config().Site, s.profile, owner, id)
}

// attachmentKeyOf is attachmentCacheKey for a route that holds only the ids.
func (s *server) attachmentKeyOf(ctx context.Context, key, id string, page bool) (string, error) {
	if !page {
		return s.attachmentCacheKey(key, false, id, "", 0), nil
	}
	stamp, size, err := s.db.PageAttachmentVersion(ctx, key, id)
	return s.attachmentCacheKey(key, true, id, stamp, size), err
}

// attachmentBelongsTo reports whether the mirror lists id on key — an issue
// key, or a page key when page is set. Used to refuse a cached (or upstream)
// fetch under a foreign key. One store query per kind (not Detail):
// comments/history/links/page-refs are not membership.
func (s *server) attachmentBelongsTo(ctx context.Context, key, id string, page bool) bool {
	if key == "" || id == "" {
		return false
	}
	if page {
		_, _, _, err := s.db.PageAttachment(ctx, key, id)
		return err == nil
	}
	ok, err := s.db.AttachmentBelongs(ctx, key, id)
	return err == nil && ok
}

// attachmentSizeOf is the oversize probe's kind-aware half: the mirror's size
// claim for the bytes, from whichever table owns the item.
func (s *server) attachmentSizeOf(ctx context.Context, key, id string, page bool) (int64, error) {
	if page {
		_, _, size, err := s.db.PageAttachment(ctx, key, id)
		return size, err
	}
	return s.db.AttachmentSize(ctx, key, id)
}

// attachmentIsHTML is the artifact route's gate: the mirror's mime
// row for (key, id) must name text/html — the page join when page is set.
// The query runs the same join attachmentBelongsTo does, so "no row" (a
// foreign key, a site switch, an unknown id) fails exactly like a non-html
// mime, and no byte or credential is spent finding that out.
func (s *server) attachmentIsHTML(ctx context.Context, key, id string, page bool) bool {
	var (
		mimeType string
		err      error
	)
	if page {
		mimeType, err = s.db.PageAttachmentMime(ctx, key, id)
	} else {
		mimeType, err = s.db.AttachmentMime(ctx, key, id)
	}
	return err == nil && isHTMLMediaType(mimeType)
}

// warmAttachments pre-downloads the inline-renderable attachments of an item the
// user just opened, so the images are local before the browser asks for them.
// key is the issue's or the page's; page says which fetch path a miss takes.
// Bounded and fire-and-forget: a failure only means the proxy
// path handles it.
func (s *server) warmAttachments(cfg *config.Config, key string, atts []detailAttachment, page bool) {
	if s.cache == nil || !cfg.HasCredential() {
		return
	}
	// Same defensive shape as startSyncJob (onboarding.go): a detail answered
	// during shutdown warms nothing, so no goroutine is born after jobsCancel
	// and outside jobsWG's count (GDK-2000).
	if s.jobsCtx != nil && s.jobsCtx.Err() != nil {
		return
	}
	var pending []detailAttachment
	for _, a := range atts {
		if (a.IsImage || a.IsVideo) && !s.cache.Has(a.cacheKey) {
			pending = append(pending, a)
		}
	}
	if len(pending) == 0 {
		return
	}
	// ponytail: at most four in flight and eight per open; raise it when someone
	// has an issue with dozens of screenshots and complains.
	const maxWarm, workers = 8, 4
	if len(pending) > maxWarm {
		pending = pending[:maxWarm]
	}
	// Detached from the request, but not from the server (GDK-2000): the fetch
	// rides jobsCtx so jobsCancel aborts a mid-flight origin read instead of
	// leaving it parked past Shutdown against a mirror the caller may close —
	// the rule the terminal socket already follows (terminal.go, GDK-915).
	// nil jobsCtx is a server built without a lifecycle; warming still works
	// there, uncancelled, exactly like startSyncJob's fallback.
	ctx := s.jobsCtx
	if ctx == nil {
		ctx = context.Background()
	}
	jobs := make(chan detailAttachment)
	for i := 0; i < workers; i++ {
		// Counted before started (GDK-2000): Shutdown's jobsWG.Wait covers
		// these workers, not only startSyncJob's.
		s.jobsWG.Add(1)
		go func() {
			defer s.jobsWG.Done()
			for a := range jobs {
				if ctx.Err() != nil {
					// Cancellation already arrived: touch nothing — the mirror
					// may be closed by the time this job was picked up.
					continue
				}
				// Detached from the request: the browser may have moved on already.
				id := a.ID
				log.Printf("server: attachment warm miss id=%s item=%s: %s", id, key, s.cache.MissReason(a.cacheKey, id))
				if err := s.cache.Fill(a.cacheKey, func() (io.ReadCloser, attachcache.Meta, error) {
					res, err := s.fetchAttachmentFor(ctx, cfg, key, id, nil, page)
					if err != nil {
						return nil, attachcache.Meta{}, err
					}
					return res.Body, attachcache.Meta{
						ContentType: contentTypeOf(res),
						Size:        res.ContentLength,
						Filename:    a.Filename,
					}, nil
				}); err != nil && !attachcache.TooLarge(err) {
					log.Printf("server: attachment warm %s: %v", id, err)
				}
			}
		}()
	}
	s.jobsWG.Add(1)
	go func() {
		defer s.jobsWG.Done()
		defer close(jobs)
		for _, a := range pending {
			// The workers as written never stop receiving, so the send would
			// land; the select makes the feeder's exit unconditional on
			// cancellation instead of resting on that property — a worker
			// that ever returned early must not park this feeder (and its
			// jobsWG count) past Shutdown.
			select {
			case jobs <- a:
			case <-ctx.Done():
				return
			}
		}
	}()
}

var (
	// errDoubleFetch is never expected: it is what a request gets if it asks
	// the origin for the same attachment twice (GDK-1616). A 502 with this in
	// the log is a regression report, not a user's problem.
	errDoubleFetch       = errors.New("attachment: refusing a second origin fetch for one request")
	errAttachmentAuth    = errors.New("attachment: credential rejected")
	errAttachmentMissing = errors.New("attachment: not found")
)

// originDeniedError is a Linear (or other non-Jira) 401/403: pass the status
// through instead of mapping it onto gadak's credential_rejected 409.
type originDeniedError struct {
	code int
	ct   string
	body io.ReadCloser
}

func (e *originDeniedError) Error() string {
	return fmt.Sprintf("attachment: origin status %d", e.code)
}

func writeOriginDenied(w http.ResponseWriter, e *originDeniedError) {
	if e.body != nil {
		defer e.body.Close()
	}
	ct := e.ct
	if ct == "" {
		ct = "application/octet-stream" // or net/http would guess one
	}
	w.Header().Set("Content-Type", ct)
	setAttachmentGuards(w, ct)
	w.WriteHeader(e.code)
	if e.body != nil {
		_, _ = io.Copy(w, e.body)
	}
}

// fetchAttachmentFor is the kind-aware dispatch both serving paths call:
// issues keep their origin branches (below), a page's bytes come from the
// wiki client. One entry point so a new origin shape cannot grow on only
// one side of the split (GDK-1541).
func (s *server) fetchAttachmentFor(ctx context.Context, cfg *config.Config, key, id string, hdr http.Header, page bool) (*http.Response, error) {
	if page {
		return s.fetchPageAttachment(ctx, cfg, key, id, hdr)
	}
	return s.fetchAttachment(ctx, cfg, key, id, hdr)
}

// fetchPageAttachment streams a page attachment's bytes over the wiki
// client. origin.Wiki is the single owner of "which transport reaches this
// workspace's wiki" — Cloud, in-process built-in and paired all resolve
// there with the right credential, and the client knows its own download
// route. A built-in origin that has not grown the route yet answers 501,
// which mapAttachmentStatus reports as an upstream error rather than
// serving anything wrong.
func (s *server) fetchPageAttachment(ctx context.Context, cfg *config.Config, pageID, id string, hdr http.Header) (*http.Response, error) {
	c, err := origin.Wiki(cfg)
	if err != nil {
		return nil, err
	}
	res, err := c.AttachmentStream(ctx, pageID, id, hdr)
	if err != nil {
		return nil, err
	}
	return mapAttachmentStatus(res, false)
}

// fetchAttachment performs the one call that leaves this process.
func (s *server) fetchAttachment(ctx context.Context, cfg *config.Config, issueKey, id string, hdr http.Header) (*http.Response, error) {
	sourceID, contentURL, err := s.db.AttachmentOrigin(ctx, issueKey, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, errAttachmentMissing
		}
		return nil, err
	}
	if sourceID == "linear" {
		_ = hdr // Linear content URLs are pre-signed; Range is not passed on.
		if !isLinearUploadsURL(contentURL) {
			// GDK-560: do not fetch an arbitrary stored URL (SSRF).
			return nil, errAttachmentMissing
		}
		var key string
		if cfg != nil && cfg.Linear != nil {
			key = cfg.Linear.APIKey
		}
		return fetchStoredURL(ctx, contentURL, key)
	}
	// A built-in origin has no site — in-process because the origin is this
	// process, paired because the endpoint lives in remote-origin.json — so
	// concatenating cfg.Site produced a relative URL and every view answered
	// 502 (GDK-1613). origin.Client is the seam that answers on all of them;
	// the streaming path below stays for a connected site, where the bytes
	// really are remote and can be large.
	if cfg.OriginType() == config.OriginGadak {
		return s.fetchBuiltInAttachment(ctx, cfg, id, hdr)
	}
	// Jira Server states the bytes' address and serves them nowhere else,
	// so the stored URL is the request — reduced to a site-relative path,
	// which is what keeps the credential on this workspace's site
	// (GDK-1639). It goes through origin.Client for the same reason the
	// built-in path does: that client already holds the right credential
	// shape, and Server's is a bearer, not the basic auth below.
	if cfg.OriginType() == config.OriginJiraServer {
		return s.fetchServerAttachment(ctx, cfg, contentURL, hdr)
	}
	target := strings.TrimRight(cfg.Site, "/") + "/rest/api/3/attachment/content/" + url.PathEscape(id)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	// Jira answers with a redirect to a pre-signed media URL. Go drops the
	// Authorization header on a cross-host redirect, which is exactly right: the
	// token must not travel to the media host.
	req.SetBasicAuth(cfg.Email, cfg.Token)
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	res, err := origin.Stream(proxyClient, req)
	if err != nil {
		return nil, err
	}
	return mapAttachmentStatus(res, false)
}

// isLinearUploadsURL is internal/linear's rule (GDK-1610: the CLI download
// needs the same one, so the host and the test live in that package). The
// alias stays because this file's redirect policy and the test read it.
func isLinearUploadsURL(target string) bool { return linear.IsUploadsURL(target) }

const linearUploadsHost = linear.UploadsHost

// proxyCheckRedirect is proxyClient's redirect policy. Linear downloads
// start on uploads.linear.app (GDK-560); a hop off that host is refused so
// Authorization cannot follow a subdomain redirect (GDK-558). Other origins
// (Jira site → media host) follow with the default 10-hop cap.
func proxyCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if len(via) == 0 || via[0].URL == nil {
		return nil
	}
	if via[0].URL.Host != linearUploadsHost {
		return nil
	}
	host := ""
	if req != nil && req.URL != nil {
		host = req.URL.Host
	}
	if host != linearUploadsHost {
		return fmt.Errorf("attachment: refusing redirect from %s to %s", linearUploadsHost, host)
	}
	return nil
}

// fetchStoredURL GETs an origin content URL. apiKey, when non-empty, is sent
// as a bare Authorization value (Linear rejects the "Bearer " prefix —
// internal/linear/client.go).
//
// Callers attach the Linear API key only for https://uploads.linear.app
// downloads (isLinearUploadsURL). Linear documents that file downloads from
// that host accept the API key in Authorization. That is a different path
// from the upload PUT to a signed URL, which must not carry the key
// (internal/linear/write.go UploadFile). Other Linear content URLs are
// refused before this function (GDK-560).
//
// proxyClient.CheckRedirect refuses any hop whose host is not exactly
// uploads.linear.app when the original host was that (GDK-558).
func fetchStoredURL(ctx context.Context, target, apiKey string) (*http.Response, error) {
	if target == "" {
		return nil, errAttachmentMissing
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", apiKey)
	}
	res, err := origin.Stream(proxyClient, req)
	if err != nil {
		return nil, err
	}
	return mapAttachmentStatus(res, true)
}

func mapAttachmentStatus(res *http.Response, passDenied bool) (*http.Response, error) {
	switch {
	case res.StatusCode == http.StatusUnauthorized, res.StatusCode == http.StatusForbidden:
		if passDenied {
			return nil, &originDeniedError{code: res.StatusCode, ct: res.Header.Get("Content-Type"), body: res.Body}
		}
		res.Body.Close()
		return nil, errAttachmentAuth
	case res.StatusCode == http.StatusNotFound:
		res.Body.Close()
		return nil, errAttachmentMissing
	case res.StatusCode == http.StatusNotModified:
		// The browser revalidated and the origin said the bytes are
		// unchanged. This proxy forwards If-None-Match now, so 304 is a
		// normal answer on the streaming path — and mapping it to an
		// error turned every second view of a large video into a 502
		// (GDK-1617). Not an error, and it has no body.
		return res, nil
	case res.StatusCode != http.StatusOK && res.StatusCode != http.StatusPartialContent:
		// 206 is a success too: it is what a Range request asks for.
		res.Body.Close()
		return nil, fmt.Errorf("attachment: upstream status %d", res.StatusCode)
	}
	return res, nil
}

func contentTypeOf(res *http.Response) string {
	if ct := res.Header.Get("Content-Type"); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

// foreignBytesCSP is for a document this server did not write: opened by
// itself it gets an opaque origin and runs no script.
const foreignBytesCSP = "sandbox; " + frameAncestorsCSP

// inlineTypes are the media types that may be shown on this origin. A list and
// not "image/*": SVG is an image that runs script (GDK-2192). <img> and <video>
// play the other types all the same; only opening one by itself downloads it.
var inlineTypes = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/jpg": true, "image/gif": true,
	"image/webp": true, "image/avif": true, "image/bmp": true,
	"video/mp4": true, "video/webm": true, "video/ogg": true,
	"video/quicktime": true, "video/x-m4v": true, "video/mpeg": true,
	"audio/mpeg": true, "audio/mp4": true, "audio/x-m4a": true, "audio/aac": true,
	"audio/ogg": true, "audio/wav": true, "audio/x-wav": true, "audio/webm": true, "audio/flac": true,
	pdfType: true,
}

const pdfType = "application/pdf"

// setAttachmentGuards keeps attacker-controlled bytes from executing on this
// origin: only listed types render inline, and those in a sandbox. The type is
// the uploader's word, so one that does not parse is not on the list.
func setAttachmentGuards(w http.ResponseWriter, contentType string) {
	media, _, err := mime.ParseMediaType(contentType)
	inline := err == nil && inlineTypes[media]
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if !inline {
		w.Header().Set("Content-Disposition", "attachment")
	}
	// Chromium does not open its PDF viewer in a sandboxed document. The
	// viewer runs outside this origin.
	if !inline || media != pdfType {
		w.Header().Set("Content-Security-Policy", foreignBytesCSP)
	}
}

// isHTMLMediaType reports whether a mirror mime_type names HTML — the one
// value the artifact route serves, and the detail's is_artifact flag. Media
// type only, lowercased, parameters ignored: `text/html; charset=utf-8` is
// HTML, `text/htmlish` is not. The route and the flag share this so they can
// never disagree about which attachments are artifacts.
func isHTMLMediaType(mimeType string) bool {
	media := strings.ToLower(strings.TrimSpace(strings.SplitN(mimeType, ";", 2)[0]))
	return media == "text/html"
}

// artifactCSP is the artifact route's whole policy, and since GDK-1898 it
// is exactly dashboardCSP with no libs widening: inline-only script/style
// and data: images — what an agent-authored page needs — plus the sandbox
// directive, which dashboardCSP itself now owns. In a response header
// (unlike the iframe attribute the dashboard frame carries) sandbox is what
// makes the document opaque-origin *even opened top-level*: a pasted
// artifact URL would otherwise run same-origin on the gadak origin, where
// it could read localStorage. Because the grants live in the one owner,
// identical token for token to the frame attribute, the document behaves
// the same wherever it is opened — and this route must not append a second
// copy: a duplicated sandbox directive is ignored by the browser, silently
// dropping the grants.
func artifactCSP(vendorSrc string) string {
	return dashboardCSP(vendorSrc, "")
}

// artifactPolicy sets the artifact response's invariant headers — everything
// except Content-Type, which a 304 must not carry (RFC 9110). Split out of
// setArtifactGuards so the not-modified path can hold the same policy without
// the body headers.
func artifactPolicy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", artifactCSP(vendorCSPSource(r.Host, r.TLS != nil)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store, no-transform")
}

// setArtifactGuards is setAttachmentGuards' artifact-route counterpart:
// no Content-Disposition (inline is the point), no storage-side
// caching, no referrer, and the CSP that keeps the document opaque-origin.
// Content-Type is forced to html — the mirror's mime row gated the route, and
// the header must not disagree with it whatever the cache metadata or the
// upstream claimed about the bytes.
func setArtifactGuards(w http.ResponseWriter, r *http.Request) {
	artifactPolicy(w, r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
}

// fetchServerAttachment streams a Jira Server attachment from the URL the
// origin stated (GDK-1639). hdr is passed through: the measured instance
// answers Range on this route, so seeking in a video works the same way it
// does on the other origins.
func (s *server) fetchServerAttachment(ctx context.Context, cfg *config.Config, contentURL string, hdr http.Header) (*http.Response, error) {
	c, err := origin.Client(cfg)
	if err != nil {
		return nil, err
	}
	path, err := origin.SiteRelative(c.BaseURL(), contentURL)
	if err != nil {
		return nil, err
	}
	res, err := c.Stream(ctx, http.MethodGet, path, hdr)
	if err != nil {
		return nil, err
	}
	return mapAttachmentStatus(res, false)
}

// fetchBuiltInAttachment reads bytes from gadak's own tracker through
// origin.Client, which resolves to the in-process origin or the paired home
// serve without this file knowing which.
//
// Streamed, not buffered. The origin holds files a real workspace's size
// (measured: 22% of 19,076 attachments over 8 MiB, the largest 884 MiB) now
// that its bytes live on disk rather than in a BLOB (GDK-1617), and the
// origin labels them properly and answers Range — so hdr is passed through
// and the response is handed back exactly as it came, 206 included.
func (s *server) fetchBuiltInAttachment(ctx context.Context, cfg *config.Config, id string, hdr http.Header) (*http.Response, error) {
	c, err := origin.Client(cfg)
	if err != nil {
		return nil, err
	}
	res, err := c.Stream(ctx, http.MethodGet,
		"/rest/api/3/attachment/content/"+url.PathEscape(id), hdr)
	if err != nil {
		return nil, err
	}
	return mapAttachmentStatus(res, false)
}
