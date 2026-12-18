package skill

import (
	"fmt"
	"strings"
	"testing"
)

func TestRegistry_GetDescriptions_DirectFormattingAndLargeRegistry(t *testing.T) {
	registry := NewRegistry()
	if got := registry.GetDescriptions(); got != "" {
		t.Fatalf("empty registry descriptions = %q, want empty", got)
	}

	want := "# Available Skills\n\n" +
		"Lightweight triggers; full instructions load on activation. Use `activate_skill` when relevant; `/skill <name>` is the shortcut; phase tags auto-activate.\n\n" +
		"- alpha: first [auto-activates in plan phase]\n" +
		"- zeta: second\n\n" +
		"When a skill is active, follow its instructions precisely.\n"
	for _, item := range []*Skill{
		{Name: "zeta", Description: "second"},
		{Name: "alpha", Description: "first", Phase: "plan"},
	} {
		if err := registry.Register(item); err != nil {
			t.Fatal(err)
		}
	}
	if got := registry.GetDescriptions(); got != want {
		t.Fatalf("descriptions mismatch\n got: %q\nwant: %q", got, want)
	}

	large := NewRegistry()
	for i := 0; i < 1000; i++ {
		name := fmt.Sprintf("skill-%04d", i)
		if err := large.Register(&Skill{Name: name, Description: strings.Repeat("description ", 10)}); err != nil {
			t.Fatal(err)
		}
	}
	got := large.GetDescriptions()
	if !strings.HasPrefix(got, "# Available Skills\n\n") || !strings.HasSuffix(got, "When a skill is active, follow its instructions precisely.\n") {
		t.Fatal("large registry descriptions missing header or footer")
	}
}

func BenchmarkRegistryGetDescriptionsLarge(b *testing.B) {
	registry := NewRegistry()
	for i := 0; i < 1000; i++ {
		name := fmt.Sprintf("skill-%04d", i)
		if err := registry.Register(&Skill{Name: name, Description: strings.Repeat("description ", 10)}); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = registry.GetDescriptions()
	}
}
