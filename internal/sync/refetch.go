package sync

import (
	"context"
	"errors"
	"net/http"
	"sort"

	"github.com/midagedev/gadak/internal/atlhttp"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/store"
)

// refetchMax bounds the stored list: past it an outage is site-wide, and a
// full pass is the better repair.
const refetchMax = 1000

// refetchTries is how often one issue is read again before the list lets it
// go: a day of hourly reconciles. A route that answers 5xx for good would
// otherwise cost up to refetchMax reads each hour (GDK-2245).
const refetchTries = 24

// refetchSet is the issues whose remote links or development links could not
// be read although the issue itself was stored (GDK-2148). The stored stamp
// is then the current one, so no later pass would look at the issue again:
// the next reconcile fetches these once more. Kept in sync_state, because the
// process that failed is often not the one that repairs.
type refetchSet struct {
	db    *store.DB
	keys  map[string]int // issue key → failed reads after the first
	dirty bool
	full  bool
	logf  func(string, ...any)
}

func loadRefetch(ctx context.Context, db *store.DB, opts Options) *refetchSet {
	r := &refetchSet{db: db, logf: opts.logf}
	keys, err := db.RefetchKeys(ctx, SourceID)
	if err != nil {
		opts.logf("sync: the list of issues to read again could not be read: %v", err)
	}
	if r.keys = keys; keys == nil {
		r.keys = map[string]int{}
	}
	return r
}

// note records how one issue's build went.
func (r *refetchSet) note(b builtIssue) {
	key := b.Item.Key
	tries, listed := r.keys[key]
	switch {
	case !b.refetch && !listed:
	case !b.refetch:
		delete(r.keys, key)
		r.dirty = true
	case listed && tries+1 >= refetchTries:
		delete(r.keys, key)
		r.dirty = true
		r.logf("links: %s could not be read whole %d times — its links stay as they are until the issue changes or `gadak sync --full` reads it", key, refetchTries)
	case listed:
		r.keys[key]++
		r.dirty = true
	case len(r.keys) < refetchMax:
		r.keys[key] = 0
		r.dirty = true
	case !r.full:
		r.full = true
		r.logf("links: more than %s issues could not be read whole — run `gadak sync --full` once the site answers again", formatCount(refetchMax))
	}
}

// promise is the tail of a skip line: what happens to those issues next.
func (r *refetchSet) promise() string {
	if len(r.keys) == 0 {
		return ""
	}
	return " — read again at the next reconcile"
}

// among returns the keys that upstream still holds and forgets the others.
func (r *refetchSet) among(upstream map[string]string) []string {
	var out []string
	for k := range r.keys {
		if _, ok := upstream[k]; ok {
			out = append(out, k)
			continue
		}
		delete(r.keys, k)
		r.dirty = true
	}
	sort.Strings(out)
	return out
}

// save writes the list if it changed. It outlives a cancelled pass: the rows
// it speaks of are stored already.
func (r *refetchSet) save(ctx context.Context) {
	if !r.dirty {
		return
	}
	if err := r.db.SetRefetchKeys(context.WithoutCancel(ctx), SourceID, r.keys); err != nil {
		r.logf("sync: the list of issues to read again could not be stored: %v", err)
		return
	}
	r.dirty = false
}

// passing reports whether a read failed for a reason that may be gone the
// next time: no answer, 429 or a 5xx. Any other status is the origin's answer
// about this issue, and 501 its answer about the route.
func passing(err error) bool {
	status := 0
	var api *jira.APIError
	var st *atlhttp.StatusError
	switch {
	case errors.As(err, &api):
		status = api.Status
	case errors.As(err, &st):
		status = st.Status
	}
	switch {
	case status == http.StatusTooManyRequests, status == 0:
		return true
	case status == http.StatusNotImplemented:
		return false
	}
	return status >= 500
}
