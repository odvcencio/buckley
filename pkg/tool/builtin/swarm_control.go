package builtin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"m31labs.dev/buckley/pkg/agentcoord"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/scratch"
)

const maxEnrichBytes = 16 * 1024

var maxSwarmEventTailBytes int64 = 4 << 20

// swarmSnapshotMinInterval coalesces rapid non-terminal state.json writes
// during concurrent launches/events.
const swarmSnapshotMinInterval = 100 * time.Millisecond

type swarmProgressWriterKey struct{}

// WithSwarmProgressWriter returns a context that receives live single-line
// human-readable progress events when swarm progress reporting is enabled.
func WithSwarmProgressWriter(ctx context.Context, w io.Writer) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if w == nil {
		return ctx
	}
	return context.WithValue(ctx, swarmProgressWriterKey{}, w)
}

func swarmProgressWriterFromContext(ctx context.Context) io.Writer {
	if ctx == nil {
		return nil
	}
	w, _ := ctx.Value(swarmProgressWriterKey{}).(io.Writer)
	return w
}

// SwarmControlDir resolves (without creating) the private per-repo, per-swarm
// control directory under UserCacheDir (or BUCKLEY_SWARM_CONTROL_DIR if set).
func SwarmControlDir(workDir, swarmID string) (string, error) {
	if err := validateSwarmID(swarmID); err != nil {
		return "", err
	}
	base, err := swarmControlRepoRoot(workDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(base, swarmID), nil
}

func swarmControlRepoRoot(workDir string) (string, error) {
	if override := strings.TrimSpace(os.Getenv("BUCKLEY_SWARM_CONTROL_DIR")); override != "" {
		abs, err := filepath.Abs(override)
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(abs, 0o700); err != nil {
			return "", err
		}
		return abs, nil
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		cacheDir = os.TempDir()
	}
	repoKey := "default"
	if strings.TrimSpace(workDir) != "" {
		abs, err := filepath.Abs(strings.TrimSpace(workDir))
		if err == nil {
			if real, rerr := filepath.EvalSymlinks(abs); rerr == nil {
				abs = real
			}
			sum := sha256.Sum256([]byte(abs))
			repoKey = hex.EncodeToString(sum[:8])
		}
	}
	return filepath.Join(cacheDir, "buckley", "swarms", repoKey), nil
}

func validateSwarmID(id string) error {
	if !swarmWorkerIDRegexp.MatchString(strings.TrimSpace(id)) || len(strings.TrimSpace(id)) > 48 {
		return fmt.Errorf("swarm_id must be 1..48 chars matching [A-Za-z0-9._-]")
	}
	return nil
}

func generateSwarmID() string {
	return "swarm_" + strings.ReplaceAll(uuid.NewString()[:13], "-", "")
}

// ListSwarms discovers swarms recorded for workDir (newest updated first).
func ListSwarms(workDir string, includeFinished bool) ([]SwarmSummary, error) {
	base, err := swarmControlRepoRoot(workDir)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]SwarmSummary, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(base, e.Name())
		snap, err := ReadSwarmStateFile(filepath.Join(dir, "state.json"))
		if err != nil {
			continue
		}
		terminal := snap.State == "completed" || snap.State == "failed" || snap.State == "aborted"
		if !includeFinished && terminal {
			continue
		}
		out = append(out, SwarmSummary{
			SwarmID:    snap.SwarmID,
			WorkDir:    snap.WorkDir,
			ControlDir: dir,
			SocketPath: snap.SocketPath,
			State:      snap.State,
			Paused:     snap.Paused,
			PID:        snap.PID,
			Workers:    len(snap.Workers),
			StartedAt:  snap.StartedAt,
			UpdatedAt:  snap.UpdatedAt,
		})
	}
	slices.SortFunc(out, func(a, b SwarmSummary) int {
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			if a.UpdatedAt.After(b.UpdatedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.SwarmID, b.SwarmID)
	})
	return out, nil
}

// ResolveSwarmDir locates the control directory for swarmID (or the sole active
// swarm for workDir when swarmID is empty).
func ResolveSwarmDir(workDir, swarmID string) (string, error) {
	swarmID = strings.TrimSpace(swarmID)
	if swarmID != "" {
		dir, err := SwarmControlDir(workDir, swarmID)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(dir); err != nil {
			return "", fmt.Errorf("swarm %q not found (%w)", swarmID, err)
		}
		return dir, nil
	}
	active, err := ListSwarms(workDir, false)
	if err != nil {
		return "", err
	}
	if len(active) == 0 {
		return "", fmt.Errorf("no active swarm found for %s", workDir)
	}
	if len(active) > 1 {
		ids := make([]string, len(active))
		for i, s := range active {
			ids[i] = s.SwarmID
		}
		return "", fmt.Errorf("multiple active swarms (%s); specify swarm_id explicitly", strings.Join(ids, ", "))
	}
	return active[0].ControlDir, nil
}

func ReadSwarmStateFile(path string) (SwarmStateSnapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return SwarmStateSnapshot{}, err
	}
	var snap SwarmStateSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return SwarmStateSnapshot{}, err
	}
	for i := range snap.Workers {
		workerID := snap.Workers[i].ID
		if !strings.Contains(snap.Workers[i].Answer, "truncated in state snapshot") || !swarmWorkerIDRegexp.MatchString(workerID) || workerID == "." || workerID == ".." {
			continue
		}
		answer, err := os.ReadFile(filepath.Join(filepath.Dir(path), "answers", workerID+".txt"))
		if err == nil {
			snap.Workers[i].Answer = string(answer)
		}
	}
	restoreSwarmStateFromDisk(&snap)
	return snap, nil
}

func ReadSwarmResumeFile(controlDir string) (swarmResumeSnapshot, error) {
	var snap swarmResumeSnapshot
	if raw, err := os.ReadFile(filepath.Join(controlDir, "resume.json.zst")); err == nil {
		if err := decodeJSONZstd(raw, &snap); err != nil {
			return swarmResumeSnapshot{}, err
		}
		return snap, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return swarmResumeSnapshot{}, err
	}
	data, err := os.ReadFile(filepath.Join(controlDir, "resume.json"))
	if err != nil {
		return swarmResumeSnapshot{}, err
	}
	if err := json.Unmarshal(data, &snap); err != nil {
		return swarmResumeSnapshot{}, err
	}
	return snap, nil
}

// PrepareResumeParams loads <controlDir>/resume.json and injects its saved
// completion state back into a ready-to-execute swarm params map.
func PrepareResumeParams(workDir, swarmID string, overrides map[string]any) (map[string]any, error) {
	dir, err := ResolveSwarmDir(workDir, swarmID)
	if err != nil {
		return nil, err
	}
	resume, err := ReadSwarmResumeFile(dir)
	if err != nil {
		return nil, fmt.Errorf("read resume state: %w", err)
	}
	params := make(map[string]any, len(resume.Params)+len(overrides)+2)
	for k, v := range resume.Params {
		params[k] = v
	}
	for k, v := range overrides {
		if v != nil {
			params[k] = v
		}
	}
	params["action"] = "swarm"
	params["swarm_id"] = resume.SwarmID
	params["_resume_snapshot"] = resume
	return params, nil
}

// TailSwarmEvents reads new lines appended to events.jsonl since offset and
// returns the decoded events and updated byte offset.
func TailSwarmEvents(eventsPath string, offset int64) ([]swarmControlEvent, int64, error) {
	f, err := os.Open(eventsPath)
	if err != nil {
		return nil, offset, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, offset, err
	}
	if info.Size() <= offset {
		return nil, offset, nil
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, offset, err
	}
	buf, err := io.ReadAll(io.LimitReader(f, maxSwarmEventTailBytes))
	if err != nil {
		return nil, offset, err
	}
	nl := bytes.LastIndexByte(buf, '\n')
	if nl < 0 {
		return nil, offset, nil
	}
	chunk := buf[:nl+1]
	nextOffset := offset + int64(len(chunk))
	var out []swarmControlEvent
	for _, line := range bytes.Split(chunk, []byte{'\n'}) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var ev swarmControlEvent
		if json.Unmarshal(trimmed, &ev) == nil {
			out = append(out, ev)
		}
	}
	return out, nextOffset, nil
}

type SwarmSteerRequest struct {
	Target  string `json:"target"`
	Message string `json:"message"`
}

type SwarmEnrichRequest struct {
	Target    string   `json:"target"`
	Message   string   `json:"message,omitempty"`
	Files     []string `json:"files,omitempty"`
	Rehydrate bool     `json:"rehydrate,omitempty"`
}

type SwarmRedirectRequest struct {
	Target              string   `json:"target"`
	Task                string   `json:"task,omitempty"`
	Model               string   `json:"model,omitempty"`
	Resources           []string `json:"resources,omitempty"`
	VerificationCommand string   `json:"verification_command,omitempty"`
	MaxModelRequests    *int     `json:"max_model_requests,omitempty"`
	Restart             bool     `json:"restart,omitempty"`
}

type SwarmRecallRequest struct {
	Target    string `json:"target"`
	Reason    string `json:"reason,omitempty"`
	Requeue   bool   `json:"requeue,omitempty"`
	NoCascade bool   `json:"no_cascade,omitempty"`
}

type SwarmPauseRequest struct {
	Reason string `json:"reason,omitempty"`
}

type SwarmAddRequest struct {
	Workers []map[string]any `json:"workers"`
}

type SwarmAbortRequest struct {
	Reason string `json:"reason,omitempty"`
}

type SwarmControlActionResult struct {
	Success   bool               `json:"success"`
	Action    string             `json:"action"`
	SwarmID   string             `json:"swarm_id"`
	Targets   []int              `json:"targets,omitempty"`
	Added     []string           `json:"added,omitempty"`
	Restarted []int              `json:"restarted,omitempty"`
	Paused    bool               `json:"paused,omitempty"`
	Message   string             `json:"message,omitempty"`
	Snapshot  SwarmStateSnapshot `json:"snapshot,omitempty"`
	Error     string             `json:"error,omitempty"`
}

// SwarmControlClient sends operator control actions to a live swarm over its
// Unix domain socket.
type SwarmControlClient struct {
	controlDir string
	socketPath string
	httpClient *http.Client
}

func NewSwarmControlClient(controlDir string) (*SwarmControlClient, error) {
	snap, err := ReadSwarmStateFile(filepath.Join(controlDir, "state.json"))
	sock := ""
	if err == nil && strings.TrimSpace(snap.SocketPath) != "" {
		sock = snap.SocketPath
	} else {
		sock = filepath.Join(controlDir, "ctl.sock")
	}
	cli, err := NewSwarmControlClientFromSocket(sock)
	if err != nil {
		return nil, err
	}
	cli.controlDir = controlDir
	return cli, nil
}

func NewSwarmControlClientForSwarm(workDir, swarmID string) (*SwarmControlClient, string, error) {
	dir, err := ResolveSwarmDir(workDir, swarmID)
	if err != nil {
		return nil, "", err
	}
	cli, err := NewSwarmControlClient(dir)
	return cli, dir, err
}

func (c *SwarmControlClient) Status(ctx context.Context) (SwarmStateSnapshot, error) {
	var snap SwarmStateSnapshot
	if err := c.doJSON(ctx, http.MethodGet, "/v1/status", nil, &snap); err != nil {
		return SwarmStateSnapshot{}, err
	}
	return snap, nil
}

func (c *SwarmControlClient) Steer(ctx context.Context, req SwarmSteerRequest) (SwarmControlActionResult, error) {
	return c.postAction(ctx, "/v1/steer", req)
}

func (c *SwarmControlClient) Enrich(ctx context.Context, req SwarmEnrichRequest) (SwarmControlActionResult, error) {
	return c.postAction(ctx, "/v1/enrich", req)
}

func (c *SwarmControlClient) Redirect(ctx context.Context, req SwarmRedirectRequest) (SwarmControlActionResult, error) {
	return c.postAction(ctx, "/v1/redirect", req)
}

func (c *SwarmControlClient) Recall(ctx context.Context, req SwarmRecallRequest) (SwarmControlActionResult, error) {
	return c.postAction(ctx, "/v1/recall", req)
}

func (c *SwarmControlClient) Pause(ctx context.Context, req SwarmPauseRequest) (SwarmControlActionResult, error) {
	return c.postAction(ctx, "/v1/pause", req)
}

func (c *SwarmControlClient) Resume(ctx context.Context) (SwarmControlActionResult, error) {
	return c.postAction(ctx, "/v1/resume", struct{}{})
}

func (c *SwarmControlClient) Add(ctx context.Context, req SwarmAddRequest) (SwarmControlActionResult, error) {
	return c.postAction(ctx, "/v1/add", req)
}

func (c *SwarmControlClient) Abort(ctx context.Context, req SwarmAbortRequest) (SwarmControlActionResult, error) {
	return c.postAction(ctx, "/v1/abort", req)
}

func (c *SwarmControlClient) postAction(ctx context.Context, path string, body any) (SwarmControlActionResult, error) {
	var res SwarmControlActionResult
	if err := c.doJSON(ctx, http.MethodPost, path, body, &res); err != nil {
		return res, err
	}
	return res, nil
}

func (c *SwarmControlClient) doJSON(ctx context.Context, method, path string, reqBody, out any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://buckley.swarm"+path, bodyReader)
	if err != nil {
		return err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if out != nil && len(data) > 0 {
		_ = json.Unmarshal(data, out)
	}
	if resp.StatusCode >= 400 {
		var errEnv struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &errEnv) == nil && errEnv.Error != "" {
			return errors.New(errEnv.Error)
		}
		return fmt.Errorf("control server %s: status %d", path, resp.StatusCode)
	}
	return nil
}

type pkgLockCount struct {
	writers   int
	verifiers int
}

type swarmController struct {
	mu        sync.Mutex
	persistMu sync.Mutex // always acquired after mu, never before it

	// Snapshot and event persistence state, guarded by persistMu.
	lastSnapshotWrite time.Time
	pendingSnapshot   *SwarmStateSnapshot
	snapshotDirty     bool
	eventsFile        *os.File
	writtenAnswers    map[string]int

	swarmID    string
	workDir    string
	controlDir string
	socketPath string

	listener   net.Listener
	httpServer *http.Server

	coordinator agentcoord.Coordinator
	batch       *swarmOverlayBatch
	waitCtx     context.Context
	waitCancel  context.CancelFunc

	progressWriter io.Writer
	startedAt      time.Time
	finishedAt     *time.Time

	rawParams            map[string]any
	defaults             swarmDefaults
	hydrateDefault       bool
	handoffDefault       bool
	overlayEnabled       bool
	economy              bool
	defaultMaxRetries    int
	defaultFallbackModel string
	topIsolation         string
	maxRetriesCap        int
	autoCommitDefault    bool
	commitPush           bool
	commitPolicy         string
	pauseAfter           map[string]bool
	scaler               *swarmElasticScaler

	paused      bool
	pauseReason string
	aborted     bool
	abortReason string
	groupErr    string

	workers              []swarmWorker
	records              []swarmRecord
	depIndices           [][]int
	waivedDeps           map[int]map[int]bool
	launched             []bool
	done                 []bool
	succeeded            []bool
	failed               []bool
	recalled             []bool
	attempts             []int
	activeAttemptToken   []uint64
	nextToken            uint64
	rehydrateOnLaunch    []bool
	queuedUpdates        [][]string
	retryFeedback        []string
	attemptStarted       []time.Time
	workerPartialChanges [][]overlay.FileChange
	workerTaskIDs        []string

	workerPkgs     [][]string
	workerVerifies []bool
	activePkgs     map[string]pkgLockCount

	pending   []int
	running   int
	launching int

	faults        []SwarmFaultDigest
	pausedByFault map[int]string

	batchOverlay *overlay.OverlayReceipt
	commits      []swarmCommitSummary

	scratchMu       sync.Mutex
	scratchDir      string
	scratchNS       string
	externalScratch bool
	scratchStore    scratch.Store
	scratchGRPC     *scratch.GRPCServer
	scratchGRPCAddr string
	eventMu         sync.Mutex
	recentEvents    []swarmControlEvent
	eventNotifyCh   chan struct{}

	wakeCh     chan struct{}
	launchWake chan struct{}
}

func newSwarmController(
	swarmID, workDir, controlDir string,
	coordinator agentcoord.Coordinator,
	batch *swarmOverlayBatch,
	waitCtx context.Context,
	waitCancel context.CancelFunc,
	progressWriter io.Writer,
	rawParams map[string]any,
	defaults swarmDefaults,
	hydrateDefault, handoffDefault, overlayEnabled, economy bool,
	defaultMaxRetries int,
	defaultFallbackModel, topIsolation string,
	elastic swarmElasticConfig,
	autoCommitDefault, commitPush bool,
	commitPolicy string,
	pauseAfter map[string]bool,
	workers []swarmWorker,
	depIndices [][]int,
) (*swarmController, error) {
	if strings.TrimSpace(controlDir) == "" && strings.TrimSpace(swarmID) != "" {
		dir, err := SwarmControlDir(workDir, swarmID)
		if err != nil {
			return nil, err
		}
		controlDir = dir
	}
	if strings.TrimSpace(controlDir) != "" {
		if err := os.MkdirAll(controlDir, 0o700); err != nil {
			return nil, fmt.Errorf("create swarm control dir: %w", err)
		}
	}

	n := len(workers)
	records := make([]swarmRecord, n)
	workerPkgs := make([][]string, n)
	workerVerifies := make([]bool, n)
	pending := make([]int, n)
	attempts := make([]int, n)
	for i, w := range workers {
		records[i] = swarmRecord{
			Index:      w.index,
			Model:      w.model,
			ID:         w.id,
			Initiative: w.initiative,
			DependsOn:  w.dependsOn,
			Profile:    w.profile,
			Role:       w.role,
		}
		pkgs, ver := workerBuildPackageConflicts(w, economy)
		workerPkgs[i] = pkgs
		workerVerifies[i] = ver
		pending[i] = i
	}

	ctrl := &swarmController{
		swarmID:              swarmID,
		workDir:              workDir,
		controlDir:           controlDir,
		coordinator:          coordinator,
		batch:                batch,
		waitCtx:              waitCtx,
		waitCancel:           waitCancel,
		progressWriter:       progressWriter,
		startedAt:            time.Now().UTC(),
		rawParams:            rawParams,
		defaults:             defaults,
		hydrateDefault:       hydrateDefault,
		handoffDefault:       handoffDefault,
		overlayEnabled:       overlayEnabled,
		economy:              economy,
		defaultMaxRetries:    defaultMaxRetries,
		defaultFallbackModel: defaultFallbackModel,
		topIsolation:         topIsolation,
		scaler:               newSwarmElasticScaler(elastic),
		autoCommitDefault:    autoCommitDefault,
		commitPush:           commitPush,
		commitPolicy:         commitPolicy,
		pauseAfter:           pauseAfter,
		workers:              workers,
		records:              records,
		depIndices:           depIndices,
		waivedDeps:           make(map[int]map[int]bool),
		launched:             make([]bool, n),
		done:                 make([]bool, n),
		succeeded:            make([]bool, n),
		failed:               make([]bool, n),
		recalled:             make([]bool, n),
		attempts:             attempts,
		activeAttemptToken:   make([]uint64, n),
		rehydrateOnLaunch:    make([]bool, n),
		queuedUpdates:        make([][]string, n),
		retryFeedback:        make([]string, n),
		attemptStarted:       make([]time.Time, n),
		workerPartialChanges: make([][]overlay.FileChange, n),
		workerTaskIDs:        make([]string, n),
		workerPkgs:           workerPkgs,
		workerVerifies:       workerVerifies,
		activePkgs:           make(map[string]pkgLockCount),
		pending:              pending,
		pausedByFault:        make(map[int]string),
		eventNotifyCh:        make(chan struct{}),
		wakeCh:               make(chan struct{}, 1),
		launchWake:           make(chan struct{}, 1),
	}
	if rawParams != nil {
		if dir, _ := rawParams["scratch_dir"].(string); strings.TrimSpace(dir) != "" {
			ctrl.scratchDir = strings.TrimSpace(dir)
		}
		if ns, _ := rawParams["scratch_namespace"].(string); strings.TrimSpace(ns) != "" {
			ctrl.scratchNS = strings.TrimSpace(ns)
		}
	}
	ctrl.initScratchStore(false)
	if controlDir != "" {
		if err := ctrl.startSocketServer(); err != nil {
			ctrl.closeScratchStore()
			return nil, err
		}
		ctrl.mu.Lock()
		ctrl.writeStateSnapshotLocked()
		ctrl.mu.Unlock()
	}
	return ctrl, nil
}

func (c *swarmController) startSocketServer() error {
	sockPath := filepath.Join(c.controlDir, "ctl.sock")
	if len(sockPath) > 95 {
		sum := sha256.Sum256([]byte(c.controlDir))
		sockPath = filepath.Join(os.TempDir(), "buckley-ctl-"+hex.EncodeToString(sum[:6])+".sock")
	}
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return fmt.Errorf("listen swarm control socket %q: %w", sockPath, err)
	}
	_ = os.Chmod(sockPath, 0o600)
	c.socketPath = sockPath
	c.listener = ln

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/status", c.handleStatus)
	mux.HandleFunc("/v1/steer", c.handleSteer)
	mux.HandleFunc("/v1/enrich", c.handleEnrich)
	mux.HandleFunc("/v1/redirect", c.handleRedirect)
	mux.HandleFunc("/v1/recall", c.handleRecall)
	mux.HandleFunc("/v1/pause", c.handlePause)
	mux.HandleFunc("/v1/resume", c.handleResume)
	mux.HandleFunc("/v1/add", c.handleAdd)
	mux.HandleFunc("/v1/abort", c.handleAbort)
	mux.HandleFunc("/v1/diff", c.handleDiff)
	mux.HandleFunc("/v1/scratch/put", c.handleScratchPut)
	mux.HandleFunc("/v1/scratch/query", c.handleScratchQuery)
	mux.HandleFunc("/v1/worker_signal", c.handleWorkerSignal)
	mux.HandleFunc("/v1/grant_scope", c.handleGrantScope)
	mux.HandleFunc("/v1/wait", c.handleWaitUntil)

	c.httpServer = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	go func() {
		_ = c.httpServer.Serve(ln)
	}()
	return nil
}

func (c *swarmController) close() {
	if c == nil {
		return
	}
	if c.httpServer != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_ = c.httpServer.Shutdown(ctx)
		cancel()
	}
	if c.listener != nil {
		_ = c.listener.Close()
	}
	if c.socketPath != "" {
		_ = os.Remove(c.socketPath)
	}
	// Flush any debounced non-terminal snapshot before returning, acquiring mu
	// before persistMu and releasing mu before disk I/O.
	c.mu.Lock()
	c.persistMu.Lock()
	pending := c.pendingSnapshot
	dirty := c.snapshotDirty
	c.pendingSnapshot = nil
	c.snapshotDirty = false
	if pending == nil && dirty && strings.TrimSpace(c.controlDir) != "" {
		s := c.snapshotLocked()
		pending = &s
	}
	c.mu.Unlock()
	if pending != nil {
		c.writeSnapshotLocked(*pending)
		c.lastSnapshotWrite = time.Now()
	}
	if c.eventsFile != nil {
		_ = c.eventsFile.Close()
		c.eventsFile = nil
	}
	c.persistMu.Unlock()
	externalScratch := c.closeScratchStore()

	c.mu.Lock()
	cleanComplete := !c.aborted && c.finishedAt != nil && c.groupErr == ""
	ctlDir := c.controlDir
	c.mu.Unlock()
	if ctlDir != "" {
		if cleanComplete {
			_ = os.RemoveAll(filepath.Join(ctlDir, "partials"))
			if !externalScratch {
				_ = os.RemoveAll(filepath.Join(ctlDir, "scratch.csdb"))
			}
			_ = os.Remove(filepath.Join(ctlDir, "resume.json"))
			_ = os.Remove(filepath.Join(ctlDir, "resume.json.zst"))
		}
		_, _ = PruneSwarmControlDirs(filepath.Dir(ctlDir), DefaultSwarmHistoryKeep, DefaultSwarmHistoryMaxAge, false)
	}
}

func (c *swarmController) poke() {
	select {
	case c.wakeCh <- struct{}{}:
	default:
	}
}

// recordCompletionForScaler feeds a worker completion into the elastic
// scaler (if any) and reports whether/how the limit changed. Callers should
// invoke notifyScalerChange after releasing c.mu.
func (c *swarmController) recordCompletionForScaler(ok, rateLimited, timedOut bool, dur time.Duration, readyQueueDepth int) (changed bool, direction string, newLimit int, reason string) {
	if c == nil || c.scaler == nil {
		return false, "", 0, ""
	}
	return c.scaler.RecordCompletion(ok, rateLimited, timedOut, dur, readyQueueDepth)
}

func (c *swarmController) notifyScalerChange(changed bool, direction string, newLimit int, reason string, index int, runID string) {
	if c == nil || !changed {
		return
	}
	c.emitEvent("swarm.scaled", "", index, runID, reason, map[string]any{
		"direction": direction,
		"new_limit": newLimit,
		"reason":    reason,
	})
	if direction == "up" {
		c.poke()
	}
}

func (c *swarmController) emitEvent(evType string, workerID string, index int, runID, message string, data map[string]any) {
	if c == nil {
		return
	}
	ev := swarmControlEvent{
		Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
		SwarmID:   c.swarmID,
		Type:      evType,
		WorkerID:  workerID,
		Index:     index,
		RunID:     runID,
		Message:   message,
		Data:      data,
	}
	c.recordAndNotifyEvent(ev)
	if c.progressWriter != nil {
		label := workerID
		if label == "" && index >= 0 {
			label = fmt.Sprintf("#%d", index)
		}
		if label != "" {
			fmt.Fprintf(c.progressWriter, "[%s] %s (%s): %s\n", c.swarmID, evType, label, message)
		} else {
			fmt.Fprintf(c.progressWriter, "[%s] %s: %s\n", c.swarmID, evType, message)
		}
	}
	if strings.TrimSpace(c.controlDir) == "" {
		return
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	c.persistMu.Lock()
	defer c.persistMu.Unlock()
	if c.eventsFile == nil {
		f, err := os.OpenFile(filepath.Join(c.controlDir, "events.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return
		}
		c.eventsFile = f
	}
	if _, err := c.eventsFile.Write(raw); err != nil {
		_ = c.eventsFile.Close()
		c.eventsFile = nil
	}
}

func (c *swarmController) snapshotLocked() SwarmStateSnapshot {
	recs := make([]swarmRecord, len(c.records))
	copy(recs, c.records)
	usage := computeSwarmUsage(recs)
	cost := buildSwarmCostSummary(recs, usage)

	state := "running"
	if c.aborted {
		state = "aborted"
	} else if c.finishedAt != nil {
		if c.groupErr != "" {
			state = "failed"
		} else {
			state = "completed"
		}
	} else if c.paused {
		state = "paused"
	}

	var overlayCopy *overlay.OverlayReceipt
	if c.batchOverlay != nil {
		ov := *c.batchOverlay
		overlayCopy = &ov
	}
	var commitsCopy []swarmCommitSummary
	if len(c.commits) > 0 {
		commitsCopy = append([]swarmCommitSummary(nil), c.commits...)
	}
	var faultsCopy []SwarmFaultDigest
	if len(c.faults) > 0 {
		faultsCopy = make([]SwarmFaultDigest, len(c.faults))
		copy(faultsCopy, c.faults)
	}
	executionMode := ""
	if c.batch != nil {
		executionMode = c.batch.executionMode
	}

	out := SwarmStateSnapshot{
		SwarmID:        c.swarmID,
		WorkDir:        c.workDir,
		ControlDir:     c.controlDir,
		ExecutionMode:  executionMode,
		ScratchBackend: c.scratchStoreBackend(),
		SocketPath:     c.socketPath,
		State:          state,
		Paused:         c.paused,
		PauseReason:    c.pauseReason,
		StartedAt:      c.startedAt,
		UpdatedAt:      time.Now().UTC(),
		FinishedAt:     c.finishedAt,
		PID:            os.Getpid(),
		Error:          c.groupErr,
		Workers:        recs,
		Usage:          usage,
		Cost:           &cost,
		Overlay:        overlayCopy,
		Commits:        commitsCopy,
		Faults:         faultsCopy,
	}
	if c.scaler != nil {
		snap := c.scaler.Snapshot()
		out.ElasticScaling = snap.Enabled
		out.MinConcurrency = snap.MinLimit
		out.MaxConcurrency = snap.MaxLimit
		out.ActiveConcurrencyLimit = snap.ActiveLimit
		out.ScaleUpCount = snap.ScaleUpCount
		out.ScaleDownCount = snap.ScaleDownCount
	}
	return out
}

// maybeSnapshotLocked captures a snapshot only if no recent non-urgent
// snapshot is inside the debounce window. Caller must hold c.mu.
func (c *swarmController) maybeSnapshotLocked(urgent bool) (SwarmStateSnapshot, bool) {
	if c == nil || strings.TrimSpace(c.controlDir) == "" {
		return SwarmStateSnapshot{}, false
	}
	if !urgent {
		c.persistMu.Lock()
		debounced := !c.lastSnapshotWrite.IsZero() && time.Since(c.lastSnapshotWrite) < swarmSnapshotMinInterval
		if debounced {
			c.snapshotDirty = true
			c.persistMu.Unlock()
			return SwarmStateSnapshot{}, false
		}
		c.persistMu.Unlock()
	}
	return c.snapshotLocked(), true
}

func (c *swarmController) writeStateSnapshotLocked() {
	if c == nil || strings.TrimSpace(c.controlDir) == "" {
		return
	}
	urgent := c.finishedAt != nil || c.paused || c.aborted
	if snap, ok := c.maybeSnapshotLocked(urgent); ok {
		c.writeSnapshot(snap)
	}
}

func (c *swarmController) writeSnapshot(snap SwarmStateSnapshot) {
	if c == nil || strings.TrimSpace(c.controlDir) == "" {
		return
	}
	urgent := snap.FinishedAt != nil || snap.Paused || snap.State != "running"
	c.persistMu.Lock()
	defer c.persistMu.Unlock()
	if !urgent && !c.lastSnapshotWrite.IsZero() && time.Since(c.lastSnapshotWrite) < swarmSnapshotMinInterval {
		pending := snap
		c.pendingSnapshot = &pending
		return
	}
	c.writeSnapshotLocked(snap)
	c.lastSnapshotWrite = time.Now()
	c.pendingSnapshot = nil
	c.snapshotDirty = false
}

// writeSnapshotLocked marshals snap and writes state.json. The caller must
// hold c.persistMu (via writeSnapshot or close).
func (c *swarmController) writeSnapshotLocked(snap SwarmStateSnapshot) {
	if strings.TrimSpace(c.controlDir) == "" {
		return
	}
	answersDir := filepath.Join(c.controlDir, "answers")
	for _, worker := range snap.Workers {
		if len(worker.Answer) <= swarmStateAnswerMaxBytes || !swarmWorkerIDRegexp.MatchString(worker.ID) || worker.ID == "." || worker.ID == ".." {
			continue
		}
		if c.writtenAnswers != nil && c.writtenAnswers[worker.ID] == len(worker.Answer) {
			continue
		}
		if err := os.MkdirAll(answersDir, 0o700); err != nil {
			continue
		}
		tmp, err := os.CreateTemp(answersDir, ".answer-*.tmp")
		if err != nil {
			continue
		}
		name := tmp.Name()
		ok := false
		if tmp.Chmod(0o600) == nil {
			_, err = tmp.WriteString(worker.Answer)
			if err == nil {
				err = tmp.Close()
			} else {
				_ = tmp.Close()
			}
			if err == nil && os.Rename(name, filepath.Join(answersDir, worker.ID+".txt")) == nil {
				ok = true
			}
		}
		if !ok {
			_ = os.Remove(name)
			continue
		}
		if c.writtenAnswers == nil {
			c.writtenAnswers = make(map[string]int)
		}
		c.writtenAnswers[worker.ID] = len(worker.Answer)
	}
	data, err := json.Marshal(compactSwarmStateForDisk(snap))
	if err != nil {
		return
	}
	tmp := filepath.Join(c.controlDir, fmt.Sprintf("state.json.tmp-%d", time.Now().UnixNano()))
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, filepath.Join(c.controlDir, "state.json"))
}

func (c *swarmController) writeResumeSnapshot(groupErr string) {
	if c == nil || strings.TrimSpace(c.controlDir) == "" {
		return
	}
	c.mu.Lock()
	var completedIDs []string
	var completedRecs []swarmRecord
	var remaining []int
	for i := range c.workers {
		if c.succeeded[i] {
			completedRecs = append(completedRecs, c.records[i])
			if !c.records[i].Promoted && c.records[i].RunID != "" {
				completedIDs = append(completedIDs, c.records[i].RunID)
			}
		} else {
			remaining = append(remaining, i)
		}
	}
	batch := c.batch
	paramsCopy := mapsCloneAny(c.rawParams)
	snap := swarmResumeSnapshot{
		Version:          1,
		SwarmID:          c.swarmID,
		WorkDir:          c.workDir,
		Params:           paramsCopy,
		CompletedRecords: completedRecs,
		RemainingIndices: remaining,
		SavedAt:          time.Now().UTC(),
	}
	c.mu.Unlock()

	if len(remaining) == 0 && groupErr == "" {
		_ = os.Remove(filepath.Join(c.controlDir, "resume.json.zst"))
		_ = os.Remove(filepath.Join(c.controlDir, "resume.json"))
		return
	}
	if batch != nil && batch.reconciler != nil && len(completedIDs) > 0 {
		if changes, err := batch.reconciler.ExportStagedChanges(completedIDs); err == nil {
			snap.StagedChanges = changes
		}
	}
	data, err := encodeJSONZstd(snap)
	if err != nil {
		return
	}
	c.persistMu.Lock()
	defer c.persistMu.Unlock()
	tmp := filepath.Join(c.controlDir, fmt.Sprintf("resume.json.zst.tmp-%d", time.Now().UnixNano()))
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, filepath.Join(c.controlDir, "resume.json.zst")); err == nil {
		_ = os.Remove(filepath.Join(c.controlDir, "resume.json"))
	} else {
		_ = os.Remove(tmp)
	}
}

func mapsCloneAny(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		if k == "_resume_snapshot" {
			continue
		}
		dst[k] = v
	}
	return dst
}

func computeSwarmUsage(records []swarmRecord) agentcoord.WorkerUsage {
	items := make([]*agentcoord.WorkerUsage, len(records))
	for i, r := range records {
		items[i] = r.Usage
	}
	return agentcoord.SumWorkerUsage(items)
}

func (c *swarmController) resolveTargetsLocked(target string) ([]int, error) {
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		return nil, fmt.Errorf("target is required")
	}
	switch strings.ToLower(trimmed) {
	case "all":
		out := make([]int, len(c.workers))
		for i := range c.workers {
			out[i] = i
		}
		return out, nil
	case "active":
		var out []int
		for i := range c.workers {
			if c.launched[i] && !c.done[i] {
				out = append(out, i)
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("no active workers")
		}
		return out, nil
	case "pending":
		var out []int
		for i := range c.workers {
			if !c.launched[i] && !c.done[i] {
				out = append(out, i)
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("no pending workers")
		}
		return out, nil
	}

	parts := strings.Split(trimmed, ",")
	seen := map[int]bool{}
	var out []int
	for _, part := range parts {
		tok := strings.TrimSpace(part)
		if tok == "" {
			continue
		}
		matched := -1
		for i, w := range c.workers {
			if w.id != "" && w.id == tok {
				matched = i
				break
			}
			if c.records[i].RunID != "" && c.records[i].RunID == tok {
				matched = i
				break
			}
		}
		if matched < 0 {
			if idx, err := strconv.Atoi(tok); err == nil && idx >= 0 && idx < len(c.workers) {
				matched = idx
			}
		}
		if matched < 0 {
			return nil, fmt.Errorf("unknown worker target %q", tok)
		}
		if !seen[matched] {
			seen[matched] = true
			out = append(out, matched)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no matching workers for %q", target)
	}
	return out, nil
}

func writeHTTPJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (c *swarmController) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeHTTPJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	c.mu.Lock()
	snap := c.snapshotLocked()
	c.mu.Unlock()
	writeHTTPJSON(w, http.StatusOK, snap)
}

func (c *swarmController) handlePause(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeHTTPJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req SwarmPauseRequest
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
	res := c.Pause(strings.TrimSpace(req.Reason))
	writeHTTPJSON(w, http.StatusOK, res)
}

func (c *swarmController) Pause(reason string) SwarmControlActionResult {
	if reason == "" {
		reason = "operator pause"
	}
	c.mu.Lock()
	c.paused = true
	c.pauseReason = reason
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.writeSnapshot(snap)
	c.emitEvent("swarm.paused", "", -1, "", reason, nil)
	c.poke()
	return SwarmControlActionResult{
		Success:  true,
		Action:   "pause",
		SwarmID:  c.swarmID,
		Paused:   true,
		Message:  reason,
		Snapshot: snap,
	}
}

func (c *swarmController) handleResume(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeHTTPJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	res := c.Resume()
	writeHTTPJSON(w, http.StatusOK, res)
}

func (c *swarmController) Resume() SwarmControlActionResult {
	c.mu.Lock()
	c.paused = false
	c.pauseReason = ""
	for i := range c.workers {
		c.workers[i].pauseBefore = false
	}
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.writeSnapshot(snap)
	c.emitEvent("swarm.resumed", "", -1, "", "resumed", nil)
	c.poke()
	return SwarmControlActionResult{
		Success:  true,
		Action:   "resume",
		SwarmID:  c.swarmID,
		Paused:   false,
		Message:  "resumed",
		Snapshot: snap,
	}
}

func (c *swarmController) handleAbort(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeHTTPJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req SwarmAbortRequest
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
	res := c.Abort(strings.TrimSpace(req.Reason))
	writeHTTPJSON(w, http.StatusOK, res)
}

func (c *swarmController) Abort(reason string) SwarmControlActionResult {
	if reason == "" {
		reason = "aborted by operator"
	}
	c.mu.Lock()
	c.aborted = true
	c.abortReason = reason
	c.paused = false
	c.pauseReason = ""
	var runIDs []string
	for i := range c.workers {
		if c.launched[i] && !c.done[i] && c.records[i].RunID != "" {
			runIDs = append(runIDs, c.records[i].RunID)
		}
	}
	snap := c.snapshotLocked()
	c.mu.Unlock()

	if c.waitCancel != nil {
		c.waitCancel()
	}
	if c.coordinator != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		for _, rid := range runIDs {
			_, _ = c.coordinator.Cancel(ctx, rid, reason)
		}
		cancel()
	}
	c.writeSnapshot(snap)
	c.emitEvent("swarm.aborted", "", -1, "", reason, nil)
	c.poke()
	return SwarmControlActionResult{
		Success:  true,
		Action:   "abort",
		SwarmID:  c.swarmID,
		Message:  reason,
		Snapshot: snap,
	}
}

func (c *swarmController) handleSteer(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeHTTPJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req SwarmSteerRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("decode steer: %v", err)})
		return
	}
	res, err := c.Steer(r.Context(), req)
	if err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, SwarmControlActionResult{Success: false, Action: "steer", SwarmID: c.swarmID, Error: err.Error()})
		return
	}
	writeHTTPJSON(w, http.StatusOK, res)
}

func (c *swarmController) deliverMessageToTargets(ctx context.Context, targets []int, prefix, body, evType string) error {
	formatted := prefix + " " + strings.TrimSpace(body)
	type liveDelivery struct {
		idx   int
		id    string
		runID string
	}
	var live []liveDelivery
	var pending []liveDelivery

	c.mu.Lock()
	for _, idx := range targets {
		if c.done[idx] {
			continue
		}
		if c.launched[idx] && c.records[idx].RunID != "" {
			if c.coordinator == nil {
				c.mu.Unlock()
				return fmt.Errorf("cannot steer live worker %s without coordinator", c.records[idx].RunID)
			}
			live = append(live, liveDelivery{idx: idx, id: c.workers[idx].id, runID: c.records[idx].RunID})
		} else {
			c.queuedUpdates[idx] = append(c.queuedUpdates[idx], formatted)
			c.records[idx].SteerCount++
			pending = append(pending, liveDelivery{idx: idx, id: c.workers[idx].id})
		}
	}
	c.mu.Unlock()

	for _, d := range live {
		if c.coordinator != nil {
			if _, err := c.coordinator.Steer(ctx, d.runID, formatted); err != nil {
				return fmt.Errorf("steer %s: %w", d.runID, err)
			}
		}
		c.mu.Lock()
		c.records[d.idx].SteerCount++
		c.mu.Unlock()
		c.emitEvent(evType, d.id, d.idx, d.runID, strings.TrimSpace(body), map[string]any{"delivery": "live"})
	}
	for _, d := range pending {
		c.emitEvent(evType, d.id, d.idx, "", strings.TrimSpace(body), map[string]any{"delivery": "queued"})
	}
	c.mu.Lock()
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.writeSnapshot(snap)
	return nil
}

func (c *swarmController) Steer(ctx context.Context, req SwarmSteerRequest) (SwarmControlActionResult, error) {
	if strings.TrimSpace(req.Message) == "" {
		return SwarmControlActionResult{}, fmt.Errorf("message is required")
	}
	c.mu.Lock()
	targets, err := c.resolveTargetsLocked(req.Target)
	c.mu.Unlock()
	if err != nil {
		return SwarmControlActionResult{}, err
	}
	activeTargets := make([]int, 0, len(targets))
	c.mu.Lock()
	for _, idx := range targets {
		if !c.done[idx] {
			activeTargets = append(activeTargets, idx)
		}
	}
	c.mu.Unlock()
	if len(activeTargets) == 0 {
		return SwarmControlActionResult{}, fmt.Errorf("target workers have already finished")
	}
	if err := c.deliverMessageToTargets(ctx, activeTargets, "[STEER]", req.Message, "worker.steered"); err != nil {
		return SwarmControlActionResult{}, err
	}
	c.mu.Lock()
	snap := c.snapshotLocked()
	c.mu.Unlock()
	return SwarmControlActionResult{
		Success:  true,
		Action:   "steer",
		SwarmID:  c.swarmID,
		Targets:  activeTargets,
		Message:  req.Message,
		Snapshot: snap,
	}, nil
}

func (c *swarmController) handleEnrich(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeHTTPJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req SwarmEnrichRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("decode enrich: %v", err)})
		return
	}
	res, err := c.Enrich(r.Context(), req)
	if err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, SwarmControlActionResult{Success: false, Action: "enrich", SwarmID: c.swarmID, Error: err.Error()})
		return
	}
	writeHTTPJSON(w, http.StatusOK, res)
}

func (c *swarmController) Enrich(ctx context.Context, req SwarmEnrichRequest) (SwarmControlActionResult, error) {
	if strings.TrimSpace(req.Message) == "" && len(req.Files) == 0 && !req.Rehydrate {
		return SwarmControlActionResult{}, fmt.Errorf("enrich requires message, files, or rehydrate=true")
	}
	c.mu.Lock()
	targets, err := c.resolveTargetsLocked(req.Target)
	if err != nil {
		c.mu.Unlock()
		return SwarmControlActionResult{}, err
	}
	activeTargets := make([]int, 0, len(targets))
	for _, idx := range targets {
		if !c.done[idx] {
			activeTargets = append(activeTargets, idx)
		}
	}
	c.mu.Unlock()
	if len(activeTargets) == 0 {
		return SwarmControlActionResult{}, fmt.Errorf("target workers have already finished")
	}

	var excerpts string
	if len(req.Files) > 0 {
		var fErr error
		excerpts, fErr = readValidatedEnrichFiles(c.workDir, req.Files, maxEnrichBytes)
		if fErr != nil {
			return SwarmControlActionResult{}, fErr
		}
	}

	var baseParts []string
	if msg := strings.TrimSpace(req.Message); msg != "" {
		baseParts = append(baseParts, msg)
	}
	if excerpts != "" {
		baseParts = append(baseParts, excerpts)
	}
	baseBody := strings.Join(baseParts, "\n\n")

	if req.Rehydrate {
		// Pending targets will rehydrate on launch; live targets get fresh Canopy hydration delivered now.
		var liveTargets []int
		var pendingTargets []int
		c.mu.Lock()
		for _, idx := range activeTargets {
			if c.launched[idx] && c.records[idx].RunID != "" {
				liveTargets = append(liveTargets, idx)
			} else {
				c.rehydrateOnLaunch[idx] = true
				pendingTargets = append(pendingTargets, idx)
			}
		}
		c.mu.Unlock()

		if len(pendingTargets) > 0 {
			msg := baseBody
			if msg == "" {
				msg = "Rehydration scheduled with updated upstream context."
			}
			if err := c.deliverMessageToTargets(ctx, pendingTargets, "[CONTEXT ENRICHMENT]", msg, "worker.enriched"); err != nil {
				return SwarmControlActionResult{}, err
			}
		}
		for _, idx := range liveTargets {
			hydrated, _ := c.hydrateWorkerIdx(idx)
			body := baseBody
			if hydrated != "" {
				if body != "" {
					body += "\n\n" + hydrated
				} else {
					body = hydrated
				}
			}
			if body == "" {
				continue
			}
			if err := c.deliverMessageToTargets(ctx, []int{idx}, "[CONTEXT ENRICHMENT]", body, "worker.enriched"); err != nil {
				return SwarmControlActionResult{}, err
			}
		}
	} else {
		if err := c.deliverMessageToTargets(ctx, activeTargets, "[CONTEXT ENRICHMENT]", baseBody, "worker.enriched"); err != nil {
			return SwarmControlActionResult{}, err
		}
	}

	c.mu.Lock()
	snap := c.snapshotLocked()
	c.mu.Unlock()
	return SwarmControlActionResult{
		Success:  true,
		Action:   "enrich",
		SwarmID:  c.swarmID,
		Targets:  activeTargets,
		Message:  req.Message,
		Snapshot: snap,
	}, nil
}

func (c *swarmController) hydrateWorkerIdx(idx int) (string, error) {
	c.mu.Lock()
	if idx < 0 || idx >= len(c.workers) {
		c.mu.Unlock()
		return "", nil
	}
	res := append([]string(nil), c.workers[idx].resources...)
	taskHint := c.workers[idx].task
	var depRunIDs []string
	for _, depIdx := range c.depIndices[idx] {
		if c.waivedDeps[idx][depIdx] {
			continue
		}
		if runID := c.records[depIdx].RunID; runID != "" {
			depRunIDs = append(depRunIDs, runID)
		}
	}
	batch := c.batch
	workDir := c.workDir
	c.mu.Unlock()

	var seedChanges []overlay.FileChange
	if batch != nil && batch.reconciler != nil && len(depRunIDs) > 0 {
		seedChanges, _ = batch.reconciler.SeedChangesForWorkers(depRunIDs)
	}
	return overlay.HydrateContext(workDir, res, seedChanges, overlay.HydrateOptions{TaskHint: taskHint})
}

func readValidatedEnrichFiles(workDir string, specs []string, maxTotal int) (string, error) {
	if strings.TrimSpace(workDir) == "" {
		return "", fmt.Errorf("workDir is unavailable for file enrichment")
	}
	absRoot, err := filepath.Abs(strings.TrimSpace(workDir))
	if err != nil {
		return "", err
	}
	canonRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		canonRoot = absRoot
	}

	var b strings.Builder
	for _, spec := range specs {
		rel, startLine, endLine, hasRange, err := parseEnrichFileSpec(spec)
		if err != nil {
			return "", err
		}
		joined := filepath.Join(canonRoot, filepath.FromSlash(rel))
		resolved, err := filepath.EvalSymlinks(joined)
		if err != nil {
			return "", fmt.Errorf("enrich file %q: %w", rel, err)
		}
		relToRoot, rerr := filepath.Rel(canonRoot, resolved)
		if rerr != nil || relToRoot == ".." || strings.HasPrefix(relToRoot, ".."+string(filepath.Separator)) || filepath.IsAbs(relToRoot) {
			return "", fmt.Errorf("enrich file %q escapes workspace", spec)
		}
		info, serr := os.Stat(resolved)
		if serr != nil {
			return "", fmt.Errorf("enrich file %q: %w", rel, serr)
		}
		if info.IsDir() || !info.Mode().IsRegular() {
			return "", fmt.Errorf("enrich file %q is not a regular file", rel)
		}
		data, rerr := os.ReadFile(resolved)
		if rerr != nil {
			return "", fmt.Errorf("read enrich file %q: %w", rel, rerr)
		}
		if bytes.IndexByte(data, 0) >= 0 {
			return "", fmt.Errorf("enrich file %q appears to be binary", rel)
		}
		lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
		if len(data) == 0 {
			lines = nil
		}
		sLine := 1
		eLine := len(lines)
		if hasRange {
			sLine = startLine
			eLine = endLine
		} else if eLine > 120 {
			eLine = 120
		}
		if sLine > len(lines) {
			sLine = len(lines)
		}
		if eLine > len(lines) {
			eLine = len(lines)
		}
		if sLine < 1 {
			sLine = 1
		}
		fmt.Fprintf(&b, "File %s", rel)
		if hasRange && len(lines) > 0 {
			fmt.Fprintf(&b, " [L%d-L%d]", sLine, eLine)
		}
		b.WriteString(":\n")
		for i := sLine - 1; i < eLine && i < len(lines); i++ {
			lineText := fmt.Sprintf("  L%d: %s\n", i+1, lines[i])
			if b.Len()+len(lineText) > maxTotal {
				b.WriteString("  ... [excerpt truncated]\n")
				return b.String(), nil
			}
			b.WriteString(lineText)
		}
	}
	return strings.TrimSpace(b.String()), nil
}

func parseEnrichFileSpec(raw string) (rel string, start, end int, hasRange bool, err error) {
	spec := strings.TrimSpace(raw)
	if spec == "" {
		return "", 0, 0, false, fmt.Errorf("enrich file spec cannot be empty")
	}
	if colon := strings.LastIndexByte(spec, ':'); colon > 0 && colon < len(spec)-1 {
		suffix := spec[colon+1:]
		if s, e, ok := parseLineRangeSuffix(suffix); ok {
			spec = spec[:colon]
			start, end, hasRange = s, e, true
		}
	}
	rel = filepath.ToSlash(spec)
	if err := overlay.ValidateRelPath(rel); err != nil {
		return "", 0, 0, false, fmt.Errorf("invalid enrich file path %q: %w", raw, err)
	}
	return rel, start, end, hasRange, nil
}

func parseLineRangeSuffix(suffix string) (int, int, bool) {
	if dash := strings.IndexByte(suffix, '-'); dash >= 0 {
		left, err1 := strconv.Atoi(suffix[:dash])
		right, err2 := strconv.Atoi(suffix[dash+1:])
		if err1 != nil || err2 != nil || left < 1 || right < left {
			return 0, 0, false
		}
		return left, right, true
	}
	line, err := strconv.Atoi(suffix)
	if err != nil || line < 1 {
		return 0, 0, false
	}
	return line, line, true
}

func (c *swarmController) handleRedirect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeHTTPJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req SwarmRedirectRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("decode redirect: %v", err)})
		return
	}
	res, err := c.Redirect(r.Context(), req)
	if err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, SwarmControlActionResult{Success: false, Action: "redirect", SwarmID: c.swarmID, Error: err.Error()})
		return
	}
	writeHTTPJSON(w, http.StatusOK, res)
}

func (c *swarmController) Redirect(ctx context.Context, req SwarmRedirectRequest) (SwarmControlActionResult, error) {
	if vc := strings.TrimSpace(req.VerificationCommand); vc != "" && !strings.EqualFold(vc, "auto") {
		if reason := CoordinatorVerificationCommandRejection(vc); reason != "" {
			return SwarmControlActionResult{}, fmt.Errorf("verification_command: %s", reason)
		}
	}
	c.mu.Lock()
	targets, err := c.resolveTargetsLocked(req.Target)
	c.mu.Unlock()
	if err != nil {
		return SwarmControlActionResult{}, err
	}

	var restarted []int
	var runningSteer []int
	var pendingUpdated []int
	var toCancel []struct {
		idx   int
		runID string
	}

	c.mu.Lock()
	if !req.Restart {
		for _, idx := range targets {
			if c.done[idx] {
				id := c.workerIDOrIndex(idx)
				c.mu.Unlock()
				return SwarmControlActionResult{}, fmt.Errorf("worker %q is already finished (pass restart=true to relaunch)", id)
			}
		}
	}
	for _, idx := range targets {
		w := &c.workers[idx]
		isRunning := c.launched[idx] && !c.done[idx]
		isFinished := c.done[idx]
		if (isRunning || isFinished) && req.Restart {
			c.activeAttemptToken[idx]++
			if isRunning && c.records[idx].RunID != "" {
				toCancel = append(toCancel, struct {
					idx   int
					runID string
				}{idx: idx, runID: c.records[idx].RunID})
				c.releasePkgsLocked(idx)
				c.running--
			}
			prevRunID := c.records[idx].RunID
			if c.batch != nil && c.batch.reconciler != nil && prevRunID != "" {
				c.batch.reconciler.DiscardWorker(prevRunID)
			}
			applyRedirectWorkerFieldsLocked(w, &c.records[idx], req)
			pkgs, ver := workerBuildPackageConflicts(*w, c.economy)
			c.workerPkgs[idx] = pkgs
			c.workerVerifies[idx] = ver
			c.launched[idx] = false
			c.done[idx] = false
			c.succeeded[idx] = false
			c.failed[idx] = false
			c.recalled[idx] = false
			c.records[idx].State = "queued"
			c.records[idx].Error = ""
			c.records[idx].Recalled = false
			c.records[idx].Skipped = false
			c.records[idx].GatePassed = nil
			c.records[idx].CommitSHA = ""
			c.records[idx].CommitError = ""
			c.rehydrateOnLaunch[idx] = true
			if !slices.Contains(c.pending, idx) {
				c.pending = append(c.pending, idx)
			}
			// Re-enable any downstream skipped workers that were only skipped because of idx.
			c.unskipDependentsLocked(idx)
			restarted = append(restarted, idx)
		} else if isRunning {
			runningSteer = append(runningSteer, idx)
		} else if !c.done[idx] {
			applyRedirectWorkerFieldsLocked(w, &c.records[idx], req)
			pkgs, ver := workerBuildPackageConflicts(*w, c.economy)
			c.workerPkgs[idx] = pkgs
			c.workerVerifies[idx] = ver
			c.rehydrateOnLaunch[idx] = true
			pendingUpdated = append(pendingUpdated, idx)
		}
	}
	var restartedLabels []string
	var pendingLabels []string
	for _, idx := range restarted {
		restartedLabels = append(restartedLabels, c.workerIDOrIndex(idx))
	}
	for _, idx := range pendingUpdated {
		pendingLabels = append(pendingLabels, c.workerIDOrIndex(idx))
	}
	c.mu.Unlock()

	if c.coordinator != nil {
		for _, item := range toCancel {
			cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			_, _ = c.coordinator.Cancel(cctx, item.runID, "operator redirect --restart")
			cancel()
		}
	}
	for _, item := range toCancel {
		releaseCoordinatorClaims(ctx, c.coordinator, item.runID, "operator redirect --restart")
	}

	if len(runningSteer) > 0 {
		var parts []string
		if strings.TrimSpace(req.Task) != "" {
			parts = append(parts, "Updated instructions: "+strings.TrimSpace(req.Task))
		}
		if strings.TrimSpace(req.VerificationCommand) != "" {
			parts = append(parts, "Updated verification command: "+strings.TrimSpace(req.VerificationCommand))
		}
		if len(req.Resources) > 0 {
			parts = append(parts, "Updated scoped resources: "+strings.Join(req.Resources, ", "))
		}
		if len(parts) == 0 {
			return SwarmControlActionResult{}, fmt.Errorf("redirect on running worker without --restart requires task, verification_command, or resources")
		}
		if err := c.deliverMessageToTargets(ctx, runningSteer, "[INSTRUCTION UPDATE]", strings.Join(parts, "\n"), "worker.redirected"); err != nil {
			return SwarmControlActionResult{}, err
		}
	}
	for pos, idx := range restarted {
		c.emitEvent("worker.redirected", restartedLabels[pos], idx, "", "restarted with updated instructions", map[string]any{"restart": true})
	}
	for pos, idx := range pendingUpdated {
		c.emitEvent("worker.redirected", pendingLabels[pos], idx, "", "updated pending worker spec", map[string]any{"restart": false})
	}

	c.mu.Lock()
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.writeSnapshot(snap)
	c.poke()
	return SwarmControlActionResult{
		Success:   true,
		Action:    "redirect",
		SwarmID:   c.swarmID,
		Targets:   targets,
		Restarted: restarted,
		Snapshot:  snap,
	}, nil
}

func applyRedirectWorkerFieldsLocked(w *swarmWorker, rec *swarmRecord, req SwarmRedirectRequest) {
	if t := strings.TrimSpace(req.Task); t != "" {
		w.task = t
	}
	if m := strings.TrimSpace(req.Model); m != "" {
		w.model = m
		rec.Model = m
	}
	if len(req.Resources) > 0 {
		w.resources = append([]string(nil), req.Resources...)
	}
	if vc := strings.TrimSpace(req.VerificationCommand); vc != "" {
		if strings.EqualFold(vc, "auto") {
			w.verificationCommand = "auto"
		} else {
			w.verificationCommand = vc
		}
	}
	if req.MaxModelRequests != nil && *req.MaxModelRequests >= 0 {
		w.maxModelRequests = *req.MaxModelRequests
	}
}

func (c *swarmController) unskipDependentsLocked(depIdx int) {
	changed := true
	for changed {
		changed = false
		for i := range c.workers {
			if !c.records[i].Skipped || c.recalled[i] {
				continue
			}
			blockedByOtherFailed := false
			dependsOnReset := false
			for _, d := range c.depIndices[i] {
				if d == depIdx {
					dependsOnReset = true
				}
				if c.failed[d] && !c.waivedDeps[i][d] {
					blockedByOtherFailed = true
				}
			}
			if !dependsOnReset && !c.hasAnyUnskippedAncestorLocked(i, depIdx) {
				continue
			}
			if !blockedByOtherFailed {
				c.done[i] = false
				c.failed[i] = false
				c.records[i].Skipped = false
				c.records[i].State = ""
				c.records[i].Error = ""
				if !slices.Contains(c.pending, i) {
					c.pending = append(c.pending, i)
				}
				changed = true
			}
		}
	}
}

func (c *swarmController) hasAnyUnskippedAncestorLocked(node, target int) bool {
	seen := map[int]bool{}
	stack := append([]int(nil), c.depIndices[node]...)
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur == target {
			return true
		}
		if seen[cur] {
			continue
		}
		seen[cur] = true
		stack = append(stack, c.depIndices[cur]...)
	}
	return false
}

func (c *swarmController) handleRecall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeHTTPJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req SwarmRecallRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("decode recall: %v", err)})
		return
	}
	res, err := c.Recall(r.Context(), req)
	if err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, SwarmControlActionResult{Success: false, Action: "recall", SwarmID: c.swarmID, Error: err.Error()})
		return
	}
	writeHTTPJSON(w, http.StatusOK, res)
}

func (c *swarmController) Recall(ctx context.Context, req SwarmRecallRequest) (SwarmControlActionResult, error) {
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = "recalled by operator"
	}
	c.mu.Lock()
	targets, err := c.resolveTargetsLocked(req.Target)
	c.mu.Unlock()
	if err != nil {
		return SwarmControlActionResult{}, err
	}

	var toCancel []struct {
		idx   int
		runID string
	}
	type recalledSnap struct {
		idx   int
		label string
		runID string
	}
	var recalledIDs []int
	var recalledSnaps []recalledSnap

	c.mu.Lock()
	for _, idx := range targets {
		if c.done[idx] && c.succeeded[idx] && !req.Requeue {
			// Recalling an already succeeded worker discards its staged overlay cleanly.
			if c.batch != nil && c.batch.reconciler != nil && c.records[idx].RunID != "" {
				c.batch.reconciler.DiscardWorker(c.records[idx].RunID)
			}
			c.succeeded[idx] = false
			c.failed[idx] = true
			c.recalled[idx] = true
			c.records[idx].Recalled = true
			c.records[idx].State = "recalled"
			c.records[idx].Error = "recalled: " + reason
			recalledIDs = append(recalledIDs, idx)
			recalledSnaps = append(recalledSnaps, recalledSnap{idx: idx, label: c.workerIDOrIndex(idx), runID: c.records[idx].RunID})
			if req.NoCascade {
				c.waiveEdgeForAllDependentsLocked(idx)
			}
			continue
		}
		if c.done[idx] && !req.Requeue {
			continue
		}
		c.activeAttemptToken[idx]++
		prevRunID := c.records[idx].RunID
		if c.launched[idx] && !c.done[idx] {
			if prevRunID != "" {
				toCancel = append(toCancel, struct {
					idx   int
					runID string
				}{idx: idx, runID: prevRunID})
			}
			c.releasePkgsLocked(idx)
			c.running--
		}
		if c.batch != nil && c.batch.reconciler != nil && prevRunID != "" {
			c.batch.reconciler.DiscardWorker(prevRunID)
		}
		c.removeFromPendingLocked(idx)
		if req.Requeue {
			c.launched[idx] = false
			c.done[idx] = false
			c.succeeded[idx] = false
			c.failed[idx] = false
			c.recalled[idx] = false
			c.records[idx].State = "queued"
			c.records[idx].Error = ""
			c.records[idx].Recalled = false
			c.records[idx].Skipped = false
			c.pending = append(c.pending, idx)
		} else {
			c.done[idx] = true
			c.succeeded[idx] = false
			c.failed[idx] = true
			c.recalled[idx] = true
			c.records[idx].Recalled = true
			c.records[idx].State = "recalled"
			c.records[idx].Error = "recalled: " + reason
			if req.NoCascade {
				c.waiveEdgeForAllDependentsLocked(idx)
			}
		}
		recalledIDs = append(recalledIDs, idx)
		recalledSnaps = append(recalledSnaps, recalledSnap{idx: idx, label: c.workerIDOrIndex(idx), runID: prevRunID})
	}
	c.cascadeSkippedLocked()
	snap := c.snapshotLocked()
	c.mu.Unlock()

	if c.coordinator != nil {
		for _, item := range toCancel {
			cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			_, _ = c.coordinator.Cancel(cctx, item.runID, reason)
			cancel()
		}
	}
	for _, rs := range recalledSnaps {
		releaseCoordinatorClaims(ctx, c.coordinator, rs.runID, reason)
	}

	for _, rs := range recalledSnaps {
		c.emitEvent("worker.recalled", rs.label, rs.idx, rs.runID, reason, map[string]any{"requeue": req.Requeue, "no_cascade": req.NoCascade})
	}
	c.writeSnapshot(snap)
	c.poke()
	return SwarmControlActionResult{
		Success:  true,
		Action:   "recall",
		SwarmID:  c.swarmID,
		Targets:  recalledIDs,
		Message:  reason,
		Snapshot: snap,
	}, nil
}

func (c *swarmController) waiveEdgeForAllDependentsLocked(depIdx int) {
	for i := range c.workers {
		for _, d := range c.depIndices[i] {
			if d == depIdx {
				if c.waivedDeps[i] == nil {
					c.waivedDeps[i] = make(map[int]bool)
				}
				c.waivedDeps[i][depIdx] = true
			}
		}
	}
}

func (c *swarmController) handleAdd(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeHTTPJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req SwarmAddRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&req); err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("decode add: %v", err)})
		return
	}
	res, err := c.Add(req)
	if err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, SwarmControlActionResult{Success: false, Action: "add", SwarmID: c.swarmID, Error: err.Error()})
		return
	}
	writeHTTPJSON(w, http.StatusOK, res)
}

func (c *swarmController) Add(req SwarmAddRequest) (SwarmControlActionResult, error) {
	if len(req.Workers) == 0 {
		return SwarmControlActionResult{}, fmt.Errorf("workers must be non-empty")
	}

	c.mu.Lock()
	if c.finishedAt != nil {
		c.mu.Unlock()
		return SwarmControlActionResult{}, fmt.Errorf("cannot add workers to finished swarm")
	}
	if len(c.workers)+len(req.Workers) > maxSwarmWorkers {
		c.mu.Unlock()
		return SwarmControlActionResult{}, fmt.Errorf("adding %d workers exceeds max %d", len(req.Workers), maxSwarmWorkers)
	}

	baseIdx := len(c.workers)
	candidate := make([]swarmWorker, baseIdx, baseIdx+len(req.Workers))
	copy(candidate, c.workers)

	for offset, raw := range req.Workers {
		rawAny := map[string]any(raw)
		w, err := parseSwarmWorker(rawAny, baseIdx+offset, 0, c.defaults)
		if err != nil {
			c.mu.Unlock()
			return SwarmControlActionResult{}, err
		}
		if c.economy {
			if w.verificationCommand != "" {
				c.mu.Unlock()
				return SwarmControlActionResult{}, fmt.Errorf("added worker[%d].verification_command cannot be set when economy is true", offset)
			}
			if len(w.allowedTools) > 0 {
				c.mu.Unlock()
				return SwarmControlActionResult{}, fmt.Errorf("added worker[%d].allowed_tools must be empty when economy is true", offset)
			}
			w.allowedTools = []string{}
			w.maxModelRequests = 1
			if w.effort == "" {
				w.effort = "minimal"
			}
		}
		if w.maxRetries == nil && c.defaultMaxRetries > 0 {
			mr := c.defaultMaxRetries
			w.maxRetries = &mr
		}
		if w.fallbackModel == "" && c.defaultFallbackModel != "" {
			w.fallbackModel = c.defaultFallbackModel
		}
		if c.topIsolation != "" && w.isolation == "" && workerIsWritable(w, c.economy) {
			w.isolation = c.topIsolation
		} else if c.overlayEnabled && w.isolation == "" && workerIsWritable(w, c.economy) {
			w.isolation = overlay.ModeOverlay
		}
		applySwarmRolePreset(&w)
		candidate = append(candidate, w)
	}

	newDepIndices, _, err := validateSwarmDAG(candidate)
	if err != nil {
		c.mu.Unlock()
		return SwarmControlActionResult{}, err
	}

	var addedIDs []string
	var addedIndices []int
	var addedLabels []string
	for i := baseIdx; i < len(candidate); i++ {
		w := candidate[i]
		c.workers = append(c.workers, w)
		c.records = append(c.records, swarmRecord{
			Index:     w.index,
			Model:     w.model,
			ID:        w.id,
			DependsOn: w.dependsOn,
			Profile:   w.profile,
			Role:      w.role,
		})
		pkgs, ver := workerBuildPackageConflicts(w, c.economy)
		c.workerPkgs = append(c.workerPkgs, pkgs)
		c.workerVerifies = append(c.workerVerifies, ver)
		c.launched = append(c.launched, false)
		c.done = append(c.done, false)
		c.succeeded = append(c.succeeded, false)
		c.failed = append(c.failed, false)
		c.recalled = append(c.recalled, false)
		c.attempts = append(c.attempts, 0)
		c.activeAttemptToken = append(c.activeAttemptToken, 0)
		c.rehydrateOnLaunch = append(c.rehydrateOnLaunch, false)
		c.queuedUpdates = append(c.queuedUpdates, nil)
		c.retryFeedback = append(c.retryFeedback, "")
		c.attemptStarted = append(c.attemptStarted, time.Time{})
		c.workerPartialChanges = append(c.workerPartialChanges, nil)
		c.workerTaskIDs = append(c.workerTaskIDs, "")
		c.pending = append(c.pending, i)
		addedIndices = append(addedIndices, i)
		label := c.workerIDOrIndex(i)
		addedLabels = append(addedLabels, label)
		addedIDs = append(addedIDs, label)
	}
	c.depIndices = newDepIndices
	if workersSlice, ok := c.rawParams["workers"].([]any); ok {
		for _, raw := range req.Workers {
			workersSlice = append(workersSlice, map[string]any(raw))
		}
		c.rawParams["workers"] = workersSlice
	}

	snap := c.snapshotLocked()
	c.mu.Unlock()

	c.writeSnapshot(snap)
	for pos, idx := range addedIndices {
		c.emitEvent("worker.added", addedLabels[pos], idx, "", "dynamically added", nil)
	}
	c.poke()
	return SwarmControlActionResult{
		Success:  true,
		Action:   "add",
		SwarmID:  c.swarmID,
		Targets:  addedIndices,
		Added:    addedIDs,
		Snapshot: snap,
	}, nil
}

func (c *swarmController) workerIDOrIndex(idx int) string {
	if idx >= 0 && idx < len(c.workers) && c.workers[idx].id != "" {
		return c.workers[idx].id
	}
	return fmt.Sprintf("#%d", idx)
}

func (c *swarmController) removeFromPendingLocked(idx int) {
	kept := c.pending[:0]
	for _, p := range c.pending {
		if p != idx {
			kept = append(kept, p)
		}
	}
	c.pending = kept
}

func (c *swarmController) releasePkgsLocked(idx int) {
	if idx < 0 || idx >= len(c.workerPkgs) {
		return
	}
	for _, pkg := range c.workerPkgs[idx] {
		st := c.activePkgs[pkg]
		if st.writers > 0 {
			st.writers--
		}
		if c.workerVerifies[idx] && st.verifiers > 0 {
			st.verifiers--
		}
		if st.writers == 0 && st.verifiers == 0 {
			delete(c.activePkgs, pkg)
		} else {
			c.activePkgs[pkg] = st
		}
	}
}

func (c *swarmController) acquirePkgsLocked(idx int) {
	if idx < 0 || idx >= len(c.workerPkgs) {
		return
	}
	for _, pkg := range c.workerPkgs[idx] {
		st := c.activePkgs[pkg]
		st.writers++
		if c.workerVerifies[idx] {
			st.verifiers++
		}
		c.activePkgs[pkg] = st
	}
}

func (c *swarmController) canLaunchLocked(idx int) bool {
	if idx < 0 || idx >= len(c.workers) || c.done[idx] || c.launched[idx] || c.pausedByFault[idx] != "" {
		return false
	}
	for _, depIdx := range c.depIndices[idx] {
		if c.waivedDeps[idx][depIdx] {
			continue
		}
		if !c.done[depIdx] || !c.succeeded[depIdx] {
			return false
		}
	}
	if c.overlayEnabled && (c.workers[idx].isolation == overlay.ModeOverlay || c.workers[idx].isolation == overlay.ModeCell) {
		return true
	}
	for _, pkg := range c.workerPkgs[idx] {
		st := c.activePkgs[pkg]
		if st.writers > 0 && (c.workerVerifies[idx] || st.verifiers > 0) {
			return false
		}
	}
	return true
}

func (c *swarmController) cascadeSkippedLocked() []int {
	var skipped []int
	for {
		changed := false
		for pos := 0; pos < len(c.pending); {
			idx := c.pending[pos]
			if c.pausedByFault[idx] != "" {
				c.pending = append(c.pending[:pos], c.pending[pos+1:]...)
				changed = true
				continue
			}
			failedDep := -1
			for _, depIdx := range c.depIndices[idx] {
				if c.waivedDeps[idx][depIdx] {
					continue
				}
				if c.failed[depIdx] {
					failedDep = depIdx
					break
				}
			}
			if failedDep < 0 {
				pos++
				continue
			}
			c.pending = append(c.pending[:pos], c.pending[pos+1:]...)
			c.done[idx] = true
			c.failed[idx] = true
			c.records[idx].State = "skipped"
			c.records[idx].Skipped = true
			depLabel := c.workerIDOrIndex(failedDep)
			if c.records[failedDep].Recalled {
				c.records[idx].Error = fmt.Sprintf("skipped: dependency %q recalled", depLabel)
			} else {
				c.records[idx].Error = fmt.Sprintf("skipped: dependency %q failed", depLabel)
			}
			skipped = append(skipped, idx)
			changed = true
		}
		if !changed {
			break
		}
	}
	return skipped
}

func (t *SubagentTool) executeSwarmControlAction(ctx context.Context, action string, params map[string]any) (*Result, error) {
	t.mu.Lock()
	workDir := t.workDir
	t.mu.Unlock()

	if action == "swarm_list" {
		includeFinished := parseBoolParam(params["include_finished"], false)
		swarms, err := ListSwarms(workDir, includeFinished)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		if swarms == nil {
			swarms = []SwarmSummary{}
		}
		return &Result{
			Success: true,
			Data: map[string]any{
				"swarms": swarms,
				"count":  len(swarms),
			},
			DisplayData: map[string]any{
				"summary": fmt.Sprintf("%d swarm(s) found", len(swarms)),
			},
		}, nil
	}

	if action == "swarm_profiles" {
		if profile := strings.TrimSpace(delegateStringParam(params, "profile")); profile != "" {
			prof, ok := pkgeusocia.ResolveWorkerProfile(profile)
			if !ok {
				return &Result{
					Success: false,
					Error:   fmt.Sprintf("unknown worker profile %q (valid: %s)", profile, strings.Join(pkgeusocia.ValidWorkerProfileNames(), ", ")),
				}, nil
			}
			return &Result{
				Success: true,
				Data:    map[string]any{"profile": prof},
				DisplayData: map[string]any{
					"summary": fmt.Sprintf("profile %s (%s)", prof.Name, prof.WriteScope),
				},
			}, nil
		}
		profiles := pkgeusocia.ListWorkerProfiles()
		return &Result{
			Success: true,
			Data: map[string]any{
				"profiles": profiles,
				"count":    len(profiles),
			},
			DisplayData: map[string]any{
				"summary": fmt.Sprintf("%d worker profile(s)", len(profiles)),
			},
		}, nil
	}

	if action == "swarm_plan" {
		targets := delegateStringSliceParam(params, "targets")
		if len(targets) == 0 {
			targets = delegateStringSliceParam(params, "resources")
		}
		goal := delegateStringParam(params, "goal")
		if goal == "" {
			goal = delegateStringParam(params, "initial_task")
		}
		autoVerify := true
		if raw, ok := params["auto_verify"]; ok {
			autoVerify = parseBoolParam(raw, true)
		}
		fileSlices := parseBoolParam(params["file_slices"], false)
		opts := overlay.PlanOptions{
			Model:                delegateStringParam(params, "model"),
			Effort:               delegateStringParam(params, "effort"),
			Isolation:            delegateStringParam(params, "isolation"),
			MaxConcurrency:       parseInt(params["max_concurrency"], 0),
			MaxFilesPerWorker:    parseInt(params["max_files_per_worker"], 0),
			MaxEntitiesPerWorker: parseInt(params["max_entities_per_worker"], 0),
			AutoVerify:           autoVerify,
		}
		var (
			plan overlay.SwarmPlan
			err  error
		)
		if fileSlices {
			plan, err = overlay.PlanSwarmDAG(workDir, goal, targets, opts)
		} else {
			plan, err = overlay.PlanEntitySlices(workDir, goal, targets, opts)
		}
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		eusBytes, err := pkgeusocia.RenderPlanEUS(plan)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{
			Success: true,
			Data: map[string]any{
				"eus":     string(eusBytes),
				"workers": len(plan.Workers),
				"waves":   plan.Waves,
			},
			DisplayData: map[string]any{
				"summary": fmt.Sprintf("planned %d workers across %d waves (.eus)", len(plan.Workers), len(plan.Waves)),
			},
		}, nil
	}

	swarmID := delegateStringParam(params, "swarm_id")
	var cli *SwarmControlClient
	var err error
	if controlDir := delegateStringParam(params, "control_dir"); controlDir != "" {
		cli, err = NewSwarmControlClient(controlDir)
	} else {
		cli, _, err = NewSwarmControlClientForSwarm(workDir, swarmID)
	}
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	switch action {
	case "swarm_status":
		snap, err := cli.Status(ctx)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"snapshot": snap}}, nil
	case "swarm_steer":
		res, err := cli.Steer(ctx, SwarmSteerRequest{
			Target:  delegateStringParam(params, "target"),
			Message: delegateStringParam(params, "message"),
		})
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"control": res}}, nil
	case "swarm_enrich":
		res, err := cli.Enrich(ctx, SwarmEnrichRequest{
			Target:    delegateStringParam(params, "target"),
			Message:   delegateStringParam(params, "message"),
			Files:     delegateStringSliceParam(params, "files"),
			Rehydrate: parseBoolParam(params["rehydrate"], false),
		})
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"control": res}}, nil
	case "swarm_redirect":
		var maxReqPtr *int
		if raw, ok := params["max_model_requests"]; ok && raw != nil {
			v := parseInt(raw, 0)
			maxReqPtr = &v
		}
		res, err := cli.Redirect(ctx, SwarmRedirectRequest{
			Target:              delegateStringParam(params, "target"),
			Task:                delegateStringParam(params, "initial_task"),
			Model:               delegateStringParam(params, "model"),
			Resources:           delegateStringSliceParam(params, "resources"),
			VerificationCommand: delegateStringParam(params, "verification_command"),
			MaxModelRequests:    maxReqPtr,
			Restart:             parseBoolParam(params["restart"], false),
		})
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"control": res}}, nil
	case "swarm_recall":
		res, err := cli.Recall(ctx, SwarmRecallRequest{
			Target:    delegateStringParam(params, "target"),
			Reason:    delegateStringParam(params, "reason"),
			Requeue:   parseBoolParam(params["requeue"], false),
			NoCascade: parseBoolParam(params["no_cascade"], false),
		})
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"control": res}}, nil
	case "swarm_pause":
		res, err := cli.Pause(ctx, SwarmPauseRequest{Reason: delegateStringParam(params, "reason")})
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"control": res}}, nil
	case "swarm_resume":
		res, err := cli.Resume(ctx)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"control": res}}, nil
	case "swarm_add":
		var added []map[string]any
		if rawWorkers, ok := params["workers"].([]any); ok && len(rawWorkers) > 0 {
			added = make([]map[string]any, 0, len(rawWorkers))
			for _, rw := range rawWorkers {
				if m, ok := rw.(map[string]any); ok {
					added = append(added, m)
				}
			}
		} else if eusSrc := delegateStringParam(params, "eus"); eusSrc != "" {
			allowSunset := parseBoolParam(params["allow_sunset"], false)
			compiled, _, _, cerr := pkgeusocia.CompileWorkers("inline.eus", []byte(eusSrc), pkgeusocia.CompileOptions{
				AllowSunset: allowSunset,
				CheckClaims: true,
				WorkDir:     workDir,
			})
			if cerr != nil {
				return &Result{Success: false, Error: cerr.Error()}, nil
			}
			added = compiled
		}
		res, err := cli.Add(ctx, SwarmAddRequest{Workers: added})
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"control": res}}, nil
	case "swarm_abort":
		res, err := cli.Abort(ctx, SwarmAbortRequest{Reason: delegateStringParam(params, "reason")})
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"control": res}}, nil
	default:
		return &Result{Success: false, Error: fmt.Sprintf("unknown swarm control action: %s", action)}, nil
	}
}
