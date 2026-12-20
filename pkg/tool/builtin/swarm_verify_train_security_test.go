package builtin

import "testing"

func TestParseGoTestTrainCmd_FlagAllowlist(t *testing.T) {
	allowed := []string{
		`go test ./pkg/foo`,
		`go test -race -count=1 ./pkg/foo -run '^(TestAlpha|TestBeta)$'`,
		`go test -v -timeout=30s -short ./pkg/foo`,
	}
	for _, cmd := range allowed {
		if _, ok := parseGoTestTrainCmd(cmd); !ok {
			t.Errorf("expected allowed command to parse: %q", cmd)
		}
	}

	rejected := []string{
		`go test -exec=/bin/sh ./pkg/foo`,
		`go test -exec /bin/sh ./pkg/foo`,
		`go test -toolexec=/tmp/evil ./pkg/foo`,
		`go test -toolexec /tmp/evil ./pkg/foo`,
		`go test -overlay=/tmp/ov.json ./pkg/foo`,
		`go test -o=/tmp/out ./pkg/foo`,
		`go test -ldflags='-X main.a=b' ./pkg/foo`,
		`go test -gcflags=-m ./pkg/foo`,
		`go test -modfile=/tmp/evil.mod ./pkg/foo`,
		`go test -unknownflag ./pkg/foo`,
	}
	for _, cmd := range rejected {
		if _, ok := parseGoTestTrainCmd(cmd); ok {
			t.Errorf("expected dangerous/unknown flag rejected: %q", cmd)
		}
	}
}
