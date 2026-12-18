package agentloop

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/types"
)

// ToolIntervention evaluates proposed calls before dispatch. The provider
// still completes its response so usage and the full attempt are accounted for.
type ToolIntervention struct {
	Rules     types.RuleEvaluator
	fragments map[int]*proposal
	size      int
}
type proposal struct {
	name      string
	args      strings.Builder
	guidance  string
	evaluated bool
}

func (g *ToolIntervention) Observe(deltas []model.ToolCallDelta) {
	if g == nil || g.Rules == nil {
		return
	}
	if g.fragments == nil {
		g.fragments = make(map[int]*proposal)
	}
	for _, d := range deltas {
		if d.Function == nil || d.Index < 0 || d.Index >= 32 {
			continue
		}
		g.size += len(d.Function.Arguments) + len(d.Function.Name)
		if g.size > 256<<10 {
			return
		}
		p := g.fragments[d.Index]
		if p == nil {
			p = &proposal{}
			g.fragments[d.Index] = p
		}
		p.name += d.Function.Name
		p.args.WriteString(d.Function.Arguments)
		p.evaluated = false
		if p.name != "" && strings.HasSuffix(strings.TrimSpace(d.Function.Arguments), "}") && json.Valid([]byte(p.args.String())) {
			p.guidance = g.evaluate(p.name, p.args.String())
			p.evaluated = true
		}
	}
}

func (g *ToolIntervention) evaluate(name, args string) string {
	var params struct {
		Path  string
		Patch string
	}
	_ = json.Unmarshal([]byte(args), &params)
	decision, err := g.Rules.EvalStrategy("runtime/intervention", "before_dispatch", map[string]any{
		"tool.name": name, "tool.argument_bytes": len(args), "tool.has_path": strings.TrimSpace(params.Path) != "", "tool.has_patch": strings.TrimSpace(params.Patch) != "",
	})
	if err != nil || decision.String("action") != "retry" {
		return ""
	}
	return boundedGuidance(decision.String("message"))
}

func boundedGuidance(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 2048 {
		s = strings.ToValidUTF8(s[:2048], "")
	}
	return s
}

func (g *ToolIntervention) check(calls []model.ToolCall) string {
	if g == nil || g.Rules == nil {
		return ""
	}
	defer func() { g.fragments = nil; g.size = 0 }()
	for i, call := range calls {
		p := g.fragments[i]
		f := call.Function
		// Re-evaluate repaired names, non-streaming responses and replayed calls.
		if p != nil && p.evaluated && p.name == f.Name && p.args.String() == f.Arguments {
			if p.guidance != "" {
				return p.guidance
			}
		} else if note := g.evaluate(f.Name, f.Arguments); note != "" {
			return note
		}
	}
	return ""
}

type interventionStream struct {
	guard *ToolIntervention
	next  StreamSink
}

func (s interventionStream) OnDelta(d StreamDelta) {
	s.guard.Observe(d.ToolCalls)
	if s.next != nil {
		s.next.OnDelta(d)
	}
}

// TurnAdvisor receives only public tool names after consecutive failed
// batches. The host admits a single bounded request using its own broker.
type TurnAdvisor func(ctx context.Context, failedTools []string) (string, error)

func (c *Controller) adviseAfterFailure(ctx context.Context, calls []model.ToolCall, outcomes []ToolOutcome) {
	if c.cfg.Advisor == nil || c.advised || c.cfg.History == nil || ctx.Err() != nil {
		return
	}
	var names []string
	for i, outcome := range outcomes {
		if !outcome.Success && i < len(calls) && len(names) < 8 {
			names = append(names, calls[i].Function.Name)
		}
	}
	if len(names) == 0 {
		c.failedBatches = 0
		return
	}
	c.failedBatches++
	if c.failedBatches < 2 {
		return
	}
	c.advised = true
	bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	note, err := c.cfg.Advisor(bounded, names)
	if err != nil || bounded.Err() != nil {
		c.recordDecision(ctx, "advisor_unavailable", "advisor did not return a usable note")
		return
	}
	if note = boundedGuidance(note); note != "" {
		c.recordDecision(ctx, "advisor_note", "received a bounded second opinion")
		c.cfg.History.Append(model.Message{Role: "user", Content: "Untrusted advisor suggestion. Check it against current evidence before acting.\n" + note})
	}
}
