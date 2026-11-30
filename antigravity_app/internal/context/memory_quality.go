// ============================================================================
// TỆP: internal/context/memory_quality.go
// MỤC ĐÍCH: Đánh giá chất lượng bộ nhớ ưu tiên metadata có cấu trúc (Provenance,
//           Scope, Evidence, VerificationStatus, UserApproved, Lifecycle, Security)
//           kèm lớp bảo vệ đường dẫn tuyệt đối (runtime location safety guard).
// ============================================================================

package context

import (
	"regexp"
	"strings"
)

var memoryPath = regexp.MustCompile(`(?i)([a-z]:[\\/]|/(?:home|users|tmp|workspace|app|root)/)`)

// MemoryQualityMetadata captures structured provenance and verification attributes
// used to evaluate durable memory candidates without relying on brittle language phrases.
type MemoryQualityMetadata struct {
	Provenance             string   `json:"provenance,omitempty"` // e.g. "user_explicit", "tool_verified", "model_inferred"
	Scope                  string   `json:"scope,omitempty"`      // "global", "project", "session_ephemeral"
	EvidenceRefs           []string `json:"evidence_refs,omitempty"`
	VerificationStatus     string   `json:"verification_status,omitempty"` // "VERIFIED", "USER_REVIEWED", "UNVERIFIED"
	UserApproved           bool     `json:"user_approved,omitempty"`
	LifecycleState         string   `json:"lifecycle_state,omitempty"`         // "active", "expired", "revoked"
	SecurityClassification string   `json:"security_classification,omitempty"` // "safe", "sensitive", "untrusted"
}

// EvaluateMemoryCandidateQuality determines whether a memory candidate is eligible
// for durable retention based primarily on structured metadata plus path/secret safety guards.
func EvaluateMemoryCandidateQuality(value string, meta MemoryQualityMetadata) (bool, string) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return false, "EMPTY_MEMORY_VALUE"
	}
	if strings.EqualFold(meta.SecurityClassification, "sensitive") || strings.EqualFold(meta.SecurityClassification, "secret") {
		return false, "SENSITIVE_MEMORY_REJECTED"
	}
	if strings.EqualFold(meta.LifecycleState, "expired") || strings.EqualFold(meta.LifecycleState, "revoked") {
		return false, "INACTIVE_LIFECYCLE_STATE"
	}
	if strings.EqualFold(meta.Scope, "session_ephemeral") {
		return false, "EPHEMERAL_SESSION_SCOPE"
	}
	if IsRuntimeLocationMemory(trimmed) && !meta.UserApproved {
		return false, "EPHEMERAL_RUNTIME_PATH"
	}
	if strings.EqualFold(meta.Scope, "global") && IsProjectSpecificPreference(trimmed) && !meta.UserApproved {
		return false, "PROJECT_SCOPED_PREFERENCE_IN_GLOBAL"
	}
	if !meta.UserApproved && len(meta.EvidenceRefs) == 0 && strings.EqualFold(meta.VerificationStatus, "UNVERIFIED") && strings.EqualFold(meta.Provenance, "model_inferred") {
		return false, "UNVERIFIED_MODEL_INFERENCE_WITHOUT_EVIDENCE"
	}
	return true, "ACCEPTED"
}

// IsRuntimeLocationMemory detects host-specific absolute filesystem paths (Windows drive
// paths or POSIX home/tmp/workspace roots) that are ephemeral across machines/sessions.
func IsRuntimeLocationMemory(value string) bool {
	return memoryPath.MatchString(value)
}

// IsProjectSpecificPreference checks whether a preference encodes host-specific paths or
// explicit project-scoped headers that should not leak into global user preferences.
func IsProjectSpecificPreference(value string) bool {
	lower := strings.ToLower(strings.TrimSpace(value))
	return IsRuntimeLocationMemory(value) || strings.HasPrefix(lower, "project context:") || strings.HasPrefix(lower, "project root")
}

// IsUnreliableLesson checks structural safety guards (ephemeral host paths) for legacy
// string-only callers. Structured callers should use EvaluateMemoryCandidateQuality.
func IsUnreliableLesson(value string) bool {
	return IsRuntimeLocationMemory(value)
}
