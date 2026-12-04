package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestChromeControllerCloseDetachesExternalCDP(t *testing.T) {
	upgrader := websocket.Upgrader{}
	requests := make(chan string, 1)
	disconnected := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json/version":
			_, _ = fmt.Fprintf(w, `{"webSocketDebuggerUrl":"ws://%s/devtools/browser/external"}`, r.Host)
		case "/devtools/browser/external":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			_, message, err := conn.ReadMessage()
			if err == nil {
				requests <- string(message)
			}
			close(disconnected)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("TTGIDE_BROWSER_CDP_URL", server.URL)
	controller := NewChromeController(t.TempDir(), t.TempDir())
	defer controller.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := controller.devTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	session, err := controller.browserSession(ctx, client)
	if err != nil {
		t.Fatal(err)
	}
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-disconnected:
	case <-ctx.Done():
		t.Fatal("the external browser's connection stayed open")
	}
	select {
	case message := <-requests:
		t.Fatalf("closing the controller sent a command to an external browser: %s", message)
	default:
	}
	select {
	case <-session.done:
	default:
		t.Fatal("the controller retained a live CDP session")
	}
	if reopened, err := controller.browserSession(ctx, client); err == nil {
		reopened.Close()
		t.Fatal("a client from the closed session reopened the connection")
	}
}

func TestChromeControllerGracefulCloseWindows(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("TTG_BROWSER_CDP_ACCEPTANCE") != "1" {
		t.Skip("requires an opted-in Windows host with Chrome or Edge installed")
	}
	t.Setenv("TTGIDE_BROWSER_CDP_URL", "")
	controller := NewChromeController(t.TempDir(), t.TempDir())
	defer controller.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, "<!doctype html><h1>TTG_BROWSER_CLOSE_PROBE</h1>")
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	if _, err := controller.Control(ctx, controller.workspaceRoot, "first", "new_tab", map[string]any{"url": server.URL}); err != nil {
		t.Fatal(err)
	}
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		snapshot, err := controller.Control(ctx, controller.workspaceRoot, "first", "snapshot", nil)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(snapshot, "TTG_BROWSER_CLOSE_PROBE") {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("the dedicated browser did not return the probe DOM before the deadline")
		case <-ticker.C:
		}
	}
	if _, err := controller.Control(ctx, controller.workspaceRoot, "second", "new_tab", map[string]any{"url": "about:blank"}); err != nil {
		t.Fatal(err)
	}
	if snapshot, err := controller.Control(ctx, controller.workspaceRoot, "second", "snapshot", nil); err != nil || strings.Contains(snapshot, "TTG_BROWSER_CLOSE_PROBE") {
		t.Fatalf("the second session did not get an isolated tab: %v", err)
	}

	browser := controller.browser
	if browser == nil || browser.socket == "" {
		t.Fatal("the controller did not verify its browser process and DevTools endpoint")
	}
	if err := controller.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-browser.done:
		if !browser.cmd.ProcessState.Success() {
			t.Fatalf("the dedicated browser needed forced shutdown: %v", browser.cmd.ProcessState)
		}
	default:
		t.Fatal("the dedicated browser process survived Close")
	}
	t.Log("Chrome CDP read isolated tabs and closed its owned browser with exit code 0")
}
