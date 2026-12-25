// Package claim is the single owner of the gadak claim write (CLI today,
// REST later), the way internal/transition owns the transition write.
//
// On an origin that implements issuetap's claim route — built-in and
// paired workspaces — Apply is one atomic call: of two agents claiming
// concurrently exactly one wins. Atlassian Cloud has no claim route and
// answers 404; there Apply falls back to the two writes the atomic route
// exists to fuse (assignee + in-progress transition), judged locally first.
// That fallback has no atomicity; Result.Atomic says which path answered so
// the caller can say so instead of silently granting a guarantee the origin
// never made.
package claim

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/statuscat"
	"github.com/midagedev/gadak/internal/transition"
)

// categoryInProgress is the mirror's status-category token for "in progress".
// PickTransition accepts it as a transition target; every category token is
// the mirror's new|inprogress|done, never the origin's indeterminate.
const categoryInProgress = "inprogress"

// Origin is the origin surface Apply needs. *jira.Client satisfies it; the
// Linear adapter does not — claim is a Jira-workflow verb (assignee plus the
// in-progress transition), so callers refuse Linear before reaching here.
type Origin interface {
	transition.Origin
	Claim(ctx context.Context, key, transitionID string, takeOver bool) (jira.ClaimResult, error)
	Myself(ctx context.Context) (jira.User, error)
	IssueStatus(ctx context.Context, key string) (jira.Status, *jira.User, error)
	SetAssignee(ctx context.Context, key, accountID string) error
}

// Request is one claim write. TransitionID is optional: empty lets the
// origin pick the first destination whose category is in-progress. Set, it
// accepts whatever PickTransition accepts (transition id, status id, name)
// and is the answer to a board where two transitions land in progress
// (GDK-1174) — Apply resolves it and refuses a destination that is not
// in-progress, because claim is not a general transition.
type Request struct {
	Key          string
	TransitionID string
	TakeOver     bool
	// StatusUse is the mirror tiebreak the CLI transition write already
	// carries (transition.MirrorStatusUse, GDK-1356): on a board with two
	// same-named in-progress destinations, the one the project actually
	// holds issues in is the one a bare claim means. nil leaves payload
	// order deciding, which is the pre-GDK-1521 answer (GDK-1521's defect).
	StatusUse func(statusID string) int
}

// Result is what the caller shows: the claim's outcome on the origin plus
// whether the origin guaranteed it atomically.
type Result struct {
	Key            string `json:"key"`
	AssigneeID     string `json:"assignee_id"`
	Assignee       string `json:"assignee"`
	StatusID       string `json:"status_id"`
	Status         string `json:"status"`
	StatusCategory string `json:"status_category"`
	ClaimedAt      string `json:"claimed_at"`
	Atomic         bool   `json:"atomic"`
}

// TakenError is the refusal: another actor holds the issue in progress. The
// sentence stays the origin's own ("<KEY> is already claimed by <표시명>")
// on both paths so they print identically; Holder carries the display name
// separately for callers that show it on its own. Exit codes and HTTP
// status are the caller's mapping (CLI: a dedicated exit code; REST: 409).
type TakenError struct {
	Key    string
	Holder string
	msg    string
}

func (e *TakenError) Error() string {
	if e.msg != "" {
		return e.msg
	}
	holder := e.Holder
	if holder == "" {
		holder = "someone else"
	}
	return fmt.Sprintf("%s is already claimed by %s", e.Key, holder)
}

// UnassignedError is the fallback's half-done claim: the transition landed and
// the assignment after it did not (GDK-2165). The issue has changed on the
// origin, so a caller re-reads it before reporting this.
type UnassignedError struct {
	Key    string
	Status string
	Err    error
}

func (e *UnassignedError) Error() string {
	return fmt.Sprintf("%s is now %s, but it was not assigned to you: %v", e.Key, e.Status, e.Err)
}

func (e *UnassignedError) Unwrap() error { return e.Err }

// Apply claims req.Key on the origin. Built-in and paired origins answer
// the atomic route; a 404 means the origin has no claim route (Cloud — or
// the issue does not exist, which the fallback's read then reports honestly)
// and the two-call fallback runs. Apply does not refresh the mirror — that
// tail is the write verb's, same as transition.
func Apply(ctx context.Context, o Origin, cfg *config.Config, req Request) (Result, error) {
	if req.TransitionID != "" {
		id, err := ResolveTransition(ctx, o, req)
		if err != nil {
			return Result{}, err
		}
		req.TransitionID = id
	}
	res, err := o.Claim(ctx, req.Key, req.TransitionID, req.TakeOver)
	if err == nil {
		return fromOrigin(res, true), nil
	}
	var api *jira.APIError
	if !errors.As(err, &api) {
		return Result{}, err
	}
	switch api.Status {
	case http.StatusConflict:
		e := &TakenError{Key: req.Key, msg: api.Message()}
		if rest, ok := strings.CutPrefix(e.msg, req.Key+" is already claimed by "); ok {
			e.Holder = rest
		}
		return Result{}, e
	case http.StatusNotFound:
		return cloudFallback(ctx, o, cfg, req)
	}
	return Result{}, err
}

// cloudFallback is the connected-Cloud path: read the two facts the atomic
// route would judge, judge them the same way issuetap does, then write the
// two calls that route fuses. In progress and held by another account is a
// refusal unless TakeOver; already mine is a no-op; otherwise transition
// (only when not already in progress), then assign — transition first, so a
// transition the origin rejects leaves the assignee untouched.
func cloudFallback(ctx context.Context, o Origin, cfg *config.Config, req Request) (Result, error) {
	me, err := o.Myself(ctx)
	if err != nil {
		return Result{}, err
	}
	st, holder, err := o.IssueStatus(ctx, req.Key)
	if err != nil {
		return Result{}, err
	}
	inProgress := statuscat.Category(st.StatusCategory.Key) == categoryInProgress
	if inProgress && holder != nil && holder.ID() != "" && holder.ID() != me.ID() && !req.TakeOver {
		name := holder.DisplayName
		if name == "" {
			name = holder.ID()
		}
		return Result{}, &TakenError{Key: req.Key, Holder: name}
	}
	moved := false
	if !inProgress {
		target := categoryInProgress
		if req.TransitionID != "" {
			target = req.TransitionID
		}
		// Same StatusUse the CLI transition write passes (GDK-1521): a bare
		// claim on a board with a phantom same-named In Progress must land
		// on the destination the mirror holds in use, not on payload order.
		res, err := transition.Apply(ctx, o, cfg, transition.Request{
			Key:       req.Key,
			Target:    target,
			StatusUse: req.StatusUse,
		})
		if err != nil {
			return Result{}, err
		}
		if moved = res.Changed; moved {
			st = res.To
		}
	}
	if holder == nil || holder.ID() != me.ID() {
		if err := o.SetAssignee(ctx, req.Key, me.ID()); err != nil {
			if moved {
				return Result{}, &UnassignedError{Key: req.Key, Status: st.Name, Err: err}
			}
			return Result{}, err
		}
	}
	// Re-read: the two writes may have moved either field, and the result
	// line should say what is true now, not what the fallback assumed. Both
	// have landed, so a read that fails leaves what they set — the claim is
	// not undone by it.
	now, who, err := o.IssueStatus(ctx, req.Key)
	if err == nil {
		st = now
	}
	who = coalesceUser(who, me)
	return Result{
		Key:            req.Key,
		AssigneeID:     who.ID(),
		Assignee:       who.DisplayName,
		StatusID:       st.ID,
		Status:         st.Name,
		StatusCategory: statuscat.Category(st.StatusCategory.Key),
		// No origin stamp exists for "when the claim happened" here —
		// claimed_at is the atomic route's answer and stays empty on it.
		Atomic: false,
	}, nil
}

// ResolveTransition turns whatever the caller passed (transition id,
// status id, name) into the one transition id both write paths take, and
// refuses a destination outside the in-progress category — claim moves an
// issue into progress; anything else is `gadak transition`.
func ResolveTransition(ctx context.Context, o Origin, req Request) (string, error) {
	list, err := o.Transitions(ctx, req.Key)
	if err != nil {
		return "", err
	}
	id, err := transition.PickTransitionWith(req.Key, req.TransitionID, list, transition.PickOptions{StatusUse: req.StatusUse})
	if err != nil {
		return "", err
	}
	for _, t := range list {
		if t.ID != id {
			continue
		}
		if cat, ok := statuscat.KnownCategory(t.To.StatusCategory.Key); !ok || cat != categoryInProgress {
			return "", fmt.Errorf("claim takes an issue into progress — %s lands on %s; use gadak transition for that move",
				transition.FormatTransition(t), t.To.Name)
		}
	}
	return id, nil
}

func fromOrigin(res jira.ClaimResult, atomic bool) Result {
	return Result{
		Key:            res.Key,
		AssigneeID:     res.Assignee.ID(),
		Assignee:       res.Assignee.DisplayName,
		StatusID:       res.Status.ID,
		Status:         res.Status.Name,
		StatusCategory: statuscat.Category(res.Status.StatusCategory.Key),
		ClaimedAt:      res.ClaimedAt,
		Atomic:         atomic,
	}
}

// coalesceUser keeps the fallback's result honest when the re-read comes
// back without an assignee (sites that drop it on transition): the write
// above set it to me, so me is what the answer says.
func coalesceUser(who *jira.User, me jira.User) *jira.User {
	if who != nil && who.ID() != "" {
		return who
	}
	return &me
}
