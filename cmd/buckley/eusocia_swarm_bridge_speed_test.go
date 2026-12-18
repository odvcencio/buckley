package main

import (
	"reflect"
	"testing"
)

type bridgeWorkerFixture struct {
	Evidence []string `json:"evidence_refs"`
	Changed  []string `json:"changed_files"`
	Fallback []string `json:"partial_files"`
}

func TestEusSwarmWorkerFieldRefsDecoded(t *testing.T) {
	workers := []any{
		map[string]any{"evidence_refs": []any{"one", "two"}, "changed_files": []any{"a.go"}},
		map[string]any{"evidence": "three", "partial_files": []any{"b.go"}},
	}
	if got, want := eusSwarmWorkerFieldRefsDecoded(workers, "evidence_refs", "evidence"), []string{"one", "two", "three"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("evidence refs = %#v, want %#v", got, want)
	}
	if got, want := eusSwarmWorkerFieldRefsDecoded(workers, "changed_files", "partial_files"), []string{"a.go", "b.go"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("changed refs = %#v, want %#v", got, want)
	}
	if got := eusSwarmWorkerFieldRefsDecoded([]any{}, "evidence_refs"); got != nil {
		t.Fatalf("empty worker list refs = %#v, want nil", got)
	}
}

func TestEusSwarmWorkerFieldRefsTaggedStruct(t *testing.T) {
	workers := []bridgeWorkerFixture{{Evidence: []string{"proof"}, Fallback: []string{"fallback.go"}}}
	decoded, ok := eusSwarmJSONAny(workers)
	if !ok {
		t.Fatal("failed to decode tagged worker structs")
	}
	if got, want := eusSwarmWorkerFieldRefsDecoded(decoded, "evidence_refs"), []string{"proof"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("evidence refs = %#v, want %#v", got, want)
	}
	if got, want := eusSwarmWorkerFieldRefsDecoded(decoded, "changed_files", "partial_files"), []string{"fallback.go"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("fallback refs = %#v, want %#v", got, want)
	}
}

func TestEusSwarmWorkerFieldRefsNumbersAndEmptyFields(t *testing.T) {
	workers := []any{map[string]any{"evidence_refs": []any{1, "", 2}, "changed_files": []any{}}}
	if got, want := eusSwarmWorkerFieldRefsDecoded(workers, "evidence_refs"), []string{"1", "2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("numeric evidence refs = %#v, want %#v", got, want)
	}
	if got := eusSwarmWorkerFieldRefsDecoded(workers, "changed_files", "partial_files"); got != nil {
		t.Fatalf("empty changed refs = %#v, want nil", got)
	}
}

func BenchmarkEusSwarmWorkerFieldRefsDecoded(b *testing.B) {
	workers := []any{
		map[string]any{"evidence_refs": []any{"one", "two"}, "changed_files": []any{"a.go"}},
		map[string]any{"evidence": "three", "partial_files": []any{"b.go"}},
	}
	decoded, ok := eusSwarmJSONAny(workers)
	if !ok {
		b.Fatal("failed to decode workers")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		eusSwarmWorkerFieldRefsDecoded(decoded, "evidence_refs", "evidence")
		eusSwarmWorkerFieldRefsDecoded(decoded, "changed_files", "partial_files")
	}
}

func BenchmarkEusSwarmWorkerFieldRefsRoundTrip(b *testing.B) {
	workers := []any{
		map[string]any{"evidence_refs": []any{"one", "two"}, "changed_files": []any{"a.go"}},
		map[string]any{"evidence": "three", "partial_files": []any{"b.go"}},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		eusSwarmWorkerFieldRefs(workers, "evidence_refs", "evidence")
		eusSwarmWorkerFieldRefs(workers, "changed_files", "partial_files")
	}
}
