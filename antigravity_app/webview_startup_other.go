//go:build !windows

package main

import (
	"fmt"
	"os"
)

func selectWebviewBrowserPath(string) (string, error) { return "", nil }

func reportWebviewStartupError(err error) { fmt.Fprintln(os.Stderr, err) }
