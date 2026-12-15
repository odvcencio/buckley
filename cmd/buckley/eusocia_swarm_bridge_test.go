package main

import (
	"context"
	"os"
	"testing"

	eusocia "github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/target/local"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestEusociaSwarmSession_InjectsSharedScratchAndCleansUp(t *testing.T) {
	sess := newEusociaSwarmSession(nil)
	if sess == nil {
		t.Fatal("newEusociaSwarmSession returned nil")
	}
	dir1, ns1 := sess.ensureSharedScratch()
	if dir1 == "" || ns1 == "" {
		sess.Close()
		t.Fatalf("ensureSharedScratch = (%q, %q), want non-empty", dir1, ns1)
	}
	if _, err := os.Stat(dir1); err != nil {
		sess.Close()
		t.Fatalf("expected shared scratch dir %q to exist: %v", dir1, err)
	}
	p1 := sess.withSharedScratchParams(map[string]any{"model": "m1"})
	p2 := sess.withSharedScratchParams(map[string]any{"model": "m1", "scratch_namespace": "run_x"})
	if p1["scratch_dir"] != dir1 || p2["scratch_dir"] != dir1 {
		sess.Close()
		t.Fatalf("expected shared scratch_dir %q in both runs, got %v / %v", dir1, p1["scratch_dir"], p2["scratch_dir"])
	}
	if p1["scratch_namespace"] != ns1 || p2["scratch_namespace"] != "run_x" {
		sess.Close()
		t.Fatalf("unexpected scratch_namespace: p1=%v p2=%v", p1["scratch_namespace"], p2["scratch_namespace"])
	}
	dry := sess.withSharedScratchParams(map[string]any{"dry_run": true})
	if _, has := dry["scratch_dir"]; has {
		sess.Close()
		t.Fatalf("dry_run should not inject scratch_dir, got %v", dry)
	}
	disabled := sess.withSharedScratchParams(map[string]any{"scratch": false})
	if _, has := disabled["scratch_dir"]; has {
		sess.Close()
		t.Fatalf("scratch=false should not inject scratch_dir, got %v", disabled)
	}
	sess.Close()
	if _, err := os.Stat(dir1); !os.IsNotExist(err) {
		t.Fatalf("expected Close() to remove %q, stat err = %v", dir1, err)
	}
}

func TestBuckleySwarmNodeHandler_SetsPipelineScratchNamespace(t *testing.T) {
	var capturedParams map[string]any
	handler := newBuckleySwarmNodeHandler(t.TempDir(), func(_ context.Context, _ string, params map[string]any) (*builtin.Result, error) {
		capturedParams = params
		return &builtin.Result{Success: true, Data: map[string]any{"summary": "ok"}}, nil
	}, false)

	node := eusocia.Node{
		ID:   "root.plan.recon",
		Kind: eusocia.KindRef{Name: "swarm"},
		Config: []eusocia.Attribute{
			{Name: "model", Value: eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "m1"}}},
		},
	}
	child := eusocia.Node{
		ID:   "root.plan.recon.scout",
		Kind: eusocia.KindRef{Name: "worker"},
		Config: []eusocia.Attribute{
			{Name: "initial_task", Value: eusocia.Expr{Kind: eusocia.ExprLiteral, Literal: &eusocia.Value{Kind: eusocia.ValueString, String: "map pkg"}}},
		},
	}

	resp, err := handler(context.Background(), local.NodeRequest{
		RunID:      "run_eus_ns_42",
		Node:       &node,
		ChildNodes: []eusocia.Node{child},
	})
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	if resp.Status != "ok" {
		t.Fatalf("resp.Status = %q, want ok", resp.Status)
	}
	if got := capturedParams["scratch_namespace"]; got != "run_eus_ns_42" {
		t.Fatalf("capturedParams[scratch_namespace] = %v, want run_eus_ns_42", got)
	}
}
