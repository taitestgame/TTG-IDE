package main

import (
	"context"
	"errors"
	"ttgide/internal/agent"
)

type EditorBufferReply struct {
	Buffer   agent.EditorBuffer  `json:"buffer"`
	Conflict *agent.FileConflict `json:"conflict,omitempty"`
	Error    string              `json:"error,omitempty"`
}

func bufferReply(b agent.EditorBuffer, err error) EditorBufferReply {
	r := EditorBufferReply{Buffer: b}
	if err != nil {
		if !errors.As(err, &r.Conflict) {
			r.Error = err.Error()
		}
	}
	return r
}
func (a *App) editorStore() *agent.EditorBuffers {
	a.editorBuffersMu.Lock()
	defer a.editorBuffersMu.Unlock()
	if a.editorBuffers == nil {
		a.editorBuffers = agent.NewEditorBuffers()
	}
	return a.editorBuffers
}
func (a *App) OpenEditorBuffer(path string) EditorBufferReply {
	if binaryEditorPath(path) {
		return EditorBufferReply{Error: "binary file is not editable text"}
	}
	b, err := a.editorStore().Open(a.workspaceRoot, path)
	if err == nil && !b.Dirty {
		var decodeErr error
		b.Content, decodeErr = editorText([]byte(b.Content))
		if decodeErr != nil {
			_ = a.editorStore().Close(b.Token)
			err = decodeErr
		}
	}
	return bufferReply(b, err)
}
func (a *App) UpdateEditorBuffer(token, content string) EditorBufferReply {
	return bufferReply(agent.EditorBuffer{}, a.editorStore().Update(token, content))
}
func (a *App) CloseEditorBuffer(token string) EditorBufferReply {
	return bufferReply(agent.EditorBuffer{}, a.editorStore().Close(token))
}
func (a *App) ResolveEditorBuffer(token, version, decision string) EditorBufferReply {
	b, err := a.editorStore().Resolve(token, version, decision)
	if err == nil && !b.Dirty {
		b.Content, err = editorText([]byte(b.Content))
	}
	return bufferReply(b, err)
}
func (a *App) SaveEditorBuffer(token, version, content string) EditorBufferReply {
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	b, err := a.editorStore().Save(ctx, token, version, content, func(ctx context.Context, path, content string) error {
		_, err := a.capManager.ExecuteUserAction(ctx, "write_file", map[string]any{"path": path, "content": content, "Overwrite": true})
		return err
	})
	return bufferReply(b, err)
}
