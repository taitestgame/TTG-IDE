package experiments

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
	"syscall"
	"time"
	"ttgide/internal/agent"
	"ttgide/internal/capabilities"
	fsTool "ttgide/internal/capabilities/tools/fs"
	"ttgide/internal/checkpoint"
)

type ResearchSession func(context.Context, *agent.AgentRuntime, string, string, string, agent.AgentRuntimeConfig) (*agent.Plan, error)

type Manager struct {
	researchSession           ResearchSession
	mu                        sync.Mutex
	root                      string
	experiments               map[string]*Experiment
	active                    map[string]context.CancelFunc
	researchActive            map[string]context.CancelFunc
	batches                   map[string]bool
	closed                    bool
	wg                        sync.WaitGroup
	goPath, goHash, goVersion string
	env                       map[string]string
	notify                    func(capabilities.TaskContractV1)
	loadErrors                []string
	durableRevision           map[string]uint64
	liveProposals             map[string]LiveAdmissionProposal
	generationProviders       map[string]*generationProvider
	generationGrants          map[string]generationGrant
	generationRouteSource     GenerationRouteSource
	sealKey                   []byte
	persistFault              func() error // host/test fault seam; never serialized or model-accessible
}

var idPattern = regexp.MustCompile(`^exp_[0-9a-f]{24}$`)

func nonce(prefix string) string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return prefix + hex.EncodeToString(b)
}
func NewManager(ctx context.Context, root string, notify func(capabilities.TaskContractV1), session ...ResearchSession) (*Manager, error) {
	path, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(path, 0700); err != nil {
		return nil, err
	}
	sealKey, err := loadOrCreateHostSealKey(path)
	if err != nil {
		return nil, err
	}
	m := &Manager{durableRevision: map[string]uint64{}, liveProposals: map[string]LiveAdmissionProposal{}, root: path, experiments: map[string]*Experiment{}, active: map[string]context.CancelFunc{}, researchActive: map[string]context.CancelFunc{}, batches: map[string]bool{}, notify: notify, sealKey: sealKey}
	if err = m.initializeToolchain(ctx); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !idPattern.MatchString(entry.Name()) {
			continue
		}
		p := filepath.Join(path, entry.Name(), "experiment.json")
		e, err := readExperimentState(p)
		if err != nil || e.ID != entry.Name() {
			m.loadErrors = append(m.loadErrors, entry.Name()+": invalid/missing state")
			continue
		}
		m.durableRevision[e.ID] = e.Revision
		interrupted := false
		if e.Research != nil {
			if e.Research.Generation != nil && e.Research.Generation.Status == "RUNNING" {
				e.Research.Generation.Status = "UNKNOWN_OUTCOME"
				interrupted = true
			}
			if e.Research.Status == "RUNNING" {
				e.Research.Status = "BLOCKED"
				e.Research.Error = "interrupted research; unknown provider/mutation outcomes, manual reconciliation only"
				interrupted = true
			}
			for i := range e.Research.Requests {
				if e.Research.Requests[i].Status == "PENDING" {
					e.Research.Requests[i].Status = "UNKNOWN_OUTCOME"
					interrupted = true
				}
			}
		}
		for i := range e.Trials {
			if e.Trials[i].Status == "RUNNING" {
				e.Trials[i].Status = "FINISHED"
				e.Trials[i].Outcome = UnknownOutcome
				e.Trials[i].Reason = "interrupted before durable managed-process outcome; no automatic replay"
				interrupted = true
			}
		}
		if interrupted {
			e.Status = "BLOCKED"
			e.Error = "UNKNOWN_OUTCOME: manual reconciliation required"
		}
		m.experiments[e.ID] = &e
		if interrupted {
			if err = m.persistLocked(&e); err != nil {
				return nil, err
			}
		}
	}
	if len(session) > 0 {
		m.researchSession = session[0]
	}
	return m, nil
}
func (m *Manager) LoadErrors() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.loadErrors...)
}
func clone(e *Experiment) Experiment {
	b, _ := json.Marshal(e)
	var out Experiment
	_ = json.Unmarshal(b, &out)
	return out
}

// Retry only the domain's atomic state write on transient Windows file-sharing
// errors. This never retries a provider request, tool effect or oracle process.
func (m *Manager) persistLocked(e *Experiment) error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		err = m.persistOnceLocked(e)
		if err == nil {
			return nil
		}
		var errno syscall.Errno
		if runtime.GOOS != "windows" || !errors.As(err, &errno) || (errno != 5 && errno != 32 && errno != 33) {
			return err
		}
		if attempt < 2 {
			time.Sleep(time.Duration(attempt+1) * 20 * time.Millisecond)
		}
	}
	return err
}

func (m *Manager) persistOnceLocked(e *Experiment) error {
	if m.persistFault != nil {
		if err := m.persistFault(); err != nil {
			return err
		}
	}
	unlock, err := m.lockStateRevision(e)
	if err != nil {
		return err
	}
	defer unlock()
	oldRevision, oldChecksum, oldSeal := e.Revision, e.Checksum, e.HostSeal
	committed := false
	defer func() {
		if !committed {
			e.Revision, e.Checksum, e.HostSeal = oldRevision, oldChecksum, oldSeal
		}
	}()
	e.Revision++
	e.Checksum = ""
	e.HostSeal = ""
	e.Checksum = capabilities.ExecutionDigest(*e)
	e.HostSeal = m.computeHostSeal(*e)
	b, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Join(m.root, e.ID)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".experiment-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = f.Chmod(0600); err != nil {
		return err
	}
	if _, err = f.Write(b); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, "experiment.json")); err != nil {
		return err
	}
	m.durableRevision[e.ID] = e.Revision
	committed = true
	return nil
}
func (m *Manager) emit(e Experiment) {
	if m.notify == nil || !capabilities.TaskContractEnabled() {
		return
	}
	status := "RUNNING"
	if e.Canceled {
		status = "CANCELED"
	} else if e.Archived {
		status = "SUCCEEDED"
	} else if e.Status == "BLOCKED" {
		status = "BLOCKED"
	} else if e.Status != "RUNNING" && len(e.Trials) > 0 {
		status = "VERIFYING"
	}
	v := capabilities.TaskContractV1{Version: "1", TaskID: e.ID, Origin: "experiment", Status: status, LegacyStatus: e.Status, Verification: "NOT_VERIFIED", CorrelationID: e.ID, ObservationRevision: e.Revision, ResultRef: filepath.Join(m.root, e.ID, "experiment.json"), Provenance: "host/controlled-experiment-v1"}
	m.notify(v)
}
func (m *Manager) GetExperiment(id string) (Experiment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.experiments[id]
	if e == nil {
		return Experiment{}, fmt.Errorf("experiment not found")
	}
	return clone(e), nil
}
func (m *Manager) ListExperiments() []Experiment {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Experiment{}
	for _, e := range m.experiments {
		out = append(out, clone(e))
	}
	return out
}
func (m *Manager) pinBaseline(ctx context.Context, e Experiment) (*agent.ReviewedBaseline, error) {
	b, err := agent.PinReviewedBaseline(ctx, e.Baseline.Root, e.Baseline.Commit)
	if err != nil {
		return nil, err
	}
	if b.Reference() != e.Baseline {
		return nil, fmt.Errorf("STALE_BASELINE")
	}
	return b, nil
}
func (m *Manager) PrepareVariants(ctx context.Context, id string) (Experiment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.experiments[id]
	if e != nil && e.Research != nil && generationMode(e.Research.Mode) {
		return Experiment{}, fmt.Errorf("GENERATION_DATA_ONLY_NO_MUTATION_AUTHORITY")
	}
	if m.closed || e == nil || e.Archived || e.Canceled {
		return Experiment{}, fmt.Errorf("experiment unavailable")
	}
	if len(e.Variants) == 3 {
		return clone(e), nil
	}
	b, err := m.pinBaseline(ctx, *e)
	if err != nil {
		return clone(e), fmt.Errorf("BLOCKED: %w", err)
	}
	for _, arm := range []string{"baseline", "A", "B"} {
		if armIndex(e, arm) >= 0 {
			continue
		}
		w, err := b.CreateWorktree(ctx, id+"-"+arm)
		if err != nil {
			return clone(e), err
		}
		manifest, err := sourceManifest(w.Root(), e.TargetFiles...)
		if err != nil {
			return clone(e), err
		}
		if manifest.Fingerprint != e.ParentSource.Fingerprint {
			return clone(e), fmt.Errorf("INITIAL_SOURCE_MISMATCH")
		}
		mode := DeterministicFixture
		if e.Research != nil && arm != "baseline" {
			mode = e.Research.Mode
		}
		e.Variants = append(e.Variants, Variant{ID: arm, Name: arm, Root: w.Root(), CandidateMode: mode, Initial: manifest, Source: manifest, Prepared: true})
		if err = m.persistLocked(e); err != nil {
			return clone(e), err
		}
	}
	e.Status = "PREPARED"
	if err = m.persistLocked(e); err != nil {
		return clone(e), err
	}
	return clone(e), nil
}
func armIndex(e *Experiment, id string) int {
	for i := range e.Variants {
		if e.Variants[i].ID == id {
			return i
		}
	}
	return -1
}

// Candidate edits use the existing prepared-operation boundary and operation WAL.
// Only exact declared source targets, never oracle/runtime/config.
func (m *Manager) ApplyChanges(ctx context.Context, id, arm, path, content string) (Experiment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.experiments[id]
	if e != nil && e.Research != nil && generationMode(e.Research.Mode) {
		return Experiment{}, fmt.Errorf("GENERATION_DATA_ONLY_NO_MUTATION_AUTHORITY")
	}
	if m.closed || e == nil || e.Archived || e.Canceled || m.active[id] != nil {
		return Experiment{}, fmt.Errorf("experiment unavailable")
	}
	idx := armIndex(e, arm)
	if idx < 0 || arm == "baseline" {
		return clone(e), fmt.Errorf("candidate arm required")
	}
	for _, trial := range e.Trials {
		if trial.Arm == arm {
			return clone(e), fmt.Errorf("source is pinned after first trial")
		}
	}
	declared := false
	for _, target := range e.TargetFiles {
		if path == target {
			declared = true
		}
	}
	if !declared || len(content) > 64<<10 || regexp.MustCompile(`(?m)^\s*//go:embed`).MatchString(content) {
		e.Variants[idx].InvalidReason = "candidate edit outside declared source policy"
		_ = m.persistLocked(e)
		return clone(e), fmt.Errorf("CANDIDATE_POLICY_REJECTED")
	}
	b, err := m.pinBaseline(ctx, *e)
	if err != nil {
		return clone(e), err
	}
	w, err := b.OpenWorktree(ctx, e.Variants[idx].Root)
	if err != nil {
		return clone(e), err
	}
	cm := capabilities.NewManager()
	fsTool.RegisterFSTools(cm, w.Root())
	rt := agent.NewAgentRuntime(nil, cm, checkpoint.NewManager(w.Root()), nil)
	cfg := rt.GetConfig()
	cfg.WorkspaceRoot = w.Root()
	cfg.SessionDir = filepath.Join(m.root, id, "operations")
	rt.SetConfig(cfg)
	rt.SetPermissionMode("full")
	session := id + "-" + arm
	ctx = agent.WithActionScope(agent.WithRequestID(ctx, session+"-candidate"), agent.NewActionScope("host/controlled-fixture", []agent.EffectKind{agent.EffectRead, agent.EffectFileWrite}, e.TargetFiles, w.Root()))
	ctx = capabilities.WithExecutionProfile(ctx, id, "experiment_candidate")
	if _, err = cm.ExecuteUserAction(ctx, "read_file", map[string]any{"path": path}); err != nil {
		return clone(e), err
	}
	p, err := rt.PrepareOperation(ctx, session, agent.ToolCall{ID: "candidate", Name: "write_file", Arguments: map[string]any{"path": path, "content": content}}, cm)
	if err != nil {
		return clone(e), err
	}
	call, executed, err := rt.ExecutePrepared(ctx, p)
	if err != nil || !executed {
		return clone(e), fmt.Errorf("candidate not committed: %v result=%s", err, call.Result)
	}
	if call.Receipt != nil {
		e.MutationReceipts = append(e.MutationReceipts, *call.Receipt)
	}
	e.Variants[idx].Source, err = sourceManifest(w.Root(), e.TargetFiles...)
	if err != nil {
		return clone(e), err
	}
	e.Variants[idx].Diff, err = w.Diff(ctx)
	if err != nil {
		return clone(e), err
	}
	e.Variants[idx].Changed = true
	if err = m.persistLocked(e); err != nil {
		return clone(e), err
	}
	return clone(e), nil
}
func (m *Manager) CancelExperiment(id string) error {
	m.mu.Lock()
	e := m.experiments[id]
	if e == nil {
		m.mu.Unlock()
		return fmt.Errorf("experiment not found")
	}
	e.Canceled = true
	e.Status = "CANCELED"
	cancel := m.active[id]
	researchCancel := m.researchActive[id]
	err := m.persistLocked(e)
	snapshot := clone(e)
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if researchCancel != nil {
		researchCancel()
	}
	m.emit(snapshot)
	return err
}
func (m *Manager) ReviewExperiment(id, note string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.experiments[id]
	if e == nil || m.active[id] != nil || m.researchActive[id] != nil || m.batches[id] || len(note) > 4096 {
		return fmt.Errorf("review unavailable")
	}
	e.Reviewed = true
	e.ReviewNote = note
	if e.Status != "BLOCKED" && !e.Canceled && !e.Archived {
		e.Status = "REVIEWED"
	}
	return m.persistLocked(e)
}
func (m *Manager) ArchiveExperiment(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.experiments[id]
	if e == nil || m.active[id] != nil || m.researchActive[id] != nil || m.batches[id] {
		return fmt.Errorf("archive unavailable")
	}
	e.Archived = true
	e.Status = "ARCHIVED"
	return m.persistLocked(e)
}
func (m *Manager) Close(ctx context.Context) error {
	m.mu.Lock()
	m.closed = true
	for _, p := range m.generationProviders {
		if p.fixture != nil {
			p.fixture.Close()
		}
	}
	cancels := []context.CancelFunc{}
	for _, cancel := range m.active {
		cancels = append(cancels, cancel)
	}
	for _, cancel := range m.researchActive {
		cancels = append(cancels, cancel)
	}
	m.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
