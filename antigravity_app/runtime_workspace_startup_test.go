package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInitialWorkspaceUsesWritableUserStorage(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("TTG_ASSISTANT_WORKSPACE", "")
	launcher := t.TempDir()
	t.Chdir(launcher)
	got := getInitialWorkspace()
	config, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(config, "TaitestgameIDE", "Workspace")
	if got != want {
		t.Fatalf("initial workspace = %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(launcher, ".ttgide")); !os.IsNotExist(err) {
		t.Fatalf("launcher directory must not contain IDE data: %v", err)
	}
	chosen := t.TempDir()
	t.Setenv("TTG_ASSISTANT_WORKSPACE", chosen)
	if got := getInitialWorkspace(); got != chosen {
		t.Fatalf("explicit workspace did not take precedence: %q", got)
	}
	if err := os.WriteFile(filepath.Join(chosen, ".ttgide"), []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := getInitialWorkspace(); got != want {
		t.Fatalf("invalid explicit workspace did not fall back: %q", got)
	}
}
