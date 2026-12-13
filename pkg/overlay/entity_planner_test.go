package overlay

import (
	"slices"
	"strings"
	"testing"
)

func TestPlanEntitySlices_DecomposesMultiDeclFilesIntoEntityLocks(t *testing.T) {
	dir := t.TempDir()
	writePlannerFile(t, dir, "go.mod", "module example.com/entities\n\ngo 1.22\n")
	writePlannerFile(t, dir, "pkg/core/core.go", strings.Join([]string{
		"package core",
		"",
		"func One() int { return 1 }",
		"func Two() int { return 2 }",
		"func Three() int { return 3 }",
		"func Four() int { return 4 }",
		"",
	}, "\n"))
	writePlannerFile(t, dir, "pkg/app/app.go", strings.Join([]string{
		"package app",
		"",
		"import \"example.com/entities/pkg/core\"",
		"",
		"func Run() int { return core.One() + core.Two() }",
		"",
	}, "\n"))

	plan, err := PlanEntitySlices(dir, "refactor core entities", []string{"pkg"}, PlanOptions{
		Model:                "openrouter/meta/muse-ember-1.1:free",
		MaxConcurrency:       4,
		MaxEntitiesPerWorker: 2,
		AutoVerify:           true,
	})
	if err != nil {
		t.Fatalf("PlanEntitySlices: %v", err)
	}
	if len(plan.Waves) != 2 {
		t.Fatalf("Waves len = %d, want 2: %+v", len(plan.Waves), plan.Waves)
	}
	if len(plan.Waves[0]) != 2 || len(plan.Waves[1]) != 1 {
		t.Fatalf("unexpected entity wave counts: %+v", plan.Waves)
	}
	byID := map[string]PlannedWorker{}
	for _, w := range plan.Workers {
		byID[w.ID] = w
	}
	var wave0Resources []string
	for _, id := range plan.Waves[0] {
		w := byID[id]
		if !strings.Contains(w.InitialTask, "edit_decl") {
			t.Errorf("worker %s missing entity edit hint: %q", id, w.InitialTask)
		}
		wave0Resources = append(wave0Resources, w.Resources...)
	}
	for _, want := range []string{
		"pkg/core/core.go::decl:One",
		"pkg/core/core.go::decl:Two",
		"pkg/core/core.go::decl:Three",
		"pkg/core/core.go::decl:Four",
	} {
		if !slices.Contains(wave0Resources, want) {
			t.Errorf("missing entity resource %q in %v", want, wave0Resources)
		}
	}
	appWorker := byID[plan.Waves[1][0]]
	if !slices.Equal(appWorker.Resources, []string{"pkg/app/app.go"}) {
		t.Errorf("single-decl file should keep whole-file resource, got %v", appWorker.Resources)
	}
}
