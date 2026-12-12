package main

import (
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/subagent"
)

func TestResolveAgentRunStdinTask_UnicodeSuccess(t *testing.T) {
	t.Setenv(subagent.ChildTaskStdinEnv, subagent.ChildTaskStdinMarker)
	task := strings.Repeat("héllo 🌍 ", 100)
	opts := &agentRunOptions{task: subagent.ChildTaskSentinel(task)}
	if err := resolveAgentRunStdinTask(opts, true, strings.NewReader(task)); err != nil {
		t.Fatal(err)
	}
	if opts.task != task {
		t.Fatal("task not resolved")
	}
}

func TestResolveAgentRunStdinTask_BadHash(t *testing.T) {
	t.Setenv(subagent.ChildTaskStdinEnv, subagent.ChildTaskStdinMarker)
	opts := &agentRunOptions{task: subagent.ChildTaskSentinel("expected")}
	if err := resolveAgentRunStdinTask(opts, true, strings.NewReader("different")); err == nil {
		t.Fatal("expected error")
	}
}

func TestResolveAgentRunStdinTask_TooBig(t *testing.T) {
	t.Setenv(subagent.ChildTaskStdinEnv, subagent.ChildTaskStdinMarker)
	task := strings.Repeat("a", subagent.MaxChildTaskBytes+1)
	opts := &agentRunOptions{task: subagent.ChildTaskSentinel(task)}
	if err := resolveAgentRunStdinTask(opts, true, strings.NewReader(task)); err == nil {
		t.Fatal("expected error")
	}
}

func TestResolveAgentRunStdinTask_MissingMarkerFails(t *testing.T) {
	opts := &agentRunOptions{task: subagent.ChildTaskSentinel("x")}
	if err := resolveAgentRunStdinTask(opts, true, strings.NewReader("x")); err == nil {
		t.Fatal("expected error for missing marker")
	}
	if opts.task != subagent.ChildTaskSentinel("x") {
		t.Fatal("sentinel task must not be forwarded as resolved")
	}
}

func TestResolveAgentRunStdinTask_BadMarkerFails(t *testing.T) {
	t.Setenv(subagent.ChildTaskStdinEnv, "0")
	opts := &agentRunOptions{task: subagent.ChildTaskSentinel("x")}
	if err := resolveAgentRunStdinTask(opts, true, strings.NewReader("x")); err == nil {
		t.Fatal("expected error for bad marker")
	}
}

func TestResolveAgentRunStdinTask_InvalidMarkerNonSentinelLeavesArg(t *testing.T) {
	t.Setenv(subagent.ChildTaskStdinEnv, "0")
	opts := &agentRunOptions{task: "plain task"}
	if err := resolveAgentRunStdinTask(opts, true, strings.NewReader("plain task")); err != nil {
		t.Fatal(err)
	}
	if opts.task != "plain task" {
		t.Fatal("non-sentinel task changed")
	}
}

func TestResolveAgentRunStdinTask_NoContractLeavesArg(t *testing.T) {
	t.Setenv(subagent.ChildTaskStdinEnv, subagent.ChildTaskStdinMarker)
	sentinel := subagent.ChildTaskSentinel("x")
	opts := &agentRunOptions{task: sentinel}
	if err := resolveAgentRunStdinTask(opts, false, strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if opts.task != sentinel {
		t.Fatal("task changed without contract")
	}
}
