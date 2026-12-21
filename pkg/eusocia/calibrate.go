package eusocia

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/odvcencio/eusocia/history"
	"m31labs.dev/buckley/pkg/overlay"
)

// CalibratePlanFromHistory derives a plan-sizing hint from recorded worker runs.
func CalibratePlanFromHistory(workDir, histDir, backend, modelID string) *overlay.CalibrationHint {
	if strings.TrimSpace(histDir) == "" {
		histDir = filepath.Join(workDir, ".eusocia", "history")
	}
	info, err := os.Stat(histDir)
	if err != nil || !info.IsDir() {
		return nil
	}

	store, err := history.NewStoreWithBackend(histDir, history.BackendKind(strings.TrimSpace(backend)))
	if err != nil {
		return nil
	}
	q, err := store.Query(history.QueryFilter{})
	if err != nil {
		return nil
	}
	summary := history.SummarizeSizing(q.DetailedRuns, modelID)
	if summary.TotalSamples == 0 {
		return nil
	}
	toolCalls := 28
	if summary.PassRate < 0.75 {
		toolCalls = 36
	}
	return &overlay.CalibrationHint{
		RecommendedMaxLOC:    summary.RecommendedMax,
		PassRate:             summary.PassRate,
		SampleCount:          summary.TotalSamples,
		RecommendTournament:  summary.TotalSamples >= 3 && summary.PassRate < 0.75,
		RecommendedMaxToolCalls: toolCalls,
	}
}
