package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/scratch"
)

const maxRecentControlEvents = 256

// SwarmDiffResult holds staged overlay diffs and structural deltas for a worker or batch.
type SwarmDiffResult struct {
	WorkerID          string   `json:"worker_id,omitempty"`
	Files             []string `json:"files,omitempty"`
	Diff              string   `json:"diff,omitempty"`
	ModifiedSymbols   []string `json:"modified_symbols,omitempty"`
	ChangedSignatures []string `json:"changed_signatures,omitempty"`
	ImpactedFiles     []string `json:"impacted_files,omitempty"`
	SignatureChanged  bool     `json:"signature_changed,omitempty"`
}

// SwarmWorkerSignalRequest represents an upward signal from a running swarm worker.
type SwarmWorkerSignalRequest struct {
	WorkerID  string   `json:"worker_id,omitempty"`
	Action    string   `json:"action"`
	Kind      string   `json:"kind,omitempty"`
	Message   string   `json:"message"`
	Resources []string `json:"resources,omitempty"`
}

// SwarmGrantScopeRequest dynamically expands a worker's declared resources.
type SwarmGrantScopeRequest struct {
	Target    string   `json:"target"`
	Resources []string `json:"resources"`
	Message   string   `json:"message,omitempty"`
}

// SwarmFaultResolveRequest approves requested resources for a faulted worker and
// resumes dependents paused by that worker's scope fault.
type SwarmFaultResolveRequest struct {
	WorkerID         string   `json:"worker_id"`
	ApproveResources []string `json:"approve_resources,omitempty"`
	ResumeDependents bool     `json:"resume_dependents,omitempty"`
}

// SwarmScratchPutResult is the JSON envelope returned by /v1/scratch/put.
type SwarmScratchPutResult struct {
	Entry   scratch.Entry `json:"entry"`
	Backend string        `json:"backend"`
}

// SwarmScratchQueryResult is the JSON envelope returned by /v1/scratch/query.
type SwarmScratchQueryResult struct {
	Hits    []scratch.Hit `json:"hits"`
	Count   int           `json:"count"`
	Backend string        `json:"backend"`
}

// SwarmWaitUntilResult is returned by /v1/wait when a matching event fires or the swarm ends.
type SwarmWaitUntilResult struct {
	Matched  bool               `json:"matched"`
	Event    *swarmControlEvent `json:"event,omitempty"`
	Snapshot SwarmStateSnapshot `json:"snapshot"`
}

// NewSwarmControlClientFromSocket connects directly to a swarm Unix control socket.
func NewSwarmControlClientFromSocket(socketPath string) (*SwarmControlClient, error) {
	sock := strings.TrimSpace(socketPath)
	if sock == "" {
		return nil, fmt.Errorf("socket path is required")
	}
	client := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", sock)
			},
		},
	}
	return &SwarmControlClient{
		socketPath: sock,
		httpClient: client,
	}, nil
}

func (c *swarmController) scratchNamespace() string {
	if c == nil {
		return ""
	}
	if ns := strings.TrimSpace(c.scratchNS); ns != "" {
		return ns
	}
	return c.swarmID
}

func (c *swarmController) scratchDBPath() string {
	if c == nil {
		return ""
	}
	if custom := strings.TrimSpace(c.scratchDir); custom != "" {
		if strings.HasSuffix(strings.ToLower(custom), ".csdb") {
			return custom
		}
		return filepath.Join(custom, "scratch.csdb")
	}
	if strings.TrimSpace(c.controlDir) == "" {
		return ""
	}
	return filepath.Join(c.controlDir, "scratch.csdb")
}

func (c *swarmController) initScratchStore(disabled bool) {
	if c == nil {
		return
	}
	dbPath := c.scratchDBPath()
	isExternal := strings.TrimSpace(c.scratchDir) != ""
	var store scratch.Store
	if !disabled && dbPath != "" && !scratch.IsDisabledByEnv() {
		if isExternal {
			if mkErr := os.MkdirAll(filepath.Dir(dbPath), 0o700); mkErr != nil {
				dbPath = ""
			}
		}
		if dbPath != "" {
			opened, err := scratch.Open(dbPath, configuredScratchOptions())
			if err == nil {
				store = opened
			}
		}
	}
	var grpcSrv *scratch.GRPCServer
	var grpcAddr string
	if store != nil {
		if srv, err := scratch.StartGRPCServer(store); err == nil {
			grpcSrv = srv
			grpcAddr = srv.Addr()
		}
	}
	if store == nil {
		store = scratch.NewDisabledStore()
	}
	c.scratchMu.Lock()
	prev := c.scratchStore
	prevGRPC := c.scratchGRPC
	c.externalScratch = isExternal
	c.scratchStore = store
	c.scratchGRPC = grpcSrv
	c.scratchGRPCAddr = grpcAddr
	c.scratchMu.Unlock()
	if prevGRPC != nil {
		_ = prevGRPC.Close()
	}
	if prev != nil {
		_ = prev.Close()
	}
}

// SetScratchDisabled swaps the controller's scratch store between enabled CorkScrewDB and no-op disabled mode.
func (c *swarmController) SetScratchDisabled(disabled bool) error {
	if c == nil {
		return nil
	}
	c.initScratchStore(disabled)
	c.mu.Lock()
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.writeSnapshot(snap)
	return nil
}

func (c *swarmController) closeScratchStore() bool {
	if c == nil {
		return false
	}
	c.scratchMu.Lock()
	store := c.scratchStore
	grpcSrv := c.scratchGRPC
	external := c.externalScratch
	c.scratchStore = nil
	c.scratchGRPC = nil
	c.scratchGRPCAddr = ""
	c.scratchMu.Unlock()
	if grpcSrv != nil {
		_ = grpcSrv.Close()
	}
	if store != nil {
		_ = store.Close()
	}
	return external
}

func (c *swarmController) scratchGRPCAddress() string {
	if c == nil {
		return ""
	}
	c.scratchMu.Lock()
	addr := c.scratchGRPCAddr
	c.scratchMu.Unlock()
	return addr
}

func (c *swarmController) currentScratchStore() scratch.Store {
	if c == nil {
		return scratch.NewDisabledStore()
	}
	c.scratchMu.Lock()
	store := c.scratchStore
	c.scratchMu.Unlock()
	if store == nil {
		return scratch.NewDisabledStore()
	}
	return store
}

func (c *swarmController) scratchStoreBackend() string {
	return c.currentScratchStore().Backend()
}

func (c *swarmController) recordAndNotifyEvent(ev swarmControlEvent) {
	if c == nil {
		return
	}
	c.eventMu.Lock()
	c.recentEvents = append(c.recentEvents, ev)
	if len(c.recentEvents) > maxRecentControlEvents {
		drop := len(c.recentEvents) - maxRecentControlEvents
		c.recentEvents = append([]swarmControlEvent(nil), c.recentEvents[drop:]...)
	}
	if c.eventNotifyCh != nil {
		close(c.eventNotifyCh)
	}
	c.eventNotifyCh = make(chan struct{})
	c.eventMu.Unlock()
}

func (c *swarmController) Diff(ctx context.Context, workerID string) (SwarmDiffResult, error) {
	if ctx != nil && ctx.Err() != nil {
		return SwarmDiffResult{}, ctx.Err()
	}
	workerID = strings.TrimSpace(workerID)
	out := SwarmDiffResult{WorkerID: workerID}
	if c == nil || c.batch == nil || c.batch.reconciler == nil {
		return out, nil
	}
	var workerRunIDs []string
	if workerID != "" {
		c.mu.Lock()
		targets, err := c.resolveTargetsLocked(workerID)
		if err == nil {
			for _, idx := range targets {
				if rid := strings.TrimSpace(c.records[idx].RunID); rid != "" {
					workerRunIDs = append(workerRunIDs, rid)
				} else if id := strings.TrimSpace(c.workers[idx].id); id != "" {
					workerRunIDs = append(workerRunIDs, id)
				}
			}
		}
		c.mu.Unlock()
		if len(workerRunIDs) == 0 {
			workerRunIDs = []string{workerID}
		}
	}
	changes, err := c.batch.reconciler.ExportStagedChanges(workerRunIDs)
	if err != nil {
		return out, err
	}
	if len(changes) == 0 {
		return out, nil
	}
	out.Diff = overlay.UnifiedDiffForChanges(changes)
	for _, ch := range changes {
		if ch.RelPath != "" && !slices.Contains(out.Files, ch.RelPath) {
			out.Files = append(out.Files, ch.RelPath)
		}
	}
	if delta, derr := overlay.AnalyzeChanges(c.workDir, changes); derr == nil {
		if len(delta.ChangedFiles) > 0 {
			out.Files = delta.ChangedFiles
		}
		out.ModifiedSymbols = delta.ModifiedSymbols
		out.ChangedSignatures = delta.ChangedSignatures
		out.ImpactedFiles = delta.ImpactedFiles
		out.SignatureChanged = delta.SignatureChanged
	}
	return out, nil
}

func (c *swarmController) ScratchPut(ctx context.Context, entry scratch.Entry) (SwarmScratchPutResult, error) {
	store := c.currentScratchStore()
	if strings.TrimSpace(entry.SwarmID) == "" {
		entry.SwarmID = c.scratchNamespace()
	}
	saved, err := store.Put(ctx, entry)
	if err != nil {
		return SwarmScratchPutResult{}, err
	}
	return SwarmScratchPutResult{Entry: saved, Backend: store.Backend()}, nil
}

func (c *swarmController) ScratchQuery(ctx context.Context, q scratch.QueryOptions) (SwarmScratchQueryResult, error) {
	store := c.currentScratchStore()
	if strings.TrimSpace(q.SwarmID) == "" && strings.TrimSpace(c.scratchNS) != "" {
		q.SwarmID = strings.TrimSpace(c.scratchNS)
	}
	hits, err := store.Query(ctx, q)
	if err != nil {
		return SwarmScratchQueryResult{}, err
	}
	if hits == nil {
		hits = []scratch.Hit{}
	}
	return SwarmScratchQueryResult{
		Hits:    hits,
		Count:   len(hits),
		Backend: store.Backend(),
	}, nil
}

func (c *swarmController) WorkerSignal(ctx context.Context, req SwarmWorkerSignalRequest) (SwarmControlActionResult, error) {
	if ctx != nil && ctx.Err() != nil {
		return SwarmControlActionResult{}, ctx.Err()
	}
	action := strings.TrimSpace(req.Action)
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		return SwarmControlActionResult{}, fmt.Errorf("message is required")
	}
	var evType string
	switch action {
	case "expand_scope":
		evType = "worker.needs_scope"
	case "ask":
		evType = "worker.question"
	case "blocked":
		evType = "worker.blocked"
	case "escalate":
		evType = "worker.faulted"
	default:
		return SwarmControlActionResult{}, fmt.Errorf("action must be expand_scope, ask, blocked, or escalate")
	}

	idx := -1
	runID := ""
	workerLabel := strings.TrimSpace(req.WorkerID)
	var faultDigest *SwarmFaultDigest
	var pausedDeps []string
	c.mu.Lock()
	if workerLabel != "" {
		if targets, err := c.resolveTargetsLocked(workerLabel); err == nil && len(targets) > 0 {
			idx = targets[0]
			runID = c.records[idx].RunID
			if label := c.workerIDOrIndex(idx); label != "" {
				workerLabel = label
			}
		}
	}
	if action == "escalate" && idx >= 0 {
		fd := c.recordWorkerFaultLocked(idx, req.Kind, msg, req.Resources)
		faultDigest = &fd
		pausedDeps = fd.PausedDependents
	}
	snap := c.snapshotLocked()
	coord := c.coordinator
	c.mu.Unlock()
	if action == "escalate" && runID != "" && coord != nil {
		_, _ = coord.Cancel(context.Background(), runID, "escalated fault: "+truncateFaultText(msg, 120))
	}
	if action == "escalate" {
		c.poke()
	}
	if workerLabel != "" || action == "escalate" {
		c.writeSnapshot(snap)
	}
	data := map[string]any{"action": action}
	if faultDigest != nil {
		data["fault"] = *faultDigest
	}
	if len(pausedDeps) > 0 {
		data["paused_dependents"] = pausedDeps
	}
	if len(req.Resources) > 0 {
		data["resources"] = append([]string(nil), req.Resources...)
	}
	c.emitEvent(evType, workerLabel, idx, runID, msg, data)
	c.mu.Lock()
	snap = c.snapshotLocked()
	c.mu.Unlock()
	return SwarmControlActionResult{
		Success:  true,
		Action:   "worker_signal",
		SwarmID:  c.swarmID,
		Message:  msg,
		Snapshot: snap,
	}, nil
}

const maxSwarmFaultDigestChars = 1200

func truncateFaultText(raw string, limit int) string {
	trimmed := strings.TrimSpace(raw)
	if limit <= 0 || len(trimmed) <= limit {
		return trimmed
	}
	if limit <= 3 {
		return trimmed[:limit]
	}
	return trimmed[:limit-3] + "..."
}

func (c *swarmController) recordWorkerFaultLocked(idx int, kind, reason string, requested []string) SwarmFaultDigest {
	workerLabel := c.workerIDOrIndex(idx)
	if strings.TrimSpace(kind) == "" {
		kind = "scope_fault"
	}
	c.done[idx] = true
	c.failed[idx] = true
	c.records[idx].State = "faulted"
	c.records[idx].Error = fmt.Sprintf("fault (%s): %s", kind, truncateFaultText(reason, 240))

	// Pause ONLY transitive downstream dependents; unrelated branches continue running.
	n := len(c.workers)
	dependents := make([][]int, n)
	for childIdx, deps := range c.depIndices {
		for _, depIdx := range deps {
			if c.waivedDeps[childIdx][depIdx] {
				continue
			}
			dependents[depIdx] = append(dependents[depIdx], childIdx)
		}
	}
	visited := map[int]bool{idx: true}
	queue := append([]int(nil), dependents[idx]...)
	var paused []string
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if visited[cur] {
			continue
		}
		visited[cur] = true
		queue = append(queue, dependents[cur]...)
		if c.done[cur] || c.launched[cur] {
			continue
		}
		c.removeFromPendingLocked(cur)
		c.pausedByFault[cur] = workerLabel
		c.records[cur].State = "paused"
		c.records[cur].Error = fmt.Sprintf("paused: upstream worker %q faulted", workerLabel)
		paused = append(paused, c.workerIDOrIndex(cur))
	}
	c.removeFromPendingLocked(idx)

	reqCopy := append([]string(nil), requested...)
	if len(reqCopy) > 8 {
		reqCopy = reqCopy[:8]
	}
	budget := maxSwarmFaultDigestChars - len(workerLabel) - len(kind) - len(strings.Join(reqCopy, ",")) - len(strings.Join(paused, ",")) - 64
	if budget < 120 {
		budget = 120
	}
	fd := SwarmFaultDigest{
		WorkerID:           workerLabel,
		Kind:               kind,
		Reason:             truncateFaultText(reason, budget),
		RequestedResources: reqCopy,
		PausedDependents:   paused,
		Timestamp:          time.Now().UTC(),
	}
	c.faults = append(c.faults, fd)
	return fd
}

func (c *swarmController) GrantScope(ctx context.Context, req SwarmGrantScopeRequest) (SwarmControlActionResult, error) {
	if len(req.Resources) == 0 {
		return SwarmControlActionResult{}, fmt.Errorf("resources are required")
	}
	validated := make([]string, 0, len(req.Resources))
	for _, raw := range req.Resources {
		res, err := validateGrantScopeResource(raw)
		if err != nil {
			return SwarmControlActionResult{}, err
		}
		if !slices.Contains(validated, res) {
			validated = append(validated, res)
		}
	}
	c.mu.Lock()
	targets, err := c.resolveTargetsLocked(req.Target)
	if err != nil {
		c.mu.Unlock()
		return SwarmControlActionResult{}, err
	}
	for _, idx := range targets {
		if c.done[idx] {
			id := c.workerIDOrIndex(idx)
			c.mu.Unlock()
			return SwarmControlActionResult{}, fmt.Errorf("worker %q is already finished", id)
		}
	}
	var addedAll []string
	for _, idx := range targets {
		for _, r := range validated {
			if !slices.Contains(c.workers[idx].resources, r) {
				c.workers[idx].resources = append(c.workers[idx].resources, r)
			}
			if !slices.Contains(addedAll, r) {
				addedAll = append(addedAll, r)
			}
		}
		if c.rehydrateOnLaunch != nil && !c.launched[idx] {
			c.rehydrateOnLaunch[idx] = true
		}
	}
	c.mu.Unlock()

	note := strings.TrimSpace(req.Message)
	if note == "" {
		note = "granted scope: " + strings.Join(addedAll, ", ")
	} else {
		note = note + " (granted scope: " + strings.Join(addedAll, ", ") + ")"
	}
	if err := c.deliverMessageToTargets(ctx, targets, "[SCOPE GRANTED]", note, "worker.scope_granted"); err != nil {
		return SwarmControlActionResult{}, err
	}
	c.mu.Lock()
	snap := c.snapshotLocked()
	c.mu.Unlock()
	return SwarmControlActionResult{
		Success:  true,
		Action:   "grant_scope",
		SwarmID:  c.swarmID,
		Targets:  targets,
		Added:    addedAll,
		Message:  note,
		Snapshot: snap,
	}, nil
}

func validateGrantScopeResource(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("resource path cannot be empty")
	}
	pathPart := trimmed
	declPart := ""
	if idx := strings.IndexByte(trimmed, ':'); idx >= 0 {
		pathPart = strings.TrimSpace(trimmed[:idx])
		declPart = strings.TrimSpace(trimmed[idx:])
	}
	if pathPart == "" || filepath.IsAbs(pathPart) {
		return "", fmt.Errorf("invalid resource path %q: must be relative to workspace", raw)
	}
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(pathPart)))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("invalid resource path %q: escapes workspace", raw)
	}
	if declPart != "" {
		return clean + declPart, nil
	}
	return clean, nil
}

func (c *swarmController) WaitUntil(ctx context.Context, events []string) (SwarmWaitUntilResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	want := map[string]bool{}
	for _, ev := range events {
		if s := strings.TrimSpace(ev); s != "" {
			want[s] = true
		}
	}
	check := func(startIdx int) (SwarmWaitUntilResult, int, chan struct{}, bool) {
		c.eventMu.Lock()
		n := len(c.recentEvents)
		for i := startIdx; i < n; i++ {
			ev := c.recentEvents[i]
			if len(want) == 0 || want[ev.Type] || want[ev.WorkerID] || (ev.WorkerID != "" && want[ev.WorkerID+":"+ev.Type]) {
				evCopy := ev
				c.eventMu.Unlock()
				c.mu.Lock()
				snap := c.snapshotLocked()
				c.mu.Unlock()
				return SwarmWaitUntilResult{Matched: true, Event: &evCopy, Snapshot: snap}, n, nil, true
			}
		}
		ch := c.eventNotifyCh
		c.eventMu.Unlock()

		c.mu.Lock()
		snap := c.snapshotLocked()
		c.mu.Unlock()
		if snap.State != "running" {
			return SwarmWaitUntilResult{Matched: false, Snapshot: snap}, n, nil, true
		}
		return SwarmWaitUntilResult{}, n, ch, false
	}

	cursor := 0
	for {
		res, nextCursor, notifyCh, ready := check(cursor)
		if ready {
			return res, nil
		}
		cursor = nextCursor
		if notifyCh == nil {
			select {
			case <-ctx.Done():
				return SwarmWaitUntilResult{}, ctx.Err()
			case <-time.After(25 * time.Millisecond):
			}
			continue
		}
		select {
		case <-ctx.Done():
			return SwarmWaitUntilResult{}, ctx.Err()
		case <-notifyCh:
		}
	}
}

func (c *swarmController) handleDiff(w http.ResponseWriter, r *http.Request) {
	workerID := strings.TrimSpace(r.URL.Query().Get("worker_id"))
	if r.Method == http.MethodPost {
		var body struct {
			WorkerID string `json:"worker_id"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err == nil && strings.TrimSpace(body.WorkerID) != "" {
			workerID = strings.TrimSpace(body.WorkerID)
		}
	} else if r.Method != http.MethodGet {
		writeHTTPJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	res, err := c.Diff(r.Context(), workerID)
	if err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeHTTPJSON(w, http.StatusOK, res)
}

func (c *swarmController) handleScratchPut(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeHTTPJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var entry scratch.Entry
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&entry); err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("decode scratch put: %v", err)})
		return
	}
	res, err := c.ScratchPut(r.Context(), entry)
	if err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeHTTPJSON(w, http.StatusOK, res)
}

func (c *swarmController) handleScratchQuery(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeHTTPJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var q scratch.QueryOptions
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&q); err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("decode scratch query: %v", err)})
		return
	}
	res, err := c.ScratchQuery(r.Context(), q)
	if err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeHTTPJSON(w, http.StatusOK, res)
}

func (c *swarmController) handleWorkerSignal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeHTTPJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req SwarmWorkerSignalRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("decode worker signal: %v", err)})
		return
	}
	res, err := c.WorkerSignal(r.Context(), req)
	if err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, SwarmControlActionResult{Success: false, Action: "worker_signal", SwarmID: c.swarmID, Error: err.Error()})
		return
	}
	writeHTTPJSON(w, http.StatusOK, res)
}

func (c *swarmController) handleGrantScope(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeHTTPJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req SwarmGrantScopeRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("decode grant scope: %v", err)})
		return
	}
	res, err := c.GrantScope(r.Context(), req)
	if err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, SwarmControlActionResult{Success: false, Action: "grant_scope", SwarmID: c.swarmID, Error: err.Error()})
		return
	}
	writeHTTPJSON(w, http.StatusOK, res)
}

func (c *swarmController) handleWaitUntil(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeHTTPJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	rawEvents := strings.TrimSpace(r.URL.Query().Get("events"))
	var events []string
	if rawEvents != "" {
		for _, tok := range strings.Split(rawEvents, ",") {
			if s := strings.TrimSpace(tok); s != "" {
				events = append(events, s)
			}
		}
	}
	res, err := c.WaitUntil(r.Context(), events)
	if err != nil {
		status := http.StatusBadRequest
		if r.Context().Err() != nil {
			status = http.StatusRequestTimeout
		}
		writeHTTPJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeHTTPJSON(w, http.StatusOK, res)
}

func (c *SwarmControlClient) Diff(ctx context.Context, workerID string) (SwarmDiffResult, error) {
	var out SwarmDiffResult
	route := "/v1/diff"
	if strings.TrimSpace(workerID) != "" {
		route += "?worker_id=" + url.QueryEscape(strings.TrimSpace(workerID))
	}
	if err := c.doJSON(ctx, http.MethodGet, route, nil, &out); err != nil {
		return SwarmDiffResult{}, err
	}
	return out, nil
}

func (c *SwarmControlClient) ScratchPut(ctx context.Context, entry scratch.Entry) (SwarmScratchPutResult, error) {
	var out SwarmScratchPutResult
	if err := c.doJSON(ctx, http.MethodPost, "/v1/scratch/put", entry, &out); err != nil {
		return SwarmScratchPutResult{}, err
	}
	return out, nil
}

func (c *SwarmControlClient) ScratchQuery(ctx context.Context, q scratch.QueryOptions) (SwarmScratchQueryResult, error) {
	var out SwarmScratchQueryResult
	if err := c.doJSON(ctx, http.MethodPost, "/v1/scratch/query", q, &out); err != nil {
		return SwarmScratchQueryResult{}, err
	}
	return out, nil
}

func (c *SwarmControlClient) WorkerSignal(ctx context.Context, req SwarmWorkerSignalRequest) (SwarmControlActionResult, error) {
	return c.postAction(ctx, "/v1/worker_signal", req)
}

func (c *swarmController) ResolveFault(ctx context.Context, req SwarmFaultResolveRequest) (SwarmControlActionResult, error) {
	_ = ctx
	workerID := strings.TrimSpace(req.WorkerID)
	if workerID == "" {
		return SwarmControlActionResult{}, fmt.Errorf("worker_id is required")
	}
	var validated []string
	for _, raw := range req.ApproveResources {
		res, err := validateGrantScopeResource(raw)
		if err != nil {
			return SwarmControlActionResult{}, err
		}
		if !slices.Contains(validated, res) {
			validated = append(validated, res)
		}
	}
	c.mu.Lock()
	targetIdx := -1
	for i := range c.workers {
		if c.workerIDOrIndex(i) == workerID {
			targetIdx = i
			break
		}
	}
	var added []string
	if targetIdx >= 0 && len(validated) > 0 {
		for _, r := range validated {
			if !slices.Contains(c.workers[targetIdx].resources, r) {
				c.workers[targetIdx].resources = append(c.workers[targetIdx].resources, r)
				added = append(added, r)
			}
		}
		if c.rehydrateOnLaunch != nil && !c.launched[targetIdx] {
			c.rehydrateOnLaunch[targetIdx] = true
		}
	}
	resumedCount := 0
	if req.ResumeDependents {
		for depIdx, owner := range c.pausedByFault {
			if owner != workerID {
				continue
			}
			delete(c.pausedByFault, depIdx)
			if depIdx >= 0 && depIdx < len(c.workers) && !c.done[depIdx] && !c.launched[depIdx] && !slices.Contains(c.pending, depIdx) {
				c.pending = append(c.pending, depIdx)
				resumedCount++
			}
		}
	}
	remaining := c.faults[:0]
	resolvedCount := 0
	for _, f := range c.faults {
		if f.WorkerID == workerID {
			resolvedCount++
			continue
		}
		remaining = append(remaining, f)
	}
	c.faults = remaining
	snap := c.snapshotLocked()
	c.mu.Unlock()

	msg := fmt.Sprintf("resolved %d fault(s) for %s; approved %d resource(s); resumed %d dependent(s)", resolvedCount, workerID, len(added), resumedCount)
	c.writeSnapshot(snap)
	c.emitEvent("swarm.fault_resolved", workerID, targetIdx, "", msg, map[string]any{
		"approved_resources": added,
		"resumed_dependents": resumedCount,
	})
	c.poke()
	return SwarmControlActionResult{
		Success:  true,
		Action:   "resolve_fault",
		SwarmID:  c.swarmID,
		Added:    added,
		Message:  msg,
		Snapshot: snap,
	}, nil
}

func (c *swarmController) handleResolveFault(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeHTTPJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req SwarmFaultResolveRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	res, err := c.ResolveFault(r.Context(), req)
	if err != nil {
		writeHTTPJSON(w, http.StatusBadRequest, SwarmControlActionResult{Success: false, Action: "resolve_fault", SwarmID: c.swarmID, Error: err.Error()})
		return
	}
	writeHTTPJSON(w, http.StatusOK, res)
}

func (c *SwarmControlClient) GrantScope(ctx context.Context, req SwarmGrantScopeRequest) (SwarmControlActionResult, error) {
	return c.postAction(ctx, "/v1/grant_scope", req)
}

func (c *SwarmControlClient) ResolveFault(ctx context.Context, req SwarmFaultResolveRequest) (SwarmControlActionResult, error) {
	return c.postAction(ctx, "/v1/resolve-fault", req)
}

func (c *SwarmControlClient) WaitUntil(ctx context.Context, events []string) (SwarmWaitUntilResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	route := "/v1/wait"
	if len(events) > 0 {
		route += "?events=" + url.QueryEscape(strings.Join(events, ","))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://buckley.swarm"+route, nil)
	if err != nil {
		return SwarmWaitUntilResult{}, err
	}
	waitClient := &http.Client{Transport: c.httpClient.Transport}
	resp, err := waitClient.Do(req)
	if err != nil {
		return SwarmWaitUntilResult{}, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return SwarmWaitUntilResult{}, err
	}
	var out SwarmWaitUntilResult
	if len(data) > 0 {
		_ = json.Unmarshal(data, &out)
	}
	if resp.StatusCode >= 400 {
		var errEnv struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &errEnv) == nil && errEnv.Error != "" {
			return SwarmWaitUntilResult{}, fmt.Errorf("%s", errEnv.Error)
		}
		return SwarmWaitUntilResult{}, fmt.Errorf("control server %s: status %d", route, resp.StatusCode)
	}
	return out, nil
}
