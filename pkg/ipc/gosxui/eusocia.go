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

func renderEusociaView(data PageData) gosx.Node {
	workspaceCount := 0
	templateCount := 0
	for _, p := range data.EusociaPipelines {
		if p.IsTemplate {
			templateCount++
		} else {
			workspaceCount++
		}
	}

	kpis := gosx.El("section", gosx.Attrs(gosx.Attr("class", "kpi-strip porthole-kpis"), gosx.Attr("aria-label", "Eusocia metrics")),
		portholeKPI("kpi-card", "Workspace .eus", strconv.Itoa(workspaceCount), "discovered files"),
		portholeKPI("kpi-card", "Built-in templates", strconv.Itoa(templateCount), "embedded @templates"),
		portholeKPI("kpi-card", "Recorded runs", strconv.Itoa(len(data.EusociaHistory)), "CorkscrewDB history"),
	)

	header := gosx.El("div", cls("session-header porthole-header"),
		gosx.El("div", cls("session-title"),
			gosx.El("h1", gosx.Text("Eusocia pipelines")),
			gosx.El("p", cls("muted"), gosx.Text("Inspect declarative .eus DAG topology, validate claims and advisories, and browse recorded run history.")),
		),
	)

	split := gosx.El("div", cls("porthole-split"),
		renderEusociaListPane(data.EusociaPipelines, data.SelectedPipeline),
		renderEusociaInspector(data),
	)

	return gosx.El("section", gosx.Attrs(gosx.Attr("id", "mc-eusocia"), gosx.Attr("class", "detail porthole-detail")),
		header,
		kpis,
		split,
		renderEusociaWorkbench(data),
		renderEusociaHistoryPanel(data.EusociaHistory),
	)
}

func renderEusociaListPane(pipelines []EusociaPipelineView, selected *EusociaPipelineView) gosx.Node {
	if len(pipelines) == 0 {
		return gosx.El("aside", cls("panel porthole-list-pane"),
			gosx.El("div", cls("panel-head"), gosx.El("h2", gosx.Text("Pipelines"))),
			gosx.El("p", cls("muted empty"), gosx.Text("No .eus files or templates available.")),
		)
	}
	items := make([]gosx.Node, 0, len(pipelines))
	for _, p := range pipelines {
		clsName := "porthole-item"
		if selected != nil && selected.Name == p.Name {
			clsName += " selected"
		}
		status := "valid"
		if !p.Valid {
			status = "invalid"
		}
		kind := "workspace"
		if p.IsTemplate {
			kind = "template"
		}
		items = append(items, server.Link("/?view=eusocia&pipeline="+url.QueryEscape(p.Name), cls(clsName),
			gosx.El("div", cls("porthole-item-top"),
				gosx.El("span", cls("status-dot status-"+status), gosx.Text("")),
				gosx.El("strong", cls("mono truncate"), gosx.Text(p.Name)),
				gosx.El("span", cls("muted tiny"), gosx.Text(kind)),
			),
			gosx.El("div", cls("muted tiny truncate"), gosx.Text(firstNonEmpty(p.Description, fmt.Sprintf("%d workers", len(p.Workers))))),
		))
	}
	return gosx.El("aside", cls("panel porthole-list-pane"),
		gosx.El("div", cls("panel-head"),
			gosx.El("h2", gosx.Text("Pipelines")),
			gosx.El("span", cls("count tabular"), gosx.Text(strconv.Itoa(len(pipelines)))),
		),
		el("div", cls("porthole-list"), items...),
	)
}

func renderEusociaInspector(data PageData) gosx.Node {
	p := data.SelectedPipeline
	if p == nil {
		return gosx.El("section", cls("panel porthole-inspector"),
			gosx.El("p", cls("muted empty"), gosx.Text("Select a pipeline or template to inspect its DAG stages and diagnostics.")),
		)
	}
	statusText := "valid"
	if !p.Valid {
		statusText = "invalid"
	}
	parts := []gosx.Node{
		gosx.El("div", cls("inspector-head"),
			gosx.El("div", cls("inspector-title"),
				gosx.El("h2", cls("mono"), gosx.Text(p.Name)),
				gosx.El("p", cls("muted tiny"), gosx.Text(firstNonEmpty(p.Description, p.Path))),
			),
			gosx.El("span", cls("status-label status-text-"+statusText), gosx.Text(statusText)),
		),
	}
	if len(p.Diagnostics) > 0 {
		items := make([]gosx.Node, 0, len(p.Diagnostics))
		for _, d := range p.Diagnostics {
			items = append(items, gosx.El("li", cls("mono tiny"), gosx.Text(d)))
		}
		parts = append(parts, gosx.El("div", cls("notice notice-error"),
			gosx.El("strong", gosx.Text("Compiler diagnostics")),
			el("ul", cls("compact-list"), items...),
		))
	}
	if len(p.Advisories) > 0 {
		items := make([]gosx.Node, 0, len(p.Advisories))
		for _, a := range p.Advisories {
			items = append(items, gosx.El("li", cls("tiny"), gosx.Text(a)))
		}
		parts = append(parts, gosx.El("div", cls("notice notice-warn"),
			gosx.El("strong", gosx.Text("Sweet-spot advisories")),
			el("ul", cls("compact-list"), items...),
		))
	}

	parts = append(parts, renderEusociaDAGLanes(p.Workers))

	if data.CanWrite && p.Valid {
		parts = append(parts, server.Form(
			gosx.Attrs(gosx.Attr("method", http.MethodPost), gosx.Attr("action", swarmLaunchActionPath), gosx.Attr("class", "launch-form")),
			csrfInput(data.CSRFToken),
			gosx.El("input", gosx.Attrs(gosx.Attr("type", "hidden"), gosx.Attr("name", "target"), gosx.Attr("value", p.Name))),
			gosx.El("label", cls("field launch-params-field"),
				gosx.El("span", gosx.Text("Launch parameters (optional JSON)")),
				gosx.El("input", gosx.Attrs(gosx.Attr("type", "text"), gosx.Attr("name", "params"), gosx.Attr("class", "mono"), gosx.Attr("placeholder", `{"target_dir":"pkg/foo"}`))),
			),
			gosx.El("button", cls("button button-primary"), gosx.Attr("type", "submit"), gosx.Text("Launch swarm")),
		))
	}

	if p.Source != "" {
		parts = append(parts, gosx.El("details", cls("inspector-fold"),
			gosx.El("summary", gosx.Text("View .eus source")),
			gosx.El("pre", cls("source-pre"), gosx.Text(p.Source)),
		))
	}
	return el("section", cls("panel porthole-inspector"), parts...)
}

func renderEusociaDAGLanes(workers []EusociaWorkerSpecView) gosx.Node {
	if len(workers) == 0 {
		return gosx.El("p", cls("muted empty"), gosx.Text("No static worker nodes lowered (may use dynamic scatter or template params)."))
	}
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

	lanes := make([]gosx.Node, 0, len(buckets))
	for stage, list := range buckets {
		cards := make([]gosx.Node, 0, len(list))
		for _, w := range list {
			meta := []string{}
			if w.Profile != "" {
				meta = append(meta, w.Profile)
			}
			if w.Isolation != "" {
				meta = append(meta, w.Isolation)
			}
			if w.Model != "" {
				meta = append(meta, w.Model)
			}
			cardParts := []gosx.Node{
				gosx.El("div", cls("dag-card-title mono"), gosx.Text(w.ID)),
			}
			if len(meta) > 0 {
				cardParts = append(cardParts, gosx.El("div", cls("muted tiny"), gosx.Text(strings.Join(meta, " · "))))
			}
			if len(w.Resources) > 0 {
				cardParts = append(cardParts, gosx.El("div", cls("dag-claims mono tiny"), gosx.Text(strings.Join(w.Resources, ", "))))
			}
			if len(w.DependsOn) > 0 {
				cardParts = append(cardParts, gosx.El("div", cls("muted tiny"), gosx.Text("after "+strings.Join(w.DependsOn, ", "))))
			}
			cards = append(cards, el("div", cls("dag-card"), cardParts...))
		}
		lanes = append(lanes, gosx.El("div", cls("dag-lane"),
			gosx.El("div", cls("dag-lane-head"), gosx.Text(fmt.Sprintf("Stage %d", stage+1))),
			el("div", cls("dag-lane-body"), cards...),
		))
	}
	return el("div", cls("dag-lanes"), lanes...)
}

func renderEusociaWorkbench(data PageData) gosx.Node {
	prefill := ""
	if data.EusociaCheck != nil {
		prefill = data.EusociaCheck.Source
	} else if data.SelectedPipeline != nil {
		prefill = data.SelectedPipeline.Source
	}

	parts := []gosx.Node{
		gosx.El("div", cls("panel-head"),
			gosx.El("h2", gosx.Text("Check and explain workbench")),
			gosx.El("span", cls("muted tiny"), gosx.Text("Compile-time check without running workers")),
		),
	}
	if !data.CanWrite {
		parts = append(parts, gosx.El("p", cls("muted empty"), gosx.Text("Read-only mode. Sign in with a member token to run interactive .eus checks.")))
	} else {
		parts = append(parts, server.Form(
			gosx.Attrs(gosx.Attr("method", http.MethodPost), gosx.Attr("action", eusociaCheckActionPath), gosx.Attr("class", "start-form")),
			csrfInput(data.CSRFToken),
			gosx.El("label", cls("field"),
				gosx.El("span", gosx.Text("Eusocia (.eus) source")),
				gosx.El("textarea", gosx.Attrs(gosx.Attr("name", "source"), gosx.Attr("rows", "8"), gosx.Attr("class", "mono"), gosx.Attr("placeholder", "swarm \"example\" {\n  model = \"openai/gpt-6-luna\"\n  ...\n}")), gosx.Text(prefill)),
			),
			gosx.El("div", cls("form-actions"),
				gosx.El("button", cls("button button-quiet"), gosx.Attr("type", "submit"), gosx.Text("Run check")),
				gosx.El("button", gosx.Attrs(gosx.Attr("class", "button button-primary"), gosx.Attr("type", "submit"), gosx.Attr("formaction", swarmLaunchActionPath)), gosx.Text("Launch swarm")),
			),
		))
	}

	if res := data.EusociaCheck; res != nil {
		if res.Valid {
			parts = append(parts, gosx.El("div", cls("notice notice-ok"),
				gosx.Text(fmt.Sprintf("Valid .eus definition (%d lowered workers, %d advisories).", len(res.Workers), len(res.Advisories))),
			))
		} else if res.Error != "" {
			parts = append(parts, gosx.El("div", cls("notice notice-error"), gosx.Text(res.Error)))
		}
		if len(res.Diagnostics) > 0 {
			items := make([]gosx.Node, 0, len(res.Diagnostics))
			for _, d := range res.Diagnostics {
				items = append(items, gosx.El("li", cls("mono tiny"), gosx.Text(d)))
			}
			parts = append(parts, el("ul", cls("compact-list"), items...))
		}
		if len(res.Advisories) > 0 {
			items := make([]gosx.Node, 0, len(res.Advisories))
			for _, a := range res.Advisories {
				items = append(items, gosx.El("li", cls("tiny"), gosx.Text(a)))
			}
			parts = append(parts, el("ul", cls("compact-list"), items...))
		}
	}
	return el("section", cls("panel"), parts...)
}

func renderEusociaHistoryPanel(runs []EusociaHistoryRunView) gosx.Node {
	head := gosx.El("div", cls("panel-head"),
		gosx.El("h2", gosx.Text("Run history")),
		gosx.El("span", cls("count tabular"), gosx.Text(strconv.Itoa(len(runs)))),
	)
	if len(runs) == 0 {
		return gosx.El("section", cls("panel"), head,
			gosx.El("p", cls("muted empty"), gosx.Text("No recorded CorkscrewDB Eusocia runs in this workspace yet.")),
		)
	}
	rows := make([]gosx.Node, 0, len(runs))
	for _, r := range runs {
		rows = append(rows, gosx.El("tr",
			gosx.El("td", cls("mono tiny"), gosx.Text(r.RunID)),
			gosx.El("td", cls("tiny"), gosx.Text(r.Pipeline)),
			gosx.El("td", cls("status-text-"+safeStatus(r.Status)+" tiny"), gosx.Text(r.Status)),
			gosx.El("td", cls("tiny tabular"), gosx.Text(formatDurationMS(r.DurationMS))),
			gosx.El("td", cls("muted tiny tabular"), gosx.Text(shortTimestamp(r.RecordedAt))),
		))
	}
	return gosx.El("section", cls("panel"), head,
		gosx.El("div", cls("review-table-wrap"),
			gosx.El("table", cls("review-table"),
				gosx.El("thead", gosx.El("tr",
					gosx.El("th", gosx.Text("Run")),
					gosx.El("th", gosx.Text("Pipeline")),
					gosx.El("th", gosx.Text("Status")),
					gosx.El("th", gosx.Text("Duration")),
					gosx.El("th", gosx.Text("Finished")),
				)),
				el("tbody", gosx.Attrs(), rows...),
			),
		),
	)
}
