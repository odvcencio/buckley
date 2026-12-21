package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/encoding/toon"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
	"m31labs.dev/buckley/pkg/graft"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/subagent"
	"m31labs.dev/buckley/pkg/toolargs"
)

const (
	executionModeAuto    = "auto"
	executionModeInProc  = "inproc"
	executionModeProcess = "process"
)

type inProcTool interface {
	Name() string
	Description() string
	Parameters() ParameterSchema
	Execute(params map[string]any) (*Result, error)
}

var inProcSupportedTools = map[string]bool{
	"read_file":              true,
	"write_file":             true,
	"edit_file":              true,
	"insert_text":            true,
	"delete_lines":           true,
	"apply_patch":            true,
	"search_replace":         true,
	"search_text":            true,
	"find_files":             true,
	"list_directory":         true,
	"file_exists":            true,
	"code_outline":           true,
	"find_symbol":            true,
	"code_callgraph":         true,
	"code_refs":              true,
	"code_impact":            true,
	"get_function_signature": true,
	"read_decl":              true,
	"edit_decl":              true,
	"edit_decls":             true,
	"scratch_put":            true,
	"scratch_query":          true,
	"repo_recall":            true,
	"request_scope":          true,
	"escalate":               true,
	"eusocia_check":          true,
	"run_verification":       true,
	"spawn_worker":           true,
}

var defaultInProcImplementerTools = []string{
	"read_file", "read_decl", "edit_file", "edit_decl", "edit_decls", "write_file", "apply_patch",
	"search_text", "find_files", "list_directory", "code_outline", "find_symbol",
	"run_verification", "scratch_put", "scratch_query", "repo_recall", "request_scope",
}

func normalizeExecutionMode(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	switch mode {
	case "", executionModeAuto:
		return executionModeAuto, nil
	case executionModeInProc, executionModeProcess:
		return mode, nil
	default:
		return "", fmt.Errorf("execution_mode must be one of %q, %q, or %q", executionModeAuto, executionModeInProc, executionModeProcess)
	}
}

func shouldRunInProcess(mode string, request subagent.Request, customCommand string) bool {
	normalized := strings.ToLower(strings.TrimSpace(mode))
	if normalized == executionModeProcess || strings.TrimSpace(customCommand) != "" {
		return false
	}
	if strings.TrimSpace(request.Agent) != "" || strings.TrimSpace(request.Persona) != "" || request.SourceScope != nil {
		return false
	}
	if request.AllowedTools == nil {
		return normalized == executionModeInProc
	}
	for _, name := range request.AllowedTools {
		if !inProcSupportedTools[strings.TrimSpace(name)] {
			return false
		}
	}
	return normalized == "" || normalized == executionModeAuto || normalized == executionModeInProc
}

func (r *buckleySubagentRunner) setModelManager(cfg *config.Config, mgr *model.Manager) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if cfg != nil {
		r.cfg = cfg
	}
	if mgr != nil {
		r.modelMgr = mgr
	}
}

func (r *buckleySubagentRunner) getExecutionMode() string {
	if r == nil {
		return executionModeAuto
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.executionMode == "" {
		return executionModeAuto
	}
	return r.executionMode
}

func (r *buckleySubagentRunner) ensureModelManagerForModel(modelID string) (*config.Config, *model.Manager, error) {
	if r == nil {
		return nil, nil, fmt.Errorf("subagent runner unavailable")
	}
	r.mu.Lock()
	cfg := r.cfg
	mgr := r.modelMgr
	r.mu.Unlock()
	if mgr != nil {
		return cfg, mgr, nil
	}

	r.initModelMu.Lock()
	defer r.initModelMu.Unlock()

	r.mu.Lock()
	cfg = r.cfg
	mgr = r.modelMgr
	r.mu.Unlock()
	if mgr != nil {
		return cfg, mgr, nil
	}

	if cfg == nil {
		loaded, err := config.Load()
		if err != nil {
			return nil, nil, fmt.Errorf("load config for in-process worker: %w", err)
		}
		cfg = loaded
	}
	created, err := model.NewManager(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("create model manager for in-process worker: %w", err)
	}
	if strings.TrimSpace(modelID) != "" {
		err = created.InitializeForModels([]string{modelID})
	} else {
		err = created.Initialize()
	}
	if err != nil {
		return nil, nil, fmt.Errorf("initialize model manager for in-process worker: %w", err)
	}

	r.mu.Lock()
	if r.cfg == nil {
		r.cfg = cfg
	} else {
		cfg = r.cfg
	}
	if r.modelMgr == nil {
		r.modelMgr = created
	} else {
		created = r.modelMgr
	}
	r.mu.Unlock()
	return cfg, created, nil
}

type inProcScopeGuard struct {
	pathMu       sync.Mutex
	pathLocks    map[string]*sync.Mutex
	workDir      string
	sess         *overlay.Session
	allowedRel   map[string]bool
	dirPrefixes  []string
	pathFilter   func(rel string) error
	onScopeFault func(rel, msg string)
}

func newInProcScopeGuard(workDir string, claims []string, sess *overlay.Session) EditGuard {
	absWorkDir := strings.TrimSpace(workDir)
	if absWorkDir != "" {
		if resolved, err := filepath.Abs(absWorkDir); err == nil {
			absWorkDir = resolved
		}
	}
	g := &inProcScopeGuard{
		workDir:    absWorkDir,
		sess:       sess,
		allowedRel: make(map[string]bool, len(claims)),
	}
	for _, raw := range claims {
		target := strings.TrimSpace(raw)
		if idx := strings.Index(target, "::decl:"); idx >= 0 {
			target = target[:idx]
		}
		target = strings.TrimSpace(strings.TrimPrefix(filepath.ToSlash(filepath.Clean(target)), "./"))
		if target == "" || target == "." {
			continue
		}
		g.allowedRel[target] = true
		g.dirPrefixes = append(g.dirPrefixes, target+"/")
	}
	return g
}

func (g *inProcScopeGuard) normalizeRel(absPath string) (string, error) {
	if g == nil {
		return "", nil
	}
	live := absPath
	if g.sess != nil {
		if mapped, ok := g.sess.HostPathToLive(absPath); ok {
			live = mapped
		}
	}
	if g.workDir == "" {
		return filepath.ToSlash(filepath.Clean(live)), nil
	}
	absTarget, err := filepath.Abs(live)
	if err != nil {
		return "", fmt.Errorf("inproc scope: resolve %q: %w", absPath, err)
	}
	resolvedWorkDir, err := filepath.EvalSymlinks(g.workDir)
	if err != nil {
		return "", fmt.Errorf("inproc scope: resolve workdir %q: %w", g.workDir, err)
	}
	resolvedWorkDir, err = filepath.Abs(resolvedWorkDir)
	if err != nil {
		return "", fmt.Errorf("inproc scope: resolve workdir %q: %w", g.workDir, err)
	}

	// Resolve the target itself, or the nearest existing ancestor for a new
	// path. Keep the non-existent suffix so symlinked ancestors are still
	// reflected in the final path check.
	candidate := absTarget
	var suffix []string
	var resolvedTarget string
	for {
		resolvedTarget, err = filepath.EvalSymlinks(candidate)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("inproc scope: resolve target %q: %w", absPath, err)
		}
		if info, lstatErr := os.Lstat(candidate); lstatErr == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("inproc scope: unresolved symlink in target %q", absPath)
		}
		parent := filepath.Dir(candidate)
		if parent == candidate {
			return "", fmt.Errorf("inproc scope: cannot resolve target %q", absPath)
		}
		suffix = append(suffix, filepath.Base(candidate))
		candidate = parent
	}
	for i := len(suffix) - 1; i >= 0; i-- {
		resolvedTarget = filepath.Join(resolvedTarget, suffix[i])
	}
	rel, err := filepath.Rel(resolvedWorkDir, resolvedTarget)
	if err != nil {
		return "", fmt.Errorf("inproc scope: rel %q: %w", absPath, err)
	}
	relSlash := filepath.ToSlash(filepath.Clean(rel))
	if relSlash == ".." || strings.HasPrefix(relSlash, "../") {
		return "", fmt.Errorf("inproc scope: path %q escapes workdir", absPath)
	}
	return relSlash, nil
}

func (g *inProcScopeGuard) checkRel(rel string) error {
	if g == nil {
		return nil
	}
	if len(g.allowedRel) == 0 {
		if g.pathFilter != nil {
			if err := g.pathFilter(rel); err != nil {
				if g.onScopeFault != nil {
					g.onScopeFault(rel, err.Error())
				}
				return err
			}
		}
		return nil
	}
	if g.allowedRel[rel] {
		if g.pathFilter != nil {
			if err := g.pathFilter(rel); err != nil {
				if g.onScopeFault != nil {
					g.onScopeFault(rel, err.Error())
				}
				return err
			}
		}
		return nil
	}
	for _, prefix := range g.dirPrefixes {
		if strings.HasPrefix(rel, prefix) {
			if g.pathFilter != nil {
				if err := g.pathFilter(rel); err != nil {
					if g.onScopeFault != nil {
						g.onScopeFault(rel, err.Error())
					}
					return err
				}
			}
			return nil
		}
	}
	err := fmt.Errorf("inproc scope: path %q outside claimed resources", rel)
	if g.onScopeFault != nil {
		g.onScopeFault(rel, err.Error())
	}
	return err
}

func adversarialRoleFilter(role string) func(rel string) error {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "red":
		return func(rel string) error {
			norm := filepath.ToSlash(strings.TrimSpace(rel))
			if strings.HasSuffix(norm, "_test.go") {
				return nil
			}
			return fmt.Errorf("adversarial red role may only modify *_test.go files (got %q)", norm)
		}
	case "blue":
		return func(rel string) error {
			norm := filepath.ToSlash(strings.TrimSpace(rel))
			if strings.HasSuffix(norm, "_test.go") {
				return fmt.Errorf("adversarial blue role may not modify *_test.go files (got %q)", norm)
			}
			return nil
		}
	default:
		return nil
	}
}

func profileWriteFilter(workerEnv map[string]string) func(rel string) error {
	target := strings.TrimSpace(workerEnv["BUCKLEY_WORKER_PROFILE"])
	if target == "" {
		target = strings.TrimSpace(workerEnv["BUCKLEY_WORKER_ROLE"])
	}
	prof, ok := pkgeusocia.ResolveWorkerProfile(target)
	if !ok || prof.WriteScope == "" || prof.WriteScope == pkgeusocia.ProfileWriteCode {
		return nil
	}
	scope := prof.WriteScope
	return func(rel string) error {
		return pkgeusocia.CheckProfileWritePath(scope, rel)
	}
}

func combinePathFilters(filters ...func(rel string) error) func(rel string) error {
	var active []func(rel string) error
	for _, fn := range filters {
		if fn != nil {
			active = append(active, fn)
		}
	}
	if len(active) == 0 {
		return nil
	}
	if len(active) == 1 {
		return active[0]
	}
	return func(rel string) error {
		for _, fn := range active {
			if err := fn(rel); err != nil {
				return err
			}
		}
		return nil
	}
}

func (g *inProcScopeGuard) acquirePathLocks(rels []string) func() error {
	if g == nil || len(rels) == 0 {
		return func() error { return nil }
	}
	unique := make([]string, 0, len(rels))
	seen := make(map[string]struct{}, len(rels))
	for _, raw := range rels {
		key := filepath.ToSlash(filepath.Clean(raw))
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		unique = append(unique, key)
	}
	sort.Strings(unique)

	locks := make([]*sync.Mutex, len(unique))
	g.pathMu.Lock()
	if g.pathLocks == nil {
		g.pathLocks = make(map[string]*sync.Mutex, len(unique))
	}
	for i, key := range unique {
		m, ok := g.pathLocks[key]
		if !ok {
			m = &sync.Mutex{}
			g.pathLocks[key] = m
		}
		locks[i] = m
	}
	g.pathMu.Unlock()

	for _, m := range locks {
		m.Lock()
	}
	return sync.OnceValue(func() error {
		for i := len(locks) - 1; i >= 0; i-- {
			locks[i].Unlock()
		}
		return nil
	})
}

func (g *inProcScopeGuard) LockEdit(absPath string) (func() error, error) {
	rel, err := g.normalizeRel(absPath)
	if err != nil {
		return nil, err
	}
	if err := g.checkRel(rel); err != nil {
		return nil, err
	}
	return g.acquirePathLocks([]string{rel}), nil
}

func (g *inProcScopeGuard) LockFiles(paths []string) (func() error, error) {
	rels := make([]string, 0, len(paths))
	for _, p := range paths {
		rel, err := g.normalizeRel(p)
		if err != nil {
			return nil, err
		}
		if err := g.checkRel(rel); err != nil {
			return nil, err
		}
		rels = append(rels, rel)
	}
	return g.acquirePathLocks(rels), nil
}

func (g *inProcScopeGuard) ValidateEdit(absPath, _, _ string) error {
	rel, err := g.normalizeRel(absPath)
	if err != nil {
		return err
	}
	return g.checkRel(rel)
}

var inProcToolDefCache sync.Map // map[string]map[string]any

func cachedInProcToolDef(t inProcTool) map[string]any {
	name := t.Name()
	if cached, ok := inProcToolDefCache.Load(name); ok {
		return cached.(map[string]any)
	}
	var paramsVal any = t.Parameters()
	if raw, err := json.Marshal(paramsVal); err == nil {
		var paramsMap map[string]any
		if uerr := json.Unmarshal(raw, &paramsMap); uerr == nil && paramsMap != nil {
			paramsVal = paramsMap
		}
	}
	def := map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        name,
			"description": t.Description(),
			"parameters":  paramsVal,
		},
	}
	actual, _ := inProcToolDefCache.LoadOrStore(name, def)
	return actual.(map[string]any)
}

func inProcPromptCacheKey(swarmID, roleLabel string, entityMode bool) string {
	scope := strings.TrimSpace(swarmID)
	if scope == "" {
		scope = "default"
	}
	role := strings.TrimSpace(roleLabel)
	if role == "" {
		role = "worker"
	}
	modeTag := "file"
	if entityMode {
		modeTag = "entity"
	}
	return "swarm:" + scope + ":" + role + ":" + modeTag
}

type localPathLock struct {
	mu   sync.Mutex
	refs int
}

type inProcOverlayGuard struct {
	root         string
	worker       *graft.Worker
	sess         *overlay.Session
	pathMu       sync.Mutex
	pathLocks    map[string]*localPathLock
	pathFilter   func(rel string) error
	onScopeFault func(rel, msg string)
}

func newInProcOverlayGuard(workDir string, worker, snapshotWorker *graft.Worker, sess *overlay.Session) EditGuard {
	active := worker
	if sess != nil && sess.Backend() == overlay.BackendSnapshotDir && snapshotWorker != nil {
		active = snapshotWorker
	}
	if active == nil {
		return nil
	}
	root := workDir
	if sess != nil && sess.Backend() == overlay.BackendSnapshotDir {
		root = sess.Root()
	}
	return &inProcOverlayGuard{
		root:      root,
		worker:    active,
		sess:      sess,
		pathLocks: make(map[string]*localPathLock),
	}
}

func (g *inProcOverlayGuard) mapTarget(absPath string) (string, string, error) {
	if g == nil || g.worker == nil {
		return absPath, absPath, nil
	}
	live := absPath
	if g.sess != nil && g.sess.Backend() != overlay.BackendSnapshotDir {
		if mapped, ok := g.sess.HostPathToLive(absPath); ok {
			live = mapped
		}
	}
	rel := live
	if base := strings.TrimSpace(g.root); base != "" {
		if r, err := filepath.Rel(base, live); err == nil {
			rel = filepath.ToSlash(r)
		}
	} else {
		rel = filepath.ToSlash(live)
	}
	return live, rel, nil
}

func (g *inProcOverlayGuard) lockLocalPath(key string) func() {
	g.pathMu.Lock()
	if g.pathLocks == nil {
		g.pathLocks = make(map[string]*localPathLock)
	}
	entry := g.pathLocks[key]
	if entry == nil {
		entry = &localPathLock{}
		g.pathLocks[key] = entry
	}
	entry.refs++
	g.pathMu.Unlock()
	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		g.pathMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(g.pathLocks, key)
		}
		g.pathMu.Unlock()
	}
}

func (g *inProcOverlayGuard) notifyFaultIfOutOfScope(rel string, err error) {
	if err != nil && g.onScopeFault != nil {
		g.onScopeFault(rel, err.Error())
	}
}

func (g *inProcOverlayGuard) LockEdit(absPath string) (func() error, error) {
	mapped, rel, err := g.mapTarget(absPath)
	if err != nil {
		return nil, err
	}
	if g.pathFilter != nil {
		if ferr := g.pathFilter(rel); ferr != nil {
			g.notifyFaultIfOutOfScope(rel, ferr)
			return nil, ferr
		}
	}
	if g.sess != nil {
		// Isolated worker overlay: enforce claim validation without grabbing
		// workspace-wide Graft filesystem locks on every edit_file.
		if verr := g.worker.ValidateEdit(mapped, "", ""); verr != nil {
			g.notifyFaultIfOutOfScope(rel, verr)
			return nil, verr
		}
		unlock := g.lockLocalPath(mapped)
		return sync.OnceValue(func() error {
			unlock()
			return nil
		}), nil
	}
	unlock, lerr := g.worker.LockEdit(mapped)
	if lerr != nil {
		g.notifyFaultIfOutOfScope(rel, lerr)
		return nil, lerr
	}
	return unlock, nil
}

func (g *inProcOverlayGuard) LockFiles(paths []string) (func() error, error) {
	if g == nil || g.worker == nil {
		return func() error { return nil }, nil
	}
	mapped := make([]string, 0, len(paths))
	for _, p := range paths {
		m, rel, err := g.mapTarget(p)
		if err != nil {
			return nil, err
		}
		if g.pathFilter != nil {
			if ferr := g.pathFilter(rel); ferr != nil {
				g.notifyFaultIfOutOfScope(rel, ferr)
				return nil, ferr
			}
		}
		mapped = append(mapped, m)
	}
	if g.sess != nil {
		for _, m := range mapped {
			if verr := g.worker.ValidateEdit(m, "", ""); verr != nil {
				g.notifyFaultIfOutOfScope(m, verr)
				return nil, verr
			}
		}
		sorted := slices.Clone(mapped)
		sort.Strings(sorted)
		var locked []func()
		var prev string
		for _, m := range sorted {
			if m == prev && len(locked) > 0 {
				continue
			}
			prev = m
			locked = append(locked, g.lockLocalPath(m))
		}
		return sync.OnceValue(func() error {
			for i := len(locked) - 1; i >= 0; i-- {
				locked[i]()
			}
			return nil
		}), nil
	}
	return g.worker.LockFiles(mapped)
}

func (g *inProcOverlayGuard) ValidateEdit(absPath, before, after string) error {
	mapped, rel, err := g.mapTarget(absPath)
	if err != nil {
		return err
	}
	if g.pathFilter != nil {
		if ferr := g.pathFilter(rel); ferr != nil {
			g.notifyFaultIfOutOfScope(rel, ferr)
			return ferr
		}
	}
	verr := g.worker.ValidateEdit(mapped, before, after)
	if verr != nil {
		g.notifyFaultIfOutOfScope(rel, verr)
	}
	return verr
}

// Cache only immutable names. Each worker still gets its own tools, scope,
// overlay, and verification environment.
type inProcToolNames struct {
	allowed, sorted               []string
	batchVerify, verify, escalate bool
}

func (batch *swarmOverlayBatch) inProcToolNames(request subagent.Request, env map[string]string) []string {
	names := request.AllowedTools
	if names == nil {
		names = defaultInProcImplementerTools
	}
	batchVerify := strings.EqualFold(strings.TrimSpace(env["BUCKLEY_VERIFY_MODE"]), "batch")
	verify := !batchVerify && strings.TrimSpace(request.VerificationCommand) != ""
	escalate := strings.EqualFold(strings.TrimSpace(env["BUCKLEY_ON_SCOPE_FAULT"]), "escalate")
	if batch != nil {
		batch.mu.Lock()
		defer batch.mu.Unlock()
		for _, set := range batch.toolNameSets {
			if set.batchVerify == batchVerify && set.verify == verify && set.escalate == escalate && slices.Equal(set.allowed, names) {
				return set.sorted
			}
		}
	}
	sorted := make([]string, 0, len(names)+2)
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name != "" && !(batchVerify && name == "run_verification") {
			sorted = append(sorted, name)
		}
	}
	if verify {
		sorted = append(sorted, "run_verification")
	}
	if escalate {
		sorted = append(sorted, "escalate")
	}
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	if batch != nil && len(batch.toolNameSets) < 16 {
		batch.toolNameSets = append(batch.toolNameSets, inProcToolNames{
			allowed: slices.Clone(names), sorted: sorted, batchVerify: batchVerify, verify: verify, escalate: escalate,
		})
	}
	return sorted
}

func applyPolyglotVerifyCacheEnv(env map[string]string, slotTmpDir string) map[string]string {
	if strings.TrimSpace(slotTmpDir) == "" {
		return env
	}
	cacheDirs := map[string]string{
		"TMPDIR":         slotTmpDir,
		"RUFF_CACHE_DIR": filepath.Join(slotTmpDir, "ruff-cache"),
		"MYPY_CACHE_DIR": filepath.Join(slotTmpDir, "mypy-cache"),
	}
	for key, value := range cacheDirs {
		if strings.TrimSpace(env[key]) != "" || strings.TrimSpace(os.Getenv(key)) != "" {
			continue
		}
		if env == nil {
			env = make(map[string]string, len(cacheDirs))
		}
		env[key] = value
	}
	return env
}

func buildInProcTools(
	workDir string,
	sess *overlay.Session,
	guard EditGuard,
	request subagent.Request,
	batch *swarmOverlayBatch,
	workerEnv map[string]string,
) (map[string]inProcTool, []map[string]any, func(), error) {
	cleanupFns := make([]func(), 0, 2)
	runCleanup := func() {
		for i := len(cleanupFns) - 1; i >= 0; i-- {
			cleanupFns[i]()
		}
	}

	sortedNames := batch.inProcToolNames(request, workerEnv)
	workerID := strings.TrimSpace(workerEnv["BUCKLEY_WORKER_ID"])
	if workerID == "" {
		workerID = strings.TrimSpace(request.TaskID)
	}
	swarmID := strings.TrimSpace(workerEnv["BUCKLEY_SWARM_ID"])
	if swarmID == "" && batch != nil {
		swarmID = batch.swarmID
	}
	scratchNS := strings.TrimSpace(workerEnv["BUCKLEY_SCRATCH_NAMESPACE"])
	if scratchNS == "" && batch != nil {
		scratchNS = strings.TrimSpace(batch.scratchNamespace)
	}
	if scratchNS == "" {
		scratchNS = swarmID
	}

	var goTmpDir string
	var verifyEnv map[string]string
	tools := make(map[string]inProcTool, len(sortedNames))
	defs := make([]map[string]any, 0, len(sortedNames))

	for _, name := range sortedNames {
		t := instantiateInProcTool(name)
		if t == nil {
			runCleanup()
			return nil, nil, nil, fmt.Errorf("inproc tool %q is unsupported", name)
		}
		if w, ok := t.(interface{ SetWorkDir(string) }); ok {
			w.SetWorkDir(workDir)
		}
		if sess != nil {
			if osAware, ok := t.(interface{ SetOverlaySession(*overlay.Session) }); ok {
				osAware.SetOverlaySession(sess)
			}
		}
		if guard != nil {
			if egAware, ok := t.(interface{ SetEditGuard(EditGuard) }); ok {
				egAware.SetEditGuard(guard)
			}
			switch concrete := t.(type) {
			case *EditFileTool:
				concrete.Guard = guard
			case *EditDeclTool:
				concrete.Guard = guard
			case *BatchEditDeclsTool:
				concrete.Guard = guard
			}
		}
		switch concrete := t.(type) {
		case *ScratchPutTool:
			if batch != nil && batch.scratchStore != nil {
				concrete.DirectStore = batch.scratchStore
				concrete.DirectSwarmID = scratchNS
				concrete.DirectWorkerID = workerID
			}
		case *ScratchQueryTool:
			if batch != nil && batch.scratchStore != nil {
				concrete.DirectStore = batch.scratchStore
				concrete.DirectSwarmID = scratchNS
			}
		case *RequestScopeTool:
			concrete.DirectWorkerID = workerID
			if batch != nil && batch.signalFn != nil {
				concrete.DirectSignalFn = batch.signalFn
			}
		case *escalateTool:
			concrete.DirectWorkerID = workerID
			if batch != nil && batch.signalFn != nil {
				concrete.DirectSignalFn = batch.signalFn
			}
		case *spawnWorkerTool:
			concrete.DirectWorkerID = workerID
			if batch != nil {
				concrete.DirectAddWorkersFn = batch.addWorkersFn
			}
		case *WorkspaceVerificationTool:
			if strings.TrimSpace(request.VerificationCommand) != "" {
				concrete.SetDeclaredCommand(request.VerificationCommand)
			}
			if batch != nil && strings.TrimSpace(batch.verificationWrapper) != "" {
				_ = concrete.SetWrapper(batch.verificationWrapper)
			}
			verifyEnv = mergeInProcVerifyEnv(workerEnv, batch)
			if batch != nil && batch.cargoTargetPool != nil && verifyEnv["CARGO_TARGET_DIR"] == "" && strings.TrimSpace(os.Getenv("CARGO_TARGET_DIR")) == "" {
				cargoDir, releaseCargo, cerr := batch.acquireCargoTargetDir()
				if cerr != nil {
					runCleanup()
					return nil, nil, nil, fmt.Errorf("create inproc CARGO_TARGET_DIR: %w", cerr)
				}
				if releaseCargo != nil {
					cleanupFns = append(cleanupFns, releaseCargo)
				}
				if verifyEnv == nil {
					verifyEnv = make(map[string]string, 1)
				}
				verifyEnv["CARGO_TARGET_DIR"] = cargoDir
			}
			if sess != nil && sess.Backend() == overlay.BackendCells {
				concrete.SetCommandExecutor(sess.ExecCommand)
				if len(verifyEnv) > 0 {
					concrete.SetEnv(verifyEnv)
				}
			} else if sess != nil {
				concrete.SetCommandWrapper(sess.WrapCommand)
				if goTmpDir == "" {
					dir, release, err := batch.acquireVerifyTmpDir()
					if err != nil {
						runCleanup()
						return nil, nil, nil, fmt.Errorf("create inproc GOTMPDIR: %w", err)
					}
					goTmpDir = dir
					if release != nil {
						cleanupFns = append(cleanupFns, release)
					}
				}
				if verifyEnv == nil {
					verifyEnv = make(map[string]string, 1)
				}
				verifyEnv["GOTMPDIR"] = goTmpDir
				verifyEnv = applyPolyglotVerifyCacheEnv(verifyEnv, goTmpDir)
				concrete.SetEnv(verifyEnv)
			} else if len(verifyEnv) > 0 {
				concrete.SetEnv(verifyEnv)
			}
		}
		tools[name] = t
		defs = append(defs, cachedInProcToolDef(t))
	}

	return tools, defs, runCleanup, nil
}

func instantiateInProcTool(name string) inProcTool {
	switch name {
	case "read_file":
		return &ReadFileTool{}
	case "write_file":
		return &WriteFileTool{}
	case "edit_file":
		return &EditFileTool{}
	case "insert_text":
		return &InsertTextTool{}
	case "delete_lines":
		return &DeleteLinesTool{}
	case "apply_patch":
		return &PatchFileTool{}
	case "search_replace":
		return &SearchReplaceTool{}
	case "search_text":
		return &SearchTextTool{}
	case "find_files":
		return &FindFilesTool{}
	case "list_directory":
		return &ListDirectoryTool{}
	case "file_exists":
		return &FileExistsTool{}
	case "code_outline":
		return &CodeOutlineTool{}
	case "find_symbol":
		return &FindSymbolTool{}
	case "code_callgraph":
		return &CodeCallgraphTool{}
	case "code_refs":
		return &CodeRefsTool{}
	case "code_impact":
		return &CodeImpactTool{}
	case "get_function_signature":
		return &GetFunctionSignatureTool{}
	case "read_decl":
		return &ReadDeclTool{}
	case "edit_decl":
		return &EditDeclTool{}
	case "edit_decls":
		return &BatchEditDeclsTool{}
	case "scratch_put":
		return NewScratchPutTool()
	case "scratch_query":
		return NewScratchQueryTool()
	case "repo_recall":
		return NewRepoRecallTool()
	case "request_scope":
		return NewRequestScopeTool()
	case "escalate":
		return newEscalateTool()
	case "eusocia_check":
		return &eusociaCheckTool{}
	case "run_verification":
		return NewWorkspaceVerificationTool(&ShellCommandTool{})
	case "spawn_worker":
		return newSpawnWorkerTool()
	default:
		return nil
	}
}

type inProcConversationSink struct {
	conv *conversation.Conversation
}

func (s *inProcConversationSink) Append(msg model.Message) {
	if s == nil || s.conv == nil {
		return
	}
	switch msg.Role {
	case "assistant":
		if len(msg.ToolCalls) > 0 {
			s.conv.AddToolCallMessageWithContent(
				modelMessageText(msg.Content),
				msg.ToolCalls,
				msg.Reasoning,
				msg.ReasoningDetails,
			)
		} else if len(msg.ReasoningDetails) > 0 {
			s.conv.AddAssistantMessageWithReasoningDetails(modelMessageText(msg.Content), msg.Reasoning, msg.ReasoningDetails)
		} else if msg.Reasoning != "" {
			s.conv.AddAssistantMessageWithReasoning(modelMessageText(msg.Content), msg.Reasoning)
		} else {
			s.conv.AddAssistantMessage(modelMessageText(msg.Content))
		}
	case "tool":
		s.conv.AddToolResponseMessage(msg.ToolCallID, msg.Name, modelMessageText(msg.Content))
	case "user":
		s.conv.AddUserMessage(modelMessageText(msg.Content))
	}
}

func modelMessageText(content any) string {
	switch v := content.(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

type inProcModelCallerAdapter struct {
	mgr *model.Manager
}

func (a inProcModelCallerAdapter) Call(ctx context.Context, req model.ChatRequest, _ bool) (*model.ChatResponse, error) {
	return a.mgr.ChatCompletion(ctx, req)
}

type inProcToolDispatcherAdapter struct {
	tools            map[string]inProcTool
	folder           *diffCheckpointFolder
	stall            *inProcStallTracker
	verifySem        chan struct{}
	sess             *overlay.Session
	verifyTrain      *swarmVerifyTrain
	defaultVerifyCmd string
}

func (d inProcToolDispatcherAdapter) Dispatch(ctx context.Context, calls []model.ToolCall) ([]agentloop.ToolOutcome, error) {
	outcomes := make([]agentloop.ToolOutcome, len(calls))
	record := func(tc model.ToolCall, outcome agentloop.ToolOutcome) {
		if d.folder != nil {
			d.folder.RecordToolOutcome(tc.Function.Name, outcome)
		}
		if d.stall != nil {
			d.stall.RecordToolOutcome(tc.Function.Name, outcome)
		}
	}
	for i := 0; i < len(calls); {
		if inProcEffectClass(calls[i].Function.Name) == "readonly" {
			j := i + 1
			for j < len(calls) && inProcEffectClass(calls[j].Function.Name) == "readonly" {
				j++
			}
			if j-i >= 2 {
				var wg sync.WaitGroup
				wg.Add(j - i)
				for k := i; k < j; k++ {
					go func(idx int, tc model.ToolCall) {
						defer wg.Done()
						outcomes[idx] = dispatchInProcToolCall(ctx, d.tools, tc)
					}(k, calls[k])
				}
				wg.Wait()
				for k := i; k < j; k++ {
					record(calls[k], outcomes[k])
				}
				i = j
				continue
			}
		}
		if calls[i].Function.Name == "run_verification" && d.verifyTrain != nil && d.sess != nil {
			if changes, cerr := d.sess.Changes(); cerr == nil && len(changes) > 0 {
				cmdStr := extractVerificationCommandArg(calls[i].Function.Arguments, d.defaultVerifyCmd)
				if outcome, rode := d.verifyTrain.Submit(ctx, cmdStr, changes); rode {
					outcomes[i] = outcome
					record(calls[i], outcomes[i])
					i++
					continue
				}
			}
		}
		if calls[i].Function.Name == "run_verification" && d.verifySem != nil {
			select {
			case d.verifySem <- struct{}{}:
				outcomes[i] = dispatchInProcToolCall(ctx, d.tools, calls[i])
				<-d.verifySem
			case <-ctx.Done():
				msg := fmt.Sprintf("verification canceled while waiting for verify slot: %v", ctx.Err())
				outcomes[i] = agentloop.ToolOutcome{Content: msg, Error: msg, EffectClass: "modifying"}
			}
			record(calls[i], outcomes[i])
			i++
			continue
		}
		outcomes[i] = dispatchInProcToolCall(ctx, d.tools, calls[i])
		record(calls[i], outcomes[i])
		i++
	}
	return outcomes, nil
}

// inProcStallTracker tracks progress signals used for mid-run stall
// escalation to a fallback model. All methods are safe for concurrent use.
type inProcStallTracker struct {
	mu                        sync.Mutex
	consecutiveSameFailVerify int
	lastFailVerifyKey         string
	mutatingEdits             int
	lastWriteFailure          string
	turnsSinceMutation        int
}

func (t *inProcStallTracker) RecordTurn() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.turnsSinceMutation++
	t.mu.Unlock()
}

func (t *inProcStallTracker) RecordToolOutcome(toolName string, outcome agentloop.ToolOutcome) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if isMutatingInProcTool(toolName) {
		if outcome.Success {
			t.mutatingEdits++
			t.turnsSinceMutation = 0
		} else {
			detail := firstNonEmptyStr(outcome.Error, outcome.Stderr, outcome.Content, "tool reported failure")
			t.lastWriteFailure = fmt.Sprintf("%s: %.512s", toolName, detail)
		}
		return
	}
	if toolName != "run_verification" {
		return
	}
	failing := outcome.Error != "" || !outcome.Success || (outcome.VerificationObserved && !outcome.VerificationPassed)
	if outcome.Success && (!outcome.VerificationObserved || outcome.VerificationPassed) && outcome.Error == "" {
		t.consecutiveSameFailVerify = 0
		t.lastFailVerifyKey = ""
		return
	}
	if !failing {
		return
	}
	key := outcome.Content + "\x00" + outcome.Error + "\x00" + outcome.Stderr
	if key == t.lastFailVerifyKey && t.consecutiveSameFailVerify > 0 {
		t.consecutiveSameFailVerify++
	} else {
		t.lastFailVerifyKey = key
		t.consecutiveSameFailVerify = 1
	}
}

func (t *inProcStallTracker) checkWrites() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.mutatingEdits == 0 && t.lastWriteFailure != "" {
		return fmt.Errorf("inproc worker incomplete: all write attempts failed, last failure from %s", t.lastWriteFailure)
	}
	return nil
}

func (t *inProcStallTracker) ShouldEscalate(isReadOnlyProfile bool) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.consecutiveSameFailVerify >= 2 {
		return true
	}
	// 20 turns without a mutation: read-heavy workers inspecting several
	// source files before editing should not escalate prematurely at 10.
	return !isReadOnlyProfile && t.mutatingEdits == 0 && t.turnsSinceMutation >= 20
}

func preservesProviderReasoning(providerID string) bool {
	pid := strings.ToLower(strings.TrimSpace(providerID))
	return strings.Contains(pid, "anthropic") ||
		strings.Contains(pid, "google") ||
		strings.Contains(pid, "gemini") ||
		pid == "openai" ||
		strings.HasPrefix(pid, "openai/")
}

func hasOpaqueReasoningDetails(details []model.ReasoningDetail) bool {
	for _, d := range details {
		if strings.EqualFold(strings.TrimSpace(d.Format), "openai-responses-v1") {
			return true
		}
		if strings.Contains(strings.ToLower(strings.TrimSpace(d.Type)), "encrypted") {
			return true
		}
		if d.Signature != nil && strings.TrimSpace(*d.Signature) != "" {
			return true
		}
	}
	return false
}

// stripStaleInProcReasoning clears reasoning carried on older assistant
// messages before they are replayed to the provider. Anthropic, Google, and
// direct OpenAI Responses providers (plus any message carrying opaque or
// encrypted reasoning details, such as OpenRouter-routed OpenAI/Anthropic
// reasoning blocks) are left untouched because stripping them either violates
// replay requirements or mutates the prompt prefix and destroys KV-cache hits.
// The last assistant message keeps its reasoning, as does any
// contentless/toolless assistant message.
func stripStaleInProcReasoning(msgs []model.Message, providerID string) {
	if preservesProviderReasoning(providerID) {
		return
	}
	lastAssistant := -1
	for i := range msgs {
		if msgs[i].Role == "assistant" {
			lastAssistant = i
		}
	}
	for i := range msgs {
		if i == lastAssistant || msgs[i].Role != "assistant" {
			continue
		}
		if len(msgs[i].ToolCalls) == 0 && strings.TrimSpace(modelMessageText(msgs[i].Content)) == "" {
			continue
		}
		if hasOpaqueReasoningDetails(msgs[i].ReasoningDetails) {
			continue
		}
		msgs[i].Reasoning = ""
		msgs[i].ReasoningContent = false
		msgs[i].ReasoningDetails = nil
	}
}

func (r *buckleySubagentRunner) runInProcess(
	ctx context.Context,
	request subagent.Request,
	resolved subagent.ChildContract,
	workDir string,
	sess *overlay.Session,
	worker *graft.Worker,
	snapshotWorker *graft.Worker,
	batch *swarmOverlayBatch,
	workerEnv map[string]string,
	started func(pid int),
	commands <-chan subagent.CommandDelivery,
) (subagent.CapturedOutput, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if started != nil {
		started(os.Getpid())
	}
	maxElapsed := resolved.Budget.MaxElapsedSecond
	if maxElapsed <= 0 {
		maxElapsed = request.TimeoutSeconds
	}
	if maxElapsed > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(maxElapsed)*time.Second)
		defer cancel()
	}

	r.mu.Lock()
	factory := r.modelCallerFactory
	cfg := r.cfg
	ledger := r.ledger
	evStore := r.evidence
	r.mu.Unlock()

	var mgr *model.Manager
	var caller agentloop.ModelCaller
	if factory != nil {
		caller = factory(request.Model)
	}
	if caller == nil {
		var err error
		cfg, mgr, err = r.ensureModelManagerForModel(request.Model)
		if err != nil {
			return subagent.CapturedOutput{}, err
		}
		caller = inProcModelCallerAdapter{mgr: mgr}
	}

	guard := newInProcOverlayGuard(workDir, worker, snapshotWorker, sess)
	if guard == nil {
		guard = newInProcScopeGuard(workDir, request.WorkspaceClaims, sess)
	}
	combinedFilter := combinePathFilters(
		profileWriteFilter(workerEnv),
		adversarialRoleFilter(workerEnv["BUCKLEY_ADVERSARIAL_ROLE"]),
	)
	var faultOnce sync.Once
	var scopeFaultHandler func(rel, msg string)
	if strings.EqualFold(strings.TrimSpace(workerEnv["BUCKLEY_ON_SCOPE_FAULT"]), "escalate") && batch != nil && batch.signalFn != nil {
		wid := strings.TrimSpace(workerEnv["BUCKLEY_WORKER_ID"])
		sigFn := batch.signalFn
		scopeFaultHandler = func(rel, msg string) {
			if wid == "" {
				return
			}
			faultOnce.Do(func() {
				var resList []string
				if strings.TrimSpace(rel) != "" {
					resList = []string{rel}
				}
				_, _ = sigFn(context.Background(), wid, "escalate", msg, resList)
			})
		}
	}
	if og, ok := guard.(*inProcOverlayGuard); ok {
		og.pathFilter = combinedFilter
		og.onScopeFault = scopeFaultHandler
	} else if sg, ok := guard.(*inProcScopeGuard); ok {
		sg.pathFilter = combinedFilter
		sg.onScopeFault = scopeFaultHandler
	}
	tools, toolDefs, cleanupTools, err := buildInProcTools(workDir, sess, guard, request, batch, workerEnv)
	if err != nil {
		return subagent.CapturedOutput{}, err
	}
	defer cleanupTools()
	if cfg != nil {
		for _, name := range []string{"scratch_put", "scratch_query", "repo_recall"} {
			if setter, ok := tools[name].(interface{ SetScratchConfig(*config.ScratchConfig) }); ok {
				setter.SetScratchConfig(&cfg.Scratch)
			}
		}
	}

	roleLabel := strings.TrimSpace(workerEnv["BUCKLEY_WORKER_PROFILE"])
	if roleLabel == "" {
		roleLabel = strings.TrimSpace(workerEnv["BUCKLEY_WORKER_ROLE"])
	}
	entityMode := allResourcesAreDecls(request.WorkspaceClaims)
	if roleLabel == "" && entityMode {
		roleLabel = "entity_editor"
	}
	staticPrompt := buildCompactWorkerSystemPrompt(roleLabel, entityMode)
	if sp := strings.TrimSpace(request.SystemPrompt); sp != "" {
		staticPrompt = sp + "\n\n" + staticPrompt
	}
	workerContext := ""
	if len(request.WorkspaceClaims) > 0 {
		workerContext = "Claimed resources: " + strings.Join(request.WorkspaceClaims, ", ")
	}
	if vc := strings.TrimSpace(request.VerificationCommand); vc != "" && tools["run_verification"] != nil {
		line := "Declared verification command: " + vc
		if workerContext != "" {
			workerContext += "\n" + line
		} else {
			workerContext = line
		}
	}

	conv := conversation.New("inproc-" + resolved.RunID)
	conv.AddSystemMessage(staticPrompt)
	conv.AddUserMessage(buildCacheAlignedWorkerPrompt("", workerContext, strings.TrimSpace(request.Task)))
	basePrefixLen := len(conv.Messages)
	folder := newDiffCheckpointFolderFromEnv(workerEnv, sess != nil)

	govCfg := agentloop.DefaultConfig()
	if resolved.Budget.MaxToolCalls > 0 {
		govCfg.MaxToolCalls = resolved.Budget.MaxToolCalls
	}
	isReadOnlyProfile := false
	if prof, ok := pkgeusocia.ResolveWorkerProfile(roleLabel); ok && prof.WriteScope == pkgeusocia.ProfileWriteNone {
		isReadOnlyProfile = true
	}
	if !isReadOnlyProfile && hasAnyMutatingInProcTool(tools) && govCfg.MaxReadOnlyCalls == 0 {
		govCfg.ReadOnlyWarningAt = 40
		govCfg.ReadOnlyActionAt = 60
		govCfg.MaxReadOnlyCalls = 80
	}
	governor := agentloop.New(govCfg)

	var completionContract *agentloop.CompletionContract
	if tools["run_verification"] != nil && !isReadOnlyProfile && !strings.EqualFold(strings.TrimSpace(workerEnv["BUCKLEY_VERIFY_MODE"]), "batch") {
		cc := newInProcCompletionContract(strings.TrimSpace(request.VerificationCommand))
		completionContract = cc
	}

	reasoningCfg := inProcReasoningConfig(request.Effort)

	drainCommands := func() {
		if commands == nil {
			return
		}
		for {
			select {
			case delivery, ok := <-commands:
				if !ok {
					commands = nil
					return
				}
				content := strings.TrimSpace(delivery.Message.Content)
				if content == "" {
					delivery.Acknowledge(nil)
					continue
				}
				prefix := "Update from swarm coordinator"
				if delivery.Message.Kind == "steer" {
					prefix = "Priority steer from swarm coordinator"
				}
				conv.AddUserMessage(prefix + ":\n" + content)
				folder.RecordCoordinatorNote(prefix, content)
				delivery.Acknowledge(nil)
			default:
				return
			}
		}
	}

	swarmID := strings.TrimSpace(workerEnv["BUCKLEY_SWARM_ID"])
	if swarmID == "" && batch != nil {
		swarmID = batch.swarmID
	}
	scratchNS := strings.TrimSpace(workerEnv["BUCKLEY_SCRATCH_NAMESPACE"])
	if scratchNS == "" && batch != nil {
		scratchNS = strings.TrimSpace(batch.scratchNamespace)
	}
	if scratchNS == "" {
		scratchNS = swarmID
	}
	if swarmID == "" {
		swarmID = strings.TrimSpace(resolved.ParentSessionID)
	}
	promptCacheKey := inProcPromptCacheKey(swarmID, roleLabel, entityMode)
	activeModel := request.Model
	escalated := false
	fallbackModel := strings.TrimSpace(workerEnv["BUCKLEY_FALLBACK_MODEL"])
	stallTracker := &inProcStallTracker{}
	var cachedRoute model.ModelRoute
	if mgr != nil {
		if route, rErr := mgr.ResolveModelRoute(request.Model); rErr == nil {
			cachedRoute = route
		}
	}

	var batchVerifySem chan struct{}
	var batchVerifyTrain *swarmVerifyTrain
	if batch != nil {
		batchVerifySem = batch.verifySem
		batchVerifyTrain = batch.verifyTrain
	}

	ctrlCfg := agentloop.ControllerConfig{
		Governor:               governor,
		Watchdog:               agentloop.NewLoopWatchdog(),
		FoldContext: func(_ context.Context, reason string) error {
			folder.ForceFold(conv, sess, basePrefixLen, reason)
			return nil
		},
		AllowParallelToolBatch: true,
		StepCap:                resolved.StepCap,
		FinalizeOnStop:         true,
		MaxCostUSD:             resolved.Budget.MaxCostUSD,
		MaxModelRequests:       resolved.Budget.MaxModelRequests,
		CompletionContract:     completionContract,
		History:                &inProcConversationSink{conv: conv},
		RunLedger:              ledger,
		Evidence:               evStore,
		RunID:                  resolved.RunID,
		SessionID:              resolved.ParentSessionID,
		TaskID:                 request.TaskID,
		BuildRequest: func(_ context.Context, _ int) (model.ChatRequest, error) {
			drainCommands()
			stallTracker.RecordTurn()
			_ = folder.MaybeFold(conv, sess, basePrefixLen)
			if !escalated && fallbackModel != "" && fallbackModel != activeModel && stallTracker.ShouldEscalate(isReadOnlyProfile) {
				activeModel = fallbackModel
				escalated = true
				if mgr != nil {
					if route, rErr := mgr.ResolveModelRoute(activeModel); rErr == nil {
						cachedRoute = route
					}
				}
				folder.ForceFold(conv, sess, basePrefixLen, "Stalled on primary model; escalated mid-run to fallback model "+fallbackModel)
				governor.ResetRepeatWindow()
			}
			providerID := ""
			if mgr != nil {
				providerID = mgr.ProviderIDForModel(activeModel)
			}
			msgs := conv.ToModelMessages()
			stripStaleInProcReasoning(msgs, providerID)
			req := model.ChatRequest{
				Model:          activeModel,
				Messages:       msgs,
				Tools:          toolDefs,
				Reasoning:      reasoningCfg,
				PromptCache:    &model.PromptCache{Enabled: true},
				PromptCacheKey: promptCacheKey,
				Route:          cachedRoute,
			}
			if len(toolDefs) == 0 {
				req.ToolChoice = "none"
			}
			if len(toolDefs) > 0 && mgr != nil && mgr.SupportsParameterForRoute(cachedRoute, "parallel_tool_calls") {
				parallel := true
				req.ParallelToolCalls = &parallel
			}
			return req, nil
		},
		CallModel: caller,
		DispatchTools: inProcToolDispatcherAdapter{
			tools:            tools,
			folder:           folder,
			stall:            stallTracker,
			verifySem:        batchVerifySem,
			sess:             sess,
			verifyTrain:      batchVerifyTrain,
			defaultVerifyCmd: request.VerificationCommand,
		},
	}
	if mgr != nil {
		ctrlCfg.CostForUsage = func(usage model.Usage) (float64, error) {
			return mgr.CalculateCost(activeModel, usage)
		}
		ctrlCfg.ContextWindow = func(modelID string) int {
			if n, gerr := mgr.GetContextLength(modelID); gerr == nil && n > 0 {
				return n
			}
			return 0
		}
		ctrlCfg.ProviderID = mgr.ProviderIDForModel
	}

	ctrl, err := agentloop.NewController(ctrlCfg)
	if err != nil {
		return subagent.CapturedOutput{}, fmt.Errorf("create inproc controller: %w", err)
	}

	res, runErr := ctrl.Run(ctx)

	limit := r.outputSpoolLimit
	if limit <= 0 {
		limit = subagent.DefaultOutputSpoolLimit
	}
	answerText := ""
	if res != nil {
		answerText = strings.TrimSpace(modelMessageText(res.Message.Content))
		if answerText == "" {
			answerText = strings.TrimSpace(res.Content)
		}
		if answerText == "" && res.FinishReason != "" {
			answerText = fmt.Sprintf("[inproc stopped: %s]", res.FinishReason)
		}
	}
	var usage *agentcoord.WorkerUsage
	if res != nil {
		usage = &agentcoord.WorkerUsage{
			InputTokens:   res.Usage.PromptTokens,
			OutputTokens:  res.Usage.CompletionTokens,
			ModelRequests: res.ModelRequests,
			ToolCalls:     res.ToolCalls,
			Estimated:     res.Usage.Estimated,
		}
		PopulateWorkerUsageCost(usage, mgr, request.Model, res)
	}

	var capture subagent.CapturedOutput
	if int64(len(answerText)) <= int64(subagentOutputPreviewLimit) {
		capture = subagent.CapturedOutput{
			Preview:       answerText,
			Answer:        &answerText,
			ObservedBytes: int64(len(answerText)),
			CapturedBytes: int64(len(answerText)),
			LimitBytes:    limit,
			Usage:         usage,
		}
	} else {
		spool, spoolErr := newBoundedSubagentSpool(limit)
		if spoolErr != nil {
			return subagent.CapturedOutput{}, spoolErr
		}
		if answerText != "" {
			_, _ = spool.Write([]byte(answerText + "\n"))
		}
		var capErr error
		capture, capErr = spool.finish()
		if capErr != nil {
			_ = os.Remove(capture.SpoolPath)
			return subagent.CapturedOutput{}, capErr
		}
		capture.Usage = usage
		capture.Preview = answerText
		capture.Answer = &answerText
	}

	if runErr != nil {
		return capture, fmt.Errorf("inproc worker: %w", runErr)
	}
	if res != nil {
		if cErr := res.RequireConclusive(); cErr != nil {
			if errors.Is(cErr, context.Canceled) || errors.Is(cErr, context.DeadlineExceeded) {
				return capture, cErr
			}
			return capture, fmt.Errorf("inproc worker incomplete: %w", cErr)
		}
		if stopErr := inProcAbnormalStopError(res); stopErr != nil {
			return capture, stopErr
		}
	}
	if !isReadOnlyProfile {
		if status, incomplete := detectDeclaredIncompleteStatus(answerText); incomplete {
			return capture, fmt.Errorf("inproc worker declared incomplete status (%s)", status)
		}
		return capture, stallTracker.checkWrites()
	}
	return capture, nil
}

func newInProcCompletionContract(verificationCommand string) *agentloop.CompletionContract {
	cc := &agentloop.CompletionContract{
		RequirePostChangeVerification: true,
		AllowGraceVerification:        true,
		PromoteVerifiedStop:           true,
		MaxRepairAttempts:             1,
		TaskIntent:                    agentloop.MutationIntent,
	}
	if verificationCommand != "" {
		if argsJSON, err := json.Marshal(map[string]any{"command": verificationCommand}); err == nil {
			cc.AutoVerificationCall = &model.ToolCall{
				ID:       "auto-verify",
				Type:     "function",
				Function: model.FunctionCall{Name: "run_verification", Arguments: string(argsJSON)},
			}
		}
	}
	return cc
}

func inProcAbnormalStopError(res *agentloop.Result) error {
	if res == nil {
		return nil
	}
	abnormal := res.FinishReason == agentloop.FinishReasonLoopGuard ||
		res.FinishReason == agentloop.FinishReasonStepCap ||
		res.FinishReason == agentloop.FinishReasonEmptyChoices ||
		res.FinishReason == agentloop.FinishReasonInvalidCompletion ||
		res.GuardDecision.Stop ||
		strings.TrimSpace(res.Termination.Kind) != ""
	if !abnormal {
		return nil
	}
	kind := firstNonEmptyStr(res.Termination.Kind, res.GuardDecision.Kind, res.FinishReason, "stopped")
	reason := firstNonEmptyStr(res.Termination.Reason, res.GuardDecision.Reason, "worker stopped before completing task")
	return fmt.Errorf("inproc worker incomplete (%s): %s", kind, reason)
}

func dispatchInProcToolCall(ctx context.Context, tools map[string]inProcTool, tc model.ToolCall) agentloop.ToolOutcome {
	t := tools[tc.Function.Name]
	if t == nil {
		msg := fmt.Sprintf("Error: tool %s is not available in this worker", tc.Function.Name)
		return agentloop.ToolOutcome{Content: msg, Error: msg, EffectClass: "control"}
	}
	normalized, err := toolargs.NormalizeObject(tc.Function.Arguments)
	if err != nil {
		msg := fmt.Sprintf("Error: invalid tool arguments: %v", err)
		return agentloop.ToolOutcome{Content: msg, Error: err.Error(), EffectClass: "control"}
	}
	var params map[string]any
	if err := json.Unmarshal(normalized, &params); err != nil {
		msg := fmt.Sprintf("Error: invalid tool arguments: %v", err)
		return agentloop.ToolOutcome{Content: msg, Error: err.Error(), EffectClass: "control"}
	}

	var res *Result
	var execErr error
	if ctxExec, ok := t.(interface {
		ExecuteWithContext(context.Context, map[string]any) (*Result, error)
	}); ok {
		res, execErr = ctxExec.ExecuteWithContext(ctx, params)
	} else {
		res, execErr = t.Execute(params)
	}

	content := formatInProcToolOutput(res, execErr)
	success := execErr == nil && res != nil && res.Success
	errText := ""
	if execErr != nil {
		errText = execErr.Error()
	} else if res != nil {
		errText = res.Error
	}

	outcome := agentloop.ToolOutcome{
		Content:     content,
		Success:     success,
		Error:       errText,
		EffectClass: inProcEffectClass(tc.Function.Name),
	}
	if res != nil && res.Data != nil {
		if stderr, ok := res.Data["stderr"].(string); ok {
			outcome.Stderr = stderr
		}
	}
	if tc.Function.Name == "run_verification" {
		if reason := VerificationUnavailableReason(res); reason != "" {
			outcome.VerificationUnavailable = true
			outcome.VerificationUnavailableReason = reason
		} else if execErr != nil {
			outcome.VerificationUnavailable = true
			outcome.VerificationUnavailableReason = execErr.Error()
		} else {
			outcome.VerificationObserved = true
			outcome.VerificationPassed = success
		}
	} else if isMutatingInProcTool(tc.Function.Name) {
		outcome.StateObserved = true
		outcome.StateChanged = success
	}
	return outcome
}

func mergeInProcVerifyEnv(workerEnv map[string]string, batch *swarmOverlayBatch) map[string]string {
	var out map[string]string
	if len(workerEnv) > 0 {
		out = maps.Clone(workerEnv)
	}
	if batch != nil && batch.verifyChildGOMAXPROCS > 0 {
		_, hasWorkerSetting := out["GOMAXPROCS"]
		if !hasWorkerSetting {
			if out == nil {
				out = make(map[string]string, 1)
			}
			out["GOMAXPROCS"] = strconv.Itoa(batch.verifyChildGOMAXPROCS)
		}
	}
	return out
}

func inProcReasoningConfig(effort string) *model.ReasoningConfig {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "", "auto":
		return nil
	case "off", "none":
		disabled := false
		return &model.ReasoningConfig{Enabled: &disabled}
	default:
		return &model.ReasoningConfig{Effort: strings.TrimSpace(effort)}
	}
}

func inProcEffectClass(name string) string {
	if isMutatingInProcTool(name) || name == "run_verification" {
		return "modifying"
	}
	return "readonly"
}

func isMutatingInProcTool(name string) bool {
	switch name {
	case "write_file", "edit_file", "insert_text", "delete_lines", "apply_patch", "search_replace", "edit_decl", "edit_decls":
		return true
	default:
		return false
	}
}

func hasAnyMutatingInProcTool(tools map[string]inProcTool) bool {
	for name := range tools {
		if isMutatingInProcTool(name) {
			return true
		}
	}
	return false
}

func formatInProcToolOutput(res *Result, execErr error) string {
	if execErr != nil {
		return fmt.Sprintf("Error: %v", execErr)
	}
	if res == nil {
		return "No result"
	}
	const maxBytes = 24 * 1024
	payload := map[string]any{"success": res.Success}
	data := res.Data
	if res.ShouldAbridge && len(res.DisplayData) > 0 {
		data = res.DisplayData
	}
	if len(data) > 0 {
		payload["data"] = data
	}
	if res.Error != "" {
		payload["error"] = res.Error
	}
	raw, err := toon.New(false).Marshal(payload)
	if err != nil {
		raw, err = json.Marshal(payload)
		if err != nil {
			return fmt.Sprintf(`{"success":%t,"error":%q}`, res.Success, res.Error)
		}
	}
	if len(raw) <= maxBytes {
		return string(raw)
	}
	cut := maxBytes - 48
	if cut < 0 {
		cut = maxBytes
	}
	for cut > 0 && !utf8.Valid(raw[:cut]) {
		cut--
	}
	return string(raw[:cut]) + "\n... [output truncated]"
}

const (
	defaultContextFoldToolCalls = 0
	defaultMinFoldHistoryBytes  = 256 * 1024
	maxDiffCheckpointBytes      = 16 * 1024
	maxFoldDiagBytes            = 2 * 1024
	maxFoldCoordinatorNotes     = 8
)

type diffCheckpointFolder struct {
	mu                 sync.Mutex
	foldEveryToolCalls int
	minHistoryBytes    int
	turnWindow         int
	toolCallsSinceFold int
	turnsSinceFold     int
	lastFailureDiag    string
	coordinatorNotes   []string
	foldCount          int
}

func newDiffCheckpointFolderFromEnv(workerEnv map[string]string, _ bool) *diffCheckpointFolder {
	foldTools := defaultContextFoldToolCalls
	if raw := strings.TrimSpace(os.Getenv("BUCKLEY_CONTEXT_FOLD_TOOL_CALLS")); raw != "" {
		if n, err := parsePositiveOrZeroInt(raw); err == nil {
			foldTools = n
		}
	}
	if workerEnv != nil {
		if raw := strings.TrimSpace(workerEnv["BUCKLEY_CONTEXT_FOLD_TOOL_CALLS"]); raw != "" {
			if n, err := parsePositiveOrZeroInt(raw); err == nil {
				foldTools = n
			}
		}
	}
	minHistoryBytes := defaultMinFoldHistoryBytes
	if raw := strings.TrimSpace(os.Getenv("BUCKLEY_CONTEXT_FOLD_MIN_BYTES")); raw != "" {
		if n, err := parsePositiveOrZeroInt(raw); err == nil {
			minHistoryBytes = n
		}
	}
	if workerEnv != nil {
		if raw := strings.TrimSpace(workerEnv["BUCKLEY_CONTEXT_FOLD_MIN_BYTES"]); raw != "" {
			if n, err := parsePositiveOrZeroInt(raw); err == nil {
				minHistoryBytes = n
			}
		}
	}
	turnWindow := 0
	if workerEnv != nil {
		if raw := strings.TrimSpace(workerEnv["BUCKLEY_TURN_WINDOW"]); raw != "" {
			if n, err := parsePositiveOrZeroInt(raw); err == nil && n > 0 {
				turnWindow = n
			}
		}
	}
	return &diffCheckpointFolder{
		foldEveryToolCalls: foldTools,
		minHistoryBytes:    minHistoryBytes,
		turnWindow:         turnWindow,
	}
}

func conversationTailBytes(conv *conversation.Conversation, basePrefixLen int) int {
	if conv == nil || basePrefixLen < 0 || basePrefixLen >= len(conv.Messages) {
		return 0
	}
	total := 0
	for _, m := range conv.Messages[basePrefixLen:] {
		total += len(modelMessageText(m.Content)) + len(m.Reasoning)
		for _, tc := range m.ToolCalls {
			total += len(tc.Function.Name) + len(tc.Function.Arguments)
		}
	}
	return total
}

func parsePositiveOrZeroInt(raw string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, fmt.Errorf("empty")
	}
	var n int
	if _, err := fmt.Sscanf(trimmed, "%d", &n); err != nil {
		return 0, err
	}
	if n < 0 {
		n = 0
	}
	return n, nil
}

func (f *diffCheckpointFolder) RecordToolOutcome(toolName string, outcome agentloop.ToolOutcome) {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.toolCallsSinceFold++
	if toolName == "run_verification" {
		if outcome.VerificationObserved && outcome.VerificationPassed {
			f.lastFailureDiag = ""
			return
		}
		if outcome.VerificationObserved && !outcome.VerificationPassed || outcome.Error != "" || !outcome.Success {
			f.lastFailureDiag = boundFoldText(outcome.Content, maxFoldDiagBytes)
		}
		return
	}
	if isMutatingInProcTool(toolName) && strings.Contains(outcome.Content, "diagnostics") {
		f.lastFailureDiag = boundFoldText(outcome.Content, maxFoldDiagBytes)
	}
}

func (f *diffCheckpointFolder) RecordCoordinatorNote(prefix, content string) {
	if f == nil {
		return
	}
	text := strings.TrimSpace(prefix)
	if c := strings.TrimSpace(content); c != "" {
		if text != "" {
			text += ": " + c
		} else {
			text = c
		}
	}
	if text == "" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.coordinatorNotes = append(f.coordinatorNotes, boundFoldText(text, 512))
	if len(f.coordinatorNotes) > maxFoldCoordinatorNotes {
		f.coordinatorNotes = f.coordinatorNotes[len(f.coordinatorNotes)-maxFoldCoordinatorNotes:]
	}
}

func (f *diffCheckpointFolder) MaybeFold(conv *conversation.Conversation, sess *overlay.Session, basePrefixLen int) bool {
	if f == nil || conv == nil || basePrefixLen <= 0 || len(conv.Messages) <= basePrefixLen {
		return false
	}
	f.mu.Lock()
	f.turnsSinceFold++
	byTools := f.foldEveryToolCalls > 0 && f.toolCallsSinceFold >= f.foldEveryToolCalls
	byTurns := f.turnWindow > 0 && f.turnsSinceFold >= f.turnWindow
	f.mu.Unlock()
	if !byTools && !byTurns {
		return false
	}
	if f.minHistoryBytes > 0 && conversationTailBytes(conv, basePrefixLen) < f.minHistoryBytes {
		return false
	}

	return f.fold(conv, sess, basePrefixLen, "", false)
}

// ForceFold unconditionally folds history past basePrefixLen into a diff
// checkpoint carrying reason, even when MaybeFold's thresholds/diff gates
// would not fire. It preserves the prefix untouched for KV caching and
// returns true when a fold happened. Safe for concurrent use.
func (f *diffCheckpointFolder) ForceFold(conv *conversation.Conversation, sess *overlay.Session, basePrefixLen int, reason string) bool {
	if f == nil || conv == nil || basePrefixLen <= 0 || len(conv.Messages) <= basePrefixLen {
		return false
	}
	return f.fold(conv, sess, basePrefixLen, reason, true)
}

func (f *diffCheckpointFolder) fold(conv *conversation.Conversation, sess *overlay.Session, basePrefixLen int, reason string, forced bool) bool {
	var changes []overlay.FileChange
	if sess != nil {
		changes, _ = sess.Changes()
	}
	diffText := formatOverlayChangesUnifiedDiff(changes, maxDiffCheckpointBytes)

	f.mu.Lock()
	diag := f.lastFailureDiag
	if !forced && diffText == "" && diag == "" {
		f.mu.Unlock()
		return false
	}
	notes := append([]string(nil), f.coordinatorNotes...)
	foldNum := f.foldCount + 1
	f.toolCallsSinceFold = 0
	f.turnsSinceFold = 0
	f.foldCount = foldNum
	f.mu.Unlock()

	var b strings.Builder
	b.Grow(len(diffText) + len(diag) + len(reason) + 320)
	fmt.Fprintf(&b, "[DIFF CHECKPOINT #%d]\n", foldNum)
	b.WriteString("Previous intermediate tool chatter was folded. The system prompt and original task above remain authoritative.\n")
	if reason = strings.TrimSpace(reason); reason != "" {
		b.WriteString(reason)
		b.WriteByte('\n')
	}
	b.WriteString("\n")
	if diffText != "" {
		b.WriteString("Current overlay changes vs workspace base:\n```diff\n")
		b.WriteString(diffText)
		if !strings.HasSuffix(diffText, "\n") {
			b.WriteByte('\n')
		}
		b.WriteString("```\n")
	} else {
		b.WriteString("Current overlay changes: (none yet)\n")
	}
	if diag != "" {
		b.WriteString("\nLatest failing check/diagnostic:\n")
		b.WriteString(diag)
		b.WriteByte('\n')
	}
	if len(notes) > 0 {
		b.WriteString("\nCoordinator updates / granted scope:\n")
		for _, note := range notes {
			b.WriteString("- ")
			b.WriteString(note)
			b.WriteByte('\n')
		}
	}
	b.WriteString("\nContinue cleanly from this checkpoint toward completing and verifying the task.")

	prefix := make([]conversation.Message, basePrefixLen)
	copy(prefix, conv.Messages[:basePrefixLen])
	conv.Messages = prefix
	conv.TokenCount = 0
	for _, msg := range prefix {
		conv.TokenCount += msg.Tokens
	}
	conv.AddUserMessage(b.String())
	return true
}

func boundFoldText(raw string, maxBytes int) string {
	trimmed := strings.TrimSpace(raw)
	if maxBytes <= 0 || len(trimmed) <= maxBytes {
		return trimmed
	}
	keep := trimmed[len(trimmed)-maxBytes:]
	for len(keep) > 0 && !utf8.ValidString(keep) {
		keep = keep[1:]
	}
	return "... " + keep
}

func formatOverlayChangesUnifiedDiff(changes []overlay.FileChange, budget int) string {
	if len(changes) == 0 || budget <= 0 {
		return ""
	}
	sorted := cloneOverlayChanges(changes)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].RelPath < sorted[j].RelPath })

	var b strings.Builder
	for _, ch := range sorted {
		if b.Len() >= budget {
			break
		}
		beforeLines := overlayTextLines(string(ch.Base))
		afterLines := overlayTextLines(string(ch.After))
		if !ch.BaseExists {
			beforeLines = nil
		}
		if ch.Deleted {
			afterLines = nil
		}
		fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n@@ -1,%d +1,%d @@\n", ch.RelPath, ch.RelPath, len(beforeLines), len(afterLines))
		for _, ln := range beforeLines {
			if b.Len() >= budget {
				break
			}
			b.WriteByte('-')
			b.WriteString(ln)
			b.WriteByte('\n')
		}
		for _, ln := range afterLines {
			if b.Len() >= budget {
				break
			}
			b.WriteByte('+')
			b.WriteString(ln)
			b.WriteByte('\n')
		}
	}
	out := b.String()
	if len(out) <= budget {
		return out
	}
	cut := budget - 32
	if cut < 0 {
		cut = budget
	}
	for cut > 0 && !utf8.ValidString(out[:cut]) {
		cut--
	}
	return out[:cut] + "\n... [diff truncated]"
}

func overlayTextLines(s string) []string {
	if s == "" {
		return nil
	}
	trimmed := strings.TrimSuffix(s, "\n")
	if trimmed == "" {
		return []string{""}
	}
	return strings.Split(trimmed, "\n")
}
