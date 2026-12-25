package origin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/jira"
)

// A linearWriter carries the SprintBoard face (GDK-1667): Linear cycles are
// the workspace's sprints — one board per team, the cycle ids derived into
// the sprint integer space — so `gadak sprint add/remove/create` works on a
// Linear workspace, with start/close refused (a cycle starts and ends by its
// dates, not by a verb).
//
// FAIL-first on the unmodified tree: AsSprintBoard answered ErrNoSprints —
// the adapter declared no sprint surface at all.
func TestLinearWriterIsSprintBoard(t *testing.T) {
	w, _ := testLinearWriter(t)
	if _, err := AsSprintBoard(w); err != nil {
		t.Fatalf("AsSprintBoard(linearWriter) = %v, want the sprint face", err)
	}
}

// fnvSprintID is the test-side oracle of the cycle/board UUID → sprint
// integer derive: FNV-1a 64, top bit cleared, 0 → 1. Spelled out here so
// the tests pin the value the mirror stores, independently of whatever
// helper production shares.
func fnvSprintID(uuid string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(uuid))
	id := int64(h.Sum64() &^ (1 << 63))
	if id == 0 {
		return 1
	}
	return id
}

const (
	linearFixtureTeam  = "00000000-0000-4000-8000-000000000003"
	linearActiveCycle  = "00000000-0000-4000-8000-0000000000c1"
	linearCreatedCycle = "00000000-0000-4000-8000-0000000000c2"
)

// issueUpdateInput is the mutation variables of one issueUpdate:
// {"id": …, "input": {…}}. cycleId is decoded as *string so an explicit
// null reads as non-nil-pointing-at-nil.
type issueUpdateVars struct {
	ID    string         `json:"id"`
	Input map[string]any `json:"input"`
}

func issueUpdateInputOf(t *testing.T, raw json.RawMessage) issueUpdateVars {
	t.Helper()
	var v issueUpdateVars
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("issueUpdate vars: %v", err)
	}
	return v
}

func TestLinearMoveToSprintResolvesCycleAndSendsCycleId(t *testing.T) {
	w, rec := testLinearWriter(t)
	if err := w.MoveToSprint(context.Background(), fnvSprintID(linearActiveCycle), []string{"FIX-1"}); err != nil {
		t.Fatal(err)
	}
	if rec.updates != 1 {
		t.Fatalf("issueUpdate ran %d times, want 1", rec.updates)
	}
	in := issueUpdateInputOf(t, rec.lastVars).Input
	if got, _ := in["cycleId"].(string); got != linearActiveCycle {
		t.Errorf("input.cycleId = %v, want the cycle UUID %s", in["cycleId"], linearActiveCycle)
	}
}

func TestLinearMoveToSprintUnknownSprintIDRefuses(t *testing.T) {
	w, rec := testLinearWriter(t)
	err := w.MoveToSprint(context.Background(), 424242, []string{"FIX-1"})
	if err == nil || !strings.Contains(err.Error(), "no cycle with sprint id 424242") {
		t.Fatalf("err = %v, want it to name the unknown sprint id", err)
	}
	if rec.updates != 0 {
		t.Errorf("issueUpdate ran %d times; the refuse must stay local", rec.updates)
	}
}

func TestLinearMoveToBacklogSendsCycleNull(t *testing.T) {
	w, rec := testLinearWriter(t)
	if err := w.MoveToBacklog(context.Background(), []string{"FIX-1"}); err != nil {
		t.Fatal(err)
	}
	if rec.updates != 1 {
		t.Fatalf("issueUpdate ran %d times, want 1", rec.updates)
	}
	in := issueUpdateInputOf(t, rec.lastVars).Input
	v, ok := in["cycleId"]
	if !ok {
		t.Fatalf("input has no cycleId key — omitted means unchanged, the backlog move must send the explicit null: %v", in)
	}
	if v != nil {
		t.Errorf("input.cycleId = %v, want JSON null (explicit un-membership)", v)
	}
}

func TestLinearMoveToSprintScopedListsOnlyConfiguredTeams(t *testing.T) {
	w, _ := testLinearWriter(t)
	scoped := &linearWriter{c: w.c, teams: []string{"00000000-0000-4000-8000-000000000099"}}
	err := scoped.MoveToSprint(context.Background(), fnvSprintID(linearActiveCycle), []string{"FIX-1"})
	if err == nil || !strings.Contains(err.Error(), "no cycle with sprint id") {
		t.Fatalf("err = %v, want the scoped-out refuse", err)
	}
}

func TestLinearCreateSprintCreatesCycle(t *testing.T) {
	w, rec := testLinearWriter(t)
	before := time.Now().UTC()
	s, err := w.CreateSprint(context.Background(), fnvSprintID(linearFixtureTeam), "Cycle 13", "ship it")
	if err != nil {
		t.Fatal(err)
	}
	if rec.cycleCreates != 1 {
		t.Fatalf("cycleCreate ran %d times, want 1", rec.cycleCreates)
	}
	var vars struct {
		Input map[string]any `json:"input"`
	}
	if err := json.Unmarshal(rec.lastCycleVars, &vars); err != nil {
		t.Fatal(err)
	}
	in := vars.Input
	if got, _ := in["teamId"].(string); got != linearFixtureTeam {
		t.Errorf("input.teamId = %v, want the fixture team", in["teamId"])
	}
	if got, _ := in["name"].(string); got != "Cycle 13" {
		t.Errorf("input.name = %v", in["name"])
	}
	if got, _ := in["description"].(string); got != "ship it" {
		t.Errorf("input.description = %v, want the goal", in["description"])
	}
	startsAt, err := time.Parse(time.RFC3339, stringOrEmpty(in["startsAt"]))
	if err != nil {
		t.Fatalf("input.startsAt = %v, not a timestamp", in["startsAt"])
	}
	if !startsAt.After(before) || startsAt.Sub(before) > 25*time.Hour {
		t.Errorf("input.startsAt = %v, want the next UTC midnight after %v", startsAt, before)
	}
	if h, m, s := startsAt.Clock(); h != 0 || m != 0 || s != 0 {
		t.Errorf("input.startsAt = %v, want a UTC midnight", startsAt)
	}
	endsAt, _ := in["endsAt"].(string)
	wantEnd := startsAt.Add(14 * 24 * time.Hour).Format("2006-01-02T15:04:05.000Z")
	if endsAt != wantEnd {
		t.Errorf("input.endsAt = %v, want startsAt+14d %s", in["endsAt"], wantEnd)
	}
	// The echo derives the id and the state by the shared rule.
	if s.ID != fnvSprintID(linearCreatedCycle) {
		t.Errorf("echo ID = %d, want the derive of the created cycle", s.ID)
	}
	if s.State != "future" {
		t.Errorf("echo State = %q, want future (dates in the canned answer)", s.State)
	}
}

func TestLinearCreateSprintUnknownBoardRefuses(t *testing.T) {
	w, rec := testLinearWriter(t)
	_, err := w.CreateSprint(context.Background(), 987654, "Cycle 13", "")
	if err == nil || !strings.Contains(err.Error(), "no team with board id 987654") {
		t.Fatalf("err = %v, want it to name the unknown board id", err)
	}
	if rec.cycleCreates != 0 {
		t.Errorf("cycleCreate ran %d times; the refuse must stay local", rec.cycleCreates)
	}
}

func TestLinearUpdateSprintRefusesStateChanges(t *testing.T) {
	w, rec := testLinearWriter(t)
	ctx := context.Background()
	id := fnvSprintID(linearActiveCycle)
	for name, fields := range map[string]map[string]any{
		"state alone": {"state": "active"},
		"state mixed": {"state": "closed", "name": "renamed too"},
	} {
		if _, err := w.UpdateSprint(ctx, id, fields); !errors.Is(err, ErrLinearCycleByDates) {
			t.Errorf("%s: err = %v, want ErrLinearCycleByDates", name, err)
		}
	}
	if rec.cycleUpdates != 0 || rec.updates != 0 {
		t.Errorf("cycleUpdates=%d issueUpdates=%d — the refuse must happen before any mutation leaves", rec.cycleUpdates, rec.updates)
	}
}

func TestLinearUpdateSprintRenamesAndReschedules(t *testing.T) {
	w, rec := testLinearWriter(t)
	_, err := w.UpdateSprint(context.Background(), fnvSprintID(linearActiveCycle), map[string]any{
		"name":      "Sprint X",
		"goal":      "g2",
		"startDate": "2026-08-01T00:00:00.000+09:00",
		"endDate":   "2026-08-15T00:00:00.000+09:00",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.cycleUpdates != 1 {
		t.Fatalf("cycleUpdate ran %d times, want 1", rec.cycleUpdates)
	}
	var vars struct {
		ID    string         `json:"id"`
		Input map[string]any `json:"input"`
	}
	if err := json.Unmarshal(rec.lastCycleVars, &vars); err != nil {
		t.Fatal(err)
	}
	if vars.ID != linearActiveCycle {
		t.Errorf("cycleUpdate id = %q, want the cycle UUID", vars.ID)
	}
	in := vars.Input
	if got, _ := in["name"].(string); got != "Sprint X" {
		t.Errorf("input.name = %v", in["name"])
	}
	if got, _ := in["description"].(string); got != "g2" {
		t.Errorf("input.description = %v, want the goal", in["description"])
	}
	// The CLI's Jira-format stamps re-express as the same instants in UTC.
	if got, _ := in["startsAt"].(string); got != "2026-07-31T15:00:00.000Z" {
		t.Errorf("input.startsAt = %v, want 2026-07-31T15:00:00.000Z", in["startsAt"])
	}
	if got, _ := in["endsAt"].(string); got != "2026-08-14T15:00:00.000Z" {
		t.Errorf("input.endsAt = %v, want 2026-08-14T15:00:00.000Z", in["endsAt"])
	}
}

func TestLinearUpdateSprintUnknownIDRefuses(t *testing.T) {
	w, rec := testLinearWriter(t)
	_, err := w.UpdateSprint(context.Background(), 424242, map[string]any{"name": "x"})
	if err == nil || !strings.Contains(err.Error(), "no cycle with sprint id 424242") {
		t.Fatalf("err = %v, want it to name the unknown sprint id", err)
	}
	if rec.cycleUpdates != 0 {
		t.Errorf("cycleUpdate ran %d times; the refuse must stay local", rec.cycleUpdates)
	}
}

func stringOrEmpty(v any) string {
	s, _ := v.(string)
	return s
}

// GDK-1678, measured on a real Linear workspace with cycles switched on for
// the team: `cycleCreate` is in the schema and the server refuses it —
// "Cycle creation is not supported." Cycles come from the team's cadence
// setting, so there is nothing to file. Before this, that string reached the
// user as the raw GraphQL error the transport printed, which names Linear's
// mutation rather than what to do; start and close had a sentence and create
// did not. The origin's own words stay in the wrapped error.
func TestLinearCreateSprintTranslatesTheCadenceRefusal(t *testing.T) {
	w, rec := testLinearWriter(t)
	rec.cycleCreateErr = "Cycle creation is not supported."
	_, err := w.CreateSprint(context.Background(), fnvSprintID(linearFixtureTeam), "Cycle 13", "")
	if !errors.Is(err, ErrLinearCycleCadence) {
		t.Fatalf("err = %v, want ErrLinearCycleCadence", err)
	}
	if !strings.Contains(err.Error(), "cadence") {
		t.Errorf("err = %q, want it to name the cadence setting", err)
	}
	if !strings.Contains(err.Error(), "Cycle creation is not supported") {
		t.Errorf("err = %q, want the origin's own sentence kept", err)
	}
	// A refusal that is not this one still comes back as itself.
	rec.cycleCreateErr = "Team not found."
	_, err = w.CreateSprint(context.Background(), fnvSprintID(linearFixtureTeam), "Cycle 13", "")
	if errors.Is(err, ErrLinearCycleCadence) {
		t.Errorf("err = %v, want an unrelated refusal to stay unrelated", err)
	}
}

// GDK-2169: every key is resolved before the first move, and a move that stops
// in the middle says which issues it had moved.
func TestLinearMovePartWay(t *testing.T) {
	for name, tc := range map[string]struct {
		keys        []string
		failUpdate  int // 1-based
		updates     int
		moved, left []string
	}{
		"unknown second key moves nothing": {keys: []string{"FIX-1", "FIX-404"}},
		"first update refused":             {keys: []string{"FIX-1", "FIX-2"}, failUpdate: 1, updates: 1},
		"second update refused":            {keys: []string{"FIX-1", "FIX-2", "FIX-3"}, failUpdate: 2, updates: 2, moved: []string{"FIX-1"}, left: []string{"FIX-2", "FIX-3"}},
	} {
		t.Run(name, func(t *testing.T) {
			w, rec := testLinearWriter(t)
			next, updates := linearGQL(t, rec), 0
			srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				// The fixture knows FIX-1 only; FIX-404 stays unknown.
				r.Body = io.NopCloser(strings.NewReader(strings.NewReplacer(`"FIX-2"`, `"FIX-1"`, `"FIX-3"`, `"FIX-1"`).Replace(string(body))))
				switch {
				case strings.Contains(string(body), "mutation IssueUpdate"):
					if updates++; updates == tc.failUpdate {
						_, _ = rw.Write([]byte(`{"errors":[{"message":"refused"}]}`))
						return
					}
				}
				next.ServeHTTP(rw, r)
			}))
			defer srv.Close()
			w.c.Endpoint = srv.URL
			err := w.MoveToSprint(context.Background(), fnvSprintID(linearActiveCycle), tc.keys)
			if err == nil {
				t.Fatal("want an error")
			}
			if updates != tc.updates {
				t.Errorf("updates = %d, want %d", updates, tc.updates)
			}
			var part *SprintMoveError
			if errors.As(err, &part) != (tc.moved != nil) {
				t.Fatalf("err = %v (%T)", err, err)
			}
			if part != nil && (!slices.Equal(part.Moved, tc.moved) || !slices.Equal(part.NotMoved, tc.left)) {
				t.Errorf("moved %v, not moved %v", part.Moved, part.NotMoved)
			}
		})
	}
}

// Jira takes 50 keys in one call, so 51 can stop in the middle too.
func TestJiraMoveNamesWhatTheEarlierCallsMoved(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		if calls++; calls == 2 {
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		rw.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	keys := make([]string, 51)
	for i := range keys {
		keys[i] = fmt.Sprintf("NMB-%d", i+1)
	}
	err := newJiraWriter(jira.New(srv.URL, "a@example.com", "not-a-token")).MoveToBacklog(context.Background(), keys)
	var part *SprintMoveError
	if !errors.As(err, &part) || len(part.Moved) != 50 || !slices.Equal(part.NotMoved, []string{"NMB-51"}) {
		t.Fatalf("err = %v, want 50 moved and NMB-51 not", err)
	}
}
