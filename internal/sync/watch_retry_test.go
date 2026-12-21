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
	// 0s, then 1m, 2m, 4m, 8m, 15m, 15m …: seven tries reach past the hour
	// where the old loop made 120.
	if runs > 9 {
		t.Fatalf("a source failing for an hour ran %d times, want at most 9 (it ran on all 120 ticks before)", runs)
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
