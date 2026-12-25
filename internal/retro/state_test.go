package retro

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/config"
)

func dash(p *int) int {
	if p == nil {
		return -1
	}
	return *p
}

func near(p *float64, want float64) bool { return p != nil && *p > want-0.05 && *p < want+0.05 }

func plain(key, category string, created time.Time) matIssue {
	return matIssue{key: key, category: category, created: created, updated: created, typeID: "1", typeName: "Task"}
}

// TestFinishedWeekCountsIssuesBornInProgress — an issue created in progress has
// no status row before its first move, or at all, and a finished week that only
// reads those rows leaves it out (GDK-2185).
func TestFinishedWeekCountsIssuesBornInProgress(t *testing.T) {
	never := plain("W-1", "inprogress", day(1, 9))
	never.started = day(1, 9)
	moved := plain("W-2", "inprogress", day(1, 9))
	moved.changedAt, moved.started = day(4, 9), day(4, 9)
	finished := plain("W-3", "done", day(2, 9))
	finished.changedAt, finished.resolvedAt = day(10, 9), day(10, 9)
	later := plain("W-4", "inprogress", day(10, 9)) // created after the finished week
	later.started = day(10, 9)
	todo := plain("W-5", "new", day(1, 9))

	rep := matReport(t, matFixture{
		issues: []matIssue{never, moved, finished, later, todo},
		statuses: []matStatus{
			{key: "W-2", at: day(4, 9), from: "new", to: "inprogress"},
			{key: "W-3", at: day(10, 9), from: "inprogress", to: "done"},
		}})
	week, now := rep.Buckets[0], rep.Buckets[1]
	if got := strings.Join(week.InProgressKeys, " "); got != "W-1 W-2 W-3" || dash(week.InProg) != 3 {
		t.Errorf("finished week in progress = %d %q, want 3 W-1 W-2 W-3", dash(week.InProg), got)
	}
	// The week ends 03-09 00:00: W-1 has been in its status since 03-01 09:00.
	if !near(week.WipMax, 7.6) {
		t.Errorf("finished week wip age max = %v, want 7.6 days", daysCell(week.WipMax))
	}
	if got := strings.Join(now.InProgressKeys, " "); got != "W-1 W-2 W-4" {
		t.Errorf("current week in progress = %q, want W-1 W-2 W-4", got)
	}
	if !near(now.WipMax, 10.1) {
		t.Errorf("current week wip age max = %v, want 10.1 days", daysCell(now.WipMax))
	}
	if rep.Aging.P85 == nil || !near(now.WipP85, *rep.Aging.P85) {
		t.Errorf("wip age p85 %v and the aging list's %v are two answers to one question", daysCell(now.WipP85), rep.Aging.P85)
	}
}

// noHistoryFixture is a Linear mirror: no changelog, no status_changed_at, and
// the two dates Linear keeps on the issue itself.
func noHistoryFixture() matFixture {
	done := plain("L-1", "done", day(3, 9)) // created and finished inside the week
	done.typeName, done.epicKey = "Bug", "L-9"
	done.started, done.resolvedAt, done.cycleHours = day(4, 9), day(5, 9), 24
	direct := plain("L-2", "done", day(1, 9)) // finished without ever being started
	direct.resolvedAt = day(6, 9)
	open := plain("L-3", "inprogress", day(1, 9))
	open.started = day(2, 0)
	late := plain("L-4", "done", day(1, 9)) // still in progress when the week ended
	late.started, late.resolvedAt, late.cycleHours = day(3, 0), day(10, 9), 177
	todo := plain("L-5", "new", day(1, 9))
	return matFixture{issues: []matIssue{done, direct, open, late, todo},
		visits: []matVisit{{key: "L-3", at: day(4, 8)}}}
}

// TestNoHistoryOriginCountsFromItsDates — on an origin with no changelog a
// finished week said 0 closed and 0 in progress (GDK-2180).
func TestNoHistoryOriginCountsFromItsDates(t *testing.T) {
	rep := matCompute(t, noHistoryFixture(), Options{Origin: config.OriginLinear})
	week, now := rep.Buckets[0], rep.Buckets[1]

	if got := strings.Join(week.ClosedKeys, " "); got != "L-1 L-2" || dash(week.Closed) != 2 {
		t.Errorf("closed = %d %q, want 2 L-1 L-2", dash(week.Closed), got)
	}
	if got := strings.Join(now.ClosedKeys, " "); got != "L-4" {
		t.Errorf("current week closed = %q, want L-4", got)
	}
	if got := strings.Join(week.InProgressKeys, " "); got != "L-3 L-4" || dash(week.InProg) != 2 {
		t.Errorf("in progress = %d %q, want 2 L-3 L-4", dash(week.InProg), got)
	}
	if !near(week.WipMax, 7) || !near(now.WipMax, 9.5) {
		t.Errorf("wip age max = %v and %v, want 7 and 9.5 days since the start date", daysCell(week.WipMax), daysCell(now.WipMax))
	}
	var types, epics int
	for _, c := range week.ClosedByType {
		types += c.Count
	}
	for _, c := range week.ClosedByEpic {
		epics += c.Count
	}
	if types != 2 || epics != 2 || !slices.Equal(week.Unplanned.Keys, []string{"L-1"}) {
		t.Errorf("by type %d, by epic %d, unplanned %v; want 2, 2, [L-1]", types, epics, week.Unplanned.Keys)
	}
	kinds := map[string]int{}
	for _, e := range week.Events {
		kinds[e.Kind]++
	}
	if kinds[eventStarted] != 3 || kinds[eventResolved] != 2 {
		t.Errorf("events = %v, want 3 started and 2 resolved", kinds)
	}
}

// What the dates cannot answer is said to be unavailable, never shown as
// nothing.
func TestNoHistoryOriginSaysWhatItCannotTell(t *testing.T) {
	rep := matCompute(t, noHistoryFixture(), Options{Origin: config.OriginLinear})
	week := rep.Buckets[0]
	if len(week.SeenNotMoved.Keys)+len(week.MovedNotSeen.Keys) != 0 {
		t.Errorf("seen/moved = %v / %v, want neither: no record of what moved", week.SeenNotMoved.Keys, week.MovedNotSeen.Keys)
	}
	notes := map[string]string{}
	for _, n := range rep.Notes() {
		notes[n[0]] = n[1]
	}
	for _, name := range []string{"closed", "in progress", "wip age", "seen_not_moved"} {
		if !strings.Contains(notes["history"], name) {
			t.Errorf("the history note does not mention %s: %q", name, notes["history"])
		}
	}
	if _, ok := notes["status_catalog"]; ok {
		t.Error("the status catalog is not what an origin without a changelog lacks")
	}
	sections := rep.Sections(false)
	_, rest, _ := strings.Cut(sections, "surprises:\n")
	if line, _, _ := strings.Cut(rest, "\n"); !strings.Contains(line, "not available") {
		t.Errorf("surprises section says %q, want that it is not available", line)
	}
	// One cell asked for by name: the reason, or an answer when there is one.
	for metric, gap := range map[string]bool{"surprises": true, "seen-not-moved": true, "moved-not-seen": true, "closed": false, "aging": false} {
		if got := rep.Unavailable(metric) != ""; got != gap {
			t.Errorf("Unavailable(%q) = %v, want %v", metric, got, gap)
		}
	}
}

// TestDefinitionsSayWhatTheNumbersCount — the printed sentence and the number
// are the same rule (GDK-2188): the age is that of the current status, not of
// the time in progress, and an origin without a changelog is read by its dates.
func TestDefinitionsSayWhatTheNumbersCount(t *testing.T) {
	// In progress since January; moved between two in-progress statuses on 03-08.
	a := plain("W-1", "inprogress", time.Date(2026, 1, 2, 9, 0, 0, 0, time.Local))
	a.changedAt = day(8, 9)
	rep := matReport(t, matFixture{issues: []matIssue{a}, statuses: []matStatus{
		{key: "W-1", at: time.Date(2026, 1, 5, 9, 0, 0, 0, time.Local), from: "new", to: "inprogress"},
		{key: "W-1", at: day(8, 9), from: "inprogress", to: "inprogress"}}})
	if !near(rep.Buckets[1].WipMax, 3.1) {
		t.Fatalf("wip age max = %v, want the 3.1 days since the last status change", daysCell(rep.Buckets[1].WipMax))
	}
	defs := func(r Report) map[string]string {
		out := map[string]string{}
		for _, d := range r.Definitions() {
			out[d[0]] = d[1]
		}
		return out
	}
	with, without := defs(rep), defs(Report{ReopenUnavailable: true})
	for _, name := range []string{"wip age p85", "wip age max"} {
		if !strings.Contains(with[name], "last status change") {
			t.Errorf("%s: %q does not say what is measured", name, with[name])
		}
		if !strings.Contains(without[name], "start date") {
			t.Errorf("%s without history: %q", name, without[name])
		}
	}
	for name, want := range map[string]string{"in progress": "start date", "closed": "finish date"} {
		if !strings.Contains(without[name], want) || strings.Contains(without[name], "status_catalog") {
			t.Errorf("%s without history: %q", name, without[name])
		}
	}
	for _, name := range []string{"cycle p50", "cycle p85"} {
		if strings.Contains(without[name], "never reopened") {
			t.Errorf("%s without history claims to know about reopens: %q", name, without[name])
		}
	}
}

// TestCloudSprintListIsReadAsAList — Jira Cloud writes the whole membership on
// both sides of a sprint row; read as one value, joining S13 is no arrival and
// S12 looks left (GDK-2186).
func TestCloudSprintListIsReadAsAList(t *testing.T) {
	mk := func(key string) matIssue {
		i := plain(key, "new", day(1, 1))
		i.sprintID, i.carryover, i.firstSprint = 13, 1, 12
		return i
	}
	born := plain("N-1", "new", day(7, 9)) // created inside the running sprint
	born.sprintID, born.firstSprint = 13, 13
	rep := matCompute(t, matFixture{
		issues: []matIssue{mk("B-1"), mk("C-1"), born},
		sprints: []matSprint{
			{id: 12, board: 1, name: "S12", start: day(1, 0), end: day(5, 0), complete: day(5, 0)},
			{id: 13, board: 1, name: "S13, part two", start: day(5, 0), end: day(20, 0)}},
		sprintLog: []matSprintLog{
			{key: "B-1", at: day(6, 9), fromID: 12, toID: 13, fromName: "S12", toNa: "S13, part two"},
			{key: "C-1", at: day(6, 9), fromList: "12", toList: "12, 13", fromName: "S12", toNa: "S12, S13, part two"}},
	}, Options{BySprint: true})

	b := rep.Buckets[1]
	var added, moves []string
	for _, s := range b.Surprises {
		if s.Kind == SurpriseAddedAfterStart {
			added = append(added, s.Key)
		}
	}
	for _, e := range b.Events {
		if e.Kind == eventSprintIn || e.Kind == eventSprintOut {
			moves = append(moves, e.Key+" "+e.Kind+" "+e.Detail)
		}
	}
	if got := strings.Join(added, " "); got != "B-1 C-1 N-1" {
		t.Errorf("added after start = %q, want B-1 C-1 N-1", got)
	}
	want := []string{"B-1 sprint_in S13, part two", "B-1 sprint_out S12", "C-1 sprint_in S13, part two"}
	if !slices.Equal(moves, want) {
		t.Errorf("sprint events = %q, want %q", moves, want)
	}
}
