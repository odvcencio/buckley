package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/target/local"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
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

		evidenceRefs := eusSwarmEvidenceRefs(data)
		if len(evidenceRefs) == 0 {
			evidenceRefs = eusSwarmWorkerFieldRefs(data["workers"], "evidence_refs", "evidence")
		}

		artifactStr := eusSwarmString(data, "artifact", "artifact_ref", "artifact_path", "artifactRef", "artifactPath")
		artifactVal := eusocia.Value{Kind: eusocia.ValueString, String: artifactStr}
		if artifactStr != "" {
			artifactVal = eusocia.Value{Kind: eusocia.ValueArtifactRef, ArtifactRef: artifactStr}
		}

		workersVal := eusocia.Value{Kind: eusocia.ValueList, List: []eusocia.Value{}}
		if workersRaw, present := data["workers"]; present && workersRaw != nil {
			workersVal = eusSwarmAnyToValue(workersRaw)
		}

		changedVal := eusocia.Value{Kind: eusocia.ValueList, List: []eusocia.Value{}}
		if changedRaw, present := data["changed_files"]; present && changedRaw != nil {
			changedVal = eusSwarmAnyToValue(changedRaw)
		} else if changedRefs := eusSwarmWorkerFieldRefs(data["workers"], "changed_files", "partial_files"); len(changedRefs) > 0 {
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

		return local.NodeResponse{
			Status:     status,
			Outputs:    outputs,
			CostMicros: eusSwarmCostMicros(data),
			Evidence:   evidenceRefs,
		}, nil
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
	list, ok := decoded.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		for _, key := range keys {
			if raw, present := m[key]; present {
				out = append(out, eusSwarmStringList(raw)...)
			}
		}
	}
	return out
}

func eusSwarmStringList(v any) []string {
	if v == nil {
		return nil
	}
	if val, ok := v.(eusocia.Value); ok {
		switch val.Kind {
		case eusocia.ValueList:
			out := make([]string, 0, len(val.List))
			for _, elem := range val.List {
				out = append(out, eusSwarmValueString(elem))
			}
			return out
		default:
			s := eusSwarmValueString(val)
			if s == "" {
				return nil
			}
			return []string{s}
		}
	}
	if s, ok := v.(string); ok {
		if s == "" {
			return nil
		}
		return []string{s}
	}
	decoded, ok := eusSwarmJSONAny(v)
	if !ok {
		return nil
	}
	switch tv := decoded.(type) {
	case string:
		if tv == "" {
			return nil
		}
		return []string{tv}
	case []any:
		out := make([]string, 0, len(tv))
		for _, elem := range tv {
			if s, ok := elem.(string); ok {
				out = append(out, s)
			} else if elem != nil {
				out = append(out, fmt.Sprint(elem))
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
	return int64(math.Round(usd * 1_000_000))
}

// swarmCostFromAny extracts a USD amount and known flag from a cost or
// usage value (map or struct with snake_case JSON tags).
func swarmCostFromAny(v any) (float64, bool) {
	if v == nil {
		return 0, false
	}
	if usd, ok := eusSwarmToFloat64(v); ok {
		return usd, false
	}
	m, ok := eusSwarmAnyMap(v)
	if !ok {
		return 0, false
	}
	known := false
	for _, key := range []string{"cost_known", "known", "provider_cost_known"} {
		if b, ok := m[key].(bool); ok && b {
			known = true
		}
	}
	for _, key := range []string{"total_cost_usd", "cost_usd"} {
		if raw, present := m[key]; present {
			if usd, ok := eusSwarmToFloat64(raw); ok {
				return usd, known
			}
		}
	}
	for _, key := range []string{"total_cost_micros", "cost_micros", "costMicros", "total_cost_micros_usd", "cost_micros_usd"} {
		if raw, present := m[key]; present {
			if micros, ok := eusSwarmToInt64(raw); ok {
				return float64(micros) / 1_000_000, known
			}
		}
	}
	return 0, known
}

// swarmDataCostUSD extracts the total USD cost from result Data, preferring
// the "cost" summary, then "usage", then top-level USD/micros keys.
func swarmDataCostUSD(data map[string]any) (float64, bool) {
	if data == nil {
		return 0, false
	}
	var fallbackUSD float64
	var fallbackKnown bool
	found := false
	for _, key := range []string{"cost", "usage"} {
		raw, present := data[key]
		if !present || raw == nil {
			continue
		}
		usd, known := swarmCostFromAny(raw)
		if known || usd > 0 {
			return usd, known
		}
		if !found {
			fallbackUSD, fallbackKnown, found = usd, known, true
		}
	}
	dataKnown, hasDataKnown := data["cost_known"].(bool)
	for _, key := range []string{"cost_usd", "total_cost_usd"} {
		if raw, present := data[key]; present {
			if usd, ok := eusSwarmToFloat64(raw); ok {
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
