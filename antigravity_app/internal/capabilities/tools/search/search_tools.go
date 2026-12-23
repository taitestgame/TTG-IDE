// TỆP: internal/capabilities/tools/search/search_tools.go
// MỤC ĐÍCH: Đăng ký và thực thi toàn bộ công cụ tìm kiếm mã nguồn & AST (grep_search, search_code, find_files, extract_symbols).

package search

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"ttgide/internal/capabilities"
)

func isIgnoredTelemetryOrTempFile(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "ai_traffic.log" || lower == "out.log" {
		return true
	}
	if strings.HasSuffix(lower, ".ertb.lock") || (strings.Contains(lower, ".ertb.") && strings.HasSuffix(lower, ".tmp")) {
		return true
	}
	return false
}

// [isIgnoredDir] Tác dụng: Kiểm tra điều kiện ignored dir | Tệp: internal/capabilities/tools/search/search_tools.go.
func isIgnoredDir(name string) bool {
	ignored := map[string]bool{
		".git": true, "node_modules": true, "vendor": true, ".ttgide": true,
		".idea": true, ".vscode": true, "dist": true, "bin": true, ".gemini": true,
	}
	return ignored[name]
}

// RegisterSearchTools điều phối đăng ký các công cụ tìm kiếm và phân tích AST
// [RegisterSearchTools] Tác dụng: Đăng ký năng lực / công cụ search danh sách công cụ (Tools) | Gọi tới: RegisterGrepSearchTool, RegisterFindFilesTool, RegisterExtractSymbolsTool, m.RegisterAlias.
func RegisterSearchTools(m *capabilities.Manager, workspaceRoot string) {
	RegisterGrepSearchTool(m, workspaceRoot)
	RegisterFindFilesTool(m, workspaceRoot)
	RegisterExtractSymbolsTool(m, workspaceRoot)

	m.RegisterAlias("search_code", "grep_search")
	m.RegisterAlias("Grep", "grep_search")
	m.RegisterAlias("Glob", "find_files")
	m.RegisterAlias("list_code_definition_names", "extract_symbols")
}

// [firstStrArg] Tác dụng: Xử lý nghiệp vụ first str arg | Tệp: internal/capabilities/tools/search/search_tools.go.
func firstStrArg(args map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := args[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func validateSearchTargetRoot(workspaceRoot, targetRoot string, args map[string]any) (string, error) {
	sessionID, _ := args["_session_id"].(string)
	scratchDir, _ := args["_scratch_dir"].(string)
	absRoot, err := filepath.Abs(workspaceRoot)
	if err != nil {
		return "", err
	}
	absTarget, err := filepath.Abs(targetRoot)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("UNAUTHORIZED_SEARCH_PATH: search path escapes workspace boundary")
	}
	slash := strings.ToLower(filepath.ToSlash(absTarget))
	const asstMarker = "/.ttgide/assistant/workspace"
	// Allow searching the assistant workspace container directory ONLY via WalkDir per-entry session filtering;
	// reject direct cross-session leaf/container targets immediately.
	if idx := strings.Index(slash, asstMarker); idx >= 0 {
		after := strings.TrimPrefix(slash[idx+len(asstMarker):], "/")
		if after != "" && after != "sessions" && after != "attachments" && after != ".deliveries" {
			if isoErr := capabilities.CheckSessionWorkspaceIsolation(absTarget, sessionID, scratchDir); isoErr != nil {
				return "", isoErr
			}
		}
	}
	return absTarget, nil
}

func shouldSkipSessionIsolatedWalkEntry(entryPath string, isDir bool, targetRoot string, args map[string]any) bool {
	if entryPath == targetRoot {
		return false
	}
	sessionID, _ := args["_session_id"].(string)
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return false
	}
	scratchDir, _ := args["_scratch_dir"].(string)
	slash := strings.ToLower(filepath.ToSlash(filepath.Clean(entryPath)))
	const asstMarker = "/.ttgide/assistant/workspace"
	idx := strings.Index(slash, asstMarker)
	if idx < 0 {
		return false
	}
	after := strings.TrimPrefix(slash[idx+len(asstMarker):], "/")
	if isDir && (after == "sessions" || after == "attachments" || after == ".deliveries") {
		// Allow descending into the container only so we can visit this session's own bucket inside it.
		return false
	}
	return capabilities.CheckSessionWorkspaceIsolation(entryPath, sessionID, scratchDir) != nil
}

// [RegisterGrepSearchTool] Tác dụng: Đăng ký năng lực / công cụ grep search công cụ (Tool Call) | Gọi tới: m.Register, firstStrArg, filepath.IsAbs, exec.LookPath, exec.CommandContext, capabilities.HideWindow, cmd.Run, regexp.Compile, regexp.MustCompile, filepath.WalkDir.
func RegisterGrepSearchTool(m *capabilities.Manager, workspaceRoot string) {
	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "grep_search",
			Description: "Search for string or regex patterns across files in the workspace. Supports context_lines, file filtering via includes (*.go), and case_sensitive.",
			Category:    "search",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":          map[string]any{"type": "string", "minLength": 1, "description": "Text string or regex pattern to search for"},
					"path":           map[string]any{"type": "string", "description": "Optional subdirectory or file path to scope the search"},
					"includes":       map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}, "description": "File pattern(s) to filter (optional, e.g. '*.go')"},
					"is_regex":       map[string]any{"type": "boolean", "description": "Whether query is a regex pattern (optional, default: false)"},
					"context_lines":  map[string]any{"type": "integer", "minimum": 0, "description": "Number of surrounding context lines to display (optional, default: 0)"},
					"case_sensitive": map[string]any{"type": "boolean", "description": "Whether search is case-sensitive (optional, default: false)"},
					"max_results":    map[string]any{"type": "integer", "minimum": 1, "description": "Maximum number of match results to return (optional, default: 50)"},
				},
				"required": []string{"query"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			query := firstStrArg(args, "query", "Query", "pattern")
			if query == "" {
				return "", fmt.Errorf("thieu tham so 'query'")
			}

			searchPath := firstStrArg(args, "path", "SearchPath", "search_path", "dir")
			targetRoot := workspaceRoot
			if searchPath != "" {
				if filepath.IsAbs(searchPath) {
					targetRoot = searchPath
				} else {
					targetRoot = filepath.Join(workspaceRoot, searchPath)
				}
			}
			var rootErr error
			targetRoot, rootErr = validateSearchTargetRoot(workspaceRoot, targetRoot, args)
			if rootErr != nil {
				return "", rootErr
			}

			var includePatterns []string
			for _, k := range []string{"includes", "Includes"} {
				switch v := args[k].(type) {
				case string:
					if v != "" {
						includePatterns = append(includePatterns, v)
					}
				case []string:
					includePatterns = append(includePatterns, v...)
				case []any:
					for _, item := range v {
						if s, ok := item.(string); ok && s != "" {
							includePatterns = append(includePatterns, s)
						}
					}
				}
			}

			isRegex, _ := args["is_regex"].(bool)
			if r, ok := args["IsRegex"].(bool); ok {
				isRegex = r
			}

			caseSensitive, _ := args["case_sensitive"].(bool)
			if ci, ok := args["CaseInsensitive"].(bool); ok {
				caseSensitive = !ci
			} else if cs, ok := args["CaseSensitive"].(bool); ok {
				caseSensitive = cs
			}

			contextLines := 0
			for _, k := range []string{"context_lines", "ContextLines"} {
				if cl, ok := args[k].(float64); ok && cl > 0 {
					contextLines = int(cl)
				}
			}

			maxResults := 50
			for _, k := range []string{"max_results", "MaxResults"} {
				if mv, ok := args[k].(float64); ok && mv > 0 {
					maxResults = int(mv)
				}
			}

			inDotTtgide := strings.Contains(strings.ToLower(filepath.ToSlash(targetRoot)), "/.ttgide")
			if !inDotTtgide {
				if rgPath, err := exec.LookPath("rg"); err == nil {
					cmdArgs := []string{
						"-n",
						"--max-count", fmt.Sprintf("%d", maxResults),
						"--max-columns", "400",
						"--max-columns-preview",
						"--heading",
						"--glob", "!ai_traffic.log",
						"--glob", "!out.log",
						"--glob", "!*.ertb.lock",
						"--glob", "!*.ertb.*.tmp",
					}
					if !isRegex {
						cmdArgs = append(cmdArgs, "-F")
					}
					if !caseSensitive {
						cmdArgs = append(cmdArgs, "-i")
					}
					if contextLines > 0 {
						cmdArgs = append(cmdArgs, "-C", fmt.Sprintf("%d", contextLines))
					}
					for _, pat := range includePatterns {
						cmdArgs = append(cmdArgs, "--glob", pat)
					}
					cmdArgs = append(cmdArgs, query, targetRoot)

					cmd := exec.CommandContext(ctx, rgPath, cmdArgs...)
					capabilities.HideWindow(cmd)
					cmd.Dir = workspaceRoot
					var stdout bytes.Buffer
					cmd.Stdout = &stdout
					_ = cmd.Run()
					if output := strings.TrimSpace(stdout.String()); output != "" {
						if len(output) > 16384 {
							output = output[:16384] + "\n... [Truncated grep_search output at 16KB limit] ..."
						}
						return output, nil
					}
				}
			}

			patternPrefix := ""
			if !caseSensitive {
				patternPrefix = "(?i)"
			}
			var re *regexp.Regexp
			if isRegex {
				var err error
				re, err = regexp.Compile(patternPrefix + query)
				if err != nil {
					return "", fmt.Errorf("regex khong hop le: %w", err)
				}
			} else {
				re = regexp.MustCompile(patternPrefix + regexp.QuoteMeta(query))
			}

			var results []string
			totalBytes := 0
			const maxTotalBytes = 16384
			_ = filepath.WalkDir(targetRoot, func(p string, d fs.DirEntry, err error) error {
				if err != nil || len(results) >= maxResults || totalBytes >= maxTotalBytes {
					return nil
				}
				name := d.Name()
				if d.IsDir() {
					if p != targetRoot && isIgnoredDir(name) && !(inDotTtgide && strings.EqualFold(name, ".ttgide")) {
						return filepath.SkipDir
					}
					if shouldSkipSessionIsolatedWalkEntry(p, true, targetRoot, args) {
						return filepath.SkipDir
					}
					return nil
				}
				if shouldSkipSessionIsolatedWalkEntry(p, false, targetRoot, args) {
					return nil
				}
				if isIgnoredTelemetryOrTempFile(name) {
					return nil
				}
				if len(includePatterns) > 0 {
					anyMatched := false
					for _, pat := range includePatterns {
						if m, _ := filepath.Match(pat, name); m {
							anyMatched = true
							break
						}
					}
					if !anyMatched {
						return nil
					}
				}
				data, err := os.ReadFile(p)
				if err != nil {
					return nil
				}
				lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
				relPath, _ := filepath.Rel(workspaceRoot, p)
				slashPath := filepath.ToSlash(relPath)

				for i, line := range lines {
					if re.MatchString(line) {
						var block []string
						for c := max(0, i-contextLines); c < i; c++ {
							ctxLine := lines[c]
							if len(ctxLine) > 400 {
								ctxLine = ctxLine[:400] + "... [line truncated]"
							}
							block = append(block, fmt.Sprintf("%s-%d- %s", slashPath, c+1, ctxLine))
						}
						matchLine := line
						if len(matchLine) > 400 {
							matchLine = matchLine[:400] + "... [line truncated]"
						}
						block = append(block, fmt.Sprintf("%s:%d: %s", slashPath, i+1, matchLine))
						for c := i + 1; c <= min(len(lines)-1, i+contextLines); c++ {
							ctxLine := lines[c]
							if len(ctxLine) > 400 {
								ctxLine = ctxLine[:400] + "... [line truncated]"
							}
							block = append(block, fmt.Sprintf("%s-%d- %s", slashPath, c+1, ctxLine))
						}
						entry := strings.Join(block, "\n")
						results = append(results, entry)
						totalBytes += len(entry) + 5
						if len(results) >= maxResults || totalBytes >= maxTotalBytes {
							break
						}
					}
				}
				return nil
			})

			if len(results) == 0 {
				return fmt.Sprintf("Khong tim thay ket qua phu hop cho query: '%s'", query), nil
			}
			return strings.Join(results, "\n---\n"), nil
		},
	})
}

// [RegisterFindFilesTool] Tác dụng: Đăng ký năng lực / công cụ find danh sách tệp tin công cụ (Tool Call) | Gọi tới: m.Register, firstStrArg, filepath.IsAbs, filepath.WalkDir, d.Name, d.IsDir, isIgnoredDir, filepath.Match, filepath.Rel.
func RegisterFindFilesTool(m *capabilities.Manager, workspaceRoot string) {
	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "find_files",
			Description: "Find files in the workspace by name or glob pattern (e.g. '*harness*.go', '*.json').",
			Category:    "search",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"pattern": map[string]any{"type": "string", "minLength": 1, "description": "File name pattern or glob to match (e.g. '*.go', '*test*')"},
					"path":    map[string]any{"type": "string", "description": "Optional subdirectory path to scope the search"},
				},
				"required": []string{"pattern"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			pattern := firstStrArg(args, "pattern", "Pattern", "query", "Query", "glob")
			if pattern == "" {
				return "", fmt.Errorf("missing parameter 'pattern'")
			}

			searchPath := firstStrArg(args, "path", "SearchPath", "search_path", "dir")
			targetRoot := workspaceRoot
			if searchPath != "" {
				if filepath.IsAbs(searchPath) {
					targetRoot = searchPath
				} else {
					targetRoot = filepath.Join(workspaceRoot, searchPath)
				}
			}
			var rootErr error
			targetRoot, rootErr = validateSearchTargetRoot(workspaceRoot, targetRoot, args)
			if rootErr != nil {
				return "", rootErr
			}

			inDotTtgide := strings.Contains(strings.ToLower(filepath.ToSlash(targetRoot)), "/.ttgide")
			var matches []string
			maxFiles := 50
			_ = filepath.WalkDir(targetRoot, func(p string, d fs.DirEntry, err error) error {
				if err != nil || len(matches) >= maxFiles {
					return nil
				}
				name := d.Name()
				if d.IsDir() {
					if p != targetRoot && isIgnoredDir(name) && !(inDotTtgide && strings.EqualFold(name, ".ttgide")) {
						return filepath.SkipDir
					}
					if shouldSkipSessionIsolatedWalkEntry(p, true, targetRoot, args) {
						return filepath.SkipDir
					}
					return nil
				}
				if shouldSkipSessionIsolatedWalkEntry(p, false, targetRoot, args) {
					return nil
				}
				if isIgnoredTelemetryOrTempFile(name) {
					return nil
				}
				matched, _ := filepath.Match(pattern, name)
				if !matched && !strings.Contains(pattern, "*") && strings.Contains(strings.ToLower(name), strings.ToLower(pattern)) {
					matched = true
				}
				if matched {
					relPath, _ := filepath.Rel(workspaceRoot, p)
					matches = append(matches, filepath.ToSlash(relPath))
				}
				return nil
			})

			if len(matches) == 0 {
				return fmt.Sprintf("No files found matching pattern: %q", pattern), nil
			}
			return strings.Join(matches, "\n"), nil
		},
	})
}

// [RegisterExtractSymbolsTool] Tác dụng: Đăng ký năng lực / công cụ extract symbols công cụ (Tool Call) | Gọi tới: m.Register, os.ReadFile, filepath.Ext, extractGoSymbols, extractGenericSymbols.
func RegisterExtractSymbolsTool(m *capabilities.Manager, workspaceRoot string) {
	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "extract_symbols",
			Description: "List declarations in a Go, TypeScript, JavaScript or Python file. For Go, use definition or references with a line and byte column to resolve a symbol within that file.",
			Category:    "search",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":   map[string]any{"type": "string", "minLength": 1, "description": "Workspace-relative or absolute file path to inspect for symbol declarations"},
					"action": map[string]any{"type": "string", "enum": []string{"list", "definition", "references"}, "description": "Default list. Navigation is supported within one Go file."},
					"line":   map[string]any{"type": "integer", "minimum": 1, "description": "One-based line of the Go identifier for navigation."},
					"column": map[string]any{"type": "integer", "minimum": 1, "description": "One-based UTF-8 byte column of the Go identifier for navigation."},
				},
				"required": []string{"path"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			relPath, ok := args["path"].(string)
			if !ok || relPath == "" {
				return "", fmt.Errorf("thieu tham so 'path'")
			}
			fullPath := relPath
			if !filepath.IsAbs(fullPath) {
				fullPath = filepath.Join(workspaceRoot, relPath)
			}
			validatedPath, vErr := validateSearchTargetRoot(workspaceRoot, fullPath, args)
			if vErr != nil {
				return "", vErr
			}
			sessionID, _ := args["_session_id"].(string)
			scratchDir, _ := args["_scratch_dir"].(string)
			if isoErr := capabilities.CheckSessionWorkspaceIsolation(validatedPath, sessionID, scratchDir); isoErr != nil {
				return "", isoErr
			}
			action, _ := args["action"].(string)
			if action != "" && action != "list" {
				return navigateGoFile(ctx, workspaceRoot, validatedPath, relPath, action, args)
			}
			data, err := os.ReadFile(validatedPath)
			if err != nil {
				return "", fmt.Errorf("khong the mo file: %w", err)
			}
			if strings.EqualFold(filepath.Ext(validatedPath), ".go") {
				return extractGoSymbols(relPath, data)
			}
			return extractGenericSymbols(relPath, string(data))
		},
	})
}

// [extractGoSymbols] Tác dụng: Trích xuất thông tin go symbols | Gọi tới: token.NewFileSet, parser.ParseFile, fset.Position, ts.Pos, d.Pos, sb.WriteString, sb.String.
func extractGoSymbols(filePath string, src []byte) (string, error) {
	fset := token.NewFileSet()
	node, err := parser.ParseFile(fset, filePath, src, parser.ParseComments)
	if err != nil {
		return "", fmt.Errorf("loi phan tich AST Go: %w", err)
	}
	var structs, interfaces, functions, methods []string
	for _, decl := range node.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			if d.Tok == token.TYPE {
				for _, spec := range d.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok {
						line := fset.Position(ts.Pos()).Line
						switch ts.Type.(type) {
						case *ast.StructType:
							structs = append(structs, fmt.Sprintf("  - struct %s (line %d)", ts.Name.Name, line))
						case *ast.InterfaceType:
							interfaces = append(interfaces, fmt.Sprintf("  - interface %s (line %d)", ts.Name.Name, line))
						default:
							structs = append(structs, fmt.Sprintf("  - type %s (line %d)", ts.Name.Name, line))
						}
					}
				}
			}
		case *ast.FuncDecl:
			line := fset.Position(d.Pos()).Line
			if d.Recv != nil && len(d.Recv.List) > 0 {
				recvType := ""
				switch t := d.Recv.List[0].Type.(type) {
				case *ast.StarExpr:
					if ident, ok := t.X.(*ast.Ident); ok {
						recvType = "*" + ident.Name
					}
				case *ast.Ident:
					recvType = t.Name
				}
				methods = append(methods, fmt.Sprintf("  - method (%s) %s (line %d)", recvType, d.Name.Name, line))
			} else {
				functions = append(functions, fmt.Sprintf("  - func %s (line %d)", d.Name.Name, line))
			}
		}
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("=== GO AST SYMBOLS: %s (Package: %s) ===\n", filePath, node.Name.Name))
	if len(structs) > 0 {
		sb.WriteString("STRUCTS & TYPES:\n" + strings.Join(structs, "\n") + "\n\n")
	}
	if len(interfaces) > 0 {
		sb.WriteString("INTERFACES:\n" + strings.Join(interfaces, "\n") + "\n\n")
	}
	if len(functions) > 0 {
		sb.WriteString("FUNCTIONS:\n" + strings.Join(functions, "\n") + "\n\n")
	}
	if len(methods) > 0 {
		sb.WriteString("METHODS:\n" + strings.Join(methods, "\n") + "\n")
	}
	return sb.String(), nil
}

// [extractGenericSymbols] Tác dụng: Trích xuất thông tin generic symbols | Gọi tới: regexp.MustCompile, reClass.FindStringSubmatch, reInterface.FindStringSubmatch, reType.FindStringSubmatch, reFunc.FindStringSubmatch, rePyDef.FindStringSubmatch.
func extractGenericSymbols(filePath, content string) (string, error) {
	lines := strings.Split(content, "\n")
	reClass := regexp.MustCompile(`^(?:export\s+)?(?:default\s+)?class\s+([A-Za-z0-9_]+)`)
	reFunc := regexp.MustCompile(`^(?:export\s+)?(?:async\s+)?function\s+([A-Za-z0-9_]+)`)
	reInterface := regexp.MustCompile(`^(?:export\s+)?interface\s+([A-Za-z0-9_]+)`)
	reType := regexp.MustCompile(`^(?:export\s+)?type\s+([A-Za-z0-9_]+)`)
	rePyDef := regexp.MustCompile(`^\s*(?:def|class)\s+([A-Za-z0-9_]+)`)

	var symbols []string
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		lineNum := i + 1
		if m := reClass.FindStringSubmatch(trimmed); len(m) > 1 {
			symbols = append(symbols, fmt.Sprintf("  - class %s (line %d)", m[1], lineNum))
		} else if m := reInterface.FindStringSubmatch(trimmed); len(m) > 1 {
			symbols = append(symbols, fmt.Sprintf("  - interface %s (line %d)", m[1], lineNum))
		} else if m := reType.FindStringSubmatch(trimmed); len(m) > 1 {
			symbols = append(symbols, fmt.Sprintf("  - type %s (line %d)", m[1], lineNum))
		} else if m := reFunc.FindStringSubmatch(trimmed); len(m) > 1 {
			symbols = append(symbols, fmt.Sprintf("  - function %s (line %d)", m[1], lineNum))
		} else if m := rePyDef.FindStringSubmatch(trimmed); len(m) > 1 {
			symbols = append(symbols, fmt.Sprintf("  - symbol %s (line %d)", m[1], lineNum))
		}
	}
	if len(symbols) == 0 {
		return fmt.Sprintf("Khong tim thay khai bao class/function nao ro rang trong file: %s", filePath), nil
	}
	return fmt.Sprintf("=== SYMBOLS: %s ===\n%s", filePath, strings.Join(symbols, "\n")), nil
}
