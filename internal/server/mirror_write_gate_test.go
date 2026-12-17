package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Every write goes to the origin first and reaches the mirror through
// internal/sync's re-read (GDK-1818). Counting routes would have to guess
// which ones mutate, so the rule is put where it cannot be missed: this
// package calls no store method that writes mirror rows. The personal rows in
// local.db are the exception the product makes, and they are named here.

// storeWriteVerb is how a *store.DB method that writes is named.
var storeWriteVerb = regexp.MustCompile(`^(Absorb|Add|Begin|Clear|Delete|Drop|Mark|Prune|Put|Record|Replace|Save|Set|Upsert)[A-Z]`)

// localWrites write local.db: personal state, exportable, no origin copy.
var localWrites = map[string]bool{
	"AbsorbDashboards": true, "AbsorbRecents": true, "AbsorbViews": true,
	"ClearLocalHistory": true, "DeleteDashboard": true, "DeleteSavedView": true,
	"DeleteRecipe": true, "PutRecipe": true, "PruneLocalHistory": true,
	"MarkFeedRead": true, "PutSavedView": true, "RecordAgentWrite": true,
	"RecordRecent": true, "RecordSearch": true, "RecordVisit": true,
	"RecordWhoAmI": true, "SaveDashboard": true, "SetFavorite": true,
	"SetLastNotifiedAt": true, "SetSearchOpened": true, "SetWatch": true,
	"AddAPIUsage": true,
}

func TestServerNeverWritesTheMirrorDirectly(t *testing.T) {
	mirror := map[string]bool{}
	for _, f := range parseDir(t, "../store") {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 {
				continue
			}
			star, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			if id, ok := star.X.(*ast.Ident); !ok || id.Name != "DB" {
				continue
			}
			if storeWriteVerb.MatchString(fn.Name.Name) && !localWrites[fn.Name.Name] {
				mirror[fn.Name.Name] = true
			}
		}
	}
	// The parse has to have found the writers for the check below to mean
	// anything.
	if !mirror["UpsertIssues"] || !mirror["DeleteItems"] {
		t.Fatalf("store parse found no mirror writers: %v", mirror)
	}

	var bad []string
	for name, f := range parseDir(t, ".") {
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && mirror[sel.Sel.Name] {
				bad = append(bad, name+": "+sel.Sel.Name)
			}
			return true
		})
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		t.Fatalf("internal/server writes mirror rows itself:\n  %s\n"+
			"Write to the origin, then let internal/sync re-read the issue or page. "+
			"If the method writes local.db, add it to localWrites.", strings.Join(bad, "\n  "))
	}
}

func parseDir(t *testing.T, dir string) map[string]*ast.File {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*ast.File{}
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		out[p] = f
	}
	return out
}
