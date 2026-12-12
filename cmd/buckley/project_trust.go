package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"m31labs.dev/buckley/pkg/config"
)

const projectTrustFileName = "project-trust.json"

type projectTrustStatus string

const (
	projectTrustUnknown    projectTrustStatus = ""
	projectTrustTrusted    projectTrustStatus = "trusted"
	projectTrustRestricted projectTrustStatus = "restricted"
)

type projectTrustRecord struct {
	Path   string             `json:"path"`
	Status projectTrustStatus `json:"status"`
}

type projectTrustFile struct {
	Version  int                  `json:"version"`
	Projects []projectTrustRecord `json:"projects"`
}

type projectTrustStore struct {
	path     string
	statuses map[string]projectTrustStatus
}

var promptProjectTrustFn = promptProjectTrust

func (s projectTrustStatus) String() string {
	if s == projectTrustUnknown {
		return "unknown"
	}
	return string(s)
}

func resolveProjectTrustPath() (string, error) {
	if dir := strings.TrimSpace(os.Getenv(envBuckleyDataDir)); dir != "" {
		expanded, err := expandHomePath(dir)
		if err != nil {
			return "", err
		}
		return filepath.Join(expanded, projectTrustFileName), nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".buckley", projectTrustFileName), nil
}

func loadProjectTrustStore(path string) (*projectTrustStore, error) {
	store := &projectTrustStore{
		path:     path,
		statuses: make(map[string]projectTrustStatus),
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return store, nil
		}
		return nil, fmt.Errorf("read project trust store: %w", err)
	}

	var raw projectTrustFile
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse project trust store: %w", err)
	}

	for _, project := range raw.Projects {
		// Preserve the scope recorded by the user across repository changes.
		root := strings.TrimSpace(project.Path)
		if root == "" {
			continue
		}
		switch project.Status {
		case projectTrustTrusted, projectTrustRestricted:
			store.statuses[root] = project.Status
		}
	}

	return store, nil
}

func (s *projectTrustStore) Status(projectRoot string) projectTrustStatus {
	if s == nil {
		return projectTrustUnknown
	}
	root := normalizeProjectTrustPath(projectRoot)
	if root == "" {
		return projectTrustUnknown
	}
	if status, ok := s.statuses[root]; ok {
		return status
	}
	return projectTrustUnknown
}

func (s *projectTrustStore) Set(projectRoot string, status projectTrustStatus) error {
	if s == nil {
		return nil
	}
	requested := absoluteProjectTrustPath(projectRoot)
	root := normalizeProjectTrustPath(requested)
	if root == "" {
		return fmt.Errorf("project path cannot be empty")
	}
	if status != projectTrustTrusted && status != projectTrustRestricted {
		return fmt.Errorf("invalid project trust status: %s", status)
	}
	return s.update(func(statuses map[string]projectTrustStatus) {
		delete(statuses, requested)
		statuses[root] = status
	})
}

func (s *projectTrustStore) Reset(projectRoot string) error {
	if s == nil {
		return nil
	}
	requested := absoluteProjectTrustPath(projectRoot)
	root := normalizeProjectTrustPath(requested)
	if root == "" {
		return fmt.Errorf("project path cannot be empty")
	}
	return s.update(func(statuses map[string]projectTrustStatus) {
		delete(statuses, requested)
		delete(statuses, root)
	})
}

// Reload under a sibling lock: locking the data file would lock the old inode
// after save replaces it with an atomic rename.
func (s *projectTrustStore) update(change func(map[string]projectTrustStatus)) error {
	if strings.TrimSpace(s.path) == "" {
		return fmt.Errorf("project trust store path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return fmt.Errorf("create project trust dir: %w", err)
	}
	lock, err := os.OpenFile(s.path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open project trust lock: %w", err)
	}
	defer lock.Close()
	if err := lockProjectTrustFile(lock); err != nil {
		return fmt.Errorf("lock project trust store: %w", err)
	}
	defer unlockProjectTrustFile(lock)
	latest, err := loadProjectTrustStore(s.path)
	if err != nil {
		return err
	}
	change(latest.statuses)
	if err := latest.save(); err != nil {
		return err
	}
	s.statuses = latest.statuses
	return nil
}

func (s *projectTrustStore) save() error {
	if s == nil {
		return nil
	}
	if strings.TrimSpace(s.path) == "" {
		return fmt.Errorf("project trust store path is empty")
	}

	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return fmt.Errorf("create project trust dir: %w", err)
	}

	projects := make([]projectTrustRecord, 0, len(s.statuses))
	for path, status := range s.statuses {
		if status != projectTrustTrusted && status != projectTrustRestricted {
			continue
		}
		projects = append(projects, projectTrustRecord{
			Path:   path,
			Status: status,
		})
	}
	sort.Slice(projects, func(i, j int) bool {
		return projects[i].Path < projects[j].Path
	})

	payload, err := json.MarshalIndent(projectTrustFile{
		Version:  1,
		Projects: projects,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal project trust store: %w", err)
	}
	payload = append(payload, '\n')

	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".project-trust-*.tmp")
	if err != nil {
		return fmt.Errorf("create project trust temp file: %w", err)
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if err := tmp.Chmod(0o644); err != nil {
		return fmt.Errorf("set project trust permissions: %w", err)
	}
	if _, err := tmp.Write(payload); err != nil {
		return fmt.Errorf("write project trust store: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("sync project trust store: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close project trust store: %w", err)
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return fmt.Errorf("replace project trust store: %w", err)
	}
	return nil
}

func normalizeProjectTrustPath(path string) string {
	path = absoluteProjectTrustPath(path)
	if path == "" {
		return ""
	}
	if repoRoot, ok := findGitRepoRoot(path); ok {
		return repoRoot
	}
	return path
}

func absoluteProjectTrustPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	return filepath.Clean(absolute)
}

func projectTrustStatusForPath(path string) (projectTrustStatus, string, string, error) {
	if strings.TrimSpace(path) == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return projectTrustUnknown, "", "", fmt.Errorf("get working directory: %w", err)
		}
		path = cwd
	}

	root := normalizeProjectTrustPath(path)
	if root == "" {
		return projectTrustUnknown, "", "", fmt.Errorf("resolve project root: %s", path)
	}

	storePath, err := resolveProjectTrustPath()
	if err != nil {
		return projectTrustUnknown, root, "", err
	}
	store, err := loadProjectTrustStore(storePath)
	if err != nil {
		return projectTrustUnknown, root, storePath, err
	}
	return store.Status(root), root, storePath, nil
}

// projectTrustNotice controls the "Project trust restricted" line.
//
// The restriction caps approval and trust level, which gate run_shell in
// one-shot runs (ADR 0015). `buckley commit` and `buckley pr` call no such
// tool, so for them the line reported a limit that did not apply to the
// command, on every call in a worktree that has no trust record. Those
// commands turn the line off; the restriction itself is applied as before.
var projectTrustNotice = true

// muteProjectTrustNotice turns the line off and returns the call that turns
// it back on.
func muteProjectTrustNotice() func() {
	previous := projectTrustNotice
	projectTrustNotice = false
	return func() { projectTrustNotice = previous }
}

func ensureProjectTrust(cfg *config.Config, workDir string) (projectTrustStatus, string, error) {
	status, root, storePath, err := projectTrustStatusForPath(workDir)
	if err != nil {
		return projectTrustUnknown, "", err
	}

	if status == projectTrustUnknown {
		if stdinIsTerminalFn() {
			store, err := loadProjectTrustStore(storePath)
			if err != nil {
				return projectTrustUnknown, root, err
			}
			status, err = promptProjectTrustFn(root)
			if err != nil {
				return projectTrustUnknown, root, err
			}
			if err := store.Set(root, status); err != nil {
				return status, root, fmt.Errorf("save project trust: %w", err)
			}
		} else {
			status = projectTrustRestricted
		}
	}

	if status == projectTrustRestricted {
		applyProjectTrustRestrictions(cfg)
		if projectTrustNotice {
			fmt.Fprintf(os.Stderr, "Project trust restricted: approval=%s trust_level=%s for %s\n", cfg.Approval.Mode, cfg.Orchestrator.TrustLevel, root)
		}
	}

	return status, root, nil
}

// trustPromptWriter is where the trust dialog is written: standard output for
// a person at a terminal, standard error whenever standard output is a file or
// a pipe, so that the dialog and the project path never end up in redirected
// output (`buckley pr --dry-run > pr.md`).
func trustPromptWriter() io.Writer {
	if stdoutIsTerminalFn() {
		return os.Stdout
	}
	return os.Stderr
}

func promptProjectTrust(projectRoot string) (projectTrustStatus, error) {
	out := trustPromptWriter()
	fmt.Fprintln(out, "Project trust check")
	fmt.Fprintf(out, "  Path: %s\n", projectRoot)
	fmt.Fprintln(out, "  Trusted projects keep your configured autonomy.")
	fmt.Fprintln(out, "  Restricted projects are capped to approval=safe and trust_level=conservative.")
	fmt.Fprint(out, "Trust this project? [y/N]: ")

	reader := bufio.NewReader(os.Stdin)
	input, err := reader.ReadString('\n')
	if err != nil && err != io.EOF {
		return projectTrustUnknown, fmt.Errorf("read trust prompt: %w", err)
	}

	switch strings.ToLower(strings.TrimSpace(input)) {
	case "y", "yes":
		fmt.Fprintln(out, "Project marked trusted.")
		return projectTrustTrusted, nil
	default:
		fmt.Fprintln(out, "Project marked restricted.")
		return projectTrustRestricted, nil
	}
}

func applyProjectTrustRestrictions(cfg *config.Config) {
	if cfg == nil {
		return
	}
	cfg.Approval.Mode = clampProjectApprovalMode(cfg.Approval.Mode)
	cfg.Orchestrator.TrustLevel = clampProjectTrustLevel(cfg.Orchestrator.TrustLevel)
	cfg.Approval.AllowNetwork = false
	cfg.Sandbox.AllowNetwork = false
}

func clampProjectApprovalMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "ask", "explicit", "manual":
		return "ask"
	case "safe", "readonly", "read-only", "":
		return "safe"
	case "auto", "automatic", "workspace", "yolo", "full", "dangerous":
		return "safe"
	default:
		return config.DefaultApprovalMode
	}
}

func clampProjectTrustLevel(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "conservative", "":
		return "conservative"
	case "balanced", "autonomous":
		return "conservative"
	default:
		return "conservative"
	}
}

const trustUsage = `Usage: buckley trust [status|allow|deny|reset] [path]

Show or change the trust decision for a project. The path defaults to the
current directory.

  status   Show the decision (the default)
  allow    Trust the project: it keeps your configured autonomy
  deny     Restrict the project: approval=safe and trust_level=conservative
  reset    Clear the decision, so Buckley asks again

status --worktrees additionally lists each non-bare registered git worktree
for the project (read-only) with its trust status. It is rejected for any
other subcommand. Missing or prunable worktrees are skipped.

allow and deny need an existing directory. reset takes any path, so it can
clear a record for a directory that no longer exists. To name a path that
starts with a dash, write ./ before it or put -- before it. An empty path is an
error; leave the path out to use the current directory.

The global flags -c/--config VALUE, -q/--quiet, --no-color, --tui, --plain and
--no-tui work as they do for every command. Buckley takes them off the line,
with the value of -c, before this command reads its path.
`

// parseTrustArgs splits `buckley trust` arguments into the subcommand and an
// optional path. -h, --help, and the word help print usage and return
// flag.ErrHelp, also after the path. Any other flag, a second path, and a blank
// path are errors: the arguments name what to trust, so a typo or an empty
// variable must never become a trust record. The returned path is trimmed, so
// the directory check and the stored record see the same text.
func parseTrustArgs(args []string) (subCmd, target string, worktrees bool, err error) {
	fs := flag.NewFlagSet("trust", flag.ContinueOnError)
	fs.BoolVar(&worktrees, "worktrees", false, "list registered git worktrees (status only)")
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	parse := func(in []string) ([]string, error) {
		parseErr := fs.Parse(in)
		if errors.Is(parseErr, flag.ErrHelp) {
			fmt.Print(trustUsage)
			return nil, parseErr
		}
		if parseErr != nil {
			return nil, fmt.Errorf("buckley trust: %w (run 'buckley trust --help')", parseErr)
		}
		return fs.Args(), nil
	}

	rest, err := parse(args)
	if err != nil {
		return "", "", false, err
	}
	subCmd = "status"
	if len(rest) > 0 {
		if name := strings.ToLower(strings.TrimSpace(rest[0])); name != "" {
			subCmd = name
		}
		rest = rest[1:]
	}
	if subCmd == "help" {
		fmt.Print(trustUsage)
		return "", "", false, flag.ErrHelp
	}
	if rest, err = parse(rest); err != nil {
		return "", "", false, err
	}
	if len(rest) == 0 {
		if worktrees && subCmd != "status" {
			return "", "", false, fmt.Errorf("buckley trust %s: --worktrees is only valid with status", subCmd)
		}
		return subCmd, "", worktrees, nil
	}
	target = strings.TrimSpace(rest[0])
	if target == "" {
		return "", "", false, fmt.Errorf("buckley trust %s: empty path (leave it out to use the current directory)", subCmd)
	}
	// A flag after the path is still a flag: -h asks for usage and any other
	// flag is an error. Only a plain word is an unexpected second path.
	extra, err := parse(rest[1:])
	if err != nil {
		return "", "", false, err
	}
	if len(extra) > 0 {
		return "", "", false, fmt.Errorf("buckley trust %s: unexpected argument %q; it takes at most one path", subCmd, extra[0])
	}
	if worktrees && subCmd != "status" {
		return "", "", false, fmt.Errorf("buckley trust %s: --worktrees is only valid with status", subCmd)
	}
	return subCmd, target, worktrees, nil
}

type gitWorktreeEntry struct {
	Path     string
	Bare     bool
	Prunable bool
}

// parseGitWorktreePorcelain parses `git worktree list --porcelain -z` output.
// Records are split by double NUL and fields by single NUL; newlines are
// never treated as separators and paths are preserved exactly (no trimming),
// so embedded-newline and whitespace-padded paths are not conflated.
func parseGitWorktreePorcelain(out string) []gitWorktreeEntry {
	var entries []gitWorktreeEntry
	for _, record := range strings.Split(out, "\x00\x00") {
		if record == "" {
			continue
		}
		fields := strings.Split(record, "\x00")
		if !strings.HasPrefix(fields[0], "worktree ") {
			continue
		}
		cur := gitWorktreeEntry{Path: strings.TrimPrefix(fields[0], "worktree ")}
		for _, field := range fields[1:] {
			if field == "bare" || strings.HasPrefix(field, "bare ") {
				cur.Bare = true
			} else if field == "prunable" || strings.HasPrefix(field, "prunable ") {
				cur.Prunable = true
			}
		}
		entries = append(entries, cur)
	}
	return entries
}

func printTrustWorktrees(root string, store *projectTrustStore) error {
	out, err := readGitOutput(root, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return fmt.Errorf("buckley trust status --worktrees: %w", err)
	}
	fmt.Println("Worktrees:")
	for _, e := range parseGitWorktreePorcelain(out) {
		if e.Bare || e.Prunable {
			continue
		}
		if e.Path != strings.TrimSpace(e.Path) {
			continue
		}
		info, err := os.Stat(e.Path)
		if err != nil || !info.IsDir() {
			continue
		}
		fmt.Printf("  %q %s\n", e.Path, store.Status(e.Path))
	}
	return nil
}

// requireTrustDirectory rejects a path that is not an existing directory, so
// allow and deny cannot record a typo. reset skips it on purpose: a record for a
// directory that is gone must stay removable.
func requireTrustDirectory(subCmd, target string) error {
	info, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("buckley trust %s: %w", subCmd, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("buckley trust %s: %s is not a directory", subCmd, target)
	}
	return nil
}

func runTrustCommand(args []string) error {
	subCmd, target, worktrees, err := parseTrustArgs(args)
	if err != nil {
		return err
	}

	if target == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("get working directory: %w", err)
		}
		target = cwd
	}
	status, root, storePath, err := projectTrustStatusForPath(target)
	if err != nil {
		return err
	}
	store, err := loadProjectTrustStore(storePath)
	if err != nil {
		return err
	}

	// pkg/policy lists the verbs that write the store (everything but status) so
	// that it can keep a model from running them. A new writing verb needs an
	// entry in buckleyTrustWriteVerbs there; TestTrustWriteVerbs_MatchRunTrustCommand
	// fails until it has one.
	switch subCmd {
	case "status":
		fmt.Printf("Project: %s\n", root)
		fmt.Printf("Status:  %s\n", status)
		fmt.Printf("Store:   %s\n", storePath)
		if worktrees {
			if err := printTrustWorktrees(root, store); err != nil {
				return err
			}
		}
	case "allow", "trust":
		if err := requireTrustDirectory(subCmd, target); err != nil {
			return err
		}
		if err := store.Set(target, projectTrustTrusted); err != nil {
			return err
		}
		fmt.Printf("Marked trusted: %s\n", root)
	case "deny", "restrict":
		if err := requireTrustDirectory(subCmd, target); err != nil {
			return err
		}
		if err := store.Set(target, projectTrustRestricted); err != nil {
			return err
		}
		fmt.Printf("Marked restricted: %s\n", root)
	case "reset", "forget", "rm":
		if err := store.Reset(target); err != nil {
			return err
		}
		fmt.Printf("Cleared trust decision: %s\n", root)
	default:
		return fmt.Errorf("unknown trust command: %s (use status, allow, deny, or reset)", subCmd)
	}

	return nil
}
