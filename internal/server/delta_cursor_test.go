package server

// GDK-2266: a client asks for "what changed since server_time", so a row that
// server_time already covers but the answer did not carry is never sent again.

import (
	"context"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/store"
)

func cursorIssue(t *testing.T, db *store.DB, summary string) {
	t.Helper()
	if _, err := db.UpsertIssues(context.Background(), store.Batch{Records: []store.IssueRecord{{
		Item: store.Item{ID: "jira:cursor", SourceID: "jira", Kind: "issue", ExternalID: "cursor",
			Key: "NMB-77", Title: summary, CreatedAt: store.Now(), UpdatedAt: store.Now()},
		Issue: store.Issue{ProjectKey: "NMB", StatusID: "1", StatusCategory: "new", IssueTypeID: "1"},
	}}}); err != nil {
		t.Fatal(err)
	}
}

func hasKey(rows []issueLite, key string) bool {
	for _, r := range rows {
		if r.IssueKey == key {
			return true
		}
	}
	return false
}

// A sync that commits while the answer is being made: after the rows were
// read, before the answer is stamped.
func TestCursorCoversNoRowTheAnswerMissed(t *testing.T) {
	for _, path := range []string{"bootstrap/", "delta/?since=2000-01-01T00:00:00.000Z"} {
		t.Run(path, func(t *testing.T) {
			db, cfg := fixture(t)
			h := New(db, cfg)
			t.Cleanup(func() { testBeforeDerived = nil })
			testBeforeDerived = func() {
				testBeforeDerived = nil
				cursorIssue(t, db, "written meanwhile")
				time.Sleep(3 * time.Millisecond)
			}
			first := decode[struct {
				ServerTime string      `json:"server_time"`
				Issues     []issueLite `json:"issues"`
				Upserted   []issueLite `json:"upserted"`
			}](t, get(t, h, apiBase+path, nil))
			if hasKey(first.Issues, "NMB-77") || hasKey(first.Upserted, "NMB-77") {
				t.Fatal("the fixture no longer writes between the read and the stamp")
			}
			next := decode[deltaResponse](t, get(t, h, apiBase+"delta/?since="+first.ServerTime, nil))
			if !hasKey(next.Upserted, "NMB-77") {
				t.Fatalf("%s: the next delta since %s does not bring the row written while the answer was made", path, first.ServerTime)
			}
		})
	}
}

// Rows are stamped inside the transaction, so one that was open during the
// read commits rows older than the cursor.
func TestDeltaBringsRowsStampedBeforeTheCursorAndCommittedAfter(t *testing.T) {
	db, cfg := fixture(t)
	h := New(db, cfg)
	cursorIssue(t, db, "in an open transaction")
	time.Sleep(200 * time.Millisecond)
	got := decode[deltaResponse](t, get(t, h, apiBase+"delta/?since="+store.Now(), nil))
	if !hasKey(got.Upserted, "NMB-77") {
		t.Fatal("a row stamped 200 ms before the cursor is not sent")
	}
}

// The client takes the new rows and then drops the deleted keys.
func TestDeltaDoesNotDropAKeyThatCameBack(t *testing.T) {
	db, cfg := fixture(t)
	h := New(db, cfg)
	cursorIssue(t, db, "first")
	if _, err := db.DeleteItems(context.Background(), "jira", []string{"NMB-77"}); err != nil {
		t.Fatal(err)
	}
	cursorIssue(t, db, "back again")
	got := decode[deltaResponse](t, get(t, h, apiBase+"delta/?since="+store.Now(), nil))
	if len(got.DeletedKeys) != 0 || !hasKey(got.Upserted, "NMB-77") {
		t.Fatalf("deleted_keys = %v, upserted has it: %v", got.DeletedKeys, hasKey(got.Upserted, "NMB-77"))
	}
}

func TestDeltaSaysHowManyIssuesThereAre(t *testing.T) {
	db, cfg := fixture(t)
	h := New(db, cfg)
	all := decode[bootstrapResponse](t, get(t, h, apiBase+"bootstrap/", nil))
	got := decode[deltaResponse](t, get(t, h, apiBase+"delta/?since="+store.Now(), nil))
	if got.Total == nil || *got.Total != len(all.Issues) {
		t.Fatalf("total = %v, want %d", got.Total, len(all.Issues))
	}
}
