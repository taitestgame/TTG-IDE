package impact

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
	"ttgide/internal/capabilities"
	terminal "ttgide/internal/capabilities/tools/terminal"
)

type RunRequest struct {
	ID             string   `json:"id"`
	AnalysisID     string   `json:"analysisId"`
	SnapshotID     string   `json:"snapshotId"`
	TestIDs        []string `json:"testIds"`
	TimeoutSeconds int      `json:"timeoutSeconds"`
}
type ExecutionReceipt struct {
	Evidence   []capabilities.EvidenceRecord `json:"evidence,omitempty"`
	TaskID     string                        `json:"taskId"`
	Command    string                        `json:"command"`
	Directory  string                        `json:"directory"`
	ExitCode   *int                          `json:"exitCode"`
	Done       bool                          `json:"done"`
	Canceled   bool                          `json:"canceled"`
	Output     string                        `json:"output"`
	OutputPath string                        `json:"outputPath"`
	Truncated  bool                          `json:"truncated"`
	Error      string                        `json:"error"`
}
type RunResult struct {
	ID         string             `json:"id"`
	SnapshotID string             `json:"snapshotId"`
	Status     string             `json:"status"`
	Tests      []Test             `json:"tests"`
	Receipts   []ExecutionReceipt `json:"receipts"`
	Stale      bool               `json:"stale"`
	StartedAt  time.Time          `json:"startedAt"`
	DurationMS int64              `json:"durationMs"`
	Warnings   []string           `json:"warnings"`
}
type UserExecutor interface {
	ExecuteUserAction(context.Context, string, map[string]any) (string, error)
}

func shellQuote(s string) string {
	if runtime.GOOS == "windows" {
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}
func testCommand(names []string, seconds int) string {
	quoted := make([]string, 0, len(names))
	for _, n := range names {
		quoted = append(quoted, regexp.QuoteMeta(n))
	}
	sort.Strings(quoted)
	args := "go test -mod=readonly -json -count=1 -p=1 -parallel=2 -timeout=" + fmt.Sprint(seconds) + "s -run " + shellQuote("^("+strings.Join(quoted, "|")+")$") + " ."
	if runtime.GOOS == "windows" {
		return "$env:GOPROXY='off'; $env:GOTOOLCHAIN='local'; $env:GOWORK='off'; $env:GOMAXPROCS='2'; " + args + "; exit $LASTEXITCODE"
	}
	return "GOPROXY=off GOTOOLCHAIN=local GOWORK=off GOMAXPROCS=2 " + args
}

// RunSelected is a native user action, like App.RunTerminalCommand. The caller
// supplies a retained analysis, never arbitrary package paths/commands from UI.
// All processes, output bounds, cancellation and exit ownership remain terminal's.
func RunSelected(ctx context.Context, exec UserExecutor, analysis Result, req RunRequest) (RunResult, error) {
	start := time.Now()
	r := RunResult{ID: req.ID, SnapshotID: analysis.Snapshot.ID, Status: "NOT_RUN", Tests: []Test{}, Receipts: []ExecutionReceipt{}, Warnings: []string{}, StartedAt: start.UTC()}
	if exec == nil {
		return r, fmt.Errorf("BLOCKED: existing native terminal capability unavailable")
	}
	if req.AnalysisID != analysis.ID || req.SnapshotID != analysis.Snapshot.ID || analysis.Snapshot.Stale {
		return r, fmt.Errorf("STALE_ANALYSIS: analyze again")
	}
	if len(req.TestIDs) == 0 || len(req.TestIDs) > 32 {
		return r, fmt.Errorf("select 1..32 retained test candidates")
	}
	seconds := req.TimeoutSeconds
	if seconds <= 0 {
		seconds = 30
	}
	if seconds > 90 {
		seconds = 90
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds+5)*time.Second)
	defer cancel()
	if e := ValidateSnapshot(ctx, analysis.Workspace, analysis.Snapshot); e != nil {
		return r, e
	}
	allowed := map[string]Test{}
	nameCounts := map[string]int{}
	for _, t := range analysis.Tests {
		allowed[t.ID] = t
		nameCounts[t.Directory+"\x00"+t.Name]++
	}
	seen := map[string]bool{}
	groups := map[string][]int{}
	for _, id := range req.TestIDs {
		t, ok := allowed[id]
		if !ok || seen[id] {
			return r, fmt.Errorf("invalid/duplicate retained test candidate")
		}
		seen[id] = true
		if nameCounts[t.Directory+"\x00"+t.Name] > 1 {
			return r, fmt.Errorf("AMBIGUOUS_TEST_NAME: internal/external test packages share %s", t.Name)
		}
		if !tokenIdentifier(t.Name) {
			return r, fmt.Errorf("invalid test name")
		}
		dir, e := canonical(t.Directory)
		if e != nil {
			return r, e
		}
		rel, e := filepath.Rel(analysis.Workspace, dir)
		if e != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return r, fmt.Errorf("test directory outside workspace")
		}
		r.Tests = append(r.Tests, t)
		groups[dir] = append(groups[dir], len(r.Tests)-1)
	}
	if len(groups) > 8 {
		return r, fmt.Errorf("select tests in at most 8 packages")
	}
	dirs := make([]string, 0, len(groups))
	for d := range groups {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		if ctx.Err() != nil {
			r.Status = "UNKNOWN"
			r.Warnings = append(r.Warnings, ctx.Err().Error())
			break
		}
		names := []string{}
		for _, i := range groups[dir] {
			names = append(names, r.Tests[i].Name)
		}
		command := testCommand(names, seconds)
		oracle, oracleErr := capabilities.PinOracle(analysis.Snapshot.ID, capabilities.TaskDigest("impact/go-test-json-v1"), []string{"managed-shell", command}, time.Duration(seconds+5)*time.Second, len(names), nil)
		runCtx, capture := terminal.CaptureManagedTask(ctx)
		runCtx = capabilities.WithExecutionProfile(runCtx, req.ID, "impact")
		output, err := exec.ExecuteUserAction(runCtx, "run_command", map[string]any{"command": command, "cwd": dir, "wait_ms": float64(120000), "_session_id": "impact_" + req.ID})
		receipt := ExecutionReceipt{Command: command, Directory: dir, Output: output}
		if err != nil {
			receipt.Error = err.Error()
		}
		task := capture.Task()
		if task != nil {
			id, _, exit, done, _, out := task.GetSummary(128 << 10)
			receipt.TaskID, receipt.Done, receipt.Canceled, receipt.Output = id, done, task.WasCanceled(), out
			if done {
				receipt.ExitCode = &exit
			}
			receipt.OutputPath, receipt.Truncated, _ = task.OutputSpill()
		}
		if strings.Contains(receipt.Output, "test timed out after") {
			r.Warnings = append(r.Warnings, "GO_TEST_TIMEOUT: selected tests did not complete normally")
		}
		if len(receipt.Output) > 128<<10 {
			receipt.Output = receipt.Output[:128<<10]
			receipt.Truncated = true
		}
		r.Receipts = append(r.Receipts, receipt)
		statuses := parseTestOutput(receipt.Output, names, strings.TrimSuffix(r.Tests[groups[dir][0]].Package, "_test"))
		for _, i := range groups[dir] {
			status := statuses[r.Tests[i].Name]
			if task == nil {
				status = "BLOCKED"
			} else if !receipt.Done || receipt.Canceled || ctx.Err() != nil {
				status = "UNKNOWN"
			} else if status == "" {
				status = "UNKNOWN"
			}
			r.Tests[i].Status = status
		}
		if task != nil && receipt.Done && receipt.ExitCode != nil {
			id := capabilities.OperationExecutionMeta{TaskID: req.ID, RequestID: req.ID, OperationID: capabilities.TaskDigest(req.ID + "\x00" + dir + "\x00" + command), AttemptID: receipt.TaskID, Origin: "impact"}
			exit := *receipt.ExitCode
			r.Receipts[len(r.Receipts)-1].Evidence = []capabilities.EvidenceRecord{{Kind: capabilities.EvidenceProcess, VerifierID: "terminal/managed-process", Identity: id, SourceFingerprint: analysis.Snapshot.ID, ExitCode: &exit}}
			passed, failed, skipped := 0, 0, 0
			for _, name := range names {
				switch statuses[name] {
				case "PASS":
					passed++
				case "FAIL":
					failed++
				case "SKIP":
					skipped++
				}
			}
			if oracleErr == nil {
				proof, err := capabilities.VerifyOracleRun(ctx, oracle, capabilities.ProcessObservation{Identity: id, SourceFingerprint: analysis.Snapshot.ID, OracleDigest: oracle.Digest(), Argv: []string{"managed-shell", command}, HarnessFingerprint: capabilities.TaskDigest("impact/go-test-json-v1"), Done: receipt.Done, Canceled: receipt.Canceled, ExitCode: receipt.ExitCode, TestsRun: passed + failed + skipped, TestsPassed: passed, TestsFailed: failed, TestsSkipped: skipped})
				if err == nil {
					r.Receipts[len(r.Receipts)-1].Evidence = append(r.Receipts[len(r.Receipts)-1].Evidence, proof.Evidence())
				}
			}
		}
	}
	r.Status = "PASS"
	for _, t := range r.Tests {
		switch t.Status {
		case "FAIL":
			r.Status = "FAIL"
		case "BLOCKED", "UNKNOWN", "NOT_RUN":
			if r.Status != "FAIL" {
				r.Status = t.Status
			}
		case "SKIP":
			if r.Status == "PASS" {
				r.Status = "SKIP"
			}
		}
	}
	// Process/package failure cannot be promoted to global PASS by one test event.
	for _, p := range r.Receipts {
		if !p.Done || p.ExitCode == nil || *p.ExitCode != 0 || p.Canceled {
			if r.Status != "FAIL" && r.Status != "BLOCKED" {
				r.Status = "UNKNOWN"
			}
		}
	}
	checkCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	if e := ValidateSnapshot(checkCtx, analysis.Workspace, analysis.Snapshot); e != nil {
		r.Stale = true
		r.Warnings = append(r.Warnings, "SOURCE_CHANGED_OR_RECHECK_UNAVAILABLE: test observations do not verify current graph")
		if r.Status == "PASS" {
			r.Status = "UNKNOWN"
		}
	}
	if ctx.Err() != nil {
		r.Status = "UNKNOWN"
		r.Warnings = append(r.Warnings, ctx.Err().Error())
	}
	if analysis.Snapshot.EditorDirty {
		r.Warnings = append(r.Warnings, "DISK_TESTS_ONLY: unsaved editor draft was not executed")
	}
	if r.Stale || ctx.Err() != nil || analysis.Snapshot.EditorDirty || !analysis.Snapshot.Complete {
		// Process exit remains a fact; stale/incomplete source cannot certify an oracle.
		for i := range r.Receipts {
			filtered := []capabilities.EvidenceRecord{}
			for _, ev := range r.Receipts[i].Evidence {
				if ev.Kind != capabilities.EvidenceOracle {
					filtered = append(filtered, ev)
				}
			}
			r.Receipts[i].Evidence = filtered
		}
	}
	r.DurationMS = time.Since(start).Milliseconds()
	return r, nil
}

var identifierPattern = regexp.MustCompile(`^[\pL_][\pL\pN_]*$`)

func tokenIdentifier(s string) bool { return identifierPattern.MatchString(s) }
func parseTestOutput(output string, names []string, pkg string) map[string]string {
	allowed := map[string]bool{}
	for _, n := range names {
		allowed[n] = true
	}
	result := map[string]string{}
	scanner := bufio.NewScanner(strings.NewReader(output))
	scanner.Buffer(make([]byte, 4096), 256<<10)
	for scanner.Scan() {
		var e struct{ Action, Package, Test string }
		if json.Unmarshal(scanner.Bytes(), &e) != nil || e.Package != pkg || !allowed[e.Test] {
			continue
		}
		switch e.Action {
		case "pass":
			if result[e.Test] != "FAIL" {
				result[e.Test] = "PASS"
			}
		case "fail":
			result[e.Test] = "FAIL"
		case "skip":
			result[e.Test] = "SKIP"
		}
	}
	return result
}

var _ UserExecutor = (*capabilities.Manager)(nil)
