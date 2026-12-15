package experiment

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCommandCriterionDeadlineBoundsInheritedPipes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	got := EvaluateCriteria(ctx, t.TempDir(), "", strings.Repeat("source evidence", 10000), []SuccessCriterion{{ID: 1, Type: CriterionCommand, Target: "sleep 2 & wait"}})
	if len(got) != 1 || got[0].Passed || got[0].Details == "" {
		t.Fatalf("timed-out verifier did not fail explicitly: %+v", got)
	}
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("verifier deadline waited for inherited pipes: %s", elapsed)
	}
}

func TestCappedWriterBoundsCapturedOutput(t *testing.T) {
	w := newCappedWriter(8)
	n, err := w.Write([]byte("hello world, this keeps going"))
	if err != nil {
		t.Fatal(err)
	}
	if n != len("hello world, this keeps going") {
		t.Fatalf("Write reported %d bytes consumed, want full input drained", n)
	}
	if got := w.String(); got != "hello wo" || len(w.Bytes()) != 8 {
		t.Fatalf("captured %q (%d bytes), want first 8 bytes only", got, len(w.Bytes()))
	}
	if !w.Truncated() {
		t.Fatal("expected Truncated after exceeding limit")
	}
	// Further writes are drained but never grow the buffer.
	if _, err := w.Write([]byte("more")); err != nil {
		t.Fatal(err)
	}
	if len(w.Bytes()) != 8 {
		t.Fatalf("buffer grew past limit to %d bytes", len(w.Bytes()))
	}

	under := newCappedWriter(16)
	if _, err := under.Write([]byte("short")); err != nil {
		t.Fatal(err)
	}
	if under.Truncated() || under.String() != "short" {
		t.Fatalf("under-limit writer: truncated=%v content=%q", under.Truncated(), under.String())
	}
}

func TestWithDefaultTimeoutBoundsOnlyDeadlineLessContexts(t *testing.T) {
	ctx, cancel := withDefaultTimeout(context.Background(), 50*time.Millisecond)
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 50*time.Millisecond {
		t.Fatalf("deadline-less context not bounded: ok=%v deadline=%v", ok, deadline)
	}
	cancel()

	callerCtx, callerCancel := context.WithTimeout(context.Background(), time.Hour)
	defer callerCancel()
	want, _ := callerCtx.Deadline()
	gotCtx, cancel := withDefaultTimeout(callerCtx, 50*time.Millisecond)
	defer cancel()
	got, _ := gotCtx.Deadline()
	if !got.Equal(want) {
		t.Fatalf("caller deadline overridden: got %v, want %v", got, want)
	}

	nilCtx, cancel := withDefaultTimeout(nil, time.Second)
	defer cancel()
	if _, ok := nilCtx.Deadline(); !ok {
		t.Fatal("nil context did not gain a default deadline")
	}
}

func TestCommandCriterionBoundsCapturedOutput(t *testing.T) {
	start := time.Now()
	got := EvaluateCriteria(context.Background(), t.TempDir(), "", "", []SuccessCriterion{{ID: 1, Type: CriterionCommand, Target: "head -c 3000000 /dev/zero | tr '\\000' 'x'"}})
	if len(got) != 1 || !got[0].Passed {
		t.Fatalf("runaway-output command should still complete: %+v", got)
	}
	if len(got[0].Details) > 803 {
		t.Fatalf("details not bounded: %d bytes", len(got[0].Details))
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("runaway-output command took too long: %s", elapsed)
	}
}

func TestCommandCriteriaReceiveExactOutputAsData(t *testing.T) {
	root := t.TempDir()
	payload := "  literal \\n\n$(touch SHOULD_NOT_EXIST); `touch SHOULD_NOT_EXIST`\n\x00end  "
	if err := os.WriteFile(filepath.Join(root, "expected.bin"), []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []CriterionType{CriterionCommand, CriterionTestPass} {
		got := EvaluateCriteria(context.Background(), root, "", payload, []SuccessCriterion{{ID: 1, Type: kind, Target: "cmp - expected.bin"}})
		if len(got) != 1 || !got[0].Passed {
			t.Errorf("%s did not receive exact stdin bytes: %+v", kind, got)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "SHOULD_NOT_EXIST")); !os.IsNotExist(err) {
		t.Fatal("model output was executed instead of passed as data")
	}
	got := EvaluateCriteria(context.Background(), root, "", strings.Repeat(payload, 20000), []SuccessCriterion{{ID: 1, Type: CriterionCommand, Target: "true"}})
	if len(got) != 1 || !got[0].Passed {
		t.Fatalf("command that ignores stdin failed: %+v", got)
	}
}

func TestSourceOutputCommandCriteriaGateVerifiedWinner(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("Go is required to build the trusted verifier fixture")
	}
	checker := filepath.Join(t.TempDir(), "source checker")
	if output, err := exec.Command("go", "build", "-o", checker, "testdata/sourcecheck/main.go").CombinedOutput(); err != nil {
		t.Fatalf("build trusted checker: %v\n%s", err, output)
	}
	goldPath, err := filepath.Abs("testdata/sourcecheck/gold.json")
	if err != nil {
		t.Fatal(err)
	}
	gold, err := os.ReadFile(goldPath)
	if err != nil {
		t.Fatal(err)
	}
	live, err := os.ReadFile("testdata/sourcecheck/glm53-output.json")
	if err != nil {
		t.Fatal(err)
	}
	mutate := func(change func([]map[string]any) []map[string]any) string {
		var rows []map[string]any
		if err := json.Unmarshal(gold, &rows); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(change(rows))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	shellQuote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	command := shellQuote(checker) + " " + shellQuote(goldPath)
	for _, tc := range []struct {
		name, output string
		pass         bool
	}{
		{"complete evidence", string(gold), true},
		{"retained live GLM output", string(live), true},
		{"different row order", mutate(func(r []map[string]any) []map[string]any { r[0], r[3] = r[3], r[0]; return r }), true},
		{"wrong citation", mutate(func(r []map[string]any) []map[string]any { r[0]["start_line"] = 52; return r }), false},
		{"altered literal", mutate(func(r []map[string]any) []map[string]any { r[2]["quote"] = "a paraphrase"; return r }), false},
		{"missing item", mutate(func(r []map[string]any) []map[string]any { return r[:3] }), false},
		{"duplicate item", mutate(func(r []map[string]any) []map[string]any { r[1] = r[0]; return r }), false},
		{"unrequested item", mutate(func(r []map[string]any) []map[string]any { r[0]["item"] = "unexpected"; return r }), false},
		{"unchecked field", mutate(func(r []map[string]any) []map[string]any { r[0]["conclusion"] = "unchecked claim"; return r }), false},
		{"trailing prose", string(gold) + "all verified", false},
		{"duplicate JSON field", strings.Replace(string(gold), `"item":"array"`, `"Item":"wrong","item":"array"`, 1), false},
		{"empty output", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := NewStore(setupTestDB(t))
			exp := &Experiment{ID: "source-output", Name: "source output", Task: Task{Prompt: "read and extract"}, Variants: []Variant{{ID: "v", Name: "worker", ModelID: "modern-model"}}, Criteria: []SuccessCriterion{{Name: "trusted source checker", Type: CriterionCommand, Target: command, Weight: 1}}}
			if err := store.CreateExperiment(exp); err != nil {
				t.Fatal(err)
			}
			if err := store.SaveRun(&Run{ID: "r", ExperimentID: exp.ID, VariantID: "v", Status: RunCompleted, Output: tc.output}); err != nil {
				t.Fatal(err)
			}
			evals := EvaluateCriteria(context.Background(), t.TempDir(), "", tc.output, exp.Criteria)
			if len(evals) != 1 || evals[0].Passed != tc.pass || evals[0].Details == "" {
				t.Fatalf("checker verdict=%+v, want pass=%v", evals, tc.pass)
			}
			if err := store.ReplaceEvaluations("r", evals); err != nil {
				t.Fatal(err)
			}
			report, err := NewComparator(store).Compare(exp)
			if err != nil {
				t.Fatal(err)
			}
			if report.Variants[0].Verified != tc.pass || report.Rankings[0].Winner != tc.pass {
				t.Fatalf("verification did not gate winner: %+v", report)
			}
		})
	}
}

func TestSourceOutputGoldenRowsMatchRepository(t *testing.T) {
	var rows []struct {
		Item, Path, Quote string
		StartLine         int `json:"start_line"`
		EndLine           int `json:"end_line"`
	}
	data, err := os.ReadFile("testdata/sourcecheck/gold.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		data, err := os.ReadFile(filepath.Join("..", "..", row.Path))
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(data), "\n")
		if row.StartLine < 1 || row.EndLine < row.StartLine || row.EndLine > len(lines) || !strings.Contains(strings.Join(lines[row.StartLine-1:row.EndLine], "\n"), row.Quote) {
			t.Errorf("gold item %s no longer matches the cited source", row.Item)
		}
	}
}
