package main

import (
	"os"
	"testing"

	"ttgide/internal/agent"
)

func TestGoCodeKernelHelperProcess(t *testing.T) {
	if os.Getenv("TTGIDE_TEST_GO_CODE_KERNEL") != "1" {
		return
	}
	os.Exit(agent.RunGoCodeKernelChild())
}
