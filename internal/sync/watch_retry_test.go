package sync

import (
	"errors"
	"testing"
	"time"
)

// A source that fails on every try, stepped through an hour of 30-second
// ticks: how many times it actually runs. Every tick used to run it.
func TestWatchRetrySpacesOutASourceThatKeepsFailing(t *testing.T) {
	r := newWatchRetry()
	every := 30 * time.Second
	boom := errors.New("dial tcp: connection refused")
	runs := 0
	var waits []time.Duration
	for tick := 0; tick < 120; tick++ {
		if !r.due("jira") {
			continue
		}
		runs++
		waits = append(waits, r.ran("jira", boom, every))
	}
	// 0s, then 1m, 2m, 4m, 5m, 5m …: fifteen tries in the hour where the
	// old loop made 120.
	if runs > 16 {
		t.Fatalf("a source failing for an hour ran %d times, want at most 16 (it ran on all 120 ticks before)", runs)
	}
	if waits[0] != 0 {
		t.Fatalf("first failure waits %s, want none — a blip must heal on the next tick", waits[0])
	}
	if waits[1] != time.Minute {
		t.Fatalf("second failure waits %s, want 1m", waits[1])
	}
	for i, w := range waits {
		if w > watchRetryCap {
			t.Fatalf("try %d waits %s, over the %s cap", i, w, watchRetryCap)
		}
	}
	if last := waits[len(waits)-1]; last != watchRetryCap {
		t.Fatalf("the wait settles at %s, want the cap %s", last, watchRetryCap)
	}
}

func TestWatchRetryASuccessClearsTheWait(t *testing.T) {
	r := newWatchRetry()
	every := 30 * time.Second
	boom := errors.New("boom")
	r.ran("confluence", boom, every)
	r.ran("confluence", boom, every)
	r.ran("confluence", boom, every)
	if r.due("confluence") {
		t.Fatal("after three failures the source is due at once")
	}
	// The origin came back on the try that did run.
	for !r.due("confluence") {
	}
	if w := r.ran("confluence", nil, every); w != 0 {
		t.Fatalf("a success waits %s, want none", w)
	}
	if !r.due("confluence") {
		t.Fatal("a source that just succeeded is not due on the next tick")
	}
	if w := r.ran("confluence", boom, every); w != 0 {
		t.Fatalf("the first failure after a success waits %s — the streak was not cleared", w)
	}
}

// One source failing must not hold another back: Jira down, wiki up.
func TestWatchRetryIsPerSource(t *testing.T) {
	r := newWatchRetry()
	every := time.Minute
	for i := 0; i < 5; i++ {
		r.ran("jira", errors.New("down"), every)
	}
	if !r.due("confluence") {
		t.Fatal("a failing jira source made confluence wait")
	}
}

// The waits are ticks of the interval the loop had when it counted them.
func TestWatchRetryWakeEndsTheWaitWhenTheIntervalChanges(t *testing.T) {
	r := newWatchRetry()
	for i := 0; i < 6; i++ {
		r.ran("jira", errors.New("down"), 15*time.Second)
	}
	if r.due("jira") {
		t.Fatal("a source that failed six times in a row is due at once")
	}
	r.wake()
	if !r.due("jira") {
		t.Fatal("after the interval changed the source still waits out ticks of the old one")
	}
}

// A reconcile that comes due while a source fails is run once it works again,
// and only once: tied to the source's success it would keep a source down
// whose ordinary passes are fine and whose reconcile alone is refused.
func TestWatchRetryRunsAnOwedReconcileOnceAfterRecovery(t *testing.T) {
	r := newWatchRetry()
	down := errors.New("down")
	r.owe("jira", false)
	if r.reconcile("jira") {
		t.Fatal("an ordinary tick owes a reconcile")
	}
	r.ran("jira", down, time.Minute)
	r.owe("jira", true)
	r.owe("jira", false)
	if r.reconcile("jira") {
		t.Fatal("a failing source was handed the reconcile: an origin that is down loses it")
	}
	r.wake() // a new credential or interval does not forget it
	r.ran("jira", nil, time.Minute)
	if !r.reconcile("jira") {
		t.Fatal("the reconcile that came due while the source failed was forgotten")
	}
	r.ran("jira", down, time.Minute)
	r.ran("jira", nil, time.Minute)
	if r.reconcile("jira") {
		t.Fatal("a reconcile that failed was handed out again")
	}
}
