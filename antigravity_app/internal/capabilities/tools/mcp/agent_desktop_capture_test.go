package mcp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ttgide/internal/capabilities"
)

func TestAgentDesktopCaptureNormalizesLegacyWindowFlag(t *testing.T) {
	for _, args := range [][]string{{"--window", "w-42"}, {"--window-id", "w-42"}} {
		clean, ok := capabilities.AgentDesktopScreenshotArgs(map[string]any{"args": args})
		if !ok || !slices.Equal(clean, []string{"--window-id", "w-42"}) || agentDesktopWindowID(clean) != "w-42" {
			t.Fatalf("legacy window selector was not normalized: %v, %v", clean, ok)
		}
	}
}

func TestAgentDesktopInventoryRejectsNonReadOptionsBeforeLaunch(t *testing.T) {
	if !capabilities.IsAgentDesktopInventory(map[string]any{"command": "status"}) {
		t.Fatal("Agent Desktop health status must use the read-only path")
	}
	for _, flag := range []string{"--trace", "--headed", "--screenshot", "--unsupported"} {
		args := map[string]any{"command": "list-windows", "args": []any{flag}}
		if _, err := runBuiltinAgentDesktop(t.Context(), args); err == nil || !strings.Contains(err.Error(), "INVALID_INVENTORY_ARGUMENTS") {
			t.Fatalf("inventory option %q reached process execution: %v", flag, err)
		}
	}
}

func TestAgentDesktopFocusNeedsIndependentForegroundReadback(t *testing.T) {
	const reply = `{"ok":true,"command":"focus-window","data":{"focused":{"id":"w-42","pid":71}}}`
	args := map[string]any{"args": []any{"--window-id", "w-42"}}
	for _, candidate := range []struct {
		pid                uint32
		minimized, focused bool
		verified           bool
	}{
		{71, false, true, true},
		{72, false, true, false},
		{71, true, true, false},
		{71, false, false, false},
		{0, false, false, false},
	} {
		digest := verifyAgentDesktopFocus(args, reply, func(handle uintptr) (uint32, bool, bool) {
			if handle != 42 {
				t.Fatalf("observation used a different window handle: %d", handle)
			}
			return candidate.pid, candidate.minimized, candidate.focused
		})
		if (digest != "") != candidate.verified {
			t.Fatalf("wrong focus outcome for %+v", candidate)
		}
	}
	if got := verifyAgentDesktopFocus(map[string]any{"args": []any{"--window-id", "w-41"}}, reply,
		func(uintptr) (uint32, bool, bool) {
			t.Fatal("reply targets a different window")
			return 0, false, false
		}); got != "" {
		t.Fatal("mismatched screenshot target produced evidence")
	}
}

func TestAgentDesktopScreenshotVerifiesPNGWithoutReturningPixels(t *testing.T) {
	root := t.TempDir()
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, image.NewRGBA(image.Rect(0, 0, 24, 16))); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(buffer.Bytes())
	makeReply := func(data string, width int) string {
		raw, err := json.Marshal(map[string]any{
			"ok": true, "command": "screenshot",
			"data": map[string]any{"format": "png", "width": width, "height": 16, "data": data},
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	result, files, err := storeAgentDesktopScreenshot(t.Context(), root, makeReply(encoded, 24))
	if err != nil || len(files) != 1 || strings.Contains(result, encoded) {
		t.Fatalf("invalid capture receipt: files=%d, error=%v", len(files), err)
	}
	for path, hash := range files {
		if filepath.Dir(path) != filepath.Join(root, ".ttgide", "mcp-media") {
			t.Fatalf("screenshot escaped host media cache: %q", path)
		}
		actual, err := capabilities.FileVersion(path)
		if err != nil || actual != hash {
			t.Fatalf("capture hash was not verified: %v", err)
		}
	}
	for _, reply := range []string{makeReply(encoded, 25), makeReply(encoded[:24], 24), makeReply("not-base64", 24)} {
		result, files, err := storeAgentDesktopScreenshot(t.Context(), root, reply)
		if err == nil || result != "" || len(files) != 0 || strings.Contains(err.Error(), encoded) {
			t.Fatalf("invalid response was accepted or exposed: files=%d, error=%v", len(files), err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(root, ".ttgide", "mcp-media"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("invalid capture produced an artifact: entries=%d, error=%v", len(entries), err)
	}
}

func TestAgentDesktopScreenshotRejectsFileOrInputOptions(t *testing.T) {
	for _, args := range [][]string{{"C:\\other\\shot.png"}, {"--trace", "log.json"}, {"--headed"}, {"--screenshot", "view.html"}} {
		if _, err := runBuiltinAgentDesktop(t.Context(), map[string]any{"command": "screenshot", "args": args}); err == nil || !strings.Contains(err.Error(), "INVALID_SCREENSHOT_ARGUMENTS") {
			t.Fatalf("capture options reached process execution: %v, %v", args, err)
		}
	}
}
