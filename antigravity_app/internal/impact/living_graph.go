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
)

// livingGraph holds the full parsed, type-checked, provenance-tagged codebase graph
// for a single immutable snapshot.
type livingGraph struct {
	ctx         context.Context
	fset        *token.FileSet
	snapshotID  string
	groups      map[string]*group
	units       []*unit
	nodes       map[string]LivingNode
	edges       []LivingEdge
	objects     map[types.Object]string
	typeObjects map[types.Object]string // named types and interfaces
	decls       map[*ast.FuncDecl]string
	fileIDs     map[string]string
	fileHashes  map[string]string
	testMeta    map[string]Test
	unresolved  []Unresolved
	diagnostics []string
	truncated   bool
	partialType bool
	parseMS     int64
	typeCheckMS int64
	graphMS     int64
}

func newLivingGraph(ctx context.Context, snapshotID string) *livingGraph {
	return &livingGraph{
		ctx:         ctx,
		fset:        token.NewFileSet(),
		snapshotID:  snapshotID,
		groups:      map[string]*group{},
		nodes:       map[string]LivingNode{},
		objects:     map[types.Object]string{},
		typeObjects: map[types.Object]string{},
		decls:       map[*ast.FuncDecl]string{},
		fileIDs:     map[string]string{},
		fileHashes:  map[string]string{},
		testMeta:    map[string]Test{},
	}
}

func (g *livingGraph) location(pos, end token.Pos) Location {
	p := g.fset.PositionFor(pos, false)
	e := g.fset.PositionFor(end, false)
	return Location{File: p.Filename, Line: p.Line, Column: p.Column, EndLine: e.Line}
}

func (g *livingGraph) addNode(n LivingNode) string {
	if _, ok := g.nodes[n.ID]; ok {
		return n.ID
	}
	if len(g.nodes) >= maxIndexNodes {
		g.truncated = true
		return ""
	}
	n.SnapshotID = g.snapshotID
	g.nodes[n.ID] = n
	return n.ID
}

func (g *livingGraph) addEdge(e LivingEdge) {
	if e.Source == "" || e.Target == "" {
		return
	}
	if len(g.edges) >= maxIndexEdges {
		g.truncated = true
		return
	}
	e.SnapshotID = g.snapshotID
	g.edges = append(g.edges, e)
}

func (g *livingGraph) addUnresolved(n ast.Node, name, reason string) {
	if len(g.unresolved) < 300 {
		g.unresolved = append(g.unresolved, Unresolved{
			Name:     name,
			Reason:   reason,
			Location: g.location(n.Pos(), n.End()),
		})
	} else {
		g.truncated = true
	}
}

func (g *livingGraph) Import(path string) (*types.Package, error) {
	if e := g.ctx.Err(); e != nil {
		return nil, e
	}
	if grp := g.groups[path]; grp != nil {
		return g.check(grp)
	}
	g.partialType = true
	return nil, fmt.Errorf("EXTERNAL_TYPE_INFORMATION_UNAVAILABLE: %s; offline analyzer never launches go tooling or downloads dependencies", path)
}

func (g *livingGraph) check(grp *group) (*types.Package, error) {
	if grp.pkg != nil {
		return grp.pkg, nil
	}
	if grp.checking {
		return nil, fmt.Errorf("import cycle: %s", grp.path)
	}
	grp.checking = true
	defer func() { grp.checking = false }()
	grp.info = &types.Info{
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
		Types:      map[ast.Expr]types.TypeAndValue{},
	}
	files := make([]*ast.File, 0, len(grp.files))
	for _, u := range grp.files {
		files = append(files, u.ast)
	}
	cfg := types.Config{
		Importer: g,
		Error: func(err error) {
			g.partialType = true
			if len(g.diagnostics) < 120 {
				g.diagnostics = append(g.diagnostics, err.Error())
			}
		},
		Sizes: types.SizesFor("gc", buildArch()),
	}
	pkg, err := cfg.Check(grp.path, g.fset, files, grp.info)
	if err != nil {
		g.partialType = true
	}
	grp.pkg = pkg
	return pkg, err
}

// build constructs the full living codebase graph using cached ASTs when available.
func (g *livingGraph) build(files []sourceFile, fileHashes map[string]string, astCache map[string]*ast.File) (reparsed int, cached int, err error) {
	tParseStart := time.Now()
	g.fileHashes = fileHashes
	for _, s := range files {
		if e := g.ctx.Err(); e != nil {
			return reparsed, cached, e
		}
		var f *ast.File
		var parseErr error
		if cachedAST, ok := astCache[s.path]; ok && cachedAST != nil {
			// Re-parse into this graph's FileSet for exact positions;
			// we track cache hit separately via hash match in LivingIndex.
			f, parseErr = parser.ParseFile(g.fset, s.path, s.data, parser.AllErrors|parser.ParseComments)
			cached++
		} else {
			f, parseErr = parser.ParseFile(g.fset, s.path, s.data, parser.AllErrors|parser.ParseComments)
			reparsed++
		}
		if parseErr != nil {
			g.partialType = true
			if len(g.diagnostics) < 120 {
				g.diagnostics = append(g.diagnostics, parseErr.Error())
			}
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
		grp := g.groups[pkgPath]
		if grp == nil {
			grp = &group{path: pkgPath, name: f.Name.Name, dir: filepath.Dir(s.path), moduleDir: s.moduleDir}
			g.groups[pkgPath] = grp
		}
		if grp.dir != filepath.Dir(s.path) || grp.name != f.Name.Name {
			g.partialType = true
			if len(g.diagnostics) < 120 {
				g.diagnostics = append(g.diagnostics, "conflicting package: "+s.path)
			}
			continue
		}
		u := &unit{sourceFile: s, ast: f, pkg: grp}
		grp.files = append(grp.files, u)
		g.units = append(g.units, u)

		fhash := fileHashes[s.path]
		isGen := ast.IsGenerated(f)
		if isGen && len(g.diagnostics) < 120 {
			g.diagnostics = append(g.diagnostics, "GENERATED_SOURCE: "+s.path+"; generator/runtime behavior not analyzed")
		}

		pid := g.addNode(LivingNode{
			Node:              Node{ID: "package:" + pkgPath, Kind: "PACKAGE", Name: f.Name.Name, Package: pkgPath, Location: g.location(f.Package, f.Name.End())},
			SourceFingerprint: fhash,
			Generated:         isGen,
			Provenance:        "go/ast package clause",
		})
		fid := g.addNode(LivingNode{
			Node:              Node{ID: "file:" + digest([]byte(s.path))[:24], Kind: "FILE", Name: filepath.Base(s.path), Package: pkgPath, Location: Location{File: s.path, Line: 1, EndLine: g.fset.PositionFor(f.End(), false).Line}},
			SourceFingerprint: fhash,
			Generated:         isGen,
			Provenance:        "go/ast file",
		})
		g.fileIDs[s.path] = fid
		g.addEdge(LivingEdge{
			Edge:              Edge{Source: pid, Target: fid, Type: "DECLARES", Evidence: g.location(f.Package, f.Name.End()), Method: "go/ast package declaration", Confidence: ConfidenceASTDeclaration},
			SourceFingerprint: fhash,
			Provenance:        "go/ast",
		})

		for _, d := range f.Decls {
			switch decl := d.(type) {
			case *ast.FuncDecl:
				kind, name := "FUNCTION", decl.Name.Name
				if decl.Recv != nil {
					kind = "METHOD"
					name = receiverName(decl) + "." + name
				}
				if declaredTest(u, decl) {
					kind = "TEST"
				}
				loc := g.location(decl.Pos(), decl.End())
				id := g.addNode(LivingNode{
					Node:              Node{ID: symbolID(kind, s.path, name, loc.Line), Kind: kind, Name: name, Package: pkgPath, Location: loc},
					SourceFingerprint: fhash,
					Generated:         isGen,
					Provenance:        "go/ast FuncDecl",
				})
				g.decls[decl] = id
				g.addEdge(LivingEdge{
					Edge:              Edge{Source: fid, Target: id, Type: "DECLARES", Evidence: g.location(decl.Name.Pos(), decl.Name.End()), Method: "go/ast function declaration", Confidence: ConfidenceASTDeclaration},
					SourceFingerprint: fhash,
					Provenance:        "go/ast",
				})
				if kind == "TEST" {
					g.testMeta[id] = Test{ID: id, Name: decl.Name.Name, Package: pkgPath, Directory: grp.dir, ModuleDir: grp.moduleDir, File: s.path, Line: loc.Line, Status: "NOT_RUN"}
				}
			case *ast.GenDecl:
				if decl.Tok != token.TYPE {
					continue
				}
				for _, spec := range decl.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					kind := "TYPE"
					if _, isIface := ts.Type.(*ast.InterfaceType); isIface {
						kind = "INTERFACE"
					} else if _, isStruct := ts.Type.(*ast.StructType); isStruct {
						kind = "STRUCT"
					}
					loc := g.location(ts.Pos(), ts.End())
					id := g.addNode(LivingNode{
						Node:              Node{ID: symbolID(kind, s.path, ts.Name.Name, loc.Line), Kind: kind, Name: ts.Name.Name, Package: pkgPath, Location: loc},
						SourceFingerprint: fhash,
						Generated:         isGen,
						Provenance:        "go/ast TypeSpec",
					})
					g.addEdge(LivingEdge{
						Edge:              Edge{Source: fid, Target: id, Type: "DECLARES", Evidence: g.location(ts.Name.Pos(), ts.Name.End()), Method: "go/ast type declaration", Confidence: ConfidenceASTDeclaration},
						SourceFingerprint: fhash,
						Provenance:        "go/ast",
					})
				}
			}
		}
	}

	g.parseMS = time.Since(tParseStart).Milliseconds()
	tTypeStart := time.Now()
	// Deterministic package type checking order
	keys := make([]string, 0, len(g.groups))
	for k := range g.groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if e := g.ctx.Err(); e != nil {
			return reparsed, cached, e
		}
		_, _ = g.check(g.groups[k])
	}
	g.typeCheckMS = time.Since(tTypeStart).Milliseconds()
	tGraphStart := time.Now()

	// Map go/types objects to LivingNode IDs
	var interfaces []struct {
		obj   *types.TypeName
		iface *types.Interface
		id    string
	}
	var concretes []struct {
		obj   *types.TypeName
		typ   types.Type
		id    string
		fhash string
		loc   Location
	}

	for _, u := range g.units {
		if u.pkg.info == nil {
			continue
		}
		fhash := fileHashes[u.path]
		for _, d := range u.ast.Decls {
			switch decl := d.(type) {
			case *ast.FuncDecl:
				if obj := u.pkg.info.Defs[decl.Name]; obj != nil {
					g.objects[obj] = g.decls[decl]
				}
			case *ast.GenDecl:
				if decl.Tok != token.TYPE {
					continue
				}
				for _, spec := range decl.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					obj, ok := u.pkg.info.Defs[ts.Name].(*types.TypeName)
					if !ok || obj == nil {
						continue
					}
					kind := "TYPE"
					if _, isIface := ts.Type.(*ast.InterfaceType); isIface {
						kind = "INTERFACE"
					} else if _, isStruct := ts.Type.(*ast.StructType); isStruct {
						kind = "STRUCT"
					}
					loc := g.location(ts.Pos(), ts.End())
					id := symbolID(kind, u.path, ts.Name.Name, loc.Line)
					g.typeObjects[obj] = id
					g.objects[obj] = id

					if iface, ok := obj.Type().Underlying().(*types.Interface); ok && iface.NumMethods() > 0 {
						interfaces = append(interfaces, struct {
							obj   *types.TypeName
							iface *types.Interface
							id    string
						}{obj: obj, iface: iface, id: id})
					} else if _, ok := obj.Type().Underlying().(*types.Interface); !ok {
						concretes = append(concretes, struct {
							obj   *types.TypeName
							typ   types.Type
							id    string
							fhash string
							loc   Location
						}{obj: obj, typ: obj.Type(), id: id, fhash: fhash, loc: loc})
					}
				}
			}
		}
	}

	// Build interface implementation relationships (IMPLEMENTS) and method dispatch candidates
	// Map interface object -> list of concrete implementing types
	ifaceImpls := map[*types.Interface][]struct {
		typeID string
		typ    types.Type
	}{}
	for _, c := range concretes {
		if e := g.ctx.Err(); e != nil {
			return reparsed, cached, e
		}
		for _, iface := range interfaces {
			if types.Implements(c.typ, iface.iface) || types.Implements(types.NewPointer(c.typ), iface.iface) {
				g.addEdge(LivingEdge{
					Edge: Edge{
						Source:     c.id,
						Target:     iface.id,
						Type:       "IMPLEMENTS",
						Evidence:   c.loc,
						Method:     "go/types.Implements static verification",
						Confidence: ConfidenceStaticResolved,
					},
					SourceFingerprint: c.fhash,
					Heuristic:         false,
					Provenance:        "go/types",
				})
				ifaceImpls[iface.iface] = append(ifaceImpls[iface.iface], struct {
					typeID string
					typ    types.Type
				}{typeID: c.id, typ: c.typ})
			}
		}
	}

	// Index imports, calls, interface dispatch candidates, and references
	for _, u := range g.units {
		if e := g.ctx.Err(); e != nil {
			return reparsed, cached, e
		}
		fid := g.fileIDs[u.path]
		fhash := fileHashes[u.path]
		pkgNodeID := "package:" + u.pkg.path

		for _, imp := range u.ast.Imports {
			impPath, _ := strconv.Unquote(imp.Path.Value)
			impPID := g.addNode(LivingNode{
				Node:              Node{ID: "package:" + impPath, Kind: "PACKAGE", Name: impPath, Package: impPath},
				SourceFingerprint: fhash,
				Provenance:        "go/ast import",
			})
			loc := g.location(imp.Pos(), imp.End())
			g.addEdge(LivingEdge{
				Edge:              Edge{Source: fid, Target: impPID, Type: "IMPORTS", Evidence: loc, Method: "go/ast import; file dependency", Confidence: ConfidenceASTDeclaration},
				SourceFingerprint: fhash,
				Provenance:        "go/ast",
			})
			if pkgNodeID != impPID {
				g.addEdge(LivingEdge{
					Edge:              Edge{Source: pkgNodeID, Target: impPID, Type: "PACKAGE_DEPENDS_ON", Evidence: loc, Method: "go/ast package import", Confidence: ConfidenceASTDeclaration},
					SourceFingerprint: fhash,
					Provenance:        "go/ast",
				})
			}
		}

		if u.pkg.info == nil {
			continue
		}

		for _, d := range u.ast.Decls {
			f, ok := d.(*ast.FuncDecl)
			if !ok || f.Body == nil {
				continue
			}
			owner := g.decls[f]
			callees := map[*ast.Ident]bool{}

			ast.Inspect(f.Body, func(n ast.Node) bool {
				if g.ctx.Err() != nil {
					return false
				}
				if lit, ok := n.(*ast.FuncLit); ok {
					g.addUnresolved(lit, "closure", "NESTED_FUNCTION_BODY_NOT_INDEXED: caller cannot be attributed to enclosing function")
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
				var recvIface *types.Interface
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
					if sel := u.pkg.info.Selections[v]; sel != nil {
						if iface, isIface := sel.Recv().Underlying().(*types.Interface); isIface {
							dynamic = true
							recvIface = iface
						}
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
				loc := g.location(call.Pos(), call.End())
				if dynamic {
					// Record explicit unresolved dynamic dispatch
					g.addUnresolved(call, name, "INTERFACE_OR_DYNAMIC_DISPATCH: no concrete runtime target proven")
					// If we know the interface type, emit HEURISTIC_CANDIDATE edges to concrete implementing methods
					if recvIface != nil {
						for _, impl := range ifaceImpls[recvIface] {
							methodObj, _, _ := types.LookupFieldOrMethod(impl.typ, true, u.pkg.pkg, name)
							if methodObj == nil {
								methodObj, _, _ = types.LookupFieldOrMethod(types.NewPointer(impl.typ), true, u.pkg.pkg, name)
							}
							if fn, ok := methodObj.(*types.Func); ok {
								if targetID := g.objects[fn.Origin()]; targetID != "" {
									g.addEdge(LivingEdge{
										Edge: Edge{
											Source:     owner,
											Target:     targetID,
											Type:       "INTERFACE_DISPATCH_CANDIDATE",
											Evidence:   loc,
											Method:     "heuristic concrete method for interface dispatch " + name,
											Confidence: ConfidenceHeuristicCandidate,
										},
										SourceFingerprint: fhash,
										Heuristic:         true,
										Provenance:        "go/types interface candidate",
									})
								}
							}
						}
					}
					return true
				}
				if fn, ok := obj.(*types.Func); ok {
					target := g.objects[fn.Origin()]
					if target != "" {
						g.addEdge(LivingEdge{
							Edge: Edge{
								Source:     owner,
								Target:     target,
								Type:       "CALLS",
								Evidence:   loc,
								Method:     "go/types resolved function/method",
								Confidence: ConfidenceStaticResolved,
							},
							SourceFingerprint: fhash,
							Heuristic:         false,
							Provenance:        "go/types",
						})
					} else {
						g.addUnresolved(call, name, "EXTERNAL_OR_UNINDEXED_TARGET: no workspace declaration")
					}
				} else {
					g.addUnresolved(call, name, "UNRESOLVED_OR_FUNCTION_VALUE: reflection/closure/function variable not statically dispatched")
				}
				return true
			})

			// References to functions and types
			ast.Inspect(f.Body, func(n ast.Node) bool {
				if g.ctx.Err() != nil {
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
				if obj == nil {
					return true
				}
				switch typed := obj.(type) {
				case *types.Func:
					if target := g.objects[typed.Origin()]; target != "" {
						g.addEdge(LivingEdge{
							Edge: Edge{
								Source:     owner,
								Target:     target,
								Type:       "REFERENCES",
								Evidence:   g.location(id.Pos(), id.End()),
								Method:     "go/types static function reference",
								Confidence: ConfidenceStaticResolved,
							},
							SourceFingerprint: fhash,
							Heuristic:         false,
							Provenance:        "go/types",
						})
					}
				case *types.TypeName:
					if target := g.typeObjects[typed]; target != "" {
						g.addEdge(LivingEdge{
							Edge: Edge{
								Source:     owner,
								Target:     target,
								Type:       "REFERENCES",
								Evidence:   g.location(id.Pos(), id.End()),
								Method:     "go/types static type reference",
								Confidence: ConfidenceStaticResolved,
							},
							SourceFingerprint: fhash,
							Heuristic:         false,
							Provenance:        "go/types",
						})
					}
				}
				return true
			})
		}
	}

	g.graphMS = time.Since(tGraphStart).Milliseconds()
	return reparsed, cached, g.ctx.Err()
}
