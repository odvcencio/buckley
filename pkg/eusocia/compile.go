package eusocia

import (
	"bytes"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
	"m31labs.dev/buckley/pkg/overlay"
)

// CompileOptions configures compilation of Eusocia (.eus) source under BuckleyDialect.
type CompileOptions struct {
	AllowSunset bool
	CheckClaims bool
	WorkDir     string
	Params      map[string]eusocia.Value
}

// CompileResult holds compiled Buckley parameters, canonical IR, and diagnostics.
type CompileResult struct {
	Params           map[string]any
	IR               *eusocia.IR
	Diagnostics      []eusocia.Diagnostic
	HasSwarm         bool
	HasPipelineNodes bool
}

// WorkerClaimSummary captures the static resource claims of one lowered worker
// for pure preflight analysis and Corkscrew history sizing advice.
type WorkerClaimSummary struct {
	ID        string
	Model     string
	Resources []string
}

// CollectSwarmWorkerSpecs lowers worker specs from ir and params purely
// (without executing any commands) and returns each worker's ID, effective model,
// and declared resources.
func CollectSwarmWorkerSpecs(ir *eusocia.IR, params map[string]eusocia.Value, workDir string) []WorkerClaimSummary {
	if ir == nil {
		return nil
	}
	env := buildParamEnv(ir, params)
	swarmObj, workers, _, err := extractSwarmAndWorkers(ir, env, CompileOptions{WorkDir: workDir})
	if err != nil {
		return nil
	}
	defaultModel, _ := swarmObj["model"].(string)
	defaultModel = strings.TrimSpace(defaultModel)
	if len(workers) == 0 {
		if raw, ok := swarmObj["workers"].([]any); ok {
			workers = raw
		}
	}
	out := make([]WorkerClaimSummary, 0, len(workers))
	for i, raw := range workers {
		wm, ok := raw.(map[string]any)
		if !ok || wm == nil {
			continue
		}
		id, _ := wm["id"].(string)
		id = strings.TrimSpace(id)
		if id == "" {
			id = fmt.Sprintf("workers[%d]", i)
		}
		m, _ := wm["model"].(string)
		m = strings.TrimSpace(m)
		if m == "" {
			m = defaultModel
		}
		out = append(out, WorkerClaimSummary{
			ID:        id,
			Model:     m,
			Resources: swarmStringList(wm["resources"]),
		})
	}
	return out
}

func swarmMapInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}

// ExplainSweetSpotAdvisories emits actionable advisories when an Eusocia swarm
// diverges from Buckley's empirically calibrated throughput and verify sweet spot.
func ExplainSweetSpotAdvisories(ir *eusocia.IR, params map[string]eusocia.Value, workDir string) []string {
	if ir == nil {
		return nil
	}
	env := buildParamEnv(ir, params)
	swarmObj, workers, foundSwarm, err := extractSwarmAndWorkers(ir, env, CompileOptions{WorkDir: workDir})
	if err != nil || (!foundSwarm && len(workers) == 0) {
		return nil
	}
	if len(workers) == 0 {
		if raw, ok := swarmObj["workers"].([]any); ok {
			workers = raw
		}
	}
	workerCount := len(workers)
	profile, _ := swarmObj["profile"].(string)
	profile = strings.ToLower(strings.TrimSpace(profile))
	isolation, _ := swarmObj["isolation"].(string)
	isolation = strings.ToLower(strings.TrimSpace(isolation))
	execMode, _ := swarmObj["execution_mode"].(string)
	execMode = strings.ToLower(strings.TrimSpace(execMode))
	verifyMode, _ := swarmObj["verify_mode"].(string)
	verifyMode = strings.ToLower(strings.TrimSpace(verifyMode))
	commitPolicy, _ := swarmObj["commit_policy"].(string)
	commitPolicy = strings.ToLower(strings.TrimSpace(commitPolicy))
	swarmVerifyCmd, _ := swarmObj["verification_command"].(string)
	swarmVerifyCmd = strings.TrimSpace(swarmVerifyCmd)
	maxConcur, hasMaxConcur := swarmMapInt(swarmObj["max_concurrency"])
	maxVerifyConcur, _ := swarmMapInt(swarmObj["max_verify_concurrency"])
	minFreeMem, _ := swarmMapInt(swarmObj["min_free_mem_mb"])

	var out []string
	if (profile == "recon" || isolation == "none") && workerCount >= 8 && hasMaxConcur && maxConcur <= 4 {
		out = append(out, "sweet-spot advisory: read-only/recon swarm with >=8 workers caps max_concurrency <= 4; raise max_concurrency to 32..64 with elastic = true and min_free_mem_mb = 1536")
	}
	isOverlay := isolation == "overlay" || isolation == "cell" || isolation == "vm"
	if isOverlay && workerCount >= 4 && (minFreeMem <= 0 || maxVerifyConcur > 4 || execMode != "inproc") {
		out = append(out, "sweet-spot advisory: overlay write swarm should set execution_mode = \"inproc\", max_concurrency = 8..16, max_verify_concurrency = 3, verify_mode = \"standard\", verification_command = \"auto\", and min_free_mem_mb = 1536")
	}
	if isOverlay && verifyMode == "batch" && commitPolicy != "completed" {
		out = append(out, "sweet-spot advisory: verify_mode = \"batch\" skips per-worker verification and one worker failure rolls back the wave unless commit_policy = \"completed\" is set (or use verify_mode = \"standard\" with the ride-along verification train)")
	}
	for i, raw := range workers {
		wm, ok := raw.(map[string]any)
		if !ok || wm == nil {
			continue
		}
		wVerifyMode, _ := wm["verify_mode"].(string)
		effVerifyMode := strings.ToLower(strings.TrimSpace(wVerifyMode))
		if effVerifyMode == "" {
			effVerifyMode = verifyMode
		}
		if effVerifyMode == "batch" {
			continue
		}
		wVerifyCmd, _ := wm["verification_command"].(string)
		effVerifyCmd := strings.TrimSpace(wVerifyCmd)
		if effVerifyCmd == "" {
			effVerifyCmd = swarmVerifyCmd
		}
		if effVerifyCmd == "" {
			continue
		}
		calls, hasCalls := swarmMapInt(wm["max_tool_calls"])
		if hasCalls && calls > 0 && calls < 16 {
			id, _ := wm["id"].(string)
			id = strings.TrimSpace(id)
			if id == "" {
				id = fmt.Sprintf("workers[%d]", i)
			}
			out = append(out, fmt.Sprintf("sweet-spot advisory: worker %s sets max_tool_calls = %d (< 16) under verification; set max_tool_calls >= 20 so repair cycles can finish cleanly", id, calls))
		}
	}
	return out
}

// PipelineName chooses a stable pipeline identifier from IR and fallback source path.
func PipelineName(ir *eusocia.IR, fallbackPath string) string {
	if ir != nil {
		var checkRegion func(r *eusocia.Region) string
		checkRegion = func(r *eusocia.Region) string {
			for _, n := range r.Nodes {
				if n.Kind.Name == "swarm" && strings.TrimSpace(n.Label) != "" {
					return strings.TrimSpace(n.Label)
				}
			}
			for i := range r.Children {
				ch := &r.Children[i]
				if ch.Kind == eusocia.RegionGraph && strings.TrimSpace(ch.Label) != "" {
					return strings.TrimSpace(ch.Label)
				}
				if got := checkRegion(ch); got != "" {
					return got
				}
			}
			return ""
		}
		if label := checkRegion(&ir.Root); label != "" {
			return label
		}
		if name := strings.TrimSpace(ir.Metadata.Name); name != "" {
			return name
		}
		if label := strings.TrimSpace(ir.Root.Label); label != "" {
			return label
		}
	}
	base := filepath.Base(strings.TrimSpace(fallbackPath))
	if ext := filepath.Ext(base); ext != "" {
		base = strings.TrimSuffix(base, ext)
	}
	if base == "" || base == "." {
		return "swarm"
	}
	return base
}

// CompileEUS compiles Eusocia (.eus) source under BuckleyDialect, extracts any
// swarm parameters and worker definitions into native Go structures, and runs
// static resource-claim conflict validation when requested.
func CompileEUS(filename string, src []byte, opts CompileOptions) (CompileResult, error) {
	res, _, err := compileEUSInternal(filename, src, opts)
	return res, err
}

// CompileSwarm compiles a Eusocia (.eus) swarm definition into Buckley swarm
// execution parameters, rejecting empty input, raw JSON, or non-swarm files.
func CompileSwarm(filename string, src []byte, opts CompileOptions) (CompileResult, error) {
	trimmed := stripBOMAndSpace(src)
	if len(trimmed) == 0 {
		return CompileResult{}, fmt.Errorf("swarm request is empty")
	}
	if trimmed[0] == '{' {
		return CompileResult{}, fmt.Errorf("expected Eusocia (.eus) swarm definition, not JSON")
	}

	res, _, err := compileEUSInternal(filename, src, opts)
	if err != nil {
		return res, err
	}
	if !res.HasSwarm {
		return res, fmt.Errorf("swarm definition requires a swarm { ... } block")
	}
	if err := ensureSingleTopLevelSwarm(res.IR); err != nil {
		return res, fmt.Errorf("compile eus: %w", err)
	}
	if res.Params == nil {
		res.Params = make(map[string]any)
	}
	if _, hasAction := res.Params["action"]; !hasAction {
		res.Params["action"] = "swarm"
	}
	if _, hasWorkers := res.Params["workers"]; !hasWorkers {
		res.Params["workers"] = []any{}
	}
	return res, nil
}

// CompileWorkers compiles a Eusocia (.eus) file containing standalone `worker`
// blocks or a `swarm` block and returns its extracted worker definitions.
func CompileWorkers(filename string, src []byte, opts CompileOptions) ([]map[string]any, *eusocia.IR, []eusocia.Diagnostic, error) {
	trimmed := stripBOMAndSpace(src)
	if len(trimmed) == 0 {
		return nil, nil, nil, fmt.Errorf("worker definition is empty")
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		return nil, nil, nil, fmt.Errorf("expected Eusocia (.eus) worker definition, not JSON")
	}

	res, workers, err := compileEUSInternal(filename, src, opts)
	if err != nil {
		return nil, res.IR, res.Diagnostics, err
	}
	if len(workers) == 0 {
		if rawWorkers, ok := res.Params["workers"].([]any); ok && len(rawWorkers) > 0 {
			for i, rw := range rawWorkers {
				wm, ok := rw.(map[string]any)
				if !ok {
					return nil, res.IR, res.Diagnostics, fmt.Errorf("workers[%d] must be an object", i)
				}
				workers = append(workers, wm)
			}
		}
	}
	if len(workers) == 0 {
		return nil, res.IR, res.Diagnostics, fmt.Errorf("expected at least one worker block in %s", defaultEUSFilename(filename))
	}
	return workers, res.IR, res.Diagnostics, nil
}

// CompileSwarmNode lowers a single swarm node together with its child nodes,
// regions, and edges into a Buckley swarm map. It is the per-swarm entry point
// for pipeline-shaped IR where several non-swarm nodes surround the swarm;
// upstreamOutputs resolves ExprPort expressions by (node ID, port).
func CompileSwarmNode(node *eusocia.Node, childNodes []eusocia.Node, childRegions []eusocia.Region, childEdges []eusocia.Edge, vars map[string]eusocia.Value, upstreamOutputs map[string]map[string]eusocia.Value, opts CompileOptions) (map[string]any, error) {
	paramEnv := swarmCloneValueEnv(vars)
	for k, v := range opts.Params {
		paramEnv[k] = v
	}
	var swarmConfig []eusocia.Attribute
	var swarmControls eusocia.Controls
	if node != nil {
		swarmConfig = node.Config
		swarmControls = node.Controls
	}
	swarmObj, workers, err := lowerSwarmScope(swarmConfig, swarmControls, childNodes, childRegions, childEdges, paramEnv, upstreamOutputs, opts)
	if err != nil {
		return nil, err
	}
	if swarmObj == nil {
		swarmObj = make(map[string]any)
	}
	swarmObj["action"] = "swarm"
	if workers == nil {
		workers = []any{}
	}
	swarmObj["workers"] = workers
	if opts.CheckClaims {
		claimDiags := CheckClaims(workers)
		if eusocia.HasErrors(claimDiags) {
			return nil, fmt.Errorf("compile eus: %s", formatDiagnosticsSummary(claimDiags))
		}
	}
	return swarmObj, nil
}

func compileEUSInternal(filename string, src []byte, opts CompileOptions) (CompileResult, []map[string]any, error) {
	filename = defaultEUSFilename(filename)
	ir, diags, err := compile.Source(filename, src, compile.Options{
		Dialects:    []eusocia.Dialect{BuckleyDialect()},
		AllowSunset: opts.AllowSunset,
		Params:      opts.Params,
	})
	diags = filterNestedSwarmUnreachableWarnings(ir, diags)
	res := CompileResult{
		IR:          ir,
		Diagnostics: diags,
	}
	if err != nil {
		return res, nil, fmt.Errorf("compile eus: %w", err)
	}
	if eusocia.HasErrors(diags) {
		return res, nil, fmt.Errorf("compile eus: %s", formatDiagnosticsSummary(diags))
	}
	if ir == nil {
		return res, nil, fmt.Errorf("compile eus: compiler returned nil IR")
	}
	if invalidAttrs := swarmWorkerOnlyAttributeDiagnostics(ir); len(invalidAttrs) > 0 {
		res.Diagnostics = append(res.Diagnostics, invalidAttrs...)
		return res, nil, fmt.Errorf("compile eus: %s", formatDiagnosticsSummary(invalidAttrs))
	}

	paramEnv := buildParamEnv(ir, opts.Params)
	swarmObj, workers, foundSwarm, err := extractSwarmAndWorkers(ir, paramEnv, opts)
	if err != nil {
		return res, nil, fmt.Errorf("compile eus: %w", err)
	}

	_, hasExplicitWorkers := swarmObj["workers"]
	res.HasSwarm = foundSwarm || hasExplicitWorkers
	res.HasPipelineNodes = hasPipelineNodes(ir)

	workerMaps := make([]map[string]any, 0, len(workers))
	for _, w := range workers {
		if m, ok := w.(map[string]any); ok {
			workerMaps = append(workerMaps, m)
		}
	}

	if res.HasSwarm {
		if _, hasAction := swarmObj["action"]; !hasAction {
			swarmObj["action"] = "swarm"
		}
		if !hasExplicitWorkers || len(workers) > 0 {
			swarmObj["workers"] = workers
		}
	}
	res.Params = swarmObj

	if opts.CheckClaims {
		var claimWorkers []any
		if len(workers) > 0 {
			claimWorkers = workers
		} else if len(swarmObj) > 0 {
			if raw, ok := swarmObj["workers"].([]any); ok {
				claimWorkers = raw
			}
		}
		if len(claimWorkers) > 0 {
			claimDiags := CheckClaims(claimWorkers)
			res.Diagnostics = append(res.Diagnostics, claimDiags...)
			if eusocia.HasErrors(claimDiags) {
				return res, workerMaps, fmt.Errorf("compile eus: %s", formatDiagnosticsSummary(claimDiags))
			}
		}
	}

	return res, workerMaps, nil
}

func filterNestedSwarmUnreachableWarnings(ir *eusocia.IR, diags []eusocia.Diagnostic) []eusocia.Diagnostic {
	if ir == nil || len(diags) == 0 {
		return diags
	}
	nestedSingleWorkers := make(map[string]bool)
	var walk func(r *eusocia.Region)
	walk = func(r *eusocia.Region) {
		if r == nil {
			return
		}
		// Buckley lowers workers inside a swarm region via its own scheduler;
		// when a swarm region holds a single worker and no intra-region edges
		// touch it, core Eusocia's generic EUS1304 warning is a false positive.
		if strings.Contains(r.ID, ".") && len(r.Edges) == 0 {
			for _, n := range r.Nodes {
				if n.ID != "" {
					nestedSingleWorkers[n.ID] = true
				}
			}
		} else {
			for _, n := range r.Nodes {
				kindName := strings.ToLower(strings.TrimSpace(n.Kind.Name))
				if strings.Contains(kindName, "worker") {
					if r.ID != "" && r.ID != "root" {
						nestedSingleWorkers[n.ID] = true
					}
				}
			}
		}
		for i := range r.Children {
			walk(&r.Children[i])
		}
	}
	walk(&ir.Root)
	if len(nestedSingleWorkers) == 0 {
		return diags
	}
	out := make([]eusocia.Diagnostic, 0, len(diags))
	for _, d := range diags {
		if d.Code == "EUS1304" && d.Severity == eusocia.SeverityWarning {
			matched := false
			for id := range nestedSingleWorkers {
				if strings.Contains(d.Message, fmt.Sprintf("%q", id)) {
					matched = true
					break
				}
			}
			if matched {
				continue
			}
		}
		out = append(out, d)
	}
	return out
}

func defaultEUSFilename(filename string) string {
	if strings.TrimSpace(filename) == "" {
		return "swarm.eus"
	}
	return filename
}

func stripBOMAndSpace(src []byte) []byte {
	trimmed := bytes.TrimPrefix(src, []byte{0xEF, 0xBB, 0xBF})
	return bytes.TrimSpace(trimmed)
}

func buildParamEnv(ir *eusocia.IR, overrides map[string]eusocia.Value) map[string]eusocia.Value {
	env := make(map[string]eusocia.Value)
	if ir != nil {
		for _, p := range ir.Inputs {
			if p.Default != nil {
				env[p.Name] = *p.Default
			}
		}
	}
	for k, v := range overrides {
		env[k] = v
	}
	return env
}

func extractSwarmAndWorkers(ir *eusocia.IR, paramEnv map[string]eusocia.Value, opts CompileOptions) (map[string]any, []any, bool, error) {
	if ir == nil {
		return make(map[string]any), []any{}, false, nil
	}
	swarmConfig, swarmControls, foundSwarm := findFirstSwarmEnvelope(ir)
	swarmObj, workers, err := lowerSwarmScope(swarmConfig, swarmControls, ir.Root.Nodes, ir.Root.Children, swarmCollectAllEdges(ir), paramEnv, nil, opts)
	if err != nil {
		return nil, nil, foundSwarm, err
	}
	return swarmObj, workers, foundSwarm, nil
}

func swarmWorkerOnlyAttributeDiagnostics(ir *eusocia.IR) []eusocia.Diagnostic {
	config, _, found := findFirstSwarmEnvelope(ir)
	if !found {
		return nil
	}
	workerOnly := map[string]bool{
		"max_tool_calls": true, "max_model_requests": true, "max_cost_usd": true,
		"allowed_tools": true, "resources": true, "depends_on": true,
		"race_models": true, "pause_before": true,
		"gate": true, "initiative": true,
	}
	var diags []eusocia.Diagnostic
	for _, attr := range config {
		if !workerOnly[attr.Name] {
			continue
		}
		message := fmt.Sprintf("move %q into worker_defaults = { %s = ... } or inside a worker block", attr.Name, attr.Name)
		diags = append(diags, eusocia.Diagnostic{
			Severity: eusocia.SeverityError,
			Code:     "BUC1106",
			Message:  message,
		})
	}
	return diags
}

func ensureSingleTopLevelSwarm(ir *eusocia.IR) error {
	if ir == nil {
		return nil
	}
	var names []string
	var visit func(r *eusocia.Region)
	visit = func(r *eusocia.Region) {
		if r == nil {
			return
		}
		for _, n := range r.Nodes {
			if n.Kind.Name == "swarm" {
				name := strings.TrimSpace(n.ID)
				if name == "" {
					name = "<unnamed>"
				}
				names = append(names, name)
			}
		}
		for i := range r.Children {
			ch := &r.Children[i]
			if len(ch.Config) > 0 && ch.Kind == eusocia.RegionGraph {
				name := strings.TrimSpace(ch.ID)
				if name == "" {
					name = "<unnamed>"
				}
				names = append(names, name)
				continue
			}
			visit(ch)
		}
	}
	visit(&ir.Root)
	if len(names) > 1 {
		return fmt.Errorf("multiple swarm definitions found outside pipeline (%s); expected at most one", strings.Join(names, ", "))
	}
	return nil
}

func findFirstSwarmEnvelope(ir *eusocia.IR) ([]eusocia.Attribute, eusocia.Controls, bool) {
	var config []eusocia.Attribute
	var controls eusocia.Controls
	found := false
	var visit func(r *eusocia.Region)
	visit = func(r *eusocia.Region) {
		if found || r == nil {
			return
		}
		for _, n := range r.Nodes {
			if n.Kind.Name == "swarm" {
				config = n.Config
				controls = n.Controls
				found = true
				return
			}
		}
		for i := range r.Children {
			if found {
				return
			}
			ch := &r.Children[i]
			if len(ch.Config) > 0 && ch.Kind == eusocia.RegionGraph {
				config = ch.Config
				controls = ch.Controls
				found = true
				return
			}
			visit(ch)
		}
	}
	if ir != nil {
		visit(&ir.Root)
	}
	return config, controls, found
}

func swarmCollectAllEdges(ir *eusocia.IR) []eusocia.Edge {
	var edges []eusocia.Edge
	var visit func(r *eusocia.Region)
	visit = func(r *eusocia.Region) {
		if r == nil {
			return
		}
		edges = append(edges, r.Edges...)
		for i := range r.Children {
			visit(&r.Children[i])
		}
	}
	if ir != nil {
		visit(&ir.Root)
	}
	return edges
}

func hasPipelineNodes(ir *eusocia.IR) bool {
	if ir == nil {
		return false
	}
	var allNodes []eusocia.Node
	var swarmIDs []string
	swarmCount := 0
	var visit func(r *eusocia.Region)
	visit = func(r *eusocia.Region) {
		if r == nil {
			return
		}
		for _, n := range r.Nodes {
			allNodes = append(allNodes, n)
			if n.Kind.Name == "swarm" {
				swarmCount++
				if strings.TrimSpace(n.ID) != "" {
					swarmIDs = append(swarmIDs, n.ID)
				}
			}
		}
		for i := range r.Children {
			visit(&r.Children[i])
		}
	}
	visit(&ir.Root)
	if swarmCount > 1 {
		return true
	}
	for _, n := range allNodes {
		name := n.Kind.Name
		if name == "" || name == "swarm" || name == "worker" {
			continue
		}
		inside := false
		for _, sid := range swarmIDs {
			if strings.HasPrefix(n.ID, sid+".") {
				inside = true
				break
			}
		}
		if !inside {
			return true
		}
	}
	return false
}

type collectedWorker struct {
	node   eusocia.Node
	fields map[string]any
	id     string
}

type swarmLowerer struct {
	paramEnv  map[string]eusocia.Value
	upstream  map[string]map[string]eusocia.Value
	opts      CompileOptions
	swarmObj  map[string]any
	workers   []*collectedWorker
	byNodeID  map[string][]*collectedWorker
	nodeKinds map[string]string
	edges     []eusocia.Edge
	edgeSeen  map[string]bool
	usedIDs   map[string]bool
}

func lowerSwarmScope(swarmConfig []eusocia.Attribute, swarmControls eusocia.Controls, nodes []eusocia.Node, regions []eusocia.Region, edges []eusocia.Edge, paramEnv map[string]eusocia.Value, upstream map[string]map[string]eusocia.Value, opts CompileOptions) (map[string]any, []any, error) {
	if paramEnv == nil {
		paramEnv = make(map[string]eusocia.Value)
	}
	swarmObj, err := compileConfigAndControls(swarmConfig, swarmControls, false, paramEnv, upstream)
	if err != nil {
		return nil, nil, err
	}
	l := &swarmLowerer{
		paramEnv:  paramEnv,
		upstream:  upstream,
		opts:      opts,
		swarmObj:  swarmObj,
		byNodeID:  make(map[string][]*collectedWorker),
		nodeKinds: make(map[string]string),
		edgeSeen:  make(map[string]bool),
		usedIDs:   make(map[string]bool),
	}
	l.registerEdges(edges)
	if err := l.processScope(nodes, regions, ""); err != nil {
		return nil, nil, err
	}
	l.processEdges()
	workersOut := make([]any, 0, len(l.workers))
	for _, cw := range l.workers {
		workersOut = append(workersOut, cw.fields)
	}
	return swarmObj, workersOut, nil
}

func (l *swarmLowerer) registerEdge(e eusocia.Edge) {
	key := fmt.Sprintf("%s\x00%s\x00%v", e.From.Node, e.To.Node, e.Kind)
	if l.edgeSeen[key] {
		return
	}
	l.edgeSeen[key] = true
	l.edges = append(l.edges, e)
}

func (l *swarmLowerer) registerEdges(edges []eusocia.Edge) {
	for _, e := range edges {
		l.registerEdge(e)
	}
}

func (l *swarmLowerer) addWorker(node eusocia.Node, fields map[string]any, sourceIDs ...string) *collectedWorker {
	id, _ := fields["id"].(string)
	id = strings.TrimSpace(id)
	if id != "" {
		unique := id
		for n := 2; l.usedIDs[unique]; n++ {
			unique = fmt.Sprintf("%s-%d", id, n)
		}
		if unique != id {
			fields["id"] = unique
			id = unique
		}
		l.usedIDs[id] = true
	}
	cw := &collectedWorker{node: node, fields: fields, id: id}
	l.workers = append(l.workers, cw)
	registerSourceID := func(sourceID string) {
		if sourceID == "" {
			return
		}
		workers := l.byNodeID[sourceID]
		if len(workers) == 0 || workers[len(workers)-1] != cw {
			l.byNodeID[sourceID] = append(workers, cw)
		}
	}
	for _, sourceID := range sourceIDs {
		registerSourceID(sourceID)
	}
	registerSourceID(node.ID)
	if node.ID != "" {
		l.nodeKinds[node.ID] = node.Kind.Name
	}
	return cw
}

func (l *swarmLowerer) compileWorkerFields(node eusocia.Node, env map[string]eusocia.Value, defaultVerify string) (map[string]any, error) {
	m, err := compileConfigAndControls(node.Config, node.Controls, true, env, l.upstream)
	if err != nil {
		return nil, err
	}
	if id, _ := m["id"].(string); strings.TrimSpace(id) == "" && node.Label != "" {
		m["id"] = node.Label
	}
	if defaultVerify != "" {
		cur, _ := m["verification_command"].(string)
		if _, ok := m["verification_command"]; !ok || strings.TrimSpace(cur) == "" {
			m["verification_command"] = defaultVerify
		}
	}
	if node.ID != "" {
		l.nodeKinds[node.ID] = node.Kind.Name
	}
	return m, nil
}

func (l *swarmLowerer) compileWorker(node eusocia.Node, env map[string]eusocia.Value, defaultVerify string) (*collectedWorker, error) {
	m, err := l.compileWorkerFields(node, env, defaultVerify)
	if err != nil {
		return nil, err
	}
	return l.addWorker(node, m, node.ID), nil
}

func swarmIsHandledRegionKind(kind eusocia.RegionKind) bool {
	return kind == eusocia.RegionRace || kind == eusocia.RegionLoop || kind == eusocia.RegionScatter
}

func (l *swarmLowerer) collectHandledRegions(regions []eusocia.Region) (map[string]bool, map[string]bool) {
	handledNodes := make(map[string]bool)
	handledRegions := make(map[string]bool)
	var markSubtree func(r *eusocia.Region)
	markSubtree = func(r *eusocia.Region) {
		if r == nil {
			return
		}
		if r.ID != "" {
			handledRegions[r.ID] = true
		}
		l.registerEdges(r.Edges)
		for _, n := range r.Nodes {
			if n.ID != "" {
				handledNodes[n.ID] = true
				l.nodeKinds[n.ID] = n.Kind.Name
			}
		}
		for i := range r.Children {
			markSubtree(&r.Children[i])
		}
	}
	var walk func(r *eusocia.Region)
	walk = func(r *eusocia.Region) {
		if r == nil {
			return
		}
		if swarmIsHandledRegionKind(r.Kind) {
			markSubtree(r)
		}
		for i := range r.Children {
			walk(&r.Children[i])
		}
	}
	for i := range regions {
		walk(&regions[i])
	}
	return handledNodes, handledRegions
}

func swarmNodeIsHandled(n eusocia.Node, handledNodes, handledRegions map[string]bool) bool {
	if n.ID != "" && handledNodes[n.ID] {
		return true
	}
	if n.RegionID != "" && handledRegions[n.RegionID] {
		return true
	}
	if n.ID != "" {
		for rid := range handledRegions {
			if strings.HasPrefix(n.ID, rid+".") {
				return true
			}
		}
	}
	return false
}

func (l *swarmLowerer) processScope(nodes []eusocia.Node, regions []eusocia.Region, defaultVerify string) error {
	handledNodes, handledRegions := l.collectHandledRegions(regions)
	for _, n := range nodes {
		if swarmNodeIsHandled(n, handledNodes, handledRegions) {
			continue
		}
		if n.ID != "" {
			l.nodeKinds[n.ID] = n.Kind.Name
		}
		if n.Kind.Name != "worker" {
			continue
		}
		if _, err := l.compileWorker(n, l.paramEnv, defaultVerify); err != nil {
			return err
		}
	}
	for i := range regions {
		reg := &regions[i]
		switch reg.Kind {
		case eusocia.RegionRace:
			if err := l.handleRaceRegion(reg, defaultVerify); err != nil {
				return err
			}
		case eusocia.RegionLoop:
			if err := l.handleLoopRegion(reg, defaultVerify); err != nil {
				return err
			}
		case eusocia.RegionScatter:
			if err := l.handleScatterRegion(reg, defaultVerify); err != nil {
				return err
			}
		default:
			l.registerEdges(reg.Edges)
			if err := l.processScope(reg.Nodes, reg.Children, defaultVerify); err != nil {
				return err
			}
		}
	}
	return nil
}

func swarmRegionWorkerNodes(reg *eusocia.Region) []eusocia.Node {
	var out []eusocia.Node
	var walk func(r *eusocia.Region)
	walk = func(r *eusocia.Region) {
		if r == nil {
			return
		}
		for _, n := range r.Nodes {
			if n.Kind.Name == "worker" {
				out = append(out, n)
			}
		}
		for i := range r.Children {
			walk(&r.Children[i])
		}
	}
	if reg != nil {
		walk(reg)
	}
	return out
}

func (l *swarmLowerer) handleRaceRegion(reg *eusocia.Region, defaultVerify string) error {
	workerNodes := swarmRegionWorkerNodes(reg)
	if len(workerNodes) == 0 {
		return nil
	}
	type tmpWorker struct {
		node   eusocia.Node
		fields map[string]any
	}
	tmps := make([]tmpWorker, 0, len(workerNodes))
	for _, n := range workerNodes {
		fields, err := l.compileWorkerFields(n, l.paramEnv, defaultVerify)
		if err != nil {
			return err
		}
		tmps = append(tmps, tmpWorker{node: n, fields: fields})
	}
	var models []string
	seenModel := make(map[string]bool)
	for _, t := range tmps {
		model, _ := t.fields["model"].(string)
		model = strings.TrimSpace(model)
		if model == "" || seenModel[model] {
			continue
		}
		seenModel[model] = true
		models = append(models, model)
	}
	if len(models) >= 2 {
		fields := swarmCloneMap(tmps[0].fields)
		raceID := strings.TrimSpace(reg.Label)
		if raceID == "" {
			raceID = swarmLastIDSegment(reg.ID)
		}
		if raceID != "" {
			fields["id"] = raceID
		}
		modelsAny := make([]any, 0, len(models))
		for _, m := range models {
			modelsAny = append(modelsAny, m)
		}
		fields["race_models"] = modelsAny
		if cur, _ := fields["model"].(string); strings.TrimSpace(cur) == "" {
			fields["model"] = models[0]
		}
		ids := []string{reg.ID}
		for _, t := range tmps {
			ids = append(ids, t.node.ID)
		}
		l.addWorker(tmps[0].node, fields, ids...)
		return nil
	}
	for _, t := range tmps {
		l.addWorker(t.node, t.fields, t.node.ID)
	}
	return nil
}

func (l *swarmLowerer) nodeAttrString(node eusocia.Node, names ...string) (string, bool) {
	want := make(map[string]bool, len(names))
	for _, name := range names {
		want[name] = true
	}
	for _, attr := range node.Config {
		if !want[attr.Name] {
			continue
		}
		v, err := exprToGoValue(attr.Value, attr.Name, l.paramEnv, l.upstream)
		if err != nil {
			continue
		}
		if s, ok := v.(string); ok {
			return s, true
		}
		return fmt.Sprint(v), true
	}
	return "", false
}

func (l *swarmLowerer) findVerifyCommand(reg *eusocia.Region) string {
	found := ""
	var walk func(r *eusocia.Region)
	walk = func(r *eusocia.Region) {
		if r == nil || found != "" {
			return
		}
		for _, n := range r.Nodes {
			if n.Kind.Name != "verify" {
				continue
			}
			if s, ok := l.nodeAttrString(n, "command", "verification_command"); ok && strings.TrimSpace(s) != "" {
				found = s
				return
			}
		}
		for i := range r.Children {
			walk(&r.Children[i])
			if found != "" {
				return
			}
		}
	}
	walk(reg)
	return found
}

func (l *swarmLowerer) handleLoopRegion(reg *eusocia.Region, defaultVerify string) error {
	label := strings.TrimSpace(reg.Label)
	if label == "" {
		label = swarmLastIDSegment(reg.ID)
	}
	if reg.MaxBound <= 0 {
		return fmt.Errorf("EUS1405: loop %q requires a positive max bound", label)
	}
	if reg.Collection != nil {
		return fmt.Errorf("EUS1405: loop %q cannot combine max bound with collection", label)
	}
	if prev, ok := l.swarmObj["max_repair_attempts"].(int64); ok && prev != int64(reg.MaxBound) {
		return fmt.Errorf("EUS1405: loop %q max bound %d conflicts with existing max_repair_attempts %d", label, reg.MaxBound, prev)
	}
	if _, ok := l.swarmObj["auto_repair"]; !ok {
		l.swarmObj["auto_repair"] = true
	}
	if _, ok := l.swarmObj["max_repair_attempts"]; !ok {
		l.swarmObj["max_repair_attempts"] = int64(reg.MaxBound)
	}
	effectiveVerify := defaultVerify
	if cmd := l.findVerifyCommand(reg); strings.TrimSpace(cmd) != "" {
		effectiveVerify = cmd
	}
	before := len(l.workers)
	if err := l.processScope(reg.Nodes, reg.Children, effectiveVerify); err != nil {
		return err
	}
	if reg.ID != "" && len(l.workers) > before {
		l.byNodeID[reg.ID] = append(l.byNodeID[reg.ID], l.workers[before:]...)
	}
	return nil
}

func swarmFindRegionNode(reg *eusocia.Region, kindName string) *eusocia.Node {
	var found *eusocia.Node
	var walk func(r *eusocia.Region)
	walk = func(r *eusocia.Region) {
		if r == nil || found != nil {
			return
		}
		for i := range r.Nodes {
			if r.Nodes[i].Kind.Name == kindName {
				found = &r.Nodes[i]
				return
			}
		}
		for i := range r.Children {
			walk(&r.Children[i])
			if found != nil {
				return
			}
		}
	}
	walk(reg)
	return found
}

func (l *swarmLowerer) plannedWorkersForScatter(planNode *eusocia.Node, reg *eusocia.Region) ([]overlay.PlannedWorker, error) {
	fields, err := compileConfigAndControls(planNode.Config, planNode.Controls, false, l.paramEnv, l.upstream)
	if err != nil {
		return nil, err
	}
	targets := swarmStringList(fields["targets"])
	if len(targets) == 0 {
		targets = swarmStringList(fields["path"])
	}
	if len(targets) == 0 {
		targets = swarmStringList(fields["entities"])
	}
	if len(targets) == 0 {
		targets = swarmStringList(fields["plan"])
	}
	goal := ""
	if s, ok := fields["description"].(string); ok {
		goal = strings.TrimSpace(s)
	}
	if goal == "" {
		goal = strings.TrimSpace(planNode.Label)
	}
	if goal == "" && reg != nil {
		goal = strings.TrimSpace(reg.Label)
	}
	if goal == "" {
		goal = "scatter"
	}
	plan, err := overlay.PlanSwarmDAG(l.opts.WorkDir, goal, targets, overlay.PlanOptions{})
	if err != nil {
		return nil, fmt.Errorf("canopy.plan scatter: %w", err)
	}
	return plan.Workers, nil
}

func (l *swarmLowerer) handleScatterRegion(reg *eusocia.Region, defaultVerify string) error {
	label := strings.TrimSpace(reg.Label)
	if label == "" {
		label = swarmLastIDSegment(reg.ID)
	}
	if reg.MaxBound <= 0 {
		return fmt.Errorf("EUS1405: scatter %q requires a positive max bound", label)
	}
	maxBound := int(reg.MaxBound)
	planNode := swarmFindRegionNode(reg, "canopy.plan")
	var items []any
	var plannedWorkers []overlay.PlannedWorker
	havePlan := false
	isCanopyCall := reg.Collection != nil && reg.Collection.Kind == eusocia.ExprCall &&
		(reg.Collection.Callee == "canopy.plan" || reg.Collection.Callee == "buckley.canopy.plan")
	if isCanopyCall {
		if l.opts.WorkDir != "" {
			pws, err := l.plannedWorkersForCanopyCall(reg.Collection, label)
			if err != nil {
				return err
			}
			plannedWorkers = pws
			havePlan = true
		}
	} else if reg.Collection != nil {
		v, err := exprToGoValue(*reg.Collection, "from", l.paramEnv, l.upstream)
		if err != nil {
			if planNode == nil {
				return fmt.Errorf("scatter %q collection: %w", label, err)
			}
		} else {
			items = swarmGoValueToItems(v)
		}
	}
	if !havePlan && len(items) == 0 && planNode != nil && l.opts.WorkDir != "" {
		pws, err := l.plannedWorkersForScatter(planNode, reg)
		if err != nil {
			return err
		}
		plannedWorkers = pws
		havePlan = true
	}
	if havePlan {
		if len(plannedWorkers) > maxBound {
			return fmt.Errorf("EUS1405: scatter %q planned %d items exceeds max bound %d", label, len(plannedWorkers), maxBound)
		}
	} else if len(items) > maxBound {
		return fmt.Errorf("EUS1405: scatter %q collection has %d items, exceeding max bound %d", label, len(items), maxBound)
	}
	templates := swarmRegionWorkerNodes(reg)
	if havePlan && len(templates) == 0 {
		refNode := eusocia.Node{}
		if planNode != nil {
			refNode = *planNode
		}
		for _, pw := range plannedWorkers {
			l.addWorker(refNode, swarmPlannedWorkerFields(pw), reg.ID)
		}
		return nil
	}
	if havePlan {
		items = make([]any, 0, len(plannedWorkers))
		for _, pw := range plannedWorkers {
			items = append(items, swarmPlannedBindValue(pw))
		}
	}
	bindVar := strings.TrimSpace(reg.BindVar)
	before := len(l.workers)
	for idx, itemAny := range items {
		envClone := swarmCloneValueEnv(l.paramEnv)
		boundVal := swarmAnyToEusociaValue(itemAny)
		envClone["item"] = boundVal
		if bindVar != "" {
			envClone[bindVar] = boundVal
		}
		envClone["index"] = eusocia.Value{Kind: eusocia.ValueInt, Int: int64(idx)}
		for _, tn := range templates {
			fields, err := l.compileWorkerFields(tn, envClone, defaultVerify)
			if err != nil {
				return err
			}
			rawID, _ := fields["id"].(string)
			hadInterpolation := strings.Contains(rawID, "${")
			if hadInterpolation {
				rawID = strings.TrimSpace(interpolateSwarmString(rawID, envClone))
			}
			baseID := strings.TrimSpace(rawID)
			if baseID == "" {
				baseID = strings.TrimSpace(interpolateSwarmString(strings.TrimSpace(tn.Label), envClone))
			}
			if baseID == "" {
				baseID = label
			}
			if baseID == "" {
				baseID = "worker"
			}
			if hadInterpolation && rawID != "" && len(templates) == 1 {
				fields["id"] = baseID
			} else {
				fields["id"] = fmt.Sprintf("%s-%d", baseID, idx+1)
			}
			cw := l.addWorker(tn, fields, tn.ID)
			if havePlan {
				swarmMergePlannedWorker(cw.fields, plannedWorkers[idx])
			}
		}
	}
	if l.opts.CheckClaims && len(l.workers)-before > 1 {
		var regionWorkers []any
		for _, cw := range l.workers[before:] {
			regionWorkers = append(regionWorkers, cw.fields)
		}
		if claimDiags := CheckClaims(regionWorkers); eusocia.HasErrors(claimDiags) {
			return fmt.Errorf("EUS1405: %s", formatDiagnosticsSummary(claimDiags))
		}
	}
	if reg.ID != "" && len(l.workers) > before {
		l.byNodeID[reg.ID] = append(l.byNodeID[reg.ID], l.workers[before:]...)
	}
	return nil
}

func (l *swarmLowerer) plannedWorkersForCanopyCall(call *eusocia.Expr, fallbackGoal string) ([]overlay.PlannedWorker, error) {
	if call == nil {
		return nil, nil
	}
	argVal := func(name string, pos int) (any, bool, error) {
		if expr, ok := call.NamedArgs[name]; ok {
			v, err := exprToGoValue(expr, name, l.paramEnv, l.upstream)
			return v, true, err
		}
		if pos >= 0 && pos < len(call.Args) {
			v, err := exprToGoValue(call.Args[pos], name, l.paramEnv, l.upstream)
			return v, true, err
		}
		return nil, false, nil
	}
	var targets []string
	for idx, key := range []string{"path", "targets", "entities"} {
		pos := -1
		if idx == 0 {
			pos = 0
		}
		if v, ok, err := argVal(key, pos); err != nil {
			return nil, fmt.Errorf("canopy.plan %s: %w", key, err)
		} else if ok {
			targets = append(targets, swarmStringList(v)...)
		}
	}
	mode := ""
	if v, ok, err := argVal("mode", -1); err != nil {
		return nil, fmt.Errorf("canopy.plan mode: %w", err)
	} else if ok {
		if s, ok := v.(string); ok {
			mode = strings.ToLower(strings.TrimSpace(s))
		}
	}
	goal := strings.TrimSpace(fallbackGoal)
	for _, key := range []string{"goal", "description"} {
		if v, ok, err := argVal(key, -1); err == nil && ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				goal = strings.TrimSpace(s)
				break
			}
		}
	}
	if goal == "" {
		goal = "scatter"
	}
	var plan overlay.SwarmPlan
	var err error
	if mode == "decl" || mode == "entity" {
		plan, err = overlay.PlanEntitySlices(l.opts.WorkDir, goal, targets, overlay.PlanOptions{})
	} else {
		plan, err = overlay.PlanSwarmDAG(l.opts.WorkDir, goal, targets, overlay.PlanOptions{})
	}
	if err != nil {
		return nil, fmt.Errorf("canopy.plan scatter: %w", err)
	}
	return plan.Workers, nil
}

func swarmPlannedBindValue(pw overlay.PlannedWorker) eusocia.Value {
	res := ""
	if len(pw.Resources) > 0 {
		res = pw.Resources[0]
	}
	cleanRes := strings.TrimPrefix(res, "readonly:")
	filePath, symbol, _ := strings.Cut(cleanRes, "#")
	pkgDir := ""
	if filePath != "" {
		slash := filepath.ToSlash(filePath)
		if idx := strings.LastIndex(slash, "/"); idx > 0 {
			pkgDir = slash[:idx]
		} else {
			pkgDir = "."
		}
	}
	resList := make([]eusocia.Value, 0, len(pw.Resources))
	for _, r := range pw.Resources {
		resList = append(resList, eusocia.Value{Kind: eusocia.ValueString, String: r})
	}
	return eusocia.Value{
		Kind: eusocia.ValueMap,
		Map: map[string]eusocia.Value{
			"id":                   {Kind: eusocia.ValueString, String: pw.ID},
			"resource":             {Kind: eusocia.ValueString, String: res},
			"resources":            {Kind: eusocia.ValueList, List: resList},
			"path":                 {Kind: eusocia.ValueString, String: filePath},
			"symbol":               {Kind: eusocia.ValueString, String: symbol},
			"package":              {Kind: eusocia.ValueString, String: pkgDir},
			"initial_task":         {Kind: eusocia.ValueString, String: pw.InitialTask},
			"verification_command": {Kind: eusocia.ValueString, String: pw.VerificationCommand},
		},
	}
}

func swarmPlannedWorkerFields(pw overlay.PlannedWorker) map[string]any {
	fields := make(map[string]any)
	if strings.TrimSpace(pw.ID) != "" {
		fields["id"] = pw.ID
	}
	if pw.InitialTask != "" {
		fields["initial_task"] = pw.InitialTask
	}
	if len(pw.Resources) > 0 {
		fields["resources"] = swarmAnyStringSlice(pw.Resources)
	}
	if pw.VerificationCommand != "" {
		fields["verification_command"] = pw.VerificationCommand
	}
	if pw.Hydrate {
		fields["hydrate"] = true
	}
	if len(pw.DependsOn) > 0 {
		fields["depends_on"] = swarmAnyStringSlice(pw.DependsOn)
	}
	return fields
}

func swarmMergePlannedWorker(fields map[string]any, pw overlay.PlannedWorker) {
	if _, ok := fields["resources"]; !ok && len(pw.Resources) > 0 {
		fields["resources"] = swarmAnyStringSlice(pw.Resources)
	}
	if cur, _ := fields["verification_command"].(string); strings.TrimSpace(cur) == "" && pw.VerificationCommand != "" {
		if _, ok := fields["verification_command"]; !ok || strings.TrimSpace(cur) == "" {
			fields["verification_command"] = pw.VerificationCommand
		}
	}
	if _, ok := fields["hydrate"]; !ok && pw.Hydrate {
		fields["hydrate"] = true
	}
	if cur, _ := fields["initial_task"].(string); strings.TrimSpace(cur) == "" && pw.InitialTask != "" {
		fields["initial_task"] = pw.InitialTask
	}
}

func (l *swarmLowerer) processEdges() {
	preds := make(map[string][]string)
	for _, e := range l.edges {
		if e.Kind != eusocia.EdgeRequiresSuccess {
			continue
		}
		list := preds[e.To.Node]
		seen := false
		for _, p := range list {
			if p == e.From.Node {
				seen = true
				break
			}
		}
		if !seen {
			preds[e.To.Node] = append(list, e.From.Node)
		}
	}
	for _, e := range l.edges {
		if e.Kind != eusocia.EdgeRequiresSuccess {
			continue
		}
		toWorkers := l.byNodeID[e.To.Node]
		if len(toWorkers) == 0 {
			continue
		}
		if swarmIsGateKind(l.nodeKinds[e.From.Node]) {
			for _, tw := range toWorkers {
				if _, explicit := tw.fields["pause_before"]; !explicit {
					tw.fields["pause_before"] = true
				}
				for _, depID := range l.transitiveWorkerDeps(e.From.Node, preds) {
					if depID != "" && depID != tw.id {
						appendDep(tw.fields, depID)
					}
				}
			}
			continue
		}
		fromWorkers := l.byNodeID[e.From.Node]
		if len(fromWorkers) == 0 {
			continue
		}
		for _, tw := range toWorkers {
			for _, fw := range fromWorkers {
				if fw.id != "" && fw.id != tw.id {
					appendDep(tw.fields, fw.id)
				}
			}
		}
	}
}

func swarmIsGateKind(name string) bool {
	return name == "approve" || name == "pause" || name == "gate"
}

func (l *swarmLowerer) transitiveWorkerDeps(start string, preds map[string][]string) []string {
	var result []string
	seenID := make(map[string]bool)
	visited := map[string]bool{start: true}
	var visit func(id string)
	visit = func(id string) {
		for _, pred := range preds[id] {
			if visited[pred] {
				continue
			}
			visited[pred] = true
			if ws, ok := l.byNodeID[pred]; ok && len(ws) > 0 {
				for _, w := range ws {
					if w.id != "" && !seenID[w.id] {
						seenID[w.id] = true
						result = append(result, w.id)
					}
				}
				continue
			}
			visit(pred)
		}
	}
	visit(start)
	return result
}

func appendDep(workerMap map[string]any, depID string) {
	existing, has := workerMap["depends_on"]
	var deps []any
	if has && existing != nil {
		if slice, ok := existing.([]any); ok {
			deps = append(deps, slice...)
		}
	}
	for _, d := range deps {
		if ds, ok := d.(string); ok && ds == depID {
			return
		}
	}
	deps = append(deps, depID)
	workerMap["depends_on"] = deps
}

func compileConfigAndControls(attrs []eusocia.Attribute, controls eusocia.Controls, isWorker bool, paramEnv map[string]eusocia.Value, upstreamOutputs map[string]map[string]eusocia.Value) (map[string]any, error) {
	out := make(map[string]any)
	explicit := make(map[string]bool)
	var aliasTimeout any
	var aliasRetry any
	var aliasBudget any
	var aliasConcurrency any
	hasAliasTimeout := false
	hasAliasRetry := false
	hasAliasBudget := false
	hasAliasConcurrency := false

	for _, attr := range attrs {
		val, err := exprToGoValue(attr.Value, attr.Name, paramEnv, upstreamOutputs)
		if err != nil {
			return nil, fmt.Errorf("attribute %q: %w", attr.Name, err)
		}
		switch attr.Name {
		case "timeout":
			aliasTimeout = durationToSeconds(attr.Value, val, paramEnv)
			hasAliasTimeout = true
		case "retry":
			aliasRetry = val
			hasAliasRetry = true
		case "budget":
			aliasBudget = moneyToUSD(attr.Value, val, paramEnv)
			hasAliasBudget = true
		case "concurrency":
			if !isWorker {
				aliasConcurrency = val
				hasAliasConcurrency = true
			}
		case "after", "description":
			// Represented via IR edges or metadata, not raw Buckley runtime fields.
		default:
			explicit[attr.Name] = true
			out[attr.Name] = val
		}
	}

	if !explicit["timeout_seconds"] {
		if hasAliasTimeout && aliasTimeout != nil {
			out["timeout_seconds"] = aliasTimeout
		} else if controls.Timeout != nil {
			out["timeout_seconds"] = durationSecondsValue(*controls.Timeout)
		}
	}
	if !explicit["max_retries"] {
		if hasAliasRetry && aliasRetry != nil {
			out["max_retries"] = aliasRetry
		} else if controls.Retry != nil {
			out["max_retries"] = int64(controls.Retry.AdditionalAttempts)
		}
	}
	if isWorker && !explicit["max_cost_usd"] {
		if hasAliasBudget && aliasBudget != nil {
			out["max_cost_usd"] = aliasBudget
		} else if controls.Budget != nil {
			out["max_cost_usd"] = float64(controls.Budget.Micros) / 1_000_000.0
		}
	}
	if !isWorker && !explicit["max_concurrency"] {
		if hasAliasConcurrency && aliasConcurrency != nil {
			out["max_concurrency"] = aliasConcurrency
		} else if controls.Concurrency != nil {
			out["max_concurrency"] = *controls.Concurrency
		}
	}
	if foldAlias, ok := out["fold_tool_calls"]; ok {
		if !explicit["context_fold_tool_calls"] {
			out["context_fold_tool_calls"] = foldAlias
		}
		delete(out, "fold_tool_calls")
	}

	if err := validateMinConcurrencyElastic(out); err != nil {
		return nil, err
	}

	return out, nil
}

func validateMinConcurrencyElastic(m map[string]any) error {
	if v, ok := m["min_concurrency"]; ok && v != nil {
		valid := false
		switch n := v.(type) {
		case int:
			valid = n > 0
		case int64:
			valid = n > 0
		case int32:
			valid = n > 0
		case uint:
			valid = n > 0
		case uint64:
			valid = n > 0
		case uint32:
			valid = n > 0
		case float64:
			valid = n > 0 && n == float64(int64(n))
		case float32:
			f := float64(n)
			valid = f > 0 && f == float64(int64(f))
		}
		if !valid {
			return fmt.Errorf("attribute \"min_concurrency\": must be a positive integer (got %v)", v)
		}
	}
	if v, ok := m["elastic"]; ok && v != nil {
		switch e := v.(type) {
		case bool:
		case string:
			if !strings.EqualFold(strings.TrimSpace(e), "auto") {
				return fmt.Errorf("attribute \"elastic\": must be a bool or \"auto\" (got %q)", e)
			}
		default:
			return fmt.Errorf("attribute \"elastic\": must be a bool or \"auto\" (got %T)", v)
		}
	}
	return nil
}

func resolveLiteralParam(expr eusocia.Expr, paramEnv map[string]eusocia.Value) (eusocia.Value, bool) {
	if expr.Kind == eusocia.ExprLiteral && expr.Literal != nil {
		return *expr.Literal, true
	}
	if expr.Kind == eusocia.ExprIdent {
		v, ok := paramEnv[expr.Ident]
		return v, ok
	}
	return eusocia.Value{}, false
}

func durationToSeconds(expr eusocia.Expr, fallback any, paramEnv map[string]eusocia.Value) any {
	if lit, ok := resolveLiteralParam(expr, paramEnv); ok && lit.Kind == eusocia.ValueDuration {
		return durationSecondsValue(lit.Duration)
	}
	return fallback
}

func moneyToUSD(expr eusocia.Expr, fallback any, paramEnv map[string]eusocia.Value) any {
	if lit, ok := resolveLiteralParam(expr, paramEnv); ok && lit.Kind == eusocia.ValueMoney {
		return float64(lit.Money.Micros) / 1_000_000.0
	}
	return fallback
}

func durationSecondsValue(d interface{ Seconds() float64 }) any {
	secs := d.Seconds()
	if secs == float64(int64(secs)) {
		return int64(secs)
	}
	return secs
}

func exprToGoValue(e eusocia.Expr, attrName string, paramEnv map[string]eusocia.Value, upstreamOutputs map[string]map[string]eusocia.Value) (any, error) {
	switch e.Kind {
	case eusocia.ExprLiteral:
		if e.Literal == nil {
			return nil, nil
		}
		if e.Literal.Kind == eusocia.ValueString && strings.Contains(e.Literal.String, "${") && len(paramEnv) > 0 {
			return interpolateSwarmString(e.Literal.String, paramEnv), nil
		}
		return valueToGoValue(*e.Literal, attrName)
	case eusocia.ExprIdent:
		if pv, ok := paramEnv[e.Ident]; ok {
			return valueToGoValue(pv, attrName)
		}
		return e.Ident, nil
	case eusocia.ExprList:
		out := make([]any, 0, len(e.List))
		for _, el := range e.List {
			v, err := exprToGoValue(el, "", paramEnv, upstreamOutputs)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case eusocia.ExprRecord:
		out := make(map[string]any, len(e.Record))
		for k, rv := range e.Record {
			v, err := exprToGoValue(rv, k, paramEnv, upstreamOutputs)
			if err != nil {
				return nil, err
			}
			out[k] = v
		}
		return out, nil
	case eusocia.ExprPort:
		if strings.TrimSpace(e.Ident) == "" || strings.TrimSpace(e.Port) == "" {
			return nil, fmt.Errorf("unresolved port reference %q.%q in Buckley swarm config", e.Ident, e.Port)
		}
		if pv, ok := paramEnv[e.Ident]; ok && pv.Kind == eusocia.ValueMap && pv.Map != nil {
			if fieldVal, ok := pv.Map[e.Port]; ok {
				return valueToGoValue(fieldVal, attrName)
			}
		}
		if v, ok := swarmLookupPort(e.Ident, e.Port, upstreamOutputs); ok {
			return valueToGoValue(v, attrName)
		}
		return e.Ident + "." + e.Port, nil
	case eusocia.ExprBinary:
		if e.Op == "+" && e.Left != nil && e.Right != nil {
			left, err := exprToGoValue(*e.Left, attrName, paramEnv, upstreamOutputs)
			if err != nil {
				return nil, err
			}
			right, err := exprToGoValue(*e.Right, attrName, paramEnv, upstreamOutputs)
			if err != nil {
				return nil, err
			}
			return addBinaryGoValues(left, right)
		}
		if e.Op == "-" && e.Left != nil && e.Right == nil {
			inner, err := exprToGoValue(*e.Left, attrName, paramEnv, upstreamOutputs)
			if err != nil {
				return nil, err
			}
			switch n := inner.(type) {
			case int64:
				return -n, nil
			case float64:
				return -n, nil
			}
		}
		return nil, fmt.Errorf("unsupported binary expression %q in Buckley swarm config", e.Op)
	default:
		return nil, fmt.Errorf("unsupported expression kind %q in Buckley swarm config", e.Kind)
	}
}

func swarmLookupPort(ident, port string, upstreamOutputs map[string]map[string]eusocia.Value) (eusocia.Value, bool) {
	if len(upstreamOutputs) == 0 || ident == "" || port == "" {
		return eusocia.Value{}, false
	}
	if outputs, ok := upstreamOutputs[ident]; ok {
		if v, ok := outputs[port]; ok {
			return v, true
		}
	}
	var keys []string
	suffix := "." + ident
	for key := range upstreamOutputs {
		if strings.HasSuffix(key, suffix) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		if v, ok := upstreamOutputs[key][port]; ok {
			return v, true
		}
	}
	return eusocia.Value{}, false
}

func addBinaryGoValues(left, right any) (any, error) {
	switch l := left.(type) {
	case string:
		r, ok := right.(string)
		if !ok {
			return nil, fmt.Errorf("cannot add string and %T in Buckley swarm config", right)
		}
		return l + r, nil
	case int64:
		switch r := right.(type) {
		case int64:
			return l + r, nil
		case float64:
			return float64(l) + r, nil
		default:
			return nil, fmt.Errorf("cannot add int64 and %T in Buckley swarm config", right)
		}
	case float64:
		switch r := right.(type) {
		case int64:
			return l + float64(r), nil
		case float64:
			return l + r, nil
		default:
			return nil, fmt.Errorf("cannot add float64 and %T in Buckley swarm config", right)
		}
	default:
		return nil, fmt.Errorf("unsupported '+' operand types %T and %T in Buckley swarm config", left, right)
	}
}

func valueToGoValue(v eusocia.Value, attrName string) (any, error) {
	switch v.Kind {
	case eusocia.ValueNull, "":
		return nil, nil
	case eusocia.ValueBool:
		return v.Bool, nil
	case eusocia.ValueInt:
		return v.Int, nil
	case eusocia.ValueDecimal:
		f, err := strconv.ParseFloat(v.Decimal, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid decimal %q: %w", v.Decimal, err)
		}
		return f, nil
	case eusocia.ValueString:
		return v.String, nil
	case eusocia.ValuePath:
		return v.Path, nil
	case eusocia.ValueCommand:
		return v.Command, nil
	case eusocia.ValueBytes:
		return v.Bytes, nil
	case eusocia.ValueDuration:
		if attrName == "timeout_seconds" || attrName == "timeout" {
			return durationSecondsValue(v.Duration), nil
		}
		return v.Duration.String(), nil
	case eusocia.ValueMoney:
		return float64(v.Money.Micros) / 1_000_000.0, nil
	case eusocia.ValueArtifactRef:
		return v.ArtifactRef, nil
	case eusocia.ValueList:
		out := make([]any, 0, len(v.List))
		for _, el := range v.List {
			gv, err := valueToGoValue(el, "")
			if err != nil {
				return nil, err
			}
			out = append(out, gv)
		}
		return out, nil
	case eusocia.ValueMap:
		out := make(map[string]any, len(v.Map))
		for k, mv := range v.Map {
			gv, err := valueToGoValue(mv, k)
			if err != nil {
				return nil, err
			}
			out[k] = gv
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported literal value kind %q", v.Kind)
	}
}

func swarmCloneValueEnv(env map[string]eusocia.Value) map[string]eusocia.Value {
	out := make(map[string]eusocia.Value, len(env))
	for k, v := range env {
		out[k] = v
	}
	return out
}

func swarmCloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func swarmLastIDSegment(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	parts := strings.Split(id, ".")
	return parts[len(parts)-1]
}

func swarmGoValueToItems(v any) []any {
	switch t := v.(type) {
	case nil:
		return nil
	case []any:
		return t
	case []string:
		out := make([]any, 0, len(t))
		for _, s := range t {
			out = append(out, s)
		}
		return out
	default:
		return []any{v}
	}
}

func swarmAnyToEusociaValue(v any) eusocia.Value {
	switch t := v.(type) {
	case nil:
		return eusocia.Value{Kind: eusocia.ValueNull}
	case eusocia.Value:
		return t
	case string:
		return eusocia.Value{Kind: eusocia.ValueString, String: t}
	case bool:
		return eusocia.Value{Kind: eusocia.ValueBool, Bool: t}
	case int:
		return eusocia.Value{Kind: eusocia.ValueInt, Int: int64(t)}
	case int64:
		return eusocia.Value{Kind: eusocia.ValueInt, Int: t}
	case float64:
		return eusocia.Value{Kind: eusocia.ValueDecimal, Decimal: strconv.FormatFloat(t, 'f', -1, 64)}
	case []any:
		list := make([]eusocia.Value, 0, len(t))
		for _, el := range t {
			list = append(list, swarmAnyToEusociaValue(el))
		}
		return eusocia.Value{Kind: eusocia.ValueList, List: list}
	case map[string]any:
		m := make(map[string]eusocia.Value, len(t))
		for k, mv := range t {
			m[k] = swarmAnyToEusociaValue(mv)
		}
		return eusocia.Value{Kind: eusocia.ValueMap, Map: m}
	default:
		return eusocia.Value{Kind: eusocia.ValueString, String: fmt.Sprint(v)}
	}
}

func swarmStringList(v any) []string {
	switch t := v.(type) {
	case nil:
		return nil
	case string:
		if strings.TrimSpace(t) == "" {
			return nil
		}
		return []string{t}
	case []string:
		return append([]string{}, t...)
	case []any:
		var out []string
		for _, el := range t {
			if s, ok := el.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return []string{fmt.Sprint(v)}
	}
}

func swarmAnyStringSlice(values []string) []any {
	out := make([]any, 0, len(values))
	for _, s := range values {
		out = append(out, s)
	}
	return out
}

func formatDiagnosticsSummary(diags []eusocia.Diagnostic) string {
	if len(diags) == 0 {
		return ""
	}
	var entries []string
	var prevFormatted string
	var prevCode string
	var prevMessage string
	inEUS1001Run := false
	for _, d := range diags {
		formatted := d.Format()
		if formatted == "" {
			if d.Code != "" {
				formatted = fmt.Sprintf("[%s] %s", d.Code, d.Message)
			} else {
				formatted = d.Message
			}
		}
		isEUS1001 := d.Code == "EUS1001"
		if len(entries) > 0 {
			// Coalesce duplicate adjacent diagnostics.
			if formatted == prevFormatted || (d.Code != "" && d.Code == prevCode && d.Message == prevMessage) {
				inEUS1001Run = isEUS1001
				continue
			}
			// Coalesce cascading EUS1001 syntax-recovery errors: after the
			// first EUS1001 in a contiguous run, drop the recovery cascade.
			if isEUS1001 && inEUS1001Run {
				continue
			}
		}
		entries = append(entries, formatted)
		prevFormatted = formatted
		prevCode = d.Code
		prevMessage = d.Message
		inEUS1001Run = isEUS1001
	}
	if len(entries) > 8 {
		extra := len(entries) - 8
		entries = entries[:8]
		entries = append(entries, fmt.Sprintf("(+%d more)", extra))
	}
	return strings.Join(entries, "; ")
}

func interpolateSwarmString(s string, paramEnv map[string]eusocia.Value) string {
	if !strings.Contains(s, "${") || len(paramEnv) == 0 {
		return s
	}
	var b strings.Builder
	rest := s
	for {
		idx := strings.Index(rest, "${")
		if idx < 0 {
			b.WriteString(rest)
			break
		}
		b.WriteString(rest[:idx])
		after := rest[idx+2:]
		end := strings.IndexByte(after, '}')
		if end < 0 {
			b.WriteString(rest[idx:])
			break
		}
		expr := strings.TrimSpace(after[:end])
		replacement, ok := lookupInterpolatedParam(expr, paramEnv)
		if ok {
			b.WriteString(replacement)
		} else {
			b.WriteString(rest[idx : idx+2+end+1])
		}
		rest = after[end+1:]
	}
	return b.String()
}

func lookupInterpolatedParam(expr string, paramEnv map[string]eusocia.Value) (string, bool) {
	if val, ok := paramEnv[expr]; ok {
		return swarmValueAsString(val), true
	}
	base, field, hasDot := strings.Cut(expr, ".")
	if !hasDot {
		return "", false
	}
	pv, ok := paramEnv[base]
	if !ok || pv.Kind != eusocia.ValueMap || pv.Map == nil {
		return "", false
	}
	fv, ok := pv.Map[field]
	if !ok {
		return "", false
	}
	return swarmValueAsString(fv), true
}

func swarmValueAsString(v eusocia.Value) string {
	switch v.Kind {
	case eusocia.ValueString:
		return v.String
	case eusocia.ValuePath:
		return v.Path
	case eusocia.ValueCommand:
		return v.Command
	case eusocia.ValueInt:
		return strconv.FormatInt(v.Int, 10)
	case eusocia.ValueDecimal:
		return v.Decimal
	case eusocia.ValueBool:
		return strconv.FormatBool(v.Bool)
	default:
		return v.String
	}
}
