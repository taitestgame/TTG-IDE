package main

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

func TestImportChatAttachmentCopiesBytesAndSeparatesDuplicateNames(t *testing.T) {
	ws := t.TempDir()
	app := &App{workspaceRoot: ws}
	for _, content := range [][]byte{[]byte("tài liệu\r\n"), {0, 255, 42}} {
		ref, err := app.ImportChatAttachment(ws, "tệp có dấu.txt", base64.StdEncoding.EncodeToString(content))
		if err != nil {
			t.Fatal(err)
		}
		saved, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(ref)))
		if err != nil || !bytes.Equal(saved, content) {
			t.Fatalf("attachment bytes changed: %v, %v", saved, err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(ws, "chat-attachments"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("expected separate destinations: %v, %v", entries, err)
	}
}

func TestImportChatAttachmentRejectsInvalidTargets(t *testing.T) {
	ws := t.TempDir()
	app := &App{workspaceRoot: ws}
	for _, name := range []string{"../escape.txt", "C:\\secret.txt", "name.txt:stream", ".git", "test. "} {
		if _, err := app.ImportChatAttachment(ws, name, "YQ=="); err == nil {
			t.Errorf("accepted invalid name %q", name)
		}
	}
	if _, err := app.ImportChatAttachment(t.TempDir(), "a.txt", "YQ=="); err == nil {
		t.Error("accepted stale workspace")
	}
	if _, err := app.ImportChatAttachment(ws, "a.txt", "?!?!"); err == nil {
		t.Error("accepted malformed payload")
	}
}
