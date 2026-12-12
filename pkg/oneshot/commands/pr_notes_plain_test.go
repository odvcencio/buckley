package commands

import "testing"

func makeNote(t *testing.T, text string) []AuthorSection {
	t.Helper()
	note, ok, err := NewPRNote(RawPRNote{Path: "n.md", Text: text})
	if err != nil || !ok {
		t.Fatalf("NewPRNote ok=%v err=%v", ok, err)
	}
	return AuthorSections([]PRNote{note})
}

func TestNoteSections_PlainFastPathByteExactBody(t *testing.T) {
	secs := makeNote(t, "## Testing\n\n\nRan 42 checks, all passed.\nSecond\tline here.\n\n")
	if len(secs) != 1 {
		t.Fatalf("sections = %d, want 1", len(secs))
	}
	want := "Ran 42 checks, all passed.\nSecond\tline here."
	if secs[0].Kind() != SectionTesting || secs[0].Heading() != "Testing" || secs[0].Source() != "n.md" {
		t.Fatalf("section = kind %q heading %q source %q", secs[0].Kind(), secs[0].Heading(), secs[0].Source())
	}
	if secs[0].Body() != want {
		t.Fatalf("body = %q, want %q", secs[0].Body(), want)
	}
}

func TestNoteSections_PlainMultipleHeadingsFallback(t *testing.T) {
	secs := makeNote(t, "## Testing\n\nPassed checks.\n\n## Evidence\n\nLogs attached.\n")
	if len(secs) != 2 {
		t.Fatalf("sections = %d, want 2", len(secs))
	}
	if secs[0].Kind() != SectionTesting || secs[0].Body() != "Passed checks." {
		t.Fatalf("first = %+v body %q", secs[0].Kind(), secs[0].Body())
	}
	if secs[1].Kind() != SectionEvidence || secs[1].Body() != "Logs attached." {
		t.Fatalf("second = %+v body %q", secs[1].Kind(), secs[1].Body())
	}
}

func TestNoteSections_PlainFencedFakeHeadingFallback(t *testing.T) {
	text := "## Evidence\n\n```\n## Testing\nfake\n```\n"
	secs := makeNote(t, text)
	if len(secs) != 1 {
		t.Fatalf("sections = %d, want 1", len(secs))
	}
	if secs[0].Kind() != SectionEvidence {
		t.Fatalf("kind = %q, want %q", secs[0].Kind(), SectionEvidence)
	}
	if want := "```\n## Testing\nfake\n```"; secs[0].Body() != want {
		t.Fatalf("body = %q, want %q", secs[0].Body(), want)
	}
}

func TestNoteSections_PlainMarkupFallback(t *testing.T) {
	secs := makeNote(t, "## Testing\n\nRan **bold** checks.\n")
	if len(secs) != 1 {
		t.Fatalf("sections = %d, want 1", len(secs))
	}
	if secs[0].Kind() != SectionTesting || secs[0].Body() != "Ran **bold** checks." {
		t.Fatalf("kind %q body %q", secs[0].Kind(), secs[0].Body())
	}
}
