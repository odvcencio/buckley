package security

import (
	"context"
	"testing"
)

func TestClaimsContext_RoundTrip(t *testing.T) {
	t.Parallel()

	if claims, ok := ClaimsFromContext(context.Background()); ok || claims != nil {
		t.Fatalf("ClaimsFromContext(empty) = (%v, %v), want (nil, false)", claims, ok)
	}

	want := &Claims{
		AgentID:      "agent-1",
		Capabilities: []string{"code_execution", "file_read"},
	}
	ctx := ContextWithClaims(context.Background(), want)
	got, ok := ClaimsFromContext(ctx)
	if !ok {
		t.Fatal("ClaimsFromContext() ok = false, want true")
	}
	if got != want {
		t.Fatalf("ClaimsFromContext() = %+v, want %+v", got, want)
	}
}
