package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	termTool "ttgide/internal/capabilities/tools/terminal"
)

const maxUserTerminals = 8

// OpenUserTerminal is the explicit desktop user action, separate from AI tool execution.
func (a *App) OpenUserTerminal(workspace string, cols, rows int) (string, error) {
	a.impactWorkspaceMu.RLock()
	defer a.impactWorkspaceMu.RUnlock()
	if a.ideQuitting.Load() || !sameWorkspace(workspace, a.workspaceRoot) {
		return "", errors.New("workspace changed before the terminal could open")
	}
	a.userTerminalMu.Lock()
	defer a.userTerminalMu.Unlock()
	if len(a.userTerminals) >= maxUserTerminals {
		return "", fmt.Errorf("close another interactive terminal first (limit: %d)", maxUserTerminals)
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	pty, err := termTool.StartUserPTY(a.workspaceRoot, cols, rows)
	if err != nil {
		return "", err
	}
	id := hex.EncodeToString(nonce[:])
	if a.userTerminals == nil {
		a.userTerminals = make(map[string]*termTool.UserPTY)
	}
	a.userTerminals[id] = pty
	return id, nil
}

func (a *App) findUserTerminal(id string) (*termTool.UserPTY, error) {
	a.userTerminalMu.Lock()
	defer a.userTerminalMu.Unlock()
	pty, exists := a.userTerminals[id]
	if !exists {
		return nil, errors.New("interactive terminal is closed")
	}
	return pty, nil
}

func (a *App) ReadUserTerminal(id string) (termTool.UserPTYOutput, error) {
	pty, err := a.findUserTerminal(id)
	if err != nil {
		return termTool.UserPTYOutput{}, err
	}
	return pty.Read(), nil
}

func (a *App) WriteUserTerminal(id, data string) error {
	pty, err := a.findUserTerminal(id)
	if err != nil {
		return err
	}
	return pty.Write(data)
}

func (a *App) ResizeUserTerminal(id string, cols, rows int) error {
	pty, err := a.findUserTerminal(id)
	if err != nil {
		return err
	}
	return pty.Resize(cols, rows)
}

func (a *App) CloseUserTerminal(id string) error {
	if id == "" {
		return errors.New("terminal ID is required")
	}
	return a.closeUserTerminal(id)
}

func (a *App) closeUserTerminal(id string) error {
	a.userTerminalMu.Lock()
	closing := make(map[string]*termTool.UserPTY)
	for terminalID, pty := range a.userTerminals {
		if id == "" || terminalID == id {
			closing[terminalID] = pty
		}
	}
	a.userTerminalMu.Unlock()
	for _, pty := range closing {
		go pty.Close()
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for terminalID, pty := range closing {
		select {
		case <-pty.Done():
			a.userTerminalMu.Lock()
			delete(a.userTerminals, terminalID)
			a.userTerminalMu.Unlock()
		case <-timer.C:
			return errors.New("interactive terminal shutdown timed out")
		}
	}
	return nil
}
