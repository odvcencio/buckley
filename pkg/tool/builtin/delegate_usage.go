package builtin

import (
	"encoding/json"
	"io"
	"math"
	"os"
	"strings"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/model"
)

const childUsagePathEnv = "BUCKLEY_CHILD_USAGE_PATH"
const maxChildUsageBytes = 64 * 1024

// PopulateWorkerUsageCost fills cache/thinking tokens and cost fields on
// usage from a completed result, resolving billing attribution and a
// catalog estimate through mgr when available.
func PopulateWorkerUsageCost(usage *agentcoord.WorkerUsage, mgr *model.Manager, modelID string, res *agentloop.Result) {
	if usage == nil || res == nil {
		return
	}
	if res.Usage.PromptTokensDetails != nil {
		usage.CacheReadTokens = res.Usage.PromptTokensDetails.CachedTokens
	}
	usage.CacheWriteTokens = res.Usage.CacheWrites()
	if res.Usage.CompletionTokenDetails != nil {
		usage.ThinkingTokens = res.Usage.CompletionTokenDetails.ReasoningTokens
	}
	if mgr != nil {
		if route, err := mgr.ResolveModelRoute(modelID); err == nil {
			usage.BilledTo = route.ProviderID
			if route.ProviderID == "openrouter" && res.Usage.IsBYOK {
				owner, _, _ := strings.Cut(strings.TrimPrefix(modelID, "openrouter/"), "/")
				usage.BilledTo = owner + "(byok)"
			}
		}
	}
	var est float64
	estKnown := false
	if mgr != nil {
		if v, err := mgr.CalculateCost(modelID, res.Usage); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 {
			est = v
			estKnown = true
			usage.EstimatedCostUSD = est
		}
	}
	switch {
	case res.Usage.Cost != nil && !math.IsNaN(*res.Usage.Cost) && !math.IsInf(*res.Usage.Cost, 0) && *res.Usage.Cost >= 0:
		prov := *res.Usage.Cost
		if res.Usage.IsBYOK && res.Usage.CostDetails != nil && !math.IsNaN(res.Usage.CostDetails.UpstreamInferenceCost) && !math.IsInf(res.Usage.CostDetails.UpstreamInferenceCost, 0) && res.Usage.CostDetails.UpstreamInferenceCost >= 0 {
			prov += res.Usage.CostDetails.UpstreamInferenceCost
		}
		usage.ProviderCostUSD = &prov
		usage.CostUSD = prov
		usage.CostKnown = true
		usage.CostSource = "provider"
	case !math.IsNaN(res.CostUSD) && !math.IsInf(res.CostUSD, 0) && res.CostUSD > 0:
		usage.CostUSD = res.CostUSD
		usage.CostKnown = true
		usage.CostSource = "catalog"
	case estKnown:
		usage.CostUSD = est
		usage.CostKnown = true
		usage.CostSource = "catalog"
	default:
		usage.CostKnown = false
		usage.CostSource = "unknown"
	}
}

func readChildUsageFile(path string) *agentcoord.WorkerUsage {
	if path == "" {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	openedInfo, err := f.Stat()
	if err != nil || !openedInfo.Mode().IsRegular() || openedInfo.Mode().Perm()&0o077 != 0 || !os.SameFile(info, openedInfo) {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, maxChildUsageBytes+1))
	if err != nil || len(data) > maxChildUsageBytes {
		return nil
	}
	usage := agentcoord.WorkerUsage{InputTokens: -1, OutputTokens: -1}
	if json.Unmarshal(data, &usage) != nil {
		return nil
	}
	if usage.InputTokens < 0 || usage.OutputTokens < 0 || usage.ModelRequests < 0 || usage.StreamRetries < 0 || usage.ToolCalls < 0 || usage.CacheReadTokens < 0 || usage.CacheWriteTokens < 0 || usage.ThinkingTokens < 0 {
		return nil
	}
	if math.IsNaN(usage.CostUSD) || math.IsInf(usage.CostUSD, 0) || usage.CostUSD < 0 || math.IsNaN(usage.EstimatedCostUSD) || math.IsInf(usage.EstimatedCostUSD, 0) || usage.EstimatedCostUSD < 0 {
		return nil
	}
	if usage.ProviderCostUSD != nil && (math.IsNaN(*usage.ProviderCostUSD) || math.IsInf(*usage.ProviderCostUSD, 0) || *usage.ProviderCostUSD < 0) {
		return nil
	}
	return &usage
}
