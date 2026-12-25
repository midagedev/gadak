package store

// The jql binding: the three conversions every JQL surface — `gadak search
// --jql`, JQL dashboard datasources, the server's parse endpoint, and views
// — needs between mirror rows and jql's neutral shapes. One owner since
// GDK-1574: before the promotion, four copies of the actor conversion and
// two each of the lite mapping and the ORDER BY sort lived across
// cmd/gadak, internal/server, and internal/dashboards, and the CLI's lite
// mapping dropped ReporterID while its dashboard sibling carried it — the
// drift shipped as GDK-1564 (`reporter = …` answered 0 rows) with the jql
// suite green the whole time, because jql.Match itself was correct.
//
// Import direction is store→jql on purpose. internal/jql stays a leaf —
// its package doc promises it does not import the store, write SQL, or
// talk to Jira — so this file may depend on jql, and jql never depends on
// the store. tools/check-store-deps.sh keeps the other firewall (no
// internal/jira, no internal/atlhttp, no net/http) intact on both graphs.

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/midagedev/gadak/internal/jql"
)

// ActorPeople turns the narrow actor projection (QueryActorPeople) into
// the roster jql.ResolveIdentity matches assignee/reporter tokens against.
// Single owner since GDK-1574; a surface that needs the roster calls this,
// it does not re-copy the six-field loop.
func ActorPeople(people []ActorPerson) []jql.Person {
	issues := make([]jql.Issue, len(people))
	for i, p := range people {
		issues[i] = jql.Issue{
			Assignee:      p.AssigneeName,
			AssigneeEmail: p.AssigneeEmail,
			AssigneeID:    p.AssigneeID,
			Reporter:      p.ReporterName,
			ReporterEmail: p.ReporterEmail,
			ReporterID:    p.ReporterID,
		}
	}
	return jql.PeopleFromIssues(issues)
}

// ResolveJQL settles what only the mirror can: names become account ids, and
// a project that no issue here belongs to is named. Every surface that runs a
// parsed query, or makes a view of one, calls this first.
func (db *DB) ResolveJQL(ctx context.Context, res *jql.Result, me jql.Identity) error {
	people, err := db.QueryActorPeople(ctx)
	if err != nil {
		return err
	}
	jql.ResolveIdentity(res, ActorPeople(people), me)
	asked := append(append([]string{}, res.Filters.JiraProject...), res.Filters.JiraProjectNot...)
	if len(asked) == 0 {
		return nil
	}
	known := map[string]bool{}
	if err := each(ctx, db.sql, `SELECT DISTINCT project_key FROM issues_raw WHERE project_key IS NOT NULL`, func(rows *sql.Rows) error {
		var key string
		err := rows.Scan(&key)
		known[strings.ToLower(key)] = true
		return err
	}); err != nil {
		return err
	}
	for _, p := range asked {
		if !known[strings.ToLower(p)] {
			res.Unsupported = append(res.Unsupported, "project = "+p+" (no issue in the mirror has this project key; a project is known by its key, not its name)")
		}
	}
	return nil
}

// LiteToIssue maps a mirror row onto jql's neutral match shape. Every
// IssueLite column jql.Match can key on must cross here — the field table
// in jqlbind_test.go fails by name if one goes missing again (GDK-1564
// was exactly such a hole, in the CLI copy of this mapping).
func LiteToIssue(l IssueLite) jql.Issue {
	return jql.Issue{
		Key:            l.IssueKey,
		ParentKey:      derefStr(l.ParentKey),
		Project:        l.ProjectKey,
		Status:         l.Status,
		StatusID:       l.StatusID,
		StatusCategory: l.StatusCategory,
		Type:           l.IssueType,
		TypeID:         l.IssueTypeID,
		Priority:       derefStr(l.Priority),
		PriorityID:     l.PriorityID,
		Assignee:       derefStr(l.Assignee),
		AssigneeEmail:  derefStr(l.AssigneeEmail),
		AssigneeID:     derefStr(l.AssigneeID),
		Reporter:       derefStr(l.Reporter),
		ReporterEmail:  derefStr(l.ReporterEmail),
		ReporterID:     derefStr(l.ReporterID),
		Labels:         l.Labels,
		Components:     l.Components,
		FixVersions:    l.FixVersions,
		CreatedAt:      derefStr(l.CreatedAt),
		UpdatedAt:      derefStr(l.UpdatedAt),
		Duedate:        derefStr(l.Duedate),
		ResolvedAt:     derefStr(l.ResolvedAt),
		SprintID:       sprintIDString(l.SprintID),
		SprintState:    derefStr(l.SprintState),
	}
}

// SortDisplay applies the parsed ORDER BY to matched rows, as the web sorts the
// same view (web/src/lib/issue-sort.ts): priority and due put rows without a
// value last in either direction and break ties on updated_at, newest first.
// The ordering contract "a JQL dashboard and `gadak search --jql` list the
// same order" is gated by TestSearchJQLOrdersLikeDashboardJQL in cmd/gadak —
// this function is the one sort both surfaces ride.
func SortDisplay(list []IssueLite, d jql.Display) {
	asc := d.Dir == "asc"
	less := func(a, b string) bool {
		if asc {
			return a < b
		}
		return a > b
	}
	newer := func(a, b IssueLite) bool { return derefStr(a.UpdatedAt) > derefStr(b.UpdatedAt) }
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		switch d.Sort {
		case "created":
			return less(derefStr(a.CreatedAt), derefStr(b.CreatedAt))
		case "due":
			ad, bd := derefStr(a.Duedate), derefStr(b.Duedate)
			if ad == bd {
				return newer(a, b)
			}
			if ad == "" || bd == "" {
				return bd == ""
			}
			return less(ad, bd)
		case "priority":
			if a.PriorityRank == b.PriorityRank {
				return newer(a, b)
			}
			if a.PriorityRank == 0 || b.PriorityRank == 0 {
				return b.PriorityRank == 0
			}
			return (a.PriorityRank < b.PriorityRank) == (d.Dir != "desc")
		default:
			return less(derefStr(a.UpdatedAt), derefStr(b.UpdatedAt))
		}
	})
}

func sprintIDString(id *int64) string {
	if id == nil {
		return ""
	}
	return fmt.Sprintf("%d", *id)
}
