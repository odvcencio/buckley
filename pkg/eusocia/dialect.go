// Package eusocia provides Buckley's Eusocia (.eus) dialect, native compilation
// into swarm/worker execution parameters, canonical .eus rendering, and static
// worker resource-claim conflict validation.
package eusocia

import (
	eusocia "github.com/odvcencio/eusocia"
)

type buckleyDialect struct {
	ref    eusocia.DialectRef
	schema eusocia.Schema
}

func (d buckleyDialect) ID() eusocia.DialectRef { return d.ref }
func (d buckleyDialect) Schema() eusocia.Schema { return d.schema }

// BuckleyDialect returns the Eusocia dialect schema describing Buckley swarms,
// workers, and companion coordination kinds.
func BuckleyDialect() eusocia.Dialect {
	strType := eusocia.Type{Kind: eusocia.TypeString}
	boolType := eusocia.Type{Kind: eusocia.TypeBool}
	intType := eusocia.Type{Kind: eusocia.TypeInt}
	decimalType := eusocia.Type{Kind: eusocia.TypeDecimal}
	durationType := eusocia.Type{Kind: eusocia.TypeDuration}
	moneyType := eusocia.Type{Kind: eusocia.TypeMoney}
	pathType := eusocia.Type{Kind: eusocia.TypePath}
	commandType := eusocia.Type{Kind: eusocia.TypeCommand}
	artifactType := eusocia.Type{Kind: eusocia.TypeArtifact}
	evidenceType := eusocia.Type{Kind: eusocia.TypeEvidence}
	mapType := eusocia.Type{Kind: eusocia.TypeMap}
	anyType := eusocia.Type{Kind: eusocia.TypeKind("any")}

	listOf := func(elem eusocia.Type) eusocia.Type {
		e := elem
		return eusocia.Type{Kind: eusocia.TypeList, Elem: &e}
	}
	stringListType := listOf(strType)
	pathListType := listOf(pathType)
	mapListType := listOf(mapType)

	spec := func(t eusocia.Type) eusocia.AttrSpec {
		return eusocia.AttrSpec{Type: t}
	}
	enumSpec := func(t eusocia.Type, values ...string) eusocia.AttrSpec {
		return eusocia.AttrSpec{Type: t, Enum: append([]string{}, values...)}
	}

	isolationSpec := enumSpec(strType, "none", "shared", "overlay", "cell", "vm")
	executionModeSpec := enumSpec(strType, "auto", "inproc", "process", "AUTO", "INPROC", "PROCESS")
	commitPolicySpec := enumSpec(strType, "all", "completed", "ALL", "COMPLETED")
	strategySpec := enumSpec(strType, "default", "tournament")
	verifyModeSpec := enumSpec(strType, "standard", "adversarial", "batch")
	onScopeFaultSpec := enumSpec(strType, "fail", "escalate")
	profileSpec := enumSpec(strType, ValidWorkerProfileNames()...)

	// Combinator attributes shared by swarms and workers.
	combinatorAttrs := func(attrs map[string]eusocia.AttrSpec) {
		attrs["strategy"] = strategySpec
		attrs["tournament_n"] = spec(intType)
		attrs["tournament_models"] = spec(stringListType)
		attrs["verify_mode"] = verifyModeSpec
		attrs["turn_window"] = spec(intType)
		attrs["context_fold_tool_calls"] = spec(intType)
		attrs["fold_tool_calls"] = spec(intType)
		attrs["on_scope_fault"] = onScopeFaultSpec
		attrs["egress"] = spec(strType)
		attrs["gateway_rules"] = spec(mapListType)
		attrs["network_allowlist"] = spec(stringListType)
		attrs["image"] = spec(strType)
		attrs["secrets"] = spec(stringListType)
	}

	swarmAttrs := map[string]eusocia.AttrSpec{
		"action":                   spec(strType),
		"workers":                  spec(mapListType),
		"timeout_seconds":          spec(decimalType),
		"verify_timeout_seconds":   spec(decimalType),
		"promote_incremental":      spec(boolType),
		"auto_continue_partials":   spec(boolType),
		"max_continuations":        spec(intType),
		"max_concurrency":          spec(intType),
		"min_concurrency":          spec(intType),
		"min_free_mem_mb":          spec(intType),
		"elastic":                  spec(anyType),
		"economy":                  spec(boolType),
		"model":                    spec(strType),
		"effort":                   spec(strType),
		"verification_command":     spec(commandType),
		"overlay":                  spec(anyType),
		"hydrate":                  spec(anyType),
		"isolation":                isolationSpec,
		"execution_mode":           executionModeSpec,
		"verification_wrapper":     spec(strType),
		"swarm_id":                 spec(strType),
		"scratch_dir":              spec(pathType),
		"scratch_namespace":        spec(strType),
		"handoff":                  spec(boolType),
		"max_retries":              spec(intType),
		"fallback_model":           spec(strType),
		"auto_repair":              spec(boolType),
		"repair_model":             spec(strType),
		"profile":                  profileSpec,
		"max_repair_attempts":      spec(intType),
		"commit_policy":            commitPolicySpec,
		"pause_after":              spec(stringListType),
		"progress":                 spec(boolType),
		"auto_commit":              spec(boolType),
		"commit_push":              spec(boolType),
		"worker_defaults":          spec(mapType),
		"dry_run":                  spec(boolType),
		"scratch":                  spec(boolType),
		"max_verify_concurrency":   spec(intType),
		"model_pool":               spec(stringListType),
		"promote_by_initiative":    spec(boolType),
		"auto_context":             spec(anyType),
		"quality_gates":            spec(mapListType),
		"bisect_on_verify_failure": spec(boolType),
		"allow_self_spawn":         spec(boolType),
		"artifact":                 spec(artifactType),
		"evidence":                 spec(evidenceType),
		"inputs":                   spec(pathListType),
		"outputs":                  spec(pathListType),
		"control_dir":              spec(pathType),
		"timeout":                  spec(durationType),
		"retry":                    spec(intType),
		"budget":                   spec(moneyType),
		"concurrency":              spec(intType),
		"description":              spec(strType),
		"host":                     spec(strType),
	}
	combinatorAttrs(swarmAttrs)

	workerAttrs := map[string]eusocia.AttrSpec{
		"initial_task":         spec(strType),
		"model":                spec(strType),
		"effort":               spec(strType),
		"allowed_tools":        spec(stringListType),
		"max_model_requests":   spec(intType),
		"max_tool_calls":       spec(intType),
		"max_cost_usd":         spec(moneyType),
		"timeout_seconds":      spec(decimalType),
		"resources":            spec(pathListType),
		"verification_command": spec(commandType),
		"isolation":            isolationSpec,
		"id":                   spec(strType),
		"depends_on":           spec(stringListType),
		"hydrate":              spec(anyType),
		"profile":              profileSpec,
		"role":                 profileSpec,
		"gate":                 spec(boolType),
		"handoff":              spec(boolType),
		"max_retries":          spec(intType),
		"fallback_model":       spec(strType),
		"pause_before":         spec(boolType),
		"auto_commit":          spec(boolType),
		"initiative":           spec(strType),
		"auto_context":         spec(anyType),
		"race_models":          spec(stringListType),
		"artifact":             spec(artifactType),
		"evidence":             spec(evidenceType),
		"inputs":               spec(pathListType),
		"outputs":              spec(pathListType),
		"after":                spec(stringListType),
		"timeout":              spec(durationType),
		"retry":                spec(intType),
		"budget":               spec(moneyType),
		"description":          spec(strType),
		"host":                 spec(strType),
	}
	combinatorAttrs(workerAttrs)

	agentAttrs := map[string]eusocia.AttrSpec{
		"agent":         spec(strType),
		"spec":          spec(strType),
		"persona":       spec(strType),
		"model":         spec(strType),
		"effort":        spec(strType),
		"prompt":        spec(strType),
		"initial_task":  spec(strType),
		"allowed_tools": spec(stringListType),
		"resources":     spec(pathListType),
		"timeout":       spec(durationType),
	}

	canopyPlanAttrs := map[string]eusocia.AttrSpec{
		"path":        spec(pathType),
		"targets":     spec(pathListType),
		"action":      spec(strType),
		"mode":        spec(strType),
		"goal":        spec(strType),
		"entities":    spec(stringListType),
		"plan":        spec(stringListType),
		"scope":       spec(strType),
		"description": spec(strType),
	}

	fwExecAttrs := map[string]eusocia.AttrSpec{
		"argv":        spec(stringListType),
		"command":     spec(commandType),
		"working_dir": spec(pathType),
		"env":         spec(mapType),
		"description": spec(strType),
	}

	hyphaSporeAttrs := map[string]eusocia.AttrSpec{
		"space":       spec(strType),
		"path":        spec(pathType),
		"title":       spec(strType),
		"status":      spec(strType),
		"summary":     spec(strType),
		"description": spec(strType),
	}

	genericControls := eusocia.ControlSet{
		Timeout:   true,
		Retry:     true,
		Budget:    true,
		Condition: true,
	}

	commonOutputs := func() []eusocia.PortSpec {
		return []eusocia.PortSpec{
			{Name: "ok", Type: eusocia.Type{Kind: eusocia.TypeBool}},
			{Name: "summary", Type: eusocia.Type{Kind: eusocia.TypeString}},
			{Name: "changed_files", Type: listOf(strType)},
			{Name: "artifact", Type: eusocia.Type{Kind: eusocia.TypeArtifact}},
			{Name: "evidence", Type: eusocia.Type{Kind: eusocia.TypeEvidence}},
		}
	}
	swarmOutputs := append(commonOutputs(), eusocia.PortSpec{
		Name: "workers",
		Type: eusocia.Type{Kind: eusocia.TypeList, Elem: &eusocia.Type{Kind: eusocia.TypeMap}},
	})

	return buckleyDialect{
		ref: eusocia.DialectRef{Name: "buckley", Version: "1"},
		schema: eusocia.Schema{
			Kinds: map[string]eusocia.KindSpec{
				"swarm": {
					Description: "Buckley swarm execution configuration",
					Attributes:  swarmAttrs,
					Controls:    genericControls,
					Outputs:     swarmOutputs,
				},
				"worker": {
					Description: "Buckley swarm worker unit",
					Attributes:  workerAttrs,
					Controls:    genericControls,
					Outputs:     commonOutputs(),
				},
				"agent": {
					Description: "Generic Buckley agent invocation",
					Attributes:  agentAttrs,
					Controls:    genericControls,
				},
				"canopy.plan": {
					Description: "Canopy structural plan target",
					Attributes:  canopyPlanAttrs,
					Controls:    genericControls,
				},
				"fw.exec": {
					Description: "Ferrous Wheel execution step",
					Attributes:  fwExecAttrs,
					Controls:    genericControls,
				},
				"hypha.spore": {
					Description: "Hyphae architectural decision/knowledge spore reference",
					Attributes:  hyphaSporeAttrs,
					Controls:    genericControls,
				},
			},
		},
	}
}
