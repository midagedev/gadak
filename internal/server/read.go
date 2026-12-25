package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/midagedev/gadak/internal/adf"
	"log"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/retro"
	"github.com/midagedev/gadak/internal/store"
)

/* ── response shapes ──
 * Field names follow web/src/lib/types.ts, which is what the client actually
 * parses and stores verbatim in IndexedDB. Where contracts/api.md and the
 * client disagree the client wins; the divergences are listed in
 * contracts/api.md.
 */

// issueLite is the stored row plus the fields only configuration can supply.
type issueLite struct {
	store.IssueLite
	// TeamGroup is omitted entirely when no group taxonomy is configured, which
	// leaves the client's group surfaces empty rather than wrong.
	TeamGroup *string `json:"team_group,omitempty"`
	// extra carries the plugin enrichment fields, already keyed by their client
	// names (see derivedView.enrichRow).
	extra map[string]any
}

// MarshalJSON flattens the configured field aliases and the plugin enrichments
// into the row. The client reads `severity`, `deploy_status` and friends as
// top-level keys and encoding/json cannot inline a map, so the two objects are
// spliced. The extras come first on purpose: a stored field of the same name is
// later in the object and therefore wins in the client's JSON.parse.
func (l issueLite) MarshalJSON() ([]byte, error) {
	extra := make(map[string]any, len(l.Custom)+len(l.extra)+1)
	for k, v := range l.Custom {
		extra[k] = v
	}
	for k, v := range l.extra {
		extra[k] = v
	}
	if l.TeamGroup != nil {
		extra["team_group"] = *l.TeamGroup
	}
	l.IssueLite.Custom = nil // spread, never nested
	stored, err := json.Marshal(l.IssueLite)
	if err != nil {
		return nil, err
	}
	if len(extra) == 0 || len(stored) < 2 || stored[0] != '{' {
		return stored, nil
	}
	head, err := json.Marshal(extra)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(head)+len(stored))
	out = append(out, head[:len(head)-1]...) // drop the closing brace
	out = append(out, ',')
	return append(out, stored[1:]...), nil
}

type member struct {
	Email       string  `json:"email"`
	Name        string  `json:"name"`
	DisplayName *string `json:"display_name"`
	// ProfileImage is the field the client's Avatar reads; AvatarURL is the name
	// contracts/api.md uses. Same value, both spellings.
	ProfileImage  *string `json:"profile_image"`
	AvatarURL     *string `json:"avatar_url"`
	Department    *string `json:"department"`
	JobRole       *string `json:"job_role"`
	Group         *string `json:"group"`
	Status        *string `json:"status"`
	JiraAccountID *string `json:"jira_account_id"`
	// AccountType is the origin's account axis (GDK-590): "agent" for
	// built-in worker accounts, "app" for Cloud Connect ones, "atlassian" /
	// "customer" for humans. IsBot is jira.IsBotAccountType of it — the one
	// judgement, never a display-name guess. Both omitempty: absent for
	// accounts the catalog has no type for, which is the pre-v36 mirror and
	// every human.
	AccountType string `json:"account_type,omitempty"`
	IsBot       bool   `json:"is_bot,omitempty"`
}

// fieldSpecOut is the client's view of one configured custom field. IDs stay
// server-side; the client keys everything by alias.
type fieldSpecOut struct {
	Alias string `json:"alias"`
	Label string `json:"label"`
	Role  string `json:"role"`
	Kind  string `json:"kind,omitempty"`
}

type bootstrapResponse struct {
	ServerTime     string      `json:"server_time"`
	SyncVersion    int64       `json:"sync_version"`
	Members        []member    `json:"members"`
	MembersVersion string      `json:"members_version"`
	Issues         []issueLite `json:"issues"`
	SyncHealth     syncHealth  `json:"sync_health"`
	// FieldSpecs and FieldUsage drive the dynamic field surfaces: which rows a
	// detail panel shows, which filter axes exist, per current project scope.
	FieldSpecs []fieldSpecOut            `json:"field_specs"`
	FieldUsage map[string]map[string]int `json:"field_usage"`
	// Flow is the learned stale threshold (flowFields). Absent when the
	// workspace has no distribution to learn from, or when a threshold is
	// set explicitly — the one precedence decision this server owns.
	Flow *flowOut `json:"flow,omitempty"`
	// The session-strip boundary is deliberately not a body field: it rode
	// bootstrap's body for the 0.21 overlap only and 0.22 dropped it
	// (GDK-1548). X-Gadak-Session-Boundary is its one seat — set on 200 and
	// 304 alike, on bootstrap and delta, by setSessionBoundary.
}

type deltaResponse struct {
	ServerTime     string      `json:"server_time"`
	Upserted       []issueLite `json:"upserted"`
	DeletedKeys    []string    `json:"deleted_keys"`
	Members        []member    `json:"members"`
	MembersVersion string      `json:"members_version"`
	SyncHealth     syncHealth  `json:"sync_health"`
	// Specs ride the delta too: a long-lived tab that only ever polls delta
	// must still learn about a discovery that ran after its bootstrap.
	FieldSpecs []fieldSpecOut            `json:"field_specs"`
	FieldUsage map[string]map[string]int `json:"field_usage"`
	// Flow rides the delta for the same reason the specs do: the threshold
	// moves with the workspace, not with the tab's birth.
	Flow *flowOut `json:"flow,omitempty"`
}

/* ── bootstrap / delta ── */

// sessionBoundaryHeader carries the session strip's boundary — where the
// previous session of person reads ended — on every issues-sync answer, 200
// and 304 alike.
//
// GDK-1537: the boundary rode the bootstrap body only, so a client holding an
// unchanged issue set sent If-None-Match, got a bodiless 304, and kept a
// cached body that predates this session. The strip then went missing exactly
// on the morning nothing had happened overnight. The web has the same hole one
// step further out: a warm tab syncs by delta and never asks bootstrap again,
// so the boundary never reaches it at all.
//
// A header is the right seat. It is legal on a 304 (RFC 9110 §15.4.5), it costs
// one line, and it keeps the ETag about the issue set: the boundary comes from
// local.visits, which the mirror's sync version knows nothing about, so folding
// it into the ETag would force a full re-hydration at the start of every
// session. The body field that carried the same value on bootstrap 200s was
// dropped in 0.22, after the one-release overlap promised in 0.21 (GDK-1548):
// every shipped client reads the header, and the header is the only seat.
const sessionBoundaryHeader = "X-Gadak-Session-Boundary"

// setSessionBoundary computes the strip's boundary and puts it on the
// response. The single owner: bootstrap and delta both call it, and bootstrap
// calls it *before* the conditional branch so the 304 carries it too.
//
// Absence means no header is set at all — an empty header would make "no
// previous session" indistinguishable from "a server that forgot". A local.db
// error is logged and leaves it absent: the strip is an enrichment and never
// fails the response it rides on (flowFields' rule).
func (s *server) setSessionBoundary(w http.ResponseWriter, r *http.Request) {
	end, err := s.db.LastSessionEnd(r.Context(), s.now(), retro.SessionGap)
	if err != nil {
		log.Printf("server: last session end: %v", err)
		return
	}
	if end == nil {
		return
	}
	w.Header().Set(sessionBoundaryHeader, end.UTC().Format(config.ISOMilli))
}

func (s *server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	version, err := s.db.IssueVersion(r.Context())
	if err != nil {
		serverError(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(version))
	// Before the conditional branch on purpose (GDK-1537): a 304 has no body,
	// and the boundary is not part of what the ETag validates.
	s.setSessionBoundary(w, r)
	if etagMatches(r.Header.Get("If-None-Match"), version) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	lites, err := s.db.IssueLites(r.Context())
	if err != nil {
		serverError(w, r, err)
		return
	}
	view, err := s.derived(r.Context(), version, lites)
	if err != nil {
		serverError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, bootstrapResponse{
		ServerTime:     store.Now(),
		SyncVersion:    version,
		Members:        view.members,
		MembersVersion: view.membersVersion,
		Issues:         view.issues(lites),
		SyncHealth:     s.health(r.Context()),
		FieldSpecs:     s.fieldSpecsOut(),
		FieldUsage:     s.fieldUsageOut(r.Context()),
		Flow:           s.flowFields(r.Context(), version),
	})
}

// fieldSpecsOut projects the effective field specs for the client. Never nil —
// the client treats the empty list as "no custom fields configured".
func (s *server) fieldSpecsOut() []fieldSpecOut {
	specs := s.config().FieldSpecs()
	out := make([]fieldSpecOut, 0, len(specs))
	for _, sp := range specs {
		if sp.Alias == "" {
			continue
		}
		label := sp.Label
		if label == "" {
			label = sp.Alias
		}
		role := sp.Role
		if role == "" {
			role = "facet"
		}
		out = append(out, fieldSpecOut{Alias: sp.Alias, Label: label, Role: role, Kind: sp.Kind})
	}
	return out
}

// flowOut is the learned stale threshold: the p85 cycle time of the issues
// finished in the last 90 days. Absent unless the mirror has
// store.CycleP85MinSamples finished issues AND staleThresholdHours is unset.
//
// The unset check is the point: webConfig (settings.go) normalizes an unset
// threshold to 72 on the wire and loadConfig spreads the same default, so the
// client cannot tell unset from an explicit 72 — this fill, which reads the
// raw config, is the single owner of that precedence. A store error is logged
// and leaves the block absent; flow is an enrichment and never fails the
// bootstrap or delta it rides on.
type flowOut struct {
	CycleP85Hours float64 `json:"cycle_p85_hours"`
	Samples       int     `json:"samples"`
}

// flowFields computes the flow block for bootstrap/delta. nil means absent.
//
// version is the mirror's sync version, and the memo hangs off it (GDK-1429):
// the percentile reads only done issues in the mirror, so it cannot move
// without the sync version moving. Bootstrap and every delta used to walk the
// aggregate each time — a warm tab polling deltas once a minute paid the walk
// per poll on an unchanged mirror. The store call is injectable (s.cycleP85)
// so a test can count recomputes; the config gate and the error path stay
// live: a threshold set by a settings PUT must mask the memo immediately, and
// a transient store error must not be memoized as a permanent answer.
func (s *server) flowFields(ctx context.Context, version int64) *flowOut {
	if s.config().StaleThresholdHours > 0 {
		return nil
	}
	s.flowMu.Lock()
	if s.flowMemoSet && s.flowVersion == version {
		memo := s.flowMemo
		s.flowMu.Unlock()
		return memo
	}
	s.flowMu.Unlock()

	p85, samples, err := s.cycleTimeP85(ctx, s.now().Add(-90*24*time.Hour))
	if err != nil {
		log.Printf("server: flow cycle p85: %v", err)
		return nil
	}
	out := (*flowOut)(nil)
	if samples >= store.CycleP85MinSamples {
		out = &flowOut{CycleP85Hours: p85, Samples: samples}
	}
	s.flowMu.Lock()
	s.flowVersion = version
	s.flowMemo = out
	s.flowMemoSet = true
	s.flowMu.Unlock()
	return out
}

// cycleTimeP85 is the store call behind flowFields, via the injectable slot.
func (s *server) cycleTimeP85(ctx context.Context, since time.Time) (float64, int, error) {
	if s.cycleP85 != nil {
		return s.cycleP85(ctx, since)
	}
	return s.db.CycleTimeP85Hours(ctx, since)
}

// fieldUsageOut is project → alias → filled from the field_usage table. Never
// nil. A missing table row means the alias was never seen in that project.
func (s *server) fieldUsageOut(ctx context.Context) map[string]map[string]int {
	out := map[string]map[string]int{}
	rows, err := s.db.FieldUsage(ctx)
	if err != nil {
		return out
	}
	for _, r := range rows {
		m := out[r.ProjectKey]
		if m == nil {
			m = map[string]int{}
			out[r.ProjectKey] = m
		}
		m[r.Alias] = r.Filled
	}
	return out
}

func (s *server) handleDelta(w http.ResponseWriter, r *http.Request) {
	version, err := s.db.IssueVersion(r.Context())
	if err != nil {
		serverError(w, r, err)
		return
	}
	since := r.URL.Query().Get("since")
	upserted, err := s.db.IssueLitesSince(r.Context(), since)
	if err != nil {
		serverError(w, r, err)
		return
	}
	deleted, err := s.db.DeletedKeysSince(r.Context(), since, store.TombstoneIssues)
	if err != nil {
		serverError(w, r, err)
		return
	}
	view, err := s.derived(r.Context(), version, nil)
	if err != nil {
		serverError(w, r, err)
		return
	}
	// The header, not the body (GDK-1537): a warm web tab hydrates from
	// IndexedDB and then syncs by delta forever, so bootstrap's seat never
	// reaches it. The body key stays absent — a delta-carried *field* would
	// move the boundary under a long-lived tab, which is the thing the
	// "bootstrap only" rule was protecting. Both clients latch the first
	// value they see, so a header that moves cannot move the strip.
	s.setSessionBoundary(w, r)
	res := deltaResponse{
		ServerTime:     store.Now(),
		Upserted:       view.issues(upserted),
		DeletedKeys:    deleted,
		MembersVersion: view.membersVersion,
		SyncHealth:     s.health(r.Context()),
		FieldSpecs:     s.fieldSpecsOut(),
		FieldUsage:     s.fieldUsageOut(r.Context()),
		Flow:           s.flowFields(r.Context(), version),
	}
	// members ride along only when the client's hash is stale.
	if r.URL.Query().Get("mv") != view.membersVersion {
		res.Members = view.members
	}
	writeJSON(w, http.StatusOK, res)
}

// etagMatches accepts any `"<prefix>-<version>"` tag, not just the `"sv-"` one
// this server sends: the client's cache-hydration path invents `"in-<version>"`
// when it has a stored sync_version but no stored ETag, and answering 304 there
// saves a full re-hydration.
func etagMatches(header string, version int64) bool {
	if header == "" {
		return false
	}
	suffix := fmt.Sprintf("-%d\"", version)
	for _, tag := range strings.Split(header, ",") {
		if strings.HasSuffix(strings.TrimSpace(tag), suffix) {
			return true
		}
	}
	return false
}

/* ── detail ── */

type detailComment struct {
	CommentID         string          `json:"comment_id"`
	Author            *string         `json:"author"`
	AuthorEmail       *string         `json:"author_email"`
	AuthorAccountID   *string         `json:"author_account_id"`
	AuthorAccountType *string         `json:"author_account_type,omitempty"`
	Body              string          `json:"body"`
	RawBody           json.RawMessage `json:"raw_body"`
	CreatedAt         *string         `json:"created_at"`
	// The restriction the origin states (GDK-511 mirror columns → GDK-528
	// web badge): empty visibility is unrestricted, jsd_public nil = key
	// absent. Same wire keys handleComment echoes for a just-posted comment.
	VisibilityType  string `json:"visibility_type,omitempty"`
	VisibilityValue string `json:"visibility_value,omitempty"`
	JsdPublic       *bool  `json:"jsd_public,omitempty"`
}

type detailAttachment struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
	MimeType string `json:"mime_type"`
	Size     int64  `json:"size"`
	// MediaID is the ADF media node id, which the mirror does not carry. Empty
	// makes the client's ADF renderer fall back to matching on filename.
	MediaID         string `json:"media_id"`
	MediaCollection string `json:"media_collection"`
	IsImage         bool   `json:"is_image"`
	IsVideo         bool   `json:"is_video"`
	// IsArtifact marks an HTML attachment the artifact route serves inline,
	// sandboxed — the same isHTMLMediaType the route gates on, so
	// the flag can never name an id the route would 404. ArtifactURL is its
	// route, empty when not an artifact.
	IsArtifact  bool    `json:"is_artifact"`
	CacheStatus string  `json:"cache_status"`
	CreatedAt   *string `json:"created_at"`
	ContentURL  string  `json:"content_url"`
	ArtifactURL string  `json:"artifact_url"`
	// cacheKey is where the bytes live on this machine (attachmentCacheKey).
	cacheKey string
}

type historyEntry struct {
	At    *string `json:"at"`
	Field string  `json:"field"`
	From  *string `json:"from"`
	To    *string `json:"to"`
	By    *string `json:"by"`
	// AuthorID is the account id of `by` (GDK-590): attribution that does not
	// depend on localized display names. Additive — `by` stays.
	AuthorID *string `json:"author_id,omitempty"`
	// Categories are resolved from status ids, never from localized names.
	FromCategory *string `json:"from_category"`
	ToCategory   *string `json:"to_category"`
	// IsReopen is the server's reopen verdict for this row —
	// store.ReopenTransition over the categories above (GDK-1753). The web
	// used to keep its own done-only rule, so one changelog row could be a
	// red feed event and reopen_count=1 in SQL while its timeline dot stayed
	// grey. Always emitted, false included: absence is reserved for responses
	// from older servers, which the client treats as unpainted.
	IsReopen bool `json:"is_reopen"`
}

type linkedIssue struct {
	Key            string  `json:"key"`
	Type           string  `json:"type"`
	Direction      string  `json:"direction"`
	Summary        *string `json:"summary"`
	StatusCategory *string `json:"status_category"`
	// Phrase is the type's own sentence for this side ("blocks" / "is
	// blocked by"), rendered by origin.LinkPhrase from the mirror's
	// link_types catalog — the backend-side half of retiring the raw
	// direction token (GDK-1215). direction stays: it is the wire pair the
	// add form and dedupe key on. Absent when the catalog has no row for
	// the type, which is what the client's own catalog lookup is for.
	Phrase *string `json:"phrase,omitempty"`
}

type detailResponse struct {
	IssueKey string `json:"issue_key"`
	// DescriptionADF is the document to render — the origin's ADF when it
	// carries formatting, otherwise the body's text read as markdown
	// (adf.Present, GDK-1385). DescriptionMD is what the editor opens with;
	// FormatLoss names what saving that markdown would drop (empty when the
	// body round-trips). The mirror itself is untouched: Linear's ADF column
	// stays empty, a migrated wall stays one paragraph — only the response
	// is derived.
	DescriptionADF  json.RawMessage    `json:"description_adf"`
	DescriptionText string             `json:"description_text,omitempty"`
	DescriptionMD   string             `json:"description_md"`
	FormatLoss      []string           `json:"format_loss"`
	Attachments     []detailAttachment `json:"attachments"`
	Comments        []detailComment    `json:"comments"`
	History         []historyEntry     `json:"history"`
	LinkedIssues    []linkedIssue      `json:"linked_issues"`
	// RefPages / BacklinkPages are text-derived wiki cross-refs (item_refs).
	// Empty lists omit (omitempty), matching optional detail enrichments style.
	RefPages      []store.PageLite `json:"ref_pages,omitempty"`
	BacklinkPages []store.PageLite `json:"backlink_pages,omitempty"`
	// The four below come from plugin enrichments (docs/PLUGINS.md). With no
	// plugin writing them they stay null / [], which is what the client's
	// optional-field guards expect.
	DevelopmentOpinion json.RawMessage `json:"development_opinion"`
	QaContext          json.RawMessage `json:"qa_context"`
	Deploy             json.RawMessage `json:"deploy"`
	LinkedPRs          json.RawMessage `json:"linked_prs"`
	// WaitMs / ProgressMs are the lifecycle spans the CLI's durations line
	// prints (store.Durations, GDK-591) — wait since created, progress since
	// the latest entry into in-progress. Absent when the changelog cannot
	// answer: the detail chip renders nothing, never a 0.
	WaitMs     *int64 `json:"wait_ms,omitempty"`
	ProgressMs *int64 `json:"progress_ms,omitempty"`
	// LastVisitedAt / PreviousVisitAt are the two newest person reads of this
	// issue from local.db (store.LastVisits: ui or pre-V7 unknown — agent cli
	// reads are not the reader returning). The resume card diffs history and
	// comments against PreviousVisitAt, because LastVisitedAt may be this
	// very open. Absent when the issue was never opened in the app or
	// local.db cannot be read — never a zero value.
	LastVisitedAt   *string `json:"last_visited_at,omitempty"`
	PreviousVisitAt *string `json:"previous_visit_at,omitempty"`
	// Refs are cross-workspace / external pointers, each carrying the
	// target's live state when this machine mirrors that workspace
	// (GDK-1032). Empty omits.
	Refs []detailRef `json:"refs,omitempty"`
	// Bodies carries the body-role custom field values (ADF documents), keyed
	// by alias. List rows strip these; the detail panel renders them as blocks.
	Bodies map[string]json.RawMessage `json:"bodies"`
}

// MarshalJSON adds `key` as an alias of `issue_key` (GDK-255).
func (d detailResponse) MarshalJSON() ([]byte, error) {
	type wire detailResponse
	return store.MarshalWithIssueKeyAlias(d.IssueKey, wire(d))
}

// githubPRURL matches a GitHub pull-request URL. Origin-agnostic on purpose:
// a Linear issue carries these as URL attachments (its GitHub integration, its
// attachmentLinkGitHubPR mutation, or a hand-pasted link all store the same
// URL shape — verified live 2026-08-21, GDK-495), and a hand-attached link on
// any other origin earns the same treatment.
var githubPRURL = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/pull/(\d+)(?:[/?#]|$)`)

// prLinksFromAttachments derives the linked_prs payload from mirrored
// URL attachments and PR-shaped remote links when no plugin enrichment
// supplies one. The enrichment (kind='prs') stays the winner: it can carry
// state and author, which a bare URL cannot.
// LinkedPR is one GitHub pull request derived from the mirror (dev_links
// and/or a PR-shaped URL attachment or remote link).
type LinkedPR struct {
	Number int     `json:"number"`
	Title  string  `json:"title"`
	URL    string  `json:"url"`
	State  string  `json:"state"`
	Repo   *string `json:"repo"`
	Author *string `json:"author"`
	// LinkedBy / LinkedByID name who attached the link (dev_links actor,
	// GDK-589) — a different axis from Author: a bot linking a human's PR
	// keeps both. Absent for URL attachments, which carry no actor.
	LinkedBy   *string `json:"linked_by,omitempty"`
	LinkedByID *string `json:"linked_by_id,omitempty"`
}

// ListLinkedPRs merges the three mirrored PR sources: dev_links (the
// origin's development panel, GDK-497 — carries a state), PR-shaped URL
// attachments (GDK-495 — carry none), and PR-shaped remote links (GDK-530 —
// `gadak link KEY <url>` writes those on the built-in origin, and they carry
// no state either). Deduped by URL, dev_links winning, because a stated
// status beats an inferred blank; attachments and remote links tie, so the
// order between them is cosmetic (one URL cannot be both on the same
// origin). githubPRURL is the single PR-shape owner all three flow through.
func ListLinkedPRs(devLinks []store.DevLink, attachments []store.DetailAttachment, refs []store.RemoteLink) []LinkedPR {
	var prs []LinkedPR
	seen := map[string]bool{}
	add := func(url, title, state, linkedBy, linkedByID string) {
		var repo *string
		number := 0
		if m := githubPRURL.FindStringSubmatch(url); m != nil {
			if n, err := strconv.Atoi(m[2]); err == nil {
				number = n
			}
			r := m[1]
			repo = &r
		}
		prs = append(prs, LinkedPR{
			Number: number, Title: title, URL: url, State: state, Repo: repo,
			LinkedBy: nilIfEmpty(linkedBy), LinkedByID: nilIfEmpty(linkedByID),
		})
		seen[url] = true
	}
	for _, l := range devLinks {
		if l.Kind != "pullrequest" || seen[l.URL] {
			continue
		}
		add(l.URL, l.Title, jira.DevPRStatus(l.Status).Stored(), l.ActorName, l.Actor)
	}
	for _, a := range attachments {
		if seen[a.URL] || githubPRURL.FindStringSubmatch(a.URL) == nil {
			continue
		}
		add(a.URL, a.Filename, "", "", "")
	}
	for _, r := range refs {
		if seen[r.URL] || githubPRURL.FindStringSubmatch(r.URL) == nil {
			continue
		}
		// A remote link carries a curated title (`link --title`), unlike an
		// attachment's filename — still no state.
		add(r.URL, r.Title, "", "", "")
	}
	return prs
}

// MergedPRLinks is ListLinkedPRs encoded as the linked_prs JSON array.
// Empty input returns nil so omitempty callers can drop the field.
func MergedPRLinks(devLinks []store.DevLink, attachments []store.DetailAttachment, refs []store.RemoteLink) json.RawMessage {
	prs := ListLinkedPRs(devLinks, attachments, refs)
	if prs == nil {
		return nil
	}
	raw, err := json.Marshal(prs)
	if err != nil {
		return nil
	}
	return raw
}

func (s *server) handleDetail(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	// The body dialect is the workspace's origin type (GDK-1637): wiki
	// markup carried verbatim on a Jira Server origin, markdown everywhere
	// else. The store takes it as a parameter — it must not import config.
	dialect := origin.BodyDialect(s.config())
	d, err := s.db.DetailWithDialect(r.Context(), key, dialect)
	if errors.Is(err, store.ErrNotFound) {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	if err != nil {
		serverError(w, r, err)
		return
	}
	version, err := s.db.IssueVersion(r.Context())
	if err != nil {
		serverError(w, r, err)
		return
	}
	view, err := s.derived(r.Context(), version, nil)
	if err != nil {
		serverError(w, r, err)
		return
	}
	// Lifecycle spans, the same computation `gadak issue` prints (GDK-591):
	// Durations wants the id→category catalog, not the view's slice of it —
	// a changelog may pass through statuses no current issue holds.
	cats, err := s.db.StatusCategories(r.Context())
	if err != nil {
		serverError(w, r, err)
		return
	}
	spans := store.Durations(store.DurationsInput{
		Created:    d.Created,
		Changelog:  d.History,
		Categories: cats,
		Now:        s.now(),
	})

	desc := adf.Present(d.DescriptionADF, d.DescriptionText, dialect)
	if desc.Loss == nil {
		desc.Loss = []string{}
	}
	res := detailResponse{
		IssueKey:        d.IssueKey,
		DescriptionADF:  rawOrNull(desc.Display),
		DescriptionText: d.DescriptionText,
		DescriptionMD:   desc.Source,
		FormatLoss:      desc.Loss,
		// Attachments has one owner — wireAttachments below — which also owns
		// the []-when-empty wire shape (TestDetailAttachmentsEmptyIsArray).
		Comments:      make([]detailComment, 0, len(d.Comments)),
		History:       make([]historyEntry, 0, len(d.History)),
		LinkedIssues:  make([]linkedIssue, 0, len(d.LinkedIssues)),
		RefPages:      d.RefPages,
		BacklinkPages: d.BacklinkPages,
		LinkedPRs:     json.RawMessage("[]"),
		Bodies:        map[string]json.RawMessage{},
	}
	res.Refs = hydrateRefs(r.Context(), d.Refs)
	if spans.Wait != nil {
		ms := spans.Wait.Milliseconds()
		res.WaitMs = &ms
	}
	if spans.Progress != nil {
		ms := spans.Progress.Milliseconds()
		res.ProgressMs = &ms
	}
	// The resume card's boundary: the two newest person reads. local.db is a
	// personal-history cache, not origin data — a read error logs and leaves
	// both absent rather than failing the detail.
	if visits, err := s.db.LastVisits(r.Context(), store.VisitKindIssue, key, 2); err != nil {
		log.Printf("server: detail last visits %s: %v", key, err)
	} else if len(visits) > 0 {
		res.LastVisitedAt = &visits[0].ViewedAt
		if len(visits) > 1 {
			res.PreviousVisitAt = &visits[1].ViewedAt
		}
	}
	for alias := range view.bodyAliases {
		val, ok := d.Custom[alias]
		if !ok || val == nil {
			continue
		}
		if raw, err := json.Marshal(val); err == nil {
			res.Bodies[alias] = raw
		}
	}
	// The detail half of the plugin boundary: each kind maps to one response field.
	en, err := s.db.EnrichmentsFor(r.Context(), key)
	if err != nil {
		serverError(w, r, err)
		return
	}
	if p := payload(en["deploy"]); p != nil {
		res.Deploy = pick(p, "detail")
	}
	if p := payload(en["qa"]); p != nil {
		res.QaContext = pick(p, "context")
	}
	if p := payload(en["prs"]); p != nil {
		res.LinkedPRs = p
	} else if prs := MergedPRLinks(d.DevLinks, d.Attachments, d.Refs); prs != nil {
		res.LinkedPRs = prs
	}
	if p := payload(en["opinion"]); p != nil {
		res.DevelopmentOpinion = p
	}
	res.Attachments = s.wireAttachments(d.IssueKey, false, d.Attachments)
	for _, c := range d.Comments {
		id := c.ExternalID
		if id == "" {
			id = c.ID
		}
		res.Comments = append(res.Comments, detailComment{
			CommentID:         id,
			Author:            nilIfEmpty(c.Author),
			AuthorEmail:       nilIfEmpty(view.emailByAccount[c.AuthorID]),
			AuthorAccountID:   nilIfEmpty(c.AuthorID),
			AuthorAccountType: nilIfEmpty(view.accountTypeByAccount[c.AuthorID]),
			Body:              c.Body, // the client's fallback when the ADF will not render
			RawBody:           rawOrNull(adf.Present(c.BodyADF, c.Body, dialect).Display),
			CreatedAt:         nilIfEmpty(c.CreatedAt),
			VisibilityType:    c.VisibilityType,
			VisibilityValue:   c.VisibilityValue,
			JsdPublic:         c.JsdPublic,
		})
	}
	for _, h := range d.History {
		e := historyEntry{
			At:       nilIfEmpty(h.At),
			Field:    h.Field,
			From:     nilIfEmpty(h.FromValue),
			To:       nilIfEmpty(h.ToValue),
			By:       nilIfEmpty(h.Author),
			AuthorID: nilIfEmpty(h.AuthorID),
		}
		if h.Field == "status" {
			e.FromCategory = nilIfEmpty(view.categories[h.FromID])
			e.ToCategory = nilIfEmpty(view.categories[h.ToID])
			// The verdict is the derived one (GDK-1753): ReopenTransition is
			// the same function Derive's reopen_count/ReopenedAt column and
			// the feed's reopened events key on, so the wire cannot disagree
			// with either. Non-status rows are never reopens.
			e.IsReopen = store.ReopenTransition(view.categories[h.FromID], view.categories[h.ToID])
		}
		res.History = append(res.History, e)
	}
	// The phrase for each link's side comes from the mirror's own catalog
	// (GDK-1215): origin.LinkPhrase is the single owner of the
	// direction→sentence mapping, and the client no longer has to fetch a
	// catalog to avoid reading the wire token. Loaded once per detail, only
	// when there are links to name.
	var linkPhrases map[string][2]string
	if len(d.LinkedIssues) > 0 {
		linkPhrases = s.db.LinkTypePhrases()
	}
	for _, l := range d.LinkedIssues {
		li := linkedIssue{
			Key:            l.Key,
			Type:           l.Type,
			Direction:      l.Direction,
			Summary:        nilIfEmpty(l.Summary),
			StatusCategory: nilIfEmpty(l.StatusCategory),
		}
		if lt, ok := linkPhrases[strings.ToLower(l.Type)]; ok {
			li.Phrase = nilIfEmpty(origin.LinkPhrase(l.Direction, lt[0], lt[1]))
		}
		res.LinkedIssues = append(res.LinkedIssues, li)
	}
	// Start pulling the images down while the client renders the rest of the
	// detail, so opening an issue with screenshots does not wait on the origin
	// twice.
	s.warmAttachments(s.config(), res.IssueKey, res.Attachments, false)
	writeJSON(w, http.StatusOK, res)
}

// pageOwner is a page's URL owner: "pages/"+key, matching the
// pages/{key}/attachments/{id}/content/ route shape (GDK-1541). The
// cache's own owner is attachcache.PageOwner.
func pageOwner(key string) string { return "pages/" + key }

// wireAttachments builds the detail attachment list both details carry — the
// issue detail's and the page detail's — from one row shape (store rows that
// differ only in which table owns the item). This is the single owner of the
// field set: "issue detail has a field page detail lacks" is a class this
// function closes by construction, and the contract test measures.
func (s *server) wireAttachments(key string, page bool, atts []store.DetailAttachment) []detailAttachment {
	owner := key
	if page {
		owner = pageOwner(key)
	}
	// Never nil: an empty slice serializes as [], and the client reads
	// detail.attachments.length unguarded (DetailPanel.svelte), so a null
	// there kills the whole panel render — 68 e2e failures across unrelated
	// surfaces when an earlier version of this helper returned nil. The
	// empty-case wire shape is pinned by TestDetailAttachmentsEmptyIsArray.
	out := make([]detailAttachment, 0, len(atts))
	for _, a := range atts {
		id := a.ExternalID
		if id == "" {
			id = a.ID
		}
		cacheKey := s.attachmentCacheKey(key, page, id, a.CreatedAt, a.Size)
		isArtifact := isHTMLMediaType(a.MimeType)
		var artifactURLFor string
		if isArtifact {
			artifactURLFor = artifactURL(owner, id)
		}
		out = append(out, detailAttachment{
			ID:          id,
			Filename:    a.Filename,
			MimeType:    a.MimeType,
			Size:        a.Size,
			IsImage:     strings.HasPrefix(a.MimeType, "image/"),
			IsVideo:     strings.HasPrefix(a.MimeType, "video/"),
			IsArtifact:  isArtifact,
			CacheStatus: s.cacheStatus(cacheKey),
			CreatedAt:   nilIfEmpty(a.CreatedAt),
			ContentURL:  attachmentURL(owner, id),
			ArtifactURL: artifactURLFor,
			cacheKey:    cacheKey,
		})
	}
	return out
}

// attachmentURL builds the one URL shape the client's ADF renderer accepts as an
// image source: `<apiBase><owner>/attachments/<id>/content/`, unescaped, where
// owner is an issue key or "pages/"+page key. Changing it silently blocks every
// inline image (web/src/lib/adf.ts, safeMediaUrl).
func attachmentURL(owner, id string) string {
	return apiBase + owner + "/attachments/" + id + "/content/"
}

// artifactURL is attachmentURL's artifact-route sibling: same
// owner/id shape, the route that serves an HTML attachment as a sandboxed
// document instead of a download.
func artifactURL(owner, id string) string {
	return apiBase + owner + "/attachments/" + id + "/artifact/"
}

/* ── search ── */

func (s *server) handleSearch(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	res, err := s.db.Search(r.Context(), r.URL.Query().Get("q"), limit)
	if err != nil {
		serverError(w, r, err)
		return
	}
	// keys/total keep pre-R2 meaning for issue clients; pages/matches are additive.
	// Always emit pages and matches (empty) so clients can rely on the keys.
	if res.Pages == nil {
		res.Pages = []store.PageLite{}
	}
	if res.Keys == nil {
		res.Keys = []string{}
	}
	if res.Matches == nil {
		res.Matches = map[string]store.SearchMatch{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"keys": res.Keys, "pages": res.Pages, "total": res.Total, "matches": res.Matches,
	})
}

/* ── Confluence pages (R2) ── */

func (s *server) handlePages(w http.ResponseWriter, r *http.Request) {
	st, err := s.db.SyncState(r.Context(), "confluence")
	if err != nil {
		serverError(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(st.Version))
	if etagMatches(r.Header.Get("If-None-Match"), st.Version) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	pages, err := s.db.PageLites(r.Context())
	if err != nil {
		serverError(w, r, err)
		return
	}
	if pages == nil {
		pages = []store.PageLite{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"pages": pages, "total": len(pages)})
}

func (s *server) handlePageDetailKey(w http.ResponseWriter, r *http.Request, key string) {
	d, err := s.db.PageDetail(r.Context(), key)
	if err != nil {
		serverError(w, r, err)
		return
	}
	if d == nil {
		fail(w, http.StatusNotFound, "not_found")
		return
	}
	// The same derivation as issue bodies (GDK-1385): a page written as
	// typed text renders as the markdown it is. Pages are Confluence /
	// built-in wiki, so always the markdown dialect — the issue origin's
	// dialect (GDK-1637) does not reach them.
	d.BodyADF = rawOrNull(adf.Present(d.BodyADF, d.BodyText, adf.DialectMarkdown).Display)
	for i := range d.Comments {
		d.Comments[i].BodyADF = rawOrNull(adf.Present(d.Comments[i].BodyADF, d.Comments[i].BodyText, adf.DialectMarkdown).Display)
	}
	// The attachments ride the same wire the issue detail carries, built by
	// the same wireAttachments from the shared attachments table (GDK-1541).
	// Embedding keeps the page's own JSON shape as-is; only the attachments
	// field joins it.
	atts := s.wireAttachments(key, true, d.Attachments)
	d.Attachments = nil // raw rows never reach the wire (json:"-")
	res := struct {
		*store.PageDetail
		Attachments []detailAttachment `json:"attachments"`
	}{d, atts}
	s.warmAttachments(s.config(), key, atts, true)
	writeJSON(w, http.StatusOK, res)
}

// rawOrNull keeps the JSON contract of description_adf / raw_body / body_adf:
// an absent document serializes as null, never as an empty string.
func rawOrNull(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("null")
	}
	return raw
}

// handlePreview renders a markdown draft the way a save would store it —
// the editor's Preview tab (GDK-1385). One converter, server-side; the web
// keeps no markdown parser of its own.
// POST preview/ — {"text": markdown, "base": ADF | omitted}. base is the
// body the draft was opened from; with it, the draft's placeholders resolve
// to that body's preserved nodes exactly as a save would (GDK-1396), and a
// placeholder it cannot honour is 409 placeholder with the reason.
func (s *server) handlePreview(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text string          `json:"text"`
		Base json.RawMessage `json:"base"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		fail(w, http.StatusBadRequest, "invalid_body")
		return
	}
	// A wiki-markup draft previews the way its save stores it (GDK-1637):
	// the verbatim codeBlock Present shows, never a markdown parse of
	// markup that is not markdown — and none of the placeholder machinery
	// a base would resolve, which a verbatim carry has no use for.
	if origin.BodyDialect(s.config()) == adf.DialectWiki {
		writeJSON(w, http.StatusOK, map[string]any{"adf": adf.Present(nil, body.Text, adf.DialectWiki).Display})
		return
	}
	if len(body.Base) > 0 && string(body.Base) != "null" {
		doc, _, err := adf.FromMarkdownWith(body.Text, body.Base)
		if err != nil {
			failMsg(w, http.StatusConflict, "placeholder", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"adf": doc})
		return
	}
	if adf.HasPlaceholders(body.Text) {
		failMsg(w, http.StatusConflict, "placeholder", "a placeholder needs the body it came from; send it as base")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"adf": adf.FromMarkdown(body.Text)})
}

/* ── derived view (members, group index, status categories) ── */

// derivedView is what bootstrap, delta and detail all need but the store does
// not hold: the member directory and its hash, the account-id → email index the
// detail panel resolves comment authors through, and the status id → category
// map history entries are annotated from. Building it scans the mirror, so it is
// cached until either the sync version or the configuration moves.
type derivedView struct {
	key            string
	members        []member
	membersVersion string
	emailByAccount map[string]string
	// accountTypeByAccount is the cached origin account catalog (GDK-590):
	// what detail comments label their authors with, and what marks bots on
	// the people axis. Empty for a pre-v36 mirror, which simply labels nobody.
	accountTypeByAccount map[string]string
	// actorsByIssue is the per-row half of the people axis above (GDK-590):
	// which account ids touched each issue — comment, changelog entry, or
	// dev-panel link. Rows serialize it as `actor_ids`; the client's actor
	// filter narrows on it with no extra round trip.
	actorsByIssue  map[string][]string
	categories     map[string]string
	groupByEmail   map[string]string
	groupByAccount map[string]string
	rules          []config.GroupRule
	queryGroup     map[string]string
	groupsEnabled  bool
	// Plugin enrichments the list rows carry, by issue key. They are cached with
	// everything else here, which is exactly as fresh as the ETag: a plugin that
	// forgets to bump sync_state.version gets no refetch either way (docs/PLUGINS.md).
	deploy map[string]json.RawMessage
	qa     map[string]json.RawMessage
	// bodyAliases are the field aliases whose values are documents (role=body).
	// List rows strip them — a 60-issue page must not carry sixty ADF bodies —
	// and the detail response is where they surface.
	bodyAliases map[string]bool
}

// testBeforeDerived, if set, runs after the cache-miss check and before
// IssueLites / buildView. Tests use it as a barrier to prove s.mu is not
// held across the rebuild. Production is nil (one pointer compare on miss).
var testBeforeDerived func()

// derived returns the cached view for this sync version, rebuilding it when
// stale. lites may be nil, in which case it scans; bootstrap passes the rows it
// already read so the mirror is scanned once per request, not twice.
//
// s.mu contract: no IO under this lock. The critical section is the
// cached-view pointer; IssueLites, EnrichmentsByKind, GroupQueryHits, and
// buildView run with the lock released. This is the HTTP list path — one
// cache miss must not serialise every other derived caller. (The field
// itself lives on server in server.go; this is the only writer.)
func (s *server) derived(ctx context.Context, version int64, lites []store.IssueLite) (*derivedView, error) {
	key := fmt.Sprintf("%d:%d", version, s.gen.Load())
	s.mu.Lock()
	if s.cached != nil && s.cached.key == key {
		v := s.cached
		s.mu.Unlock()
		return v, nil
	}
	s.mu.Unlock()

	if testBeforeDerived != nil {
		testBeforeDerived()
	}

	if lites == nil {
		var err error
		if lites, err = s.db.IssueLites(ctx); err != nil {
			return nil, err
		}
	}
	v, err := s.buildView(ctx, key, lites)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	if s.cached != nil && s.cached.key == key {
		v = s.cached
	} else {
		live := fmt.Sprintf("%d:%d", version, s.gen.Load())
		if s.cached == nil || key == live {
			s.cached = v
		}
	}
	s.mu.Unlock()
	return v, nil
}

func (s *server) buildView(ctx context.Context, key string, lites []store.IssueLite) (*derivedView, error) {
	cfg := s.config()
	v := &derivedView{
		key:                  key,
		emailByAccount:       map[string]string{},
		accountTypeByAccount: map[string]string{},
		actorsByIssue:        map[string][]string{},
		categories:           map[string]string{},
		groupByEmail:         map[string]string{},
		groupByAccount:       map[string]string{},
		rules:                cfg.GroupRules,
		bodyAliases:          map[string]bool{},
	}
	for _, sp := range cfg.FieldSpecs() {
		if sp.Role == "body" && sp.Alias != "" {
			v.bodyAliases[sp.Alias] = true
		}
	}
	var err error
	if v.deploy, err = s.db.EnrichmentsByKind(ctx, "deploy"); err != nil {
		return nil, err
	}
	if v.qa, err = s.db.EnrichmentsByKind(ctx, "qa"); err != nil {
		return nil, err
	}
	byEmail := map[string]*member{}
	byAccount := map[string]*member{}
	addMember := func(email string, name *string, accountID *string) {
		email = strings.TrimSpace(email)
		acc := strings.TrimSpace(deref(accountID))
		if email == "" && acc == "" {
			return
		}
		var m *member
		if acc != "" {
			m = byAccount[acc]
		}
		if m == nil && email != "" {
			m = byEmail[email]
		}
		if m == nil {
			m = &member{}
		}
		if m.Email == "" && email != "" {
			m.Email = email
		}
		if m.Name == "" {
			m.Name = deref(name)
		}
		if m.JiraAccountID == nil && acc != "" {
			m.JiraAccountID = nilIfEmpty(acc)
		}
		if acc != "" {
			byAccount[acc] = m
		}
		if email != "" {
			byEmail[email] = m
		}
	}
	for i := range lites {
		l := &lites[i]
		if l.StatusID != "" && l.StatusCategory != "" {
			v.categories[l.StatusID] = l.StatusCategory
		}
		// Seed from either identifier. Key is account_id when present so an
		// email-hidden site still populates ⌘K / person / avatar; email-only
		// rows still join. Same person as an id-only row plus an email row
		// collapses to one member.
		addMember(deref(l.AssigneeEmail), l.Assignee, l.AssigneeID)
		addMember(deref(l.ReporterEmail), l.Reporter, l.ReporterID)
	}
	// Actors of comments, changelog entries and dev-panel links join the
	// people axis (GDK-590): a bot that only commented — never assignee,
	// never reporter — was invisible before. The axis stays a derived
	// extension rather than a new one: same member shape, same config
	// override, keyed by account id exactly like an email-hidden human.
	actors, err := s.db.QueryIssueActors(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range actors {
		name := a.ActorName
		acc := a.ActorID
		addMember("", &name, &acc)
		// Per-row index for the same axis: sorted for a stable payload —
		// the view query's UNION ALL order is an implementation detail.
		if acc != "" && !slices.Contains(v.actorsByIssue[a.IssueKey], acc) {
			v.actorsByIssue[a.IssueKey] = append(v.actorsByIssue[a.IssueKey], acc)
		}
	}
	for key := range v.actorsByIssue {
		sort.Strings(v.actorsByIssue[key])
	}
	// The account catalog labels every member the two passes above produced.
	catalog, err := s.db.UserCatalog(ctx)
	if err != nil {
		return nil, err
	}
	for _, u := range catalog {
		if u.AccountType != "" {
			v.accountTypeByAccount[u.AccountID] = u.AccountType
		}
	}
	// Configuration wins: group, department, job role and avatar exist nowhere
	// else.
	for _, cm := range cfg.Members {
		if cm.Email == "" {
			continue
		}
		m := byEmail[cm.Email]
		if m == nil && cm.JiraAccountID != "" {
			m = byAccount[cm.JiraAccountID]
		}
		if m == nil {
			m = &member{Email: cm.Email}
		}
		if m.Email == "" {
			m.Email = cm.Email
		}
		byEmail[cm.Email] = m
		if cm.JiraAccountID != "" {
			byAccount[cm.JiraAccountID] = m
		}
		if cm.Name != "" {
			m.Name = cm.Name
		} else if m.Name == "" {
			m.Name = cm.DisplayName
		}
		m.DisplayName = nilIfEmpty(cm.DisplayName)
		m.Department = nilIfEmpty(cm.Department)
		m.JobRole = nilIfEmpty(cm.JobRole)
		m.Group = nilIfEmpty(cm.Group)
		m.ProfileImage = nilIfEmpty(cm.AvatarURL)
		m.AvatarURL = m.ProfileImage
		if cm.JiraAccountID != "" {
			m.JiraAccountID = nilIfEmpty(cm.JiraAccountID)
		}
		if cm.Group != "" {
			v.groupByEmail[cm.Email] = cm.Group
			if cm.JiraAccountID != "" {
				v.groupByAccount[cm.JiraAccountID] = cm.Group
			}
			v.groupsEnabled = true
		}
	}
	if q := strings.TrimSpace(cfg.GroupQuery); q != "" {
		// Degrade rather than block the boot: this query validates as a SELECT
		// at save time, but nothing checks that the tables and columns it names
		// still exist, so a typo or a renamed field surfaces here — and
		// returning the error takes bootstrap down with it, which leaves no way
		// to reach the settings dialog that would fix the query. Falling
		// through costs the classification and nothing else; groupRules and the
		// assignee's member group are the same fallbacks a missing key gets.
		hits, err := s.db.GroupQueryHits(ctx, config.ResolveWhoAmI(cfg), q)
		if err != nil {
			log.Printf("server: groupQuery: %v", err)
		} else {
			v.queryGroup = hits
			v.groupsEnabled = true
		}
	}
	v.groupsEnabled = v.groupsEnabled || len(cfg.GroupRules) > 0

	seen := map[*member]struct{}{}
	v.members = make([]member, 0, len(byEmail)+len(byAccount))
	collect := func(m *member) {
		if m == nil {
			return
		}
		if _, ok := seen[m]; ok {
			return
		}
		seen[m] = struct{}{}
		if m.JiraAccountID != nil && m.Email != "" {
			v.emailByAccount[*m.JiraAccountID] = m.Email
		}
		if acc := deref(m.JiraAccountID); acc != "" {
			// The one bot judgement (jira.IsBotAccountType) — never a
			// display-name guess, never re-derived here.
			m.AccountType = v.accountTypeByAccount[acc]
			m.IsBot = jira.IsBotAccountType(m.AccountType)
		}
		v.members = append(v.members, *m)
	}
	for _, m := range byAccount {
		collect(m)
	}
	for _, m := range byEmail {
		collect(m)
	}
	sort.Slice(v.members, func(i, j int) bool {
		if v.members[i].Email != v.members[j].Email {
			return v.members[i].Email < v.members[j].Email
		}
		return deref(v.members[i].JiraAccountID) < deref(v.members[j].JiraAccountID)
	})
	v.membersVersion = hashMembers(v.members)
	return v, nil
}

// hashMembers is the token the client returns as `mv`; equal hashes let delta
// skip the member payload.
func hashMembers(members []member) string {
	b, err := json.Marshal(members)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (v *derivedView) issues(lites []store.IssueLite) []issueLite {
	out := make([]issueLite, 0, len(lites))
	for _, l := range lites {
		// Body-role values are documents; the list row drops them and the
		// detail response carries them instead.
		if len(v.bodyAliases) > 0 && len(l.Custom) > 0 {
			for alias := range v.bodyAliases {
				delete(l.Custom, alias)
			}
		}
		out = append(out, issueLite{IssueLite: l, TeamGroup: v.group(l), extra: v.enrichRow(l.IssueKey)})
	}
	return out
}

// enrichRow is the list half of the plugin boundary: the `deploy` payload's
// status object becomes `deploy_status`, and the `qa` payload's impact object is
// spread as the `qa_impact_*` / `qa_runs` / `qa_suites` fields the client filters
// on. A plugin cannot shadow a mirrored field this way — enrichment keys are
// serialized before the stored ones, so the stored value is what survives
// JSON.parse.
func (v *derivedView) enrichRow(key string) map[string]any {
	extra := map[string]any{}
	if p := payload(v.deploy[key]); p != nil {
		extra["deploy_status"] = pick(p, "status")
	}
	if p := payload(v.qa[key]); p != nil {
		var impact map[string]json.RawMessage
		if json.Unmarshal(pick(p, "impact"), &impact) == nil {
			for k, val := range impact {
				extra[k] = val
			}
		}
	}
	// The people axis's per-row half (GDK-590): which accounts touched this
	// issue. Same slot the plugins use — serialized ahead of stored fields,
	// and `actor_ids` is not a stored name, so nothing can be shadowed.
	if len(v.actorsByIssue[key]) > 0 {
		extra["actor_ids"] = v.actorsByIssue[key]
	}
	if len(extra) == 0 {
		return nil
	}
	return extra
}

// payload guards the one place this server copies bytes written by another
// process straight into a response: invalid JSON would corrupt the whole
// document, so it is dropped instead.
func payload(p json.RawMessage) json.RawMessage {
	if len(p) == 0 || !json.Valid(p) {
		return nil
	}
	return p
}

// pick unwraps `{"status": …}` / `{"impact": …}` / `{"detail": …}` / `{"context": …}`
// and passes anything else through whole, so a plugin that writes the bare
// object documented in data-model.md still works.
func pick(p json.RawMessage, field string) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(p, &m) == nil {
		if v, ok := m[field]; ok {
			return v
		}
	}
	return p
}

// group classifies one issue: the first matching rule wins, otherwise the
// assignee's configured group. Nothing configured means the field is omitted
// rather than sent as null, which keeps the client's group surfaces empty
// instead of showing a bogus bucket.
func (v *derivedView) group(l store.IssueLite) *string {
	if !v.groupsEnabled {
		return nil
	}
	if g, ok := v.queryGroup[l.IssueKey]; ok {
		return nilIfEmpty(g)
	}
	for _, r := range v.rules {
		if ruleMatches(r, l) {
			return nilIfEmpty(r.Group)
		}
	}
	if group := v.groupByAccount[deref(l.AssigneeID)]; group != "" {
		return nilIfEmpty(group)
	}
	return nilIfEmpty(v.groupByEmail[deref(l.AssigneeEmail)])
}

// ruleMatches: conditions are ANDed, values inside one condition are ORed, an
// empty condition is always true.
func ruleMatches(r config.GroupRule, l store.IssueLite) bool {
	if len(r.Projects) > 0 && !slices.Contains(r.Projects, l.ProjectKey) {
		return false
	}
	if len(r.Labels) > 0 && !overlaps(r.Labels, l.Labels) {
		return false
	}
	if len(r.Components) > 0 && !overlaps(r.Components, l.Components) {
		return false
	}
	return true
}

func overlaps(want, have []string) bool {
	for _, v := range have {
		if slices.Contains(want, v) {
			return true
		}
	}
	return false
}
