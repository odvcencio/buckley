package builtin

import "testing"

func TestTokenizeTrainCommandRejectsQuotedShellMetacharacters(t *testing.T) {
	inputs := []string{
		`go test 'pkg; echo bad'`,
		`go test "pkg|echo bad"`,
		`go test 'pkg&'`,
		`go test "pkg>file"`,
		`go test 'pkg<file'`,
		`go test "pkg(cmd)"`,
		"go test 'pkg`cmd`'",
		`go test "$HOME"`,
		"go test 'pkg\\\nname'",
		"go test \"pkg\\\rname\"",
	}
	for _, input := range inputs {
		t.Run(input, func(t *testing.T) {
			if _, ok := tokenizeTrainCommand(input); ok {
				t.Fatalf("tokenizeTrainCommand(%q) unexpectedly succeeded", input)
			}
		})
	}
}

func TestTokenizeTrainCommandAllowsSafeQuotedTokens(t *testing.T) {
	got, ok := tokenizeTrainCommand(`go test "./pkg/tool/builtin" -run 'TestTokenizeTrainCommand'`)
	if !ok {
		t.Fatal("safe command rejected")
	}
	want := []string{"go", "test", "./pkg/tool/builtin", "-run", "TestTokenizeTrainCommand"}
	if len(got) != len(want) {
		t.Fatalf("tokens = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("tokens = %#v, want %#v", got, want)
		}
	}
}

func TestClampBrowserStreamEvents(t *testing.T) {
	for _, tc := range []struct{ input, want int }{
		{-10, 25}, {0, 25}, {1, 1}, {25, 25}, {maxBrowserStreamEvents, maxBrowserStreamEvents}, {maxBrowserStreamEvents + 1, maxBrowserStreamEvents},
	} {
		if got := clampBrowserStreamEvents(tc.input); got != tc.want {
			t.Errorf("clampBrowserStreamEvents(%d) = %d, want %d", tc.input, got, tc.want)
		}
	}
}
