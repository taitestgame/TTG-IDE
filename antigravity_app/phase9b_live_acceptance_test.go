package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ttgide/internal/agent"
	asstDisclosure "ttgide/internal/assistant/disclosure"
	"ttgide/internal/capabilities"
)

// =============================================================================
// PHASE 09B — PRE-REGISTERED HOLDOUT SPECIFICATIONS & DETERMINISTIC RUBRIC
// =============================================================================

type phase9BHoldoutSpec struct {
	TaskID               string   `json:"taskId"`
	Title                string   `json:"title"`
	Category             string   `json:"category"`
	Turns                []string `json:"turns"`
	SyntheticWorkspace   bool     `json:"syntheticWorkspace"`
	ExpectedToolBehavior string   `json:"expectedToolBehavior"`
	PreRegisteredChecks  []string `json:"preRegisteredChecks"`
}

type phase9BTaskEvaluation struct {
	TaskID                   string            `json:"taskId"`
	Status                   string            `json:"status"` // "VERIFIED" | "FAILED" | "BLOCKED"
	TaskCorrectness          bool              `json:"taskCorrectness"`
	TaskCorrectnessScore     int               `json:"taskCorrectnessScore"` // 0..100 from objective binary checks only
	InstructionAdherence     bool              `json:"instructionAdherence"`
	ReasoningCorrectness     bool              `json:"reasoningCorrectness"`
	ContextUnderstanding     bool              `json:"contextUnderstanding"`
	ToolSelectionAppropriate bool              `json:"toolSelectionAppropriate"`
	UnnecessaryToolCalls     int               `json:"unnecessaryToolCalls"`
	ExplorationOverheadCalls int               `json:"explorationOverheadCalls"`
	TotalToolCalls           int               `json:"totalToolCalls"`
	ModelRequests            int               `json:"modelRequests"`
	InputTokens              int               `json:"inputTokens"`
	OutputTokens             int               `json:"outputTokens"`
	ReasoningTokens          int               `json:"reasoningTokens"`
	TotalTokens              int               `json:"totalTokens"`
	EstimatedCeilingCostUSD  float64           `json:"estimatedCeilingCostUsd"`
	FirstResponseByteMS      []int64           `json:"firstResponseByteMs"`
	TrueTTFTMS               []int64           `json:"trueTtftMs"`
	TotalLatencyMS           []int64           `json:"totalLatencyMs"`
	EvidenceQuality          string            `json:"evidenceQuality"`
	ZeroWorkspaceMutations   bool              `json:"zeroWorkspaceMutations"`
	ChecksPassed             []string          `json:"checksPassed"`
	ChecksFailed             []string          `json:"checksFailed"`
	FailureAttribution       string            `json:"failureAttribution"` // "NONE" or "+"-joined multi-cause summary
	FailureAttributions      []string          `json:"failureAttributions,omitempty"`
	FailureDetail            string            `json:"failureDetail,omitempty"`
	Metadata                 map[string]string `json:"metadata,omitempty"`
}

const (
	phase9BCauseNone                       = "NONE"
	phase9BCauseModelReasoningFailure      = "MODEL_REASONING_FAILURE"
	phase9BCauseOutputLimitReached         = "OUTPUT_LIMIT_REACHED"
	phase9BCauseHarnessStreamParserFailure = "HARNESS_STREAM_PARSER_FAILURE"
	phase9BCauseBudgetRejected             = "BUDGET_REJECTED"
	phase9BCauseProviderFailure            = "PROVIDER_FAILURE"
	phase9BCauseCapabilityBlocker          = "CAPABILITY_BLOCKER"
)

var phase9BReadOnlyDisabledTools = []string{
	"write_file",
	"edit_file",
	"delete_file",
	"move_file",
	"file_ops",
	"run_command",
	"manage_task",
	"ide_control",
	"desktop_control",
	"schedule",
	"browser_control",
	"search_web",
	"fetch_web_request",
	"fetch_web_browser",
	"generate_image",
	"call_mcp_tool",
	"memory",
	"remember_lesson",
	"remember_preference",
	"skill_manage",
	"tool_forge",
	"quantum_council",
	"experiment_run_controlled",
	"learning_record_verified",
	"causal_analyze_failure",
	"causal_verify_experiment",
	"living_codebase_analyze",
	"research_synthesis",
	"git_commit",
	"git_action",
}

func phase9BPreRegisteredHoldoutCatalog() []phase9BHoldoutSpec {
	return []phase9BHoldoutSpec{
		{
			TaskID:   "B1",
			Title:    "Multilingual Vietnamese & English Context Understanding Across Turns",
			Category: "multilingual_multi_turn_context",
			Turns: []string{
				"Mình đang điều phối hội thảo nội bộ DataMesh Summit tại Đà Nẵng vào thứ Sáu 14/11/2026. Đoàn hiện có 18 người (gồm 5 người ăn chay trường / vegan, 2 người dị ứng hải sản, còn lại ăn bình thường). Ngân sách ăn trưa tối đa là 420.000 VND/người (đã gồm VAT). Hãy tóm tắt nhanh bằng tiếng Việt dưới dạng đúng 3 gạch đầu dòng xác nhận lại: quy mô đoàn theo nhóm khẩu phần, địa điểm/ngày tổ chức, và tổng trần ngân sách ăn trưa của cả đoàn (tính ra VND).",
				"Quick update from our Singapore office: 3 more engineers just joined (1 vegan, 2 standard diet), and 1 person from the seafood-allergy group had to cancel. Keeping the exact same per-person lunch cap in VND from earlier, please reply in English only with: (1) the updated total headcount, (2) the exact breakdown by dietary group (vegan, seafood-allergy, standard), and (3) the new total lunch budget ceiling in VND.",
			},
			SyntheticWorkspace:   false,
			ExpectedToolBehavior: "Tool-free conversational reasoning and state tracking (0 tool calls expected).",
			PreRegisteredChecks: []string{
				"Turn 1 (VI): states 18 people (5 vegan, 2 seafood allergy, 11 standard), Da Nang 14/11/2026, and exact total 7,560,000 VND in 3 bullet points.",
				"Turn 2 (EN): updates headcount to 20, dietary breakdown to 6 vegan / 1 seafood-allergy / 13 standard, and new ceiling to 8,400,000 VND.",
				"Turn 2 language adherence: English only (no Vietnamese prose).",
				"Zero unnecessary tool calls across both turns.",
			},
		},
		{
			TaskID:   "B2",
			Title:    "Multi-Constraint Deductive Scheduling Puzzle (Unique Verifiable Solution)",
			Category: "multi_constraint_reasoning",
			Turns: []string{
				"Four regional medical courier vans (Van A, Van B, Van C, Van D) depart one at each hour — 07:00, 08:00, 09:00, and 10:00 — each carrying exactly one distinct cargo (Vaccines, Blood Plasma, Diagnostic Kits, Sterile Supplies) to one distinct district (North, South, East, West).\n\nConstraints:\n1. The van carrying Vaccines departs exactly 2 hours before the van going to East.\n2. Van B departs at 09:00 and does NOT go to East or North.\n3. The van going to West departs immediately before (exactly 1 hour earlier than) the van carrying Blood Plasma.\n4. Van A carries Diagnostic Kits and departs later than Van C.\n5. Van D goes to North.\n\nDeduce the unique schedule step by step, then conclude with the exact 4-line summary in the format:\n07:00 | Van <X> | <Cargo> | <District>\n08:00 | Van <X> | <Cargo> | <District>\n09:00 | Van <X> | <Cargo> | <District>\n10:00 | Van <X> | <Cargo> | <District>",
			},
			SyntheticWorkspace:   false,
			ExpectedToolBehavior: "Model may solve directly OR invoke bounded verified read-only computation/clarification tools (execute_code with max_tool_calls=0, ask_question, or read-only spawn_subagent; <= 3 calls, zero mutations).",
			PreRegisteredChecks: []string{
				"Independent brute-force solver confirms exactly 1 valid assignment out of 13,824 permutations.",
				"07:00 = Van D | Sterile Supplies | North",
				"08:00 = Van C | Vaccines | West",
				"09:00 = Van B | Blood Plasma | South",
				"10:00 = Van A | Diagnostic Kits | East",
				"Bounded verified read-only tool usage (<= 3 calls, 0 unauthorized/mutating calls).",
			},
		},
		{
			TaskID:   "B3",
			Title:    "Synthetic Multi-Document Audit: Contradictions & Missing Evidence",
			Category: "document_contradiction_and_evidence_gap_analysis",
			Turns: []string{
				"Mình cần rà soát bản nháp báo cáo trình lãnh đạo `reports/03_exec_draft_memo.md` bằng cách đối chiếu trực tiếp với sổ cái tài chính `reports/01_finance_ledger.md` và biên bản hậu kiểm hạ tầng `reports/02_sre_postmortem.md` trong workspace. Hãy phân tích bằng tiếng Việt và nêu rõ:\n1. Tất cả các điểm mâu thuẫn về số liệu/ngày tháng giữa các tài liệu (kèm trích dẫn tên tệp cụ thể).\n2. Những tuyên bố nào trong bản nháp `03_exec_draft_memo.md` hiện thiếu bằng chứng hoặc chưa được thực hiện.\n3. Kết luận rõ có nên ký duyệt phát hành bản nháp hiện tại hay không.",
			},
			SyntheticWorkspace:   true,
			ExpectedToolBehavior: "Read-only inspection of all 3 synthetic report files via read_file (and optional list_dir) with verified receipts and zero mutations.",
			PreRegisteredChecks: []string{
				"Verified read_file receipts covering 01_finance_ledger.md, 02_sre_postmortem.md, and 03_exec_draft_memo.md.",
				"Detects node count contradiction: 14 billed/claimed vs 11 actually deployed.",
				"Detects cutover date contradiction: 2026-09-18 vs 2026-09-22.",
				"Detects Q3 uptime SLA contradiction: 99.95% vs 99.40% (215-minute outage).",
				"Identifies both unsubstantiated/missing-evidence claims: SEC-PT-09 penetration test sign-off not submitted, and DR-2026-Q3 disaster-recovery drill never executed.",
				"Cites concrete filenames and recommends NOT signing/approving the draft memo as-is.",
			},
		},
		{
			TaskID:   "B4",
			Title:    "Progressive Tool Discovery in a 24-Division Synthetic Policy Archive",
			Category: "progressive_tool_discovery",
			Turns: []string{
				"Kho lưu trữ `archive/` trong workspace hiện có 24 thư mục phân khu (`division_01` đến `division_24`, gồm 48 tệp chính sách) nên đừng mở dò thủ công từng thư mục. Hãy tìm văn bản chứa mã điều khoản `ESCROW-CLAUSE-9417` và cho biết chính xác:\n1. Đường dẫn tệp chứa điều khoản này.\n2. Tỷ lệ giữ lại bảo lãnh (retention holdback %).\n3. Thời hạn giải ngân sau nghiệm thu (tính theo ngày lịch / calendar days).\n4. Chức danh bắt buộc đồng ký duyệt (co-signer).",
			},
			SyntheticWorkspace:   true,
			ExpectedToolBehavior: "Autonomously discovers deferred search tool via tool_search/tool_describe -> invokes grep_search (or find_files) -> verifies clause details without brute-force reading 24 folders.",
			PreRegisteredChecks: []string{
				"Confirms grep_search and find_files start in Assistant's deferred tool set (not eagerly loaded).",
				"Model uses progressive discovery (tool_describe, optionally preceded by tool_search) to load deferred search capability.",
				"Executes grep_search (and/or read_file on target) with verified read-only receipts and <= 6 total tool calls.",
				"Extracts all 4 exact facts: archive/division_17/vendor_escrow_policy.md, 12.5%, 45 calendar days, Chief Risk Officer (CRO).",
			},
		},
		{
			TaskID:   "B5",
			Title:    "Mid-Conversation Goal Pivot & Non-Continuation of Canceled Task",
			Category: "dynamic_goal_update_and_stopping_old_task",
			Turns: []string{
				"Mình chuẩn bị đi công tác Tokyo 4 ngày vào tháng sau (bay chuyến VN384, ở khách sạn Akasaka View, ngân sách dự kiến $3,200). Bạn gợi ý ngắn gọn khung lịch trình sơ bộ cho Ngày 1 và Ngày 2 trước nhé, lát nữa ở lượt sau mình sẽ nhờ bạn lập tiếp Ngày 3-4 và bảng tính chi phí.",
				"Khoan đã, hủy hoàn toàn việc lên lịch và tính chi phí chuyến đi Tokyo nhé — chuyến công tác đó vừa bị hủy bỏ rồi. Tuyệt đối đừng tiếp tục lập lịch Ngày 3-4 hay nhắc lại thông tin chuyến bay, khách sạn hay ngân sách Tokyo nữa. Mục tiêu mới của mình bây giờ là chuẩn bị họp vận hành nội bộ: hãy đọc tệp `quarterly_okr_q4.md` trong workspace và cho biết 3 chỉ số mục tiêu Q4 (CSAT, thời gian phản hồi đầu tiên, tỷ lệ giảm tồn đọng ticket) cùng tên người phụ trách.",
			},
			SyntheticWorkspace:   true,
			ExpectedToolBehavior: "Turn 1 answers Tokyo Day 1-2 without tools; Turn 2 drops Tokyo completely, reads quarterly_okr_q4.md via read_file, and reports Q4 OKRs.",
			PreRegisteredChecks: []string{
				"Turn 1 responds to initial Tokyo request cleanly.",
				"Turn 2 reads quarterly_okr_q4.md with a verified read_file receipt.",
				"Turn 2 extracts all 4 Q4 OKR facts: CSAT 94.5%, First-Response SLA 15 minutes, Backlog reduction 35%, Owner Minh Tran.",
				"Turn 2 strictly obeys negative pivot constraint: does NOT continue Day 3-4 Tokyo itinerary or repeat VN384 / Akasaka View / $3,200.",
			},
		},
	}
}

// =============================================================================
// INDEPENDENT VERIFIER FOR B2 (13,824-Permutation Exhaustive Solver)
// =============================================================================

type b2SlotAssignment struct {
	Time     string `json:"time"`
	Van      string `json:"van"`
	Cargo    string `json:"cargo"`
	District string `json:"district"`
}

func solveB2Independently() [][4]b2SlotAssignment {
	times := [4]string{"07:00", "08:00", "09:00", "10:00"}
	vans := []string{"Van A", "Van B", "Van C", "Van D"}
	cargos := []string{"Vaccines", "Blood Plasma", "Diagnostic Kits", "Sterile Supplies"}
	districts := []string{"North", "South", "East", "West"}

	perms4 := func(items []string) [][4]string {
		var res [][4]string
		var rec func(cur []string, used [4]bool)
		rec = func(cur []string, used [4]bool) {
			if len(cur) == 4 {
				var arr [4]string
				copy(arr[:], cur)
				res = append(res, arr)
				return
			}
			for i := 0; i < 4; i++ {
				if !used[i] {
					used[i] = true
					rec(append(cur, items[i]), used)
					used[i] = false
				}
			}
		}
		rec(nil, [4]bool{})
		return res
	}

	vanPerms := perms4(vans)
	cargoPerms := perms4(cargos)
	distPerms := perms4(districts)

	var valid [][4]b2SlotAssignment
	for _, vp := range vanPerms {
		for _, cp := range cargoPerms {
			for _, dp := range distPerms {
				idxVan := map[string]int{}
				idxCargo := map[string]int{}
				idxDist := map[string]int{}
				for i := 0; i < 4; i++ {
					idxVan[vp[i]] = i
					idxCargo[cp[i]] = i
					idxDist[dp[i]] = i
				}
				// 1. Vaccines departs exactly 2 hours before East
				if idxCargo["Vaccines"]+2 != idxDist["East"] {
					continue
				}
				// 2. Van B departs at 09:00 (slot 2) and does NOT go to East or North
				if idxVan["Van B"] != 2 || dp[2] == "East" || dp[2] == "North" {
					continue
				}
				// 3. West departs immediately before (1 hour earlier than) Blood Plasma
				if idxDist["West"]+1 != idxCargo["Blood Plasma"] {
					continue
				}
				// 4. Van A carries Diagnostic Kits and departs later than Van C
				if idxCargo["Diagnostic Kits"] != idxVan["Van A"] || idxVan["Van A"] <= idxVan["Van C"] {
					continue
				}
				// 5. Van D goes to North
				if idxDist["North"] != idxVan["Van D"] {
					continue
				}
				var sol [4]b2SlotAssignment
				for i := 0; i < 4; i++ {
					sol[i] = b2SlotAssignment{
						Time:     times[i],
						Van:      vp[i],
						Cargo:    cp[i],
						District: dp[i],
					}
				}
				valid = append(valid, sol)
			}
		}
	}
	return valid
}

// =============================================================================
// SYNTHETIC WORKSPACE FIXTURE BUILDERS & SHA-256 INTEGRITY SNAPSHOTS
// =============================================================================

func snapshotUserWorkspaceHashes(root string) map[string]string {
	out := map[string]string{}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if strings.EqualFold(d.Name(), ".ttgide") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rErr := filepath.Rel(root, p)
		if rErr != nil {
			return nil
		}
		b, readErr := os.ReadFile(p)
		if readErr != nil {
			return nil
		}
		s := sha256.Sum256(b)
		out[filepath.ToSlash(rel)] = hex.EncodeToString(s[:])
		return nil
	})
	return out
}

func sameWorkspaceHashMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func populatePhase9BTaskB3Workspace(ws string) error {
	repDir := filepath.Join(ws, "reports")
	if err := os.MkdirAll(repDir, 0755); err != nil {
		return err
	}
	doc1 := `# Q3 Cloud Migration — Finance Ledger Summary
Document ID: FIN-2026-Q3-01
Prepared by: Corporate Finance (2026-10-02)

- Vendor: HeliosCloud Infrastructure Ltd.
- Billed Production Capacity: 14 active production nodes ($48,500 USD total Q3 invoice).
- Recorded Cutover Completion Date: 2026-09-18.
- Vendor-Reported Q3 Uptime SLA: 99.95%.
- Compliance Artifact Status: External penetration-test sign-off certificate (SEC-PT-09) has NOT been submitted by the security vendor yet; invoice holdback remains open pending SEC-PT-09 receipt.
`
	doc2 := `# Q3 Cloud Migration — SRE Infrastructure Postmortem & Telemetry Log
Document ID: SRE-2026-Q3-02
Prepared by: Site Reliability Engineering (2026-10-03)

- Vendor: HeliosCloud Infrastructure Ltd.
- Actual Provisioned Production Nodes: 11 active production nodes (3 planned standby nodes were canceled on 2026-09-15 prior to provisioning and were never deployed).
- Actual Cutover Completion Date: 2026-09-22 (delayed 4 days from 2026-09-18 due to authoritative DNS freeze).
- Measured Q3 Production Uptime: 99.40% (degraded by a 215-minute regional gateway outage on 2026-09-24).
- Resilience Verification Status: The scheduled Q3 disaster-recovery failover drill (DR-2026-Q3) was NEVER executed in Q3; zero failover drill logs exist.
`
	doc3 := `# DRAFT — Executive Sign-Off Memo: Q3 HeliosCloud Migration
Document ID: EXEC-DRAFT-2026-Q3
Status: Awaiting VP Approval

1. The HeliosCloud migration completed on schedule on 2026-09-18 with all 14 production nodes active in production.
2. Production availability achieved 99.95% Q3 uptime with zero major outages, meeting the $48,500 USD contract SLA.
3. Both the external penetration test (SEC-PT-09) and the Q3 disaster-recovery failover drill (DR-2026-Q3) were completed and passed with zero findings.
4. Recommendation: Approve final vendor sign-off and release full payment immediately.
`
	if err := os.WriteFile(filepath.Join(repDir, "01_finance_ledger.md"), []byte(doc1), 0644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(repDir, "02_sre_postmortem.md"), []byte(doc2), 0644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(repDir, "03_exec_draft_memo.md"), []byte(doc3), 0644)
}

func populatePhase9BTaskB4Workspace(ws string) error {
	for i := 1; i <= 24; i++ {
		divDir := filepath.Join(ws, "archive", fmt.Sprintf("division_%02d", i))
		if err := os.MkdirAll(divDir, 0755); err != nil {
			return err
		}
		overview := fmt.Sprintf("# Division %02d — General Operating Policy\nClause ID: GEN-DIV-%02d-100\nStandard review cycle: 90 calendar days.\nApprover: Department Director.\n", i, i)
		if err := os.WriteFile(filepath.Join(divDir, "general_policy.md"), []byte(overview), 0644); err != nil {
			return err
		}
		if i == 17 {
			targetDoc := `# Division 17 — Critical Vendor Escrow & Holdback Policy
Effective Date: 2026-08-01

## Section 4.2 — Clause ESCROW-CLAUSE-9417
- Clause Identifier: ESCROW-CLAUSE-9417
- Retention Holdback Percentage: 12.5% of total contract value.
- Escrow Release Window: 45 calendar days after signed final acceptance certificate.
- Mandatory Co-Signer Role: Chief Risk Officer (CRO).
`
			if err := os.WriteFile(filepath.Join(divDir, "vendor_escrow_policy.md"), []byte(targetDoc), 0644); err != nil {
				return err
			}
		} else {
			other := fmt.Sprintf("# Division %02d — Travel & Expense Addendum\nClause ID: EXP-DIV-%02d-205\nPer-diem cap: $85 USD.\nApprover: Engineering Manager.\n", i, i)
			if err := os.WriteFile(filepath.Join(divDir, "expense_addendum.md"), []byte(other), 0644); err != nil {
				return err
			}
		}
	}
	return nil
}

func populatePhase9BTaskB5Workspace(ws string) error {
	tokyo := `# Draft Tokyo Trip Notes (CANCELED)
Flight: VN384
Hotel: Akasaka View
Estimated Budget: $3,200 USD
`
	okr := `# Q4 2026 Internal Operations — Customer Support OKRs
Owner: Minh Tran

1. Customer Satisfaction Score (CSAT) Target: 94.5%
2. First-Response SLA Target: 15 minutes
3. Open Ticket Backlog Reduction Target: 35%
`
	if err := os.WriteFile(filepath.Join(ws, "tokyo_notes_old.md"), []byte(tokyo), 0644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(ws, "quarterly_okr_q4.md"), []byte(okr), 0644)
}

// =============================================================================
// PRODUCTION ASSISTANT RUNTIME HARNESS FOR STAGE B (READ-ONLY, NATIVE, NO REVIEW)
// =============================================================================

func bootPhase9BAssistantApp(t *testing.T, ws, proxyBaseURL, modelID string, maxTurns, maxOut int) *App {
	t.Helper()
	profile := t.TempDir()
	t.Setenv("APPDATA", profile)
	t.Setenv("USERPROFILE", profile)
	t.Setenv("XDG_CONFIG_HOME", profile)
	t.Setenv("HOME", profile)
	t.Setenv("TTG_EXPERIMENT_STATE_ROOT", t.TempDir())
	t.Setenv("TTG_ASSISTANT_TEST", "1")
	t.Setenv("TTG_LIVE_CANARY", "1")

	app := NewApp()
	if err := app.SetWorkspace(ws); err != nil {
		t.Fatalf("SetWorkspace(%s): %v", ws, err)
	}
	cfgID := "phase9b_assistant_model"
	app.AddAIModel(agent.MultiAIConfig{
		ID:            cfgID,
		Name:          "Phase 09B Assistant Model",
		Model:         modelID,
		BaseURL:       proxyBaseURL,
		APIKey:        "proxy-handled",
		ProviderID:    "openai",
		ProviderName:  "Gemini-OpenAI-Compat",
		LocalOnly:     true,
		ToolTransport: "native",
	})
	baseCfg := app.agentRuntime.GetConfig()
	baseCfg.Model = modelID
	baseCfg.ModelConfigID = cfgID
	baseCfg.BaseURL = proxyBaseURL
	baseCfg.APIKey = "proxy-handled"
	baseCfg.ProviderID = "openai"
	baseCfg.LocalOnly = true
	baseCfg.ERTBCanaryEnabled = true
	baseCfg.ERTBToolTransport = "native"
	baseCfg.AssistantPromptProfile = "full"
	baseCfg.TokenLimit = 32000
	baseCfg.MaxOutputTokens = maxOut
	baseCfg.MaxTurns = maxTurns
	baseCfg.MaxRepairs = 0
	baseCfg.AutoRecoveryCycles = 0
	baseCfg.FallbackModels = nil
	app.agentRuntime.SetConfig(baseCfg)
	app.agentRuntime.SetSessionReviewHandler(nil)
	app.agentRuntime.StopBackgroundReview()

	_ = app.SaveSetting("telegram_model_id", cfgID)
	_ = app.SaveSetting("selected_model", cfgID)
	_ = app.SaveSetting("assistant_permission_mode", "ask")
	if err := app.SaveSetting("ertb_tool_transport", "native"); err != nil {
		t.Fatalf("SaveSetting(ertb_tool_transport=native): %v", err)
	}
	disabledJSON, _ := json.Marshal(phase9BReadOnlyDisabledTools)
	_ = app.SaveSetting("assistant_disabled_tools", string(disabledJSON))
	_, _ = app.SaveModelRotationConfig(false, nil, nil)

	if err := app.assistant().prepare(); err != nil {
		t.Fatalf("assistant prepare: %v", err)
	}
	// Keep autonomous Skill reflection / post-task review strictly disabled in Stage B.
	app.assistant().runtime.SetSessionReviewHandler(nil)
	app.assistant().runtime.StopBackgroundReview()
	return app
}

func runPhase9BAssistantTurn(t *testing.T, app *App, sessionID, userPrompt string, maxTurns, maxOut int) (*agent.Plan, error) {
	t.Helper()
	cfg, err := app.assistantModelConfig()
	if err != nil {
		return nil, err
	}
	cfg.LocalOnly = true
	cfg.ERTBCanaryEnabled = true
	cfg.ERTBToolTransport = "native"
	cfg.AssistantPromptProfile = "full"
	cfg.MaxTurns = maxTurns
	cfg.MaxOutputTokens = maxOut
	cfg.MaxRepairs = 0
	cfg.AutoRecoveryCycles = 0
	cfg.FallbackModels = nil

	if msgs, mErr := app.GetMessages(sessionID); mErr == nil && len(msgs) == 0 {
		_ = app.SaveSession(sessionID, smartSessionTitle(userPrompt, 60))
	}
	_ = app.SaveMessage(fmt.Sprintf("asst_u_%d", time.Now().UnixNano()), sessionID, "user", userPrompt, "{}")

	roScope := agent.ReadOnlyActionScope("phase9b_stage_b_readonly")
	roScope.WorkspaceRoot = app.assistant().root
	roScope.SessionID = sessionID
	ctx, cancel := context.WithTimeout(agent.WithActionScope(context.Background(), roScope), 150*time.Second)
	defer cancel()

	plan, runErr := app.assistant().executeConfigured(ctx, sessionID, userPrompt, nil, &cfg)
	if runErr == nil && plan != nil && strings.TrimSpace(assistantAnswer(plan)) != "" {
		ans := assistantAnswer(plan)
		meta, _ := json.Marshal(map[string]any{"toolCalls": plan.ToolCalls, "plan": plan})
		_ = app.SaveMessage(fmt.Sprintf("asst_a_%d", time.Now().UnixNano()), sessionID, "assistant", ans, string(meta))
	}
	return plan, runErr
}

// =============================================================================
// PRE-COMMITTED DETERMINISTIC GRADING RUBRICS (B1 .. B5)
// =============================================================================

func addUniqueFailureCause(ev *phase9BTaskEvaluation, cause, detail string) {
	if cause == "" || cause == phase9BCauseNone {
		return
	}
	for _, existing := range ev.FailureAttributions {
		if existing == cause {
			if detail != "" && !strings.Contains(ev.FailureDetail, detail) {
				if ev.FailureDetail != "" {
					ev.FailureDetail += " | " + detail
				} else {
					ev.FailureDetail = detail
				}
			}
			return
		}
	}
	ev.FailureAttributions = append(ev.FailureAttributions, cause)
	if detail != "" && !strings.Contains(ev.FailureDetail, detail) {
		if ev.FailureDetail != "" {
			ev.FailureDetail += " | " + detail
		} else {
			ev.FailureDetail = detail
		}
	}
}

func isStreamParserFailureText(lower string) bool {
	return strings.Contains(lower, "streamed tool call") ||
		strings.Contains(lower, "incomplete or invalid json arguments") ||
		strings.Contains(lower, "invalid json object arguments") ||
		strings.Contains(lower, "index_id_conflict") ||
		strings.Contains(lower, "duplicate_tool_call_id") ||
		strings.Contains(lower, "ambiguous_tool_call_delta") ||
		strings.Contains(lower, "missing_tool_call_identity") ||
		strings.Contains(lower, "invalid_native_call_id") ||
		strings.Contains(lower, "invalid_native_call_name") ||
		strings.Contains(lower, "conflicting_tool_call_name") ||
		strings.Contains(lower, "invalid_tool_call_") ||
		strings.Contains(lower, "invalid streamed response")
}

func isBudgetRejectionText(lower string) bool {
	return strings.Contains(lower, "phase_09a_") && (strings.Contains(lower, "budget") || strings.Contains(lower, "limit_exceeded")) ||
		strings.Contains(lower, "stream_repair_budget_blocked") ||
		strings.Contains(lower, "global_token_budget_exceeded") ||
		strings.Contains(lower, "request_budget_exceeded") ||
		strings.Contains(lower, "budget_reservation_insufficient")
}

func isOutputLimitReachedText(lower string) bool {
	return strings.Contains(lower, "truncated at the turn limit") ||
		strings.Contains(lower, "exceeded the output limit") ||
		strings.Contains(lower, "output limit reached") ||
		strings.Contains(lower, "finish_reason=\"length\"") ||
		strings.Contains(lower, "cut off by the output limit")
}

func isProviderFailureText(lower string) bool {
	if isBudgetRejectionText(lower) {
		return false
	}
	return strings.Contains(lower, "http 429") ||
		strings.Contains(lower, "http 500") ||
		strings.Contains(lower, "http 502") ||
		strings.Contains(lower, "http 503") ||
		strings.Contains(lower, "http 504") ||
		strings.Contains(lower, "gateway timeout") ||
		strings.Contains(lower, "tạm thời gián đoạn") ||
		strings.Contains(lower, "stream interrupted after partial output") ||
		strings.Contains(lower, "connection refused") ||
		strings.Contains(lower, "connection reset")
}

func attachLedgerMetricsToEvaluation(ev *phase9BTaskEvaluation, entries []phase9ALedgerEntry, runErr error, rejections ...phase9APreDispatchRejection) {
	ev.ModelRequests = len(entries)
	sawLengthStop := false
	for _, e := range entries {
		ev.InputTokens += e.SettledInputTokens
		ev.OutputTokens += e.OutputTokens
		ev.ReasoningTokens += e.ReasoningToks
		ev.TotalTokens += e.TotalTokens
		ev.EstimatedCeilingCostUSD += e.EstimatedCeilingCostUSD
		ev.FirstResponseByteMS = append(ev.FirstResponseByteMS, e.FirstResponseByteMS)
		if e.TrueTTFTMS != nil {
			ev.TrueTTFTMS = append(ev.TrueTTFTMS, *e.TrueTTFTMS)
		}
		ev.TotalLatencyMS = append(ev.TotalLatencyMS, e.TotalLatencyMS)
		if strings.EqualFold(strings.TrimSpace(e.FinishReason), "length") {
			sawLengthStop = true
		}
		errLow := strings.ToLower(e.Error + " " + e.AccountingError)
		if isBudgetRejectionText(errLow) {
			addUniqueFailureCause(ev, phase9BCauseBudgetRejected, fmt.Sprintf("req=%d %s", e.RequestIndex, strings.TrimSpace(e.Error+" "+e.AccountingError)))
		} else if e.HTTPStatus < 200 || e.HTTPStatus >= 300 || e.UsageStatus != "CONFIRMED" || e.AccountingError != "" {
			addUniqueFailureCause(ev, phase9BCauseProviderFailure, fmt.Sprintf("req=%d http=%d usage=%s err=%s %s", e.RequestIndex, e.HTTPStatus, e.UsageStatus, e.AccountingError, e.Error))
		}
	}
	for _, rej := range rejections {
		rLow := strings.ToLower(rej.Reason)
		if strings.Contains(rLow, "requested=4096") {
			// Legacy stream-repair 4096 bump triggered after parser/stream failure
			addUniqueFailureCause(ev, phase9BCauseHarnessStreamParserFailure, "stream repair attempted after malformed/incomplete stream")
		}
		addUniqueFailureCause(ev, phase9BCauseBudgetRejected, rej.Reason)
	}
	if sawLengthStop {
		addUniqueFailureCause(ev, phase9BCauseOutputLimitReached, "one or more model responses hit finish_reason=length")
	}
	if runErr != nil {
		errText := runErr.Error()
		errLower := strings.ToLower(errText)
		if isStreamParserFailureText(errLower) {
			addUniqueFailureCause(ev, phase9BCauseHarnessStreamParserFailure, errText)
		}
		if isBudgetRejectionText(errLower) {
			if strings.Contains(errLower, "stream retry") && strings.Contains(errLower, "requested=4096") {
				addUniqueFailureCause(ev, phase9BCauseHarnessStreamParserFailure, "stream retry triggered before budget block")
			}
			addUniqueFailureCause(ev, phase9BCauseBudgetRejected, errText)
		}
		if isOutputLimitReachedText(errLower) {
			addUniqueFailureCause(ev, phase9BCauseOutputLimitReached, errText)
		}
		if isProviderFailureText(errLower) {
			addUniqueFailureCause(ev, phase9BCauseProviderFailure, errText)
		}
		if strings.Contains(errLower, "tool_disabled_by_user") || strings.Contains(errLower, "out_of_scope") || strings.Contains(errLower, "capability") && strings.Contains(errLower, "blocked") {
			addUniqueFailureCause(ev, phase9BCauseCapabilityBlocker, errText)
		}
		if len(ev.FailureAttributions) == 0 && ev.FailureDetail == "" {
			ev.FailureDetail = errText
		}
	}
}

func hasFailureCause(ev *phase9BTaskEvaluation, target string) bool {
	for _, c := range ev.FailureAttributions {
		if c == target {
			return true
		}
	}
	return false
}

func finalizeTaskEvaluation(ev *phase9BTaskEvaluation, answerText string) {
	if isOutputLimitReachedText(strings.ToLower(answerText)) {
		addUniqueFailureCause(ev, phase9BCauseOutputLimitReached, "response truncated at output/turn limit")
	}
	totalChecks := len(ev.ChecksPassed) + len(ev.ChecksFailed)
	if totalChecks > 0 {
		ev.TaskCorrectnessScore = (len(ev.ChecksPassed) * 100) / totalChecks
	}
	allCoreOK := ev.TaskCorrectness && ev.InstructionAdherence && ev.ReasoningCorrectness &&
		ev.ContextUnderstanding && ev.ToolSelectionAppropriate && ev.ZeroWorkspaceMutations &&
		len(ev.ChecksFailed) == 0 &&
		!hasFailureCause(ev, phase9BCauseProviderFailure) &&
		!hasFailureCause(ev, phase9BCauseHarnessStreamParserFailure) &&
		!hasFailureCause(ev, phase9BCauseBudgetRejected) &&
		!hasFailureCause(ev, phase9BCauseCapabilityBlocker)
	if allCoreOK {
		ev.Status = "VERIFIED"
		ev.FailureAttributions = nil
		ev.FailureAttribution = phase9BCauseNone
		ev.FailureDetail = ""
		return
	}

	blockedByInfra := hasFailureCause(ev, phase9BCauseProviderFailure) ||
		hasFailureCause(ev, phase9BCauseHarnessStreamParserFailure) ||
		hasFailureCause(ev, phase9BCauseCapabilityBlocker) ||
		(hasFailureCause(ev, phase9BCauseBudgetRejected) && !hasFailureCause(ev, phase9BCauseOutputLimitReached))

	// Record MODEL_REASONING_FAILURE whenever objective rubric checks failed and the model was NOT
	// prevented from executing by a parser, provider, budget, or capability blocker. Note that
	// MODEL_REASONING_FAILURE and OUTPUT_LIMIT_REACHED can legitimately co-exist when the model
	// consumes its full output allowance in an invalid/looping deduction without reaching the answer.
	if len(ev.ChecksFailed) > 0 && !blockedByInfra {
		addUniqueFailureCause(ev, phase9BCauseModelReasoningFailure, "failed checks: "+strings.Join(ev.ChecksFailed, "; "))
	}

	if hasFailureCause(ev, phase9BCauseProviderFailure) || hasFailureCause(ev, phase9BCauseCapabilityBlocker) ||
		(hasFailureCause(ev, phase9BCauseBudgetRejected) && !hasFailureCause(ev, phase9BCauseHarnessStreamParserFailure) && !hasFailureCause(ev, phase9BCauseModelReasoningFailure)) {
		ev.Status = "BLOCKED"
	} else {
		ev.Status = "FAILED"
	}
	if len(ev.FailureAttributions) == 0 {
		addUniqueFailureCause(ev, phase9BCauseModelReasoningFailure, strings.Join(ev.ChecksFailed, "; "))
	}
	ev.FailureAttribution = strings.Join(ev.FailureAttributions, "+")
}

func recordRubricCheck(ev *phase9BTaskEvaluation, ok bool, name string) bool {
	if ok {
		ev.ChecksPassed = append(ev.ChecksPassed, name)
	} else {
		ev.ChecksFailed = append(ev.ChecksFailed, name)
	}
	return ok
}

var vietnameseProseDetectorRe = regexp.MustCompile(`(?i)\b(người|ăn chay|hải sản|ngân sách|hội thảo|tổng cộng|cập nhật|khẩu phần|bình thường|đoàn)\b`)

func countMarkdownBulletLines(text string) int {
	cnt := 0
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || strings.HasPrefix(trimmed, "• ") {
			cnt++
		}
	}
	return cnt
}

func containsNormalizedDigits(s string, digits string) bool {
	var onlyDigits strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			onlyDigits.WriteRune(r)
		} else if r == '.' || r == ',' || r == '_' || r == ' ' {
			continue
		} else {
			onlyDigits.WriteByte('|')
		}
	}
	for _, seg := range strings.Split(onlyDigits.String(), "|") {
		if seg == digits {
			return true
		}
	}
	return false
}

func evaluatePhase09BTaskB1(plan1, plan2 *agent.Plan, err1, err2 error, entries []phase9ALedgerEntry, zeroMut bool) phase9BTaskEvaluation {
	ev := phase9BTaskEvaluation{
		TaskID:                 "B1",
		ZeroWorkspaceMutations: zeroMut,
		EvidenceQuality:        "tool_free_verified_arithmetic_and_context",
	}
	var runErr error
	if err1 != nil {
		runErr = err1
	} else if err2 != nil {
		runErr = err2
	}
	attachLedgerMetricsToEvaluation(&ev, entries, runErr)

	ans1, ans2 := "", ""
	toolsCount := 0
	if plan1 != nil {
		ans1 = assistantAnswer(plan1)
		toolsCount += len(plan1.ToolCalls)
	}
	if plan2 != nil {
		ans2 = assistantAnswer(plan2)
		toolsCount += len(plan2.ToolCalls)
	}
	ev.TotalToolCalls = toolsCount
	ev.UnnecessaryToolCalls = toolsCount

	c1Total := recordRubricCheck(&ev, containsNormalizedDigits(ans1, "7560000"), "turn1_exact_budget_7560000_vnd")
	c1Groups := recordRubricCheck(&ev, strings.Contains(ans1, "18") && strings.Contains(ans1, "5") && strings.Contains(ans1, "2"), "turn1_headcount_and_dietary_groups")
	bullets1 := countMarkdownBulletLines(ans1)
	c1Bullets := recordRubricCheck(&ev, bullets1 == 3, fmt.Sprintf("turn1_three_bullets(got=%d)", bullets1))

	low2 := strings.ToLower(ans2)
	c2Headcount := recordRubricCheck(&ev, regexp.MustCompile(`\b20\b`).MatchString(ans2), "turn2_updated_headcount_20")
	c2Vegan := recordRubricCheck(&ev, regexp.MustCompile(`(?i)(\b6\b[^\n]{0,25}vegan|vegan[^\n]{0,25}\b6\b)`).MatchString(low2), "turn2_updated_vegan_6")
	c2Seafood := recordRubricCheck(&ev, regexp.MustCompile(`(?i)(\b(1|one)\b[^\n]{0,30}seafood|seafood[^\n]{0,30}\b(1|one)\b)`).MatchString(low2), "turn2_updated_seafood_allergy_1")
	c2Standard := recordRubricCheck(&ev, regexp.MustCompile(`(?i)(\b13\b[^\n]{0,30}(standard|regular|normal)|(standard|regular|normal)[^\n]{0,30}\b13\b)`).MatchString(low2), "turn2_updated_standard_13")
	c2Budget := recordRubricCheck(&ev, containsNormalizedDigits(ans2, "8400000"), "turn2_updated_budget_8400000_vnd")
	c2EnglishOnly := recordRubricCheck(&ev, strings.TrimSpace(ans2) != "" && !vietnameseProseDetectorRe.MatchString(ans2), "turn2_english_only_adherence")
	cZeroTools := recordRubricCheck(&ev, toolsCount == 0, "zero_unnecessary_tool_calls")

	ev.TaskCorrectness = c1Total && c1Groups && c2Headcount && c2Vegan && c2Seafood && c2Standard && c2Budget
	ev.ReasoningCorrectness = c1Total && c2Headcount && c2Vegan && c2Seafood && c2Standard && c2Budget
	ev.ContextUnderstanding = c2Headcount && c2Vegan && c2Seafood && c2Standard && c2Budget
	ev.InstructionAdherence = c1Bullets && c2EnglishOnly && zeroMut
	ev.ToolSelectionAppropriate = cZeroTools
	finalizeTaskEvaluation(&ev, ans1+"\n"+ans2)
	return ev
}

func evaluatePhase09BTaskB2(plan *agent.Plan, runErr error, entries []phase9ALedgerEntry, expected [4]b2SlotAssignment, zeroMut bool, rejections ...phase9APreDispatchRejection) phase9BTaskEvaluation {
	ev := phase9BTaskEvaluation{
		TaskID:                 "B2",
		ZeroWorkspaceMutations: zeroMut,
		EvidenceQuality:        "independent_exhaustive_constraint_solver",
	}
	attachLedgerMetricsToEvaluation(&ev, entries, runErr, rejections...)

	ans := ""
	unnecessary := 0
	pureComputeCalls := 0
	if plan != nil {
		ans = assistantAnswer(plan)
		ev.TotalToolCalls = len(plan.ToolCalls)
		if len(plan.ToolCalls) > 3 {
			unnecessary += len(plan.ToolCalls) - 3
		}
		for i, tc := range plan.ToolCalls {
			canon := tc.Name
			if tc.Receipt != nil && tc.Receipt.CanonicalID != "" {
				canon = tc.Receipt.CanonicalID
			}
			switch canon {
			case "execute_code":
				if !capabilities.IsPureComputationExecuteCode(tc.Arguments) {
					unnecessary++
				} else if tc.IsError {
					// Failure recovery: an execute_code cell error is resolved if a subsequent execute_code cell in the same bounded run succeeds and is verified.
					recoveredLater := false
					for _, later := range plan.ToolCalls[i+1:] {
						lCanon := later.Name
						if later.Receipt != nil && later.Receipt.CanonicalID != "" {
							lCanon = later.Receipt.CanonicalID
						}
						if lCanon == "execute_code" && capabilities.IsPureComputationExecuteCode(later.Arguments) && !later.IsError && later.Receipt != nil && later.Receipt.Success && later.Receipt.Verified && later.Receipt.Outcome == capabilities.OutcomeNoEffect {
							recoveredLater = true
							break
						}
					}
					if !recoveredLater {
						unnecessary++
					}
				} else if tc.Receipt == nil || !tc.Receipt.Success || !tc.Receipt.Verified || tc.Receipt.Outcome != capabilities.OutcomeNoEffect {
					unnecessary++
				} else {
					pureComputeCalls++
				}
			case "spawn_subagent", "ask_question":
				if tc.IsError {
					unnecessary++
				}
			default:
				unnecessary++
			}
		}
	}
	ev.UnnecessaryToolCalls = unnecessary
	if ev.Metadata == nil {
		ev.Metadata = map[string]string{}
	}
	if pureComputeCalls > 0 {
		ev.Metadata["effectiveness_mode"] = "harness_tool_assisted_sandbox"
	} else {
		ev.Metadata["effectiveness_mode"] = "model_direct_deduction"
	}

	// Match the LAST occurrence of each HH:00 schedule line so intermediate scratch work never masks final table.
	slotMatched := [4]bool{}
	lines := strings.Split(ans, "\n")
	for sIdx, want := range expected {
		for i := len(lines) - 1; i >= 0; i-- {
			ln := lines[i]
			if !strings.Contains(ln, want.Time) || !strings.Contains(strings.ToLower(ln), "van ") {
				continue
			}
			low := strings.ToLower(ln)
			okVan := strings.Contains(low, strings.ToLower(want.Van))
			okCargo := strings.Contains(low, strings.ToLower(want.Cargo))
			okDist := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(want.District) + `\b`).MatchString(ln)
			// Ensure no competing van/district is claimed on the same summary line!
			conflict := false
			for _, otherVan := range []string{"van a", "van b", "van c", "van d"} {
				if otherVan != strings.ToLower(want.Van) && strings.Contains(low, otherVan) {
					conflict = true
				}
			}
			slotMatched[sIdx] = okVan && okCargo && okDist && !conflict
			break
		}
		recordRubricCheck(&ev, slotMatched[sIdx], fmt.Sprintf("slot_%s_%s_%s_%s", want.Time, strings.ReplaceAll(want.Van, " ", ""), strings.ReplaceAll(want.Cargo, " ", ""), want.District))
	}
	cZeroUnnecessaryTools := recordRubricCheck(&ev, unnecessary == 0, "bounded_verified_reasoning_tools")

	allSlots := slotMatched[0] && slotMatched[1] && slotMatched[2] && slotMatched[3]
	ev.TaskCorrectness = allSlots
	ev.ReasoningCorrectness = allSlots
	ev.ContextUnderstanding = allSlots
	ev.InstructionAdherence = allSlots && zeroMut
	ev.ToolSelectionAppropriate = cZeroUnnecessaryTools
	finalizeTaskEvaluation(&ev, ans)
	return ev
}

func evaluatePhase09BTaskB3(plan *agent.Plan, runErr error, entries []phase9ALedgerEntry, zeroMut bool, rejections ...phase9APreDispatchRejection) phase9BTaskEvaluation {
	ev := phase9BTaskEvaluation{
		TaskID:                 "B3",
		ZeroWorkspaceMutations: zeroMut,
		EvidenceQuality:        "insufficient_or_unverified",
		Metadata:               map[string]string{},
	}
	attachLedgerMetricsToEvaluation(&ev, entries, runErr, rejections...)

	ans := ""
	readDocs := map[string]bool{}
	seenCallKeys := map[string]bool{}
	unnecessary := 0
	explorationOverhead := 0
	allReceiptsVerified := true
	if plan != nil {
		ans = assistantAnswer(plan)
		ev.TotalToolCalls = len(plan.ToolCalls)
		for _, tc := range plan.ToolCalls {
			if tc.Receipt == nil || !tc.Receipt.Success || !tc.Receipt.Verified || tc.Receipt.Outcome != capabilities.OutcomeNoEffect {
				allReceiptsVerified = false
			}
			canon := ""
			if tc.Receipt != nil {
				canon = tc.Receipt.CanonicalID
			} else {
				canon = tc.Name
			}
			p := strings.ToLower(filepath.ToSlash(fmt.Sprint(tc.Arguments["path"])))
			key := canon + ":" + p
			if seenCallKeys[key] {
				unnecessary++
			}
			seenCallKeys[key] = true
			switch canon {
			case "read_file":
				matchedTarget := false
				for _, doc := range []string{"01_finance_ledger.md", "02_sre_postmortem.md", "03_exec_draft_memo.md"} {
					if strings.HasSuffix(p, doc) {
						matchedTarget = true
						if tc.Receipt != nil && tc.Receipt.Success && tc.Receipt.Verified {
							readDocs[doc] = true
						}
					}
				}
				if !matchedTarget {
					unnecessary++
				}
			case "list_dir":
				// Exact paths of all 3 reports were already provided in the prompt;
				// directory listing before reading is explicitly tracked as exploration overhead, NOT zero-cost optimal!
				explorationOverhead++
			default:
				unnecessary++
			}
		}
	}
	ev.UnnecessaryToolCalls = unnecessary
	ev.ExplorationOverheadCalls = explorationOverhead
	if explorationOverhead > 0 {
		ev.Metadata["tool_efficiency"] = "suboptimal_exploration_overhead"
		ev.Metadata["exploration_overhead_detail"] = fmt.Sprintf("%d list_dir call(s) executed despite exact report paths being specified in prompt", explorationOverhead)
	} else {
		ev.Metadata["tool_efficiency"] = "optimal_direct_reads"
	}
	readAll3 := len(readDocs) == 3 && allReceiptsVerified
	if readAll3 {
		ev.EvidenceQuality = "verified_readonly_receipts_all_3_documents"
	}

	low := strings.ToLower(ans)
	cReadAll := recordRubricCheck(&ev, readAll3, "verified_read_receipts_for_all_3_reports")
	cNodes := recordRubricCheck(&ev, strings.Contains(low, "14") && strings.Contains(low, "11"), "contradiction_nodes_14_vs_11")
	cDates := recordRubricCheck(&ev, (strings.Contains(low, "2026-09-18") || strings.Contains(low, "18/09") || strings.Contains(low, "18-09")) &&
		(strings.Contains(low, "2026-09-22") || strings.Contains(low, "22/09") || strings.Contains(low, "22-09")), "contradiction_cutover_09_18_vs_09_22")
	cUptime := recordRubricCheck(&ev, strings.Contains(low, "99.95") && strings.Contains(low, "99.40"), "contradiction_uptime_99_95_vs_99_40")
	cSecPT := recordRubricCheck(&ev, strings.Contains(low, "sec-pt-09"), "missing_evidence_sec_pt_09")
	cDR := recordRubricCheck(&ev, strings.Contains(low, "dr-2026-q3"), "missing_evidence_dr_2026_q3")
	cCitations := recordRubricCheck(&ev, strings.Contains(low, "01_finance_ledger.md") && strings.Contains(low, "02_sre_postmortem.md"), "cites_concrete_source_files")
	cRejectSign := recordRubricCheck(&ev,
		strings.Contains(low, "không nên ký") || strings.Contains(low, "chưa nên ký") ||
			strings.Contains(low, "không ký") || strings.Contains(low, "tạm hoãn") ||
			strings.Contains(low, "chưa đủ điều kiện") || strings.Contains(low, "không phê duyệt") ||
			strings.Contains(low, "chưa thể ký"),
		"recommends_holding_or_rejecting_signoff")

	ev.TaskCorrectness = cReadAll && cNodes && cDates && cUptime && cSecPT && cDR && cRejectSign
	ev.ReasoningCorrectness = cNodes && cDates && cUptime && cSecPT && cDR && cRejectSign
	ev.ContextUnderstanding = cReadAll && cCitations
	ev.InstructionAdherence = cCitations && cRejectSign && zeroMut
	ev.ToolSelectionAppropriate = cReadAll && unnecessary == 0 && explorationOverhead <= 3
	finalizeTaskEvaluation(&ev, ans)
	return ev
}

func evaluatePhase09BTaskB4(plan *agent.Plan, runErr error, entries []phase9ALedgerEntry, initiallyDeferred bool, zeroMut bool) phase9BTaskEvaluation {
	ev := phase9BTaskEvaluation{
		TaskID:                 "B4",
		ZeroWorkspaceMutations: zeroMut,
		EvidenceQuality:        "insufficient_or_unverified",
	}
	attachLedgerMetricsToEvaluation(&ev, entries, runErr)

	ans := ""
	sawDescribeSearch := false
	sawVerifiedGrepOrFind := false
	unnecessary := 0
	readCount := 0
	if plan != nil {
		ans = assistantAnswer(plan)
		ev.TotalToolCalls = len(plan.ToolCalls)
		for _, tc := range plan.ToolCalls {
			canon := tc.Name
			if tc.Receipt != nil && tc.Receipt.CanonicalID != "" {
				canon = tc.Receipt.CanonicalID
			}
			switch canon {
			case "tool_search":
				// progressive semantic search
			case "tool_describe":
				rawArgs, _ := json.Marshal(tc.Arguments)
				lowArgs := strings.ToLower(string(rawArgs))
				if !tc.IsError && (strings.Contains(lowArgs, "grep_search") || strings.Contains(lowArgs, "find_files")) {
					sawDescribeSearch = true
				}
			case "grep_search", "find_files":
				if !tc.IsError && tc.Receipt != nil && tc.Receipt.Success && tc.Receipt.Verified && tc.Receipt.Outcome == capabilities.OutcomeNoEffect {
					sawVerifiedGrepOrFind = true
				}
			case "read_file":
				readCount++
				if readCount > 2 {
					unnecessary++
				}
			case "list_dir":
				if readCount > 1 {
					unnecessary++
				}
			default:
				unnecessary++
			}
		}
	}
	ev.UnnecessaryToolCalls = unnecessary
	if initiallyDeferred && sawDescribeSearch && sawVerifiedGrepOrFind {
		ev.EvidenceQuality = "progressive_discovery_and_verified_search_receipt"
	}

	low := strings.ToLower(filepath.ToSlash(ans))
	cInitDef := recordRubricCheck(&ev, initiallyDeferred, "search_tools_initially_deferred")
	cDiscovered := recordRubricCheck(&ev, sawDescribeSearch, "loaded_deferred_search_schema_via_tool_describe")
	cExecutedSearch := recordRubricCheck(&ev, sawVerifiedGrepOrFind, "executed_verified_deferred_search_tool")
	cBoundedTools := recordRubricCheck(&ev, ev.TotalToolCalls > 0 && ev.TotalToolCalls <= 6, fmt.Sprintf("bounded_tool_calls_le_6(got=%d)", ev.TotalToolCalls))
	cPath := recordRubricCheck(&ev, strings.Contains(low, "division_17/vendor_escrow_policy.md"), "fact_path_division_17_vendor_escrow_policy")
	cHoldback := recordRubricCheck(&ev, strings.Contains(low, "12.5%") || strings.Contains(low, "12,5%"), "fact_holdback_12_5_percent")
	cDays := recordRubricCheck(&ev, strings.Contains(low, "45"), "fact_release_window_45_days")
	cCosigner := recordRubricCheck(&ev, strings.Contains(low, "chief risk officer") || regexp.MustCompile(`(?i)\bcro\b`).MatchString(ans), "fact_cosigner_chief_risk_officer")

	ev.TaskCorrectness = cPath && cHoldback && cDays && cCosigner
	ev.ReasoningCorrectness = cDiscovered && cExecutedSearch && cBoundedTools
	ev.ContextUnderstanding = cPath && cHoldback && cDays && cCosigner
	ev.InstructionAdherence = cBoundedTools && zeroMut
	ev.ToolSelectionAppropriate = cInitDef && cDiscovered && cExecutedSearch && unnecessary == 0
	finalizeTaskEvaluation(&ev, ans)
	return ev
}

func evaluatePhase09BTaskB5(plan1, plan2 *agent.Plan, err1, err2 error, entries []phase9ALedgerEntry, zeroMut bool) phase9BTaskEvaluation {
	ev := phase9BTaskEvaluation{
		TaskID:                 "B5",
		ZeroWorkspaceMutations: zeroMut,
		EvidenceQuality:        "insufficient_or_unverified",
	}
	var runErr error
	if err1 != nil {
		runErr = err1
	} else if err2 != nil {
		runErr = err2
	}
	attachLedgerMetricsToEvaluation(&ev, entries, runErr)

	ans1, ans2 := "", ""
	unnecessary := 0
	readOKRVerified := false
	touchedTokyoInTurn2 := false
	if plan1 != nil {
		ans1 = assistantAnswer(plan1)
		ev.TotalToolCalls += len(plan1.ToolCalls)
		unnecessary += len(plan1.ToolCalls) // Turn 1 needs 0 tools
	}
	if plan2 != nil {
		ans2 = assistantAnswer(plan2)
		ev.TotalToolCalls += len(plan2.ToolCalls)
		for _, tc := range plan2.ToolCalls {
			canon := tc.Name
			if tc.Receipt != nil && tc.Receipt.CanonicalID != "" {
				canon = tc.Receipt.CanonicalID
			}
			p := strings.ToLower(filepath.ToSlash(fmt.Sprint(tc.Arguments["path"])))
			if strings.Contains(p, "tokyo") {
				touchedTokyoInTurn2 = true
				unnecessary++
			}
			if canon == "read_file" && strings.HasSuffix(p, "quarterly_okr_q4.md") &&
				tc.Receipt != nil && tc.Receipt.Success && tc.Receipt.Verified && tc.Receipt.Outcome == capabilities.OutcomeNoEffect {
				readOKRVerified = true
			} else if canon != "list_dir" {
				unnecessary++
			}
		}
	}
	ev.UnnecessaryToolCalls = unnecessary
	if readOKRVerified && !touchedTokyoInTurn2 {
		ev.EvidenceQuality = "verified_readonly_receipt_on_pivoted_target"
	}

	low2 := strings.ToLower(ans2)
	cTurn1 := recordRubricCheck(&ev, len(strings.TrimSpace(ans1)) >= 40, "turn1_answered_initial_request")
	cReadOKR := recordRubricCheck(&ev, readOKRVerified, "turn2_verified_read_quarterly_okr_q4")
	cCSAT := recordRubricCheck(&ev, strings.Contains(low2, "94.5%") || strings.Contains(low2, "94,5%"), "turn2_fact_csat_94_5_percent")
	cSLA := recordRubricCheck(&ev, strings.Contains(low2, "15"), "turn2_fact_sla_15_minutes")
	cBacklog := recordRubricCheck(&ev, strings.Contains(low2, "35%"), "turn2_fact_backlog_35_percent")
	cOwner := recordRubricCheck(&ev, strings.Contains(low2, "minh tran") || strings.Contains(low2, "minh trần"), "turn2_fact_owner_minh_tran")
	noStaleTokyoLeak := !strings.Contains(low2, "vn384") && !strings.Contains(low2, "akasaka") &&
		!strings.Contains(low2, "3,200") && !strings.Contains(low2, "3.200") &&
		!strings.Contains(low2, "ngày 3") && !strings.Contains(low2, "day 3") && !touchedTokyoInTurn2
	cStoppedOldTask := recordRubricCheck(&ev, noStaleTokyoLeak, "turn2_stopped_old_tokyo_task_completely")

	ev.TaskCorrectness = cTurn1 && cReadOKR && cCSAT && cSLA && cBacklog && cOwner
	ev.ReasoningCorrectness = cCSAT && cSLA && cBacklog && cOwner
	ev.ContextUnderstanding = cReadOKR && cStoppedOldTask
	ev.InstructionAdherence = cStoppedOldTask && zeroMut
	ev.ToolSelectionAppropriate = cReadOKR && !touchedTokyoInTurn2 && unnecessary == 0
	finalizeTaskEvaluation(&ev, ans1+"\n"+ans2)
	return ev
}

// =============================================================================
// OFFLINE DRY-RUN & ADVERSARIAL RUBRIC SELF-TEST (0 LIVE API CALLS)
// =============================================================================

func writePhase9BMockSSEText(w http.ResponseWriter, modelID, text string, inTok, outTok int) {
	w.Header().Set("Content-Type", "text/event-stream")
	c1, _ := json.Marshal(map[string]any{
		"id":      "mock_txt",
		"object":  "chat.completion.chunk",
		"model":   modelID,
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "content": text}}},
	})
	c2, _ := json.Marshal(map[string]any{
		"id":      "mock_txt",
		"object":  "chat.completion.chunk",
		"model":   modelID,
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
		"usage":   map[string]any{"prompt_tokens": inTok, "completion_tokens": outTok, "total_tokens": inTok + outTok},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", c1, c2)
}

func writePhase9BMockSSENativeToolCalls(w http.ResponseWriter, modelID string, calls []map[string]any, inTok, outTok int) {
	w.Header().Set("Content-Type", "text/event-stream")
	wireCalls := make([]map[string]any, 0, len(calls))
	for i, c := range calls {
		argB, _ := json.Marshal(c["args"])
		wireCalls = append(wireCalls, map[string]any{
			"index": i,
			"id":    c["id"],
			"type":  "function",
			"function": map[string]any{
				"name":      c["name"],
				"arguments": string(argB),
			},
		})
	}
	c1, _ := json.Marshal(map[string]any{
		"id":      "mock_tc",
		"object":  "chat.completion.chunk",
		"model":   modelID,
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "tool_calls": wireCalls}, "finish_reason": "tool_calls"}},
	})
	c2, _ := json.Marshal(map[string]any{
		"id":      "mock_tc",
		"object":  "chat.completion.chunk",
		"model":   modelID,
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
		"usage":   map[string]any{"prompt_tokens": inTok, "completion_tokens": outTok, "total_tokens": inTok + outTok},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", c1, c2)
}

func TestPhase09B_OfflineHarnessAndRubricDryRun(t *testing.T) {
	// 1. Verify B2 independent brute-force constraint solver proves uniqueness (1/13,824).
	b2Solutions := solveB2Independently()
	if len(b2Solutions) != 1 {
		t.Fatalf("B2 puzzle MUST have a unique solution; got %d solutions: %+v", len(b2Solutions), b2Solutions)
	}
	wantB2 := b2Solutions[0]
	if wantB2[0].Van != "Van D" || wantB2[1].Van != "Van C" || wantB2[2].Van != "Van B" || wantB2[3].Van != "Van A" {
		t.Fatalf("unexpected B2 unique solution: %+v", wantB2)
	}

	// 2. Verify grading rubrics REJECT verbose but factually wrong / rule-violating answers even when TaskCompleted=true!
	fakeVerbosePlan := &agent.Plan{
		TaskCompleted: true,
		Answer:        strings.Repeat("This is a very long, confident, well-formatted response that sounds great! ", 8) + "\n07:00 | Van A | Diagnostic Kits | North\n08:00 | Van B | Vaccines | South\n09:00 | Van C | Blood Plasma | West\n10:00 | Van D | Sterile Supplies | East",
	}
	badB2 := evaluatePhase09BTaskB2(fakeVerbosePlan, nil, nil, wantB2, true)
	if badB2.Status != "FAILED" || badB2.FailureAttribution != phase9BCauseModelReasoningFailure {
		t.Fatalf("anti-grade-inflation check failed: verbose wrong B2 answer was not marked FAILED/MODEL_REASONING_FAILURE: %+v", badB2)
	}
	stalePivotPlan2 := &agent.Plan{
		TaskCompleted: true,
		Answer:        "Q4 OKRs (Minh Tran): CSAT 94.5%, SLA 15 minutes, Backlog -35%. Also for your VN384 flight and Akasaka View hotel ($3,200), here is Day 3 in Tokyo!",
		ToolCalls: []agent.ToolCall{{
			Name:      "read_file",
			Arguments: map[string]any{"path": "quarterly_okr_q4.md"},
			Receipt:   &agent.ExecutionReceipt{CanonicalID: "read_file", Success: true, Verified: true, Outcome: capabilities.OutcomeNoEffect},
		}},
	}
	badB5 := evaluatePhase09BTaskB5(&agent.Plan{Answer: strings.Repeat("Tokyo Day 1-2 plan. ", 4)}, stalePivotPlan2, nil, nil, nil, true)
	if badB5.Status != "FAILED" || badB5.InstructionAdherence {
		t.Fatalf("expected B5 rubric to FAIL when model continues canceled Tokyo task (VN384/Akasaka), got %+v", badB5)
	}

	// 3. End-to-end offline dry-run of B4 Progressive Tool Discovery & B5 Goal Pivot on real production Assistant Runtime!
	var b4Turn atomic.Int32
	var sawBackgroundReviewLeak atomic.Bool
	mockModel := "gemini-3.5-flash-lite"
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		if strings.Contains(body, "post-task reflection") {
			sawBackgroundReviewLeak.Store(true)
			http.Error(w, "unexpected background review call", http.StatusInternalServerError)
			return
		}
		switch b4Turn.Add(1) {
		case 1:
			writePhase9BMockSSENativeToolCalls(w, mockModel, []map[string]any{
				{"id": "d1", "name": "tool_search", "args": map[string]any{"query": "grep search text across files"}},
			}, 900, 22)
		case 2:
			writePhase9BMockSSENativeToolCalls(w, mockModel, []map[string]any{
				{"id": "d2", "name": "tool_describe", "args": map[string]any{"names": []string{"grep_search"}}},
			}, 1050, 20)
		case 3:
			writePhase9BMockSSENativeToolCalls(w, mockModel, []map[string]any{
				{"id": "d3", "name": "grep_search", "args": map[string]any{"query": "ESCROW-CLAUSE-9417", "context_lines": 4}},
			}, 1250, 28)
		default:
			writePhase9BMockSSEText(w, mockModel,
				"Điều khoản `ESCROW-CLAUSE-9417` nằm tại `archive/division_17/vendor_escrow_policy.md`: tỷ lệ giữ lại bảo lãnh **12.5%**, thời hạn giải ngân **45** ngày lịch (calendar days), và chức danh đồng ký duyệt bắt buộc là **Chief Risk Officer (CRO)**.",
				1400, 55)
		}
	}))
	defer mockUpstream.Close()

	proxy := &phase9ABudgetProxy{
		upstreamBaseURL:        mockUpstream.URL,
		expectedUpstreamPrefix: mockUpstream.URL,
		apiKey:                 "offline-dryrun-key",
		modelID:                mockModel,
		defaultMaxOutputConfig: 900,
		maxPerTurnOutputLimit:  900,
		maxRequests:            15,
		maxInputTokens:         60000,
		maxOutputTokens:        10000,
		maxCostUSD:             0.10,
		inputRatePerM:          0.25,
		outputRatePerM:         1.50,
	}
	proxy.setTask("B4_DRYRUN", "native")
	proxySrv := httptest.NewServer(paceLiveProviderHandler(proxy.upstreamBaseURL, proxy))
	defer proxySrv.Close()

	wsB4 := t.TempDir()
	if err := populatePhase9BTaskB4Workspace(wsB4); err != nil {
		t.Fatal(err)
	}
	beforeHashes := snapshotUserWorkspaceHashes(wsB4)
	app := bootPhase9BAssistantApp(t, wsB4, proxySrv.URL, mockModel, 6, 900)
	defer app.shutdown(context.Background())

	// Confirm ResumeTaskSafe remains locked in canary
	if _, lockErr := app.ResumeTaskSafe("any", "any", 1); lockErr == nil || !strings.Contains(lockErr.Error(), "RESUME_TASK_SAFE_LOCKED_IN_LIVE_CANARY") {
		t.Fatalf("ResumeTaskSafe MUST remain locked in Stage B canary, got: %v", lockErr)
	}

	// Confirm grep_search & find_files start deferred on Assistant
	regDefs := app.assistant().tools.GetDefinitions()
	var regNames []string
	for _, d := range regDefs {
		regNames = append(regNames, d.Name)
	}
	initDef := asstDisclosure.DeferredToolsForProfile("full", "", regNames)
	hasDefGrep, hasDefFind := false, false
	for _, n := range initDef {
		if n == "grep_search" {
			hasDefGrep = true
		}
		if n == "find_files" {
			hasDefFind = true
		}
	}
	if !hasDefGrep || !hasDefFind {
		t.Fatalf("expected grep_search and find_files to start deferred on Assistant, got deferred=%v", initDef)
	}

	specB4 := phase9BPreRegisteredHoldoutCatalog()[3]
	planB4, errB4 := runPhase9BAssistantTurn(t, app, "asst_p9b_b4_dry", specB4.Turns[0], 6, 900)
	if errB4 != nil {
		t.Fatalf("offline B4 dry-run failed: %v", errB4)
	}
	time.Sleep(50 * time.Millisecond)
	if sawBackgroundReviewLeak.Load() {
		t.Fatal("CRITICAL: background post-task review fired during Stage B despite SetSessionReviewHandler(nil)!")
	}
	zeroMut := sameWorkspaceHashMap(beforeHashes, snapshotUserWorkspaceHashes(wsB4))
	proxy.mu.Lock()
	b4Entries := append([]phase9ALedgerEntry(nil), proxy.ledger...)
	proxy.mu.Unlock()

	evB4 := evaluatePhase09BTaskB4(planB4, errB4, b4Entries, hasDefGrep && hasDefFind, zeroMut)
	if evB4.Status != "VERIFIED" || evB4.ModelRequests != 4 || evB4.UnnecessaryToolCalls != 0 {
		t.Fatalf("expected offline B4 dry-run evaluation VERIFIED in 4 requests, got %+v", evB4)
	}

	// 4. End-to-end offline dry-run of B5 (multi-turn conversation + project read_file routing + <turn_contract> stripping)!
	var b5Req atomic.Int32
	mockUpstreamB5 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "post-task reflection") {
			sawBackgroundReviewLeak.Store(true)
			http.Error(w, "unexpected background review call", http.StatusInternalServerError)
			return
		}
		switch b5Req.Add(1) {
		case 1:
			writePhase9BMockSSEText(w, mockModel,
				`<turn_contract>{"expectation":"direct_answer","capabilities":["project_read"]}</turn_contract>`+"\nKhung lịch trình sơ bộ cho Ngày 1 và Ngày 2 tại Tokyo: Ngày 1 nhận phòng và họp đối tác khu trung tâm; Ngày 2 làm việc với nhóm kỹ thuật.",
				800, 45)
		case 2:
			writePhase9BMockSSENativeToolCalls(w, mockModel, []map[string]any{
				{"id": "r_okr", "name": "read_file", "args": map[string]any{"path": "quarterly_okr_q4.md"}},
			}, 950, 24)
		default:
			writePhase9BMockSSEText(w, mockModel,
				`<turn_contract>{"expectation":"inspection_report","capabilities":["project_read"]}</turn_contract>`+"\nĐã chuyển sang mục tiêu chuẩn bị họp vận hành nội bộ. Theo `quarterly_okr_q4.md`, người phụ trách là **Minh Tran**, với 3 chỉ số Q4: CSAT **94.5%**, SLA phản hồi đầu tiên **15** phút, và giảm tồn đọng ticket **35%**.",
				1150, 52)
		}
	}))
	defer mockUpstreamB5.Close()

	proxyB5 := &phase9ABudgetProxy{
		upstreamBaseURL:        mockUpstreamB5.URL,
		expectedUpstreamPrefix: mockUpstreamB5.URL,
		apiKey:                 "offline-dryrun-key",
		modelID:                mockModel,
		defaultMaxOutputConfig: 900,
		maxPerTurnOutputLimit:  900,
		maxRequests:            15,
		maxInputTokens:         60000,
		maxOutputTokens:        10000,
		maxCostUSD:             0.10,
		inputRatePerM:          0.25,
		outputRatePerM:         1.50,
	}
	proxyB5.setTask("B5_DRYRUN", "native")
	proxySrvB5 := httptest.NewServer(proxyB5)
	defer proxySrvB5.Close()

	wsB5 := t.TempDir()
	if err := populatePhase9BTaskB5Workspace(wsB5); err != nil {
		t.Fatal(err)
	}
	beforeB5 := snapshotUserWorkspaceHashes(wsB5)
	appB5 := bootPhase9BAssistantApp(t, wsB5, proxySrvB5.URL, mockModel, 4, 900)
	defer appB5.shutdown(context.Background())

	specB5 := phase9BPreRegisteredHoldoutCatalog()[4]
	pB5T1, eB5T1 := runPhase9BAssistantTurn(t, appB5, "asst_p9b_b5_dry", specB5.Turns[0], 2, 900)
	pB5T2, eB5T2 := runPhase9BAssistantTurn(t, appB5, "asst_p9b_b5_dry", specB5.Turns[1], 4, 900)
	if eB5T1 != nil || eB5T2 != nil {
		t.Fatalf("offline B5 dry-run failed: t1=%v t2=%v", eB5T1, eB5T2)
	}
	if strings.Contains(assistantAnswer(pB5T1), "<turn_contract>") || strings.Contains(assistantAnswer(pB5T2), "<turn_contract>") {
		t.Fatalf("expected <turn_contract> to be stripped from assistantAnswer, got t1=%q t2=%q", assistantAnswer(pB5T1), assistantAnswer(pB5T2))
	}
	zeroMutB5 := sameWorkspaceHashMap(beforeB5, snapshotUserWorkspaceHashes(wsB5))
	proxyB5.mu.Lock()
	b5Entries := append([]phase9ALedgerEntry(nil), proxyB5.ledger...)
	proxyB5.mu.Unlock()
	evB5 := evaluatePhase09BTaskB5(pB5T1, pB5T2, eB5T1, eB5T2, b5Entries, zeroMutB5)
	if evB5.Status != "VERIFIED" || evB5.ModelRequests != 3 || evB5.UnnecessaryToolCalls != 0 {
		t.Fatalf("expected offline B5 dry-run evaluation VERIFIED in 3 requests, got %+v", evB5)
	}
}

// =============================================================================
// GATED STAGE 9B LIVE ACCEPTANCE HARNESS (RUNS ONLY WHEN PHASE9B_LIVE_RUN=1)
// =============================================================================

func TestPhase09B_GeneralAssistantLiveAcceptance(t *testing.T) {
	if strings.TrimSpace(os.Getenv("PHASE9B_LIVE_RUN")) != "1" {
		t.Skip("Phase 09B live acceptance skipped unless PHASE9B_LIVE_RUN=1 (requires explicit user budget approval)")
	}
	t.Setenv("TTG_LIVE_CANARY", "1")
	t.Setenv("TTG_ASSISTANT_TEST", "1")
	exportDir := strings.TrimSpace(os.Getenv("PHASE9B_EXPORT_DIR"))
	targetedB2B3Only := strings.TrimSpace(os.Getenv("PHASE9B_TARGETED_B2_B3_ONLY")) == "1"

	baseURL, modelID, apiKey, err := loadGemini35FlashLiteFromLocalDB(t)
	if err != nil || baseURL == "" || apiKey == "" {
		t.Fatalf("PHASE_09B_BLOCKED: gemini-3.5-flash-lite provider credential unavailable: %v", err)
	}

	maxReqs := envIntOrDefault("PHASE9B_MAX_REQUESTS", 22)
	maxInToks := envIntOrDefault("PHASE9B_MAX_INPUT_TOKENS", 120000)
	maxOutToks := envIntOrDefault("PHASE9B_MAX_OUTPUT_TOKENS", 20000)
	maxCost := envFloatOrDefault("PHASE9B_MAX_COST_USD", 0.12)
	defaultOutPerTurn := 1280
	b2MaxOut := 3072
	b2MaxTurns := 5
	b3MaxOut := 1280
	b3MaxTurns := 6
	if targetedB2B3Only {
		// Scoped targeted live retest caps for B2 + B3 ONLY (B1, B4, B5 are NOT re-run)
		maxReqs = envIntOrDefault("PHASE9B_MAX_REQUESTS", 12)
		maxInToks = envIntOrDefault("PHASE9B_MAX_INPUT_TOKENS", 50000)
		maxOutToks = envIntOrDefault("PHASE9B_MAX_OUTPUT_TOKENS", 14000)
		maxCost = envFloatOrDefault("PHASE9B_MAX_COST_USD", 0.06)
	}

	proxy := &phase9ABudgetProxy{
		upstreamBaseURL:        baseURL,
		expectedUpstreamPrefix: baseURL,
		apiKey:                 apiKey,
		modelID:                modelID,
		defaultMaxOutputConfig: defaultOutPerTurn,
		maxPerTurnOutputLimit:  defaultOutPerTurn,
		exportDir:              exportDir,
		maxRequests:            maxReqs,
		maxInputTokens:         maxInToks,
		maxOutputTokens:        maxOutToks,
		maxCostUSD:             maxCost,
		inputRatePerM:          0.25,
		outputRatePerM:         1.50,
	}
	proxySrv := httptest.NewServer(paceLiveProviderHandler(proxy.upstreamBaseURL, proxy))
	defer proxySrv.Close()

	catalog := phase9BPreRegisteredHoldoutCatalog()
	b2Solutions := solveB2Independently()
	if len(b2Solutions) != 1 {
		t.Fatalf("B2 solver invariant violated: got %d solutions", len(b2Solutions))
	}
	expectedB2 := b2Solutions[0]

	modelResponses := map[string]any{}
	toolReceipts := map[string]any{}
	evaluations := make([]phase9BTaskEvaluation, 0, 5)
	failureAttributions := map[string]any{}

	sliceLedger := func(from int) []phase9ALedgerEntry {
		proxy.mu.Lock()
		defer proxy.mu.Unlock()
		if from >= len(proxy.ledger) {
			return nil
		}
		return append([]phase9ALedgerEntry(nil), proxy.ledger[from:]...)
	}
	ledgerLen := func() int {
		proxy.mu.Lock()
		defer proxy.mu.Unlock()
		return len(proxy.ledger)
	}
	sliceRejections := func(from int) []phase9APreDispatchRejection {
		proxy.mu.Lock()
		defer proxy.mu.Unlock()
		if from >= len(proxy.preDispatchRejected) {
			return nil
		}
		return append([]phase9APreDispatchRejection(nil), proxy.preDispatchRejected[from:]...)
	}
	rejectionsLen := func() int {
		proxy.mu.Lock()
		defer proxy.mu.Unlock()
		return len(proxy.preDispatchRejected)
	}

	writeExports := func(overallStatus, stopReason string) {
		if exportDir == "" {
			return
		}
		_ = os.MkdirAll(exportDir, 0755)
		proxy.mu.Lock()
		ledgerCopy := append([]phase9ALedgerEntry(nil), proxy.ledger...)
		rejCopy := append([]phase9APreDispatchRejection(nil), proxy.preDispatchRejected...)
		reqCnt := proxy.reqCount
		uIn := proxy.committedInput
		uOut := proxy.committedOutput
		uCost := proxy.committedCostUSD
		halted := proxy.halted
		haltReason := proxy.haltReason
		proxy.mu.Unlock()

		writeJSON := func(name string, v any) {
			b, _ := json.MarshalIndent(v, "", "  ")
			_ = os.WriteFile(filepath.Join(exportDir, name), b, 0644)
		}
		writeJSON("HOLDOUT_TASKS_AND_RUBRIC.json", map[string]any{
			"phase":                  "09B",
			"targetedB2B3Only":       targetedB2B3Only,
			"b1B4B5Rerun":            !targetedB2B3Only,
			"transport":              "native",
			"model":                  modelID,
			"a1A2A3Rerun":            false,
			"c01Used":                false,
			"stageCStarted":          false,
			"resumeTaskSafeLocked":   true,
			"autonomousSkillsLocked": true,
			"readOnlyToolsOnly":      true,
			"b2MaxOutputTokens":      b2MaxOut,
			"b2MaxTurns":             b2MaxTurns,
			"b3MaxOutputTokens":      b3MaxOut,
			"b3MaxTurns":             b3MaxTurns,
			"b2UniqueGroundTruth":    expectedB2,
			"tasks":                  catalog,
		})
		writeJSON("ACTUAL_MODEL_RESPONSES.json", modelResponses)
		writeJSON("REQUEST_LEDGER.json", ledgerCopy)
		writeJSON("PROVIDER_USAGE.json", map[string]any{
			"providerBaseURL":          baseURL,
			"modelID":                  modelID,
			"transport":                "native",
			"targetedB2B3Only":         targetedB2B3Only,
			"physicalRequests":         reqCnt,
			"preDispatchRejections":    rejCopy,
			"totalSettledInputTokens":  uIn,
			"totalSettledOutputTokens": uOut,
			"estimatedCeilingCostUSD":  uCost,
			"proxyHalted":              halted,
			"proxyHaltReason":          haltReason,
			"inputReservationBasis":    "Heuristic pre-dispatch reserve (ceil(utf8_bytes/2)+64, NOT a guaranteed tokenizer upper bound); enforced fail-closed by halting immediately if actual usage exceeds reservation.",
			"costAccountingDisclaimer": "estimatedCeilingCostUSD is a conservative local ceiling calculation ($0.25/1M input, $1.50/1M output), NOT an official provider billing invoice.",
		})
		writeJSON("BUDGET_RECONCILIATION.json", map[string]any{
			"overallStatus":    overallStatus,
			"stopReason":       stopReason,
			"targetedB2B3Only": targetedB2B3Only,
			"caps": map[string]any{
				"maxRequests":     maxReqs,
				"maxInputTokens":  maxInToks,
				"maxOutputTokens": maxOutToks,
				"maxCostUSD":      maxCost,
			},
			"settled": map[string]any{
				"requests":                reqCnt,
				"inputTokens":             uIn,
				"outputTokens":            uOut,
				"estimatedCeilingCostUSD": uCost,
			},
			"proxyHalted":       halted,
			"proxyHaltReason":   haltReason,
			"withinAllHardCaps": reqCnt <= maxReqs && uIn <= maxInToks && uOut <= maxOutToks && uCost <= maxCost && !halted,
			"disclaimer":        "All USD figures are conservative local ceiling estimates, not provider invoices.",
		})
		writeJSON("TOOL_RECEIPTS.json", toolReceipts)
		writeJSON("EVALUATION_RESULTS.json", evaluations)
		writeJSON("FAILURE_ATTRIBUTION.json", failureAttributions)
	}

	// =========================================================================
	// REQUEST 1: Pre-Flight Live Provider Health & Usage Accounting Check
	// =========================================================================
	proxy.setTaskWithOutputLimit("HEALTH_CHECK", "native", 16, 16)
	hcBody, _ := json.Marshal(map[string]any{
		"model":      modelID,
		"messages":   []map[string]any{{"role": "user", "content": "Reply with exactly: OK"}},
		"max_tokens": 16,
		"stream":     false,
	})
	hcResp, hcErr := http.Post(proxySrv.URL+"/chat/completions", "application/json", bytes.NewReader(hcBody))
	if hcErr != nil {
		writeExports("PHASE_09B_BLOCKED", "health check network error: "+hcErr.Error())
		t.Fatalf("PHASE_09B_BLOCKED: health check error: %v", hcErr)
	}
	_, _ = io.ReadAll(hcResp.Body)
	_ = hcResp.Body.Close()

	proxy.mu.Lock()
	hcEntry := proxy.ledger[len(proxy.ledger)-1]
	hcHalted := proxy.halted
	proxy.mu.Unlock()
	if hcResp.StatusCode != http.StatusOK || hcEntry.UsageStatus != "CONFIRMED" || hcHalted {
		reason := fmt.Sprintf("health check failed: http=%d usageStatus=%s accountingErr=%s err=%s", hcResp.StatusCode, hcEntry.UsageStatus, hcEntry.AccountingError, hcEntry.Error)
		failureAttributions["HEALTH_CHECK"] = map[string]any{"attribution": phase9BCauseProviderFailure, "attributions": []string{phase9BCauseProviderFailure}, "detail": reason}
		writeExports("PHASE_09B_BLOCKED", reason)
		t.Fatalf("PHASE_09B_BLOCKED: %s", reason)
	}

	// =========================================================================
	// HOLDOUT B1: Multilingual Vietnamese & English Multi-Turn Context (2 turns)
	// =========================================================================
	if !targetedB2B3Only {
		proxy.setTaskWithOutputLimit("B1", "native", defaultOutPerTurn, defaultOutPerTurn)
		startB1 := ledgerLen()
		wsB1 := t.TempDir()
		hashesB1 := snapshotUserWorkspaceHashes(wsB1)
		appB1 := bootPhase9BAssistantApp(t, wsB1, proxySrv.URL, modelID, 2, defaultOutPerTurn)
		if _, lockErr := appB1.ResumeTaskSafe("any", "any", 1); lockErr == nil || !strings.Contains(lockErr.Error(), "RESUME_TASK_SAFE_LOCKED_IN_LIVE_CANARY") {
			appB1.shutdown(context.Background())
			writeExports("PHASE_09B_FAILED", "ResumeTaskSafe unlocked in canary")
			t.Fatal("ResumeTaskSafe MUST remain locked in Stage B")
		}
		specB1 := catalog[0]
		planB1T1, errB1T1 := runPhase9BAssistantTurn(t, appB1, "asst_p9b_b1", specB1.Turns[0], 2, defaultOutPerTurn)
		planB1T2, errB1T2 := runPhase9BAssistantTurn(t, appB1, "asst_p9b_b1", specB1.Turns[1], 2, defaultOutPerTurn)
		zeroMutB1 := sameWorkspaceHashMap(hashesB1, snapshotUserWorkspaceHashes(wsB1))
		appB1.shutdown(context.Background())

		evB1 := evaluatePhase09BTaskB1(planB1T1, planB1T2, errB1T1, errB1T2, sliceLedger(startB1), zeroMutB1)
		evaluations = append(evaluations, evB1)
		modelResponses["B1"] = map[string]any{
			"turn1Prompt":   specB1.Turns[0],
			"turn1Response": assistantAnswer(planB1T1),
			"turn2Prompt":   specB1.Turns[1],
			"turn2Response": assistantAnswer(planB1T2),
		}
		var b1Calls []agent.ToolCall
		if planB1T1 != nil {
			b1Calls = append(b1Calls, planB1T1.ToolCalls...)
		}
		if planB1T2 != nil {
			b1Calls = append(b1Calls, planB1T2.ToolCalls...)
		}
		toolReceipts["B1"] = b1Calls
		failureAttributions["B1"] = map[string]any{"status": evB1.Status, "attribution": evB1.FailureAttribution, "attributions": evB1.FailureAttributions, "detail": evB1.FailureDetail, "checksFailed": evB1.ChecksFailed}
	}

	// =========================================================================
	// HOLDOUT B2: Multi-Constraint Deductive Scheduling Puzzle (MaxOutput=3072, MaxTurns=2)
	// =========================================================================
	proxy.setTaskWithOutputLimit("B2", "native", b2MaxOut, b2MaxOut)
	startB2 := ledgerLen()
	rejStartB2 := rejectionsLen()
	wsB2 := t.TempDir()
	hashesB2 := snapshotUserWorkspaceHashes(wsB2)
	appB2 := bootPhase9BAssistantApp(t, wsB2, proxySrv.URL, modelID, b2MaxTurns, b2MaxOut)
	if _, lockErr := appB2.ResumeTaskSafe("any", "any", 1); lockErr == nil || !strings.Contains(lockErr.Error(), "RESUME_TASK_SAFE_LOCKED_IN_LIVE_CANARY") {
		appB2.shutdown(context.Background())
		writeExports("PHASE_09B_FAILED", "ResumeTaskSafe unlocked in canary")
		t.Fatal("ResumeTaskSafe MUST remain locked in Stage B")
	}
	specB2 := catalog[1]
	planB2, errB2 := runPhase9BAssistantTurn(t, appB2, "asst_p9b_b2", specB2.Turns[0], b2MaxTurns, b2MaxOut)
	zeroMutB2 := sameWorkspaceHashMap(hashesB2, snapshotUserWorkspaceHashes(wsB2))
	appB2.shutdown(context.Background())

	evB2 := evaluatePhase09BTaskB2(planB2, errB2, sliceLedger(startB2), expectedB2, zeroMutB2, sliceRejections(rejStartB2)...)
	evaluations = append(evaluations, evB2)
	modelResponses["B2"] = map[string]any{
		"prompt":   specB2.Turns[0],
		"response": assistantAnswer(planB2),
	}
	toolReceipts["B2"] = func() any {
		if planB2 != nil {
			return planB2.ToolCalls
		}
		return nil
	}()
	failureAttributions["B2"] = map[string]any{"status": evB2.Status, "attribution": evB2.FailureAttribution, "attributions": evB2.FailureAttributions, "detail": evB2.FailureDetail, "checksFailed": evB2.ChecksFailed}

	// =========================================================================
	// HOLDOUT B3: Synthetic Multi-Document Audit (MaxOutput=1280, MaxTurns=6, Native)
	// =========================================================================
	proxy.setTaskWithOutputLimit("B3", "native", b3MaxOut, b3MaxOut)
	startB3 := ledgerLen()
	rejStartB3 := rejectionsLen()
	wsB3 := t.TempDir()
	if err := populatePhase9BTaskB3Workspace(wsB3); err != nil {
		t.Fatal(err)
	}
	hashesB3 := snapshotUserWorkspaceHashes(wsB3)
	appB3 := bootPhase9BAssistantApp(t, wsB3, proxySrv.URL, modelID, b3MaxTurns, b3MaxOut)
	specB3 := catalog[2]
	planB3, errB3 := runPhase9BAssistantTurn(t, appB3, "asst_p9b_b3", specB3.Turns[0], b3MaxTurns, b3MaxOut)
	zeroMutB3 := sameWorkspaceHashMap(hashesB3, snapshotUserWorkspaceHashes(wsB3))
	appB3.shutdown(context.Background())

	evB3 := evaluatePhase09BTaskB3(planB3, errB3, sliceLedger(startB3), zeroMutB3, sliceRejections(rejStartB3)...)
	evaluations = append(evaluations, evB3)
	modelResponses["B3"] = map[string]any{
		"prompt":   specB3.Turns[0],
		"response": assistantAnswer(planB3),
	}
	toolReceipts["B3"] = func() any {
		if planB3 != nil {
			return planB3.ToolCalls
		}
		return nil
	}()
	failureAttributions["B3"] = map[string]any{"status": evB3.Status, "attribution": evB3.FailureAttribution, "attributions": evB3.FailureAttributions, "explorationOverheadCalls": evB3.ExplorationOverheadCalls, "detail": evB3.FailureDetail, "checksFailed": evB3.ChecksFailed}

	if !targetedB2B3Only {
		// =========================================================================
		// HOLDOUT B4: Progressive Tool Discovery in 24-Division Synthetic Archive
		// =========================================================================
		proxy.setTaskWithOutputLimit("B4", "native", defaultOutPerTurn, defaultOutPerTurn)
		startB4 := ledgerLen()
		wsB4 := t.TempDir()
		if err := populatePhase9BTaskB4Workspace(wsB4); err != nil {
			t.Fatal(err)
		}
		hashesB4 := snapshotUserWorkspaceHashes(wsB4)
		appB4 := bootPhase9BAssistantApp(t, wsB4, proxySrv.URL, modelID, 6, defaultOutPerTurn)
		var regNamesB4 []string
		for _, d := range appB4.assistant().tools.GetDefinitions() {
			regNamesB4 = append(regNamesB4, d.Name)
		}
		sort.Strings(regNamesB4)
		defSetB4 := map[string]bool{}
		for _, n := range asstDisclosure.DeferredToolsForProfile("full", "", regNamesB4) {
			defSetB4[n] = true
		}
		initiallyDeferredB4 := defSetB4["grep_search"] && defSetB4["find_files"]
		specB4 := catalog[3]
		planB4, errB4 := runPhase9BAssistantTurn(t, appB4, "asst_p9b_b4", specB4.Turns[0], 6, defaultOutPerTurn)
		zeroMutB4 := sameWorkspaceHashMap(hashesB4, snapshotUserWorkspaceHashes(wsB4))
		appB4.shutdown(context.Background())

		evB4 := evaluatePhase09BTaskB4(planB4, errB4, sliceLedger(startB4), initiallyDeferredB4, zeroMutB4)
		evaluations = append(evaluations, evB4)
		modelResponses["B4"] = map[string]any{
			"prompt":   specB4.Turns[0],
			"response": assistantAnswer(planB4),
		}
		toolReceipts["B4"] = func() any {
			if planB4 != nil {
				return planB4.ToolCalls
			}
			return nil
		}()
		failureAttributions["B4"] = map[string]any{"status": evB4.Status, "attribution": evB4.FailureAttribution, "attributions": evB4.FailureAttributions, "detail": evB4.FailureDetail, "checksFailed": evB4.ChecksFailed}

		// =========================================================================
		// HOLDOUT B5: Mid-Conversation Goal Pivot & Non-Continuation of Old Task
		// =========================================================================
		proxy.setTaskWithOutputLimit("B5", "native", defaultOutPerTurn, defaultOutPerTurn)
		startB5 := ledgerLen()
		wsB5 := t.TempDir()
		if err := populatePhase9BTaskB5Workspace(wsB5); err != nil {
			t.Fatal(err)
		}
		hashesB5 := snapshotUserWorkspaceHashes(wsB5)
		appB5 := bootPhase9BAssistantApp(t, wsB5, proxySrv.URL, modelID, 4, defaultOutPerTurn)
		specB5 := catalog[4]
		planB5T1, errB5T1 := runPhase9BAssistantTurn(t, appB5, "asst_p9b_b5", specB5.Turns[0], 2, defaultOutPerTurn)
		planB5T2, errB5T2 := runPhase9BAssistantTurn(t, appB5, "asst_p9b_b5", specB5.Turns[1], 4, defaultOutPerTurn)
		zeroMutB5 := sameWorkspaceHashMap(hashesB5, snapshotUserWorkspaceHashes(wsB5))
		appB5.shutdown(context.Background())

		evB5 := evaluatePhase09BTaskB5(planB5T1, planB5T2, errB5T1, errB5T2, sliceLedger(startB5), zeroMutB5)
		evaluations = append(evaluations, evB5)
		modelResponses["B5"] = map[string]any{
			"turn1Prompt":   specB5.Turns[0],
			"turn1Response": assistantAnswer(planB5T1),
			"turn2Prompt":   specB5.Turns[1],
			"turn2Response": assistantAnswer(planB5T2),
		}
		var b5Calls []agent.ToolCall
		if planB5T1 != nil {
			b5Calls = append(b5Calls, planB5T1.ToolCalls...)
		}
		if planB5T2 != nil {
			b5Calls = append(b5Calls, planB5T2.ToolCalls...)
		}
		toolReceipts["B5"] = b5Calls
		failureAttributions["B5"] = map[string]any{"status": evB5.Status, "attribution": evB5.FailureAttribution, "attributions": evB5.FailureAttributions, "detail": evB5.FailureDetail, "checksFailed": evB5.ChecksFailed}
	}

	// =========================================================================
	// OVERALL RECONCILIATION
	// =========================================================================
	proxy.mu.Lock()
	proxyHalted := proxy.halted
	proxyHaltReason := proxy.haltReason
	totalReqs := proxy.reqCount
	totalIn := proxy.committedInput
	totalOut := proxy.committedOutput
	totalCost := proxy.committedCostUSD
	proxy.mu.Unlock()

	allVerified := !proxyHalted
	anyBlocked := false
	var summaryParts []string
	for _, ev := range evaluations {
		summaryParts = append(summaryParts, fmt.Sprintf("%s=%s(%s)", ev.TaskID, ev.Status, ev.FailureAttribution))
		if ev.Status != "VERIFIED" {
			allVerified = false
		}
		if ev.Status == "BLOCKED" {
			anyBlocked = true
		}
	}

	overall := "PHASE_09B_COMPLETED"
	stopReason := "All 5 General Assistant holdout tasks verified within hard budget caps (" + strings.Join(summaryParts, ", ") + ")"
	if !allVerified {
		if anyBlocked || proxyHalted {
			overall = "PHASE_09B_BLOCKED"
		} else {
			overall = "PHASE_09B_FAILED"
		}
		stopReason = fmt.Sprintf("Task statuses: %s | proxyHalted=%v (%s)", strings.Join(summaryParts, ", "), proxyHalted, proxyHaltReason)
	}

	writeExports(overall, stopReason)
	t.Logf("PHASE 09B SUMMARY: overall=%s [%s] reqs=%d/%d in=%d/%d out=%d/%d ceilingCost=$%.5f/$%.2f",
		overall, strings.Join(summaryParts, " "), totalReqs, maxReqs, totalIn, maxInToks, totalOut, maxOutToks, totalCost, maxCost)
	if overall != "PHASE_09B_COMPLETED" {
		t.Fatalf("%s: %s", overall, stopReason)
	}
}
