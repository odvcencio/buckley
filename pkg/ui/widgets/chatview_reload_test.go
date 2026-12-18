package widgets

import (
	"reflect"
	"testing"

	"m31labs.dev/fluffyui/backend"
	"m31labs.dev/fluffyui/markdown"
	"m31labs.dev/fluffyui/runtime"
	"m31labs.dev/fluffyui/theme"
)

func TestChatView_ClearContent_ReusesSyntaxAndResetsTranscript(t *testing.T) {
	view := NewChatView()
	view.SetMarkdownRenderer(markdown.NewRenderer(theme.DefaultTheme()), backend.DefaultStyle())
	view.Layout(runtime.Rect{Width: 80, Height: 40})
	view.AddMessage("```go\npackage old\nconst previous = 1\n```", "assistant")
	if len(view.highlighters) != 1 {
		t.Fatal("fixture did not create a cached syntax parser")
	}
	parser := view.highlighters[0].highlighter
	view.StartSelection(0, 0)
	view.UpdateSelection(1, 2)
	view.ClearContent()
	if view.buffer.LineCount() != 0 || view.HasSelection() || view.lastSource != "" || view.lastContent != "" {
		t.Fatal("content reset retained transcript or streaming state")
	}
	if len(view.highlighters) != 1 || view.highlighters[0].highlighter != parser {
		t.Fatal("content reset discarded the bounded syntax parser")
	}
	const content = "```go\npackage main\nfunc answer() string { return \"café 日本語\" }\n"
	view.AddMessage(content, "assistant")
	view.AppendText("```")
	view.Render(runtime.RenderContext{Buffer: runtime.NewBuffer(80, 40)})
	fresh := NewChatView()
	fresh.SetMarkdownRenderer(markdown.NewRenderer(theme.DefaultTheme()), backend.DefaultStyle())
	fresh.Layout(runtime.Rect{Width: 80, Height: 40})
	fresh.AddMessage(content+"```", "assistant")
	if !reflect.DeepEqual(view.buffer.GetVisibleLines(), fresh.buffer.GetVisibleLines()) {
		t.Fatal("reused parser changed rendered source, styles or streaming replacement")
	}
	if len(view.highlighters) != 1 || view.highlighters[0].highlighter != parser {
		t.Fatal("reloaded code rebuilt its syntax parser")
	}
}

func TestChatView_StreamingMarkdown(t *testing.T) {
	view := NewChatView()
	view.SetMarkdownRenderer(markdown.NewRenderer(theme.DefaultTheme()), backend.DefaultStyle())
	view.Layout(runtime.Rect{Width: 32, Height: 12})
	view.AddMessage("A ", "assistant")
	updates := 0
	view.OnScrollChange(func(_, _, _ int) { updates++ })
	for _, token := range []string{"long ", "answer ", "with **bold", " text** and ", "wrapping."} {
		view.AppendText(token)
	}
	if view.lastContent != "A " || updates != 0 {
		t.Fatal("rendered an intermediate update before the frame")
	}
	view.Render(runtime.RenderContext{Buffer: runtime.NewBuffer(32, 12)})
	if updates != 1 || view.lastContent != "A long answer with **bold text** and wrapping." {
		t.Fatalf("updates=%d, content=%q", updates, view.lastContent)
	}
	view.AppendText("\n\nintermediate")
	view.Search("intermediate")
	if _, matches := view.SearchMatches(); matches != 1 {
		t.Fatalf("search missed pending Markdown, matches=%d", matches)
	}
	view.AppendText(" result")
	view.AddMessage("next message", "user")
	view.Search("intermediate result")
	if _, matches := view.SearchMatches(); matches != 1 {
		t.Fatalf("next message lost final chunk, matches=%d", matches)
	}
	view.AppendText("discard me")
	view.ReplaceText("replacement")
	view.Search("discard")
	if _, matches := view.SearchMatches(); matches != 0 {
		t.Fatalf("replacement retained old chunks, matches=%d", matches)
	}
}

func BenchmarkChatView_StreamingMarkdown(b *testing.B) {
	view := NewChatView()
	view.SetMarkdownRenderer(markdown.NewRenderer(theme.DefaultTheme()), backend.DefaultStyle())
	view.Layout(runtime.Rect{Width: 80, Height: 24})
	ctx := runtime.RenderContext{Buffer: runtime.NewBuffer(80, 24)}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		view.Clear()
		view.AddMessage("Start ", "assistant")
		for range 512 {
			view.AppendText("**token** ")
		}
		view.Render(ctx)
	}
}
