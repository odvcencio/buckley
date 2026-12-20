package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEusociaEmitTargetAX_BuckleySwarmAndWorkers(t *testing.T) {
	dir := t.TempDir()
	eusPath := filepath.Join(dir, "swarm_ax.eus")
	src := `swarm "ax_demo" {
  model = "openai/gpt-6-luna"
  isolation = "cell"
  egress = "gateway"
  network_allowlist = ["api.openai.com"]
  secrets = ["OPENAI_API_KEY"]

  worker "lint" {
    resources = ["pkg/example"]
    verification_command = "go vet ./pkg/example"
    initial_task = "Lint pkg/example"
  }

  worker "fix" {
    depends_on = ["lint"]
    resources = ["pkg/example/fix.go"]
    initial_task = "Fix pkg/example"
  }
}
`
	if err := os.WriteFile(eusPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errBuf bytes.Buffer
	if err := runEusociaCLI([]string{"emit", "--target", "ax", eusPath}, &out, &errBuf); err != nil {
		t.Fatalf("runEusociaCLI emit --target ax failed: %v (stderr: %s)", err, errBuf.String())
	}
	got := out.String()
	for _, want := range []string{
		"apiVersion: ax.io/v1alpha1",
		"kind: Gateway",
		`name: "swarm-ax-gateway"`,
		`"api.openai.com"`,
		`"OPENAI_API_KEY"`,
		"kind: SandboxTemplate",
		`isolation: "cell"`,
		`gateway: "swarm-ax-gateway"`,
		"kind: Workflow",
		`kind: "buckley.worker"`,
		`model: "openai/gpt-6-luna"`,
		`task: "Lint pkg/example"`,
		`verifyCommand: "go vet ./pkg/example"`,
		`- "pkg/example"`,
		`dependsOn:`,
		`- "root.ax_demo.lint"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("emitted AX YAML missing %q:\n%s", want, got)
		}
	}
}
