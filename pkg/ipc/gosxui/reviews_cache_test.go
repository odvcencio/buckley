package gosxui

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeDecisionsLog(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadDecisionsCalibration_AppendAndCallerMutation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "decisions.jsonl")
	line1 := `{"gate":"review","choice":"deep","probabilities":{"deep":0.8},"cost":0.1}` + "\n"
	writeDecisionsLog(t, path, line1)
	v1, err := LoadDecisionsCalibration(path, 20)
	if err != nil || v1.TotalCalls != 1 {
		t.Fatalf("first load = %+v, %v", v1, err)
	}
	v1.ProbabilityAverages["deep"] = 999
	v1.Recent[0].Probabilities["deep"] = 999
	v1.Recent[0].Outcome = "mutated"
	v2, err := LoadDecisionsCalibration(path, 20)
	if err != nil || v2.TotalCalls != 1 || v2.ProbabilityAverages["deep"] == 999 || v2.Recent[0].Probabilities["deep"] == 999 || v2.Recent[0].Outcome == "mutated" {
		t.Fatalf("cached load mutated: %+v, %v", v2, err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"gate":"review","choice":"shallow","probabilities":{"shallow":0.7},"cost":0.2}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	v3, err := LoadDecisionsCalibration(path, 20)
	if err != nil || v3.TotalCalls != 2 {
		t.Fatalf("after append = %+v, %v", v3, err)
	}
}

func TestLoadDecisionsCalibration_RotateSameSizeAndTime(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "decisions.jsonl")
	a := `{"gate":"review","choice":"deep","cost":0.1}` + "\n"
	b := `{"gate":"review","choice":"deep","cost":0.9}` + "\n"
	if len(a) != len(b) {
		t.Fatalf("fixture lengths %d != %d", len(a), len(b))
	}
	writeDecisionsLog(t, path, a)
	v1, err := LoadDecisionsCalibration(path, 20)
	if err != nil || v1.TotalCostUSD != 0.1 {
		t.Fatalf("first = %+v, %v", v1, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	repl := filepath.Join(dir, "repl.jsonl")
	writeDecisionsLog(t, repl, b)
	if err := os.Chtimes(repl, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(repl, path); err != nil {
		t.Fatal(err)
	}
	v2, err := LoadDecisionsCalibration(path, 20)
	if err != nil || v2.TotalCostUSD != 0.9 {
		t.Fatalf("after rotate same size/time = %+v, %v", v2, err)
	}
}

func TestLoadDecisionsCalibration_Delete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "decisions.jsonl")
	writeDecisionsLog(t, path, `{"gate":"review","choice":"deep"}`+"\n")
	v1, err := LoadDecisionsCalibration(path, 20)
	if err != nil || v1.TotalCalls != 1 {
		t.Fatalf("first = %+v, %v", v1, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	v2, err := LoadDecisionsCalibration(path, 20)
	if err != nil || v2.TotalCalls != 0 {
		t.Fatalf("after delete = %+v, %v", v2, err)
	}
	_ = time.Now
}
