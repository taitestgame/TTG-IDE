package agent

import (
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"

	"ttgide/internal/capabilities"
)

const (
	HostReportLangEnglish    = "en"
	HostReportLangVietnamese = "vi"
)

// HostAuthoritativeMetricRow is a host-rendered numeric comparison derived
// exclusively from host-recorded MetricTradeoffEvidence (never from AI text).
type HostAuthoritativeMetricRow struct {
	Subject               string  `json:"subject"`
	BaselineLabel         string  `json:"baselineLabel,omitempty"`
	LatencyBaselineNs     float64 `json:"latencyBaselineNs,omitempty"`
	LatencyCandidateNs    float64 `json:"latencyCandidateNs,omitempty"`
	ObservedSpeedupX      float64 `json:"observedSpeedupX,omitempty"`
	StatisticallyVerified bool    `json:"statisticallyVerified"`
	BytesPerOpBaseline    int64   `json:"bytesPerOpBaseline,omitempty"`
	BytesPerOpCandidate   int64   `json:"bytesPerOpCandidate,omitempty"`
	BytesPerOpRatio       float64 `json:"bytesPerOpRatio,omitempty"`
	AllocsPerOpBaseline   int64   `json:"allocsPerOpBaseline,omitempty"`
	AllocsPerOpCandidate  int64   `json:"allocsPerOpCandidate,omitempty"`
	AllocsPerOpRatio      float64 `json:"allocsPerOpRatio,omitempty"`
	BaselineCV            float64 `json:"baselineCV,omitempty"`
	CandidateCV           float64 `json:"candidateCV,omitempty"`
}

// HostAuthoritativeFinding binds one authoritative host conclusion strictly to
// its SubjectID, EvidenceID, and verified ExecutionReceipt provenance.
type HostAuthoritativeFinding struct {
	SubjectID              string                       `json:"subjectId"`
	EvidenceID             string                       `json:"evidenceId"`
	SourceKind             string                       `json:"sourceKind,omitempty"`
	ReceiptCallID          string                       `json:"receiptCallId"`
	ReceiptOperationID     string                       `json:"receiptOperationId,omitempty"`
	ReceiptCanonicalTool   string                       `json:"receiptCanonicalTool,omitempty"`
	ReceiptVerified        bool                         `json:"receiptVerified"`
	ReceiptResultSHA256    string                       `json:"receiptResultSha256,omitempty"`
	HostVerdictKind        string                       `json:"hostVerdictKind"`
	HostVerdictLabel       string                       `json:"hostVerdictLabel"`
	ProposedStatusLabel    string                       `json:"proposedStatusLabel,omitempty"`
	StatusDiverges         bool                         `json:"statusDiverges,omitempty"`
	StatisticalLimitations string                       `json:"statisticalLimitations,omitempty"`
	Metrics                []HostAuthoritativeMetricRow `json:"metrics,omitempty"`
	Stale                  bool                         `json:"stale,omitempty"`
	StaleReason            string                       `json:"staleReason,omitempty"`
	SupersededByCallID     string                       `json:"supersededByCallId,omitempty"`
}

// HostAuthoritativeReport is rendered exclusively by the host from verified
// ExecutionReceipts. It physically separates verified host findings from
// unverified AI interpretation and never treats regex prose matching as a
// semantic correctness guarantee.
type HostAuthoritativeReport struct {
	HostRendered               bool                       `json:"hostRendered"`
	AIInterpretationVerified   bool                       `json:"aiInterpretationVerified"`
	RegexSemanticGuarantee     bool                       `json:"regexSemanticGuarantee"`
	Language                   string                     `json:"language"`
	AuthoritativeBindingOK     bool                       `json:"authoritativeBindingOk"`
	HasMixedVerdicts           bool                       `json:"hasMixedVerdicts,omitempty"`
	HasStaleEvidence           bool                       `json:"hasStaleEvidence,omitempty"`
	HasMissingVerdict          bool                       `json:"hasMissingVerdict,omitempty"`
	FreshFindingCount          int                        `json:"freshFindingCount"`
	StaleFindingCount          int                        `json:"staleFindingCount,omitempty"`
	StructuralErrors           []string                   `json:"structuralErrors,omitempty"`
	Findings                   []HostAuthoritativeFinding `json:"findings"`
	RenderedVerifiedSection    string                     `json:"renderedVerifiedSection"`
	UnverifiedAIInterpretation string                     `json:"unverifiedAiInterpretation,omitempty"`
	ComposedFinalAnswer        string                     `json:"composedFinalAnswer"`
}

// AuthoritativeReceiptIntegrity summarizes deterministic host-side structural
// checks over ExecutionReceipt.AuthoritativeVerdicts (zero regex on AI prose).
type AuthoritativeReceiptIntegrity struct {
	HasAuthoritativeVerdicts bool     `json:"hasAuthoritativeVerdicts"`
	OK                       bool     `json:"ok"`
	HasMissingVerdict        bool     `json:"hasMissingVerdict,omitempty"`
	HasStaleEvidence         bool     `json:"hasStaleEvidence,omitempty"`
	HasMixedVerdicts         bool     `json:"hasMixedVerdicts,omitempty"`
	FreshCount               int      `json:"freshCount"`
	StaleCount               int      `json:"staleCount"`
	Errors                   []string `json:"errors,omitempty"`
}

// CollectAuthoritativeVerdicts extracts all non-empty host authoritative verdicts
// present on verified ExecutionReceipts, preserving distinct (SourceKind, SubjectID, EvidenceID)
// entries so multiple experiments never mask one another.
func CollectAuthoritativeVerdicts(receipts []ExecutionReceipt) []capabilities.AuthoritativeVerdictEvidence {
	type key struct {
		sourceKind string
		subjectID  string
		evidenceID string
	}
	order := make([]key, 0)
	latest := make(map[key]capabilities.AuthoritativeVerdictEvidence)
	anon := make([]capabilities.AuthoritativeVerdictEvidence, 0)

	for _, rec := range receipts {
		if !rec.Success || len(rec.AuthoritativeVerdicts) == 0 {
			continue
		}
		for _, v := range rec.AuthoritativeVerdicts {
			sk := strings.ToLower(strings.TrimSpace(v.SourceKind))
			sid := strings.ToLower(strings.TrimSpace(v.SubjectID))
			eid := strings.ToLower(strings.TrimSpace(v.EvidenceID))
			if sk == "" && sid == "" && eid == "" {
				anon = append(anon, v)
				continue
			}
			k := key{sourceKind: sk, subjectID: sid, evidenceID: eid}
			if _, exists := latest[k]; !exists {
				order = append(order, k)
			}
			latest[k] = v
		}
	}

	out := make([]capabilities.AuthoritativeVerdictEvidence, 0, len(order)+len(anon))
	for _, k := range order {
		out = append(out, latest[k])
	}
	out = append(out, anon...)
	return out
}

func isCanonicalHostVerdictKind(kind string) bool {
	switch strings.TrimSpace(kind) {
	case capabilities.VerdictKindVerifiedImproved,
		capabilities.VerdictKindVerifiedRegressed,
		capabilities.VerdictKindVerifiedEquivalent,
		capabilities.VerdictKindInconclusive,
		capabilities.VerdictKindUnverified:
		return true
	default:
		return false
	}
}

// detectHostReportLanguage chooses Vietnamese ("vi") or English ("en") based on
// the user request and AI commentary without relying on regex NLP validation.
func detectHostReportLanguage(userGoal, aiCommentary string) string {
	combined := userGoal + "\n" + aiCommentary
	const vietnameseChars = "ăâđêôơưĂÂĐÊÔƠƯáàảãạấầẩẫậắằẳẵặéèẻẽẹếềểễệíìỉĩịóòỏõọốồổỗộớờởỡợúùủũụứừửữựýỳỷỹỵÁÀẢÃẠẤẦẨẪẬẮẰẲẴẶÉÈẺẼẸẾỀỂỄỆÍÌỈĨỊÓÒỎÕỌỐỒỔỖỘỚỜỞỠỢÚÙỦŨỤỨỪỬỮỰÝỲỶỸỴ"
	for _, r := range combined {
		if strings.ContainsRune(vietnameseChars, r) {
			return HostReportLangVietnamese
		}
	}
	lower := strings.ToLower(combined)
	for _, marker := range []string{"gia thuyet", "ket qua", "thi nghiem", "hieu nang", "xac minh", "phan bac", "khong du ket luan"} {
		if strings.Contains(lower, marker) {
			return HostReportLangVietnamese
		}
	}
	return HostReportLangEnglish
}

func formatIntWithCommas(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.FormatInt(n, 10)
	if len(s) <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}
	var out strings.Builder
	if neg {
		out.WriteByte('-')
	}
	rem := len(s) % 3
	if rem > 0 {
		out.WriteString(s[:rem])
		if len(s) > rem {
			out.WriteByte(',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		if i > rem {
			out.WriteByte(',')
		}
		out.WriteString(s[i : i+3])
	}
	return out.String()
}

func formatFloatWithCommas(v float64) string {
	return formatIntWithCommas(int64(math.Round(v)))
}

func checkReceiptBoundEvidenceFreshness(rec ExecutionReceipt) (bool, string) {
	wsRoot := strings.TrimSpace(rec.WorkspaceRoot)
	for _, ev := range rec.Evidence {
		if ev.Kind != capabilities.EvidenceReadback || len(ev.ArtifactHashes) == 0 {
			continue
		}
		for path, expectedHash := range ev.ArtifactHashes {
			expectedHash = strings.TrimSpace(expectedHash)
			if expectedHash == "" {
				continue
			}
			checkPath := strings.TrimSpace(path)
			if checkPath == "" {
				continue
			}
			if !filepath.IsAbs(checkPath) && wsRoot != "" {
				checkPath = filepath.Join(wsRoot, filepath.FromSlash(checkPath))
			}
			actualHash, err := capabilities.FileVersion(checkPath)
			if err != nil || actualHash == "" || actualHash == "MISSING" || !strings.EqualFold(actualHash, expectedHash) {
				return false, fmt.Sprintf("BOUND_EVIDENCE_ARTIFACT_CHANGED_ON_DISK:%s", filepath.Base(checkPath))
			}
		}
	}
	return true, ""
}

func isWorkspaceSourceMutationAfterVerdict(verdictRec, laterRec ExecutionReceipt) bool {
	if !laterRec.Success || !laterRec.Verified {
		return false
	}
	if !receiptHasEffect(laterRec.Effects, EffectFileWrite) {
		return false
	}
	if strings.TrimSpace(laterRec.ArtifactDomain) == "scratch" {
		return false
	}
	vWS := strings.TrimSpace(verdictRec.WorkspaceRoot)
	lWS := strings.TrimSpace(laterRec.WorkspaceRoot)
	if vWS != "" && lWS != "" && !strings.EqualFold(vWS, lWS) {
		return false
	}
	return true
}

func buildMetricRows(tradeoffs []capabilities.MetricTradeoffEvidence) []HostAuthoritativeMetricRow {
	if len(tradeoffs) == 0 {
		return nil
	}
	rows := make([]HostAuthoritativeMetricRow, 0, len(tradeoffs))
	for _, tr := range tradeoffs {
		speedup := tr.ObservedSpeedupX
		if speedup <= 0 && tr.LatencyBaselineNs > 0 && tr.LatencyCandidateNs > 0 {
			speedup = tr.LatencyBaselineNs / tr.LatencyCandidateNs
		}
		bytesRatio := 0.0
		if tr.BytesPerOpBaseline > 0 && tr.BytesPerOpCandidate > 0 {
			bytesRatio = float64(tr.BytesPerOpCandidate) / float64(tr.BytesPerOpBaseline)
		}
		allocsRatio := 0.0
		if tr.AllocsPerOpBaseline > 0 && tr.AllocsPerOpCandidate > 0 {
			allocsRatio = float64(tr.AllocsPerOpCandidate) / float64(tr.AllocsPerOpBaseline)
		}
		baseLabel := strings.TrimSpace(tr.BaselineLabel)
		if baseLabel == "" {
			baseLabel = "baseline"
		}
		rows = append(rows, HostAuthoritativeMetricRow{
			Subject:               strings.TrimSpace(tr.Subject),
			BaselineLabel:         baseLabel,
			LatencyBaselineNs:     tr.LatencyBaselineNs,
			LatencyCandidateNs:    tr.LatencyCandidateNs,
			ObservedSpeedupX:      speedup,
			StatisticallyVerified: tr.StatisticallyVerified,
			BytesPerOpBaseline:    tr.BytesPerOpBaseline,
			BytesPerOpCandidate:   tr.BytesPerOpCandidate,
			BytesPerOpRatio:       bytesRatio,
			AllocsPerOpBaseline:   tr.AllocsPerOpBaseline,
			AllocsPerOpCandidate:  tr.AllocsPerOpCandidate,
			AllocsPerOpRatio:      allocsRatio,
			BaselineCV:            tr.BaselineCV,
			CandidateCV:           tr.CandidateCV,
		})
	}
	return rows
}

// ValidateAuthoritativeVerdictReceipts performs deterministic, non-regex structural
// host checks on ExecutionReceipt.AuthoritativeVerdicts:
//   - Rejects missing verdict kind/label, missing receipt binding, or unverified verdict receipts.
//   - Rejects non-UNVERIFIED verdicts missing EvidenceID binding.
//   - Detects stale evidence (post-verdict workspace mutation or changed bound evidence on disk)
//     and rejects completion when zero fresh authoritative findings remain.
func ValidateAuthoritativeVerdictReceipts(receipts []ExecutionReceipt) AuthoritativeReceiptIntegrity {
	report := BuildHostAuthoritativeReport(receipts, "", "")
	if report == nil {
		return AuthoritativeReceiptIntegrity{
			HasAuthoritativeVerdicts: false,
			OK:                       true,
		}
	}
	integrity := AuthoritativeReceiptIntegrity{
		HasAuthoritativeVerdicts: true,
		OK:                       report.AuthoritativeBindingOK,
		HasMissingVerdict:        report.HasMissingVerdict,
		HasStaleEvidence:         report.HasStaleEvidence,
		HasMixedVerdicts:         report.HasMixedVerdicts,
		FreshCount:               report.FreshFindingCount,
		StaleCount:               report.StaleFindingCount,
		Errors:                   append([]string(nil), report.StructuralErrors...),
	}
	return integrity
}

func verifiedNativeAuthoritativeAction(scope ActionScope, receipts []ExecutionReceipt) bool {
	hasVerdict := false
	for _, receipt := range receipts {
		if len(receipt.AuthoritativeVerdicts) == 0 {
			continue
		}
		if receipt.Outcome == capabilities.OutcomeUnknown || !receiptMatchesActionScopeLineage(scope, receipt) {
			return false
		}
		hasVerdict = true
	}
	if !hasVerdict {
		return false
	}
	report := BuildHostAuthoritativeReport(receipts, "", "")
	if !report.AuthoritativeBindingOK {
		return false
	}
	for _, finding := range report.Findings {
		if finding.Stale || !finding.ReceiptVerified {
			continue
		}
		switch finding.HostVerdictKind {
		case capabilities.VerdictKindVerifiedImproved, capabilities.VerdictKindVerifiedRegressed, capabilities.VerdictKindVerifiedEquivalent:
			return true
		}
	}
	return false
}

// BuildHostAuthoritativeReport constructs the authoritative, host-rendered report
// directly from ExecutionReceipts and physically separates verified host findings
// from unverified AI interpretation. Returns nil when no authoritative verdicts
// exist in receipts.
func BuildHostAuthoritativeReport(receipts []ExecutionReceipt, userGoal, aiCommentary string) *HostAuthoritativeReport {
	rawCount := 0
	for _, rec := range receipts {
		rawCount += len(rec.AuthoritativeVerdicts)
	}
	if rawCount == 0 {
		return nil
	}

	lang := detectHostReportLanguage(userGoal, aiCommentary)
	report := &HostAuthoritativeReport{
		HostRendered:               true,
		AIInterpretationVerified:   false,
		RegexSemanticGuarantee:     false,
		Language:                   lang,
		AuthoritativeBindingOK:     true,
		UnverifiedAIInterpretation: strings.TrimSpace(aiCommentary),
	}

	addStructuralErr := func(code string) {
		report.AuthoritativeBindingOK = false
		for _, ex := range report.StructuralErrors {
			if ex == code {
				return
			}
		}
		report.StructuralErrors = append(report.StructuralErrors, code)
	}

	type bindingKey struct {
		sourceKind string
		subjectID  string
		evidenceID string
	}
	keyIndex := make(map[bindingKey]int)
	findings := make([]HostAuthoritativeFinding, 0, rawCount)

	for recIdx, rec := range receipts {
		if len(rec.AuthoritativeVerdicts) == 0 {
			continue
		}
		diskFresh, diskStaleReason := checkReceiptBoundEvidenceFreshness(rec)
		mutatedAfter := false
		for laterIdx := recIdx + 1; laterIdx < len(receipts); laterIdx++ {
			if isWorkspaceSourceMutationAfterVerdict(rec, receipts[laterIdx]) {
				mutatedAfter = true
				break
			}
		}

		for vIdx, v := range rec.AuthoritativeVerdicts {
			subjectID := strings.TrimSpace(v.SubjectID)
			evidenceID := strings.TrimSpace(v.EvidenceID)
			sourceKind := strings.TrimSpace(v.SourceKind)
			verdictKind := strings.TrimSpace(v.HostVerdictKind)
			verdictLabel := strings.TrimSpace(v.HostVerdictLabel)
			proposed := strings.TrimSpace(v.ProposedStatusLabel)
			callID := strings.TrimSpace(rec.CallID)
			opID := strings.TrimSpace(rec.OperationID)
			if opID == "" && rec.Operation != nil {
				opID = strings.TrimSpace(rec.Operation.OperationID)
			}
			resultSHA := ""
			if rec.Metadata != nil {
				resultSHA = strings.TrimSpace(rec.Metadata["result_sha256"])
			}

			// Deterministic missing/broken authoritative verdict checks.
			if !rec.Success || !rec.Verified {
				report.HasMissingVerdict = true
				addStructuralErr(fmt.Sprintf("UNVERIFIED_OR_FAILED_VERDICT_RECEIPT(call=%s,idx=%d)", callID, vIdx))
			}
			if callID == "" {
				report.HasMissingVerdict = true
				addStructuralErr(fmt.Sprintf("MISSING_RECEIPT_CALL_ID(idx=%d)", vIdx))
			}
			if !isCanonicalHostVerdictKind(verdictKind) {
				report.HasMissingVerdict = true
				addStructuralErr(fmt.Sprintf("MISSING_OR_INVALID_HOST_VERDICT_KIND(subject=%s,kind=%q)", subjectID, verdictKind))
			}
			if verdictLabel == "" {
				report.HasMissingVerdict = true
				addStructuralErr(fmt.Sprintf("MISSING_HOST_VERDICT_LABEL(subject=%s)", subjectID))
			}
			if subjectID == "" && evidenceID == "" {
				report.HasMissingVerdict = true
				addStructuralErr(fmt.Sprintf("MISSING_SUBJECT_AND_EVIDENCE_ID(call=%s)", callID))
			}
			if subjectID == "" {
				subjectID = evidenceID
			}
			if verdictKind != capabilities.VerdictKindUnverified && evidenceID == "" {
				report.HasMissingVerdict = true
				addStructuralErr(fmt.Sprintf("MISSING_EVIDENCE_ID_BINDING(subject=%s,verdict=%s)", subjectID, verdictLabel))
			}

			stale := false
			staleReason := ""
			if !diskFresh {
				stale = true
				staleReason = diskStaleReason
			} else if mutatedAfter {
				stale = true
				staleReason = "WORKSPACE_MUTATED_AFTER_VERDICT"
			}

			finding := HostAuthoritativeFinding{
				SubjectID:              subjectID,
				EvidenceID:             evidenceID,
				SourceKind:             sourceKind,
				ReceiptCallID:          callID,
				ReceiptOperationID:     opID,
				ReceiptCanonicalTool:   rec.CanonicalID,
				ReceiptVerified:        rec.Success && rec.Verified,
				ReceiptResultSHA256:    resultSHA,
				HostVerdictKind:        verdictKind,
				HostVerdictLabel:       verdictLabel,
				ProposedStatusLabel:    proposed,
				StatusDiverges:         v.StatusDiverges,
				StatisticalLimitations: strings.TrimSpace(v.Reason),
				Metrics:                buildMetricRows(v.Tradeoffs),
				Stale:                  stale,
				StaleReason:            staleReason,
			}

			// Deduplicate only identical (SourceKind, SubjectID, EvidenceID) updates;
			// distinct experiments (different EvidenceIDs) ALWAYS remain separate findings!
			bk := bindingKey{
				sourceKind: strings.ToLower(sourceKind),
				subjectID:  strings.ToLower(subjectID),
				evidenceID: strings.ToLower(evidenceID),
			}
			if prevIdx, exists := keyIndex[bk]; exists && (bk.subjectID != "" || bk.evidenceID != "") {
				findings[prevIdx].SupersededByCallID = callID
				findings[prevIdx] = finding
			} else {
				keyIndex[bk] = len(findings)
				findings = append(findings, finding)
			}
		}
	}

	distinctKinds := make(map[string]struct{})
	for _, f := range findings {
		if f.Stale {
			report.HasStaleEvidence = true
			report.StaleFindingCount++
		} else if f.ReceiptVerified && isCanonicalHostVerdictKind(f.HostVerdictKind) && f.HostVerdictLabel != "" {
			report.FreshFindingCount++
		}
		if isCanonicalHostVerdictKind(f.HostVerdictKind) && f.HostVerdictKind != capabilities.VerdictKindUnverified {
			distinctKinds[f.HostVerdictKind] = struct{}{}
		}
	}
	if len(distinctKinds) > 1 {
		report.HasMixedVerdicts = true
	}
	if report.HasStaleEvidence && report.FreshFindingCount == 0 {
		addStructuralErr("ALL_AUTHORITATIVE_EVIDENCE_STALE")
	}

	report.Findings = findings
	report.RenderedVerifiedSection = renderHostVerifiedSection(report)
	report.ComposedFinalAnswer = composeHostGroundedAnswer(report)
	return report
}

func localizedVerdictSemantics(kind, lang string) string {
	if lang == HostReportLangVietnamese {
		switch kind {
		case capabilities.VerdictKindVerifiedImproved:
			return "Cải thiện đã được host xác minh"
		case capabilities.VerdictKindVerifiedRegressed:
			return "Suy giảm / bị bác bỏ đã được host xác minh"
		case capabilities.VerdictKindVerifiedEquivalent:
			return "Tương đương (không phải BETTER và không phải REFUTED)"
		case capabilities.VerdictKindInconclusive:
			return "Chưa đủ kết luận — KHÔNG phải BETTER/SUPPORTED và KHÔNG phải REFUTED/WORSE"
		case capabilities.VerdictKindUnverified:
			return "Chưa được host xác minh (thiếu ràng buộc bằng chứng)"
		default:
			return "THIẾU PHÁN QUYẾT HỢP LỆ TỪ HOST"
		}
	}
	switch kind {
	case capabilities.VerdictKindVerifiedImproved:
		return "Host-verified improvement / support"
	case capabilities.VerdictKindVerifiedRegressed:
		return "Host-verified regression / refutation"
	case capabilities.VerdictKindVerifiedEquivalent:
		return "Host-verified equivalent (neither BETTER nor REFUTED)"
	case capabilities.VerdictKindInconclusive:
		return "Inconclusive — neither BETTER/SUPPORTED nor REFUTED/WORSE"
	case capabilities.VerdictKindUnverified:
		return "Unverified by host (missing bound evidence)"
	default:
		return "MISSING VALID HOST VERDICT"
	}
}

func renderHostVerifiedSection(r *HostAuthoritativeReport) string {
	isVI := r.Language == HostReportLangVietnamese
	var sb strings.Builder

	if isVI {
		sb.WriteString("## Báo cáo Chính thức do Host Kết xuất (Kết quả Đã Xác minh)\n")
		sb.WriteString("> **Thẩm quyền dữ liệu**: Phần này do host tự kết xuất trực tiếp từ biên nhận thực thi đã xác minh (`ExecutionReceipt`). Mô hình AI không thể quyết định, chỉnh sửa hay bịa đặt phán quyết và số liệu chính thức. Mọi kết luận hoặc con số khác biệt trong phần Nhận định AI chưa xác minh bên dưới đều không có giá trị chính thức.\n")
		if r.HasMixedVerdicts {
			sb.WriteString("> **Cảnh báo kết quả trái chiều (`MIXED_VERDICTS`)**: Có nhiều phán quyết trái chiều giữa các thí nghiệm/đối tượng; mỗi kết luận gắn với `SubjectID`, `EvidenceID` và `Receipt` riêng biệt bên dưới đứng độc lập và không ghi đè lẫn nhau.\n")
		}
		if r.HasStaleEvidence {
			sb.WriteString("> **Cảnh báo bằng chứng lỗi thời (`STALE_EVIDENCE`)**: Có ít nhất một kết luận đã lỗi thời sau thay đổi tệp tin/workspace và không được coi là bằng chứng mới hợp lệ.\n")
		}
		if r.HasMissingVerdict {
			sb.WriteString("> **Cảnh báo thiếu phán quyết (`MISSING_VERDICT`)**: Phát hiện bản ghi thiếu phán quyết hợp lệ hoặc thiếu ràng buộc biên nhận từ host.\n")
		}
	} else {
		sb.WriteString("## Host-Rendered Authoritative Report (Verified Findings)\n")
		sb.WriteString("> **Data Authority Notice**: Rendered exclusively by the host from verified execution receipts (`ExecutionReceipt`). The AI model cannot decide, modify, or fabricate official verdicts or metrics. Any conflicting claim or number in the Unverified AI Interpretation section below is non-authoritative.\n")
		if r.HasMixedVerdicts {
			sb.WriteString("> **Mixed Verdicts Notice (`MIXED_VERDICTS`)**: Multiple authoritative findings disagree across subjects/experiments; each bound finding below (`SubjectID`, `EvidenceID`, `Receipt`) stands independently and no single result overrides another.\n")
		}
		if r.HasStaleEvidence {
			sb.WriteString("> **Stale Evidence Notice (`STALE_EVIDENCE`)**: One or more authoritative findings are stale after workspace or artifact changes and cannot be treated as fresh verified proof.\n")
		}
		if r.HasMissingVerdict {
			sb.WriteString("> **Missing Verdict Notice (`MISSING_VERDICT`)**: One or more records lacked a valid host verdict or verified receipt binding.\n")
		}
	}

	for i, f := range r.Findings {
		sb.WriteString("\n")
		evDisplay := f.EvidenceID
		if evDisplay == "" {
			evDisplay = "(none)"
		}
		freshLabel := "FRESH"
		if f.Stale {
			freshLabel = "STALE:" + f.StaleReason
		}
		receiptRef := f.ReceiptCallID
		if f.ReceiptOperationID != "" {
			receiptRef = fmt.Sprintf("%s / op=%s", f.ReceiptCallID, f.ReceiptOperationID)
		}
		if isVI {
			sb.WriteString(fmt.Sprintf("### %d. `SubjectID`: `%s` | `EvidenceID`: `%s` | `Receipt`: `%s` (`verified=%v`, `freshness=%s`)\n",
				i+1, f.SubjectID, evDisplay, receiptRef, f.ReceiptVerified, freshLabel))
			sb.WriteString(fmt.Sprintf("- **Phán quyết chính thức từ Host**: `%s` (`%s` — %s)\n",
				f.HostVerdictLabel, f.HostVerdictKind, localizedVerdictSemantics(f.HostVerdictKind, r.Language)))
			if f.ProposedStatusLabel != "" {
				if f.StatusDiverges {
					sb.WriteString(fmt.Sprintf("- **Tách bạch trạng thái**: `ModelProposedStatus=%s` (chỉ là đề xuất của AI, **không** có giá trị chính thức) != `HostVerifiedStatus=%s` (chính thức từ Host)\n",
						f.ProposedStatusLabel, f.HostVerdictLabel))
				} else {
					sb.WriteString(fmt.Sprintf("- **Tách bạch trạng thái**: `ModelProposedStatus=%s` | `HostVerifiedStatus=%s` (chính thức từ Host)\n",
						f.ProposedStatusLabel, f.HostVerdictLabel))
				}
			}
			if f.StatisticalLimitations != "" {
				sb.WriteString(fmt.Sprintf("- **Giới hạn thống kê / Lý do từ Host**: %s\n", f.StatisticalLimitations))
			}
			for _, m := range f.Metrics {
				sb.WriteString(fmt.Sprintf("- **Số liệu thực đo từ Host (`%s` so với `%s`)**:\n", m.Subject, m.BaselineLabel))
				if m.LatencyBaselineNs > 0 && m.LatencyCandidateNs > 0 {
					statTag := "**CHƯA được xác minh thống kê** (chỉ là độ chênh quan sát thô)"
					if m.StatisticallyVerified {
						statTag = "**ĐÃ được xác minh thống kê**"
					}
					sb.WriteString(fmt.Sprintf("  - Độ trễ (`latency`): `%s ns/op` -> `%s ns/op` (tỷ lệ tốc độ quan sát: `%.2fx`; %s)\n",
						formatFloatWithCommas(m.LatencyBaselineNs), formatFloatWithCommas(m.LatencyCandidateNs), m.ObservedSpeedupX, statTag))
				}
				if m.BytesPerOpBaseline > 0 || m.BytesPerOpCandidate > 0 {
					dir := "tương đương"
					if m.BytesPerOpCandidate > m.BytesPerOpBaseline {
						dir = "đánh đổi: tăng bộ nhớ"
					} else if m.BytesPerOpCandidate < m.BytesPerOpBaseline {
						dir = "giảm bộ nhớ"
					}
					sb.WriteString(fmt.Sprintf("  - Bộ nhớ (`bytes/op`): `%s bytes/op` -> `%s bytes/op` (`%.2fx`, %s)\n",
						formatIntWithCommas(m.BytesPerOpBaseline), formatIntWithCommas(m.BytesPerOpCandidate), m.BytesPerOpRatio, dir))
				}
				if m.AllocsPerOpBaseline > 0 || m.AllocsPerOpCandidate > 0 {
					dir := "tương đương"
					if m.AllocsPerOpCandidate > m.AllocsPerOpBaseline {
						dir = "đánh đổi: tăng số lần cấp phát"
					} else if m.AllocsPerOpCandidate < m.AllocsPerOpBaseline {
						dir = "giảm số lần cấp phát"
					}
					sb.WriteString(fmt.Sprintf("  - Cấp phát (`allocs/op`): `%s allocs/op` -> `%s allocs/op` (`%.2fx`, %s)\n",
						formatIntWithCommas(m.AllocsPerOpBaseline), formatIntWithCommas(m.AllocsPerOpCandidate), m.AllocsPerOpRatio, dir))
				}
				if m.BaselineCV > 0 || m.CandidateCV > 0 {
					sb.WriteString(fmt.Sprintf("  - Hệ số biến thiên (`CV`): baseline `%.2f`, ứng viên `%.2f`\n", m.BaselineCV, m.CandidateCV))
				}
			}
		} else {
			sb.WriteString(fmt.Sprintf("### %d. `SubjectID`: `%s` | `EvidenceID`: `%s` | `Receipt`: `%s` (`verified=%v`, `freshness=%s`)\n",
				i+1, f.SubjectID, evDisplay, receiptRef, f.ReceiptVerified, freshLabel))
			sb.WriteString(fmt.Sprintf("- **Authoritative Host Verdict**: `%s` (`%s` — %s)\n",
				f.HostVerdictLabel, f.HostVerdictKind, localizedVerdictSemantics(f.HostVerdictKind, r.Language)))
			if f.ProposedStatusLabel != "" {
				if f.StatusDiverges {
					sb.WriteString(fmt.Sprintf("- **Status Separation**: `ModelProposedStatus=%s` (AI proposal only, **non-authoritative**) != `HostVerifiedStatus=%s` (authoritative host status)\n",
						f.ProposedStatusLabel, f.HostVerdictLabel))
				} else {
					sb.WriteString(fmt.Sprintf("- **Status Separation**: `ModelProposedStatus=%s` | `HostVerifiedStatus=%s` (authoritative host status)\n",
						f.ProposedStatusLabel, f.HostVerdictLabel))
				}
			}
			if f.StatisticalLimitations != "" {
				sb.WriteString(fmt.Sprintf("- **Statistical Limitations / Host Rationale**: %s\n", f.StatisticalLimitations))
			}
			for _, m := range f.Metrics {
				sb.WriteString(fmt.Sprintf("- **Host-Measured Metrics (`%s` vs `%s`)**:\n", m.Subject, m.BaselineLabel))
				if m.LatencyBaselineNs > 0 && m.LatencyCandidateNs > 0 {
					statTag := "**NOT statistically verified** (raw observed ratio only)"
					if m.StatisticallyVerified {
						statTag = "**statistically verified improvement**"
					}
					sb.WriteString(fmt.Sprintf("  - Latency: `%s ns/op` -> `%s ns/op` (observed speedup: `%.2fx`; %s)\n",
						formatFloatWithCommas(m.LatencyBaselineNs), formatFloatWithCommas(m.LatencyCandidateNs), m.ObservedSpeedupX, statTag))
				}
				if m.BytesPerOpBaseline > 0 || m.BytesPerOpCandidate > 0 {
					dir := "unchanged"
					if m.BytesPerOpCandidate > m.BytesPerOpBaseline {
						dir = "trade-off: higher memory"
					} else if m.BytesPerOpCandidate < m.BytesPerOpBaseline {
						dir = "lower memory"
					}
					sb.WriteString(fmt.Sprintf("  - Memory (`bytes/op`): `%s bytes/op` -> `%s bytes/op` (`%.2fx`, %s)\n",
						formatIntWithCommas(m.BytesPerOpBaseline), formatIntWithCommas(m.BytesPerOpCandidate), m.BytesPerOpRatio, dir))
				}
				if m.AllocsPerOpBaseline > 0 || m.AllocsPerOpCandidate > 0 {
					dir := "unchanged"
					if m.AllocsPerOpCandidate > m.AllocsPerOpBaseline {
						dir = "trade-off: higher allocations"
					} else if m.AllocsPerOpCandidate < m.AllocsPerOpBaseline {
						dir = "lower allocations"
					}
					sb.WriteString(fmt.Sprintf("  - Allocations (`allocs/op`): `%s allocs/op` -> `%s allocs/op` (`%.2fx`, %s)\n",
						formatIntWithCommas(m.AllocsPerOpBaseline), formatIntWithCommas(m.AllocsPerOpCandidate), m.AllocsPerOpRatio, dir))
				}
				if m.BaselineCV > 0 || m.CandidateCV > 0 {
					sb.WriteString(fmt.Sprintf("  - Variability (`CV`): baseline `%.2f`, candidate `%.2f`\n", m.BaselineCV, m.CandidateCV))
				}
			}
		}
	}

	return strings.TrimSpace(sb.String())
}

func composeHostGroundedAnswer(r *HostAuthoritativeReport) string {
	var sb strings.Builder
	sb.WriteString(r.RenderedVerifiedSection)
	aiText := strings.TrimSpace(r.UnverifiedAIInterpretation)
	if aiText == "" {
		return sb.String()
	}
	sb.WriteString("\n\n---\n\n")
	if r.Language == HostReportLangVietnamese {
		sb.WriteString("## Nhận định AI chưa xác minh (Không có giá trị chính thức)\n")
		sb.WriteString("> **Lưu ý**: Nội dung dưới đây là bình luận tự do của mô hình AI và **không** được host xác minh tính đúng đắn ngữ nghĩa (không coi regex là bảo đảm ngữ nghĩa). Phán quyết và số liệu chính thức duy nhất nằm ở phần Báo cáo Chính thức do Host Kết xuất ở trên.\n\n")
	} else {
		sb.WriteString("## Unverified AI Interpretation (Non-Authoritative)\n")
		sb.WriteString("> **Notice**: The text below is free-form AI commentary and is **not** host-verified for semantic correctness (no regex semantic guarantee). Official verdicts and metrics are exclusively those in the Host-Rendered Authoritative Report above.\n\n")
	}
	sb.WriteString(aiText)
	return sb.String()
}

// HostStructuredEvidenceRecord is one deduplicated, host-verified structured item
// observed directly in a verified tool receipt (e.g., fetch_web_request JSON response).
type HostStructuredEvidenceRecord struct {
	Identity      string `json:"identity,omitempty"`
	URL           string `json:"url,omitempty"`
	ResourceType  string `json:"resource_type,omitempty"`
	CreatedAt     string `json:"created_at,omitempty"`
	UpdatedAt     string `json:"updated_at,omitempty"`
	PublishedAt   string `json:"published_at,omitempty"`
	Description   string `json:"description,omitempty"`
	SourceURL     string `json:"source_url,omitempty"`
	ReceiptCallID string `json:"receipt_call_id,omitempty"`
	CanonicalTool string `json:"canonical_tool,omitempty"`
}

// HostStructuredEvidenceLedger aggregates host-observed structured retrieval receipts
// across a run without relying on regex validation over natural-language prose.
type HostStructuredEvidenceLedger struct {
	HostObserved               bool                           `json:"hostObserved"`
	SearchRequestedCount       int                            `json:"searchRequestedCount,omitempty"`
	SearchRetrievedCount       int                            `json:"searchRetrievedCount,omitempty"`
	SearchVerifiedMatchedCount int                            `json:"searchVerifiedMatchedCount,omitempty"`
	SearchUnverifiedCount      int                            `json:"searchUnverifiedCount,omitempty"`
	SearchTimeRange            string                         `json:"searchTimeRange,omitempty"`
	FetchCalls                 int                            `json:"fetchCalls,omitempty"`
	FetchTruncatedCalls        int                            `json:"fetchTruncatedCalls,omitempty"`
	FetchItemsReceivedTotal    int                            `json:"fetchItemsReceivedTotal,omitempty"`
	FetchItemsDeliveredTotal   int                            `json:"fetchItemsDeliveredTotal,omitempty"`
	NextOffsetHint             int                            `json:"nextOffsetHint,omitempty"`
	LastTruncatedFetchURL      string                         `json:"lastTruncatedFetchUrl,omitempty"`
	AnyTruncatedShortfall      bool                           `json:"anyTruncatedShortfall,omitempty"`
	UniqueVerifiedRecords      int                            `json:"uniqueVerifiedRecords"`
	Records                    []HostStructuredEvidenceRecord `json:"records,omitempty"`
}

// BuildHostStructuredEvidenceLedger deterministically aggregates host-verified structured
// retrieval metadata from ExecutionReceipts (zero regex over AI prose).
func BuildHostStructuredEvidenceLedger(receipts []ExecutionReceipt) *HostStructuredEvidenceLedger {
	ledger := &HostStructuredEvidenceLedger{}
	seen := make(map[string]bool)
	hasAny := false

	for _, rec := range receipts {
		if !rec.Success || !rec.Verified || rec.Metadata == nil {
			continue
		}
		if rec.Metadata["search_evidence_present"] == "true" {
			hasAny = true
			var req, ret, ver, unver int
			_, _ = fmt.Sscanf(rec.Metadata["search_requested_count"], "%d", &req)
			_, _ = fmt.Sscanf(rec.Metadata["search_retrieved_count"], "%d", &ret)
			_, _ = fmt.Sscanf(rec.Metadata["search_verified_matched_count"], "%d", &ver)
			_, _ = fmt.Sscanf(rec.Metadata["search_unverified_count"], "%d", &unver)
			if req > ledger.SearchRequestedCount {
				ledger.SearchRequestedCount = req
			}
			ledger.SearchRetrievedCount += ret
			ledger.SearchVerifiedMatchedCount += ver
			ledger.SearchUnverifiedCount += unver
			if tr := strings.TrimSpace(rec.Metadata["search_time_range"]); tr != "" && tr != "any" {
				ledger.SearchTimeRange = tr
			}
		}
		if rec.Metadata["fetch_evidence_present"] == "true" {
			hasAny = true
			ledger.FetchCalls++
			var rcv, dlv, nextOff int
			_, _ = fmt.Sscanf(rec.Metadata["fetch_items_received"], "%d", &rcv)
			_, _ = fmt.Sscanf(rec.Metadata["fetch_items_delivered"], "%d", &dlv)
			_, _ = fmt.Sscanf(rec.Metadata["fetch_next_offset"], "%d", &nextOff)
			ledger.FetchItemsReceivedTotal += rcv
			ledger.FetchItemsDeliveredTotal += dlv
			isTrunc := rec.Metadata["fetch_truncated"] == "true"
			if isTrunc {
				ledger.FetchTruncatedCalls++
				if dlv < rcv {
					ledger.AnyTruncatedShortfall = true
					ledger.NextOffsetHint = nextOff
					ledger.LastTruncatedFetchURL = rec.Metadata["fetch_final_url"]
				}
			}
			if rawRecs := strings.TrimSpace(rec.Metadata["fetch_extracted_records_json"]); rawRecs != "" {
				var parsed []HostStructuredEvidenceRecord
				if json.Unmarshal([]byte(rawRecs), &parsed) == nil {
					for _, item := range parsed {
						key := strings.ToLower(strings.TrimSpace(item.URL))
						if key == "" {
							key = strings.ToLower(strings.TrimSpace(item.Identity))
						}
						if key == "" || seen[key] {
							continue
						}
						seen[key] = true
						item.SourceURL = rec.Metadata["fetch_final_url"]
						item.ReceiptCallID = rec.CallID
						item.CanonicalTool = rec.CanonicalID
						ledger.Records = append(ledger.Records, item)
					}
				}
			}
		}
	}

	if !hasAny {
		return nil
	}
	ledger.HostObserved = true
	ledger.UniqueVerifiedRecords = len(ledger.Records)
	// Clear truncated shortfall only if caller explicitly requested a count and unique verified records already met or exceeded it.
	if ledger.AnyTruncatedShortfall && ledger.SearchRequestedCount > 0 && ledger.UniqueVerifiedRecords >= ledger.SearchRequestedCount {
		ledger.AnyTruncatedShortfall = false
	}
	return ledger
}

// NeedsHostEvidenceDisclosure returns true when host receipts show truncation shortfall or
// verified structured records are strictly below the requested count.
func (l *HostStructuredEvidenceLedger) NeedsHostEvidenceDisclosure() bool {
	if l == nil || !l.HostObserved {
		return false
	}
	if l.AnyTruncatedShortfall {
		return true
	}
	if l.SearchRequestedCount > 0 {
		verifiedTotal := l.UniqueVerifiedRecords
		if l.SearchVerifiedMatchedCount > verifiedTotal {
			verifiedTotal = l.SearchVerifiedMatchedCount
		}
		if verifiedTotal < l.SearchRequestedCount {
			return true
		}
	}
	return false
}

// RenderHostStructuredEvidenceDisclosure renders a concise, host-verified provenance summary
// (without regex prose checking) when tool outputs were truncated or delivered fewer verified
// structured items than requested, preventing silent hallucination of missing records.
func RenderHostStructuredEvidenceDisclosure(l *HostStructuredEvidenceLedger, userGoal, aiAnswer string) string {
	if l == nil || !l.NeedsHostEvidenceDisclosure() {
		return ""
	}
	lang := detectHostReportLanguage(userGoal, aiAnswer)
	isVI := lang == HostReportLangVietnamese
	var sb strings.Builder
	if isVI {
		sb.WriteString("\n\n---\n**Ghi nhận bằng chứng thực tế từ Host (Chống suy diễn thiếu dữ liệu)**\n")
		if l.SearchRequestedCount > 0 {
			sb.WriteString(fmt.Sprintf("- Số mục yêu cầu: `%d` | Bản ghi có cấu trúc đã xác minh duy nhất từ công cụ: `%d` (từ `search_web` xác minh thời gian: `%d`, chưa xác minh thời gian: `%d`).\n",
				l.SearchRequestedCount, l.UniqueVerifiedRecords, l.SearchVerifiedMatchedCount, l.SearchUnverifiedCount))
		} else {
			sb.WriteString(fmt.Sprintf("- Bản ghi có cấu trúc đã xác minh duy nhất từ công cụ: `%d` (đã nhận `%d`, đã chuyển giao `%d`).\n",
				l.UniqueVerifiedRecords, l.FetchItemsReceivedTotal, l.FetchItemsDeliveredTotal))
		}
		if l.AnyTruncatedShortfall {
			sb.WriteString(fmt.Sprintf("- **Cảnh báo cắt bớt dữ liệu (`PARTIAL_TRUNCATED`)**: Phản hồi công cụ đã bị cắt bớt (`truncated=true`, `next_offset=%d`). Các mục ngoài danh sách dưới đây **chưa** được host xác minh.\n", l.NextOffsetHint))
		}
		if len(l.Records) > 0 {
			sb.WriteString("- **Danh sách bản ghi đã được Host xác minh từ dữ liệu công cụ**:\n")
		}
	} else {
		sb.WriteString("\n\n---\n**Host-Verified Tool Evidence Ledger (Anti-Fabrication Notice)**\n")
		if l.SearchRequestedCount > 0 {
			sb.WriteString(fmt.Sprintf("- Requested count: `%d` | Unique structured records verified from tools: `%d` (`search_web` time-verified: `%d`, unverified timestamps: `%d`).\n",
				l.SearchRequestedCount, l.UniqueVerifiedRecords, l.SearchVerifiedMatchedCount, l.SearchUnverifiedCount))
		} else {
			sb.WriteString(fmt.Sprintf("- Unique structured records verified from tools: `%d` (received `%d`, delivered `%d`).\n",
				l.UniqueVerifiedRecords, l.FetchItemsReceivedTotal, l.FetchItemsDeliveredTotal))
		}
		if l.AnyTruncatedShortfall {
			sb.WriteString(fmt.Sprintf("- **Truncation Notice (`PARTIAL_TRUNCATED`)**: A tool payload was truncated (`truncated=true`, `next_offset=%d`). Any items outside the verified list below are **unverified** by the host.\n", l.NextOffsetHint))
		}
		if len(l.Records) > 0 {
			sb.WriteString("- **Host-Verified Structured Records**:\n")
		}
	}
	limit := len(l.Records)
	if limit > 25 {
		limit = 25
	}
	for i := 0; i < limit; i++ {
		r := l.Records[i]
		ts := r.CreatedAt
		if ts == "" {
			ts = r.PublishedAt
		}
		if ts == "" {
			ts = r.UpdatedAt
		}
		if ts == "" {
			ts = "timestamp_unknown"
		}
		label := r.Identity
		if label == "" {
			label = r.URL
		}
		if r.URL != "" {
			sb.WriteString(fmt.Sprintf("  %d. `%s` — %s (`time=%s`)\n", i+1, label, r.URL, ts))
		} else {
			sb.WriteString(fmt.Sprintf("  %d. `%s` (`time=%s`)\n", i+1, label, ts))
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}
