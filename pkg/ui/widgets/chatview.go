package widgets

import (
	"slices"
	"strings"

	"m31labs.dev/buckley/pkg/ui/scrollback"
	"m31labs.dev/fluffyui/backend"
	"m31labs.dev/fluffyui/compositor"
	"m31labs.dev/fluffyui/markdown"
	"m31labs.dev/fluffyui/runtime"
	"m31labs.dev/fluffyui/terminal"
)

const maxChatTextWidth = 110

// ChatView displays the conversation history with scrolling.
type ChatView struct {
	Base
	buffer *scrollback.Buffer

	// Styles for different message types
	userStyle      backend.Style
	assistantStyle backend.Style
	systemStyle    backend.Style
	toolStyle      backend.Style
	thinkingStyle  backend.Style

	// UI styles
	scrollbarStyle backend.Style
	scrollThumb    backend.Style
	selectionStyle backend.Style
	searchStyle    backend.Style

	// Markdown rendering
	mdRenderer             *markdown.Renderer
	codeBlockBG            backend.Style
	syntax                 codeSyntaxStyles
	highlighters           []cachedHighlighter
	highlightTimeoutMicros uint64
	lastSource             string
	lastContent            string
	pendingMarkdown        strings.Builder
	memoryBytes            int
	mdCache                []mdCacheEntry
	mdCacheBytes           int

	// Callbacks
	onScrollChange    func(top, total, viewHeight int)
	scrollbarDragging bool
}

type mdCacheEntry struct {
	width   int
	source  string
	content string
	lines   []scrollback.Line
	bytes   int
}

// NewChatView creates a new chat view widget.
func NewChatView() *ChatView {
	view := &ChatView{
		buffer:         scrollback.NewBuffer(80, 24),
		userStyle:      backend.DefaultStyle(),
		assistantStyle: backend.DefaultStyle(),
		systemStyle:    backend.DefaultStyle().Dim(true),
		toolStyle:      backend.DefaultStyle(),
		thinkingStyle:  backend.DefaultStyle().Dim(true).Italic(true),
		scrollbarStyle: backend.DefaultStyle(),
		scrollThumb:    backend.DefaultStyle(),
		selectionStyle: backend.DefaultStyle().Reverse(true),
		searchStyle:    backend.DefaultStyle().Reverse(true),
		syntax:         defaultCodeSyntaxStyles(),
	}
	view.SetMemoryBudget(scrollback.DefaultMaxBytes)
	return view
}

// SetMemoryBudget bounds rendered history, streaming tail, and markdown cache
// within totalBudget bytes.
func (c *ChatView) SetMemoryBudget(bytes int) {
	c.flushMarkdown()
	c.memoryBytes = bytes
	cacheBudget := c.markdownCacheLimit()
	tailBudget := max(0, bytes/16)
	c.buffer.SetMaxBytes(max(0, bytes-tailBudget-cacheBudget))
	c.lastContent = c.boundedDisplayText(c.lastContent)
	c.clearMarkdownCache()
}

// RetainedBytes reports an approximate total of bytes held by the scrollback
// buffer, active streaming tail, and rendered markdown cache.
func (c *ChatView) RetainedBytes() int {
	if c == nil {
		return 0
	}
	total := len(c.lastContent) + c.pendingMarkdown.Len() + c.mdCacheBytes
	if c.buffer != nil {
		total += c.buffer.CurrentBytes()
	}
	return total
}

func (c *ChatView) markdownCacheLimit() int {
	if c.memoryBytes <= 0 {
		return 0
	}
	return min(256<<10, max(0, c.memoryBytes/16))
}

func (c *ChatView) clearMarkdownCache() {
	clear(c.mdCache)
	c.mdCache = c.mdCache[:0]
	c.mdCacheBytes = 0
}

func estimateBodyLinesBytes(content, source string, lines []scrollback.Line) int {
	n := len(content) + len(source) + 128
	for _, line := range lines {
		n += 256 + len(line.Content) + len(line.Source) + len(line.Language) + len(line.Style.Prefix)
		for _, s := range line.Spans {
			n += 64 + len(s.Text)
		}
		for _, s := range line.Prefix {
			n += 64 + len(s.Text)
		}
		for _, w := range line.Wrapped {
			n += 64 + len(w.Text)
			for _, s := range w.Spans {
				n += 64 + len(s.Text)
			}
		}
	}
	return n
}

func cloneBodyLines(lines []scrollback.Line) []scrollback.Line {
	if lines == nil {
		return nil
	}
	out := make([]scrollback.Line, len(lines))
	for i, line := range lines {
		out[i] = line
		if line.Spans != nil {
			out[i].Spans = append([]scrollback.Span(nil), line.Spans...)
		}
		if line.Prefix != nil {
			out[i].Prefix = append([]scrollback.Span(nil), line.Prefix...)
		}
		if line.Wrapped != nil {
			wrapped := make([]scrollback.WrappedLine, len(line.Wrapped))
			for j, w := range line.Wrapped {
				wrapped[j] = w
				if w.Spans != nil {
					wrapped[j].Spans = append([]scrollback.Span(nil), w.Spans...)
				}
			}
			out[i].Wrapped = wrapped
		}
	}
	return out
}

func (c *ChatView) boundedDisplayText(content string) string {
	if c.memoryBytes <= 0 || len(content) <= c.memoryBytes/16 {
		return strings.Clone(content)
	}
	const notice = "\n[Display shortened]"
	end := max(0, c.memoryBytes/16-len(notice))
	for end > 0 && content[end]&0xc0 == 0x80 {
		end--
	}
	return content[:end] + notice
}

// SetStyles configures the message styles.
func (c *ChatView) SetStyles(user, assistant, system, tool, thinking backend.Style) {
	c.flushMarkdown()
	c.userStyle = user
	c.assistantStyle = assistant
	c.systemStyle = system
	c.toolStyle = tool
	c.thinkingStyle = thinking
	c.clearMarkdownCache()
}

// SetUIStyles configures scrollbar and selection styles.
func (c *ChatView) SetUIStyles(scrollbar, thumb, selection, search backend.Style) {
	c.scrollbarStyle = scrollbar
	c.scrollThumb = thumb
	c.selectionStyle = selection
	c.searchStyle = search
	c.clearMarkdownCache()
}

// SetMarkdownRenderer configures markdown rendering for the chat view.
func (c *ChatView) SetMarkdownRenderer(renderer *markdown.Renderer, codeBlockBG backend.Style) {
	c.flushMarkdown()
	c.mdRenderer = renderer
	c.codeBlockBG = codeBlockBG
	c.clearMarkdownCache()
}

// SetCodeSyntaxStyles configures the theme-aware styles applied to Tree-sitter
// captures inside fenced code blocks.
func (c *ChatView) SetCodeSyntaxStyles(text, muted, accent, accentDim, success, warning, info, errorStyle backend.Style) {
	c.flushMarkdown()
	c.syntax = codeSyntaxStyles{
		Default:   text,
		Muted:     muted,
		Accent:    accent,
		AccentDim: accentDim,
		Success:   success,
		Warning:   warning,
		Info:      info,
		Error:     errorStyle,
	}
	c.clearMarkdownCache()
}

// OnScrollChange sets a callback for scroll position changes.
func (c *ChatView) OnScrollChange(fn func(top, total, viewHeight int)) {
	c.onScrollChange = fn
}

// AddMessage adds a message to the chat.
func (c *ChatView) AddMessage(content, source string) {
	c.flushMarkdown()
	content = c.boundedDisplayText(content)
	if source == "thinking" && strings.TrimSpace(content) == "" {
		c.buffer.AppendAuxLine("  ◦ thinking...", scrollback.LineStyle{
			FG:     extractFG(c.thinkingStyle),
			Italic: true,
			Dim:    true,
		}, "thinking")
		return
	}
	lines := c.buildMessageLines(content, source)
	c.buffer.AppendMessage(lines)
	c.lastSource = source
	c.lastContent = content
}

// AddTargetMessage appends a message with an identity for later updates.
// The caller retains the source text for streaming updates.
func (c *ChatView) AddTargetMessage(id uint64, content, source string) {
	c.flushMarkdown()
	c.lastSource, c.lastContent = "", ""
	c.buffer.AppendTargetMessage(id, c.buildMessageLines(content, source))
}

// AddTargetMessageBefore inserts a target ahead of a surviving anchor.
func (c *ChatView) AddTargetMessageBefore(id, beforeID uint64, content, source string) bool {
	return c.currentBuffer().InsertTargetMessageBefore(id, beforeID, c.buildMessageLines(content, source))
}

// ReplaceTargetText updates an existing target without touching later messages.
func (c *ChatView) ReplaceTargetText(id uint64, content string) bool {
	// Source is carried by the surviving target lines, not by an unbounded map.
	source, ok := c.currentBuffer().TargetSource(id)
	if !ok {
		return false
	}
	return c.buffer.ReplaceTargetMessage(id, c.buildMessageLines(content, source))
}

// EndTarget retires the identity after streaming completes.
func (c *ChatView) EndTarget(id uint64) { c.currentBuffer().EndTarget(id) }

// AppendText appends text to the last message (for streaming).
func (c *ChatView) AppendText(text string) {
	if c.mdRenderer == nil || c.lastSource == "" {
		c.buffer.AppendText(text)
		c.notifyScroll()
		return
	}
	if c.memoryBytes > 0 {
		// One extra byte lets boundedDisplayText detect truncation at flush.
		room := c.memoryBytes/16 + 1 - len(c.lastContent) - c.pendingMarkdown.Len()
		text = text[:min(len(text), max(0, room))]
	}
	c.pendingMarkdown.WriteString(text)
}

// Multiple chunks can arrive between frames. Flush before reading or mutating
// the transcript so each frame parses at most one accumulated update.
func (c *ChatView) flushMarkdown() {
	if c.pendingMarkdown.Len() == 0 {
		return
	}
	c.lastContent += c.pendingMarkdown.String()
	c.pendingMarkdown.Reset()
	if c.memoryBytes > 0 && len(c.lastContent) > c.memoryBytes/16 {
		c.lastContent = c.boundedDisplayText(c.lastContent)
	}
	c.buffer.ReplaceLastMessage(c.buildMessageLines(c.lastContent, c.lastSource))
	c.notifyScroll()
}

func (c *ChatView) currentBuffer() *scrollback.Buffer {
	c.flushMarkdown()
	return c.buffer
}

// ReplaceText replaces the content of the last message while preserving its source.
func (c *ChatView) ReplaceText(content string) {
	if c.lastSource == "" {
		return
	}
	content = c.boundedDisplayText(content)
	c.pendingMarkdown.Reset()
	c.lastContent = content
	c.buffer.ReplaceLastMessage(c.buildMessageLines(content, c.lastSource))
}

func (c *ChatView) buildMessageLines(content, source string) []scrollback.Line {
	lines := c.messageBodyLines(content, source)
	lines = prependConversationSeparator(lines, source)
	lines = ensureMessageLines(lines, source)
	c.applyUserPromptPrefix(lines, source)
	return lines
}

func (c *ChatView) messageBodyLines(content, source string) []scrollback.Line {
	width := 0
	if c.mdRenderer != nil {
		width = c.markdownRenderWidth()
	}
	limit := c.markdownCacheLimit()
	if limit > 0 && len(content) <= limit {
		for _, e := range c.mdCache {
			if e.width == width && e.source == source && e.content == content {
				return cloneBodyLines(e.lines)
			}
		}
	}
	var lines []scrollback.Line
	if c.mdRenderer != nil {
		lines = c.renderMarkdownLines(content, source)
	} else {
		lines = c.renderPlainLines(content, source)
	}
	if limit > 0 {
		entryBytes := estimateBodyLinesBytes(content, source, lines)
		if entryBytes <= limit {
			stored := cloneBodyLines(lines)
			storedContent := strings.Clone(content)
			for len(c.mdCache) >= 64 || c.mdCacheBytes+entryBytes > limit {
				if len(c.mdCache) == 0 {
					break
				}
				c.mdCacheBytes -= c.mdCache[0].bytes
				c.mdCache[0] = mdCacheEntry{}
				c.mdCache = c.mdCache[1:]
			}
			if len(c.mdCache) < 64 && c.mdCacheBytes+entryBytes <= limit {
				c.mdCache = append(c.mdCache, mdCacheEntry{width: width, source: source, content: storedContent, lines: stored, bytes: entryBytes})
				c.mdCacheBytes += entryBytes
			}
		}
	}
	return lines
}

func prependConversationSeparator(lines []scrollback.Line, source string) []scrollback.Line {
	if !isConversationSource(source) {
		return lines
	}
	return append([]scrollback.Line{{Content: "", Source: source}}, lines...)
}

func isConversationSource(source string) bool {
	return source == "user" || source == "assistant"
}

func ensureMessageLines(lines []scrollback.Line, source string) []scrollback.Line {
	if len(lines) == 0 {
		return []scrollback.Line{{Content: "", Source: source}}
	}
	return lines
}

func (c *ChatView) applyUserPromptPrefix(lines []scrollback.Line, source string) {
	if source != "user" {
		return
	}

	prefix := []scrollback.Span{{Text: "▶ ", Style: c.userStyle.Bold(true)}}
	for idx := range lines {
		if idx == 0 && lines[idx].Content == "" {
			continue
		}
		lines[idx].Prefix = prependPrefix(lines[idx].Prefix, prefix)
	}
}

func (c *ChatView) renderPlainLines(content, source string) []scrollback.Line {
	style := c.styleForSource(source)
	lineStyle := scrollback.LineStyle{
		FG:     extractFG(style),
		Bold:   isBold(style),
		Italic: isItalic(style),
		Dim:    isDim(style),
	}

	parts := strings.Split(content, "\n")
	lines := make([]scrollback.Line, 0, len(parts))
	for _, part := range parts {
		spans := []scrollback.Span{{Text: part, Style: style}}
		lines = append(lines, scrollback.Line{
			Content: part,
			Style:   lineStyle,
			Source:  source,
			Spans:   spans,
		})
	}
	return lines
}

func (c *ChatView) renderMarkdownLines(content, source string) []scrollback.Line {
	mdLines := prepareMarkdownForWorkspace(c.mdRenderer.RenderWidth(source, markdownPPForTerminal(content), c.markdownRenderWidth()))
	lines := make([]scrollback.Line, 0, len(mdLines))
	for _, line := range mdLines {
		spans := convertMarkdownSpans(line.Spans)
		prefix := convertMarkdownSpans(line.Prefix)
		text := spansText(spans)
		if line.BlankLine {
			text = ""
		}
		lines = append(lines, scrollback.Line{
			Content:      text,
			Spans:        spans,
			Prefix:       prefix,
			Source:       source,
			IsCode:       line.IsCode,
			IsCodeHeader: line.IsCodeHeader,
			Language:     line.Language,
		})
	}
	c.applyTreeSitterHighlights(lines)
	return lines
}

func (c *ChatView) markdownRenderWidth() int {
	viewport := chatViewport(c.bounds)
	if viewport.Width <= 2 {
		return maxChatTextWidth
	}
	return min(maxChatTextWidth, viewport.Width-2)
}

func convertMarkdownSpans(spans []markdown.StyledSpan) []scrollback.Span {
	if len(spans) == 0 {
		return nil
	}
	out := make([]scrollback.Span, 0, len(spans))
	for _, span := range spans {
		if span.Text == "" {
			continue
		}
		out = append(out, scrollback.Span{
			Text:  span.Text,
			Style: compositorToBackendStyle(span.Style),
		})
	}
	return out
}

func spansText(spans []scrollback.Span) string {
	var b strings.Builder
	for _, span := range spans {
		b.WriteString(span.Text)
	}
	return b.String()
}

func prependPrefix(existing, prefix []scrollback.Span) []scrollback.Span {
	if len(prefix) == 0 {
		return existing
	}
	combined := make([]scrollback.Span, 0, len(prefix)+len(existing))
	combined = append(combined, prefix...)
	combined = append(combined, existing...)
	return combined
}

// RemoveThinkingIndicator removes the thinking indicator if present.
func (c *ChatView) RemoveThinkingIndicator() {
	c.currentBuffer().RemoveAuxLinesIfSource("thinking")
}

// Clear clears all messages.
func (c *ChatView) Clear() {
	c.clearMarkdownCache()
	clear(c.highlighters)
	c.highlighters = c.highlighters[:0]
	c.ClearContent()
}

// ClearContent removes messages while retaining the bounded syntax parser cache.
func (c *ChatView) ClearContent() {
	c.pendingMarkdown.Reset()
	c.buffer.Clear()
	c.lastSource = ""
	c.lastContent = ""
}

// ScrollUp scrolls up by n lines.
func (c *ChatView) ScrollUp(n int) {
	c.currentBuffer().ScrollUp(n)
	c.notifyScroll()
}

// ScrollDown scrolls down by n lines.
func (c *ChatView) ScrollDown(n int) {
	c.currentBuffer().ScrollDown(n)
	c.notifyScroll()
}

// PageUp scrolls up by one page.
func (c *ChatView) PageUp() {
	c.currentBuffer().PageUp()
	c.notifyScroll()
}

// PageDown scrolls down by one page.
func (c *ChatView) PageDown() {
	c.currentBuffer().PageDown()
	c.notifyScroll()
}

// ScrollToTop scrolls to the beginning.
func (c *ChatView) ScrollToTop() {
	c.currentBuffer().ScrollToTop()
	c.notifyScroll()
}

// ScrollToBottom scrolls to the end.
func (c *ChatView) ScrollToBottom() {
	c.currentBuffer().ScrollToBottom()
	c.notifyScroll()
}

// ScrollPosition returns scroll position info.
func (c *ChatView) ScrollPosition() (top, total, viewHeight int) {
	return c.currentBuffer().ScrollPosition()
}

// PositionForPoint maps screen coordinates to a buffer position.
func (c *ChatView) PositionForPoint(x, y int) (line, col int, ok bool) {
	bounds := chatViewport(c.bounds)
	if x < bounds.X || y < bounds.Y || y >= bounds.Y+bounds.Height {
		return 0, 0, false
	}
	if x >= bounds.X+bounds.Width-1 {
		return 0, 0, false
	}
	row := y - bounds.Y
	column := x - bounds.X
	return c.currentBuffer().PositionForView(row, column)
}

// StartSelection begins text selection.
func (c *ChatView) StartSelection(line, col int) {
	c.currentBuffer().StartSelection(line, col)
}

// UpdateSelection extends the selection.
func (c *ChatView) UpdateSelection(line, col int) {
	c.currentBuffer().UpdateSelection(line, col)
}

// EndSelection finishes selection.
func (c *ChatView) EndSelection() {
	c.currentBuffer().EndSelection()
}

// ClearSelection clears any active selection.
func (c *ChatView) ClearSelection() {
	c.currentBuffer().ClearSelection()
}

// HasSelection returns true if a selection exists.
func (c *ChatView) HasSelection() bool {
	return c.currentBuffer().HasSelection()
}

// SelectionText returns the selected text.
func (c *ChatView) SelectionText() string {
	return c.currentBuffer().GetSelection()
}

// Search highlights matching text.
func (c *ChatView) Search(query string) {
	c.currentBuffer().Search(query)
}

// NextMatch moves to the next search match.
func (c *ChatView) NextMatch() {
	c.currentBuffer().NextMatch()
}

// PrevMatch moves to the previous search match.
func (c *ChatView) PrevMatch() {
	c.currentBuffer().PrevMatch()
}

// SearchMatches returns current and total matches.
func (c *ChatView) SearchMatches() (current, total int) {
	return c.currentBuffer().SearchMatches()
}

// ClearSearch clears search highlighting.
func (c *ChatView) ClearSearch() {
	c.currentBuffer().Search("")
}

// LatestCodeBlock returns the most recent code block content.
func (c *ChatView) LatestCodeBlock() (language, code string, ok bool) {
	return c.currentBuffer().LatestCodeBlock()
}

// Measure returns the preferred size.
func (c *ChatView) Measure(constraints runtime.Constraints) runtime.Size {
	// ChatView expands to fill available space
	return runtime.Size{
		Width:  constraints.MaxWidth,
		Height: constraints.MaxHeight,
	}
}

// Layout updates the scrollback buffer size.
func (c *ChatView) Layout(bounds runtime.Rect) {
	c.bounds = bounds
	viewport := chatViewport(bounds)
	c.buffer.Resize(viewport.Width, viewport.Height)
}

// Render draws the chat view.
func (c *ChatView) Render(ctx runtime.RenderContext) {
	bounds := c.bounds
	if bounds.Width == 0 || bounds.Height == 0 {
		return
	}

	ctx.Buffer.Fill(bounds, ' ', backend.DefaultStyle())
	viewport := chatViewport(bounds)
	c.renderVisibleLines(ctx, c.currentBuffer().GetVisibleLines(), viewport)
	c.renderScrollbar(ctx, viewport)
}

func (c *ChatView) renderVisibleLines(ctx runtime.RenderContext, lines []scrollback.VisibleLine, bounds runtime.Rect) {
	for i, line := range lines {
		if i >= bounds.Height {
			break
		}
		c.renderVisibleLine(ctx, bounds, line, bounds.Y+i)
	}
}

func (c *ChatView) renderVisibleLine(ctx runtime.RenderContext, bounds runtime.Rect, line scrollback.VisibleLine, y int) {
	if line.Selected {
		c.renderSelectedLine(ctx, bounds, line, y)
		return
	}
	if len(line.Spans) > 0 {
		c.renderSpanLine(ctx, bounds, line, y)
		return
	}
	c.renderPlainLine(ctx, bounds, line, y)
}

func (c *ChatView) renderSelectedLine(ctx runtime.RenderContext, bounds runtime.Rect, line scrollback.VisibleLine, y int) {
	maxX := chatContentMaxX(bounds)
	x := renderChatText(ctx.Buffer, bounds.X, y, maxX, line.Content, c.selectionStyle)
	fillChatRow(ctx.Buffer, x, y, maxX, c.selectionStyle)
}

func (c *ChatView) renderSpanLine(ctx runtime.RenderContext, bounds runtime.Rect, line scrollback.VisibleLine, y int) {
	maxX := chatContentMaxX(bounds)
	highlights := newHighlightCursor(line.SearchHighlights)

	x := bounds.X
	pos := 0
	for _, span := range line.Spans {
		for _, r := range span.Text {
			if x >= maxX {
				break
			}
			style := span.Style
			if highlights.at(pos) {
				style = c.searchStyle
			}
			ctx.Buffer.Set(x, y, r, style)
			x++
			pos++
		}
		if x >= maxX {
			break
		}
	}

	if line.IsCode {
		fillChatRow(ctx.Buffer, x, y, maxX, c.codeBlockBG)
	}
}

func (c *ChatView) renderPlainLine(ctx runtime.RenderContext, bounds runtime.Rect, line scrollback.VisibleLine, y int) {
	maxX := chatContentMaxX(bounds)
	x := renderChatText(ctx.Buffer, bounds.X, y, maxX, line.Content, c.plainLineStyle(line))
	if line.IsCode {
		fillChatRow(ctx.Buffer, x, y, maxX, c.codeBlockBG)
	}
}

func (c *ChatView) plainLineStyle(line scrollback.VisibleLine) backend.Style {
	style := c.styleForSource(line.Source)
	if line.Style.Bold {
		style = style.Bold(true)
	}
	if line.Style.Italic {
		style = style.Italic(true)
	}
	if line.Style.Dim {
		style = style.Dim(true)
	}
	return style
}

func chatContentMaxX(bounds runtime.Rect) int {
	return bounds.X + max(0, bounds.Width-1)
}

// Both renderers visit rune positions in ascending order. Most sources
// already supply sorted positions, so only unsorted input needs a copy.
type highlightCursor []int

func newHighlightCursor(indices []int) highlightCursor {
	if !slices.IsSorted(indices) {
		indices = slices.Clone(indices)
		slices.Sort(indices)
	}
	return indices
}

func (h *highlightCursor) at(pos int) bool {
	for len(*h) > 0 && (*h)[0] < pos {
		*h = (*h)[1:]
	}
	return len(*h) > 0 && (*h)[0] == pos
}

func renderChatText(buf *runtime.Buffer, x, y, maxX int, text string, style backend.Style) int {
	for _, r := range text {
		if x >= maxX {
			break
		}
		buf.Set(x, y, r, style)
		x++
	}
	return x
}

func fillChatRow(buf *runtime.Buffer, x, y, maxX int, style backend.Style) {
	for ; x < maxX; x++ {
		buf.Set(x, y, ' ', style)
	}
}

// renderScrollbar draws a semantic scrollbar with turn bookmarks.
func (c *ChatView) renderScrollbar(ctx runtime.RenderContext, bounds runtime.Rect) {
	c.renderSemanticScrollbar(ctx, bounds)
}

func chatViewport(bounds runtime.Rect) runtime.Rect {
	maxWidth := maxChatTextWidth + 2 // wrapping inset plus scrollbar
	width := min(bounds.Width, maxWidth)
	return runtime.Rect{
		X:      bounds.X + max(0, (bounds.Width-width)/2),
		Y:      bounds.Y,
		Width:  width,
		Height: bounds.Height,
	}
}

// HandleMessage processes input events.
func (c *ChatView) HandleMessage(msg runtime.Message) runtime.HandleResult {
	if mouse, ok := msg.(runtime.MouseMsg); ok {
		return c.handleScrollbarMouse(mouse)
	}
	key, ok := msg.(runtime.KeyMsg)
	if !ok {
		return runtime.Unhandled()
	}

	switch key.Key {
	case terminal.KeyUp:
		c.ScrollUp(1)
		return runtime.Handled()
	case terminal.KeyDown:
		c.ScrollDown(1)
		return runtime.Handled()
	case terminal.KeyPageUp:
		c.PageUp()
		return runtime.Handled()
	case terminal.KeyPageDown:
		c.PageDown()
		return runtime.Handled()
	}

	return runtime.Unhandled()
}

func (c *ChatView) styleForSource(source string) backend.Style {
	switch source {
	case "user":
		return c.userStyle
	case "assistant":
		return c.assistantStyle
	case "system":
		return c.systemStyle
	case "tool":
		return c.toolStyle
	case "thinking":
		return c.thinkingStyle
	default:
		return c.assistantStyle
	}
}

func (c *ChatView) notifyScroll() {
	if c.onScrollChange != nil {
		top, total, viewH := c.buffer.ScrollPosition()
		c.onScrollChange(top, total, viewH)
	}
}

// Style helper functions - extract info from backend.Style
func extractFG(s backend.Style) uint32 {
	fg, _, _ := s.Decompose()
	if fg.IsRGB() {
		r, g, b := fg.RGB()
		return (uint32(r) << 16) | (uint32(g) << 8) | uint32(b)
	}
	return uint32(fg)
}

func isBold(s backend.Style) bool {
	_, _, attrs := s.Decompose()
	return attrs&backend.AttrBold != 0
}

func isItalic(s backend.Style) bool {
	_, _, attrs := s.Decompose()
	return attrs&backend.AttrItalic != 0
}

func isDim(s backend.Style) bool {
	_, _, attrs := s.Decompose()
	return attrs&backend.AttrDim != 0
}

func compositorToBackendStyle(cs compositor.Style) backend.Style {
	style := backend.DefaultStyle()

	if cs.FG.Mode == compositor.ColorModeRGB {
		r := uint8((cs.FG.Value >> 16) & 0xFF)
		g := uint8((cs.FG.Value >> 8) & 0xFF)
		b := uint8(cs.FG.Value & 0xFF)
		style = style.Foreground(backend.ColorRGB(r, g, b))
	} else if cs.FG.Mode != compositor.ColorModeDefault {
		style = style.Foreground(backend.Color(cs.FG.Value & 0xFF))
	}

	if cs.BG.Mode == compositor.ColorModeRGB {
		r := uint8((cs.BG.Value >> 16) & 0xFF)
		g := uint8((cs.BG.Value >> 8) & 0xFF)
		b := uint8(cs.BG.Value & 0xFF)
		style = style.Background(backend.ColorRGB(r, g, b))
	} else if cs.BG.Mode != compositor.ColorModeDefault {
		style = style.Background(backend.Color(cs.BG.Value & 0xFF))
	}

	if cs.Bold {
		style = style.Bold(true)
	}
	if cs.Italic {
		style = style.Italic(true)
	}
	if cs.Underline {
		style = style.Underline(true)
	}
	if cs.Dim {
		style = style.Dim(true)
	}

	return style
}
