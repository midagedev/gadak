package sync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/store"
)

// keptSite is a site whose boards answer their sprint listing as each test
// says, pass by pass. The mirror keeps the board a sprint was made on; these
// tests are about sprints that other boards show.
type keptSite struct {
	t      *testing.T
	answer map[int64]any // board → an HTTP status, or the sprints it lists
	db     *mirror
	client *jira.Client
	clock  time.Time
}

const (
	ownSprint     = `{"id":501,"name":"own","state":"active","originBoardId":1}`
	foreignSprint = `{"id":502,"name":"made on board 77","state":"active","originBoardId":77}`
)

func newKeptSite(t *testing.T, boards ...string) *keptSite {
	t.Helper()
	s := &keptSite{t: t, answer: map[int64]any{}, clock: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rest/agile/1.0/board" {
			_, _ = w.Write([]byte(agileValues(boards...)))
			return
		}
		switch a := s.answer[agileSprintBoardID(r.URL.Path)].(type) {
		case int:
			http.Error(w, `{"errorMessages":["no"]}`, a)
		case []string:
			_, _ = w.Write([]byte(agileValues(a...)))
		}
	}))
	t.Cleanup(srv.Close)
	s.client = jira.NewServer(srv.URL, "pat-token")
	s.client.Retries, s.client.Backoff = 1, 0 // no sleeping in tests
	s.db = agileScopeMirror(t, srv.URL)
	return s
}

func (s *keptSite) loop() *agileMemo { return &agileMemo{now: func() time.Time { return s.clock }} }

// want runs one pass and compares the mirror's sprint ids.
func (s *keptSite) want(m *agileMemo, when, ids string) {
	s.t.Helper()
	importAgile(context.Background(), s.client, &config.Config{Projects: []string{"NMB"}}, s.db.DB, Options{agileMemo: m})
	s.clock = s.clock.Add(10 * time.Minute)
	rows, err := s.db.DB.SprintRows(context.Background(), SourceID)
	if err != nil {
		s.t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.Name)
	}
	if strings.Join(got, ",") != ids {
		s.t.Fatalf("%s: the mirror holds %q, want %q", when, strings.Join(got, ","), ids)
	}
}

func TestAgileBoardShowingOnlyForeignSprintsKeepsThem(t *testing.T) {
	for _, failure := range []int{400, 404, 403, 500} {
		s := newKeptSite(t, agileBoard(1, "b", "scrum", ""))
		m := s.loop()
		s.answer[1] = []string{foreignSprint}
		s.want(m, "good", "made on board 77")
		s.answer[1] = failure
		s.want(m, "after one failure", "made on board 77")
		s.answer[1] = []string{foreignSprint}
		s.want(m, "answering again", "made on board 77")
	}
}

func TestAgileForeignSprintOfAnUnreadListedBoardIsKept(t *testing.T) {
	s := newKeptSite(t, agileBoard(1, "b", "scrum", ""), agileBoard(77, "k", "kanban", ""))
	m := s.loop()
	s.answer[1] = []string{foreignSprint}
	s.want(m, "good", "made on board 77")
	s.answer[1] = 500
	s.want(m, "after a 500", "made on board 77")
}

// Another board that never answers must not keep a deleted sprint alive.
func TestAgileDeletedSprintGoesWhileAnotherBoardFails(t *testing.T) {
	for _, failure := range []int{403, 500} {
		s := newKeptSite(t, agileBoard(1, "b", "scrum", ""), agileBoard(2, "closed off", "simple", ""))
		m := s.loop()
		s.answer[1], s.answer[2] = []string{ownSprint, foreignSprint}, failure
		s.want(m, "good", "own,made on board 77")
		s.answer[1] = []string{ownSprint}
		s.want(m, "after the origin deleted the shown sprint", "own")
		s.answer[1] = []string{}
		s.want(m, "after the origin deleted the board's own", "")
	}
	// The one-shot pass, beside a board with sprints switched off.
	s := newKeptSite(t, agileBoard(1, "b", "scrum", ""), agileBoard(2, "off", "simple", ""))
	s.answer[1], s.answer[2] = []string{ownSprint, foreignSprint}, 400
	s.want(nil, "good", "own,made on board 77")
	s.answer[1] = []string{ownSprint}
	s.want(nil, "one-shot after the deletion", "own")
}

// The row kept for an unread board is older than the issue fetched beside it.
func TestAgileKeptSprintDoesNotOverwriteWhatAnIssueSays(t *testing.T) {
	for _, failure := range []int{500, 400} {
		s := newKeptSite(t, agileBoard(1, "b", "scrum", ""))
		m := s.loop()
		s.answer[1] = []string{ownSprint}
		s.want(m, "good", "own")
		id := int64(501)
		rec := store.IssueRecord{Item: store.Item{ID: "jira:1", SourceID: SourceID, Kind: "issue", ExternalID: "1", Key: "NMB-1", Title: "x"}}
		rec.Issue.ProjectKey, rec.Issue.SprintID, rec.Issue.SprintState = "NMB", &id, "closed"
		if _, err := s.db.UpsertIssues(context.Background(), store.Batch{Records: []store.IssueRecord{rec}}); err != nil {
			t.Fatal(err)
		}
		s.answer[1] = failure
		s.want(m, "after the failure", "own")
		var state string
		if err := s.db.DB.QueryRow(`SELECT sprint_state FROM issues WHERE key = 'NMB-1'`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state != "closed" {
			t.Fatalf("%d: the issue says %q, want the closed it was fetched with", failure, state)
		}
	}
}

// A sprint the mirror does not know ends the memory of refusing boards, also
// when a reconcile pass is the one that fetched the issue.
func TestSprintCueEndsRefusalsOnAReconcilePass(t *testing.T) {
	m := &agileMemo{}
	if m.believes(7) || !m.believes(7) || !m.sprintless(7) {
		t.Fatal("a board is not doubted once and then believed")
	}
	cue := &sprintCue{heard: map[int64]string{900: "active"}}
	cue.cause(Result{}, true, m)
	if m.sprintless(7) {
		t.Fatal("the refusal outlived an unknown sprint")
	}
}

// A board that has never answered says nothing about what other boards showed.
func TestAgileSwitchedOffBoardLosesItsSprintsWhileAnotherNeverAnswers(t *testing.T) {
	s := newKeptSite(t, agileBoard(1, "b", "scrum", ""), agileBoard(3, "closed off", "scrum", ""))
	m := s.loop()
	s.answer[1], s.answer[3] = []string{ownSprint}, 403
	s.want(m, "good", "own")
	s.answer[1] = 400
	s.want(m, "refused once", "own")
	s.want(m, "refused twice", "")
}
