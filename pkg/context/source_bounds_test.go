package context

import (
	"strings"
	"testing"
)

func TestPackSource_CaseLabelKeepsNumericReturn(t *testing.T) {
	var b strings.Builder
	b.WriteString("func f(x int) int {\n\tswitch x {\n")
	for i := 0; i < 40; i++ {
		b.WriteString("\tcase otherCase")
		b.WriteString(strings.Repeat("x", 20))
		b.WriteString("Z:\n\t\treturn 0\n")
	}
	b.WriteString("\tcase targetCase:\n\t\treturn 424242\n\t}\n\treturn -1\n}\n")
	out, err := PackSource(b.String(), "targetCase", 450)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "case targetCase:") {
		t.Fatalf("output lost relevant case label:\n%s", out)
	}
	if !strings.Contains(out, "case targetCase:\n84: \t\treturn 424242") {
		t.Fatalf("output lost numeric return with its case label:\n%s", out)
	}
}

func TestPackSource_NumericForBoundSurvivesVerboseComments(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 40; i++ {
		b.WriteString("// loop attempts bound verbose commentary filler filler filler\n")
	}
	b.WriteString("func g() {\n\tfor attempt := 0; attempt < 17; attempt++ {\n\t\t_ = attempt\n\t}\n}\n")
	out, err := PackSource(b.String(), "loop attempts bound", 450)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "for attempt := 0; attempt < 17; attempt++") {
		t.Fatalf("output lost numeric for upper bound:\n%s", out)
	}
}
