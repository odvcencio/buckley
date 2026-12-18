package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	clientRequestTimeout = 30 * time.Second
	maxTerminalOutput    = 1 << 20
)

// ClientCapabilities returns the editor features negotiated at initialize.
func (a *Agent) ClientCapabilities() ClientCapabilities {
	a.sessionsMu.RLock()
	defer a.sessionsMu.RUnlock()
	return a.clientCapabilities
}

func (a *Agent) clientSession(id string) (string, ClientCapabilities, error) {
	a.sessionsMu.RLock()
	defer a.sessionsMu.RUnlock()
	s := a.sessions[id]
	if s == nil || s.WorkingDirectory == "" {
		return "", ClientCapabilities{}, errors.New("unknown editor workspace")
	}
	return s.WorkingDirectory, a.clientCapabilities, nil
}

// Serve is the sole reader for both directions of the JSON-RPC connection.
func (a *Agent) requestEditor(ctx context.Context, method string, params, out any, timeout time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	resp, err := a.transport.SendRequest(ctx, method, params, timeout)
	if err != nil {
		return err
	}
	if resp.Error != nil {
		return fmt.Errorf("editor rejected %s (code %d)", method, resp.Error.Code)
	}
	if out == nil {
		return nil
	}
	if err := resp.decodeResult(out); err != nil {
		return fmt.Errorf("decode %s result: %w", method, err)
	}
	return nil
}

func (r *Response) decodeResult(out any) error {
	if raw, ok := r.Result.(json.RawMessage); ok && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	data, err := json.Marshal(r.Result)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

type textFileRequest struct {
	SessionID string  `json:"sessionId"`
	Path      string  `json:"path"`
	Content   *string `json:"content,omitempty"`
}

// ReadTextFile reads the editor buffer, including any unsaved changes.
func (a *Agent) ReadTextFile(ctx context.Context, id, path string) (string, error) {
	cwd, caps, err := a.clientSession(id)
	if err != nil {
		return "", err
	}
	if !caps.FS.ReadTextFile {
		return "", errors.New("editor does not support fs/read_text_file")
	}
	abs, err := ConfineWorkspacePath(cwd, path)
	if err != nil {
		return "", err
	}
	var result struct {
		Content *string `json:"content"`
	}
	if err := a.requestEditor(ctx, "fs/read_text_file", textFileRequest{SessionID: id, Path: abs}, &result, clientRequestTimeout); err != nil {
		return "", err
	}
	if result.Content == nil {
		return "", errors.New("editor omitted file content")
	}
	return *result.Content, nil
}

// WriteTextFile asks the editor to replace the whole buffer.
func (a *Agent) WriteTextFile(ctx context.Context, id, path, content string) error {
	cwd, caps, err := a.clientSession(id)
	if err != nil {
		return err
	}
	if !caps.FS.WriteTextFile {
		return errors.New("editor does not support fs/write_text_file")
	}
	abs, err := ConfineWorkspacePath(cwd, path)
	if err != nil {
		return err
	}
	return a.requestEditor(ctx, "fs/write_text_file", textFileRequest{SessionID: id, Path: abs, Content: &content}, nil, clientRequestTimeout)
}

type TerminalOutput struct {
	Output    string `json:"output"`
	Truncated bool   `json:"truncated"`
}

type terminalRequest struct {
	SessionID  string `json:"sessionId"`
	TerminalID string `json:"terminalId"`
}

// RunTerminal runs one non-interactive command in the editor. The terminal
// output is fetched after exit so it includes the final bytes of the command.
func (a *Agent) RunTerminal(ctx context.Context, id, command string, args []string) (out TerminalOutput, code int, err error) {
	cwd, caps, err := a.clientSession(id)
	if err != nil {
		return out, -1, err
	}
	if !caps.Terminal {
		return out, -1, errors.New("editor does not support terminals")
	}
	var created struct {
		TerminalID string `json:"terminalId"`
	}
	params := struct {
		SessionID       string   `json:"sessionId"`
		Command         string   `json:"command"`
		Args            []string `json:"args,omitempty"`
		Cwd             string   `json:"cwd"`
		OutputByteLimit int      `json:"outputByteLimit"`
	}{id, command, args, cwd, maxTerminalOutput}
	if err := a.requestEditor(ctx, "terminal/create", params, &created, clientRequestTimeout); err != nil {
		return out, -1, err
	}
	if created.TerminalID == "" {
		return out, -1, errors.New("editor omitted terminal ID")
	}
	terminal := terminalRequest{id, created.TerminalID}
	exited := false
	defer func() {
		cleanup := context.WithoutCancel(ctx)
		if !exited {
			_ = a.requestEditor(cleanup, "terminal/kill", terminal, nil, 2*time.Second)
		}
		if releaseErr := a.requestEditor(cleanup, "terminal/release", terminal, nil, 2*time.Second); err == nil && releaseErr != nil {
			err = releaseErr
			code = -1
		}
	}()
	var status struct {
		ExitCode *int   `json:"exitCode"`
		Signal   string `json:"signal"`
	}
	if err := a.requestEditor(ctx, "terminal/wait_for_exit", terminal, &status, 10*time.Minute); err != nil {
		return out, -1, err
	}
	exited = true
	if err := a.requestEditor(ctx, "terminal/output", terminal, &out, clientRequestTimeout); err != nil {
		return out, -1, err
	}
	if len(out.Output) > maxTerminalOutput {
		out.Output = out.Output[:maxTerminalOutput]
		out.Truncated = true
	}
	if status.ExitCode == nil || status.Signal != "" {
		return out, -1, errors.New("terminal exited without a normal exit code")
	}
	return out, *status.ExitCode, nil
}

// ConfineWorkspacePath resolves path (relative paths against root)
// and rejects it unless the resolved location stays inside root.
// Existing components are resolved with filepath.EvalSymlinks one
// component at a time -- so a symlink inside the workspace pointing
// outside, a ".." that climbs out, or an absolute path elsewhere are
// all rejected -- while not-yet-existing trailing components (the
// common write-to-a-new-file case) are appended lexically under the
// resolved existing parent.
func ConfineWorkspacePath(root, path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("acp file path is empty")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve workspace root: %w", err)
	}
	resolvedRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", fmt.Errorf("resolve workspace root: %w", err)
	}

	// Walk components from the filesystem root (absolute path) or the
	// resolved workspace root (relative path), resolving each existing
	// component as we go. Handling ".." against the already-resolved
	// prefix gives correct OS semantics through symlinks, unlike a
	// lexical Clean of the whole path first.
	cur := resolvedRoot
	candidate := path
	if filepath.IsAbs(candidate) {
		cur = string(filepath.Separator)
	}
	for _, comp := range strings.Split(candidate, string(filepath.Separator)) {
		switch comp {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, comp)
		if _, err := os.Lstat(next); err == nil {
			resolved, err := filepath.EvalSymlinks(next)
			if err != nil {
				return "", fmt.Errorf("resolve path %q: %w", path, err)
			}
			cur = resolved
		} else if os.IsNotExist(err) {
			cur = next
		} else {
			return "", fmt.Errorf("resolve workspace path: %w", err)
		}
	}

	rel, err := filepath.Rel(resolvedRoot, cur)
	if err != nil {
		return "", fmt.Errorf("path %q escapes workspace root %q", path, root)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes workspace root %q", path, root)
	}
	return cur, nil
}
