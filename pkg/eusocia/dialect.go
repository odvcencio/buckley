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
	anyAttr := func() eusocia.AttrSpec {
		return eusocia.AttrSpec{Type: eusocia.Type{Kind: eusocia.TypeKind("any")}}
	}
	makeAttrs := func(names ...string) map[string]eusocia.AttrSpec {
		attrs := make(map[string]eusocia.AttrSpec, len(names))
		for _, name := range names {
			attrs[name] = anyAttr()
		}
		return attrs
	}

	swarmAttrs := makeAttrs(
		"action", "workers", "timeout_seconds", "max_concurrency", "economy",
		"model", "effort", "verification_command", "overlay", "hydrate",
		"isolation", "execution_mode", "verification_wrapper", "swarm_id",
		"handoff", "max_retries", "fallback_model", "auto_repair",
		"repair_model", "max_repair_attempts", "commit_policy", "pause_after",
		"progress", "auto_commit", "commit_push", "worker_defaults", "dry_run",
		"scratch", "max_verify_concurrency", "model_pool",
		"promote_by_initiative", "auto_context", "quality_gates",
		"bisect_on_verify_failure", "allow_self_spawn",
		"artifact", "evidence", "inputs", "outputs",
		// Native Eusocia / control aliases
		"control_dir", "timeout", "retry", "budget", "concurrency", "description",
	)

	workerAttrs := makeAttrs(
		"initial_task", "model", "effort", "allowed_tools",
		"max_model_requests", "max_tool_calls", "max_cost_usd",
		"timeout_seconds", "resources", "verification_command", "isolation",
		"id", "depends_on", "hydrate", "role", "gate", "handoff",
		"max_retries", "fallback_model", "pause_before", "auto_commit",
		"initiative", "auto_context", "race_models",
		"artifact", "evidence", "inputs", "outputs",
		// Native Eusocia / control aliases
		"after", "timeout", "retry", "budget", "description",
	)

	genericControls := eusocia.ControlSet{
		Timeout:   true,
		Retry:     true,
		Budget:    true,
		Condition: true,
	}

	stringListType := func() eusocia.Type {
		return eusocia.Type{Kind: eusocia.TypeList, Elem: &eusocia.Type{Kind: eusocia.TypeString}}
	}
	commonOutputs := func() []eusocia.PortSpec {
		return []eusocia.PortSpec{
			{Name: "ok", Type: eusocia.Type{Kind: eusocia.TypeBool}},
			{Name: "summary", Type: eusocia.Type{Kind: eusocia.TypeString}},
			{Name: "changed_files", Type: stringListType()},
			{Name: "artifact", Type: eusocia.Type{Kind: eusocia.TypeArtifact}},
			{Name: "evidence", Type: eusocia.Type{Kind: eusocia.TypeEvidence}},
		}
	}
	swarmOutputs := append(commonOutputs(), eusocia.PortSpec{
		Name: "workers",
		Type: eusocia.Type{Kind: eusocia.TypeList, Elem: &eusocia.Type{Kind: eusocia.TypeKind("any")}},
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
					Attributes:  makeAttrs("agent", "spec", "persona", "model", "effort", "prompt", "initial_task", "allowed_tools", "resources", "timeout"),
					Controls:    genericControls,
				},
				"canopy.plan": {
					Description: "Canopy structural plan target",
					Attributes:  makeAttrs("path", "action", "entities", "plan", "scope", "description"),
					Controls:    genericControls,
				},
				"fw.exec": {
					Description: "Ferrous Wheel execution step",
					Attributes:  makeAttrs("argv", "command", "working_dir", "env", "description"),
					Controls:    genericControls,
				},
				"hypha.spore": {
					Description: "Hyphae architectural decision/knowledge spore reference",
					Attributes:  makeAttrs("space", "path", "title", "status", "summary", "description"),
					Controls:    genericControls,
				},
			},
		},
	}
}
