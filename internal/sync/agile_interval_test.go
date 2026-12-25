package sync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/store"
)

// One loop, a 60-second tick, a 10-minute sprint interval, nothing pointing
// at a sprint: an hour used to be 60 board-and-sprint reads.
func TestAgileLoopReadsAtItsIntervalOnQuietTicks(t *testing.T) {
	clock := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	m := &agileMemo{now: func() time.Time { return clock }}
	reads := 0
	for tick := 0; tick < 60; tick++ {
		if m.due(false, 10*time.Minute, time.Minute) {
			reads++
		}
		clock = clock.Add(time.Minute)
	}
	if reads != 6 {
		t.Fatalf("60 quiet one-minute ticks read boards and sprints %d times, want 6 (every 10m; it was 60)", reads)
	}
}

func TestAgileLoopReadsAtOnceWhenThereIsACause(t *testing.T) {
	clock := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	m := &agileMemo{now: func() time.Time { return clock }}
	if !m.due(false, 10*time.Minute, time.Minute) {
		t.Fatal("the loop's first pass did not read — the mirror would start without sprints")
	}
	clock = clock.Add(time.Minute)
	if m.due(false, 10*time.Minute, time.Minute) {
		t.Fatal("a quiet tick one minute after a read read again")
	}
	if !m.due(true, 10*time.Minute, time.Minute) {
		t.Fatal("a pass with a cause (full, reconcile, an issue pointing at a sprint) waited for the interval")
	}
	// The caused read restarts the interval.
	clock = clock.Add(9 * time.Minute)
	if m.due(false, 10*time.Minute, time.Minute) {
		t.Fatal("the interval did not restart at the caused read")
	}
	// An interval at or under the tick is every tick: the setting's way back
	// to the old behaviour.
	// The requests before it take a different time on each tick, so two passes
	// ask a little more or a little less than a tick apart.
	clock = clock.Add(time.Minute)
	for i, jitter := range []time.Duration{0, -400, 300, -200, 500, -100} {
		if !m.due(false, time.Minute, time.Minute) {
			t.Fatalf("with the interval equal to the tick, tick %d did not read", i)
		}
		clock = clock.Add(time.Minute + jitter*time.Millisecond)
	}
}

func TestAgileOneShotPassAlwaysReads(t *testing.T) {
	var m *agileMemo
	for i := 0; i < 3; i++ {
		if !m.due(false, time.Hour, time.Minute) {
			t.Fatal("a pass with no loop memory skipped the sprint listing — `gadak sync` must always read it")
		}
	}
}

func TestPointsAtSprintOnlyWhenTheMirrorDisagrees(t *testing.T) {
	id := func(n int64) *int64 { return &n }
	known := map[int64]string{7: "active", 8: "closed"}
	cases := []struct {
		name  string
		issue store.Issue
		want  bool
	}{
		{"not in a sprint", store.Issue{}, false},
		{"in a sprint the mirror holds in the same state", store.Issue{SprintID: id(7), SprintState: "active"}, false},
		{"state differs only by case", store.Issue{SprintID: id(7), SprintState: "ACTIVE"}, false},
		{"in a sprint the mirror has never seen", store.Issue{SprintID: id(9), SprintState: "future"}, true},
		{"the issue says closed, the mirror says active", store.Issue{SprintID: id(7), SprintState: "closed"}, true},
	}
	for _, tc := range cases {
		if got := pointsAtSprint(store.IssueRecord{Issue: tc.issue}, known); got != tc.want {
			t.Errorf("%s: pointsAtSprint = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The same thing through Run, counted on the wire: a loop's quiet ticks send
// no agile request until the interval is up, and the sprint that closed in
// the meantime is healed by the read that follows.
func TestAgileLoopQuietTickSendsNoAgileRequest(t *testing.T) {
	var mu sync.Mutex
	agileReqs, sprintState, quiet := 0, "active", false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/rest/api/2/search":
			// The count probe and the reconcile key walk keep answering one
			// issue; the page walk hands it over once (the full pass) and
			// then nothing — a mirror with a watermark and quiet ticks.
			var body struct {
				MaxResults int `json:"maxResults"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			q := quiet
			mu.Unlock()
			switch {
			case body.MaxResults == 0:
				_, _ = w.Write([]byte(`{"startAt":0,"maxResults":0,"total":1,"issues":[]}`))
			case q:
				_, _ = w.Write([]byte(`{"startAt":0,"maxResults":100,"total":0,"issues":[]}`))
			default:
				_, _ = w.Write([]byte(`{"startAt":0,"maxResults":100,"total":1,"issues":[{"id":"9001","key":"NMB-1","fields":{` +
					`"summary":"one issue","project":{"key":"NMB"},"issuetype":{"id":"10004","name":"Bug"},` +
					`"status":{"id":"5","name":"Done","statusCategory":{"key":"done"}},` +
					`"created":"2026-09-01T10:00:00.000+0000","updated":"2026-09-02T10:00:00.000+0000"}}]}`))
			}
		case p == "/rest/api/2/status", p == "/rest/api/2/priority", p == "/rest/api/2/filter/favourite",
			p == "/rest/api/2/field", strings.HasSuffix(p, "/versions"):
			_, _ = w.Write([]byte(`[]`))
		case p == "/rest/api/2/myself":
			_, _ = w.Write([]byte(`{"key":"me","timeZone":"UTC"}`))
		case p == "/rest/api/2/issueLinkType":
			_, _ = w.Write([]byte(`{"issueLinkTypes":[]}`))
		case p == "/rest/agile/1.0/board":
			mu.Lock()
			agileReqs++
			mu.Unlock()
			_, _ = w.Write([]byte(agileValues(agileBoard(1, "NMB board", "scrum", ""))))
		case p == "/rest/agile/1.0/board/1/sprint":
			mu.Lock()
			agileReqs++
			state := sprintState
			mu.Unlock()
			_, _ = w.Write([]byte(agileValues(`{"id":1,"name":"Sprint 1","state":"` + state + `","originBoardId":1}`)))
		default:
			t.Errorf("unexpected request %s %s", r.Method, p)
			http.Error(w, "no", http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	client := jira.NewServer(srv.URL, "pat-token")
	client.Retries, client.Backoff = 1, 0 // no sleeping in tests
	cfg := &config.Config{
		Kind: config.OriginJiraServer, Site: srv.URL, Token: "pat-token", Projects: []string{"NMB"},
	}
	db := newMirror(t)
	clock := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	memo := &agileMemo{now: func() time.Time { return clock }}
	run := func(full bool) {
		t.Helper()
		if _, err := Run(context.Background(), cfg, db.DB, Options{Full: full, Client: client, agileMemo: memo}); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return agileReqs
	}

	run(true)
	afterFull := count()
	if afterFull == 0 {
		t.Fatal("the full pass read no boards")
	}
	// The origin closes the sprint; no issue moves.
	mu.Lock()
	sprintState, quiet = "closed", true
	mu.Unlock()
	for tick := 0; tick < 5; tick++ {
		clock = clock.Add(time.Minute)
		run(false)
	}
	if got := count() - afterFull; got != 0 {
		t.Fatalf("five quiet ticks inside the interval sent %d agile requests, want 0", got)
	}
	clock = clock.Add(10 * time.Minute)
	run(false)
	if got := count() - afterFull; got != 2 {
		t.Fatalf("the tick past the interval sent %d agile requests, want 2 (board list + its sprints)", got)
	}
	var state string
	if err := db.DB.QueryRow(`SELECT state FROM sprints WHERE source_id = ? AND id = 1`, SourceID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "closed" {
		t.Fatalf("sprints.state = %q after the interval read, want closed", state)
	}
}

// A sprint owned by a board outside the configured projects is never in the
// listing, so reading it does not make the mirror agree. Each tick that
// fetched an issue in it would otherwise read boards and sprints again.
func TestSprintCueDoesNotRepeatWhatTheLoopAlreadyActedOn(t *testing.T) {
	id := func(n int64) *int64 { return &n }
	memo := &agileMemo{}
	rec := func(sprint int64, state string) store.IssueRecord {
		return store.IssueRecord{Issue: store.Issue{SprintID: id(sprint), SprintState: state}}
	}
	pass := func(known map[int64]string, recs ...store.IssueRecord) bool {
		cue := &sprintCue{known: known}
		for _, r := range recs {
			cue.note(context.Background(), nil, r)
		}
		return cue.cause(Result{}, false, memo)
	}
	known := map[int64]string{7: "active"}

	if !pass(known, rec(99, "active")) {
		t.Fatal("an issue in a sprint the mirror has never seen was not a cause")
	}
	for tick := 0; tick < 3; tick++ {
		if pass(known, rec(99, "active")) {
			t.Fatalf("tick %d: the same unknown sprint in the same state was a cause again", tick+1)
		}
	}
	if !pass(known, rec(99, "closed")) {
		t.Fatal("the unknown sprint changed state and was not a cause")
	}
	// Two new claims in one pass are one read, and both are remembered.
	if !pass(known, rec(41, "future"), rec(42, "future")) {
		t.Fatal("two unseen sprints were not a cause")
	}
	if pass(known, rec(42, "future")) || pass(known, rec(41, "future")) {
		t.Fatal("a sprint heard in the same pass as another was not remembered")
	}
	// An issue the mirror agrees with is never a cause, and a new credential
	// forgets everything.
	if pass(known, rec(7, "Active")) {
		t.Fatal("an issue in a sprint the mirror agrees with was a cause")
	}
	memo.reset()
	if !pass(known, rec(99, "closed")) {
		t.Fatal("after a credential change the loop still held the old site's sprints as acted on")
	}
}

func TestSprintCueCausesWithoutAnIssue(t *testing.T) {
	memo := &agileMemo{}
	cue := &sprintCue{}
	if cue.cause(Result{}, false, memo) {
		t.Fatal("a quiet incremental pass was a cause")
	}
	for name, got := range map[string]bool{
		"full pass":     cue.cause(Result{Full: true}, false, memo),
		"reconcile":     cue.cause(Result{}, true, memo),
		"widened scope": cue.cause(Result{Backfilled: []string{"NEW"}}, false, memo),
	} {
		if !got {
			t.Errorf("%s was not a cause to read boards and sprints", name)
		}
	}
}

// A sprint that is closed and opened again says "active" twice. Once the
// mirror has held it as something else, the second time is news.
func TestSprintCueHearsAReopenedSprint(t *testing.T) {
	memo := &agileMemo{}
	active, closed := map[int64]string{7: "active"}, []store.SprintRow{{ID: 7, State: "closed"}}
	if !memo.news(active) {
		t.Fatal("the first claim was not news")
	}
	memo.settled(closed, nil) // the listing contradicts it: asking again would not help
	if memo.news(active) {
		t.Fatal("a claim the listing contradicts was news again")
	}
	memo.settled([]store.SprintRow{{ID: 7, State: "Active"}}, nil)
	memo.settled(closed, nil)
	if !memo.news(active) {
		t.Fatal("the reopened sprint was not news")
	}
}
