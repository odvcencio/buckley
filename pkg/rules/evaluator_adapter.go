package rules

import (
	"fmt"
	"log/slog"

	"m31labs.dev/buckley/pkg/types"
)

// EngineAdapter wraps *Engine to implement types.RuleEvaluator.
type EngineAdapter struct{ engine *Engine }

func NewEngineAdapter(engine *Engine) *EngineAdapter {
	return &EngineAdapter{engine: engine}
}

func (a *EngineAdapter) EvalStrategy(domain, name string, facts map[string]any) (types.StrategyResult, error) {
	if a == nil || a.engine == nil {
		err := fmt.Errorf("rules engine unavailable")
		slog.Warn("arbiter strategy evaluation failed", "domain", domain, "strategy", name, "error", err)
		return types.StrategyResult{}, err
	}
	result, err := a.engine.EvalStrategy(domain, name, facts)
	if err != nil {
		return types.StrategyResult{}, err
	}
	return types.StrategyResult{Params: result.Params}, nil
}
