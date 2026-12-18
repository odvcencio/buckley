package builtin

import "testing"

func TestDuplicateLanguageMixedCaseExtensions(t *testing.T) {
	tests := []struct {
		file string
		want string
	}{
		{"Example.GO", "go"},
		{"Example.JsX", "javascript"},
		{"Example.TSX", "typescript"},
		{"Example.JAVA", "java"},
		{"Example.CPP", "cpp"},
		{"Example.RS", "rust"},
		{"Example.txt", ""},
	}
	for _, test := range tests {
		t.Run(test.file, func(t *testing.T) {
			if got := duplicateLanguage(test.file); got != test.want {
				t.Errorf("duplicateLanguage(%q) = %q, want %q", test.file, got, test.want)
			}
		})
	}
}

func TestDuplicateLanguageKeepsToolLanguageSetsDistinct(t *testing.T) {
	for _, file := range []string{"Example.JAVA", "Example.CPP", "Example.RS"} {
		if language, _ := complexityLanguage(file); language != "" {
			t.Errorf("complexityLanguage(%q) = %q, want unsupported", file, language)
		}
		if duplicateLanguage(file) == "" {
			t.Errorf("duplicateLanguage(%q) unexpectedly unsupported", file)
		}
	}
}

func TestComplexityLanguageMixedCaseExtension(t *testing.T) {
	if language, _ := complexityLanguage("Example.PY"); language != "python" {
		t.Errorf("complexityLanguage(Example.PY) = %q, want python", language)
	}
}
