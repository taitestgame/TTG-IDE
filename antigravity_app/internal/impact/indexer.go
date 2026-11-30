package impact

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"sort"
	"strings"
	"sync"
	"time"
	fsTools "ttgide/internal/capabilities/tools/fs"
)

type cachedDiskFile struct {
	source   sourceFile
	hash     string
	metadata string
}

// LivingIndex provides thread-safe, bounded, incremental Go code intelligence
// with strict separation between disk snapshots and unsaved dirty editor drafts.
type LivingIndex struct {
	mu              sync.RWMutex
	workspace       string
	workspaceGen    uint64
	indexedDiskSnap Snapshot
	diskCache       map[string]cachedDiskFile
	prevHashes      map[string]string
	prevSymbols     map[string]LivingNode
	graph           *livingGraph
	meta            IndexMetadata
	astCache        map[string]*ast.File
	inFlightMu      sync.Mutex
	inFlightID      string
	inFlightStop    context.CancelFunc
}

// NewLivingIndex creates an incremental Living Codebase index for a workspace root.
func NewLivingIndex(workspaceRoot string) (*LivingIndex, error) {
	root, err := canonical(workspaceRoot)
	if err != nil {
		return nil, err
	}
	return &LivingIndex{
		workspace:   root,
		diskCache:   map[string]cachedDiskFile{},
		prevHashes:  map[string]string{},
		prevSymbols: map[string]LivingNode{},
		astCache:    map[string]*ast.File{},
	}, nil
}

// Workspace returns the canonical workspace root bound to this index.
func (li *LivingIndex) Workspace() string {
	return li.workspace
}

// SetWorkspaceGeneration binds the current App workspace generation onto this index.
func (li *LivingIndex) SetWorkspaceGeneration(gen uint64) {
	li.mu.Lock()
	li.workspaceGen = gen
	li.mu.Unlock()
}

// CheckStaleness rescans disk fingerprints against the last indexed snapshot without mutating
// the cached graph, reporting modified, added, or removed source files when stale.
func (li *LivingIndex) CheckStaleness(ctx context.Context) (StaleIndexReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	li.mu.RLock()
	hasGraph := li.graph != nil
	indexedSnap := li.indexedDiskSnap
	wsGen := li.workspaceGen
	ws := li.workspace
	li.mu.RUnlock()

	if !hasGraph {
		return StaleIndexReport{
			Stale:               true,
			Workspace:           ws,
			WorkspaceGeneration: wsGen,
			CheckedAt:           time.Now().UTC(),
		}, nil
	}
	_, curSnap, _, err := scan(ctx, ws)
	if err != nil {
		return StaleIndexReport{}, err
	}
	var modified, added, removed []string
	for p, h := range curSnap.Versions {
		oldH, ok := indexedSnap.Versions[p]
		if !ok {
			added = append(added, p)
		} else if oldH != h {
			modified = append(modified, p)
		}
	}
	for p := range indexedSnap.Versions {
		if _, ok := curSnap.Versions[p]; !ok {
			removed = append(removed, p)
		}
	}
	sort.Strings(modified)
	sort.Strings(added)
	sort.Strings(removed)
	stale := curSnap.ID != indexedSnap.ID || len(modified) > 0 || len(added) > 0 || len(removed) > 0
	return StaleIndexReport{
		Stale:                 stale,
		Workspace:             ws,
		WorkspaceGeneration:   wsGen,
		IndexedSnapshotID:     indexedSnap.ID,
		CurrentDiskSnapshotID: curSnap.ID,
		ModifiedFiles:         modified,
		AddedFiles:            added,
		RemovedFiles:          removed,
		CheckedAt:             time.Now().UTC(),
	}, nil
}

// Cancel stops any active indexing operation matching id (or any active op if id == "").
func (li *LivingIndex) Cancel(id string) bool {
	li.inFlightMu.Lock()
	defer li.inFlightMu.Unlock()
	if li.inFlightStop == nil {
		return false
	}
	if id != "" && li.inFlightID != id {
		return false
	}
	li.inFlightStop()
	return true
}

// Refresh incrementally updates the Living Codebase graph.
// Dirty drafts are overlaid in memory ONLY and explicitly labeled as DIRTY_DRAFT_OVERLAY,
// never mutating disk or silently pretending to be saved disk state.
func (li *LivingIndex) Refresh(ctx context.Context, opID string, dirtyDrafts []DirtyDraft) (LivingIndexSummary, error) {
	start := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	li.inFlightMu.Lock()
	if li.inFlightStop != nil {
		li.inFlightMu.Unlock()
		cancel()
		return LivingIndexSummary{}, fmt.Errorf("INDEX_BUSY: cancel or wait for current indexing operation")
	}
	li.inFlightID = opID
	li.inFlightStop = cancel
	li.inFlightMu.Unlock()
	defer func() {
		cancel()
		li.inFlightMu.Lock()
		li.inFlightID = ""
		li.inFlightStop = nil
		li.inFlightMu.Unlock()
	}()

	tScanStart := time.Now()
	diskFiles, diskSnap, warnings, err := scan(ctx, li.workspace)
	if err != nil {
		return LivingIndexSummary{}, err
	}
	scanMS := time.Since(tScanStart).Milliseconds()
	tCacheStart := time.Now()

	// Map validated dirty drafts
	draftMap := map[string]DirtyDraft{}
	dirtyList := []string{}
	for _, d := range dirtyDrafts {
		if d.File == "" {
			continue
		}
		resolved, err := fsTools.ResolvePath(li.workspace, d.File)
		if err != nil || !strings.HasSuffix(resolved, ".go") {
			continue
		}
		h := digest([]byte(d.Content))
		d.File = resolved
		d.Hash = h
		draftMap[resolved] = d
		dirtyList = append(dirtyList, resolved)
	}
	sort.Strings(dirtyList)

	// Build effective file list & hashes (disk + optional dirty overlay)
	effectiveFiles := make([]sourceFile, 0, len(diskFiles))
	effectiveHashes := make(map[string]string, len(diskFiles))
	for _, f := range diskFiles {
		if d, ok := draftMap[f.path]; ok {
			f.data = []byte(d.Content)
			effectiveHashes[f.path] = d.Hash
		} else {
			effectiveHashes[f.path] = diskSnap.Versions[f.path]
		}
		effectiveFiles = append(effectiveFiles, f)
	}

	// Compute effective snapshot ID (distinct from diskSnapshotID whenever dirty drafts exist)
	mode := "DISK_SNAPSHOT"
	effectiveSnapID := diskSnap.ID
	if len(dirtyList) > 0 {
		mode = "DIRTY_DRAFT_OVERLAY"
		h := sha256.New()
		fmt.Fprintf(h, "disk=%s\x00", diskSnap.ID)
		for _, p := range dirtyList {
			fmt.Fprintf(h, "dirty=%s\x00%s\x00", p, draftMap[p].Hash)
		}
		effectiveSnapID = hex.EncodeToString(h.Sum(nil))
		warnings = append(warnings, "DIRTY_DRAFT_OVERLAY: unsaved editor drafts are analyzed separately from disk snapshot; disk files were not modified")
	}

	// Fast-path cache check: if effective snapshot is identical to current graph, return cached summary
	li.mu.RLock()
	if li.graph != nil && li.meta.EffectiveSnapshotID == effectiveSnapID && li.meta.DiskSnapshotID == diskSnap.ID {
		meta := li.meta
		totalMS := time.Since(start).Milliseconds()
		meta.DurationMS = totalMS
		meta.Timings = IndexTimings{
			ScanMS:       scanMS,
			CacheCheckMS: time.Since(tCacheStart).Milliseconds(),
			TotalMS:      totalMS,
		}
		unresolved := append([]Unresolved(nil), li.graph.unresolved...)
		li.mu.RUnlock()
		return LivingIndexSummary{
			Metadata:       meta,
			ChangedFiles:   []string{},
			ChangedSymbols: []LivingNode{},
			Unresolved:     unresolved,
		}, nil
	}
	prevHashes := make(map[string]string, len(li.prevHashes))
	for k, v := range li.prevHashes {
		prevHashes[k] = v
	}
	prevSymbols := make(map[string]LivingNode, len(li.prevSymbols))
	for k, v := range li.prevSymbols {
		prevSymbols[k] = v
	}
	li.mu.RUnlock()

	// Determine changed, cached, and invalidated files
	changedFiles := []string{}
	cachedASTs := map[string]*ast.File{}
	invalidated := 0
	for p, h := range effectiveHashes {
		if oldH, ok := prevHashes[p]; !ok || oldH != h {
			changedFiles = append(changedFiles, p)
		} else {
			// File unchanged since last index
			cachedASTs[p] = &ast.File{} // marker for cache hit accounting
		}
	}
	for oldP := range prevHashes {
		if _, ok := effectiveHashes[oldP]; !ok {
			invalidated++
			changedFiles = append(changedFiles, oldP)
		}
	}
	sort.Strings(changedFiles)

	cacheCheckMS := time.Since(tCacheStart).Milliseconds()
	g := newLivingGraph(ctx, effectiveSnapID)
	reparsed, cached, err := g.build(effectiveFiles, effectiveHashes, cachedASTs)
	if err != nil {
		return LivingIndexSummary{}, err
	}

	if g.partialType {
		warnings = append(warnings, "PARTIAL_TYPE_INFORMATION: unresolved external imports or type errors; static relationships are partial and not claimed complete")
	}

	// Track changed symbols
	changedSet := map[string]bool{}
	for _, cf := range changedFiles {
		changedSet[cf] = true
	}
	changedSymbols := []LivingNode{}
	for _, n := range g.nodes {
		if n.Kind == "PACKAGE" || n.Kind == "FILE" {
			continue
		}
		if changedSet[n.Location.File] {
			changedSymbols = append(changedSymbols, n)
		} else if oldN, ok := prevSymbols[n.ID]; !ok || oldN.SourceFingerprint != n.SourceFingerprint {
			changedSymbols = append(changedSymbols, n)
		}
	}
	sort.Slice(changedSymbols, func(i, j int) bool { return changedSymbols[i].ID < changedSymbols[j].ID })

	li.mu.RLock()
	wsGen := li.workspaceGen
	li.mu.RUnlock()

	meta := IndexMetadata{
		Workspace:           li.workspace,
		WorkspaceGeneration: wsGen,
		DiskSnapshotID:      diskSnap.ID,
		EffectiveSnapshotID: effectiveSnapID,
		Mode:                mode,
		DirtyFiles:          dirtyList,
		FilesIndexed:        len(effectiveFiles),
		ReparsedFiles:       reparsed,
		CachedFiles:         cached,
		InvalidatedFiles:    invalidated,
		NodeCount:           len(g.nodes),
		EdgeCount:           len(g.edges),
		PartialTypeInfo:     g.partialType,
		Complete:            diskSnap.Complete && !g.truncated && !g.partialType,
		Truncated:           g.truncated || !diskSnap.Complete,
		IndexedAt:           time.Now().UTC(),
		DurationMS:          time.Since(start).Milliseconds(),
		Timings: IndexTimings{
			ScanMS:       scanMS,
			CacheCheckMS: cacheCheckMS,
			ParseMS:      g.parseMS,
			TypeCheckMS:  g.typeCheckMS,
			GraphBuildMS: g.graphMS,
			TotalMS:      time.Since(start).Milliseconds(),
		},
		Warnings:    warnings,
		Diagnostics: g.diagnostics,
	}

	li.mu.Lock()
	li.graph = g
	li.meta = meta
	li.indexedDiskSnap = diskSnap
	li.prevHashes = effectiveHashes
	li.prevSymbols = make(map[string]LivingNode, len(g.nodes))
	for k, v := range g.nodes {
		li.prevSymbols[k] = v
	}
	li.mu.Unlock()

	return LivingIndexSummary{
		Metadata:       meta,
		ChangedFiles:   changedFiles,
		ChangedSymbols: changedSymbols,
		Unresolved:     append([]Unresolved(nil), g.unresolved...),
	}, nil
}

func (li *LivingIndex) snapshotGraph() (*livingGraph, IndexMetadata, error) {
	li.mu.RLock()
	defer li.mu.RUnlock()
	if li.graph == nil {
		return nil, IndexMetadata{}, fmt.Errorf("INDEX_NOT_READY: call Refresh first")
	}
	return li.graph, li.meta, nil
}

// FindSymbol searches indexed symbols by substring and optional kind.
func (li *LivingIndex) FindSymbol(ctx context.Context, query, kind string, limit int) (SymbolSearchResult, error) {
	g, meta, err := li.snapshotGraph()
	if err != nil {
		return SymbolSearchResult{}, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := strings.ToLower(strings.TrimSpace(query))
	k := strings.ToUpper(strings.TrimSpace(kind))
	matches := []LivingNode{}
	for _, n := range g.nodes {
		if ctx != nil && ctx.Err() != nil {
			return SymbolSearchResult{}, ctx.Err()
		}
		if k != "" && n.Kind != k {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(n.Name), q) && !strings.Contains(strings.ToLower(n.Package), q) {
			continue
		}
		matches = append(matches, n)
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].Name != matches[j].Name {
			return matches[i].Name < matches[j].Name
		}
		return matches[i].ID < matches[j].ID
	})
	truncated := false
	if len(matches) > limit {
		matches = matches[:limit]
		truncated = true
	}
	return SymbolSearchResult{Metadata: meta, Query: query, Matches: matches, Truncated: truncated}, nil
}

// FindReferences returns static references, heuristic interface candidates, and unresolved dynamic calls.
func (li *LivingIndex) FindReferences(ctx context.Context, symbolID string) (ReferenceReport, error) {
	g, meta, err := li.snapshotGraph()
	if err != nil {
		return ReferenceReport{}, err
	}
	sym, ok := g.nodes[symbolID]
	if !ok {
		return ReferenceReport{}, fmt.Errorf("SYMBOL_NOT_FOUND: %s", symbolID)
	}
	rep := ReferenceReport{
		Metadata:           meta,
		Symbol:             sym,
		StaticReferences:   []LivingEdge{},
		HeuristicCandidate: []LivingEdge{},
		DynamicUnresolved:  []Unresolved{},
	}
	for _, e := range g.edges {
		if ctx != nil && ctx.Err() != nil {
			return ReferenceReport{}, ctx.Err()
		}
		if e.Target != symbolID {
			continue
		}
		if e.Heuristic || e.Confidence == ConfidenceHeuristicCandidate {
			rep.HeuristicCandidate = append(rep.HeuristicCandidate, e)
		} else {
			rep.StaticReferences = append(rep.StaticReferences, e)
		}
	}
	for _, u := range g.unresolved {
		if u.Name == sym.Name || strings.HasSuffix(sym.Name, "."+u.Name) {
			rep.DynamicUnresolved = append(rep.DynamicUnresolved, u)
		}
	}
	return rep, nil
}

// GetDependencies returns a bounded dependency subgraph around targetID.
func (li *LivingIndex) GetDependencies(ctx context.Context, targetID string, depth, limit int) (DependencyGraph, error) {
	g, meta, err := li.snapshotGraph()
	if err != nil {
		return DependencyGraph{}, err
	}
	root, ok := g.nodes[targetID]
	if !ok {
		return DependencyGraph{}, fmt.Errorf("SYMBOL_NOT_FOUND: %s", targetID)
	}
	if depth <= 0 {
		depth = 2
	}
	if depth > 6 {
		depth = 6
	}
	if limit <= 0 {
		limit = 80
	}
	if limit > 300 {
		limit = 300
	}
	seen := map[string]LivingNode{targetID: root}
	seenDepth := map[string]int{targetID: 0}
	queue := []string{targetID}
	truncated := false

	for len(queue) > 0 {
		if ctx != nil && ctx.Err() != nil {
			return DependencyGraph{}, ctx.Err()
		}
		cur := queue[0]
		queue = queue[1:]
		d := seenDepth[cur]
		if d >= depth {
			continue
		}
		for _, e := range g.edges {
			other := ""
			if e.Source == cur {
				other = e.Target
			} else if e.Target == cur {
				other = e.Source
			}
			if other == "" {
				continue
			}
			if _, exists := seen[other]; exists {
				continue
			}
			if len(seen) >= limit {
				truncated = true
				continue
			}
			if node, exists := g.nodes[other]; exists {
				node.Depth = d + 1
				seen[other] = node
				seenDepth[other] = d + 1
				queue = append(queue, other)
			}
		}
	}

	nodes := make([]LivingNode, 0, len(seen))
	for _, n := range seen {
		nodes = append(nodes, n)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })

	edges := []LivingEdge{}
	for _, e := range g.edges {
		if _, ok1 := seen[e.Source]; ok1 {
			if _, ok2 := seen[e.Target]; ok2 {
				edges = append(edges, e)
			}
		}
	}
	return DependencyGraph{
		Metadata:  meta,
		Root:      root,
		Nodes:     nodes,
		Edges:     edges,
		Total:     len(g.nodes),
		Truncated: truncated,
	}, nil
}

// GetCallers returns direct callers, direct callees, heuristic interface calls, and implementations.
func (li *LivingIndex) GetCallers(ctx context.Context, symbolID string) (CallersReport, error) {
	g, meta, err := li.snapshotGraph()
	if err != nil {
		return CallersReport{}, err
	}
	sym, ok := g.nodes[symbolID]
	if !ok {
		return CallersReport{}, fmt.Errorf("SYMBOL_NOT_FOUND: %s", symbolID)
	}
	rep := CallersReport{
		Metadata:                 meta,
		Symbol:                   sym,
		DirectCallers:            []LivingEdge{},
		DirectCallees:            []LivingEdge{},
		HeuristicInterfaceCalls:  []LivingEdge{},
		InterfaceImplementations: []LivingEdge{},
		DynamicUnresolved:        []Unresolved{},
	}
	for _, e := range g.edges {
		if ctx != nil && ctx.Err() != nil {
			return CallersReport{}, ctx.Err()
		}
		switch {
		case e.Target == symbolID && e.Type == "CALLS":
			rep.DirectCallers = append(rep.DirectCallers, e)
		case e.Source == symbolID && e.Type == "CALLS":
			rep.DirectCallees = append(rep.DirectCallees, e)
		case (e.Target == symbolID || e.Source == symbolID) && e.Type == "INTERFACE_DISPATCH_CANDIDATE":
			rep.HeuristicInterfaceCalls = append(rep.HeuristicInterfaceCalls, e)
		case (e.Target == symbolID || e.Source == symbolID) && e.Type == "IMPLEMENTS":
			rep.InterfaceImplementations = append(rep.InterfaceImplementations, e)
		}
	}
	for _, u := range g.unresolved {
		if u.Name == sym.Name || strings.HasSuffix(sym.Name, "."+u.Name) || u.Location.File == sym.Location.File && u.Location.Line >= sym.Location.Line && u.Location.Line <= sym.Location.EndLine {
			rep.DynamicUnresolved = append(rep.DynamicUnresolved, u)
		}
	}
	return rep, nil
}

// GetAffectedSymbols computes reverse impact from seed symbol IDs or file paths,
// strictly separating guaranteed static impact from heuristic interface impact.
func (li *LivingIndex) GetAffectedSymbols(ctx context.Context, seedIDs []string, depth int) (AffectedReport, error) {
	g, meta, err := li.snapshotGraph()
	if err != nil {
		return AffectedReport{}, err
	}
	if depth <= 0 {
		depth = 4
	}
	if depth > 8 {
		depth = 8
	}

	seeds := []LivingNode{}
	seedSet := map[string]bool{}
	for _, id := range seedIDs {
		if n, ok := g.nodes[id]; ok {
			if !seedSet[id] {
				seedSet[id] = true
				seeds = append(seeds, n)
			}
			// If seed is a FILE, include its declared symbols
			if n.Kind == "FILE" {
				for _, e := range g.edges {
					if e.Type == "DECLARES" && e.Source == id && !seedSet[e.Target] {
						if sym, ok := g.nodes[e.Target]; ok {
							seedSet[e.Target] = true
							seeds = append(seeds, sym)
						}
					}
				}
			}
		} else if fid, ok := g.fileIDs[id]; ok {
			if n, ok := g.nodes[fid]; ok && !seedSet[fid] {
				seedSet[fid] = true
				seeds = append(seeds, n)
				for _, e := range g.edges {
					if e.Type == "DECLARES" && e.Source == fid && !seedSet[e.Target] {
						if sym, ok := g.nodes[e.Target]; ok {
							seedSet[e.Target] = true
							seeds = append(seeds, sym)
						}
					}
				}
			}
		}
	}

	// BFS along incoming edges, tracking whether path used any heuristic edge
	type state struct {
		id        string
		d         int
		heuristic bool
	}
	visitedStatic := map[string]bool{}
	visitedHeuristic := map[string]bool{}
	queue := []state{}
	for id := range seedSet {
		visitedStatic[id] = true
		queue = append(queue, state{id: id, d: 0, heuristic: false})
	}
	usedEdges := []LivingEdge{}

	for len(queue) > 0 {
		if ctx != nil && ctx.Err() != nil {
			return AffectedReport{}, ctx.Err()
		}
		cur := queue[0]
		queue = queue[1:]
		if cur.d >= depth {
			continue
		}
		for _, e := range g.edges {
			if e.Target != cur.id {
				continue
			}
			if e.Type != "CALLS" && e.Type != "REFERENCES" && e.Type != "INTERFACE_DISPATCH_CANDIDATE" && e.Type != "IMPLEMENTS" {
				continue
			}
			isHeur := cur.heuristic || e.Heuristic || e.Type == "INTERFACE_DISPATCH_CANDIDATE"
			if !isHeur {
				if !visitedStatic[e.Source] {
					visitedStatic[e.Source] = true
					usedEdges = append(usedEdges, e)
					queue = append(queue, state{id: e.Source, d: cur.d + 1, heuristic: false})
				}
			} else {
				if !visitedStatic[e.Source] && !visitedHeuristic[e.Source] {
					visitedHeuristic[e.Source] = true
					usedEdges = append(usedEdges, e)
					queue = append(queue, state{id: e.Source, d: cur.d + 1, heuristic: true})
				}
			}
		}
	}

	staticNodes := []LivingNode{}
	for id := range visitedStatic {
		if !seedSet[id] {
			if n, ok := g.nodes[id]; ok {
				staticNodes = append(staticNodes, n)
			}
		}
	}
	heurNodes := []LivingNode{}
	for id := range visitedHeuristic {
		if !seedSet[id] && !visitedStatic[id] {
			if n, ok := g.nodes[id]; ok {
				heurNodes = append(heurNodes, n)
			}
		}
	}
	sort.Slice(staticNodes, func(i, j int) bool { return staticNodes[i].ID < staticNodes[j].ID })
	sort.Slice(heurNodes, func(i, j int) bool { return heurNodes[i].ID < heurNodes[j].ID })

	// Related tests
	tests := []Test{}
	for tid, tmeta := range g.testMeta {
		if visitedStatic[tid] {
			tmeta.Relation = "STATIC_REFERENCE_PATH"
			tmeta.Reason = "guaranteed static call/reference path reaches target"
			tests = append(tests, tmeta)
		} else if visitedHeuristic[tid] {
			tmeta.Relation = "HEURISTIC_INTERFACE_PATH"
			tmeta.Reason = "heuristic interface dispatch path reaches target; runtime dispatch not proven"
			tests = append(tests, tmeta)
		} else {
			for _, s := range seeds {
				if tmeta.Package == s.Package {
					tmeta.Relation = "PACKAGE_CANDIDATE"
					tmeta.Reason = "same package only; no direct static call proven"
					tests = append(tests, tmeta)
					break
				}
			}
		}
	}
	sort.Slice(tests, func(i, j int) bool {
		if tests[i].Relation != tests[j].Relation {
			return tests[i].Relation < tests[j].Relation
		}
		return tests[i].File+tests[i].Name < tests[j].File+tests[j].Name
	})

	affectedFileSet := map[string]bool{}
	for _, n := range seeds {
		if strings.TrimSpace(n.Location.File) != "" {
			affectedFileSet[n.Location.File] = true
		}
	}
	for _, n := range staticNodes {
		if strings.TrimSpace(n.Location.File) != "" {
			affectedFileSet[n.Location.File] = true
		}
	}
	for _, n := range heurNodes {
		if strings.TrimSpace(n.Location.File) != "" {
			affectedFileSet[n.Location.File] = true
		}
	}
	for _, tst := range tests {
		if strings.TrimSpace(tst.File) != "" {
			affectedFileSet[tst.File] = true
		}
	}
	affectedFiles := make([]string, 0, len(affectedFileSet))
	for f := range affectedFileSet {
		affectedFiles = append(affectedFiles, f)
	}
	sort.Strings(affectedFiles)

	return AffectedReport{
		Metadata:          meta,
		Seeds:             seeds,
		GuaranteedStatic:  staticNodes,
		HeuristicAffected: heurNodes,
		AffectedFiles:     affectedFiles,
		RelatedTests:      tests,
		Edges:             usedEdges,
	}, nil
}

// GetRelevantTests returns candidate tests for a symbol or file.
func (li *LivingIndex) GetRelevantTests(ctx context.Context, targetID string, depth int) ([]Test, IndexMetadata, error) {
	aff, err := li.GetAffectedSymbols(ctx, []string{targetID}, depth)
	if err != nil {
		return nil, IndexMetadata{}, err
	}
	return aff.RelatedTests, aff.Metadata, nil
}

// ExplainRelationship finds the shortest provenance-backed relationship path between sourceID and targetID.
func (li *LivingIndex) ExplainRelationship(ctx context.Context, sourceID, targetID string) (RelationshipExplanation, error) {
	g, meta, err := li.snapshotGraph()
	if err != nil {
		return RelationshipExplanation{}, err
	}
	src, ok1 := g.nodes[sourceID]
	dst, ok2 := g.nodes[targetID]
	if !ok1 || !ok2 {
		return RelationshipExplanation{}, fmt.Errorf("SYMBOL_NOT_FOUND")
	}
	exp := RelationshipExplanation{
		Metadata:  meta,
		Source:    src,
		Target:    dst,
		PathEdges: []LivingEdge{},
		PathNodes: []LivingNode{},
	}
	if sourceID == targetID {
		exp.Connected = true
		exp.Guaranteed = true
		exp.PathNodes = []LivingNode{src}
		exp.Explanation = "Identical symbol node."
		return exp, nil
	}

	// BFS shortest directed path from sourceID to targetID
	prevEdge := map[string]LivingEdge{}
	visited := map[string]bool{sourceID: true}
	queue := []string{sourceID}
	found := false

	for len(queue) > 0 && !found {
		if ctx != nil && ctx.Err() != nil {
			return RelationshipExplanation{}, ctx.Err()
		}
		cur := queue[0]
		queue = queue[1:]
		for _, e := range g.edges {
			if e.Source != cur || visited[e.Target] {
				continue
			}
			visited[e.Target] = true
			prevEdge[e.Target] = e
			if e.Target == targetID {
				found = true
				break
			}
			queue = append(queue, e.Target)
		}
	}

	if !found {
		exp.Explanation = fmt.Sprintf("No directed path found from %s to %s in snapshot %s.", src.Name, dst.Name, meta.EffectiveSnapshotID[:12])
		return exp, nil
	}

	// Reconstruct path
	revEdges := []LivingEdge{}
	cur := targetID
	anyHeuristic := false
	for cur != sourceID {
		e := prevEdge[cur]
		if e.Heuristic || e.Confidence == ConfidenceHeuristicCandidate {
			anyHeuristic = true
		}
		revEdges = append(revEdges, e)
		cur = e.Source
	}
	for i := len(revEdges) - 1; i >= 0; i-- {
		exp.PathEdges = append(exp.PathEdges, revEdges[i])
	}
	exp.PathNodes = append(exp.PathNodes, src)
	for _, e := range exp.PathEdges {
		if n, ok := g.nodes[e.Target]; ok {
			exp.PathNodes = append(exp.PathNodes, n)
		}
	}
	exp.Connected = true
	exp.Heuristic = anyHeuristic
	exp.Guaranteed = !anyHeuristic && !meta.PartialTypeInfo
	if anyHeuristic {
		exp.Explanation = fmt.Sprintf("Connected in %d step(s) via heuristic/interface dispatch path (runtime target not statically proven).", len(exp.PathEdges))
	} else {
		exp.Explanation = fmt.Sprintf("Connected in %d step(s) via statically resolved AST/type relationships.", len(exp.PathEdges))
	}
	return exp, nil
}
