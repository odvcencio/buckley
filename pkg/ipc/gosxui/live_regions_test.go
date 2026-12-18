package gosxui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLiveRegions_ProjectOnlyActiveData(t *testing.T) {
	backend := &testBackend{data: PageData{
		Authenticated: true, PrincipalName: "alice", Scope: "member", CanWrite: true, CSRFToken: "token",
		Current: &SessionView{ID: "s"}, Messages: []MessageView{{Role: "user", Content: "transcript body"}},
		AgentRuns: []AgentView{{ID: "parent", Children: []AgentView{{ID: "one"}, {ID: "two", Children: []AgentView{{ID: "three"}}}}}},
	}}
	handler := NewHandler(backend)
	request := func(uri, etag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, uri, nil)
		req.Header.Set("X-Buckley-Partial", "1")
		req.Header.Set("If-None-Match", etag)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	first := request("/?session=s", "")
	html := first.Body.String()
	for _, want := range []string{"mc-transcript", "mc-evidence", "mc-sidebar-workspaces", "mc-sidebar-agents", "transcript body"} {
		if !strings.Contains(html, want) {
			t.Fatalf("missing %q in %s", want, html)
		}
	}
	if strings.Contains(html, "Send an instruction") || strings.Contains(html, "Agent catalog") {
		t.Fatal("partial response included static controls")
	}
	etag := first.Header().Get("ETag")
	backend.data.Models = []ModelView{{ID: "changed"}}
	backend.data.Reviews = []ReviewView{{ID: "changed"}}
	if got := request("/?session=s", etag); got.Code != http.StatusNotModified {
		t.Fatalf("inactive section invalidated poll %d", got.Code)
	}
	if got := request("/?session=s&view=reviews", etag); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "mc-reviews") || strings.Contains(got.Body.String(), "mc-transcript") {
		t.Fatal("review refresh did not switch panels")
	}
	for _, change := range []func(){func() { backend.data.CSRFToken = "new" }, func() { backend.data.CanWrite = false }, func() { backend.data.Refresh = true }, func() { backend.data.Messages[0].Content = "edited" }} {
		change()
		response := request("/?session=s", etag)
		if response.Code != http.StatusOK || response.Header().Get("ETag") == etag {
			t.Fatal("live change did not invalidate poll")
		}
		etag = response.Header().Get("ETag")
	}
	if _, count := renderAgentRuns(backend.data.AgentRuns); count != 4 {
		t.Fatalf("agent count %d", count)
	}
	if _, count := renderAgentRuns(nil); count != 0 {
		t.Fatalf("empty count %d", count)
	}
}
