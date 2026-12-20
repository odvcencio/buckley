package rlm

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"m31labs.dev/buckley/pkg/rules"
)

func TestBatchDispatcherApplyRolePermissions(t *testing.T) {
	allowed := []string{"read_file", "write_file", "run_shell"}

	t.Run("nil engine preserves default permissions", func(t *testing.T) {
		got := (&BatchDispatcher{}).applyRolePermissions("standard", allowed)
		if !reflect.DeepEqual(got, allowed) {
			t.Fatalf("applyRolePermissions() = %v, want %v", got, allowed)
		}
	})

	t.Run("evaluation error denies all tools", func(t *testing.T) {
		// An empty Engine has no compiled policy domains, so evaluation fails.
		dispatcher := &BatchDispatcher{engine: &rules.Engine{}}
		if got := dispatcher.applyRolePermissions("standard", allowed); len(got) != 0 {
			t.Fatalf("applyRolePermissions() = %v, want no tools", got)
		}
	})

	t.Run("no matching rule denies all tools", func(t *testing.T) {
		overrideDir := t.TempDir()
		policy := `rule OtherRole priority 10 {
    when {
        role == "other"
    }
    then OtherTools {
        action: "restrict",
        can_write: false,
        can_shell: false,
    }
}
`
		if err := os.WriteFile(filepath.Join(overrideDir, "role_permissions.arb"), []byte(policy), 0600); err != nil {
			t.Fatalf("write policy override: %v", err)
		}
		engine, err := rules.NewEngine(rules.WithUserOverrides(overrideDir))
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		dispatcher := &BatchDispatcher{engine: engine}
		if got := dispatcher.applyRolePermissions("standard", allowed); len(got) != 0 {
			t.Fatalf("applyRolePermissions() = %v, want no tools", got)
		}
	})

	t.Run("matched policy filters tools", func(t *testing.T) {
		engine, err := rules.NewEngine()
		if err != nil {
			t.Fatalf("NewEngine: %v", err)
		}
		dispatcher := &BatchDispatcher{engine: engine}
		got := dispatcher.applyRolePermissions("standard", allowed)
		want := []string{"read_file", "write_file"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("applyRolePermissions() = %v, want %v", got, want)
		}
	})
}
