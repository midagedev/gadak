package jql

import (
	"regexp"
	"strings"
	"time"

	"github.com/midagedev/gadak/internal/calendar"
	"github.com/midagedev/gadak/internal/statuscat"
)

// EmitOpts controls how identity is written back (currentUser vs email/id).
type EmitOpts struct {
	Email     string
	AccountID string
}

var bareIdent = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// Emit writes the Jira-facing JQL for a Filter. gadak-only flags are listed
// in the second return (reopened, stale, …) so a round-trip cannot pretend
// they survived.
func Emit(f Filter, d Display, opts EmitOpts) (string, []string) {
	return emit(f, d, opts, calendar.Local())
}

func emit(f Filter, d Display, opts EmitOpts, zone calendar.Zone) (string, []string) {
	var parts []string
	var omitted []string

	if len(f.JiraProject) > 0 {
		parts = append(parts, inClause("project", f.JiraProject))
	}
	if len(f.JiraProjectNot) > 0 {
		parts = append(parts, notInClause("project", f.JiraProjectNot))
	}
	if len(f.Keys) > 0 {
		parts = append(parts, inClause("key", f.Keys))
	}
	if len(f.Parent) > 0 {
		parts = append(parts, inClause("parent", f.Parent))
	}
	if len(f.StatusCategory) > 0 {
		parts = append(parts, inClause("statusCategory", statusCategoryJiraAll(f.StatusCategory)))
	}
	if len(f.StatusCategoryNot) > 0 {
		parts = append(parts, notInClause("statusCategory", statusCategoryJiraAll(f.StatusCategoryNot)))
	}
	if len(f.Status) > 0 {
		parts = append(parts, inClause("status", f.Status))
	}
	if len(f.StatusNot) > 0 {
		parts = append(parts, notInClause("status", f.StatusNot))
	}
	if len(f.IssueType) > 0 {
		parts = append(parts, inClause("type", f.IssueType))
	}
	if len(f.IssueTypeNot) > 0 {
		parts = append(parts, notInClause("type", f.IssueTypeNot))
	}
	if f.Unassigned {
		parts = append(parts, "assignee is EMPTY")
	}
	if len(f.AssigneeEmail) > 0 {
		vals := make([]string, 0, len(f.AssigneeEmail))
		for _, e := range f.AssigneeEmail {
			if isConfiguredMe(e, opts) {
				vals = append(vals, "currentUser()")
			} else {
				vals = append(vals, quote(e))
			}
		}
		if len(vals) == 1 && vals[0] == "currentUser()" {
			parts = append(parts, "assignee = currentUser()")
		} else if len(vals) == 1 {
			parts = append(parts, "assignee = "+vals[0])
		} else {
			parts = append(parts, "assignee in ("+strings.Join(vals, ", ")+")")
		}
	}
	if len(f.AssigneeEmailNot) > 0 {
		// Excludes keep the currentUser() rewrite: "not mine" round-trips.
		vals := make([]string, 0, len(f.AssigneeEmailNot))
		for _, e := range f.AssigneeEmailNot {
			if isConfiguredMe(e, opts) {
				vals = append(vals, "currentUser()")
			} else {
				vals = append(vals, quote(e))
			}
		}
		parts = append(parts, orEmpty(f, AxisAssignee, "assignee", "assignee not in ("+strings.Join(vals, ", ")+")"))
	}
	if len(f.ReporterEmail) > 0 {
		parts = append(parts, inClause("reporter", f.ReporterEmail))
	}
	if len(f.ReporterEmailNot) > 0 {
		parts = append(parts, orEmpty(f, AxisReporter, "reporter", notInClause("reporter", f.ReporterEmailNot)))
	}
	if len(f.Labels) > 0 {
		parts = append(parts, inClause("labels", f.Labels))
	}
	if len(f.LabelsNot) > 0 {
		parts = append(parts, orEmpty(f, AxisLabels, "labels", notInClause("labels", f.LabelsNot)))
	}
	if len(f.Priority) > 0 {
		parts = append(parts, inClause("priority", f.Priority))
	}
	if len(f.PriorityNot) > 0 {
		parts = append(parts, orEmpty(f, AxisPriority, "priority", notInClause("priority", f.PriorityNot)))
	}
	if len(f.Components) > 0 {
		parts = append(parts, inClause("component", f.Components))
	}
	if len(f.ComponentsNot) > 0 {
		parts = append(parts, orEmpty(f, AxisComponents, "component", notInClause("component", f.ComponentsNot)))
	}
	if len(f.FixVersions) > 0 {
		parts = append(parts, inClause("fixVersion", f.FixVersions))
	}
	if len(f.FixVersionsNot) > 0 {
		parts = append(parts, orEmpty(f, AxisFixVersions, "fixVersion", notInClause("fixVersion", f.FixVersionsNot)))
	}
	if len(f.SprintIDs) > 0 {
		parts = append(parts, inClause("sprint", f.SprintIDs))
	}
	if len(f.SprintIDsNot) > 0 {
		parts = append(parts, orEmpty(f, AxisSprint, "sprint", notInClause("sprint", f.SprintIDsNot)))
	}
	if c := sprintStateClause(f.SprintState, false); c != "" {
		parts = append(parts, c)
	}
	if c := sprintStateClause(f.SprintStateNot, true); c != "" {
		if !hasFold(f.SprintStateNot, SprintStateNone) {
			c = orEmpty(f, AxisSprint, "sprint", c)
		}
		parts = append(parts, c)
	}
	parts = append(parts, notEmptyClauses(f)...)
	for _, r := range []struct {
		field    string
		from, to *string
	}{
		{"created", f.CreatedFrom, f.CreatedTo}, {"updated", f.UpdatedFrom, f.UpdatedTo},
		{"duedate", f.DueFrom, f.DueTo}, {"resolved", f.ResolvedFrom, f.ResolvedTo},
	} {
		clauses, exact := dateClause(r.field, r.from, r.to, zone)
		parts = append(parts, clauses...)
		if !exact {
			omitted = append(omitted, "seconds in "+r.field)
		}
	}
	if q := strings.TrimSpace(f.Q); q != "" {
		parts = append(parts, "text ~ "+quote(q))
	}

	if f.Reopened {
		omitted = append(omitted, "reopened")
	}
	if f.Stale {
		omitted = append(omitted, "stale")
	}
	// Mirror-only axes (include or exclude) have no JQL words — listed, never
	// silently dropped (GDK-438's completion contract, extended by GDK-771).
	if len(f.TeamGroup) > 0 || len(f.TeamGroupNot) > 0 {
		omitted = append(omitted, "team_group")
	}
	if len(f.Severity) > 0 || len(f.SeverityNot) > 0 {
		omitted = append(omitted, "severity")
	}
	if len(f.QARun) > 0 || len(f.QASuite) > 0 || len(f.QAImpact) > 0 ||
		len(f.QARunNot) > 0 || len(f.QASuiteNot) > 0 || len(f.QAImpactNot) > 0 {
		omitted = append(omitted, "qa")
	}
	if len(f.DeployState) > 0 || len(f.DeployStateNot) > 0 {
		omitted = append(omitted, "deploy")
	}
	if len(f.SourceProject) > 0 {
		omitted = append(omitted, "source_project")
	}
	if len(f.SourceProjectNot) > 0 {
		omitted = append(omitted, "source_project_not")
	}
	if len(f.Fields) > 0 {
		omitted = append(omitted, "custom fields")
	}

	jql := strings.Join(parts, " AND ")
	if d.Sort != "" {
		field := d.Sort
		switch d.Sort {
		case "updated", "created", "priority", "due":
			if d.Sort == "due" {
				field = "duedate"
			}
		default:
			// Four of the nine sort keys survive; the other five —
			// status_changed, started, reopen_count, relevance, keys — have
			// no Jira field to be, and this fell back to `updated` silently
			// (GDK-1862).
			//
			// A forced sort is a loss and belongs here with the rest. The
			// judgement the issue left open is whether order is part of a
			// view's identity to whoever opens the link, and it is: a view
			// named for its order is not that view under another one. "The
			// quietest first" opened newest-first is the same set and the
			// wrong list, which is the argument GDK-1992 settled on the
			// phone the same week — the delegation ledger came out
			// newest-first and the view's whole point was gone.
			//
			// Named by the key the view asked for, not by "sort": the
			// reader of the toast has to know *which* order was dropped to
			// know whether they care.
			omitted = append(omitted, "sort by "+d.Sort)
			field = "updated"
		}
		dir := d.Dir
		if d.Sort == "priority" && dir != "desc" {
			dir = "asc"
		}
		dir = viewDir(d.Sort, dir)
		if jql != "" {
			jql += " "
		}
		jql += "ORDER BY " + field + " " + strings.ToUpper(dir)
	}
	return jql, omitted
}

func isConfiguredMe(v string, opts EmitOpts) bool {
	if opts.AccountID != "" && strings.EqualFold(v, opts.AccountID) {
		return true
	}
	if opts.Email != "" && strings.EqualFold(v, opts.Email) {
		return true
	}
	return false
}

func statusCategoryJiraAll(cats []string) []string {
	names := make([]string, len(cats))
	for i, c := range cats {
		names[i] = statusCategoryJira(c)
	}
	return names
}

func statusCategoryJira(cat string) string {
	mapped := strings.ToLower(cat)
	if c, ok := statuscat.KnownCategory(mapped); ok {
		mapped = c
	}
	switch mapped {
	case "new":
		return "To Do"
	case "inprogress":
		return "In Progress"
	case "done":
		return "Done"
	default:
		return cat
	}
}

func inClause(field string, values []string) string {
	if len(values) == 1 {
		return field + " = " + quote(values[0])
	}
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = quote(v)
	}
	return field + " in (" + strings.Join(quoted, ", ") + ")"
}

func notInClause(field string, values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = quote(v)
	}
	return field + " not in (" + strings.Join(quoted, ", ") + ")"
}

// orEmpty writes an exclusion with the meaning the filter has: JQL's own leaves
// out the issues whose field is empty, an exclude chip keeps them.
func orEmpty(f Filter, axis, field, clause string) string {
	if hasFold(f.NotEmpty, axis) {
		return clause
	}
	return "(" + clause + " OR " + field + " is EMPTY)"
}

// notEmptyClauses writes the NotEmpty axes that no exclusion already implies.
func notEmptyClauses(f Filter) []string {
	var out []string
	for _, a := range []struct {
		axis, field string
		excluded    int
	}{
		{AxisAssignee, "assignee", len(f.AssigneeEmailNot)},
		{AxisReporter, "reporter", len(f.ReporterEmailNot)},
		{AxisPriority, "priority", len(f.PriorityNot)},
		{AxisLabels, "labels", len(f.LabelsNot)},
		{AxisComponents, "component", len(f.ComponentsNot)},
		{AxisFixVersions, "fixVersion", len(f.FixVersionsNot)},
		{AxisSprint, "sprint", len(f.SprintIDsNot) + len(f.SprintStateNot)},
	} {
		if a.excluded == 0 && hasFold(f.NotEmpty, a.axis) {
			out = append(out, a.field+" is not EMPTY")
		}
	}
	return out
}

func hasFold(list []string, want string) bool {
	for _, v := range list {
		if strings.EqualFold(strings.TrimSpace(v), want) {
			return true
		}
	}
	return false
}

// dateClause writes an inclusive range. JQL reads a bare day as its midnight,
// so the last day of a range ends before the next one; due dates are days on
// both sides. JQL has no seconds: a finer bound widens to its minute, and
// exact is false.
func dateClause(field string, from, to *string, zone calendar.Zone) (out []string, exact bool) {
	exact = true
	if from != nil && *from != "" {
		op, at := " >= ", *from
		if t, ok := calendar.FirstMoment(*from, zone); ok && len(*from) > 10 {
			t = t.In(zone.Location())
			minute := t.Truncate(time.Minute)
			switch t.Sub(minute) {
			case 0:
			case time.Millisecond:
				op = " > "
			default:
				exact = false
			}
			at = minute.Format("2006-01-02 15:04")
		}
		out = append(out, field+op+quote(at))
	}
	if to == nil || *to == "" {
		return out, exact
	}
	t, ok := calendar.LastMoment(*to, zone)
	if field == "duedate" || !ok {
		return append(out, field+" <= "+quote(*to)), exact
	}
	t = t.In(zone.Location())
	minute := t.Truncate(time.Minute)
	op, layout := " < ", "2006-01-02 15:04"
	switch t.Sub(minute) {
	case 0:
		op = " <= "
	case time.Minute - time.Millisecond:
		minute = minute.Add(time.Minute)
	default:
		minute, exact = minute.Add(time.Minute), false
	}
	if len(*to) == 10 {
		layout = "2006-01-02"
	}
	return append(out, field+op+quote(minute.Format(layout))), exact
}

// quoteEscape escapes both JQL string metacharacters in one pass. The
// backslash must be escaped too, or lexString eats it on re-parse: `C:\path`
// emitted as "C:\path" round-trips as `C:path` (GDK-1234 D3).
var quoteEscape = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

func quote(s string) string {
	if s == "currentUser()" {
		return s
	}
	if bareIdent.MatchString(s) && !isReserved(s) {
		return s
	}
	return `"` + quoteEscape.Replace(s) + `"`
}

func isReserved(s string) bool {
	switch strings.ToLower(s) {
	case "and", "or", "not", "in", "is", "empty", "order", "by", "asc", "desc":
		return true
	}
	return false
}

// sprintStateClause maps the mirror's sprint states onto JQL's sprint
// functions. openSprints() is active only — measured on Jira 11.3.11 with
// one active and one future sprint: openSprints() returned the active one's
// issue and futureSprints() the other's (GDK-1216). Emitting openSprints()
// for every value, as this did, meant a `closed` filter asked for exactly
// the opposite set. A value with no function is refused by emitting nothing
// rather than by guessing.
func sprintStateClause(states []string, negate bool) string {
	fn := map[string]string{
		"active": "openSprints()",
		"future": "futureSprints()",
		"closed": "closedSprints()",
	}
	in, empty, join := "sprint in ", "sprint is EMPTY", " OR "
	if negate {
		in, empty, join = "sprint not in ", "sprint is not EMPTY", " AND "
	}
	seen := map[string]bool{}
	var clauses, excluded []string
	for _, st := range states {
		st = strings.ToLower(strings.TrimSpace(st))
		if st == SprintStateNone {
			// The backlog: no sprint at all (GDK-1656).
			if !seen[st] {
				seen[st] = true
				clauses = append(clauses, empty)
			}
			continue
		}
		f, ok := fn[st]
		if !ok || seen[f] {
			continue
		}
		seen[f] = true
		if negate {
			excluded = append(excluded, f)
			continue
		}
		clauses = append(clauses, in+f)
	}
	switch len(excluded) {
	case 0:
	case 1:
		clauses = append(clauses, in+excluded[0])
	default:
		clauses = append(clauses, in+"("+strings.Join(excluded, ", ")+")")
	}
	switch len(clauses) {
	case 0:
		return ""
	case 1:
		return clauses[0]
	default:
		return "(" + strings.Join(clauses, join) + ")"
	}
}
