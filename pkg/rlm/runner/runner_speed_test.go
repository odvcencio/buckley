package runner

import (
	"testing"

	"m31labs.dev/buckley/pkg/orchestrator"
)

func TestRenderTaskPromptPreservesPromptBytes(t *testing.T) {
	task := orchestrator.Task{
		ID: "task-1", Title: "Implement feature", Type: orchestrator.TaskTypeImplementation,
		Description: "Make it work", Files: []string{"a.go", "b.go"},
		Verification: []string{"go test ./...", "inspect output"},
	}
	want := "# Task: Implement feature\n\n" +
		"ID: task-1\n" +
		"Type: implementation\n" +
		"Description: Make it work\n\n" +
		"Target Files: a.go, b.go\n\n" +
		"Requested Verification:\n" +
		"- go test ./...\n" +
		"- inspect output\n\n" +
		"Report verification evidence separately; requested verification is not auto-passed by task execution.\n"
	if got := (&Runner{}).renderTaskPrompt(task); got != want {
		t.Fatalf("renderTaskPrompt() bytes differ\n got: %q\nwant: %q", got, want)
	}
}

func TestRenderTaskPromptOmitsEmptyOptionalSections(t *testing.T) {
	task := orchestrator.Task{ID: "task-2", Title: "Check", Type: orchestrator.TaskTypeAnalysis, Description: "Analyze"}
	want := "# Task: Check\n\nID: task-2\nType: analysis\nDescription: Analyze\n\n"
	if got := (&Runner{}).renderTaskPrompt(task); got != want {
		t.Fatalf("renderTaskPrompt() bytes differ\n got: %q\nwant: %q", got, want)
	}
}

func BenchmarkRenderTaskPrompt(b *testing.B) {
	task := orchestrator.Task{
		ID: "task-1", Title: "Implement feature", Type: orchestrator.TaskTypeImplementation,
		Description: "Make it work", Files: []string{"a.go", "b.go"},
		Verification: []string{"go test ./..."},
	}
	runner := &Runner{}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = runner.renderTaskPrompt(task)
	}
}
