//go:build windows

package terminal

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	procThreadAttributeSecurityCapabilities = 0x00020009
	procThreadAttributeAllApplicationPolicy = 0x0002000f
	allApplicationPackagesOptOut            = 1
	tokenIsAppContainer                     = 29
	tokenCapabilities                       = 30
)

var (
	appContainerUserEnv       = windows.NewLazySystemDLL("userenv.dll")
	createAppContainerProfile = appContainerUserEnv.NewProc("CreateAppContainerProfile")
	deleteAppContainerProfile = appContainerUserEnv.NewProc("DeleteAppContainerProfile")
	checkAppContainerAccess   = windows.NewLazySystemDLL("advapi32.dll").NewProc("AccessCheck")
	deriveContainerCapability = windows.NewLazySystemDLL("kernelbase.dll").NewProc("DeriveCapabilitySidsFromName")
)

type appContainerCapabilities struct {
	SID          *windows.SID
	Capabilities *windows.SIDAndAttributes
	Count        uint32
	Reserved     uint32
}

// Each invocation gets a fresh package SID and a read-only system capability.
func startNodeTestSandbox(ctx, taskCtx context.Context, cmd *exec.Cmd, output io.Writer, workspaceRoot string) (io.WriteCloser, func() (int, error), func(), error) {
	return startTerminalAppContainer(ctx, taskCtx, cmd, output, func(stage, work string) ([]string, error) {
		if err := verifyNoReparsePointOnPath(cmd.Dir); err != nil {
			return nil, err
		}
		if err := stageNodeTestInputs(ctx, cmd.Dir, work); err != nil {
			return nil, err
		}
		node := filepath.Join(stage, "node.exe")
		if err := stageNodeInterpreter(cmd.Path, node, workspaceRoot); err != nil {
			return nil, err
		}
		// Node test-worker pipes are unavailable in AppContainer. Preserve paths
		// within the private snapshot so Node does not stat inaccessible ancestors.
		return []string{node, "--preserve-symlinks", "--preserve-symlinks-main", "--test", "--test-isolation=none"}, nil
	})
}

func startTerminalAppContainer(ctx, taskCtx context.Context, cmd *exec.Cmd, output io.Writer, prepare func(stage, work string) ([]string, error)) (io.WriteCloser, func() (int, error), func(), error) {
	if err := createAppContainerProfile.Find(); err != nil {
		return nil, nil, nil, err
	}
	if err := deleteAppContainerProfile.Find(); err != nil {
		return nil, nil, nil, err
	}
	name, err := windows.UTF16PtrFromString("TTG.Terminal." + rand.Text())
	if err != nil {
		return nil, nil, nil, err
	}
	var sid *windows.SID
	hr, _, _ := createAppContainerProfile.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)),
		uintptr(unsafe.Pointer(name)), 0, 0, uintptr(unsafe.Pointer(&sid)))
	if hr != 0 || sid == nil {
		return nil, nil, nil, fmt.Errorf("create AppContainer profile: HRESULT %#x", hr)
	}
	releaseProfile := func() {
		_, _, _ = deleteAppContainerProfile.Call(uintptr(unsafe.Pointer(name)))
		_ = windows.FreeSid(sid)
	}
	stage, err := os.MkdirTemp("", "ttg-terminal-sandbox-")
	if err != nil {
		releaseProfile()
		return nil, nil, nil, err
	}
	cleanup := sync.OnceFunc(func() {
		releaseProfile()
		_ = os.RemoveAll(stage)
	})
	prepared := false
	defer func() {
		if !prepared {
			cleanup()
		}
	}()
	if err := verifyNoReparsePointOnPath(stage); err != nil {
		return nil, nil, nil, err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, nil, nil, err
	}
	sd, err := windows.SecurityDescriptorFromString(fmt.Sprintf("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;%s)(A;OICI;GRGX;;;%s)", user.User.Sid, sid))
	if err != nil {
		return nil, nil, nil, err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return nil, nil, nil, err
	}
	if err := windows.SetNamedSecurityInfo(stage, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		return nil, nil, nil, err
	}
	work := filepath.Join(stage, "workspace")
	if err := os.Mkdir(work, 0700); err != nil {
		return nil, nil, nil, err
	}
	// Windows redirects TEMP for the AppContainer into its profile under the
	// provided LocalAppData. Keep that profile under the private staging root.
	temp := filepath.Join(stage, "Packages", strings.ToLower(windows.UTF16PtrToString(name)), "AC", "Temp")
	if err := os.MkdirAll(temp, 0700); err != nil {
		return nil, nil, nil, err
	}
	tempSD, err := windows.SecurityDescriptorFromString(fmt.Sprintf(
		"D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;%s)(A;OICI;0x1301bf;;;%s)S:(ML;OICI;NW;;;LW)", user.User.Sid, sid))
	if err != nil {
		return nil, nil, nil, err
	}
	tempDACL, _, err := tempSD.DACL()
	if err != nil {
		return nil, nil, nil, err
	}
	tempLabel, _, err := tempSD.SACL()
	if err != nil {
		return nil, nil, nil, err
	}
	if err := windows.SetNamedSecurityInfo(temp, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION|windows.LABEL_SECURITY_INFORMATION,
		nil, nil, tempDACL, tempLabel); err != nil {
		return nil, nil, nil, err
	}
	argv, err := prepare(stage, work)
	if err != nil {
		return nil, nil, nil, err
	}
	appName, err := windows.UTF16PtrFromString(argv[0])
	if err != nil {
		return nil, nil, nil, err
	}
	cmdLine, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(argv))
	if err != nil {
		return nil, nil, nil, err
	}
	dir, err := windows.UTF16PtrFromString(work)
	if err != nil {
		return nil, nil, nil, err
	}
	env, err := buildUTF16EnvironmentBlock([]string{
		"SystemRoot=" + os.Getenv("SystemRoot"), "TEMP=" + temp, "TMP=" + temp,
		"APPDATA=" + stage, "LOCALAPPDATA=" + stage, "USERPROFILE=" + stage,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	prepared = true // The common runner owns cleanup from here on.
	return startWindowsTerminalChild(taskCtx, cmd, output, cleanup, func(si *syscall.StartupInfo, pi *syscall.ProcessInformation) error {
		return launchNodeAppContainer(appName, cmdLine, dir, env, sid, si, pi)
	})
}

func launchNodeAppContainer(appName, cmdLine, dir *uint16, env []uint16, sid *windows.SID, si *syscall.StartupInfo, pi *syscall.ProcessInformation) error {
	attrs, err := windows.NewProcThreadAttributeList(3)
	if err != nil {
		return err
	}
	defer attrs.Delete()
	// Winsock initialization needs its registry catalog even for an offline
	// Node process. Do not grant any network capability.
	sids, err := deriveRegistryRead()
	if err != nil {
		return err
	}
	grant := windows.SIDAndAttributes{Sid: sids, Attributes: windows.SE_GROUP_ENABLED}
	caps := appContainerCapabilities{SID: sid, Capabilities: &grant, Count: 1}
	if err := attrs.Update(procThreadAttributeSecurityCapabilities, unsafe.Pointer(&caps), unsafe.Sizeof(caps)); err != nil {
		return err
	}
	policy := uint32(allApplicationPackagesOptOut)
	if err := attrs.Update(procThreadAttributeAllApplicationPolicy, unsafe.Pointer(&policy), unsafe.Sizeof(policy)); err != nil {
		return err
	}
	handles := [...]syscall.Handle{si.StdInput, si.StdOutput}
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles), unsafe.Sizeof(handles)); err != nil {
		return err
	}
	start := windows.StartupInfoEx{StartupInfo: *(*windows.StartupInfo)(unsafe.Pointer(si)), ProcThreadAttributeList: attrs.List()}
	start.Cb = uint32(unsafe.Sizeof(start))
	child := (*windows.ProcessInformation)(unsafe.Pointer(pi))
	if err := windows.CreateProcess(appName, cmdLine, nil, nil, true,
		windows.CREATE_SUSPENDED|windows.CREATE_NO_WINDOW|windows.CREATE_UNICODE_ENVIRONMENT|windows.EXTENDED_STARTUPINFO_PRESENT,
		&env[0], dir, &start.StartupInfo, child); err != nil {
		return fmt.Errorf("create suspended Node AppContainer: %w", err)
	}
	if err := verifyNodeAppContainer(child.Process, sid, sids); err != nil {
		_ = windows.TerminateProcess(child.Process, 1)
		_ = windows.CloseHandle(child.Process)
		_ = windows.CloseHandle(child.Thread)
		return err
	}
	return nil
}

var deriveRegistryRead = sync.OnceValues(func() (*windows.SID, error) {
	if err := deriveContainerCapability.Find(); err != nil {
		return nil, err
	}
	var groups, capabilities **windows.SID
	var groupCount, capabilityCount uint32
	name, _ := windows.UTF16PtrFromString("registryRead")
	ok, _, err := deriveContainerCapability.Call(uintptr(unsafe.Pointer(name)),
		uintptr(unsafe.Pointer(&groups)), uintptr(unsafe.Pointer(&groupCount)),
		uintptr(unsafe.Pointer(&capabilities)), uintptr(unsafe.Pointer(&capabilityCount)))
	if ok == 0 {
		return nil, fmt.Errorf("derive registryRead capability: %w", err)
	}
	for _, list := range []struct {
		sids  **windows.SID
		count uint32
	}{{groups, groupCount}, {capabilities, capabilityCount}} {
		for _, sid := range unsafe.Slice(list.sids, list.count) {
			defer windows.LocalFree(windows.Handle(uintptr(unsafe.Pointer(sid))))
		}
		defer windows.LocalFree(windows.Handle(uintptr(unsafe.Pointer(list.sids))))
	}
	if capabilityCount != 1 || capabilities == nil || *capabilities == nil {
		return nil, fmt.Errorf("unexpected registryRead capability shape")
	}
	return (*capabilities).Copy()
})

func verifyNodeAppContainer(process windows.Handle, sid, registryRead *windows.SID) error {
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY|windows.TOKEN_DUPLICATE, &token); err != nil {
		return err
	}
	defer token.Close()
	var appContainer, size uint32
	if err := windows.GetTokenInformation(token, tokenIsAppContainer, (*byte)(unsafe.Pointer(&appContainer)), 4, &size); err != nil || appContainer != 1 {
		return fmt.Errorf("verify Node AppContainer token: value %d, error %v", appContainer, err)
	}
	var buffer [128]uint64
	if err := windows.GetTokenInformation(token, tokenCapabilities, (*byte)(unsafe.Pointer(&buffer[0])), uint32(unsafe.Sizeof(buffer)), &size); err != nil {
		return fmt.Errorf("verify Node AppContainer capabilities: %w", err)
	}
	groups := (*windows.Tokengroups)(unsafe.Pointer(&buffer[0]))
	if groups.GroupCount != 1 || !groups.AllGroups()[0].Sid.Equals(registryRead) {
		return fmt.Errorf("unexpected Node AppContainer capabilities")
	}
	// Compare effective access before starting user code. LPAC ignores
	// ALL APPLICATION PACKAGES while retaining the invocation's private SID.
	var impersonation windows.Token
	if err := windows.DuplicateTokenEx(token, windows.TOKEN_QUERY, nil, windows.SecurityImpersonation, windows.TokenImpersonation, &impersonation); err != nil {
		return err
	}
	defer impersonation.Close()
	for _, probe := range []struct {
		grantee string
		want    uint32
	}{{sid.String(), 1}, {"AC", 0}} {
		sd, err := windows.SecurityDescriptorFromString("O:SYG:SYD:(A;;0x1;;;WD)(A;;0x1;;;" + probe.grantee + ")")
		if err != nil {
			return err
		}
		mapping := [4]uint32{windows.FILE_GENERIC_READ, windows.FILE_GENERIC_WRITE, windows.FILE_GENERIC_EXECUTE,
			windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x1ff}
		var privileges [64]uint32
		size := uint32(unsafe.Sizeof(privileges))
		var granted, allowed uint32
		ok, _, err := checkAppContainerAccess.Call(uintptr(unsafe.Pointer(sd)), uintptr(impersonation), windows.FILE_READ_DATA,
			uintptr(unsafe.Pointer(&mapping)), uintptr(unsafe.Pointer(&privileges)), uintptr(unsafe.Pointer(&size)),
			uintptr(unsafe.Pointer(&granted)), uintptr(unsafe.Pointer(&allowed)))
		if ok == 0 {
			return fmt.Errorf("verify Node AppContainer access: %w", err)
		}
		if allowed != probe.want {
			return fmt.Errorf("Node AppContainer access differs from the requested LPAC policy")
		}
	}
	return nil
}

func stageNodeTestInputs(ctx context.Context, source, dest string) error {
	return stageOfflineTree(ctx, source, dest, func(rel string, entry fs.DirEntry) bool {
		name := strings.ToLower(entry.Name())
		return name == ".git" || name == ".ttgide"
	})
}

func stageOfflineTree(ctx context.Context, source, dest string, omit func(string, fs.DirEntry) bool) error {
	if err := verifyNoReparsePointOnPath(source); err != nil {
		return err
	}
	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer root.Close()
	remainingBytes := int64(128 << 20)
	remainingEntries := 12000
	return fs.WalkDir(root.FS(), ".", func(rel string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if omit != nil && omit(rel, entry) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		remainingEntries--
		if remainingEntries < 0 {
			return fmt.Errorf("offline execution input exceeds 12000 entries")
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if win, ok := info.Sys().(*syscall.Win32FileAttributeData); ok && win.FileAttributes&fileAttributeReparsePoint != 0 {
			return fmt.Errorf("offline execution input rejects reparse point %q", rel)
		}
		path := filepath.Join(dest, filepath.FromSlash(rel))
		if info.IsDir() {
			return os.Mkdir(path, 0700)
		}
		if !info.Mode().IsRegular() || info.Size() > remainingBytes {
			return fmt.Errorf("offline execution input cannot include %q within its file and size limits", rel)
		}
		f, err := root.Open(filepath.FromSlash(rel))
		if err != nil {
			return err
		}
		defer f.Close()
		var opened windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &opened); err != nil {
			return err
		}
		if opened.NumberOfLinks != 1 || opened.FileAttributes&(fileAttributeReparsePoint|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
			return fmt.Errorf("offline execution input is not an independent regular file: %q", rel)
		}
		n, err := writeNodeTestFile(f, path, remainingBytes)
		remainingBytes -= n
		return err
	})
}

func stageNodeInterpreter(source, dest, workspaceRoot string) error {
	if !filepath.IsAbs(source) {
		return fmt.Errorf("Node test interpreter must be an absolute host path")
	}
	f, err := os.Open(source)
	if err != nil {
		return err
	}
	defer f.Close()
	installedPath, err := terminalFilePath(f)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(workspaceRoot, installedPath); err == nil && filepath.IsLocal(rel) {
		return fmt.Errorf("sandbox requires a toolchain installed outside the workspace")
	}
	_, err = writeNodeTestFile(f, dest, 256<<20)
	return err
}

func terminalFilePath(f *os.File) (string, error) {
	// Resolve aliases such as fnm junctions from the same handle we copy.
	var path [32768]uint16
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &path[0], uint32(len(path)), 0)
	if err != nil {
		return "", fmt.Errorf("resolve installed toolchain path: %w", err)
	}
	if n == 0 || n >= uint32(len(path)) {
		return "", fmt.Errorf("invalid installed toolchain path")
	}
	return strings.TrimPrefix(windows.UTF16ToString(path[:n]), `\\?\`), nil
}

func writeNodeTestFile(source io.Reader, dest string, budget int64) (int64, error) {
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, io.LimitReader(source, budget+1))
	closeErr := f.Close()
	if err != nil {
		return n, err
	}
	if n > budget {
		return n, fmt.Errorf("Node test snapshot byte limit exceeded")
	}
	return n, closeErr
}
