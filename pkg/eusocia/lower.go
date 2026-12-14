package eusocia

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/compile"
)

// LowerOptions configures compilation and lowering from Eusocia (.eus) to Buckley JSON.
type LowerOptions struct {
	AllowSunset bool
	CheckClaims bool
	WorkDir     string
}

// LowerResult holds the lowered Buckley swarm JSON, compiled IR, and diagnostics.
type LowerResult struct {
	JSON        []byte
	IR          *eusocia.IR
	Diagnostics []eusocia.Diagnostic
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

// LowerEUSToJSON compiles Eusocia source under BuckleyDialect and lowers it to
// Buckley's canonical swarm JSON request format.
func LowerEUSToJSON(filename string, src []byte, opts LowerOptions) (LowerResult, error) {
	if strings.TrimSpace(filename) == "" {
		filename = "swarm.eus"
	}
	ir, diags, err := compile.Source(filename, src, compile.Options{
		Dialects:    []eusocia.Dialect{BuckleyDialect()},
		AllowSunset: opts.AllowSunset,
	})
	res := LowerResult{
		IR:          ir,
		Diagnostics: diags,
	}
	if err != nil {
		return res, fmt.Errorf("lower eus to json: %w", err)
	}
	if eusocia.HasErrors(diags) {
		return res, fmt.Errorf("lower eus to json: %s", formatDiagnosticsSummary(diags))
	}
	if ir == nil {
		return res, fmt.Errorf("lower eus to json: compiler returned nil IR")
	}

	swarmObj, workers, err := extractSwarmAndWorkers(ir)
	if err != nil {
		return res, fmt.Errorf("lower eus to json: %w", err)
	}

	if _, hasAction := swarmObj["action"]; !hasAction {
		swarmObj["action"] = "swarm"
	}
	if _, hasWorkers := swarmObj["workers"]; !hasWorkers {
		swarmObj["workers"] = workers
	} else if len(workers) > 0 {
		swarmObj["workers"] = workers
	}

	outBytes, err := json.MarshalIndent(swarmObj, "", "  ")
	if err != nil {
		return res, fmt.Errorf("lower eus to json: marshal: %w", err)
	}
	res.JSON = outBytes

	if opts.CheckClaims {
		claimDiags := CheckClaims(outBytes)
		res.Diagnostics = append(res.Diagnostics, claimDiags...)
		if eusocia.HasErrors(claimDiags) {
			return res, fmt.Errorf("lower eus to json: %s", formatDiagnosticsSummary(claimDiags))
		}
	}

	return res, nil
}

func extractSwarmAndWorkers(ir *eusocia.IR) (map[string]any, []any, error) {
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
		if r.Label != "" || len(r.Config) > 0 {
			for _, a := range r.Config {
				_ = a
			}
		}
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
				m, err := lowerConfigAndControls(n.Config, n.Controls, true)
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
		return nil, nil, err
	}

	swarmObj, err := lowerConfigAndControls(swarmConfig, swarmControls, false)
	if err != nil {
		return nil, nil, err
	}

	// Merge after edges (`EdgeRequiresSuccess`) into depends_on.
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
	return swarmObj, workersOut, nil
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

func lowerConfigAndControls(attrs []eusocia.Attribute, controls eusocia.Controls, isWorker bool) (map[string]any, error) {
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
		val, err := exprToJSONValue(attr.Value, attr.Name)
		if err != nil {
			return nil, fmt.Errorf("attribute %q: %w", attr.Name, err)
		}
		switch attr.Name {
		case "timeout":
			aliasTimeout = durationToSeconds(attr.Value, val)
			hasAliasTimeout = true
		case "retry":
			aliasRetry = val
			hasAliasRetry = true
		case "budget":
			aliasBudget = moneyToUSD(attr.Value, val)
			hasAliasBudget = true
		case "concurrency":
			if !isWorker {
				aliasConcurrency = val
				hasAliasConcurrency = true
			}
		case "after", "description":
			// Represented via IR edges or metadata, not raw Buckley JSON fields.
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

func durationToSeconds(expr eusocia.Expr, fallback any) any {
	if expr.Kind == eusocia.ExprLiteral && expr.Literal != nil && expr.Literal.Kind == eusocia.ValueDuration {
		return durationSecondsValue(expr.Literal.Duration)
	}
	return fallback
}

func moneyToUSD(expr eusocia.Expr, fallback any) any {
	if expr.Kind == eusocia.ExprLiteral && expr.Literal != nil && expr.Literal.Kind == eusocia.ValueMoney {
		return float64(expr.Literal.Money.Micros) / 1_000_000.0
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

func exprToJSONValue(e eusocia.Expr, attrName string) (any, error) {
	switch e.Kind {
	case eusocia.ExprLiteral:
		if e.Literal == nil {
			return nil, nil
		}
		return valueToJSON(*e.Literal, attrName)
	case eusocia.ExprIdent:
		return e.Ident, nil
	case eusocia.ExprList:
		out := make([]any, 0, len(e.List))
		for _, el := range e.List {
			v, err := exprToJSONValue(el, "")
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case eusocia.ExprRecord:
		out := make(map[string]any, len(e.Record))
		for k, rv := range e.Record {
			v, err := exprToJSONValue(rv, k)
			if err != nil {
				return nil, err
			}
			out[k] = v
		}
		return out, nil
	case eusocia.ExprBinary:
		if e.Op == "-" && e.Left != nil && e.Right == nil {
			inner, err := exprToJSONValue(*e.Left, attrName)
			if err != nil {
				return nil, err
			}
			switch n := inner.(type) {
			case int64:
				return -n, nil
			case json.Number:
				return json.Number("-" + n.String()), nil
			case float64:
				return -n, nil
			}
		}
		return nil, fmt.Errorf("unsupported binary expression %q in Buckley swarm config", e.Op)
	default:
		return nil, fmt.Errorf("unsupported expression kind %q in Buckley swarm config", e.Kind)
	}
}

func valueToJSON(v eusocia.Value, attrName string) (any, error) {
	switch v.Kind {
	case eusocia.ValueNull, "":
		return nil, nil
	case eusocia.ValueBool:
		return v.Bool, nil
	case eusocia.ValueInt:
		return v.Int, nil
	case eusocia.ValueDecimal:
		return json.Number(v.Decimal), nil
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
			jv, err := valueToJSON(el, "")
			if err != nil {
				return nil, err
			}
			out = append(out, jv)
		}
		return out, nil
	case eusocia.ValueMap:
		out := make(map[string]any, len(v.Map))
		for k, mv := range v.Map {
			jv, err := valueToJSON(mv, k)
			if err != nil {
				return nil, err
			}
			out[k] = jv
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
