package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"m31labs.dev/buckley/pkg/agentcoord"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
)

type swarmBalancingContextKey struct{}

// WithSwarmBalancing enables optional cost-balanced peer assignment.
func WithSwarmBalancing(ctx context.Context) context.Context {
	return context.WithValue(ctx, swarmBalancingContextKey{}, true)
}

func swarmBalancingEnabled(ctx context.Context) bool {
	enabled, _ := ctx.Value(swarmBalancingContextKey{}).(bool)
	return enabled
}

type peerRecord struct {
	swarmRecord
	Index *int `json:"index"`
}

// PeerCapability describes a peer's availability and worker capabilities.
type PeerCapability struct {
	Address        string   `json:"address"`
	LocalFree      bool     `json:"local_free,omitempty"`
	AvgLatencyMS   int64    `json:"avg_latency_ms,omitempty"`
	ErrorRate      float64  `json:"error_rate,omitempty"`
	MaxConcurrency int      `json:"max_concurrency,omitempty"`
	Active         int      `json:"active,omitempty"`
	Models         []string `json:"models,omitempty"`
}

// RankPeersForWorker filters unavailable peers and ranks the rest for a worker.
func RankPeersForWorker(peers []PeerCapability, workerModel string, isReadOnly bool) []PeerCapability {
	preferLocal := isReadOnly || strings.HasPrefix(strings.ToLower(workerModel), "ollama/") ||
		strings.HasPrefix(strings.ToLower(workerModel), "openai_compatible/")

	ranked := make([]PeerCapability, 0, len(peers))
	for _, peer := range peers {
		if strings.TrimSpace(peer.Address) == "" || peer.ErrorRate >= 0.5 ||
			(peer.MaxConcurrency > 0 && peer.Active >= peer.MaxConcurrency) {
			continue
		}
		if workerModel != "" && len(peer.Models) > 0 {
			matched := false
			for _, model := range peer.Models {
				if strings.EqualFold(model, workerModel) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		ranked = append(ranked, peer)
	}

	utilization := func(peer PeerCapability) float64 {
		if peer.MaxConcurrency <= 0 {
			return 0
		}
		return float64(peer.Active) / float64(peer.MaxConcurrency)
	}
	sort.Slice(ranked, func(i, j int) bool {
		left, right := ranked[i], ranked[j]
		if preferLocal && left.LocalFree != right.LocalFree {
			return left.LocalFree
		}
		leftUtil, rightUtil := utilization(left), utilization(right)
		if leftUtil != rightUtil {
			return leftUtil < rightUtil
		}
		if left.AvgLatencyMS != right.AvgLatencyMS {
			return left.AvgLatencyMS < right.AvgLatencyMS
		}
		if left.ErrorRate != right.ErrorRate {
			return left.ErrorRate < right.ErrorRate
		}
		return left.Address < right.Address
	})
	return ranked
}

func dispatchPeerWorkers(ctx context.Context, params map[string]any, workers []swarmWorker, concurrency int, peers []string, send func(context.Context, string, []byte) ([]byte, error), allowWrites bool) *Result {
	if len(peers) == 0 {
		return swarmResult(nil, "at least one peer is required")
	}
	if concurrency <= 0 {
		concurrency = 1
	}
	if len(peers) > concurrency {
		return swarmResult(nil, fmt.Sprintf("peers (%d) must not exceed concurrency (%d)", len(peers), concurrency))
	}
	seenPeers := make(map[string]bool, len(peers))
	for _, p := range peers {
		if seenPeers[p] {
			return swarmResult(nil, fmt.Sprintf("duplicate peer %q", p))
		}
		seenPeers[p] = true
	}
	if err := validatePeerWorkers(workers, allowWrites); err != nil {
		return swarmResult(nil, err.Error())
	}
	rawWorkers, ok := params["workers"].([]any)
	if !ok {
		return swarmResult(nil, "workers parameter must be an array")
	}
	if len(rawWorkers) != len(workers) {
		return swarmResult(nil, fmt.Sprintf("workers parameter length (%d) does not match parsed workers (%d)", len(rawWorkers), len(workers)))
	}
	shards := make([][]int, len(peers))
	assignment := make([]int, len(workers))
	limits := make([]int, len(peers))
	baseLimit := concurrency / len(peers)
	remLimit := concurrency % len(peers)
	for p := range peers {
		limits[p] = baseLimit
		if p < remLimit {
			limits[p]++
		}
		if limits[p] == 0 {
			limits[p] = 1
		}
	}
	if swarmBalancingEnabled(ctx) && len(workers) > 0 {
		type weightedWorker struct {
			index int
			cost  int
		}
		weighted := make([]weightedWorker, len(workers))
		for i := range workers {
			cost := 0
			if wm, ok := rawWorkers[i].(map[string]any); ok {
				if rendered, rerr := pkgeusocia.RenderWorkerEUS(wm); rerr == nil {
					cost = len(rendered)
				}
			}
			if cost == 0 {
				cost = len(fmt.Sprint(rawWorkers[i]))
			}
			weighted[i] = weightedWorker{index: i, cost: cost}
		}
		sort.SliceStable(weighted, func(a, b int) bool { return weighted[a].cost > weighted[b].cost })
		assigned := make([]int, len(peers))
		for _, w := range weighted {
			best := 0
			bestScore := float64(assigned[0]) / float64(limits[0])
			for p := 1; p < len(peers); p++ {
				score := float64(assigned[p]) / float64(limits[p])
				if score < bestScore {
					best = p
					bestScore = score
				}
			}
			assignment[w.index] = best
			assigned[best] += w.cost
			shards[best] = append(shards[best], w.index)
		}
	} else {
		for i := range workers {
			p := i % len(peers)
			assignment[i] = p
			shards[p] = append(shards[p], i)
		}
	}
	payloads := make([][]byte, len(peers))
	for p, shard := range shards {
		cloned := maps.Clone(params)
		filtered := make([]any, len(shard))
		for j, idx := range shard {
			filtered[j] = rawWorkers[idx]
		}
		cloned["workers"] = filtered
		cloned["max_concurrency"] = limits[p]
		data, err := pkgeusocia.RenderSwarmEUS("", cloned)
		if err != nil {
			return swarmResult(nil, fmt.Sprintf("peer %s: render workers: %v", peers[p], err))
		}
		payloads[p] = data
	}
	records := make([]swarmRecord, len(workers))
	for i, w := range workers {
		records[i] = swarmRecord{Index: w.index, Model: w.model, Peer: peers[assignment[i]]}
	}
	type outcome struct {
		p    int
		data []byte
		err  error
	}
	type envelope struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
		Data    struct {
			Workers []peerRecord `json:"workers"`
			Patch   *string      `json:"patch"`
		} `json:"data"`
	}
	patches := map[string]string{}
	peerErrs := make([]string, len(peers))
	process := func(out outcome) {
		p := out.p
		shard := shards[p]
		peer := peers[p]
		setErr := func(msg string) {
			if peerErrs[p] == "" {
				peerErrs[p] = msg
			}
		}
		seenLocal := make(map[int]bool, len(shard))
		if out.err != nil {
			setErr(fmt.Sprintf("peer %s: %v", peer, out.err))
		}
		var env envelope
		decoded := false
		if len(out.data) > 0 {
			if err := json.Unmarshal(out.data, &env); err != nil {
				setErr(fmt.Sprintf("peer %s: invalid JSON response: %v", peer, err))
			} else {
				decoded = true
			}
		}
		if !decoded {
			if out.err == nil && len(out.data) == 0 {
				setErr(fmt.Sprintf("peer %s: empty response", peer))
			}
		} else {
			if env.Data.Patch != nil {
				if !utf8.ValidString(*env.Data.Patch) {
					setErr(fmt.Sprintf("peer %s: patch is not valid UTF-8", peer))
				} else if allowWrites {
					patches[peer] = *env.Data.Patch
				}
			}
			if !env.Success {
				msg := env.Error
				if msg == "" {
					msg = "unsuccessful response"
				}
				setErr(fmt.Sprintf("peer %s: %s", peer, msg))
			}
			for _, pr := range env.Data.Workers {
				if pr.Index == nil {
					setErr(fmt.Sprintf("peer %s: result worker missing explicit index", peer))
					continue
				}
				local := *pr.Index
				if local < 0 || local >= len(shard) {
					setErr(fmt.Sprintf("peer %s: result worker index %d out of range", peer, local))
					continue
				}
				if seenLocal[local] {
					setErr(fmt.Sprintf("peer %s: duplicate result for worker %d", peer, local))
					continue
				}
				seenLocal[local] = true
				orig := shard[local]
				rec := pr.swarmRecord
				rec.Index = workers[orig].index
				rec.Peer = peer
				records[orig] = rec
				setErr(mergePeerError(peer, orig, rec, workers[orig].model))
			}
		}
		for local, orig := range shard {
			if !seenLocal[local] {
				msg := fmt.Sprintf("peer %s: missing result for worker %d", peer, orig)
				setErr(msg)
				if records[orig].Error == "" {
					records[orig].Error = msg
				}
			}
		}
	}
	active := 0
	for _, shard := range shards {
		if len(shard) > 0 {
			active++
		}
	}
	outcomes := make(chan outcome)
	var wg sync.WaitGroup
	for p := range shards {
		if len(shards[p]) == 0 {
			continue
		}
		wg.Add(1)
		go func(p int) {
			defer wg.Done()
			data, err := send(ctx, peers[p], payloads[p])
			outcomes <- outcome{p: p, data: data, err: err}
		}(p)
	}
	for i := 0; i < active; i++ {
		process(<-outcomes)
	}
	wg.Wait()
	groupErr := ""
	for _, msg := range peerErrs {
		if msg != "" {
			groupErr = msg
			break
		}
	}
	res := swarmResult(records, groupErr)
	if allowWrites && len(patches) > 0 {
		if res.Data == nil {
			res.Data = map[string]any{}
		}
		res.Data["patches"] = patches
	}
	return res
}

func validatePeerWorkers(workers []swarmWorker, allowWrites bool) error {
	owners := map[string]int{}
	for i, w := range workers {
		if w.allowedTools == nil {
			return fmt.Errorf("workers[%d].allowed_tools must be explicitly set for peer dispatch", i)
		}
		hasEdit := false
		for _, tool := range w.allowedTools {
			switch tool {
			case "read_file", "search_text", "find_files", "list_directory", "code_outline", "find_symbol", "run_verification":
			case "edit_file":
				if !allowWrites {
					return fmt.Errorf("workers[%d].allowed_tools contains unsupported tool %q for peer dispatch", i, tool)
				}
				hasEdit = true
			default:
				return fmt.Errorf("workers[%d].allowed_tools contains unsupported tool %q for peer dispatch", i, tool)
			}
		}
		resources := w.resources
		if hasEdit {
			if len(resources) == 0 {
				return fmt.Errorf("workers[%d].resources must be non-empty when edit_file is allowed", i)
			}
		} else if len(resources) > 0 {
			return fmt.Errorf("workers[%d].resources must be empty for peer dispatch", i)
		}
		for _, r := range resources {
			target, err := peerResourceTarget(r)
			if err != nil {
				return fmt.Errorf("workers[%d].resources contains unsafe path %q: %v", i, r, err)
			}
			key := strings.ToLower(target)
			if owner, ok := owners[key]; ok && owner != i {
				return fmt.Errorf("workers[%d].resources path %q is also assigned to workers[%d]", i, target, owner)
			}
			owners[key] = i
		}
	}
	return nil
}

func peerResourceTarget(r string) (string, error) {
	if r != strings.TrimSpace(r) {
		return "", fmt.Errorf("padded path")
	}
	target, entity, scoped := strings.Cut(r, "::decl:")
	if scoped && strings.TrimSpace(entity) == "" {
		return "", fmt.Errorf("empty declaration key")
	}
	if target == "" || target != strings.TrimSpace(target) {
		return "", fmt.Errorf("empty path")
	}
	for _, c := range target {
		if c < 0x20 || c == 0x7f {
			return "", fmt.Errorf("unsafe characters")
		}
	}
	if strings.Contains(target, "\\") || strings.Contains(target, ":") {
		return "", fmt.Errorf("unsafe characters")
	}
	if strings.HasSuffix(target, "/") || strings.HasPrefix(target, "/") || path.IsAbs(target) {
		return "", fmt.Errorf("absolute or trailing-slash path")
	}
	if target == "." || path.Clean(target) != target {
		return "", fmt.Errorf("path is not clean")
	}
	for _, seg := range strings.Split(target, "/") {
		switch strings.ToLower(seg) {
		case "", ".", "..", ".git", ".graft", ".buckley":
			return "", fmt.Errorf("unsafe segment %q", seg)
		}
	}
	return target, nil
}

// PeerWritePaths validates received swarm params and returns the deduplicated
// relative write targets (the part before any "::" suffix) from all workers.
func PeerWritePaths(params map[string]any) ([]string, error) {
	model, _ := params["model"].(string)
	rawWorkers, ok := params["workers"].([]any)
	if !ok {
		return nil, fmt.Errorf("workers must be an array")
	}
	economy, _ := params["economy"].(bool)
	workers := make([]swarmWorker, 0, len(rawWorkers))
	for i, raw := range rawWorkers {
		w, err := parseSwarmWorker(raw, i, 0, swarmDefaults{model: model})
		if err != nil {
			return nil, err
		}
		if economy && w.allowedTools == nil {
			w.allowedTools = []string{}
		}
		workers = append(workers, w)
	}
	if err := validatePeerWorkers(workers, true); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, w := range workers {
		for _, r := range w.resources {
			target, err := peerResourceTarget(r)
			if err != nil {
				return nil, err
			}
			if !seen[target] {
				seen[target] = true
				out = append(out, target)
			}
		}
	}
	return out, nil
}

func mergePeerError(peer string, orig int, rec swarmRecord, wantModel string) string {
	if rec.Model != "" && rec.Model != wantModel {
		return fmt.Sprintf("peer %s worker %d model %q does not match %q", peer, orig, rec.Model, wantModel)
	}
	if rec.State != string(agentcoord.RunCompleted) {
		state := rec.State
		if state == "" {
			state = "missing"
		}
		return fmt.Sprintf("peer %s worker %d ended in state %s", peer, orig, state)
	}
	if rec.RunID == "" {
		return fmt.Sprintf("peer %s worker %d missing run id", peer, orig)
	}
	if rec.Error != "" {
		return fmt.Sprintf("peer %s worker %d: %s", peer, orig, rec.Error)
	}
	return ""
}
