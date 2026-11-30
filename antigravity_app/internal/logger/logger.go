// ============================================================================
// TỆP: internal/logger/logger.go
// MỤC ĐÍCH: Ghi log có timestamp ra console và tệp out.log trong workspace.
// LIÊN KẾT: app.go gọi Init; nhiều package (agent, mcp, terminal, context, extensions) gọi Log.
// ============================================================================

package logger

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

var (
	mu      sync.Mutex
	logPath string
)

// Init khởi tạo file log ghi sự kiện theo thời gian thực (chỉ bật khi TTGIDE_VERBOSE_LOG=1)
func Init(workspaceRoot string) {
	mu.Lock()
	defer mu.Unlock()

	if os.Getenv("TTGIDE_VERBOSE_LOG") != "1" {
		logPath = ""
		return
	}

	if workspaceRoot != "" {
		logPath = filepath.Join(workspaceRoot, "out.log")
	}
}

// Log ghi một dòng log (in console khi lỗi, chỉ ghi file nếu bật verbose)
func Log(level, tag, msg string) {
	mu.Lock()
	defer mu.Unlock()

	ts := time.Now().Format("2006-01-02 15:04:05.000")
	line := fmt.Sprintf("[%s] [%-5s] [%s] %s\n", ts, level, tag, msg)
	if level == "ERROR" || level == "FATAL" || os.Getenv("TTGIDE_CONSOLE_LOG") == "1" {
		fmt.Print(line)
	}

	if logPath != "" {
		if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644); err == nil {
			_, _ = f.WriteString(line)
			_ = f.Close()
		}
	}
}
