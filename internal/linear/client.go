// Package linear is the GraphQL client for a Linear workspace: viewer, teams,
// workflow states, cursor-paged issues with an updatedAt watermark filter, and
// — since GDK-360 — the three write verbs (create issue, update issue,
// comment) the origin.Writer adapter routes through. The constitution article
// is unchanged: writes pass through the origin, and these methods are that
// origin path for Linear; the mirror itself is still never written directly.
//
// The API key lives only in the Authorization header. It is never put in an
// error, a log line, or a URL — the same article-8 discipline internal/jira
// follows. This package contains no logging at all.
//
// Why not internal/atlhttp: that package is the shared transport for
// *Atlassian Cloud* clients, and its headline guarantee is path safety —
// joining a caller-supplied path onto a configured site so the Authorization
// header cannot wander off-host. Linear has one fixed endpoint and no path
// parameter, so that machinery has nothing to do. Retry/backoff, Retry-After,
// the 64 MiB response cap, and the usage counters come from httppolicy — the
// host-neutral owner — not a copy. Rate-limit visibility stays here: Linear
// states its budget in response headers (x-ratelimit-*), which Atlassian
// never did. The API key is sent bare (no Bearer prefix).
package linear

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/midagedev/gadak/internal/httppolicy"
)

// Endpoint is the single Linear GraphQL URL. Personal API keys are the only
// credential shape this client supports.
const Endpoint = "https://api.linear.app/graphql"

// maxPageSize is the largest first: value the API accepted in testing
// (2026-08-18: first: 250 returned 200). Values above it are clamped, not
// rejected, so a caller guessing "1000" still gets a working page size.
const maxPageSize = 250

// defaultPageSize keeps request complexity well under the complexity budget
// while making a page worth committing.
const defaultPageSize = 50

// authError is a rejected Linear credential (HTTP 401 or 403). Error() keeps
// the "linear:" prefix so last_error names the source. RejectedCredential
// satisfies the duck-typed marker IsRejectedCredential already publishes, so
// a future Watch wiring is detected without a per-source branch and without
// importing atlhttp (this package is not an Atlassian client; see the
// package comment).
//
// A comparable value type plus the package-level ErrAuth var keeps
// errors.Is(err, linear.ErrAuth) working for existing and future callers.
type authError struct{}

func (authError) Error() string       { return "linear: credential rejected" }
func (authError) RejectedCredential() {}

// ErrAuth is the Linear-named rejected credential. Callers keep using
// errors.Is(err, linear.ErrAuth). It deliberately does not unwrap to
// atlhttp.ErrAuth: that sentinel's identity is "Atlassian credential
// rejected", and importing the Atlassian transport package for a Linear
// client would couple this package to a host family it never talks to.
var ErrAuth error = authError{}

// ErrNotFound is Linear's "the query answered, but no such issue" — the
// issue(id:) node came back null. Callers check it with
// errors.Is(err, linear.ErrNotFound); sync.SyncLinearIssue tombstones the
// mirror row on it (GDK-1889). A transport or GraphQL error deliberately
// does not unwrap to this sentinel: an unreachable endpoint is not a
// deletion.
var ErrNotFound = errors.New("linear: issue not found")

// Client talks to one Linear workspace over GraphQL.
type Client struct {
	// apiKey is sent bare in the Authorization header — no "Bearer" prefix.
	// Linear rejects the prefixed form with a 400 that says so outright
	// (measured 2026-08-18), which is why the header shape is pinned by a
	// test. Assigned only by New.
	apiKey string

	// Endpoint is overridable so tests can point at an httptest server.
	// Production callers get the constant from New.
	Endpoint string

	HTTP *http.Client
	// Retries is the total number of attempts per request; Backoff is the
	// first wait, doubling per attempt and capped at 30 s.
	Retries int
	Backoff time.Duration

	// usage and rate are process-local observability; see Usage and
	// LastRateLimit. They never block a request.
	usage httppolicy.Meter
	rate  atomic.Pointer[RateLimit]
}

// New builds a Client for a personal API key. HTTP timeout, Retries, and
// Backoff come from httppolicy (same owner as jira and confluence New).
func New(apiKey string) *Client {
	c := &Client{
		apiKey:   apiKey,
		Endpoint: Endpoint,
		HTTP:     &http.Client{Timeout: httppolicy.DefaultTimeout()},
		Retries:  httppolicy.DefaultRetries,
		Backoff:  httppolicy.DefaultBackoff,
	}
	return c
}

// IssueOpts scopes an Issues call. All fields are optional; the zero value
// pages every issue the credential can see, live ones only.
type IssueOpts struct {
	// TeamID restricts the page to one team (filter.team.id.eq). IDs come
	// from Teams; keys are display-facing and never a filter key.
	TeamID string
	// TeamIDs restricts one listing to several teams (filter.team.id.in).
	TeamIDs []string
	// UpdatedAfter is an ISO-8601 timestamp and becomes filter.updatedAt.gte
	// — the incremental-sync watermark. Verified live: the gte and gt
	// comparators both exist on IssueFilter.updatedAt.
	UpdatedAfter string
	// UpdatedBefore becomes filter.updatedAt.lte: the rest of a listing that
	// was cut off at this stamp.
	UpdatedBefore string
	// IncludeArchived asks for archived rows too (archivedAt set), which a
	// reconcile pass needs so an archived issue is not misread as deleted.
	IncludeArchived bool
	// PageSize clamps to [1, maxPageSize]; 0 means defaultPageSize.
	PageSize int
}

// Viewer returns the authenticated user. It is the minimal credential check
// (Jira's /myself equivalent). The result carries personal data (name,
// email): log neither.
func (c *Client) Viewer(ctx context.Context) (User, error) {
	var page struct {
		Viewer User `json:"viewer"`
	}
	if err := c.gql(ctx, queryViewer, nil, &page); err != nil {
		return User{}, err
	}
	return page.Viewer, nil
}

// cursor walks one cursor-paged Linear query to exhaustion. base carries the
// call's fixed variables ("after" is added per page, never into base, which
// stays reusable); each page decodes into a fresh envelope of the caller's
// shape, which page consumes and reports the connection's cursor state — an
// error from page ends the walk right there, as the per-call loops it
// replaced did. Five call sites shared this loop before it had a name.
func cursor[T any](ctx context.Context, c *Client, query string, base map[string]any, page func(*T) (PageInfo, error)) error {
	after := ""
	for {
		vars := maps.Clone(base)
		if after != "" {
			vars["after"] = after
		}
		var p T
		if err := c.gql(ctx, query, vars, &p); err != nil {
			return err
		}
		info, err := page(&p)
		if err != nil {
			return err
		}
		if !info.HasNextPage || info.EndCursor == "" {
			return nil
		}
		after = info.EndCursor
	}
}

// Teams lists every team the credential can see.
func (c *Client) Teams(ctx context.Context) ([]Team, error) {
	out := []Team{}
	err := cursor(ctx, c, queryTeams, map[string]any{}, func(p *struct {
		Teams TeamConnection `json:"teams"`
	}) (PageInfo, error) {
		out = append(out, p.Teams.Nodes...)
		return p.Teams.PageInfo, nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// TeamCycles lists one team's cycles — the sprint listing of the Linear
// sprint mapping (GDK-1667). An unknown or invisible team answers null and
// reads as zero cycles: a scoped workspace naming a team the credential
// cannot see mirrors no boards for it, the same honest absence the issue
// pass produces.
func (c *Client) TeamCycles(ctx context.Context, teamID string) ([]Cycle, error) {
	out := []Cycle{}
	err := cursor(ctx, c, queryTeamCycles, map[string]any{"team": teamID}, func(p *struct {
		Team struct {
			Cycles CycleConn `json:"cycles"`
		} `json:"team"`
	}) (PageInfo, error) {
		out = append(out, p.Team.Cycles.Nodes...)
		return p.Team.Cycles.PageInfo, nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// WorkflowStates returns a team's status catalog. This is the id → type map
// the status_category mapping needs (MAPPING.md): state names are display
// text, types are the stable axis.
func (c *Client) WorkflowStates(ctx context.Context, teamID string) ([]WorkflowState, error) {
	out := []WorkflowState{}
	err := cursor(ctx, c, queryWorkflowStates, map[string]any{
		"filter": map[string]any{
			"team": map[string]any{"id": map[string]any{"eq": teamID}},
		},
	}, func(p *struct {
		WorkflowStates WorkflowStateConnection `json:"workflowStates"`
	}) (PageInfo, error) {
		out = append(out, p.WorkflowStates.Nodes...)
		return p.WorkflowStates.PageInfo, nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Issues pages issues newest-updated-first and calls fn once per page, which
// is what lets a sync commit page by page — the same contract as
// jira.Client.Search. Pagination is cursor-based (pageInfo.endCursor);
// verified live that following the cursor returns exactly the next rows.
func (c *Client) Issues(ctx context.Context, opts IssueOpts, fn func([]Issue) error) error {
	filter := map[string]any{}
	updated := map[string]any{}
	if opts.UpdatedAfter != "" {
		updated["gte"] = opts.UpdatedAfter
	}
	if opts.UpdatedBefore != "" {
		updated["lte"] = opts.UpdatedBefore
	}
	if len(updated) > 0 {
		filter["updatedAt"] = updated
	}
	if opts.TeamID != "" {
		filter["team"] = map[string]any{"id": map[string]any{"eq": opts.TeamID}}
	} else if len(opts.TeamIDs) > 0 {
		filter["team"] = map[string]any{"id": map[string]any{"in": opts.TeamIDs}}
	}

	size := opts.PageSize
	if size <= 0 {
		size = defaultPageSize
	}
	if size > maxPageSize {
		size = maxPageSize
	}

	return cursor(ctx, c, queryIssues, map[string]any{
		"first":           size,
		"filter":          filter,
		"includeArchived": opts.IncludeArchived,
	}, func(p *struct {
		Issues IssueConnection `json:"issues"`
	}) (PageInfo, error) {
		if len(p.Issues.Nodes) > 0 {
			if err := fn(p.Issues.Nodes); err != nil {
				return PageInfo{}, err
			}
		}
		return p.Issues.PageInfo, nil
	})
}

// graphRequest is the GraphQL over HTTP envelope.
type graphRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables,omitempty"`
}

// graphResponse is the reply envelope. GraphQL answers errors as HTTP 200
// with an errors array; Linear also uses HTTP 400 plus the same envelope
// for rate limits (errors[].extensions.code == "RATELIMITED").
type graphResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []struct {
		Message    string `json:"message"`
		Extensions struct {
			Code string `json:"code"`
		} `json:"extensions"`
	} `json:"errors"`
}

// retryableGraphQL is the single retry decision for every GraphQL response.
// Status alone is not enough: Linear rate-limits with HTTP 400 or 200 plus
// errors[].extensions.code == "RATELIMITED" (documented at
// https://linear.app/developers/rate-limiting, "Handling rate limit
// errors"). Other GraphQL codes stay final — this is not a new
// infinite-retry class.
//
// RATELIMITED is a pre-execution rejection: Linear does not run the
// document once the bucket is empty, the same class as 429/503 (the server
// states it did not act). Mutations therefore retry it too. A 500 on a
// mutation still does not retry.
func retryableGraphQL(status int, env graphResponse, mutating bool) bool {
	if graphQLRateLimited(env) {
		return true
	}
	if mutating {
		return httppolicy.IsRetryableWrite(status)
	}
	return httppolicy.IsRetryable(status)
}

func graphQLRateLimited(env graphResponse) bool {
	for _, e := range env.Errors {
		if e.Extensions.Code == "RATELIMITED" {
			return true
		}
	}
	return false
}

func graphQLErrorMessages(env graphResponse) string {
	msgs := make([]string, 0, len(env.Errors))
	for _, e := range env.Errors {
		msgs = append(msgs, e.Message)
	}
	return strings.Join(msgs, "; ")
}

// gql sends one query and unmarshals data into out. Errors never contain the
// API key: the key travels only in the Authorization header, and response
// bodies (the only foreign text in an error) cannot echo a header they never
// saw.
func (c *Client) gql(ctx context.Context, query string, vars map[string]any, out any) error {
	return c.gqlCall(ctx, query, vars, out, false)
}

// gqlWrite is gql with the retry policy a state-changing request needs — the
// same discipline jira's write() applies: a 500 or a dropped connection may
// mean Linear already acted and the answer was lost, so a retry could create
// the issue twice. Only 429 and 503, where the server states it did not act,
// are retried (httppolicy.IsRetryableWrite), plus GraphQL RATELIMITED — Linear
// documents that as a pre-execution rejection (the mutation does not run).
// Transport failures stay final. Everything else — auth header, usage
// counters, rate-limit notes — is shared with reads, because both are the
// same gqlCall.
func (c *Client) gqlWrite(ctx context.Context, query string, vars map[string]any, out any) error {
	return c.gqlCall(ctx, query, vars, out, true)
}

// gqlCall is the one HTTP path every GraphQL document takes, read or
// mutation; mutating only selects the retry policy.
func (c *Client) gqlCall(ctx context.Context, query string, vars map[string]any, out any, mutating bool) error {
	payload, err := json.Marshal(graphRequest{Query: query, Variables: vars})
	if err != nil {
		return err
	}

	for attempt := 0; ; attempt++ {
		actx, sent := httppolicy.TrackSent(ctx)
		req, err := http.NewRequestWithContext(actx, http.MethodPost, c.Endpoint, strings.NewReader(string(payload)))
		if err != nil {
			return err
		}
		// Bare key. "Authorization: Bearer <key>" is rejected by Linear with
		// a 400 telling you to remove the prefix — pinned by test.
		req.Header.Set("Authorization", c.apiKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")

		res, err := c.HTTP.Do(req)
		c.usage.NoteRequest()
		if err != nil {
			// A mutating request is not retried on a transport failure
			// either: the request may have reached Linear and only the reply
			// was lost, so a retry could apply the write twice.
			if !mutating && sent.RetryRead(err, attempt, c.Retries) {
				if werr := httppolicy.Wait(ctx, c.Backoff, attempt, "", &c.usage); werr != nil {
					return werr
				}
				c.usage.NoteRetry()
				continue
			}
			if mutating {
				err = sent.WriteErr(err)
			}
			return fmt.Errorf("POST /graphql: %w", err)
		}
		data, readErr := io.ReadAll(io.LimitReader(res.Body, httppolicy.MaxBody))
		res.Body.Close()
		c.usage.NoteStatus(res.StatusCode)
		c.noteRateLimit(res.Header)

		if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
			// A rejected credential is final: retrying would burn the rate
			// budget for an answer that cannot change.
			return fmt.Errorf("POST /graphql: %w (%d %s)", ErrAuth, res.StatusCode, http.StatusText(res.StatusCode))
		}
		// Parse the envelope on every status so RATELIMITED inside a 400
		// body is visible to retryableGraphQL. A failed parse leaves env
		// empty and the decision falls back to the HTTP status.
		var env graphResponse
		envErr := json.Unmarshal(data, &env)
		// Wait reuses httppolicy's Retry-After path. Linear documents
		// x-ratelimit-*-reset as leaky-bucket window-end stamps (epoch-ms),
		// not a retry delay — converting those to Retry-After would stall
		// until the hour rolls over. Live presence of Retry-After on
		// RATELIMITED is unverified here (httptest only).
		if retryableGraphQL(res.StatusCode, env, mutating) && attempt < c.Retries-1 {
			if werr := httppolicy.Wait(ctx, c.Backoff, attempt, res.Header.Get("Retry-After"), &c.usage); werr != nil {
				return werr
			}
			c.usage.NoteRetry()
			continue
		}
		if readErr != nil && res.StatusCode >= 200 && res.StatusCode < 300 {
			if !mutating && sent.RetryRead(readErr, attempt, c.Retries) {
				if werr := httppolicy.Wait(ctx, c.Backoff, attempt, "", &c.usage); werr != nil {
					return werr
				}
				c.usage.NoteRetry()
				continue
			}
			if mutating {
				readErr = sent.WriteErr(readErr)
			}
			return fmt.Errorf("POST /graphql: %w", readErr)
		}
		// GraphQL errors — including HTTP 400 + RATELIMITED after the
		// budget is spent — surface as messages only. The raw body is
		// not copied into the error: extensions can carry arbitrary
		// fields and must not land in last_error (article 8).
		if envErr == nil && len(env.Errors) > 0 {
			return fmt.Errorf("POST /graphql: linear: graphql error: %s", httppolicy.Snippet([]byte(graphQLErrorMessages(env))))
		}
		if res.StatusCode >= 300 {
			return fmt.Errorf("POST /graphql: linear: %d %s: %s", res.StatusCode, http.StatusText(res.StatusCode), httppolicy.Snippet(data))
		}
		if envErr != nil {
			return fmt.Errorf("POST /graphql: bad JSON: %w", envErr)
		}
		if out == nil || len(env.Data) == 0 {
			return nil
		}
		return json.Unmarshal(env.Data, out)
	}
}

// Usage is the host-neutral HTTP usage snapshot (httppolicy.Usage). The
// same type as atlhttp.Usage / jira.Usage / confluence.Usage, so
// TakeUsage satisfies sync.usageTaker without a conversion.
type Usage = httppolicy.Usage

// Usage returns the current counters without resetting them.
func (c *Client) Usage() Usage { return c.usage.Snapshot() }

// TakeUsage returns the counters and zeroes the numeric fields so a
// flusher can accumulate without double-counting.
//
// LastThrottledAt is a timestamp, not a counter, and is not cleared.
func (c *Client) TakeUsage() Usage { return c.usage.Take() }

// Issue fetches one issue by UUID or human identifier ("MID-5") — issue(id:)
// accepts both. The write adapter resolves user-typed keys through this.
func (c *Client) Issue(ctx context.Context, idOrIdentifier string) (Issue, error) {
	var res struct {
		Issue *Issue `json:"issue"`
	}
	if err := c.gql(ctx, queryIssue, map[string]any{"id": idOrIdentifier}, &res); err != nil {
		return Issue{}, err
	}
	if res.Issue == nil {
		return Issue{}, fmt.Errorf("linear: issue %q: %w", idOrIdentifier, ErrNotFound)
	}
	return *res.Issue, nil
}

// maxConnFollowUps caps every Complete* follow loop so a stuck HasNextPage
// cannot loop forever. 40 extra pages is 2000 comments on top of the inline
// 50; one number keeps the three connections from drifting.
const maxConnFollowUps = 40

// connPage is the JSON shape every Linear connection shares: the cursor
// envelope plus a node slice. The named *Conn types in types.go carry the
// same two fields; a follow-up page does not need their names to decode.
type connPage[T any] struct {
	PageInfo PageInfo `json:"pageInfo"`
	Nodes    []T      `json:"nodes"`
}

// fetchConn runs one after-cursor page fetch against a nested issue
// connection. Every connection answers the same issue → <field> envelope,
// so only the query document, the field name, and the node type differ; the
// two-step decode (field map, then the typed page) is what lets one generic
// body serve all three. A null issue is the caller's "not found".
func fetchConn[T any](ctx context.Context, c *Client, query, field, issueID, after string) (connPage[T], error) {
	var env struct {
		Issue map[string]json.RawMessage `json:"issue"`
	}
	if err := c.gql(ctx, query, map[string]any{"id": issueID, "after": after}, &env); err != nil {
		return connPage[T]{}, err
	}
	if env.Issue == nil {
		// The same null issue Client.Issue answers with the sentinel: it was
		// deleted between that read and this follow-up page (GDK-1895).
		return connPage[T]{}, fmt.Errorf("linear: issue %q: %w", issueID, ErrNotFound)
	}
	raw := env.Issue[field]
	if len(raw) == 0 {
		return connPage[T]{}, fmt.Errorf("linear: issue %q answered without %s", issueID, field)
	}
	var page connPage[T]
	return page, json.Unmarshal(raw, &page)
}

// followConn drives one connection's cursor pagination on an issue: while
// the page envelope says more nodes exist (and the follow-up cap holds),
// fetch the next page and append it. page and nodes point into the issue's
// connection field, so the loop's writes land exactly where the three
// per-connection loops wrote before. An empty page ends the walk with
// HasNextPage cleared — the envelope is not trusted to converge on its own.
func followConn[T any](ctx context.Context, c *Client, query, field, issueID string, maxFollowUps int, page *PageInfo, nodes *[]T) error {
	for n := 0; page.HasNextPage; n++ {
		if n >= maxFollowUps || page.EndCursor == "" {
			break
		}
		next, err := fetchConn[T](ctx, c, query, field, issueID, page.EndCursor)
		if err != nil {
			return err
		}
		if len(next.Nodes) == 0 {
			page.HasNextPage = false
			break
		}
		*nodes = append(*nodes, next.Nodes...)
		*page = next.PageInfo
	}
	return nil
}

// CompleteComments follows Issue.Comments.PageInfo until HasNextPage is false
// (or the follow-up cap). The inline page is kept; later nodes are appended.
// A no-op when there is no next page. Callers replace the child list from
// the completed Nodes slice.
func (c *Client) CompleteComments(ctx context.Context, iss *Issue) error {
	if iss == nil {
		return nil
	}
	return followConn(ctx, c, queryIssueComments, "comments", iss.ID, maxConnFollowUps,
		&iss.Comments.PageInfo, &iss.Comments.Nodes)
}

// CompleteLabels follows Issue.Labels.PageInfo the same way CompleteComments
// follows comments. Truncation stays observable if the cap is hit.
func (c *Client) CompleteLabels(ctx context.Context, iss *Issue) error {
	if iss == nil {
		return nil
	}
	return followConn(ctx, c, queryIssueLabels, "labels", iss.ID, maxConnFollowUps,
		&iss.Labels.PageInfo, &iss.Labels.Nodes)
}

// CompleteAttachments follows Issue.Attachments.PageInfo the same way
// CompleteComments follows comments. Truncation stays observable if the
// cap is hit.
func (c *Client) CompleteAttachments(ctx context.Context, iss *Issue) error {
	if iss == nil {
		return nil
	}
	return followConn(ctx, c, queryIssueAttachments, "attachments", iss.ID, maxConnFollowUps,
		&iss.Attachments.PageInfo, &iss.Attachments.Nodes)
}

// LooksLikeID reports whether s is a Linear UUID (the shape issues.assignee_id
// stores). Assign of a mirror id must reach Users() as id.eq, not only as
// displayName/email contains.
func LooksLikeID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
				return false
			}
		}
	}
	return true
}

// SprintID derives the integer the mirror stores for a Linear cycle (and for
// the one-board-per-team boards row, from the team UUID): FNV-1a 64 of the
// UUID string, top bit cleared so it fits SQLite's signed INTEGER, 0 mapped
// to 1 so the id is never zero (0 would read as "no cycle"). One owner by
// design — sync builds the sprints/boards rows and the issue's sprint_id from
// it, and the write adapter resolves a sprint id back to a cycle by the same
// derive, so the two directions cannot drift. The UUID itself stays in
// sprints.external_id; the mirror never stores origin data it cannot
// rebuild, and the derived integer is presentation of the id, not a second
// identity. A collision with another UUID's derive is a 63-bit hash clash
// and is not defended against — a workspace would need ~3×10⁹ cycles.
func SprintID(uuid string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(uuid))
	id := int64(h.Sum64() &^ (1 << 63))
	if id == 0 {
		return 1
	}
	return id
}

// CycleState is the sprint_state of a cycle at instant now — the single owner
// of the date rule, used by the issue projection and the sprints listing
// alike so the two agree by construction. A cycle has no state field on the
// wire: completedAt set, or endsAt at or before now, means closed; else
// startsAt at or before now means active; else future. Unparseable stamps
// read as absent — the same honest-absence rule MAPPING.md applies
// everywhere, never a guess that flips a state.
func CycleState(startsAt, endsAt, completedAt string, now time.Time) string {
	if completedAt != "" {
		return "closed"
	}
	if end, err := time.Parse(time.RFC3339, endsAt); err == nil && !now.Before(end) {
		return "closed"
	}
	if start, err := time.Parse(time.RFC3339, startsAt); err == nil && !now.Before(start) {
		return "active"
	}
	return "future"
}

// Users searches workspace members by name for assignee pickers. An empty
// query lists the first page unfiltered. A UUID query also matches id.eq so
// `gadak assign KEY <issues.assignee_id>` reaches the same user the hint
// names.
func (c *Client) Users(ctx context.Context, query string) ([]User, error) {
	vars := map[string]any{}
	if query != "" {
		or := []any{
			map[string]any{"displayName": map[string]any{"containsIgnoreCase": query}},
			map[string]any{"email": map[string]any{"containsIgnoreCase": query}},
		}
		if LooksLikeID(query) {
			or = append(or, map[string]any{"id": map[string]any{"eq": query}})
		}
		vars["filter"] = map[string]any{"or": or}
	}
	var res struct {
		Users struct {
			Nodes []User `json:"nodes"`
		} `json:"users"`
	}
	if err := c.gql(ctx, queryUsers, vars, &res); err != nil {
		return nil, err
	}
	return res.Users.Nodes, nil
}
