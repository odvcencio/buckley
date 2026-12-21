package gosxui

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"m31labs.dev/gosx"
	"m31labs.dev/gosx/server"
)

func renderAgentsView(data PageData) gosx.Node {
	allFlat := flattenAgentViews(data.AllAgentRuns)
	filter := strings.ToLower(strings.TrimSpace(data.AgentFilter))
	filtered := filterAgentTree(data.AllAgentRuns, filter)

	header := gosx.El("div", cls("session-header porthole-header"),
		gosx.El("div", cls("session-title"),
			gosx.El("h1", gosx.Text("Agents and subagents")),
			gosx.El("p", cls("muted"), gosx.Text("Live delegation topology, model routing, KV-cache efficiency, and active policy ledger.")),
		),
		renderAgentFilterTabs(filter),
	)

	var tableBody gosx.Node
	if len(filtered) == 0 {
		msg := "No agent or subagent runs recorded across accessible sessions yet."
		if filter != "" && filter != "all" {
			msg = fmt.Sprintf("No agent runs match status filter %q.", filter)
		}
		tableBody = gosx.El("p", cls("muted empty"), gosx.Text(msg))
	} else {
		var rows []gosx.Node
		appendAgentHierarchyRows(&rows, filtered, 0, firstNonEmpty(data.SystemPulse.Hostname, "local"))
		tableBody = gosx.El("div", cls("review-table-wrap"),
			gosx.El("table", cls("agent-hierarchy-table"),
				gosx.El("thead", gosx.El("tr",
					gosx.El("th", gosx.Text("Agent node")),
					gosx.El("th", gosx.Text("Model")),
					gosx.El("th", gosx.Text("Host")),
					gosx.El("th", gosx.Text("Status")),
					gosx.El("th", gosx.Text("Session")),
				)),
				el("tbody", gosx.Attrs(), rows...),
			),
		)
	}

	treePanel := gosx.El("section", cls("panel"),
		gosx.El("div", cls("panel-head"),
			gosx.El("div", gosx.Attrs(),
				gosx.El("h2", gosx.Text("Delegation tree")),
				gosx.El("p", cls("muted tiny"), gosx.Text(fmt.Sprintf("%d total runs across accessible sessions", len(allFlat)))),
			),
			gosx.El("span", cls("count tabular"), gosx.Text(strconv.Itoa(len(flattenAgentViews(filtered))))),
		),
		tableBody,
	)

	rightRail := gosx.El("aside", cls("braun-right-rail"),
		renderAgentCacheCard(data.SystemPulse),
		renderAgentStagesCard(data),
		renderAgentLedgerCard(data.ArbiterEvents),
	)

	mainGrid := gosx.El("div", cls("braun-agent-grid"), treePanel, rightRail)
	catalogPanel := renderAgentCatalogGrid(data.AgentSpecs)

	return gosx.El("section", gosx.Attrs(gosx.Attr("id", "mc-agents"), gosx.Attr("class", "detail porthole-detail")),
		header,
		renderFleetStripForHost(data.SystemPulse, ViewAgents, data.SelectedHost),
		mainGrid,
		catalogPanel,
	)
}

func appendAgentHierarchyRows(rows *[]gosx.Node, nodes []AgentView, depth int, defaultHost string) {
	for _, a := range nodes {
		label := firstNonEmpty(a.Persona, a.Agent, a.ID)
		if a.Persona != "" && a.Agent != "" && a.Persona != a.Agent {
			label = a.Persona + " · " + a.Agent
		}
		cellChildren := []gosx.Node{}
		for i := 0; i < depth && i < 3; i++ {
			cellChildren = append(cellChildren, gosx.El("span", gosx.Attrs(gosx.Attr("class", "tree-indent"), gosx.Attr("aria-hidden", "true")), gosx.Text("")))
		}
		cellChildren = append(cellChildren,
			gosx.El("span", gosx.Attrs(gosx.Attr("class", "agent-node-dot dot-"+safeStatus(a.Status)), gosx.Attr("aria-hidden", "true")), gosx.Text("")),
			gosx.El("div", cls("truncate"),
				gosx.El("strong", gosx.Text(label)),
				gosx.El("div", cls("mono muted tiny"), gosx.Text(a.ID)),
			),
		)
		var sessionCell gosx.Node
		if a.ParentSessionID != "" {
			sessionCell = server.Link("/?session="+url.QueryEscape(a.ParentSessionID), cls("inline-link mono tiny"), gosx.Text(truncateText(a.ParentSessionID, 12)+" ↗"))
		} else {
			sessionCell = gosx.El("span", cls("muted tiny"), gosx.Text("-"))
		}
		hostLabel := "local"
		hostBadgeCls := "host-badge host-badge-local"
		if defaultHost != "" && strings.Contains(defaultHost, "remote") {
			hostBadgeCls = "host-badge host-badge-remote"
		}
		*rows = append(*rows, gosx.El("tr", gosx.Attrs(gosx.Attr("data-agent-id", a.ID)),
			gosx.El("td", el("div", cls("tree-cell"), cellChildren...)),
			gosx.El("td", cls("mono tiny"), gosx.Text(firstNonEmpty(a.Model, "-"))),
			gosx.El("td", gosx.El("span", cls(hostBadgeCls), gosx.Text(hostLabel))),
			gosx.El("td", cls("status-text-"+safeStatus(a.Status)+" tiny"), gosx.Text(firstNonEmpty(a.Status, "unknown"))),
			gosx.El("td", sessionCell),
		))
		if len(a.Children) > 0 {
			appendAgentHierarchyRows(rows, a.Children, depth+1, defaultHost)
		}
	}
}

func renderAgentCacheCard(pulse SystemPulseView) gosx.Node {
	rate := pulse.MeanCacheHitRate
	return gosx.El("section", cls("panel"),
		gosx.El("div", cls("panel-head"),
			gosx.El("h2", gosx.Text("Swarm KV-cache efficiency")),
			gosx.El("span", cls("muted tiny tabular"), gosx.Text(fmt.Sprintf("%d %s", pulse.TotalWorkers, pluralWord(pulse.TotalWorkers, "worker", "workers")))),
		),
		gosx.El("div", cls("braun-stat-row"),
			gosx.El("strong", cls("braun-big-stat tabular"), gosx.Text(formatPercent(rate))),
			gosx.El("span", cls("muted tiny tabular"), gosx.Text(formatUSD(pulse.TotalSwarmCostUSD)+" spend")),
		),
		renderSegmentedBar(rate, "Hit rate", "Prefix reuse"),
	)
}

func renderAgentStagesCard(data PageData) gosx.Node {
	head := gosx.El("div", cls("panel-head"),
		gosx.El("div", gosx.Attrs(),
			gosx.El("h2", gosx.Text(".eus pipeline stages")),
			gosx.El("p", cls("muted tiny"), gosx.Text("Active DAG flow")),
		),
		server.Link("/?view=eusocia", cls("inline-link tiny"), gosx.Text("Inspect ↗")),
	)
	pipeline := data.SelectedPipeline
	if pipeline == nil && len(data.EusociaPipelines) > 0 {
		pipeline = &data.EusociaPipelines[0]
	}
	if pipeline == nil || len(pipeline.Workers) == 0 {
		return gosx.El("section", cls("panel"), head,
			gosx.El("p", cls("muted tiny"), gosx.Text("No static .eus stages loaded.")),
		)
	}
	buckets := computeEusociaStageBuckets(pipeline.Workers)
	flow := make([]gosx.Node, 0, len(buckets)*2)
	for i, list := range buckets {
		if i > 0 {
			flow = append(flow, gosx.El("span", gosx.Attrs(gosx.Attr("class", "rail-stage-arrow"), gosx.Attr("aria-hidden", "true")), gosx.Text("→")))
		}
		cardCls := "rail-stage-card"
		dotCls := "status-dot status-idle"
		if i == 0 && len(buckets) > 1 {
			dotCls = "status-dot status-completed"
		} else if i == len(buckets)-1 {
			cardCls += " active"
			dotCls = "status-dot status-starting"
		}
		label := firstNonEmpty(list[0].Profile, list[0].ID)
		if len(list) > 1 {
			label = fmt.Sprintf("%d workers", len(list))
		}
		flow = append(flow, gosx.El("div", cls(cardCls),
			gosx.El("div", cls("worker-card-id"),
				gosx.El("span", cls(dotCls), gosx.Text("")),
				gosx.El("span", cls("muted tiny"), gosx.Text(fmt.Sprintf("Stage %d", i+1))),
			),
			gosx.El("strong", cls("tiny truncate"), gosx.Text(label)),
		))
		if i >= 2 {
			break
		}
	}
	return gosx.El("section", cls("panel"), head, el("div", cls("rail-stage-flow"), flow...))
}

func renderAgentLedgerCard(events []ArbiterEventView) gosx.Node {
	head := gosx.El("div", cls("panel-head"),
		gosx.El("h2", gosx.Text("Arbiter .arb ledger")),
		server.Link("/?view=arbiter", cls("inline-link tiny"), gosx.Text("Audit ↗")),
	)
	if len(events) == 0 {
		return gosx.El("section", cls("panel"), head,
			gosx.El("p", cls("muted tiny"), gosx.Text("No recent policy evaluations logged.")),
		)
	}
	limit := len(events)
	if limit > 5 {
		limit = 5
	}
	rows := make([]gosx.Node, 0, limit)
	for i := 0; i < limit; i++ {
		ev := events[i]
		outcome := firstNonEmpty(ev.Action, ev.Outcome, ev.Selected, "ok")
		rows = append(rows, gosx.El("div", cls("rail-ledger-row"),
			gosx.El("span", cls("status-dot status-"+safeStatus(outcome)), gosx.Text("")),
			gosx.El("div", cls("truncate"),
				gosx.El("strong", cls("mono tiny"), gosx.Text(ev.Domain)),
				gosx.El("span", cls("muted tiny"), gosx.Text(" · "+firstNonEmpty(ev.Rule, ev.Strategy, ev.Kind))),
			),
			gosx.El("span", cls("muted tiny tabular"), gosx.Text(fmt.Sprintf("%d µs", ev.DurationUS))),
			gosx.El("span", cls(actionPillClass(outcome)), gosx.Text(outcome)),
		))
	}
	return gosx.El("section", cls("panel"), head, el("div", cls("rail-ledger-list"), rows...))
}

func computeEusociaStageBuckets(workers []EusociaWorkerSpecView) [][]EusociaWorkerSpecView {
	depthByID := make(map[string]int, len(workers))
	depsByID := make(map[string][]string, len(workers))
	for _, w := range workers {
		depsByID[w.ID] = w.DependsOn
	}
	var computeDepth func(id string, visiting map[string]bool) int
	computeDepth = func(id string, visiting map[string]bool) int {
		if d, ok := depthByID[id]; ok {
			return d
		}
		if visiting[id] {
			return 0
		}
		visiting[id] = true
		maxDep := -1
		for _, dep := range depsByID[id] {
			if _, exists := depsByID[dep]; !exists {
				continue
			}
			if d := computeDepth(dep, visiting); d > maxDep {
				maxDep = d
			}
		}
		delete(visiting, id)
		depthByID[id] = maxDep + 1
		return maxDep + 1
	}
	maxDepth := 0
	for _, w := range workers {
		if d := computeDepth(w.ID, map[string]bool{}); d > maxDepth {
			maxDepth = d
		}
	}
	buckets := make([][]EusociaWorkerSpecView, maxDepth+1)
	for _, w := range workers {
		d := depthByID[w.ID]
		buckets[d] = append(buckets[d], w)
	}
	return buckets
}

func renderAgentFilterTabs(active string) gosx.Node {
	if active == "" {
		active = "all"
	}
	opts := []struct {
		key   string
		label string
	}{
		{"all", "All"},
		{"active", "Active"},
		{"completed", "Completed"},
		{"failed", "Failed"},
	}
	links := make([]gosx.Node, 0, len(opts))
	for _, opt := range opts {
		href := "/?view=agents"
		if opt.key != "all" {
			href += "&status=" + opt.key
		}
		c := "filter-tab"
		if active == opt.key {
			c += " active"
		}
		links = append(links, server.Link(href, cls(c), gosx.Text(opt.label)))
	}
	return el("div", gosx.Attrs(gosx.Attr("class", "filter-tabs"), gosx.Attr("role", "tablist")), links...)
}

func renderAgentCatalogGrid(specs []AgentSpecView) gosx.Node {
	head := gosx.El("div", cls("panel-head"),
		gosx.El("h2", gosx.Text("Discovered agent profiles")),
		gosx.El("span", cls("count tabular"), gosx.Text(strconv.Itoa(len(specs)))),
	)
	if len(specs) == 0 {
		return gosx.El("section", cls("panel"), head,
			gosx.El("p", cls("muted empty"), gosx.Text("No .buckley agent specs discovered in this workspace.")),
		)
	}
	cards := make([]gosx.Node, 0, len(specs))
	for _, s := range specs {
		status := "valid"
		if !s.Valid {
			status = "invalid"
		}
		parts := []gosx.Node{
			gosx.El("div", cls("agent-row"),
				gosx.El("span", cls("status-dot status-"+status), gosx.Text("")),
				gosx.El("strong", gosx.Text(firstNonEmpty(s.Name, s.Path))),
				gosx.El("span", cls("muted tiny"), gosx.Text(s.Kind)),
			),
			gosx.El("p", cls("muted tiny"), gosx.Text(firstNonEmpty(s.Summary, s.Path))),
		}
		if len(s.Subagents) > 0 {
			parts = append(parts, gosx.El("p", cls("mono tiny"), gosx.Text("Subagents: "+strings.Join(s.Subagents, ", "))))
		}
		if s.Error != "" {
			parts = append(parts, gosx.El("p", cls("tiny error-text"), gosx.Text(s.Error)))
		}
		cards = append(cards, el("div", cls("spec-card "+status), parts...))
	}
	return gosx.El("section", cls("panel"), head, el("div", cls("spec-grid"), cards...))
}

func flattenAgentViews(nodes []AgentView) []AgentView {
	var out []AgentView
	var walk func([]AgentView)
	walk = func(list []AgentView) {
		for _, a := range list {
			out = append(out, a)
			walk(a.Children)
		}
	}
	walk(nodes)
	return out
}

func filterAgentTree(nodes []AgentView, filter string) []AgentView {
	if filter == "" || filter == "all" {
		return nodes
	}
	matches := func(status string) bool {
		s := strings.ToLower(strings.TrimSpace(status))
		switch filter {
		case "active":
			return s == "running" || s == "pending" || s == "queued" || s == "starting" || s == "working"
		case "completed":
			return s == "completed" || s == "done"
		case "failed":
			return s == "failed" || s == "error" || s == "cancelled" || s == "blocked"
		default:
			return true
		}
	}
	var out []AgentView
	for _, a := range nodes {
		kids := filterAgentTree(a.Children, filter)
		if matches(a.Status) || len(kids) > 0 {
			copyNode := a
			copyNode.Children = kids
			out = append(out, copyNode)
		}
	}
	return out
}
