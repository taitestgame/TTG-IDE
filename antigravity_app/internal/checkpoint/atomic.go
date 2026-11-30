package checkpoint

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func hashBytes(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func validCheckpointID(id string) bool {
	return id != "" && !strings.ContainsAny(id, "/\\:") && id != "." && id != ".."
}
func atomicCheckpointWrite(path string, b []byte, mode os.FileMode, check func() error) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".ttg-checkpoint-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = f.Chmod(mode); err != nil {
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
	if check != nil {
		if err = check(); err != nil {
			return err
		}
	}
	return os.Rename(f.Name(), path)
}
