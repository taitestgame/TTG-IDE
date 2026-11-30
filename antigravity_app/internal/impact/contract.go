// Package impact provides bounded, read-only Go source evidence. It never runs
// a compiler, a model, project hooks, or tests while analyzing source.
package impact

import "time"

type Request struct {
	ID          string `json:"id"`
	Workspace   string `json:"workspace"`
	File        string `json:"file"`
	Scope       string `json:"scope"` // auto, symbol, file
	Line        int    `json:"line"`
	Column      int    `json:"column"` // Monaco UTF-16 column, one based
	Selection   string `json:"selection"`
	EditorDirty bool   `json:"editorDirty"`
	SnapshotID  string `json:"snapshotId"`
	MaxDepth    int    `json:"maxDepth"`
	MaxNodes    int    `json:"maxNodes"`
}
type Location struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Column  int    `json:"column"`
	EndLine int    `json:"endLine"`
}
type Node struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Name     string   `json:"name"`
	Package  string   `json:"package"`
	Location Location `json:"location"`
	Relation string   `json:"relation"`
	Depth    int      `json:"depth"`
}
type Edge struct {
	Source     string   `json:"source"`
	Target     string   `json:"target"`
	Type       string   `json:"type"`
	Evidence   Location `json:"evidence"`
	Method     string   `json:"method"`
	Confidence string   `json:"confidence"` // STATIC_RESOLVED, AST_DECLARATION, CANDIDATE
}
type Unresolved struct {
	Name     string   `json:"name"`
	Reason   string   `json:"reason"`
	Location Location `json:"location"`
}
type Test struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Package   string `json:"package"`
	Directory string `json:"directory"`
	ModuleDir string `json:"moduleDir"`
	File      string `json:"file"`
	Line      int    `json:"line"`
	Relation  string `json:"relation"`
	Reason    string `json:"reason"`
	Status    string `json:"status"`
}
type Snapshot struct {
	ID          string            `json:"id"`
	Mode        string            `json:"mode"`
	AnalyzedAt  time.Time         `json:"analyzedAt"`
	FileHash    string            `json:"fileHash"`
	EditorDirty bool              `json:"editorDirty"`
	Stale       bool              `json:"stale"`
	Complete    bool              `json:"complete"`
	Files       int               `json:"files"`
	Bytes       int64             `json:"bytes"`
	Versions    map[string]string `json:"-"` // server-only, bounded; never source contents
	Metadata    map[string]string `json:"-"`
}
type Result struct {
	ID            string       `json:"id"`
	Workspace     string       `json:"workspace"`
	Target        Node         `json:"target"`
	Snapshot      Snapshot     `json:"snapshot"`
	Nodes         []Node       `json:"nodes"`
	Edges         []Edge       `json:"edges"`
	Tests         []Test       `json:"tests"`
	Warnings      []string     `json:"warnings"`
	Unresolved    []Unresolved `json:"unresolved"`
	Diagnostics   []string     `json:"diagnostics"`
	DurationMS    int64        `json:"durationMs"`
	Truncated     bool         `json:"truncated"`
	DirectCallers int          `json:"directCallers"`
	References    int          `json:"references"`
}
