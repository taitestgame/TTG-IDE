// TỆP: internal/capabilities/tools/terminal/terminal_tools.go
// MỤC ĐÍCH: Đăng ký và thực thi công cụ dòng lệnh (run_command), quản lý tiến trình chạy ngầm (manage_task) và bộ đệm đầu ra.

package terminal

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"ttgide/internal/capabilities"
	fsTools "ttgide/internal/capabilities/tools/fs"
	"unicode/utf16"
	"unicode/utf8"
)

// --- terminal_tools.go ---
// RegisterTerminalTools dieu phoi dang ky toan bo cac cong cu terminal:
// 1. run_command_tool.go -> run_command
// 2. manage_task_tool.go -> manage_task
// [RegisterTerminalTools] Tác dụng: Đăng ký năng lực / công cụ cửa sổ dòng lệnh Terminal danh sách công cụ (Tools) | Gọi tới: RegisterRunCommandTool, RegisterManageTaskTool, RegisterScheduleTool.
func RegisterTerminalTools(m *capabilities.Manager, workspaceRoot string, cronHandlers ...CronScheduleHandlers) {
	RegisterRunCommandTool(m, workspaceRoot)
	RegisterManageTaskTool(m)
	RegisterScheduleTool(m, cronHandlers...)
}

// --- run_command.go ---
var powershellSelectFirst = regexp.MustCompile(`(?is)^(.*?)\|\s*(Select-Object|select)\s+-First\s+(\d+)(.*)$`)

// Buffer native-command output before Select-Object -First. PowerShell otherwise
// closes the producer pipe early; tools such as Python then exit nonzero (broken pipe).
// [bufferPowerShellSelectFirst] Tác dụng: Xử lý nghiệp vụ buffer power shell select first | Gọi tới: powershellSelectFirst.FindStringSubmatch.
func bufferPowerShellSelectFirst(command string) string {
	matches := powershellSelectFirst.FindStringSubmatch(strings.TrimSpace(command))
	if len(matches) != 5 || strings.TrimSpace(matches[1]) == "" {
		return command
	}
	return "@(" + strings.TrimSpace(matches[1]) + ") | " + matches[2] + " -First " + matches[3] + matches[4]
}

// [environmentWithDefault] Tác dụng: Xử lý nghiệp vụ environment with default | Tệp: internal/capabilities/tools/terminal/terminal_tools.go.
func environmentWithDefault(env []string, key, value string) []string {
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if strings.EqualFold(name, key) {
			return env
		}
	}
	return append(env, key+"="+value)
}

func environmentWithOverride(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if strings.EqualFold(name, key) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, key+"="+value)
}

var (
	hermeticGoTestSafeRunPattern = regexp.MustCompile(`^[A-Za-z0-9_/^$|.*+-]+$`)
	hermeticGoTestSafeRelPkg     = regexp.MustCompile(`^\.(?:/(?:\.\.\.|[A-Za-z0-9_./-]+))?$`)
	hermeticPureStdlibAllowlist  = map[string]bool{
		"bytes":            true,
		"cmp":              true,
		"container/heap":   true,
		"container/list":   true,
		"container/ring":   true,
		"context":          true,
		"crypto/hmac":      true,
		"crypto/md5":       true,
		"crypto/sha1":      true,
		"crypto/sha256":    true,
		"crypto/sha512":    true,
		"crypto/subtle":    true,
		"encoding":         true,
		"encoding/ascii85": true,
		"encoding/asn1":    true,
		"encoding/base32":  true,
		"encoding/base64":  true,
		"encoding/binary":  true,
		"encoding/csv":     true,
		"encoding/hex":     true,
		"encoding/json":    true,
		"encoding/pem":     true,
		"encoding/xml":     true,
		"errors":           true,
		"fmt":              true,
		"hash":             true,
		"hash/adler32":     true,
		"hash/crc32":       true,
		"hash/crc64":       true,
		"hash/fnv":         true,
		"html":             true,
		"io":               true,
		"maps":             true,
		"math":             true,
		"math/big":         true,
		"math/bits":        true,
		"math/cmplx":       true,
		"math/rand":        true,
		"math/rand/v2":     true,
		"regexp":           true,
		"regexp/syntax":    true,
		"slices":           true,
		"sort":             true,
		"strconv":          true,
		"strings":          true,
		"sync":             true,
		"sync/atomic":      true,
		"testing":          true,
		"text/scanner":     true,
		"text/tabwriter":   true,
		"time":             true,
		"unicode":          true,
		"unicode/utf16":    true,
		"unicode/utf8":     true,
	}
)

// parseHermeticGoTestArgv accepts ONLY a direct non-shell `go test` invocation with
// side-effect-free test flags and relative package targets (rejecting -exec, -o, -c,
// profile/trace output flags, -toolexec, -overlay, -args, quotes, and shell operators).
func parseHermeticGoTestArgv(cmdStr string) ([]string, bool) {
	trimmed := strings.TrimSpace(cmdStr)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n;|&><`$(){}'\"\x00") {
		return nil, false
	}
	fields := strings.Fields(trimmed)
	if len(fields) < 2 || fields[0] != "go" || fields[1] != "test" {
		return nil, false
	}
	for i := 2; i < len(fields); i++ {
		tok := fields[i]
		switch {
		case tok == "-v" || tok == "-json" || tok == "-short" || tok == "-failfast" || tok == "-vet=off":
			continue
		case strings.HasPrefix(tok, "-count="):
			n, err := strconv.Atoi(strings.TrimPrefix(tok, "-count="))
			if err != nil || n < 1 || n > 10 {
				return nil, false
			}
		case tok == "-run":
			if i+1 >= len(fields) || !hermeticGoTestSafeRunPattern.MatchString(fields[i+1]) {
				return nil, false
			}
			i++
		case strings.HasPrefix(tok, "-run="):
			pat := strings.TrimPrefix(tok, "-run=")
			if !hermeticGoTestSafeRunPattern.MatchString(pat) {
				return nil, false
			}
		case strings.HasPrefix(tok, "-"):
			return nil, false
		default:
			if !hermeticGoTestSafeRelPkg.MatchString(tok) {
				return nil, false
			}
			rest := strings.TrimPrefix(tok, ".")
			if rest != "" && rest != "/..." && strings.Contains(rest, "..") {
				return nil, false
			}
		}
	}
	return fields, true
}

// verifyHermeticPureGoTestModule statically inspects go.mod and every .go AST in moduleDir
// on disk to verify a pure, self-contained Go module closure with zero symlinks, zero
// snapshot-excluded directories, zero native/assembly objects, and zero OS/FS/network/exec/unsafe/cgo imports.
func verifyHermeticPureGoTestModule(moduleDir string) (bool, string) {
	return verifyHermeticPureGoCandidateModule(moduleDir, nil)
}

// verifyHermeticPureGoCandidateModule statically inspects go.mod and every .go AST in moduleDir
// on disk to verify a pure, self-contained Go module closure with zero symlinks, zero
// snapshot-excluded directories, zero native/assembly objects, and zero OS/FS/network/exec/unsafe/cgo imports.
// If trustedOracleHashes is non-empty, ONLY a top-level file whose basename appears in trustedOracleHashes
// AND whose on-disk SHA-256 matches the host-pinned digest may bypass the pure-stdlib import list
// (allowing the host-owned immutable oracle test harness to read its data fixture and write its
// single pre-created result artifact while enforcing strict pure-stdlib closure on 100% of candidate code).
func verifyHermeticPureGoCandidateModule(moduleDir string, trustedOracleHashes map[string]string) (bool, string) {
	cleanRoot := filepath.Clean(strings.TrimSpace(moduleDir))
	if cleanRoot == "" {
		return false, "EMPTY_MODULE_DIR"
	}
	goModPath := filepath.Join(cleanRoot, "go.mod")
	modInfo, err := os.Lstat(goModPath)
	if err != nil || !modInfo.Mode().IsRegular() {
		return false, "MISSING_REGULAR_GO_MOD"
	}
	modRaw, err := os.ReadFile(goModPath)
	if err != nil || len(modRaw) > 64<<10 {
		return false, "UNREADABLE_OR_OVERSIZE_GO_MOD"
	}
	modPath := ""
	for _, rawLine := range strings.Split(string(modRaw), "\n") {
		line := strings.TrimSpace(rawLine)
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" {
			continue
		}
		toks := strings.Fields(line)
		if len(toks) == 0 {
			continue
		}
		switch toks[0] {
		case "module":
			if len(toks) >= 2 {
				modPath = strings.Trim(toks[1], `"`)
			}
		case "replace", "tool":
			return false, "DISALLOWED_GOMOD_DIRECTIVE:" + toks[0]
		}
	}
	if modPath == "" {
		return false, "MISSING_GOMOD_MODULE_PATH"
	}

	excludedDirs := map[string]bool{
		".git": true, "node_modules": true, "dist": true, "build": true,
		"vendor": true, "__pycache__": true, ".venv": true, "venv": true,
	}
	fset := token.NewFileSet()
	goFileCount := 0

	var walkDir func(dir string, depth int) (bool, string)
	walkDir = func(dir string, depth int) (bool, string) {
		if depth > 16 {
			return false, "DIRECTORY_DEPTH_EXCEEDED"
		}
		entries, rErr := os.ReadDir(dir)
		if rErr != nil {
			return false, "READDIR_ERROR"
		}
		for _, ent := range entries {
			name := ent.Name()
			if strings.EqualFold(name, ".ttgide") || (depth == 0 && strings.EqualFold(name, ".git")) {
				continue
			}
			full := filepath.Join(dir, name)
			linfo, lErr := os.Lstat(full)
			if lErr != nil {
				return false, "LSTAT_ERROR"
			}
			if linfo.Mode()&os.ModeSymlink != 0 || linfo.Mode()&os.ModeIrregular != 0 {
				return false, "SYMLINK_OR_REPARSE_POINT"
			}
			if linfo.IsDir() {
				if excludedDirs[strings.ToLower(name)] {
					return false, "SNAPSHOT_EXCLUDED_DIR:" + name
				}
				if ok, reason := walkDir(full, depth+1); !ok {
					return false, reason
				}
				continue
			}
			if !linfo.Mode().IsRegular() {
				return false, "NON_REGULAR_FILE"
			}
			ext := strings.ToLower(filepath.Ext(name))
			switch ext {
			case ".s", ".syso", ".c", ".cc", ".cpp", ".cxx", ".h", ".hpp", ".m", ".mm", ".f", ".for", ".f90", ".dll", ".so", ".dylib", ".exe":
				return false, "NATIVE_OR_BINARY_OBJECT_PRESENT:" + ext
			}
			if ext != ".go" {
				continue
			}
			if linfo.Size() > 1<<20 {
				return false, "OVERSIZE_GO_SOURCE"
			}
			goFileCount++
			if goFileCount > 200 {
				return false, "GO_FILE_CAP_EXCEEDED"
			}
			src, readErr := os.ReadFile(full)
			if readErr != nil {
				return false, "GO_SOURCE_READ_ERROR"
			}
			if depth == 0 && len(trustedOracleHashes) > 0 {
				if wantHash, ok := trustedOracleHashes[name]; ok && strings.TrimSpace(wantHash) != "" {
					sum := sha256.Sum256(src)
					if hex.EncodeToString(sum[:]) != strings.ToLower(strings.TrimSpace(wantHash)) {
						return false, "ORACLE_FILE_HASH_MISMATCH:" + name
					}
					continue
				}
			}
			parsed, pErr := parser.ParseFile(fset, full, src, parser.ImportsOnly|parser.ParseComments)
			if pErr != nil {
				return false, "GO_AST_PARSE_ERROR"
			}
			for _, cg := range parsed.Comments {
				for _, c := range cg.List {
					txt := strings.ToLower(c.Text)
					if strings.Contains(txt, "go:linkname") || strings.Contains(txt, "go:cgo_") || strings.Contains(txt, "#cgo") {
						return false, "UNSAFE_COMPILER_DIRECTIVE"
					}
				}
			}
			for _, impSpec := range parsed.Imports {
				if impSpec == nil || impSpec.Path == nil {
					return false, "MALFORMED_IMPORT"
				}
				impPath, uErr := strconv.Unquote(impSpec.Path.Value)
				if uErr != nil || impPath == "" {
					return false, "MALFORMED_IMPORT_PATH"
				}
				if impPath == modPath || strings.HasPrefix(impPath, modPath+"/") {
					continue
				}
				if !hermeticPureStdlibAllowlist[impPath] {
					return false, "IMPURE_IMPORT:" + impPath
				}
			}
		}
		return true, ""
	}

	if ok, reason := walkDir(cleanRoot, 0); !ok {
		return false, reason
	}
	if goFileCount == 0 {
		return false, "NO_GO_FILES_IN_MODULE"
	}
	return true, ""
}

// Danh sach lenh nguy hiem chan tuyet doi
var forbiddenCommands = []string{
	"format C:", "del /s /q C:", "rm -rf /", "rm -rf ~", "rm -rf *",
	"DROP DATABASE", "DROP TABLE", ":(){:|:&};:",
}

// [isBroadProcessTermination] Tác dụng: Kiểm tra điều kiện broad process termination | Tệp: internal/capabilities/tools/terminal/terminal_tools.go.
func isBroadProcessTermination(command string) bool {
	lower := strings.ToLower(command)
	if strings.Contains(lower, "stop-process") && strings.Contains(lower, "get-process") && !strings.Contains(lower, "-id") {
		return true
	}
	if strings.Contains(lower, "stop-process -name") && !strings.Contains(lower, "-id") {
		return true
	}
	if strings.Contains(lower, "taskkill") && strings.Contains(lower, "/im") && !strings.Contains(lower, "/pid") {
		return true
	}
	return strings.Contains(lower, "killall ") || strings.Contains(lower, "pkill ")
}

// splitCommandTokens parses a command line into argv tokens respecting single/double quotes
// and reports whether shell metacharacters (pipes, redirects, command chaining, subshells) appear outside quotes.
func splitCommandTokens(cmd string) ([]string, bool) {
	var tokens []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	hasMeta := false
	hasToken := false

	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			} else {
				cur.WriteByte(ch)
			}
			continue
		}
		if inDouble {
			if ch == '"' {
				inDouble = false
			} else {
				cur.WriteByte(ch)
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
			hasToken = true
		case '"':
			inDouble = true
			hasToken = true
		case ' ', '\t', '\r':
			if hasToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				hasToken = false
			}
		case '|', '>', '<', ';', '&', '`', '\n', '(', ')':
			hasMeta = true
			if hasToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				hasToken = false
			}
		default:
			cur.WriteByte(ch)
			hasToken = true
		}
	}
	if inSingle || inDouble {
		return nil, true
	}
	if hasToken {
		tokens = append(tokens, cur.String())
	}
	return tokens, hasMeta
}

func resolveAuthorizedScriptPath(workspaceRoot, targetCwd, scratchDir, rawScript string) (string, error) {
	rawScript = strings.TrimSpace(rawScript)
	if rawScript == "" {
		return "", fmt.Errorf("empty script path")
	}
	// Strip leading ./ or .\ for lookup convenience
	candidates := make([]string, 0, 4)
	if filepath.IsAbs(rawScript) {
		candidates = append(candidates, rawScript)
	} else {
		if targetCwd != "" {
			candidates = append(candidates, filepath.Join(targetCwd, rawScript))
		}
		if scratchDir != "" {
			candidates = append(candidates, filepath.Join(scratchDir, rawScript))
		}
		if workspaceRoot != "" {
			candidates = append(candidates, filepath.Join(workspaceRoot, rawScript))
		}
	}
	var lastErr error
	for _, cand := range candidates {
		resolved, err := fsTools.ResolvePath(workspaceRoot, cand)
		if err != nil {
			lastErr = err
			continue
		}
		info, err := os.Stat(resolved)
		if err == nil && !info.IsDir() {
			return resolved, nil
		}
		if err != nil {
			lastErr = err
		}
	}
	if lastErr != nil {
		return "", fmt.Errorf("script %q not found inside authorized workspace (%w)", rawScript, lastErr)
	}
	return "", fmt.Errorf("script %q not found inside authorized workspace", rawScript)
}

// Keep the interpreter name for policy classification before execution.
func pythonCommand(preferred string, lookup func(string) (string, error)) (string, error) {
	candidates := []string{"python", "python3"}
	if runtime.GOOS != "windows" {
		candidates[0], candidates[1] = candidates[1], candidates[0]
	}
	if preferred == "python" || preferred == "python3" {
		if candidates[0] != preferred {
			candidates[0], candidates[1] = candidates[1], candidates[0]
		}
	}
	for _, name := range candidates {
		if path, err := lookup(name); err == nil && filepath.IsAbs(path) {
			return name, nil
		}
	}
	return "", fmt.Errorf("Python not found on PATH (checked %s)", strings.Join(candidates, ", "))
}

func buildDirectScriptArgv(interpreter, scriptPath string, scriptArgs []string) ([]string, error) {
	interp := strings.ToLower(strings.TrimSpace(interpreter))
	ext := strings.ToLower(filepath.Ext(scriptPath))
	if interp == "" {
		switch ext {
		case ".py":
			interp = "python"
		case ".js", ".mjs", ".cjs":
			interp = "node"
		case ".ps1":
			interp = "powershell"
		default:
			return nil, fmt.Errorf("cannot infer interpreter for extension %q; specify interpreter (python|node|powershell)", ext)
		}
	}
	switch interp {
	case "python", "python3", "py":
		exe, err := pythonCommand(strings.ToLower(strings.TrimSpace(interpreter)), exec.LookPath)
		if err != nil {
			if _, launcherErr := exec.LookPath("py"); launcherErr != nil {
				return nil, err
			}
			exe = "py"
		}
		argv := make([]string, 0, 2+len(scriptArgs))
		argv = append(argv, exe, scriptPath)
		argv = append(argv, scriptArgs...)
		return argv, nil
	case "node", "nodejs":
		argv := make([]string, 0, 2+len(scriptArgs))
		argv = append(argv, "node", scriptPath)
		argv = append(argv, scriptArgs...)
		return argv, nil
	case "powershell", "pwsh":
		exe := "powershell"
		if runtime.GOOS != "windows" {
			exe = "pwsh"
		} else if _, err := exec.LookPath("powershell"); err != nil {
			exe = "pwsh"
		}
		argv := make([]string, 0, 7+len(scriptArgs))
		argv = append(argv, exe, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", scriptPath)
		argv = append(argv, scriptArgs...)
		return argv, nil
	default:
		return nil, fmt.Errorf("unsupported script interpreter %q (allowed: python, node, powershell)", interpreter)
	}
}

func isScriptExtension(path string) bool {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(path))) {
	case ".py", ".js", ".mjs", ".cjs", ".ps1":
		return true
	}
	return false
}

// resolveDirectOrScratchCommand inspects a shell command string and:
//  1. If it is a direct script invocation (node/python/powershell -File/.\script.ps1) with no shell metacharacters,
//     resolves the script from targetCwd OR scratchDir (staying strictly within workspaceRoot) and returns directArgv
//     so the OS executes it directly without shell escaping issues (supporting spaces, UTF-8, quotes).
//  2. If it contains shell metacharacters (e.g. pipes/redirects) but references a script that only exists in scratchDir,
//     rewrites the script path to its safely quoted scratch path inside workspaceRoot.
func resolveDirectOrScratchCommand(cmdStr, workspaceRoot, targetCwd, scratchDir string) (directArgv []string, rewrittenCmd string) {
	tokens, hasMeta := splitCommandTokens(strings.TrimSpace(cmdStr))
	if len(tokens) == 0 {
		return nil, cmdStr
	}
	cmd0 := strings.ToLower(strings.TrimSuffix(filepath.Base(tokens[0]), ".exe"))

	// Case A: Direct script invocation without shell metacharacters -> exec directly via argv!
	if !hasMeta {
		switch cmd0 {
		case "python", "python3", "py", "node":
			// Support optional flags that take no arguments before script path (e.g., -u, -B, --experimental-*)
			scriptIdx := -1
			var preFlags []string
			for i := 1; i < len(tokens); i++ {
				tok := tokens[i]
				if strings.HasPrefix(tok, "-") {
					// Inline eval flags (-c, -e, -m) must NOT be treated as file scripts
					if tok == "-c" || tok == "-e" || tok == "-p" || tok == "--eval" || tok == "-m" {
						return nil, cmdStr
					}
					preFlags = append(preFlags, tok)
					continue
				}
				if isScriptExtension(tok) {
					scriptIdx = i
				}
				break
			}
			if scriptIdx > 0 {
				resolved, err := resolveAuthorizedScriptPath(workspaceRoot, targetCwd, scratchDir, tokens[scriptIdx])
				if err == nil {
					argv := make([]string, 0, len(tokens))
					argv = append(argv, tokens[0])
					argv = append(argv, preFlags...)
					argv = append(argv, resolved)
					argv = append(argv, tokens[scriptIdx+1:]...)
					return argv, cmdStr
				}
			}
		case "powershell", "pwsh":
			for i := 1; i < len(tokens)-1; i++ {
				if strings.EqualFold(tokens[i], "-file") {
					resolved, err := resolveAuthorizedScriptPath(workspaceRoot, targetCwd, scratchDir, tokens[i+1])
					if err == nil {
						argv, bErr := buildDirectScriptArgv("powershell", resolved, tokens[i+2:])
						if bErr == nil {
							return argv, cmdStr
						}
					}
					break
				}
			}
		default:
			if strings.EqualFold(filepath.Ext(tokens[0]), ".ps1") {
				resolved, err := resolveAuthorizedScriptPath(workspaceRoot, targetCwd, scratchDir, tokens[0])
				if err == nil {
					argv, bErr := buildDirectScriptArgv("powershell", resolved, tokens[1:])
					if bErr == nil {
						return argv, cmdStr
					}
				}
			}
		}
		return nil, cmdStr
	}

	// Case B: Has shell metacharacters (e.g. `node process.js > out.txt`) — if a script token exists ONLY in scratchDir, rewrite it safely.
	if scratchDir != "" {
		rewritten := cmdStr
		for _, tok := range tokens {
			if !isScriptExtension(tok) || filepath.IsAbs(tok) {
				continue
			}
			inCwd := filepath.Join(targetCwd, tok)
			if info, err := os.Stat(inCwd); err == nil && !info.IsDir() {
				continue
			}
			inScratch, err := fsTools.ResolvePath(workspaceRoot, filepath.Join(scratchDir, tok))
			if err != nil {
				continue
			}
			if info, statErr := os.Stat(inScratch); statErr == nil && !info.IsDir() {
				quoted := "'" + strings.ReplaceAll(inScratch, "'", "''") + "'"
				if strings.Contains(rewritten, `"`+tok+`"`) {
					rewritten = strings.Replace(rewritten, `"`+tok+`"`, quoted, 1)
				} else if strings.Contains(rewritten, `'`+tok+`'`) {
					rewritten = strings.Replace(rewritten, `'`+tok+`'`, quoted, 1)
				} else {
					rewritten = strings.Replace(rewritten, tok, quoted, 1)
				}
			}
		}
		return nil, rewritten
	}
	return nil, cmdStr
}

func extractStringSliceArg(args map[string]any, keys ...string) []string {
	for _, k := range keys {
		raw, ok := args[k]
		if !ok || raw == nil {
			continue
		}
		switch v := raw.(type) {
		case []string:
			return append([]string(nil), v...)
		case []any:
			out := make([]string, 0, len(v))
			for _, item := range v {
				if s, ok := item.(string); ok {
					out = append(out, s)
				} else {
					out = append(out, fmt.Sprint(item))
				}
			}
			return out
		}
	}
	return nil
}

type terminalShellSpec struct {
	Kind string // "powershell5", "pwsh", "cmd", "sh", "bash"
	Exe  string
}

func resolveTerminalShell(requested string) (terminalShellSpec, error) {
	req := strings.ToLower(strings.TrimSpace(requested))
	req = strings.TrimSuffix(req, ".exe")
	if runtime.GOOS == "windows" {
		switch req {
		case "", "powershell":
			if exe, err := exec.LookPath("powershell"); err == nil {
				return terminalShellSpec{Kind: "powershell5", Exe: exe}, nil
			}
			if req == "" {
				if exe, err := exec.LookPath("pwsh"); err == nil {
					return terminalShellSpec{Kind: "pwsh", Exe: exe}, nil
				}
				if comspec := strings.TrimSpace(os.Getenv("ComSpec")); comspec != "" {
					return terminalShellSpec{Kind: "cmd", Exe: comspec}, nil
				}
				return terminalShellSpec{Kind: "cmd", Exe: "cmd.exe"}, nil
			}
			return terminalShellSpec{}, fmt.Errorf("SHELL_NOT_AVAILABLE: requested shell %q is not installed", requested)
		case "pwsh", "powershell7":
			if exe, err := exec.LookPath("pwsh"); err == nil {
				return terminalShellSpec{Kind: "pwsh", Exe: exe}, nil
			}
			return terminalShellSpec{}, fmt.Errorf("SHELL_NOT_AVAILABLE: PowerShell 7 (pwsh) is not installed")
		case "cmd":
			if comspec := strings.TrimSpace(os.Getenv("ComSpec")); comspec != "" {
				if _, err := os.Stat(comspec); err == nil {
					return terminalShellSpec{Kind: "cmd", Exe: comspec}, nil
				}
			}
			if exe, err := exec.LookPath("cmd"); err == nil {
				return terminalShellSpec{Kind: "cmd", Exe: exe}, nil
			}
			return terminalShellSpec{}, fmt.Errorf("SHELL_NOT_AVAILABLE: cmd.exe is not available")
		case "sh", "bash":
			if exe, err := exec.LookPath(req); err == nil {
				return terminalShellSpec{Kind: req, Exe: exe}, nil
			}
			return terminalShellSpec{}, fmt.Errorf("SHELL_NOT_AVAILABLE: %s is not available on this host", req)
		default:
			return terminalShellSpec{}, fmt.Errorf("UNSUPPORTED_SHELL: %q (allowed: powershell, pwsh, cmd, sh, bash)", requested)
		}
	}
	switch req {
	case "", "sh":
		exe, err := exec.LookPath("sh")
		if err != nil {
			exe = "/bin/sh"
		}
		return terminalShellSpec{Kind: "sh", Exe: exe}, nil
	case "bash", "pwsh":
		exe, err := exec.LookPath(req)
		if err != nil {
			return terminalShellSpec{}, fmt.Errorf("SHELL_NOT_AVAILABLE: %s is not installed", req)
		}
		return terminalShellSpec{Kind: req, Exe: exe}, nil
	default:
		return terminalShellSpec{}, fmt.Errorf("UNSUPPORTED_SHELL: %q", requested)
	}
}

type ps5LexMode int

const (
	ps5ModeCode ps5LexMode = iota
	ps5ModeSingleQuote
	ps5ModeDoubleQuote
	ps5ModeSingleHere
	ps5ModeDoubleHere
	ps5ModeLineComment
	ps5ModeBlockComment
)

type ps5LexFrame struct {
	mode       ps5LexMode
	parenDepth int
	groupDepth int
	isSubExpr  bool
}

func isPSCommentStartBoundary(prev rune) bool {
	switch prev {
	case ' ', '\t', '\r', '\n', ';', '(', '{', '[':
		return true
	}
	return false
}

// lexTopLevelConditionalChain splits a PowerShell command on top-level unquoted && and ||
// operators while accurately tracking PowerShell lexical boundaries:
//   - single-quoted strings ('...' with ” escapes),
//   - double-quoted strings ("..." with backtick escapes and nested $(...) subexpressions),
//   - single and double here-strings (@'\n...\n'@ and @"\n...\n"@),
//   - line comments (#...) and block comments (<# ... #>),
//   - backtick escapes outside quotes (`& etc.),
//   - parenthesized/braced/bracketed groups, rejecting unsupported nested unquoted &&/|| on PS 5.1.
func lexTopLevelConditionalChain(cmd string) ([]string, []string, bool, error) {
	runes := []rune(cmd)
	n := len(runes)
	var segments []string
	var ops []string
	segStart := 0
	stack := []ps5LexFrame{{mode: ps5ModeCode}}
	atLineStart := true
	unbalancedGroup := false

	for i := 0; i < n; i++ {
		ch := runes[i]
		top := &stack[len(stack)-1]

		switch top.mode {
		case ps5ModeLineComment:
			if ch == '\n' {
				stack = stack[:len(stack)-1]
				atLineStart = true
			}
			continue

		case ps5ModeBlockComment:
			if ch == '#' && i+1 < n && runes[i+1] == '>' {
				stack = stack[:len(stack)-1]
				i++
				atLineStart = false
				continue
			}
			atLineStart = (ch == '\n')
			continue

		case ps5ModeSingleQuote:
			if ch == '\'' {
				if i+1 < n && runes[i+1] == '\'' {
					i++
					atLineStart = false
					continue
				}
				stack = stack[:len(stack)-1]
				atLineStart = false
				continue
			}
			atLineStart = (ch == '\n')
			continue

		case ps5ModeSingleHere:
			if atLineStart && ch == '\'' && i+1 < n && runes[i+1] == '@' {
				stack = stack[:len(stack)-1]
				i++
				atLineStart = false
				continue
			}
			atLineStart = (ch == '\n')
			continue

		case ps5ModeDoubleQuote, ps5ModeDoubleHere:
			if top.mode == ps5ModeDoubleHere && atLineStart && ch == '"' && i+1 < n && runes[i+1] == '@' {
				stack = stack[:len(stack)-1]
				i++
				atLineStart = false
				continue
			}
			if ch == '`' {
				if i+1 < n {
					i++
					atLineStart = (runes[i] == '\n')
					continue
				}
				return nil, nil, false, fmt.Errorf("UNSUPPORTED_POWERSHELL5_SYNTAX: trailing backtick escape inside string")
			}
			if ch == '$' && i+1 < n && runes[i+1] == '(' {
				stack = append(stack, ps5LexFrame{mode: ps5ModeCode, parenDepth: 1, isSubExpr: true})
				i++
				atLineStart = false
				continue
			}
			if top.mode == ps5ModeDoubleQuote && ch == '"' {
				stack = stack[:len(stack)-1]
				atLineStart = false
				continue
			}
			atLineStart = (ch == '\n')
			continue

		case ps5ModeCode:
			if ch == '`' {
				if i+1 < n {
					i++
					atLineStart = (runes[i] == '\n')
					continue
				}
				return nil, nil, false, fmt.Errorf("UNSUPPORTED_POWERSHELL5_SYNTAX: trailing backtick escape")
			}
			if ch == '<' && i+1 < n && runes[i+1] == '#' {
				stack = append(stack, ps5LexFrame{mode: ps5ModeBlockComment})
				i++
				atLineStart = false
				continue
			}
			if ch == '#' && (i == 0 || isPSCommentStartBoundary(runes[i-1])) {
				stack = append(stack, ps5LexFrame{mode: ps5ModeLineComment})
				atLineStart = false
				continue
			}
			if ch == '@' && i+1 < n && (runes[i+1] == '\'' || runes[i+1] == '"') {
				q := runes[i+1]
				nlIdx := -1
				if i+2 < n && runes[i+2] == '\n' {
					nlIdx = i + 2
				} else if i+3 < n && runes[i+2] == '\r' && runes[i+3] == '\n' {
					nlIdx = i + 3
				}
				if nlIdx >= 0 {
					if q == '\'' {
						stack = append(stack, ps5LexFrame{mode: ps5ModeSingleHere})
					} else {
						stack = append(stack, ps5LexFrame{mode: ps5ModeDoubleHere})
					}
					i = nlIdx
					atLineStart = true
					continue
				}
			}
			if ch == '\'' {
				stack = append(stack, ps5LexFrame{mode: ps5ModeSingleQuote})
				atLineStart = false
				continue
			}
			if ch == '"' {
				stack = append(stack, ps5LexFrame{mode: ps5ModeDoubleQuote})
				atLineStart = false
				continue
			}
			switch ch {
			case '(':
				if top.isSubExpr {
					top.parenDepth++
				} else {
					top.groupDepth++
				}
				atLineStart = false
				continue
			case ')':
				if top.isSubExpr {
					top.parenDepth--
					if top.parenDepth == 0 && top.groupDepth == 0 {
						stack = stack[:len(stack)-1]
					}
				} else if top.groupDepth > 0 {
					top.groupDepth--
				} else {
					unbalancedGroup = true
				}
				atLineStart = false
				continue
			case '{', '[':
				top.groupDepth++
				atLineStart = false
				continue
			case '}', ']':
				if top.groupDepth > 0 {
					top.groupDepth--
				} else {
					unbalancedGroup = true
				}
				atLineStart = false
				continue
			case '&':
				if i+1 < n && runes[i+1] == '&' {
					if top.isSubExpr || top.groupDepth > 0 || len(stack) > 1 {
						return nil, nil, true, fmt.Errorf("UNSUPPORTED_POWERSHELL5_SYNTAX: nested conditional operator '&&' inside group or subexpression is not supported in Windows PowerShell 5.1; use shell='pwsh', shell='cmd', or script_path")
					}
					seg := strings.TrimSpace(string(runes[segStart:i]))
					if seg == "" {
						return nil, nil, true, fmt.Errorf("invalid conditional command syntax near '&&'")
					}
					segments = append(segments, seg)
					ops = append(ops, "&&")
					i++
					segStart = i + 1
					atLineStart = false
					continue
				}
			case '|':
				if i+1 < n && runes[i+1] == '|' {
					if top.isSubExpr || top.groupDepth > 0 || len(stack) > 1 {
						return nil, nil, true, fmt.Errorf("UNSUPPORTED_POWERSHELL5_SYNTAX: nested conditional operator '||' inside group or subexpression is not supported in Windows PowerShell 5.1; use shell='pwsh', shell='cmd', or script_path")
					}
					seg := strings.TrimSpace(string(runes[segStart:i]))
					if seg == "" {
						return nil, nil, true, fmt.Errorf("invalid conditional command syntax near '||'")
					}
					segments = append(segments, seg)
					ops = append(ops, "||")
					i++
					segStart = i + 1
					atLineStart = false
					continue
				}
			}
			atLineStart = (ch == '\n')
		}
	}

	if len(stack) > 1 && stack[len(stack)-1].mode == ps5ModeLineComment {
		stack = stack[:len(stack)-1]
	}
	hasUnclosed := len(stack) != 1 || stack[0].groupDepth != 0 || unbalancedGroup
	if hasUnclosed && (len(ops) > 0 || strings.Contains(cmd, "&&") || strings.Contains(cmd, "||")) {
		return nil, nil, true, fmt.Errorf("UNSUPPORTED_POWERSHELL5_SYNTAX: unclosed quote, here-string, block comment, or group boundary")
	}
	if len(ops) == 0 {
		return nil, nil, false, nil
	}
	tail := strings.TrimSpace(string(runes[segStart:]))
	if tail == "" {
		return nil, nil, true, fmt.Errorf("trailing conditional operator %q missing right-hand command", ops[len(ops)-1])
	}
	segments = append(segments, tail)
	return segments, ops, true, nil
}

// unwrapSinglePowerShellWrapper unwraps a redundant outer `powershell -Command "..."` ONLY when
// the entire command is a single quoted literal with zero trailing unquoted operators/pipes.
func unwrapSinglePowerShellWrapper(cmdStr string) string {
	trimmed := strings.TrimSpace(cmdStr)
	lowerTrimmed := strings.ToLower(trimmed)
	if strings.Contains(lowerTrimmed, " -file ") {
		return cmdStr
	}
	prefixFound := ""
	for _, p := range []string{
		"powershell -noprofile -command ",
		"powershell -command ",
		"powershell -c ",
	} {
		if strings.HasPrefix(lowerTrimmed, p) {
			prefixFound = p
			break
		}
	}
	if prefixFound == "" {
		return cmdStr
	}
	rest := strings.TrimSpace(trimmed[len(prefixFound):])
	if len(rest) < 2 {
		return cmdStr
	}
	quote := rest[0]
	if quote != '"' && quote != '\'' {
		return cmdStr
	}
	// Verify the opening quote matches the final character and never closes earlier at top level.
	runes := []rune(rest)
	closedAt := -1
	for i := 1; i < len(runes); i++ {
		if quote == '\'' {
			if runes[i] == '\'' {
				if i+1 < len(runes) && runes[i+1] == '\'' {
					i++
					continue
				}
				closedAt = i
				break
			}
		} else {
			if runes[i] == '`' && i+1 < len(runes) {
				i++
				continue
			}
			if runes[i] == '"' {
				closedAt = i
				break
			}
		}
	}
	if closedAt != len(runes)-1 {
		return cmdStr
	}
	inner := strings.TrimSpace(string(runes[1:closedAt]))
	if inner == "" {
		return cmdStr
	}
	return inner
}

func compilePowerShell5Script(cmdStr string) (string, error) {
	utf8Preamble := "$ProgressPreference = 'SilentlyContinue'\n[Console]::InputEncoding = [Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)\n$OutputEncoding = [System.Text.UTF8Encoding]::new($false)\n"
	segments, ops, hasChain, err := lexTopLevelConditionalChain(cmdStr)
	if err != nil {
		return "", err
	}
	if !hasChain {
		var b strings.Builder
		b.WriteString(utf8Preamble)
		b.WriteString("$global:LASTEXITCODE = 0\n")
		b.WriteString(bufferPowerShellSelectFirst(cmdStr))
		b.WriteString("\n$__ttg_q = $?\n$__ttg_ec = $LASTEXITCODE\n")
		b.WriteString("if (-not $__ttg_q) { if ($null -ne $__ttg_ec -and $__ttg_ec -ne 0) { exit $__ttg_ec }; exit 1 }\n")
		b.WriteString("if ($null -ne $__ttg_ec -and $__ttg_ec -ne 0) { exit $__ttg_ec }\n")
		return b.String(), nil
	}

	writeSegmentExec := func(b *strings.Builder, seg string) {
		b.WriteString("try {\n  $global:LASTEXITCODE = 0\n  ")
		b.WriteString(bufferPowerShellSelectFirst(seg))
		b.WriteString("\n  $__ttg_q = $?\n  $__ttg_ec = $LASTEXITCODE\n")
		b.WriteString("  if ((-not $__ttg_q) -and ($null -eq $__ttg_ec -or $__ttg_ec -eq 0)) { $__ttg_ec = 1 }\n")
		b.WriteString("  $__ttg_ok = $__ttg_q -and ($null -eq $__ttg_ec -or $__ttg_ec -eq 0)\n")
		b.WriteString("} catch {\n  $__ttg_ok = $false\n  if ($null -eq $LASTEXITCODE -or $LASTEXITCODE -eq 0) { $__ttg_ec = 1 } else { $__ttg_ec = $LASTEXITCODE }\n  Write-Error $_ -ErrorAction Continue\n}\n")
	}

	var b strings.Builder
	b.WriteString(utf8Preamble)
	b.WriteString("$__ttg_ec = 0\n$__ttg_ok = $true\n")
	writeSegmentExec(&b, segments[0])
	for idx, op := range ops {
		seg := segments[idx+1]
		if op == "&&" {
			b.WriteString("if ($__ttg_ok) {\n")
			writeSegmentExec(&b, seg)
			b.WriteString("}\n")
		} else if op == "||" {
			b.WriteString("if (-not $__ttg_ok) {\n")
			writeSegmentExec(&b, seg)
			b.WriteString("}\n")
		}
	}
	b.WriteString("if (-not $__ttg_ok) { if ($null -ne $__ttg_ec -and $__ttg_ec -ne 0) { exit $__ttg_ec }; exit 1 }\n")
	return b.String(), nil
}

func encodePowerShellUTF16LEBase64(script string) string {
	u16 := utf16.Encode([]rune(script))
	buf := make([]byte, len(u16)*2)
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(buf[i*2:], v)
	}
	return base64.StdEncoding.EncodeToString(buf)
}

func hasNonASCIIBytes(data []byte) bool {
	for _, b := range data {
		if b >= 0x80 {
			return true
		}
	}
	return false
}

type fileStamp struct {
	size    int64
	modNano int64
	hash    string
}

func shouldSkipSideEffectDir(dirPath string, d fs.DirEntry) bool {
	name := strings.ToLower(d.Name())
	switch name {
	case ".git", "node_modules", "vendor", "__pycache__", "venv", ".venv", "dist", ".idea", ".vscode":
		return true
	}
	slash := strings.ToLower(filepath.ToSlash(dirPath))
	if strings.HasSuffix(slash, "/.ttgide/sessions") ||
		strings.HasSuffix(slash, "/.ttgide/checkpoints") ||
		strings.HasSuffix(slash, "/.ttgide/command-output") ||
		strings.HasSuffix(slash, "/.ttgide/sandboxes") ||
		strings.HasSuffix(slash, "/.ttgide/assistant/workspace/attachments") {
		return true
	}
	return false
}

func snapshotCommandSideEffectRoots(roots ...string) map[string]fileStamp {
	snap := make(map[string]fileStamp)
	const maxFiles = 4000
	count := 0
	seenRoots := make(map[string]bool)
	for _, rawRoot := range roots {
		if strings.TrimSpace(rawRoot) == "" {
			continue
		}
		canonR := capabilities.CanonicalFileTarget(rawRoot)
		if seenRoots[canonR] {
			continue
		}
		seenRoots[canonR] = true
		_ = filepath.WalkDir(rawRoot, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if p != rawRoot && shouldSkipSideEffectDir(p, d) {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			baseLower := strings.ToLower(d.Name())
			if strings.HasPrefix(baseLower, ".executed-ops") || strings.HasPrefix(baseLower, ".ertb") || strings.HasSuffix(baseLower, ".lock") {
				return nil
			}
			if count >= maxFiles {
				return filepath.SkipAll
			}
			info, statErr := d.Info()
			if statErr != nil || !info.Mode().IsRegular() {
				return nil
			}
			count++
			st := fileStamp{size: info.Size(), modNano: info.ModTime().UnixNano()}
			if info.Size() <= 256*1024 && count <= 500 {
				if ver, vErr := capabilities.FileVersion(p); vErr == nil {
					st.hash = ver
				}
			}
			snap[capabilities.CanonicalFileTarget(p)] = st
			return nil
		})
	}
	return snap
}

func diffCommandSideEffectRoots(before map[string]fileStamp, roots ...string) map[string]string {
	changed := make(map[string]string)
	const maxFiles = 4000
	count := 0
	seenRoots := make(map[string]bool)
	for _, rawRoot := range roots {
		if strings.TrimSpace(rawRoot) == "" {
			continue
		}
		canonR := capabilities.CanonicalFileTarget(rawRoot)
		if seenRoots[canonR] {
			continue
		}
		seenRoots[canonR] = true
		_ = filepath.WalkDir(rawRoot, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if p != rawRoot && shouldSkipSideEffectDir(p, d) {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			baseLower := strings.ToLower(d.Name())
			if strings.HasPrefix(baseLower, ".executed-ops") || strings.HasPrefix(baseLower, ".ertb") || strings.HasSuffix(baseLower, ".lock") {
				return nil
			}
			if count >= maxFiles {
				return filepath.SkipAll
			}
			info, statErr := d.Info()
			if statErr != nil || !info.Mode().IsRegular() {
				return nil
			}
			count++
			canonP := capabilities.CanonicalFileTarget(p)
			prev, existed := before[canonP]
			if !existed {
				if ver, vErr := capabilities.FileVersion(p); vErr == nil && ver != "MISSING" {
					changed[p] = ver
				}
				return nil
			}
			if prev.size != info.Size() || prev.modNano != info.ModTime().UnixNano() || prev.hash != "" {
				ver, vErr := capabilities.FileVersion(p)
				if vErr == nil && ver != "MISSING" {
					if prev.hash != "" {
						if !strings.EqualFold(prev.hash, ver) {
							changed[p] = ver
						}
					} else if prev.size != info.Size() || prev.modNano != info.ModTime().UnixNano() {
						changed[p] = ver
					}
				}
			}
			return nil
		})
	}
	return changed
}

// RegisterRunCommandTool dang ky rieng cong cu run_command
// [RegisterRunCommandTool] Tác dụng: Đăng ký năng lực / công cụ run lệnh thực thi công cụ (Tool Call) | Gọi tới: m.Register, isBroadProcessTermination, bufferPowerShellSelectFirst, fsTools.ResolvePath, os.Stat, info.IsDir, ctx.Err, reserveTaskSlot, context.WithCancel, newTaskID, newTaskOutputCapture, cancel, releaseTaskSlot, exec.LookPath, exec.CommandContext, environmentWithDefault, capabilities.HideWindow, cmd.StdinPipe, outputCapture.Finalize, cmd.Start, stdinPipe.Close, addTask, truncateOutput, taskOutputNotice, killTaskProcess, m.RegisterAlias.
func RegisterRunCommandTool(m *capabilities.Manager, workspaceRoot string) {

	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:         "run_command",
			Description:  "Execute a shell command OR run a .py/.js/.mjs/.cjs/.ps1 script directly via script_path + script_args (no shell escaping needed). Scripts in Assistant scratch (.ttgide/assistant/workspace) resolve automatically; large output spills to .ttgide/command-output. On Windows, Node, Python, and npm version-only queries run as separate AppContainer probes, including semicolon-separated version queries. npm reports the version from its installation manifest. When project_write is disabled on Windows, other child processes run under a Low Mandatory Integrity Level token (S-1-16-4096) with an isolated temp directory; if OS-level isolation cannot be established, execution fails closed before starting.",
			Category:     "terminal",
			RequiresAuth: true,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command":         map[string]any{"type": "string", "description": "Shell command to execute (optional when script_path is provided)."},
					"script_path":     map[string]any{"type": "string", "description": "Optional path/filename of a .py, .js, .mjs, .cjs, or .ps1 script in the project or scratch workspace to run directly without shell escaping."},
					"script_args":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional argv arguments passed directly to script_path without shell quoting."},
					"interpreter":     map[string]any{"type": "string", "description": "Optional interpreter override (python, node, powershell) when using script_path."},
					"shell":           map[string]any{"type": "string", "description": "Optional shell override (powershell, pwsh, cmd, sh, bash). Windows defaults to PowerShell when available. Use an executable name such as curl.exe for native CLI arguments when a PowerShell alias shadows the command, or use the cmdlet’s own syntax."},
					"wait_ms":         map[string]any{"type": "integer", "minimum": 1, "maximum": 120000, "description": "How long to wait before returning a background task ID. Defaults to 35 seconds, or up to 120 seconds for long commands."},
					"cwd":             map[string]any{"type": "string", "description": "Use an existing workspace-relative directory or . for the root. project is a standalone alias, not a prefix. scratch requires provisioned scratch storage."},
					"venv":            map[string]any{"type": "string", "description": "Optional workspace-relative virtualenv for offline Python execution. Its dependencies are staged read-only."},
					"interactive_pty": map[string]any{"type": "boolean", "description": "Windows Trusted Developer only. Set command to powershell, then use manage_task pty_input, logs, status or kill with the returned task ID."},
					"code_navigation": map[string]any{"type": "object", "description": "Trusted Developer only. Navigate Go, Python, JS, JSX, TS and TSX across files. Inspect combines definition, references and hover. Positions are 1-based UTF-16. Omit command, shell and script_path.",
						"properties": map[string]any{
							"action": map[string]any{"type": "string", "enum": []string{"definition", "references", "implementation", "hover", "inspect", "document_symbols"}},
							"path":   map[string]any{"type": "string"},
							"line":   map[string]any{"type": "integer", "minimum": 1},
							"column": map[string]any{"type": "integer", "minimum": 1},
						}, "required": []string{"action", "path"}, "additionalProperties": false,
					},
					"go_lsp": map[string]any{"type": "object", "description": "Trusted Developer only. Query installed gopls for Go definition or references across files. Omit command, shell and script_path.",
						"properties": map[string]any{
							"action": map[string]any{"type": "string", "enum": []string{"definition", "references"}},
							"path":   map[string]any{"type": "string"},
							"line":   map[string]any{"type": "integer", "minimum": 1},
							"column": map[string]any{"type": "integer", "minimum": 1},
						}, "required": []string{"action", "path", "line", "column"}, "additionalProperties": false,
					},
				},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (_ string, runErr error) {
			launchPassed := false
			defer func() {
				if runErr != nil && !launchPassed {
					recordTerminalLaunchRefusal(ctx)
				}
			}()
			developerGrant, trustedDeveloper := capabilities.DeveloperExecutionFor(ctx, workspaceRoot)
			if trustedDeveloper && (!capabilities.DeveloperCommandAdmitted(ctx) || developerGrant.Life.Err() != nil) {
				return "", fmt.Errorf("Trusted Developer command requires active workspace write and command permissions")
			}
			scratchDir, _ := args["_scratch_dir"].(string)
			assistantSandboxOnly, _ := args["_assistant_sandbox_only"].(bool)
			scriptPathArg, _ := args["script_path"].(string)
			scriptPathArg = strings.TrimSpace(scriptPathArg)
			scriptArgs := extractStringSliceArg(args, "script_args", "args")
			interpArg, _ := args["interpreter"].(string)
			shellArg, _ := args["shell"].(string)

			cmdStr, _ := args["command"].(string)
			lspQuery, legacyLSP := args["go_lsp"].(map[string]any)
			navigation, useNavigation := args["code_navigation"].(map[string]any)
			useLSP := legacyLSP || useNavigation
			interactivePTY, _ := args["interactive_pty"].(bool)
			if useLSP {
				if !trustedDeveloper {
					return "", fmt.Errorf("EXECUTION_BOUNDARY_BLOCKED: code navigation requires an active Trusted Developer grant")
				}
				if legacyLSP && useNavigation || cmdStr != "" || interactivePTY || scriptPathArg != "" || strings.TrimSpace(shellArg) != "" {
					return "", fmt.Errorf("choose one navigation adapter, without shell, interactive_pty, command or script_path")
				}
				cmdStr = "gopls"
			}
			if interactivePTY {
				if !trustedDeveloper {
					return "", fmt.Errorf("EXECUTION_BOUNDARY_BLOCKED: agent PTY requires an active Trusted Developer grant")
				}
				if runtime.GOOS != "windows" || !strings.EqualFold(strings.TrimSpace(cmdStr), "powershell") ||
					scriptPathArg != "" || strings.TrimSpace(shellArg) != "" {
					return "", fmt.Errorf("agent PTY requires Windows and command powershell, without script_path or shell")
				}
			}
			if cmdStr == "" {
				for _, k := range []string{"CommandLine", "commandLine", "cmd", "command_line", "script"} {
					if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
						cmdStr = v
						args["command"] = v
						break
					}
				}
			}
			if strings.TrimSpace(cmdStr) == "" && scriptPathArg == "" {
				return "", fmt.Errorf("thieu tham so 'command' hoac 'script_path'")
			}

			// Kiem tra an toan lenh
			lowerCmd := strings.ToLower(cmdStr)
			for _, pattern := range forbiddenCommands {
				if strings.Contains(lowerCmd, strings.ToLower(pattern)) {
					return "", fmt.Errorf("LENH BI CHAN: Phat hien lenh nguy hiem chua pattern '%s'", pattern)
				}
			}
			if isBroadProcessTermination(cmdStr) {
				return "", fmt.Errorf("agent-wide process termination is blocked; use manage_task with an explicit task_id")
			}

			// Agent-managed tasks must be controlled through manage_task so one shell
			// command cannot silently terminate unrelated work in other sessions.
			if strings.Contains(lowerCmd, "taskkill") && (strings.Contains(lowerCmd, "cmd") || strings.Contains(lowerCmd, "powershell")) {
				if sessionID, _ := args["_session_id"].(string); sessionID != "" {
					return "", fmt.Errorf("agent shell taskkill is blocked; use manage_task with an explicit task_id to stop an IDE task")
				}
			}

			if runtime.GOOS == "windows" && strings.TrimSpace(shellArg) == "" && scriptPathArg == "" {
				cmdStr = unwrapSinglePowerShellWrapper(cmdStr)
			}

			waitMs := 35000
			if useLSP {
				waitMs = 8000
			}
			lowerCmdStr := strings.ToLower(cmdStr)
			if strings.Contains(lowerCmdStr, "pip install") || strings.Contains(lowerCmdStr, "npm install") ||
				strings.Contains(lowerCmdStr, "npm i") || strings.Contains(lowerCmdStr, "yarn") ||
				strings.Contains(lowerCmdStr, "go get") || strings.Contains(lowerCmdStr, "git clone") ||
				strings.Contains(lowerCmdStr, "pip ") || strings.Contains(lowerCmdStr, "build") ||
				strings.Contains(lowerCmdStr, "test") || strings.Contains(lowerCmdStr, "tsc") ||
				strings.Contains(lowerCmdStr, "compile") {
				waitMs = 120000
			}
			if w, ok := args["wait_ms"].(float64); ok && w > 0 {
				if w > 120000 {
					waitMs = 120000
				} else {
					waitMs = int(w)
				}
			}
			if interactivePTY {
				waitMs = 100
			}

			targetCwd := workspaceRoot
			if assistantSandboxOnly && strings.TrimSpace(scratchDir) != "" {
				if resolvedScratch, err := fsTools.ResolvePath(workspaceRoot, scratchDir); err == nil {
					if info, sErr := os.Stat(resolvedScratch); sErr == nil && info.IsDir() {
						targetCwd = resolvedScratch
					}
				}
			}
			if cwdArg, ok := args["cwd"].(string); ok && strings.TrimSpace(cwdArg) != "" {
				trimmedCwd := strings.TrimSpace(cwdArg)
				switch strings.ToLower(trimmedCwd) {
				case "scratch", "@scratch", "$scratch":
					if scratchDir != "" {
						trimmedCwd = scratchDir
					}
				case "project", "@project", "workspace":
					trimmedCwd = workspaceRoot
				}
				resolved, err := fsTools.ResolvePath(workspaceRoot, trimmedCwd)
				if err != nil {
					return "", fmt.Errorf("command working directory must stay inside the workspace: %w", err)
				}
				info, err := os.Stat(resolved)
				if err != nil {
					return "", fmt.Errorf("cannot use command working directory %q: %w. List the workspace root and retry with an existing relative path. Do not invent project/ or scratch/ prefixes", cwdArg, err)
				}
				if !info.IsDir() {
					return "", fmt.Errorf("command working directory %q is not a directory", cwdArg)
				}
				targetCwd = resolved
			}
			managedArgv, managedEnv, managedRoot, typedProcess := capabilities.ManagedProcessFromContext(ctx)
			if runtime.GOOS == "windows" && !typedProcess && scriptPathArg == "" && !trustedDeveloper {
				shell := strings.ToLower(strings.TrimSpace(shellArg))
				if shell == "" || shell == "powershell" || shell == "pwsh" {
					if probes := parseToolchainVersionCommands(cmdStr); len(probes) != 0 {
						return runToolchainVersions(ctx, workspaceRoot, cmdStr, probes, time.Duration(waitMs)*time.Millisecond, func() {
							launchPassed = true
						})
					}
				}
			}

			var directArgv []string
			var ps1UTF8Env map[string]string
			if useLSP {
				var err error
				if useNavigation {
					directArgv, err = codeNavigationArgs(workspaceRoot, navigation, args)
					cmdStr = "code_navigation"
				} else {
					directArgv, err = goLanguageServerArgs(workspaceRoot, lspQuery, args)
					if err == nil {
						cmdStr = "gopls " + strings.Join(directArgv[1:], " ")
					}
				}
				if err != nil {
					return "", err
				}
				if typedProcess {
					return "", fmt.Errorf("host-pinned processes cannot use code navigation")
				}
			} else if scriptPathArg != "" {
				resolvedScript, err := resolveAuthorizedScriptPath(workspaceRoot, targetCwd, scratchDir, scriptPathArg)
				if err != nil {
					return "", err
				}
				argv, err := buildDirectScriptArgv(interpArg, resolvedScript, scriptArgs)
				if err != nil {
					return "", err
				}
				directArgv = argv
				if cmdStr == "" {
					cmdStr = strings.Join(argv, " ")
				}
			} else if cmdStr != "" && strings.TrimSpace(shellArg) == "" {
				directArgv, cmdStr = resolveDirectOrScratchCommand(cmdStr, workspaceRoot, targetCwd, scratchDir)
			}

			// Windows PowerShell 5.1 defaults stdout to the legacy OEM/ANSI code page unless [Console]::OutputEncoding is UTF-8,
			// and reads BOM-less .ps1 files using ANSI instead of UTF-8. Wrap .ps1 execution so both BOM and BOM-less UTF-8
			// scripts decode cleanly, emit UTF-8 output without CLIXML progress noise, and forward script_args intact.
			if runtime.GOOS == "windows" && len(directArgv) >= 7 && strings.EqualFold(strings.TrimSuffix(filepath.Base(directArgv[0]), ".exe"), "powershell") && strings.EqualFold(directArgv[5], "-File") {
				ps1Path := directArgv[6]
				if rawPS1, rErr := os.ReadFile(ps1Path); rErr == nil && len(rawPS1) > 0 && utf8.Valid(rawPS1) {
					hasBOM := len(rawPS1) >= 3 && rawPS1[0] == 0xEF && rawPS1[1] == 0xBB && rawPS1[2] == 0xBF
					srcText := string(rawPS1)
					argsJSON, _ := json.Marshal(directArgv[7:])
					invokeLine := "& $env:__TTG_PS1_FILE @__ttg_args\n"
					if !hasBOM && hasNonASCIIBytes(rawPS1) && !strings.Contains(srcText, "$PSScriptRoot") && !strings.Contains(srcText, "$MyInvocation") {
						invokeLine = "$__ttg_sb = [scriptblock]::Create([System.IO.File]::ReadAllText($env:__TTG_PS1_FILE, [System.Text.Encoding]::UTF8))\n& $__ttg_sb @__ttg_args\n"
					}
					bootstrap := "$ProgressPreference = 'SilentlyContinue'\n" +
						"[Console]::InputEncoding = [Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)\n" +
						"$OutputEncoding = [System.Text.UTF8Encoding]::new($false)\n" +
						"$global:LASTEXITCODE = 0\n" +
						"$__ttg_args = @()\n" +
						"if ($env:__TTG_PS1_ARGS_JSON -and $env:__TTG_PS1_ARGS_JSON -ne '[]' -and $env:__TTG_PS1_ARGS_JSON -ne 'null') { $__ttg_args = @(ConvertFrom-Json $env:__TTG_PS1_ARGS_JSON) }\n" +
						invokeLine +
						"$__ttg_q = $?\n$__ttg_ec = $LASTEXITCODE\n" +
						"if (-not $__ttg_q) { if ($null -ne $__ttg_ec -and $__ttg_ec -ne 0) { exit $__ttg_ec }; exit 1 }\n" +
						"if ($null -ne $__ttg_ec -and $__ttg_ec -ne 0) { exit $__ttg_ec }\n"
					encoded := encodePowerShellUTF16LEBase64(bootstrap)
					directArgv = []string{directArgv[0], "-NoProfile", "-NonInteractive", "-InputFormat", "None", "-OutputFormat", "Text", "-ExecutionPolicy", "Bypass", "-EncodedCommand", encoded}
					ps1UTF8Env = map[string]string{
						"__TTG_PS1_FILE":      ps1Path,
						"__TTG_PS1_ARGS_JSON": string(argsJSON),
					}
				}
			}

			explicitVenv, _ := args["venv"].(string)
			_, projectReadOnly := capabilities.ReadOnlyProjectBoundaryFromContext(ctx)
			strictBoundaryPolicy := capabilities.IsStrictExecutionBoundaryEnforced(ctx) || strings.TrimSpace(os.Getenv("TTG_LIVE_CANARY")) == "1"
			var pythonSandbox bool
			var pythonVenv string
			if runtime.GOOS == "windows" && !typedProcess && !trustedDeveloper && strings.TrimSpace(shellArg) == "" && (strictBoundaryPolicy || projectReadOnly || explicitVenv != "") {
				candidate := directArgv
				if len(candidate) == 0 {
					tokens, hasMeta := splitCommandTokens(cmdStr)
					if !hasMeta {
						candidate = tokens
					}
				}
				if len(candidate) > 0 && (strings.EqualFold(candidate[0], "python") || strings.EqualFold(candidate[0], "python.exe") || strings.EqualFold(candidate[0], "python3")) {
					pythonSandbox = true
					var policyErr error
					pythonVenv, policyErr = resolveOfflinePythonVenv(workspaceRoot, targetCwd, explicitVenv)
					if policyErr == nil {
						var exe string
						exe, policyErr = exec.LookPath(candidate[0])
						if policyErr == nil {
							directArgv = append([]string{exe}, candidate[1:]...)
						}
					}
					if policyErr != nil {
						return "", fmt.Errorf("EXECUTION_BOUNDARY_BLOCKED: Python resource selection: %w", policyErr)
					}
				}
			}
			if explicitVenv != "" && !pythonSandbox {
				return "", fmt.Errorf("EXECUTION_BOUNDARY_BLOCKED: venv requires a direct Python invocation")
			}

			var selectedShell terminalShellSpec
			var compiledPS5Script string
			hermeticGoTest := false
			goBoundaryReason := ""
			nodeTest := false
			if runtime.GOOS == "windows" && !typedProcess && !trustedDeveloper && strings.TrimSpace(scriptPathArg) == "" && strings.TrimSpace(shellArg) == "" {
				fields := strings.Fields(cmdStr)
				nodeTest = len(fields) == 2 && (strings.EqualFold(fields[0], "node") || strings.EqualFold(fields[0], "node.exe")) && fields[1] == "--test"
				if goArgs, okGo := parseHermeticGoTestArgv(cmdStr); okGo {
					if pureOK, reason := verifyHermeticPureGoTestModule(targetCwd); pureOK {
						if goExe, lookErr := exec.LookPath("go"); lookErr == nil && strings.TrimSpace(goExe) != "" {
							directArgv = append([]string{goExe}, goArgs[1:]...)
							hermeticGoTest = true
						} else {
							goBoundaryReason = "GO_TOOLCHAIN_UNAVAILABLE"
						}
					} else {
						goBoundaryReason = reason
					}
				}
			}
			// Under strict canary execution policy, reject any command that lacks a
			// host-verified hermetic boundary BEFORE spawning any child OS process.
			// Never whitelist command names (e.g., git status/diff) as safe, and never
			// treat Low-MIC or Job Object alone as proof of blocked external effects.
			hermeticHostExperiment, candidateExperimentHermetic, expBoundaryReason := isHermeticHostExperimentProcess(ctx, typedProcess, managedArgv, managedEnv, managedRoot)
			if nodeTest {
				nodeExe, err := nodeTestInterpreter()
				if err != nil {
					return "", fmt.Errorf("locate Node test interpreter: %w", err)
				}
				directArgv = []string{nodeExe, "--test"}
			}
			if strictBoundaryPolicy && !trustedDeveloper && !hermeticGoTest && !hermeticHostExperiment && !nodeTest && !pythonSandbox {
				detail := ""
				if goBoundaryReason != "" {
					detail = " (" + goBoundaryReason + ")"
				} else if typedProcess && expBoundaryReason != "" {
					detail = " (" + expBoundaryReason + ")"
				}
				return "", fmt.Errorf("EXECUTION_BOUNDARY_BLOCKED%s: command rejected before process launch because it lacks a host-verified hermetic execution boundary under strict execution policy; use workspace inspection tools (read_file, list_dir, find_files, grep_search) to inspect source files or run a verified hermetic test command", detail)
			}
			if !typedProcess && len(directArgv) == 0 {
				var shellErr error
				selectedShell, shellErr = resolveTerminalShell(shellArg)
				if shellErr != nil {
					return "", shellErr
				}
				if selectedShell.Kind == "powershell5" {
					var compErr error
					compiledPS5Script, compErr = compilePowerShell5Script(cmdStr)
					if compErr != nil {
						return "", compErr
					}
				}
			}

			if err := ctx.Err(); err != nil {
				return "", err
			}
			releaseWorkspace := func() {}
			if typedProcess && capabilities.CanonicalFileTarget(targetCwd) != managedRoot {
				return "", fmt.Errorf("managed process working directory differs from pinned root")
			}
			if !capabilities.IsNativeUserAction(ctx) || typedProcess {
				var err error
				releaseWorkspace, err = capabilities.LockWorkspaceExecution(workspaceRoot)
				if err != nil {
					return "", err
				}
				releaseWorkspace = sync.OnceFunc(releaseWorkspace)
			}
			workspaceHandedOff := false
			defer func() {
				if !workspaceHandedOff {
					releaseWorkspace()
				}
			}()
			releaseTaskSlot, err := reserveTaskSlot()
			if err != nil {
				return "", err
			}
			taskCtx, cancel := context.WithCancel(context.Background())
			var cmd *exec.Cmd
			taskID := newTaskID("task")
			outputCapture, err := newTaskOutputCapture(workspaceRoot, taskID)
			if err != nil {
				cancel()
				releaseTaskSlot()
				return "", err
			}

			baseEnv := environmentWithDefault(os.Environ(), "PYTHONIOENCODING", "utf-8")
			baseEnv = environmentWithDefault(baseEnv, "PYTHONUTF8", "1")
			if useLSP {
				baseEnv = environmentWithOverride(baseEnv, "GOPROXY", "off")
				baseEnv = environmentWithOverride(baseEnv, "GONOPROXY", "none")
				baseEnv = environmentWithOverride(baseEnv, "GOSUMDB", "off")
				baseEnv = environmentWithOverride(baseEnv, "GOTOOLCHAIN", "local")
				baseEnv = environmentWithOverride(baseEnv, "GOFLAGS", "-mod=readonly")
				baseEnv = environmentWithOverride(baseEnv, "GOENV", "off")
				baseEnv = environmentWithOverride(baseEnv, "GOVCS", "*:off")
				baseEnv = navigationEnvironment(baseEnv)
			}
			if hermeticGoTest {
				baseEnv = environmentWithOverride(baseEnv, "CGO_ENABLED", "0")
				baseEnv = environmentWithOverride(baseEnv, "GOPROXY", "off")
				baseEnv = environmentWithOverride(baseEnv, "GOSUMDB", "off")
				baseEnv = environmentWithOverride(baseEnv, "GONOSUMDB", "*")
				baseEnv = environmentWithOverride(baseEnv, "GOTOOLCHAIN", "local")
				baseEnv = environmentWithOverride(baseEnv, "GOFLAGS", "-mod=readonly")
			}
			for k, v := range ps1UTF8Env {
				baseEnv = append(baseEnv, k+"="+v)
			}

			if typedProcess {
				cmd = exec.CommandContext(taskCtx, managedArgv[0], managedArgv[1:]...)
				cmd.Env = managedEnv
			} else if len(directArgv) > 0 {
				cmd = exec.CommandContext(taskCtx, directArgv[0], directArgv[1:]...)
				cmd.Env = baseEnv
			} else {
				switch selectedShell.Kind {
				case "powershell5":
					encoded := encodePowerShellUTF16LEBase64(compiledPS5Script)
					if len(encoded) <= 24000 {
						cmd = exec.CommandContext(taskCtx, selectedShell.Exe, "-NoProfile", "-NonInteractive", "-InputFormat", "None", "-OutputFormat", "Text", "-ExecutionPolicy", "Bypass", "-EncodedCommand", encoded)
					} else {
						cmd = exec.CommandContext(taskCtx, selectedShell.Exe, "-NoProfile", "-NonInteractive", "-InputFormat", "None", "-OutputFormat", "Text", "-ExecutionPolicy", "Bypass", "-Command", compiledPS5Script)
					}
				case "pwsh":
					utf8Preamble := "$ProgressPreference = 'SilentlyContinue'; [Console]::InputEncoding = [Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false); $OutputEncoding = [System.Text.UTF8Encoding]::new($false); "
					encoded := encodePowerShellUTF16LEBase64(utf8Preamble + cmdStr)
					if len(encoded) <= 24000 {
						cmd = exec.CommandContext(taskCtx, selectedShell.Exe, "-NoProfile", "-NonInteractive", "-InputFormat", "None", "-OutputFormat", "Text", "-EncodedCommand", encoded)
					} else {
						cmd = exec.CommandContext(taskCtx, selectedShell.Exe, "-NoProfile", "-NonInteractive", "-InputFormat", "None", "-OutputFormat", "Text", "-Command", utf8Preamble+cmdStr)
					}
				case "cmd":
					// chcp 65001 >nul enables UTF-8 output on Windows cmd.exe before running the conditional chain.
					cmd = buildWindowsCmdExeCommand(taskCtx, selectedShell.Exe, "chcp 65001 >nul & "+cmdStr)
				default:
					cmd = exec.CommandContext(taskCtx, selectedShell.Exe, "-c", cmdStr)
				}
				cmd.Env = baseEnv
			}

			cmd.Dir = targetCwd
			cmd.Stdout = outputCapture
			cmd.Stderr = outputCapture

			capabilities.HideWindow(cmd)

			lowMICCleanup := func() {}
			enforcedLowMIC := false
			var lowMICWait func() (int, error)
			var stdinPipe io.WriteCloser
			var pty *UserPTY

			var beforeFilesSnap map[string]fileStamp
			if !nodeTest && !pythonSandbox {
				beforeFilesSnap = snapshotCommandSideEffectRoots(targetCwd, scratchDir)
			}
			boundaryEv := &capabilities.ExecutionBoundaryEvidence{
				Enforced:               false,
				Kind:                   "unconstrained_host_process",
				DirectArgv:             typedProcess || len(directArgv) > 0,
				ExternalEffectsBlocked: false,
			}
			if hermeticHostExperiment && !candidateExperimentHermetic {
				// Host-owned fixture setup (git init/worktree, go version/env) — never certified as hermetic candidate execution.
				boundaryEv.Kind = "host_fixture_toolchain_setup"
			}

			if trustedDeveloper {
				stop := context.AfterFunc(developerGrant.Life, cancel)
				if developerGrant.Life.Err() != nil {
					cancel()
				}
				var inPipe io.WriteCloser
				var waitFn func() (int, error)
				var cleanup func()
				var err error
				if interactivePTY {
					pty, waitFn, err = startManagedPTY(taskCtx, targetCwd, outputCapture)
					cleanup = func() {}
				} else {
					inPipe, waitFn, cleanup, err = startTrustedDeveloperProcess(taskCtx, cmd, outputCapture)
				}
				if err != nil {
					stop()
					cancel()
					releaseTaskSlot()
					_, _, _, _ = outputCapture.Finalize(workspaceRoot)
					return "", fmt.Errorf("start Trusted Developer job: %w", err)
				}
				launchPassed = true
				stdinPipe, lowMICWait = inPipe, waitFn
				lowMICCleanup = func() { stop(); cleanup() }
				boundaryEv = &capabilities.ExecutionBoundaryEvidence{Kind: capabilities.DeveloperProcessBoundary, JobObjectIsolated: true}
			} else if nodeTest || pythonSandbox {
				kind := capabilities.NodeTestBoundary
				start := startNodeTestSandbox
				if pythonSandbox {
					kind = "windows_lpac_offline_python"
					start = func(ctx, taskCtx context.Context, cmd *exec.Cmd, output io.Writer, root string) (io.WriteCloser, func() (int, error), func(), error) {
						return startPythonSandbox(ctx, taskCtx, cmd, output, root, pythonVenv)
					}
				}
				inPipe, waitFn, cleanup, err := start(ctx, taskCtx, cmd, outputCapture, workspaceRoot)
				if err != nil {
					cancel()
					releaseTaskSlot()
					_, _, _, _ = outputCapture.Finalize(workspaceRoot)
					return "", fmt.Errorf("TERMINAL_ISOLATION_UNSUPPORTED: offline sandbox: %w", err)
				}
				launchPassed = true
				stdinPipe, lowMICWait, lowMICCleanup = inPipe, waitFn, cleanup
				boundaryEv = &capabilities.ExecutionBoundaryEvidence{
					Enforced: true, Kind: kind, DirectArgv: true, LowIntegrityToken: true,
					JobObjectIsolated: true, SanitizedEnv: true, ExternalEffectsBlocked: true, WorkspaceWritesBlocked: true,
				}
			} else if roBoundary, active := capabilities.ReadOnlyProjectBoundaryFromContext(ctx); active {
				// Pure-Go verified hermeticGoTest needs zero scratch write access; drop AllowedScratchDir
				// so Assistant and Vibe share identical hermetic isolation (tighter security, closes FI_01/FI_14).
				effectiveScratch := roBoundary.AllowedScratchDir
				effectiveOutFile := roBoundary.AllowedOutputFile
				if hermeticGoTest {
					effectiveScratch = ""
					effectiveOutFile = ""
				}
				inPipe, waitFn, cFn, isoErr := startReadOnlyProjectProcess(taskCtx, cmd, outputCapture, roBoundary.ProjectRoot, effectiveScratch, effectiveOutFile)
				if isoErr != nil {
					cancel()
					releaseTaskSlot()
					_, _, _, _ = outputCapture.Finalize(workspaceRoot)
					return "", isoErr
				}
				launchPassed = true
				stdinPipe = inPipe
				lowMICWait = waitFn
				lowMICCleanup = cFn
				enforcedLowMIC = true
				hermeticNoScratch := hermeticGoTest && strings.TrimSpace(effectiveScratch) == ""
				expHermetic := candidateExperimentHermetic && strings.TrimSpace(effectiveScratch) == ""
				kind := "windows_low_integrity_readonly_project"
				if expHermetic {
					kind = "windows_low_integrity_hermetic_go_experiment"
				} else if hermeticNoScratch {
					kind = "windows_low_integrity_hermetic_go_test"
				}
				fullyHermetic := hermeticNoScratch || expHermetic
				boundaryEv = &capabilities.ExecutionBoundaryEvidence{
					Enforced:                 true,
					Kind:                     kind,
					DirectArgv:               typedProcess || len(directArgv) > 0,
					LowIntegrityToken:        true,
					JobObjectIsolated:        true,
					SanitizedEnv:             true,
					HermeticOfflineToolchain: fullyHermetic,
					PureGoImportClosure:      fullyHermetic,
					ExternalEffectsBlocked:   fullyHermetic,
				}
			} else if hermeticGoTest {
				inPipe, waitFn, cFn, isoErr := startReadOnlyProjectProcess(taskCtx, cmd, outputCapture, targetCwd, "")
				if isoErr == nil {
					launchPassed = true
					stdinPipe = inPipe
					lowMICWait = waitFn
					lowMICCleanup = cFn
					enforcedLowMIC = true
					boundaryEv = &capabilities.ExecutionBoundaryEvidence{
						Enforced:                 true,
						Kind:                     "windows_low_integrity_hermetic_go_test",
						DirectArgv:               true,
						LowIntegrityToken:        true,
						JobObjectIsolated:        true,
						SanitizedEnv:             true,
						HermeticOfflineToolchain: true,
						PureGoImportClosure:      true,
						ExternalEffectsBlocked:   true,
					}
				} else {
					cancel()
					releaseTaskSlot()
					_, _, _, _ = outputCapture.Finalize(workspaceRoot)
					return "", fmt.Errorf("TERMINAL_ISOLATION_UNSUPPORTED: Go test sandbox: %w", isoErr)
				}
			} else {
				var pErr error
				stdinPipe, pErr = cmd.StdinPipe()
				if pErr != nil {
					cancel()
					releaseTaskSlot()
					_, _, _, _ = outputCapture.Finalize(workspaceRoot)
					return "", fmt.Errorf("khoi tao stdin pipe that bai: %w", pErr)
				}
				launchPassed = true // Treat a failed host start as uncertain unless the launcher can attest to refusal.
				if err := cmd.Start(); err != nil {
					cancel()
					_ = stdinPipe.Close()
					releaseTaskSlot()
					_, _, _, _ = outputCapture.Finalize(workspaceRoot)
					return "", fmt.Errorf("khoi dong lenh that bai: %w", err)
				}
			}

			sessionID, _ := args["_session_id"].(string)
			bgTask := &BackgroundTask{
				ID:        taskID,
				SessionID: sessionID,
				Command:   cmdStr,
				StartTime: time.Now(),
				Cmd:       cmd,
				Buffer:    outputCapture.buffer,
				Stdin:     stdinPipe,
				pty:       pty,
				workspace: workspaceRoot,
				grantLife: developerGrant.Life,
				cancel:    cancel,
				workDir:   targetCwd,
				boundary:  boundaryEv,
				settled:   make(chan struct{}),
			}
			if capabilities.TaskContractEnabled() {
				bgTask.taskLink = terminalTaskLink(ctx, workspaceRoot, sessionID, taskID)
			}

			addTask(bgTask)
			captureManagedTask(ctx, bgTask)
			var sideEffectFiles map[string]string
			defer func() {
				recordManagedEvidenceWithBoundary(ctx, bgTask, sideEffectFiles)
			}()

			workspaceHandedOff = true
			doneChan := make(chan error, 1)
			go func() {
				releaseAdmission := sync.OnceFunc(func() { lowMICCleanup(); releaseWorkspace(); releaseTaskSlot() })
				defer releaseAdmission()
				var err error
				var lowExitCode int
				if lowMICWait != nil {
					lowExitCode, err = lowMICWait()
				} else {
					err = cmd.Wait()
				}
				spillPath, spillTruncated, outputBytes, captureErr := outputCapture.Finalize(workspaceRoot)
				bgTask.mu.Lock()
				bgTask.Done = true
				bgTask.Err = err
				bgTask.Canceled = taskCtx.Err() != nil
				bgTask.OutputPath = spillPath
				bgTask.OutputTruncated = spillTruncated
				bgTask.OutputBytes = outputBytes
				if captureErr != nil {
					bgTask.OutputCaptureError = captureErr.Error()
				}
				if bgTask.Stdin != nil {
					_ = bgTask.Stdin.Close()
					bgTask.Stdin = nil
				}
				if lowMICWait != nil {
					bgTask.ExitCode = lowExitCode
				} else if cmd.ProcessState != nil {
					bgTask.ExitCode = cmd.ProcessState.ExitCode()
				} else {
					bgTask.ExitCode = -1
				}
				wasBg := bgTask.IsBackgrounded
				bgTask.mu.Unlock()
				globalTaskManager.mu.RLock()
				cb := globalTaskManager.onComplete
				observe := globalTaskManager.onObservation
				globalTaskManager.mu.RUnlock()
				// Process ownership ends before optional observation callbacks.
				// A slow UI/debug consumer must not retain workspace admission.
				releaseAdmission()
				close(bgTask.settled)
				doneChan <- err
				if observe != nil && capabilities.TaskContractEnabled() {
					observe(bgTask.Observation())
				}

				if wasBg && cb != nil {
					cb(bgTask)
				}
			}()

			select {
			case err := <-doneChan:
				if boundaryEv == nil || !boundaryEv.WorkspaceWritesBlocked {
					sideEffectFiles = diffCommandSideEffectRoots(beforeFilesSnap, targetCwd, scratchDir)
				}
				outStr := truncateOutput(outputCapture.String(), 25000)
				outStr += taskOutputNotice(bgTask.OutputPath, bgTask.OutputTruncated)
				if err != nil {
					lowerOut := strings.ToLower(outStr + "\n" + err.Error())
					if enforcedLowMIC && (strings.Contains(lowerOut, "permission denied") ||
						strings.Contains(lowerOut, "access is denied") ||
						strings.Contains(lowerOut, "unauthorizedaccessexception") ||
						strings.Contains(lowerOut, "errno 13") ||
						strings.Contains(lowerOut, "eperm") ||
						strings.Contains(lowerOut, "eacces")) {
						return outStr, fmt.Errorf("[PROJECT_WRITE_PROHIBITED_SIDE_EFFECT] Windows Low-Integrity process boundary blocked write attempt while project_write is disabled (exit code: %d): %w\nDau ra: %s", bgTask.ExitCode, err, outStr)
					}
					return outStr, fmt.Errorf("lenh chay that bai (exit code: %d): %w\nDau ra: %s", bgTask.ExitCode, err, outStr)
				}
				return outStr, nil

			case <-ctx.Done():
				// Give an already finishing managed one-shot process a brief
				// chance to publish its exit and output before killing its job.
				if trustedDeveloper && !interactivePTY {
					timer := time.NewTimer(200 * time.Millisecond)
					select {
					case <-doneChan:
						timer.Stop()
					case <-timer.C:
						cancel()
						<-doneChan
					}
				} else {
					cancel()
					if !trustedDeveloper {
						killTaskProcess(bgTask)
					}
					<-doneChan
				}
				if boundaryEv == nil || !boundaryEv.WorkspaceWritesBlocked {
					sideEffectFiles = diffCommandSideEffectRoots(beforeFilesSnap, targetCwd, scratchDir)
				}
				return truncateOutput(outputCapture.String(), 25000), ctx.Err()

			case <-time.After(time.Duration(waitMs) * time.Millisecond):
				bgTask.mu.Lock()
				bgTask.IsBackgrounded = true
				bgTask.mu.Unlock()
				if trustedDeveloper {
					releaseWorkspace()
				}
				if interactivePTY {
					return fmt.Sprintf("PowerShell PTY started. TaskId: %q. Use manage_task pty_input, logs, status or kill.", taskID), nil
				}
				return fmt.Sprintf("[TIEN TRINH CHAY NGAM] Lenh van dang thuc thi sau %d ms.\nTaskId: \"%s\"\nLenh: %s\nSu dung tool 'manage_task' voi action='status', 'logs', 'send_input' (khi can nhap du lieu) hoac 'kill' de quan ly.", waitMs, taskID, cmdStr), nil
			}
		},
	})

	m.RegisterAlias("execute_command", "run_command")
	m.RegisterAlias("Bash", "run_command")
}

func recordTerminalLaunchRefusal(ctx context.Context) {
	capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{Boundary: &capabilities.ExecutionBoundaryEvidence{
		Enforced: true, Kind: "pre_launch_boundary_refusal", PreLaunchBlocked: true,
	}})
}

func resolveOfflinePythonVenv(workspaceRoot, cwd, requested string) (string, error) {
	if requested != "" {
		if !filepath.IsLocal(requested) {
			return "", fmt.Errorf("virtualenv must be a relative workspace directory")
		}
		dir, err := fsTools.ResolvePath(workspaceRoot, requested)
		if err != nil {
			return "", err
		}
		return dir, nil
	}
	for _, name := range []string{".venv", "venv"} {
		dir := filepath.Join(cwd, name)
		if _, err := os.Lstat(filepath.Join(dir, "pyvenv.cfg")); err == nil {
			return fsTools.ResolvePath(workspaceRoot, dir)
		} else if !os.IsNotExist(err) {
			return "", err
		}
	}
	return "", nil
}

func nodeTestInterpreter() (string, error) {
	ide, err := os.Executable()
	if err != nil {
		return "", err
	}
	bundled := filepath.Join(filepath.Dir(ide), "NodeRuntime", "node.exe")
	if info, err := os.Lstat(bundled); err == nil {
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("bundled Node interpreter must be a regular file")
		}
		return bundled, nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	return exec.LookPath("node.exe")
}

// --- manage_task.go ---
// RegisterManageTaskTool dang ky rieng cong cu manage_task (ho tro ca send_input tuong tac)
// [RegisterManageTaskTool] Tác dụng: Đăng ký năng lực / công cụ manage task công cụ (Tool Call) | Gọi tới: m.Register, Round, findSessionTask, truncateOutput, String, Write, cancelTask.
func RegisterManageTaskTool(m *capabilities.Manager) {
	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "manage_task",
			Description: "Manage terminal processes owned by this chat. Use pty_input for a Trusted Developer PowerShell PTY (queues a line or Ctrl+C), logs for output, status to check progress, and kill to close. Use send_input for ordinary jobs.",
			Category:    "terminal",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":  map[string]any{"type": "string", "enum": []string{"list", "status", "logs", "send_input", "pty_input", "kill", "kill_all"}, "description": "Task operation."},
					"task_id": map[string]any{"type": "string", "description": "Required for status, logs, send_input, pty_input, and kill."},
					"input":   map[string]any{"type": "string", "description": "Input for send_input or a single line for pty_input. Use the single U+0003 character for Ctrl+C."},
					"wait_ms": map[string]any{"type": "integer", "minimum": 1, "maximum": 5000, "description": "For logs, optionally wait this long for the owned job to exit before reading its latest output."},
				},
				"required": []string{"action"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (_ string, runErr error) {
			action, ok := args["action"].(string)
			if !ok || action == "" {
				return "", fmt.Errorf("thieu tham so 'action' (list, status, logs, send_input, kill, kill_all)")
			}

			taskID, _ := args["task_id"].(string)
			sessionID, _ := args["_session_id"].(string)

			findSessionTask := func(id string) (*BackgroundTask, bool) {
				globalTaskManager.mu.RLock()
				defer globalTaskManager.mu.RUnlock()
				task, exists := globalTaskManager.tasks[id]
				return task, exists && task.SessionID == sessionID
			}

			switch strings.ToLower(action) {
			case "list":
				globalTaskManager.mu.RLock()
				defer globalTaskManager.mu.RUnlock()
				var lines []string
				for id, t := range globalTaskManager.tasks {
					if t.SessionID != sessionID {
						continue
					}
					t.mu.RLock()
					status := "RUNNING"
					if t.Done {
						switch {
						case t.Canceled:
							status = "CANCELLED"
						case t.Err != nil:
							status = fmt.Sprintf("FAILED (Exit: %d)", t.ExitCode)
						default:
							status = "DONE"
						}
					}
					duration := time.Since(t.StartTime).Round(time.Second)
					lines = append(lines, fmt.Sprintf("- [%s] TaskId: %s | Lenh: %q | Thoi gian: %s", status, id, t.Command, duration))
					t.mu.RUnlock()
				}
				if len(lines) == 0 {
					return "Hien tai khong co tien trinh chay ngam nao.", nil
				}
				return strings.Join(lines, "\n"), nil

			case "status":
				if taskID == "" {
					return "", fmt.Errorf("thieu tham so 'task_id'")
				}
				t, exists := findSessionTask(taskID)
				if !exists {
					return "", fmt.Errorf("khong tim thay task voi ID: %s", taskID)
				}
				defer recordManagedEvidence(ctx, t)
				t.mu.RLock()
				defer t.mu.RUnlock()
				if capabilities.TaskContractEnabled() {
					view := terminalTaskContractLocked(t)
					data, err := json.Marshal(view)
					return string(data), err
				}
				if t.Done {
					if t.Canceled {
						return fmt.Sprintf("Task %s da bi huy.", taskID), nil
					}
					if t.Err != nil {
						return fmt.Sprintf("Task %s da hoan thanh voi LOI (Exit Code: %d): %v", taskID, t.ExitCode, t.Err), nil
					}
					return fmt.Sprintf("Task %s da HOAN THANH thanh cong (Exit Code: 0).", taskID), nil
				}
				return fmt.Sprintf("Task %s DANG CHAY (thoi gian: %s).", taskID, time.Since(t.StartTime).Round(time.Second)), nil

			case "logs":
				if taskID == "" {
					return "", fmt.Errorf("thieu tham so 'task_id'")
				}
				t, exists := findSessionTask(taskID)
				if !exists {
					return "", fmt.Errorf("khong tim thay task voi ID: %s", taskID)
				}
				if ms := positiveTerminalInteger(args["wait_ms"]); ms > 0 && t.settled != nil {
					timer := time.NewTimer(time.Duration(min(ms, 5000)) * time.Millisecond)
					defer timer.Stop()
					select {
					case <-t.settled:
					case <-timer.C:
					case <-ctx.Done():
						return "", ctx.Err()
					}
				}
				t.mu.RLock()
				defer t.mu.RUnlock()
				logs := truncateOutput(t.Buffer.String(), 20000)
				if logs == "" {
					if t.OutputPath != "" {
						return fmt.Sprintf("Output has been saved to %s; inspect with read_file.", t.OutputPath), nil
					}
					return fmt.Sprintf("Task %s has no output yet.", taskID), nil
				}
				return fmt.Sprintf("=== TASK LOGS: %s ===\n%s%s", taskID, logs, taskOutputCaptureNotice(t.OutputPath, t.OutputTruncated, t.OutputCaptureError)), nil

			case "pty_input":
				defer func() {
					if runErr != nil {
						recordTerminalLaunchRefusal(ctx)
					}
				}()
				if sessionID == "" {
					return "", fmt.Errorf("PTY input requires an owned chat session")
				}
				t, exists := findSessionTask(taskID)
				if !exists || t.pty == nil {
					return "", fmt.Errorf("no owned interactive PTY for this task")
				}
				grant, ok := capabilities.DeveloperExecutionFor(ctx, t.workspace)
				if !ok || !capabilities.DeveloperCommandAdmitted(ctx) || grant.Life != t.grantLife || grant.Life.Err() != nil {
					return "", fmt.Errorf("PTY input requires the current Trusted Developer grant and command permission")
				}
				if err := ctx.Err(); err != nil {
					return "", err
				}
				input, _ := args["input"].(string)
				if input != "\x03" {
					if strings.TrimSpace(input) == "" || strings.ContainsAny(input, "\r\n\x00\x1b") {
						return "", fmt.Errorf("PTY input must be a nonempty single line or Ctrl+C")
					}
					for _, pattern := range forbiddenCommands {
						if strings.Contains(strings.ToLower(input), strings.ToLower(pattern)) {
							return "", fmt.Errorf("PTY command blocked by terminal policy")
						}
					}
					if isBroadProcessTermination(input) {
						return "", fmt.Errorf("broad process termination is blocked; use manage_task kill with the owned task ID")
					}
					input += "\r"
				}
				if err := t.pty.Write(input); err != nil {
					return "", err
				}
				recordManagedProcessEvidence(ctx, t, nil, true)
				return fmt.Sprintf("Input queued for PTY %s. Read logs to inspect shell output.", taskID), nil

			case "send_input":
				if taskID == "" {
					return "", fmt.Errorf("thieu tham so 'task_id'")
				}
				inputStr, _ := args["input"].(string)
				if inputStr == "" {
					return "", fmt.Errorf("thieu tham so 'input' can gui toi tien trinh")
				}
				t, exists := findSessionTask(taskID)
				if !exists {
					return "", fmt.Errorf("khong tim thay task voi ID: %s", taskID)
				}
				t.mu.Lock()
				if t.Done {
					t.mu.Unlock()
					return "", fmt.Errorf("task %s da ket thuc, khong the gui input", taskID)
				}
				if t.Stdin == nil {
					t.mu.Unlock()
					return "", fmt.Errorf("task %s khong co stdin pipe", taskID)
				}
				if !strings.HasSuffix(inputStr, "\n") {
					inputStr += "\n"
				}
				n, err := t.Stdin.Write([]byte(inputStr))
				if err == nil && n != len(inputStr) {
					err = io.ErrShortWrite
				}
				t.mu.Unlock()
				if err != nil {
					return "", fmt.Errorf("loi khi gui du lieu vao stdin cua task %s: %w", taskID, err)
				}
				capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{Process: &capabilities.ProcessEvidence{TaskID: taskID, StdinWritten: true}})
				return fmt.Sprintf("Input written to task %s. Check logs or status for the result.", taskID), nil

			case "kill":
				if taskID == "" {
					return "", fmt.Errorf("thieu tham so 'task_id'")
				}
				t, exists := findSessionTask(taskID)
				if !exists {
					return "", fmt.Errorf("khong tim thay task voi ID: %s", taskID)
				}
				t.mu.RLock()
				done := t.Done
				t.mu.RUnlock()
				if done {
					return "", fmt.Errorf("task %s da ket thuc", taskID)
				}
				cancelTask(t)
				if t.boundary != nil && t.boundary.Kind == capabilities.DeveloperProcessBoundary && t.settled != nil {
					select {
					case <-t.settled:
						recordManagedEvidence(ctx, t)
						return fmt.Sprintf("Job %s đã dừng.", taskID), nil
					case <-ctx.Done():
						return "", ctx.Err()
					}
				}
				return fmt.Sprintf("Da gui yeu cau dung tien trinh cua Task: %s", taskID), nil

			case "kill_all":
				globalTaskManager.mu.RLock()
				defer globalTaskManager.mu.RUnlock()
				count := 0
				for _, t := range globalTaskManager.tasks {
					if t.SessionID != sessionID {
						continue
					}
					t.mu.RLock()
					done := t.Done
					t.mu.RUnlock()
					if !done {
						cancelTask(t)
						count++
					}
				}
				return fmt.Sprintf("Da dung toan bo %d tien trinh chay ngam.", count), nil

			default:
				return "", fmt.Errorf("hanh dong '%s' khong hop le. Cac hanh dong ho tro: list, status, logs, send_input, kill, kill_all", action)
			}
		},
	})
}

// --- task_manager.go ---
const (
	maxTaskOutputBytes = 1 << 20
	maxCompletedTasks  = 100
	maxActiveTasks     = 16
)

var taskSequence atomic.Uint64
var activeTaskSlots = make(chan struct{}, maxActiveTasks)

// [reserveTaskSlot] Tác dụng: Xử lý nghiệp vụ reserve task slot | Gọi tới: once.Do.
func reserveTaskSlot() (func(), error) {
	select {
	case activeTaskSlots <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-activeTaskSlots }) }, nil
	default:
		return nil, fmt.Errorf("maximum of %d background tasks reached; stop a task before starting another", maxActiveTasks)
	}
}

// [boundedBuffer] Cấu trúc dữ liệu (struct) biểu diễn bounded buffer (internal/capabilities/tools/terminal/terminal_tools.go).
type boundedBuffer struct {
	mu   sync.Mutex
	data []byte
}

// [boundedBuffer.Write] Tác dụng: Ghi dữ liệu write | Tệp: internal/capabilities/tools/terminal/terminal_tools.go.
func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = append(b.data, p...)
	if len(b.data) > maxTaskOutputBytes {
		start := len(b.data) - maxTaskOutputBytes
		for start < len(b.data) && b.data[start]&0xC0 == 0x80 {
			start++
		}
		b.data = append([]byte(nil), b.data[start:]...)
	}
	return len(p), nil
}

// [boundedBuffer.WriteString] Tác dụng: Ghi dữ liệu string | Gọi tới: b.Write.
func (b *boundedBuffer) WriteString(s string) (int, error) { return b.Write([]byte(s)) }

// [boundedBuffer.String] Tác dụng: Xử lý nghiệp vụ string | Tệp: internal/capabilities/tools/terminal/terminal_tools.go.
func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.data)
}

// BackgroundTask dai dien cho mot tien trinh shell dang chay ngam
// [BackgroundTask] Cấu trúc dữ liệu (struct) biểu diễn background task (internal/capabilities/tools/terminal/terminal_tools.go).
type BackgroundTask struct {
	taskLink           capabilities.TaskLink
	ID                 string
	SessionID          string
	Command            string
	StartTime          time.Time
	Cmd                *exec.Cmd
	Buffer             *boundedBuffer
	Stdin              io.WriteCloser
	pty                *UserPTY
	workspace          string
	grantLife          context.Context
	mu                 sync.RWMutex
	Done               bool
	Canceled           bool
	ExitCode           int
	Err                error
	OutputPath         string
	OutputTruncated    bool
	OutputBytes        int64
	OutputCaptureError string
	cancel             context.CancelFunc
	IsBackgrounded     bool
	workDir            string
	boundary           *capabilities.ExecutionBoundaryEvidence
	settled            chan struct{}
}

// Caller holds t.mu. Exit zero proves process completion, not task acceptance.
func terminalTaskContractLocked(t *BackgroundTask) capabilities.TaskContractV1 {
	state := "RUNNING"
	if t.Done {
		switch {
		case t.Canceled:
			state = "CANCELLED"
		case t.Err != nil || t.ExitCode != 0:
			state = "FAILED"
		default:
			state = "DONE"
		}
	}
	link := t.taskLink
	if link.Identity.Key() == "" {
		link = terminalTaskLink(context.Background(), "", t.SessionID, t.ID)
	}
	var receipts []capabilities.TaskReceipt
	if t.Done {
		receipts = []capabilities.TaskReceipt{{ID: t.ID, Tool: "run_command", Outcome: state, Verified: t.Cmd != nil && t.Cmd.ProcessState != nil}}
	}
	var observedErr error
	if t.Canceled {
		observedErr = context.Canceled
	} else if t.Err != nil {
		observedErr = t.Err
	}
	link.CreatedAt = t.StartTime
	result := ""
	if t.Buffer != nil {
		result = truncateOutput(t.Buffer.String(), 2000)
	}
	view := capabilities.ObserveTask(link, "terminal", state, result, observedErr, false, receipts)
	return view
}

func terminalTaskLink(ctx context.Context, workspace, session, id string) capabilities.TaskLink {
	link := capabilities.TaskLink{Identity: capabilities.TaskIdentity{Source: "terminal", Namespace: capabilities.TaskNamespace(ctx, workspace), SessionID: session, NativeID: id}, Parent: capabilities.TaskParent(ctx), AttemptID: id, ResultRef: "manage_task:logs:" + id}
	if meta, ok := capabilities.OperationMetaFromContext(ctx); ok {
		link.CorrelationID, link.OperationID = meta.RequestID, meta.OperationID
	}
	link.CorrelationID = capabilities.TaskCorrelation(ctx, link.CorrelationID)
	return capabilities.StampTaskLink(link)
}

// TaskCompletionCallback duoc goi khi mot BackgroundTask ket thuc thuc thi
type TaskCompletionCallback func(task *BackgroundTask)

// TaskManager quan ly tap trung cac tien trinh chay ngam
// [TaskManager] Cấu trúc dữ liệu (struct) biểu diễn task manager (internal/capabilities/tools/terminal/terminal_tools.go).
type TaskManager struct {
	onObservation func(capabilities.TaskContractV1)
	mu            sync.RWMutex
	tasks         map[string]*BackgroundTask
	onComplete    TaskCompletionCallback
}

var globalTaskManager = &TaskManager{
	tasks: make(map[string]*BackgroundTask),
}

func SetTaskObservationCallback(callback func(capabilities.TaskContractV1)) {
	globalTaskManager.mu.Lock()
	globalTaskManager.onObservation = callback
	globalTaskManager.mu.Unlock()
}
func (t *BackgroundTask) Observation() capabilities.TaskContractV1 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	view := terminalTaskContractLocked(t)
	result := ""
	if t.Buffer != nil {
		result = truncateOutput(t.Buffer.String(), 2000)
	}
	link := t.taskLink
	if link.Identity.Key() == "" {
		link = terminalTaskLink(context.Background(), "", t.SessionID, t.ID)
	}
	link.CreatedAt = t.StartTime
	var err error
	if t.Canceled {
		err = context.Canceled
	} else {
		err = t.Err
	}
	return capabilities.ObserveTask(link, "terminal", view.LegacyStatus, result, err, false, view.Receipts)
}

// [newTaskID] Tác dụng: Khởi tạo đối tượng mới cho task id | Gọi tới: UnixNano.
func newTaskID(prefix string) string {
	return fmt.Sprintf("%s_%d_%d", prefix, time.Now().UnixNano(), taskSequence.Add(1))
}

// [addTask] Tác dụng: Thêm mới task | Gọi tới: Before.
func addTask(task *BackgroundTask) {
	globalTaskManager.mu.Lock()
	defer globalTaskManager.mu.Unlock()
	var completed []*BackgroundTask
	for _, current := range globalTaskManager.tasks {
		current.mu.RLock()
		done := current.Done
		current.mu.RUnlock()
		if done {
			completed = append(completed, current)
		}
	}
	if len(completed) >= maxCompletedTasks {
		oldest := completed[0]
		for _, candidate := range completed[1:] {
			if candidate.StartTime.Before(oldest.StartTime) {
				oldest = candidate
			}
		}
		delete(globalTaskManager.tasks, oldest.ID)
	}
	globalTaskManager.tasks[task.ID] = task
}

// [CancelSessionTasks] Tác dụng: Hủy bỏ tác vụ đang chạy phiên hội thoại (Session) tasks | Gọi tới: cancelTasks.
func CancelSessionTasks(sessionID string) {
	cancelTasks(func(t *BackgroundTask) bool { return t.SessionID == sessionID })
}

// [CancelSessionTasksWithPrefix] Tác dụng: Hủy bỏ tác vụ đang chạy phiên hội thoại (Session) tasks with prefix | Gọi tới: cancelTasks.
func CancelSessionTasksWithPrefix(sessionID string) {
	cancelTasks(func(t *BackgroundTask) bool {
		return t.SessionID == sessionID || strings.HasPrefix(t.SessionID, sessionID+"_")
	})
}

// [CancelAllTasks] Tác dụng: Hủy bỏ tác vụ đang chạy all tasks | Gọi tới: cancelTasks.
func CancelAllTasks() {
	cancelTasks(func(*BackgroundTask) bool { return true })
}

// WaitForSessionTasksWithPrefix waits briefly for canceled shell processes to
// report Done before a caller restores files or clears the session.
// [WaitForSessionTasksWithPrefix] Tác dụng: Xử lý nghiệp vụ wait for phiên hội thoại (Session) tasks with prefix | Gọi tới: Before.
func WaitForSessionTasksWithPrefix(sessionID string, timeout time.Duration) {
	if timeout <= 0 {
		return
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		active := false
		globalTaskManager.mu.RLock()
		for _, task := range globalTaskManager.tasks {
			if task.SessionID != sessionID && !strings.HasPrefix(task.SessionID, sessionID+"_") {
				continue
			}
			task.mu.RLock()
			done := task.Done
			task.mu.RUnlock()
			if !done {
				active = true
				break
			}
		}
		globalTaskManager.mu.RUnlock()
		if !active {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// HasActiveSessionTasksWithPrefix reports whether a session still owns a live
// background process. Callers use it before removing resources those processes
// may still be using.
// [HasActiveSessionTasksWithPrefix] Tác dụng: Kiểm tra sự tồn tại của active phiên hội thoại (Session) tasks with prefix | Tệp: internal/capabilities/tools/terminal/terminal_tools.go.
func HasActiveSessionTasksWithPrefix(sessionID string) bool {
	globalTaskManager.mu.RLock()
	defer globalTaskManager.mu.RUnlock()
	for _, task := range globalTaskManager.tasks {
		if task.SessionID != sessionID && !strings.HasPrefix(task.SessionID, sessionID+"_") {
			continue
		}
		task.mu.RLock()
		active := !task.Done
		task.mu.RUnlock()
		if active {
			return true
		}
	}
	return false
}

// [cancelTasks] Tác dụng: Hủy bỏ tác vụ đang chạy tasks | Gọi tới: matches, cancelTask.
func cancelTasks(matches func(*BackgroundTask) bool) {
	globalTaskManager.mu.RLock()
	tasks := make([]*BackgroundTask, 0, len(globalTaskManager.tasks))
	for _, task := range globalTaskManager.tasks {
		if matches(task) {
			tasks = append(tasks, task)
		}
	}
	globalTaskManager.mu.RUnlock()
	for _, task := range tasks {
		cancelTask(task)
	}
}

// CancelTask requests cancellation; the owning process records its final state after Wait returns.
// [CancelTask] Tác dụng: Hủy bỏ tác vụ đang chạy task | Gọi tới: cancelTask.
func CancelTask(taskID string) error {
	globalTaskManager.mu.RLock()
	task, exists := globalTaskManager.tasks[taskID]
	globalTaskManager.mu.RUnlock()
	if !exists {
		return fmt.Errorf("khong tim thay task voi ID: %s", taskID)
	}
	task.mu.RLock()
	done := task.Done
	task.mu.RUnlock()
	if done {
		return fmt.Errorf("task %s da ket thuc", taskID)
	}
	cancelTask(task)
	return nil
}

// [cancelTask] Tác dụng: Hủy bỏ tác vụ đang chạy task | Gọi tới: task.cancel, killTaskProcess.
func cancelTask(task *BackgroundTask) {
	if task == nil {
		return
	}
	// Shutdown also visits retained completed tasks. Their observed process has
	// already exited: do not run taskkill against an old/reusable numeric PID.
	task.mu.RLock()
	done := task.Done
	task.mu.RUnlock()
	if done {
		return
	}
	if task.cancel != nil {
		task.cancel()
	}
	if task.boundary != nil && task.boundary.Kind == capabilities.DeveloperProcessBoundary {
		return // The Job Object owns the process tree for Trusted Developer jobs.
	}
	killTaskProcess(task)
}

// [killTaskProcess] Tác dụng: Xử lý nghiệp vụ kill task process | Gọi tới: exec.Command, capabilities.HideWindow, killCmd.Run, Kill.
func killTaskProcess(task *BackgroundTask) {
	if task.Cmd == nil || task.Cmd.Process == nil {
		return
	}
	if runtime.GOOS == "windows" {
		killCmd := exec.Command("taskkill", "/F", "/T", "/PID", fmt.Sprint(task.Cmd.Process.Pid))
		capabilities.HideWindow(killCmd)
		_ = killCmd.Run()
	}
	_ = task.Cmd.Process.Kill()
}

// SetTaskCompletionCallback dang ky ham callback lang nghe su kien khi task chay ngam hoan tat
// [SetTaskCompletionCallback] Tác dụng: Thiết lập cấu hình / giá trị cho task completion callback | Tệp: internal/capabilities/tools/terminal/terminal_tools.go.
func SetTaskCompletionCallback(cb TaskCompletionCallback) {
	globalTaskManager.mu.Lock()
	defer globalTaskManager.mu.Unlock()
	globalTaskManager.onComplete = cb
}

// IsTaskRunning kiem tra xem taskID con dang chay khong
// [IsTaskRunning] Tác dụng: Kiểm tra điều kiện task running | Tệp: internal/capabilities/tools/terminal/terminal_tools.go.
func IsTaskRunning(taskID string) bool {
	globalTaskManager.mu.RLock()
	defer globalTaskManager.mu.RUnlock()
	t, exists := globalTaskManager.tasks[taskID]
	if !exists {
		return false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	return !t.Done
}

// Expose only job IDs owned by this session and workspace.
func ActiveSessionJobIDs(root, session string) []string {
	if root == "" || session == "" {
		return nil
	}
	globalTaskManager.mu.RLock()
	defer globalTaskManager.mu.RUnlock()
	var ids []string
	for id, t := range globalTaskManager.tasks {
		t.mu.RLock()
		if t.SessionID == session && t.workspace == root && !t.Done && t.IsBackgrounded && (t.grantLife == nil || t.grantLife.Err() == nil) {
			ids = append(ids, id)
		}
		t.mu.RUnlock()
	}
	sort.Strings(ids)
	return ids
}

// GetActiveTaskIDs tra ve danh sach cac taskID dang thuc su chay ngam
// [GetActiveTaskIDs] Tác dụng: Lấy thông tin / trạng thái của active task ids | Tệp: internal/capabilities/tools/terminal/terminal_tools.go.
func GetActiveTaskIDs() []string {
	globalTaskManager.mu.RLock()
	defer globalTaskManager.mu.RUnlock()
	var running []string
	for id, t := range globalTaskManager.tasks {
		t.mu.RLock()
		if !t.Done {
			running = append(running, id)
		}
		t.mu.RUnlock()
	}
	return running
}

// GetSummary tra ve thong tin tom tat an toan cua background task
// [BackgroundTask.GetSummary] Tác dụng: Lấy thông tin / trạng thái của summary | Gọi tới: truncateOutput, String.
func (t *BackgroundTask) GetSummary(maxChars int) (id, cmd string, exitCode int, done bool, err error, output string) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	id = t.ID
	cmd = t.Command
	exitCode = t.ExitCode
	done = t.Done
	err = t.Err
	if t.Buffer != nil {
		output = truncateOutput(t.Buffer.String(), maxChars)
	}
	return
}

// [BackgroundTask.WasCanceled] Tác dụng: Xử lý nghiệp vụ was canceled | Tệp: internal/capabilities/tools/terminal/terminal_tools.go.
func (t *BackgroundTask) WasCanceled() bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.Canceled
}

// [BackgroundTask.OutputSpill] Tác dụng: Xử lý nghiệp vụ output spill | Tệp: internal/capabilities/tools/terminal/terminal_tools.go.
func (t *BackgroundTask) OutputSpill() (string, bool, int64) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.OutputPath, t.OutputTruncated, t.OutputBytes
}

// [BackgroundTask.OutputNotice] Tác dụng: Xử lý nghiệp vụ output notice | Gọi tới: taskOutputCaptureNotice.
func (t *BackgroundTask) OutputNotice() string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return taskOutputCaptureNotice(t.OutputPath, t.OutputTruncated, t.OutputCaptureError)
}

// truncateOutput gioi han do dai ky tu dau ra de ngan chan tran context
// [truncateOutput] Tác dụng: Xử lý nghiệp vụ truncate output | Gọi tới: utf8.RuneStart.
func truncateOutput(output string, maxChars int) string {
	if maxChars <= 0 {
		return ""
	}
	if len(output) <= maxChars {
		return output
	}
	cut := maxChars
	for cut > 0 && !utf8.RuneStart(output[cut]) {
		cut--
	}
	truncatedBytes := len(output) - cut
	return strings.ToValidUTF8(output[:cut], "�") + fmt.Sprintf("\n\n... [CAT BOT: Dau ra qua dai, da luoc bo %d byte de bao ve context window] ...", truncatedBytes)
}

// --- task_output.go ---
const (
	inlineTaskOutputBytes = 25000
	maxSpilledTaskOutput  = 5 << 20
)

// [taskOutputCapture] Cấu trúc dữ liệu (struct) biểu diễn task output capture (internal/capabilities/tools/terminal/terminal_tools.go).
type taskOutputCapture struct {
	mu       sync.Mutex
	buffer   *boundedBuffer
	file     *os.File
	path     string
	total    int64
	stored   int64
	writeErr error
}

// [newTaskOutputCapture] Tác dụng: Khởi tạo đối tượng mới cho task output capture | Gọi tới: fsTools.ResolvePath, os.MkdirAll, os.OpenFile.
func newTaskOutputCapture(workspaceRoot, taskID string) (*taskOutputCapture, error) {
	capture := &taskOutputCapture{buffer: &boundedBuffer{}}
	if workspaceRoot == "" {
		return capture, nil
	}
	rel := filepath.Join(".ttgide", "command-output")
	dir, err := fsTools.ResolvePath(workspaceRoot, rel)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create command output directory: %w", err)
	}
	dir, err = fsTools.ResolvePath(workspaceRoot, rel)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, taskID+".log")
	resolved, err := fsTools.ResolvePath(workspaceRoot, path)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(resolved, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, fmt.Errorf("create command output capture: %w", err)
	}
	capture.file, capture.path = file, resolved
	return capture, nil
}

// [taskOutputCapture.Write] Tác dụng: Ghi dữ liệu write | Gọi tới: Write.
func (c *taskOutputCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := c.buffer.Write(p); err != nil {
		return 0, err
	}
	c.total += int64(len(p))
	if c.file != nil && c.stored < maxSpilledTaskOutput {
		remaining := maxSpilledTaskOutput - c.stored
		chunk := p
		if int64(len(chunk)) > remaining {
			chunk = chunk[:remaining]
		}
		if len(chunk) > 0 {
			if _, err := c.file.Write(chunk); err != nil && c.writeErr == nil {
				c.writeErr = err
			}
			c.stored += int64(len(chunk))
		}
	}
	return len(p), nil
}

// [taskOutputCapture.String] Tác dụng: Xử lý nghiệp vụ string | Gọi tới: String.
func (c *taskOutputCapture) String() string { return c.buffer.String() }

// [taskOutputCapture.Finalize] Tác dụng: Xử lý nghiệp vụ finalize | Gọi tới: Close, os.Remove, filepath.Abs, filepath.Rel, filepath.ToSlash.
func (c *taskOutputCapture) Finalize(workspaceRoot string) (path string, truncated bool, total int64, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	total = c.total
	if c.file == nil {
		if total > inlineTaskOutputBytes && c.writeErr == nil {
			c.writeErr = fmt.Errorf("workspace is not available to save full command output")
		}
		return "", total > maxTaskOutputBytes, total, c.writeErr
	}
	if closeErr := c.file.Close(); c.writeErr == nil {
		c.writeErr = closeErr
	}
	if c.total <= inlineTaskOutputBytes || c.writeErr != nil {
		_ = os.Remove(c.path)
		return "", false, total, c.writeErr
	}
	root, rootErr := filepath.Abs(workspaceRoot)
	if rootErr != nil {
		_ = os.Remove(c.path)
		return "", false, total, rootErr
	}
	rel, relErr := filepath.Rel(root, c.path)
	if relErr != nil {
		_ = os.Remove(c.path)
		return "", false, total, relErr
	}
	return filepath.ToSlash(rel), c.total > maxSpilledTaskOutput, total, nil
}

// [taskOutputNotice] Tác dụng: Xử lý nghiệp vụ task output notice | Tệp: internal/capabilities/tools/terminal/terminal_tools.go.
func taskOutputNotice(path string, truncated bool) string {
	if path == "" {
		return ""
	}
	if truncated {
		return fmt.Sprintf("\n\n[Command output exceeded the 5 MiB capture limit; the first 5 MiB are saved at %s. Read it with read_file; the remaining output was discarded.]", path)
	}
	return fmt.Sprintf("\n\n[Full command output saved at %s. Read it with read_file instead of rerunning the command.]", path)
}

// [taskOutputCaptureNotice] Tác dụng: Xử lý nghiệp vụ task output capture notice | Gọi tới: taskOutputNotice.
func taskOutputCaptureNotice(path string, truncated bool, captureError string) string {
	if captureError != "" {
		return "\n\n[Full output capture failed: " + captureError + ". Only the recent in-memory output is available.]"
	}
	return taskOutputNotice(path, truncated)
}

// isHermeticHostExperimentProcess validates host-constructed Experiment Lab child processes
// (WithManagedProcess + ExecutionProfile.Origin=="experiment").
// Candidate code execution (`go test`, `go build -mod=readonly .`) is NEVER considered hermetic
// merely from env vars or origin=="experiment": it MUST ALSO have an active OS ReadOnlyProjectBoundary
// (Windows Low-MIC + Job Object + Sanitized Env) AND pass static AST pure-stdlib candidate module
// verification (`verifyHermeticPureGoCandidateModule`) rejecting os/net/exec/syscall/unsafe/cgo/symlinks.
// Returns (allowed, candidateHermetic, reason).
func isHermeticHostExperimentProcess(ctx context.Context, typedProcess bool, argv, env []string, cwd string) (bool, bool, string) {
	if !typedProcess || len(argv) < 2 || strings.TrimSpace(cwd) == "" {
		return false, false, "NOT_TYPED_MANAGED_PROCESS"
	}
	prof := capabilities.ExecutionProfile(ctx, "", "")
	if prof.Origin != "experiment" {
		return false, false, "NON_EXPERIMENT_ORIGIN"
	}
	envMap := make(map[string]string, len(env))
	for _, kv := range env {
		if eq := strings.IndexByte(kv, '='); eq > 0 {
			envMap[kv[:eq]] = kv[eq+1:]
		}
	}
	baseExe := strings.ToLower(strings.TrimSuffix(filepath.Base(argv[0]), ".exe"))
	switch baseExe {
	case "go":
		if envMap["GOPROXY"] != "off" || envMap["GOSUMDB"] != "off" || envMap["GOWORK"] != "off" || envMap["GOTOOLCHAIN"] != "local" || envMap["CGO_ENABLED"] != "0" {
			return false, false, "MISSING_HERMETIC_GO_ENV"
		}
		switch strings.ToLower(argv[1]) {
		case "version", "env":
			return true, false, ""
		case "test", "build":
			if strings.ToLower(argv[1]) == "build" {
				if len(argv) != 4 || argv[2] != "-mod=readonly" || argv[3] != "." {
					return false, false, "DISALLOWED_GO_BUILD_ARGS"
				}
			}
			roBoundary, roActive := capabilities.ReadOnlyProjectBoundaryFromContext(ctx)
			if !roActive || runtime.GOOS != "windows" {
				return false, false, "MISSING_OS_ISOLATION_BOUNDARY"
			}
			if pureOK, pureReason := verifyHermeticPureGoCandidateModule(cwd, roBoundary.TrustedOracleFileHashes); !pureOK {
				return false, false, pureReason
			}
			return true, true, ""
		}
		return false, false, "DISALLOWED_GO_SUBCOMMAND"
	case "git":
		if envMap["GIT_CONFIG_NOSYSTEM"] != "1" || envMap["GIT_TERMINAL_PROMPT"] != "0" {
			return false, false, "MISSING_HERMETIC_GIT_ENV"
		}
		sub := strings.ToLower(argv[1])
		// Allow `-c key=val ... commit` used by fixture repo init
		if sub == "-c" {
			for _, a := range argv[2:] {
				if strings.EqualFold(a, "commit") {
					return true, false, ""
				}
			}
			return false, false, "DISALLOWED_GIT_CONFIG_CMD"
		}
		switch sub {
		case "init", "add", "commit", "rev-parse", "worktree", "diff", "status":
			return true, false, ""
		}
		return false, false, "DISALLOWED_GIT_SUBCOMMAND"
	default:
		return false, false, "DISALLOWED_EXPERIMENT_EXECUTABLE"
	}
}
