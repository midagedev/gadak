//go:build sourcelint

package archlint

import (
	"go/ast"
	"path/filepath"
	"strings"
	"testing"
)

// TestOnlyUpdateSavesConfig keeps config.Update the one way to change a stored
// config.json. Save writes the whole document from memory, so a process that
// read it earlier puts back everything changed since (GDK-2189).
func TestOnlyUpdateSavesConfig(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if err := Walk(root, func(f *File) error {
		if strings.HasSuffix(f.Rel, "_test.go") || strings.HasPrefix(f.Rel, "internal/config/") ||
			f.Rel == "internal/workspace/export_test_helpers.go" {
			return nil
		}
		file, fset, err := f.AST()
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 0 {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Save" {
				t.Errorf("%s:%d: Save() outside internal/config — change a stored config with Update", f.Rel, fset.Position(call.Pos()).Line)
			}
			return true
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
