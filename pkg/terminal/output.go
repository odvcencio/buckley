// Package terminal provides Claude Code-style terminal output with
// rich markdown rendering, syntax highlighting, and styled output.
// No TUI framework - just print/stream/scroll.
package terminal

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"golang.org/x/term"
)

var globalNoColor atomic.Bool

// SetNoColor sets the package-wide preference to disable ANSI colors and
// styling across terminal Writers and Spinners.
func SetNoColor(disabled bool) {
	globalNoColor.Store(disabled)
}

// NoColor reports whether colored terminal output is currently disabled via
// SetNoColor or the NO_COLOR environment variable.
func NoColor() bool {
	return globalNoColor.Load() || os.Getenv("NO_COLOR") != ""
}

// Writer provides styled terminal output with markdown rendering.
type Writer struct {
	out io.Writer
	mu  sync.Mutex

	// Styles

	errorStyle   lipgloss.Style
	warnStyle    lipgloss.Style
	successStyle lipgloss.Style
	infoStyle    lipgloss.Style
	dimStyle     lipgloss.Style
	boldStyle    lipgloss.Style
	headerStyle  lipgloss.Style
}

// New creates a new terminal Writer with the default output (stdout).
func New() *Writer {
	return NewWithOutput(os.Stdout)
}

// NewWithOutput creates a terminal Writer with a custom output destination.
func NewWithOutput(out io.Writer) *Writer {
	// Detect color profile for adaptive colors
	// lipgloss uses this internally for AdaptiveColor
	_ = termenv.ColorProfile()

	return &Writer{
		out: out,

		// Red for errors
		errorStyle: lipgloss.NewStyle().
			Foreground(lipgloss.AdaptiveColor{Light: "#D00000", Dark: "#FF5555"}).
			Bold(true),

		// Yellow for warnings
		warnStyle: lipgloss.NewStyle().
			Foreground(lipgloss.AdaptiveColor{Light: "#B8860B", Dark: "#FFAA00"}),

		// Green for success
		successStyle: lipgloss.NewStyle().
			Foreground(lipgloss.AdaptiveColor{Light: "#008000", Dark: "#55FF55"}),

		// Blue for info
		infoStyle: lipgloss.NewStyle().
			Foreground(lipgloss.AdaptiveColor{Light: "#0066CC", Dark: "#5599FF"}),

		// Dim for secondary content
		dimStyle: lipgloss.NewStyle().
			Foreground(lipgloss.AdaptiveColor{Light: "#666666", Dark: "#888888"}),

		// Bold
		boldStyle: lipgloss.NewStyle().Bold(true),

		// Headers
		headerStyle: lipgloss.NewStyle().
			Foreground(lipgloss.AdaptiveColor{Light: "#333333", Dark: "#FFFFFF"}).
			Bold(true).
			BorderStyle(lipgloss.NormalBorder()).
			BorderBottom(true).
			BorderForeground(lipgloss.AdaptiveColor{Light: "#CCCCCC", Dark: "#444444"}),
	}
}

func (w *Writer) isNoColorLocked() bool {
	return NoColor()
}

// Println writes text with a newline.
func (w *Writer) Println(format string, args ...interface{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	fmt.Fprintln(w.out, sanitizeTerminalText(fmt.Sprintf(format, args...)))
}

// sanitizeTerminalText removes terminal escapes and raw control bytes, while
// preserving newline and tab formatting.
func sanitizeTerminalText(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); {
		b := s[i]
		if b == 0x1b {
			i++
			if i == len(s) { break }
			switch s[i] {
			case '[':
				i++
				for i < len(s) { c := s[i]; i++; if c >= 0x40 && c <= 0x7e { break } }
			case ']':
				i++
				for i < len(s) {
					if s[i] == 0x07 { i++; break }
					if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' { i += 2; break }
					i++
				}
			}
			continue
		}
		if (b < 0x20 && b != '\n' && b != '\t') || b == 0x7f { i++; continue }
		out.WriteByte(b)
		i++
	}
	return out.String()
}

// Error prints an error message in red.
func (w *Writer) Error(format string, args ...interface{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	msg := "error: " + sanitizeTerminalText(fmt.Sprintf(format, args...))
	if w.isNoColorLocked() {
		fmt.Fprintln(w.out, msg)
		return
	}
	fmt.Fprintln(w.out, w.errorStyle.Render(msg))
}

// Warn prints a warning message in yellow.
func (w *Writer) Warn(format string, args ...interface{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	msg := "warning: " + sanitizeTerminalText(fmt.Sprintf(format, args...))
	if w.isNoColorLocked() {
		fmt.Fprintln(w.out, msg)
		return
	}
	fmt.Fprintln(w.out, w.warnStyle.Render(msg))
}

// Success prints a success message in green.
func (w *Writer) Success(format string, args ...interface{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	msg := "✓ " + sanitizeTerminalText(fmt.Sprintf(format, args...))
	if w.isNoColorLocked() {
		fmt.Fprintln(w.out, msg)
		return
	}
	fmt.Fprintln(w.out, w.successStyle.Render(msg))
}

// Info prints an info message in blue.
func (w *Writer) Info(format string, args ...interface{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	msg := sanitizeTerminalText(fmt.Sprintf(format, args...))
	if w.isNoColorLocked() {
		fmt.Fprintln(w.out, msg)
		return
	}
	fmt.Fprintln(w.out, w.infoStyle.Render(msg))
}

// Dim prints dimmed/secondary text.
func (w *Writer) Dim(format string, args ...interface{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	msg := sanitizeTerminalText(fmt.Sprintf(format, args...))
	if w.isNoColorLocked() {
		fmt.Fprintln(w.out, msg)
		return
	}
	fmt.Fprintln(w.out, w.dimStyle.Render(msg))
}

// Bold prints bold text.
func (w *Writer) Bold(format string, args ...interface{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	msg := sanitizeTerminalText(fmt.Sprintf(format, args...))
	if w.isNoColorLocked() {
		fmt.Fprintln(w.out, msg)
		return
	}
	fmt.Fprintln(w.out, w.boldStyle.Render(msg))
}

// Header prints a section header.
func (w *Writer) Header(title string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	title = sanitizeTerminalText(title)
	if w.isNoColorLocked() {
		fmt.Fprintln(w.out, title)
		if len(title) > 0 {
			fmt.Fprintln(w.out, strings.Repeat("─", len(title)))
		}
		return
	}
	fmt.Fprintln(w.out, w.headerStyle.Render(title))
}

// Newline prints a blank line.
func (w *Writer) Newline() {
	w.mu.Lock()
	defer w.mu.Unlock()
	fmt.Fprintln(w.out)
}

// Divider prints a horizontal divider.
func (w *Writer) Divider() {
	w.mu.Lock()
	defer w.mu.Unlock()
	line := strings.Repeat("─", 60)
	if w.isNoColorLocked() {
		fmt.Fprintln(w.out, line)
		return
	}
	fmt.Fprintln(w.out, w.dimStyle.Render(line))
}

// Box renders content in a styled box.
func (w *Writer) Box(title, content string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	title = sanitizeTerminalText(title)
	content = sanitizeTerminalText(content)

	width := getTerminalWidth()
	boxWidth := min(width-4, 80) // Max 80, leave margin

	if w.isNoColorLocked() {
		boxStyle := lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			Padding(1, 2).
			Width(boxWidth)
		output := content
		if title != "" {
			output = title + "\n\n" + content
		}
		fmt.Fprintln(w.out, boxStyle.Render(output))
		return
	}

	boxStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.AdaptiveColor{Light: "#CCCCCC", Dark: "#444444"}).
		Padding(1, 2).
		Width(boxWidth)

	titleStyle := lipgloss.NewStyle().Bold(true)

	var output string
	if title != "" {
		output = titleStyle.Render(title) + "\n\n" + content
	} else {
		output = content
	}

	fmt.Fprintln(w.out, boxStyle.Render(output))
}

// CommitMessage renders a git commit message with proper formatting.
func (w *Writer) CommitMessage(message string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	message = sanitizeTerminalText(message)

	width := getTerminalWidth()
	contentWidth := min(width-8, 76) // Conservative for commit messages

	// Parse into subject and body
	parts := strings.SplitN(strings.TrimSpace(message), "\n", 2)
	subject := parts[0]
	body := ""
	if len(parts) > 1 {
		body = strings.TrimSpace(parts[1])
	}

	if w.isNoColorLocked() {
		subjectStyle := lipgloss.NewStyle().Width(contentWidth)
		bodyStyle := lipgloss.NewStyle().Width(contentWidth)
		containerStyle := lipgloss.NewStyle().
			BorderStyle(lipgloss.Border{Left: "│"}).
			PaddingLeft(2).
			MarginLeft(1)

		var sb strings.Builder
		sb.WriteString("COMMIT\n\n")
		sb.WriteString(subjectStyle.Render(subject))
		if body != "" {
			sb.WriteString("\n\n")
			sb.WriteString(bodyStyle.Render(body))
		}
		fmt.Fprintln(w.out, containerStyle.Render(sb.String()))
		return
	}

	// Subject line style - bold, prominent
	subjectStyle := lipgloss.NewStyle().
		Bold(true).
		Foreground(lipgloss.AdaptiveColor{Light: "#1a1a2e", Dark: "#ffffff"}).
		Width(contentWidth)

	// Body style - normal, slightly dimmed
	bodyStyle := lipgloss.NewStyle().
		Foreground(lipgloss.AdaptiveColor{Light: "#333333", Dark: "#b0b0b0"}).
		Width(contentWidth)

	// Label style
	labelStyle := lipgloss.NewStyle().
		Foreground(lipgloss.AdaptiveColor{Light: "#666666", Dark: "#666666"}).
		Bold(true)

	// Container style - subtle border on left
	containerStyle := lipgloss.NewStyle().
		BorderStyle(lipgloss.Border{Left: "│"}).
		BorderForeground(lipgloss.AdaptiveColor{Light: "#4CAF50", Dark: "#4CAF50"}).
		PaddingLeft(2).
		MarginLeft(1)

	// Build output
	var sb strings.Builder
	sb.WriteString(labelStyle.Render("COMMIT"))
	sb.WriteString("\n\n")
	sb.WriteString(subjectStyle.Render(subject))

	if body != "" {
		sb.WriteString("\n\n")
		sb.WriteString(bodyStyle.Render(body))
	}

	fmt.Fprintln(w.out, containerStyle.Render(sb.String()))
}

// getTerminalWidth returns the terminal width, defaulting to 80.
func getTerminalWidth() int {
	width, _, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || width == 0 {
		return 80
	}
	return width
}

// List prints a bulleted list.
func (w *Writer) List(items []string) {
	w.mu.Lock()
	defer w.mu.Unlock()

	for _, item := range items {
		fmt.Fprintln(w.out, "  • "+sanitizeTerminalText(item))
	}
}

// MenuItem represents a menu option.
type MenuItem struct {
	Key         string // Keyboard shortcut (e.g., "1", "a", "q")
	Label       string // Display label
	Description string // Optional description
	Disabled    bool   // Greyed out if true
}

// Menu displays an interactive menu and returns the selected key.
// Returns empty string if user cancels (Ctrl+C) or enters invalid input.
func (w *Writer) Menu(title string, items []MenuItem) string {
	w.mu.Lock()
	defer w.mu.Unlock()

	noColor := w.isNoColorLocked()
	title = sanitizeTerminalText(title)

	// Print title
	fmt.Fprintln(w.out)
	if noColor {
		fmt.Fprintln(w.out, title)
	} else {
		fmt.Fprintln(w.out, w.boldStyle.Render(title))
	}
	fmt.Fprintln(w.out)

	// Print menu items
	keyStyle := lipgloss.NewStyle().
		Foreground(lipgloss.AdaptiveColor{Light: "#0066CC", Dark: "#5599FF"}).
		Bold(true)
	disabledStyle := lipgloss.NewStyle().
		Foreground(lipgloss.AdaptiveColor{Light: "#999999", Dark: "#666666"})

	for _, item := range items {
		displayKey := sanitizeTerminalText(item.Key)
		label := sanitizeTerminalText(item.Label)
		description := sanitizeTerminalText(item.Description)
		if item.Disabled {
			line := fmt.Sprintf("  [%s] %s", displayKey, label)
			if description != "" {
				line += " - " + description
			}
			if noColor {
				fmt.Fprintln(w.out, line)
			} else {
				fmt.Fprintln(w.out, disabledStyle.Render(line))
			}
		} else {
			key := fmt.Sprintf("[%s]", displayKey)
			if !noColor {
				key = keyStyle.Render(key)
			}
			line := fmt.Sprintf("  %s %s", key, label)
			if description != "" {
				desc := " - " + description
				if noColor {
					line += desc
				} else {
					line += w.dimStyle.Render(desc)
				}
			}
			fmt.Fprintln(w.out, line)
		}
	}

	fmt.Fprintln(w.out)
	if noColor {
		fmt.Fprint(w.out, "Enter choice: ")
	} else {
		fmt.Fprint(w.out, w.dimStyle.Render("Enter choice: "))
	}

	// Read input
	var input string
	if _, err := fmt.Scanln(&input); errors.Is(err, io.EOF) {
		// Input ended (no terminal, closed stdin). Quit if the menu offers it
		// so a caller that re-prompts on an invalid choice cannot loop forever.
		for _, item := range items {
			if !item.Disabled && strings.EqualFold(item.Key, "q") {
				return item.Key
			}
		}
		return ""
	}
	input = strings.TrimSpace(strings.ToLower(input))

	// Validate input
	for _, item := range items {
		if !item.Disabled && strings.ToLower(item.Key) == input {
			return item.Key
		}
	}

	return ""
}
