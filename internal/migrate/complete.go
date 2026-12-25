package migrate

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/midagedev/gadak/internal/httppolicy"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/linear"
)

// What both write destinations share about finishing a run that was cut off
// (GDK-2154): the same command again finds the issues it already made by their
// footer, compares what each one holds with the source, and sends the rest.

// maxOutOfReach is how many writes in a row may fail without the target
// refusing them before the run stops. One is not enough to stop on: a proxy
// cuts the connection of an upload it finds too large, and the same file would
// then stop every run at the same place.
const maxOutOfReach = 3

// sender sends the writes of one run and lists the ones that failed.
type sender struct {
	ctx        context.Context
	rep        *reportCore
	outOfReach int
}

// send runs one write. A failure is listed under what and the run goes on;
// stop is non-nil when going on has no point.
func (s *sender) send(what string, write func() error) (done bool, stop error) {
	err := write()
	if err == nil {
		s.outOfReach = 0
		return true, nil
	}
	s.miss(what, err.Error())
	if s.ctx.Err() != nil {
		return false, err
	}
	if !outOfReach(err) {
		s.outOfReach = 0
		return false, nil
	}
	if s.outOfReach++; s.outOfReach >= maxOutOfReach {
		return false, err
	}
	return false, nil
}

// miss lists something that is in the source and not known to be at the target.
func (s *sender) miss(what, why string) {
	s.rep.Failed = append(s.rep.Failed, what+": "+strings.Join(strings.Fields(why), " "))
}

// outOfReach tells a target that did not answer, is broken, or takes no
// credential from one that read the write and refused it.
func outOfReach(err error) bool {
	var unanswered *httppolicy.UnansweredError
	var transport *url.Error
	if errors.As(err, &unanswered) || errors.As(err, &transport) ||
		errors.Is(err, jira.ErrAuth) || errors.Is(err, linear.ErrAuth) {
		return true
	}
	var api *jira.APIError
	return errors.As(err, &api) && (api.Status >= 500 || api.Status == 429)
}

// result is the error a finished run returns beside its report: nil only when
// nothing is on the failed list.
func (r *reportCore) result(stop error) error {
	switch {
	case stop != nil:
		return fmt.Errorf("the migration stopped before the end: %w\nrun the same command again to go on; what already arrived is not sent twice", stop)
	case len(r.Failed) > 0:
		return fmt.Errorf("%d item(s) did not arrive; the report lists them under \"failed\". Run the same command again to send them; what already arrived is not sent twice", len(r.Failed))
	}
	return nil
}

// commentStamp is the part of a migrated comment's first line that names the
// source comment: its time. The author's name stands before it and is left
// out, because it can change at the source between two runs.
func commentStamp(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	i := strings.LastIndex(line, "·")
	if i < 0 {
		return "no stamp"
	}
	return strings.Trim(line[i+len("·"):], " *\r")
}

// missingComments splits the source comments into the ones the target does
// not have and the ones it may have. have is the text of the target's
// comments, sent the text a comment was or would be posted with. Comments that
// share a stamp are told apart by their whole text; when that does not settle
// it either they are unclear.
func missingComments(src []Comment, have []string, sent func(Comment) string) (absent, unclear []Comment) {
	fold := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	held := map[string][]string{}
	for _, h := range have {
		held[commentStamp(h)] = append(held[commentStamp(h)], fold(h))
	}
	want := map[string][]Comment{}
	for _, c := range src {
		want[commentStamp(sent(c))] = append(want[commentStamp(sent(c))], c)
	}
	for _, c := range src {
		stamp := commentStamp(sent(c))
		group := want[stamp]
		delete(want, stamp) // one pass per stamp
		left := held[stamp]
		if len(left) >= len(group) {
			continue
		}
		var rest []Comment
		for _, g := range group {
			if i := slices.Index(left, fold(sent(g))); i >= 0 {
				left = slices.Delete(left, i, i+1)
			} else {
				rest = append(rest, g)
			}
		}
		if len(left) == 0 {
			absent = append(absent, rest...)
		} else {
			unclear = append(unclear, rest...)
		}
	}
	return absent, unclear
}

// missingFiles is missingComments for uploaded attachments: the same name and
// size is the same file. A file whose name or whose size alone is there may be
// one the target renamed or somebody else's, so it is unclear. A source size
// of 0 is an unknown one, and the name decides.
func missingFiles(src []Attachment, have []jira.Attachment) (absent, unclear []Attachment) {
	left := slices.Clone(have)
	names := map[string]bool{}
	var rest []Attachment
	for _, a := range src {
		names[a.Filename] = true
		i := slices.IndexFunc(left, func(h jira.Attachment) bool {
			return h.Filename == a.Filename && (a.Size == 0 || h.Size == a.Size)
		})
		if i >= 0 {
			left = slices.Delete(left, i, i+1)
		} else {
			rest = append(rest, a)
		}
	}
	for _, a := range rest {
		if slices.ContainsFunc(left, func(h jira.Attachment) bool {
			return h.Filename == a.Filename || (a.Size > 0 && h.Size == a.Size && !names[h.Filename])
		}) {
			unclear = append(unclear, a)
		} else {
			absent = append(absent, a)
		}
	}
	return absent, unclear
}
