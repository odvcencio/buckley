package builtin

import (
	"os"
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
	HostMemAvailMBFn   func() (int, bool)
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
	mu              sync.Mutex
	enabled         bool
	minLimit        int
	maxLimit        int
	limit           int
	cooldown        time.Duration
	minFreeMemMB    int
	nowFn           func() time.Time
	hostMemAvailFn  func() (int, bool)
	hostMemCachedAt time.Time
	hostMemAvailMB  int
	hostMemAvailOK  bool
	healthyStreak   int
	failStreak      int
	lastScaleAt     time.Time
	scaleUpCount    int
	scaleDownCount  int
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
	hostMemFn := cfg.HostMemAvailMBFn
	if hostMemFn == nil {
		hostMemFn = readHostMemAvailableMB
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
		enabled:        cfg.Enabled,
		minLimit:       minLimit,
		maxLimit:       maxLimit,
		limit:          limit,
		cooldown:       cooldown,
		minFreeMemMB:   minFreeMemMB,
		nowFn:          nowFn,
		hostMemAvailFn: hostMemFn,
	}
}

func readHostMemAvailableMB() (int, bool) {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "MemAvailable:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0, false
		}
		kb, err := strconv.Atoi(fields[1])
		if err != nil || kb < 0 {
			return 0, false
		}
		return kb / 1024, true
	}
	return 0, false
}

func (s *swarmElasticScaler) hostMemoryHeadroomLocked(now time.Time) (int, bool) {
	if s.hostMemAvailFn == nil {
		return 0, false
	}
	if s.hostMemCachedAt.IsZero() || now.Sub(s.hostMemCachedAt) >= time.Second {
		mb, ok := s.hostMemAvailFn()
		s.hostMemAvailMB = mb
		s.hostMemAvailOK = ok
		s.hostMemCachedAt = now
	}
	return s.hostMemAvailMB, s.hostMemAvailOK
}

func (s *swarmElasticScaler) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// EffectiveLimit returns the concurrency limit to use now. A disabled (or
// nil) scaler always permits the configured maximum.
func (s *swarmElasticScaler) EffectiveLimit(readyQueueDepth int) int {
	if s == nil {
		return maxSwarmConcurrency
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.enabled {
		return s.maxLimit
	}
	eff := s.limit
	if s.minFreeMemMB > 0 {
		if availMB, ok := s.hostMemoryHeadroomLocked(s.now()); ok {
			if availMB < s.minFreeMemMB/2 {
				return s.minLimit
			}
			if availMB < s.minFreeMemMB {
				halved := s.limit / 2
				if halved < s.minLimit {
					halved = s.minLimit
				}
				return halved
			}
		}
	}
	return eff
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
	if s.minFreeMemMB > 0 {
		if availMB, ok := s.hostMemoryHeadroomLocked(now); ok && availMB < s.minFreeMemMB {
			return false, "", s.limit, ""
		}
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
	s.mu.Lock()
	defer s.mu.Unlock()
	return swarmElasticSnapshot{
		Enabled:        s.enabled,
		MinLimit:       s.minLimit,
		MaxLimit:       s.maxLimit,
		ActiveLimit:    s.limit,
		ScaleUpCount:   s.scaleUpCount,
		ScaleDownCount: s.scaleDownCount,
	}
}
