package jql

import (
	"strings"

	"github.com/midagedev/gadak/internal/calendar"
	"github.com/midagedev/gadak/internal/statuscat"
)

// Match reports whether an issue satisfies the Filter. Semantics match the
// web UI: AND across fields, OR within a field. Instants use the process
// local calendar (same default as the web owner).
//
// Q is not answered here: an Issue carries no title, description or comments.
// store.IssueLitesMatching resolves it through the full-text index.
func Match(it Issue, f Filter) bool {
	return matchIn(it, f, calendar.Local())
}

// matchIn is Match with an explicit calendar zone. Tests pin Asia/Seoul.
func matchIn(it Issue, f Filter, z calendar.Zone) bool {
	if len(f.JiraProject) > 0 && !containsFold(f.JiraProject, it.Project) {
		return false
	}
	if len(f.JiraProjectNot) > 0 && containsFold(f.JiraProjectNot, it.Project) {
		return false
	}
	if len(f.Keys) > 0 && !containsFold(f.Keys, it.Key) {
		return false
	}
	if len(f.Parent) > 0 && !containsFold(f.Parent, it.ParentKey) {
		return false
	}
	// Negation twins (GDK-771): include narrows first, exclude subtracts —
	// exclude wins on overlap. Only the JQL-reachable axes appear here; the
	// mirror-only twins (team_group/severity/qa/deploy) cannot come out of
	// Compile, and Issue does not carry those fields.
	if len(f.StatusCategory) > 0 && !containsFold(f.StatusCategory, effectiveCategory(it.StatusCategory)) {
		return false
	}
	if len(f.StatusCategoryNot) > 0 && containsFold(f.StatusCategoryNot, effectiveCategory(it.StatusCategory)) {
		return false
	}
	if len(f.Status) > 0 && !idOrName(f.Status, it.StatusID, it.Status) {
		return false
	}
	if len(f.StatusNot) > 0 && idOrName(f.StatusNot, it.StatusID, it.Status) {
		return false
	}
	if f.Unassigned && hasAssignee(it) {
		return false
	}
	if len(f.AssigneeEmail) > 0 && !matchPerson(f.AssigneeEmail, it.AssigneeEmail, it.Assignee, it.AssigneeID) {
		return false
	}
	if len(f.AssigneeEmailNot) > 0 && matchPerson(f.AssigneeEmailNot, it.AssigneeEmail, it.Assignee, it.AssigneeID) {
		return false
	}
	if len(f.ReporterEmail) > 0 && !matchPerson(f.ReporterEmail, it.ReporterEmail, it.Reporter, it.ReporterID) {
		return false
	}
	if len(f.ReporterEmailNot) > 0 && matchPerson(f.ReporterEmailNot, it.ReporterEmail, it.Reporter, it.ReporterID) {
		return false
	}
	if len(f.IssueType) > 0 && !idOrName(f.IssueType, it.TypeID, it.Type) {
		return false
	}
	if len(f.IssueTypeNot) > 0 && idOrName(f.IssueTypeNot, it.TypeID, it.Type) {
		return false
	}
	if len(f.Priority) > 0 && !idOrName(f.Priority, it.PriorityID, it.Priority) {
		return false
	}
	if len(f.PriorityNot) > 0 && idOrName(f.PriorityNot, it.PriorityID, it.Priority) {
		return false
	}
	if len(f.Labels) > 0 && !anyContains(f.Labels, it.Labels) {
		return false
	}
	if len(f.LabelsNot) > 0 && anyContains(f.LabelsNot, it.Labels) {
		return false
	}
	if len(f.Components) > 0 && !anyContains(f.Components, it.Components) {
		return false
	}
	if len(f.ComponentsNot) > 0 && anyContains(f.ComponentsNot, it.Components) {
		return false
	}
	if len(f.FixVersions) > 0 && !anyContains(f.FixVersions, it.FixVersions) {
		return false
	}
	if len(f.FixVersionsNot) > 0 && anyContains(f.FixVersionsNot, it.FixVersions) {
		return false
	}
	if len(f.SprintIDs) > 0 && !containsFold(f.SprintIDs, it.SprintID) {
		return false
	}
	if len(f.SprintIDsNot) > 0 && containsFold(f.SprintIDsNot, it.SprintID) {
		return false
	}
	if len(f.SprintState) > 0 && !matchesSprintState(f.SprintState, it.SprintState) {
		return false
	}
	if len(f.SprintStateNot) > 0 && matchesSprintState(f.SprintStateNot, it.SprintState) {
		return false
	}
	if (f.CreatedFrom != nil || f.CreatedTo != nil) && !inRange(it.CreatedAt, calendar.Instant, f.CreatedFrom, f.CreatedTo, z) {
		return false
	}
	if (f.UpdatedFrom != nil || f.UpdatedTo != nil) && !inRange(it.UpdatedAt, calendar.Instant, f.UpdatedFrom, f.UpdatedTo, z) {
		return false
	}
	if (f.DueFrom != nil || f.DueTo != nil) && !inRange(it.Duedate, calendar.Date, f.DueFrom, f.DueTo, z) {
		return false
	}
	if (f.ResolvedFrom != nil || f.ResolvedTo != nil) && !inRange(it.ResolvedAt, calendar.Instant, f.ResolvedFrom, f.ResolvedTo, z) {
		return false
	}
	for _, axis := range f.NotEmpty {
		if !hasValue(it, axis) {
			return false
		}
	}
	return true
}

// The axes NotEmpty can name, spelled as in the web's not_empty list.
const (
	AxisAssignee    = "assignee"
	AxisReporter    = "reporter"
	AxisPriority    = "priority"
	AxisLabels      = "labels"
	AxisComponents  = "components"
	AxisFixVersions = "fix_versions"
	AxisSprint      = "sprint"
)

func hasValue(it Issue, axis string) bool {
	switch axis {
	case AxisAssignee:
		return hasAssignee(it)
	case AxisReporter:
		return anyText(it.ReporterID, it.ReporterEmail, it.Reporter)
	case AxisPriority:
		return anyText(it.PriorityID, it.Priority)
	case AxisLabels:
		return len(it.Labels) > 0
	case AxisComponents:
		return len(it.Components) > 0
	case AxisFixVersions:
		return len(it.FixVersions) > 0
	case AxisSprint:
		return anyText(it.SprintID, it.SprintState)
	}
	return false
}

func anyText(values ...string) bool {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

func effectiveCategory(sc string) string {
	s := strings.ToLower(strings.TrimSpace(sc))
	if cat, ok := statuscat.KnownCategory(s); ok {
		return cat
	}
	return s
}

func hasAssignee(it Issue) bool {
	return anyText(it.AssigneeID, it.AssigneeEmail, it.Assignee)
}

func matchPerson(want []string, email, name, id string) bool {
	for _, w := range want {
		if strings.EqualFold(w, "currentUser()") {
			continue
		}
		if eqFold(w, email) || eqFold(w, name) || eqFold(w, id) {
			return true
		}
	}
	return false
}

func inRange(iso string, kind calendar.Kind, from, to *string, z calendar.Zone) bool {
	return calendar.InRange(iso, kind, derefRange(from), derefRange(to), z)
}

func derefRange(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func idOrName(want []string, id, name string) bool {
	return (id != "" && containsFold(want, id)) || containsFold(want, name)
}

func containsFold(have []string, want string) bool {
	for _, h := range have {
		if eqFold(h, want) {
			return true
		}
	}
	return false
}

func anyContains(selected, values []string) bool {
	for _, v := range values {
		if containsFold(selected, v) {
			return true
		}
	}
	return false
}

func eqFold(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// SprintStateNone is the sprint_state value that selects issues in no sprint
// at all — the backlog. It is a filter vocabulary word, not a stored state:
// the row's column is empty there, and JQL spells it `sprint is EMPTY`
// (GDK-1656, the board's backlog scope).
const SprintStateNone = "none"

func matchesSprintState(want []string, got string) bool {
	if got == "" {
		return containsFold(want, SprintStateNone)
	}
	return containsFold(want, got)
}
