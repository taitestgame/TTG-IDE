package impact

import "time"

// Epistemic and confidence classifications for Living Codebase relationships.
const (
	ConfidenceStaticResolved         = "STATIC_RESOLVED"
	ConfidenceASTDeclaration         = "AST_DECLARATION"
	ConfidenceHeuristicCandidate     = "HEURISTIC_CANDIDATE"
	ConfidenceDynamicUnresolved      = "DYNAMIC_UNRESOLVED"
	ConfidencePartialTypeInformation = "PARTIAL_TYPE_INFORMATION"
)

// DirtyDraft represents unsaved editor content kept strictly distinct from disk state.
type DirtyDraft struct {
	File    string `json:"file"`
	Content string `json:"content"`
	Hash    string `json:"hash"`
}

// LivingNode extends graph node metadata with explicit source provenance.
type LivingNode struct {
	Node
	SourceFingerprint string `json:"sourceFingerprint"`
	SnapshotID        string `json:"snapshotId"`
	Generated         bool   `json:"generated,omitempty"`
	Provenance        string `json:"provenance"`
}

// LivingEdge extends graph edge metadata with source fingerprint and epistemic classification.
type LivingEdge struct {
	Edge
	SourceFingerprint string `json:"sourceFingerprint"`
	SnapshotID        string `json:"snapshotId"`
	Heuristic         bool   `json:"heuristic"`
	Provenance        string `json:"provenance"`
}

// IndexTimings breaks down indexing duration across pipeline stages.
type IndexTimings struct {
	ScanMS       int64 `json:"scanMs"`
	CacheCheckMS int64 `json:"cacheCheckMs"`
	ParseMS      int64 `json:"parseMs"`
	TypeCheckMS  int64 `json:"typeCheckMs"`
	GraphBuildMS int64 `json:"graphBuildMs"`
	TotalMS      int64 `json:"totalMs"`
}

// IndexMetadata reports snapshot identity, completeness, and dirty-draft separation.
type IndexMetadata struct {
	Workspace           string       `json:"workspace"`
	WorkspaceGeneration uint64       `json:"workspaceGeneration"`
	DiskSnapshotID      string       `json:"diskSnapshotId"`
	EffectiveSnapshotID string       `json:"effectiveSnapshotId"`
	Mode                string       `json:"mode"` // DISK_SNAPSHOT or DIRTY_DRAFT_OVERLAY
	DirtyFiles          []string     `json:"dirtyFiles"`
	FilesIndexed        int          `json:"filesIndexed"`
	ReparsedFiles       int          `json:"reparsedFiles"`
	CachedFiles         int          `json:"cachedFiles"`
	InvalidatedFiles    int          `json:"invalidatedFiles"`
	NodeCount           int          `json:"nodeCount"`
	EdgeCount           int          `json:"edgeCount"`
	PartialTypeInfo     bool         `json:"partialTypeInfo"`
	Complete            bool         `json:"complete"`
	Truncated           bool         `json:"truncated"`
	IndexedAt           time.Time    `json:"indexedAt"`
	DurationMS          int64        `json:"durationMs"`
	Timings             IndexTimings `json:"timings"`
	Warnings            []string     `json:"warnings"`
	Diagnostics         []string     `json:"diagnostics"`
}

// LivingIndexSummary is returned to callers after indexing or incremental refresh.
type LivingIndexSummary struct {
	Metadata       IndexMetadata `json:"metadata"`
	ChangedFiles   []string      `json:"changedFiles"`
	ChangedSymbols []LivingNode  `json:"changedSymbols"`
	Unresolved     []Unresolved  `json:"unresolved"`
}

// SymbolSearchResult contains bounded symbol lookup results.
type SymbolSearchResult struct {
	Metadata  IndexMetadata `json:"metadata"`
	Query     string        `json:"query"`
	Matches   []LivingNode  `json:"matches"`
	Truncated bool          `json:"truncated"`
}

// ReferenceReport separates guaranteed static references from heuristic or dynamic ones.
type ReferenceReport struct {
	Metadata           IndexMetadata `json:"metadata"`
	Symbol             LivingNode    `json:"symbol"`
	StaticReferences   []LivingEdge  `json:"staticReferences"`
	HeuristicCandidate []LivingEdge  `json:"heuristicCandidates"`
	DynamicUnresolved  []Unresolved  `json:"dynamicUnresolved"`
}

// DependencyGraph is a bounded, paginated subgraph for UI rendering and analysis.
type DependencyGraph struct {
	Metadata  IndexMetadata `json:"metadata"`
	Root      LivingNode    `json:"root"`
	Nodes     []LivingNode  `json:"nodes"`
	Edges     []LivingEdge  `json:"edges"`
	Total     int           `json:"total"`
	Truncated bool          `json:"truncated"`
}

// CallersReport lists callers, callees, and interface implementations for a symbol.
type CallersReport struct {
	Metadata                 IndexMetadata `json:"metadata"`
	Symbol                   LivingNode    `json:"symbol"`
	DirectCallers            []LivingEdge  `json:"directCallers"`
	DirectCallees            []LivingEdge  `json:"directCallees"`
	HeuristicInterfaceCalls  []LivingEdge  `json:"heuristicInterfaceCalls"`
	InterfaceImplementations []LivingEdge  `json:"interfaceImplementations"`
	DynamicUnresolved        []Unresolved  `json:"dynamicUnresolved"`
}

// StaleIndexReport reports whether the disk workspace has drifted since the last LivingIndex Refresh.
type StaleIndexReport struct {
	Stale                 bool      `json:"stale"`
	Workspace             string    `json:"workspace"`
	WorkspaceGeneration   uint64    `json:"workspaceGeneration"`
	IndexedSnapshotID     string    `json:"indexedSnapshotId"`
	CurrentDiskSnapshotID string    `json:"currentDiskSnapshotId"`
	ModifiedFiles         []string  `json:"modifiedFiles,omitempty"`
	AddedFiles            []string  `json:"addedFiles,omitempty"`
	RemovedFiles          []string  `json:"removedFiles,omitempty"`
	CheckedAt             time.Time `json:"checkedAt"`
}

// AffectedReport distinguishes guaranteed static impact from heuristic impact.
type AffectedReport struct {
	Metadata          IndexMetadata `json:"metadata"`
	Seeds             []LivingNode  `json:"seeds"`
	GuaranteedStatic  []LivingNode  `json:"guaranteedStatic"`
	HeuristicAffected []LivingNode  `json:"heuristicAffected"`
	AffectedFiles     []string      `json:"affectedFiles"`
	RelatedTests      []Test        `json:"relatedTests"`
	Edges             []LivingEdge  `json:"edges"`
	Truncated         bool          `json:"truncated"`
}

// RelationshipExplanation explains the shortest provenance-backed path between two symbols.
type RelationshipExplanation struct {
	Metadata    IndexMetadata `json:"metadata"`
	Source      LivingNode    `json:"source"`
	Target      LivingNode    `json:"target"`
	Connected   bool          `json:"connected"`
	Guaranteed  bool          `json:"guaranteed"`
	Heuristic   bool          `json:"heuristic"`
	PathEdges   []LivingEdge  `json:"pathEdges"`
	PathNodes   []LivingNode  `json:"pathNodes"`
	Explanation string        `json:"explanation"`
}

// SymbolDetailResult aggregates symbol details for the Living Codebase UI.
type SymbolDetailResult struct {
	Metadata      IndexMetadata   `json:"metadata"`
	Symbol        LivingNode      `json:"symbol"`
	References    ReferenceReport `json:"references"`
	Callers       CallersReport   `json:"callers"`
	Graph         DependencyGraph `json:"graph"`
	Affected      AffectedReport  `json:"affected"`
	RelevantTests []Test          `json:"relevantTests"`
}
