package sync

import "time"

// watchRetryCap is the longest a failing source waits between tries. A
// source that fails keeps failing for a reason a minute does not fix — an
// origin that is switched off, a configured space the origin does not have —
// and a line every five minutes says so as well as two a minute did. It is
// also the longest a loop takes to notice an origin that came back: nothing
// but the tick wakes it, so the cap is kept short rather than thrifty.
const watchRetryCap = 5 * time.Minute

// watchRetry spaces out a Watch source that keeps failing. A source that
// failed used to be tried again on every tick for as long as the process
// lived: one day's log on a machine with two switched-off origins held 1,732
// "sync failed … dial tcp" lines from each of them.
//
// The wait is counted in ticks, not on a clock, so it follows whatever
// interval the loop is on and a test can step it. The first failure waits
// nothing — a blip heals on the next tick — and each one after doubles the
// ticks skipped (1, 3, 7, …) up to watchRetryCap. Any success clears it.
// A one-shot `gadak sync` never goes through here.
type watchRetry struct {
	streak map[string]int
	skip   map[string]int
	// owed holds the sources whose hourly reconcile came due and has not been
	// tried yet.
	owed map[string]bool
}

func newWatchRetry() *watchRetry {
	return &watchRetry{streak: map[string]int{}, skip: map[string]int{}, owed: map[string]bool{}}
}

// due reports whether the source runs on this tick, spending one skipped
// tick when it does not.
func (r *watchRetry) due(id string) bool {
	if r.skip[id] > 0 {
		r.skip[id]--
		return false
	}
	return true
}

// owe remembers a reconcile that came due, whether or not the source runs on
// this tick.
func (r *watchRetry) owe(id string, reconcile bool) {
	if reconcile {
		r.owed[id] = true
	}
}

// reconcile reports whether this run carries the owed reconcile, and spends
// it. A failing source gets back on its feet with ordinary passes first: the
// reconcile would be lost on an origin that is down, and one that fails by
// itself would keep every later pass failing with it. For the same reason it
// is spent by the try, not by its success.
func (r *watchRetry) reconcile(id string) bool {
	if r.streak[id] > 0 || !r.owed[id] {
		return false
	}
	delete(r.owed, id)
	return true
}

// wake ends every wait. The loop calls it when its interval or its credential
// changes: the waits are counted in ticks, and nineteen of 15 seconds are not
// nineteen of an hour.
func (r *watchRetry) wake() { clear(r.skip) }

// ran records a run's outcome and answers how long the source now waits
// beyond the next tick — zero after a success and after a first failure.
func (r *watchRetry) ran(id string, err error, every time.Duration) time.Duration {
	if err == nil {
		delete(r.streak, id)
		delete(r.skip, id)
		return 0
	}
	r.streak[id]++
	skip := 0
	if n := r.streak[id] - 1; n > 0 {
		if n > 16 {
			n = 16
		}
		skip = 1<<n - 1
	}
	if every > 0 {
		if most := int(watchRetryCap/every) - 1; skip > most {
			skip = most
		}
	}
	if skip < 0 {
		skip = 0
	}
	r.skip[id] = skip
	if skip == 0 {
		return 0
	}
	return time.Duration(skip+1) * every
}
