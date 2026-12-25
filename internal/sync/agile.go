package sync

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/store"
)

// importAgile fills the boards and sprints tables from the Agile API
// (GDK-1654). A site without Jira Software has no Agile API at all and says
// so once, quietly — that is not a failed sync. As with filters, a failure
// leaves the previous rows: a board-list 500 must not undo an issue pass.
// cfg's project list scopes the listing the way it scopes the issue pass
// (GDK-2069, measured on a public Jira 10.3 Server with projects=[CALCITE]:
// 265 boards visible, none of them the configured project's, 559 agile
// requests and 115 s per quiet tick): configured projects list boards per
// project and never read the site-wide list; nil — or no non-blank entry —
// is a workspace with no configured projects and keeps the site-wide listing
// with its per-board project backfill (GDK-1665).
func importAgile(ctx context.Context, c *jira.Client, cfg *config.Config, db *store.DB, opts Options) {
	boards, ok := listBoards(ctx, c, cfg, opts)
	if !ok {
		return
	}
	rows := make([]store.BoardRow, 0, len(boards))
	sprints := make([]store.SprintRow, 0, len(boards))
	seen := map[int64]bool{}
	read := map[int64]map[int64]bool{} // board → the sprints it listed this pass
	unread := map[int64]bool{}         // boards that failed to answer
	for _, b := range boards {
		rows = append(rows, store.BoardRow{ID: b.ID, Name: b.Name, Type: b.Type, ProjectKey: b.ProjectKey})
		if strings.EqualFold(b.Type, "kanban") {
			// A kanban board has no sprint backing: the ask is a guaranteed
			// 400, one per board per tick (GDK-2069 measured a public server
			// answering exactly that for every kanban board). The row is
			// still stored; only the sprint read is skipped. scrum and
			// simple stay asked — a Cloud team-managed board of type simple
			// can hold sprints.
			continue
		}
		if opts.agileMemo.sprintless(b.ID) {
			continue
		}
		got, err := c.Sprints(ctx, b.ID)
		if err != nil {
			if errors.Is(err, jira.ErrNoAgile) {
				// A board without a sprint backing 400s or 404s; kanban is
				// skipped before the ask, so this guards the rest.
				unread[b.ID] = !opts.agileMemo.believes(b.ID)
				continue
			}
			var apiErr *jira.APIError
			if errors.As(err, &apiErr) && apiErr.Status == http.StatusBadRequest {
				// The origin's answer about the board itself ("this board
				// does not support sprints"), not about this request: the
				// next tick's ask is the same 400.
				if unread[b.ID] = !opts.agileMemo.believes(b.ID); !unread[b.ID] {
					opts.logf("sprints: board %d holds no sprints (%v)", b.ID, err)
				}
				continue
			}
			if errors.Is(err, jira.ErrAgileUnimplemented) {
				// The board list answered, so this is the same old-server
				// shape one route deeper (GDK-1691); the remedy line stays
				// on the boards-level log so it is said once, not per board.
				opts.logf("sprints: board %d skipped — the origin's server predates sprints (Agile API answered 501)", b.ID)
				unread[b.ID] = true
				continue
			}
			opts.logf("sprints: board %d skipped (%v)", b.ID, err)
			unread[b.ID] = true
			continue
		}
		read[b.ID] = map[int64]bool{}
		for _, s := range got {
			read[b.ID][s.ID] = true
			if seen[s.ID] {
				continue
			}
			seen[s.ID] = true
			board := s.OriginBoardID
			if board == 0 {
				board = b.ID
			}
			sprints = append(sprints, store.SprintRow{
				ID: s.ID, BoardID: board, Name: s.Name, Goal: s.Goal,
				// Lowercase so the two sprint_state owners agree by
				// construction: pickSprint lowercases the issue-side
				// projection, and the ReplaceAgile derive copies this
				// column onto the issue rows (GDK-1661). Measured wire is
				// lowercase on both Jiras; this removes the assumption.
				State: strings.ToLower(strings.TrimSpace(s.State)),
				// The origin's own id verbatim (v46): on Jira the integer
				// already is the id, stored as its string.
				ExternalID:  strconv.FormatInt(s.ID, 10),
				StartAt:     jira.ISOTime(s.StartDate),
				EndAt:       jira.ISOTime(s.EndDate),
				CompleteAt:  jira.ISOTime(s.CompleteDate),
				ActivatedAt: jira.ISOTime(s.ActivatedDate),
			})
		}
	}
	kept, err := keptSprints(ctx, db, seen, read, unread, opts.agileMemo)
	if err != nil {
		opts.logf("sprints: the mirror's own rows could not be read (%v) — listing skipped", err)
		return
	}
	if err := db.ReplaceAgile(ctx, SourceID, rows, sprints, kept...); err != nil {
		opts.logf("boards: store failed (%v)", err)
		return
	}
	opts.agileMemo.settled(sprints, read)
	if len(rows) > 0 {
		opts.logf("agile: %d boards, %d sprints", len(rows), len(sprints)+len(kept))
	}
}

// RefreshAgile re-reads boards and sprints only. A sprint write changes no
// issue, so the pass that follows it would otherwise be a quiet tick that
// skips the agile listing and leaves the mirror stating the old state —
// gadak reporting what it wrote instead of what the origin now holds
// (GDK-1655, the GDK-1192 rule). The sprint_state derive inside
// ReplaceAgile is the same call, so `gadak sprint start|close` heals the
// issue rows here too — there is no second code path (GDK-1661).
//
// src routes the re-read the way refreshIssue routes an issue re-read
// (GDK-1667): a Linear workspace re-lists cycles, not the Jira Agile API.
// The verb is not forked; the refresh is.
func RefreshAgile(ctx context.Context, cfg *config.Config, db *store.DB, src string) error {
	if src == LinearSourceID {
		c, err := origin.Linear(cfg)
		if err != nil {
			return err
		}
		importLinearCycles(ctx, c, cfg, db, Options{}, time.Now().UTC())
		return nil
	}
	c, err := origin.Client(cfg)
	if err != nil {
		return err
	}
	importAgile(ctx, c, cfg, db, Options{})
	return nil
}

// listBoards answers the boards this workspace mirrors, both listing shapes
// behind one call. ok=false ends the pass with the previous rows intact
// (importAgile's header): a failed listing, an origin too old for the Agile
// API, or a site without Jira Software at all.
func listBoards(ctx context.Context, c *jira.Client, cfg *config.Config, opts Options) ([]jira.Board, bool) {
	projects := configuredProjects(cfg)
	if len(projects) == 0 {
		boards, err := c.Boards(ctx)
		if err != nil {
			switch {
			case errors.Is(err, jira.ErrNoAgile):
				// No Jira Software on the site: nothing to mirror, and the
				// previous rows stand.
			case errors.Is(err, jira.ErrAgileUnimplemented):
				logAgileUnimplemented(opts)
			default:
				opts.logf("boards: skipped (%v)", err)
			}
			return nil, false
		}
		backfillBoardProjects(ctx, c, boards, opts)
		return boards, true
	}
	// One listing per configured project (GDK-2069) — the same route the
	// backfill already read (GDK-1665), promoted from key-mapper to listing:
	// the boards of projects the workspace does not configure were the
	// site-wide list's only extra contribution, at one /board/{id}/project
	// read each.
	var (
		boards  []jira.Board
		byID    = map[int64]bool{}
		failed  bool
		noAgile int
	)
	for _, project := range projects {
		scoped, err := c.BoardsForProject(ctx, project)
		if err != nil {
			switch {
			case errors.Is(err, jira.ErrNoAgile):
				// The project has no boards on this site — not a failure.
				noAgile++
				continue
			case errors.Is(err, jira.ErrAgileUnimplemented):
				logAgileUnimplemented(opts)
				return nil, false
			default:
				// ReplaceAgile is wholesale, so a partial union must not
				// reach it: one failed listing keeps every project's rows
				// this pass.
				opts.logf("boards: project %s listing skipped (%v)", project, err)
				failed = true
				continue
			}
		}
		for _, b := range scoped {
			if byID[b.ID] {
				continue
			}
			byID[b.ID] = true
			if b.ProjectKey == "" {
				// Server's scoped listing carries no location (GDK-1665);
				// the project asked for is the answer, and the first listing
				// to return the board wins it.
				b.ProjectKey = project
			}
			boards = append(boards, b)
		}
	}
	if failed {
		return nil, false
	}
	if noAgile == len(projects) {
		// Every listing said "no Agile here": the same answer the site-wide
		// listing gives on a site without Jira Software, so the same rule —
		// the previous rows stand rather than being replaced by nothing.
		return nil, false
	}
	return boards, true
}

// keptSprints picks the mirror's rows this pass has no news of, because a
// board that lists them failed to answer. ReplaceAgile swaps the whole table,
// so leaving them out would delete them for one failed answer. A sprint names
// the board it was made on, not the ones that show it, and that board may be
// unlisted; for those the memo's record of what each board listed last decides.
func keptSprints(ctx context.Context, db *store.DB, seen map[int64]bool, read map[int64]map[int64]bool, unread map[int64]bool, m *agileMemo) ([]store.SprintRow, error) {
	failed := false
	for _, u := range unread {
		failed = failed || u
	}
	if !failed {
		return nil, nil
	}
	held, err := db.SprintRows(ctx, SourceID)
	if err != nil {
		return nil, err
	}
	shown := m.lastShown()
	var kept []store.SprintRow
	for _, s := range held {
		if seen[s.ID] || read[s.BoardID] != nil {
			continue // current, or its own board answered without it: gone
		}
		if unread[s.BoardID] || mayStillShow(s.ID, read, unread, shown) {
			kept = append(kept, s)
		}
	}
	return kept, nil
}

// mayStillShow decides a sprint made on a board this pass did not ask: gone
// when a board that used to list it answered without it, and otherwise there
// when a board that failed to answer listed it last. A failed board with no
// record speaks only for a sprint nobody has a record of: right after a start,
// not for as long as some board keeps failing.
func mayStillShow(sprint int64, read map[int64]map[int64]bool, unread map[int64]bool, shown map[int64]map[int64]bool) bool {
	recorded, failedLast := false, false
	for board, last := range shown {
		if !last[sprint] {
			continue
		}
		if read[board] != nil {
			return false
		}
		recorded = true
		failedLast = failedLast || unread[board]
	}
	if recorded {
		return failedLast
	}
	for board, failed := range unread {
		if failed && shown[board] == nil {
			return true
		}
	}
	return false
}

// configuredProjects is the workspace's project scope, trimmed and
// blank-dropped: one entry per project the issue pass reads. nil means the
// workspace mirrors the whole site.
func configuredProjects(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	var out []string
	for _, project := range cfg.Projects {
		if project = strings.TrimSpace(project); project != "" {
			out = append(out, project)
		}
	}
	return out
}

// logAgileUnimplemented says a 501 the way GDK-1691 measured it needing to
// be said: whose limitation it is (the serve's, not the mirror's), that the
// issue rows are unaffected, and the one action that closes it. Both listing
// shapes can hit it, so the sentence has one owner.
func logAgileUnimplemented(opts Options) {
	opts.logf("boards: skipped — the origin's server predates sprints (Agile API answered 501); issue rows are unaffected. Upgrade the paired gadak serve, then run `gadak sync --full`")
}

// backfillBoardProjects fills ProjectKey on the boards the listing left
// empty. Cloud's /board carries location.projectKey on every row; Jira
// Server carries none, so without this every boards.project_key on a Server
// workspace is the empty string and the board→project mapping is gone
// (GDK-1665, measured on Jira Software 11.3.11 DC).
//
// Only the unscoped listing reaches here: a workspace with configured
// projects lists per project and that listing names the project itself
// (GDK-2069), so the one-request-per-board read below is the price of a
// whole-site workspace alone.
func backfillBoardProjects(ctx context.Context, c *jira.Client, boards []jira.Board, opts Options) {
	for i := range boards {
		if boards[i].ProjectKey != "" {
			continue
		}
		key, err := c.BoardProject(ctx, boards[i].ID)
		if err != nil {
			if !errors.Is(err, jira.ErrNoAgile) {
				opts.logf("boards: board %d project skipped (%v)", boards[i].ID, err)
			}
			continue
		}
		boards[i].ProjectKey = key
	}
}

// SprintIssueKeys are the mirrored keys sitting in one sprint — what a state
// change has to re-read so their sprint_state column stops lying.
func SprintIssueKeys(ctx context.Context, db *store.DB, sprintID int64) ([]string, error) {
	return db.KeysInSprint(ctx, sprintID)
}

// agileMemo is what one Watch loop has learned about the origin's boards
// that the next tick need not ask again: the boards whose sprint listing the
// origin refuses. A team-managed board with sprints switched off answers 400
// to every ask — 749 identical refusals in one day's log of a real workspace.
// The memory lasts sprintlessFor, or until an issue names a sprint the mirror
// does not hold, and is dropped with the credential. For ever would be wrong
// twice over: the board can gain sprints, and one passing 400 would hide a
// board that has them. A one-shot `gadak sync` carries no memo and asks.
type agileMemo struct {
	mu        sync.Mutex
	noSprints map[int64]time.Time      // board → when its refusal was believed
	doubted   map[int64]bool           // refused once, not believed yet
	shown     map[int64]map[int64]bool // board → the sprints it listed last
	// lastRead is when this loop last read the board and sprint listing;
	// now is the clock, swapped in tests.
	lastRead time.Time
	now      func() time.Time
	// acted is every (sprint id → state) an issue reported that this loop
	// has already read the listing for. A sprint the listing never returns —
	// one owned by a board outside the configured projects — stays unknown
	// to the mirror however often it is read; without this, each tick that
	// fetched an issue in it would read the listing again.
	acted map[int64]string
}

// news reports whether heard holds a sprint claim this loop has not acted
// on, and records all of heard as acted: the caller reads the listing when
// the answer is true. No memo is a one-shot pass, which reads regardless.
func (m *agileMemo) news(heard map[int64]string) bool {
	if m == nil || len(heard) == 0 {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	fresh := false
	for id, state := range heard {
		if prev, ok := m.acted[id]; ok && prev == state {
			continue
		}
		if m.acted == nil {
			m.acted = map[int64]string{}
		}
		m.acted[id] = state
		fresh = true
	}
	if fresh {
		// The sprint may sit on a board remembered as having none.
		m.noSprints = nil
	}
	return fresh
}

// settled drops the acted claims the mirror now agrees with, so the same claim
// is news again after the sprint has been something else in between (closed
// and reopened). One the listing contradicts stays: asking again would only
// repeat the disagreement.
//
// It also ends the doubt about every board that answered, and records what
// each one listed.
func (m *agileMemo) settled(listed []store.SprintRow, read map[int64]map[int64]bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for board, sprints := range read {
		delete(m.doubted, board)
		delete(m.noSprints, board)
		if m.shown == nil {
			m.shown = map[int64]map[int64]bool{}
		}
		m.shown[board] = sprints
	}
	for _, s := range listed {
		if state, ok := m.acted[s.ID]; ok && state == normSprintState(s.State) {
			delete(m.acted, s.ID)
		}
	}
}

func (m *agileMemo) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

// due reports whether this pass reads boards and sprints, and marks the read.
// No memo is a one-shot pass: always. Inside a loop it is the first pass, any
// pass with a cause (full, reconcile, a fetched issue that points at a
// sprint), and otherwise one whose last read is at least every old. An every
// at or under tick, the loop's own interval, is every pass: a tick reaches
// this line a little sooner or later than the last one did, so comparing the
// clock would skip about half of them.
func (m *agileMemo) due(cause bool, every, tick time.Duration) bool {
	if m == nil {
		return true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock()
	if !cause && every > tick && !m.lastRead.IsZero() && now.Sub(m.lastRead) < every {
		return false
	}
	m.lastRead = now
	return true
}

// sprintCue is one pass's answer to "did anything fetched point at a sprint
// the mirror holds differently?" — the cause that makes a watch loop read
// boards and sprints now instead of at its interval.
type sprintCue struct {
	known map[int64]string // the mirror's sprint id → state, read lazily
	heard map[int64]string // what the fetched issues said that the mirror does not
}

// note looks at one fetched issue. The mirror's sprints are read on the
// first one: a quiet tick fetches none and never pays for the query. A read
// that fails leaves the map empty, so every sprint looks unknown and the
// listing is read — the safe direction.
func (s *sprintCue) note(ctx context.Context, db *store.DB, r store.IssueRecord) {
	if r.Issue.SprintID == nil {
		return
	}
	if s.known == nil {
		s.known, _ = db.SprintStates(ctx, SourceID)
		if s.known == nil {
			s.known = map[int64]string{}
		}
	}
	if pointsAtSprint(r, s.known) {
		if s.heard == nil {
			s.heard = map[int64]string{}
		}
		s.heard[*r.Issue.SprintID] = normSprintState(r.Issue.SprintState)
	}
}

// cause folds the pass's own reasons — a full pass, a reconcile, a scope
// that just widened (the new project's boards are not in the mirror yet) —
// with what the fetched issues said and the loop has not already acted on.
func (s *sprintCue) cause(res Result, reconcile bool, m *agileMemo) bool {
	// First, not last: news also ends the memory of boards without sprints,
	// and a full or reconcile pass may be the one that fetched it.
	news := m.news(s.heard)
	return news || res.Full || reconcile || len(res.Backfilled) > 0
}

func normSprintState(state string) string { return strings.ToLower(strings.TrimSpace(state)) }

// pointsAtSprint reports whether a fetched issue is a reason to re-read the
// sprint listing: it sits in a sprint the mirror does not hold, or holds in
// another state. An issue in a sprint the mirror already agrees with says
// nothing new — editing one must not cost a board listing.
func pointsAtSprint(r store.IssueRecord, known map[int64]string) bool {
	if r.Issue.SprintID == nil {
		return false
	}
	state, ok := known[*r.Issue.SprintID]
	return !ok || normSprintState(state) != normSprintState(r.Issue.SprintState)
}

// sprintlessFor is how long a board's refusal to list sprints is believed
// before it is asked again.
const sprintlessFor = time.Hour

func (m *agileMemo) sprintless(board int64) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	at, ok := m.noSprints[board]
	return ok && m.clock().Sub(at) < sprintlessFor
}

// believes records a board's refusal to list its sprints and reports whether
// it is taken at its word. A loop doubts the first one, which can be a passing
// error, and believes the next. A one-shot pass has nowhere to keep a doubt
// and asks afresh every time, so it takes the answer as given.
func (m *agileMemo) believes(board int64) bool {
	if m == nil {
		return true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, before := m.noSprints[board]; !before && !m.doubted[board] {
		if m.doubted == nil {
			m.doubted = map[int64]bool{}
		}
		m.doubted[board] = true
		return false
	}
	if m.noSprints == nil {
		m.noSprints = map[int64]time.Time{}
	}
	m.noSprints[board] = m.clock()
	return true
}

func (m *agileMemo) lastShown() map[int64]map[int64]bool {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.shown)
}

func (m *agileMemo) reset() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.noSprints = nil
	m.doubted = nil
	m.shown = nil
	m.acted = nil
	m.lastRead = time.Time{}
	m.mu.Unlock()
}
