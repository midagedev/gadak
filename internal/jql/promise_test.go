package jql

// A clause is either applied with its meaning, or named as not applied. The
// cases below each returned a wider or narrower set than Jira would, with
// nothing in Unsupported.

import (
	"strings"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/calendar"
)

func seoulOpts(t *testing.T) (Opts, calendar.Zone) {
	t.Helper()
	loc := time.FixedZone("KST", 9*3600)
	return Opts{Now: time.Date(2026, 12, 25, 10, 0, 0, 0, loc)}, calendar.In(loc)
}

// GDK-2182. Every row is a local time on or before 2026-12-25 10:00 KST.
func TestTimesFinerThanADay(t *testing.T) {
	opts, zone := seoulOpts(t)
	rows := []string{
		"2026-12-25 09:50", "2026-12-25 09:20", "2026-12-25 08:00", "2026-12-25 05:00",
		"2026-12-25 00:00", "2026-12-24 23:59", "2026-12-18 05:00", "2026-12-05 10:00",
	}
	all := strings.Join(rows, ", ")
	for _, tc := range []struct{ q, want string }{
		{`updated >= -30m`, "2026-12-25 09:50"},
		{`updated > -1h`, "2026-12-25 09:50, 2026-12-25 09:20"},
		{`updated <= -4h`, strings.Join(rows[3:], ", ")},
		{`updated >= -1M`, all},
		{`updated > startOfDay()`, strings.Join(rows[:4], ", ")},
		{`updated >= startOfDay()`, strings.Join(rows[:5], ", ")},
		{`updated < startOfDay()`, strings.Join(rows[5:], ", ")},
		{`updated < endOfDay(-1d)`, strings.Join(rows[5:], ", ")},
		{`updated > endOfDay(-1d)`, strings.Join(rows[:5], ", ")},
		{`updated > "2026-12-25 08:00"`, "2026-12-25 09:50, 2026-12-25 09:20"},
		{`updated >= "2026/12/25 08:00"`, "2026-12-25 09:50, 2026-12-25 09:20, 2026-12-25 08:00"},
		{`updated > "2026-12-25"`, strings.Join(rows[:4], ", ")},
		{`updated <= "2026-12-25"`, strings.Join(rows[4:], ", ")},
		{`updated < "2026-12-25"`, strings.Join(rows[5:], ", ")},
		{`updated >= -4h AND updated >= "2026-12-25"`, strings.Join(rows[:3], ", ")},
		{`updated >= "2026-12-25" AND updated <= -4h`, strings.Join(rows[3:5], ", ")},
		// -7d counts whole days: the day itself is in, on both sides.
		{`updated >= -7d`, strings.Join(rows[:7], ", ")},
		{`updated > -7d`, strings.Join(rows[:7], ", ")},
		{`updated < -7d`, strings.Join(rows[6:], ", ")},
	} {
		res := Parse(tc.q, opts)
		if res.Error != "" || len(res.Unsupported) != 0 {
			t.Errorf("%s: error %q unsupported %v", tc.q, res.Message, res.Unsupported)
			continue
		}
		match := func(f Filter) string {
			var got []string
			for _, r := range rows {
				at, err := time.ParseInLocation("2006-01-02 15:04", r, opts.Now.Location())
				if err != nil {
					t.Fatal(err)
				}
				if matchIn(Issue{Key: "A-1", UpdatedAt: at.UTC().Format("2006-01-02T15:04:05.000Z")}, f, zone) {
					got = append(got, r)
				}
			}
			return strings.Join(got, ", ")
		}
		if got := match(res.Filters); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.q, got, tc.want)
		}
		// What Copy JQL writes selects the same rows.
		if got := match(Parse(res.JQL, opts).Filters); got != tc.want {
			t.Errorf("%s, written as %s:\n got %s\nwant %s", tc.q, res.JQL, got, tc.want)
		}
	}
}

// A due date is a day, so a time of day has nothing to compare with.
func TestDueDateStaysADay(t *testing.T) {
	opts, zone := seoulOpts(t)
	for q, want := range map[string]string{
		`duedate < now()`:         "2026-12-24",
		`duedate <= "2026-12-25"`: "2026-12-24 2026-12-25",
		`duedate > "2026-12-25"`:  "2026-12-26",
		`duedate >= startOfDay()`: "2026-12-25 2026-12-26",
		`duedate = "2026-12-25"`:  "2026-12-25",
		`duedate >= -30m`:         "2026-12-25 2026-12-26",
		`duedate < endOfDay()`:    "2026-12-24",
	} {
		res := Parse(q, opts)
		var got []string
		for _, d := range []string{"2026-12-24", "2026-12-25", "2026-12-26"} {
			if matchIn(Issue{Key: "A-1", Duedate: d}, res.Filters, zone) {
				got = append(got, d)
			}
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: got %v, want %s", q, got, want)
		}
	}
}

// Jira: "The != operator will not match a field that has no value", and the
// same sentence for NOT IN. The web's exclude chip keeps such rows, so a
// filter that says only labels_not must be written as the wider JQL.
func TestExclusionLeavesOutEmptyFields(t *testing.T) {
	full := Issue{Key: "A-1", AssigneeID: "u1", ReporterID: "u1", Priority: "High", Labels: []string{"b"},
		Components: []string{"b"}, FixVersions: []string{"b"}, SprintID: "7", SprintState: "closed"}
	for _, field := range []string{"assignee", "reporter", "priority", "labels", "component", "fixVersion"} {
		for _, q := range []string{field + ` != a`, field + ` not in (a, c)`} {
			res := Parse(q, fixedOpts())
			if len(res.Unsupported) != 0 {
				t.Errorf("%s: unsupported %v", q, res.Unsupported)
			}
			if !Match(full, res.Filters) || Match(Issue{Key: "A-2"}, res.Filters) {
				t.Errorf("%s: filled field %v (want true), empty field %v (want false)", q, Match(full, res.Filters), Match(Issue{Key: "A-2"}, res.Filters))
			}
			if again := Parse(res.JQL, fixedOpts()); Match(Issue{Key: "A-2"}, again.Filters) {
				t.Errorf("%s: written as %s, which matches an empty field", q, res.JQL)
			}
			wide := q + ` OR ` + field + ` is EMPTY`
			res = Parse(wide, fixedOpts())
			if len(res.Unsupported) != 0 || !Match(full, res.Filters) || !Match(Issue{Key: "A-2"}, res.Filters) {
				t.Errorf("%s: unsupported %v, must match both rows", wide, res.Unsupported)
			}
			if again := Parse(res.JQL, fixedOpts()); len(again.Unsupported) != 0 || !Match(Issue{Key: "A-2"}, again.Filters) {
				t.Errorf("%s: written as %s, which loses the empty field (%v)", wide, res.JQL, again.Unsupported)
			}
		}
		res := Parse(field+` is not EMPTY`, fixedOpts())
		if len(res.Unsupported) != 0 || !Match(full, res.Filters) || Match(Issue{Key: "A-2"}, res.Filters) {
			t.Errorf("%s is not EMPTY: unsupported %v", field, res.Unsupported)
		}
	}
	for _, q := range []string{`sprint != 12`, `sprint not in openSprints()`, `sprint not in (openSprints(), futureSprints())`} {
		res := Parse(q, fixedOpts())
		if !Match(full, res.Filters) || Match(Issue{Key: "A-2"}, res.Filters) {
			t.Errorf("%s: closed sprint 7 %v (want true), no sprint %v (want false)", q, Match(full, res.Filters), Match(Issue{Key: "A-2"}, res.Filters))
		}
		if h := Hash(res.Filters, Display{}); !strings.Contains(h, "ne=sprint") {
			t.Errorf("%s: the view link %q does not say that the field must be set", q, h)
		}
	}
	for _, f := range []Filter{
		{LabelsNot: []string{"a"}}, {AssigneeEmailNot: []string{"a"}}, {ReporterEmailNot: []string{"a"}},
		{PriorityNot: []string{"a"}}, {ComponentsNot: []string{"a"}}, {FixVersionsNot: []string{"a"}},
		{SprintIDsNot: []string{"12"}}, {SprintStateNot: []string{"active"}}, {SprintStateNot: []string{"active", "future"}},
	} {
		q, _ := Emit(f, Display{}, EmitOpts{})
		back := Parse(q, fixedOpts())
		if back.Error != "" || len(back.Unsupported) != 0 || !Match(Issue{Key: "A-2"}, back.Filters) {
			t.Errorf("exclude chip written as %s: %s %v, must keep the empty field", q, back.Message, back.Unsupported)
		}
	}
}

// GDK-2173: the clause of a person nobody knows is not applied, so it is not
// in Applied, and a query of nothing else has nothing left to run.
func TestDroppedPersonIsNotApplied(t *testing.T) {
	people := []Person{{AccountID: "u1", Name: "Dana"}}
	for _, tc := range []struct {
		q, applied string
		nothing    bool
	}{
		{`assignee = Zed`, "", true},
		{`assignee != Zed`, "", true},
		{`reporter = Zed ORDER BY created ASC`, "ORDER BY", true},
		{`assignee = currentUser()`, "", true},
		{`assignee = Zed AND project = NMB`, "project", false},
		{`assignee in (Dana, Zed)`, "assignee", false},
		{`assignee = Dana AND assignee != Zed`, "assignee", false},
		{`assignee is EMPTY AND assignee != Zed`, "assignee", false},
		{`resolution = Unresolved ORDER BY created`, "ORDER BY", true},
	} {
		res := Parse(tc.q, Opts{Now: fixedOpts().Now})
		ResolveIdentity(&res, people, Identity{})
		if got := strings.Join(res.Applied, ","); got != tc.applied {
			t.Errorf("%s: applied %q, want %q (unsupported %v)", tc.q, got, tc.applied, res.Unsupported)
		}
		if len(res.Unsupported) == 0 {
			t.Errorf("%s: nothing named", tc.q)
		}
		if got := res.NothingApplied(); got != tc.nothing {
			t.Errorf("%s: NothingApplied = %v, want %v", tc.q, got, tc.nothing)
		}
	}
	res := Parse(`assignee != Zed`, fixedOpts())
	ResolveIdentity(&res, people, Identity{})
	if !Match(Issue{Key: "A-1"}, res.Filters) {
		t.Error("a dropped != still leaves out the unassigned")
	}
}

func TestIDsMatchLikeNames(t *testing.T) {
	it := Issue{Key: "A-1", Status: "Done", StatusID: "10018", Type: "Bug", TypeID: "10004", Priority: "High", PriorityID: "2"}
	for q, want := range map[string]bool{
		`status = 10018`: true, `status = done`: true, `status = 3`: false, `status != 10018`: false,
		`issuetype = 10004`: true, `issuetype != 10004`: false, `priority = 2`: true, `priority in (1, 3)`: false,
	} {
		if got := Match(it, Parse(q, fixedOpts()).Filters); got != want {
			t.Errorf("%s: %v, want %v", q, got, want)
		}
	}
}

func TestSecondSprintIncludeIsRefused(t *testing.T) {
	for _, q := range []string{
		`sprint in openSprints() AND sprint in futureSprints()`,
		`sprint is EMPTY AND sprint in openSprints()`,
	} {
		res := Parse(q, fixedOpts())
		if len(res.Filters.SprintState) != 0 || len(res.Applied) != 0 || !strings.Contains(strings.Join(res.Unsupported, " "), "intersection") {
			t.Errorf("%s: states %v applied %v unsupported %v", q, res.Filters.SprintState, res.Applied, res.Unsupported)
		}
	}
	// The id and the state are two questions about one sprint.
	res := Parse(`sprint in openSprints() AND sprint = 12`, fixedOpts())
	if len(res.Unsupported) != 0 || Match(Issue{SprintID: "12", SprintState: "closed"}, res.Filters) || !Match(Issue{SprintID: "12", SprintState: "active"}, res.Filters) {
		t.Errorf("open and 12: %+v %v", res.Filters, res.Unsupported)
	}
}

func TestTextClauseSaysWhatItSearched(t *testing.T) {
	if res := Parse(`text ~ retry`, fixedOpts()); len(res.Unsupported) != 0 {
		t.Errorf("text ~: unsupported %v", res.Unsupported)
	}
	for _, field := range []string{"summary", "description", "comment"} {
		res := Parse(field+` ~ retry`, fixedOpts())
		if res.Filters.Q != "retry" || len(res.Applied) != 1 || !strings.Contains(strings.Join(res.Unsupported, " "), field) {
			t.Errorf("%s ~: q %q applied %v unsupported %v", field, res.Filters.Q, res.Applied, res.Unsupported)
		}
	}
	if res := Parse(`created = "2026-12-25"`, fixedOpts()); !strings.Contains(strings.Join(res.Unsupported, " "), "whole day") {
		t.Errorf("created = day: unsupported %v", res.Unsupported)
	}
}

// Jira's priority DESC puts Highest first. gadak's rank is 1 for Highest, and
// a view's asc is by rank, so the direction turns round between the two. The
// view link leaves out only the web's own default, which is that order.
func TestOrderByMeansTheSameInAView(t *testing.T) {
	for _, tc := range []struct{ order, sort, dir, hash string }{
		{"ORDER BY priority DESC", "priority", "asc", "pj=A"},
		{"ORDER BY priority ASC", "priority", "desc", "d=desc&pj=A&s=priority"},
		{"ORDER BY updated DESC", "updated", "desc", "d=desc&pj=A&s=updated"},
		{"ORDER BY created DESC", "created", "desc", "d=desc&pj=A&s=created"},
		{"ORDER BY duedate ASC", "due", "asc", "d=asc&pj=A&s=due"},
	} {
		res := Parse("project = A "+tc.order, fixedOpts())
		if res.Display.Sort != tc.sort || res.Display.Dir != tc.dir {
			t.Errorf("%s: display %+v, want %s %s", tc.order, res.Display, tc.sort, tc.dir)
		}
		if res.JQL != "project = A "+tc.order {
			t.Errorf("%s: written back as %q", tc.order, res.JQL)
		}
		if h := Hash(res.Filters, res.Display); h != tc.hash {
			t.Errorf("%s: hash %q, want %q", tc.order, h, tc.hash)
		}
	}
}
