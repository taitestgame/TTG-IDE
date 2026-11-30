package agent

import (
	"os"
	"testing"
)

func TestGoCodeKernelHelperProcess(t *testing.T) {
	if os.Getenv("TTGIDE_TEST_GO_CODE_KERNEL") != "1" {
		return
	}
	os.Exit(RunGoCodeKernelChild())
}
