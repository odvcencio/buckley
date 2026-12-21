package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/odvcencio/cells"
	"github.com/odvcencio/eusocia/history"

	"m31labs.dev/buckley/pkg/config"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
	"m31labs.dev/buckley/pkg/ipc/gosxui"
	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/rules"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

const (
	portholeCapsTTL         = 30 * time.Second
	portholeRemoteTTL       = 15 * time.Second
	portholeRemoteTimeout   = 1200 * time.Millisecond
	portholeMaxPulseSwarms  = 5
	portholeMaxEusFiles     = 30
	portholeMaxSwarmList    = 40
	portholeMaxAuditLines   = 100
)

func defaultArbiterAuditPath() string {
	if raw := strings.TrimSpace(os.Getenv("BUCKLEY_ARBITER_AUDIT_LOG")); raw != "" {
		if strings.EqualFold(raw, "off") || strings.EqualFold(raw, "false") || raw == "0" {
			return ""
		}
		return raw
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".buckley", "arbiter-audit.jsonl")
}

type systemTelemetryAdapter struct {
	appCfg      *config.Config
	projectRoot string
	auditPath   string

	capsMu   sync.Mutex
	capsAt   time.Time
	capsVal  cells.Capabilities
	capsHave bool

	rulesMu     sync.Mutex
	rulesEngine *rules.Engine

	remoteMu   sync.Mutex
	remoteAt   time.Time
	remoteVal  []gosxui.InstanceView
	remoteHave bool
}

func newSystemTelemetryAdapter(appCfg *config.Config, projectRoot string) *systemTelemetryAdapter {
	return &systemTelemetryAdapter{
		appCfg:      appCfg,
		projectRoot: strings.TrimSpace(projectRoot),
		auditPath:   defaultArbiterAuditPath(),
	}
}

func (a *systemTelemetryAdapter) cachedCaps(ctx context.Context, projectRoot string) (cells.Capabilities, bool) {
	a.capsMu.Lock()
	if a.capsHave && time.Since(a.capsAt) < portholeCapsTTL {
		caps := a.capsVal
		a.capsMu.Unlock()
		return caps, true
	}
	a.capsMu.Unlock()

	root := strings.TrimSpace(projectRoot)
	if root == "" {
		root = a.projectRoot
	}
	if root == "" {
		root = "."
	}
	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	caps, err := overlay.ProbeCellCapabilities(pctx, root)
	if err != nil {
		return cells.Capabilities{}, false
	}
	a.capsMu.Lock()
	a.capsVal = caps
	a.capsAt = time.Now()
	a.capsHave = true
	a.capsMu.Unlock()
	return caps, true
}

func (a *systemTelemetryAdapter) getRulesEngine() (*rules.Engine, error) {
	a.rulesMu.Lock()
	defer a.rulesMu.Unlock()
	if a.rulesEngine != nil {
		return a.rulesEngine, nil
	}
	var opts []rules.Option
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		opts = append(opts, rules.WithUserOverrides(filepath.Join(home, ".buckley", "rules")))
	}
	eng, err := rules.NewEngine(opts...)
	if err != nil {
		return nil, err
	}
	a.rulesEngine = eng
	return eng, nil
}

func (a *systemTelemetryAdapter) SystemPulse(ctx context.Context, projectRoot string) gosxui.SystemPulseView {
	var pulse gosxui.SystemPulseView
	if host, err := os.Hostname(); err == nil && strings.TrimSpace(host) != "" {
		pulse.Hostname = strings.TrimSpace(host)
	} else {
		pulse.Hostname = "localhost"
	}
	if caps, ok := a.cachedCaps(ctx, projectRoot); ok {
		pulse.IsolationBackend = caps.Backend
		pulse.IsolationTier = caps.MaxTier
		pulse.TrustBoundary = caps.TrustBoundary
		pulse.Landlock = caps.Landlock
		pulse.LandlockABI = caps.LandlockABI
		pulse.KVM = caps.KVM
		pulse.OverlayFS = caps.OverlayFS
	}
	if swarms, err := builtin.ListAllSwarms(portholeMaxSwarmList); err == nil {
		pulse.TotalSwarms = len(swarms)
		cacheWeight := 0
		cacheSum := 0.0
		inspected := 0
		for _, sw := range swarms {
			if sw.State == "running" || sw.State == "starting" || sw.State == "paused" {
				pulse.ActiveSwarms++
			}
			pulse.TotalWorkers += sw.Workers
			if inspected < portholeMaxPulseSwarms && sw.ControlDir != "" {
				inspected++
				if snap, serr := builtin.InspectSwarm(sw.ControlDir); serr == nil {
					pulse.TotalSwarmCostUSD += snap.TotalCostUSD
					w := snap.Usage.CacheReadTokens + snap.Usage.CacheWriteTokens
					if w > 0 {
						cacheSum += snap.CacheHitRate * float64(w)
						cacheWeight += w
					} else if snap.CacheHitRate > 0 {
						cacheSum += snap.CacheHitRate
						cacheWeight++
					}
				}
			}
		}
		if cacheWeight > 0 {
			pulse.MeanCacheHitRate = cacheSum / float64(cacheWeight)
		}
	}
	if eng, err := a.getRulesEngine(); err == nil {
		pulse.ArbiterDomains = len(eng.Domains())
	}
	pulse.ArbiterFired = len(rules.ReadAuditEvents(a.auditPath, portholeMaxAuditLines))
	pulse.PipelineCount = len(pkgeusocia.ListTemplates()) + len(discoverWorkspaceEUS(a.effectiveRoot(projectRoot)))

	isoSummary := "shared-host"
	if pulse.IsolationBackend != "" {
		isoSummary = fmt.Sprintf("%s · Tier %d", pulse.IsolationBackend, pulse.IsolationTier)
	}
	instances := []gosxui.InstanceView{{
		Name:         pulse.Hostname,
		Kind:         "local",
		Status:       "online",
		Isolation:    isoSummary,
		LatencyMS:    0,
		Workers:      pulse.TotalWorkers,
		ActiveSwarms: pulse.ActiveSwarms,
		CacheHitRate: pulse.MeanCacheHitRate,
		TotalCostUSD: pulse.TotalSwarmCostUSD,
	}}
	instances = append(instances, a.cachedRemoteInstances(ctx)...)
	pulse.Instances = instances
	return pulse
}

type remoteCandidate struct {
	name string
	raw  string
	kind string // "remote" or "peer"
}

func (a *systemTelemetryAdapter) cachedRemoteInstances(ctx context.Context) []gosxui.InstanceView {
	a.remoteMu.Lock()
	if a.remoteHave && time.Since(a.remoteAt) < portholeRemoteTTL {
		out := append([]gosxui.InstanceView(nil), a.remoteVal...)
		a.remoteMu.Unlock()
		return out
	}
	a.remoteMu.Unlock()

	candidates := collectRemoteCandidates()
	if len(candidates) == 0 {
		a.remoteMu.Lock()
		a.remoteVal = nil
		a.remoteAt = time.Now()
		a.remoteHave = true
		a.remoteMu.Unlock()
		return nil
	}

	results := make([]gosxui.InstanceView, len(candidates))
	var wg sync.WaitGroup
	client := &http.Client{Timeout: portholeRemoteTimeout}
	for i, cand := range candidates {
		i, cand := i, cand
		if cand.kind == "peer" {
			results[i] = gosxui.InstanceView{
				Name:   cand.name,
				URL:    cand.raw,
				Kind:   "peer",
				Status: "configured",
			}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = probeRemoteInstance(ctx, client, cand)
		}()
	}
	wg.Wait()

	a.remoteMu.Lock()
	a.remoteVal = results
	a.remoteAt = time.Now()
	a.remoteHave = true
	a.remoteMu.Unlock()
	return append([]gosxui.InstanceView(nil), results...)
}

func collectRemoteCandidates() []remoteCandidate {
	seen := make(map[string]struct{})
	var out []remoteCandidate
	addURL := func(name, raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
			raw = "https://" + raw
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return
		}
		key := strings.ToLower(u.Scheme + "://" + u.Host)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		if strings.TrimSpace(name) == "" {
			name = u.Host
		}
		out = append(out, remoteCandidate{name: strings.TrimSpace(name), raw: strings.TrimRight(u.String(), "/"), kind: "remote"})
	}

	if raw := strings.TrimSpace(os.Getenv("BUCKLEY_REMOTE_INSTANCES")); raw != "" {
		for _, entry := range strings.Split(raw, ",") {
			entry = strings.TrimSpace(entry)
			if entry == "" {
				continue
			}
			if name, target, ok := strings.Cut(entry, "="); ok {
				addURL(name, target)
			} else {
				addURL("", entry)
			}
		}
	}
	if ipcURL := strings.TrimSpace(os.Getenv("BUCKLEY_IPC_URL")); ipcURL != "" {
		if u, err := url.Parse(ipcURL); err == nil && u.Host != "" && !isLoopbackHost(u.Hostname()) {
			addURL(u.Host, ipcURL)
		}
	}
	if store := newRemoteAuthStore(); store != nil {
		keys := store.HostKeys()
		sort.Strings(keys)
		for _, hk := range keys {
			if isLoopbackHost(strings.Split(hk, ":")[0]) {
				continue
			}
			addURL(hk, "https://"+hk)
		}
	}
	if peers := strings.TrimSpace(os.Getenv("BUCKLEY_SWARM_PEERS")); peers != "" {
		for _, entry := range strings.Split(peers, ",") {
			entry = strings.TrimSpace(entry)
			if entry == "" {
				continue
			}
			key := "peer:" + strings.ToLower(entry)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, remoteCandidate{name: entry, raw: entry, kind: "peer"})
		}
	}
	return out
}

func isLoopbackHost(host string) bool {
	h := strings.TrimSpace(strings.ToLower(host))
	if h == "" || h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func probeRemoteInstance(ctx context.Context, client *http.Client, cand remoteCandidate) gosxui.InstanceView {
	view := gosxui.InstanceView{
		Name:   cand.name,
		URL:    cand.raw,
		Kind:   "remote",
		Status: "offline",
	}
	pctx, cancel := context.WithTimeout(ctx, portholeRemoteTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, strings.TrimRight(cand.raw, "/")+"/healthz", nil)
	if err != nil {
		return view
	}
	start := time.Now()
	resp, err := client.Do(req)
	elapsed := time.Since(start)
	if err != nil {
		return view
	}
	_ = resp.Body.Close()
	view.LatencyMS = elapsed.Milliseconds()
	if view.LatencyMS == 0 && elapsed > 0 {
		view.LatencyMS = 1
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 400 {
		view.Status = "online"
	}
	return view
}

func (a *systemTelemetryAdapter) effectiveRoot(projectRoot string) string {
	if strings.TrimSpace(projectRoot) != "" {
		return strings.TrimSpace(projectRoot)
	}
	return a.projectRoot
}

func (a *systemTelemetryAdapter) ListSwarms(_ context.Context, limit int) ([]gosxui.SwarmSummaryView, error) {
	items, err := builtin.ListAllSwarms(limit)
	if err != nil {
		return nil, err
	}
	out := make([]gosxui.SwarmSummaryView, 0, len(items))
	for _, sw := range items {
		label := filepath.Base(filepath.Clean(sw.WorkDir))
		if label == "." || label == string(filepath.Separator) || label == "" {
			label = sw.WorkDir
		}
		out = append(out, gosxui.SwarmSummaryView{
			SwarmID:   sw.SwarmID,
			WorkDir:   sw.WorkDir,
			RepoLabel: label,
			State:     sw.State,
			Paused:    sw.Paused,
			PID:       sw.PID,
			Workers:   sw.Workers,
			StartedAt: formatPortholeTime(sw.StartedAt),
			UpdatedAt: formatPortholeTime(sw.UpdatedAt),
		})
	}
	return out, nil
}

func (a *systemTelemetryAdapter) findSwarmControlDir(swarmID string) (string, error) {
	swarmID = strings.TrimSpace(swarmID)
	if swarmID == "" {
		return "", fmt.Errorf("swarm id is required")
	}
	items, err := builtin.ListAllSwarms(200)
	if err != nil {
		return "", err
	}
	for _, sw := range items {
		if sw.SwarmID == swarmID {
			return sw.ControlDir, nil
		}
	}
	return "", fmt.Errorf("swarm %q not found", swarmID)
}

func (a *systemTelemetryAdapter) InspectSwarm(_ context.Context, swarmID string) (*gosxui.SwarmDetailView, error) {
	dir, err := a.findSwarmControlDir(swarmID)
	if err != nil {
		return nil, err
	}
	snap, err := builtin.InspectSwarm(dir)
	if err != nil {
		return nil, err
	}
	view := &gosxui.SwarmDetailView{
		SwarmID:                snap.SwarmID,
		WorkDir:                snap.WorkDir,
		ExecutionMode:          snap.ExecutionMode,
		ScratchBackend:         snap.ScratchBackend,
		State:                  snap.State,
		Paused:                 snap.Paused,
		PauseReason:            snap.PauseReason,
		Stale:                  snap.Stale,
		PID:                    snap.PID,
		Error:                  snap.Error,
		StartedAt:              formatPortholeTime(snap.StartedAt),
		UpdatedAt:              formatPortholeTime(snap.UpdatedAt),
		ElasticScaling:         snap.ElasticScaling,
		MinConcurrency:         snap.MinConcurrency,
		MaxConcurrency:         snap.MaxConcurrency,
		ActiveConcurrencyLimit: snap.ActiveConcurrencyLimit,
		ScaleUpCount:           snap.ScaleUpCount,
		ScaleDownCount:         snap.ScaleDownCount,
		InputTokens:            snap.Usage.InputTokens,
		OutputTokens:           snap.Usage.OutputTokens,
		CacheReadTokens:        snap.Usage.CacheReadTokens,
		CacheWriteTokens:       snap.Usage.CacheWriteTokens,
		ModelRequests:          snap.Usage.ModelRequests,
		ToolCalls:              snap.Usage.ToolCalls,
		TotalCostUSD:           snap.TotalCostUSD,
		CacheHitRate:           snap.CacheHitRate,
	}
	if snap.FinishedAt != nil {
		view.FinishedAt = formatPortholeTime(*snap.FinishedAt)
	}
	if snap.Overlay != nil {
		view.PromotedFiles = append([]string(nil), snap.Overlay.PromotedFiles...)
		view.MergedFiles = append([]string(nil), snap.Overlay.MergedFiles...)
		view.ConflictFiles = append([]string(nil), snap.Overlay.ConflictFiles...)
	}
	for _, w := range snap.Workers {
		view.Workers = append(view.Workers, gosxui.SwarmWorkerView{
			Index:            w.Index,
			ID:               w.ID,
			RunID:            w.RunID,
			Model:            w.Model,
			Profile:          w.Profile,
			Role:             w.Role,
			ExecutionMode:    w.ExecutionMode,
			State:            w.State,
			Attempts:         w.Attempts,
			Promoted:         w.Promoted,
			DependsOn:        append([]string(nil), w.DependsOn...),
			Answer:           w.Answer,
			Error:            w.Error,
			EvidenceCount:    len(w.EvidenceRefs),
			InputTokens:      w.Usage.InputTokens,
			OutputTokens:     w.Usage.OutputTokens,
			CacheReadTokens:  w.Usage.CacheReadTokens,
			CacheWriteTokens: w.Usage.CacheWriteTokens,
			ModelRequests:    w.Usage.ModelRequests,
			ToolCalls:        w.Usage.ToolCalls,
			CostUSD:          w.CostUSD,
			CacheHitRate:     w.CacheHitRate,
		})
	}
	for _, c := range snap.Commits {
		view.Commits = append(view.Commits, gosxui.SwarmCommitView{
			WorkerIndex: c.WorkerIndex,
			WorkerID:    c.WorkerID,
			Model:       c.Model,
			CommitSHA:   c.CommitSHA,
			Paths:       append([]string(nil), c.Paths...),
			Error:       c.Error,
		})
	}
	for _, f := range snap.Faults {
		view.Faults = append(view.Faults, gosxui.SwarmFaultView{
			WorkerID:           f.WorkerID,
			Kind:               f.Kind,
			Reason:             f.Reason,
			RequestedResources: append([]string(nil), f.RequestedResources...),
			PausedDependents:   append([]string(nil), f.PausedDependents...),
			Timestamp:          formatPortholeTime(f.Timestamp),
		})
	}
	for _, ev := range snap.Events {
		view.Events = append(view.Events, gosxui.SwarmEventView{
			Timestamp: ev.Timestamp,
			Type:      ev.Type,
			WorkerID:  ev.WorkerID,
			Message:   ev.Message,
		})
	}
	return view, nil
}

func (a *systemTelemetryAdapter) ControlSwarm(ctx context.Context, swarmID, action, reason string) (string, error) {
	dir, err := a.findSwarmControlDir(swarmID)
	if err != nil {
		return "", err
	}
	client, err := builtin.NewSwarmControlClient(dir)
	if err != nil {
		return "", err
	}
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "pause":
		if _, err := client.Pause(ctx, builtin.SwarmPauseRequest{Reason: reason}); err != nil {
			return "", err
		}
		return "Swarm paused", nil
	case "resume":
		if _, err := client.Resume(ctx); err != nil {
			return "", err
		}
		return "Swarm resumed", nil
	case "abort":
		if _, err := client.Abort(ctx, builtin.SwarmAbortRequest{Reason: reason}); err != nil {
			return "", err
		}
		return "Swarm aborted", nil
	default:
		return "", fmt.Errorf("unsupported swarm action %q", action)
	}
}

func discoverWorkspaceEUS(root string) []string {
	root = strings.TrimSpace(root)
	if root == "" {
		return nil
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return nil
	}
	var paths []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "vendor", "node_modules", ".runtime", ".buckley", ".eusocia":
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".eus") {
			paths = append(paths, p)
			if len(paths) >= portholeMaxEusFiles {
				return fs.SkipAll
			}
		}
		return nil
	})
	sort.Strings(paths)
	return paths
}

func compileEusPipelineView(name, path, desc string, isTemplate bool, src []byte, workDir string) gosxui.EusociaPipelineView {
	view := gosxui.EusociaPipelineView{
		Name:        name,
		Path:        path,
		Description: desc,
		IsTemplate:  isTemplate,
		Source:      string(src),
	}
	res, err := pkgeusocia.CompileSwarm(path, src, pkgeusocia.CompileOptions{WorkDir: workDir})
	for _, d := range res.Diagnostics {
		view.Diagnostics = append(view.Diagnostics, d.Format())
	}
	if err != nil {
		view.Valid = false
		if len(view.Diagnostics) == 0 {
			view.Diagnostics = append(view.Diagnostics, err.Error())
		}
		return view
	}
	view.Valid = true
	view.Advisories = pkgeusocia.ExplainSweetSpotAdvisories(res.IR, nil, workDir)
	view.Workers = extractEusWorkerSpecs(res.Params)
	return view
}

func extractEusWorkerSpecs(params map[string]any) []gosxui.EusociaWorkerSpecView {
	rawWorkers, ok := params["workers"].([]any)
	if !ok {
		return nil
	}
	topIso, _ := params["isolation"].(string)
	topModel, _ := params["model"].(string)
	out := make([]gosxui.EusociaWorkerSpecView, 0, len(rawWorkers))
	for i, raw := range rawWorkers {
		wm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		id, _ := wm["id"].(string)
		if id == "" {
			id = fmt.Sprintf("worker_%d", i+1)
		}
		profile, _ := wm["profile"].(string)
		if profile == "" {
			profile, _ = wm["role"].(string)
		}
		modelName, _ := wm["model"].(string)
		if modelName == "" {
			modelName = topModel
		}
		iso, _ := wm["isolation"].(string)
		if iso == "" {
			iso = topIso
		}
		verifyCmd, _ := wm["verification_command"].(string)
		out = append(out, gosxui.EusociaWorkerSpecView{
			ID:                  id,
			Profile:             profile,
			Model:               modelName,
			Isolation:           iso,
			Resources:           toStringSlice(wm["resources"]),
			DependsOn:           toStringSlice(wm["depends_on"]),
			VerificationCommand: verifyCmd,
		})
	}
	return out
}

func toStringSlice(v any) []string {
	switch xs := v.(type) {
	case []string:
		return append([]string(nil), xs...)
	case []any:
		out := make([]string, 0, len(xs))
		for _, item := range xs {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func (a *systemTelemetryAdapter) ListEusociaPipelines(_ context.Context, projectRoot string) ([]gosxui.EusociaPipelineView, []gosxui.EusociaHistoryRunView, error) {
	root := a.effectiveRoot(projectRoot)
	var pipelines []gosxui.EusociaPipelineView
	for _, p := range discoverWorkspaceEUS(root) {
		src, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		rel := p
		if r, rerr := filepath.Rel(root, p); rerr == nil {
			rel = filepath.ToSlash(r)
		}
		pipelines = append(pipelines, compileEusPipelineView(rel, rel, "Workspace pipeline", false, src, root))
	}
	for _, tpl := range pkgeusocia.ListTemplates() {
		pipelines = append(pipelines, compileEusPipelineView("@"+tpl.Name, "@"+tpl.Name+".eus", tpl.Description, true, tpl.Source, root))
	}

	var histRuns []gosxui.EusociaHistoryRunView
	if root != "" {
		histDir := filepath.Join(root, ".eusocia", "history")
		if info, err := os.Stat(histDir); err == nil && info.IsDir() {
			if store, serr := history.NewStore(histDir); serr == nil {
				if qres, qerr := store.Query(history.QueryFilter{}); qerr == nil {
					runs := qres.DetailedRuns
					if len(runs) > 30 {
						runs = runs[len(runs)-30:]
					}
					for i := len(runs) - 1; i >= 0; i-- {
						run := runs[i]
						histRuns = append(histRuns, gosxui.EusociaHistoryRunView{
							RunID:      run.RunID,
							Pipeline:   run.PipelineID,
							Status:     run.Status,
							DurationMS: run.TotalDurationMS,
							RecordedAt: run.FinishedAt,
						})
					}
				}
				_ = store.Close()
			}
		}
	}
	return pipelines, histRuns, nil
}

func (a *systemTelemetryAdapter) CheckEusocia(_ context.Context, projectRoot, source string) (gosxui.EusociaCheckResultView, error) {
	root := a.effectiveRoot(projectRoot)
	out := gosxui.EusociaCheckResultView{Source: source}
	if strings.TrimSpace(source) == "" {
		out.Error = "Enter an Eusocia (.eus) definition to check."
		return out, nil
	}
	res, err := pkgeusocia.CompileSwarm("porthole-check.eus", []byte(source), pkgeusocia.CompileOptions{WorkDir: root})
	for _, d := range res.Diagnostics {
		out.Diagnostics = append(out.Diagnostics, d.Format())
	}
	if err != nil {
		out.Valid = false
		out.Error = err.Error()
		return out, nil
	}
	out.Valid = true
	out.Advisories = pkgeusocia.ExplainSweetSpotAdvisories(res.IR, nil, root)
	out.Workers = extractEusWorkerSpecs(res.Params)
	return out, nil
}

func (a *systemTelemetryAdapter) ListArbiter(_ context.Context, domainFilter string, limit int) ([]gosxui.ArbiterDomainView, []gosxui.ArbiterEventView, error) {
	eng, err := a.getRulesEngine()
	if err != nil {
		return nil, nil, err
	}
	statuses := eng.DomainStatuses()
	domains := make([]gosxui.ArbiterDomainView, 0, len(statuses))
	for _, st := range statuses {
		facts := make([]gosxui.ArbiterFactView, 0, len(st.Facts))
		for _, f := range st.Facts {
			facts = append(facts, gosxui.ArbiterFactView{Key: f.Key, Type: f.Type})
		}
		domains = append(domains, gosxui.ArbiterDomainView{
			Domain:    st.Domain,
			Purpose:   st.Purpose,
			Source:    st.Source,
			FactCount: st.FactCount,
			Facts:     facts,
			HasRules:  st.HasRules,
			HasStrats: st.HasStrats,
		})
	}
	rawEvents := rules.ReadAuditEvents(a.auditPath, max(limit, portholeMaxAuditLines))
	filter := strings.TrimSpace(domainFilter)
	events := make([]gosxui.ArbiterEventView, 0, len(rawEvents))
	for _, ev := range rawEvents {
		if filter != "" && ev.Domain != filter {
			continue
		}
		events = append(events, gosxui.ArbiterEventView{
			Timestamp:  formatPortholeTime(ev.Timestamp),
			Instance:   "local",
			Domain:     ev.Domain,
			Kind:       ev.Kind,
			Strategy:   ev.Strategy,
			Rule:       ev.Rule,
			Action:     ev.Action,
			Outcome:    ev.Outcome,
			Selected:   ev.Selected,
			Priority:   ev.Priority,
			MatchCount: ev.MatchCount,
			Fallback:   ev.Fallback,
			DurationUS: ev.DurationUS,
			Error:      ev.Error,
		})
		if limit > 0 && len(events) >= limit {
			break
		}
	}
	return domains, events, nil
}

func (a *systemTelemetryAdapter) EvalArbiter(_ context.Context, domain, factsJSON string) (gosxui.ArbiterEvalResultView, error) {
	domain = strings.TrimSpace(domain)
	factsJSON = strings.TrimSpace(factsJSON)
	if factsJSON == "" {
		factsJSON = "{}"
	}
	out := gosxui.ArbiterEvalResultView{
		Domain:    domain,
		FactsJSON: factsJSON,
	}
	if domain == "" {
		out.Error = "Select an Arbiter domain to evaluate."
		return out, nil
	}
	var facts map[string]any
	if err := json.Unmarshal([]byte(factsJSON), &facts); err != nil {
		out.Error = fmt.Sprintf("Invalid JSON facts: %v", err)
		return out, nil
	}
	eng, err := a.getRulesEngine()
	if err != nil {
		out.Error = err.Error()
		return out, nil
	}
	var isStrat bool
	found := false
	for _, st := range eng.DomainStatuses() {
		if st.Domain == domain {
			found = true
			isStrat = st.HasStrats && !st.HasRules
			break
		}
	}
	if !found {
		out.Error = fmt.Sprintf("Unknown domain %q", domain)
		return out, nil
	}
	start := time.Now()
	if isStrat {
		out.Kind = "strategy"
		res, eerr := eng.EvalStrategy(domain, domain, facts)
		out.DurationUS = time.Since(start).Microseconds()
		if eerr != nil {
			out.Error = eerr.Error()
			return out, nil
		}
		out.Outcome = res.Outcome
		out.Selected = res.Selected
		return out, nil
	}
	out.Kind = "rule"
	matched, eerr := rules.EvalMap(eng, domain, facts)
	out.DurationUS = time.Since(start).Microseconds()
	if eerr != nil {
		out.Error = eerr.Error()
		return out, nil
	}
	for _, m := range matched {
		out.Matches = append(out.Matches, gosxui.ArbiterEvalMatchView{
			Rule:     m.Name,
			Action:   m.Action,
			Priority: m.Priority,
			Fallback: m.Fallback,
		})
	}
	return out, nil
}

func formatPortholeTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02 15:04:05 UTC")
}
