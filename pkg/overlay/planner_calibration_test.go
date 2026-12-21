package overlay

import (
	"testing"
)

func TestPlanSwarmDAG_CalibrationAndIncrementalOptions(t *testing.T) {
	dir := t.TempDir()
	writePlannerFile(t, dir, "go.mod", "module example.com/calibration\n\ngo 1.22\n")
	writePlannerFile(t, dir, "big/big.go", "package big\n\nfunc Large() {\n\tfirst()\n\tsecond()\n\tthird()\n}\n")

	plan, err := PlanSwarmDAG(dir, "calibrated plan", []string{"big"}, PlanOptions{
		Calibration: &CalibrationHint{
			RecommendedMaxLOC:       3,
			RecommendedMaxToolCalls: 17,
			RecommendTournament:     true,
		},
		PromoteIncremental:   true,
		VerifyTimeoutSeconds: 42.5,
	})
	if err != nil {
		t.Fatalf("PlanSwarmDAG: %v", err)
	}
	if !plan.PromoteIncremental {
		t.Error("PromoteIncremental = false, want true")
	}
	if plan.VerifyTimeoutSeconds != 42.5 {
		t.Errorf("VerifyTimeoutSeconds = %v, want 42.5", plan.VerifyTimeoutSeconds)
	}
	if len(plan.Workers) != 1 {
		t.Fatalf("Workers len = %d, want 1", len(plan.Workers))
	}
	worker := plan.Workers[0]
	if worker.MaxToolCalls != 17 {
		t.Errorf("MaxToolCalls = %d, want 17", worker.MaxToolCalls)
	}
	if worker.Strategy != "tournament" || worker.TournamentN != 2 {
		t.Errorf("tournament settings = %q/%d, want tournament/2", worker.Strategy, worker.TournamentN)
	}
}

func TestPlanSwarmDAG_CalibrationShrinksShardsByLOC(t *testing.T) {
	dir := t.TempDir()
	writePlannerFile(t, dir, "go.mod", "module example.com/calibration-shards\n\ngo 1.22\n")
	writePlannerFile(t, dir, "big/a.go", "package big\n\nfunc A() {}\n")
	writePlannerFile(t, dir, "big/b.go", "package big\n\nfunc B() {}\n")

	plan, err := PlanSwarmDAG(dir, "calibrated shards", []string{"big"}, PlanOptions{
		MaxFilesPerWorker: 3,
		Calibration:       &CalibrationHint{RecommendedMaxLOC: 4},
	})
	if err != nil {
		t.Fatalf("PlanSwarmDAG: %v", err)
	}
	if len(plan.Workers) != 2 {
		t.Fatalf("Workers len = %d, want 2 LOC-bounded workers: %+v", len(plan.Workers), plan.Workers)
	}
}
