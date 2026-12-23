package terminal

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPythonDiscovery(t *testing.T) {
	dir := t.TempDir()
	for _, preferred := range []string{"python", "python3"} {
		for _, only := range []string{"python", "python3", "both", "none"} {
			name, err := pythonCommand(preferred, func(n string) (string, error) {
				if n == only || only == "both" {
					return filepath.Join(dir, n), nil
				}
				return "", os.ErrNotExist
			})
			if only == "none" {
				if err == nil {
					t.Fatal("accepted absent runtime")
				}
				continue
			}
			want := only
			if only == "both" {
				want = preferred
			}
			if err != nil || name != want {
				t.Fatalf("%s %s: %s %v", preferred, only, name, err)
			}
		}
	}
}
