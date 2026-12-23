package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestPersonalChromeVisibleLoopback(t *testing.T) {
	if os.Getenv("TTG_PERSONAL_CHROME_VISIBLE_TEST") != "1" {
		t.Skip("visible Chrome opt-in")
	}
	hit := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" || r.Method != "GET" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<!doctype html><title>TTG IDE · Kiểm thử Chrome</title><main style='font:18px system-ui;max-width:600px;margin:16vh auto'><h1>Đã mở Chrome thành công</h1>Trang kiểm thử cục bộ của TTG IDE. Không cần đăng nhập. Bạn có thể đóng tab này.</main>")
		select {
		case hit <- struct{}{}:
		default:
		}
	}))
	defer srv.Close()
	if err := OpenPersonalChrome(srv.URL + "/"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-hit:
	case <-time.After(18 * time.Second):
		t.Fatal("no request received")
	}
}
func TestPersonalChromeRejectsNonOrigins(t *testing.T) {
	for _, s := range []string{"file:///bad", "https://example.test/?key=x", "http://example.test/", "https://user@example.test/", "https://example.test/callback"} {
		if OpenPersonalChrome(s) == nil {
			t.Fatal(s)
		}
	}
}
