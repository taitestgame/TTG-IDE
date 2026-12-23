package telegram

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"ttgide/internal/assistant/artifacts"
	"ttgide/internal/capabilities"
)

func TestTelegramDesktopCaptureUploadsVerifiedPhotoAndKeepsHistory(t *testing.T) {
	var imageBytes bytes.Buffer
	if err := png.Encode(&imageBytes, image.NewRGBA(image.Rect(0, 0, 24, 16))); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "screenshot-fixture.png")
	if err := os.WriteFile(path, imageBytes.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	hash, err := capabilities.FileVersion(path)
	if err != nil {
		t.Fatal(err)
	}
	artifacts.RegisterVerifiedDeliverable(path, "desktop-capture-fixture", hash)
	var uploads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/sendPhoto") {
			file, _, err := r.FormFile("photo")
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			defer file.Close()
			payload, err := io.ReadAll(file)
			if err != nil || !bytes.Equal(payload, imageBytes.Bytes()) {
				t.Error("Telegram did not receive the verified PNG")
			}
			uploads.Add(1)
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":1}}`)
			return
		}
		fmt.Fprint(w, `{"ok":true,"result":true}`)
	}))
	defer server.Close()
	gateway := &Gateway{client: NewClient(server.URL, "fixture", "")}
	if failures := gateway.sendArtifacts(t.Context(), 1, []string{path, path}); failures != 0 || uploads.Load() != 1 {
		t.Fatalf("expected one successful upload, got uploads=%d, failures=%d", uploads.Load(), failures)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("upload removed the attachment from history: %v", err)
	}
	if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if failures := gateway.sendArtifacts(t.Context(), 1, []string{path}); failures != 1 || uploads.Load() != 1 {
		t.Fatalf("modified attachment reached Telegram: uploads=%d, failures=%d", uploads.Load(), failures)
	}
}
