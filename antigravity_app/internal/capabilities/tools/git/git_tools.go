// TỆP: internal/capabilities/tools/git/git_tools.go
// MỤC ĐÍCH: Đăng ký và thực thi toàn bộ công cụ quản lý mã nguồn Git (git_action và các công cụ tương thích git_status, git_diff, git_commit).

package git

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"

	"ttgide/internal/capabilities"
)

// [runGitRunner] Tác dụng: Chạy luồng xử lý quản lý phiên bản Git runner | Gọi tới: exec.CommandContext, capabilities.HideWindow, cmd.Run, stderr.String, stdout.String.
func runGitRunner(ctx context.Context, workspaceRoot string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	capabilities.HideWindow(cmd)
	cmd.Dir = workspaceRoot
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s command failed: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// RegisterGitTools đăng ký công cụ git_action và các bí danh tương thích (git_status, git_diff, git_commit)
// [RegisterGitTools] Tác dụng: Đăng ký năng lực / công cụ quản lý phiên bản Git danh sách công cụ (Tools) | Gọi tới: RegisterGitActionTool, m.RegisterAlias.
func RegisterGitTools(m *capabilities.Manager, workspaceRoot string) {
	RegisterGitActionTool(m, workspaceRoot)
	m.RegisterAlias("git_status", "git_action")
	m.RegisterAlias("git_status", "git_action")
	m.RegisterAlias("git_diff", "git_action")
	m.RegisterAlias("git_commit", "git_action")
}

// [RegisterGitActionTool] Tác dụng: Đăng ký năng lực / công cụ quản lý phiên bản Git action công cụ (Tool Call) | Gọi tới: m.Register, runGitRunner.
func RegisterGitActionTool(m *capabilities.Manager, workspaceRoot string) {
	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:        "git_action",
			Description: "Execute Git operations: check status, view diff, commit staged changes, inspect log history, or list branches.",
			Category:    "git",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":  map[string]any{"type": "string", "enum": []string{"status", "diff", "commit", "log", "branch"}, "description": "Git action: 'status', 'diff', 'commit', 'log', or 'branch'"},
					"message": map[string]any{"type": "string", "description": "Commit message (required when action='commit')"},
					"file":    map[string]any{"type": "string", "description": "Specific file path to inspect (optional for action='diff')"},
				},
				"required": []string{"action"},
			},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			action, _ := args["action"].(string)
			if action == "" {
				if msg, _ := args["message"].(string); msg != "" {
					action = "commit"
				} else if f, _ := args["file"].(string); f != "" {
					action = "diff"
				} else {
					action = "status"
				}
			}

			switch strings.ToLower(action) {
			case "status":
				out, err := runGitRunner(ctx, workspaceRoot, "status", "--short", "--", ".", ":!.ttgide")
				if err != nil {
					return "", err
				}
				if out == "" {
					return "Working tree clean (no modified files).", nil
				}
				return out, nil

			case "diff":
				cmdArgs := []string{"diff"}
				if f, ok := args["file"].(string); ok && f != "" {
					cmdArgs = append(cmdArgs, f)
				} else {
					cmdArgs = append(cmdArgs, "--", ".", ":!.ttgide")
				}
				out, err := runGitRunner(ctx, workspaceRoot, cmdArgs...)
				if err != nil {
					return "", err
				}
				if out == "" {
					return "No code changes compared to latest commit.", nil
				}
				return out, nil

			case "commit":
				msg, _ := args["message"].(string)
				if msg == "" {
					return "", fmt.Errorf("missing commit message ('message')")
				}
				if _, err := runGitRunner(ctx, workspaceRoot, "add", "-A", "--", ".", ":!.ttgide"); err != nil {
					return "", fmt.Errorf("git add failed: %w", err)
				}
				_, _ = runGitRunner(ctx, workspaceRoot, "reset", "-q", "--", ".ttgide")
				return runGitRunner(ctx, workspaceRoot, "commit", "-m", msg)

			case "log":
				return runGitRunner(ctx, workspaceRoot, "log", "-n", "10", "--oneline")

			case "branch":
				return runGitRunner(ctx, workspaceRoot, "branch", "-a")

			default:
				return "", fmt.Errorf("unsupported Git action: %q", action)
			}
		},
	})
}
