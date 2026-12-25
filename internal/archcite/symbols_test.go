package archcite

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCheckSymbolCitation runs the checker over a synthetic tree, the red
// rows included: a removed symbol, a misspelt one, a file that is gone.
func TestCheckSymbolCitation(t *testing.T) {
	root := t.TempDir()
	for rel, src := range map[string]string{
		"internal/a/a.go": `package a

const Limit = 3

var x, table = 1, 2

type Client struct{ Base string }

type Reader interface{ Read() error }

type box[T any] struct{}

func New() *Client { local := 1; _ = local; return nil }

func (c *Client) Search() {}

func (b *box[T]) open() {}
`,
		"web/src/lib/v.ts": `export const COMMANDS = []
export interface ViewDisplay {
  layout?: string
}
export async function load() {}
// function commentedOut() {}
`,
		"web/src/D.svelte":  "<script lang=\"ts\">\n  let open = false\n</script>\n<a href={url}>x</a>\n",
		"mobile/lib.rs":     "pub(crate) async fn pair() {}\nstruct Shell;\n",
		"tools/run.sh":      "seed() {\n  :\n}\n",
		"tools/slowest":     "",
		"tools/c.py":        "def main():\n    pass\n",
		"ci.yml":            "- name: Race tests\n",
		"contrib/x/bar.go":  "package x\n\nfunc Near() {}\n",
		"docs/page.md":      "## A heading\n",
		"docs/wordmark.svg": "",
	} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ck := newChecker(root)
	for _, tc := range []struct {
		cite string
		want string // part of what is wrong; "" when the citation holds
	}{
		{"internal/a/a.go#New", ""},
		{"internal/a/a.go#Limit", ""},
		{"internal/a/a.go#table", ""},
		{"internal/a/a.go#Client", ""},
		{"internal/a/a.go#Client.Search", ""},
		{"internal/a/a.go#Client.Base", ""},
		{"internal/a/a.go#Reader.Read", ""},
		{"internal/a/a.go#box.open", ""},
		{"internal/a/a.go#Nwe", "declares no Nwe"},
		{"internal/a/a.go#Search", "declares no Search"}, // a method is cited with its type
		{"internal/a/a.go#Client.Removed", "declares no Client.Removed"},
		{"internal/a/a.go#local", "declares no local"},
		{"internal/a/gone.go#New", "no such file"},
		{"web/src/lib/v.ts#COMMANDS", ""},
		{"web/src/lib/v.ts#load", ""},
		{"web/src/lib/v.ts#ViewDisplay.layout", ""},
		{"web/src/lib/v.ts#ViewDisplay.gone", "declares no ViewDisplay.gone"},
		{"web/src/lib/v.ts#COMMAND", "declares no COMMAND"},
		{"web/src/lib/v.ts#commentedOut", "declares no commentedOut"},
		{"web/src/D.svelte#open", ""},
		{`web/src/D.svelte#"href={url}"`, ""},
		{`web/src/D.svelte#"href={gone}"`, "does not contain"},
		{`web/src/D.svelte#"href=`, "on one line"},
		{"mobile/lib.rs#pair", ""},
		{"mobile/lib.rs#Shell", ""},
		{"mobile/lib.rs#unpair", "declares no unpair"},
		{"tools/run.sh#seed", ""},
		{"tools/run.sh#see", "declares no see"},
		{"tools/c.py#main", ""},
		{`ci.yml#"Race tests"`, ""},
		{"ci.yml#Race", "has no symbols"},
		{"bar.go#Near", ""}, // beside the citing file
		{`docs/page.md#"A heading"`, ""},
		{"docs/page.md#a-heading", ""},        // a link's fragment
		{"docs/wordmark.svg#gh-dark", ""},     // likewise
		{"issuetap/internal/api.go#Gone", ""}, // another repository
	} {
		cs := symbolCitations("see `" + tc.cite + "`, which")
		if len(cs) != 1 {
			// An unclosed quote swallows the rest of the line; it is still one.
			t.Errorf("%s: %d citations, want 1", tc.cite, len(cs))
			continue
		}
		got := ck.check("contrib/x/README.md", cs[0])
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.cite, got, tc.want)
		}
	}
	if cs := symbolCitations("https://github.com/o/r/blob/main/a.go#L10 and issue #12"); len(cs) != 0 {
		t.Errorf("a URL is not a citation: %v", cs)
	}
}

func TestLineCitations(t *testing.T) {
	for text, want := range map[string]string{
		"(`internal/a/a.go:12`)":        "internal/a/a.go:12",
		"(`a.go`:12)":                   "a.go`:12",
		"`docs/NETWORK.md:21-28`":       "docs/NETWORK.md:21",
		"`internal/a/a.go#New`":         "",
		"`gadak.localhost:7777`":        "",
		"the `file:line` of a finding":  "",
		"version 3.0: 14 rows, v0.22:3": "",
	} {
		if got := lineCiteRe.FindString(text); got != want {
			t.Errorf("%s: %q, want %q", text, got, want)
		}
	}
}

func TestLivingDoc(t *testing.T) {
	for rel, want := range map[string]bool{
		"docs/SUPPORT_MATRIX.md":            true,
		"docs/project/FACT_LEDGER.md":       true,
		"internal/linear/MAPPING.md":        true,
		"a/new/README.md":                   true,
		"specs/000-product/data-model.md":   true,
		"specs/014-x/plan.md":               false,
		"docs/decisions/0007-jql-subset.md": false,
		"docs/research/terminal.md":         false,
		"docs/project/AUDIT_LOG.md":         false,
		"CHANGELOG.ko.md":                   false,
	} {
		if got := livingDoc(rel); got != want {
			t.Errorf("livingDoc(%s) = %v, want %v", rel, got, want)
		}
	}
}
