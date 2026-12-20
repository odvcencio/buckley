package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

type searchRoundTrip func(*http.Request) (*http.Response, error)

func (fn searchRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func offlineSearch(t *testing.T, fn searchRoundTrip) *WebSearchTool {
	t.Helper()
	t.Setenv("BRAVE_SEARCH_API_KEY", "")
	t.Setenv("TAVILY_API_KEY", "")
	return &WebSearchTool{Client: &http.Client{Transport: fn}}
}

func searchResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestWebSearchTool_ProviderFallbackAndRedirect(t *testing.T) {
	var calls []string
	const query = "go + sqlite & rust"
	tool := offlineSearch(t, func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.Hostname())
		if _, ok := r.Context().Deadline(); !ok || r.URL.Scheme != "https" {
			t.Fatalf("unbounded request or invalid scheme")
		}
		if strings.Contains(r.URL.String(), "private-") {
			t.Fatal("credential in URL")
		}
		switch r.URL.Hostname() {
		case "api.search.brave.com":
			if r.Method != "GET" || r.URL.Query().Get("q") != query || r.URL.Query().Get("count") != "2" || r.Header.Get("X-Subscription-Token") != "private-brave" {
				t.Fatal("bad Brave request")
			}
			resp := searchResponse(307, "")
			resp.Header.Set("Location", "https://other.example.test/search")
			return resp, nil
		case "api.tavily.com":
			var body map[string]any
			if r.Method != "POST" || r.Header.Get("X-Subscription-Token") != "" || json.NewDecoder(r.Body).Decode(&body) != nil || body["query"] != query || body["api_key"] != "private-tavily" || body["max_results"] != float64(2) {
				t.Fatal("bad Tavily request")
			}
			return searchResponse(200, `{"results":[{"title":"result","content":"found","url":"https://source.test/" }]}`), nil
		default:
			t.Fatalf("unexpected request to %s", r.URL.Hostname())
			return nil, nil
		}
	})
	tool.BraveKey, tool.TavilyKey = "private-brave", "private-tavily"
	result, err := tool.Execute(map[string]any{"query": query, "limit": 2.0})
	if err != nil || !result.Success || result.Data["provider"] != "tavily" || result.Data["count"] != 1 || len(calls) != 2 {
		t.Fatalf("search result: %+v, %v, calls=%v", result, err, calls)
	}
	if hit := result.Data["results"].([]webSearchResult)[0]; hit.Snippet != "found" || hit.URL != "https://source.test/" {
		t.Fatalf("bad result: %+v", hit)
	}
}

func TestWebSearchTool_ValidatesQueryAndBoundsResults(t *testing.T) {
	calls := 0
	tool := offlineSearch(t, func(r *http.Request) (*http.Response, error) {
		calls++
		entries := []map[string]string{
			{"url": "file:///notes"},
			{"url": "https://user:pass@example.test/"},
			{"url": "https://example.test/" + strings.Repeat("a", 4096)},
			{"url": "https://ok.test", "title": strings.Repeat("a", 511) + "🦆", "description": strings.Repeat("b", 2047) + "🦆"},
			{"url": "https://another.test"},
		}
		body, err := json.Marshal(map[string]any{"web": map[string]any{"results": entries}})
		if err != nil {
			t.Fatal(err)
		}
		return searchResponse(200, string(body)), nil
	})
	t.Setenv("BRAVE_SEARCH_API_KEY", "test")
	for _, bad := range []map[string]any{{}, {"query": " "}, {"query": strings.Repeat("a", 4097)}, {"query": "x", "limit": 0}, {"query": "x", "limit": 1.5}, {"query": "x", "limit": 11}} {
		if result, err := tool.Execute(bad); err != nil || result.Success || result.Error == "" {
			t.Fatalf("invalid input accepted: %+v, %v", result, err)
		}
	}
	if calls != 0 {
		t.Fatal("invalid search contacted provider")
	}
	result, err := tool.Execute(map[string]any{"query": "test", "limit": 1})
	if err != nil || !result.Success || result.Data["count"] != 1 {
		t.Fatalf("result: %+v, %v", result, err)
	}
	hit := result.Data["results"].([]webSearchResult)[0]
	if hit.URL != "https://ok.test" || !utf8.ValidString(hit.Title+hit.Snippet) || len(hit.Title) > 512 || len(hit.Snippet) > 2048 {
		t.Fatalf("invalid bounded result")
	}
}

func TestWebSearchTool_LimitCountsValidHitsInProviderOrder(t *testing.T) {
	const hits = `[{"url":"file:///invalid"},{"url":"https://first.test"},{"url":"https://bad@invalid.test"},{"url":"https://second.test"},{"url":"https://extra.test"}]`
	for _, tc := range []struct{ provider, body string }{
		{"brave", `{"web":{"results":` + hits + `}}`},
		{"tavily", `{"results":` + hits + `}`},
		{"duckduckgo", `{"AbstractText":"bad","AbstractURL":"file:///invalid","RelatedTopics":[{"FirstURL":"https://first.test"},{"FirstURL":"https://bad@invalid.test"},{"FirstURL":"https://second.test"},{"FirstURL":"https://extra.test"}]}`},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			tool := offlineSearch(t, func(*http.Request) (*http.Response, error) {
				return searchResponse(200, tc.body), nil
			})
			switch tc.provider {
			case "brave":
				tool.BraveKey = "test"
			case "tavily":
				tool.TavilyKey = "test"
			}
			result, err := tool.Execute(map[string]any{"query": "test", "limit": 2})
			if err != nil || !result.Success || result.Data["provider"] != tc.provider || result.Data["count"] != 2 {
				t.Fatalf("search result: %+v, %v", result, err)
			}
			got := result.Data["results"].([]webSearchResult)
			if len(got) != 2 || got[0].URL != "https://first.test" || got[1].URL != "https://second.test" {
				t.Fatalf("unexpected ordering or limit: %v", got)
			}
		})
	}
}

func TestWebSearchTool_NoKeyAndUnavailableProvider(t *testing.T) {
	tool := offlineSearch(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Hostname() {
		case "api.duckduckgo.com":
			return searchResponse(200, `{"Heading":"Topic","AbstractText":"summary","AbstractURL":"https://source.test","RelatedTopics":[{"Text":"next","FirstURL":"https://other.test"}]}`), nil
		case "api.search.brave.com":
			return searchResponse(200, `{"web":{"results":[{"title":"`+strings.Repeat("x", 2<<20)+`"}]}}`), nil
		}
		t.Fatal("unexpected provider")
		return nil, nil
	})
	result, err := tool.Execute(map[string]any{"query": "test"})
	if err != nil || !result.Success || result.Data["provider"] != "duckduckgo" || result.Data["count"] != 2 {
		t.Fatalf("instant answers: %+v, %v", result, err)
	}
	tool.BraveKey = "configured"
	result, err = tool.Execute(map[string]any{"query": "test"})
	if err != nil || result.Success || result.Error == "" {
		t.Fatalf("oversized response: %+v, %v", result, err)
	}
}

func TestWebSearchTool_CancellationStopsFallback(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	tool := offlineSearch(t, func(r *http.Request) (*http.Response, error) {
		calls++
		cancel()
		return nil, r.Context().Err()
	})
	tool.BraveKey, tool.TavilyKey = "one", "two"
	for i := 0; i < 2; i++ {
		if _, err := tool.ExecuteWithContext(ctx, map[string]any{"query": "test"}); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation: %v", err)
		}
	}
	if calls != 1 {
		t.Fatalf("continued after cancellation: %d provider attempts", calls)
	}
}

func TestHeadlessBrowseTool_PDFInputAndOutputLimits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX test executable")
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/by-header" {
			w.Header().Set("Content-Type", "APPLICATION/PDF; charset=binary")
		}
		if r.URL.Path == "/large.pdf" {
			_, _ = io.WriteString(w, strings.Repeat("x", maxPDFBytes+1))
			return
		}
		_, _ = io.WriteString(w, "%PDF-fixture\n")
	}))
	defer server.Close()
	browse := func(path string) *Result {
		t.Helper()
		result, err := (&HeadlessBrowseTool{httpClient: server.Client()}).ExecuteWithContext(t.Context(), map[string]any{"url": server.URL + path, "max_length": 6})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if result := browse("/by-header"); result.Success || !strings.Contains(result.Error, "pdftotext") {
		t.Fatalf("missing converter: %+v", result)
	}
	if result := browse("/large.pdf"); result.Success || !strings.Contains(result.Error, "size limit") {
		t.Fatalf("oversized PDF: %+v", result)
	}
	script := `#!/bin/sh
[ "$1" = "-" ] && [ "$2" = "-" ] || exit 1
read -r header
[ "$header" = "%PDF-fixture" ] || exit 1
printf 'hello🦆 world'
`
	if err := os.WriteFile(filepath.Join(bin, "pdftotext"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/by-header", "/file.PDF?q=example"} {
		result := browse(path)
		if !result.Success || result.Data["text"] != "hello…" || result.Data["url"] != server.URL+path {
			t.Fatalf("%s result: %+v", path, result)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := extractPDFText(ctx, []byte("%PDF-fixture\n"), 64); err == nil {
		t.Fatal("cancelled extraction succeeded")
	}
}
