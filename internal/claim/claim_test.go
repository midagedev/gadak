package claim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/transition"
)

// fakeOrigin stands in for *jira.Client with enough state to answer the
// fallback's reads and to record the writes in order. Its Transition and
// SetAssignee mutate the state a re-read would see, so Result reflects the
// post-write truth like the real client's re-read does.
type fakeOrigin struct {
	me   jira.User
	st   jira.Status
	hold *jira.User
	// claimAnswer is returned when claimErr is nil.
	claimAnswer jira.ClaimResult
	claimErr    error
	readErr     error
	transitions []jira.Transition
	calls       []string
	// claimID records the transition id the atomic route was handed.
	claimID string
	// assignErr refuses SetAssignee; readFailsAfter > 0 fails every
	// IssueStatus after that many.
	assignErr      error
	readFailsAfter int
	reads          int
}

func (f *fakeOrigin) Transitions(_ context.Context, _ string) ([]jira.Transition, error) {
	return f.transitions, nil
}

func (f *fakeOrigin) Transition(_ context.Context, _, id string, _ map[string]any, _ json.RawMessage) error {
	f.calls = append(f.calls, "transition:"+id)
	for _, t := range f.transitions {
		if t.ID == id {
			f.st = t.To
		}
	}
	return nil
}

func (f *fakeOrigin) Claim(_ context.Context, _, id string, _ bool) (jira.ClaimResult, error) {
	f.calls = append(f.calls, "claim")
	f.claimID = id
	if f.claimErr != nil {
		return jira.ClaimResult{}, f.claimErr
	}
	return f.claimAnswer, nil
}

func (f *fakeOrigin) Myself(_ context.Context) (jira.User, error) {
	return f.me, nil
}

func (f *fakeOrigin) IssueStatus(_ context.Context, _ string) (jira.Status, *jira.User, error) {
	f.reads++
	if f.readFailsAfter > 0 && f.reads > f.readFailsAfter {
		return jira.Status{}, nil, errors.New("no answer")
	}
	if f.readErr != nil {
		return jira.Status{}, nil, f.readErr
	}
	return f.st, f.hold, nil
}

func (f *fakeOrigin) SetAssignee(_ context.Context, _, id string) error {
	f.calls = append(f.calls, "assignee:"+id)
	if f.assignErr != nil {
		return f.assignErr
	}
	f.hold = &jira.User{AccountID: id, DisplayName: f.me.DisplayName}
	return nil
}

var me = jira.User{AccountID: "me-1", DisplayName: "Me"}

func inProgressStatus() jira.Status {
	st := jira.Status{ID: "20", Name: "In Progress"}
	st.StatusCategory.Key = "indeterminate"
	return st
}

func toDoStatus() jira.Status {
	st := jira.Status{ID: "10", Name: "To Do"}
	st.StatusCategory.Key = "new"
	return st
}

func doneStatus() jira.Status {
	st := jira.Status{ID: "30", Name: "Done"}
	st.StatusCategory.Key = "done"
	return st
}

func cloudTransitions() []jira.Transition {
	return []jira.Transition{
		{ID: "11", Name: "Start", To: inProgressStatus()},
		{ID: "31", Name: "Done", To: doneStatus()},
	}
}

func reviewStatus() jira.Status {
	st := jira.Status{ID: "40", Name: "In Review"}
	st.StatusCategory.Key = "indeterminate"
	return st
}

// twoLaneTransitions is the GDK board shape (GDK-1174): two transitions
// land in the in-progress category, so a bare category pick is ambiguous.
func twoLaneTransitions() []jira.Transition {
	return []jira.Transition{
		{ID: "11", Name: "Start", To: inProgressStatus()},
		{ID: "21", Name: "Review", To: reviewStatus()},
		{ID: "31", Name: "Done", To: doneStatus()},
	}
}

// A bare claim on a two-lane board refuses with the typed ambiguity, so the
// CLI can name its --transition recourse — through transition.Refused too.
func TestApplyCloudFallbackAmbiguousIsTyped(t *testing.T) {
	f := &fakeOrigin{
		me:          me,
		st:          toDoStatus(),
		transitions: twoLaneTransitions(),
		claimErr:    &jira.APIError{Status: 404, Messages: []string{"no route"}},
	}
	_, err := Apply(context.Background(), f, nil, Request{Key: "NMB-1"})
	var amb *transition.AmbiguousTransitionError
	if !errors.As(err, &amb) {
		t.Fatalf("want AmbiguousTransitionError, got %v", err)
	}
	if len(amb.Candidates) != 2 {
		t.Fatalf("candidates: %+v", amb.Candidates)
	}
}

// An explicit transition picks the lane: resolved before the atomic call,
// honored by the fallback instead of the category token.
func TestApplyExplicitTransition(t *testing.T) {
	atomic := &fakeOrigin{me: me, st: toDoStatus(), transitions: twoLaneTransitions(),
		claimAnswer: jira.ClaimResult{Key: "NMB-1", Assignee: me, Status: reviewStatus()}}
	if _, err := Apply(context.Background(), atomic, nil, Request{Key: "NMB-1", TransitionID: "Review"}); err != nil {
		t.Fatalf("atomic: %v", err)
	}
	if atomic.claimID != "21" {
		t.Fatalf("atomic route got %q, want the resolved id 21", atomic.claimID)
	}

	fb := &fakeOrigin{me: me, st: toDoStatus(), transitions: twoLaneTransitions(),
		claimErr: &jira.APIError{Status: 404, Messages: []string{"no route"}}}
	if _, err := Apply(context.Background(), fb, nil, Request{Key: "NMB-1", TransitionID: "Review"}); err != nil {
		t.Fatalf("fallback: %v", err)
	}
	want := []string{"claim", "transition:21", "assignee:me-1"}
	if fmt.Sprint(fb.calls) != fmt.Sprint(want) {
		t.Fatalf("calls %v, want %v", fb.calls, want)
	}
}

// claim is not a general transition: a destination outside in-progress is
// refused before any write.
func TestApplyExplicitTransitionMustLandInProgress(t *testing.T) {
	f := &fakeOrigin{me: me, st: toDoStatus(), transitions: twoLaneTransitions()}
	_, err := Apply(context.Background(), f, nil, Request{Key: "NMB-1", TransitionID: "Done"})
	if err == nil || !strings.Contains(err.Error(), "claim takes an issue into progress") {
		t.Fatalf("want the in-progress refusal, got %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("refusal must precede every write, calls: %v", f.calls)
	}
}

// The atomic path is one call and a faithful translation of the answer.
func TestApplyAtomic(t *testing.T) {
	f := &fakeOrigin{
		me: me,
		claimAnswer: jira.ClaimResult{
			Key:       "NMB-1",
			Assignee:  jira.User{AccountID: "me-1", DisplayName: "Me"},
			Status:    inProgressStatus(),
			ClaimedAt: "2026-08-22T10:00:00.000Z",
		},
	}
	res, err := Apply(context.Background(), f, nil, Request{Key: "NMB-1"})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !res.Atomic || res.Key != "NMB-1" || res.Assignee != "Me" || res.StatusCategory != "inprogress" || res.ClaimedAt == "" {
		t.Fatalf("result: %+v", res)
	}
	if len(f.calls) != 1 || f.calls[0] != "claim" {
		t.Fatalf("calls: %v — the atomic path must be exactly one origin call", f.calls)
	}
}

// The 409 becomes a TakenError whose Holder is parsed out of the origin's
// own sentence, so the CLI prints the origin's words either way.
func TestApplyConflict(t *testing.T) {
	f := &fakeOrigin{me: me, claimErr: &jira.APIError{
		Status:   409,
		Messages: []string{"NMB-1 is already claimed by Agent A"},
	}}
	_, err := Apply(context.Background(), f, nil, Request{Key: "NMB-1"})
	var taken *TakenError
	if !errors.As(err, &taken) {
		t.Fatalf("want TakenError, got %v", err)
	}
	if taken.Holder != "Agent A" {
		t.Fatalf("holder: %q (from %q)", taken.Holder, taken.Error())
	}
	if !strings.Contains(taken.Error(), "already claimed by Agent A") {
		t.Fatalf("sentence: %q", taken.Error())
	}
}

// A local TakenError with no origin sentence still names someone.
func TestTakenErrorNoHolder(t *testing.T) {
	e := &TakenError{Key: "NMB-1"}
	if got := e.Error(); got != "NMB-1 is already claimed by someone else" {
		t.Fatalf("sentence: %q", got)
	}
}

// Cloud: 404 on the claim route, issue new and unassigned — the fallback
// transitions to in-progress first, then assigns, and says Atomic false.
func TestApplyCloudFallbackFresh(t *testing.T) {
	f := &fakeOrigin{
		me:          me,
		st:          toDoStatus(),
		transitions: cloudTransitions(),
		claimErr:    &jira.APIError{Status: 404, Messages: []string{"no route"}},
	}
	res, err := Apply(context.Background(), f, nil, Request{Key: "NMB-1"})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if res.Atomic {
		t.Fatal("fallback must not claim atomicity")
	}
	if res.AssigneeID != "me-1" || res.StatusCategory != "inprogress" {
		t.Fatalf("result: %+v", res)
	}
	want := []string{"claim", "transition:11", "assignee:me-1"}
	if fmt.Sprint(f.calls) != fmt.Sprint(want) {
		t.Fatalf("call order %v, want %v (transition before assignee)", f.calls, want)
	}
}

// foldedInProgress is the GDK-1521 payload, identical to the one the REST
// and internal/transition tests resolve: two transitions onto statuses that
// display the same name in the same category, so PickTransitionWith folds
// them, and the pick inside the group is the mirror tiebreak. Destination
// 10099 is the cutover phantom with zero issues; 3 is the one the mirror
// holds in use. Payload order answers 81.
func foldedInProgress() []jira.Transition {
	real := jira.Status{ID: "3", Name: "In Progress"}
	real.StatusCategory.Key = "indeterminate"
	phantom := jira.Status{ID: "10099", Name: "In Progress"}
	phantom.StatusCategory.Key = "indeterminate"
	return []jira.Transition{
		{ID: "81", Name: "Phantom start", To: phantom},
		{ID: "11", Name: "Start", To: real},
	}
}

// TestApplyCloudFallbackPicksInUseMirrorStatus — `gadak claim`'s Cloud
// fallback carries the same mirror tiebreak the CLI transition write does
// (GDK-1521): a bare claim on a board with a phantom duplicate of In
// Progress must land on the destination the project actually uses, not on
// whichever same-named status happens to sit first in the payload.
//
// FAIL-first: against the pre-fix claim this test fired transition 81.
func TestApplyCloudFallbackPicksInUseMirrorStatus(t *testing.T) {
	f := &fakeOrigin{
		me:          me,
		st:          toDoStatus(),
		transitions: foldedInProgress(),
		claimErr:    &jira.APIError{Status: 404, Messages: []string{"no route"}},
	}
	_, err := Apply(context.Background(), f, nil, Request{
		Key: "NMB-1",
		// The mirror's answer: status 3 holds 47 issues, the phantom 10099
		// zero — the counts a real mirror gives this closure.
		StatusUse: func(statusID string) int {
			if statusID == "3" {
				return 47
			}
			return 0
		},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	var fired string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "transition:") {
			fired = c
		}
	}
	if fired != "transition:11" {
		t.Fatalf("fallback fired %q, want transition:11 — the in-use destination, not payload order's 81", fired)
	}
}

// Cloud, in progress and held by someone else: refused locally, no writes —
// the same judgment the atomic route makes, with no route to hide behind.
func TestApplyCloudFallbackTaken(t *testing.T) {
	f := &fakeOrigin{
		me:          me,
		st:          inProgressStatus(),
		hold:        &jira.User{AccountID: "other-1", DisplayName: "Agent A"},
		transitions: cloudTransitions(),
		claimErr:    &jira.APIError{Status: 404, Messages: []string{"no route"}},
	}
	_, err := Apply(context.Background(), f, nil, Request{Key: "NMB-1"})
	var taken *TakenError
	if !errors.As(err, &taken) {
		t.Fatalf("want TakenError, got %v", err)
	}
	if taken.Holder != "Agent A" {
		t.Fatalf("holder: %q", taken.Holder)
	}
	if len(f.calls) != 1 {
		t.Fatalf("a refusal must not write: %v", f.calls)
	}
}

// Cloud, in progress and held by someone else, --take-over: no transition
// (already in progress), just the assignee replacement.
func TestApplyCloudFallbackTakeOver(t *testing.T) {
	f := &fakeOrigin{
		me:          me,
		st:          inProgressStatus(),
		hold:        &jira.User{AccountID: "other-1", DisplayName: "Agent A"},
		transitions: cloudTransitions(),
		claimErr:    &jira.APIError{Status: 404, Messages: []string{"no route"}},
	}
	res, err := Apply(context.Background(), f, nil, Request{Key: "NMB-1", TakeOver: true})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if res.Atomic || res.AssigneeID != "me-1" {
		t.Fatalf("result: %+v", res)
	}
	want := []string{"claim", "assignee:me-1"}
	if fmt.Sprint(f.calls) != fmt.Sprint(want) {
		t.Fatalf("calls %v, want %v — take-over of an in-progress issue must not re-transition", f.calls, want)
	}
}

// Cloud, in progress and already mine: nothing writes.
func TestApplyCloudFallbackIdempotent(t *testing.T) {
	f := &fakeOrigin{
		me:          me,
		st:          inProgressStatus(),
		hold:        &jira.User{AccountID: "me-1", DisplayName: "Me"},
		transitions: cloudTransitions(),
		claimErr:    &jira.APIError{Status: 404, Messages: []string{"no route"}},
	}
	res, err := Apply(context.Background(), f, nil, Request{Key: "NMB-1"})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if res.Atomic || res.AssigneeID != "me-1" || res.StatusCategory != "inprogress" {
		t.Fatalf("result: %+v", res)
	}
	if len(f.calls) != 1 {
		t.Fatalf("an already-held claim must not write: %v", f.calls)
	}
}

// An in-progress-but-unassigned issue is claimable by anyone: the atomic
// route only refuses when another *holder* exists.
func TestApplyCloudFallbackUnassignedInProgress(t *testing.T) {
	f := &fakeOrigin{
		me:          me,
		st:          inProgressStatus(),
		transitions: cloudTransitions(),
		claimErr:    &jira.APIError{Status: 404, Messages: []string{"no route"}},
	}
	res, err := Apply(context.Background(), f, nil, Request{Key: "NMB-1"})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if res.AssigneeID != "me-1" {
		t.Fatalf("result: %+v", res)
	}
	want := []string{"claim", "assignee:me-1"}
	if fmt.Sprint(f.calls) != fmt.Sprint(want) {
		t.Fatalf("calls %v, want %v — no transition when already in progress", f.calls, want)
	}
}

// A 404 that is not "no route" but "no issue" surfaces honestly: the
// fallback's read fails with the read's own error.
func TestApplyCloudFallbackMissingIssue(t *testing.T) {
	f := &fakeOrigin{
		me:          me,
		transitions: cloudTransitions(),
		claimErr:    &jira.APIError{Status: 404, Messages: []string{"no route"}},
		readErr:     fmt.Errorf("jira: 404: Issue does not exist"),
	}
	_, err := Apply(context.Background(), f, nil, Request{Key: "GONE-1"})
	if err == nil || !strings.Contains(err.Error(), "Issue does not exist") {
		t.Fatalf("want the read's own error, got %v", err)
	}
}

// Any other origin error (400 field rejection, 500) passes through.
func TestApplyOtherErrorPassesThrough(t *testing.T) {
	f := &fakeOrigin{me: me, claimErr: &jira.APIError{Status: 400, Messages: []string{"no in-progress transition available"}}}
	if _, err := Apply(context.Background(), f, nil, Request{Key: "NMB-1"}); err == nil || !strings.Contains(err.Error(), "no in-progress transition available") {
		t.Fatalf("want pass-through, got %v", err)
	}
}

// GDK-2165: the transition landed and the assignment did not. The error says
// both, so nobody reads it as "nothing happened".
func TestApplyCloudFallbackAssigneeRefused(t *testing.T) {
	refused := &jira.APIError{Status: 403}
	o := &fakeOrigin{me: me, st: toDoStatus(), claimErr: &jira.APIError{Status: 404}, transitions: cloudTransitions(), assignErr: refused}
	_, err := Apply(context.Background(), o, nil, Request{Key: "NMB-1"})
	var half *UnassignedError
	if !errors.As(err, &half) || !errors.Is(err, refused) {
		t.Fatalf("err = %v, want an UnassignedError around the refusal", err)
	}
	if want := "NMB-1 is now In Progress, but it was not assigned to you: "; !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("err = %q, want %q first", err, want)
	}
	// Nothing moved: the origin's own error is the whole story.
	o = &fakeOrigin{me: me, st: inProgressStatus(), claimErr: &jira.APIError{Status: 404}, assignErr: refused}
	if _, err = Apply(context.Background(), o, nil, Request{Key: "NMB-1"}); !errors.Is(err, refused) || errors.As(err, &half) {
		t.Fatalf("err = %v, want the bare refusal", err)
	}
}

// Both writes landed; only the closing read failed. That is a claim.
func TestApplyCloudFallbackClosingReadFails(t *testing.T) {
	o := &fakeOrigin{me: me, st: toDoStatus(), claimErr: &jira.APIError{Status: 404}, transitions: cloudTransitions(), readFailsAfter: 2}
	res, err := Apply(context.Background(), o, nil, Request{Key: "NMB-1"})
	if err != nil {
		t.Fatalf("a claim that landed was reported as failed: %v", err)
	}
	if res.AssigneeID != me.AccountID || res.StatusCategory != "inprogress" {
		t.Fatalf("result = %+v, want me and in progress", res)
	}
}
