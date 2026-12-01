package tool

import (
	"context"
	"fmt"
	"os"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/dockersandbox"
	"m31labs.dev/buckley/pkg/worktree"
)

// ConfigureContainers wires container support for shell execution when enabled.
func (r *Registry) ConfigureContainers(cfg *config.Config, repoRoot string) {
	if r == nil || cfg == nil {
		return
	}

	if !cfg.Worktrees.UseContainers {
		r.DisableContainers()
		r.disableShellContainerMode()
		return
	}

	context, err := worktree.FindContainerContext(repoRoot, cfg.Worktrees.ContainerService)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: container mode requested but %v\n", err)
		r.DisableContainers()
		r.disableShellContainerMode()
		return
	}

	r.SetContainerContext(context.ComposePath, repoRoot)
	r.enableShellContainerMode(context.ComposePath, context.Service, repoRoot)
}

// ConfigureDockerSandbox sets up Docker-based OS-level sandboxing when enabled.
// When Docker sandboxing is explicitly enabled but Docker is unavailable, it
// installs a fail-closed sandbox middleware and returns an error rather than
// silently falling back to host execution.
func (r *Registry) ConfigureDockerSandbox(cfg *config.Config, workDir string) error {
	if r == nil || cfg == nil || !cfg.Sandbox.DockerSandbox.Enabled {
		return nil
	}
	sb := dockersandbox.New(cfg.Sandbox.DockerSandbox, dockersandbox.WithWorkspacePath(workDir))
	ctx := context.Background()
	if err := sb.Ready(ctx); err != nil {
		unavailableErr := fmt.Errorf("docker sandbox enabled but unavailable: %w", err)
		unavailable := &unavailableSandboxExecutor{err: unavailableErr}
		r.Use(DockerSandboxMiddleware(unavailable, r.ToolKind))
		r.mu.Lock()
		r.sandbox = unavailable
		r.mu.Unlock()
		return unavailableErr
	}
	adapter := &dockerSandboxAdapter{sb: sb}
	r.Use(DockerSandboxMiddleware(adapter, r.ToolKind))
	r.mu.Lock()
	r.sandbox = adapter
	r.mu.Unlock()
	return nil
}

type unavailableSandboxExecutor struct {
	err error
}

func (u *unavailableSandboxExecutor) Execute(context.Context, SandboxRequest) (*SandboxResult, error) {
	return nil, u.err
}

func (u *unavailableSandboxExecutor) Ready(context.Context) error {
	return u.err
}

func (u *unavailableSandboxExecutor) Close() error {
	return nil
}

// dockerSandboxAdapter adapts dockersandbox.DockerSandbox to the SandboxExecutor interface.
type dockerSandboxAdapter struct {
	sb *dockersandbox.DockerSandbox
}

func (a *dockerSandboxAdapter) Execute(ctx context.Context, req SandboxRequest) (*SandboxResult, error) {
	result, err := a.sb.Execute(ctx, dockersandbox.Request{
		Command:  req.Command,
		WorkDir:  req.WorkDir,
		Env:      req.Env,
		Timeout:  req.Timeout,
		ToolName: req.ToolName,
	})
	if err != nil {
		return nil, err
	}
	return &SandboxResult{
		ExitCode:        result.ExitCode,
		Stdout:          result.Stdout,
		Stderr:          result.Stderr,
		Duration:        result.Duration,
		Killed:          result.Killed,
		OutputTruncated: result.OutputTruncated,
	}, nil
}

func (a *dockerSandboxAdapter) Ready(ctx context.Context) error {
	return a.sb.Ready(ctx)
}

func (a *dockerSandboxAdapter) ImageReady(ctx context.Context) error {
	return a.sb.ImageReady(ctx)
}

func (a *dockerSandboxAdapter) InspectImage(ctx context.Context) (dockersandbox.ImageIdentity, error) {
	return a.sb.InspectImage(ctx)
}

func (a *dockerSandboxAdapter) Prepare(ctx context.Context) error {
	return a.sb.Prepare(ctx)
}

func (a *dockerSandboxAdapter) VerifyPrepared(ctx context.Context, expected dockersandbox.PreparedVerification) error {
	return a.sb.VerifyPrepared(ctx, expected)
}

func (a *dockerSandboxAdapter) Close() error {
	return a.sb.Close()
}

func (a *dockerSandboxAdapter) CloseContext(ctx context.Context) error {
	return a.sb.CloseContext(ctx)
}

func (r *Registry) enableShellContainerMode(composePath, service, workDir string) {
	for _, name := range []string{"run_shell", "run_code"} {
		current, ok := r.Get(name)
		if !ok {
			continue
		}
		if configurable, ok := current.(interface {
			ConfigureContainerMode(string, string, string)
		}); ok {
			configurable.ConfigureContainerMode(composePath, service, workDir)
		}
	}
}

func (r *Registry) disableShellContainerMode() {
	for _, name := range []string{"run_shell", "run_code"} {
		current, ok := r.Get(name)
		if !ok {
			continue
		}
		if configurable, ok := current.(interface {
			ConfigureContainerMode(string, string, string)
		}); ok {
			configurable.ConfigureContainerMode("", "", "")
		}
	}
}
