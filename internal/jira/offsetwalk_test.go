package jira

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"
)

type walkRow struct{ id, updated string }

// movingServer pages rows by startAt and lets move change them after each
// answer, which is where a sync spends its time.
func movingServer(t *testing.T, rows []walkRow, pageCap int, move func(answered int, rows []walkRow) []walkRow) (*Client, *int) {
	t.Helper()
	asked := 0
	return serverTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Start int `json:"startAt"`
			Max   int `json:"maxResults"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		from := min(body.Start, len(rows))
		issues := []map[string]any{}
		for _, row := range rows[from:min(from+min(body.Max, pageCap), len(rows))] {
			issues = append(issues, map[string]any{"id": row.id, "key": "A-" + row.id, "fields": map[string]any{"updated": row.updated}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"issues": issues, "startAt": from, "total": len(rows)})
		asked++
		if asked > 1000 {
			t.Fatal("the walk does not end")
		}
		rows = move(asked, rows)
	})), &asked
}

// Jira Server pages by row number. When a row already read leaves its place,
// every later one moves forward and one used to fall between two pages: a
// change never mirrored, or, in the reconcile key scan, a live issue deleted.
func TestServerSearchKeepsRowsWhenTheListingMoves(t *testing.T) {
	still := func(_ int, rows []walkRow) []walkRow { return rows }
	first := func(rows []walkRow) []walkRow { return slices.Clone(rows[1:]) }
	for name, c := range map[string]struct {
		n, pageCap int
		move       func(int, []walkRow) []walkRow
		requests   int // 0: not pinned
	}{
		"nothing moves": {n: 250, pageCap: 100, move: still, requests: 3},
		"one row is deleted": {n: 250, pageCap: 100, move: func(n int, r []walkRow) []walkRow {
			if n == 1 {
				return first(r)
			}
			return r
		}},
		"most of it is deleted": {n: 150, pageCap: 100, move: func(n int, r []walkRow) []walkRow {
			if n == 1 {
				return slices.Clone(r[60:])
			}
			return r
		}},
		"a row changes and goes to the end, after every answer": {n: 250, pageCap: 100, move: func(n int, r []walkRow) []walkRow {
			return append(first(r), walkRow{r[0].id, "2026-08-02T00:00:00.000+0000 " + strconv.Itoa(n)})
		}},
		"one row a page": {n: 7, pageCap: 1, move: still, requests: 7},
	} {
		t.Run(name, func(t *testing.T) {
			rows := make([]walkRow, c.n)
			for i := range rows {
				rows[i] = walkRow{strconv.Itoa(i), "2026-08-01T00:00:00.000+0000"}
			}
			client, asked := movingServer(t, rows, c.pageCap, c.move)
			got, ids := map[walkRow]int{}, map[string]bool{}
			if err := client.Search(context.Background(), "ORDER BY created ASC", []string{"updated"}, false, func(page []Issue) error {
				for _, i := range page {
					got[walkRow{i.ID, i.Fields.Updated}]++
					ids[i.ID] = true
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if len(ids) != c.n {
				t.Errorf("%d of %d rows were delivered", len(ids), c.n)
			}
			for row, times := range got {
				if times > 1 {
					t.Errorf("row %v was delivered %d times", row, times)
				}
			}
			if c.requests > 0 && *asked != c.requests {
				t.Errorf("%d requests, want %d", *asked, c.requests)
			}
		})
	}
}
