package jql

import (
	"strconv"
	"strings"
	"time"

	"github.com/midagedev/gadak/internal/calendar"
	"github.com/midagedev/gadak/internal/statuscat"
)

// Parse turns a JQL string or a Jira navigator URL into a Filter. Unsupported
// clauses are listed; they are not applied.
func Parse(input string, opts Opts) Result {
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	ex := Extract(input)
	res := Result{Input: strings.TrimSpace(input), Filters: EmptyFilter()}
	if strings.TrimSpace(input) == "" {
		res.Error = ErrEmpty
		res.Message = "empty query"
		return res
	}
	if ex.FilterID != "" && ex.JQL == "" {
		res.Error = ErrFilterID
		res.Message = "saved filter ids are not in the mirror — open the filter in Jira and copy the JQL"
		return res
	}
	jql := ex.JQL
	if jql == "" && ex.IsURL {
		res.Error = ErrNotJQL
		res.Message = "URL has no jql= parameter"
		return res
	}
	if jql == "" {
		jql = strings.TrimSpace(input)
	}
	res.JQL = jql

	n, orders, err := parse(jql)
	if err != nil {
		res.Error = ErrParse
		res.Message = err.Error()
		return res
	}
	if n == nil {
		res.Error = ErrParse
		res.Message = "empty query"
		return res
	}

	c := &compiler{opts: opts, f: EmptyFilter(), seenIncludeAND: map[string]bool{}}
	c.compileTop(n)
	c.applyOrder(orders)
	res.Filters = c.f
	res.Display = c.d
	res.Applied = c.applied
	res.Unsupported = c.unsupported
	if c.keyCount > MaxKeys {
		res.Error = ErrTooManyKeys
		res.Message = KeyLimitMessage(c.keyCount)
		return res
	}
	res.statedNotEmpty = c.statedNotEmpty
	res.JQL, res.Omitted = emit(c.f, c.d, EmitOpts{Email: opts.Email, AccountID: opts.AccountID}, c.zone())
	return res
}

type compiler struct {
	opts           Opts
	f              Filter
	d              Display
	applied        []string
	unsupported    []string
	seenIncludeAND map[string]bool // axes with one applied include (= / IN)
	keyCount       int             // set when Keys exceeds MaxKeys
	statedNotEmpty []string        // axes with an IS NOT EMPTY of their own
}

func (c *compiler) zone() calendar.Zone { return calendar.In(c.opts.Now.Location()) }

func (c *compiler) skip(clause string) {
	if clause == "" {
		return
	}
	for _, u := range c.unsupported {
		if u == clause {
			return
		}
	}
	c.unsupported = append(c.unsupported, clause)
}

func (c *compiler) mark(name string) {
	for _, a := range c.applied {
		if a == name {
			return
		}
	}
	c.applied = append(c.applied, name)
}

func (c *compiler) compileTop(n *node) {
	for _, term := range flattenAnd(n) {
		c.compileTerm(term)
	}
}

func flattenAnd(n *node) []*node {
	if n == nil {
		return nil
	}
	if n.kind == nAnd {
		return append(flattenAnd(n.left), flattenAnd(n.right)...)
	}
	return []*node{n}
}

func flattenOr(n *node) []*node {
	if n == nil {
		return nil
	}
	if n.kind == nOr {
		return append(flattenOr(n.left), flattenOr(n.right)...)
	}
	return []*node{n}
}

func (c *compiler) compileTerm(n *node) {
	if n == nil {
		return
	}
	switch n.kind {
	case nNot:
		c.skip("NOT " + termRender(n.left) + " (negation is not in the subset)")
	case nOr:
		c.compileOr(n)
	case nClause:
		c.compileClause(n.clause)
	case nAnd:
		// Should have been flattened.
		c.compileTop(n)
	}
}

func termRender(n *node) string {
	if n == nil {
		return ""
	}
	switch n.kind {
	case nClause:
		return n.clause.render()
	case nNot:
		return "NOT " + termRender(n.left)
	case nAnd:
		return "(" + termRender(n.left) + " AND " + termRender(n.right) + ")"
	case nOr:
		return "(" + termRender(n.left) + " OR " + termRender(n.right) + ")"
	default:
		return ""
	}
}

func (c *compiler) compileOr(n *node) {
	parts := flattenOr(n)
	var field string
	var clauses []*clause
	for _, p := range parts {
		if p.kind != nClause {
			c.skip(termRender(n) + " (OR across different fields is not a gadak filter)")
			return
		}
		f := canonicalField(p.clause.field)
		if field == "" {
			field = f
		} else if f != field {
			c.skip(termRender(n) + " (OR across different fields is not a gadak filter)")
			return
		}
		clauses = append(clauses, p.clause)
	}
	if c.exclusionOrEmpty(field, clauses) {
		return
	}
	if field == "text" {
		// Joining the values would ask for all the words, not any (GDK-1234 D5).
		c.skip(termRender(n) + " (OR of text clauses is not a gadak filter)")
		return
	}
	// Same field: collapse to IN, unless an op we cannot fold.
	var values []value
	for _, cl := range clauses {
		switch cl.op {
		case opEq, opIn:
			values = append(values, cl.values...)
		default:
			c.skip(termRender(n))
			return
		}
	}
	c.compileClause(&clause{field: field, op: opIn, values: values, raw: termRender(n)})
}

// exclusionOrEmpty reads `labels != a OR labels is EMPTY`, how JQL says what
// an exclude chip means and how Emit writes one.
func (c *compiler) exclusionOrEmpty(field string, clauses []*clause) bool {
	if len(clauses) != 2 {
		return false
	}
	excl, empty := clauses[0], clauses[1]
	if excl.op == opIsEmpty {
		excl, empty = empty, excl
	}
	if empty.op != opIsEmpty || (excl.op != opNotIn && excl.op != opNeq) {
		return false
	}
	switch field {
	case "assignee", "reporter", "labels", "priority", "component", "fixversion", "sprint":
	default:
		return false
	}
	had := append([]string{}, c.f.NotEmpty...)
	c.compileClause(excl)
	c.f.NotEmpty = had
	return true
}

func canonicalField(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	s = strings.ReplaceAll(s, " ", "")
	switch s {
	case "project", "projectkey":
		return "project"
	case "status":
		return "status"
	case "statuscategory", "statuscategoryid":
		return "statuscategory"
	case "assignee":
		return "assignee"
	case "reporter":
		return "reporter"
	case "label", "labels":
		return "labels"
	case "priority":
		return "priority"
	case "issuetype", "type":
		return "type"
	case "component", "components":
		return "component"
	case "fixversion", "fixversions":
		return "fixversion"
	case "created", "createddate":
		return "created"
	case "updated", "updateddate":
		return "updated"
	case "due", "duedate":
		return "duedate"
	case "resolved", "resolutiondate", "resolveddate":
		return "resolved"
	case "text", "summary", "description", "comment":
		return "text"
	case "key", "issuekey", "issue":
		return "key"
	case "parent":
		return "parent"
	case "sprint":
		return "sprint"
	case "resolution":
		return "resolution"
	default:
		return s
	}
}

func (c *compiler) compileClause(cl *clause) {
	if cl == nil {
		return
	}
	field := canonicalField(cl.field)
	switch field {
	case "project":
		if c.notInto("project", cl, &c.f.JiraProjectNot) {
			return
		}
		c.eqOrIn("project", cl, &c.f.JiraProject)
	case "status":
		if c.notInto("status", cl, &c.f.StatusNot) {
			return
		}
		c.eqOrIn("status", cl, &c.f.Status)
	case "statuscategory":
		c.compileStatusCategory(cl)
	case "assignee":
		c.compileAssignee(cl)
	case "reporter":
		c.compileReporter(cl)
	case "labels":
		if c.nullable("labels", AxisLabels, cl, &c.f.LabelsNot) {
			return
		}
		c.multiValued("labels", cl, &c.f.Labels)
	case "priority":
		if c.nullable("priority", AxisPriority, cl, &c.f.PriorityNot) {
			return
		}
		c.eqOrIn("priority", cl, &c.f.Priority)
	case "type":
		if c.notInto("type", cl, &c.f.IssueTypeNot) {
			return
		}
		c.eqOrIn("type", cl, &c.f.IssueType)
	case "component":
		if c.nullable("component", AxisComponents, cl, &c.f.ComponentsNot) {
			return
		}
		c.multiValued("component", cl, &c.f.Components)
	case "fixversion":
		if c.nullable("fixVersion", AxisFixVersions, cl, &c.f.FixVersionsNot) {
			return
		}
		c.multiValued("fixVersion", cl, &c.f.FixVersions)
	case "created":
		c.compileDate("created", cl, &c.f.CreatedFrom, &c.f.CreatedTo)
	case "updated":
		c.compileDate("updated", cl, &c.f.UpdatedFrom, &c.f.UpdatedTo)
	case "duedate":
		c.compileDate("duedate", cl, &c.f.DueFrom, &c.f.DueTo)
	case "resolved":
		c.compileDate("resolved", cl, &c.f.ResolvedFrom, &c.f.ResolvedTo)
	case "text":
		c.compileText(cl)
	case "key":
		c.compileKey(cl)
	case "parent":
		c.compileParent(cl)
	case "sprint":
		c.compileSprint(cl)
	case "resolution":
		c.compileResolution(cl)
	default:
		c.skip(cl.render() + " (not in the subset)")
	}
}

// refuseSecondInclude is the loud refusal for a second AND-ed include
// (= or IN) on an axis whose in-memory filter is has-any. In Jira that is
// an intersection (usually zero rows); merging the lists would silently
// widen it into a union (GDK-1234 D1).
func (c *compiler) refuseSecondInclude(name string, dest *[]string) {
	c.skip(name + " = / in … AND " + name + " = / in … (AND of two includes is an intersection, not a union)")
	*dest = nil
	c.unmark(name)
}

func (c *compiler) eqOrIn(name string, cl *clause, dest *[]string) {
	switch cl.op {
	case opEq, opIn:
		if c.seenIncludeAND[name] {
			c.refuseSecondInclude(name, dest)
			return
		}
		vs := c.plainValues(cl)
		if vs == nil {
			return
		}
		c.seenIncludeAND[name] = true
		*dest = mergeUnique(*dest, vs)
		c.mark(name)
	default:
		c.skip(cl.render() + " (only = and IN)")
	}
}

func (c *compiler) multiValued(name string, cl *clause, dest *[]string) {
	switch cl.op {
	case opEq, opIn:
		if c.seenIncludeAND[name] {
			// A second AND-ed include on a multi-valued field means "has
			// all of them" whatever the operator pair (= with =, = with
			// IN, IN with IN), which ViewFilters cannot express. Drop the
			// field rather than silently OR (GDK-1234 D1).
			c.skip(name + " = / in … AND " + name + " = / in … (has-all is not a gadak filter)")
			*dest = nil
			c.unmark(name)
			return
		}
		vs := c.plainValues(cl)
		if vs == nil {
			return
		}
		c.seenIncludeAND[name] = true
		*dest = mergeUnique(*dest, vs)
		c.mark(name)
	default:
		c.skip(cl.render() + " (only = and IN)")
	}
}

// notInto consumes an exclusion clause (NOT IN or !=) into dest and reports
// whether it did. False means the clause is not an exclusion — the caller's
// include path decides. GDK-771: every multi axis has a negation twin.
func (c *compiler) notInto(name string, cl *clause, dest *[]string) bool {
	if cl.op != opNotIn && cl.op != opNeq {
		return false
	}
	vs := c.plainValues(cl)
	if vs == nil {
		return true // refused inside plainValues (already skipped)
	}
	*dest = mergeUnique(*dest, vs)
	c.mark(name)
	return true
}

// nullable is notInto for a field that can be empty, and its IS NOT EMPTY.
// JQL's exclusions leave out the issues whose field is empty; an exclude chip
// keeps them, so the difference is recorded in NotEmpty.
func (c *compiler) nullable(name, axis string, cl *clause, dest *[]string) bool {
	if cl.op == opIsNotEmpty {
		c.f.NotEmpty = mergeUnique(c.f.NotEmpty, []string{axis})
		c.statedNotEmpty = mergeUnique(c.statedNotEmpty, []string{axis})
		c.mark(name)
		return true
	}
	before := len(*dest)
	if !c.notInto(name, cl, dest) {
		return false
	}
	if len(*dest) > before {
		c.f.NotEmpty = mergeUnique(c.f.NotEmpty, []string{axis})
	}
	return true
}

func (c *compiler) unmark(name string) {
	out := c.applied[:0]
	for _, a := range c.applied {
		if a != name {
			out = append(out, a)
		}
	}
	c.applied = out
}

func (c *compiler) plainValues(cl *clause) []string {
	var out []string
	for _, v := range cl.values {
		if v.kind == valFunc {
			if strings.EqualFold(v.funcName, "currentUser") {
				out = append(out, "currentUser()")
				continue
			}
			c.skip(cl.render() + " (function " + v.funcName + " is not in the subset)")
			return nil
		}
		s := strings.TrimSpace(v.raw)
		if s == "" {
			continue
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		// Every value was empty (or the IN list was). Refusing out loud
		// beats letting the clause vanish from Applied and Unsupported
		// alike (GDK-1234 D4).
		c.skip(cl.render() + " (empty value)")
		return nil
	}
	return out
}

func (c *compiler) compileStatusCategory(cl *clause) {
	neg := cl.op == opNotIn || cl.op == opNeq
	if !neg && cl.op != opEq && cl.op != opIn {
		c.skip(cl.render() + " (only =, !=, IN, NOT IN)")
		return
	}
	var cats []string
	for _, v := range cl.values {
		mapped, ok := mapStatusCategory(v.raw)
		if !ok {
			c.skip(cl.render() + " (unknown statusCategory)")
			return
		}
		cats = append(cats, mapped)
	}
	if len(cats) == 0 {
		// Same rule as plainValues: an all-empty value list is refused,
		// not vanished (GDK-1234 D4).
		c.skip(cl.render() + " (empty value)")
		return
	}
	if neg {
		c.f.StatusCategoryNot = mergeUnique(c.f.StatusCategoryNot, cats)
		c.mark("statusCategory")
		return
	}
	if !c.narrowStatusCategory(cl, cats) {
		return
	}
	c.mark("statusCategory")
}

// narrowStatusCategory applies an include set to the shared StatusCategory
// axis — statusCategory clauses and resolution is [NOT] EMPTY both land
// here. The AND of two include sets is an intersection in Jira, never a
// union: statusCategory = Done AND resolution is EMPTY is zero rows, not
// every row. An empty intersection has no honest filter form (an empty
// StatusCategory means unconstrained), so the clause is refused out loud
// and the prior constraint stays (GDK-1234 D2).
func (c *compiler) narrowStatusCategory(cl *clause, cats []string) bool {
	if len(c.f.StatusCategory) == 0 {
		c.f.StatusCategory = mergeUnique(c.f.StatusCategory, cats)
		return true
	}
	var kept []string
	for _, have := range c.f.StatusCategory {
		for _, want := range cats {
			if strings.EqualFold(strings.TrimSpace(have), strings.TrimSpace(want)) {
				kept = append(kept, have)
				break
			}
		}
	}
	if len(kept) == 0 {
		c.skip(cl.render() + " (contradicts the other statusCategory or resolution constraint — zero rows)")
		return false
	}
	c.f.StatusCategory = kept
	return true
}

func mapStatusCategory(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, " ", "")
	switch s {
	case "todo", "2":
		return "new", true
	case "4":
		return "inprogress", true
	case "3":
		return "done", true
	}
	return statuscat.KnownCategory(s)
}

func (c *compiler) compileAssignee(cl *clause) {
	if cl.op == opIsEmpty {
		c.f.Unassigned = true
		c.mark("assignee")
		return
	}
	c.compilePerson(cl, "assignee", AxisAssignee, &c.f.AssigneeEmail, &c.f.AssigneeEmailNot)
}

func (c *compiler) compileReporter(cl *clause) {
	c.compilePerson(cl, "reporter", AxisReporter, &c.f.ReporterEmail, &c.f.ReporterEmailNot)
}

func (c *compiler) compilePerson(cl *clause, name, axis string, inc, exc *[]string) {
	if c.nullable(name, axis, cl, exc) {
		return
	}
	if cl.op != opEq && cl.op != opIn {
		c.skip(cl.render() + " (only =, !=, IN, NOT IN, IS NOT EMPTY)")
		return
	}
	c.eqOrIn(name, cl, inc)
}

func (c *compiler) compileText(cl *clause) {
	if cl.op != opTilde && cl.op != opEq {
		c.skip(cl.render() + " (only ~)")
		return
	}
	if c.f.Q != "" {
		// A second AND-ed text clause would space-join into one needle
		// ("a b") that matches almost nothing. One text constraint is the
		// whole subset (GDK-1234 D5).
		c.skip(cl.render() + " (only one text clause is a gadak filter)")
		return
	}
	var parts []string
	for _, v := range cl.values {
		if s := strings.TrimSpace(v.raw); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		c.skip(cl.render() + " (empty value)")
		return
	}
	c.f.Q = strings.Join(parts, " ")
	c.mark("text")
	if !strings.EqualFold(cl.field, "text") {
		c.skip(cl.render() + " (applied to all text: titles, labels, descriptions and comments, not to " + cl.field + " alone)")
	}
}

func (c *compiler) compileKey(cl *clause) {
	if cl.op != opEq && cl.op != opIn {
		c.skip(cl.render() + " (only = and IN)")
		return
	}
	if c.seenIncludeAND["key"] {
		c.refuseSecondInclude("key", &c.f.Keys)
		c.keyCount = 0
		return
	}
	vs := c.plainValues(cl)
	if vs == nil {
		return
	}
	c.seenIncludeAND["key"] = true
	c.f.Keys = mergeUniqueUpper(c.f.Keys, vs)
	c.keyCount = len(c.f.Keys)
	c.mark("key")
}

func (c *compiler) compileParent(cl *clause) {
	if cl.op != opEq && cl.op != opIn {
		c.skip(cl.render() + " (only = and IN)")
		return
	}
	if c.seenIncludeAND["parent"] {
		c.refuseSecondInclude("parent", &c.f.Parent)
		return
	}
	vs := c.plainValues(cl)
	if vs == nil {
		return
	}
	c.seenIncludeAND["parent"] = true
	c.f.Parent = mergeUniqueUpper(c.f.Parent, vs)
	c.mark("parent")
}

func (c *compiler) compileSprint(cl *clause) {
	// The backlog — issues in no sprint (GDK-1656). The filter word is
	// SprintStateNone; emit writes it back as this clause, and the twin
	// (`is not EMPTY`) lands on the negation axis.
	if cl.op == opIsEmpty {
		c.includeSprintStates([]string{SprintStateNone})
		return
	}
	if cl.op == opIsNotEmpty {
		c.f.SprintStateNot = mergeUnique(c.f.SprintStateNot, []string{SprintStateNone})
		c.mark("sprint")
		return
	}
	neg := cl.op == opNotIn || cl.op == opNeq
	if cl.op != opEq && cl.op != opIn && !neg {
		c.skip(cl.render() + " (not in the subset)")
		return
	}
	var ids []string
	var states []string
	for _, v := range cl.values {
		if v.kind == valFunc {
			// The three sprint functions, measured on Jira 11.3.11:
			// openSprints() is active only, future and closed have their own
			// (GDK-1216). emit.go writes all three; refusing to read two of
			// them made a round trip through gadak lose the filter.
			st := sprintFuncState(v.funcName)
			if st != "" && len(v.args) == 0 && (cl.op == opIn || cl.op == opNotIn) {
				states = append(states, st)
				continue
			}
			c.skip(cl.render() + " (not in the subset)")
			return
		}
		s := strings.TrimSpace(v.raw)
		if s == "" {
			continue
		}
		if _, err := strconv.ParseInt(s, 10, 64); err != nil {
			c.skip(cl.render() + " (not in the subset)")
			return
		}
		ids = append(ids, s)
	}
	if len(states) > 0 && len(ids) > 0 {
		c.skip(cl.render() + " (not in the subset)")
		return
	}
	if len(states) > 0 {
		if !neg {
			c.includeSprintStates(states)
			return
		}
		c.f.SprintStateNot = mergeUnique(c.f.SprintStateNot, states)
		c.f.NotEmpty = mergeUnique(c.f.NotEmpty, []string{AxisSprint})
		c.mark("sprint")
		return
	}
	if len(ids) == 0 {
		c.skip(cl.render() + " (not in the subset)")
		return
	}
	if neg {
		c.f.SprintIDsNot = mergeUnique(c.f.SprintIDsNot, ids)
		c.f.NotEmpty = mergeUnique(c.f.NotEmpty, []string{AxisSprint})
		c.mark("sprint")
		return
	}
	if c.seenIncludeAND["sprint"] {
		c.refuseSecondInclude("sprint", &c.f.SprintIDs)
		c.remarkSprint()
		return
	}
	c.seenIncludeAND["sprint"] = true
	c.f.SprintIDs = mergeUnique(c.f.SprintIDs, ids)
	c.mark("sprint")
}

func (c *compiler) includeSprintStates(states []string) {
	const seen = "sprint state"
	if c.seenIncludeAND[seen] {
		c.refuseSecondInclude("sprint", &c.f.SprintState)
		c.remarkSprint()
		return
	}
	c.seenIncludeAND[seen] = true
	c.f.SprintState = mergeUnique(c.f.SprintState, states)
	c.mark("sprint")
}

// remarkSprint: ids and states are separate filters under one name, so
// dropping one leaves the name applied when the other remains.
func (c *compiler) remarkSprint() {
	if len(c.f.SprintIDs)+len(c.f.SprintState)+len(c.f.SprintIDsNot)+len(c.f.SprintStateNot) > 0 {
		c.mark("sprint")
	}
}

func (c *compiler) compileResolution(cl *clause) {
	switch cl.op {
	case opIsEmpty:
		// Unresolved ≈ not done. Inclusion filter: both open buckets,
		// intersected with whatever the StatusCategory axis already
		// carries (narrowStatusCategory, GDK-1234 D2).
		if !c.narrowStatusCategory(cl, []string{"new", "inprogress"}) {
			return
		}
	case opIsNotEmpty:
		if !c.narrowStatusCategory(cl, []string{"done"}) {
			return
		}
	default:
		c.skip(cl.render() + " (only IS EMPTY / IS NOT EMPTY)")
		return
	}
	c.mark("resolution")
}

func (c *compiler) compileDate(name string, cl *clause, from, to **string) {
	switch cl.op {
	case opGte, opGt, opLte, opLt, opEq:
	default:
		c.skip(cl.render() + " (only date comparisons)")
		return
	}
	if len(cl.values) == 0 {
		c.skip(cl.render())
		return
	}
	t, ok := evalTime(cl.values[0], c.opts.Now)
	if !ok {
		c.skip(cl.render() + " (date not in the subset)")
		return
	}
	first, last := c.dateBounds(name, cl, t)
	if first != "" && (*from == nil || c.moment(first, false).After(c.moment(**from, false))) {
		*from = &first
	}
	if last != "" && (*to == nil || c.moment(last, true).Before(c.moment(**to, true))) {
		*to = &last
	}
	c.mark(name)
}

// dateBounds is the inclusive range one comparison allows; "" is open.
func (c *compiler) dateBounds(name string, cl *clause, t time.Time) (first, last string) {
	day := calendar.FormatDay(t, c.zone())
	v := cl.values[0]
	switch {
	case name == "duedate":
		// A due date has no time of day, so neither has the comparison.
		switch cl.op {
		case opGt:
			return addDays(day, 1), ""
		case opLt:
			return "", addDays(day, -1)
		}
	case v.kind == valDuration && !strings.ContainsAny(v.raw[len(v.raw)-1:], "hHmsS"):
		// -7d, -2w, -1M, -1y count whole days, that day included.
	case cl.op == opEq && t.Equal(c.moment(day, false)):
		c.skip(cl.render() + " (applied as the whole day)")
	case cl.op == opEq:
		return c.bound(t, false), c.bound(t, true)
	case cl.op == opGt:
		return c.bound(t.Add(time.Millisecond), false), ""
	case cl.op == opGte:
		return c.bound(t, false), ""
	case cl.op == opLt:
		return "", c.bound(t.Add(-time.Millisecond), true)
	case cl.op == opLte:
		return "", c.bound(t, true)
	}
	switch cl.op {
	case opGt, opGte:
		return day, ""
	case opLt, opLte:
		return "", day
	}
	return day, day
}

// bound writes t as a day when it is that day's own first (or last) moment.
func (c *compiler) bound(t time.Time, end bool) string {
	t = t.Truncate(time.Millisecond)
	day := calendar.FormatDay(t, c.zone())
	if t.Equal(c.moment(day, end)) {
		return day
	}
	return calendar.FormatInstant(t)
}

func (c *compiler) moment(bound string, end bool) time.Time {
	read := calendar.FirstMoment
	if end {
		read = calendar.LastMoment
	}
	t, _ := read(bound, c.zone())
	return t
}

func (c *compiler) applyOrder(orders []order) {
	if len(orders) == 0 {
		return
	}
	for i, o := range orders {
		key := strings.ToLower(o.field)
		var sort string
		switch key {
		case "updated", "updateddate":
			sort = "updated"
		case "created", "createddate":
			sort = "created"
		case "due", "duedate":
			sort = "due"
		case "priority":
			sort = "priority"
		default:
			c.skip("ORDER BY " + o.field + " (not a gadak sort)")
			continue
		}
		if i > 0 && c.d.Sort != "" {
			c.skip("ORDER BY " + o.field + " (only the first sort key is applied)")
			continue
		}
		c.d.Sort = sort
		c.d.Dir = viewDir(sort, o.dir)
		c.mark(appliedOrder)
	}
}

// viewDir converts a direction between JQL and a view; it is its own inverse.
// JQL's priority DESC is Highest first, and Highest is rank 1.
func viewDir(sort, dir string) string {
	if dir != "asc" {
		dir = "desc"
	}
	if sort != "priority" {
		return dir
	}
	if dir == "asc" {
		return "desc"
	}
	return "asc"
}

func evalTime(v value, now time.Time) (time.Time, bool) {
	switch v.kind {
	case valDuration:
		return applyDuration(now, v.raw)
	case valString, valIdent, valNumber:
		return parseAbsolute(v.raw, now)
	case valFunc:
		name := strings.ToLower(v.funcName)
		base := now
		if len(v.args) == 1 {
			var ok bool
			base, ok = evalTime(v.args[0], now)
			if !ok {
				return time.Time{}, false
			}
		} else if len(v.args) > 1 {
			return time.Time{}, false
		}
		y, m, d := base.Date()
		loc := base.Location()
		switch name {
		case "now":
			if len(v.args) > 0 {
				return time.Time{}, false
			}
			return now, true
		case "startofday":
			return time.Date(y, m, d, 0, 0, 0, 0, loc), true
		case "endofday":
			return time.Date(y, m, d+1, 0, 0, 0, 0, loc).Add(-time.Millisecond), true
		default:
			return time.Time{}, false
		}
	default:
		return time.Time{}, false
	}
}

func applyDuration(now time.Time, raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, false
	}
	sign := 1
	s := raw
	if s[0] == '-' {
		sign = -1
		s = s[1:]
	}
	if len(s) < 2 {
		return time.Time{}, false
	}
	unit := s[len(s)-1]
	n, err := strconv.Atoi(s[:len(s)-1])
	if err != nil {
		return time.Time{}, false
	}
	n *= sign
	switch unit {
	case 'd', 'D':
		return now.AddDate(0, 0, n), true
	case 'w', 'W':
		return now.AddDate(0, 0, n*7), true
	case 'M':
		return now.AddDate(0, n, 0), true
	case 'm':
		return now.Add(time.Duration(n) * time.Minute), true
	case 'y', 'Y':
		return now.AddDate(n, 0, 0), true
	case 'h', 'H':
		return now.Add(time.Duration(n) * time.Hour), true
	case 's', 'S':
		return now.Add(time.Duration(n) * time.Second), true
	default:
		return time.Time{}, false
	}
}

func parseAbsolute(raw string, now time.Time) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	layouts := []string{
		"2006-01-02",
		"2006/01/02",
		"2006-01-02 15:04",
		"2006/01/02 15:04",
		"2006-01-02 15:04:05",
		time.RFC3339,
	}
	for _, layout := range layouts {
		if t, err := time.ParseInLocation(layout, raw, now.Location()); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func addDays(day string, n int) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return day
	}
	return t.AddDate(0, 0, n).Format("2006-01-02")
}

func mergeUnique(dst, src []string) []string {
	seen := make(map[string]bool, len(dst))
	for _, d := range dst {
		seen[strings.ToLower(d)] = true
	}
	for _, s := range src {
		k := strings.ToLower(s)
		if seen[k] {
			continue
		}
		seen[k] = true
		dst = append(dst, s)
	}
	return dst
}

func mergeUniqueUpper(dst, src []string) []string {
	seen := make(map[string]bool, len(dst))
	for _, d := range dst {
		seen[strings.ToUpper(d)] = true
	}
	for _, s := range src {
		k := strings.ToUpper(strings.TrimSpace(s))
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		dst = append(dst, k)
	}
	return dst
}

// sprintFuncState names the sprint state each JQL sprint function selects,
// or "" for anything else.
func sprintFuncState(name string) string {
	switch {
	case strings.EqualFold(name, "openSprints"):
		return "active"
	case strings.EqualFold(name, "futureSprints"):
		return "future"
	case strings.EqualFold(name, "closedSprints"):
		return "closed"
	}
	return ""
}
