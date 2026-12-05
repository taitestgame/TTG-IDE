//go:build !windows

package terminal

import (
	"context"
	"errors"
	"time"
)

func runToolchainVersions(context.Context, string, string, []string, time.Duration, func()) (string, error) {
	return "", errors.New("isolated toolchain version queries require Windows")
}
