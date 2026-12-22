package sync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
)

// A board of type "simple" (Cloud team-managed) can hold sprints, so it is
// asked — and one with sprints switched off answers 400 every time. Measured
// on a real workspace's log: one such board, 749 identical refusals in a day,
// one per tick. Inside a Watch loop the answer is remembered; a one-shot pass
// has no memory and asks, so a board that gained sprints is found by
// `gadak sync` or the next start.
func agileRefusingBoardServer(t *testing.T, counts *agileCounts) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/rest/agile/1.0/board":
			counts.bumpScoped(r.URL.Query().Get("projectKeyOrId"))
			_, _ = w.Write([]byte(agileValues(
				agileBoard(1, "sprint board", "scrum", ""),
				agileBoard(2, "team-managed, sprints off", "simple", ""),
			)))
		case strings.HasPrefix(p, "/rest/agile/1.0/board/") && strings.HasSuffix(p, "/sprint"):
			id := agileSprintBoardID(p)
			counts.bumpSprint(id)
			if id == 2 {
				http.Error(w, `{"errorMessages":["The board does not support sprints."]}`, http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(agileValues(`{"id":501,"name":"sprint 1","state":"active","originBoardId":1}`)))
		default:
			t.Errorf("unexpected request %s %s", r.Method, p)
			http.Error(w, "no", http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAgileLoopAsksARefusingBoardOnce(t *testing.T) {
	counts := newAgileCounts()
	srv := agileRefusingBoardServer(t, counts)
	client := jira.NewServer(srv.URL, "pat-token")
	client.Retries, client.Backoff = 1, 0 // no sleeping in tests
	db := agileScopeMirror(t, srv.URL)
	cfg := &config.Config{Projects: []string{"NMB"}}
	var logs []string
	opts := Options{agileMemo: &agileMemo{}, Log: func(line string) {
		logs = append(logs, line)
	}}

	for tick := 0; tick < 5; tick++ {
		importAgile(context.Background(), client, cfg, db.DB, opts)
	}
	_, _, _, sprint := counts.snapshot()
	if sprint[2] != 2 {
		// Once to hear it, once more because one refusal can be a passing
		// error (TestAgileFailedBoardKeepsItsSprints).
		t.Fatalf("the refusing board was asked for sprints %d times over 5 ticks, want 2", sprint[2])
	}
	if sprint[1] != 5 {
		t.Fatalf("the sprint board was asked %d times over 5 ticks, want 5 — the memo must not reach it", sprint[1])
	}
	said := 0
	for _, l := range logs {
		if strings.Contains(l, "holds no sprints") {
			said++
		}
	}
	if said != 1 {
		t.Fatalf("the refusal was logged %d times, want once", said)
	}

	// The boards row is still stored on every tick; only the ask is skipped.
	var n int
	if err := db.DB.QueryRow(`SELECT COUNT(*) FROM boards`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("boards = %d, want 2 — the remembered board lost its row", n)
	}
}

func TestAgileOneShotPassAsksEveryTime(t *testing.T) {
	counts := newAgileCounts()
	srv := agileRefusingBoardServer(t, counts)
	client := jira.NewServer(srv.URL, "pat-token")
	client.Retries, client.Backoff = 1, 0 // no sleeping in tests
	db := agileScopeMirror(t, srv.URL)
	cfg := &config.Config{Projects: []string{"NMB"}}

	importAgile(context.Background(), client, cfg, db.DB, Options{})
	importAgile(context.Background(), client, cfg, db.DB, Options{})
	_, _, _, sprint := counts.snapshot()
	if sprint[2] != 2 {
		t.Fatalf("two one-shot passes asked the refusing board %d times, want 2 — no memory outside a loop", sprint[2])
	}
}

// One failed answer about a board must not cost the mirror its sprints. The
// listing replaces the table, so a board left out of it lost them; and since
// the loop remembers a refusal, it lost them until gadak was restarted.
func TestAgileFailedBoardKeepsItsSprints(t *testing.T) {
	status := http.StatusOK
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rest/agile/1.0/board" {
			_, _ = w.Write([]byte(agileValues(agileBoard(1, "sprint board", "scrum", ""))))
			return
		}
		asked++
		if status != http.StatusOK {
			http.Error(w, `{"errorMessages":["no"]}`, status)
			return
		}
		_, _ = w.Write([]byte(agileValues(
			`{"id":501,"name":"sprint 1","state":"active","originBoardId":1}`,
			`{"id":502,"name":"shared","state":"active","originBoardId":77}`,
		)))
	}))
	t.Cleanup(srv.Close)
	client := jira.NewServer(srv.URL, "pat-token")
	client.Retries, client.Backoff = 1, 0 // no sleeping in tests
	db := agileScopeMirror(t, srv.URL)
	cfg := &config.Config{Projects: []string{"NMB"}}
	clock := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	opts := Options{agileMemo: &agileMemo{now: func() time.Time { return clock }}}
	read := func(answer int) (sprints int) {
		t.Helper()
		status = answer
		importAgile(context.Background(), client, cfg, db.DB, opts)
		clock = clock.Add(10 * time.Minute)
		if err := db.DB.QueryRow(`SELECT COUNT(*) FROM sprints`).Scan(&sprints); err != nil {
			t.Fatal(err)
		}
		return sprints
	}

	if n := read(http.StatusOK); n != 2 {
		t.Fatalf("sprints = %d after a good read, want 2", n)
	}
	for _, failure := range []int{http.StatusBadGateway, http.StatusBadGateway, http.StatusForbidden} {
		if n := read(failure); n != 2 {
			t.Fatalf("sprints = %d after a %d, want the 2 the mirror held", n, failure)
		}
	}
	for _, refusal := range []int{http.StatusBadRequest, http.StatusNotFound} {
		if n := read(refusal); n != 2 {
			t.Fatalf("sprints = %d after one %d, want the 2 the mirror held", n, refusal)
		}
		if n := read(http.StatusOK); n != 2 {
			t.Fatalf("sprints = %d once the board answers again after a %d, want 2", n, refusal)
		}
	}

	// Refused twice running, the board really has none — and is asked again
	// after an hour, when it may have.
	read(http.StatusBadRequest)
	if n := read(http.StatusBadRequest); n != 0 {
		t.Fatalf("sprints = %d after two refusals in a row, want 0", n)
	}
	before := asked
	if n := read(http.StatusOK); n != 0 || asked != before {
		t.Fatalf("ten minutes later: %d sprints, %d more asks, want none of either", n, asked-before)
	}
	clock = clock.Add(sprintlessFor)
	if n := read(http.StatusOK); n != 2 {
		t.Fatalf("sprints = %d an hour later, want the 2 the board lists", n)
	}
}
