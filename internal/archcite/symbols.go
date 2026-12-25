package archcite

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// symbolCiteRe matches path#Symbol, path#Type.Member and path#"text", the
// path being a file with an extension. Same consuming boundary as citeRe, so
// a URL's path never matches.
var symbolCiteRe = regexp.MustCompile(
	`(?:^|[^A-Za-z0-9_./@-])((?:[A-Za-z0-9_.@-]+/)*[A-Za-z0-9_][A-Za-z0-9_.-]*\.([A-Za-z0-9]+))#("[^"]*"?|[A-Za-z_$][\w$]*(?:\.[A-Za-z_$][\w$]*)?)`)

// lineCiteRe matches path:line, with or without a backtick between the two.
var lineCiteRe = regexp.MustCompile(
	"[A-Za-z0-9_][A-Za-z0-9_./@-]*\\.(?:go|ts|js|mjs|svelte|rs|sh|py|ps1|c|h|swift|kt|qml|css|html|sql|md|json|toml|txt|ya?ml)`?[:：][0-9]+")

// externalRepos are the first path segments that name another repository.
// Its source is not in this tree, so these citations are read by people only.
var externalRepos = map[string]string{
	"issuetap": "the built-in tracker's module, at the version go.mod pins",
	"wails":    "the desktop shell's module, at the version desktop/go.mod pins",
}

// fragmentExts are the files whose #name is a link's fragment (a heading, an
// image variant), not a symbol.
var fragmentExts = map[string]bool{"md": true, "html": true, "svg": true}

// symbolCitation is one path#Symbol citation. Text is set, and Symbol empty,
// for the path#"text" form; Text keeps its quotes.
type symbolCitation struct {
	Path, Ext, Symbol, Text string
}

func symbolCitations(line string) []symbolCitation {
	var out []symbolCitation
	for _, m := range symbolCiteRe.FindAllStringSubmatch(line, -1) {
		c := symbolCitation{Path: m[1], Ext: m[2]}
		if strings.HasPrefix(m[3], `"`) {
			c.Text = m[3]
		} else {
			c.Symbol = m[3]
		}
		out = append(out, c)
	}
	return out
}

// declRe says how a language other than Go declares a name, %s being the
// name; memberRe how a type holds a member.
var (
	scriptDecl = `(?m)^\s*(?:export\s+)?(?:default\s+)?(?:declare\s+)?(?:abstract\s+)?(?:async\s+)?(?:function\s*\*?|class|interface|type|(?:const\s+)?enum|const|let|var)\s+%s(?:[^\w$]|$)`
	declRe     = map[string]string{
		"ts":     scriptDecl,
		"js":     scriptDecl,
		"mjs":    scriptDecl,
		"svelte": scriptDecl,
		"rs":     `(?m)^\s*(?:pub(?:\([^)]*\))?\s+)?(?:(?:async|const|unsafe|extern\s+"[^"]*")\s+)*(?:fn|struct|enum|trait|union|type|mod|const|static(?:\s+mut)?|macro_rules!)\s+%s\b`,
		"sh":     `(?m)^\s*(?:function\s+%[1]s\b|%[1]s\s*\(\))`,
		"py":     `(?m)^\s*(?:async\s+)?(?:def|class)\s+%s\b`,
	}
	memberRe = `(?m)^\s+(?:(?:public|private|protected|static|readonly|async|get|set)\s+)*#?%s\s*[?!]?\s*[(:=<]`
)

// checker resolves citations against the tree at root, parsing each cited
// file once.
type checker struct {
	root  string
	goSym map[string]map[string]bool
}

func newChecker(root string) *checker {
	return &checker{root: root, goSym: map[string]map[string]bool{}}
}

// check says what is wrong with a citation written in the file from (relative
// to root), or "" when the symbol is there. A path is read from the root,
// then from the citing file's own directory.
func (ck *checker) check(from string, c symbolCitation) string {
	first, _, nested := strings.Cut(c.Path, "/")
	if _, ok := externalRepos[first]; ok && nested {
		return ""
	}
	if c.Text == "" && fragmentExts[c.Ext] {
		return ""
	}
	file := filepath.Join(ck.root, filepath.FromSlash(c.Path))
	src, err := os.ReadFile(file)
	if err != nil {
		file = filepath.Join(ck.root, filepath.Dir(filepath.FromSlash(from)), filepath.FromSlash(c.Path))
		if src, err = os.ReadFile(file); err != nil {
			return "no such file"
		}
	}
	if c.Text != "" {
		text, closed := strings.CutSuffix(c.Text[1:], `"`)
		switch {
		case !closed || text == "":
			return "quoted text must open and close on one line"
		case !strings.Contains(string(src), text):
			return "the file does not contain " + c.Text
		}
		return ""
	}
	if c.Ext == "go" {
		syms, err := ck.goSymbols(file, src)
		if err != nil {
			return err.Error()
		}
		if !syms[c.Symbol] {
			return "the file declares no " + c.Symbol
		}
		return ""
	}
	decl, ok := declRe[c.Ext]
	if !ok {
		return `a ` + c.Ext + ` file has no symbols here — cite path#"text" or the bare path`
	}
	name, member, isMember := strings.Cut(c.Symbol, ".")
	found := regexp.MustCompile(fmt.Sprintf(decl, regexp.QuoteMeta(name))).Match(src)
	if found && isMember {
		found = declRe[c.Ext] == scriptDecl &&
			regexp.MustCompile(fmt.Sprintf(memberRe, regexp.QuoteMeta(member))).Match(src)
	}
	if !found {
		return "the file declares no " + c.Symbol
	}
	return ""
}

// goSymbols is every top-level name of a Go file, and Type.Member for its
// methods, struct fields and interface methods.
func (ck *checker) goSymbols(file string, src []byte) (map[string]bool, error) {
	if s, ok := ck.goSym[file]; ok {
		return s, nil
	}
	f, err := parser.ParseFile(token.NewFileSet(), file, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	syms := map[string]bool{}
	members := func(typ string, fl *ast.FieldList) {
		for _, field := range fl.List {
			for _, n := range field.Names {
				syms[typ+"."+n.Name] = true
			}
		}
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if recv := receiverName(d); recv != "" {
				syms[recv+"."+d.Name.Name] = true
			} else {
				syms[d.Name.Name] = true
			}
		case *ast.GenDecl:
			for _, sp := range d.Specs {
				switch sp := sp.(type) {
				case *ast.ValueSpec:
					for _, n := range sp.Names {
						syms[n.Name] = true
					}
				case *ast.TypeSpec:
					syms[sp.Name.Name] = true
					switch t := sp.Type.(type) {
					case *ast.StructType:
						members(sp.Name.Name, t.Fields)
					case *ast.InterfaceType:
						members(sp.Name.Name, t.Methods)
					}
				}
			}
		}
	}
	ck.goSym[file] = syms
	return syms, nil
}

func receiverName(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return ""
	}
	t := d.Recv.List[0].Type
	if p, ok := t.(*ast.StarExpr); ok {
		t = p.X
	}
	switch g := t.(type) { // a generic receiver: T[K]
	case *ast.IndexExpr:
		t = g.X
	case *ast.IndexListExpr:
		t = g.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// datedDocs are the records of a day: what they cite was true then, and they
// are not rewritten. Every other Markdown file is a living document.
var datedDocs = []string{
	"docs/research/",
	"docs/decisions/",
	"docs/audits/",
	"docs/project/AUDIT_LOG.md",
	"artifacts/",
	"CHANGELOG", // three editions
	"contrib/raycast/CHANGELOG.md",
}

// livingDoc reports whether rel, slash-separated from the root, is a document
// that must stay true of the code.
func livingDoc(rel string) bool {
	if !strings.HasSuffix(rel, ".md") {
		return false
	}
	for _, p := range datedDocs {
		if strings.HasPrefix(rel, p) {
			return false
		}
	}
	// specs/000-product is the contract; the numbered ones after it are the
	// plans of one feature.
	return !strings.HasPrefix(rel, "specs/") || strings.HasPrefix(rel, "specs/000-product/")
}
