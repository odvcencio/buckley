// Package scrollback provides app-owned conversation history with selection and search.
package scrollback

import (
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"m31labs.dev/fluffyui/backend"
)

// Buffer stores conversation history with efficient scrolling and selection.
type Buffer struct {
	mu sync.RWMutex

	// Content
	lines     []Line
	maxLines  int
	maxBytes  int
	bytes     int
	totalRows int // Total rendered rows (accounting for wrapping)

	// Viewport
	width      int
	height     int
	scrollTop  int // First visible line index
	scrollMode ScrollMode

	// Selection
	selStart     Position
	selEnd       Position
	selecting    bool
	hasSelection bool

	// Search
	searchQuery      string
	searchQueryLower string
	searchMatches    []Position
	searchIndex      int

	// Last message tracking for streaming replacement
	lastMessageStart int
	hasLastMessage   bool
}

// Span represents a styled run of text.
type Span struct {
	Text  string
	Style backend.Style
}

// WrappedLine represents a wrapped line with optional styling.
type WrappedLine struct {
	Text  string
	Spans []Span
}

// Line represents a single line in the buffer.
type Line struct {
	Content      string
	TargetID     uint64
	Targeted     bool
	Auxiliary    bool
	Style        LineStyle
	Timestamp    time.Time
	Source       string // "user", "assistant", "system", "tool"
	Spans        []Span
	Prefix       []Span        // Prefix for the first wrapped row; continuations keep its indent
	Wrapped      []WrappedLine // Pre-computed wrapped lines
	IsCode       bool
	IsCodeHeader bool
	Language     string
}

// LineStyle defines visual styling for a line.
type LineStyle struct {
	Prefix string // e.g., ">" for user, "●" for assistant
	FG     uint32 // Foreground color (RGB)
	BG     uint32 // Background color (RGB)
	Bold   bool
	Italic bool
	Dim    bool
}

// Position represents a location in the buffer.
type Position struct {
	Line   int
	Column int
}

// ScrollMode defines scrolling behavior.
type ScrollMode int

const (
	ScrollModeFollow ScrollMode = iota // Auto-scroll to bottom on new content
	ScrollModeManual                   // User is scrolling, don't auto-follow
)

// DefaultMaxLines is the default history limit.
const DefaultMaxLines = 10000

const DefaultMaxBytes = 8 << 20

// NewBuffer creates a new scrollback buffer.
func NewBuffer(width, height int) *Buffer {
	return &Buffer{
		maxLines:   DefaultMaxLines,
		maxBytes:   DefaultMaxBytes,
		width:      width,
		height:     height,
		scrollMode: ScrollModeFollow,
		lines:      make([]Line, 0, 256),
	}
}

// SetMaxLines sets the maximum number of lines to retain.
func (b *Buffer) SetMaxLines(max int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.maxLines = max
	b.trimExcess()
}

func (b *Buffer) SetMaxBytes(max int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.maxBytes = max
	b.trimExcess()
}

// CurrentBytes reports the tracked byte size retained in the buffer.
func (b *Buffer) CurrentBytes() int {
	if b == nil {
		return 0
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.bytes
}

// MaxBytes reports the configured maximum retained bytes for the buffer.
func (b *Buffer) MaxBytes() int {
	if b == nil {
		return 0
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.maxBytes
}

// Resize updates viewport dimensions.
func (b *Buffer) Resize(width, height int) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if width == b.width && height == b.height {
		return
	}

	b.width = width
	b.height = height

	// Rewrap all lines
	b.rewrapAll()

	// Adjust scroll position
	if b.scrollMode == ScrollModeFollow {
		b.scrollToBottom()
	} else {
		b.clampScroll()
	}
}

// AppendLine adds a new line to the buffer.
func (b *Buffer) AppendLine(content string, style LineStyle, source string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	line := Line{
		Content:   content,
		Style:     style,
		Timestamp: time.Now(),
		Source:    source,
	}
	b.appendLineLocked(line, true)
}

// AppendStyledLine adds a styled line with spans and prefix.
func (b *Buffer) AppendStyledLine(content string, spans, prefix []Span, source string, isCode bool, language string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	line := Line{
		Content:   content,
		Timestamp: time.Now(),
		Source:    source,
		Spans:     spans,
		Prefix:    prefix,
		IsCode:    isCode,
		Language:  language,
	}
	b.appendLineLocked(line, true)
}

// AppendAuxLine appends a line without marking it as the last message.
func (b *Buffer) AppendAuxLine(content string, style LineStyle, source string) {
	b.mu.Lock()
	defer b.mu.Unlock()

	line := Line{
		Content:   content,
		Style:     style,
		Timestamp: time.Now(),
		Source:    source,
		Auxiliary: true,
	}
	b.appendLineLocked(line, false)
}

// AppendMessage appends multiple lines as a single message.
func (b *Buffer) AppendMessage(lines []Line) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.lastMessageStart = len(b.lines)
	b.hasLastMessage = true
	for _, line := range lines {
		b.appendLineLocked(line, false)
	}
}

// ReplaceLastMessage replaces the last message's lines with new ones.
func (b *Buffer) ReplaceLastMessage(lines []Line) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.hasLastMessage {
		b.lastMessageStart = len(b.lines)
		b.hasLastMessage = true
	}

	if b.lastMessageStart < len(b.lines) {
		for i := b.lastMessageStart; i < len(b.lines); i++ {
			b.totalRows -= len(b.lines[i].Wrapped)
			b.bytes -= lineRetainedBytes(b.lines[i])
			b.lines[i] = Line{}
		}
		b.spliceSearchLocked(b.lastMessageStart, len(b.lines), b.lastMessageStart)
		b.lines = b.lines[:b.lastMessageStart]
	}

	if b.hasSelection && (b.selStart.Line >= b.lastMessageStart || b.selEnd.Line >= b.lastMessageStart) {
		b.selecting = false
		b.hasSelection = false
		b.selStart = Position{}
		b.selEnd = Position{}
	}

	for _, line := range lines {
		b.appendLineLocked(line, false)
	}
}

// AppendTargetMessage appends a message whose surviving lines can be replaced by ID.
func (b *Buffer) AppendTargetMessage(id uint64, lines []Line) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lastMessageStart = len(b.lines)
	b.hasLastMessage = true
	for _, line := range lines {
		line.Targeted, line.TargetID = true, id
		b.appendLineLocked(line, false)
	}
}

// TargetSource returns the source of a still-visible target.
func (b *Buffer) TargetSource(id uint64) (string, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for i := len(b.lines) - 1; i >= 0; i-- {
		if b.lines[i].Targeted && b.lines[i].TargetID == id {
			return b.lines[i].Source, true
		}
	}
	return "", false
}

// ReplaceTargetMessage replaces only the surviving contiguous lines for id.
// A fully evicted or ended target is never redirected to another message.
func (b *Buffer) ReplaceTargetMessage(id uint64, lines []Line) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	end := len(b.lines)
	for end > 0 && !(b.lines[end-1].Targeted && b.lines[end-1].TargetID == id) {
		end--
	}
	if end == 0 {
		return false
	}
	start := end - 1
	for start > 0 && b.lines[start-1].Targeted && b.lines[start-1].TargetID == id {
		start--
	}
	b.spliceTargetLocked(start, end, id, lines)
	return true
}

// InsertTargetMessageBefore inserts a target immediately before a live anchor.
func (b *Buffer) InsertTargetMessageBefore(id, beforeID uint64, lines []Line) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	start := -1
	for i := range b.lines {
		if b.lines[i].Targeted && b.lines[i].TargetID == beforeID {
			start = i
			break
		}
	}
	if start < 0 {
		return false
	}
	b.spliceTargetLocked(start, start, id, lines)
	return true
}

func (b *Buffer) spliceTargetLocked(start, end int, id uint64, lines []Line) {
	if len(lines) == 0 {
		lines = []Line{{}}
	}
	rowsBefore := 0
	if b.scrollMode == ScrollModeManual {
		for _, line := range b.lines[:start] {
			rowsBefore += len(line.Wrapped)
		}
	}
	oldRows := 0
	for _, line := range b.lines[start:end] {
		oldRows += len(line.Wrapped)
		b.bytes -= lineRetainedBytes(line)
	}
	prepared := make([]Line, len(lines))
	for i, line := range lines {
		line.Targeted, line.TargetID = true, id
		if line.Timestamp.IsZero() {
			line.Timestamp = time.Now()
		}
		line.Content, line.Source, line.Language = strings.Clone(line.Content), strings.Clone(line.Source), strings.Clone(line.Language)
		line.Style.Prefix = strings.Clone(line.Style.Prefix)
		line.Spans, line.Prefix = cloneLineSpans(line.Spans), cloneLineSpans(line.Prefix)
		line.Wrapped = wrapLineWithSpans(line.Content, line.Spans, line.Prefix, b.width-2, line.IsCode)
		prepared[i] = line
		b.totalRows += len(line.Wrapped)
		b.bytes += lineRetainedBytes(line)
	}
	b.totalRows -= oldRows
	newRows := 0
	for _, line := range prepared {
		newRows += len(line.Wrapped)
	}
	if b.scrollMode == ScrollModeManual && b.scrollTop >= rowsBefore+oldRows {
		b.scrollTop += newRows - oldRows
	}
	delta := len(prepared) - (end - start)
	if end == len(b.lines) {
		clear(b.lines[start:end])
		b.lines = append(b.lines[:start], prepared...)
	} else {
		updated := make([]Line, 0, len(b.lines)+delta)
		updated = append(updated, b.lines[:start]...)
		updated = append(updated, prepared...)
		updated = append(updated, b.lines[end:]...)
		b.lines = updated
	}
	if b.hasLastMessage {
		if b.lastMessageStart >= end {
			b.lastMessageStart += delta
		} else if b.lastMessageStart >= start {
			b.lastMessageStart = start
		}
	}
	if b.hasSelection || b.selecting {
		first, last := min(b.selStart.Line, b.selEnd.Line), max(b.selStart.Line, b.selEnd.Line)
		if start != end && first < end && last >= start {
			b.selecting, b.hasSelection = false, false
			b.selStart, b.selEnd = Position{}, Position{}
		} else {
			if b.selStart.Line >= end {
				b.selStart.Line += delta
			}
			if b.selEnd.Line >= end {
				b.selEnd.Line += delta
			}
		}
	}
	b.spliceSearchLocked(start, end, start+len(prepared))
	b.trimExcess()
	if b.scrollMode == ScrollModeFollow {
		b.scrollToBottom()
	} else {
		b.clampScroll()
	}
}

// EndTarget retires the identity without changing the visible message.
func (b *Buffer) EndTarget(id uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.lines {
		if b.lines[i].Targeted && b.lines[i].TargetID == id {
			b.lines[i].Targeted = false
		}
	}
}

// AppendText appends text to the last line (for streaming).
func (b *Buffer) AppendText(text string) {
	if text == "" {
		return
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if len(b.lines) == 0 || b.lines[len(b.lines)-1].Targeted {
		return
	}

	last := &b.lines[len(b.lines)-1]
	oldRows := len(last.Wrapped)
	oldBytes := lineRetainedBytes(*last)

	last.Content += text
	if len(last.Spans) > 0 {
		lastSpan := &last.Spans[len(last.Spans)-1]
		lastSpan.Text += text
	}
	last.Wrapped = wrapLineWithSpans(last.Content, last.Spans, last.Prefix, b.width-2, last.IsCode)

	b.totalRows += len(last.Wrapped) - oldRows
	b.bytes += lineRetainedBytes(*last) - oldBytes
	b.spliceSearchLocked(len(b.lines)-1, len(b.lines), len(b.lines))
	b.trimExcess()

	if b.scrollMode == ScrollModeFollow {
		b.scrollToBottom()
	}
}

func (b *Buffer) appendLineLocked(line Line, trackMessage bool) {
	if trackMessage {
		b.lastMessageStart = len(b.lines)
		b.hasLastMessage = true
	}

	if line.Timestamp.IsZero() {
		line.Timestamp = time.Now()
	}
	line.Content = strings.Clone(line.Content)
	line.Source = strings.Clone(line.Source)
	line.Language = strings.Clone(line.Language)
	line.Style.Prefix = strings.Clone(line.Style.Prefix)
	line.Spans = cloneLineSpans(line.Spans)
	line.Prefix = cloneLineSpans(line.Prefix)
	line.Wrapped = wrapLineWithSpans(line.Content, line.Spans, line.Prefix, b.width-2, line.IsCode)

	b.lines = append(b.lines, line)
	if b.searchQueryLower != "" {
		b.searchMatches = b.appendSearchMatches(b.searchMatches, len(b.lines)-1, len(b.lines))
	}
	b.totalRows += len(line.Wrapped)
	b.bytes += lineRetainedBytes(line)

	b.trimExcess()

	// Auto-scroll if following
	if b.scrollMode == ScrollModeFollow {
		b.scrollToBottom()
	}
}

// Clear removes all content.
func (b *Buffer) Clear() {
	b.mu.Lock()
	defer b.mu.Unlock()

	clear(b.lines)
	b.lines = nil
	b.bytes = 0
	b.totalRows = 0
	b.scrollTop = 0
	// Clear selection inline (already holding lock)
	b.selecting = false
	b.hasSelection = false
	b.selStart = Position{}
	b.selEnd = Position{}
	b.searchQuery = ""
	b.searchQueryLower = strings.ToLower(b.searchQuery)
	b.searchMatches = nil
	b.lastMessageStart = 0
	b.hasLastMessage = false
}

// RemoveAuxLinesIfSource removes all auxiliary lines of the given source.
func (b *Buffer) RemoveAuxLinesIfSource(source string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	removedAny := false
	for index := len(b.lines) - 1; index >= 0; index-- {
		removed := b.lines[index]
		if !removed.Auxiliary || removed.Source != source {
			continue
		}
		removedAny = true
		if b.scrollMode == ScrollModeManual {
			rowsBefore := 0
			for _, line := range b.lines[:index] {
				rowsBefore += len(line.Wrapped)
			}
			if b.scrollTop >= rowsBefore+len(removed.Wrapped) {
				b.scrollTop -= len(removed.Wrapped)
			}
		}
		b.totalRows -= len(removed.Wrapped)
		b.bytes -= lineRetainedBytes(removed)
		copy(b.lines[index:], b.lines[index+1:])
		b.lines[len(b.lines)-1] = Line{}
		b.lines = b.lines[:len(b.lines)-1]
		if b.hasSelection || b.selecting {
			first, last := min(b.selStart.Line, b.selEnd.Line), max(b.selStart.Line, b.selEnd.Line)
			if first <= index && last >= index {
				b.selecting, b.hasSelection = false, false
				b.selStart, b.selEnd = Position{}, Position{}
			} else {
				if b.selStart.Line > index {
					b.selStart.Line--
				}
				if b.selEnd.Line > index {
					b.selEnd.Line--
				}
			}
		}
		if b.hasLastMessage {
			if b.lastMessageStart > index {
				b.lastMessageStart--
			}
			if b.lastMessageStart >= len(b.lines) {
				b.hasLastMessage = false
				b.lastMessageStart = 0
			}
		}
	}
	if !removedAny {
		return false
	}
	b.searchLocked(b.searchQuery)
	if b.scrollMode == ScrollModeFollow {
		b.scrollToBottom()
	} else {
		b.clampScroll()
	}
	return true
}

// ScrollUp moves viewport up by n lines.
func (b *Buffer) ScrollUp(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.scrollMode = ScrollModeManual
	b.scrollTop -= n
	b.clampScroll()
}

// ScrollDown moves viewport down by n lines.
func (b *Buffer) ScrollDown(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.scrollTop += n
	b.clampScroll()

	// Resume following if at bottom
	if b.scrollTop >= b.totalRows-b.height {
		b.scrollMode = ScrollModeFollow
	}
}

// ScrollToTop moves to the beginning.
func (b *Buffer) ScrollToTop() {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.scrollMode = ScrollModeManual
	b.scrollTop = 0
}

// ScrollToBottom moves to the end.
func (b *Buffer) ScrollToBottom() {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.scrollToBottom()
	b.scrollMode = ScrollModeFollow
}

// PageUp scrolls up by viewport height.
func (b *Buffer) PageUp() {
	b.ScrollUp(b.height - 1)
}

// PageDown scrolls down by viewport height.
func (b *Buffer) PageDown() {
	b.ScrollDown(b.height - 1)
}

// StartSelection begins text selection at position.
func (b *Buffer) StartSelection(line, col int) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.selStart = Position{Line: line, Column: col}
	b.selEnd = b.selStart
	b.selecting = true
	b.hasSelection = false
}

// UpdateSelection extends selection to position.
func (b *Buffer) UpdateSelection(line, col int) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.selecting {
		return
	}

	b.selEnd = Position{Line: line, Column: col}
	b.hasSelection = b.selStart != b.selEnd
}

// EndSelection finishes selection.
func (b *Buffer) EndSelection() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.selecting = false
}

// ClearSelection removes selection.
func (b *Buffer) ClearSelection() {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.selecting = false
	b.hasSelection = false
	b.selStart = Position{}
	b.selEnd = Position{}
}

// GetSelection returns selected text.
func (b *Buffer) GetSelection() string {
	b.mu.RLock()
	defer b.mu.RUnlock()

	if !b.hasSelection {
		return ""
	}

	start, end := b.selStart, b.selEnd
	if start.Line > end.Line || (start.Line == end.Line && start.Column > end.Column) {
		start, end = end, start
	}

	var result strings.Builder

	for i := start.Line; i <= end.Line && i < len(b.lines); i++ {
		line := b.lines[i].Content

		startCol := 0
		endCol := len(line)

		if i == start.Line {
			startCol = min(start.Column, len(line))
		}
		if i == end.Line {
			endCol = min(end.Column, len(line))
		}

		if startCol < endCol {
			result.WriteString(line[startCol:endCol])
		}

		if i < end.Line {
			result.WriteRune('\n')
		}
	}

	return result.String()
}

// HasSelection returns true if text is selected.
func (b *Buffer) HasSelection() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.hasSelection
}

// Search finds matches for query.
func (b *Buffer) Search(query string) int {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.searchLocked(query)
}

func (b *Buffer) searchLocked(query string) int {
	b.searchQuery = query
	b.searchQueryLower = strings.ToLower(b.searchQuery)
	b.searchMatches = nil
	b.searchIndex = 0

	if query == "" {
		return 0
	}

	b.searchMatches = b.appendSearchMatches(nil, 0, len(b.lines))
	return len(b.searchMatches)
}

// spliceSearchLocked updates the sorted matches for lines [start, oldEnd)
// replaced by [start, newEnd). The usual streaming update is at the tail.
func (b *Buffer) spliceSearchLocked(start, oldEnd, newEnd int) {
	if b.searchQueryLower == "" {
		return
	}
	b.searchIndex = 0
	matches := b.searchMatches
	first := sort.Search(len(matches), func(i int) bool { return matches[i].Line >= start })
	if first == len(matches) || matches[len(matches)-1].Line < oldEnd {
		b.searchMatches = b.appendSearchMatches(matches[:first], start, newEnd)
		return
	}

	last := sort.Search(len(matches), func(i int) bool { return matches[i].Line >= oldEnd })
	if delta := newEnd - oldEnd; delta != 0 {
		for i := last; i < len(matches); i++ {
			matches[i].Line += delta
		}
	}
	replacement := b.appendSearchMatches(nil, start, newEnd)
	b.searchMatches = slices.Replace(matches, first, last, replacement...)
}

func (b *Buffer) appendSearchMatches(matches []Position, start, end int) []Position {
	for i := start; i < end; i++ {
		lower := strings.ToLower(b.lines[i].Content)
		for offset := 0; ; {
			idx := strings.Index(lower[offset:], b.searchQueryLower)
			if idx < 0 {
				break
			}
			matches = append(matches, Position{Line: i, Column: offset + idx})
			offset += idx + len(b.searchQueryLower)
		}
	}
	return matches
}

// NextMatch moves to next search match.
func (b *Buffer) NextMatch() bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	if len(b.searchMatches) == 0 {
		return false
	}

	b.searchIndex = (b.searchIndex + 1) % len(b.searchMatches)
	b.scrollToMatch(b.searchMatches[b.searchIndex])
	return true
}

// PrevMatch moves to previous search match.
func (b *Buffer) PrevMatch() bool {
	b.mu.Lock()
	defer b.mu.Unlock()

	if len(b.searchMatches) == 0 {
		return false
	}

	b.searchIndex--
	if b.searchIndex < 0 {
		b.searchIndex = len(b.searchMatches) - 1
	}
	b.scrollToMatch(b.searchMatches[b.searchIndex])
	return true
}

// SearchMatches returns current match info.
func (b *Buffer) SearchMatches() (current, total int) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	if len(b.searchMatches) == 0 {
		return 0, 0
	}
	return b.searchIndex + 1, len(b.searchMatches)
}

// LatestCodeBlock returns the most recent code block content.
func (b *Buffer) LatestCodeBlock() (language, code string, ok bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	end := -1
	for i := len(b.lines) - 1; i >= 0; i-- {
		if b.lines[i].IsCode {
			end = i
			break
		}
	}
	if end == -1 {
		return "", "", false
	}

	start := end
	for start-1 >= 0 && b.lines[start-1].IsCode {
		start--
	}

	for i := start; i <= end; i++ {
		if b.lines[i].Language != "" {
			language = b.lines[i].Language
			break
		}
	}

	lines := make([]string, 0, end-start+1)
	for i := start; i <= end; i++ {
		if b.lines[i].IsCodeHeader {
			continue
		}
		lines = append(lines, b.lines[i].Content)
	}
	if len(lines) == 0 {
		return language, "", false
	}

	return language, strings.Join(lines, "\n"), true
}

// GetVisibleLines returns lines currently in viewport.
func (b *Buffer) GetVisibleLines() []VisibleLine {
	b.mu.RLock()
	defer b.mu.RUnlock()

	return b.visibleLines(visibleRowRange{
		start: b.scrollTop,
		end:   b.scrollTop + b.height,
	})
}

type visibleRowRange struct {
	start int
	end   int
}

func (r visibleRowRange) contains(row int) bool {
	return row >= r.start && row < r.end
}

func (b *Buffer) visibleLines(rows visibleRowRange) []VisibleLine {
	capHint := rows.end - rows.start
	if capHint < 0 {
		capHint = 0
	}
	lines := make([]VisibleLine, 0, capHint)
	rowIndex := 0

	for lineIdx, line := range b.lines {
		n := len(line.Wrapped)
		if rowIndex+n <= rows.start {
			rowIndex += n
			continue
		}
		for wrapIdx, wrapped := range line.Wrapped {
			if rows.contains(rowIndex) {
				lines = append(lines, b.visibleLine(lineIdx, line, wrapIdx, wrapped, rowIndex-rows.start))
			}
			rowIndex++
			if rowIndex >= rows.end {
				return lines
			}
		}
	}

	return lines
}

func (b *Buffer) visibleLine(lineIdx int, line Line, wrapIdx int, wrapped WrappedLine, rowIndex int) VisibleLine {
	vl := VisibleLine{
		Content:   wrapped.Text,
		Spans:     wrapped.Spans,
		Style:     line.Style,
		Source:    line.Source,
		LineIndex: lineIdx,
		WrapIndex: wrapIdx,
		RowIndex:  rowIndex,
		IsCode:    line.IsCode,
		Language:  line.Language,
	}

	if b.hasSelection {
		vl.Selected = b.isRowSelected(lineIdx, wrapIdx, wrapped.Text)
	}
	if b.searchQuery != "" {
		vl.SearchHighlights = b.getSearchHighlights(lineIdx, wrapIdx, wrapped.Text)
	}
	return vl
}

// VisibleLine represents a line ready for rendering.
type VisibleLine struct {
	Content          string
	Spans            []Span
	Style            LineStyle
	Source           string // "user", "assistant", "system", "tool"
	LineIndex        int    // Original line index
	WrapIndex        int    // Wrap segment index
	RowIndex         int    // Row in viewport (0 = top)
	Selected         bool
	SearchHighlights []int // Column indices of search matches
	IsCode           bool
	Language         string
}

// LineCount returns total line count.
func (b *Buffer) LineCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.lines)
}

// RowCount returns total rendered row count.
func (b *Buffer) RowCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.totalRows
}

// ScrollPosition returns current scroll info.
func (b *Buffer) ScrollPosition() (top, total, viewHeight int) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.scrollTop, b.totalRows, b.height
}

// PositionForView maps a viewport row/column to a line/column position.
func (b *Buffer) PositionForView(row, col int) (line, column int, ok bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	absoluteRow, ok := b.absoluteViewRow(row, col)
	if !ok {
		return 0, 0, false
	}

	wrapped, ok := findWrappedRow(b.lines, absoluteRow)
	if !ok {
		return 0, 0, false
	}

	runeColumn := wrapped.contentColumn(col)
	position := wrapped.contentByteOffset + runeOffsetToByte(wrapped.content[wrapped.contentByteOffset:], runeColumn)
	return wrapped.lineIndex, position, true
}

func (b *Buffer) absoluteViewRow(row, col int) (int, bool) {
	if row < 0 || row >= b.height || col < 0 {
		return 0, false
	}
	absoluteRow := b.scrollTop + row
	if absoluteRow < 0 || absoluteRow >= b.totalRows {
		return 0, false
	}
	return absoluteRow, true
}

type wrappedRowPosition struct {
	lineIndex         int
	content           string
	wrapped           WrappedLine
	contentByteOffset int
	prefixLen         int
}

func findWrappedRow(lines []Line, absoluteRow int) (wrappedRowPosition, bool) {
	rowIndex := 0
	for lineIdx, line := range lines {
		prefixLen := len([]rune(spansText(line.Prefix)))
		contentByteOffset := 0

		for _, wrapped := range line.Wrapped {
			segmentLen := wrappedContentLen(wrapped, prefixLen)
			if rowIndex == absoluteRow {
				return wrappedRowPosition{
					lineIndex:         lineIdx,
					content:           line.Content,
					wrapped:           wrapped,
					contentByteOffset: contentByteOffset,
					prefixLen:         prefixLen,
				}, true
			}

			contentByteOffset += runeOffsetToByte(line.Content[contentByteOffset:], segmentLen)
			if !line.IsCode {
				for contentByteOffset < len(line.Content) && line.Content[contentByteOffset] == ' ' {
					contentByteOffset++
				}
			}
			rowIndex++
		}
	}

	return wrappedRowPosition{}, false
}

func (p wrappedRowPosition) contentColumn(col int) int {
	segmentLen := wrappedContentLen(p.wrapped, p.prefixLen)
	contentCol := col
	if contentCol < p.prefixLen {
		contentCol = 0
	} else {
		contentCol -= p.prefixLen
	}
	return min(contentCol, segmentLen)
}

func wrappedContentLen(wrapped WrappedLine, prefixLen int) int {
	return max(0, len([]rune(wrapped.Text))-prefixLen)
}

// IsFollowing returns true if auto-scrolling.
func (b *Buffer) IsFollowing() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.scrollMode == ScrollModeFollow
}

// Internal helpers

func (b *Buffer) scrollToBottom() {
	b.scrollTop = max(0, b.totalRows-b.height)
}

func (b *Buffer) clampScroll() {
	maxScroll := max(0, b.totalRows-b.height)
	b.scrollTop = max(0, min(b.scrollTop, maxScroll))
}

func (b *Buffer) trimExcess() {
	before := len(b.lines)
	for len(b.lines) > 0 && (len(b.lines) > b.maxLines || (b.maxBytes > 0 && b.bytes > b.maxBytes)) {
		removed := b.lines[0]
		b.totalRows -= len(removed.Wrapped)
		if b.scrollMode == ScrollModeManual {
			b.scrollTop = max(0, b.scrollTop-len(removed.Wrapped))
		}
		b.bytes -= lineRetainedBytes(removed)
		b.lines[0] = Line{}
		b.lines = b.lines[1:]
		if b.hasLastMessage {
			b.lastMessageStart--
			if b.lastMessageStart < 0 {
				b.lastMessageStart = 0
			}
		}

		// Adjust selection indices
		if b.hasSelection || b.selecting {
			b.selStart.Line--
			b.selEnd.Line--
			if b.selStart.Line < 0 || b.selEnd.Line < 0 {
				// Clear selection inline (already holding lock)
				b.selecting = false
				b.hasSelection = false
				b.selStart = Position{}
				b.selEnd = Position{}
			}
		}
	}
	if evicted := before - len(b.lines); evicted > 0 {
		b.spliceSearchLocked(0, evicted, 0)
		if cap(b.lines) > 2*max(1, len(b.lines)) {
			b.lines = append([]Line(nil), b.lines...)
		}
	}
}

func (b *Buffer) rewrapAll() {
	b.totalRows = 0
	b.bytes = 0
	for i := range b.lines {
		b.lines[i].Wrapped = wrapLineWithSpans(b.lines[i].Content, b.lines[i].Spans, b.lines[i].Prefix, b.width-2, b.lines[i].IsCode)
		b.totalRows += len(b.lines[i].Wrapped)
		b.bytes += lineRetainedBytes(b.lines[i])
	}
	b.trimExcess()
}

func cloneLineSpans(spans []Span) []Span {
	if spans == nil {
		return nil
	}
	cloned := append([]Span(nil), spans...)
	for i := range cloned {
		cloned[i].Text = strings.Clone(cloned[i].Text)
	}
	return cloned
}

func lineRetainedBytes(line Line) int {
	bytes := 256 + len(line.Content) + len(line.Source) + len(line.Language) + len(line.Style.Prefix)
	for _, span := range line.Spans {
		bytes += 64 + len(span.Text)
	}
	for _, span := range line.Prefix {
		bytes += 64 + len(span.Text)
	}
	for _, wrapped := range line.Wrapped {
		bytes += 64 + len(wrapped.Text)
		for _, span := range wrapped.Spans {
			bytes += 64 + len(span.Text)
		}
	}
	return bytes
}

func (b *Buffer) scrollToMatch(pos Position) {
	// Convert line position to row position
	rowIndex := 0
	for i := 0; i < pos.Line && i < len(b.lines); i++ {
		rowIndex += len(b.lines[i].Wrapped)
	}

	// Center the match in viewport
	b.scrollTop = max(0, rowIndex-b.height/2)
	b.clampScroll()
	b.scrollMode = ScrollModeManual
}

func (b *Buffer) isRowSelected(lineIdx, wrapIdx int, content string) bool {
	// Simplified selection check
	start, end := b.selStart, b.selEnd
	if start.Line > end.Line {
		start, end = end, start
	}

	return lineIdx >= start.Line && lineIdx <= end.Line
}

func (b *Buffer) getSearchHighlights(lineIdx, wrapIdx int, content string) []int {
	if b.searchQueryLower == "" {
		return nil
	}

	var highlights []int
	contentLower := strings.ToLower(content)

	for offset, column := 0, 0; ; {
		idx := strings.Index(contentLower[offset:], b.searchQueryLower)
		if idx < 0 {
			break
		}
		column += utf8.RuneCountInString(contentLower[offset : offset+idx])
		highlights = append(highlights, column)
		// Advance by one rune so overlapping matches stay visible.
		_, width := utf8.DecodeRuneInString(contentLower[offset+idx:])
		offset += idx + width
		column++
	}

	return highlights
}

// wrapLineWithSpans wraps text to width, preserving spans and prefix.
func wrapLineWithSpans(text string, spans, prefix []Span, width int, isCode bool) []WrappedLine {
	if width <= 0 {
		return []WrappedLine{{Text: text, Spans: spans}}
	}

	if len(spans) == 0 && len(prefix) == 0 {
		return wrapPlainLine(text, width, isCode)
	}
	return wrapStyledLine(text, spans, prefix, width, isCode)
}

func wrapPlainLine(text string, width int, isCode bool) []WrappedLine {
	if len(text) == 0 {
		return []WrappedLine{{Text: ""}}
	}

	var lines []WrappedLine
	runes := []rune(text)
	opts := newWrapOptions(width, isCode)

	for len(runes) > 0 {
		var segment []rune
		segment, runes = nextRuneWrapSegment(runes, opts)
		lines = append(lines, WrappedLine{Text: string(segment)})
	}

	if len(lines) == 0 {
		lines = []WrappedLine{{Text: ""}}
	}
	return lines
}

type styledRune struct {
	r     rune
	style backend.Style
}

func wrapStyledLine(text string, spans, prefix []Span, width int, isCode bool) []WrappedLine {
	prefixText := spansText(prefix)
	prefixWidth := len([]rune(prefixText))
	available := max(1, width-prefixWidth)
	continuationPrefix := blankPrefix(prefix)

	runes := styledRunesFromSpans(text, spans)
	if len(runes) == 0 && text == "" {
		return []WrappedLine{{Text: prefixText, Spans: append([]Span{}, prefix...)}}
	}

	var lines []WrappedLine
	opts := newWrapOptions(available, isCode)

	for len(runes) > 0 {
		var segment []styledRune
		segment, runes = nextStyledWrapSegment(runes, opts)

		linePrefix := prefix
		if len(lines) > 0 {
			linePrefix = continuationPrefix
		}
		segmentSpans := spansFromRunes(segment)
		lineSpans := make([]Span, 0, len(linePrefix)+len(segmentSpans))
		if len(linePrefix) > 0 {
			lineSpans = append(lineSpans, linePrefix...)
		}
		lineSpans = append(lineSpans, segmentSpans...)
		lines = append(lines, WrappedLine{Text: spansText(lineSpans), Spans: lineSpans})
	}

	if len(lines) == 0 {
		lines = []WrappedLine{{Text: prefixText, Spans: append([]Span{}, prefix...)}}
	}
	return lines
}

type wrapOptions struct {
	width      int
	wrapAtWord bool
	trimSpaces bool
}

func newWrapOptions(width int, isCode bool) wrapOptions {
	return wrapOptions{
		width:      width,
		wrapAtWord: !isCode,
		trimSpaces: !isCode,
	}
}

func nextRuneWrapSegment(runes []rune, opts wrapOptions) ([]rune, []rune) {
	end := wrapSegmentEnd(len(runes), opts.width, opts.wrapAtWord, func(i int) bool {
		return runes[i] == ' '
	})
	segment := trimTrailingRunes(runes[:end], opts.trimSpaces)
	remaining := trimLeadingRunes(runes[end:], opts.trimSpaces)
	return segment, remaining
}

func nextStyledWrapSegment(runes []styledRune, opts wrapOptions) ([]styledRune, []styledRune) {
	end := wrapSegmentEnd(len(runes), opts.width, opts.wrapAtWord, func(i int) bool {
		return runes[i].r == ' '
	})
	segment := trimTrailingStyledRunes(runes[:end], opts.trimSpaces)
	remaining := trimLeadingStyledRunes(runes[end:], opts.trimSpaces)
	return segment, remaining
}

func wrapSegmentEnd(length, width int, wrapAtWord bool, isSpace func(int) bool) int {
	end := min(length, width)
	if !wrapAtWord || end >= length {
		return end
	}
	for i := end - 1; i > end-20 && i > 0; i-- {
		if isSpace(i) {
			return i + 1
		}
	}
	return end
}

func trimTrailingRunes(runes []rune, trim bool) []rune {
	if !trim {
		return runes
	}
	for len(runes) > 0 && runes[len(runes)-1] == ' ' {
		runes = runes[:len(runes)-1]
	}
	return runes
}

func trimLeadingRunes(runes []rune, trim bool) []rune {
	if !trim {
		return runes
	}
	for len(runes) > 0 && runes[0] == ' ' {
		runes = runes[1:]
	}
	return runes
}

func trimTrailingStyledRunes(runes []styledRune, trim bool) []styledRune {
	if !trim {
		return runes
	}
	for len(runes) > 0 && runes[len(runes)-1].r == ' ' {
		runes = runes[:len(runes)-1]
	}
	return runes
}

func trimLeadingStyledRunes(runes []styledRune, trim bool) []styledRune {
	if !trim {
		return runes
	}
	for len(runes) > 0 && runes[0].r == ' ' {
		runes = runes[1:]
	}
	return runes
}

func blankPrefix(prefix []Span) []Span {
	prefixText := spansText(prefix)
	if prefixText == "" {
		return nil
	}
	return []Span{{Text: strings.Repeat(" ", len([]rune(prefixText)))}}
}

func styledRunesFromSpans(text string, spans []Span) []styledRune {
	if len(spans) == 0 {
		out := make([]styledRune, 0, utf8.RuneCountInString(text))
		for _, r := range text {
			out = append(out, styledRune{r: r, style: backend.DefaultStyle()})
		}
		return out
	}
	count := 0
	for _, span := range spans {
		count += utf8.RuneCountInString(span.Text)
	}
	var out []styledRune
	if count > 0 {
		out = make([]styledRune, 0, count)
	}
	for _, span := range spans {
		for _, r := range span.Text {
			out = append(out, styledRune{r: r, style: span.Style})
		}
	}
	return out
}

func spansFromRunes(runes []styledRune) []Span {
	if len(runes) == 0 {
		return nil
	}
	runs := 1
	for i := 1; i < len(runes); i++ {
		if runes[i].style != runes[i-1].style {
			runs++
		}
	}
	spans := make([]Span, 0, runs)
	for start := 0; start < len(runes); {
		end := start + 1
		for end < len(runes) && runes[end].style == runes[start].style {
			end++
		}
		text := ""
		if end-start == 1 {
			text = string(runes[start].r)
		} else {
			var builder strings.Builder
			builder.Grow(end - start)
			for _, sr := range runes[start:end] {
				builder.WriteRune(sr.r)
			}
			text = builder.String()
		}
		spans = append(spans, Span{Style: runes[start].style, Text: text})
		start = end
	}
	return spans
}

func spansText(spans []Span) string {
	if len(spans) == 0 {
		return ""
	}
	var b strings.Builder
	for _, span := range spans {
		b.WriteString(span.Text)
	}
	return b.String()
}

func runeOffsetToByte(s string, offset int) int {
	if offset <= 0 {
		return 0
	}
	count := 0
	for i := range s {
		if count == offset {
			return i
		}
		count++
	}
	return len(s)
}
