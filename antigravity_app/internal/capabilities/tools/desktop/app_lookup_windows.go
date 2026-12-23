package desktop

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const desktopRegistryBase = `Software\Microsoft\Windows\CurrentVersion\`

func findInstalledDesktopExecutable(name string, exeNames []string) (string, error) {
	for _, hive := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
		var paths []string
		for _, view := range []uint32{registry.WOW64_64KEY, registry.WOW64_32KEY} {
			for _, exe := range exeNames {
				key, err := registry.OpenKey(hive, desktopRegistryBase+`App Paths\`+exe, registry.QUERY_VALUE|view)
				if err == nil {
					paths = append(paths, desktopRegistryPath(key, ""))
					key.Close()
				}
			}
		}
		if target, err := chooseDesktopExecutable(name, paths); target != "" || err != nil {
			return target, err
		}
	}
	if target, err := chooseDesktopExecutable(name, startMenuDesktopExecutables(name, exeNames)); target != "" || err != nil {
		return target, err
	}
	return chooseDesktopExecutable(name, installedDesktopExecutables(name, exeNames))
}

func desktopRegistryPath(key registry.Key, field string) string {
	value, _, err := key.GetStringValue(field)
	if err != nil {
		return ""
	}
	expanded, err := registry.ExpandString(value)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(expanded)
}

func installedDesktopExecutables(name string, exeNames []string) []string {
	var paths []string
	for _, hive := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
		for _, view := range []uint32{registry.WOW64_64KEY, registry.WOW64_32KEY} {
			parent, err := registry.OpenKey(hive, desktopRegistryBase+"Uninstall", registry.ENUMERATE_SUB_KEYS|view)
			if err != nil {
				continue
			}
			keys, _ := parent.ReadSubKeyNames(4096)
			for _, sub := range keys {
				key, err := registry.OpenKey(parent, sub, registry.QUERY_VALUE|view)
				if err != nil {
					continue
				}
				label, _, _ := key.GetStringValue("DisplayName")
				version, _, _ := key.GetStringValue("DisplayVersion")
				if matchesInstalledDesktopLabel(label, version, name, exeNames) {
					location := desktopRegistryPath(key, "InstallLocation")
					paths = append(paths, desktopExecutablesByProductName(location, name, exeNames)...)
				}
				key.Close()
			}
			parent.Close()
		}
	}
	return paths
}

// Check only the immediate directory named by the matching installed-app
// record, and accept executables whose own version resource matches the name.
func desktopExecutablesByProductName(location, name string, exeNames []string) []string {
	location = filepath.Clean(strings.Trim(location, `"`))
	if !filepath.IsAbs(location) || len(filepath.VolumeName(location)) != 2 || filepath.Dir(location) == location {
		return nil
	}
	dir, err := os.Open(location)
	if err != nil {
		return nil
	}
	defer dir.Close()
	entries, _ := dir.ReadDir(256)
	var candidates []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".exe") {
			continue
		}
		path, ok := localDesktopExecutable(filepath.Join(location, entry.Name()))
		executableName := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
		if ok && (matchesDesktopLabel(executableName, name, exeNames) || desktopVersionNameMatches(path, name, exeNames)) {
			candidates = append(candidates, path)
		}
	}
	return candidates
}

func desktopVersionNameMatches(path, name string, exeNames []string) bool {
	size, err := windows.GetFileVersionInfoSize(path, nil)
	if err != nil || size == 0 || size > 256<<10 {
		return false
	}
	data := make([]byte, size)
	if err := windows.GetFileVersionInfo(path, 0, size, unsafe.Pointer(&data[0])); err != nil {
		return false
	}
	defer runtime.KeepAlive(data)
	var translations *uint16
	var length uint32
	if windows.VerQueryValue(unsafe.Pointer(&data[0]), `\VarFileInfo\Translation`, unsafe.Pointer(&translations), &length) != nil ||
		translations == nil || length < 4 || length > size {
		return false
	}
	languages := unsafe.Slice(translations, min(int(length/2), 32))
	for i := 0; i+1 < len(languages); i += 2 {
		for _, entry := range []string{"ProductName", "FileDescription"} {
			value := fmt.Sprintf(`\StringFileInfo\%04x%04x\%s`, languages[i], languages[i+1], entry)
			var chars *uint16
			var count uint32
			if windows.VerQueryValue(unsafe.Pointer(&data[0]), value, unsafe.Pointer(&chars), &count) == nil &&
				chars != nil && count > 1 && count <= size/2 &&
				matchesDesktopLabel(windows.UTF16ToString(unsafe.Slice(chars, int(count))), name, exeNames) {
				return true
			}
		}
	}
	return false
}

func matchesInstalledDesktopLabel(label, version, name string, exeNames []string) bool {
	if matchesDesktopLabel(label, name, exeNames) {
		return true
	}
	label, version = desktopAppLabel(label), desktopAppLabel(version)
	if version == "" || !strings.HasSuffix(label, " "+version) {
		return false
	}
	label = strings.TrimSuffix(label, " "+version)
	for _, marker := range []string{" version", " phiên bản", " v"} {
		label = strings.TrimSuffix(label, marker)
	}
	return matchesDesktopLabel(label, name, exeNames)
}

func matchesDesktopLabel(label, name string, exeNames []string) bool {
	if strings.EqualFold(filepath.Ext(name), ".exe") {
		name = strings.TrimSuffix(name, filepath.Ext(name))
	}
	if desktopAppLabel(label) == desktopAppLabel(name) {
		return true
	}
	for _, exe := range exeNames {
		if desktopAppLabel(label) == desktopAppLabel(strings.TrimSuffix(exe, filepath.Ext(exe))) {
			return true
		}
	}
	return false
}

func startMenuDesktopExecutables(name string, exeNames []string) []string {
	var links []string
	for _, folder := range []*windows.KNOWNFOLDERID{windows.FOLDERID_Programs, windows.FOLDERID_CommonPrograms} {
		dir, err := windows.KnownFolderPath(folder, 0)
		if err != nil || len(filepath.VolumeName(dir)) != 2 {
			continue
		}
		visited := 0
		_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			visited++
			if visited > 4096 || len(links) >= 32 {
				return fs.SkipAll
			}
			ext := filepath.Ext(entry.Name())
			if !entry.IsDir() && strings.EqualFold(ext, ".lnk") &&
				matchesDesktopLabel(strings.TrimSuffix(entry.Name(), ext), name, exeNames) {
				links = append(links, path)
			}
			return nil
		})
	}
	return readDesktopShortcutTargets(links)
}

func readDesktopShortcutTargets(links []string) []string {
	if len(links) == 0 {
		return nil
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := ole.CoInitializeEx(0, ole.COINIT_APARTMENTTHREADED); err != nil {
		var hresult *ole.OleError
		if !errors.As(err, &hresult) || hresult.Code() != 1 { // S_FALSE: already initialized in this mode.
			return nil
		}
	}
	defer ole.CoUninitialize()
	shell, err := oleutil.CreateObject("WScript.Shell")
	if err != nil {
		return nil
	}
	defer shell.Release()
	dispatch, err := shell.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		return nil
	}
	defer dispatch.Release()
	var paths []string
	for _, link := range links {
		if target := readDesktopShortcut(dispatch, link); target != "" {
			paths = append(paths, target)
		}
	}
	return paths
}

func readDesktopShortcut(shell *ole.IDispatch, path string) string {
	// CreateShortcut loads an existing link. No Save, Resolve, Run, or ShellExecute.
	link, err := oleutil.CallMethod(shell, "CreateShortcut", path)
	if err != nil {
		return ""
	}
	defer link.Clear()
	dispatch := link.ToIDispatch()
	if dispatch == nil {
		return ""
	}
	args, err := oleutil.GetProperty(dispatch, "Arguments")
	if err != nil {
		return ""
	}
	defer args.Clear()
	if strings.TrimSpace(args.ToString()) != "" {
		return ""
	}
	target, err := oleutil.GetProperty(dispatch, "TargetPath")
	if err != nil {
		return ""
	}
	defer target.Clear()
	return strings.TrimSpace(target.ToString())
}
