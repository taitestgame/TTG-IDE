//go:build windows

// ============================================================================
// TỆP: internal/assistant/quickbar/window_windows.go
// MỤC ĐÍCH: Cửa sổ QuickBar/notch gốc Win32: tạo cửa sổ, vẽ, hiện thông báo, thu gọn và xem trước.
// LIÊN KẾT: Dùng hotkey.Register và gói notch; các phương thức Window (Start/Show/Notify/Compact/Preview/Close) được assistant gọi.
// ============================================================================

// ============================================================================
// TỆP: internal/assistant/quickbar/window_windows.go
// MỤC ĐÍCH: Triển khai cửa sổ nổi Win32 + WebView2 (Dynamic Island kiểu macOS)
//           trên Windows: hiệu ứng mượt 60fps, theo dõi vị trí chuột, phím tắt
//           Ctrl+Space và tự động ẩn khi người dùng đang chat trong IDE.
// ============================================================================

package quickbar

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"mime"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/wailsapp/go-webview2/pkg/edge"
	"golang.org/x/sys/windows"
	"ttgide/internal/assistant/hotkey"
	"ttgide/internal/assistant/notch"
)

// [quickMessage] Cấu trúc dữ liệu (struct) biểu diễn quick tin nhắn hội thoại (internal/assistant/quickbar/window_windows.go).
type quickMessage struct {
	Hwnd           uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	X, Y           int32
	Private        uint32
}

// [quickWindowClass] Cấu trúc dữ liệu (struct) biểu diễn quick cửa sổ giao diện class (internal/assistant/quickbar/window_windows.go).
type quickWindowClass struct {
	Size, Style                        uint32
	Procedure                          uintptr
	ClassExtra, WindowExtra            int32
	Instance, Icon, Cursor, Background uintptr
	Menu, Name                         *uint16
	SmallIcon                          uintptr
}

// [quickUTF] Tác dụng: Xử lý nghiệp vụ quick utf | Gọi tới: windows.UTF16PtrFromString.
func quickUTF(s string) *uint16 { p, _ := windows.UTF16PtrFromString(s); return p }

// [quickCall] Tác dụng: Xử lý nghiệp vụ quick call | Gọi tới: Call, NewProc.
func quickCall(name string, args ...uintptr) uintptr {
	v, _, _ := hotkey.User32.NewProc(name).Call(args...)
	return v
}

// [Window.Show] Tác dụng: Xử lý nghiệp vụ show | Gọi tới: quickCall.
func (q *Window) Show() {
	q.Mu.Lock()
	h := q.Hwnd
	q.Mu.Unlock()
	quickCall("PostMessageW", h, 0x8001, 0, 0)
}

// [Window.Notify] Tác dụng: Xử lý nghiệp vụ notify | Gọi tới: quickCall.
func (q *Window) Notify() {
	q.Mu.Lock()
	if q.Notified || q.Hwnd == 0 {
		q.Mu.Unlock()
		return
	}
	q.Notified = true
	h := q.Hwnd
	q.Mu.Unlock()
	if h != 0 {
		quickCall("PostMessageW", h, 0x8002, 0, 0)
	}
}

// [Window.Compact] Tác dụng: Nén gọn ngữ cảnh / dữ liệu compact | Gọi tới: quickCall.
func (q *Window) Compact() {
	q.Mu.Lock()
	h := q.Hwnd
	q.Mu.Unlock()
	if h != 0 {
		quickCall("PostMessageW", h, 0x8003, 0, 0)
	}
}

// [Window.Preview] Tác dụng: Xử lý nghiệp vụ preview | Gọi tới: uintptr, quickCall.
func (q *Window) Preview(on bool) {
	q.Mu.Lock()
	h := q.Hwnd
	q.Mu.Unlock()
	message := uintptr(0x8005)
	if on {
		message = 0x8004
	}
	if h != 0 {
		quickCall("PostMessageW", h, message, 0, 0)
	}
}

// [Window.Close] Tác dụng: Đóng kết nối / giải phóng tài nguyên close | Gọi tới: Do, quickCall.
func (q *Window) Close() {
	q.Once.Do(func() {
		close(q.Quit)
		q.Mu.Lock()
		h := q.Hwnd
		q.Mu.Unlock()
		if h != 0 {
			quickCall("ShowWindow", h, 0)
			quickCall("PostMessageW", h, 0x0010, 0, 0)
		}
	})
}

// [notchRect] Cấu trúc dữ liệu (struct) biểu diễn thanh trợ lý nổi (Notch) rect (internal/assistant/quickbar/window_windows.go).
type notchRect struct{ Left, Top, Right, Bottom int32 }

// [notchPaint] Cấu trúc dữ liệu (struct) biểu diễn thanh trợ lý nổi (Notch) paint (internal/assistant/quickbar/window_windows.go).
type notchPaint struct {
	DC              uintptr
	Erase           int32
	Rect            notchRect
	Restore, Update int32
	Reserved        [32]byte
}

// [notchMonitor] Cấu trúc dữ liệu (struct) biểu diễn thanh trợ lý nổi (Notch) monitor (internal/assistant/quickbar/window_windows.go).
type notchMonitor struct {
	Size          uint32
	Monitor, Work notchRect
	Flags         uint32
}

// [Window.Start] Tác dụng: Khởi chạy tiến trình start | Gọi tới: runtime.LockOSThread, runtime.UnlockOSThread, windows.NewLazySystemDLL, Call, ole.NewProc, gp, gc, uint32, quickCall, int32, q.ViewState, json.Marshal, view.Eval, sc, view.PutZoomFactor, notch.BrowserOffset, view.ResizeWithBounds, view.Focus, viewBounds, view.Show, postState, position, view.Hide, focusInput, resize, edge.NewChromium, view.SetErrorCallback, view.SetGlobalPermission, args.GetSource, json.Unmarshal, os.Getenv, expand, collapse, q.OnWebCall, err.Error, q.QueueWeb, run, view.Embed, view.SetBackgroundColour, view.GetSettings, settings.PutAreDefaultContextMenusEnabled, settings.PutAreDevToolsEnabled, settings.Release, req.GetUri, url.Parse, fs.ReadFile, mime.TypeByExtension, CreateWebResourceResponse, response.PutByteContent, args.PutResponse, response.Release, view.AddWebResourceRequestedFilter, view.Navigate, q.SelectTarget, ensureView, syscall.NewCallback, quickUTF, windows.GetCurrentThreadId.
func (q *Window) Start() error {
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		ole := windows.NewLazySystemDLL("ole32.dll")
		ole.NewProc("CoInitializeEx").Call(0, 2)
		defer ole.NewProc("CoUninitialize").Call()
		gdi := windows.NewLazySystemDLL("gdi32.dll")
		gc := func(name string, args ...uintptr) uintptr { r, _, _ := gdi.NewProc(name).Call(args...); return r }
		gdiplus := windows.NewLazySystemDLL("gdiplus.dll")
		gp := func(name string, args ...uintptr) uintptr { r, _, _ := gdiplus.NewProc(name).Call(args...); return r }
		startup := struct {
			Version                                          uint32
			DebugCallback                                    uintptr
			SuppressBackgroundThread, SuppressExternalCodecs int32
		}{Version: 1}
		var graphicsToken uintptr
		if gp("GdiplusStartup", uintptr(unsafe.Pointer(&graphicsToken)), uintptr(unsafe.Pointer(&startup)), 0) != 0 {
			started <- fmt.Errorf("không khởi tạo được bộ vẽ Dynamic")
			return
		}
		defer gp("GdiplusShutdown", graphicsToken)
		statusFont := gc("CreateFontW", ^uintptr(12), 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(quickUTF("Segoe UI"))))
		if statusFont != 0 {
			defer gc("DeleteObject", statusFont)
		}
		brush := gc("CreateSolidBrush", 0x00000000)
		defer gc("DeleteObject", brush)
		var h uintptr
		var view *edge.Chromium
		var expanded, opening, preview, wasExpanded, webStarting, webReady, focusWhenReady, engaged bool
		var closing bool
		var layoutRequest uint64
		var layoutCached bool
		var preparedSession string
		var hasPrepared bool
		var lastContent string
		var lastPosted string
		var browserWidth, browserScale int
		var lastW, lastH int
		var lastStyle string
		var outsideSince, openingAt time.Time
		var waitLeave bool
		var s notch.Settings
		var wNow, hNow, wFrom, hFrom, wTo, hTo float64
		var animAt time.Time
		var lastCompletion string
		spinFrame := 0
		actions := make(chan func(), 32)
		go func() {
			for {
				select {
				case <-q.Quit:
					return
				case action := <-actions:
					action()
				}
			}
		}()
		desiredHeight := 170
		area := notchMonitor{Size: uint32(unsafe.Sizeof(notchMonitor{}))}
		var cursor struct{ X, Y int32 }
		quickCall("GetCursorPos", uintptr(unsafe.Pointer(&cursor)))
		monitor := quickCall("MonitorFromPoint", uintptr(uint64(uint32(cursor.X))|uint64(uint32(cursor.Y))<<32), 2)
		quickCall("GetMonitorInfoW", monitor, uintptr(unsafe.Pointer(&area)))
		if area.Monitor.Right == area.Monitor.Left {
			area.Monitor.Right = int32(quickCall("GetSystemMetrics", 0))
			area.Monitor.Bottom = int32(quickCall("GetSystemMetrics", 1))
		}
		sc := func(n int) int {
			dpi := int(quickCall("GetDpiForWindow", h))
			if dpi == 0 {
				dpi = 96
			}
			return n * s.Scale * dpi / 9600
		}
		postState := func() {
			if view == nil || !webReady {
				return
			}
			state := q.ViewState()
			content, _ := json.Marshal(state)
			if string(content) != lastContent {
				lastContent = string(content)
				layoutCached = false
				layoutRequest++
			}
			raw, _ := json.Marshal(map[string]any{"type": "state", "state": state, "expanded": expanded || opening, "revealing": opening || wNow != wTo || hNow != hTo, "preview": preview, "layout": layoutRequest})
			if string(raw) == lastPosted {
				return
			}
			lastPosted = string(raw)
			view.Eval("window.__ttgReceive&&window.__ttgReceive(" + string(raw) + ")")
		}
		position := func() {
			wi, he := int(wNow+0.5), int(hNow+0.5)
			if wi < 1 || he < 1 {
				return
			}
			x := int(area.Monitor.Left) + (int(area.Monitor.Right-area.Monitor.Left)-wi)/2
			y := int(area.Monitor.Top)
			if s.Style == "pill" {
				y += sc(7)
			}
			quickCall("SetWindowPos", h, ^uintptr(0), uintptr(x), uintptr(y), uintptr(wi), uintptr(he), 0x0010)
			if wi != lastW || he != lastH || s.Style != lastStyle {
				lastW, lastH, lastStyle = wi, he, s.Style
				radius := min(sc(24), he/2)
				r := gc("CreateRoundRectRgn", 0, 0, uintptr(wi+1), uintptr(he+1), uintptr(radius*2), uintptr(radius*2))
				if s.Style == "island" {
					top := gc("CreateRectRgn", 0, 0, uintptr(wi+1), uintptr(radius+1))
					gc("CombineRgn", r, r, top, 2)
					gc("DeleteObject", top)
				}
				if quickCall("SetWindowRgn", h, r, 1) == 0 {
					gc("DeleteObject", r)
				}
			}
			quickCall("InvalidateRect", h, 0, 0)
		}
		var resize func()
		var collapse func()
		var ensureView func()
		var expand func(bool)
		isIDEChatting := func() bool {
			q.Mu.Lock()
			chatHidden := q.IDEChatHidden
			q.Mu.Unlock()
			if chatHidden {
				return false
			}
			fg := quickCall("GetForegroundWindow")
			if fg == 0 || fg == h || quickCall("IsIconic", fg) != 0 {
				return false
			}
			var pid uint32
			quickCall("GetWindowThreadProcessId", fg, uintptr(unsafe.Pointer(&pid)))
			return pid == uint32(os.Getpid())
		}
		viewBounds := func() {
			if view == nil || webStarting {
				return
			}
			width := min(sc(s.Width), int(area.Monitor.Right-area.Monitor.Left)-16)
			if s.Scale != browserScale {
				view.PutZoomFactor(float64(s.Scale) / 100)
			}
			if width != browserWidth || s.Scale != browserScale {
				browserWidth, browserScale = width, s.Scale
				layoutCached = false
				hasPrepared = false
				layoutRequest++
			}
			height := min(sc(desiredHeight), int(area.Work.Bottom-area.Monitor.Top)-sc(28))
			if expanded {
				height = int(hTo)
			}
			monitorWidth := int(area.Monitor.Right - area.Monitor.Left)
			left := notch.BrowserOffset(monitorWidth, int(wNow), width)
			if !expanded {
				left = int(wNow) + 1
			}
			view.ResizeWithBounds(&edge.Rect{Left: int32(left), Right: int32(left + width), Bottom: int32(height)})
		}
		focusInput := func() {
			if focusWhenReady && webReady && expanded && wNow == wTo && hNow == hTo {
				view.Focus()
				view.Eval("document.querySelector('textarea')?.focus()")
				focusWhenReady = false
			}
		}
		resize = func() {
			if closing {
				return
			}
			q.Mu.Lock()
			s = q.Settings
			q.Mu.Unlock()
			if !s.Enabled && !expanded && !opening {
				quickCall("ShowWindow", h, 0)
				return
			}
			if opening {
				viewBounds()
				if view != nil && !webStarting {
					_ = view.Show()
				}
				postState()
				return
			}
			wi, he := sc(112), sc(32)
			q.Mu.Lock()
			running := false
			for _, task := range q.Tasks {
				if task.Running {
					running = true
					break
				}
			}
			completed := q.Completion != nil && q.Completion.Success && q.Completion.Session == q.Session
			q.Mu.Unlock()
			if running {
				wi, he = sc(224), sc(36)
			} else if completed {
				wi, he = sc(158), sc(34)
			}
			if !expanded && running {
				quickCall("SetTimer", h, 3, 28, 0)
			} else {
				quickCall("KillTimer", h, 3)
			}
			if expanded {
				wi = sc(s.Width)
				he = sc(desiredHeight)
				maxHeight := int(area.Work.Bottom-area.Monitor.Top) - sc(28)
				if he > maxHeight {
					he = maxHeight
				}
				if he < sc(170) {
					he = sc(170)
				}
				if wNow != wTo || hNow != hTo {
					he = int(hTo)
				}
			}
			if wi > int(area.Monitor.Right-area.Monitor.Left)-16 {
				wi = int(area.Monitor.Right-area.Monitor.Left) - 16
			}
			if wTo == float64(wi) && hTo == float64(he) {
				position()
				if view != nil && !webStarting {
					viewBounds()
					if expanded {
						_ = view.Show()
					} else {
						_ = view.Hide()
					}
				}
				postState()
				return
			}
			wTo, hTo = float64(wi), float64(he)
			postState()
			if view != nil && !webStarting {
				viewBounds()
				if expanded {
					_ = view.Show()
				} else {
					_ = view.Hide()
				}
			}
			quickCall("KillTimer", h, 1)
			if !s.Motion || wNow == 0 || quickCall("IsWindowVisible", h) == 0 {
				wNow, hNow = wTo, hTo
				position()
				if view != nil && !webStarting {
					viewBounds()
				}
				focusInput()
			} else {
				wFrom, hFrom = wNow, hNow
				animAt = time.Now()
				quickCall("SetTimer", h, 1, 8, 0)
			}
			postState()
		}
		collapse = func() {
			expanded = false
			opening = false
			layoutRequest++
			preview = false
			focusWhenReady = false
			engaged = false
			outsideSince = time.Time{}
			var pt struct{ X, Y int32 }
			var rc notchRect
			quickCall("GetCursorPos", uintptr(unsafe.Pointer(&pt)))
			quickCall("GetWindowRect", h, uintptr(unsafe.Pointer(&rc)))
			waitLeave = pt.X >= rc.Left && pt.X <= rc.Right && pt.Y >= area.Monitor.Top && pt.Y <= rc.Bottom
			if !s.Enabled {
				quickCall("KillTimer", h, 2)
			}
			q.Mu.Lock()
			q.Suppressed = true
			if q.PromptKey != "" {
				q.Dismissed[q.PromptKey] = true
			}
			q.Mu.Unlock()
			resize()
		}
		ensureView = func() {
			if view != nil || webStarting {
				return
			}
			webStarting = true
			view = edge.NewChromium()
			view.BrowserPath = q.BrowserPath
			view.AdditionalBrowserArgs = []string{"--disable-features=msSmartScreenProtection"}
			view.SetErrorCallback(func(err error) { fmt.Fprintln(os.Stderr, "Dynamic WebView2:", err) })
			view.DataPath = filepath.Join(os.Getenv("APPDATA"), "TaitestgameIDE", "wv2_profiles", fmt.Sprintf("p_%d", os.Getpid()))
			view.SetGlobalPermission(edge.CoreWebView2PermissionStateDeny)
			view.MessageCallback = func(message string, _ *edge.ICoreWebView2, args *edge.ICoreWebView2WebMessageReceivedEventArgs) {
				if closing {
					return
				}
				source, err := args.GetSource()
				if err != nil || source != notch.Origin+"/notch.html" || len(message) > 12<<20 {
					return
				}
				var req struct {
					ID     uint64          `json:"id"`
					Method string          `json:"method"`
					Data   json.RawMessage `json:"data"`
				}
				if json.Unmarshal([]byte(message), &req) != nil {
					return
				}
				switch req.Method {
				case "diagnostic":
					if os.Getenv("TTG_ASSISTANT_TEST") == "1" {
						fmt.Fprintln(os.Stderr, "Dynamic diagnostic:", string(req.Data))
					}
					return
				case "ready":
					webReady = true
					if opening {
						openingAt = time.Now()
					}
					postState()
					focusInput()
				case "resize":
					var size struct {
						Height   int    `json:"height"`
						Layout   uint64 `json:"layout"`
						Session  string `json:"session"`
						Revision uint64 `json:"revision"`
					}
					_ = json.Unmarshal(req.Data, &size)
					current := q.ViewState()
					content, _ := json.Marshal(current)
					if string(content) != lastContent {
						postState()
						return
					}
					if size.Layout != layoutRequest || size.Session != current.Session || size.Revision != current.Revision {
						lastPosted = ""
						postState()
						return
					}
					if size.Height < 170 {
						size.Height = 170
					}
					if size.Height > 580 {
						size.Height = 580
					}
					desiredHeight = size.Height
					layoutCached = true
					hasPrepared = true
					preparedSession = size.Session
					if opening {
						opening = false
						expanded = true
					}
					resize()
					return
				case "engaged":
					engaged = true
					return
				case "restore":
					expand(true)
					return
				case "collapse":
					collapse()
					return
				}
				run := func() {
					if q.OnWebCall == nil {
						return
					}
					value, err := q.OnWebCall(req.Method, req.Data)
					out := map[string]any{"type": "rpc", "id": req.ID, "result": value}
					if err != nil {
						out["error"] = err.Error()
					}
					q.QueueWeb(out)
				}
				if req.Method == "history" || req.Method == "image" {
					go run()
				} else {
					select {
					case actions <- run:
					default:
						q.QueueWeb(map[string]any{"type": "rpc", "id": req.ID, "error": "Đang có nhiều thao tác. Thử lại sau."})
					}
				}
			}
			if !view.Embed(h) {
				webStarting = false
				return
			}
			view.SetBackgroundColour(0, 0, 0, 255)
			if settings, err := view.GetSettings(); err == nil {
				_ = settings.PutAreDefaultContextMenusEnabled(false)
				_ = settings.PutAreDevToolsEnabled(false)
				settings.Release()
			}
			view.WebResourceRequestedCallback = func(req *edge.ICoreWebView2WebResourceRequest, args *edge.ICoreWebView2WebResourceRequestedEventArgs) {
				if closing {
					return
				}
				uri, _ := req.GetUri()
				u, err := url.Parse(uri)
				code := 403
				body := []byte("Blocked")
				kind := "text/plain"
				if err == nil && u.Scheme == "https" && u.Host == "ttg.notch.local" && !strings.Contains(u.Path, "..") && q.Assets != nil {
					if data, e := fs.ReadFile(q.Assets, "frontend/dist"+u.Path); e == nil {
						body = data
						code = 200
						kind = mime.TypeByExtension(filepath.Ext(u.Path))
					}
				}
				headers := "Content-Type: " + kind + "\r\nCache-Control: no-store\r\nContent-Security-Policy: default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'none'; frame-src 'none'; object-src 'none'; base-uri 'none'\r\n"
				response, e := view.Environment().CreateWebResourceResponse(nil, code, "OK", headers)
				if e == nil {
					e = response.PutByteContent(body)
				}
				if e == nil {
					_ = args.PutResponse(response)
				}
				if response != nil {
					response.Release()
				}
			}
			view.AddWebResourceRequestedFilter("*", edge.COREWEBVIEW2_WEB_RESOURCE_CONTEXT_ALL)
			view.AcceleratorKeyCallback = func(key uint) bool {
				if key == 27 {
					quickCall("PostMessageW", h, 0x8003, 0, 0)
					return true
				}
				return false
			}
			view.Navigate(notch.Origin + "/notch.html")
			webStarting = false
			viewBounds()
			_ = view.Hide()
		}
		expand = func(focus bool) {
			if opening && !focus {
				if webReady && time.Since(openingAt) >= 260*time.Millisecond {
					opening = false
					expanded = true
					resize()
				} else {
					lastPosted = ""
					postState()
				}
				return
			}
			q.Mu.Lock()
			s = q.Settings
			q.Mu.Unlock()
			engaged = engaged || focus
			focusWhenReady = focusWhenReady || focus
			if focus {
				q.Mu.Lock()
				target := q.Target
				q.Mu.Unlock()
				q.SelectTarget(target)
			}
			q.Mu.Lock()
			q.Suppressed = false
			q.Mu.Unlock()
			if !expanded && !opening {
				opening = true
				openingAt = time.Now()
				waitLeave = false
				layoutRequest++
				outsideSince = time.Time{}
				quickCall("KillTimer", h, 1)
				wTo, hTo = wNow, hNow
			}
			ensureView()
			if expanded {
				resize()
			}
			viewBounds()
			if opening && view != nil {
				_ = view.Show()
			}
			postState()
			if opening && webReady && (layoutCached || (hasPrepared && preparedSession == q.ViewState().Session)) {
				opening = false
				expanded = true
				resize()
			}
			quickCall("ShowWindow", h, 8)
			quickCall("SetTimer", h, 2, 45, 0)
			if focus {
				quickCall("SetForegroundWindow", h)
				focusInput()
			}
		}
		procedure := syscall.NewCallback(func(hwnd uintptr, m uint32, wp uintptr, lp unsafe.Pointer) uintptr {
			switch m {
			case 0x8001:
				expand(true)
				return 0
			case 0x8002:
				q.Mu.Lock()
				q.Notified = false
				s = q.Settings
				auto := q.Pending != nil && s.Popups && !q.Dismissed[q.PromptKey] && !q.Suppressed
				replies := q.WebReplies
				q.WebReplies = nil
				completion := q.Completion
				completionCurrent := completion != nil && q.Sessions[notch.Target(completion.Session)] == completion.Session
				pending := q.Pending
				q.Mu.Unlock()
				if completion != nil && completion.Success && lastCompletion != completion.ID {
					lastCompletion = completion.ID
					if isIDEChatting() {
						q.Mu.Lock()
						if q.Completion != nil && q.Completion.ID == completion.ID {
							q.Completion = nil
						}
						q.Mu.Unlock()
					} else if s.CompletionPopups && completionCurrent && (!expanded || !engaged) {
						q.SelectTarget(notch.Target(completion.Session))
						expand(false)
					}
				} else if auto && !preview && !isIDEChatting() {
					q.Mu.Lock()
					target := notch.Target(pending.Session)
					q.Sessions[target] = pending.Session
					q.SelectTargetLocked(target)
					q.Mu.Unlock()
					expand(false)
				}
				if view != nil && webReady {
					for _, raw := range replies {
						view.Eval("window.__ttgReceive&&window.__ttgReceive(" + raw + ")")
					}
				}
				resize()
				if s.Enabled || expanded {
					quickCall("ShowWindow", h, 8)
					quickCall("SetTimer", h, 2, 45, 0)
				} else if !opening {
					quickCall("KillTimer", h, 2)
				}
				return 0
			case 0x8003:
				collapse()
				return 0
			case 0x8004:
				if !preview {
					wasExpanded = expanded
				}
				preview = true
				expand(false)
				preview = true
				postState()
				return 0
			case 0x8005:
				if preview {
					expanded = wasExpanded
				}
				preview = false
				opening = false
				layoutRequest++
				resize()
				return 0
			case 0x0113:
				if wp == 4 {
					quickCall("KillTimer", hwnd, 4)
					ensureView()
					resize()
					return 0
				}
				if wp == 3 {
					spinFrame = (spinFrame + 1) % 32
					quickCall("InvalidateRect", hwnd, 0, 0)
					return 0
				}
				if wp == 1 {
					t := float64(time.Since(animAt)) / float64(215*time.Millisecond)
					if t >= 1 {
						wNow, hNow = wTo, hTo
						quickCall("KillTimer", hwnd, 1)
						position()
						if view != nil && !webStarting {
							if expanded {
								_ = view.Show()
							}
							viewBounds()
						}
						focusInput()
						resize()
						return 0
					} else {
						u := 1 - t
						v := 1 - u*u*u*u
						wNow = wFrom + (wTo-wFrom)*v
						hNow = hFrom + (hTo-hFrom)*v
					}
					position()
					viewBounds()
					return 0
				}
				var point struct{ X, Y int32 }
				quickCall("GetCursorPos", uintptr(unsafe.Pointer(&point)))
				var r notchRect
				quickCall("GetWindowRect", hwnd, uintptr(unsafe.Pointer(&r)))
				mouseDown := quickCall("GetAsyncKeyState", 1)&0x8000 != 0
				if !expanded && !opening {
					inPill := point.X >= r.Left && point.X <= r.Right && point.Y >= area.Monitor.Top && point.Y <= r.Bottom
					if !inPill {
						waitLeave = false
					} else if !waitLeave && !preview && s.Enabled && !mouseDown && quickCall("IsWindowVisible", hwnd) != 0 && quickCall("IsWindowEnabled", hwnd) != 0 {
						expand(false)
					}
					return 0
				}
				if opening && webReady && time.Since(openingAt) >= 600*time.Millisecond {
					opening = false
					expanded = true
					resize()
					return 0
				}
				left, right, top, bottom := r.Left, r.Right, area.Monitor.Top, r.Bottom
				if opening || wNow < wTo || hNow < hTo {
					tw := int32(min(sc(s.Width), int(area.Monitor.Right-area.Monitor.Left)-16))
					th := int32(max(int(hTo), sc(170)))
					tl := area.Monitor.Left + (area.Monitor.Right-area.Monitor.Left-tw)/2
					left, right, bottom = min(left, tl), max(right, tl+tw), max(bottom, top+th)
				}
				outside := point.X < left || point.X > right || point.Y < top || point.Y > bottom
				if outside {
					if outsideSince.IsZero() {
						outsideSince = time.Now()
					}
				} else {
					outsideSince = time.Time{}
				}
				settled := expanded && !opening && wNow == wTo && hNow == hTo && time.Since(outsideSince) >= 180*time.Millisecond
				if wp == 2 && !preview && outside && (mouseDown || (settled && !engaged && (!q.KeepOpen() || isIDEChatting()))) {
					collapse()
				}
				return 0
			case 0x0200:
				waitLeave = false
				if !expanded {
					expand(false)
				}
				return 0
			case 0x0202:
				q.AcknowledgeCompletion()
				if !expanded {
					expand(true)
				}
				return 0
			case 0x001c:
				if wp == 0 && expanded && !preview {
					collapse()
				}
				return 0
			case 0x0006:
				if wp&0xffff == 0 && expanded && !preview {
					collapse()
				}
				return 0
			case 0x000f:
				var ps notchPaint
				screen := quickCall("BeginPaint", hwnd, uintptr(unsafe.Pointer(&ps)))
				dc := screen
				var r notchRect
				quickCall("GetClientRect", hwnd, uintptr(unsafe.Pointer(&r)))
				var buffer, bitmap, oldBitmap uintptr
				if !expanded && r.Right > 0 && r.Bottom > 0 {
					buffer = gc("CreateCompatibleDC", screen)
					bitmap = gc("CreateCompatibleBitmap", screen, uintptr(r.Right), uintptr(r.Bottom))
					if buffer != 0 && bitmap != 0 {
						dc = buffer
						oldBitmap = gc("SelectObject", dc, bitmap)
					}
				}
				quickCall("FillRect", dc, uintptr(unsafe.Pointer(&r)), brush)
				if !expanded && int(hNow) <= sc(48) {
					q.Mu.Lock()
					color := uintptr(0xffffffff)
					label := ""
					running := false
					if q.Completion != nil && q.Completion.Success && q.Completion.Session == q.Session {
						color = 0xffb0e5c8
						label = "Đã hoàn tất"
					}
					for id, task := range q.Tasks {
						if task.Running {
							running = true
							color = 0xffff4d4d
							label = task.Status
							if label == "" || label == "Đang thực hiện công việc" {
								label = task.Title
							}
							if label == "" || label == "Đang xử lý công việc" {
								label = "Đang thực hiện công việc"
							}
							if id == q.Session {
								break
							}
						}
					}
					q.Mu.Unlock()
					gdi.NewProc("SetBkMode").Call(dc, 1)
					oldFont := uintptr(0)
					if statusFont != 0 {
						oldFont = gc("SelectObject", dc, statusFont)
					}
					var graphics uintptr
					gp("GdipCreateFromHDC", dc, uintptr(unsafe.Pointer(&graphics)))
					if graphics != 0 {
						gp("GdipSetSmoothingMode", graphics, 4)
						fillCircle := func(argb uintptr, x, y, diameter int) {
							var fill uintptr
							if gp("GdipCreateSolidFill", argb, uintptr(unsafe.Pointer(&fill))) == 0 {
								gp("GdipFillEllipseI", graphics, fill, uintptr(x), uintptr(y), uintptr(diameter), uintptr(diameter))
								gp("GdipDeleteBrush", fill)
							}
						}
						diameter := max(6, sc(8))
						fillCircle(color, sc(21)-diameter/2, int(r.Bottom)/2-diameter/2, diameter)
						if running {
							shades := [...]int{45, 58, 76, 100, 132, 170, 210, 245}
							for i, offset := range [...]struct{ x, y int }{{0, -8}, {6, -6}, {8, 0}, {6, 6}, {0, 8}, {-6, 6}, {-8, 0}, {-6, -6}} {
								phase := (i*4 + spinFrame) % 32
								shade := shades[phase/4] + (shades[(phase/4+1)%8]-shades[phase/4])*(phase%4)/4
								diameter := max(4, sc(5))
								x, y := int(r.Right)-sc(21)+sc(offset.x), int(r.Bottom)/2+sc(offset.y)
								fillCircle(0xff000000|uintptr(shade)*0x010101, x-diameter/2, y-diameter/2, diameter)
							}
						}
						gp("GdipDeleteGraphics", graphics)
					}
					labelRect := r
					if label != "" {
						labelRect.Left += int32(sc(38))
						if running {
							labelRect.Right -= int32(sc(36))
						} else {
							labelRect.Right -= int32(sc(14))
						}
						gdi.NewProc("SetTextColor").Call(dc, 0x00c3cbd3)
						quickCall("DrawTextW", dc, uintptr(unsafe.Pointer(quickUTF(label))), ^uintptr(0), uintptr(unsafe.Pointer(&labelRect)), 0x0001|0x0004|0x0020|0x8000)
					}
					if oldFont != 0 {
						gc("SelectObject", dc, oldFont)
					}
				}
				if oldBitmap != 0 {
					gc("BitBlt", screen, 0, 0, uintptr(r.Right), uintptr(r.Bottom), dc, 0, 0, 0x00cc0020)
					gc("SelectObject", dc, oldBitmap)
				}
				if bitmap != 0 {
					gc("DeleteObject", bitmap)
				}
				if buffer != 0 {
					gc("DeleteDC", buffer)
				}
				quickCall("EndPaint", hwnd, uintptr(unsafe.Pointer(&ps)))
				return 0
			case 0x0014:
				return 1
			case 0x0010:
				closing = true
				webReady = false
				for timer := uintptr(1); timer <= 4; timer++ {
					quickCall("KillTimer", hwnd, timer)
				}
				if view != nil {
					oldView := view
					view = nil
					oldView.ShuttingDown()
					controller := oldView.GetController()
					if controller != nil {
						type controllerABI struct{ VTable *[26]uintptr }
						abi := (*controllerABI)(unsafe.Pointer(controller))
						syscall.SyscallN(abi.VTable[24], uintptr(unsafe.Pointer(controller)))
					}
				}
				quickCall("DestroyWindow", hwnd)
				return 0
			case 0x0002:
				quickCall("PostQuitMessage", 0)
				return 0
			}
			return quickCall("DefWindowProcW", hwnd, uintptr(m), wp, uintptr(lp))
		})
		module, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetModuleHandleW").Call(0)
		className := q.windowClass
		if className == "" {
			className = "TTGIDEChatIsland"
		}
		name := quickUTF(className)
		for range 8 {
			old := quickCall("FindWindowW", uintptr(unsafe.Pointer(name)), 0)
			if old == 0 {
				break
			}
			quickCall("ShowWindow", old, 0)
			quickCall("PostMessageW", old, 0x0010, 0, 0)
			time.Sleep(15 * time.Millisecond)
		}
		class := quickWindowClass{Size: uint32(unsafe.Sizeof(quickWindowClass{})), Procedure: procedure, Instance: module, Cursor: quickCall("LoadCursorW", 0, 32512), Background: brush, Name: name}
		if quickCall("RegisterClassExW", uintptr(unsafe.Pointer(&class))) == 0 {
			started <- fmt.Errorf("không tạo được Dynamic")
			return
		}
		defer quickCall("UnregisterClassW", uintptr(unsafe.Pointer(name)), module)
		h = quickCall("CreateWindowExW", 0x80|0x8, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(quickUTF("TTG IDE — Dynamic"))), 0x80000000|0x02000000, 0, 0, 218, 38, 0, 0, module, 0)
		if h == 0 {
			started <- fmt.Errorf("không tạo được cửa sổ Dynamic")
			return
		}
		q.Mu.Lock()
		q.Hwnd = h
		q.Thread = windows.GetCurrentThreadId()
		s = q.Settings
		q.Mu.Unlock()
		resize()
		if s.Enabled {
			var pt struct{ X, Y int32 }
			var rc notchRect
			quickCall("GetCursorPos", uintptr(unsafe.Pointer(&pt)))
			quickCall("GetWindowRect", h, uintptr(unsafe.Pointer(&rc)))
			waitLeave = pt.X >= rc.Left && pt.X <= rc.Right && pt.Y >= area.Monitor.Top && pt.Y <= rc.Bottom
			quickCall("ShowWindow", h, 8)
			quickCall("SetTimer", h, 2, 45, 0)
			quickCall("SetTimer", h, 4, 350, 0)
		}
		started <- nil
		var msg quickMessage
		for {
			v := quickCall("GetMessageW", uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(v) <= 0 {
				break
			}
			if msg.Message == 0x0100 && msg.WParam == 27 {
				collapse()
				continue
			}
			quickCall("TranslateMessage", uintptr(unsafe.Pointer(&msg)))
			quickCall("DispatchMessageW", uintptr(unsafe.Pointer(&msg)))
		}
		q.Mu.Lock()
		q.Hwnd = 0
		q.Mu.Unlock()
	}()
	return <-started
}
