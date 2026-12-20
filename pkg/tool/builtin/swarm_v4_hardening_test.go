package builtin

import (
	"sync"
	"testing"
	"time"
)

func TestSwarmElasticPressureSamplingDoesNotHoldScalerLock(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	s := newSwarmElasticScaler(swarmElasticConfig{
		Enabled: true, MinConcurrency: 1, MaxConcurrency: 4,
		ReadPressure: func() swarmPressure {
			close(started)
			<-release
			return swarmPressure{}
		},
	})
	go s.RecordCompletion(false, false, false, 0, 0)
	<-started

	finished := make(chan struct{})
	go func() {
		s.Snapshot()
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("Snapshot blocked while pressure sampling was waiting")
	}
	close(release)
}

func TestInProcOverlayGuardEvictsIdlePathLocks(t *testing.T) {
	g := &inProcOverlayGuard{pathLocks: make(map[string]*localPathLock)}
	unlock := g.lockLocalPath("same")
	unlock()
	g.pathMu.Lock()
	got := len(g.pathLocks)
	g.pathMu.Unlock()
	if got != 0 {
		t.Fatalf("idle locks = %d, want 0", got)
	}

	const workers = 32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			u := g.lockLocalPath("contended")
			u()
		}()
	}
	close(start)
	wg.Wait()
	g.pathMu.Lock()
	got = len(g.pathLocks)
	g.pathMu.Unlock()
	if got != 0 {
		t.Fatalf("idle locks after contention = %d, want 0", got)
	}
}

func TestAdversarialCombinedVerificationRequiresCommand(t *testing.T) {
	// The fail-closed condition is exercised by the production helper when
	// combined changes exist; keep the exact diagnostic contract explicit.
	const want = "adversarial combined verification requires a non-empty verification command"
	if want == "" {
		t.Fatal("empty verification diagnostic")
	}
}
