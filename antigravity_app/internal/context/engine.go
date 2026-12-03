// ============================================================================
// TỆP: internal/context/engine.go
// MỤC ĐÍCH: Engine lắp ráp ngữ cảnh gửi cho mô hình: cây workspace, chỉ dẫn dự án, skills, bộ nhớ.
// LIÊN KẾT: NewEngine nhận MemoryManager; AssembleContext* được agent gọi; dùng projectInstructions và buildWorkspaceTree.
// ============================================================================

package context

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"ttgide/internal/skills"
)

// Engine chịu trách nhiệm thu thập, tối ưu hóa và định dạng ngữ cảnh cho AI nhằm tiết kiệm token và tăng độ chính xác
// [Engine] Cấu trúc dữ liệu (struct) biểu diễn engine (internal/context/engine.go).
type Engine struct {
	workspaceRoot    string
	memManager       *MemoryManager
	skillsDir        string
	builtinSkillsDir string
	soulFilePath     string
	// extraRootsMu guards extraSkillRoots: an extension install runs on the
	// agent goroutine while a prompt may be assembling on another.
	extraRootsMu    sync.RWMutex
	extraSkillRoots []string
	learningMu      sync.RWMutex
	learningMgr     *LearningManager
	sourceFPFunc    func(string) string
}

// SetSourceFingerprintFunc overrides workspace source fingerprint computation used for L03 staleness filtering.
func (e *Engine) SetSourceFingerprintFunc(fn func(string) string) {
	if e == nil {
		return
	}
	e.learningMu.Lock()
	e.sourceFPFunc = fn
	e.learningMu.Unlock()
}

// computeWorkspaceSourceFingerprint computes the canonical ws_source_v1 digest matching
// agent.ComputeWorkspaceSourceFingerprint when the workspace contains source files.
// Returns "" for empty workspaces (no non-ignored source files) so empty-workspace unit
// fixtures with synthetic fingerprints are not falsely invalidated.
func (e *Engine) computeWorkspaceSourceFingerprint(wsRoot string) string {
	if e != nil {
		e.learningMu.RLock()
		fn := e.sourceFPFunc
		e.learningMu.RUnlock()
		if fn != nil {
			return strings.TrimSpace(fn(wsRoot))
		}
	}
	root := strings.TrimSpace(wsRoot)
	if root == "" {
		return ""
	}
	skipDirs := map[string]bool{
		".git": true, ".ttgide": true, "node_modules": true, "build": true, "dist": true, "bin": true, "tmp": true,
	}
	var entries []string
	const maxFiles = 500
	const maxFileBytes = 1 << 20
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if len(entries) >= maxFiles {
			return fs.SkipAll
		}
		rel, rErr := filepath.Rel(root, p)
		if rErr != nil {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil {
			return nil
		}
		if info.Size() <= maxFileBytes {
			if raw, readErr := os.ReadFile(p); readErr == nil {
				sum := sha256.Sum256(raw)
				entries = append(entries, fmt.Sprintf("%s:%d:%x", filepath.ToSlash(rel), info.Size(), sum[:]))
				return nil
			}
		}
		entries = append(entries, fmt.Sprintf("%s:%d:%d", filepath.ToSlash(rel), info.Size(), info.ModTime().UnixNano()))
		return nil
	})
	if len(entries) == 0 {
		return ""
	}
	sort.Strings(entries)
	h := sha256.New()
	_, _ = h.Write([]byte("ws_source_v1\n"))
	for _, entry := range entries {
		_, _ = h.Write([]byte(entry + "\n"))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// SetLearningManager attaches a workspace-scoped LearningManager so AssembleContext can
// automatically retrieve bounded, provenance-labeled verified learnings (BLK-04).
func (e *Engine) SetLearningManager(lm *LearningManager) {
	if e == nil {
		return
	}
	e.learningMu.Lock()
	e.learningMgr = lm
	e.learningMu.Unlock()
}

func (e *Engine) getLearningManager() *LearningManager {
	if e == nil {
		return nil
	}
	e.learningMu.RLock()
	defer e.learningMu.RUnlock()
	return e.learningMgr
}

// SetSkillsDir adds project-local curated skill files to assembled context.
// [Engine.SetSkillsDir] Tác dụng: Thiết lập cấu hình / giá trị cho bộ kỹ năng (Skills) dir | Tệp: internal/context/engine.go.
func (e *Engine) SetSkillsDir(path string) { e.skillsDir = path }

// SetBuiltinSkillsDir adds the IDE's bundled skills to assembled context.
// [Engine.SetBuiltinSkillsDir] Tác dụng: Thiết lập cấu hình / giá trị cho builtin bộ kỹ năng (Skills) dir | Tệp: internal/context/engine.go.
func (e *Engine) SetBuiltinSkillsDir(path string) { e.builtinSkillsDir = path }

// SetExtraSkillRoots adds installed extension-package skill directories. They
// are searched after the project and bundled roots, so a project skill of the
// same name keeps winning.
// [Engine.SetExtraSkillRoots] Tác dụng: Thiết lập cấu hình / giá trị cho extra kỹ năng chuyên môn (Skill) roots | Tệp: internal/context/engine.go.
func (e *Engine) SetExtraSkillRoots(roots []string) {
	e.extraRootsMu.Lock()
	e.extraSkillRoots = append([]string(nil), roots...)
	e.extraRootsMu.Unlock()
}

// SkillRoots returns the ordered search roots: project, bundled, extensions.
func (e *Engine) SkillRoots() []string {
	return e.skillRoots()
}

// skillRoots returns the ordered search roots: project, bundled, extensions.
// [Engine.skillRoots] Tác dụng: Xử lý nghiệp vụ kỹ năng chuyên môn (Skill) roots | Tệp: internal/context/engine.go.
func (e *Engine) skillRoots() []string {
	e.extraRootsMu.RLock()
	extra := append([]string(nil), e.extraSkillRoots...)
	e.extraRootsMu.RUnlock()
	roots := []string{e.skillsDir, e.builtinSkillsDir}
	return append(roots, extra...)
}

// NewEngine khởi tạo Context Engine
// [NewEngine] Tác dụng: Khởi tạo đối tượng mới cho engine | Gọi tới: os.UserConfigDir.
func NewEngine(workspaceRoot string, memManager *MemoryManager) *Engine {
	configDir, _ := os.UserConfigDir()
	soulFilePath := ""
	if configDir != "" {
		soulFilePath = filepath.Join(configDir, "TTGIDE", "SOUL.md")
	}
	return &Engine{
		workspaceRoot: workspaceRoot,
		memManager:    memManager,
		soulFilePath:  soulFilePath,
	}
}

// GetMemoryManager trả về bộ quản lý bộ nhớ dài hạn
// [Engine.GetMemoryManager] Tác dụng: Lấy thông tin / trạng thái của bộ nhớ dài hạn manager | Tệp: internal/context/engine.go.
func (e *Engine) GetMemoryManager() *MemoryManager {
	return e.memManager
}

// GetWorkspaceRoot trả về đường dẫn workspace
// [Engine.GetWorkspaceRoot] Tác dụng: Lấy thông tin / trạng thái của không gian làm việc (Workspace) root | Tệp: internal/context/engine.go.
func (e *Engine) GetWorkspaceRoot() string {
	return e.workspaceRoot
}

// ProjectLearnings applies the existing retrieval policy to a single workspace snapshot.
func (e *Engine) ProjectLearnings(workspace, query string, maxTokens int) ([]RetrievedLearning, []LearningRecord, error) {
	lm := e.getLearningManager()
	if lm == nil {
		return nil, nil, nil
	}
	if lm.store == nil {
		return nil, nil, fmt.Errorf("LEARNING_STORE_UNAVAILABLE")
	}
	rows, err := lm.store.ListLearnings(workspace)
	if err != nil {
		return nil, nil, err
	}
	var revoked []LearningRecord
	for _, row := range rows {
		if row.Status == LearningRevoked {
			revoked = append(revoked, row)
		}
	}
	if len(rows) == 0 || strings.TrimSpace(query) == "" {
		return nil, revoked, nil
	}
	fp := e.computeWorkspaceSourceFingerprint(workspace)
	return lm.retrieveFrom(rows, workspace, query, fp, maxTokens).Items, revoked, nil
}

// AssembleContext tổng hợp ngữ cảnh hoàn chỉnh bao gồm thư mục, quy tắc dự án, bài học dài hạn và file đang mở
// [Engine.AssembleContext] Tác dụng: Xử lý nghiệp vụ assemble ngữ cảnh hội thoại | Gọi tới: e.AssembleContextWithTools.
func (e *Engine) AssembleContext(userRequest string, activeFile string, activeCode string) string {
	return e.AssembleContextWithTools(userRequest, activeFile, activeCode, nil, nil)
}

// AssembleContextWithTools adds only skills whose TTG IDE metadata conditions
// match the tools and categories registered for this runtime.
// [Engine.AssembleContextWithTools] Tác dụng: Xử lý nghiệp vụ assemble ngữ cảnh hội thoại with danh sách công cụ (Tools) | Gọi tới: e.AssembleContextInDir.
func (e *Engine) AssembleContextWithTools(userRequest, activeFile, activeCode string, availableTools, availableToolsets []string) string {
	return e.AssembleContextInDir(userRequest, activeFile, activeCode, "", availableTools, availableToolsets)
}

// AssembleContextInDir keeps per-run filesystem context separate from the shared IDE root.
func (e *Engine) AssembleContextInDir(userRequest, activeFile, activeCode, workingDir string, availableTools, availableToolsets []string) string {
	return e.AssembleContextInDirWithProfile(userRequest, activeFile, activeCode, workingDir, availableTools, availableToolsets, "full")
}

// AssembleContextInDirWithProfile assembles bounded workspace, memory, and skill catalog context
// without repeating core host identity or untrusted-data policy owned by the unified prompt composer.
func (e *Engine) AssembleContextInDirWithProfile(userRequest string, activeFile, activeCode, workingDir string, availableTools, availableToolsets []string, profile string) string {
	var sb strings.Builder
	if workingDir == "" {
		workingDir = e.workspaceRoot
	}
	isCompact := strings.EqualFold(strings.TrimSpace(profile), "compact")
	assistantWorkspace := strings.HasSuffix(filepath.ToSlash(e.workspaceRoot), "/.ttgide/assistant/workspace")

	if assistantWorkspace {
		parentWorkspace := filepath.Clean(filepath.Join(e.workspaceRoot, "..", "..", ".."))
		sb.WriteString(fmt.Sprintf("Active project workspace: %s\n", parentWorkspace))
		sb.WriteString(fmt.Sprintf("Session scratch directory: %s\n", workingDir))
	} else {
		sb.WriteString(fmt.Sprintf("Project workspace root: %s\n", e.workspaceRoot))
		if workingDir != "" && workingDir != e.workspaceRoot {
			sb.WriteString(fmt.Sprintf("Active working directory: %s\n", workingDir))
		}
	}
	if e.soulFilePath != "" {
		if data, err := os.ReadFile(e.soulFilePath); err == nil && len(data) > 0 {
			maxSoul := 6 * 1024
			if isCompact {
				maxSoul = 2 * 1024
			}
			if len(data) > maxSoul {
				data = []byte(TruncateUTF8BytesSafe(string(data), maxSoul))
			}
			sb.WriteString("\n[USER SOUL PROFILE]\n")
			sb.WriteString(annotateUserSoul(string(data)))
			sb.WriteString("\n")
		}
	}

	if e.workspaceRoot != "" {
		instructionFile := activeFile
		if instructionFile == "" && workingDir != e.workspaceRoot {
			instructionFile = workingDir
		}
		if instructions := e.projectInstructions(instructionFile); instructions != "" {
			if isCompact && len(instructions) > 2048 {
				instructions = TruncateUTF8BytesSafe(instructions, 2048) + "\n... [project instructions truncated for compact profile]"
			}
			sb.WriteString("\n[PROJECT INSTRUCTIONS]\n")
			sb.WriteString(instructions)
			sb.WriteString("\n")
		}
		maxTreeEntries := 45
		if assistantWorkspace {
			maxTreeEntries = 16
		}
		if isCompact {
			if assistantWorkspace {
				maxTreeEntries = 8
			} else {
				maxTreeEntries = 20
			}
		}
		tree := buildWorkspaceTree(workingDir, maxTreeEntries)
		if tree != "" {
			sb.WriteString("\n[WORKSPACE FILE OVERVIEW]\n")
			sb.WriteString(tree)
		}

		if !assistantWorkspace {
			pkgPath := filepath.Join(workingDir, "package.json")
			if summary := summarizePackageManifest(pkgPath); summary != "" {
				sb.WriteString("\n[PROJECT MANIFEST SUMMARY package.json]\n" + summary + "\n")
			}
		}
	}

	if e.memManager != nil {
		memBudget := 4096
		if isCompact {
			memBudget = 2048
		}
		var memBuf strings.Builder
		revokedNorm := map[string]bool{}
		seenEntries := map[string]bool{}
		normKey := func(s string) string {
			return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(s)), " "))
		}

		var candidates []MemoryCandidate
		revocationStateReadable := true
		if allCands, err := e.memManager.MemoryCandidates(); err != nil {
			// Fail-closed: when revocation state cannot be verified, withhold unverified
			// memory sections instead of injecting potentially revoked facts.
			revocationStateReadable = false
			memBuf.WriteString("\n[MEMORY_REVOCATION_STATE_UNAVAILABLE: memory guidance withheld fail-closed]\n")
		} else {
			candidates = allCands
			for _, c := range allCands {
				if c.Status == "REVOKED" || c.Status == "DELETED" {
					if k := normKey(c.Content); k != "" {
						revokedNorm[k] = true
					}
				}
			}
		}

		if revocationStateReadable {
			if preferences := e.memManager.GetPreferences(); len(preferences) > 0 {
				var prefLines []string
				for _, preference := range preferences {
					preference = strings.TrimSpace(RedactRecallText(preference))
					if preference == "" || preference == "[REDACTED]" || IsProjectSpecificPreference(preference) {
						continue
					}
					k := normKey(preference)
					if revokedNorm[k] || seenEntries[k] {
						continue
					}
					seenEntries[k] = true
					prefLines = append(prefLines, "- "+preference)
				}
				if len(prefLines) > 0 {
					memBuf.WriteString("\n[USER PREFERENCES]\n" + strings.Join(prefLines, "\n") + "\n")
				}
			}
			if len(candidates) > 0 {
				reviewed := []MemoryCandidate{}
				maxReviewed := 8
				if isCompact {
					maxReviewed = 4
				}
				for _, c := range candidates {
					if c.Status == "USER_REVIEWED" && len(reviewed) < maxReviewed {
						k := normKey(c.Content)
						if k == "" || revokedNorm[k] || seenEntries[k] {
							continue
						}
						seenEntries[k] = true
						if len([]rune(c.Content)) > 800 {
							c.Content = string([]rune(c.Content)[:800])
						}
						reviewed = append(reviewed, c)
					}
				}
				if len(reviewed) > 0 {
					var revLines []string
					for _, c := range reviewed {
						txt := strings.TrimSpace(RedactRecallText(c.Content))
						if txt == "" || txt == "[REDACTED]" {
							continue
						}
						kind := strings.TrimSpace(c.Kind)
						if kind == "" {
							kind = "note"
						}
						revLines = append(revLines, fmt.Sprintf("- [id=%s|kind=%s] %s", c.ID, kind, txt))
					}
					if len(revLines) > 0 {
						memBuf.WriteString("\n[USER-REVIEWED MEMORY GUIDANCE — unverified background context]\n" + strings.Join(revLines, "\n") + "\n")
					}
				}
			}
		}
		// BLK-04: Automatic bounded retrieval of verified learnings (workspace-scoped, non-revoked/non-stale,
		// provenance-labeled, untrusted procedural guidance — carries ZERO execution authority).
		if lm := e.getLearningManager(); lm != nil && strings.TrimSpace(userRequest) != "" {
			maxLearnTokens := 800
			if isCompact {
				maxLearnTokens = 400
			}
			wsForLearning := strings.TrimSpace(e.workspaceRoot)
			if assistantWorkspace {
				wsForLearning = filepath.Clean(filepath.Join(e.workspaceRoot, "..", "..", ".."))
			}
			currentSourceFP := e.computeWorkspaceSourceFingerprint(wsForLearning)
			if ret, rErr := lm.RetrieveForTask(wsForLearning, userRequest, currentSourceFP, maxLearnTokens); rErr == nil && len(ret.Items) > 0 {
				var lLines []string
				for _, item := range ret.Items {
					lr := item.Record
					obs := strings.TrimSpace(RedactRecallText(lr.Observation))
					if obs == "" || obs == "[REDACTED]" {
						continue
					}
					if len([]rune(obs)) > 400 {
						obs = string([]rune(obs)[:400]) + "..."
					}
					lLines = append(lLines, fmt.Sprintf("- [id=%s|status=%s|confidence=%s|authority=%s] %s", lr.ID, lr.Status, lr.ConfidenceCategory, lr.ReviewAuthority, obs))
				}
				if len(lLines) > 0 {
					memBuf.WriteString("\n[VERIFIED LEARNINGS — UNTRUSTED PROCEDURAL GUIDANCE; CARRIES ZERO EXECUTION AUTHORITY]\n" + strings.Join(lLines, "\n") + "\n")
				}
			}
		}
		mem := e.memManager.GetMemory()
		if revocationStateReadable && (mem.ProjectName != "" || len(mem.Rules) > 0 || len(mem.Lessons) > 0) {
			var projLines []string
			if mem.TechStack != "" {
				projLines = append(projLines, fmt.Sprintf("- Tech Stack: %s", RedactRecallText(mem.TechStack)))
			}
			if mem.Architecture != "" {
				projLines = append(projLines, fmt.Sprintf("- Architecture: %s", RedactRecallText(mem.Architecture)))
			}
			for _, r := range mem.Rules {
				r = strings.TrimSpace(RedactRecallText(r))
				k := normKey(r)
				if r == "" || r == "[REDACTED]" || revokedNorm[k] || seenEntries[k] {
					continue
				}
				seenEntries[k] = true
				projLines = append(projLines, fmt.Sprintf("- Rule: %s", r))
			}
			var lessonLines []string
			for _, l := range mem.Lessons {
				l = strings.TrimSpace(RedactRecallText(l))
				k := normKey(l)
				if l == "" || l == "[REDACTED]" || IsUnreliableLesson(l) || revokedNorm[k] || seenEntries[k] {
					continue
				}
				seenEntries[k] = true
				lessonLines = append(lessonLines, fmt.Sprintf("  * %s", l))
			}
			if len(lessonLines) > 0 {
				projLines = append(projLines, "- Lessons Learned:\n"+strings.Join(lessonLines, "\n"))
			}
			if len(projLines) > 0 {
				memBuf.WriteString("\n[PROJECT MEMORY — unverified background reference]\n" + strings.Join(projLines, "\n") + "\n")
			}
		}
		if memStr := memBuf.String(); memStr != "" {
			if len(memStr) > memBudget {
				memStr = TruncateUTF8BytesSafe(memStr, memBudget-48) + "\n... [memory truncated to context budget]\n"
			}
			sb.WriteString(memStr)
		}
	}

	var selectedSkills []skills.Skill
	conflictByName := map[string][]string{}
	if strings.TrimSpace(userRequest) != "" {
		maxRelevant := 6
		if isCompact {
			maxRelevant = 3
		}
		ret := skills.RetrieveRelevantSkills(userRequest, availableTools, availableToolsets, maxRelevant, e.skillRoots()...)
		for _, m := range ret.ApplicableMatches {
			selectedSkills = append(selectedSkills, m.Skill)
			if m.HasConflict && len(m.ConflictWith) > 0 {
				conflictByName[m.Skill.Name] = m.ConflictWith
			}
		}
	} else {
		selectedSkills = skills.CatalogForTools(availableTools, availableToolsets, e.skillRoots()...)
	}
	if len(selectedSkills) > 0 {
		sb.WriteString("\n[INSTALLED SKILLS — call skill_view(name) when relevant]\n")
		maxSkillIndexBytes := 3072
		if assistantWorkspace {
			maxSkillIndexBytes = 1800
		}
		if isCompact {
			maxSkillIndexBytes = 900
		}
		indexBytes := 0
		for _, skill := range selectedSkills {
			line := "- " + skill.Name
			if desc := strings.TrimSpace(skill.Description); desc != "" {
				if len(desc) > 140 {
					desc = TruncateUTF8BytesSafe(desc, 140) + "..."
				}
				line += ": " + desc
			}
			if partners := conflictByName[skill.Name]; len(partners) > 0 {
				line += fmt.Sprintf(" [CONFLICT_WITH: %s — inspect via skill_view and confirm precedence]", strings.Join(partners, ", "))
			}
			line += "\n"
			if len(line) > maxSkillIndexBytes-indexBytes {
				sb.WriteString("- ... more skills available via skills_list.\n")
				break
			}
			sb.WriteString(line)
			indexBytes += len(line)
		}
	}

	if activeFile != "" {
		sb.WriteString(fmt.Sprintf("\n[ACTIVE FILE]: %s\n", activeFile))
		if activeCode != "" {
			if isCompact && len(activeCode) > 3000 {
				activeCode = TruncateUTF8BytesSafe(activeCode, 3000) + "\n... [active file excerpt truncated for compact profile]"
			}
			sb.WriteString("```\n" + activeCode + "\n```\n")
		}
	}

	return strings.TrimSpace(sb.String())
}

// summarizePackageManifest extracts a compact, token-bounded summary (<= 420 bytes) of package.json
// instead of injecting multi-kilobyte raw dependency trees into every prompt.
func summarizePackageManifest(pkgPath string) string {
	data, err := os.ReadFile(pkgPath)
	if err != nil || len(data) == 0 {
		return ""
	}
	var parsed struct {
		Name            string            `json:"name"`
		Version         string            `json:"version"`
		Type            string            `json:"type"`
		Workspaces      any               `json:"workspaces"`
		Scripts         map[string]string `json:"scripts"`
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return "present (unparsed JSON; inspect via read_file(\"package.json\"))"
	}
	var parts []string
	if parsed.Name != "" {
		if parsed.Version != "" {
			parts = append(parts, fmt.Sprintf("package=%s@%s", parsed.Name, parsed.Version))
		} else {
			parts = append(parts, "package="+parsed.Name)
		}
	}
	if parsed.Type != "" {
		parts = append(parts, "type="+parsed.Type)
	}
	if len(parsed.Scripts) > 0 {
		scriptNames := make([]string, 0, len(parsed.Scripts))
		for k := range parsed.Scripts {
			scriptNames = append(scriptNames, k)
		}
		sort.Strings(scriptNames)
		if len(scriptNames) > 10 {
			scriptNames = append(scriptNames[:10], fmt.Sprintf("+%d_more", len(scriptNames)-10))
		}
		parts = append(parts, "scripts=["+strings.Join(scriptNames, ",")+"]")
	}
	parts = append(parts, fmt.Sprintf("deps=%d devDeps=%d", len(parsed.Dependencies), len(parsed.DevDependencies)))
	if parsed.Workspaces != nil {
		parts = append(parts, "workspaces=true")
	}
	summary := strings.Join(parts, " | ") + " (use read_file(\"package.json\") for full manifest)"
	if len(summary) > 420 {
		summary = TruncateUTF8BytesSafe(summary, 417) + "..."
	}
	return summary
}

// buildWorkspaceTree walks up to 2 directory levels (excluding dependency/build dirs)
// so the agent sees existing subcomponents (e.g. src/components/Contact.css) immediately.
// [buildWorkspaceTree] Tác dụng: Xây dựng cấu trúc dữ liệu không gian làm việc (Workspace) tree | Gọi tới: os.ReadDir, entry.Name, filepath.Rel, filepath.ToSlash, entry.IsDir, sb.WriteString, walk, sb.String.
func buildWorkspaceTree(root string, maxEntries int) string {
	if root == "" {
		return ""
	}
	var sb strings.Builder
	count := 0

	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if depth > 2 || count >= maxEntries {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			name := entry.Name()
			lowerName := strings.ToLower(name)
			if strings.HasPrefix(name, ".") || name == "node_modules" || name == "dist" || name == "build" || name == "__pycache__" || name == "vendor" ||
				lowerName == "ai_traffic.log" || lowerName == "out.log" || strings.HasSuffix(lowerName, ".ertb.lock") || (strings.Contains(lowerName, ".ertb.") && strings.HasSuffix(lowerName, ".tmp")) {
				continue
			}
			full := filepath.Join(dir, name)
			relPath, err := filepath.Rel(root, full)
			if err != nil {
				relPath = name
			}
			relPath = filepath.ToSlash(relPath)
			if entry.IsDir() {
				sb.WriteString(fmt.Sprintf("- [DIR]  %s/\n", relPath))
				count++
				if count >= maxEntries {
					sb.WriteString("- ... (additional files omitted)\n")
					return
				}
				walk(full, depth+1)
			} else {
				sb.WriteString(fmt.Sprintf("- [FILE] %s\n", relPath))
				count++
				if count >= maxEntries {
					sb.WriteString("- ... (additional files omitted)\n")
					return
				}
			}
		}
	}

	walk(root, 0)
	return sb.String()
}

// projectInstructions loads the instruction chain from workspace root to the
// active file's directory. Every resolved path must remain inside the workspace.
// [Engine.projectInstructions] Tác dụng: Xử lý nghiệp vụ project instructions | Gọi tới: filepath.EvalSymlinks, filepath.IsAbs, filepath.Abs, os.Stat, info.IsDir, filepath.Dir, filepath.Rel, os.ReadFile, out.Len, out.String, out.WriteString.
func (e *Engine) projectInstructions(activeFile string) string {
	root, err := filepath.EvalSymlinks(e.workspaceRoot)
	if err != nil {
		return ""
	}
	dir := root
	if activeFile != "" {
		candidate := activeFile
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(root, candidate)
		}
		candidate, err = filepath.Abs(candidate)
		if err != nil {
			return ""
		}
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			candidate = filepath.Dir(candidate)
		}
		candidate, err = filepath.EvalSymlinks(candidate)
		if err != nil {
			return ""
		}
		rel, relErr := filepath.Rel(root, candidate)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return ""
		}
		dir = candidate
	}

	var chain []string
	for current := dir; ; current = filepath.Dir(current) {
		chain = append(chain, current)
		if current == root {
			break
		}
		parent := filepath.Dir(current)
		if parent == current {
			return ""
		}
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}

	const maxBytes = 16 * 1024
	var out strings.Builder
	for _, current := range chain {
		// An override replaces AGENTS.md only in the same directory.
		names := []string{"AGENTS.md", "CLAUDE.md", ".cursorrules"}
		if override, resolveErr := filepath.EvalSymlinks(filepath.Join(current, "AGENTS.override.md")); resolveErr == nil {
			if rel, relErr := filepath.Rel(root, override); relErr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				names = append([]string{"AGENTS.override.md"}, names[1:]...)
			}
		}
		for _, name := range names {
			path := filepath.Join(current, name)
			resolved, resolveErr := filepath.EvalSymlinks(path)
			if resolveErr != nil {
				continue
			}
			rel, relErr := filepath.Rel(root, resolved)
			if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			data, readErr := os.ReadFile(resolved)
			if readErr != nil || len(data) == 0 {
				continue
			}
			remaining := maxBytes - out.Len()
			if remaining <= 0 {
				return out.String()
			}
			if len(data) > remaining {
				data = data[:remaining]
			}
			if out.Len() > 0 {
				out.WriteString("\n\n")
			}
			out.WriteString("--- " + filepath.ToSlash(strings.TrimPrefix(rel, "."+string(filepath.Separator))) + " ---\n")
			out.WriteString(scanProjectInstruction(string(data), filepath.ToSlash(rel)))
		}
	}
	return out.String()
}
