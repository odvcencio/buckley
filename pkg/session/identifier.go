package session

import (
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"
)

// DetermineSessionID determines the session ID for the current working directory
func DetermineSessionID(cwd string) string {
	if info := getGitMetadata(cwd); info.valid {
		branch := info.branch
		if branch == "" {
			branch = "unknown"
		}
		return fmt.Sprintf("%s-%s", info.repoName, branch)
	}

	// Non-git: directory name + path hash
	dirName := filepath.Base(cwd)
	pathHash := shortHash(cwd)
	return fmt.Sprintf("%s-%s", dirName, pathHash)
}

// detectGitRepo detects if the current directory is a git repository
// Returns the repository name if found, empty string otherwise
func detectGitRepo(cwd string) string {
	return getGitMetadata(cwd).repoName
}

// getCurrentBranch returns the current git branch name
func getCurrentBranch(cwd string) string {
	branch := getGitMetadata(cwd).branch
	if branch == "" {
		return "unknown"
	}
	return branch
}

// shortHash generates a short hash of a string
func shortHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", h[:4])
}

// GetProjectPath returns the project path (git root or cwd)
func GetProjectPath(cwd string) string {
	if info := getGitMetadata(cwd); info.valid && info.rootPath != "" {
		return info.rootPath
	}
	return cwd
}

// GetGitInfo returns git repository and branch information
func GetGitInfo(cwd string) (repo string, branch string) {
	repo = detectGitRepo(cwd)
	if repo != "" {
		branch = getCurrentBranch(cwd)
	}
	return
}

// DefaultSessionID returns the default session ID for the current working directory
func DefaultSessionID() string {
	cwd, err := os.Getwd()
	if err != nil {
		// Fallback to a random-looking ID
		return fmt.Sprintf("default-%s", shortHash(fmt.Sprintf("%d", os.Getpid())))
	}
	return DetermineSessionID(cwd)
}

var (
	sessionNameSanitizer = regexp.MustCompile(`[^a-zA-Z0-9\-]`)
	ulidEntropyMu        sync.Mutex
	ulidEntropy          = ulid.Monotonic(cryptorand.Reader, 0)
)

// GenerateSessionID returns a unique session ID using the provided base name
func GenerateSessionID(base string) string {
	base = strings.TrimSpace(base)
	if base == "" {
		base = "session"
	}
	base = strings.ToLower(strings.ReplaceAll(base, " ", "-"))
	base = sessionNameSanitizer.ReplaceAllString(base, "-")
	base = strings.Trim(base, "-")
	if base == "" {
		base = "session"
	}

	ulidEntropyMu.Lock()
	id := ulid.MustNew(ulid.Timestamp(time.Now()), ulidEntropy).String()
	ulidEntropyMu.Unlock()
	return fmt.Sprintf("%s-%s", base, strings.ToLower(id))
}

type gitMetadata struct {
	repoName string
	branch   string
	rootPath string
	valid    bool
}

type gitHEADStamp struct {
	modTime time.Time
	size    int64
	content string
}

type cachedGitMetadata struct {
	info      gitMetadata
	cachedAt  time.Time
	headPath  string
	headStamp gitHEADStamp
	hasHEAD   bool
}

//go:generate mockgen -package=session -destination=mock_git_runner_test.go github.com/odvcencio/buckley/pkg/session gitCommandRunner
type gitCommandRunner interface {
	Run(ctx context.Context, dir string, args ...string) ([]byte, error)
}

type execGitRunner struct{}

func (execGitRunner) Run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	return cmd.Output()
}

type gitDetector struct {
	timeout  time.Duration
	cacheTTL time.Duration
	now      func() time.Time
	runner   gitCommandRunner
	cache    sync.Map
}

const (
	defaultGitTimeout  = 3 * time.Second
	defaultGitCacheTTL = 5 * time.Second
)

var defaultGitDetector = newGitDetector()

func newGitDetector() *gitDetector {
	return &gitDetector{
		timeout:  defaultGitTimeout,
		cacheTTL: defaultGitCacheTTL,
		now:      time.Now,
		runner:   execGitRunner{},
	}
}

func (d *gitDetector) currentTime() time.Time {
	if d != nil && d.now != nil {
		return d.now()
	}
	return time.Now()
}

func getGitMetadata(cwd string) gitMetadata {
	return defaultGitDetector.metadata(cwd)
}

func (d *gitDetector) metadata(cwd string) gitMetadata {
	if d == nil || cwd == "" {
		return gitMetadata{}
	}
	now := d.currentTime()
	if cached, ok := d.cache.Load(cwd); ok {
		if entry, ok := cached.(cachedGitMetadata); ok && d.cacheEntryValid(entry, now) {
			return entry.info
		}
	}

	info := gitMetadata{}

	ctx, cancel := context.WithTimeout(context.Background(), d.timeout)
	defer cancel()
	rootOutput, err := d.runner.Run(ctx, cwd, "rev-parse", "--show-toplevel")
	if err != nil {
		d.storeCache(cwd, info, now)
		return info
	}
	root := strings.TrimSpace(string(rootOutput))
	if root == "" {
		d.storeCache(cwd, info, now)
		return info
	}
	info.rootPath = root
	info.repoName = filepath.Base(root)
	info.valid = true

	branchCtx, branchCancel := context.WithTimeout(context.Background(), d.timeout)
	defer branchCancel()
	branchOutput, err := d.runner.Run(branchCtx, cwd, "rev-parse", "--abbrev-ref", "HEAD")
	if err == nil {
		info.branch = strings.TrimSpace(string(branchOutput))
	}

	d.storeCache(cwd, info, now)
	return info
}

func (d *gitDetector) cacheEntryValid(entry cachedGitMetadata, now time.Time) bool {
	if d.cacheTTL > 0 && now.Sub(entry.cachedAt) >= d.cacheTTL {
		return false
	}
	if entry.hasHEAD {
		stamp, ok := readGitHEADStamp(entry.headPath)
		if !ok || stamp != entry.headStamp {
			return false
		}
	}
	return true
}

func (d *gitDetector) storeCache(cwd string, info gitMetadata, now time.Time) {
	entry := cachedGitMetadata{
		info:     info,
		cachedAt: now,
	}
	if info.valid && info.rootPath != "" {
		if headPath := resolveGitHEADPath(info.rootPath); headPath != "" {
			if stamp, ok := readGitHEADStamp(headPath); ok {
				entry.headPath = headPath
				entry.headStamp = stamp
				entry.hasHEAD = true
			}
		}
	}
	d.cache.Store(cwd, entry)
}

func resolveGitHEADPath(rootPath string) string {
	dotGit := filepath.Join(rootPath, ".git")
	fi, err := os.Stat(dotGit)
	if err != nil {
		return ""
	}
	if fi.IsDir() {
		return filepath.Join(dotGit, "HEAD")
	}
	if fi.Size() > 4096 {
		return ""
	}
	data, err := os.ReadFile(dotGit)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(data))
	if !strings.HasPrefix(line, "gitdir:") {
		return ""
	}
	gitDir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if gitDir == "" {
		return ""
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(rootPath, gitDir)
	}
	return filepath.Join(gitDir, "HEAD")
}

func readGitHEADStamp(headPath string) (gitHEADStamp, bool) {
	fi, err := os.Stat(headPath)
	if err != nil || fi.IsDir() {
		return gitHEADStamp{}, false
	}
	stamp := gitHEADStamp{
		modTime: fi.ModTime(),
		size:    fi.Size(),
	}
	if fi.Size() <= 512 {
		data, err := os.ReadFile(headPath)
		if err != nil {
			return gitHEADStamp{}, false
		}
		stamp.content = strings.TrimSpace(string(data))
	}
	return stamp, true
}

// setGitDetector allows tests to replace the default detector.
func setGitDetector(det *gitDetector) func() {
	prev := defaultGitDetector
	defaultGitDetector = det
	return func() {
		defaultGitDetector = prev
	}
}
