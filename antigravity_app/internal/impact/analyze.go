package impact

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	fsTools "ttgide/internal/capabilities/tools/fs"
	"unicode"
	"unicode/utf16"
)

type unit struct {
	sourceFile
	ast *ast.File
	pkg *group
}
type group struct {
	path, name, dir, moduleDir string
	files                      []*unit
	info                       *types.Info
	pkg                        *types.Package
	checking                   bool
}
type index struct {
	ctx         context.Context
	fset        *token.FileSet
	groups      map[string]*group
	units       []*unit
	nodes       map[string]Node
	edges       []Edge
	objects     map[types.Object]string
	decls       map[*ast.FuncDecl]string
	fileIDs     map[string]string
	testMeta    map[string]Test
	unresolved  []Unresolved
	diagnostics []string
	truncated   bool
}

func (x *index) location(pos, end token.Pos) Location {
	p := x.fset.PositionFor(pos, false)
	e := x.fset.PositionFor(end, false)
	return Location{p.Filename, p.Line, p.Column, e.Line}
}
func (x *index) addNode(n Node) string {
	if _, ok := x.nodes[n.ID]; ok {
		return n.ID
	}
	if len(x.nodes) >= maxIndexNodes {
		x.truncated = true
		return ""
	}
	x.nodes[n.ID] = n
	return n.ID
}
func (x *index) edge(e Edge) {
	if e.Source == "" || e.Target == "" {
		return
	}
	if len(x.edges) >= maxIndexEdges {
		x.truncated = true
		return
	}
	x.edges = append(x.edges, e)
}
func (x *index) unknown(n ast.Node, name, reason string) {
	if len(x.unresolved) < 200 {
		x.unresolved = append(x.unresolved, Unresolved{name, reason, x.location(n.Pos(), n.End())})
	} else {
		x.truncated = true
	}
}
func (x *index) Import(path string) (*types.Package, error) {
	if e := x.ctx.Err(); e != nil {
		return nil, e
	}
	if g := x.groups[path]; g != nil {
		return x.check(g)
	}
	return nil, fmt.Errorf("EXTERNAL_TYPE_INFORMATION_UNAVAILABLE: %s; offline V1 never launches go tooling or downloads dependencies", path)
}
func (x *index) check(g *group) (*types.Package, error) {
	if g.pkg != nil {
		return g.pkg, nil
	}
	if g.checking {
		return nil, fmt.Errorf("import cycle: %s", g.path)
	}
	g.checking = true
	defer func() { g.checking = false }()
	g.info = &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Types: map[ast.Expr]types.TypeAndValue{}}
	files := make([]*ast.File, 0, len(g.files))
	for _, u := range g.files {
		files = append(files, u.ast)
	}
	c := types.Config{Importer: x, Error: func(e error) {
		if len(x.diagnostics) < 80 {
			x.diagnostics = append(x.diagnostics, e.Error())
		}
	}, Sizes: types.SizesFor("gc", buildArch())}
	p, err := c.Check(g.path, x.fset, files, g.info)
	g.pkg = p
	return p, err
}
func symbolID(kind, path, name string, line int) string {
	return kind + ":" + digest([]byte(fmt.Sprintf("%s:%s:%d", path, name, line)))[:24]
}
func declaredTest(u *unit, f *ast.FuncDecl) bool {
	if !strings.HasSuffix(u.path, "_test.go") || f.Recv != nil || f.Type.Results != nil {
		return false
	}
	name := f.Name.Name
	if strings.HasPrefix(name, "Example") {
		return f.Type.Params != nil && len(f.Type.Params.List) == 0
	}
	if !strings.HasPrefix(name, "Test") || len(name) <= 4 || unicode.IsLower([]rune(name[4:])[0]) || f.Type.Params == nil || len(f.Type.Params.List) != 1 {
		return false
	}
	p, ok := f.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := p.X.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "T" {
		return false
	}
	a, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	for _, imp := range u.ast.Imports {
		v, _ := strconv.Unquote(imp.Path.Value)
		if v == "testing" && (imp.Name == nil && a.Name == "testing" || imp.Name != nil && imp.Name.Name == a.Name) {
			return true
		}
	}
	return false
}
func (x *index) build(files []sourceFile) error {
	for _, s := range files {
		if e := x.ctx.Err(); e != nil {
			return e
		}
		f, e := parser.ParseFile(x.fset, s.path, s.data, parser.AllErrors|parser.ParseComments)
		if e != nil && len(x.diagnostics) < 80 {
			x.diagnostics = append(x.diagnostics, e.Error())
		}
		if f == nil {
			continue
		}
		rel, _ := filepath.Rel(s.moduleDir, filepath.Dir(s.path))
		pkgPath := s.modulePath
		if rel != "." {
			pkgPath += "/" + filepath.ToSlash(rel)
		}
		if strings.HasSuffix(f.Name.Name, "_test") {
			pkgPath += "_test"
		}
		g := x.groups[pkgPath]
		if g == nil {
			g = &group{path: pkgPath, name: f.Name.Name, dir: filepath.Dir(s.path), moduleDir: s.moduleDir}
			x.groups[pkgPath] = g
		}
		if g.dir != filepath.Dir(s.path) || g.name != f.Name.Name {
			if len(x.diagnostics) < 80 {
				x.diagnostics = append(x.diagnostics, "conflicting package: "+s.path)
			}
			continue
		}
		u := &unit{sourceFile: s, ast: f, pkg: g}
		g.files = append(g.files, u)
		x.units = append(x.units, u)
		pid := x.addNode(Node{ID: "package:" + pkgPath, Kind: "PACKAGE", Name: f.Name.Name, Package: pkgPath, Location: x.location(f.Package, f.Name.End())})
		fid := x.addNode(Node{ID: "file:" + digest([]byte(s.path))[:24], Kind: "FILE", Name: filepath.Base(s.path), Package: pkgPath, Location: Location{File: s.path, Line: 1, EndLine: x.fset.PositionFor(f.End(), false).Line}})
		x.fileIDs[s.path] = fid
		x.edge(Edge{pid, fid, "DECLARES", x.location(f.Package, f.Name.End()), "go/ast package declaration", "AST_DECLARATION"})
		if ast.IsGenerated(f) && len(x.diagnostics) < 80 {
			x.diagnostics = append(x.diagnostics, "GENERATED_SOURCE: "+s.path+"; generator/runtime behavior not analyzed")
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			kind, name := "FUNCTION", fd.Name.Name
			if fd.Recv != nil {
				kind = "METHOD"
				name = receiverName(fd) + "." + name
			}
			if declaredTest(u, fd) {
				kind = "TEST"
			}
			loc := x.location(fd.Pos(), fd.End())
			id := x.addNode(Node{ID: symbolID(kind, s.path, name, loc.Line), Kind: kind, Name: name, Package: pkgPath, Location: loc})
			x.decls[fd] = id
			x.edge(Edge{fid, id, "DECLARES", x.location(fd.Name.Pos(), fd.Name.End()), "go/ast function declaration", "AST_DECLARATION"})
			if kind == "TEST" {
				x.testMeta[id] = Test{ID: id, Name: fd.Name.Name, Package: pkgPath, Directory: g.dir, ModuleDir: g.moduleDir, File: s.path, Line: loc.Line, Status: "NOT_RUN"}
			}
		}
	}
	keys := make([]string, 0, len(x.groups))
	for k := range x.groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if e := x.ctx.Err(); e != nil {
			return e
		}
		_, _ = x.check(x.groups[k])
	}
	for _, u := range x.units {
		if u.pkg.info == nil {
			continue
		}
		for _, d := range u.ast.Decls {
			if f, ok := d.(*ast.FuncDecl); ok {
				if obj := u.pkg.info.Defs[f.Name]; obj != nil {
					x.objects[obj] = x.decls[f]
				}
			}
		}
	}
	for _, u := range x.units {
		if e := x.ctx.Err(); e != nil {
			return e
		}
		fid := x.fileIDs[u.path]
		for _, imp := range u.ast.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			pid := x.addNode(Node{ID: "package:" + path, Kind: "PACKAGE", Name: path, Package: path})
			x.edge(Edge{fid, pid, "IMPORTS", x.location(imp.Pos(), imp.End()), "go/ast import; dependency only", "AST_DECLARATION"})
		}
		if u.pkg.info == nil {
			continue
		}
		for _, d := range u.ast.Decls {
			if _, ok := d.(*ast.FuncDecl); !ok {
				x.globalReferences(u, d, fid)
			}
		}
		for _, d := range u.ast.Decls {
			f, ok := d.(*ast.FuncDecl)
			if !ok || f.Body == nil {
				continue
			}
			owner := x.decls[f]
			callees := map[*ast.Ident]bool{}
			ast.Inspect(f.Body, func(n ast.Node) bool {
				if x.ctx.Err() != nil {
					return false
				}
				if lit, ok := n.(*ast.FuncLit); ok {
					x.unknown(lit, "closure", "NESTED_FUNCTION_BODY_NOT_INDEXED: caller cannot be attributed to enclosing function")
					return false
				}
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if tv, ok := u.pkg.info.Types[call.Fun]; ok && tv.IsType() {
					return true
				}
				expr := call.Fun
				for {
					if p, ok := expr.(*ast.ParenExpr); ok {
						expr = p.X
						continue
					}
					if v, ok := expr.(*ast.IndexExpr); ok {
						expr = v.X
						continue
					}
					if v, ok := expr.(*ast.IndexListExpr); ok {
						expr = v.X
						continue
					}
					break
				}
				var obj types.Object
				name := "dynamic call"
				dynamic := false
				switch v := expr.(type) {
				case *ast.Ident:
					callees[v] = true
					obj = u.pkg.info.Uses[v]
					name = v.Name
				case *ast.SelectorExpr:
					callees[v.Sel] = true
					obj = u.pkg.info.Uses[v.Sel]
					name = v.Sel.Name
					if s := u.pkg.info.Selections[v]; s != nil {
						_, dynamic = s.Recv().Underlying().(*types.Interface)
					}
				default:
					dynamic = true
				}
				if _, ok := obj.(*types.Builtin); ok {
					return true
				}
				if _, ok := obj.(*types.TypeName); ok {
					return true
				}
				if dynamic {
					x.unknown(call, name, "INTERFACE_OR_DYNAMIC_DISPATCH: no concrete runtime target proven")
					return true
				}
				if fn, ok := obj.(*types.Func); ok {
					target := x.objects[fn.Origin()]
					if target != "" {
						x.edge(Edge{owner, target, "CALLS", x.location(call.Pos(), call.End()), "go/types resolved function/method", "STATIC_RESOLVED"})
					} else {
						x.unknown(call, name, "EXTERNAL_OR_UNINDEXED_TARGET: no workspace declaration")
					}
				} else {
					x.unknown(call, name, "UNRESOLVED_OR_FUNCTION_VALUE: reflection/closure/function variable not statically dispatched")
				}
				return true
			})
			ast.Inspect(f.Body, func(n ast.Node) bool {
				if x.ctx.Err() != nil {
					return false
				}
				if _, ok := n.(*ast.FuncLit); ok {
					return false
				}
				id, ok := n.(*ast.Ident)
				if !ok || callees[id] {
					return true
				}
				obj := u.pkg.info.Uses[id]
				if fn, ok := obj.(*types.Func); ok {
					if target := x.objects[fn.Origin()]; target != "" {
						x.edge(Edge{owner, target, "REFERENCES", x.location(id.Pos(), id.End()), "go/types static identifier reference", "STATIC_RESOLVED"})
					}
				}
				return true
			})
		}
	}
	return x.ctx.Err()
}
func receiverName(f *ast.FuncDecl) string {
	if f.Recv == nil || len(f.Recv.List) == 0 {
		return ""
	}
	e := f.Recv.List[0].Type
	if p, ok := e.(*ast.StarExpr); ok {
		e = p.X
	}
	if p, ok := e.(*ast.IndexExpr); ok {
		e = p.X
	}
	if p, ok := e.(*ast.IndexListExpr); ok {
		e = p.X
	}
	if n, ok := e.(*ast.Ident); ok {
		return n.Name
	}
	return "receiver"
}

func Analyze(ctx context.Context, root string, req Request) (Result, error) {
	start := time.Now()
	result := Result{ID: req.ID, Nodes: []Node{}, Edges: []Edge{}, Tests: []Test{}, Warnings: []string{}, Unresolved: []Unresolved{}, Diagnostics: []string{}}
	root, err := canonical(root)
	if err != nil {
		return result, err
	}
	result.Workspace = root
	if req.Workspace != "" {
		w, e := canonical(req.Workspace)
		if e != nil || !samePath(w, root) {
			return result, fmt.Errorf("WORKSPACE_MISMATCH")
		}
	}
	path, err := fsTools.ResolvePath(root, req.File)
	if err != nil {
		return result, err
	}
	if !strings.HasSuffix(path, ".go") {
		return result, fmt.Errorf("Go source files only")
	}
	if req.Scope != "" && req.Scope != "auto" && req.Scope != "symbol" && req.Scope != "file" {
		return result, fmt.Errorf("invalid scope")
	}
	if len(req.Selection) > 256 {
		return result, fmt.Errorf("selection exceeds symbol limit")
	}
	depth := req.MaxDepth
	if depth <= 0 {
		depth = 3
	}
	if depth > 8 {
		depth = 8
	}
	limit := req.MaxNodes
	if limit <= 0 {
		limit = 120
	}
	if limit > 300 {
		limit = 300
	}
	if limit < 4 {
		limit = 4
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	files, s, warnings, err := scan(ctx, root)
	if err != nil {
		return result, err
	}
	s.FileHash = s.Versions[path]
	s.EditorDirty = req.EditorDirty
	result.Snapshot = s
	result.Warnings = warnings
	if s.FileHash == "" {
		return result, fmt.Errorf("target excluded or outside bounded source snapshot")
	}
	if req.EditorDirty {
		result.Warnings = append(result.Warnings, "EDITOR_HAS_UNSAVED_CHANGES: disk bytes only; no save performed")
	}
	if req.SnapshotID != "" && req.SnapshotID != s.ID {
		result.Warnings = append(result.Warnings, "REQUESTED_SNAPSHOT_CHANGED")
	}
	x := &index{ctx: ctx, fset: token.NewFileSet(), groups: map[string]*group{}, nodes: map[string]Node{}, objects: map[types.Object]string{}, decls: map[*ast.FuncDecl]string{}, fileIDs: map[string]string{}, testMeta: map[string]Test{}}
	if err = x.build(files); err != nil {
		return result, err
	}
	target := x.fileIDs[path]
	var targetDecl *ast.FuncDecl
	nameMatches := 0
	if req.Scope != "file" {
		for _, u := range x.units {
			if u.path != path {
				continue
			}
			for _, d := range u.ast.Decls {
				f, ok := d.(*ast.FuncDecl)
				if !ok {
					continue
				}
				loc := x.location(f.Pos(), f.End())
				sel := strings.TrimSpace(req.Selection)
				if sel != "" {
					if sel == f.Name.Name || sel == receiverName(f)+"."+f.Name.Name {
						if req.Line <= 0 {
							nameMatches++
							if nameMatches > 1 {
								return result, fmt.Errorf("AMBIGUOUS_SYMBOL: provide receiver and cursor location")
							}
							targetDecl = f
							continue
						}
						if req.Line >= loc.Line && req.Line <= loc.EndLine {
							targetDecl = f
							break
						}
					}
				} else if req.Line >= loc.Line && req.Line <= loc.EndLine {
					targetDecl = f
					break
				}
			}
			// Selected identifier/cursor may refer to a declaration in another file.
			if targetDecl == nil && u.pkg.info != nil && req.Line > 0 {
				byteColumn := utf16ByteColumn(u.data, req.Line, req.Column)
				ast.Inspect(u.ast, func(n ast.Node) bool {
					id, ok := n.(*ast.Ident)
					if !ok {
						return true
					}
					p := x.fset.PositionFor(id.Pos(), false)
					if p.Line != req.Line {
						return true
					}
					if byteColumn >= p.Column && byteColumn <= p.Column+len(id.Name) {
						if fn, ok := u.pkg.info.Uses[id].(*types.Func); ok {
							if v := x.objects[fn.Origin()]; v != "" {
								target = v
							}
						}
					}
					return true
				})
			}
		}
	}
	if targetDecl != nil {
		target = x.decls[targetDecl]
	}
	if req.Scope == "symbol" && target == x.fileIDs[path] {
		return result, fmt.Errorf("SYMBOL_NOT_RESOLVED: choose a declaration or File scope")
	}
	if target == "" {
		return result, fmt.Errorf("target not indexed")
	}
	result.Target = x.nodes[target]
	result.Target.Relation = "TARGET"
	result.Snapshot.FileHash = s.Versions[result.Target.Location.File]
	seeds := []string{target}
	if result.Target.Kind == "FILE" {
		for _, e := range x.edges {
			if e.Type == "DECLARES" && e.Source == target {
				seeds = append(seeds, e.Target)
			}
		}
	}
	seen := map[string]Node{}
	queue := []string{}
	for _, id := range seeds {
		if len(seen) >= limit {
			result.Truncated = true
			break
		}
		n := x.nodes[id]
		n.Relation = "TARGET"
		seen[id] = n
		queue = append(queue, id)
	}
	for len(queue) > 0 {
		if e := ctx.Err(); e != nil {
			return result, e
		}
		id := queue[0]
		queue = queue[1:]
		n := seen[id]
		if n.Depth >= depth {
			continue
		}
		for _, e := range x.edges {
			other := ""
			rel := "DIRECTLY_REFERENCED"
			if e.Source == id {
				other = e.Target
			} else if e.Target == id {
				other = e.Source
				rel = "POTENTIALLY_AFFECTED"
			}
			if other == "" {
				continue
			}
			if e.Type == "IMPORTS" || e.Type == "DECLARES" {
				rel = "INDIRECTLY_RELATED"
			}
			if n.Depth > 0 {
				rel = "INDIRECTLY_RELATED"
			}
			if _, ok := seen[other]; ok {
				continue
			}
			if len(seen) >= limit {
				result.Truncated = true
				continue
			}
			v, ok := x.nodes[other]
			if !ok {
				continue
			}
			v.Depth = n.Depth + 1
			v.Relation = rel
			seen[other] = v
			queue = append(queue, other)
		}
	}
	// Test distance uses only incoming static calls/references, not package imports.
	dist := map[string]int{}
	q := append([]string{}, seeds...)
	for _, id := range seeds {
		dist[id] = 0
	}
	for len(q) > 0 {
		if e := ctx.Err(); e != nil {
			return result, e
		}
		id := q[0]
		q = q[1:]
		if dist[id] >= depth {
			continue
		}
		for _, e := range x.edges {
			if e.Target != id || (e.Type != "CALLS" && e.Type != "REFERENCES") {
				continue
			}
			if _, ok := dist[e.Source]; !ok {
				dist[e.Source] = dist[id] + 1
				q = append(q, e.Source)
			}
		}
	}
	for id, t := range x.testMeta {
		if d, ok := dist[id]; ok {
			t.Relation = "STATIC_REFERENCE_PATH"
			t.Reason = fmt.Sprintf("static calls/references reach target in %d step(s); test outcome not predicted", d)
		} else if t.Package == result.Target.Package {
			t.Relation = "PACKAGE_CANDIDATE"
			t.Reason = "same package only; no direct coverage proven"
		} else {
			continue
		}
		result.Tests = append(result.Tests, t)
	}
	sort.Slice(result.Tests, func(i, j int) bool {
		a, b := result.Tests[i], result.Tests[j]
		if a.Relation != b.Relation {
			return a.Relation == "STATIC_REFERENCE_PATH"
		}
		return a.File+a.Name < b.File+b.Name
	})
	if len(result.Tests) > 64 {
		result.Tests = result.Tests[:64]
		result.Truncated = true
	}
	for _, t := range result.Tests {
		if _, ok := seen[t.ID]; !ok && len(seen) < limit {
			n := x.nodes[t.ID]
			n.Relation = "INDIRECTLY_RELATED"
			seen[t.ID] = n
		}
		x.edge(Edge{t.ID, target, "TEST_CANDIDATE", Location{File: t.File, Line: t.Line, EndLine: t.Line}, t.Reason, "CANDIDATE"})
	}
	for _, n := range seen {
		result.Nodes = append(result.Nodes, n)
	}
	sort.Slice(result.Nodes, func(i, j int) bool { return result.Nodes[i].ID < result.Nodes[j].ID })
	callers := map[string]bool{}
	for _, e := range x.edges {
		if e.Target == target && (e.Type == "CALLS" || e.Type == "REFERENCES") {
			result.References++
			if e.Type == "CALLS" {
				callers[e.Source] = true
			}
		}
		if _, ok := seen[e.Source]; ok {
			if _, ok := seen[e.Target]; ok {
				if len(result.Edges) < 1200 {
					result.Edges = append(result.Edges, e)
				} else {
					result.Truncated = true
				}
			}
		}
	}
	result.DirectCallers = len(callers)
	result.Unresolved = x.unresolved
	result.Diagnostics = x.diagnostics
	result.Truncated = result.Truncated || x.truncated || !s.Complete
	if len(x.diagnostics) > 0 {
		result.Warnings = append(result.Warnings, "PARTIAL_TYPE_INFORMATION: unresolved dependencies/type errors; resolved edges are static evidence only")
	}
	if err = ValidateSnapshot(ctx, root, s); err != nil {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		result.Snapshot.Stale = true
		result.Warnings = append(result.Warnings, "STALE_SNAPSHOT: source changed during analysis")
	}
	result.DurationMS = time.Since(start).Milliseconds()
	return result, nil
}

func utf16ByteColumn(data []byte, line, column int) int {
	lines := strings.Split(string(data), "\n")
	if line < 1 || line > len(lines) || column < 1 {
		return -1
	}
	units := 1
	for offset, r := range lines[line-1] {
		if units >= column {
			return offset + 1
		}
		units += len(utf16.Encode([]rune{r}))
	}
	if units == column {
		return len(lines[line-1]) + 1
	}
	return -1
}
