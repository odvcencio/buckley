//go:build ignore

package main

import (
	"fmt"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/html"
)

type searchEntry struct {
	Page  string `json:"page"`
	Title string `json:"title"`
	URL   string `json:"url"`
	Text  string `json:"text"`
}

var headingIDRemap = map[string]string{
	"cicd-integration":         "ci-cd-integration",
	"reviewverificationrunner": "review-verification-runner",
	"toolsread-roots":          "tools-read-roots",
	"ipcauthentication":        "ipc-authentication",
}

func slugify(s string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func normalizeWS(s string) string { return strings.Join(strings.Fields(s), " ") }

func nodeText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(c *html.Node) {
		if c.Type == html.TextNode {
			b.WriteString(c.Data)
			b.WriteString(" ")
		}
		for ch := c.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch)
		}
	}
	walk(n)
	return normalizeWS(b.String())
}

func isHeading(n *html.Node) bool {
	if n.Type != html.ElementNode {
		return false
	}
	switch n.Data {
	case "h1", "h2", "h3", "h4", "h5", "h6":
		return true
	}
	return false
}

func indexSections(p page, source string) (string, []searchEntry, error) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(source))
	if err != nil {
		return "", nil, fmt.Errorf("parse %s: %w", p.src, err)
	}
	bodySel := doc.Find("body")
	if bodySel.Length() == 0 {
		return "", nil, fmt.Errorf("parse %s: missing body", p.src)
	}
	body := bodySel.Get(0)
	taken := map[string]bool{}
	entries := []searchEntry{}
	var text strings.Builder
	flush := func() {
		if len(entries) > 0 {
			entries[len(entries)-1].Text = normalizeWS(text.String())
		}
		text.Reset()
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if isHeading(n) {
			flush()
			title := nodeText(n)
			s := goquery.NewDocumentFromNode(n).Selection
			id, _ := s.Attr("id")
			if remapped, ok := headingIDRemap[id]; ok {
				id = remapped
			}
			if id == "" {
				id = slugify(title)
				if id == "" {
					id = fmt.Sprintf("section-%d", len(entries)+1)
				}
			}
			base := id
			for suffix := 1; taken[id]; suffix++ {
				id = fmt.Sprintf("%s-%d", base, suffix)
			}
			taken[id] = true
			s.SetAttr("id", id)
			entries = append(entries, searchEntry{Page: p.title, Title: title, URL: p.out + "#" + id})
			return
		}
		if n.Type == html.TextNode && len(entries) > 0 {
			text.WriteString(n.Data)
			text.WriteString(" ")
			return
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch)
		}
	}
	walk(body)
	flush()
	htmlOut, err := bodySel.Html()
	if err != nil {
		return "", nil, fmt.Errorf("render %s: %w", p.src, err)
	}
	return htmlOut, entries, nil
}
