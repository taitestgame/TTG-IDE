//go:build windows

package terminal

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"ttgide/internal/capabilities"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modAdvapi32                  = syscall.NewLazyDLL("advapi32.dll")
	procDuplicateTokenEx         = modAdvapi32.NewProc("DuplicateTokenEx")
	procSetTokenInformation      = modAdvapi32.NewProc("SetTokenInformation")
	procConvertStringSidToSidW   = modAdvapi32.NewProc("ConvertStringSidToSidW")
	procGetLengthSid             = modAdvapi32.NewProc("GetLengthSid")
	procConvertStringSDToSDW     = modAdvapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	procSetKernelObjectSecurity  = modAdvapi32.NewProc("SetKernelObjectSecurity")
	procCreateProcessAsUserW     = modAdvapi32.NewProc("CreateProcessAsUserW")
	modUser32                    = syscall.NewLazyDLL("user32.dll")
	procCreateDesktopW           = modUser32.NewProc("CreateDesktopW")
	modKernel32                  = syscall.NewLazyDLL("kernel32.dll")
	procLocalFree                = modKernel32.NewProc("LocalFree")
	procCreateJobObjectW         = modKernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = modKernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = modKernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject       = modKernel32.NewProc("TerminateJobObject")
	lowIntegrityDesktopMu        sync.Mutex
	lowIntegrityDesktopReady     bool
	lowIntegrityDesktopName      = `Winsta0\ttg_lowmic_sandbox`
	lowIntegrityScratchMarkedMu  sync.Mutex
	lowIntegrityScratchMarkedSet = map[string]bool{}
	forceIsolationFailMu         sync.RWMutex
	forceIsolationFailReason     string
)

const (
	securityImpersonationLevel = 2
	tokenTypePrimary           = 1
	tokenIntegrityLevelClass   = 25
	seGroupIntegrity           = 0x00000020
	labelSecurityInformation   = 0x00000010
	desktopAccessForLowLabel   = 0x01FF | 0x00080000 | 0x00040000 | 0x00020000 // DESKTOP_ALL | WRITE_OWNER | WRITE_DAC | READ_CONTROL
	createNoWindowFlag         = 0x08000000
	createUnicodeEnvFlag       = 0x00000400
	createSuspendedFlag        = 0x00000004
	tokenAllAccessForLowMIC    = syscall.TOKEN_DUPLICATE | syscall.TOKEN_ASSIGN_PRIMARY | syscall.TOKEN_QUERY | syscall.TOKEN_ADJUST_DEFAULT | syscall.TOKEN_ADJUST_SESSIONID
	jobObjectExtendedLimitInfo = 9
	jobObjectLimitKillOnClose  = 0x00002000
	fileAttributeReparsePoint  = 0x0400
)

type jobObjectBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type jobObjectIOCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobObjectExtendedLimitInformation struct {
	BasicLimitInformation jobObjectBasicLimitInformation
	IoInfo                jobObjectIOCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

func createKillOnCloseJobObject() (syscall.Handle, error) {
	h, _, err := procCreateJobObjectW.Call(0, 0)
	if h == 0 {
		return 0, fmt.Errorf("CreateJobObjectW: %v", err)
	}
	var info jobObjectExtendedLimitInformation
	info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnClose
	r, _, setErr := procSetInformationJobObject.Call(
		h,
		uintptr(jobObjectExtendedLimitInfo),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r == 0 {
		_ = syscall.CloseHandle(syscall.Handle(h))
		return 0, fmt.Errorf("SetInformationJobObject: %v", setErr)
	}
	return syscall.Handle(h), nil
}

// SanitizeChildProcessEnv strips host credentials, API keys, and TTG/Telegram secrets
// from child terminal process environments so unprivileged shell commands cannot exfiltrate them.
func SanitizeChildProcessEnv(baseEnv []string) []string {
	out := make([]string, 0, len(baseEnv))
	for _, kv := range baseEnv {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		k := strings.ToUpper(kv[:eq])
		if isSensitiveEnvKey(k) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func isSensitiveEnvKey(upperKey string) bool {
	for _, prefix := range []string{"TTG_", "TTGIDE_", "TELEGRAM_", "OPENAI_", "ANTHROPIC_", "GEMINI_", "DEEPSEEK_", "AWS_SECRET", "AWS_SESSION_TOKEN", "AZURE_CLIENT_SECRET"} {
		if strings.HasPrefix(upperKey, prefix) {
			return true
		}
	}
	for _, substr := range []string{"API_KEY", "SECRET_KEY", "ACCESS_TOKEN", "AUTH_TOKEN", "PRIVATE_KEY", "PASSWORD", "CREDENTIAL"} {
		if strings.Contains(upperKey, substr) {
			return true
		}
	}
	switch upperKey {
	case "GOOGLE_API_KEY", "GITHUB_TOKEN", "GH_TOKEN", "GITLAB_TOKEN", "NPM_TOKEN", "SLACK_TOKEN":
		return true
	}
	return false
}

func verifyNoReparsePointOnPath(target string) error {
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		return nil
	}
	cur := filepath.Clean(trimmed)
	for {
		info, err := os.Lstat(cur)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("REPARSE_POINT_BLOCKED: symlink detected at %q", cur)
			}
			if sys, ok := info.Sys().(*syscall.Win32FileAttributeData); ok && (sys.FileAttributes&fileAttributeReparsePoint) != 0 {
				return fmt.Errorf("REPARSE_POINT_BLOCKED: NTFS reparse point/junction detected at %q", cur)
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return nil
}

type sidAndAttributes struct {
	Sid        uintptr
	Attributes uint32
}

type tokenMandatoryLabel struct {
	Label sidAndAttributes
}

// SetForceTerminalIsolationFailureForTest allows deterministic unit tests to verify
// fail-closed behavior when OS-level Low-Integrity token setup fails.
func SetForceTerminalIsolationFailureForTest(reason string) {
	forceIsolationFailMu.Lock()
	forceIsolationFailReason = reason
	forceIsolationFailMu.Unlock()
}

func ensureLowIntegrityOffscreenDesktop() (string, error) {
	lowIntegrityDesktopMu.Lock()
	defer lowIntegrityDesktopMu.Unlock()
	if lowIntegrityDesktopReady {
		return lowIntegrityDesktopName, nil
	}
	sddlUTF16, err := syscall.UTF16PtrFromString("S:(ML;;NW;;;LW)")
	if err != nil {
		return "", fmt.Errorf("UTF16PtrFromString(SDDL): %w", err)
	}
	var pSD uintptr
	rSD, _, sdErr := procConvertStringSDToSDW.Call(
		uintptr(unsafe.Pointer(sddlUTF16)),
		1, // SDDL_REVISION_1
		uintptr(unsafe.Pointer(&pSD)),
		0,
	)
	if rSD == 0 || pSD == 0 {
		return "", fmt.Errorf("ConvertStringSecurityDescriptorToSecurityDescriptorW: %v", sdErr)
	}
	defer procLocalFree.Call(pSD)

	shortName, err := syscall.UTF16PtrFromString("ttg_lowmic_sandbox")
	if err != nil {
		return "", err
	}
	hDesk, _, dErr := procCreateDesktopW.Call(
		uintptr(unsafe.Pointer(shortName)),
		0,
		0,
		0,
		uintptr(desktopAccessForLowLabel),
		0,
	)
	if hDesk == 0 {
		return "", fmt.Errorf("CreateDesktopW(ttg_lowmic_sandbox): %v", dErr)
	}
	rSec, _, sErr := procSetKernelObjectSecurity.Call(
		hDesk,
		uintptr(labelSecurityInformation),
		pSD,
	)
	if rSec == 0 {
		return "", fmt.Errorf("SetKernelObjectSecurity(LABEL_SECURITY_INFORMATION): %v", sErr)
	}
	// Keep hDesk open for process lifetime so Winsta0\ttg_lowmic_sandbox remains valid for isolated child processes
	// while keeping the user's Default Medium-Integrity desktop strictly isolated from UIPI/hook access.
	lowIntegrityDesktopReady = true
	return lowIntegrityDesktopName, nil
}

func createWindowsLowIntegrityToken() (syscall.Token, error) {
	forceIsolationFailMu.RLock()
	forced := forceIsolationFailReason
	forceIsolationFailMu.RUnlock()
	if forced != "" {
		return 0, fmt.Errorf("TERMINAL_ISOLATION_UNSUPPORTED: %s", forced)
	}

	var curTok syscall.Token
	proc, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0, fmt.Errorf("GetCurrentProcess: %w", err)
	}
	if err := syscall.OpenProcessToken(proc, tokenAllAccessForLowMIC, &curTok); err != nil {
		return 0, fmt.Errorf("OpenProcessToken: %w", err)
	}
	defer curTok.Close()

	var dupTok syscall.Token
	r1, _, dupErr := procDuplicateTokenEx.Call(
		uintptr(curTok),
		uintptr(0x02000000), // MAXIMUM_ALLOWED
		0,
		uintptr(securityImpersonationLevel),
		uintptr(tokenTypePrimary),
		uintptr(unsafe.Pointer(&dupTok)),
	)
	if r1 == 0 {
		return 0, fmt.Errorf("DuplicateTokenEx: %v", dupErr)
	}

	// S-1-16-4096 = Mandatory Label\Low Mandatory Level (NT Kernel blocks writes to Medium+ objects via SeAccessCheck).
	lowSidStr, err := syscall.UTF16PtrFromString("S-1-16-4096")
	if err != nil {
		dupTok.Close()
		return 0, fmt.Errorf("UTF16PtrFromString: %w", err)
	}
	var pSid uintptr
	rSid, _, sidErr := procConvertStringSidToSidW.Call(
		uintptr(unsafe.Pointer(lowSidStr)),
		uintptr(unsafe.Pointer(&pSid)),
	)
	if rSid == 0 || pSid == 0 {
		dupTok.Close()
		return 0, fmt.Errorf("ConvertStringSidToSidW: %v", sidErr)
	}
	defer procLocalFree.Call(pSid)

	sidLen, _, _ := procGetLengthSid.Call(pSid)
	if sidLen == 0 {
		dupTok.Close()
		return 0, fmt.Errorf("GetLengthSid returned 0")
	}

	tml := tokenMandatoryLabel{
		Label: sidAndAttributes{
			Sid:        pSid,
			Attributes: seGroupIntegrity,
		},
	}
	totalLen := uint32(unsafe.Sizeof(tml)) + uint32(sidLen)
	rSet, _, setErr := procSetTokenInformation.Call(
		uintptr(dupTok),
		uintptr(tokenIntegrityLevelClass),
		uintptr(unsafe.Pointer(&tml)),
		uintptr(totalLen),
	)
	if rSet == 0 {
		dupTok.Close()
		return 0, fmt.Errorf("SetTokenInformation(TokenIntegrityLevel): %v", setErr)
	}
	return dupTok, nil
}

func markDirLowIntegrityInheritable(dir string) error {
	cleaned := filepath.Clean(strings.TrimSpace(dir))
	if cleaned == "" {
		return fmt.Errorf("empty directory for low-integrity label")
	}
	if err := os.MkdirAll(cleaned, 0700); err != nil {
		return err
	}
	cmd := exec.Command("icacls", cleaned, "/setintegritylevel", "(OI)(CI)L")
	capabilities.HideWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("icacls low-integrity label failed for %s: %v (%s)", cleaned, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// markFileLowIntegrity applies a non-inheritable Low Mandatory Integrity label (L) to a
// single host-precreated regular output file strictly inside projectRoot (without lowering
// the integrity level of projectRoot or any sibling source/oracle file).
func markFileLowIntegrity(filePath, projectRoot string) error {
	cleaned := filepath.Clean(strings.TrimSpace(filePath))
	cleanRoot := filepath.Clean(strings.TrimSpace(projectRoot))
	if cleaned == "" || cleanRoot == "" {
		return fmt.Errorf("empty file or projectRoot for single-file low-integrity label")
	}
	rel, err := filepath.Rel(cleanRoot, cleaned)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("refusing to grant low-integrity label outside projectRoot: %s", cleaned)
	}
	if err := verifyNoReparsePointOnPath(cleaned); err != nil {
		return err
	}
	linfo, err := os.Lstat(cleaned)
	if err != nil || !linfo.Mode().IsRegular() {
		return fmt.Errorf("allowed output file must exist as a regular file before launch: %s (%v)", cleaned, err)
	}
	cmd := exec.Command("icacls", cleaned, "/setintegritylevel", "L")
	capabilities.HideWindow(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("icacls single-file low-integrity label failed for %s: %v (%s)", cleaned, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func ensureSessionScratchLowIntegrity(scratchDir, projectRoot string) error {
	cleaned := filepath.Clean(strings.TrimSpace(scratchDir))
	if cleaned == "" {
		return nil
	}
	slashLower := strings.ToLower(filepath.ToSlash(cleaned))
	if !strings.Contains(slashLower, "/.ttgide/assistant/workspace/sessions/") {
		return fmt.Errorf("refusing to grant low-integrity write label outside isolated session scratch: %s", cleaned)
	}
	if projectRoot != "" && strings.EqualFold(cleaned, filepath.Clean(projectRoot)) {
		return fmt.Errorf("refusing to lower integrity level of project root: %s", cleaned)
	}
	lowIntegrityScratchMarkedMu.Lock()
	already := lowIntegrityScratchMarkedSet[slashLower]
	lowIntegrityScratchMarkedMu.Unlock()
	if already {
		return nil
	}
	if err := markDirLowIntegrityInheritable(cleaned); err != nil {
		return err
	}
	lowIntegrityScratchMarkedMu.Lock()
	lowIntegrityScratchMarkedSet[slashLower] = true
	lowIntegrityScratchMarkedMu.Unlock()
	return nil
}

var (
	sharedLowGoCacheMu  sync.Mutex
	sharedLowGoCacheDir string
)

func ensureSharedLowIntegrityGoCache(fallbackParent string) string {
	sharedLowGoCacheMu.Lock()
	defer sharedLowGoCacheMu.Unlock()
	if sharedLowGoCacheDir != "" {
		if info, err := os.Stat(sharedLowGoCacheDir); err == nil && info.IsDir() {
			return sharedLowGoCacheDir
		}
	}
	cand := filepath.Join(os.TempDir(), "ttg_lowmic_shared_gocache")
	if err := markDirLowIntegrityInheritable(cand); err == nil {
		sharedLowGoCacheDir = cand
		return cand
	}
	fallback := filepath.Join(fallbackParent, "gocache")
	_ = os.MkdirAll(fallback, 0700)
	return fallback
}

func buildCommandLineUTF16(cmd *exec.Cmd) (*uint16, error) {
	if cmd.SysProcAttr != nil && strings.TrimSpace(cmd.SysProcAttr.CmdLine) != "" {
		return syscall.UTF16PtrFromString(cmd.SysProcAttr.CmdLine)
	}
	var b strings.Builder
	for i, arg := range cmd.Args {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(syscall.EscapeArg(arg))
	}
	return syscall.UTF16PtrFromString(b.String())
}

func buildUTF16EnvironmentBlock(env []string) ([]uint16, error) {
	var total int
	for _, entry := range env {
		total += len(entry) + 1
	}
	out := make([]uint16, 0, total+2)
	for _, entry := range env {
		if strings.IndexByte(entry, 0) >= 0 {
			continue
		}
		u, err := syscall.UTF16FromString(entry)
		if err != nil {
			return nil, err
		}
		out = append(out, u...)
	}
	out = append(out, 0)
	if len(out) == 1 {
		out = append(out, 0)
	}
	return out, nil
}

// startReadOnlyProjectProcess launches cmd under a Windows Low Mandatory Integrity Token
// (S-1-16-4096) attached to an isolated Low-Integrity offscreen desktop (Winsta0\ttg_lowmic_sandbox)
// and an ephemeral Low-Integrity temp/cache directory. The NT kernel (SeAccessCheck) denies all
// writes/deletes/renames to Medium-Integrity project files before a single byte reaches disk,
// while read-only verification tools (`go test`, `node --test`, `python`, `powershell`, `git status`)
// initialize and execute cleanly. If OS isolation cannot be established, it fails closed BEFORE launch.
func startReadOnlyProjectProcess(
	taskCtx context.Context,
	cmd *exec.Cmd,
	output io.Writer,
	projectRoot, allowedScratchDir string,
	allowedOutputFile ...string,
) (stdinPipe io.WriteCloser, waitFn func() (int, error), cleanupFn func(), err error) {
	lowTok, tokErr := createWindowsLowIntegrityToken()
	if tokErr != nil {
		return nil, nil, nil, fmt.Errorf("TERMINAL_ISOLATION_UNSUPPORTED: failed to create Windows Low-Integrity process token: %w", tokErr)
	}
	deskFullName, deskErr := ensureLowIntegrityOffscreenDesktop()
	if deskErr != nil {
		_ = lowTok.Close()
		return nil, nil, nil, fmt.Errorf("TERMINAL_ISOLATION_UNSUPPORTED: failed to initialize isolated Low-Integrity desktop: %w", deskErr)
	}

	ephemeralTmp, tmpErr := os.MkdirTemp("", "ttg_lowmic_*")
	if tmpErr != nil {
		_ = lowTok.Close()
		return nil, nil, nil, fmt.Errorf("TERMINAL_ISOLATION_UNSUPPORTED: failed to allocate isolated temp directory: %w", tmpErr)
	}
	if aclErr := markDirLowIntegrityInheritable(ephemeralTmp); aclErr != nil {
		_ = lowTok.Close()
		_ = os.RemoveAll(ephemeralTmp)
		return nil, nil, nil, fmt.Errorf("TERMINAL_ISOLATION_UNSUPPORTED: %w", aclErr)
	}

	goTmp := filepath.Join(ephemeralTmp, "gotmp")
	goCache := ensureSharedLowIntegrityGoCache(ephemeralTmp)
	npmCache := filepath.Join(ephemeralTmp, "npmcache")
	_ = os.MkdirAll(goTmp, 0700)
	_ = os.MkdirAll(npmCache, 0700)

	if strings.TrimSpace(allowedScratchDir) != "" {
		if scrErr := ensureSessionScratchLowIntegrity(allowedScratchDir, projectRoot); scrErr != nil {
			_ = lowTok.Close()
			_ = os.RemoveAll(ephemeralTmp)
			return nil, nil, nil, fmt.Errorf("TERMINAL_ISOLATION_UNSUPPORTED: %w", scrErr)
		}
	}
	if len(allowedOutputFile) > 0 && strings.TrimSpace(allowedOutputFile[0]) != "" {
		if fErr := markFileLowIntegrity(allowedOutputFile[0], projectRoot); fErr != nil {
			_ = lowTok.Close()
			_ = os.RemoveAll(ephemeralTmp)
			return nil, nil, nil, fmt.Errorf("TERMINAL_ISOLATION_UNSUPPORTED: %w", fErr)
		}
	}

	var cleanOnce sync.Once
	cleanup := func() {
		cleanOnce.Do(func() {
			_ = lowTok.Close()
			_ = os.RemoveAll(ephemeralTmp)
		})
	}

	exePath := cmd.Path
	if !filepath.IsAbs(exePath) {
		if resolved, lpErr := exec.LookPath(exePath); lpErr == nil {
			exePath = resolved
			cmd.Path = resolved
		}
	}
	appUTF16, appErr := syscall.UTF16PtrFromString(exePath)
	if appErr != nil {
		cleanup()
		return nil, nil, nil, appErr
	}
	cmdLineUTF16, clErr := buildCommandLineUTF16(cmd)
	if clErr != nil {
		cleanup()
		return nil, nil, nil, clErr
	}
	var dirUTF16 *uint16
	if strings.TrimSpace(cmd.Dir) != "" {
		dPtr, dErr := syscall.UTF16PtrFromString(cmd.Dir)
		if dErr != nil {
			cleanup()
			return nil, nil, nil, dErr
		}
		dirUTF16 = dPtr
	}
	deskUTF16, dkErr := syscall.UTF16PtrFromString(deskFullName)
	if dkErr != nil {
		cleanup()
		return nil, nil, nil, dkErr
	}

	if err := verifyNoReparsePointOnPath(cmd.Dir); err != nil {
		cleanup()
		return nil, nil, nil, fmt.Errorf("TERMINAL_ISOLATION_UNSUPPORTED: %w", err)
	}
	if err := verifyNoReparsePointOnPath(ephemeralTmp); err != nil {
		cleanup()
		return nil, nil, nil, fmt.Errorf("TERMINAL_ISOLATION_UNSUPPORTED: %w", err)
	}

	baseEnv := cmd.Env
	if len(baseEnv) == 0 {
		baseEnv = os.Environ()
	}
	baseEnv = SanitizeChildProcessEnv(baseEnv)
	filtered := make([]string, 0, len(baseEnv)+6)
	for _, kv := range baseEnv {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		k := strings.ToUpper(kv[:eq])
		switch k {
		case "TMP", "TEMP", "TMPDIR", "GOTMPDIR", "GOCACHE", "NPM_CONFIG_CACHE":
			continue
		}
		filtered = append(filtered, kv)
	}
	filtered = append(filtered,
		"TMP="+ephemeralTmp,
		"TEMP="+ephemeralTmp,
		"TMPDIR="+ephemeralTmp,
		"GOTMPDIR="+goTmp,
		"GOCACHE="+goCache,
		"NPM_CONFIG_CACHE="+npmCache,
	)
	envBlock, envErr := buildUTF16EnvironmentBlock(filtered)
	if envErr != nil {
		cleanup()
		return nil, nil, nil, envErr
	}

	return startWindowsTerminalChild(taskCtx, cmd, output, cleanup, func(si *syscall.StartupInfo, pi *syscall.ProcessInformation) error {
		si.Desktop = deskUTF16
		ok, _, createErr := procCreateProcessAsUserW.Call(
			uintptr(lowTok), uintptr(unsafe.Pointer(appUTF16)), uintptr(unsafe.Pointer(cmdLineUTF16)),
			0, 0, 1, uintptr(createNoWindowFlag|createUnicodeEnvFlag|createSuspendedFlag),
			uintptr(unsafe.Pointer(&envBlock[0])), uintptr(unsafe.Pointer(dirUTF16)),
			uintptr(unsafe.Pointer(si)), uintptr(unsafe.Pointer(pi)),
		)
		runtime.KeepAlive(envBlock)
		runtime.KeepAlive(appUTF16)
		runtime.KeepAlive(cmdLineUTF16)
		runtime.KeepAlive(dirUTF16)
		runtime.KeepAlive(deskUTF16)
		if ok == 0 {
			return fmt.Errorf("CreateProcessAsUserW(LowIntegrity): %w", createErr)
		}
		return nil
	})
}

func startTrustedDeveloperProcess(taskCtx context.Context, cmd *exec.Cmd, output io.Writer) (io.WriteCloser, func() (int, error), func(), error) {
	if err := taskCtx.Err(); err != nil {
		return nil, nil, nil, err
	}
	if windows.GetCurrentProcessToken().IsElevated() {
		return nil, nil, nil, fmt.Errorf("Trusted Developer requires a non-elevated IDE")
	}
	app, err := windows.UTF16PtrFromString(cmd.Path)
	if err != nil {
		return nil, nil, nil, err
	}
	line := windows.ComposeCommandLine(cmd.Args)
	if cmd.SysProcAttr != nil && cmd.SysProcAttr.CmdLine != "" {
		line = cmd.SysProcAttr.CmdLine
	}
	command, err := windows.UTF16PtrFromString(line)
	if err != nil {
		return nil, nil, nil, err
	}
	dir, err := windows.UTF16PtrFromString(cmd.Dir)
	if err != nil {
		return nil, nil, nil, err
	}
	env, err := buildUTF16EnvironmentBlock(cmd.Env)
	if err != nil {
		return nil, nil, nil, err
	}
	return startWindowsTerminalChild(taskCtx, cmd, output, func() {}, func(si *syscall.StartupInfo, pi *syscall.ProcessInformation) error {
		attrs, err := windows.NewProcThreadAttributeList(1)
		if err != nil {
			return err
		}
		defer attrs.Delete()
		handles := [...]syscall.Handle{si.StdInput, si.StdOutput}
		if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles), unsafe.Sizeof(handles)); err != nil {
			return err
		}
		start := windows.StartupInfoEx{StartupInfo: *(*windows.StartupInfo)(unsafe.Pointer(si)), ProcThreadAttributeList: attrs.List()}
		start.Cb = uint32(unsafe.Sizeof(start))
		return windows.CreateProcess(app, command, nil, nil, true,
			windows.CREATE_SUSPENDED|windows.CREATE_NO_WINDOW|windows.CREATE_UNICODE_ENVIRONMENT|windows.EXTENDED_STARTUPINFO_PRESENT,
			&env[0], dir, &start.StartupInfo, (*windows.ProcessInformation)(unsafe.Pointer(pi)))
	})
}

// The launcher creates a suspended process. Every terminal sandbox shares the
// same job ownership, stream capture, cancellation and exit handling.
func startWindowsTerminalChild(
	taskCtx context.Context, cmd *exec.Cmd, output io.Writer, cleanup func(),
	launch func(*syscall.StartupInfo, *syscall.ProcessInformation) error,
) (io.WriteCloser, func() (int, error), func(), error) {
	inRead, inWrite, pErr1 := os.Pipe()
	if pErr1 != nil {
		cleanup()
		return nil, nil, nil, pErr1
	}
	outRead, outWrite, pErr2 := os.Pipe()
	if pErr2 != nil {
		_ = inRead.Close()
		_ = inWrite.Close()
		cleanup()
		return nil, nil, nil, pErr2
	}

	var pi syscall.ProcessInformation
	syscall.ForkLock.Lock()
	_ = syscall.SetHandleInformation(syscall.Handle(inRead.Fd()), syscall.HANDLE_FLAG_INHERIT, syscall.HANDLE_FLAG_INHERIT)
	_ = syscall.SetHandleInformation(syscall.Handle(outWrite.Fd()), syscall.HANDLE_FLAG_INHERIT, syscall.HANDLE_FLAG_INHERIT)

	var si syscall.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = syscall.STARTF_USESTDHANDLES | syscall.STARTF_USESHOWWINDOW
	si.ShowWindow = syscall.SW_HIDE
	si.StdInput = syscall.Handle(inRead.Fd())
	si.StdOutput = syscall.Handle(outWrite.Fd())
	si.StdErr = syscall.Handle(outWrite.Fd())

	createErr := launch(&si, &pi)
	_ = syscall.SetHandleInformation(syscall.Handle(inRead.Fd()), syscall.HANDLE_FLAG_INHERIT, 0)
	_ = syscall.SetHandleInformation(syscall.Handle(outWrite.Fd()), syscall.HANDLE_FLAG_INHERIT, 0)
	syscall.ForkLock.Unlock()

	_ = inRead.Close()
	_ = outWrite.Close()

	if createErr != nil {
		_ = inWrite.Close()
		_ = outRead.Close()
		cleanup()
		return nil, nil, nil, createErr
	}
	jobHandle, jobErr := createKillOnCloseJobObject()
	if jobErr != nil {
		_ = inWrite.Close()
		_ = outRead.Close()
		_ = syscall.TerminateProcess(pi.Process, 1)
		_ = syscall.CloseHandle(pi.Process)
		_ = syscall.CloseHandle(pi.Thread)
		cleanup()
		return nil, nil, nil, fmt.Errorf("TERMINAL_ISOLATION_UNSUPPORTED: %w", jobErr)
	}
	if rAssign, _, aErr := procAssignProcessToJobObject.Call(uintptr(jobHandle), uintptr(pi.Process)); rAssign == 0 {
		_ = syscall.TerminateProcess(pi.Process, 1)
		_ = syscall.CloseHandle(jobHandle)
		_ = syscall.CloseHandle(pi.Process)
		_ = syscall.CloseHandle(pi.Thread)
		_ = inWrite.Close()
		_ = outRead.Close()
		cleanup()
		return nil, nil, nil, fmt.Errorf("TERMINAL_ISOLATION_UNSUPPORTED: AssignProcessToJobObject: %v", aErr)
	}
	if taskCtx != nil && taskCtx.Err() != nil {
		_ = syscall.CloseHandle(jobHandle)
		_ = syscall.CloseHandle(pi.Process)
		_ = syscall.CloseHandle(pi.Thread)
		_ = inWrite.Close()
		_ = outRead.Close()
		cleanup()
		return nil, nil, nil, taskCtx.Err()
	}
	// Record the process while its thread is still suspended. Quick commands
	// can exit before FindProcess runs if we resume them first.
	proc, findErr := os.FindProcess(int(pi.ProcessId))
	if findErr == nil {
		_, findErr = windows.ResumeThread(windows.Handle(pi.Thread))
	}
	if findErr != nil {
		if proc != nil {
			_ = proc.Release()
		}
		_ = syscall.CloseHandle(jobHandle)
		_ = syscall.CloseHandle(pi.Process)
		_ = syscall.CloseHandle(pi.Thread)
		_ = inWrite.Close()
		_ = outRead.Close()
		cleanup()
		return nil, nil, nil, fmt.Errorf("TERMINAL_ISOLATION_UNSUPPORTED: attach process observation or resume thread: %w", findErr)
	}
	_ = syscall.CloseHandle(pi.Thread)
	cmd.Process = proc

	copyDone := make(chan struct{})
	go func() {
		defer close(copyDone)
		if output != nil {
			_, _ = io.Copy(output, outRead)
		}
		_ = outRead.Close()
	}()

	var handleMu sync.Mutex
	procHandleClosed := false
	jobClosed := false
	closeJob := func() {
		handleMu.Lock()
		if !jobClosed {
			jobClosed = true
			_, _, _ = procTerminateJobObject.Call(uintptr(jobHandle), 1)
			_ = syscall.CloseHandle(jobHandle)
		}
		handleMu.Unlock()
	}

	procDone := make(chan struct{})
	if taskCtx != nil {
		go func() {
			select {
			case <-taskCtx.Done():
				closeJob()
				handleMu.Lock()
				if !procHandleClosed {
					_ = syscall.TerminateProcess(pi.Process, 1)
				}
				handleMu.Unlock()
			case <-procDone:
			}
		}()
	}

	wait := func() (int, error) {
		defer cleanup()
		status, waitErr := syscall.WaitForSingleObject(pi.Process, syscall.INFINITE)
		var exitCode uint32
		exitErr := syscall.GetExitCodeProcess(pi.Process, &exitCode)
		// Synchronize cancellation goroutine before closing Win32 handles.
		close(procDone)
		closeJob()
		handleMu.Lock()
		if !procHandleClosed {
			procHandleClosed = true
			_ = syscall.CloseHandle(pi.Process)
		}
		handleMu.Unlock()
		<-copyDone
		if waitErr != nil || status != syscall.WAIT_OBJECT_0 || exitErr != nil {
			return -1, fmt.Errorf("could not observe sandboxed process exit: wait status %#x, wait error %v, exit error %v", status, waitErr, exitErr)
		}
		code := int(exitCode)
		if code != 0 {
			return code, fmt.Errorf("exit status %d", code)
		}
		return 0, nil
	}

	return inWrite, wait, cleanup, nil
}
