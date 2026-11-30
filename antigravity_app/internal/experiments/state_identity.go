package experiments

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"ttgide/internal/capabilities"
)

// Domain state is evidence, not authority. Limit reads and reject unknown schema
// fields, truncated/trailing JSON and checksum mismatches before any recovery.
func readExperimentState(path string) (Experiment, error) {
	f, err := os.Open(path)
	if err != nil {
		return Experiment{}, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, (8<<20)+1))
	if err != nil || len(b) > 8<<20 {
		return Experiment{}, fmt.Errorf("invalid bounded experiment state: %v", err)
	}
	var e Experiment
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err = d.Decode(&e); err != nil {
		return e, err
	}
	if err = d.Decode(new(any)); err != io.EOF {
		return e, fmt.Errorf("trailing state data")
	}
	hash := e.Checksum
	seal := e.HostSeal
	e.Checksum = ""
	e.HostSeal = ""
	if e.Version != 1 || !idPattern.MatchString(e.ID) || hash == "" || capabilities.ExecutionDigest(e) != hash {
		return e, fmt.Errorf("invalid state identity/checksum")
	}
	e.Checksum = hash
	e.HostSeal = seal
	return e, nil
}

// Short cooperative OS lock + durable revision comparison prevents a reopened
// manager overwriting a newer writer. Never held during model/tool/oracle work.
func (m *Manager) lockStateRevision(e *Experiment) (func(), error) {
	dir := filepath.Join(m.root, e.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	unlock, err := capabilities.LockWorkspaceExecution(dir)
	if err != nil {
		return nil, err
	}
	disk, err := readExperimentState(filepath.Join(dir, "experiment.json"))
	expected := m.durableRevision[e.ID]
	if (os.IsNotExist(err) && expected == 0) || (err == nil && disk.ID == e.ID && disk.Revision == expected) {
		return unlock, nil
	}
	unlock()
	return nil, fmt.Errorf("STATE_REVISION_CONFLICT: expected=%d; reopen/reconcile, no effect replay", expected)
}
