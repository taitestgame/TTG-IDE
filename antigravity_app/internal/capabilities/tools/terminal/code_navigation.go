package terminal

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

//go:embed code_navigation.cjs
var codeNavigationWorker string

type navigationRequest struct {
	Root     string   `json:"root"`
	Path     string   `json:"path"`
	Language string   `json:"language"`
	Action   string   `json:"action"`
	Line     int      `json:"line"`
	Column   int      `json:"column"`
	Packages string   `json:"packages"`
	Server   []string `json:"server"`
}

func codeNavigationArgs(workspace string, query, args map[string]any) ([]string, error) {
	action, _ := query["action"].(string)
	switch action {
	case "definition", "references", "implementation", "hover", "inspect", "document_symbols":
	default:
		return nil, fmt.Errorf("unsupported code navigation action %q", action)
	}
	path, _ := query["path"].(string)
	language := map[string]string{
		".go": "go", ".py": "python", ".pyi": "python",
		".js": "javascript", ".mjs": "javascript", ".cjs": "javascript",
		".jsx": "javascriptreact", ".ts": "typescript", ".mts": "typescript",
		".cts": "typescript", ".tsx": "typescriptreact",
	}[strings.ToLower(filepath.Ext(path))]
	if language == "" {
		return nil, fmt.Errorf("code navigation does not support %q files", filepath.Ext(path))
	}
	source, err := authorizedNavigationFile(workspace, path, args)
	if err != nil {
		return nil, err
	}
	line, column := positiveTerminalInteger(query["line"]), positiveTerminalInteger(query["column"])
	if action != "document_symbols" && (line == 0 || column == 0) {
		return nil, fmt.Errorf("code navigation requires positive line and column numbers")
	}
	node, err := nodeTestInterpreter()
	if err != nil || !filepath.IsAbs(node) {
		return nil, fmt.Errorf("TTG Node runtime is unavailable for code navigation")
	}
	runtimeDir := os.Getenv("TTG_LANGUAGE_SERVER_DIR")
	if runtimeDir == "" {
		executable, err := os.Executable()
		if err != nil {
			return nil, err
		}
		runtimeDir = filepath.Join(filepath.Dir(executable), "LanguageServers")
	}
	if !filepath.IsAbs(runtimeDir) {
		return nil, fmt.Errorf("language-server runtime directory must be absolute")
	}
	packages := filepath.Join(runtimeDir, "node_modules")
	var server []string
	switch language {
	case "go":
		if exe, err := exec.LookPath("gopls"); err == nil && filepath.IsAbs(exe) {
			server = []string{exe, "serve"}
		}
	case "python":
		server = navigationNodeServer(node, packages, "pyright", "langserver.index.js")
	default:
		server = navigationNodeServer(node, packages, "typescript-language-server", filepath.Join("lib", "cli.mjs"))
	}
	payload, err := json.Marshal(navigationRequest{
		Root: workspace, Path: source, Language: language, Action: action,
		Line: line, Column: column, Packages: packages, Server: server,
	})
	if err != nil {
		return nil, err
	}
	return []string{node, "-e", codeNavigationWorker, "--", string(payload)}, nil
}

func navigationNodeServer(node, packages, name, entry string) []string {
	path := filepath.Join(packages, name, entry)
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
		return []string{node, path, "--stdio"}
	}
	return nil
}

func navigationEnvironment(env []string) []string {
	var clean []string
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		switch strings.ToUpper(key) {
		case "PATH", "PATHEXT", "SYSTEMROOT", "WINDIR", "COMSPEC", "TEMP", "TMP",
			"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "HOMEDRIVE", "HOMEPATH",
			"GOROOT", "GOPATH", "GOCACHE", "GOMODCACHE", "GOPROXY", "GONOPROXY",
			"GOSUMDB", "GOVCS", "GOTOOLCHAIN", "GOFLAGS", "GOENV":
			clean = append(clean, entry)
		}
	}
	return clean
}
