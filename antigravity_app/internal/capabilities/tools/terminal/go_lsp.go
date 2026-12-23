package terminal

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"ttgide/internal/capabilities"
	fsTools "ttgide/internal/capabilities/tools/fs"
)

func goLanguageServerArgs(workspace string, query, args map[string]any) ([]string, error) {
	action, _ := query["action"].(string)
	if action != "definition" && action != "references" {
		return nil, fmt.Errorf("go_lsp action must be definition or references")
	}
	path, _ := query["path"].(string)
	if !strings.EqualFold(filepath.Ext(path), ".go") {
		return nil, fmt.Errorf("go_lsp requires a Go source file")
	}
	absolute, err := authorizedNavigationFile(workspace, path, args)
	if err != nil {
		return nil, err
	}
	line, column := positiveTerminalInteger(query["line"]), positiveTerminalInteger(query["column"])
	if line == 0 || column == 0 {
		return nil, fmt.Errorf("go_lsp line and column must be positive integers")
	}
	exe, err := exec.LookPath("gopls")
	if err != nil || !filepath.IsAbs(exe) {
		return nil, fmt.Errorf("installed gopls is unavailable on the host PATH")
	}
	return []string{exe, action, fmt.Sprintf("%s:%d:%d", absolute, line, column)}, nil
}

func authorizedNavigationFile(workspace, path string, args map[string]any) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("code navigation requires a source path")
	}
	absolute, err := fsTools.ResolvePath(workspace, path)
	if err != nil {
		return "", err
	}
	session, _ := args["_session_id"].(string)
	scratch, _ := args["_scratch_dir"].(string)
	if err := capabilities.CheckSessionWorkspaceIsolation(absolute, session, scratch); err != nil {
		return "", err
	}
	if err := capabilities.ValidateLocalStoragePath(absolute); err != nil {
		return "", err
	}
	if info, err := os.Lstat(absolute); err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("code navigation requires an existing regular source file")
	}
	return absolute, nil
}

func positiveTerminalInteger(value any) int {
	switch n := value.(type) {
	case int:
		if n > 0 && n <= 1<<30 {
			return n
		}
	case float64:
		if n > 0 && n <= 1<<30 && n == float64(int(n)) {
			return int(n)
		}
	}
	return 0
}
