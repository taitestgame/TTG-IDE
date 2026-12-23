package search

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"ttgide/internal/capabilities"
)

func navigateGoFile(ctx context.Context, workspace, path, displayPath, action string, args map[string]any) (string, error) {
	if !strings.EqualFold(filepath.Ext(path), ".go") || (action != "definition" && action != "references") {
		return "", fmt.Errorf("definition and references are supported for Go source files")
	}
	line, column := navigationCoordinate(args["line"]), navigationCoordinate(args["column"])
	if line < 1 || column < 1 {
		return "", fmt.Errorf("definition and references require a positive line and byte column")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := capabilities.ValidateLocalStoragePath(path); err != nil {
		return "", err
	}
	absWorkspace, err := filepath.Abs(workspace)
	if err != nil {
		return "", err
	}
	name, err := filepath.Rel(absWorkspace, path)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(absWorkspace)
	if err != nil {
		return "", err
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil {
		return "", err
	}
	const limit = 512 * 1024
	if !info.Mode().IsRegular() || info.Size() > limit {
		return "", fmt.Errorf("navigation requires a regular Go file of at most 512 KiB")
	}
	file, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !os.SameFile(info, opened) {
		return "", fmt.Errorf("Go source changed while opening it for navigation")
	}
	source, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return "", err
	}
	if len(source) > limit {
		return "", fmt.Errorf("Go source exceeds the navigation size limit")
	}
	fset := token.NewFileSet()
	node, err := parser.ParseFile(fset, displayPath, source, parser.SkipObjectResolution)
	if err != nil {
		return "", fmt.Errorf("cannot parse Go source: %w", err)
	}
	infoTypes := &types.Info{Defs: make(map[*ast.Ident]types.Object), Uses: make(map[*ast.Ident]types.Object)}
	// No importer or external process. Imported and other-file symbols may remain unresolved.
	config := types.Config{Error: func(error) {}}
	_, _ = config.Check(node.Name.Name, fset, []*ast.File{node}, infoTypes)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var selected *ast.Ident
	ast.Inspect(node, func(n ast.Node) bool {
		ident, ok := n.(*ast.Ident)
		if !ok || selected != nil {
			return selected == nil
		}
		p := fset.PositionFor(ident.Pos(), false)
		if p.Line == line && column >= p.Column && column-p.Column < len(ident.Name) {
			selected = ident
		}
		return true
	})
	if selected == nil {
		return "", fmt.Errorf("no Go symbol at %d:%d", line, column)
	}
	object := infoTypes.ObjectOf(selected)
	if object == nil || !object.Pos().IsValid() {
		return "", fmt.Errorf("no definition resolved in this Go file at %d:%d", line, column)
	}
	locations := []token.Pos{object.Pos()}
	if action == "references" {
		locations = locations[:0]
		for ident, ref := range infoTypes.Uses {
			if ref == object {
				locations = append(locations, ident.Pos())
			}
		}
		slices.Sort(locations)
	}
	var result strings.Builder
	fmt.Fprintf(&result, "%s of %s in this Go file (%d)\n", action, object.Name(), len(locations))
	for _, pos := range locations[:min(len(locations), 100)] {
		p := fset.PositionFor(pos, false)
		fmt.Fprintf(&result, "%s:%d:%d\n", p.Filename, p.Line, p.Column)
	}
	if len(locations) > 100 {
		result.WriteString("Showing the first 100 locations.\n")
	}
	return result.String(), nil
}

func navigationCoordinate(value any) int {
	switch n := value.(type) {
	case int:
		return n
	case float64:
		if n > 0 && n <= 1<<30 && n == float64(int(n)) {
			return int(n)
		}
	}
	return 0
}
