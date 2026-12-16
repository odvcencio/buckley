package overlay

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writePlannerFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPlanSwarmDAG_GoPackageWaves(t *testing.T) {
	dir := t.TempDir()
	writePlannerFile(t, dir, "go.mod", "module example.com/plan\n\ngo 1.22\n")
	writePlannerFile(t, dir, "pkg/a/a.go", "package a\n\nfunc Base() int { return 1 }\n")
	writePlannerFile(t, dir, "pkg/a/a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestBase(t *testing.T) {\n\tif Base() != 1 {\n\t\tt.Fatal(\"bad\")\n\t}\n}\n")
	writePlannerFile(t, dir, "pkg/b/b.go", "package b\n\nimport \"example.com/plan/pkg/a\"\n\nfunc MidB() int { return a.Base() + 1 }\n")
	writePlannerFile(t, dir, "pkg/c/c.go", "package c\n\nimport \"example.com/plan/pkg/a\"\n\nfunc MidC() int { return a.Base() + 2 }\n")
	writePlannerFile(t, dir, "cmd/app/main.go", "package main\n\nimport (\n\t\"example.com/plan/pkg/b\"\n\t\"example.com/plan/pkg/c\"\n)\n\nfunc main() { _ = b.MidB() + c.MidC() }\n")

	plan, err := PlanSwarmDAG(dir, "update Base return value", []string{"pkg", "cmd"}, PlanOptions{
		Model:             "openrouter/meta/muse-ember-1.1:free",
		MaxConcurrency:    4,
		MaxFilesPerWorker: 3,
		AutoVerify:        true,
	})
	if err != nil {
		t.Fatalf("PlanSwarmDAG: %v", err)
	}
	if plan.Action != "swarm" || !plan.Overlay || !plan.Hydrate {
		t.Fatalf("unexpected plan header: %+v", plan)
	}
	if len(plan.Waves) != 3 {
		t.Fatalf("Waves len = %d, want 3: %+v", len(plan.Waves), plan.Waves)
	}
	if len(plan.Waves[0]) != 1 || len(plan.Waves[1]) != 2 || len(plan.Waves[2]) != 1 {
		t.Fatalf("unexpected wave cardinalities: %+v", plan.Waves)
	}

	byID := map[string]PlannedWorker{}
	for _, w := range plan.Workers {
		byID[w.ID] = w
		if !w.Hydrate {
			t.Errorf("worker %s Hydrate = false", w.ID)
		}
		if !strings.Contains(w.InitialTask, "update Base return value") {
			t.Errorf("worker %s missing goal in InitialTask: %q", w.ID, w.InitialTask)
		}
	}

	wBase := byID[plan.Waves[0][0]]
	if len(wBase.DependsOn) != 0 {
		t.Errorf("wave 0 worker DependsOn = %v, want none", wBase.DependsOn)
	}
	if !strings.Contains(wBase.VerificationCommand, "go test ./pkg/a") {
		t.Errorf("wave 0 VerificationCommand = %q, want go test ./pkg/a", wBase.VerificationCommand)
	}

	for _, midID := range plan.Waves[1] {
		wMid := byID[midID]
		if !slices.Equal(wMid.DependsOn, []string{wBase.ID}) {
			t.Errorf("wave 1 worker %s DependsOn = %v, want [%s]", midID, wMid.DependsOn, wBase.ID)
		}
	}

	wApp := byID[plan.Waves[2][0]]
	for _, midID := range plan.Waves[1] {
		if !slices.Contains(wApp.DependsOn, midID) {
			t.Errorf("wave 2 worker %s DependsOn = %v, want %s", wApp.ID, wApp.DependsOn, midID)
		}
	}
}

func TestPlanSwarmDAG_ShardsLargeDirAndHandlesCycles(t *testing.T) {
	dir := t.TempDir()
	writePlannerFile(t, dir, "go.mod", "module example.com/cycle\n\ngo 1.22\n")
	for _, name := range []string{"f1.go", "f2.go", "f3.go", "f4.go", "f5.go"} {
		writePlannerFile(t, dir, "big/"+name, "package big\n\nfunc F_"+strings.TrimSuffix(name, ".go")+"() {}\n")
	}
	plan, err := PlanSwarmDAG(dir, "refactor big", []string{"big"}, PlanOptions{MaxFilesPerWorker: 2})
	if err != nil {
		t.Fatalf("PlanSwarmDAG shard: %v", err)
	}
	if len(plan.Waves) != 1 || len(plan.Workers) != 3 {
		t.Fatalf("sharded plan = %+v, want 1 wave with 3 workers", plan)
	}

	dirCycle := t.TempDir()
	writePlannerFile(t, dirCycle, "go.mod", "module example.com/c\n\ngo 1.22\n")
	writePlannerFile(t, dirCycle, "x/x.go", "package x\n\nimport _ \"example.com/c/y\"\n")
	writePlannerFile(t, dirCycle, "y/y.go", "package y\n\nimport _ \"example.com/c/x\"\n")
	cyclePlan, err := PlanSwarmDAG(dirCycle, "break cycle", []string{"x", "y"}, PlanOptions{MaxFilesPerWorker: 1})
	if err != nil {
		t.Fatalf("PlanSwarmDAG cycle: %v", err)
	}
	if len(cyclePlan.Workers) != 2 || len(cyclePlan.Waves) != 1 {
		t.Fatalf("cycle plan = %+v, want 1 collapsed SCC wave with 2 workers", cyclePlan)
	}
}

func TestPlanSwarmDAG_SweetSpotDefaults(t *testing.T) {
	dir := t.TempDir()
	writePlannerFile(t, dir, "go.mod", "module example.com/sweet\n\ngo 1.22\n")
	for _, pkg := range []string{"a", "b", "c", "d"} {
		writePlannerFile(t, dir, "pkg/"+pkg+"/"+pkg+".go", "package "+pkg+"\n\nfunc Fn() int { return 1 }\n")
	}

	writePlan, err := PlanSwarmDAG(dir, "update pkgs", []string{"pkg"}, PlanOptions{})
	if err != nil {
		t.Fatalf("PlanSwarmDAG overlay: %v", err)
	}
	if writePlan.ExecutionMode != "inproc" || writePlan.VerifyMode != "standard" ||
		writePlan.MaxConcurrency != 8 || writePlan.MinConcurrency != 4 ||
		writePlan.MaxVerifyConcurrency != 3 || !writePlan.Elastic || writePlan.MinFreeMemMB != 1536 {
		t.Fatalf("unexpected overlay sweet-spot defaults: %+v", writePlan)
	}

	reconPlan, err := PlanSwarmDAG(dir, "audit pkgs", []string{"pkg"}, PlanOptions{
		Profile:   "recon",
		Isolation: "none",
	})
	if err != nil {
		t.Fatalf("PlanSwarmDAG recon: %v", err)
	}
	if reconPlan.ExecutionMode != "inproc" || reconPlan.VerifyMode != "" ||
		reconPlan.MaxConcurrency != 32 || reconPlan.MinConcurrency != 8 ||
		reconPlan.MaxVerifyConcurrency != 0 || !reconPlan.Elastic || reconPlan.MinFreeMemMB != 1536 {
		t.Fatalf("unexpected recon sweet-spot defaults: %+v", reconPlan)
	}
}
