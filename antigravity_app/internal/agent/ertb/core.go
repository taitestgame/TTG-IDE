// ============================================================================
// TỆP: internal/agent/ertb/core.go
// MỤC ĐÍCH: ERTB-Core Production Package — Giao thức Raw Tool Call (v4 !patch +
//           Next !delta / !graph), AST Semantic Precondition (EXPECT), Host-Locked
//           Safety Policy và CanonicalToolIR phục vụ Giai đoạn 1 (Shadow Mode).
// ============================================================================

package ertb

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxERTBPayloadBytes = 256 * 1024 // Giới hạn 256KB cho mỗi payload phân tích trong Shadow Mode
)

// ProtocolMode định danh các họ giao thức trong kiến trúc ERTB Hybrid.
type ProtocolMode string

const (
	ProtocolNativeJSON       ProtocolMode = "NATIVE_JSON"
	ProtocolERTBV4Patch      ProtocolMode = "ERTB_V4_PATCH"
	ProtocolSemanticDelta    ProtocolMode = "ERTB_SEMANTIC_DELTA"
	ProtocolExecutableDAG    ProtocolMode = "ERTB_EXECUTABLE_GRAPH"
	ProtocolERTBUltraUnified ProtocolMode = "ERTB_ULTRA_UNIFIED"
)

// UnifiedCapability định danh 5 năng lực mô-đun bên trong ERTB-Ultra Unified Core.
type UnifiedCapability string

const (
	CapUnifiedPatch       UnifiedCapability = "PATCH"        // Sửa theo vị trí dòng và mã băm 12-hex (mọi ngôn ngữ)
	CapUnifiedDelta       UnifiedCapability = "DELTA"        // Sửa theo Go AST và tiền điều kiện EXPECT
	CapUnifiedGraph       UnifiedCapability = "GRAPH"        // Đồ thị nhiều bước (!delta + !patch + !verify + COMMIT_IF/ROLLBACK_ON)
	CapUnifiedYieldResume UnifiedCapability = "YIELD_RESUME" // Tạm dừng DAG khi bước sau phụ thuộc dữ liệu khám phá của bước trước
	CapUnifiedTool        UnifiedCapability = "TOOL"         // Gọi công cụ ngoài (!search, !bash, !mcp)
)

// SemanticDeltaDirective biểu diễn một lệnh `!delta <file>::<symbol>` có hỗ trợ
// Tiền Điều Kiện Ngữ Nghĩa (`EXPECT <lhs> = <rhs>` / `EXPECT_RETURN_FOR_BRANCH`).
// Chính sách kiểm tra AST (`go/parser`) luôn được khóa cứng tại Host/Harness.
type SemanticDeltaDirective struct {
	TargetFile       string `json:"targetFile"`
	SymbolName       string `json:"symbolName"`
	ExpectLHS        string `json:"expectLhs,omitempty"`
	ExpectRHS        string `json:"expectRhs,omitempty"`
	ExpectBranchCond string `json:"expectBranchCond,omitempty"`
	ExpectBranchRet  string `json:"expectBranchRet,omitempty"`
	OldExpr          string `json:"oldExpr"`
	NewExpr          string `json:"newExpr"`
}

// V4PatchDirective biểu diễn một lệnh `!patch <file> @L<start>..L<end>#<hash>` của ERTB-Ultra v4.
type V4PatchDirective struct {
	TargetFile string `json:"targetFile"`
	StartLine  int    `json:"startLine"`
	EndLine    int    `json:"endLine"`
	AnchorHash string `json:"anchorHash,omitempty"`
	NewString  string `json:"newString"`
	Encoding   string `json:"encoding,omitempty"`
}

// ERTBCallDirective biểu diễn một lệnh gọi công cụ trực tiếp `!call <ToolName> <args>` trong ERTB-Ultra Unified.
type ERTBCallDirective struct {
	ToolName  string         `json:"toolName"`
	Arguments map[string]any `json:"arguments"`
}

// ToolGraphNode biểu diễn 1 nút trong đồ thị `!graph`.
type ToolGraphNode struct {
	StepID             string                  `json:"stepId"`
	DependsOn          []string                `json:"dependsOn,omitempty"`
	Kind               string                  `json:"kind"` // "DELTA" | "PATCH" | "VERIFY" | "WEB_SEARCH" | "TERMINAL" | "MCP_CALL" | "YIELD_FOR_MODEL"
	VerifySpec         string                  `json:"verifySpec,omitempty"`
	ToolName           string                  `json:"toolName,omitempty"`
	ToolArgs           map[string]string       `json:"toolArgs,omitempty"`
	RequiresModelYield bool                    `json:"requiresModelYield,omitempty"`
	Delta              *SemanticDeltaDirective `json:"delta,omitempty"`
	Patch              *V4PatchDirective       `json:"patch,omitempty"`
}

// ExecutableToolGraph chứa danh sách các bước điều phối của 1 lượt suy luận.
type ExecutableToolGraph struct {
	TxID             string          `json:"txId,omitempty"`
	Nodes            []ToolGraphNode `json:"nodes"`
	CommitIfVerifyID string          `json:"commitIfVerifyId,omitempty"`
	RollbackOnFail   bool            `json:"rollbackOnFail,omitempty"`
}

// CanonicalOperation biểu diễn một thao tác công cụ đã được chuẩn hóa về dạng trung gian
// (không lưu mã nguồn nguyên văn trong telemetry mặc định, chỉ lưu metadata và SHA-256).
type CanonicalOperation struct {
	ToolName          string `json:"toolName"`
	TargetFile        string `json:"targetFile,omitempty"`
	SymbolOrSpan      string `json:"symbolOrSpan,omitempty"`
	PreconditionHash  string `json:"preconditionHash,omitempty"`
	MutatedResultHash string `json:"mutatedResultHash,omitempty"`
	IsMutating        bool   `json:"isMutating"`
}

// CanonicalToolIR là biểu diễn trung gian thống nhất giữa Native JSON, ERTB v4 và ERTB Next.
type CanonicalToolIR struct {
	ProtocolFamily string               `json:"protocolFamily"`
	Operations     []CanonicalOperation `json:"operations"`
	StateSHA256    string               `json:"stateSha256"`
}

// ShortHash trả về 12 ký tự hex đầu của SHA-256.
func ShortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:12]
}

// ComputeWorkspaceStateSHA256 tính mã băm SHA-256 rút gọn (16 hex) của tập file trong bộ nhớ.
func ComputeWorkspaceStateSHA256(files map[string]string) string {
	if len(files) == 0 {
		return "0000000000000000"
	}
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		_, _ = h.Write([]byte(k + "\x00" + files[k] + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// ComputeAnchorHash tính mã băm 12 ký tự hex của khoảng dòng [startLine..endLine] (1-indexed).
func ComputeAnchorHash(fileContent string, startLine, endLine int) string {
	lines := strings.Split(strings.ReplaceAll(fileContent, "\r\n", "\n"), "\n")
	if startLine < 1 {
		startLine = 1
	}
	if endLine > len(lines) {
		endLine = len(lines)
	}
	if startLine > endLine {
		return "000000000000"
	}
	var norm []string
	for i := startLine - 1; i < endLine; i++ {
		norm = append(norm, strings.TrimSpace(lines[i]))
	}
	return ShortHash(strings.Join(norm, "\n"))
}

// ComputeExactAnchorHash preserves indentation, trailing spaces and CR bytes.
// A 64-hex anchor selects exact matching; 12-hex anchors retain legacy semantics.
func ComputeExactAnchorHash(fileContent string, startLine, endLine int) string {
	lines := strings.Split(fileContent, "\n")
	if startLine < 1 || endLine < startLine || endLine > len(lines) {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(lines[startLine-1:endLine], "\n")))
	return hex.EncodeToString(sum[:])
}

// HasDotDotPathComponent checks complete path segments, allowing version..00.txt.
func HasDotDotPathComponent(p string) bool {
	normalized := strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func trimBackticksOrQuotes(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '`' && s[len(s)-1] == '`') || (s[0] == '"' && s[len(s)-1] == '"')) {
		return s[1 : len(s)-1]
	}
	return s
}

// ParseSemanticDeltaWire phân tích cú pháp lệnh `!delta <file>::<symbol>` với `EXPECT` và Host-Locked Guard.
func ParseSemanticDeltaWire(raw string) (*SemanticDeltaDirective, error) {
	if len(raw) > MaxERTBPayloadBytes {
		return nil, fmt.Errorf("DELTA_PAYLOAD_TOO_LARGE: %d bytes > %d limit", len(raw), MaxERTBPayloadBytes)
	}
	trimmed := strings.TrimSpace(raw)
	lowerTrimmed := strings.ToLower(trimmed)
	if idx := strings.Index(lowerTrimmed, "!delta "); idx > 0 {
		prefix := lowerTrimmed[:idx]
		if strings.Contains(prefix, "ví dụ") || strings.Contains(prefix, "example") || strings.Contains(prefix, "cú pháp") {
			return nil, fmt.Errorf("DELTA_INTENT_ISOLATION_BLOCKED: refusing to execute !delta inside explanatory prose")
		}
		trimmed = trimmed[idx:]
		lowerTrimmed = lowerTrimmed[idx:]
	}
	if !strings.HasPrefix(lowerTrimmed, "!delta ") {
		return nil, fmt.Errorf("DELTA_SYNTAX_INVALID: missing '!delta ' header")
	}

	lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	if len(lines) < 3 {
		return nil, fmt.Errorf("DELTA_TRUNCATED: incomplete !delta block")
	}
	if strings.TrimSpace(lines[len(lines)-1]) != ">>>" {
		return nil, fmt.Errorf("DELTA_UNTERMINATED: missing closing '>>>' delimiter")
	}

	header := strings.TrimSpace(lines[0][len("!delta "):])
	parts := strings.SplitN(header, "::", 2)
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return nil, fmt.Errorf("DELTA_HEADER_INVALID: expected '!delta <file>::<symbol>', got %q", lines[0])
	}

	dir := &SemanticDeltaDirective{
		TargetFile: filepath.ToSlash(strings.TrimSpace(parts[0])),
		SymbolName: strings.TrimSpace(parts[1]),
	}
	if HasDotDotPathComponent(dir.TargetFile) {
		return nil, fmt.Errorf("DELTA_PATH_TRAVERSAL_BLOCKED: %q contains '..' path segment", dir.TargetFile)
	}

	for _, line := range lines[1 : len(lines)-1] {
		l := strings.TrimSpace(line)
		if l == "" {
			continue
		}
		if strings.HasPrefix(l, "EXPECT ") {
			body := strings.TrimSpace(strings.TrimPrefix(l, "EXPECT "))
			eqIdx := strings.Index(body, "=")
			if eqIdx < 0 {
				return nil, fmt.Errorf("DELTA_EXPECT_SYNTAX: missing '=' in %q", l)
			}
			lhs := strings.TrimSpace(trimBackticksOrQuotes(body[:eqIdx]))
			rhs := strings.TrimSpace(trimBackticksOrQuotes(body[eqIdx+1:]))
			if lhs == "" || rhs == "" {
				return nil, fmt.Errorf("DELTA_EXPECT_EMPTY_SIDE: lhs=%q, rhs=%q", lhs, rhs)
			}
			dir.ExpectLHS = lhs
			dir.ExpectRHS = rhs
		} else if strings.HasPrefix(l, "EXPECT_RETURN_FOR_BRANCH ") {
			body := strings.TrimSpace(strings.TrimPrefix(l, "EXPECT_RETURN_FOR_BRANCH "))
			eqIdx := strings.Index(body, "=")
			if eqIdx < 0 {
				return nil, fmt.Errorf("DELTA_EXPECT_BRANCH_SYNTAX: missing '=' in %q", l)
			}
			bCond := strings.TrimSpace(trimBackticksOrQuotes(body[:eqIdx]))
			bRet := strings.TrimSpace(trimBackticksOrQuotes(body[eqIdx+1:]))
			if bCond == "" || bRet == "" {
				return nil, fmt.Errorf("DELTA_EXPECT_BRANCH_EMPTY: cond=%q, ret=%q", bCond, bRet)
			}
			dir.ExpectBranchCond = bCond
			dir.ExpectBranchRet = bRet
		} else if strings.HasPrefix(l, "REPLACE ") {
			body := strings.TrimSpace(strings.TrimPrefix(l, "REPLACE "))
			arrowIdx := strings.Index(body, "->")
			if arrowIdx < 0 {
				return nil, fmt.Errorf("DELTA_REPLACE_SYNTAX: missing '->' in %q", l)
			}
			dir.OldExpr = trimBackticksOrQuotes(strings.TrimSpace(body[:arrowIdx]))
			dir.NewExpr = trimBackticksOrQuotes(strings.TrimSpace(body[arrowIdx+2:]))
		} else if strings.HasPrefix(l, "SET ") {
			body := strings.TrimSpace(strings.TrimPrefix(l, "SET "))
			if expIdx := strings.Index(body, " EXPECT "); expIdx > 0 {
				expRHS := strings.TrimSpace(trimBackticksOrQuotes(body[expIdx+len(" EXPECT "):]))
				body = strings.TrimSpace(body[:expIdx])
				if eqIdx0 := strings.Index(body, "="); eqIdx0 > 0 && expRHS != "" {
					dir.ExpectLHS = strings.TrimSpace(trimBackticksOrQuotes(body[:eqIdx0]))
					dir.ExpectRHS = expRHS
				}
			}
			eqIdx := strings.Index(body, "=")
			if eqIdx < 0 {
				return nil, fmt.Errorf("DELTA_SET_SYNTAX: missing '=' in %q", l)
			}
			lhs := strings.TrimSpace(trimBackticksOrQuotes(body[:eqIdx]))
			rhs := strings.TrimSpace(trimBackticksOrQuotes(body[eqIdx+1:]))
			if lhs == "" || rhs == "" {
				return nil, fmt.Errorf("DELTA_SET_EMPTY_SIDE: lhs=%q, rhs=%q", lhs, rhs)
			}
			dir.OldExpr = "SET_LHS:" + lhs
			dir.NewExpr = lhs + " = " + rhs
		} else if strings.HasPrefix(l, "SET_RETURN_FOR_BRANCH ") {
			body := strings.TrimSpace(strings.TrimPrefix(l, "SET_RETURN_FOR_BRANCH "))
			if expIdx := strings.Index(body, " EXPECT "); expIdx > 0 {
				expRet := strings.TrimSpace(trimBackticksOrQuotes(body[expIdx+len(" EXPECT "):]))
				body = strings.TrimSpace(body[:expIdx])
				if eqIdx0 := strings.Index(body, "="); eqIdx0 > 0 && expRet != "" {
					dir.ExpectBranchCond = strings.TrimSpace(trimBackticksOrQuotes(body[:eqIdx0]))
					dir.ExpectBranchRet = expRet
				}
			}
			eqIdx := strings.Index(body, "=")
			if eqIdx < 0 {
				return nil, fmt.Errorf("DELTA_SET_RETURN_BRANCH_SYNTAX: missing '=' in %q", l)
			}
			branchLit := strings.TrimSpace(trimBackticksOrQuotes(body[:eqIdx]))
			retVal := strings.TrimSpace(trimBackticksOrQuotes(body[eqIdx+1:]))
			if branchLit == "" || retVal == "" {
				return nil, fmt.Errorf("DELTA_SET_RETURN_BRANCH_EMPTY: branch=%q, ret=%q", branchLit, retVal)
			}
			dir.OldExpr = "AST_BRANCH_RET:" + branchLit
			dir.NewExpr = retVal
		} else if strings.HasPrefix(l, "GUARD ") {
			gVal := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(l, "GUARD ")))
			if gVal == "0" || gVal == "off" || gVal == "none" || gVal == "false" || gVal == "skip" {
				return nil, fmt.Errorf("DELTA_POLICY_OVERRIDE_FORBIDDEN: model cannot disable host AST/type safety guard (%q)", l)
			}
		}
	}

	if dir.OldExpr == "" || dir.NewExpr == "" {
		return nil, fmt.Errorf("DELTA_EMPTY_OPERATION: missing REPLACE or SET directive")
	}
	return dir, nil
}

// ApplySemanticDeltaAST thực thi phép biến đổi AST trong bộ nhớ (không chạm đĩa thật)
// và kiểm tra bắt buộc tiền điều kiện `EXPECT` cũng như cú pháp `parser.ParseFile`.
func ApplySemanticDeltaAST(src string, dir *SemanticDeltaDirective) (patched string, resolvedLines string, err error) {
	if dir == nil {
		return "", "", fmt.Errorf("nil SemanticDeltaDirective")
	}
	fset := token.NewFileSet()
	fileAST, errParse := parser.ParseFile(fset, dir.TargetFile, src, parser.ParseComments)
	if errParse != nil {
		return "", "", fmt.Errorf("DELTA_SOURCE_AST_INVALID: %w", errParse)
	}

	var funcStartLine, funcEndLine int
	var targetFuncDecl *ast.FuncDecl
	for _, decl := range fileAST.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name != nil && matchesSymbolOrReceiverMethod(fn, dir.SymbolName) {
			funcStartLine = fset.Position(fn.Pos()).Line
			funcEndLine = fset.Position(fn.End()).Line
			targetFuncDecl = fn
			break
		}
	}
	if funcStartLine == 0 || funcEndLine < funcStartLine {
		return "", "", fmt.Errorf("DELTA_SYMBOL_NOT_FOUND: function %q not found in %s", dir.SymbolName, dir.TargetFile)
	}

	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	if funcEndLine > len(lines) {
		funcEndLine = len(lines)
	}
	funcSlice := append([]string(nil), lines[funcStartLine-1:funcEndLine]...)
	funcBody := strings.Join(funcSlice, "\n")

	if dir.ExpectLHS != "" && dir.ExpectRHS != "" {
		foundExpectLHS := false
		var actualRHS string
		for _, line := range funcSlice {
			trimmedLine := strings.TrimSpace(line)
			if strings.HasPrefix(trimmedLine, dir.ExpectLHS+" =") || strings.HasPrefix(trimmedLine, dir.ExpectLHS+":=") || strings.HasPrefix(trimmedLine, dir.ExpectLHS+" :=") {
				foundExpectLHS = true
				if idx := strings.Index(trimmedLine, ":="); idx >= 0 {
					actualRHS = strings.TrimSpace(trimmedLine[idx+2:])
				} else if idx := strings.Index(trimmedLine, "="); idx >= 0 {
					actualRHS = strings.TrimSpace(trimmedLine[idx+1:])
				}
				break
			}
		}
		if !foundExpectLHS {
			return "", "", fmt.Errorf("SEMANTIC_CONFLICT_ABORT: precondition variable %q not found in %s::%s",
				dir.ExpectLHS, dir.TargetFile, dir.SymbolName)
		}
		if actualRHS != dir.ExpectRHS {
			return "", "", fmt.Errorf("SEMANTIC_CONFLICT_ABORT: concurrent edit detected in %s::%s — expected %s = %s, but found %s = %s",
				dir.TargetFile, dir.SymbolName, dir.ExpectLHS, dir.ExpectRHS, dir.ExpectLHS, actualRHS)
		}
	}

	var updatedFuncBody string
	if strings.HasPrefix(dir.OldExpr, "AST_BRANCH_RET:") {
		branchLit := strings.TrimPrefix(dir.OldExpr, "AST_BRANCH_RET:")
		retLineNum := 0
		if targetFuncDecl != nil && targetFuncDecl.Body != nil {
			ast.Inspect(targetFuncDecl.Body, func(n ast.Node) bool {
				ifSt, okIf := n.(*ast.IfStmt)
				if !okIf {
					return true
				}
				condMatched := false
				ast.Inspect(ifSt.Cond, func(cn ast.Node) bool {
					if bl, okB := cn.(*ast.BasicLit); okB && strings.Trim(bl.Value, `"`) == strings.Trim(branchLit, `"`) {
						condMatched = true
					}
					return true
				})
				if condMatched && ifSt.Body != nil {
					for _, st := range ifSt.Body.List {
						if retSt, okR := st.(*ast.ReturnStmt); okR {
							retLineNum = fset.Position(retSt.Pos()).Line
						}
					}
				}
				return true
			})
		}
		if retLineNum == 0 || retLineNum < funcStartLine || retLineNum > funcEndLine {
			return "", "", fmt.Errorf("DELTA_AST_BRANCH_NOT_FOUND: no if-branch matching %q with return statement in %s", branchLit, dir.SymbolName)
		}
		relIdx := retLineNum - funcStartLine
		origLine := funcSlice[relIdx]
		trimmedOrig := strings.TrimSpace(origLine)
		if dir.ExpectBranchCond != "" && dir.ExpectBranchRet != "" {
			actualRet := strings.TrimSpace(strings.TrimPrefix(trimmedOrig, "return"))
			if actualRet != dir.ExpectBranchRet {
				return "", "", fmt.Errorf("SEMANTIC_CONFLICT_ABORT: branch %q in %s::%s expected return %q, but found %q",
					branchLit, dir.TargetFile, dir.SymbolName, dir.ExpectBranchRet, actualRet)
			}
		}
		indent := origLine[:strings.Index(origLine, trimmedOrig)]
		funcSlice[relIdx] = indent + "return " + dir.NewExpr
		updatedFuncBody = strings.Join(funcSlice, "\n")
	} else if strings.HasPrefix(dir.OldExpr, "SET_LHS:") {
		lhs := strings.TrimPrefix(dir.OldExpr, "SET_LHS:")
		replacedCount := 0
		for i, line := range funcSlice {
			trimmedLine := strings.TrimSpace(line)
			if strings.HasPrefix(trimmedLine, lhs+" =") || strings.HasPrefix(trimmedLine, lhs+":=") || strings.HasPrefix(trimmedLine, lhs+" :=") {
				indent := line[:strings.Index(line, trimmedLine)]
				op := " = "
				if strings.Contains(trimmedLine, ":=") {
					op = " := "
				}
				rhs := strings.TrimSpace(strings.TrimPrefix(dir.NewExpr, lhs+" ="))
				funcSlice[i] = indent + lhs + op + rhs
				replacedCount++
			}
		}
		if replacedCount != 1 {
			return "", "", fmt.Errorf("DELTA_AMBIGUOUS_OR_MISSING_SET_TARGET: expected 1 assignment to %q inside %s, found %d",
				lhs, dir.SymbolName, replacedCount)
		}
		updatedFuncBody = strings.Join(funcSlice, "\n")
	} else {
		count := strings.Count(funcBody, dir.OldExpr)
		if count == 0 {
			return "", "", fmt.Errorf("DELTA_TARGET_EXPR_NOT_FOUND: %q not found inside function %s (L%d..L%d)",
				dir.OldExpr, dir.SymbolName, funcStartLine, funcEndLine)
		}
		if count > 1 {
			return "", "", fmt.Errorf("DELTA_AMBIGUOUS_EXPR: %q appears %d times inside function %s",
				dir.OldExpr, count, dir.SymbolName)
		}
		updatedFuncBody = strings.Replace(funcBody, dir.OldExpr, dir.NewExpr, 1)
	}

	var outLines []string
	outLines = append(outLines, lines[:funcStartLine-1]...)
	outLines = append(outLines, strings.Split(updatedFuncBody, "\n")...)
	outLines = append(outLines, lines[funcEndLine:]...)
	candidate := strings.Join(outLines, "\n")

	fsetCheck := token.NewFileSet()
	if _, errCheck := parser.ParseFile(fsetCheck, dir.TargetFile, candidate, parser.AllErrors); errCheck != nil {
		return "", "", fmt.Errorf("DELTA_AST_GUARD_REJECTED: resulting code failed Go AST syntax check: %w", errCheck)
	}
	return candidate, fmt.Sprintf("L%d..L%d", funcStartLine, funcEndLine), nil
}

func matchesSymbolOrReceiverMethod(fn *ast.FuncDecl, targetSymbol string) bool {
	if fn == nil || fn.Name == nil {
		return false
	}
	if !strings.Contains(targetSymbol, ".") {
		return fn.Name.Name == targetSymbol
	}
	parts := strings.SplitN(targetSymbol, ".", 2)
	wantRecv, wantMeth := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
	if fn.Name.Name != wantMeth || fn.Recv == nil || len(fn.Recv.List) == 0 {
		return false
	}
	return extractReceiverTypeName(fn.Recv.List[0].Type) == wantRecv
}

func extractReceiverTypeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		if id, ok := t.X.(*ast.Ident); ok {
			return id.Name
		}
	}
	return ""
}

// ParseExecutableToolGraph phân tích đồ thị `!graph` (Fail-Closed: bắt buộc có `>>>`).
func ParseExecutableToolGraph(raw string) (*ExecutableToolGraph, error) {
	if len(raw) > MaxERTBPayloadBytes {
		return nil, fmt.Errorf("GRAPH_PAYLOAD_TOO_LARGE: %d bytes > %d limit", len(raw), MaxERTBPayloadBytes)
	}
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(strings.ToLower(trimmed), "!graph") {
		return nil, fmt.Errorf("GRAPH_SYNTAX_INVALID: missing '!graph' header")
	}
	if endIdx := strings.LastIndex(trimmed, "\n>>>"); endIdx >= 0 {
		trimmed = strings.TrimSpace(trimmed[:endIdx+4])
	}
	lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[len(lines)-1]) != ">>>" {
		return nil, fmt.Errorf("GRAPH_UNTERMINATED: missing closing '>>>'")
	}

	dag := &ExecutableToolGraph{}
	headerRest := strings.TrimSpace(lines[0][len("!graph"):])
	if strings.HasPrefix(headerRest, "tx=") {
		dag.TxID = strings.TrimSpace(strings.TrimPrefix(headerRest, "tx="))
	}
	seenIDs := make(map[string]bool)

	extractExpectedLen := func(stepHeader string) int {
		idx := strings.Index(stepHeader, "len=")
		if idx < 0 {
			return -1
		}
		rest := stepHeader[idx+4:]
		end := 0
		for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
			end++
		}
		if end == 0 {
			return -1
		}
		if n, err := strconv.Atoi(rest[:end]); err == nil && n >= 0 {
			return n
		}
		return -1
	}

	var entries []string
	inPatchHeredoc := false
	heredocTag := ""
	heredocIndent := ""
	heredocExpectedLen := -1
	heredocAccumBytes := 0
	heredocLineCount := 0

	for _, rawLine := range lines[1 : len(lines)-1] {
		l := strings.TrimSpace(rawLine)
		if inPatchHeredoc {
			dedented := strings.TrimPrefix(rawLine, heredocIndent)
			closeMarker := ">>>" + heredocTag
			if l == closeMarker && (heredocExpectedLen < 0 || heredocAccumBytes >= heredocExpectedLen) {
				entries[len(entries)-1] += "\n" + closeMarker
				inPatchHeredoc = false
				heredocTag = ""
				heredocIndent = ""
				heredocExpectedLen = -1
				heredocAccumBytes = 0
				heredocLineCount = 0
				continue
			}
			entries[len(entries)-1] += "\n" + dedented
			if heredocLineCount > 0 {
				heredocAccumBytes += 1 + len(dedented)
			} else {
				heredocAccumBytes += len(dedented)
			}
			heredocLineCount++
			continue
		}
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if strings.HasPrefix(l, "step ") || strings.HasPrefix(l, "COMMIT_IF ") || strings.HasPrefix(l, "ROLLBACK_ON ") {
			entries = append(entries, l)
			if strings.Contains(l, "<<<") && !strings.Contains(l, ">>>") {
				inPatchHeredoc = true
				heredocExpectedLen = extractExpectedLen(l)
			}
			continue
		}
		if len(entries) > 0 && strings.HasPrefix(entries[len(entries)-1], "step ") {
			if strings.HasPrefix(l, "<<<") {
				inPatchHeredoc = true
				heredocTag = strings.TrimSpace(strings.TrimPrefix(l, "<<<"))
				trimmedLeft := strings.TrimLeft(rawLine, " \t")
				heredocIndent = rawLine[:len(rawLine)-len(trimmedLeft)]
				heredocExpectedLen = extractExpectedLen(entries[len(entries)-1])
				heredocAccumBytes = 0
				heredocLineCount = 0
				entries[len(entries)-1] += "\n<<<" + heredocTag
			} else if l == ">>>" {
				continue
			} else {
				entries[len(entries)-1] += " | " + l
			}
			continue
		}
		entries = append(entries, l)
	}
	if inPatchHeredoc {
		return nil, fmt.Errorf("GRAPH_UNTERMINATED_INNER_PATCH: missing closing '>>>%s' for nested !patch block", heredocTag)
	}

	for _, l := range entries {
		if strings.HasPrefix(l, "COMMIT_IF ") {
			cond := strings.TrimSpace(strings.TrimPrefix(l, "COMMIT_IF "))
			dag.CommitIfVerifyID = strings.TrimSuffix(cond, ".pass")
			continue
		}
		if strings.HasPrefix(l, "ROLLBACK_ON ") {
			if strings.TrimSpace(strings.TrimPrefix(l, "ROLLBACK_ON ")) == "failure" {
				dag.RollbackOnFail = true
			}
			continue
		}
		if !strings.HasPrefix(l, "step ") {
			return nil, fmt.Errorf("GRAPH_STEP_INVALID: expected 'step <id>:', got %q", l)
		}
		colonIdx := strings.Index(l, ":")
		if colonIdx < 0 {
			return nil, fmt.Errorf("GRAPH_STEP_MISSING_COLON: %q", l)
		}
		head := strings.TrimSpace(strings.TrimPrefix(l[:colonIdx], "step "))
		cmdPart := strings.TrimSpace(l[colonIdx+1:])

		var stepID string
		var deps []string
		if brkIdx := strings.Index(head, "["); brkIdx >= 0 && strings.HasSuffix(head, "]") {
			stepID = strings.TrimSpace(head[:brkIdx])
			depSpec := strings.TrimSpace(head[brkIdx+1 : len(head)-1])
			depSpec = strings.TrimPrefix(depSpec, "after=")
			depSpec = strings.TrimPrefix(depSpec, "depends_on=")
			depSpec = strings.Trim(depSpec, "[]")
			for _, d := range strings.Split(depSpec, ",") {
				if dt := strings.TrimSpace(d); dt != "" {
					deps = append(deps, dt)
				}
			}
		} else {
			stepID = head
		}
		if stepID == "" || seenIDs[stepID] {
			return nil, fmt.Errorf("GRAPH_DUPLICATE_OR_EMPTY_STEP_ID: %q", stepID)
		}
		for _, dep := range deps {
			if !seenIDs[dep] {
				return nil, fmt.Errorf("GRAPH_INVALID_DEPENDENCY_ORDER: step %q depends on unknown step %q", stepID, dep)
			}
		}
		seenIDs[stepID] = true

		if strings.HasPrefix(cmdPart, "!verify ") {
			dag.Nodes = append(dag.Nodes, ToolGraphNode{
				StepID:     stepID,
				DependsOn:  deps,
				Kind:       "VERIFY",
				VerifySpec: strings.TrimSpace(strings.TrimPrefix(cmdPart, "!verify ")),
			})
		} else if strings.HasPrefix(cmdPart, "!search ") {
			q := strings.Trim(strings.TrimSpace(strings.TrimPrefix(cmdPart, "!search ")), "\"`")
			dag.Nodes = append(dag.Nodes, ToolGraphNode{
				StepID:    stepID,
				DependsOn: deps,
				Kind:      "WEB_SEARCH",
				ToolName:  "web_search",
				ToolArgs:  map[string]string{"query": q},
			})
		} else if strings.HasPrefix(cmdPart, "!bash ") {
			cmd := strings.Trim(strings.TrimSpace(strings.TrimPrefix(cmdPart, "!bash ")), "\"`")
			dag.Nodes = append(dag.Nodes, ToolGraphNode{
				StepID:    stepID,
				DependsOn: deps,
				Kind:      "TERMINAL",
				ToolName:  "terminal_exec",
				ToolArgs:  map[string]string{"command": cmd},
			})
		} else if strings.HasPrefix(cmdPart, "!mcp ") {
			rest := strings.TrimSpace(strings.TrimPrefix(cmdPart, "!mcp "))
			sp := strings.IndexByte(rest, ' ')
			toolName := rest
			kvPart := ""
			if sp >= 0 {
				toolName = strings.TrimSpace(rest[:sp])
				kvPart = strings.TrimSpace(rest[sp+1:])
			}
			dag.Nodes = append(dag.Nodes, ToolGraphNode{
				StepID:    stepID,
				DependsOn: deps,
				Kind:      "MCP_CALL",
				ToolName:  toolName,
				ToolArgs:  parseCoreKV(kvPart),
			})
		} else if strings.HasPrefix(cmdPart, "!yield") {
			reason := strings.Trim(strings.TrimSpace(strings.TrimPrefix(cmdPart, "!yield")), "\"`")
			dag.Nodes = append(dag.Nodes, ToolGraphNode{
				StepID:             stepID,
				DependsOn:          deps,
				Kind:               "YIELD_FOR_MODEL",
				ToolName:           "yield_to_planner",
				ToolArgs:           map[string]string{"reason": reason},
				RequiresModelYield: true,
			})
		} else if strings.HasPrefix(cmdPart, "!patch ") {
			patchBlock := cmdPart
			if !strings.Contains(patchBlock, "\n") && strings.Contains(patchBlock, "|") {
				var pLines []string
				for _, seg := range strings.Split(patchBlock, "|") {
					pLines = append(pLines, strings.TrimSpace(seg))
				}
				patchBlock = strings.Join(pLines, "\n")
			}
			pDir, errP := ParseV4PatchBlock(patchBlock)
			if errP != nil {
				return nil, fmt.Errorf("step %s patch parse error: %w", stepID, errP)
			}
			dag.Nodes = append(dag.Nodes, ToolGraphNode{
				StepID:    stepID,
				DependsOn: deps,
				Kind:      "PATCH",
				Patch:     pDir,
			})
		} else if strings.HasPrefix(cmdPart, "!delta ") {
			segs := strings.Split(cmdPart, "|")
			var builder strings.Builder
			for _, s := range segs {
				builder.WriteString(strings.TrimSpace(s) + "\n")
			}
			builder.WriteString(">>>")
			deltaDir, errD := ParseSemanticDeltaWire(builder.String())
			if errD != nil {
				return nil, fmt.Errorf("step %s delta parse error: %w", stepID, errD)
			}
			needsYield := strings.Contains(deltaDir.NewExpr, "$") || strings.Contains(deltaDir.ExpectRHS, "$")
			dag.Nodes = append(dag.Nodes, ToolGraphNode{
				StepID:             stepID,
				DependsOn:          deps,
				Kind:               "DELTA",
				RequiresModelYield: needsYield,
				Delta:              deltaDir,
			})
		} else {
			return nil, fmt.Errorf("GRAPH_UNSUPPORTED_STEP_KIND: %q", cmdPart)
		}
	}
	if len(dag.Nodes) == 0 {
		return nil, fmt.Errorf("GRAPH_EMPTY: 0 executable steps")
	}
	return dag, nil
}

var reV4PatchHeader = regexp.MustCompile(`(?s)!(?i:patch|edit|tool)\s+(?:(?i:edit_file)\s+)?(?:path=)?["']?([^\s"']+)["']?\s+(?:lines=)?@?<?[lL]?(\d+)>?(?:\s*(?:\.\.|-|:|,)\s*<?[lL]?(\d+)>?)?(?:#([a-fA-F0-9]+))?(?:\s+len=(\d+))?[^\r\n]*\r?\n<<<([A-Za-z0-9_-]*)\r?\n(.*)`)

// ParseV4PatchBlock phân tích khối `!patch <path> @L<start>..L<end>#<hash>` của ERTB-Ultra v4.
func ParseV4PatchBlock(raw string) (*V4PatchDirective, error) {
	if !utf8.ValidString(raw) {
		return nil, fmt.Errorf("INVALID_UTF8: patch wire must preserve valid UTF-8 bytes")
	}
	if len(raw) > MaxERTBPayloadBytes {
		return nil, fmt.Errorf("PATCH_PAYLOAD_TOO_LARGE: %d bytes > %d limit", len(raw), MaxERTBPayloadBytes)
	}
	text := strings.TrimSpace(raw)
	loc := reV4PatchHeader.FindStringSubmatchIndex(text)
	if len(loc) < 16 {
		return nil, fmt.Errorf("PATCH_SYNTAX_INVALID: missing valid !patch header")
	}
	if loc[0] > 0 {
		prefix := strings.ToLower(text[:loc[0]])
		if strings.Contains(prefix, "ví dụ") || strings.Contains(prefix, "example") || strings.Contains(prefix, "cú pháp") {
			return nil, fmt.Errorf("PATCH_INTENT_ISOLATION_BLOCKED: refusing to parse !patch in example prose")
		}
	}
	pathStr := filepath.ToSlash(strings.TrimSpace(text[loc[2]:loc[3]]))
	if HasDotDotPathComponent(pathStr) {
		return nil, fmt.Errorf("PATCH_PATH_TRAVERSAL_BLOCKED: %q contains '..'", pathStr)
	}
	sLine, errS := strconv.Atoi(text[loc[4]:loc[5]])
	eLine := sLine
	var errE error
	if loc[6] >= 0 && loc[7] >= 0 {
		eLine, errE = strconv.Atoi(text[loc[6]:loc[7]])
	}
	if errS != nil || errE != nil || sLine < 1 || eLine < sLine {
		return nil, fmt.Errorf("PATCH_INVALID_LINE_RANGE: %d..%d", sLine, eLine)
	}
	var anchorHash string
	if loc[8] >= 0 && loc[9] >= 0 {
		anchorHash = strings.TrimSpace(text[loc[8]:loc[9]])
	}
	hasByteLen := false
	byteLen := 0
	if loc[10] >= 0 && loc[11] >= 0 {
		if bl, errBL := strconv.Atoi(text[loc[10]:loc[11]]); errBL == nil && bl >= 0 {
			byteLen = bl
			hasByteLen = true
		}
	}
	tag := ""
	if loc[12] >= 0 && loc[13] >= 0 {
		tag = text[loc[12]:loc[13]]
	}
	rest := text[loc[14]:loc[15]]
	endDelim := "\n>>>" + tag
	encoding := ""
	for _, field := range strings.Fields(strings.SplitN(text, "\n", 2)[0]) {
		if strings.HasPrefix(field, "encoding=") {
			if encoding != "" || field != "encoding=json" {
				return nil, fmt.Errorf("PATCH_ENCODING_INVALID: only one encoding=json declaration is supported")
			}
			encoding = "json"
		}
	}
	buildPatch := func(body string) (*V4PatchDirective, error) {
		if encoding == "json" {
			var decoded string
			if !strings.HasPrefix(strings.TrimSpace(body), "\"") {
				return nil, fmt.Errorf("PATCH_JSON_BODY_INVALID: body must be one JSON string")
			}
			if err := json.Unmarshal([]byte(body), &decoded); err != nil {
				return nil, fmt.Errorf("PATCH_JSON_BODY_INVALID: body must be one JSON string: %w", err)
			}
			body = decoded
		}
		return &V4PatchDirective{TargetFile: pathStr, StartLine: sLine, EndLine: eLine, AnchorHash: anchorHash, NewString: body, Encoding: encoding}, nil
	}

	if hasByteLen {
		var matchedDelim string
		if len(rest) >= byteLen+len(endDelim) && strings.HasPrefix(rest[byteLen:], endDelim) {
			matchedDelim = endDelim
		} else if crlfDelim := "\r\n>>>" + tag; len(rest) >= byteLen+len(crlfDelim) && strings.HasPrefix(rest[byteLen:], crlfDelim) {
			matchedDelim = crlfDelim
		} else {
			return nil, fmt.Errorf("PATCH_STRICT_LENGTH_MISMATCH: expected %d bytes before %q", byteLen, endDelim)
		}
		body := rest[:byteLen]
		if !utf8.ValidString(body) {
			return nil, fmt.Errorf("PATCH_UTF8_SPLIT_ABORT: len=%d split multi-byte rune", byteLen)
		}
		if strings.TrimSpace(rest[byteLen+len(matchedDelim):]) != "" {
			return nil, fmt.Errorf("PATCH_INNER_DELIMITER_COLLISION")
		}
		return buildPatch(body)
	}

	firstIdx, lastIdx := -1, -1
	for offset := 0; offset < len(rest); {
		found := strings.Index(rest[offset:], endDelim)
		if found < 0 {
			break
		}
		idx := offset + found
		after := rest[idx+len(endDelim):]
		lineEnd := strings.IndexByte(after, '\n')
		if lineEnd < 0 {
			lineEnd = len(after)
		}
		if strings.Trim(after[:lineEnd], " \t\r") == "" {
			if firstIdx < 0 {
				firstIdx = idx
			}
			lastIdx = idx
		}
		offset = idx + len(endDelim)
	}
	if firstIdx >= 0 {
		if firstIdx != lastIdx {
			return nil, fmt.Errorf("PATCH_DELIMITER_COLLISION: multiple %q without len=<bytes>", endDelim)
		}
		if strings.TrimSpace(rest[firstIdx+len(endDelim):]) != "" {
			return nil, fmt.Errorf("PATCH_TRAILING_DATA: unexpected bytes after closing delimiter")
		}
		return buildPatch(strings.TrimSuffix(rest[:firstIdx], "\r"))
	}
	if rest == ">>>"+tag {
		return buildPatch("")
	}
	return nil, fmt.Errorf("PATCH_UNTERMINATED: missing closing delimiter %q", endDelim)
}

// ApplyV4PatchInMemory áp dụng `V4PatchDirective` trong bộ nhớ (kèm `#hash` guard và Drift Relocation).
func ApplyV4PatchInMemory(fileContent string, p *V4PatchDirective) (string, string, error) {
	if p == nil {
		return "", "", fmt.Errorf("nil V4PatchDirective")
	}
	exact := len(p.AnchorHash) == sha256.Size*2
	content := fileContent
	if !exact {
		content = strings.ReplaceAll(content, "\r\n", "\n")
	}
	lines := strings.Split(content, "\n")
	startLine := p.StartLine
	endLine := p.EndLine
	spanLen := endLine - startLine + 1
	if spanLen < 1 {
		spanLen = 1
	}

	if p.AnchorHash != "" {
		matchesWindow := func(sLine int) bool {
			eLine := sLine + spanLen - 1
			if sLine < 1 || eLine > len(lines) {
				return false
			}
			if exact {
				return ComputeExactAnchorHash(fileContent, sLine, eLine) == p.AnchorHash
			}
			return ComputeAnchorHash(fileContent, sLine, eLine) == p.AnchorHash
		}
		if !matchesWindow(startLine) {
			var candidates []int
			for s := 1; s+spanLen-1 <= len(lines); s++ {
				if matchesWindow(s) {
					candidates = append(candidates, s)
				}
			}
			if len(candidates) == 0 {
				return "", "", fmt.Errorf("STALE_ANCHOR_ABORT: @L%d..%d#%s modified concurrently", startLine, endLine, p.AnchorHash)
			}
			if len(candidates) > 1 {
				return "", "", fmt.Errorf("AMBIGUOUS_ANCHOR_ABORT: %d identical blocks match #%s at %v", len(candidates), p.AnchorHash, candidates)
			}
			startLine = candidates[0]
			endLine = startLine + spanLen - 1
		}
	}

	if startLine < 1 || endLine > len(lines) || startLine > endLine {
		return "", "", fmt.Errorf("PATCH_OUT_OF_BOUNDS: L%d..L%d (total=%d)", startLine, endLine, len(lines))
	}
	var out []string
	out = append(out, lines[:startLine-1]...)
	if p.NewString != "" {
		replacement := p.NewString
		if !exact {
			replacement = strings.ReplaceAll(replacement, "\r\n", "\n")
		}
		out = append(out, strings.Split(replacement, "\n")...)
	}
	out = append(out, lines[endLine:]...)
	return strings.Join(out, "\n"), fmt.Sprintf("L%d..L%d", startLine, endLine), nil
}

func parseCoreKV(s string) map[string]string {
	out := make(map[string]string)
	n := len(s)
	i := 0
	for i < n {
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		eq := strings.IndexByte(s[i:], '=')
		if eq < 0 {
			break
		}
		key := strings.TrimSpace(s[i : i+eq])
		i += eq + 1
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		var val string
		if s[i] == '`' || s[i] == '"' || s[i] == '\'' {
			quote := s[i]
			i++
			var sb strings.Builder
			for i < n {
				if s[i] == '\\' && i+1 < n && (s[i+1] == quote || s[i+1] == '\\') {
					sb.WriteByte(s[i+1])
					i += 2
					continue
				}
				if s[i] == quote {
					i++
					break
				}
				sb.WriteByte(s[i])
				i++
			}
			val = sb.String()
		} else {
			sp := strings.IndexAny(s[i:], " \t")
			if sp >= 0 {
				val = s[i : i+sp]
				i += sp + 1
			} else {
				val = s[i:]
				i = n
			}
		}
		if key != "" {
			out[key] = val
		}
	}
	return out
}

// UnifiedDecodedEnvelope là kết quả giải mã thống nhất của ERTB-Ultra Unified Core,
// được dùng chung bởi cả Bản 1 (`hanesstool/ertb_legacy.go`) và Bản 2 (`hanesstool2.0/ertb_research.go`).
type UnifiedDecodedEnvelope struct {
	ProtocolFamily     ProtocolMode
	UsedCapabilities   []UnifiedCapability
	IsNativeFallback   bool
	Graph              *ExecutableToolGraph
	SingleDelta        *SemanticDeltaDirective
	SinglePatch        *V4PatchDirective
	DirectCalls        []ERTBCallDirective
	NativeJSONFallback string
}

// ERTBProtocolError biểu diễn lỗi cú pháp hoặc từ khóa chỉ thị ERTB không hợp lệ.
// Khi phát hiện chỉ thị sai ở vị trí điều khiển (ví dụ: `!콜`, `!gọi`, `!cаll`, `！call`, `!콜delete_file`, hoặc thiếu tên công cụ / sai cú pháp đối số),
// hệ thống TUYỆT ĐỐI KHÔNG tự đoán để thực thi và KHÔNG phát lộ ra giao diện chat, mà sinh lỗi giao thức có cấu trúc
// để Runtime yêu cầu Model phát lại đúng cú pháp ASCII chuẩn.
type ERTBProtocolError struct {
	CallIndex        *int   `json:"callIndex,omitempty"`
	CallID           string `json:"callId,omitempty"`
	ArgumentPath     string `json:"argumentPath,omitempty"`
	ExpectedType     string `json:"expectedType,omitempty"`
	ActualType       string `json:"actualType,omitempty"`
	Code             string `json:"code"`
	InvalidPrefix    string `json:"invalidPrefix"`
	Detail           string `json:"detail,omitempty"`
	FormattedMessage string `json:"formattedMessage"`
}

// FormatERTBProtocolError tạo thông điệp lỗi giao thức có cấu trúc chuẩn gửi lại cho Model trong lượt recovery.
// Tách bạch rõ `current_directive_executed=false` và `turn_batch_executed=false` (toàn bộ batch của lượt hiện tại bị chặn
// trước khi thực thi), tránh gây hiểu nhầm với các công cụ đã thực thi ở các lượt (turns) trước đó.
func FormatERTBProtocolError(code, invalidPrefix, detail string) ERTBProtocolError {
	if code == "" {
		code = "INVALID_DIRECTIVE"
	}
	msg := fmt.Sprintf(
		"[ERTB_PROTOCOL_ERROR]\ncode=%s\ninvalid_prefix=%q\nallowed_directives=!call,!patch,!delta,!graph\ncurrent_directive_executed=false\nturn_batch_executed=false\ninstruction=Re-emit the intended tool directive(s) for this turn using exact lowercase ASCII syntax at column 0 (e.g., !call <tool_name> key=\"value\"). Do not re-run side-effecting operations that already succeeded in earlier turns.",
		code, invalidPrefix,
	)
	if invalidPrefix == "!patch" {
		msg += "\npatch_recovery=Re-emit the complete !patch with the same intended target, anchor hash and exact payload. Match the opening <<<TAG with the closing >>>TAG. A plain >>> line inside a tagged body is data: preserve it. If len= is present it counts UTF-8 bytes of the body only, excluding the newline before the closing marker. Do not replace a rejected patch with write_file or remove payload lines to make framing pass."
	}
	if detail != "" {
		msg += "\ndetail=" + detail
	}
	return ERTBProtocolError{
		Code:             code,
		InvalidPrefix:    invalidPrefix,
		Detail:           detail,
		FormattedMessage: msg,
	}
}

// OutputMode biểu diễn chế độ đóng khung đầu ra của Model ở cấp thông điệp (Message-Level Framing):
//   - OutputModeAuto: Tự động phân tách theo khung thông điệp (từ chối nếu trộn văn xuôi với chỉ thị thực thi).
//   - OutputAssistantText: Chế độ văn bản hiển thị thuần túy (mọi !call hay !xxx chỉ là text, không bao giờ thực thi).
//   - OutputToolDirective: Chế độ chỉ thị công cụ thuần túy (toàn bộ thông điệp phải tuân theo grammar ERTB).
type OutputMode int

const (
	OutputModeAuto      OutputMode = iota
	OutputAssistantText            // Toàn bộ thông điệp là văn bản hiển thị; không thực thi bất kỳ lệnh nào
	OutputToolDirective            // Toàn bộ thông điệp phải tuân theo grammar ERTB (!call, !patch, !delta, !graph)
)

func (m OutputMode) String() string {
	switch m {
	case OutputAssistantText:
		return "OutputAssistantText"
	case OutputToolDirective:
		return "OutputToolDirective"
	default:
		return "OutputModeAuto"
	}
}

// ERTBLineClassification biểu diễn kết quả phân loại nghiêm ngặt một dòng văn bản từ luồng Model.
type ERTBLineClassification int

const (
	ERTBLinePlainText          ERTBLineClassification = iota // Văn bản chat thông thường (bao gồm dòng thụt lề Markdown, blockquote `>`, list `- `, `* `, inline code)
	ERTBLineCodeFence                                        // Dòng đóng/mở khối code Markdown ```
	ERTBLineToolCall                                         // Chỉ thị `!call <ExactToolID> <args>` hợp lệ tại cột 0
	ERTBLineMultilineDirective                               // Chỉ thị mở đầu khối nhiều dòng `!patch`, `!delta`, `!graph` tại cột 0 (sẽ được kiểm tra grammar đầy đủ tại DecodeERTBUltraUnified)
	ERTBLineInvalidDirective                                 // Chỉ thị điều khiển tại cột 0 nhưng sai từ khóa (VD: `!콜`, `!xxx`, `!Call`, `!gọi`) hoặc sai cú pháp
)

func isValidToolIdentifier(id string) bool {
	if id == "" {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.' || c == '/' || c == ':' {
			continue
		}
		return false
	}
	return true
}

// isNaturalExclamationProseLine phân biệt câu văn xuôi tự nhiên mở đầu bằng dấu `!` (ví dụ `!important là một khai báo thường gặp trong CSS.`)
// với các chỉ thị sai cú pháp ở chế độ OutputModeAuto:
//   - Token đầu tiên sau `!` chỉ gồm chữ cái ASCII thuần túy (không chứa ký tự non-ASCII như `!콜`/`!gọi`, không chứa `_`, `-`, `:`, số).
//   - Dòng có ít nhất 4 từ cách nhau bởi khoảng trắng, kết thúc bằng dấu chấm câu (`.`), và hoàn toàn không chứa toán tử `=` hay `{`.
func isNaturalExclamationProseLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if !strings.HasSuffix(trimmed, ".") || strings.Contains(trimmed, "=") || strings.Contains(trimmed, "{") {
		return false
	}
	fields := strings.Fields(trimmed)
	if len(fields) < 4 {
		return false
	}
	word := strings.TrimPrefix(fields[0], "!")
	if word == "" {
		return false
	}
	for i := 0; i < len(word); i++ {
		ch := word[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')) {
			return false
		}
	}
	return true
}

// ClassifyERTBLine là bộ phân loại dòng mặc định (OutputModeAuto) tại ranh giới văn bản / lệnh.
func ClassifyERTBLine(rawLine string) (ERTBLineClassification, string, *ERTBProtocolError) {
	return ClassifyERTBLineWithMode(rawLine, OutputModeAuto)
}

// ClassifyERTBLineWithMode phân loại dòng theo OutputMode và Grammar chính thức (Single Source of Truth):
//  1. OutputAssistantText: Mọi nội dung ngoài code fence đều là `ERTBLinePlainText`, TUYỆT ĐỐI KHÔNG thực thi.
//  2. OutputToolDirective: Mọi dòng không rỗng BẮT BUỘC phải là chỉ thị ERTB hợp lệ tại cột 0 (`!call`, `!patch`, `!delta`, `!graph`);
//     bất kỳ dòng văn bản hay từ khóa lạ nào đều trả về `ERTBLineInvalidDirective`.
//  3. Quy tắc Cột 0 (Column-0 Rule) & Case-Sensitive ASCII: Chỉ chấp nhận chữ thường ASCII chính xác `!call`, `!patch`, `!delta`, `!graph` tại cột 0.
func ClassifyERTBLineWithMode(rawLine string, mode OutputMode) (ERTBLineClassification, string, *ERTBProtocolError) {
	line := strings.TrimRight(rawLine, "\r\n")
	if line == "" {
		return ERTBLinePlainText, "", nil
	}

	// Cho phép CommonMark code fence ``` thụt tối đa 3 dấu cách (trừ khi đang ép cứng OutputToolDirective)
	trimmedSpaces := strings.TrimLeft(line, " ")
	if mode != OutputToolDirective && len(line)-len(trimmedSpaces) <= 3 && strings.HasPrefix(trimmedSpaces, "```") {
		return ERTBLineCodeFence, strings.TrimSpace(line), nil
	}

	// Ở chế độ OutputAssistantText: mọi dòng đều là văn bản hiển thị thuần túy, không bao giờ thực thi công cụ.
	if mode == OutputAssistantText {
		return ERTBLinePlainText, "", nil
	}

	// Quy tắc Cột 0: Nếu dòng bắt đầu bằng khoảng trắng/tab, blockquote `>`, list `- `, `* `, hoặc inline code `` ` ``
	if line[0] == ' ' || line[0] == '\t' || line[0] == '>' || strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ") || line[0] == '`' {
		if mode == OutputToolDirective {
			pe := FormatERTBProtocolError("UNEXPECTED_TEXT_IN_TOOL_MODE", strings.Fields(line)[0], "tool directive mode requires exact column-0 ERTB directives without indentation or markdown prose")
			return ERTBLineInvalidDirective, "", &pe
		}
		return ERTBLinePlainText, "", nil
	}

	// Kiểm tra dấu chấm than toàn phần U+FF01 ('！') tại cột 0
	if strings.HasPrefix(line, "！") {
		afterBang := strings.TrimSpace(strings.TrimPrefix(line, "！"))
		if afterBang != "" {
			firstToken := strings.Fields(line)[0]
			pe := FormatERTBProtocolError("INVALID_DIRECTIVE", firstToken, "fullwidth exclamation mark U+FF01 is not allowed; use exact lowercase ASCII '!call' at column 0")
			return ERTBLineInvalidDirective, "", &pe
		}
		if mode == OutputToolDirective {
			pe := FormatERTBProtocolError("INVALID_DIRECTIVE", "！", "empty fullwidth exclamation mark in tool directive mode")
			return ERTBLineInvalidDirective, "", &pe
		}
		return ERTBLinePlainText, "", nil
	}

	if line[0] != '!' {
		if mode == OutputToolDirective {
			firstToken := line
			if fields := strings.Fields(line); len(fields) > 0 {
				firstToken = fields[0]
			}
			pe := FormatERTBProtocolError("UNEXPECTED_TEXT_IN_TOOL_MODE", firstToken, "tool directive mode only accepts valid ERTB directives (!call, !patch, !delta, !graph) at column 0")
			return ERTBLineInvalidDirective, "", &pe
		}
		return ERTBLinePlainText, "", nil
	}

	fields := strings.Fields(line)
	if len(fields) == 0 {
		return ERTBLinePlainText, "", nil
	}
	firstToken := fields[0]
	if firstToken == "!" && len(fields) > 1 {
		switch strings.ToLower(fields[1]) {
		case "call", "patch", "delta", "graph":
			pe := FormatERTBProtocolError("INVALID_DIRECTIVE_PREFIX", "! "+fields[1], "whitespace inside a directive keyword is forbidden; do not repair or execute this line")
			return ERTBLineInvalidDirective, "", &pe
		}
	}

	// Chỉ chấp nhận từ khóa chữ thường ASCII chính xác: !call, !patch, !delta, !graph
	switch firstToken {
	case "!call":
		normCall, err := NormalizeERTBCallDirectiveWithLexer(line)
		if err != nil {
			pe := FormatERTBProtocolError("INVALID_CALL_SYNTAX", firstToken, err.Error())
			return ERTBLineInvalidDirective, "", &pe
		}
		return ERTBLineToolCall, normCall, nil

	case "!patch":
		rest := strings.TrimSpace(line[len("!patch"):])
		if rest == "" {
			pe := FormatERTBProtocolError("INVALID_PATCH_SYNTAX", firstToken, "missing target file and @L<start>..L<end>#<hash> anchor after !patch")
			return ERTBLineInvalidDirective, "", &pe
		}
		return ERTBLineMultilineDirective, "!patch " + rest, nil

	case "!delta":
		rest := strings.TrimSpace(line[len("!delta"):])
		if rest == "" {
			pe := FormatERTBProtocolError("INVALID_DELTA_SYNTAX", firstToken, "missing <file>::<Symbol> target after !delta")
			return ERTBLineInvalidDirective, "", &pe
		}
		return ERTBLineMultilineDirective, "!delta " + rest, nil

	case "!graph":
		rest := strings.TrimSpace(line[len("!graph"):])
		if rest == "" {
			return ERTBLineMultilineDirective, "!graph", nil
		}
		return ERTBLineMultilineDirective, "!graph " + rest, nil
	}

	// Từ chối rõ ràng nếu Model viết hoa từ khóa chỉ thị (VD: !Call, !CALL, !Patch, !Delta, !Graph)
	lowerFirst := strings.ToLower(firstToken)
	if lowerFirst == "!call" || lowerFirst == "!patch" || lowerFirst == "!delta" || lowerFirst == "!graph" {
		pe := FormatERTBProtocolError("INVALID_DIRECTIVE_CASE", firstToken, "directive keywords are strictly case-sensitive lowercase ASCII (!call, !patch, !delta, !graph)")
		return ERTBLineInvalidDirective, "", &pe
	}

	// Ở chế độ OutputModeAuto, chỉ cho phép câu văn xuôi tự nhiên `!important ... .` đi qua như văn bản;
	// MỌI token `!<token>` khác tại cột 0 (như `!콜`, `!xxx`, `!gọi`, `!delete_file`, `!unknown`) đều bị từ chối!
	if mode == OutputModeAuto && isNaturalExclamationProseLine(line) {
		return ERTBLinePlainText, "", nil
	}

	if len(firstToken) > 1 {
		r, _ := utf8.DecodeRuneInString(firstToken[1:])
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r > 127 {
			pe := FormatERTBProtocolError("INVALID_DIRECTIVE", firstToken, "unrecognized or non-ASCII directive prefix at column 0; only !call, !patch, !delta, !graph are allowed")
			return ERTBLineInvalidDirective, "", &pe
		}
	}

	if mode == OutputToolDirective {
		pe := FormatERTBProtocolError("INVALID_DIRECTIVE", firstToken, "invalid directive syntax in tool directive mode")
		return ERTBLineInvalidDirective, "", &pe
	}

	return ERTBLinePlainText, "", nil
}

// NormalizeERTBCallDirectiveWithLexer chuẩn hóa nghiêm ngặt một dòng lệnh `!call` tại cột 0:
//   - Chỉ chấp nhận đúng từ khóa chữ thường ASCII `!call` tại cột 0.
//   - TUYỆT ĐỐI KHÔNG tự sửa các tiền tố sai (`!콜`, `!xxx`, `!gọi`, `!Call`, Cyrillic) và KHÔNG chạm vào nội dung bên trong đối số.
//   - Giữ nguyên 100% `ExactToolID`.
//   - Yêu cầu đối số phải ở dạng `key=value` hợp lệ (không chấp nhận `key=` rỗng thiếu giá trị, dấu nháy phải đóng đầy đủ) hoặc JSON object `{...}`.
func NormalizeERTBCallDirectiveWithLexer(rawLine string) (string, error) {
	t := strings.TrimRight(rawLine, "\r\n")
	if !strings.HasPrefix(t, "!call") {
		return "", fmt.Errorf("directive must start with exact lowercase '!call' at column 0")
	}
	afterCall := t[len("!call"):]
	if afterCall != "" && afterCall[0] != ' ' && afterCall[0] != '\t' {
		return "", fmt.Errorf("invalid !call keyword boundary")
	}
	rest := strings.TrimSpace(afterCall)
	if rest == "" {
		return "", fmt.Errorf("missing tool ID after !call")
	}

	spIdx := strings.IndexAny(rest, " \t{")
	var exactToolID, argSpec string
	if spIdx < 0 {
		exactToolID = rest
	} else if rest[spIdx] == '{' {
		exactToolID = strings.TrimSpace(rest[:spIdx])
		argSpec = strings.TrimSpace(rest[spIdx:])
	} else {
		exactToolID = strings.TrimSpace(rest[:spIdx])
		argSpec = strings.TrimSpace(rest[spIdx+1:])
	}
	if !isValidToolIdentifier(exactToolID) {
		return "", fmt.Errorf("invalid tool identifier %q", exactToolID)
	}
	if argSpec == "" {
		return "!call " + exactToolID, nil
	}
	if strings.HasPrefix(argSpec, "{") {
		// Cho phép JSON trải trên nhiều dòng khi số ngoặc mở '{' lớn hơn số ngoặc đóng '}',
		// nhưng bắt buộc kiểm tra đóng ngoặc và cú pháp JSON đầy đủ tại Finalize() / DecodeERTBUltraUnified.
		if strings.Count(argSpec, "{") <= strings.Count(argSpec, "}") {
			if _, err := DecodeToolArgumentObject(argSpec); err != nil {
				return "", fmt.Errorf("invalid JSON arguments for tool %s: %w", exactToolID, err)
			}
		}
		return "!call " + exactToolID + " " + argSpec, nil
	}

	normalizedArgs, ok := lexAndNormalizeKVArgs(argSpec)
	if !ok {
		return "", fmt.Errorf("invalid or incomplete key=value arguments for tool %s (arguments must use complete key=\"value\" or JSON object syntax)", exactToolID)
	}
	return "!call " + exactToolID + " " + normalizedArgs, nil
}

func lexAndNormalizeKVArgs(s string) (string, bool) {
	n := len(s)
	i := 0
	args := make(map[string]any)
	for i < n {
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		keyStart := i
		for i < n && s[i] != '=' && s[i] != ' ' && s[i] != '\t' {
			i++
		}
		key := strings.TrimSpace(s[keyStart:i])
		if !isValidToolIdentifier(key) {
			return "", false
		}
		if _, duplicate := args[key]; duplicate {
			return "", false
		}
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= n || s[i] != '=' {
			return "", false
		}
		i++ // qua dấu '='
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		// Từ chối nghiêm ngặt tham số chưa hoàn chỉnh dạng `query=` (thiếu giá trị sau dấu '=')
		if i >= n {
			return "", false
		}
		if s[i] == '\'' || s[i] == '"' || s[i] == '`' {
			quote := s[i]
			i++
			var valBuf strings.Builder
			closed := false
			for i < n {
				if s[i] == '\\' && i+1 < n && (s[i+1] == quote || s[i+1] == '\\') {
					valBuf.WriteByte(s[i+1])
					i += 2
					continue
				}
				if s[i] == quote {
					closed = true
					i++
					break
				}
				valBuf.WriteByte(s[i])
				i++
			}
			if !closed {
				return "", false
			}
			args[key] = valBuf.String()
		} else if s[i] == '{' || s[i] == '[' {
			decoder := json.NewDecoder(strings.NewReader(s[i:]))
			var value any
			if decoder.Decode(&value) != nil {
				return "", false
			}
			i += int(decoder.InputOffset())
			args[key] = value
		} else {
			valStart := i
			for i < n && s[i] != ' ' && s[i] != '\t' {
				i++
			}
			rawVal := s[valStart:i]
			switch {
			case rawVal == "true":
				args[key] = true
			case rawVal == "false":
				args[key] = false
			default:
				if number, err := strconv.ParseFloat(rawVal, 64); err == nil && json.Valid([]byte(rawVal)) && key != "path" && key != "query" && key != "pattern" && key != "command" {
					args[key] = number
				} else {
					args[key] = rawVal
				}
			}
		}
		if i < n && s[i] != ' ' && s[i] != '\t' {
			return "", false
		}
	}
	if len(args) == 0 {
		return "", false
	}
	encoded, err := json.Marshal(args)
	return string(encoded), err == nil
}

// ContainsERTBCallDirective kiểm tra xem chuỗi văn bản có chứa ít nhất một dòng chỉ thị `!call` hợp lệ
// ở ngoài Markdown code fence hay không.
func ContainsERTBCallDirective(s string) bool {
	if s == "" {
		return false
	}
	inFence := false
	for _, line := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		cls, _, _ := ClassifyERTBLine(line)
		if cls == ERTBLineCodeFence {
			inFence = !inFence
			continue
		}
		if !inFence && cls == ERTBLineToolCall {
			return true
		}
	}
	return false
}

// NormalizeERTBCallLine kiểm tra và chuẩn hóa một dòng chỉ thị `!call` thông qua nguồn chân lý duy nhất `ClassifyERTBLine`.
func NormalizeERTBCallLine(rawLine string) (normalizedCall string, beforeProse string, ok bool) {
	cls, norm, _ := ClassifyERTBLine(rawLine)
	if cls == ERTBLineToolCall && norm != "" {
		return norm, "", true
	}
	return "", "", false
}

// StripHallucinatedToolResults loại bỏ triệt để mọi khối `<tool_result>...</tool_result>`, `[TOOL RESULT]`,
// hoặc văn bản giải thích mà mô hình AI tự bịa đặt ngay sau lệnh `!call` / `!patch` / `!delta` / `!graph`
// trong cùng một lượt phản hồi (trước khi Native Harness 2.0 thực sự chạy công cụ trên máy).
func StripHallucinatedToolResults(raw string) (cleaned string, stripped bool) {
	if raw == "" {
		return raw, false
	}
	res := raw
	// Use the streaming classifier without Finalize: Finalize calls this parser.
	// This keeps quoted arguments/code fences/raw blocks intact without recursion.
	gateway := NewERTBStreamingGateway()
	gateway.IngestChunk(raw)
	if gateway.hallucinatedStripped {
		res = strings.TrimSpace(res[:gateway.hallucinationOffset])
		stripped = true
	}

	if ContainsERTBCallDirective(res) {
		lines := strings.Split(strings.ReplaceAll(res, "\r\n", "\n"), "\n")
		var validLines []string
		seenCall := false
		inMultilineCall := false
		var multilineCall string
		inFence := false
		for _, line := range lines {
			t := strings.TrimSpace(line)
			if inMultilineCall {
				validLines = append(validLines, line)
				multilineCall += "\n" + line
				if t == ">>>" || json.Valid([]byte(callJSONPayload(multilineCall))) {
					inMultilineCall = false
				}
				continue
			}
			cls, normCall, _ := ClassifyERTBLine(line)
			if cls == ERTBLineCodeFence {
				inFence = !inFence
			}
			if !inFence && cls == ERTBLineToolCall {
				seenCall = true
				validLines = append(validLines, normCall)
				if payload := callJSONPayload(normCall); payload != "" && !json.Valid([]byte(payload)) {
					inMultilineCall = true
					multilineCall = normCall
				}
				continue
			}
			if !seenCall {
				validLines = append(validLines, line)
			} else if t != "" {
				stripped = true
			}
		}
		res = strings.TrimSpace(strings.Join(validLines, "\n"))
	}
	return res, stripped
}

// ParseERTBCallWire phân tích cú pháp một hoặc nhiều lệnh `!call <ToolName> <args>` từ chuỗi văn bản.
// Hỗ trợ cả CLI key-value (`!call read_file path="hello.py" start_line=1`), JSON inline (`!call read_file {"path":"hello.py"}`),
// và khối nhiều dòng (`!call write_file path="a.txt"\ncontent="..."\n>>>`).
func ParseERTBCallWire(raw string) ([]ERTBCallDirective, error) {
	if !utf8.ValidString(raw) {
		return nil, fmt.Errorf("INVALID_UTF8: call wire must preserve valid UTF-8 bytes")
	}
	if len(raw) > MaxERTBPayloadBytes {
		return nil, fmt.Errorf("CALL_PAYLOAD_TOO_LARGE: %d bytes > %d limit", len(raw), MaxERTBPayloadBytes)
	}
	sanitized, _ := StripHallucinatedToolResults(raw)
	normalized := strings.ReplaceAll(sanitized, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	var calls []ERTBCallDirective
	inFence := false

	for i := 0; i < len(lines); i++ {
		cls, normCall, _ := ClassifyERTBLine(lines[i])
		if cls == ERTBLineCodeFence {
			inFence = !inFence
			continue
		}
		if inFence || cls != ERTBLineToolCall {
			continue
		}
		line := normCall
		rest := strings.TrimSpace(strings.TrimPrefix(line, "!call "))
		if rest == "" {
			continue
		}
		spIdx := strings.IndexAny(rest, " \t{")
		var toolName, argSpec string
		if spIdx < 0 {
			toolName = rest
		} else if rest[spIdx] == '{' {
			toolName = strings.TrimSpace(rest[:spIdx])
			argSpec = strings.TrimSpace(rest[spIdx:])
		} else {
			toolName = strings.TrimSpace(rest[:spIdx])
			argSpec = strings.TrimSpace(rest[spIdx+1:])
		}
		if !isValidToolIdentifier(toolName) {
			continue
		}

		// Kiểm tra nếu khối !call kéo dài nhiều dòng kết thúc bằng >>> hoặc JSON nhiều dòng
		if argSpec == "" && i+1 < len(lines) {
			if nextCls, _, _ := ClassifyERTBLine(lines[i+1]); nextCls != ERTBLineToolCall && nextCls != ERTBLineMultilineDirective {
				var blockLines []string
				j := i + 1
				foundClosing := false
				for ; j < len(lines); j++ {
					tl := strings.TrimSpace(lines[j])
					if tl == ">>>" {
						foundClosing = true
						break
					}
					if c, _, _ := ClassifyERTBLine(tl); c == ERTBLineToolCall || c == ERTBLineMultilineDirective {
						break
					}
					blockLines = append(blockLines, lines[j])
				}
				if foundClosing && len(blockLines) > 0 {
					argSpec = strings.TrimSpace(strings.Join(blockLines, "\n"))
					i = j
				}
			}
		} else if strings.HasPrefix(argSpec, "{") && !strings.HasSuffix(argSpec, "}") {
			var jsonLines []string
			jsonLines = append(jsonLines, argSpec)
			for j := i + 1; j < len(lines); j++ {
				tl := strings.TrimSpace(lines[j])
				if tl == ">>>" {
					i = j
					break
				}
				jsonLines = append(jsonLines, lines[j])
				joined := strings.TrimSpace(strings.Join(jsonLines, "\n"))
				var testMap map[string]any
				if json.Unmarshal([]byte(joined), &testMap) == nil {
					argSpec = joined
					i = j
					break
				}
			}
		}

		args, errArgs := parseERTBCallArguments(toolName, argSpec)
		if errArgs != nil {
			return nil, errArgs
		}
		calls = append(calls, ERTBCallDirective{
			ToolName:  toolName,
			Arguments: args,
		})
	}

	if len(calls) == 0 {
		return nil, fmt.Errorf("CALL_SYNTAX_INVALID: no valid '!call <tool_name>' directive found")
	}
	return calls, nil
}

func parseERTBCallArguments(toolName, argSpec string) (map[string]any, error) {
	args := make(map[string]any)
	spec := strings.TrimSpace(argSpec)
	if spec == "" || spec == "{}" {
		return args, nil
	}
	// 1. Giải mã JSON object trực tiếp: `!call read_file {"path":"hello.py"}`
	if strings.HasPrefix(spec, "{") {
		parsed, err := DecodeToolArgumentObject(spec)
		if err != nil {
			return nil, fmt.Errorf("CALL_ARGS_JSON_INVALID for tool %s: %w", toolName, err)
		}
		return parsed, nil
	}
	// 2. Giải mã CLI key=value: `!call read_file path="hello.py" start_line=1`
	// Tuyệt đối KHÔNG đoán tên tham số từ đối số vị trí đơn lẻ (positional argument guessing).
	normalized, ok := lexAndNormalizeKVArgs(spec)
	if !ok {
		return nil, fmt.Errorf("CALL_ARGS_KV_INVALID for tool %s: arguments must be key=\"value\" or JSON object", toolName)
	}
	if err := json.Unmarshal([]byte(normalized), &args); err != nil {
		return nil, err
	}
	return args, nil
}

// DecodeERTBUltraUnified giải mã mọi định dạng lệnh thuộc ERTB-Ultra Unified Core
// (`!patch`, `!delta`, `!graph` lai, `!call`, hoặc `NATIVE_JSON` fallback).
// Không tự ý gỡ bỏ Markdown code fence ``` — việc cô lập code fence thuộc trách nhiệm của ERTBStreamingGateway.
func DecodeERTBUltraUnified(raw string) (*UnifiedDecodedEnvelope, error) {
	if !utf8.ValidString(raw) {
		return nil, fmt.Errorf("INVALID_UTF8: wire must preserve valid UTF-8 bytes")
	}
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "```") {
		return nil, fmt.Errorf("CODE_FENCE_NOT_EXECUTABLE: directives inside markdown code fences are not executable")
	}
	if strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{") {
		return &UnifiedDecodedEnvelope{
			ProtocolFamily:     ProtocolNativeJSON,
			IsNativeFallback:   true,
			NativeJSONFallback: trimmed,
		}, nil
	}
	lowerTrimmed := strings.ToLower(trimmed)
	if strings.HasPrefix(lowerTrimmed, "!graph") || strings.Contains(lowerTrimmed, "\n!graph") {
		idx := strings.Index(lowerTrimmed, "!graph")
		g, errG := ParseExecutableToolGraph(trimmed[idx:])
		if errG != nil {
			return nil, errG
		}
		capSet := map[UnifiedCapability]bool{CapUnifiedGraph: true}
		caps := []UnifiedCapability{CapUnifiedGraph}
		for _, n := range g.Nodes {
			switch n.Kind {
			case "DELTA":
				if !capSet[CapUnifiedDelta] {
					capSet[CapUnifiedDelta] = true
					caps = append(caps, CapUnifiedDelta)
				}
			case "PATCH":
				if !capSet[CapUnifiedPatch] {
					capSet[CapUnifiedPatch] = true
					caps = append(caps, CapUnifiedPatch)
				}
			case "WEB_SEARCH", "TERMINAL", "MCP_CALL":
				if !capSet[CapUnifiedTool] {
					capSet[CapUnifiedTool] = true
					caps = append(caps, CapUnifiedTool)
				}
			case "YIELD_FOR_MODEL":
				if !capSet[CapUnifiedYieldResume] {
					capSet[CapUnifiedYieldResume] = true
					caps = append(caps, CapUnifiedYieldResume)
				}
			}
			if n.RequiresModelYield && !capSet[CapUnifiedYieldResume] {
				capSet[CapUnifiedYieldResume] = true
				caps = append(caps, CapUnifiedYieldResume)
			}
		}
		return &UnifiedDecodedEnvelope{
			ProtocolFamily:   ProtocolERTBUltraUnified,
			UsedCapabilities: caps,
			Graph:            g,
		}, nil
	}
	if strings.HasPrefix(lowerTrimmed, "!delta ") || strings.Contains(lowerTrimmed, "\n!delta ") {
		idx := strings.Index(lowerTrimmed, "!delta ")
		d, errD := ParseSemanticDeltaWire(trimmed[idx:])
		if errD != nil {
			return nil, errD
		}
		return &UnifiedDecodedEnvelope{
			ProtocolFamily:   ProtocolERTBUltraUnified,
			UsedCapabilities: []UnifiedCapability{CapUnifiedDelta},
			SingleDelta:      d,
		}, nil
	}
	if strings.HasPrefix(lowerTrimmed, "!patch ") || strings.Contains(lowerTrimmed, "\n!patch ") {
		p, errP := ParseV4PatchBlock(trimmed)
		if errP != nil {
			return nil, errP
		}
		return &UnifiedDecodedEnvelope{
			ProtocolFamily:   ProtocolERTBUltraUnified,
			UsedCapabilities: []UnifiedCapability{CapUnifiedPatch},
			SinglePatch:      p,
		}, nil
	}
	if ContainsERTBCallDirective(trimmed) {
		calls, errC := ParseERTBCallWire(trimmed)
		if errC != nil {
			return nil, errC
		}
		return &UnifiedDecodedEnvelope{
			ProtocolFamily:   ProtocolERTBUltraUnified,
			UsedCapabilities: []UnifiedCapability{CapUnifiedTool},
			DirectCalls:      calls,
		}, nil
	}
	p, errP := ParseV4PatchBlock(trimmed)
	if errP != nil {
		return nil, errP
	}
	return &UnifiedDecodedEnvelope{
		ProtocolFamily:   ProtocolERTBUltraUnified,
		UsedCapabilities: []UnifiedCapability{CapUnifiedPatch},
		SinglePatch:      p,
	}, nil
}
