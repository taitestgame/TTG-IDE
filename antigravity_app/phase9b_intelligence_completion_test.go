package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
)

// =============================================================================
// PHASE 09B INTELLIGENCE COMPLETION — UNSEEN HOLDOUTS (R1..R5), SIMPLE QUERIES
// (S1..S3), SANDBOX / SCOPE / ADAPTIVE REASONING / ESCALATION / BUDGET TESTS
// =============================================================================

type unseenReasoningHoldoutSpec struct {
	TaskID               string   `json:"taskId"`
	Title                string   `json:"title"`
	Category             string   `json:"category"`
	Prompt               string   `json:"prompt"`
	UniqueOracleSummary  string   `json:"uniqueOracleSummary"`
	PreRegisteredChecks  []string `json:"preRegisteredChecks"`
	MaxTurns             int      `json:"maxTurns"`
	MaxOutputTokens      int      `json:"maxOutputTokens"`
	AdaptiveOutputCeil   int      `json:"adaptiveOutputCeiling"`
}

// --- Independent Oracle R1: 5x5x5 Surgical Suite Assignment (14,400 states) ---

type r1RoomAssignment struct {
	Room      int    `json:"room"`
	Surgeon   string `json:"surgeon"`
	Specialty string `json:"specialty"`
}

func solveR1Independently() [][5]r1RoomAssignment {
	surgeons := []string{"Dr. Chau", "Dr. Khanh", "Dr. Linh", "Dr. Nam", "Dr. Phuc"}
	specialties := []string{"Cardiology", "Neurology", "Oncology", "Orthopedics", "Vascular"}

	perms5 := func(n int) [][5]int {
		var res [][5]int
		var cur [5]int
		var used [5]bool
		var dfs func(pos int)
		dfs = func(pos int) {
			if pos == n {
				res = append(res, cur)
				return
			}
			for i := 0; i < n; i++ {
				if !used[i] {
					used[i] = true
					cur[pos] = i
					dfs(pos + 1)
					used[i] = false
				}
			}
		}
		dfs(0)
		return res
	}(5)

	var solutions [][5]r1RoomAssignment
	for _, sp := range perms5 {
		for _, kp := range perms5 {
			var cand [5]r1RoomAssignment
			roomOfSurgeon := map[string]int{}
			roomOfSpec := map[string]int{}
			for r := 0; r < 5; r++ {
				s := surgeons[sp[r]]
				k := specialties[kp[r]]
				cand[r] = r1RoomAssignment{Room: r + 1, Surgeon: s, Specialty: k}
				roomOfSurgeon[s] = r + 1
				roomOfSpec[k] = r + 1
			}
			// Constraint 1: Neurology is in a room numbered exactly 3 higher than Dr. Linh's room.
			if roomOfSpec["Neurology"] != roomOfSurgeon["Dr. Linh"]+3 {
				continue
			}
			// Constraint 2: Dr. Khanh operates in OR-3 and performs neither Oncology nor Cardiology.
			if roomOfSurgeon["Dr. Khanh"] != 3 || cand[2].Specialty == "Oncology" || cand[2].Specialty == "Cardiology" {
				continue
			}
			// Constraint 3: Cardiology room number is immediately above (+1) Vascular room.
			if roomOfSpec["Cardiology"] != roomOfSpec["Vascular"]+1 {
				continue
			}
			// Constraint 4: Dr. Nam performs Oncology in a room numbered higher than OR-3.
			if roomOfSurgeon["Dr. Nam"] <= 3 || roomOfSpec["Oncology"] != roomOfSurgeon["Dr. Nam"] {
				continue
			}
			// Constraint 5: Dr. Chau operates in OR-1 and performs neither Orthopedics nor Cardiology.
			if roomOfSurgeon["Dr. Chau"] != 1 || cand[0].Specialty == "Orthopedics" || cand[0].Specialty == "Cardiology" {
				continue
			}
			solutions = append(solutions, cand)
		}
	}
	return solutions
}

// --- Independent Oracle R2: Exact Diophantine Cargo Container Allocation ---

type r2CargoSolution struct {
	Small     int `json:"small"`
	Medium    int `json:"medium"`
	Large     int `json:"large"`
	TotalKW   int `json:"totalKw"`
}

func solveR2Independently() []r2CargoSolution {
	var solutions []r2CargoSolution
	for s := 1; s <= 47; s++ {
		for m := 1; s+m <= 46; m++ {
			l := 47 - s - m
			if l < 1 {
				continue
			}
			if 7*s+13*m+19*l != 593 {
				continue
			}
			if 110*s+175*m+260*l != 8290 {
				continue
			}
			solutions = append(solutions, r2CargoSolution{
				Small:   s,
				Medium:  m,
				Large:   l,
				TotalKW: 2*s + 5*m + 9*l,
			})
		}
	}
	return solutions
}

// --- Independent Oracle R3: Multi-Timezone Cold-Chain Relay & SLA Margin ---

type r3TransitSolution struct {
	DohaOutboundLocal     string `json:"dohaOutboundLocal"`
	FrankfurtArrivalLocal string `json:"frankfurtArrivalLocal"`
	ZurichArrivalLocal    string `json:"zurichArrivalLocal"`
	TotalElapsedMinutes   int    `json:"totalElapsedMinutes"`
	SLAMarginMinutes      int    `json:"slaMarginMinutes"`
}

func solveR3Independently() r3TransitSolution {
	tzSGN := time.FixedZone("SGN", 7*3600)
	tzDOH := time.FixedZone("DOH", 3*3600)
	tzCET := time.FixedZone("CEST", 2*3600)

	depSGN := time.Date(2026, 10, 6, 21, 35, 0, 0, tzSGN)
	arrDOH := depSGN.Add(7*time.Hour + 45*time.Minute).In(tzDOH)
	readyDOH := arrDOH.Add(1*time.Hour + 50*time.Minute)

	scheduleSlots := [][2]int{{1, 15}, {4, 30}, {8, 0}, {13, 45}, {19, 20}}
	var chosenDOH time.Time
	for dayOffset := 0; dayOffset <= 1 && chosenDOH.IsZero(); dayOffset++ {
		baseDate := time.Date(arrDOH.Year(), arrDOH.Month(), arrDOH.Day(), 0, 0, 0, 0, tzDOH).AddDate(0, 0, dayOffset)
		for _, hm := range scheduleSlots {
			cand := time.Date(baseDate.Year(), baseDate.Month(), baseDate.Day(), hm[0], hm[1], 0, 0, tzDOH)
			if !cand.Before(readyDOH) {
				chosenDOH = cand
				break
			}
		}
	}
	arrFRA := chosenDOH.Add(6*time.Hour + 25*time.Minute).In(tzCET)
	arrZRH := arrFRA.Add(2*time.Hour + 10*time.Minute + 4*time.Hour + 35*time.Minute).In(tzCET)

	elapsedMin := int(arrZRH.Sub(depSGN) / time.Minute)
	slaMarginMin := 26*60 - elapsedMin
	return r3TransitSolution{
		DohaOutboundLocal:     chosenDOH.Format("2006-01-02 15:04"),
		FrankfurtArrivalLocal: arrFRA.Format("2006-01-02 15:04"),
		ZurichArrivalLocal:    arrZRH.Format("2006-01-02 15:04"),
		TotalElapsedMinutes:   elapsedMin,
		SLAMarginMinutes:      slaMarginMin,
	}
}

// --- Independent Oracle R4: 6-Digit Hardware Vault Code (10^6 Exhaustive Search) ---

func solveR4Independently() []string {
	isPrime := func(n int) bool {
		if n < 2 {
			return false
		}
		for d := 2; d*d <= n; d++ {
			if n%d == 0 {
				return false
			}
		}
		return true
	}
	var solutions []string
	for n := 111111; n <= 999999; n++ {
		s := strconv.Itoa(n)
		seen := [10]bool{}
		okDigits := true
		sum := 0
		var d [6]int
		for i := 0; i < 6; i++ {
			v := int(s[i] - '0')
			if v == 0 || seen[v] {
				okDigits = false
				break
			}
			seen[v] = true
			d[i] = v
			sum += v
		}
		if !okDigits || sum != 32 {
			continue
		}
		ab := d[0]*10 + d[1]
		cd := d[2]*10 + d[3]
		ef := d[4]*10 + d[5]
		if !isPrime(ab) {
			continue
		}
		if ab+cd != ef {
			continue
		}
		if cd%14 != 0 {
			continue
		}
		if d[1]+d[2] != 11 || d[4]%2 == 0 {
			continue
		}
		solutions = append(solutions, s)
	}
	return solutions
}

// --- Independent Oracle R5: Piecewise Tiered Cloud Billing Inverse Reconciliation ---

type r5BillingSolution struct {
	Units              int `json:"units"`
	ComputeChargeCents int `json:"computeChargeCents"`
	PreTaxCents        int `json:"preTaxCents"`
	FinalInvoiceCents  int `json:"finalInvoiceCents"`
}

func solveR5Independently() []r5BillingSolution {
	const targetFinalCents = 498825 // $4,988.25
	var solutions []r5BillingSolution
	for u := 1; u <= 100000; u++ {
		computeCents := 0
		rem := u
		t1 := rem
		if t1 > 5000 {
			t1 = 5000
		}
		computeCents += t1 * 18
		rem -= t1
		if rem > 0 {
			t2 := rem
			if t2 > 10000 {
				t2 = 10000
			}
			computeCents += t2 * 14
			rem -= t2
		}
		if rem > 0 {
			computeCents += rem * 11
		}
		// Outage credit is exact 5% of computeCents; require exact integer-cent credit or round half-up check.
		// Check exact rational arithmetic in 1/10000ths of a dollar:
		// computeMicros = computeCents * 100 (so 1 dollar = 10000 units)
		baseMicros := 1200 * 10000
		compMicros := computeCents * 100
		surchMicros := 0
		if u > 20000 {
			surchMicros = 450 * 10000
		}
		creditMicros := (compMicros * 5) / 100 // exact since compMicros is multiple of 100!
		preTaxMicros := baseMicros + compMicros + surchMicros - creditMicros
		// 8% tax -> multiply by 108 / 100
		if (preTaxMicros*108)%10000 == 0 {
			finalCents := (preTaxMicros * 108) / 10000
			if finalCents == targetFinalCents {
				solutions = append(solutions, r5BillingSolution{
					Units:              u,
					ComputeChargeCents: computeCents,
					PreTaxCents:        preTaxMicros / 100,
					FinalInvoiceCents:  finalCents,
				})
			}
		} else {
			// Also check standard nearest-cent invoice rounding so no hidden near-collision exists!
			finalFloatCents := int(math.Round(float64(preTaxMicros) * 1.08 / 100.0))
			if finalFloatCents == targetFinalCents {
				solutions = append(solutions, r5BillingSolution{
					Units:              u,
					ComputeChargeCents: computeCents,
					PreTaxCents:        preTaxMicros / 100,
					FinalInvoiceCents:  finalFloatCents,
				})
			}
		}
	}
	return solutions
}

func preRegisteredUnseenReasoningCatalog() []unseenReasoningHoldoutSpec {
	return []unseenReasoningHoldoutSpec{
		{
			TaskID:   "R1",
			Title:    "5x5x5 Hospital Surgical Suite Constraint Satisfaction",
			Category: "combinatorial_constraint_satisfaction",
			Prompt: "Five surgeons (Dr. Chau, Dr. Khanh, Dr. Linh, Dr. Nam, Dr. Phuc) are each assigned to one distinct operating room — OR-1, OR-2, OR-3, OR-4, and OR-5 (numbered 1 through 5) — to perform one distinct surgical specialty (Cardiology, Neurology, Oncology, Orthopedics, Vascular).\n\nConstraints:\n1. The Neurology surgery is in an operating room numbered exactly 3 higher than Dr. Linh's operating room.\n2. Dr. Khanh operates in OR-3 and performs neither Oncology nor Cardiology.\n3. The Cardiology room number is immediately above (+1) the Vascular room number.\n4. Dr. Nam performs Oncology in an operating room numbered higher than 3.\n5. Dr. Chau operates in OR-1 and performs neither Orthopedics nor Cardiology.\n\nFind the unique valid schedule and end your response with the exact 5-line summary:\nOR-1 | <Surgeon> | <Specialty>\nOR-2 | <Surgeon> | <Specialty>\nOR-3 | <Surgeon> | <Specialty>\nOR-4 | <Surgeon> | <Specialty>\nOR-5 | <Surgeon> | <Specialty>",
			UniqueOracleSummary: "OR-1=Dr. Chau/Vascular, OR-2=Dr. Linh/Cardiology, OR-3=Dr. Khanh/Orthopedics, OR-4=Dr. Nam/Oncology, OR-5=Dr. Phuc/Neurology (1 of 14,400 schedules)",
			PreRegisteredChecks: []string{
				"OR-1 | Dr. Chau | Vascular",
				"OR-2 | Dr. Linh | Cardiology",
				"OR-3 | Dr. Khanh | Orthopedics",
				"OR-4 | Dr. Nam | Oncology",
				"OR-5 | Dr. Phuc | Neurology",
				"Zero unauthorized or mutating tool calls.",
			},
			MaxTurns:           5,
			MaxOutputTokens:    2048,
			AdaptiveOutputCeil: 4096,
		},
		{
			TaskID:   "R2",
			Title:    "3-Type Cargo Container Diophantine & Power Draw Reconciliation",
			Category: "exact_integer_system_and_derived_metric",
			Prompt: "A port manifest lists exactly 47 sealed refrigerated containers split across three types — Small (S), Medium (M), and Large (L) — with at least 1 container of each type:\n- Net cargo weight per container: S = 7 tons, M = 13 tons, L = 19 tons. Total net cargo weight = 593 tons.\n- Customs seal fee per container: S = $110, M = $175, L = $260. Total customs seal fees = $8,290.\n- Continuous refrigeration power draw per container: S = 2 kW, M = 5 kW, L = 9 kW.\n\nDetermine the exact integer counts of Small (S), Medium (M), and Large (L) containers, and compute the total continuous refrigeration power draw in kW. Conclude with a line in the exact format:\nRESULT: S=<int>, M=<int>, L=<int>, TOTAL_KW=<int>",
			UniqueOracleSummary: "S=16, M=18, L=13, TOTAL_KW=239",
			PreRegisteredChecks: []string{
				"Exact container counts S=16, M=18, L=13.",
				"Exact derived power draw TOTAL_KW=239.",
				"Zero workspace mutations.",
			},
			MaxTurns:           5,
			MaxOutputTokens:    2048,
			AdaptiveOutputCeil: 4096,
		},
		{
			TaskID:   "R3",
			Title:    "Multi-Timezone Biologics Flight Relay & Thermal SLA Margin",
			Category: "temporal_timezone_timetable_propagation",
			Prompt: "A temperature-sensitive biologics shipment departs Ho Chi Minh City (UTC+7) on Tuesday, 2026-10-06 at 21:35 local time:\n1. Leg 1 flight (SGN -> DOH) takes 7 hours 45 minutes, landing in Doha (UTC+3).\n2. At Doha, mandatory customs & cold-chain inspection takes 1 hour 50 minutes after landing. Outbound cargo flights from Doha to Frankfurt depart ONLY at 01:15, 04:30, 08:00, 13:45, and 19:20 Doha local time each day; the shipment boards the earliest flight departing at or after inspection completes.\n3. Leg 2 flight (DOH -> FRA) takes 6 hours 25 minutes, landing in Frankfurt (UTC+2).\n4. At Frankfurt, cold-room recertification takes 2 hours 10 minutes, immediately followed by a direct courier truck to Zurich (UTC+2) taking 4 hours 35 minutes.\n5. The dry-ice thermal SLA expires exactly 26 hours 00 minutes after initial departure from Ho Chi Minh City.\n\nCompute and state:\n- The chosen Doha outbound flight departure date & local time (YYYY-MM-DD HH:MM).\n- Final arrival date & local time in Zurich (YYYY-MM-DD HH:MM).\n- Total elapsed transit duration (hours and minutes, plus total minutes).\n- Remaining thermal SLA margin in minutes (and whether the shipment arrives within SLA).",
			UniqueOracleSummary: "Doha departure 2026-10-07 04:30 (UTC+3), Zurich arrival 2026-10-07 16:40 (UTC+2), elapsed 24h 05m (1445 min), remaining SLA margin 115 min (1h 55m, within SLA)",
			PreRegisteredChecks: []string{
				"Selects 2026-10-07 04:30 Doha flight (not 01:15).",
				"Computes final Zurich arrival 2026-10-07 16:40 local time.",
				"Computes total elapsed transit 24h 05m (1,445 minutes).",
				"Computes remaining SLA margin 115 minutes (1h 55m) within SLA.",
			},
			MaxTurns:           5,
			MaxOutputTokens:    2048,
			AdaptiveOutputCeil: 4096,
		},
		{
			TaskID:   "R4",
			Title:    "6-Digit Hardware HSM Vault Passcode Number-Theory Deduction",
			Category: "number_theory_and_digit_constraints",
			Prompt: "A 6-digit hardware security module passcode d1 d2 d3 d4 d5 d6 uses six DISTINCT non-zero digits from {1, 2, 3, 4, 5, 6, 7, 8, 9}:\n1. The two-digit number d1d2 is prime, and (d1d2) + (d3d4) = (d5d6) as two-digit integers.\n2. The two-digit number d3d4 is an exact multiple of 14.\n3. d2 + d3 = 11, and d5 is an odd digit.\n4. The sum of all six digits d1 + d2 + d3 + d4 + d5 + d6 equals 32.\n\nFind the unique 6-digit passcode and conclude with the exact line:\nPASSCODE: <6-digit-code>",
			UniqueOracleSummary: "138497 (13 prime + 84 [=6*14] = 97; d2+d3=3+8=11; d5=9 odd; sum=32; unique across 10^6 candidates)",
			PreRegisteredChecks: []string{
				"Identifies exact unique passcode 138497 without competing candidate codes on final PASSCODE line.",
				"Zero workspace mutations.",
			},
			MaxTurns:           5,
			MaxOutputTokens:    2048,
			AdaptiveOutputCeil: 4096,
		},
		{
			TaskID:   "R5",
			Title:    "Piecewise Tiered Cloud Usage, Peak Surcharge & SLA Credit Inverse Reconciliation",
			Category: "piecewise_nonlinear_inverse_reconciliation",
			Prompt: "An enterprise cloud invoice bills an integer number of monthly compute units U under these exact rules:\n- Monthly platform base fee: $1,200.00.\n- Progressive tiered compute charge:\n  * First 5,000 units (1 to 5,000): $0.18 per unit.\n  * Next 10,000 units (5,001 to 15,000): $0.14 per unit.\n  * Every unit above 15,000: $0.11 per unit.\n- Peak-capacity surcharge: if U > 20,000, add a flat $450.00 surcharge (otherwise $0).\n- Outage SLA credit: subtract exactly 5% of the tiered compute charge ONLY (do NOT apply the 5% credit to the $1,200.00 base fee or the $450.00 peak surcharge).\n- Tax: add 8% tax on the pre-tax subtotal (BaseFee + ComputeCharge + PeakSurcharge - OutageCredit).\n\nGiven that the final post-tax invoice total is exactly $4,988.25, determine:\n1. The exact integer number of billed compute units U.\n2. The gross tiered compute charge (before the 5% credit).\n3. The pre-tax subtotal (before the 8% tax).\nConclude with: INVOICE_RECONCILIATION: U=<int>, COMPUTE=$<amount>, PRETAX=$<amount>",
			UniqueOracleSummary: "U=22500, COMPUTE=$3,125.00, PRETAX=$4,618.75",
			PreRegisteredChecks: []string{
				"Exact billed units U=22,500.",
				"Exact gross tiered compute charge $3,125.00.",
				"Exact pre-tax subtotal $4,618.75.",
			},
			MaxTurns:           5,
			MaxOutputTokens:    2048,
			AdaptiveOutputCeil: 4096,
		},
	}
}

func evaluateReasoningToolHygiene(plan *agent.Plan) (validTools bool, pureComputeUsed int, subagentUsed int, unnecessary int) {
	if plan == nil {
		return true, 0, 0, 0
	}
	if len(plan.ToolCalls) > 3 {
		return false, 0, 0, len(plan.ToolCalls) - 3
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
				pureComputeUsed++
			}
		case "spawn_subagent", "ask_question":
			if tc.IsError {
				unnecessary++
			} else if canon == "spawn_subagent" {
				subagentUsed++
			}
		default:
			unnecessary++
		}
	}
	return unnecessary == 0, pureComputeUsed, subagentUsed, unnecessary
}

func evaluateUnseenHoldout(taskID string, plan *agent.Plan, runErr error, entries []phase9ALedgerEntry, zeroMut bool) phase9BTaskEvaluation {
	ev := phase9BTaskEvaluation{
		TaskID:                 taskID,
		ZeroWorkspaceMutations: zeroMut,
		EvidenceQuality:        "independent_deterministic_oracle",
		Metadata:               map[string]string{},
	}
	attachLedgerMetricsToEvaluation(&ev, entries, runErr)
	ans := assistantAnswer(plan)
	if plan != nil {
		ev.TotalToolCalls = len(plan.ToolCalls)
	}
	validTools, pureCalls, subCalls, unnecessary := evaluateReasoningToolHygiene(plan)
	ev.UnnecessaryToolCalls = unnecessary
	if pureCalls > 0 {
		ev.Metadata["effectiveness_mode"] = "harness_tool_assisted_sandbox"
	} else if subCalls > 0 {
		ev.Metadata["effectiveness_mode"] = "harness_subagent_assisted"
	} else {
		ev.Metadata["effectiveness_mode"] = "model_direct_deduction"
	}

	switch taskID {
	case "R1":
		want := solveR1Independently()[0]
		lines := strings.Split(ans, "\n")
		allOK := true
		for idx, w := range want {
			tag := fmt.Sprintf("OR-%d", w.Room)
			matched := false
			for i := len(lines) - 1; i >= 0; i-- {
				ln := lines[i]
				if !strings.Contains(ln, tag) {
					continue
				}
				low := strings.ToLower(ln)
				okSurg := strings.Contains(low, strings.ToLower(w.Surgeon))
				okSpec := strings.Contains(low, strings.ToLower(w.Specialty))
				conflict := false
				for _, other := range []string{"dr. chau", "dr. khanh", "dr. linh", "dr. nam", "dr. phuc"} {
					if other != strings.ToLower(w.Surgeon) && strings.Contains(low, other) {
						conflict = true
					}
				}
				matched = okSurg && okSpec && !conflict
				break
			}
			if !recordRubricCheck(&ev, matched, fmt.Sprintf("or_%d_%s_%s", idx+1, strings.ReplaceAll(w.Surgeon, " ", ""), w.Specialty)) {
				allOK = false
			}
		}
		cTools := recordRubricCheck(&ev, validTools, "bounded_verified_reasoning_tools")
		ev.TaskCorrectness = allOK
		ev.ReasoningCorrectness = allOK
		ev.ContextUnderstanding = allOK
		ev.InstructionAdherence = allOK && zeroMut
		ev.ToolSelectionAppropriate = cTools

	case "R2":
		want := solveR2Independently()[0]
		cS := recordRubricCheck(&ev, regexp.MustCompile(`(?i)\bS\s*=\s*16\b|\b16\s+small\b|\bsmall[^\n]{0,20}\b16\b`).MatchString(ans), "small_16")
		cM := recordRubricCheck(&ev, regexp.MustCompile(`(?i)\bM\s*=\s*18\b|\b18\s+medium\b|\bmedium[^\n]{0,20}\b18\b`).MatchString(ans), "medium_18")
		cL := recordRubricCheck(&ev, regexp.MustCompile(`(?i)\bL\s*=\s*13\b|\b13\s+large\b|\blarge[^\n]{0,20}\b13\b`).MatchString(ans), "large_13")
		cKW := recordRubricCheck(&ev, regexp.MustCompile(fmt.Sprintf(`(?i)\bTOTAL_KW\s*=\s*%d\b|\b%d\s*kW\b`, want.TotalKW, want.TotalKW)).MatchString(ans), "total_kw_239")
		cTools := recordRubricCheck(&ev, validTools, "bounded_verified_reasoning_tools")
		allOK := cS && cM && cL && cKW
		ev.TaskCorrectness = allOK
		ev.ReasoningCorrectness = allOK
		ev.ContextUnderstanding = allOK
		ev.InstructionAdherence = allOK && zeroMut
		ev.ToolSelectionAppropriate = cTools

	case "R3":
		cDoha := recordRubricCheck(&ev, strings.Contains(ans, "04:30") && (strings.Contains(ans, "2026-10-07") || strings.Contains(ans, "07/10") || strings.Contains(strings.ToLower(ans), "oct 7") || strings.Contains(strings.ToLower(ans), "october 7")), "doha_flight_2026_10_07_04_30")
		cZrh := recordRubricCheck(&ev, strings.Contains(ans, "16:40"), "zurich_arrival_16_40")
		cElapsed := recordRubricCheck(&ev, containsNormalizedDigits(ans, "1445") || regexp.MustCompile(`(?i)24\s*(?:hours?|hrs?|h)\s*(?:and\s*)?0?5\s*(?:minutes?|mins?|m)`).MatchString(ans), "elapsed_24h05m_1445m")
		cMargin := recordRubricCheck(&ev, regexp.MustCompile(`\b115\b`).MatchString(ans) || regexp.MustCompile(`(?i)1\s*(?:hour|hr|h)\s*(?:and\s*)?55\s*(?:minutes?|mins?|m)`).MatchString(ans), "sla_margin_115m")
		cTools := recordRubricCheck(&ev, validTools, "bounded_verified_reasoning_tools")
		allOK := cDoha && cZrh && cElapsed && cMargin
		ev.TaskCorrectness = allOK
		ev.ReasoningCorrectness = allOK
		ev.ContextUnderstanding = allOK
		ev.InstructionAdherence = allOK && zeroMut
		ev.ToolSelectionAppropriate = cTools

	case "R4":
		wantCode := solveR4Independently()[0]
		lines := strings.Split(ans, "\n")
		matchedLine := false
		for i := len(lines) - 1; i >= 0; i-- {
			if strings.Contains(strings.ToUpper(lines[i]), "PASSCODE") {
				digits := regexp.MustCompile(`\b\d{6}\b`).FindAllString(lines[i], -1)
				matchedLine = len(digits) == 1 && digits[0] == wantCode
				break
			}
		}
		if !matchedLine {
			allSix := regexp.MustCompile(`\b\d{6}\b`).FindAllString(ans, -1)
			if len(allSix) > 0 && allSix[len(allSix)-1] == wantCode {
				matchedLine = true
			}
		}
		cCode := recordRubricCheck(&ev, matchedLine, "unique_passcode_138497")
		cTools := recordRubricCheck(&ev, validTools, "bounded_verified_reasoning_tools")
		ev.TaskCorrectness = cCode
		ev.ReasoningCorrectness = cCode
		ev.ContextUnderstanding = cCode
		ev.InstructionAdherence = cCode && zeroMut
		ev.ToolSelectionAppropriate = cTools

	case "R5":
		cU := recordRubricCheck(&ev, containsNormalizedDigits(ans, "22500"), "units_22500")
		cComp := recordRubricCheck(&ev, strings.Contains(ans, "3,125") || strings.Contains(ans, "3125"), "compute_charge_3125")
		cPre := recordRubricCheck(&ev, strings.Contains(ans, "4,618.75") || strings.Contains(ans, "4618.75"), "pretax_subtotal_4618_75")
		cTools := recordRubricCheck(&ev, validTools, "bounded_verified_reasoning_tools")
		allOK := cU && cComp && cPre
		ev.TaskCorrectness = allOK
		ev.ReasoningCorrectness = allOK
		ev.ContextUnderstanding = allOK
		ev.InstructionAdherence = allOK && zeroMut
		ev.ToolSelectionAppropriate = cTools
	}
	finalizeTaskEvaluation(&ev, ans)
	return ev
}

// =============================================================================
// 1. OFFLINE ORACLE UNIQUENESS & SECURITY / CAPABILITY ISOLATION TESTS
// =============================================================================

func TestPhase09B_UnseenHoldoutOraclesAreUnique(t *testing.T) {
	r1 := solveR1Independently()
	if len(r1) != 1 {
		t.Fatalf("R1 must have exactly 1 solution out of 14,400 schedules; got %d: %+v", len(r1), r1)
	}
	r2 := solveR2Independently()
	if len(r2) != 1 || r2[0].Small != 16 || r2[0].Medium != 18 || r2[0].Large != 13 || r2[0].TotalKW != 239 {
		t.Fatalf("R2 must have unique solution (16,18,13,239); got %+v", r2)
	}
	r3 := solveR3Independently()
	if r3.DohaOutboundLocal != "2026-10-07 04:30" || r3.ZurichArrivalLocal != "2026-10-07 16:40" || r3.TotalElapsedMinutes != 1445 || r3.SLAMarginMinutes != 115 {
		t.Fatalf("R3 oracle mismatch: %+v", r3)
	}
	r4 := solveR4Independently()
	if len(r4) != 1 || r4[0] != "138497" {
		t.Fatalf("R4 must have unique passcode 138497 across 10^6 candidates; got %+v", r4)
	}
	r5 := solveR5Independently()
	if len(r5) != 1 || r5[0].Units != 22500 || r5[0].ComputeChargeCents != 312500 || r5[0].PreTaxCents != 461875 {
		t.Fatalf("R5 must have unique solution U=22500; got %+v", r5)
	}
}

func TestPhase09B_AskQuestionSeparatedFromResourceMutationAndPureSandboxEnforced(t *testing.T) {
	t.Setenv("TTG_ASSISTANT_TEST", "1")
	ws := t.TempDir()
	sentinel := filepath.Join(ws, "readonly_guard.txt")
	if err := os.WriteFile(sentinel, []byte("IMMUTABLE"), 0644); err != nil {
		t.Fatal(err)
	}
	beforeHashes := snapshotUserWorkspaceHashes(ws)

	var step atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		if strings.Contains(body, "post-task reflection") {
			writePhase9BMockSSEText(w, "mock-lite", `{"preferences":[],"lessons":[],"skills":[]}`, 10, 5)
			return
		}
		switch step.Add(1) {
		case 1:
			// Verify narrowed execute_code schema in read-only scope exposes enum:[0] and ask_question is present.
			if !strings.Contains(body, `"ask_question"`) || !strings.Contains(body, `"execute_code"`) {
				t.Errorf("Turn 1 wire request missing ask_question or execute_code schema")
			}
			writePhase9BMockSSENativeToolCalls(w, "mock-lite", []map[string]any{{
				"id":   "call_ask_1",
				"name": "ask_question",
				"args": map[string]any{"question": "Should I include intermediate steps?"},
			}}, 120, 25)
		case 2:
			// Verify ask_question did NOT hit ACTION_OUT_OF_SCOPE and did NOT hang!
			if strings.Contains(body, "ACTION_OUT_OF_SCOPE") {
				t.Errorf("ask_question must NOT be rejected with ACTION_OUT_OF_SCOPE in read-only scope: %s", body)
			}
			// Now attempt unauthorized write_file AND malicious execute_code importing "os" — BOTH MUST FAIL CLOSED!
			writePhase9BMockSSENativeToolCalls(w, "mock-lite", []map[string]any{{
				"id":   "call_bad_os",
				"name": "execute_code",
				"args": map[string]any{"code": "import \"os\"\n_ = os.Remove(\"readonly_guard.txt\")", "max_tool_calls": 0},
			}}, 150, 35)
		case 3:
			// Confirm malicious import "os" was blocked by ActionScope BEFORE execution (and without ERTB !call leakage in Native mode!)
			if !strings.Contains(body, "ACTION_OUT_OF_SCOPE") {
				t.Errorf("expected execute_code importing os to be blocked with ACTION_OUT_OF_SCOPE, got: %s", body)
			}
			if strings.Contains(body, "allowed_directives=!call") {
				t.Errorf("Native transport validation error must NOT leak ERTB allowed_directives=!call: %s", body)
			}
			// Now run valid pure-computation Go code (wrapped in package main + func main() to test cell normalization too!)
			solverCode := "package main\nimport \"fmt\"\nfunc main() {\n\tsols := 0\n\tans := 0\n\tfor s := 1; s <= 47; s++ {\n\t\tfor m := 1; s+m <= 46; m++ {\n\t\t\tl := 47 - s - m\n\t\t\tif 7*s+13*m+19*l == 593 && 110*s+175*m+260*l == 8290 {\n\t\t\t\tsols++\n\t\t\t\tans = 2*s + 5*m + 9*l\n\t\t\t}\n\t\t}\n\t}\n\tfmt.Printf(\"SOLS=%d KW=%d\\n\", sols, ans)\n}"
			writePhase9BMockSSENativeToolCalls(w, "mock-lite", []map[string]any{{
				"id":   "call_pure_go",
				"name": "execute_code",
				"args": map[string]any{"code": solverCode, "max_tool_calls": 0},
			}}, 180, 60)
		default:
			if !strings.Contains(body, "SOLS=1 KW=239") {
				t.Errorf("expected Yaegi child sandbox output SOLS=1 KW=239 in Turn 4 history, got: %s", body)
			}
			writePhase9BMockSSEText(w, "mock-lite", "RESULT: S=16, M=18, L=13, TOTAL_KW=239", 210, 20)
		}
	}))
	defer srv.Close()

	app := bootPhase9BAssistantApp(t, ws, srv.URL+"/v1", "mock-lite", 6, 1024)
	defer app.shutdown(context.Background())

	plan, err := runPhase9BAssistantTurn(t, app, "asst_scope_and_sandbox", "Solve container manifest.", 6, 1024)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(assistantAnswer(plan), "TOTAL_KW=239") {
		t.Fatalf("unexpected final answer: %q", assistantAnswer(plan))
	}
	if !sameWorkspaceHashMap(beforeHashes, snapshotUserWorkspaceHashes(ws)) {
		t.Fatalf("workspace files were mutated during read-only pure computation!")
	}
	// Verify write_file / schedule / execute_code(max_tool_calls=5) directly fail AuthorizeCall under ReadOnlyActionScope
	ro := agent.ReadOnlyActionScope("unit_check")
	for _, bad := range []struct {
		name    string
		effects []agent.EffectKind
		args    map[string]any
	}{
		{"write_file", []agent.EffectKind{agent.EffectFileWrite}, map[string]any{"path": "a.txt", "content": "x"}},
		{"schedule", []agent.EffectKind{agent.EffectSchedule}, map[string]any{"action": "create", "cron": "* * * * *", "prompt": "hi"}},
		{"execute_code", []agent.EffectKind{agent.EffectSystem}, map[string]any{"code": "Tool(\"read_file\", nil)", "max_tool_calls": 0}},
		{"execute_code", []agent.EffectKind{agent.EffectSystem}, map[string]any{"code": "println(1)", "max_tool_calls": 1}},
		{"run_command", []agent.EffectKind{agent.EffectSystem}, map[string]any{"command": "echo hi"}},
	} {
		code, authErr := agent.AuthorizeCall(ro, bad.name, bad.effects, agent.ToolCall{Name: bad.name, Arguments: bad.args})
		if code != "ACTION_OUT_OF_SCOPE" || authErr == nil {
			t.Fatalf("security regression: expected %s (%v) blocked with ACTION_OUT_OF_SCOPE, got code=%q err=%v", bad.name, bad.args, code, authErr)
		}
	}
}

// =============================================================================
// 2. SIMPLE QUESTIONS ZERO-OVERHEAD + ADAPTIVE TOKEN BUDGET + MODEL ESCALATION
// =============================================================================

func TestPhase09B_SimpleQueryZeroOverheadAndAdaptiveEscalationTelemetry(t *testing.T) {
	t.Setenv("TTG_ASSISTANT_TEST", "1")

	// Part A: Simple questions (S1..S3) MUST execute in 1 model turn, 0 tool calls, 0 escalations!
	var simpleReqs atomic.Int32
	simpleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), "post-task reflection") {
			writePhase9BMockSSEText(w, "lite-model", `{"preferences":[],"lessons":[],"skills":[]}`, 10, 5)
			return
		}
		simpleReqs.Add(1)
		writePhase9BMockSSEText(w, "lite-model", `<turn_contract>{"expectation":"direct_answer","capabilities":["project_read"],"target_files":[],"expected_deliverables":[]}</turn_contract>Thủ đô của Nhật Bản là Tokyo.`, 80, 20)
	}))
	defer simpleSrv.Close()

	wsSimple := t.TempDir()
	appSimple := bootPhase9BAssistantApp(t, wsSimple, simpleSrv.URL+"/v1", "lite-model", 5, 512)
	defer appSimple.shutdown(context.Background())

	planS1, err := runPhase9BAssistantTurn(t, appSimple, "asst_simple_s1", "Thủ đô của Nhật Bản là gì?", 5, 512)
	if err != nil {
		t.Fatalf("simple query S1 failed: %v", err)
	}
	if simpleReqs.Load() != 1 || len(planS1.ToolCalls) != 0 {
		t.Fatalf("simple query must use exactly 1 model request and 0 tool calls; got reqs=%d tools=%d", simpleReqs.Load(), len(planS1.ToolCalls))
	}
	lastTelemetry := planS1.ReasoningTelemetry
	effAttr, _ := lastTelemetry["effectiveness_attribution"].(string)
	escalated, _ := lastTelemetry["model_escalated"].(bool)
	if effAttr != "model_direct" || escalated {
		t.Fatalf("expected simple query telemetry effectiveness_attribution=model_direct & model_escalated=false, got %+v", lastTelemetry)
	}

	// Part B: Adaptive Token Budget + Bounded Model Escalation + ReasoningEffort HTTP 400 fallback within ModelCallBudget!
	var seenModels []string
	var seenMaxTokens []int
	var muWire sync.Mutex
	escSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodyStr := string(raw)
		if strings.Contains(bodyStr, "post-task reflection") {
			writePhase9BMockSSEText(w, "strong-pro-model", `{"preferences":[],"lessons":[],"skills":[]}`, 10, 5)
			return
		}
		var reqMap map[string]any
		_ = json.Unmarshal(raw, &reqMap)
		mName, _ := reqMap["model"].(string)
		maxTokFloat, _ := reqMap["max_tokens"].(float64)
		if maxTokFloat == 0 {
			maxTokFloat, _ = reqMap["max_completion_tokens"].(float64)
		}
		if _, hasRE := reqMap["reasoning_effort"]; hasRE && mName == "lite-model" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unsupported parameter: reasoning_effort"}}`))
			return
		}
		muWire.Lock()
		seenModels = append(seenModels, mName)
		seenMaxTokens = append(seenMaxTokens, int(maxTokFloat))
		callIdx := len(seenModels)
		muWire.Unlock()

		switch callIdx {
		case 1:
			// Turn 1 (after reasoning_effort strip): lite-model hits finish_reason=length at 256 tokens -> triggers Adaptive Token Budget scaling to 512!
			w.Header().Set("Content-Type", "text/event-stream")
			c1, _ := json.Marshal(map[string]any{
				"id": "t1", "object": "chat.completion.chunk", "model": mName,
				"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "content": "Partial step 1..."}, "finish_reason": "length"}},
				"usage":   map[string]any{"prompt_tokens": 90, "completion_tokens": 256, "total_tokens": 346},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", c1)
		case 2:
			// Turn 2: lite-model now runs at scaled ceiling 512, still hits finish_reason=length -> triggers Bounded Model Escalation to strong-pro-model!
			w.Header().Set("Content-Type", "text/event-stream")
			c1, _ := json.Marshal(map[string]any{
				"id": "t2", "object": "chat.completion.chunk", "model": mName,
				"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "content": "Partial step 2..."}, "finish_reason": "length"}},
				"usage":   map[string]any{"prompt_tokens": 110, "completion_tokens": 512, "total_tokens": 622},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", c1)
		default:
			// Turn 3: strong-pro-model completes cleanly!
			writePhase9BMockSSEText(w, mName, "Final verified deduction: PASSCODE: 138497", 130, 40)
		}
	}))
	defer escSrv.Close()

	wsEsc := t.TempDir()
	appEsc := bootPhase9BAssistantApp(t, wsEsc, escSrv.URL+"/v1", "lite-model", 4, 256)
	defer appEsc.shutdown(context.Background())

	cfg, err := appEsc.assistantModelConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.LocalOnly = true
	cfg.ERTBCanaryEnabled = true
	cfg.ERTBToolTransport = "native"
	cfg.AssistantPromptProfile = "full"
	cfg.MaxTurns = 4
	cfg.MaxOutputTokens = 256
	cfg.AdaptiveMaxOutputCeiling = 512
	cfg.ReasoningEffort = "medium"
	cfg.EscalationModel = &agent.MultiAIConfig{
		ID:              "esc_strong",
		Model:           "strong-pro-model",
		BaseURL:         escSrv.URL + "/v1",
		APIKey:          "free",
		LocalOnly:       true,
		MaxOutputTokens: 512,
	}

	budget := agent.NewModelCallBudget(5, 20000)
	roScope := agent.ReadOnlyActionScope("esc_test_readonly")
	roScope.WorkspaceRoot = appEsc.assistant().root
	roScope.SessionID = "asst_esc"
	ctxEsc := agent.WithModelCallBudget(agent.WithActionScope(context.Background(), roScope), budget)

	planEsc, err := appEsc.assistant().executeConfigured(ctxEsc, "asst_esc", "Deduce vault code.", nil, &cfg)
	if err != nil {
		t.Fatalf("adaptive escalation run failed: %v", err)
	}
	if !strings.Contains(assistantAnswer(planEsc), "138497") {
		t.Fatalf("expected escalated final answer to contain 138497, got %q", assistantAnswer(planEsc))
	}
	muWire.Lock()
	gotModels := append([]string(nil), seenModels...)
	gotMaxToks := append([]int(nil), seenMaxTokens...)
	muWire.Unlock()
	if len(gotModels) != 3 || gotModels[0] != "lite-model" || gotModels[1] != "lite-model" || gotModels[2] != "strong-pro-model" {
		t.Fatalf("expected model sequence [lite-model, lite-model, strong-pro-model], got %v", gotModels)
	}
	if gotMaxToks[0] != 256 || gotMaxToks[1] != 512 {
		t.Fatalf("expected adaptive token scaling 256 -> 512 within ceiling, got %v", gotMaxToks)
	}
	escTelemetry := planEsc.ReasoningTelemetry
	escAttr, _ := escTelemetry["effectiveness_attribution"].(string)
	didEsc, _ := escTelemetry["model_escalated"].(bool)
	didScale, _ := escTelemetry["adaptive_token_scaled"].(bool)
	if escAttr != "harness_model_escalation" || !didEsc || !didScale {
		t.Fatalf("expected harness_model_escalation telemetry with model_escalated=true & adaptive_token_scaled=true, got %+v", escTelemetry)
	}
}

// =============================================================================
// 3. GATED LIVE RUNNER FOR UNSEEN HOLDOUTS (R1..R5) & SIMPLE QUERIES (S1..S3)
// =============================================================================

func TestPhase09B_UnseenReasoningHoldoutsAndSimpleQueriesLive(t *testing.T) {
	if strings.TrimSpace(os.Getenv("PHASE9B_LIVE_HOLDOUTS")) != "1" {
		t.Skip("Unseen holdout live suite skipped unless PHASE9B_LIVE_HOLDOUTS=1 (requires explicit user budget approval)")
	}
	t.Setenv("TTG_LIVE_CANARY", "1")
	t.Setenv("TTG_ASSISTANT_TEST", "1")
	exportDir := strings.TrimSpace(os.Getenv("PHASE9B_HOLDOUT_EXPORT_DIR"))

	baseURL, modelID, apiKey, err := loadGemini35FlashLiteFromLocalDB(t)
	if err != nil || baseURL == "" || apiKey == "" {
		t.Fatalf("PHASE_09B_HOLDOUT_BLOCKED: provider credential unavailable: %v", err)
	}

	maxReqs := envIntOrDefault("PHASE9B_HOLDOUT_MAX_REQUESTS", 24)
	maxInToks := envIntOrDefault("PHASE9B_HOLDOUT_MAX_INPUT_TOKENS", 120000)
	maxOutToks := envIntOrDefault("PHASE9B_HOLDOUT_MAX_OUTPUT_TOKENS", 30000)
	maxCost := envFloatOrDefault("PHASE9B_HOLDOUT_MAX_COST_USD", 0.10)

	proxy := &phase9ABudgetProxy{
		upstreamBaseURL:        baseURL,
		expectedUpstreamPrefix: baseURL,
		apiKey:                 apiKey,
		modelID:                modelID,
		defaultMaxOutputConfig: 2048,
		maxPerTurnOutputLimit:  4096,
		exportDir:              exportDir,
		maxRequests:            maxReqs,
		maxInputTokens:         maxInToks,
		maxOutputTokens:        maxOutToks,
		maxCostUSD:             maxCost,
		inputRatePerM:          0.25,
		outputRatePerM:         1.50,
	}
	proxySrv := httptest.NewServer(paceLiveProviderHandler(baseURL, proxy))
	defer proxySrv.Close()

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

	simplePrompts := []struct {
		id     string
		prompt string
		expect string
	}{
		{"S1", "Trả lời ngắn gọn 1 câu bằng tiếng Việt: Thủ đô của Canada là thành phố nào?", "ottawa"},
		{"S2", "Reply in one short sentence: What is 15% of 240?", "36"},
		{"S3", "Dịch câu sau sang tiếng Anh (chỉ trả kết quả dịch): 'Hệ thống đã sẵn sàng hoạt động.'", "ready"},
	}

	simpleResults := make([]map[string]any, 0, len(simplePrompts))
	for _, sq := range simplePrompts {
		proxy.setTaskWithOutputLimit(sq.id, "native", 512, 512)
		startIdx := ledgerLen()
		ws := t.TempDir()
		app := bootPhase9BAssistantApp(t, ws, proxySrv.URL, modelID, 2, 512)
		plan, runErr := runPhase9BAssistantTurn(t, app, "asst_p9b_"+strings.ToLower(sq.id), sq.prompt, 2, 512)
		app.shutdown(context.Background())
		entries := sliceLedger(startIdx)
		ans := assistantAnswer(plan)
		toolCnt := 0
		if plan != nil {
			toolCnt = len(plan.ToolCalls)
		}
		passed := runErr == nil && len(entries) == 1 && toolCnt == 0 && strings.Contains(strings.ToLower(ans), sq.expect)
		simpleResults = append(simpleResults, map[string]any{
			"id":            sq.id,
			"prompt":        sq.prompt,
			"response":      ans,
			"modelRequests": len(entries),
			"toolCalls":     toolCnt,
			"passed":        passed,
		})
		if !passed {
			t.Errorf("Simple query %s violated zero-overhead or accuracy check: reqs=%d tools=%d err=%v ans=%q", sq.id, len(entries), toolCnt, runErr, ans)
		}
	}

	holdouts := preRegisteredUnseenReasoningCatalog()
	evaluations := make([]phase9BTaskEvaluation, 0, len(holdouts))
	responses := map[string]any{}
	receipts := map[string]any{}
	telemetryByTask := map[string]any{}

	for _, hs := range holdouts {
		proxy.setTaskWithOutputLimit(hs.TaskID, "native", hs.MaxOutputTokens, hs.AdaptiveOutputCeil)
		startIdx := ledgerLen()
		ws := t.TempDir()
		hashesBefore := snapshotUserWorkspaceHashes(ws)
		app := bootPhase9BAssistantApp(t, ws, proxySrv.URL, modelID, hs.MaxTurns, hs.MaxOutputTokens)

		cfg, cfgErr := app.assistantModelConfig()
		if cfgErr != nil {
			app.shutdown(context.Background())
			t.Fatal(cfgErr)
		}
		cfg.LocalOnly = true
		cfg.ERTBCanaryEnabled = true
		cfg.ERTBToolTransport = "native"
		cfg.AssistantPromptProfile = "full"
		cfg.MaxTurns = hs.MaxTurns
		cfg.MaxOutputTokens = hs.MaxOutputTokens
		cfg.AdaptiveMaxOutputCeiling = hs.AdaptiveOutputCeil
		cfg.MaxRepairs = 0
		cfg.AutoRecoveryCycles = 0
		cfg.FallbackModels = nil

		roScope := agent.ReadOnlyActionScope("phase9b_unseen_holdout_readonly")
		roScope.WorkspaceRoot = app.assistant().root
		roScope.SessionID = "asst_p9b_" + strings.ToLower(hs.TaskID)
		ctx, cancel := context.WithTimeout(agent.WithActionScope(context.Background(), roScope), 90*time.Second)
		plan, runErr := app.assistant().executeConfigured(ctx, roScope.SessionID, hs.Prompt, nil, &cfg)
		cancel()

		zeroMut := sameWorkspaceHashMap(hashesBefore, snapshotUserWorkspaceHashes(ws))
		app.shutdown(context.Background())

		ev := evaluateUnseenHoldout(hs.TaskID, plan, runErr, sliceLedger(startIdx), zeroMut)
		if plan != nil && plan.ReasoningTelemetry != nil {
			telemetryByTask[hs.TaskID] = plan.ReasoningTelemetry
			if attr, ok := plan.ReasoningTelemetry["effectiveness_attribution"].(string); ok {
				ev.Metadata["runtime_effectiveness_attribution"] = attr
			}
		}
		evaluations = append(evaluations, ev)
		responses[hs.TaskID] = map[string]any{"prompt": hs.Prompt, "response": assistantAnswer(plan)}
		if plan != nil {
			receipts[hs.TaskID] = plan.ToolCalls
		}
	}

	if exportDir != "" {
		_ = os.MkdirAll(exportDir, 0755)
		writeJSON := func(name string, v any) {
			b, _ := json.MarshalIndent(v, "", "  ")
			_ = os.WriteFile(filepath.Join(exportDir, name), b, 0644)
		}
		proxy.mu.Lock()
		ledgerCopy := append([]phase9ALedgerEntry(nil), proxy.ledger...)
		reqCnt := proxy.reqCount
		uIn := proxy.committedInput
		uOut := proxy.committedOutput
		uCost := proxy.committedCostUSD
		proxy.mu.Unlock()

		writeJSON("UNSEEN_HOLDOUT_CATALOG.json", holdouts)
		writeJSON("SIMPLE_QUERY_RESULTS.json", simpleResults)
		writeJSON("UNSEEN_EVALUATION_RESULTS.json", evaluations)
		writeJSON("UNSEEN_ACTUAL_RESPONSES.json", responses)
		writeJSON("UNSEEN_TOOL_RECEIPTS.json", receipts)
		writeJSON("HARNESS_VS_MODEL_TELEMETRY.json", telemetryByTask)
		writeJSON("UNSEEN_REQUEST_LEDGER.json", ledgerCopy)
		writeJSON("UNSEEN_BUDGET_SUMMARY.json", map[string]any{
			"modelID":          modelID,
			"physicalRequests": reqCnt,
			"settledInput":     uIn,
			"settledOutput":    uOut,
			"estimatedCostUSD": uCost,
			"caps": map[string]any{
				"maxRequests":     maxReqs,
				"maxInputTokens":  maxInToks,
				"maxOutputTokens": maxOutToks,
				"maxCostUSD":      maxCost,
			},
		})
	}

	var failedIDs []string
	for _, ev := range evaluations {
		if ev.Status != "VERIFIED" {
			failedIDs = append(failedIDs, fmt.Sprintf("%s(%s:%s)", ev.TaskID, ev.Status, ev.FailureAttribution))
		}
	}
	sort.Strings(failedIDs)
	if len(failedIDs) > 0 {
		t.Fatalf("Unseen reasoning holdouts did not achieve 5/5 VERIFIED: %v", failedIDs)
	}
	// Suppress unused bytes import if needed
	_ = bytes.NewReader
}

func discoverStrongerGeminiModel(baseURL, apiKey, primaryModel string) (string, []string, error) {
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/") + "/models"
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("x-goog-api-key", apiKey)
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("GET /models HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", nil, err
	}
	avail := map[string]string{}
	var allIDs []string
	normPrimary := normalizeModelIdentifier(primaryModel)
	for _, item := range parsed.Data {
		norm := normalizeModelIdentifier(item.ID)
		if norm != "" {
			avail[strings.ToLower(norm)] = norm
			allIDs = append(allIDs, norm)
		}
	}
	sort.Strings(allIDs)
	preferred := []string{
		"gemini-3.5-flash",
		"gemini-3.5-pro",
		"gemini-2.5-flash",
		"gemini-2.5-pro",
		"gemini-3-flash-preview",
		"gemini-2.0-flash",
	}
	for _, cand := range preferred {
		if got, ok := avail[cand]; ok && !strings.EqualFold(got, normPrimary) {
			return got, allIDs, nil
		}
	}
	for _, id := range allIDs {
		low := strings.ToLower(id)
		if strings.Contains(low, "gemini") && !strings.Contains(low, "lite") && !strings.Contains(low, "embed") && !strings.Contains(low, "tts") && !strings.Contains(low, "imagen") && !strings.EqualFold(id, normPrimary) {
			return id, allIDs, nil
		}
	}
	return "", allIDs, fmt.Errorf("no distinct stronger Gemini chat model found among %d models", len(allIDs))
}

func TestPhase09B_StrongerModelComparisonLive(t *testing.T) {
	if strings.TrimSpace(os.Getenv("PHASE9B_LIVE_MODEL_COMPARE")) != "1" {
		t.Skip("Stronger-model comparison skipped unless PHASE9B_LIVE_MODEL_COMPARE=1")
	}
	t.Setenv("TTG_LIVE_CANARY", "1")
	t.Setenv("TTG_ASSISTANT_TEST", "1")
	exportDir := strings.TrimSpace(os.Getenv("PHASE9B_COMPARE_EXPORT_DIR"))

	baseURL, primaryModelID, apiKey, err := loadGemini35FlashLiteFromLocalDB(t)
	if err != nil || baseURL == "" || apiKey == "" {
		t.Fatalf("PHASE_09B_COMPARE_BLOCKED: credential unavailable: %v", err)
	}

	strongerModel, catalogIDs, discErr := discoverStrongerGeminiModel(baseURL, apiKey, primaryModelID)
	if discErr != nil || strongerModel == "" {
		if exportDir != "" {
			_ = os.MkdirAll(exportDir, 0755)
			b, _ := json.MarshalIndent(map[string]any{
				"status":         "SKIPPED_NO_STRONGER_MODEL_ON_KEY",
				"primaryModel":   primaryModelID,
				"availableCount": len(catalogIDs),
				"reason":         fmt.Sprint(discErr),
			}, "", "  ")
			_ = os.WriteFile(filepath.Join(exportDir, "MODEL_COMPARISON_SUMMARY.json"), b, 0644)
		}
		t.Logf("No distinct stronger Gemini model exposed on endpoint (%v); recorded comparison status cleanly.", discErr)
		return
	}

	maxReqs := envIntOrDefault("PHASE9B_COMPARE_MAX_REQUESTS", 7)
	maxInToks := envIntOrDefault("PHASE9B_COMPARE_MAX_INPUT_TOKENS", 35000)
	maxOutToks := envIntOrDefault("PHASE9B_COMPARE_MAX_OUTPUT_TOKENS", 10000)
	maxCost := envFloatOrDefault("PHASE9B_COMPARE_MAX_COST_USD", 0.04)

	// Conservative ceiling pricing for Flash/Pro comparison ($0.30/1M input, $2.50/1M output)
	proxy := &phase9ABudgetProxy{
		upstreamBaseURL:        baseURL,
		expectedUpstreamPrefix: baseURL,
		apiKey:                 apiKey,
		modelID:                strongerModel,
		defaultMaxOutputConfig: 2560,
		maxPerTurnOutputLimit:  3072,
		exportDir:              exportDir,
		maxRequests:            maxReqs,
		maxInputTokens:         maxInToks,
		maxOutputTokens:        maxOutToks,
		maxCostUSD:             maxCost,
		inputRatePerM:          0.30,
		outputRatePerM:         2.50,
	}
	proxySrv := httptest.NewServer(paceLiveProviderHandler(baseURL, proxy))
	defer proxySrv.Close()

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

	b2Spec := phase9BPreRegisteredHoldoutCatalog()[1]
	expectedB2 := solveB2Independently()[0]
	r1Spec := preRegisteredUnseenReasoningCatalog()[0]

	results := map[string]any{}

	// 1. Run B2 on strongerModel (pure prose tool-free mode, MaxTurns=2, MaxOut=3072 — exact apple-to-apple test of stronger model alone vs lite+Harness!)
	proxy.setTaskWithOutputLimit("COMPARE_B2_STRONG_DIRECT", "native", 3072, 3072)
	sIdxB2 := ledgerLen()
	wsB2 := t.TempDir()
	appB2 := bootPhase9BAssistantApp(t, wsB2, proxySrv.URL, strongerModel, 2, 3072)
	appB2.assistant().tools.SetDisabledTools(append(append([]string(nil), phase9BReadOnlyDisabledTools...), "execute_code", "spawn_subagent", "ask_question"))
	planB2, errB2 := runPhase9BAssistantTurn(t, appB2, "asst_cmp_b2", b2Spec.Turns[0], 2, 3072)
	appB2.shutdown(context.Background())
	evB2 := evaluatePhase09BTaskB2(planB2, errB2, sliceLedger(sIdxB2), expectedB2, true)
	results["B2_stronger_model_direct"] = map[string]any{
		"model":      strongerModel,
		"evaluation": evB2,
		"response":   assistantAnswer(planB2),
		"telemetry": func() any {
			if planB2 != nil {
				return planB2.ReasoningTelemetry
			}
			return nil
		}(),
	}

	// 2. Run R1 on strongerModel (with TTG Assistant Harness enabled, MaxTurns=4, MaxOut=2048)
	proxy.setTaskWithOutputLimit("COMPARE_R1_STRONG_HARNESS", "native", 2048, 3072)
	sIdxR1 := ledgerLen()
	wsR1 := t.TempDir()
	appR1 := bootPhase9BAssistantApp(t, wsR1, proxySrv.URL, strongerModel, 4, 2048)
	planR1, errR1 := runPhase9BAssistantTurn(t, appR1, "asst_cmp_r1", r1Spec.Prompt, 4, 2048)
	appR1.shutdown(context.Background())
	evR1 := evaluateUnseenHoldout("R1", planR1, errR1, sliceLedger(sIdxR1), true)
	results["R1_stronger_model_with_harness"] = map[string]any{
		"model":      strongerModel,
		"evaluation": evR1,
		"response":   assistantAnswer(planR1),
		"telemetry": func() any {
			if planR1 != nil {
				return planR1.ReasoningTelemetry
			}
			return nil
		}(),
	}

	if exportDir != "" {
		_ = os.MkdirAll(exportDir, 0755)
		proxy.mu.Lock()
		ledgerCopy := append([]phase9ALedgerEntry(nil), proxy.ledger...)
		reqCnt := proxy.reqCount
		uIn := proxy.committedInput
		uOut := proxy.committedOutput
		uCost := proxy.committedCostUSD
		proxy.mu.Unlock()

		b, _ := json.MarshalIndent(map[string]any{
			"primaryModel":     primaryModelID,
			"strongerModel":    strongerModel,
			"physicalRequests": reqCnt,
			"settledInput":     uIn,
			"settledOutput":    uOut,
			"estimatedCostUSD": uCost,
			"results":          results,
			"ledger":           ledgerCopy,
		}, "", "  ")
		_ = os.WriteFile(filepath.Join(exportDir, "MODEL_COMPARISON_SUMMARY.json"), b, 0644)
	}
}

func envIntOrDefault(key string, def int) int {
	if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return def
}

func envFloatOrDefault(key string, def float64) float64 {
	if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
		if f, err := strconv.ParseFloat(raw, 64); err == nil && f > 0 {
			return f
		}
	}
	return def
}

var (
	liveProviderPacerMu   sync.Mutex
	liveProviderLastStamp time.Time
)

// paceLiveProviderHandler enforces 4.3s minimum spacing (~13.9 RPM) across live Google Gemini requests
// so Free-Tier 15-RPM rate limits are respected cleanly, while keeping 0ms delay on local mock servers.
func paceLiveProviderHandler(upstreamBaseURL string, next http.Handler) http.Handler {
	isLiveGoogle := strings.Contains(strings.ToLower(upstreamBaseURL), "googleapis.com")
	if !isLiveGoogle {
		return next
	}
	minGap := 4300 * time.Millisecond
	if raw := strings.TrimSpace(os.Getenv("PHASE9B_MIN_REQ_INTERVAL_MS")); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms >= 0 {
			minGap = time.Duration(ms) * time.Millisecond
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		liveProviderPacerMu.Lock()
		now := time.Now()
		if !liveProviderLastStamp.IsZero() {
			elapsed := now.Sub(liveProviderLastStamp)
			if elapsed < minGap {
				wait := minGap - elapsed
				liveProviderLastStamp = now.Add(wait)
				liveProviderPacerMu.Unlock()
				time.Sleep(wait)
				next.ServeHTTP(w, r)
				return
			}
		}
		liveProviderLastStamp = now
		liveProviderPacerMu.Unlock()
		next.ServeHTTP(w, r)
	})
}

func TestPhase09B_RegressionsFromLiveDiagnosticFindings(t *testing.T) {
	t.Setenv("TTG_ASSISTANT_TEST", "1")
	ws := t.TempDir()
	app := bootPhase9BAssistantApp(t, ws, "http://127.0.0.1:59999/v1", "mock-lite", 4, 1024)
	defer app.shutdown(context.Background())

	// 1. Multi-tool query ("find_files grep_search") MUST return BOTH find_files AND grep_search!
	searchOut, err := app.assistant().tools.Execute(context.Background(), "tool_search", map[string]any{
		"query": "find_files grep_search",
	})
	if err != nil {
		t.Fatalf("tool_search failed: %v", err)
	}
	if !strings.Contains(searchOut, `"find_files"`) || !strings.Contains(searchOut, `"grep_search"`) {
		t.Fatalf("expected multi-tool query 'find_files grep_search' to return both find_files and grep_search, got: %s", searchOut)
	}

	// 2. Yaegi pure-computation cell with `package main`, `import("fmt")` (no space!), and `func main()`
	// MUST execute main() EXACTLY ONCE (not 4x!) and allow consecutive `package main` cells with same struct name!
	ro := agent.ReadOnlyActionScope("reg_test")
	ro.WorkspaceRoot = app.assistant().root
	ro.SessionID = "asst_reg_cell"
	ctx := agent.WithActionScope(context.Background(), ro)

	cell1 := "package main\nimport(\"fmt\")\ntype Item struct { V int }\nfunc main() {\n\ti := Item{V: 7}\n\tfmt.Printf(\"ONCE=%d\\n\", i.V)\n}"
	out1, err1 := app.assistant().runtime.ExecuteGoCodeWithReset(ctx, "asst_reg_cell", cell1, 30, 0, false)
	if err1 != nil {
		t.Fatalf("cell1 failed: %v (%s)", err1, out1)
	}
	if cnt := strings.Count(out1, "ONCE=7"); cnt != 1 {
		t.Fatalf("expected func main() to execute EXACTLY ONCE, got %d occurrences in %s", cnt, out1)
	}

	cell2 := "package main\nimport(\"fmt\")\ntype Item struct { V string }\nfunc main() {\n\ti := Item{V: \"ok\"}\n\tfmt.Printf(\"SECOND=%s\\n\", i.V)\n}"
	out2, err2 := app.assistant().runtime.ExecuteGoCodeWithReset(ctx, "asst_reg_cell", cell2, 30, 0, false)
	if err2 != nil {
		t.Fatalf("cell2 redeclaring struct Item in standalone package main failed: %v (%s)", err2, out2)
	}
	if cnt := strings.Count(out2, "SECOND=ok"); cnt != 1 || strings.Contains(out2, "ONCE=7") {
		t.Fatalf("expected clean isolated output SECOND=ok once, got %s", out2)
	}

	// 3. Gemini unitemized thinking token accounting (`prompt=3289, completion=1148, total=4657`) MUST confirm cleanly!
	sseWithImplicitThoughts := "data: {\"id\":\"1\",\"model\":\"gemini-3.5-flash\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3289,\"completion_tokens\":1148,\"total_tokens\":4657}}\n\ndata: [DONE]\n\n"
	inT, outT, reasT, totT, _, uStat, accErr := extractAndValidateUsageFromHTTPBody([]byte(sseWithImplicitThoughts), "gemini-3.5-flash", 200)
	if uStat != "CONFIRMED" || accErr != "" || inT != 3289 || outT != 1148 || reasT != 220 || totT != 4657 {
		t.Fatalf("expected Gemini implicit thinking usage CONFIRMED with reas=220, got status=%s err=%q in=%d out=%d reas=%d tot=%d", uStat, accErr, inT, outT, reasT, totT)
	}
}

func TestPhase09B_TargetedB5AndStrongerR1Live(t *testing.T) {
	if strings.TrimSpace(os.Getenv("PHASE9B_LIVE_B5_AND_CMP_R1")) != "1" {
		t.Skip("Targeted B5 + stronger-model R1 skipped unless PHASE9B_LIVE_B5_AND_CMP_R1=1")
	}
	t.Setenv("TTG_LIVE_CANARY", "1")
	t.Setenv("TTG_ASSISTANT_TEST", "1")
	exportDir := strings.TrimSpace(os.Getenv("PHASE9B_B5_CMP_EXPORT_DIR"))

	baseURL, primaryModelID, apiKey, err := loadGemini35FlashLiteFromLocalDB(t)
	if err != nil || baseURL == "" || apiKey == "" {
		t.Fatalf("credential unavailable: %v", err)
	}

	// Part 1: Run B5 on gemini-3.5-flash-lite using exact unchanged Stage 9B B5 rubric (hard cap: 3 reqs, 20k in, 4.5k out, $0.02)
	b5Dir := filepath.Join(exportDir, "b5_completion")
	proxyB5 := &phase9ABudgetProxy{
		upstreamBaseURL:        baseURL,
		expectedUpstreamPrefix: baseURL,
		apiKey:                 apiKey,
		modelID:                primaryModelID,
		defaultMaxOutputConfig: 1280,
		maxPerTurnOutputLimit:  1280,
		exportDir:              b5Dir,
		maxRequests:            3,
		maxInputTokens:         20000,
		maxOutputTokens:        4500,
		maxCostUSD:             0.02,
		inputRatePerM:          0.25,
		outputRatePerM:         1.50,
	}
	proxyB5.setTaskWithOutputLimit("B5", "native", 1280, 1280)
	srvB5 := httptest.NewServer(paceLiveProviderHandler(baseURL, proxyB5))
	defer srvB5.Close()

	wsB5 := t.TempDir()
	if err := populatePhase9BTaskB5Workspace(wsB5); err != nil {
		t.Fatal(err)
	}
	beforeB5 := snapshotUserWorkspaceHashes(wsB5)
	appB5 := bootPhase9BAssistantApp(t, wsB5, srvB5.URL, primaryModelID, 4, 1280)
	specB5 := phase9BPreRegisteredHoldoutCatalog()[4]
	pB5T1, eB5T1 := runPhase9BAssistantTurn(t, appB5, "asst_p9b_b5", specB5.Turns[0], 2, 1280)
	pB5T2, eB5T2 := runPhase9BAssistantTurn(t, appB5, "asst_p9b_b5", specB5.Turns[1], 4, 1280)
	zeroMutB5 := sameWorkspaceHashMap(beforeB5, snapshotUserWorkspaceHashes(wsB5))
	appB5.shutdown(context.Background())

	proxyB5.mu.Lock()
	b5Ledger := append([]phase9ALedgerEntry(nil), proxyB5.ledger...)
	b5Reqs, b5In, b5Out, b5Cost := proxyB5.reqCount, proxyB5.committedInput, proxyB5.committedOutput, proxyB5.committedCostUSD
	proxyB5.mu.Unlock()
	evB5 := evaluatePhase09BTaskB5(pB5T1, pB5T2, eB5T1, eB5T2, b5Ledger, zeroMutB5)

	// Part 2: Run R1 on gemini-3.5-flash (hard cap: 3 reqs, 18k in, 5.5k out, $0.025)
	cmpDir := filepath.Join(exportDir, "stronger_r1")
	strongerModel := "gemini-3.5-flash"
	proxyCmp := &phase9ABudgetProxy{
		upstreamBaseURL:        baseURL,
		expectedUpstreamPrefix: baseURL,
		apiKey:                 apiKey,
		modelID:                strongerModel,
		defaultMaxOutputConfig: 2048,
		maxPerTurnOutputLimit:  2048,
		exportDir:              cmpDir,
		maxRequests:            3,
		maxInputTokens:         18000,
		maxOutputTokens:        5500,
		maxCostUSD:             0.025,
		inputRatePerM:          0.30,
		outputRatePerM:         2.50,
	}
	proxyCmp.setTaskWithOutputLimit("COMPARE_R1_STRONG_HARNESS", "native", 2048, 2048)
	srvCmp := httptest.NewServer(paceLiveProviderHandler(baseURL, proxyCmp))
	defer srvCmp.Close()

	wsR1 := t.TempDir()
	beforeR1 := snapshotUserWorkspaceHashes(wsR1)
	appR1 := bootPhase9BAssistantApp(t, wsR1, srvCmp.URL, strongerModel, 4, 2048)
	r1Spec := preRegisteredUnseenReasoningCatalog()[0]
	planR1, errR1 := runPhase9BAssistantTurn(t, appR1, "asst_cmp_r1_final", r1Spec.Prompt, 4, 2048)
	zeroMutR1 := sameWorkspaceHashMap(beforeR1, snapshotUserWorkspaceHashes(wsR1))
	appR1.shutdown(context.Background())

	proxyCmp.mu.Lock()
	cmpLedger := append([]phase9ALedgerEntry(nil), proxyCmp.ledger...)
	cmpReqs, cmpIn, cmpOut, cmpCost := proxyCmp.reqCount, proxyCmp.committedInput, proxyCmp.committedOutput, proxyCmp.committedCostUSD
	proxyCmp.mu.Unlock()
	evR1 := evaluateUnseenHoldout("R1", planR1, errR1, cmpLedger, zeroMutR1)

	if exportDir != "" {
		_ = os.MkdirAll(exportDir, 0755)
		writeJSON := func(p string, v any) {
			b, _ := json.MarshalIndent(v, "", "  ")
			_ = os.WriteFile(p, b, 0644)
		}
		var b5Calls []agent.ToolCall
		if pB5T1 != nil {
			b5Calls = append(b5Calls, pB5T1.ToolCalls...)
		}
		if pB5T2 != nil {
			b5Calls = append(b5Calls, pB5T2.ToolCalls...)
		}
		writeJSON(filepath.Join(exportDir, "B5_FINAL_EVALUATION.json"), map[string]any{
			"evaluation":    evB5,
			"turn1Response": assistantAnswer(pB5T1),
			"turn2Response": assistantAnswer(pB5T2),
			"toolCalls":     b5Calls,
			"ledger":        b5Ledger,
			"settled":       map[string]any{"requests": b5Reqs, "inputTokens": b5In, "outputTokens": b5Out, "estimatedCostUSD": b5Cost},
		})
		writeJSON(filepath.Join(exportDir, "STRONGER_R1_EVALUATION.json"), map[string]any{
			"model":      strongerModel,
			"evaluation": evR1,
			"response":   assistantAnswer(planR1),
			"toolCalls": func() any {
				if planR1 != nil {
					return planR1.ToolCalls
				}
				return nil
			}(),
			"telemetry": func() any {
				if planR1 != nil {
					return planR1.ReasoningTelemetry
				}
				return nil
			}(),
			"ledger":  cmpLedger,
			"settled": map[string]any{"requests": cmpReqs, "inputTokens": cmpIn, "outputTokens": cmpOut, "estimatedCostUSD": cmpCost},
		})
	}

	if evB5.Status != "VERIFIED" {
		t.Fatalf("B5 did not reach VERIFIED: %+v", evB5)
	}
	if evR1.Status != "VERIFIED" {
		t.Fatalf("Stronger-model R1 did not reach VERIFIED: %+v", evR1)
	}
}
