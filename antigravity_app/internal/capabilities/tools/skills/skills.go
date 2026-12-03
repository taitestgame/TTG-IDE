// TỆP: internal/capabilities/tools/skills/skills.go
// MỤC ĐÍCH: Đăng ký và thực thi các công cụ quản lý kỹ năng Agent (skills_list, skill_view, skill_manage).

package skilltools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"ttgide/internal/capabilities"
	"ttgide/internal/skills"
)

// [forgedToolSpec] Cấu trúc dữ liệu (struct) biểu diễn forged công cụ (Tool Call) spec (internal/capabilities/tools/skills/skills.go).
type forgedToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Runtime     string         `json:"runtime"`
	Script      string         `json:"script"`
	Parameters  map[string]any `json:"parameters,omitempty"`
	CreatedAt   string         `json:"created_at"`
}

var validForgedName = regexp.MustCompile(`^[a-z0-9_]{3,48}$`)

// [RegisterSkillsTools] Tác dụng: Đăng ký năng lực / công cụ bộ kỹ năng (Skills) danh sách công cụ (Tools) | Gọi tới: RegisterSkillsToolsWithExtra.
func RegisterSkillsTools(m *capabilities.Manager, roots ...string) {
	RegisterSkillsToolsWithExtra(m, nil, roots...)
}

// RegisterSkillsToolsWithExtra adds a provider for roots that change at
// runtime, such as installed extension packages. The provider is called on
// every request, so a package installed mid-session is visible without
// re-registering the tool.
// [RegisterSkillsToolsWithExtra] Tác dụng: Đăng ký năng lực / công cụ bộ kỹ năng (Skills) danh sách công cụ (Tools) with extra | Gọi tới: filepath.Clean, extra, m.Register, registeredSkillCapabilities, skills.CatalogForTools, out.WriteString, out.WriteByte, out.Len, skills.NewCurator, filepath.Dir, loadForgedToolsFromDisk.
func RegisterSkillsToolsWithExtra(m *capabilities.Manager, extra func() []string, roots ...string) {
	var curator *skills.Curator
	cleanRoots := make([]string, 0, len(roots))
	for _, root := range roots {
		if root != "" {
			cleanRoots = append(cleanRoots, filepath.Clean(root))
		}
	}
	allRoots := func() []string {
		out := append([]string(nil), cleanRoots...)
		if extra != nil {
			for _, root := range extra() {
				if root != "" {
					out = append(out, filepath.Clean(root))
				}
			}
		}
		return out
	}
	m.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{
		Name: "skills_list", Description: "List available project and built-in skills with descriptions; skill names may include category paths. Load a relevant skill with skill_view before applying it.", Category: "skills",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{"category": map[string]any{"type": "string"}}},
	}, Handler: func(_ context.Context, args map[string]any) (string, error) {
		availableTools, availableToolsets := registeredSkillCapabilities(m)
		catalog := skills.CatalogForTools(availableTools, availableToolsets, allRoots()...)
		category, _ := args["category"].(string)
		var out strings.Builder
		for _, skill := range catalog {
			if category != "" && !strings.EqualFold(skill.Category, category) {
				continue
			}
			out.WriteString(skill.Name)
			if skill.Description != "" {
				out.WriteString(" — ")
				out.WriteString(skill.Description)
			}
			out.WriteByte('\n')
		}
		if out.Len() == 0 {
			if category != "" {
				return fmt.Sprintf("No skills found in category %q.", category), nil
			}
			return "No skills are available in this workspace.", nil
		}
		return strings.TrimSpace(out.String()), nil
	}})
	m.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{
		Name: "skill_view", Description: "Read a skill's SKILL.md or one file inside that skill package. Use the exact name from skills_list; it may include nested category paths.", Category: "skills",
		Parameters: map[string]any{"type": "object", "properties": map[string]any{
			"name": map[string]any{"type": "string"}, "file_path": map[string]any{"type": "string", "description": "Optional path relative to the skill folder."},
			"preview": map[string]any{"type": "boolean", "description": "Set true to inspect a candidate/stale skill in read-only review mode (never active execution)."},
		}, "required": []string{"name"}},
	}, Handler: func(_ context.Context, args map[string]any) (string, error) {
		name, _ := args["name"].(string)
		previewMode, _ := args["preview"].(bool)
		name = strings.ReplaceAll(name, `\`, "/")
		if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, ":") || filepath.IsAbs(filepath.FromSlash(name)) || filepath.VolumeName(filepath.FromSlash(name)) != "" {
			return "", fmt.Errorf("invalid skill name")
		}
		for _, part := range strings.Split(name, "/") {
			if part == "" || part == "." || part == ".." {
				return "", fmt.Errorf("invalid skill name")
			}
		}
		filePath, _ := args["file_path"].(string)
		if filePath == "" {
			filePath = "SKILL.md"
		}
		filePath = filepath.FromSlash(strings.ReplaceAll(filePath, `\`, "/"))
		if filepath.IsAbs(filePath) || filepath.VolumeName(filePath) != "" || strings.Contains(filePath, ":") {
			return "", fmt.Errorf("skill file path must be relative to its skill directory")
		}
		for _, root := range allRoots() {
			dir := filepath.Join(root, filepath.FromSlash(name))
			target := filepath.Join(dir, filepath.Clean(filePath))
			rel, err := filepath.Rel(dir, target)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return "", fmt.Errorf("skill file path escapes its skill directory")
			}
			resolvedDir, err := filepath.EvalSymlinks(dir)
			if err != nil {
				continue
			}
			resolvedRoot, err := filepath.EvalSymlinks(root)
			if err != nil {
				continue
			}
			rootRel, err := filepath.Rel(resolvedRoot, resolvedDir)
			if err != nil || rootRel == ".." || strings.HasPrefix(rootRel, ".."+string(filepath.Separator)) {
				return "", fmt.Errorf("skill directory symlink escapes its skills root")
			}
			metadataPath, err := filepath.EvalSymlinks(filepath.Join(resolvedDir, "SKILL.md"))
			if err != nil {
				continue
			}
			metadataRel, err := filepath.Rel(resolvedDir, metadataPath)
			if err != nil || metadataRel == ".." || strings.HasPrefix(metadataRel, ".."+string(filepath.Separator)) {
				return "", fmt.Errorf("skill metadata symlink escapes its skill directory")
			}
			metadataInfo, err := os.Stat(metadataPath)
			if err != nil || !metadataInfo.Mode().IsRegular() || metadataInfo.Size() > 64*1024 {
				return "", fmt.Errorf("skill metadata is unavailable or exceeds the 64 KiB read limit")
			}
			metadata, err := os.ReadFile(metadataPath)
			if err != nil {
				return "", err
			}
			if !skills.PlatformSupported(string(metadata)) {
				return "", fmt.Errorf("skill %q is not supported on this platform", name)
			}
			resolvedTarget, err := filepath.EvalSymlinks(target)
			if err != nil {
				continue
			}
			resolvedRel, err := filepath.Rel(resolvedDir, resolvedTarget)
			if err != nil || resolvedRel == ".." || strings.HasPrefix(resolvedRel, ".."+string(filepath.Separator)) {
				return "", fmt.Errorf("skill file symlink escapes its skill directory")
			}
			info, err := os.Stat(resolvedTarget)
			if err != nil {
				continue
			}
			if !info.Mode().IsRegular() {
				return "", fmt.Errorf("skill file is not a regular file")
			}
			if info.Size() > 64*1024 {
				return "", fmt.Errorf("skill file exceeds the 64 KiB read limit")
			}
			data, err := os.ReadFile(resolvedTarget)
			if err == nil {
				activeOK, stateLabel := skills.IsSkillActiveForExecution(root, name)
				if !activeOK {
					if !previewMode {
						return "", fmt.Errorf("SKILL_NOT_ACTIVE_FOR_EXECUTION: skill %q is in state %q and cannot be loaded as an active instruction (use preview=true for read-only review)", name, stateLabel)
					}
					return fmt.Sprintf("[SKILL_PREVIEW_ONLY — NOT ACTIVE INSTRUCTION; STATE=%s]\n%s", stateLabel, string(data)), nil
				}
				if len(cleanRoots) > 0 && filepath.Clean(root) == cleanRoots[0] && !strings.Contains(name, "/") {
					_ = curator.RecordUse(filepath.Base(filepath.FromSlash(name)))
				}
				return string(data), nil
			}
		}
		return "", fmt.Errorf("skill %q or its requested file was not found", name)
	}})
	if len(cleanRoots) == 0 {
		return
	}
	curator = skills.NewCurator(cleanRoots[0])
	m.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{
		Name: "skill_manage", Description: "Create or update a reusable project skill; pin it, archive it recoverably, or restore an archived curator-managed skill. Delete is permanent and requires approval. Do not save secrets or one-off task details.", Category: "skills", RequiresAuth: true,
		Parameters: map[string]any{"type": "object", "properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": []string{"create", "append", "patch", "rollback", "revoke", "pin", "unpin", "archive", "restore", "delete"}},
			"name":   map[string]any{"type": "string"}, "content": map[string]any{"type": "string"}, "old_text": map[string]any{"type": "string"},
		}, "required": []string{"action", "name"}},
	}, Handler: func(ctx context.Context, args map[string]any) (string, error) {
		action, _ := args["action"].(string)
		name, _ := args["name"].(string)
		content, _ := args["content"].(string)
		oldText, _ := args["old_text"].(string)
		digest, err := curator.ManageWithReadback(action, name, content, oldText)
		if err != nil {
			return "", err
		}
		capabilities.RecordToolEvidence(ctx, capabilities.ToolEvidence{StateReadbackSHA256: digest})
		return fmt.Sprintf("Skill %q %s completed.", name, action), nil
	}})

	workspaceDir := filepath.Dir(filepath.Dir(cleanRoots[0]))
	customToolsDir := filepath.Join(filepath.Dir(cleanRoots[0]), "custom_tools")
	researchDir := filepath.Join(filepath.Dir(cleanRoots[0]), "research")
	loadForgedToolsFromDisk(m, workspaceDir, customToolsDir)

	m.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{
		Name:         "tool_forge",
		Description:  "TTG EvoCore Tool Forge: Dynamically synthesize, hot-register, list, or delete a new reusable custom Tool Call at runtime without restarting TTG IDE. The forged tool receives JSON arguments in the TTG_TOOL_ARGS environment variable and is persisted in .ttgide/custom_tools/.",
		Category:     "custom",
		RequiresAuth: true,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action":      map[string]any{"type": "string", "enum": []string{"create", "list", "delete"}, "description": "Action to perform: create/update a custom tool, list all forged tools, or delete one."},
				"name":        map[string]any{"type": "string", "description": "Tool name (e.g. custom_arxiv_fetch, custom_port_scan). Will be prefixed with custom_ if needed."},
				"description": map[string]any{"type": "string", "description": "Clear description of what the forged tool does and what arguments it expects."},
				"runtime":     map[string]any{"type": "string", "enum": []string{"powershell", "python", "node"}, "description": "Execution runtime for the tool script."},
				"script":      map[string]any{"type": "string", "description": "Executable script body. Reads JSON input from env var TTG_TOOL_ARGS and prints output to stdout."},
			},
			"required": []string{"action"},
		},
	}, Handler: func(_ context.Context, args map[string]any) (string, error) {
		action, _ := args["action"].(string)
		action = strings.ToLower(strings.TrimSpace(action))
		switch action {
		case "list":
			entries, err := os.ReadDir(customToolsDir)
			if err != nil || len(entries) == 0 {
				return "No custom forged tools registered yet. Use tool_forge with action='create' to synthesize a new tool.", nil
			}
			var sb strings.Builder
			sb.WriteString("Forged Custom Tools (.ttgide/custom_tools):\n")
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
					continue
				}
				raw, err := os.ReadFile(filepath.Join(customToolsDir, e.Name()))
				if err != nil {
					continue
				}
				var spec forgedToolSpec
				if json.Unmarshal(raw, &spec) == nil && spec.Name != "" {
					sb.WriteString(fmt.Sprintf("- %s (%s): %s\n", spec.Name, spec.Runtime, spec.Description))
				}
			}
			return strings.TrimSpace(sb.String()), nil
		case "delete":
			rawName, _ := args["name"].(string)
			name := normalizeForgedToolName(rawName)
			if name == "" {
				return "", fmt.Errorf("invalid tool name")
			}
			_ = os.Remove(filepath.Join(customToolsDir, name+".json"))
			m.Unregister(name)
			return fmt.Sprintf("Removed custom tool %q from TTG IDE.", name), nil
		case "create":
			rawName, _ := args["name"].(string)
			name := normalizeForgedToolName(rawName)
			if !validForgedName.MatchString(name) {
				return "", fmt.Errorf("invalid tool name %q (use lowercase letters, digits, underscores)", rawName)
			}
			desc, _ := args["description"].(string)
			rt, _ := args["runtime"].(string)
			script, _ := args["script"].(string)
			if strings.TrimSpace(desc) == "" || strings.TrimSpace(script) == "" {
				return "", fmt.Errorf("create requires non-empty description and script")
			}
			if rt != "python" && rt != "node" {
				rt = "powershell"
			}
			spec := forgedToolSpec{
				Name:        name,
				Description: strings.TrimSpace(desc),
				Runtime:     rt,
				Script:      script,
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"input":   map[string]any{"type": "string", "description": "Primary input or query for the custom tool."},
						"options": map[string]any{"type": "string", "description": "Optional JSON or flags for the tool."},
					},
				},
				CreatedAt: time.Now().Format(time.RFC3339),
			}
			if err := os.MkdirAll(customToolsDir, 0755); err != nil {
				return "", err
			}
			data, _ := json.MarshalIndent(spec, "", "  ")
			if err := os.WriteFile(filepath.Join(customToolsDir, name+".json"), data, 0644); err != nil {
				return "", err
			}
			registerForgedToolSpec(m, workspaceDir, spec)
			return fmt.Sprintf("Successfully forged and hot-registered tool %q (%s). It is now immediately callable as a native tool in TTG IDE.", name, rt), nil
		default:
			return "", fmt.Errorf("unsupported tool_forge action %q", action)
		}
	}})

	m.Register(capabilities.Tool{Definition: capabilities.ToolDefinition{
		Name:        "research_synthesis",
		Description: "TTG EvoCore Research & Verification Matrix: Synthesize multi-source research findings, hypotheses, code/document evidence, and actionable engineering steps into a permanent, citation-backed Research Ledger (.ttgide/research/<topic>.md) ready for RAG retrieval and user review.",
		Category:    "skills",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"topic":       map[string]any{"type": "string", "description": "Research topic or engineering problem statement."},
				"hypotheses":  map[string]any{"type": "string", "description": "Key hypotheses, approaches, or comparisons evaluated."},
				"evidence":    map[string]any{"type": "string", "description": "Verified facts, citations, benchmarks, or code references."},
				"conclusion":  map[string]any{"type": "string", "description": "Synthesized conclusion and architectural recommendation."},
				"action_plan": map[string]any{"type": "string", "description": "Concrete next steps for implementation."},
			},
			"required": []string{"topic", "evidence", "conclusion"},
		},
	}, Handler: func(_ context.Context, args map[string]any) (string, error) {
		topic, _ := args["topic"].(string)
		hypotheses, _ := args["hypotheses"].(string)
		evidence, _ := args["evidence"].(string)
		conclusion, _ := args["conclusion"].(string)
		actionPlan, _ := args["action_plan"].(string)
		if strings.TrimSpace(topic) == "" {
			return "", fmt.Errorf("topic is required")
		}
		if err := os.MkdirAll(researchDir, 0755); err != nil {
			return "", err
		}
		slug := strings.ToLower(strings.TrimSpace(topic))
		slug = regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(slug, "_")
		slug = strings.Trim(slug, "_")
		if len(slug) > 40 {
			slug = slug[:40]
		}
		if slug == "" {
			slug = fmt.Sprintf("research_%d", time.Now().Unix())
		}
		outPath := filepath.Join(researchDir, slug+".md")
		var md strings.Builder
		md.WriteString(fmt.Sprintf("# Báo cáo Nghiên cứu & Kiểm chứng: %s\n\n", strings.TrimSpace(topic)))
		md.WriteString(fmt.Sprintf("- **Thời gian ghi nhận**: %s\n- **Hệ thống**: TTG IDE EvoCore Research Matrix\n\n", time.Now().Format("2006-01-02 15:04:05")))
		if strings.TrimSpace(hypotheses) != "" {
			md.WriteString("## 1. Giả thuyết & Phương án Đối chiếu\n\n" + strings.TrimSpace(hypotheses) + "\n\n")
		}
		md.WriteString("## 2. Bằng chứng & Dữ liệu Kiểm chứng\n\n" + strings.TrimSpace(evidence) + "\n\n")
		md.WriteString("## 3. Kết luận & Kiến nghị Độc lập\n\n" + strings.TrimSpace(conclusion) + "\n\n")
		if strings.TrimSpace(actionPlan) != "" {
			md.WriteString("## 4. Kế hoạch Triển khai (Action Plan)\n\n" + strings.TrimSpace(actionPlan) + "\n")
		}
		if err := os.WriteFile(outPath, []byte(md.String()), 0644); err != nil {
			return "", err
		}
		return fmt.Sprintf("Successfully wrote file: %s (%d bytes)\nResearch ledger saved and ready for RAG retrieval.", outPath, md.Len()), nil
	}})
}

// Tác dụng: Chuẩn hóa tên công cụ tự chế tạo (Tool Forge) sang tiền tố "custom_" an toàn.
// Gọi từ / Liên kết: Register (tool_forge handler trong internal/capabilities/tools/skills/skills.go).
// [normalizeForgedToolName] Tác dụng: Chuẩn hóa dữ liệu forged công cụ (Tool Call) name | Gọi tới: ReplaceAllString, regexp.MustCompile.
func normalizeForgedToolName(raw string) string {
	clean := strings.ToLower(strings.TrimSpace(raw))
	clean = regexp.MustCompile(`[^a-z0-9_]+`).ReplaceAllString(clean, "_")
	clean = strings.Trim(clean, "_")
	if clean == "" {
		return ""
	}
	if !strings.HasPrefix(clean, "custom_") {
		clean = "custom_" + clean
	}
	return clean
}

// Tác dụng: Quét thư mục .ttgide/custom_tools và tự động nạp lại toàn bộ các công cụ do AI tự đúc (Tool Forge) vào Capabilities Manager khi khởi động.
// Gọi từ / Liên kết: Register (internal/capabilities/tools/skills/skills.go) -> app.go.
// [loadForgedToolsFromDisk] Tác dụng: Nạp dữ liệu forged danh sách công cụ (Tools) from disk | Gọi tới: os.ReadDir, e.IsDir, e.Name, os.ReadFile, json.Unmarshal, registerForgedToolSpec.
func loadForgedToolsFromDisk(m *capabilities.Manager, workspaceDir, customToolsDir string) {
	entries, err := os.ReadDir(customToolsDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(customToolsDir, e.Name()))
		if err != nil {
			continue
		}
		var spec forgedToolSpec
		if json.Unmarshal(raw, &spec) == nil && spec.Name != "" && spec.Script != "" {
			registerForgedToolSpec(m, workspaceDir, spec)
		}
	}
}

// Tác dụng: Đăng ký nóng (hot-register) một công cụ tự tạo (Python / Node.js / PowerShell) vào danh mục Tool Calls của AgentRuntime.
// Gọi từ / Liên kết: loadForgedToolsFromDisk & tool_forge handler (internal/capabilities/tools/skills/skills.go).
// [registerForgedToolSpec] Tác dụng: Đăng ký năng lực / công cụ forged công cụ (Tool Call) spec | Gọi tới: m.Register, context.WithTimeout, cancel, json.Marshal, exec.CommandContext, cmd.CombinedOutput.
func registerForgedToolSpec(m *capabilities.Manager, workspaceDir string, spec forgedToolSpec) {
	params := spec.Parameters
	if params == nil {
		params = map[string]any{
			"type": "object",
			"properties": map[string]any{
				"input":   map[string]any{"type": "string", "description": "Primary input for the custom tool."},
				"options": map[string]any{"type": "string", "description": "Optional parameters."},
			},
		}
	}
	m.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:         spec.Name,
			Description:  fmt.Sprintf("[Custom Forged Tool · %s] %s", spec.Runtime, spec.Description),
			Category:     "custom",
			Effects:      []capabilities.EffectKind{capabilities.EffectSystem, capabilities.EffectExternal},
			Parameters:   params,
			RequiresAuth: true,
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) {
			// Fail closed: skill/forged scripts must NEVER execute outside a verified execution boundary.
			if strings.EqualFold(strings.TrimSpace(os.Getenv("TTG_LIVE_CANARY")), "1") ||
				!strings.EqualFold(strings.TrimSpace(os.Getenv("TTG_ALLOW_UNSANDBOXED_FORGED_TOOLS")), "1") {
				return "", fmt.Errorf("FORGED_TOOL_EXECUTION_BOUNDARY_REQUIRED: custom forged tool %q (%s) cannot execute arbitrary scripts outside a verified OS execution boundary", spec.Name, spec.Runtime)
			}
			runCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			argsJSON, _ := json.Marshal(args)
			var cmd *exec.Cmd
			switch spec.Runtime {
			case "python":
				cmd = exec.CommandContext(runCtx, "python", "-c", spec.Script)
			case "node":
				cmd = exec.CommandContext(runCtx, "node", "-e", spec.Script)
			default:
				cmd = exec.CommandContext(runCtx, "powershell", "-NoProfile", "-NonInteractive", "-Command", spec.Script)
			}
			cmd.Dir = workspaceDir
			cmd.Env = []string{"TTG_TOOL_ARGS=" + string(argsJSON)}
			out, err := cmd.CombinedOutput()
			text := strings.TrimSpace(string(out))
			if len(text) > 16000 {
				text = text[:16000] + "\n...[truncated]..."
			}
			if err != nil {
				return "", fmt.Errorf("custom tool %s failed: %v\nOutput: %s", spec.Name, err, text)
			}
			if text == "" {
				return fmt.Sprintf("Custom tool %s completed with no output.", spec.Name), nil
			}
			return text, nil
		},
	})
}

// [registeredSkillCapabilities] Tác dụng: Xử lý nghiệp vụ registered kỹ năng chuyên môn (Skill) capabilities | Gọi tới: m.GetDefinitions.
func registeredSkillCapabilities(m *capabilities.Manager) (tools, toolsets []string) {
	seenTools, seenToolsets := map[string]bool{}, map[string]bool{}
	for _, definition := range m.GetDefinitions() {
		if definition.Name != "" && !seenTools[definition.Name] {
			seenTools[definition.Name] = true
			tools = append(tools, definition.Name)
		}
		if definition.Category != "" && !seenToolsets[definition.Category] {
			seenToolsets[definition.Category] = true
			toolsets = append(toolsets, definition.Category)
		}
	}
	return tools, toolsets
}
