package experiments

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// Fork only a never-dispatched research experiment. Both transports retain the
// exact baseline, common oracle, environment and budgets, with separate new
// worktrees/request histories. No candidate/measurement state is overwritten.
func (m *Manager) ForkResearchTransport(ctx context.Context, id, transport string) (Experiment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.experiments[id]
	if m.closed || e == nil || e.Research == nil || e.Research.Mode != ScriptedModel || e.Research.Status != "CREATED" || len(e.Trials) != 0 || len(e.Variants) != 0 || len(e.Research.Requests) != 0 || (transport != "text" && transport != "native") {
		return Experiment{}, fmt.Errorf("transport comparison requires pristine scripted research")
	}
	if err := m.verifyParent(ctx, *e); err != nil {
		return clone(e), err
	}
	fork := clone(e)
	fork.ID = nonce("exp_")
	fork.Revision = 0
	fork.Checksum = ""
	fork.Research.Transport = transport
	dir := filepath.Join(m.root, fork.ID, "oracle")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return Experiment{}, err
	}
	if err := m.verifyOracleFiles(*e, filepath.Join(m.root, e.ID, "oracle")); err != nil {
		return Experiment{}, err
	}
	for file := range fork.Oracle.HarnessHashes {
		b, err := os.ReadFile(filepath.Join(m.root, e.ID, "oracle", file))
		if err != nil {
			return Experiment{}, err
		}
		if err = os.WriteFile(filepath.Join(dir, file), b, 0600); err != nil {
			return Experiment{}, err
		}
	}
	m.experiments[fork.ID] = &fork
	if err := m.persistLocked(&fork); err != nil {
		return clone(&fork), err
	}
	return clone(&fork), nil
}
