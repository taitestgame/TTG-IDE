package impact

import (
	"go/ast"
	"go/types"
)

// Package initializers and stored function references belong to the file node.
// No package execution/initialization is performed by the analyzer.
func (x *index) globalReferences(u *unit, decl ast.Decl, owner string) {
	called := map[*ast.Ident]bool{}
	ast.Inspect(decl, func(n ast.Node) bool {
		if x.ctx.Err() != nil {
			return false
		}
		if lit, ok := n.(*ast.FuncLit); ok {
			x.unknown(lit, "closure initializer", "NESTED_FUNCTION_BODY_NOT_INDEXED")
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if tv, ok := u.pkg.info.Types[call.Fun]; ok && tv.IsType() {
			return true
		}
		fun := call.Fun
		for {
			switch e := fun.(type) {
			case *ast.ParenExpr:
				fun = e.X
			case *ast.IndexExpr:
				fun = e.X
			case *ast.IndexListExpr:
				fun = e.X
			default:
				goto resolved
			}
		}
	resolved:
		var id *ast.Ident
		switch e := fun.(type) {
		case *ast.Ident:
			id = e
		case *ast.SelectorExpr:
			id = e.Sel
			if sel := u.pkg.info.Selections[e]; sel != nil {
				if _, dynamic := sel.Recv().Underlying().(*types.Interface); dynamic {
					x.unknown(call, e.Sel.Name, "INTERFACE_OR_DYNAMIC_DISPATCH in initializer")
					return true
				}
			}
		}
		if id == nil {
			x.unknown(call, "initializer", "UNRESOLVED_OR_FUNCTION_VALUE")
			return true
		}
		called[id] = true
		obj := u.pkg.info.Uses[id]
		if _, ok := obj.(*types.Builtin); ok {
			return true
		}
		if _, ok := obj.(*types.TypeName); ok {
			return true
		}
		if fn, ok := obj.(*types.Func); ok {
			if target := x.objects[fn.Origin()]; target != "" {
				x.edge(Edge{owner, target, "CALLS", x.location(call.Pos(), call.End()), "go/types package initializer call", "STATIC_RESOLVED"})
				return true
			}
		}
		x.unknown(call, id.Name, "EXTERNAL_OR_UNRESOLVED_INITIALIZER")
		return true
	})
	ast.Inspect(decl, func(n ast.Node) bool {
		if x.ctx.Err() != nil {
			return false
		}
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		id, ok := n.(*ast.Ident)
		if !ok || called[id] {
			return true
		}
		if fn, ok := u.pkg.info.Uses[id].(*types.Func); ok {
			if target := x.objects[fn.Origin()]; target != "" {
				x.edge(Edge{owner, target, "REFERENCES", x.location(id.Pos(), id.End()), "go/types package-level static reference", "STATIC_RESOLVED"})
			}
		}
		return true
	})
}
