// =============================================================================
// TỆP: internal/assistant/artifacts/delivery.go
// MỤC ĐÍCH: Quản lý tệp đính kèm đầu vào và thu thập tệp kết quả có kiểm chứng
//           (Word, Excel, PowerPoint, PDF, ảnh, CSV/JSON/Text, zip...) theo đúng
//           session/task, quyền hạn đường dẫn và định dạng tệp thật.
// =============================================================================

package artifacts

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"ttgide/internal/capabilities"
	fsTools "ttgide/internal/capabilities/tools/fs"
)

// deliverableExtensions là danh sách các định dạng tệp thành phẩm được phép chuyển giao.
var deliverableExtensions = map[string]bool{
	".docx": true, ".pdf": true, ".xlsx": true, ".pptx": true, ".csv": true,
	".md": true, ".txt": true, ".html": true, ".json": true,
	".png": true, ".jpg": true, ".jpeg": true, ".webp": true, ".gif": true,
	".mp3": true, ".wav": true, ".mp4": true, ".zip": true,
}

// intermediateOrInternalExtensions loại trừ các tệp mã nguồn trung gian/tạm khỏi deliverable tự động.
var intermediateOrInternalExtensions = map[string]bool{
	".py": true, ".js": true, ".mjs": true, ".cjs": true, ".ts": true,
	".ps1": true, ".sh": true, ".bat": true, ".cmd": true,
	".tmp": true, ".bak": true, ".log": true, ".lock": true,
}

// StagedAttachment lưu metadata định danh duy nhất cho mỗi attachment đầu vào đã được stage.
type StagedAttachment struct {
	SessionID    string `json:"sessionId,omitempty"`
	OriginalPath string `json:"originalPath"`
	StagedPath   string `json:"stagedPath"`
	DisplayName  string `json:"displayName"`
	SHA256       string `json:"sha256"`
}

// ArtifactRole phân loại vai trò tệp trong một lượt thực thi để tránh tự động gửi nhầm tệp đọc/trung gian.
type ArtifactRole string

const (
	RoleInputAttachment      ArtifactRole = "input_attachment"
	RoleReadOnlyInspection   ArtifactRole = "readonly_inspection"
	RoleIntermediateArtifact ArtifactRole = "intermediate_artifact"
	RoleFinalDeliverable     ArtifactRole = "final_deliverable"
)

// VerifiedArtifactClaim mang đầy đủ định danh, quyền sở hữu session/task và SHA-256 postimage từ ExecutionReceipt/ToolEvidence.
type VerifiedArtifactClaim struct {
	SessionID       string
	RootTaskID      string
	OperationID     string
	ToolID          string
	CanonicalTarget string
	ExpectedSHA256  string
	ExplicitSend    bool
	IsReadOnly      bool
}

type sealedDeliverableRecord struct {
	SessionID      string
	ExpectedSHA256 string
}

var (
	verifiedDeliveriesMu sync.RWMutex
	verifiedDeliveries   = map[string]sealedDeliverableRecord{}
)

// SessionWorkspaceBucket trả về tên thư mục cô lập định danh cho một session.
func SessionWorkspaceBucket(sessionID string) string {
	return sanitizeSessionBucket(sessionID)
}

// RegisterVerifiedDeliverable ghi nhận mã băm SHA-256 kỳ vọng cho một đường dẫn deliverable đã được niêm phong.
func RegisterVerifiedDeliverable(path, sessionID, expectedSHA256 string) {
	if strings.TrimSpace(path) == "" || strings.TrimSpace(expectedSHA256) == "" {
		return
	}
	canon := capabilities.CanonicalFileTarget(path)
	verifiedDeliveriesMu.Lock()
	verifiedDeliveries[canon] = sealedDeliverableRecord{
		SessionID:      strings.TrimSpace(sessionID),
		ExpectedSHA256: strings.TrimSpace(expectedSHA256),
	}
	verifiedDeliveriesMu.Unlock()
}

// VerifyDeliverableIntegrity kiểm tra tại thời điểm mở/xem trước/gửi rằng tệp đúng định dạng thật
// và chưa bị sửa đổi trên đĩa so với postimage SHA-256 đã xác minh (nếu đã đăng ký).
func VerifyDeliverableIntegrity(path string) error {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return fmt.Errorf("FILE_NOT_FOUND: empty deliverable path")
	}
	ext := strings.ToLower(filepath.Ext(trimmed))
	if deliverableExtensions[ext] {
		if err := ValidateArtifactFormat(trimmed); err != nil {
			return err
		}
	}
	canon := capabilities.CanonicalFileTarget(trimmed)
	verifiedDeliveriesMu.RLock()
	rec, tracked := verifiedDeliveries[canon]
	verifiedDeliveriesMu.RUnlock()
	if tracked && rec.ExpectedSHA256 != "" {
		liveVer, err := capabilities.FileVersion(trimmed)
		if err != nil || !strings.EqualFold(liveVer, rec.ExpectedSHA256) {
			return fmt.Errorf("STALE_ARTIFACT_POSTIMAGE: deliverable %q changed before handoff (expected %s, got %s)", filepath.Base(trimmed), rec.ExpectedSHA256, liveVer)
		}
	}
	return nil
}

// ValidateArtifactFormat xác thực định dạng nội dung thật của tệp thành phẩm (magic bytes, ZIP/OOXML, PDF, JSON/CSV/Text).
func ValidateArtifactFormat(path string) error {
	return fsTools.ValidateDeliverableFile(path)
}

// AttachmentDisplayName trả về tên tệp hiển thị gốc cho người dùng từ đường dẫn đã stage.
func AttachmentDisplayName(path string) string {
	return filepath.Base(strings.TrimSpace(path))
}

func sanitizeSessionBucket(sessionID string) string {
	trimmed := strings.TrimSpace(sessionID)
	if trimmed == "" {
		return "shared"
	}
	sum := sha256.Sum256([]byte(trimmed))
	var safe strings.Builder
	for _, r := range trimmed {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			safe.WriteRune(r)
			if safe.Len() >= 24 {
				break
			}
		}
	}
	prefix := safe.String()
	if prefix == "" {
		prefix = "sess"
	}
	return prefix + "_" + hex.EncodeToString(sum[:6])
}

func isPathStrictlyInside(root, target string) bool {
	if strings.TrimSpace(root) == "" || strings.TrimSpace(target) == "" {
		return false
	}
	resolved, err := fsTools.ResolvePath(root, target)
	if err != nil || resolved == "" {
		return false
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	if evalRoot, e := filepath.EvalSymlinks(absRoot); e == nil {
		absRoot = evalRoot
	}
	rel, err := filepath.Rel(absRoot, resolved)
	if err != nil {
		return false
	}
	relSlash := filepath.ToSlash(rel)
	return relSlash != ".." && !strings.HasPrefix(relSlash, "../") && !filepath.IsAbs(rel)
}

func isInsideAttachmentsDir(assistantRoot, path string) bool {
	if strings.TrimSpace(assistantRoot) == "" || strings.TrimSpace(path) == "" {
		return false
	}
	attachRoot := filepath.Join(assistantRoot, "attachments")
	if isPathStrictlyInside(attachRoot, path) {
		return true
	}
	slash := strings.ToLower(filepath.ToSlash(filepath.Clean(path)))
	return strings.Contains(slash, "/.ttgide/assistant/workspace/attachments/")
}

// StageExternalAttachments giữ tương thích hàm cũ bằng cách ủy quyền cho StageSessionExternalAttachments.
// [StageExternalAttachments] Tác dụng: Sao chép không xung đột các tệp người dùng chọn ngoài workspace vào thư mục staging cô lập.
func StageExternalAttachments(workspaceRoot, assistantRoot string, files []string) []string {
	staged, _ := StageSessionExternalAttachments(workspaceRoot, assistantRoot, "", files)
	return staged
}

// StageSessionExternalAttachments sao chép các tệp người dùng chủ động chọn bên ngoài workspace vào
// <assistantRoot>/attachments/<sessionBucket>/<uniqueDigest>/<originalBasename>, bảo đảm:
//  1. Hai tệp cùng tên từ hai thư mục khác nhau (a/same.txt, b/same.txt) không bao giờ ghi đè nhau.
//  2. Stage lại tệp đã chỉnh sửa không bao giờ ghi đè bản snapshot cũ đã lưu trước đó.
//  3. Tên hiển thị gốc (filepath.Base) được giữ nguyên cho người dùng.
//  4. Attachment của session A tách biệt hoàn toàn với session B.
func StageSessionExternalAttachments(workspaceRoot, assistantRoot, sessionID string, files []string) ([]string, []StagedAttachment) {
	if len(files) == 0 || strings.TrimSpace(assistantRoot) == "" {
		return files, nil
	}
	bucket := sanitizeSessionBucket(sessionID)
	attachBase := filepath.Join(assistantRoot, "attachments", bucket)
	outPaths := make([]string, 0, len(files))
	var meta []StagedAttachment

	for idx, raw := range files {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, `\\.\`) || strings.HasPrefix(trimmed, `\\?\`) {
			continue
		}
		abs, err := filepath.Abs(trimmed)
		if err != nil {
			continue
		}
		// Keep in-workspace project files in place (unless they live in another session's attachment staging dir).
		if workspaceRoot != "" && isPathStrictlyInside(workspaceRoot, abs) && !isInsideAttachmentsDir(assistantRoot, abs) {
			if info, sErr := os.Stat(abs); sErr == nil && info.Mode().IsRegular() {
				ver, _ := capabilities.FileVersion(abs)
				outPaths = append(outPaths, abs)
				meta = append(meta, StagedAttachment{
					SessionID:    sessionID,
					OriginalPath: abs,
					StagedPath:   abs,
					DisplayName:  filepath.Base(abs),
					SHA256:       ver,
				})
			}
			continue
		}

		// User-selected external file: verify target exists, is a regular file, and fits size limit.
		evalSrc := abs
		if resolved, eErr := filepath.EvalSymlinks(abs); eErr == nil && resolved != "" {
			evalSrc = resolved
		}
		info, sErr := os.Stat(evalSrc)
		if sErr != nil || !info.Mode().IsRegular() || info.Size() > 50<<20 {
			continue
		}
		srcBytes, rErr := os.ReadFile(evalSrc)
		if rErr != nil {
			continue
		}
		contentSum := sha256.Sum256(srcBytes)
		contentHex := hex.EncodeToString(contentSum[:])

		baseName := filepath.Base(abs)
		if baseName == "" || baseName == "." || baseName == ".." {
			baseName = fmt.Sprintf("attachment_%d", idx)
		}

		idSeed := fmt.Sprintf("%s|%s|%s", capabilities.CanonicalFileTarget(abs), contentHex, sessionID)
		slotSum := sha256.Sum256([]byte(idSeed))
		slotHex := hex.EncodeToString(slotSum[:6])

		var finalDst string
		for attempt := 0; attempt < 64; attempt++ {
			subDir := slotHex
			if attempt > 0 {
				subDir = fmt.Sprintf("%s_%d", slotHex, attempt)
			}
			candDir := filepath.Join(attachBase, subDir)
			candDst := filepath.Join(candDir, baseName)
			if existingBytes, eErr := os.ReadFile(candDst); eErr == nil {
				exSum := sha256.Sum256(existingBytes)
				// Never overwrite existing staged data; only reuse if identical source+content slot already matches byte-for-byte.
				if attempt == 0 && exSum == contentSum {
					finalDst = candDst
					break
				}
				continue
			}
			if mkErr := os.MkdirAll(candDir, 0700); mkErr != nil {
				break
			}
			if wErr := writeFileExclusive(candDst, srcBytes, 0600); wErr == nil {
				finalDst = candDst
				break
			}
		}
		if finalDst != "" {
			outPaths = append(outPaths, finalDst)
			meta = append(meta, StagedAttachment{
				SessionID:    sessionID,
				OriginalPath: abs,
				StagedPath:   finalDst,
				DisplayName:  baseName,
				SHA256:       contentHex,
			})
		}
	}
	return outPaths, meta
}

func writeFileExclusive(dst string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	_, wErr := f.Write(data)
	sErr := f.Sync()
	cErr := f.Close()
	if wErr != nil {
		_ = os.Remove(dst)
		return wErr
	}
	if sErr != nil {
		_ = os.Remove(dst)
		return sErr
	}
	return cErr
}

// CleanupSessionAttachments giải phóng thư mục attachment staging, session scratch và delivery snapshot riêng của một session khi kết thúc vòng đời phiên.
func CleanupSessionAttachments(assistantRoot, sessionID string) error {
	if strings.TrimSpace(assistantRoot) == "" || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	bucket := sanitizeSessionBucket(sessionID)
	verifiedDeliveriesMu.Lock()
	for k, v := range verifiedDeliveries {
		if v.SessionID == strings.TrimSpace(sessionID) {
			delete(verifiedDeliveries, k)
		}
	}
	verifiedDeliveriesMu.Unlock()
	var firstErr error
	for _, sub := range []string{"attachments", "sessions", ".deliveries"} {
		parent := filepath.Join(assistantRoot, sub)
		target := filepath.Join(parent, bucket)
		if isPathStrictlyInside(parent, target) {
			if err := os.RemoveAll(target); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func cleanRawArtifactInput(raw string) string {
	cleaned := strings.TrimSpace(raw)
	cleaned = strings.Trim(cleaned, "`\"'")
	if strings.HasPrefix(strings.ToLower(cleaned), "file:///") {
		cleaned = cleaned[len("file:///"):]
		if runtime.GOOS != "windows" && !strings.HasPrefix(cleaned, "/") {
			cleaned = "/" + cleaned
		}
	} else if strings.HasPrefix(strings.ToLower(cleaned), "file://") {
		cleaned = cleaned[len("file://"):]
	}
	cleaned = strings.TrimPrefix(cleaned, "@")
	if idx := strings.Index(cleaned, "#"); idx >= 0 {
		cleaned = cleaned[:idx]
	}
	return filepath.FromSlash(strings.TrimSpace(cleaned))
}

func isUserAuthorizedExternalFile(candidate string, userAuthorizedExternal []string) (string, bool) {
	if len(userAuthorizedExternal) == 0 || !filepath.IsAbs(candidate) {
		return "", false
	}
	absCand, err := filepath.Abs(candidate)
	if err != nil {
		return "", false
	}
	evalCand := absCand
	if r, e := filepath.EvalSymlinks(absCand); e == nil && r != "" {
		evalCand = r
	}
	info, err := os.Stat(evalCand)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	wantCanon := capabilities.CanonicalFileTarget(evalCand)
	for _, auth := range userAuthorizedExternal {
		if strings.TrimSpace(auth) == "" {
			continue
		}
		if capabilities.CanonicalFileTarget(auth) == wantCanon {
			return evalCand, true
		}
	}
	return "", false
}

// ResolveArtifactPath phân giải chính xác đường dẫn artifact trong phạm vi workspaceRoot / assistantRoot.
// Tuyệt đối không đoán file mới nhất cùng extension, không fuzzy match tên tệp và chặn mọi path traversal / symlink escape.
func ResolveArtifactPath(workspaceRoot, raw string) (string, error) {
	return ResolveAuthorizedArtifactPath(workspaceRoot, raw, nil)
}

// ResolveAuthorizedArtifactPath phân giải đường dẫn artifact với danh sách tệp ngoài workspace đã được người dùng cấp quyền tường minh.
func ResolveAuthorizedArtifactPath(workspaceRoot, raw string, userAuthorizedExternal []string) (string, error) {
	return ResolveSessionAuthorizedArtifactPath(workspaceRoot, "", raw, userAuthorizedExternal)
}

// ResolveSessionAuthorizedArtifactPath phân giải đường dẫn artifact theo đúng biên giới cô lập session.
// Khi sessionID khác rỗng, chỉ cho phép truy cập artifact của đúng session đó (sessions/<bucket>, .deliveries/<bucket>, attachments/<bucket>),
// thư mục chia sẻ tường minh shared/, hoặc tệp thuộc dự án mở / tệp ngoài được người dùng cấp quyền cho đúng session.
func ResolveSessionAuthorizedArtifactPath(workspaceRoot, sessionID, raw string, userAuthorizedExternal []string) (string, error) {
	cleaned := cleanRawArtifactInput(raw)
	if cleaned == "" {
		return "", fmt.Errorf("FILE_NOT_FOUND: empty artifact path")
	}
	if strings.HasPrefix(cleaned, `\\.\`) || strings.HasPrefix(cleaned, `\\?\`) {
		return "", fmt.Errorf("UNAUTHORIZED_ARTIFACT_PATH: device or NT namespace paths are prohibited")
	}

	sessionID = strings.TrimSpace(sessionID)
	asstWs := ""
	sessionScratchDir := ""
	sessionDeliveriesDir := ""
	if strings.TrimSpace(workspaceRoot) != "" {
		asstWs = filepath.Join(workspaceRoot, ".ttgide", "assistant", "workspace")
		if sessionID != "" {
			bucket := SessionWorkspaceBucket(sessionID)
			sessionScratchDir = filepath.Join(asstWs, "sessions", bucket)
			sessionDeliveriesDir = filepath.Join(asstWs, ".deliveries", bucket)
		}
	}

	if filepath.IsAbs(cleaned) {
		if authPath, ok := isUserAuthorizedExternalFile(cleaned, userAuthorizedExternal); ok {
			return authPath, nil
		}
		if strings.TrimSpace(workspaceRoot) == "" {
			return "", fmt.Errorf("UNAUTHORIZED_ARTIFACT_PATH: workspace root is required for artifact resolution")
		}
		resolved, err := fsTools.ResolvePath(workspaceRoot, cleaned)
		if err != nil {
			return "", fmt.Errorf("UNAUTHORIZED_ARTIFACT_PATH: %w", err)
		}
		if sessionID != "" {
			if isoErr := capabilities.CheckSessionWorkspaceIsolation(resolved, sessionID, sessionScratchDir); isoErr != nil {
				return "", isoErr
			}
		}
		info, statErr := os.Stat(resolved)
		if statErr != nil || !info.Mode().IsRegular() {
			return "", fmt.Errorf("FILE_NOT_FOUND: %s", raw)
		}
		return resolved, nil
	}

	if strings.TrimSpace(workspaceRoot) == "" {
		return "", fmt.Errorf("UNAUTHORIZED_ARTIFACT_PATH: workspace root is required")
	}

	// Reject any '../' traversal escaping workspaceRoot upfront.
	if _, err := fsTools.ResolvePath(workspaceRoot, cleaned); err != nil {
		return "", fmt.Errorf("UNAUTHORIZED_ARTIFACT_PATH: %w", err)
	}

	trimRel := strings.TrimPrefix(strings.TrimPrefix(cleaned, `.\`), "./")
	normSlash := strings.ToLower(filepath.ToSlash(filepath.Clean(trimRel)))
	explicitShared := normSlash == "shared" || strings.HasPrefix(normSlash, "shared/")
	hasDirSep := strings.ContainsAny(trimRel, `/\`)

	var matches []string
	seenCanon := make(map[string]bool)
	var isolationErr error
	addCandidate := func(cand string) error {
		resolved, err := fsTools.ResolvePath(workspaceRoot, cand)
		if err != nil {
			return err
		}
		if sessionID != "" {
			if isoErr := capabilities.CheckSessionWorkspaceIsolation(resolved, sessionID, sessionScratchDir); isoErr != nil {
				isolationErr = isoErr
				return nil
			}
		}
		info, statErr := os.Stat(resolved)
		if statErr != nil || !info.Mode().IsRegular() {
			return nil
		}
		canon := capabilities.CanonicalFileTarget(resolved)
		if !seenCanon[canon] {
			seenCanon[canon] = true
			matches = append(matches, resolved)
		}
		return nil
	}

	if hasDirSep {
		var escapeErr error
		var baseDirs []string
		if sessionID != "" {
			if explicitShared {
				baseDirs = []string{asstWs, workspaceRoot}
			} else {
				baseDirs = []string{sessionScratchDir, sessionDeliveriesDir, workspaceRoot}
			}
		} else {
			baseDirs = []string{asstWs, workspaceRoot}
		}
		for _, baseDir := range baseDirs {
			if baseDir == "" {
				continue
			}
			if err := addCandidate(filepath.Join(baseDir, trimRel)); err != nil {
				escapeErr = err
			}
		}
		if len(matches) == 0 && isolationErr != nil {
			return "", isolationErr
		}
		if len(matches) == 0 && escapeErr != nil {
			return "", fmt.Errorf("UNAUTHORIZED_ARTIFACT_PATH: %w", escapeErr)
		}
		if len(matches) == 1 {
			return matches[0], nil
		}
		if len(matches) > 1 {
			return "", fmt.Errorf("AMBIGUOUS_ARTIFACT_PATH: multiple files match %q (%s vs %s); specify explicit workspace or scratch path", raw, matches[0], matches[1])
		}
		return "", fmt.Errorf("FILE_NOT_FOUND: %s", raw)
	}

	// Bare filename without directory component: check exact filename (no fuzzy matching, no extension fallback).
	var escapeErr error
	if sessionID != "" {
		for _, baseDir := range []string{sessionScratchDir, workspaceRoot} {
			if err := addCandidate(filepath.Join(baseDir, trimRel)); err != nil {
				escapeErr = err
			}
		}
		if len(matches) == 0 {
			for _, walkRoot := range []string{sessionScratchDir, sessionDeliveriesDir} {
				if walkRoot == "" {
					continue
				}
				_ = filepath.WalkDir(walkRoot, func(p string, d fs.DirEntry, err error) error {
					if err != nil || d.IsDir() {
						return nil
					}
					if samePlatformFilename(d.Name(), trimRel) {
						if rErr := addCandidate(p); rErr != nil {
							escapeErr = rErr
						}
					}
					return nil
				})
			}
		}
	} else {
		for _, baseDir := range []string{asstWs, workspaceRoot} {
			if err := addCandidate(filepath.Join(baseDir, trimRel)); err != nil {
				escapeErr = err
			}
		}
		if len(matches) == 0 {
			// Search subdirectories inside Assistant scratch workspace (excluding attachments/, sessions/, .deliveries/, .ttgide/).
			_ = filepath.WalkDir(asstWs, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				if d.IsDir() {
					if p != asstWs && (strings.EqualFold(d.Name(), "attachments") || strings.EqualFold(d.Name(), "sessions") || strings.EqualFold(d.Name(), ".deliveries") || strings.EqualFold(d.Name(), ".ttgide") || strings.EqualFold(d.Name(), ".git")) {
						return filepath.SkipDir
					}
					return nil
				}
				if samePlatformFilename(d.Name(), trimRel) {
					if rErr := addCandidate(p); rErr != nil {
						escapeErr = rErr
					}
				}
				return nil
			})
		}
	}
	if len(matches) == 0 && isolationErr != nil {
		return "", isolationErr
	}
	if len(matches) == 0 && escapeErr != nil {
		return "", fmt.Errorf("UNAUTHORIZED_ARTIFACT_PATH: %w", escapeErr)
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("AMBIGUOUS_ARTIFACT_PATH: multiple files named %q exist (%s vs %s); specify relative directory path", raw, matches[0], matches[1])
	}
	return "", fmt.Errorf("FILE_NOT_FOUND: %s", raw)
}

func samePlatformFilename(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// OpenArtifact resolves and opens an authorized workspace artifact file in its default viewer.
func OpenArtifact(workspaceRoot, rawPath string) error {
	return OpenAuthorizedArtifact(workspaceRoot, rawPath, nil)
}

// OpenAuthorizedArtifact resolves, validates format & postimage integrity, and opens an artifact within workspaceRoot or userAuthorizedExternal.
func OpenAuthorizedArtifact(workspaceRoot, rawPath string, userAuthorizedExternal []string) error {
	return OpenSessionAuthorizedArtifact(workspaceRoot, "", rawPath, userAuthorizedExternal)
}

// OpenSessionAuthorizedArtifact resolves with strict per-session isolation, validates integrity, and opens an artifact.
func OpenSessionAuthorizedArtifact(workspaceRoot, sessionID, rawPath string, userAuthorizedExternal []string) error {
	resolved, err := ResolveSessionAuthorizedArtifactPath(workspaceRoot, sessionID, rawPath, userAuthorizedExternal)
	if err != nil {
		return err
	}
	if err := VerifyDeliverableIntegrity(resolved); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		cmd := exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", resolved)
		if err := cmd.Start(); err == nil {
			return nil
		}
		return exec.Command("explorer.exe", resolved).Start()
	}
	if runtime.GOOS == "darwin" {
		return exec.Command("open", resolved).Start()
	}
	return exec.Command("xdg-open", resolved).Start()
}

// ReadImageDataURL reads a validated image file up to 5 MiB and encodes it as a data: URL.
func ReadImageDataURL(path string) (string, error) {
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".png" && ext != ".jpg" && ext != ".jpeg" && ext != ".webp" && ext != ".gif" {
		return "", fmt.Errorf("không phải ảnh xem trước")
	}
	if err := VerifyDeliverableIntegrity(path); err != nil {
		return "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 5<<20+1))
	if err != nil || len(data) == 0 || len(data) > 5<<20 {
		return "", fmt.Errorf("ảnh quá lớn để xem trước")
	}
	return "data:" + http.DetectContentType(data) + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}

// ReadAuthorizedImageDataURL validates workspace or explicit user authorization before reading an image preview.
func ReadAuthorizedImageDataURL(workspaceRoot, rawPath string, userAuthorizedExternal []string) (string, error) {
	return ReadSessionAuthorizedImageDataURL(workspaceRoot, "", rawPath, userAuthorizedExternal)
}

// ReadSessionAuthorizedImageDataURL validates session isolation, workspace boundary, and deliverable integrity before reading an image preview.
func ReadSessionAuthorizedImageDataURL(workspaceRoot, sessionID, rawPath string, userAuthorizedExternal []string) (string, error) {
	resolved, err := ResolveSessionAuthorizedArtifactPath(workspaceRoot, sessionID, rawPath, userAuthorizedExternal)
	if err != nil {
		return "", err
	}
	return ReadImageDataURL(resolved)
}

func shouldSkipDeliverableScanDir(assistantRoot, dirPath string, d fs.DirEntry) bool {
	if dirPath == assistantRoot {
		return false
	}
	name := strings.ToLower(d.Name())
	switch name {
	case "attachments", "sessions", ".deliveries", ".ttgide", ".git", "node_modules", "vendor", "__pycache__", "venv", ".venv":
		return true
	}
	return strings.HasPrefix(name, ".")
}

func isExcludedNonDeliverableFile(assistantRoot, fullPath string) bool {
	if isInsideAttachmentsDir(assistantRoot, fullPath) {
		return true
	}
	base := filepath.Base(fullPath)
	lowerBase := strings.ToLower(base)
	if strings.HasPrefix(lowerBase, ".") || strings.HasPrefix(lowerBase, "~$") || strings.HasPrefix(lowerBase, "~") {
		return true
	}
	ext := strings.ToLower(filepath.Ext(lowerBase))
	if intermediateOrInternalExtensions[ext] {
		return true
	}
	return !deliverableExtensions[ext]
}

// SnapshotWorkspaceFiles records modification timestamps recursively under assistantRoot (excluding attachments/ and internal dirs).
func SnapshotWorkspaceFiles(assistantRoot string) map[string]int64 {
	snap := make(map[string]int64)
	if strings.TrimSpace(assistantRoot) == "" {
		return snap
	}
	_ = filepath.WalkDir(assistantRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if shouldSkipDeliverableScanDir(assistantRoot, p, d) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, iErr := d.Info()
		if iErr == nil && info.Mode().IsRegular() {
			snap[capabilities.CanonicalFileTarget(p)] = info.ModTime().UnixNano()
		}
		return nil
	})
	return snap
}

func resolveWorkspaceRootFromAssistant(assistantRoot string) string {
	cleaned := filepath.Clean(strings.TrimSpace(assistantRoot))
	slash := strings.ToLower(filepath.ToSlash(cleaned))
	if strings.HasSuffix(slash, "/.ttgide/assistant/workspace") {
		return filepath.Clean(filepath.Join(cleaned, "..", "..", ".."))
	}
	return cleaned
}

func isCrossSessionIsolatedPath(path, sessionID string) bool {
	slash := filepath.ToSlash(filepath.Clean(path))
	lowerSlash := strings.ToLower(slash)
	wantBucket := sanitizeSessionBucket(sessionID)
	for _, seg := range []string{
		"/.ttgide/assistant/workspace/attachments/",
		"/.ttgide/assistant/workspace/sessions/",
		"/.ttgide/assistant/workspace/.deliveries/",
	} {
		idx := strings.Index(lowerSlash, seg)
		if idx < 0 {
			continue
		}
		rest := slash[idx+len(seg):]
		bucket := rest
		if sep := strings.IndexByte(rest, '/'); sep >= 0 {
			bucket = rest[:sep]
		}
		if bucket != "" && (strings.TrimSpace(sessionID) == "" || (!strings.EqualFold(bucket, wantBucket) && !strings.EqualFold(bucket, "shared"))) {
			return true
		}
	}
	return false
}

func classifyTurnArtifactRole(assistantRoot, resolvedPath string, claim VerifiedArtifactClaim, inputSet map[string]bool, prompt, answer string) ArtifactRole {
	canon := capabilities.CanonicalFileTarget(resolvedPath)
	if inputSet[canon] || isInsideAttachmentsDir(assistantRoot, resolvedPath) {
		return RoleInputAttachment
	}
	if claim.IsReadOnly {
		return RoleReadOnlyInspection
	}
	ext := strings.ToLower(filepath.Ext(resolvedPath))
	if !deliverableExtensions[ext] || intermediateOrInternalExtensions[ext] {
		return RoleIntermediateArtifact
	}
	if claim.ExplicitSend {
		return RoleFinalDeliverable
	}
	if isExcludedNonDeliverableFile(assistantRoot, resolvedPath) {
		return RoleIntermediateArtifact
	}
	if assistantRoot != "" && !isPathStrictlyInside(assistantRoot, resolvedPath) {
		// Direct project-tree mutations are never auto-attached as chat deliverables unless explicitly sent via send_file.
		return RoleIntermediateArtifact
	}
	// Evidence-only classification: deliverables are determined strictly by structured claim
	// metadata (ExplicitSend or verified container/deliverable artifact created inside this
	// session's isolated assistant workspace during the current turn), never by prose scraping
	// or prompt keyword matching.
	_ = prompt
	_ = answer
	if claim.ExpectedSHA256 != "" && claim.OperationID != "" {
		switch ext {
		case ".pdf", ".docx", ".xlsx", ".pptx", ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".zip":
			return RoleFinalDeliverable
		}
	}
	return RoleIntermediateArtifact
}

func sealDeliverableForSession(assistantRoot, sessionID, resolvedPath, expectedSHA256 string) (string, error) {
	srcBytes, err := os.ReadFile(resolvedPath)
	if err != nil {
		return "", fmt.Errorf("FILE_NOT_FOUND: %w", err)
	}
	sum := sha256.Sum256(srcBytes)
	gotHex := hex.EncodeToString(sum[:])
	if !strings.EqualFold(gotHex, expectedSHA256) {
		return "", fmt.Errorf("STALE_ARTIFACT_POSTIMAGE: artifact %q modified before sealing (expected %s, got %s)", filepath.Base(resolvedPath), expectedSHA256, gotHex)
	}
	if strings.TrimSpace(assistantRoot) == "" {
		RegisterVerifiedDeliverable(resolvedPath, sessionID, gotHex)
		return resolvedPath, nil
	}
	bucket := sanitizeSessionBucket(sessionID)
	shortHash := gotHex
	if len(shortHash) > 12 {
		shortHash = shortHash[:12]
	}
	baseName := filepath.Base(resolvedPath)
	for attempt := 0; attempt < 32; attempt++ {
		slot := shortHash
		if attempt > 0 {
			slot = fmt.Sprintf("%s_%d", shortHash, attempt)
		}
		dir := filepath.Join(assistantRoot, ".deliveries", bucket, slot)
		dst := filepath.Join(dir, baseName)
		if existing, rErr := os.ReadFile(dst); rErr == nil {
			exSum := sha256.Sum256(existing)
			if exSum == sum {
				RegisterVerifiedDeliverable(dst, sessionID, gotHex)
				return dst, nil
			}
			continue
		}
		if mkErr := os.MkdirAll(dir, 0700); mkErr != nil {
			return "", mkErr
		}
		if wErr := writeFileExclusive(dst, srcBytes, 0600); wErr == nil {
			RegisterVerifiedDeliverable(dst, sessionID, gotHex)
			return dst, nil
		}
	}
	return "", fmt.Errorf("cannot allocate immutable delivery slot for %s", baseName)
}

// CollectVerifiedTurnArtifactsForSession xác minh đầy đủ:
//  1. Session/task ownership: chỉ nhận claim thuộc đúng sessionID hiện tại.
//  2. Role classification: phân biệt rõ input attachment, read-only inspection, intermediate artifact và final deliverable;
//     tuyệt đối không tự gửi file chỉ vì đường dẫn xuất hiện trong tool result hoặc từ tác vụ chỉ đọc.
//  3. Freshness & SHA-256 verification: đối chiếu live SHA-256 trên đĩa với ExpectedSHA256 từ ExecutionReceipt/ToolEvidence;
//     trả lỗi STALE_ARTIFACT_POSTIMAGE nếu tệp bị sửa sau khi tạo receipt nhưng trước khi bàn giao.
//  4. Immutable handoff snapshot: niêm phong bản sao bất biến theo session và SHA-256 trong .deliveries/<sessionBucket>/<hash>/<basename>
//     để các phiên chạy đồng thời ghi trùng tên (vd: report.pdf) không bao giờ ghi đè hay gửi nhầm của nhau.
func CollectVerifiedTurnArtifactsForSession(
	assistantRoot, sessionID, prompt, answer string,
	claims []VerifiedArtifactClaim,
	inputAttachments []string,
) ([]string, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || len(claims) == 0 {
		return nil, nil
	}
	wsRoot := resolveWorkspaceRootFromAssistant(assistantRoot)
	inputSet := make(map[string]bool, len(inputAttachments))
	for _, inPath := range inputAttachments {
		if strings.TrimSpace(inPath) != "" {
			inputSet[capabilities.CanonicalFileTarget(inPath)] = true
		}
	}

	seen := make(map[string]bool)
	var out []string
	for _, claim := range claims {
		claimSess := strings.TrimSpace(claim.SessionID)
		claimRoot := strings.TrimSpace(claim.RootTaskID)
		if claimSess == "" && claimRoot == "" {
			if claim.ExplicitSend {
				return nil, fmt.Errorf("UNVERIFIED_ARTIFACT_LINEAGE: deliverable %q lacks session/task lineage", claim.CanonicalTarget)
			}
			continue
		}
		if claimSess != "" && claimSess != sessionID && claimRoot != sessionID {
			if claim.ExplicitSend {
				return nil, fmt.Errorf("CROSS_SESSION_ARTIFACT_CLAIM: deliverable %q belongs to session %q, not %q", claim.CanonicalTarget, claimSess, sessionID)
			}
			continue
		}
		rawTarget := strings.TrimSpace(claim.CanonicalTarget)
		if rawTarget == "" {
			if claim.ExplicitSend {
				return nil, fmt.Errorf("UNVERIFIED_ARTIFACT_TARGET: explicit deliverable lacks canonical target")
			}
			continue
		}
		if isCrossSessionIsolatedPath(rawTarget, sessionID) {
			if claim.ExplicitSend {
				return nil, fmt.Errorf("CROSS_SESSION_ARTIFACT_ACCESS_DENIED: session %q cannot deliver foreign session artifact", sessionID)
			}
			continue
		}
		if wsRoot != "" && !isPathStrictlyInside(wsRoot, rawTarget) {
			if claim.ExplicitSend {
				return nil, fmt.Errorf("UNAUTHORIZED_ARTIFACT_PATH: %q outside workspace", rawTarget)
			}
			continue
		}
		resolved := rawTarget
		if wsRoot != "" {
			r, err := fsTools.ResolvePath(wsRoot, rawTarget)
			if err != nil {
				if claim.ExplicitSend {
					return nil, fmt.Errorf("UNAUTHORIZED_ARTIFACT_PATH: %w", err)
				}
				continue
			}
			resolved = r
		}
		canon := capabilities.CanonicalFileTarget(resolved)
		if seen[canon] {
			continue
		}
		role := classifyTurnArtifactRole(assistantRoot, resolved, claim, inputSet, prompt, answer)
		if role != RoleFinalDeliverable {
			continue
		}
		expectedHash := strings.TrimSpace(claim.ExpectedSHA256)
		if expectedHash == "" || strings.EqualFold(expectedHash, "MISSING") {
			if claim.ExplicitSend {
				return nil, fmt.Errorf("MISSING_ARTIFACT_POSTIMAGE: deliverable %q lacks verified SHA-256 postimage", filepath.Base(resolved))
			}
			continue
		}
		liveVer, vErr := capabilities.FileVersion(resolved)
		if vErr != nil || !strings.EqualFold(liveVer, expectedHash) {
			return nil, fmt.Errorf("STALE_ARTIFACT_POSTIMAGE: artifact %q changed on disk after receipt was recorded (expected %s, got %s)", filepath.Base(resolved), expectedHash, liveVer)
		}
		if fErr := ValidateArtifactFormat(resolved); fErr != nil {
			if claim.ExplicitSend {
				return nil, fErr
			}
			continue
		}
		sealedPath, sErr := sealDeliverableForSession(assistantRoot, sessionID, resolved, expectedHash)
		if sErr != nil {
			return nil, sErr
		}
		seen[canon] = true
		out = append(out, sealedPath)
	}
	return out, nil
}

// CollectTurnArtifactsForSession thu thập deliverable dựa trên bằng chứng thực thi của đúng session/turn hiện tại:
//  1. Tuyệt đối loại bỏ input attachments, thư mục attachments/ của session khác, tệp script trung gian/tạm, symlink thoát workspace và tệp sai định dạng.
//  2. Lượt chào hỏi hoặc thiếu sessionID hợp lệ không bao giờ tự đính kèm tài liệu.
//  3. Ghi nhận SHA-256 hiện hành để bảo vệ tính toàn vẹn khi chuyển giao.
func CollectTurnArtifactsForSession(
	assistantRoot, sessionID, prompt, answer string,
	before map[string]int64,
	turnArtifacts []string,
	turnEvidenceFiles []string,
	inputAttachments []string,
) []string {
	_ = before
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	if len(turnArtifacts) == 0 && len(turnEvidenceFiles) == 0 {
		return nil
	}
	_ = prompt
	_ = answer

	wsRoot := resolveWorkspaceRootFromAssistant(assistantRoot)
	inputSet := make(map[string]bool, len(inputAttachments))
	for _, inPath := range inputAttachments {
		if strings.TrimSpace(inPath) != "" {
			inputSet[capabilities.CanonicalFileTarget(inPath)] = true
		}
	}

	seen := make(map[string]bool)
	var out []string
	tryAdd := func(raw string, explicitSend bool) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		if isCrossSessionIsolatedPath(trimmed, sessionID) {
			return
		}
		if wsRoot != "" && !isPathStrictlyInside(wsRoot, trimmed) {
			return
		}
		resolved := trimmed
		if wsRoot != "" {
			r, err := fsTools.ResolvePath(wsRoot, trimmed)
			if err != nil {
				return
			}
			resolved = r
		}
		if isCrossSessionIsolatedPath(resolved, sessionID) {
			return
		}
		canon := capabilities.CanonicalFileTarget(resolved)
		if seen[canon] || inputSet[canon] {
			return
		}
		if !explicitSend && isExcludedNonDeliverableFile(assistantRoot, resolved) {
			return
		}
		if isInsideAttachmentsDir(assistantRoot, resolved) {
			return
		}
		ext := strings.ToLower(filepath.Ext(resolved))
		if !deliverableExtensions[ext] {
			return
		}
		if err := ValidateArtifactFormat(resolved); err != nil {
			return
		}
		if ver, err := capabilities.FileVersion(resolved); err == nil && ver != "" && ver != "MISSING" {
			RegisterVerifiedDeliverable(resolved, sessionID, ver)
		}
		seen[canon] = true
		out = append(out, resolved)
	}

	for _, p := range turnArtifacts {
		tryAdd(p, true)
	}
	for _, p := range turnEvidenceFiles {
		// Auto-collect evidence files created inside assistantRoot during this turn.
		if assistantRoot == "" || isPathStrictlyInside(assistantRoot, p) {
			tryAdd(p, false)
		}
	}
	return out
}

// CollectTurnArtifacts hợp nhất danh sách deliverable đã đăng ký (existing) với các tệp thành phẩm hợp lệ
// được tạo mới trong assistantRoot (bao gồm cả thư mục con) thuộc lượt hiện tại.
// Không sử dụng fallback chọn bừa file mới nhất và không nhận tệp sai định dạng / thuộc session khác.
func CollectTurnArtifacts(assistantRoot, prompt, answer string, before map[string]int64, existing []string) []string {
	_ = prompt
	_ = answer
	wsRoot := resolveWorkspaceRootFromAssistant(assistantRoot)
	seen := make(map[string]bool, len(existing))
	out := make([]string, 0, len(existing)+2)

	addValidated := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		resolved := p
		if wsRoot != "" {
			r, err := fsTools.ResolvePath(wsRoot, p)
			if err != nil {
				return
			}
			resolved = r
		}
		canon := capabilities.CanonicalFileTarget(resolved)
		if seen[canon] {
			return
		}
		if isInsideAttachmentsDir(assistantRoot, resolved) {
			return
		}
		ext := strings.ToLower(filepath.Ext(resolved))
		if !deliverableExtensions[ext] {
			return
		}
		if err := ValidateArtifactFormat(resolved); err != nil {
			return
		}
		seen[canon] = true
		out = append(out, resolved)
	}

	for _, p := range existing {
		addValidated(p)
	}
	if strings.TrimSpace(assistantRoot) == "" || len(before) == 0 {
		return out
	}

	var candidates []string
	_ = filepath.WalkDir(assistantRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if shouldSkipDeliverableScanDir(assistantRoot, p, d) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if isExcludedNonDeliverableFile(assistantRoot, p) {
			return nil
		}
		if !isPathStrictlyInside(assistantRoot, p) {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return nil
		}
		canon := capabilities.CanonicalFileTarget(p)
		prevMod, existed := before[canon]
		if !existed {
			// Backward compatibility if caller populated `before` with raw filepath.Join keys.
			prevMod, existed = before[p]
		}
		if !existed || info.ModTime().UnixNano() > prevMod {
			candidates = append(candidates, p)
		}
		return nil
	})
	sort.Strings(candidates)
	for _, cand := range candidates {
		addValidated(cand)
	}
	return out
}
