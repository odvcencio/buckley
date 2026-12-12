//go:build ignore

package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"m31labs.dev/gosx"
	"m31labs.dev/mdpp"
)

type page struct {
	src   string
	out   string
	title string
	group string
}

var pages = []page{
	{"docs/index.md", "index.html", "Introduction", "Getting Started"},
	{"", "context-lab.html", "Context lab", "Getting Started"},
	{"docs/README.md", "README.html", "All guides", "Getting Started"},
	{"docs/CLI.md", "CLI.html", "CLI Reference", "Getting Started"},
	{"docs/CONFIGURATION.md", "CONFIGURATION.html", "Configuration", "Getting Started"},
	{"docs/goals.md", "goals.html", "Running Goals", "Operating Buckley"},
	{"docs/code-mode.md", "code-mode.html", "Code Mode", "Operating Buckley"},
	{"docs/COMPLETION_GUARD.md", "COMPLETION_GUARD.html", "Completion Guard", "Operating Buckley"},
	{"docs/durable-execution.md", "durable-execution.html", "Durable Execution", "Operating Buckley"},
	{"docs/troubleshooting.md", "troubleshooting.html", "Troubleshooting", "Operating Buckley"},
	{"docs/context-economy.md", "context-economy.html", "Context and token budgets", "Operating Buckley"},
	{"docs/agent-architecture.md", "agent-architecture.html", "Agent Architecture", "Architecture"},
	{"docs/DECISIONS.md", "DECISIONS.html", "Architecture Decisions", "Architecture"},
	{"docs/MISSION_CONTROL.md", "MISSION_CONTROL.html", "Mission Control (GoSX)", "Interfaces"},
	{"docs/ACP.md", "ACP.html", "Editor Integration", "Interfaces"},
	{"docs/blog/2026-01-04-introducing-buckley.md", "blog/2026-01-04-introducing-buckley.html", "Introducing Buckley", "Blog"},
}

func urlPolicy(_ mdpp.URLKind, raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	if u.Scheme == "" && u.Host == "" && strings.HasSuffix(strings.ToLower(u.Path), ".md") {
		u.Path = strings.TrimSuffix(u.Path, filepath.Ext(u.Path)) + ".html"
	}
	return u.String(), true
}

func menu(current page, prefix string) gosx.Node {
	var nodes []gosx.Node
	group := ""
	for _, p := range pages {
		if p.group != group {
			group = p.group
			nodes = append(nodes, gosx.El("h3", gosx.Text(group)))
		}
		href := prefix + p.out
		var link gosx.Node
		if p.src == current.src && p.out == current.out {
			link = gosx.El("a", gosx.Attrs(gosx.Attr("href", href), gosx.Attr("aria-current", "page")), gosx.Text(p.title))
		} else {
			link = gosx.El("a", gosx.Attrs(gosx.Attr("href", href)), gosx.Text(p.title))
		}
		nodes = append(nodes, link)
	}
	return gosx.Fragment(nodes...)
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("read %s: %w", src, err)
	}
	if err := os.WriteFile(dst, b, 0644); err != nil {
		return fmt.Errorf("write %s: %w", dst, err)
	}
	return nil
}

func writeAlias(outDir, out string) error {
	stem := strings.TrimSuffix(out, ".html")
	rel := strings.Repeat("../", 1+strings.Count(out, "/"))
	target := rel + stem + ".html"
	content := `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Redirecting</title>
<script defer src="` + rel + `redirect.js"></script>
<noscript><meta http-equiv="refresh" content="0; url=` + target + `"></noscript>
</head>
<body>
<p>This page has moved. <a id="redirect-link" href="` + target + `">Continue to the new location</a>.</p>
</body>
</html>
`
	dstDir := filepath.Join(outDir, filepath.FromSlash(stem))
	if err := os.MkdirAll(dstDir, 0755); err != nil {
		return fmt.Errorf("create %s: %w", dstDir, err)
	}
	if err := os.WriteFile(filepath.Join(dstDir, "index.html"), []byte(content), 0644); err != nil {
		return fmt.Errorf("write alias %s: %w", dstDir, err)
	}
	return nil
}

func run(outDir string) error {
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	renderer := mdpp.NewRenderer(mdpp.WithHeadingIDs(true), mdpp.WithUnsafeHTML(false), mdpp.WithURLPolicy(urlPolicy))
	entries := []searchEntry{}
	for _, p := range pages {
		prefix := strings.Repeat("../", strings.Count(p.out, "/"))
		var html string
		if p.out == "context-lab.html" {
			html = gosx.RenderHTML(Lab())
		} else {
			b, err := os.ReadFile(p.src)
			if err != nil {
				return fmt.Errorf("read %s: %w", p.src, err)
			}
			html = renderer.RenderString(string(b))
		}
		bodyHTML, pageEntries, err := indexSections(p, html)
		if err != nil {
			return err
		}
		entries = append(entries, pageEntries...)
		body := gosx.RawHTML(bodyHTML)
		doc := Shell(ShellProps{Title: p.title, Prefix: prefix, Menu: menu(p, prefix), Body: body})
		rendered := gosx.RenderHTML(doc)
		dst := filepath.Join(outDir, filepath.FromSlash(p.out))
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return fmt.Errorf("create %s: %w", filepath.Dir(dst), err)
		}
		if err := os.WriteFile(dst, []byte("<!DOCTYPE html>\n"+rendered), 0644); err != nil {
			return fmt.Errorf("write %s: %w", dst, err)
		}
		if err := writeAlias(outDir, p.out); err != nil {
			return err
		}
	}
	// 404 page.
	{
		notFound := page{out: "404.html", title: "Page not found", group: "Getting Started"}
		body := gosx.RawHTML("<h1>Page not found</h1><p>The page you requested could not be found. It may have moved or been renamed.</p><p>Try the <a href=\"index.html\">introduction</a>, browse the navigation on another page, or use the search index to find what you need.</p>")
		doc := Shell(ShellProps{Title: notFound.title, Prefix: "", Menu: menu(notFound, ""), Body: body})
		dst := filepath.Join(outDir, "404.html")
		if err := os.WriteFile(dst, []byte("<!DOCTYPE html>\n"+gosx.RenderHTML(doc)), 0644); err != nil {
			return fmt.Errorf("write %s: %w", dst, err)
		}
	}
	indexJSON, err := json.Marshal(entries)
	if err != nil {
		return fmt.Errorf("marshal search index: %w", err)
	}
	searchJS := "window.buckleyIndex = " + string(indexJSON) + ";\n"
	if err := os.WriteFile(filepath.Join(outDir, "search-index.js"), []byte(searchJS), 0644); err != nil {
		return fmt.Errorf("write search-index.js: %w", err)
	}
	for _, cp := range []struct{ src, dst string }{
		{"docs/site/style.css", "style.css"},
		{"docs/site/search.js", "search.js"},
		{"docs/site/redirect.js", "redirect.js"},
		{"docs/public/favicon.png", "favicon.png"},
		{"docs/public/logo.png", "logo.png"},
		{"docs/public/logo.jpg", "logo.jpg"},
	} {
		if err := copyFile(cp.src, filepath.Join(outDir, cp.dst)); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintf(os.Stderr, "usage: %s <output-directory>\n", filepath.Base(os.Args[0]))
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintf(os.Stderr, "docs: %v\n", err)
		os.Exit(1)
	}
}
