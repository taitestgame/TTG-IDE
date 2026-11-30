package experiments

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"ttgide/internal/capabilities"
)

func statistics(samples []float64) (float64, float64) {
	s := append([]float64(nil), samples...)
	sort.Float64s(s)
	if len(s) == 0 {
		return 0, 0
	}
	median := s[len(s)/2]
	if len(s)%2 == 0 {
		median = (s[len(s)/2-1] + median) / 2
	}
	mean := 0.
	for _, v := range s {
		mean += v
	}
	mean /= float64(len(s))
	variance := 0.
	for _, v := range s {
		variance += (v - mean) * (v - mean)
	}
	if mean == 0 {
		return median, 0
	}
	return median, math.Sqrt(variance/float64(len(s))) / mean
}

func (m *Manager) CompareExperiment(ctx context.Context, id string) (Experiment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.experiments[id]
	if m.researchActive[id] != nil && ctx.Value(researchControlKey{}) != m {
		return Experiment{}, fmt.Errorf("research orchestration owns comparison")
	}
	if e == nil || m.active[id] != nil {
		return Experiment{}, fmt.Errorf("experiment unavailable/busy")
	}
	d := Decision{Outcome: NoDecision, Rationale: "Insufficient valid comparable evidence"}
	candidateA, candidateB := "A", "B"
	if e.Research != nil {
		candidateA = latestResearchArm(*e, "A")
		candidateB = latestResearchArm(*e, "B")
	}
	e.Decision = d
	eligible := map[string]bool{}
	correctnessComparable := map[string]bool{}
	sources := map[string]string{}
	decisions := map[string]ArmDecision{}
	integrity := m.verifyParent(ctx, *e) == nil
	spec, err := capabilities.PinCommonOracle(e.Oracle)
	if err != nil || spec.Digest() != e.OracleDigest {
		integrity = false
	}
	for _, v := range e.Variants {
		sources[v.ID] = v.Source.Fingerprint
		a := ArmDecision{Arm: v.ID, Comparison: NoDecision}
		count := 0
		valid := true
		comparable := true
		source, err := sourceManifest(v.Root, e.TargetFiles...)
		if err != nil || source.Fingerprint != v.Source.Fingerprint {
			valid = false
			comparable = false
		}
		for _, t := range e.Trials {
			if t.Arm != v.ID {
				continue
			}
			count++
			hash, err := digestFile(t.RawLog)
			if err != nil || hash != t.RawSHA256 {
				valid = false
				comparable = false
			}
			if t.Outcome != ValidTrial && t.Outcome != TestFailed {
				comparable = false
			}
			if t.CommonOracle != e.OracleDigest || t.SourceFingerprint != v.Source.Fingerprint || !t.Receipt.Done || t.Receipt.ExitCode == nil {
				comparable = false
			}
			if t.Outcome != ValidTrial || t.CommonOracle != e.OracleDigest || t.SourceFingerprint != v.Source.Fingerprint || len(t.Evidence) != 1 {
				valid = false
			}
			for _, b := range t.Benchmarks {
				a.Samples = append(a.Samples, b.NsPerOp)
			}
		}
		eligible[v.ID] = valid && integrity && count == e.Oracle.Repetitions && !e.Canceled && e.Status != "BLOCKED"
		correctnessComparable[v.ID] = comparable && integrity && count == e.Oracle.Repetitions
		a.Median, a.CoefficientVariation = statistics(a.Samples)
		a.Reason = "All required repetitions and correctness gates required"
		decisions[v.ID] = a
	}
	if len(e.Oracle.Metrics) == 0 {
		d.StatisticalLimitations = fmt.Sprintf("Deterministic correctness gate over %d isolated repetitions; no parametric hypothesis test applied; timing differences are not scored without explicit benchmark metrics.", e.Oracle.Repetitions)
		correct := []string{}
		for _, arm := range []string{"baseline", candidateA, candidateB} {
			if eligible[arm] {
				correct = append(correct, arm)
			}
		}
		if len(correct) == 1 && correct[0] != "baseline" && correctnessComparable["baseline"] && correctnessComparable[candidateA] && correctnessComparable[candidateB] {
			d.Winner = correct[0]
			d.Outcome = Better
			d.Rationale = "Only this arm passes every required correctness repetition"
			a := decisions[d.Winner]
			a.Comparison = Better
			a.Reason = d.Rationale
			decisions[d.Winner] = a
		} else if eligible["baseline"] && correctnessComparable[candidateA] && correctnessComparable[candidateB] {
			regressed := 0
			for _, arm := range []string{candidateA, candidateB} {
				a := decisions[arm]
				if !eligible[arm] {
					a.Comparison = Worse
					a.Reason = "Candidate regressed correctness relative to passing baseline"
					decisions[arm] = a
					regressed++
				} else {
					a.Comparison = Equivalent
					a.Reason = "Candidate matched passing baseline on all correctness repetitions"
					decisions[arm] = a
				}
			}
			if regressed == 2 {
				d.Outcome = Worse
				d.Rationale = "All candidate variants regressed correctness relative to passing baseline"
			} else if regressed == 1 {
				d.Outcome = NoDecision
				d.Rationale = "One candidate regressed (WORSE) and one matched passing baseline (EQUIVALENT); no improvement over baseline"
			} else {
				d.Outcome = Equivalent
				d.Rationale = "Baseline and both candidates passed all correctness repetitions identically"
			}
		}
		if e.Research != nil && eligible[candidateA] && eligible[candidateB] {
			d.Outcome = Equivalent
			d.Rationale = "Both independent candidates passed all correctness repetitions; no unique winner"
		}
	} else if eligible["baseline"] {
		d.StatisticalLimitations = fmt.Sprintf("Fixed small-sample median/CV comparison across %d repetitions (max_cv=%.2f, improvement_threshold=%.2f, equivalence_tolerance=%.2f); high variance or small sample size defaults conservatively to NO_DECISION.", e.Oracle.Repetitions, e.Oracle.MaxCoefficientVariation, e.Oracle.ImprovementThreshold, e.Oracle.EquivalenceTolerance)
		base := decisions["baseline"]
		for _, arm := range []string{candidateA, candidateB} {
			a := decisions[arm]
			if eligible[arm] && len(a.Samples) == e.Oracle.Repetitions && len(base.Samples) == e.Oracle.Repetitions && base.Median > 0 && base.CoefficientVariation <= e.Oracle.MaxCoefficientVariation && a.CoefficientVariation <= e.Oracle.MaxCoefficientVariation {
				ratio := (base.Median - a.Median) / base.Median
				switch {
				case ratio >= e.Oracle.ImprovementThreshold:
					a.Comparison = Better
				case ratio <= -e.Oracle.ImprovementThreshold:
					a.Comparison = Worse
				case math.Abs(ratio) <= e.Oracle.EquivalenceTolerance:
					a.Comparison = Equivalent
				}
				a.Reason = "Median comparison after correctness; all samples retained; variability threshold applied"
				if sources[arm] == sources["baseline"] && (a.Comparison == Better || a.Comparison == Worse) {
					a.Comparison = NoDecision
					a.Reason = "Identical source cannot establish a candidate improvement/regression from timing noise"
				}
			} else if !eligible[arm] && correctnessComparable[arm] {
				a.Comparison = Worse
				a.Reason = "Candidate regressed correctness relative to passing baseline"
			} else {
				a.Reason = "Correctness, repetition or variability gate not satisfied"
			}
			decisions[arm] = a
		}
		a, b := decisions[candidateA], decisions[candidateB]
		if a.Comparison == Better && b.Comparison != Better {
			d.Winner = candidateA
			d.Outcome = Better
		} else if b.Comparison == Better && a.Comparison != Better {
			d.Winner = candidateB
			d.Outcome = Better
		} else if a.Comparison == Worse && b.Comparison == Worse {
			d.Outcome = Worse
		} else if a.Comparison == Equivalent && b.Comparison == Equivalent {
			d.Outcome = Equivalent
		}
		d.Rationale = "Correctness first; fixed median/CV policy; ambiguous evidence yields NO_DECISION"
	}
	for _, variant := range e.Variants {
		arm := variant.ID
		if a, ok := decisions[arm]; ok {
			d.Arms = append(d.Arms, a)
		}
	}
	e.Decision = d
	if !e.Canceled && !e.Archived && e.Status != "BLOCKED" {
		e.Status = "AWAITING_REVIEW"
	}
	if err = m.persistLocked(e); err != nil {
		return clone(e), err
	}
	return clone(e), nil
}
func (m *Manager) ReadEvidence(id, trialID string) (string, error) {
	if !idPattern.MatchString(id) || strings.ContainsAny(trialID, `/\`) || strings.Contains(trialID, "..") {
		return "", fmt.Errorf("invalid experiment or trial identifier")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.experiments[id]
	if e == nil {
		return "", fmt.Errorf("experiment not found")
	}
	expDir := filepath.Clean(filepath.Join(m.root, id))
	for _, t := range e.Trials {
		if t.ID == trialID {
			logPath := filepath.Clean(t.RawLog)
			rel, relErr := filepath.Rel(expDir, logPath)
			if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
				return "", fmt.Errorf("evidence path outside experiment boundary")
			}
			hash, err := digestFile(logPath)
			if err != nil || hash != t.RawSHA256 {
				return "", fmt.Errorf("evidence integrity mismatch")
			}
			info, err := os.Stat(logPath)
			if err != nil || info.Size() > e.Oracle.Budgets.MaxOutputBytes+1 {
				return "", fmt.Errorf("evidence size exceeds budget")
			}
			b, err := os.ReadFile(logPath)
			return string(b), err
		}
	}
	return "", fmt.Errorf("trial not found")
}
