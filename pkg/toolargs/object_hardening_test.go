package toolargs

import (
	"strings"
	"testing"
)

func TestNormalizeObject_HardeningLimits(t *testing.T) {
	t.Run("oversized payload", func(t *testing.T) {
		input := `{"value":"` + strings.Repeat("x", maxToolArgsBytes) + `"}`
		if _, err := NormalizeObject(input); err == nil || !strings.Contains(err.Error(), "maximum size") {
			t.Fatalf("NormalizeObject oversized input error = %v", err)
		}
	})

	t.Run("excessive nesting", func(t *testing.T) {
		input := strings.Repeat("[", maxToolArgsDepth) + "0" + strings.Repeat("]", maxToolArgsDepth)
		input = `{"value":` + input + `}`
		if _, err := NormalizeObject(input); err == nil || !strings.Contains(err.Error(), "nesting depth") {
			t.Fatalf("NormalizeObject deeply nested input error = %v", err)
		}
	})

	t.Run("normal object", func(t *testing.T) {
		got, err := NormalizeObject(`{"value":[1,{"ok":true}]}`)
		if err != nil {
			t.Fatalf("NormalizeObject() error = %v", err)
		}
		if string(got) != `{"value":[1,{"ok":true}]}` {
			t.Fatalf("NormalizeObject() = %s", got)
		}
	})
}
