package archcite

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestCitations(t *testing.T) {
	cases := []struct {
		name string
		text string
		want []string
	}{
		{"symbol citation in parens", "The session rule is retro's (internal/retro/retro.go SessionGap):", []string{"internal/retro/retro.go"}},
		{"multi-dot extension", "lockstep with web/src/lib/done-words.test.ts)", []string{"web/src/lib/done-words.test.ts"}},
		{"trailing line number stops the path", "--open flag (cmd/gadak/retro.go:23 pre-move)", []string{"cmd/gadak/retro.go"}},
		{"extensionless web path", "imports web/src/lib/view-config directly", []string{"web/src/lib/view-config"}},
		{"dead path is still extracted — the gate flags it", "see internal/nope/missing.go for why", []string{"internal/nope/missing.go"}},
		{"import path: slash before root blocks", `"github.com/midagedev/gadak/internal/jql"`, nil},
		{"word ending in cmd does not match", "recmd/gadak internal/store", []string{"internal/store"}},
		{"module path before root blocks", "v3/internal/webview2 errors", nil},
		{"root alone", "in internal/store", []string{"internal/store"}},
	}
	for _, tc := range cases {
		got := citations(tc.text, 1)
		var paths []string
		for _, c := range got {
			paths = append(paths, c.Path)
		}
		if strings.Join(paths, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: citations(%q) = %v; want %v", tc.name, tc.text, paths, tc.want)
		}
	}
}

func TestCitationsLineNumbers(t *testing.T) {
	text := "first line cites internal/retro/retro.go\nsecond line cites nothing\nthird cites internal/store/flow.go"
	got := citations(text, 10)
	if len(got) != 2 {
		t.Fatalf("got %d citations; want 2", len(got))
	}
	if got[0].Path != "internal/retro/retro.go" || got[0].Line != 10 {
		t.Errorf("first: %+v", got[0])
	}
	if got[1].Path != "internal/store/flow.go" || got[1].Line != 12 {
		t.Errorf("second: %+v", got[1])
	}
}

// TestCitedExists exercises the gate's resolution rules against a synthetic
// tree, including the rows the gate flags: a file citation whose file is not
// there is dead no matter what directory the trailing dot-stripping would
// find, and a symbol citation needs its package directory to exist.
func TestCitedExists(t *testing.T) {
	root := t.TempDir()
	mkdir := func(p string) {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(p)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	touch := func(p string) {
		mkdir(filepath.Dir(p))
		if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(p)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mkdir("internal/pairing")
	mkdir("web/src/lib")
	touch("internal/retro/retro.go")
	touch("web/src/lib/view-config.ts")

	cases := []struct {
		cite string
		want bool
	}{
		{"internal/retro/retro.go", true},
		{"internal/retro/parse.go", false}, // dead file — the GDK-1569 class
		{"internal/pairing.Offer", true},   // pkg.Symbol: dir exists
		{"internal/pairing.Gone", true},    // pkg.Symbol is checked to the package; path#Symbol is the form that checks further
		{"web/src/lib/view-config", true},  // extensionless: +.ts exists
		{"web/src/lib/absent", false},      // no +.ts/.js/.svelte
		{"internal/jql/jql.go", false},     // .go means file: never symbol-stripped
		{"internal/retro", true},           // directory citation
	}
	for _, tc := range cases {
		if got := citedExists(root, tc.cite); got != tc.want {
			t.Errorf("citedExists(%q) = %v; want %v", tc.cite, got, tc.want)
		}
	}
}

// fileExts are the extensions a citation's last segment is read as a file
// by. Anything else with a dot is a Go symbol tail (internal/pairing.Offer)
// whose base should be a package directory.
var fileExts = map[string]bool{
	"go": true, "ts": true, "js": true, "svelte": true,
	"md": true, "json": true, "sql": true,
}

// citedExists reports whether cite names something in the tree at root:
// the path as written, a package directory plus symbol, or an extensionless
// web import with a .ts/.js/.svelte twin.
func citedExists(root, cite string) bool {
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(cite))); err == nil {
		return true
	}
	last := cite[strings.LastIndex(cite, "/")+1:]
	dot := strings.LastIndex(last, ".")
	if dot > 0 {
		if fileExts[last[dot+1:]] {
			return false // a file citation; the file is not there
		}
		base := cite[:len(cite)-len(last)+dot]
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(base)))
		return err == nil
	}
	for _, ext := range []string{".ts", ".js", ".svelte"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(cite+ext))); err == nil {
			return true
		}
	}
	return false
}

// crossRepo holds paths this tree rightly does not have: another repository's
// internal/ tree, or a path named to say that it is gone. New entries need the same one-line reason;
// anything else must exist here or the gate is red.
var crossRepo = map[string]string{
	"internal/selfupdate":                         "a package that is gone; FACT_LEDGER.md names it to say so",
	"internal/validators/registries/mcpb.go":      "modelcontextprotocol/registry's file (tools/mcpb/build.sh)",
	"internal/fixtures.Doc":                       "issuetap's package (internal/migrate cites issuetap's YAML contract)",
	"internal/jql/jql.go":                         "issuetap's file (internal/sync watermark test cites issuetap's jql.go; gadak's internal/jql has no jql.go)",
	"internal/webview2":                           "wails/v3's package (desktop/main.go: unexported wails errors)",
	"internal/assetserver/assetserver_webview.go": "wails/v3's file (desktop/main.go: the synthetic TEST-NET peer)",
}

// citingLine is one line that may hold citations: a code comment's, or a
// living document's.
type citingLine struct {
	rel  string // the citing file, slash-separated from the root
	line int
	text string
	doc  bool
}

func (l citingLine) at() string { return fmt.Sprintf("%s:%d", l.rel, l.line) }

var skipDirs = map[string]bool{
	".git": true, ".claude": true, ".tmp": true, "vendor": true,
	"node_modules": true, "dist": true, "build": true, "testdata": true,
	"scratch": true, "coverage": true, "playwright-report": true, "test-results": true,
}

func repoRoot() string {
	_, thisFile, _, _ := runtime.Caller(0)
	return filepath.Dir(filepath.Dir(filepath.Dir(thisFile))) // internal/archcite → repo root
}

// readCitingLines reads the whole tree. Go comments come through go/parser,
// so strings never match; the other languages are read line by line, a
// comment being a line whose trimmed form starts with the language's marker.
// Living documents are read whole.
func readCitingLines(root string) ([]citingLine, error) {
	slashes, hash := []string{"//", "*", "/*"}, []string{"#"}
	markers := map[string][]string{
		".ts": slashes, ".js": slashes, ".mjs": slashes, ".svelte": slashes, ".rs": slashes,
		".sh": hash, ".py": hash, ".yml": hash,
	}
	var out []citingLine
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if filepath.Ext(rel) == ".go" {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
			if err != nil {
				return err
			}
			for _, group := range f.Comments {
				for _, cm := range group.List {
					first := fset.Position(cm.Pos()).Line
					for i, l := range strings.Split(cm.Text, "\n") {
						out = append(out, citingLine{rel: rel, line: first + i, text: l})
					}
				}
			}
			return nil
		}
		doc, marks := livingDoc(rel), markers[filepath.Ext(rel)]
		if !doc && marks == nil {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, l := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(l)
			if doc || slices.ContainsFunc(marks, func(m string) bool { return strings.HasPrefix(trimmed, m) }) {
				out = append(out, citingLine{rel: rel, line: i + 1, text: l, doc: doc})
			}
		}
		return nil
	})
	return out, err
}

// treeLines is readCitingLines of this repository, once for the gates below.
var treeLines = sync.OnceValues(func() ([]citingLine, error) {
	return readCitingLines(repoRoot())
})

func citingLines(t *testing.T) []citingLine {
	t.Helper()
	lines, err := treeLines()
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

// TestCitedRepoPathsExist is the gate on paths: every citation of a cmd/,
// internal/ or web/src/ path, in a comment or a living document, names a path
// that exists in this tree.
//
// FAIL-first note, stated rather than shown: this gate's red state is the
// renamed-or-deleted-file class, which the tree currently has none of —
// the four dead citations of GDK-1569 pointed at files that still exist
// and were fixed as part of that issue. TestCitedExists's false rows are
// the demonstration that the checker flags the class it claims to.
func TestCitedRepoPathsExist(t *testing.T) {
	root := repoRoot()
	var missing []string
	for _, l := range citingLines(t) {
		for _, c := range citations(l.text, l.line) {
			if _, other := crossRepo[c.Path]; !other && !citedExists(root, c.Path) {
				missing = append(missing, fmt.Sprintf("%s: cites %s — %s", l.at(), c.Path, c.Text))
			}
		}
	}
	if len(missing) > 0 {
		t.Fatalf("dead repo-path citations (fix the sentence, or add a crossRepo entry with a reason):\n%s",
			strings.Join(missing, "\n"))
	}
}

// TestCitedSymbolsExist is the gate on symbols: path#Symbol names something
// the file declares, and path#"text" something it contains (GDK-2239).
func TestCitedSymbolsExist(t *testing.T) {
	ck := newChecker(repoRoot())
	var bad []string
	for _, l := range citingLines(t) {
		for _, c := range symbolCitations(l.text) {
			if why := ck.check(l.rel, c); why != "" {
				bad = append(bad, fmt.Sprintf("%s: %s — %s", l.at(), c.Path, why))
			}
		}
	}
	if len(bad) > 0 {
		t.Fatalf("citations of a symbol that is not there (read the sentence against the code of today, then cite what makes it true):\n%s",
			strings.Join(bad, "\n"))
	}
}

// TestLivingDocsCiteNoLines: a line number is wrong after the next commit to
// the file and nothing can tell, which is how over 100 of them came to point
// at something else (GDK-2239).
func TestLivingDocsCiteNoLines(t *testing.T) {
	var bad []string
	for _, l := range citingLines(t) {
		if l.doc {
			for _, m := range lineCiteRe.FindAllString(l.text, -1) {
				bad = append(bad, l.at()+": "+m)
			}
		}
	}
	if len(bad) > 0 {
		t.Fatalf("living documents cite path#Symbol, or path#\"text\" where a file has no symbols, never path:line:\n%s",
			strings.Join(bad, "\n"))
	}
}
