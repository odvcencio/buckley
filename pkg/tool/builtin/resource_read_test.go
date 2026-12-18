package builtin

import (
	"context"
	"strings"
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

func TestResourceReadTool_RunePages(t *testing.T) {
	for _, tc := range []struct {
		name, source, want   string
		offset, limit, total int
	}{
		{"multibyte", "a界🙂z", "界🙂", 1, 2, 4},
		{"invalid bytes", "a\xff\xffz", "��", 1, 2, 4},
		{"large ASCII", strings.Repeat("x", 2<<20), "xxx", 123, 3, 2 << 20},
		{"end", "abc", "", 3, 1, 3},
		{"partial last rune page", "a界🙂z", "🙂z", 2, 50, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := &ResourceReadTool{Provider: &testResourceProvider{value: tc.source}}
			r, err := tool.Execute(map[string]any{"uri": "skill://guide", "offset": tc.offset, "limit": tc.limit})
			if err != nil || !r.Success || r.Data["content"] != tc.want || r.Data["total"] != tc.total || r.Data["has_more"] != (tc.offset+tc.limit < tc.total) {
				t.Fatalf("page=%+v, error=%v", r, err)
			}
		})
	}
}
