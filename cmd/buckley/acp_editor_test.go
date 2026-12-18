package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"m31labs.dev/buckley/pkg/acp"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestACPEditor_RegistryNegotiationAndCleanup(t *testing.T) {
	cwd := t.TempDir()
	canonical, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	agent := acp.NewAgent("test", "1", acp.AgentHandlers{})
	peer := acpTestEditor(t, agent)
	caps := &acp.ClientCapabilities{FS: acp.FileSystemCapability{ReadTextFile: true, WriteTextFile: true}, Terminal: true}
	callEditorRPC(t, peer, "initialize", acp.InitializeParams{ClientCapabilities: caps}, &acp.InitializeResult{})
	var session acp.NewSessionResult
	callEditorRPC(t, peer, "session/new", acp.NewSessionParams{Cwd: canonical}, &session)
	registry := tool.NewRegistry()
	t.Cleanup(func() { _ = registry.Close() })
	registry.SetWorkDir(canonical)
	configureACPEditor(registry, agent, session.SessionID)
	respond := func(method string, reply any) {
		t.Helper()
		msg := readEditorRPC(t, peer)
		if msg.Method != method {
			t.Fatalf("method=%q, want %q", msg.Method, method)
		}
		var p struct {
			SessionID, Path, Content, Cwd, TerminalID, Command string
			Args                                               []string
			OutputByteLimit                                    int
		}
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			t.Fatal(err)
		}
		if p.SessionID != session.SessionID {
			t.Fatalf("wrong session in %s", msg.Params)
		}
		switch method {
		case "fs/read_text_file", "fs/write_text_file":
			if p.Path != filepath.Join(canonical, "buffer.txt") || (method == "fs/write_text_file" && p.Content != "replace") {
				t.Fatalf("request: %s", msg.Params)
			}
		case "terminal/create":
			if p.Cwd != canonical || p.Command != "bash" || len(p.Args) != 2 || p.Args[1] != "echo hello" || p.OutputByteLimit <= 0 {
				t.Fatalf("request: %s", msg.Params)
			}
		default:
			if p.TerminalID != "term" {
				t.Fatalf("request: %s", msg.Params)
			}
		}
		if err := peer.SendResponse(msg.ID, reply); err != nil {
			t.Fatal(err)
		}
	}
	execute := func(name string, params map[string]any) <-chan *builtin.Result {
		t.Helper()
		done := make(chan *builtin.Result, 1)
		go func() {
			result, err := executeACPToolCall(t.Context(), registry, name, params, "call")
			if err != nil {
				result = &builtin.Result{Error: err.Error()}
			}
			done <- result
		}()
		return done
	}
	for _, path := range []string{".env", "../outside.txt"} {
		if result := <-execute("read_file", map[string]any{"path": path}); result.Success {
			t.Fatalf("read allowed for %q", path)
		}
	}
	read := execute("read_file", map[string]any{"path": "buffer.txt", "start_line": 2})
	respond("fs/read_text_file", map[string]any{"content": "unsaved\neditor"})
	if result := <-read; !result.Success || result.DisplayData["content"] != "editor" {
		t.Fatalf("read: %+v", result)
	}
	write := execute("write_file", map[string]any{"path": "buffer.txt", "content": "replace"})
	respond("fs/write_text_file", struct{}{})
	if result := <-write; !result.Success {
		t.Fatalf("write: %+v", result)
	}
	if _, err := os.Stat(filepath.Join(canonical, "buffer.txt")); !os.IsNotExist(err) {
		t.Fatalf("editor write also touched disk: %v", err)
	}
	run := execute("run_shell", map[string]any{"command": "echo hello"})
	respond("terminal/create", map[string]any{"terminalId": "term"})
	respond("terminal/wait_for_exit", map[string]any{"exitCode": 0})
	respond("terminal/output", map[string]any{"output": "from editor\n"})
	respond("terminal/release", struct{}{})
	if result := <-run; !result.Success || result.Data["stdout"] != "from editor" {
		t.Fatalf("run: %+v", result)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan error, 1)
	go func() {
		_, _, err := agent.RunTerminal(ctx, session.SessionID, "bash", []string{"-lc", "echo hello"})
		stopped <- err
	}()
	respond("terminal/create", map[string]any{"terminalId": "term"})
	if msg := readEditorRPC(t, peer); msg.Method != "terminal/wait_for_exit" {
		t.Fatalf("wait: %s", msg.Method)
	}
	cancel()
	respond("terminal/kill", struct{}{})
	respond("terminal/release", struct{}{})
	if err := <-stopped; err == nil {
		t.Fatal("missing cancellation")
	}
	callEditorRPC(t, peer, "initialize", acp.InitializeParams{}, &acp.InitializeResult{})
	if _, err := agent.ReadTextFile(t.Context(), session.SessionID, "buffer.txt"); err == nil {
		t.Fatal("read allowed without capability")
	}
}
