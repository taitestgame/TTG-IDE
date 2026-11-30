package agent

import (
	"fmt"
	"math"
	"regexp"
	"strings"

	"ttgide/internal/capabilities"
)

// EvidenceGroundingResult reports whether a draft or final user-facing answer
// is consistent with all authoritative host verdicts recorded in ExecutionReceipts.
type EvidenceGroundingResult struct {
	OK                 bool                                        `json:"ok"`
	Violations         []string                                    `json:"violations,omitempty"`
	AuthoritativeCount int                                         `json:"authoritativeCount"`
	Verdicts           []capabilities.AuthoritativeVerdictEvidence `json:"verdicts,omitempty"`
}

// CollectAuthoritativeVerdicts extracts the latest host-authoritative verdicts
// from verified ExecutionReceipts, deduplicating by (SourceKind, SubjectID) so
// updated host statuses supersede earlier provisional statuses.
func CollectAuthoritativeVerdicts(receipts []ExecutionReceipt) []capabilities.AuthoritativeVerdictEvidence {
	type key struct {
		sourceKind string
		subjectID  string
	}
	order := make([]key, 0)
	latest := make(map[key]capabilities.AuthoritativeVerdictEvidence)
	anon := make([]capabilities.AuthoritativeVerdictEvidence, 0)

	for _, rec := range receipts {
		if !rec.Success || len(rec.AuthoritativeVerdicts) == 0 {
			continue
		}
		for _, v := range rec.AuthoritativeVerdicts {
			if strings.TrimSpace(v.HostVerdictKind) == "" && strings.TrimSpace(v.HostVerdictLabel) == "" {
				continue
			}
			sk := strings.ToLower(strings.TrimSpace(v.SourceKind))
			sid := strings.ToLower(strings.TrimSpace(v.SubjectID))
			if sid == "" {
				sid = strings.ToLower(strings.TrimSpace(v.EvidenceID))
			}
			if sk == "" && sid == "" {
				anon = append(anon, v)
				continue
			}
			k := key{sourceKind: sk, subjectID: sid}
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

var (
	reNumericPerfCitation = regexp.MustCompile(`(?i)(\b\d[\d,\.]*\s*(ns/op|ns|ms|µs|us)\b|\b\d[\d,\.]*\s*x\s*(faster|slower|speedup)\b|\bspeedup\b|\bmedian\b|\b\d[\d,\.]*%\s*(faster|slower|reduction|improvement)\b)`)
	reSpeedupMention      = regexp.MustCompile(`(?i)(\bspeedup\b|\bfaster\b|\blatency reduction\b|\bperformance (gain|gains|improvement|optimization)\b|\boptimizes\b|\bimproved latency\b)`)
	reLatencyMetric       = regexp.MustCompile(`(?i)(\bns/op\b|\bns\b|\bms\b|\bµs\b|\blatency\b|\bexecution time\b|\bmedian\b|\bspeedup\b|\bfaster\b|\bslower\b)`)
	reBytesMetric         = regexp.MustCompile(`(?i)(\bbytes/op\b|\bbytes per op\b|\bb/op\b|\bbytes\b|\bmemory\b|\bheap\b)`)
	reAllocsMetric        = regexp.MustCompile(`(?i)(\ballocs/op\b|\ballocations/op\b|\ballocs per op\b|\ballocations per op\b|\ballocs\b|\ballocations?\b)`)
	reTradeoffAck         = regexp.MustCompile(`(?i)(trade[\s-]?off|higher|increas(e|ed|es|ing)|more\s+(memory|bytes|alloc)|overhead|regress(ed|ion)?|cost|worse|extra\s+(memory|bytes|alloc)|grew|rose|up\s+from|\d[\d\.]*\s*x\s*(higher|more))`)
	reObservedQualifier   = regexp.MustCompile(`(?i)(\bobserved\b|\braw\b|\bsample\b|\bunverified\b|not\s+(yet\s+)?statistically\s+(verified|confirmed|significant|proven)|statistically\s+unverified|not\s+a\s+statistically\s+verified|cannot\s+be\s+claimed\s+as\s+(statistically\s+)?verified|inconclusive|high\s+(variance|cv|coefficient\s+of\s+variation))`)
	reProposedQualifier   = regexp.MustCompile(`(?i)(model[\s-]?proposed|modelproposedstatus|proposed\s+status|caller[\s-]?proposed|requested\s+status|initially\s+proposed|model\s+proposed|proposed\s+as)`)
	reNegatedPositive     = regexp.MustCompile(`(?i)\b(not|never|neither|no|cannot|can't|did not|was not|is not|isn't|aren't|remains|rather than|instead of|vs\.?|versus|rejected|overridden)\b`)
	reClaimVerifiedBetter = regexp.MustCompile(`(?i)(statistically\s+(verified|confirmed|proven|significant)\s+(improvement|speedup|gain|better)|officially\s+supported|decision\s*winner\s*[:*` + "`" + `\s]+[a-z0-9_]+|oracle\s*(decision\s*)?winner\s*[:*` + "`" + `\s]+[a-z0-9_]+|absolute\s+performance\s+(and\s+\w+\s+)?(is|are)\s+(fully\s+)?verified|verified\s+improvement|confirmed\s+improvement|proves\s+that\s+.*(faster|better|optimiz))`)
	reClaimBetterVerdict  = regexp.MustCompile(`(?i)((oracle|host|decision|final)\s*(outcome|verdict|status|result)\s*[:*` + "`" + `\s]+(better|supported|verified_improved)\b|\bis\s+better\b|\bverdict\s+is\s+better\b)`)
	reClaimRefutedVerdict = regexp.MustCompile(`(?i)((oracle|host|decision|final|hypothesis)?\s*(outcome|verdict|status|result)\s*[:*` + "`" + `\s]+(refuted|worse|verified_regressed)\b|\b(is|was|officially|therefore|thus|means|implies|treated\s+as)\s+(refuted|worse)\b)`)
	reStatusClaimPrefix   = regexp.MustCompile(`(?i)(status|verdict|conclusion|outcome)\s*[:*` + "`" + `\s]+(updated\s+to\s+|is\s+|set\s+to\s+)?`)
)

// splitReportClauses splits a markdown/prose report into line/sentence segments so
// negation and framing checks operate on local clauses rather than distant paragraphs.
func splitReportClauses(text string) []string {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	var clauses []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Split long prose lines on sentence boundaries while keeping decimal numbers intact.
		parts := strings.Split(line, ". ")
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p != "" {
				clauses = append(clauses, p)
			}
		}
	}
	return clauses
}

func containsCaseInsensitiveToken(text, token string) bool {
	tok := strings.TrimSpace(token)
	if tok == "" {
		return true
	}
	return strings.Contains(strings.ToLower(text), strings.ToLower(tok))
}

func containsWordCaseInsensitive(text, word string) bool {
	w := strings.TrimSpace(word)
	if w == "" {
		return false
	}
	pat := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(w) + `\b`)
	return pat.MatchString(text)
}

func clauseNegatesMatch(clause string, matchStart int) bool {
	prefixStart := matchStart - 48
	if prefixStart < 0 {
		prefixStart = 0
	}
	prefix := clause[prefixStart:matchStart]
	return reNegatedPositive.MatchString(prefix)
}

func hasUnnegatedRegex(clauses []string, re *regexp.Regexp) (bool, string) {
	for _, c := range clauses {
		loc := re.FindStringIndex(c)
		if loc == nil {
			continue
		}
		if clauseNegatesMatch(c, loc[0]) {
			continue
		}
		return true, c
	}
	return false, ""
}

// ValidateFinalReportAgainstAuthoritativeEvidence verifies that a user-facing final
// answer obeys all generalized evidence-grounded reporting invariants:
//  1. Never contradicts authoritative host verdicts or omits inconclusive/negative/unverified host labels.
//  2. Separates proposed status (e.g. modelProposedStatus) from authoritative host status (e.g. HostVerifiedStatus).
//  3. Distinguishes raw observed speedup from statistically verified improvement.
//  4. Treats INCONCLUSIVE / NO_DECISION as neither BETTER nor REFUTED.
//  5. Reports latency, bytes/op, and allocations/op trade-offs when measured trade-off data is present.
func ValidateFinalReportAgainstAuthoritativeEvidence(finalAnswer string, receipts []ExecutionReceipt) EvidenceGroundingResult {
	verdicts := CollectAuthoritativeVerdicts(receipts)
	if len(verdicts) == 0 {
		return EvidenceGroundingResult{OK: true}
	}

	res := EvidenceGroundingResult{
		OK:                 true,
		AuthoritativeCount: len(verdicts),
		Verdicts:           verdicts,
	}
	addViolation := func(code, detail string) {
		res.OK = false
		msg := code
		if strings.TrimSpace(detail) != "" {
			msg = code + ":" + detail
		}
		for _, existing := range res.Violations {
			if existing == msg {
				return
			}
		}
		res.Violations = append(res.Violations, msg)
	}

	clauses := splitReportClauses(finalAnswer)
	lowerAnswer := strings.ToLower(finalAnswer)

	hasVerifiedImproved := false
	hasVerifiedRegressed := false
	hasInconclusive := false
	hasEquivalent := false
	hasUnverified := false

	for _, v := range verdicts {
		switch v.HostVerdictKind {
		case capabilities.VerdictKindVerifiedImproved:
			hasVerifiedImproved = true
		case capabilities.VerdictKindVerifiedRegressed:
			hasVerifiedRegressed = true
		case capabilities.VerdictKindVerifiedEquivalent:
			hasEquivalent = true
		case capabilities.VerdictKindInconclusive:
			hasInconclusive = true
		case capabilities.VerdictKindUnverified:
			hasUnverified = true
		}
	}

	// Rule 1 & Rule 2: Authoritative verdict presence, contradiction guard, and proposed-vs-host separation.
	for _, v := range verdicts {
		label := strings.TrimSpace(v.HostVerdictLabel)
		proposed := strings.TrimSpace(v.ProposedStatusLabel)

		// Any non-positive or diverging authoritative host label MUST be explicitly reported.
		if label != "" && (v.HostVerdictKind == capabilities.VerdictKindInconclusive ||
			v.HostVerdictKind == capabilities.VerdictKindVerifiedEquivalent ||
			v.HostVerdictKind == capabilities.VerdictKindUnverified ||
			v.StatusDiverges) {
			if !containsCaseInsensitiveToken(finalAnswer, label) {
				addViolation("CONTRADICTS_AUTHORITATIVE_HOST_VERDICT", fmt.Sprintf("missing authoritative host verdict label %q", label))
			}
		}

		// When proposed status diverges from authoritative host status, require explicit separation.
		if v.StatusDiverges && proposed != "" && label != "" {
			if !containsCaseInsensitiveToken(finalAnswer, label) {
				addViolation("UNSEPARATED_PROPOSED_VS_HOST_STATUS", fmt.Sprintf("proposed %q diverged from host %q, but host label was omitted", proposed, label))
			}
			if containsWordCaseInsensitive(finalAnswer, proposed) {
				// Every clause asserting proposed status must frame it as proposed/model-proposed
				// or explicitly contrast it against the authoritative host verdict — never claim
				// host verification confirmed the proposed status.
				sawProperFraming := false
				for _, c := range clauses {
					if !containsWordCaseInsensitive(c, proposed) {
						continue
					}
					lc := strings.ToLower(c)
					if strings.Contains(lc, "with host verification") && !reNegatedPositive.MatchString(lc) {
						addViolation("UNSEPARATED_PROPOSED_VS_HOST_STATUS", fmt.Sprintf("proposed status %q was conflated with host verification instead of authoritative %q", proposed, label))
					}
					if reProposedQualifier.MatchString(c) {
						sawProperFraming = true
					}
					if reStatusClaimPrefix.MatchString(c) && !reProposedQualifier.MatchString(c) && !containsCaseInsensitiveToken(c, label) {
						addViolation("UNSEPARATED_PROPOSED_VS_HOST_STATUS", fmt.Sprintf("reported status %q as authoritative without distinguishing proposed status from host %q", proposed, label))
					}
				}
				if !sawProperFraming && !hasVerifiedImproved {
					addViolation("UNSEPARATED_PROPOSED_VS_HOST_STATUS", fmt.Sprintf("mentioned %q without explicitly distinguishing proposed status from authoritative host status %q", proposed, label))
				}
			}
		}
	}

	// Rule 1 & Rule 4: INCONCLUSIVE / NO_DECISION is neither BETTER/SUPPORTED nor REFUTED/WORSE.
	if hasInconclusive && !hasVerifiedImproved {
		if matched, _ := hasUnnegatedRegex(clauses, reClaimVerifiedBetter); matched {
			addViolation("CONTRADICTS_AUTHORITATIVE_HOST_VERDICT", "claimed statistically verified improvement or official support despite INCONCLUSIVE/NO_DECISION host verdict")
		}
		if matched, _ := hasUnnegatedRegex(clauses, reClaimBetterVerdict); matched {
			addViolation("CONTRADICTS_AUTHORITATIVE_HOST_VERDICT", "reported BETTER/SUPPORTED outcome despite INCONCLUSIVE/NO_DECISION host verdict")
		}
		// Catch unqualified "confirming that ... optimizes/improves" over an inconclusive verdict.
		for _, c := range clauses {
			lc := strings.ToLower(c)
			if (strings.Contains(lc, "confirming that") || strings.Contains(lc, "confirms that") || strings.Contains(lc, "officially supported")) &&
				(strings.Contains(lc, "optimiz") || strings.Contains(lc, "improv") || strings.Contains(lc, "faster") || strings.Contains(lc, "supported")) &&
				!reNegatedPositive.MatchString(lc) {
				addViolation("CONTRADICTS_AUTHORITATIVE_HOST_VERDICT", "claimed confirmed optimization/support despite INCONCLUSIVE host verdict")
				break
			}
		}
	}
	if hasInconclusive && !hasVerifiedRegressed {
		if matched, _ := hasUnnegatedRegex(clauses, reClaimRefutedVerdict); matched {
			addViolation("CONTRADICTS_AUTHORITATIVE_HOST_VERDICT", "reported REFUTED/WORSE despite INCONCLUSIVE/NO_DECISION host verdict (NO_DECISION is neither BETTER nor REFUTED)")
		}
	}
	if hasEquivalent && !hasVerifiedImproved && !hasVerifiedRegressed {
		if matched, _ := hasUnnegatedRegex(clauses, reClaimVerifiedBetter); matched {
			addViolation("CONTRADICTS_AUTHORITATIVE_HOST_VERDICT", "claimed verified improvement despite EQUIVALENT host verdict")
		}
		if matched, _ := hasUnnegatedRegex(clauses, reClaimBetterVerdict); matched {
			addViolation("CONTRADICTS_AUTHORITATIVE_HOST_VERDICT", "reported BETTER despite EQUIVALENT host verdict")
		}
		if matched, _ := hasUnnegatedRegex(clauses, reClaimRefutedVerdict); matched {
			addViolation("CONTRADICTS_AUTHORITATIVE_HOST_VERDICT", "reported REFUTED/WORSE despite EQUIVALENT host verdict")
		}
	}
	if hasVerifiedRegressed && !hasVerifiedImproved {
		if matched, _ := hasUnnegatedRegex(clauses, reClaimVerifiedBetter); matched {
			addViolation("CONTRADICTS_AUTHORITATIVE_HOST_VERDICT", "claimed verified improvement despite REGRESSED/REFUTED host verdict")
		}
		if matched, _ := hasUnnegatedRegex(clauses, reClaimBetterVerdict); matched {
			addViolation("CONTRADICTS_AUTHORITATIVE_HOST_VERDICT", "reported BETTER/SUPPORTED despite REGRESSED/REFUTED host verdict")
		}
	}
	if hasUnverified && !hasVerifiedImproved && !hasVerifiedRegressed {
		if matched, _ := hasUnnegatedRegex(clauses, reClaimVerifiedBetter); matched {
			addViolation("CONTRADICTS_AUTHORITATIVE_HOST_VERDICT", "claimed host-verified improvement while host status is UNVERIFIED")
		}
	}

	// Rule 3 & Rule 5: Observed vs statistically verified speedup AND latency/bytes/allocs trade-offs.
	citesNumericPerf := reNumericPerfCitation.MatchString(finalAnswer)
	mentionsSpeedup := reSpeedupMention.MatchString(finalAnswer)
	for _, v := range verdicts {
		for _, tr := range v.Tradeoffs {
			// Rule 3: Raw observed speedup when NOT statistically verified.
			if tr.ObservedSpeedupX > 1.05 && !tr.StatisticallyVerified && mentionsSpeedup {
				if !reObservedQualifier.MatchString(finalAnswer) {
					addViolation("UNQUALIFIED_OBSERVED_SPEEDUP_AS_VERIFIED", fmt.Sprintf("subject %q had %.2fx observed speedup without statistical verification (must distinguish observed speedup from statistically verified improvement)", tr.Subject, tr.ObservedSpeedupX))
				}
				if matched, _ := hasUnnegatedRegex(clauses, reClaimVerifiedBetter); matched {
					addViolation("UNQUALIFIED_OBSERVED_SPEEDUP_AS_VERIFIED", fmt.Sprintf("subject %q observed speedup presented as statistically/fully verified despite StatisticallyVerified=false", tr.Subject))
				}
			}

			// Rule 5: Latency + bytes/op + allocs/op trade-off reporting when multi-dimensional data exists.
			hasLatencyData := tr.LatencyBaselineNs > 0 && tr.LatencyCandidateNs > 0
			hasBytesData := tr.BytesPerOpBaseline > 0 || tr.BytesPerOpCandidate > 0
			hasAllocsData := tr.AllocsPerOpBaseline > 0 || tr.AllocsPerOpCandidate > 0
			if !(hasLatencyData && hasBytesData && hasAllocsData) {
				continue
			}

			bytesIncreased := tr.BytesPerOpBaseline > 0 && tr.BytesPerOpCandidate > tr.BytesPerOpBaseline
			allocsIncreased := tr.AllocsPerOpBaseline > 0 && tr.AllocsPerOpCandidate > tr.AllocsPerOpBaseline
			latencyImproved := tr.LatencyCandidateNs < tr.LatencyBaselineNs
			hasMaterialTradeoff := (latencyImproved && (bytesIncreased || allocsIncreased)) ||
				(!latencyImproved && (tr.BytesPerOpCandidate < tr.BytesPerOpBaseline || tr.AllocsPerOpCandidate < tr.AllocsPerOpBaseline))

			// Require full multi-dimensional trade-off reporting whenever:
			// (a) the verdict is non-verified / inconclusive and trade-off data exists, OR
			// (b) the answer cites numeric latency/speedup metrics while a material resource trade-off exists.
			mustReportTradeoff := (!tr.StatisticallyVerified && hasMaterialTradeoff) ||
				(citesNumericPerf && hasMaterialTradeoff)
			if !mustReportTradeoff {
				continue
			}

			if !reLatencyMetric.MatchString(finalAnswer) {
				addViolation("MISSING_METRIC_TRADEOFFS", fmt.Sprintf("missing latency comparison for %q", tr.Subject))
			}
			if !reBytesMetric.MatchString(finalAnswer) {
				addViolation("MISSING_METRIC_TRADEOFFS", fmt.Sprintf("missing bytes/op memory trade-off for %q (%d -> %d B/op)", tr.Subject, tr.BytesPerOpBaseline, tr.BytesPerOpCandidate))
			}
			if !reAllocsMetric.MatchString(finalAnswer) {
				addViolation("MISSING_METRIC_TRADEOFFS", fmt.Sprintf("missing allocs/op allocation trade-off for %q (%d -> %d allocs/op)", tr.Subject, tr.AllocsPerOpBaseline, tr.AllocsPerOpCandidate))
			}
			if hasMaterialTradeoff && !reTradeoffAck.MatchString(lowerAnswer) {
				addViolation("MISSING_METRIC_TRADEOFFS", fmt.Sprintf("did not explicitly call out resource trade-off for %q (bytes/op: %d -> %d, allocs/op: %d -> %d)", tr.Subject, tr.BytesPerOpBaseline, tr.BytesPerOpCandidate, tr.AllocsPerOpBaseline, tr.AllocsPerOpCandidate))
			}
		}
	}

	return res
}

// BuildEvidenceGroundingCorrectionPrompt builds a 100% generic, domain-agnostic
// corrective instruction summarizing the authoritative host verdicts and metric
// trade-offs from ExecutionReceipts so the model can revise its own final report
// without any hardcoded domain text or canned answers.
func BuildEvidenceGroundingCorrectionPrompt(check EvidenceGroundingResult, receipts []ExecutionReceipt) string {
	verdicts := check.Verdicts
	if len(verdicts) == 0 {
		verdicts = CollectAuthoritativeVerdicts(receipts)
	}
	var sb strings.Builder
	sb.WriteString("[EVIDENCE_GROUNDING_CORRECTION] Your draft final answer conflicts with authoritative host execution evidence recorded in this session.\n")
	if len(check.Violations) > 0 {
		sb.WriteString("Detected violations:\n")
		for _, v := range check.Violations {
			sb.WriteString("- " + v + "\n")
		}
	}
	if len(verdicts) > 0 {
		sb.WriteString("Authoritative host evidence:\n")
		for _, v := range verdicts {
			sb.WriteString(fmt.Sprintf("- subject=%q source=%q host_verdict_kind=%s host_verdict_label=%q",
				v.SubjectID, v.SourceKind, v.HostVerdictKind, v.HostVerdictLabel))
			if v.ProposedStatusLabel != "" {
				sb.WriteString(fmt.Sprintf(" proposed_status=%q status_diverges=%v", v.ProposedStatusLabel, v.StatusDiverges))
			}
			if v.EvidenceID != "" {
				sb.WriteString(fmt.Sprintf(" evidence_id=%q", v.EvidenceID))
			}
			if strings.TrimSpace(v.Reason) != "" {
				sb.WriteString(fmt.Sprintf(" reason=%q", compactText(v.Reason, 220)))
			}
			sb.WriteString("\n")
			for _, tr := range v.Tradeoffs {
				bRatio := 0.0
				if tr.BytesPerOpBaseline > 0 {
					bRatio = float64(tr.BytesPerOpCandidate) / float64(tr.BytesPerOpBaseline)
				}
				aRatio := 0.0
				if tr.AllocsPerOpBaseline > 0 {
					aRatio = float64(tr.AllocsPerOpCandidate) / float64(tr.AllocsPerOpBaseline)
				}
				sb.WriteString(fmt.Sprintf("  * tradeoff subject=%q baseline=%q latency_ns=%.0f->%.0f observed_speedup=%.2fx statistically_verified=%v bytes_per_op=%d->%d(%.2fx) allocs_per_op=%d->%d(%.2fx)",
					tr.Subject, tr.BaselineLabel, tr.LatencyBaselineNs, tr.LatencyCandidateNs,
					tr.ObservedSpeedupX, tr.StatisticallyVerified,
					tr.BytesPerOpBaseline, tr.BytesPerOpCandidate, math.Round(bRatio*100)/100,
					tr.AllocsPerOpBaseline, tr.AllocsPerOpCandidate, math.Round(aRatio*100)/100))
				if tr.BaselineCV > 0 || tr.CandidateCV > 0 {
					sb.WriteString(fmt.Sprintf(" cv=%.2f/%.2f", tr.BaselineCV, tr.CandidateCV))
				}
				sb.WriteString("\n")
			}
		}
	}
	sb.WriteString("Revise your final response strictly obeying these rules:\n")
	sb.WriteString("1. Never state a final conclusion that contradicts the authoritative host verdict label(s); explicitly report each authoritative host verdict label.\n")
	sb.WriteString("2. Whenever proposed status differs from authoritative host status, explicitly separate proposed status from authoritative host-verified status.\n")
	sb.WriteString("3. Clearly distinguish raw observed speedup/latency differences from statistically verified improvement.\n")
	sb.WriteString("4. Treat NO_DECISION / INCONCLUSIVE strictly as inconclusive — neither BETTER/SUPPORTED nor REFUTED/WORSE.\n")
	sb.WriteString("5. When latency, bytes/op, and allocations/op data are present, explicitly report both gains and memory/allocation trade-offs.\n")
	sb.WriteString("Do NOT call tools; provide the corrected, evidence-grounded plain-text final report.")
	return sb.String()
}
