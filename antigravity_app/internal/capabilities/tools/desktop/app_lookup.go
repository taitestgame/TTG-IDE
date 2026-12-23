package desktop

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func desktopAppLabel(name string) string {
	return strings.ToLower(strings.Join(strings.Fields(name), " "))
}

func desktopExeNames(name string) []string {
	exe := name
	if !strings.EqualFold(filepath.Ext(name), ".exe") {
		exe += ".exe"
	}
	return []string{exe}
}

func localDesktopExecutable(path string) (string, bool) {
	path = filepath.Clean(strings.Trim(strings.TrimSpace(path), `"`))
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Ext(path), ".exe") ||
		(runtime.GOOS == "windows" && (len(filepath.VolumeName(path)) != 2 || strings.Contains(path[2:], ":"))) {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || (runtime.GOOS == "windows" && len(filepath.VolumeName(resolved)) != 2) ||
		!strings.EqualFold(filepath.Ext(resolved), ".exe") {
		return "", false
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return resolved, true
}

func chooseDesktopExecutable(name string, candidates []string) (string, error) {
	var chosen string
	for _, candidate := range candidates {
		target, ok := localDesktopExecutable(candidate)
		if !ok {
			continue
		}
		if chosen != "" && !strings.EqualFold(chosen, target) {
			return "", fmt.Errorf("APPLICATION_AMBIGUOUS: có nhiều ứng dụng khớp %q, hãy chọn đường dẫn EXE cụ thể", name)
		}
		chosen = target
	}
	return chosen, nil
}

// ResolveDesktopLaunchTarget finds an installed executable without launching it.
func ResolveDesktopLaunchTarget(appName string) (string, error) {
	name := strings.TrimSpace(strings.Trim(strings.TrimSpace(appName), `"`))
	if filepath.IsAbs(name) {
		if target, ok := localDesktopExecutable(name); ok {
			return target, nil
		}
		return "", fmt.Errorf("APPLICATION_NOT_FOUND: đường dẫn EXE cục bộ không hợp lệ: %q", name)
	}
	if name == "" || strings.ContainsAny(name, `\/:"<>|*?`) || strings.ContainsAny(name, "\r\n\x00") {
		return "", fmt.Errorf("APPLICATION_NOT_FOUND: cần tên ứng dụng hoặc đường dẫn EXE cục bộ")
	}
	exeNames := desktopExeNames(name)
	target, err := findInstalledDesktopExecutable(name, exeNames)
	if target != "" || err != nil {
		return target, err
	}
	var paths []string
	for _, directory := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(directory) {
			continue
		}
		for _, exe := range exeNames {
			paths = append(paths, filepath.Join(directory, exe))
		}
	}
	if target, err := chooseDesktopExecutable(name, paths); target != "" || err != nil {
		return target, err
	}
	return "", fmt.Errorf("APPLICATION_NOT_FOUND: không tìm thấy %q trong danh sách ứng dụng đã cài hoặc PATH", name)
}
