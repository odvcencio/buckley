package tool

import (
	"fmt"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/tool/builtin"
)

func swarmRefs(i int) []string {
	return []string{
		fmt.Sprintf("task-%02d-0123456789abcdefghijk", i),
		fmt.Sprintf("report-%02d-0123456789abcdefghi", i),
		fmt.Sprintf("artifact-%02d-0123456789abcdefg", i),
	}
}

func swarmRunID(i int) string {
	return fmt.Sprintf("run-550e8400-e29b-41d4-a716-%012d", i)
}

func swarmTestData() map[string]any {
	decodedWorkers := make([]any, 64)
	for i := 0; i < 64; i++ {
		state := "completed"
		if i == 32 {
			state = "failed"
		}
		refs := swarmRefs(i)
		decodedWorkers[i] = map[string]any{"index": i, "run_id": swarmRunID(i), "state": state, "answer": " ans ", "summary": "ans", "error": fmt.Sprintf("diag-%d", i), "evidence_refs": []any{refs[0], refs[1], refs[2]}}
	}
	return map[string]any{"workers": decodedWorkers, "usage": map[string]any{"total": 64}}
}

func TestCompactSwarmData_Brief64BothCodecsNoMutation(t *testing.T) {
	decoded := swarmTestData()
	origSummary := decoded["workers"].([]any)[0].(map[string]any)["summary"]
	brief := builtin.CompactSwarmData(decoded, true)
	workers, ok := brief["workers"].([]map[string]any)
	if !ok || len(workers) != 64 {
		t.Fatalf("brief workers=%T len mismatch", brief["workers"])
	}
	for i, w := range workers {
		wantState := "completed"
		if i == 32 {
			wantState = "failed"
		}
		if w["run_id"] != swarmRunID(i) || w["index"] != i || w["state"] != wantState {
			t.Fatalf("worker %d = %v want state %s", i, w, wantState)
		}
		if _, bad := w["answer"]; bad {
			t.Fatalf("worker %d has answer", i)
		}
		if _, bad := w["summary"]; bad {
			t.Fatalf("worker %d has summary", i)
		}
		if _, bad := w["omitted"]; bad {
			t.Fatalf("worker %d has per-worker omitted", i)
		}
		if _, bad := w["evidence_ref"]; bad {
			t.Fatalf("worker %d has singular evidence_ref", i)
		}
		if got, want := fmt.Sprint(w["evidence_refs"]), fmt.Sprint(swarmRefs(i)); got != want {
			t.Fatalf("worker %d evidence_refs=%v want %v", i, got, want)
		}
	}
	if got := fmt.Sprint(brief["omitted"]); got != "[answer summary]" {
		t.Fatalf("group omitted=%v", brief["omitted"])
	}
	if brief["usage"] == nil {
		t.Fatal("usage not preserved")
	}
	if decoded["workers"].([]any)[0].(map[string]any)["summary"] != origSummary {
		t.Fatal("input mutated")
	}
	normal := builtin.CompactSwarmData(decoded, false)
	w0 := normal["workers"].([]any)[0].(map[string]any)
	if _, bad := w0["summary"]; bad {
		t.Fatalf("normal summary not deduped: %v", w0)
	}
	if w0["answer"] != " ans " || w0["error"] != "diag-0" {
		t.Fatalf("normal lost diagnostics: %v", w0)
	}
}

func TestToModelOutputWithLimit_SwarmBriefKeeps64IDsWithLongError(t *testing.T) {
	for _, useToon := range []bool{true, false} {
		SetResultEncoding(useToon)
		t.Cleanup(func() { SetResultEncoding(true) })
		decoded := swarmTestData()
		for _, dw := range decoded["workers"].([]any) {
			dw.(map[string]any)["answer"] = strings.Repeat("a", 5000)
		}
		r := &builtin.Result{Success: false, Error: strings.Repeat("e", 50000), Data: decoded}
		out, err := ToModelOutputWithLimit(r, DefaultModelOutputBytes)
		if err != nil {
			t.Fatal(err)
		}
		if len(out) > DefaultModelOutputBytes {
			t.Fatalf("toon=%v out too large %d", useToon, len(out))
		}
		for i := 0; i < 64; i++ {
			if !strings.Contains(out, swarmRunID(i)) {
				t.Fatalf("toon=%v missing %s in %q", useToon, swarmRunID(i), out)
			}
		}
		if !strings.Contains(out, "failed") {
			t.Fatalf("toon=%v missing failed middle worker state in %q", useToon, out)
		}
		if !strings.Contains(out, "evidence_refs") {
			t.Fatalf("toon=%v evidence_refs missing in %q", useToon, out)
		}
		for i := 0; i < 64; i++ {
			for _, ref := range swarmRefs(i) {
				if len(ref) != 29 {
					t.Fatalf("ref %q len=%d want 29", ref, len(ref))
				}
				if !strings.Contains(out, ref) {
					t.Fatalf("toon=%v missing evidence_refs entry %s in %q", useToon, ref, out)
				}
			}
		}
		if strings.Contains(out, "diag-0") {
			t.Fatal("brief should omit per-worker diagnostics/answers")
		}
	}
}

func TestCompactSwarmData_EmbeddedDuplicatePreservesDiagnostics(t *testing.T) {
	decoded := map[string]any{"workers": []any{map[string]any{"index": 0, "run_id": "run-0", "state": "completed", "answer": " ans ", "summary": "before\nans\ndiag ans after", "evidence_refs": []any{"notes.txt"}}}}
	out := builtin.CompactSwarmData(decoded, false)
	w := out["workers"].([]any)[0].(map[string]any)
	if w["summary"] != "before\ndiag ans after" {
		t.Fatalf("summary=%v", w["summary"])
	}
	if decoded["workers"].([]any)[0].(map[string]any)["summary"] != "before\nans\ndiag ans after" {
		t.Fatal("input mutated")
	}
}

func TestCompactSwarmData_SubstringAnswerPreservesDiagnostics(t *testing.T) {
	decoded := map[string]any{"workers": []any{
		map[string]any{"index": 0, "run_id": "run-0", "state": "completed", "answer": "ok", "summary": "tokens"},
		map[string]any{"index": 1, "run_id": "run-1", "state": "completed", "answer": "ok", "summary": "tokens\nok\nok tokens"},
		map[string]any{"index": 2, "run_id": "run-2", "state": "completed", "answer": "tokens", "summary": "ok tokens\ntokens\ndiag tokens"},
	}}
	out := builtin.CompactSwarmData(decoded, false)
	workers := out["workers"].([]any)
	want := []string{"tokens", "tokens\nok tokens", "ok tokens\ndiag tokens"}
	for i, w := range want {
		got := workers[i].(map[string]any)["summary"]
		if got != w {
			t.Fatalf("worker %d summary=%v want %q", i, got, w)
		}
	}
	orig := decoded["workers"].([]any)[1].(map[string]any)["summary"]
	if orig != "tokens\nok\nok tokens" {
		t.Fatalf("input mutated: %v", orig)
	}
}

func TestCompactSwarmData_NonSwarmUnchanged(t *testing.T) {
	in := map[string]any{"x": 1}
	if got := builtin.CompactSwarmData(in, true); got["x"] != 1 {
		t.Fatalf("%v", got)
	}
}
