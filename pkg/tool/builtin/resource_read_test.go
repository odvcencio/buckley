package builtin

import (
	"context"
	"testing"
)

type testResourceProvider struct {
	value string
	err   error
	got   ResourceURI
}

func (p *testResourceProvider) ReadResource(_ context.Context, u ResourceURI) (string, error) {
	p.got = u
	return p.value, p.err
}

func TestResourceReadPagingAndAuthorizationError(t *testing.T) {
	p := &testResourceProvider{value: "abcdefgh"}
	tool := &ResourceReadTool{Provider: p}
	r, err := tool.Execute(map[string]any{"uri": "skill://guide", "offset": 2, "limit": 3})
	if err != nil || !r.Success {
		t.Fatalf("result=%+v err=%v", r, err)
	}
	data := r.Data
	if data["content"] != "cde" || data["has_more"] != true {
		t.Fatalf("unexpected page: %#v", data)
	}
	p.err = context.Canceled
	r, err = tool.Execute(map[string]any{"uri": "skill://guide"})
	if err != nil || r.Success {
		t.Fatalf("expected provider denial: %+v %v", r, err)
	}
}
