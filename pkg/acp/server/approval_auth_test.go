package server

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"m31labs.dev/buckley/pkg/coordination/security"
	acppb "m31labs.dev/buckley/pkg/acp/proto"
)

func TestApproveAndRejectToolExecution_ChecksOwnerAndPreservesPending(t *testing.T) {
	srv := &Server{
		pendingApprovals: make(map[string]*PendingApproval),
		contextHandles:   make(map[string]*ContextHandleData),
	}
	ch := make(chan ApprovalResult, 1)
	srv.pendingApprovals["exec-1"] = &PendingApproval{
		ExecutionID: "exec-1",
		AgentID:     "agent-owner",
		ResultChan:  ch,
	}

	otherCtx := security.ContextWithClaims(context.Background(), &security.Claims{AgentID: "agent-other"})
	if _, err := srv.ApproveToolExecution(otherCtx, &acppb.ToolApproval{ExecutionId: "exec-1"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied for mismatched caller on approve, got %v", err)
	}
	if _, err := srv.RejectToolExecution(otherCtx, &acppb.ToolRejection{ExecutionId: "exec-1"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied for mismatched caller on reject, got %v", err)
	}

	srv.pendingApprovalMux.RLock()
	_, stillPresent := srv.pendingApprovals["exec-1"]
	srv.pendingApprovalMux.RUnlock()
	if !stillPresent {
		t.Fatal("denied approval must remain pending")
	}

	ownerCtx := security.ContextWithClaims(context.Background(), &security.Claims{AgentID: "agent-owner"})
	if _, err := srv.ApproveToolExecution(ownerCtx, &acppb.ToolApproval{ExecutionId: "exec-1"}); err != nil {
		t.Fatalf("expected owner approval to succeed, got %v", err)
	}
}

func TestCreateContextHandle_EnforcesBounds(t *testing.T) {
	srv := &Server{contextHandles: make(map[string]*ContextHandleData)}
	oversized := make([]byte, maxContextHandleBytes+1)
	if _, err := srv.CreateContextHandle(context.Background(), &acppb.ContextHandleRequest{Type: "blob", Data: oversized}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument for oversized context handle, got %v", err)
	}
	for i := 0; i < maxContextHandles+10; i++ {
		if _, err := srv.CreateContextHandle(context.Background(), &acppb.ContextHandleRequest{Type: "blob", Data: []byte("ok")}); err != nil {
			t.Fatalf("CreateContextHandle %d: %v", i, err)
		}
	}
	srv.contextHandleMux.RLock()
	count := len(srv.contextHandles)
	srv.contextHandleMux.RUnlock()
	if count > maxContextHandles {
		t.Fatalf("contextHandles exceeded cap: got %d, max %d", count, maxContextHandles)
	}
}
