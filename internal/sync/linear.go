package sync

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/linear"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/store"
)

// LinearSourceID is the slug the Linear connector owns in sources / sync_state.
// Mirrored item ids are "linear:<uuid>" — no built-in namespace variant:
// issuetap has no Linear surface, and Linear ids are uuids that cannot collide
// with anything numeric (the GDK-241 rationale does not apply).
const LinearSourceID = "linear"

// linearRankList is the Priorities list store.Derive's name lookup consumes
// so the resulting rank equals Linear's integer id (1=Urgent … 4=Low, 0=unset).
// The issue's display label is placed at index id-1; other slots are bytes
// that cannot match a real label. Rank keys on the id, never the label
// (Linear's 3 is "Normal" or "Medium" depending on the workspace).
func linearRankList(id int, label string) []string {
	if id < 1 {
		return nil
	}
	out := make([]string, id)
	for i := 0; i < id-1; i++ {
		out[i] = "\x00" + strconv.Itoa(i+1)
	}
	out[id-1] = label
	return out
}

// linearCategory is the sync-side name for linear.StatusCategory, the
// single owner of WorkflowState.type → status_category (GDK-665).
func linearCategory(stateType string) (cat string, ok bool) {
	return linear.StatusCategory(stateType)
}

// linearBaseURL is the display base, not the API endpoint: sources.base_url is
// what link-building surfaces would join keys onto. Both writers of the source
// row pass it, because the upsert replaces the column.
const linearBaseURL = "https://linear.app"

// RunLinear does one Linear mirror pass: full or incremental. Read-only by
// constitution — the client has no mutations. stateHistory / history are
// still not mirrored (status_changed_at / reopen_count stay NULL).
func RunLinear(ctx context.Context, cfg *config.Config, db *store.DB, opts Options) (Result, error) {
	if err := refuseIfFrozen(cfg); err != nil {
		return Result{}, err
	}
	var c *linear.Client
	return runSource(ctx, cfg, db, opts,
		sourceIdent{ID: LinearSourceID, Kind: KindLinear},
		true, // SupportsReconcile: full and opts.Reconcile, same as Jira
		"linear ",
		func() (string, usageTaker, error) {
			if cfg.Linear == nil {
				return "", nil, errors.New("sync: linear is not configured")
			}
			c = opts.LinearClient
			if c == nil {
				var err error
				c, err = origin.Linear(cfg)
				if err != nil {
					return "", nil, err
				}
			}
			return linearBaseURL, c, nil
		},
		func(state store.SyncState, res *Result) error {
			return runLinearPass(ctx, c, cfg, db, opts, state, res)
		},
	)
}

// runLinearPass is the Linear-specific body inside the shared runSource
// skeleton. One Issues call per configured team id (or one unscoped call),
// committed page by page; the watermark moves only over committed pages.
func runLinearPass(ctx context.Context, c *linear.Client, cfg *config.Config, db *store.DB, opts Options, state store.SyncState, res *Result) error {
	// Scope change (GDK-1400): one watermark per source_id, not per team.
	// Adding a team leaves everything that team already had behind a cursor
	// that has passed it. Same owner and same reasoning as the Jira pass —
	// the store-side signature catches every path that widens the scope, not
	// just the command that is supposed to.
	scope := scopeSignature(cfg.Linear.TeamIDs)
	if !res.Full && state.ScopeHash != "" && state.ScopeHash != scope {
		res.Full = true
		opts.logf("linear: scope changed %s → %s: one full pass — an incremental one cannot see what the new scope already had (GDK-1400)",
			state.ScopeHash, scope)
	}

	// One clock per pass: the cycle→sprint state rule reads now (GDK-1667),
	// and reading it in more than one place could straddle a date boundary
	// mid-pass and split one listing into two states.
	now := time.Now().UTC()

	var maxUTC string // Linear stamps are ISO-8601 UTC ms: lexicographic max is chronological
	// The first-sync heartbeat (GDK-1677), same contract as the other passes.
	heartbeat := &progressHeartbeat{db: db, sourceID: LinearSourceID}
	unknownTypes := map[string]int{}
	var commentsTruncated, labelsTruncated, attachmentsTruncated, relationsTruncated int
	seen := map[string]string{} // identifier → updatedAt as read

	page := func(issues []linear.Issue) error {
		// The listing of what changed meanwhile starts on a row already read.
		issues = slices.DeleteFunc(slices.Clone(issues), func(iss linear.Issue) bool {
			at, read := seen[iss.Identifier]
			return read && at == iss.UpdatedAt
		})
		if len(issues) == 0 {
			return nil
		}
		for i := range issues {
			if err := c.CompleteComments(ctx, &issues[i]); err != nil {
				return err
			}
			if err := c.CompleteLabels(ctx, &issues[i]); err != nil {
				return err
			}
			if err := c.CompleteAttachments(ctx, &issues[i]); err != nil {
				return err
			}
			seen[issues[i].Identifier] = issues[i].UpdatedAt
		}
		cats := map[string]string{}
		type recGroup struct {
			id    int
			label string
			recs  []store.IssueRecord
		}
		groups := map[string]*recGroup{}
		var order []string
		for _, iss := range issues {
			cat, known := linearCategory(iss.State.Type)
			if !known {
				unknownTypes[iss.State.Type]++
			}
			if iss.State.ID != "" {
				cats[iss.State.ID] = cat
			}
			if iss.Comments.PageInfo.HasNextPage {
				commentsTruncated++
			}
			if iss.Labels.PageInfo.HasNextPage {
				labelsTruncated++
			}
			if iss.Attachments.PageInfo.HasNextPage {
				attachmentsTruncated++
			}
			if iss.Relations.PageInfo.HasNextPage || iss.InverseRelations.PageInfo.HasNextPage {
				relationsTruncated++
			}
			gk := strconv.Itoa(iss.Priority) + "\x00" + iss.PriorityLabel
			g, ok := groups[gk]
			if !ok {
				g = &recGroup{id: iss.Priority, label: iss.PriorityLabel}
				groups[gk] = g
				order = append(order, gk)
			}
			g.recs = append(g.recs, buildLinearRecord(iss, cat, now))
		}
		for _, gk := range order {
			g := groups[gk]
			// Force on a full pass (GDK-1457): the flow hints
			// (startedAt / completedAt) ride the payload and the mirror keeps
			// no raw copy, so a row whose updatedAt has not moved since the
			// flow columns were added can be filled from the payload in hand
			// and from nowhere else. Measured: an Options{Full:true} pass over
			// hint-less rows reported fetched=1 changed=0 started_at="".
			changed, err := db.UpsertIssues(ctx, store.Batch{
				Categories: cats,
				Priorities: linearRankList(g.id, g.label),
				LinkTypes:  linearLinkTypeCatalog,
				NoHistory:  true,
				Records:    g.recs,
				Force:      res.Full,
			})
			if err != nil {
				return err
			}
			res.Changed += changed
		}
		res.Fetched += len(issues)
		// Watermark only after the commit above, same rule as the Jira pass.
		for _, iss := range issues {
			if iss.UpdatedAt > maxUTC {
				maxUTC = iss.UpdatedAt
			}
		}
		opts.logf("  linear: %s issues", formatCount(res.Fetched))
		if res.Full {
			// The first-sync heartbeat (GDK-1677). Linear exposes no count to
			// hang a denominator on, so total stays NULL.
			heartbeat.touch(ctx, opts, res.Fetched, -1)
		}
		if opts.Progress != nil {
			opts.Progress(res.Fetched, res.Changed)
		}
		return nil
	}

	resume := loadFillResume(ctx, db, LinearSourceID, state.Watermark == "", opts)
	floor, err := listLinearScope(ctx, c, cfg, state, resume, res.Full, page)
	if err != nil {
		return record(ctx, cfg, db, LinearSourceID, err)
	}
	if floor != "" {
		maxUTC = floor
	}

	// Truncation and unknown enum values are degradations, not failures —
	// but they must be loud, never silent.
	if commentsTruncated > 0 {
		opts.logf("linear: %d issues still have more comments than were fetched", commentsTruncated)
	}
	if labelsTruncated > 0 {
		opts.logf("linear: %d issues have more than %d labels — extra labels are not mirrored", labelsTruncated, linear.LabelsPageSize)
	}
	if attachmentsTruncated > 0 {
		opts.logf("linear: %d issues have more than %d attachments — extra attachments are not mirrored", attachmentsTruncated, linear.AttachmentsPageSize)
	}
	if relationsTruncated > 0 {
		opts.logf("linear: %d issues have more than %d relations in one direction — extra links are not mirrored", relationsTruncated, linear.RelationsPageSize)
	}
	for _, typ := range sortedKeys(unknownTypes) {
		opts.logf("linear: unknown workflow state type %q on %d issues — mirrored as status_category new", typ, unknownTypes[typ])
	}

	res.Watermark = maxUTC
	if err := db.RecordSync(ctx, LinearSourceID, store.SyncResult{Watermark: maxUTC, FullSync: res.Full, Scope: scope}); err != nil {
		return err
	}
	resume.clear(ctx)
	if opts.Reconcile || res.Full {
		var stats store.ReconcileStats
		upstream := seen
		if !res.Full || resume.resumed {
			// Direction two of the divergence probe (GDK-1400). A full pass
			// mirrored everything it listed, so only the incremental path can
			// be missing rows the origin holds. A full pass that went on from
			// a mark listed only the rest: judged by that, everything the
			// first part stored would look deleted.
			have, err := db.KeyStamps(ctx, LinearSourceID)
			if err != nil {
				return err
			}
			if upstream, err = listLinearIdentifiers(ctx, c, cfg, have, &stats, page); err != nil {
				return record(ctx, cfg, db, LinearSourceID, err)
			}
		}
		stats.UpstreamKeys = len(upstream)
		deleted, err := reconcileLinear(ctx, c, db, cfg, upstream, opts)
		res.Deleted = deleted
		stats.GoneDeleted = deleted
		if err != nil {
			return record(ctx, cfg, db, LinearSourceID, err)
		}
		opts.logf("linear reconcile: %s upstream keys · %s fetched missing · %s fetched changed · %s deleted gone",
			formatCount(stats.UpstreamKeys), formatCount(stats.MissingFetched), formatCount(stats.ChangedFetched), formatCount(stats.GoneDeleted))
		// Bookkeeping must never fail the sync that produced it.
		if rerr := db.RecordReconcile(ctx, LinearSourceID, stats); rerr != nil {
			opts.logf("linear reconcile: tally not stored: %v", rerr)
		}
	}

	// Boards and cycles on every tick, quiet ones included — the Linear
	// counterpart of the importAgile rule (GDK-1661): completing a cycle
	// moves no issue updatedAt, so the cycle listing is the only observation
	// path a cycle state change has.
	importLinearCycles(ctx, c, cfg, db, opts, now)
	return nil
}

// listLinearScope runs the pass's issue listings and returns the watermark a
// full pass may record (fillWalk.run).
func listLinearScope(ctx context.Context, c *linear.Client, cfg *config.Config, state store.SyncState, resume *fillResume, full bool, page func([]linear.Issue) error) (string, error) {
	teams := scopesOrAll(cfg.Linear.TeamIDs)
	// gte and lte re-read the boundary issue; the upsert is a no-op. No
	// overlap window needed: Linear timestamps carry milliseconds, unlike
	// JQL's minute floor.
	changes := func(teamID, since string) error {
		return c.Issues(ctx, linear.IssueOpts{TeamID: teamID, UpdatedAfter: since}, page)
	}
	if !full {
		// One listing over every team, not one each: they share the watermark,
		// and a change in a team already asked would end up behind a newer one
		// in the next.
		return "", c.Issues(ctx, linear.IssueOpts{TeamIDs: cfg.Linear.TeamIDs, UpdatedAfter: state.Watermark}, page)
	}
	return fillWalk{resume: resume, complete: true, changes: changes, history: func(teamID, upTo string, committed func([]string)) error {
		return c.Issues(ctx, linear.IssueOpts{TeamID: teamID, UpdatedBefore: upTo}, func(issues []linear.Issue) error {
			if err := page(issues); err != nil {
				return err
			}
			stamps := make([]string, len(issues))
			for i := range issues {
				stamps[i] = issues[i].UpdatedAt
			}
			committed(stamps)
			return nil
		})
	}}.run(ctx, teams)
}

// importLinearCycles fills the boards and sprints tables from Linear's teams
// and their cycles (GDK-1667) — the counterpart of importAgile, and like it
// run on every tick: a cycle completing is invisible to the issue watermark,
// so the listing is the only observation path that change has. One board per
// in-scope team (typed "cycles"), one sprint per cycle; ids derived from the
// UUIDs (linear.SprintID), the UUID itself in external_id, state from the
// dates at the pass's clock. A listing failure leaves the previous rows —
// a Teams or cycle-list 500 must not undo the issue pass that preceded it, and
// one team's failure keeps that team's rows while the others are replaced.
func importLinearCycles(ctx context.Context, c *linear.Client, cfg *config.Config, db *store.DB, opts Options, now time.Time) {
	teams, err := c.Teams(ctx)
	if err != nil {
		opts.logf("cycles: skipped (%v)", err)
		return
	}
	inScope := map[string]bool{}
	for _, id := range cfg.Linear.TeamIDs {
		inScope[id] = true
	}
	boards := make([]store.BoardRow, 0, len(teams))
	sprints := make([]store.SprintRow, 0, 4*len(teams))
	unread := map[int64]bool{} // boards of the teams that failed to answer
	for _, t := range teams {
		if len(inScope) > 0 && !inScope[t.ID] {
			continue
		}
		boards = append(boards, store.BoardRow{
			ID: linear.SprintID(t.ID), Name: t.Name, Type: "cycles", ProjectKey: t.Key,
		})
		cycles, err := c.TeamCycles(ctx, t.ID)
		if err != nil {
			opts.logf("cycles: team %s skipped (%v)", t.Key, err)
			unread[linear.SprintID(t.ID)] = true
			continue
		}
		for _, cy := range cycles {
			sprints = append(sprints, store.SprintRow{
				ID: linear.SprintID(cy.ID), BoardID: linear.SprintID(t.ID),
				Name: cycleDisplayName(cy.Name, cy.Number), Goal: cy.Description,
				State:   linear.CycleState(cy.StartsAt, cy.EndsAt, cy.CompletedAt, now),
				StartAt: cy.StartsAt, EndAt: cy.EndsAt, CompleteAt: cy.CompletedAt,
				ExternalID: cy.ID,
			})
		}
	}
	// A cycle belongs to one team, so its board alone decides.
	var kept []store.SprintRow
	if len(unread) > 0 {
		held, err := db.SprintRows(ctx, LinearSourceID)
		if err != nil {
			opts.logf("cycles: the mirror's own rows could not be read (%v) — listing skipped", err)
			return
		}
		for _, s := range held {
			if unread[s.BoardID] {
				kept = append(kept, s)
			}
		}
	}
	if err := db.ReplaceAgile(ctx, LinearSourceID, boards, sprints, kept...); err != nil {
		opts.logf("cycles: store failed (%v)", err)
		return
	}
	if len(boards) > 0 {
		opts.logf("cycles: %d boards, %d sprints", len(boards), len(sprints)+len(kept))
	}
}

// cycleDisplayName is the cycle's name or Linear's own fallback for unnamed
// cycles ("Cycle <number>") — the same label the Linear UI shows, so the
// issue projection and the sprints row agree on what an unnamed cycle is
// called.
func cycleDisplayName(name string, number int) string {
	if name != "" {
		return name
	}
	return "Cycle " + strconv.Itoa(number)
}

// buildLinearRecord maps one Linear issue onto the store's source-neutral
// record. Honest absences (MAPPING.md): issue_type / components / fixVersions
// / resolution / resolution_id / epic / security_level_id / security_level
// stay empty — Linear has no such concepts and synthetic constants are
// forbidden; description and comments
// are markdown and land in body_text only, never in the ADF columns; no
// changelog is supplied, so status_changed_at / reopen_count / reopened_at
// derive to NULL/0, while started_at / resolved_at / cycle_hours fill from
// the issue's own stamps as Derive hints (NoHistory is what consults them).
// The cycle, when the issue sits in one, is the sprint projection
// (GDK-1667): sprint_id derived from the cycle UUID, sprint_state from the
// cycle's dates at the pass's single clock.
func buildLinearRecord(iss linear.Issue, cat string, now time.Time) store.IssueRecord {
	item := store.Item{
		ID:         LinearSourceID + ":" + iss.ID,
		SourceID:   LinearSourceID,
		Kind:       "issue",
		ExternalID: iss.ID,
		Key:        iss.Identifier,
		Title:      iss.Title,
		BodyText:   iss.Description,
		URL:        iss.URL,
		CreatedAt:  iss.CreatedAt,
		UpdatedAt:  iss.UpdatedAt,
	}
	if iss.Creator != nil {
		item.Author, item.AuthorID = iss.Creator.DisplayName, iss.Creator.ID
	}

	labels := make([]string, 0, len(iss.Labels.Nodes))
	for _, l := range iss.Labels.Nodes {
		if l.Name != "" {
			labels = append(labels, l.Name)
		}
	}
	sort.Strings(labels)

	issue := store.Issue{
		ProjectKey:     iss.Team.Key,
		Status:         iss.State.Name,
		StatusID:       iss.State.ID,
		StatusCategory: cat,
		// PriorityLabel is display-only; rank comes from the integer id via
		// linearRankList (id 0 → rank 0; id 1..4 → that rank).
		Priority:   iss.PriorityLabel,
		PriorityID: strconv.Itoa(iss.Priority),
		Labels:     labels,
		Duedate:    iss.DueDate,
	}
	if iss.Assignee != nil {
		issue.Assignee, issue.AssigneeID, issue.AssigneeEmail = iss.Assignee.DisplayName, iss.Assignee.ID, iss.Assignee.Email
	}
	if iss.Creator != nil {
		issue.Reporter, issue.ReporterID = iss.Creator.DisplayName, iss.Creator.ID
	}
	if iss.Parent != nil {
		issue.ParentKey = iss.Parent.Identifier
	}
	if iss.Cycle != nil {
		id := linear.SprintID(iss.Cycle.ID)
		issue.SprintID = &id
		issue.SprintName = cycleDisplayName(iss.Cycle.Name, iss.Cycle.Number)
		issue.SprintState = linear.CycleState(iss.Cycle.StartsAt, iss.Cycle.EndsAt, iss.Cycle.CompletedAt, now)
	}

	rec := store.IssueRecord{Item: item, Issue: issue}
	// Flow hints: Linear stamps the two instants on the issue itself, and the
	// NoHistory batch carries them into Derive (sync/linear batches never
	// include a changelog). canceledAt stands in for completedAt on canceled
	// / duplicate issues — both map to status_category done — and when both
	// are set the completion wins.
	rec.StartedAtHint = iss.StartedAt
	rec.ResolvedAtHint = firstNonEmpty(iss.CompletedAt, iss.CanceledAt)
	// Relations → links (GDK-1299). The relation this issue owns is its
	// outward link (blocks: I block the target; duplicate: I duplicate the
	// target); one owned by another issue and pointing here is inward — the
	// same split a Jira issuelinks payload makes, so the blocked issue
	// carries the inward Blocks row and `gadak ready` reads it unchanged.
	for _, rel := range iss.Relations.Nodes {
		if k := rel.RelatedIssue.Identifier; k != "" {
			rec.Links = append(rec.Links, store.Link{Type: linearLinkType(rel.Type), Direction: "outward", TargetKey: k})
		}
	}
	for _, rel := range iss.InverseRelations.Nodes {
		if k := rel.Issue.Identifier; k != "" {
			rec.Links = append(rec.Links, store.Link{Type: linearLinkType(rel.Type), Direction: "inward", TargetKey: k})
		}
	}
	// Both relation connections are paged, so a cut-short answer cannot prove
	// a relation gone. The store replaces this issue's own rows either way
	// (it always has), and skips reconciling the far ends from a list that
	// may be missing entries (GDK-1507).
	rec.LinksPartial = iss.Relations.PageInfo.HasNextPage || iss.InverseRelations.PageInfo.HasNextPage
	for _, cm := range iss.Comments.Nodes {
		sc := store.Comment{
			ID:         LinearSourceID + ":" + cm.ID,
			ExternalID: cm.ID,
			BodyText:   cm.Body, // markdown — BodyADF stays empty on purpose
			CreatedAt:  cm.CreatedAt,
			UpdatedAt:  cm.UpdatedAt,
		}
		if cm.User != nil {
			sc.Author, sc.AuthorID = cm.User.DisplayName, cm.User.ID
		}
		rec.Comments = append(rec.Comments, sc)
	}
	for _, at := range iss.Attachments.Nodes {
		size, mime := attachmentSizeMime(at.Metadata)
		rec.Attachments = append(rec.Attachments, store.Attachment{
			ID:         LinearSourceID + ":" + at.ID,
			ExternalID: at.ID,
			Filename:   at.Title,
			MimeType:   mime,
			Size:       size,
			CreatedAt:  at.CreatedAt,
			URL:        at.URL,
		})
	}
	return rec
}

// firstNonEmpty returns a, or b when a is empty — the completedAt-else-
// canceledAt pick for the resolved-at hint. Linear uses null for "not set",
// which decodes to the empty string, so empty is the only absence there is.
func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// linearLinkType names a Linear relation type the way the mirror's Jira
// rows are named, so one recipe reads both: `links.type = 'Blocks'` in
// docs/RECIPES.md, the detail's linked-issues panel, and migrate's inverse
// (linearRelationType lowercases and folds the same three). An enum value
// this table does not know is kept as Linear spells it rather than folded
// into Relates — a new relation kind should show up, not hide.
func linearLinkType(relationType string) string {
	switch relationType {
	case "blocks":
		return "Blocks"
	case "duplicate":
		return "Duplicate"
	case "related":
		return "Relates"
	case "similar":
		return "Similar"
	}
	return relationType
}

// linearLinkTypeCatalog is the whole link-type catalog Linear has: one
// blocking relation, fixed vocabulary, no site configuration to fetch. It is
// attached to every Linear batch so open_blockers resolves from the mirror's
// link_types table the same way a Jira mirror does — same contract, synthetic
// row instead of a GET.
var linearLinkTypeCatalog = []store.LinkType{{
	ID:      "blocks",
	Name:    "Blocks",
	Inward:  "is blocked by",
	Outward: "blocks",
}}

func attachmentSizeMime(meta map[string]any) (int64, string) {
	if meta == nil {
		return 0, ""
	}
	var size int64
	switch v := meta["size"].(type) {
	case float64:
		size = int64(v)
	case int64:
		size = v
	case int:
		size = int64(v)
	}
	mime, _ := meta["mimeType"].(string)
	if mime == "" {
		mime, _ = meta["mimetype"].(string)
	}
	if mime == "" {
		mime, _ = meta["contentType"].(string)
	}
	return size, mime
}

func sortedKeys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// SyncLinearIssue re-reads one Linear issue and commits the row, the Linear
// counterpart of SyncIssue. RefreshIssue is the write-through tail that
// routes here; CLI/REST must not branch on src at the call site.
// Force is on for the same reason as the Jira path — the caller just wrote,
// so an unchanged updatedAt must not skip the refresh.
func SyncLinearIssue(ctx context.Context, db *store.DB, c *linear.Client, key string) error {
	iss, err := completeLinearIssue(ctx, c, key)
	if err != nil {
		// Tombstone on Linear's not-found, same contract as the Jira path in
		// SyncIssue (one.go): a row whose origin says "gone" must not survive
		// in the cache forever (GDK-1889). The sentinel returned is the sync
		// package's own ErrNotFound so write.go's 404 mapping is unchanged.
		// Only linear.ErrNotFound reaches here — a transport or GraphQL error
		// is returned as-is below and leaves the row in place, because an
		// unreachable endpoint is not a deletion.
		//
		// The tombstone is keyed on exactly this key argument: every caller
		// (RefreshIssue) passes the identifier the mirror row carries, and
		// DeleteItems matches it against the same column Issue was queried
		// with. Client.Issue would also accept a UUID, but no caller sends
		// one here.
		if !errors.Is(err, linear.ErrNotFound) {
			return err
		}
		if _, delErr := db.DeleteItems(ctx, LinearSourceID, []string{key}); delErr != nil {
			return delErr
		}
		return fmt.Errorf("%s: %w", key, ErrNotFound)
	}
	// This can run before the first pass, as SyncIssue can; items.source_id
	// references sources.id.
	if err := db.UpsertSource(ctx, store.Source{ID: LinearSourceID, Kind: KindLinear, BaseURL: linearBaseURL}); err != nil {
		return err
	}
	cat, _ := linearCategory(iss.State.Type)
	batch := store.Batch{
		Categories: map[string]string{},
		Priorities: linearRankList(iss.Priority, iss.PriorityLabel),
		LinkTypes:  linearLinkTypeCatalog,
		NoHistory:  true,
		Records:    []store.IssueRecord{buildLinearRecord(iss, cat, time.Now().UTC())},
		Force:      true,
	}
	if iss.State.ID != "" {
		batch.Categories[iss.State.ID] = cat
	}
	_, err = db.UpsertIssues(ctx, batch)
	return err
}

// completeLinearIssue reads one issue with every follow-up page of its
// comments, labels and attachments. One error path for all four reads, because
// the issue can be deleted between any two of them and the answer is the same.
func completeLinearIssue(ctx context.Context, c *linear.Client, key string) (linear.Issue, error) {
	iss, err := c.Issue(ctx, key)
	if err != nil {
		return iss, err
	}
	if err := c.CompleteComments(ctx, &iss); err != nil {
		return iss, err
	}
	if err := c.CompleteLabels(ctx, &iss); err != nil {
		return iss, err
	}
	return iss, c.CompleteAttachments(ctx, &iss)
}

// listLinearIdentifiers is a complete listing (no watermark) for incremental
// reconcile. Full sync uses the identifiers collected during the pass.
//
// It is also direction two of the two-way divergence probe (GDK-1400). The
// listing already carries every issue in full, so an identifier the mirror has
// never seen is committed from the page in hand rather than costing a second
// fetch — Linear's answer to the Jira pass's keyed re-fetch. So is one the
// mirror holds at another updatedAt (GDK-2149). commit is the pass's own page
// pipeline, which is what makes a row that arrives this way identical to one
// an ordinary pass produced. have is the mirror's key → updatedAt and is
// updated as rows are committed, so an issue listed under two teams is
// committed once. stats takes the two counts.
//
// The listing runs newest first, so an issue edited before its page is read
// jumps ahead of it. Each team is therefore asked once more for what changed
// since its first page; without that a live issue would be deleted as gone.
func listLinearIdentifiers(ctx context.Context, c *linear.Client, cfg *config.Config, have map[string]string, stats *store.ReconcileStats, commit func([]linear.Issue) error) (map[string]string, error) {
	out := map[string]string{}
	teams := cfg.Linear.TeamIDs
	if len(teams) == 0 {
		teams = []string{""}
	}
	for _, teamID := range teams {
		newest := ""
		compare := func(issues []linear.Issue) error {
			var behind []linear.Issue
			for _, iss := range issues {
				newest = max(newest, iss.UpdatedAt)
				out[iss.Identifier] = iss.UpdatedAt
				at, held := have[iss.Identifier]
				switch {
				case !held:
					stats.MissingFetched++
				case jira.ISOTime(at) != jira.ISOTime(iss.UpdatedAt):
					stats.ChangedFetched++
				default:
					continue
				}
				have[iss.Identifier] = iss.UpdatedAt
				behind = append(behind, iss)
			}
			if len(behind) == 0 {
				return nil
			}
			return commit(behind)
		}
		if err := c.Issues(ctx, linear.IssueOpts{TeamID: teamID}, compare); err != nil {
			return nil, err
		}
		if err := c.Issues(ctx, linear.IssueOpts{TeamID: teamID, UpdatedAfter: newest}, compare); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// reconcileLinear deletes linear-source rows whose keys are not in upstream.
// Same policy as Jira: incremental does not reconcile unless opts.Reconcile;
// an empty upstream refuses to wipe the mirror. Linear's default listing
// omits archived issues, so archived is treated as deleted.
func reconcileLinear(ctx context.Context, c *linear.Client, db *store.DB, cfg *config.Config, upstream map[string]string, opts Options) (int, error) {
	keys, err := db.KeysBySource(ctx, LinearSourceID)
	if err != nil {
		return 0, err
	}
	scope, err := linearTeamScope(ctx, c, cfg)
	if err != nil {
		return 0, err
	}
	lites, err := db.IssueLites(ctx)
	if err != nil {
		return 0, err
	}
	proj := map[string]string{}
	for _, l := range lites {
		proj[l.IssueKey] = l.ProjectKey
	}
	gone := []string{}
	for _, k := range keys {
		if scope != nil && !scope[proj[k]] {
			continue
		}
		if _, listed := upstream[k]; !listed {
			gone = append(gone, k)
		}
	}
	if len(gone) == 0 {
		return 0, nil
	}
	if len(upstream) == 0 {
		return 0, errRefuseEmpty(len(gone))
	}
	opts.logf("linear reconcile: %d keys vanished upstream", len(gone))
	return db.DeleteItems(ctx, LinearSourceID, gone)
}

// linearTeamScope returns the team keys in cfg.Linear.TeamIDs. nil means
// unscoped (every linear row is a candidate).
func linearTeamScope(ctx context.Context, c *linear.Client, cfg *config.Config) (map[string]bool, error) {
	if cfg == nil || cfg.Linear == nil || len(cfg.Linear.TeamIDs) == 0 {
		return nil, nil
	}
	want := map[string]bool{}
	for _, id := range cfg.Linear.TeamIDs {
		want[id] = true
	}
	teams, err := c.Teams(ctx)
	if err != nil {
		return nil, err
	}
	scope := map[string]bool{}
	for _, t := range teams {
		if want[t.ID] {
			scope[t.Key] = true
		}
	}
	return scope, nil
}
