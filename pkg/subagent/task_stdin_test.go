package subagent

import (
	"strings"
	"testing"
)

func TestResolveChildTaskFromStdin_UnicodeSuccess(t *testing.T) {
	task := strings.Repeat("héllo 🌍 ", 100)
	got, err := ResolveChildTaskFromStdin(ChildTaskSentinel(task), ChildTaskStdinMarker, strings.NewReader(task))
	if err != nil {
		t.Fatal(err)
	}
	if got != task {
		t.Fatalf("got %q want %q", got, task)
	}
}

func TestResolveChildTaskFromStdin_BadHash(t *testing.T) {
	_, err := ResolveChildTaskFromStdin(ChildTaskSentinel("expected"), ChildTaskStdinMarker, strings.NewReader("different"))
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestResolveChildTaskFromStdin_TooBig(t *testing.T) {
	task := strings.Repeat("a", MaxChildTaskBytes+1)
	_, err := ResolveChildTaskFromStdin(ChildTaskSentinel(task), ChildTaskStdinMarker, strings.NewReader(task))
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestResolveChildTaskFromStdin_OrdinaryArgUnchanged(t *testing.T) {
	got, err := ResolveChildTaskFromStdin("ordinary task", "", strings.NewReader("ignored"))
	if err != nil {
		t.Fatal(err)
	}
	if got != "ordinary task" {
		t.Fatalf("got %q", got)
	}
}
