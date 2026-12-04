//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWebviewStartupSelectsOnlyUsableRuntime(t *testing.T) {
	root := t.TempDir()
	app := filepath.Join(root, "TTG IDE.exe")
	fixed := filepath.Join(root, "WebView2")
	machine := filepath.Join(root, "MachineRuntime", "153.0.4234.32")
	user := filepath.Join(root, "UserRuntime", "153.0.4234.32")
	version := func(string) (string, error) { return "153.0.4234.32", nil }

	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runtimeFiles := func(folder string, includeEXE bool) {
		t.Helper()
		dll, err := webviewClientDLL(folder)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(dll), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(binary, dll); err != nil {
			t.Fatal(err)
		}
		if includeEXE {
			if err := os.Link(binary, filepath.Join(folder, "msedgewebview2.exe")); err != nil {
				t.Fatal(err)
			}
		}
	}
	assertSelection := func(registered []string, want string, wantError bool) {
		t.Helper()
		got, err := chooseWebviewRuntime(app, registered, version)
		if got != want || (err != nil) != wantError {
			t.Fatalf("chooseWebviewRuntime(%v) = %q, %v; want %q, error=%v", registered, got, err, want, wantError)
		}
	}

	assertSelection(nil, "", true)
	assertSelection([]string{machine}, "", true)

	runtimeFiles(fixed, true)
	assertSelection(nil, fixed, false)
	assertSelection([]string{machine}, fixed, false)

	runtimeFiles(user, true)
	assertSelection([]string{machine, user}, "", false)

	runtimeFiles(machine, false)
	assertSelection([]string{machine, user}, fixed, false)
}

func TestWebviewStartupRejectsNonExecutableRuntimeFile(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "msedgewebview2.exe"), []byte("bad executable"), 0600); err != nil {
		t.Fatal(err)
	}
	called := false
	version := func(string) (string, error) { called = true; return "153.0.4234.32", nil }
	if err := validateWebviewRuntime(root, version); err == nil || called {
		t.Fatalf("invalid runtime reached version loader: %v, called=%v", err, called)
	}
}
