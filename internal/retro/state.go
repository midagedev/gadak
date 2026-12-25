package retro

import (
	"context"
	"database/sql"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/midagedev/gadak/internal/store"
)

// issueStates answers what state an issue was in at the end of a bucket. With
// a changelog that is a replay. An origin without one (Linear) is read from
// the start and finish dates it keeps on the issue, which say less: an issue
// moved back to a status before in progress has left no trace of when.
type issueStates struct {
	meta         map[string]issueMeta
	itemByID     map[string]item
	statusByItem map[string][]statusRow
	cat          map[string]string // source id + "\x00" + status id -> category
	history      bool
}

func (s issueStates) category(it item, statusID string) string {
	return s.cat[it.sourceID+"\x00"+statusID]
}

// statusSince is when the issue entered the status it has now. An issue the
// mirror holds no status change for was created in that status, which is what
// started_at says of one in progress; on an origin without a changelog
// started_at is its start date.
func (m issueMeta) statusSince() (time.Time, bool) {
	for _, stamp := range []string{m.changedAt, m.started, m.updated} {
		if t, ok := parseTime(stamp); ok {
			return t, true
		}
	}
	return time.Time{}, false
}

// inProgressAt says whether the issue was in progress when the bucket ended,
// and since when. The zero time is an age nobody can tell.
func (s issueStates) inProgressAt(id string, m issueMeta, b *Bucket) (time.Time, bool) {
	if b.Partial {
		since, _ := m.statusSince()
		return since, m.category == store.CategoryInProgress
	}
	if !s.history {
		started, ok := parseTime(m.started)
		if !ok || started.After(b.To) {
			return time.Time{}, false
		}
		resolved, finished := parseTime(m.resolvedAt)
		return started, m.category == store.CategoryInProgress ||
			m.category == store.CategoryDone && finished && resolved.After(b.To)
	}
	it, rows := s.itemByID[id], s.statusByItem[id]
	if at, ok := lastStatusAt(rows, b.To); ok {
		return at, lastStatusCategory(rows, s.cat, it.sourceID, b.To) == store.CategoryInProgress
	}
	// No change by then: it was still in the status it was created in.
	created, ok := parseTime(m.created)
	if !ok || created.After(b.To) {
		return time.Time{}, false
	}
	initial := m.category
	if len(rows) > 0 {
		initial = s.category(it, rows[0].fromID)
	}
	return created, initial == store.CategoryInProgress
}

// fillInProgress sets the bucket's in progress and wip age rows.
func (s issueStates) fillInProgress(b *Bucket) {
	count := 0
	var ages []float64
	for id, m := range s.meta {
		since, in := s.inProgressAt(id, m, b)
		if !in {
			continue
		}
		count++
		b.InProgressKeys = append(b.InProgressKeys, s.itemByID[id].key)
		if !since.IsZero() && !since.After(b.To) {
			ages = append(ages, b.To.Sub(since).Hours()/24)
		}
	}
	sort.Strings(b.InProgressKeys)
	b.InProg = &count
	if p, ok := P85(ages); ok {
		b.WipP85 = &p
	}
	if m, ok := Max(ages); ok {
		b.WipMax = &m
	}
}

// fillClosed sets the bucket's closed row: the issues that entered a done
// status in it, or without a changelog those done now by their finish date.
func (s issueStates) fillClosed(b *Bucket) {
	closed := func(id string) {
		b.ClosedKeys = append(b.ClosedKeys, s.itemByID[id].key)
		b.closedItems = append(b.closedItems, id)
	}
	if s.history {
		for id, rows := range s.statusByItem {
			it, ok := s.itemByID[id]
			if ok && slices.ContainsFunc(rows, func(r statusRow) bool {
				return inBucket(b, r.at) && s.category(it, r.toID) == store.CategoryDone &&
					s.category(it, r.fromID) != store.CategoryDone
			}) {
				closed(id)
			}
		}
	} else {
		for id, m := range s.meta {
			if t, ok := parseTime(m.resolvedAt); ok && m.category == store.CategoryDone && inBucket(b, t) {
				closed(id)
			}
		}
	}
	sort.Strings(b.ClosedKeys)
	n := len(b.closedItems)
	b.Closed = &n
}

// sprintNames maps source id + "\x00" + sprint id to the sprint's name.
type sprintNames map[string]string

func loadSprintNames(ctx context.Context, db *sql.DB) (sprintNames, error) {
	rows, err := db.QueryContext(ctx, `SELECT source_id, CAST(id AS TEXT), COALESCE(name,'') FROM sprints`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := sprintNames{}
	for rows.Next() {
		var source, id, name string
		if err := rows.Scan(&source, &id, &name); err != nil {
			return nil, err
		}
		out[source+"\x00"+id] = name
	}
	return out, rows.Err()
}

// of names one sprint of a changelog value. The value carries the name the
// sprint had then, but only a value holding a single sprint says whose it is:
// a list of names cannot be split, a name may contain the separator.
func (n sprintNames) of(it item, id int64, ids, value string) string {
	if value != "" && len(store.SprintIDs(ids)) == 1 {
		return value
	}
	bare := strconv.FormatInt(id, 10)
	if name := n[it.sourceID+"\x00"+bare]; name != "" {
		return name
	}
	return bare
}
