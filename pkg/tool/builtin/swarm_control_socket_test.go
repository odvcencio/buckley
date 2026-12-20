package builtin

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSwarmControl_StartSocketServerRefusesLiveSocketAndRemovesStale(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "bctl-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockPath := filepath.Join(dir, "ctl.sock")

	// Live socket must be refused and left intact.
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	ctrl := &swarmController{controlDir: dir}
	if err := ctrl.startSocketServer(); err == nil || !strings.Contains(err.Error(), "already active") {
		t.Fatalf("expected active socket refusal, got %v", err)
	}
	if _, err := os.Lstat(sockPath); err != nil {
		t.Fatalf("expected live socket to remain intact: %v", err)
	}

	// Stale socket file must be cleaned up and rebound.
	staleDir, err := os.MkdirTemp("/tmp", "bctl-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(staleDir) })
	staleSock := filepath.Join(staleDir, "ctl.sock")
	if err := os.WriteFile(staleSock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	staleCtrl := &swarmController{controlDir: staleDir}
	if err := staleCtrl.startSocketServer(); err != nil {
		t.Fatalf("expected stale socket cleanup and rebind, got %v", err)
	}
	if staleCtrl.listener != nil {
		_ = staleCtrl.listener.Close()
	}
}
