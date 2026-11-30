// ============================================================================
// TỆP: internal/assistant/lock/telegram_lock.go
// MỤC ĐÍCH: Khóa tiến trình đơn nhất (Single Instance Lock) cho Telegram Bot,
//           ngăn xung đột polling khi mở nhiều cửa sổ TTG-IDE cùng lúc.
// ============================================================================

package lock

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"ttgide/internal/assistant/hotkey"
)

// [AcquireTelegramProcessLock] Tác dụng: Xử lý nghiệp vụ acquire cổng kết nối Telegram Bot process lock | Gọi tới: errors.New, sha256.Sum256, os.TempDir, os.OpenFile, os.Getpid, file.Close, os.Remove, errors.Is, os.ReadFile, hotkey.IsProcessAlive.
func AcquireTelegramProcessLock(botToken string) (string, error) {
	if botToken == "" {
		return "", errors.New("Telegram bot token chưa được cấu hình")
	}
	hash := sha256.Sum256([]byte(botToken))
	path := filepath.Join(os.TempDir(), fmt.Sprintf("ttgide-telegram-%x.lock", hash[:8]))
	for attempt := 0; attempt < 3; attempt++ {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			_, writeErr := fmt.Fprintln(file, os.Getpid())
			closeErr := file.Close()
			if writeErr != nil || closeErr != nil {
				_ = os.Remove(path)
				return "", errors.Join(writeErr, closeErr)
			}
			return path, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
		data, readErr := os.ReadFile(path)
		pid, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
		if readErr == nil && parseErr == nil && hotkey.IsProcessAlive(pid) {
			return "", errors.New("Telegram bot đang chạy ở một tiến trình TTG-IDE khác; hãy đóng cửa sổ IDE còn lại")
		}
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return "", removeErr
		}
	}
	return "", errors.New("không thể giành quyền chạy Telegram gateway")
}

// [ReleaseTelegramProcessLock] Tác dụng: Xử lý nghiệp vụ release cổng kết nối Telegram Bot process lock | Gọi tới: os.ReadFile, os.Getpid, os.Remove.
func ReleaseTelegramProcessLock(path string) {
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err == nil && strings.TrimSpace(string(data)) == strconv.Itoa(os.Getpid()) {
		_ = os.Remove(path)
	}
}

