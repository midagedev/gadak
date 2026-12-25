package store

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/text/unicode/norm"

	"github.com/midagedev/gadak/internal/jql"
)

func seedText(t *testing.T, rows ...[4]string) *DB {
	t.Helper()
	db := openTemp(t)
	if err := db.UpsertSource(context.Background(), Source{ID: "jira", Kind: "jira"}); err != nil {
		t.Fatal(err)
	}
	b := Batch{Categories: fixtureCategories}
	for _, r := range rows {
		rec := newBundle(r[0], r[1], "Bug", r[2])
		rec.Comments = nil
		if r[3] != "" {
			rec.Comments = []Comment{{ID: r[0] + "-c", BodyText: r[3], CreatedAt: "2026-03-01T00:00:00.000Z"}}
		}
		b.Records = append(b.Records, rec)
	}
	if _, err := db.UpsertIssues(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	return db
}

func jqlKeys(t *testing.T, db *DB, q string) string {
	t.Helper()
	rows, err := db.IssueLitesMatching(context.Background(), jql.Parse(q, jql.Opts{}).Filters)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return strings.Join(keys(rows), " ")
}

// GDK-2172: every hit, in every indexed part, and only those.
func TestJQLTextGoesThroughTheIndex(t *testing.T) {
	db := seedText(t,
		[4]string{"NMB-1", "webhook retries exhausted", "", ""},
		[4]string{"NMB-2", "other", "the webhook gave up", ""},
		[4]string{"NMB-3", "간편결제 실패", "", "see webhook logs"},
		[4]string{"NMB-4", "nothing here", "", ""},
	)
	for q, want := range map[string]string{
		`text ~ webhook`:                      "NMB-1 NMB-2 NMB-3",
		`text ~ "webhook retr"`:               "NMB-1",
		`text ~ 결제`:                           "NMB-3",
		`text ~ webhook AND key in (NMB-2)`:   "NMB-2",
		`text ~ gone`:                         "",
		`text ~ "webhook (retr"`:              "NMB-1",
		`text ~ webhook AND project = NOSUCH`: "",
	} {
		got := strings.Fields(jqlKeys(t, db, q))
		for _, k := range strings.Fields(want) {
			if !containsKey(got, k) {
				t.Errorf("%s: %v, want %s", q, got, want)
			}
		}
		if len(got) != len(strings.Fields(want)) {
			t.Errorf("%s: %v, want %s", q, got, want)
		}
	}
}

// GDK-2187: brackets are punctuation, not a query language.
func TestSearchWithPunctuationKeepsPrefixes(t *testing.T) {
	db := seedText(t,
		[4]string{"NMB-1", "로그인이 자주 실패합니다 iOS 앱", "", ""},
		[4]string{"NMB-2", "retries exhausted on webhook delivery", "", ""},
	)
	for q, want := range map[string]string{
		"로그인 실패 (iOS)": "NMB-1", "webhook (retr)": "NMB-2", "(retr)": "NMB-2",
		`webhook "retr`: "NMB-2", "webhook AND (retr": "NMB-2", "webhook AND delivery": "NMB-2",
	} {
		res, err := db.Search(context.Background(), q, 10)
		if err != nil || strings.Join(res.Keys, " ") != want {
			t.Errorf("%s: %v %v, want %s", q, res.Keys, err, want)
		}
	}
}

// GDK-2187: macOS writes Hangul decomposed; the same word is the same word.
func TestSearchIgnoresUnicodeForm(t *testing.T) {
	word := "결제"
	db := seedText(t,
		[4]string{"NMB-1", norm.NFC.String("간편결제 화면"), "", ""},
		[4]string{"NMB-2", norm.NFD.String("간편결제 화면"), "", ""},
	)
	for _, q := range []string{norm.NFC.String(word), norm.NFD.String(word)} {
		res, err := db.Search(context.Background(), q, 10)
		if err != nil || len(res.Keys) != 2 || res.Matches["NMB-2"].Field != "title" {
			t.Errorf("%+q: keys %v matches %v err %v", q, res.Keys, res.Matches, err)
		}
	}
}

// GDK-2187: Ⱥ is a byte longer in lower case, İ a rune longer.
func TestSnippetSurvivesCaseThatChangesLength(t *testing.T) {
	for _, lead := range []string{"Ⱥ", strings.Repeat("Ⱥ", 200), strings.Repeat("İ", 200)} {
		text := lead + " " + strings.Repeat("word ", 30) + "NEEDLE"
		if got := makeSearchSnippet(text, "needle"); !strings.Contains(got, "NEEDLE") {
			t.Errorf("snippet of %.8q… = %q, want the match in it", text, got)
		}
	}
}

// GDK-2177: Total is what matches, not what fits.
func TestSearchTotalCountsEveryMatch(t *testing.T) {
	var rows [][4]string
	for i := range 30 {
		rows = append(rows, [4]string{fmt.Sprintf("NMB-%d", i+1), "webhook", "about NMB-1", ""})
	}
	db := seedText(t, rows...)
	for _, tc := range []struct {
		q     string
		limit int
		total int
		cut   bool
	}{
		{"webhook", 10, 30, true}, {"webhook", 30, 30, false}, {"webhook", 100, 30, false},
		{"NMB", 5, 30, true}, {"NMB-1", 5, 30, true}, {"NMB-1", 50, 30, false}, {"gone", 5, 0, false},
	} {
		res, err := db.Search(context.Background(), tc.q, tc.limit)
		if err != nil || res.Total != tc.total || res.Truncated != tc.cut {
			t.Errorf("%s limit %d: total %d truncated %v (%d keys) %v, want %d %v", tc.q, tc.limit, res.Total, res.Truncated, len(res.Keys), err, tc.total, tc.cut)
		}
	}
}

// GDK-2181, GDK-2183: a missing value sorts last whichever way the rest runs.
func TestSortDisplayPutsMissingValuesLast(t *testing.T) {
	s := func(v string) *string { return &v }
	rows := []IssueLite{
		{IssueKey: "NONE", UpdatedAt: s("2026-01-15")},
		{IssueKey: "LOW", PriorityRank: 4, Duedate: s("2026-03-01"), UpdatedAt: s("2026-01-01")},
		{IssueKey: "TOP", PriorityRank: 1, Duedate: s("2026-02-01"), UpdatedAt: s("2026-01-02")},
	}
	for q, want := range map[string]string{
		"ORDER BY priority DESC": "TOP LOW NONE", "ORDER BY priority ASC": "LOW TOP NONE", "ORDER BY priority": "TOP LOW NONE",
		"ORDER BY duedate ASC": "TOP LOW NONE", "ORDER BY duedate DESC": "LOW TOP NONE",
	} {
		list := append([]IssueLite(nil), rows...)
		SortDisplay(list, jql.Parse("project = A "+q, jql.Opts{}).Display)
		if got := strings.Join(keys(list), " "); got != want {
			t.Errorf("%s: %s, want %s", q, got, want)
		}
	}
}

// GDK-2174, GDK-2187: names resolve from the cache in one place, and a project
// name is called out because the cache holds only keys.
func TestResolveJQL(t *testing.T) {
	db := seedText(t, [4]string{"NMB-1", "one", "", ""})
	res := jql.Parse(`project = "Nimbus Mobile"`, jql.Opts{})
	if err := db.ResolveJQL(context.Background(), &res, jql.Identity{}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(res.Unsupported, " "); !strings.Contains(got, "Nimbus Mobile") || !strings.Contains(got, "key") {
		t.Errorf("project by name: unsupported %q", got)
	}
	res = jql.Parse(`project = nmb`, jql.Opts{})
	if err := db.ResolveJQL(context.Background(), &res, jql.Identity{}); err != nil || len(res.Unsupported) != 0 {
		t.Errorf("project by key: %v %v", res.Unsupported, err)
	}
}
