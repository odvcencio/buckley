package eusocia

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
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
	Params      map[string]any
	IR          *eusocia.IR
	Diagnostics []eusocia.Diagnostic
	HasSwarm    bool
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

func compileEUSInternal(filename string, src []byte, opts CompileOptions) (CompileResult, []map[string]any, error) {
	filename = defaultEUSFilename(filename)
	ir, diags, err := compile.Source(filename, src, compile.Options{
		Dialects:    []eusocia.Dialect{BuckleyDialect()},
		AllowSunset: opts.AllowSunset,
		Params:      opts.Params,
	})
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

	paramEnv := buildParamEnv(ir, opts.Params)
	swarmObj, workers, foundSwarm, err := extractSwarmAndWorkers(ir, paramEnv)
	if err != nil {
		return res, nil, fmt.Errorf("compile eus: %w", err)
	}

	_, hasExplicitWorkers := swarmObj["workers"]
	res.HasSwarm = foundSwarm || hasExplicitWorkers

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

func extractSwarmAndWorkers(ir *eusocia.IR, paramEnv map[string]eusocia.Value) (map[string]any, []any, bool, error) {
	var swarmConfig []eusocia.Attribute
	var swarmControls eusocia.Controls
	var foundSwarm bool

	type collectedWorker struct {
		node   eusocia.Node
		fields map[string]any
		id     string
	}
	var workerList []*collectedWorker
	nodeIDToWorker := make(map[string]*collectedWorker)
	var allEdges []eusocia.Edge

	var walkRegion func(r *eusocia.Region) error
	walkRegion = func(r *eusocia.Region) error {
		allEdges = append(allEdges, r.Edges...)
		for _, n := range r.Nodes {
			switch n.Kind.Name {
			case "swarm":
				if !foundSwarm {
					foundSwarm = true
					swarmConfig = n.Config
					swarmControls = n.Controls
				}
			case "worker":
				m, err := compileConfigAndControls(n.Config, n.Controls, true, paramEnv)
				if err != nil {
					return err
				}
				id, _ := m["id"].(string)
				if id == "" && n.Label != "" {
					id = n.Label
					m["id"] = id
				}
				cw := &collectedWorker{
					node:   n,
					fields: m,
					id:     id,
				}
				workerList = append(workerList, cw)
				nodeIDToWorker[n.ID] = cw
			}
		}
		for i := range r.Children {
			ch := &r.Children[i]
			if !foundSwarm && len(ch.Config) > 0 && ch.Kind == eusocia.RegionGraph {
				foundSwarm = true
				swarmConfig = ch.Config
				swarmControls = ch.Controls
			}
			if err := walkRegion(ch); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walkRegion(&ir.Root); err != nil {
		return nil, nil, false, err
	}

	swarmObj, err := compileConfigAndControls(swarmConfig, swarmControls, false, paramEnv)
	if err != nil {
		return nil, nil, foundSwarm, err
	}

	// Merge `after` edges (`EdgeRequiresSuccess`) into `depends_on`.
	for _, e := range allEdges {
		if e.Kind != eusocia.EdgeRequiresSuccess {
			continue
		}
		fromW, okFrom := nodeIDToWorker[e.From.Node]
		toW, okTo := nodeIDToWorker[e.To.Node]
		if !okFrom || !okTo || fromW.id == "" {
			continue
		}
		appendDep(toW.fields, fromW.id)
	}

	workersOut := make([]any, 0, len(workerList))
	for _, cw := range workerList {
		workersOut = append(workersOut, cw.fields)
	}
	return swarmObj, workersOut, foundSwarm, nil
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

func compileConfigAndControls(attrs []eusocia.Attribute, controls eusocia.Controls, isWorker bool, paramEnv map[string]eusocia.Value) (map[string]any, error) {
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
		val, err := exprToGoValue(attr.Value, attr.Name, paramEnv)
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

	return out, nil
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

func exprToGoValue(e eusocia.Expr, attrName string, paramEnv map[string]eusocia.Value) (any, error) {
	switch e.Kind {
	case eusocia.ExprLiteral:
		if e.Literal == nil {
			return nil, nil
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
			v, err := exprToGoValue(el, "", paramEnv)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case eusocia.ExprRecord:
		out := make(map[string]any, len(e.Record))
		for k, rv := range e.Record {
			v, err := exprToGoValue(rv, k, paramEnv)
			if err != nil {
				return nil, err
			}
			out[k] = v
		}
		return out, nil
	case eusocia.ExprBinary:
		if e.Op == "-" && e.Left != nil && e.Right == nil {
			inner, err := exprToGoValue(*e.Left, attrName, paramEnv)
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

func formatDiagnosticsSummary(diags []eusocia.Diagnostic) string {
	parts := make([]string, 0, len(diags))
	for _, d := range diags {
		if d.Code != "" {
			parts = append(parts, fmt.Sprintf("[%s] %s", d.Code, d.Message))
		} else {
			parts = append(parts, d.Message)
		}
	}
	return strings.Join(parts, "; ")
}
