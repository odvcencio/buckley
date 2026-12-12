//go:build ignore

package main

import (
	"encoding/json"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
)

func TestSite_LinksAndSearch(t *testing.T) {
	t.Chdir(os.Getenv("BUCKLEY_DOCS_ROOT"))
	outDir := os.Getenv("BUCKLEY_DOCS_OUTPUT")
	if outDir == "" {
		outDir = t.TempDir()
		if err := run(outDir); err != nil {
			t.Fatalf("run: %v", err)
		}
	}
	load := func(rel string) *goquery.Document {
		f, err := os.Open(filepath.Join(outDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("open %s: %v", rel, err)
		}
		defer f.Close()
		doc, err := goquery.NewDocumentFromReader(f)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		return doc
	}
	ids := map[string]map[string]bool{}
	idsFor := func(rel string) map[string]bool {
		if m, ok := ids[rel]; ok {
			return m
		}
		m := map[string]bool{}
		load(rel).Find("[id]").Each(func(_ int, s *goquery.Selection) {
			if id, ok := s.Attr("id"); ok && id != "" {
				m[id] = true
			}
		})
		ids[rel] = m
		return m
	}
	resolve := func(base, href string) (string, string, bool) {
		u, err := url.Parse(href)
		if err != nil || u.Scheme != "" || u.Host != "" || strings.HasPrefix(href, "//") {
			if err != nil {
				t.Errorf("parse href %q on %s: %v", href, base, err)
			}
			return "", "", false
		}
		dest := u.Path
		if dest == "" {
			dest = base
		} else if strings.HasPrefix(dest, "/") {
			dest = strings.TrimPrefix(dest, "/")
		} else {
			dest = path.Join(path.Dir(base), dest)
		}
		dest = path.Clean(dest)
		if dest == ".." || strings.HasPrefix(dest, "../") {
			t.Errorf("href %q on %s escapes site: %s", href, base, dest)
			return "", "", false
		}
		if _, err := os.Stat(filepath.Join(outDir, filepath.FromSlash(dest))); err != nil {
			t.Errorf("href %q on %s: %s missing: %v", href, base, dest, err)
			return "", "", false
		}
		if u.Fragment != "" && strings.HasSuffix(dest, ".html") && !idsFor(dest)[u.Fragment] {
			t.Errorf("href %q on %s: no id %q in %s", href, base, u.Fragment, dest)
		}
		return dest, u.Fragment, true
	}
	for _, p := range pages {
		doc := load(p.out)
		seen := map[string]bool{}
		doc.Find(`script[src$="search-index.js"]`).Each(func(_ int, s *goquery.Selection) {
			src, _ := s.Attr("src")
			t.Errorf("%s: eager search-index script %q", p.out, src)
		})
		doc.Find("h1,h2,h3,h4,h5,h6").Each(func(_ int, s *goquery.Selection) {
			id, ok := s.Attr("id")
			if !ok || id == "" {
				return
			}
			if seen[id] {
				t.Errorf("%s: duplicate heading id %q", p.out, id)
			}
			seen[id] = true
		})
		doc.Find("a[href]").Each(func(_ int, s *goquery.Selection) {
			href, _ := s.Attr("href")
			resolve(p.out, href)
		})
	}
	if !idsFor("CLI.html")["review-1"] {
		t.Errorf("CLI.html: missing anchor id review-1 required for CLI.html#review-1")
	}
	for _, p := range pages {
		alias := strings.TrimSuffix(p.out, ".html") + "/index.html"
		doc := load(alias)
		href, ok := doc.Find("#redirect-link").First().Attr("href")
		if !ok || href == "" {
			t.Errorf("alias %s: missing redirect-link href", alias)
			continue
		}
		dest, _, ok := resolve(alias, href)
		if ok && dest != p.out {
			t.Errorf("alias %s: redirect %q resolves to %s, want %s", alias, href, dest, p.out)
		}
	}
	searchJS, err := os.ReadFile(filepath.Join(outDir, "search.js"))
	if err != nil {
		t.Fatalf("search.js: %v", err)
	}
	for _, want := range []string{`createElement("script")`, `"search-index.js"`} {
		if !strings.Contains(string(searchJS), want) {
			t.Errorf("search.js: missing dynamic load %q", want)
		}
	}
	raw, err := os.ReadFile(filepath.Join(outDir, "search-index.js"))
	if err != nil {
		t.Fatalf("search-index.js: %v", err)
	}
	js := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(string(raw)), ";"))
	js, ok := strings.CutPrefix(js, "window.buckleyIndex = ")
	if !ok {
		t.Fatalf("search-index.js: missing window.buckleyIndex assignment")
	}
	var entries []searchEntry
	if err := json.Unmarshal([]byte(js), &entries); err != nil {
		t.Fatalf("search-index.js: %v", err)
	}
	if len(entries) == 0 {
		t.Fatalf("search-index.js: no entries")
	}
	for _, e := range entries {
		if e.URL == "" {
			t.Errorf("search entry %+v: empty URL", e)
			continue
		}
		resolve("index.html", e.URL)
	}
}
