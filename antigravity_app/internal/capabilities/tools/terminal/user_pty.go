package terminal

import (
	"errors"
	"sync"
)

const userPTYOutputLimit = 512 * 1024

// UserPTY belongs to the interactive desktop terminal, outside the model tool registry.
type UserPTY struct {
	pid      int
	mu       sync.Mutex
	output   []byte
	dropped  bool
	finished bool
	exitCode uint32
	readErr  string
	input    chan string
	stop     func()
	resize   func(int, int) error
	done     chan struct{}
}

type UserPTYOutput struct {
	Data     []byte `json:"data"`
	Dropped  bool   `json:"dropped"`
	Finished bool   `json:"finished"`
	ExitCode uint32 `json:"exitCode"`
	Error    string `json:"error,omitempty"`
}

func (p *UserPTY) appendOutput(data []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.output)+len(data) > userPTYOutputLimit {
		p.output = p.output[:0]
		p.dropped = true
	}
	p.output = append(p.output, data...)
}

func (p *UserPTY) Read() UserPTYOutput {
	p.mu.Lock()
	defer p.mu.Unlock()
	result := UserPTYOutput{p.output, p.dropped, p.finished, p.exitCode, p.readErr}
	p.output = nil
	p.dropped = false
	return result
}

func (p *UserPTY) Write(input string) error {
	if len(input) > 64*1024 {
		return errors.New("terminal input is too large")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finished {
		return errors.New("terminal has exited")
	}
	select {
	case p.input <- input:
		return nil
	default:
		return errors.New("terminal input queue is full")
	}
}

func (p *UserPTY) Resize(cols, rows int) error {
	return p.resize(cols, rows)
}

func (p *UserPTY) Close() {
	p.stop()
}

func (p *UserPTY) Done() <-chan struct{} {
	return p.done
}
