package orchestrator

import (
	"sync"
	"testing"

	"m31labs.dev/buckley/pkg/config"
)

func TestDetermineApprovalApprovedWithCriticalIssue(t *testing.T) {
	resp := reviewAgentResponse{
		Approval: reviewApprovalPayload{Status: "approved"},
		Issues:   []reviewIssuePayload{{Severity: "critical"}},
	}
	if determineApproval(resp, true) {
		t.Fatal("approved review with a critical issue must not be approved")
	}
}

func TestOrchestratorCancelConcurrentWithExecutePlan(t *testing.T) {
	o := &Orchestrator{
		currentPlan: &Plan{},
		config:      config.DefaultConfig(),
		planner:     &Planner{},
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			o.Cancel()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			if err := o.ExecutePlan(); err != nil {
				t.Errorf("ExecutePlan() error = %v", err)
			}
		}
	}()
	wg.Wait()
}
