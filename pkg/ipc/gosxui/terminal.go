package gosxui

import (
	"fmt"
	"net/url"

	"m31labs.dev/gosx"
	"m31labs.dev/gosx/server"
)

func renderTerminalView(data PageData) gosx.Node {
	header := gosx.El("div", cls("session-header porthole-header"),
		gosx.El("div", cls("session-title"),
			gosx.El("h1", gosx.Text("Terminal and TUI")),
			gosx.El("p", cls("muted"), gosx.Text("Daemon-owned PTY bridge over authenticated /ws/pty. Open a shell or attach the full Buckley TUI to any accessible session.")),
		),
		gosx.El("div", cls("session-actions"),
			server.Link("/?view=new", cls("button button-primary"), gosx.Text("+ Start a new conversation")),
		),
	)

	if !data.CanWrite {
		return gosx.El("section", gosx.Attrs(gosx.Attr("id", "mc-terminal"), gosx.Attr("class", "detail porthole-detail")),
			header,
			gosx.El("section", cls("panel"),
				gosx.El("div", cls("panel-head"), gosx.El("h2", gosx.Text("Read-only mode"))),
				gosx.El("p", cls("muted empty"), gosx.Text("Sign in with a member token to open an interactive shell or attach the Buckley TUI over /ws/pty.")),
			),
		)
	}

	selectedID := ""
	cwd := firstNonEmpty(data.ProjectRoot, ".")
	if data.Current != nil {
		selectedID = data.Current.ID
		cwd = firstNonEmpty(data.Current.Project, cwd)
	} else if len(data.Sessions) > 0 {
		selectedID = data.Sessions[0].ID
		cwd = firstNonEmpty(data.Sessions[0].Project, cwd)
	}

	sessionOpts := make([]gosx.Node, 0, len(data.Sessions)+1)
	if len(data.Sessions) == 0 {
		sessionOpts = append(sessionOpts, gosx.El("option", gosx.Attr("value", ""), gosx.Text("No sessions available")))
	}
	for _, s := range data.Sessions {
		attrs := []any{gosx.Attr("value", s.ID), gosx.Attr("data-cwd", firstNonEmpty(s.Project, data.ProjectRoot, "."))}
		if s.ID == selectedID {
			attrs = append(attrs, gosx.BoolAttr("selected"))
		}
		label := fmt.Sprintf("%s · %s", sessionLabel(s), firstNonEmpty(s.Status, "idle"))
		sessionOpts = append(sessionOpts, gosx.El("option", gosx.Attrs(attrs...), gosx.Text(label)))
	}

	modeOpts := []gosx.Node{
		gosx.El("option", gosx.Attrs(gosx.Attr("value", "shell")), gosx.Text("Shell")),
		gosx.El("option", gosx.Attrs(gosx.Attr("value", "tui")), gosx.Text("Buckley TUI (attach)")),
	}

	toolbar := gosx.El("div", cls("terminal-toolbar"),
		gosx.El("label", cls("field terminal-field"),
			gosx.El("span", gosx.Text("Session")),
			el("select", gosx.Attrs(gosx.Attr("id", "mc-term-session"), gosx.Attr("data-term-session", "1")), sessionOpts...),
		),
		gosx.El("label", cls("field terminal-field"),
			gosx.El("span", gosx.Text("Mode")),
			el("select", gosx.Attrs(gosx.Attr("id", "mc-term-mode"), gosx.Attr("data-term-mode", "1")), modeOpts...),
		),
		gosx.El("div", cls("terminal-buttons"),
			gosx.El("button", gosx.Attrs(gosx.Attr("type", "button"), gosx.Attr("class", "button button-primary"), gosx.Attr("data-term-connect", "1")), gosx.Text("Connect")),
			gosx.El("button", gosx.Attrs(gosx.Attr("type", "button"), gosx.Attr("class", "button button-quiet"), gosx.Attr("data-term-disconnect", "1"), gosx.BoolAttr("disabled")), gosx.Text("Disconnect")),
			gosx.El("button", gosx.Attrs(gosx.Attr("type", "button"), gosx.Attr("class", "button button-quiet"), gosx.Attr("data-term-clear", "1")), gosx.Text("Clear")),
		),
	)

	status := gosx.El("div", gosx.Attrs(gosx.Attr("class", "terminal-status muted tiny mono"), gosx.Attr("data-term-status", "1")), gosx.Text("Disconnected · select a session and click Connect."))
	viewport := gosx.El("div", gosx.Attrs(
		gosx.Attr("class", "terminal-viewport mono"),
		gosx.Attr("tabindex", "0"),
		gosx.Attr("role", "application"),
		gosx.Attr("aria-label", "Interactive terminal viewport"),
		gosx.Attr("data-term-viewport", "1"),
	), gosx.El("span", cls("terminal-placeholder muted"), gosx.Text("Ready to connect to /ws/pty. Click here after connecting to type directly, or use the input bar below on touch devices.")))

	inputBar := gosx.El("form", gosx.Attrs(gosx.Attr("class", "terminal-input-bar"), gosx.Attr("data-term-form", "1")),
		gosx.El("input", gosx.Attrs(
			gosx.Attr("type", "text"),
			gosx.Attr("class", "mono"),
			gosx.Attr("placeholder", "Send line or command (Enter sends newline)…"),
			gosx.Attr("autocomplete", "off"),
			gosx.Attr("data-term-input", "1"),
		)),
		gosx.El("button", gosx.Attrs(gosx.Attr("type", "submit"), gosx.Attr("class", "button button-quiet")), gosx.Text("Send")),
	)

	paneAttrs := gosx.Attrs(
		gosx.Attr("class", "panel terminal-panel"),
		gosx.Attr("data-term-root", "1"),
		gosx.Attr("data-csrf", data.CSRFToken),
		gosx.Attr("data-cwd", cwd),
		gosx.Attr("data-token-url", ptyTokenActionPath),
	)

	return gosx.El("section", gosx.Attrs(gosx.Attr("id", "mc-terminal"), gosx.Attr("class", "detail porthole-detail")),
		header,
		el("section", paneAttrs, toolbar, status, viewport, inputBar),
	)
}

func terminalLinkForSession(sessionID string) gosx.Node {
	href := "/?view=terminal"
	if sessionID != "" {
		href += "&session=" + url.QueryEscape(sessionID)
	}
	return server.Link(href, cls("inline-link tiny"), gosx.Text("Open interactive terminal ↗"))
}
