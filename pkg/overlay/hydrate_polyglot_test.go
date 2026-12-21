package overlay

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSuggestVerificationCommand_Polyglot(t *testing.T) {
	tests := []struct {
		name      string
		files     map[string]string
		resources []string
		want      string
	}{
		{
			name: "mixed Go and Python",
			files: map[string]string{
				"go.mod":                "module example.com/sample\n\ngo 1.22\n",
				"main.go":               "package sample\nfunc Main() {}\n",
				"pytest.ini":            "[pytest]\n",
				"tests/test_sample.py":  "def test_sample():\n    assert True\n",
			},
			resources: []string{"main.go", "tests/test_sample.py"},
			want:      "go test . && pytest tests/test_sample.py",
		},
		{
			name: "mixed Go and TypeScript",
			files: map[string]string{
				"go.mod":      "module example.com/sample\n\ngo 1.22\n",
				"main.go":     "package sample\nfunc Main() {}\n",
				"package.json": `{"scripts":{"test":"vitest run"}}`,
				"tsconfig.json": `{}`,
				"src/app.ts": "export const app = true;\n",
			},
			resources: []string{"main.go", "src/app.ts"},
			want:      "go test . && npm test",
		},
		{
			name: "mixed Rust and Python",
			files: map[string]string{
				"Cargo.toml":           "[package]\nname = \"sample\"\nversion = \"0.1.0\"\n",
				"src/lib.rs":           "pub fn sample() {}\n",
				"pytest.ini":           "[pytest]\n",
				"tests/test_sample.py": "def test_sample():\n    assert True\n",
			},
			resources: []string{"src/lib.rs", "tests/test_sample.py"},
			want:      "cargo test -p sample && pytest tests/test_sample.py",
		},
		{
			name: "Node built-in runner with matched test file",
			files: map[string]string{
				"package.json": `{"scripts":{"test":"node --test"}}`,
				"src/app.ts":  "export const app = true;\n",
				"src/app.test.ts": "import { test } from 'node:test';\ntest('works', () => {});\n",
			},
			resources: []string{"src/app.ts"},
			want:      "node --test src/app.test.ts",
		},
		{
			name: "Node built-in runner without matched test file",
			files: map[string]string{
				"package.json": `{"scripts":{"test":"node --test"}}`,
				"src/app.ts":  "export const app = true;\n",
			},
			resources: []string{"src/app.ts"},
			want:      "node --test",
		},
		{
			name: "single-language Go",
			files: map[string]string{
				"go.mod":  "module example.com/sample\n\ngo 1.22\n",
				"main.go": "package sample\nfunc Main() {}\n",
			},
			resources: []string{"main.go"},
			want:      "go test .",
		},
		{
			name: "single-language Rust",
			files: map[string]string{
				"Cargo.toml": "[package]\nname = \"sample\"\nversion = \"0.1.0\"\n",
				"src/lib.rs": "pub fn sample() {}\n",
			},
			resources: []string{"src/lib.rs"},
			want:      "cargo test -p sample",
		},
		{
			name: "single-language Python",
			files: map[string]string{
				"tests/test_sample.py": "def test_sample():\n    assert True\n",
			},
			resources: []string{"tests/test_sample.py"},
			want:      "pytest tests/test_sample.py",
		},
		{
			name: "single-language Node",
			files: map[string]string{
				"package.json": `{"scripts":{"test":"vitest run"}}`,
				"src/app.ts":  "export const app = true;\n",
			},
			resources: []string{"src/app.ts"},
			want:      "npm test",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			for rel, contents := range tt.files {
				filename := filepath.Join(root, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filename, []byte(contents), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if got := SuggestVerificationCommand(root, tt.resources, nil); got != tt.want {
				t.Errorf("SuggestVerificationCommand() = %q, want %q", got, tt.want)
			}
		})
	}
}
