package parallel

import (
	"context"
	"testing"
)

type noopParallelExecutor struct{}

func (noopParallelExecutor) Execute(_ context.Context, task *AgentTask, worktreePath string) (*AgentResult, error) {
	return &AgentResult{TaskID: task.ID, Success: true, Branch: task.Branch, WorktreePath: worktreePath}, nil
}

func TestOrchestrator_CleanupRemovesPriorWorktreesOnAgentReuse(t *testing.T) {
	mock := newMockWorktreeManager()
	o := NewOrchestrator(mock, noopParallelExecutor{}, Config{MaxAgents: 1})
	t.Cleanup(o.Stop)

	res1 := o.executeTask("worker-0", &AgentTask{ID: "t1", Branch: "branch-1"})
	if !res1.Success {
		t.Fatalf("t1 failed: %v", res1.Error)
	}
	res2 := o.executeTask("worker-0", &AgentTask{ID: "t2", Branch: "branch-2"})
	if !res2.Success {
		t.Fatalf("t2 failed: %v", res2.Error)
	}
	if err := o.Cleanup(); err != nil {
		t.Fatalf("Cleanup failed: %v", err)
	}
	if len(mock.worktrees) != 0 {
		t.Fatalf("expected both worktrees removed, remaining: %+v", mock.worktrees)
	}
}
