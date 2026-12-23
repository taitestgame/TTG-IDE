package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"
)

var ptyControlSequence = regexp.MustCompile("\x1b(?:\\[[0-?]*[ -/]*[@-~]|\\][^\x07\x1b]*(?:\x07|\x1b\\\\))")

// The existing task manager owns the wait function and its output sink.
func startManagedPTY(ctx context.Context, directory string, output io.Writer) (*UserPTY, func() (int, error), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	pty, err := startAgentPTY(directory)
	if err != nil {
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, pty.Close)
	wait := func() (int, error) {
		defer stop()
		ticker := time.NewTicker(40 * time.Millisecond)
		defer ticker.Stop()
		for {
			result := pty.Read()
			if result.Dropped {
				_, _ = io.WriteString(output, "\n[Some PTY output was dropped.]\n")
			}
			_, _ = output.Write(ptyControlSequence.ReplaceAll(result.Data, nil))
			if result.Finished {
				code := int(result.ExitCode)
				if ctx.Err() != nil {
					return code, ctx.Err()
				}
				if result.Error != "" {
					return code, errors.New(result.Error)
				}
				if code != 0 {
					return code, fmt.Errorf("PowerShell exited with code %d", code)
				}
				return code, nil
			}
			select {
			case <-ticker.C:
			case <-pty.Done():
			}
		}
	}
	return pty, wait, nil
}
