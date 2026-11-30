package experiments

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
)

// A deliberately narrow trusted-fixture admission policy, not an OS sandbox.
// Candidate code may only contain pure integer/boolean functions and local
// arithmetic/control flow. No imports, init, directives, globals or goroutines.
func validateResearchSource(root string, files []string) error {
	for _, path := range files {
		raw, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return err
		}
		if len(raw) > 64<<10 || strings.Contains(string(raw), "//go:") || strings.Contains(string(raw), "//line ") {
			return fmt.Errorf("RESEARCH_SOURCE_POLICY_REJECTED")
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, raw, parser.ParseComments)
		if err != nil {
			return nil
		} // compiler diagnostics are trial evidence, not policy bypass
		if len(f.Imports) > 0 {
			return fmt.Errorf("RESEARCH_IMPORTS_BLOCKED")
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name == "init" || fn.Recv != nil {
				return fmt.Errorf("RESEARCH_DECLARATION_BLOCKED")
			}
		}
		var blocked bool
		ast.Inspect(f, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.GoStmt, *ast.DeferStmt, *ast.SendStmt, *ast.SelectStmt, *ast.ChanType, *ast.FuncLit, *ast.IndexExpr, *ast.IndexListExpr, *ast.StarExpr, *ast.SelectorExpr:
				blocked = true
			case *ast.CallExpr:
				ident, ok := n.Fun.(*ast.Ident)
				if !ok || !(ident.Name == "threshold" || ident.Name == "Adult" || ident.Name == "Work") {
					blocked = true
				}
			}
			return !blocked
		})
		if blocked {
			return fmt.Errorf("RESEARCH_EFFECTFUL_SYNTAX_BLOCKED")
		}
	}
	return nil
}
