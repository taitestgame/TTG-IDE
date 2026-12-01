package main

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const maxChatAttachmentBytes = 20 * 1024 * 1024

// ImportChatAttachment receives the bytes of a file explicitly selected in
// the UI. The renderer never supplies a source path or a write destination.
func (a *App) ImportChatAttachment(expectedWorkspace, name, encoded string) (string, error) {
	workspace := a.activeWorkspace()
	if workspace == "" || expectedWorkspace == "" || !sameWorkspace(workspace, expectedWorkspace) {
		return "", fmt.Errorf("dự án đã thay đổi hoặc chưa được mở")
	}
	if name == "" || name == "." || name == ".." || strings.EqualFold(name, ".git") || len(name) > 255 ||
		strings.TrimRight(name, " .") != name ||
		strings.ContainsAny(name, "/\\:<>\u0000\"|?*") ||
		strings.ContainsFunc(name, func(r rune) bool { return r < 32 }) ||
		!filepath.IsLocal(name) {
		return "", fmt.Errorf("tên tệp không hợp lệ")
	}
	if len(encoded) > base64.StdEncoding.EncodedLen(maxChatAttachmentBytes) {
		return "", fmt.Errorf("tệp vượt giới hạn 20 MiB")
	}
	content, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(content) > maxChatAttachmentBytes {
		return "", fmt.Errorf("dữ liệu tệp không hợp lệ")
	}

	root, err := os.OpenRoot(workspace)
	if err != nil {
		return "", fmt.Errorf("không thể mở dự án: %w", err)
	}
	defer root.Close()
	const attachments = "chat-attachments"
	if err := root.Mkdir(attachments, 0o700); err != nil && !os.IsExist(err) {
		return "", fmt.Errorf("không thể tạo thư mục đính kèm: %w", err)
	}
	info, err := root.Lstat(attachments)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("thư mục đính kèm không hợp lệ")
	}
	dir := filepath.Join(attachments, rand.Text())
	if err := root.Mkdir(dir, 0o700); err != nil {
		return "", fmt.Errorf("không thể tạo chỗ lưu tệp: %w", err)
	}
	path := filepath.Join(dir, name)
	file, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		_ = root.Remove(dir)
		return "", fmt.Errorf("không thể mở tệp đính kèm: %w", err)
	}
	_, err = file.Write(content)
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		_ = root.Remove(path)
		_ = root.Remove(dir)
		return "", fmt.Errorf("không thể lưu tệp đính kèm: %w", err)
	}
	return filepath.ToSlash(path), nil
}
