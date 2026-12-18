package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/target/local"
	"m31labs.dev/buckley/pkg/config"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

var eusociaSwarmRunner = runSwarmParamsWithDefaultStores

func runSwarmParamsWithDefaultStores(ctx context.Context, workDir string, params map[string]any) (*builtin.Result, error) {
	stores, closeStores, err := openGoalStores()
	if err != nil {
		return nil, fmt.Errorf("swarm storage failure: %w", err)
	}
	defer closeStores()
	return executeLocalSwarmParams(ctx, workDir, stores, params)
}

type eusociaSwarmSession struct {
	mu               sync.Mutex
	stores           *goalStores
	closeStores      func()
	cfg              *config.Config
	mgr              *model.Manager
	loadedModels     map[string]struct{}
	sharedScratchDir string
	sharedScratchNS  string
	stderr           io.Writer
}

func newEusociaSwarmSession(stderr io.Writer) *eusociaSwarmSession {
	return &eusociaSwarmSession{
		loadedModels: make(map[string]struct{}),
		stderr:       stderr,
	}
}

func (s *eusociaSwarmSession) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	closeFn := s.closeStores
	scratchDir := s.sharedScratchDir
	s.closeStores = nil
	s.stores = nil
	s.mgr = nil
	s.cfg = nil
	s.sharedScratchDir = ""
	s.sharedScratchNS = ""
	s.mu.Unlock()
	if scratchDir != "" {
		_ = os.RemoveAll(scratchDir)
	}
	if closeFn != nil {
		closeFn()
	}
}

func (s *eusociaSwarmSession) ensureSharedScratch() (string, string) {
	if s == nil {
		return "", ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sharedScratchDir == "" {
		dir, err := os.MkdirTemp("", "buckley-eus-scratch-")
		if err == nil {
			s.sharedScratchDir = dir
			s.sharedScratchNS = filepath.Base(dir)
		}
	}
	return s.sharedScratchDir, s.sharedScratchNS
}

func (s *eusociaSwarmSession) withSharedScratchParams(params map[string]any) map[string]any {
	runParams := maps.Clone(params)
	if runParams == nil {
		runParams = make(map[string]any)
	}
	dryRun, _ := runParams["dry_run"].(bool)
	scratchExplicit, hasScratch := runParams["scratch"].(bool)
	if dryRun || (hasScratch && !scratchExplicit) {
		return runParams
	}
	scratchDir, scratchNS := s.ensureSharedScratch()
	if scratchDir != "" {
		if cur, _ := runParams["scratch_dir"].(string); strings.TrimSpace(cur) == "" {
			runParams["scratch_dir"] = scratchDir
		}
		if curNS, _ := runParams["scratch_namespace"].(string); strings.TrimSpace(curNS) == "" && scratchNS != "" {
			runParams["scratch_namespace"] = scratchNS
		}
	}
	return runParams
}

func (s *eusociaSwarmSession) Run(ctx context.Context, workDir string, params map[string]any) (*builtin.Result, error) {
	stores, cfg, mgr, err := s.prepare(params)
	if err != nil {
		return nil, err
	}
	runParams := s.withSharedScratchParams(params)
	if prog, _ := runParams["progress"].(bool); prog && s.stderr != nil {
		ctx = builtin.WithSwarmProgressWriter(ctx, s.stderr)
	}
	return executeLocalSwarmParamsWithManager(ctx, workDir, stores, cfg, mgr, runParams)
}

func (s *eusociaSwarmSession) prepare(params map[string]any) (*goalStores, *config.Config, *model.Manager, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stores == nil {
		stores, closeFn, err := openGoalStores()
		if err != nil {
			return nil, nil, nil, fmt.Errorf("swarm storage failure: %w", err)
		}
		s.stores = stores
		s.closeStores = closeFn
	}
	dryRun, _ := params["dry_run"].(bool)
	mode, _ := params["execution_mode"].(string)
	trimmedMode := strings.ToLower(strings.TrimSpace(mode))
	if dryRun || trimmedMode == "process" {
		return s.stores, nil, nil, nil
	}
	needed := extractSwarmModels(params)
	if s.mgr == nil {
		cfg, mgr, err := initSwarmModelManager(needed)
		if err != nil {
			if trimmedMode == "inproc" {
				return nil, nil, nil, err
			}
			return s.stores, nil, nil, nil
		}
		s.cfg = cfg
		s.mgr = mgr
		for _, m := range needed {
			s.loadedModels[m] = struct{}{}
		}
		return s.stores, s.cfg, s.mgr, nil
	}
	var missing []string
	for _, m := range needed {
		if _, ok := s.loadedModels[m]; !ok {
			missing = append(missing, m)
		}
	}
	if len(missing) > 0 {
		if err := s.mgr.InitializeForModels(missing); err != nil {
			if trimmedMode == "inproc" {
				return nil, nil, nil, fmt.Errorf("initialize models: %w", err)
			}
			return s.stores, nil, nil, nil
		}
		for _, m := range missing {
			s.loadedModels[m] = struct{}{}
		}
	}
	return s.stores, s.cfg, s.mgr, nil
}

func newBuckleySwarmNodeHandler(workDir string, runner func(context.Context, string, map[string]any) (*builtin.Result, error), allowSunset bool) local.NodeHandler {
	return func(ctx context.Context, req local.NodeRequest) (local.NodeResponse, error) {
		targetWorkDir := strings.TrimSpace(req.WorkDir)
		if targetWorkDir == "" {
			targetWorkDir = workDir
		}
		run := runner
		if run == nil {
			run = eusociaSwarmRunner
		}
		compiledParams, err := pkgeusocia.CompileSwarmNode(req.Node, req.ChildNodes, req.ChildRegions, req.ChildEdges, req.Vars, req.NodeOutputs, pkgeusocia.CompileOptions{
			AllowSunset: allowSunset,
			CheckClaims: true,
			WorkDir:     targetWorkDir,
			Params:      req.Vars,
		})
		if err != nil {
			return local.NodeResponse{}, fmt.Errorf("compile swarm node: %w", err)
		}
		params, err := validateSwarmEnvelope(compiledParams)
		if err != nil {
			return local.NodeResponse{}, err
		}
		if curNS, _ := params["scratch_namespace"].(string); strings.TrimSpace(curNS) == "" && strings.TrimSpace(req.RunID) != "" {
			params["scratch_namespace"] = strings.TrimSpace(req.RunID)
		}
		res, err := run(ctx, targetWorkDir, params)
		if err != nil {
			return local.NodeResponse{}, fmt.Errorf("run swarm: %w", err)
		}
		if res == nil {
			return local.NodeResponse{}, fmt.Errorf("run swarm: empty result")
		}

		data := res.Data
		if data == nil {
			data = map[string]any{}
		}

		summary := eusSwarmString(data, "summary")
		if summary == "" {
			summary = eusSwarmString(res.DisplayData, "summary")
		}
		if summary == "" && !res.Success {
			summary = res.Error
		}

		workersRaw, workersPresent := data["workers"]
		workerList, decoded := eusSwarmJSONAny(workersRaw)
		evidenceRefs := eusSwarmEvidenceRefs(data)
		if len(evidenceRefs) == 0 {
			evidenceRefs = eusSwarmWorkerFieldRefsDecoded(workerList, "evidence_refs", "evidence")
		}

		artifactStr := eusSwarmString(data, "artifact", "artifact_ref", "artifact_path", "artifactRef", "artifactPath")
		artifactVal := eusocia.Value{Kind: eusocia.ValueString, String: artifactStr}
		if artifactStr != "" {
			artifactVal = eusocia.Value{Kind: eusocia.ValueArtifactRef, ArtifactRef: artifactStr}
		}

		workersVal := eusocia.Value{Kind: eusocia.ValueList, List: []eusocia.Value{}}
		if workersPresent && workersRaw != nil {
			if decoded {
				workersVal = eusSwarmDecodedValue(workerList, workersRaw)
			} else {
				workersVal = eusSwarmAnyToValue(workersRaw)
			}
		}

		changedVal := eusocia.Value{Kind: eusocia.ValueList, List: []eusocia.Value{}}
		if changedRaw, present := data["changed_files"]; present && changedRaw != nil {
			changedVal = eusSwarmAnyToValue(changedRaw)
		} else if changedRefs := eusSwarmWorkerFieldRefsDecoded(workerList, "changed_files", "partial_files"); len(changedRefs) > 0 {
			list := make([]eusocia.Value, 0, len(changedRefs))
			for _, ref := range changedRefs {
				list = append(list, eusocia.Value{Kind: eusocia.ValueString, String: ref})
			}
			changedVal = eusocia.Value{Kind: eusocia.ValueList, List: list}
		}

		status := "ok"
		if !res.Success {
			status = "domain_failed"
		}

		outputs := map[string]eusocia.Value{
			"ok":            {Kind: eusocia.ValueBool, Bool: res.Success},
			"summary":       {Kind: eusocia.ValueString, String: summary},
			"workers":       workersVal,
			"changed_files": changedVal,
			"artifact":      artifactVal,
			"evidence":      {Kind: eusocia.ValueString, String: strings.Join(evidenceRefs, ",")},
		}

		resp := local.NodeResponse{
			Status:     status,
			Outputs:    outputs,
			CostMicros: eusSwarmCostMicros(data),
			Evidence:   evidenceRefs,
		}
		if faults := extractSwarmFaults(data["faults"]); len(faults) > 0 {
			faultKind := strings.TrimSpace(faults[0].Kind)
			if faultKind == "" {
				faultKind = "scope_fault"
			}
			faultMsg := strings.TrimSpace(faults[0].Reason)
			if faultMsg == "" {
				faultMsg = summary
			}
			resp.Status = "waiting"
			resp.FaultKind = faultKind
			resp.WaitKind = faultKind
			resp.WaitMessage = faultMsg
			resp.FaultDigest = formatSwarmFaultDigest(faults)
			resp.FaultResources = collectFaultResources(faults)
			outputs["faults"] = eusSwarmAnyToValue(faults)
		}
		return resp, nil
	}
}

func eusSwarmString(data map[string]any, keys ...string) string {
	if data == nil {
		return ""
	}
	for _, key := range keys {
		if s, ok := data[key].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func eusSwarmEvidenceRefs(data map[string]any) []string {
	if data == nil {
		return nil
	}
	for _, key := range []string{"evidence_refs", "evidence", "evidenceRefs"} {
		if raw, present := data[key]; present {
			if refs := eusSwarmStringList(raw); len(refs) > 0 {
				return refs
			}
		}
	}
	return nil
}

func eusSwarmWorkerFieldRefs(workers any, keys ...string) []string {
	decoded, ok := eusSwarmJSONAny(workers)
	if !ok {
		return nil
	}
	return eusSwarmWorkerFieldRefsDecoded(decoded, keys...)
}

func eusSwarmWorkerFieldRefsDecoded(decoded any, keys ...string) []string {
	list, ok := decoded.([]any)
	if !ok {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		for _, key := range keys {
			if raw, present := m[key]; present {
				for _, ref := range eusSwarmStringList(raw) {
					if _, dup := seen[ref]; dup {
						continue
					}
					seen[ref] = struct{}{}
					out = append(out, ref)
				}
			}
		}
	}
	return out
}

func eusSwarmStringList(v any) []string {
	if v == nil {
		return nil
	}
	appendUnique := func(dst []string, seen map[string]struct{}, s string) []string {
		s = strings.TrimSpace(s)
		if s == "" {
			return dst
		}
		if _, dup := seen[s]; dup {
			return dst
		}
		seen[s] = struct{}{}
		return append(dst, s)
	}
	seen := make(map[string]struct{})
	if val, ok := v.(eusocia.Value); ok {
		switch val.Kind {
		case eusocia.ValueList:
			var out []string
			for _, elem := range val.List {
				out = appendUnique(out, seen, eusSwarmValueString(elem))
			}
			return out
		default:
			s := strings.TrimSpace(eusSwarmValueString(val))
			if s == "" {
				return nil
			}
			return []string{s}
		}
	}
	if s, ok := v.(string); ok {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil
		}
		return []string{s}
	}
	if ss, ok := v.([]string); ok {
		var out []string
		for _, elem := range ss {
			out = appendUnique(out, seen, elem)
		}
		return out
	}
	decoded, ok := eusSwarmJSONAny(v)
	if !ok {
		return nil
	}
	switch tv := decoded.(type) {
	case string:
		tv = strings.TrimSpace(tv)
		if tv == "" {
			return nil
		}
		return []string{tv}
	case []any:
		var out []string
		for _, elem := range tv {
			if s, ok := elem.(string); ok {
				out = appendUnique(out, seen, s)
			} else if elem != nil {
				out = appendUnique(out, seen, fmt.Sprint(elem))
			}
		}
		return out
	default:
		return nil
	}
}

func eusSwarmValueString(v eusocia.Value) string {
	switch v.Kind {
	case eusocia.ValueString:
		return v.String
	case eusocia.ValueArtifactRef:
		return v.ArtifactRef
	case eusocia.ValueBool:
		if v.Bool {
			return "true"
		}
		return "false"
	case eusocia.ValueInt:
		return strconv.FormatInt(v.Int, 10)
	default:
		if v.String != "" {
			return v.String
		}
		return v.ArtifactRef
	}
}

func eusSwarmAnyToValue(v any) eusocia.Value {
	if v == nil {
		return eusocia.Value{Kind: eusocia.ValueString, String: ""}
	}
	if val, ok := v.(eusocia.Value); ok {
		return val
	}
	if val, ok := v.(*eusocia.Value); ok && val != nil {
		return *val
	}
	decoded, ok := eusSwarmJSONAny(v)
	if !ok {
		return eusocia.Value{Kind: eusocia.ValueString, String: fmt.Sprint(v)}
	}
	return eusSwarmDecodedValue(decoded, v)
}

func eusSwarmDecodedValue(decoded, v any) eusocia.Value {
	val, err := jsonAnyToEusVal(decoded)
	if err != nil {
		return eusocia.Value{Kind: eusocia.ValueString, String: fmt.Sprint(v)}
	}
	return val
}

func eusSwarmJSONAny(v any) (any, bool) {
	if v == nil {
		return nil, false
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var decoded any
	if err := dec.Decode(&decoded); err != nil {
		return nil, false
	}
	return decoded, true
}

func eusSwarmToFloat64(v any) (float64, bool) {
	switch tv := v.(type) {
	case int:
		return float64(tv), true
	case int64:
		return float64(tv), true
	case int32:
		return float64(tv), true
	case uint64:
		return float64(tv), true
	case uint:
		return float64(tv), true
	case float64:
		return tv, true
	case float32:
		return float64(tv), true
	case json.Number:
		f, err := tv.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(tv), 64)
		return f, err == nil
	}
	return 0, false
}

func eusSwarmAnyMap(v any) (map[string]any, bool) {
	if v == nil {
		return nil, false
	}
	if m, ok := v.(map[string]any); ok {
		return m, true
	}
	encoded, err := json.Marshal(v)
	if err != nil || len(encoded) == 0 || string(encoded) == "null" {
		return nil, false
	}
	var m map[string]any
	if err := json.Unmarshal(encoded, &m); err != nil {
		return nil, false
	}
	return m, true
}

func eusSwarmUSDToMicros(usd float64) int64 {
	if math.IsNaN(usd) || math.IsInf(usd, 0) || usd <= 0 {
		return 0
	}
	return int64(math.Round(usd * 1_000_000))
}

func clampNonNegativeUSD(usd float64) float64 {
	if math.IsNaN(usd) || math.IsInf(usd, 0) || usd < 0 {
		return 0
	}
	return usd
}

// swarmCostFromAny extracts a USD amount and known flag from a cost or
// usage value (map or struct with snake_case JSON tags).
func swarmCostFromAny(v any) (float64, bool) {
	usd, known, _ := swarmCostDetailFromAny(v)
	return usd, known
}

func swarmCostDetailFromAny(v any) (float64, bool, bool) {
	if v == nil {
		return 0, false, false
	}
	if usd, ok := eusSwarmToFloat64(v); ok {
		return clampNonNegativeUSD(usd), false, false
	}
	m, ok := eusSwarmAnyMap(v)
	if !ok {
		return 0, false, false
	}
	known := false
	hasExplicitKnown := false
	for _, key := range []string{"cost_known", "known", "provider_cost_known"} {
		if b, ok := m[key].(bool); ok {
			hasExplicitKnown = true
			if b {
				known = true
			}
		}
	}
	for _, key := range []string{"total_cost_usd", "cost_usd"} {
		if raw, present := m[key]; present {
			if usd, ok := eusSwarmToFloat64(raw); ok {
				return clampNonNegativeUSD(usd), known, hasExplicitKnown
			}
		}
	}
	for _, key := range []string{"total_cost_micros", "cost_micros", "costMicros", "total_cost_micros_usd", "cost_micros_usd"} {
		if raw, present := m[key]; present {
			if micros, ok := eusSwarmToInt64(raw); ok {
				if micros < 0 {
					micros = 0
				}
				return float64(micros) / 1_000_000, known, hasExplicitKnown
			}
		}
	}
	return 0, known, hasExplicitKnown
}

// swarmDataCostUSD extracts the total USD cost from result Data, preferring
// the "cost" summary, then "usage", then top-level USD/micros keys.
func swarmDataCostUSD(data map[string]any) (float64, bool) {
	if data == nil {
		return 0, false
	}
	var fallbackUSD float64
	var fallbackKnown bool
	var fallbackExplicit bool
	found := false
	for _, key := range []string{"cost", "usage"} {
		raw, present := data[key]
		if !present || raw == nil {
			continue
		}
		usd, known, explicit := swarmCostDetailFromAny(raw)
		if known || (!explicit && usd > 0) {
			return usd, known
		}
		if !found {
			fallbackUSD, fallbackKnown, fallbackExplicit, found = usd, known, explicit, true
		}
	}
	if found && fallbackExplicit && !fallbackKnown {
		return fallbackUSD, false
	}
	dataKnown, hasDataKnown := data["cost_known"].(bool)
	for _, key := range []string{"cost_usd", "total_cost_usd"} {
		if raw, present := data[key]; present {
			if usd, ok := eusSwarmToFloat64(raw); ok {
				usd = clampNonNegativeUSD(usd)
				known := hasDataKnown && dataKnown
				if !hasDataKnown && usd > 0 {
					known = true
				}
				return usd, known
			}
		}
	}
	for _, key := range []string{"cost_micros", "total_cost_micros", "costMicros"} {
		if raw, present := data[key]; present {
			if micros, ok := eusSwarmToInt64(raw); ok {
				if micros < 0 {
					micros = 0
				}
				known := hasDataKnown && dataKnown
				if !hasDataKnown && micros > 0 {
					known = true
				}
				return float64(micros) / 1_000_000, known
			}
		}
	}
	if found {
		return fallbackUSD, fallbackKnown
	}
	return 0, false
}

func extractSwarmFaults(raw any) []builtin.SwarmFaultDigest {
	if raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []builtin.SwarmFaultDigest:
		if len(v) == 0 {
			return nil
		}
		return append([]builtin.SwarmFaultDigest(nil), v...)
	case *[]builtin.SwarmFaultDigest:
		if v == nil || len(*v) == 0 {
			return nil
		}
		return append([]builtin.SwarmFaultDigest(nil), (*v)...)
	}
	encoded, err := json.Marshal(raw)
	if err != nil || len(encoded) == 0 || string(encoded) == "null" {
		return nil
	}
	var out []builtin.SwarmFaultDigest
	if err := json.Unmarshal(encoded, &out); err != nil || len(out) == 0 {
		return nil
	}
	return out
}

func collectFaultResources(faults []builtin.SwarmFaultDigest) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, f := range faults {
		for _, res := range f.RequestedResources {
			trimmed := strings.TrimSpace(res)
			if trimmed == "" {
				continue
			}
			if _, dup := seen[trimmed]; dup {
				continue
			}
			seen[trimmed] = struct{}{}
			out = append(out, trimmed)
		}
	}
	return out
}

func formatSwarmFaultDigest(faults []builtin.SwarmFaultDigest) string {
	var b strings.Builder
	for i, f := range faults {
		if i > 0 {
			b.WriteByte('\n')
		}
		kind := strings.TrimSpace(f.Kind)
		if kind == "" {
			kind = "scope_fault"
		}
		fmt.Fprintf(&b, "worker=%s kind=%s reason=%s", strings.TrimSpace(f.WorkerID), kind, strings.TrimSpace(f.Reason))
		if len(f.RequestedResources) > 0 {
			fmt.Fprintf(&b, " requested=[%s]", strings.Join(f.RequestedResources, ", "))
		}
		if len(f.PausedDependents) > 0 {
			fmt.Fprintf(&b, " paused_dependents=[%s]", strings.Join(f.PausedDependents, ", "))
		}
		if b.Len() >= 1200 {
			break
		}
	}
	s := b.String()
	if len(s) > 1200 {
		return s[:1197] + "..."
	}
	return s
}

func swarmUsageCostMicros(v any) int64 {
	usd, _ := swarmCostFromAny(v)
	return eusSwarmUSDToMicros(usd)
}

func eusSwarmCostMicros(data map[string]any) int64 {
	usd, _ := swarmDataCostUSD(data)
	return eusSwarmUSDToMicros(usd)
}

func eusSwarmToInt64(v any) (int64, bool) {
	switch tv := v.(type) {
	case int:
		return int64(tv), true
	case int64:
		return tv, true
	case int32:
		return int64(tv), true
	case float64:
		return int64(tv), true
	case float32:
		return int64(tv), true
	case json.Number:
		if n, err := tv.Int64(); err == nil {
			return n, true
		}
		if f, err := tv.Float64(); err == nil {
			return int64(f), true
		}
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(tv), 10, 64); err == nil {
			return n, true
		}
		if f, err := strconv.ParseFloat(strings.TrimSpace(tv), 64); err == nil {
			return int64(f), true
		}
	}
	return 0, false
}

func evalNodeAttrExpr(expr eusocia.Expr, req local.NodeRequest) eusocia.Value {
	switch expr.Kind {
	case "lit", "literal":
		if expr.Literal != nil {
			return *expr.Literal
		}
	case "var", "ident":
		if v, ok := req.Vars[expr.Ident]; ok {
			return v
		}
	case "port":
		if ports, ok := req.NodeOutputs[expr.Ident]; ok {
			if v, ok := ports[expr.Port]; ok {
				return v
			}
		}
	case "list":
		out := make([]eusocia.Value, 0, len(expr.List))
		for _, elem := range expr.List {
			out = append(out, evalNodeAttrExpr(elem, req))
		}
		return eusocia.Value{Kind: eusocia.ValueList, List: out}
	case "record", "map":
		out := make(map[string]eusocia.Value, len(expr.Record))
		for k, elem := range expr.Record {
			out[k] = evalNodeAttrExpr(elem, req)
		}
		return eusocia.Value{Kind: eusocia.ValueMap, Map: out}
	}
	if expr.Literal != nil {
		return *expr.Literal
	}
	return eusocia.Value{}
}

func nodeResolvedAttrs(req local.NodeRequest) map[string]eusocia.Value {
	out := make(map[string]eusocia.Value)
	if req.Node == nil {
		return out
	}
	for _, attr := range req.Node.Config {
		out[attr.Name] = evalNodeAttrExpr(attr.Value, req)
	}
	for _, in := range req.Node.Inputs {
		out[in.Port] = evalNodeAttrExpr(in.Value, req)
	}
	return out
}

func newBuckleyCanopyPlanNodeHandler(workDir string) local.NodeHandler {
	return func(_ context.Context, req local.NodeRequest) (local.NodeResponse, error) {
		targetWorkDir := strings.TrimSpace(req.WorkDir)
		if targetWorkDir == "" {
			targetWorkDir = workDir
		}
		attrs := nodeResolvedAttrs(req)
		var targets []string
		for _, key := range []string{"path", "targets", "entities"} {
			if raw, ok := attrs[key]; ok {
				targets = append(targets, eusSwarmStringList(raw)...)
			}
		}
		mode := strings.ToLower(strings.TrimSpace(eusSwarmValueString(attrs["mode"])))
		goal := strings.TrimSpace(eusSwarmValueString(attrs["goal"]))
		if goal == "" {
			goal = strings.TrimSpace(eusSwarmValueString(attrs["description"]))
		}
		if goal == "" && req.Node != nil {
			goal = strings.TrimSpace(req.Node.Label)
		}
		if goal == "" {
			goal = "plan"
		}

		var plan overlay.SwarmPlan
		var err error
		if mode == "decl" || mode == "entity" {
			plan, err = overlay.PlanEntitySlices(targetWorkDir, goal, targets, overlay.PlanOptions{})
		} else {
			plan, err = overlay.PlanSwarmDAG(targetWorkDir, goal, targets, overlay.PlanOptions{})
		}
		if err != nil {
			return local.NodeResponse{}, fmt.Errorf("canopy.plan: %w", err)
		}

		rawWorkers := make([]any, 0, len(plan.Workers))
		for _, pw := range plan.Workers {
			w := map[string]any{
				"id":           pw.ID,
				"resources":    pw.Resources,
				"initial_task": pw.InitialTask,
				"hydrate":      pw.Hydrate,
			}
			if len(pw.DependsOn) > 0 {
				w["depends_on"] = pw.DependsOn
			}
			if pw.VerificationCommand != "" {
				w["verification_command"] = pw.VerificationCommand
			}
			rawWorkers = append(rawWorkers, w)
		}

		claimDiags := pkgeusocia.CheckClaims(rawWorkers)
		if eusocia.HasErrors(claimDiags) {
			var msgs []string
			for _, d := range claimDiags {
				if d.Severity == eusocia.SeverityError {
					msgs = append(msgs, d.Format())
				}
			}
			return local.NodeResponse{
				Status: "domain_failed",
				Outputs: map[string]eusocia.Value{
					"ok":      {Kind: eusocia.ValueBool, Bool: false},
					"summary": {Kind: eusocia.ValueString, String: strings.Join(msgs, "; ")},
					"workers": eusSwarmAnyToValue(rawWorkers),
				},
			}, nil
		}

		summary := fmt.Sprintf("planned %d workers across %d waves", len(plan.Workers), len(plan.Waves))
		return local.NodeResponse{
			Status: "ok",
			Outputs: map[string]eusocia.Value{
				"ok":      {Kind: eusocia.ValueBool, Bool: true},
				"summary": {Kind: eusocia.ValueString, String: summary},
				"workers": eusSwarmAnyToValue(rawWorkers),
				"plan":    eusSwarmAnyToValue(plan),
			},
		}, nil
	}
}

func newBuckleyFWExecNodeHandler(workDir string) local.NodeHandler {
	return func(ctx context.Context, req local.NodeRequest) (local.NodeResponse, error) {
		targetWorkDir := strings.TrimSpace(req.WorkDir)
		if targetWorkDir == "" {
			targetWorkDir = workDir
		}
		attrs := nodeResolvedAttrs(req)
		if wd := strings.TrimSpace(eusSwarmValueString(attrs["working_dir"])); wd != "" {
			if filepath.IsAbs(wd) {
				targetWorkDir = wd
			} else {
				targetWorkDir = filepath.Join(targetWorkDir, wd)
			}
		}

		argv := eusSwarmStringList(attrs["argv"])
		command := strings.TrimSpace(eusSwarmValueString(attrs["command"]))
		if len(argv) == 0 && command == "" {
			return local.NodeResponse{}, fmt.Errorf("fw.exec requires non-empty argv or command")
		}

		var cmd *exec.Cmd
		if len(argv) > 0 {
			cmd = exec.CommandContext(ctx, argv[0], argv[1:]...)
		} else {
			cmd = exec.CommandContext(ctx, "sh", "-c", command)
		}
		cmd.Dir = targetWorkDir
		env := append([]string(nil), req.Env...)
		if envAttr, ok := attrs["env"]; ok && envAttr.Kind == eusocia.ValueMap {
			for k, v := range envAttr.Map {
				env = append(env, k+"="+eusSwarmValueString(v))
			}
		}
		if len(env) > 0 {
			cmd.Env = env
		}

		outBytes, err := cmd.CombinedOutput()
		summary := strings.TrimSpace(string(outBytes))
		if len(summary) > 4000 {
			summary = summary[:4000] + "\n... (truncated)"
		}
		exitCode := int64(0)
		status := "ok"
		okBool := true
		if err != nil {
			status = "domain_failed"
			okBool = false
			exitCode = 1
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				exitCode = int64(exitErr.ExitCode())
			} else {
				if summary == "" {
					summary = err.Error()
				}
			}
		}
		return local.NodeResponse{
			Status: status,
			Outputs: map[string]eusocia.Value{
				"ok":        {Kind: eusocia.ValueBool, Bool: okBool},
				"summary":   {Kind: eusocia.ValueString, String: summary},
				"exit_code": {Kind: eusocia.ValueInt, Int: exitCode},
			},
		}, nil
	}
}
