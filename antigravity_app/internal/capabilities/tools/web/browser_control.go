// TỆP: internal/capabilities/tools/web/browser_control.go
// MỤC ĐÍCH: Điều khiển trình duyệt Chrome/Edge tương tác qua giao thức Chrome DevTools Protocol (CDP).

package web

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gorilla/websocket"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"ttgide/internal/capabilities"
	"ttgide/internal/capabilities/tools/desktop"
	"ttgide/internal/logger"
	"unicode"
)

// --- browser_control.go ---
// ChromeController owns one persistent Chrome profile and maps agent sessions to isolated tabs.
// [ChromeController] Cấu trúc dữ liệu (struct) biểu diễn chrome controller (internal/capabilities/tools/web/browser_control.go).
type ChromeController struct {
	mu             sync.Mutex
	browser        *chromeProcess
	baseURL        string
	generation     uint64
	profileDir     string
	workspaceRoot  string
	sessionTargets map[string]string
	session        *cdpSession
	sessionURL     string
	downloads      *downloadTracker
}

// [NewChromeController] Tác dụng: Khởi tạo đối tượng mới cho chrome controller | Tệp: internal/capabilities/tools/web/browser_control.go.
func NewChromeController(profileDir, workspaceRoot string) *ChromeController {
	return &ChromeController{profileDir: profileDir, workspaceRoot: workspaceRoot, sessionTargets: make(map[string]string)}
}

func (c *ChromeController) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeLocked()
}

func (c *ChromeController) closeLocked() error {
	c.generation++
	if c.session != nil {
		c.session.Close()
	}
	c.session, c.sessionURL = nil, ""
	clear(c.sessionTargets)
	c.baseURL = ""
	if c.browser != nil {
		err := c.browser.close()
		if c.browser.shutdown == "survived" {
			return err
		}
		c.browser = nil
		return err
	}
	return nil
}

type chromeProcess struct {
	cmd      *exec.Cmd
	done     chan struct{}
	job      *capabilities.ProcessJobHandle
	socket   string
	jobErr   error
	closeErr error
	shutdown string
	exitCode int
	reaped   bool
}

func startChrome(cmd *exec.Cmd) (*chromeProcess, error) {
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	browser := &chromeProcess{cmd: cmd, done: make(chan struct{}), exitCode: -1}
	if runtime.GOOS == "windows" {
		// Some hosts already constrain process jobs. The original process
		// handle still lets us stop the browser we launched on those hosts.
		browser.job, browser.jobErr = capabilities.AttachProcessJob(cmd.Process.Pid)
		if browser.jobErr != nil {
			logger.Log("WARN", "Chrome", fmt.Sprintf("Owned process %d job attachment failed: %v", cmd.Process.Pid, browser.jobErr))
		}
	}
	go func() {
		waitErr := cmd.Wait()
		close(browser.done)
		logger.Log("INFO", "Chrome", fmt.Sprintf("Owned process %d Cmd.Wait exit=%d error=%v",
			cmd.Process.Pid, cmd.ProcessState.ExitCode(), waitErr))
	}()
	return browser, nil
}

func (b *chromeProcess) close() error {
	finish := func(mode string) error {
		b.shutdown = mode
		active, countErr := b.job.ActiveProcessCount()
		jobClose := b.job.Close()
		logger.Log("INFO", "Chrome", fmt.Sprintf("Owned process %d shutdown=%s exit=%d reaped=%t CDP=%v job_active=%d job_count_error=%v job_close=%v",
			b.cmd.Process.Pid, mode, b.exitCode, b.reaped, b.closeErr, active, countErr, jobClose))
		return jobClose
	}
	exited := func() (bool, error) {
		readWait := func() bool {
			select {
			case <-b.done:
				if b.cmd.ProcessState != nil {
					b.exitCode = b.cmd.ProcessState.ExitCode()
					b.reaped = true
					return true
				}
			default:
			}
			return false
		}
		if readWait() {
			return true, nil
		}
		signaled, code, err := capabilities.ProbeOwnedProcessExit(b.cmd.Process)
		if signaled {
			b.exitCode = code
			return true, nil
		}
		// Cmd.Wait can release the handle and publish its result while we probe.
		if readWait() {
			return true, nil
		}
		return false, err
	}
	wait := func(limit time.Duration) (bool, error) {
		select {
		case <-b.done:
		case <-time.After(limit):
		}
		return exited()
	}
	if stopped, _ := exited(); stopped {
		return finish("already_exited")
	}
	if b.socket != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		// Use a dedicated socket so the acknowledgement cannot queue behind
		// event handlers using the controller lock. Keep it alive until exit.
		session, err := openCDPSession(ctx, b.socket)
		b.closeErr = err
		if session != nil {
			defer session.Close()
			_, b.closeErr = session.call(ctx, "", "Browser.close", nil)
		}
		cancel()
		b.socket = ""
		logger.Log("INFO", "Chrome", fmt.Sprintf("Owned process %d Browser.close acknowledged=%t error=%v",
			b.cmd.Process.Pid, b.closeErr == nil, b.closeErr))
		// Chrome acknowledges CDP before the process finishes writing its profile.
		stopped, probeErr := wait(20 * time.Second)
		if stopped {
			return finish("graceful")
		}
		if probeErr != nil {
			logger.Log("WARN", "Chrome", fmt.Sprintf("Owned process %d exit probe: %v", b.cmd.Process.Pid, probeErr))
		}
	}
	// Use one ownership handle. Terminating the job and then terminating its
	// root races Windows process teardown and can return ACCESS_DENIED.
	var forceErr error
	active, countErr := b.job.ActiveProcessCount()
	if b.job != nil {
		forceErr = b.job.Terminate()
	} else {
		forceErr = b.cmd.Process.Kill()
	}
	logger.Log("WARN", "Chrome", fmt.Sprintf("Escalated owned process %d shutdown with job=%t active=%d count_error=%v force_error=%v",
		b.cmd.Process.Pid, b.job != nil, active, countErr, forceErr))
	stopped, probeErr := wait(12 * time.Second)
	if stopped {
		return finish("forced_cleanup")
	}
	b.shutdown = "survived"
	active, countErr = b.job.ActiveProcessCount()
	err := fmt.Errorf("owned Chrome process %d exit not confirmed (job active=%d): %w", b.cmd.Process.Pid, active,
		errors.Join(context.DeadlineExceeded, b.jobErr, b.closeErr, forceErr, countErr, probeErr))
	logger.Log("ERROR", "Chrome", err.Error())
	return err
}

// Open the user's normal browser, never a controlled debugging profile.
func OpenPersonalChrome(site string) error {
	u, err := url.Parse(site)
	if err != nil || u.User != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" || u.Path != "/" || u.Scheme != "https" && !(u.Scheme == "http" && u.Hostname() == "127.0.0.1") {
		return errors.New("expected an HTTPS origin or local loopback test page")
	}
	path, err := desktop.ResolveDesktopLaunchTarget("chrome.exe")
	if err != nil {
		return err
	}
	cmd := exec.Command(path, site)
	cmd.Dir = filepath.Dir(path)
	if err = cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func (c *ChromeController) newClient(base string) *cdpClient {
	client := newCDPClient(base)
	client.generation = c.generation
	return client
}

func (c *ChromeController) devTools(ctx context.Context, allowLaunch bool) (*cdpClient, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if configured := strings.TrimSpace(os.Getenv("TTGIDE_BROWSER_CDP_URL")); configured != "" {
		base, err := normalizeCDPBase(configured)
		if err != nil {
			return nil, err
		}
		return c.newClient(base), nil
	}
	if c.baseURL != "" {
		probe := c.newClient(c.baseURL)
		var version map[string]any
		if probe.getJSON(ctx, "/json/version", &version) == nil {
			return probe, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if !allowLaunch {
		return nil, nil
	}
	if c.browser != nil || c.baseURL != "" {
		if err := c.closeLocked(); err != nil {
			return nil, err
		}
	}
	if c.profileDir == "" {
		return nil, fmt.Errorf("Chrome profile directory is not configured")
	}
	browserPath := findBrowserExecutable()
	if browserPath == "" {
		return nil, fmt.Errorf("Google Chrome or Microsoft Edge was not found")
	}
	if err := os.MkdirAll(c.profileDir, 0700); err != nil {
		return nil, fmt.Errorf("create dedicated browser profile: %w", err)
	}
	activePort := filepath.Join(c.profileDir, "DevToolsActivePort")
	if data, err := os.ReadFile(activePort); err == nil {
		port, _, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
		if _, err := strconv.Atoi(strings.TrimSpace(port)); err == nil {
			base := "http://127.0.0.1:" + strings.TrimSpace(port)
			probe := c.newClient(base)
			var version map[string]any
			if probe.getJSON(ctx, "/json/version", &version) == nil {
				c.baseURL = base
				return probe, nil
			}
		}
	}
	// Only a freshly written marker can authorize Browser.close on a process
	// launched by this controller.
	if err := os.Remove(activePort); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("clear stale Chrome DevTools port: %w", err)
	}
	cmd := exec.Command(browserPath,
		"--remote-debugging-port=0",
		"--remote-allow-origins=*",
		"--user-data-dir="+c.profileDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-mode",
		"--new-window",
		"about:blank",
	)
	browser, err := startChrome(cmd)
	if err != nil {
		return nil, fmt.Errorf("launch Chrome: %w", err)
	}
	c.browser = browser
	deadline := time.NewTimer(12 * time.Second)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer deadline.Stop()
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, errors.Join(ctx.Err(), c.closeLocked())
		case <-deadline.C:
			return nil, errors.Join(fmt.Errorf("Chrome did not expose its DevTools port within 12 seconds"), c.closeLocked())
		case <-browser.done:
			return nil, errors.Join(fmt.Errorf("Chrome exited before exposing its DevTools port"), c.closeLocked())
		case <-ticker.C:
			data, err := os.ReadFile(activePort)
			if err != nil {
				continue
			}
			port, socketPath, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
			port = strings.TrimSpace(port)
			if portNumber, err := strconv.Atoi(port); err != nil || portNumber < 1 || portNumber > 65535 {
				continue
			}
			probe := c.newClient("http://127.0.0.1:" + port)
			if socket, err := probe.browserWebSocket(ctx); err == nil {
				socketPath = strings.TrimSpace(socketPath)
				if strings.HasPrefix(socketPath, "/devtools/browser/") && socket == "ws://127.0.0.1:"+port+socketPath {
					browser.socket = socket
				}
				c.baseURL = probe.endpoint
				return probe, nil
			}
		}
	}
}

// [ChromeController.target] Tác dụng: Xử lý nghiệp vụ target | Gọi tới: client.targets, client.browserWebSocket, client.call, json.Unmarshal.
func (c *ChromeController) target(ctx context.Context, client *cdpClient, sessionID string, allowCreate bool) (chromeTarget, error) {
	if sessionID == "" {
		sessionID = "default"
	}
	targets, err := client.targets(ctx)
	if err != nil {
		return chromeTarget{}, err
	}
	c.mu.Lock()
	preferred := c.sessionTargets[sessionID]
	c.mu.Unlock()
	for _, target := range targets {
		if target.ID == preferred && target.Type == "page" {
			return target, nil
		}
	}
	if !allowCreate {
		return chromeTarget{}, errors.New("no active browser tab for this session; list tabs and select an authorized existing tab before reading")
	}
	wsURL, err := client.browserWebSocket(ctx)
	if err != nil {
		return chromeTarget{}, err
	}
	created, err := client.call(ctx, wsURL, "Target.createTarget", map[string]any{"url": "about:blank", "newWindow": false})
	if err != nil {
		return chromeTarget{}, err
	}
	var createdTarget struct {
		TargetID string `json:"targetId"`
	}
	if err := json.Unmarshal(created, &createdTarget); err != nil || createdTarget.TargetID == "" {
		return chromeTarget{}, fmt.Errorf("Chrome did not return a new tab ID")
	}
	targets, err = client.targets(ctx)
	if err != nil {
		return chromeTarget{}, err
	}
	for _, target := range targets {
		if target.ID == createdTarget.TargetID {
			c.mu.Lock()
			c.sessionTargets[sessionID] = target.ID
			c.mu.Unlock()
			return target, nil
		}
	}
	return chromeTarget{}, fmt.Errorf("new Chrome tab was not listed by DevTools")
}

// [ChromeController.Control] Tác dụng: Xử lý nghiệp vụ control | Gọi tới: c.devTools, client.targets, json.Marshal, browserStringArg, c.setSessionTarget, client.browserWebSocket, validateChromeURL, client.call, json.Unmarshal, c.target, json.RawMessage, c.browserSession, session.attachedTargets, truncateBrowserText, c.enableDownloadsForWorkspace, c.downloadReport, session.hasAttached, frameSession.call, call, c.evaluate, DecodeString, browserArtifactDir, os.WriteFile.
func (c *ChromeController) Control(ctx context.Context, workspace, sessionID, action string, args map[string]any) (string, error) {
	observation := capabilities.BrowserObservationScript(action, browserStringArg(args, "expression"))
	client, err := c.devTools(ctx, action != "tabs" && action != "switch_tab" && action != "close_tab" && observation == "")
	if err != nil {
		return "", err
	}
	if client == nil && (observation != "" || action == "switch_tab" || action == "close_tab") {
		return "", errors.New("no active browser tab for this session; reading or selecting a tab does not launch a browser")
	}
	if action == "tabs" {
		if client == nil {
			return "[]", nil
		}
		targets, err := client.targets(ctx)
		if err != nil {
			return "", err
		}
		pages := make([]chromeTarget, 0, len(targets))
		for _, target := range targets {
			if target.Type == "page" {
				target.WebSocketDebuggerURL = ""
				pages = append(pages, target)
			}
		}
		encoded, _ := json.Marshal(pages)
		return string(encoded), nil
	}
	if action == "switch_tab" {
		targetID := browserStringArg(args, "target_id")
		if targetID == "" {
			return "", fmt.Errorf("target_id is required")
		}
		targets, err := client.targets(ctx)
		if err != nil {
			return "", err
		}
		for _, target := range targets {
			if target.ID == targetID && target.Type == "page" {
				boundTarget := c.setSessionTarget(sessionID, target.ID)
				digest := sha256.Sum256([]byte(sessionID + "\n" + boundTarget))
				capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{StateReadbackSHA256: fmt.Sprintf("%x", digest)})
				return fmt.Sprintf("Switched to tab %q (%s)", target.Title, target.URL), nil
			}
		}
		return "", fmt.Errorf("Chrome tab %q was not found", targetID)
	}
	if action == "new_tab" {
		wsURL, err := client.browserWebSocket(ctx)
		if err != nil {
			return "", err
		}
		url := browserStringArg(args, "url")
		if url == "" {
			url = "about:blank"
		}
		if err := validateChromeURL(url); err != nil {
			return "", err
		}
		created, err := client.call(ctx, wsURL, "Target.createTarget", map[string]any{"url": url, "newWindow": false})
		if err != nil {
			return "", err
		}
		var response struct {
			TargetID string `json:"targetId"`
		}
		if err := json.Unmarshal(created, &response); err != nil || response.TargetID == "" {
			return "", fmt.Errorf("Chrome did not return a new tab ID")
		}
		c.setSessionTarget(sessionID, response.TargetID)
		if err := verifyTabChange(ctx, client.targets, response.TargetID, url); err != nil {
			return "Created tab " + response.TargetID + " but its destination is unverified. Inspect tabs before retrying.", err
		}
		return "Opened a new Chrome tab: " + response.TargetID, nil
	}
	if action == "frames" {
		target, err := c.target(ctx, client, sessionID, true)
		if err != nil {
			return "", err
		}
		if target.WebSocketDebuggerURL == "" {
			return "", fmt.Errorf("Chrome tab has no DevTools WebSocket")
		}
		result, err := client.call(ctx, target.WebSocketDebuggerURL, "Page.getFrameTree", map[string]any{})
		if err != nil {
			return "", err
		}
		// A frame tree lists frame ids, but acting on a cross-origin frame needs
		// the flattened child sessionId. Report both so the agent can pass the
		// session id back as frame_id without a second lookup.
		payload := map[string]any{"frameTree": json.RawMessage(result)}
		if session, sessErr := c.browserSession(ctx, client); sessErr == nil {
			payload["attachedSessions"] = session.attachedTargets()
		}
		encoded, _ := json.Marshal(payload)
		return truncateBrowserText(string(encoded), 20000), nil
	}
	if action == "handle_dialog" {
		target, err := c.target(ctx, client, sessionID, true)
		if err != nil {
			return "", err
		}
		if target.WebSocketDebuggerURL == "" {
			return "", fmt.Errorf("Chrome tab has no DevTools WebSocket")
		}
		dialogAction := strings.ToLower(strings.TrimSpace(browserStringArg(args, "dialog_action")))
		if dialogAction != "accept" && dialogAction != "dismiss" {
			return "", fmt.Errorf("dialog_action must be accept or dismiss")
		}
		params := map[string]any{"accept": dialogAction == "accept", "promptText": browserStringArg(args, "prompt_text")}
		if _, err := client.call(ctx, target.WebSocketDebuggerURL, "Page.handleJavaScriptDialog", params); err != nil {
			return "", err
		}
		return "Handled JavaScript dialog: " + dialogAction, nil
	}
	if action == "set_download_directory" {
		_, downloadDir, err := c.enableDownloadsForWorkspace(ctx, client, workspace)
		if err != nil {
			return "", err
		}
		return "Chrome downloads will be saved in " + downloadDir, nil
	}
	if action == "downloads" {
		return c.downloadReport(browserStringArg(args, "guid"))
	}

	target, err := c.target(ctx, client, sessionID, observation == "" && action != "close_tab")
	if err != nil {
		return "", err
	}
	if action == "close_tab" {
		wsURL, err := client.browserWebSocket(ctx)
		if err != nil {
			return "", err
		}
		if _, err := client.call(ctx, wsURL, "Target.closeTarget", map[string]any{"targetId": target.ID}); err != nil {
			return "", err
		}
		if err := verifyTabChange(ctx, client.targets, target.ID, ""); err != nil {
			return "", err
		}
		c.setSessionTarget(sessionID, "")
		return "Closed Chrome tab " + target.ID, nil
	}
	if target.WebSocketDebuggerURL == "" {
		return "", fmt.Errorf("Chrome tab has no DevTools WebSocket")
	}
	// A frame-scoped call rides the persistent flattened socket: a cross-origin
	// iframe or popup exists only as a child sessionId there, never on the
	// page's own one-shot WebSocket. Without frame_id every action keeps the
	// previous page-target behaviour.
	frameID := browserStringArg(args, "frame_id")
	if frameID == "" {
		frameID = browserStringArg(args, "frameId")
	}
	var frameSession *cdpSession
	if frameID != "" {
		session, err := c.browserSession(ctx, client)
		if err != nil {
			return "", err
		}
		if !session.hasAttached(frameID) {
			return "", fmt.Errorf("frame_id %q is not an attached frame session; run action=\"frames\" to list live frame sessions", frameID)
		}
		frameSession = session
	}
	call := func(method string, params any) (json.RawMessage, error) {
		if frameSession != nil {
			return frameSession.call(ctx, frameID, method, params)
		}
		return client.call(ctx, target.WebSocketDebuggerURL, method, params)
	}
	if observation != "" {
		if frameSession == nil {
			session, err := openCDPSession(ctx, target.WebSocketDebuggerURL)
			if err != nil {
				return "", err
			}
			defer session.Close()
			call = func(method string, params any) (json.RawMessage, error) {
				return session.call(ctx, "", method, params)
			}
		}
		return c.observePage(call, observation)
	}
	switch action {
	case "open", "navigate":
		url := browserStringArg(args, "url")
		if err := validateChromeURL(url); err != nil {
			return "", err
		}
		navigation, err := call("Page.navigate", map[string]any{"url": url})
		if err != nil {
			return "", err
		}
		var accepted struct {
			FrameID    string `json:"frameId"`
			ErrorText  string `json:"errorText"`
			IsDownload bool   `json:"isDownload"`
		}
		if err := json.Unmarshal(navigation, &accepted); err != nil {
			return "", fmt.Errorf("decode browser navigation: %w", err)
		}
		if accepted.ErrorText != "" {
			return "", fmt.Errorf("browser navigation failed: %s", accepted.ErrorText)
		}
		if accepted.FrameID == "" || accepted.IsDownload {
			return "", errors.New("browser did not report a page navigation")
		}
		if err := c.verifyNavigation(ctx, call, target.ID, accepted.FrameID, url); err != nil {
			return "", err
		}
		return "Navigated Chrome tab to " + url, nil
	case "click":
		selector := browserStringArg(args, "selector")
		if selector == "" {
			return "", fmt.Errorf("selector is required")
		}
		selectorJSON, _ := json.Marshal(selector)
		expression := fmt.Sprintf(`(() => { const e=document.querySelector(%s); if(!e) throw new Error("No element matches selector"); e.click(); return "clicked"; })()`, selectorJSON)
		return c.evaluate(ctx, call, expression)
	case "type":
		selector := browserStringArg(args, "selector")
		text := browserStringArg(args, "text")
		if selector == "" {
			return "", fmt.Errorf("selector is required")
		}
		selectorJSON, _ := json.Marshal(selector)
		if _, err := c.evaluate(ctx, call, fmt.Sprintf(`(() => { const e=document.querySelector(%s); if(!e) throw new Error("No element matches selector"); e.focus(); return true; })()`, selectorJSON)); err != nil {
			return "", err
		}
		if _, err := call("Input.insertText", map[string]any{"text": text}); err != nil {
			return "", err
		}
		return "Typed text into " + selector, nil
	case "press_key":
		key := browserStringArg(args, "key")
		if key == "" {
			return "", fmt.Errorf("key is required")
		}
		if _, err := call("Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "key": key}); err != nil {
			return "", err
		}
		_, err := call("Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": key})
		return "Pressed " + key, err
	case "back", "forward":
		return c.evaluate(ctx, call, "history."+action+"()")
	case "reload":
		_, err := call("Page.reload", map[string]any{"ignoreCache": true})
		return "Reloaded Chrome tab", err
	case "evaluate":
		expression := browserStringArg(args, "expression")
		if strings.TrimSpace(expression) == "" {
			return "", fmt.Errorf("expression is required")
		}
		return c.evaluate(ctx, call, expression)
	case "screenshot":
		result, err := call("Page.captureScreenshot", map[string]any{"format": "png", "captureBeyondViewport": false})
		if err != nil {
			return "", err
		}
		var image struct {
			Data string `json:"data"`
		}
		if err := json.Unmarshal(result, &image); err != nil || image.Data == "" {
			return "", fmt.Errorf("Chrome returned an empty screenshot")
		}
		data, err := base64.StdEncoding.DecodeString(image.Data)
		if err != nil {
			return "", err
		}
		if workspace == "" {
			workspace = c.workspaceRoot
		}
		dir, err := browserArtifactDir(workspace)
		if err != nil {
			return "", err
		}
		path := filepath.Join(dir, fmt.Sprintf("chrome-%d.png", time.Now().UnixMilli()))
		if err := os.WriteFile(path, data, 0600); err != nil {
			return "", err
		}
		return fmt.Sprintf("Screenshot saved to %s (%d bytes); image is attached to the model request when the selected model supports vision.", path, len(data)), nil
	default:
		return "", fmt.Errorf("unsupported browser action %q", action)
	}
}

// [validateChromeURL] Tác dụng: Xác thực dữ liệu chrome url | Gọi tới: url.Parse, u.Hostname.
func validateChromeURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" {
		return fmt.Errorf("browser URL must include a scheme")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		if u.Hostname() == "" || u.User != nil {
			return fmt.Errorf("browser URL must have a valid host and cannot contain credentials")
		}
	case "about", "chrome", "edge", "file":
		if u.User != nil {
			return fmt.Errorf("invalid browser URL")
		}
	default:
		return fmt.Errorf("Chrome navigation does not allow the %q URL scheme", u.Scheme)
	}
	return nil
}

// [browserArtifactDir] Tác dụng: Xử lý nghiệp vụ trình duyệt tự động tệp thành phẩm (Artifact) dir | Gọi tới: filepath.Abs, filepath.EvalSymlinks, os.MkdirAll, filepath.Rel, filepath.IsAbs.
func browserArtifactDir(workspace string, extra ...string) (string, error) {
	if strings.TrimSpace(workspace) == "" {
		return "", fmt.Errorf("workspace directory is required for browser files")
	}
	root, err := filepath.Abs(workspace)
	if err != nil {
		return "", err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve browser workspace: %w", err)
	}
	dir := root
	for _, part := range append([]string{".ttgide", "browser"}, extra...) {
		dir = filepath.Join(dir, part)
		if err := os.MkdirAll(dir, 0700); err != nil {
			return "", err
		}
		dir, err = filepath.EvalSymlinks(dir)
		if err != nil {
			return "", fmt.Errorf("resolve browser output directory: %w", err)
		}
		rel, relErr := filepath.Rel(root, dir)
		if relErr != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("browser output directory resolves outside the workspace")
		}
	}
	return dir, nil
}

func sameBrowserURL(destination, actual string) bool {
	expected, expectedErr := url.Parse(destination)
	observed, observedErr := url.Parse(actual)
	return expectedErr == nil && observedErr == nil &&
		strings.EqualFold(expected.Scheme, observed.Scheme) &&
		expected.Opaque == observed.Opaque && expected.User == nil && observed.User == nil && strings.EqualFold(expected.Host, observed.Host) &&
		strings.TrimPrefix(expected.EscapedPath(), "/") == strings.TrimPrefix(observed.EscapedPath(), "/") &&
		equivalentQuery(expected.RawQuery, observed.RawQuery) && expected.Fragment == observed.Fragment
}

func equivalentQuery(a, b string) bool {
	if a == b {
		return true
	}
	left, e1 := url.ParseQuery(a)
	right, e2 := url.ParseQuery(b)
	return e1 == nil && e2 == nil && left.Encode() == right.Encode()
}

// Only poll the target inventory. Never replay creation or closing during readback.
// Empty destination means close. A missing or malformed inventory is not proof.
func verifyTabChange(ctx context.Context, list func(context.Context) ([]chromeTarget, error), id, destination string) error {
	if id == "" {
		return errors.New("missing tab identity")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		targets, err := list(ctx)
		if err == nil && targets != nil && ctx.Err() == nil {
			match := destination == ""
			for _, target := range targets {
				if target.ID != id {
					continue
				}
				match = destination != "" && target.Type == "page" && sameBrowserURL(destination, target.URL)
				break
			}
			if match {
				digest := sha256.Sum256([]byte("tab\n" + id + "\n" + destination))
				capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{StateReadbackSHA256: fmt.Sprintf("%x", digest)})
				return nil
			}
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	return fmt.Errorf("could not confirm browser tab state: %w", ctx.Err())
}

// [ChromeController.evaluate] Tác dụng: Xử lý nghiệp vụ evaluate | Gọi tới: call, json.Unmarshal, truncateBrowserText, json.Marshal.
func (c *ChromeController) verifyNavigation(ctx context.Context, call func(string, any) (json.RawMessage, error), targetID, frameID, destination string) error {
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(75 * time.Millisecond)
	defer tick.Stop()
	for {
		actual, err := c.evaluate(ctx, call, "location.href")
		if err == nil {
			if sameBrowserURL(destination, actual) {
				digest := sha256.Sum256([]byte(targetID + "\n" + frameID + "\n" + actual))
				capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{StateReadbackSHA256: fmt.Sprintf("%x", digest)})
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("browser accepted navigation but the requested URL could not be verified in the target")
		case <-tick.C:
		}
	}
}

func (c *ChromeController) evaluate(ctx context.Context, call func(string, any) (json.RawMessage, error), expression string) (string, error) {
	return evaluateBrowserScript(call, map[string]any{"expression": expression, "returnByValue": true, "awaitPromise": true})
}

func (c *ChromeController) observePage(call func(string, any) (json.RawMessage, error), expression string) (string, error) {
	result, err := call("Page.getFrameTree", nil)
	if err != nil {
		return "", err
	}
	var tree struct {
		FrameTree struct {
			Frame struct {
				ID string `json:"id"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if err := json.Unmarshal(result, &tree); err != nil {
		return "", err
	}
	if tree.FrameTree.Frame.ID == "" {
		return "", errors.New("Chrome did not return the document frame ID")
	}
	result, err = call("Page.createIsolatedWorld", map[string]any{"frameId": tree.FrameTree.Frame.ID, "worldName": "ttg-page-observation"})
	if err != nil {
		return "", err
	}
	var world struct {
		ContextID int `json:"executionContextId"`
	}
	if err := json.Unmarshal(result, &world); err != nil {
		return "", err
	}
	if world.ContextID <= 0 {
		return "", errors.New("Chrome did not return the isolated context ID")
	}
	return evaluateBrowserScript(call, map[string]any{"expression": expression, "returnByValue": true, "contextId": world.ContextID})
}

func evaluateBrowserScript(call func(string, any) (json.RawMessage, error), params map[string]any) (string, error) {
	result, err := call("Runtime.evaluate", params)
	if err != nil {
		return "", err
	}
	var response struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(result, &response); err != nil {
		return "", err
	}
	if response.ExceptionDetails != nil {
		message := response.ExceptionDetails.Exception.Description
		if message == "" {
			message = response.ExceptionDetails.Text
		}
		return "", fmt.Errorf("browser JavaScript error: %s", message)
	}
	value := response.Result.Value
	if text, ok := value.(string); ok {
		return truncateBrowserText(text, 20000), nil
	}
	encoded, _ := json.Marshal(value)
	return truncateBrowserText(string(encoded), 20000), nil
}

// [truncateBrowserText] Tác dụng: Xử lý nghiệp vụ truncate trình duyệt tự động text | Tệp: internal/capabilities/tools/web/browser_control.go.
func truncateBrowserText(value string, max int) string {
	if len([]rune(value)) <= max {
		return value
	}
	runes := []rune(value)
	return string(runes[:max]) + "\n...[truncated]"
}

// [browserStringArg] Tác dụng: Xử lý nghiệp vụ trình duyệt tự động string arg | Tệp: internal/capabilities/tools/web/browser_control.go.
func browserStringArg(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return value
}

// [ChromeController.setSessionTarget] Tác dụng: Thiết lập cấu hình / giá trị cho phiên hội thoại (Session) target | Tệp: internal/capabilities/tools/web/browser_control.go.
func (c *ChromeController) setSessionTarget(sessionID, targetID string) string {
	if sessionID == "" {
		sessionID = "default"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if targetID == "" {
		delete(c.sessionTargets, sessionID)
	} else {
		c.sessionTargets[sessionID] = targetID
	}
	return c.sessionTargets[sessionID]
}

// [RegisterBrowserControlTool] Tác dụng: Đăng ký năng lực / công cụ trình duyệt tự động control công cụ (Tool Call) | Gọi tới: os.Getenv, os.UserCacheDir, os.TempDir, NewChromeController, m.Register.
func RegisterBrowserControlTool(m *capabilities.Manager, workspaceRoot string, controller *ChromeController) {
	if controller == nil {
		profileRoot := os.Getenv("LOCALAPPDATA")
		if profileRoot == "" {
			profileRoot, _ = os.UserCacheDir()
		}
		if profileRoot == "" {
			profileRoot = os.TempDir()
		}
		controller = NewChromeController(filepath.Join(profileRoot, "TTGIDE", "ChromeProfile"), workspaceRoot)
	}
	m.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{
		Name: "browser_control", Category: "browser", RequiresAuth: true,
		Description: "Control a visible persistent Chrome/Edge browser using Chrome DevTools Protocol. Use snapshot for the current page's title, URL and visible text, or get_text for just visible text. Both read the existing session tab. Other actions: tabs, new_tab, switch_tab, close_tab, open/navigate, frames, click, type, press_key, back, forward, reload, evaluate JavaScript, handle_dialog, set_download_directory, downloads, screenshot. Preserve requested URLs. Inspect the live page to select matching links instead of guessing IDs or assuming the first result matches. Downloads save under .ttgide/browser/downloads; each session owns an isolated tab.",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{
			"action":   map[string]any{"type": "string", "enum": []string{"tabs", "new_tab", "switch_tab", "close_tab", "open", "navigate", "snapshot", "get_text", "frames", "click", "type", "press_key", "back", "forward", "reload", "evaluate", "handle_dialog", "set_download_directory", "downloads", "screenshot"}},
			"frame_id": map[string]any{"type": "string", "description": "Optional attached frame session id from action=frames (attachedSessions). Routes click/type/press_key/evaluate/snapshot/screenshot into that cross-origin iframe or popup instead of the top-level page."},
			"url":      map[string]any{"type": "string"}, "target_id": map[string]any{"type": "string"}, "selector": map[string]any{"type": "string"},
			"guid": map[string]any{"type": "string"},
			"text": map[string]any{"type": "string"}, "key": map[string]any{"type": "string"}, "expression": map[string]any{"type": "string"},
			"dialog_action": map[string]any{"type": "string", "enum": []string{"accept", "dismiss"}}, "prompt_text": map[string]any{"type": "string"},
		}, "required": []string{"action"}},
	}, Handler: func(ctx context.Context, args map[string]any) (string, error) {
		action := strings.ToLower(strings.TrimSpace(browserStringArg(args, "action")))
		if action == "open_url" || action == "go_to" {
			action = "navigate"
		}
		sessionID := browserStringArg(args, "_session_id")
		return controller.Control(ctx, workspaceRoot, sessionID, action, args)
	}})
}

// --- browser_downloads.go ---
const maxTrackedDownloads = 100

// browserDownload is one CDP download, keyed by the guid Chrome assigns.
// Path stays empty until the transfer completes and the guid file is renamed
// to the suggested filename inside the download directory.
// [browserDownload] Cấu trúc dữ liệu (struct) biểu diễn trình duyệt tự động download (internal/capabilities/tools/web/browser_control.go).
type browserDownload struct {
	GUID              string     `json:"guid"`
	URL               string     `json:"url,omitempty"`
	SuggestedFilename string     `json:"suggested_filename,omitempty"`
	State             string     `json:"state"`
	ReceivedBytes     int64      `json:"received_bytes"`
	TotalBytes        int64      `json:"total_bytes"`
	Path              string     `json:"path,omitempty"`
	StartedAt         time.Time  `json:"started_at"`
	FinishedAt        *time.Time `json:"finished_at,omitempty"`
}

// downloadTracker records download events and, on completion, moves the guid
// file Chrome wrote to its suggested filename. Nothing leaves the directory
// the tracker was built for.
// [downloadTracker] Cấu trúc dữ liệu (struct) biểu diễn download tracker (internal/capabilities/tools/web/browser_control.go).
type downloadTracker struct {
	mu    sync.Mutex
	dir   string
	items map[string]*browserDownload
	order []string
}

// [newDownloadTracker] Tác dụng: Khởi tạo đối tượng mới cho download tracker | Tệp: internal/capabilities/tools/web/browser_control.go.
func newDownloadTracker(dir string) *downloadTracker {
	return &downloadTracker{dir: dir, items: make(map[string]*browserDownload)}
}

// [downloadTracker.Directory] Tác dụng: Xử lý nghiệp vụ directory | Tệp: internal/capabilities/tools/web/browser_control.go.
func (t *downloadTracker) Directory() string { return t.dir }

// [downloadTracker.begin] Tác dụng: Xử lý nghiệp vụ begin | Gọi tới: json.Unmarshal, t.evictLocked.
func (t *downloadTracker) begin(params json.RawMessage) {
	var event struct {
		GUID              string `json:"guid"`
		URL               string `json:"url"`
		SuggestedFilename string `json:"suggestedFilename"`
	}
	if json.Unmarshal(params, &event) != nil || event.GUID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if existing, ok := t.items[event.GUID]; ok {
		existing.URL = event.URL
		existing.SuggestedFilename = event.SuggestedFilename
		return
	}
	t.items[event.GUID] = &browserDownload{
		GUID: event.GUID, URL: event.URL, SuggestedFilename: event.SuggestedFilename,
		State: "inProgress", StartedAt: time.Now(),
	}
	t.order = append(t.order, event.GUID)
	t.evictLocked()
}

// [downloadTracker.progress] Tác dụng: Xử lý nghiệp vụ progress | Gọi tới: json.Unmarshal, finalizeDownload.
func (t *downloadTracker) progress(params json.RawMessage) {
	var event struct {
		GUID          string `json:"guid"`
		State         string `json:"state"`
		ReceivedBytes int64  `json:"receivedBytes"`
		TotalBytes    int64  `json:"totalBytes"`
	}
	if json.Unmarshal(params, &event) != nil || event.GUID == "" {
		return
	}
	t.mu.Lock()
	item, ok := t.items[event.GUID]
	if !ok {
		item = &browserDownload{GUID: event.GUID, State: "inProgress", StartedAt: time.Now()}
		t.items[event.GUID] = item
		t.order = append(t.order, event.GUID)
	}
	item.ReceivedBytes = event.ReceivedBytes
	item.TotalBytes = event.TotalBytes
	if event.State != "" {
		item.State = event.State
	}
	finished := item.State == "completed" || item.State == "canceled"
	dir, name := t.dir, item.SuggestedFilename
	t.mu.Unlock()

	if !finished {
		return
	}
	finalPath := ""
	if item.State == "completed" {
		finalPath = finalizeDownload(dir, event.GUID, name)
	}
	t.mu.Lock()
	if item.FinishedAt == nil {
		now := time.Now()
		item.FinishedAt = &now
	}
	if finalPath != "" {
		item.Path = finalPath
	}
	t.mu.Unlock()
}

// finalizeDownload renames Chrome's guid file to the suggested filename. Any
// name that would escape the download directory is reduced to a base name.
// [finalizeDownload] Tác dụng: Xử lý nghiệp vụ finalize download | Gọi tới: sanitizeDownloadName, os.Lstat, os.IsNotExist, filepath.Ext, os.Rename, filepath.EvalSymlinks, filepath.Rel, os.Stat.
func finalizeDownload(dir, guid, suggested string) string {
	source := filepath.Join(dir, guid)
	name := sanitizeDownloadName(suggested)
	if name == "" {
		name = guid
	}
	target := filepath.Join(dir, name)
	if target != source {
		for i := 2; i < 100; i++ {
			if _, err := os.Lstat(target); os.IsNotExist(err) {
				break
			}
			ext := filepath.Ext(name)
			target = filepath.Join(dir, strings.TrimSuffix(name, ext)+" ("+strconv.Itoa(i)+")"+ext)
		}
		if err := os.Rename(source, target); err != nil {
			target = source
		}
	}
	if resolved, err := filepath.EvalSymlinks(target); err == nil {
		if root, rootErr := filepath.EvalSymlinks(dir); rootErr == nil {
			rel, relErr := filepath.Rel(root, resolved)
			if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return ""
			}
			target = resolved
		}
	}
	if _, err := os.Stat(target); err != nil {
		return ""
	}
	return target
}

// [sanitizeDownloadName] Tác dụng: Làm sạch dữ liệu an toàn download name | Gọi tới: filepath.Base, unicode.IsControl.
func sanitizeDownloadName(name string) string {
	name = strings.TrimSpace(filepath.Base(strings.ReplaceAll(name, "\\", "/")))
	var cleaned []rune
	for _, r := range name {
		switch {
		case unicode.IsControl(r), strings.ContainsRune(`<>:"/\|?*`, r):
			cleaned = append(cleaned, '_')
		default:
			cleaned = append(cleaned, r)
		}
	}
	out := strings.Trim(string(cleaned), " .")
	if len([]rune(out)) > 120 {
		out = string([]rune(out)[:120])
	}
	if out == "" || out == "." || out == ".." {
		return ""
	}
	return out
}

// [downloadTracker.evictLocked] Tác dụng: Xử lý nghiệp vụ evict locked | Tệp: internal/capabilities/tools/web/browser_control.go.
func (t *downloadTracker) evictLocked() {
	if len(t.order) <= maxTrackedDownloads {
		return
	}
	for _, guid := range append([]string{}, t.order[:len(t.order)-maxTrackedDownloads]...) {
		if item, ok := t.items[guid]; ok && item.State != "inProgress" {
			delete(t.items, guid)
		}
	}
	keep := t.order[len(t.order)-maxTrackedDownloads:]
	t.order = append([]string{}, keep...)
}

// [downloadTracker.list] Tác dụng: Liệt kê danh sách list | Gọi tới: After.
func (t *downloadTracker) list() []browserDownload {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]browserDownload, 0, len(t.items))
	for _, guid := range t.order {
		if item, ok := t.items[guid]; ok {
			out = append(out, *item)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	return out
}

// [downloadTracker.get] Tác dụng: Lấy thông tin / trạng thái của get | Gọi tới: After.
func (t *downloadTracker) get(guid string) (browserDownload, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if guid == "" {
		var newest *browserDownload
		for _, item := range t.items {
			if newest == nil || item.StartedAt.After(newest.StartedAt) {
				newest = item
			}
		}
		if newest == nil {
			return browserDownload{}, false
		}
		return *newest, true
	}
	item, ok := t.items[guid]
	if !ok {
		return browserDownload{}, false
	}
	return *item, true
}

// --- browser_session.go ---
// browserSession returns the controller's persistent browser-level DevTools
// session, dialing it once and reusing it for downloads, auto-attach and
// anything else that depends on events. A closed session is replaced.
// [ChromeController.browserSession] Tác dụng: Xử lý nghiệp vụ trình duyệt tự động phiên hội thoại (Session) | Gọi tới: client.browserWebSocket, existing.Close, openCDPSession, session.onEvent, Directory, configureDownloads, session.Close, enableAutoAttach.
func (c *ChromeController) browserSession(ctx context.Context, client *cdpClient) (*cdpSession, error) {
	wsURL, err := client.browserWebSocket(ctx)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.generation != client.generation {
		c.mu.Unlock()
		return nil, fmt.Errorf("Chrome controller closed while opening DevTools")
	}
	existing, existingURL := c.session, c.sessionURL
	c.mu.Unlock()
	if existing != nil && existingURL == wsURL {
		select {
		case <-existing.done:
		default:
			return existing, nil
		}
		existing.Close()
	}
	session, err := openCDPSession(ctx, wsURL)
	if err != nil {
		return nil, err
	}
	session.onEvent(c.handleBrowserEvent)
	c.mu.Lock()
	dir := ""
	if c.downloads != nil {
		dir = c.downloads.Directory()
	}
	c.mu.Unlock()
	// Configure before publishing the session: a failed configureDownloads
	// must not leave a half-initialized socket reachable by other calls.
	if dir != "" {
		if err := configureDownloads(ctx, session, dir); err != nil {
			session.Close()
			return nil, err
		}
		_ = enableAutoAttach(ctx, session)
	}
	c.mu.Lock()
	if c.generation != client.generation {
		c.mu.Unlock()
		session.Close()
		return nil, fmt.Errorf("Chrome controller closed while opening DevTools")
	}
	if active := c.session; active != nil && c.sessionURL == wsURL {
		select {
		case <-active.done:
		default:
			c.mu.Unlock()
			session.Close()
			return active, nil
		}
	}
	c.session, c.sessionURL = session, wsURL
	c.mu.Unlock()
	return session, nil
}

// configureDownloads turns on download events and points Chrome at dir.
// The page-level variant is a fallback for browsers that refuse the browser
// target command (older DevTools protocol versions).
// [configureDownloads] Tác dụng: Cấu hình thông số cho downloads | Gọi tới: session.call, session.attachedTargets.
func configureDownloads(ctx context.Context, session *cdpSession, dir string) error {
	_, err := session.call(ctx, "", "Browser.setDownloadBehavior", map[string]any{
		"behavior": "allowAndName", "downloadPath": dir, "eventsEnabled": true,
	})
	if err == nil {
		return nil
	}
	for _, target := range session.attachedTargets() {
		if _, pageErr := session.call(ctx, target, "Page.setDownloadBehavior", map[string]any{
			"behavior": "allowAndName", "downloadPath": dir,
		}); pageErr == nil {
			return nil
		}
	}
	return err
}

// enableAutoAttach makes Chrome report cross-origin iframes and popups. With
// flatten the child session rides the same socket, so frame work does not
// need a second dial.
// [enableAutoAttach] Tác dụng: Xử lý nghiệp vụ enable auto attach | Gọi tới: session.call.
func enableAutoAttach(ctx context.Context, session *cdpSession) error {
	_, err := session.call(ctx, "", "Target.setAutoAttach", map[string]any{
		"autoAttach": true, "waitForDebuggerOnStart": false, "flatten": true,
	})
	return err
}

// attachedTargets lists page sessions known to the socket, used as the
// fallback path for the page-scoped download command.
// [cdpSession.attachedTargets] Tác dụng: Xử lý nghiệp vụ attached targets | Tệp: internal/capabilities/tools/web/browser_control.go.
func (s *cdpSession) attachedTargets() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, 0, len(s.attached))
	for id := range s.attached {
		ids = append(ids, id)
	}
	return ids
}

// hasAttached reports whether sessionID is a live child session on this socket.
// [cdpSession.hasAttached] Tác dụng: Kiểm tra sự tồn tại của attached | Tệp: internal/capabilities/tools/web/browser_control.go.
func (s *cdpSession) hasAttached(sessionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attached[sessionID]
}

// [cdpSession.trackAttached] Tác dụng: Xử lý nghiệp vụ track attached | Tệp: internal/capabilities/tools/web/browser_control.go.
func (s *cdpSession) trackAttached(sessionID string, attached bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attached == nil {
		s.attached = make(map[string]bool)
	}
	if attached {
		s.attached[sessionID] = true
	} else {
		delete(s.attached, sessionID)
	}
}

// handleBrowserEvent keeps the download tracker current and notes attached
// child sessions so the fallback download path can address them.
// [ChromeController.handleBrowserEvent] Tác dụng: Xử lý sự kiện / yêu cầu trình duyệt tự động sự kiện hệ thống | Gọi tới: json.Unmarshal, session.trackAttached, tracker.begin, tracker.progress.
func (c *ChromeController) handleBrowserEvent(method string, params json.RawMessage) {
	switch method {
	case "Target.attachedToTarget":
		var event struct {
			SessionID  string `json:"sessionId"`
			TargetInfo struct {
				Type string `json:"type"`
			} `json:"targetInfo"`
		}
		if json.Unmarshal(params, &event) != nil || event.SessionID == "" {
			return
		}
		c.mu.Lock()
		session := c.session
		c.mu.Unlock()
		if session != nil {
			session.trackAttached(event.SessionID, event.TargetInfo.Type == "page" || event.TargetInfo.Type == "iframe")
		}
	case "Target.detachedFromTarget":
		var event struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(params, &event) != nil {
			return
		}
		c.mu.Lock()
		session := c.session
		c.mu.Unlock()
		if session != nil {
			session.trackAttached(event.SessionID, false)
		}
	case "Page.downloadWillBegin":
		c.mu.Lock()
		tracker := c.downloads
		c.mu.Unlock()
		if tracker != nil {
			tracker.begin(params)
		}
	case "Page.downloadProgress":
		c.mu.Lock()
		tracker := c.downloads
		c.mu.Unlock()
		if tracker != nil {
			tracker.progress(params)
		}
	}
}

// enableDownloadsForWorkspace prepares the tracker for workspace, starts
// event delivery, and returns the directory Chrome will write to.
// [ChromeController.enableDownloadsForWorkspace] Tác dụng: Xử lý nghiệp vụ enable downloads for không gian làm việc (Workspace) | Gọi tới: browserArtifactDir, Directory, newDownloadTracker, c.browserSession, configureDownloads, enableAutoAttach.
func (c *ChromeController) enableDownloadsForWorkspace(ctx context.Context, client *cdpClient, workspace string) (*downloadTracker, string, error) {
	if strings.TrimSpace(workspace) == "" {
		workspace = c.workspaceRoot
	}
	dir, err := browserArtifactDir(workspace, "downloads")
	if err != nil {
		return nil, "", err
	}
	c.mu.Lock()
	if c.downloads == nil || c.downloads.Directory() != dir {
		c.downloads = newDownloadTracker(dir)
	}
	c.mu.Unlock()
	session, err := c.browserSession(ctx, client)
	if err != nil {
		return nil, "", err
	}
	if err := configureDownloads(ctx, session, dir); err != nil {
		return nil, "", err
	}
	// Auto-attach is best effort: a browser that refuses it still serves
	// downloads and the page-target commands.
	_ = enableAutoAttach(ctx, session)
	return c.downloads, dir, nil
}

// downloadReport renders tracked downloads for the agent. Paths are checked
// against the tracker directory so a file outside the workspace is never
// handed back as retrievable.
// [ChromeController.downloadReport] Tác dụng: Xử lý nghiệp vụ download report | Gọi tới: tracker.get, marshalDownload, tracker.Directory, tracker.list, json.RawMessage, json.Marshal.
func (c *ChromeController) downloadReport(guid string) (string, error) {
	c.mu.Lock()
	tracker := c.downloads
	c.mu.Unlock()
	if tracker == nil {
		return `{"downloads":[],"note":"no download directory configured; call set_download_directory first"}`, nil
	}
	if guid != "" {
		item, ok := tracker.get(guid)
		if !ok {
			return "", fmt.Errorf("no tracked download with guid %q", guid)
		}
		return marshalDownload(tracker.Directory(), item)
	}
	items := tracker.list()
	if len(items) == 0 {
		return `{"downloads":[]}`, nil
	}
	encoded := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		data, err := marshalDownload(tracker.Directory(), item)
		if err != nil {
			return "", err
		}
		encoded = append(encoded, json.RawMessage(data))
	}
	body, err := json.Marshal(map[string]any{"downloads": encoded, "directory": tracker.Directory()})
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// [marshalDownload] Tác dụng: Xử lý nghiệp vụ marshal download | Gọi tới: filepath.EvalSymlinks, filepath.Rel, os.IsNotExist, json.Marshal.
func marshalDownload(dir string, item browserDownload) (string, error) {
	if item.Path != "" {
		if resolved, err := filepath.EvalSymlinks(item.Path); err == nil {
			if root, rootErr := filepath.EvalSymlinks(dir); rootErr == nil {
				rel, relErr := filepath.Rel(root, resolved)
				if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					item.Path = ""
				}
			}
		} else if os.IsNotExist(err) {
			item.Path = ""
		}
	}
	data, err := json.Marshal(item)
	return string(data), err
}

// --- chrome_cdp.go ---
// [chromeTarget] Cấu trúc dữ liệu (struct) biểu diễn chrome target (internal/capabilities/tools/web/browser_control.go).
type chromeTarget struct {
	ID                   string `json:"id"`
	Type                 string `json:"type"`
	Title                string `json:"title"`
	URL                  string `json:"url"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl,omitempty"`
}

// [cdpClient] Cấu trúc dữ liệu (struct) biểu diễn cdp client (internal/capabilities/tools/web/browser_control.go).
type cdpClient struct {
	endpoint   string
	client     *http.Client
	seq        atomic.Uint64
	generation uint64
}

// [newCDPClient] Tác dụng: Khởi tạo đối tượng mới cho cdp client | Tệp: internal/capabilities/tools/web/browser_control.go.
func newCDPClient(base string) *cdpClient {
	return &cdpClient{endpoint: strings.TrimRight(base, "/"), client: &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{Proxy: nil}}}
}

// [cdpClient.getJSON] Tác dụng: Lấy thông tin / trạng thái của json | Gọi tới: http.NewRequestWithContext, Do, Close, Decode, json.NewDecoder.
func (c *cdpClient) getJSON(ctx context.Context, path string, target any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Chrome DevTools endpoint returned HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(target); err != nil {
		return fmt.Errorf("decode Chrome DevTools response: %w", err)
	}
	return nil
}

// [cdpClient.targets] Tác dụng: Xử lý nghiệp vụ targets | Gọi tới: c.getJSON.
func (c *cdpClient) targets(ctx context.Context) ([]chromeTarget, error) {
	var targets []chromeTarget
	err := c.getJSON(ctx, "/json/list", &targets)
	return targets, err
}

// [cdpClient.browserWebSocket] Tác dụng: Xử lý nghiệp vụ trình duyệt tự động web socket | Gọi tới: c.getJSON.
func (c *cdpClient) browserWebSocket(ctx context.Context) (string, error) {
	var version struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err := c.getJSON(ctx, "/json/version", &version); err != nil {
		return "", err
	}
	if version.WebSocketDebuggerURL == "" {
		return "", fmt.Errorf("Chrome did not provide a browser DevTools WebSocket")
	}
	return version.WebSocketDebuggerURL, nil
}

// [cdpClient.call] Tác dụng: Gọi kết nối tới call | Gọi tới: dialer.DialContext, conn.Close, ctx.Deadline, conn.SetReadDeadline, conn.SetWriteDeadline, json.Marshal, conn.WriteMessage, conn.ReadMessage, json.Unmarshal.
func (c *cdpClient) call(ctx context.Context, endpoint, method string, params any) (json.RawMessage, error) {
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second, Proxy: nil}
	conn, _, err := dialer.DialContext(ctx, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("connect to Chrome DevTools: %w", err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetReadDeadline(deadline)
		_ = conn.SetWriteDeadline(deadline)
	} else {
		deadline := time.Now().Add(15 * time.Second)
		_ = conn.SetReadDeadline(deadline)
		_ = conn.SetWriteDeadline(deadline)
	}
	id := c.seq.Add(1)
	request, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	if err := conn.WriteMessage(websocket.TextMessage, request); err != nil {
		return nil, err
	}
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return nil, fmt.Errorf("read Chrome DevTools response: %w", err)
		}
		var response struct {
			ID     uint64          `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &response); err != nil {
			continue
		}
		if response.ID != id {
			continue
		}
		if response.Error != nil {
			return nil, fmt.Errorf("CDP %s (%d): %s", method, response.Error.Code, response.Error.Message)
		}
		return response.Result, nil
	}
}

// cdpSession is a persistent DevTools connection. The one-shot call() above
// closes its socket after every command, which loses events; downloads and
// out-of-process iframes need a socket that stays open and dispatches.
// [cdpSession] Cấu trúc dữ liệu (struct) biểu diễn cdp phiên hội thoại (Session) (internal/capabilities/tools/web/browser_control.go).
type cdpSession struct {
	conn      *websocket.Conn
	writeMu   sync.Mutex
	seq       atomic.Uint64
	mu        sync.Mutex
	pending   map[uint64]chan cdpReply
	attached  map[string]bool
	handlers  []func(string, json.RawMessage)
	done      chan struct{}
	closeOnce sync.Once
}

// [cdpReply] Cấu trúc dữ liệu (struct) biểu diễn cdp reply (internal/capabilities/tools/web/browser_control.go).
type cdpReply struct {
	result json.RawMessage
	err    error
}

// [openCDPSession] Tác dụng: Mở phiên / tài nguyên cdp phiên hội thoại (Session) | Gọi tới: dialer.DialContext, session.readLoop.
func openCDPSession(ctx context.Context, endpoint string) (*cdpSession, error) {
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second, Proxy: nil}
	conn, _, err := dialer.DialContext(ctx, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("connect to Chrome DevTools: %w", err)
	}
	session := &cdpSession{conn: conn, pending: make(map[uint64]chan cdpReply), done: make(chan struct{})}
	go session.readLoop()
	return session, nil
}

// [cdpSession.onEvent] Tác dụng: Xử lý nghiệp vụ on sự kiện hệ thống | Tệp: internal/capabilities/tools/web/browser_control.go.
func (s *cdpSession) onEvent(handler func(method string, params json.RawMessage)) {
	s.mu.Lock()
	s.handlers = append(s.handlers, handler)
	s.mu.Unlock()
}

// call sends one command. A non-empty sessionID targets an attached OOPIF or
// popup (flatten mode puts sessionId at the envelope level, not in params).
// [cdpSession.call] Tác dụng: Gọi kết nối tới call | Gọi tới: json.Marshal, WriteMessage, ctx.Err.
func (s *cdpSession) call(ctx context.Context, sessionID, method string, params any) (json.RawMessage, error) {
	id := s.seq.Add(1)
	reply := make(chan cdpReply, 1)
	s.mu.Lock()
	s.pending[id] = reply
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
	}()
	message := map[string]any{"id": id, "method": method}
	if params != nil {
		message["params"] = params
	}
	if sessionID != "" {
		message["sessionId"] = sessionID
	}
	data, err := json.Marshal(message)
	if err != nil {
		return nil, err
	}
	s.writeMu.Lock()
	err = s.conn.WriteMessage(websocket.TextMessage, data)
	s.writeMu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("write Chrome DevTools command: %w", err)
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.done:
		// The peer may close immediately after sending its acknowledgement.
		select {
		case result := <-reply:
			return result.result, result.err
		default:
			return nil, fmt.Errorf("Chrome DevTools session closed")
		}
	case result := <-reply:
		return result.result, result.err
	}
}

// [cdpSession.Close] Tác dụng: Đóng kết nối / giải phóng tài nguyên close | Gọi tới: Do, Close.
func (s *cdpSession) Close() {
	s.closeOnce.Do(func() {
		close(s.done)
		_ = s.conn.Close()
	})
}

// [cdpSession.readLoop] Tác dụng: Đọc dữ liệu loop | Gọi tới: ReadMessage, s.failPending, s.Close, json.Unmarshal, handler.
func (s *cdpSession) readLoop() {
	for {
		_, raw, err := s.conn.ReadMessage()
		if err != nil {
			s.failPending()
			s.Close()
			return
		}
		var envelope struct {
			ID     uint64          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &envelope) != nil {
			continue
		}
		if envelope.ID != 0 {
			s.mu.Lock()
			reply := s.pending[envelope.ID]
			s.mu.Unlock()
			if reply == nil {
				continue
			}
			answer := cdpReply{result: envelope.Result}
			if envelope.Error != nil {
				answer.err = fmt.Errorf("CDP %d: %s", envelope.Error.Code, envelope.Error.Message)
			}
			reply <- answer
			continue
		}
		if envelope.Method == "" {
			continue
		}
		s.mu.Lock()
		handlers := append([]func(string, json.RawMessage){}, s.handlers...)
		s.mu.Unlock()
		for _, handler := range handlers {
			handler(envelope.Method, envelope.Params)
		}
	}
}

// [cdpSession.failPending] Tác dụng: Xử lý nghiệp vụ fail pending | Tệp: internal/capabilities/tools/web/browser_control.go.
func (s *cdpSession) failPending() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, reply := range s.pending {
		reply <- cdpReply{err: fmt.Errorf("Chrome DevTools session closed")}
		delete(s.pending, id)
	}
}

// [normalizeCDPBase] Tác dụng: Chuẩn hóa dữ liệu cdp base | Gọi tới: url.Parse, u.String.
func normalizeCDPBase(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid Chrome DevTools URL")
	}
	switch u.Scheme {
	case "http", "https":
		u.Path, u.RawQuery, u.Fragment = "", "", ""
		return strings.TrimRight(u.String(), "/"), nil
	case "ws", "wss":
		u.Scheme = map[string]string{"ws": "http", "wss": "https"}[u.Scheme]
		u.Path, u.RawQuery, u.Fragment = "", "", ""
		return strings.TrimRight(u.String(), "/"), nil
	default:
		return "", fmt.Errorf("Chrome DevTools URL must use http(s) or ws(s)")
	}
}
