//go:build windows

package terminal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

func userPTYSize(cols, rows int) (windows.Coord, error) {
	if cols < 2 || cols > 500 || rows < 2 || rows > 300 {
		return windows.Coord{}, errors.New("terminal size is out of range")
	}
	return windows.Coord{X: int16(cols), Y: int16(rows)}, nil
}

func StartUserPTY(directory string, cols, rows int) (*UserPTY, error) {
	size, err := userPTYSize(cols, rows)
	if err != nil {
		return nil, err
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	shell := filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe")
	exe, err := windows.UTF16PtrFromString(shell)
	if err != nil {
		return nil, err
	}
	// The default PSReadLine history is shared across PowerShell processes. Keep tab history in memory
	// and disable predictions so typing in one tab cannot surface commands from another tab.
	const configureLineEditor = "$option = Get-Command Set-PSReadLineOption -ErrorAction SilentlyContinue; " +
		"if ($option) { Set-PSReadLineOption -HistorySaveStyle SaveNothing " +
		"-HistorySavePath ([IO.Path]::Combine([IO.Path]::GetTempPath(), 'ttg-pty-' + [guid]::NewGuid().ToString('N') + '.history')); " +
		"if ($option.Parameters.ContainsKey('PredictionSource')) { Set-PSReadLineOption -PredictionSource None } }; Remove-Variable option -ErrorAction SilentlyContinue"
	command, err := windows.UTF16FromString(windows.ComposeCommandLine([]string{shell, "-NoLogo", "-NoProfile", "-NoExit", "-Command", configureLineEditor}))
	if err != nil {
		return nil, err
	}
	cwd, err := windows.UTF16PtrFromString(directory)
	if err != nil {
		return nil, err
	}

	var inputRead, inputWrite, outputRead, outputWrite windows.Handle
	if err := windows.CreatePipe(&inputRead, &inputWrite, nil, 0); err != nil {
		return nil, err
	}
	defer windows.CloseHandle(inputRead)
	input := os.NewFile(uintptr(inputWrite), "ConPTY input")
	keep := false
	defer func() {
		if !keep {
			_ = input.Close()
		}
	}()
	if err := windows.CreatePipe(&outputRead, &outputWrite, nil, 0); err != nil {
		return nil, err
	}
	output := os.NewFile(uintptr(outputRead), "ConPTY output")
	defer func() {
		if outputWrite != 0 {
			_ = windows.CloseHandle(outputWrite)
		}
		if !keep {
			_ = output.Close()
		}
	}()

	var console windows.Handle
	if err := windows.CreatePseudoConsole(size, inputRead, outputWrite, 0, &console); err != nil {
		return nil, fmt.Errorf("create Windows pseudoconsole: %w", err)
	}
	defer func() {
		if !keep {
			_ = output.Close()
			windows.ClosePseudoConsole(console)
		}
	}()
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return nil, err
	}
	defer attrs.Delete()
	// This attribute takes the HPCON value directly. Interpret the pointer-sized
	// handle as a pointer without uintptr-to-pointer arithmetic.
	consoleValue := *(*unsafe.Pointer)(unsafe.Pointer(&console))
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, consoleValue, unsafe.Sizeof(console)); err != nil {
		return nil, err
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	// Explicitly leave standard handles empty so redirected parent handles do not leak into the shell.
	si.Flags = windows.STARTF_USESTDHANDLES
	jobHandle, err := createKillOnCloseJobObject()
	if err != nil {
		return nil, err
	}
	job := windows.Handle(jobHandle)
	defer func() {
		if !keep {
			_ = windows.CloseHandle(job)
		}
	}()

	var pi windows.ProcessInformation
	if err := windows.CreateProcess(exe, &command[0], nil, nil, false,
		windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_SUSPENDED, nil, cwd, &si.StartupInfo, &pi); err != nil {
		return nil, err
	}
	defer windows.CloseHandle(pi.Thread)
	defer func() {
		if !keep {
			_ = windows.TerminateProcess(pi.Process, 1)
			_ = windows.CloseHandle(pi.Process)
		}
	}()
	if err := windows.AssignProcessToJobObject(job, pi.Process); err != nil {
		return nil, fmt.Errorf("attach interactive terminal to Job Object: %w", err)
	}
	_ = windows.CloseHandle(outputWrite)
	outputWrite = 0

	p := &UserPTY{pid: int(pi.ProcessId), input: make(chan string, 32), done: make(chan struct{})}
	var consoleMu sync.Mutex
	var stopOnce sync.Once
	stopped := make(chan struct{})
	p.stop = func() {
		stopOnce.Do(func() {
			close(stopped)
			_ = windows.CloseHandle(job)
			_ = input.Close()
			consoleMu.Lock()
			windows.ClosePseudoConsole(console)
			console = 0
			consoleMu.Unlock()
		})
	}
	p.resize = func(cols, rows int) error {
		next, err := userPTYSize(cols, rows)
		if err != nil {
			return err
		}
		consoleMu.Lock()
		defer consoleMu.Unlock()
		if console == 0 {
			return errors.New("terminal has exited")
		}
		return windows.ResizePseudoConsole(console, next)
	}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		defer output.Close()
		buf := make([]byte, 8192)
		for {
			n, err := output.Read(buf)
			if n > 0 {
				p.appendOutput(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		_ = output.Close()
		return nil, err
	}
	keep = true
	go func() {
		for {
			select {
			case <-stopped:
				return
			case data := <-p.input:
				if _, err := input.WriteString(data); err != nil {
					p.stop()
					return
				}
			}
		}
	}()
	go func() {
		_, waitErr := windows.WaitForSingleObject(pi.Process, windows.INFINITE)
		var code uint32
		if waitErr == nil {
			waitErr = windows.GetExitCodeProcess(pi.Process, &code)
		}
		_ = windows.CloseHandle(pi.Process)
		p.stop()
		<-drained
		p.mu.Lock()
		p.finished, p.exitCode = true, code
		if waitErr != nil {
			p.readErr = waitErr.Error()
		}
		p.mu.Unlock()
		close(p.done)
	}()
	return p, nil
}

func startAgentPTY(directory string) (*UserPTY, error) {
	if windows.GetCurrentProcessToken().IsElevated() {
		return nil, fmt.Errorf("Trusted Developer requires a non-elevated IDE")
	}
	return StartUserPTY(directory, 120, 32)
}
