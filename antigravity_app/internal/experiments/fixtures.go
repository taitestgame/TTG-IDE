package experiments

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
)

const moduleName = "fixture.local/controlled"
const resultJSON = "{\"verified\":true}\n"

func presetSource(kind, arm string) string {
	if c, ok := corpusFixture(kind); ok {
		return c.Sources["impl.go"]
	}
	if strings.HasPrefix(kind, "research_") {
		task := strings.TrimPrefix(kind, "research_")
		if task == "R05" {
			return presetSource("performance", arm)
		}
		if task == "R02" {
			return "package fixture\nfunc Adult(age int)bool{return age>threshold()}\n"
		}
		return presetSource("bugfix", arm)
	}
	if kind == "skill_csv_ledger" {
		// Deliberately buggy baseline: does not strip UTF-8 BOM, does not normalize CRLF,
		// does not filter VOID rows, and does not append SUMMARY_TOTAL.
		return "package fixture\n\nfunc NormalizeLedgerCSV(raw string) string {\n\treturn raw\n}\n"
	}
	if kind == "bugfix" {
		op := ">"
		if arm == "A" {
			op = ">="
		}
		if arm == "B" {
			return "package fixture\nfunc Adult(age int)bool{return age>=21}\n"
		}
		return "package fixture\nfunc Adult(age int)bool{return age" + op + "18}\n"
	}
	if kind == "performance" && arm == "A" {
		return "package fixture\nfunc Work(n int)int{if n<0||n>4096{return 0};return n*(n-1)/2}\n"
	}
	return "package fixture\nfunc Work(n int)int{if n<0||n>4096{return 0};sum:=0;for i:=0;i<n;i++{sum+=i};return sum}\n"
}
func oracleFixture(kind string) (string, string, []string) {
	if c, ok := corpusFixture(kind); ok {
		return c.Harness, "[]", []string{"TestContract"}
	}
	if strings.HasPrefix(kind, "research_") {
		if kind == "research_R05" {
			return oracleFixture("performance")
		}
		return oracleFixture("bugfix")
	}
	if kind == "skill_csv_ledger" {
		return `package fixture
import("testing";"os";"encoding/json";"strings")
func TestBoundary(t *testing.T){
	b,e:=os.ReadFile("phase3c_oracle_data.json");if e!=nil{t.Fatal(e)}
	var tc struct{Input string;Expected string}
	if e=json.Unmarshal(b,&tc);e!=nil{t.Fatal(e)}
	got:=NormalizeLedgerCSV(tc.Input)
	if strings.HasPrefix(got,"\xEF\xBB\xBF"){t.Fatalf("utf8 BOM not stripped")}
	if strings.Contains(got,"\r"){t.Fatalf("CRLF not normalized to LF")}
	if got!=tc.Expected{t.Fatalf("mismatch:\ngot:\n%q\nwant:\n%q",got,tc.Expected)}
	if e=os.WriteFile("phase3c_oracle_result.json",[]byte("{\"verified\":true}\n"),0600);e!=nil{t.Fatal(e)}
}
func TestRegression(t *testing.T){
	in:="\xEF\xBB\xBFOrderID,Subtotal,Tax,Status\r\nORD-1,10.00,0.80,PAID\r\nORD-2,99.00,7.92,VOID\r\nORD-3,20.00,1.60,PAID\r\n"
	want:="id,total\nORD-1,10.80\nORD-3,21.60\nSUMMARY_TOTAL,32.40\n"
	got:=NormalizeLedgerCSV(in)
	if got!=want{t.Fatalf("regression failed:\ngot:\n%q\nwant:\n%q",got,want)}
}
`, `{"Input":"\uFEFFInvoiceID,NetAmount,TaxAmount,Status\r\nINV-501,200.00,16.00,PAID\r\nINV-502,99.99,8.00,VOID\r\nINV-503,75.50,6.04,PAID\r\n","Expected":"id,total\nINV-501,216.00\nINV-503,81.54\nSUMMARY_TOTAL,297.54\n"}`, []string{"TestBoundary", "TestRegression"}
	}
	if kind == "bugfix" {
		return `package fixture
import("testing";"os";"encoding/json")
func TestBoundary(t *testing.T){b,e:=os.ReadFile("phase3c_oracle_data.json");if e!=nil{t.Fatal(e)};var cases []struct{Age int;Expected bool};if e=json.Unmarshal(b,&cases);e!=nil{t.Fatal(e)};for _,c:=range cases{if Adult(c.Age)!=c.Expected{t.Fatalf("age=%d",c.Age)}};if e=os.WriteFile("phase3c_oracle_result.json",[]byte("{\"verified\":true}\n"),0600);e!=nil{t.Fatal(e)}}
func TestRegression(t *testing.T){if Adult(-1)||!Adult(80){t.Fatal("regression")}}
`, `[{"Age":17,"Expected":false},{"Age":18,"Expected":true},{"Age":19,"Expected":true}]`, []string{"TestBoundary", "TestRegression"}
	}
	extra := ""
	tests := []string{"TestBoundary", "TestRegression"}
	if kind == "cancellation" {
		extra = "func TestSlow(t *testing.T){time.Sleep(10*time.Second)}\n"
		tests = append(tests, "TestSlow")
	}
	imports := "\"testing\";\"os\";\"encoding/json\""
	if kind == "cancellation" {
		imports += ";\"time\""
	}
	return "package fixture\nimport(" + imports + ")\n" + `func TestBoundary(t *testing.T){b,e:=os.ReadFile("phase3c_oracle_data.json");if e!=nil{t.Fatal(e)};var ns []int;if e=json.Unmarshal(b,&ns);e!=nil{t.Fatal(e)};_ = ns;expected:=0;for n:=0;n<=4096;n++{if Work(n)!=expected{t.Fatalf("n=%d",n)};expected+=n};if e=os.WriteFile("phase3c_oracle_result.json",[]byte("{\"verified\":true}\n"),0600);e!=nil{t.Fatal(e)}}
func TestRegression(t *testing.T){max:=int(^uint(0)>>1);for _,n:=range []int{-2,-1,4097,max,-max-1,2147483647,-2147483648}{if Work(n)!=0{t.Fatalf("out-of-domain n=%d",n)}}}
var benchmarkSink int
var benchmarkInput=4096
func BenchmarkWork(b *testing.B){for i:=0;i<b.N;i++{benchmarkSink=Work(benchmarkInput)}}
` + extra, `[0,1,2,18,4096]`, tests
}

// CreateExperiment supports only host-authored disposable fixtures. It never
// snapshots/commits a caller's dirty source or invokes a model.
func (m *Manager) CreateExperiment(ctx context.Context, kind, hypothesis string) (Experiment, error) {
	switch kind {
	case "bugfix", "performance", "no_winner", "cancellation", "skill_csv_ledger":
	default:
		if _, ok := corpusFixture(kind); !validResearchKind(kind) && !ok {
			return Experiment{}, fmt.Errorf("unsupported controlled fixture")
		}
	}
	if len(hypothesis) == 0 || len(hypothesis) > 4096 {
		return Experiment{}, fmt.Errorf("bounded hypothesis required")
	}
	id := nonce("exp_")
	dir := filepath.Join(m.root, id)
	repo := filepath.Join(dir, "repository")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return Experiment{}, err
	}
	if err := os.Mkdir(repo, 0700); err != nil {
		return Experiment{}, err
	}
	targets := []string{"impl.go"}
	inputs := map[string]string{"go.mod": "module " + moduleName + "\n\ngo 1.26\n", "impl.go": presetSource(kind, "baseline")}
	if kind == "research_R02" {
		targets = append(targets, "rules.go")
		inputs["rules.go"] = "package fixture\nfunc threshold()int{return 19}\n"
	}
	if c, ok := corpusFixture(kind); ok {
		targets = append([]string(nil), c.Task.Targets...)
		for name, body := range c.Sources {
			inputs[name] = body
		}
	}
	for name, body := range inputs {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0600); err != nil {
			return Experiment{}, err
		}
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return Experiment{}, err
	}
	gitEnv := map[string]string{}
	for k, v := range m.env {
		gitEnv[k] = v
	}
	gitEnv["GIT_CONFIG_NOSYSTEM"] = "1"
	gitEnv["GIT_CONFIG_GLOBAL"] = os.DevNull
	gitEnv["GIT_TERMINAL_PROMPT"] = "0"
	addArgs := append([]string{"add", "--", "go.mod"}, targets...)
	for _, args := range [][]string{{"init"}, addArgs, {"-c", "user.name=TTG Fixture", "-c", "user.email=fixture@invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + dir, "commit", "--no-verify", "-m", "controlled disposable fixture"}} {
		r, _, e := managed(ctx, dir, repo, append([]string{git}, args...), gitEnv, 64<<10)
		if e != nil || r.ExitCode == nil || *r.ExitCode != 0 {
			return Experiment{}, fmt.Errorf("fixture git failed: %v", e)
		}
	}
	r, out, err := managed(ctx, dir, repo, []string{git, "rev-parse", "HEAD"}, gitEnv, 64<<10)
	if err != nil || r.ExitCode == nil || *r.ExitCode != 0 {
		return Experiment{}, fmt.Errorf("fixture commit unavailable")
	}
	b, err := agent.PinReviewedBaseline(ctx, repo, strings.TrimSpace(out))
	if err != nil {
		return Experiment{}, err
	}
	manifest, err := sourceManifest(repo, targets...)
	if err != nil {
		return Experiment{}, err
	}
	harness, data, tests := oracleFixture(kind)
	oracleDir := filepath.Join(dir, "oracle")
	if err = os.Mkdir(oracleDir, 0700); err != nil {
		return Experiment{}, err
	}
	hashes := map[string]string{}
	for name, body := range map[string]string{harnessName: harness, dataName: data} {
		path := filepath.Join(oracleDir, name)
		if err = os.WriteFile(path, []byte(body), 0600); err != nil {
			return Experiment{}, err
		}
		hashes[name], err = digestFile(path)
		if err != nil {
			return Experiment{}, err
		}
	}
	argv := []string{m.goPath, "test", "-mod=readonly", "-json", "-count=1", "-p=1", "-parallel=1", "-timeout=15s", "-run=^(" + strings.Join(tests, "|") + ")$"}
	metrics := []capabilities.OracleMetric{}
	if kind == "performance" || kind == "no_winner" || kind == "research_R05" || kind == "corpus_C10" {
		argv = append(argv, "-bench=^BenchmarkWork$", "-benchtime=100ms", "-benchmem", "-cpu=1")
		metrics = []capabilities.OracleMetric{{Name: "ns_per_op", Unit: "ns/op", Goal: "minimize"}}
	}
	argv = append(argv, ".")
	oracleID := "ttg-controlled-" + kind
	if kind == "performance" || kind == "no_winner" || kind == "cancellation" || kind == "research_R05" {
		oracleID += "-contract-v2"
	}
	cfg := capabilities.CommonOracleConfig{ID: oracleID, Version: 1, BaselineIdentity: b.Fingerprint(), BaselineSourceFingerprint: manifest.Fingerprint, Argv: argv, WorkingDirectoryPolicy: "arm_root", HarnessHashes: hashes, RequiredTests: tests, ToolchainVersion: m.goVersion, ToolchainHash: m.goHash, Environment: m.env, Budgets: capabilities.OracleBudgets{TimeoutSeconds: 60, MaxOutputBytes: 256 << 10, MaxTrials: 9, MaxParallel: 1}, ExpectedOutcomes: []string{"exit0", "all_required_tests_pass", "artifact_readback"}, Metrics: metrics, Repetitions: 3, MaxCoefficientVariation: .25, ImprovementThreshold: .20, EquivalenceTolerance: .05}
	resultHash := sha256.Sum256([]byte(resultJSON))
	cfg.ArtifactHashes = map[string]string{resultName: hex.EncodeToString(resultHash[:])}
	spec, err := capabilities.PinCommonOracle(cfg)
	if err != nil {
		return Experiment{}, err
	}
	cfg, _ = spec.CommonConfig()
	e := &Experiment{Version: 1, ID: id, Hypothesis: hypothesis, Kind: kind, Status: "CREATED", Baseline: b.Reference(), ParentSource: manifest, Oracle: cfg, OracleDigest: spec.Digest(), Variants: []Variant{}, Trials: []Trial{}, MutationReceipts: []agent.ExecutionReceipt{}, Decision: Decision{Outcome: NoDecision, Rationale: "No trials executed"}}
	e.TargetFiles = targets
	m.mu.Lock()
	defer m.mu.Unlock()
	m.experiments[id] = e
	if err = m.persistLocked(e); err != nil {
		return clone(e), err
	}
	return clone(e), nil
}
func (m *Manager) ApplyFixtureCandidates(ctx context.Context, id string) (Experiment, error) {
	e, err := m.GetExperiment(id)
	if err != nil {
		return e, err
	}
	for _, arm := range []string{"A", "B"} {
		idx := armIndex(&e, arm)
		if idx >= 0 && e.Variants[idx].Changed {
			continue
		}
		if _, err = m.ApplyChanges(ctx, id, arm, "impl.go", presetSource(e.Kind, arm)); err != nil {
			return e, err
		}
	}
	return m.GetExperiment(id)
}
