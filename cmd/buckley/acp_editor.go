package main

import (
	"context"
	"io"

	"m31labs.dev/buckley/pkg/acp"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

// Bind I/O inside the existing tools. Permission prompts, registry approval,
// path checks, sandbox validation and container selection still precede I/O.
func configureACPEditor(registry *tool.Registry, agent *acp.Agent, sessionID string) {
	caps := agent.ClientCapabilities()
	if raw, ok := registry.Get("read_file"); ok && caps.FS.ReadTextFile {
		if reader, ok := raw.(*builtin.ReadFileTool); ok {
			reader.SetEditorRead(func(ctx context.Context, path string) (string, error) {
				return agent.ReadTextFile(ctx, sessionID, path)
			})
		}
	}
	if raw, ok := registry.Get("write_file"); ok && caps.FS.WriteTextFile {
		if writer, ok := raw.(*builtin.WriteFileTool); ok {
			writer.SetEditorWrite(func(ctx context.Context, path, content string) error {
				return agent.WriteTextFile(ctx, sessionID, path, content)
			})
		}
	}
	if raw, ok := registry.Get("run_shell"); ok && caps.Terminal {
		if shell, ok := raw.(*builtin.ShellCommandTool); ok {
			shell.SetCommandExecutor(func(ctx context.Context, cmd, _ string, _ []string, stdout, stderr io.Writer) (int, error) {
				out, code, err := agent.RunTerminal(ctx, sessionID, "bash", []string{"-lc", cmd})
				if _, writeErr := io.WriteString(stdout, out.Output); writeErr != nil {
					return -1, writeErr
				}
				if out.Truncated {
					_, _ = io.WriteString(stderr, "editor truncated terminal output\n")
				}
				return code, err
			})
		}
	}
}
