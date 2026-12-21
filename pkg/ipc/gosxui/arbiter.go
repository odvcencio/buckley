package gosxui

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"m31labs.dev/gosx"
	"m31labs.dev/gosx/server"
)

func renderArbiterView(data PageData) gosx.Node {
	denials := 0
	var totalUS int64
	for _, ev := range data.ArbiterEvents {
		totalUS += ev.DurationUS
		action := strings.ToLower(ev.Action + " " + ev.Outcome)
		if strings.Contains(action, "deny") || strings.Contains(action, "block") || strings.Contains(action, "escalat") || ev.Error != "" {
			denials++
		}
	}
	avgLatency := "0 µs"
	if len(data.ArbiterEvents) > 0 {
		avgLatency = fmt.Sprintf("%d µs", totalUS/int64(len(data.ArbiterEvents)))
	}
	activeSubagents := countActiveAgentViews(data.AllAgentRuns)
	if activeSubagents == 0 && len(data.Waterfall) > 0 {
		activeSubagents = len(data.Waterfall)
	}

	header := gosx.El("div", cls("session-header porthole-header"),
		gosx.El("div", cls("session-title"),
			gosx.El("h1", gosx.Text("Arbiter policies and subagent trace")),
			gosx.El("p", cls("muted"), gosx.Text("Fired .arb rule audit stream, subagent execution waterfall, and live policy evaluator.")),
		),
	)

	kpis := gosx.El("section", gosx.Attrs(gosx.Attr("class", "kpi-strip porthole-kpis"), gosx.Attr("aria-label", "Arbiter metrics")),
		portholeKPI("kpi-card", "Loaded .arb domains", strconv.Itoa(len(data.ArbiterDomains)), "compiled policy modules"),
		portholeKPI("kpi-card", "Evaluations logged", strconv.Itoa(len(data.ArbiterEvents)), "recent audit events"),
		portholeKPI(warnKPIClass(denials > 0), "Denies or escalations", strconv.Itoa(denials), "errors included"),
		portholeKPI("kpi-card", "Avg VM latency", avgLatency, "bytecode evaluation"),
		portholeKPI("kpi-card", "Active subagents", strconv.Itoa(activeSubagents), "tracked spans"),
	)

	toolsGrid := gosx.El("div", cls("arbiter-tools-grid"),
		renderArbiterWaterfallPanel(data.Waterfall),
		renderArbiterEvalPanel(data),
	)

	return gosx.El("section", gosx.Attrs(gosx.Attr("id", "mc-arbiter"), gosx.Attr("class", "detail porthole-detail")),
		header,
		renderFleetStripForHost(data.SystemPulse, ViewArbiter, data.SelectedHost),
		kpis,
		renderArbiterEventsPanel(data.ArbiterEvents, data.ArbiterDomainFilter),
		toolsGrid,
		renderArbiterDomainsPanel(data),
	)
}

func renderArbiterEventsPanel(events []ArbiterEventView, filter string) gosx.Node {
	headChildren := []gosx.Node{
		gosx.El("h2", gosx.Text("Fired policy audit stream")),
		gosx.El("span", cls("count tabular"), gosx.Text(strconv.Itoa(len(events)))),
	}
	if filter != "" {
		headChildren = append(headChildren, server.Link("/?view=arbiter", cls("inline-link tiny"), gosx.Text("Clear filter ("+filter+")")))
	}
	head := el("div", cls("panel-head"), headChildren...)

	if len(events) == 0 {
		return gosx.El("section", cls("panel"), head,
			gosx.El("p", cls("muted empty"), gosx.Text("No Arbiter evaluations recorded yet. Policy decisions fired by Buckley or the evaluator below will appear here immediately.")),
		)
	}
	rows := make([]gosx.Node, 0, len(events))
	for _, ev := range events {
		decision := firstNonEmpty(ev.Rule, ev.Strategy, "-")
		outcome := firstNonEmpty(ev.Action, ev.Outcome, ev.Selected, "-")
		if ev.Error != "" {
			outcome = ev.Error
		}
		instance := firstNonEmpty(ev.Instance, "local")
		instCls := "host-badge host-badge-local"
		if instance != "local" {
			instCls = "host-badge host-badge-remote"
		}
		rows = append(rows, gosx.El("tr",
			gosx.El("td", cls("muted tiny tabular arbiter-time-cell"), gosx.Text(shortTimestamp(ev.Timestamp))),
			gosx.El("td", gosx.El("span", cls(instCls), gosx.Text(instance))),
			gosx.El("td", cls("mono tiny"), server.Link("/?view=arbiter&domain="+url.QueryEscape(ev.Domain), cls("inline-link"), gosx.Text(ev.Domain))),
			gosx.El("td", cls("mono tiny"), gosx.Text(decision)),
			gosx.El("td", gosx.El("span", cls(actionPillClass(outcome)), gosx.Text(outcome))),
			gosx.El("td", cls("muted tiny tabular arbiter-time-cell"), gosx.Text(fmt.Sprintf("%d µs", ev.DurationUS))),
		))
	}
	return gosx.El("section", cls("panel"), head,
		gosx.El("div", cls("review-table-wrap"),
			gosx.El("table", cls("review-table"),
				gosx.El("thead", gosx.El("tr",
					gosx.El("th", gosx.Text("Time")),
					gosx.El("th", gosx.Text("Instance")),
					gosx.El("th", gosx.Text("Domain")),
					gosx.El("th", gosx.Text("Matched rule")),
					gosx.El("th", gosx.Text("Action")),
					gosx.El("th", gosx.Text("Latency")),
				)),
				el("tbody", gosx.Attrs(), rows...),
			),
		),
	)
}

func renderArbiterWaterfallPanel(spans []WaterfallSpanView) gosx.Node {
	head := gosx.El("div", cls("panel-head"),
		gosx.El("h2", gosx.Text("Subagent execution waterfall")),
		gosx.El("span", cls("count tabular"), gosx.Text(strconv.Itoa(len(spans)))),
	)
	if len(spans) == 0 {
		return gosx.El("section", cls("panel"), head,
			gosx.El("p", cls("muted tiny"), gosx.Text("No active subagent or swarm worker spans to display yet.")),
		)
	}
	rows := make([]gosx.Node, 0, len(spans))
	for _, sp := range spans {
		prefix := ""
		if sp.Depth > 0 {
			prefix = strings.Repeat("↳ ", min(sp.Depth, 2))
		}
		start := max(0, min(sp.StartPct, 90))
		width := max(8, min(sp.WidthPct, 100-start))
		rows = append(rows, gosx.El("div", cls("waterfall-row"),
			gosx.El("span", cls("waterfall-label mono"), gosx.Text(prefix+sp.Label)),
			gosx.El("div", cls("waterfall-track"),
				gosx.El("span", gosx.Attrs(
					gosx.Attr("class", "waterfall-bar wf-"+safeStatus(sp.Status)),
					gosx.Attr("style", fmt.Sprintf("left:%d%%;width:%d%%", start, width)),
				)),
			),
			gosx.El("span", cls("waterfall-dur tabular"), gosx.Text(firstNonEmpty(sp.Duration, sp.Status, "-"))),
		))
	}
	return gosx.El("section", cls("panel"), head, el("div", cls("waterfall-list"), rows...))
}

func renderArbiterEvalPanel(data PageData) gosx.Node {
	selectedDomain := data.ArbiterDomainFilter
	factsPrefill := "{\n  \"approval.mode\": \"ask\",\n  \"risk.level\": \"high\"\n}"
	if data.ArbiterEval != nil {
		selectedDomain = data.ArbiterEval.Domain
		factsPrefill = data.ArbiterEval.FactsJSON
	}
	if selectedDomain == "" {
		selectedDomain = "approval"
	}

	options := make([]gosx.Node, 0, len(data.ArbiterDomains))
	for _, d := range data.ArbiterDomains {
		attrs := []any{gosx.Attr("value", d.Domain)}
		if d.Domain == selectedDomain {
			attrs = append(attrs, gosx.BoolAttr("selected"))
		}
		options = append(options, gosx.El("option", gosx.Attrs(attrs...), gosx.Text(d.Domain)))
	}

	parts := []gosx.Node{
		gosx.El("div", cls("panel-head"),
			gosx.El("h2", gosx.Text("Live policy evaluator")),
			gosx.El("span", cls("muted tiny"), gosx.Text("Evaluates in-process")),
		),
	}
	if !data.CanWrite {
		parts = append(parts, gosx.El("p", cls("muted empty"), gosx.Text("Read-only mode. Sign in with a member token to run interactive policy evaluations.")))
	} else {
		parts = append(parts, server.Form(
			gosx.Attrs(gosx.Attr("method", http.MethodPost), gosx.Attr("action", arbiterEvalActionPath), gosx.Attr("class", "start-form")),
			csrfInput(data.CSRFToken),
			selectField("Domain", "domain", options...),
			gosx.El("label", cls("field"),
				gosx.El("span", gosx.Text("Facts JSON")),
				gosx.El("textarea", gosx.Attrs(gosx.Attr("name", "facts"), gosx.Attr("rows", "4"), gosx.Attr("class", "mono")), gosx.Text(factsPrefill)),
			),
			gosx.El("div", cls("form-actions"),
				gosx.El("button", cls("button button-primary"), gosx.Attr("type", "submit"), gosx.Text("Evaluate policy")),
			),
		))
	}

	if res := data.ArbiterEval; res != nil {
		if res.Error != "" {
			parts = append(parts, gosx.El("div", cls("notice notice-error"), gosx.Text(res.Error)))
		} else if res.Kind == "strategy" {
			parts = append(parts, gosx.El("div", cls("notice notice-ok tabular"),
				gosx.Text(fmt.Sprintf("%s strategy outcome=%q selected=%q (%d µs)", res.Domain, res.Outcome, res.Selected, res.DurationUS)),
			))
		} else if len(res.Matches) == 0 {
			parts = append(parts, gosx.El("div", cls("notice tabular"),
				gosx.Text(fmt.Sprintf("No rules matched in %s (%d µs).", res.Domain, res.DurationUS)),
			))
		} else {
			rows := make([]gosx.Node, 0, len(res.Matches))
			for _, m := range res.Matches {
				rows = append(rows, gosx.El("tr",
					gosx.El("td", cls("mono tiny"), gosx.Text(m.Rule)),
					gosx.El("td", gosx.El("span", cls(actionPillClass(m.Action)), gosx.Text(m.Action))),
					gosx.El("td", cls("tiny tabular"), gosx.Text(strconv.Itoa(m.Priority))),
					gosx.El("td", cls("tiny"), gosx.Text(strconv.FormatBool(m.Fallback))),
				))
			}
			parts = append(parts, gosx.El("div", cls("review-table-wrap"),
				gosx.El("table", cls("review-table compact-table"),
					gosx.El("thead", gosx.El("tr",
						gosx.El("th", gosx.Text("Matched rule")),
						gosx.El("th", gosx.Text("Action")),
						gosx.El("th", gosx.Text("Priority")),
						gosx.El("th", gosx.Text("Fallback")),
					)),
					el("tbody", gosx.Attrs(), rows...),
				),
			))
		}
	}
	return el("section", cls("panel"), parts...)
}

func renderArbiterDomainsPanel(data PageData) gosx.Node {
	domains := data.ArbiterDomains
	head := gosx.El("div", cls("panel-head"),
		gosx.El("h2", gosx.Text("Domain registry")),
		gosx.El("span", cls("count tabular"), gosx.Text(strconv.Itoa(len(domains)))),
	)
	if len(domains) == 0 {
		return gosx.El("section", cls("panel"), head,
			gosx.El("p", cls("muted empty"), gosx.Text("No Arbiter domains loaded.")),
		)
	}
	rows := make([]gosx.Node, 0, len(domains))
	for _, d := range domains {
		factPreview := make([]string, 0, len(d.Facts))
		for i, f := range d.Facts {
			if i >= 4 {
				factPreview = append(factPreview, fmt.Sprintf("+%d more", len(d.Facts)-4))
				break
			}
			factPreview = append(factPreview, f.Key+": "+f.Type)
		}
		rows = append(rows, gosx.El("tr",
			gosx.El("td", cls("mono tiny"), server.Link("/?view=arbiter&domain="+url.QueryEscape(d.Domain), cls("inline-link"), gosx.Text(d.Domain))),
			gosx.El("td", cls("tiny"), gosx.Text(d.Source)),
			gosx.El("td", cls("tiny arbiter-purpose-cell"), gosx.Text(firstNonEmpty(d.Purpose, "-"))),
			gosx.El("td", cls("mono muted tiny"), gosx.Text(strings.Join(factPreview, ", "))),
		))
	}
	return gosx.El("section", cls("panel"), head,
		gosx.El("div", cls("review-table-wrap"),
			gosx.El("table", cls("review-table"),
				gosx.El("thead", gosx.El("tr",
					gosx.El("th", gosx.Text("Domain")),
					gosx.El("th", gosx.Text("Source")),
					gosx.El("th", gosx.Text("Purpose")),
					gosx.El("th", gosx.Text("Fact contract")),
				)),
				el("tbody", gosx.Attrs(), rows...),
			),
		),
		renderArbiterOverridesSection(data),
	)
}

func renderArbiterOverridesSection(data PageData) gosx.Node {
	var items []gosx.Node
	for _, d := range data.ArbiterDomains {
		if d.OverrideDiff == "" && d.EmbeddedSource == "" && d.OverrideSource == "" {
			continue
		}
		if data.ArbiterDomainFilter != "" && d.Domain != data.ArbiterDomainFilter {
			continue
		}
		statusLabel := "embedded"
		if d.Source == "override" {
			statusLabel = "overridden (~/.buckley/rules)"
		}
		foldParts := []gosx.Node{
			gosx.El("summary", gosx.Text(fmt.Sprintf("%s · %s", d.Domain, statusLabel))),
		}
		if d.OverrideDiff != "" {
			foldParts = append(foldParts,
				gosx.El("div", cls("muted tiny override-subhead"), gosx.Text("Embedded vs. override diff")),
				gosx.El("pre", cls("source-pre"), gosx.Text(d.OverrideDiff)),
			)
		}
		if data.CanOperate {
			prefill := firstNonEmpty(d.OverrideSource, d.EmbeddedSource)
			foldParts = append(foldParts, server.Form(
				gosx.Attrs(gosx.Attr("method", http.MethodPost), gosx.Attr("action", arbiterOverrideActionPath), gosx.Attr("class", "start-form override-form")),
				csrfInput(data.CSRFToken),
				gosx.El("input", gosx.Attrs(gosx.Attr("type", "hidden"), gosx.Attr("name", "domain"), gosx.Attr("value", d.Domain))),
				gosx.El("label", cls("field"),
					gosx.El("span", gosx.Text("Override policy (.arb)")),
					gosx.El("textarea", gosx.Attrs(gosx.Attr("name", "source"), gosx.Attr("rows", "8"), gosx.Attr("class", "mono")), gosx.Text(prefill)),
				),
				gosx.El("div", cls("form-actions"),
					gosx.El("button", cls("button button-primary"), gosx.Attr("type", "submit"), gosx.Text("Validate & save override")),
				),
			))
		} else if d.EmbeddedSource != "" {
			foldParts = append(foldParts, gosx.El("pre", cls("source-pre"), gosx.Text(firstNonEmpty(d.OverrideSource, d.EmbeddedSource))))
		}
		items = append(items, el("details", cls("inspector-fold override-fold"), foldParts...))
		if len(items) >= 12 {
			break
		}
	}
	if len(items) == 0 {
		return gosx.Text("")
	}
	return gosx.El("div", cls("override-section"),
		gosx.El("div", cls("panel-head override-head"),
			gosx.El("h3", cls("eyebrow"), gosx.Text("Policy source & override diff")),
			gosx.El("span", cls("muted tiny"), gosx.Text("Validated with Arbiter compiler before saving")),
		),
		el("div", cls("override-list"), items...),
	)
}
