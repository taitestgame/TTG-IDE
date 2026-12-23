//go:build !windows

package terminal

import "errors"

func StartUserPTY(string, int, int) (*UserPTY, error) {
	return nil, errors.New("interactive PTY is only available on Windows")
}

func startAgentPTY(directory string) (*UserPTY, error) {
	return StartUserPTY(directory, 120, 32)
}
