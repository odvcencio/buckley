package diffsignal

import (
	"strings"
	"testing"
)

func TestAnnotations_ValidateNewLines(t *testing.T) {
	const diff = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -10,2 +10,3 @@\n keep\n-old\n+added\n+also\n@@ -40 +41 @@\n-old\n+last\n"
	for _, tc := range []struct {
		arg string
		ok  bool
	}{{"a.go:11:why: here", true}, {"a.go:12:another", true}, {"a.go:10:context", false}, {"a.go:40:moved", false}, {"a.go:41:valid", true}, {"b.go:11:wrong", false}, {"../a.go:11:bad", false}, {"a.go:11:\ncommand", false}} {
		var a Annotations
		err := a.Set(tc.arg)
		if err == nil {
			err = a.Validate(diff)
		}
		if (err == nil) != tc.ok {
			t.Errorf("%q: %v", tc.arg, err)
		}
		if tc.ok && (!strings.Contains(a.Prompt(nil), a[0].Note) || a.Prompt([]string{"other.go"}) != "") {
			t.Errorf("shard leaked note")
		}
	}
}
