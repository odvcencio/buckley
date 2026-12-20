package builtin

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
)

// HeadlessBrowseTool fetches and extracts text from web pages
type HeadlessBrowseTool struct {
	// httpClient overrides the default SSRF-guarded client for unit tests.
	httpClient *http.Client
}

func isBlockedBrowseIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast()
}

func validateBrowseURL(ctx context.Context, parsed *url.URL) error {
	if parsed == nil {
		return fmt.Errorf("invalid url provided")
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("unsupported url scheme %q: only http and https are allowed", parsed.Scheme)
	}
	host := parsed.Hostname()
	if host == "" {
		return fmt.Errorf("url host is required")
	}
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedBrowseIP(ip) {
			return fmt.Errorf("blocked destination IP %s", ip.String())
		}
		return nil
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return fmt.Errorf("failed to resolve host %q: %w", host, err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("host %q resolved to no addresses", host)
	}
	for _, addr := range ips {
		if isBlockedBrowseIP(addr.IP) {
			return fmt.Errorf("blocked destination IP %s for host %q", addr.IP.String(), host)
		}
	}
	return nil
}

func newSafeBrowseClient() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if ip := net.ParseIP(host); ip != nil {
			if isBlockedBrowseIP(ip) {
				return nil, fmt.Errorf("blocked destination IP %s", ip.String())
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		var allowed []net.IP
		for _, a := range ips {
			if isBlockedBrowseIP(a.IP) {
				return nil, fmt.Errorf("blocked destination IP %s for host %q", a.IP.String(), host)
			}
			allowed = append(allowed, a.IP)
		}
		if len(allowed) == 0 {
			return nil, fmt.Errorf("host %q resolved to no addresses", host)
		}
		var lastErr error
		for _, ip := range allowed {
			conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		return nil, lastErr
	}
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("stopped after 10 redirects")
			}
			return validateBrowseURL(req.Context(), req.URL)
		},
	}
}

func (t *HeadlessBrowseTool) Name() string {
	return "browse_url"
}

func (t *HeadlessBrowseTool) Description() string {
	return "Extract text from a web page or PDF (requires pdftotext). Supports CSS selectors to narrow results."
}

func (t *HeadlessBrowseTool) Parameters() ParameterSchema {
	return ParameterSchema{
		Type: "object",
		Properties: map[string]PropertySchema{
			"url": {
				Type:        "string",
				Description: "URL to fetch (https://...)",
			},
			"selector": {
				Type:        "string",
				Description: "Optional CSS selector to narrow extracted content",
			},
			"max_length": {
				Type:        "integer",
				Description: "Maximum characters of text to return (default 4000)",
				Default:     4000,
			},
		},
		Required: []string{"url"},
	}
}

func (t *HeadlessBrowseTool) Execute(params map[string]any) (*Result, error) {
	return t.ExecuteWithContext(context.Background(), params)
}

func (t *HeadlessBrowseTool) ExecuteWithContext(parent context.Context, params map[string]any) (*Result, error) {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	rawURL, ok := params["url"].(string)
	if !ok || strings.TrimSpace(rawURL) == "" {
		return &Result{Success: false, Error: "url parameter must be a non-empty string"}, nil
	}

	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return &Result{Success: false, Error: "invalid url provided"}, nil
	}
	client := t.httpClient
	if client == nil {
		if err := validateBrowseURL(ctx, parsed); err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		client = newSafeBrowseClient()
	}

	selector, _ := params["selector"].(string)
	maxLength := parseInt(params["max_length"], 4000)
	if maxLength <= 0 || maxLength > 20000 {
		maxLength = 4000
	}

	req, err := http.NewRequestWithContext(ctx, "GET", parsed.String(), nil)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("failed to build request: %v", err)}, nil
	}
	req.Header.Set("User-Agent", "BuckleyBot/1.0 (+https://github.com/odvcencio/buckley)")

	resp, err := client.Do(req)
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("request failed: %v", err)}, nil
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return &Result{Success: false, Error: fmt.Sprintf("received status code %d", resp.StatusCode)}, nil
	}

	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/pdf") || strings.HasSuffix(strings.ToLower(parsed.Path), ".pdf") {
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxPDFBytes+1))
		if readErr != nil {
			return &Result{Success: false, Error: "failed to read PDF"}, nil
		}
		text, extractErr := extractPDFText(ctx, data, maxLength)
		if extractErr != nil {
			return &Result{Success: false, Error: extractErr.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"url": parsed.String(), "text": text, "status_code": resp.StatusCode}}, nil
	}

	doc, err := goquery.NewDocumentFromReader(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("failed to parse HTML: %v", err)}, nil
	}

	var selection *goquery.Selection
	if strings.TrimSpace(selector) != "" {
		selection = doc.Find(selector)
		if selection.Length() == 0 {
			return &Result{Success: false, Error: "selector returned no elements"}, nil
		}
	} else {
		selection = doc.Find("body")
	}

	text := strings.Join(strings.Fields(selection.Text()), " ")
	if len(text) > maxLength {
		text = text[:maxLength] + "…"
	}

	title := strings.TrimSpace(doc.Find("title").First().Text())

	links := collectLinks(doc, parsed, 10)

	return &Result{
		Success: true,
		Data: map[string]any{
			"url":         parsed.String(),
			"title":       title,
			"text":        text,
			"status_code": resp.StatusCode,
			"links":       links,
		},
	}, nil
}

func collectLinks(doc *goquery.Document, base *url.URL, limit int) []map[string]string {
	links := []map[string]string{}
	doc.Find("a[href]").EachWithBreak(func(i int, s *goquery.Selection) bool {
		if len(links) >= limit {
			return false
		}
		href, exists := s.Attr("href")
		if !exists {
			return true
		}
		linkURL, err := base.Parse(strings.TrimSpace(href))
		if err != nil {
			return true
		}
		text := strings.TrimSpace(s.Text())
		if text == "" {
			text = linkURL.String()
		}
		links = append(links, map[string]string{
			"title": text,
			"url":   linkURL.String(),
		})
		return true
	})
	return links
}
