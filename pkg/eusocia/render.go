package eusocia

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/odvcencio/eusocia/compile"
	"m31labs.dev/buckley/pkg/overlay"
)

var eusKeywords = map[string]bool{
	"use":       true,
	"target":    true,
	"param":     true,
	"let":       true,
	"defaults":  true,
	"template":  true,
	"fn":        true,
	"for":       true,
	"in":        true,
	"after":     true,
	"retry":     true,
	"backoff":   true,
	"fallback":  true,
	"loop":      true,
	"until":     true,
	"as":        true,
	"true":      true,
	"false":     true,
	"null":      true,
	"lifecycle": true,
	"telemetry": true,
	"retention": true,
	"cache":     true,
	"pipeline":  true,
	"swarm":     true,
	"worker":    true,
}

var swarmAttrPreferredOrder = []string{
	"swarm_id",
	"profile",
	"model",
	"fallback_model",
	"effort",
	"isolation",
	"execution_mode",
	"strategy",
	"tournament_n",
	"tournament_models",
	"verify_mode",
	"on_scope_fault",
	"context_fold_tool_calls",
	"turn_window",
	"overlay",
	"hydrate",
	"max_concurrency",
	"min_concurrency",
	"max_verify_concurrency",
	"elastic",
	"min_free_mem_mb",
	"timeout_seconds",
	"verify_timeout_seconds",
	"economy",
	"promote_incremental",
	"auto_continue_partials",
	"max_continuations",
	"verification_command",
	"verification_wrapper",
}

var workerAttrPreferredOrder = []string{
	"id",
	"depends_on",
	"profile",
	"role",
	"model",
	"fallback_model",
	"effort",
	"isolation",
	"strategy",
	"tournament_n",
	"tournament_models",
	"verify_mode",
	"on_scope_fault",
	"context_fold_tool_calls",
	"turn_window",
	"resources",
	"verification_command",
	"hydrate",
}

func isValidEUSIdent(s string) bool {
	if s == "" || eusKeywords[s] {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
				return false
			}
		} else if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

// RenderPlanEUS renders a Canopy-planned SwarmPlan into canonically formatted
// Eusocia (.eus) source.
func RenderPlanEUS(plan overlay.SwarmPlan) ([]byte, error) {
	var b strings.Builder
	b.WriteString("swarm \"plan\" {\n")

	if m := strings.TrimSpace(plan.Model); m != "" {
		if err := writeEUSAttr(&b, 1, "model", m); err != nil {
			return nil, err
		}
	}
	if eff := strings.TrimSpace(plan.Effort); eff != "" {
		if err := writeEUSAttr(&b, 1, "effort", eff); err != nil {
			return nil, err
		}
	}
	if prof := strings.TrimSpace(plan.Profile); prof != "" {
		if err := writeEUSAttr(&b, 1, "profile", prof); err != nil {
			return nil, err
		}
	}
	if iso := strings.TrimSpace(plan.Isolation); iso != "" {
		if err := writeEUSAttr(&b, 1, "isolation", iso); err != nil {
			return nil, err
		}
	}
	if em := strings.TrimSpace(plan.ExecutionMode); em != "" {
		if err := writeEUSAttr(&b, 1, "execution_mode", em); err != nil {
			return nil, err
		}
	}
	if vm := strings.TrimSpace(plan.VerifyMode); vm != "" {
		if err := writeEUSAttr(&b, 1, "verify_mode", vm); err != nil {
			return nil, err
		}
	}
	if plan.MaxConcurrency > 0 {
		if err := writeEUSAttr(&b, 1, "max_concurrency", plan.MaxConcurrency); err != nil {
			return nil, err
		}
	}
	if plan.MinConcurrency > 0 {
		if err := writeEUSAttr(&b, 1, "min_concurrency", plan.MinConcurrency); err != nil {
			return nil, err
		}
	}
	if plan.MaxVerifyConcurrency > 0 {
		if err := writeEUSAttr(&b, 1, "max_verify_concurrency", plan.MaxVerifyConcurrency); err != nil {
			return nil, err
		}
	}
	if plan.Elastic {
		if err := writeEUSAttr(&b, 1, "elastic", true); err != nil {
			return nil, err
		}
	}
	if plan.MinFreeMemMB > 0 {
		if err := writeEUSAttr(&b, 1, "min_free_mem_mb", plan.MinFreeMemMB); err != nil {
			return nil, err
		}
	}
	if plan.PromoteIncremental {
		if err := writeEUSAttr(&b, 1, "promote_incremental", true); err != nil {
			return nil, err
		}
	}
	if plan.VerifyTimeoutSeconds > 0 {
		if err := writeEUSAttr(&b, 1, "verify_timeout_seconds", plan.VerifyTimeoutSeconds); err != nil {
			return nil, err
		}
	}
	if err := writeEUSAttr(&b, 1, "overlay", plan.Overlay); err != nil {
		return nil, err
	}
	if err := writeEUSAttr(&b, 1, "hydrate", plan.Hydrate); err != nil {
		return nil, err
	}

	knownIDs := make(map[string]bool, len(plan.Workers))
	for _, w := range plan.Workers {
		if id := strings.TrimSpace(w.ID); id != "" {
			knownIDs[id] = true
		}
	}

	if len(plan.Workers) == 0 {
		if err := writeEUSAttr(&b, 1, "workers", []any{}); err != nil {
			return nil, err
		}
	} else {
		for _, w := range plan.Workers {
			workerMap := map[string]any{
				"resources":    w.Resources,
				"hydrate":      w.Hydrate,
				"initial_task": w.InitialTask,
			}
			if id := strings.TrimSpace(w.ID); id != "" {
				workerMap["id"] = id
			}
			if len(w.DependsOn) > 0 {
				workerMap["depends_on"] = w.DependsOn
			}
			if vc := strings.TrimSpace(w.VerificationCommand); vc != "" {
				workerMap["verification_command"] = vc
			}
			if w.MaxToolCalls > 0 {
				workerMap["max_tool_calls"] = w.MaxToolCalls
			}
			if strategy := strings.TrimSpace(w.Strategy); strategy != "" {
				workerMap["strategy"] = strategy
			}
			if w.TournamentN != 0 {
				workerMap["tournament_n"] = w.TournamentN
			}
			b.WriteByte('\n')
			if err := writeEUSWorkerMap(&b, 1, workerMap, knownIDs); err != nil {
				return nil, err
			}
		}
	}

	b.WriteString("}\n")
	formatted, err := compile.Format([]byte(b.String()))
	if err != nil {
		return nil, fmt.Errorf("render plan eus: format: %w", err)
	}
	return formatted, nil
}

// RenderSwarmEUS renders a Buckley swarm parameter map into canonically
// formatted Eusocia (.eus) source while preserving explicit field presence.
func RenderSwarmEUS(name string, params map[string]any) ([]byte, error) {
	var b strings.Builder
	name = strings.TrimSpace(name)
	if name != "" {
		b.WriteString("swarm ")
		b.WriteString(strconv.Quote(name))
		b.WriteString(" {\n")
	} else {
		b.WriteString("swarm {\n")
	}

	if err := validateMinConcurrencyElastic(params); err != nil {
		return nil, fmt.Errorf("render swarm eus: %w", err)
	}

	workerMaps, hasWorkersKey, err := extractWorkerMaps(params["workers"])
	if err != nil {
		return nil, fmt.Errorf("render swarm eus: %w", err)
	}
	_, workersPresent := params["workers"]

	knownIDs := make(map[string]bool, len(workerMaps))
	labelCounts := make(map[string]int, len(workerMaps))
	hasLabelCollision := false
	for _, wm := range workerMaps {
		label := ""
		if id, ok := wm["id"].(string); ok && id != "" {
			label = id
			knownIDs[id] = true
		}
		labelCounts[label]++
		if labelCounts[label] > 1 {
			hasLabelCollision = true
		}
	}

	topKeys := orderedKeys(params, swarmAttrPreferredOrder, nil)
	for _, k := range topKeys {
		if strings.HasPrefix(k, "_") {
			continue
		}
		if k == "workers" {
			if hasWorkersKey && len(workerMaps) > 0 && !hasLabelCollision {
				continue
			}
			// Preserve explicit workers = [] or workers = null, or fall back when multiple anonymous/duplicate labels exist.
		}
		if k == "action" {
			if act, ok := params[k].(string); ok && act == "swarm" {
				continue
			}
		}
		if err := writeEUSAttr(&b, 1, k, params[k]); err != nil {
			return nil, fmt.Errorf("render swarm eus attribute %q: %w", k, err)
		}
	}

	if workersPresent && len(workerMaps) > 0 && !hasLabelCollision {
		for _, wm := range workerMaps {
			b.WriteByte('\n')
			if err := writeEUSWorkerMap(&b, 1, wm, knownIDs); err != nil {
				return nil, fmt.Errorf("render swarm eus worker: %w", err)
			}
		}
	}

	b.WriteString("}\n")
	formatted, err := compile.Format([]byte(b.String()))
	if err != nil {
		return nil, fmt.Errorf("render swarm eus: format: %w", err)
	}
	return formatted, nil
}

// RenderWorkerEUS renders a single Buckley worker map into canonically formatted
// Eusocia (.eus) source.
func RenderWorkerEUS(worker map[string]any) ([]byte, error) {
	var b strings.Builder
	if err := writeEUSWorkerMap(&b, 0, worker, nil); err != nil {
		return nil, fmt.Errorf("render worker eus: %w", err)
	}
	formatted, err := compile.Format([]byte(b.String()))
	if err != nil {
		return nil, fmt.Errorf("render worker eus: format: %w", err)
	}
	return formatted, nil
}

func extractWorkerMaps(raw any) ([]map[string]any, bool, error) {
	if raw == nil {
		return nil, false, nil
	}
	switch ws := raw.(type) {
	case []any:
		out := make([]map[string]any, 0, len(ws))
		for i, item := range ws {
			m, ok := item.(map[string]any)
			if !ok || m == nil {
				return nil, true, fmt.Errorf("workers[%d] must be an object", i)
			}
			out = append(out, m)
		}
		return out, true, nil
	case []map[string]any:
		out := make([]map[string]any, 0, len(ws))
		for i, m := range ws {
			if m == nil {
				return nil, true, fmt.Errorf("workers[%d] must be an object", i)
			}
			out = append(out, m)
		}
		return out, true, nil
	default:
		return nil, true, fmt.Errorf("workers must be a slice")
	}
}

func writeEUSWorkerMap(b *strings.Builder, depth int, w map[string]any, knownIDs map[string]bool) error {
	writeIndent(b, depth)
	hasLabel := false
	if idv, ok := w["id"].(string); ok && idv != "" {
		hasLabel = true
		b.WriteString("worker ")
		b.WriteString(strconv.Quote(idv))
		b.WriteString(" {\n")
	} else {
		b.WriteString("worker {\n")
	}

	keys := orderedKeys(w, workerAttrPreferredOrder, []string{"initial_task"})
	for _, k := range keys {
		if k == "id" && hasLabel {
			continue
		}
		if k == "depends_on" {
			if deps, ok := canEmitAfter(w[k], knownIDs); ok {
				writeIndent(b, depth+1)
				b.WriteString("after ")
				b.WriteString(strings.Join(deps, ", "))
				b.WriteByte('\n')
				continue
			}
		}
		if err := writeEUSAttr(b, depth+1, k, w[k]); err != nil {
			return fmt.Errorf("attribute %q: %w", k, err)
		}
	}

	writeIndent(b, depth)
	b.WriteString("}\n")
	return nil
}

func canEmitAfter(v any, knownIDs map[string]bool) ([]string, bool) {
	if len(knownIDs) == 0 {
		return nil, false
	}
	var rawDeps []string
	switch s := v.(type) {
	case []string:
		if len(s) == 0 {
			return nil, false
		}
		rawDeps = s
	case []any:
		if len(s) == 0 {
			return nil, false
		}
		rawDeps = make([]string, 0, len(s))
		for _, el := range s {
			ds, ok := el.(string)
			if !ok {
				return nil, false
			}
			rawDeps = append(rawDeps, ds)
		}
	default:
		return nil, false
	}

	deps := make([]string, 0, len(rawDeps))
	for _, dep := range rawDeps {
		if !isValidEUSIdent(dep) || !knownIDs[dep] {
			return nil, false
		}
		deps = append(deps, dep)
	}
	return deps, true
}

func orderedKeys(m map[string]any, first, last []string) []string {
	if len(m) == 0 {
		return nil
	}
	placed := make(map[string]bool, len(m))
	out := make([]string, 0, len(m))
	for _, k := range first {
		if _, ok := m[k]; ok && !placed[k] {
			out = append(out, k)
			placed[k] = true
		}
	}
	lastSet := make(map[string]bool, len(last))
	for _, k := range last {
		lastSet[k] = true
	}
	var middle []string
	for k := range m {
		if placed[k] || lastSet[k] {
			continue
		}
		middle = append(middle, k)
	}
	slices.Sort(middle)
	out = append(out, middle...)
	for _, k := range last {
		if _, ok := m[k]; ok && !placed[k] {
			out = append(out, k)
			placed[k] = true
		}
	}
	return out
}

func writeEUSAttr(b *strings.Builder, depth int, key string, v any) error {
	if strings.TrimSpace(key) == "" {
		return fmt.Errorf("empty attribute name")
	}
	writeIndent(b, depth)
	b.WriteString(key)
	b.WriteString(" = ")
	if err := writeEUSGoValue(b, depth, v); err != nil {
		return err
	}
	b.WriteByte('\n')
	return nil
}

func writeEUSGoValue(b *strings.Builder, depth int, v any) error {
	if v == nil {
		b.WriteString("null")
		return nil
	}
	switch val := v.(type) {
	case bool:
		if val {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case int:
		b.WriteString(strconv.Itoa(val))
	case int64:
		b.WriteString(strconv.FormatInt(val, 10))
	case int32:
		b.WriteString(strconv.FormatInt(int64(val), 10))
	case uint:
		b.WriteString(strconv.FormatUint(uint64(val), 10))
	case uint64:
		b.WriteString(strconv.FormatUint(val, 10))
	case float64:
		if math.IsNaN(val) || math.IsInf(val, 0) {
			return fmt.Errorf("non-finite float value %v", val)
		}
		b.WriteString(strconv.FormatFloat(val, 'g', -1, 64))
	case float32:
		f := float64(val)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Errorf("non-finite float value %v", val)
		}
		b.WriteString(strconv.FormatFloat(f, 'g', -1, 32))
	case string:
		writeEUSString(b, val)
	case []string:
		if len(val) == 0 {
			b.WriteString("[]")
			return nil
		}
		b.WriteByte('[')
		for i, el := range val {
			if i > 0 {
				b.WriteString(", ")
			}
			writeEUSString(b, el)
		}
		b.WriteByte(']')
	case []any:
		if len(val) == 0 {
			b.WriteString("[]")
			return nil
		}
		b.WriteByte('[')
		for i, el := range val {
			if i > 0 {
				b.WriteString(", ")
			}
			if err := writeEUSGoValue(b, depth, el); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case []map[string]any:
		if len(val) == 0 {
			b.WriteString("[]")
			return nil
		}
		b.WriteByte('[')
		for i, el := range val {
			if i > 0 {
				b.WriteString(", ")
			}
			if err := writeEUSGoValue(b, depth, el); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case map[string]any:
		if val == nil {
			b.WriteString("null")
			return nil
		}
		if len(val) == 0 {
			b.WriteString("{}")
			return nil
		}
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		b.WriteString("{ ")
		for i, k := range keys {
			if i > 0 {
				b.WriteString(", ")
			}
			if isValidEUSIdent(k) {
				b.WriteString(k)
			} else {
				b.WriteString(strconv.Quote(k))
			}
			b.WriteString(" = ")
			if err := writeEUSGoValue(b, depth+1, val[k]); err != nil {
				return err
			}
		}
		b.WriteString(" }")
	case map[string]string:
		if val == nil {
			b.WriteString("null")
			return nil
		}
		if len(val) == 0 {
			b.WriteString("{}")
			return nil
		}
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		b.WriteString("{ ")
		for i, k := range keys {
			if i > 0 {
				b.WriteString(", ")
			}
			if isValidEUSIdent(k) {
				b.WriteString(k)
			} else {
				b.WriteString(strconv.Quote(k))
			}
			b.WriteString(" = ")
			writeEUSString(b, val[k])
		}
		b.WriteString(" }")
	default:
		return fmt.Errorf("unsupported value type %T", v)
	}
	return nil
}

func writeEUSString(b *strings.Builder, s string) {
	if canUseTripleQuote(s) {
		b.WriteString("\"\"\"\n")
		b.WriteString(s)
		b.WriteString("\n\"\"\"")
		return
	}
	b.WriteString(strconv.Quote(s))
}

func canUseTripleQuote(s string) bool {
	if !strings.Contains(s, "\n") || strings.Contains(s, "\r") || strings.Contains(s, `"""`) {
		return false
	}
	if strings.HasPrefix(s, `"`) || strings.HasSuffix(s, `"`) || strings.HasSuffix(s, `\`) {
		return false
	}
	if strings.HasPrefix(s, "\n") || strings.HasSuffix(s, "\n") {
		return false
	}
	lines := strings.Split(s, "\n")
	for _, line := range lines {
		if line != "" && line[0] != ' ' && line[0] != '\t' {
			return true
		}
	}
	return false
}

func writeIndent(b *strings.Builder, depth int) {
	for i := 0; i < depth; i++ {
		b.WriteString("  ")
	}
}
