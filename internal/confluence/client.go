// Package confluence is a thin REST client for Confluence Cloud: enough of the
// API to fill the page mirror, plus the user-initiated page writes that go
// through the origin (create / update). It never writes to gadak's SQLite
// mirror — after a write, callers re-read from the origin (and, on a later
// surface, SyncPage the same way SyncIssue follows a Jira write).
//
// The token lives only in the Authorization header. It is never put in an error,
// a log line or a URL (constitution article 8).
package confluence

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/midagedev/gadak/internal/atlhttp"
	"github.com/midagedev/gadak/internal/httppolicy"
)

// Label is one entry under metadata.labels.results (Confluence REST v1).
type Label struct {
	Name   string `json:"name"`
	Prefix string `json:"prefix"`
	ID     string `json:"id"`
}

// LabelsPage is the expanded metadata.labels object. expand=metadata.labels
// returns only the first page (default limit 25). Real wiki pages almost always
// have single-digit labels, so paging is intentionally not followed.
type LabelsPage struct {
	Results []Label `json:"results"`
	Size    int     `json:"size"`
	Limit   int     `json:"limit"`
	Start   int     `json:"start"`
}

// PageMetadata is the expand=metadata.* payload on a content row.
type PageMetadata struct {
	Labels LabelsPage `json:"labels"`
}

const apiPath = "/rest/api"

// ErrNotFound marks a 404 on a specific content id. A page can vanish (or get
// view-restricted) between the CQL listing and the per-page fetch on a busy
// site; callers skip that page instead of aborting the run.
var ErrNotFound = errors.New("confluence: content not found")

// ErrAuth is the Confluence-named rejected credential. It unwraps to
// atlhttp.ErrAuth so Watch detects it without a per-source branch.
// Error() keeps the "confluence:" prefix so last_error names the source.
// Callers keep using errors.Is(err, confluence.ErrAuth).
var ErrAuth = atlhttp.Auth("confluence")

// APIError is a non-2xx Confluence answer with its HTTP status. Callers
// distinguish a stale version (409) from other rejections with Status or
// errors.Is(err, ErrConflict) — not by matching a human-readable substring.
// The shape follows jira.APIError.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	if e == nil {
		return "confluence: <nil>"
	}
	if e.Body != "" {
		return fmt.Sprintf("confluence: %d: %s", e.Status, e.Body)
	}
	return fmt.Sprintf("confluence: %d", e.Status)
}

// Is reports whether target is an APIError with the same Status. That is
// how ErrConflict matches any 409, including a wrapped one.
func (e *APIError) Is(target error) bool {
	t, ok := target.(*APIError)
	return ok && e != nil && t != nil && e.Status == t.Status
}

// ErrConflict is a 409. On update, that is a stale version.number: the
// caller refetches and decides. This client does not retry a 409.
var ErrConflict = &APIError{Status: http.StatusConflict}

// Client talks to a Confluence API under <site>/wiki. Which dialect it speaks
// is fixed by its constructor: New is Confluence Cloud, NewTracker the wiki
// gadak's own tracker serves. No answer switches one to the other.
type Client struct {
	base string // e.g. https://example.atlassian.net/wiki
	auth string
	// cloud is the Cloud dialect's state (v2.go); nil speaks v1 throughout.
	cloud *v2State

	HTTP *http.Client
	// Retries is the total number of attempts per request; Backoff is the first
	// wait, doubling per attempt and capped at 30 s.
	Retries int
	Backoff time.Duration
	// PauseBetween is slept after each Page fetch (rate politeness). Zero in tests.
	PauseBetween time.Duration
	// PauseDecide, when set, is consulted before each PauseBetween sleep in
	// Page: returning false skips the pause. The sync pass's fetch pool sets
	// it (GDK-1673) so the politeness gap runs only while the pool's
	// effective width is 1 — with several requests already overlapping the
	// pause would only add latency on top. Nil keeps the pause always on.
	PauseDecide func() bool

	// UsageBox is the process-local instrument pair — call volume and the
	// per-kind request tally behind the sync pass's "sync: requests …"
	// line. Usage / TakeUsage / TakeRequestBreakdown promote from it. The
	// breakdown also carries the PauseBetween sleep, which no request
	// meter sees. Never blocks a request (counters are atomic).
	atlhttp.UsageBox
}

// New builds a Confluence Cloud client. site is the Atlassian origin (no /wiki
// suffix).
func New(site, email, token string) *Client {
	c := NewTracker(site, email, token)
	c.cloud = newV2State()
	return c
}

// NewTracker builds a client for the wiki of gadak's own tracker, in-process
// or behind a paired serve. That origin implements the v1 content routes and
// none of v2.
func NewTracker(site, email, token string) *Client {
	return &Client{
		base:         strings.TrimRight(site, "/") + "/wiki",
		auth:         "Basic " + base64.StdEncoding.EncodeToString([]byte(email+":"+token)),
		HTTP:         &http.Client{Timeout: httppolicy.DefaultTimeout(), CheckRedirect: httppolicy.KeepMethod},
		Retries:      httppolicy.DefaultRetries,
		Backoff:      httppolicy.DefaultBackoff,
		PauseBetween: 100 * time.Millisecond,
	}
}

// BaseURL is the wiki origin (…/wiki), used to build deep links.
func (c *Client) BaseURL() string { return c.base }

// SiteURL is the Atlassian origin without /wiki.
func (c *Client) SiteURL() string {
	return strings.TrimSuffix(c.base, "/wiki")
}

func (c *Client) transport() atlhttp.Config {
	return atlhttp.Config{
		Base:      c.base,
		Auth:      c.auth,
		HTTP:      c.HTTP,
		Retries:   c.Retries,
		Backoff:   c.Backoff,
		ErrPrefix: "confluence",
		Usage:     &c.UsageBox.Meter,
		Breakdown: &c.UsageBox.Breakdown,
	}
}

// Space is one space listing row. Homepage is present when expand=homepage
// was requested; its id is the content id of the space's root page (same
// id scheme as Page.ID / pages.parent_id).
type Space struct {
	Key      string         `json:"key"`
	Name     string         `json:"name"`
	Type     string         `json:"type"`
	Homepage *SpaceHomepage `json:"homepage"`
}

// SpaceHomepage names a space's root page.
type SpaceHomepage struct {
	ID string `json:"id"`
}

// User is a Confluence account reference on version.by.
type User struct {
	AccountID   string `json:"accountId"`
	DisplayName string `json:"displayName"`
}

// Version is the content version stamp. Message and MinorEdit are filled on
// GET /content/{id}/version rows; the expand=version object on a Page fetch
// typically omits them.
type Version struct {
	Number    int    `json:"number"`
	When      string `json:"when"`
	Message   string `json:"message"`
	MinorEdit bool   `json:"minorEdit"`
	By        User   `json:"by"`
}

// SpaceRef is the embedded space on a content row.
type SpaceRef struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

// BodyADF holds body.atlas_doc_format; Value is the ADF document as a JSON string.
type BodyADF struct {
	Value          string `json:"value"`
	Representation string `json:"representation"`
}

// ContentBody is the expand=body.atlas_doc_format payload.
type ContentBody struct {
	AtlasDocFormat *BodyADF `json:"atlas_doc_format"`
}

// Page is a content row (search hit or full fetch).
type Page struct {
	ID      string      `json:"id"`
	Type    string      `json:"type"`
	Status  string      `json:"status"`
	Title   string      `json:"title"`
	Space   SpaceRef    `json:"space"`
	Version Version     `json:"version"`
	Body    ContentBody `json:"body"`
	// Metadata is present when expand includes metadata.labels (full Page fetch,
	// reconcile scan).
	Metadata PageMetadata `json:"metadata"`
	// Children is present when the search's expand asked for children.* —
	// today only the sync pass's reconcile scan asks (children.attachment and
	// children.comment, GDK-1888). The zero value reads as "no expansion came
	// back".
	Children PageChildren `json:"children"`
	// Ancestors ends with the direct parent. Cloud's page read fills that one
	// entry only. Nil when the answer carried none.
	Ancestors []Ancestor `json:"ancestors"`
	Links     struct {
		WebUI string `json:"webui"`
	} `json:"_links"`
}

// Ancestor is one entry of a page's parent chain.
type Ancestor struct {
	ID string `json:"id"`
}

// PageChildren is the expand=children.* object on a search hit. Only
// children.attachment and children.comment are decoded today: the reconcile
// scan compares the listed ids against the mirror without paying a per-page
// listing. A member is nil when the response carried no expansion
// (issuetap's wiki) — absent, not "none" (GDK-1888).
type PageChildren struct {
	Attachment *ChildAttachments `json:"attachment"`
	// Comment lists top-level comment ids only — replies live under their
	// parent's own child listing, which the search never expands (GDK-1888).
	Comment *ChildComments `json:"comment"`
}

// ChildList is one children.* expansion: the first results page only. Size
// is the row count in Results (at most Limit); Size < Limit means the list
// is complete, Size == Limit means it may be truncated — a caller comparing
// ids must refuse the truncated shape (GDK-1888). Measured on a real Cloud
// site: default limit 25.
type ChildList struct {
	Results []struct {
		ID string `json:"id"`
		// Version is filled when the expansion asked for it.
		Version Version `json:"version"`
	} `json:"results"`
	Start int `json:"start"`
	Limit int `json:"limit"`
	Size  int `json:"size"`
}

// ChildAttachments and ChildComments are the same envelope — every
// children.<kind> expansion the search offers has this shape — so one struct
// carries both names rather than two identical copies drifting apart.
type (
	ChildAttachments = ChildList
	ChildComments    = ChildList
)

// LabelNames returns label names from metadata.labels.results in API order.
// Always returns a non-nil empty slice when none are present. Does not sort —
// callers that need determinism (sync → store) sort themselves.
//
// Limit: expand=metadata.labels only includes the first results page (≤25).
// Pages with more labels than that will be truncated; paging is not followed
// because production pages typically have single-digit labels.
func (p Page) LabelNames() []string {
	out := make([]string, 0, len(p.Metadata.Labels.Results))
	for _, l := range p.Metadata.Labels.Results {
		if l.Name == "" {
			continue
		}
		out = append(out, l.Name)
	}
	return out
}

// Comment is a child comment (or reply) on a page. ParentID says which it
// is — empty for a top-level comment, the parent's id for a reply. It is not
// on the wire: Comments fills it from its own walk (json:"-"), the same
// threading the caller stores (GDK-1888).
type Comment struct {
	ID       string      `json:"id"`
	Title    string      `json:"title"`
	Body     ContentBody `json:"body"`
	Version  Version     `json:"version"`
	ParentID string      `json:"-"`
}

// Attachment is one row of a page's child/attachment listing (GDK-1541).
// Title is the filename. The extensions object carries the type as a string;
// fileSize arrives as a string on some sites and as a JSON number on others
// (GDK-1900: a number killed every Confluence pass on a real Cloud site), so
// it decodes as json.Number, which accepts both.
type Attachment struct {
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	Version    Version `json:"version"`
	Extensions struct {
		// MimeType is the browser-facing type ("image/png"); mediaType is the
		// same string under its other REST v1 name. One of them is always set
		// on a real row.
		MimeType  string      `json:"mimeType"`
		MediaType string      `json:"mediaType"`
		FileSize  json.Number `json:"fileSize"`
	} `json:"extensions"`
}

// MIMEType returns the row's file type — mimeType when the row carries it,
// else mediaType. Empty when neither is set.
func (a Attachment) MIMEType() string {
	if a.Extensions.MimeType != "" {
		return a.Extensions.MimeType
	}
	return a.Extensions.MediaType
}

// Size parses extensions.fileSize. 0 when absent or not a number: the mirror
// treats an unknown size as "no claim", never as an error.
func (a Attachment) Size() int64 {
	n, _ := strconv.ParseInt(strings.TrimSpace(string(a.Extensions.FileSize)), 10, 64)
	if n < 0 {
		return 0
	}
	return n
}

// ADFRaw returns the atlas_doc_format value as json.RawMessage for storage/FTS.
// Value is a JSON string of the ADF document.
func (b ContentBody) ADFRaw() json.RawMessage {
	if b.AtlasDocFormat == nil || b.AtlasDocFormat.Value == "" {
		return nil
	}
	v := strings.TrimSpace(b.AtlasDocFormat.Value)
	// Value is typically a JSON-encoded ADF object string.
	if json.Valid([]byte(v)) {
		return json.RawMessage(v)
	}
	// Rare: already double-encoded or plain text — store as a JSON string.
	enc, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return enc
}

// Spaces lists every space the credential can see (start/limit paging).
// expand=homepage fills Space.Homepage so callers can store the root page id.
func (c *Client) Spaces(ctx context.Context) ([]Space, error) {
	if c.cloud != nil {
		return c.spacesV2(ctx)
	}
	out := []Space{}
	for start := 0; ; {
		var page struct {
			Results []Space `json:"results"`
			Size    int     `json:"size"`
			Limit   int     `json:"limit"`
			Start   int     `json:"start"`
		}
		p := fmt.Sprintf("%s/space?limit=100&start=%d&expand=homepage", apiPath, start)
		if err := c.do(ctx, http.MethodGet, p, nil, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Results...)
		if len(page.Results) == 0 || len(page.Results) < 100 {
			return out, nil
		}
		start += len(page.Results)
	}
}

// Space fetches one space by key with expand=homepage. 404 wraps ErrNotFound
// (same as Page); callers that tolerate a missing/restricted space skip it.
func (c *Client) Space(ctx context.Context, key string) (Space, error) {
	if c.cloud != nil {
		return c.spaceV2(ctx, key)
	}
	var out Space
	p := fmt.Sprintf("%s/space/%s?expand=homepage", apiPath, url.PathEscape(key))
	if err := c.do(ctx, http.MethodGet, p, nil, &out); err != nil {
		return Space{}, err
	}
	return out, nil
}

// searchPageSize is how many hits one content-search request asks for.
// Measured on Confluence Cloud with the reconcile scan's own expansions
// (version, space, children.attachment, children.comment): a request for 50,
// 100 and 200 each came back full in about two seconds, and 250 was answered
// with 200 — so 200 is the server's ceiling and costs no more per request
// than 50 did. The scan of an 18,000-page mirror was 384 requests at 50.
const searchPageSize = 200

// SearchPages runs a CQL search with expand=version,space and follows _links.next.
// fn is called once per page of results (may be empty only on the final empty page).
func (c *Client) SearchPages(ctx context.Context, cql string, fn func([]Page) error) error {
	return c.SearchPagesExpand(ctx, cql, "version,space", fn)
}

// SearchPagesExpand is SearchPages with a caller-chosen expand list. The one
// caller that needs more than the default is the sync pass's reconcile scan,
// which adds children.attachment and children.comment (GDK-1888), ancestors
// and metadata.labels (GDK-2150): none of those bumps the page's version when
// it changes, so the hourly scan compares them against the mirror and
// refetches the body on a difference — the incremental and full passes keep
// the default and carry no extra payload. expand is an in-repo constant
// token list, not user input, so it rides the query unescaped exactly the
// way the default always has.
//
// The page size asked for is searchPageSize. The walk follows _links.next
// and never computes an offset, so a deployment that caps lower just hands
// back shorter pages.
func (c *Client) SearchPagesExpand(ctx context.Context, cql, expand string, fn func([]Page) error) error {
	path := fmt.Sprintf("%s/content/search?cql=%s&limit=%d&expand=%s",
		apiPath, url.QueryEscape(cql), searchPageSize, expand)
	for path != "" {
		var page struct {
			Results *[]Page `json:"results"`
			Links   struct {
				Next string `json:"next"`
			} `json:"_links"`
		}
		if err := c.do(ctx, http.MethodGet, path, nil, &page); err != nil {
			return err
		}
		if page.Results == nil {
			return fmt.Errorf("confluence: content search response has no results list")
		}
		if len(*page.Results) > 0 {
			if err := fn(*page.Results); err != nil {
				return err
			}
		}
		path = c.nextPath(page.Links.Next)
	}
	return nil
}

// NewestPageStamp is the lastModified of the page a space saw changed last, ""
// when it holds none: "now" on the origin's own clock, or a little before.
func (c *Client) NewestPageStamp(ctx context.Context, key string) (string, error) {
	var page struct {
		Results []Page `json:"results"`
	}
	cql := fmt.Sprintf("space=%q AND type=page order by lastmodified desc", key)
	p := fmt.Sprintf("%s/content/search?cql=%s&limit=1&expand=version", apiPath, url.QueryEscape(cql))
	if err := c.do(ctx, http.MethodGet, p, nil, &page); err != nil {
		return "", err
	}
	if len(page.Results) == 0 {
		return "", nil
	}
	return page.Results[0].Version.When, nil
}

// SpacePageCount answers how many pages one space holds, in a single CQL
// request (GDK-965). "How big is this space?" is the question the space
// picker's rows want to answer before a user commits a sync scope, and
// walking every page to count it would cost the very scan the picker exists
// to avoid. The CQL is the sync pass's own shape — space=<key> AND type=page
// — so the count and the scope it describes cannot disagree about what a
// "page" is.
//
// The number comes from the search response's totalSize, read
// self-verifyingly rather than trusted: totalSize is not in the documented
// v1 schema on every deployment, and on some endpoints it just echoes the
// returned page's size (a community-documented behavior —
// community.developer.atlassian.com/t/54435). The request asks for
// limit=1, which makes the two distinguishable in one round trip: an echoed
// totalSize cannot exceed 1, so a totalSize above 1 is a real total;
// totalSize 0 or 1 is accepted only when no _links.next follows (a space
// with no pages or exactly one). Every other shape — field absent, echoed
// with more pages behind it, transport error — reports ok=false, and the
// caller draws its placeholder instead of a confident wrong number.
func (c *Client) SpacePageCount(ctx context.Context, key string) (int, bool) {
	var page struct {
		TotalSize *int `json:"totalSize"`
		Links     struct {
			Next string `json:"next"`
		} `json:"_links"`
	}
	cql := fmt.Sprintf("space=%q AND type=page", key)
	p := fmt.Sprintf("%s/content/search?cql=%s&limit=1", apiPath, url.QueryEscape(cql))
	if err := c.do(ctx, http.MethodGet, p, nil, &page); err != nil {
		return 0, false
	}
	if page.TotalSize == nil || *page.TotalSize < 0 {
		return 0, false
	}
	n := *page.TotalSize
	if n > 1 {
		return n, true
	}
	if page.Links.Next != "" {
		// One row (or none) came back but the answer says there are more:
		// totalSize is echoing the page size, not counting the space.
		return 0, false
	}
	return n, true
}

// Page fetches one content id with ADF body, version, space, ancestors, and
// labels. metadata.labels is the first page only (≤25 results); see LabelNames.
func (c *Client) Page(ctx context.Context, id string) (Page, error) {
	read := c.pageV1
	if c.cloud != nil {
		read = c.pageV2
	}
	out, err := read(ctx, id)
	if err != nil {
		return Page{}, err
	}
	if c.PauseBetween > 0 && c.pauseOn() {
		timer := time.NewTimer(c.PauseBetween)
		select {
		case <-ctx.Done():
			timer.Stop()
			return out, ctx.Err()
		case <-timer.C:
			// The politeness sleep is invisible to every request meter; the
			// breakdown carries it so the pass line accounts for it (45.7 s
			// of one first-sync benchmark).
			c.UsageBox.Breakdown.NoteSleep(c.PauseBetween)
		}
	}
	return out, nil
}

func (c *Client) pageV1(ctx context.Context, id string) (Page, error) {
	var out Page
	p := fmt.Sprintf("%s/content/%s?expand=body.atlas_doc_format,version,space,ancestors,metadata.labels",
		apiPath, url.PathEscape(id))
	err := c.do(ctx, http.MethodGet, p, nil, &out)
	return out, err
}

// pauseOn is the PauseBetween gate: true unless PauseDecide opts this fetch
// out (the pool runs the pause only at effective width 1, GDK-1673).
func (c *Client) pauseOn() bool {
	if c.PauseDecide != nil {
		return c.PauseDecide()
	}
	return true
}

// PageVersions lists every history stamp for a content id
// (GET /content/{id}/version). Bodies are not requested. Pagination follows
// _links.next the same way SearchPages does. The server's order is not
// trusted: results are sorted by Number ascending before return.
func (c *Client) PageVersions(ctx context.Context, id string) ([]Version, error) {
	if c.cloud != nil {
		return c.pageVersionsV2(ctx, id)
	}
	var out []Version
	path := fmt.Sprintf("%s/content/%s/version?limit=100", apiPath, url.PathEscape(id))
	for path != "" {
		var page struct {
			Results []Version `json:"results"`
			Links   struct {
				Next string `json:"next"`
			} `json:"_links"`
		}
		if err := c.do(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Results...)
		path = c.nextPath(page.Links.Next)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

// Comments returns every comment on a page plus one level of replies
// (start/limit paging on each parent), tagging each row with its thread
// parent: ParentID empty on a top-level comment, the parent's id on a
// reply (GDK-1888).
func (c *Client) Comments(ctx context.Context, pageID string) ([]Comment, error) {
	if c.cloud != nil {
		return c.commentsV2(ctx, pageID)
	}
	top, err := c.childComments(ctx, pageID)
	if err != nil {
		return nil, err
	}
	out := make([]Comment, 0, len(top))
	for _, cm := range top {
		cm.ParentID = ""
		out = append(out, cm)
		replies, err := c.childComments(ctx, cm.ID)
		if err != nil {
			return nil, err
		}
		for _, r := range replies {
			r.ParentID = cm.ID
			out = append(out, r)
		}
	}
	return out, nil
}

// CommentPage returns the id of the page a comment (or reply) sits on, "" when
// the origin does not say.
func (c *Client) CommentPage(ctx context.Context, id string) (string, error) {
	if c.cloud != nil {
		return c.commentPageV2(ctx, id)
	}
	cm, err := c.pageV1(ctx, id)
	if err != nil || len(cm.Ancestors) == 0 {
		return "", err
	}
	// The page comes first; a reply lists its parent comment after it.
	return cm.Ancestors[0].ID, nil
}

// pageChildren walks one content-child listing's start/limit pages until a
// short (or empty) page ends the walk — the shared body of childComments
// and Attachments, whose loops differed only in route and row type. path is
// the query-string-carrying route with no start= parameter; each page
// appends its own.
func pageChildren[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	out := []T{}
	for start := 0; ; {
		var page struct {
			Results []T `json:"results"`
			Size    int `json:"size"`
			Limit   int `json:"limit"`
		}
		if err := c.do(ctx, http.MethodGet, fmt.Sprintf("%s&start=%d", path, start), nil, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Results...)
		if len(page.Results) == 0 || len(page.Results) < 100 {
			return out, nil
		}
		start += len(page.Results)
	}
}

func (c *Client) childComments(ctx context.Context, contentID string) ([]Comment, error) {
	return pageChildren[Comment](ctx, c, fmt.Sprintf("%s/content/%s/child/comment?expand=body.atlas_doc_format,version&limit=100",
		apiPath, url.PathEscape(contentID)))
}

// Attachments lists a page's file attachments — child/attachment with the
// same start/limit paging childComments uses. The rows carry metadata only;
// the bytes come from AttachmentStream, not a stored URL (GDK-1541).
func (c *Client) Attachments(ctx context.Context, pageID string) ([]Attachment, error) {
	if c.cloud != nil {
		return c.attachmentsV2(ctx, pageID)
	}
	return pageChildren[Attachment](ctx, c, fmt.Sprintf("%s/content/%s/child/attachment?limit=100",
		apiPath, url.PathEscape(pageID)))
}

// AttachmentStream streams one attachment's bytes, under Stream's contract.
// Cloud serves them below the page that holds the file and 404s on the
// tracker's shorter route.
func (c *Client) AttachmentStream(ctx context.Context, pageID, id string, hdr http.Header) (*http.Response, error) {
	p := apiPath + "/content/" + url.PathEscape(id) + "/download"
	if c.cloud != nil {
		p = apiPath + "/content/" + url.PathEscape(pageID) + "/child/attachment/" + url.PathEscape(id) + "/download"
	}
	return c.Stream(ctx, http.MethodGet, p, hdr)
}

// nextPath turns a _links.next value into a path relative to c.base.
// Confluence returns host-absolute paths (/wiki/rest/…) or full URLs.
func (c *Client) nextPath(next string) string {
	if next == "" {
		return ""
	}
	if strings.HasPrefix(next, "http://") || strings.HasPrefix(next, "https://") {
		u, err := url.Parse(next)
		if err != nil {
			return ""
		}
		next = u.Path
		if u.RawQuery != "" {
			next += "?" + u.RawQuery
		}
	}
	// Strip /wiki prefix when present so base+path is correct.
	if strings.HasPrefix(next, "/wiki/") {
		return strings.TrimPrefix(next, "/wiki")
	}
	if strings.HasPrefix(next, "wiki/") {
		return "/" + strings.TrimPrefix(next, "wiki")
	}
	if !strings.HasPrefix(next, "/") {
		next = "/" + next
	}
	return next
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	return c.call(ctx, method, path, body, out, false)
}

// write is do() with the retry policy a state-changing request needs. A 500
// may mean Confluence already acted, so only 429 and 503 are retried. A 409
// (stale version) is never retried — it is returned as ErrConflict.
func (c *Client) write(ctx context.Context, method, path string, body, out any) error {
	return c.call(ctx, method, path, body, out, true)
}

// CreatePage POSTs a page to the origin. ADF is the atlas_doc_format value
// as a JSON string (the same representation the read path already handles).
// parentID, when non-empty, is sent as ancestors[0].id.
//
// The returned page is a GET of the new id, not the request body and not
// the POST envelope — the origin is the record.
func (c *Client) CreatePage(ctx context.Context, spaceKey, title, adf string, parentID string) (Page, error) {
	create := c.createPageV1
	if c.cloud != nil {
		create = c.createPageV2
	}
	id, err := create(ctx, spaceKey, title, adf, parentID)
	if err != nil {
		return Page{}, err
	}
	created := Page{ID: id, Type: "page", Title: title, Space: SpaceRef{Key: spaceKey}}
	if id == "" {
		return created, nil
	}
	got, err := c.Page(ctx, id)
	if err != nil {
		return created, fmt.Errorf("confluence: create landed, read failed: %w", err)
	}
	return got, nil
}

func (c *Client) createPageV1(ctx context.Context, spaceKey, title, adf, parentID string) (string, error) {
	body := map[string]any{
		"type":  "page",
		"title": title,
		"space": map[string]any{"key": spaceKey},
		"body": map[string]any{
			"atlas_doc_format": map[string]any{
				"value":          adf,
				"representation": "atlas_doc_format",
			},
		},
	}
	if parentID != "" {
		body["ancestors"] = []map[string]string{{"id": parentID}}
	}
	var created Page
	if err := c.write(ctx, http.MethodPost, apiPath+"/content", body, &created); err != nil {
		return "", err
	}
	return created.ID, nil
}

// UpdatePage PUTs a page. nextVersion must be the origin's current
// version.number + 1. A stale number is a 409 / ErrConflict — the caller
// refetches and decides; this method does not retry.
//
// The returned page is a GET after the write, same as CreatePage.
func (c *Client) UpdatePage(ctx context.Context, id, title, adf string, nextVersion int) (Page, error) {
	update := c.updatePageV1
	if c.cloud != nil {
		update = c.updatePageV2
	}
	if err := update(ctx, id, title, adf, nextVersion); err != nil {
		return Page{}, err
	}
	got, err := c.Page(ctx, id)
	if err != nil {
		return Page{ID: id, Type: "page", Title: title, Version: Version{Number: nextVersion}}, fmt.Errorf("confluence: update landed, read failed: %w", err)
	}
	return got, nil
}

func (c *Client) updatePageV1(ctx context.Context, id, title, adf string, nextVersion int) error {
	body := map[string]any{
		"type":  "page",
		"title": title,
		"version": map[string]any{
			"number": nextVersion,
		},
		"body": map[string]any{
			"atlas_doc_format": map[string]any{
				"value":          adf,
				"representation": "atlas_doc_format",
			},
		},
	}
	p := fmt.Sprintf("%s/content/%s", apiPath, url.PathEscape(id))
	return c.write(ctx, http.MethodPut, p, body, nil)
}

// AddPageComment POSTs a top-level comment on a page. ADF is the atlas_doc_format
// value as a JSON string, same as CreatePage.
func (c *Client) AddPageComment(ctx context.Context, pageID, adf string) (Comment, error) {
	if c.cloud != nil {
		return c.addPageCommentV2(ctx, pageID, adf)
	}
	body := map[string]any{
		"type":      "comment",
		"container": map[string]any{"id": pageID, "type": "page"},
		"body": map[string]any{
			"atlas_doc_format": map[string]any{
				"value":          adf,
				"representation": "atlas_doc_format",
			},
		},
	}
	var created Comment
	if err := c.write(ctx, http.MethodPost, apiPath+"/content", body, &created); err != nil {
		return Comment{}, err
	}
	return created, nil
}

// UploadAttachment adds one new file to a page (GDK-2065). A name the page
// already carries is Confluence's 400, passed through: replacing a file people
// may be linking to is not what "attach" says. Not retried, because the body
// is a stream.
func (c *Client) UploadAttachment(ctx context.Context, pageID, filename string, file io.Reader) ([]Attachment, error) {
	body, contentType := atlhttp.FilePart(filename, file)
	defer body.Close()
	p := fmt.Sprintf("%s/content/%s/child/attachment", apiPath, url.PathEscape(pageID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+p, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", c.auth)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", contentType)
	// Atlassian's cross-site check refuses an upload without it.
	req.Header.Set("X-Atlassian-Token", "no-check")
	res, err := httppolicy.DoWrite(httppolicy.UploadClient(c.HTTP), req)
	if err != nil {
		return nil, fmt.Errorf("POST %s: %w", p, err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("POST %s: %w", p, err)
	}
	if res.StatusCode >= 300 {
		return nil, statusError(http.MethodPost, p, res.StatusCode, data)
	}
	var out struct {
		Results []Attachment `json:"results"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("POST %s: %w", p, err)
	}
	return out.Results, nil
}

// Raw sends a request and returns the HTTP status and response body without
// JSON decoding. Path is relative to the wiki origin (e.g. /rest/api/… or
// /api/v2/… — not the /wiki prefix). Absolute URLs are rejected. mutating
// selects the write retry policy (429/503 only).
//
// A completed HTTP response always returns err == nil with the status and body
// (including non-2xx). err is reserved for transport failures and bad paths.
func (c *Client) Raw(ctx context.Context, method, path string, body []byte, mutating bool) (status int, out []byte, err error) {
	return atlhttp.DoRaw(ctx, c.transport(), method, path, body, len(body) > 0, mutating)
}

// Stream is Raw for bytes: the response body is handed back unread so an
// attachment never has to fit in memory (same contract as jira.Client.Stream,
// which GDK-1617 wrote for exactly this reason). The caller closes it. hdr
// passes Range and conditional headers through; every status, including
// non-2xx, comes back as a response with err == nil.
func (c *Client) Stream(ctx context.Context, method, path string, hdr http.Header) (*http.Response, error) {
	return atlhttp.Stream(ctx, c.transport(), method, path, hdr)
}

// RawWithHeaders is Raw that also returns the response headers — the surface
// `gadak api --headers` reads on wiki routes. Same retry and error
// contract as Raw.
func (c *Client) RawWithHeaders(ctx context.Context, method, path string, body []byte, mutating bool) (status int, hdr http.Header, out []byte, err error) {
	return atlhttp.DoRawWithHeaders(ctx, c.transport(), method, path, body, len(body) > 0, mutating)
}

// call is the JSON envelope over atlhttp.Call; the only Confluence-specific
// half is statusError.
func (c *Client) call(ctx context.Context, method, path string, body, out any, mutating bool) error {
	return atlhttp.Call(ctx, c.transport(), method, path, body, out, mutating,
		func(status int, data []byte) error { return statusError(method, path, status, data) })
}

// statusError maps a non-2xx answer: 404 is ErrNotFound with the body snippet,
// anything else an APIError, carrying the status line when the body is empty.
func statusError(method, path string, status int, data []byte) error {
	body := atlhttp.Snippet(data)
	if status == http.StatusNotFound {
		return fmt.Errorf("%s %s: %w: %s", method, path, ErrNotFound, body)
	}
	if body == "" {
		body = fmt.Sprintf("%d %s", status, http.StatusText(status))
	}
	if status == http.StatusGone {
		body = "the site has removed this API route; a newer gadak may be needed: " + body
	}
	return fmt.Errorf("%s %s: %w", method, path, &APIError{Status: status, Body: body})
}
