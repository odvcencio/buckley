package gosxui

import (
	"strconv"
	"strings"

	"m31labs.dev/gosx"
	"m31labs.dev/mdpp"
)

// renderMarkdownMessage parses transcript content with Markdown++ and lowers it
// into safe, escaped GoSX elements (never injecting raw HTML).
func renderMarkdownMessage(content string) []gosx.Node {
	if strings.TrimSpace(content) == "" {
		return nil
	}
	doc, err := mdpp.Parse([]byte(content))
	if err != nil || doc == nil || doc.AST() == nil {
		return []gosx.Node{gosx.El("p", cls("md-plain"), gosx.Text(content))}
	}
	for _, diagnostic := range doc.Diagnostics() {
		if diagnostic.Severity == mdpp.SeverityError {
			return []gosx.Node{gosx.El("p", cls("md-plain"), gosx.Text(content))}
		}
	}
	nodes := renderMarkdownBlocks(doc.AST().Children)
	if len(nodes) == 0 {
		return []gosx.Node{gosx.El("p", cls("md-plain"), gosx.Text(content))}
	}
	return nodes
}

func renderMarkdownBlocks(nodes []*mdpp.Node) []gosx.Node {
	out := make([]gosx.Node, 0, len(nodes))
	for _, node := range nodes {
		if rendered, ok := renderMarkdownBlock(node); ok {
			out = append(out, rendered)
		}
	}
	return out
}

func renderMarkdownBlock(node *mdpp.Node) (gosx.Node, bool) {
	if node == nil {
		return gosx.Node{}, false
	}
	switch node.Type {
	case mdpp.NodeDocument, mdpp.NodeTableOfContents:
		children := renderMarkdownBlocks(node.Children)
		if len(children) == 0 {
			return gosx.Node{}, false
		}
		return el("div", cls("md-group"), children...), true
	case mdpp.NodeFrontmatter:
		return gosx.Node{}, false
	case mdpp.NodeHeading:
		level := node.Level() + 2
		if level < 3 {
			level = 3
		}
		if level > 6 {
			level = 6
		}
		tag := "h" + strconv.Itoa(level)
		return el(tag, cls("md-heading"), renderMarkdownInlines(node.Children)...), true
	case mdpp.NodeParagraph:
		children := renderMarkdownInlines(node.Children)
		if len(children) == 0 {
			return gosx.Node{}, false
		}
		return el("p", cls("md-paragraph"), children...), true
	case mdpp.NodeCodeBlock, mdpp.NodeDiagram:
		return renderMarkdownCodeBlock(node), true
	case mdpp.NodeMathBlock:
		return gosx.El("pre", cls("md-code"), gosx.El("code", gosx.Text(strings.TrimRight(node.Literal, "\n")))), true
	case mdpp.NodeBlockquote:
		children := renderMarkdownBlocks(node.Children)
		if len(children) == 0 {
			return gosx.Node{}, false
		}
		return el("blockquote", cls("md-quote"), children...), true
	case mdpp.NodeAdmonition, mdpp.NodeContainerDirective:
		title := strings.TrimSpace(node.Attr("title"))
		kind := strings.TrimSpace(node.Attr("type"))
		label := title
		if label == "" {
			label = strings.ToUpper(kind)
		} else if kind != "" && !strings.EqualFold(title, kind) {
			label = strings.ToUpper(kind) + " — " + title
		}
		children := make([]gosx.Node, 0, len(node.Children)+1)
		if label != "" {
			children = append(children, gosx.El("div", cls("md-callout-title"), gosx.Text(label)))
		}
		children = append(children, renderMarkdownBlocks(node.Children)...)
		return el("blockquote", cls("md-quote md-callout"), children...), true
	case mdpp.NodeList:
		return renderMarkdownList(node), true
	case mdpp.NodeTable:
		return renderMarkdownTable(node)
	case mdpp.NodeThematicBreak:
		return gosx.El("hr", cls("md-hr")), true
	case mdpp.NodeDefinitionList:
		return renderMarkdownDefinitions(node), true
	default:
		if len(node.Children) > 0 {
			children := renderMarkdownBlocks(node.Children)
			if len(children) > 0 {
				return el("div", cls("md-group"), children...), true
			}
		}
		if strings.TrimSpace(node.Literal) != "" {
			return gosx.El("p", cls("md-paragraph"), gosx.Text(node.Literal)), true
		}
		return gosx.Node{}, false
	}
}

func renderMarkdownCodeBlock(node *mdpp.Node) gosx.Node {
	lang := safeCodeLanguage(firstNonEmpty(node.Attr("language"), node.Attr("syntax")))
	code := strings.TrimRight(node.Literal, "\n")

	var codeNode gosx.Node
	if lang != "" {
		codeNode = gosx.El("code", cls("language-"+lang), gosx.Text(code))
	} else {
		codeNode = gosx.El("code", gosx.Text(code))
	}

	parts := make([]gosx.Node, 0, 2)
	if lang != "" {
		parts = append(parts, gosx.El("div", cls("md-code-lang mono"), gosx.Text(lang)))
	}
	parts = append(parts, gosx.El("pre", cls("md-code"), codeNode))
	return el("div", cls("md-code-block"), parts...)
}

func renderMarkdownList(list *mdpp.Node) gosx.Node {
	tag := "ul"
	if list.Attr("ordered") == "true" {
		tag = "ol"
	}
	items := make([]gosx.Node, 0, len(list.Children))
	for _, item := range list.Children {
		if item == nil || (item.Type != mdpp.NodeListItem && item.Type != mdpp.NodeTaskListItem) {
			continue
		}
		var itemChildren []gosx.Node
		if item.Type == mdpp.NodeTaskListItem {
			mark := "☐ "
			if item.Attr("checked") == "true" {
				mark = "☑ "
			}
			itemChildren = append(itemChildren, gosx.El("span", cls("md-task-mark mono"), gosx.Text(mark)))
		}
		for _, child := range item.Children {
			if child.Type == mdpp.NodeParagraph && len(item.Children) == 1 {
				itemChildren = append(itemChildren, renderMarkdownInlines(child.Children)...)
			} else if rendered, ok := renderMarkdownBlock(child); ok {
				itemChildren = append(itemChildren, rendered)
			}
		}
		items = append(items, el("li", cls("md-list-item"), itemChildren...))
	}
	return el(tag, cls("md-list"), items...)
}

func renderMarkdownTable(table *mdpp.Node) (gosx.Node, bool) {
	if table == nil || len(table.Children) == 0 {
		return gosx.Node{}, false
	}
	var rows []*mdpp.Node
	for _, child := range table.Children {
		if child != nil && child.Type == mdpp.NodeTableRow {
			rows = append(rows, child)
		}
	}
	if len(rows) == 0 {
		return gosx.Node{}, false
	}

	headCells := make([]gosx.Node, 0, len(rows[0].Children))
	for _, cell := range rows[0].Children {
		headCells = append(headCells, el("th", gosx.Attrs(), renderMarkdownInlines(cell.Children)...))
	}
	tableParts := []gosx.Node{
		gosx.El("thead", el("tr", gosx.Attrs(), headCells...)),
	}
	if len(rows) > 1 {
		bodyRows := make([]gosx.Node, 0, len(rows)-1)
		for _, row := range rows[1:] {
			cells := make([]gosx.Node, 0, len(row.Children))
			for _, cell := range row.Children {
				cells = append(cells, el("td", gosx.Attrs(), renderMarkdownInlines(cell.Children)...))
			}
			bodyRows = append(bodyRows, el("tr", gosx.Attrs(), cells...))
		}
		tableParts = append(tableParts, el("tbody", gosx.Attrs(), bodyRows...))
	}
	return gosx.El("div", cls("md-table-wrap"), el("table", cls("md-table"), tableParts...)), true
}

func renderMarkdownDefinitions(list *mdpp.Node) gosx.Node {
	parts := make([]gosx.Node, 0, len(list.Children))
	for _, child := range list.Children {
		if child == nil {
			continue
		}
		switch child.Type {
		case mdpp.NodeDefinitionTerm:
			parts = append(parts, el("dt", cls("md-dt"), renderMarkdownInlines(child.Children)...))
		case mdpp.NodeDefinitionDesc:
			parts = append(parts, el("dd", cls("md-dd"), renderMarkdownInlines(child.Children)...))
		}
	}
	return el("dl", cls("md-dl"), parts...)
}

func renderMarkdownInlines(nodes []*mdpp.Node) []gosx.Node {
	out := make([]gosx.Node, 0, len(nodes))
	for _, node := range nodes {
		if rendered, ok := renderMarkdownInline(node); ok {
			out = append(out, rendered)
		}
	}
	return out
}

func renderMarkdownInline(node *mdpp.Node) (gosx.Node, bool) {
	if node == nil {
		return gosx.Node{}, false
	}
	switch node.Type {
	case mdpp.NodeText, mdpp.NodeEmoji:
		return gosx.Text(node.Literal), true
	case mdpp.NodeSoftBreak:
		return gosx.Text("\n"), true
	case mdpp.NodeHardBreak:
		return gosx.El("br"), true
	case mdpp.NodeStrong:
		return el("strong", gosx.Attrs(), renderMarkdownInlines(node.Children)...), true
	case mdpp.NodeEmphasis:
		return el("em", gosx.Attrs(), renderMarkdownInlines(node.Children)...), true
	case mdpp.NodeStrikethrough:
		return el("del", gosx.Attrs(), renderMarkdownInlines(node.Children)...), true
	case mdpp.NodeCodeSpan:
		return gosx.El("code", cls("md-inline-code"), gosx.Text(node.Literal)), true
	case mdpp.NodeLink:
		href := strings.TrimSpace(node.Attr("href"))
		children := renderMarkdownInlines(node.Children)
		if len(children) == 0 {
			children = []gosx.Node{gosx.Text(firstNonEmpty(href, node.Attr("raw")))}
		}
		if isSafeMarkdownURL(href) {
			return el("a", gosx.Attrs(
				gosx.Attr("class", "md-link"),
				gosx.Attr("href", href),
				gosx.Attr("target", "_blank"),
				gosx.Attr("rel", "noopener noreferrer"),
			), children...), true
		}
		return el("span", cls("md-link-text"), children...), true
	case mdpp.NodeImage:
		alt := firstNonEmpty(node.Attr("alt"), node.Attr("src"))
		return gosx.El("span", cls("muted"), gosx.Text(alt)), true
	case mdpp.NodeSuperscript:
		return gosx.El("sup", gosx.Text(node.Literal)), true
	case mdpp.NodeSubscript:
		return gosx.El("sub", gosx.Text(node.Literal)), true
	case mdpp.NodeMathInline:
		return gosx.El("code", cls("md-inline-code"), gosx.Text(node.Literal)), true
	case mdpp.NodeFootnoteRef:
		return gosx.El("sup", cls("mono"), gosx.Text("["+node.Attr("id")+"]")), true
	case mdpp.NodeHTMLInline, mdpp.NodeComponent, mdpp.NodeExpression:
		if node.Literal != "" {
			return gosx.Text(node.Literal), true
		}
		children := renderMarkdownInlines(node.Children)
		if len(children) > 0 {
			return el("span", gosx.Attrs(), children...), true
		}
		return gosx.Node{}, false
	default:
		children := renderMarkdownInlines(node.Children)
		if len(children) > 0 {
			return el("span", gosx.Attrs(), children...), true
		}
		if node.Literal != "" {
			return gosx.Text(node.Literal), true
		}
		return gosx.Node{}, false
	}
}

func isSafeMarkdownURL(href string) bool {
	if href == "" {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(href))
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "mailto:") {
		return true
	}
	return strings.HasPrefix(href, "/") && !strings.HasPrefix(href, "//")
}

func safeCodeLanguage(lang string) string {
	lang = strings.ToLower(strings.TrimSpace(lang))
	if lang == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range lang {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '+' || r == '#' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
