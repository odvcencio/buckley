package builtin

import (
	"sync"
	"testing"
	"time"
)

type swarmElasticClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *swarmElasticClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *swarmElasticClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func swarmElasticEnabledScaler(min, max, initial int, cooldown time.Duration, nowFn func() time.Time) *swarmElasticScaler {
	return newSwarmElasticScaler(swarmElasticConfig{
		Enabled:            true,
		MinConcurrency:     min,
		MaxConcurrency:     max,
		InitialConcurrency: initial,
		Cooldown:           cooldown,
		NowFn:              nowFn,
		ReadPressure:       func() swarmPressure { return swarmPressure{} },
	})
}

func TestSwarmElasticClampsConfigBoundsAndDefaults(t *testing.T) {
	// Max clamped to [1, maxSwarmConcurrency].
	if s := newSwarmElasticScaler(swarmElasticConfig{MaxConcurrency: 0}); s.maxLimit != 1 {
		t.Fatalf("max 0: got %d, want 1", s.maxLimit)
	}
	if s := newSwarmElasticScaler(swarmElasticConfig{MaxConcurrency: -5}); s.maxLimit != 1 {
		t.Fatalf("max -5: got %d, want 1", s.maxLimit)
	}
	if s := newSwarmElasticScaler(swarmElasticConfig{MaxConcurrency: maxSwarmConcurrency + 100}); s.maxLimit != maxSwarmConcurrency {
		t.Fatalf("max over: got %d, want %d", s.maxLimit, maxSwarmConcurrency)
	}
	// Min clamped to [1, Max].
	if s := newSwarmElasticScaler(swarmElasticConfig{MinConcurrency: 0, MaxConcurrency: 8}); s.minLimit != 1 {
		t.Fatalf("min 0: got %d, want 1", s.minLimit)
	}
	if s := newSwarmElasticScaler(swarmElasticConfig{MinConcurrency: -3, MaxConcurrency: 8}); s.minLimit != 1 {
		t.Fatalf("min -3: got %d, want 1", s.minLimit)
	}
	if s := newSwarmElasticScaler(swarmElasticConfig{MinConcurrency: 99, MaxConcurrency: 8}); s.minLimit != 8 {
		t.Fatalf("min > max: got %d, want 8", s.minLimit)
	}
	// Cooldown default and NowFn default.
	s := newSwarmElasticScaler(swarmElasticConfig{Enabled: true, MaxConcurrency: 4})
	if s.cooldown != 15*time.Second {
		t.Fatalf("default cooldown: got %v, want 15s", s.cooldown)
	}
	if s.nowFn == nil {
		t.Fatal("default NowFn is nil")
	}
	if s := newSwarmElasticScaler(swarmElasticConfig{Enabled: true, MaxConcurrency: 4, Cooldown: -time.Second}); s.cooldown != 15*time.Second {
		t.Fatalf("negative cooldown: got %v, want 15s", s.cooldown)
	}
	if s := newSwarmElasticScaler(swarmElasticConfig{Enabled: true, MaxConcurrency: 4, Cooldown: time.Second}); s.cooldown != time.Second {
		t.Fatalf("explicit cooldown: got %v, want 1s", s.cooldown)
	}
}

func TestSwarmElasticInitialLimit(t *testing.T) {
	tests := []struct {
		name              string
		min, max, initial int
		want              int
	}{
		{"default min1 max10", 1, 10, 0, 2},
		{"default min3 max10", 3, 10, 0, 3},
		{"default min5 max10", 5, 10, 0, 5},
		{"default max1", 1, 1, 0, 1},
		{"default min equals max", 4, 4, 0, 4},
		{"explicit inside", 2, 10, 6, 6},
		{"explicit at min", 2, 10, 2, 2},
		{"explicit below min clamped", 3, 10, 1, 3},
		{"explicit above max clamped", 2, 10, 99, 10},
		{"explicit negative uses default", 1, 10, -4, 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := swarmElasticEnabledScaler(tc.min, tc.max, tc.initial, time.Second, nil)
			if got := s.EffectiveLimit(); got != tc.want {
				t.Fatalf("EffectiveLimit = %d, want %d", got, tc.want)
			}
			if snap := s.Snapshot(); snap.ActiveLimit != tc.want || snap.MinLimit != tc.min || snap.MaxLimit != tc.max || !snap.Enabled {
				t.Fatalf("snapshot = %+v, want enabled min=%d max=%d active=%d", snap, tc.min, tc.max, tc.want)
			}
		})
	}
}

func TestSwarmElasticDisabledAlwaysMaxAndNeverScales(t *testing.T) {
	s := newSwarmElasticScaler(swarmElasticConfig{Enabled: false, MinConcurrency: 2, MaxConcurrency: 7, InitialConcurrency: 3})
	if got := s.EffectiveLimit(); got != 7 {
		t.Fatalf("disabled EffectiveLimit = %d, want 7", got)
	}
	cases := []struct{ ok, rl, to bool }{
		{true, false, false},
		{true, true, false},
		{false, false, true},
		{false, false, false},
	}
	for i, c := range cases {
		changed, dir, lim, reason := s.RecordCompletion(c.ok, c.rl, c.to, time.Second, 10)
		if changed || dir != "" || lim != 7 || reason != "" {
			t.Fatalf("case %d: got (%v,%q,%d,%q), want (false,\"\",7,\"\")", i, changed, dir, lim, reason)
		}
	}
	snap := s.Snapshot()
	if snap.Enabled || snap.ActiveLimit != 7 || snap.MinLimit != 2 || snap.MaxLimit != 7 || snap.ScaleUpCount != 0 || snap.ScaleDownCount != 0 {
		t.Fatalf("disabled snapshot = %+v", snap)
	}
	// Clamped max also applies when disabled.
	s2 := newSwarmElasticScaler(swarmElasticConfig{Enabled: false, MaxConcurrency: maxSwarmConcurrency + 50})
	if got := s2.EffectiveLimit(); got != maxSwarmConcurrency {
		t.Fatalf("disabled clamped max: got %d, want %d", got, maxSwarmConcurrency)
	}
}

func TestSwarmElasticNilScaler(t *testing.T) {
	var s *swarmElasticScaler
	changed, dir, lim, reason := s.RecordCompletion(true, true, false, time.Second, 5)
	if changed || dir != "" || lim != 0 || reason != "" {
		t.Fatalf("nil RecordCompletion = (%v,%q,%d,%q), want (false,\"\",0,\"\")", changed, dir, lim, reason)
	}
	if got := s.EffectiveLimit(); got != maxSwarmConcurrency {
		t.Fatalf("nil EffectiveLimit = %d, want %d", got, maxSwarmConcurrency)
	}
	if snap := s.Snapshot(); snap != (swarmElasticSnapshot{}) {
		t.Fatalf("nil Snapshot = %+v, want zero", snap)
	}
}

func TestSwarmElasticRateLimitMultiplicativeDrop(t *testing.T) {
	clk := &swarmElasticClock{t: time.Unix(1_700_000_000, 0)}
	s := swarmElasticEnabledScaler(1, 16, 8, time.Minute, clk.now)

	changed, dir, lim, reason := s.RecordCompletion(false, true, false, time.Second, 0)
	if !changed || dir != "down" || lim != 4 || reason != "rate_limit" {
		t.Fatalf("rate limit: got (%v,%q,%d,%q), want (true,down,4,rate_limit)", changed, dir, lim, reason)
	}
	// Integer halving: 4 -> 2 -> 1 (floor at min).
	if _, _, lim, _ = s.RecordCompletion(false, true, false, 0, 0); lim != 2 {
		t.Fatalf("second halving: got %d, want 2", lim)
	}
	changed, dir, lim, reason = s.RecordCompletion(false, true, false, 0, 0)
	if !changed || dir != "down" || lim != 1 || reason != "rate_limit" {
		t.Fatalf("third halving: got (%v,%q,%d,%q), want (true,down,1,rate_limit)", changed, dir, lim, reason)
	}
	// At the floor: no change in limit, but still a down signal with reason.
	changed, dir, lim, reason = s.RecordCompletion(false, true, false, 0, 0)
	if changed || dir != "down" || lim != 1 || reason != "rate_limit" {
		t.Fatalf("at floor: got (%v,%q,%d,%q), want (false,down,1,rate_limit)", changed, dir, lim, reason)
	}
	if snap := s.Snapshot(); snap.ScaleDownCount != 4 || snap.ActiveLimit != 1 {
		t.Fatalf("snapshot after drops = %+v, want down=4 active=1", snap)
	}
	// Odd limit halves with integer division, floored at a higher min.
	s2 := swarmElasticEnabledScaler(3, 16, 7, time.Minute, clk.now)
	if _, _, lim, _ := s2.RecordCompletion(false, false, true, 0, 0); lim != 3 {
		t.Fatalf("timeout halving 7 -> got %d, want max(3, 3)=3", lim)
	}
}

func TestSwarmElasticTimeoutReasonAndPrecedence(t *testing.T) {
	s := swarmElasticEnabledScaler(1, 16, 10, time.Minute, time.Now)
	changed, dir, lim, reason := s.RecordCompletion(false, false, true, 0, 0)
	if !changed || dir != "down" || lim != 5 || reason != "timeout" {
		t.Fatalf("timeout: got (%v,%q,%d,%q), want (true,down,5,timeout)", changed, dir, lim, reason)
	}
	// Rate limit takes precedence when both signals are set.
	s2 := swarmElasticEnabledScaler(1, 16, 10, time.Minute, time.Now)
	if _, _, _, reason := s2.RecordCompletion(false, true, true, 0, 0); reason != "rate_limit" {
		t.Fatalf("both signals reason = %q, want rate_limit", reason)
	}
	// Rate limit applies even if ok is reported true.
	s3 := swarmElasticEnabledScaler(1, 16, 10, time.Minute, time.Now)
	if _, _, lim, _ := s3.RecordCompletion(true, true, false, 0, 0); lim != 5 {
		t.Fatalf("ok+rate_limit lim = %d, want 5", lim)
	}
}

func TestSwarmElasticConsecutiveFailuresStepDown(t *testing.T) {
	s := swarmElasticEnabledScaler(2, 16, 6, time.Minute, time.Now)

	// First failure: no scaling.
	changed, dir, lim, reason := s.RecordCompletion(false, false, false, 0, 0)
	if changed || dir != "" || lim != 6 || reason != "" {
		t.Fatalf("first failure: got (%v,%q,%d,%q), want (false,\"\",6,\"\")", changed, dir, lim, reason)
	}
	// Second consecutive failure: step down by one.
	changed, dir, lim, reason = s.RecordCompletion(false, false, false, 0, 0)
	if !changed || dir != "down" || lim != 5 || reason != "consecutive_failures" {
		t.Fatalf("second failure: got (%v,%q,%d,%q), want (true,down,5,consecutive_failures)", changed, dir, lim, reason)
	}
	// Streak was reset: next single failure does not scale.
	changed, dir, lim, reason = s.RecordCompletion(false, false, false, 0, 0)
	if changed || dir != "" || lim != 5 || reason != "" {
		t.Fatalf("failure after reset: got (%v,%q,%d,%q), want (false,\"\",5,\"\")", changed, dir, lim, reason)
	}
	if snap := s.Snapshot(); snap.ScaleDownCount != 1 {
		t.Fatalf("scaleDownCount = %d, want 1", snap.ScaleDownCount)
	}
}

func TestSwarmElasticHealthyResetsFailStreakAndFailureResetsHealthyStreak(t *testing.T) {
	clk := &swarmElasticClock{t: time.Unix(1_700_000_000, 0)}
	s := swarmElasticEnabledScaler(1, 16, 4, time.Second, clk.now)

	// fail, healthy, fail -> no step down (healthy reset the streak).
	s.RecordCompletion(false, false, false, 0, 0)
	s.RecordCompletion(true, false, false, 0, 0)
	changed, _, lim, _ := s.RecordCompletion(false, false, false, 0, 0)
	if changed || lim != 4 {
		t.Fatalf("fail after healthy reset scaled: changed=%v lim=%d, want false/4", changed, lim)
	}
	// That failure also reset healthy streak: one healthy is not enough to
	// scale up even with queue pressure and cooldown long past.
	clk.advance(10 * time.Second)
	s.RecordCompletion(true, false, false, 0, 0) // healthyStreak = 1
	if got := s.EffectiveLimit(); got != 4 {
		t.Fatalf("after 1 healthy post-failure lim = %d, want 4", got)
	}
	// Rate limit resets healthy streak too.
	s2 := swarmElasticEnabledScaler(1, 16, 8, time.Second, clk.now)
	s2.RecordCompletion(true, false, false, 0, 10) // streak 1
	s2.RecordCompletion(false, true, false, 0, 0)  // drop to 4, streak reset, cooldown set
	clk.advance(10 * time.Second)
	changed, _, lim, _ = s2.RecordCompletion(true, false, false, 0, 10) // streak 1 only
	if changed || lim != 4 {
		t.Fatalf("healthy after rate-limit reset: changed=%v lim=%d, want false/4", changed, lim)
	}
}

func TestSwarmElasticScaleUpRequiresStreakQueueCooldownAndHeadroom(t *testing.T) {
	clk := &swarmElasticClock{t: time.Unix(1_700_000_000, 0)}
	s := swarmElasticEnabledScaler(1, 6, 3, 10*time.Second, clk.now)

	// One healthy completion is not enough.
	changed, dir, lim, reason := s.RecordCompletion(true, false, false, 0, 5)
	if changed || dir != "" || lim != 3 || reason != "" {
		t.Fatalf("one healthy: got (%v,%q,%d,%q), want no change at 3", changed, dir, lim, reason)
	}
	// Second healthy with queue pressure: +1 (queue 5 < 2*3).
	changed, dir, lim, reason = s.RecordCompletion(true, false, false, 0, 5)
	if !changed || dir != "up" || lim != 4 || reason != "healthy_queue_pressure" {
		t.Fatalf("scale up: got (%v,%q,%d,%q), want (true,up,4,healthy_queue_pressure)", changed, dir, lim, reason)
	}
	// Streak reset and cooldown now active: two more healthy immediately
	// (no time advance) must not scale.
	s.RecordCompletion(true, false, false, 0, 100)
	changed, _, lim, _ = s.RecordCompletion(true, false, false, 0, 100)
	if changed || lim != 4 {
		t.Fatalf("during cooldown: changed=%v lim=%d, want false/4", changed, lim)
	}
	// After cooldown, streak already >= 2, so next healthy scales.
	// Queue 100 >= 2*4 -> +2.
	clk.advance(10 * time.Second)
	changed, dir, lim, reason = s.RecordCompletion(true, false, false, 0, 100)
	if !changed || dir != "up" || lim != 6 || reason != "healthy_queue_pressure" {
		t.Fatalf("post-cooldown +2: got (%v,%q,%d,%q), want (true,up,6,healthy_queue_pressure)", changed, dir, lim, reason)
	}
	// At max: no further scale-up.
	clk.advance(time.Hour)
	s.RecordCompletion(true, false, false, 0, 100)
	changed, dir, lim, reason = s.RecordCompletion(true, false, false, 0, 100)
	if changed || dir != "" || lim != 6 || reason != "" {
		t.Fatalf("at max: got (%v,%q,%d,%q), want no change at 6", changed, dir, lim, reason)
	}
	if snap := s.Snapshot(); snap.ScaleUpCount != 2 || snap.ActiveLimit != 6 {
		t.Fatalf("snapshot = %+v, want up=2 active=6", snap)
	}
}

func TestSwarmElasticScaleUpStepSizesAndCaps(t *testing.T) {
	clk := &swarmElasticClock{t: time.Unix(1_700_000_000, 0)}
	healthyPair := func(s *swarmElasticScaler, queue int) (bool, string, int, string) {
		s.RecordCompletion(true, false, false, 0, queue)
		return s.RecordCompletion(true, false, false, 0, queue)
	}

	// Queue depth exactly 2*limit -> +2.
	s := swarmElasticEnabledScaler(1, 16, 4, time.Second, clk.now)
	if _, _, lim, _ := healthyPair(s, 8); lim != 6 {
		t.Fatalf("queue == 2*limit: lim = %d, want 6", lim)
	}
	// Queue just below 2*limit -> +1.
	s2 := swarmElasticEnabledScaler(1, 16, 4, time.Second, clk.now)
	if _, _, lim, _ := healthyPair(s2, 7); lim != 5 {
		t.Fatalf("queue < 2*limit: lim = %d, want 5", lim)
	}
	// +2 capped at max (limit 5, max 6, huge queue).
	s3 := swarmElasticEnabledScaler(1, 6, 5, time.Second, clk.now)
	changed, _, lim, _ := healthyPair(s3, 1000)
	if !changed || lim != 6 {
		t.Fatalf("cap at max: changed=%v lim=%d, want true/6", changed, lim)
	}
	// No queue pressure -> no scale up regardless of streak/cooldown.
	s4 := swarmElasticEnabledScaler(1, 16, 4, time.Second, clk.now)
	clk.advance(time.Hour)
	for i := 0; i < 5; i++ {
		changed, _, lim, _ := s4.RecordCompletion(true, false, false, 0, 0)
		if changed || lim != 4 {
			t.Fatalf("no queue iter %d: changed=%v lim=%d, want false/4", i, changed, lim)
		}
	}
	// Negative queue depth treated as no pressure.
	s5 := swarmElasticEnabledScaler(1, 16, 4, time.Second, clk.now)
	healthyPair(s5, -3)
	if got := s5.EffectiveLimit(); got != 4 {
		t.Fatalf("negative queue: lim = %d, want 4", got)
	}
}

func TestSwarmElasticCooldownBoundaryAndScaleDownSetsCooldown(t *testing.T) {
	clk := &swarmElasticClock{t: time.Unix(1_700_000_000, 0)}
	s := swarmElasticEnabledScaler(1, 16, 8, 10*time.Second, clk.now)

	// Rate-limit drop sets the cooldown timestamp.
	s.RecordCompletion(false, true, false, 0, 0) // 8 -> 4 at t0
	clk.advance(9 * time.Second)
	s.RecordCompletion(true, false, false, 0, 10)
	changed, _, lim, _ := s.RecordCompletion(true, false, false, 0, 10)
	if changed || lim != 4 {
		t.Fatalf("1s before cooldown expiry: changed=%v lim=%d, want false/4", changed, lim)
	}
	clk.advance(1 * time.Second) // exactly at cooldown boundary: >= allows
	changed, _, lim, _ = s.RecordCompletion(true, false, false, 0, 10)
	// Queue 10 >= 2*4, so the step is +2: 4 -> 6.
	if !changed || lim != 6 {
		t.Fatalf("at cooldown boundary: changed=%v lim=%d, want true/6", changed, lim)
	}

	// A consecutive-failure step down also starts a cooldown.
	s2 := swarmElasticEnabledScaler(1, 16, 8, 10*time.Second, clk.now)
	s2.RecordCompletion(false, false, false, 0, 0)
	s2.RecordCompletion(false, false, false, 0, 0) // -> 7, cooldown set
	s2.RecordCompletion(true, false, false, 0, 10)
	changed, _, lim, _ = s2.RecordCompletion(true, false, false, 0, 10)
	if changed || lim != 7 {
		t.Fatalf("after failure step-down cooldown: changed=%v lim=%d, want false/7", changed, lim)
	}
}

func TestSwarmElasticMinFloorAcrossAllDownPaths(t *testing.T) {
	s := swarmElasticEnabledScaler(3, 16, 4, time.Minute, time.Now)
	// Consecutive failures cannot go below min.
	s.RecordCompletion(false, false, false, 0, 0)
	changed, dir, lim, reason := s.RecordCompletion(false, false, false, 0, 0)
	if !changed || dir != "down" || lim != 3 || reason != "consecutive_failures" {
		t.Fatalf("step to min: got (%v,%q,%d,%q)", changed, dir, lim, reason)
	}
	s.RecordCompletion(false, false, false, 0, 0)
	changed, dir, lim, reason = s.RecordCompletion(false, false, false, 0, 0)
	if changed || dir != "down" || lim != 3 || reason != "consecutive_failures" {
		t.Fatalf("at min via failures: got (%v,%q,%d,%q), want (false,down,3,consecutive_failures)", changed, dir, lim, reason)
	}
	if got := s.EffectiveLimit(); got != 3 {
		t.Fatalf("min floor EffectiveLimit = %d, want 3", got)
	}
}

func TestSwarmElasticSnapshotCountsMixedOutcomes(t *testing.T) {
	clk := &swarmElasticClock{t: time.Unix(1_700_000_000, 0)}
	s := swarmElasticEnabledScaler(1, 16, 8, time.Second, clk.now)
	s.RecordCompletion(false, true, false, 0, 0)  // down -> 4
	s.RecordCompletion(false, false, false, 0, 0) // fail 1
	s.RecordCompletion(false, false, false, 0, 0) // down -> 3
	clk.advance(2 * time.Second)
	s.RecordCompletion(true, false, false, 0, 1)
	s.RecordCompletion(true, false, false, 0, 1) // up -> 4
	snap := s.Snapshot()
	want := swarmElasticSnapshot{Enabled: true, MinLimit: 1, MaxLimit: 16, ActiveLimit: 4, ScaleUpCount: 1, ScaleDownCount: 2}
	if snap != want {
		t.Fatalf("snapshot = %+v, want %+v", snap, want)
	}
}

func TestSwarmElasticConcurrentUse(t *testing.T) {
	s := swarmElasticEnabledScaler(1, 32, 8, time.Millisecond, time.Now)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				switch i % 4 {
				case 0:
					s.RecordCompletion(true, false, false, time.Millisecond, j%10)
				case 1:
					s.RecordCompletion(false, j%17 == 0, j%23 == 0, 0, 0)
				case 2:
					_ = s.EffectiveLimit()
				case 3:
					_ = s.Snapshot()
				}
			}
		}(i)
	}
	wg.Wait()
	snap := s.Snapshot()
	if snap.ActiveLimit < snap.MinLimit || snap.ActiveLimit > snap.MaxLimit {
		t.Fatalf("active limit out of bounds after concurrency: %+v", snap)
	}
	if got := s.EffectiveLimit(); got != snap.ActiveLimit {
		t.Fatalf("EffectiveLimit %d != snapshot active %d", got, snap.ActiveLimit)
	}
}

func TestSwarmElasticScaler_HostMemoryPressure(t *testing.T) {
	clk := &swarmElasticClock{t: time.Unix(1_700_000_000, 0)}
	availMB := 4096
	s := newSwarmElasticScaler(swarmElasticConfig{
		Enabled:            true,
		MinConcurrency:     2,
		MaxConcurrency:     16,
		InitialConcurrency: 8,
		Cooldown:           time.Second,
		MinFreeMemMB:       2048,
		NowFn:              clk.now,
		ReadPressure:       func() swarmPressure { return swarmPressure{freeMB: availMB, memKnown: true} },
	})

	if got := s.EffectiveLimit(); got != 8 {
		t.Fatalf("plenty headroom EffectiveLimit = %d, want 8", got)
	}

	// Below MinFreeMemMB: halves limit and suppresses scale-up.
	availMB = 1500
	clk.advance(2 * time.Second)
	if got := s.EffectiveLimit(); got != 4 {
		t.Fatalf("low mem EffectiveLimit = %d, want 4", got)
	}
	s.RecordCompletion(true, false, false, time.Second, 10)
	changed, _, lim, _ := s.RecordCompletion(true, false, false, time.Second, 10)
	if changed || lim != 8 {
		t.Fatalf("scale-up should be suppressed under memory pressure: changed=%v lim=%d", changed, lim)
	}

	// Critically low (< MinFreeMemMB/2): clamps all the way to minLimit.
	availMB = 800
	clk.advance(2 * time.Second)
	if got := s.EffectiveLimit(); got != 2 {
		t.Fatalf("critical mem EffectiveLimit = %d, want 2", got)
	}

	// Memory recovers: full limit restored and scale-up allowed again.
	availMB = 4096
	clk.advance(2 * time.Second)
	if got := s.EffectiveLimit(); got != 8 {
		t.Fatalf("recovered EffectiveLimit = %d, want 8", got)
	}
	clk.advance(2 * time.Second)
	changed, dir, lim, _ := s.RecordCompletion(true, false, false, time.Second, 10)
	if !changed || dir != "up" || lim <= 8 {
		t.Fatalf("recovered scale-up = (changed=%v, dir=%q, lim=%d), want up > 8", changed, dir, lim)
	}
}
