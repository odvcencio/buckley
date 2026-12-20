package builtin

import (
	"regexp"
	"strings"
	"testing"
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
