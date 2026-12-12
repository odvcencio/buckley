package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunAgentContext_UnchangedExactInput(t *testing.T) {
	input := "hello world\nimportant line\n"
	var out bytes.Buffer
	if err := runAgentContext([]string{"--query", "important"}, strings.NewReader(input), &out); err != nil {
		t.Fatalf("runAgentContext: %v", err)
	}
	if out.String() != input {
		t.Fatalf("output = %q, want exact input %q", out.String(), input)
	}
}

func TestRunAgentContext_InvalidBudget(t *testing.T) {
	var out bytes.Buffer
	if err := runAgentContext([]string{"--query", "x", "--bytes", "0"}, strings.NewReader("x\n"), &out); err == nil {
		t.Fatal("expected error for invalid budget")
	}
}

func TestRunAgentContext_NoQuery(t *testing.T) {
	var out bytes.Buffer
	if err := runAgentContext(nil, strings.NewReader("x\n"), &out); err == nil {
		t.Fatal("expected error for missing query")
	}
}

func TestRunAgentContext_RejectOver1MiB(t *testing.T) {
	input := strings.Repeat("a", (1<<20)+1)
	var out bytes.Buffer
	if err := runAgentContext([]string{"--query", "a"}, strings.NewReader(input), &out); err == nil {
		t.Fatal("expected error for input over 1MiB")
	}
}

func TestRunAgentContext_ProjectionWithinByteCap(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 200; i++ {
		b.WriteString("filler line with some padding padding padding\n")
	}
	b.WriteString("important needle line\n")
	for i := 0; i < 200; i++ {
		b.WriteString("filler line with some padding padding padding\n")
	}
	var out bytes.Buffer
	if err := runAgentContext([]string{"--query", "needle", "--bytes", "500"}, strings.NewReader(b.String()), &out); err != nil {
		t.Fatalf("runAgentContext: %v", err)
	}
	if out.Len() > 500 {
		t.Fatalf("output length %d exceeds 500", out.Len())
	}
	if !strings.Contains(out.String(), "[excerpt]") {
		t.Fatalf("output missing [excerpt]: %q", out.String())
	}
	if !strings.Contains(out.String(), "important needle line") {
		t.Fatalf("output missing important line: %q", out.String())
	}
}

func TestRunAgentContext_HelpSucceeds(t *testing.T) {
	var out bytes.Buffer
	if err := runAgentContext([]string{"--help"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("help: %v", err)
	}
	for _, want := range []string{"Usage:", "stdin", "--query", "--bytes", "64..65536"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("help output missing %q: %q", want, out.String())
		}
	}
}

func TestRunAgentContext_ValidatesBeforeReading(t *testing.T) {
	for _, args := range [][]string{
		{"--query", "  ", "--bytes", "1650"},
		{"--query", "needle", "--bytes", "63"},
		{"--query", "needle", "--bytes", "65537"},
	} {
		var out bytes.Buffer
		if err := runAgentContext(args, strings.NewReader("important needle line"), &out); err == nil {
			t.Fatalf("args %v: expected error, got output %q", args, out.String())
		}
	}
}
