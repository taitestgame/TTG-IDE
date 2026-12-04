//go:build windows

package main

import (
	"debug/pe"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"

	"github.com/wailsapp/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"ttgide/internal/capabilities"
)

const evergreenClientState = `Software\Microsoft\EdgeUpdate\ClientState\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}`

func selectWebviewBrowserPath(executable string) (string, error) {
	var registered []string
	// Wails' Go loader checks the machine installation before the user installation.
	for _, root := range []registry.Key{registry.LOCAL_MACHINE, registry.CURRENT_USER} {
		key, err := registry.OpenKey(root, evergreenClientState, registry.QUERY_VALUE|registry.WOW64_32KEY)
		if err != nil {
			continue
		}
		path, _, err := key.GetStringValue("EBWebView")
		_ = key.Close()
		if err == nil && path != "" {
			registered = append(registered, path)
		}
	}
	return chooseWebviewRuntime(executable, registered, webviewloader.GetAvailableCoreWebView2BrowserVersionString)
}

func chooseWebviewRuntime(executable string, registered []string, version func(string) (string, error)) (string, error) {
	for _, folder := range registered {
		// The first installed client DLL is the one Wails would load. If that
		// registration is broken once the DLL is found, use the fixed runtime.
		client, err := webviewClientDLL(folder)
		if err != nil {
			break
		}
		if _, err := os.Stat(client); os.IsNotExist(err) {
			continue
		}
		if err := validateWebviewRuntime(folder, version); err == nil {
			if err := validateWebviewVersion("", version); err == nil {
				return "", nil
			}
		}
		break
	}

	fixed := filepath.Join(filepath.Dir(executable), "WebView2")
	if err := validateWebviewRuntime(fixed, version); err != nil {
		return "", fmt.Errorf("WebView2 hệ thống không khả dụng. Hãy giải nén đầy đủ gói TTG IDE, gồm thư mục WebView2 cạnh EXE (%w)", err)
	}
	return fixed, nil
}

func webviewClientDLL(folder string) (string, error) {
	if len(filepath.VolumeName(folder)) != 2 {
		return "", errors.New("WebView2 phải nằm trên ổ đĩa cục bộ")
	}
	if err := capabilities.ValidateLocalStoragePath(folder); err != nil {
		return "", err
	}
	var arch string
	switch runtime.GOARCH {
	case "amd64":
		arch = "x64"
	case "386":
		arch = "x86"
	case "arm64":
		arch = "arm64"
	default:
		return "", fmt.Errorf("kiến trúc WebView2 không được hỗ trợ: %s", runtime.GOARCH)
	}
	return filepath.Join(folder, "EBWebView", arch, "EmbeddedBrowserWebView.dll"), nil
}

func validateWebviewRuntime(folder string, version func(string) (string, error)) error {
	client, err := webviewClientDLL(folder)
	if err != nil {
		return err
	}
	machine := map[string]uint16{"amd64": pe.IMAGE_FILE_MACHINE_AMD64, "386": pe.IMAGE_FILE_MACHINE_I386, "arm64": pe.IMAGE_FILE_MACHINE_ARM64}[runtime.GOARCH]
	for _, file := range []string{filepath.Join(folder, "msedgewebview2.exe"), client} {
		if err := capabilities.ValidateLocalStoragePath(file); err != nil {
			return err
		}
		info, err := os.Stat(file)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("thiếu tệp runtime %s", filepath.Base(file))
		}
		header, err := pe.Open(file)
		if err != nil {
			return fmt.Errorf("tệp runtime không hợp lệ: %s", filepath.Base(file))
		}
		validMachine := header.Machine == machine
		_ = header.Close()
		if !validMachine {
			return fmt.Errorf("sai kiến trúc runtime: %s", filepath.Base(file))
		}
	}
	return validateWebviewVersion(folder, version)
}

func validateWebviewVersion(folder string, version func(string) (string, error)) error {
	installed, err := version(folder)
	if err != nil || installed == "" {
		return errors.New("không đọc được phiên bản WebView2")
	}
	// Match the minimum supported by the current Wails v2 dependency.
	order, err := webviewloader.CompareBrowserVersions(installed, "94.0.992.31")
	if err != nil || order < 0 {
		return errors.New("phiên bản WebView2 không tương thích")
	}
	return nil
}

func reportWebviewStartupError(err error) {
	fmt.Fprintln(os.Stderr, err)
	title, _ := windows.UTF16PtrFromString("TTG IDE")
	message, _ := windows.UTF16PtrFromString(err.Error())
	windows.NewLazySystemDLL("user32.dll").NewProc("MessageBoxW").Call(
		0, uintptr(unsafe.Pointer(message)), uintptr(unsafe.Pointer(title)), 0x10,
	)
}
