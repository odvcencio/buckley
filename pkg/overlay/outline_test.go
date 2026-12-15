package overlay

import (
	"fmt"
	"strings"
	"testing"
)

func TestOutlineBytes_GoSymbolsPaginationAndNesting(t *testing.T) {
	var b strings.Builder
	b.WriteString("package sample\n\n")
	b.WriteString("type Service struct{}\n\n")
	for i := 0; i < 6; i++ {
		fmt.Fprintf(&b, "func (s *Service) Method%d() int {\n\treturn %d\n}\n\n", i, i)
	}
	src := []byte(b.String())

	page1, err := OutlineBytes("service.go", src, 3, "")
	if err != nil {
		t.Fatalf("OutlineBytes page 1: %v", err)
	}
	if page1["format_version"] != 1 || page1["language"] != "go" {
		t.Fatalf("unexpected header: %+v", page1)
	}
	total, _ := page1["total_symbols"].(int)
	if total != 7 {
		t.Fatalf("total_symbols = %d, want 7", total)
	}
	rows1 := page1["symbols"].([]any)
	if len(rows1) != 3 {
		t.Fatalf("page1 len = %d, want 3", len(rows1))
	}
	cursor, _ := page1["next_cursor"].(string)
	if cursor == "" {
		t.Fatalf("expected next_cursor for paginated output")
	}
	methodRow := rows1[1].(map[string]any)
	if methodRow["owner"] != "Service" {
		t.Fatalf("expected receiver owner Service, got %+v", methodRow)
	}

	page2, err := OutlineBytes("service.go", src, 3, cursor)
	if err != nil {
		t.Fatalf("OutlineBytes page 2: %v", err)
	}
	if page2["offset"] != 3 {
		t.Fatalf("page2 offset = %v, want 3", page2["offset"])
	}
	cursor2, _ := page2["next_cursor"].(string)
	if cursor2 == "" {
		t.Fatalf("expected next_cursor on page 2")
	}
	page3, err := OutlineBytes("service.go", src, 3, cursor2)
	if err != nil {
		t.Fatalf("OutlineBytes page 3: %v", err)
	}
	if _, hasMore := page3["next_cursor"]; hasMore {
		t.Fatalf("did not expect next_cursor on final page")
	}

	// File modification invalidates old cursor.
	modified := append(append([]byte(nil), src...), []byte("\n// edited\n")...)
	if _, err := OutlineBytes("service.go", modified, 3, cursor); err == nil || !strings.Contains(err.Error(), "invalidated") {
		t.Fatalf("expected cursor invalidation after file edit, got err=%v", err)
	}
}

func TestOutlineBytes_SyntaxErrorFlagAndPlainText(t *testing.T) {
	broken := []byte("package broken\nfunc bad( {\n")
	out, err := OutlineBytes("broken.go", broken, 40, "")
	if err != nil {
		t.Fatalf("OutlineBytes broken go: %v", err)
	}
	cov := out["coverage"].(map[string]any)
	if cov["tree_has_error"] != true {
		t.Fatalf("expected tree_has_error=true, got %+v", cov)
	}

	plain, err := OutlineBytes("notes.unknownext", []byte("just text\n"), 40, "")
	if err != nil {
		t.Fatalf("OutlineBytes plain text: %v", err)
	}
	if plain["language"] != "text" || plain["total_symbols"] != 0 {
		t.Fatalf("unexpected plain outline: %+v", plain)
	}
}
