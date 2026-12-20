package session

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/mock/gomock"
)

// setGitDetector allows tests to replace the default detector.
// Test-only helper: kept out of identifier.go so it is not reachable in the binary.
func setGitDetector(det *gitDetector) func() {
	prev := defaultGitDetector
	defaultGitDetector = det
	return func() {
		defaultGitDetector = prev
	}
}

func TestDetermineSessionIDUsesGitMetadata(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRunner := NewMockgitCommandRunner(ctrl)

	// Set up expectations for the two git commands
	mockRunner.EXPECT().Run(gomock.Any(), "/workspace", "rev-parse", "--show-toplevel").
		DoAndReturn(func(ctx context.Context, dir string, args ...string) ([]byte, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("expected context with deadline")
			}
			return []byte("/tmp/my-repo\n"), nil
		})

	mockRunner.EXPECT().Run(gomock.Any(), "/workspace", "rev-parse", "--abbrev-ref", "HEAD").
		DoAndReturn(func(ctx context.Context, dir string, args ...string) ([]byte, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("expected context with deadline")
			}
			return []byte("feature/docs\n"), nil
		})

	det := newGitDetector()
	det.runner = mockRunner
	restore := setGitDetector(det)
	defer restore()

	id := DetermineSessionID("/workspace")
	if want := "my-repo-feature/docs"; id != want {
		t.Fatalf("DetermineSessionID() = %s, want %s", id, want)
	}

	// Second call should hit cache (no additional git commands)
	_ = DetermineSessionID("/workspace")
}

func TestDetermineSessionIDFallsBackWhenGitUnavailable(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRunner := NewMockgitCommandRunner(ctrl)
	mockRunner.EXPECT().Run(gomock.Any(), "/home/user/project", "rev-parse", "--show-toplevel").
		Return(nil, errors.New("not a git repo"))

	det := newGitDetector()
	det.runner = mockRunner
	restore := setGitDetector(det)
	defer restore()

	id := DetermineSessionID("/home/user/project")
	if !strings.HasPrefix(id, "project-") {
		t.Fatalf("expected fallback session id, got %s", id)
	}
}

func TestGitDetectorTimeoutHonorsContext(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRunner := NewMockgitCommandRunner(ctrl)
	mockRunner.EXPECT().Run(gomock.Any(), "/repo", "rev-parse", "--show-toplevel").
		DoAndReturn(func(ctx context.Context, dir string, args ...string) ([]byte, error) {
			// Simulate latency and check if context times out
			select {
			case <-time.After(100 * time.Millisecond):
				return nil, context.DeadlineExceeded
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})

	det := newGitDetector()
	det.runner = mockRunner
	det.timeout = 10 * time.Millisecond
	restore := setGitDetector(det)
	defer restore()

	info := getGitMetadata("/repo")
	if info.valid {
		t.Fatalf("expected invalid metadata on timeout")
	}
}

func TestGenerateSessionID_Concurrent(t *testing.T) {
	const goroutines = 32
	const perGoroutine = 100

	ids := make(chan string, goroutines*perGoroutine)
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perGoroutine; i++ {
				ids <- GenerateSessionID("Worker Session")
			}
		}()
	}
	wg.Wait()
	close(ids)

	seen := make(map[string]struct{}, goroutines*perGoroutine)
	for id := range ids {
		if !strings.HasPrefix(id, "worker-session-") {
			t.Fatalf("unexpected session id format: %q", id)
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate session id generated: %q", id)
		}
		seen[id] = struct{}{}
	}
	if len(seen) != goroutines*perGoroutine {
		t.Fatalf("unique ids = %d, want %d", len(seen), goroutines*perGoroutine)
	}
}

func TestDetermineSessionID_InvalidatesCacheOnBranchSwitch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary unavailable")
	}

	repoDir := filepath.Join(t.TempDir(), "demo-repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write readme: %v", err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "initial")

	det := newGitDetector()
	det.cacheTTL = time.Hour // Prove invalidation is driven by .git/HEAD, not TTL expiry.
	restore := setGitDetector(det)
	defer restore()

	if got := DetermineSessionID(repoDir); got != "demo-repo-main" {
		t.Fatalf("DetermineSessionID() on main = %q, want %q", got, "demo-repo-main")
	}

	runGit("checkout", "-b", "feature-switch")

	if got := DetermineSessionID(repoDir); got != "demo-repo-feature-switch" {
		t.Fatalf("DetermineSessionID() after branch switch = %q, want %q", got, "demo-repo-feature-switch")
	}
}

func TestGitDetector_CacheExpiresAfterTTL(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockRunner := NewMockgitCommandRunner(ctrl)
	gomock.InOrder(
		mockRunner.EXPECT().Run(gomock.Any(), "/workspace", "rev-parse", "--show-toplevel").Return([]byte("/tmp/ttl-repo\n"), nil),
		mockRunner.EXPECT().Run(gomock.Any(), "/workspace", "rev-parse", "--abbrev-ref", "HEAD").Return([]byte("main\n"), nil),
		mockRunner.EXPECT().Run(gomock.Any(), "/workspace", "rev-parse", "--show-toplevel").Return([]byte("/tmp/ttl-repo\n"), nil),
		mockRunner.EXPECT().Run(gomock.Any(), "/workspace", "rev-parse", "--abbrev-ref", "HEAD").Return([]byte("release\n"), nil),
	)

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	det := newGitDetector()
	det.runner = mockRunner
	det.cacheTTL = 5 * time.Second
	det.now = func() time.Time { return now }
	restore := setGitDetector(det)
	defer restore()

	if got := DetermineSessionID("/workspace"); got != "ttl-repo-main" {
		t.Fatalf("initial DetermineSessionID() = %q, want %q", got, "ttl-repo-main")
	}

	// Within TTL: served from cache.
	now = now.Add(4 * time.Second)
	if got := DetermineSessionID("/workspace"); got != "ttl-repo-main" {
		t.Fatalf("cached DetermineSessionID() = %q, want %q", got, "ttl-repo-main")
	}

	// Past TTL: re-queries git and reflects updated branch.
	now = now.Add(2 * time.Second)
	if got := DetermineSessionID("/workspace"); got != "ttl-repo-release" {
		t.Fatalf("expired DetermineSessionID() = %q, want %q", got, "ttl-repo-release")
	}
}

func TestGetGitInfo_UsesOneMetadataSnapshot(t *testing.T) {
	dir := t.TempDir()
	det := newGitDetector()
	runner := NewMockgitCommandRunner(gomock.NewController(t))
	runner.EXPECT().Run(gomock.Any(), dir, "rev-parse", "--show-toplevel").Return([]byte(dir), nil)
	runner.EXPECT().Run(gomock.Any(), dir, "rev-parse", "--abbrev-ref", "HEAD").Return(nil, errors.New("unborn branch"))
	det.runner = runner
	// A second metadata lookup would expire the first result.
	now := time.Now()
	det.now = func() time.Time { now = now.Add(det.cacheTTL); return now }
	t.Cleanup(setGitDetector(det))
	if repo, branch := GetGitInfo(dir); repo != filepath.Base(dir) || branch != "unknown" {
		t.Fatalf("repo=%q branch=%q", repo, branch)
	}
	if repo, branch := GetGitInfo(""); repo != "" || branch != "" {
		t.Fatalf("outside a repository got %q, %q", repo, branch)
	}
}
