package main

// gadak status — sync state and row counts.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/pairing"
	"github.com/midagedev/gadak/internal/store"
	syncer "github.com/midagedev/gadak/internal/sync"
)

func cmdStatus(args []string) error {
	fs := newFlagSet("status")
	asJSON := fs.Bool("json", false, "emit JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	// store.Open migrates the mirror (schema v7 field_usage). status only reads
	// issue rows; it may create an empty mirror when none exists yet.
	db, err := openStore()
	if err != nil {
		return err
	}
	defer db.Close()

	st := map[string]any{
		"profile":          config.Profile(),
		"workspace":        workspaceJSONName(),
		"workspace_source": workspaceJSONSource(),
	}
	ctx := context.Background()
	jiraSS, jiraErr := db.SyncState(ctx, "jira")
	linearSS, linearErr := db.SyncState(ctx, "linear")
	confSS, confErr := db.SyncState(ctx, "confluence")
	issueSS, issueSSErr := db.IssueSyncState(ctx)
	if ss := issueSS; issueSSErr == nil {
		st["watermark"] = ss.Watermark
		st["version"] = ss.Version
		st["schema_version"] = ss.SchemaVersion // live PRAGMA; SyncState is the owner (GDK-526)
		st["sync_count"] = ss.SyncCount
		if ss.LastFullSyncAt != nil && *ss.LastFullSyncAt != "" {
			st["last_full_sync_at"] = *ss.LastFullSyncAt
		}
		if ss.LastError != nil && *ss.LastError != "" {
			st["last_error"] = *ss.LastError
		}
		if ss.FirstSyncAt != nil && *ss.FirstSyncAt != "" {
			st["first_sync_at"] = *ss.FirstSyncAt
		}
		// GDK-1400: the origin-side key count from the last two-way
		// reconcile. Diagnosing the field case meant pairing a second
		// machine to the same origin to learn that number; it is the one
		// fact that says whether this mirror holds what its origin holds.
		if ss.Reconcile.Ran() {
			st["reconcile"] = reconcileJSON(ss.Reconcile)
		}
	}
	if jiraErr == nil && linearErr == nil {
		sources := map[string]any{
			"jira":   syncStateJSON(jiraSS),
			"linear": syncStateJSON(linearSS),
		}
		// GDK-810: confluence is the source warnIfStale most often names
		// when watermark is fresh; keep it on the same JSON map so
		// `status --json` `.sources.<id>.synced_at` matches the sql warning.
		if confErr == nil {
			sources["confluence"] = syncStateJSON(confSS)
		}
		st["sources"] = sources
	}
	if n, err := db.TableCount(ctx, "issues"); err == nil {
		st["issues"] = n
	}
	// GDK-628: the comments table holds issue and page comments alike, so a
	// raw TableCount("comments") row was a mixed figure under an
	// issue-sounding label. Split it by meaning: issue_comments reuses the
	// settings runtime's owner (IssueCommentCount), page_comments is its
	// counterpart — the two surfaces cannot disagree by definition.
	if n, err := db.IssueCommentCount(ctx); err == nil {
		st["issue_comments"] = n
	}
	if n, err := db.PageCommentCount(ctx); err == nil {
		st["page_comments"] = n
	}
	if n, err := db.TableCount(ctx, "pages"); err == nil {
		st["pages"] = n
	}
	usage, err := db.APIUsageSummary(ctx)
	if err != nil {
		usage = store.APIUsageSummary{Today: store.APIUsageDay{Day: time.Now().UTC().Format("2006-01-02")}}
	}
	st["api_usage"] = usage

	cfg, err := config.Load()
	if err != nil {
		// Soft: the mirror is already open. Name the config problem on
		// stderr (and in --json) so `gadak status` can diagnose a locked
		// or corrupt file instead of swallowing the error.
		fmt.Fprintf(os.Stderr, "gadak: config: %v\n", err)
		st["config_error"] = err.Error()
	}
	kind, _ := origin.Describe(cfg)
	st["kind"] = kind
	if cfg != nil {
		// The two axes kind used to conflate (GDK-1278). kind stays.
		st["origin_type"] = cfg.OriginType()
		st["transport"] = cfg.Transport()
	}
	if rem, err := origin.PairedStatus(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "gadak: pairing: %v\n", err)
		st["pairing_error"] = err.Error()
	} else if rem != nil {
		st["pairing"] = map[string]string{
			"endpoint": rem.Endpoint,
			"label":    rem.Label,
			// The pair-time record (GDK-1273): what the home serve said
			// it was, and which side is older. Empty record → "unknown";
			// the sentence form is pairingSkewSentence.
			"server_version": rem.ServerVersion,
			"skew":           pairing.VersionSkew(rem.ServerVersion, version),
		}
	}
	// Diagnostic only: status stays exit 0. The sentence is the same one
	// sync/writes/open/api print (GDK-454). Paired workspaces have a
	// credential, so they do not take this branch (GDK-449).
	if cfg != nil && !cfg.HasCredential() {
		fmt.Fprintf(os.Stderr, "gadak: %v\n", config.ErrNotConfigured)
	}
	if cfg != nil {
		st["frozen"] = cfg.SyncFrozen()
	}
	// The resolved actor (GDK-586): the one place an agent can check that
	// its identity was recognized (env > config > Claude Code detection)
	// before writing to a built-in or paired origin. Absent when the
	// ladder resolves nothing — writes then use the origin's default user.
	if actor, ok := config.ResolveActor(cfg); ok {
		st["actor"] = actor
	}
	// The origin's language (GDK-597), next to the actor row — the two things
	// an agent reads to know who it writes as and what the origin will call
	// things back. Built-in only: a connected workspace's language is the
	// Atlassian account's, not ours.
	if cfg != nil && cfg.HasBuiltInOrigin() {
		st["locale"] = cfg.EffectiveLocale()
	}
	// GDK-1677: the mirror-owned first-sync fact — the same doc the serve
	// poll emits, so both surfaces answer "is a sync filling this mirror?"
	// identically. Present only while a first full sync is actually running.
	if doc := syncer.FirstSync(ctx, db, cfg); doc != nil {
		st["first_sync"] = doc
	}
	st["custom_fields"] = cfg.CustomFieldsStatus()
	notMirrored, notConfigured := projectScopeMismatch(cfg, db)
	st["projects_configured_not_in_mirror"] = notMirrored
	st["projects_in_mirror_not_configured"] = notConfigured
	var tokenExpiry config.TokenExpiry
	if cfg != nil {
		tokenExpiry = cfg.TokenExpiryAt(time.Now().UTC())
		st["token_expiry"] = tokenExpiry
	}
	wiki := wikiPathStatus(cfg)
	if confErr == nil && confSS.LastError != nil && *confSS.LastError != "" {
		wiki["last_error"] = *confSS.LastError
	}
	st["wiki"] = wiki

	// GDK-1496: an empty dev_links table means one of two very different
	// things — no pull requests, or a workspace that never asks. The flag
	// is config.MirrorsDevLinks, the same owner sync consults, so the two
	// surfaces can never disagree.
	if rows, issues, err := db.CountDevLinks(ctx); err == nil {
		st["dev_links"] = map[string]any{
			"mirrored": cfg.MirrorsDevLinks(),
			"rows":     rows,
			"issues":   issues,
		}
	}

	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(st)
	}
	for _, k := range []string{"profile", "kind", "issues", "issue_comments", "page_comments", "pages", "watermark", "version", "last_full_sync_at", "last_error"} {
		if v, ok := st[k]; ok && v != "" {
			fmt.Printf("%-18s %v\n", k, v)
		}
	}
	// GDK-810: the same sources.synced_at strings warnIfStale prints.
	// Compare `<id>.synced_at` here with `(synced_at …)` on the sql warning.
	printSourceSyncedAt("jira", jiraSS, jiraErr)
	printSourceSyncedAt("linear", linearSS, linearErr)
	printSourceSyncedAt("confluence", confSS, confErr)
	if doc, ok := st["first_sync"].(*syncer.FirstSyncDoc); ok {
		fmt.Printf("%-18s %s\n", "first sync", formatFirstSyncLine(doc))
	}
	if issueSSErr == nil {
		if line := formatReconcileLine(issueSS.Reconcile, time.Now()); line != "" {
			fmt.Printf("%-18s %s\n", "reconcile", line)
		}
	}
	if frozen, ok := st["frozen"].(bool); ok && frozen {
		fmt.Printf("%-18s %v\n", "frozen", true)
	}
	if actor, ok := st["actor"].(config.ResolvedActor); ok {
		line := actor.Slug
		if actor.Name != "" && actor.Name != actor.Slug {
			line += " — " + actor.Name
		}
		// The actor.trailer switch beside the identity, so a person can see
		// whether Jira/Linear writes will carry the attribution line (the
		// built-in origin records the actor as the author instead). Kind
		// rides beside source (GDK-1973): a person block says person, every
		// other rung is an agent.
		trailer := "off"
		if cfg.ActorTrailerEnabled() {
			trailer = "on"
		}
		fmt.Printf("%-18s %s (%s · %s) · trailer %s\n", "actor", line, actor.Source, actor.Kind, trailer)
	}
	if loc, ok := st["locale"].(string); ok {
		fmt.Printf("%-18s %s\n", "locale", loc)
	}
	if p, ok := st["pairing"].(map[string]string); ok {
		fmt.Printf("paired with %q (%s)\n", p["label"], p["endpoint"])
		if line := pairingSkewSentence(p["server_version"], version); line != "" {
			fmt.Printf("%-18s %s\n", "pairing skew", line)
		}
	}
	if line := formatWikiStatusLine(wiki); line != "" {
		fmt.Printf("%-18s %s\n", "wiki", line)
	}
	if line := formatAPIUsageLine(usage); line != "" {
		fmt.Printf("%-18s %s\n", "api (today)", line)
	}
	if tokenExpiry.Message != "" {
		fmt.Println(tokenExpiry.Message)
	}
	if len(notMirrored) > 0 {
		fmt.Printf("%-18s %s\n", "configured, not in the mirror", strings.Join(notMirrored, ", "))
	}
	if len(notConfigured) > 0 {
		fmt.Printf("%-18s %s\n", "in the mirror, not configured", strings.Join(notConfigured, ", "))
	}
	return nil
}

// printSourceSyncedAt writes one text-mode row for a source that has a
// stored sources.synced_at. The key is `<id>.synced_at` so it lines up
// with the other 18-column status labels and with the sql warning's
// `(synced_at …)` (GDK-810). Empty / missing / fetch error: skip.
func printSourceSyncedAt(id string, ss store.SyncState, err error) {
	if err != nil {
		return
	}
	if ss.SyncedAt == nil || *ss.SyncedAt == "" {
		return
	}
	fmt.Printf("%-18s %s\n", id+".synced_at", *ss.SyncedAt)
}

// projectScopeMismatch compares config.Projects with distinct project_key
// values already in the mirror (GDK-809). Empty Projects means "every
// project" — that is not a mismatch. Does not call the origin.
// projectScopeMismatch reads the sides through sync.ProjectScopeDiff — the
// one owner of the config↔mirror comparison (GDK-973), scoped to Jira keys so
// a Linear team key never reads as "in the mirror, not configured" (the
// unscoped DISTINCT this used to run had that false positive latent). Empty
// slices, not nil: the status JSON always carries both arrays.
func projectScopeMismatch(cfg *config.Config, db *store.DB) (notMirrored, notConfigured []string) {
	notMirrored, notConfigured = []string{}, []string{}
	if cfg == nil || db == nil || len(cfg.Projects) == 0 {
		return notMirrored, notConfigured
	}
	counts, err := db.ProjectIssueCounts(context.Background(), syncer.SourceID)
	if err != nil {
		return notMirrored, notConfigured
	}
	empty, extra := syncer.ProjectScopeDiff(cfg, counts)
	notMirrored = append(notMirrored, empty...)
	notConfigured = append(notConfigured, extra...)
	return notMirrored, notConfigured
}

func mirrorProjectKeys(db *store.DB) ([]string, error) {
	if db == nil {
		return nil, fmt.Errorf("nil db")
	}
	rows, err := db.Query(`SELECT DISTINCT project_key FROM issues_raw WHERE project_key IS NOT NULL AND project_key != '' ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		k = strings.TrimSpace(k)
		if k != "" {
			out = append(out, k)
		}
	}
	return out, rows.Err()
}

func printProjectScopeWarnings(cfg *config.Config, db *store.DB) {
	notMirrored, notConfigured := projectScopeMismatch(cfg, db)
	if len(notMirrored) > 0 {
		fmt.Fprintf(os.Stderr, "warning: configured, not in the mirror: %s\n", strings.Join(notMirrored, ", "))
	}
	if len(notConfigured) > 0 {
		fmt.Fprintf(os.Stderr, "warning: in the mirror, not configured: %s\n", strings.Join(notConfigured, ", "))
	}
}

func syncStateJSON(ss store.SyncState) map[string]any {
	m := map[string]any{
		"watermark":  ss.Watermark,
		"version":    ss.Version,
		"sync_count": ss.SyncCount,
	}
	if ss.ScopeHash != "" {
		m["scope_hash"] = ss.ScopeHash
	}
	if ss.Reconcile.Ran() {
		m["reconcile"] = reconcileJSON(ss.Reconcile)
	}
	if ss.SyncedAt != nil && *ss.SyncedAt != "" {
		m["synced_at"] = *ss.SyncedAt
	}
	if ss.LastFullSyncAt != nil && *ss.LastFullSyncAt != "" {
		m["last_full_sync_at"] = *ss.LastFullSyncAt
	}
	if ss.LastError != nil && *ss.LastError != "" {
		m["last_error"] = *ss.LastError
	}
	if ss.FirstSyncAt != nil && *ss.FirstSyncAt != "" {
		m["first_sync_at"] = *ss.FirstSyncAt
	}
	return m
}

// formatFirstSyncLine is the text-mode row for the in-progress first sync
// (GDK-1677): `issues 1,200 / 3,514 · wiki next`. The denominator and the
// wiki fragment appear only when the facts exist.
func formatFirstSyncLine(d *syncer.FirstSyncDoc) string {
	line := d.Phase + " " + syncer.FormatCount(d.Fetched)
	if d.Total != nil {
		line += " / " + syncer.FormatCount(*d.Total)
	}
	if d.WikiPending {
		line += " · wiki next"
	}
	return line
}

// reconcileJSON publishes the last two-way reconcile's tally (GDK-1400).
// upstream_keys is the origin's own count for the configured scope, so
// comparing it with `issues` answers "is this mirror level with its origin?"
// — the question that previously took a second machine paired to the same
// origin to answer.
func reconcileJSON(r store.ReconcileStats) map[string]any {
	return map[string]any{
		"at":              r.At,
		"upstream_keys":   r.UpstreamKeys,
		"missing_fetched": r.MissingFetched,
		"changed_fetched": r.ChangedFetched,
		"gone_deleted":    r.GoneDeleted,
	}
}

// formatReconcileLine is the human row for the same tally. Empty when no
// reconcile has run: a line of zeroes would read as "checked, all level",
// which is the opposite of "never checked".
func formatReconcileLine(r store.ReconcileStats, now time.Time) string {
	if !r.Ran() {
		return ""
	}
	changed := ""
	if r.ChangedFetched > 0 {
		changed = " · " + syncer.FormatCount(r.ChangedFetched) + " fetched changed"
	}
	return fmt.Sprintf("%s upstream · %s fetched missing%s · %s deleted · %s",
		syncer.FormatCount(r.UpstreamKeys), syncer.FormatCount(r.MissingFetched), changed,
		syncer.FormatCount(r.GoneDeleted), relativeAge(r.At, now))
}

// wikiPathStatus reports whether the wiki sync pass will run for this
// workspace. Reasons reuse the refusal strings the pass itself returns:
// "sync: confluence is not configured" (internal/sync/confluence.go) and
// "origin: site, email and token are required" (internal/origin.errNeedCredential).
// No site, email, or token is copied into the map.
func wikiPathStatus(cfg *config.Config) map[string]any {
	out := map[string]any{}
	if cfg == nil || cfg.Confluence == nil {
		out["path"] = "skipped"
		out["reason"] = "sync: confluence is not configured"
		return out
	}
	// HasAtlassianCredential, not the site/email/token triple: a paired
	// workspace keeps its credential in remote-origin.json (GDK-1276).
	if !cfg.HasAtlassianCredential() {
		out["path"] = "skipped"
		out["reason"] = "origin: site, email and token are required"
		return out
	}
	out["path"] = "on"
	// GDK-1484: the configured scope, beside the pages count the caller
	// already prints. A stale explicit list mirrors nothing and says nothing;
	// naming it here is what turns `pages 0` into a readable sentence. Empty
	// means every space the origin has, which has no stale form.
	if len(cfg.Confluence.Spaces) > 0 {
		out["spaces"] = cfg.Confluence.Spaces
	}
	return out
}

// formatWikiStatusLine is the text-mode wiki row. Empty only if wiki is missing.
func formatWikiStatusLine(wiki map[string]any) string {
	if wiki == nil {
		return ""
	}
	path, _ := wiki["path"].(string)
	if path == "" {
		return ""
	}
	line := path
	if r, ok := wiki["reason"].(string); ok && r != "" {
		line += " (" + r + ")"
	}
	if sp, ok := wiki["spaces"].([]string); ok && len(sp) > 0 {
		line += " · configured spaces: " + strings.Join(sp, ", ")
	}
	if le, ok := wiki["last_error"].(string); ok && le != "" {
		line += "; last_error " + le
	}
	return line
}

// formatAPIUsageLine returns "" when nothing has been counted in the last week,
// so a fresh or credential-less profile does not carry a line that only ever
// says zero. The value is aligned with the other status rows by the caller.
func formatAPIUsageLine(u store.APIUsageSummary) string {
	if u.Today.Requests == 0 && u.Last7Days.Requests == 0 {
		return ""
	}
	line := fmt.Sprintf("%d requests", u.Today.Requests)
	if u.Last7Days.Requests != u.Today.Requests {
		line += fmt.Sprintf(" (%d in 7 days)", u.Last7Days.Requests)
	}
	if u.Today.Throttled > 0 {
		line += fmt.Sprintf(", %d throttled", u.Today.Throttled)
		at := u.Today.LastThrottledAt
		if at == nil {
			at = u.Last7Days.LastThrottledAt
		}
		if at != nil && *at != "" {
			// The owner's table (GDK-1130) — this was another private
			// ISOMilli+RFC3339 ladder.
			if t, ok := config.ParseTimestamp(*at); ok {
				line += fmt.Sprintf(" (last %s)", t.UTC().Format("15:04Z"))
			}
		}
	}
	return line
}

// pairingSkewSentence is the one-line skew report `gadak status` and
// `doctor` print for a paired workspace (GDK-1273): which side is older and
// what that costs — home older means new verbs can 501, client older means
// this machine lacks the home's new verbs. Empty when there is nothing to
// say: no pair-time record, or both sides on the same release line.
func pairingSkewSentence(serverVersion, clientVersion string) string {
	if serverVersion == "" {
		return ""
	}
	switch skew := pairing.VersionSkew(serverVersion, clientVersion); skew {
	case "same":
		return ""
	case "home-older":
		return fmt.Sprintf("home serve gadak %s, this client %s — the home serve is older; verbs it predates answer 501 until it is upgraded", serverVersion, clientVersion)
	case "home-newer":
		return fmt.Sprintf("home serve gadak %s, this client %s — the home serve is newer; this client may lack its new verbs", serverVersion, clientVersion)
	default:
		return fmt.Sprintf("home serve gadak %s, this client %s (versions not comparable)", serverVersion, clientVersion)
	}
}
