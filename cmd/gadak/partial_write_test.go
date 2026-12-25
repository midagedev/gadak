package main

import (
	"bufio"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
)

// Writes that stop half-way, and what is said about them.

// refuse answers one request tag with a 400.
func (f *fakeJira) refuse(tag string) {
	f.intercept = func(w http.ResponseWriter, got string) bool {
		if got != tag {
			return false
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"errorMessages":["forced refusal"]}`))
		return true
	}
}

// wantRecorded asserts the ledger holds exactly these key/verb rows and that
// the issue was read back after the write.
func wantRecorded(t *testing.T, f *fakeJira, rows ...[2]string) {
	t.Helper()
	got := ledgerRows(t)
	if len(got) != len(rows) {
		t.Fatalf("ledger = %v, want %v", got, rows)
	}
	for i, r := range rows {
		if got[i][0] != r[0] || got[i][1] != r[1] {
			t.Errorf("ledger[%d] = %v, want %v", i, got[i], r)
		}
	}
	if !f.called("POST /search/jql") {
		t.Error("what landed was not read back into the cache")
	}
}

// GDK-2162.
func TestAttachRecordsTheFilesThatLanded(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	f.failNthAttach = 2
	dir := t.TempDir()
	a, b := writeTempFile(t, dir, "one.png", "ONE"), writeTempFile(t, dir, "two.png", "TWO")
	if _, err := capture(t, func() error { return cmdAttach([]string{"NMB-1", a, b}) }); err == nil {
		t.Fatal("want an error")
	}
	wantRecorded(t, f, [2]string{"NMB-1", "attach"})
}

func TestAttachThatLandsNothingRecordsNothing(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	f.failNthAttach = 1
	a := writeTempFile(t, t.TempDir(), "one.png", "ONE")
	if _, err := capture(t, func() error { return cmdAttach([]string{"NMB-1", a}) }); err == nil {
		t.Fatal("want an error")
	}
	if got := ledgerRows(t); len(got) != 0 {
		t.Fatalf("ledger = %v, want nothing", got)
	}
}

func TestCreateWithARefusedAttachmentKeepsTheIssue(t *testing.T) {
	for name, batch := range map[string]bool{"single": false, "batch": true} {
		t.Run(name, func(t *testing.T) {
			f := newFakeJira(t)
			mirror(t, f.URL)
			f.failNthAttach = 2
			dir := t.TempDir()
			a, b := writeTempFile(t, dir, "one.png", "ONE"), writeTempFile(t, dir, "two.png", "TWO")
			args := []string{"one more", "--project", "NMB", "--type", "10001", "--attach", a, "--attach", b}
			if batch {
				withStdin(t, `{"summary":"one more"}`+"\n")
				args = append([]string{"--batch", "-"}, args[1:]...)
			}
			_, err := capture(t, func() error { return cmdCreate(args) })
			if err == nil {
				t.Fatal("want an error")
			}
			for _, want := range []string{"created NMB-42", "landed: one.png", "not attached: " + b} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err %q lacks %q", err, want)
				}
			}
			wantRecorded(t, f, [2]string{"NMB-42", "create"})
			if lites := lookupKeys(t, "NMB-42"); lites != 1 {
				t.Errorf("the cache holds %d rows for NMB-42, want 1", lites)
			}
		})
	}
}

func lookupKeys(t *testing.T, key string) int {
	t.Helper()
	db, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	lites, err := lookup(db, []string{key})
	if err != nil {
		t.Fatal(err)
	}
	return len(lites)
}

// GDK-2165.
func TestClaimThatIsNotAssignedSaysSo(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	f.issueStatusJSON = `{"fields":{"status":{"id":"1","name":"To Do","statusCategory":{"key":"new"}},"assignee":null}}`
	f.refuse("PUT /issue/NMB-1/assignee")
	_, err := capture(t, func() error { return cmdClaim([]string{"NMB-1"}) })
	if err == nil || exitStatus(err) == 0 {
		t.Fatalf("err = %v, want a non-zero exit", err)
	}
	if !strings.Contains(err.Error(), "NMB-1 is now 진행 중, but it was not assigned to you: ") || !strings.Contains(err.Error(), "forced refusal") {
		t.Errorf("err = %q", err)
	}
	wantRecorded(t, f, [2]string{"NMB-1", "claim"})
}

// GDK-2164: the plan refuses what the write would refuse.
func TestTransitionDryRunChecksTheScreen(t *testing.T) {
	raw := `{"transitions":[{"id":"41","name":"Resolve","to":{"id":"10001","name":"완료","statusCategory":{"key":"done"}},
		"fields":{"resolution":{"required":true,"name":"Resolution","schema":{"type":"resolution"},"allowedValues":[{"id":"10000","name":"Done"}]}}}]}`
	f := withTransitions(t, raw)
	_, err := capture(t, func() error { return cmdTransition([]string{"NMB-1", "done", "--dry-run"}) })
	if err == nil || !strings.Contains(err.Error(), "requires") || !strings.Contains(err.Error(), "--resolution") {
		t.Errorf("single: err = %v, want the missing field and the flag", err)
	}
	withStdin(t, `{"key":"NMB-1","target":"done"}`+"\n"+`{"key":"NMB-1","target":"done","resolution":"Done"}`+"\n")
	out, _ := capture(t, func() error { return cmdTransition([]string{"--batch", "-", "--dry-run", "--json"}) })
	rows := parseJSONEnvelope(t, out)
	if len(rows) != 2 || rows[0].OK || !strings.Contains(rows[0].Error, "--resolution") || !rows[1].OK || rows[1].TransitionID != "41" {
		t.Errorf("batch rows = %+v", rows)
	}
	mustNotTransition(t, f, "NMB-1")
}

// GDK-2167: an edit that landed and could not be read back is not a failure.
func TestEditBatchStaleIsOKWithWarning(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	f.rereadStatus = http.StatusBadRequest
	withStdin(t, `{"key":"NMB-1","labels":["+x"]}`+"\n")
	out, stderr, err := captureBoth(t, func() error { return cmdEdit([]string{"--batch", "-", "--json"}) })
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	rows := parseJSONEnvelope(t, out)
	if len(rows) != 1 || !rows[0].OK || !rows[0].Changed || !rows[0].MirrorStale || !strings.Contains(stderr, "write applied to NMB-1") {
		t.Errorf("rows = %+v, stderr %q", rows, stderr)
	}
}

func TestTransitionNoopSaysTheCommentWasNotPosted(t *testing.T) {
	alreadyDoneOrigin(t)
	out, err := capture(t, func() error { return cmdTransition([]string{"NMB-1", "done", "-m", "why", "--json"}) })
	if err != nil || !strings.Contains(out, `"comment_not_posted":true`) || !strings.Contains(out, `"changed":false`) {
		t.Errorf("single --json: %q (%v)", out, err)
	}
	withStdin(t, `{"key":"NMB-1","target":"done","comment":"why"}`+"\n"+`{"key":"NMB-1","target":"done"}`+"\n")
	out, stderr, err := captureBoth(t, func() error { return cmdTransition([]string{"--batch", "-", "--json"}) })
	rows := parseJSONEnvelope(t, out)
	if err != nil || len(rows) != 2 || !rows[0].OK || !rows[0].CommentNotPosted || rows[1].CommentNotPosted {
		t.Errorf("batch: rows = %+v (%v)", rows, err)
	}
	if strings.Count(stderr, "comment not posted") != 1 {
		t.Errorf("stderr = %q, want one line for the one comment", stderr)
	}
}

// GDK-2169.
func TestSprintVerbsNeedAKey(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	for _, args := range [][]string{{"add", "7", ","}, {"remove", " , "}} {
		if err := cmdSprint(args); err == nil || !strings.Contains(err.Error(), "usage: gadak sprint "+args[0]) {
			t.Errorf("%q: err = %v, want the usage", args, err)
		}
	}
}

func TestSprintAddRecordsTheIssuesThatMoved(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	calls := 0
	f.intercept = func(w http.ResponseWriter, tag string) bool {
		if tag != "POST /rest/agile/1.0/sprint/7/issue" {
			return false
		}
		if calls++; calls == 2 {
			w.WriteHeader(http.StatusBadRequest)
		} else {
			w.WriteHeader(http.StatusNoContent)
		}
		return true
	}
	args := []string{"add", "7"}
	for i := 0; i < 51; i++ {
		args = append(args, "NMB-1")
	}
	args[len(args)-1] = "NMB-2"
	_, err := capture(t, func() error { return cmdSprint(args) })
	if err == nil || !strings.Contains(err.Error(), "not moved: NMB-2") {
		t.Fatalf("err = %v, want NMB-2 named", err)
	}
	rows := ledgerRows(t)
	if len(rows) != 50 || rows[0][1] != "sprint add" || !f.called("POST /search/jql") {
		t.Errorf("ledger holds %d rows, want the 50 that moved", len(rows))
	}
}

// GDK-2160, from the shell.
func TestTransitionCommentOnServerIsAString(t *testing.T) {
	f := newFakeJira(t)
	cfg := mirror(t, f.URL)
	cfg.Kind = "jira-server"
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	f.intercept = func(w http.ResponseWriter, tag string) bool {
		if strings.HasPrefix(tag, "GET ") && strings.HasSuffix(tag, "/transitions") {
			_, _ = w.Write([]byte(`{"transitions":[{"id":"31","name":"Close","to":{"id":"10001","name":"완료","statusCategory":{"key":"done"}}}]}`))
			return true
		}
		return false
	}
	_, _ = capture(t, func() error { return cmdTransition([]string{"NMB-1", "Close", "-m", "closing *out*"}) })
	sent := ""
	for tag, body := range f.bodies {
		if strings.HasPrefix(tag, "POST ") && strings.HasSuffix(tag, "/transitions") {
			sent = body
		}
	}
	if !strings.Contains(sent, `"body":"closing *out*"`) {
		t.Errorf("sent %q, want the comment as a string", sent)
	}
}

// GDK-2161.
func TestCreateBatchLineIsStrict(t *testing.T) {
	for name, tc := range map[string]struct{ line, want string }{
		"typo":          {`{"summary":"s","desciption":"d"}`, "unknown field desciption"},
		"two bodies":    {`{"summary":"s","description":"d","body":"b"}`, "body and description"},
		"two labels":    {`{"summary":"s","labels":["a"],"label":["b"]}`, "label and labels"},
		"trailing text": {`{"summary":"s"} {"summary":"t"}`, "invalid JSON"},
	} {
		f := newFakeJira(t)
		mirror(t, f.URL)
		withStdin(t, "\n"+tc.line+"\n")
		_, err := capture(t, func() error {
			return cmdCreate([]string{"--batch", "-", "--project", "NMB", "--type", "10001"})
		})
		if err == nil || !strings.Contains(err.Error(), "line 2: ") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want line 2 and %q", name, err, tc.want)
		}
		if len(f.createBodies) != 0 {
			t.Errorf("%s: an issue was created", name)
		}
	}
}

func TestCreateBatchTakesTheSiblingsNamesAndLongLines(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	long := strings.Repeat("가", 32767)
	withStdin(t, `{"summary":"s","label":["x"],"body":"`+long+`"}`+"\n")
	if _, err := capture(t, func() error {
		return cmdCreate([]string{"--batch", "-", "--project", "NMB", "--type", "10001"})
	}); err != nil {
		t.Fatal(err)
	}
	if len(f.createBodies) != 1 || !strings.Contains(f.createBodies[0], long) || !strings.Contains(f.createBodies[0], `"labels":["x"]`) {
		t.Fatalf("%d creates; the body or the label did not arrive", len(f.createBodies))
	}
	withStdin(t, `{"key":"NMB-1","body":"`+long+`"}`+"\n")
	if out, err := capture(t, func() error { return cmdComment([]string{"--batch", "-"}) }); err != nil {
		t.Fatalf("comment --batch: %v %s", err, out)
	}
}

func TestBatchReadErrorNamesTheLine(t *testing.T) {
	if err := batchReadError(3, bufio.ErrTooLong); !strings.HasPrefix(err.Error(), "line 3: longer than ") {
		t.Errorf("err = %q", err)
	}
	if err := batchReadError(3, os.ErrClosed); !errors.Is(err, os.ErrClosed) || !strings.HasPrefix(err.Error(), "line 3: ") {
		t.Errorf("err = %q", err)
	}
}
