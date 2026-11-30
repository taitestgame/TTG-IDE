package agent

import (
	"fmt"
	"os"
	"path/filepath"
)

// Keep the lock inode: unlinking it would let another process lock a different file.
// The OS releases the byte-range lock automatically on process exit.
func lockOperationLedger(root, sessionDir, sessionID string) (func(), error) {
	path := executedOpsLedgerPath(root, sessionDir, sessionID)
	if path == "" {
		return nil, fmt.Errorf("missing operation journal identity")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = lockOperationFile(f); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("operation journal busy or lock unavailable: %w", err)
	}
	return func() { _ = f.Close() }, nil
}
