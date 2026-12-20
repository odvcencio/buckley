package builtin

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const defaultSwarmMinFreeMemMB = 1536

// swarmElasticConfig configures an AIMD (additive increase / multiplicative
// decrease) scaler for swarm worker concurrency.
type swarmElasticConfig struct {
	Enabled            bool
	MinConcurrency     int
	MaxConcurrency     int
	InitialConcurrency int
	Cooldown           time.Duration
	MinFreeMemMB       int
	NowFn              func() time.Time
	ReadPressure       func() swarmPressure
}

// swarmElasticSnapshot is a point-in-time view of a swarmElasticScaler.
type swarmElasticSnapshot struct {
	Enabled        bool
	MinLimit       int
	MaxLimit       int
	ActiveLimit    int
	ScaleUpCount   int
	ScaleDownCount int
}

// swarmElasticScaler adjusts the effective swarm concurrency limit based on
// worker completion outcomes: rate-limit/timeout signals cause a
// multiplicative decrease, repeated failures a single step down, and healthy
// completions under ready-queue pressure a step up (after a cooldown).
type swarmElasticScaler struct {
	mu             sync.Mutex
	enabled        bool
	minLimit       int
	maxLimit       int
	limit          int
	cooldown       time.Duration
	minFreeMemMB   int
	nowFn          func() time.Time
	readPressure   func() swarmPressure
	sampling       bool
	sampledAt      time.Time
	pressure       swarmPressure
	cpuThrottled   bool
	healthyStreak  int
	failStreak     int
	lastScaleAt    time.Time
	scaleUpCount   int
	scaleDownCount int
}

func swarmElasticClamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// newSwarmElasticScaler builds a scaler from cfg, clamping the concurrency
// bounds into [1, maxSwarmConcurrency] / [1, MaxConcurrency] and applying
// defaults for Cooldown and NowFn.
func newSwarmElasticScaler(cfg swarmElasticConfig) *swarmElasticScaler {
	maxLimit := swarmElasticClamp(cfg.MaxConcurrency, 1, maxSwarmConcurrency)
	minLimit := swarmElasticClamp(cfg.MinConcurrency, 1, maxLimit)

	cooldown := cfg.Cooldown
	if cooldown <= 0 {
		cooldown = 15 * time.Second
	}
	nowFn := cfg.NowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	if cfg.ReadPressure == nil {
		cfg.ReadPressure = readSwarmPressure
	}
	minFreeMemMB := cfg.MinFreeMemMB
	if minFreeMemMB < 0 {
		minFreeMemMB = 0
	}

	limit := maxLimit
	if cfg.Enabled {
		if cfg.InitialConcurrency > 0 {
			limit = swarmElasticClamp(cfg.InitialConcurrency, minLimit, maxLimit)
		} else {
			// min(max(minLimit, 2), maxLimit)
			limit = minLimit
			if limit < 2 {
				limit = 2
			}
			if limit > maxLimit {
				limit = maxLimit
			}
		}
	}

	return &swarmElasticScaler{
		enabled:      cfg.Enabled,
		minLimit:     minLimit,
		maxLimit:     maxLimit,
		limit:        limit,
		cooldown:     cooldown,
		minFreeMemMB: minFreeMemMB,
		nowFn:        nowFn,
		readPressure: cfg.ReadPressure,
	}
}

type swarmPressure struct {
	freeMB    int
	memKnown  bool
	cpus      int
	throttled uint64
}

func parseHostMemAvailableMB(raw string) (int, bool) {
	for line := range strings.SplitSeq(raw, "\n") {
		if rest, ok := strings.CutPrefix(line, "MemAvailable:"); ok {
			fields := strings.Fields(rest)
			if len(fields) == 0 {
				break
			}
			kb, err := strconv.Atoi(fields[0])
			if err != nil || kb < 0 {
				break
			}
			return kb / 1024, true
		}
	}
	return 0, false
}

func readSwarmPressure() swarmPressure {
	p := swarmPressure{cpus: min(runtime.NumCPU(), runtime.GOMAXPROCS(0))}
	if runtime.GOOS != "linux" {
		return p
	}
	mem, _ := os.ReadFile("/proc/meminfo")
	p.freeMB, p.memKnown = parseHostMemAvailableMB(string(mem))
	groups, _ := os.ReadFile("/proc/self/cgroup")
	for line := range strings.SplitSeq(string(groups), "\n") {
		if group, ok := strings.CutPrefix(line, "0::/"); ok {
			p.applyCgroup("/sys/fs/cgroup", group)
			break
		}
	}
	return p
}

// A parent's cap can be tighter than the leaf's. memory.current includes
// descendant processes, including builds started by verification tools.
func (p *swarmPressure) applyCgroup(root, group string) {
	root = filepath.Clean(root)
	dir := filepath.Join(root, filepath.Clean("/"+group))
	for {
		read := func(name string) string {
			b, _ := os.ReadFile(filepath.Join(dir, name))
			return strings.TrimSpace(string(b))
		}
		if used, err := strconv.ParseInt(read("memory.current"), 10, 64); err == nil && used >= 0 {
			for _, name := range []string{"memory.high", "memory.max"} {
				bound, err := strconv.ParseInt(read(name), 10, 64)
				if err != nil || bound < 0 {
					continue
				}
				free := int(max(0, bound-used) >> 20)
				if !p.memKnown || free < p.freeMB {
					p.freeMB, p.memKnown = free, true
				}
			}
		}
		if parts := strings.Fields(read("cpu.max")); len(parts) == 2 {
			quota, qerr := strconv.Atoi(parts[0])
			period, perr := strconv.Atoi(parts[1])
			if qerr == nil && perr == nil && quota > 0 && period > 0 {
				p.cpus = min(p.cpus, max(1, quota/period))
				for line := range strings.SplitSeq(read("cpu.stat"), "\n") {
					if v, ok := strings.CutPrefix(line, "nr_throttled "); ok {
						n, _ := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
						p.throttled += n
						break
					}
				}
			}
		}
		if dir == root {
			break
		}
		dir = filepath.Dir(dir)
	}
}

func verifierCPUShare(concurrency int) int {
	return computeVerifyChildGOMAXPROCS(concurrency, readSwarmPressure().cpus)
}

func (s *swarmElasticScaler) refreshPressure(now time.Time) {
	s.mu.Lock()
	if !s.enabled || s.sampling || (!s.sampledAt.IsZero() && now.Sub(s.sampledAt) < time.Second) {
		s.mu.Unlock()
		return
	}
	s.sampling = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.sampling = false
		s.mu.Unlock()
	}()

	next := s.readPressure()
	s.mu.Lock()
	s.cpuThrottled = !s.sampledAt.IsZero() && next.throttled > s.pressure.throttled
	s.pressure = next
	s.sampledAt = now
	s.mu.Unlock()
}

func (s *swarmElasticScaler) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// EffectiveLimit returns the concurrency limit to use now. A disabled (or
// nil) scaler always permits the configured maximum.
func (s *swarmElasticScaler) EffectiveLimit() int {
	if s == nil {
		return maxSwarmConcurrency
	}
	s.refreshPressure(s.now())
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.effectiveLimitLocked()
}

func (s *swarmElasticScaler) effectiveLimitLocked() int {
	if !s.enabled {
		return s.maxLimit
	}
	if s.minFreeMemMB > 0 && s.pressure.memKnown {
		if s.pressure.freeMB < s.minFreeMemMB/2 {
			return s.minLimit
		}
		if s.pressure.freeMB < s.minFreeMemMB {
			return max(s.minLimit, s.limit/2)
		}
	}
	return s.limit
}

// RecordCompletion feeds a worker completion outcome into the scaler.
//
// Rate-limit and timeout outcomes multiplicatively halve the limit (floored
// at the minimum). Other failures step the limit down by one after two in a
// row. Healthy completions step the limit up (+1, or +2 under heavy ready
// queue pressure) after two in a row once the cooldown since the last scale
// event has elapsed. dur is currently unused by the policy and reserved for
// future latency-aware adjustments.
func (s *swarmElasticScaler) RecordCompletion(ok, rateLimited, timedOut bool, dur time.Duration, readyQueueDepth int) (changed bool, direction string, newLimit int, reason string) {
	if s == nil {
		return false, "", 0, ""
	}
	s.refreshPressure(s.now())
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.enabled {
		return false, "", s.limit, ""
	}

	now := s.now()

	// Rate limiting / timeouts: multiplicative decrease.
	if rateLimited || timedOut {
		reason = "timeout"
		if rateLimited {
			reason = "rate_limit"
		}
		prev := s.limit
		newLimit = s.limit / 2
		if newLimit < s.minLimit {
			newLimit = s.minLimit
		}
		s.limit = newLimit
		s.healthyStreak = 0
		s.lastScaleAt = now
		s.scaleDownCount++
		return newLimit != prev, "down", newLimit, reason
	}

	// Other failures: step down after two consecutive failures.
	if !ok {
		s.healthyStreak = 0
		s.failStreak++
		if s.failStreak >= 2 {
			prev := s.limit
			newLimit = s.limit - 1
			if newLimit < s.minLimit {
				newLimit = s.minLimit
			}
			s.limit = newLimit
			s.failStreak = 0
			s.lastScaleAt = now
			s.scaleDownCount++
			return newLimit != prev, "down", newLimit, "consecutive_failures"
		}
		return false, "", s.limit, ""
	}

	// Healthy completion: additive increase under queue pressure unless host memory is tight.
	s.failStreak = 0
	s.healthyStreak++
	if s.cpuThrottled || (s.pressure.memKnown && s.pressure.freeMB < s.minFreeMemMB) {
		return false, "", s.limit, ""
	}
	if now.Sub(s.lastScaleAt) >= s.cooldown &&
		readyQueueDepth > 0 &&
		s.limit < s.maxLimit &&
		s.healthyStreak >= 2 {
		step := 1
		if readyQueueDepth >= s.limit*2 {
			step = 2
		}
		newLimit = s.limit + step
		if newLimit > s.maxLimit {
			newLimit = s.maxLimit
		}
		s.limit = newLimit
		s.healthyStreak = 0
		s.lastScaleAt = now
		s.scaleUpCount++
		return true, "up", newLimit, "healthy_queue_pressure"
	}
	return false, "", s.limit, ""
}

// Snapshot returns a consistent point-in-time view of the scaler.
func (s *swarmElasticScaler) Snapshot() swarmElasticSnapshot {
	if s == nil {
		return swarmElasticSnapshot{}
	}
	s.refreshPressure(s.now())
	s.mu.Lock()
	defer s.mu.Unlock()
	return swarmElasticSnapshot{
		Enabled:        s.enabled,
		MinLimit:       s.minLimit,
		MaxLimit:       s.maxLimit,
		ActiveLimit:    s.effectiveLimitLocked(),
		ScaleUpCount:   s.scaleUpCount,
		ScaleDownCount: s.scaleDownCount,
	}
}
