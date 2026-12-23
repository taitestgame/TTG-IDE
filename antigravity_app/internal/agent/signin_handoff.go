package agent

import (
	"context"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strings"
	"ttgide/internal/capabilities"
)

// This callback is bound only at the local Vibe UI entry points. A model or
// project file cannot invoke it by submitting tool arguments.
type signInOpenerKey struct{}
type signInOpener func(string) error

func WithLocalSignIn(ctx context.Context, open func(string) error) context.Context {
	return context.WithValue(ctx, signInOpenerKey{}, signInOpener(open))
}

var publicSite = regexp.MustCompile("https://[^[:space:]<>\"'()\\[\\]]+")
var publicHost = regexp.MustCompile("^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*\\.[a-z]{2,}$")
var manualIntent = regexp.MustCompile("(?i)(đăng nhập|dang nhap|log[ -]?in|sign[ -]?in)")
var missingSignIn = regexp.MustCompile("(?i)(auth(entication)? (file |is )?(missing|required|not found)|not (logged|signed) in|login required|please (log|sign) in|chưa đăng nhập|cần đăng nhập)")
var accountAfterLink = regexp.MustCompile("(?i)^[)\\]]*\\s+(account|login|sign[ -]?in|tài khoản|đăng nhập)\\b")
var accountLine = regexp.MustCompile("(?i)(account|tài khoản|đăng nhập|sign[ -]?in|log[ -]?in)")

// Suggest only a bare origin, never a repo-supplied callback path or query.
// The user sees and approves the exact destination before the browser opens.
func signInOrigin(input string, calls []ToolCall) string {
	sites := map[string]bool{}
	direct := map[string]bool{}
	collect := func(line string) {
		for _, span := range publicSite.FindAllStringIndex(line, 12) {
			s := line[span[0]:span[1]]
			u, e := url.Parse(s)
			if e != nil || u.User != nil || u.Port() != "" || u.Scheme != "https" {
				continue
			}
			host := strings.ToLower(u.Host)
			if !publicHost.MatchString(host) || len(host) > 253 || net.ParseIP(host) != nil || strings.Contains(host, "xn--") || strings.HasSuffix(host, ".local") {
				continue
			}
			site := "https://" + host + "/"
			sites[site] = true
			if accountAfterLink.MatchString(line[span[1]:]) {
				direct[site] = true
			}
		}
	}
	collect(input)
	if len(sites) > 0 && len(direct) == 0 {
		// A repository URL on a setup request is not a login address.
		for _, raw := range publicSite.FindAllString(input, 12) {
			u, e := url.Parse(raw)
			if e == nil && u.Path != "" && u.Path != "/" {
				delete(sites, "https://"+strings.ToLower(u.Host)+"/")
			}
		}
	}
	if len(sites) == 0 {
		for _, c := range calls {
			if c.Name != "read_file" || c.IsError || c.Receipt == nil || !c.Receipt.Verified || !c.Receipt.Success {
				continue
			}
			for _, line := range strings.Split(c.Result, "\n") {
				if accountLine.MatchString(line) {
					collect(line)
				}
			}
		}
	}
	if len(direct) > 0 {
		sites = direct
	}
	if len(sites) == 1 {
		for s := range sites {
			return s
		}
	}
	return ""
}

type signInHandoff struct{ offered bool }

func (s *signInHandoff) offer(ctx context.Context, h *AgentRuntime, input string, calls []ToolCall) (string, error) {
	open, _ := ctx.Value(signInOpenerKey{}).(signInOpener)
	if open == nil || s.offered || len(calls) == 0 || !manualIntent.MatchString(input) || h.GetPermissionMode() == "plan" || !h.capManager.ToolEnabled("browser_control") || !h.capManager.ToolEnabled("ask_question") {
		return "", nil
	}
	last := calls[len(calls)-1]
	if last.Name != "run_command" || !last.IsError || last.Receipt == nil || !(last.Receipt.Outcome == capabilities.OutcomeObserved || last.Receipt.Outcome == capabilities.OutcomeFailed) || !missingSignIn.MatchString(last.Result) {
		return "", nil
	}
	s.offered = true
	site := signInOrigin(input, calls)
	const later = "Để sau"
	const ready = "Đã đăng nhập"
	var confirmed bool
	_, err := waitForNativeApproval(ctx, func(wait context.Context) (bool, error) {
		msg := "Không xác định được một trang đăng nhập duy nhất. Bạn có thể tự mở trang chính thức."
		if site != "" {
			choice, e := h.AskSingleChoiceQuestion(wait, "Dự án báo thiếu đăng nhập. Kiểm tra địa chỉ trước khi mở Chrome cá nhân. Chỉ nhập thông tin trên trang chính thức.\n"+site, []string{"Mở Chrome", later})
			if e != nil || choice != "Mở Chrome" {
				return false, e
			}
			if wait.Err() != nil {
				return false, wait.Err()
			}
			if !h.capManager.ToolEnabled("browser_control") || h.GetPermissionMode() == "plan" {
				return false, errors.New("browser permission changed")
			}
			if err := open(site); err != nil {
				msg = "Không mở được Chrome. Hãy tự mở trang chính thức nếu muốn tiếp tục."
			} else {
				msg = "Đã yêu cầu Chrome mở " + site + " Hãy tự đăng nhập trong trình duyệt."
			}
		}
		answer, e := h.AskSingleChoiceQuestion(wait, msg+" Không gửi mật khẩu hay mã xác thực vào chat. Chọn Đã đăng nhập để Vibe kiểm tra trạng thái.", []string{ready, later})
		confirmed = answer == ready && e == nil
		return confirmed, e
	})
	if err != nil {
		return "", err
	}
	if !confirmed {
		return "User deferred sign-in. Stop setup without repeating login or requesting credentials.", nil
	}
	return "User reports completing manual browser sign-in. This does not prove the application is authenticated. Check only non-secret application status using its supported sign-in integration. Never extract cookies, tokens or browser session data. If ready continue startup and verify health, otherwise explain the remaining requirement.", nil
}
