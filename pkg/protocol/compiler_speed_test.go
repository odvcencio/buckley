package protocol

import (
	"reflect"
	"testing"
)

func TestSelectTools_PrefersAvailableUniqueToolsAndFillsInSortedOrder(t *testing.T) {
	got := selectTools(
		[]string{"zeta", "alpha", "beta", "alpha"}, nil,
		[]string{"missing", "beta", "beta", "zeta"}, 3,
	)
	want := []string{"beta", "zeta", "alpha"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("selectTools() = %v, want %v", got, want)
	}
	if got := selectTools([]string{"c", "b", "a"}, nil, []string{"b", "missing"}, 1); !reflect.DeepEqual(got, []string{"b"}) {
		t.Fatalf("limited selectTools() = %v, want [b]", got)
	}
	if got := selectTools([]string{"b", "a"}, nil, nil, 5); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("short input selectTools() = %v, want [a b]", got)
	}
}

func BenchmarkSelectToolsSmall(b *testing.B) {
	tools := []string{"read_file", "find_files", "exec_program", "run_tests", "write_file", "git_diff"}
	preferred := []string{"read_file", "run_tests", "missing"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = selectTools(tools, nil, preferred, 3)
	}
}

func BenchmarkSelectToolsSmallNoPreferred(b *testing.B) {
	tools := []string{"read_file", "find_files", "exec_program", "run_tests", "write_file", "git_diff"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = selectTools(tools, nil, nil, 3)
	}
}
