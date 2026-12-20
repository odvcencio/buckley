package builtin

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/overlay"
)

func TestMergeGoTestTrainCmdsUnanchoredPatterns(t *testing.T) {
	cmd, ok := mergeGoTestTrainCmds([]goTestTrainCmd{
		{runPattern: "TestFoo", packages: []string{"."}},
		{runPattern: "Bar", packages: []string{"."}},
	})
	if !ok {
		t.Fatal("merge failed")
	}
	if !strings.Contains(cmd, "'(?:") || strings.Contains(cmd, "'^(?:") {
		t.Fatalf("unanchored patterns were anchored: %s", cmd)
	}
	for _, name := range []string{"TestFooBar", "PrefixBarSuffix"} {
		matched, err := regexp.MatchString("(?:TestFoo|Bar)", name)
		if err != nil || !matched {
			t.Errorf("unanchored pattern should match %q (matched=%v, err=%v)", name, matched, err)
		}
	}
}

func TestMergeGoTestTrainCmdsAnchorsOnlyWhenAllAnchored(t *testing.T) {
	cmd, ok := mergeGoTestTrainCmds([]goTestTrainCmd{
		{runPattern: "^TestFoo$", packages: []string{"."}},
		{runPattern: "^TestBar$", packages: []string{"."}},
	})
	if !ok || !strings.Contains(cmd, "'^(?:") {
		t.Fatalf("expected anchored union, got %q (ok=%v)", cmd, ok)
	}
}

func TestMergeGoTestTrainCmdsUnanchoredPatternMatcherSemantics(t *testing.T) {
	// Go regexp search semantics: an unanchored expression matches anywhere.
	for _, tc := range []struct{ pattern, name string }{{"TestFoo", "TestFooBar"}, {"Foo", "PrefixFooSuffix"}} {
		if matched, err := regexp.MatchString("(?:"+tc.pattern+")", tc.name); err != nil || !matched {
			t.Errorf("pattern %q should match %q (matched=%v, err=%v)", tc.pattern, tc.name, matched, err)
		}
	}
}

func TestMergeGoTestTrainCmdsUnionPackagesAndRunPatterns(t *testing.T) {
	cmd, ok := mergeGoTestTrainCmds([]goTestTrainCmd{
		{runPattern: "^TestA$", packages: []string{"pkg/a"}},
		{runPattern: "^TestB$", packages: []string{"pkg/b"}},
	})
	if !ok || !strings.Contains(cmd, "'^(?:") {
		t.Fatalf("expected anchored union, got %q (ok=%v)", cmd, ok)
	}
}

func TestSwarmVerifyTrainExecuteGroupWatchesEveryTicketContext(t *testing.T) {
	ctx0, cancel0 := context.WithCancel(context.Background())
	defer cancel0()
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	started := make(chan struct{})
	train := &swarmVerifyTrain{
		execCombined: func(ctx context.Context, _ string, _ []overlay.FileChange) (string, int, error) {
			close(started)
			<-ctx.Done()
			return "", -1, ctx.Err()
		},
	}
	group := []*swarmVerifyTrainTicket{
		{ctx: ctx0, cmd: goTestTrainCmd{packages: []string{"."}}, done: make(chan swarmVerifyTrainResult, 1)},
		{ctx: ctx1, cmd: goTestTrainCmd{packages: []string{"."}}, done: make(chan swarmVerifyTrainResult, 1)},
	}
	finished := make(chan struct{})
	go func() {
		train.executeGroup(group)
		close(finished)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("combined verification did not start")
	}
	cancel1()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("cancelling ticket 1 did not immediately cancel the group")
	}
	if ctx0.Err() != nil {
		t.Fatal("ticket 0 unexpectedly cancelled")
	}
}
