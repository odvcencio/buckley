package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

const maxPDFBytes = 8 << 20

func extractPDFText(ctx context.Context, data []byte, limit int) (string, error) {
	if len(data) > maxPDFBytes {
		return "", fmt.Errorf("PDF exceeds size limit")
	}
	path, err := exec.LookPath("pdftotext")
	if err != nil {
		return "", fmt.Errorf("PDF extraction unavailable: pdftotext not found")
	}
	cmd := exec.CommandContext(ctx, path, "-", "-")
	cmd.Stdin = bytes.NewReader(data)
	out := newLimitedBuffer(limit + 1)
	cmd.Stdout, cmd.Stderr = out, io.Discard
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("PDF extraction failed")
	}
	text := strings.TrimSpace(out.String())
	if len(text) > limit {
		text = strings.ToValidUTF8(text[:limit], "") + "…"
	}
	return text, nil
}

type WebSearchTool struct {
	Client              *http.Client
	BraveKey, TavilyKey string
}

func (t *WebSearchTool) Name() string { return "web_search" }
func (t *WebSearchTool) Description() string {
	return "Search the web through configured Brave or Tavily providers. Without keys, use DuckDuckGo instant answers. Returns titles, snippets, and source URLs."
}
func (t *WebSearchTool) Parameters() ParameterSchema {
	return ParameterSchema{Type: "object", Properties: map[string]PropertySchema{"query": {Type: "string", Description: "Search query"}, "limit": {Type: "integer", Description: "Maximum results (1-10)", Default: 5}}, Required: []string{"query"}}
}

type webSearchResult struct {
	Title   string `json:"title"`
	Snippet string `json:"snippet"`
	URL     string `json:"url"`
}

func (t *WebSearchTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}
func (t *WebSearchTool) ExecuteWithContext(parent context.Context, params map[string]any) (*Result, error) {
	q, ok := params["query"].(string)
	if !ok || strings.TrimSpace(q) == "" || len(q) > 4096 {
		return &Result{Success: false, Error: "query must contain 1-4096 bytes"}, nil
	}
	limit := 5
	if raw, ok := params["limit"]; ok {
		var err error
		limit, err = positiveIntParameter("limit", raw)
		if err != nil || limit > 10 {
			return &Result{Error: "limit must be an integer from 1 to 10"}, nil
		}
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	var client http.Client
	if t.Client != nil {
		client = *t.Client
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	brave, tavily := t.BraveKey, t.TavilyKey
	if brave == "" {
		brave = os.Getenv("BRAVE_SEARCH_API_KEY")
	}
	if tavily == "" {
		tavily = os.Getenv("TAVILY_API_KEY")
	}
	type provider struct {
		name   string
		search func(context.Context) ([]webSearchResult, error)
	}
	var providers []provider
	if brave != "" {
		providers = append(providers, provider{"brave", func(c context.Context) ([]webSearchResult, error) { return searchBrave(c, &client, brave, q, limit) }})
	}
	if tavily != "" {
		providers = append(providers, provider{"tavily", func(c context.Context) ([]webSearchResult, error) { return searchTavily(c, &client, tavily, q, limit) }})
	}
	if len(providers) == 0 {
		providers = append(providers, provider{"duckduckgo", func(c context.Context) ([]webSearchResult, error) { return searchDuckDuckGo(c, &client, q, limit) }})
	}
	for _, p := range providers {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		attempt, stop := context.WithTimeout(ctx, 7*time.Second)
		results, err := p.search(attempt)
		stop()
		if err != nil {
			continue
		}
		return &Result{Success: true, Data: map[string]any{"query": q, "provider": p.name, "results": results, "count": len(results)}}, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return &Result{Error: "web search providers unavailable"}, nil
}

func appendSearchResult(out []webSearchResult, hit webSearchResult) []webSearchResult {
	if len(hit.URL) > 4096 {
		return out
	}
	u, err := url.Parse(hit.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return out
	}
	hit.Title = strings.ToValidUTF8(hit.Title[:min(len(hit.Title), 512)], "")
	hit.Snippet = strings.ToValidUTF8(hit.Snippet[:min(len(hit.Snippet), 2048)], "")
	return append(out, hit)
}

func searchBrave(ctx context.Context, c *http.Client, key, q string, n int) ([]webSearchResult, error) {
	u := "https://api.search.brave.com/res/v1/web/search?q=" + url.QueryEscape(q) + "&count=" + fmt.Sprint(n)
	req, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
	req.Header.Set("X-Subscription-Token", key)
	req.Header.Set("Accept", "application/json")
	var raw struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				Description string `json:"description"`
				URL         string `json:"url"`
			} `json:"results"`
		} `json:"web"`
	}
	if err := fetchSearchJSON(c, req, &raw); err != nil {
		return nil, err
	}
	out := make([]webSearchResult, 0, min(n, len(raw.Web.Results)))
	for _, r := range raw.Web.Results {
		out = appendSearchResult(out, webSearchResult{r.Title, r.Description, r.URL})
		if len(out) == n {
			break
		}
	}
	return out, nil
}

func searchTavily(ctx context.Context, c *http.Client, key, q string, n int) ([]webSearchResult, error) {
	body, _ := json.Marshal(map[string]any{"api_key": key, "query": q, "max_results": n, "include_answer": false})
	req, _ := http.NewRequestWithContext(ctx, "POST", "https://api.tavily.com/search", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	var raw struct {
		Results []struct {
			Title   string `json:"title"`
			Content string `json:"content"`
			URL     string `json:"url"`
		} `json:"results"`
	}
	if err := fetchSearchJSON(c, req, &raw); err != nil {
		return nil, err
	}
	out := make([]webSearchResult, 0, min(n, len(raw.Results)))
	for _, r := range raw.Results {
		out = appendSearchResult(out, webSearchResult{r.Title, r.Content, r.URL})
		if len(out) == n {
			break
		}
	}
	return out, nil
}

func searchDuckDuckGo(ctx context.Context, c *http.Client, q string, n int) ([]webSearchResult, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://api.duckduckgo.com/?q="+url.QueryEscape(q)+"&format=json&no_html=1", nil)
	var raw struct {
		AbstractText  string `json:"AbstractText"`
		AbstractURL   string `json:"AbstractURL"`
		Heading       string `json:"Heading"`
		RelatedTopics []struct {
			Text     string `json:"Text"`
			FirstURL string `json:"FirstURL"`
		} `json:"RelatedTopics"`
	}
	if err := fetchSearchJSON(c, req, &raw); err != nil {
		return nil, err
	}
	out := make([]webSearchResult, 0, min(n, 1+len(raw.RelatedTopics)))
	if raw.AbstractText != "" {
		out = appendSearchResult(out, webSearchResult{raw.Heading, raw.AbstractText, raw.AbstractURL})
	}
	for _, r := range raw.RelatedTopics {
		if len(out) == n {
			break
		}
		if r.FirstURL != "" {
			out = appendSearchResult(out, webSearchResult{r.Text, r.Text, r.FirstURL})
		}
	}
	return out, nil
}

func fetchSearchJSON(c *http.Client, req *http.Request, dst any) error {
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("provider status")
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(dst)
}
