package eusocia

import (
	"strings"
	"testing"
)

func TestCompileEUS_RejectsMultipleTopLevelSwarms(t *testing.T) {
	src := `
swarm "alpha" {
  worker "a" {
    initial_task = "work alpha"
    resources = ["a.go"]
  }
}

swarm "beta" {
  worker "b" {
    initial_task = "work beta"
    resources = ["b.go"]
  }
}
`
	if _, err := CompileSwarm("multi.eus", []byte(src), CompileOptions{}); err == nil {
		t.Fatalf("expected CompileSwarm to reject multiple top-level swarm blocks")
	} else if !strings.Contains(err.Error(), "multiple swarm") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestCompileEUS_SingleSwarmSucceeds(t *testing.T) {
	src := `
swarm "solo" {
  worker "a" {
    initial_task = "work a"
    resources = ["a.go"]
  }
  worker "b" {
    initial_task = "work b"
    resources = ["b.go"]
  }
}
`
	res, err := CompileSwarm("solo.eus", []byte(src), CompileOptions{})
	if err != nil {
		t.Fatalf("CompileSwarm single swarm failed: %v", err)
	}
	if !res.HasSwarm {
		t.Fatalf("expected HasSwarm=true")
	}
}
