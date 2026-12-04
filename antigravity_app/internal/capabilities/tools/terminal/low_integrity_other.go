//go:build !windows

package terminal

import (
	"context"
	"fmt"
	"io"
	"os/exec"
)

// SetForceTerminalIsolationFailureForTest is a test hook mirroring the Windows signature.
func SetForceTerminalIsolationFailureForTest(_ string) {}

func startNodeTestSandbox(_, _ context.Context, _ *exec.Cmd, _ io.Writer, _ string) (io.WriteCloser, func() (int, error), func(), error) {
	return nil, nil, nil, fmt.Errorf("Windows AppContainer is unavailable")
}

func startReadOnlyProjectProcess(
	_ context.Context,
	_ *exec.Cmd,
	_ io.Writer,
	_, _ string,
	_ ...string,
) (io.WriteCloser, func() (int, error), func(), error) {
	return nil, nil, nil, fmt.Errorf("TERMINAL_ISOLATION_UNSUPPORTED: OS-level read-only process boundary is unavailable on non-Windows hosts")
}
