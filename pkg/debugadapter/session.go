package debugadapter

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"m31labs.dev/buckley/internal/commandrun"
)

// Session owns one Delve process and its workspace-scoped debugging target.
type Session struct {
	Config    Config
	Client    *Client
	cancel    context.CancelFunc
	done      chan struct{}
	outputDir string
	closeOnce sync.Once
	closeErr  error
}

func workspacePath(root, path string) (string, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	abs, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || !filepath.IsLocal(rel) {
		return "", errors.New("debug target outside workspace")
	}
	return abs, nil
}

// Start launches a private loopback DAP server and builds the selected package.
// Set breakpoints before calling ConfigurationDone to stop at the entry point.
func Start(ctx context.Context, cfg Config) (*Session, error) {
	if cfg.Workspace == "" {
		return nil, errors.New("workspace is required")
	}
	root, err := filepath.Abs(cfg.Workspace)
	if err != nil {
		return nil, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	cfg.Workspace = root
	if cfg.Package == "" {
		cfg.Package = "."
	}
	target, err := workspacePath(root, cfg.Package)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(target)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("package must be a directory")
	}
	if cfg.DelvePath == "" {
		cfg.DelvePath = "dlv"
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = 30 * time.Second
	}
	dir, err := os.MkdirTemp("", "buckley-delve-")
	if err != nil {
		return nil, err
	}
	lifetime, cancel := context.WithCancel(ctx)
	s := &Session{Config: cfg, cancel: cancel, outputDir: dir}
	ok := false
	defer func() {
		if !ok {
			_ = s.Close()
		}
	}()
	cmd := exec.CommandContext(lifetime, cfg.DelvePath, "dap", "--listen=127.0.0.1:0")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), cfg.Environment...)
	commandrun.ConfigureCancellation(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(stdout)
	startup, stop := context.WithTimeout(ctx, cfg.RequestTimeout)
	defer stop()
	abort := context.AfterFunc(startup, cancel)
	defer abort()
	addr, err := readAddress(reader)
	s.done = make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, reader)
		_ = cmd.Wait()
		close(s.done)
	}()
	if err != nil {
		return nil, fmt.Errorf("read Delve listening address: %w", err)
	}
	conn, err := (&net.Dialer{}).DialContext(startup, "tcp4", addr)
	if err != nil {
		return nil, err
	}
	s.Client = NewClient(conn, conn, cfg.MaxMessageBytes, cfg.RequestTimeout)
	if _, err = s.request(startup, "initialize", map[string]any{
		"clientID": "buckley", "adapterID": "delve", "linesStartAt1": true, "columnsStartAt1": true, "pathFormat": "path",
	}); err != nil {
		return nil, fmt.Errorf("initialize Delve: %w", err)
	}
	if _, err = s.request(startup, "launch", map[string]any{
		"mode": "debug", "program": target, "cwd": root, "stopOnEntry": true,
		"output": filepath.Join(dir, "debug"), "outputMode": "remote",
	}); err != nil {
		// Delve sends build failures as output before rejecting launch.
		for len(s.Client.Events()) > 0 {
			e := <-s.Client.Events()
			if out, ok := e.Body["output"].(string); ok && e.Body["category"] == "stderr" {
				return nil, fmt.Errorf("launch %s: %w: %.2048s", target, err, strings.TrimSpace(out))
			}
		}
		return nil, fmt.Errorf("launch %s: %w", target, err)
	}
	if !abort() || startup.Err() != nil {
		return nil, startup.Err()
	}
	context.AfterFunc(lifetime, func() { _ = s.Close() })
	ok = true
	return s, nil
}

func readAddress(r *bufio.Reader) (string, error) {
	line, err := r.ReadSlice('\n')
	if err != nil {
		return "", err
	}
	address, ok := strings.CutPrefix(strings.TrimSpace(string(line)), "DAP server listening at: ")
	addr, err := netip.ParseAddrPort(address)
	if !ok || err != nil || !addr.Addr().IsLoopback() || !addr.Addr().Is4() || addr.Port() == 0 {
		return "", errors.New("invalid Delve loopback address")
	}
	return addr.String(), nil
}

func (s *Session) request(ctx context.Context, command string, args interface{}) (map[string]interface{}, error) {
	if s == nil || s.Client == nil {
		return nil, errors.New("session is not running")
	}
	return s.Client.request(ctx, command, args)
}

func (s *Session) SetBreakpoints(ctx context.Context, file string, lines []int) (map[string]interface{}, error) {
	abs, err := workspacePath(s.Config.Workspace, file)
	if err != nil {
		return nil, err
	}
	if filepath.Ext(abs) != ".go" {
		return nil, errors.New("breakpoint source must be a Go file")
	}
	b := make([]map[string]interface{}, 0, len(lines))
	for _, line := range lines {
		if line < 1 {
			return nil, errors.New("line must be positive")
		}
		b = append(b, map[string]interface{}{"line": line})
	}
	return s.request(ctx, "setBreakpoints", map[string]interface{}{"source": map[string]interface{}{"path": abs}, "breakpoints": b})
}

func (s *Session) Continue(ctx context.Context, thread int) (map[string]interface{}, error) {
	return s.request(ctx, "continue", map[string]interface{}{"threadId": thread})
}

func (s *Session) Pause(ctx context.Context, thread int) (map[string]interface{}, error) {
	return s.request(ctx, "pause", map[string]interface{}{"threadId": thread})
}

func (s *Session) Step(ctx context.Context, command string, thread int) (map[string]interface{}, error) {
	if command != "next" && command != "stepIn" && command != "stepOut" {
		return nil, errors.New("unsupported step command")
	}
	return s.request(ctx, command, map[string]interface{}{"threadId": thread})
}

func (s *Session) Threads(ctx context.Context) (map[string]interface{}, error) {
	return s.request(ctx, "threads", map[string]interface{}{})
}

func (s *Session) StackTrace(ctx context.Context, thread, start, levels int) (map[string]interface{}, error) {
	return s.request(ctx, "stackTrace", map[string]interface{}{"threadId": thread, "startFrame": start, "levels": levels})
}

func (s *Session) Scopes(ctx context.Context, frame int) (map[string]interface{}, error) {
	return s.request(ctx, "scopes", map[string]interface{}{"frameId": frame})
}

func (s *Session) Variables(ctx context.Context, ref int) (map[string]interface{}, error) {
	return s.request(ctx, "variables", map[string]interface{}{"variablesReference": ref})
}

func (s *Session) ConfigurationDone(ctx context.Context) error {
	_, err := s.request(ctx, "configurationDone", map[string]interface{}{})
	return err
}

func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		if s.Client != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = s.request(ctx, "disconnect", map[string]any{"terminateDebuggee": true})
			cancel()
			s.Client.close()
		}
		if s.cancel != nil {
			s.cancel()
			if s.done != nil {
				<-s.done
			}
		}
		if s.outputDir != "" {
			s.closeErr = os.RemoveAll(s.outputDir)
		}
	})
	return s.closeErr
}
