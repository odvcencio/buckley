package experiment

import (
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func TestEditMetrics_OnlyRetriesForSameTarget(t *testing.T) {
	var m runMetrics
	observe := func(name, args string, accepted bool) {
		m.observeEdit(model.ToolCall{Function: model.FunctionCall{Name: name, Arguments: args}}, accepted)
	}
	observe("edit_file", `{"path":"a.go"}`, false)
	observe("read_file", `{"path":"a.go"}`, true)
	observe("edit_file", `{"path":"a.go"}`, true)
	observe("edit_file", `{"path":"b.go"}`, false)
	observe("edit_file", `{"path":"c.go"}`, true)
	observe("structural_edit", `{"path":"a.go","apply":false}`, true)
	observe("apply_patch", `{"patch":"*** Begin Patch"}`, true)
	raw := map[string]int{}
	writeEditMetrics(raw, m.editFormats)
	got := readEditMetrics(raw)
	if m.editAttempts != 5 || m.editFailures != 2 || len(got) != 2 || got["begin_patch"].Attempts != 1 || got["exact"] != (EditFormatMetrics{Attempts: 4, Failures: 2, Retries: 1, Recoveries: 1}) {
		t.Fatalf("unexpected edit metrics %+v", got)
	}
}
