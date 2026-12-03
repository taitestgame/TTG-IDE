// ============================================================================
// TỆP: main.go
// MỤC ĐÍCH: Điểm khởi chạy ứng dụng TTG-IDE (Wails v2), nhúng gói giao diện
//           React và khởi tạo cửa sổ chính cùng hộp cát thực thi mã con.
// ============================================================================

package main

import (
	"context"
	"embed"
	"fmt"
	"os"
	"path/filepath"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
)

// Nhúng toàn bộ thư mục bundle frontend/dist vào binary thực thi
//
//go:embed all:frontend/dist
var assets embed.FS

// [main] Tác dụng: Xử lý nghiệp vụ main | Gọi tới: os.Exit, agent.RunGoCodeKernelChild, os.Setenv, os.Getenv, os.Getpid, os.MkdirAll, NewApp, wails.Run, println.
func main() {
	if len(os.Args) > 1 && os.Args[1] == "--ttgide-go-code-kernel" {
		os.Exit(agent.RunGoCodeKernelChild())
	}
	if err := prepareRuntimeEnvironment(); err != nil {
		fmt.Fprintln(os.Stderr, "runtime environment rejected:", err)
		return
	}

	// Cấu hình tối ưu Chromium / WebView2:
	// - js-flags --max-old-space-size=384: Ngăn chặn GC giật lag/đơ giao diện khi xử lý file và chat
	// - Bỏ --renderer-process-limit=1 để Web Workers (Monaco tokenizer/language services) không nghẽn luồng DOM chính
	// - Cho phép GPU shader cache để tránh CPU phải biên dịch lại shader liên tục gây giật khung hình
	// - Tắt telemetry & background networking không cần thiết
	os.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS",
		"--js-flags=\"--max-old-space-size=384\" "+
			"--disable-features=Translate,OptimizationHints,MediaRouter,CalculateNativeWinOcclusion,AudioServiceOutOfProcess "+
			"--disk-cache-size=33554432 "+
			"--disable-background-networking "+
			"--disable-component-update")

	// Đường dẫn lưu trữ User Data cô lập cho WebView2 tại %APPDATA%\TaitestgameIDE\wv2_profiles\p_<pid>
	// Đảm bảo không bao giờ bị lỗi 800700aa (The requested resource is in use) kể cả khi mở nhiều instance
	appData := os.Getenv("APPDATA")
	if appData == "" {
		appData = os.Getenv("USERPROFILE")
	}
	pid := os.Getpid()
	baseWV2 := filepath.Join(appData, "TaitestgameIDE", "wv2_profiles")
	if err := capabilities.ValidateLocalStoragePath(baseWV2); err != nil {
		fmt.Fprintln(os.Stderr, "WebView profile rejected:", err)
		return
	}
	if err := os.MkdirAll(baseWV2, 0755); err != nil {
		fmt.Fprintln(os.Stderr, "WebView profile unavailable:", err)
		return
	}
	webviewUserDataPath := filepath.Join(baseWV2, fmt.Sprintf("p_%d", pid))

	// Retain older profiles. Cleanup/migration requires a separate explicit
	// policy; startup must not recursively delete cache/private data.

	executable, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Application path unavailable:", err)
		return
	}
	webviewBrowserPath, err := bundledWebviewBrowserPath(executable)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Bundled WebView2 rejected:", err)
		return
	}

	// Khởi tạo đối tượng ứng dụng chính
	if err := validateWorkspaceRuntimePaths(getInitialWorkspace()); err != nil {
		fmt.Fprintln(os.Stderr, "workspace runtime rejected:", err)
		return
	}
	app := NewApp()
	app.webviewBrowserPath = webviewBrowserPath

	// Khởi chạy ứng dụng Wails Desktop với các tùy chọn giao diện
	err = wails.Run(&options.App{
		Title:     "TTG IDE",
		Width:     1366,
		Height:    860,
		MinWidth:  1024,
		MinHeight: 700,
		Frameless: true,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		BackgroundColour: &options.RGBA{R: 15, G: 17, B: 23, A: 255},
		OnStartup:        app.startup,
		OnDomReady:       func(ctx context.Context) { wailsRuntime.WindowShow(ctx) },
		OnShutdown:       app.shutdown,
		OnBeforeClose: func(ctx context.Context) bool {
			app.ideQuitting.Store(true)
			app.closeQuickAssistant()
			return false
		},
		Bind: []any{
			app, // Đăng ký các hàm của app để gọi trực tiếp từ JavaScript/TypeScript
		},
		DragAndDrop: &options.DragAndDrop{
			EnableFileDrop:     true,
			DisableWebViewDrop: false,
			CSSDropProperty:    "--wails-drop-target",
			CSSDropValue:       "drop",
		},
		Windows: &windows.Options{
			WebviewBrowserPath:   webviewBrowserPath,
			WebviewUserDataPath:  webviewUserDataPath,
			WebviewIsTransparent: false,
			WindowIsTranslucent:  false,
			BackdropType:         windows.None,
			Theme:                windows.Dark,
		},
	})

	if err != nil {
		println("Lỗi khởi chạy TTG IDE:", err.Error())
	}
}

// Bundled WebView2 is trusted at the executable's install location. A standalone
// install without a sibling runtime continues to use the system WebView2.
func bundledWebviewBrowserPath(executable string) (string, error) {
	path := filepath.Join(filepath.Dir(executable), "WebView2")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%q must be a directory", path)
	}
	if err := capabilities.ValidateLocalStoragePath(path); err != nil {
		return "", err
	}
	return path, nil
}
