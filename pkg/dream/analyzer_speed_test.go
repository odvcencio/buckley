package dream

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCountLinesByteBuffer(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    int
	}{
		{name: "empty", content: "", want: 0},
		{name: "final newline", content: "one\ntwo\n", want: 2},
		{name: "no final newline", content: "one\ntwo", want: 1},
		{name: "single unterminated line", content: "one", want: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "input.txt")
			if err := os.WriteFile(path, []byte(tt.content), 0600); err != nil {
				t.Fatalf("write file: %v", err)
			}

			got, err := countLines(path)
			if err != nil {
				t.Fatalf("countLines: %v", err)
			}
			if got != tt.want {
				t.Errorf("countLines() = %d, want %d", got, tt.want)
			}
		})
	}
}

func BenchmarkCountLines(b *testing.B) {
	path := filepath.Join(b.TempDir(), "source.go")
	data := make([]byte, 64*1024)
	for i := range data {
		data[i] = 'x'
		if i%80 == 79 {
			data[i] = '\n'
		}
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := countLines(path); err != nil {
			b.Fatal(err)
		}
	}
}
