package widgets

import (
	"testing"

	"m31labs.dev/fluffyui/runtime"
)

func TestSidebar_RenderPlanAppliesScrollOffset(t *testing.T) {
	s := NewSidebar()
	s.showPlan = true
	s.planTasks = []PlanTask{
		{Name: "task-0", Status: TaskCompleted},
		{Name: "task-1", Status: TaskCompleted},
		{Name: "task-2", Status: TaskInProgress},
		{Name: "task-3", Status: TaskPending},
	}
	s.planScrollOffset = 2

	buf := runtime.NewBuffer(40, 10)
	s.renderPlan(buf, 0, 0, 40, 3) // header + 2 visible tasks: task-2, task-3

	line1 := readBufferLine(buf, 1, 40)
	line2 := readBufferLine(buf, 2, 40)
	if !containsText(line1, "task-2") || !containsText(line2, "task-3") {
		t.Fatalf("expected scrolled window [task-2, task-3], got %q / %q", line1, line2)
	}
}

func readBufferLine(buf *runtime.Buffer, y, width int) string {
	out := make([]rune, 0, width)
	for x := 0; x < width; x++ {
		out = append(out, buf.Get(x, y).Rune)
	}
	return string(out)
}

func containsText(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
